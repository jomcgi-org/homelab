// Package migrations holds the connector's Postgres schema as ordered SQL
// files. After the historical timestamps, name files HOME-<issue>_<name>.sql.
// Independent issues may arrive in either order: Apply records full filenames.
package migrations

import (
	"cmp"
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"slices"
	"strings"
)

//go:embed *.sql
var files embed.FS

// lockKey serializes concurrent Apply calls across processes.
const lockKey = 0x66616374 // "fact"

// Versions lists the embedded migration versions in apply order.
func Versions() ([]string, error) {
	entries, err := fs.Glob(files, "*.sql")
	if err != nil {
		return nil, err
	}
	// HOME-1366 replaces the grant function installed by HOME-1750.
	// Keep that dependency on fresh installs as well as upgraded databases.
	// HOME-1445_hold_ruling replaces factory_reader_relations, so it runs
	// after HOME-527's copy of that list; HOME-1880_planner_pending extends
	// HOME-567's copy; HOME-1939_storyboard_run_usage extends HOME-1880's copy.
	order := func(file string) string {
		switch file {
		case "HOME-1413_planner_history.sql":
			return "HOME-567_triage_reporting.sql.3"
		case "HOME-1366_outbox_reader_columns.sql":
			return "HOME-1750_reader_grants_skip_unowned.sql.1"
		case "HOME-1445_hold_ruling.sql":
			return "HOME-527_drop_storyboard_approvals.sql.1"
		case "HOME-1880_planner_pending.sql":
			return "HOME-567_triage_reporting.sql.1"
		case "HOME-1939_storyboard_run_usage.sql":
			return "HOME-567_triage_reporting.sql.2"
		case "HOME-1446_goal_reply_wake.sql":
			return "HOME-567_triage_reporting.sql.3"
		}
		return file
	}
	slices.SortFunc(entries, func(a, b string) int { return cmp.Compare(order(a), order(b)) })
	versions := make([]string, 0, len(entries))
	for _, e := range entries {
		versions = append(versions, strings.TrimSuffix(e, ".sql"))
	}
	return versions, nil
}

// Body returns the SQL of one embedded migration version.
func Body(version string) (string, error) {
	b, err := files.ReadFile(version + ".sql")
	return string(b), err
}

// GrantReaders grants SELECT on the connector's tables, and by default on
// later ones, to each factory_sql login that exists (HOME-1170), and returns
// the number of grants it made. CloudNativePG may create the logins after
// the connector migrates, so the connector calls it after Apply and then
// on a timer; a missing login is not an error.
//
// It also runs factory_reader_provision for factory_reader (HOME-1163):
// that login's embargo row policies, then its grants, in one transaction,
// so it never reads without the embargo.
func GrantReaders(ctx context.Context, db *sql.DB) (int, error) {
	// The same lock as Apply, so a pass never races a migration's own
	// provision on the same policy.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, lockKey); err != nil {
		return 0, fmt.Errorf("lock migrations: %w", err)
	}
	var made int
	if err := tx.QueryRowContext(ctx, `SELECT public.grant_factory_sql_readers()`).Scan(&made); err != nil {
		return made, err
	}
	embargoed, err := ProvisionReaders(ctx, tx)
	if err != nil {
		return made, err
	}
	return made + embargoed, tx.Commit()
}

// Unowned lists the relations, in any non-system schema, that another role
// owns; a public one by its name, another by schema.name. The embargo
// cannot cover them (HOME-1163): the provision gives factory_reader no
// privilege on them, and factory-observe refuses its calls while it holds
// one. The connector logs them as a warning.
func Unowned(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT CASE n.nspname WHEN 'public' THEN c.relname::text
   ELSE n.nspname || '.' || c.relname END FROM pg_class c
 JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
   AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp\_%'
   AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
   AND c.relowner <> current_user::regrole ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// rowQuerier is a *sql.DB or a *sql.Tx.
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// ProvisionReaders runs factory_reader_provision for factory_reader
// (HOME-1163), once the migration that defines it has run, and returns the
// number of changes it made. applyOne runs it in each migration's
// transaction and GrantReaders after Apply and every 5 minutes, for a role
// that CloudNativePG makes later.
func ProvisionReaders(ctx context.Context, q rowQuerier) (int, error) {
	var defined bool
	if err := q.QueryRowContext(ctx,
		`SELECT to_regprocedure('public.factory_reader_provision(name)') IS NOT NULL`,
	).Scan(&defined); err != nil || !defined {
		return 0, err
	}
	var made int
	err := q.QueryRowContext(ctx, `SELECT public.factory_reader_provision('factory_reader')`).Scan(&made)
	return made, err
}

// execQuerier is a *sql.DB or a *sql.Tx.
type execQuerier interface {
	rowQuerier
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// DropReaderPolicies drops factory_reader's embargo row policies
// (HOME-1163), once the migration that defines factory_reader_drop_policies
// has run, so that SQL may drop or retype a column a policy names. Call it
// only inside a transaction that then runs ProvisionReaders before it
// commits, as RunMigration does; a test that rewinds the schema by hand
// calls it first, and Apply makes the policies again.
func DropReaderPolicies(ctx context.Context, q rowQuerier) (int, error) {
	var defined bool
	if err := q.QueryRowContext(ctx,
		`SELECT to_regprocedure('public.factory_reader_drop_policies(name)') IS NOT NULL`,
	).Scan(&defined); err != nil || !defined {
		return 0, err
	}
	var dropped int
	err := q.QueryRowContext(ctx, `SELECT public.factory_reader_drop_policies('factory_reader')`).Scan(&dropped)
	return dropped, err
}

// RunMigration runs one migration's SQL in tx (HOME-1163): it drops
// factory_reader's embargo policies, runs the SQL, then provisions the
// reader again, all before tx commits. So the SQL may drop or retype a
// column a policy names, a replaced view or a new table is never readable
// unfiltered, and a rule that names a dropped column fails the migration.
func RunMigration(ctx context.Context, tx execQuerier, body string) error {
	if _, err := DropReaderPolicies(ctx, tx); err != nil {
		return fmt.Errorf("drop reader policies: %w", err)
	}
	if _, err := tx.ExecContext(ctx, body); err != nil {
		return err
	}
	if _, err := ProvisionReaders(ctx, tx); err != nil {
		return fmt.Errorf("provision readers: %w", err)
	}
	return nil
}

// Apply runs every migration the database has not recorded, each in its own
// transaction under a transaction-scoped advisory lock, which also covers
// creating the bookkeeping table.
func Apply(ctx context.Context, db *sql.DB) error {
	versions, err := Versions()
	if err != nil {
		return err
	}
	for _, v := range versions {
		if err := applyOne(ctx, db, v); err != nil {
			return err
		}
	}
	return nil
}

func applyOne(ctx context.Context, db *sql.DB, version string) error {
	body, err := files.ReadFile(version + ".sql")
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, lockKey); err != nil {
		return fmt.Errorf("lock migrations: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version text PRIMARY KEY,
		applied_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}
	var seen bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = $1)`, version,
	).Scan(&seen); err != nil {
		return err
	}
	if seen {
		return nil
	}
	if err := RunMigration(ctx, tx, string(body)); err != nil {
		return fmt.Errorf("apply %s: %w", version, err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO schema_migrations (version) VALUES ($1)`, version,
	); err != nil {
		return err
	}
	return tx.Commit()
}
