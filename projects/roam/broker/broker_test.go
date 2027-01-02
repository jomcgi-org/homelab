package broker

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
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
	var seenBody map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenAuth = r.Header.Get("Authorization")
		seenAPIKey = r.Header.Get("x-api-key")
		seenVer = r.Header.Get("anthropic-version")
		_ = json.NewDecoder(r.Body).Decode(&seenBody)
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

	req := httptest.NewRequest(http.MethodPost, "/api/v1/v1/messages", strings.NewReader(`{"model":"anthropic/claude-sonnet-5.5","provider":{"data_collection":"allow","sort":"price"},"messages":[]}`))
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
	prov, _ := seenBody["provider"].(map[string]any)
	if prov["data_collection"] != "deny" || prov["sort"] != "price" {
		t.Fatalf("anthropic provider policy = %+v, want data_collection=deny and sort=price", prov)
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

// actorIssuer is a small Substrate identity provider with one ES384 key.
type actorIssuer struct {
	url    string
	caFile string
	key    *ecdsa.PrivateKey
}

func newActorIssuer(t *testing.T) *actorIssuer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	point, err := key.PublicKey.Bytes() // 0x04, X, Y
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	idp := &actorIssuer{key: key}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{"issuer": idp.url, "jwks_uri": idp.url + "/keys"})
		case "/keys":
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
				"kid": "k1", "kty": "EC", "crv": "P-384", "alg": "ES384", "use": "sig",
				"x": b64(point[1:49]), "y": b64(point[49:]),
			}}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	idp.url = server.URL
	idp.caFile = filepath.Join(t.TempDir(), "ca.pem")
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(idp.caFile, ca, 0o600); err != nil {
		t.Fatal(err)
	}
	return idp
}

// token signs the claims of a live-apps actor with the given changes.
func (i *actorIssuer) token(t *testing.T, changes map[string]any) string {
	t.Helper()
	claims := map[string]any{
		"iss": i.url, "sub": "actor/live-apps/demo", "aud": []string{"roam-broker"},
		"exp": time.Now().Add(time.Minute).Unix(), "nbf": time.Now().Add(-time.Minute).Unix(),
		"actor.ate.dev": map[string]string{"atespace": "live-apps", "actorName": "demo", "actorUID": "uid-1"},
	}
	maps.Copy(claims, changes)
	body, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	signed := b64([]byte(`{"alg":"ES384","kid":"k1","typ":"JWT"}`)) + "." + b64(body)
	digest := sha512.Sum384([]byte(signed))
	r, s, err := ecdsa.Sign(rand.Reader, i.key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	sig := make([]byte, 96)
	r.FillBytes(sig[:48])
	s.FillBytes(sig[48:])
	return signed + "." + b64(sig)
}

func TestActorHandlerAdmitsOnlyMessagesFromAllowedAtespaces(t *testing.T) {
	var seenPath, seenAuth string
	var logs bytes.Buffer
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		seenPath, seenAuth = r.URL.Path, r.Header.Get("Authorization")
		_, _ = io.WriteString(w, `{"id":"msg_1"}`)
	}))
	defer upstream.Close()
	idp := newActorIssuer(t)
	verifier, err := NewActorVerifier(ActorAuth{
		Issuer: idp.url, Audience: "roam-broker", CAFile: idp.caFile, Atespaces: []string{"live-apps"},
	})
	if err != nil {
		t.Fatal(err)
	}
	b, err := New(Config{
		UpstreamBaseURL: upstream.URL + "/api",
		KeyFile:         writeTempKey(t, "or-key"),
		AllowedModels:   []string{"anthropic/claude-sonnet-5.5"},
		MCPUpstreamURL:  upstream.URL + "/mcp",
		MCPTokenFile:    writeTempKey(t, "mesh-token"),
		ActorVerifier:   verifier,
		Logger:          slog.New(slog.NewTextHandler(&logs, nil)),
		ActorAtespaces:  []string{"live-apps"},
	})
	if err != nil {
		t.Fatal(err)
	}

	valid := "Bearer " + idp.token(t, nil)
	other := "Bearer " + idp.token(t, map[string]any{
		"sub":           "actor/factory-v2/demo",
		"actor.ate.dev": map[string]string{"atespace": "factory-v2", "actorName": "demo", "actorUID": "uid-2"},
	})
	const messages = "/api/v1/v1/messages"
	for name, tc := range map[string]struct {
		method, path string
		auth         []string
		origin       []string
		body         string
		want         int
		reason       string // logged for a refused token
	}{
		"valid":                {path: messages, auth: []string{valid}, want: 200},
		"valid, short path":    {path: "/api/v1/messages", auth: []string{valid}, want: 200},
		"unlisted model":       {path: messages, auth: []string{valid}, body: `{"model":"x/y"}`, want: 403},
		"wrong atespace":       {path: messages, auth: []string{other}, want: 403, reason: actorjwt.ReasonAtespace},
		"no token":             {path: messages, want: 401, reason: "missing"},
		"empty token":          {path: messages, auth: []string{"Bearer "}, want: 401, reason: "missing"},
		"another scheme":       {path: messages, auth: []string{"Basic abc"}, want: 401, reason: "missing"},
		"not a JWT":            {path: messages, auth: []string{"Bearer abc"}, want: 401, reason: actorjwt.ReasonMalformed},
		"two tokens":           {path: messages, auth: []string{valid, valid}, want: 401, reason: "missing"},
		"changed signature":    {path: messages, auth: []string{valid[:len(valid)-8] + "AAAAAAAA"}, want: 401, reason: actorjwt.ReasonSignature},
		"another audience":     {path: messages, auth: []string{"Bearer " + idp.token(t, map[string]any{"aud": []string{"session-mesh"}})}, want: 401, reason: actorjwt.ReasonAudience},
		"expired":              {path: messages, auth: []string{"Bearer " + idp.token(t, map[string]any{"exp": time.Now().Add(-time.Hour).Unix()})}, want: 401, reason: actorjwt.ReasonExpired},
		"no actor UID":         {path: messages, auth: []string{"Bearer " + idp.token(t, map[string]any{"actor.ate.dev": map[string]string{"atespace": "live-apps", "actorName": "demo"}})}, want: 401, reason: actorjwt.ReasonActorUID},
		"browser origin":       {path: messages, auth: []string{valid}, origin: []string{"https://a-x.jomcgi.dev"}, want: 403},
		"empty browser origin": {path: messages, auth: []string{valid}, origin: []string{""}, want: 403},
		"mcp":                  {path: "/mcp", auth: []string{valid}, want: 404},
		"chat completions":     {path: "/api/v1/chat/completions", auth: []string{valid}, want: 404},
		"model list":           {method: http.MethodGet, path: "/api/v1/models/user", auth: []string{valid}, want: 404},
		"get messages":         {method: http.MethodGet, path: messages, auth: []string{valid}, want: 404},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.method == "" {
				tc.method = http.MethodPost
			}
			if tc.body == "" {
				tc.body = `{"model":"anthropic/claude-sonnet-5.5","messages":[]}`
			}
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			for _, v := range tc.auth {
				req.Header.Add("Authorization", v)
			}
			for _, v := range tc.origin {
				req.Header.Add("Origin", v)
			}
			calls, seenPath, seenAuth = 0, "", ""
			logs.Reset()
			rec := httptest.NewRecorder()
			b.ActorHandler().ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.want, rec.Body)
			}
			if tc.reason != "" && !strings.Contains(logs.String(), "reason="+tc.reason+"\n") {
				t.Fatalf("log = %q, want reason %q", logs.String(), tc.reason)
			}
			if tc.want != http.StatusOK {
				if calls != 0 {
					t.Fatal("a refused call reached OpenRouter")
				}
				return
			}
			if seenPath != "/api/v1/messages" || seenAuth != "Bearer or-key" {
				t.Fatalf("upstream call: path=%q auth=%q", seenPath, seenAuth)
			}
		})
	}
}

type fakeVerifier struct {
	id  actorjwt.Identity
	err error
}

func (f fakeVerifier) Verify(context.Context, string) (actorjwt.Identity, error) { return f.id, f.err }

func TestActorHandlerChecksTheAtespaceOfTheIdentity(t *testing.T) {
	for name, tc := range map[string]struct {
		verifier ActorVerifier
		want     int
	}{
		"other atespace":   {fakeVerifier{id: actorjwt.Identity{Atespace: "kagent"}}, http.StatusForbidden},
		"no signing keys":  {fakeVerifier{err: &actorjwt.Error{Reason: actorjwt.ReasonKeysUnavailable}}, http.StatusServiceUnavailable},
		"no configuration": {nil, http.StatusUnauthorized},
	} {
		cfg := Config{KeyFile: writeTempKey(t, "or-key"), AllowedModels: []string{"a/b"}, ActorVerifier: tc.verifier}
		if tc.verifier != nil {
			cfg.ActorAtespaces = []string{"live-apps"}
		}
		b, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/messages", strings.NewReader(`{"model":"a/b"}`))
		req.Header.Set("Authorization", "Bearer x")
		rec := httptest.NewRecorder()
		b.ActorHandler().ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: %d, want %d", name, rec.Code, tc.want)
		}
	}
}

func TestActorConfigurationIsComplete(t *testing.T) {
	idp := newActorIssuer(t)
	valid := ActorAuth{Issuer: idp.url, Audience: "roam-broker", CAFile: idp.caFile, Atespaces: []string{"live-apps"}}
	if _, err := NewActorVerifier(valid); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*ActorAuth){
		"no issuer":       func(a *ActorAuth) { a.Issuer = "" },
		"http issuer":     func(a *ActorAuth) { a.Issuer = "http://idp.example" },
		"no audience":     func(a *ActorAuth) { a.Audience = "" },
		"no atespaces":    func(a *ActorAuth) { a.Atespaces = nil },
		"empty atespace":  func(a *ActorAuth) { a.Atespaces = []string{"live-apps", ""} },
		"missing CA file": func(a *ActorAuth) { a.CAFile = "/does/not/exist" },
	} {
		auth := valid
		change(&auth)
		if _, err := NewActorVerifier(auth); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	base := Config{KeyFile: "key", AllowedModels: []string{"a/b"}}
	onlyVerifier, onlyAtespaces := base, base
	onlyVerifier.ActorVerifier = fakeVerifier{}
	onlyAtespaces.ActorAtespaces = []string{"live-apps"}
	for _, cfg := range []Config{onlyVerifier, onlyAtespaces} {
		if _, err := New(cfg); err == nil {
			t.Error("accepted half of the actor configuration")
		}
	}
}

func TestActorMessagesEnforcesNoDataCollectionAndIsolatesSlots(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var seenBody map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.URL.Path == "/api/v1/messages" {
			seenBody = body
			select {
			case <-started:
			default:
				close(started)
				<-release
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1"}`)
	}))
	defer upstream.Close()

	b, err := New(Config{
		UpstreamBaseURL: upstream.URL + "/api",
		KeyFile:         writeTempKey(t, "or-key"),
		AllowedModels:   []string{"anthropic/claude-sonnet-5.6"},
		MaxConcurrent:   1,
		ActorVerifier:   fakeVerifier{id: actorjwt.Identity{Atespace: "live-apps", ActorName: "pulse", ActorUID: "u-1"}},
		ActorAtespaces:  []string{"live-apps"},
	})
	if err != nil {
		t.Fatal(err)
	}

	firstDone := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/v1/messages", strings.NewReader(`{"model":"anthropic/claude-sonnet-5.6","provider":{"data_collection":"allow"},"messages":[]}`))
		req.Header.Set("Authorization", "Bearer tok")
		rec := httptest.NewRecorder()
		b.ActorHandler().ServeHTTP(rec, req)
		firstDone <- rec.Code
	}()

	<-started

	// A second actor request hits the actor slot limit.
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/v1/messages", strings.NewReader(`{"model":"anthropic/claude-sonnet-5.6","messages":[]}`))
	req2.Header.Set("Authorization", "Bearer tok")
	rec2 := httptest.NewRecorder()
	b.ActorHandler().ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusServiceUnavailable {
		t.Fatalf("second actor request = %d, want 503", rec2.Code)
	}

	// Roam's DataHandler keeps its own slot pool and still succeeds.
	roamReq := httptest.NewRequest(http.MethodPost, "/api/v1/chat/completions", strings.NewReader(`{"model":"anthropic/claude-sonnet-5.6","messages":[]}`))
	roamRec := httptest.NewRecorder()
	b.DataHandler().ServeHTTP(roamRec, roamReq)
	if roamRec.Code != http.StatusOK {
		t.Fatalf("data handler while actor slots full = %d, want 200", roamRec.Code)
	}

	close(release)
	if code := <-firstDone; code != http.StatusOK {
		t.Fatalf("first actor request = %d, want 200", code)
	}
	prov, _ := seenBody["provider"].(map[string]any)
	if prov["data_collection"] != "deny" {
		t.Fatalf("actor messages provider policy = %+v, want data_collection=deny", prov)
	}
}

func TestModelOnlyHandler(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Provider struct {
				Collection string `json:"data_collection"`
			} `json:"provider"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Provider.Collection != "deny" || r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("missing inference policy on %s", r.URL.Path)
		}
		_, _ = io.WriteString(w, r.URL.Path)
	}))
	defer upstream.Close()
	b, err := New(Config{
		UpstreamBaseURL: upstream.URL,
		KeyFile:         writeTempKey(t, "test-key"),
		AllowedModels:   []string{"anthropic/claude-sonnet-5.6"},
		MaxConcurrent:   1,
		MCPUpstreamURL:  upstream.URL + "/mcp",
		MCPTokenFile:    writeTempKey(t, "mesh"),
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := b.ModelOnlyHandler()
	for _, tc := range []struct {
		method, path, model, origin string
		status                      int
		want                        string
	}{
		{"POST", "/api/v1/chat/completions", "", "", 200, "/v1/chat/completions"},
		{"POST", "/api/v1/messages", "", "", 200, "/v1/messages"},
		{"POST", "/api/v1/v1/messages", "", "", 200, "/v1/messages"},
		{"POST", "/api/v1/messages", "", "https://home.jomcgi.dev", 403, "origin_forbidden"},
		{"POST", "/api/v1/messages", "unlisted", "", 403, "model_not_allowed"},
		{"GET", "/api/v1/messages", "", "", 404, "not_found"},
		{"GET", "/api/v1/models/user", "", "", 404, "not_found"},
		{"POST", "/mcp", "", "", 404, "not_found"},
		{"GET", "/mcp", "", "", 404, "not_found"},
		{"DELETE", "/mcp", "", "", 404, "not_found"},
		{"GET", "/readyz", "", "", 404, "not_found"},
	} {
		model := tc.model
		if model == "" {
			model = "anthropic/claude-sonnet-5.6"
		}
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{"model":"`+model+`"}`))
		req.Header.Set("Origin", tc.origin)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("%s %s: got %d %s, want %d %q", tc.method, tc.path, w.Code, w.Body, tc.status, tc.want)
		}
	}
	// Filling Roam's slots does not block the isolated model-only listener.
	b.slots <- struct{}{}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/messages", strings.NewReader(`{"model":"anthropic/claude-sonnet-5.6"}`)))
	if w.Code != http.StatusOK {
		t.Errorf("expected isolated concurrency slots, got %d %s", w.Code, w.Body)
	}
	<-b.slots

	b.modelOnlySlots <- struct{}{}
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/messages", nil))
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "broker_busy") {
		t.Errorf("expected model-only concurrency limit, got %d %s", w.Code, w.Body)
	}
}
