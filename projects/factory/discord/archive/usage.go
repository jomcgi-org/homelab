package archive

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Paid turns (HOME-2799). The bridge writes one row per Discord turn that cost
// money: who asked, where, the model, its tokens and its cost. The bridge's
// cost limits (discord/cost_quota.go) read the rows back after a restart, so a
// new pod does not start with an empty budget. A row holds no message text.
//
// Only the bridge (owner) sees the table: the reader login and the per-server
// history_sql logins get no grant on it.

// UsageSchema creates the table. Each statement is safe to run again.
const UsageSchema = `
CREATE TABLE IF NOT EXISTS discord_turn_usage (
	id            bigserial PRIMARY KEY,
	attempt_id    text NOT NULL UNIQUE,
	user_id       text NOT NULL,
	guild_id      text NOT NULL,
	message_id    text NOT NULL,
	model         text NOT NULL DEFAULT '',
	input_tokens  bigint NOT NULL DEFAULT 0,
	output_tokens bigint NOT NULL DEFAULT 0,
	cost_micros   bigint NOT NULL DEFAULT 0,
	created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS discord_turn_usage_user_time ON discord_turn_usage (user_id, created_at);
CREATE INDEX IF NOT EXISTS discord_turn_usage_time ON discord_turn_usage (created_at);
`

// UsageRetention is how long a usage row stays. No cost limit has a longer
// window.
const UsageRetention = 90 * 24 * time.Hour

// TurnUsage is what one turn used. CostMicros is in millionths of a US dollar.
type TurnUsage struct {
	// AttemptID names one paid attempt. A message can have more than one.
	AttemptID                  string
	At                         time.Time // zero: now
	UserID, GuildID, MessageID string
	Model                      string
	InputTokens, OutputTokens  int64
	CostMicros                 int64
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
INSERT INTO discord_turn_usage (attempt_id, user_id, guild_id, message_id, model, input_tokens, output_tokens, cost_micros, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
ON CONFLICT (attempt_id) DO NOTHING`,
		u.AttemptID, u.UserID, u.GuildID, u.MessageID, u.Model, u.InputTokens, u.OutputTokens, u.CostMicros, at.UTC()); err != nil {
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

// migrateUsage applies UsageSchema.
func migrateUsage(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, UsageSchema); err != nil {
		return fmt.Errorf("usage schema: %w", err)
	}
	return nil
}
