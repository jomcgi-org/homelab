package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"
)

// IssueWithheld is the storyboard's publish decision for one issue, which
// factory-db row security reads (HOME-1169, migrations/HOME-1169_withheld_issues.sql).
type IssueWithheld struct {
	Key      string
	ID       int64
	Withheld bool
	Reason   string
}

// RecordIssueWithheld writes the rows whose flag, reason or issue ID
// changed. It skips unchanged rows before the upsert, so a board read on
// every tick writes and locks nothing when no label or project changed.
func (s *Store) RecordIssueWithheld(ctx context.Context, tx *sql.Tx, rows []IssueWithheld) error {
	if len(rows) == 0 {
		return nil
	}
	keys := make([]string, len(rows))
	ids := make([]int64, len(rows))
	flags := make([]bool, len(rows))
	reasons := make([]string, len(rows))
	for i, r := range rows {
		keys[i], ids[i], flags[i], reasons[i] = r.Key, r.ID, r.Withheld, r.Reason
	}
	_, err := tx.ExecContext(ctx, `
		WITH t AS (
			-- A duplicate key withholds if any copy does.
			SELECT DISTINCT ON (k) k, i, w, r
			FROM unnest($1::text[], $2::bigint[], $3::boolean[], $4::text[]) AS u (k, i, w, r)
			ORDER BY k, w DESC
		)
		INSERT INTO factory_private.issue_withheld (issue_key, issue_id, withheld, reason, changed_at)
		SELECT t.k, t.i, t.w, t.r, $5::timestamptz
		FROM t LEFT JOIN factory_private.issue_withheld AS cur ON cur.issue_key = t.k
		WHERE cur.issue_key IS NULL OR (cur.issue_id, cur.withheld, cur.reason) IS DISTINCT FROM (t.i, t.w, t.r)
		ON CONFLICT (issue_key) DO UPDATE
		SET issue_id = EXCLUDED.issue_id, withheld = EXCLUDED.withheld,
			reason = EXCLUDED.reason, changed_at = EXCLUDED.changed_at`,
		pq.Array(keys), pq.Array(ids), pq.Array(flags), pq.Array(reasons), s.now())
	return err
}

// UnseenIssueKeys lists the published keys of project, other than archived
// ones, that are not in seen: issues that left the board.
func (s *Store) UnseenIssueKeys(ctx context.Context, project string, seen []string) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT issue_key FROM factory_private.issue_withheld
		WHERE NOT withheld AND reason <> 'archived' AND starts_with(issue_key, $1 || '-')
			AND NOT issue_key = ANY ($2::text[])
		ORDER BY issue_key`, project, pq.Array(seen))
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

// WithholdAbsentIssues withholds keys that are on neither the board nor the
// archive, such as an issue moved to another project (reason "absent").
func (s *Store) WithholdAbsentIssues(ctx context.Context, tx *sql.Tx, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `
		UPDATE factory_private.issue_withheld SET withheld = true, reason = 'absent', changed_at = $2
		WHERE issue_key = ANY ($1::text[]) AND NOT withheld`, pq.Array(keys), s.now())
	return err
}

// PlannerRedactTimeout bounds one run's redaction (HOME-1408). A run with
// 600 open issues takes 30 to 100 ms.
var PlannerRedactTimeout = 5 * time.Second

// PlannerRedactRetry is how long a run whose redaction failed waits before
// the sweep tries it again; the other stale runs go first meanwhile.
const PlannerRedactRetry = 15 * time.Minute

// RedactStalePlannerSnapshots redacts up to batch due planner snapshots
// again whose issues' withheld flags changed (HOME-1169, HOME-1408), and
// returns how many runs it tried. Each run is its own short transaction
// with a statement timeout, outside the writer's transaction, and takes
// the planner_run row lock before the snapshot's. A run that fails is
// deferred for PlannerRedactRetry and its error returned; the rest go on.
func (s *Store) RedactStalePlannerSnapshots(ctx context.Context, batch int) (int, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT public.factory_reader_stale_runs($1)`, batch)
	if err != nil {
		return 0, err
	}
	var runs []string
	for rows.Next() {
		var run string
		if err := rows.Scan(&run); err != nil {
			rows.Close()
			return 0, err
		}
		runs = append(runs, run)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	var errs []error
	for _, run := range runs {
		if err := s.redactPlannerRun(ctx, run); err != nil {
			if ctx.Err() != nil {
				return len(runs), ctx.Err()
			}
			errs = append(errs, fmt.Errorf("planner run %s: %w", run, err))
			if _, err := s.DB.ExecContext(ctx, `UPDATE factory_private.planner_snapshot
				SET redact_after = now() + make_interval(secs => $2) WHERE run_id = $1`,
				run, PlannerRedactRetry.Seconds()); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return len(runs), errors.Join(errs...)
}

func (s *Store) redactPlannerRun(ctx context.Context, run string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`SET LOCAL statement_timeout = %d`, PlannerRedactTimeout.Milliseconds())); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `SELECT public.factory_reader_redact_run($1)`, run); err != nil {
		return err
	}
	return tx.Commit()
}
