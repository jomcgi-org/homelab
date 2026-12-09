package dispatch

import (
	"context"
	"encoding/json"

	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

// EnqueueComment queues an issue comment under an outbox key.
func EnqueueComment(ctx context.Context, st *store.Store, key string, issueID int64, body string) error {
	return st.Enqueue(ctx, st.DB, store.OutboxComment, key, 0, "", commentPayload{IssueID: issueID, Body: body})
}

// HandlePlannerClaim hands a claimed itsaplan run to planner admission.
func (e *Engine) HandlePlannerClaim(ctx context.Context, run *itsaplan.Run) error {
	return e.handlePlannerClaim(ctx, run)
}

// TriageSnapshot builds one bounded triage snapshot as JSON.
func (e *Engine) TriageSnapshot(ctx context.Context, message string, batch int) ([]byte, error) {
	s, err := e.triageSnapshot(ctx, message, batch)
	if err != nil {
		return nil, err
	}
	return json.Marshal(s)
}

// AwaitWorker exposes the worker wait to the package's tests.
func (e *Engine) AwaitWorker(ctx context.Context, a *store.Attempt) bool {
	return e.awaitWorker(ctx, a)
}

// PruneWorkerHolds exposes the wait's pruning to the package's tests.
func (e *Engine) PruneWorkerHolds(open map[int64]bool) { e.workers.prune(open) }

// WorkerHolds counts the entries the worker wait keeps: held sends and sends
// let through.
func (e *Engine) WorkerHolds() (waiting, released int) {
	e.workers.mu.Lock()
	defer e.workers.mu.Unlock()
	return len(e.workers.waiting), len(e.workers.released)
}

// ConsumePlannerResultOffline exercises result processing with both external
// clients disconnected. The caller runs it between ticks.
func (e *Engine) ConsumePlannerResultOffline(ctx context.Context) error {
	its, gh := e.its, e.gh
	e.its, e.gh = nil, nil
	defer func() { e.its, e.gh = its, gh }()
	return e.preparePlannerResult(ctx)
}

const OutboxMaxTries = outboxMaxTries

// ActivationVerdictBrief is the verdict contract sent to activation workers.
const ActivationVerdictBrief = activationBrief

// ApplyTriageDelivery runs pending grant_round and recut actions (HOME-566).
func (e *Engine) ApplyTriageDelivery(ctx context.Context) error { return e.applyTriageDelivery(ctx) }

// FormatFailures is the CI evidence text of one invocation's failures.
var FormatFailures = formatFailures

func (e *Engine) PollPR(ctx context.Context, wi *store.WorkItem, b *Binding, pr *store.PullRequest) error {
	return e.pollPR(ctx, wi, b, pr)
}

// FinishAdmission waits for the admission pass started by the last tick.
func (e *Engine) FinishAdmission() error {
	if e.admissionDone == nil {
		return nil
	}
	err := <-e.admissionDone
	e.admissionDone = nil
	return err
}

// TriageDelegateLimit is the per-run delegate cap exposed for tests.
const TriageDelegateLimit = triageDelegateLimit

// ApplyTriageDelegate runs pending delegate actions (HOME-1634).
func (e *Engine) ApplyTriageDelegate(ctx context.Context) error { return e.applyTriageDelegate(ctx) }
