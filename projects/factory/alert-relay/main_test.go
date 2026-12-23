package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image/png"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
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
	for _, status := range []string{"firing", "resolved", unknown} {
		a.Status = status
		e := message(a, false)
		if len(utf16.Encode([]rune(e.Title))) > 256 || len(utf16.Encode([]rune(e.Description))) > 4096 {
			t.Fatal("embed exceeds Discord limits")
		}
		if status == "resolved" && !strings.HasSuffix(e.Title, "resolved after 0s") {
			t.Fatal("lost duration")
		}
		if status == unknown && !strings.HasSuffix(e.Title, "no answer from Prometheus") {
			t.Fatal("lost the reason for the unknown state")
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
	for _, tc := range []struct {
		discord, want int
		skipped       uint64
	}{
		{http.StatusNoContent, 204, 1},
		{http.StatusServiceUnavailable, 502, 0},
	} {
		t.Run(http.StatusText(tc.discord), func(t *testing.T) { overlappingBatches(t, tc.discord, tc.want, tc.skipped) })
	}
}

// overlappingBatches sends an alert again while its first post waits for the rate
// limit of Discord. Both batches get the result of the one post that follows.
func overlappingBatches(t *testing.T, answer, want int, skipped uint64) {
	var attempts atomic.Int32
	limited := make(chan struct{})
	discord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !strings.Contains(req.FormValue("payload_json"), "limited") {
			return
		}
		if attempts.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			close(limited)
			return
		}
		w.WriteHeader(answer)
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
		if status := <-done; status != want {
			t.Errorf("limited batch returned %d, want %d", status, want)
		}
	}
	if attempts.Load() != 2 || r.skipped.Load() != skipped {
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
	r := relay{client: prom.Client(), prometheus: prom.URL, webhookFile: file, outageFile: file + ".outage"}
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
		if err := r.poll(context.Background()); err != nil {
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
		if err := r.poll(context.Background()); err != nil {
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
	if err := r.poll(context.Background()); err != nil || posts.Load() != 4 {
		t.Fatalf("poll after webhook: err %v, posts %d", err, posts.Load())
	}
	now = now.Add(11 * time.Hour)
	if err := r.poll(context.Background()); err != nil || posts.Load() != 5 {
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

// outageRig is a relay on a fake clock, a Prometheus that can stop answering and
// a Discord that records the title of each post it accepts.
type outageRig struct {
	*relay
	t            *testing.T
	at           time.Time
	down, refuse atomic.Bool
	alertname    string // of the webhooks
	scrapeDown   string // the answer of Prometheus when AlertmanagerScrapeDown fires
	titles       []string
	prom, dir    string
}

func newOutageRig(t *testing.T) *outageRig {
	o := &outageRig{t: t, at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	prom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/api/v1/alerts" {
			t.Errorf("unexpected query %s", req.URL.Path)
		}
		if o.down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Date", o.at.Format(http.TimeFormat))
		fmt.Fprintf(w, `{"status":"success","data":{"alerts":[%s]}}`, o.scrapeDown)
	}))
	t.Cleanup(prom.Close)
	discord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if o.refuse.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		var payload struct{ Embeds []embed }
		if err := json.Unmarshal([]byte(req.FormValue("payload_json")), &payload); err != nil {
			t.Error(err)
			return
		}
		o.titles = append(o.titles, payload.Embeds[0].Title)
	}))
	t.Cleanup(discord.Close)
	o.prom, o.dir = prom.URL, t.TempDir()
	if err := os.WriteFile(o.dir+"/webhook", []byte(discord.URL), 0o600); err != nil {
		t.Fatal(err)
	}
	o.restart(0)
	if o.client.Timeout == 0 {
		t.Fatal("a Prometheus that never answers stops the polls")
	}
	return o
}

// polls runs one poll a minute for n minutes, all answered or all failed.
func (o *outageRig) polls(n int, answered bool) {
	o.t.Helper()
	o.down.Store(!answered)
	for range n {
		o.at = o.at.Add(time.Minute)
		if err := o.poll(context.Background()); (err == nil) != answered {
			o.t.Fatalf("poll at %s: answered %t, error %v", o.at.Format(time.TimeOnly), answered, err)
		}
	}
}

// restart replaces the process of the pod, which keeps the file.
func (o *outageRig) restart(off time.Duration) {
	o.at = o.at.Add(off)
	o.relay = newRelay(o.prom, o.dir+"/webhook", o.dir+"/outage.json")
	o.clock = func() time.Time { return o.at }
}

func (o *outageRig) want(titles ...string) {
	o.t.Helper()
	if len(o.titles)+len(titles) > 0 && !reflect.DeepEqual(o.titles, titles) {
		o.t.Fatalf("posts at %s = %q, want %q", o.at.Format(time.TimeOnly), o.titles, titles)
	}
}

func TestPrometheusOutageNotice(t *testing.T) {
	const down = "🔴 No answer from Prometheus"
	back := func(after string) string { return "🟢 No answer from Prometheus · resolved after " + after }
	for _, tc := range []struct {
		name string
		run  func(*outageRig)
		want []string
	}{
		{"nine failed polls", func(o *outageRig) {
			o.polls(30, true)
			o.polls(9, false)
			o.polls(30, true)
		}, nil},
		{"start and end", func(o *outageRig) {
			o.polls(10, false)
			o.want(down)
			o.polls(14, true)
			o.want(down)
			o.polls(30, true)
		}, []string{down, back("9m0s")}},
		{"a reminder after 12 hours", func(o *outageRig) {
			o.polls(10, false)
			o.at = o.at.Add(12*time.Hour - 2*time.Minute)
			o.polls(1, false)
			o.want(down)
			o.polls(1, false)
		}, []string{down, down}},
		{"a second outage", func(o *outageRig) {
			o.polls(12, false)
			o.polls(15, true)
			o.polls(9, false)
			o.want(down, back("11m0s"))
			o.polls(1, false)
		}, []string{down, back("11m0s"), down}},
		{"a crash loop", func(o *outageRig) {
			for range 8 {
				o.polls(3, false)
				o.polls(1, true)
			}
		}, []string{down}},
		{"a slow crash loop", func(o *outageRig) {
			for range 3 {
				o.polls(10, false)
				o.polls(9, true)
			}
		}, []string{down}},
		{"every fourth poll fails", func(o *outageRig) {
			for range 15 {
				o.polls(1, false)
				o.polls(3, true)
			}
		}, nil},
		{"every fifth poll fails after an outage", func(o *outageRig) {
			o.polls(12, false)
			for range 15 {
				o.polls(4, true)
				o.polls(1, false)
			}
		}, []string{down, back("26m0s")}},
		{"10 of 20 polls fail", func(o *outageRig) {
			o.polls(5, false)
			o.polls(10, true)
			o.polls(4, false)
			o.want()
			o.polls(1, false)
		}, []string{down}},
		{"10 of 21 polls fail", func(o *outageRig) {
			o.polls(5, false)
			o.polls(11, true)
			o.polls(5, false)
		}, nil},
		{"Discord refuses the start", func(o *outageRig) {
			o.refuse.Store(true)
			o.polls(15, false)
			o.refuse.Store(false)
			o.polls(1, false)
			o.want(down)
			o.polls(15, true)
		}, []string{down, back("15m0s")}},
		{"Discord is away for the whole outage", func(o *outageRig) {
			o.refuse.Store(true)
			o.polls(30, false)
			o.polls(14, true)
			o.refuse.Store(false)
			o.polls(1, true)
		}, []string{back("29m0s")}},
		{"the relay restarts in the outage", func(o *outageRig) {
			o.polls(5, false)
			o.restart(0)
			o.polls(5, false)
			o.want(down)
			o.restart(0)
			o.polls(15, false)
			o.polls(15, true)
		}, []string{down, back("24m0s")}},
		{"the relay restarts after the end", func(o *outageRig) {
			o.polls(30, false)
			o.polls(15, true)
			o.restart(0)
			o.polls(30, true)
		}, []string{down, back("29m0s")}},
		{"the relay restarts just before the end", func(o *outageRig) {
			o.polls(20, false)
			o.restart(0)
			o.polls(15, true)
		}, []string{down, back("19m0s")}},
		{"the relay is off for the end", func(o *outageRig) {
			o.polls(20, false)
			o.restart(7 * time.Hour)
			o.polls(14, true)
			o.want(down)
			o.polls(1, true)
		}, []string{down, back("7h19m0s")}},
		{"the relay and Prometheus are off", func(o *outageRig) {
			o.polls(5, true)
			o.restart(8 * time.Hour)
			o.polls(1, false)
			o.want(down)
			o.polls(20, true)
		}, []string{down, back("8h0m0s")}},
		{"only the relay is off", func(o *outageRig) {
			o.polls(5, true)
			o.restart(10 * time.Minute)
			o.polls(15, true)
		}, []string{back("9m0s")}},
		{"the relay is off for a reboot", func(o *outageRig) {
			o.polls(5, true)
			o.restart(9 * time.Minute)
			o.polls(30, true)
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := newOutageRig(t)
			tc.run(o)
			o.want(tc.want...)
		})
	}
}

func TestRefusedOutagePostIsReportedAndRepeated(t *testing.T) {
	o := newOutageRig(t)
	o.polls(10, false)
	o.polls(14, true)
	o.refuse.Store(true)
	for range 2 {
		o.at = o.at.Add(time.Minute)
		if err := o.poll(t.Context()); err == nil || !strings.Contains(err.Error(), "Discord returned 503") {
			t.Fatalf("poll error = %v", err)
		}
	}
	// Prometheus fails again before its return is posted: still one outage.
	o.refuse.Store(false)
	o.polls(1, false)
	o.want("🔴 No answer from Prometheus")
	o.polls(1, true)
	o.want("🔴 No answer from Prometheus", "🟢 No answer from Prometheus · resolved after 26m0s")
}

func TestOutageFile(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	o := newOutageRig(t)
	if logged.Len() > 0 {
		t.Errorf("a new pod logs %q", logged.String())
	}
	if err := os.WriteFile(o.dir+"/outage.json", []byte(`{"Open":true,"First":5}`), 0o600); err != nil {
		t.Fatal(err)
	}
	o.restart(0)
	if o.outage != (outage{}) || !strings.Contains(logged.String(), "outage.First") {
		t.Errorf("a broken file gives %+v and logs %q", o.outage, logged.String())
	}
	// A file that cannot be written is an error, and stops no other notice.
	o.outageFile = t.TempDir() + "/absent/outage.json"
	o.scrapeDown = `{"labels":{"alertname":"AlertmanagerScrapeDown"},"state":"firing","activeAt":"2026-01-01T00:00:00Z"}`
	for _, down := range []bool{true, false} {
		o.want()
		o.down.Store(down)
		if err := o.poll(t.Context()); err == nil || !strings.Contains(err.Error(), "absent/outage.json") {
			t.Errorf("Prometheus down %t: %v", down, err)
		}
	}
	o.want("🟠 AlertmanagerScrapeDown")
	o.polls(10, false)
	o.want("🟠 AlertmanagerScrapeDown", "🔴 No answer from Prometheus")
}

// Alertmanager resolves an alert 4 minutes after Prometheus last sent it, and
// sends that end with its next group flush, up to 5 minutes later.
func TestRecoveryInPrometheusOutage(t *testing.T) {
	const recovered, unsure = "🟢 Disk full · resolved after 1h0m0s", "⚪ Disk full · state unknown: no answer from Prometheus"
	for _, tc := range []struct {
		name             string
		failed, answered int           // polls before the webhook arrives
		end              time.Duration // from the first failed poll to the end of the alert
		want             string
	}{
		{"ends in the outage", 6, 0, 3 * time.Minute, unsure},
		{"ends in the outage, arrives after it", 3, 5, 3 * time.Minute, unsure},
		{"runs out just after the outage", 3, 7, 6*time.Minute - time.Second, unsure},
		{"ends before the outage, arrives in it", 6, 0, -time.Second, recovered},
		{"ends after the outage", 3, 7, 6*time.Minute + time.Second, recovered},
		{"two failed polls", 2, 3, 3 * time.Minute, unsure},
		{"one failed poll is no outage", 1, 3, 2 * time.Minute, recovered},
		{"no failed poll", 0, 6, 3 * time.Minute, recovered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := newOutageRig(t)
			o.polls(1, true)
			first := o.at.Add(time.Minute)
			o.polls(tc.failed, false)
			o.polls(tc.answered, true)
			o.send("resolved", first.Add(tc.end-time.Hour), first.Add(tc.end))
			o.want(tc.want)
		})
	}
	t.Run("starts and ends just after the outage", func(t *testing.T) {
		o := newOutageRig(t)
		o.polls(8, false)
		last := o.at
		o.polls(3, true)
		o.send("resolved", last.Add(time.Second), last.Add(150*time.Second))
		o.want("🟢 Disk full · resolved after 2m29s")
	})
	t.Run("a new pod starts in the outage", func(t *testing.T) {
		o := newOutageRig(t)
		o.polls(1, false)
		start, end := o.at.Add(-time.Hour), o.at.Add(-2*time.Minute)
		o.restart(0)
		o.send("firing", start, time.Time{})
		o.send("resolved", start, end)
		o.want("🟠 Disk full", unsure)
		// Alertmanager can send an end long after the outage.
		o.polls(11, false)
		o.polls(60, true)
		o.titles = nil
		o.send("resolved", start.Add(time.Second), end)
		o.send("resolved", start.Add(-time.Second), o.at)
		o.want(unsure, "🟢 Disk full · resolved after 2h11m1s")
		o.titles = nil
		o.polls(1, false) // one failed poll of a pod that is no longer new
		o.send("resolved", o.at.Add(-time.Hour), o.at.Add(-time.Minute))
		o.want("🟢 Disk full · resolved after 59m0s")
	})
	t.Run("starts in a crash loop", func(t *testing.T) {
		o := newOutageRig(t)
		o.polls(3, false)
		o.polls(3, true)
		start := o.at
		o.polls(6, false)
		o.send("resolved", start, o.at.Add(-time.Minute))
		o.want(unsure)
	})
	t.Run("the relay is off", func(t *testing.T) {
		o := newOutageRig(t)
		o.polls(1, true)
		for off, want := range []string{1: recovered, 2: unsure} {
			o.titles = nil
			o.restart(time.Duration(off) * time.Minute)
			o.polls(1, true)
			if want != "" {
				o.send("resolved", o.at.Add(-time.Hour-time.Second), o.at.Add(-time.Second))
				o.want(want)
			}
			o.polls(5, true)
		}
	})
	t.Run("the outage changes after the post", func(t *testing.T) {
		o := newOutageRig(t)
		o.polls(1, true)
		end := o.at.Add(4 * time.Minute)
		o.polls(4, false)
		o.polls(5, true)
		o.send("resolved", end.Add(-time.Hour), end)
		o.polls(1, false)
		o.send("resolved", end.Add(-time.Hour), end)
		o.want(unsure)
	})
	t.Run("single failed polls", func(t *testing.T) {
		o := newOutageRig(t)
		o.polls(1, true)
		o.polls(1, false)
		o.polls(3, true)
		o.polls(1, false) // 4 minutes later: the same outage
		o.send("resolved", o.at.Add(-time.Hour), o.at.Add(-time.Minute))
		o.want(unsure)
		o.polls(4, true)
		o.polls(1, false) // 5 minutes later: a new one
		o.titles = nil
		o.send("resolved", o.at.Add(-time.Hour), o.at.Add(-time.Minute))
		o.want("🟢 Disk full · resolved after 59m0s")
	})
	t.Run("ended before a restart in the outage", func(t *testing.T) {
		o := newOutageRig(t)
		o.polls(1, true)
		first := o.at.Add(time.Minute)
		o.polls(4, false)
		o.restart(0)
		o.polls(1, false)
		o.send("resolved", first.Add(-time.Hour-time.Second), first.Add(-time.Second))
		o.send("resolved", first.Add(3*time.Minute-time.Hour), first.Add(3*time.Minute))
		o.want(recovered, unsure)
	})
}

// Alertmanager sends a whole group again when one alert of it changes, and also
// 12 hours after the last change.
func TestUnchangedAlertIsPostedOnce(t *testing.T) {
	const fires, recovered = "🟠 Disk full", "🟢 Disk full · resolved after 13h0m0s"
	o := newOutageRig(t)
	start := o.at
	after := func(d time.Duration) time.Time {
		o.at = start.Add(d)
		return o.at
	}
	for _, d := range []time.Duration{0, time.Hour, 11*time.Hour + 29*time.Minute} {
		after(d)
		o.send("firing", start, time.Time{})
	}
	o.want(fires)
	after(12*time.Hour - time.Second) // the clocks can differ
	o.send("firing", start, time.Time{})
	o.want(fires, fires)

	// Alertmanager lost Prometheus for some minutes, but the alert never ended.
	end := after(13 * time.Hour)
	o.send("resolved", start, end)
	after(13*time.Hour + 5*time.Minute)
	o.send("firing", start, time.Time{})
	o.send("resolved", start, end)
	o.want(fires, fires, recovered, fires, recovered)
	o.send("firing", o.at, time.Time{}) // a new start
	o.send("resolved", start, end)
	o.want(fires, fires, recovered, fires, recovered, fires)
}

// The poll and the webhook both report AlertmanagerScrapeDown. The poll knows when
// the rule became active, and the webhook when it fired.
func TestScrapeDownIsPostedAgainAfterItsEnd(t *testing.T) {
	const fires, recovered = "🟠 Disk full", "🟢 Disk full · resolved after 1m0s"
	o := newOutageRig(t)
	o.alertname = "AlertmanagerScrapeDown"
	start := o.at
	o.scrapeDown = fmt.Sprintf(`{"labels":{"alertname":%q},"annotations":{"summary":"Disk full"},"state":"firing","activeAt":%q}`,
		o.alertname, start.Add(-5*time.Minute).Format(time.RFC3339))
	o.polls(1, true)
	o.send("firing", start, time.Time{})
	o.want(fires)
	// Alertmanager ends the alert when it gets no more of it, but the rule still fires.
	o.send("resolved", start, start.Add(time.Minute))
	o.want(fires, recovered)
	o.polls(2, true)
	o.send("firing", start, time.Time{})
	o.want(fires, recovered, fires)
	o.send("resolved", start, start.Add(time.Minute))
	o.scrapeDown = ""
	o.polls(1, true)
	o.want(fires, recovered, fires, recovered)
}

// send delivers one webhook twice: Alertmanager repeats a batch in which another
// alert failed. The second is no news.
func (o *outageRig) send(status string, start, end time.Time) {
	o.t.Helper()
	notes := map[string]string{"summary": "Disk full"}
	if status == "resolved" {
		notes["graph"] = "up" // a query for it fails the test
	}
	body, err := json.Marshal(map[string]any{"version": "4", "alerts": []alert{{
		Fingerprint: "a", Status: status, StartsAt: start, EndsAt: end,
		Labels: map[string]string{"alertname": o.alertname}, Annotations: notes,
	}}})
	if err != nil {
		o.t.Fatal(err)
	}
	for range 2 {
		w := httptest.NewRecorder()
		o.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body)))
		if w.Code != http.StatusNoContent {
			o.t.Fatalf("status %d", w.Code)
		}
	}
}

func TestMainPollsBeforeItListens(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	polls := make(chan error, 1)
	prom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, err := net.Dial("tcp", addr)
		if err == nil {
			conn.Close()
		}
		polls <- err
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer prom.Close()
	listener.Close() // after prom took another port
	file := t.TempDir() + "/outage.json"
	args, flags := os.Args, flag.CommandLine
	defer func() { os.Args, flag.CommandLine = args, flags }()
	flag.CommandLine = flag.NewFlagSet("alert-relay", flag.PanicOnError)
	os.Args = []string{"alert-relay", "-listen=" + addr, "-prometheus-url=" + prom.URL, "-outage-file=" + file}
	go main()
	if err := <-polls; err == nil {
		t.Error("the relay listens before its first poll")
	}
	for { // until it listens
		conn, err := net.Dial("tcp", addr)
		if err == nil {
			conn.Close()
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if o, err := loadOutage(file); err != nil || !o.Older {
		t.Errorf("file after the first poll: %+v, %v", o, err)
	}
	// The chart mounts the volume here.
	if got := flag.Lookup("outage-file").DefValue; path.Dir(got) != "/var/lib/alert-relay" {
		t.Errorf("default outage file %s", got)
	}
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestFailedDeliveryLogNamesAlertAndHidesWebhook(t *testing.T) {
	const secret = "synthetic-token"
	reset := transport(func(*http.Request) (*http.Response, error) { return nil, errors.New("connection reset by peer") })
	// The client's error repeats a redirect that it cannot parse.
	redirect := transport(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost { // the graph query goes to Prometheus
			return reset(req)
		}
		return &http.Response{StatusCode: 302, Body: http.NoBody, Header: http.Header{"Location": {"https://discord.example/v2/" + secret + "%zz"}}}, nil
	})
	for _, tc := range []struct {
		name, webhook, want string
		client              transport
	}{
		{"reset", "https://discord.example/hooks/" + secret, "DiskFull (firing): Discord request failed: connection reset by peer", reset},
		{"broken redirect", "https://discord.example/hooks/" + secret, "DiskFull (firing): Discord request failed: failed to parse Location", redirect},
		{"broken URL", "https://discord.example/%zz/" + secret, "DiskFull (firing): invalid Discord URL", reset},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logged bytes.Buffer
			log.SetOutput(&logged)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })
			file := t.TempDir() + "/webhook"
			if err := os.WriteFile(file, []byte(tc.webhook), 0o600); err != nil {
				t.Fatal(err)
			}
			r := relay{client: &http.Client{Transport: tc.client}, prometheus: "http://prometheus.example", webhookFile: file}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
				`{"version":"4","alerts":[{"fingerprint":"a","status":"firing","labels":{"alertname":"DiskFull"},"annotations":{"graph":"up"}}]}`)))
			if w.Code != http.StatusBadGateway {
				t.Fatalf("status %d", w.Code)
			}
			for _, want := range []string{"DiskFull: graph unavailable", tc.want} {
				if !strings.Contains(logged.String(), want) {
					t.Errorf("log lacks %q:\n%s", want, logged.String())
				}
			}
			if strings.Contains(logged.String(), secret) || tc.name == "reset" && strings.Contains(logged.String(), "discord.example") {
				t.Errorf("log holds the webhook URL:\n%s", logged.String())
			}
		})
	}
}
