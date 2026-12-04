package migrations_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
	"github.com/jomcgi/homelab/projects/factory/connector/migrations"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

// TestMigrationsRunBeforeTheReaderLoginsExist covers a rollout in which the
// connector migrates before CloudNativePG creates factory_sql's logins
// (HOME-1170, HOME-1163): the migrations succeed, and GrantReaders grants once the
// logins exist, by default on later tables too, and makes no change after.
func TestMigrationsRunBeforeTheReaderLoginsExist(t *testing.T) {
	ctx := context.Background()
	// The test login is the server's superuser.
	dsn := strings.Replace(pgtest.NewDB(t), "user=factory_connector", "user=test", 1)
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	// factory_reader (HOME-1163) also gets its embargo row policies.
	readers := []string{"bosun_reader", "bosun_gloves_reader", "factory_reader"}
	// Renamed, so the template's grants stay with the old logins.
	for _, r := range readers {
		if _, err := admin.Exec(fmt.Sprintf(`ALTER ROLE %s RENAME TO %s_away`, r, r)); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, r := range readers {
			_, _ = admin.Exec(fmt.Sprintf(`DROP ROLE IF EXISTS %s`, r))
			_, _ = admin.Exec(fmt.Sprintf(`ALTER ROLE %s_away RENAME TO %s`, r, r))
		}
	})
	if _, err := admin.Exec(`CREATE DATABASE no_readers OWNER factory_connector`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(`DROP DATABASE no_readers WITH (FORCE)`) })
	owner, err := sql.Open("postgres", strings.Replace(dsnFor(dsn, "no_readers"), "user=test", "user=factory_connector", 1))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()

	if err := migrations.Apply(ctx, owner); err != nil {
		t.Fatalf("migrate without the readers: %v", err)
	}
	if made, err := migrations.GrantReaders(ctx, owner); err != nil || made != 0 {
		t.Fatalf("grants without the readers = %d, %v", made, err)
	}

	for _, r := range readers {
		if _, err := admin.Exec(fmt.Sprintf(`CREATE ROLE %s LOGIN NOINHERIT`, r)); err != nil {
			t.Fatal(err)
		}
	}
	// Two grants for each Bosun login: SELECT on the tables, and the
	// default privilege; schema USAGE comes from PUBLIC already.
	// factory_reader (HOME-1163) gets its embargo and per-table grants.
	if made, err := migrations.GrantReaders(ctx, owner); err != nil || made <= 2*2+15 {
		t.Fatalf("grants = %d, %v", made, err)
	}
	var policies int
	if err := owner.QueryRow(`SELECT count(*) FROM pg_policies
 WHERE policyname = 'factory_reader_embargo' AND 'factory_reader' = ANY (roles)`).Scan(&policies); err != nil || policies != 15 {
		t.Fatalf("factory_reader embargo policies = %d, %v", policies, err)
	}
	if made, err := migrations.GrantReaders(ctx, owner); err != nil || made != 0 {
		t.Fatalf("repeat grants = %d, %v", made, err)
	}
	if _, err := owner.Exec(`CREATE TABLE later (n int); INSERT INTO later VALUES (1)`); err != nil {
		t.Fatal(err)
	}
	for _, r := range readers {
		reader, err := sql.Open("postgres", strings.Replace(dsnFor(dsn, "no_readers"), "user=test", "user="+r, 1))
		if err != nil {
			t.Fatal(err)
		}
		var n int
		if err := reader.QueryRow(`SELECT count(*) FROM codex_usage`).Scan(&n); err != nil {
			t.Errorf("%s reads codex_usage: %v", r, err)
		}
		if r == "factory_reader" {
			// The allowlist (HOME-1163) refuses an unclassified table.
			if err := reader.QueryRow(`SELECT n FROM later`).Scan(&n); err == nil || !strings.Contains(err.Error(), "42501") {
				t.Errorf("factory_reader reads a later table: %d, %v", n, err)
			}
		} else if err := reader.QueryRow(`SELECT n FROM later`).Scan(&n); err != nil || n != 1 {
			t.Errorf("%s reads a later table: %d, %v", r, n, err)
		}
		if _, err := reader.Exec(`INSERT INTO later VALUES (2)`); err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("%s writes: %v", r, err)
		}
		reader.Close()
	}
}

// dsnFor names another database in a key-value connection string.
func dsnFor(dsn, database string) string {
	fields := strings.Fields(dsn)
	for i, f := range fields {
		if strings.HasPrefix(f, "dbname=") {
			fields[i] = "dbname=" + database
		}
	}
	return strings.Join(fields, " ")
}

// A trace reader sees committed transitions in its interval. A retry that
// writes the same state and a rolled-back transition leave no observations.
func TestWriterTraceRange(t *testing.T) {
	dsn := pgtest.NewDB(t)
	owner, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	_, err = owner.Exec(`
        INSERT INTO writer (epoch, holder) VALUES (1, 'fixture');
        INSERT INTO run (id, agent_key, trigger, prompt, system_prompt, attempt, state)
          VALUES (1, 'fixture', 'fixture', 'private prompt', 'private context', 1, 'claimed');
        UPDATE run SET state = 'dispatched' WHERE id = 1;
        UPDATE run SET state = 'dispatched' WHERE id = 1;`)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := owner.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec("UPDATE writer SET epoch = epoch + 1"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}

	reader, err := sql.Open("postgres", strings.Replace(dsn, "user=factory_connector", "user=bosun_reader", 1))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	got := names(t, reader, `SELECT action || ':' || key || ':' || (state->'runState'->>'1')
        FROM factory_trace.event WHERE time >= now() - interval '1 hour' AND time < now() ORDER BY id`)
	if len(got) != 1 || got[0] != "Claim:run/1:dispatched" {
		t.Fatalf("trace = %v", got)
	}
	var visible bool
	if err := owner.QueryRow(`SELECT has_table_privilege('factory_reader', 'factory_trace.event', 'SELECT')`).Scan(&visible); err != nil || visible {
		t.Fatalf("embargo reader has trace access = %v, err = %v", visible, err)
	}
}
