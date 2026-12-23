package main

import (
	"context"
	"database/sql"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/jomcgi/homelab/projects/factory/connector/migrations"
)

// migrate applies the migrations that factory_connector has not recorded, with
// the login of its owner. An init container runs it (HOME-2533), so a release
// changes the schema before its receiver starts, and the receiver never holds
// this login.
func migrate(dsn string) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	return migrations.Run(ctx, slog.Default(), db)
}
