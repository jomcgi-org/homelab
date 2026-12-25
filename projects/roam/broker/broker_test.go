package broker

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTempKey(t *testing.T, value string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "api-key")
	if err := os.WriteFile(p, []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestProbesReflectKeyReadiness(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "api-key")
	b, err := New(Config{
		KeyFile:       keyPath,
		AllowedModels: []string{"anthropic/claude-sonnet-5.5"},
	})
	if err != nil {
		t.Fatal(err)
	}
	probe := b.ProbeHandler()

	rec := httptest.NewRecorder()
	probe.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/healthz = %d, want 200", rec.Code)
	}

	rec = httptest.NewRecorder()
	probe.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("/readyz without key = %d, want 503", rec.Code)
	}

	if err := os.WriteFile(keyPath, []byte("or-test-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	probe.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/readyz with key = %d, want 200", rec.Code)
	}
}

func TestModelsUserFiltersToAllowlist(t *testing.T) {
	var gotAuth string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/models/user" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"id":"anthropic/claude-sonnet-5.5","context_length":1000000},{"id":"evil/unlisted-model"}]}`)
	}))
	defer upstream.Close()

	b, err := New(Config{
		UpstreamBaseURL: upstream.URL + "/api",
		KeyFile:         writeTempKey(t, "real-or-key"),
		AllowedModels:   []string{"anthropic/claude-sonnet-5.5", "openai/gpt-5.4"},
	})
	if err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	b.DataHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/models/user", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if gotAuth != "Bearer real-or-key" {
		t.Fatalf("upstream auth = %q, want Bearer real-or-key", gotAuth)
	}
	var body struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Data) != 1 || body.Data[0].ID != "anthropic/claude-sonnet-5.5" {
		t.Fatalf("filtered models = %+v, want only anthropic/claude-sonnet-5.5", body.Data)
	}
}

func TestChatCompletionsEnforcesPolicyAndInjectsKey(t *testing.T) {
	var seenPath, seenAuth string
	var seenBody map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seenBody)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: {\"ok\":true}\n\n")
	}))
	defer upstream.Close()

	b, err := New(Config{
		UpstreamBaseURL: upstream.URL + "/api",
		KeyFile:         writeTempKey(t, "secret-openrouter-key"),
		AllowedModels:   []string{"openai/gpt-5.4"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Browser Origin is rejected.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/chat/completions", strings.NewReader(`{"model":"openai/gpt-5.4"}`))
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	b.DataHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("Origin request = %d, want 403", rec.Code)
	}

	// Unlisted model is rejected.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/chat/completions", strings.NewReader(`{"model":"unlisted/model"}`))
	rec = httptest.NewRecorder()
	b.DataHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("unlisted model = %d, want 403", rec.Code)
	}

	// Duplicate model key smuggling is rejected.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/chat/completions", strings.NewReader(`{"model":"openai/gpt-5.4","model":"unlisted/model"}`))
	rec = httptest.NewRecorder()
	b.DataHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("duplicate model key = %d, want 400", rec.Code)
	}

	// Valid request overwrites caller auth and enforces provider.data_collection = deny.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/chat/completions", strings.NewReader(`{"model":"openai/gpt-5.4","provider":{"data_collection":"allow","sort":"throughput"}}`))
	req.Header.Set("Authorization", "Bearer spoofed")
	rec = httptest.NewRecorder()
	b.DataHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid chat completion = %d, want 200", rec.Code)
	}
	if seenPath != "/api/v1/chat/completions" {
		t.Fatalf("upstream path = %q", seenPath)
	}
	if seenAuth != "Bearer secret-openrouter-key" {
		t.Fatalf("upstream auth = %q", seenAuth)
	}
	prov, _ := seenBody["provider"].(map[string]any)
	if prov["data_collection"] != "deny" || prov["sort"] != "throughput" {
		t.Fatalf("provider policy = %+v, want data_collection=deny and sort=throughput", prov)
	}
}

func TestAnthropicMessagesNormalizesDoubleV1Path(t *testing.T) {
	var seenPath, seenAuth, seenAPIKey, seenVer string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenAuth = r.Header.Get("Authorization")
		seenAPIKey = r.Header.Get("x-api-key")
		seenVer = r.Header.Get("anthropic-version")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1"}`)
	}))
	defer upstream.Close()

	b, err := New(Config{
		UpstreamBaseURL: upstream.URL + "/api",
		KeyFile:         writeTempKey(t, "secret-anthropic-via-or"),
		AllowedModels:   []string{"anthropic/claude-sonnet-5.5"},
	})
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/v1/messages", strings.NewReader(`{"model":"anthropic/claude-sonnet-5.5","messages":[]}`))
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("x-api-key", "cluster-broker")
	rec := httptest.NewRecorder()
	b.DataHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("anthropic messages = %d, want 200", rec.Code)
	}
	if seenPath != "/api/v1/messages" {
		t.Fatalf("upstream path = %q, want /api/v1/messages", seenPath)
	}
	if seenAuth != "Bearer secret-anthropic-via-or" || seenAPIKey != "secret-anthropic-via-or" {
		t.Fatalf("auth headers not replaced: auth=%q x-api-key=%q", seenAuth, seenAPIKey)
	}
	if seenVer != "2023-06-01" {
		t.Fatalf("anthropic-version = %q, want 2023-06-01", seenVer)
	}
}

func TestMCPProxyInjectsProjectedTokenAndStripsCallerAuth(t *testing.T) {
	var seenAuth, seenMeshAuth, seenProto, seenBody string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		seenAuth = r.Header.Get("Authorization")
		seenMeshAuth = r.Header.Get("X-Mesh-Authorization")
		seenProto = r.Header.Get("MCP-Protocol-Version")
		raw, _ := io.ReadAll(r.Body)
		seenBody = string(raw)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "mesh-sess-1")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25"}}`)
	}))
	defer upstream.Close()

	tokenPath := writeTempKey(t, "projected-sa-jwt-v1")
	b, err := New(Config{
		KeyFile:        writeTempKey(t, "or-key"),
		AllowedModels:  []string{"anthropic/claude-sonnet-5.5"},
		MCPUpstreamURL: upstream.URL + "/mcp",
		MCPTokenFile:   tokenPath,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Browser Origin is still rejected on /mcp.
	originReq := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	originReq.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	b.DataHandler().ServeHTTP(rec, originReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("Origin /mcp = %d, want 403", rec.Code)
	}

	// GET and DELETE /mcp answer 405 with Allow: POST for stateless Streamable HTTP clients.
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		rec = httptest.NewRecorder()
		b.DataHandler().ServeHTTP(rec, httptest.NewRequest(method, "/mcp", nil))
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
			t.Fatalf("%s /mcp = %d (Allow=%q), want 405 (Allow=POST)", method, rec.Code, rec.Header().Get("Allow"))
		}
	}

	// Valid MCP call sends X-Mesh-Authorization, strips caller Authorization, and preserves MCP headers.
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
	req.Header.Set("Authorization", "Bearer spoofed.jwt.value")
	req.Header.Set("X-Mesh-Authorization", "Bearer spoofed")
	req.Header.Set("MCP-Protocol-Version", "2025-11-25")
	rec = httptest.NewRecorder()
	b.DataHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /mcp = %d, want 200", rec.Code)
	}
	if seenAuth != "" {
		t.Fatalf("upstream Authorization = %q, want empty", seenAuth)
	}
	if seenMeshAuth != "Bearer projected-sa-jwt-v1" {
		t.Fatalf("upstream X-Mesh-Authorization = %q, want Bearer projected-sa-jwt-v1", seenMeshAuth)
	}
	if seenProto != "2025-11-25" || !strings.Contains(seenBody, `"initialize"`) {
		t.Fatalf("unexpected upstream request: proto=%q body=%q", seenProto, seenBody)
	}
	if rec.Header().Get("Mcp-Session-Id") != "mesh-sess-1" {
		t.Fatalf("Mcp-Session-Id = %q, want mesh-sess-1", rec.Header().Get("Mcp-Session-Id"))
	}

	// Token rotation on disk is picked up on the next request without restart.
	if err := os.WriteFile(tokenPath, []byte("projected-sa-jwt-v2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	b.DataHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)))
	if rec.Code != http.StatusOK || seenMeshAuth != "Bearer projected-sa-jwt-v2" {
		t.Fatalf("rotated token failed: code=%d meshAuth=%q", rec.Code, seenMeshAuth)
	}
}
