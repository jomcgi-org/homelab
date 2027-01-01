package archive

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"
)

// ImageSchema keeps one row per object in bosun-images. A message can have
// several images. A tag such as "animals/cats" is one path in the array.
// PostgreSQL marks array_to_string(anyarray, text) stable because some types
// depend on session settings. For text[] the result is immutable.
const ImageSchema = `
CREATE OR REPLACE FUNCTION discord_image_tag_text(text[]) RETURNS text
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE
AS $$ SELECT replace(array_to_string($1, ' '), '/', ' ') $$;

CREATE TABLE IF NOT EXISTS discord_image (
	id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	guild_id     bigint NOT NULL,
	channel_id   bigint NOT NULL,
	message_id   bigint NOT NULL,
	author_id    bigint NOT NULL,
	author_name  text NOT NULL DEFAULT '',
	caption      text NOT NULL DEFAULT '',
	object_key   text NOT NULL UNIQUE CHECK (object_key <> ''),
	width        integer NOT NULL CHECK (width > 0),
	height       integer NOT NULL CHECK (height > 0),
	status       text NOT NULL DEFAULT 'pending' CHECK (status <> ''),
	summary      text NOT NULL DEFAULT '',
	ocr_text     text NOT NULL DEFAULT '',
	tags         text[] NOT NULL DEFAULT '{}',
	search_tsv   tsvector GENERATED ALWAYS AS (
		to_tsvector('english'::regconfig, caption || ' ' || summary || ' ' || ocr_text) ||
		to_tsvector('simple'::regconfig, author_name || ' ' || caption || ' ' || summary ||
			' ' || ocr_text || ' ' || discord_image_tag_text(tags))
	) STORED
);
CREATE INDEX IF NOT EXISTS discord_image_search ON discord_image USING gin (search_tsv);
CREATE INDEX IF NOT EXISTS discord_image_recent ON discord_image (guild_id, message_id DESC, id DESC);
REVOKE ALL ON discord_image FROM PUBLIC, factory_discord_image_viewer;
GRANT SELECT ON discord_image TO factory_discord_image_viewer;

-- A key stays here from before PUT until Garage confirms DELETE. A deadline
-- covers both interrupted uploads and objects whose messages were deleted.
CREATE TABLE IF NOT EXISTS discord_image_object (
	object_key text PRIMARY KEY,
	delete_after timestamptz
);
REVOKE ALL ON discord_image_object FROM PUBLIC, factory_discord_image_viewer;
CREATE INDEX IF NOT EXISTS discord_image_due ON discord_image_object (delete_after)
	WHERE delete_after IS NOT NULL;

-- Both message tombstones and server purges remove rows. Only the bridge
-- can read the keys that still need a Garage DELETE.
CREATE OR REPLACE FUNCTION discord_queue_image_delete() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
	INSERT INTO discord_image_object (object_key, delete_after) VALUES (OLD.object_key, now())
	ON CONFLICT (object_key) DO UPDATE SET delete_after = now();
	RETURN NULL;
END; $$;
CREATE OR REPLACE TRIGGER discord_image_delete
	AFTER DELETE ON discord_image
	FOR EACH ROW EXECUTE FUNCTION discord_queue_image_delete();

CREATE OR REPLACE FUNCTION discord_remove_message_images() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
	DELETE FROM discord_image WHERE guild_id = NEW.guild_id AND message_id = NEW.id;
	RETURN NULL;
END; $$;
CREATE OR REPLACE TRIGGER discord_message_images
	AFTER INSERT OR UPDATE OF deleted ON discord_message
	FOR EACH ROW WHEN (NEW.deleted) EXECUTE FUNCTION discord_remove_message_images();
` + imageTagSchema

// If CloudNativePG has yet to create the login, runArchive retries the
// migration each minute. A successful migration includes the viewer grant.
func migrateImages(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, ImageSchema); err != nil {
		return fmt.Errorf("archive image schema: %w", err)
	}
	return nil
}

// ImageRecord holds metadata for a Garage object. ObjectKey is its bucket path.
type ImageRecord struct {
	ID                            int64
	GuildID, ChannelID, MessageID string
	AuthorID, AuthorName          string
	Caption, ObjectKey            string
	Width, Height                 int
	Status, Summary, OCRText      string
	Tags                          []string
	// MessageEditedAt identifies the source revision during reserve and
	// publish. It is nil for an unedited message and is not stored here.
	MessageEditedAt *time.Time
}

// MessageImages describes the fields Discord supplied on a message edit or
// history page. A nil field is absent from a partial gateway update. An empty
// caption or list explicitly clears the previous value.
type MessageImages struct {
	MessageID string     `json:"message_id"`
	EditedAt  *time.Time `json:"edited_at"`
	Caption   *string    `json:"caption"`
	Keys      []string   `json:"object_keys"`
}

// ReconcileImages applies a page or a live edit in one statement. Lock the
// matching message revisions so a late page cannot undo a newer edit. Only
// the caption changes on retained copies. The delete trigger queues the rest.
func (s *Store) ReconcileImages(ctx context.Context, guildID, channelID string, messages []MessageImages) (int64, error) {
	if len(messages) == 0 {
		return 0, nil
	}
	data, err := json.Marshal(messages)
	if err != nil {
		return 0, err
	}
	res, err := s.DB.ExecContext(ctx, `
WITH revisions AS (
	SELECT m.id, u.caption, u.object_keys
	FROM jsonb_to_recordset($3::jsonb) AS u(message_id bigint, edited_at timestamptz, caption text, object_keys text[])
	JOIN discord_message m ON m.id = u.message_id
	WHERE m.guild_id = $1 AND m.channel_id = $2 AND NOT m.deleted
		AND m.edited_at IS NOT DISTINCT FROM u.edited_at
		AND EXISTS (SELECT FROM discord_image WHERE guild_id = $1 AND message_id = m.id)
	FOR UPDATE OF m
), recaptioned AS (
	UPDATE discord_image i SET caption = r.caption FROM revisions r
	WHERE i.guild_id = $1 AND i.channel_id = $2 AND i.message_id = r.id
		AND (r.object_keys IS NULL OR i.object_key = ANY(r.object_keys))
		AND i.caption <> r.caption
)
DELETE FROM discord_image i USING revisions r
WHERE i.guild_id = $1 AND i.channel_id = $2 AND i.message_id = r.id
	AND i.object_key <> ALL(r.object_keys)`,
		guildID, channelID, string(data))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

const imageColumns = `id, guild_id::text, channel_id::text, message_id::text, author_id::text,
	author_name, caption, object_key, width, height, status, summary, ocr_text, tags`

func scanImage(row interface{ Scan(...any) error }) (ImageRecord, error) {
	var i ImageRecord
	err := row.Scan(&i.ID, &i.GuildID, &i.ChannelID, &i.MessageID, &i.AuthorID, &i.AuthorName,
		&i.Caption, &i.ObjectKey, &i.Width, &i.Height, &i.Status, &i.Summary, &i.OCRText, pq.Array(&i.Tags))
	if errors.Is(err, sql.ErrNoRows) {
		return ImageRecord{}, ErrNotFound
	}
	return i, err
}

// CreateImage stores one image. A new image without a status awaits classification.
func (s *Store) CreateImage(ctx context.Context, i ImageRecord) (ImageRecord, error) {
	for _, id := range []string{i.GuildID, i.ChannelID, i.MessageID, i.AuthorID} {
		if !snowflake(id) {
			return ImageRecord{}, fmt.Errorf("archive: image: %q is not a snowflake", id)
		}
	}
	if i.Status == "" {
		i.Status = "pending"
	}
	return scanImage(s.DB.QueryRowContext(ctx, `
INSERT INTO discord_image (guild_id, channel_id, message_id, author_id, author_name,
	caption, object_key, width, height, status, summary, ocr_text, tags)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, COALESCE($13::text[], '{}'))
RETURNING `+imageColumns, i.GuildID, i.ChannelID, i.MessageID, i.AuthorID, i.AuthorName,
		i.Caption, i.ObjectKey, i.Width, i.Height, i.Status, i.Summary, i.OCRText, pq.Array(i.Tags)))
}

// ReserveImage claims a new attachment before the download. A repeat pass
// skips both stored and in-flight copies. The bridge gives each attempt at
// most one minute. After two minutes an unfinished PUT is safe to clean up.
func (s *Store) ReserveImage(ctx context.Context, i ImageRecord) (bool, error) {
	res, err := s.DB.ExecContext(ctx, `
INSERT INTO discord_image_object (object_key, delete_after)
SELECT $4, now() + interval '2 minutes' FROM discord_message
WHERE guild_id = $1 AND channel_id = $2 AND id = $3 AND NOT deleted
	AND edited_at IS NOT DISTINCT FROM $5::timestamptz
	AND NOT EXISTS (SELECT FROM discord_image WHERE object_key = $4)
ON CONFLICT DO NOTHING`, i.GuildID, i.ChannelID, i.MessageID, i.ObjectKey, i.MessageEditedAt)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// PublishImage makes the uploaded copy visible. Lock the message against a
// concurrent tombstone or edit. If either won, leave the object due for cleanup.
// Replays must never reset the classification of an existing image.
func (s *Store) PublishImage(ctx context.Context, i ImageRecord) (bool, error) {
	res, err := s.DB.ExecContext(ctx, `
WITH live AS (
	SELECT id FROM discord_message
	WHERE guild_id = $1 AND channel_id = $2 AND id = $3 AND NOT deleted
		AND edited_at IS NOT DISTINCT FROM $10::timestamptz FOR UPDATE
), stored AS (
	UPDATE discord_image_object SET delete_after = NULL
	WHERE object_key = $7 AND delete_after > now() AND EXISTS (SELECT FROM live)
	RETURNING object_key
)
INSERT INTO discord_image (guild_id, channel_id, message_id, author_id, author_name,
	caption, object_key, width, height)
SELECT $1, $2, $3, $4, $5, $6, object_key, $8, $9 FROM stored
ON CONFLICT (object_key) DO NOTHING`, i.GuildID, i.ChannelID, i.MessageID,
		i.AuthorID, i.AuthorName, i.Caption, i.ObjectKey, i.Width, i.Height, i.MessageEditedAt)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// ImageDeletes returns a bounded batch. The bridge retries unconfirmed keys
// after a Garage failure or a restart.
func (s *Store) ImageDeletes(ctx context.Context) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `
SELECT object_key FROM discord_image_object WHERE delete_after <= now()
ORDER BY delete_after LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

// ConfirmImageDelete releases the key only after Garage removed the object.
func (s *Store) ConfirmImageDelete(ctx context.Context, key string) error {
	_, err := s.DB.ExecContext(ctx, `
DELETE FROM discord_image_object WHERE object_key = $1 AND delete_after <= now()`, key)
	return err
}

// GetImage reads an image of one server.
func (s *Store) GetImage(ctx context.Context, guildID string, id int64) (ImageRecord, error) {
	return scanImage(s.DB.QueryRowContext(ctx, `SELECT `+imageColumns+` FROM discord_image
WHERE guild_id = $1 AND id = $2`, guildID, id))
}

// OpenImage reads only the fields needed to locate a display copy. An empty
// or unknown channel list matches nothing.
// invariant: HOME-2855-1
func (s *Store) OpenImage(ctx context.Context, guild string, channels []string, id int64) (ImageRecord, error) {
	var i ImageRecord
	err := s.DB.QueryRowContext(ctx, `
SELECT id, guild_id::text, channel_id::text, message_id::text, object_key
FROM discord_image WHERE guild_id = $1 AND channel_id = ANY($2::bigint[]) AND id = $3`,
		guild, pq.Array(channels), id).Scan(&i.ID, &i.GuildID, &i.ChannelID, &i.MessageID, &i.ObjectKey)
	if errors.Is(err, sql.ErrNoRows) {
		return ImageRecord{}, ErrNotFound
	}
	return i, err
}

// UpdateImage replaces the caption and classification. The Discord IDs and
// the stored object stay the same.
func (s *Store) UpdateImage(ctx context.Context, i ImageRecord) (ImageRecord, error) {
	return scanImage(s.DB.QueryRowContext(ctx, `
UPDATE discord_image SET caption = $3, status = $4, summary = $5, ocr_text = $6,
	tags = COALESCE($7::text[], '{}')
WHERE guild_id = $1 AND id = $2 RETURNING `+imageColumns,
		i.GuildID, i.ID, i.Caption, i.Status, i.Summary, i.OCRText, pq.Array(i.Tags)))
}

// DeleteImage removes the metadata and returns the object to delete from Garage.
func (s *Store) DeleteImage(ctx context.Context, guildID string, id int64) (ImageRecord, error) {
	return scanImage(s.DB.QueryRowContext(ctx, `DELETE FROM discord_image
WHERE guild_id = $1 AND id = $2 RETURNING `+imageColumns, guildID, id))
}

// ImageSearchArgs limits a search to one server. A nil AllowedChannels reads
// the whole server. An empty slice reads nothing. Tag includes descendants.
type ImageSearchArgs struct {
	GuildID         string   `json:"-"`
	AllowedChannels []string `json:"-"`
	Query           string   `json:"query"`
	Tag             string   `json:"tag"`
	Author          string   `json:"author"`
	From            string   `json:"from"`
	To              string   `json:"to"`
	Limit           int      `json:"limit"`
	// The gallery pages by the full sort key. A message can have several images.
	BeforeMessage string `json:"-"`
	BeforeID      int64  `json:"-"`
	// The gallery resolves channel names in Query to IDs. Each ID must also be
	// in AllowedChannels. MatchChannels adds every image of these channels to
	// the text matches. ChannelQueries adds matches for the rest of the words.
	MatchChannels  []string       `json:"-"`
	ChannelQueries []ChannelQuery `json:"-"`
}

// MaxChannelQueries bounds the work of one search.
const MaxChannelQueries = 4

// ChannelQuery matches Query only in Channels.
type ChannelQuery struct {
	Channels []string
	Query    string
}

const imageTextMatch = `search_tsv @@ (websearch_to_tsquery('english', $?) || websearch_to_tsquery('simple', $?))`

// addImageText joins the text and channel matches with OR. The channel match
// repeats the server ID of the outer filter. A channel outside the allowed list
// is an error, so a match never adds scope.
// invariant: HOME-2855-1
func (f *statFilter) addImageText(a ImageSearchArgs) error {
	q := strings.TrimSpace(a.Query)
	if q == "" {
		return nil
	}
	if len(a.ChannelQueries) > MaxChannelQueries {
		return errors.New("archive: too many channel queries")
	}
	arg := func(cond string, v any) string {
		f.args = append(f.args, v)
		return strings.ReplaceAll(cond, "$?", fmt.Sprintf("$%d", len(f.args)))
	}
	const inChannels = "channel_id = ANY($?::bigint[])"
	matches := []string{arg(imageTextMatch, q)}
	if len(a.MatchChannels) > 0 {
		matches = append(matches, "("+arg("guild_id = $?::bigint", a.GuildID)+" AND "+
			arg(inChannels, pq.Array(a.MatchChannels))+")")
	}
	channels := slices.Clone(a.MatchChannels)
	for _, c := range a.ChannelQueries {
		channels = append(channels, c.Channels...)
		matches = append(matches, "("+arg(inChannels, pq.Array(c.Channels))+" AND "+arg(imageTextMatch, c.Query)+")")
	}
	for _, id := range channels {
		if !slices.Contains(a.AllowedChannels, id) {
			return errors.New("archive: a channel match is outside the search scope")
		}
	}
	f.where = append(f.where, "("+strings.Join(matches, " OR ")+")")
	return nil
}

// SearchImages returns the newest matches first. The viewer needs no join
// to the message archive, even for the author or caption.
// invariant: HOME-2681-1
// invariant: HOME-2854-1
func (s *Store) SearchImages(ctx context.Context, a ImageSearchArgs) ([]ImageRecord, error) {
	if !snowflake(a.GuildID) {
		return nil, errors.New("archive: image search needs a server")
	}
	limit, err := bound("limit", a.Limit, DefaultSearch, MaxSearch)
	if err != nil {
		return nil, err
	}
	f := &statFilter{args: []any{limit}}
	if a.BeforeMessage != "" || a.BeforeID != 0 {
		if !snowflake(a.BeforeMessage) || a.BeforeID <= 0 {
			return nil, &ParamError{"before", "invalid image cursor"}
		}
		f.where = append(f.where, "(message_id, id) < ($2::bigint, $3::bigint)")
		f.args = append(f.args, a.BeforeMessage, a.BeforeID)
	}
	f.add("guild_id = $?::bigint", a.GuildID)
	if a.AllowedChannels != nil {
		f.add("channel_id = ANY($?::bigint[])", pq.Array(a.AllowedChannels))
	}
	if err := f.addImageText(a); err != nil {
		return nil, err
	}
	if a.Tag != "" {
		f.add(`EXISTS (SELECT FROM unnest(tags) AS t(tag) WHERE tag = $? OR starts_with(tag, $? || '/'))`, a.Tag)
	}
	if author := strings.TrimPrefix(strings.TrimSpace(a.Author), "@"); author != "" {
		if snowflake(author) {
			f.add("author_id = $?::bigint", author)
		} else {
			f.add(`author_name ILIKE $? ESCAPE '\'`, "%"+likeEscape(author)+"%")
		}
	}
	// Message IDs sort by UTC millisecond. Use the index on message_id.
	var start time.Time
	for _, edge := range []struct{ name, value, condition string }{
		{"from", a.From, "message_id >= $?::bigint"},
		{"to", a.To, "message_id < $?::bigint"},
	} {
		if edge.value == "" {
			continue
		}
		at, err := parseTime(edge.name, edge.value, edge.name == "to")
		if err != nil {
			return nil, err
		}
		if edge.name == "from" {
			start = at
		} else if !start.IsZero() && !start.Before(at) {
			return nil, &ParamError{"to", "must be after from"}
		}
		at = at.Add(time.Millisecond - time.Nanosecond).Truncate(time.Millisecond)
		if at.UnixMilli()-discordEpoch >= 1<<41 {
			return nil, &ParamError{edge.name, "outside the Discord message ID range"}
		}
		f.add(edge.condition, IDAt(at))
	}
	// A bare message_id is the text column of the result. Text order puts an
	// old 18-digit ID before a new 19-digit ID and cannot use the index.
	rows, err := s.DB.QueryContext(ctx, "SELECT "+imageColumns+" FROM discord_image"+f.sql()+
		" ORDER BY discord_image.message_id DESC, id DESC LIMIT $1", f.args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var images []ImageRecord
	for rows.Next() {
		i, err := scanImage(rows)
		if err != nil {
			return nil, err
		}
		images = append(images, i)
	}
	return images, rows.Err()
}

// ImageChannelCounts returns the number of images in each listed channel. A
// channel with no images has no entry. An empty channel list matches nothing.
// invariant: HOME-2855-1
func (s *Store) ImageChannelCounts(ctx context.Context, guildID string, channels []string) (map[string]int, error) {
	if !snowflake(guildID) {
		return nil, errors.New("archive: image counts need a server")
	}
	counts := map[string]int{}
	if len(channels) == 0 {
		return counts, nil
	}
	rows, err := s.DB.QueryContext(ctx, `
SELECT channel_id::text, count(*) FROM discord_image
WHERE guild_id = $1 AND channel_id = ANY($2::bigint[])
GROUP BY channel_id`, guildID, pq.Array(channels))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var channel string
		var n int
		if err := rows.Scan(&channel, &n); err != nil {
			return nil, err
		}
		counts[channel] = n
	}
	return counts, rows.Err()
}

// ImageTagChildren returns one level of paths, including the prefix. An empty
// prefix lists categories. Only tags on images in the turn's scope count.
// invariant: HOME-2681-1
// invariant: HOME-2854-1
func (s *Store) ImageTagChildren(ctx context.Context, guildID string, channels []string, prefix string) ([]string, error) {
	if !snowflake(guildID) {
		return nil, errors.New("archive: tag search needs a server")
	}
	if prefix != "" {
		prefix += "/"
	}
	rows, err := s.DB.QueryContext(ctx, `
SELECT DISTINCT $3::text || split_part(substr(tag, length($3) + 1), '/', 1) AS path
FROM discord_image CROSS JOIN LATERAL unnest(tags) AS t(tag)
WHERE guild_id = $1 AND channel_id = ANY($2::bigint[]) AND starts_with(tag, $3)
ORDER BY path LIMIT 50`, guildID, pq.Array(channels), prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var paths []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, err
		}
		paths = append(paths, path)
	}
	return paths, rows.Err()
}
