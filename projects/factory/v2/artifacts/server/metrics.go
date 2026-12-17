package server

import (
	"context"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/store"
)

// Metrics holds aggregate Prometheus counters for factory-artifacts and
// factory-artifacts-intsec. No sensitive prompt/finding text is ever placed
// in metric labels.
type Metrics struct {
	Requests            *prometheus.CounterVec
	ActorRejections     *prometheus.CounterVec
	BlobUploads         *prometheus.CounterVec
	Commits             *prometheus.CounterVec
	Events              *prometheus.CounterVec
	OTLPSpans           *prometheus.CounterVec
	ReviewShadowDiffs   *prometheus.CounterVec
	PendingDemandErrors prometheus.Counter
}

// NewMetrics builds the service's Prometheus counters.
func NewMetrics() *Metrics {
	return &Metrics{
		Requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_artifacts_http_requests_total",
			Help: "HTTP requests handled by factory-artifacts by mode, route, and status class.",
		}, []string{"mode", "route", "code"}),
		ActorRejections: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_artifacts_actor_rejections_total",
			Help: "Rejected actor requests by mode and fixed reason.",
		}, []string{"mode", "reason"}),
		BlobUploads: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_artifacts_blob_uploads_total",
			Help: "Actor blob uploads by mode and outcome.",
		}, []string{"mode", "outcome"}),
		Commits: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_artifacts_commits_total",
			Help: "Actor turn commits by mode and outcome.",
		}, []string{"mode", "outcome"}),
		Events: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_artifacts_events_total",
			Help: "Actor interactive stream events by mode and type.",
		}, []string{"mode", "type"}),
		OTLPSpans: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_artifacts_otlp_spans_total",
			Help: "Allowlisted OTLP spans relayed by outcome (standard mode only).",
		}, []string{"outcome"}),
		ReviewShadowDiffs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_v2_review_shadow_diffs_total",
			Help: "Review shadow diffs recorded by v1/v2 parity outcome.",
		}, []string{"parity"}),
		PendingDemandErrors: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "factory_artifacts_pending_demand_errors_total",
			Help: "Failed Postgres queries while scraping pending WorkerPool demand.",
		}),
	}
}

// Register attaches all counters and the pending-demand collector to reg.
func (m *Metrics) Register(reg prometheus.Registerer, st *store.Store, ownedPools []store.PoolKey, logger *slog.Logger) {
	reg.MustRegister(
		m.Requests,
		m.ActorRejections,
		m.BlobUploads,
		m.Commits,
		m.Events,
		m.OTLPSpans,
		m.ReviewShadowDiffs,
		m.PendingDemandErrors,
	)
	if st != nil {
		reg.MustRegister(&PendingDemandCollector{
			Store:      st,
			OwnedPools: ownedPools,
			Errors:     m.PendingDemandErrors,
			Logger:     logger,
		})
	}
}

// PendingDemandCollector exports factory_worker_pool_demand{pool_namespace,pool,source="pending"}
// from unexpired reserved grants, emitting zero series for all configured owned pools
// so prometheus-adapter always observes source="pending".
type PendingDemandCollector struct {
	Store      *store.Store
	OwnedPools []store.PoolKey
	Errors     prometheus.Counter
	Logger     *slog.Logger
}

var pendingDemandDesc = prometheus.NewDesc(
	"factory_worker_pool_demand",
	"Number of active or pending turns demanding capacity in a WorkerPool.",
	[]string{"pool_namespace", "pool", "source"},
	nil,
)

func (c *PendingDemandCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- pendingDemandDesc
}

func (c *PendingDemandCollector) Collect(ch chan<- prometheus.Metric) {
	counts := make(map[store.PoolKey]int64, len(c.OwnedPools))
	for _, p := range c.OwnedPools {
		if p.PoolNamespace != "" && p.PoolName != "" {
			counts[p] = 0
		}
	}
	if c.Store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		dbCounts, err := c.Store.PendingDemandByPool(ctx)
		cancel()
		if err != nil {
			if c.Errors != nil {
				c.Errors.Inc()
			}
			if c.Logger != nil {
				c.Logger.Warn("pending demand scrape failed", "err", err)
			}
			// Fail closed: omit source="pending" series on DB error so
			// prometheus-adapter refuses to undercount and scale active pools to 0.
			return
		}
		for k, v := range dbCounts {
			counts[k] = v
		}
	}
	for k, v := range counts {
		ch <- prometheus.MustNewConstMetric(
			pendingDemandDesc,
			prometheus.GaugeValue,
			float64(v),
			k.PoolNamespace,
			k.PoolName,
			"pending",
		)
	}
}
