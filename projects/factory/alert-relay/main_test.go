package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"
)

func TestDelivery(t *testing.T) {
	const graphExpr = `max(factory_broker_grant_quota_exhausted{grant="codex+ops&review"})`
	for _, tc := range []struct {
		name, status string
		fail, graph  bool
	}{
		{"firing", "firing", false, true}, {"query error", "firing", true, false}, {"resolved", "resolved", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			queried := false
			prom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				queried = true
				q := r.URL.Query()
				start, _ := strconv.Atoi(q.Get("start"))
				end, _ := strconv.Atoi(q.Get("end"))
				if r.URL.Path != "/api/v1/query_range" || q.Get("query") != graphExpr || end-start != 21600 {
					t.Error("wrong query", q)
				}
				if tc.fail {
					w.WriteHeader(503)
					return
				}
				fmt.Fprintf(w, `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"job":"api"},"values":[[%d,"1"],[%d,"2"]]}]}}`, start, end)
			}))
			defer prom.Close()
			var paths []string
			discord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.URL.Path)
				if err := r.ParseMultipartForm(1 << 20); err != nil {
					t.Error(err)
					return
				}
				var p struct{ Embeds []embed }
				if err := json.Unmarshal([]byte(r.FormValue("payload_json")), &p); err != nil {
					t.Error(err)
					return
				}
				want := embed{Title: "🔴 Quota exhausted", Description: "Reset the grant\nPrimary resets at 14:30 UTC. Weekly resets Friday.\n[Runbook](https://example.org/runbook)\nStarted <t:100:R>", Color: 0xe74c3c}
				if tc.status == "resolved" {
					want = embed{Title: "🟢 Quota exhausted · resolved after 2m0s", Color: 0x57f287}
				}
				if tc.status == "firing" && len(p.Embeds) == 1 {
					want.URL = p.Embeds[0].URL
					link, err := url.Parse(want.URL)
					if err != nil || link.Scheme != "https" || link.Host != "factory-grafana.jomcgi.dev" || link.Path != "/explore" || link.Query().Get("schemaVersion") != "1" {
						t.Fatalf("invalid Explore link: %q", want.URL)
					}
					var panes map[string]struct {
						Datasource string
						Queries    []struct{ Expr string }
					}
					if err := json.Unmarshal([]byte(link.Query().Get("panes")), &panes); err != nil {
						t.Fatal(err)
					}
					pane := panes["ale"]
					if pane.Datasource != "prometheus" || len(pane.Queries) != 1 || pane.Queries[0].Expr != graphExpr {
						t.Fatalf("unexpected Explore query: %+v", pane)
					}
				}
				if tc.graph {
					want.Image = map[string]string{"url": "attachment://graph.png"}
				}
				if !reflect.DeepEqual(p.Embeds, []embed{want}) {
					t.Errorf("unexpected embeds %+v", p.Embeds)
				}
				f, h, err := r.FormFile("files[0]")
				if tc.graph {
					if err != nil {
						t.Error(err)
						return
					}
					defer f.Close()
					if _, err := png.Decode(f); err != nil || h.Filename != "graph.png" {
						t.Error("invalid attachment")
					}
				} else if err != http.ErrMissingFile {
					t.Error("unexpected attachment")
				}
			}))
			defer discord.Close()
			a := alert{Status: tc.status, StartsAt: time.Unix(100, 0), EndsAt: time.Unix(220, 0), Labels: map[string]string{"severity": "critical"}, Annotations: map[string]string{"summary": "Quota exhausted", "action": "Reset the grant", "description": "Primary resets at 14:30 UTC. Weekly resets Friday.", "runbook": "https://example.org/runbook", "graph": graphExpr}}
			file := t.TempDir() + "/webhook-url"
			r := relay{client: http.DefaultClient, prometheus: prom.URL, webhookFile: file}
			if err := os.WriteFile(file, []byte(discord.URL+"/old"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := r.deliver(context.Background(), a); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(discord.URL+"/new"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := r.deliver(context.Background(), a); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(paths, []string{"/old", "/new"}) {
				t.Fatalf("webhook paths = %v", paths)
			}
			if queried != (tc.status == "firing") {
				t.Error("unexpected query count")
			}
		})
	}
}

func TestGraphGolden(t *testing.T) {
	got, err := render([]series{{"job=worker", []sample{{0, 2}, {60, 3}, {9000, 5}, {21600, 3}}}, {"job=api", []sample{{0, 1}, {21600, 2}}}}, 0, 9000, 4)
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile("testdata/graph.png", got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile("testdata/graph.png")
	if err != nil {
		t.Fatal(err)
	}
	a, err := png.Decode(bytes.NewReader(want))
	if err != nil {
		t.Fatal(err)
	}
	b, err := png.Decode(bytes.NewReader(got))
	if err != nil || !reflect.DeepEqual(a, b) {
		t.Fatal("graph differs from golden")
	}
}

func TestEmbedLimits(t *testing.T) {
	long := strings.Repeat("🔥", 4097)
	a := alert{Annotations: map[string]string{"summary": long, "action": long, "runbook": "https://example.org"}}
	for _, status := range []string{"firing", "resolved"} {
		a.Status = status
		e := message(a, false)
		if len(utf16.Encode([]rune(e.Title))) > 256 || len(utf16.Encode([]rune(e.Description))) > 4096 {
			t.Fatal("embed exceeds Discord limits")
		}
		if status == "resolved" && !strings.HasSuffix(e.Title, "resolved after 0s") {
			t.Fatal("lost duration")
		}
		if status == "firing" && !strings.Contains(e.Description, "[Runbook](https://example.org)\nStarted <t:") {
			t.Fatal("lost alert context")
		}
	}
}

func TestRetryBatchAndMetrics(t *testing.T) {
	var calls []string
	var limited time.Time
	discord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var payload struct{ Embeds []embed }
		if err := json.Unmarshal([]byte(req.FormValue("payload_json")), &payload); err != nil {
			t.Error(err)
			return
		}
		title := payload.Embeds[0].Title
		calls = append(calls, title)
		switch len(calls) {
		case 1:
			limited = time.Now()
			w.Header().Set("Retry-After", "0.05")
			w.WriteHeader(429)
		case 2:
			if time.Since(limited) < 50*time.Millisecond {
				t.Error("retried early")
			}
		case 3:
			w.WriteHeader(503)
		}
	}))
	defer discord.Close()
	file := t.TempDir() + "/webhook"
	if err := os.WriteFile(file, []byte(discord.URL), 0o600); err != nil {
		t.Fatal(err)
	}
	r := relay{client: discord.Client(), webhookFile: file}
	const batch = `{"version":"4","alerts":[{"fingerprint":"a","annotations":{"summary":"a"}},{"fingerprint":"b","annotations":{"summary":"b"}},{"fingerprint":"c","annotations":{"summary":"c"}}]}`
	for _, want := range []int{502, 204} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", "/", strings.NewReader(batch)))
		if w.Code != want {
			t.Fatalf("status %d, want %d", w.Code, want)
		}
	}
	if !reflect.DeepEqual(calls, []string{"🟠 a", "🟠 a", "🟠 b", "🟠 c", "🟠 b"}) {
		t.Fatal(calls)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	for outcome, n := range map[string]int{"delivered": 3, "failed": 1, "skipped": 2} {
		line := fmt.Sprintf("alert_relay_deliveries_total{outcome=%q} %d\n", outcome, n)
		if !strings.Contains(w.Body.String(), line) {
			t.Errorf("missing %q", line)
		}
	}
}

func TestOverlappingBatches(t *testing.T) {
	var attempts atomic.Int32
	limited := make(chan struct{})
	discord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.Contains(req.FormValue("payload_json"), "limited") && attempts.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			close(limited)
		}
	}))
	defer discord.Close()
	file := t.TempDir() + "/webhook"
	if err := os.WriteFile(file, []byte(discord.URL), 0o600); err != nil {
		t.Fatal(err)
	}
	r := relay{client: discord.Client(), webhookFile: file}
	send := func(key string) <-chan int {
		done := make(chan int, 1)
		go func() {
			body := fmt.Sprintf(`{"version":"4","alerts":[{"fingerprint":%q,"annotations":{"summary":%q}}]}`, key, key)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("POST", "/", strings.NewReader(body)))
			done <- w.Code
		}()
		return done
	}
	first := send("limited")
	select {
	case <-limited:
	case <-time.After(5 * time.Second):
		t.Fatal("first batch never reached Discord")
	}
	duplicate := send("limited")
	if status := <-send("other"); status != 204 || attempts.Load() != 1 {
		t.Errorf("unrelated batch returned %d after %d limited attempts", status, attempts.Load())
	}
	for _, done := range []<-chan int{first, duplicate} {
		if status := <-done; status != 204 {
			t.Errorf("limited batch returned %d", status)
		}
	}
	if attempts.Load() != 2 || r.skipped.Load() != 1 {
		t.Errorf("got %d limited attempts and %d skips", attempts.Load(), r.skipped.Load())
	}
}

func TestScrapeDownWithoutAlertmanager(t *testing.T) {
	var state, activeAt, responseDate atomic.Value
	responseDate.Store("Thu, 01 Jan 2026 00:05:00 GMT")
	activeAt.Store("2026-01-01T00:00:00Z")
	prom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/api/v1/alerts" {
			t.Errorf("unexpected query %s", req.URL.Path)
		}
		w.Header().Set("Date", responseDate.Load().(string))
		if state.Load() == "unavailable" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintf(w, `{"status":"success","data":{"alerts":[{"labels":{"alertname":"AlertmanagerScrapeDown"},"state":%q,"activeAt":%q}]}}`, state.Load(), activeAt.Load())
	}))
	defer prom.Close()
	var posts atomic.Int32
	discord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || !strings.Contains(req.FormValue("payload_json"), "AlertmanagerScrapeDown") {
			t.Error("missing outage notification")
		}
		posts.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer discord.Close()
	file := t.TempDir() + "/webhook"
	if err := os.WriteFile(file, []byte(discord.URL), 0o600); err != nil {
		t.Fatal(err)
	}
	r := relay{client: prom.Client(), prometheus: prom.URL, webhookFile: file}
	// The relay clock is five seconds behind Prometheus.
	now := time.Date(2026, 1, 1, 0, 4, 55, 900000000, time.UTC)
	r.clock = func() time.Time {
		// The first Discord response arrives two minutes after the poll.
		if posts.Load() > 0 {
			return now.Add(2 * time.Minute)
		}
		return now
	}
	for i, next := range []string{"pending", "firing", "firing"} {
		state.Store(next)
		if err := r.pollScrapeDown(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := posts.Load(); got != int32(min(i, 1)) {
			t.Fatalf("poll %d: got %d posts", i, got)
		}
	}
	body := `{"version":"4","alerts":[{"fingerprint":"acbd1234","status":"firing","startsAt":"2026-01-01T00:05:00.500Z","labels":{"alertname":"AlertmanagerScrapeDown"}}]}`
	state.Store("inactive")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
	if resp.Code != http.StatusNoContent || posts.Load() != 1 {
		t.Fatalf("webhook after poll: status %d, Discord posts %d", resp.Code, posts.Load())
	}
	// The second pending interval began before the first Discord post completed.
	now = now.Add(6 * time.Minute)
	responseDate.Store("Thu, 01 Jan 2026 00:11:00 GMT")
	activeAt.Store("2026-01-01T00:06:00Z")
	for _, next := range []string{"pending", "firing", "firing"} {
		state.Store(next)
		if err := r.pollScrapeDown(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if posts.Load() != 2 {
		t.Fatalf("after second outage: got %d Discord posts, want 2", posts.Load())
	}
	// A third outage cleared before its webhook arrived or any poll saw it.
	state.Store("inactive")
	now = now.Add(20 * time.Minute)
	late := strings.Replace(body, "00:05:00", "00:30:00", 1)
	for range 2 {
		resp := httptest.NewRecorder()
		r.ServeHTTP(resp, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(late)))
		if resp.Code != http.StatusNoContent || posts.Load() != 3 {
			t.Fatalf("delayed webhook: status %d, Discord posts %d", resp.Code, posts.Load())
		}
	}
	// A fourth outage reaches the webhook while Prometheus is unavailable.
	fourth := strings.Replace(body, "00:05:00", "00:40:00", 1)
	now = now.Add(10 * time.Minute)
	state.Store("unavailable")
	resp = httptest.NewRecorder()
	r.ServeHTTP(resp, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(fourth)))
	if resp.Code != http.StatusNoContent || posts.Load() != 4 {
		t.Fatalf("webhook during lookup failure: status %d, posts %d", resp.Code, posts.Load())
	}
	responseDate.Store("Thu, 01 Jan 2026 01:40:00 GMT")
	activeAt.Store("2026-01-01T00:35:00Z")
	state.Store("firing")
	now = now.Add(time.Hour)
	if err := r.pollScrapeDown(context.Background()); err != nil || posts.Load() != 4 {
		t.Fatalf("poll after webhook: err %v, posts %d", err, posts.Load())
	}
	now = now.Add(11 * time.Hour)
	if err := r.pollScrapeDown(context.Background()); err != nil || posts.Load() != 5 {
		t.Fatalf("12h reminder: err %v, posts %d", err, posts.Load())
	}
}

func TestWebhookEmptyAndMalformed(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"empty batch", `{"version":"4","alerts":[]}`, http.StatusNoContent},
		{"empty body", "", http.StatusBadRequest},
		{"truncated JSON", `{"version":"4","alerts":[`, http.StatusBadRequest},
		{"invalid alerts type", `{"version":"4","alerts":"broken"}`, http.StatusBadRequest},
		{"unsupported version", `{"version":"3","alerts":[]}`, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &relay{}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body)))
			if w.Code != tc.status {
				t.Fatalf("status = %d, want %d", w.Code, tc.status)
			}
			if r.success.Load() != 0 || r.failed.Load() != 0 || r.skipped.Load() != 0 {
				t.Error("empty or invalid batch recorded a delivery")
			}
		})
	}
}

func TestMissingAnnotations(t *testing.T) {
	got := message(alert{Labels: map[string]string{"alertname": "PoolDown"}, StartsAt: time.Unix(100, 0)}, false)
	if got.Title != "🟠 PoolDown" || got.Description != "Started <t:100:R>" || got.URL != "" {
		t.Fatalf("unexpected fallback embed: %+v", got)
	}
}

func TestLongDescriptionWithPoolRunbook(t *testing.T) {
	const path = "https://factory-runbooks.jomcgi.dev/pool"
	const suffix = "\n[Runbook](" + path + "?pool=a%2Bb+%26+c)\nStarted <t:100:R>"
	prefix := strings.Repeat("x", 4096-len(suffix)-1)
	a := alert{
		StartsAt:    time.Unix(100, 0),
		Labels:      map[string]string{"pool": "a+b & c"},
		Annotations: map[string]string{"description": prefix + "🚨overflow", "runbook": path},
	}
	if got := message(a, false).Description; got != prefix+suffix {
		t.Errorf("description lost its expected truncation boundary or pool link (length %d)", len(got))
	}
}
