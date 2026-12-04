package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/lib/pq"

	"github.com/jomcgi/homelab/projects/factory/connector/planner"
)

// Fix verdicts (HOME-1522, connector/fix-verdicts.md): one row for each
// filed delivery-metrics fix, from its baseline to its final verdict.

// FixVerdictRow is one fix in the delivery-metrics snapshot. State is
// filed, merged, observing, decided or dropped. Before and After are null
// when the window has no data.
type FixVerdictRow struct {
	Issue       string   `json:"issue"`
	Fingerprint string   `json:"fingerprint"`
	Metric      string   `json:"metric"`
	State       string   `json:"state"`
	Before      *float64 `json:"before"`
	After       *float64 `json:"after"`
	Verdict     string   `json:"verdict,omitempty"`
	Reason      string   `json:"reason,omitempty"`
}

// fixVerdictRows bounds the fix_verdicts list of the snapshot: the open
// fixes first, then the newest decided ones.
const fixVerdictRows = 20

// FixVerdicts lists the project's fixes for the delivery-metrics snapshot.
// The planner reads it before it files a fix.
func (s *Store) FixVerdicts(ctx context.Context, project string) ([]FixVerdictRow, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT issue_key, fingerprint, metric, state, baseline, after_value,
 coalesce(verdict, ''), coalesce(reason, dropped_reason, '')
 FROM fix_verdict WHERE project = $1
 ORDER BY state IN ('decided', 'dropped'), coalesce(decided_at, filed_at) DESC, issue_key LIMIT $2`, project, fixVerdictRows)
	if err != nil {
		return nil, fmt.Errorf("fix verdicts: %w", err)
	}
	defer rows.Close()
	out := []FixVerdictRow{}
	for rows.Next() {
		var r FixVerdictRow
		var before, after sql.NullFloat64
		if err := rows.Scan(&r.Issue, &r.Fingerprint, &r.Metric, &r.State, &before, &after, &r.Verdict, &r.Reason); err != nil {
			return nil, err
		}
		r.Before, r.After = nullFloat(before), nullFloat(after)
		out = append(out, r)
	}
	return out, rows.Err()
}

func nullFloat(v sql.NullFloat64) *float64 {
	if !v.Valid {
		return nil
	}
	return ptr(v.Float64)
}

// MetricsWindowFor reads one window of merged PRs in [from, to) with the
// delivery-metrics code, so a fix's baseline and its after window are
// measured the same way.
func (s *Store) MetricsWindowFor(ctx context.Context, project string, from, to time.Time) (MetricsWindow, error) {
	items, truncated, err := s.mergedItems(ctx, project, from, to, metricsScan)
	if err != nil {
		return MetricsWindow{}, err
	}
	w := window("fix", from, to, items, 0)
	w.Truncated = truncated
	return w, nil
}

// FixMetricValue reads a planner.FixMetrics metric from a window. It is
// nil when the window has no data for it.
func FixMetricValue(w MetricsWindow, metric string) *float64 {
	tokens := func(t TokenStats) *float64 {
		if t.InputMean == nil || t.OutputMean == nil {
			return nil
		}
		return ptr(*t.InputMean + *t.OutputMean)
	}
	switch metric {
	case "start_to_merge_hours_p50":
		return w.StartToMergeHours.P50
	case "start_to_merge_hours_p90":
		return w.StartToMergeHours.P90
	case "reviews_per_pr_mean":
		return w.ReviewsPerPRMean
	case "first_pass_rate":
		return w.FirstPassRate
	case "rebase_rounds_mean":
		return w.RebaseRoundsMean
	case "ci_fix_rounds_mean":
		return w.CIFixRoundsMean
	case "change_failure_rate":
		return w.ChangeFailureRate
	case "coder_tokens_mean":
		return tokens(w.CoderTokens)
	case "reviewer_tokens_mean":
		return tokens(w.ReviewerTokens)
	}
	return nil
}

// FixBaseline is a fix's metric before filing.
type FixBaseline struct {
	Value    *float64
	Sample   int
	From, To time.Time
}

// MeasureFix reads a metric over [from, to).
func (s *Store) MeasureFix(ctx context.Context, project, metric string, from, to time.Time) (FixBaseline, error) {
	w, err := s.MetricsWindowFor(ctx, project, from, to)
	if err != nil {
		return FixBaseline{}, err
	}
	return FixBaseline{Value: FixMetricValue(w, metric), Sample: w.Merged, From: from, To: to}, nil
}

// FixRecord is what filing records for a fix.
type FixRecord struct {
	Issue                string
	IssueID              int64
	Project, Fingerprint string
	Metric, Cause        string
	Baseline             FixBaseline
	FiledAt              time.Time
}

// RecordFix inserts a filed fix once. A retry after a lost response
// changes nothing.
func RecordFix(ctx context.Context, tx *sql.Tx, r FixRecord) error {
	var baseline sql.NullFloat64
	if r.Baseline.Value != nil {
		baseline = sql.NullFloat64{Float64: *r.Baseline.Value, Valid: true}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO fix_verdict (issue_key, issue_id, project, fingerprint, metric, cause,
 baseline, baseline_sample, baseline_from, baseline_to, filed_at)
 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11) ON CONFLICT (issue_key) DO NOTHING`,
		r.Issue, r.IssueID, r.Project, r.Fingerprint, r.Metric, r.Cause, baseline, r.Baseline.Sample,
		r.Baseline.From, r.Baseline.To, r.FiledAt)
	return err
}

// invariant: HOME-1522-3
// FixAdmission is a fingerprint's verdict history at filing time.
type FixAdmission struct {
	// Pending: a fix with this fingerprint has no verdict yet and was not
	// dropped.
	Pending bool
	// RejectedCauses holds planner.CauseKey of each rejected cause.
	RejectedCauses map[string]bool
}

// FixAdmissions reads the verdict history of each fingerprint.
func FixAdmissions(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, fingerprints []string,
) (map[string]FixAdmission, error) {
	out := map[string]FixAdmission{}
	if len(fingerprints) == 0 {
		return out, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT fingerprint, state, coalesce(verdict, ''), cause FROM fix_verdict
 WHERE fingerprint = ANY($1::text[])`, pq.Array(fingerprints))
	if err != nil {
		return nil, fmt.Errorf("fix admissions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var fp, state, verdict, cause string
		if err := rows.Scan(&fp, &state, &verdict, &cause); err != nil {
			return nil, err
		}
		a := out[fp]
		if a.RejectedCauses == nil {
			a.RejectedCauses = map[string]bool{}
		}
		switch {
		case state == "filed" || state == "merged" || state == "observing":
			a.Pending = true
		case verdict == planner.FixRejected:
			a.RejectedCauses[planner.CauseKey(cause)] = true
		}
		out[fp] = a
	}
	return out, rows.Err()
}

// Admits applies the filing rules to a fix proposal: no fingerprint with a
// pending verdict, and a rejected fingerprint only with a new cause.
func (a FixAdmission) Admits(cause string) bool {
	return !a.Pending && !a.RejectedCauses[planner.CauseKey(cause)]
}
