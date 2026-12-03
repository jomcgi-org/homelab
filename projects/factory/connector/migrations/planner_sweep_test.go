package migrations_test

import (
	"database/sql"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
)

// TestPlannerSweepTakesLocksInOneOrderAndKeepsMarks covers HOME-1408: the
// stale-snapshot sweep and a snapshot write both lock the planner_run row
// before the snapshot row, so neither deadlocks the other: the sweep skips
// a run a write holds, and a write waits for a sweep. A flag change that
// races a redaction waits for it and marks the run again.
func TestPlannerSweepTakesLocksInOneOrderAndKeepsMarks(t *testing.T) {
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO planner_schedule (name, namespace, ceiling, min_interval, cooldown, per_run) VALUES ('triage', 'homelab:triage', 'backlog', '1h', '1h', 5);
INSERT INTO planner_run (run_id, schedule, finished_at, triage_snapshot)
 VALUES ('x', 'triage', now(), '{"Index":[["HOME-7","t","Todo"],["HOME-8","t","Todo"]]}');
INSERT INTO factory_private.issue_withheld (issue_key, issue_id, withheld) VALUES ('HOME-7', 7, true)`)
	stale := func() bool {
		t.Helper()
		var s bool
		if err := db.QueryRow(`SELECT stale FROM factory_private.planner_snapshot WHERE run_id = 'x'`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if !stale() {
		t.Fatal("the flag did not mark x stale")
	}
	// background runs q on its own connection and reports when it ends.
	background := func(q string) chan error {
		done := make(chan error, 1)
		go func() {
			_, err := db.Exec(q)
			done <- err
		}()
		return done
	}
	waits := func(done chan error, what string) {
		t.Helper()
		select {
		case err := <-done:
			t.Fatalf("%s did not wait for the lock: %v", what, err)
		case <-time.After(300 * time.Millisecond):
		}
	}
	finishes := func(done chan error, what string) {
		t.Helper()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s: %v", what, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s did not finish", what)
		}
	}

	// A snapshot write holds x: the sweep skips it at once.
	write, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := write.Exec(`UPDATE planner_run SET input_snapshot = '{"outliers":[]}' WHERE run_id = 'x' AND input_snapshot IS NULL`); err != nil {
		t.Fatal(err)
	}
	done := background(`SET statement_timeout = '5s'; SELECT public.factory_reader_redact_stale(10)`)
	finishes(done, "sweep while a write holds x")
	if err := write.Commit(); err != nil {
		t.Fatal(err)
	}

	// A sweep holds x: a snapshot write waits for it, with no deadlock.
	exec(`UPDATE factory_private.issue_withheld SET withheld = false WHERE issue_key = 'HOME-7'`)
	sweep, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	var redacted bool
	if err := sweep.QueryRow(`SELECT public.factory_reader_redact_run('x')`).Scan(&redacted); err != nil || !redacted {
		t.Fatalf("redact x = %v, %v", redacted, err)
	}
	done = background(`UPDATE planner_run SET input_snapshot = '{"outliers":[1]}' WHERE run_id = 'x'`)
	waits(done, "snapshot write")
	if err := sweep.Commit(); err != nil {
		t.Fatal(err)
	}
	finishes(done, "snapshot write after the sweep")

	// A flag change during a redaction waits for it and marks x again, so
	// the copy made from the old flag is redacted once more.
	exec(`UPDATE factory_private.issue_withheld SET withheld = true WHERE issue_key = 'HOME-7'`)
	sweep, err = db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := sweep.QueryRow(`SELECT public.factory_reader_redact_run('x')`).Scan(&redacted); err != nil || !redacted {
		t.Fatalf("redact x = %v, %v", redacted, err)
	}
	done = background(`UPDATE factory_private.issue_withheld SET withheld = false WHERE issue_key = 'HOME-7'`)
	waits(done, "flag change")
	if err := sweep.Commit(); err != nil {
		t.Fatal(err)
	}
	finishes(done, "flag change after the redaction")
	if !stale() {
		t.Fatal("the flag change during the redaction lost its mark")
	}
	exec(`SELECT public.factory_reader_redact_stale(10)`)
	var names bool
	if err := db.QueryRow(`SELECT triage_snapshot::text ~ 'HOME-7' FROM planner_run WHERE run_id = 'x'`).Scan(&names); err != nil || !names || stale() {
		t.Fatalf("after the next sweep, the copy names HOME-7 = %v (stale %v): %v", names, stale(), err)
	}
}
