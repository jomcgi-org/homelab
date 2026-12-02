package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/reaper"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	core "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
)

func currentCrash(ctx context.Context, space, session, uid string, version int64) (bool, error) {
	q := url.Values{"space": {space}, "session": {session}, "uid": {uid}, "version": {strconv.FormatInt(version, 10)}}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://factory-reaper:9090/crash?"+q.Encode(), nil)
	if err != nil {
		return false, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNoContent:
		return true, nil
	case http.StatusConflict:
		return false, nil
	default:
		return false, fmt.Errorf("reaper crash check: %s", resp.Status)
	}
}

func runReaper(log *slog.Logger) error {
	// FACTORY_REAPER_POOLS lists the pools whose demand the reaper publishes
	// even while they are idle, as "namespace/name=spare,..." (chart
	// templates/reaper.yaml). Pools with actors are published regardless.
	pools, err := reaper.ParsePools(os.Getenv("FACTORY_REAPER_POOLS"))
	if err != nil {
		return err
	}
	// FACTORY_REAPER_UNBOUND_POOLS lists the pools no connector binding sends
	// to, as "namespace/name,...": the reaper publishes their pending demand
	// at 0 (the connector publishes none for them). Each must also be in
	// FACTORY_REAPER_POOLS.
	unbound, err := reaper.ParsePools(os.Getenv("FACTORY_REAPER_UNBOUND_POOLS"))
	if err != nil {
		return err
	}
	if err := reaper.CheckUnbound(unbound, pools); err != nil {
		return err
	}
	demand := reaper.NewDemand(pools).Unbound(unbound)
	poolList := make([]reaper.Pool, 0, len(pools))
	for p := range pools {
		poolList = append(poolList, p)
	}
	health := newPassHealth(time.Now())
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}), demand,
		health.passes, health.last)
	addr := os.Getenv("FACTORY_REAPER_METRICS_ADDR")
	if addr == "" {
		addr = ":9090"
	}
	mux := http.NewServeMux()
	actors := openActorDB()
	defer actors.Close()
	mux.HandleFunc("GET /crash", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		version, err := strconv.ParseInt(q.Get("version"), 10, 64)
		if err != nil || version <= 0 || q.Get("uid") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		current, err := reaper.CurrentCrash(r.Context(), actors, q.Get("space"), q.Get("session"), q.Get("uid"), version)
		switch {
		case err != nil:
			w.WriteHeader(http.StatusServiceUnavailable)
		case current:
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusConflict)
		}
	})
	mux.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("reaper metrics server", "error", err)
		}
	}()
	defer srv.Close()

	cfg, err := rest.InClusterConfig()
	if err != nil {
		return err
	}
	cfg.Timeout = 5 * time.Second
	client, err := core.NewForConfig(cfg)
	if err != nil {
		return err
	}
	st, err := operatorStore()
	if err != nil {
		return err
	}
	defer st.DB.Close()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	// The census runs on its own timer, so a slow scan cannot let the census
	// age past the point where the series disappear.
	go runCensus(ctx, log, actors, demand, health)
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	var schemaReady bool
	var lease *reaper.Lease
	defer func() { lease.Close() }()
	for {
		pass, cancel := context.WithTimeout(ctx, 45*time.Second)
		if !schemaReady {
			// Apply commits the loss table, its grants and the migration record
			// in one transaction. Other connections see them together.
			err = st.DB.QueryRowContext(pass, `SELECT to_regclass('public.unassigned_worker_loss') IS NOT NULL`).Scan(&schemaReady)
		}
		if err == nil && schemaReady && lease == nil {
			lease, err = reaper.TryLease(pass, st.DB)
		}
		switch {
		case err != nil:
			log.Error("worker reaper lease", "error", err)
			health.observe("scan", "error", time.Now())
		case !schemaReady:
			log.Info("worker reaper waiting for connector migration")
			health.observe("scan", "waiting", time.Now())
		case lease == nil:
			log.Info("worker reaper lease held elsewhere")
			health.observe("scan", "standby", time.Now())
		default:
			err = reaper.Scan(pass, actors, st.DB, client, lease)
			if errors.Is(err, reaper.ErrNotLeader) {
				lease.Close()
				lease = nil // Take a new lease, and a new epoch, next pass.
			}
			if err != nil {
				log.Error("worker reaper scan", "error", err)
				health.observe("scan", "error", time.Now())
			} else {
				health.observe("scan", "ok", time.Now())
			}
			if lease != nil {
				lease = lease.ApplyCensus(pass, log, client, poolList, demand)
			}
		}
		cancel()
		err = nil
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// runCensus counts the busy workers of every pool each 15 s and publishes them.
// It only reads. A failed or unreadable census drops the published series.
func runCensus(ctx context.Context, log *slog.Logger, actors *sql.DB, demand *reaper.Demand, health passHealth) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		pass, cancel := context.WithTimeout(ctx, 10*time.Second)
		snap, err := reaper.Take(pass, actors)
		cancel()
		if err != nil {
			demand.Invalidate()
			log.Error("worker pool census", "error", err)
			health.observe("census", "error", time.Now())
		} else {
			demand.Observe(snap)
			health.observe("census", "ok", time.Now())
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// passHealth counts each reaper loop's passes by result and records the
// loop's last successful pass, so FactoryReaperFailing pages when a loop
// keeps failing (HOME-1150). Before this a failed pass only logged: from
// 2026-11-21 every scan failed for 14 h and no one knew. The last-success
// time starts at the process start, which gives a new pod 15 minutes.
type passHealth struct {
	passes *prometheus.CounterVec
	last   *prometheus.GaugeVec
}

var (
	reaperLoops   = []string{"scan", "census"}
	reaperResults = []string{"ok", "error", "waiting", "standby"}
)

func newPassHealth(start time.Time) passHealth {
	h := passHealth{
		passes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_reaper_passes_total",
			Help: "Worker reaper loop passes, by loop (scan, census) and result (ok, error, waiting, standby).",
		}, []string{"loop", "result"}),
		last: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "factory_reaper_last_success_timestamp_seconds",
			Help: "Unix time of each reaper loop's last successful pass; the process start until the first one.",
		}, []string{"loop"}),
	}
	for _, loop := range reaperLoops {
		h.last.WithLabelValues(loop).Set(float64(start.Unix()))
		for _, result := range reaperResults {
			h.passes.WithLabelValues(loop, result)
		}
	}
	return h
}

func (h passHealth) observe(loop, result string, now time.Time) {
	h.passes.WithLabelValues(loop, result).Inc()
	if result == "ok" {
		h.last.WithLabelValues(loop).Set(float64(now.Unix()))
	}
}
