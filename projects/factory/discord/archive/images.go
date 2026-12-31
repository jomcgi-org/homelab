package archive

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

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
`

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

// GetImage reads an image of one server.
func (s *Store) GetImage(ctx context.Context, guildID string, id int64) (ImageRecord, error) {
	return scanImage(s.DB.QueryRowContext(ctx, `SELECT `+imageColumns+` FROM discord_image
WHERE guild_id = $1 AND id = $2`, guildID, id))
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
	GuildID         string
	AllowedChannels []string
	Query, Tag      string
	Limit           int
}

// SearchImages returns the newest matches first. The viewer needs no join
// to the message archive, even for the author or caption.
func (s *Store) SearchImages(ctx context.Context, a ImageSearchArgs) ([]ImageRecord, error) {
	if !snowflake(a.GuildID) {
		return nil, errors.New("archive: image search needs a server")
	}
	limit, err := bound("limit", a.Limit, DefaultSearch, MaxSearch)
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, `
SELECT `+imageColumns+` FROM discord_image
WHERE guild_id = $1 AND ($2::bigint[] IS NULL OR channel_id = ANY($2))
	AND ($3 = '' OR search_tsv @@ (websearch_to_tsquery('english', $3) || websearch_to_tsquery('simple', $3)))
	AND ($4 = '' OR EXISTS (SELECT FROM unnest(tags) AS t(tag)
		WHERE tag = $4 OR starts_with(tag, $4 || '/')))
ORDER BY message_id DESC, id DESC LIMIT $5`,
		a.GuildID, pq.Array(a.AllowedChannels), strings.TrimSpace(a.Query), a.Tag, limit)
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
