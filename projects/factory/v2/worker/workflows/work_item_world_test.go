package workflows_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

const (
	worldItemKey = "HOME-4000"
	worldBranch  = "factory/home-4000"

	// worldMaxRounds is the number of author rounds after the first publish.
	// The next request reaches the cap (defaultWorkItemMaxReviewRounds).
	worldMaxRounds = 2

	// worldMaxStarts is more activities than a run that ends can start.
	worldMaxStarts = 300
)

// worldPR is one pull request on the fake GitHub.
type worldPR struct {
	number   int
	open     bool
	merged   bool
	head     string
	checks   string // the required checks on the head: "pending", "green" or "red"
	hold     string // "asked": a writer asked for changes on the head; "person": only a person can move the PR
	queued   bool
	landing  bool // the queue merged the PR, and the merge does not show yet
	removals []worldRemoval
	comments []string
}

// worldRemoval is one removal from the merge queue.
type worldRemoval struct {
	reason   string
	ci       bool // a required check failed on the merge of the head and main
	head     string
	at       time.Time
	answered bool // the delivery poll sent an infrastructure removal to backoff
}

// worldCommit is one commit on the item's branch.
type worldCommit struct {
	parent string
	onto   int    // the number of commits on main that it has
	by     string // "factory", "formatter" or "person"
}

// itemWorld is what the work item specifications model outside a run: GitHub,
// the fence in factory-artifacts, the tracker and the operator. The real
// author-apply activities run against it, so a replay drives the real workflow
// and the real activities. The fence follows factory_v2.work_item_generation
// and external_write_intent (projects/factory/v2/artifacts/store/work_item.go).
type itemWorld struct {
	*world

	// GitHub.
	tip     string // the commit of the item's branch, or "" before the first push
	commits map[string]worldCommit
	prs     []*worldPR
	main    int             // the number of commits on main, which all conflict with the item
	unknown int             // the reads that come before GitHub computes the merge state of the PR
	refused map[string]bool // the commits that the push guard refuses
	faults  int             // the next pushes that GitHub fails, which the guard answers as a refusal

	// factory-artifacts.
	gen     int64
	intents []*author.WriteIntentRecord
	blobs   map[string][]byte

	// itsaplan.
	blocked bool
	gates   int
	keys    map[string]string // the text of each keyed write
	done    bool              // the item is Done

	// The operator.
	accepted    bool // a stop of the item was accepted, in any run
	runAccepted bool // the current run accepted it
	sinceStop   int  // the activities that this run scheduled after it

	// What the run has in its state, which an operator update must name:
	// WorkItemInput.CurrentHeadSHA and Revision. seen is a head that an
	// activity read, and the run takes it when the activity ends.
	known    string
	seen     string
	revision int

	author  func(turn int) string // "changes", "refused", "empty", "timeout" or "fails"
	turns   int
	bases   map[string]string  // the commit on main that each turn starts from
	review  func(n int) string // before the push: "clean", "defect", "no report", "exit 1" or "fails"
	reviews int

	// What the current run did. rounds has the author turns that it started,
	// without those that fix a finding of the review before the push, and found
	// is set when it read the item's PR.
	starts    int
	rounds    int
	flawed    bool // the last review before the push has a finding
	fixes     int  // the author turns for such findings since the last publish
	found     bool
	inspected bool
	unpushed  bool   // the run has a patch, and did not publish it yet
	needs     string // the fact that the last read showed for an author round
	needsMain int    // the commits on main at that read
	idle      bool   // the last read showed a PR that only the run can move

	// History for the delivery invariants. A fresh run resets the poll and
	// requeue count. The branch history survives across runs.
	readRemoval *worldRemoval // the removal at the last successful delivery poll
	requeues    int           // infrastructure removals answered for this head in this run
	personHead  string        // newest commit of a person observed on the branch
}

func newItemWorld(t testing.TB) *itemWorld {
	w := &itemWorld{
		world: newWorld(t), main: 1, commits: map[string]worldCommit{}, refused: map[string]bool{},
		blobs: map[string][]byte{}, bases: map[string]string{}, keys: map[string]string{},
	}
	w.begin, w.commit = w.beginTurn, w.endTurn
	w.afterStep = w.checkDelivery
	w.around = w.deliveryAttempt
	return w
}

// openPR is the item's open PR, or nil.
func (w *itemWorld) openPR() *worldPR {
	for _, pr := range w.prs {
		if pr.open {
			return pr
		}
	}
	return nil
}

func (w *itemWorld) mainSHA() string { return worldSHA("main", w.main) }

func (w *itemWorld) conflicts(pr *worldPR) bool { return w.commits[pr.head].onto < w.main }

// byPerson reports whether the history of a commit has one of a person.
func (w *itemWorld) byPerson(sha string) bool {
	for c, ok := w.commits[sha]; ok; c, ok = w.commits[c.parent] {
		if c.by == "person" {
			return true
		}
	}
	return false
}

// removal is an unanswered removal of the current head. GitHub still
// reports an older removal after a push or a requeue.
func (pr *worldPR) removal() *worldRemoval {
	if n := len(pr.removals); n > 0 && pr.removals[n-1].head == pr.head && !pr.removals[n-1].answered {
		return &pr.removals[n-1]
	}
	return nil
}

// cause is the fact about the PR's head that only a new commit can answer
// (Cause in work_item_delivery.tla), or "".
func (w *itemWorld) cause(pr *worldPR) string {
	removal := pr.removal()
	switch {
	case w.conflicts(pr):
		return "conflict"
	case pr.checks == "red":
		return "red checks"
	case pr.hold == "asked":
		return "request for changes"
	case removal != nil && removal.ci:
		return "CI on the merge"
	case removal != nil && slices.Contains([]string{"manual", "merge_conflict", "invalid_merge_commit"}, removal.reason):
		return "removal"
	}
	return ""
}

// owned reports whether CI, the queue, GitHub or a person has the PR.
func (pr *worldPR) owned() bool {
	return pr.queued || pr.landing || pr.checks == "pending" || pr.hold == "person"
}

// CheckDone can violate Record before an enqueue ever reaches GitHub. Compare
// the answer with the facts at the read, even if the branch has moved since.
func (w *itemWorld) deliveryAttempt(ctx context.Context, _ *activity.Info, body func(context.Context) (any, error)) (any, error) {
	out, err := body(ctx)
	poll, ok := out.(author.CheckDeliveryStatusResult)
	if !ok || err != nil {
		return out, err
	}
	if w.idle && (poll.State == "waiting" || poll.State == "merging") {
		w.broken("WaitHasOwner: the poll waits for a PR that only the run can move")
	}
	if r := w.readRemoval; r != nil {
		requeue := poll.QueueAction == author.QueueActionRequeue
		switch {
		case r.ci && (requeue || poll.ReadyToEnqueue):
			w.broken("NoFutileRequeue: the poll sent %.7s back to the queue after CI failed", r.head)
		case requeue && (r.reason == "failed_checks" || r.reason == "timed_out"):
			r.answered = true
			w.requeues++
		}
	}
	return out, nil
}

// checkDelivery checks state after each step. The transition checks in
// beginTurn, start and the GitHub writes use the facts before the step.
func (w *itemWorld) checkDelivery() {
	if w.main < 1 || w.rounds < 0 || w.fixes < 0 || w.requeues < 0 || w.requeues > author.MaxMergeQueueRequeues {
		w.broken("TypeOK: main %d, author turns %d, fixes %d, requeues %d", w.main, w.rounds, w.fixes, w.requeues)
	}
	if w.rounds-1 > worldMaxRounds || w.fixes >= author.MaxPrePushReviewRounds {
		w.broken("RoundsBounded: %d rounds after publish and %d fixes", w.rounds-1, w.fixes)
	}
	if w.personHead != "" {
		sha := w.tip
		for sha != "" && sha != w.personHead {
			sha = w.commits[sha].parent
		}
		if sha == "" {
			w.broken("NoLostCommit: the branch lost %.7s", w.personHead)
		}
	}
	if w.commits[w.tip].by == "person" {
		w.personHead = w.tip
	}
	for _, pr := range w.prs {
		head, ok := w.commits[pr.head]
		if !ok || head.onto < 0 || head.onto > w.main ||
			!slices.Contains([]string{"pending", "green", "red"}, pr.checks) ||
			!slices.Contains([]string{"", "asked", "person"}, pr.hold) ||
			pr.queued && pr.landing || !pr.open && (pr.queued || pr.landing) || pr.open && pr.merged {
			w.broken("TypeOK: invalid head or PR state for #%d", pr.number)
		}
		if !pr.queued {
			continue
		}
		// Main can move while the head is queued. That conflict is for
		// the queue to resolve, and does not change the head's checks.
		r := pr.removal()
		if r != nil && r.ci {
			w.broken("NoFutileRequeue: %.7s failed CI in the queue and is there again", pr.head)
		}
		if pr.checks != "green" || pr.hold != "" || r != nil {
			w.broken("QueuedIsReady: #%d is queued with checks %q, hold %q, open removal %t", pr.number, pr.checks, pr.hold, r != nil)
		}
	}
}

// --- What GitHub, people and the operator do. ------------------------------

func (w *itemWorld) finishChecks(result string) {
	if pr := w.openPR(); pr != nil && pr.checks == "pending" {
		pr.checks = result
		w.note("CI: %s", result)
	}
}

// queueLands merges the PR. Its entry goes at once, and the merge shows later.
func (w *itemWorld) queueLands() {
	if pr := w.openPR(); pr != nil && pr.queued && !w.conflicts(pr) {
		pr.queued, pr.landing = false, true
		pr.removals = append(pr.removals, worldRemoval{reason: "merged", head: pr.head, at: w.env.Now()})
		w.note("queue: lands #%d", pr.number)
	}
}

func (w *itemWorld) mergeShows() {
	if pr := w.openPR(); pr != nil && pr.landing {
		pr.landing, pr.open, pr.merged = false, false, true
		w.note("queue: merged #%d", pr.number)
	}
}

func (w *itemWorld) queueMerges() {
	w.queueLands()
	w.mergeShows()
}

// queueRemoves takes the PR out of the queue. ci: a required check failed on
// the merge of the head and main.
func (w *itemWorld) queueRemoves(reason string, ci bool) {
	if pr := w.openPR(); pr != nil && pr.queued {
		pr.queued = false
		pr.removals = append(pr.removals, worldRemoval{reason: reason, ci: ci, head: pr.head, at: w.env.Now()})
		w.note("queue: removed #%d (%s, CI failed: %t) at %s", pr.number, reason, ci, w.env.Now().Format(time.TimeOnly))
	}
}

func (w *itemWorld) mainMoves() {
	w.main++
	w.note("main: a commit that conflicts")
}

// computes hides the merge state of the PR for the next reads, as GitHub does
// after a commit on main.
func (w *itemWorld) computes(reads int) {
	w.unknown = reads
	w.note("github: computes the merge state for %d reads", reads)
}

// pushes puts a commit of the formatter or a person on the PR's branch. A
// person can also bring the branch up to date with main.
func (w *itemWorld) pushes(by string, update bool) {
	pr := w.openPR()
	if pr == nil || pr.landing {
		return
	}
	c := worldCommit{parent: w.tip, onto: w.commits[w.tip].onto, by: by}
	if update {
		c.onto = w.main
	}
	sha := worldSHA("push", len(w.commits))
	w.commits[sha] = c
	w.note("%s: pushed %.7s (up to date: %t)", by, sha, c.onto == w.main)
	w.setTip(sha)
}

func (w *itemWorld) holds(kind string) {
	if pr := w.openPR(); pr != nil && !pr.queued && !pr.landing && pr.hold == "" {
		pr.hold = kind
		w.note("person: holds #%d (%s)", pr.number, kind)
	}
}

func (w *itemWorld) releases() {
	if pr := w.openPR(); pr != nil && pr.hold != "" {
		pr.hold = ""
		w.note("person: releases #%d", pr.number)
	}
}

// goesOn is one step of an environment that brings the PR to its merge.
func (w *itemWorld) goesOn() {
	pr := w.openPR()
	switch {
	case pr == nil:
	case pr.landing:
		w.mergeShows()
	case pr.queued && w.conflicts(pr):
		w.queueRemoves("merge_conflict", false)
	case pr.queued:
		w.queueLands()
	case pr.hold == "person":
		w.releases()
	default:
		w.finishChecks("green")
	}
}

func (w *itemWorld) personCloses() {
	if pr := w.openPR(); pr != nil {
		pr.open, pr.queued = false, false
		w.note("person: closed #%d", pr.number)
	}
}

// setTip moves the branch. An open PR gets the new head, its checks start
// again and the merge queue drops its entry. A writer who asked for changes on
// the older head must look again.
func (w *itemWorld) setTip(sha string) {
	w.tip = sha
	pr := w.openPR()
	if pr == nil || pr.head == sha {
		return
	}
	w.queueRemoves("manual", false)
	pr.head, pr.checks = sha, "pending"
	w.requeues = 0
	if pr.hold == "asked" {
		pr.hold = "person"
	}
}

// stopBySignal and stopByUpdate are the two ways to stop an item. The server
// accepts a signal when it records it, and an update when its handler ends.
// It accepts neither on a closed run, and it does not close a run that has an
// unread signal. The test environment does close it, so the first callback
// asks whether the run is still open when the signal arrives.
func (w *itemWorld) stopBySignal() {
	w.step(0, func() {
		w.note("operator: stop by signal")
		w.accepted, w.runAccepted = true, true
	})
	w.env.SignalWorkflow(workflows.SignalWorkItemStop, workflows.WorkItemStopSignal{RequestedBy: "joe", Reason: "replay"})
}

func (w *itemWorld) stopByUpdate() {
	w.settle()
	key := fmt.Sprintf("stop-%d", len(w.trace))
	w.env.UpdateWorkflow(workflows.UpdateWorkItemSteer, key, &testsuite.TestUpdateCallback{
		OnReject: func(err error) { w.t.Errorf("stop update rejected: %v", err) },
		OnAccept: func() {},
		OnComplete: func(_ any, err error) {
			if err != nil {
				w.t.Errorf("stop update failed: %v", err)
				return
			}
			w.locked(func() {
				w.note("operator: stop by update")
				w.revision++
				w.accepted, w.runAccepted = true, true
			})
		},
	}, workflows.WorkItemSteerUpdate{
		Operator: "joe", ExpectedHeadSHA: w.known, ExpectedRevision: w.revision,
		IdempotencyKey: key, Action: "stop", Instructions: "replay",
	})
}

// decides sends a /decide on a proposal. Its handler waits for the tracker, so
// the run can want to continue as new while the handler still runs.
func (w *itemWorld) decides() {
	w.settle()
	key := fmt.Sprintf("decide-%d", len(w.trace))
	w.env.UpdateWorkflow(workflows.UpdateWorkItemDecide, key, &testsuite.TestUpdateCallback{
		OnReject: func(err error) { w.t.Errorf("decide update rejected: %v", err) },
		OnAccept: func() {
			w.locked(func() {
				w.note("operator: decides")
				w.revision++
			})
		},
		OnComplete: func(_ any, err error) {
			if err != nil {
				w.locked(func() { w.revision-- })
			}
		},
	}, workflows.WorkItemDecideUpdate{
		Operator: "joe", ExpectedHeadSHA: w.known, ExpectedRevision: w.revision,
		IdempotencyKey: key, ProposalKey: "proposal-1", Decision: "approve",
	})
}

// settle gives the run the head that its last activity read.
func (w *itemWorld) settle() {
	if w.seen != "" {
		w.known, w.seen = w.seen, ""
	}
}

// --- author.WorkItemFencingClient. ------------------------------------------

type worldFence struct{ *itemWorld }

func (w worldFence) StopWorkItem(_ context.Context, key string) (out author.WorkItemGenerationRecord, err error) {
	err = w.call("fence.stop", func() error {
		w.gen++
		w.note("fence: generation %d", w.gen)
		out = author.WorkItemGenerationRecord{WorkItemKey: key, StopGeneration: w.gen, State: "stopped"}
		return nil
	})
	return out, err
}

func (w worldFence) find(id string) *author.WriteIntentRecord {
	for _, it := range w.intents {
		if it.IntentID == id {
			return it
		}
	}
	return nil
}

func (w worldFence) ReserveWriteIntent(_ context.Context, key string, req author.ReserveIntentRequest) (out author.WriteIntentRecord, created bool, err error) {
	err = w.call("fence.reserve", func() error {
		stale := temporal.NewNonRetryableApplicationError("stale_generation", "StaleGeneration", author.ErrStaleGeneration)
		it := w.find(req.IntentID)
		if it != nil && (it.StopGeneration != req.ExpectedStopGeneration || it.ActionKind != req.ActionKind || it.PayloadDigest != req.PayloadDigest) {
			return conflict.NewConflictError(fmt.Errorf("intent %s has another payload", req.IntentID))
		}
		if w.gen != req.ExpectedStopGeneration {
			return stale
		}
		if it == nil {
			it = &author.WriteIntentRecord{
				IntentID: req.IntentID, WorkItemKey: key, StopGeneration: req.ExpectedStopGeneration,
				ActionKind: req.ActionKind, PayloadDigest: req.PayloadDigest, Status: author.IntentStatusReserved,
			}
			w.intents = append(w.intents, it)
			created = true
		}
		out = *it
		return nil
	})
	return out, created, err
}

func (w worldFence) SettleWriteIntent(_ context.Context, _, id string, req author.SettleIntentRequest) (out author.WriteIntentRecord, err error) {
	err = w.call("fence.settle", func() error {
		it := w.find(id)
		switch {
		case it == nil:
			return conflict.WrapHTTPStatus(404, "factory-artifacts", "no intent "+id)
		case it.Status == req.Status:
		case it.Status == author.IntentStatusReserved,
			it.Status == author.IntentStatusSettled && req.Status == author.IntentStatusCompensated:
			it.Status = req.Status
		default:
			return conflict.WrapHTTPStatus(409, "factory-artifacts", fmt.Sprintf("intent is %s, not %s", it.Status, req.Status))
		}
		if req.ExternalID != "" {
			it.ExternalID = req.ExternalID
		}
		out = *it
		return nil
	})
	return out, err
}

func (w worldFence) GetWorkItemState(_ context.Context, key string) (out author.WorkItemStateRecord, err error) {
	err = w.call("fence.get", func() error {
		if w.gen == 0 && len(w.intents) == 0 {
			return conflict.WrapHTTPStatus(404, "factory-artifacts", "no work item "+key)
		}
		out.Generation = author.WorkItemGenerationRecord{WorkItemKey: key, StopGeneration: w.gen}
		for _, it := range w.intents {
			out.Intents = append(out.Intents, *it)
		}
		return nil
	})
	return out, err
}

// --- author.AuthorGitHubClient and author.GuardedPusher. --------------------

type worldGitHub struct{ *itemWorld }

func (w worldGitHub) record(pr *worldPR) *author.PullRequestRecord {
	w.found = true
	rec := &author.PullRequestRecord{
		Number: pr.number, NodeID: fmt.Sprintf("PR_%d", pr.number), State: "closed", Merged: pr.merged,
		HeadRef: worldBranch, HeadSHA: pr.head, BaseRef: "main",
	}
	if !pr.open {
		return rec
	}
	rec.State = "open"
	rec.InMergeQueue = pr.queued
	rec.MergeUnknown = w.unknown > 0
	rec.Conflict = w.conflicts(pr) && !rec.MergeUnknown
	rec.RequiredChecksGreen = pr.checks == "green" && !rec.Conflict && !rec.MergeUnknown
	rec.Held = pr.hold == "person"
	rec.OtherCommits = w.byPerson(pr.head)
	if pr.checks == "red" {
		rec.FailedChecks = "pr-checks failed on " + pr.head
	}
	if pr.hold == "asked" {
		rec.FeedbackSummary = "joe asked for changes on " + pr.head
	}
	// GitHub shows the last removal for ever, also after a push.
	if n := len(pr.removals); n > 0 && !pr.queued {
		last := pr.removals[n-1]
		rec.RemovalReason, rec.RemovalCIFailure, rec.RemovalAt = last.reason, last.ci, last.at
	}
	return rec
}

func (w worldGitHub) GetPullRequest(ctx context.Context, _, _ string, number int) (out *author.PullRequestRecord, err error) {
	var read *worldPR
	err = w.call("github.get", func() error {
		for _, pr := range w.prs {
			if pr.number == number {
				read, out = pr, w.record(pr)
				w.unknown = max(0, w.unknown-1)
				return nil
			}
		}
		return fmt.Errorf("HTTP 404: no PR #%d", number)
	})
	if err == nil && activity.GetInfo(ctx).ActivityType.Name == "CheckDeliveryStatus" {
		w.seen, w.idle = read.head, read.open && !read.owned() && !out.MergeUnknown
		w.needs, w.needsMain = w.cause(read), w.main
		w.readRemoval = read.removal()
	}
	return out, err
}

// FindOpenPullRequestByBranch lists PRs, and a list has no delivery facts.
func (w worldGitHub) FindOpenPullRequestByBranch(context.Context, string, string, string) (out *author.PullRequestRecord, err error) {
	err = w.call("github.find", func() error {
		if pr := w.openPR(); pr != nil {
			full := w.record(pr)
			out = &author.PullRequestRecord{
				Number: full.Number, NodeID: full.NodeID, State: full.State,
				HeadRef: full.HeadRef, HeadSHA: full.HeadSHA, BaseRef: full.BaseRef,
			}
		}
		return nil
	})
	return out, err
}

// write is a GitHub write of the item. The fence must refuse it after a stop.
func (w worldGitHub) write(name string) {
	if w.gen > 0 {
		w.broken("NoWriteAfterStop: %s reached GitHub at generation %d", name, w.gen)
	}
}

func (w worldGitHub) CreatePullRequest(_ context.Context, _, _, _, _, _, _ string) (out *author.PullRequestRecord, err error) {
	err = w.call("github.create", func() error {
		w.write("create")
		if pr := w.openPR(); pr != nil {
			return fmt.Errorf("HTTP 422: a pull request already exists for %s", worldBranch)
		}
		pr := &worldPR{number: 9000 + len(w.prs), open: true, head: w.tip, checks: "pending"}
		w.prs = append(w.prs, pr)
		w.note("github: opened #%d at %.7s", pr.number, pr.head)
		out = w.record(pr)
		return nil
	})
	return out, err
}

func (w worldGitHub) UpdatePullRequest(_ context.Context, _, _ string, number int, _, _ string) (out *author.PullRequestRecord, err error) {
	err = w.call("github.update", func() error {
		w.write("update")
		for _, pr := range w.prs {
			if pr.number == number {
				out = w.record(pr)
				return nil
			}
		}
		return fmt.Errorf("HTTP 404: no PR #%d", number)
	})
	return out, err
}

func (w worldGitHub) CommentPullRequest(_ context.Context, _, _ string, number int, body string) (int64, error) {
	return 1, w.call("github.comment", func() error {
		for _, pr := range w.prs {
			if pr.number == number {
				pr.comments = append(pr.comments, body)
			}
		}
		return nil
	})
}

func (w worldGitHub) ClosePullRequest(_ context.Context, _, _ string, number int) error {
	return w.call("github.close", func() error {
		for _, pr := range w.prs {
			if pr.number == number && pr.open {
				pr.open, pr.queued = false, false
				w.note("github: closed #%d", number)
			}
		}
		return nil
	})
}

func (w worldGitHub) EnqueuePullRequest(_ context.Context, _, _, _, expectedHead, _ string) (string, error) {
	return "QUEUED", w.call("github.enqueue", func() error {
		w.write("enqueue")
		pr := w.openPR()
		switch {
		case pr == nil:
			return errors.New("the pull request is closed")
		case pr.queued || pr.landing:
			return errors.New("the pull request is already in the merge queue")
		case pr.head != expectedHead:
			return errors.New("expectedHeadOid does not match the head")
		case pr.checks != "green" || w.conflicts(pr):
			return errors.New("the pull request is not mergeable")
		case pr.hold != "":
			w.broken("QueuedIsReady: a person holds #%d (%s), and it is in the queue", pr.number, pr.hold)
		case pr.removal() != nil && pr.removal().ci:
			w.broken("NoFutileRequeue: %.7s failed CI in the queue and is there again", pr.head)
		}
		pr.queued = true
		w.note("github: queued #%d (%.7s) at %s", pr.number, pr.head, w.env.Now().Format(time.TimeOnly))
		return nil
	})
}

func (w worldGitHub) DequeuePullRequest(context.Context, string, string, string) error {
	return w.call("github.dequeue", func() error {
		pr := w.openPR()
		if pr == nil || !pr.queued {
			return errors.New("the pull request is not in the merge queue")
		}
		pr.queued = false
		w.note("github: dequeued #%d", pr.number)
		return nil
	})
}

func (w worldGitHub) GetRefSHA(_ context.Context, _, _, ref string) (sha string, err error) {
	err = w.call("github.ref", func() error {
		if ref != "refs/heads/main" {
			return fmt.Errorf("HTTP 404: no ref %s", ref)
		}
		sha = w.mainSHA()
		return nil
	})
	if err != nil {
		w.seen, w.idle = "", false // the read of the PR fails with this call
	}
	return sha, err
}

func (w worldGitHub) PushBareRepo(_ context.Context, req author.GuardedPushRequest) error {
	return w.call("guard.push", func() error {
		w.write("push")
		if req.HeadSHA == w.tip {
			return nil
		}
		if w.refused[req.HeadSHA] || w.faults > 0 {
			w.faults = max(0, w.faults-1)
			w.note("guard: refuses %.7s", req.HeadSHA)
			return author.ErrPushRefused
		}
		if req.ExpectedOldSHA != "" && req.ExpectedOldSHA != w.tip {
			return fmt.Errorf("%w: %.7s, not %.7s", author.ErrBranchMoved, w.tip, req.ExpectedOldSHA)
		}
		if w.openPR() != nil && w.byPerson(w.tip) && !w.byPerson(req.HeadSHA) {
			w.broken("NoLostCommit: a push of %.7s removed the commit of a person", req.HeadSHA)
		}
		w.note("github: pushed %.7s at %s", req.HeadSHA, w.env.Now().Format(time.TimeOnly))
		w.setTip(req.HeadSHA)
		return nil
	})
}

func (w worldGitHub) DeleteRef(context.Context, author.GuardedDeleteRefRequest) error { return nil }

// --- author.KeyedTrackerClient, author.IssueReader and author.IssueCompleter.

type worldTracker struct{ *itemWorld }

func (w worldTracker) GetIssue(ctx context.Context, id int64) (*author.IssueDetail, error) {
	return w.GetIssueDetail(ctx, id)
}

func (w worldTracker) GetIssueDetail(_ context.Context, id int64) (*author.IssueDetail, error) {
	detail := &author.IssueDetail{ID: id, Identifier: worldItemKey, Title: "replay"}
	if w.blocked {
		detail.Blockers = []author.BlockerInfo{{ID: 1, Identifier: "HOME-1", StateType: "unstarted"}}
	}
	return detail, nil
}

// put is a write under a key. The tracker refuses another text for a key that
// it has, in each run of the item (projects/factory/chart/files/itsaplan/factory.ts).
func (w worldTracker) put(kind, key string, req any) error {
	return w.call("tracker."+kind, func() error {
		text := fmt.Sprintf("%+v", req)
		old, known := w.keys[key]
		switch {
		case known && old != text:
			w.broken("EndIsKnown: the tracker has another text for %s, so nobody reads this one", key)
			return conflict.WrapHTTPStatus(409, "itsaplan", key+" has another payload")
		case !known:
			w.keys[key] = text
			w.note("tracker: %s %s", kind, key)
			if kind == "gate" {
				w.gates++
			}
		}
		return nil
	})
}

func (w worldTracker) PutHumanGate(_ context.Context, _, key string, req author.HumanGateRequest) (author.HumanGateResponse, error) {
	return author.HumanGateResponse{ID: 1}, w.put("gate", key, req)
}

func (w worldTracker) PutRunReceipt(_ context.Context, _ int64, key string, req author.RunReceiptRequest) (author.RunReceiptResponse, error) {
	return author.RunReceiptResponse{ID: 1}, w.put("receipt", key, req)
}

func (w worldTracker) CompleteIssue(context.Context, string, int64) error {
	return w.call("tracker.complete", func() error {
		w.done = true
		w.note("tracker: the item is Done")
		return nil
	})
}

func (w worldTracker) PutProposal(context.Context, string, string, author.ProposalRequest) (author.ProposalResponse, error) {
	return author.ProposalResponse{}, nil
}

func (w worldTracker) DecideProposal(context.Context, string, string, author.DecideProposalRequest) (author.DecideProposalResponse, error) {
	return author.DecideProposalResponse{}, w.call("tracker.decide", func() error { return nil })
}

func (w worldTracker) PutComment(_ context.Context, _ int64, key string, _ author.CommentRequest) (author.CommentResponse, error) {
	return author.CommentResponse{ID: 1}, w.call("tracker.comment", func() error {
		w.note("tracker: comment %s", key)
		return nil
	})
}

// --- author.AuthorArtifactsStore. --------------------------------------------

type worldArtifacts struct{ *itemWorld }

func (w worldArtifacts) PutInput(_ context.Context, turnID, name string, data []byte, _ string) (activities.InputRef, error) {
	return activities.InputRef{Name: name}, w.call("artifacts.put", func() error {
		w.blobs["inputs/"+turnID+"/"+name] = data
		return nil
	})
}

func (w worldArtifacts) PutBlob(_ context.Context, turnID, name string, data []byte, _ string) (string, error) {
	return worldSHA(data), w.call("artifacts.put", func() error {
		w.blobs[turnID+"/"+name] = data
		return nil
	})
}

func (w worldArtifacts) GetBlob(_ context.Context, turnID, name string) (data []byte, sum string, err error) {
	err = w.call("artifacts.get", func() error {
		b, ok := w.blobs[turnID+"/"+name]
		if !ok {
			return conflict.WrapHTTPStatus(404, "factory-artifacts", "no blob "+turnID+"/"+name)
		}
		data, sum = b, worldSHA(b)
		return nil
	})
	return data, sum, err
}

func (w worldArtifacts) SaveReviewCandidate(context.Context, review.CandidateReview) error {
	return nil
}

// beginTurn checks why an author turn starts. The first turn of a run needs no
// reason.
func (w *itemWorld) beginTurn(in activities.ReserveGrantInput) {
	if in.Role != "coder" {
		return
	}
	w.bases[in.TurnID] = in.Assignment.BaseSHA
	if w.flawed {
		w.flawed = false
		w.note("run: the author fixes a finding")
		if w.fixes++; w.fixes >= author.MaxPrePushReviewRounds {
			w.broken("RoundsBounded: %d author turns fix findings before one push", w.fixes)
		}
		return
	}
	if w.rounds++; w.rounds == 1 {
		return
	}
	w.note("run: author round %d for %q", w.rounds-1, w.needs)
	needs := w.needs
	w.needs = ""
	switch {
	case w.rounds-1 > worldMaxRounds:
		w.broken("RoundsBounded: author round %d starts", w.rounds-1)
	case needs == "":
		w.broken("RoundHasCause: an author round starts, and the head has nothing for it to answer")
	case (needs == "conflict" || needs == "CI on the merge") && w.mainAt(in.Assignment.BaseSHA) < w.needsMain:
		w.broken("RoundHasCause: an author round answers %q from an older main", needs)
	}
}

// mainAt is the number of commits on main at sha.
func (w *itemWorld) mainAt(sha string) int {
	for n := w.main; n > 0; n-- {
		if worldSHA("main", n) == sha {
			return n
		}
	}
	return 0
}

// endTurn is the result of an actor's turn: a patch from an author, or a
// review with full coverage and no finding.
func (w *itemWorld) endTurn(turnID string) error {
	put := func(name string, v any) {
		data, err := json.Marshal(v)
		if err != nil {
			w.t.Fatal(err)
		}
		w.blobs[turnID+"/"+name] = data
	}
	if strings.HasPrefix(turnID, "prepush-") {
		kind := "clean"
		if w.reviews++; w.review != nil {
			kind = w.review(w.reviews)
		}
		w.note("reviewer: review %d before the push ends with %s", w.reviews, kind)
		coverage := review.CoverageReport{Status: "complete", InspectedFiles: []string{"a.go"}}
		text := `{"summary":"ok","findings":[]}`
		switch kind {
		case "defect":
			w.flawed = true
			text = `{"summary":"a bug","findings":[{"id":"a.go:bug","kind":"defect","severity":"high","path":"a.go","line":1,"title":"a bug"}]}`
		case "no report":
			text = "No findings."
		case "exit 1": // the provider refuses the calls of the CLI
			coverage = review.CoverageReport{Status: "partial", SkippedFiles: []string{"a.go"}, DegradedReasons: []string{"exit_code_1"}}
			text = ""
		case "fails":
			return temporal.NewNonRetryableApplicationError("the actor is gone", "ActorGone", nil)
		}
		put("coverage.json", coverage)
		put("result.json", review.TurnResult{TurnID: turnID, FinalText: text})
		return nil
	}
	w.turns++
	kind := "changes"
	if w.author != nil {
		kind = w.author(w.turns)
	}
	w.note("author: turn %d ends with %s", w.turns, kind)
	base := w.bases[turnID]
	manifest := review.TurnManifest{TurnID: turnID, BaseSHA: base, HeadSHA: worldSHA("commit", w.turns), TreeSHA: worldSHA("tree", w.turns)}
	switch kind {
	case "fails":
		return temporal.NewNonRetryableApplicationError("the actor is gone", "ActorGone", nil)
	case "empty":
		manifest.HeadSHA = base
	case "timeout":
		manifest.TimedOut = true
	default:
		w.blobs[turnID+"/patch.bundle"] = []byte("patch")
		w.commits[manifest.HeadSHA] = worldCommit{parent: base, onto: w.mainAt(base), by: "factory"}
		w.refused[manifest.HeadSHA] = kind == "refused"
	}
	put("manifest.json", manifest)
	return nil
}

func (w *itemWorld) verifyPatch(ctx context.Context, req author.BundleVerifyRequest) (*author.VerifiedBundle, error) {
	if req.ExpectedParentSHA != "" && !req.AllowForce {
		return nil, fmt.Errorf("%.7s does not descend from %.7s", req.Manifest.HeadSHA, req.ExpectedParentSHA)
	}
	w.seen, w.inspected = req.Manifest.HeadSHA, true
	if activity.GetInfo(ctx).ActivityType.Name == "InspectAuthorTurn" {
		w.unpushed = true
	}
	return &author.VerifiedBundle{
		BaseSHA: req.ExpectedBaseSHA, HeadSHA: req.Manifest.HeadSHA, TreeSHA: req.Manifest.TreeSHA,
		ChangedFiles: []review.PullRequestFile{{Path: "a.go", Status: "modified"}}, ChangedFilePaths: []string{"a.go"},
	}, nil
}

// --- Runs. --------------------------------------------------------------------

// itemRun is the end of one run.
type itemRun struct {
	result workflows.WorkItemResult
	err    error
}

// input is what the dispatcher starts a run with (ReconcileItsaplan).
func (w *itemWorld) input() workflows.WorkItemInput {
	return workflows.WorkItemInput{
		Binding: "homelab", Project: "HOME", IssueKey: worldItemKey, IssueID: 4000,
		BaseSHA: w.mainSHA(), AllowedOperators: []string{"joe"}, SkipPrePushReview: true,
	}
}

// run executes the workflow until it closes, also across ContinueAsNew.
func (w *itemWorld) run(in workflows.WorkItemInput) itemRun {
	w.runAccepted, w.sinceStop = false, 0
	w.known, w.seen, w.revision = "", "", 0
	w.starts, w.rounds, w.found, w.inspected, w.idle = 0, 0, false, false, false
	w.flawed, w.fixes, w.unpushed = false, 0, false
	w.needs, w.readRemoval, w.requeues = "", nil, 0
	for {
		env := w.newEnv(w.start)
		env.SetOnTimerFiredListener(func(string) { w.locked(w.afterStep) })
		env.RegisterWorkflow(workflows.WorkItemWorkflow)
		env.RegisterActivity(&author.AuthorApplyActivities{
			Artifacts: worldArtifacts{w}, Fencing: worldFence{w}, GitHub: worldGitHub{w}, PushGuard: worldGitHub{w},
			Tracker: worldTracker{w}, VerifyPatch: w.verifyPatch, Now: env.Now,
		})
		err := w.runs(workflows.WorkItemWorkflow, in)
		w.afterStep()
		var next *workflow.ContinueAsNewError
		if !errors.As(err, &next) {
			out := itemRun{err: err}
			if err == nil {
				if err := env.GetWorkflowResult(&out.result); err != nil {
					w.t.Fatalf("workflow result: %v", err)
				}
			}
			w.ended(out)
			return out
		}
		w.note("run: continues as new")
		in = workflows.WorkItemInput{}
		if err := converter.GetDefaultDataConverter().FromPayloads(next.Input, &in); err != nil {
			w.t.Fatalf("continue-as-new input: %v", err)
		}
	}
}

// start runs before each attempt of an activity. A first attempt is an
// activity that the run scheduled in its last workflow task.
func (w *itemWorld) start(name string, attempt int) {
	if attempt > 1 {
		return
	}
	w.settle()
	if w.starts++; w.starts == worldMaxStarts {
		w.broken("RunEnds: the run started %d activities and goes on", w.starts)
		w.env.CancelWorkflow()
	}
	if name == "PublishVerifiedBundle" {
		w.flawed, w.fixes, w.unpushed = false, 0, false
	}
	if name == "CheckDeliveryStatus" && w.idle {
		w.broken("WaitHasOwner: the run waited for a PR that only the run could move")
	}
	if r := w.readRemoval; name == "EnqueuePullRequest" && r != nil && r.ci {
		w.broken("NoFutileRequeue: the run scheduled an enqueue after CI failed on %.7s", r.head)
	}
	w.idle = false
	if !w.runAccepted {
		return
	}
	if name == "PublishVerifiedBundle" || name == "EnqueuePullRequest" {
		w.broken("NoWriteAfterStop: the run started %s after it accepted a stop", name)
	}
	// The cleanup of a turn, the fence, the compensation and one receipt.
	if w.sinceStop++; w.sinceStop == 20 {
		w.broken("StopEnds: the run accepted a stop and goes on")
		w.env.CancelWorkflow()
	}
}

// ended checks the invariants of a closed run.
func (w *itemWorld) ended(run itemRun) {
	if run.err != nil {
		w.note("run: failed: %v", run.err)
	} else {
		w.note("run: ended as %s", run.result.Status)
	}
	for _, id := range slices.Sorted(maps.Keys(w.slots)) {
		state := w.slots[id]
		if state != "ended" {
			w.broken("SlotFreed: the run ended, and the slot %s is %s", id, state)
		}
	}
	if w.accepted {
		if w.gen == 0 {
			w.broken("StopSettled: the run ended and no stop raised the fence")
		}
		if pr := w.openPR(); pr != nil {
			w.broken("StopSettled: the run ended and PR #%d is open (queued: %t)", pr.number, pr.queued)
		}
		for _, it := range w.intents {
			if it.ActionKind != author.IntentActionStopComment && it.Status != author.IntentStatusCompensated && it.Status != author.IntentStatusAborted {
				w.broken("StopSettled: the run ended and intent %s is %s", it.IntentID, it.Status)
			}
		}
	}
	if w.runAccepted {
		if run.err != nil || run.result.Status != "stopped" {
			w.broken("StopReported: the run accepted a stop and ended as %q (error: %v)", run.result.Status, run.err)
		}
		return
	}
	if run.err != nil && w.inspected {
		w.broken("RunSurvives: the run had a patch and failed: %v", run.err)
	}
	if w.unpushed {
		w.broken("RunSurvives: the run ended as %q and did not publish its patch", run.result.Status)
	}
	// A person has the open PR of an earlier run. This run can end before it
	// finds that PR.
	if pr := w.openPR(); pr != nil && run.err == nil && (w.gates == 0 || w.found && run.result.Status != "needs_human") {
		w.broken("EndIsKnown: the run ended as %q with %d human gates, and #%d is open", run.result.Status, w.gates, pr.number)
	}
	// A stopped item stays open, also when its PR merged (HOME-138-1).
	if merged := slices.ContainsFunc(w.prs, func(pr *worldPR) bool { return pr.merged }); merged != w.done && !w.accepted {
		w.broken("EndIsKnown: the run ended, and the item is Done: %t. Its PR merged: %t", w.done, merged)
	}
}
