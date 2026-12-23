package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/connector"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/fixture"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/meter"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/verdict"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/walks"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/warnings"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func handler(loaded bool) *Handler {
	h, err := New(fixture.Service(loaded), meter.New(prometheus.NewRegistry()), slog.New(slog.NewTextHandler(io.Discard, nil)), "")
	if err != nil {
		panic(err)
	}
	return h
}

func TestOpenAPIServerIsThePublicBaseURL(t *testing.T) {
	h, err := New(fixture.Service(true), meter.New(prometheus.NewRegistry()), slog.New(slog.NewTextHandler(io.Discard, nil)), "https://jomcgi.dev/scotland")
	if err != nil {
		t.Fatal(err)
	}
	_, body := get(t, h, "/v1/openapi.json")
	servers, _ := body["servers"].([]any)
	if len(servers) != 1 || servers[0].(map[string]any)["url"] != "https://jomcgi.dev/scotland" {
		t.Fatalf("servers = %v", body["servers"])
	}
	if _, ok := body["paths"].(map[string]any)["/v1/plan"]; !ok {
		t.Fatal("rewritten document lost its paths")
	}
}

func get(t *testing.T, h http.Handler, url string, hdr ...string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, url, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var body map[string]any
	if strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") && rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: invalid JSON: %v", url, err)
		}
	}
	return rec, body
}

func postCheck(t *testing.T, h http.Handler, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/check", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("check %s: invalid JSON %q: %v", body, rec.Body, err)
	}
	return rec, out
}

func checkMeta(t *testing.T, what string, body map[string]any) {
	t.Helper()
	if _, ok := body["data"]; !ok {
		t.Fatalf("%s: no data", what)
	}
	meta, _ := body["meta"].(map[string]any)
	for _, k := range []string{"api_version", "generated_at", "as_of", "forecast_fetched_at", "data_version", "method_url", "sources"} {
		if _, ok := meta[k]; !ok {
			t.Errorf("%s: meta.%s missing", what, k)
		}
	}
}

const checkBody = `{"items":[{"activity":"walk","date":"2026-10-20","walk_name":"Cairn Gorm"},{"activity":"stargaze","date":"2026-10-19","lat":57.3,"lon":-3.7}]}`

// The envelope contract: every 200 carries data and a complete meta block.
// plan answers are cached at the edge; check answers, being POSTs, are not.
func TestEnvelopeContract(t *testing.T) {
	h := handler(true)
	for _, url := range []string{
		"/v1/plan?lat=57.19&lon=-3.83",
		"/v1/plan?lat=57.19&lon=-3.83&radius_km=100&from=2026-10-20&to=2026-10-26&limit=5&max_duration_h=4.5&max_ascent_m=800",
		"/v1/plan?lat=57.19&lon=-3.83&activities=walk,stargaze",
		"/v1/plan?lat=57.19&lon=-3.83&activities=walk&activities=stargaze",
		"/v1/plan?lat=57.19&lon=-3.83&min_duration_h=1&min_length_km=2&max_length_km=20&max_rain_mm_h=0.5&max_wind_kmh=40&min_temp_c=-2",
	} {
		rec, body := get(t, h, url)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", url, rec.Code, rec.Body)
		}
		if rec.Header().Get("Cache-Control") != CacheControl.browser || rec.Header().Get("ETag") == "" {
			t.Fatalf("%s: cache headers %v", url, rec.Header())
		}
		// Cloudflare reads its own header first; s-maxage there would disable
		// the stale directives, so the edge lifetime must arrive as max-age.
		if edge := rec.Header().Get("Cloudflare-CDN-Cache-Control"); edge != CacheControl.edge || strings.Contains(edge, "s-maxage") {
			t.Fatalf("%s: cache headers %v", url, rec.Header())
		}
		if cutoff := body["data"].(map[string]any)["hourly_until"]; cutoff != "2026-10-21T14:20:00Z" {
			t.Fatalf("hourly_until = %v", cutoff)
		}
		checkMeta(t, url, body)
	}
	rec, body := postCheck(t, h, checkBody)
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Cloudflare-CDN-Cache-Control") != "no-store" || rec.Header().Get("ETag") != "" {
		t.Fatalf("check: status %d headers %v", rec.Code, rec.Header())
	}
	checkMeta(t, "check", body)
	if items := body["data"].(map[string]any)["items"].([]any); len(items) != 2 {
		t.Fatalf("check items %v", items)
	}
}

func TestActivitiesListForms(t *testing.T) {
	h := handler(true)
	for url, want := range map[string]string{
		"/v1/plan?lat=57.19&lon=-3.83&activities=stargaze":                 "stargaze",
		"/v1/plan?lat=57.19&lon=-3.83&activities=stargaze,+walk":           "walk,stargaze",
		"/v1/plan?lat=57.19&lon=-3.83&activities=walk&activities=stargaze": "walk,stargaze",
		"/v1/plan?lat=57.19&lon=-3.83&activities=":                         "walk,stargaze",
	} {
		_, body := get(t, h, url)
		var got []string
		for _, a := range body["data"].(map[string]any)["query"].(map[string]any)["activities"].([]any) {
			got = append(got, a.(string))
		}
		if strings.Join(got, ",") != want {
			t.Errorf("%s: activities %v", url, got)
		}
	}
}

func TestCapsAreEnforced(t *testing.T) {
	h := handler(true)
	for _, url := range []string{
		"/v1/plan",
		"/v1/plan?lat=57.19",
		"/v1/plan?lat=north&lon=-3.8",
		"/v1/plan?lat=51.5&lon=-0.12",
		"/v1/plan?place=Aviemore",
		"/v1/plan?lat=57&lon=-3.8&limit=6",
		"/v1/plan?lat=57&lon=-3.8&limit=ten",
		"/v1/plan?lat=57&lon=-3.8&radius_km=101",
		"/v1/plan?lat=57&lon=-3.8&from=tomorrow",
		"/v1/plan?lat=57&lon=-3.8&from=2026-10-20&to=2026-10-27",
		"/v1/plan?lat=57&lon=-3.8&activities=walk,ski",
		"/v1/plan?lat=57&lon=-3.8&activities=ski",
		"/v1/plan?lat=57&lon=-3.8&max_ascent_m=lots",
		"/v1/plan?lat=57&lon=-3.8&max_duration_h=0",
		"/v1/plan?lat=57&lon=-3.8&max_rain_mm_h=11",
		"/v1/plan?lat=57&lon=-3.8&max_wind_kmh=windy",
		"/v1/plan?lat=57&lon=-3.8&max_gust_kmh=50",
		"/v1/plan?lat=57&lon=-3.8&max_rain_chance_pct=30",
		"/v1/plan?lat=57&lon=-3.8&min_length_km=10&max_length_km=5",
	} {
		rec, body := get(t, h, url)
		errObj, _ := body["error"].(map[string]any)
		if rec.Code != http.StatusBadRequest || errObj["code"] != "invalid_parameter" || errObj["param"] == "" {
			t.Errorf("%s: status %d body %s", url, rec.Code, rec.Body)
		}
		if rec.Header().Get("Cache-Control") != cacheControlError.browser {
			t.Errorf("%s: cache headers %v", url, rec.Header())
		}
	}
	for _, body := range []string{
		``,
		`{`,
		`[]`,
		`{"items":[]}`,
		`{"items":[{"activity":"walk","date":"2026-10-20","walk_name":"gorm","colour":"red"}]}`,
		`{"items":[{"activity":"walk","date":"2026-10-20","walk_name":"gorm"}],"extra":1}`,
		`{"items":[{"activity":"walk","date":"2026-10-20","walk_name":"gorm"}]} {}`,
		`{"items":[{"activity":"walk","date":"2026-10-20","walk_name":"gorm"}]}]`,
		`{"items":[{"activity":"walk","date":"2026-10-20","walk_name":"gorm"}]}}`,
		`{"items":[{"activity":"walk","date":"2026-10-20"}]}`,
		`{"items":[{"activity":"walk","date":"2026-10-20","walk_name":"gorm"}],"max_rain_mm_h":11}`,
		`{"items":[{"activity":"stargaze","date":"2026-10-20","lat":"57"}]}`,
		`{"items":[{"activity":"walk","date":"2026-10-20","walk_name":"` + strings.Repeat("a", maxCheckBody) + `"}]}`,
	} {
		rec, out := postCheck(t, h, body)
		errObj, _ := out["error"].(map[string]any)
		if rec.Code != http.StatusBadRequest || errObj["code"] != "invalid_parameter" || errObj["param"] == "" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("check %.80s: status %d headers %v body %.200s", body, rec.Code, rec.Header(), rec.Body)
		}
	}
}

// A tool that drops a key answers without the limit that the caller sent.
func TestQueryKeys(t *testing.T) {
	h := handler(true)
	for path, param := range map[string]string{
		"/v1/plan?max_wind=30":                            "max_wind",
		"/v1/plan?max_wind_kmh=30&max_wind_kmh=60":        "max_wind_kmh",
		"/v1/plan?max_wind_kmh=30%zz":                     "query",
		"/v1/plan?max_wind_kmh=30;max_rain_mm_h=0":        "query",
		"/v1/plan?hill_name=" + strings.Repeat("a", 1024): "query",
		"/v1/plan?car_free=yes":                           "car_free",
		"/v1/light?limit=3":                               "limit",
		"/v1/light?compact=yes":                           "compact",
		"/v1/light?kinds=golden&kinds=milky_way":          "kinds",
		"/v1/outlook?compact=true":                        "compact",
		"/v1/outlook?kinds=night":                         "kinds",
		"/v1/aurora?from=2026-10-20":                      "from",
	} {
		rec, body := get(t, h, path+"&lat=57.3&lon=-3.7")
		if errObj, _ := body["error"].(map[string]any); rec.Code != http.StatusBadRequest || errObj["param"] != param {
			t.Errorf("%.80s: status %d, want an error for %s: %s", path, rec.Code, param, rec.Body)
		}
	}
	// Of two unknown keys, the answer always names the first in the alphabet.
	for range 20 {
		if _, body := get(t, h, "/v1/plan?wind=1&rain=1&lat=57.3&lon=-3.7"); body["error"].(map[string]any)["param"] != "rain" {
			t.Fatalf("two unknown keys: %v", body["error"])
		}
	}
	post := httptest.NewRecorder()
	h.ServeHTTP(post, httptest.NewRequest(http.MethodPost, "/v1/check?max_wind_kmh=5", strings.NewReader(checkBody)))
	if post.Code != http.StatusBadRequest || !strings.Contains(post.Body.String(), "max_wind_kmh") {
		t.Errorf("a limit in the query of check: status %d: %.200s", post.Code, post.Body)
	}
	if rec, _ := get(t, h, "/v1/plan?lat=57.3&lon=-3.7&max_gust_kmh=30"); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "not offered") {
		t.Errorf("a withdrawn limit: status %d: %s", rec.Code, rec.Body)
	}
	if rec, _ := get(t, h, "/v1/plan?lat=57.3&lon=-3.7&car_free=false"); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "car_free") {
		t.Errorf("car_free=false: status %d: %.300s", rec.Code, rec.Body)
	}
}

// A browser POSTing JSON preflights first; the answer allows it from any
// origin, as the GET routes are.
func TestCheckPreflight(t *testing.T) {
	req := httptest.NewRequest(http.MethodOptions, "/v1/check", nil)
	req.Header.Set("Origin", "https://example.org")
	req.Header.Set("Access-Control-Request-Method", "POST")
	req.Header.Set("Access-Control-Request-Headers", "content-type")
	rec := httptest.NewRecorder()
	handler(true).ServeHTTP(rec, req)
	hdr := rec.Header()
	if rec.Code != http.StatusNoContent || hdr.Get("Access-Control-Allow-Origin") != "*" ||
		!strings.Contains(hdr.Get("Access-Control-Allow-Methods"), "POST") || !strings.EqualFold(hdr.Get("Access-Control-Allow-Headers"), "content-type") {
		t.Fatalf("preflight %d %v", rec.Code, hdr)
	}
	// A wrong method on a real endpoint says so, and which methods to use.
	if rec, body := get(t, handler(true), "/v1/check"); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "POST, OPTIONS" ||
		body["error"].(map[string]any)["code"] != "method_not_allowed" {
		t.Fatalf("GET /v1/check = %d %v", rec.Code, rec.Header())
	}
	post := httptest.NewRecorder()
	handler(true).ServeHTTP(post, httptest.NewRequest(http.MethodPost, "/v1/plan", strings.NewReader("{}")))
	if post.Code != http.StatusMethodNotAllowed || post.Header().Get("Allow") != "GET" {
		t.Fatalf("POST /v1/plan = %d %v", post.Code, post.Header())
	}
}

func TestConditionalGet(t *testing.T) {
	h := handler(true)
	rec, _ := get(t, h, "/v1/plan?lat=57.19&lon=-3.83")
	tag := rec.Header().Get("ETag")
	rec, _ = get(t, h, "/v1/plan?lat=57.19&lon=-3.83", "If-None-Match", `"other", W/`+tag)
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Fatalf("conditional GET = %d", rec.Code)
	}
}

func TestUnavailableIsNotCached(t *testing.T) {
	rec, body := get(t, handler(false), "/v1/plan?lat=57.19&lon=-3.83")
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Cache-Control") != "no-store" ||
		rec.Header().Get("Cloudflare-CDN-Cache-Control") != "no-store" || rec.Header().Get("Retry-After") == "" || body["error"] == nil {
		t.Fatalf("status %d headers %v", rec.Code, rec.Header())
	}
	if rec, _ := postCheck(t, handler(false), checkBody); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("check status %d", rec.Code)
	}
}

// An answer that JSON cannot carry is a failure: no cache may keep it, and the
// meter counts an error.
func TestAnswerThatDoesNotEncodeIsAnError(t *testing.T) {
	broken := fixture.WalkDataset()
	for i := range broken.Walks {
		broken.Walks[i].LengthKm = math.NaN()
	}
	for tool, ask := range map[string]func(http.Handler) (*httptest.ResponseRecorder, map[string]any){
		"plan": func(h http.Handler) (*httptest.ResponseRecorder, map[string]any) {
			return get(t, h, "/v1/plan?lat=57.19&lon=-3.83")
		},
		"check": func(h http.Handler) (*httptest.ResponseRecorder, map[string]any) { return postCheck(t, h, checkBody) },
	} {
		svc := fixture.Service(true)
		svc.Walks = fixture.WalkSource{DS: broken}
		reg := prometheus.NewRegistry()
		h, err := New(svc, meter.New(reg), slog.New(slog.NewTextHandler(io.Discard, nil)), "")
		if err != nil {
			t.Fatal(err)
		}
		rec, body := ask(h)
		errObj, _ := body["error"].(map[string]any)
		if rec.Code != http.StatusInternalServerError || errObj["code"] != "internal" || body["meta"] == nil {
			t.Errorf("%s: status %d body %s", tool, rec.Code, rec.Body)
		}
		// Result has the headers that a client gets, and none set after the status.
		if hdr := rec.Result().Header; hdr.Get("ETag") != "" || hdr.Get("Cache-Control") != "no-store" || hdr.Get("Cloudflare-CDN-Cache-Control") != "no-store" {
			t.Errorf("%s: cache headers %v", tool, hdr)
		}
		want := `# HELP scotland_connector_calls_total Calls by tool, surface (api, mcp), client class and outcome.
# TYPE scotland_connector_calls_total counter
scotland_connector_calls_total{client_class="direct",outcome="error",surface="api",tool="` + tool + `"} 1
`
		if err := testutil.GatherAndCompare(reg, strings.NewReader(want), "scotland_connector_calls_total", "scotland_connector_results_total"); err != nil {
			t.Errorf("%s: %v", tool, err)
		}
	}
}

// The answer repeats the instant in UTC, and an offset can move it out of the
// years that JSON can carry.
func TestAuroraInstantAtTheEndsOfTheCalendar(t *testing.T) {
	h := handler(true)
	for at, want := range map[string]int{
		"9999-12-31T23:59:59Z":      http.StatusOK,
		"9999-12-31T23:59:59-01:00": http.StatusBadRequest,
		"0000-01-01T00:00:00Z":      http.StatusOK,
		"0000-01-01T00:00:00+01:00": http.StatusBadRequest,
	} {
		rec, body := get(t, h, "/v1/aurora?lat=57&lon=-4&at="+url.QueryEscape(at))
		if rec.Code != want {
			t.Errorf("%s: status %d body %s", at, rec.Code, rec.Body)
		}
		if errObj, _ := body["error"].(map[string]any); want == http.StatusBadRequest && errObj["param"] != "at" {
			t.Errorf("%s: %s", at, rec.Body)
		}
	}
}

func TestHillFiltersReachBothRESTTools(t *testing.T) {
	h := handler(true)
	r, _ := get(t, h, "/v1/plan?lat=57&lon=-4&activities=walk&hill_class=Munro&hill_name=Ben%20Nevis")
	if r.Code != http.StatusBadRequest || r.Header().Get("Retry-After") != "" || !strings.Contains(r.Body.String(), `"code":"feature_not_enabled"`) || !strings.Contains(r.Body.String(), "hill filters are not enabled") {
		t.Fatal(r.Code, r.Body)
	}
	r, _ = postCheck(t, h, `{"items":[{"activity":"walk","date":"2026-10-20","walk_name":"Ben Nevis"}],"hill_class":"Munro","hill_name":"Ben Nevis"}`)
	if r.Code != http.StatusBadRequest || r.Header().Get("Retry-After") != "" || !strings.Contains(r.Body.String(), `"code":"feature_not_enabled"`) || !strings.Contains(r.Body.String(), "hill filters are not enabled") {
		t.Fatal(r.Code, r.Body)
	}
}

// Walks that have loaded without the hills answer every question that has no hill in
// it. A retry does not help one that has, so its refusal says to leave the filter out.
func TestMissingHillsAreNotALoadingForecast(t *testing.T) {
	svc := fixture.Service(true)
	svc.Hills = noHills{}
	reg := prometheus.NewRegistry()
	h, err := New(svc, meter.New(reg), slog.New(slog.DiscardHandler), "")
	if err != nil {
		t.Fatal(err)
	}
	r, _ := get(t, h, "/v1/plan?lat=57&lon=-4&activities=walk&hill_class=Munro")
	if r.Code != http.StatusServiceUnavailable || r.Header().Get("Cache-Control") != "no-store" || r.Header().Get("Retry-After") != "" || !strings.Contains(r.Body.String(), `"code":"unavailable"`) || !strings.Contains(r.Body.String(), "ask again without hill_class and hill_name") {
		t.Errorf("with a filter: %d %v %s", r.Code, r.Header(), r.Body)
	}
	want := `# HELP scotland_connector_calls_total Calls by tool, surface (api, mcp), client class and outcome.
# TYPE scotland_connector_calls_total counter
scotland_connector_calls_total{client_class="direct",outcome="unavailable",surface="api",tool="plan"} 1
`
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want), "scotland_connector_calls_total"); err != nil {
		t.Error(err)
	}
	if r, _ := get(t, h, "/v1/plan?lat=57&lon=-4&activities=walk"); r.Code != http.StatusOK {
		t.Errorf("without a filter: %d %s", r.Code, r.Body)
	}
}

type noHills struct{}

func (noHills) Current() *walks.HillDataset { return nil }

func TestUnknownPathIs404(t *testing.T) {
	for _, p := range []string{"/v1/sites", "/v1/dark-sky-windows", "/v1/walk-windows"} {
		rec, body := get(t, handler(true), p)
		if rec.Code != http.StatusNotFound || body["error"] == nil {
			t.Fatalf("%s: status %d", p, rec.Code)
		}
	}
}

type specSchema struct {
	Description string                `json:"description"`
	Type        any                   `json:"type"`
	Ref         string                `json:"$ref"`
	Minimum     *float64              `json:"minimum"`
	Maximum     *float64              `json:"maximum"`
	Default     any                   `json:"default"`
	MaxLength   *int                  `json:"maxLength"`
	MinItems    *int                  `json:"minItems"`
	MaxItems    *int                  `json:"maxItems"`
	Enum        []string              `json:"enum"`
	Required    []string              `json:"required"`
	Properties  map[string]specSchema `json:"properties"`
	Items       *specSchema           `json:"items"`
}

// openapi.json is the published contract: its operations must be exactly
// the served routes and its caps must equal the code's.
func TestOpenAPIMatchesCode(t *testing.T) {
	var spec struct {
		Paths map[string]map[string]struct {
			OperationID string `json:"operationId"`
			Parameters  []struct {
				Name        string     `json:"name"`
				Required    bool       `json:"required"`
				Description string     `json:"description"`
				Schema      specSchema `json:"schema"`
			} `json:"parameters"`
		} `json:"paths"`
		Components struct {
			Schemas map[string]specSchema `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(openAPI, &spec); err != nil {
		t.Fatal(err)
	}
	h := handler(true)
	var ops []string
	for path, methods := range spec.Paths {
		for method := range methods {
			ops = append(ops, strings.ToUpper(method)+" "+path)
			query := "?lat=57.19&lon=-3.83"
			if path == "/v1/aurora" {
				query += "&at=2026-10-20T23:00:00Z"
			}
			if method == "post" {
				query = ""
			}
			req := httptest.NewRequest(strings.ToUpper(method), path+query, strings.NewReader(checkBody))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("spec operation %s %s = %d", method, path, rec.Code)
			}
		}
	}
	sort.Strings(ops)
	if got := strings.Join(ops, ","); got != "GET /v1/aurora,GET /v1/light,GET /v1/method,GET /v1/openapi.json,GET /v1/outlook,GET /v1/plan,POST /v1/check" {
		t.Errorf("spec operations = %s", got)
	}

	bounds := func(where string, s specSchema, lo, hi float64) {
		t.Helper()
		if s.Minimum == nil || s.Maximum == nil || *s.Minimum != lo || *s.Maximum != hi {
			t.Errorf("%s = %+v, code %v..%v", where, s, lo, hi)
		}
	}
	defaults := func(where string, s specSchema, want float64) {
		t.Helper()
		if d, ok := s.Default.(float64); !ok || d != want {
			t.Errorf("%s default = %v, code %v", where, s.Default, want)
		}
	}
	c := connector.Coverage
	activities := connector.ActivityWalk + "," + connector.ActivityStargaze
	seen := map[string]bool{}
	for _, p := range spec.Paths["/v1/plan"]["get"].Parameters {
		seen[p.Name] = true
		where := "plan." + p.Name
		switch p.Name {
		case "lat":
			bounds(where, p.Schema, c.MinLat, c.MaxLat)
		case "lon":
			bounds(where, p.Schema, c.MinLon, c.MaxLon)
		case "radius_km":
			bounds(where, p.Schema, 1, connector.MaxRadiusKm)
			defaults(where, p.Schema, connector.DefaultRadiusKm)
		case "limit":
			bounds(where, p.Schema, 1, connector.MaxOptions)
			defaults(where, p.Schema, connector.DefaultOptions)
		case "min_duration_h", "max_duration_h":
			bounds(where, p.Schema, 0.5, connector.MaxDurationH)
		case "min_length_km", "max_length_km":
			bounds(where, p.Schema, 0.5, connector.MaxLengthKm)
		case "max_rain_mm_h":
			bounds(where, p.Schema, 0, connector.MaxRainLimitMM)
		case "max_wind_kmh":
			bounds(where, p.Schema, 0, connector.MaxWindLimitKmh)
		case "min_temp_c":
			bounds(where, p.Schema, connector.MinTempLimitC, connector.MaxTempLimitC)
		case "car_free":
			if p.Schema.Type != "boolean" {
				t.Fatal(p.Schema)
			}
		case "max_ascent_m":
			bounds(where, p.Schema, 1, connector.MaxAscentM)
		case "hill_class":
			if strings.Join(p.Schema.Enum, ",") != "Munro,Munro Top,Corbett,Graham,Donald" {
				t.Fatal(p.Schema)
			}
		case "hill_name":
			if p.Schema.MaxLength == nil || *p.Schema.MaxLength != connector.MaxNameLength {
				t.Fatal(p.Schema)
			}
		case "from":
			if !strings.Contains(p.Description, fmt.Sprintf("up to %d days ahead", connector.MaxDaysAhead)) {
				t.Errorf("%s description %q does not match the code's window", where, p.Description)
			}
		case "to":
			if !strings.Contains(p.Description, fmt.Sprintf("at most %d days", connector.MaxSpanDays)) {
				t.Errorf("%s description %q does not match the code's span", where, p.Description)
			}
		case "activities":
			if p.Schema.Items == nil || strings.Join(p.Schema.Items.Enum, ",") != activities {
				t.Errorf("%s = %+v", where, p.Schema)
			}
		default:
			t.Errorf("spec has unknown plan parameter %s", p.Name)
		}
		if p.Required != (p.Name == "lat" || p.Name == "lon") {
			t.Errorf("%s required = %v", where, p.Required)
		}
	}
	if got := slices.Sorted(maps.Keys(seen)); !slices.Equal(got, planKeys) {
		t.Errorf("the document has the plan parameters %v, and the handler reads %v", got, planKeys)
	}

	schemas := spec.Components.Schemas
	req := schemas["CheckRequest"]
	bounds("CheckRequest.max_rain_mm_h", req.Properties["max_rain_mm_h"], 0, connector.MaxRainLimitMM)
	bounds("CheckRequest.max_wind_kmh", req.Properties["max_wind_kmh"], 0, connector.MaxWindLimitKmh)
	bounds("CheckRequest.min_temp_c", req.Properties["min_temp_c"], connector.MinTempLimitC, connector.MaxTempLimitC)
	items := req.Properties["items"]
	if items.MinItems == nil || *items.MinItems != 1 || items.MaxItems == nil || *items.MaxItems != connector.MaxCheckItems {
		t.Errorf("CheckRequest.items = %+v", items)
	}
	item := schemas["CheckItem"]
	bounds("CheckItem.lat", item.Properties["lat"], c.MinLat, c.MaxLat)
	bounds("CheckItem.lon", item.Properties["lon"], c.MinLon, c.MaxLon)
	if p := item.Properties["walk_name"]; p.MaxLength == nil || *p.MaxLength != connector.MaxNameLength {
		t.Errorf("CheckItem.walk_name = %+v", p)
	}
	if strings.Join(item.Properties["activity"].Enum, ",") != activities || strings.Join(item.Required, ",") != "activity,date" {
		t.Errorf("CheckItem = %+v", item)
	}
	var want []string
	for _, v := range verdict.All {
		want = append(want, string(v))
	}
	if got := strings.Join(schemas["Verdict"].Enum, ","); got != strings.Join(want, ",") {
		t.Errorf("Verdict = %s, code %v", got, want)
	}
}

// The contract requires each field of a car-free answer's access, and its note.
func TestCarFreeAnswerMatchesTheContract(t *testing.T) {
	svc := fixture.Service(true)
	svc.AccessData = func() *walks.AccessSnapshot {
		return &walks.AccessSnapshot{
			Version: walks.AccessVersion, Dates: []string{"2026-10-20"}, Stops: []walks.BusStop{{Name: "Road End", Lat: 57.17, Lon: -3.67}},
			Walks: map[string][]walks.BusLink{"wh-meall-a-bhuachaille": {
				{Days: []int{0}, From: []walks.Boarding{{Leave: "06:30:00"}}, Services: []string{"12"}, Arrive: "07:00:00", Depart: "19:00:00"},
			}},
		}
	}
	h, err := New(svc, meter.New(prometheus.NewRegistry()), slog.New(slog.DiscardHandler), "")
	if err != nil {
		t.Fatal(err)
	}
	rec, _ := get(t, h, "/v1/plan?lat=57.19&lon=-3.83&from=2026-10-20&to=2026-10-20&activities=walk&car_free=true")
	var answer struct {
		Data struct {
			Days []struct {
				Walks []struct{ Access map[string]any }
			}
		}
	}
	var spec struct {
		Components struct {
			Schemas struct {
				Walk struct {
					Properties struct {
						Access struct {
							Required   []string
							Properties map[string]struct{ Const string }
						}
					}
				}
			}
		}
	}
	if err := errors.Join(json.Unmarshal(rec.Body.Bytes(), &answer), json.Unmarshal(openAPI, &spec)); err != nil {
		t.Fatal(err)
	}
	if len(answer.Data.Days) != 1 || len(answer.Data.Days[0].Walks) != 1 {
		t.Fatalf("no car-free walk in %s", rec.Body)
	}
	access, want := answer.Data.Days[0].Walks[0].Access, spec.Components.Schemas.Walk.Properties.Access
	fields := slices.Sorted(maps.Keys(access))
	if slices.Sort(want.Required); !slices.Equal(fields, want.Required) || !slices.Equal(fields, slices.Sorted(maps.Keys(want.Properties))) {
		t.Errorf("access has %v, and the contract has %v and requires %v", fields, slices.Sorted(maps.Keys(want.Properties)), want.Required)
	}
	if note := want.Properties["note"].Const; note == "" || access["note"] != note {
		t.Errorf("note = %v, contract %q", access["note"], note)
	}
}

func TestLightHTTPRoundTripAndCache(t *testing.T) {
	h := handler(true)
	url := "/v1/light?lat=57.3&lon=-3.7&from=2026-10-19&to=2026-10-21"
	rec, body := get(t, h, url)
	if rec.Code != 200 {
		t.Fatal(rec.Code, rec.Body)
	}
	checkMeta(t, "light", body)
	env, err := fixture.Service(true).Light(fixture.LightParams())
	if err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(env)
	got, _ := json.Marshal(body)
	var wantBody map[string]any
	if err := json.Unmarshal(want, &wantBody); err != nil {
		t.Fatal(err)
	}
	want, _ = json.Marshal(wantBody)
	if string(want) != string(got) {
		t.Fatal("REST differs from shared service")
	}
	for _, header := range []string{"Cache-Control", "Cloudflare-CDN-Cache-Control"} {
		plan, _ := get(t, h, "/v1/plan?lat=57.3&lon=-3.7")
		if rec.Header().Get(header) != plan.Header().Get(header) {
			t.Fatal(header, rec.Header())
		}
	}
	if rec.Header().Get("Set-Cookie") != "" || rec.Header().Get("ETag") == "" {
		t.Fatal(rec.Header())
	}
	notModified, _ := get(t, h, url, "If-None-Match", rec.Header().Get("ETag"))
	if notModified.Code != 304 || notModified.Body.Len() != 0 || notModified.Header().Get("Cloudflare-CDN-Cache-Control") != CacheControl.edge {
		t.Fatal(notModified)
	}
	other, _ := get(t, h, strings.Replace(url, "lon=-3.7", "lon=-4.7", 1), "If-None-Match", rec.Header().Get("ETag"))
	if other.Code != 200 || other.Header().Get("ETag") == rec.Header().Get("ETag") {
		t.Fatal("query cache isolation")
	}
	filtered, answer := get(t, h, url+"&kinds=civil,blue", "If-None-Match", rec.Header().Get("ETag"))
	if filtered.Code != 200 || filtered.Header().Get("ETag") == rec.Header().Get("ETag") {
		t.Fatal("filtered cache collision")
	}
	for _, day := range answer["data"].(map[string]any)["days"].([]any) {
		windows := day.(map[string]any)["windows"].([]any)
		if len(windows) != 4 {
			t.Fatal(windows)
		}
		for _, raw := range windows {
			kind := raw.(map[string]any)["kind"]
			if kind != "civil_twilight" && kind != "blue" {
				t.Fatal(kind)
			}
		}
	}
	missing, missingBody := get(t, handler(false), url)
	if missing.Code != 200 || missingBody["data"].(map[string]any)["site"] != nil {
		t.Fatal("astronomy unavailable without snapshot")
	}
	for _, suffix := range []string{"", "?lat=NaN&lon=-3.7", "?lat=57&lon=Inf", "?lat=57&lon=-4&radius_km=101", "?lat=57&lon=-4&lat=58", "?lat=57&lon=-4&from=no", "?lat=57&lon=-4&to=2026-10-26", "?lat=57&lon=-4&extra=1", "?lat=57&lon=-4&kinds=sunset", "?lat=57&lon=-4&kinds=", "?lat=57&lon=-4&kinds=%ZZ"} {
		r, b := get(t, h, "/v1/light"+suffix)
		if r.Code != 400 || b["error"] == nil || r.Header().Get("Cache-Control") != cacheControlError.browser || r.Header().Get("Cloudflare-CDN-Cache-Control") != cacheControlError.edge {
			t.Fatal(suffix, r.Code, r.Header())
		}
	}
	for _, method := range []string{"POST", "DELETE", "OPTIONS"} {
		r := httptest.NewRecorder()
		h.ServeHTTP(r, httptest.NewRequest(method, "/v1/light", nil))
		if r.Code != 405 || r.Header().Get("Allow") != "GET" {
			t.Fatal(method, r.Code, r.Header())
		}
	}
}

// Check the fixture's complete response against the published response shape,
// including nullable events, required metadata, enums and nested references.
func TestLightOpenAPIResponse(t *testing.T) {
	var doc map[string]any
	if err := json.Unmarshal(openAPI, &doc); err != nil {
		t.Fatal(err)
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	var validate func(any, map[string]any, string)
	compact := false
	validate = func(value any, s map[string]any, path string) {
		if alternatives, ok := s["oneOf"].([]any); ok {
			index := 0
			if compact {
				index = 1
			}
			validate(value, alternatives[index].(map[string]any), path)
			return
		}
		if ref, ok := s["$ref"].(string); ok {
			name := strings.TrimPrefix(ref, "#/components/schemas/")
			target, ok := schemas[name].(map[string]any)
			if !ok {
				t.Fatalf("missing ref %s", ref)
			}
			validate(value, target, path)
			return
		}
		if value == nil {
			raw, _ := json.Marshal(s["type"])
			if !strings.Contains(string(raw), "null") {
				t.Errorf("%s unexpected null", path)
			}
			return
		}
		if e, ok := s["enum"].([]any); ok {
			found := false
			for _, v := range e {
				if v == value {
					found = true
				}
			}
			if !found {
				t.Errorf("%s invalid enum %v", path, value)
			}
		}
		switch v := value.(type) {
		case map[string]any:
			if req, ok := s["required"].([]any); ok {
				for _, key := range req {
					if _, ok := v[key.(string)]; !ok {
						t.Errorf("%s missing %v", path, key)
					}
				}
			}
			props, _ := s["properties"].(map[string]any)
			for key, item := range v {
				child, ok := props[key].(map[string]any)
				if !ok {
					t.Errorf("%s undocumented field %s", path, key)
					continue
				}
				validate(item, child, path+"."+key)
			}
		case []any:
			item, ok := s["items"].(map[string]any)
			if !ok {
				t.Fatalf("%s undocumented array", path)
			}
			for _, x := range v {
				validate(x, item, path+"[]")
			}
		case float64:
			if lo, ok := s["minimum"].(float64); ok && v < lo {
				t.Errorf("%s below minimum", path)
			}
			if hi, ok := s["maximum"].(float64); ok && v > hi {
				t.Errorf("%s above maximum", path)
			}
		}
	}
	_, body := get(t, handler(true), "/v1/light?lat=57.3&lon=-3.7")
	validate(body, schemas["LightResponse"].(map[string]any), "response")
	compact = true
	_, body = get(t, handler(true), "/v1/light?lat=57.3&lon=-3.7&compact=true")
	validate(body, schemas["LightResponse"].(map[string]any), "response")
	op := doc["paths"].(map[string]any)["/v1/light"].(map[string]any)["get"].(map[string]any)
	params := op["parameters"].([]any)
	if len(params) != 7 {
		t.Fatal(params)
	}
	for _, raw := range params {
		p := raw.(map[string]any)
		s := p["schema"].(map[string]any)
		switch p["name"] {
		case "lat":
			if s["minimum"] != connector.Coverage.MinLat || s["maximum"] != connector.Coverage.MaxLat || p["required"] != true {
				t.Fatal(p)
			}
		case "lon":
			if s["minimum"] != connector.Coverage.MinLon || s["maximum"] != connector.Coverage.MaxLon || p["required"] != true {
				t.Fatal(p)
			}
		case "radius_km":
			if s["maximum"] != float64(connector.MaxRadiusKm) || s["default"] != float64(connector.DefaultRadiusKm) {
				t.Fatal(p)
			}
		}
	}
}

type warningData struct{ snapshot *warnings.Snapshot }

func (w warningData) Current() *warnings.Snapshot { return w.snapshot }
func TestWarningsNoStoreAcrossTransitionsAndConditionalRequests(t *testing.T) {
	svc := fixture.Service(true)
	now := fixture.Now
	svc.Now = func() time.Time { return now }
	snap := &warnings.Snapshot{Version: 1, CreatedAt: now}
	for _, code := range warnings.Regions {
		snap.Regions = append(snap.Regions, warnings.Region{Code: code, Complete: true, CheckedAt: now, Items: []warnings.Item{}})
	}
	svc.WarningsData = warningData{snap}
	h, e := New(svc, meter.New(prometheus.NewRegistry()), slog.New(slog.NewTextHandler(io.Discard, nil)), "")
	if e != nil {
		t.Fatal(e)
	}
	title := "Yellow warning of wind affecting Grampian"
	item := warnings.Item{Title: title, Description: title + ": Moray valid from 1521 Mon 19 Oct to 1523 Mon 19 Oct", Link: warnings.OfficialURL + "#?date=2026-10-19&id=synthetic"}
	path := "/v1/plan?lat=57.3&lon=-3.7&activities=stargaze&from=2026-10-19&to=2026-10-19"
	for _, step := range []string{"empty", "warning", "expiry", "withdrawn", "stale", "missing"} {
		switch step {
		case "warning":
			snap.Regions[2].Items = []warnings.Item{item}
		case "expiry":
			now = now.Add(3 * time.Minute)
			snap.CreatedAt = now
			for j := range snap.Regions {
				snap.Regions[j].CheckedAt = now
			}
		case "withdrawn":
			snap.Regions[2].Items = []warnings.Item{}
		case "stale":
			now = now.Add(5*time.Minute + time.Nanosecond)
		case "missing":
			svc.WarningsData = warningData{}
		}
		for _, url := range []string{path, "/v1/light?lat=57.3&lon=-3.7&from=2026-10-19&to=2026-10-19"} {
			rec, _ := get(t, h, url, "If-None-Match", "*")
			if rec.Code != 200 || rec.Header().Get("ETag") != "" || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Cloudflare-CDN-Cache-Control") != "no-store" {
				t.Fatal(step, rec.Code, rec.Header())
			}
			if (step == "expiry" || step == "withdrawn") && strings.Contains(rec.Body.String(), item.Description) {
				t.Fatal("obsolete warning words", rec.Body)
			}
		}
	}
	// Invalid queries use the same enabled cache policy and cannot dereference a
	// missing success envelope while handling errors.
	rec, _ := get(t, h, "/v1/plan")
	if rec.Code != 400 || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(rec.Code, rec.Header())
	}
}

func TestOutlookRejectsLightOptions(t *testing.T) {
	for _, option := range []string{"compact=true", "kinds=blue"} {
		rec, _ := get(t, handler(true), "/v1/outlook?lat=57.3&lon=-3.7&"+option)
		if rec.Code != 400 {
			t.Fatalf("outlook %s: status %d", option, rec.Code)
		}
	}
}

func TestOutlookHTTPParity(t *testing.T) {
	h := handler(true)
	url := "/v1/outlook?lat=57.3&lon=-3.7&from=2026-10-19&to=2026-10-21"
	rec, body := get(t, h, url)
	if rec.Code != 200 {
		t.Fatal(rec.Code, rec.Body)
	}
	checkMeta(t, "outlook", body)
	env, err := fixture.Service(true).Outlook(fixture.LightParams())
	if err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(env)
	got, _ := json.Marshal(body)
	var wantBody map[string]any
	if err := json.Unmarshal(want, &wantBody); err != nil {
		t.Fatal(err)
	}
	want, _ = json.Marshal(wantBody)
	if string(want) != string(got) {
		t.Fatal("REST differs from shared service")
	}
}

func TestMethodAvoidsDeploymentStateAndIssueNumbers(t *testing.T) {
	for _, pattern := range []string{`(?i)staged\s+off`, `#[0-9]+`, `(?im)^#{1,6}[ \t]+.*\b(staged|disabled)\b`} {
		if match := regexp.MustCompile(pattern).Find(method); match != nil {
			t.Errorf("method page contains %q", match)
		}
	}
}

func TestCheckSuggestsWalkName(t *testing.T) {
	_, env := postCheck(t, handler(true), `{"items":[{"activity":"walk","date":"2026-10-20","walk_name":"Cairn Gxxxx"}]}`)
	item := env["data"].(map[string]any)["items"].([]any)[0].(map[string]any)
	msg, _ := item["error"].(string)
	if !strings.Contains(msg, "Did you mean: Cairn Gorm") {
		t.Fatal(item)
	}
}
