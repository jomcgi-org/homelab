package main

import (
	"net/http"
	"sync/atomic"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

const (
	bazelRBEPoolNamespace = "substrate-bazel-rbe"
	bazelRBEPoolName      = "bazel-rbe"
)

// Metrics holds Prometheus metrics and readiness state for bazel-scaleset-bridge.
type Metrics struct {
	registry      *prometheus.Registry
	runnersActive prometheus.Gauge
	forksTotal    *prometheus.CounterVec
	jobsCompleted *prometheus.CounterVec
	reapedTotal   prometheus.Counter
	forkDuration  prometheus.Histogram
	poolDemand    *prometheus.GaugeVec
	poolSpare     *prometheus.GaugeVec
	ready         atomic.Bool
}

// NewMetrics constructs an isolated Prometheus registry for the bridge.
func NewMetrics() *Metrics {
	reg := prometheus.NewRegistry()
	m := &Metrics{
		registry: reg,
		runnersActive: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "bazel_scaleset_runners_active",
			Help: "Number of active Bazel runner actors tracked by the bridge.",
		}),
		forksTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bazel_scaleset_forks_total",
			Help: "Total Bazel runner spawn attempts by result.",
		}, []string{"result"}),
		jobsCompleted: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bazel_scaleset_jobs_completed_total",
			Help: "Total GitHub Actions jobs completed by result.",
		}, []string{"result"}),
		reapedTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "bazel_scaleset_reaped_actors_total",
			Help: "Total exited or crashed Bazel runner actors reaped in background sweeps.",
		}),
		forkDuration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "bazel_scaleset_fork_duration_seconds",
			Help:    "End-to-end duration from CreateActor through /run-jit acceptance.",
			Buckets: []float64{0.1, 0.25, 0.5, 1, 2, 5, 10, 30},
		}),
		poolDemand: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "factory_worker_pool_demand",
			Help: "Worker pods needed by WorkerPool/bazel-rbe, split by source (actors, pending) for prometheus-adapter.",
		}, []string{"pool_namespace", "pool", "source"}),
		poolSpare: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "factory_worker_pool_spare",
			Help: "Extra spare worker pods requested for WorkerPool/bazel-rbe while active.",
		}, []string{"pool_namespace", "pool"}),
	}
	reg.MustRegister(
		m.runnersActive,
		m.forksTotal,
		m.jobsCompleted,
		m.reapedTotal,
		m.forkDuration,
		m.poolDemand,
		m.poolSpare,
	)
	m.SetPoolDemand(0, 0)
	m.poolSpare.WithLabelValues(bazelRBEPoolNamespace, bazelRBEPoolName).Set(0)
	return m
}

// SetPoolDemand publishes worker pod demand for WorkerPool/bazel-rbe so
// prometheus-adapter serves factory_worker_pool_workers_wanted to its HPA.
func (m *Metrics) SetPoolDemand(actors, pending int) {
	m.poolDemand.WithLabelValues(bazelRBEPoolNamespace, bazelRBEPoolName, "actors").Set(float64(max(0, actors)))
	m.poolDemand.WithLabelValues(bazelRBEPoolNamespace, bazelRBEPoolName, "pending").Set(float64(max(0, pending)))
}

// SetReady sets the /readyz probe status.
func (m *Metrics) SetReady(v bool) {
	m.ready.Store(v)
}

// Handler returns an HTTP handler serving /healthz, /readyz, and /metrics.
func (m *Metrics) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !m.ready.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("not ready\n"))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ready\n"))
	})
	mux.Handle("/metrics", promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{}))
	return mux
}
