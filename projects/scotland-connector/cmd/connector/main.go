// Command connector serves the public Scotland connector: a read-only REST API
// under /v1 and an MCP endpoint at /mcp, both answering from an in-memory
// dataset refreshed from R2. Health, readiness and metrics are on a separate
// admin listener that the public route never reaches.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/connector"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/httpapi"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/mcp"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/meter"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/r2"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/store"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type config struct {
	listenAddr, adminAddr            string
	r2Endpoint, r2Region             string
	r2Creds                          r2.Credentials
	bucket, sitesKey, historyKey     string
	forecastBucket, forecastManifest string
	walksKey                         string
	hikesBucket, hikesManifest       string
	warningsEnabled                  bool
	warningsBucket, warningsKey      string
	auroraKey                        string
	ukvEnabled                       bool
	summitsKey                       string
	refreshInterval, shutdownGrace   time.Duration
	publicBaseURL, version           string
	allowedOrigins                   []string
	hillsEnabled                     bool
	hillsKey                         string
	roadworksEnabled                 bool
	roadworksKey                     string
}

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func loadConfig() (config, error) {
	c := config{
		listenAddr:       env("LISTEN_ADDR", ":8080"),
		adminAddr:        env("ADMIN_ADDR", ":9090"),
		r2Endpoint:       env("R2_ENDPOINT", ""),
		r2Region:         env("AWS_REGION", "auto"),
		r2Creds:          r2.Credentials{AccessKeyID: env("S3_ACCESS_KEY_ID", ""), SecretAccessKey: env("S3_SECRET_ACCESS_KEY", "")},
		bucket:           env("STARS_BUCKET", "stars"),
		sitesKey:         env("STARS_SITES_KEY", "sites.json"),
		historyKey:       env("STARS_HISTORY_KEY", "history-map.json"),
		forecastBucket:   env("STARS_FORECAST_BUCKET", ""),
		forecastManifest: env("STARS_FORECAST_MANIFEST_KEY", ""),
		walksKey:         env("STARS_WALKS_KEY", "walks.json"),
		hikesBucket:      env("HIKES_MANIFEST_BUCKET", ""),
		hikesManifest:    env("HIKES_MANIFEST_KEY", ""),
		warningsKey:      env("STARS_WARNINGS_KEY", "warnings.json"),
		warningsBucket:   env("STARS_WARNINGS_BUCKET", ""),
		auroraKey:        env("STARS_AURORA_KEY", "aurora.json"),
		summitsKey:       env("UKV_SUMMITS_KEY", "summits.json"),
		publicBaseURL:    strings.TrimRight(env("PUBLIC_BASE_URL", ""), "/"),
		version:          env("SERVICE_VERSION", "dev"),
		allowedOrigins:   strings.Split(env("MCP_ALLOWED_ORIGINS", "https://claude.ai,https://claude.com,https://chatgpt.com"), ","),
		hillsKey:         env("STARS_HILLS_KEY", "hills.json"),
		roadworksKey:     env("ROADWORKS_KEY", "roadworks.json"),
	}
	switch env("ROADWORKS_ENABLED", "false") {
	case "false":
	case "true":
		c.roadworksEnabled = true
	default:
		return c, errors.New("ROADWORKS_ENABLED must be true or false")
	}
	var err error
	switch env("WARNINGS_ENABLED", "false") {
	case "false":
	case "true":
		c.warningsEnabled = true
	default:
		return c, errors.New("WARNINGS_ENABLED must be true or false")
	}
	switch env("HILLS_ENABLED", "false") {
	case "false":
	case "true":
		c.hillsEnabled = true
	default:
		return c, errors.New("HILLS_ENABLED must be true or false")
	}
	switch env("UKV_CONSUMER_ENABLED", "false") {
	case "false":
	case "true":
		c.ukvEnabled = true
	default:
		return c, errors.New("UKV_CONSUMER_ENABLED must be true or false")
	}
	if c.refreshInterval, err = time.ParseDuration(env("REFRESH_INTERVAL", "60s")); err != nil || c.refreshInterval < 5*time.Second {
		return c, fmt.Errorf("REFRESH_INTERVAL must be a duration of at least 5s")
	}
	if c.shutdownGrace, err = time.ParseDuration(env("SHUTDOWN_GRACE", "20s")); err != nil {
		return c, fmt.Errorf("SHUTDOWN_GRACE: %w", err)
	}
	if c.r2Endpoint == "" {
		return c, errors.New("R2_ENDPOINT is required")
	}
	if (c.forecastBucket == "") != (c.forecastManifest == "") {
		return c, errors.New("STARS_FORECAST_BUCKET and STARS_FORECAST_MANIFEST_KEY must be set together")
	}
	if (c.hikesBucket == "") != (c.hikesManifest == "") {
		return c, errors.New("HIKES_MANIFEST_BUCKET and HIKES_MANIFEST_KEY must be set together")
	}
	return c, nil
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("connector exiting", "err", err)
		os.Exit(1)
	}
}

// app is the wired service: the public and admin handlers over the stars
// store (which gates readiness) and the optional walk store.
type app struct {
	public, admin http.Handler
	store         *store.Store
	walks         *store.WalkStore
	aurora        *store.AuroraStore
	warnings      *store.WarningsStore
	hills         *store.HillStore
	summits       *store.SummitStore
	access        *store.AccessStore
	roadworks     *store.RoadworksStore
	draining      *atomic.Bool
}

func newApp(cfg config, log *slog.Logger, httpClient *http.Client) (*app, error) {
	client, err := r2.New(cfg.r2Endpoint, cfg.r2Region, cfg.r2Creds, httpClient)
	if err != nil {
		return nil, err
	}
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	m := meter.New(reg)

	forecast := store.Config{Bucket: cfg.bucket, SitesKey: cfg.sitesKey, HistoryKey: cfg.historyKey, Interval: cfg.refreshInterval}
	if cfg.forecastManifest != "" {
		forecast.Bucket = cfg.forecastBucket
		forecast.ManifestKey = cfg.forecastManifest
	}
	st := store.New(forecast, client, log)
	reg.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "scotland_connector_forecast_age_seconds",
		Help: "Seconds since the MET Norway fetch time of the live snapshot, which at least half of its sites reach.",
	}, func() float64 {
		if ds := st.Current(); ds != nil && !ds.FetchedAt.IsZero() {
			return time.Since(ds.FetchedAt).Seconds()
		}
		return -1
	}))

	ws := store.NewWalks(env("HIKES_BUCKET", cfg.bucket), cfg.walksKey, cfg.refreshInterval, client, log)
	if cfg.hikesManifest != "" {
		ws = store.NewWalksManifest(cfg.hikesBucket, cfg.hikesManifest, cfg.hillsEnabled, cfg.refreshInterval, client, log)
	}
	reg.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "scotland_connector_walks_forecast_age_seconds",
		Help: "Seconds since the newest MET Norway fetch that at least half of the walks in the live snapshot reach.",
	}, func() float64 {
		if wd := ws.Current(); wd != nil && !wd.FetchedAt.IsZero() {
			return time.Since(wd.FetchedAt).Seconds()
		}
		return -1
	}))
	as := store.NewAurora(cfg.bucket, cfg.auroraKey, cfg.refreshInterval, client, log)
	svc := &connector.Service{AuroraData: as, Data: st, Walks: ws, MethodURL: cfg.publicBaseURL + "/v1/method", Now: time.Now}
	var hs *store.HillStore
	if cfg.hillsEnabled {
		hs = store.NewHills(cfg.bucket, cfg.hillsKey, cfg.refreshInterval, client, log)
		svc.Hills = hs // allows the hill filters
		if cfg.hikesManifest != "" {
			hs = nil // the manifest names its own hill index, so nothing polls hillsKey
		}
	}
	var ss *store.SummitStore
	if cfg.ukvEnabled {
		// UKV_SUMMITS_BUCKET and ROADWORKS_BUCKET select a factory writer's
		// public bucket; empty keeps STARS_BUCKET.
		ss = store.NewSummits(true, env("UKV_SUMMITS_BUCKET", cfg.bucket), cfg.summitsKey, cfg.refreshInterval, client, log)
		svc.UKVEnabled = true
		svc.SummitData = ss
	}
	var warningsStore *store.WarningsStore
	if cfg.warningsEnabled {
		bucket := cfg.bucket
		if cfg.warningsBucket != "" {
			bucket = cfg.warningsBucket
		}
		warningsStore = store.NewWarnings(bucket, cfg.warningsKey, 60*time.Second, client, log)
		svc.WarningsData = warningsStore
	}
	bucket, key := env("HIKES_BUCKET", "hikes"), "public-transport.json"
	if cfg.hikesManifest != "" {
		bucket = cfg.hikesBucket
		key = path.Join(path.Dir(cfg.hikesManifest), key)
	}
	access := store.NewAccess(bucket, key, cfg.refreshInterval, client, log)
	svc.AccessData = access.Current
	var rs *store.RoadworksStore
	if cfg.roadworksEnabled {
		rs = store.NewRoadworks(env("ROADWORKS_BUCKET", cfg.bucket), cfg.roadworksKey, cfg.refreshInterval, client, log)
		svc.RoadworksData = rs
	}
	info := mcp.ServerInfo{Name: "scotland-connector", Title: "Scotland outdoors", Version: cfg.version}

	api, err := httpapi.New(svc, m, log, cfg.publicBaseURL)
	if err != nil {
		return nil, err
	}
	methodText, openAPIText := api.Documents()
	mcpHandler := mcp.New(svc, m, log, info, cfg.allowedOrigins, methodText, openAPIText)
	// A plain dispatch rather than a ServeMux: the mux answers "/v1" and
	// unclean paths with a 301 to a root-relative Location, which behind a
	// prefix-stripping route (jomcgi.dev/scotland) sends the client out of
	// the prefix. The API handler 404s those paths itself.
	public := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case p == "/mcp":
			mcpHandler.ServeHTTP(w, r)
		case p == "/v1" || strings.HasPrefix(p, "/v1/"):
			api.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	})

	draining := new(atomic.Bool)
	admin := http.NewServeMux()
	admin.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	admin.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		ds := st.Current()
		status := http.StatusOK
		if ds == nil || draining.Load() {
			status = http.StatusServiceUnavailable
		}
		body := map[string]any{"ready": status == http.StatusOK, "draining": draining.Load(), "last_checked": st.LastChecked()}
		if ds != nil {
			body["sites"], body["data_version"], body["forecast_fetched_at"] = len(ds.Sites), ds.Version, ds.FetchedAt
		}
		if wd := ws.Current(); wd != nil {
			body["walks"], body["walks_version"] = len(wd.Walks), wd.Version
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	})
	admin.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	return &app{public: public, admin: admin, store: st, walks: ws, aurora: as, warnings: warningsStore, hills: hs, access: access, roadworks: rs, summits: ss, draining: draining}, nil
}

// loadUntilReady retries the first load with backoff, then polls forever.
func (a *app) loadUntilReady(ctx context.Context, log *slog.Logger) {
	for backoff := time.Second; ctx.Err() == nil; backoff = min(2*backoff, 30*time.Second) {
		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := a.store.Refresh(rctx)
		cancel()
		if err == nil {
			break
		}
		log.Warn("initial stars snapshot load failed", "err", err, "retry_in", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
	}
	a.store.Run(ctx)
}

func run(log *slog.Logger) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	a, err := newApp(cfg, log, &http.Client{Timeout: 30 * time.Second})
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	publicSrv := &http.Server{
		Addr:              cfg.listenAddr,
		Handler:           a.public,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	adminSrv := &http.Server{Addr: cfg.adminAddr, Handler: a.admin, ReadHeaderTimeout: 5 * time.Second}
	errc := make(chan error, 2)
	for _, srv := range []*http.Server{publicSrv, adminSrv} {
		go func() {
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		}()
	}

	go a.loadUntilReady(ctx, log)
	go a.walks.Run(ctx)
	if a.warnings != nil {
		go a.warnings.Run(ctx)
	}
	if a.hills != nil {
		go a.hills.Run(ctx)
	}
	if a.summits != nil {
		go a.summits.Run(ctx)
	}
	if a.access != nil {
		go a.access.Run(ctx)
	}
	if a.roadworks != nil {
		go a.roadworks.Run(ctx)
	}
	go a.aurora.Run(ctx)
	log.Info("connector listening", "public", cfg.listenAddr, "admin", cfg.adminAddr, "version", cfg.version)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	// Fail readiness first so endpoints drop this pod, then drain. The pod's
	// preStop sleep covers endpoint propagation before SIGTERM arrives.
	a.draining.Store(true)
	sctx, cancel := context.WithTimeout(context.Background(), cfg.shutdownGrace)
	defer cancel()
	err = publicSrv.Shutdown(sctx)
	_ = adminSrv.Shutdown(sctx)
	return err
}
