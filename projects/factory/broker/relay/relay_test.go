package relay

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/broker/grant"
	"github.com/jomcgi/homelab/projects/factory/broker/internal/fakes"
	"github.com/jomcgi/homelab/projects/factory/broker/metrics"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/provider/codexchatgpt"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/quota"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/store"
	"github.com/klauspost/compress/zstd"
	"github.com/prometheus/client_golang/prometheus/testutil"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

const audience = "factory-broker"

// backend fakes chatgpt.com/backend-api/codex: it checks the grant's
// credentials and streams SSE with the x-codex quota headers.
type backend struct {
	*httptest.Server
	mu       sync.Mutex
	calls    int
	accepts  func(token string) bool
	respond  func(w http.ResponseWriter, r *http.Request)
	lastReq  *http.Request
	lastBody []byte
}

func newBackend(t *testing.T) *backend {
	t.Helper()
	b := &backend{accepts: func(string) bool { return true }}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		b.mu.Lock()
		b.calls++
		b.lastReq, b.lastBody = r.Clone(context.Background()), body
		accepts, respond := b.accepts, b.respond
		b.mu.Unlock()
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !accepts(token) || r.Header.Get("Chatgpt-Account-Id") != "acct-1" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"detail":"Unauthorized"}`))
			return
		}
		if respond != nil {
			respond(w, r)
			return
		}
		sse(w, nil)
	}))
	t.Cleanup(b.Close)
	return b
}

func (b *backend) set(f func(*backend)) { b.mu.Lock(); f(b); b.mu.Unlock() }
func (b *backend) count() int           { b.mu.Lock(); defer b.mu.Unlock(); return b.calls }

func quotaHeaders(w http.ResponseWriter, used int, reset time.Time) {
	w.Header().Set("x-codex-primary-used-percent", fmt.Sprint(used))
	w.Header().Set("x-codex-primary-window-minutes", "300")
	w.Header().Set("x-codex-primary-reset-at", fmt.Sprint(reset.Unix()))
}

const testRequestID = "0f8e4c2a-6b1d-4e3a-9c7b-2d5f8a1e3b4c"

// sse writes three events, waiting on gate (when set) after the first.
func sse(w http.ResponseWriter, gate chan struct{}) {
	quotaHeaders(w, 12, time.Now().Add(time.Hour))
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Request-Id", testRequestID)
	w.Header().Set("Set-Cookie", "session=upstream")
	w.WriteHeader(http.StatusOK)
	flusher := w.(http.Flusher)
	for i, event := range []string{"response.created", "response.output_text.delta", "response.completed"} {
		fmt.Fprintf(w, "event: %s\ndata: {\"type\":%q}\n\n", event, event)
		flusher.Flush()
		if i == 0 && gate != nil {
			<-gate
		}
	}
}

type harness struct {
	t       *testing.T
	idp     *fakes.IdP
	signer  fakes.Signer
	auth    *fakes.OpenAIAuth
	backend *backend
	client  *fake.Clientset
	quota   *quota.Store
	metrics *metrics.Metrics
	logs    *bytes.Buffer
	logMu   *sync.Mutex
	relay   *httptest.Server
	handler *Relay
	access  string
}

func (h *harness) relayHandler() *Relay { return h.handler }

type lockedWriter struct {
	mu *sync.Mutex
	b  *bytes.Buffer
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func newHarness(t *testing.T, seedGrant bool) *harness {
	t.Helper()
	h := &harness{t: t, idp: fakes.NewIdP(t), signer: fakes.NewECSigner(t, "k1"), auth: fakes.NewOpenAIAuth(t), backend: newBackend(t), logs: &bytes.Buffer{}, logMu: &sync.Mutex{}}
	h.idp.Publish(h.signer)
	h.client = fake.NewSimpleClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "factory-broker-grant-codex-primary", Namespace: "factory"}})
	if seedGrant {
		_, refresh := h.auth.Issue()
		h.access = fakes.AccessToken("acct-1", time.Now().Add(5*24*time.Hour), "seed")
		st := &store.SecretStore{Client: h.client, Namespace: "factory", NamePrefix: "factory-broker-grant-"}
		if err := st.SaveGrant(store.Grant{Name: "codex-primary", LastRefresh: time.Now().UTC(), TokenBundle: store.TokenBundle{
			AccessToken: h.access, RefreshToken: refresh, ExpiresAt: time.Now().Add(5 * 24 * time.Hour), AccountID: "acct-1",
		}}); err != nil {
			t.Fatal(err)
		}
	}
	logger := slog.New(slog.NewJSONHandler(lockedWriter{h.logMu, h.logs}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h.metrics = metrics.New()
	mgr := grant.New(grant.Options{
		Grant: "codex-primary", Client: h.client, Namespace: "factory", SecretPrefix: "factory-broker-grant-",
		Adapter:             &codexchatgpt.Adapter{Issuer: h.auth.URL, HTTPClient: h.auth.Client()},
		RefreshBeforeExpiry: 24 * time.Hour, MaxGrantAge: 7 * 24 * time.Hour, Metrics: h.metrics, Logger: logger,
	})
	verifier, err := actorjwt.New(actorjwt.Options{Issuer: h.idp.URL, Audience: audience, HTTPClient: h.idp.Client(), Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	h.quota = quota.NewStore()
	h.handler = &Relay{
		Verifier: verifier, Tokens: mgr, Upstream: h.backend.URL + "/backend-api/codex",
		Client: h.backend.Client(), Quota: h.quota, Metrics: h.metrics, Logger: logger,
	}
	h.relay = httptest.NewServer(h.handler)
	t.Cleanup(h.relay.Close)
	return h
}

func (h *harness) actorJWT() string {
	return h.signer.Sign(h.t, fakes.ActorClaims(h.idp.URL, audience, "factory-homelab", "session-1", time.Now()))
}

func (h *harness) post(path, jwt string) *http.Response {
	h.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, h.relay.URL+path, strings.NewReader(`{"model":"gpt-5","stream":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Session_id", "sess-1")
	req.Header.Set("Cookie", "actor=secret")
	if jwt != "" {
		req.Header.Set("Authorization", "Bearer "+jwt)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func factoryError(t *testing.T, resp *http.Response) map[string]string {
	t.Helper()
	var body map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	return body
}

// waitQuota waits for the asynchronous quota recorder to commit. It reads with
// the relay's clock, which a test may move.
func (h *harness) waitQuota(ok func(quota.View) bool) quota.View {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		view := h.quota.GetGrantAt("codex-primary", h.handler.now().UTC())
		if ok(view) {
			return view
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("quota view never matched: %+v", view)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (h *harness) logText() string { h.logMu.Lock(); defer h.logMu.Unlock(); return h.logs.String() }

func TestRelayStreamsWithGrantCredentials(t *testing.T) {
	exporter := traceExporter(t)
	h := newHarness(t, true)
	gate := make(chan struct{})
	h.backend.set(func(b *backend) { b.respond = func(w http.ResponseWriter, r *http.Request) { sse(w, gate) } })
	jwt := h.actorJWT()
	resp := h.post("/v1/responses", jwt)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("status = %d, content type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if resp.Header.Get("Set-Cookie") != "" {
		t.Fatal("upstream cookie reached the actor")
	}
	// The first event arrives while the backend is still holding the stream.
	reader := bufio.NewReader(resp.Body)
	line, err := reader.ReadString('\n')
	if err != nil || line != "event: response.created\n" {
		t.Fatalf("first line = %q, %v", line, err)
	}
	close(gate)
	rest, _ := io.ReadAll(reader)
	if !strings.Contains(string(rest), "response.completed") {
		t.Fatalf("stream tail = %q", rest)
	}

	h.backend.mu.Lock()
	req, body := h.backend.lastReq, string(h.backend.lastBody)
	h.backend.mu.Unlock()
	if req.URL.Path != "/backend-api/codex/responses" || req.Header.Get("Authorization") != "Bearer "+h.access {
		t.Fatalf("upstream path %q, authorization not the grant's access token", req.URL.Path)
	}
	if req.Header.Get("Cookie") != "" || req.Header.Get("Session_id") != "sess-1" || body != `{"model":"gpt-5","stream":true}` {
		t.Fatalf("upstream headers %v body %q", req.Header, body)
	}

	view := h.waitQuota(func(v quota.View) bool { return v.Observed })
	if len(view.Windows) != 1 || view.Windows[0].UsedPercent != 12 {
		t.Fatalf("quota view = %+v", view)
	}
	if got := testutil.ToFloat64(h.metrics.RelayRequests.WithLabelValues("ok", "2xx")); got != 1 {
		t.Fatalf("relay ok metric = %v", got)
	}
	logs := h.logText()
	if strings.Contains(logs, h.access) || strings.Contains(logs, jwt) {
		t.Fatal("a credential reached the logs")
	}
	if strings.Contains(logs, "actor/factory-homelab/session-1") {
		t.Fatalf("relay logged per-request attribution: %s", logs)
	}
	attrs := attribute.NewSet(waitSpan(t, exporter).Attributes...)
	if _, ok := attrs.Value("codex.upstream_request_id"); ok {
		t.Error("the upstream request ID reached the span")
	}
	for key, want := range map[string]string{"actor.subject": "actor/factory-homelab/session-1", "relay.outcome": "ok", "http.response.status_code": "200"} {
		if v, ok := attrs.Value(attribute.Key(key)); !ok || v.Emit() != want {
			t.Errorf("relay span %s = %q, want %q", key, v.Emit(), want)
		}
	}
}

// waitSpan returns the one exported span. A relay served over HTTP ends its
// span after the client has read the response.
func waitSpan(t *testing.T, exporter *tracetest.InMemoryExporter) tracetest.SpanStub {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if spans := exporter.GetSpans(); len(spans) > 0 {
			if len(spans) != 1 {
				t.Fatalf("got %d spans, want 1", len(spans))
			}
			return spans[0]
		}
		if time.Now().After(deadline) {
			t.Fatal("relay span never ended")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestRelaySetsReasoningEffort(t *testing.T) {
	h := newHarness(t, true)
	h.handler.ReasoningEffort = "xhigh"
	jwt := h.actorJWT()
	send := func(path, body, encoding string) map[string]any {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, h.relay.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+jwt)
		if encoding != "" {
			req.Header.Set("Content-Encoding", encoding)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		h.backend.mu.Lock()
		got := h.backend.lastBody
		h.backend.mu.Unlock()
		var out map[string]any
		if err := json.Unmarshal(got, &out); err != nil {
			return map[string]any{"raw": string(got)}
		}
		return out
	}
	// The effort replaces the sent one; the rest of the request is kept.
	got := send("/v1/responses", `{"model":"gpt-6-astra","reasoning":{"effort":"low","summary":"auto"},"stream":true}`, "")
	if r, _ := got["reasoning"].(map[string]any); r["effort"] != "xhigh" || r["summary"] != "auto" || got["model"] != "gpt-6-astra" || got["stream"] != true {
		t.Fatalf("upstream request = %v", got)
	}
	got = send("/v1/effort/high/responses", `{"model":"gpt-6.2-astra"}`, "")
	if r, _ := got["reasoning"].(map[string]any); r["effort"] != "high" {
		t.Fatalf("trial request = %v", got)
	}
	// A request without reasoning gains it.
	got = send("/v1/responses", `{"model":"gpt-6-astra","reasoning":null}`, "")
	if r, _ := got["reasoning"].(map[string]any); r["effort"] != "xhigh" {
		t.Fatalf("upstream request = %v", got)
	}
	// Compaction and compressed bodies are forwarded as sent.
	const compact = `{"model":"gpt-6-astra","reasoning":{"effort":"low"}}`
	if got = send("/v1/responses/compact", compact, ""); got["reasoning"].(map[string]any)["effort"] != "low" {
		t.Fatalf("compact request = %v", got)
	}
	if got = send("/v1/responses", compact, "zstd"); got["reasoning"].(map[string]any)["effort"] != "low" {
		t.Fatalf("encoded request = %v", got)
	}
}

func TestRelayRejectsActors(t *testing.T) {
	h := newHarness(t, true)
	expired := h.signer.Sign(t, fakes.ActorClaims(h.idp.URL, audience, "factory-homelab", "session-1", time.Now().Add(-time.Hour)))
	wrongAud := h.signer.Sign(t, fakes.ActorClaims(h.idp.URL, "other", "factory-homelab", "session-1", time.Now()))
	for name, jwt := range map[string]string{"missing": "", "expired": expired, "audience": wrongAud, "garbage": "x.y.z"} {
		t.Run(name, func(t *testing.T) {
			resp := h.post("/v1/responses", jwt)
			if resp.StatusCode != http.StatusUnauthorized || factoryError(t, resp)["factory_error"] != ErrActorUnauthenticated {
				t.Fatalf("status = %d", resp.StatusCode)
			}
		})
	}
	if h.backend.count() != 0 {
		t.Fatal("an unauthenticated request reached the backend")
	}
	if resp := h.post("/v1/files", h.actorJWT()); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unlisted path status = %d", resp.StatusCode)
	}
	if got := testutil.ToFloat64(h.metrics.ActorRejections.WithLabelValues(actorjwt.ReasonExpired)); got != 1 {
		t.Fatalf("expired rejections = %v", got)
	}
}

// Without a key set the broker cannot judge a token. A 401 would tell the
// actor that its token is bad.
func TestRelaysRefuseATokenWithoutItsKey(t *testing.T) {
	for _, tc := range []struct {
		name, reason, code, retryAfter string
		cold                           bool
		status                         int
	}{
		{"no key set yet", actorjwt.ReasonKeysUnavailable, ErrActorKeysUnavailable, "30", true, http.StatusServiceUnavailable},
		{"key not in the set", actorjwt.ReasonUnknownKey, ErrActorUnauthenticated, "", false, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			codex, claude := newHarness(t, true), newClaudeHarness(t, nil)
			sendCodex := func() *http.Response { return codex.post("/v1/responses", codex.actorJWT()) }
			sendClaude := func() *http.Response {
				rec := httptest.NewRecorder()
				claude.ServeHTTP(rec, claude.request(t, "/anthropic/v1/messages", claudeBody))
				return rec.Result()
			}
			if tc.cold {
				codex.idp.PublishJWKs()
				claude.idp.PublishJWKs()
			} else {
				if a, b := sendCodex().StatusCode, sendClaude().StatusCode; a != http.StatusOK || b != http.StatusOK {
					t.Fatalf("statuses with the key = %d and %d", a, b)
				}
				codex.signer, claude.signer = fakes.NewECSigner(t, "unpublished"), fakes.NewECSigner(t, "unpublished")
			}
			before := codex.backend.count() + int(claude.calls.Load())
			for relay, send := range map[string]func() *http.Response{"codex": sendCodex, "claude": sendClaude} {
				// The second request comes inside the verifier's refetch interval.
				for range 2 {
					resp := send()
					if resp.StatusCode != tc.status || resp.Header.Get("Retry-After") != tc.retryAfter {
						t.Errorf("%s status = %d, Retry-After %q", relay, resp.StatusCode, resp.Header.Get("Retry-After"))
					}
					if got := factoryError(t, resp)["factory_error"]; got != tc.code {
						t.Errorf("%s error = %q, want %q", relay, got, tc.code)
					}
				}
			}
			for relay, m := range map[string]*metrics.Metrics{"codex": codex.metrics, "claude": claude.Metrics} {
				if got := testutil.ToFloat64(m.ActorRejections.WithLabelValues(tc.reason)); got != 2 {
					t.Errorf("%s %s rejections = %v, want 2", relay, tc.reason, got)
				}
			}
			if after := codex.backend.count() + int(claude.calls.Load()); after != before {
				t.Errorf("%d refused requests reached a provider", after-before)
			}
		})
	}
}

func TestRelayDeadGrant(t *testing.T) {
	h := newHarness(t, false)
	resp := h.post("/responses", h.actorJWT())
	if resp.StatusCode != http.StatusUnauthorized || factoryError(t, resp)["factory_error"] != "codex_login_required" {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if h.backend.count() != 0 {
		t.Fatal("a request without a grant reached the backend")
	}
}

func TestRelayOverlappingRotationWaitsForDelayedWrite(t *testing.T) {
	for _, expired := range []bool{false, true} {
		t.Run(fmt.Sprintf("expired-%t", expired), func(t *testing.T) {
			h := newHarness(t, true)
			// Another broker consumed the token and has yet to persist its
			// successful rotation. Hold that write until after repeated calls.
			rotated := h.auth.Rotate()
			st := &store.SecretStore{Client: h.client, Namespace: "factory", NamePrefix: "factory-broker-grant-"}
			if expired {
				g, err := st.LoadGrant("codex-primary")
				if err != nil {
					t.Fatal(err)
				}
				g.TokenBundle.ExpiresAt = time.Now().Add(-time.Minute)
				if err := st.SaveGrant(g); err != nil {
					t.Fatal(err)
				}
			} else {
				h.backend.set(func(b *backend) { b.accepts = func(token string) bool { return token != h.access } })
			}
			for i := 0; i < 3; i++ {
				resp := h.post("/v1/responses", h.actorJWT())
				if resp.StatusCode != http.StatusServiceUnavailable || factoryError(t, resp)["factory_error"] != ErrGrantUnavailable {
					t.Fatalf("overlapping rotation response status = %d, want codex_grant_unavailable", resp.StatusCode)
				}
				if resp.Header.Get("Retry-After") == "" {
					t.Fatal("reconciliation did not advertise a transient retry")
				}
			}
			if h.auth.RefreshCalls() != 2 {
				t.Fatalf("provider calls = %d, want one attempt and one retry", h.auth.RefreshCalls())
			}
			if expired && h.backend.count() != 0 {
				t.Fatal("expired credential reached the backend")
			}
			if testutil.ToFloat64(h.metrics.GrantState.WithLabelValues("codex-primary", "login_required")) != 0 {
				t.Fatal("overlapping rotation reported login_required")
			}
			if testutil.ToFloat64(h.metrics.GrantState.WithLabelValues("codex-primary", "refresh_blocked")) != 1 {
				t.Fatal("overlapping rotation did not expose the operator state")
			}
			g, err := st.LoadGrant("codex-primary")
			if err != nil {
				t.Fatal(err)
			}
			g.LastRefresh = time.Now().UTC()
			g.TokenBundle.RefreshToken = rotated
			g.TokenBundle.ExpiresAt = time.Now().Add(5 * 24 * time.Hour)
			g.TokenBundle.AccessToken = fakes.AccessToken("acct-1", g.TokenBundle.ExpiresAt, "replacement")
			if err := st.SaveGrant(g); err != nil {
				t.Fatal(err)
			}
			resp := h.post("/v1/responses", h.actorJWT())
			if resp.StatusCode != http.StatusOK || h.auth.RefreshCalls() != 2 {
				t.Fatalf("delayed write did not restore relay serving: status %d", resp.StatusCode)
			}
			if testutil.ToFloat64(h.metrics.GrantState.WithLabelValues("codex-primary", "refresh_blocked")) != 0 {
				t.Fatal("delayed write did not clear the operator state")
			}
		})
	}
}

func TestRelayUpstreamUnauthorizedRefreshesOnce(t *testing.T) {
	h := newHarness(t, true)
	h.backend.set(func(b *backend) { b.accepts = func(token string) bool { return token != h.access } })
	resp := h.post("/v1/responses", h.actorJWT())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status after forced refresh = %d", resp.StatusCode)
	}
	if h.auth.RefreshCalls() != 1 || h.backend.count() != 2 {
		t.Fatalf("refresh calls %d, backend calls %d", h.auth.RefreshCalls(), h.backend.count())
	}

	// A backend 401 with a revoked refresh token: the grant is dead.
	h2 := newHarness(t, true)
	h2.backend.set(func(b *backend) { b.accepts = func(string) bool { return false } })
	h2.auth.Revoke()
	resp = h2.post("/v1/responses", h2.actorJWT())
	if resp.StatusCode != http.StatusUnauthorized || factoryError(t, resp)["factory_error"] != "codex_login_required" {
		t.Fatalf("dead grant status = %d", resp.StatusCode)
	}

	// A backend that refuses even the refreshed token: not proof of a
	// dead grant.
	h3 := newHarness(t, true)
	h3.backend.set(func(b *backend) { b.accepts = func(string) bool { return false } })
	resp = h3.post("/v1/responses", h3.actorJWT())
	if resp.StatusCode != http.StatusServiceUnavailable || factoryError(t, resp)["factory_error"] != ErrGrantUnavailable {
		t.Fatalf("refused refreshed token status = %d", resp.StatusCode)
	}
}

func TestRelayTransientRefreshFailureIsUnavailable(t *testing.T) {
	h := newHarness(t, true)
	h.backend.set(func(b *backend) { b.accepts = func(token string) bool { return token != h.access } })
	h.auth.FailTransiently(true)
	resp := h.post("/v1/responses", h.actorJWT())
	if resp.StatusCode != http.StatusServiceUnavailable || factoryError(t, resp)["factory_error"] != ErrGrantUnavailable {
		t.Fatalf("transient refresh failure status = %d", resp.StatusCode)
	}
	if testutil.ToFloat64(h.metrics.GrantState.WithLabelValues("codex-primary", "login_required")) != 0 {
		t.Fatal("a transient failure reported login_required")
	}
}

func recordRelaySpans(t *testing.T, tracing bool) *tracetest.SpanRecorder {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	sampler := sdktrace.NeverSample()
	if tracing {
		sampler = sdktrace.AlwaysSample()
	}
	provider := sdktrace.NewTracerProvider(sdktrace.WithSampler(sampler), sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() { otel.SetTracerProvider(previous); _ = provider.Shutdown(context.Background()) })
	return recorder
}

func TestRelayUpstreamFailureSpan(t *testing.T) {
	h := newHarness(t, true)
	recorder := recordRelaySpans(t, true)
	h.backend.set(func(b *backend) {
		b.respond = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Request-Id", "req-failed")
			w.WriteHeader(http.StatusBadGateway)
		}
	})
	resp := h.post("/v1/responses", h.actorJWT())
	h.relay.Close()
	spans := recorder.Ended()
	if resp.StatusCode != http.StatusBadGateway || len(spans) != 1 || spans[0].Status().Code != codes.Error {
		t.Fatalf("status %d, spans %v", resp.StatusCode, spans)
	}
	attrs := map[string]string{}
	for _, attr := range spans[0].Attributes() {
		attrs[string(attr.Key)] = attr.Value.Emit()
	}
	if attrs["relay.outcome"] != "upstream_error" || strings.Contains(fmt.Sprint(attrs), "req-failed") || attrs["http.response.status_code"] != "502" {
		t.Errorf("span attributes %v", attrs)
	}
}

// The text of a failed request holds the caller's query, and it can hold
// bytes of the backend's answer.
func TestRelayUpstreamFailureKeepsOnlyTheErrorType(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	garbled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_, _ = io.WriteString(conn, "private-answer\r\n\r\n")
	}))
	defer garbled.Close()
	for _, tc := range []struct{ name, upstream, errorType string }{
		{"no connection", closed.URL, "*net.OpError"},
		{"answer is not HTTP", garbled.URL, ""},
	} {
		for _, tracing := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, tracing=%t", tc.name, tracing), func(t *testing.T) {
				h := newHarness(t, true)
				h.handler.Upstream = tc.upstream
				recorder := recordRelaySpans(t, tracing)
				resp := h.post("/v1/responses?client=private-query", h.actorJWT())
				if resp.StatusCode != http.StatusBadGateway || factoryError(t, resp)["factory_error"] != ErrUpstreamUnreachable {
					t.Fatalf("status %d", resp.StatusCode)
				}
				h.relay.Close()
				log := h.logText()
				if got := strings.Contains(log, `"msg":"codex upstream request failed","error_type":"`+tc.errorType); got == tracing {
					t.Errorf("log has the failure = %t: %s", got, log)
				}
				spans := fmt.Sprint(tracetest.SpanStubsFromReadOnlySpans(recorder.Ended()))
				if got := strings.Contains(spans, `"error.type":"`+tc.errorType); got != tracing {
					t.Errorf("span lacks error type %s: %s", tc.errorType, spans)
				}
				if strings.Contains(log+spans, "private-") {
					t.Errorf("the failure's text was kept: %s %s", log, spans)
				}
			})
		}
	}
}

func TestRelayRejectedGrantDiagnostics(t *testing.T) {
	for _, tracing := range []bool{false, true} {
		t.Run(fmt.Sprintf("tracing=%t", tracing), func(t *testing.T) {
			h := newHarness(t, true)
			h.backend.set(func(b *backend) { b.accepts = func(string) bool { return false } })
			h.auth.FailTransiently(true)
			recorder := recordRelaySpans(t, tracing)
			resp := h.post("/v1/responses", h.actorJWT())
			if factoryError(t, resp)["factory_error"] != ErrGrantUnavailable || resp.StatusCode != http.StatusServiceUnavailable || h.auth.RefreshCalls() != 1 {
				t.Fatalf("status %d, refreshes %d", resp.StatusCode, h.auth.RefreshCalls())
			}
			h.relay.Close()
			if tracing {
				spans := recorder.Ended()
				if len(spans) != 1 {
					t.Fatalf("ended spans = %d", len(spans))
				}
				s := spans[0]
				grantFailures := 0
				for _, event := range s.Events() {
					if event.Name == "grant.failure" {
						grantFailures++
					}
				}
				if s.Name() != "codex.relay" || grantFailures != 1 || s.Status().Code != codes.Error {
					t.Errorf("grant diagnostics: %v, status %v", s.Events(), s.Status())
				}
			}
			for _, message := range []string{"codex grant refresh after backend 401 failed", "tokenbroker refresh failed"} {
				if strings.Contains(h.logs.String(), message) == tracing {
					t.Errorf("unexpected log presence for %q", message)
				}
			}
		})
	}
}

// leavingCaller closes the actor's request just before the relay asks the
// grant for a token, or for a new one after a refusal.
type leavingCaller struct {
	TokenSource
	leave     context.CancelFunc
	atRefusal bool
}

func (l leavingCaller) AccessToken(ctx context.Context) (grant.Token, error) {
	if !l.atRefusal {
		l.leave()
	}
	return l.TokenSource.AccessToken(ctx)
}

func (l leavingCaller) RefreshRejected(ctx context.Context, rejected string) (grant.Token, error) {
	l.leave()
	return l.TokenSource.RefreshRejected(ctx, rejected)
}

func TestRelayActorThatLeavesIsNoGrantFailure(t *testing.T) {
	for _, atRefusal := range []bool{false, true} {
		t.Run(fmt.Sprintf("atRefusal=%t", atRefusal), func(t *testing.T) {
			h := newHarness(t, true)
			h.backend.set(func(b *backend) { b.accepts = func(string) bool { return false } })
			recorder := recordRelaySpans(t, true)
			ctx, leave := context.WithCancel(context.Background())
			defer leave()
			h.handler.Tokens = leavingCaller{h.handler.Tokens, leave, atRefusal}
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{}`)).WithContext(ctx)
			req.Header.Set("Authorization", "Bearer "+h.actorJWT())
			rec := httptest.NewRecorder()
			h.handler.ServeHTTP(rec, req)
			if got := testutil.ToFloat64(h.metrics.RelayRequests.WithLabelValues("client_canceled", "4xx")); got != 1 || rec.Body.Len() != 0 {
				t.Errorf("client_canceled = %v, answer %q", got, rec.Body)
			}
			if h.auth.RefreshCalls() != 0 {
				t.Errorf("%d refreshes for an actor that left", h.auth.RefreshCalls())
			}
			for _, state := range []string{"error", "login_required", "missing", "refresh_blocked"} {
				if testutil.ToFloat64(h.metrics.GrantState.WithLabelValues("codex-primary", state)) != 0 {
					t.Errorf("grant state is %s", state)
				}
			}
			for _, span := range recorder.Ended() {
				for _, event := range span.Events() {
					if event.Name == "grant.failure" {
						t.Errorf("span %s has a grant failure", span.Name())
					}
				}
			}
		})
	}
}

func TestRelayRefusesUpstreamRedirects(t *testing.T) {
	h := newHarness(t, true)
	var followed atomic.Int64
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { followed.Add(1) }))
	t.Cleanup(other.Close)
	calls := 0
	for _, status := range []int{301, 302, 303, 307, 308} {
		h.backend.set(func(b *backend) {
			b.respond = func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL+r.URL.Path, status) }
		})
		for path, method := range map[string]string{"/v1/responses": http.MethodPost, "/v1/models": http.MethodGet} {
			calls++
			req, err := http.NewRequest(method, h.relay.URL+path, strings.NewReader(`{"model":"gpt-5"}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+h.actorJWT())
			resp, err := http.DefaultTransport.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != http.StatusBadGateway || resp.Header.Get("Location") != "" {
				t.Errorf("%s answered with %d gave the actor status %d and location %q, want 502 without one", path, status, resp.StatusCode, resp.Header.Get("Location"))
			} else if got := factoryError(t, resp)["factory_error"]; got != ErrUpstream {
				t.Errorf("%s answered with %d gave error %q, want %q", path, status, got, ErrUpstream)
			}
			resp.Body.Close()
		}
	}
	if got := followed.Load(); got != 0 {
		t.Errorf("the relay sent %d requests to the redirect target", got)
	}
	if got := h.backend.count(); got != calls {
		t.Errorf("the backend got %d requests, want %d", got, calls)
	}
	if got := testutil.ToFloat64(h.metrics.RelayRequests.WithLabelValues("upstream_error", "5xx")); got != float64(calls) {
		t.Errorf("upstream_error metric = %v, want %d", got, calls)
	}
}

func TestRelayConcurrentUnauthorizedShareOneRefresh(t *testing.T) {
	h := newHarness(t, true)
	h.backend.set(func(b *backend) { b.accepts = func(token string) bool { return token != h.access } })
	h.auth.SetDelay(50 * time.Millisecond)
	const callers = 8
	jwt := h.actorJWT()
	codes := make([]int, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodPost, h.relay.URL+"/v1/responses", strings.NewReader(`{}`))
			req.Header.Set("Authorization", "Bearer "+jwt)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			codes[i] = resp.StatusCode
		}(i)
	}
	wg.Wait()
	for i, code := range codes {
		if code != http.StatusOK {
			t.Fatalf("caller %d status = %d", i, code)
		}
	}
	if h.auth.RefreshCalls() != 1 {
		t.Fatalf("refresh calls = %d, want 1", h.auth.RefreshCalls())
	}
}

func TestRelayLimits(t *testing.T) {
	h := newHarness(t, true)
	gate := make(chan struct{})
	h.backend.set(func(b *backend) {
		b.respond = func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-gate // a stream that goes silent
		}
	})
	defer close(gate)
	rl := h.relayHandler()
	rl.StreamIdleTimeout = 100 * time.Millisecond
	rl.MaxConcurrent = 1
	rl.MaxRequestBytes = 1 << 10

	first := make(chan *http.Response, 1)
	go func() { first <- h.post("/v1/responses", h.actorJWT()) }()
	// The first request holds the only slot until its stream idles out.
	deadline := time.Now().Add(5 * time.Second)
	for h.backend.count() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	busy := h.post("/v1/responses", h.actorJWT())
	if busy.StatusCode != http.StatusServiceUnavailable || factoryError(t, busy)["factory_error"] != ErrRelayBusy {
		t.Fatalf("over-capacity status = %d", busy.StatusCode)
	}
	resp := <-first
	start := time.Now()
	_, _ = io.ReadAll(resp.Body)
	if time.Since(start) > 3*time.Second {
		t.Fatal("idle stream was not cut off")
	}
	if got := testutil.ToFloat64(h.metrics.RelayRequests.WithLabelValues("upstream_stream_error", "2xx")); got != 1 {
		t.Fatalf("idle stream metric = %v", got)
	}

	req, _ := http.NewRequest(http.MethodPost, h.relay.URL+"/v1/responses", strings.NewReader(strings.Repeat("x", 2<<10)))
	req.Header.Set("Authorization", "Bearer "+h.actorJWT())
	big, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer big.Body.Close()
	if big.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status = %d", big.StatusCode)
	}
}

// Use a real HTTP transport with no overall client timeout: only the relay
// can release these reads. Each case also runs with actor cancellation and
// a long body timeout so cancellation cannot be mistaken for the watchdog.
func TestRelayErrorBodiesBounded(t *testing.T) {
	for _, tc := range []struct {
		name        string
		statuses    []int
		stalled     []bool
		prefix      string
		trickle     bool
		quota       bool
		wantStatus  int
		wantCode    string
		wantRefresh int
	}{
		{name: "initial_401", statuses: []int{401, 200}, stalled: []bool{true, false}, wantStatus: 200, wantRefresh: 1},
		{name: "retried_401", statuses: []int{401, 401}, stalled: []bool{false, true}, wantStatus: 503, wantCode: ErrGrantUnavailable, wantRefresh: 1},
		{name: "both_401", statuses: []int{401, 401}, stalled: []bool{true, true}, wantStatus: 503, wantCode: ErrGrantUnavailable, wantRefresh: 1},
		{name: "429", statuses: []int{429}, stalled: []bool{true}, wantStatus: 502, wantCode: ErrUpstreamUnreachable},
		{name: "retried_429", statuses: []int{401, 429}, stalled: []bool{false, true}, wantStatus: 502, wantCode: ErrUpstreamUnreachable, wantRefresh: 1},
		{name: "quota_429", statuses: []int{429}, stalled: []bool{true}, quota: true, wantStatus: 429, wantCode: ErrQuotaExhausted},
		{name: "quota_body_429", statuses: []int{429}, stalled: []bool{true}, prefix: `{"error":{"type":"usage_limit_reached"}}`, wantStatus: 429, wantCode: ErrQuotaExhausted},
		{name: "partial_429", statuses: []int{429}, stalled: []bool{true}, prefix: `{"error":`, wantStatus: 502, wantCode: ErrUpstreamUnreachable},
		{name: "trickling_401", statuses: []int{401, 200}, stalled: []bool{true, false}, trickle: true, wantStatus: 200, wantRefresh: 1},
		{name: "trickling_429", statuses: []int{429}, stalled: []bool{true}, trickle: true, wantStatus: 502, wantCode: ErrUpstreamUnreachable},
		{name: "streamed_500", statuses: []int{500}, stalled: []bool{true}, wantStatus: 500},
	} {
		for _, actorCancel := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/cancel=%t", tc.name, actorCancel), func(t *testing.T) {
				h := newHarness(t, true)
				rl := h.relayHandler()
				rl.MaxConcurrent = 1
				rl.StreamIdleTimeout = 100 * time.Millisecond
				if actorCancel {
					rl.StreamIdleTimeout = 5 * time.Second
				}
				stalled := make(chan struct{}, 2)
				canceled := make(chan struct{}, 2)
				h.backend.set(func(b *backend) {
					b.respond = func(w http.ResponseWriter, r *http.Request) {
						if r.URL.Query().Has("probe") {
							sse(w, nil)
							return
						}
						attempt := b.count() - 1
						if attempt >= len(tc.statuses) {
							t.Error("unexpected extra backend attempt")
							w.WriteHeader(http.StatusInternalServerError)
							return
						}
						if tc.statuses[attempt] == http.StatusOK {
							// A retry after a timed-out drain must still support
							// a stream lasting several idle intervals.
							w.Header().Set("Content-Type", "text/event-stream")
							for i := 0; i < 12; i++ {
								fmt.Fprint(w, "data: {}\n\n")
								w.(http.Flusher).Flush()
								select {
								case <-r.Context().Done():
									return
								case <-time.After(25 * time.Millisecond):
								}
							}
							fmt.Fprint(w, "event: response.completed\ndata: {}\n\n")
							return
						}
						if tc.quota {
							w.Header().Set("x-codex-rate-limit-reached-type", "primary")
						}
						w.WriteHeader(tc.statuses[attempt])
						if !tc.stalled[attempt] {
							return
						}
						fmt.Fprint(w, tc.prefix)
						w.(http.Flusher).Flush()
						stalled <- struct{}{}
						ticker := time.NewTicker(10 * time.Millisecond)
						defer ticker.Stop()
						for {
							select {
							case <-r.Context().Done():
								canceled <- struct{}{}
								return
							case <-ticker.C:
								if tc.trickle {
									fmt.Fprint(w, " ")
									w.(http.Flusher).Flush()
								}
							}
						}
					}
				})
				jwt := h.actorJWT()
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				request := func(ctx context.Context, path string) *http.Request {
					r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`)).WithContext(ctx)
					r.Header.Set("Authorization", "Bearer "+jwt)
					return r
				}
				wait := func(ch <-chan struct{}, what string) {
					t.Helper()
					select {
					case <-ch:
					case <-time.After(2 * time.Second):
						t.Fatalf("timed out waiting for %s", what)
					}
				}
				rec := httptest.NewRecorder()
				done := make(chan struct{})
				go func() {
					rl.ServeHTTP(rec, request(ctx, "/v1/responses"))
					close(done)
				}()
				wait(stalled, "error body headers")
				busy := httptest.NewRecorder()
				rl.ServeHTTP(busy, request(ctx, "/v1/responses?probe"))
				if busy.Code != http.StatusServiceUnavailable || !strings.Contains(busy.Body.String(), ErrRelayBusy) {
					t.Fatalf("request did not hold the slot: %d %s", busy.Code, busy.Body.String())
				}
				wantRefresh := tc.wantRefresh
				wantCanceled := 0
				for _, stalls := range tc.stalled {
					if stalls {
						wantCanceled++
					}
				}
				if actorCancel {
					wantCanceled = 1
					if tc.stalled[0] {
						wantRefresh = 0
					}
					cancel()
				}
				wait(done, "handler completion and slot release")
				for i := 0; i < wantCanceled; i++ {
					wait(canceled, "upstream cancellation")
				}
				if h.auth.RefreshCalls() != wantRefresh {
					t.Fatalf("refresh calls = %d, want %d", h.auth.RefreshCalls(), wantRefresh)
				}
				if !actorCancel {
					if rec.Code != tc.wantStatus || (tc.wantCode != "" && !strings.Contains(rec.Body.String(), tc.wantCode)) {
						t.Fatalf("response = %d %s, want %d %s", rec.Code, rec.Body.String(), tc.wantStatus, tc.wantCode)
					}
					if tc.wantStatus == http.StatusOK && !strings.Contains(rec.Body.String(), "response.completed") {
						t.Fatal("active retry stream was cut short")
					}
				} else if tc.statuses[0] != http.StatusInternalServerError {
					if got := testutil.ToFloat64(h.metrics.RelayRequests.WithLabelValues("client_canceled", "4xx")); got != 1 {
						t.Fatalf("client cancellation metric = %v", got)
					}
				}
				if got := len(rl.slots); got != 0 {
					t.Fatalf("held slots = %d, want 0", got)
				}
				probeCtx, stopProbe := context.WithTimeout(context.Background(), 2*time.Second)
				defer stopProbe()
				probe := httptest.NewRecorder()
				rl.ServeHTTP(probe, request(probeCtx, "/v1/responses?probe"))
				if probe.Code != http.StatusOK || !strings.Contains(probe.Body.String(), "response.completed") {
					t.Fatalf("capacity was not reusable: %d %s", probe.Code, probe.Body.String())
				}
			})
		}
	}
}

func TestRelayQuota(t *testing.T) {
	h := newHarness(t, true)
	reset := time.Now().Add(2 * time.Hour).Truncate(time.Second)
	h.backend.set(func(b *backend) {
		b.respond = func(w http.ResponseWriter, r *http.Request) {
			quotaHeaders(w, 100, reset)
			w.Header().Set("x-codex-rate-limit-reached-type", "primary")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"type":"usage_limit_reached","message":"limit"}}`))
		}
	})
	resp := h.post("/v1/responses", h.actorJWT())
	body := factoryError(t, resp)
	if resp.StatusCode != http.StatusTooManyRequests || body["factory_error"] != ErrQuotaExhausted || body["resets_at"] != reset.UTC().Format(time.RFC3339) {
		t.Fatalf("quota response = %d %v", resp.StatusCode, body)
	}
	// A Retry-After would make Codex sleep until the window resets.
	if got := resp.Header.Get("Retry-After"); got != "" {
		t.Fatalf("quota response Retry-After = %q, want none", got)
	}
	// The observation now blocks without calling the backend.
	h.waitQuota(func(v quota.View) bool { return v.Exhausted })
	calls := h.backend.count()
	resp = h.post("/v1/responses", h.actorJWT())
	if resp.StatusCode != http.StatusTooManyRequests || factoryError(t, resp)["factory_error"] != ErrQuotaExhausted || h.backend.count() != calls {
		t.Fatalf("pre-check status = %d, backend calls %d -> %d", resp.StatusCode, calls, h.backend.count())
	}
	if got := resp.Header.Get("Retry-After"); got != "" {
		t.Fatalf("pre-check Retry-After = %q, want none", got)
	}
	if got := testutil.ToFloat64(h.metrics.RelayRequests.WithLabelValues("quota_exhausted", "4xx")); got != 2 {
		t.Fatalf("quota metric = %v", got)
	}
}

// A full window the backend still serves is not a block: the account can
// carry a redeemed reset the window headers do not show.
func TestRelayFullWindowStillAllowed(t *testing.T) {
	h := newHarness(t, true)
	reset := time.Now().Add(2 * time.Hour).Truncate(time.Second)
	h.backend.set(func(b *backend) {
		b.respond = func(w http.ResponseWriter, r *http.Request) {
			quotaHeaders(w, 100, reset)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\"}\n\n")
		}
	})
	for i := 0; i < 2; i++ {
		resp := h.post("/v1/responses", h.actorJWT())
		_, _ = io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d status = %d", i, resp.StatusCode)
		}
		h.waitQuota(func(v quota.View) bool { return v.Observed })
	}
	if got := h.backend.count(); got != 2 {
		t.Fatalf("backend calls = %d, want 2", got)
	}
}

// A usage-limit refusal blocks locally, but one request per probe interval
// goes upstream so a lifted limit is noticed before the window resets.
func TestRelayQuotaProbe(t *testing.T) {
	h := newHarness(t, true)
	var offset atomic.Int64
	h.handler.Now = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
	h.handler.QuotaProbeInterval = 30 * time.Minute
	reset := time.Now().Add(48 * time.Hour).Truncate(time.Second)
	var lifted atomic.Bool
	h.backend.set(func(b *backend) {
		b.respond = func(w http.ResponseWriter, r *http.Request) {
			if lifted.Load() {
				sse(w, nil)
				return
			}
			quotaHeaders(w, 100, reset)
			w.Header().Set("x-codex-rate-limit-reached-type", "primary")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"type":"usage_limit_reached"}}`))
		}
	})
	status := func() int {
		resp := h.post("/v1/responses", h.actorJWT())
		_, _ = io.ReadAll(resp.Body)
		return resp.StatusCode
	}
	if got := status(); got != http.StatusTooManyRequests {
		t.Fatalf("first status = %d", got)
	}
	h.waitQuota(func(v quota.View) bool { return v.Exhausted })

	// Inside the interval the block holds without calling the backend.
	offset.Store(int64(29 * time.Minute))
	if got := status(); got != http.StatusTooManyRequests || h.backend.count() != 1 {
		t.Fatalf("blocked status = %d, backend calls = %d", got, h.backend.count())
	}

	// After it, one probe reaches the backend; a refusal blocks again.
	offset.Store(int64(31 * time.Minute))
	if got := status(); got != http.StatusTooManyRequests || h.backend.count() != 2 {
		t.Fatalf("probe status = %d, backend calls = %d", got, h.backend.count())
	}
	if got := status(); got != http.StatusTooManyRequests || h.backend.count() != 2 {
		t.Fatalf("after probe status = %d, backend calls = %d", got, h.backend.count())
	}

	// The next probe finds the limit lifted, and its reading ends the block.
	lifted.Store(true)
	offset.Store(int64(62 * time.Minute))
	if got := status(); got != http.StatusOK {
		t.Fatalf("lifted probe status = %d", got)
	}
	h.waitQuota(func(v quota.View) bool { return !v.Exhausted })
	if got := status(); got != http.StatusOK || h.backend.count() != 4 {
		t.Fatalf("after lift status = %d, backend calls = %d", got, h.backend.count())
	}
}

// The connector's quota read follows the pre-check, ends at the window's
// reset and never spends the relay's probe.
func TestRelayQuotaStatus(t *testing.T) {
	h := newHarness(t, true)
	var offset atomic.Int64
	h.handler.Now = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
	h.handler.QuotaProbeInterval = 30 * time.Minute
	read := func() QuotaStatus {
		t.Helper()
		rec := httptest.NewRecorder()
		h.handler.QuotaHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/codex/quota", nil))
		var out QuotaStatus
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("quota read = %d %s", rec.Code, rec.Body)
		}
		return out
	}
	if got := read(); got != (QuotaStatus{}) {
		t.Fatalf("before any reading = %+v", got)
	}
	reset := time.Now().Add(48 * time.Hour).Truncate(time.Second)
	h.backend.set(func(b *backend) {
		b.respond = func(w http.ResponseWriter, r *http.Request) {
			quotaHeaders(w, 100, reset)
			w.Header().Set("x-codex-rate-limit-reached-type", "primary")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"type":"usage_limit_reached"}}`))
		}
	})
	resp := h.post("/v1/responses", h.actorJWT())
	_, _ = io.ReadAll(resp.Body)
	view := h.waitQuota(func(v quota.View) bool { return v.Exhausted })
	got := read()
	if !got.Exhausted || got.ResetsAt != reset.UTC().Format(time.RFC3339) || got.ReceivedAt != view.ReceivedAt.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("exhausted read = %+v", got)
	}

	// Past the probe interval the read still reports the block, and the
	// next relayed request is still the probe.
	offset.Store(int64(31 * time.Minute))
	if got := read(); !got.Exhausted {
		t.Fatalf("read past the probe interval = %+v", got)
	}
	resp = h.post("/v1/responses", h.actorJWT())
	_, _ = io.ReadAll(resp.Body)
	if h.backend.count() != 2 {
		t.Fatalf("backend calls = %d, want the probe to reach it", h.backend.count())
	}

	// After the window resets, the same reading refuses nothing.
	offset.Store(int64(49 * time.Hour))
	if got := read(); got.Exhausted || got.ResetsAt != "" || got.ReceivedAt == "" {
		t.Fatalf("read after reset = %+v", got)
	}
}

func TestRelayPassesThroughTransient429(t *testing.T) {
	h := newHarness(t, true)
	h.backend.set(func(b *backend) {
		b.respond = func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"type":"rate_limit_exceeded"}}`))
		}
	})
	resp := h.post("/v1/responses", h.actorJWT())
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(body), "rate_limit_exceeded") {
		t.Fatalf("transient 429 = %d %s", resp.StatusCode, body)
	}
}

// A server ReadTimeout bounds the request upload only: a stream that runs
// longer than it must arrive whole.
func TestRelayStreamOutlivesServerReadTimeout(t *testing.T) {
	h := newHarness(t, true)
	h.handler.StreamIdleTimeout = 250 * time.Millisecond
	h.backend.set(func(b *backend) {
		b.respond = func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			flusher := w.(http.Flusher)
			for i := 0; i < 8; i++ {
				fmt.Fprintf(w, "data: {\"n\":%d}\n\n", i)
				flusher.Flush()
				time.Sleep(100 * time.Millisecond)
			}
			fmt.Fprint(w, "event: response.completed\ndata: {}\n\n")
		}
	})
	srv := httptest.NewUnstartedServer(h.handler)
	srv.Config.ReadTimeout = 200 * time.Millisecond
	srv.Start()
	t.Cleanup(srv.Close)

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/responses", strings.NewReader(`{"stream":true}`))
	req.Header.Set("Authorization", "Bearer "+h.actorJWT())
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("stream read: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 4*srv.Config.ReadTimeout {
		t.Fatalf("stream took %v; the test needs it to outlive ReadTimeout", elapsed)
	}
	if !strings.Contains(string(body), `{"n":7}`) || !strings.Contains(string(body), "response.completed") {
		t.Fatalf("stream cut short: %q", body)
	}
	if got := testutil.ToFloat64(h.metrics.RelayRequests.WithLabelValues("ok", "2xx")); got != 1 {
		t.Fatalf("relay ok metric = %v", got)
	}
}

// An actor that stops reading keeps its connection open. Only a deadline on
// the write ends the stream and frees the slot.
func TestRelayFreesTheSlotOfAStalledReader(t *testing.T) {
	h := newHarness(t, true)
	h.handler.MaxConcurrent = 1
	h.handler.StreamIdleTimeout = 200 * time.Millisecond
	h.backend.set(func(b *backend) {
		b.respond = func(w http.ResponseWriter, _ *http.Request) {
			for chunk := make([]byte, 64<<10); ; {
				if _, err := w.Write(chunk); err != nil {
					return
				}
			}
		}
	})
	if stalled := h.post("/v1/responses", h.actorJWT()); stalled.StatusCode != http.StatusOK {
		t.Fatalf("stalled reader status = %d", stalled.StatusCode)
	}
	h.backend.set(func(b *backend) { b.respond = nil })
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if h.post("/v1/responses", h.actorJWT()).StatusCode == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the reader that stopped still holds the only slot")
		}
	}
	if got := testutil.ToFloat64(h.metrics.RelayRequests.WithLabelValues("client_stalled", "2xx")); got != 1 {
		t.Fatalf("client_stalled metric = %v, want 1", got)
	}
}

// Codex closes its connection at the last event, and the provider can end the
// response later.
func TestRelayCountsAResponseClosedAtItsLastEventAsOK(t *testing.T) {
	h := newHarness(t, true)
	h.backend.set(func(b *backend) {
		b.respond = func(w http.ResponseWriter, r *http.Request) {
			sse(w, nil)
			<-r.Context().Done()
		}
	})
	resp := h.post("/v1/responses", h.actorJWT())
	for lines := bufio.NewScanner(resp.Body); ; {
		if !lines.Scan() {
			t.Fatalf("the stream ended before its last event: %v", lines.Err())
		}
		if strings.Contains(lines.Text(), `{"type":"response.completed"}`) {
			break
		}
	}
	resp.Body.Close()
	requests := h.metrics.RelayRequests
	for deadline := time.Now().Add(5 * time.Second); testutil.CollectAndCount(requests) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the relay never finished the request")
		}
	}
	if got := testutil.ToFloat64(requests.WithLabelValues("ok", "2xx")); got != 1 {
		t.Fatalf("ok metric = %v, want 1; logs: %s", got, h.logText())
	}
}

func TestStreamResponseOutcomeWhenTheReadFails(t *testing.T) {
	const partial = "data: {\"type\":\"response.output_text.delta\"}\n\n"
	for _, tc := range []struct {
		name, body   string
		claude, left bool // left: the actor closed its connection
		want         string
	}{
		{"actor leaves at the last event", partial + "data: {\"type\":\"response.completed\"}\n\n", false, true, "ok"},
		{"actor leaves at an incomplete response", "data: {\"type\":\"response.incomplete\"}\n\n", false, true, "ok"},
		{"actor leaves at a failure", partial + "data: {\"type\":\"response.failed\"}\n\n", false, true, "provider_stream_error"},
		{"actor leaves before the last event", partial, false, true, "client_canceled"},
		{"provider stops before the last event", partial, false, false, "upstream_stream_error"},
		{"Claude Code leaves at the last event", "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n", true, true, "ok"},
		{"Claude Code leaves before the last event", "event: ping\ndata: {\"type\":\"ping\"}\n\n", true, true, "client_canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.left {
				cancel()
			}
			resp := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(io.MultiReader(strings.NewReader(tc.body), iotest.ErrReader(context.Canceled)))}
			observer := &tokenObserver{claude: tc.claude, sse: true, traceOnly: true, onUsage: func(TokenUsage) {}}
			got := streamResponse(ctx, httptest.NewRecorder(), resp, slog.New(slog.DiscardHandler), "test", time.Minute, observer)
			if got != (outcome{tc.want, http.StatusOK}) {
				t.Errorf("outcome = %+v, want %s", got, tc.want)
			}
		})
	}
}

// deadlineWriter fails the test for a write that has no deadline.
type deadlineWriter struct {
	*httptest.ResponseRecorder
	t        *testing.T
	deadline time.Time
	writes   int
}

func (w *deadlineWriter) SetWriteDeadline(d time.Time) error { w.deadline = d; return nil }

func (w *deadlineWriter) check(call string) {
	w.t.Helper()
	w.writes++
	if left := time.Until(w.deadline); left <= 0 || left > time.Hour {
		w.t.Errorf("%s has %v left, want up to an hour", call, left)
	}
}

func (w *deadlineWriter) Write(p []byte) (int, error) {
	w.check("write")
	return w.ResponseRecorder.Write(p)
}

func (w *deadlineWriter) FlushError() error {
	w.check("flush")
	return nil
}

func TestStreamResponseSetsAndClearsWriteDeadlines(t *testing.T) {
	w := &deadlineWriter{ResponseRecorder: httptest.NewRecorder(), t: t}
	resp := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("data: {}\n\n"))}
	if got := streamResponse(context.Background(), w, resp, nil, "codex", time.Hour, nil); got.name != "ok" {
		t.Fatalf("outcome = %+v", got)
	}
	if w.writes < 2 || w.Body.String() != "data: {}\n\n" {
		t.Fatalf("%d writes and flushes gave body %q", w.writes, w.Body)
	}
	if !w.deadline.IsZero() {
		t.Fatal("the deadline reaches the next request on the connection")
	}
}

func TestActorCapacity(t *testing.T) {
	h := newHarness(t, true)
	h.handler.MaxConcurrentPerActor = 1
	gate := make(chan struct{})
	defer close(gate)
	h.backend.set(func(b *backend) { b.respond = func(w http.ResponseWriter, r *http.Request) { sse(w, gate) } })
	first := h.post("/v1/responses", h.actorJWT())
	defer first.Body.Close()
	busy := h.post("/v1/responses", h.actorJWT())
	if busy.StatusCode != 429 || busy.Header.Get("Retry-After") != "5" || factoryError(t, busy)["factory_error"] != "relay_actor_busy" {
		t.Fatal("missing actor refusal")
	}
	if got := testutil.ToFloat64(h.metrics.RelayRequests.WithLabelValues("actor_busy", "4xx")); got != 1 {
		t.Fatalf("actor refusals = %v", got)
	}
	other := h.signer.Sign(t, fakes.ActorClaims(h.idp.URL, audience, "factory-homelab", "session-2", time.Now()))
	if resp := h.post("/v1/responses", other); resp.StatusCode != 200 {
		t.Fatalf("other actor status = %d", resp.StatusCode)
	}
}

func TestModelAllowlist(t *testing.T) {
	h := newHarness(t, true)
	h.handler.AllowedModels = []string{"gpt-5"}
	for _, path := range []string{"/v1/responses", "/v1/responses/compact"} {
		for _, body := range []string{`{"model":"other"}`, `{}`, `{"model":5}`} {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+h.actorJWT())
			w := httptest.NewRecorder()
			h.handler.ServeHTTP(w, req)
			if w.Code != 400 || factoryError(t, w.Result())["factory_error"] != "model_not_allowed" {
				t.Fatalf("%s %s: %d", path, body, w.Code)
			}
		}
		if resp := h.post(path, h.actorJWT()); resp.StatusCode != 200 {
			t.Fatalf("%s: %d", path, resp.StatusCode)
		}
	}
	if h.backend.count() != 2 {
		t.Fatalf("backend calls = %d", h.backend.count())
	}
}

func TestCompressedModelAllowlist(t *testing.T) {
	h := newHarness(t, true)
	h.handler.AllowedModels = []string{"gpt-5"}
	h.handler.MaxRequestBytes = 4096
	encoder, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer encoder.Close()
	for _, enc := range []string{"gzip", "zstd"} {
		for _, path := range []string{"/v1/responses", "/v1/responses/compact"} {
			for _, tc := range []struct {
				model   string
				padding int
				status  int
			}{{"gpt-5", 0, 200}, {"other", 0, 400}, {"gpt-5", 8192, 413}} {
				raw := []byte(fmt.Sprintf(`{"model":%q,"padding":%q}`, tc.model, strings.Repeat("x", tc.padding)))
				var body []byte
				if enc == "gzip" {
					var buf bytes.Buffer
					writer := gzip.NewWriter(&buf)
					if _, err := writer.Write(raw); err != nil {
						t.Fatal(err)
					}
					if err := writer.Close(); err != nil {
						t.Fatal(err)
					}
					body = buf.Bytes()
				} else {
					body = encoder.EncodeAll(raw, nil)
				}
				req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
				req.Header.Set("Authorization", "Bearer "+h.actorJWT())
				req.Header.Set("Content-Encoding", enc)
				w := httptest.NewRecorder()
				h.handler.ServeHTTP(w, req)
				if w.Code != tc.status {
					t.Fatalf("%s %s model %q padding %d: got %d want %d", enc, path, tc.model, tc.padding, w.Code, tc.status)
				}
				if w.Code == 200 {
					h.backend.set(func(b *backend) {
						if !bytes.Equal(body, b.lastBody) || b.lastReq.Header.Get("Content-Encoding") != enc {
							t.Error("compressed request changed upstream")
						}
					})
				}
			}
		}
	}
}

// malformedZstdFrame is the reproducer from GHSA-fpmh-frq8-7rj8. compress
// before v1.20.2 panics on it instead of returning a decode error.
func malformedZstdFrame() []byte {
	return slices.Concat(
		[]byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 0x38, 0x74, 0x06, 0x00, 0x42, 0xb8, 0x32, 0x0d, 0x1a, 0x00, 0x00, 0x00, 0x90, 0xaf, 0xfa, 0xff, 0x03, 0x00, 0x80, 0xff, 0x7f},
		bytes.Repeat([]byte{0xa5, 0x94, 0x52, 0x4a, 0x29}, 37),
		[]byte{0xa5, 0x94, 0x12, 0x00, 0xad, 0x56, 0x03, 0xee, 0xff, 0xdf, 0xb3, 0x1a, 0x1c, 0x1a, 0x00, 0xe0, 0xff, 0x1f, 0x0f, 0xb1, 0x9c, 0x5a, 0xcf, 0x4d, 0xe4, 0x1d, 0x7b, 0xab, 0x99, 0x5e, 0x01, 0x51, 0xa4, 0x73, 0xd8, 0xb1, 0xf3, 0x39, 0x4b, 0x67, 0xf6, 0xab, 0x1a, 0xab, 0x1a, 0xab, 0x1a},
		bytes.Repeat([]byte{0x8c, 0x31, 0xc6, 0x18, 0x63}, 1365),
		[]byte{0x8c, 0x31},
		bytes.Repeat([]byte{0x63, 0x8c, 0x31, 0xc6, 0x18}, 1365),
		[]byte{0x63, 0x2c},
		bytes.Repeat([]byte{0x31, 0xc6, 0x18, 0x63, 0x8c}, 1365),
		[]byte{0x31, 0x46},
		bytes.Repeat([]byte{0x31, 0xc6, 0x18, 0x63, 0x8c}, 1365),
		[]byte{0x31, 0x06, 0x00},
	)
}

// allowGrants admits every v2 call.
type allowGrants struct{ V2GrantEnforcer }

func (allowGrants) EstimateMicros(string, string, int64) int64 { return 1 }

func (allowGrants) ReserveCall(_ context.Context, id string, _ actorjwt.Identity, _, _ string, _ int64) (V2Reservation, error) {
	return V2Reservation{ID: id, Allowed: true}, nil
}

func (allowGrants) SettleCall(context.Context, string, *int64, bool) error { return nil }

func TestMalformedZstdBodyIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name, actor, refusal string
		models               []string
		grants               V2GrantEnforcer
	}{
		{name: "model allowlist", actor: "session-1", refusal: "model_not_allowed", models: []string{"gpt-5"}},
		{name: "v2 grant", actor: "author-1", refusal: "bad_request", grants: allowGrants{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, true)
			h.handler.AllowedModels, h.handler.V2Grants = tc.models, tc.grants
			jwt := h.signer.Sign(t, fakes.ActorClaims(h.idp.URL, audience, "factory-homelab", tc.actor, time.Now()))
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(malformedZstdFrame()))
			req.Header.Set("Authorization", "Bearer "+jwt)
			req.Header.Set("Content-Encoding", "zstd")
			w := httptest.NewRecorder()
			h.handler.ServeHTTP(w, req)
			if w.Code != 400 || factoryError(t, w.Result())["factory_error"] != tc.refusal {
				t.Fatalf("malformed body: %d", w.Code)
			}
			if h.backend.count() != 0 {
				t.Fatal("malformed body reached the provider")
			}
			if resp := h.post("/v1/responses", jwt); resp.StatusCode != 200 || h.backend.count() != 1 {
				t.Fatalf("next request: %d, %d provider calls", resp.StatusCode, h.backend.count())
			}
		})
	}
}

func TestRelayTrace(t *testing.T) {
	exporter := traceExporter(t)
	h := newHarness(t, true)
	h.handler.AllowedModels = []string{"gpt-5"}
	h.backend.set(func(b *backend) {
		b.respond = func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"id":"secret-response-id","usage":{"input_tokens":13,"input_tokens_details":{"cached_tokens":7},"output_tokens":3}}`)
		}
	})
	jwt := h.actorJWT()
	req := httptest.NewRequest("POST", "/v1/responses?secret-query", strings.NewReader(`{"model":"gpt-5","input":"secret-prompt"}`))
	req.Header.Set("Authorization", "Bearer "+jwt)
	parent, endParent := requestParent(req)
	defer endParent()
	req = req.WithContext(parent)
	req.Header.Set("Session_id", "private-client-session")

	h.handler.ServeHTTP(httptest.NewRecorder(), req)
	spans := exporter.GetSpans()
	if len(spans) != 1 || spans[0].Parent.IsValid() || spans[0].SpanContext.TraceID() == trace.SpanContextFromContext(parent).TraceID() {
		t.Fatal("expected one root span")
	}
	attrs := attribute.NewSet(spans[0].Attributes...)
	for key, want := range map[string]string{"factory.session.id": "1", "grant.name": h.handler.Tokens.Grant(), "binding.namespace": "factory-homelab", "quota.state": "available", "http.response.status_code": "200", "gen_ai.request.model": "gpt-5", "gen_ai.usage.input_tokens": "13", "gen_ai.usage.cache_read.input_tokens": "7", "gen_ai.usage.output_tokens": "3", "codex.request.session_id_header": "true"} {
		v, ok := attrs.Value(attribute.Key(key))
		if !ok || v.Emit() != want {
			t.Errorf("incorrect attribute %s", key)
		}
	}
	for _, attr := range spans[0].Attributes {
		for _, secret := range []string{jwt, h.access, "private-client-session", "secret-response-id", "secret-query", "secret-prompt"} {
			if strings.Contains(attr.Value.Emit(), secret) {
				t.Fatal("credential or payload in span")
			}
		}
	}
}

// Codex 0.140.0 and later send session-id and thread-id. The ChatGPT
// backend keeps a thread on one prompt-cache shard by session-id, so the
// relay forwards the headers the pinned Codex sends and drops the rest.
func TestRelayForwardsCodexSessionHeaders(t *testing.T) {
	h := newHarness(t, true)
	forwarded := map[string]string{
		"session-id": "019a0000-0000-7000-8000-000000000001", "thread-id": "019a0000-0000-7000-8000-000000000001",
		"x-client-request-id": "019a0000-0000-7000-8000-000000000001", "x-codex-window-id": "019a0000-0000-7000-8000-000000000001:0",
		"x-codex-parent-thread-id": "019a0000-0000-7000-8000-000000000002", "x-codex-turn-state": "state",
		"x-codex-turn-metadata": `{"turn_id":"t"}`, "x-codex-beta-features": "f", "x-openai-subagent": "review", "originator": "codex_exec",
		"session_id": "legacy", "conversation_id": "legacy",
	}
	req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"gpt-5"}`))
	req.Header.Set("Authorization", "Bearer "+h.actorJWT())
	for name, value := range forwarded {
		req.Header.Set(name, value)
	}
	req.Header.Set("X-Unlisted", "dropped")
	h.handler.ServeHTTP(httptest.NewRecorder(), req)

	h.backend.mu.Lock()
	got := h.backend.lastReq
	h.backend.mu.Unlock()
	if got == nil {
		t.Fatal("request did not reach the backend")
	}
	for name, want := range forwarded {
		if v := got.Header.Get(name); v != want {
			t.Errorf("upstream %s = %q, want %q", name, v, want)
		}
	}
	if got.Header.Get("X-Unlisted") != "" {
		t.Error("unlisted header reached the backend")
	}
}

// With no AllowedModels list, the span records only a model named in
// TraceModels. Any other name, even one shaped like a model ID, is "other",
// so a caller cannot put request text into an exported attribute.
func TestRelayTraceModelFromTrustedConfigOnly(t *testing.T) {
	for model, want := range map[string]string{"gpt-6.2-astra": "gpt-6.2-astra", "gpt-6.2-unlisted": "other", "sk-secret-shaped-ABC123": "other", "secret prompt text": "other"} {
		exporter := traceExporter(t)
		h := newHarness(t, true)
		h.handler.TraceModels = []string{"gpt-6.2-astra"}
		body, _ := json.Marshal(map[string]string{"model": model})
		req := httptest.NewRequest("POST", "/v1/responses", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+h.actorJWT())
		h.handler.ServeHTTP(httptest.NewRecorder(), req)
		spans := exporter.GetSpans()
		if len(spans) != 1 {
			t.Fatalf("model %q: got %d spans, want 1", model, len(spans))
		}
		attrs := attribute.NewSet(spans[0].Attributes...)
		if v, ok := attrs.Value("gen_ai.request.model"); !ok || v.Emit() != want {
			t.Errorf("model %q: recorded %q, want %q", model, v.Emit(), want)
		}
		if want == "other" {
			for _, kv := range spans[0].Attributes {
				if strings.Contains(kv.Value.Emit(), model) {
					t.Errorf("model %q reached attribute %s", model, kv.Key)
				}
			}
		}
	}
}

// Backend response text never reaches the span: an unlisted model stays
// "other" whatever the backend names, and the upstream request ID stays off.
func TestRelayTraceIgnoresBackendResponseText(t *testing.T) {
	for _, model := range []string{"gpt-6.2-unlisted", "sk-proj-abcdefghijklmnopqrstuvwxyz0123", "secret prompt text"} {
		exporter := traceExporter(t)
		h := newHarness(t, true)
		h.handler.TraceModels = []string{"gpt-6.2-astra"}
		event, _ := json.Marshal(map[string]any{"type": "response.completed", "response": map[string]any{"id": "resp1", "model": model, "usage": map[string]int{"input_tokens": 4, "output_tokens": 2}}})
		h.backend.set(func(b *backend) {
			b.respond = func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("X-Request-Id", testRequestID)
				fmt.Fprintf(w, "event: response.completed\ndata: %s\n\n", event)
			}
		})
		body, _ := json.Marshal(map[string]string{"model": model})
		req := httptest.NewRequest("POST", "/v1/responses", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+h.actorJWT())
		h.handler.ServeHTTP(httptest.NewRecorder(), req)
		span := waitSpan(t, exporter)
		attrs := attribute.NewSet(span.Attributes...)
		if v, ok := attrs.Value("gen_ai.request.model"); !ok || v.Emit() != "other" {
			t.Errorf("model %q: recorded %q, want other", model, v.Emit())
		}
		if v, _ := attrs.Value("gen_ai.usage.output_tokens"); v.Emit() != "2" {
			t.Errorf("model %q: output tokens %q", model, v.Emit())
		}
		for _, kv := range span.Attributes {
			if strings.Contains(kv.Value.Emit(), model) || strings.Contains(kv.Value.Emit(), testRequestID) {
				t.Errorf("model %q: backend text reached attribute %s", model, kv.Key)
			}
		}
	}
}

// Without a tracer provider no span records, so the relay keeps its
// metadata-only completion line until trace export is enabled.
func TestRelayLogsAttributionWithoutTracing(t *testing.T) {
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample())))
	t.Cleanup(func() { otel.SetTracerProvider(previous) })
	h := newHarness(t, true)
	resp := h.post("/v1/responses", h.actorJWT())
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(h.logText(), `"upstream_request_id":"`+testRequestID+`"`) {
		if time.Now().After(deadline) {
			t.Fatalf("untraced relay log lacks attribution: %s", h.logText())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !strings.Contains(h.logText(), `"actor":"actor/factory-homelab/session-1"`) {
		t.Fatalf("untraced relay log lacks the actor: %s", h.logText())
	}
}

func traceExporter(t *testing.T) *tracetest.InMemoryExporter {
	t.Helper()
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() { otel.SetTracerProvider(previous) })
	return exporter
}

func TestRejectedRelayTrace(t *testing.T) {
	exporter := traceExporter(t)
	h := newHarness(t, true)
	req := httptest.NewRequest("POST", "/v1/responses", nil)
	h.handler.ServeHTTP(httptest.NewRecorder(), req)
	spans := exporter.GetSpans()
	if len(spans) != 1 || spans[0].Parent.IsValid() || len(spans[0].Events) == 0 {
		t.Fatal("expected one root span recording the rejection")
	}
	attrs := attribute.NewSet(spans[0].Attributes...)
	for key, want := range map[string]string{"grant.name": h.handler.Tokens.Grant(), "binding.namespace": "", "quota.state": "unknown", "http.response.status_code": "401", "gen_ai.request.model": "unknown", "gen_ai.usage.input_tokens": "-1", "gen_ai.usage.cache_read.input_tokens": "-1", "gen_ai.usage.output_tokens": "-1"} {
		v, ok := attrs.Value(attribute.Key(key))
		if !ok || v.Emit() != want {
			t.Errorf("incorrect rejection attribute %s", key)
		}
	}
}

func TestProviderStreamErrorTrace(t *testing.T) {
	for _, provider := range []string{"claude", "codex"} {
		t.Run(provider, func(t *testing.T) {
			exporter := traceExporter(t)
			var handler http.Handler
			var req *http.Request
			var stream string
			respond := func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, stream)
			}
			if provider == "claude" {
				stream = "data: " + `{"type":"error","error":{"message":"private-provider-error"}}` + "\n\n"
				h := newClaudeHarness(t, respond)
				handler = h
				req = h.request(t, "/anthropic/v1/messages", claudeBody)
			} else {
				stream = "data: " + `{"type":"response.failed","response":{"id":"resp1","error":{"message":"private-provider-error"},"usage":{"input_tokens":4,"output_tokens":2}}}` + "\n\n"
				h := newHarness(t, true)
				h.backend.set(func(b *backend) { b.respond = respond })
				handler = h.handler
				req = httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"gpt-5"}`))
				req.Header.Set("Authorization", "Bearer "+h.actorJWT())
			}
			out := httptest.NewRecorder()
			handler.ServeHTTP(out, req)
			if out.Code != 200 || out.Body.String() != stream {
				t.Fatal("stream response changed")
			}
			spans := exporter.GetSpans()
			if len(spans) != 1 {
				t.Fatalf("got %d spans", len(spans))
			}
			span := spans[0]
			if span.Parent.IsValid() || span.Status.Code != codes.Error || span.Status.Description != "provider_stream_error" {
				t.Fatal("expected root span with classified provider failure")
			}
			attrs := attribute.NewSet(span.Attributes...)
			status, _ := attrs.Value("http.response.status_code")
			if status.AsInt64() != 200 {
				t.Fatal("trace lost the HTTP response status")
			}
			if provider == "codex" {
				input, _ := attrs.Value("gen_ai.usage.input_tokens")
				if input.AsInt64() != 4 {
					t.Fatal("failed response lost token usage")
				}
			}
			if len(span.Events) != 1 || span.Events[0].Name != "exception" {
				t.Fatal("missing provider failure event")
			}
			eventAttrs := attribute.NewSet(span.Events[0].Attributes...)
			message, ok := eventAttrs.Value("exception.message")
			if !ok || message.AsString() != "provider_stream_error" || strings.Contains(fmt.Sprint(span), "private-provider-error") {
				t.Fatal("expected sanitized failure details")
			}
		})
	}
}

func requestParent(req *http.Request) (context.Context, func()) {
	ctx, span := otel.Tracer("test").Start(req.Context(), "incoming")
	return ctx, func() { span.End() }
}

type failingBegin struct{}

func (failingBegin) Begin(context.Context, actorjwt.Identity) (int64, error) {
	return 0, errors.New("unavailable")
}

func (failingBegin) Complete(context.Context, int64, TokenUsage) error { return nil }

// With tracing on, a traced request's failures go on its span as events,
// and no per-request log line repeats them (HOME-510 comment 7036). Without
// tracing, the log lines stay.
func TestTracedFailuresStayOffLogs(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	cases := []struct {
		name, event string
		setup       func(h *harness, gate chan struct{})
	}{
		{"upstream request", "codex upstream request failed", func(h *harness, _ chan struct{}) {
			h.handler.Upstream = closed.URL + "/backend-api/codex"
		}},
		{"stream read", "upstream stream ended early", func(h *harness, gate chan struct{}) {
			h.handler.StreamIdleTimeout = 100 * time.Millisecond
			h.backend.set(func(b *backend) {
				b.respond = func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusOK)
					w.(http.Flusher).Flush()
					<-gate
				}
			})
		}},
		{"token accounting start", "codex token accounting start failed", func(h *harness, _ chan struct{}) {
			h.handler.TokenUsage = failingBegin{}
		}},
		{"token accounting write", "codex token accounting write failed", func(h *harness, _ chan struct{}) {
			h.handler.TokenUsage = &tokenSink{fail: true}
			h.backend.set(func(b *backend) {
				b.respond = func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, measuredResponse) }
			})
		}},
	}
	for _, tc := range cases {
		for _, traced := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s traced=%v", tc.name, traced), func(t *testing.T) {
				var exporter *tracetest.InMemoryExporter
				if traced {
					exporter = traceExporter(t)
				} else {
					previous := otel.GetTracerProvider()
					otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample())))
					t.Cleanup(func() { otel.SetTracerProvider(previous) })
				}
				h := newHarness(t, true)
				// The gate opens before the harness's servers close, so
				// a stalled backend handler does not block their shutdown.
				gate := make(chan struct{})
				defer close(gate)
				tc.setup(h, gate)
				req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"gpt-5"}`))
				req.Header.Set("Authorization", "Bearer "+h.actorJWT())
				h.handler.ServeHTTP(httptest.NewRecorder(), req)
				logged := strings.Contains(h.logText(), tc.event)
				if !traced {
					if !logged {
						t.Fatalf("untraced failure not logged: %s", h.logText())
					}
					return
				}
				if logged {
					t.Fatalf("traced failure logged: %s", h.logText())
				}
				spans := exporter.GetSpans()
				if len(spans) != 1 {
					t.Fatalf("got %d spans", len(spans))
				}
				found := false
				for _, e := range spans[0].Events {
					found = found || e.Name == tc.event
				}
				if !found {
					t.Fatalf("span lacks event %q: %v", tc.event, spans[0].Events)
				}
				if spans[0].Status.Code != codes.Error {
					t.Fatalf("span status = %v, want error so the collector keeps it", spans[0].Status)
				}
			})
		}
	}
}

type blockingQuotaPersistence struct {
	flakyPersistence
	writes  int
	started chan struct{}
	release chan struct{}
}

func (p *blockingQuotaPersistence) CompareAndSwap(rev string, data []byte) (string, error) {
	p.writes++
	if p.writes == 2 { // The first write commits the initial rejection.
		close(p.started)
		<-p.release
		return "", errors.New("injected quota write failure")
	}
	return p.flakyPersistence.CompareAndSwap(rev, data)
}

func TestQuotaRecorderRecoversLatestPendingReading(t *testing.T) {
	p := &blockingQuotaPersistence{started: make(chan struct{}), release: make(chan struct{})}
	store, err := quota.NewPersistentStore(p, quota.KeepCommittedOnWriteFailure())
	if err != nil {
		t.Fatal(err)
	}
	const grant = "codex-primary"
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	final := start.Add(3 * time.Second)
	reset := start.Add(time.Hour).Format(time.RFC3339)
	rejected := quota.Observation{ObservedAt: start.Format(time.RFC3339), Status: "rejected", ReachedType: "primary", Windows: []quota.Window{{Name: "primary", UsedPercent: 100, ResetsAt: reset}}}
	if err := store.PutGrant(grant, QuotaProvider, rejected, start); err != nil {
		t.Fatal(err)
	}
	rl := &Relay{Quota: store, Tokens: &grantOnly{grant}, Now: func() time.Time { return final }}
	checkStatus := func(want QuotaStatus) {
		t.Helper()
		rec := httptest.NewRecorder()
		rl.QuotaHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/codex/quota", nil))
		var got QuotaStatus
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("quota response = %d %s, want %+v", rec.Code, rec.Body, want)
		}
	}
	fullPct := 100
	checkStatus(QuotaStatus{Exhausted: true, MaxUsedPercent: &fullPct, ReceivedAt: start.Format(time.RFC3339Nano), ResetsAt: reset})

	q := newQuotaRecorder(store, grant, slog.Default())
	defer close(q.wake)
	release := sync.OnceFunc(func() { close(p.release) })
	defer release()
	record := func(at time.Time, status string) {
		q.recordAccount("account", quota.Observation{ObservedAt: at.Add(-time.Millisecond).Format(time.RFC3339Nano), Status: status}, at)
	}
	record(start.Add(time.Second), "warning")
	select {
	case <-p.started:
	case <-time.After(5 * time.Second):
		t.Fatal("recorder never started the blocked write")
	}
	record(start.Add(2*time.Second), "warning")
	q.recordAccount("current", quota.Observation{PlanType: "pro"}, final)
	q.recordAccount("previous", quota.Observation{PlanType: "team"}, final.Add(time.Millisecond))
	record(final, "allowed")
	release()
	deadline := time.Now().Add(5 * time.Second)
	for !store.GetGrantAt(grant, final).ReceivedAt.Equal(final) {
		if time.Now().After(deadline) {
			t.Fatal("recorder never published the latest reading")
		}
		time.Sleep(time.Millisecond)
	}
	checkStatus(QuotaStatus{ReceivedAt: final.Format(time.RFC3339Nano)})
	if p.writes != 5 {
		t.Fatalf("persistence attempts = %d, want seed, failure, two account plans and latest reading", p.writes)
	}
	reloaded, err := quota.NewPersistentStore(p)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.GrantPlan(grant, "current") != "pro" || reloaded.GrantPlan(grant, "previous") != "team" {
		t.Fatal("coalesced account plans did not survive reload")
	}
	if got := reloaded.GetGrantAt(grant, final); got.Status != "allowed" || !got.ReceivedAt.Equal(final) {
		t.Fatalf("persisted reading = %+v", got)
	}
}

func TestQuotaRecorderKeepsNewestPendingReading(t *testing.T) {
	const grant = "codex-primary"
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	newest := start.Add(3900 * time.Millisecond)
	for _, tc := range []struct {
		name               string
		observed, received time.Duration // of the older reading, recorded last
	}{
		{"observed earlier and received later", 2 * time.Second, 4 * time.Second},
		{"observed in the same second and received earlier", 3 * time.Second, 3500 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &blockingQuotaPersistence{started: make(chan struct{}), release: make(chan struct{})}
			release := sync.OnceFunc(func() { close(p.release) })
			defer release()
			store, err := quota.NewPersistentStore(p, quota.KeepCommittedOnWriteFailure())
			if err != nil {
				t.Fatal(err)
			}
			if err := store.PutGrant(grant, QuotaProvider, quota.Observation{ObservedAt: start.Format(time.RFC3339), Status: "allowed"}, start); err != nil {
				t.Fatal(err)
			}
			q := newQuotaRecorder(store, grant, slog.Default())
			defer close(q.wake)
			record := func(observed time.Duration, received time.Time, status string) {
				q.recordAccount("account", quota.Observation{ObservedAt: start.Add(observed).Format(time.RFC3339), Status: status}, received)
			}
			record(time.Second, start.Add(time.Second), "warning")
			select {
			case <-p.started:
			case <-time.After(5 * time.Second):
				t.Fatal("recorder never started the blocked write")
			}
			record(3*time.Second, newest, "rejected")
			record(tc.observed, start.Add(tc.received), "allowed")
			release()
			read := func() quota.View { return store.GetGrantAt(grant, start.Add(5*time.Second)) }
			for deadline := time.Now().Add(5 * time.Second); read().ReceivedAt.Equal(start); time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("recorder never wrote the pending reading")
				}
			}
			if got := read(); got.Status != "rejected" || !got.ReceivedAt.Equal(newest) {
				t.Fatalf("stored %q received at %s, want the newer rejection", got.Status, got.ReceivedAt)
			}
		})
	}
}

type switchedAccountTokens struct{ grantOnly }

func (*switchedAccountTokens) AccessToken(context.Context) (grant.Token, error) {
	return grant.Token{AccessToken: "first", AccountID: "previous"}, nil
}

func (*switchedAccountTokens) RefreshRejected(context.Context, string) (grant.Token, error) {
	return grant.Token{AccessToken: "second", AccountID: "acct-1"}, nil
}

func TestRetryRecordsPlanForReplacementAccount(t *testing.T) {
	h := newHarness(t, false)
	h.handler.Tokens = &switchedAccountTokens{grantOnly{"codex-primary"}}
	h.backend.set(func(b *backend) {
		b.respond = func(w http.ResponseWriter, r *http.Request) { w.Header().Set("x-codex-plan-type", "plus"); sse(w, nil) }
	})
	resp := h.post("/v1/responses", h.actorJWT())
	if resp.StatusCode != http.StatusOK || h.backend.count() != 2 {
		t.Fatal("expected successful retry")
	}
	deadline := time.Now().Add(5 * time.Second)
	for h.quota.GrantPlan("codex-primary", "acct-1") != "plus" {
		if time.Now().After(deadline) {
			t.Fatal("retry account plan missing")
		}
		time.Sleep(time.Millisecond)
	}
	if h.quota.GrantPlan("codex-primary", "previous") != "" {
		t.Fatal("plan recorded for rejected account")
	}
}

func TestStreamResponseFiltersHeaders(t *testing.T) {
	for _, name := range []string{"sEt-CoOkIe", "PROXY-AUTHENTICATE", "trailer", "Content-Length"} {
		t.Run(name, func(t *testing.T) {
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header: http.Header{
					name:      {"first", "second"},
					"X-Trace": {"one", "two"},
				},
				Body: io.NopCloser(strings.NewReader("")),
			}
			rec := httptest.NewRecorder()
			streamResponse(context.Background(), rec, resp, nil, "codex", time.Minute, nil)
			for key := range rec.Header() {
				if strings.EqualFold(key, name) {
					t.Errorf("stripped header %q reached the client", key)
				}
			}
			if got := rec.Header().Values("X-Trace"); len(got) != 2 || got[0] != "one" || got[1] != "two" {
				t.Errorf("forwarded X-Trace = %q", got)
			}
		})
	}
}

func TestUpstreamFailureUsesRequestContext(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  error
		want outcome
	}{
		{"transport canceled", context.Background(), context.Canceled, outcome{"upstream_unreachable", http.StatusBadGateway}},
		{"transport timeout", context.Background(), context.DeadlineExceeded, outcome{"upstream_unreachable", http.StatusBadGateway}},
		{"client canceled", canceled, io.ErrUnexpectedEOF, outcome{"client_canceled", 499}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rl := &Relay{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
			req := httptest.NewRequest(http.MethodPost, "/", nil).WithContext(tc.ctx)
			rec := httptest.NewRecorder()
			rec.Code = 0
			if got := rl.upstreamFailure(rec, req, tc.err); got != tc.want {
				t.Fatalf("outcome = %+v, want %+v", got, tc.want)
			}
			if tc.ctx.Err() != nil {
				if rec.Code != 0 || rec.Body.Len() != 0 {
					t.Errorf("wrote response after cancellation: %d %q", rec.Code, rec.Body)
				}
				return
			}
			if rec.Code != http.StatusBadGateway || factoryError(t, rec.Result())["factory_error"] != ErrUpstreamUnreachable {
				t.Errorf("unexpected upstream failure response: %d %q", rec.Code, rec.Body)
			}
		})
	}
}
