package archive

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Paid turns (HOME-2799). The bridge writes one row per Discord turn that cost
// money: who asked, where, the model, its tokens and its cost. The bridge's
// cost limits (discord/cost_quota.go) read the rows back after a restart, so a
// new pod does not start with an empty budget. BosunUsage (stats.go) adds the
// rows up for the members of a server. A row holds no message text.
//
// Only the bridge (owner) sees the table: the reader login and the per-server
// history_sql logins get no grant on it.

// The kinds of a paid turn.
const (
	UsageTurn     = "turn"
	UsageResearch = "research"
	UsagePeerAsk  = "peer_ask"
)

// UsageSchema creates the table, and adds the columns that an older table does
// not have. Each statement is safe to run again. An empty channel_id is a turn
// that belongs to no channel of its server, or whose channel is not known.
const UsageSchema = `
CREATE TABLE IF NOT EXISTS discord_turn_usage (
	id            bigserial PRIMARY KEY,
	attempt_id    text NOT NULL UNIQUE,
	user_id       text NOT NULL,
	guild_id      text NOT NULL,
	channel_id    text NOT NULL DEFAULT '',
	message_id    text NOT NULL,
	kind          text NOT NULL DEFAULT 'turn',
	model         text NOT NULL DEFAULT '',
	input_tokens  bigint NOT NULL DEFAULT 0,
	output_tokens bigint NOT NULL DEFAULT 0,
	cost_micros   bigint NOT NULL DEFAULT 0,
	created_at    timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE discord_turn_usage ADD COLUMN IF NOT EXISTS channel_id text NOT NULL DEFAULT '';
ALTER TABLE discord_turn_usage ADD COLUMN IF NOT EXISTS kind text NOT NULL DEFAULT 'turn';
CREATE INDEX IF NOT EXISTS discord_turn_usage_user_time ON discord_turn_usage (user_id, created_at);
CREATE INDEX IF NOT EXISTS discord_turn_usage_time ON discord_turn_usage (created_at);
CREATE INDEX IF NOT EXISTS discord_turn_usage_guild_channel_time ON discord_turn_usage (guild_id, channel_id, created_at);
`

// usageBackfill gives the rows from before channel_id and kind their values: the
// kind from the form of message_id, and the channel from the archived message of
// the same server. A peer ask has no channel in the server that it asked, so its
// channel_id stays empty. Each statement is safe to run again.
// invariant: HOME-2681-1
var usageBackfill = []string{
	`UPDATE discord_turn_usage SET kind = 'research' WHERE channel_id = '' AND kind = 'turn' AND message_id LIKE 'research:%'`,
	`UPDATE discord_turn_usage SET kind = 'peer_ask' WHERE kind = 'turn' AND message_id LIKE 'peer-%'`,
	`UPDATE discord_turn_usage u SET channel_id = m.channel_id::text FROM discord_message m
WHERE u.channel_id = '' AND u.kind = 'turn'
	AND m.id = ` + bigintSQL("u.message_id") + ` AND m.guild_id = ` + bigintSQL("u.guild_id"),
	`UPDATE discord_turn_usage u SET channel_id = m.channel_id::text FROM discord_message m
WHERE u.channel_id = '' AND u.kind = 'research'
	AND m.id = ` + bigintSQL("substring(u.message_id from 10)") + ` AND m.guild_id = ` + bigintSQL("u.guild_id"),
}

// bigintSQL is a text expression as a bigint, and NULL when it is no snowflake.
// PostgreSQL can run a cast before another condition of the same WHERE, so only
// the CASE keeps a text such as "peer-x" from failing the migration.
func bigintSQL(expr string) string {
	return "CASE WHEN " + expr + " ~ '^[0-9]{15,18}$' OR (" + expr + " ~ '^[0-9]{19}$' AND " + expr +
		` <= '9223372036854775807' COLLATE "C") THEN (` + expr + ")::bigint END"
}

// UsageRetention is how long a usage row stays. No cost limit has a longer
// window.
const UsageRetention = 90 * 24 * time.Hour

// TurnUsage is what one turn used. CostMicros is in millionths of a US dollar.
type TurnUsage struct {
	// AttemptID names one paid attempt. A message can have more than one.
	AttemptID                  string
	At                         time.Time // zero: now
	UserID, GuildID, MessageID string
	// ChannelID is the channel or thread of the turn. Empty puts the row outside
	// every channel list, so BosunUsage never shows it.
	ChannelID                 string
	Kind                      string // Empty: UsageTurn.
	Model                     string
	InputTokens, OutputTokens int64
	CostMicros                int64
}

// Spend is the cost of one earlier turn.
type Spend struct {
	At         time.Time
	UserID     string
	CostMicros int64
}

// RecordTurnUsage writes one turn's usage and deletes the rows past
// UsageRetention. A write that repeats an AttemptID adds no row, so the caller
// can try again when it does not know whether the first write arrived.
func (s *Store) RecordTurnUsage(ctx context.Context, u TurnUsage) error {
	if u.AttemptID == "" || u.UserID == "" || u.GuildID == "" || u.MessageID == "" {
		return errors.New("archive: turn usage needs an attempt, a user, a server and a message")
	}
	if u.InputTokens < 0 || u.OutputTokens < 0 || u.CostMicros < 0 {
		return errors.New("archive: turn usage is negative")
	}
	kind := cmp.Or(u.Kind, UsageTurn)
	at := u.At
	if at.IsZero() {
		at = time.Now()
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
INSERT INTO discord_turn_usage (attempt_id, user_id, guild_id, channel_id, message_id, kind, model, input_tokens, output_tokens, cost_micros, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
ON CONFLICT (attempt_id) DO NOTHING`,
		u.AttemptID, u.UserID, u.GuildID, u.ChannelID, u.MessageID, kind, u.Model, u.InputTokens, u.OutputTokens, u.CostMicros, at.UTC()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM discord_turn_usage WHERE created_at < $1`, at.Add(-UsageRetention).UTC()); err != nil {
		return err
	}
	return tx.Commit()
}

// SpendSince returns the cost of each turn after since, oldest first: the turns
// of one user, or of every user when userID is empty.
//
// invariant: HOME-2799-2
func (s *Store) SpendSince(ctx context.Context, userID string, since time.Time) ([]Spend, error) {
	query, args := `
SELECT created_at, user_id, cost_micros FROM discord_turn_usage
WHERE created_at > $1 ORDER BY created_at, id`, []any{since.UTC()}
	if userID != "" {
		query, args = `
SELECT created_at, user_id, cost_micros FROM discord_turn_usage
WHERE created_at > $1 AND user_id = $2 ORDER BY created_at, id`, append(args, userID)
	}
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Spend
	for rows.Next() {
		var e Spend
		if err := rows.Scan(&e.At, &e.UserID, &e.CostMicros); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// migrateUsage applies UsageSchema and usageBackfill. It runs after Schema, which
// makes discord_message.
func migrateUsage(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, UsageSchema); err != nil {
		return fmt.Errorf("usage schema: %w", err)
	}
	for _, q := range usageBackfill {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("usage backfill: %w", err)
		}
	}
	return nil
}
