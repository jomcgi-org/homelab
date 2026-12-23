package main

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
)

// TestMigrateFlag starts the program as the init container does: with the login of
// the owner, and without the configuration of the receiver. The database of a
// fresh install can then store a delivery.
func TestMigrateFlag(t *testing.T) {
	dsn := pgtest.UnmigratedDB(t)
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(program, "--migrate")
	cmd.Env = []string{"RUN_AS_RECEIVER=1", "DATABASE_URL=" + dsn}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	owner, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	save := store(pgtest.AsRole(t, owner, "factory_webhook"))
	f := fact{key: []any{"head", "ci", "app"}, data: map[string]any{"state": "success"}, version: 1}
	if err := save(context.Background(), source, "00000000-0000-0000-0000-000000000001", 9, "status", f); err != nil {
		t.Fatal(err)
	}
}
