package review

import (
	"context"
	"errors"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
)

// recovery is what this process established about a PR whose observations
// an earlier process may have held only in memory. A restart loses only the
// shared-head observations whose check writes all failed: labels have
// GitHub's label history, and every other hold is in a check run's state.
type recovery int

const (
	recoveryPending recovery = iota // not read yet
	recoveryClear                   // durable reads show nothing lost
	recoveryShared                  // another PR is or was at one of its heads
	recoveryUnknown                 // a read was bounded; its context stays unconfirmed
)

func (r recovery) String() string {
	return [...]string{"pending", "clear", "shared", "unknown"}[r]
}

// recoveryOf is the PR's recovery. A PR created after startup lost nothing.
func (e *Engine) recoveryOf(b *Binding, pr github.PullRequest) recovery {
	if b.startupBefore != nil && !pr.CreatedAt.IsZero() && pr.CreatedAt.After(*b.startupBefore) {
		return recoveryClear
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.recoveries[prKey{b.Name, pr.Number}]
}

// recentPRs is what one poll's recoveries compare heads with: its open PR
// listing, and the PRs updated since the oldest PR it recovers, back to
// covered.
type recentPRs struct {
	open           []github.PullRequest
	since, covered time.Time
	// truncated marks a listing that hit its bound. It skipped the final
	// reread of its first page, so a PR updated during the read can be
	// missing anywhere, and unlisted PRs can share its oldest timestamp.
	truncated bool
	read      bool
	prs       []github.UpdatedPullRequest
	err       error
}

// covers reports whether the listing includes every PR updated at or after
// t. A truncated listing covers nothing.
func (s *recentPRs) covers(t time.Time) bool {
	return !s.truncated && !t.Before(s.covered)
}

// recoveryScan bounds the poll's listing of recently updated PRs by the
// oldest ready PR whose recovery is pending.
func (e *Engine) recoveryScan(b *Binding, prs []github.PullRequest) *recentPRs {
	scan := &recentPRs{open: prs}
	for _, pr := range prs {
		if pr.Draft || pr.HeadSHA == "" || pr.CreatedAt.IsZero() || b.skipped(&pr) {
			continue // Never recovered, so never compared.
		}
		if e.recoveryOf(b, pr) == recoveryPending && (scan.since.IsZero() || pr.CreatedAt.Before(scan.since)) {
			scan.since = pr.CreatedAt
		}
	}
	return scan
}

// recoverPR reads, once per process, whether a restart could have lost a
// hold on the PR. It reports false after a failed read: the PR then gets
// no review, pass or enqueue this poll, and the next poll reads again.
func (e *Engine) recoverPR(ctx context.Context, b *Binding, pr github.PullRequest, scan *recentPRs) bool {
	if e.recoveryOf(b, pr) != recoveryPending {
		return true
	}
	r, err := e.readRecovery(ctx, b, pr, scan)
	if err != nil {
		return false
	}
	e.mu.Lock()
	e.recoveries[prKey{b.Name, pr.Number}] = r
	e.mu.Unlock()
	e.prLog(b, pr).InfoContext(ctx, "review context recovered", "recovery", r.String())
	return true
}

// readRecovery looks for a lost shared-head observation. Every head the
// PR's timeline lists is matched against the heads of the open PRs into the
// base and of every PR updated since the PR opened, in any state and into
// any base; a PR that closed before this one opened never shared with it.
// The open PRs GitHub associates with the current head, into any base,
// show a duplicate that moved on from it or retargeted. A bounded or
// truncated read leaves the context unknown.
func (e *Engine) readRecovery(ctx context.Context, b *Binding, pr github.PullRequest, scan *recentPRs) (recovery, error) {
	l := e.prLog(b, pr)
	if pr.CreatedAt.IsZero() {
		return recoveryUnknown, nil
	}
	hist, err := e.gh.PullRequestHeads(ctx, b.repo(), pr.Number, github.CheckRunFilter{Name: e.cfg.CheckName, AppID: e.cfg.AppID})
	if err == nil && hist.HeadSHA != pr.HeadSHA {
		err = errors.New("PR head changed during history read")
	}
	if err != nil {
		e.ghError(ctx, l, b, "pull_request_heads", err)
		return recoveryPending, err
	}
	if hist.Truncated {
		return recoveryUnknown, nil
	}
	if _, _, unknown, err := e.previousStateFrom(ctx, b, pr, hist); err != nil {
		return recoveryPending, err
	} else if unknown != "" {
		return recoveryUnknown, nil // An earlier head's gate may not have carried forward.
	}
	if !scan.read {
		scan.read = true
		var complete bool
		scan.prs, complete, scan.err = e.gh.PullRequestsUpdatedSince(ctx, b.repo(), scan.since)
		switch n := len(scan.prs); {
		case scan.err != nil:
			e.ghError(ctx, l, b, "recent_pulls", scan.err)
		case complete:
			scan.covered = scan.since
		case n > 0:
			scan.covered, scan.truncated = scan.prs[n-1].UpdatedAt, true
		default:
			scan.covered, scan.truncated = time.Unix(1<<40, 0), true // Nothing is covered.
		}
	}
	if scan.err != nil {
		return recoveryPending, scan.err
	}
	if !scan.covers(pr.CreatedAt) {
		return recoveryUnknown, nil
	}
	heads := map[string]bool{pr.HeadSHA: true}
	for _, h := range hist.Heads {
		heads[h.SHA] = true
	}
	for _, q := range scan.prs {
		if q.Number != pr.Number && heads[q.HeadSHA] && (q.ClosedAt.IsZero() || !q.ClosedAt.Before(pr.CreatedAt)) {
			return recoveryShared, nil
		}
	}
	for _, q := range scan.open {
		if q.Number != pr.Number && heads[q.HeadSHA] {
			return recoveryShared, nil
		}
	}
	assoc, complete, err := e.gh.CommitPullRequests(ctx, b.repo(), pr.HeadSHA)
	if err != nil {
		e.ghError(ctx, l, b, "commit_pulls", err)
		return recoveryPending, err
	}
	if !complete {
		return recoveryUnknown, nil
	}
	// Any other open PR containing the head may have shared it, whatever its
	// base or current head: a duplicate can add commits and retarget.
	for _, q := range assoc {
		if q.Number != pr.Number {
			return recoveryShared, nil
		}
	}
	return recoveryClear, nil
}

// cleanupReady consumes a completed probe or requests a turn in the cleanup queue.
func (e *Engine) cleanupReady(b *Binding, pr github.PullRequest, id int64, ref *SessionRef, attempt int) bool {
	if check, ok := e.cleanupChecks[id]; ok {
		select {
		case ready := <-check.result:
			check.cancel()
			delete(e.cleanupChecks, id)
			if ready {
				return true
			}
		default:
			return false
		}
	}
	if _, queued := e.cleanupRequests[id]; !queued {
		e.cleanupQueue = append(e.cleanupQueue, id)
	}
	e.cleanupRequests[id] = cleanupRequest{b: b, pr: pr, ref: ref, attempt: attempt, eligible: true}
	return false
}

// Collect requests from all bindings before assigning slots. An unserved
// check keeps its position while a failed probe rejoins the tail.
func (e *Engine) startCleanupProbes(ctx context.Context) {
	waiting := e.cleanupQueue[:0]
	available := cap(e.cleanupSlots) - len(e.cleanupSlots)
	for _, id := range e.cleanupQueue {
		req, queued := e.cleanupRequests[id]
		if !queued {
			continue
		}
		if available == 0 || !req.eligible {
			req.eligible = false
			e.cleanupRequests[id] = req
			waiting = append(waiting, id)
			continue
		}
		available--
		e.cleanupSlots <- struct{}{}
		e.startCleanupProbe(ctx, id, req)
		delete(e.cleanupRequests, id)
	}
	e.cleanupQueue = waiting
}

func (e *Engine) startCleanupProbe(ctx context.Context, id int64, req cleanupRequest) {
	probeCtx, cancel := context.WithCancel(ctx)
	result := make(chan bool, 1)
	e.cleanupChecks[id] = cleanupCheck{binding: req.b.Name, cancel: cancel, result: result}
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer func() { <-e.cleanupSlots }()
		defer cancel()
		prior := &inputs{priorHead: req.ref.Head, prior: State{Session: req.ref}}
		_, reason := e.resumable(probeCtx, req.b, req.pr, prior, req.attempt, false, e.prLog(req.b, req.pr))
		result <- reason != reasonUnreadable && reason != reasonUnsettled && probeCtx.Err() == nil
	}()
}

// begin starts a review in the background, creating its check run first
// when the head has none. It reports true, starting nothing, when every
// slot is taken; a head already under review starts nothing either.
func (e *Engine) begin(ctx context.Context, b *Binding, pr github.PullRequest, run *github.CheckRun) (full, quotaHeld, incomplete bool) {
	if e.authorApproved(ctx, b, pr, run) {
		return false, false, false
	}
	if b.ReviewAfterChecks && (run == nil || (run.Status == "completed" && run.Conclusion == ConclusionCancelled)) {
		// A new model review waits for green checks. A failed check starts
		// the author's revision round without a review; a pending one only waits.
		green, err := e.requiredGreen(ctx, b, pr.HeadSHA, e.prLog(b, pr))
		if err == nil {
			e.mu.Lock()
			e.checksRead[headKey{b.Name, pr.HeadSHA}] = green
			e.mu.Unlock()
		}
		if err != nil || !green {
			e.prLog(b, pr).DebugContext(ctx, "review waits for required checks", "head", short(pr.HeadSHA))
			return false, false, false
		}
	}
	// Recheck the diff budget before a quota wait, without a review worker.
	// This also handles checks that an older process paused before sizing.
	if run != nil {
		rec := RecordedTask(run.Summary)
		if st, ok := LoadState(run.Text); ok && st.Cleanup != nil && run.Status == "in_progress" && rec.ID == "" {
			if !e.cleanupReady(b, pr, run.ID, st.Cleanup, rec.Attempt) {
				return false, false, false
			}
		}
		if !rec.QuotaSince.IsZero() {
			l := e.prLog(b, pr)
			digest := quotaDiffDigest(b, pr)
			if digest == "" || rec.QuotaDiff != digest {
				comparison, err := e.prComparison(ctx, b, pr)
				if err != nil {
					e.ghError(ctx, l, b, "files", err)
					return false, false, true
				}
				size, err := e.comparisonSize(ctx, b, pr, comparison)
				if err != nil {
					e.ghError(ctx, l, b, "files", err)
					return false, false, true
				}
				if e.requestSplit(ctx, b, pr, run, size, l) {
					return false, false, false
				}
				rec.QuotaDiff = digest
			}
			if e.waitForQuota(ctx, b, run, rec, l) {
				return false, true, false
			}
		}
	}
	key := headKey{b.Name, pr.HeadSHA}
	e.mu.Lock()
	if _, ok := e.inflight[key]; ok {
		e.mu.Unlock()
		return false, false, false
	}
	if len(e.inflight) >= e.cfg.Concurrency {
		e.mu.Unlock()
		return true, false, false
	}
	var root trace.Span
	if p, ok := e.parked[key]; ok {
		delete(e.parked, key)
		root = p.usage.span
		root.AddEvent("review resumed")
		ctx = context.WithValue(trace.ContextWithSpan(ctx, root), reviewUsageKey{}, p.usage)
	} else if ts, ok := resumedTrace(run); ok {
		// An earlier process stopped during this review without exporting
		// its root. Continue that root span with its recorded usage.
		ctx, root = restoreRoot(ctx, ts, pr)
	} else {
		ctx, root = otel.Tracer("factory-reviewer").Start(ctx, "review", trace.WithNewRoot(), reviewAttributes(pr, 1))
		// Zero counts until a report replaces them, so a review that ends
		// without a usable report (cancelled, stopped, no reply) still has them.
		recordFindings(root, nil)
		ctx = withUsage(ctx, root)
	}
	usage, _ := ctx.Value(reviewUsageKey{}).(*spanUsage)
	rctx, cancel := context.WithCancelCause(ctx)
	r := &running{number: pr.Number, cancel: cancel, done: make(chan struct{})}
	e.inflight[key] = r
	e.m.InFlight.Set(float64(len(e.inflight)))
	e.mu.Unlock()

	l := e.prLog(b, pr)
	kind := "reattach"
	if run == nil || run.Status == "completed" || issuesPending(run) {
		kind = "new"
		now := e.cfg.Now().UTC()
		st := State{Gate: &Gate{Labels: gateLabels(b, pr.Labels), ObservedLabels: gateLabels(b, pr.Labels)}}
		if run != nil {
			if prior, ok := LoadState(run.Text); ok {
				st = prior // Same-head findings and sticky holds survive duplicate recovery.
			}
			if st.Gate == nil {
				st.Gate = &Gate{}
			}
			if sharedHeadHeld(run) {
				st.Gate.SharedHead = true
				st.Gate.resetApproval(now) // Prior approval belonged to an ambiguous PR context.
			}
			st.Gate.observeLabels(gateLabels(b, pr.Labels), now)
			st.IssueDigest, st.IssuesPending = "", false
		}
		st.Gate, _ = e.recoveryGate(b, pr, st.Gate)
		st.Gate, _ = e.retainGate(b, pr, st.Gate, false)
		if usage != nil {
			st.Trace = newTraceState(root, pr.Number)
		}
		created, err := e.gh.CreateCheckRun(ctx, b.repo(), github.CheckRunWrite{
			Name: e.cfg.CheckName, HeadSHA: pr.HeadSHA, ExternalID: MessageID(b.repo(), pr.Number, pr.HeadSHA),
			Status: "in_progress", StartedAt: &now,
			Output: &github.CheckRunOutput{
				Title: "Review in progress", Summary: keepEnqueueHistory(progressSummary(b, nil, recorded{}, ""), run),
				Text: encodeState(st),
			},
		})
		if err != nil {
			e.ghError(ctx, l, b, "create_check", err)
			cancel(nil)
			e.release(ctx, key, usage)
			e.done(key)
			close(r.done)
			return false, false, true
		}
		if created.StartedAt.IsZero() {
			created.StartedAt = now
		}
		if usage != nil && st.Trace != nil {
			usage.persisted = true
		}
		run = created
		l.InfoContext(ctx, "review check created", "check_run", run.ID)
	} else {
		st, _ := LoadState(run.Text)
		gate, changed := e.recoveryGate(b, pr, st.Gate)
		gate, retained := e.retainGate(b, pr, gate, false)
		changed = changed || retained
		if usage != nil && !usage.persisted {
			st.Trace = newTraceState(root, pr.Number)
			changed = changed || st.Trace != nil
		}
		if changed {
			st.Gate = gate
			updated, err := e.gh.UpdateCheckRun(ctx, b.repo(), run.ID, github.CheckRunWrite{Output: &github.CheckRunOutput{
				Title: "Recovering review context", Summary: keepEnqueueHistory(progressSummary(b, gate, RecordedTask(run.Summary), ""), run), Text: encodeState(st),
			}})
			if err != nil {
				e.ghError(ctx, l, b, "update_check", err)
				cancel(nil)
				e.release(ctx, key, usage)
				e.done(key)
				close(r.done)
				return false, false, true
			}
			run = updated
			if usage != nil && st.Trace != nil {
				usage.persisted = true
			}
		}
		l.InfoContext(ctx, "re-attaching to an in-progress review", "check_run", run.ID)
	}
	e.observeReviewTransition(ctx, b, pr.Number, run, kind)
	e.m.ReviewsStarted.WithLabelValues(b.Name, kind).Inc()
	delete(e.waiting, prKey{b.Name, pr.Number})
	e.wg.Add(1)
	go func() {
		defer close(r.done)
		defer e.wg.Done()
		defer e.done(key)
		defer cancel(nil)
		defer e.release(ctx, key, usage)
		if kind == "new" {
			e.queueMirror(rctx, b, pr, run, &CommentUpdate{Verdict: VerdictReviewing})
		}
		e.review(rctx, b, pr, run, l.With("check_run", run.ID))
	}()
	return false, false, false
}
