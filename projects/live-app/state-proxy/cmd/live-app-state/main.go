// Command live-app-state serves the state of the live apps from one Garage
// bucket (projects/live-app/state-proxy).
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	stateproxy "github.com/jomcgi/homelab/projects/live-app/state-proxy"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("live-app-state stopped", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	store, err := stateproxy.NewS3(os.Getenv("AWS_ENDPOINT_URL"), os.Getenv("AWS_REGION"), os.Getenv("BUCKET"),
		os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY"))
	if err != nil {
		return err
	}
	server, err := stateproxy.New(stateproxy.Config{
		Issuer:    os.Getenv("ACTOR_JWT_ISSUER"),
		Audience:  os.Getenv("ACTOR_JWT_AUDIENCE"),
		CAFile:    os.Getenv("ACTOR_JWT_CA_FILE"),
		Atespaces: strings.FieldsFunc(os.Getenv("ACTOR_JWT_ATESPACES"), func(r rune) bool { return r == ',' || r == ' ' }),
		Store:     store,
		Logger:    log,
	})
	if err != nil {
		return err
	}
	go server.Run(ctx)

	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           server.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
	}
	failed := make(chan error, 1)
	go func() { failed <- srv.ListenAndServe() }()
	log.Info("live-app-state listens", "addr", addr)
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	// A write takes at most one read and one write of the bucket. The grace
	// period of the pod is 30 seconds.
	shutdown, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
