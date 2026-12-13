// Package migrations embeds and applies PostgreSQL migrations for factory_v2.
package migrations

import (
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

// lockKey serializes concurrent Apply calls across processes ("fv2a").
const lockKey = 0x66763261

// Versions lists the embedded migration versions in apply order.
func Versions() ([]string, error) {
	entries, err := fs.Glob(files, "*.sql")
	if err != nil {
		return nil, err
	}
	slices.Sort(entries)
	versions := make([]string, 0, len(entries))
	for _, e := range entries {
		versions = append(versions, strings.TrimSuffix(e, ".sql"))
	}
	return versions, nil
}

// Apply runs every unapplied migration inside its own transaction under a
// transaction-scoped advisory lock, then ensures role grants and RLS policies
// are provisioned for all existing database roles.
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
	return ProvisionRoles(ctx, db)
}

// ProvisionRoles runs factory_v2.provision_roles() under the migration lock so
// roles provisioned after initial migration receive their RLS policies and grants.
func ProvisionRoles(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, lockKey); err != nil {
		return fmt.Errorf("lock role provision: %w", err)
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT factory_v2.provision_roles()`).Scan(&count); err != nil {
		return fmt.Errorf("provision roles: %w", err)
	}
	return tx.Commit()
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
	if _, err := tx.ExecContext(ctx, `CREATE SCHEMA IF NOT EXISTS factory_v2`); err != nil {
		return fmt.Errorf("create schema factory_v2: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS factory_v2.schema_migrations (
		version text PRIMARY KEY,
		applied_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}
	var seen bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM factory_v2.schema_migrations WHERE version = $1)`, version,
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
		`INSERT INTO factory_v2.schema_migrations (version) VALUES ($1)`, version,
	); err != nil {
		return err
	}
	return tx.Commit()
}
