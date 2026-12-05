package dispatch

import (
	"context"
	"fmt"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

// The connector's response to a merge queue removal (HOME-1513). On
// 2026-12-03 the queue removed three green heads with failed_checks while
// the reviewer hit GitHub's rate limit. Each head was barred, a review round
// pushed nothing, and the PRs parked for about 30 hours with no alert. On
// 2026-12-04 the queue removed #9276 five times with invalid_merge_commit:
// its branch held merge commits, which the REBASE merge method cannot apply.
// specs/merge_queue/merge_queue.tla models this cycle.
//
//	removal reason               class     response
//	failed_checks, no CI fail    infra     re-queue the same head, at most
//	other queue-side reasons     infra     queueRequeueCap times, then alert
//	failed_checks, CI failed     ci        review round (the coder fixes CI)
//	merge_conflict               conflict  rebase round: one commit on base
//	invalid_merge_commit         invalid   rebase round: one commit on base
//	manual, or no read           unknown   review round, as before
const (
	removalInfra    = "infra"
	removalCI       = "ci"
	removalConflict = "conflict"
	removalInvalid  = "invalid"
	removalUnknown  = "unknown"
)

// Actions, the action label of factory_connector_merge_queue_removals_total.
// capped and round_limit hand the PR to a person; an alert fires on them.
const (
	queueActionRequeued    = "requeued"
	queueActionRebaseRound = "rebase_round"
	queueActionReviewRound = "review_round"
	queueActionCapped      = "capped"
	queueActionRoundLimit  = "round_limit"
	queueActionHeld        = "held"
)

// queueRequeueCap bounds the re-queues of one head. queueRequeueBackoff is
// the wait after the first removal; it doubles for each re-queue.
const (
	queueRequeueCap     = 2
	queueRequeueBackoff = 5 * time.Minute
)

// QueueRemovals reads a PR's latest merge queue removal. The GitHub client
// implements it; a client without it keeps the behaviour before HOME-1513.
type QueueRemovals interface {
	MergeQueueRemoval(ctx context.Context, repo string, number int) (*github.MergeQueueRemoval, error)
}

type queueRemoval struct{ *github.MergeQueueRemoval }

func (r queueRemoval) reason() string {
	if r.MergeQueueRemoval == nil {
		return ""
	}
	return r.Reason
}

func (e *Engine) queueRemoval(ctx context.Context, b *Binding, pr *store.PullRequest) (queueRemoval, error) {
	q, ok := e.gh.(QueueRemovals)
	if !ok {
		return queueRemoval{}, nil
	}
	if err := e.beginEjectionRead(ctx, pr, "removal-reason", fmt.Sprint(pr.Number)); err != nil {
		return queueRemoval{}, err
	}
	r, err := q.MergeQueueRemoval(ctx, b.repo(), pr.Number)
	return queueRemoval{r}, err
}

// queueRemovalClass maps RemovedFromMergeQueueEvent.reason to a class.
// ciFailure reports a failed required CI check on the merge-group commit.
// A failure of only the reviewer's check in the group is infrastructure:
// the head passed the same review outside the group.
func queueRemovalClass(reason string, ciFailure bool) string {
	switch reason {
	case "", "manual", "merged":
		return removalUnknown
	case "merge_conflict":
		return removalConflict
	case "invalid_merge_commit":
		return removalInvalid
	case "failed_checks":
		if ciFailure {
			return removalCI
		}
	}
	return removalInfra
}

// removalReasonLabel keeps the metric's reason label bounded.
func removalReasonLabel(reason string) string {
	switch reason {
	case "failed_checks", "merge_conflict", "invalid_merge_commit", "manual", "merged":
		return reason
	case "":
		return "unread"
	}
	return "other"
}

func requeueKey(pr *store.PullRequest, n int) string {
	return fmt.Sprintf("comment/requeue/%d/%s/%d", pr.ID, pr.EnqueuedHeadSHA, n)
}

// invariant: HOME-1513-1
// requeueCount counts the re-queues of the enqueued head by their outbox
// keys. Each key commits before its enqueue call, so the count never
// undercounts a re-queue, and the cap holds across restarts.
func (e *Engine) requeueCount(ctx context.Context, pr *store.PullRequest) (int, error) {
	n := 0
	for n < queueRequeueCap {
		ok, err := e.st.OutboxKeyExists(ctx, requeueKey(pr, n+1))
		if err != nil || !ok {
			return n, err
		}
		n++
	}
	return n, nil
}

// requeueAfterRemoval puts the same head back in the merge queue after an
// infrastructure removal, once the backoff since the removal has passed.
// The work item stays merging meanwhile, so each poll reads the removal
// again. done is false when the head is no longer green on both required
// checks: the caller then bars it. A stop or a hold has already been read.
func (e *Engine) requeueAfterRemoval(ctx context.Context, wi *store.WorkItem, b *Binding, pr *store.PullRequest,
	d *github.PullRequestDetail, removal queueRemoval, n int,
) (done bool, result error) {
	now := e.cfg.Now()
	if wait := removal.At.Add(queueRequeueBackoff << n).Sub(now); wait > 0 {
		return true, e.st.RepollSoon(ctx, pr.ID, now, e.cfg.ReviewPoll, wait)
	}
	if err := e.beginEjectionRead(ctx, pr, "requeue-checks", d.HeadSHA); err != nil {
		return false, err
	}
	checks, err := e.gh.CheckRuns(ctx, b.repo(), d.HeadSHA)
	if err != nil {
		return false, err
	}
	if err := e.beginEjectionRead(ctx, pr, "requeue-statuses", d.HeadSHA); err != nil {
		return false, err
	}
	statuses, err := e.gh.Statuses(ctx, b.repo(), d.HeadSHA)
	if err != nil {
		return false, err
	}
	if !gateOpen(&b.Review, b.BaseBranch, pr, d, checks, statuses) {
		return false, nil
	}
	if authorized, err := e.enqueueAuthorized(ctx, wi, b, pr, d, checks); err != nil || !authorized {
		return true, err
	}
	if err := e.guard(ctx); err != nil {
		return false, err
	}
	ctx, _, finish := e.startQueueAction(ctx, wi, pr, d, "requeue")
	defer func() { finish(result) }()
	// The key counts the re-queue before the call, so a lost answer or a
	// crash spends the attempt and never exceeds the cap.
	if _, err := e.st.EnqueueOnce(ctx, e.st.DB, store.OutboxComment, requeueKey(pr, n+1), 0, "",
		commentPayload{IssueID: wi.IssueID, Once: true, Body: fmt.Sprintf(
			"The merge queue removed PR #%d (%s) at %s (%s), and its required checks are still green on that head. "+
				"The factory puts the same head back in the queue: re-queue %d of %d.",
			pr.Number, pr.URL, short(d.HeadSHA), removalReasonLabel(removal.reason()), n+1, queueRequeueCap)}); err != nil {
		return true, err
	}
	qs, err := e.gh.EnqueuePullRequest(ctx, b.repo(), pr.NodeID, d.HeadSHA)
	if err != nil {
		e.m.MergeQueue.WithLabelValues("enqueue_error").Inc()
		return true, fmt.Errorf("re-queue PR %d at %s: %w", pr.Number, d.HeadSHA, err)
	}
	e.m.MergeQueue.WithLabelValues("enqueued").Inc()
	e.m.QueueRemovals.WithLabelValues(removalReasonLabel(removal.reason()), queueActionRequeued).Inc()
	e.log.InfoContext(ctx, "merge queue removal", "work_item", wi.ID, "pr", pr.Number, "head", d.HeadSHA,
		"reason", removal.reason(), "class", removalInfra, "action", queueActionRequeued, "requeues", n+1, "needs_person", false)
	return true, e.enqueued(ctx, wi, b, pr, d, qs)
}

// rebuildFeedback asks a rebase round for one commit on the base branch.
// A merge commit on the branch makes the REBASE merge method fail with
// invalid_merge_commit, and merging main again repeats the failure.
func rebuildFeedback(base, branch, reason, head string) string {
	return fmt.Sprintf("The merge queue removed this head with %s. The repository merges by rebase, so the branch "+
		"must be commits that apply on origin/%s one by one, and a merge commit cannot. Rebuild the PR as one "+
		"commit on origin/%s: `git fetch origin %s`, `git checkout -B rebuild origin/%s`, `git merge --squash %s`, "+
		"resolve any conflict, rerun the affected tests, and commit with the head commit's message and trailers. "+
		"Then push with `git push --force-with-lease=%s:%s origin HEAD:%s`. Never merge %s or the old head into the branch.",
		reason, base, base, base, base, head, branch, head, branch, base)
}
