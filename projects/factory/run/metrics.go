package run

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

// Metrics holds the Prometheus series exported by factory-run. Every label uses
// a small fixed vocabulary, never request-derived strings.
type Metrics struct {
	Reg *prometheus.Registry

	Requests       *prometheus.CounterVec
	Duration       *prometheus.HistogramVec
	ChildrenActive prometheus.Gauge
	ATEErrors      *prometheus.CounterVec
}

// NewMetrics constructs and registers factory-run's Prometheus metrics.
func NewMetrics() *Metrics {
	reg := prometheus.NewRegistry()
	m := &Metrics{
		Reg: reg,
		Requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_run_requests_total",
			Help: "factory-run MCP tool calls and /eval requests (tool eval) by tool name and outcome.",
		}, []string{"tool", "outcome"}),
		Duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "factory_run_duration_seconds",
			Help:    "Latency of factory-run MCP tool calls and /eval requests in seconds.",
			Buckets: []float64{.01, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60},
		}, []string{"tool"}),
		ChildrenActive: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "factory_run_children_active",
			Help: "Number of single-use code-runner fork children currently in flight.",
		}),
		ATEErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_run_ate_errors_total",
			Help: "Substrate Control API failures by operation (create, egress_policy, resume, delete).",
		}, []string{"op"}),
	}
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		m.Requests,
		m.Duration,
		m.ChildrenActive,
		m.ATEErrors,
	)
	for _, tool := range []string{"find_tools", "run", "call"} {
		for _, outcome := range []string{"ok", "invalid", "refused", "create_error", "resume_error", "script_error", "timeout", "router_error", "upstream_error"} {
			m.Requests.WithLabelValues(tool, outcome)
		}
		m.Duration.WithLabelValues(tool)
	}
	for _, outcome := range []string{
		evalOK, evalInvalid, evalUnauthenticated, evalForbidden, evalReviewError, evalBusy, evalCreateError,
		evalEgressError, evalResumeError, evalScriptError, evalTimeout, evalRouterError, evalCanceled,
	} {
		m.Requests.WithLabelValues("eval", outcome)
	}
	m.Duration.WithLabelValues("eval")
	for _, op := range []string{"create", "egress_policy", "resume", "delete"} {
		m.ATEErrors.WithLabelValues(op)
	}
	return m
}
