package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/fixture"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/warnings"
)

func TestAppLoadsFactoryForecastManifest(t *testing.T) {
	sites := fmt.Sprintf("stars/sites-%x.json", sha256.Sum256([]byte(fixture.Sites)))
	history := fmt.Sprintf("stars/history-map-%x.json", sha256.Sum256([]byte(fixture.History)))
	const prefix = "/factory-public/stars-forecast/"
	objects := map[string]string{
		prefix + "latest.json": fmt.Sprintf(`{"files":{"sites":%q,"historyMap":%q}}`, sites, history),
		prefix + sites:         fixture.Sites,
		prefix + history:       fixture.History,
	}
	r2srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := objects[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("ETag", `"factory-fixture"`)
		_, _ = io.WriteString(w, body)
	}))
	defer r2srv.Close()
	t.Setenv("R2_ENDPOINT", r2srv.URL)
	t.Setenv("S3_ACCESS_KEY_ID", "fixture-key")
	t.Setenv("S3_SECRET_ACCESS_KEY", "fixture-secret")
	t.Setenv("STARS_BUCKET", "stars")
	t.Setenv("STARS_FORECAST_BUCKET", "factory-public")
	t.Setenv("STARS_FORECAST_MANIFEST_KEY", "stars-forecast/latest.json")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	a, err := newApp(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), r2srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.store.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if current := a.store.Current(); current == nil || len(current.Sites) == 0 || current.Version != `"factory-fixture"` {
		t.Fatal("factory snapshot did not load", current)
	}
	resp := httptest.NewRecorder()
	a.admin.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if resp.Code != http.StatusOK {
		t.Fatal(resp.Code, resp.Body.String())
	}
	t.Setenv("STARS_FORECAST_BUCKET", "")
	if _, err := loadConfig(); err == nil {
		t.Fatal("accepted a forecast manifest without its bucket")
	}
}

func TestAppLoadsFactoryHikesManifest(t *testing.T) {
	walks := fmt.Sprintf("walks-%x.json", sha256.Sum256([]byte(fixture.Walks)))
	const prefix = "/factory-public/hikes/"
	objects := map[string]string{
		prefix + "latest.json": fmt.Sprintf(`{"walks":%q}`, walks),
		prefix + walks:         fixture.Walks,
	}
	r2srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := objects[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("ETag", `"hikes-fixture"`)
		_, _ = io.WriteString(w, body)
	}))
	defer r2srv.Close()
	t.Setenv("R2_ENDPOINT", r2srv.URL)
	t.Setenv("S3_ACCESS_KEY_ID", "fixture-key")
	t.Setenv("S3_SECRET_ACCESS_KEY", "fixture-secret")
	t.Setenv("STARS_BUCKET", "stars")
	t.Setenv("STARS_WALKS_KEY", "walks.json")
	t.Setenv("HIKES_MANIFEST_BUCKET", "factory-public")
	t.Setenv("HIKES_MANIFEST_KEY", "hikes/latest.json")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	a, err := newApp(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), r2srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.walks.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if current := a.walks.Current(); current == nil || len(current.Walks) == 0 || current.Version != `"hikes-fixture"` {
		t.Fatal("factory walk snapshot did not load", current)
	}
	t.Setenv("HIKES_MANIFEST_BUCKET", "")
	if _, err := loadConfig(); err == nil {
		t.Fatal("accepted a hikes manifest without its bucket")
	}
}

// The manifest names the hill index, so no poll asks for hillsKey.
func TestAppReadsHillsFromTheHikesManifest(t *testing.T) {
	const index = `{"schema_version":1,"source":{"name":"DoBIH","version":"18.6","attribution":"The Database of British and Irish Hills v18.6","url":"https://www.hill-bagging.co.uk/dobih/","license":"https://creativecommons.org/licenses/by/4.0/","modifications":"Filtered to Scotland; joined to walks."},"hills":[{"number":1,"name":"Meall a' Bhuachaille","classes":["Corbett"],"lat":57.196,"lon":-3.686,"height_m":810}]}`
	walks := fmt.Sprintf("walks-%x.json", sha256.Sum256([]byte(fixture.Walks)))
	hills := fmt.Sprintf("hills-%x.json", sha256.Sum256([]byte(index)))
	const prefix = "/factory-public/hikes/"
	objects := map[string]string{
		prefix + "latest.json": fmt.Sprintf(`{"walks":%q,"hills":%q}`, walks, hills),
		prefix + walks:         fixture.Walks,
		prefix + hills:         index,
	}
	r2srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := objects[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("ETag", `"hikes-fixture"`)
		_, _ = io.WriteString(w, body)
	}))
	defer r2srv.Close()
	t.Setenv("R2_ENDPOINT", r2srv.URL)
	t.Setenv("S3_ACCESS_KEY_ID", "fixture-key")
	t.Setenv("S3_SECRET_ACCESS_KEY", "fixture-secret")
	t.Setenv("HIKES_MANIFEST_BUCKET", "factory-public")
	t.Setenv("HIKES_MANIFEST_KEY", "hikes/latest.json")
	const hill = `"hills":[{"name":"Meall a' Bhuachaille","class":"Corbett","height_m":810}]`
	for enabled, want := range map[string]string{"true": hill, "false": "feature_not_enabled"} {
		t.Setenv("HILLS_ENABLED", enabled)
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		a, err := newApp(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), r2srv.Client())
		if err != nil {
			t.Fatal(err)
		}
		if err := a.walks.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		if a.hills != nil {
			t.Errorf("enabled %s: the app also polls %s", enabled, cfg.hillsKey)
		}
		check := func(filter string) string {
			body := fmt.Sprintf(`{"items":[{"activity":"walk","walk_name":"Meall a' Bhuachaille","date":%q}]%s}`, time.Now().AddDate(0, 0, 1).Format(time.DateOnly), filter)
			req := httptest.NewRequest(http.MethodPost, "/v1/check", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			a.public.ServeHTTP(rec, req)
			return rec.Body.String()
		}
		if got := check(`,"hill_class":"Corbett"`); !strings.Contains(got, want) {
			t.Errorf("enabled %s: %s", enabled, got)
		}
		if got := check(""); !strings.Contains(got, `"walk"`) || strings.Contains(got, hill) != (enabled == "true") {
			t.Errorf("enabled %s, without a filter: %s", enabled, got)
		}
	}
}

func TestAuroraActivationIsIndependentOfReadiness(t *testing.T) {
	r2srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"fixture"`)
		switch r.URL.Path {
		case "/stars/sites.json":
			io.WriteString(w, fixture.Sites)
		case "/stars/history-map.json":
			io.WriteString(w, fixture.History)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer r2srv.Close()
	t.Setenv("R2_ENDPOINT", r2srv.URL)
	t.Setenv("S3_ACCESS_KEY_ID", "fixture-key")
	t.Setenv("S3_SECRET_ACCESS_KEY", "fixture-secret")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	a, err := newApp(cfg, log, r2srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if a.aurora == nil {
		t.Fatal("missing aurora store")
	}
	if err = a.store.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if a.aurora.Refresh(context.Background()) == nil {
		t.Fatal("missing aurora snapshot accepted")
	}
	r := httptest.NewRecorder()
	a.admin.ServeHTTP(r, httptest.NewRequest("GET", "/readyz", nil))
	if r.Code != 200 {
		t.Fatal("aurora broke readiness", r.Body)
	}
	a.draining.Store(true)
	r = httptest.NewRecorder()
	a.admin.ServeHTTP(r, httptest.NewRequest("GET", "/readyz", nil))
	if r.Code != http.StatusServiceUnavailable {
		t.Fatal("draining connector remained ready", r.Body)
	}
	r = httptest.NewRecorder()
	a.public.ServeHTTP(r, httptest.NewRequest("GET", "/v1/aurora?lat=58&lon=-4&at=2026-12-01T23:00:00Z", nil))
	if r.Code != 200 || !strings.Contains(r.Body.String(), `"verdict":"unknown"`) {
		t.Fatal(r.Code, r.Body)
	}
}

func TestUKVActivationIsIndependentAndStrict(t *testing.T) {
	t.Setenv("R2_ENDPOINT", "https://storage.invalid")
	t.Setenv("S3_ACCESS_KEY_ID", "fixture-key")
	t.Setenv("S3_SECRET_ACCESS_KEY", "fixture-secret")
	t.Setenv("UKV_CONSUMER_ENABLED", "false")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	a, err := newApp(cfg, log, &http.Client{})
	if err != nil || a.summits != nil {
		t.Fatal("disabled wiring", err)
	}
	t.Setenv("UKV_CONSUMER_ENABLED", "true")
	cfg, err = loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	a, err = newApp(cfg, log, &http.Client{})
	if err != nil || a.summits == nil || a.summits.Current() != nil {
		t.Fatal("enabled wiring", err)
	}
	t.Setenv("UKV_CONSUMER_ENABLED", "typo")
	if _, err := loadConfig(); err == nil {
		t.Fatal("invalid flag accepted")
	}
}

// End to end through the real wiring: a fake R2 serves the fixture
// snapshots, the store loads them, and both public surfaces answer.
func TestAppServesFromR2Snapshots(t *testing.T) {
	r2srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/stars/connector-sites.json":
			w.Header().Set("ETag", `"s1"`)
			_, _ = io.WriteString(w, fixture.Sites)
		case "/stars/history-map.json":
			w.Header().Set("ETag", `"h1"`)
			_, _ = io.WriteString(w, fixture.History)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer r2srv.Close()

	t.Setenv("R2_ENDPOINT", r2srv.URL)
	t.Setenv("STARS_SITES_KEY", "connector-sites.json")
	t.Setenv("S3_ACCESS_KEY_ID", "key")
	t.Setenv("S3_SECRET_ACCESS_KEY", "secret")
	t.Setenv("PUBLIC_BASE_URL", "https://example.test/")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	a, err := newApp(cfg, log, r2srv.Client())
	if err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	a.admin.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("ready before load: %d", rec.Code)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go a.loadUntilReady(ctx, log)
	deadline := time.Now().Add(5 * time.Second)
	for a.store.Current() == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	rec = httptest.NewRecorder()
	a.admin.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("not ready after load: %d %s", rec.Code, rec.Body)
	}

	rec = httptest.NewRecorder()
	a.public.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/plan?lat=57.19&lon=-3.83&activities=stargaze", nil))
	var body struct {
		Meta struct {
			MethodURL   string `json:"method_url"`
			DataVersion string `json:"data_version"`
		} `json:"meta"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil ||
		body.Meta.MethodURL != "https://example.test/v1/method" || body.Meta.DataVersion != `"s1"|"h1"` {
		t.Fatalf("api: %d %s", rec.Code, rec.Body)
	}

	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{}}}`))
	rec = httptest.NewRecorder()
	a.public.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"serverInfo"`) {
		t.Fatalf("mcp: %d %s", rec.Code, rec.Body)
	}

	// Paths ServeMux would 301 to a root-relative Location (escaping a
	// prefix-stripping route) are answered in place instead.
	for _, p := range []string{"/v1", "/v1//plan", "/v1/./method"} {
		rec = httptest.NewRecorder()
		a.public.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusNotFound || rec.Header().Get("Location") != "" {
			t.Fatalf("%s: %d Location %q", p, rec.Code, rec.Header().Get("Location"))
		}
		if !strings.Contains(rec.Body.String(), "https://example.test/v1/openapi.json") {
			t.Fatalf("%s: 404 hint %s", p, rec.Body)
		}
	}

	// Admin paths are not on the public mux.
	rec = httptest.NewRecorder()
	a.public.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("public /metrics: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	a.admin.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "scotland_connector_calls_total") {
		t.Fatalf("admin /metrics: %d", rec.Code)
	}
}

// The alert ScotlandForecastStale reads both ages, and it reads -1 as an old
// snapshot.
func TestForecastAgeGauges(t *testing.T) {
	const fetched = `"forecast_fetched_at":"2026-10-19T14:20:00Z"`
	objects := map[string]string{}
	r2srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := objects[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("ETag", fmt.Sprintf(`"%x"`, sha256.Sum256([]byte(body))))
		_, _ = io.WriteString(w, body)
	}))
	defer r2srv.Close()
	t.Setenv("R2_ENDPOINT", r2srv.URL)
	t.Setenv("S3_ACCESS_KEY_ID", "key")
	t.Setenv("S3_SECRET_ACCESS_KEY", "secret")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	a, err := newApp(cfg, slog.New(slog.DiscardHandler), r2srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	age := func(gauge string) float64 {
		t.Helper()
		rec := httptest.NewRecorder()
		a.admin.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		_, rest, _ := strings.Cut(rec.Body.String(), "\n"+gauge+" ")
		value, _, _ := strings.Cut(rest, "\n")
		seconds, err := strconv.ParseFloat(value, 64)
		if err != nil {
			t.Fatalf("%s: %v in %s", gauge, err, rec.Body)
		}
		return seconds
	}
	for _, tc := range []struct{ name, sites, walks, sitesSince, walksSince string }{
		{"no snapshot", "", "", "", ""},
		{"half of the walks are newer", fixture.Sites, strings.Replace(fixture.Walks, fetched, strings.Replace(fetched, "14:20", "18:20", 1), 1), "2026-10-19T14:05:00Z", "2026-10-19T18:20:00Z"},
		{"no walk has a forecast", fixture.Sites, strings.ReplaceAll(fixture.Walks, fetched, `"forecast_fetched_at":null`), "2026-10-19T14:05:00Z", ""},
	} {
		if tc.sites != "" {
			objects["/stars/sites.json"], objects["/stars/history-map.json"], objects["/stars/walks.json"] = tc.sites, fixture.History, tc.walks
			if err := errors.Join(a.store.Refresh(t.Context()), a.walks.Refresh(t.Context())); err != nil {
				t.Fatal(err)
			}
		}
		for gauge, since := range map[string]string{
			"scotland_connector_forecast_age_seconds":       tc.sitesSince,
			"scotland_connector_walks_forecast_age_seconds": tc.walksSince,
		} {
			want := -1.0
			if since != "" {
				at, err := time.Parse(time.RFC3339, since)
				if err != nil {
					t.Fatal(err)
				}
				want = time.Since(at).Seconds()
			}
			if got := age(gauge); math.Abs(got-want) > 60 {
				t.Errorf("%s: %s is %.0f, want %.0f", tc.name, gauge, got, want)
			}
		}
	}
}

func TestLoadConfigRequiresEndpoint(t *testing.T) {
	t.Setenv("R2_ENDPOINT", "")
	if _, err := loadConfig(); err == nil {
		t.Fatal("accepted an empty R2_ENDPOINT")
	}
	t.Setenv("R2_ENDPOINT", "https://r2.example")
	t.Setenv("REFRESH_INTERVAL", "1s")
	if _, err := loadConfig(); err == nil {
		t.Fatal("accepted a 1s refresh")
	}
}

func TestSitesKeyDefaultAndSelection(t *testing.T) {
	t.Setenv("R2_ENDPOINT", "https://r2.example")
	t.Setenv("STARS_SITES_KEY", "")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.sitesKey != "sites.json" {
		t.Fatalf("default: %+v", cfg)
	}
	t.Setenv("STARS_SITES_KEY", "connector-sites.json")
	cfg, err = loadConfig()
	if err != nil || cfg.sitesKey != "connector-sites.json" {
		t.Fatalf("selected: %+v, %v", cfg, err)
	}
}

func TestWarningsAppDefaultOffAndEnabledThroughRealGetter(t *testing.T) {
	now := time.Now().UTC().Add(-time.Second)
	snapshot := warnings.Snapshot{Version: 1, CreatedAt: now}
	for _, code := range warnings.Regions {
		snapshot.Regions = append(snapshot.Regions, warnings.Region{Code: code, Complete: true, CheckedAt: now, Items: []warnings.Item{}})
	}
	bytes, _ := json.Marshal(snapshot)
	requests := 0
	r2srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
			t.Error("real R2 signing path missing")
		}
		w.Header().Set("ETag", `"fixture"`)
		switch r.URL.Path {
		case "/stars/sites.json":
			io.WriteString(w, fixture.Sites)
		case "/stars/history-map.json":
			io.WriteString(w, fixture.History)
		case "/stars/warnings.json":
			requests++
			w.Write(bytes)
		default:
			w.WriteHeader(404)
		}
	}))
	defer r2srv.Close()
	t.Setenv("R2_ENDPOINT", r2srv.URL)
	t.Setenv("S3_ACCESS_KEY_ID", "fixture-key")
	t.Setenv("S3_SECRET_ACCESS_KEY", "fixture-secret")
	t.Setenv("WARNINGS_ENABLED", "")
	cfg, e := loadConfig()
	if e != nil || cfg.warningsEnabled {
		t.Fatal(cfg, e)
	}
	for _, enabled := range []string{"false", "true"} {
		t.Setenv("WARNINGS_ENABLED", enabled)
		cfg, e = loadConfig()
		if e != nil {
			t.Fatal(e)
		}
		a, e := newApp(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), r2srv.Client())
		if e != nil {
			t.Fatal(e)
		}
		if (a.warnings != nil) != (enabled == "true") {
			t.Fatal("activation wiring")
		}
		if e = a.store.Refresh(context.Background()); e != nil {
			t.Fatal(e)
		}
		// Readiness succeeds before a warnings snapshot exists.
		rec := httptest.NewRecorder()
		a.admin.ServeHTTP(rec, httptest.NewRequest("GET", "/readyz", nil))
		if rec.Code != 200 {
			t.Fatal(rec.Body)
		}
		if a.warnings != nil {
			if e = a.warnings.Refresh(context.Background()); e != nil {
				t.Fatal(e)
			}
		}
		for _, path := range []string{"/v1/plan?lat=57.3&lon=-3.7&activities=stargaze", "/v1/light?lat=57.3&lon=-3.7"} {
			req := httptest.NewRequest("GET", path, nil)
			req.Header.Set("If-None-Match", "*")
			rec = httptest.NewRecorder()
			a.public.ServeHTTP(rec, req)
			if enabled == "true" {
				if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Cloudflare-CDN-Cache-Control") != "no-store" || rec.Header().Get("ETag") != "" || !strings.Contains(rec.Body.String(), "Met Office") {
					t.Fatal(rec.Code, rec.Header(), rec.Body)
				}
			} else if rec.Code != 304 {
				t.Fatal("default cache changed", rec.Code, rec.Body)
			}
		}
		req := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"light","arguments":{"lat":57.3,"lon":-3.7}}}`))
		req.Header.Set("MCP-Protocol-Version", "2025-06-18")
		rec = httptest.NewRecorder()
		a.public.ServeHTTP(rec, req)
		if rec.Code != 200 || strings.Contains(rec.Body.String(), "Met Office") != (enabled == "true") {
			t.Fatal(rec.Code, rec.Body)
		}
	}
	if requests != 1 {
		t.Fatal("default-off requested warnings", requests)
	}
	t.Setenv("WARNINGS_ENABLED", "maybe")
	if _, e = loadConfig(); e == nil {
		t.Fatal("invalid flag")
	}
}

func TestHillsDefaultOffAndAbsentDoesNotAffectReadiness(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", "fixture")
		switch r.URL.Path {
		case "/stars/sites.json":
			io.WriteString(w, fixture.Sites)
		case "/stars/history-map.json":
			io.WriteString(w, fixture.History)
		default:
			calls++
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	t.Setenv("R2_ENDPOINT", srv.URL)
	t.Setenv("S3_ACCESS_KEY_ID", "fixture")
	t.Setenv("S3_SECRET_ACCESS_KEY", "fixture")
	t.Setenv("HILLS_ENABLED", "")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.hillsEnabled || cfg.refreshInterval != time.Minute || cfg.hillsKey != "hills.json" {
		t.Fatal(cfg)
	}
	for _, enabled := range []bool{false, true} {
		cfg.hillsEnabled = enabled
		a, err := newApp(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), srv.Client())
		if err != nil {
			t.Fatal(err)
		}
		if (a.hills != nil) != enabled {
			t.Fatal("activation mismatch")
		}
		if err := a.store.Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		if !enabled && calls != 0 {
			t.Fatal("disabled hills fetched")
		}
		if enabled && (a.hills.Refresh(context.Background()) == nil || a.hills.Current() != nil) {
			t.Fatal("missing hills accepted")
		}
		rec := httptest.NewRecorder()
		a.admin.ServeHTTP(rec, httptest.NewRequest("GET", "/readyz", nil))
		if rec.Code != 200 {
			t.Fatal(rec.Body)
		}
	}
	t.Setenv("HILLS_ENABLED", "maybe")
	if _, err := loadConfig(); err == nil {
		t.Fatal("invalid activation accepted")
	}
}

func TestRoadworksActivationIsIndependentOfReadiness(t *testing.T) {
	r2srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"fixture"`)
		switch r.URL.Path {
		case "/stars/sites.json":
			io.WriteString(w, fixture.Sites)
		case "/stars/history-map.json":
			io.WriteString(w, fixture.History)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer r2srv.Close()
	t.Setenv("R2_ENDPOINT", r2srv.URL)
	t.Setenv("S3_ACCESS_KEY_ID", "fixture-key")
	t.Setenv("S3_SECRET_ACCESS_KEY", "fixture-secret")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, enabled := range []string{"false", "true"} {
		t.Setenv("ROADWORKS_ENABLED", enabled)
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		a, err := newApp(cfg, log, r2srv.Client())
		if err != nil {
			t.Fatal(err)
		}
		if (a.roadworks != nil) != (enabled == "true") {
			t.Fatal("activation flag")
		}
		if err = a.store.Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		if a.roadworks != nil && a.roadworks.Refresh(context.Background()) == nil {
			t.Fatal("missing roadworks snapshot accepted")
		}
		r := httptest.NewRecorder()
		a.admin.ServeHTTP(r, httptest.NewRequest("GET", "/readyz", nil))
		if r.Code != 200 {
			t.Fatal("roadworks broke readiness", r.Body)
		}
	}
	t.Setenv("ROADWORKS_ENABLED", "maybe")
	if _, err := loadConfig(); err == nil {
		t.Fatal("invalid activation value")
	}
}

func TestWarningsBucketOverride(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.WriteHeader(404)
	}))
	defer srv.Close()
	t.Setenv("R2_ENDPOINT", srv.URL)
	t.Setenv("S3_ACCESS_KEY_ID", "fixture-key")
	t.Setenv("S3_SECRET_ACCESS_KEY", "fixture-secret")
	t.Setenv("WARNINGS_ENABLED", "true")
	for bucket, want := range map[string]string{"": "/stars/warnings.json", "factory-public": "/factory-public/warnings.json"} {
		t.Setenv("STARS_WARNINGS_BUCKET", bucket)
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		a, err := newApp(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), srv.Client())
		if err != nil {
			t.Fatal(err)
		}
		paths = nil
		_ = a.warnings.Refresh(context.Background())
		if len(paths) != 1 || paths[0] != want {
			t.Fatalf("bucket %q read %v, want %s", bucket, paths, want)
		}
	}
}

// UKV_SUMMITS_BUCKET and ROADWORKS_BUCKET move only their own reads, for
// snapshots that a factory writer mirrors to another bucket.
func TestOptionalSnapshotBuckets(t *testing.T) {
	var paths []string
	r2srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("ETag", `"fixture"`)
		switch r.URL.Path {
		case "/factory-public/roadworks/latest.json":
			w.Write(fixture.RoadworksJSON)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer r2srv.Close()
	t.Setenv("R2_ENDPOINT", r2srv.URL)
	t.Setenv("S3_ACCESS_KEY_ID", "fixture-key")
	t.Setenv("S3_SECRET_ACCESS_KEY", "fixture-secret")
	t.Setenv("ROADWORKS_ENABLED", "true")
	t.Setenv("ROADWORKS_BUCKET", "factory-public")
	t.Setenv("ROADWORKS_KEY", "roadworks/latest.json")
	t.Setenv("UKV_CONSUMER_ENABLED", "true")
	t.Setenv("UKV_SUMMITS_BUCKET", "factory-public")
	t.Setenv("UKV_SUMMITS_KEY", "ukv-summits/latest.json")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	a, err := newApp(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), r2srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.roadworks.Refresh(context.Background()); err != nil || a.roadworks.Current() == nil {
		t.Fatal("roadworks bucket override", err)
	}
	if a.summits.Refresh(context.Background()) == nil {
		t.Fatal("missing summits snapshot accepted")
	}
	a.aurora.Refresh(context.Background())
	want := []string{"/factory-public/roadworks/latest.json", "/factory-public/ukv-summits/latest.json", "/stars/aurora.json"}
	if strings.Join(paths, " ") != strings.Join(want, " ") {
		t.Fatalf("paths %v, want %v", paths, want)
	}
}

func TestLoadConfigBoundaries(t *testing.T) {
	for _, key := range strings.Fields("ROADWORKS_ENABLED WARNINGS_ENABLED HILLS_ENABLED UKV_CONSUMER_ENABLED REFRESH_INTERVAL SHUTDOWN_GRACE STARS_FORECAST_BUCKET STARS_FORECAST_MANIFEST_KEY HIKES_MANIFEST_BUCKET HIKES_MANIFEST_KEY") {
		t.Setenv(key, "")
	}
	t.Setenv("R2_ENDPOINT", "https://storage.invalid")
	for _, tc := range []struct {
		key, value   string
		wantInterval time.Duration
	}{
		{"REFRESH_INTERVAL", " 5s ", 5 * time.Second},
		{"REFRESH_INTERVAL", "4999999999ns", 0},
		{"REFRESH_INTERVAL", "5", 0},
		{"REFRESH_INTERVAL", "  ", time.Minute},
		{"SHUTDOWN_GRACE", "1minute", 0},
		{"STARS_FORECAST_BUCKET", "forecast", 0},
		{"HIKES_MANIFEST_BUCKET", "hikes", 0},
		{"R2_ENDPOINT", " \t ", 0},
	} {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)
			cfg, err := loadConfig()
			if tc.wantInterval == 0 {
				if err == nil || !strings.Contains(err.Error(), tc.key) {
					t.Fatalf("expected error naming %s, got %v", tc.key, err)
				}
				return
			}
			if err != nil || cfg.refreshInterval != tc.wantInterval {
				t.Fatalf("refresh interval = %v, err = %v, want %v", cfg.refreshInterval, err, tc.wantInterval)
			}
		})
	}
}

func TestColdAppListenerBoundaries(t *testing.T) {
	cfg := config{r2Endpoint: "https://storage.invalid", refreshInterval: time.Minute}
	cfg.r2Creds.AccessKeyID = "fixture"
	cfg.r2Creds.SecretAccessKey = "fixture"
	a, err := newApp(cfg, slog.Default(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		handler      http.Handler
		method, path string
		want         int
	}{
		{a.admin, "GET", "/healthz", http.StatusOK},
		{a.admin, "POST", "/readyz", http.StatusMethodNotAllowed},
		{a.admin, "GET", "/v1/method", http.StatusNotFound},
		{a.public, "GET", "/healthz", http.StatusNotFound},
		{a.public, "GET", "/readyz", http.StatusNotFound},
		{a.public, "POST", "/mcp/", http.StatusNotFound},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			tc.handler.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
		})
	}
}
