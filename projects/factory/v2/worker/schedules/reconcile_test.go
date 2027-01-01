package schedules_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
)

type fakeScheduleHandle struct {
	id      string
	store   map[string]client.ScheduleOptions
	updated int
}

func (h *fakeScheduleHandle) Describe(_ context.Context) (*client.ScheduleDescription, error) {
	opts, ok := h.store[h.id]
	if !ok {
		return nil, serviceerror.NewNotFound("schedule not found")
	}
	return &client.ScheduleDescription{
		Schedule: client.Schedule{
			Spec:   &opts.Spec,
			Action: opts.Action,
			State:  &client.ScheduleState{Paused: opts.Paused, Note: opts.Note},
		},
	}, nil
}

func (h *fakeScheduleHandle) Update(_ context.Context, options client.ScheduleUpdateOptions) error {
	desc, err := h.Describe(context.Background())
	if err != nil {
		return err
	}
	upd, err := options.DoUpdate(client.ScheduleUpdateInput{Description: *desc})
	if err != nil {
		return err
	}
	cur := h.store[h.id]
	if upd.Schedule.Spec != nil {
		cur.Spec = *upd.Schedule.Spec
	}
	cur.Action = upd.Schedule.Action
	if upd.Schedule.State != nil {
		cur.Paused = upd.Schedule.State.Paused
		cur.Note = upd.Schedule.State.Note
	}
	h.store[h.id] = cur
	h.updated++
	return nil
}

func (h *fakeScheduleHandle) Delete(context.Context) error {
	if _, ok := h.store[h.id]; !ok {
		return serviceerror.NewNotFound("schedule not found")
	}
	delete(h.store, h.id)
	return nil
}

type fakeScheduleClient struct {
	store   map[string]client.ScheduleOptions
	handles map[string]*fakeScheduleHandle
}

func newFakeScheduleClient() *fakeScheduleClient {
	return &fakeScheduleClient{
		store:   map[string]client.ScheduleOptions{},
		handles: map[string]*fakeScheduleHandle{},
	}
}

func (c *fakeScheduleClient) Create(_ context.Context, options client.ScheduleOptions) (schedules.ScheduleHandle, error) {
	c.store[options.ID] = options
	return c.GetHandle(context.Background(), options.ID), nil
}

func (c *fakeScheduleClient) GetHandle(_ context.Context, scheduleID string) schedules.ScheduleHandle {
	if h, ok := c.handles[scheduleID]; ok {
		return h
	}
	h := &fakeScheduleHandle{id: scheduleID, store: c.store}
	c.handles[scheduleID] = h
	return h
}

func TestReconcileSchedulesDeletesRetiredPasses(t *testing.T) {
	const retired = "factory-schedule-triage"
	if _, ok := schedules.LookupPass("triage"); ok {
		t.Fatal("triage is in the catalog")
	}
	sc := newFakeScheduleClient()
	sc.store[retired] = client.ScheduleOptions{ID: retired}
	for _, name := range []string{"delivery-health", "storyboard-narrative"} {
		id := "factory-schedule-" + name
		sc.store[id] = client.ScheduleOptions{ID: id}
	}
	sc.store["another-schedule"] = client.ScheduleOptions{ID: "another-schedule"}
	for i, want := range [][]string{{"triage", "delivery-health", "storyboard-narrative"}, nil} {
		res, err := schedules.ReconcileSchedules(t.Context(), sc, schedules.ReconcileSchedulesOptions{Namespace: roles.NamespaceFactory})
		if err != nil || !slices.Equal(res.Retired, want) {
			t.Fatalf("reconcile %d = %+v, %v, want retired %v", i, res, err, want)
		}
		if _, ok := sc.store[retired]; ok {
			t.Fatal("the retired schedule is still there")
		}
	}
	if len(sc.store) != len(schedules.PassesForNamespace(roles.NamespaceFactory))+1 {
		t.Fatalf("%d schedules, want each pass and the schedule of another owner", len(sc.store))
	}

	// The other namespace does not own the schedule.
	sc.store[retired] = client.ScheduleOptions{ID: retired}
	res, err := schedules.ReconcileSchedules(t.Context(), sc, schedules.ReconcileSchedulesOptions{Namespace: roles.NamespaceFactoryIntsec})
	if err != nil || len(res.Retired) != 0 {
		t.Fatalf("intsec reconcile = %+v, %v", res, err)
	}
}

// Each worker that starts reconciles the schedules, so a rollout comes after
// each pause.
func TestReconcileSchedulesKeepsPauseOfPerson(t *testing.T) {
	ctx := context.Background()
	sc := newFakeScheduleClient()
	pass, _ := schedules.LookupPass(schedules.PassDeliveryHealth)
	reconcile := func(paused bool, kept ...string) client.ScheduleOptions {
		t.Helper()
		res, err := schedules.ReconcileSchedules(ctx, sc, schedules.ReconcileSchedulesOptions{
			Namespace: roles.NamespaceFactory,
			Paused:    paused,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(res.PausedByPerson, kept) {
			t.Errorf("the rollout reports the pauses %v of a person, want %v", res.PausedByPerson, kept)
		}
		return sc.store[pass.ScheduleID()]
	}
	toggle := func(paused bool, note string) {
		got := sc.store[pass.ScheduleID()]
		got.Paused, got.Note = paused, note
		sc.store[pass.ScheduleID()] = got
	}

	reconcile(false)
	toggle(true, "too many tickets")
	if got := reconcile(false, pass.Name); !got.Paused || got.Note != "too many tickets" {
		t.Errorf("after a rollout paused=%v note=%q, want the pause of the person", got.Paused, got.Note)
	}
	toggle(false, "resumed")
	if got := reconcile(false); got.Paused {
		t.Error("a rollout paused a schedule that a person resumed")
	}
	if got := reconcile(true); !got.Paused {
		t.Error("the chart did not pause the schedule")
	}
	if got := reconcile(false); got.Paused {
		t.Error("the chart did not resume the schedule that it paused")
	}
}

// A schedule starts no run during another one, so each run needs an end.
func TestScheduledRunsHaveLimit(t *testing.T) {
	for _, ns := range []string{roles.NamespaceFactory, roles.NamespaceFactoryIntsec} {
		sc := newFakeScheduleClient()
		if _, err := schedules.ReconcileSchedules(context.Background(), sc, schedules.ReconcileSchedulesOptions{Namespace: ns}); err != nil {
			t.Fatal(err)
		}
		for _, pass := range schedules.PassesForNamespace(ns) {
			got := sc.store[pass.ScheduleID()].Action.(*client.ScheduleWorkflowAction).WorkflowRunTimeout
			want := 72 * time.Hour
			if pass.Mode == schedules.PassModeControlPlane {
				want = time.Hour
			}
			if got != want {
				t.Errorf("%s: a run ends after %v, want %v", pass.Name, got, want)
			}
		}
	}
}

func TestReconcileSchedulesIdempotentUpsertAndNamespaceIsolation(t *testing.T) {
	sc := newFakeScheduleClient()

	// First reconcile in factory namespace creates all factory schedules.
	wantFactory := len(schedules.PassesForNamespace(roles.NamespaceFactory))
	res1, err := schedules.ReconcileSchedules(context.Background(), sc, schedules.ReconcileSchedulesOptions{
		Namespace: roles.NamespaceFactory,
	})
	if err != nil {
		t.Fatalf("ReconcileSchedules(factory create): %v", err)
	}
	if res1.Created != wantFactory || res1.Updated != 0 {
		t.Fatalf("first reconcile = %+v, want created=%d updated=0", res1, wantFactory)
	}

	// Second reconcile updates idempotently and propagates Paused=true.
	res2, err := schedules.ReconcileSchedules(context.Background(), sc, schedules.ReconcileSchedulesOptions{
		Namespace: roles.NamespaceFactory,
		Paused:    true,
	})
	if err != nil {
		t.Fatalf("ReconcileSchedules(factory update): %v", err)
	}
	if res2.Created != 0 || res2.Updated != wantFactory {
		t.Fatalf("second reconcile = %+v, want created=0 updated=%d", res2, wantFactory)
	}
	for id, opt := range sc.store {
		if !opt.Paused {
			t.Errorf("schedule %q expected Paused=true after update", id)
		}
	}

	// Reconciling INTSEC passes inside factory namespace MUST fail closed!
	intsecPasses := schedules.PassesForNamespace(roles.NamespaceFactoryIntsec)
	if _, err := schedules.ReconcileSchedules(context.Background(), sc, schedules.ReconcileSchedulesOptions{
		Namespace: roles.NamespaceFactory,
		Passes:    intsecPasses,
	}); err == nil {
		t.Fatal("expected cross-namespace ReconcileSchedules to fail")
	}

	// Reconciling INTSEC passes inside factory-intsec namespace succeeds.
	scIntsec := newFakeScheduleClient()
	resIntsec, err := schedules.ReconcileSchedules(context.Background(), scIntsec, schedules.ReconcileSchedulesOptions{
		Namespace: roles.NamespaceFactoryIntsec,
	})
	if err != nil {
		t.Fatalf("ReconcileSchedules(factory-intsec): %v", err)
	}
	if resIntsec.Created != len(intsecPasses) {
		t.Fatalf("intsec created = %d, want %d", resIntsec.Created, len(intsecPasses))
	}
}

type fakeControlPlaneDeps struct{}

func (fakeControlPlaneDeps) ReconcileGitHub(_ context.Context, _, _ string) (schedules.ControlPlanePassResult, error) {
	return schedules.ControlPlanePassResult{ItemsProcessed: 3}, nil
}

func (fakeControlPlaneDeps) ReconcileItsaplan(_ context.Context, _, _ string) (schedules.ControlPlanePassResult, error) {
	return schedules.ControlPlanePassResult{ItemsProcessed: 5}, nil
}

func (fakeControlPlaneDeps) RunTLAChecks(_ context.Context, _ string) (schedules.ControlPlanePassResult, error) {
	return schedules.ControlPlanePassResult{ItemsProcessed: 7}, nil
}

func (fakeControlPlaneDeps) SyncSemgrepFindings(_ context.Context, _ string) (schedules.ControlPlanePassResult, error) {
	return schedules.ControlPlanePassResult{ItemsProcessed: 2, ItemsCreated: 1}, nil
}

func TestPassActivitiesDispatchAndIntsecRejection(t *testing.T) {
	deps := fakeControlPlaneDeps{}
	acts := &schedules.PassActivities{
		GitHubReconciler:   deps,
		ItsaplanReconciler: deps,
		TLAChecker:         deps,
		SemgrepSyncer:      deps,
	}

	for _, name := range []string{
		schedules.PassGitHubReconcile,
		schedules.PassItsaplanReconcile,
		schedules.PassTLAChecks,
		schedules.PassSemgrepSync,
	} {
		out, err := acts.ExecuteControlPlanePass(context.Background(), schedules.ControlPlanePassInput{
			PassName: name,
			Bucket:   "2026-12-15T12:00Z",
		})
		if err != nil {
			t.Fatalf("ExecuteControlPlanePass(%s): %v", name, err)
		}
		if out.Status != "completed" || out.PassName != name {
			t.Fatalf("ExecuteControlPlanePass(%s) = %+v", name, out)
		}
	}

	// Non-control-plane pass rejected by ExecuteControlPlanePass.
	if _, err := acts.ExecuteControlPlanePass(context.Background(), schedules.ControlPlanePassInput{
		PassName: schedules.PassFable,
		Bucket:   "b",
	}); err == nil {
		t.Fatal("expected ExecuteControlPlanePass to reject agent pass")
	}

	// INTSEC passes MUST be rejected by non-INTSEC PrepareAgentPass.
	if _, err := acts.PrepareAgentPass(context.Background(), schedules.PrepareAgentPassInput{
		PassName: schedules.PassIntsecTriage,
		Bucket:   "b",
		TurnID:   "t1",
	}); err == nil {
		t.Fatal("expected PrepareAgentPass to reject intsec-triage")
	}

	// Non-INTSEC agent pass prepares defaults cleanly.
	prep, err := acts.PrepareAgentPass(context.Background(), schedules.PrepareAgentPassInput{
		PassName: schedules.PassFable,
		Bucket:   "b",
		TurnID:   "t2",
	})
	if err != nil || prep.Action != "run" || prep.Atespace != schedules.AtespaceFable {
		t.Fatalf("PrepareAgentPass(fable) = (%+v, %v)", prep, err)
	}
}

func TestManagedPerPassPause(t *testing.T) {
	sc := newFakeScheduleClient()
	opts := schedules.ReconcileSchedulesOptions{Namespace: roles.NamespaceFactory, PausedPasses: []string{"itsaplan-reconcile"}}
	for i := range 2 {
		res, err := schedules.ReconcileSchedules(t.Context(), sc, opts)
		if err != nil || len(res.PausedByPerson) != 0 {
			t.Fatalf("%+v %v", res, err)
		}
		for _, p := range schedules.PassesForNamespace(roles.NamespaceFactory) {
			got := sc.store[p.ScheduleID()]
			if got.Paused != (p.DefaultPaused || i == 0 && p.Name == "itsaplan-reconcile") || p.DefaultPaused && !strings.Contains(got.Note, p.PauseReason) {
				t.Errorf("%s paused=%v note=%s", p.Name, got.Paused, got.Note)
			}
		}
		opts.PausedPasses = nil
	}
}
