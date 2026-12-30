package migrations_test

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
	"github.com/jomcgi/homelab/projects/factory/connector/migrations"
)

// TestRunFillsAnEmptyDatabase covers a fresh install (HOME-2533): Run makes the
// schema that the receiver, the storyboard and factory-observe read, and a
// second start changes nothing.
func TestRunFillsAnEmptyDatabase(t *testing.T) {
	ctx := context.Background()
	// The receiver login sets the owner role at connection startup. A plain
	// membership would leave new tables and default grants under the login.
	owner, err := sql.Open("postgres", pgtest.UnmigratedDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()

	var log bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&log, nil))
	if err := migrations.Run(ctx, logger, owner); err != nil {
		t.Fatal(err)
	}
	var login, tableOwner string
	if err := owner.QueryRow(`SELECT session_user, relowner::regrole::text
		FROM pg_class WHERE oid = 'public.schema_migrations'::regclass`).Scan(&login, &tableOwner); err != nil {
		t.Fatal(err)
	}
	if login != "factory_migrator" || tableOwner != "factory_connector" {
		t.Fatalf("migration login %s, table owner %s", login, tableOwner)
	}
	want, err := migrations.Versions()
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(want)
	applied := func() (versions []string) {
		t.Helper()
		rows, err := owner.Query(`SELECT version FROM schema_migrations`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				t.Fatal(err)
			}
			versions = append(versions, v)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		slices.Sort(versions)
		return versions
	}
	if got := applied(); !slices.Equal(got, want) {
		t.Fatalf("applied %d of %d versions", len(got), len(want))
	}
	// The logins of the receiver, the storyboard and factory-observe.
	for role, table := range map[string]string{
		"factory_webhook":    "github_fact",
		"factory_storyboard": "storyboard_messages",
		"factory_reader":     "codex_usage",
	} {
		var n int
		if err := pgtest.AsRole(t, owner, role).QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
			t.Errorf("%s: %v", role, err)
		}
	}

	log.Reset()
	if err := migrations.Run(ctx, logger, owner); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "grants=0") {
		t.Errorf("a second start changes the grants: %s", log.String())
	}
	if got := applied(); !slices.Equal(got, want) {
		t.Fatalf("a second start leaves %d of %d versions", len(got), len(want))
	}
}
