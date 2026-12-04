// Package migrations holds the connector's Postgres schema as ordered SQL
// files. After the historical timestamps, name files HOME-<issue>_<name>.sql.
// Independent issues may arrive in either order: Apply records full filenames.
package migrations

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"sort"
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
	// HOME-1183 updates the column created by HOME-993. Keep the lexical
	// order of all other migrations, including on a pre-decay database.
	orderKey := func(name string) string {
		if name == "HOME-1183_delivery_metrics_decay.sql" {
			return "HOME-993_planner_decay.sql/1"
		}
		return name
	}
	sort.Slice(entries, func(i, j int) bool {
		return orderKey(entries[i]) < orderKey(entries[j])
	})
	versions := make([]string, 0, len(entries))
	for _, e := range entries {
		versions = append(versions, strings.TrimSuffix(e, ".sql"))
	}
	return versions, nil
}

// GrantReaders grants SELECT on the connector's tables, and by default on
// later ones, to each factory_sql login that exists (HOME-1170), and returns
// the number of grants it made. CloudNativePG may create the logins after
// the connector migrates, so the connector calls it after Apply and then
// on a timer; a missing login is not an error.
func GrantReaders(ctx context.Context, db *sql.DB) (int, error) {
	var made int
	err := db.QueryRowContext(ctx, `SELECT public.grant_factory_sql_readers()`).Scan(&made)
	return made, err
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
	if _, err := tx.ExecContext(ctx, string(body)); err != nil {
		return fmt.Errorf("apply %s: %w", version, err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO schema_migrations (version) VALUES ($1)`, version,
	); err != nil {
		return err
	}
	return tx.Commit()
}
