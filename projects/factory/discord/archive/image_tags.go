package archive

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/lib/pq"
)

// The lease survives a restart. The daily total includes outstanding holds
// and survives deletion of the images, including a server purge.
const imageTagSchema = `
ALTER TABLE discord_image ADD COLUMN IF NOT EXISTS tag_attempts integer NOT NULL DEFAULT 0;
ALTER TABLE discord_image ADD COLUMN IF NOT EXISTS tag_after timestamptz NOT NULL DEFAULT now();
CREATE INDEX IF NOT EXISTS discord_image_tag_due ON discord_image (tag_after, id)
	WHERE status IN ('pending', 'tagging');
-- The expiry check need only visit active leases, even with a large backlog.
CREATE INDEX IF NOT EXISTS discord_image_tag_leases ON discord_image (tag_after)
	WHERE status = 'tagging';

CREATE TABLE IF NOT EXISTS discord_image_tag_budget (
	day date PRIMARY KEY,
	cost_micros bigint NOT NULL CHECK (cost_micros >= 0)
);
REVOKE ALL ON discord_image_tag_budget FROM PUBLIC, factory_discord_image_viewer;

-- The last UTC day on which the worker claimed the tag merge of each server.
-- A claim that a crash leaves in 'running' still uses up its day, because the
-- provider may have billed it.
CREATE TABLE IF NOT EXISTS discord_image_tag_merge_run (
	guild_id bigint PRIMARY KEY,
	day date NOT NULL,
	status text NOT NULL CHECK (status IN ('running', 'done')),
	lease_until timestamptz
);
REVOKE ALL ON discord_image_tag_merge_run FROM PUBLIC, factory_discord_image_viewer;
`

const maxTagAttempts = 3

// ImageTagClaim omits the caption and author. A service failure returns
// the attempt, so the lease deadline identifies the exact claim.
type ImageTagClaim struct {
	ID                            int64
	GuildID, ChannelID, ObjectKey string
	Attempt                       int
	leaseUntil                    time.Time
	day                           time.Time
	hold                          int64
}

// ImageTags holds a validated classification for one display copy.
type ImageTags struct {
	Summary, OCRText string
	Tags             []string
}

// ClaimImageTag takes one due image and reserves the full request cost in
// the same statement. The daily row serializes competing reservations. No
// work or no room in the budget returns a zero claim without spending a try.
func (s *Store) ClaimImageTag(ctx context.Context, channels []string, dailyMicros, hold int64) (ImageTagClaim, error) {
	if hold <= 0 || dailyMicros < hold {
		return ImageTagClaim{}, nil
	}
	c := ImageTagClaim{hold: hold}
	err := s.DB.QueryRowContext(ctx, `
WITH exhausted AS (
	UPDATE discord_image SET status = 'failed'
	WHERE status = 'tagging' AND tag_after <= now() AND tag_attempts >= $2
), candidate AS (
	SELECT id FROM discord_image
	WHERE status IN ('pending', 'tagging') AND tag_after <= now() AND tag_attempts < $2
		AND channel_id = ANY($1::bigint[])
	ORDER BY tag_after, id LIMIT 1 FOR UPDATE SKIP LOCKED
), held AS (
	INSERT INTO discord_image_tag_budget AS b (day, cost_micros)
	SELECT (now() AT TIME ZONE 'UTC')::date, $3::bigint FROM candidate
	ON CONFLICT (day) DO UPDATE SET cost_micros = b.cost_micros + EXCLUDED.cost_micros
	WHERE b.cost_micros <= $4::bigint - EXCLUDED.cost_micros
	RETURNING day
)
UPDATE discord_image i SET status = 'tagging', tag_attempts = tag_attempts + 1,
	tag_after = now() + interval '2 minutes'
FROM candidate, held WHERE i.id = candidate.id
RETURNING i.id, i.guild_id::text, i.channel_id::text, i.object_key, i.tag_attempts, i.tag_after, held.day`,
		pq.Array(channels), maxTagAttempts, hold, dailyMicros).
		Scan(&c.ID, &c.GuildID, &c.ChannelID, &c.ObjectKey, &c.Attempt, &c.leaseUntil, &c.day)
	if errors.Is(err, sql.ErrNoRows) {
		return ImageTagClaim{}, nil
	}
	return c, err
}

// ImageTagCurrent checks for a tombstone, lease expiry or UTC day change
// during the Garage GET, before sending any image to the provider.
func (s *Store) ImageTagCurrent(ctx context.Context, c ImageTagClaim) (bool, error) {
	var current bool
	err := s.DB.QueryRowContext(ctx, `
SELECT EXISTS (SELECT FROM discord_image WHERE id = $1 AND status = 'tagging'
	AND tag_after = $2 AND tag_after > now() AND (now() AT TIME ZONE 'UTC')::date = $3::date)`,
		c.ID, c.leaseUntil, c.day).Scan(&current)
	return current, err
}

// ReleaseImageTag returns the hold and the try together when the service
// could not accept a request. Delay the next claim for at least a minute.
func (s *Store) ReleaseImageTag(ctx context.Context, c ImageTagClaim) error {
	_, err := s.settleImageTag(ctx, c, nil, 0, c.Attempt-1)
	return err
}

// FinishImageTag writes only classification fields. A nil result retries
// after a delay, up to maxTagAttempts. Settle the hold at most once. A lost
// result, including a deleted row, leaves the conservative charge in place.
func (s *Store) FinishImageTag(ctx context.Context, c ImageTagClaim, result *ImageTags, costMicros int64) (bool, error) {
	return s.settleImageTag(ctx, c, result, costMicros, c.Attempt)
}

func (s *Store) settleImageTag(ctx context.Context, c ImageTagClaim, result *ImageTags, costMicros int64, attempts int) (bool, error) {
	status := "tagged"
	if result == nil {
		result = &ImageTags{}
		status = "pending"
		if attempts >= maxTagAttempts {
			status = "failed"
		}
	}
	res, err := s.DB.ExecContext(ctx, `
WITH finished AS (
	UPDATE discord_image SET status = $3, summary = $4, ocr_text = $5,
		tags = COALESCE($6::text[], '{}'), tag_attempts = $9,
		tag_after = now() + greatest($9::integer, 1) * interval '1 minute'
	WHERE id = $1 AND status = 'tagging' AND tag_after = $2
	RETURNING id
)
UPDATE discord_image_tag_budget SET cost_micros = cost_micros + $8
WHERE day = $7::date AND EXISTS (SELECT FROM finished)`,
		c.ID, c.leaseUntil, status, result.Summary, result.OCRText, pq.Array(result.Tags), c.day, costMicros-c.hold, attempts)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// TagCount is the number of tagged images with one path.
type TagCount struct {
	Tag   string
	Count int
}

// ImageTagCounts returns the most used paths in the listed channels of one
// server. An empty channel list matches nothing.
// invariant: HOME-2580-2
func (s *Store) ImageTagCounts(ctx context.Context, guildID string, channels []string, limit int) ([]TagCount, error) {
	return s.imageTagCounts(ctx, guildID, channels, limit, false)
}

// TopImageTags returns the most used category/subtype paths, without legacy
// paths that have a detail. An empty channel list matches nothing.
// invariant: HOME-2580-2
func (s *Store) TopImageTags(ctx context.Context, guildID string, channels []string, limit int) ([]string, error) {
	counts, err := s.imageTagCounts(ctx, guildID, channels, limit, true)
	if err != nil {
		return nil, err
	}
	tags := make([]string, 0, len(counts))
	for _, c := range counts {
		tags = append(tags, c.Tag)
	}
	return tags, nil
}

func (s *Store) imageTagCounts(ctx context.Context, guildID string, channels []string, limit int, twoLevels bool) ([]TagCount, error) {
	if len(channels) == 0 {
		return nil, nil
	}
	if !snowflake(guildID) {
		return nil, errors.New("archive: tag counts need a server")
	}
	// Reserve up to half the merge batch for legacy three-segment tags so rare
	// ones are not starved behind 200 settled two-level tags.
	rows, err := s.DB.QueryContext(ctx, `
WITH counts AS (
	SELECT tag, count(*)::integer AS n, (tag LIKE '%/%/%') AS legacy
	FROM discord_image CROSS JOIN LATERAL unnest(tags) AS t(tag)
	WHERE guild_id = $1 AND channel_id = ANY($2::bigint[]) AND status = 'tagged'
		AND (NOT $3::boolean OR tag ~ '^[^/]+/[^/]+$')
	GROUP BY tag
), ranked AS (
	SELECT tag, n, legacy,
		row_number() OVER (PARTITION BY legacy ORDER BY n DESC, tag) AS rn
	FROM counts
), selected AS (
	SELECT tag, n FROM ranked
	ORDER BY (NOT $3::boolean AND rn > GREATEST($4 / 2, 1)), legacy DESC, n DESC, tag
	LIMIT $4
)
SELECT tag, n FROM selected ORDER BY n DESC, tag`, guildID, pq.Array(channels), twoLevels, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var counts []TagCount
	for rows.Next() {
		var c TagCount
		if err := rows.Scan(&c.Tag, &c.Count); err != nil {
			return nil, err
		}
		counts = append(counts, c)
	}
	return counts, rows.Err()
}

// ImageTagMergeClaim is the one merge request of a server on one UTC day. The
// lease deadline identifies the exact claim.
type ImageTagMergeClaim struct {
	GuildID    string
	leaseUntil time.Time
	day        time.Time
	hold       int64
}

// ImageTagMergeDue returns the current UTC day, and whether the server has no
// claim or completed pass on it and the budget has room for the hold. Without
// room, the worker need not count the tags at each interval.
func (s *Store) ImageTagMergeDue(ctx context.Context, guildID string, dailyMicros, hold int64) (day time.Time, due bool, err error) {
	err = s.DB.QueryRowContext(ctx, `
SELECT today, NOT EXISTS (SELECT FROM discord_image_tag_merge_run WHERE guild_id = $1 AND day >= today)
	AND COALESCE((SELECT cost_micros FROM discord_image_tag_budget WHERE day = today), 0) <= $2::bigint - $3::bigint
FROM (SELECT (now() AT TIME ZONE 'UTC')::date AS today) clock`, guildID, dailyMicros, hold).Scan(&day, &due)
	return day, due, err
}

// MarkImageTagMergeDone ends a day that needs no request. The day comes from
// ImageTagMergeDue, so a pass that crosses midnight cannot skip the next day.
// It never changes a claim.
func (s *Store) MarkImageTagMergeDone(ctx context.Context, guildID string, day time.Time) error {
	_, err := s.DB.ExecContext(ctx, `
INSERT INTO discord_image_tag_merge_run AS r (guild_id, day, status) VALUES ($1, $2::date, 'done')
ON CONFLICT (guild_id) DO UPDATE SET day = EXCLUDED.day, status = 'done', lease_until = NULL
WHERE r.day < EXCLUDED.day`, guildID, day)
	return err
}

// ClaimImageTagMerge takes the server's pass for this UTC day and reserves the
// full request cost in one transaction. It uses the same daily row and limit as
// ClaimImageTag. A day with a claim or without room in the budget returns a
// zero claim. An expired lease is not claimed again on the same day.
func (s *Store) ClaimImageTagMerge(ctx context.Context, guildID string, dailyMicros, hold int64) (ImageTagMergeClaim, error) {
	if hold <= 0 || dailyMicros < hold {
		return ImageTagMergeClaim{}, nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return ImageTagMergeClaim{}, err
	}
	defer tx.Rollback()
	// The server's row serializes competing claims before either one reserves.
	c := ImageTagMergeClaim{GuildID: guildID, hold: hold}
	err = tx.QueryRowContext(ctx, `
INSERT INTO discord_image_tag_merge_run AS r (guild_id, day, status, lease_until)
VALUES ($1, (now() AT TIME ZONE 'UTC')::date, 'running', now() + interval '2 minutes')
ON CONFLICT (guild_id) DO UPDATE SET day = EXCLUDED.day, status = 'running', lease_until = EXCLUDED.lease_until
WHERE r.day < EXCLUDED.day
RETURNING day, lease_until`, guildID).Scan(&c.day, &c.leaseUntil)
	if err == nil {
		err = tx.QueryRowContext(ctx, `
INSERT INTO discord_image_tag_budget AS b (day, cost_micros) VALUES ($1::date, $2::bigint)
ON CONFLICT (day) DO UPDATE SET cost_micros = b.cost_micros + EXCLUDED.cost_micros
WHERE b.cost_micros <= $3::bigint - EXCLUDED.cost_micros
RETURNING day`, c.day, hold, dailyMicros).Scan(&c.day)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return ImageTagMergeClaim{}, nil
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		return ImageTagMergeClaim{}, err
	}
	return c, nil
}

// ImageTagMergeCurrent checks for a purge, lease expiry or UTC day change
// before the request goes to the provider.
func (s *Store) ImageTagMergeCurrent(ctx context.Context, c ImageTagMergeClaim) (bool, error) {
	var current bool
	err := s.DB.QueryRowContext(ctx, `
SELECT EXISTS (SELECT FROM discord_image_tag_merge_run WHERE guild_id = $1 AND day = $2::date AND status = 'running'
	AND lease_until = $3 AND lease_until > now() AND (now() AT TIME ZONE 'UTC')::date = day)`,
		c.GuildID, c.day, c.leaseUntil).Scan(&current)
	return current, err
}

// ReleaseImageTagMerge returns the hold and the day together when the provider
// did not bill or reject a request.
func (s *Store) ReleaseImageTagMerge(ctx context.Context, c ImageTagMergeClaim) error {
	_, err := s.DB.ExecContext(ctx, `
WITH released AS (
	DELETE FROM discord_image_tag_merge_run
	WHERE guild_id = $1 AND day = $2::date AND status = 'running' AND lease_until = $3
	RETURNING day
)
UPDATE discord_image_tag_budget b SET cost_micros = b.cost_micros - $4::bigint
FROM released WHERE b.day = released.day`, c.GuildID, c.day, c.leaseUntil, c.hold)
	return err
}

// FinishImageTagMerge ends the claimed day, not the current one, and settles
// its hold at most once. A lost claim keeps the conservative charge.
func (s *Store) FinishImageTagMerge(ctx context.Context, c ImageTagMergeClaim, costMicros int64) error {
	_, err := s.DB.ExecContext(ctx, `
WITH finished AS (
	UPDATE discord_image_tag_merge_run SET status = 'done', lease_until = NULL
	WHERE guild_id = $1 AND day = $2::date AND status = 'running' AND lease_until = $3
	RETURNING day
)
UPDATE discord_image_tag_budget b SET cost_micros = b.cost_micros + $4::bigint
FROM finished WHERE b.day = finished.day`, c.GuildID, c.day, c.leaseUntil, costMicros-c.hold)
	return err
}

// MergeImageTags replaces each mapped path in the listed channels of one
// server. It changes only tagged images. It keeps the first of two equal paths
// and at most four paths. It returns the number of changed images.
// invariant: HOME-2580-2
func (s *Store) MergeImageTags(ctx context.Context, guildID string, channels []string, merges map[string]string) (int64, error) {
	if len(channels) == 0 || len(merges) == 0 {
		return 0, nil
	}
	if !snowflake(guildID) {
		return 0, errors.New("archive: tag merge needs a server")
	}
	from, to := make([]string, 0, len(merges)), make([]string, 0, len(merges))
	for a, b := range merges {
		from, to = append(from, a), append(to, b)
	}
	res, err := s.DB.ExecContext(ctx, `
UPDATE discord_image SET tags = (
	SELECT (array_agg(path ORDER BY place))[1:4] FROM (
		SELECT COALESCE(m.dst, t.tag) AS path, min(t.n) AS place
		FROM unnest(tags) WITH ORDINALITY AS t(tag, n)
		LEFT JOIN unnest($3::text[], $4::text[]) AS m(src, dst) ON m.src = t.tag
		GROUP BY 1
	) merged
)
WHERE guild_id = $1 AND channel_id = ANY($2::bigint[]) AND status = 'tagged' AND tags && $3::text[]`,
		guildID, pq.Array(channels), pq.Array(from), pq.Array(to))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
