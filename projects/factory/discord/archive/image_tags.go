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
`

const maxTagAttempts = 3

// ImageTagClaim omits the caption and author. Attempt fences out a late
// result after another worker takes over an expired lease.
type ImageTagClaim struct {
	ID                            int64
	GuildID, ChannelID, ObjectKey string
	Attempt                       int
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
RETURNING i.id, i.guild_id::text, i.channel_id::text, i.object_key, i.tag_attempts, held.day`,
		pq.Array(channels), maxTagAttempts, hold, dailyMicros).
		Scan(&c.ID, &c.GuildID, &c.ChannelID, &c.ObjectKey, &c.Attempt, &c.day)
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
	AND tag_attempts = $2 AND tag_after > now() AND (now() AT TIME ZONE 'UTC')::date = $3::date)`,
		c.ID, c.Attempt, c.day).Scan(&current)
	return current, err
}

// FinishImageTag writes only classification fields. A nil result retries
// after a delay, up to maxTagAttempts. Settle the hold at most once. A lost
// result, including a deleted row, leaves the conservative charge in place.
func (s *Store) FinishImageTag(ctx context.Context, c ImageTagClaim, result *ImageTags, costMicros int64) (bool, error) {
	status := "tagged"
	if result == nil {
		result = &ImageTags{}
		status = "pending"
		if c.Attempt >= maxTagAttempts {
			status = "failed"
		}
	}
	res, err := s.DB.ExecContext(ctx, `
WITH finished AS (
	UPDATE discord_image SET status = $3, summary = $4, ocr_text = $5,
		tags = COALESCE($6::text[], '{}'), tag_after = now() + tag_attempts * interval '1 minute'
	WHERE id = $1 AND status = 'tagging' AND tag_attempts = $2
	RETURNING id
)
UPDATE discord_image_tag_budget SET cost_micros = cost_micros + $8
WHERE day = $7::date AND EXISTS (SELECT FROM finished)`,
		c.ID, c.Attempt, status, result.Summary, result.OCRText, pq.Array(result.Tags), c.day, costMicros-c.hold)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
