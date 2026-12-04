package migrations_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
	"github.com/jomcgi/homelab/projects/factory/connector/migrations"
)

// TestDecayPilotsMigration applies HOME-1176_planner_decay_pilots to synced
// schedules whose breakers are open, as on the live connector where
// HOME-993_planner_decay is already applied: decay turns on for the three
// pilots only, and only delivery-health's streak resets. The template
// database covers a new database, where it applies first and changes nothing.
func TestDecayPilotsMigration(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`
		INSERT INTO planner_schedule(name, namespace, ceiling, min_interval, cooldown, per_run, low_yield, enabled)
		SELECT name, 'homelab:docs', 'delegate', interval '1 hour', interval '1 day', 1, 4, true
		FROM unnest(ARRAY['delivery-health', 'trust-drift', 'documentation-drift', 'triage']) AS name;
		DELETE FROM schema_migrations WHERE version = 'HOME-1176_planner_decay_pilots'`); err != nil {
		t.Fatal(err)
	}
	if err := migrations.Apply(ctx, db); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`SELECT name, decay_enabled, low_yield FROM planner_schedule ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	want := map[string]struct {
		decay  bool
		streak int
	}{
		"delivery-health":     {true, 0},
		"documentation-drift": {true, 4},
		"triage":              {false, 4},
		"trust-drift":         {true, 4},
	}
	seen := 0
	for rows.Next() {
		var name string
		var decay bool
		var streak int
		if err := rows.Scan(&name, &decay, &streak); err != nil {
			t.Fatal(err)
		}
		if w, ok := want[name]; !ok || w.decay != decay || w.streak != streak {
			t.Errorf("%s: decay %v, streak %d", name, decay, streak)
		}
		seen++
	}
	if err := rows.Err(); err != nil || seen != len(want) {
		t.Fatalf("schedules = %d, %v", seen, err)
	}
}

func TestDeliveryMetricsDecayMigration(t *testing.T) {
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`
		INSERT INTO planner_schedule(name, namespace, ceiling, min_interval, cooldown, per_run, low_yield, decay_enabled)
		VALUES ('delivery-metrics', 'homelab:metrics', 'delegate', interval '1 hour', interval '1 day', 1, 4, false);
		DROP FUNCTION admit_planner_run_with_decay(text, text);
		DROP FUNCTION planner_breaker_open(planner_schedule);
		DROP FUNCTION reset_planner_breaker(text);
		ALTER TABLE planner_schedule DROP COLUMN decay_enabled;
		DELETE FROM schema_migrations WHERE version IN ('HOME-993_planner_decay', 'HOME-1183_delivery_metrics_decay')`); err != nil {
		t.Fatal(err)
	}
	if err := migrations.Apply(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	var decay bool
	var streak int
	if err := db.QueryRow(`SELECT decay_enabled, low_yield FROM planner_schedule WHERE name = 'delivery-metrics'`).Scan(&decay, &streak); err != nil {
		t.Fatal(err)
	}
	if !decay || streak != 4 {
		t.Fatalf("after upgrade: decay = %v, streak = %d", decay, streak)
	}
}
