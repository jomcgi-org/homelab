// Exercise the chart's standalone agentgateway against a deliberately
// permissive MCP server. Only the proxy can reject a request in this test.
package mcpproxy_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha512"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
	"k8s.io/client-go/util/cert"

	"github.com/jomcgi/homelab/projects/factory/run"
)

const (
	repoPath        = "/repository/mcp"
	repoAudience    = "factory-observe-repository"
	generalAudience = "factory-observe"
	coder           = "factory-r-homelab"
	argument        = "argument-must-stay-out-of-logs"
)

func runfile(name string) string {
	path := os.Getenv(name)
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), path)
}

type container struct {
	Image string
	Args  []string
	Env   []struct{ Name, Value string }
}

func rendered(t *testing.T) (string, container) {
	t.Helper()
	f, err := os.Open(runfile("PROXY_MANIFEST"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var config string
	var c container
	decoder := yaml.NewDecoder(f)
	for {
		var doc struct {
			Kind     string
			Metadata struct{ Name string }
			Data     map[string]string
			Spec     struct {
				Template struct {
					Spec struct{ Containers []container }
				}
			}
		}
		if err := decoder.Decode(&doc); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if doc.Metadata.Name != "factory-mcp-proxy" {
			continue
		}
		switch doc.Kind {
		case "ConfigMap":
			config = doc.Data["config.yaml"]
		case "Deployment":
			c = doc.Spec.Template.Spec.Containers[0]
		}
	}
	digest, err := os.ReadFile(runfile("AGENTGATEWAY_DIGEST"))
	if err != nil {
		t.Fatal(err)
	}
	if config == "" || c.Image != "cr.agentgateway.dev/agentgateway:v1.7.0@"+strings.TrimSpace(string(digest)) {
		t.Fatalf("missing config or deployment image %q differs from the test image", c.Image)
	}
	return config, c
}

type signingKey struct {
	kid string
	key *ecdsa.PrivateKey
}

func newKey(t *testing.T, kid string) *signingKey {
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &signingKey{kid, key}
}

var encode = base64.RawURLEncoding.EncodeToString

func (k *signingKey) token(t *testing.T, claims map[string]any) string {
	header, _ := json.Marshal(map[string]string{"kid": k.kid, "alg": "ES384", "typ": "JWT"})
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	input := encode(header) + "." + encode(payload)
	digest := sha512.Sum384([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, k.key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	sig := make([]byte, 96)
	r.FillBytes(sig[:48])
	s.FillBytes(sig[48:])
	return input + "." + encode(sig)
}

type issuer struct {
	*httptest.Server
	ca        []byte
	published atomic.Pointer[signingKey]
	fetches   atomic.Int32
}

func newIssuer(t *testing.T) *issuer {
	chain, key, err := cert.GenerateSelfSignedCertKey("127.0.0.1", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair(chain, key)
	if err != nil {
		t.Fatal(err)
	}
	idp := &issuer{}
	_, idp.ca = pem.Decode(chain) // trust only the CA, not the serving certificate
	mux := http.NewServeMux()
	mux.HandleFunc("GET /openid/v1/jwks", func(w http.ResponseWriter, _ *http.Request) {
		idp.fetches.Add(1)
		keys := []map[string]string{}
		if k := idp.published.Load(); k != nil {
			keys = append(keys, map[string]string{
				"kid": k.kid, "kty": "EC", "crv": "P-384", "alg": "ES384", "use": "sig",
				"x": encode(k.key.X.FillBytes(make([]byte, 48))), "y": encode(k.key.Y.FillBytes(make([]byte, 48))),
			})
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"keys": keys})
	})
	idp.Server = httptest.NewUnstartedServer(mux)
	idp.TLS = &tls.Config{Certificates: []tls.Certificate{pair}}
	idp.StartTLS()
	t.Cleanup(idp.Close)
	return idp
}

func (i *issuer) claims(space, audience string) map[string]any {
	now := time.Now()
	return map[string]any{
		"iss": i.URL, "aud": []string{audience}, "sub": "actor/" + space + "/session-test",
		"iat": now.Unix(), "nbf": now.Add(-time.Minute).Unix(), "exp": now.Add(15 * time.Minute).Unix(),
		"actor.ate.dev": map[string]string{"atespace": space, "actorName": "session-test"},
	}
}

// The stub advertises even the tools that a real observe would hide. Record
// before responding so a proxy error after forwarding cannot pass a denial test.
type upstream struct {
	requests, calls     atomic.Int32
	wantToken, wantPath atomic.Value
}

var advertised = []string{"alerts", "ci_log", "factory_schema", "factory_sql", "k8s_get", "logs", "metrics", "rollout_status", "triage", "trace", "traces", "k8s_audit", "future_tool"}

func (u *upstream) serve(t *testing.T) string {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.requests.Add(1)
		if r.URL.Path != u.wantPath.Load() || len(r.Header.Values("Authorization")) != 1 ||
			r.Header.Get("Authorization") != u.wantToken.Load() {
			t.Error("upstream did not receive the original path and actor JWT")
		}
		if r.Method == http.MethodGet {
			w.Header().Set("Allow", "POST")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			ID     json.RawMessage
			Method string
			Params struct {
				Name, ProtocolVersion string
				Arguments             map[string]any
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		var result any
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": req.Params.ProtocolVersion,
				"capabilities": map[string]any{"tools": map[string]any{}},
				"serverInfo":   map[string]string{"name": "factory-observe", "version": "1"}}
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
			return
		case "tools/list":
			schema := map[string]any{
				"type":       "object",
				"properties": map[string]any{"query": map[string]string{"type": "string"}},
			}
			var tools []map[string]any
			for _, name := range advertised {
				tools = append(tools, map[string]any{"name": name, "description": name, "inputSchema": schema})
			}
			result = map[string]any{"tools": tools}
		case "tools/call":
			u.calls.Add(1)
			if req.Params.Arguments["query"] != argument {
				t.Error("tool argument did not reach observe")
			}
			result = map[string]any{"content": []map[string]string{{"type": "text", "text": "called-" + req.Params.Name}}}
		default:
			t.Errorf("unexpected MCP method %q", req.Method)
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}))
	t.Cleanup(s.Close)
	return s.Listener.Addr().String()
}

func start(t *testing.T, idp *issuer, u *upstream) string {
	t.Helper()
	config, container := rendered(t)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().(*net.TCPAddr)
	listener.Close()
	dir := t.TempDir()
	ca := filepath.Join(dir, "trust-bundle.pem")
	path := filepath.Join(dir, "config.yaml")
	// Only local addresses and mounted paths differ from the Helm render.
	config = strings.NewReplacer(
		"port: 8080", fmt.Sprintf("port: %d", addr.Port),
		"https://issuer.example.test", idp.URL,
		"factory-observe.factory-discord.svc.example.test:8080", u.serve(t),
	).Replace(config)
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ca, idp.ca, 0600); err != nil {
		t.Fatal(err)
	}
	args := container.Args
	for i, arg := range args {
		if arg == "/etc/agentgateway/config.yaml" {
			args[i] = path
		}
	}
	cmd := exec.Command(runfile("AGENTGATEWAY"), args...)
	cmd.Dir = dir
	cmd.Env = os.Environ()
	for _, env := range container.Env {
		cmd.Env = append(cmd.Env, env.Name+"="+strings.ReplaceAll(env.Value, "/run/substrate-servicedns/trust-bundle.pem", ca))
	}
	var logs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &logs, &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		cmd.Process.Kill()
		<-done
		if strings.Contains(logs.String(), "eyJ") || strings.Contains(logs.String(), argument) {
			t.Error("agentgateway logged a JWT or tool argument")
		} else if t.Failed() {
			t.Log(logs.String())
		}
	})
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		select {
		case <-done:
			t.Fatal("agentgateway exited during startup")
		default:
		}
		conn, err := net.DialTimeout("tcp", addr.String(), time.Second)
		if err != nil {
			continue
		}
		conn.Close()
		if idp.published.Load() != nil {
			probe := &http.Client{Timeout: time.Second}
			resp, err := probe.Get("http://127.0.0.1:15021/healthz/ready")
			if err != nil {
				continue
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				continue
			}
		}
		return "http://" + addr.String()
	}
	t.Fatal("agentgateway did not become ready")
	return ""
}

const initialize = `{"jsonrpc":"2.0","method":"initialize","id":1,"params":{"protocolVersion":"2025-06-18","clientInfo":{"name":"test","version":"1"},"capabilities":{}}}`

func initializeStatus(t *testing.T, endpoint, token string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, strings.NewReader(initialize))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := run.NewMCPClient(5 * time.Second).Client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.Header.Get("Mcp-Session-Id") != "" {
		t.Fatal("stateless initialize returned a session")
	}
	return resp.StatusCode
}

func TestNoIssuerKeys(t *testing.T) {
	idp := newIssuer(t)
	u := &upstream{}
	base := start(t, idp, u)
	token := newKey(t, "unpublished").token(t, idp.claims(coder, repoAudience))
	for _, path := range []string{repoPath, "/mcp"} {
		if path == "/mcp" {
			token = newKey(t, "other").token(t, idp.claims(coder+"-planner", generalAudience))
		}
		if status := initializeStatus(t, base+path, token); status < 400 {
			t.Errorf("%s admitted a caller without keys: %d", path, status)
		}
	}
	if u.requests.Load() != 0 || idp.fetches.Load() == 0 {
		t.Fatal("expected a verified TLS key fetch and no request to observe")
	}
}

func TestMCPProxy(t *testing.T) {
	idp := newIssuer(t)
	key := newKey(t, "first")
	idp.published.Store(key)
	u := &upstream{}
	base := start(t, idp, u)
	client := run.NewMCPClient(10 * time.Second)
	reads := []string{"alerts", "k8s_get", "logs", "metrics", "rollout_status"}
	sql := []string{"factory_schema", "factory_sql"}
	for _, tc := range []struct {
		space, path, audience string
		allowed               []string
	}{
		{coder, repoPath, repoAudience, slices.Concat(reads, []string{"ci_log"})},
		{coder + "-review", repoPath, repoAudience, reads},
		{coder + "-planner", "/mcp", generalAudience, sql},
		{"discord-1501965852042330302", "/mcp", generalAudience, slices.Concat(reads, sql, []string{"ci_log", "triage"})},
	} {
		t.Run(tc.space, func(t *testing.T) {
			token := key.token(t, idp.claims(tc.space, tc.audience))
			u.wantToken.Store("Bearer " + token)
			u.wantPath.Store(tc.path)
			// Empty client allowlist: the proxy must do all the filtering.
			ep := run.Endpoint{URL: base + tc.path, Auth: run.AuthForwardBearer}
			if status := initializeStatus(t, ep.URL, token); status != 200 {
				t.Fatalf("initialize: HTTP %d", status)
			}
			tools, err := client.ListTools(t.Context(), ep, token)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, tool := range tools {
				got = append(got, tool.Name)
			}
			slices.Sort(got)
			slices.Sort(tc.allowed)
			if !slices.Equal(got, tc.allowed) {
				t.Fatalf("tools/list: %v, want %v", got, tc.allowed)
			}
			args, _ := json.Marshal(map[string]string{"query": argument})
			for _, tool := range append(slices.Clone(advertised), "unknown") {
				before := u.calls.Load()
				result, err := client.CallTool(t.Context(), ep, token, tool, args)
				if !slices.Contains(tc.allowed, tool) {
					if u.calls.Load() != before || (err == nil && !result.IsError) {
						t.Errorf("tools/call %s was not blocked before observe", tool)
					}
					continue
				}
				if err != nil || result.IsError || len(result.Content) != 1 || result.Content[0].Text != "called-"+tool || u.calls.Load() != before+1 {
					t.Errorf("tools/call %s did not reach observe exactly once: %v", tool, err)
				}
			}
			if tc.space == coder {
				runSDK(t, base, token)
			}
		})
	}

	t.Run("admission", func(t *testing.T) {
		before := u.requests.Load()
		claims := idp.claims(coder, repoAudience)
		valid := key.token(t, claims)
		for _, path := range []string{"/tool-guidance/mcp", "/mcp/", "/repository/mcp/extra"} {
			if status := initializeStatus(t, base+path, valid); status != 404 {
				t.Errorf("%s: HTTP %d, want 404", path, status)
			}
		}
		bad := map[string]string{
			"missing":     "",
			"signature":   newKey(t, key.kid).token(t, claims),
			"unlisted":    key.token(t, idp.claims("factory-intsec", repoAudience)),
			"wrong route": key.token(t, idp.claims(coder+"-planner", repoAudience)),
		}
		for _, field := range []string{"actor.ate.dev", "sub", "exp"} {
			c := idp.claims(coder, repoAudience)
			delete(c, field)
			bad["absent "+field] = key.token(t, c)
		}
		for name, patch := range map[string]map[string]any{
			"expired":      {"exp": time.Now().Add(-time.Hour).Unix()},
			"issuer":       {"iss": "https://wrong.example"},
			"audience":     {"aud": []string{generalAudience}},
			"worker":       {"worker-for-actor.ate.dev": map[string]string{}},
			"worker null":  {"worker-for-actor.ate.dev": nil},
			"subject":      {"sub": "actor/" + coder + "/other"},
			"null actor":   {"actor.ate.dev": nil},
			"missing name": {"actor.ate.dev": map[string]string{"atespace": coder}},
			"empty name":   {"actor.ate.dev": map[string]string{"atespace": coder, "actorName": ""}, "sub": "actor/" + coder + "/"},
		} {
			c := idp.claims(coder, repoAudience)
			for field, value := range patch {
				c[field] = value
			}
			bad[name] = key.token(t, c)
		}
		for name, token := range bad {
			if status := initializeStatus(t, base+repoPath, token); status != 401 && status != 403 {
				t.Errorf("%s: HTTP %d, want 401 or 403", name, status)
			}
		}
		wrongAudience := key.token(t, idp.claims(coder+"-planner", repoAudience))
		if status := initializeStatus(t, base+"/mcp", wrongAudience); status != 401 && status != 403 {
			t.Errorf("repository audience on /mcp: HTTP %d", status)
		}
		if u.requests.Load() != before {
			t.Fatal("rejected caller reached observe")
		}
	})

	if t.Failed() {
		return // Only probe rotation after the original key worked.
	}
	t.Run("key rotation", func(t *testing.T) {
		next := newKey(t, "second")
		token := next.token(t, idp.claims(coder, repoAudience))
		u.wantToken.Store("Bearer " + token)
		u.wantPath.Store(repoPath)
		before := idp.fetches.Load()
		idp.published.Store(next)
		started := time.Now()
		ep := run.Endpoint{URL: base + repoPath, Auth: run.AuthForwardBearer}
		for time.Since(started) < 6*time.Minute {
			if tools, err := client.ListTools(t.Context(), ep, token); err == nil && len(tools) == 6 {
				if idp.fetches.Load() == before {
					t.Fatal("new key accepted without a new JWKS fetch")
				}
				t.Logf("new kid accepted after %s without a restart", time.Since(started))
				return
			}
			time.Sleep(time.Second)
		}
		t.Fatal("no JWKS refresh after rotation")
	})
}

// Use the actual worker.mjs SDK. Stand in for atenet-egress only at the
// HTTP boundary, replacing the placeholder on each request including GET.
func runSDK(t *testing.T, base, token string) {
	t.Helper()
	target, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	egress := httputil.NewSingleHostReverseProxy(target)
	var getStatus atomic.Int32
	egress.ModifyResponse = func(r *http.Response) error {
		if r.Header.Get("Mcp-Session-Id") != "" {
			t.Error("SDK received a session ID")
		}
		if r.Request.Method == http.MethodGet {
			getStatus.Store(int32(r.StatusCode))
		}
		return nil
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+token)
		egress.ServeHTTP(w, r)
	}))
	defer s.Close()
	payload, err := json.Marshal(run.RunPayload{
		Endpoints: []run.RunEndpoint{{URL: s.URL + repoPath}},
		Script:    fmt.Sprintf(`const r=await codemode.metrics({query:%q}); print(r.content[0].text);`, argument),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, runfile("RUNNER_BIN"))
	cmd.Dir = filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"))
	cmd.Env = append(os.Environ(), "BAZEL_BINDIR=.")
	cmd.Stdin = bytes.NewReader(payload)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(out)) != "called-metrics" || getStatus.Load() != 405 {
		t.Fatalf("code-runner: %v, output %q, GET status %d", err, out, getStatus.Load())
	}
}
