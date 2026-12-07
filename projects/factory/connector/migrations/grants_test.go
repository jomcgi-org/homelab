package migrations_test

import (
	"context"
	"database/sql"
	"errors"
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

// An operator's table in public that another role owns must not stop the
// migrations or the periodic grants: the connector cannot grant on it
// (HOME-1684 crash loop, ops_pushguard_unstick_20261203). Unowned lists it.
func TestMigrationsSkipARelationAnotherRoleOwns(t *testing.T) {
	ctx := context.Background()
	dsn := strings.Replace(pgtest.NewDB(t), "user=factory_connector", "user=test", 1)
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	if _, err := admin.Exec(`CREATE DATABASE foreign_table OWNER factory_connector`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(`DROP DATABASE foreign_table WITH (FORCE)`) })
	// The superuser owns this table, as an operator's break-glass copy would.
	op, err := sql.Open("postgres", dsnFor(dsn, "foreign_table"))
	if err != nil {
		t.Fatal(err)
	}
	defer op.Close()
	if _, err := op.Exec(`CREATE TABLE public.ops_copy (id int)`); err != nil {
		t.Fatal(err)
	}
	owner, err := sql.Open("postgres", strings.Replace(dsnFor(dsn, "foreign_table"), "user=test", "user=factory_connector", 1))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()

	if err := migrations.Apply(ctx, owner); err != nil {
		t.Fatalf("migrate beside another role's table: %v", err)
	}
	if _, err := migrations.GrantReaders(ctx, owner); err != nil {
		t.Fatalf("grants beside another role's table: %v", err)
	}
	unowned, err := migrations.Unowned(ctx, owner)
	if err != nil || len(unowned) != 1 || unowned[0] != "ops_copy" {
		t.Fatalf("unowned = %v, %v", unowned, err)
	}
	var granted bool
	if err := op.QueryRow(`SELECT has_table_privilege('bosun_reader', 'public.ops_copy', 'SELECT')`).Scan(&granted); err != nil || granted {
		t.Fatalf("bosun_reader on another role's table = %t, %v", granted, err)
	}
}

// Production recorded HOME-1684 with the body that grants on every relation,
// so the fix ships as a later version. Simulate that state: old body in
// place, HOME-1750 not yet applied, then an operator's table appears.
func TestSkipUnownedReachesADatabaseThatAppliedHOME1684(t *testing.T) {
	ctx := context.Background()
	dsn := strings.Replace(pgtest.NewDB(t), "user=factory_connector", "user=test", 1)
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	if _, err := admin.Exec(`CREATE DATABASE applied_1684 OWNER factory_connector`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(`DROP DATABASE applied_1684 WITH (FORCE)`) })
	op, err := sql.Open("postgres", dsnFor(dsn, "applied_1684"))
	if err != nil {
		t.Fatal(err)
	}
	defer op.Close()
	owner, err := sql.Open("postgres", strings.Replace(dsnFor(dsn, "applied_1684"), "user=test", "user=factory_connector", 1))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if err := migrations.Apply(ctx, owner); err != nil {
		t.Fatal(err)
	}
	// Roll back to production's state: the unfiltered body, HOME-1750 unrecorded.
	old, err := migrations.Body("HOME-1684_planner_reader_columns")
	if err != nil {
		t.Fatal(err)
	}
	old = strings.Replace(old, "\n          AND has_table_privilege(current_user, c.oid, 'SELECT WITH GRANT OPTION');", "\n;", 1)
	if strings.Contains(old, "WITH GRANT OPTION") {
		t.Fatal("could not rebuild the production body")
	}
	if _, err := owner.Exec(old); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(`DELETE FROM schema_migrations WHERE version = 'HOME-1750_reader_grants_skip_unowned'`); err != nil {
		t.Fatal(err)
	}
	if _, err := op.Exec(`CREATE TABLE public.ops_copy (id int)`); err != nil {
		t.Fatal(err)
	}
	if _, err := migrations.GrantReaders(ctx, owner); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("production body beside another role's table = %v, want permission denied", err)
	}
	if err := migrations.Apply(ctx, owner); err != nil {
		t.Fatalf("HOME-1750 on a database that applied HOME-1684: %v", err)
	}
	if _, err := migrations.GrantReaders(ctx, owner); err != nil {
		t.Fatalf("grants after HOME-1750: %v", err)
	}
}

func TestOutboxReaderColumns(t *testing.T) {
	dsn := pgtest.NewDB(t)
	owner, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	for _, kind := range []string{"manual_goal_feedback", "comment"} {
		if _, err := owner.Exec(`INSERT INTO outbox (kind, dedupe_key, unavailable_since, payload) VALUES ($1, $1, now(), '{"body":"fixture"}')`, kind); err != nil {
			t.Fatal(err)
		}
	}
	for _, role := range []string{"bosun_reader", "bosun_gloves_reader"} {
		reader := pgtest.AsRole(t, owner, role)
		var state interface{ SQLState() string }
		if _, err := reader.Exec(`SELECT payload FROM outbox`); !errors.As(err, &state) || state.SQLState() != "42501" {
			t.Errorf("%s payload read: %v", role, err)
		}
		rows, err := reader.Query(`SELECT id, unavailable_since, last_error FROM outbox
 WHERE unavailable_since IS NOT NULL AND delivered_at IS NULL AND abandoned_at IS NULL
 ORDER BY unavailable_since LIMIT 20`)
		if err != nil {
			t.Fatal(err)
		}
		var pending int
		for rows.Next() {
			pending++
		}
		if err := rows.Err(); err != nil || pending != 2 {
			t.Errorf("%s pending deliveries = %d, %v", role, pending, err)
		}
		rows.Close()
	}
}
