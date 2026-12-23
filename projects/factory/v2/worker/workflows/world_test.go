package workflows_test

import (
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

	// The runner: each grant and actor by its name, with its state, and the
	// functions that start and end a turn. A turn ends once.
	grants map[string]string
	actors map[string]string
	begin  func(activities.ReserveGrantInput)
	commit func(turnID string) error
	ends   map[string]error

	// slots has the state of each review admission by its ID.
	slots map[string]string

	// clock is the end of the last run. The next run starts then. The test
	// environment has one run ID, and runID is another one for each run.
	clock time.Time
	envs  int
	runID string

	// older is a change of the workflow (workflow.GetVersion) that the runs do
	// not have, because an older worker started them.
	older string

	trace     []string
	violation string
}

var errDown = errors.New("dependency is down")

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

func newWorld(t testing.TB) *world {
	return &world{
		t:       t,
		started: map[string]int{},
		calls:   map[string]int{},
		grants:  map[string]string{},
		actors:  map[string]string{},
		ends:    map[string]error{},
		slots:   map[string]string{},
		begin:   func(activities.ReserveGrantInput) {},
		clock:   time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
	}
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
	}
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
	if err != nil {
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
	w.env.SetWorkerOptions(worker.Options{Interceptors: []interceptor.WorkerInterceptor{
		&inOrder{w: w}, payloadguard.NewInterceptor(nil),
	}})
	w.env.RegisterActivity(&worldRunner{w})
	if w.older != "" {
		w.env.OnGetVersion(w.older, workflow.DefaultVersion, workflow.Version(1)).Return(workflow.DefaultVersion)
	}
	w.env.SetOnActivityStartedListener(func(info *activity.Info, _ context.Context, _ converter.EncodedValues) {
		w.order.Lock()
		defer w.order.Unlock()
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
		// The queue of the environment has what the hook sent. The body starts
		// when the run got it.
		begin := make(chan struct{})
		w.bodies.Store(bodyKey(info), begin)
		w.env.RegisterDelayedCallback(func() {
			w.order.Lock() // inOrder.ExecuteActivity unlocks it
			close(begin)
		}, 0)
	})
	return w.env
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

func (o *inOrder) InterceptActivity(_ context.Context, next interceptor.ActivityInboundInterceptor) interceptor.ActivityInboundInterceptor {
	i := &inOrderActivity{w: o.w}
	i.Next = next
	return i
}

func (o *inOrderActivity) ExecuteActivity(ctx context.Context, in *interceptor.ExecuteActivityInput) (any, error) {
	info := activity.GetInfo(ctx)
	begin, ok := o.w.bodies.LoadAndDelete(bodyKey(&info))
	if !ok {
		return nil, fmt.Errorf("activity %s has no start", bodyKey(&info))
	}
	<-begin.(chan struct{})
	defer o.w.order.Unlock()
	return o.Next.ExecuteActivity(ctx, in)
}

// --- activities.RunnerActivities. ---------------------------------------------

// worldRunner is the runner side of a turn. Its methods have the names of the
// real activities (../activities), and its state follows factory-artifacts and
// Agent Substrate: each call can run again without harm.
type worldRunner struct{ *world }

func (w worldRunner) ReserveGrant(_ context.Context, in activities.ReserveGrantInput) (activities.ReserveGrantResult, error) {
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

func (w worldRunner) AwaitTurnCommit(_ context.Context, in activities.AwaitTurnCommitInput) (activities.AwaitTurnCommitResult, error) {
	return activities.AwaitTurnCommitResult{TurnID: in.TurnID, Committed: true, Outcome: "succeeded"}, w.call("turn.await", func() error {
		err, ended := w.ends[in.TurnID]
		if !ended {
			err = w.commit(in.TurnID)
			w.ends[in.TurnID] = err
		}
		return err
	})
}

// The admission follows factory_v2.review_admission
// (projects/factory/v2/artifacts/store/review.go): an ended row stays ended,
// and the release of a row that does not exist does nothing.

func (w worldRunner) AcquireReviewSlot(_ context.Context, in activities.AcquireReviewSlotInput) (activities.AcquireReviewSlotResult, error) {
	if in.MaxConcurrency != 1 {
		w.broken("a review asks for one of %d places, and %s has room for one", in.MaxConcurrency, in.PoolKey)
	}
	return activities.AcquireReviewSlotResult{Admitted: true, AdmissionID: in.AdmissionID, State: "admitted"}, w.call("slot.acquire", func() error {
		switch w.slots[in.AdmissionID] {
		case "":
			w.slots[in.AdmissionID] = "admitted"
		case "ended":
			return temporal.NewNonRetryableApplicationError("the admission ended", "AdmissionTerminated", nil)
		}
		return nil
	})
}

func (w worldRunner) ReleaseReviewSlot(_ context.Context, in activities.ReleaseReviewSlotInput) error {
	return w.call("slot.release", func() error { return w.endSlot(in.AdmissionID) })
}

func (w worldRunner) CancelReviewSlot(_ context.Context, in activities.CancelReviewSlotInput) error {
	return w.call("slot.cancel", func() error { return w.endSlot(in.AdmissionID) })
}

func (w worldRunner) endSlot(id string) error {
	if w.slots[id] == "admitted" {
		w.slots[id] = "ended"
	}
	return nil
}
