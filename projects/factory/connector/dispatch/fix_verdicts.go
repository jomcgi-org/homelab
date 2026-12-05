package dispatch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/planner"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

// Fix verdicts (HOME-1522, connector/fix-verdicts.md, specs/fix_verdict).
// Each filed delivery-metrics fix moves through
//
//	filed ── merged ── observing ── decided
//	  │        │
//	  └────────┴── dropped (stopped, canceled or reverted before rollout)
//
// The window starts at the verified rollout: the first Argo CD deployment
// whose values revision and chart both hold the merge. The merge time never
// starts it.

// invariant: HOME-1522-1
// invariant: HOME-1522-2
// FixVerdicts configures the verdict step. Nil turns it off.
type FixVerdicts struct {
	Policy planner.FixPolicy
	// Chart is the chart directory that carries a fix to the cluster, such
	// as projects/factory/chart. Its write-back receipt names the source
	// commit of each chart version (github.ChartPublication).
	Chart string
	// NotMerged drops a fix that has not merged this long after filing, so
	// a stalled fix does not hold its fingerprint for ever.
	NotMerged time.Duration
}

// Release is the deployed state of the Argo CD Application that runs the
// factory: its sync and health now, and its deployment history.
type Release struct {
	Synced, Healthy bool
	// History is Argo CD's status.history, oldest first. Argo CD keeps 10.
	History []Deployment
}

// Deployment is one completed Argo CD sync: the chart version and the git
// revision of the values source.
type Deployment struct {
	Chart, Revision string
	DeployedAt      time.Time
}

// ReleaseReader reads the factory's Argo CD Application.
type ReleaseReader interface {
	Release(ctx context.Context) (*Release, error)
}

// fixGitHub is the GitHub reads the verdict step needs.
type fixGitHub interface {
	CompareCommits(ctx context.Context, repo, base, head string) (*github.CommitComparison, error)
	ChartPublication(ctx context.Context, repo, ref, chartDir string) (*github.ChartPublication, error)
}

const (
	// fixVerdictEvery spaces the checks of one fix. Argo CD keeps 10
	// deployments, about 2 hours on 2026-12-04, so a check every 10
	// minutes sees each rollout's first deployment.
	fixVerdictEvery = 10 * time.Minute
	fixVerdictBatch = 5
)

type fixRow struct {
	key, project, metric, cause, state string
	issueID                            sql.NullInt64
	baseline                           sql.NullFloat64
	baselineSample                     int
	baselineFrom, baselineTo, filedAt  time.Time
	pr                                 sql.NullInt64
	mergeSHA                           sql.NullString
	mergedAt, rolledOutAt, windowEnd   sql.NullTime
	liveRevision                       sql.NullString
	after                              sql.NullFloat64
	afterSample                        sql.NullInt64
	verdict, reason                    sql.NullString
	commentStarted                     bool
}

// stepFixVerdicts advances a few fixes per tick. Each step commits one
// conditional update, so a restart or a second poll repeats no write.
func (e *Engine) stepFixVerdicts(ctx context.Context) error {
	cfg := e.cfg.FixVerdicts
	if cfg == nil || e.Releases == nil || e.gh == nil {
		return nil
	}
	gh, ok := e.gh.(fixGitHub)
	if !ok {
		return nil
	}
	b := e.binding("homelab")
	if b == nil || b.ItsaplanProject != "HOME" {
		return nil
	}
	rows, err := e.st.DB.QueryContext(ctx, `SELECT issue_key, project, metric, cause, state, issue_id, baseline, baseline_sample,
 baseline_from, baseline_to, filed_at, pr_number, merge_sha, merged_at, rolled_out_at, window_end, live_revision,
 after_value, after_sample, verdict, reason, comment_started
 FROM fix_verdict WHERE project=$1 AND (state IN ('filed','merged','observing') OR (state='decided' AND issue_id IS NOT NULL AND commented_at IS NULL))
 AND (checked_at IS NULL OR checked_at < $2) ORDER BY checked_at NULLS FIRST, issue_key LIMIT $3`,
		b.ItsaplanProject, e.cfg.Now().Add(-fixVerdictEvery), fixVerdictBatch)
	if err != nil {
		return err
	}
	var due []fixRow
	for rows.Next() {
		var r fixRow
		if err := rows.Scan(&r.key, &r.project, &r.metric, &r.cause, &r.state, &r.issueID, &r.baseline, &r.baselineSample,
			&r.baselineFrom, &r.baselineTo, &r.filedAt, &r.pr, &r.mergeSHA, &r.mergedAt, &r.rolledOutAt, &r.windowEnd, &r.liveRevision,
			&r.after, &r.afterSample, &r.verdict, &r.reason, &r.commentStarted); err != nil {
			rows.Close()
			return err
		}
		due = append(due, r)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	repo := b.Owner + "/" + b.Repo
	var errs []error
	for _, r := range due {
		var err error
		switch r.state {
		case "filed":
			err = e.advanceFiledFix(ctx, cfg, r)
		case "merged":
			err = e.verifyFixRollout(ctx, cfg, gh, repo, r)
		case "observing":
			err = e.decideFix(ctx, cfg, r)
		case "decided":
			err = e.commentFix(ctx, r)
		}
		if fatal(err) {
			return err
		}
		errs = append(errs, err, e.fixChecked(ctx, r.key))
	}
	return errors.Join(errs...)
}

func (e *Engine) fixChecked(ctx context.Context, key string) error {
	return e.w.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE fix_verdict SET checked_at=$2 WHERE issue_key=$1`, key, e.cfg.Now())
		return err
	})
}

// advanceFiledFix records the fix PR's merge, or drops a fix whose issue
// closed without one. A dropped fix gets no verdict.
func (e *Engine) advanceFiledFix(ctx context.Context, cfg *FixVerdicts, r fixRow) error {
	var number int
	var sha string
	var merged time.Time
	err := e.st.DB.QueryRowContext(ctx, `SELECT p.number, p.merge_commit_sha, p.merged_at FROM work_item w
 JOIN pull_request p ON p.work_item_id = w.id
 WHERE w.issue_key = $1 AND p.merged_at IS NOT NULL AND p.merge_commit_sha IS NOT NULL
 ORDER BY p.merged_at LIMIT 1`, r.key).Scan(&number, &sha, &merged)
	switch {
	case err == nil:
		return e.w.Tx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE fix_verdict SET state='merged', pr_number=$2, merge_sha=$3, merged_at=$4
 WHERE issue_key=$1 AND state='filed'`, r.key, number, sha, merged)
			return err
		})
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	reason := ""
	if cfg.NotMerged > 0 && e.cfg.Now().Sub(r.filedAt) > cfg.NotMerged {
		reason = "not_merged"
	} else if r.issueID.Valid {
		if err := e.guard(ctx); err != nil {
			return err
		}
		is, err := e.its.GetIssue(ctx, r.issueID.Int64)
		switch {
		case errors.Is(err, itsaplan.ErrNotFound):
			reason = "canceled"
		case err != nil:
			return err
		case is.ArchivedAt != nil:
			reason = "canceled"
		default:
			project, err := e.its.GetProject(ctx, r.project)
			if err != nil {
				return err
			}
			switch is.ColumnID {
			case columnNamed(project, "Canceled"):
				reason = "canceled"
			case columnNamed(project, "Done"):
				// Done with no merged PR: no change shipped.
				reason = "closed_without_merge"
			}
		}
	}
	if reason == "" {
		return nil
	}
	return e.dropFix(ctx, r.key, "filed", reason)
}

func (e *Engine) dropFix(ctx context.Context, key, from, reason string) error {
	return e.w.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE fix_verdict SET state='dropped', dropped_reason=$3
 WHERE issue_key=$1 AND state=$2 AND verdict IS NULL`, key, from, reason)
		return err
	})
}

// verifyFixRollout starts the window at the first deployment that holds
// the merge, once the Application is synced and healthy. A deployment holds
// the merge when its values revision has it and its chart was built from a
// commit that has it. A revert before rollout drops the fix.
func (e *Engine) verifyFixRollout(ctx context.Context, cfg *FixVerdicts, gh fixGitHub, repo string, r fixRow) error {
	var reverted bool
	if err := e.st.DB.QueryRowContext(ctx, `SELECT coalesce(bool_or(o.reverted_at IS NOT NULL), false) FROM work_item w
 JOIN pull_request p ON p.work_item_id = w.id JOIN delivery_outcome o ON o.node_id = p.node_id
 WHERE w.issue_key = $1 AND p.number = $2`, r.key, r.pr.Int64).Scan(&reverted); err != nil {
		return err
	}
	if reverted {
		return e.dropFix(ctx, r.key, "merged", "reverted_before_rollout")
	}
	rel, err := e.Releases.Release(ctx)
	if err != nil {
		return err
	}
	dep, err := firstFixDeployment(ctx, gh, repo, cfg.Chart, r.mergeSHA.String, r.mergedAt.Time, rel)
	if err != nil || dep == nil {
		return err
	}
	return e.w.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE fix_verdict SET state='observing', rolled_out_at=$2, live_revision=$3, window_end=$4
 WHERE issue_key=$1 AND state='merged'`, r.key, dep.DeployedAt, dep.Chart+"@"+dep.Revision, dep.DeployedAt.Add(cfg.Policy.Window))
		return err
	})
}

// firstFixDeployment returns the oldest deployment of the newest run of
// deployments that hold the merge, or nil. Argo CD records only completed
// syncs; the Application must also be synced and healthy now. A deployment
// that Argo CD no longer lists is not seen, so the start can only be later
// than the real rollout, never earlier.
func firstFixDeployment(ctx context.Context, gh fixGitHub, repo, chart, merge string, merged time.Time, rel *Release) (*Deployment, error) {
	if rel == nil || !rel.Synced || !rel.Healthy || merge == "" {
		return nil, nil
	}
	holds := map[string]bool{}
	var first *Deployment
	for i := len(rel.History) - 1; i >= 0; i-- {
		d := rel.History[i]
		if d.DeployedAt.Before(merged) {
			break
		}
		key := d.Chart + "@" + d.Revision
		ok, seen := holds[key]
		if !seen {
			var err error
			if ok, err = deploymentHolds(ctx, gh, repo, chart, merge, d); err != nil {
				return nil, err
			}
			holds[key] = ok
		}
		if !ok {
			break
		}
		first = &rel.History[i]
	}
	return first, nil
}

func deploymentHolds(ctx context.Context, gh fixGitHub, repo, chart, merge string, d Deployment) (bool, error) {
	pub, err := gh.ChartPublication(ctx, repo, d.Revision, chart)
	if err != nil || pub == nil || pub.Version != d.Chart {
		return false, err
	}
	// The chart source precedes its write-back, which the values revision
	// holds, so a source that holds the merge proves both.
	cmp, err := gh.CompareCommits(ctx, repo, merge, pub.Source)
	if err != nil {
		return false, err
	}
	return cmp.Status == "ahead" || cmp.Status == "identical", nil
}

// fixFacts are a fix's window facts and whether they have settled.
type fixFacts struct {
	planner.FixFacts
	settled bool
}

// readFixFacts reads the facts at the window end. The window settles when
// the revert scan of the fix PR has passed its end (or found a revert) and
// no other fix to the same metric merged before its end without a
// verified rollout: that fix could still roll out inside the window.
func (e *Engine) readFixFacts(ctx context.Context, r fixRow) (fixFacts, error) {
	f := fixFacts{FixFacts: planner.FixFacts{
		Metric: r.metric, Window: r.windowEnd.Time.Sub(r.rolledOutAt.Time),
	}}
	var scanned, unverifiedPeers int
	err := e.st.DB.QueryRowContext(ctx, `SELECT
 coalesce(bool_or(o.reverted_at >= $2 AND o.reverted_at < $3), false),
 count(*) FILTER (WHERE o.reverted_at IS NOT NULL OR o.checked_until >= least($3, o.merged_at + interval '168 hours'))
 FROM work_item w JOIN pull_request p ON p.work_item_id = w.id JOIN delivery_outcome o ON o.node_id = p.node_id
 WHERE w.issue_key = $1 AND p.number = $4`, r.key, r.rolledOutAt.Time, r.windowEnd.Time, r.pr.Int64).Scan(&f.Reverted, &scanned)
	if err != nil {
		return f, err
	}
	err = e.st.DB.QueryRowContext(ctx, `SELECT
 coalesce(bool_or(state IN ('observing','decided') AND rolled_out_at >= $3 AND rolled_out_at < $4), false),
 count(*) FILTER (WHERE state = 'merged' AND merged_at < $4 OR state = 'filed' AND EXISTS (
   SELECT 1 FROM work_item w JOIN pull_request p ON p.work_item_id=w.id
   WHERE w.issue_key=fix_verdict.issue_key AND p.merged_at < $4 AND p.merge_commit_sha IS NOT NULL))
 FROM fix_verdict WHERE project = $1 AND metric = $2 AND issue_key <> $5`,
		r.project, r.metric, r.baselineTo, r.windowEnd.Time, r.key).Scan(&f.Superseded, &unverifiedPeers)
	if err != nil {
		return f, err
	}
	f.settled = scanned > 0 && unverifiedPeers == 0
	return f, nil
}

// decideFix writes the verdict once the window has ended and settled, or
// extends a window with too few merged PRs.
func (e *Engine) decideFix(ctx context.Context, cfg *FixVerdicts, r fixRow) error {
	if !r.windowEnd.Valid || e.cfg.Now().Before(r.windowEnd.Time.Add(cfg.Policy.Settle)) {
		return nil
	}
	facts, err := e.readFixFacts(ctx, r)
	if err != nil || !facts.settled {
		return err
	}
	after, err := e.st.MeasureFix(ctx, r.project, r.metric, r.rolledOutAt.Time, r.windowEnd.Time)
	if err != nil {
		return err
	}
	before, err := e.st.MeasureFix(ctx, r.project, r.metric, r.baselineFrom, r.baselineTo)
	if err != nil {
		return err
	}
	facts.Before, facts.BeforeSample = before.Value, before.Sample
	facts.After, facts.AfterSample = after.Value, after.Sample
	out := planner.ClassifyFix(cfg.Policy, facts.FixFacts)
	if out.Extend {
		return e.w.Tx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE fix_verdict SET window_end=window_end+$3::interval
 WHERE issue_key=$1 AND state='observing' AND verdict IS NULL AND window_end=$2`,
				r.key, r.windowEnd.Time, fmt.Sprintf("%d seconds", int64(cfg.Policy.Extend.Seconds())))
			return err
		})
	}
	return e.writeFixVerdict(ctx, r, out, before, after)
}

// writeFixVerdict is the only verdict write. Its update matches a fix that
// is still observing with no verdict and the same window end, so a second
// poll, a restart or a stale read writes nothing; the fix_verdict_final
// trigger refuses any later change.
func (e *Engine) writeFixVerdict(ctx context.Context, r fixRow, out planner.FixOutcome, before, after store.FixBaseline) error {
	var value sql.NullFloat64
	if after.Value != nil {
		value = sql.NullFloat64{Float64: *after.Value, Valid: true}
	}
	return e.w.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE fix_verdict SET state='decided', verdict=$3, reason=$4, after_value=$5, after_sample=$6, decided_at=$7, baseline=$8, baseline_sample=$9
 WHERE issue_key=$1 AND state='observing' AND verdict IS NULL AND window_end=$2`,
			r.key, r.windowEnd.Time, out.Verdict, out.Reason, value, after.Sample, e.cfg.Now(), before.Value, before.Sample)
		return err
	})
}

// fixComment is the verdict comment. It is a function of the stored row,
// so a retry after a lost response finds the same text.
func fixComment(r fixRow) string {
	num := func(v sql.NullFloat64) string {
		if !v.Valid {
			return "no data"
		}
		return strconv.FormatFloat(v.Float64, 'f', -1, 64)
	}
	return fmt.Sprintf("Fix verdict: **%s** (%s).\n\n"+
		"- Metric `%s`: %s before (%d merged PRs, the 72 h before filing), %s after (%d merged PRs, %s to %s).\n"+
		"- Rollout: Argo CD deployment `%s` of PR #%d, not the merge.\n\n"+
		"The connector wrote this verdict once; it is final (connector/fix-verdicts.md).\n"+
		"<!-- factory-fix-verdict:%s -->",
		r.verdict.String, r.reason.String, r.metric, num(r.baseline), r.baselineSample, num(r.after), r.afterSample.Int64,
		r.rolledOutAt.Time.UTC().Format(time.RFC3339), r.windowEnd.Time.UTC().Format(time.RFC3339),
		r.liveRevision.String, r.pr.Int64, r.key)
}

// commentFix posts the verdict on the issue once. After a started post,
// it first looks for the same text.
func (e *Engine) commentFix(ctx context.Context, r fixRow) error {
	if !r.issueID.Valid {
		return nil
	}
	body := fixComment(r)
	if r.commentStarted {
		if err := e.guard(ctx); err != nil {
			return err
		}
		found, err := e.its.HasComment(ctx, r.issueID.Int64, body, func(int) error { return e.guard(ctx) })
		if err != nil {
			return err
		}
		if found {
			return e.fixCommented(ctx, r.key)
		}
	} else if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE fix_verdict SET comment_started=true WHERE issue_key=$1`, r.key)
		return err
	}); err != nil {
		return err
	}
	if err := e.guard(ctx); err != nil {
		return err
	}
	if err := e.its.Comment(ctx, r.issueID.Int64, body); err != nil {
		return err
	}
	return e.fixCommented(ctx, r.key)
}

func (e *Engine) fixCommented(ctx context.Context, key string) error {
	return e.w.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE fix_verdict SET commented_at=$2 WHERE issue_key=$1 AND commented_at IS NULL`, key, e.cfg.Now())
		return err
	})
}

// ParseArgoRelease reads a multi-source Argo CD Application: the chart
// source's revision is the chart version and the source with a git ref is
// the values revision. Each history entry names its own sources.
func ParseArgoRelease(raw []byte) (*Release, error) {
	type source struct {
		Chart string `json:"chart"`
		Ref   string `json:"ref"`
	}
	var app struct {
		Spec struct {
			Sources []source `json:"sources"`
		} `json:"spec"`
		Status struct {
			Sync struct {
				Status string `json:"status"`
			} `json:"sync"`
			Health struct {
				Status string `json:"status"`
			} `json:"health"`
			History []struct {
				Revisions  []string  `json:"revisions"`
				Sources    []source  `json:"sources"`
				DeployedAt time.Time `json:"deployedAt"`
			} `json:"history"`
		} `json:"status"`
	}
	if err := json.Unmarshal(raw, &app); err != nil {
		return nil, fmt.Errorf("argo application: %w", err)
	}
	rel := &Release{Synced: app.Status.Sync.Status == "Synced", Healthy: app.Status.Health.Status == "Healthy"}
	for _, h := range app.Status.History {
		sources := h.Sources
		if len(sources) == 0 {
			sources = app.Spec.Sources
		}
		if len(sources) != len(h.Revisions) {
			continue
		}
		var d Deployment
		for i, s := range sources {
			switch {
			case s.Chart != "":
				d.Chart = h.Revisions[i]
			case s.Ref != "":
				d.Revision = h.Revisions[i]
			}
		}
		if d.Chart == "" || d.Revision == "" || h.DeployedAt.IsZero() {
			continue
		}
		d.DeployedAt = h.DeployedAt
		rel.History = append(rel.History, d)
	}
	sort.SliceStable(rel.History, func(i, j int) bool { return rel.History[i].DeployedAt.Before(rel.History[j].DeployedAt) })
	return rel, nil
}
