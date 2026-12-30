// Command bosun-pdf reads the text of one PDF for each POST /extract of the Discord
// bridge (projects/factory/discord/pdf, HOME-2799). It holds no credential, and its
// network policy denies all egress (projects/bosun/chart/templates/pdf.yaml).
//
// With the argument --extract-stdin it is the child process of itself, which reads
// one PDF from its standard input and ends.
package main

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord/pdf"
	"github.com/jomcgi/homelab/projects/factory/discord/pdf/parse"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == pdf.ChildFlag {
		os.Exit(pdf.RunChild(os.Stdin, os.Stdout, parse.Extract))
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("bosun-pdf stopped", "error", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	runner, err := pdf.NewRunner()
	if err != nil {
		return err
	}
	srv := &http.Server{
		Addr:              cmp.Or(os.Getenv("ADDR"), ":8080"),
		Handler:           pdf.NewHandler(runner.Extract, log),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		// The body has 10 seconds, and a child 15.
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  time.Minute,
	}
	served := make(chan error, 1)
	go func() { served <- srv.ListenAndServe() }()
	log.Info("listening", "addr", srv.Addr)
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	// Requests in flight end before the pod's grace of 30 seconds.
	shutdown, cancel := context.WithTimeout(context.Background(), 27*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
