package store_test

import (
	"context"
	_ "embed"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/planner"
)

//go:embed planner_breaker_test.sql
var plannerBreakerTest string

func TestPlannerBreakerAfterUnqualifiedReservations(t *testing.T) {
	if _, err := open(t).DB.Exec(plannerBreakerTest); err != nil {
		t.Fatal(err)
	}
}

func TestPlannerScheduleSyncKeepsHistoryAndDisablesRemovedSchedules(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	w, err := st.TryAcquireWriter(ctx, "test")
	if err != nil || w == nil {
		t.Fatalf("acquire writer = %v, %v", w, err)
	}
	defer w.Release()
	schedule := planner.Schedule{
		Name: "smoke", Namespace: "homelab:docs", Ceiling: "delegate",
		MinInterval: time.Hour, Cooldown: 24 * time.Hour, PerRun: 1,
		IssueTitle: "Check documentation", Instructions: "Verify the documented claim.",
	}
	if err := w.SyncPlannerSchedules(ctx, []planner.Schedule{schedule}); err != nil {
		t.Fatal(err)
	}
	var admitted bool
	if err := st.DB.QueryRow(`SELECT admit_planner_run('smoke', 'first')`).Scan(&admitted); err != nil || !admitted {
		t.Fatalf("first admission = %v, %v", admitted, err)
	}
	if _, err := st.DB.Exec(`SELECT finish_planner_run('first');
		UPDATE planner_run SET started_at = now() - interval '2 hours' WHERE run_id = 'first'`); err != nil {
		t.Fatal(err)
	}
	if err := w.SyncPlannerSchedules(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.DB.QueryRow(`SELECT admit_planner_run('smoke', 'removed')`).Scan(&admitted); err != nil || admitted {
		t.Fatalf("removed schedule admission = %v, %v", admitted, err)
	}
	schedule.Ceiling = "backlog"
	schedule.PerRun = 2
	if err := w.SyncPlannerSchedules(ctx, []planner.Schedule{schedule}); err != nil {
		t.Fatal(err)
	}
	var recorded bool
	err = st.DB.QueryRow(`SELECT enabled AND low_yield = 1 AND ceiling = 'backlog' AND per_run = 2
		AND min_interval = interval '1 hour' AND cooldown = interval '1 day'
		AND EXISTS (SELECT FROM planner_run WHERE schedule = name AND run_id = 'first' AND finished_at IS NOT NULL)
		FROM planner_schedule WHERE name = 'smoke'`).Scan(&recorded)
	if err != nil || !recorded {
		t.Fatalf("schedule and history restored = %v, %v", recorded, err)
	}
	if err := st.DB.QueryRow(`SELECT admit_planner_run('smoke', 'second')`).Scan(&admitted); err != nil || !admitted {
		t.Fatalf("restored schedule admission = %v, %v", admitted, err)
	}
}

// A schedule with its own caps counts only its own proposals, and the
// schedules without caps keep the shared caps over their own proposals.
func TestPlannerScheduleCapsAreIndependent(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	w, err := st.TryAcquireWriter(ctx, "test")
	if err != nil || w == nil {
		t.Fatalf("acquire writer = %v, %v", w, err)
	}
	defer w.Release()
	base := planner.Schedule{
		Ceiling: "delegate", MinInterval: time.Hour, Cooldown: 24 * time.Hour, PerRun: 4,
		IssueTitle: "t", Instructions: "i",
	}
	pilot, metrics := base, base
	pilot.Name, pilot.Namespace = "pilot", "homelab:code"
	metrics.Name, metrics.Namespace = "metrics", "homelab:metrics"
	metrics.MaxPerDay, metrics.MaxPerWeek, metrics.MaxDelegatedPerDay = 3, 4, 2
	if err := w.SyncPlannerSchedules(ctx, []planner.Schedule{pilot, metrics}); err != nil {
		t.Fatal(err)
	}
	exec := func(q string) {
		t.Helper()
		if _, err := st.DB.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	reserve := func(run, fp, fix string, want any) {
		t.Helper()
		var got *string
		if err := st.DB.QueryRow(`SELECT reserve_planner_proposal($1, $2, $3)`, run, fp, fix).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if (got == nil) != (want == nil) || (got != nil && *got != want) {
			t.Fatalf("reserve %s %s = %v, want %v", run, fp, got, want)
		}
	}
	exec(`INSERT INTO planner_run(run_id, schedule) VALUES ('p1', 'pilot'), ('m1', 'metrics')`)
	reserve("m1", "homelab:metrics:a:x", "agent", "delegate")
	reserve("m1", "homelab:metrics:b:x", "agent", "delegate")
	reserve("m1", "homelab:metrics:c:x", "agent", nil) // own delegated cap 2
	reserve("m1", "homelab:metrics:d:x", "human", "joe")
	reserve("m1", "homelab:metrics:e:x", "human", nil) // own daily cap 3
	// The shared caps ignore the capped schedule's three proposals today.
	reserve("p1", "homelab:code:x:x", "agent", "delegate")
	reserve("p1", "homelab:code:y:x", "agent", "delegate")
	reserve("p1", "homelab:code:z:x", "agent", nil) // shared delegated cap 2
	// Three days later only the weekly cap of 4 still counts.
	exec(`UPDATE planner_proposal SET reserved_at = now() - interval '3 days' WHERE run_id = 'm1';
		UPDATE planner_run SET finished_at = now() WHERE run_id = 'm1';
		INSERT INTO planner_run(run_id, schedule) VALUES ('m2', 'metrics')`)
	reserve("m2", "homelab:metrics:f:x", "human", "joe")
	reserve("m2", "homelab:metrics:g:x", "human", nil) // own weekly cap 4
	var dropped int
	if err := st.DB.QueryRow(`SELECT sum(dropped) FROM planner_run`).Scan(&dropped); err != nil || dropped != 4 {
		t.Fatalf("dropped = %d, %v", dropped, err)
	}
	// Removing the caps returns the schedule to the shared caps.
	metrics.MaxPerDay, metrics.MaxPerWeek, metrics.MaxDelegatedPerDay = 0, 0, 0
	if err := w.SyncPlannerSchedules(ctx, []planner.Schedule{pilot, metrics}); err != nil {
		t.Fatal(err)
	}
	var unset bool
	if err := st.DB.QueryRow(`SELECT max_per_day IS NULL AND max_per_week IS NULL AND max_delegated_per_day IS NULL
		FROM planner_schedule WHERE name = 'metrics'`).Scan(&unset); err != nil || !unset {
		t.Fatalf("caps unset = %v, %v", unset, err)
	}
}

func TestDeliveryMetricsResyncPreservesDecayOverride(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	w, err := st.TryAcquireWriter(ctx, "test")
	if err != nil || w == nil {
		t.Fatalf("acquire writer = %v, %v", w, err)
	}
	defer w.Release()
	schedule := planner.Schedule{
		Name: "delivery-metrics", Namespace: "homelab:metrics", Ceiling: "delegate",
		InitialDecay: true,
		MinInterval:  time.Hour, Cooldown: 24 * time.Hour, PerRun: 1,
	}
	if err := w.SyncPlannerSchedules(ctx, []planner.Schedule{schedule}); err != nil {
		t.Fatal(err)
	}
	var decay bool
	if err := st.DB.QueryRow(`SELECT decay_enabled FROM planner_schedule WHERE name = 'delivery-metrics'`).Scan(&decay); err != nil || !decay {
		t.Fatalf("first sync: decay = %v, err = %v", decay, err)
	}
	for _, override := range []bool{true, false} {
		if _, err := st.DB.Exec(`UPDATE planner_schedule SET decay_enabled = $1 WHERE name = 'delivery-metrics'`, override); err != nil {
			t.Fatal(err)
		}
		if err := w.SyncPlannerSchedules(ctx, []planner.Schedule{schedule}); err != nil {
			t.Fatal(err)
		}
		if err := st.DB.QueryRow(`SELECT decay_enabled FROM planner_schedule WHERE name = 'delivery-metrics'`).Scan(&decay); err != nil || decay != override {
			t.Fatalf("after sync: decay = %v, want %v, err = %v", decay, override, err)
		}
	}
}
