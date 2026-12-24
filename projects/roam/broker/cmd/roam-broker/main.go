package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jomcgi/homelab/projects/roam/broker"
)

func envOr(name, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return fallback
}

func envIntOr(name string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	models := strings.Split(os.Getenv("ALLOWED_MODELS"), ",")
	b, err := broker.New(broker.Config{
		UpstreamBaseURL: envOr("OPENROUTER_UPSTREAM", broker.DefaultUpstreamBaseURL),
		KeyFile:         envOr("OPENROUTER_KEY_FILE", "/var/run/secrets/openrouter/api-key"),
		AllowedModels:   models,
		MCPUpstreamURL:  envOr("SESSION_MESH_MCP_URL", ""),
		MCPTokenFile:    envOr("SESSION_MESH_TOKEN_FILE", ""),
		MaxConcurrent:   envIntOr("MAX_CONCURRENT", broker.DefaultMaxConcurrent),
		Logger:          logger,
	})
	if err != nil {
		logger.Error("failed to initialize roam-broker", "err", err)
		os.Exit(1)
	}

	dataServer := &http.Server{
		Addr:              envOr("LISTEN_ADDR", ":8080"),
		Handler:           b.DataHandler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	probeServer := &http.Server{
		Addr:              envOr("PROBE_ADDR", ":9090"),
		Handler:           b.ProbeHandler(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	errCh := make(chan error, 2)
	go func() {
		logger.Info("roam-broker data listener starting", "addr", dataServer.Addr)
		if err := dataServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	go func() {
		logger.Info("roam-broker probe listener starting", "addr", probeServer.Addr)
		if err := probeServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		logger.Info("roam-broker shutting down")
	case err := <-errCh:
		logger.Error("roam-broker listener failed", "err", err)
		os.Exit(1)
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = dataServer.Shutdown(shutCtx)
	_ = probeServer.Shutdown(shutCtx)
}
