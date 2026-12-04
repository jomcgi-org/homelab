package dispatch_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/dispatch"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

type fakeClaims struct {
	mu     sync.Mutex
	claims map[string]bool
	err    error
	reads  int
}

func (f *fakeClaims) Claims(context.Context) (map[string]bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	out := map[string]bool{}
	for k, v := range f.claims {
		out[k] = v
	}
	return out, f.err
}

func newAutoAttestEnv(t *testing.T, claims *fakeClaims) *env {
	t.Helper()
	v := newEnv(t)
	v.cfg.AutoAttest = &dispatch.AutoAttest{Claims: claims, Tries: 2, Interval: time.Minute}
	v.e.Release()
	v.e = v.engine("auto-attest")
	return v
}

// lifecycleHold dispatches the first turn, then makes its session read
// DELETING, which raises the sticky lifecycle hold.
func (v *env) lifecycleHold() (*store.Attempt, *store.Recovery) {
	v.t.Helper()
	v.dispatchReconciliationInitial()
	a := v.latest(1)
	v.kg.sessions[a.ContextID].State = kagent.RuntimeDeleting
	v.tickReconciliation(2, time.Minute)
	h := v.currentRecovery()
	if h.Reason != "session lifecycle requires fencing" || h.State != "pending" {
		v.t.Fatalf("no pending lifecycle hold: %+v", h)
	}
	return a, h
}

func (v *env) attested(id int64) *store.Recovery {
	v.t.Helper()
	holds, err := v.st.InspectRecoveries(v.ctx, v.work(101).IssueKey)
	v.requireReconciliationSetup(err)
	for _, h := range holds {
		if h.ID == id {
			return h
		}
	}
	v.t.Fatalf("hold %d not found", id)
	return nil
}

func (v *env) attestOutcome(outcome string) float64 {
	return testutil.ToFloat64(v.m.AutoAttest.WithLabelValues(outcome))
}

func TestAutoAttestRetriesADeletedSession(t *testing.T) {
	v := newAutoAttestEnv(t, &fakeClaims{err: errors.New("no claim reader needed")})
	a, h := v.lifecycleHold()
	v.kg.expire(a.ContextID)
	v.tickReconciliation(3, v.cfg.DispatchWindow)
	got := v.attested(h.ID)
	if got.State != "consumed" || got.Action != "retry" || got.By != "connector:auto-attest" ||
		!strings.Contains(got.Evidence, "not found (deleted)") {
		t.Fatalf("deleted session not auto-attested: %+v", got)
	}
	next := v.latest(1)
	if next.ID == a.ID || next.ContextID == a.ContextID || v.work(101).EngineeringRetries != 1 || v.attestOutcome("attested") != 1 {
		t.Fatalf("retry did not open a fresh session: attempt=%+v work=%+v", next, v.work(101))
	}
}

// An idle session is not proof (a crashed actor hidden by a revert may
// still run): the connector asks kagent to delete it and attests only after
// kagent reports it deleted.
func TestAutoAttestDeletesAnIdleSessionThenRetries(t *testing.T) {
	claims := &fakeClaims{}
	v := newAutoAttestEnv(t, claims)
	a, h := v.lifecycleHold()
	v.kg.finish(a.TaskID, kagent.StateCompleted, "done", nil)
	s := v.kg.sessions[a.ContextID]
	s.State, s.Operation = kagent.RuntimeReady, kagent.OperationNone
	v.tickReconciliation(1, v.cfg.DispatchWindow)
	if got := v.attested(h.ID); got.State != "pending" || len(v.kg.Deleted()) != 1 || v.kg.Deleted()[0] != a.ContextID || v.attestOutcome("delete_requested") != 1 {
		t.Fatalf("idle session not deleted first: %+v deleted=%v", got, v.kg.Deleted())
	}
	v.tickReconciliation(3, v.cfg.DispatchWindow)
	got := v.attested(h.ID)
	if got.State != "consumed" || got.By != "connector:auto-attest" || !strings.Contains(got.Evidence, "not found (deleted)") || claims.reads == 0 {
		t.Fatalf("deleted session not auto-attested: %+v reads=%d", got, claims.reads)
	}
	if v.latest(1).ContextID == a.ContextID {
		t.Fatal("retry reused the fenced session")
	}
}

// Safety: a hold stays held, with a capped number of checks, while any
// evidence is unproven.
func TestAutoAttestNeverReleasesUnprovenHolds(t *testing.T) {
	for name, setup := range map[string]func(v *env, c *fakeClaims, a *store.Attempt){
		"claim held": func(v *env, c *fakeClaims, a *store.Attempt) {
			v.kg.finish(a.TaskID, kagent.StateCompleted, "done", nil)
			s := v.kg.sessions[a.ContextID]
			s.State, s.Operation = kagent.RuntimeReady, kagent.OperationNone
			c.claims = map[string]bool{a.ContextID: true}
		},
		"stale claims": func(v *env, c *fakeClaims, a *store.Attempt) {
			v.kg.finish(a.TaskID, kagent.StateCompleted, "done", nil)
			s := v.kg.sessions[a.ContextID]
			s.State, s.Operation = kagent.RuntimeReady, kagent.OperationNone
			c.err = errors.New("claim query: no sample")
		},
		"task running": func(v *env, c *fakeClaims, a *store.Attempt) {
			s := v.kg.sessions[a.ContextID]
			s.State, s.Operation = kagent.RuntimeReady, kagent.OperationNone
		},
		"still deleting": func(v *env, c *fakeClaims, a *store.Attempt) {},
		"crashed": func(v *env, c *fakeClaims, a *store.Attempt) {
			v.kg.finish(a.TaskID, kagent.StateCompleted, "done", nil)
			v.kg.crash(a.ContextID)
		},
		// A refused delete leaves the actor unproven, as a partitioned one is.
		"delete refused": func(v *env, c *fakeClaims, a *store.Attempt) {
			v.kg.finish(a.TaskID, kagent.StateCompleted, "done", nil)
			s := v.kg.sessions[a.ContextID]
			s.State, s.Operation = kagent.RuntimeReady, kagent.OperationNone
			for range 20 {
				v.kg.deleteErr = append(v.kg.deleteErr, errors.New("rpc error: code = Unavailable desc = no atelet"))
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			claims := &fakeClaims{}
			v := newAutoAttestEnv(t, claims)
			a, h := v.lifecycleHold()
			setup(v, claims, a)
			v.tickReconciliation(8, v.cfg.DispatchWindow)
			if got := v.attested(h.ID); got.State != "pending" || len(v.kg.Sends()) != 1 {
				t.Fatalf("unproven hold released: %+v sends=%d", got, len(v.kg.Sends()))
			}
			if v.attestOutcome("gave_up") != 1 || v.attestOutcome("unproven") < 2 || v.attestOutcome("attested") != 0 {
				t.Fatalf("tries not capped: unproven=%v gave_up=%v", v.attestOutcome("unproven"), v.attestOutcome("gave_up"))
			}
		})
	}
}

// A missing accepted task may still run unseen: only deletion proves it.
func TestAutoAttestNeedsDeletionForAMissingTask(t *testing.T) {
	v := newAutoAttestEnv(t, &fakeClaims{})
	a := v.missingRecovery()
	s := v.kg.sessions[a.ContextID]
	s.State, s.Operation = kagent.RuntimeReady, kagent.OperationNone
	v.tickReconciliation(4, v.cfg.DispatchWindow)
	h := v.currentRecovery()
	if h.Reason != "accepted task missing" || h.State != "pending" || len(v.kg.Sends()) != 1 || len(v.kg.Deleted()) != 0 {
		t.Fatalf("missing task released on an idle session: %+v", h)
	}
	v.e.Release()
	v.e = v.engine("auto-attest-restart")
	v.kg.expire(a.ContextID)
	v.tickReconciliation(3, v.cfg.DispatchWindow)
	if got := v.attested(h.ID); got.State != "consumed" || got.By != "connector:auto-attest" {
		t.Fatalf("deleted session did not release the missing-task hold: %+v", got)
	}
}

// Without the config, every hold waits for an operator, as before.
func TestNoAutoAttestLeavesHoldsToOperators(t *testing.T) {
	v := newEnv(t)
	a, h := v.lifecycleHold()
	v.kg.expire(a.ContextID)
	v.tickReconciliation(4, v.cfg.DispatchWindow)
	if got := v.attested(h.ID); got.State != "pending" || len(v.kg.Sends()) != 1 {
		t.Fatalf("hold released without auto-attest: %+v", got)
	}
}

func TestPendingRecoveryMetrics(t *testing.T) {
	v := newEnv(t)
	v.lifecycleHold()
	if err := v.e.RefreshDispatchMetrics(v.ctx, v.snapshot); err != nil {
		t.Fatal(err)
	}
	if testutil.ToFloat64(v.snapshot.PendingRecoveryHolds) != 1 || testutil.ToFloat64(v.snapshot.OldestRecoveryHold) < 0 {
		t.Fatalf("pending=%v oldest=%v", testutil.ToFloat64(v.snapshot.PendingRecoveryHolds), testutil.ToFloat64(v.snapshot.OldestRecoveryHold))
	}
}

// continuationHold finishes the first turn, crashes its session and asks for
// a continuation: prepareSession holds the unsent continuation (state
// sending) under the sticky lifecycle reason, as on 2026-12-04 when a
// suspend timed out (holds 66 and 67).
func (v *env) continuationHold() (*store.Attempt, *store.Recovery) {
	v.t.Helper()
	v.dispatchReconciliationInitial()
	first := v.latest(1)
	v.kg.finish(first.TaskID, kagent.StateCompleted, "done", nil)
	v.tickReconciliation(1, 5*time.Second)
	v.its.add(2, "coder", 101, "HL-1", "Continue.")
	v.kg.crash(first.ContextID)
	v.tickReconciliation(1, time.Minute)
	h := v.currentRecovery()
	if h.Reason != "session lifecycle requires fencing" || h.State != "pending" {
		v.t.Fatalf("no pending lifecycle hold: %+v", h)
	}
	if len(h.Snapshot.Attempts) != 1 || h.Snapshot.TaskID != "" || h.Snapshot.TargetState != store.AttemptSending {
		v.t.Fatalf("held continuation is not one unsent attempt: %+v", h.Snapshot)
	}
	return first, h
}

// A continuation kagent never accepted is no execution. After the runbook
// healer reverts the crashed session to READY, auto-attest deletes the idle
// session and then retries in a fresh one; no person attests it.
func TestAutoAttestFencesARefusedContinuation(t *testing.T) {
	claims := &fakeClaims{}
	v := newAutoAttestEnv(t, claims)
	a, h := v.continuationHold()
	s := v.kg.sessions[a.ContextID]
	s.State, s.Operation, s.FailureReason = kagent.RuntimeReady, kagent.OperationNone, ""
	v.tickReconciliation(1, v.cfg.DispatchWindow)
	if got := v.attested(h.ID); got.State != "pending" || len(v.kg.Deleted()) != 1 || v.kg.Deleted()[0] != a.ContextID {
		t.Fatalf("idle session of a refused continuation not deleted first: %+v deleted=%v", got, v.kg.Deleted())
	}
	v.tickReconciliation(3, v.cfg.DispatchWindow)
	got := v.attested(h.ID)
	if got.State != "consumed" || got.By != "connector:auto-attest" || !strings.Contains(got.Evidence, "not found (deleted)") {
		t.Fatalf("refused continuation not auto-attested: %+v", got)
	}
	if next := v.latest(2); next.ContextID == a.ContextID || next.ID == got.Snapshot.AttemptID {
		t.Fatal("retry reused the fenced session")
	}
}

// A send whose outcome is unknown may still be accepted: its idle session is
// never deleted by auto-attest. The changed attempt state replaces the hold
// with fresh evidence, which stays pending.
func TestAutoAttestKeepsAnAmbiguousContinuation(t *testing.T) {
	v := newAutoAttestEnv(t, &fakeClaims{})
	a, h := v.continuationHold()
	if _, err := v.st.DB.Exec(`UPDATE delivery_attempt SET state = 'ambiguous', issues = 1, sent_at = $2 WHERE id = $1`, h.Snapshot.AttemptID, v.clk.Now()); err != nil {
		t.Fatal(err)
	}
	s := v.kg.sessions[a.ContextID]
	s.State, s.Operation, s.FailureReason = kagent.RuntimeReady, kagent.OperationNone, ""
	before := v.attestOutcome("unproven")
	v.tickReconciliation(4, v.cfg.DispatchWindow)
	got := v.currentRecovery()
	if got.State != "pending" || len(got.Snapshot.Attempts) != 1 || got.Snapshot.Attempts[0].State != store.AttemptAmbiguous || len(v.kg.Deleted()) != 0 {
		t.Fatalf("ambiguous continuation fenced on an idle session: %+v deleted=%v", got, v.kg.Deleted())
	}
	// The check ran past the dispatch window and found the evidence unproven.
	if v.attestOutcome("unproven") <= before || v.attestOutcome("delete_requested") != 0 {
		t.Fatalf("ambiguous continuation was not checked: unproven=%v delete_requested=%v", v.attestOutcome("unproven"), v.attestOutcome("delete_requested"))
	}
}
