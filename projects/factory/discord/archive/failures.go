package archive

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/lib/pq"
)

// Failed turns (HOME-504). The bridge writes one row per failed Discord
// turn: its time, server, agent and reason code. A normal or operator turn
// also keeps its channel, message ID and a short detail that the bridge
// built from harness status text, never prompt, model or Discord text
// (discord/failure.go). A gloves-off turn keeps only its server, reason and
// time, so nothing of it reaches a normal turn (one-way, HOME-938).
//
// The table has no row security: only the bridge (owner) and the reader
// login see it, and the reader's tool reads one server per call. The
// per-server history_sql logins get no grant on it.

// FailureSchema creates the table. Each statement is safe to run again.
const FailureSchema = `
CREATE TABLE IF NOT EXISTS discord_turn_failure (
	id         bigserial PRIMARY KEY,
	at         timestamptz NOT NULL,
	guild_id   bigint NOT NULL,
	channel_id bigint,
	message_id bigint,
	agent      text NOT NULL CHECK (agent IN ('normal', 'gloves', 'operator')),
	reason     text NOT NULL CHECK (reason ~ '^[a-z_]{1,40}$'),
	detail     text NOT NULL DEFAULT '' CHECK (length(detail) <= 200),
	CHECK (agent <> 'gloves' OR (channel_id IS NULL AND message_id IS NULL AND detail = ''))
);
CREATE INDEX IF NOT EXISTS discord_turn_failure_guild_time ON discord_turn_failure (guild_id, at);
`

// FailureRetention is how long a failure row stays.
const FailureRetention = 90 * 24 * time.Hour

// Failure is one failed turn.
type Failure struct {
	At        time.Time
	GuildID   string
	ChannelID string // empty for a gloves-off turn
	MessageID string // empty for a gloves-off turn
	Agent     string // normal, gloves or operator
	Reason    string
	Detail    string // empty for a gloves-off turn
}

var reasonCode = regexp.MustCompile(`^[a-z_]{1,40}$`)

// RecordFailure writes one failed turn and deletes rows past
// FailureRetention. A gloves-off row loses any channel, message and detail
// it was given.
func (s *Store) RecordFailure(ctx context.Context, f Failure) error {
	if !snowflake(f.GuildID) {
		return fmt.Errorf("archive: failure in %q: not a snowflake", f.GuildID)
	}
	if !reasonCode.MatchString(f.Reason) {
		return fmt.Errorf("archive: failure reason %q is not a code", f.Reason)
	}
	if f.Agent == "gloves" {
		f.ChannelID, f.MessageID, f.Detail = "", "", ""
	}
	if len(f.Detail) > 200 {
		f.Detail = f.Detail[:200]
	}
	at := f.At
	if at.IsZero() {
		at = time.Now()
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
INSERT INTO discord_turn_failure (at, guild_id, channel_id, message_id, agent, reason, detail)
VALUES ($1, $2::bigint, NULLIF($3, '')::bigint, NULLIF($4, '')::bigint, $5, $6, $7)`,
		at.UTC(), f.GuildID, optional(f.ChannelID), optional(f.MessageID), f.Agent, f.Reason, strings.ToValidUTF8(f.Detail, "")); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM discord_turn_failure WHERE at < $1`, at.Add(-FailureRetention).UTC()); err != nil {
		return err
	}
	return tx.Commit()
}

// Failure tool bounds.
const (
	DefaultFailures = 10
	MaxFailures     = 50
)

// FailuresArgs are turn_failures' arguments.
type FailuresArgs struct {
	Server string `json:"server"`
	// Since is RFC 3339 or a UTC date; empty for the last 7 days.
	Since string `json:"since,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

// FailureItem is one failed turn in a tool answer.
type FailureItem struct {
	At        string `json:"at"`
	Agent     string `json:"agent"`
	Reason    string `json:"reason"`
	ChannelID string `json:"channel_id,omitempty"`
	MessageID string `json:"message_id,omitempty"`
	Detail    string `json:"detail,omitempty"`
	Link      string `json:"link,omitempty"`
}

// FailuresResult is turn_failures' answer.
type FailuresResult struct {
	Server    string        `json:"server"`
	Failures  []FailureItem `json:"failures"`
	Truncated bool          `json:"truncated,omitempty"`
	Note      string        `json:"note"`
}

const failuresNote = "Newest first. A gloves-off failure carries only its time and reason. Reasons: scan_limit " +
	"(egress scanner: request too large to scan), credential_block (egress scanner: credential pattern), policy_block " +
	"(provider safety filter), credits (provider: no credits), rate_limit, upstream_error (provider error), timeout, " +
	"agent_unavailable (kagent refused or lost the turn), unknown (the harness gave no reason)."

// Failures returns a server's failed turns since a time, newest first.
func (r *Reader) Failures(ctx context.Context, a FailuresArgs) (FailuresResult, error) {
	if err := r.server(a.Server); err != nil {
		return FailuresResult{}, err
	}
	limit, err := bound("limit", a.Limit, DefaultFailures, MaxFailures)
	if err != nil {
		return FailuresResult{}, err
	}
	since := time.Now().Add(-7 * 24 * time.Hour)
	if a.Since != "" {
		if since, err = parseTime("since", a.Since, false); err != nil {
			return FailuresResult{}, err
		}
	}
	rows, err := r.DB.QueryContext(ctx, `
SELECT at, agent, reason, COALESCE(channel_id::text, ''), COALESCE(message_id::text, ''), detail
FROM discord_turn_failure WHERE guild_id = $1::bigint AND at >= $2
ORDER BY at DESC, id DESC LIMIT $3`, a.Server, since, limit+1)
	if err != nil {
		return FailuresResult{}, err
	}
	defer rows.Close()
	out := FailuresResult{Server: a.Server, Failures: []FailureItem{}, Note: failuresNote}
	for rows.Next() {
		var (
			f  FailureItem
			at time.Time
		)
		if err := rows.Scan(&at, &f.Agent, &f.Reason, &f.ChannelID, &f.MessageID, &f.Detail); err != nil {
			return FailuresResult{}, err
		}
		if len(out.Failures) == limit {
			out.Truncated = true
			break
		}
		f.At = at.UTC().Format(time.RFC3339)
		if f.ChannelID != "" && f.MessageID != "" {
			f.Link = "https://discord.com/channels/" + a.Server + "/" + f.ChannelID + "/" + f.MessageID
		}
		out.Failures = append(out.Failures, f)
	}
	return out, rows.Err()
}

// migrateFailures applies FailureSchema and grants reader SELECT on it.
func migrateFailures(ctx context.Context, tx *sql.Tx, reader string) error {
	if _, err := tx.ExecContext(ctx, FailureSchema); err != nil {
		return fmt.Errorf("failure schema: %w", err)
	}
	if reader != "" {
		if _, err := tx.ExecContext(ctx, "GRANT SELECT ON discord_turn_failure TO "+pq.QuoteIdentifier(reader)); err != nil {
			return fmt.Errorf("failure grants: %w", err)
		}
	}
	return nil
}
