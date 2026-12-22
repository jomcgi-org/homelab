package hindsightview

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	homelab = "1501965852042330302"
	other   = "1512814732392927463"
)

func quiet() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

type fakeHindsight struct {
	mu       sync.Mutex
	requests []string
	handler  http.HandlerFunc
}

func newFakeServer(t *testing.T, fn http.HandlerFunc) (*httptest.Server, *fakeHindsight) {
	t.Helper()
	f := &fakeHindsight{handler: fn}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests = append(f.requests, r.Method+" "+r.URL.RequestURI())
		f.mu.Unlock()
		if got := r.Header.Get("Authorization"); got != "Bearer test-secret-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		fn(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, f
}

func newTestClient(baseURL string) *Client {
	return &Client{
		BaseURL: baseURL,
		Key:     func() (string, error) { return "test-secret-key", nil },
		Servers: map[string]string{
			homelab: "homelab",
			other:   "",
		},
	}
}

func doReq(t *testing.T, h http.Handler, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, target, nil))
	return w
}

func assertSecurityHeaders(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	want := map[string]string{
		"Content-Security-Policy":      CSP,
		"X-Content-Type-Options":       "nosniff",
		"Referrer-Policy":              "no-referrer",
		"Cross-Origin-Resource-Policy": "same-origin",
		"X-Frame-Options":              "DENY",
	}
	for k, v := range want {
		if got := w.Header().Get(k); got != v {
			t.Errorf("header %s = %q, want %q", k, got, v)
		}
	}
}

func TestServerAllowlistAndPathIsolation(t *testing.T) {
	srv, fake := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"total_nodes":3,"total_documents":1,"nodes_by_fact_type":{"world":3}}`))
	})
	h := NewHandler(newTestClient(srv.URL), quiet(), Options{})

	// Healthz succeeds without touching Hindsight.
	if w := doReq(t, h, http.MethodGet, "/healthz"); w.Code != http.StatusNoContent {
		t.Fatalf("/healthz status = %d, want 204", w.Code)
	}

	// Bare /{server} redirects to /{server}/.
	w := doReq(t, h, http.MethodGet, "/"+homelab)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/"+homelab+"/" {
		t.Fatalf("redirect status=%d location=%q", w.Code, w.Header().Get("Location"))
	}
	assertSecurityHeaders(t, w)

	// Unlisted server IDs, path traversal, and root return 404 without calling Hindsight.
	for _, p := range []string{
		"/",
		"/999999999999999999/",
		"/999999999999999999/api/stats",
		"/discord-1501965852042330302/api/stats",
		"/../etc/passwd",
		"/" + homelab + "/_static/../server.go",
	} {
		w := doReq(t, h, http.MethodGet, p)
		if w.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", p, w.Code)
		}
		assertSecurityHeaders(t, w)
	}
	if len(fake.requests) != 0 {
		t.Fatalf("Hindsight was called for rejected requests: %v", fake.requests)
	}

	// Allowed server queries strictly its own discord-<server> bank.
	w = doReq(t, h, http.MethodGet, "/"+homelab+"/api/stats")
	if w.Code != http.StatusOK {
		t.Fatalf("stats status = %d, body = %s", w.Code, w.Body.String())
	}
	assertSecurityHeaders(t, w)
	if len(fake.requests) != 1 || fake.requests[0] != "GET /v1/default/banks/discord-"+homelab+"/stats" {
		t.Fatalf("upstream requests = %v", fake.requests)
	}
}

func TestReadOnlyMethodsEnforced(t *testing.T) {
	srv, fake := newFakeServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	h := NewHandler(newTestClient(srv.URL), quiet(), Options{})

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		w := doReq(t, h, method, "/"+homelab+"/api/memories")
		if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: status = %d, want 405", method, w.Code)
		}
		if got := w.Header().Get("Allow"); got != "GET, HEAD" {
			t.Errorf("%s: Allow = %q, want GET, HEAD", method, got)
		}
		assertSecurityHeaders(t, w)
	}
	if len(fake.requests) != 0 {
		t.Fatalf("mutating methods reached Hindsight: %v", fake.requests)
	}
}

func TestIndexAndStaticAssets(t *testing.T) {
	srv, _ := newFakeServer(t, func(w http.ResponseWriter, _ *http.Request) {})
	h := NewHandler(newTestClient(srv.URL), quiet(), Options{})

	w := doReq(t, h, http.MethodGet, "/"+homelab+"/")
	if w.Code != http.StatusOK {
		t.Fatalf("index status = %d", w.Code)
	}
	assertSecurityHeaders(t, w)
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("index Cache-Control = %q, want no-store", cc)
	}
	body := w.Body.String()
	if !strings.Contains(body, `data-server="`+homelab+`"`) {
		t.Errorf("index missing data-server attribute")
	}
	if strings.Contains(body, "<style") || strings.Contains(body, "style=") {
		t.Errorf("index contains inline style violating strict CSP")
	}
	if strings.Contains(body, "<script>") {
		t.Errorf("index contains inline script violating strict CSP")
	}

	for _, asset := range []string{"app.css", "app.js"} {
		aw := doReq(t, h, http.MethodGet, "/"+homelab+"/_static/"+asset)
		if aw.Code != http.StatusOK || aw.Body.Len() == 0 {
			t.Errorf("asset %s: status=%d len=%d", asset, aw.Code, aw.Body.Len())
		}
		assertSecurityHeaders(t, aw)
		if cc := aw.Header().Get("Cache-Control"); cc != "public, max-age=300" {
			t.Errorf("asset %s Cache-Control = %q", asset, cc)
		}
	}
}

func TestEmptyBank404HandledCleanly(t *testing.T) {
	srv, _ := newFakeServer(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "bank not found", http.StatusNotFound)
	})
	h := NewHandler(newTestClient(srv.URL), quiet(), Options{})

	w := doReq(t, h, http.MethodGet, "/"+other+"/api/stats")
	if w.Code != http.StatusOK {
		t.Fatalf("empty stats status = %d, want 200: %s", w.Code, w.Body.String())
	}
	var stats BankStats
	if err := json.Unmarshal(w.Body.Bytes(), &stats); err != nil {
		t.Fatal(err)
	}
	if !stats.Empty || stats.BankID != "discord-"+other || stats.TotalMemories != 0 {
		t.Fatalf("unexpected empty stats: %+v", stats)
	}

	for _, p := range []string{
		"/" + other + "/api/memories",
		"/" + other + "/api/entities",
		"/" + other + "/api/documents",
		"/" + other + "/api/recall?q=hello",
	} {
		w := doReq(t, h, http.MethodGet, p)
		if w.Code != http.StatusOK {
			t.Errorf("%s on empty bank: status = %d, want 200", p, w.Code)
		}
	}
}

func TestMemoriesEntitiesDocumentsNormalization(t *testing.T) {
	srv, fake := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/default/banks/discord-"+homelab+"/memories/list"):
			_, _ = w.Write([]byte(`{
				"items": [
					{
						"id": "m1",
						"content": "<script>alert(1)</script> Service alpha runs Ubuntu 24.04",
						"fact_type": "observation",
						"document_id": "discord:1501965852042330305:remembered:999",
						"tags": ["channel:1501965852042330305", "kind:remembered"],
						"entities": [{"canonical_name": "service-alpha"}],
						"created_at": "2026-12-22T10:00:00Z"
					}
				],
				"total": 1,
				"limit": 50,
				"offset": 0
			}`))
		case strings.HasPrefix(r.URL.Path, "/v1/default/banks/discord-"+homelab+"/entities"):
			_, _ = w.Write([]byte(`{
				"items": [{"id": "e1", "canonical_name": "Bosun", "mention_count": 42, "type": "Agent"}],
				"total": 1
			}`))
		case strings.HasPrefix(r.URL.Path, "/v1/default/banks/discord-"+homelab+"/documents"):
			_, _ = w.Write([]byte(`{
				"items": [{"id": "discord:1501965852042330305:2026-12-22", "memory_unit_count": 7, "tags": ["channel:1501965852042330305"], "updated_at": "2026-12-22T10:00:00Z"}],
				"total": 1
			}`))
		default:
			http.NotFound(w, r)
		}
	})
	h := NewHandler(newTestClient(srv.URL), quiet(), Options{})

	// Invalid type filter rejected with 400.
	if w := doReq(t, h, http.MethodGet, "/"+homelab+"/api/memories?type=bogus"); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid type status = %d, want 400", w.Code)
	}

	// Valid memories query clamps limit and normalizes response.
	w := doReq(t, h, http.MethodGet, "/"+homelab+"/api/memories?type=observation&q=Ubuntu&limit=999")
	if w.Code != http.StatusOK {
		t.Fatalf("memories status = %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "<script>") {
		t.Errorf("JSON output did not escape HTML angle brackets: %s", w.Body.String())
	}
	var mp MemoriesPage
	if err := json.Unmarshal(w.Body.Bytes(), &mp); err != nil {
		t.Fatal(err)
	}
	if len(mp.Items) != 1 {
		t.Fatalf("items len = %d, want 1", len(mp.Items))
	}
	m := mp.Items[0]
	if !m.Remembered || m.ChannelID != "1501965852042330305" || len(m.Entities) != 1 || m.Entities[0] != "service-alpha" {
		t.Fatalf("unexpected normalized memory: %+v", m)
	}
	if !strings.Contains(fake.requests[0], "limit=200") {
		t.Errorf("limit was not clamped to 200: %s", fake.requests[0])
	}

	// Entities normalization.
	ew := doReq(t, h, http.MethodGet, "/"+homelab+"/api/entities")
	if ew.Code != http.StatusOK {
		t.Fatalf("entities status = %d", ew.Code)
	}
	var ep EntitiesPage
	if err := json.Unmarshal(ew.Body.Bytes(), &ep); err != nil {
		t.Fatal(err)
	}
	if len(ep.Items) != 1 || ep.Items[0].Name != "Bosun" || ep.Items[0].MentionCount != 42 {
		t.Fatalf("unexpected entities: %+v", ep)
	}

	// Documents normalization.
	dw := doReq(t, h, http.MethodGet, "/"+homelab+"/api/documents")
	if dw.Code != http.StatusOK {
		t.Fatalf("documents status = %d", dw.Code)
	}
	var dp DocumentsPage
	if err := json.Unmarshal(dw.Body.Bytes(), &dp); err != nil {
		t.Fatal(err)
	}
	if len(dp.Items) != 1 || dp.Items[0].Kind != "Daily log" || dp.Items[0].ChannelID != "1501965852042330305" {
		t.Fatalf("unexpected documents: %+v", dp)
	}
}

func TestRecallRateLimitAndValidation(t *testing.T) {
	srv, _ := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/memories/recall") {
			http.Error(w, "unexpected", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"id":"r1","text":"recalled fact","type":"world","score":0.91}]}`))
	})
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	h := NewHandler(newTestClient(srv.URL), quiet(), Options{
		RecallRPM:   6, // 1 token per 10s
		RecallBurst: 2,
		Now:         func() time.Time { return now },
	})

	// Missing q -> 400 (does not consume rate limit).
	if w := doReq(t, h, http.MethodGet, "/"+homelab+"/api/recall"); w.Code != http.StatusBadRequest {
		t.Fatalf("empty recall status = %d, want 400", w.Code)
	}

	// First 2 requests succeed (burst=2).
	for i := range 2 {
		w := doReq(t, h, http.MethodGet, "/"+homelab+"/api/recall?q=cluster")
		if w.Code != http.StatusOK {
			t.Fatalf("call %d status = %d, want 200", i, w.Code)
		}
	}

	// Third immediate request on same server returns 429 with Retry-After.
	w := doReq(t, h, http.MethodGet, "/"+homelab+"/api/recall?q=cluster")
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Fatalf("3rd call status=%d retry-after=%q, want 429", w.Code, w.Header().Get("Retry-After"))
	}

	// Different server has its own independent bucket.
	if ow := doReq(t, h, http.MethodGet, "/"+other+"/api/recall?q=cluster"); ow.Code != http.StatusOK {
		t.Fatalf("other server status = %d, want 200", ow.Code)
	}

	// After 10 seconds, a token refills on homelab.
	now = now.Add(10 * time.Second)
	if rw := doReq(t, h, http.MethodGet, "/"+homelab+"/api/recall?q=cluster"); rw.Code != http.StatusOK {
		t.Fatalf("post-refill status = %d, want 200", rw.Code)
	}
}

func TestUpstreamErrorHidesInternalDetails(t *testing.T) {
	srv, _ := newFakeServer(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "internal secret trace", http.StatusInternalServerError)
	})
	h := NewHandler(newTestClient(srv.URL), quiet(), Options{})

	w := doReq(t, h, http.MethodGet, "/"+homelab+"/api/memories")
	if w.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", w.Code)
	}
	if strings.Contains(w.Body.String(), "secret") || strings.Contains(w.Body.String(), "127.0.0.1") {
		t.Errorf("upstream error leaked internal details: %s", w.Body.String())
	}
}
