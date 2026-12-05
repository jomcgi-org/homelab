package review

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/reviewer/config"
)

// maxPreviousLookups bounds the earlier heads whose review check is read.
const maxPreviousLookups = 20

type historyKey struct {
	prKey
	head     string
	sameHead bool // Same-head replay and prior-state lookup can fail independently.
}

type historyRetry struct {
	delay time.Duration
	after time.Time
}

func (e *Engine) historyDeferred(key historyKey) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cfg.Now().Before(e.historyRetries[key].after)
}

func (e *Engine) recordHistoryRead(key historyKey, failed bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !failed {
		delete(e.historyRetries, key)
		return
	}
	if e.historyRetries == nil {
		e.historyRetries = make(map[historyKey]historyRetry)
	}
	retry, repeated := e.historyRetries[key]
	// Preserve the next-poll retry for an isolated failure.
	if repeated {
		retry.delay = min(max(time.Minute, 2*retry.delay), 8*time.Minute)
		retry.after = e.cfg.Now().Add(retry.delay)
	}
	e.historyRetries[key] = retry
}

// previousState reads the State kept by the review of the newest earlier
// head of the PR that has one, and that head. One GraphQL read lists the
// heads that carry a completed review check, or may carry one past what it
// lists; only those are read. A review
// that ended without a report keeps none and is skipped. When the search
// stops at a bound (an older timeline than was read, or more reviewed heads
// than maxPreviousLookups), unknown says so instead of starting fresh.
func (e *Engine) previousState(ctx context.Context, b *Binding, pr github.PullRequest) (st State, head, unknown string, err error) {
	key := historyKey{prKey{b.Name, pr.Number}, pr.HeadSHA, false}
	if e.historyDeferred(key) {
		return State{}, "", "", errPriorStateUnread
	}
	defer func() { e.recordHistoryRead(key, err != nil) }()

	hist, err := e.gh.PullRequestHeads(ctx, b.repo(), pr.Number, github.CheckRunFilter{Name: e.cfg.CheckName, AppID: e.cfg.AppID})
	if err == nil && hist.HeadSHA != pr.HeadSHA {
		err = errors.New("PR head changed during history read")
	}
	if err != nil {
		e.ghError(ctx, e.prLog(b, pr), b, "pull_request_heads", err)
		return State{}, "", "", err
	}
	return e.previousStateFrom(ctx, b, pr, hist)
}

type rootScan struct {
	head, before string
	revisit      bool
}

// invariant: HOME-650-1
// recoverRoots advances at most one page per open PR per poll. An empty
// cursor on a recorded head marks its history as fully examined.
func (e *Engine) recoverRoots(ctx context.Context, b *Binding, prs []github.PullRequest, complete bool) {
	if !complete {
		return
	}
	openHeads := map[string]bool{}
	for _, pr := range prs {
		openHeads[pr.HeadSHA] = true
	}
	listed := map[prKey]bool{}
	for _, pr := range prs {
		key := prKey{b.Name, pr.Number}
		listed[key] = true
		scan := e.rootScans[key]
		if scan.head != pr.HeadSHA || (scan.before == "" && scan.revisit) {
			scan = rootScan{head: pr.HeadSHA}
		} else if scan.before == "" {
			continue
		}
		page, err := e.gh.PullRequestHeadsBefore(ctx, b.repo(), pr.Number, github.CheckRunFilter{Name: e.cfg.CheckName, AppID: e.cfg.AppID}, scan.before)
		if err == nil && page.HeadSHA != pr.HeadSHA {
			err = errors.New("PR head changed during history read")
		}
		if err != nil {
			e.ghError(ctx, e.prLog(b, pr), b, "pull_request_heads", err)
			continue
		}
		if !e.endPreviousHead(ctx, b, pr, page, openHeads, &scan) {
			continue
		}
		scan.before = ""
		if page.Truncated {
			scan.before = page.StartCursor
		}
		e.rootScans[key] = scan
	}
	for key := range e.rootScans {
		if key.binding == b.Name && !listed[key] {
			delete(e.rootScans, key)
		}
	}
}

// closedScanBackoff spaces closed-PR scans after a refused read or write,
// so a head that keeps failing costs one pass per interval, not per poll.
const closedScanBackoff = 5 * time.Minute

// endClosedReviews reconciles recent closures once per process. Keep the
// window fixed across retries so a refused write cannot age out. Only heads
// with an in-progress check of the App need a REST read.
func (e *Engine) endClosedReviews(ctx context.Context, b *Binding) bool {
	prs, _, err := e.gh.PullRequestsUpdatedSince(ctx, b.repo(), b.closedScanSince)
	if err != nil {
		e.ghError(ctx, e.log, b, "recent_closed_pulls", err)
		b.closedScanAfter = e.cfg.Now().Add(closedScanBackoff)
		return false
	}
	done, failed := true, false
	seen := map[int]bool{}
	for _, pr := range slices.Backward(prs) {
		if b.closedFinished[pr.Number] || seen[pr.Number] {
			continue
		}
		seen[pr.Number] = true
		if pr.State != "closed" || pr.BaseRef != b.BaseBranch || pr.UpdatedAt.Before(b.closedScanSince) {
			continue
		}
		cursor := b.closedPages[pr.Number]
		hist, err := e.gh.PullRequestHeadsPage(ctx, b.repo(), pr.Number, github.CheckRunFilter{Name: e.cfg.CheckName, AppID: e.cfg.AppID}, cursor, maxPreviousLookups)
		if err == nil && hist.HeadSHA != pr.HeadSHA {
			err = errors.New("PR head changed during history read")
		}
		if err != nil {
			e.ghError(ctx, e.prLog(b, pr.PullRequest), b, "pull_request_heads", err)
			done, failed = false, true
			continue
		}
		seenHeads := map[string]bool{}
		// The final head is read unless the timeline reports its state.
		if cursor == "" && !slices.ContainsFunc(hist.Heads, func(h github.Head) bool { return h.SHA == pr.HeadSHA }) {
			hist.Heads = append(hist.Heads, github.Head{SHA: pr.HeadSHA, Active: true})
		}
		pageOK := true
		for _, head := range slices.Backward(hist.Heads) {
			if !head.Active || seenHeads[head.SHA] {
				continue
			}
			seenHeads[head.SHA] = true
			run, err := e.reviewCheck(ctx, b, head.SHA)
			if err != nil {
				pageOK = false
				continue
			}
			if _, ok := resumedTrace(run); !ok || run.Status != "in_progress" || run.ExternalID != MessageID(b.repo(), pr.Number, head.SHA) {
				continue
			}
			if !e.complete(ctx, b, run, Outcome{Conclusion: ConclusionCancelled, Output: github.CheckRunOutput{
				Title: "Review cancelled", Summary: "The pull request closed.",
			}}, e.prLog(b, pr.PullRequest)) {
				pageOK = false
			}
		}
		if pageOK && !hist.Truncated {
			b.closedFinished[pr.Number] = true
			continue
		}
		done = false
		if pageOK {
			b.closedPages[pr.Number] = hist.StartCursor
		} else {
			failed = true
		}
	}
	if failed {
		b.closedScanAfter = e.cfg.Now().Add(closedScanBackoff)
	}
	return done
}

// endPreviousHead completes the PR's in-progress checks on its earlier
// heads as cancelled when a check records a review root and no worker in
// this process holds it. This covers a process that stopped during a quota
// wait and pushes that replaced the head before the restart: complete ends
// each recorded root once. Only heads flagged by the filtered check query need a REST read.
// A refused read or completion leaves the page eligible for retry.
func (e *Engine) endPreviousHead(ctx context.Context, b *Binding, pr github.PullRequest, hist *github.HeadHistory, openHeads map[string]bool, scan *rootScan) bool {
	readAll := true
	seen := map[string]bool{pr.HeadSHA: true}
	for i := len(hist.Heads) - 1; i >= 0; i-- {
		prev := hist.Heads[i].SHA
		if !hist.Heads[i].Active || seen[prev] {
			continue
		}
		seen[prev] = true
		key := headKey{b.Name, prev}
		if e.isRunning(key) {
			scan.revisit = true
			continue
		}
		var current *github.CheckRun
		if openHeads[prev] {
			var err error
			current, err = e.reviewCheck(ctx, b, prev)
			if err != nil || current == nil {
				readAll = false
				continue
			}
		}
		l := e.log.With("binding", b.Name, "repo", b.repo(), "pr", pr.Number, "sha", prev)
		runs, err := e.gh.ListCheckRuns(ctx, b.repo(), prev, github.CheckRunFilter{Name: e.cfg.CheckName, AppID: e.cfg.AppID, All: true, Status: "in_progress"})
		if err != nil {
			e.ghError(ctx, l, b, "check_runs", err)
			readAll = false
			continue
		}
		for i := range runs {
			run := &runs[i]
			if run.HeadSHA != prev || run.AppID != e.cfg.AppID || run.Name != e.cfg.CheckName || run.ExternalID != MessageID(b.repo(), pr.Number, prev) {
				continue
			}
			if _, ok := resumedTrace(run); !ok {
				continue
			}
			// A shared SHA still uses the latest check. An older run hidden
			// beneath it can finish without changing the visible check.
			if current != nil && run.ID >= current.ID {
				scan.revisit = true
				continue
			}
			if !e.complete(ctx, b, run, Outcome{Conclusion: ConclusionCancelled, Output: github.CheckRunOutput{Title: "Review cancelled", Summary: "A newer head of the PR replaced this one."}}, l) {
				readAll = false
			}
		}
	}
	return readAll
}

func (e *Engine) previousStateFrom(ctx context.Context, b *Binding, pr github.PullRequest, hist *github.HeadHistory) (st State, head, unknown string, err error) {
	// This PR's own reviews decide. Only a PR that has none on any earlier
	// head (a replacement PR) inherits the reviews of its shared commits,
	// so another PR's checkpoint never stops the walk before this PR's own
	// older history.
	// NoReport advances the round without supplying findings or an interdiff base.
	var exhaustedRound int
	defer func() { st.Round = max(st.Round, exhaustedRound) }()
	truncated := func() (State, string, string, error) {
		return State{Incomplete: true}, "", "its timeline has more commit and push events than the reviewer reads", nil
	}
	for _, inherit := range []bool{false, true} {
		if inherit && hist.Truncated {
			// This PR's own review may lie beyond the visible timeline.
			return truncated()
		}
		st, head, unknown, found, err := e.previousStateWalk(ctx, b, pr, hist, inherit, &exhaustedRound)
		if err != nil || found {
			return st, head, unknown, err
		}
	}
	return State{}, "", "", nil
}

func (e *Engine) previousStateWalk(ctx context.Context, b *Binding, pr github.PullRequest, hist *github.HeadHistory, inherit bool, exhaustedRound *int) (st State, head, unknown string, found bool, err error) {
	var merged State
	seen := map[string]bool{pr.HeadSHA: true}
	looked := 0
	for i := len(hist.Heads) - 1; i >= 0; i-- {
		h := hist.Heads[i]
		if seen[h.SHA] || !h.Checked {
			continue
		}
		seen[h.SHA] = true
		if looked == maxPreviousLookups {
			return State{Incomplete: true}, "", fmt.Sprintf("more than %d earlier heads carry a review check", maxPreviousLookups), true, nil
		}
		looked++
		run, st, lost, err := e.statefulReview(ctx, b, pr.Number, h.SHA, inherit, exhaustedRound)
		if err != nil {
			return State{}, "", "", true, err
		}
		if run == nil {
			if lost {
				return State{Incomplete: true}, "", "a review check of an earlier head keeps no readable review state", true, nil
			}
			continue
		}
		if inherit {
			// Recovery replays this PR's own reports. Missing foreign history
			// stays incomplete alongside findings from other shared heads.
			if head == "" {
				head, merged = h.SHA, st
			} else {
				mergeInheritedState(&merged, st)
			}
			if st.Incomplete {
				unknown = "an inherited review state is incomplete"
			}
			continue
		}
		if st.Incomplete {
			recovered, rec := e.recoverState(ctx, b, pr, run, st)
			if rec == replayDone {
				return recovered, h.SHA, "", true, nil
			}
			if rec == replayUnread {
				return State{}, "", "", false, errPriorStateUnread
			}
			return recovered, h.SHA, "the earlier review state is incomplete; known findings still require accounting and missing history keeps the check blocked", true, nil
		}
		return st, h.SHA, "", true, nil
	}
	return merged, head, unknown, head != "", nil
}

func mergeInheritedState(merged *State, st State) {
	merged.Incomplete = merged.Incomplete || st.Incomplete
	merged.Overflow = merged.Overflow || st.Overflow
	merged.Blocking = mergeFindings(merged.Blocking, st.Blocking)
	merged.Capped = mergeFindings(merged.Capped, st.Capped)
	// A blocker on any shared head needs accounting at its highest severity.
	merged.Capped = slices.DeleteFunc(merged.Capped, func(f Finding) bool {
		i := slices.IndexFunc(merged.Blocking, func(b Finding) bool { return b.ID == f.ID })
		if i < 0 {
			return false
		}
		if rank(f.Severity) < rank(merged.Blocking[i].Severity) {
			merged.Blocking[i] = f
		}
		return true
	})
	if st.Gate != nil {
		if merged.Gate == nil {
			merged.Gate = &Gate{}
		}
		merged.Gate.Findings = mergeFindings(merged.Gate.Findings, st.Gate.Findings)
	}
}

// statefulReview is the newest completed review check on sha that keeps
// review state. A later run that keeps none (a review that ended without a
// report, a split request, a cancelled attempt) does not hide it. lost says
// a newer completed run that is none of these keeps no readable state.
func (e *Engine) statefulReview(ctx context.Context, b *Binding, pr int, sha string, inherit bool, exhaustedRound *int) (run *github.CheckRun, st State, lost bool, err error) {
	runs, err := e.gh.ListCheckRuns(ctx, b.repo(), sha, github.CheckRunFilter{Name: e.cfg.CheckName, AppID: e.cfg.AppID, All: true})
	if err != nil {
		e.ghError(ctx, e.log.With("binding", b.Name, "repo", b.repo(), "sha", sha), b, "check_runs", err)
		return nil, State{}, false, err
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].ID > runs[j].ID })
	// This PR's own newest review is its state for the commit. With inherit
	// (a PR with no review of its own), every other review of the shared
	// commit is merged fail-closed: a newer clean review must not hide an
	// older incomplete or blocking one.
	var inherited *github.CheckRun
	var merged State
	sources := map[string]bool{}
	for i := range runs {
		r := &runs[i]
		if r.Name != e.cfg.CheckName || r.AppID != e.cfg.AppID || r.HeadSHA != sha || r.Status != "completed" ||
			r.Title == "Split this PR" || r.Conclusion == ConclusionCancelled {
			continue
		}
		if r.Title == "No review report" {
			if r.ExternalID == MessageID(b.repo(), pr, sha) {
				if saved, ok := LoadState(r.Text); ok {
					*exhaustedRound = max(*exhaustedRound, saved.Round)
				}
			}
			continue
		}
		if r.ExternalID != MessageID(b.repo(), pr, sha) {
			if !inherit || sources[r.ExternalID] {
				continue // Only each source PR's newest review of the commit counts.
			}
			sources[r.ExternalID] = true
			st, ok := LoadState(r.Text)
			if !ok {
				// Keep the readable sources' findings; the gap keeps it incomplete.
				st = State{Incomplete: true}
			}
			if inherited == nil {
				inherited, merged = r, st
				merged.Blocking, merged.Capped = slices.Clone(st.Blocking), slices.Clone(st.Capped)
				if merged.Gate != nil {
					g := *merged.Gate
					g.Findings = slices.Clone(g.Findings)
					merged.Gate = &g
				}
				continue
			}
			mergeInheritedState(&merged, st)
			continue
		}
		if st, ok := LoadState(r.Text); ok {
			return r, st, false, nil
		}
		return nil, State{}, true, nil
	}
	if inherited != nil {
		return inherited, merged, false, nil
	}
	return nil, State{}, false, nil
}

// mergeFindings adds each finding of more to list, keeping the higher
// severity of a shared ID.
func mergeFindings(list, more []Finding) []Finding {
	for _, f := range more {
		if i := slices.IndexFunc(list, func(o Finding) bool { return o.ID == f.ID }); i < 0 {
			list = append(list, f)
		} else if rank(f.Severity) < rank(list[i].Severity) {
			list[i] = f
		}
	}
	return list
}

// decisionsChanged re-checks the decisions of Joe's that a completed run's
// review relied on (State.Decisions). unread is a failed read: the pass
// cannot be confirmed on this poll.
func (e *Engine) decisionsChanged(ctx context.Context, b *Binding, pr github.PullRequest, run *github.CheckRun) (changed bool, trigger int64, unread bool) {
	if run == nil || run.Status != "completed" {
		return false, 0, false
	}
	st, ok := LoadState(run.Text)
	failed := run.Conclusion == ConclusionFailure && len(st.Blocking) > 0 && run.Title != "No review report"
	if !ok || (!failed && len(st.Decisions) == 0) {
		return false, 0, false
	}
	comments, _, err := e.trustedComments(ctx, b, pr)
	if err != nil {
		e.ghError(ctx, e.prLog(b, pr), b, "comments", err)
		return false, 0, len(st.Decisions) > 0
	}
	d := joeDecisions(b, pr, comments)
	if failed {
		for _, c := range d.Comments {
			if c.ID <= st.DecisionComment {
				continue
			}
			for _, f := range st.Blocking {
				if namesID(c.Body, f.ID) {
					trigger = max(trigger, c.ID)
					break
				}
			}
		}
	}
	return !d.Hold(st.Decisions), trigger, false
}

func machineComment(body string) bool {
	body = strings.TrimSpace(body)
	for _, marker := range config.DefaultMachineCommentMarkers {
		if strings.HasPrefix(body, marker) {
			return true
		}
	}
	return false
}

func authorControlsComment(c github.Comment) bool {
	return !c.ViaApp && ((c.Editor == "" && c.LastEditedAt == nil) || (c.Editor != "" && c.LastEditedAt != nil && strings.EqualFold(c.Editor, c.Author)))
}

// replay is the outcome of a replay of earlier review history.
type replay int

const (
	// replayUnread: a GitHub or kagent read failed. The evidence can
	// still exist, so the caller keeps the state incomplete and retries.
	replayUnread replay = iota
	// replayGap: the history cannot be replayed (gap). A retry cannot
	// recover it.
	replayGap
	replayDone
)

func (e *Engine) retrySameHeadHistory(ctx context.Context, b *Binding, pr github.PullRequest, run *github.CheckRun, saved State) (State, replay) {
	key := historyKey{prKey{b.Name, pr.Number}, pr.HeadSHA, true}
	if e.historyDeferred(key) {
		return saved, replayUnread
	}
	st, result := e.recoverState(ctx, b, pr, run, saved)
	e.recordHistoryRead(key, result == replayUnread)
	return st, result
}

// recoverState replays original reports back to a complete v2 checkpoint or
// the beginning of a complete PR timeline. It never infers resolution from a
// passing conclusion. Lossless legacy snapshots can reconstruct findings
// from expired tasks, but cannot prove their resolution. A failed read
// leaves the caller blocked until a later poll. Bounds, ambiguous
// identities, invalid reports and lost history (an expired task whose legacy
// record is lossy) are gaps: the state stays incomplete and blocked, and no
// approval clears it. A new PR is the way out.
func (e *Engine) recoverState(ctx context.Context, b *Binding, pr github.PullRequest, run *github.CheckRun, saved State) (State, replay) {
	var known []Finding        // Every readable earlier finding, for gap.
	overflow := saved.Overflow // Any earlier overflowed checkpoint on the walk.
	unread := func() (State, replay) { return saved, replayUnread }
	gap := func() (State, replay) { return carryKnown(saved, known, overflow), replayGap }
	hist, err := e.gh.PullRequestHeads(ctx, b.repo(), pr.Number, github.CheckRunFilter{Name: e.cfg.CheckName, AppID: e.cfg.AppID})
	if err == nil && hist.HeadSHA != pr.HeadSHA {
		err = errors.New("PR head changed during history read")
	}
	if err != nil {
		return unread()
	}
	type originalReport struct {
		id       int64
		head     string
		reply    string
		legacy   bool
		stored   State
		snapshot bool
	}
	var reports []originalReport
	seenHeads, seenTasks := map[string]bool{}, map[string]int{}
	prior := State{Blocking: []Finding{}}
	started, anchored := false, false
	lastHead := ""
	looked := 0
heads:
	for i := len(hist.Heads) - 1; i >= 0; i-- {
		h := hist.Heads[i]
		if h.SHA == run.HeadSHA {
			started = true
		}
		if !started || (!h.Checked && h.SHA != run.HeadSHA) {
			continue
		}
		if seenHeads[h.SHA] {
			if h.SHA != lastHead {
				return gap() // A return to an earlier head has ambiguous ancestry.
			}
			continue
		}
		lastHead = h.SHA
		seenHeads[h.SHA] = true
		looked++
		if looked > maxPreviousLookups {
			return gap()
		}
		runs, err := e.gh.ListCheckRuns(ctx, b.repo(), h.SHA, github.CheckRunFilter{Name: e.cfg.CheckName, AppID: e.cfg.AppID, All: true})
		if err != nil {
			return unread()
		}
		if len(runs) == 0 {
			return unread() // A checked timeline head cannot disappear: an inconsistent read.
		}
		sort.Slice(runs, func(i, j int) bool { return runs[i].ID > runs[j].ID })
		needsReport, foundReport := false, false
		var orphans []Finding
		firstReport := len(reports)
		for _, old := range runs {
			if old.Name != e.cfg.CheckName || old.AppID != e.cfg.AppID || old.HeadSHA != h.SHA || old.Status != "completed" {
				continue
			}
			if old.ExternalID != MessageID(b.repo(), pr.Number, h.SHA) {
				return gap()
			}
			if old.Title == "No review report" || old.Title == "Split this PR" {
				continue // These service outcomes contain no new model report.
			}
			if corruptState(old.Text) {
				return gap() // Its review state cannot be read.
			}
			st, ok := LoadState(old.Text)
			if !ok {
				return gap() // A completed review of ours that kept no state.
			}
			if !st.Incomplete && st.Blocking == nil {
				continue // No completed report, only attempt/gate bookkeeping.
			}
			if ok && !st.Incomplete && st.Blocking != nil {
				prior, anchored = st, true
				break heads
			}
			known = append(known, st.Previous()...)
			overflow = overflow || st.Overflow
			needsReport = needsReport || ok
			taskID := e.sourceTask(b, &old, st)
			if taskID == "" {
				if st.Overflow || !st.LegacyTask {
					return gap() // Its dropped findings have no report to replay.
				}
				// A legacy gate replacement can refer to an older report on
				// this head. That report must cover every finding it keeps.
				orphans = append(orphans, st.Previous()...)
				continue
			}
			foundReport = true
			if index, seen := seenTasks[taskID]; seen {
				// A gate replacement references its original report. Its later
				// check ID must not reorder that report after another head.
				if old.ID < reports[index].id {
					reports[index].id = old.ID
					reports[index].head = old.HeadSHA
					reports[index].stored = st
					_, reports[index].snapshot = legacySnapshot(old.Text)
				}
				reports[index].legacy = reports[index].legacy || st.LegacyTask
				continue
			}
			if len(taskID) > 200 || len(reports) >= maxPreviousLookups {
				return gap()
			}
			task, err := e.tasks.GetTask(ctx, b.Agent, taskID)
			if err != nil && !errors.Is(err, kagent.ErrTaskNotFound) {
				return unread() // Only a missing task is expired history.
			}
			reply := ""
			if err == nil && task != nil && task.ID == taskID && (task.Status.State == kagent.StateCompleted || task.Status.State == kagent.StateInputRequired) {
				reply = ReplyText(task)
			}
			_, snapshot := legacySnapshot(old.Text)
			seenTasks[taskID] = len(reports)
			reports = append(reports, originalReport{id: old.ID, head: old.HeadSHA, reply: reply, legacy: st.LegacyTask, stored: st, snapshot: snapshot})
		}
		if needsReport && !foundReport {
			return gap()
		}
		covered := map[string]bool{}
		for _, r := range reports[firstReport:] {
			for _, f := range r.stored.Previous() {
				covered[f.ID] = true
			}
		}
		for _, f := range orphans {
			if !covered[f.ID] {
				return gap() // No report on this head can account for it.
			}
		}
	}
	if !started || len(reports) == 0 || (!anchored && hist.Truncated) {
		return gap()
	}
	sort.Slice(reports, func(i, j int) bool { return reports[i].id < reports[j].id })
	var currentIssues *IssueContext
	readIssues := false
	var decisions Decisions
	readDecisions := false
	goalIDs := regexp.MustCompile(`^` + regexp.QuoteMeta(b.ItsaplanProject) + `-[1-9][0-9]*:goal(:|$)`)
	for _, r := range reports {
		var report *Report
		if r.reply == "" {
			if r.stored.ModelDigest != "" {
				return gap()
			}
			if !r.snapshot {
				// A task without a reply, or an expired task whose legacy
				// record is lossy, cannot be replayed.
				return gap()
			}
			// A snapshot can recover identities, but absence is not evidence
			// of a fix or acceptance. A later report must account for them.
			report = &Report{Findings: r.stored.Previous()}
		} else {
			var err error
			report, err = parseReport(r.reply, r.legacy)
			if err != nil {
				return gap()
			}
			if strings.HasPrefix(r.stored.ModelDigest, "v2:") {
				// The service derived and verified the runs; the reply's
				// receipts are not evidence. Restore the bound findings and
				// replace any agent finding with the same identity.
				if modelFindingsDigest(r.stored.ModelFindings) != r.stored.ModelDigest {
					return gap()
				}
				report.ModelRuns = nil
				report.Findings = slices.DeleteFunc(report.Findings, func(f Finding) bool {
					return slices.ContainsFunc(r.stored.ModelFindings, func(m Finding) bool { return m.ID == f.ID })
				})
				report.Findings = append(report.Findings, r.stored.ModelFindings...)
			} else if r.stored.ModelDigest != "" {
				// Earlier states bound the agent's own receipts.
				if modelDigest(report.ModelRuns) != r.stored.ModelDigest || report.applyModelRuns(r.head, nil) != nil {
					return gap()
				}
			} else if r.stored.Overflow && len(report.ModelRuns) > 0 {
				return gap()
			}
			// Task replies never contain the service's issue evidence. Keep
			// known service findings, including when the model claims a fix.
			issues := &IssueContext{}
			for _, f := range r.stored.Blocking {
				if strings.HasPrefix(f.ID, "itsaplan:unverified:") || strings.HasPrefix(f.ID, "projects/factory/connector/specs/work_item_writer.tla:") {
					issues.Findings = append(issues.Findings, f)
				}
			}
			applyIssueFindings(report, issues)
		}
		if b.ItsaplanProject != "" {
			key, goal := r.stored.GoalKey, r.stored.Goal
			if goal != nil && (goal.Head != r.head || goal.Digest != r.stored.IssueDigest) {
				return gap()
			}
			if key == "" && r.stored.IssueDigest != "" && !r.snapshot {
				// Legacy answers did not store their issue key. A lossless
				// snapshot can carry its known goals; a clipped one needs the
				// exact evidence digest to reconstruct any omitted identities.
				if !readIssues {
					files, err := e.gh.PullRequestFiles(ctx, b.repo(), pr.Number)
					if err != nil {
						return unread()
					}
					readIssues, currentIssues = true, e.issueContext(ctx, b, pr, files)
				}
				if currentIssues == nil || len(currentIssues.Pending) > 0 {
					return unread() // The issue evidence could not be read.
				}
				if issueDigest(currentIssues) != r.stored.IssueDigest {
					return gap()
				}
				key = goalKey(currentIssues)
			}
			if key != "" && issueNumber(key, b.ItsaplanProject) == 0 {
				return gap()
			}
			// The code review cannot clear goal findings, including during
			// replay. Only a bound goal answer can resolve them. Re-add known
			// service findings when an older snapshot has no bound answer.
			restoreExposures(report, prior)
			replayGoal(report, prior.Previous(), b.ItsaplanProject, key, goal)
			known := &IssueContext{}
			for _, f := range r.stored.Blocking {
				if goalIDs.MatchString(f.ID) {
					known.Findings = append(known.Findings, f)
				}
			}
			applyIssueFindings(report, known)
		}
		// Revalidate accepted highs during replay too. Expired-task snapshots
		// retain their decision stamps; original replies reconstruct them
		// under the full finding IDs, including formerly clipped v1 stamps.
		carried := slices.Clone(prior.Decisions)
		if r.reply == "" {
			for _, d := range r.stored.Decisions {
				if !slices.Contains(carried, d) {
					carried = append(carried, d)
				}
			}
		}
		needsDecisions := len(carried) > 0 || slices.ContainsFunc(report.Previous, func(p Previous) bool {
			return strings.HasPrefix(strings.ToLower(strings.TrimSpace(p.Note)), "decision:")
		})
		if needsDecisions && !readDecisions {
			comments, _, err := e.trustedComments(ctx, b, pr)
			if err != nil {
				return unread()
			}
			decisions, readDecisions = joeDecisions(b, pr, comments), true
		}
		decisions.Carried = carried
		// A historical account cannot accept the edited text of a comment.
		// Match the saved hash as well as the current author and link. v1
		// stamped a clipped ID; the original report supplies its full ID.
		for i, p := range report.Previous {
			if p.Status != StatusJustified || withdrawn(p.Note) {
				continue
			}
			stamp := decisions.decided(p.Note, p.ID, SeverityHigh)
			cited := decisions.citedIDs(p.Note)
			verified := false
			for _, old := range r.stored.Decisions {
				identity := old.Finding == p.ID || r.legacy && old.Finding == clip(p.ID, maxTitle)
				if !identity || !slices.Contains(cited, old.ID) {
					continue
				}
				if decisions.holds(old) {
					verified = verified || stamp != nil && stamp.ID == old.ID
				} else if r.reply != "" && old.UpdatedAt == "" {
					// Restore the cutoff even if the edited comment no longer
					// names this finding or has disappeared altogether.
					old.Finding = p.ID
					decisions.Carried = append(decisions.Carried, old)
				}
			}
			if stamp != nil && !verified {
				report.Previous[i].Status = StatusOpen
			}
		}
		a := AssessDecided(report, prior.Previous(), decisions)
		a.Earlier, a.EarlierPartial = decisions.Revalidate(prior.Cleared), true // Recovery cannot certify the complete cleared record.
		optionalIDs := optionalReviewIDs(prior.OptionalIDs, report, a)
		prior = stateOf(a, report, &Gate{Findings: a.Gated})
		prior.OptionalIDs = optionalIDs
	}
	// Keep the current gate's approval baseline and sticky service holds.
	// Its model findings come from the complete replay, never the lossy list.
	gate := &Gate{}
	if saved.Gate != nil {
		*gate = *saved.Gate
	}
	gate.Findings = nil
	if prior.Gate != nil {
		gate.Findings = prior.Gate.Findings
	}
	prior.Gate, prior.TaskID, prior.LegacyTask = gate, saved.TaskID, saved.LegacyTask
	prior.IssueDigest, prior.IssuesPending = saved.IssueDigest, saved.IssuesPending
	prior.PendingResolutions = saved.PendingResolutions
	prior.Round = saved.Round
	prior.Goal, prior.GoalKey = saved.Goal, saved.GoalKey
	prior.Semgrep = saved.Semgrep
	prior.ModelDigest, prior.ModelFindings = saved.ModelDigest, saved.ModelFindings
	if b.ItsaplanProject != "" && issueReader(b, pr) {
		// Replay cannot reconstruct service findings omitted by legacy caps
		// or overflow. Recheck current evidence in a fresh review before pass.
		prior.IssuesPending = true
	}
	return prior, replayDone
}

// carryKnown is the state of a head whose review history has a gap. It
// stays incomplete: no review can show that a blocker it never saw is
// resolved. It carries every readable earlier finding, from older legacy
// snapshots too, unless a later report on this head already had them as its
// prior (saved is no legacy report).
func carryKnown(saved State, known []Finding, overflow bool) State {
	st := saved
	st.Incomplete = true
	st.Overflow = st.Overflow || overflow
	if !saved.LegacyTask {
		return st
	}
	gate := &Gate{}
	if saved.Gate != nil {
		*gate = *saved.Gate
	}
	gate.Findings = slices.Clone(gate.Findings)
	st.Blocking = slices.Clone(st.Blocking)
	if st.Blocking == nil {
		st.Blocking = []Finding{}
	}
	for _, f := range known {
		list := &st.Blocking
		if isGate(f) {
			list = &gate.Findings
		}
		if i := slices.IndexFunc(*list, func(o Finding) bool { return o.ID == f.ID }); i < 0 {
			*list = append(*list, f)
		} else if rank(f.Severity) < rank((*list)[i].Severity) {
			(*list)[i] = f
		}
	}
	if gate.Needed() || saved.Gate != nil {
		st.Gate = gate
	}
	return st
}

func (e *Engine) sourceTask(b *Binding, run *github.CheckRun, st State) string {
	if st.TaskID != "" {
		return st.TaskID
	}
	if original, ok := LoadState(run.Text); ok && original.TaskID != "" {
		return original.TaskID
	}
	if st.Incomplete && !st.LegacyTask {
		return "" // A v2 overflow without its task reference cannot be replayed.
	}
	// Legacy checks have no structured reference. Only the service footer
	// at the end (optionally followed by enqueue history) supplies one.
	prefix := fmt.Sprintf("Reviewed %s by the kagent agent `%s/%s` as task `", short(run.HeadSHA), b.Agent.Namespace, b.Agent.Name)
	if at := strings.LastIndex(run.Summary, prefix); at >= 0 {
		id, _, _ := strings.Cut(run.Summary[at+len(prefix):], "`")
		footer := e.footer(b, github.PullRequest{HeadSHA: run.HeadSHA}, id)
		if tail, ok := strings.CutPrefix(run.Summary[at:], footer); ok {
			tail = strings.TrimSpace(tail)
			if tail == "" || strings.HasPrefix(tail, enqueuedMarker) {
				return id
			}
		}
	}
	return ""
}
