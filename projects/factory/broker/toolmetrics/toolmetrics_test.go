package toolmetrics

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/mandoline/telemetry"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

type verifier struct{}

func (verifier) Verify(_ context.Context, raw string) (actorjwt.Identity, error) {
	if raw != "good-jwt" {
		return actorjwt.Identity{}, errors.New("bad")
	}
	return actorjwt.Identity{Atespace: "factory-r-homelab", ActorName: "session-abc"}, nil
}

const event = `{"role":"reviewer","subcommand":"find","outcome":"empty_result","lang":"go","duration_ms":1500,"stdout_bytes":50,"empty_result":true}`

func post(t *testing.T, h http.Handler, method, body string, headers map[string]string) int {
	t.Helper()
	req := httptest.NewRequest(method, "/v1/telemetry/mandoline", strings.NewReader(body))
	for k, v := range headers {
		req.Header.Add(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

func TestCountsAValidEventFromEitherHeader(t *testing.T) {
	m := NewMetrics()
	h := Handler(verifier{}, m, nil)
	for _, headers := range []map[string]string{
		{"Authorization": "Bearer good-jwt"}, // Codex actors
		{"X-Api-Key": "good-jwt"},            // Claude actors
	} {
		if code := post(t, h, http.MethodPost, event, headers); code != http.StatusNoContent {
			t.Fatalf("%v: %d", headers, code)
		}
	}
	if got := testutil.ToFloat64(m.Calls.WithLabelValues("reviewer", "find", "empty_result")); got != 2 {
		t.Fatalf("calls %v", got)
	}
	if got := testutil.ToFloat64(m.EmptyResults.WithLabelValues("reviewer", "find", "go")); got != 2 {
		t.Fatalf("empty %v", got)
	}
	if n := testutil.CollectAndCount(m.Duration); n != 1 {
		t.Fatalf("duration series %d", n)
	}
}

func TestRejectsWithoutCounting(t *testing.T) {
	m := NewMetrics()
	h := Handler(verifier{}, m, nil)
	good := map[string]string{"Authorization": "Bearer good-jwt"}
	cases := []struct {
		name, method, body string
		headers            map[string]string
		code               int
		reason             string
	}{
		{"get", http.MethodGet, "", good, 405, "method"},
		{"no token", http.MethodPost, event, nil, 401, "token"},
		{"two tokens", http.MethodPost, event, map[string]string{"Authorization": "Bearer good-jwt", "X-Api-Key": "good-jwt"}, 401, "token"},
		{"placeholder", http.MethodPost, event, map[string]string{"Authorization": "Bearer factory-placeholder"}, 401, "actor"},
		{"symbol as subcommand", http.MethodPost, strings.Replace(event, `"find"`, `"MySecretFunction"`, 1), good, 400, "enum"},
		{"path as lang", http.MethodPost, strings.Replace(event, `"go"`, `"internal/payments/charge.go"`, 1), good, 400, "enum"},
		{"unknown field", http.MethodPost, strings.Replace(event, `{`, `{"raw_cmd_token":"x",`, 1), good, 400, "body"},
		{"empty body", http.MethodPost, "", good, 400, "body"},
		{"trailing garbage", http.MethodPost, event + "!", good, 400, "body"},
		{"wrong numeric type", http.MethodPost, strings.Replace(event, "1500", `"1500"`, 1), good, 400, "body"},
		{"invalid API key", http.MethodPost, event, map[string]string{"X-Api-Key": "invalid"}, 401, "actor"},
		{"wrong auth scheme", http.MethodPost, event, map[string]string{"Authorization": "Basic good-jwt"}, 401, "token"},
		{"two objects", http.MethodPost, event + event, good, 400, "body"},
		{"oversized", http.MethodPost, strings.Replace(event, `"go"`, `"go"`+strings.Repeat(" ", 600), 1), good, 400, "body"},
	}
	for _, c := range cases {
		counter := m.Rejected.WithLabelValues(c.reason)
		before := testutil.ToFloat64(counter)
		if code := post(t, h, c.method, c.body, c.headers); code != c.code {
			t.Errorf("%s: got %d, want %d", c.name, code, c.code)
		}
		if got := testutil.ToFloat64(counter) - before; got != 1 {
			t.Errorf("%s: %s rejections increased by %v, want 1", c.name, c.reason, got)
		}
	}
	if got := total(t, m.Calls); got != 0 {
		t.Fatalf("a rejected event was counted: %v calls", got)
	}
	for _, reason := range rejectReasons {
		if reason == "busy" {
			continue
		}
		if testutil.ToFloat64(m.Rejected.WithLabelValues(reason)) == 0 {
			t.Errorf("no rejection counted for %s", reason)
		}
	}
}

func TestRegisters(t *testing.T) {
	NewMetrics().Register(prometheus.NewRegistry())
}

func TestRoleComesFromTheVerifiedAtespace(t *testing.T) {
	roleOf := RoleOf([]string{"factory-r-homelab"}, []string{"factory-r-homelab-review"})
	for atespace, want := range map[string]string{
		"factory-r-homelab":         "coder",
		"factory-r-homelab-review":  "reviewer",
		"factory-r-homelab-planner": "planner",
		"factory-intsec":            "intsec",
		"factory-fable":             "fable",
		"factory-arbiter":           "arbiter",
		"factory-other":             "",
	} {
		if got := roleOf(atespace); got != want {
			t.Errorf("%s: %q, want %q", atespace, got, want)
		}
	}
	// The verifier stub's actor is in factory-r-homelab: a coder that
	// claims to be the reviewer is counted as the coder.
	m := NewMetrics()
	h := Handler(verifier{}, m, roleOf)
	if code := post(t, h, http.MethodPost, event, map[string]string{"Authorization": "Bearer good-jwt"}); code != http.StatusNoContent {
		t.Fatal(code)
	}
	if got := testutil.ToFloat64(m.Calls.WithLabelValues("coder", "find", "empty_result")); got != 1 {
		t.Fatalf("coder calls %v", got)
	}
	if got := total(t, m.Calls); got != 1 {
		t.Fatalf("calls %v", got)
	}
}

func TestCountsWarningsApartFromOutcome(t *testing.T) {
	m := NewMetrics()
	h := Handler(verifier{}, m, nil)
	good := map[string]string{"Authorization": "Bearer good-jwt"}
	legacy := `{"role":"reviewer","subcommand":"find","outcome":"parse_warning","lang":"none","duration_ms":1500,"stdout_bytes":50,"empty_result":false}`
	current := `{"role":"reviewer","subcommand":"find","outcome":"ok","lang":"none","duration_ms":1500,"stdout_bytes":50,"empty_result":false,"warning":true}`
	for _, body := range []string{legacy, current} {
		if code := post(t, h, http.MethodPost, body, good); code != http.StatusNoContent {
			t.Fatalf("%s: %d", body, code)
		}
	}
	if got := testutil.ToFloat64(m.Calls.WithLabelValues("reviewer", "find", "ok")); got != 2 {
		t.Fatalf("ok calls %v", got)
	}
	if got := testutil.ToFloat64(m.Warnings.WithLabelValues("reviewer", "find")); got != 2 {
		t.Fatalf("warnings %v", got)
	}
	if got := total(t, m.Calls); got != 2 {
		t.Fatalf("parse_warning still counted as an outcome: %v calls", got)
	}
}

type multiVerifier map[string]actorjwt.Identity

func (v multiVerifier) Verify(_ context.Context, raw string) (actorjwt.Identity, error) {
	id, ok := v[raw]
	if !ok {
		return actorjwt.Identity{}, errors.New("bad")
	}
	return id, nil
}

func TestCountsDistinctActiveActorsAndScopedCalls(t *testing.T) {
	m := NewMetrics()
	v := multiVerifier{
		"jwt-a": {Atespace: "factory-r-homelab", ActorName: "session-1"},
		"jwt-b": {Atespace: "factory-r-homelab", ActorName: "session-2"},
	}
	h := Handler(v, m, RoleOf([]string{"factory-r-homelab"}, nil))
	unscoped := `{"role":"coder","subcommand":"find","outcome":"ok","lang":"none","duration_ms":100,"stdout_bytes":10,"empty_result":false}`
	scopedFlag := `{"role":"coder","subcommand":"find","outcome":"ok","lang":"none","duration_ms":100,"stdout_bytes":10,"empty_result":false,"scoped":true}`
	scopedLang := `{"role":"coder","subcommand":"find","outcome":"ok","lang":"go","duration_ms":100,"stdout_bytes":10,"empty_result":false}`

	// Two calls from session-1 count as one active actor; one call from session-2 adds a second.
	for _, tc := range []struct{ jwt, body string }{
		{"jwt-a", unscoped},
		{"jwt-a", scopedFlag},
		{"jwt-b", scopedLang},
	} {
		if code := post(t, h, http.MethodPost, tc.body, map[string]string{"Authorization": "Bearer " + tc.jwt}); code != http.StatusNoContent {
			t.Fatalf("%s: %d", tc.jwt, code)
		}
	}
	if got := testutil.ToFloat64(m.ActiveActors.WithLabelValues("coder")); got != 2 {
		t.Fatalf("active actors = %v, want 2", got)
	}
	if got := testutil.ToFloat64(m.ScopedCalls.WithLabelValues("coder", "find")); got != 2 {
		t.Fatalf("scoped calls = %v, want 2", got)
	}
}

// total sums every series of a counter family.
func total(t *testing.T, c prometheus.Collector) float64 {
	t.Helper()
	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(c)
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var sum float64
	for _, f := range families {
		for _, m := range f.GetMetric() {
			sum += m.GetCounter().GetValue()
		}
	}
	return sum
}

func TestRatioSeriesStartAtZero(t *testing.T) {
	m := NewMetrics()
	// increase() needs a 0 sample before the first call, so a ratio's
	// numerator and denominator lose no call (scoped find share read 140%).
	want := len(telemetry.Roles) * len(telemetry.Subcommands) * (len(telemetry.Outcomes) - 1)
	if n := testutil.CollectAndCount(m.Calls); n != want {
		t.Fatalf("calls series %d, want %d", n, want)
	}
	if n := testutil.CollectAndCount(m.ScopedCalls); n != len(telemetry.Roles)*len(telemetry.Subcommands) {
		t.Fatalf("scoped series %d", n)
	}
	if n := testutil.CollectAndCount(m.ActiveActors); n != len(telemetry.Roles) {
		t.Fatalf("active actor series %d", n)
	}
	if got := total(t, m.Calls) + total(t, m.ScopedCalls) + total(t, m.ActiveActors); got != 0 {
		t.Fatalf("pre-created series hold %v", got)
	}
}

func TestRoleOfOverlappingNames(t *testing.T) {
	roleOf := RoleOf([]string{"coding-planner"}, []string{"factory-intsec-review"})
	for namespace, want := range map[string]string{
		"coding-planner":         "coder",
		"factory-intsec-review":  "reviewer",
		"factory-intsec-planner": "planner",
		"factory-arbiter-copy":   "",
		"factory-planner-copy":   "",
	} {
		if got := roleOf(namespace); got != want {
			t.Errorf("RoleOf(%q) = %q, want %q", namespace, got, want)
		}
	}
}

func TestUnknownCommandBucket(t *testing.T) {
	m := NewMetrics()
	h := Handler(verifier{}, m, nil)
	body := `{"role":"reviewer","subcommand":"unknown","outcome":"unknown_cmd","lang":"none"}`
	if code := post(t, h, http.MethodPost, body, map[string]string{"X-Api-Key": "good-jwt"}); code != http.StatusNoContent {
		t.Fatal(code)
	}
	if got := testutil.ToFloat64(m.Calls.WithLabelValues("reviewer", "unknown", "unknown_cmd")); got != 1 {
		t.Fatalf("unknown command calls = %v, want 1", got)
	}
}
