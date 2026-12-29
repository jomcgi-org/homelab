package archive

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/lib/pq"
)

// Reminders. The bridge writes one row when a member asks Bosun for a reminder,
// and posts the text in the same channel when it is due (discord/reminders.go).
// A row is active until it fires or its author cancels it.
//
// Only the bridge (owner) sees the table: the reader login, the connector's login
// and the per-server history_sql logins get no grant on it.

// ReminderSchema creates the table. Each statement is safe to run again.
const ReminderSchema = `
CREATE TABLE IF NOT EXISTS discord_reminder (
	id          bigserial PRIMARY KEY,
	guild_id    bigint NOT NULL,
	channel_id  bigint NOT NULL,
	author_id   bigint NOT NULL,
	author_name text NOT NULL DEFAULT '',
	message_id  bigint,
	text        text NOT NULL,
	due_at      timestamptz NOT NULL,
	created_at  timestamptz NOT NULL DEFAULT now(),
	fired_at    timestamptz,
	canceled_at timestamptz
);
CREATE INDEX IF NOT EXISTS discord_reminder_due ON discord_reminder (due_at)
	WHERE fired_at IS NULL AND canceled_at IS NULL;
CREATE INDEX IF NOT EXISTS discord_reminder_author ON discord_reminder (guild_id, author_id, due_at)
	WHERE fired_at IS NULL AND canceled_at IS NULL;
`

// ReminderRetention is how long a reminder stays after it fired or was canceled.
const ReminderRetention = 30 * 24 * time.Hour

// ErrReminderLimit is a user who has no room for another active reminder.
var ErrReminderLimit = errors.New("archive: too many active reminders")

// Reminder is one reminder. IDs are Discord snowflakes as decimal text, but for
// ID, which the database gives.
type Reminder struct {
	ID                           int64
	GuildID, ChannelID, AuthorID string
	AuthorName                   string
	// MessageID is the message that asked for it; empty for none.
	MessageID string
	Text      string
	DueAt     time.Time
	CreatedAt time.Time
}

const reminderColumns = `r.id, r.guild_id::text, r.channel_id::text, r.author_id::text, r.author_name,
	COALESCE(r.message_id::text, ''), r.text, r.due_at, r.created_at`

func scanReminders(rows *sql.Rows) ([]Reminder, error) {
	defer rows.Close()
	var out []Reminder
	for rows.Next() {
		var r Reminder
		if err := rows.Scan(&r.ID, &r.GuildID, &r.ChannelID, &r.AuthorID, &r.AuthorName,
			&r.MessageID, &r.Text, &r.DueAt, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CreateReminder stores r and returns it with its ID, or ErrReminderLimit when
// its author has maxActive active reminders in the server. A lock for each author
// keeps two calls at once from passing the limit together. It also deletes the
// rows past ReminderRetention.
func (s *Store) CreateReminder(ctx context.Context, r Reminder, maxActive int) (Reminder, error) {
	if !snowflake(r.GuildID) || !snowflake(r.ChannelID) || !snowflake(r.AuthorID) {
		return Reminder{}, errors.New("archive: a reminder needs a server, a channel and an author")
	}
	if r.Text == "" || r.DueAt.IsZero() {
		return Reminder{}, errors.New("archive: a reminder needs a text and a time")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Reminder{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`,
		"discord_reminder:"+r.GuildID+":"+r.AuthorID); err != nil {
		return Reminder{}, err
	}
	r.MessageID = optional(r.MessageID)
	if r.MessageID != "" {
		var existing Reminder
		err := tx.QueryRowContext(ctx, `
SELECT `+reminderColumns+` FROM discord_reminder r
WHERE r.guild_id = $1::bigint AND r.author_id = $2::bigint AND r.message_id = $3::bigint
	AND r.text = $4 AND r.due_at = $5 AND r.fired_at IS NULL AND r.canceled_at IS NULL
ORDER BY r.id LIMIT 1`,
			r.GuildID, r.AuthorID, r.MessageID, r.Text, r.DueAt.UTC()).Scan(
			&existing.ID, &existing.GuildID, &existing.ChannelID, &existing.AuthorID, &existing.AuthorName,
			&existing.MessageID, &existing.Text, &existing.DueAt, &existing.CreatedAt)
		if err == nil {
			return existing, tx.Commit()
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return Reminder{}, err
		}
	}
	var active int
	if err := tx.QueryRowContext(ctx, `
SELECT count(*) FROM discord_reminder
WHERE guild_id = $1::bigint AND author_id = $2::bigint AND fired_at IS NULL AND canceled_at IS NULL`,
		r.GuildID, r.AuthorID).Scan(&active); err != nil {
		return Reminder{}, err
	}
	if active >= maxActive {
		return Reminder{}, ErrReminderLimit
	}
	if err := tx.QueryRowContext(ctx, `
INSERT INTO discord_reminder (guild_id, channel_id, author_id, author_name, message_id, text, due_at)
VALUES ($1::bigint, $2::bigint, $3::bigint, $4, NULLIF($5, '')::bigint, $6, $7)
RETURNING id, created_at`,
		r.GuildID, r.ChannelID, r.AuthorID, r.AuthorName, r.MessageID, r.Text, r.DueAt.UTC()).Scan(&r.ID, &r.CreatedAt); err != nil {
		return Reminder{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM discord_reminder WHERE COALESCE(fired_at, canceled_at) < $1`,
		time.Now().Add(-ReminderRetention).UTC()); err != nil {
		return Reminder{}, err
	}
	return r, tx.Commit()
}

// ListReminders returns the active reminders of an author in the allowed channels
// of a server, the next one first.
// invariant: HOME-2681-1
func (s *Store) ListReminders(ctx context.Context, guildID, authorID string, allowedChannels []string, limit int) ([]Reminder, error) {
	if len(allowedChannels) == 0 {
		return nil, nil
	}
	rows, err := s.DB.QueryContext(ctx, `
SELECT `+reminderColumns+` FROM discord_reminder r
WHERE r.guild_id = $1::bigint AND r.author_id = $2::bigint AND r.channel_id = ANY ($3::bigint[])
	AND r.fired_at IS NULL AND r.canceled_at IS NULL
ORDER BY r.due_at, r.id LIMIT $4`, guildID, authorID, pq.Array(allowedChannels), limit)
	if err != nil {
		return nil, err
	}
	return scanReminders(rows)
}

// CancelReminder cancels an active reminder of an author in the allowed channels
// of a server. It reports false for any other ID, and does not say why.
// invariant: HOME-2681-1
func (s *Store) CancelReminder(ctx context.Context, id int64, guildID, authorID string, allowedChannels []string, now time.Time) (bool, error) {
	if len(allowedChannels) == 0 {
		return false, nil
	}
	res, err := s.DB.ExecContext(ctx, `
UPDATE discord_reminder SET canceled_at = $5
WHERE id = $1 AND guild_id = $2::bigint AND author_id = $3::bigint AND channel_id = ANY ($4::bigint[])
	AND fired_at IS NULL AND canceled_at IS NULL`, id, guildID, authorID, pq.Array(allowedChannels), now.UTC())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ClaimDueReminders marks the reminders that are due as fired and returns them,
// the oldest first. One statement does both, so no two calls return the same
// reminder, also across bridges. It also prunes ended rows past ReminderRetention.
// invariant: HOME-2681-2
func (s *Store) ClaimDueReminders(ctx context.Context, now time.Time, limit int) ([]Reminder, error) {
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM discord_reminder WHERE COALESCE(fired_at, canceled_at) < $1`,
		now.Add(-ReminderRetention).UTC()); err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, `
WITH due AS (
	SELECT id FROM discord_reminder
	WHERE due_at <= $1 AND fired_at IS NULL AND canceled_at IS NULL
	ORDER BY due_at, id LIMIT $2 FOR UPDATE SKIP LOCKED
)
UPDATE discord_reminder r SET fired_at = $1 FROM due WHERE r.id = due.id
RETURNING `+reminderColumns, now.UTC(), limit)
	if err != nil {
		return nil, err
	}
	out, err := scanReminders(rows)
	// RETURNING has no order.
	slices.SortFunc(out, func(a, b Reminder) int { return cmp.Or(a.DueAt.Compare(b.DueAt), cmp.Compare(a.ID, b.ID)) })
	return out, err
}

// migrateReminders applies ReminderSchema.
func migrateReminders(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, ReminderSchema); err != nil {
		return fmt.Errorf("reminder schema: %w", err)
	}
	return nil
}
