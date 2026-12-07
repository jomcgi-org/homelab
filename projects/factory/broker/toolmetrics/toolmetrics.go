// Package toolmetrics counts agents' Mandoline calls (HOME-1461). The
// wrapper in each actor pod posts one enum-only event per call; actor pods
// never send OTLP (HOME-544-1).
package toolmetrics

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/broker/auth"
	"github.com/jomcgi/homelab/projects/factory/mandoline/telemetry"
	"github.com/prometheus/client_golang/prometheus"
)

// Verifier checks an actor JWT.
type Verifier interface {
	Verify(context.Context, string) (actorjwt.Identity, error)
}

// Metrics are the Mandoline families. Every label value comes from an enum
// in the telemetry package.
type Metrics struct {
	Calls        *prometheus.CounterVec
	Duration     *prometheus.HistogramVec
	StdoutBytes  *prometheus.HistogramVec
	EmptyResults *prometheus.CounterVec
	Warnings     *prometheus.CounterVec
	ActiveActors *prometheus.CounterVec
	ScopedCalls  *prometheus.CounterVec
	Rejected     *prometheus.CounterVec
}

func NewMetrics() *Metrics {
	m := &Metrics{
		Calls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_mandoline_calls_total", Help: "Agents' Mandoline calls by role, subcommand and outcome.",
		}, []string{"role", "subcommand", "outcome"}),
		Duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "factory_mandoline_duration_seconds", Help: "Mandoline call wall-clock time.",
			// 125 sits just above the wrapper's 120 s limit, so timeouts land
			// near 2 min instead of being interpolated toward 300.
			Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 15, 20, 30, 45, 60, 90, 125, 300, 600},
		}, []string{"role", "subcommand"}),
		StdoutBytes: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "factory_mandoline_stdout_bytes", Help: "Mandoline call output size in bytes.",
			Buckets: prometheus.ExponentialBuckets(256, 2, 17), // 256 B to 16 MiB
		}, []string{"role", "subcommand"}),
		EmptyResults: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_mandoline_empty_results_total", Help: "Successful Mandoline calls that found nothing.",
		}, []string{"role", "subcommand", "lang"}),
		Warnings: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_mandoline_warnings_total", Help: "Mandoline calls that logged a WARN line, whatever their outcome.",
		}, []string{"role", "subcommand"}),
		ActiveActors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_mandoline_active_actors_total", Help: "Distinct verified actor sessions that made at least one Mandoline call.",
		}, []string{"role"}),
		ScopedCalls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_mandoline_scoped_calls_total", Help: "Mandoline calls narrowed with a file target, --lang, --include, or a subdirectory -C.",
		}, []string{"role", "subcommand"}),
		Rejected: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_mandoline_telemetry_rejected_total", Help: "Rejected Mandoline telemetry posts by reason.",
		}, []string{"reason"}),
	}
	for _, reason := range rejectReasons {
		m.Rejected.WithLabelValues(reason)
	}
	// The dashboard divides increase() of these counters. increase() reads
	// a series' first sample as its start, so a series born at 1 loses that
	// call; a ratio of series with different lifetimes then drifts, and
	// can pass 100%. Every series therefore starts at 0, before any call.
	for _, role := range telemetry.Roles {
		m.ActiveActors.WithLabelValues(role)
		for _, sub := range telemetry.Subcommands {
			m.ScopedCalls.WithLabelValues(role, sub)
			for _, outcome := range telemetry.Outcomes {
				if outcome != legacyWarningOutcome {
					m.Calls.WithLabelValues(role, sub, outcome)
				}
			}
		}
	}
	return m
}

// legacyWarningOutcome is counted as "ok" with Warning set.
const legacyWarningOutcome = "parse_warning"

var rejectReasons = []string{"method", "token", "busy", "actor", "body", "enum"}

// RoleOf returns a role lookup for atespaces: coding binding namespaces are
// "coder", review binding namespaces "reviewer", names ending in "-planner"
// are "planner", the invariant agents' factory-fable and factory-arbiter
// (docs/agents/invariant-agents.md) are "fable" and "arbiter", and names
// containing "intsec" are "intsec".
func RoleOf(coding, review []string) func(string) string {
	roles := map[string]string{}
	for _, ns := range coding {
		roles[ns] = "coder"
	}
	for _, ns := range review {
		roles[ns] = "reviewer"
	}
	return func(atespace string) string {
		switch {
		case roles[atespace] != "":
			return roles[atespace]
		case strings.HasSuffix(atespace, "-planner"):
			return "planner"
		case atespace == "factory-fable":
			return "fable"
		case atespace == "factory-arbiter":
			return "arbiter"
		case strings.Contains(atespace, "intsec"):
			return "intsec"
		}
		return ""
	}
}

func (m *Metrics) Register(r prometheus.Registerer) {
	r.MustRegister(m.Calls, m.Duration, m.StdoutBytes, m.EmptyResults, m.Warnings, m.ActiveActors, m.ScopedCalls, m.Rejected)
}

const (
	maxTrackedActors = 4096
	actorSeenTTL     = 24 * time.Hour
)

type actorKey struct {
	atespace, actor string
}

type seenActors struct {
	mu    sync.Mutex
	items map[actorKey]time.Time
}

// mark records (atespace, actor) and reports whether it is newly active
// within actorSeenTTL. Bounded so high session churn cannot grow memory.
func (s *seenActors) mark(atespace, actor string, now time.Time) bool {
	if actor == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.items == nil {
		s.items = make(map[actorKey]time.Time)
	}
	key := actorKey{atespace: atespace, actor: actor}
	if exp, ok := s.items[key]; ok && now.Before(exp) {
		return false
	}
	if len(s.items) >= maxTrackedActors {
		for k, exp := range s.items {
			if !now.Before(exp) {
				delete(s.items, k)
			}
		}
		if len(s.items) >= maxTrackedActors {
			clear(s.items)
		}
	}
	s.items[key] = now.Add(actorSeenTTL)
	return true
}

// Handler serves POST telemetry.Path. It answers 204 for a counted event.
// roleOf maps the verified actor's atespace to its role; when it returns
// "", the event's own role, already checked against the enum, stays.
func Handler(verifier Verifier, m *Metrics, roleOf func(atespace string) string) http.Handler {
	active := make(chan struct{}, 32)
	var seen seenActors
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reject := func(status int, reason string) {
			m.Rejected.WithLabelValues(reason).Inc()
			http.Error(w, http.StatusText(status), status)
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			reject(http.StatusMethodNotAllowed, "method")
			return
		}
		raw, ok := auth.ActorToken(r)
		if !ok {
			reject(http.StatusUnauthorized, "token")
			return
		}
		select {
		case active <- struct{}{}:
			defer func() { <-active }()
		default:
			reject(http.StatusServiceUnavailable, "busy")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		id, err := verifier.Verify(ctx, raw)
		if err != nil {
			reject(http.StatusUnauthorized, "actor")
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, telemetry.MaxBytes+1))
		if err != nil || len(body) > telemetry.MaxBytes || r.URL.RawQuery != "" {
			reject(http.StatusBadRequest, "body")
			return
		}
		decoder := json.NewDecoder(bytes.NewReader(body))
		decoder.DisallowUnknownFields()
		var e telemetry.Event
		if decoder.Decode(&e) != nil || decoder.Decode(new(any)) != io.EOF {
			reject(http.StatusBadRequest, "body")
			return
		}
		if e.Validate() != nil {
			reject(http.StatusBadRequest, "enum")
			return
		}
		if roleOf != nil {
			if role := roleOf(id.Atespace); role != "" {
				e.Role = role
			}
		}
		if e.Outcome == legacyWarningOutcome { // a legacy wrapper's warned success
			e.Outcome, e.Warning = "ok", true
		}
		m.Calls.WithLabelValues(e.Role, e.Subcommand, e.Outcome).Inc()
		if seen.mark(id.Atespace, id.ActorName, time.Now()) {
			m.ActiveActors.WithLabelValues(e.Role).Inc()
		}
		if e.Scoped || (e.Lang != "none" && e.Lang != "") {
			m.ScopedCalls.WithLabelValues(e.Role, e.Subcommand).Inc()
		}
		if e.Warning {
			m.Warnings.WithLabelValues(e.Role, e.Subcommand).Inc()
		}
		m.Duration.WithLabelValues(e.Role, e.Subcommand).Observe(float64(e.DurationMS) / 1000)
		m.StdoutBytes.WithLabelValues(e.Role, e.Subcommand).Observe(float64(e.StdoutBytes))
		if e.EmptyResult {
			m.EmptyResults.WithLabelValues(e.Role, e.Subcommand, e.Lang).Inc()
		}
		w.WriteHeader(http.StatusNoContent)
	})
}
