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

// envList reads a comma-separated list and drops its empty items.
func envList(name string) []string {
	var items []string
	for item := range strings.SplitSeq(os.Getenv(name), ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}
	return items
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	models := strings.Split(os.Getenv("ALLOWED_MODELS"), ",")
	cfg := broker.Config{
		UpstreamBaseURL: envOr("OPENROUTER_UPSTREAM", broker.DefaultUpstreamBaseURL),
		KeyFile:         envOr("OPENROUTER_KEY_FILE", "/var/run/secrets/openrouter/api-key"),
		AllowedModels:   models,
		MCPUpstreamURL:  envOr("SESSION_MESH_MCP_URL", ""),
		MCPTokenFile:    envOr("SESSION_MESH_TOKEN_FILE", ""),
		MaxConcurrent:   envIntOr("MAX_CONCURRENT", broker.DefaultMaxConcurrent),
		Logger:          logger,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	// The actor listener is off unless it has an address.
	actorAddr := envOr("ACTOR_LISTEN_ADDR", "")
	if actorAddr != "" {
		atespaces := envList("ACTOR_JWT_ATESPACES")
		verifier, err := broker.NewActorVerifier(broker.ActorAuth{
			Issuer:    envOr("ACTOR_JWT_ISSUER", ""),
			Audience:  envOr("ACTOR_JWT_AUDIENCE", ""),
			CAFile:    envOr("ACTOR_JWT_CA_FILE", ""),
			Atespaces: atespaces,
			Logger:    logger,
		})
		if err != nil {
			logger.Error("invalid actor listener configuration", "err", err)
			os.Exit(1)
		}
		cfg.ActorVerifier, cfg.ActorAtespaces = verifier, atespaces
		// Without a meter URL the actors have no budget per user.
		if cfg.ActorMeterURL = envOr("ACTOR_METER_URL", ""); cfg.ActorMeterURL != "" {
			cfg.ActorMeterTokenFile = envOr("ACTOR_METER_TOKEN_FILE", cfg.MCPTokenFile)
		}
		go verifier.Run(ctx)
	}

	b, err := broker.New(cfg)
	if err != nil {
		logger.Error("failed to initialize roam-broker", "err", err)
		os.Exit(1)
	}

	dataServer := &http.Server{
		Addr:              envOr("LISTEN_ADDR", ":8080"),
		Handler:           b.DataHandler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
	}
	probeServer := &http.Server{
		Addr:              envOr("PROBE_ADDR", ":9090"),
		Handler:           b.ProbeHandler(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	errCh := make(chan error, 3)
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
	var actorServer *http.Server
	if actorAddr != "" {
		actorServer = &http.Server{
			Addr:              actorAddr,
			Handler:           b.ActorHandler(),
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       30 * time.Second,
		}
		go func() {
			logger.Info("roam-broker actor listener starting", "addr", actorServer.Addr)
			if err := actorServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
			}
		}()
	}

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
	if actorServer != nil {
		if err := actorServer.Shutdown(shutCtx); err != nil {
			// End the open calls, so that their settlements can start.
			_ = actorServer.Close()
		}
	}
	_ = probeServer.Shutdown(shutCtx)

	// Both limits together are below the default grace period of 30 seconds.
	drainCtx, cancelDrain := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelDrain()
	if err := b.Drain(drainCtx); err != nil {
		logger.Error("roam-broker stopped with open settlements", "err", err)
	}
}
