package workflows_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/pressure"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

type treasuryWorld struct {
	env       *testsuite.TestWorkflowEnvironment
	in        workflows.TreasuryInput
	snapshot  author.TreasurySnapshot
	moves     []author.TreasuryTransferInput
	reads     int
	failReads int
}

func newTreasury(t *testing.T, free, perf uint64) *treasuryWorld {
	var suite testsuite.WorkflowTestSuite
	w := &treasuryWorld{
		env: suite.NewTestWorkflowEnvironment(), in: workflows.TreasuryInput{Binding: "homelab", Project: "HOME", BudgetEnabled: true},
		snapshot: author.TreasurySnapshot{FactoryPool: author.BudgetBalance{AvailableUnits: free}, PerfPoolAvailable: perf, Quota: map[string]author.QuotaPressure{"codex": {}}},
	}
	w.env.RegisterActivity(w)
	return w
}

func (w *treasuryWorld) InspectTreasury(context.Context, author.TreasuryInspectInput) (author.TreasurySnapshot, error) {
	w.reads++
	if w.failReads > 0 {
		w.failReads--
		return author.TreasurySnapshot{}, errors.New("meter unavailable")
	}
	return w.snapshot, nil
}

func (w *treasuryWorld) TransferTreasuryPool(_ context.Context, in author.TreasuryTransferInput) error {
	w.moves = append(w.moves, in)
	from, to := &w.snapshot.FactoryPool.AvailableUnits, &w.snapshot.PerfPoolAvailable
	if in.ToKey == author.PoolKey {
		from, to = to, from
	}
	if *from < in.AmountUnits {
		return errors.New("overspent")
	}
	*from -= in.AmountUnits
	*to += in.AmountUnits
	return nil
}

func (w *treasuryWorld) run(t *testing.T, d time.Duration) {
	w.env.RegisterDelayedCallback(func() { w.env.SignalWorkflow(workflows.SignalTreasuryStop, struct{}{}) }, d)
	w.env.ExecuteWorkflow(workflows.TreasuryWorkflow, w.in)
	if err := w.env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
}

func (w *treasuryWorld) update(name, id string, in any) *updateAnswer {
	u := &updateAnswer{}
	w.env.UpdateWorkflow(name, id, u, in)
	return u
}

func (w *treasuryWorld) surplus() {
	w.snapshot.Quota["codex"] = author.QuotaPressure{Windows: []author.QuotaWindow{{Name: "week", WindowMinutes: 10080, UsedPercent: 40, ResetsAt: w.env.Now().Add(24 * time.Hour).Format(time.RFC3339)}}}
}

func TestTreasuryRefillAndPressure(t *testing.T) {
	w := newTreasury(t, 50*featUnit, 5*featUnit)
	w.surplus()
	var read, pressure, invalid *updateAnswer
	w.env.RegisterDelayedCallback(func() {
		read = w.update(workflows.UpdateTreasuryQueryPacing, "read", author.TreasuryPacingRequest{Tool: "codex"})
	}, time.Minute)
	w.env.RegisterDelayedCallback(func() {
		pressure = w.update(workflows.UpdateTreasuryClusterPressure, "shed", author.ClusterPressureUpdate{ClusterPressure: author.ClusterPressureShedElastic})
		invalid = w.update(workflows.UpdateTreasuryClusterPressure, "bad", author.ClusterPressureUpdate{ClusterPressure: "unknown"})
	}, 2*time.Minute)
	w.env.RegisterDelayedCallback(func() {
		value, err := w.env.QueryWorkflow(workflows.QueryTreasuryStatus)
		var status author.TreasuryPacingResponse
		if err != nil || value.Get(&status) != nil || status.Pacing.AllowElastic || !status.Pacing.AllowDelivery || status.ClusterPressure != author.ClusterPressureShedElastic {
			t.Errorf("status %+v, %v", status, err)
		}
		w.env.SignalWorkflow(workflows.SignalTreasuryClusterPressure, author.ClusterPressureUpdate{ClusterPressure: author.ClusterPressureNormal})
	}, 3*time.Minute)
	w.run(t, 9*time.Minute)
	if w.reads != 4 || len(w.moves) != 1 || w.moves[0].AmountUnits != 20*featUnit || !w.moves[0].WakePerf || w.moves[0].RequestKey == "" {
		t.Fatalf("%d reads, moves %+v", w.reads, w.moves)
	}
	if read.err != nil || pressure.err != nil || invalid.refused == nil {
		t.Fatalf("read %+v, pressure %+v, invalid %+v", read, pressure, invalid)
	}
	got := read.ack.(author.TreasuryPacingResponse)
	if got.FactoryPool.AvailableUnits != 30*featUnit || got.PerfPoolAvailable != 25*featUnit || !got.Tools["codex"].Surplus {
		t.Fatalf("pacing %+v", got)
	}
}

func TestTreasurySerializesRequests(t *testing.T) {
	w := newTreasury(t, 45*featUnit, 0)
	var answers []*updateAnswer
	w.env.RegisterDelayedCallback(func() {
		for i, key := range []string{"a", "a", "b"} {
			answers = append(answers, w.update(workflows.UpdateTreasuryRequestFunds, fmt.Sprint(i), author.TreasuryFundsRequest{
				Consumer: "perf-orchestrator", Tool: "codex", Units: 10 * featUnit, Priority: "high", IdempotencyKey: key, TargetPool: author.PerfPoolKey,
			}))
		}
	}, time.Second)
	w.run(t, time.Minute)
	if len(w.moves) != 1 || !w.moves[0].WakePerf || w.moves[0].AmountUnits != 10*featUnit {
		t.Fatalf("moves %+v", w.moves)
	}
	for i, u := range answers {
		if u.err != nil || u.refused != nil || u.ack.(author.TreasuryFundsResponse).Approved != (i < 2) {
			t.Fatalf("answer %d = %+v", i, u)
		}
	}
}

func TestTreasuryReclaimsFreeUnits(t *testing.T) {
	for _, tc := range []struct {
		name     string
		pressure author.ClusterPressure
		priority string
		approved bool
		want     uint64
	}{
		{"shortfall", author.ClusterPressureNormal, "medium", true, 5},
		{"shed", author.ClusterPressureShedElastic, "medium", true, 10},
		{"urgent cannot bypass shed delivery", author.ClusterPressureShedDelivery, "urgent", false, 10},
		{"review", author.ClusterPressureShedDelivery, "review", true, 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newTreasury(t, 20*featUnit, 15*featUnit)
			w.in.ClusterPressure = tc.pressure
			var u *updateAnswer
			w.env.RegisterDelayedCallback(func() {
				u = w.update(workflows.UpdateTreasuryRequestFunds, "fund", author.TreasuryFundsRequest{Consumer: "factory", Units: 25 * featUnit, Priority: tc.priority, TargetPool: author.PoolKey, IdempotencyKey: "k"})
			}, time.Second)
			w.run(t, time.Minute)
			if u.err != nil || u.ack.(author.TreasuryFundsResponse).Approved != tc.approved || len(w.moves) != 1 || w.moves[0].AmountUnits != tc.want*featUnit || w.moves[0].ToKey != author.PoolKey || w.moves[0].WakePerf {
				t.Fatalf("answer %+v, moves %+v", u, w.moves)
			}
		})
	}
}

func TestTreasuryCarriesBoundedDecisions(t *testing.T) {
	w := newTreasury(t, 40*featUnit, 0)
	req := author.TreasuryFundsRequest{Consumer: "perf", Tool: "codex", TargetPool: author.PerfPoolKey, Priority: "elastic", Units: 1}
	w.env.RegisterDelayedCallback(func() {
		for i := range 70 {
			req.IdempotencyKey = fmt.Sprint(i)
			w.update(workflows.UpdateTreasuryRequestFunds, req.IdempotencyKey, req)
		}
	}, time.Second)
	w.env.RegisterDelayedCallback(func() {
		w.env.SignalWorkflow(workflows.SignalTreasuryClusterPressure, author.ClusterPressureUpdate{ClusterPressure: author.ClusterPressureShedDelivery})
	}, 30*time.Second)
	w.env.RegisterDelayedCallback(func() { w.env.SetContinueAsNewSuggested(true) }, time.Minute)
	w.env.ExecuteWorkflow(workflows.TreasuryWorkflow, w.in)
	var next *workflow.ContinueAsNewError
	if err := w.env.GetWorkflowError(); !errors.As(err, &next) {
		t.Fatalf("expected ContinueAsNew, got %v", err)
	}
	raw := next.Input.Payloads[0].Data
	var in workflows.TreasuryInput
	if err := json.Unmarshal(raw, &in); err != nil || len(raw) >= 12<<10 || len(in.Decisions) != 64 || in.ClusterPressure != author.ClusterPressureShedDelivery {
		t.Fatalf("%d bytes, %d decisions, pressure %s, %v", len(raw), len(in.Decisions), in.ClusterPressure, err)
	}
	successor := newTreasury(t, 100*featUnit, 0)
	successor.in = in
	var u *updateAnswer
	successor.env.RegisterDelayedCallback(func() { u = successor.update(workflows.UpdateTreasuryRequestFunds, "again", req) }, time.Second)
	successor.run(t, time.Minute)
	if u.ack != in.Decisions[63].Response || len(successor.moves) != 0 {
		t.Fatalf("retry %+v, moves %+v", u, successor.moves)
	}
}

func TestTreasuryProtectsPendingAndSpentUnits(t *testing.T) {
	w := newTreasury(t, 100*featUnit, 0)
	var delivery, elastic *updateAnswer
	w.env.RegisterDelayedCallback(func() {
		// Another feature took $50 after the first inspection. The new $20
		// approval has not reached the meter when the $1 elastic request arrives.
		w.snapshot.FactoryPool.AvailableUnits = 50 * featUnit
		delivery = w.update(workflows.UpdateTreasuryRequestFunds, "delivery", author.TreasuryFundsRequest{
			Consumer: "factory", Units: 20 * featUnit, Priority: "medium", IdempotencyKey: "delivery", TargetPool: author.PoolKey,
		})
		elastic = w.update(workflows.UpdateTreasuryRequestFunds, "perf", author.TreasuryFundsRequest{
			Consumer: "perf", Tool: "codex", Units: featUnit, Priority: "urgent", IdempotencyKey: "perf", TargetPool: author.PerfPoolKey,
		})
	}, time.Second)
	w.run(t, time.Minute)
	if !delivery.ack.(author.TreasuryFundsResponse).Approved || elastic.ack.(author.TreasuryFundsResponse).Approved || len(w.moves) != 0 {
		t.Fatalf("delivery %+v, elastic %+v, moves %+v", delivery, elastic, w.moves)
	}
}

func TestTreasuryRetriesFailedInspectionOncePerDecision(t *testing.T) {
	w := newTreasury(t, 5*featUnit, 30*featUnit)
	req := author.TreasuryFundsRequest{
		Consumer: "factory-orchestrator", TargetPool: author.PoolKey, Priority: "high",
		Units: 20 * featUnit, IdempotencyKey: "escalation-key",
	}
	var answers [3]*updateAnswer
	for i, delay := range []time.Duration{time.Second, 10 * time.Second, 15 * time.Second} {
		w.env.RegisterDelayedCallback(func() {
			if i == 0 {
				w.failReads = 3 // fail the inspection and both activity retries
			}
			answers[i] = w.update(workflows.UpdateTreasuryRequestFunds, fmt.Sprint(i), req)
		}, delay)
	}
	w.run(t, time.Minute)
	if answers[0].err == nil || answers[0].refused != nil {
		t.Fatalf("first request %+v", answers[0])
	}
	for _, u := range answers[1:] {
		if u.err != nil || u.refused != nil || u.ack != (author.TreasuryFundsResponse{Approved: true}) {
			t.Fatalf("retry %+v", u)
		}
	}
	// One initial read, three failed attempts, one recovery reconcile triggered by
	// the failed inspection, one successful retry and no read or transfer when the
	// same decision is requested again.
	if w.reads != 6 || len(w.moves) != 1 || w.moves[0].ToKey != author.PoolKey || w.moves[0].AmountUnits != 15*featUnit {
		t.Fatalf("%d reads, moves %+v", w.reads, w.moves)
	}
}

// Open-run escalations are never blocked by quota reserve or delivery shedding.
func TestTreasuryEscalationUnderReserveAndShedDelivery(t *testing.T) {
	w := newTreasury(t, 5*featUnit, 30*featUnit)
	w.snapshot.Quota["codex"] = author.QuotaPressure{
		Windows: []author.QuotaWindow{{Name: "weekly", UsedPercent: 85, WindowMinutes: 7 * 24 * 60, ResetsAt: w.env.Now().Add(3 * 24 * time.Hour).Format(time.RFC3339)}},
	}
	w.in.ClusterPressure = author.ClusterPressureShedDelivery
	var esc *updateAnswer
	w.env.RegisterDelayedCallback(func() {
		esc = w.update(workflows.UpdateTreasuryRequestFunds, "esc", author.TreasuryFundsRequest{
			Consumer: "factory-orchestrator", TargetPool: author.PoolKey, Priority: "escalation",
			Units: 20 * featUnit, IdempotencyKey: "esc-1",
		})
	}, time.Second)
	w.run(t, time.Minute)
	if esc.err != nil || esc.refused != nil || !esc.ack.(author.TreasuryFundsResponse).Approved {
		t.Fatalf("escalation under reserve: %+v", esc)
	}
}

// Units returned to the factory pool between periodic passes are immediately
// visible to funding requests without waiting for the next reconcile interval.
func TestTreasurySeesReturnedUnitsBetweenPasses(t *testing.T) {
	w := newTreasury(t, 5*featUnit, 0)
	var afterReturn *updateAnswer
	w.env.RegisterDelayedCallback(func() {
		w.snapshot.FactoryPool.AvailableUnits = 100 * featUnit
		afterReturn = w.update(workflows.UpdateTreasuryRequestFunds, "ret", author.TreasuryFundsRequest{
			Consumer: "factory-orchestrator", TargetPool: author.PoolKey, Priority: "medium",
			Units: 20 * featUnit, IdempotencyKey: "ret-1",
		})
	}, 10*time.Second)
	w.run(t, time.Minute)
	if afterReturn.err != nil || afterReturn.refused != nil || !afterReturn.ack.(author.TreasuryFundsResponse).Approved {
		t.Fatalf("request after returned units: %+v", afterReturn)
	}
}

// A failed inspection inside RequestFunds wakes the main loop so QueryPacing
// recovers immediately rather than staying closed until the next 5m interval.
func TestTreasuryRecoversPacingAfterFailedRequestInspection(t *testing.T) {
	w := newTreasury(t, 50*featUnit, 0)
	var failed, pacing *updateAnswer
	w.env.RegisterDelayedCallback(func() {
		w.failReads = 3
		failed = w.update(workflows.UpdateTreasuryRequestFunds, "fail", author.TreasuryFundsRequest{
			Consumer: "factory-orchestrator", TargetPool: author.PoolKey, Priority: "medium",
			Units: 10 * featUnit, IdempotencyKey: "fail-1",
		})
	}, 10*time.Second)
	w.env.RegisterDelayedCallback(func() {
		pacing = w.update(workflows.UpdateTreasuryQueryPacing, "pacing", author.TreasuryPacingRequest{Tool: "codex"})
	}, 30*time.Second)
	w.run(t, time.Minute)
	if failed.err == nil {
		t.Fatalf("expected initial request error, got %+v", failed)
	}
	if pacing.err != nil || pacing.refused != nil || pacing.ack.(author.TreasuryPacingResponse).FactoryPool.AvailableUnits != 50*featUnit {
		t.Fatalf("pacing did not recover before interval: %+v", pacing)
	}
}

func TestTreasuryPacingWaitsForInitialInspection(t *testing.T) {
	w := newTreasury(t, 5*featUnit, 0)
	w.failReads = 1 // the retry is due two seconds after startup
	var u *updateAnswer
	w.env.RegisterDelayedCallback(func() {
		u = w.update(workflows.UpdateTreasuryQueryPacing, "read", author.TreasuryPacingRequest{Tool: "codex"})
	}, time.Second)
	w.run(t, time.Minute)
	if u.err != nil || u.refused != nil || u.ack.(author.TreasuryPacingResponse).FactoryPool.AvailableUnits != 5*featUnit {
		t.Fatalf("pacing %+v", u)
	}
}

func TestTreasuryReconcilesSoonAfterOutage(t *testing.T) {
	for _, interval := range []time.Duration{5 * time.Minute, 10 * time.Second} {
		w := newTreasury(t, 5*featUnit, 0)
		w.in.Interval, w.failReads = interval, 3
		// The last activity attempt fails at six seconds.
		w.run(t, 7*time.Second+min(interval, 30*time.Second))
		if w.reads != 4 {
			t.Fatalf("interval %s: %d reads", interval, w.reads)
		}
	}
}

// Use the real inspection activity. The manual setting can tighten admission
// and must survive a new sample. Resetting it cannot hide live pressure.
func TestTreasuryReadsLivePressureAndHonorsManualFloor(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	w := &treasuryWorld{env: suite.NewTestWorkflowEnvironment(), in: workflows.TreasuryInput{Binding: "homelab", BudgetEnabled: true}}
	p := newPortfolioWorld(t)
	sample := &clusterSample{level: pressure.LevelShedElastic}
	w.env.RegisterActivity(&author.AuthorApplyActivities{Pressure: sample, Quota: p, Meter: p.meter})
	check := func(want pressure.Level, degraded bool) {
		t.Helper()
		value, err := w.env.QueryWorkflow(workflows.QueryTreasuryStatus)
		var r author.TreasuryPacingResponse
		if err != nil || value.Get(&r) != nil || r.ClusterPressure != want || r.LivePressure.Degraded != degraded ||
			r.Pacing.AllowElastic == want.ShedsElastic() || r.Pacing.AllowDelivery == want.ShedsDelivery() {
			t.Errorf("want %s (degraded %t), got %+v, %v", want, degraded, r, err)
		}
	}
	var grant *updateAnswer
	w.env.RegisterDelayedCallback(func() {
		check(pressure.LevelShedElastic, false)
		sample.level = pressure.LevelShedDelivery
		grant = w.update(workflows.UpdateTreasuryRequestFunds, "fund", author.TreasuryFundsRequest{
			Consumer: "factory", Priority: "urgent", TargetPool: author.PoolKey, Units: 1, IdempotencyKey: "fund",
		})
	}, time.Minute)
	w.env.RegisterDelayedCallback(func() {
		check(pressure.LevelShedDelivery, false)
		w.update(workflows.UpdateTreasuryClusterPressure, "floor", author.ClusterPressureUpdate{ClusterPressure: author.ClusterPressureShedElastic})
	}, 2*time.Minute)
	w.env.RegisterDelayedCallback(func() {
		check(pressure.LevelShedDelivery, false)
		sample.err = errors.New("Prometheus unavailable")
	}, 3*time.Minute)
	w.env.RegisterDelayedCallback(func() {
		check(pressure.LevelShedElastic, true)
		sample.level, sample.err = pressure.LevelNormal, nil
		w.update(workflows.UpdateTreasuryClusterPressure, "clear", author.ClusterPressureUpdate{ClusterPressure: author.ClusterPressureNormal})
	}, 8*time.Minute)
	w.env.RegisterDelayedCallback(func() { check(pressure.LevelNormal, false) }, 9*time.Minute)
	w.run(t, 10*time.Minute)
	if grant.err != nil || grant.ack.(author.TreasuryFundsResponse).Reason != "delivery is paused" {
		t.Fatalf("urgent funding under live pressure: %+v", grant)
	}
}

func TestTreasuryLivePressurePausesSurplusRefills(t *testing.T) {
	w := newTreasury(t, 50*featUnit, 5*featUnit)
	w.surplus()
	w.snapshot.LivePressure.Level = pressure.LevelShedElastic
	w.env.RegisterDelayedCallback(func() {
		if len(w.moves) != 0 {
			t.Errorf("refilled under pressure: %+v", w.moves)
		}
		w.snapshot.LivePressure.Level = pressure.LevelNormal
	}, time.Minute)
	w.run(t, 6*time.Minute)
	if len(w.moves) != 1 || w.moves[0].ToKey != author.PerfPoolKey || w.moves[0].AmountUnits != 20*featUnit {
		t.Fatalf("refills after recovery: %+v", w.moves)
	}
}
