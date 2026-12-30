package archive

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"
	_ "time/tzdata" // The image can have no zoneinfo.

	"github.com/lib/pq"
)

// Reminders. The bridge writes one row when a member asks Bosun for a reminder,
// and posts the text in the same channel when it is due (discord/reminders.go).
// A row is active until it fires or its author cancels it. A repeating row stays
// active: each claim moves it to its next time, until its count ends or the bridge
// stops it.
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
ALTER TABLE discord_reminder ADD COLUMN IF NOT EXISTS repeat text NOT NULL DEFAULT '';
ALTER TABLE discord_reminder ADD COLUMN IF NOT EXISTS timezone text NOT NULL DEFAULT '';
ALTER TABLE discord_reminder ADD COLUMN IF NOT EXISTS anchor_day smallint NOT NULL DEFAULT 0;
ALTER TABLE discord_reminder ADD COLUMN IF NOT EXISTS anchor_second integer NOT NULL DEFAULT 0;
ALTER TABLE discord_reminder ADD COLUMN IF NOT EXISTS remaining integer NOT NULL DEFAULT 0;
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
	// Repeat is one of ReminderRepeats, or empty for a reminder that fires once.
	Repeat string
	// Timezone is the IANA zone in which a repeating reminder keeps its local time.
	Timezone string
	// AnchorDay is the day of the month, in Timezone, of the first DueAt. A monthly
	// reminder of day 31 comes on the last day of a shorter month.
	AnchorDay int
	// Remaining is how often it still fires, with the next time included; 0 for a
	// repeating reminder without an end.
	Remaining int
	// anchorSecond is the local time of the first DueAt, in seconds of the day. A
	// time that a clock change skipped comes back the next day.
	anchorSecond int
}

// ReminderRepeats are the values of Reminder.Repeat for a repeating reminder.
var ReminderRepeats = []string{"daily", "weekdays", "weekly", "monthly"}

// maxReminderSteps bounds the search for the next time: 27 years of days.
const maxReminderSteps = 10_000

// ReminderZone loads an IANA time zone. It refuses "" and "Local", which
// time.LoadLocation takes.
func ReminderZone(name string) (*time.Location, error) {
	if name == "" || name == "Local" {
		return nil, errors.New("archive: a repeating reminder needs an IANA time zone")
	}
	return time.LoadLocation(name)
}

// NextReminderDue returns the first time after now, and after due, at which a
// repeating reminder is due. It keeps the local time of due in the zone. The
// times between due and now are skipped, so an outage gives no burst.
func NextReminderDue(due time.Time, repeat, timezone string, anchorDay int, now time.Time) (time.Time, error) {
	loc, err := ReminderZone(timezone)
	if err != nil {
		return time.Time{}, err
	}
	return nextReminderDue(due, repeat, loc, anchorDay, secondOfDay(due.In(loc)), now)
}

func nextReminderDue(due time.Time, repeat string, loc *time.Location, anchorDay, second int, now time.Time) (time.Time, error) {
	if !slices.Contains(ReminderRepeats, repeat) {
		return time.Time{}, fmt.Errorf("archive: unknown repeat %q", repeat)
	}
	if repeat == "monthly" && (anchorDay < 1 || anchorDay > 31) {
		return time.Time{}, fmt.Errorf("archive: day %d of a monthly reminder", anchorDay)
	}
	y, m, d := due.In(loc).Date()
	// A clock change over midnight moves a skipped time to the next date. The
	// steps then start from the date that the time belongs to.
	prev := time.Date(y, m, d-1, 0, 0, 0, 0, time.UTC)
	if !localTime(prev.AddDate(0, 0, 1), second, loc).Equal(due) && localTime(prev, second, loc).Equal(due) {
		y, m, d = prev.Date()
	}
	for i := 1; i <= maxReminderSteps; i++ {
		// A date in UTC, so that the steps do not meet a clock change.
		date := time.Date(y, m, d+i, 0, 0, 0, 0, time.UTC)
		switch repeat {
		case "weekdays":
			if w := date.Weekday(); w == time.Saturday || w == time.Sunday {
				continue
			}
		case "weekly":
			date = time.Date(y, m, d+7*i, 0, 0, 0, 0, time.UTC)
		case "monthly":
			last := time.Date(y, m+time.Month(i)+1, 0, 0, 0, 0, 0, time.UTC)
			date = last.AddDate(0, 0, min(anchorDay, last.Day())-last.Day())
		}
		if next := localTime(date, second, loc); next.After(now) && next.After(due) {
			return next, nil
		}
	}
	return time.Time{}, errors.New("archive: no next time for the reminder")
}

func secondOfDay(t time.Time) int { return t.Hour()*3600 + t.Minute()*60 + t.Second() }

// localTime is a second of a date in loc. time.Date does not say which time it
// gives when a clock change skips or repeats one. This takes the first of two
// equal times, and moves a skipped time later by the length of the gap. The date
// stays the same, but for a gap that ends at or after midnight (nextReminderDue).
func localTime(date time.Time, second int, loc *time.Location) time.Time {
	wall := date.Add(time.Duration(second) * time.Second)
	_, before := wall.Add(-24 * time.Hour).In(loc).Zone()
	_, after := wall.Add(24 * time.Hour).In(loc).Zone()
	first := wall.Add(-time.Duration(before) * time.Second)
	for _, t := range []time.Time{first, wall.Add(-time.Duration(after) * time.Second)} {
		if _, offset := t.In(loc).Zone(); t.Add(time.Duration(offset) * time.Second).Equal(wall) {
			return t
		}
	}
	return first
}

const reminderColumns = `r.id, r.guild_id::text, r.channel_id::text, r.author_id::text, r.author_name,
	COALESCE(r.message_id::text, ''), r.text, r.due_at, r.created_at,
	r.repeat, r.timezone, r.anchor_day, r.anchor_second, r.remaining`

func scanReminder(row interface{ Scan(...any) error }) (r Reminder, err error) {
	err = row.Scan(&r.ID, &r.GuildID, &r.ChannelID, &r.AuthorID, &r.AuthorName,
		&r.MessageID, &r.Text, &r.DueAt, &r.CreatedAt,
		&r.Repeat, &r.Timezone, &r.AnchorDay, &r.anchorSecond, &r.Remaining)
	return r, err
}

func scanReminders(rows *sql.Rows) ([]Reminder, error) {
	defer rows.Close()
	var out []Reminder
	for rows.Next() {
		r, err := scanReminder(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// checkRepeat checks the schedule of r and sets its anchorSecond.
func (r *Reminder) checkRepeat() error {
	r.anchorSecond = 0
	if r.Repeat == "" {
		if r.Timezone != "" || r.AnchorDay != 0 || r.Remaining != 0 {
			return errors.New("archive: a reminder that fires once has no time zone, day or count")
		}
		return nil
	}
	if !slices.Contains(ReminderRepeats, r.Repeat) {
		return fmt.Errorf("archive: unknown repeat %q", r.Repeat)
	}
	loc, err := ReminderZone(r.Timezone)
	if err != nil {
		return err
	}
	if r.Remaining < 0 {
		return errors.New("archive: a reminder has a negative count")
	}
	if r.AnchorDay < 0 || r.AnchorDay > 31 || r.Repeat == "monthly" && r.AnchorDay == 0 {
		return fmt.Errorf("archive: day %d of a repeating reminder", r.AnchorDay)
	}
	r.anchorSecond = secondOfDay(r.DueAt.In(loc))
	return nil
}

// CreateReminder stores r and returns it with its ID, or ErrReminderLimit when
// its author has maxActive active reminders in the server. A second call for the
// same message, text and schedule returns the first reminder. A lock for each author
// keeps two calls at once from passing the limit together. It also deletes the
// rows past ReminderRetention.
func (s *Store) CreateReminder(ctx context.Context, r Reminder, maxActive int) (Reminder, error) {
	if !snowflake(r.GuildID) || !snowflake(r.ChannelID) || !snowflake(r.AuthorID) {
		return Reminder{}, errors.New("archive: a reminder needs a server, a channel and an author")
	}
	if r.Text == "" || r.DueAt.IsZero() {
		return Reminder{}, errors.New("archive: a reminder needs a text and a time")
	}
	if err := r.checkRepeat(); err != nil {
		return Reminder{}, err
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
		existing, err := scanReminder(tx.QueryRowContext(ctx, `
SELECT `+reminderColumns+` FROM discord_reminder r
WHERE r.guild_id = $1::bigint AND r.author_id = $2::bigint AND r.message_id = $3::bigint
	AND r.text = $4 AND r.due_at = $5 AND r.repeat = $6
	AND r.timezone = $7 AND r.remaining = $8 AND r.anchor_day = $9
	AND r.fired_at IS NULL AND r.canceled_at IS NULL
ORDER BY r.id LIMIT 1`,
			r.GuildID, r.AuthorID, r.MessageID, r.Text, r.DueAt.UTC(), r.Repeat,
			r.Timezone, r.Remaining, r.AnchorDay))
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
INSERT INTO discord_reminder (guild_id, channel_id, author_id, author_name, message_id, text, due_at,
	repeat, timezone, anchor_day, anchor_second, remaining)
VALUES ($1::bigint, $2::bigint, $3::bigint, $4, NULLIF($5, '')::bigint, $6, $7, $8, $9, $10, $11, $12)
RETURNING id, created_at`,
		r.GuildID, r.ChannelID, r.AuthorID, r.AuthorName, r.MessageID, r.Text, r.DueAt.UTC(),
		r.Repeat, r.Timezone, r.AnchorDay, r.anchorSecond, r.Remaining).Scan(&r.ID, &r.CreatedAt); err != nil {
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
// of a server, with all its later times. It reports false for any other ID, and
// does not say why.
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

// StopReminder ends an active reminder that the bridge can no longer post. One
// that already ended stays as it is.
// invariant: HOME-2681-2
func (s *Store) StopReminder(ctx context.Context, id int64, now time.Time) error {
	_, err := s.DB.ExecContext(ctx, `
UPDATE discord_reminder SET canceled_at = $2 WHERE id = $1 AND fired_at IS NULL AND canceled_at IS NULL`, id, now.UTC())
	return err
}

// ClaimDueReminders returns the reminders that are due, the oldest first, and
// marks them as fired. A repeating one with times left moves to its next time
// after now instead. One transaction with row locks does both, so no two calls
// return the same time of a reminder, also across bridges. It also prunes ended
// rows past ReminderRetention.
// invariant: HOME-2681-2
func (s *Store) ClaimDueReminders(ctx context.Context, now time.Time, limit int) ([]Reminder, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM discord_reminder WHERE COALESCE(fired_at, canceled_at) < $1`,
		now.Add(-ReminderRetention).UTC()); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `
SELECT `+reminderColumns+` FROM discord_reminder r
WHERE r.due_at <= $1 AND r.fired_at IS NULL AND r.canceled_at IS NULL
ORDER BY r.due_at, r.id LIMIT $2 FOR UPDATE SKIP LOCKED`, now.UTC(), limit)
	if err != nil {
		return nil, err
	}
	due, err := scanReminders(rows)
	if err != nil {
		return nil, err
	}
	for _, r := range due {
		if next, ok := r.next(now); ok {
			_, err = tx.ExecContext(ctx, `
UPDATE discord_reminder SET due_at = $2, remaining = CASE WHEN remaining > 1 THEN remaining - 1 ELSE 0 END
WHERE id = $1`, r.ID, next.UTC())
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE discord_reminder SET fired_at = $2 WHERE id = $1`, r.ID, now.UTC())
		}
		if err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return due, nil
}

// next is the time of r after this one. It reports false when this is the last
// one, also for a schedule that gives no next time, so a bad row fires once and
// does not block the others.
func (r Reminder) next(now time.Time) (time.Time, bool) {
	if r.Repeat == "" || r.Remaining == 1 {
		return time.Time{}, false
	}
	loc, err := ReminderZone(r.Timezone)
	if err != nil {
		return time.Time{}, false
	}
	next, err := nextReminderDue(r.DueAt, r.Repeat, loc, r.AnchorDay, r.anchorSecond, now)
	return next, err == nil
}

// migrateReminders applies ReminderSchema.
func migrateReminders(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, ReminderSchema); err != nil {
		return fmt.Errorf("reminder schema: %w", err)
	}
	return nil
}
