package dispatch

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

// Per-run bounds and the re-cut window for the triage delivery ops
// (HOME-566, triage.md "Allowlist").
const (
	triageGrantLimit  = 3
	triageRecutLimit  = 2
	triageRecutWindow = 7 * 24 * time.Hour
)

type pendingDelivery struct {
	ID         int64
	Op, Target string
}

// applyTriageDelivery runs pending grant_round and recut actions. Each one
// reads the work item, the PR and its head checks again and applies only
// when the triage.md preconditions hold now. The model chose only the op and
// the issue key; every condition is the connector's own reading.
func (e *Engine) applyTriageDelivery(ctx context.Context) error {
	var pending []pendingDelivery
	err := e.w.Tx(ctx, func(tx *sql.Tx) error {
		pending = nil
		if _, err := tx.ExecContext(ctx, `UPDATE triage_action SET result='refused'
 WHERE result='pending' AND op IN ('grant_round','recut') AND attempts>=$1`, triageApplyTries); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `WITH due AS (SELECT id FROM triage_action
 WHERE result='pending' AND op IN ('grant_round','recut') ORDER BY id LIMIT $1)
 UPDATE triage_action a SET attempts=a.attempts+1 FROM due WHERE a.id=due.id RETURNING a.id,a.op,a.target`,
			triageGrantLimit+triageRecutLimit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p pendingDelivery
			if err := rows.Scan(&p.ID, &p.Op, &p.Target); err != nil {
				return err
			}
			pending = append(pending, p)
		}
		return rows.Err()
	})
	if err != nil || len(pending) == 0 {
		return err
	}
	var errs []error
	for _, p := range pending {
		result, why, err := e.applyDelivery(ctx, p)
		if err != nil {
			if fatal(err) {
				return err
			}
			e.countRefusal(roleCoordinator, "triage_apply", err)
			errs = append(errs, fmt.Errorf("triage action %d: %w", p.ID, err))
			if result == "" {
				continue
			}
			// The write committed and only a later step failed, such as the
			// re-cut send, which the run's own retry repeats: record the result.
		}
		if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE triage_action SET result=$2,applied_at=CASE WHEN $2='done' THEN $3::timestamptz END
 WHERE id=$1 AND result='pending'`, p.ID, result, e.cfg.Now())
			return err
		}); err != nil {
			return err
		}
		// why is one of the fixed precondition names below, never model text.
		e.log.InfoContext(ctx, "triage delivery action", "id", p.ID, "op", p.Op, "target", p.Target, "result", result, "why", why)
	}
	return errors.Join(errs...)
}

// A grant can fund a held delegation. Only the hold poll can release it.
// A rebase-only round on a held item is not a delegation (HOME-1817).
const queuedDelegation = `run.state IN ('claimed','waiting') AND run.stopped_reason IS NULL AND NOT run.hold_rebase
 AND (run.work_item_id=work_item.id OR (run.work_item_id IS NULL AND run.issue_id=work_item.issue_id))`

const eligibleQueuedDelegation = queuedDelegation + ` AND NOT ` + store.SupersededRunSQL

const heldGrantCandidate = `state='blocked' AND (coder_hold_at IS NOT NULL OR blocked_class='round-cap')
 AND EXISTS(SELECT FROM run WHERE ` + eligibleQueuedDelegation + `)`

// applyDelivery returns the action's result and a fixed precondition name.
func (e *Engine) applyDelivery(ctx context.Context, p pendingDelivery) (string, string, error) {
	b := e.binding("homelab")
	if b == nil || e.gh == nil || b.Review.ReviewerCheck == nil || b.Review.ReviewerCheck.AppID == 0 {
		return "refused", "no_delivery", nil
	}
	wi, err := e.st.WorkItemByKey(ctx, b.Name, p.Target)
	if err != nil {
		return "", "", err
	}
	if wi == nil {
		return "refused", "not_in_review", nil
	}
	reader := e.gh
	if wi.State != store.WorkReview {
		if wi.State != store.WorkBlocked || p.Op != "grant_round" {
			return "refused", "not_in_review", nil
		}
		var eligible bool
		if err := e.st.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM work_item WHERE id=$1 AND `+heldGrantCandidate+`)`, wi.ID).Scan(&eligible); err != nil {
			return "", "", err
		}
		reader = e.holdGitHub
		if !eligible {
			return "refused", "not_in_review", nil
		}
	}
	pr, err := e.st.PullRequestFor(ctx, wi.ID)
	if err != nil {
		return "", "", err
	}
	if pr == nil {
		return "refused", "no_pr", nil
	}
	if err := e.guard(ctx); err != nil {
		return "", "", err
	}
	repo := b.repo()
	d, err := reader.PullRequestDetail(ctx, repo, pr.Number)
	if err != nil {
		return "", "", err
	}
	if d.State != "open" || d.Merged || d.MergeQueueState != "" {
		return "refused", "pr_not_open", nil
	}
	if e.checkDeliverySource(ctx, repo, &d.PullRequest) != nil {
		return "refused", "not_factory_pr", nil
	}
	if b.Review.held(d.Labels) != "" {
		return "refused", "held", nil
	}
	if err := e.guard(ctx); err != nil {
		return "", "", err
	}
	checks, err := reader.CheckRuns(ctx, repo, d.HeadSHA)
	if err != nil {
		return "", "", err
	}
	review := newestReview(&b.Review, d.HeadSHA, checks)
	onHead := review != nil && review.Status == "completed"
	never := false
	if !onHead {
		// With reviewAfterChecks the reviewer does not review a head whose
		// required checks fail, so read the trusted review of the newest
		// earlier head.
		if review, never, err = e.priorReview(ctx, reader, b, pr, d.HeadSHA); err != nil {
			return "", "", err
		}
	}
	critical, gate, others, incomplete, ok := false, false, 0, false, false
	if review != nil && review.Status == "completed" {
		critical, gate, others, incomplete, ok = github.ReviewedBlocking(review.Text)
	}
	switch p.Op {
	case "grant_round":
		switch {
		case wi.ReviewRounds < b.Review.roundCap(wi):
			return "refused", "not_at_cap", nil
		case wi.GrantedRounds > 0:
			return "refused", "granted_before", nil
		case !ok:
			return "refused", "no_review", nil
		case critical || gate:
			return "refused", "critical_or_gate", nil
		}
		return e.grantRound(ctx, wi, b, pr)
	case "recut":
		// The incomplete-state notice counts only on the current head.
		// A PR the reviewer never reviewed has no known finding to drop.
		return e.triageRecut(ctx, wi, b, pr, d, review, ok || never, others, onHead && incomplete)
	}
	return "refused", "unknown_op", nil
}

// grantRound raises the work item's cap by one round. The review poll then
// retries the head's round-limited events and starts the round itself.
func (e *Engine) grantRound(ctx context.Context, wi *store.WorkItem, b *Binding, pr *store.PullRequest) (string, string, error) {
	var granted bool
	err := e.w.Tx(ctx, func(tx *sql.Tx) error {
		// The state is read again under the writer epoch: a stop moves the
		// work item out of review ("Stops stand").
		res, err := tx.ExecContext(ctx, `UPDATE work_item SET granted_rounds=1, updated_at=$4
 WHERE id=$1 AND state=$2 AND granted_rounds=0 AND review_rounds >= $3
 AND (state='review' OR (`+heldGrantCandidate+`))`, wi.ID, wi.State, b.Review.MaxReviewRounds, e.cfg.Now())
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		granted = true
		return e.st.Enqueue(ctx, tx, store.OutboxComment, fmt.Sprintf("comment/triage-grant/%d", wi.ID), 0, "",
			commentPayload{IssueID: wi.IssueID, Body: fmt.Sprintf(
				"Factory triage granted %s one more review round on PR #%d (%s): its bound is now %d rounds. "+
					"The head's review has no critical finding and no human gate (HOME-566).",
				wi.IssueKey, pr.Number, pr.URL, b.Review.MaxReviewRounds+1)})
	})
	if err != nil {
		return "", "", err
	}
	if !granted {
		return "stale", "work_item_changed", nil
	}
	return "done", "granted", nil
}

// triageRecut closes the PR and starts the work again from the base in a
// fresh session, as capOutcome does, for one of three causes: the
// reviewer's incomplete-state notice on the head, a conflict past the rebase
// bound, or pr-checks failing on the head after every review round is spent
// (Joe, 2026-12-01, HOME-386 comment 17328). The last two need a head
// review with no blocking finding outside the human gate.
func (e *Engine) triageRecut(ctx context.Context, wi *store.WorkItem, b *Binding, pr *store.PullRequest, d *github.PullRequestDetail,
	review *github.CheckRun, ok bool, others int, incomplete bool,
) (string, string, error) {
	var recent bool
	if err := e.st.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM run WHERE issue_key=$1 AND trigger='recut' AND created_at > $2)`,
		wi.IssueKey, e.cfg.Now().Add(-triageRecutWindow)).Scan(&recent); err != nil {
		return "", "", err
	}
	if recent {
		return "refused", "recut_within_7d", nil
	}
	p := &b.Review
	if wi.Recuts >= p.MaxRecuts {
		return "refused", "recut_bound", nil
	}
	var why, cause, ci string
	switch {
	case ok && incomplete:
		cause = "lost_history"
		why = "lost its review history (the reviewer's incomplete-state notice is on its head)"
	case ok && others == 0 && d.Mergeable == "CONFLICTING" && wi.RebaseRounds >= p.MaxRebaseRounds:
		cause = "conflict"
		why = fmt.Sprintf("still conflicts with %s after %d rebase rounds", b.BaseBranch, wi.RebaseRounds)
	case ok && others == 0 && wi.ReviewRounds >= p.roundCap(wi):
		if err := e.guard(ctx); err != nil {
			return "", "", err
		}
		statuses, err := e.gh.Statuses(ctx, b.repo(), d.HeadSHA)
		if err != nil {
			return "", "", err
		}
		failed := prChecksFailure(p, d.HeadSHA, statuses)
		if failed == nil {
			return "refused", "no_cause", nil
		}
		cause = "ci_at_cap"
		why = fmt.Sprintf("used all %d review rounds, and %s still fails on its head", p.roundCap(wi), failed.Context)
		if ci, _, _, err = e.ciFailures(ctx, b, pr, d, d.HeadSHA, failed.URL); err != nil {
			if fatal(err) {
				return "", "", err
			}
			ci = "" // The re-cut goes ahead without the log.
		}
	default:
		return "refused", "no_cause", nil
	}
	prompt, err := e.recutPrompt(ctx, wi, b, pr, d, review, why, ci)
	if err != nil {
		return "", "", err
	}
	var round *store.Run
	err = e.w.Tx(ctx, func(tx *sql.Tx) error {
		var err error
		if round, err = e.st.StartRecut(ctx, tx, wi, pr, prompt, d.HeadSHA, d.HeadTree); err != nil {
			return err
		}
		return e.st.Enqueue(ctx, tx, store.OutboxComment, fmt.Sprintf("comment/recut/%d/%d", wi.ID, wi.Recuts+1), round.ID, "",
			commentPayload{IssueID: wi.IssueID, Body: fmt.Sprintf(
				"Factory triage re-cuts %s: PR #%d (%s) %s. The factory closes that PR and starts the work again "+
					"from %s in a fresh kagent session; a new PR follows (HOME-566).",
				wi.IssueKey, pr.Number, pr.URL, why, b.BaseBranch)})
	})
	if errors.Is(err, store.ErrNotReview) {
		return "stale", "work_item_changed", nil
	}
	if err != nil {
		return "", "", err
	}
	return "done", cause, e.dispatchReviewRound(ctx, wi, round)
}

// PRHeads lists every head a PR has had, oldest first, from its timeline:
// each pushed commit and both sides of each force push. A head is Checked
// when it may carry a completed run of the filter's check.
type PRHeads interface {
	PullRequestHeads(ctx context.Context, repo string, number int, f github.CheckRunFilter) (*github.HeadHistory, error)
}

// priorReviewHeads bounds the earlier heads priorReview reads checks for.
const priorReviewHeads = 12

// priorReview returns the trusted reviewer check on the newest earlier head
// of the PR: first a head with a recorded verdict, then the PR's heads,
// newest first. A rebase force-push removes old commits from the PR, but
// the timeline keeps them. never is true only when the whole timeline was
// read and no head may carry a completed trusted review: the reviewer,
// which waits for green checks, has never reviewed this PR, so no finding
// is known.
func (e *Engine) priorReview(ctx context.Context, reader GitHub, b *Binding, pr *store.PullRequest, head string) (review *github.CheckRun, never bool, err error) {
	var heads []string
	// A re-cut keeps the pull_request row, so number limits the read to
	// this PR's own heads.
	rows, err := e.st.DB.QueryContext(ctx, `SELECT head_sha FROM review_verdict WHERE pull_request_id=$1 AND number=$3 AND head_sha<>$2
 ORDER BY completed_at DESC LIMIT 1`, pr.ID, head, pr.Number)
	if err != nil {
		return nil, false, err
	}
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			rows.Close()
			return nil, false, err
		}
		heads = append(heads, h)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	complete := false
	if lister, ok := reader.(PRHeads); ok && b.Review.ReviewerCheck != nil {
		if err := e.guard(ctx); err != nil {
			return nil, false, err
		}
		f := github.CheckRunFilter{Name: b.Review.ReviewerCheck.Name, AppID: b.Review.ReviewerCheck.AppID}
		hist, err := lister.PullRequestHeads(ctx, b.repo(), pr.Number, f)
		if err != nil {
			return nil, false, err
		}
		complete = !hist.Truncated
		seen := map[string]bool{head: true}
		for _, h := range heads {
			seen[h] = true
		}
		for i := len(hist.Heads) - 1; i >= 0; i-- {
			h := hist.Heads[i]
			if !h.Checked || seen[h.SHA] {
				continue
			}
			seen[h.SHA] = true
			if len(heads) > priorReviewHeads {
				// A checked head that is not read may hold a finding.
				complete = false
				break
			}
			heads = append(heads, h.SHA)
		}
	}
	for _, h := range heads {
		if err := e.guard(ctx); err != nil {
			return nil, false, err
		}
		checks, err := reader.CheckRuns(ctx, b.repo(), h)
		if err != nil {
			return nil, false, err
		}
		if r := newestReview(&b.Review, h, checks); r != nil && r.Status == "completed" {
			return r, false, nil
		}
	}
	// A checked head with no completed review found is not proof of none.
	return nil, complete && len(heads) == 0, nil
}

// newestReview is the trusted reviewer check with the highest ID on head.
func newestReview(p *ReviewPolicy, head string, checks []github.CheckRun) *github.CheckRun {
	var latest *github.CheckRun
	for i := range checks {
		c := &checks[i]
		if c.Name == p.ReviewerCheck.Name && c.AppID == p.ReviewerCheck.AppID && c.HeadSHA == head &&
			(latest == nil || c.ID > latest.ID) {
			latest = c
		}
	}
	return latest
}

// prChecksFailure returns the failed pr-checks status on head from its
// trusted creator, or nil.
func prChecksFailure(p *ReviewPolicy, head string, statuses []github.Status) *github.Status {
	for _, want := range p.RequiredChecks {
		if want.Name != "pr-checks" || want.StatusCreator == "" {
			continue
		}
		for i := range statuses {
			s := &statuses[i]
			if s.Context == want.Name && s.Creator == want.StatusCreator && (s.SHA == "" || s.SHA == head) &&
				(s.State == "failure" || s.State == "error") {
				return s
			}
		}
	}
	return nil
}
