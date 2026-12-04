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
