// Command home-manager serves home.jomcgi.dev.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	homemanager "github.com/jomcgi/homelab/projects/home-manager"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	if err := run(); err != nil {
		slog.Error("home-manager stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := homemanager.LoadConfig(os.Getenv)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	store, err := homemanager.OpenPostgres(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer store.Close()

	failed := make(chan error, 2)
	serve := func(server *http.Server) {
		if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			failed <- err
		}
	}

	// The probes answer while the process waits for the database.
	var migrated atomic.Bool
	probes := &http.Server{
		Addr: cfg.ProbeAddr, ReadHeaderTimeout: 5 * time.Second,
		Handler: homemanager.ProbeHandler(func(ctx context.Context) error {
			if !migrated.Load() {
				return errors.New("the migrations did not run yet")
			}
			return store.Ping(ctx)
		}),
	}
	defer probes.Close()
	go serve(probes)

	for {
		attempt, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := store.Migrate(attempt)
		cancel()
		if err == nil {
			break
		}
		slog.Warn("the database is not ready", "error", err)
		select {
		case <-ctx.Done():
			return nil
		case err := <-failed:
			return err
		case <-time.After(3 * time.Second):
		}
	}
	migrated.Store(true)

	service := homemanager.NewService(store)
	chat := homemanager.NewChat(service, cfg.BrokerURL, cfg.Model)
	server := &http.Server{
		Addr: cfg.ListenAddr, Handler: homemanager.NewServer(cfg, service, chat).Handler(),
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 6 * time.Minute, // a chat turn takes up to 5
		IdleTimeout:  2 * time.Minute,
	}
	go serve(server)
	slog.Info("home-manager is ready", "addr", cfg.ListenAddr, "chat", cfg.BrokerURL != "")

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	migrated.Store(false) // the Service takes this pod out while a chat turn ends
	shutdown, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	err = server.Shutdown(shutdown)
	chat.Wait(shutdown)
	return err
}
