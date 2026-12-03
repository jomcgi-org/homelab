package store_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

// TestStaleSweepDefersAFailingRun covers HOME-1408: a run whose redaction
// fails or runs past the statement timeout is deferred, the other stale
// runs are redacted, and the next sweep skips the deferred run.
func TestStaleSweepDefersAFailingRun(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	if _, err := st.DB.Exec(`
INSERT INTO planner_schedule (name, namespace, ceiling, min_interval, cooldown, per_run) VALUES ('triage', 'homelab:triage', 'backlog', '1h', '1h', 5);
INSERT INTO planner_run (run_id, schedule, finished_at, triage_snapshot)
 SELECT 'r' || g, 'triage', now(), '{"Index":[["HOME-7","t","Todo"],["HOME-8","t","Todo"]]}' FROM generate_series(1, 4) AS g;
INSERT INTO factory_private.issue_withheld (issue_key, issue_id, withheld) VALUES ('HOME-7', 7, true);
-- r2 fails, and r3 runs past the timeout.
CREATE FUNCTION test_break() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.run_id = 'r2' THEN RAISE EXCEPTION 'broken run'; END IF;
    IF NEW.run_id = 'r3' THEN PERFORM pg_sleep(2); END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER test_break BEFORE UPDATE ON planner_run FOR EACH ROW EXECUTE FUNCTION test_break()`); err != nil {
		t.Fatal(err)
	}
	old := store.PlannerRedactTimeout
	store.PlannerRedactTimeout = 300 * time.Millisecond
	t.Cleanup(func() { store.PlannerRedactTimeout = old })
	n, err := st.RedactStalePlannerSnapshots(ctx, 10)
	if n != 4 || err == nil || !strings.Contains(err.Error(), "broken run") || !strings.Contains(err.Error(), "planner run r3") {
		t.Fatalf("sweep = %d, %v", n, err)
	}
	got := map[string]string{}
	rows, err := st.DB.Query(`SELECT s.run_id, CASE WHEN NOT s.stale THEN 'redacted'
 WHEN s.redact_after > now() + interval '10 minutes' THEN 'deferred' ELSE 'due' END,
 p.triage_snapshot::text ~ 'HOME-7'
 FROM factory_private.planner_snapshot AS s JOIN planner_run AS p ON p.run_id = s.run_id ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var run, state string
		var names bool
		if err := rows.Scan(&run, &state, &names); err != nil {
			t.Fatal(err)
		}
		if state == "redacted" && names {
			state = "redacted but names HOME-7"
		}
		got[run] = state
	}
	want := map[string]string{"r1": "redacted", "r2": "deferred", "r3": "deferred", "r4": "redacted"}
	for run, state := range want {
		if got[run] != state {
			t.Errorf("%s = %q, want %q", run, got[run], state)
		}
	}
	if n, err := st.RedactStalePlannerSnapshots(ctx, 10); n != 0 || err != nil {
		t.Errorf("second sweep = %d, %v; want the deferred runs skipped", n, err)
	}
}
