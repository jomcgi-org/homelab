package migrations_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
	"github.com/jomcgi/homelab/projects/factory/connector/migrations"
)

// TestBreakerRecoveryMigration applies HOME-1634_planner_breaker_recovery to
// synced schedules whose breakers are open, as on the live connector: decay
// turns on and the streak resets for triage and delivery-metrics only.
func TestBreakerRecoveryMigration(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`
		INSERT INTO planner_schedule(name, namespace, ceiling, min_interval, cooldown, per_run, low_yield, enabled)
		SELECT name, 'homelab:docs', 'delegate', interval '1 hour', interval '1 day', 1, 4, true
		FROM unnest(ARRAY['triage', 'delivery-metrics', 'fable']) AS name;
		DELETE FROM schema_migrations WHERE version = 'HOME-1634_planner_breaker_recovery'`); err != nil {
		t.Fatal(err)
	}
	if err := migrations.Apply(ctx, db); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`SELECT name, decay_enabled, low_yield, planner_breaker_open(planner_schedule) FROM planner_schedule ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	want := map[string]struct {
		decay  bool
		streak int
		open   bool
	}{
		"delivery-metrics": {true, 0, false},
		"fable":            {false, 4, true},
		"triage":           {true, 0, false},
	}
	seen := 0
	for rows.Next() {
		var name string
		var decay, open bool
		var streak int
		if err := rows.Scan(&name, &decay, &streak, &open); err != nil {
			t.Fatal(err)
		}
		if w, ok := want[name]; !ok || w.decay != decay || w.streak != streak || w.open != open {
			t.Errorf("%s: decay %v, streak %d, open %v", name, decay, streak, open)
		}
		seen++
	}
	if err := rows.Err(); err != nil || seen != len(want) {
		t.Fatalf("schedules = %d, %v", seen, err)
	}
}
