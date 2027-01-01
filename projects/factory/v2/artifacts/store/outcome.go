package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/outcome"
	"github.com/lib/pq"
)

// SyncMerges advances the watermark only after every page of GitHub results
// has been read. The same review ID or merge node can appear on many polls.
func (s *Store) SyncMerges(ctx context.Context, b outcome.MergeBatch) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, m := range b.Merges {
		if m.NodeID == "" || m.Repo == "" || m.Branch != "main" || m.PRNumber <= 0 || m.MergeSHA == "" || m.MergedAt.IsZero() {
			return ErrInvalidInput
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO factory_v2.outcome_merge AS m
 (node_id,repo,branch,pr_number,merge_sha,issue_key,author_login,is_factory,merged_at,review_rounds,ci_fix_rounds,start_to_merge_seconds,rebase_rounds,coder_tokens,reviewer_tokens,reverts_pr,reverts_sha)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,nullif($16,0),nullif($17,''))
 ON CONFLICT(node_id) DO UPDATE SET issue_key=excluded.issue_key, is_factory=excluded.is_factory,
 reverts_pr=excluded.reverts_pr,reverts_sha=excluded.reverts_sha,
 review_rounds=excluded.review_rounds,ci_fix_rounds=excluded.ci_fix_rounds,
 start_to_merge_seconds=coalesce(excluded.start_to_merge_seconds,m.start_to_merge_seconds),
 rebase_rounds=excluded.rebase_rounds,coder_tokens=coalesce(excluded.coder_tokens,m.coder_tokens),
 reviewer_tokens=coalesce(excluded.reviewer_tokens,m.reviewer_tokens)`, m.NodeID, m.Repo, m.Branch, m.PRNumber, m.MergeSHA, m.IssueKey, m.AuthorLogin, m.IsFactory, m.MergedAt, m.ReviewRounds, m.CIFixRounds, m.StartToMergeSeconds, m.RebaseRounds, m.CoderTokens, m.ReviewerTokens, m.RevertsPR, m.RevertsSHA)
		if err != nil {
			return err
		}
	}
	for _, h := range b.StepIns {
		if h.StepInID == "" || h.OccurredAt.IsZero() {
			return ErrInvalidInput
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO factory_v2.human_step_in(step_in_id,kind,issue_key,pr_number,actor,occurred_at)
 VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`, h.StepInID, h.Kind, h.IssueKey, h.PRNumber, h.Actor, h.OccurredAt)
		if err != nil {
			return err
		}
	}
	if !b.SyncedThrough.IsZero() {
		// A newer page may contain a revert of a PR on an older page.
		// Resolve both kinds of reference before publishing the watermark.
		_, err = tx.ExecContext(ctx, `UPDATE factory_v2.outcome_merge m SET reverted_at=r.first_revert
 FROM (SELECT original.node_id, min(rev.merged_at) AS first_revert
 FROM factory_v2.outcome_merge rev JOIN factory_v2.outcome_merge original
 ON original.repo=rev.repo AND original.merged_at<rev.merged_at
 AND (original.pr_number=rev.reverts_pr OR original.merge_sha=rev.reverts_sha)
 WHERE rev.reverts_pr IS NOT NULL OR rev.reverts_sha IS NOT NULL
 GROUP BY original.node_id) r
 WHERE m.node_id=r.node_id AND (m.reverted_at IS NULL OR m.reverted_at>r.first_revert)`)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO factory_v2.scheduled_pass_run(turn_id,pass_name,bucket,status,items_processed,applied_at)
 VALUES($1,'escaped-defect-scan',$2,'synced',$3,$4) ON CONFLICT DO NOTHING`, "sync/"+b.SyncedThrough.UTC().Format(time.RFC3339Nano), b.SyncedThrough.UTC().Format(time.RFC3339), len(b.Merges), b.SyncedThrough)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) NextDueScan(ctx context.Context, now time.Time) (*outcome.DueEscapeScan, error) {
	var d outcome.DueEscapeScan
	err := s.DB.QueryRowContext(ctx, `SELECT m.node_id,m.repo,m.branch,m.merge_sha,m.issue_key,m.merged_at,
 coalesce(sc.checked_until,m.merged_at),coalesce(sc.checked_sha,''),coalesce(sc.failures,0),
 coalesce(sc.scan_until,least($1::timestamptz,m.merged_at+interval '336 hours'))
 FROM factory_v2.outcome_merge m LEFT JOIN factory_v2.escape_scan sc USING(node_id)
 WHERE m.is_factory AND m.merged_at >= $2 AND (sc.retry_at IS NULL OR sc.retry_at <= $3)
 AND (sc.scan_until IS NOT NULL OR
 (coalesce(sc.checked_until,m.merged_at)<m.merged_at+interval '336 hours' AND
 (coalesce(sc.checked_until,m.merged_at)+interval '24 hours'<=$1 OR m.merged_at+interval '336 hours'<=$1)))
 ORDER BY greatest(sc.retry_at,coalesce(sc.checked_until,m.merged_at)),m.node_id LIMIT 1`,
		now.Add(-outcome.EscapeLag), now.Add(-outcome.EscapeBackfill), now).Scan(&d.NodeID, &d.Repo, &d.Branch, &d.MergeSHA, &d.IssueKey, &d.MergedAt, &d.Since, &d.SinceSHA, &d.Failures, &d.Until)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &d, err
}

func (s *Store) BoundScan(ctx context.Context, id string, b outcome.ScanBound) error {
	if b.Since.IsZero() || b.Until.Before(b.Since) {
		return ErrInvalidInput
	}
	r, err := s.DB.ExecContext(ctx, `INSERT INTO factory_v2.escape_scan AS sc(node_id,checked_until,scan_until) VALUES($1,$2,$3)
 ON CONFLICT(node_id) DO UPDATE SET scan_until=excluded.scan_until,updated_at=now()
 WHERE sc.checked_until=excluded.checked_until AND (sc.scan_until IS NULL OR sc.scan_until=excluded.scan_until)`, id, b.Since, b.Until)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return ErrConflict
	}
	return nil
}

func (s *Store) CommitScan(ctx context.Context, id string, p outcome.ScanPage) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	r, err := tx.ExecContext(ctx, `UPDATE factory_v2.escape_scan SET checked_until=$2,checked_sha=$3,
 scan_until=CASE WHEN $4 THEN NULL ELSE scan_until END,failures=0,retry_at=NULL,partial=partial OR $5,updated_at=now()
 WHERE node_id=$1 AND scan_until >= $2 AND (NOT $4 OR scan_until=$2)
 AND (checked_until<$2 OR checked_until=$2 AND ($4 OR checked_sha<=$3))`, id, p.Next, p.NextSHA, p.Done, p.Partial)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		var replay bool
		if err := tx.QueryRowContext(ctx, `SELECT checked_until=$2 AND checked_sha=$3 AND scan_until IS NULL FROM factory_v2.escape_scan WHERE node_id=$1`, id, p.Next, p.NextSHA).Scan(&replay); err != nil {
			return err
		}
		if replay {
			return nil
		}
		return ErrConflict
	}
	for _, f := range p.Found {
		if f.NodeID != id || f.Behaviour == "" || f.FixSHA == "" || f.FixedAt.After(p.Next) {
			return ErrInvalidInput
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO factory_v2.escaped_defect(node_id,behaviour,fix_sha,fixed_at,subject,paths,rule)
 VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING`, id, f.Behaviour, f.FixSHA, f.FixedAt, f.Subject, pq.Array(f.Paths), f.Rule)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) FailScan(ctx context.Context, id string, f outcome.ScanFailure) error {
	if f.RetryAt.IsZero() {
		return ErrInvalidInput
	}
	_, err := s.DB.ExecContext(ctx, `UPDATE factory_v2.escape_scan SET failures=CASE WHEN $3 THEN failures ELSE failures+1 END,retry_at=$2,updated_at=now()
 WHERE node_id=$1 AND scan_until IS NOT NULL AND retry_at IS DISTINCT FROM $2`, id, f.RetryAt, f.DeferOnly)
	return err
}

type fixWriter interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func fileFix(ctx context.Context, db fixWriter, f outcome.FixRecord) error {
	if f.IssueKey == "" || f.IssueID <= 0 || f.Project != "HOME" || f.Fingerprint == "" || f.Cause == "" || metricSQL[f.Metric] == "" || f.FiledAt.IsZero() || !f.BaselineFrom.Before(f.BaselineTo) {
		return ErrInvalidInput
	}
	_, err := db.ExecContext(ctx, `INSERT INTO factory_v2.fix_verdict(issue_key,project,fingerprint,metric,cause,issue_id,baseline,baseline_sample,baseline_from,baseline_to,filed_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) ON CONFLICT(issue_key) DO NOTHING`, f.IssueKey, f.Project, f.Fingerprint, f.Metric, f.Cause, f.IssueID, f.Baseline, f.BaselineSample, f.BaselineFrom, f.BaselineTo, f.FiledAt)
	return err
}
func (s *Store) FileFix(ctx context.Context, f outcome.FixRecord) error { return fileFix(ctx, s.DB, f) }

func (s *Store) ListFixes(ctx context.Context, project, fingerprint string, due *time.Time, limit int) ([]outcome.FixRecord, error) {
	if limit < 1 || limit > 500 {
		return nil, ErrInvalidInput
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT row_to_json(f) FROM factory_v2.fix_verdict f
 WHERE ($1='' OR project=$1) AND ($2='' OR fingerprint=$2) AND
 ($3::timestamptz IS NULL OR ((checked_at IS NULL OR checked_at<=$3) AND
 (state IN ('filed','merged','observing') OR (state='decided' AND commented_at IS NULL))))
 ORDER BY CASE WHEN $3::timestamptz IS NOT NULL THEN checked_at END NULLS FIRST,updated_at DESC,issue_key LIMIT $4`, project, fingerprint, due, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []outcome.FixRecord
	for rows.Next() {
		var raw []byte
		var r outcome.FixRecord
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, err
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

func (s *Store) FindMergedPR(ctx context.Context, key string) (*outcome.MergedFixPR, error) {
	var p outcome.MergedFixPR
	err := s.DB.QueryRowContext(ctx, `SELECT pr_number,merge_sha,merged_at FROM factory_v2.outcome_merge
 WHERE issue_key=$1 ORDER BY merged_at,pr_number LIMIT 1`, key).Scan(&p.Number, &p.MergeSHA, &p.MergedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &p, err
}

func (s *Store) IsPRReverted(ctx context.Context, pr int) (bool, error) {
	var reverted bool
	err := s.DB.QueryRowContext(ctx, `SELECT reverted_at IS NOT NULL FROM factory_v2.outcome_merge WHERE pr_number=$1`, pr).Scan(&reverted)
	return reverted, err
}

const lastSyncSQL = `SELECT max(applied_at) FROM factory_v2.scheduled_pass_run WHERE pass_name='escaped-defect-scan' AND status='synced'`

func (s *Store) Settlement(ctx context.Context, key string) (outcome.FixSettlementStatus, error) {
	var st outcome.FixSettlementStatus
	err := s.DB.QueryRowContext(ctx, `SELECT coalesce(m.reverted_at<=f.window_end,false),
 coalesce((`+lastSyncSQL+`)>=f.window_end,false),
 EXISTS(SELECT 1 FROM factory_v2.fix_verdict p WHERE p.project=f.project AND p.metric=f.metric AND p.issue_key<>f.issue_key
 AND p.rolled_out_at BETWEEN f.baseline_from AND f.window_end),
 (SELECT count(*) FROM factory_v2.fix_verdict p WHERE p.project=f.project AND p.metric=f.metric AND p.issue_key<>f.issue_key
 AND p.state='merged' AND p.merged_at<=f.window_end)
 FROM factory_v2.fix_verdict f JOIN factory_v2.outcome_merge m ON m.pr_number=f.pr_number AND m.merge_sha=f.merge_sha
 WHERE f.issue_key=$1 AND f.state='observing'`, key).Scan(&st.RevertedInWindow, &st.RevertScanDone, &st.SupersededByPeer, &st.UnverifiedPeers)
	return st, err
}

// Only these fixed expressions enter the query. Missing observations stay NULL.
var metricSQL = map[string]string{
	"start_to_merge_hours_p50": "percentile_cont(0.5) WITHIN GROUP (ORDER BY start_to_merge_seconds) / 3600, count(start_to_merge_seconds)",
	"start_to_merge_hours_p90": "percentile_cont(0.9) WITHIN GROUP (ORDER BY start_to_merge_seconds) / 3600, count(start_to_merge_seconds)",
	"reviews_per_pr_mean":      "avg(review_rounds+1), count(review_rounds)",
	"first_pass_rate":          "avg((review_rounds=0)::int), count(review_rounds)",
	"rebase_rounds_mean":       "avg(rebase_rounds), count(rebase_rounds)",
	"ci_fix_rounds_mean":       "avg(ci_fix_rounds), count(ci_fix_rounds)",
	"change_failure_rate":      "avg((reverted_at IS NOT NULL)::int), count(reverted_at IS NOT NULL)",
	"coder_tokens_mean":        "avg(coder_tokens), count(coder_tokens)",
	"reviewer_tokens_mean":     "avg(reviewer_tokens), count(reviewer_tokens)",
}

func (s *Store) MeasureMetric(ctx context.Context, project, metric string, from, to time.Time) (outcome.MetricMeasurement, error) {
	var m outcome.MetricMeasurement
	expr := metricSQL[metric]
	if expr == "" || project != "HOME" || from.IsZero() || !to.After(from) {
		return m, ErrInvalidInput
	}
	err := s.DB.QueryRowContext(ctx, `SELECT `+expr+` FROM factory_v2.outcome_merge WHERE is_factory AND merged_at BETWEEN $1 AND $2`, from, to).Scan(&m.Value, &m.Sample)
	return m, err
}

func (s *Store) TransitionFix(ctx context.Context, key string, t outcome.Transition) (bool, error) {
	var q string
	args := []any{key}
	switch t.Action {
	case "mark_merged":
		if t.PR.Number <= 0 || t.PR.MergeSHA == "" || t.PR.MergedAt.IsZero() {
			return false, ErrInvalidInput
		}
		q = `state='merged',pr_number=$2,merge_sha=$3,merged_at=$4 WHERE issue_key=$1 AND state='filed'`
		args = append(args, t.PR.Number, t.PR.MergeSHA, t.PR.MergedAt)
	case "mark_dropped":
		if (t.FromState != "filed" && t.FromState != "merged") || t.Reason == "" {
			return false, ErrInvalidInput
		}
		q = `state='dropped',dropped_reason=$3 WHERE issue_key=$1 AND state=$2`
		args = append(args, t.FromState, t.Reason)
	case "mark_observing":
		if t.Revision == "" || t.At.IsZero() || !t.WindowEnd.After(t.At) {
			return false, ErrInvalidInput
		}
		q = `state='observing',rolled_out_at=$2,live_revision=$3,window_end=$4 WHERE issue_key=$1 AND state='merged' AND merged_at<=$2`
		args = append(args, t.At, t.Revision, t.WindowEnd)
	case "extend_window":
		q = `window_end=$3 WHERE issue_key=$1 AND state='observing' AND window_end=$2 AND $3::timestamptz=window_end+interval '24 hours' AND $3<=rolled_out_at+interval '168 hours'`
		args = append(args, t.ExpectedWindowEnd, t.WindowEnd)
	case "write_verdict_once":
		if t.Outcome.Extend || t.Outcome.Reason == "" || t.At.Before(t.ExpectedWindowEnd.Add(time.Hour)) || !slices.Contains([]string{"accepted", "rejected", "inconclusive"}, t.Outcome.Verdict) {
			return false, ErrInvalidInput
		}
		q = `state='decided',verdict=$3,reason=$4,baseline=$5,baseline_sample=$6,after_value=$7,after_sample=$8,decided_at=$9
 WHERE issue_key=$1 AND state='observing' AND window_end=$2`
		args = append(args, t.ExpectedWindowEnd, t.Outcome.Verdict, t.Outcome.Reason, t.Before.Value, t.Before.Sample, t.After.Value, t.After.Sample, t.At)
	case "mark_commented":
		q = `commented_at=$2 WHERE issue_key=$1 AND state='decided' AND commented_at IS NULL`
		args = append(args, t.At)
	case "touch_checked":
		q = `checked_at=greatest(checked_at,$2) WHERE issue_key=$1`
		args = append(args, t.At)
	default:
		return false, ErrInvalidInput
	}
	result, err := s.DB.ExecContext(ctx, "UPDATE factory_v2.fix_verdict SET updated_at=now(),"+q, args...)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

// RecordPassRun commits the terminal receipt, cooldowns, replay links and
// filed fixes together. A retry cannot replace staged evidence or a receipt.
func (s *Store) RecordPassRun(ctx context.Context, r outcome.PassRun) (bool, error) {
	if r.TurnID == "" || r.PassName == "" || r.Status == "" || r.ItemsCreated < 0 || r.ItemsProcessed < 0 || r.ItemsSkipped < 0 {
		return false, ErrInvalidInput
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO factory_v2.scheduled_pass_run AS run
 (turn_id,pass_name,bucket,status,skip_reason,input_digest,evidence_json,outcome_json,items_processed,items_created,items_skipped,applied_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,CASE WHEN $4='staged' THEN NULL ELSE now() END)
 ON CONFLICT(turn_id) DO UPDATE SET status=excluded.status,skip_reason=excluded.skip_reason,
 outcome_json=excluded.outcome_json,items_processed=excluded.items_processed,items_created=excluded.items_created,
 items_skipped=excluded.items_skipped,applied_at=now()
 WHERE run.pass_name=excluded.pass_name AND run.bucket=excluded.bucket AND run.status='staged' AND excluded.status<>'staged'`,
		r.TurnID, r.PassName, r.Bucket, r.Status, r.SkipReason, r.InputDigest, nullableJSON(r.Evidence), nullableJSON(r.Outcome), r.ItemsProcessed, r.ItemsCreated, r.ItemsSkipped)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	// Start the judgment clock only for the frozen candidates of a successful
	// turn. Link proposals below in this same transaction.
	if len(r.ShownEscapeKeys) > 0 {
		if r.PassName != "delivery-metrics" || r.Status != "completed" || nullableJSON(r.Evidence) != nil {
			return false, ErrInvalidInput
		}
		_, err = tx.ExecContext(ctx, `UPDATE factory_v2.escaped_defect d SET shown_at=coalesce(d.shown_at,now())
 FROM factory_v2.scheduled_pass_run r,
 jsonb_array_elements(r.evidence_json->'outcome_auditor'->'to_judge') AS candidate
 WHERE r.turn_id=$1 AND candidate->>'key'=ANY($2)
 AND d.node_id=candidate->>'node_id' AND d.behaviour=candidate->>'behaviour' AND d.rule='candidate'`, r.TurnID, pq.Array(r.ShownEscapeKeys))
		if err != nil {
			return false, err
		}
	}
	for _, p := range r.Proposals {
		if p.IssueID <= 0 || p.IssueKey == "" || p.Fingerprint == "" || r.Status != "completed" {
			return false, ErrInvalidInput
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO factory_v2.pass_proposal(turn_id,pass_name,fingerprint,issue_key,issue_id,disposition)
 VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`, r.TurnID, r.PassName, p.Fingerprint, p.IssueKey, p.IssueID, p.Disposition)
		if err != nil {
			return false, err
		}
		if p.Fix != nil {
			if p.Fix.IssueKey != p.IssueKey || p.Fix.Fingerprint != p.Fingerprint || p.Fix.IssueID != p.IssueID {
				return false, ErrInvalidInput
			}
			if err := fileFix(ctx, tx, *p.Fix); err != nil {
				return false, err
			}
		}
		if key, ok := strings.CutPrefix(p.Fingerprint, outcome.EscapeFingerprintPrefix); ok {
			_, err = tx.ExecContext(ctx, `UPDATE factory_v2.escaped_defect d SET replay_proposal_key=$1 FROM factory_v2.outcome_merge m
 WHERE m.node_id=d.node_id AND m.pr_number::text||'-'||d.behaviour=$2 AND d.rule='candidate'
 AND d.shown_at IS NOT NULL AND d.replay_proposal_key IS NULL`, p.IssueKey, key)
			if err != nil {
				return false, err
			}
		}
	}
	return true, tx.Commit()
}

func nullableJSON(raw json.RawMessage) any {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return string(raw)
}

func (s *Store) GetPassRun(ctx context.Context, turn string) (*outcome.PassRun, error) {
	var r outcome.PassRun
	var evidence, result []byte
	err := s.DB.QueryRowContext(ctx, `SELECT turn_id,pass_name,bucket,status,skip_reason,input_digest,evidence_json,outcome_json,
 items_processed,items_created,items_skipped,created_at FROM factory_v2.scheduled_pass_run WHERE turn_id=$1`, turn).
		Scan(&r.TurnID, &r.PassName, &r.Bucket, &r.Status, &r.SkipReason, &r.InputDigest, &evidence, &result, &r.ItemsProcessed, &r.ItemsCreated, &r.ItemsSkipped, &r.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	r.Evidence = evidence
	r.Outcome = result
	return &r, err
}

func (s *Store) GetPassState(ctx context.Context, name string) (outcome.PassState, error) {
	st := outcome.PassState{Fingerprints: map[string]time.Time{}}
	err := s.DB.QueryRowContext(ctx, `SELECT max(created_at),count(*) FILTER(WHERE created_at>=now()-interval '24 hours'),
 count(*) FILTER(WHERE created_at>=now()-interval '168 hours') FROM factory_v2.scheduled_pass_run
 WHERE pass_name=$1 AND status NOT LIKE 'skipped:%'`, name).Scan(&st.LastRun, &st.Runs24h, &st.Runs7d)
	if err != nil {
		return st, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT fingerprint,max(created_at),count(*) FILTER(WHERE created_at>=now()-interval '24 hours'),
 count(*) FILTER(WHERE created_at>=now()-interval '168 hours'),count(*) FILTER(WHERE created_at>=now()-interval '24 hours' AND disposition='delegate')
 FROM factory_v2.pass_proposal WHERE pass_name=$1 AND created_at>=now()-interval '720 hours' GROUP BY fingerprint`, name)
	if err != nil {
		return st, err
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var at time.Time
		var d, w, delegated int
		if err := rows.Scan(&k, &at, &d, &w, &delegated); err != nil {
			return st, err
		}
		st.Fingerprints[k] = at
		st.Created24h += d
		st.Created7d += w
		st.Delegated24h += delegated
	}
	return st, rows.Err()
}

func (s *Store) OutcomeSummary(ctx context.Context, now time.Time) (outcome.Summary, error) {
	a := outcome.Summary{DefectCounts: map[string]int{}}
	err := s.DB.QueryRowContext(ctx, `SELECT (`+lastSyncSQL+`),
 (SELECT count(*) FROM factory_v2.human_step_in WHERE occurred_at BETWEEN $1 AND $2),
 count(DISTINCT coalesce(nullif(issue_key,''),node_id)) FROM factory_v2.outcome_merge
 WHERE is_factory AND merged_at BETWEEN $1 AND $2`, now.Add(-7*24*time.Hour), now).Scan(&a.SyncedThrough, &a.StepIns7d, &a.FactoryMerges7d)
	if err != nil {
		return a, err
	}
	if a.FactoryMerges7d > 0 {
		rate := float64(a.StepIns7d) / float64(a.FactoryMerges7d)
		a.StepInsPerMergedItem = &rate
	}
	if err := s.escapeWeeks(ctx, &a, now); err != nil {
		return a, err
	}
	a.FixVerdicts, err = s.ListFixes(ctx, "HOME", "", nil, 40)
	if err != nil {
		return a, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT state,coalesce(verdict,''),count(*) FROM factory_v2.fix_verdict GROUP BY 1,2 ORDER BY 1,2`)
	if err != nil {
		return a, err
	}
	defer rows.Close()
	for rows.Next() {
		var v outcome.VerdictCount
		if err := rows.Scan(&v.State, &v.Verdict, &v.Count); err != nil {
			return a, err
		}
		a.VerdictCounts = append(a.VerdictCounts, v)
	}
	if err := rows.Err(); err != nil {
		return a, err
	}
	rows, err = s.DB.QueryContext(ctx, `SELECT pass_name,bucket,status FROM factory_v2.scheduled_pass_run
 WHERE status IN ('failed','timed_out') AND created_at>=$1 ORDER BY created_at DESC LIMIT 30`, now.Add(-7*24*time.Hour))
	if err != nil {
		return a, err
	}
	defer rows.Close()
	for rows.Next() {
		var r outcome.FailedRun
		if err := rows.Scan(&r.PassName, &r.Bucket, &r.Status); err != nil {
			return a, err
		}
		a.FailedRuns = append(a.FailedRuns, r)
	}
	if err := rows.Err(); err != nil {
		return a, err
	}
	rows, err = s.DB.QueryContext(ctx, `SELECT pr_number FROM factory_v2.outcome_merge WHERE reverted_at>=$1 ORDER BY reverted_at DESC LIMIT 30`, now.Add(-7*24*time.Hour))
	if err != nil {
		return a, err
	}
	defer rows.Close()
	for rows.Next() {
		var pr int
		if err := rows.Scan(&pr); err != nil {
			return a, err
		}
		a.Reverts = append(a.Reverts, pr)
	}
	return a, rows.Err()
}

func (s *Store) escapeWeeks(ctx context.Context, a *outcome.Summary, now time.Time) error {
	rows, err := s.DB.QueryContext(ctx, `SELECT m.node_id,m.merged_at,m.pr_number,m.merge_sha,
 coalesce(sc.checked_until>=m.merged_at+interval '336 hours' AND sc.scan_until IS NULL,false),coalesce(sc.partial,false),
 coalesce(d.behaviour,''),coalesce(d.fix_sha,''),d.fixed_at,coalesce(d.subject,''),d.paths,coalesce(d.rule,''),d.shown_at,d.replay_proposal_key IS NOT NULL
 FROM factory_v2.outcome_merge m LEFT JOIN factory_v2.escape_scan sc USING(node_id)
 LEFT JOIN factory_v2.escaped_defect d USING(node_id)
 WHERE m.is_factory AND m.merged_at>=date_trunc('week',$1::timestamptz AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'
 ORDER BY m.merged_at DESC,m.node_id,d.fixed_at DESC,d.behaviour`, now.Add(-outcome.EscapeBackfill))
	if err != nil {
		return err
	}
	defer rows.Close()
	var lastID, week string
	var merges []outcome.WeeklyMergeScanRecord
	var unshown []outcome.Defect
	finish := func() {
		if len(merges) == 0 {
			return
		}
		summary := outcome.ComputeWeeklyEscapeSummary(week, merges)
		a.EscapeWeeks = append(a.EscapeWeeks, summary)
		if a.EscapeRate == nil {
			a.EscapeRate = summary.EscapeRate
		}
		merges = nil
	}
	for rows.Next() {
		var m outcome.WeeklyMergeScanRecord
		var d outcome.Defect
		var fixed, shown sql.NullTime
		var filed bool
		if err := rows.Scan(&d.NodeID, &m.MergedAt, &d.PRNumber, &d.MergeSHA, &m.ScanComplete, &m.Partial, &d.Behaviour, &d.FixSHA, &fixed, &d.Subject, pq.Array(&d.Paths), &d.Rule, &shown, &filed); err != nil {
			return err
		}
		if d.NodeID != lastID {
			at := m.MergedAt.UTC()
			monday := at.AddDate(0, 0, -(int(at.Weekday())+6)%7).Format(time.DateOnly)
			if week != monday {
				finish()
				week = monday
			}
			merges = append(merges, m)
			lastID = d.NodeID
		}
		if !fixed.Valid {
			continue
		}
		d.FixedAt = fixed.Time
		d.Key = outcome.EscapeKey(d.PRNumber, d.Behaviour)
		state := outcome.DeriveEscapeState(d.Rule, filed, shown.Time, now)
		a.DefectCounts[state]++
		rec := &merges[len(merges)-1]
		rec.DefectStates = append(rec.DefectStates, state)
		if len(a.RecentDefects) < 20 && d.FixedAt.After(now.Add(-7*24*time.Hour)) {
			a.RecentDefects = append(a.RecentDefects, d)
		}
		if state == outcome.EscapeStateCandidate && !shown.Valid {
			unshown = append(unshown, d)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	finish()
	// Drain the oldest unshown merges first so older merge weeks complete before leaving the backfill window.
	slices.Reverse(unshown)
	if len(unshown) > 30 {
		unshown = unshown[:30]
	}
	a.ToJudge = unshown
	return nil
}

// CollectUsage fills token counts only for the requested measurement window.
// A turn contributes only a usage blob named and hashed by its committed
// manifest. Missing usage stays NULL. An interrupted read can resume at the
// first merge without a total.
func (s *Store) CollectUsage(ctx context.Context, metric string, from, to time.Time, get func(context.Context, string) ([]byte, error)) error {
	var role string
	switch metric {
	case "coder_tokens_mean":
		role = "coder"
	case "reviewer_tokens_mean":
		role = "reviewer"
	default:
		return nil
	}
	if from.IsZero() || !to.After(from) || to.Sub(from) > 168*time.Hour {
		return ErrInvalidInput
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT m.node_id,b.s3_key,b.sha256,b.size_bytes
 FROM factory_v2.outcome_merge m
 JOIN factory_v2.turn_grant g ON g.role=$1 AND g.workflow_id=CASE WHEN $1='coder'
 THEN 'wi/homelab/HOME/'||m.issue_key ELSE 'pr-review/'||m.repo||'/'||m.pr_number::text END
 JOIN factory_v2.turn_commit c ON c.turn_id=g.turn_id AND c.committed_at<=m.merged_at
 JOIN factory_v2.turn_blob b ON b.turn_id=c.turn_id AND b.name='usage.json'
 WHERE m.is_factory AND m.merged_at BETWEEN $2 AND $3
 AND (CASE WHEN $1='coder' THEN m.coder_tokens ELSE m.reviewer_tokens END) IS NULL
 AND c.manifest_json->'artifacts' @> jsonb_build_array(jsonb_build_object('name',b.name,'sha256',b.sha256,'size',b.size_bytes))
 ORDER BY m.node_id,b.turn_id`, role, from, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	byMerge := map[string][]Blob{}
	for rows.Next() {
		var id string
		var blob Blob
		if err := rows.Scan(&id, &blob.S3Key, &blob.SHA256, &blob.SizeBytes); err != nil {
			return err
		}
		byMerge[id] = append(byMerge[id], blob)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for id, blobs := range byMerge {
		var total int64
		for _, blob := range blobs {
			if blob.SizeBytes > 64<<10 {
				return ErrInvalidInput
			}
			raw, err := get(ctx, blob.S3Key)
			if err != nil {
				return err
			}
			var usage struct {
				Input  int64 `json:"input_tokens"`
				Output int64 `json:"output_tokens"`
			}
			if int64(len(raw)) != blob.SizeBytes || fmt.Sprintf("%x", sha256.Sum256(raw)) != blob.SHA256 || json.Unmarshal(raw, &usage) != nil || usage.Input < 0 || usage.Output < 0 || usage.Input > 1<<40 || usage.Output > 1<<40 {
				return errors.New("invalid committed usage")
			}
			total += usage.Input + usage.Output
		}
		if total == 0 {
			continue
		}
		if _, err := s.DB.ExecContext(ctx, `UPDATE factory_v2.outcome_merge SET
 coder_tokens=CASE WHEN $2='coder' THEN $3 ELSE coder_tokens END,
 reviewer_tokens=CASE WHEN $2='reviewer' THEN $3 ELSE reviewer_tokens END WHERE node_id=$1`, id, role, total); err != nil {
			return err
		}
	}
	return nil
}
