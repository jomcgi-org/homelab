package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/lib/pq"
)

// Session merge outcomes (HOME-1572). A row with an empty issue key only
// records that the scan read the PR.
const (
	SessionMergeScanned  = "scanned"
	SessionMergePending  = "pending"
	SessionMergeDone     = "done"
	SessionMergeFollowup = "followup"
	SessionMergeSkipped  = "skipped"
	SessionMergeError    = "error"
)

// OutboxSessionMerge closes one issue that a merged session PR names.
const OutboxSessionMerge = "session_merge"

// SessionMergeSince returns the binding's scan checkpoint, or the zero time
// before the first scan.
func (s *Store) SessionMergeSince(ctx context.Context, binding string) (time.Time, error) {
	var since time.Time
	err := s.DB.QueryRowContext(ctx, `SELECT since FROM session_merge_scan WHERE binding_name = $1`, binding).Scan(&since)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	return since, err
}

// SetSessionMergeSince moves the checkpoint forward only.
func (s *Store) SetSessionMergeSince(ctx context.Context, q Querier, binding string, since time.Time) error {
	_, err := q.ExecContext(ctx, `INSERT INTO session_merge_scan (binding_name, since) VALUES ($1, $2)
		ON CONFLICT (binding_name) DO UPDATE SET since = greatest(session_merge_scan.since, excluded.since)`, binding, since)
	return err
}

// SessionMergeScanned reports whether the scan already read the PR.
func (s *Store) SessionMergeScanned(ctx context.Context, binding string, number int) (bool, error) {
	var ok bool
	err := s.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM session_merge
		WHERE binding_name = $1 AND number = $2 AND issue_key = '')`, binding, number).Scan(&ok)
	return ok, err
}

// FactoryOwnsPR reports whether a connector work item of the binding
// delivered the PR. Its merge goes through the delivery path instead.
func (s *Store) FactoryOwnsPR(ctx context.Context, binding string, number int) (bool, error) {
	var ok bool
	err := s.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pull_request p
		JOIN work_item w ON w.id = p.work_item_id WHERE w.binding_name = $1 AND p.number = $2)`, binding, number).Scan(&ok)
	return ok, err
}

// SessionMerge is one (PR, issue) row.
type SessionMerge struct {
	LinkedIssueIDs  []string
	LinkedIssueKeys []string // All projects, recorded on the scan marker.
	Binding         string
	Number          int
	IssueKey        string
	PRURL           string
	MergeSHA        string
	Activation      string
	Outcome         string
	Reason          string
	FollowupID      int64
	SeenAt          time.Time
	// MoveStarted is set while a Done move may have reached the tracker.
	MoveStarted bool
}

// RecordSessionMerge adds a row once; a repeated (PR, issue) pair is
// ignored. It reports whether this call added the row.
func (s *Store) RecordSessionMerge(ctx context.Context, tx *sql.Tx, m SessionMerge) (bool, error) {
	res, err := tx.ExecContext(ctx, `INSERT INTO session_merge
		(binding_name, number, issue_key, pr_url, merge_sha, activation, outcome, reason, seen_at, settled_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, nullif($8, ''), $9, CASE WHEN $7 IN ('scanned', 'skipped') THEN $9::timestamptz END)
		ON CONFLICT DO NOTHING`,
		m.Binding, m.Number, m.IssueKey, m.PRURL, m.MergeSHA, m.Activation, m.Outcome, m.Reason, m.SeenAt)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	if m.LinkedIssueKeys != nil {
		_, err = tx.ExecContext(ctx, `INSERT INTO factory_private.session_merge_links
			(binding_name, number, linked_issue_keys, linked_issue_ids) VALUES ($1, $2, $3, $4)`,
			m.Binding, m.Number, pq.Array(m.LinkedIssueKeys), pq.Array(m.LinkedIssueIDs))
	}
	return err == nil, err
}

// GetSessionMerge reads one row.
func (s *Store) GetSessionMerge(ctx context.Context, binding string, number int, key string) (*SessionMerge, error) {
	m := &SessionMerge{Binding: binding, Number: number, IssueKey: key}
	var reason sql.NullString
	var followup sql.NullInt64
	err := s.DB.QueryRowContext(ctx, `SELECT pr_url, merge_sha, activation, outcome, reason, followup_id, seen_at,
		move_started_at IS NOT NULL
		FROM session_merge WHERE binding_name = $1 AND number = $2 AND issue_key = $3`, binding, number, key).
		Scan(&m.PRURL, &m.MergeSHA, &m.Activation, &m.Outcome, &reason, &followup, &m.SeenAt, &m.MoveStarted)
	m.Reason, m.FollowupID = reason.String, followup.Int64
	return m, err
}

// SettleSessionMerge records an outcome. A settled outcome never changes
// again, so the healer moves no issue twice.
func (s *Store) SettleSessionMerge(ctx context.Context, q Querier, binding string, number int, key, outcome, reason string, at time.Time) error {
	_, err := q.ExecContext(ctx, `UPDATE session_merge SET outcome = $4, reason = nullif($5, ''),
		settled_at = CASE WHEN $4 IN ('done', 'skipped') THEN $6::timestamptz END
		WHERE binding_name = $1 AND number = $2 AND issue_key = $3 AND outcome NOT IN ('done', 'skipped')`,
		binding, number, key, outcome, reason, at)
	return err
}

// RecordSessionFollowup saves the Activate follow-up before it is linked,
// so a retry reuses it.
func (s *Store) RecordSessionFollowup(ctx context.Context, q Querier, binding string, number int, key string, id int64, followupKey string) error {
	_, err := q.ExecContext(ctx, `UPDATE session_merge SET followup_id = $4, followup_key = $5
		WHERE binding_name = $1 AND number = $2 AND issue_key = $3 AND followup_id IS NULL`,
		binding, number, key, id, followupKey)
	return err
}

// SessionMoveStarted records, before the Done move, that it may reach the
// tracker; clear undoes it after the move failed.
func (s *Store) SessionMoveStarted(ctx context.Context, q Querier, binding string, number int, key string, at time.Time, clear bool) error {
	var when any = at
	if clear {
		when = nil
	}
	_, err := q.ExecContext(ctx, `UPDATE session_merge SET move_started_at = $4
		WHERE binding_name = $1 AND number = $2 AND issue_key = $3`, binding, number, key, when)
	return err
}

// UnclosedSkips are the skip reasons that leave an issue open although a
// merged PR said Closes. The other reasons mean the issue is closed, gone,
// or kept open by a person's own step.
var UnclosedSkips = []string{"human_owned", "factory_active"}

// UnclosedSessionMerges lists the rows first seen before cutoff whose issue
// a merged PR closes and the healer left open: pending and failed rows, and,
// when seen after since, unresolved skips with an UnclosedSkips reason.
func (s *Store) UnclosedSessionMerges(ctx context.Context, cutoff, since time.Time) ([]SessionMerge, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT binding_name, number, issue_key, outcome, coalesce(reason, ''), seen_at
		FROM session_merge WHERE seen_at < $1 AND (outcome IN ('pending', 'error')
			OR (outcome = 'skipped' AND reason = ANY($3) AND resolved_at IS NULL AND seen_at >= $2))
		ORDER BY seen_at`, cutoff, since, pq.Array(UnclosedSkips))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionMerge
	for rows.Next() {
		var m SessionMerge
		if err := rows.Scan(&m.Binding, &m.Number, &m.IssueKey, &m.Outcome, &m.Reason, &m.SeenAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ResolveSessionMerge records that a skipped row's issue no longer needs a
// person: it closed, or a person changed it after the scan.
func (s *Store) ResolveSessionMerge(ctx context.Context, q Querier, binding string, number int, key string, at time.Time) error {
	_, err := q.ExecContext(ctx, `UPDATE session_merge SET resolved_at = $4
		WHERE binding_name = $1 AND number = $2 AND issue_key = $3 AND resolved_at IS NULL`, binding, number, key, at)
	return err
}

// StuckSessionMerges lists the pending and failed rows first seen before
// cutoff: issues that a merged PR closes and the healer has not closed.
func (s *Store) StuckSessionMerges(ctx context.Context, cutoff time.Time) ([]SessionMerge, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT binding_name, number, issue_key, outcome, coalesce(reason, ''), seen_at
		FROM session_merge WHERE outcome IN ('pending', 'error') AND seen_at < $1 ORDER BY seen_at`, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionMerge
	for rows.Next() {
		var m SessionMerge
		if err := rows.Scan(&m.Binding, &m.Number, &m.IssueKey, &m.Outcome, &m.Reason, &m.SeenAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
