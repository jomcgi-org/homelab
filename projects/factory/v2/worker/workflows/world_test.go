package workflows_test

import (
	"cmp"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/log"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/payloadguard"
)

// A world is what a specification in ../specs models outside a run. A replay
// test drives the real workflow against it, and checks the invariants of the
// specification at each step and at the end of each run.
type world struct {
	t   testing.TB
	env *testsuite.TestWorkflowEnvironment

	// The test environment runs each activity body on its own goroutine, next
	// to its main loop. order gives both one lock, and bodies has the start
	// signal of each body, so the same steps always give the same trace.
	order  sync.Mutex
	bodies sync.Map

	// Hooks and faults. started has the number of times that the runs
	// scheduled each activity, and calls the number of times that the
	// activities used each dependency. onStart runs before each attempt of an
	// activity, and onCall before each call.
	started map[string]int
	calls   map[string]int
	onStart func(activity string, nth, attempt int)
	onCall  func(call string, nth int)
	fault   func(call string, nth int) callFault
	outages []outage
	dark    bool // the activity that started last has an outage

	// afterStep observes each environment action, dependency call and activity
	// attempt under the same lock, including refusals and lost answers.
	afterStep func()

	// around runs the body of an attempt, and beat is the heartbeat of a body.
	// gone has the activities of the run that it cancelled: Temporal starts no
	// other attempt of them.
	around func(ctx context.Context, info *activity.Info, body func(context.Context) (any, error)) (any, error)
	beat   func()
	gone   map[string]bool

	// options gets the options of each activity that a run schedules.
	options func(activity string, o workflow.ActivityOptions)

	// schedules runs on the run's side before it starts an activity, or a
	// coroutine (""). It can wait there.
	schedules func(ctx workflow.Context, name string)

	// The runner activities. The default is worldRunner: each grant and actor by
	// its name, with its state, and the functions that start and end a turn. A
	// turn ends once. commit can return activity.ErrResultPending, and call
	// turnEnds later. outcome has the outcome of each turn that did not succeed.
	runner  any
	grants  map[string]string
	actors  map[string]string
	begin   func(activities.ReserveGrantInput)
	commit  func(turnID string) error
	ends    map[string]error
	outcome map[string]string
	digests map[string]string // the committed manifest SHA-256 of each review turn
	awaits  map[string][]byte // the task token of the activity that waits

	// resident actors stay parked after a turn, and take the next request.
	// requests has each request that got an answer, as "<actor>#<number>".
	resident bool
	requests []string

	// The review admission: each row by its ID, with its state and its lease,
	// and the functions that start and end one.
	slots  map[string]string
	leases map[string]time.Duration
	admit  func(activities.AcquireReviewSlotInput)
	freed  func(admissionID, reason string)

	// clock is the end of the last run. The next run starts then. The test
	// environment has one run ID, and runID is another one for each run.
	clock time.Time
	envs  int
	runID string

	// wakes gets the signals to other workflows, if it is set.
	wakes func(workflowID, signalName string, arg any) error
	// older is a change of the workflow (workflow.GetVersion) that the runs do
	// not have, because an older worker started them.
	older string

	trace     []string
	violation string
}

var errDown = errors.New("dependency is down")

// worldTurnOverhead is the longest time that the activities around the work of
// a reviewer's model can take, with each of their retries.
const worldTurnOverhead = 20 * time.Minute

// callFault is what goes wrong with one call to a dependency.
type callFault int

const (
	callOK      callFault = iota
	callRefused           // the call fails and has no effect
	callLost              // the call has its effect and the answer is lost
)

// outage refuses each call that the named activity makes in the first attempts
// of its nth start.
type outage struct {
	activity      string
	nth, attempts int
}

// obj is a JSON object of a fake API, and httpStatus the status of its refusal.
type (
	obj        = map[string]any
	httpStatus int
)

func (s httpStatus) Error() string { return fmt.Sprintf("HTTP %d", int(s)) }

func newWorld(t testing.TB) *world {
	w := &world{
		t:       t,
		started: map[string]int{},
		calls:   map[string]int{},
		grants:  map[string]string{},
		actors:  map[string]string{},
		ends:    map[string]error{},
		outcome: map[string]string{},
		awaits:  map[string][]byte{},
		begin:   func(activities.ReserveGrantInput) {},
		options: func(string, workflow.ActivityOptions) {},
		slots:   map[string]string{},
		leases:  map[string]time.Duration{},
		admit:   func(activities.AcquireReviewSlotInput) {},
		freed:   func(string, string) {},
		clock:   time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		around: func(ctx context.Context, _ *activity.Info, body func(context.Context) (any, error)) (any, error) {
			return body(ctx)
		},
		afterStep: func() {},
	}
	w.runner = &worldRunner{w}
	return w
}

func (w *world) note(format string, args ...any) {
	w.trace = append(w.trace, fmt.Sprintf(format, args...))
}

// broken records the first violation of an invariant. check reports it.
func (w *world) broken(format string, args ...any) {
	if w.violation == "" {
		w.violation = fmt.Sprintf(format, args...)
		w.note("VIOLATION: %s", w.violation)
	}
}

// check reports a violation with the trace that led to it.
func (w *world) check(t *testing.T) {
	t.Helper()
	if w.violation != "" || t.Failed() {
		t.Errorf("%s\ntrace:\n%s", w.violation, strings.Join(w.trace, "\n"))
	}
}

// call is one call of an activity to a dependency.
func (w *world) call(name string, effect func() error) error {
	w.calls[name]++
	if w.onCall != nil {
		w.onCall(name, w.calls[name])
		w.afterStep()
	}
	defer w.afterStep()
	f := callOK
	switch {
	case w.dark:
		f = callRefused
	case w.fault != nil:
		f = w.fault(name, w.calls[name])
	}
	if f == callRefused {
		w.note("  %s: refused", name)
		return errDown
	}
	err := effect()
	if f == callLost {
		w.note("  %s: answer lost", name)
		return errDown
	}
	if err != nil && !errors.Is(err, activity.ErrResultPending) {
		w.note("  %s: %v", name, err)
	}
	return err
}

func (w *world) down(activity string, nth, attempts int) {
	w.outages = append(w.outages, outage{activity: activity, nth: nth, attempts: attempts})
}

func worldSHA(parts ...any) string {
	sum := sha1.Sum([]byte(fmt.Sprint(parts...)))
	return hex.EncodeToString(sum[:])
}

// --- The test environment. ----------------------------------------------------

// newEnv starts an environment for one run. before runs before each attempt
// of an activity, and the hook onStart follows it.
func (w *world) newEnv(before func(activity string, attempt int)) *testsuite.TestWorkflowEnvironment {
	var s testsuite.WorkflowTestSuite
	s.SetLogger(log.NewStructuredLogger(slog.New(slog.DiscardHandler)))
	w.env = s.NewTestWorkflowEnvironment()
	w.envs++
	w.runID = fmt.Sprintf("run%05d", w.envs)
	w.env.SetStartTime(w.clock)
	w.env.SetTestTimeout(30 * time.Second)
	w.env.SetWorkerOptions(worker.Options{
		Interceptors:             []interceptor.WorkerInterceptor{&inOrder{w: w}, payloadguard.NewInterceptor(nil)},
		DeadlockDetectionTimeout: 20 * time.Second, // the default is 1 second, and a loaded host needs more
	})
	w.env.RegisterActivity(w.runner)
	w.gone = map[string]bool{}
	w.env.SetOnActivityCanceledListener(func(info *activity.Info) { w.gone[info.ActivityID] = true })
	if w.older != "" {
		w.env.OnGetVersion(w.older, workflow.DefaultVersion, workflow.Version(1)).Return(workflow.DefaultVersion)
	}
	w.env.SetOnActivityStartedListener(func(info *activity.Info, _ context.Context, _ converter.EncodedValues) {
		begin := make(chan bool)
		w.bodies.Store(bodyKey(info), begin)
		// A run that schedules an activity and cancels it in one workflow task
		// starts no activity. The queue of the environment has the cancel then.
		w.env.RegisterDelayedCallback(func() {
			if w.gone[info.ActivityID] {
				close(begin)
				return
			}
			w.locked(func() { w.begins(info, before) })
			// The queue has what the hooks sent. The body starts when the run got it.
			w.env.RegisterDelayedCallback(func() {
				w.order.Lock() // inOrder.ExecuteActivity unlocks it
				begin <- true
			}, 0)
		}, 0)
	})
	return w.env
}

// runs plays one run to its end. An activity that the run cancelled can still
// have its lock then.
func (w *world) runs(workflow, in any) error {
	w.env.ExecuteWorkflow(workflow, in)
	w.locked(func() { w.clock = w.env.Now() })
	return w.env.GetWorkflowError()
}

// begins runs the hooks of one attempt of an activity.
func (w *world) begins(info *activity.Info, before func(activity string, attempt int)) {
	name, attempt := info.ActivityType.Name, int(info.Attempt)
	if attempt == 1 {
		w.started[name]++
		w.note("run: %s #%d", name, w.started[name])
	}
	w.dark = slices.ContainsFunc(w.outages, func(o outage) bool {
		return o.activity == name && o.nth == w.started[name] && attempt <= o.attempts
	})
	before(name, attempt)
	if w.onStart != nil {
		w.onStart(name, w.started[name], attempt)
	}
	w.afterStep()
}

// step runs f on the main loop of the environment, if the run is open.
func (w *world) step(d time.Duration, f func()) {
	w.env.RegisterDelayedCallback(func() {
		if !w.env.IsWorkflowCompleted() {
			w.locked(f)
		}
	}, d)
}

func (w *world) locked(f func()) {
	w.order.Lock()
	defer w.order.Unlock()
	f()
}

// after runs f when the run has waited for d on the mock clock. The half
// second keeps f apart from the run's own timers, which end on full seconds.
func (w *world) after(d time.Duration, f func()) { w.step(d+500*time.Millisecond, f) }

func bodyKey(info *activity.Info) string {
	return fmt.Sprintf("%s/%s/%d", info.ActivityID, info.ActivityType.Name, info.Attempt)
}

// inOrder runs one activity body at a time, after the environment released it.
type inOrder struct {
	interceptor.WorkerInterceptorBase
	w *world
}

type inOrderActivity struct {
	interceptor.ActivityInboundInterceptorBase
	w *world
}

type inOrderHeartbeat struct {
	interceptor.ActivityOutboundInterceptorBase
	w *world
}

type inOrderWorkflow struct {
	interceptor.WorkflowInboundInterceptorBase
	w *world
}

type inOrderSchedule struct {
	interceptor.WorkflowOutboundInterceptorBase
	w *world
}

func (o *inOrder) InterceptWorkflow(_ workflow.Context, next interceptor.WorkflowInboundInterceptor) interceptor.WorkflowInboundInterceptor {
	i := &inOrderWorkflow{w: o.w}
	i.Next = next
	return i
}

func (i *inOrderWorkflow) Init(outbound interceptor.WorkflowOutboundInterceptor) error {
	o := &inOrderSchedule{w: i.w}
	o.Next = outbound
	return i.Next.Init(o)
}

func (o *inOrderSchedule) GetInfo(ctx workflow.Context) *workflow.Info {
	info := *o.Next.GetInfo(ctx)
	info.WorkflowExecution.RunID = o.w.runID
	return &info
}

func (o *inOrderSchedule) ExecuteActivity(ctx workflow.Context, name string, args ...any) workflow.Future {
	o.w.locked(func() { o.w.options(name, workflow.GetActivityOptions(ctx)) })
	if o.w.schedules != nil {
		o.w.schedules(ctx, name)
	}
	return o.Next.ExecuteActivity(ctx, name, args...)
}

func (o *inOrderSchedule) Go(ctx workflow.Context, name string, f func(workflow.Context)) workflow.Context {
	if o.w.schedules != nil && name != "root" { // the main coroutine
		o.w.schedules(ctx, "")
	}
	return o.Next.Go(ctx, name, f)
}

// SignalExternalWorkflow answers a signal to a work item in its order. The mock
// of the environment answers from a goroutine, and a seed has one trace.
func (o *inOrderSchedule) SignalExternalWorkflow(ctx workflow.Context, workflowID, runID, signalName string, arg any) workflow.Future {
	if o.w.wakes == nil {
		return o.Next.SignalExternalWorkflow(ctx, workflowID, runID, signalName, arg)
	}
	future, set := workflow.NewFuture(ctx)
	o.w.locked(func() { set.SetError(o.w.wakes(workflowID, signalName, arg)) })
	return future
}

func (o *inOrder) InterceptActivity(_ context.Context, next interceptor.ActivityInboundInterceptor) interceptor.ActivityInboundInterceptor {
	i := &inOrderActivity{w: o.w}
	i.Next = next
	return i
}

func (o *inOrderActivity) Init(outbound interceptor.ActivityOutboundInterceptor) error {
	h := &inOrderHeartbeat{w: o.w}
	h.Next = outbound
	return o.Next.Init(h)
}

func (o *inOrderActivity) ExecuteActivity(ctx context.Context, in *interceptor.ExecuteActivityInput) (any, error) {
	info := activity.GetInfo(ctx)
	begin, ok := o.w.bodies.LoadAndDelete(bodyKey(&info))
	if !ok {
		return nil, fmt.Errorf("activity %s has no start", bodyKey(&info))
	}
	if !<-begin.(chan bool) {
		return nil, temporal.NewNonRetryableApplicationError("the run cancelled the activity", "Cancelled", nil)
	}
	defer o.w.order.Unlock()
	defer o.w.afterStep()
	return o.w.around(ctx, &info, func(ctx context.Context) (any, error) { return o.Next.ExecuteActivity(ctx, in) })
}

func (h *inOrderHeartbeat) RecordHeartbeat(ctx context.Context, details ...any) {
	if h.w.beat != nil {
		h.w.beat()
		return
	}
	h.Next.RecordHeartbeat(ctx, details...)
}

// --- activities.RunnerActivities. ---------------------------------------------

// worldRunner is the runner side of a turn. Its methods have the names of the
// real activities (../activities), and its state follows factory-artifacts and
// Agent Substrate: each call can run again without harm.
type worldRunner struct{ *world }

func (w worldRunner) ReserveGrant(_ context.Context, in activities.ReserveGrantInput) (activities.ReserveGrantResult, error) {
	turn := time.Duration(in.Assignment.MaxLifetimeSeconds)*time.Second + worldTurnOverhead
	if lease := w.leases["adm-"+in.TurnID]; in.Role == "reviewer" && lease < turn {
		w.broken("SlotFreed: the slot of %s is free after %s, and the turn can take %s", in.TurnID, lease, turn)
	}
	return activities.ReserveGrantResult{GrantID: in.TurnID, ActorName: in.ActorName}, w.call("grant.reserve", func() error {
		if w.grants[in.TurnID] == "" {
			w.grants[in.TurnID] = "reserved"
			w.begin(in)
		}
		return nil
	})
}

func (w worldRunner) ActivateGrant(_ context.Context, in activities.ActivateGrantInput) error {
	return w.call("grant.activate", func() error {
		if w.grants[in.TurnID] == "revoked" {
			return fmt.Errorf("grant %s is revoked", in.TurnID)
		}
		w.grants[in.TurnID] = "active"
		return nil
	})
}

func (w worldRunner) RevokeGrant(_ context.Context, in activities.RevokeGrantInput) error {
	return w.call("grant.revoke", func() error {
		w.grants[in.TurnID] = "revoked"
		return nil
	})
}

func (w worldRunner) CreateActor(_ context.Context, in activities.CreateActorInput) (activities.CreateActorResult, error) {
	return activities.CreateActorResult{ActorName: in.ActorName, ActorUID: "uid-" + in.ActorName}, w.call("actor.create", func() error {
		w.actors[in.ActorName] = "created"
		return nil
	})
}

func (w worldRunner) CreateActorEgressPolicy(context.Context, activities.CreateActorEgressPolicyInput) error {
	return w.call("actor.policy", func() error { return nil })
}

func (w worldRunner) ResumeActor(_ context.Context, in activities.ResumeActorInput) (activities.ResumeActorResult, error) {
	return activities.ResumeActorResult{Resumed: true}, w.call("actor.resume", func() error {
		w.actors[in.ActorName] = "running"
		return nil
	})
}

func (w worldRunner) DeleteActor(_ context.Context, in activities.DeleteActorInput) error {
	return w.call("actor.delete", func() error {
		delete(w.actors, in.ActorName)
		return nil
	})
}

func (w worldRunner) AwaitTurnCommit(ctx context.Context, in activities.AwaitTurnCommitInput) (activities.AwaitTurnCommitResult, error) {
	delete(w.awaits, in.TurnID)
	turn := in.TurnID
	if in.Request > 1 {
		turn += "/" + activities.RequestDir(in.Request)
	}
	err := w.call("turn.await", func() error {
		if in.Request > 0 && w.actors[in.ActorName] == "" {
			return temporal.NewNonRetryableApplicationError("the actor is gone", "ActorNotFound", nil)
		}
		if in.Request > 1 && (w.actors[in.ActorName] != "parked" || w.grants[in.TurnID] != "active") {
			w.broken("request %d goes to %s, which is %q with a grant that is %q", in.Request, in.ActorName, w.actors[in.ActorName], w.grants[in.TurnID])
		}
		err, known := w.ends[turn]
		if !known {
			err = w.commit(turn)
			w.ends[turn] = err
			if err == nil && in.Request > 0 {
				w.requests = append(w.requests, fmt.Sprintf("%s#%d", in.ActorName, in.Request))
			}
		}
		return err
	})
	if errors.Is(err, activity.ErrResultPending) {
		w.awaits[in.TurnID] = activity.GetInfo(ctx).TaskToken
	}
	res := w.committed(in.TurnID)
	if res.Resident = w.resident && in.Request > 0; res.Resident && err == nil {
		w.actors[in.ActorName] = "parked"
	}
	return res, err
}

// parked returns the names of the actors, when each one is parked.
func (w *world) parked() []string {
	var names []string
	for name, state := range w.actors {
		if state != "parked" {
			w.broken("%s is %q between two turns", name, state)
		}
		names = append(names, name)
	}
	return names
}

// lifecycle has the number of actors and grants that started and ended.
func (w *world) lifecycle() string {
	return fmt.Sprintf("created %d, deleted %d, reserved %d, revoked %d",
		w.started["CreateActor"], w.started["DeleteActor"], w.started["ReserveGrant"], w.started["RevokeGrant"])
}

func (w *world) committed(turnID string) activities.AwaitTurnCommitResult {
	return activities.AwaitTurnCommitResult{
		TurnID: turnID, Committed: true, Outcome: cmp.Or(w.outcome[turnID], "succeeded"),
		ManifestSHA256: w.digests[turnID],
	}
}

// turnEnds is the end of a turn whose commit was pending.
func (w *world) turnEnds(turnID string, err error) {
	w.ends[turnID] = err
	if token := w.awaits[turnID]; token != nil {
		if failed := w.env.CompleteActivity(token, w.committed(turnID), err); failed != nil {
			w.t.Fatal(failed)
		}
	}
}

// The admission follows factory_v2.review_admission
// (projects/factory/v2/artifacts/store/review.go): an ended row stays ended,
// and the release of a row that does not exist does nothing.

func (w worldRunner) AcquireReviewSlot(_ context.Context, in activities.AcquireReviewSlotInput) (activities.AcquireReviewSlotResult, error) {
	if in.MaxConcurrency != 4 {
		w.broken("a review asks for one of %d places, and %s has room for four", in.MaxConcurrency, in.PoolKey)
	}
	return activities.AcquireReviewSlotResult{Admitted: true, AdmissionID: in.AdmissionID, State: "admitted"}, w.call("slot.acquire", func() error {
		switch w.slots[in.AdmissionID] {
		case "":
			w.slots[in.AdmissionID], w.leases[in.AdmissionID] = "admitted", time.Duration(in.LeaseSeconds)*time.Second
			w.admit(in)
		case "ended":
			return temporal.NewNonRetryableApplicationError("the admission ended", "AdmissionTerminated", nil)
		}
		return nil
	})
}

func (w worldRunner) ReleaseReviewSlot(_ context.Context, in activities.ReleaseReviewSlotInput) error {
	return w.call("slot.release", func() error { return w.endSlot(in.AdmissionID, in.Reason) })
}

func (w worldRunner) CancelReviewSlot(_ context.Context, in activities.CancelReviewSlotInput) error {
	return w.call("slot.cancel", func() error { return w.endSlot(in.AdmissionID, in.Reason) })
}

func (w worldRunner) endSlot(id, reason string) error {
	if w.slots[id] == "admitted" {
		w.slots[id] = "ended"
		w.freed(id, reason)
	}
	return nil
}
