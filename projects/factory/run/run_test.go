package run

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
)

// --- JWT test harness (real ES384 keys + JWKS discovery via actorjwt.Verifier) ---

type jwtIssuer struct {
	key    *ecdsa.PrivateKey
	kid    string
	server *httptest.Server
	now    time.Time
}

func newJWTIssuer(t *testing.T) *jwtIssuer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("generate P-384 key: %v", err)
	}
	iss := &jwtIssuer{
		key: key,
		kid: "test-es384-1",
		now: time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer":   iss.server.URL,
			"jwks_uri": iss.server.URL + "/jwks.json",
		})
	})
	mux.HandleFunc("/jwks.json", func(w http.ResponseWriter, _ *http.Request) {
		size := (elliptic.P384().Params().BitSize + 7) / 8
		x := make([]byte, size)
		y := make([]byte, size)
		key.X.FillBytes(x)
		key.Y.FillBytes(y)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{{
				"kty": "EC",
				"kid": iss.kid,
				"use": "sig",
				"alg": "ES384",
				"crv": "P-384",
				"x":   base64.RawURLEncoding.EncodeToString(x),
				"y":   base64.RawURLEncoding.EncodeToString(y),
			}},
		})
	})
	iss.server = httptest.NewTLSServer(mux)
	t.Cleanup(iss.server.Close)
	return iss
}

func (j *jwtIssuer) verifier(t *testing.T, audience string, allowedAtespaces []string) *actorjwt.Verifier {
	t.Helper()
	v, err := actorjwt.New(actorjwt.Options{
		Issuer:           j.server.URL,
		Audience:         audience,
		HTTPClient:       j.server.Client(),
		AllowedAtespaces: allowedAtespaces,
		Now:              func() time.Time { return j.now },
	})
	if err != nil {
		t.Fatalf("actorjwt.New: %v", err)
	}
	if err := v.Refresh(context.Background()); err != nil {
		t.Fatalf("verifier.Refresh: %v", err)
	}
	return v
}

func (j *jwtIssuer) sign(t *testing.T, payload map[string]any) string {
	t.Helper()
	hdrBytes, _ := json.Marshal(map[string]string{"alg": "ES384", "kid": j.kid, "typ": "JWT"})
	payBytes, _ := json.Marshal(payload)
	input := base64.RawURLEncoding.EncodeToString(hdrBytes) + "." + base64.RawURLEncoding.EncodeToString(payBytes)
	digest := sha512.Sum384([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, j.key, digest[:])
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}
	size := (elliptic.P384().Params().BitSize + 7) / 8
	sig := make([]byte, 2*size)
	r.FillBytes(sig[:size])
	s.FillBytes(sig[size:])
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func (j *jwtIssuer) actorToken(t *testing.T, atespace, actorName, audience string) string {
	return j.sign(t, map[string]any{
		"iss": j.server.URL,
		"sub": "actor/" + atespace + "/" + actorName,
		"aud": []string{audience},
		"exp": float64(j.now.Add(10 * time.Minute).Unix()),
		"nbf": float64(j.now.Add(-5 * time.Minute).Unix()),
		"actor.ate.dev": map[string]string{
			"atespace":  atespace,
			"actorName": actorName,
			"actorUID":  "uid-" + actorName,
		},
	})
}

func (j *jwtIssuer) workerForActorToken(t *testing.T, atespace, actorName, audience string) string {
	return j.sign(t, map[string]any{
		"iss": j.server.URL,
		"sub": "actor/" + atespace + "/" + actorName,
		"aud": []string{audience},
		"exp": float64(j.now.Add(10 * time.Minute).Unix()),
		"nbf": float64(j.now.Add(-5 * time.Minute).Unix()),
		"actor.ate.dev": map[string]string{
			"atespace":  atespace,
			"actorName": actorName,
			"actorUID":  "uid-" + actorName,
		},
		"worker-for-actor.ate.dev": map[string]string{
			"worker": "worker-1",
		},
	})
}

// --- Fake upstream MCP servers ---

type fakeMCPServer struct {
	mu          sync.Mutex
	tools       []ToolDescriptor
	calls       []string
	lastArgs    map[string]any
	useSSE      bool
	sessionID   string
	callHandler func(name string, args map[string]any) any
	server      *httptest.Server
}

func newFakeMCPServer(t *testing.T, tools []ToolDescriptor, useSSE bool, callHandler func(name string, args map[string]any) any) *fakeMCPServer {
	t.Helper()
	f := &fakeMCPServer{
		tools:       tools,
		useSSE:      useSSE,
		sessionID:   "sess-123",
		callHandler: callHandler,
	}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		_ = json.Unmarshal(body, &req)
		if req.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		reply := func(result any) {
			env := map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result}
			b, _ := json.Marshal(env)
			if f.useSSE {
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Mcp-Session-Id", f.sessionID)
				_, _ = w.Write([]byte("event: message\ndata: " + string(b) + "\n\n"))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(b)
		}
		switch req.Method {
		case "initialize":
			reply(map[string]any{
				"protocolVersion": "2025-06-18",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]string{"name": "fake-mcp", "version": "1"},
			})
		case "tools/list":
			reply(map[string]any{"tools": f.tools})
		case "tools/call":
			var p struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			_ = json.Unmarshal(req.Params, &p)
			f.mu.Lock()
			f.calls = append(f.calls, p.Name)
			f.lastArgs = p.Arguments
			f.mu.Unlock()
			if f.callHandler != nil {
				reply(f.callHandler(p.Name, p.Arguments))
				return
			}
			reply(map[string]any{
				"content": []map[string]any{{"type": "text", "text": "result:" + p.Name}},
				"isError": false,
			})
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeMCPServer) calledTools() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// --- Fake gRPC ateapi.ControlServer ---

type fakeControlServer struct {
	ateapi.UnimplementedControlServer
	mu        sync.Mutex
	creates   []*ateapi.CreateActorRequest
	createMD  []metadata.MD
	resumes   []string
	deletes   []string
	createErr error
	resumeErr error
	deleteErr error
	// loseCreateReply records the actor, then holds the reply until the
	// client gives up.
	loseCreateReply bool
}

func (s *fakeControlServer) CreateActor(ctx context.Context, req *ateapi.CreateActorRequest) (*ateapi.Actor, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	s.mu.Lock()
	s.creates = append(s.creates, req)
	s.createMD = append(s.createMD, md)
	s.mu.Unlock()
	if s.loseCreateReply {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if s.createErr != nil {
		return nil, s.createErr
	}
	return req.GetActor(), nil
}

func (s *fakeControlServer) ResumeActor(_ context.Context, req *ateapi.ResumeActorRequest) (*ateapi.ResumeActorResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resumes = append(s.resumes, req.GetActor().GetName())
	if s.resumeErr != nil {
		return nil, s.resumeErr
	}
	return &ateapi.ResumeActorResponse{
		Actor:   &ateapi.Actor{Metadata: &ateapi.ResourceMetadata{Atespace: req.GetActor().GetAtespace(), Name: req.GetActor().GetName()}},
		Resumed: true,
	}, nil
}

func (s *fakeControlServer) DeleteActor(_ context.Context, req *ateapi.DeleteActorRequest) (*ateapi.Actor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deletes = append(s.deletes, req.GetActor().GetName())
	if s.deleteErr != nil {
		return nil, s.deleteErr
	}
	return &ateapi.Actor{}, nil
}

func startFakeATEAPI(t *testing.T, srv ateapi.ControlServer) *GRPCActorAPI {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	gs := grpc.NewServer()
	ateapi.RegisterControlServer(gs, srv)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)

	conn, err := grpc.NewClient(lis.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithChainUnaryInterceptor(previewInterceptor),
	)
	if err != nil {
		t.Fatalf("grpc.NewClient: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return NewGRPCActorAPI(conn, "code-runner", "code-runner")
}

// --- Fake Router ---

type fakeRouter struct {
	mu      sync.Mutex
	targets []string
	payload []RunPayload
	fn      func(ctx context.Context, target string, payload RunPayload) (string, error)
}

func (r *fakeRouter) Run(ctx context.Context, target string, payload RunPayload) (string, error) {
	r.mu.Lock()
	r.targets = append(r.targets, target)
	r.payload = append(r.payload, payload)
	fn := r.fn
	r.mu.Unlock()
	if fn != nil {
		return fn(ctx, target, payload)
	}
	return "default-output\n", nil
}

// --- Helper for sending MCP JSON-RPC calls ---

func postMCP(t *testing.T, h http.Handler, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal rpc: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(raw))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeToolResult(t *testing.T, rec *httptest.ResponseRecorder) (string, bool) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var env struct {
		Result struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
		Error *rpcError `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode response: %v (%s)", err, rec.Body.String())
	}
	if env.Error != nil {
		t.Fatalf("unexpected rpc error: %+v", env.Error)
	}
	var text string
	if len(env.Result.Content) > 0 {
		text = env.Result.Content[0].Text
	}
	return text, env.Result.IsError
}

// --- Tests ---

func TestFindToolsScopingAndStubs(t *testing.T) {
	iss := newJWTIssuer(t)
	observeMCP := newFakeMCPServer(t, []ToolDescriptor{
		{
			Name:        "metrics",
			Description: "Run one PromQL query on Prometheus.",
			InputSchema: RawJSON(`{"type":"object","properties":{"query":{"type":"string"},"range":{"type":"string"}},"required":["query"]}`),
		},
		{
			Name:        "alerts",
			Description: "List firing alerts.",
			InputSchema: RawJSON(`{"type":"object","properties":{"state":{"type":"string","enum":["firing","pending"]}}}`),
		},
		{
			Name:        "ci_log",
			Description: "Read BuildBuddy CI invocation log.",
			InputSchema: RawJSON(`{"type":"object","properties":{"invocation":{"type":"string"}},"required":["invocation"]}`),
		},
	}, false, nil)
	playwrightMCP := newFakeMCPServer(t, []ToolDescriptor{
		{
			Name:        "browser_navigate",
			Description: "Navigate browser tab to a URL.",
			InputSchema: RawJSON(`{"type":"object","properties":{"url":{"type":"string"}},"required":["url"]}`),
		},
		{
			Name:        "browser_snapshot",
			Description: "Capture accessibility snapshot.",
			InputSchema: RawJSON(`{"type":"object","properties":{}}`),
		},
	}, false, nil)
	secretMCP := newFakeMCPServer(t, []ToolDescriptor{
		{
			Name:        "invalidate_memory",
			Description: "Delete an audit memory record.",
			InputSchema: RawJSON(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`),
		},
	}, false, nil)

	cat := &Catalog{Callers: map[string]*CallerPolicy{
		"discord-homelab": {
			WorkersAI: true,
			Endpoints: []Endpoint{
				{Name: "observe", URL: observeMCP.server.URL, ToolsAllowlist: []string{"metrics", "alerts"}},
				{Name: "playwright", URL: playwrightMCP.server.URL},
			},
		},
		"factory-memory-audit": {
			WorkersAI: false,
			Endpoints: []Endpoint{
				{Name: "audit", URL: secretMCP.server.URL, ToolsAllowlist: []string{"invalidate_memory"}},
			},
		},
	}}
	if err := cat.Validate(); err != nil {
		t.Fatalf("catalog validate: %v", err)
	}

	h := &Handler{
		Catalog:  cat,
		Verifier: iss.verifier(t, "factory-run", []string{"discord-homelab", "factory-memory-audit"}),
		MCP:      NewMCPClient(5 * time.Second),
		Cache:    NewDiscoveryCache(NewMCPClient(5*time.Second), time.Minute, slog.New(slog.NewTextHandler(io.Discard, nil))),
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	// Caller 1: discord-homelab gets metrics/alerts + extract/decide + playwright worked example,
	// NEVER ci_log (excluded by tools_allowlist) and NEVER invalidate_memory (belongs to another atespace).
	tokBosun := iss.actorToken(t, "discord-homelab", "session-1", "factory-run")
	rec := postMCP(t, h, tokBosun, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "find_tools", "arguments": map[string]any{"intent": "prometheus metrics and browser"}},
	})
	text, isErr := decodeToolResult(t, rec)
	if isErr {
		t.Fatalf("find_tools failed: %s", text)
	}
	for _, want := range []string{"metrics(args: { query: string; range?: string })", "browser_navigate(args: { url: string })", "declare function extract(", "declare function decide(", "Worked example: web research driving playwright"} {
		if !strings.Contains(text, want) {
			t.Errorf("find_tools output missing %q\nfull output:\n%s", want, text)
		}
	}
	for _, forbidden := range []string{"ci_log", "invalidate_memory"} {
		if strings.Contains(text, forbidden) {
			t.Errorf("find_tools leaked forbidden tool %q\nfull output:\n%s", forbidden, text)
		}
	}

	// Caller 2: factory-memory-audit gets ONLY invalidate_memory, NO extract/decide, NO playwright example, NO observe tools.
	tokAudit := iss.actorToken(t, "factory-memory-audit", "session-2", "factory-run")
	rec2 := postMCP(t, h, tokAudit, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{"name": "find_tools", "arguments": map[string]any{"intent": "memory"}},
	})
	text2, isErr2 := decodeToolResult(t, rec2)
	if isErr2 {
		t.Fatalf("find_tools failed: %s", text2)
	}
	if !strings.Contains(text2, "invalidate_memory(args: { id: string })") {
		t.Errorf("expected invalidate_memory stub, got:\n%s", text2)
	}
	for _, forbidden := range []string{"metrics", "browser_navigate", "declare function extract(", "Worked example"} {
		if strings.Contains(text2, forbidden) {
			t.Errorf("audit caller unexpectedly saw %q:\n%s", forbidden, text2)
		}
	}
}

func runQuickJS(ctx context.Context, payload RunPayload) (string, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	bin := filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), os.Getenv("RUNNER_BIN"))
	cmd := exec.CommandContext(ctx, bin)
	cmd.Dir = filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"))
	cmd.Env = append(os.Environ(), "BAZEL_BINDIR=.")
	cmd.Stdin = bytes.NewReader(body)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	return string(out), err
}

func TestRunPassesParentActorAndJWTLogsTraceAndCleansUp(t *testing.T) {
	// Capture OTel spans in memory.
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	prevTP := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(prevTP) })

	iss := newJWTIssuer(t)
	ateSrv := &fakeControlServer{}
	actorAPI := startFakeATEAPI(t, ateSrv)

	upstream := newFakeMCPServer(t, []ToolDescriptor{
		{Name: "alerts", InputSchema: RawJSON(`{"type":"object"}`)},
		{Name: "metrics", InputSchema: RawJSON(`{"type":"object"}`)},
		{Name: "excluded", InputSchema: RawJSON(`{"type":"object"}`)},
	}, false, nil)
	router := &fakeRouter{fn: func(ctx context.Context, target string, payload RunPayload) (string, error) {
		if !strings.HasPrefix(target, "code-runner/fr-pod1-") {
			t.Fatalf("unexpected child target %q", target)
		}
		return runQuickJS(ctx, payload)
	}}
	cat := &Catalog{Callers: map[string]*CallerPolicy{"factory-r-homelab": {Endpoints: []Endpoint{{Name: "observe", URL: upstream.server.URL, ToolsAllowlist: []string{"alerts", "metrics"}}}}}}
	if err := cat.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}

	var logBuf bytes.Buffer
	metrics := NewMetrics()
	h := &Handler{
		Catalog:            cat,
		Verifier:           iss.verifier(t, "factory-run", []string{"factory-r-homelab"}),
		Actors:             actorAPI,
		Router:             router,
		Metrics:            metrics,
		Log:                slog.New(slog.NewJSONHandler(&logBuf, nil)),
		CodeRunnerAtespace: "code-runner",
		PodPrefix:          "pod1",
		NewRunID:           func() string { return "run-abc-123" },
	}

	rawJWT := iss.actorToken(t, "factory-r-homelab", "session-coder-9", "factory-run")
	script := `const [a, b] = await Promise.all([codemode.alerts({}), codemode.metrics({query: "up"})]); print(a.content[0].text, b.content[0].text); try { await codemode.excluded({}); } catch { print("refused"); }`
	rec := postMCP(t, h, rawJWT, map[string]any{
		"jsonrpc": "2.0", "id": 10, "method": "tools/call",
		"params": map[string]any{"name": "run", "arguments": map[string]any{"script": script}},
	})
	text, isErr := decodeToolResult(t, rec)
	if isErr {
		t.Fatalf("run returned error: %s", text)
	}
	if text != "result:alerts result:metrics\nrefused\n" || len(upstream.calledTools()) != 2 {
		t.Fatalf("unexpected output: %q", text)
	}

	// Verify CreateActor received parent_actor, exact parent_actor_jwt, and ate-preview-allowed header.
	ateSrv.mu.Lock()
	if len(ateSrv.creates) != 1 {
		t.Fatalf("expected 1 CreateActor call, got %d", len(ateSrv.creates))
	}
	cr := ateSrv.creates[0]
	if cr.GetParentActor().GetAtespace() != "factory-r-homelab" || cr.GetParentActor().GetName() != "session-coder-9" {
		t.Errorf("wrong parent_actor: %+v", cr.GetParentActor())
	}
	if cr.GetParentActorJwt() != rawJWT {
		t.Errorf("CreateActor did not receive exact caller raw JWT")
	}
	if got := ateSrv.createMD[0].Get(previewHeader); len(got) != 1 || got[0] != "true" {
		t.Errorf("missing preview header: %v", got)
	}
	if len(ateSrv.resumes) != 1 || len(ateSrv.deletes) != 1 {
		t.Errorf("expected 1 resume and 1 delete, got resumes=%v deletes=%v", ateSrv.resumes, ateSrv.deletes)
	}
	if ateSrv.resumes[0] != ateSrv.deletes[0] {
		t.Errorf("deleted actor %q != resumed actor %q", ateSrv.deletes[0], ateSrv.resumes[0])
	}
	ateSrv.mu.Unlock()

	// Verify structured log records run_id and NEVER contains the raw JWT or script body.
	logText := logBuf.String()
	if !strings.Contains(logText, `"run_id":"run-abc-123"`) {
		t.Errorf("log missing run_id: %s", logText)
	}
	if strings.Contains(logText, rawJWT) {
		t.Errorf("log leaked raw caller JWT!")
	}
	if strings.Contains(logText, "codemode.alerts") {
		t.Errorf("log leaked raw script contents!")
	}

	// Verify OTel trace span recorded run.id and caller.atespace and NEVER raw JWT.
	spans := recorder.Ended()
	if len(spans) == 0 {
		t.Fatalf("expected OTel span to be recorded")
	}
	foundRunSpan := false
	for _, sp := range spans {
		if sp.Name() != "factory.run" {
			continue
		}
		foundRunSpan = true
		attrs := map[string]string{}
		for _, a := range sp.Attributes() {
			attrs[string(a.Key)] = a.Value.Emit()
			if strings.Contains(a.Value.Emit(), rawJWT) {
				t.Errorf("OTel span leaked raw caller JWT in attr %s", a.Key)
			}
		}
		if attrs["run.id"] != "run-abc-123" || attrs["caller.atespace"] != "factory-r-homelab" || attrs["run.outcome"] != "ok" {
			t.Errorf("unexpected span attributes: %+v", attrs)
		}
	}
	if !foundRunSpan {
		t.Errorf("missing factory.run OTel span")
	}
}

func TestRunCleansUpChildOnResumeAndRouterErrors(t *testing.T) {
	iss := newJWTIssuer(t)
	cat := &Catalog{Callers: map[string]*CallerPolicy{
		"factory-r-homelab": {Endpoints: []Endpoint{{Name: "obs", URL: "http://127.0.0.1:18080/mcp"}}},
	}}
	_ = cat.Validate()

	// Case 1: ResumeActor fails -> child MUST still be deleted.
	ateSrv1 := &fakeControlServer{resumeErr: status.Error(codes.Unavailable, "pool full")}
	h1 := &Handler{
		Catalog:  cat,
		Verifier: iss.verifier(t, "factory-run", []string{"factory-r-homelab"}),
		Actors:   startFakeATEAPI(t, ateSrv1),
		Router:   &fakeRouter{},
		Metrics:  NewMetrics(),
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	tok := iss.actorToken(t, "factory-r-homelab", "session-1", "factory-run")
	rec1 := postMCP(t, h1, tok, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "run", "arguments": map[string]any{"script": `print("hi")`}},
	})
	_, isErr1 := decodeToolResult(t, rec1)
	if !isErr1 {
		t.Fatalf("expected error when ResumeActor fails")
	}
	ateSrv1.mu.Lock()
	if len(ateSrv1.deletes) != 1 {
		t.Errorf("expected child cleanup after ResumeActor error, got deletes=%v", ateSrv1.deletes)
	}
	ateSrv1.mu.Unlock()

	// Case 2: Router.Run fails with script error -> child MUST still be deleted and script error returned.
	ateSrv2 := &fakeControlServer{}
	h2 := &Handler{
		Catalog:  cat,
		Verifier: iss.verifier(t, "factory-run", []string{"factory-r-homelab"}),
		Actors:   startFakeATEAPI(t, ateSrv2),
		Router: &fakeRouter{
			fn: func(context.Context, string, RunPayload) (string, error) {
				return "", &RouterError{Kind: "script_error", Status: 400, Message: "wall time limit exceeded"}
			},
		},
		Metrics: NewMetrics(),
		Log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	rec2 := postMCP(t, h2, tok, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{"name": "run", "arguments": map[string]any{"script": `while(true){}`}},
	})
	msg2, isErr2 := decodeToolResult(t, rec2)
	if !isErr2 || !strings.Contains(msg2, "wall time limit exceeded") {
		t.Fatalf("expected script error message, got isErr=%v msg=%q", isErr2, msg2)
	}
	ateSrv2.mu.Lock()
	if len(ateSrv2.deletes) != 1 {
		t.Errorf("expected child cleanup after Router error, got deletes=%v", ateSrv2.deletes)
	}
	ateSrv2.mu.Unlock()
}

// A failed CreateActor does not prove that no actor exists: the service can
// record it and the reply can be lost. The child is deleted unless another
// actor already had the name.
func TestCreateErrorDeletesTheChildItMayHaveLeft(t *testing.T) {
	iss := newJWTIssuer(t)
	cat := &Catalog{Callers: map[string]*CallerPolicy{
		"discord-homelab": {Endpoints: []Endpoint{{
			Name: "observe", URL: "http://127.0.0.1:1/never-called-directly", Auth: AuthForwardBearer,
			ToolsAllowlist: []string{"alerts"},
			StaticTools:    []ToolDescriptor{{Name: "alerts", Description: "List alerts"}},
		}}},
	}}
	if err := cat.Validate(); err != nil {
		t.Fatal(err)
	}
	tools := map[string]map[string]any{
		"run":  {"script": `print("hi")`},
		"call": {"tool": "alerts", "args": map[string]any{}},
	}
	for _, tc := range []struct {
		name    string
		ctrl    *fakeControlServer
		deletes bool
	}{
		{"reply lost until the deadline", &fakeControlServer{loseCreateReply: true}, true},
		{"connection lost", &fakeControlServer{createErr: status.Error(codes.Unavailable, "transport closing")}, true},
		{"name taken by another actor", &fakeControlServer{createErr: status.Error(codes.AlreadyExists, "exists")}, false},
	} {
		for tool, args := range tools {
			t.Run(tc.name+"/"+tool, func(t *testing.T) {
				ctrl := &fakeControlServer{createErr: tc.ctrl.createErr, loseCreateReply: tc.ctrl.loseCreateReply}
				router := &fakeRouter{}
				h := &Handler{
					Catalog: cat, Verifier: iss.verifier(t, "factory-run", []string{"discord-homelab"}),
					Actors: startFakeATEAPI(t, ctrl), Router: router,
					RunTimeout: 200 * time.Millisecond, CallTimeout: 200 * time.Millisecond,
					Cache: NewDiscoveryCache(NewMCPClient(time.Second), time.Minute, slog.New(slog.DiscardHandler)),
					Log:   slog.New(slog.DiscardHandler),
				}
				rec := postMCP(t, h, iss.actorToken(t, "discord-homelab", "session-1", "factory-run"), map[string]any{
					"jsonrpc": "2.0", "id": 1, "method": "tools/call",
					"params": map[string]any{"name": tool, "arguments": args},
				})
				if text, isErr := decodeToolResult(t, rec); !isErr {
					t.Fatalf("a failed create returned %q", text)
				}
				ctrl.mu.Lock()
				defer ctrl.mu.Unlock()
				if len(ctrl.creates) != 1 || len(ctrl.resumes) != 0 || len(router.targets) != 0 {
					t.Fatalf("creates=%d resumes=%v routed=%v", len(ctrl.creates), ctrl.resumes, router.targets)
				}
				var want []string
				if tc.deletes {
					want = []string{ctrl.creates[0].GetActor().GetMetadata().GetName()}
				}
				if !reflect.DeepEqual(ctrl.deletes, want) {
					t.Errorf("deletes = %v, want %v", ctrl.deletes, want)
				}
			})
		}
	}
}

func TestAuthRefusals(t *testing.T) {
	iss := newJWTIssuer(t)
	cat := &Catalog{Callers: map[string]*CallerPolicy{
		"discord-homelab": {Endpoints: []Endpoint{}},
	}}
	_ = cat.Validate()

	h := &Handler{
		Catalog:  cat,
		Verifier: iss.verifier(t, "factory-run", []string{"discord-homelab"}),
		Actors:   startFakeATEAPI(t, &fakeControlServer{}),
		Router:   &fakeRouter{},
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	reqBody := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}

	// Missing Authorization header -> 401.
	if rec := postMCP(t, h, "", reqBody); rec.Code != http.StatusUnauthorized {
		t.Errorf("missing token: want 401, got %d", rec.Code)
	}

	// Caller not in AllowedAtespaces -> 401.
	tokOther := iss.actorToken(t, "discord-unsafe", "session-1", "factory-run")
	if rec := postMCP(t, h, tokOther, reqBody); rec.Code != http.StatusUnauthorized {
		t.Errorf("disallowed atespace: want 401, got %d", rec.Code)
	}

	// worker-for-actor JWT -> 401.
	tokWorker := iss.workerForActorToken(t, "discord-homelab", "session-1", "factory-run")
	if rec := postMCP(t, h, tokWorker, reqBody); rec.Code != http.StatusUnauthorized {
		t.Errorf("worker-for-actor token: want 401, got %d", rec.Code)
	}

	// Wrong audience -> 401.
	tokWrongAud := iss.actorToken(t, "discord-homelab", "session-1", "factory-observe")
	if rec := postMCP(t, h, tokWrongAud, reqBody); rec.Code != http.StatusUnauthorized {
		t.Errorf("wrong audience token: want 401, got %d", rec.Code)
	}

	// Browser Origin header -> 403.
	raw, _ := json.Marshal(reqBody)
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(raw))
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Authorization", "Bearer "+iss.actorToken(t, "discord-homelab", "session-1", "factory-run"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("Origin header: want 403, got %d", rec.Code)
	}
}

func TestCallDirectAllowedAndRefused(t *testing.T) {
	iss := newJWTIssuer(t)
	// Test SSE Streamable HTTP upstream for caller A.
	sseMCP := newFakeMCPServer(t, []ToolDescriptor{
		{Name: "metrics", Description: "PromQL query"},
		{Name: "ci_log", Description: "CI log reader"},
	}, true, func(name string, args map[string]any) any {
		return map[string]any{
			"content": []map[string]any{{"type": "text", "text": "raw:" + name + ":" + args["query"].(string)}},
			"isError": false,
		}
	})
	otherMCP := newFakeMCPServer(t, []ToolDescriptor{
		{Name: "create_request", Description: "File a request"},
	}, false, nil)

	cat := &Catalog{Callers: map[string]*CallerPolicy{
		"factory-r-homelab-review": {
			Endpoints: []Endpoint{
				{Name: "observe", URL: sseMCP.server.URL, ToolsAllowlist: []string{"metrics"}},
			},
		},
		"discord-homelab": {
			Endpoints: []Endpoint{
				{Name: "requests", URL: otherMCP.server.URL, ToolsAllowlist: []string{"create_request"}},
			},
		},
	}}
	_ = cat.Validate()

	h := &Handler{
		Catalog:  cat,
		Verifier: iss.verifier(t, "factory-run", []string{"factory-r-homelab-review", "discord-homelab"}),
		MCP:      NewMCPClient(5 * time.Second),
		Cache:    NewDiscoveryCache(NewMCPClient(5*time.Second), time.Minute, slog.New(slog.NewTextHandler(io.Discard, nil))),
		Metrics:  NewMetrics(),
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	tokReviewer := iss.actorToken(t, "factory-r-homelab-review", "session-r1", "factory-run")

	// Allowed tool succeeds and returns raw upstream MCP result.
	recOK := postMCP(t, h, tokReviewer, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{
			"name":      "call",
			"arguments": map[string]any{"tool": "metrics", "args": map[string]any{"query": "up"}},
		},
	})
	textOK, isErrOK := decodeToolResult(t, recOK)
	if isErrOK || textOK != "raw:metrics:up" {
		t.Fatalf("allowed call failed: isErr=%v text=%q", isErrOK, textOK)
	}

	// Disallowed tool on same endpoint (ci_log excluded by tools_allowlist) MUST be refused with zero upstream calls.
	recDenied1 := postMCP(t, h, tokReviewer, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{
			"name":      "call",
			"arguments": map[string]any{"tool": "ci_log", "args": map[string]any{"invocation": "abc"}},
		},
	})
	msgDenied1, isErrDenied1 := decodeToolResult(t, recDenied1)
	if !isErrDenied1 || !strings.Contains(msgDenied1, "Tool not allowed") {
		t.Fatalf("expected refusal for ci_log, got isErr=%v msg=%q", isErrDenied1, msgDenied1)
	}

	// Tool belonging to another atespace (create_request) MUST be refused with zero upstream calls.
	recDenied2 := postMCP(t, h, tokReviewer, map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{
			"name":      "call",
			"arguments": map[string]any{"tool": "create_request", "args": map[string]any{}},
		},
	})
	msgDenied2, isErrDenied2 := decodeToolResult(t, recDenied2)
	if !isErrDenied2 || !strings.Contains(msgDenied2, "Tool not allowed") {
		t.Fatalf("expected refusal for create_request, got isErr=%v msg=%q", isErrDenied2, msgDenied2)
	}
	if got := sseMCP.calledTools(); !reflect.DeepEqual(got, []string{"metrics"}) {
		t.Errorf("unexpected upstream calls on sseMCP: %v", got)
	}
	if got := otherMCP.calledTools(); len(got) != 0 {
		t.Errorf("otherMCP should never have been called, got: %v", got)
	}
}

func TestStaticToolListNeverMutatesAcrossCalls(t *testing.T) {
	iss := newJWTIssuer(t)
	mcp1 := newFakeMCPServer(t, []ToolDescriptor{{Name: "alpha"}}, false, nil)
	mcp2 := newFakeMCPServer(t, []ToolDescriptor{{Name: "beta"}}, false, nil)
	cat := &Catalog{Callers: map[string]*CallerPolicy{
		"atespace-a": {WorkersAI: true, Endpoints: []Endpoint{{Name: "m1", URL: mcp1.server.URL}}},
		"atespace-b": {WorkersAI: false, Endpoints: []Endpoint{{Name: "m2", URL: mcp2.server.URL}}},
	}}
	_ = cat.Validate()

	h := &Handler{
		Catalog:  cat,
		Verifier: iss.verifier(t, "factory-run", []string{"atespace-a", "atespace-b"}),
		Actors:   startFakeATEAPI(t, &fakeControlServer{}),
		Router:   &fakeRouter{},
		MCP:      NewMCPClient(5 * time.Second),
		Cache:    NewDiscoveryCache(NewMCPClient(5*time.Second), time.Minute, slog.New(slog.NewTextHandler(io.Discard, nil))),
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	listTools := func(token string) []byte {
		rec := postMCP(t, h, token, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
		if rec.Code != http.StatusOK {
			t.Fatalf("tools/list HTTP %d", rec.Code)
		}
		return rec.Body.Bytes()
	}

	tokA := iss.actorToken(t, "atespace-a", "s1", "factory-run")
	tokB := iss.actorToken(t, "atespace-b", "s2", "factory-run")

	before := listTools(tokA)
	// Invoke find_tools, run, and call, then verify tools/list is byte-for-byte identical.
	postMCP(t, h, tokA, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{"name": "find_tools", "arguments": map[string]any{"intent": "alpha"}},
	})
	postMCP(t, h, tokA, map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{"name": "run", "arguments": map[string]any{"script": `print("ok")`}},
	})
	postMCP(t, h, tokA, map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "tools/call",
		"params": map[string]any{"name": "call", "arguments": map[string]any{"tool": "alpha", "args": map[string]any{}}},
	})
	afterA := listTools(tokA)
	afterB := listTools(tokB)

	if !bytes.Equal(before, afterA) {
		t.Errorf("tools/list mutated for caller A:\nbefore: %s\nafter:  %s", before, afterA)
	}
	if !bytes.Equal(before, afterB) {
		t.Errorf("tools/list differed across callers:\nA: %s\nB: %s", before, afterB)
	}

	var parsed struct {
		Result struct {
			Tools []Tool `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(before, &parsed); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}
	gotNames := make([]string, 0, len(parsed.Result.Tools))
	for _, tool := range parsed.Result.Tools {
		gotNames = append(gotNames, tool.Name)
	}
	wantNames := []string{"find_tools", "run", "call"}
	if !reflect.DeepEqual(gotNames, wantNames) {
		t.Errorf("unexpected tool list: got %v, want %v", gotNames, wantNames)
	}
}

func TestCatalogValidation(t *testing.T) {
	validYAML := `
callers:
  discord-homelab:
    workers_ai: true
    endpoints:
      - name: observe
        url: http://127.0.0.1:8080/mcp
        description: Cluster telemetry
        tools_allowlist: [metrics, alerts]
        tools:
          - name: metrics
            description: Run PromQL
            input_schema:
              type: object
              properties:
                query:
                  type: string
              required: [query]
`
	cat, err := ParseCatalog([]byte(validYAML))
	if err != nil {
		t.Fatalf("valid YAML failed: %v", err)
	}
	p, ok := cat.Caller("discord-homelab")
	if !ok || !p.WorkersAI || len(p.Endpoints) != 1 || len(p.Endpoints[0].StaticTools) != 1 {
		t.Fatalf("unexpected parsed catalog: %+v", p)
	}
	if got := schemaToTS(p.Endpoints[0].StaticTools[0].InputSchema); got != "{ query: string }" {
		t.Errorf("YAML input_schema conversion failed: got %q", got)
	}

	cases := []struct {
		name string
		yaml string
	}{
		{"empty", `callers: {}`},
		{"bad_scheme", "callers:\n  a:\n    endpoints:\n      - name: x\n        url: ftp://example.com\n"},
		{"userinfo", "callers:\n  a:\n    endpoints:\n      - name: x\n        url: https://user:pass@example.com/mcp\n"},
		{"dup_name", "callers:\n  a:\n    endpoints:\n      - name: x\n        url: http://127.0.0.1:1/a\n      - name: x\n        url: http://127.0.0.1:1/b\n"},
		{"bad_auth", "callers:\n  a:\n    endpoints:\n      - name: x\n        url: http://127.0.0.1:1/a\n        auth: magic\n"},
		{"missing_bearer_file", "callers:\n  a:\n    endpoints:\n      - name: x\n        url: http://127.0.0.1:1/a\n        auth: bearer_file\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseCatalog([]byte(tc.yaml)); err == nil {
				t.Errorf("expected validation error for %s", tc.name)
			}
		})
	}
}

func TestRouterTemplateSelectsEndpointFormat(t *testing.T) {
	for _, tc := range []struct{ template, expected string }{
		{"code-runner", `["http://observe","http://memory"]`},
		{"code-runner-v2", `[{"url":"http://observe","tools_allowlist":["metrics","alerts"]},{"url":"http://memory"}]`},
		{"code-runner-v3", `[{"url":"http://observe","tools_allowlist":["metrics","alerts"]},{"url":"http://memory"}]`},
	} {
		t.Run(tc.template, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload struct {
					Endpoints json.RawMessage `json:"endpoints"`
				}
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || string(payload.Endpoints) != tc.expected {
					t.Errorf("endpoints %s, want %s (decode error %v)", payload.Endpoints, tc.expected, err)
				}
			}))
			defer srv.Close()
			router, err := NewHTTPRouter(srv.URL, tc.template, srv.Client().Transport.(*http.Transport).TLSClientConfig, 64)
			if err != nil {
				t.Fatal(err)
			}
			_, err = router.Run(context.Background(), "child", RunPayload{Endpoints: []RunEndpoint{{URL: "http://observe", ToolsAllowlist: []string{"metrics", "alerts"}}, {URL: "http://memory"}}})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestHTTPRouterBoundsOutputAndMapsErrors(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/run" || r.Method != http.MethodPost {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get(targetActorHeader) != "code-runner/child-1" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("missing target actor"))
			return
		}
		var payload RunPayload
		_ = json.NewDecoder(r.Body).Decode(&payload)
		switch payload.Script {
		case "big":
			_, _ = w.Write(bytes.Repeat([]byte("a"), 200))
		case "err":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("syntax error"))
		default:
			w.Header().Set("X-Factory-Operations", "browser,extract,decide,unknown")
			_, _ = w.Write([]byte("ok:" + payload.Endpoints[0].URL + "," + payload.Endpoints[1].URL))
		}
	}))
	t.Cleanup(srv.Close)

	rt := &HTTPRouter{
		baseURL:     srv.URL,
		client:      srv.Client(),
		maxResponse: 64,
	}

	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	ctx, span := tp.Tracer("test").Start(context.Background(), "factory.run")
	out, err := rt.Run(ctx, "code-runner/child-1", RunPayload{Script: "ok", Endpoints: []RunEndpoint{{URL: "http://a"}, {URL: "http://b"}}})
	span.End()
	attrs := map[string]string{}
	for _, attr := range recorder.Ended()[0].Attributes() {
		attrs[string(attr.Key)] = attr.Value.Emit()
	}
	if !reflect.DeepEqual(attrs, map[string]string{"run.used.browser": "true", "run.used.extract": "true", "run.used.decide": "true"}) {
		t.Fatalf("unexpected run trace attributes: %v", attrs)
	}
	if err != nil || out != "ok:http://a,http://b" {
		t.Fatalf("unexpected Run result: out=%q err=%v", out, err)
	}

	bigOut, err := rt.Run(context.Background(), "code-runner/child-1", RunPayload{Script: "big"})
	if err != nil || !strings.Contains(bigOut, "[truncated at 64 bytes]") {
		t.Fatalf("expected truncated output, got out=%q err=%v", bigOut, err)
	}

	_, err = rt.Run(context.Background(), "code-runner/child-1", RunPayload{Script: "err"})
	var re *RouterError
	if !errors.As(err, &re) || re.Kind != "script_error" || re.Message != "syntax error" {
		t.Fatalf("expected script_error, got %v", err)
	}
}

func TestFindToolsCacheIsolatedPerAtespaceAndStaticFallback(t *testing.T) {
	iss := newJWTIssuer(t)
	sharedMCP := newFakeMCPServer(t, []ToolDescriptor{
		{Name: "metrics", Description: "PromQL query"},
		{Name: "ci_log", Description: "BuildBuddy CI log"},
	}, false, nil)

	cat := &Catalog{Callers: map[string]*CallerPolicy{
		"factory-r-homelab": {
			Endpoints: []Endpoint{
				{Name: "observe", URL: sharedMCP.server.URL, ToolsAllowlist: []string{"metrics", "ci_log"}},
			},
		},
		"factory-r-homelab-review": {
			Endpoints: []Endpoint{
				{Name: "observe", URL: sharedMCP.server.URL, ToolsAllowlist: []string{"metrics"}},
			},
		},
		"offline-caller": {
			Endpoints: []Endpoint{
				{
					Name:           "fallback",
					URL:            "http://127.0.0.1:1/unreachable",
					ToolsAllowlist: []string{"allowed_static"},
					StaticTools: []ToolDescriptor{
						{Name: "allowed_static", Description: "Static fallback tool"},
						{Name: "denied_static", Description: "Should be filtered out"},
					},
				},
			},
		},
	}}
	if err := cat.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}

	h := &Handler{
		Catalog:  cat,
		Verifier: iss.verifier(t, "factory-run", []string{"factory-r-homelab", "factory-r-homelab-review", "offline-caller"}),
		MCP:      NewMCPClient(2 * time.Second),
		Cache:    NewDiscoveryCache(NewMCPClient(2*time.Second), time.Minute, slog.New(slog.NewTextHandler(io.Discard, nil))),
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	// Populate cache as coder first (which has ci_log).
	tokCoder := iss.actorToken(t, "factory-r-homelab", "s1", "factory-run")
	recCoder := postMCP(t, h, tokCoder, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "find_tools", "arguments": map[string]any{"intent": "ci log metrics"}},
	})
	coderText, _ := decodeToolResult(t, recCoder)
	if !strings.Contains(coderText, "ci_log") || !strings.Contains(coderText, "metrics") {
		t.Fatalf("coder should see ci_log and metrics, got:\n%s", coderText)
	}

	// Reviewer points to the same URL and endpoint name, must NEVER see ci_log.
	tokReview := iss.actorToken(t, "factory-r-homelab-review", "s2", "factory-run")
	recReview := postMCP(t, h, tokReview, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{"name": "find_tools", "arguments": map[string]any{"intent": "ci log metrics"}},
	})
	reviewText, _ := decodeToolResult(t, recReview)
	if strings.Contains(reviewText, "ci_log") {
		t.Fatalf("reviewer leaked ci_log from coder's cache:\n%s", reviewText)
	}
	if !strings.Contains(reviewText, "metrics") {
		t.Fatalf("reviewer missing metrics:\n%s", reviewText)
	}

	// Offline caller falls back to static descriptors, still filtered by tools_allowlist.
	tokOffline := iss.actorToken(t, "offline-caller", "s3", "factory-run")
	recOff := postMCP(t, h, tokOffline, map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{"name": "find_tools", "arguments": map[string]any{"intent": "static"}},
	})
	offText, isErr := decodeToolResult(t, recOff)
	if isErr || !strings.Contains(offText, "allowed_static") || strings.Contains(offText, "denied_static") {
		t.Fatalf("unexpected static fallback output: isErr=%v text=%s", isErr, offText)
	}
}

// Two callers share one MCP origin but no tool. The second round uses the
// discovery cache that both callers filled in the first.
func TestCallersSharingAnOriginKeepDisjointTools(t *testing.T) {
	iss := newJWTIssuer(t)
	upstream := newFakeMCPServer(t, []ToolDescriptor{
		{Name: "metrics", Description: "PromQL query"},
		{Name: "ci_log", Description: "BuildBuddy CI log"},
	}, false, nil)
	callers := []struct{ atespace, tool, other string }{
		{"factory-r-homelab", "ci_log", "metrics"},
		{"factory-r-homelab-review", "metrics", "ci_log"},
	}
	cat := &Catalog{Callers: map[string]*CallerPolicy{}}
	for _, c := range callers {
		cat.Callers[c.atespace] = &CallerPolicy{Endpoints: []Endpoint{{Name: "observe", URL: upstream.server.URL, ToolsAllowlist: []string{c.tool}}}}
	}
	if err := cat.Validate(); err != nil {
		t.Fatal(err)
	}
	ctrl, router := &fakeControlServer{}, &fakeRouter{}
	h := &Handler{
		Catalog:  cat,
		Verifier: iss.verifier(t, "factory-run", []string{callers[0].atespace, callers[1].atespace, "not-in-catalog"}),
		Actors:   startFakeATEAPI(t, ctrl), Router: router,
		MCP:   NewMCPClient(2 * time.Second),
		Cache: NewDiscoveryCache(NewMCPClient(2*time.Second), time.Minute, slog.New(slog.DiscardHandler)),
		Log:   slog.New(slog.DiscardHandler),
	}
	use := func(atespace, tool string, args map[string]any) *httptest.ResponseRecorder {
		return postMCP(t, h, iss.actorToken(t, atespace, "session-1", "factory-run"), map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args},
		})
	}
	var ownCalls []string
	for round := 1; round <= 2; round++ {
		for _, c := range callers {
			if text, isErr := decodeToolResult(t, use(c.atespace, "find_tools", map[string]any{"intent": "metrics ci log"})); isErr || !strings.Contains(text, c.tool+"(") || strings.Contains(text, c.other) {
				t.Errorf("round %d: %s found:\n%s", round, c.atespace, text)
			}
			if text, isErr := decodeToolResult(t, use(c.atespace, "call", map[string]any{"tool": c.tool})); isErr || text != "result:"+c.tool {
				t.Errorf("round %d: %s calling %s: %q", round, c.atespace, c.tool, text)
			}
			ownCalls = append(ownCalls, c.tool)
			if text, isErr := decodeToolResult(t, use(c.atespace, "call", map[string]any{"tool": c.other})); !isErr || text != "Tool not allowed for caller: "+c.other {
				t.Errorf("round %d: %s calling %s: %q", round, c.atespace, c.other, text)
			}
			if text, isErr := decodeToolResult(t, use(c.atespace, "run", map[string]any{"script": "print(1)"})); isErr {
				t.Errorf("round %d: %s run: %q", round, c.atespace, text)
			}
			want := []RunEndpoint{{URL: upstream.server.URL, ToolsAllowlist: []string{c.tool}}}
			if got := router.payload[len(router.payload)-1].Endpoints; !reflect.DeepEqual(got, want) {
				t.Errorf("round %d: %s child endpoints = %+v, want %+v", round, c.atespace, got, want)
			}
		}
	}
	if got := upstream.calledTools(); !reflect.DeepEqual(got, ownCalls) {
		t.Errorf("upstream calls = %v, want %v", got, ownCalls)
	}

	// A verified caller without a catalog entry starts nothing.
	children := len(ctrl.creates)
	for _, tool := range []string{"find_tools", "call", "run"} {
		if rec := use("not-in-catalog", tool, map[string]any{"script": "print(1)", "tool": "metrics", "intent": "metrics"}); rec.Code != http.StatusForbidden {
			t.Errorf("%s for an unknown caller: HTTP %d", tool, rec.Code)
		}
	}
	if len(ctrl.creates) != children || len(router.payload) != children {
		t.Errorf("an unknown caller started a child")
	}
}

func TestCallForwardBearerRoutesThroughForkChild(t *testing.T) {
	iss := newJWTIssuer(t)
	cat := &Catalog{Callers: map[string]*CallerPolicy{
		"discord-homelab": {
			Endpoints: []Endpoint{{
				Name:           "observe",
				URL:            "http://127.0.0.1:1/never-called-directly",
				Auth:           AuthForwardBearer,
				ToolsAllowlist: []string{"alerts"},
				StaticTools:    []ToolDescriptor{{Name: "alerts", Description: "List alerts"}},
			}},
		},
	}}
	if err := cat.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	ctrl := &fakeControlServer{}
	actors := startFakeATEAPI(t, ctrl)
	router := &fakeRouter{fn: func(context.Context, string, RunPayload) (string, error) {
		return `{"content":[{"type":"text","text":"alerts:ok"}],"isError":false}`, nil
	}}
	h := &Handler{
		Catalog:  cat,
		Verifier: iss.verifier(t, "factory-run", []string{"discord-homelab"}),
		Actors:   actors,
		Router:   router,
		MCP:      NewMCPClient(2 * time.Second),
		Cache:    NewDiscoveryCache(NewMCPClient(2*time.Second), time.Minute, slog.New(slog.NewTextHandler(io.Discard, nil))),
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	tok := iss.actorToken(t, "discord-homelab", "session-1", "factory-run")
	rec := postMCP(t, h, tok, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{
			"name":      "call",
			"arguments": map[string]any{"tool": "alerts", "args": map[string]any{"state": "firing"}},
		},
	})
	text, isErr := decodeToolResult(t, rec)
	if isErr || text != "alerts:ok" {
		t.Fatalf("fork-routed call failed: isErr=%v text=%q", isErr, text)
	}
	if len(ctrl.creates) != 1 || len(ctrl.deletes) != 1 {
		t.Fatalf("expected 1 created and 1 deleted fork child, got created=%d deleted=%d", len(ctrl.creates), len(ctrl.deletes))
	}
	if len(router.payload) != 1 || len(router.payload[0].Endpoints) != 1 || router.payload[0].Endpoints[0].URL != "http://127.0.0.1:1/never-called-directly" {
		t.Fatalf("unexpected router payload: %+v", router.payload)
	}
	if !strings.Contains(router.payload[0].Script, `codemode["alerts"]({"state":"firing"})`) {
		t.Fatalf("unexpected generated script: %s", router.payload[0].Script)
	}
}

func TestCallPlaywrightRoutesThroughForkChild(t *testing.T) {
	iss := newJWTIssuer(t)
	cat := &Catalog{Callers: map[string]*CallerPolicy{
		"discord-homelab": {
			Endpoints: []Endpoint{{
				Name:           "playwright",
				URL:            "http://127.0.0.1:1/never-called-directly",
				Auth:           AuthNone,
				ToolsAllowlist: []string{"browser_navigate"},
				StaticTools:    []ToolDescriptor{{Name: "browser_navigate", Description: "Navigate browser"}},
			}},
		},
	}}
	if err := cat.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	ctrl := &fakeControlServer{}
	actors := startFakeATEAPI(t, ctrl)
	router := &fakeRouter{fn: func(context.Context, string, RunPayload) (string, error) {
		return `{"content":[{"type":"text","text":"nav:ok"}],"isError":false}`, nil
	}}
	h := &Handler{
		Catalog:  cat,
		Verifier: iss.verifier(t, "factory-run", []string{"discord-homelab"}),
		Actors:   actors,
		Router:   router,
		MCP:      NewMCPClient(2 * time.Second),
		Cache:    NewDiscoveryCache(NewMCPClient(2*time.Second), time.Minute, slog.New(slog.NewTextHandler(io.Discard, nil))),
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	tok := iss.actorToken(t, "discord-homelab", "session-1", "factory-run")
	rec := postMCP(t, h, tok, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{
			"name":      "call",
			"arguments": map[string]any{"tool": "browser_navigate", "args": map[string]any{"url": "https://example.com"}},
		},
	})
	text, isErr := decodeToolResult(t, rec)
	if isErr || text != "nav:ok" {
		t.Fatalf("playwright fork-routed call failed: isErr=%v text=%q", isErr, text)
	}
	if len(ctrl.creates) != 1 || len(ctrl.deletes) != 1 {
		t.Fatalf("expected 1 created and 1 deleted fork child, got created=%d deleted=%d", len(ctrl.creates), len(ctrl.deletes))
	}
}

func TestAdvertisedResearchScript(t *testing.T) {
	if !strings.Contains(serverInstructions, "Use call(tool, args) only when run fails") {
		t.Fatal("unexpected call fallback instructions")
	}
	_, example, found := strings.Cut(playwrightWorkedExample, "/*")
	if !found {
		t.Fatal("missing worked example")
	}
	example, _, _ = strings.Cut(example, "*/")
	const fixture = `
let page, opened = false, failSelect = false;
const good = "https://example.org/relevant", bad = "https://example.org/unrelated";
const codemode = {
  browser_navigate({url}) { if (url === bad) throw Error("unrelated page"); page = url; },
  browser_tabs({action, url, index, isolatedContext}) {
    if (action === "new" && url === good && isolatedContext === "research-0") opened = true;
    else if (action === "select" && index === 1) {
      if (failSelect) return {isError: true, content: [{text: "selection failed"}]};
      page = good;
    }
    else throw Error("unexpected tab");
  },
  browser_snapshot() {
    if (page === good) return "source facts";
    if (opened) return {content: [{text: "- 1: [result](https://example.org/final) [isolatedContext: research-0]"}]};
    return good + "\n" + bad;
  },
  browser_close() { print("closed"); }
};
const extract = (state, schema) => ({fields: Array.isArray(schema)
  ? {key_facts: {value: state}} : {links: {value: state}}});
const decide = ({link}, [question]) => ({answers: {
  [question]: {type: "noul", noul: link === good ? 0.95 : 0.05}
}});
`
	script := fixture + "\nasync function research() {\n" + example + "\n}\n" + `
await research();
opened = false;
failSelect = true;
try { await research(); } catch (err) { print(err.message); }
`
	body, err := json.Marshal(RunPayload{Script: "{\n" + script + "\n}", Endpoints: []RunEndpoint{}})
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"))
	cmd := exec.Command(filepath.Join(root, os.Getenv("RUNNER_BIN")))
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "BAZEL_BINDIR=.")
	cmd.Stdin = bytes.NewReader(body)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(out)) != "[{\"url\":\"https://example.org/final\",\"facts\":\"source facts\"}]\nclosed\nclosed\nSelect tab failed for https://example.org/final" {
		t.Fatalf("research example: %s (%v)", out, err)
	}
}

func TestRouterEmptyEndpointEncoding(t *testing.T) {
	const script = "print(\"λ\")\n"
	for _, template := range []string{"code-runner", "code-runner-v3"} {
		t.Run(template, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload struct {
					Script    string
					Endpoints json.RawMessage
				}
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
					return
				}
				if payload.Script != script || string(payload.Endpoints) != "[]" {
					t.Errorf("unexpected payload: %+v", payload)
				}
			}))
			defer srv.Close()
			router, err := NewHTTPRouter(srv.URL, template, srv.Client().Transport.(*http.Transport).TLSClientConfig, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := router.Run(context.Background(), "child", RunPayload{Script: script}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRouterScriptErrorBounds(t *testing.T) {
	exact := strings.Repeat("x", 1024)
	for _, tc := range []struct{ name, body, want string }{
		{"blank", " \t\n", "script execution failed"},
		{"exact", exact, exact},
		{"over", exact + "y", exact},
		{"split rune", exact[:1023] + "λ", exact[:1023]},
		{"complete rune", exact[:1022] + "λy", exact[:1022] + "λ"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			router := &HTTPRouter{baseURL: srv.URL, client: srv.Client(), maxResponse: MaxOutputBytes}
			output, err := router.Run(context.Background(), "child", RunPayload{})
			var re *RouterError
			if output != "" || !errors.As(err, &re) || re.Kind != "script_error" || re.Status != http.StatusBadRequest || re.Message != tc.want {
				t.Fatalf("Run returned %q, %#v; want script_error with message %q", output, err, tc.want)
			}
		})
	}
}

func TestTruncateUTF8KeepsEveryCompleteRune(t *testing.T) {
	const s = "aλ→😀z"
	for limit := 0; limit <= len(s)+1; limit++ {
		want := ""
		for _, r := range s {
			if len(want)+utf8.RuneLen(r) > limit {
				break
			}
			want += string(r)
		}
		if got := truncateUTF8(s, limit); got != want {
			t.Errorf("truncateUTF8(%q, %d) = %q, want %q", s, limit, got, want)
		}
	}
}

func TestEndpointAllowsToolBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name    string
		allowed []string
		tool    string
		want    bool
	}{
		{"empty name unrestricted", nil, "", false},
		{"unrestricted", nil, "read", true},
		{"exact", []string{"list", "read"}, "read", true},
		{"prefix", []string{"read_all"}, "read", false},
		{"case", []string{"read"}, "Read", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ep := Endpoint{ToolsAllowlist: tc.allowed}
			for _, index := range []map[string]bool{nil, toSet(tc.allowed)} {
				ep.allowSet = index
				if got := ep.AllowsTool(tc.tool); got != tc.want {
					t.Errorf("AllowsTool(%q) with index %v = %t, want %t", tc.tool, index, got, tc.want)
				}
			}
		})
	}
}
