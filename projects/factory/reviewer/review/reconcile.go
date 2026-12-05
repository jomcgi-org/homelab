package review

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
)

// Focus names the PRs that a wakeup re-examines: PR numbers and head SHAs.
type Focus struct {
	PRs   map[int]bool
	Heads map[string]bool
}

func (f *Focus) covers(pr github.PullRequest) bool {
	return f == nil || f.PRs[pr.Number] || f.Heads[pr.HeadSHA]
}

// Empty reports a Focus that names nothing.
func (f Focus) Empty() bool { return len(f.PRs) == 0 && len(f.Heads) == 0 }

// Tick polls every binding once. Reviews it starts run in the background
// under ctx.
func (e *Engine) Tick(ctx context.Context) { e.tick(ctx, nil) }

// Reconcile is a Tick that reports whether it read every PR, so a caller
// can advance a checkpoint past the changes it covered.
func (e *Engine) Reconcile(ctx context.Context) bool { return e.tick(ctx, nil) }

// OpenPRs lists the open PR numbers of every binding, newest first, for a
// reconcile in chunks: after a restart the PRs most likely waiting on a
// review are reread first. ok is false when a listing failed or was
// incomplete.
func (e *Engine) OpenPRs(ctx context.Context) (numbers []int, ok bool) {
	ok = true
	for i := range e.cfg.Bindings {
		b := &e.cfg.Bindings[i]
		prs, complete, err := e.gh.ListPullRequests(ctx, b.repo(), b.BaseBranch)
		if err != nil || !complete {
			ok = false
			continue
		}
		for _, pr := range prs {
			numbers = append(numbers, pr.Number)
		}
	}
	slices.Sort(numbers)
	numbers = slices.Compact(numbers)
	slices.Reverse(numbers)
	return numbers, ok
}

// TickFocus is a Tick that re-examines only the focused PRs. It still lists
// the open PRs, so shared heads and closed PRs are seen, but it reads no
// other PR's review state. Merge groups of other PRs get no conclusion. It
// reports whether every focused PR was read.
func (e *Engine) TickFocus(ctx context.Context, f Focus) bool {
	if f.Empty() {
		return true
	}
	return e.tick(ctx, &f)
}

func (e *Engine) tick(ctx context.Context, focus *Focus) bool {
	e.keepRoot(ctx)
	e.pruneArbiter()
	now := e.cfg.Now()
	// A root that its check state records waits for that check instead
	// (endSuperseded).
	e.endParked(func(p *parkedRoot) bool { return now.Sub(p.since) > parkedLimit && !p.usage.persisted }, "abandoned")
	snapshot := QueueSnapshot{ObservedAt: now.UTC(), Complete: true, Waiting: []QueueEntry{}, QuotaHeld: []QueueEntry{}}
	observed := map[queuePR]bool{}
	for i := range e.cfg.Bindings {
		if ctx.Err() != nil {
			return false
		}
		e.tickBinding(ctx, &e.cfg.Bindings[i], &snapshot, focus, observed)
	}
	e.startCleanupProbes(ctx)
	if focus != nil {
		// A partial pass replaces only its own PRs' queue entries, so a
		// reconcile in chunks builds the whole queue after a restart.
		e.mu.Lock()
		e.queueSnapshot = mergeSnapshot(e.queueSnapshot, snapshot, focus, observed)
		e.mu.Unlock()
		return snapshot.Complete
	}
	e.mu.Lock()
	e.queueSnapshot = snapshot
	e.mu.Unlock()
	// The worker may discover a comment limit after a check was completed.
	// Refresh its notice only after every binding's merge groups reconcile.
	e.noteCommentLimits(ctx)
	return snapshot.Complete
}

type cleanupRequest struct {
	b        *Binding
	pr       github.PullRequest
	ref      *SessionRef
	attempt  int
	eligible bool // The check requested cleanup in this poll.
}

type cleanupCheck struct {
	binding string
	cancel  context.CancelFunc
	result  <-chan bool
}

type candidate struct {
	pr  github.PullRequest
	run *github.CheckRun
}

func (e *Engine) tickBinding(ctx context.Context, b *Binding, snapshot *QueueSnapshot, focus *Focus, observed map[queuePR]bool) {
	repo := b.repo()
	bl := e.log.With("binding", b.Name, "repo", repo)
	if b.startupBefore == nil {
		boundary, err := e.gh.PullRequestCreationBoundary(ctx, repo)
		if err != nil {
			e.ghError(ctx, bl, b, "creation_boundary", err)
			snapshot.Complete = false
			e.mergeGroups(ctx, b, nil, nil, nil)
			return
		}
		b.startupBefore = &boundary
	}
	if focus == nil {
		// observeStarved reuses only the check reads of this full pass.
		e.mu.Lock()
		e.checksRead = map[headKey]bool{}
		e.mu.Unlock()
	}
	prs, complete, err := e.gh.ListPullRequests(ctx, repo, b.BaseBranch)
	if err != nil {
		e.ghError(ctx, bl, b, "list_pulls", err)
		snapshot.Complete = false
		e.mergeGroups(ctx, b, nil, nil, nil)
		return
	}
	if !complete {
		snapshot.Complete = false
		bl.WarnContext(ctx, "the open PR listing is longer than the client reads; PRs past it are not reviewed this poll", "listed", len(prs))
	}
	e.supersede(b, prs, complete)
	e.endSuperseded(ctx, b, prs, complete)
	e.recoverRoots(ctx, b, prs, complete)
	if !b.closedScanDone && !e.cfg.Now().Before(b.closedScanAfter) {
		b.closedScanDone = e.endClosedReviews(ctx, b)
	}
	e.noteHeads(b, prs, complete)
	e.sweepSessions(ctx, b, prs, complete, bl)
	e.noteWaiting(b, prs, complete)
	counts, labels := readyHeads(b, prs)
	scan := e.recoveryScan(b, prs)

	var attach, start []candidate
	reviews := map[int]*github.CheckRun{}
	// unknown lists PRs whose review state this poll could not read. Their
	// merge groups get no conclusion this poll (HOME-751).
	unknown := map[int]bool{}
	heldHeads := map[string]*github.CheckRun{}
	for _, pr := range prs {
		if focus != nil && focus.Heads[pr.HeadSHA] {
			observed[queuePR{repo, pr.Number}] = true
		}
		if pr.BaseRef != b.BaseBranch || pr.HeadSHA == "" || pr.Draft {
			continue
		}
		if !focus.covers(pr) {
			// This pass read nothing about the PR: its merge group waits.
			unknown[pr.Number] = true
			continue
		}
		if !complete || counts[pr.HeadSHA] > 1 || e.pendingHold(headKey{b.Name, pr.HeadSHA}) != nil {
			if w := e.waiting[prKey{b.Name, pr.Number}]; w != nil {
				w.held = true
			}
			e.retainGate(b, pr, &Gate{SharedHead: true, Labels: labels[pr.HeadSHA]}, false)
			cur, held := heldHeads[pr.HeadSHA]
			if !held {
				// Await the worker so it cannot overwrite the hold.
				if !e.stopSharedHead(ctx, b, pr.HeadSHA) {
					snapshot.Complete = false
					return
				}
				if run, err := e.reviewCheck(ctx, b, pr.HeadSHA); err == nil {
					cur = e.holdSharedHead(ctx, b, pr, run, labels[pr.HeadSHA])
				}
				heldHeads[pr.HeadSHA] = cur
			}
			reviews[pr.Number] = cur
			e.replayComment(ctx, b, pr, cur)
			continue
		}
		if w := e.waiting[prKey{b.Name, pr.Number}]; w != nil && w.held {
			w.observed = e.cfg.Now()
			w.since, w.readySince, w.held = w.observed, w.observed, false
		}
		if b.skipped(&pr) || e.isRunning(headKey{b.Name, pr.HeadSHA}) {
			delete(e.waiting, prKey{b.Name, pr.Number})
			continue
		}
		run, err := e.reviewCheck(ctx, b, pr.HeadSHA)
		if err != nil {
			snapshot.Complete = false
			reviews[pr.Number] = nil // Unknown approval must not authorize a queued group.
			unknown[pr.Number] = true
			continue
		}
		reviews[pr.Number] = run
		revoked, trigger, unread := e.decisionsChanged(ctx, b, pr, run)
		foreign := run != nil && run.ExternalID != MessageID(repo, pr.Number, pr.HeadSHA)
		recovered := e.recoverPR(ctx, b, pr, scan)
		switch {
		case !recovered && (sharedHeadHeld(run) || !foreign):
			snapshot.Complete = false
			reviews[pr.Number] = nil // An unconfirmed context must not authorize a queued group.
			unknown[pr.Number] = true
		case sharedHeadHeld(run):
			// A resolved duplicate needs its remaining PR reviewed afresh.
			start = append(start, candidate{pr, run})
		case foreign:
			// A replacement PR cannot inherit an earlier PR's unknown holds.
			if run.Status != "completed" {
				e.cancelTask(ctx, b, RecordedTask(run.Summary).ID, e.prLog(b, pr))
			}
			reviews[pr.Number] = e.holdSharedHead(ctx, b, pr, run, labels[pr.HeadSHA])
			if reviews[pr.Number] != nil && recovered {
				start = append(start, candidate{pr, reviews[pr.Number]})
			}
		case run == nil || (run.Status == "completed" && run.Conclusion == ConclusionCancelled):
			// A cancelled review is no review: the head is current again.
			start = append(start, candidate{pr, nil})
		case run.Status != "completed":
			delete(e.waiting, prKey{b.Name, pr.Number})
			attach = append(attach, candidate{pr, run})
		case unread:
			snapshot.Complete = false
			reviews[pr.Number] = nil // An unconfirmed decision must not let a pass enqueue.
			unknown[pr.Number] = true
		case revoked:
			// Joe edited or deleted a decision this review relied on: withdraw
			// the pass, and review the head again until a review runs. Its
			// State keeps the decisions, so every poll retries.
			if run.Conclusion == ConclusionSuccess {
				updated, err := e.updateReviewVerdict(ctx, b, run.ID, github.CheckRunWrite{
					Status: "completed", Conclusion: ConclusionFailure,
					Output: &github.CheckRunOutput{
						Title:   "Joe's decision changed",
						Summary: "A decision of Joe's that this review relied on was edited or deleted. A new review of this head is required before it can pass.",
						Text:    run.Text,
					},
				})
				if err != nil {
					e.ghError(ctx, e.prLog(b, pr), b, "update_check", err)
				} else {
					run = updated
				}
			}
			reviews[pr.Number] = nil
			start = append(start, candidate{pr, run})
		case trigger > 0:
			// invariant: HOME-193-1
			// Persist the consumed comment with the new check, so scheduling
			// retries remain possible until a slot and check actually exist.
			next := *run
			st, _ := LoadState(run.Text)
			st.DecisionComment = trigger
			next.Text = encodeState(st)
			start = append(start, candidate{pr, &next})
		case e.capRecheck(b, pr, run):
			// HOME-756: the connector marked the PR at its review cap after
			// this failed review; review the head again with the cap.
			reviews[pr.Number] = nil
			start = append(start, candidate{pr, run})
		case e.semgrepChanged(ctx, b, pr, run):
			// Withdraw a stale pass even when all review slots are occupied.
			if run.Conclusion == ConclusionSuccess {
				st, _ := LoadState(run.Text)
				st.Semgrep = nil                     // A new review stays required if the scan changes back.
				st.TaskID = e.sourceTask(b, run, st) // The new summary drops a legacy task reference.
				updated, err := e.updateReviewVerdict(ctx, b, run.ID, github.CheckRunWrite{
					Status: "completed", Conclusion: ConclusionFailure,
					Output: &github.CheckRunOutput{Title: "Semgrep evidence changed", Summary: "Semgrep evidence changed on this head. A new review is required before it can pass.", Text: encodeState(st)},
				})
				if err != nil {
					e.ghError(ctx, e.prLog(b, pr), b, "update_check", err)
				} else {
					run = updated
				}
			}
			reviews[pr.Number] = nil
			start = append(start, candidate{pr, run})
		default:
			cur, pending, ready := e.reconcileIssues(ctx, b, pr, run)
			reviews[pr.Number] = cur
			if pending {
				if ready && cur != nil {
					start = append(start, candidate{pr, cur})
				}
				continue
			}
			delete(e.waiting, prKey{b.Name, pr.Number})
			cur, held := e.reconcileGate(ctx, b, pr, cur)
			// A failed write returns nil; do not refetch the stale pass.
			reviews[pr.Number] = cur
			if !held && cur != nil && cur.Conclusion == ConclusionSuccess {
				var unread bool
				reviews[pr.Number], unread = e.maybeEnqueue(ctx, b, pr, cur)
				unknown[pr.Number] = unread
			}
			e.replayComment(ctx, b, pr, reviews[pr.Number])
		}
	}
	// Stop cleanup for checks that are no longer candidates on this binding.
	pending := make(map[int64]bool, len(attach))
	for _, c := range attach {
		pending[c.run.ID] = true
	}
	for id, req := range e.cleanupRequests {
		if req.b.Name == b.Name && !pending[id] && focus.covers(req.pr) {
			delete(e.cleanupRequests, id)
		}
	}
	for id, check := range e.cleanupChecks {
		if check.binding == b.Name && !pending[id] && focus == nil {
			check.cancel()
			select {
			case <-check.result:
				delete(e.cleanupChecks, id)
			default:
			}
		}
	}
	e.dateWaiting(ctx, b, start)
	priorities, verified := e.reviewPriorities(ctx, b, start)
	snapshot.Complete = snapshot.Complete && verified
	e.prioritize(b, start, priorities)
	// Reviews already in progress (after a restart) go before new heads.
	prioritizeResumed(b, attach)
	waiting := append(attach, start...)
	for k := range e.backlog {
		if k.binding == b.Name && (focus == nil || focus.Heads[k.sha]) {
			delete(e.backlog, k)
		}
	}
	if focus != nil {
		for _, c := range waiting {
			delete(e.backlog, headKey{b.Name, c.pr.HeadSHA})
		}
	}
	for i, c := range waiting {
		full, quotaHeld, incomplete := e.begin(ctx, b, c.pr, c.run)
		if incomplete {
			snapshot.Complete = false
		}
		if !full {
			if quotaHeld {
				snapshot.QuotaHeld = append(snapshot.QuotaHeld, QueueEntry{
					Repository: repo, PullRequest: c.pr.Number, Head: c.pr.HeadSHA,
				})
			}
			continue
		}
		bl.DebugContext(ctx, "review slots full", "waiting", len(waiting)-i)
		for j, queued := range waiting[i:] {
			if e.isRunning(headKey{b.Name, queued.pr.HeadSHA}) {
				continue
			}
			e.backlog[headKey{b.Name, queued.pr.HeadSHA}] = true
			entry := QueueEntry{
				Repository: repo, PullRequest: queued.pr.Number, Head: queued.pr.HeadSHA,
				Resume: i+j < len(attach), Priority: priorities[queued.pr.Number],
			}
			if j > 0 && quotaRecorded(queued) {
				// Capacity stopped this pass before checking this head's quota.
				snapshot.Complete = false
				continue
			}
			entry.Position = len(snapshot.Waiting) + 1
			snapshot.Waiting = append(snapshot.Waiting, entry)
		}
		break
	}
	if focus == nil {
		e.observeStarved(ctx, b, start)
	} else {
		e.refreshStarved(b)
	}
	e.mergeGroups(ctx, b, prs, reviews, unknown)
}

// observeStarved sets the starvation gauges from a full poll's starts: heads
// with no running review that have waited StarveAfter or longer and, when
// the binding reviews after checks, have green required checks. The wait
// counts from the head's push or ready time, as the start order does.
// Ordering lets such a head take the next free slot, so the gauges stay at
// zero unless that cannot happen. A head that begin checked this poll is
// not read again. Focused passes between full passes only drop heads
// (refreshStarved).
func (e *Engine) observeStarved(ctx context.Context, b *Binding, start []candidate) {
	now := e.cfg.Now()
	starved := map[int]starvedHead{}
	e.mu.Lock()
	read := e.checksRead
	e.checksRead = map[headKey]bool{}
	e.mu.Unlock()
	for _, c := range start {
		key := headKey{b.Name, c.pr.HeadSHA}
		w := e.waiting[prKey{b.Name, c.pr.Number}]
		if w == nil || w.since.IsZero() || e.isRunning(key) {
			continue
		}
		wait := now.Sub(w.since)
		if wait < e.cfg.StarveAfter {
			continue
		}
		if b.ReviewAfterChecks {
			// Reuse this poll's read from begin; read only heads it did not reach.
			green, ok := read[key]
			if !ok {
				var err error
				green, err = e.requiredGreen(ctx, b, c.pr.HeadSHA, e.prLog(b, c.pr))
				if err != nil {
					continue
				}
			}
			if !green {
				continue
			}
		}
		starved[c.pr.Number] = starvedHead{sha: c.pr.HeadSHA, since: w.since}
	}
	e.starved[b.Name] = starved
	e.setStarved(b)
}

// starvedHead is a head that the last full pass counted as starved.
type starvedHead struct {
	sha   string
	since time.Time
}

// refreshStarved updates the gauges between full passes, which in webhook
// mode run about once an hour. It drops a counted head once its review runs
// or its PR moved to another head, stopped waiting or closed. A head that
// starves between full passes is counted at the next full pass.
func (e *Engine) refreshStarved(b *Binding) {
	for number, h := range e.starved[b.Name] {
		w := e.waiting[prKey{b.Name, number}]
		if w == nil || w.sha != h.sha || e.isRunning(headKey{b.Name, h.sha}) {
			delete(e.starved[b.Name], number)
		}
	}
	e.setStarved(b)
}

func (e *Engine) setStarved(b *Binding) {
	now := e.cfg.Now()
	oldest := time.Duration(0)
	for _, h := range e.starved[b.Name] {
		oldest = max(oldest, now.Sub(h.since))
	}
	e.m.StarvedHeads.WithLabelValues(b.Name).Set(float64(len(e.starved[b.Name])))
	e.m.OldestStarvedSeconds.WithLabelValues(b.Name).Set(oldest.Seconds())
}

// quotaRecorded reports the pause recorded on this head's current check.
func quotaRecorded(c candidate) bool {
	return c.run != nil && !RecordedTask(c.run.Summary).QuotaSince.IsZero()
}

// readyHeads includes skipped PRs, which must not borrow a shared head's pass.
func readyHeads(b *Binding, prs []github.PullRequest) (map[string]int, map[string][]string) {
	counts := map[string]int{}
	labels := map[string][]string{}
	for _, pr := range prs {
		if pr.BaseRef == b.BaseBranch && pr.HeadSHA != "" && !pr.Draft {
			counts[pr.HeadSHA]++
			labels[pr.HeadSHA] = append(labels[pr.HeadSHA], gateLabels(b, pr.Labels)...)
		}
	}
	for head, ls := range labels {
		sort.Strings(ls)
		labels[head] = slices.Compact(ls)
	}
	return counts, labels
}

func sharedHeadHeld(run *github.CheckRun) bool {
	return run != nil && run.Status == "completed" && run.Conclusion == ConclusionFailure && strings.Contains(run.Summary, duplicateHeadMarker)
}

// stopSharedHead also waits for any check write already in progress.
func (e *Engine) stopSharedHead(ctx context.Context, b *Binding, sha string) bool {
	e.mu.Lock()
	r := e.inflight[headKey{b.Name, sha}]
	if r != nil {
		r.cancel(errDuplicateHead)
	}
	e.mu.Unlock()
	if r != nil {
		select {
		case <-r.done:
		case <-ctx.Done():
			return false
		}
	}
	return true
}

func (e *Engine) pendingHold(key headKey) *github.CheckRun {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.pendingHolds[key]
}

// prioritizeResumed keeps the existing order of in-progress checks ahead of
// new starts. Running workers keep their slots without passing through it.
func prioritizeResumed(b *Binding, attach []candidate) {
	sort.SliceStable(attach, func(i, j int) bool {
		pi, pj := attach[i].pr, attach[j].pr
		ei, ej := containsFold(b.EnqueueAuthors, pi.Author), containsFold(b.EnqueueAuthors, pj.Author)
		if ei != ej {
			return ei
		}
		return pi.UpdatedAt.After(pj.UpdatedAt)
	})
}

// noteWaiting records every eligible head before check/recovery reads, even
// when all slots are full. Failed reads must not lose a head's place in line.
func (e *Engine) noteWaiting(b *Binding, prs []github.PullRequest, complete bool) {
	listed := make(map[int]github.PullRequest, len(prs))
	for _, pr := range prs {
		listed[pr.Number] = pr
	}
	for key, w := range e.waiting {
		if key.binding != b.Name {
			continue
		}
		pr, ok := listed[key.number]
		if !ok {
			// A page shift can omit an open PR from one complete listing.
			if complete {
				w.unlisted++
				if w.unlisted >= closedAfter {
					delete(e.waiting, key)
				}
			}
			continue
		}
		w.unlisted = 0
		if pr.HeadSHA != w.sha || pr.BaseRef != b.BaseBranch || pr.Draft || b.skipped(&pr) {
			delete(e.waiting, key)
		}
	}
	now := e.cfg.Now()
	for _, pr := range prs {
		if pr.BaseRef != b.BaseBranch || pr.HeadSHA == "" || pr.Draft || b.skipped(&pr) {
			continue
		}
		key := prKey{b.Name, pr.Number}
		if e.waiting[key] == nil {
			e.waiting[key] = &waitingHead{sha: pr.HeadSHA, since: now, observed: now}
		}
	}
}

// dateWaiting recovers eligible arrival across polls.
func (e *Engine) dateWaiting(ctx context.Context, b *Binding, start []candidate) {
	for _, c := range start {
		pr := c.pr
		w := e.waiting[prKey{b.Name, pr.Number}]
		// A completed review needing another pass joins at its new observation,
		// rather than inheriting the age of a head that already had a slot.
		if c.run != nil || pr.HeadRepo == "" || pr.HeadRef == "" {
			continue
		}
		if w.arrival.IsZero() {
			arrival, err := e.gh.HeadRefChangedAt(ctx, b.repo(), pr.HeadRepo, pr.HeadRef, pr.HeadSHA)
			if err != nil || arrival.IsZero() {
				continue
			}
			w.arrival = arrival
		}
		// The same SHA can return from draft between two ready listings.
		// Backdate only with a current readiness read.
		w.since = w.observed
		ready, err := e.readySince(ctx, b, pr)
		if err == nil && !ready.IsZero() {
			w.since = w.arrival
			if ready.After(w.readySince) {
				w.readySince = ready
			}
		}
		if w.readySince.After(w.since) {
			w.since = w.readySince
		}
	}
}

// Cache bounds for readySince. One GraphQL read costs points from a
// 5,000 points/h budget (HOME-751), so a steady poll must make none.
const (
	readyCacheMax = 512
	readyCacheTTL = time.Hour
)

type readyKey struct {
	repo, sha string
	number    int
}

// readyStamp is the polled PR data that moves with a label or draft change.
type readyStamp struct {
	updated time.Time
	draft   bool
	labels  string
}

type readyEntry struct {
	stamp readyStamp
	ready time.Time
	at    time.Time
}

// readySince returns PullRequestReadySince from the cache while the head and
// the polled UpdatedAt, draft state and labels match the cached read, up to
// readyCacheTTL. Only the polling goroutine calls it. Errors are not cached.
func (e *Engine) readySince(ctx context.Context, b *Binding, pr github.PullRequest) (time.Time, error) {
	key := readyKey{repo: b.repo(), sha: pr.HeadSHA, number: pr.Number}
	stamp := readyStamp{updated: pr.UpdatedAt, draft: pr.Draft, labels: strings.Join(slices.Sorted(slices.Values(pr.Labels)), "\x00")}
	now := e.cfg.Now()
	if c, ok := e.readyCache[key]; ok && c.stamp == stamp && now.Sub(c.at) < readyCacheTTL {
		return c.ready, nil
	}
	ready, err := e.gh.PullRequestReadySince(ctx, b.repo(), pr, b.SkipLabels)
	if err != nil {
		delete(e.readyCache, key)
		return ready, err
	}
	if e.readyCache == nil {
		e.readyCache = map[readyKey]readyEntry{}
	}
	for len(e.readyCache) >= readyCacheMax {
		// Drop expired entries first, then the oldest read.
		var oldest readyKey
		for k, c := range e.readyCache {
			if now.Sub(c.at) >= readyCacheTTL {
				delete(e.readyCache, k)
			} else if oldest == (readyKey{}) || c.at.Before(e.readyCache[oldest].at) {
				oldest = k
			}
		}
		if len(e.readyCache) >= readyCacheMax {
			delete(e.readyCache, oldest)
		}
	}
	e.readyCache[key] = readyEntry{stamp: stamp, ready: ready, at: now}
	return ready, nil
}

// DefaultStarveAfter is the wait after which a head goes ahead of priority
// order. On 2026-12-04 eight busy slots and a steady flow of high-priority
// heads left low and medium heads with green CI unreviewed for hours.
const DefaultStarveAfter = 45 * time.Minute

// invariant: FACT-406
// invariant: HOME-1728-1
// prioritize orders starts by native issue priority, author priority,
// eligible arrival, then PR number. A head that has waited StarveAfter goes
// first, oldest wait first, so no priority can hold it back for ever.
func (e *Engine) prioritize(b *Binding, start []candidate, priorities map[int]string) {
	now := e.cfg.Now()
	starved := func(w *waitingHead) bool {
		return w != nil && !w.since.IsZero() && now.Sub(w.since) >= e.cfg.StarveAfter
	}
	sort.SliceStable(start, func(i, j int) bool {
		pi, pj := start[i].pr, start[j].pr
		wi, wj := e.waiting[prKey{b.Name, pi.Number}], e.waiting[prKey{b.Name, pj.Number}]
		si, sj := starved(wi), starved(wj)
		if si != sj {
			return si
		}
		if si && !wi.since.Equal(wj.since) {
			return wi.since.Before(wj.since)
		}
		ri, rj := priorityRank(priorities[pi.Number]), priorityRank(priorities[pj.Number])
		if ri != rj {
			return ri > rj
		}
		ei, ej := containsFold(b.EnqueueAuthors, pi.Author), containsFold(b.EnqueueAuthors, pj.Author)
		if ei != ej {
			return ei
		}
		if !wi.since.Equal(wj.since) {
			return wi.since.Before(wj.since)
		}
		return pi.Number < pj.Number
	})
}

// supersede cancels running reviews of heads no open PR into the base
// still has. Another PR at the same commit keeps its review running. A PR
// listed at another head superseded its review at once; one left out of
// closedAfter complete listings in a row closed. An incomplete listing
// proves no PR closed.
func (e *Engine) supersede(b *Binding, prs []github.PullRequest, complete bool) {
	heads := map[string]bool{}
	open := map[int]bool{}
	for _, pr := range prs {
		if pr.BaseRef == b.BaseBranch {
			heads[pr.HeadSHA] = true
			open[pr.Number] = true
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for key, r := range e.inflight {
		switch {
		case key.binding != b.Name:
		case heads[key.sha]:
			r.unlisted = 0
		case open[r.number]:
			r.cancel(errSuperseded)
		case complete:
			if r.unlisted++; r.unlisted >= closedAfter {
				r.cancel(errClosed)
			}
		}
	}
}

func (e *Engine) isRunning(key headKey) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, ok := e.inflight[key]
	return ok
}

func (e *Engine) done(key headKey) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.inflight, key)
	e.m.InFlight.Set(float64(len(e.inflight)))
	e.freed[key.sha] = true
	select {
	case e.slotFree <- struct{}{}:
	default:
	}
}

// SlotFreed signals after a review ends. Its own check write is not a
// webhook wakeup, so the waker reads Freed to enqueue a pass or to start a
// head that waited for the slot.
func (e *Engine) SlotFreed() <-chan struct{} { return e.slotFree }

// Freed returns a Focus on the heads whose review ended since the last call
// and on every head that waits for a slot.
func (e *Engine) Freed() Focus {
	f := Focus{Heads: map[string]bool{}}
	e.mu.Lock()
	for sha := range e.freed {
		f.Heads[sha] = true
	}
	clear(e.freed)
	e.mu.Unlock()
	for k := range e.backlog {
		f.Heads[k.sha] = true
	}
	return f
}

func (e *Engine) prLog(b *Binding, pr github.PullRequest) *slog.Logger {
	return e.log.With("binding", b.Name, "repo", b.repo(), "pr", pr.Number, "sha", pr.HeadSHA)
}

// reviewCheck is the latest review check run from the reviewer App on a
// commit, or nil.
func (e *Engine) reviewCheck(ctx context.Context, b *Binding, sha string) (*github.CheckRun, error) {
	runs, err := e.gh.ListCheckRuns(ctx, b.repo(), sha, github.CheckRunFilter{Name: e.cfg.CheckName, AppID: e.cfg.AppID})
	if err != nil {
		e.ghError(ctx, e.log.With("binding", b.Name, "repo", b.repo(), "sha", sha), b, "check_runs", err)
		return nil, err
	}
	var latest *github.CheckRun
	for i := range runs {
		r := &runs[i]
		if r.Name != e.cfg.CheckName || r.AppID != e.cfg.AppID || r.HeadSHA != sha {
			continue
		}
		if latest == nil || r.ID > latest.ID {
			latest = r
		}
	}
	return latest, nil
}

// invariant: FACT-302
// Reasons serves the goal reasons API (HOME-302). It answers only from the
// reviewer's own completed check on this head: the check's goal verdicts
// must judge the head on the evidence digest it published, and a fresh read
// of the PR's issue evidence must still give that digest. It then reads the
// audit record the check names, so no later or unused reply answers. The
// reply is durable before the check publishes its AuditID.
func (e *Engine) Reasons(ctx context.Context, repo string, number int, head string) (GoalReasons, bool, error) {
	audit, ok := e.cfg.GoalAudit.(goalRecords)
	if !ok {
		return GoalReasons{}, false, errors.New("goal audit unavailable")
	}
	for i := range e.cfg.Bindings {
		b := &e.cfg.Bindings[i]
		if b.repo() != repo || b.ItsaplanProject == "" {
			continue
		}
		run, err := e.reviewCheck(ctx, b, head)
		if err != nil {
			return GoalReasons{}, false, err
		}
		if run == nil || run.Status != "completed" || run.ExternalID != MessageID(repo, number, head) ||
			(run.Conclusion != ConclusionFailure && run.Conclusion != ConclusionSuccess) {
			continue
		}
		st, ok := LoadState(run.Text)
		if !ok || st.IssuesPending || st.Goal == nil || st.Goal.Head != head || st.Goal.Digest != st.IssueDigest {
			continue
		}
		prs, complete, err := e.gh.ListPullRequests(ctx, repo, b.BaseBranch)
		if err != nil {
			return GoalReasons{}, false, err
		}
		if !complete {
			return GoalReasons{}, false, errors.New("incomplete pull request list")
		}
		for _, pr := range prs {
			if pr.Number != number || pr.HeadSHA != head {
				continue
			}
			files, err := e.gh.PullRequestFiles(ctx, repo, number)
			if err != nil {
				return GoalReasons{}, false, err
			}
			fresh := e.issueContext(ctx, b, pr, files)
			if len(fresh.Pending) > 0 {
				return GoalReasons{}, false, errors.New("goal evidence unreadable")
			}
			if goalKey(fresh) == "" || goalKey(fresh) != st.GoalKey || issueDigest(fresh) != st.IssueDigest {
				return GoalReasons{}, false, nil // The issue changed; the next check answers.
			}
			return selectedReasons(audit, repo, number, head, st.GoalKey, st.Goal)
		}
	}
	return GoalReasons{}, false, nil
}
