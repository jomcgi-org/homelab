package clusterop

import (
	"math"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// The modes and the outcomes of a capacity review.
const (
	ModeObserve = "observe"
	ModeEnforce = "enforce"

	OutcomeFits       = "fits"
	OutcomeWouldBlock = "would_block"
	OutcomeBlocked    = "blocked"
	OutcomeUnknown    = "unknown" // no complete answer; the enforce mode then blocks
)

// ObserveTarget is the number of reviewed pull requests after which the capacity
// review may block (docs/agents/evolution.md).
const ObserveTarget = 10

// ReviewMetrics counts the capacity reviews.
type ReviewMetrics struct {
	reviews, prs *prometheus.CounterVec

	mu   sync.Mutex
	seen []string
}

// NewReviewMetrics registers the counters of the capacity review.
func NewReviewMetrics(reg prometheus.Registerer) *ReviewMetrics {
	m := &ReviewMetrics{
		reviews: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_v2_capacity_reviews_total",
			Help: "Capacity reviews of pull request heads, by mode and outcome.",
		}, []string{"mode", "outcome"}),
		prs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_v2_capacity_review_prs_total",
			Help: "Pull requests with a capacity review that had data. The observe mode needs " + strconv.Itoa(ObserveTarget) + ".",
		}, []string{"mode"}),
	}
	reg.MustRegister(m.reviews, m.prs)
	return m
}

const maxSeenPRs = 1024

// Record counts one review of a head.
func (m *ReviewMetrics) Record(pr, mode, outcome string) {
	if m == nil {
		return
	}
	m.reviews.WithLabelValues(mode, outcome).Inc()
	m.mu.Lock()
	defer m.mu.Unlock()
	if key := mode + " " + pr; outcome != OutcomeUnknown && !slices.Contains(m.seen, key) {
		if m.seen = append(m.seen, key); len(m.seen) > maxSeenPRs {
			m.seen = slices.Delete(m.seen, 0, maxSeenPRs/2)
		}
		m.prs.WithLabelValues(mode).Inc()
	}
}

// IncidentMetrics counts what the incident responder does.
type IncidentMetrics struct {
	detections, actions, suppressed *prometheus.CounterVec
	failures                        prometheus.Counter
	stall, lastPass                 prometheus.Gauge
}

// NewIncidentMetrics registers the metrics of the incident responder. Each series
// exists from the start, so an increase from zero shows in a query.
func NewIncidentMetrics(reg prometheus.Registerer) *IncidentMetrics {
	m := &IncidentMetrics{
		detections: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_v2_cluster_incident_detections_total",
			Help: "Incidents that a pass of cluster-operator-incident saw. One incident counts in each pass.",
		}, []string{"trigger"}),
		actions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_v2_cluster_incident_actions_total",
			Help: "Issues that the responder filed, by action.",
		}, []string{"trigger", "action"}),
		suppressed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_v2_cluster_incident_suppressions_total",
			Help: "Incidents that got no new issue, because one is open or its cooldown runs.",
		}, []string{"trigger"}),
		failures: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "factory_v2_cluster_incident_failures_total",
			Help: "Passes of the responder with a failed query or tracker call.",
		}),
		stall: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "factory_v2_pipeline_stall_seconds",
			Help: "Time since the last progress of the factory pipeline with open work. Zero without a stall, and NaN without data.",
		}),
		lastPass: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "factory_v2_cluster_incident_last_success_timestamp_seconds",
			Help: "End of the last pass of the responder that read all its sources and filed its issues. Zero before the first one.",
		}),
	}
	for _, t := range Incidents {
		m.detections.WithLabelValues(t)
		m.suppressed.WithLabelValues(t)
	}
	reg.MustRegister(m.detections, m.actions, m.suppressed, m.failures, m.stall, m.lastPass)
	return m
}

func (m *IncidentMetrics) Detected(d Detection) {
	if m == nil {
		return
	}
	for _, r := range d.Reports {
		m.detections.WithLabelValues(r.Trigger).Inc()
	}
	if d.StallUnknown && d.Stall == 0 {
		m.stall.Set(math.NaN())
		return
	}
	m.stall.Set(d.Stall.Seconds())
}

// Passed notes the end of a pass without a failure.
func (m *IncidentMetrics) Passed(at time.Time) {
	if m != nil {
		m.lastPass.Set(float64(at.Unix()))
	}
}

func (m *IncidentMetrics) Filed(r IncidentReport) {
	if m != nil {
		m.actions.WithLabelValues(r.Trigger, string(r.Action)).Inc()
	}
}

func (m *IncidentMetrics) Suppressed(r IncidentReport) {
	if m != nil {
		m.suppressed.WithLabelValues(r.Trigger).Inc()
	}
}

func (m *IncidentMetrics) Failed() {
	if m != nil {
		m.failures.Inc()
	}
}
