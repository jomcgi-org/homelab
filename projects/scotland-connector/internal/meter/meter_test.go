package meter

import (
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

func TestClientClass(t *testing.T) {
	cases := []struct {
		ip, ua, want string
	}{
		{"160.79.104.10", "", ClassAnthropic},
		{"160.79.105.255", "", ClassAnthropic},
		{"160.79.106.1", "", ClassDirect},
		{"::ffff:160.79.104.10", "", ClassAnthropic},
		{"2607:6bc0::1", "", ClassAnthropic},
		{"2607:6bc0:1::1", "", ClassDirect},
		{"203.0.113.9", "Mozilla/5.0 (compatible; ChatGPT-User/1.0)", ClassOpenAI},
		{"203.0.113.9", "OpenAI-MCP/1.0", ClassOpenAI},
		{"203.0.113.9", "curl/8", ClassDirect},
		{"not-an-ip", "", ClassUnknown},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/v1/x", nil)
		r.Header.Set("CF-Connecting-IP", c.ip)
		r.Header.Set("User-Agent", c.ua)
		if got := ClientClass(r); got != c.want {
			t.Errorf("ClientClass(%q, %q) = %s, want %s", c.ip, c.ua, got, c.want)
		}
	}
	// No edge header at all: in-cluster traffic.
	if got := ClientClass(httptest.NewRequest("GET", "/v1/x", nil)); got != ClassDirect {
		t.Errorf("no header = %s", got)
	}
}

// The Grafana dashboard reads the calls and the duration buckets from a scrape.
// The bounds of the buckets may change.
func TestRecord(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := New(reg)
	m.Record("plan", "mcp", ClassAnthropic, "ok", 6, 250*time.Millisecond)
	m.Record("plan", "mcp", ClassAnthropic, "ok", 0, 500*time.Millisecond)
	m.Record("check", "api", ClassDirect, "error", 0, 2*time.Second)

	scrape := httptest.NewRecorder()
	promhttp.HandlerFor(reg, promhttp.HandlerOpts{}).ServeHTTP(scrape, httptest.NewRequest("GET", "/metrics", nil))
	const bucket = `scotland_connector_call_duration_seconds_bucket{surface="mcp",tool="plan",le="`
	if n := strings.Count(scrape.Body.String(), bucket); n < 2 {
		t.Errorf("%d buckets of one tool, want a bound and +Inf", n)
	}
	got := strings.Split(strings.TrimSpace(scrape.Body.String()), "\n")
	got = slices.DeleteFunc(got, func(line string) bool { return line[0] == '#' || strings.Contains(line, "_bucket{") })
	want := []string{
		`scotland_connector_call_duration_seconds_sum{surface="api",tool="check"} 2`,
		`scotland_connector_call_duration_seconds_count{surface="api",tool="check"} 1`,
		`scotland_connector_call_duration_seconds_sum{surface="mcp",tool="plan"} 0.75`,
		`scotland_connector_call_duration_seconds_count{surface="mcp",tool="plan"} 2`,
		`scotland_connector_calls_total{client_class="anthropic",outcome="ok",surface="mcp",tool="plan"} 2`,
		`scotland_connector_calls_total{client_class="direct",outcome="error",surface="api",tool="check"} 1`,
		`scotland_connector_results_total{client_class="anthropic",surface="mcp",tool="plan"} 6`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("scrape\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
