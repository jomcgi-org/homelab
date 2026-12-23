// Package metrics holds the factory broker's Prometheus metrics. Every label
// takes values from a fixed set or from configuration, never from requests.
package metrics

import (
	"errors"
	"fmt"
	"net/url"
	"sync"

	"github.com/jomcgi/homelab/projects/factory/broker/toolmetrics"
	shared "github.com/jomcgi/homelab/projects/shared/go/tokenbroker/metrics"
	"github.com/prometheus/client_golang/prometheus"
)

// Prefix names the broker's metric families, including the shared token
// broker refresh and quota families.
const Prefix = "factory_broker"

// GrantStates are the values of the grant state gauge's state label.
var GrantStates = []string{"ready", "login_required", "refresh_blocked", "missing", "error"}

// UsageRefreshOutcomes are the values of the usage refresh counter's outcome
// label.
var UsageRefreshOutcomes = []string{
	"refreshed", "login_required", "token_error", "http_error", "authorization_error", "decode_error", "store_error",
}

type Metrics struct {
	// Shared refresh counters from the token broker library.
	Refresh *shared.Metrics
	// GrantState is 1 for the grant's current state and 0 otherwise.
	GrantState *prometheus.GaugeVec
	planMu     sync.Mutex
	grantPlan  *prometheus.GaugeVec
	// GrantExpiry is the access token expiry as Unix seconds.
	GrantExpiry *prometheus.GaugeVec
	// RefreshOutcomes counts the periodic refresh check by outcome.
	RefreshOutcomes *prometheus.CounterVec
	// RelayRequests counts relay responses by outcome and HTTP status class.
	RelayRequests *prometheus.CounterVec
	// ClaudeRelayRequests counts Claude Code relay responses separately.
	ClaudeRelayRequests *prometheus.CounterVec
	// ActorRejections counts actor JWT rejections by reason.
	ActorRejections *prometheus.CounterVec
	// GitHubMints counts installation token mints by kind, binding and
	// outcome.
	GitHubMints *prometheus.CounterVec
	// UsageRefresh counts reads of the Codex usage endpoint by outcome.
	UsageRefresh          *prometheus.CounterVec
	TokenAccounting       *prometheus.CounterVec
	ClaudeTokenAccounting *prometheus.CounterVec
	// Mandoline counts agents' Mandoline calls (HOME-1461).
	Mandoline *toolmetrics.Metrics
}

func New() *Metrics {
	m := &Metrics{
		Mandoline: toolmetrics.NewMetrics(),
		TokenAccounting: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: Prefix + "_codex_token_accounting_total", Help: "Codex token accounting observations by outcome.",
		}, []string{"outcome"}),
		ClaudeTokenAccounting: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: Prefix + "_claude_token_accounting_total", Help: "Claude token accounting observations by outcome.",
		}, []string{"outcome"}),
		Refresh:   shared.NewWithPrefix(Prefix),
		grantPlan: prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: Prefix + "_codex_grant_plan_info", Help: "Current ChatGPT plan of the Codex grant."}, []string{"grant", "plan_type"}),
		GrantState: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: Prefix + "_codex_grant_state", Help: "Codex grant state: 1 for the current state.",
		}, []string{"grant", "state"}),
		GrantExpiry: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: Prefix + "_codex_grant_expires_at_seconds", Help: "Codex access token expiry as Unix seconds.",
		}, []string{"grant"}),
		RefreshOutcomes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: Prefix + "_codex_refresh_checks_total", Help: "Periodic Codex grant refresh checks by outcome.",
		}, []string{"grant", "outcome"}),
		RelayRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: Prefix + "_relay_requests_total", Help: "Codex relay requests by outcome and response status class.",
		}, []string{"outcome", "code"}),
		ClaudeRelayRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: Prefix + "_claude_relay_requests_total", Help: "Claude relay requests by outcome and response status class.",
		}, []string{"outcome", "code"}),
		ActorRejections: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: Prefix + "_actor_jwt_rejections_total", Help: "Rejected actor JWTs by reason.",
		}, []string{"reason"}),
		GitHubMints: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: Prefix + "_github_mints_total", Help: "GitHub installation token mints by kind, binding and outcome.",
		}, []string{"kind", "binding", "outcome"}),
		UsageRefresh: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: Prefix + "_codex_usage_refresh_total", Help: "Codex usage endpoint reads by outcome.",
		}, []string{"outcome"}),
	}
	// Every outcome starts at zero, so the first failure shows as an increase.
	for _, outcome := range UsageRefreshOutcomes {
		m.UsageRefresh.WithLabelValues(outcome)
	}
	for _, outcome := range []string{"recorded", "missing", "start_error", "write_error"} {
		m.TokenAccounting.WithLabelValues(outcome)
		m.ClaudeTokenAccounting.WithLabelValues(outcome)
	}
	return m
}

func (m *Metrics) Register(r prometheus.Registerer) {
	m.Refresh.Register(r)
	r.MustRegister(m.grantPlan, m.GrantState, m.GrantExpiry, m.RefreshOutcomes, m.RelayRequests, m.ClaudeRelayRequests, m.ActorRejections, m.GitHubMints, m.UsageRefresh, m.TokenAccounting, m.ClaudeTokenAccounting)
	m.Mandoline.Register(r)
}

// SetGrantState marks state as the grant's only current state.
func (m *Metrics) SetGrantState(grant, state string) {
	for _, s := range GrantStates {
		v := 0.0
		if s == state {
			v = 1
		}
		m.GrantState.WithLabelValues(grant, s).Set(v)
	}
}

// SetGrantPlan publishes the current plan under a bounded label.
func (m *Metrics) SetGrantPlan(grant, plan string) {
	switch plan {
	case "free", "go", "plus", "pro", "business", "team", "edu", "enterprise":
	default:
		plan = "unknown"
	}
	m.planMu.Lock()
	defer m.planMu.Unlock()
	m.grantPlan.DeletePartialMatch(prometheus.Labels{"grant": grant})
	m.grantPlan.WithLabelValues(grant, plan).Set(1)
}

// ErrorType names an error by its type, for a span or a log. The text of a
// failed request holds its URL and can hold bytes of the answer. An HTTP
// client wraps every failure in *url.Error, so this names the error inside.
func ErrorType(err error) string {
	var request *url.Error
	if errors.As(err, &request) {
		err = request.Err
	}
	return fmt.Sprintf("%T", err)
}

// StatusClass buckets an HTTP status as "2xx", "4xx" and so on.
func StatusClass(code int) string {
	if code < 100 || code > 599 {
		return "other"
	}
	return string(rune('0'+code/100)) + "xx"
}
