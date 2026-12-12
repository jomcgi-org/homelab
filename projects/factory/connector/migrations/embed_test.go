package migrations_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/migrations"
)

// TestEveryMigrationFileIsEmbedded fails when a .sql file in this directory
// is not in the embedded set, so the build cannot leave a migration out in
// silence (HOME-1193). `go test` and Bazel both run the test in the package
// directory; Bazel puts the files there through the :sql data.
func TestEveryMigrationFileIsEmbedded(t *testing.T) {
	files, err := filepath.Glob("*.sql")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal(`no .sql files next to the test: the Bazel test needs data = [":sql"]`)
	}
	embedded, err := migrations.Versions()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if !slices.Contains(embedded, strings.TrimSuffix(f, ".sql")) {
			t.Errorf("%s is in the directory but not embedded: embedsrcs in BUILD must cover *.sql", f)
		}
	}
	if len(embedded) != len(files) {
		t.Errorf("%d migrations embedded, %d .sql files in the directory", len(embedded), len(files))
	}
}

func TestMigrationDependencies(t *testing.T) {
	versions, err := migrations.Versions()
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{
		{"HOME-1750_reader_grants_skip_unowned", "HOME-1366_outbox_reader_columns"},
		{"HOME-527_drop_storyboard_approvals", "HOME-1445_hold_ruling"},
		{"HOME-567_triage_reporting", "HOME-1880_planner_pending"},
		{"HOME-1880_planner_pending", "HOME-1939_storyboard_run_usage"},
		{"HOME-1939_storyboard_run_usage", "HOME-1413_planner_history"},
		{"HOME-1939_storyboard_run_usage", "HOME-1446_goal_reply_wake"},
	} {
		before, after := slices.Index(versions, pair[0]), slices.Index(versions, pair[1])
		if before < 0 || after <= before {
			t.Errorf("want %s before %s, got positions %d and %d", pair[0], pair[1], before, after)
		}
	}
}
