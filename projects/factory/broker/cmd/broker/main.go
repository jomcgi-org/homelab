// Command broker is the factory credential broker: it relays model calls
// from kagent actors with the broker's own credentials, and mints GitHub App
// installation tokens per repository binding.
package main

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/broker/auth"
	"github.com/jomcgi/homelab/projects/factory/broker/config"
	"github.com/jomcgi/homelab/projects/factory/broker/github"
	"github.com/jomcgi/homelab/projects/factory/broker/grant"
	"github.com/jomcgi/homelab/projects/factory/broker/meshmeter"
	"github.com/jomcgi/homelab/projects/factory/broker/metrics"
	"github.com/jomcgi/homelab/projects/factory/broker/relay"
	"github.com/jomcgi/homelab/projects/factory/broker/toolmetrics"
	"github.com/jomcgi/homelab/projects/factory/broker/usage"
	"github.com/jomcgi/homelab/projects/factory/broker/v2grants"
	"github.com/jomcgi/homelab/projects/factory/connector/provenance"
	"github.com/jomcgi/homelab/projects/factory/mandoline/telemetry"
	"github.com/jomcgi/homelab/projects/factory/taskpin"
	sharedmetrics "github.com/jomcgi/homelab/projects/shared/go/tokenbroker/metrics"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/provider/codexchatgpt"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/quota"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/store"
	_ "github.com/lib/pq"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

const (
	// The kubelet kills the broker 30 seconds after SIGTERM. Open calls get
	// drainTime to finish. Those that do not are cut and get settleTime to
	// settle. The rest is for the last traces.
	drainTime  = 18 * time.Second
	settleTime = 6 * time.Second
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(logger); err != nil {
		logger.Error("broker stopped", "err", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" || os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") != "" {
		exporter, err := otlptracegrpc.New(ctx)
		if err != nil {
			return fmt.Errorf("initialize trace exporter: %w", err)
		}
		provider := sdktrace.NewTracerProvider(sdktrace.WithResource(resource.Default()), sdktrace.WithBatcher(exporter))
		otel.SetTracerProvider(provider)
		defer func() {
			flush, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := provider.Shutdown(flush); err != nil {
				logger.Error("trace shutdown failed", "err", err)
			}
		}()
	}
	cfg, err := config.Load(os.Getenv("BROKER_CONFIG"), os.Getenv)
	if err != nil {
		return err
	}
	restConfig, err := rest.InClusterConfig()
	if err != nil {
		return fmt.Errorf("in-cluster config: %w", err)
	}
	client, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return fmt.Errorf("kubernetes client: %w", err)
	}

	registry := prometheus.NewRegistry()
	registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	m := metrics.New()
	m.Register(registry)

	quotaStore := quota.NewStore()
	if cfg.Codex.QuotaConfigMap != "" {
		// The backend enforces the limit itself, so a failed state write
		// keeps the last committed reading rather than none.
		persistent, err := quota.NewPersistentStore(&store.QuotaStateStore{Client: client, Namespace: cfg.Namespace, Name: cfg.Codex.QuotaConfigMap}, quota.KeepCommittedOnWriteFailure())
		if err != nil {
			// Usable but empty: quota reads stay unobserved until a fresh
			// observation commits.
			logger.Error("quota state unavailable", "err", err)
		}
		quotaStore = persistent
	}
	registry.MustRegister(quotaCollector(quotaStore))

	d, err := build(ctx, cfg, client, quotaStore, m, logger)
	if err != nil {
		return err
	}
	var listeners map[string]http.Handler
	settle := func() error { return nil }
	if cfg.GitHubReviewEnabled() {
		go d.reviewMinter.Run(ctx)
		mux := http.NewServeMux()
		mux.HandleFunc("GET /healthz", healthz)
		mux.Handle("GET /metrics", promhttp.HandlerFor(registry, promhttp.HandlerOpts{}))
		d.registerReview(mux, cfg)
		listeners = map[string]http.Handler{cmp.Or(cfg.AdminListenAddr, cfg.ListenAddr): mux}
	} else {
		if dsn := os.Getenv("BROKER_USAGE_DATABASE_URL"); dsn != "" {
			db, err := sql.Open("postgres", dsn)
			if err != nil {
				return errors.New("open token accounting database")
			}
			defer db.Close()
			db.SetMaxOpenConns(8)
			db.SetMaxIdleConns(2)
			d.runStore = &usage.Store{DB: db}
			d.relay.TokenUsage = d.runStore
			if d.claude != nil {
				d.claude.TokenUsage = d.runStore
			}
		}
		if dsn := cfg.V2Grants.DatabaseURL; dsn != "" {
			v2DB, err := v2grants.Open(dsn)
			if err != nil {
				return err
			}
			defer v2DB.Close()
			store := &v2grants.Store{
				DB:                    v2DB,
				DefaultEstimateMicros: cfg.V2Grants.DefaultEstimateMicros,
				Logger:                logger,
			}
			var grants v2Grants = store
			if cfg.MeshMeter.Enabled() {
				meter := meshmeter.New(cfg.MeshMeter, store, logger)
				defer meter.Close()
				grants = meter
			}
			settle = d.useV2Grants(grants)
		}
		go d.adminVerifier.Run(ctx)
		go d.verifier.Run(ctx)
		go d.grants.Run(ctx)
		go d.usage.Run(ctx)
		if d.minter != nil {
			go d.minter.Run(ctx)
		} else {
			logger.Warn("GitHub App not configured; no tokens will be minted")
		}

		metricsHandler := promhttp.HandlerFor(registry, promhttp.HandlerOpts{})
		listeners = map[string]http.Handler{cfg.ListenAddr: d.handler(cfg, metricsHandler)}
		if cfg.AdminListenAddr != "" {
			listeners = map[string]http.Handler{
				cfg.ListenAddr:      d.relayHandler(),
				cfg.AdminListenAddr: d.adminHandler(cfg, metricsHandler),
			}
		}
	}
	servers := make([]*http.Server, 0, len(listeners))
	errc := make(chan error, len(listeners))
	for addr, handler := range listeners {
		server := &http.Server{
			Addr:              addr,
			Handler:           handler,
			ReadHeaderTimeout: 10 * time.Second,
			// Bounds the request body upload; responses stream without a
			// write timeout, ended instead by the relay's idle timeout.
			ReadTimeout: cfg.Codex.RequestReadTimeout.Duration,
			IdleTimeout: 2 * time.Minute,
		}
		servers = append(servers, server)
		go func() {
			logger.Info("broker listening", "addr", addr)
			errc <- server.ListenAndServe()
		}()
	}
	return waitForServers(ctx, servers, errc, drainTime, settle)
}

// v2Grants owns each reservation until it is closed.
type v2Grants interface {
	relay.V2GrantEnforcer
	Drain(context.Context) error
}

// useV2Grants makes the relays and the task pin route read the grants in
// v2. At shutdown, settle gives the calls that have ended settleTime to settle.
func (d *deps) useV2Grants(v2 v2Grants) (settle func() error) {
	d.relay.V2Grants = v2
	if d.claude != nil {
		d.claude.V2Grants = v2
	}
	d.taskPin = v2grants.TaskPinHandler(d.verifier, v2, d.taskPin)
	return func() error {
		ctx, cancel := context.WithTimeout(context.Background(), settleTime)
		defer cancel()
		return v2.Drain(ctx)
	}
}

// invariant: HOME-2253-2
// waitForServers returns after a signal or a failed listener, when no call is
// open. It stops new calls and gives the open ones drain to finish. Then it
// closes their connections, so that they end as if the actor had left, and
// waits until they have settled.
func waitForServers(ctx context.Context, servers []*http.Server, errc <-chan error, drain time.Duration, settle func() error) error {
	var failed error
	select {
	case failed = <-errc:
	case <-ctx.Done():
	}
	shutdown, stop := context.WithTimeout(context.Background(), drain)
	defer stop()
	var stopped sync.WaitGroup
	for _, server := range servers {
		stopped.Go(func() {
			if server.Shutdown(shutdown) != nil {
				_ = server.Close()
			}
		})
	}
	stopped.Wait()
	return errors.Join(failed, settle())
}

func quotaCollector(quotaStore *quota.Store) prometheus.Collector {
	return sharedmetrics.NewQuotaCollectorWithPrefix(metrics.Prefix, quotaStore, []string{relay.QuotaProvider, relay.ClaudeQuotaProvider})
}

type deps struct {
	runStore      *usage.Store
	adminVerifier *actorjwt.Verifier
	verifier      *actorjwt.Verifier
	grants        *grant.Manager
	relay         *relay.Relay
	claude        *relay.Claude
	taskPin       http.Handler
	// mandoline counts the Mandoline wrapper's calls (HOME-1461).
	mandoline http.Handler
	// usage keeps the grant's quota reading current between relayed calls.
	usage  *relay.UsageRefresher
	minter *github.Minter
	// reviewMinter mints the reviewer App's tokens; commentMinter its PR
	// comment tokens, apart so a permission the App lacks fails only those.
	// The comment token never leaves the broker: comments writes the
	// reviewer's PR comment with it.
	reviewMinter  *github.Minter
	commentMinter *github.Minter
	comments      *github.CommentProxy
	reviewer      *auth.Reviewer
}

func build(ctx context.Context, cfg config.Config, client kubernetes.Interface, quotaStore *quota.Store, m *metrics.Metrics, logger *slog.Logger) (*deps, error) {
	if cfg.GitHubReviewEnabled() {
		d := &deps{reviewer: &auth.Reviewer{Client: client, Audience: cfg.TokenReview.Audience, Logger: logger}}
		r := cfg.GitHubReview
		key, err := github.LoadPrivateKey(r.PrivateKeyFile)
		if err != nil {
			return nil, err
		}
		app := &github.App{APIURL: r.APIURL, AppID: r.AppID, InstallationID: r.InstallationID, Key: key}
		d.reviewMinter = &github.Minter{
			App:    app,
			Client: client, Bindings: cfg.ReviewBindings, SecretName: r.AgentSecretName,
			AgentPermissions: r.AgentPermissions, ConnectorPermissions: r.ConnectorPermissions,
			Interval: r.MintInterval.Duration, RetryInterval: time.Minute, ConnectorMinLife: 15 * time.Minute,
			AgentKind: "review_agent", TokenKind: "reviewer", Metrics: m, Logger: logger,
		}
		if len(r.CommentPermissions) > 0 && r.CommentAuthor != "" {
			// Mints for the comment proxy only; it never runs, so it writes
			// no agent Secret.
			d.commentMinter = &github.Minter{
				App: app, Bindings: cfg.ReviewBindings, ConnectorPermissions: r.CommentTokenPermissions(),
				ConnectorMinLife: 15 * time.Minute, TokenKind: "reviewer_comment", Metrics: m, Logger: logger,
			}
			d.comments = &github.CommentProxy{Minter: d.commentMinter, Author: r.CommentAuthor, Logger: logger}
		}
		return d, nil
	}
	verifier, err := actorjwt.New(actorjwt.Options{
		Issuer: cfg.ActorJWT.Issuer, Audience: cfg.ActorJWT.Audience, CAFile: cfg.ActorJWT.CAFile,
		RefreshInterval: cfg.ActorJWT.KeyRefreshInterval.Duration, MinRefetch: cfg.ActorJWT.MinKeyRefetch.Duration,
		AllowedAtespaces: cfg.ActorJWT.AllowedAtespaces, Logger: logger,
	})
	if err != nil {
		return nil, err
	}
	adminVerifier, err := actorjwt.New(actorjwt.Options{
		Issuer: cfg.AdminJWT.Issuer, Audience: cfg.AdminJWT.Audience, CAFile: cfg.AdminJWT.CAFile, Logger: logger,
	})
	if err != nil {
		return nil, err
	}
	grants := grant.New(grant.Options{
		Quota: quotaStore,
		Grant: cfg.Codex.Grant, Client: client, Namespace: cfg.Namespace, SecretPrefix: cfg.Codex.SecretPrefix,
		Adapter:             &codexchatgpt.Adapter{Issuer: cfg.Codex.AuthIssuer, HTTPClient: relay.WithoutRedirects(&http.Client{Timeout: 30 * time.Second})},
		RefreshBeforeExpiry: cfg.Codex.RefreshBeforeExpiry.Duration, MaxGrantAge: cfg.Codex.MaxGrantAge.Duration,
		CheckInterval: cfg.Codex.RefreshCheckInterval.Duration, Metrics: m, Logger: logger, Context: ctx,
	})
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 2 * time.Minute
	d := &deps{
		verifier:      verifier,
		adminVerifier: adminVerifier,
		grants:        grants,
		relay: &relay.Relay{
			Verifier: verifier, Tokens: grants, Upstream: cfg.Codex.UpstreamURL,
			// No overall timeout: responses stream for as long as a turn runs.
			Client: &http.Client{Transport: transport},
			Quota:  quotaStore, Metrics: m, Logger: logger, MaxRequestBytes: cfg.Codex.MaxRequestBytes,
			StreamIdleTimeout: cfg.Codex.StreamIdleTimeout.Duration, MaxConcurrent: cfg.Codex.MaxConcurrentRequests,
			MaxConcurrentPerActor: cfg.Codex.MaxConcurrentRequestsPerActor,
			TraceModels:           cfg.Codex.TraceModels,
			AllowedModels:         cfg.Codex.AllowedModels,
			ReasoningEffort:       cfg.Codex.ReasoningEffort,
		},
		usage: &relay.UsageRefresher{
			Tokens: grants, Upstream: cfg.Codex.UpstreamURL, Quota: quotaStore, Metrics: m, Logger: logger,
		},
		reviewer: &auth.Reviewer{Client: client, Audience: cfg.TokenReview.Audience, Logger: logger},
	}
	owners := map[string]string{}
	for _, role := range []struct {
		origin   string
		bindings []config.Binding
	}{{cfg.TaskPinOwnerURL, cfg.Bindings}, {cfg.ReviewTaskPinOwnerURL, cfg.ReviewBindings}} {
		if role.origin == "" {
			continue
		}
		for _, binding := range role.bindings {
			if owners[binding.Namespace] != "" {
				return nil, fmt.Errorf("ambiguous task pin owner in %s", binding.Namespace)
			}
			owners[binding.Namespace] = role.origin + taskpin.Path
		}
	}
	if len(owners) > 0 {
		d.taskPin = taskpin.Broker(verifier, owners)
	}
	var coding, review []string
	for _, b := range cfg.Bindings {
		coding = append(coding, b.Namespace)
	}
	for _, b := range cfg.ReviewBindings {
		review = append(review, b.Namespace)
	}
	d.mandoline = toolmetrics.Handler(verifier, m.Mandoline, toolmetrics.RoleOf(coding, review))
	if cfg.Claude.Enabled {
		d.claude = &relay.Claude{
			Quota: quotaStore, Verifier: verifier, APIKeyMode: cfg.Claude.APIKeyMode, TokenFile: cfg.Claude.TokenFile,
			ModelAllowlist: cfg.Claude.ModelAllowlist, ShedOnWarningAtespaces: cfg.Claude.ShedOnWarningAtespaces,
			Upstream: relay.ClaudeUpstream, Client: &http.Client{Transport: transport},
			Metrics: m, Logger: logger, MaxRequestBytes: cfg.Claude.MaxRequestBytes,
			MaxConcurrent: cfg.Claude.MaxConcurrentRequests, StreamIdleTimeout: cfg.Claude.StreamIdleTimeout.Duration,
		}
	}
	if cfg.GitHubEnabled() {
		key, err := github.LoadPrivateKey(cfg.GitHub.PrivateKeyFile)
		if err != nil {
			return nil, err
		}
		d.minter = &github.Minter{
			App:    &github.App{APIURL: cfg.GitHub.APIURL, AppID: cfg.GitHub.AppID, InstallationID: cfg.GitHub.InstallationID, Key: key},
			Client: client, Bindings: cfg.Bindings, SecretName: cfg.GitHub.AgentSecretName,
			AgentPermissions: cfg.GitHub.AgentPermissions, ConnectorPermissions: cfg.GitHub.ConnectorPermissions,
			Interval: cfg.GitHub.MintInterval.Duration, RetryInterval: time.Minute, ConnectorMinLife: 15 * time.Minute,
			Metrics: m, Logger: logger,
		}
	}

	return d, nil
}

// handler routes every endpoint on one listener. Everything except health
// and metrics authenticates: the relay by actor JWT, the rest by TokenReview.
func (d *deps) handler(cfg config.Config, metricsHandler http.Handler) http.Handler {
	mux := d.adminMux(cfg, metricsHandler)
	d.registerRelays(mux)
	return mux
}

// relayHandler serves only health and the relay, for actors.
func (d *deps) relayHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz)
	d.registerRelays(mux)
	return mux
}

func (d *deps) registerRelays(mux *http.ServeMux) {
	if d.taskPin != nil {
		mux.Handle(taskpin.Path, d.taskPin)
	}
	mux.Handle(telemetry.Path, d.mandoline)
	if d.claude != nil {
		mux.Handle("/anthropic/", d.claude)
	}
	mux.Handle("/", d.relay)
}

// adminHandler serves health, metrics, the admin endpoints, connector
// tokens and the shared quota read, and nothing else.
func (d *deps) adminHandler(cfg config.Config, metricsHandler http.Handler) http.Handler {
	mux := d.adminMux(cfg, metricsHandler)
	mux.Handle("/", http.NotFoundHandler())
	return mux
}

func (d *deps) adminMux(cfg config.Config, metricsHandler http.Handler) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz)
	mux.Handle("GET /metrics", metricsHandler)
	admin := d.grants.AdminHandler()
	breakGlass := d.reviewer.Require(cfg.TokenReview.AdminSubjects, admin)
	mux.Handle("/admin/", breakGlass)
	browser := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if token, ok := auth.BearerToken(r); ok && d.adminVerifier != nil {
			if subject, err := d.adminVerifier.AdminSubject(r.Context(), token); err == nil {
				if r.Method == "POST" && r.Header.Get("X-Codex-Login") != "start" {
					http.Error(w, "forbidden", 403)
					return
				}
				admin.ServeHTTP(w, r.WithContext(auth.WithUser(r.Context(), subject)))
				return
			}
		}
		breakGlass.ServeHTTP(w, r)
	})
	mux.Handle("/admin/codex/{$}", browser)
	mux.Handle("/admin/codex/login", browser)
	connector := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"factory_error":"github_not_configured"}` + "\n"))
	}))
	if d.minter != nil {
		connector = d.minter.ConnectorHandler()
		for _, binding := range d.minter.Bindings {
			if binding.Repository == "jomcgi-org/homelab" {
				publisher := &github.Minter{
					App: d.minter.App, Bindings: []config.Binding{binding},
					ConnectorPermissions: map[string]string{"contents": "write", "pull_requests": "write"},
					ConnectorMinLife:     15 * time.Minute, TokenKind: "leaderboard",
					Logger: d.minter.Logger, Metrics: d.minter.Metrics,
				}
				subject := "system:serviceaccount:" + cfg.Namespace + ":factory-leaderboard"
				mux.Handle("/github/leaderboard-token", d.reviewer.Require([]string{subject}, publisher.ConnectorHandler()))
				break
			}
		}
	}
	mux.Handle("/github/connector-token", d.reviewer.Require(cfg.TokenReview.ConnectorSubjects, connector))
	// Both dispatchers pause work until the shared grant reads usable.
	quotaSubjects := append(append([]string(nil), cfg.TokenReview.ConnectorSubjects...), cfg.TokenReview.ReviewerSubjects...)
	claude := d.claude
	if claude == nil {
		claude = &relay.Claude{Quota: d.relay.Quota}
	}
	mux.Handle("GET /claude/quota", d.reviewer.Require(quotaSubjects, claude.QuotaHandler()))
	mux.Handle("GET /codex/quota", d.reviewer.Require(quotaSubjects, d.relay.QuotaHandler()))
	mux.Handle("GET /quota/pressure", d.reviewer.Require(quotaSubjects, relay.PressureHandler(d.relay, claude)))
	mux.Handle("/runs/reviewer", d.reviewer.Require(cfg.TokenReview.ReviewerSubjects, d.runStore.ReviewerHandler(cfg.ReviewBindings)))
	mux.Handle(provenance.BindReviewerTaskPath, d.reviewer.Require(cfg.TokenReview.ReviewerSubjects, d.runStore.ReviewerTaskHandler(cfg.ReviewBindings, true)))
	mux.Handle(provenance.ReadReviewerPinPath, d.reviewer.Require(cfg.TokenReview.ReviewerSubjects, d.runStore.ReviewerTaskHandler(cfg.ReviewBindings, false)))
	return mux
}

func healthz(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) }

func (d *deps) registerReview(mux *http.ServeMux, cfg config.Config) {
	reviewer := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"factory_error":"github_review_not_configured"}` + "\n"))
	}))
	if d.reviewMinter != nil {
		reviewer = d.reviewMinter.ConnectorHandler()
	}
	mux.Handle("/github/reviewer-token", d.reviewer.Require(cfg.TokenReview.ReviewerSubjects, reviewer))
	comments := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"factory_error":"github_review_comments_not_configured"}` + "\n"))
	}))
	lines := comments
	if d.comments != nil {
		comments = d.comments
		lines = http.HandlerFunc(d.comments.PublishReviewComments)
	}
	// The reviewer's PR comment, written here so the comment token, which
	// could approve, never reaches the reviewer.
	mux.Handle("/github/reviewer-comments", d.reviewer.Require(cfg.TokenReview.ReviewerSubjects, comments))
	mux.Handle("/github/reviewer-review-comments", d.reviewer.Require(cfg.TokenReview.ReviewerSubjects, lines))
}
