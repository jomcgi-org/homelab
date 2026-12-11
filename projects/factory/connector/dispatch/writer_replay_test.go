package dispatch_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

// Replay of the work item writer model (specs/work_item_writer.tla) against
// the real engine, its Postgres store and the fake kagent and clock.
//
// Each trace is a sequence of model actions. The engine runs every enabled
// connector action in one Tick, so one "Tick" step covers Claim, RecordNext,
// Issue, Wire, HandleReply, Reconcile, CloseAttempt, ConfirmCancel and
// Resume. Environment actions are explicit steps. After every step the
// harness checks the model's invariants on the implementation's state:
//
//   - OneActiveWriter: at most one non-quiescent kagent task.
//   - SendJournaled: every send's delivery_attempt is committed at wire entry.
//   - RetransmitSameBytes: every send of a message ID has the same text and
//     context.
//   - ClosedMeansStopped: a closed attempt has no non-quiescent task and no
//     reservation that kagent can still save.
//
// The traces are the counterexamples TLC prints for the broken protocols in
// specs/README.md. They pass here because the engine does not have those
// bugs. To replay a new counterexample, translate each TLC action into the
// step of the same name and add the trace below.

type replayStep struct {
	action string // TLA+ action name, for failure messages
	do     func(v *env)
}

func tickAfter(d time.Duration) replayStep {
	return replayStep{fmt.Sprintf("Tick(+%s)", d), func(v *env) {
		v.clk.Advance(d)
		v.tick(v.e)
	}}
}

func ticks(n int, d time.Duration) []replayStep {
	out := make([]replayStep, n)
	for i := range out {
		out[i] = tickAfter(d)
	}
	return out
}

func seq(parts ...any) []replayStep {
	var out []replayStep
	for _, p := range parts {
		switch p := p.(type) {
		case replayStep:
			out = append(out, p)
		case []replayStep:
			out = append(out, p...)
		default:
			panic(fmt.Sprintf("seq: %T", p))
		}
	}
	return out
}

// claimRun makes itsaplan offer a run; the next Tick claims it. A second
// run on the same issue under another agent is a reassignment.
func claimRun(run int64, agent string) replayStep {
	return replayStep{fmt.Sprintf("Claim(run %d, %s)", run, agent), func(v *env) {
		v.its.add(run, agent, 101, "HL-1", "Do it.")
	}}
}

// The next send reaches kagent, which saves it, but the reply is lost.
var loseReply = replayStep{"Deliver+LoseReply", func(v *env) { v.kg.loseResponse = true }}

// The next send stays in flight: kagent reserves it and saves it only on a
// later Deliver step, inside its two-minute reservation.
var delaySave = replayStep{"Wire(delayed)", func(v *env) { v.kg.lateAccept = true }}

var deliver = replayStep{"Deliver", func(v *env) { v.kg.acceptPending() }}

// kagent's task listing fails until listBack: the engine's read-only
// lookups find nothing, so the attempt stays ambiguous.
var listDown = replayStep{"ListUnavailable", func(v *env) {
	v.kg.mu.Lock()
	defer v.kg.mu.Unlock()
	v.kg.listErr = errors.New("kagent: list tasks: unavailable")
}}

// listBack restores the listing, but the next task read fails once. In the
// Tick that crosses TaskLease, the runs phase's lookup reads the task
// first and fails; the lease cancellation's own scan then succeeds.
var listBack = replayStep{"ListRestored", func(v *env) {
	v.kg.mu.Lock()
	defer v.kg.mu.Unlock()
	v.kg.listErr = nil
	setReadErr := func(err error) func() {
		return func() {
			v.kg.mu.Lock()
			defer v.kg.mu.Unlock()
			v.kg.taskReadErr = err
		}
	}
	v.kg.getTaskHooks = []func(){setReadErr(errors.New("kagent: read task: reset")), setReadErr(nil)}
}}

// leaseReconciled asserts that the lease_expired cancellation adopted the
// original task: the attempt holds the task kagent saved and is not closed.
var leaseReconciled = replayStep{"AssertLeaseReconciled", func(v *env) {
	v.t.Helper()
	var reason, state, taskID string
	err := v.st.DB.QueryRow(`
		SELECT c.reason, a.state, coalesce(a.task_id, '')
		FROM cancellation c JOIN delivery_attempt a ON a.id = c.delivery_attempt_id`).Scan(&reason, &state, &taskID)
	if err != nil {
		v.t.Fatalf("no lease cancellation: %v", err)
	}
	if want := v.kg.lastTask(); reason != store.CancelLeaseExpired || taskID != want || closedAttempt(state) {
		v.t.Fatalf("cancellation %s: attempt %s holds task %q; want lease_expired, open, task %q", reason, state, taskID, want)
	}
}}

// kagent refuses the next send without saving a task.
var refuseNext = replayStep{"Deliver(refused)", func(v *env) { v.kg.notAccepted = 1 }}

var finishLast = replayStep{"Finish", func(v *env) {
	v.kg.finish(v.kg.lastTask(), kagent.StateCompleted, "done", nil)
}}

var editIssue = replayStep{"EditIssue", func(v *env) {
	v.its.mu.Lock()
	defer v.its.mu.Unlock()
	v.its.issues[101].Description = "Edited instructions."
}}

// takeover releases the writer lock and starts a new process, which takes
// the next epoch. The old process is fenced from then on and never sends
// again; stallSend models a process that is still inside a send.
func takeover(holder string) replayStep {
	return replayStep{"Takeover(" + holder + ")", func(v *env) {
		v.e.Release()
		v.e = v.engineWithTasks(holder, v.stall)
	}}
}

// stallingTasks is the replay's transport. Its next Send stalls after
// MarkIssued commits and before the request leaves the process (GC, a
// paused pod, a slow token read). Like a real transport it honours the
// request's deadline: a stall longer than the time left sends nothing.
// A send that leaves is parked by kagent: its reply times out and kagent
// can save it later, inside its reservation.
type stallingTasks struct {
	*fakeKagent
	clk   *clock
	mu    sync.Mutex
	stall time.Duration
}

func (s *stallingTasks) Send(ctx context.Context, agent kagent.AgentRef, msg kagent.Message) (*kagent.Task, error) {
	s.mu.Lock()
	d := s.stall
	s.stall = 0
	s.mu.Unlock()
	if d == 0 {
		return s.fakeKagent.Send(ctx, agent, msg)
	}
	s.clk.Advance(d)
	if dl, ok := ctx.Deadline(); ok && time.Until(dl) < d {
		return nil, fmt.Errorf("kagent: send: %w", context.DeadlineExceeded)
	}
	s.fakeKagent.mu.Lock()
	s.fakeKagent.lateAccept = true
	s.fakeKagent.mu.Unlock()
	return s.fakeKagent.Send(ctx, agent, msg)
}

// stallSend makes the next send stall d between MarkIssued and the wire.
func stallSend(d time.Duration) replayStep {
	return replayStep{fmt.Sprintf("Stall(+%s)", d), func(v *env) {
		v.stall.mu.Lock()
		defer v.stall.mu.Unlock()
		v.stall.stall = d
	}}
}

func newWriterReplay(t *testing.T, setup func(*testing.T) *env) *env {
	t.Helper()
	v := setup(t)
	reader, err := v.st.DB.Conn(v.ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reader.Close() })
	v.kg.observeSend = func(id string) error {
		var exists bool
		if err := reader.QueryRowContext(v.ctx, `SELECT EXISTS (
			SELECT 1 FROM delivery_attempt WHERE message_id = $1)`, id).Scan(&exists); err != nil {
			return fmt.Errorf("read attempt at send: %w", err)
		}
		if !exists {
			return fmt.Errorf("SendJournaled: %s had no committed delivery_attempt at send", id)
		}
		return nil
	}
	return v
}

func TestWriterModelReplay(t *testing.T) {
	t.Run("send before journal commit", func(t *testing.T) {
		v := newWriterReplay(t, newEnv)
		claimRun(1, "coder").do(v)
		tickAfter(0).do(v)
		sends := v.kg.Sends()
		if len(sends) != 1 {
			t.Fatalf("setup sent %d messages, want one", len(sends))
		}
		first := sends[0]
		v.kg.finish(v.kg.lastTask(), kagent.StateCompleted, "done", nil)
		msg := first.msg
		msg.MessageID += "/late"
		if _, err := v.kg.Send(v.ctx, first.agent, msg); err != nil {
			t.Fatal(err)
		}
		var insertedID string
		err := v.st.DB.QueryRow(`INSERT INTO delivery_attempt
			(run_id, seq, run_attempt, work_item_epoch, decision_id, kind, message_id,
			 kagent_namespace, kagent_agent, state, writer_epoch)
			SELECT run_id, seq+1, run_attempt, work_item_epoch, decision_id, kind, $1,
			       kagent_namespace, kagent_agent, state, writer_epoch
			FROM delivery_attempt WHERE message_id = $2 RETURNING message_id`, msg.MessageID, first.msg.MessageID).Scan(&insertedID)
		if err != nil {
			t.Fatal(err)
		}
		if insertedID != msg.MessageID {
			t.Fatalf("journaled %q, want %q", insertedID, msg.MessageID)
		}
		if err := v.writerInvariants(); err == nil || !strings.HasPrefix(err.Error(), "SendJournaled: "+msg.MessageID+" ") {
			t.Fatalf("send journaled late: %v, want SendJournaled for %s", err, msg.MessageID)
		}
	})
	traces := []struct {
		name     string
		steps    []replayStep
		recorded bool
		// executions and sends are the kagent tasks and calls the trace
		// must end with.
		executions, sends int
	}{{
		// Broken protocol close_on_timeout: a lost reply closed the attempt
		// and permitted a replacement. The engine reconciles by message ID.
		name: "lost reply across a takeover",
		steps: []replayStep{
			claimRun(1, "coder"), loseReply, tickAfter(0),
			takeover("connector-b"), tickAfter(16 * time.Second), tickAfter(16 * time.Second),
			finishLast, tickAfter(5 * time.Second),
		},
		executions: 1, sends: 1,
	}, {
		// A delayed save that kagent takes inside its reservation is adopted
		// by the read-only lookup, never replaced.
		name: "delayed save adopted by the lookup",
		steps: []replayStep{
			claimRun(1, "coder"), delaySave, tickAfter(0),
			tickAfter(16 * time.Second), tickAfter(60 * time.Second),
			deliver, tickAfter(16 * time.Second), tickAfter(16 * time.Second),
		},
		executions: 1, sends: 1,
	}, {
		// Broken protocol expiry_without_scan: kagent saves the delayed send
		// inside its reservation, but no lookup sees the task before the
		// clock crosses TaskLease (5 min). The lease cancellation must scan
		// for the message and adopt the task; closing the attempt as
		// not_started would leave the task running.
		name: "delayed save reconciled by the lease cancellation",
		steps: seq(
			claimRun(1, "coder"), delaySave, tickAfter(0),
			tickAfter(16*time.Second), tickAfter(60*time.Second),
			deliver, listDown, ticks(3, 60*time.Second),
			listBack, tickAfter(60*time.Second), leaseReconciled,
			ticks(2, 30*time.Second),
		),
		executions: 1, sends: 1,
	}, {
		// Broken protocol no_cancel_fence: a reassignment while the first
		// send is in flight waits for the superseded turn to stop. The
		// cancellation adopts the late task after the dispatch window,
		// cancels it, and only then does run 2 send.
		name: "reassignment while the first send is in flight",
		steps: seq(
			claimRun(1, "coder"), delaySave, tickAfter(0),
			claimRun(2, "coder-b"), tickAfter(5*time.Second),
			deliver, ticks(10, 30*time.Second),
		),
		executions: 2, sends: 2,
	}, {
		// Broken protocol rerender_retry: a refused send retransmits the
		// recorded bytes after the issue changes.
		recorded: true,
		name:     "refused send retransmits recorded bytes after an edit",
		steps: []replayStep{
			claimRun(1, "coder"), refuseNext, tickAfter(0),
			editIssue, takeover("connector-b"), tickAfter(16 * time.Second),
		},
		executions: 1, sends: 2,
	}, {
		// Broken protocol late_send: the first send stalls 100 s after its
		// commit. Without a send deadline it reaches kagent at sent_at +
		// 100 s and kagent can save it until sent_at + 220 s. The
		// reassignment closes run 1 as not_started at sent_at + 210 s
		// (DispatchWindow), and the late save would start a second writer.
		// With the deadline the stalled call sends nothing.
		name: "send stalled past its deadline after the commit",
		steps: seq(
			claimRun(1, "coder"), stallSend(100*time.Second), tickAfter(0),
			claimRun(2, "coder-b"), tickAfter(5*time.Second), tickAfter(105*time.Second),
			deliver, ticks(3, 30*time.Second),
		),
		executions: 1, sends: 1,
	}, {
		// A stall shorter than the send deadline still sends, and the
		// parked message is adopted when kagent saves it.
		name: "send stalled inside its deadline",
		steps: seq(
			claimRun(1, "coder"), stallSend(40*time.Second), tickAfter(0),
			tickAfter(16*time.Second), deliver, ticks(2, 16*time.Second),
		),
		executions: 1, sends: 1,
	}}
	for _, tr := range traces {
		t.Run(tr.name, func(t *testing.T) {
			setup := newEnv
			if tr.recorded {
				setup = provenanceEnv
			}
			v := newWriterReplay(t, setup)
			v.stall = &stallingTasks{fakeKagent: v.kg, clk: v.clk}
			v.e.Release()
			v.e = v.engineWithTasks("connector-a", v.stall)
			for i, s := range tr.steps {
				s.do(v)
				if err := v.writerInvariants(); err != nil {
					t.Fatalf("after step %d %s: %v", i+1, s.action, err)
				}
			}
			if got, sends := v.kg.Executions(), len(v.kg.Sends()); got != tr.executions || sends != tr.sends {
				t.Fatalf("executions = %d, sends = %d; want %d and %d", got, sends, tr.executions, tr.sends)
			}
			if tr.recorded {
				// Change only the context on both sends, preserving the recorded payload.
				original := v.kg.Sends()
				for i := range v.kg.sends {
					v.kg.sends[i].msg.ContextID = "wrong context"
				}
				if err := v.writerInvariants(); err == nil || !strings.HasPrefix(err.Error(), "RetransmitSameBytes:") {
					t.Fatalf("identical wrong contexts: %v, want RetransmitSameBytes", err)
				}

				// Restore the contexts before testing the payload independently.
				copy(v.kg.sends, original)
				for i := range v.kg.sends {
					v.kg.sends[i].msg.Parts = []kagent.Part{{Text: "wrong payload"}}
				}
				if err := v.writerInvariants(); err == nil || !strings.HasPrefix(err.Error(), "RetransmitSameBytes:") {
					t.Fatalf("identical corrupted sends: %v, want RetransmitSameBytes", err)
				}
			}
		})
	}
}

// The checker is not vacuous: two turns kagent started outside the engine
// break OneActiveWriter, and an unrecorded send breaks SendJournaled.
func TestWriterInvariantsDetectViolations(t *testing.T) {
	v := newEnv(t)
	ref := kagent.AgentRef{Namespace: "factory-homelab", Name: "coder"}
	for _, id := range []string{"rogue/1", "rogue/2"} {
		v.kg.mu.Lock()
		_, err := v.kg.accept(ref, kagent.Message{MessageID: id, Parts: []kagent.Part{{Text: id}}})
		v.kg.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := v.writerInvariants(); err == nil || !strings.HasPrefix(err.Error(), "OneActiveWriter") {
		t.Fatalf("two running turns: %v, want OneActiveWriter", err)
	}
	if _, err := v.kg.Send(v.ctx, ref, kagent.Message{MessageID: "rogue/3", Parts: []kagent.Part{{Text: "x"}}}); err != nil {
		t.Fatal(err)
	}
	if err := v.writerInvariants(); err == nil || !strings.HasPrefix(err.Error(), "SendJournaled") {
		t.Fatalf("unrecorded send: %v, want SendJournaled", err)
	}
}

func TestWriterFallbackDetectsChangedTrailingPart(t *testing.T) {
	v := newEnv(t)
	claimRun(1, "coder").do(v)
	refuseNext.do(v)
	tickAfter(0).do(v)
	tickAfter(16 * time.Second).do(v)
	if got := len(v.kg.sends); got != 2 {
		t.Fatalf("got %d sends, want a refusal and retry", got)
	}
	if err := v.writerInvariants(); err != nil {
		t.Fatal(err)
	}

	// Keep the context and first part identical. Only the second part differs.
	for i, trailing := range []string{"original", "changed"} {
		msg := &v.kg.sends[i].msg
		msg.Parts = []kagent.Part{msg.Parts[0], {Text: trailing}}
	}
	if err := v.writerInvariants(); err == nil || !strings.HasPrefix(err.Error(), "RetransmitSameBytes:") {
		t.Fatalf("changed trailing part: %v, want RetransmitSameBytes", err)
	}
}

// writerInvariants checks the model's invariants on the store and fake kagent.
func (v *env) writerInvariants() error {
	v.t.Helper()
	type row struct{ state, contextID, prompt string }
	attempts := map[string]row{}
	rows, err := v.st.DB.Query(`SELECT message_id, state, coalesce(context_id, ''), coalesce(rendered_prompt, '') FROM delivery_attempt`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var a row
		if err := rows.Scan(&id, &a.state, &a.contextID, &a.prompt); err != nil {
			return err
		}
		attempts[id] = a
	}
	if err := rows.Err(); err != nil {
		return err
	}

	k := v.kg
	k.mu.Lock()
	defer k.mu.Unlock()

	if k.sendObservationErr != nil {
		return k.sendObservationErr
	}

	// SendJournaled and RetransmitSameBytes.
	first := map[string]kagent.Message{}
	for _, s := range k.sends {
		id := s.msg.MessageID
		a, ok := attempts[id]
		if !ok {
			return fmt.Errorf("SendJournaled: send %s has no delivery_attempt row", id)
		}
		if v.cfg.Bindings[0].Runtime != nil {
			contextID := a.contextID
			if contextID == "" {
				// Before acceptance the fake session is keyed by message ID and prompt revision.
				contextID = fmt.Sprintf("ctx-%x", sha256.Sum256([]byte(id+"\x00current")))
			}
			if a.prompt == "" || contextID != s.msg.ContextID || !reflect.DeepEqual(s.msg.Parts, []kagent.Part{{Text: a.prompt}}) {
				return fmt.Errorf("RetransmitSameBytes: send %s differs from the recorded attempt", id)
			}
			continue
		}
		if f, ok := first[id]; ok {
			if f.ContextID != s.msg.ContextID || !reflect.DeepEqual(f.Parts, s.msg.Parts) {
				return fmt.Errorf("RetransmitSameBytes: send %s changed its context or text", id)
			}
			continue
		}
		first[id] = s.msg
	}

	// OneActiveWriter and ClosedMeansStopped.
	active := 0
	for _, id := range k.order {
		tk := k.tasks[id]
		if tk.gone || kagent.Quiescent(tk.task.Status.State) {
			continue
		}
		active++
		msg := tk.task.History[0].MessageID
		if a, ok := attempts[msg]; ok && closedAttempt(a.state) {
			return fmt.Errorf("ClosedMeansStopped: attempt %s is %s but task %s runs", msg, a.state, id)
		}
	}
	if active > 1 {
		return fmt.Errorf("OneActiveWriter: %d non-quiescent tasks", active)
	}
	if p := k.pending; p != nil && k.now().Sub(k.pendingAt) < reservation {
		if a, ok := attempts[p.msg.MessageID]; ok && closedAttempt(a.state) {
			return fmt.Errorf("ClosedMeansStopped: attempt %s is %s but kagent can still save it", p.msg.MessageID, a.state)
		}
	}
	return nil
}

func closedAttempt(state string) bool {
	return state == store.AttemptCompleted || state == store.AttemptFailed || state == store.AttemptCanceled
}

// sent_at is the clock at the MarkIssued commit, not at the start of issue:
// a slow provenance read must not shorten the dispatch window.
func TestWriterSentAtIsTheIssueCommit(t *testing.T) {
	v := provenanceEnv(t)
	stalled := false
	v.kg.onPromptRead = func() {
		if !stalled {
			stalled = true
			v.clk.Advance(100 * time.Second)
		}
	}
	v.its.add(1, "coder", 101, "HL-7", "Fix it.")
	start := v.clk.Now()
	v.tick(v.e)
	if !stalled || len(v.kg.Sends()) != 1 {
		t.Fatalf("stalled = %v, sends = %d; want one send after the stall", stalled, len(v.kg.Sends()))
	}
	var sentAt time.Time
	if err := v.st.DB.QueryRow(`SELECT sent_at FROM delivery_attempt`).Scan(&sentAt); err != nil {
		t.Fatal(err)
	}
	if want := start.Add(100 * time.Second); !sentAt.Equal(want) {
		t.Fatalf("sent_at = %s, want %s (the clock at MarkIssued)", sentAt, want)
	}
}

// Replay the capacity_epochs handover using the database clock that timestamps
// writer epochs. The older connector acquires the writer without declaring pools.
func TestWeeklyCapacityHandoverReplay(t *testing.T) {
	v := newEnv(t)
	v.e.Release()
	v.cfg.Bindings[0].ItsaplanProject = "HOME"
	v.e = v.engine("declaring-writer")
	var start time.Time
	if err := v.st.DB.QueryRowContext(v.ctx, "SELECT clock_timestamp()").Scan(&start); err != nil {
		t.Fatal(err)
	}
	v.e.Release()
	deadline := time.Now().Add(5 * time.Second)
	for {
		w, err := v.st.TryAcquireWriter(v.ctx, "older-writer")
		if err != nil {
			t.Fatal(err)
		}
		if w != nil {
			w.Release()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("older writer did not acquire the lock")
		}
		time.Sleep(20 * time.Millisecond)
	}
	v.e = v.engine("newer-writer")

	// The prior week starts before the undeclared epoch. The next full
	// week sees only the newer writer's three declared slots.
	m, err := v.st.DeliveryMetrics(v.ctx, store.DeliveryMetricsQuery{
		Project: "HOME", Now: start.Add(14 * 24 * time.Hour),
		CoderPools: map[string]int{"coder": 2, "coder-b": 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if w := m.Windows[1]; w.Busy != nil || w.Sent != nil || w.Idle != nil || w.OverCapacity != nil || w.Held != nil {
		t.Fatalf("week spanning undeclared writer = %+v", w)
	}
	if w := m.Windows[0]; w.Idle == nil || *w.Idle != 3*7*24 {
		t.Fatalf("week after declaration = %+v, want 504 idle slot hours", w)
	}
}
