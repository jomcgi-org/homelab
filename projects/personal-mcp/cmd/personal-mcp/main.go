// Command personal-mcp serves cluster-internal, read-only Home Assistant MCP
// tools on port 8080 (POST /mcp) and internal health probes on port 9090
// (/healthz, /readyz). GRIMOIRE_DATABASE_URL adds the campaign_sessions tool.
// Callers are authenticated by Substrate actor JWTs injected by Substrate's
// egress gateway.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/net/netutil"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	personalmcp "github.com/jomcgi/homelab/projects/personal-mcp"
)

// Tests lower these two.
var (
	// drainBudget is the time that running calls get after SIGTERM. It covers one
	// read of Home Assistant and ends before the pod's 30-second grace period.
	drainBudget = personalmcp.ReadTimeout + 5*time.Second
	// keyRetry is the wait before the next request for the signing keys.
	keyRetry = 5 * time.Second
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("personal-mcp stopped", "err", err)
		os.Exit(1)
	}
}

type config struct {
	Addr             string
	AdminAddr        string
	HomeAssistantURL string
	HomeAssistantTok string
	Issuer           string
	Audience         string
	CAFile           string
	Atespaces        []string
	// GrimoireDatabaseURL is optional and holds a password: never log it.
	GrimoireDatabaseURL string
}

func envList(name string) []string {
	var out []string
	for _, v := range strings.Split(os.Getenv(name), ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func loadConfig() (config, error) {
	cfg := config{
		Addr:             strings.TrimSpace(os.Getenv("ADDR")),
		AdminAddr:        strings.TrimSpace(os.Getenv("ADMIN_ADDR")),
		HomeAssistantURL: strings.TrimSpace(os.Getenv("HOME_ASSISTANT_URL")),
		HomeAssistantTok: strings.TrimSpace(os.Getenv("HOME_ASSISTANT_TOKEN")),
		Issuer:           strings.TrimSpace(os.Getenv("ACTOR_JWT_ISSUER")),
		Audience:         strings.TrimSpace(os.Getenv("ACTOR_JWT_AUDIENCE")),
		CAFile:           strings.TrimSpace(os.Getenv("ACTOR_JWT_CA_FILE")),
		Atespaces:        envList("ACTOR_JWT_ATESPACES"),

		GrimoireDatabaseURL: strings.TrimSpace(os.Getenv("GRIMOIRE_DATABASE_URL")),
	}
	if cfg.Addr == "" {
		cfg.Addr = ":8080"
	}
	if cfg.AdminAddr == "" {
		cfg.AdminAddr = ":9090"
	}
	if cfg.HomeAssistantURL == "" {
		return config{}, errors.New("HOME_ASSISTANT_URL is required")
	}
	parsed, err := url.Parse(cfg.HomeAssistantURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return config{}, errors.New("HOME_ASSISTANT_URL must be an http or https URL")
	}
	if cfg.HomeAssistantTok == "" {
		return config{}, errors.New("HOME_ASSISTANT_TOKEN is required")
	}
	// invariant: HOME-1936-1
	if len(cfg.Atespaces) == 0 {
		// Refuse an empty list so every atespace is never admitted by accident.
		return config{}, errors.New("ACTOR_JWT_ATESPACES is required")
	}
	if cfg.Issuer == "" || cfg.Audience == "" {
		return config{}, errors.New("ACTOR_JWT_ISSUER and ACTOR_JWT_AUDIENCE are required")
	}
	return cfg, nil
}

func newAdminMux(ready *atomic.Bool) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !ready.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

func newMCPMux(cfg config, verifier personalmcp.Verifier, log *slog.Logger) (*http.ServeMux, error) {
	handler := &personalmcp.Handler{
		Reader: &personalmcp.Reader{
			BaseURL: cfg.HomeAssistantURL,
			Token:   cfg.HomeAssistantTok,
		},
		Verifier: verifier,
		Log:      log,
	}
	if cfg.GrimoireDatabaseURL != "" {
		campaigns, err := personalmcp.OpenCampaigns(cfg.GrimoireDatabaseURL)
		if err != nil {
			return nil, fmt.Errorf("GRIMOIRE_DATABASE_URL: %w", err)
		}
		handler.Campaigns = campaigns
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", handler)
	return mux, nil
}

// newVerifier returns the check for callers. It admits only cfg.Atespaces.
//
// invariant: HOME-1936-1
func newVerifier(cfg config, log *slog.Logger) (*actorjwt.Verifier, error) {
	return actorjwt.New(actorjwt.Options{
		Issuer:           cfg.Issuer,
		Audience:         cfg.Audience,
		CAFile:           cfg.CAFile,
		AllowedAtespaces: cfg.Atespaces,
		Logger:           log,
	})
}

// loadKeys fetches the signing keys until it has them, and then sets ready. It
// refreshes them until ctx ends. A failed refresh keeps the old keys, so it
// does not clear ready.
func loadKeys(ctx context.Context, verifier *actorjwt.Verifier, ready *atomic.Bool, log *slog.Logger) {
	for err := verifier.Refresh(ctx); err != nil; err = verifier.Refresh(ctx) {
		log.Error("no actor JWT keys yet", "err", err)
		time.Sleep(keyRetry)
	}
	ready.Store(true)
	verifier.Run(ctx)
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	verifier, err := newVerifier(cfg, log)
	if err != nil {
		return err
	}
	mcpMux, err := newMCPMux(cfg, verifier, log)
	if err != nil {
		return err
	}
	mcpListener, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return err
	}
	// Each connection takes memory. The gateway needs a few, and more than 100 wait.
	mcpListener = netutil.LimitListener(mcpListener, 100)
	adminListener, err := net.Listen("tcp", cfg.AdminAddr)
	if err != nil {
		return err
	}

	var ready atomic.Bool
	go loadKeys(ctx, verifier, &ready, log)

	mcpSrv := &http.Server{
		Handler:           mcpMux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       time.Minute,
		WriteTimeout:      time.Minute,
		MaxHeaderBytes:    16 << 10,
	}
	adminSrv := &http.Server{
		Handler:           newAdminMux(&ready),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
	}

	errCh := make(chan error, 2)
	go func() {
		if err := adminSrv.Serve(adminListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	go func() {
		if err := mcpSrv.Serve(mcpListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	log.Info("listening",
		"addr", mcpListener.Addr().String(),
		"admin_addr", adminListener.Addr().String(),
		"atespaces", cfg.Atespaces,
		"audience", cfg.Audience,
		"campaign_sessions", cfg.GrimoireDatabaseURL != "",
	)

	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-errCh:
	}

	ready.Store(false)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), drainBudget)
	defer cancel()
	if err := mcpSrv.Shutdown(shutdownCtx); err != nil {
		log.Error("stopped with calls still running", "err", err)
	}
	_ = adminSrv.Shutdown(shutdownCtx)
	return serveErr
}
