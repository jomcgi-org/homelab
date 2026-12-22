package workflows_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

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
)

// worldPR is one pull request on the fake GitHub.
type worldPR struct {
	number   int
	open     bool
	merged   bool
	head     string
	checks   string // the required checks on the head: "pending", "green" or "red"
	queued   bool
	removals []worldRemoval
	comments []string
}

type worldRemoval struct {
	reason string
	at     time.Time
}

// itemWorld is what the work item specifications model outside a run: GitHub,
// the fence in factory-artifacts, the tracker and the operator. The real
// author-apply activities run against it, so a replay drives the real workflow
// and the real activities. The fence follows factory_v2.work_item_generation
// and external_write_intent (projects/factory/v2/artifacts/store/work_item.go).
type itemWorld struct {
	*world

	// GitHub.
	tip  string // the commit of the item's branch, or "" before the first push
	prs  []*worldPR
	main int // the number of commits on main

	// factory-artifacts.
	gen     int64
	intents []*author.WriteIntentRecord
	blobs   map[string][]byte

	// itsaplan.
	blocked  bool
	gates    []string
	receipts []string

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

	author func(turn int) string // "changes", "empty" or "timeout"
	turns  int
}

func newItemWorld(t testing.TB) *itemWorld {
	w := &itemWorld{world: newWorld(t), main: 1, blobs: map[string][]byte{}}
	w.commit = w.endTurn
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

// --- What GitHub, people and the operator do. ------------------------------

func (w *itemWorld) finishChecks(result string) {
	if pr := w.openPR(); pr != nil && pr.checks == "pending" {
		pr.checks = result
		w.note("CI: %s", result)
	}
}

func (w *itemWorld) queueMerges() {
	if pr := w.openPR(); pr != nil && pr.queued {
		pr.queued, pr.open, pr.merged = false, false, true
		w.note("queue: merged #%d", pr.number)
	}
}

func (w *itemWorld) queueRemoves(reason string) {
	if pr := w.openPR(); pr != nil && pr.queued {
		pr.queued = false
		pr.removals = append(pr.removals, worldRemoval{reason: reason, at: w.env.Now()})
		w.note("queue: removed #%d (%s)", pr.number, reason)
	}
}

func (w *itemWorld) personCloses() {
	if pr := w.openPR(); pr != nil {
		pr.open, pr.queued = false, false
		w.note("person: closed #%d", pr.number)
	}
}

// setTip moves the branch. An open PR gets the new head, its checks start
// again and the merge queue drops its entry.
func (w *itemWorld) setTip(sha string) {
	w.tip = sha
	if pr := w.openPR(); pr != nil && pr.head != sha {
		pr.head, pr.checks, pr.queued = sha, "pending", false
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
	rec := &author.PullRequestRecord{
		Number: pr.number, NodeID: fmt.Sprintf("PR_%d", pr.number), State: "closed", Merged: pr.merged,
		HeadRef: worldBranch, HeadSHA: pr.head, BaseRef: "main",
	}
	if pr.open {
		rec.State = "open"
		rec.InMergeQueue = pr.queued
		rec.RequiredChecksGreen = pr.checks == "green"
		rec.ReviewApproved = true
		if n := len(pr.removals); n > 0 && !pr.queued {
			rec.RemovalReason, rec.RemovalAt = pr.removals[n-1].reason, pr.removals[n-1].at
		}
	}
	return rec
}

func (w worldGitHub) GetPullRequest(_ context.Context, _, _ string, number int) (out *author.PullRequestRecord, err error) {
	err = w.call("github.get", func() error {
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

func (w worldGitHub) FindOpenPullRequestByBranch(context.Context, string, string, string) (out *author.PullRequestRecord, err error) {
	err = w.call("github.find", func() error {
		if pr := w.openPR(); pr != nil {
			out = w.record(pr)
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
		case pr.head != expectedHead:
			return errors.New("expectedHeadOid does not match the head")
		case pr.checks != "green":
			return errors.New("the pull request is not mergeable")
		}
		pr.queued = true
		w.note("github: queued #%d at %.7s", pr.number, pr.head)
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

func (w worldGitHub) GetRefSHA(context.Context, string, string, string) (string, error) {
	return w.tip, nil
}

func (w worldGitHub) PushBareRepo(_ context.Context, req author.GuardedPushRequest) error {
	return w.call("guard.push", func() error {
		w.write("push")
		if req.ExpectedOldSHA != "" && req.ExpectedOldSHA != w.tip {
			return fmt.Errorf("stale info: the branch is at %.7s, not %.7s", w.tip, req.ExpectedOldSHA)
		}
		if req.HeadSHA != w.tip {
			w.note("github: pushed %.7s", req.HeadSHA)
		}
		w.setTip(req.HeadSHA)
		return nil
	})
}

func (w worldGitHub) DeleteRef(context.Context, author.GuardedDeleteRefRequest) error { return nil }

// --- author.KeyedTrackerClient and author.IssueReader. ----------------------

type worldTracker struct{ *itemWorld }

func (w worldTracker) GetIssueDetail(_ context.Context, id int64) (*author.IssueDetail, error) {
	detail := &author.IssueDetail{ID: id, Identifier: worldItemKey, Title: "replay"}
	if w.blocked {
		detail.Blockers = []author.BlockerInfo{{ID: 1, Identifier: "HOME-1", StateType: "unstarted"}}
	}
	return detail, nil
}

func (w worldTracker) PutHumanGate(_ context.Context, _, key string, _ author.HumanGateRequest) (author.HumanGateResponse, error) {
	return author.HumanGateResponse{ID: 1}, w.call("tracker.gate", func() error {
		if !slices.Contains(w.gates, key) {
			w.gates = append(w.gates, key)
			w.note("tracker: human gate %s", key)
		}
		return nil
	})
}

func (w worldTracker) PutRunReceipt(_ context.Context, _ int64, key string, _ author.RunReceiptRequest) (author.RunReceiptResponse, error) {
	return author.RunReceiptResponse{ID: 1}, w.call("tracker.receipt", func() error {
		w.receipts = append(w.receipts, key)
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
	w.blobs["inputs/"+turnID+"/"+name] = data
	return activities.InputRef{Name: name}, nil
}

func (w worldArtifacts) PutBlob(_ context.Context, turnID, name string, data []byte, _ string) (string, error) {
	w.blobs[turnID+"/"+name] = data
	return worldSHA(data), nil
}

func (w worldArtifacts) GetBlob(_ context.Context, turnID, name string) ([]byte, string, error) {
	if b, ok := w.blobs[turnID+"/"+name]; ok {
		return b, worldSHA(b), nil
	}
	return nil, "", fmt.Errorf("no blob %s/%s", turnID, name)
}

func (w worldArtifacts) SaveReviewCandidate(context.Context, review.CandidateReview) error {
	return nil
}

// endTurn is the result of an actor's turn: a patch from an author, or a
// review with full coverage and no finding.
func (w *itemWorld) endTurn(turnID string) {
	put := func(name string, v any) {
		data, err := json.Marshal(v)
		if err != nil {
			w.t.Fatal(err)
		}
		w.blobs[turnID+"/"+name] = data
	}
	if strings.HasPrefix(turnID, "prepush-") {
		put("coverage.json", review.CoverageReport{Status: "complete", InspectedFiles: []string{"a.go"}})
		put("result.json", review.ReviewReport{Summary: "ok"})
		return
	}
	w.turns++
	kind := "changes"
	if w.author != nil {
		kind = w.author(w.turns)
	}
	w.note("author: turn %d ends with %s", w.turns, kind)
	base := w.mainSHA()
	manifest := review.TurnManifest{TurnID: turnID, BaseSHA: base, HeadSHA: worldSHA("commit", w.turns), TreeSHA: worldSHA("tree", w.turns)}
	switch kind {
	case "empty":
		manifest.HeadSHA = base
	case "timeout":
		manifest.TimedOut = true
	default:
		w.blobs[turnID+"/patch.bundle"] = []byte("patch")
	}
	put("manifest.json", manifest)
}

func (w *itemWorld) verifyPatch(_ context.Context, req author.BundleVerifyRequest) (*author.VerifiedBundle, error) {
	w.seen = req.Manifest.HeadSHA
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
func (w *itemWorld) input(run int) workflows.WorkItemInput {
	return workflows.WorkItemInput{
		Binding: "homelab", Project: "HOME", IssueKey: worldItemKey, IssueID: 4000,
		BaseSHA: w.mainSHA(), AllowedOperators: []string{"joe"}, SkipPrePushReview: true,
		// The test environment gives each run the same run ID, so another
		// range of turn numbers keeps the turn IDs apart.
		TurnSequence: 100 * run,
	}
}

// run executes the workflow until it closes, also across ContinueAsNew.
func (w *itemWorld) run(in workflows.WorkItemInput) itemRun {
	w.runAccepted, w.sinceStop = false, 0
	w.known, w.seen, w.revision = "", "", 0
	for {
		env := w.newEnv(w.start)
		env.RegisterWorkflow(workflows.WorkItemWorkflow)
		env.RegisterActivity(&author.AuthorApplyActivities{
			Artifacts: worldArtifacts{w}, Fencing: worldFence{w}, GitHub: worldGitHub{w}, PushGuard: worldGitHub{w},
			Tracker: worldTracker{w}, VerifyPatch: w.verifyPatch, Now: env.Now,
		})
		env.ExecuteWorkflow(workflows.WorkItemWorkflow, in)
		var next *workflow.ContinueAsNewError
		err := env.GetWorkflowError()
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
	if w.runAccepted && (run.err != nil || run.result.Status != "stopped") {
		w.broken("StopReported: the run accepted a stop and ended as %q (error: %v)", run.result.Status, run.err)
	}
}
