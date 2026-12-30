package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/broker/config"
	"github.com/jomcgi/homelab/projects/factory/broker/grant"
	"github.com/jomcgi/homelab/projects/factory/broker/internal/fakes"
	"github.com/jomcgi/homelab/projects/factory/broker/metrics"
	"github.com/jomcgi/homelab/projects/factory/broker/relay"
	"github.com/jomcgi/homelab/projects/factory/broker/v2grants"
	"github.com/jomcgi/homelab/projects/factory/taskpin"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/quota"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/store"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

type routeCase struct {
	method, path string
	status       int
	code         string
}

func testDeps(t *testing.T) (*deps, config.Config) {
	t.Helper()
	idp := fakes.NewIdP(t)
	cfg := config.Defaults()
	cfg.Namespace = "factory"
	cfg.ActorJWT.Issuer = idp.URL
	cfg.TokenReview.AdminSubjects = []string{"system:serviceaccount:factory:admin"}
	d, err := build(context.Background(), cfg, fake.NewSimpleClientset(), quota.NewStore(), metrics.New(), slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	return d, cfg
}

func TestHandlerAuthenticatesEveryCredentialRoute(t *testing.T) {
	d, cfg := testDeps(t)
	checkRoutes(t, d.handler(cfg, http.NotFoundHandler()), []routeCase{
		{http.MethodGet, "/healthz", http.StatusOK, ""},
		{http.MethodPost, "/admin/codex/login", http.StatusUnauthorized, "unauthenticated"},
		{http.MethodGet, "/github/connector-token?repository=o/r", http.StatusUnauthorized, "unauthenticated"},
		{http.MethodGet, "/codex/quota", http.StatusUnauthorized, "unauthenticated"},
		{http.MethodGet, "/claude/quota", http.StatusUnauthorized, "unauthenticated"},
		{http.MethodGet, "/quota/pressure", http.StatusUnauthorized, "unauthenticated"},
		{http.MethodGet, "/github/reviewer-token?repository=o/r", http.StatusNotFound, ""},
		{http.MethodGet, "/github/reviewer-comments?repository=o/r&number=1&page=1", http.StatusNotFound, ""},
		{http.MethodPost, "/github/reviewer-review-comments", http.StatusNotFound, ""},
		{http.MethodPost, "/v1/responses", http.StatusUnauthorized, "actor_unauthenticated"},
		{http.MethodPost, "/anthropic/v1/messages", http.StatusNotFound, "not_found"},
		{http.MethodPost, "/anthropic/v1/messages/count_tokens", http.StatusNotFound, "not_found"},
		{http.MethodGet, "/v1/other", http.StatusNotFound, "not_found"},
		{http.MethodPost, "/v1/telemetry/mandoline", http.StatusUnauthorized, ""},
		{http.MethodGet, "/v1/telemetry/mandoline", http.StatusMethodNotAllowed, ""},
	})
}

func TestClaudeRoutesAreOptionalAndUseOnlyRelayListener(t *testing.T) {
	d, cfg := testDeps(t)
	if d.claude != nil {
		t.Fatal("Claude relay enabled by default")
	}
	checkRoutes(t, d.relayHandler(), []routeCase{
		{http.MethodPost, "/anthropic/v1/messages", 404, "not_found"},
		{http.MethodPost, "/anthropic/v1/messages/count_tokens", 404, "not_found"},
	})
	cfg.Claude.Enabled = true
	cfg.Claude.TokenFile = filepath.Join(t.TempDir(), "token")
	d, err := build(context.Background(), cfg, fake.NewSimpleClientset(), quota.NewStore(), metrics.New(), slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []http.Handler{d.relayHandler(), d.handler(cfg, http.NotFoundHandler())} {
		checkRoutes(t, h, []routeCase{
			{http.MethodPost, "/anthropic/v1/messages", 401, "actor_unauthenticated"},
			{http.MethodPost, "/anthropic/v1/messages/count_tokens", 401, "actor_unauthenticated"},
			{http.MethodGet, "/anthropic/v1/messages", 404, "not_found"},
			{http.MethodPost, "/anthropic/v1/other", 404, "not_found"},
			{http.MethodPost, "/v1/responses", 401, "actor_unauthenticated"},
		})
	}
	checkRoutes(t, d.adminHandler(cfg, http.NotFoundHandler()), []routeCase{
		{http.MethodPost, "/v1/telemetry/mandoline", 404, ""},
		{http.MethodPost, "/anthropic/v1/messages", 404, ""},
		{http.MethodPost, "/anthropic/v1/messages/count_tokens", 404, ""},
	})
}

func TestTaskPinThroughBrokerRelay(t *testing.T) {
	idp := fakes.NewIdP(t)
	signer := fakes.NewECSigner(t, "task-pin")
	idp.Publish(signer)
	cfg := config.Defaults()
	cfg.Namespace = "factory"
	cfg.ActorJWT.Issuer = idp.URL
	cfg.ActorJWT.CAFile = filepath.Join(t.TempDir(), "actor-ca.pem")
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: idp.Certificate().Raw})
	if err := os.WriteFile(cfg.ActorJWT.CAFile, ca, 0o600); err != nil {
		t.Fatal(err)
	}
	coder := "factory-r-fixture"
	reviewer := "factory-review-fixture"
	cfg.Bindings = []config.Binding{{Namespace: coder}}
	cfg.ReviewBindings = []config.Binding{{Namespace: reviewer}}

	actorToken := func(namespace, audience string) string {
		return signer.Sign(t, fakes.ActorClaims(idp.URL, audience, namespace, "session-fixture", time.Now()))
	}
	coderToken := actorToken(coder, cfg.ActorJWT.Audience)
	reviewerToken := actorToken(reviewer, cfg.ActorJWT.Audience)
	var calls atomic.Int32
	owner := func(token, pin string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if r.Method != http.MethodGet || r.URL.RequestURI() != taskpin.Path ||
				r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("Session-Id") != "" {
				t.Error("owner must receive only the authenticated actor request for the pin route")
				http.Error(w, "unexpected request", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"main_sha": pin})
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	coderPin, reviewerPin := strings.Repeat("a", 40), strings.Repeat("b", 40)
	cfg.TaskPinOwnerURL = owner(coderToken, coderPin)
	cfg.ReviewTaskPinOwnerURL = owner(reviewerToken, reviewerPin)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	d, err := build(ctx, cfg, fake.NewSimpleClientset(), quota.NewStore(), metrics.New(), slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	relay := d.relayHandler()
	for _, tc := range []struct {
		name, token, pin string
		status           int
	}{
		{"coder", coderToken, coderPin, http.StatusOK},
		{"reviewer", reviewerToken, reviewerPin, http.StatusOK},
		{"missing token", "", "", http.StatusUnauthorized},
		{"wrong audience", actorToken(coder, "other"), "", http.StatusUnauthorized},
		{"unbound role", actorToken("factory-audit-fixture", cfg.ActorJWT.Audience), "", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := calls.Load()
			req := httptest.NewRequest(http.MethodGet, taskpin.Path, nil)
			req.Header.Set("Session-Id", "caller-chosen")
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			rec := httptest.NewRecorder()
			relay.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.status, rec.Body.String())
			}
			if tc.pin == "" {
				if calls.Load() != before {
					t.Fatal("denied request reached an owner")
				}
				return
			}
			var got struct {
				MainSHA string `json:"main_sha"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.MainSHA != tc.pin || calls.Load() != before+1 {
				t.Fatalf("pin = %q, want %q, decode error = %v", got.MainSHA, tc.pin, err)
			}
		})
	}
}

// Exercise the production config loader, builder, JWT verifier and relay mux
// with the request headers kagent v1.0.1's Claude Code harness sends after
// Substrate replaces its API-key placeholder. Only the provider network endpoint
// is replaced; the subscription token lives in a broker-side fixture file.
func TestClaudeCodeSubscriptionRelayThroughBroker(t *testing.T) {
	const (
		model = "claude-model-fixture" // No live model entitlement is assumed.
		token = "broker-only-subscription-fixture"
		first = "event: message_start\ndata: {\"type\":\"message_start\"}\n\n"
		last  = "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	)
	idp := fakes.NewIdP(t)
	signer := fakes.NewECSigner(t, "claude-broker")
	idp.Publish(signer)
	write := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	caFile := write("ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: idp.Certificate().Raw}))
	tokenFile := write("token", []byte(token+"\n"))
	configFile := write("broker.yaml", []byte(fmt.Sprintf(`
namespace: factory
actorJwt:
  issuer: %q
  caFile: %q
  audience: factory-broker
claude:
  enabled: true
  tokenFile: %q
  modelAllowlist:
    actor/factory-intsec/session-audit-fixture: [%s]
`, idp.URL, caFile, tokenFile, model)))
	cfg, err := config.Load(configFile, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	d, err := build(context.Background(), cfg, fake.NewSimpleClientset(), quota.NewStore(), metrics.New(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if d.claude == nil || d.claude.Upstream != "https://api.anthropic.com" {
		t.Fatal("enabled configuration did not build the Anthropic relay")
	}
	var calls, upstreamStatus atomic.Int32
	upstreamStatus.Store(http.StatusOK)
	gate := make(chan struct{})
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(gate) }) })
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("X-Api-Key") != "" {
			t.Error("provider must receive only the broker's subscription credential")
		}
		if r.Header.Get("Anthropic-Beta") != "claude-code-20250219,oauth-2025-04-20" ||
			r.Header.Get("Anthropic-Version") != "2023-06-01" || r.Header.Get("X-App") != "cli" ||
			r.UserAgent() != "claude-cli/2.1.285 (external, cli)" {
			t.Error("provider did not receive the Claude Code protocol headers")
		}
		var payload struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.Model != model || r.Method != http.MethodPost {
			t.Error("provider did not receive the allowed Messages request")
		}
		switch r.URL.Path {
		case "/v1/messages", "/v1/messages/count_tokens":
		default:
			t.Errorf("provider path = %s", r.URL.Path)
		}
		if status := int(upstreamStatus.Load()); status != http.StatusOK {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "17")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error"}}`)
			return
		}
		if r.URL.Path == "/v1/messages/count_tokens" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"input_tokens":8}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, first)
		w.(http.Flusher).Flush()
		select {
		case <-gate:
			_, _ = io.WriteString(w, last)
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(upstream.Close)
	d.claude.Upstream, d.claude.Client = upstream.URL, upstream.Client()
	broker := httptest.NewServer(d.relayHandler())
	t.Cleanup(broker.Close)
	client := broker.Client()
	client.Timeout = 5 * time.Second
	jwt := signer.Sign(t, fakes.ActorClaims(idp.URL, "factory-broker", "factory-intsec", "session-audit-fixture", time.Now()))
	do := func(t *testing.T, path, requestedModel, credential string) *http.Response {
		t.Helper()
		body := fmt.Sprintf(`{"model":%q,"max_tokens":16,"messages":[{"role":"user","content":"fixture"}],"stream":true}`, requestedModel)
		r, err := http.NewRequest(http.MethodPost, broker.URL+"/anthropic"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if credential != "" {
			r.Header.Set("X-Api-Key", credential)
		}
		r.Header.Set("User-Agent", "claude-cli/2.1.285 (external, cli)")
		r.Header.Set("X-App", "cli")
		r.Header.Set("Anthropic-Beta", "claude-code-20250219")
		r.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}
	for _, path := range []string{"/v1/messages", "/v1/messages/count_tokens"} {
		t.Run(path, func(t *testing.T) {
			for _, tc := range []struct {
				name, model, credential, body string
				status                        int
				upstream                      int32
			}{
				{"missing JWT", model, "", `{"factory_error":"actor_unauthenticated"}`, 401, 0},
				{"wrong audience", model, signer.Sign(t, fakes.ActorClaims(idp.URL, "other", "factory-intsec", "session-audit-fixture", time.Now())), `{"factory_error":"actor_unauthenticated"}`, 401, 0},
				{"other actor", model, signer.Sign(t, fakes.ActorClaims(idp.URL, "factory-broker", "factory-intsec", "session-other", time.Now())), `{"factory_error":"claude_model_denied"}`, 403, 0},
				{"unlisted model", "unlisted-model", jwt, `{"factory_error":"claude_model_denied"}`, 403, 0},
				{"upstream 401", model, jwt, `{"factory_error":"claude_login_required"}`, 401, 401},
				{"upstream 429", model, jwt, `{"type":"error","error":{"type":"rate_limit_error"}}`, 429, 429},
			} {
				t.Run(tc.name, func(t *testing.T) {
					before := calls.Load()
					upstreamStatus.Store(int32(tc.status))
					resp := do(t, path, tc.model, tc.credential)
					body, err := io.ReadAll(resp.Body)
					if err != nil || resp.StatusCode != tc.status || strings.TrimSpace(string(body)) != tc.body {
						t.Fatalf("response = %d %s, %v", resp.StatusCode, body, err)
					}
					if tc.upstream == 0 && calls.Load() != before || tc.upstream != 0 && calls.Load() != before+1 {
						t.Fatal("denied request reached provider or upstream error was retried")
					}
					if tc.upstream == 429 && resp.Header.Get("Retry-After") != "17" {
						t.Fatal("lost Retry-After")
					}
				})
			}
		})
	}
	upstreamStatus.Store(http.StatusOK)
	t.Run("count tokens", func(t *testing.T) {
		resp := do(t, "/v1/messages/count_tokens", model, jwt)
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != 200 || string(body) != `{"input_tokens":8}` {
			t.Fatalf("count response = %d %s, %v", resp.StatusCode, body, err)
		}
	})
	t.Run("incremental SSE", func(t *testing.T) {
		defer release.Do(func() { close(gate) })
		resp := do(t, "/v1/messages", model, jwt)
		if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
			t.Fatalf("stream response = %d, %s", resp.StatusCode, resp.Header.Get("Content-Type"))
		}
		chunk := make([]byte, len(first))
		if _, err := io.ReadFull(resp.Body, chunk); err != nil || string(chunk) != first {
			t.Fatalf("first event did not arrive before upstream completion: %q, %v", chunk, err)
		}
		release.Do(func() { close(gate) })
		rest, err := io.ReadAll(resp.Body)
		if err != nil || string(rest) != last {
			t.Fatalf("last event = %q, %v", rest, err)
		}
	})
}

// The refresh request carries the refresh token, and a 307 or 308 repeats the
// request at the address that it names.
func TestGrantRefreshFollowsNoRedirect(t *testing.T) {
	var followed atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed.Add(1) }))
	t.Cleanup(other.Close)
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		var asked atomic.Int32
		issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			asked.Add(1)
			http.Redirect(w, r, other.URL+r.URL.Path, status)
		}))
		t.Cleanup(issuer.Close)
		cfg := config.Defaults()
		cfg.Namespace = "factory"
		cfg.ActorJWT.Issuer = issuer.URL
		cfg.Codex.AuthIssuer = issuer.URL
		client := fake.NewSimpleClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: cfg.Codex.SecretPrefix + cfg.Codex.Grant, Namespace: cfg.Namespace}})
		expiry := time.Now().Add(5 * 24 * time.Hour)
		access := fakes.AccessToken("acct-1", expiry, "seed")
		grants := &store.SecretStore{Client: client, Namespace: cfg.Namespace, NamePrefix: cfg.Codex.SecretPrefix}
		if err := grants.SaveGrant(store.Grant{Name: cfg.Codex.Grant, LastRefresh: time.Now().UTC(), TokenBundle: store.TokenBundle{
			AccessToken: access, RefreshToken: "refresh-fixture", ExpiresAt: expiry, AccountID: "acct-1",
		}}); err != nil {
			t.Fatal(err)
		}
		d, err := build(context.Background(), cfg, client, quota.NewStore(), metrics.New(), slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.grants.RefreshRejected(context.Background(), access); !errors.Is(err, grant.ErrUnavailable) {
			t.Errorf("refresh answered with %d returned %v, want %v", status, err, grant.ErrUnavailable)
		}
		if asked.Load() == 0 {
			t.Fatalf("no refresh request reached the issuer that answers with %d", status)
		}
	}
	if got := followed.Load(); got != 0 {
		t.Errorf("%d refresh requests reached the redirect target", got)
	}
}

// With a separate admin listener, the relay port serves no admin, connector
// or metrics route, and the admin port serves no relay route.
func TestSplitListenersSeparateRoutes(t *testing.T) {
	d, cfg := testDeps(t)
	metricsOK := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	checkRoutes(t, d.relayHandler(), []routeCase{
		{http.MethodGet, "/healthz", http.StatusOK, ""},
		{http.MethodPost, "/v1/responses", http.StatusUnauthorized, "actor_unauthenticated"},
		{http.MethodPost, "/admin/codex/login", http.StatusNotFound, "not_found"},
		{http.MethodGet, "/github/connector-token?repository=o/r", http.StatusNotFound, "not_found"},
		{http.MethodGet, "/codex/quota", http.StatusNotFound, "not_found"},
		{http.MethodGet, "/claude/quota", http.StatusNotFound, "not_found"},
		{http.MethodGet, "/quota/pressure", http.StatusNotFound, "not_found"},
		{http.MethodGet, "/github/reviewer-token?repository=o/r", http.StatusNotFound, "not_found"},
		{http.MethodGet, "/github/reviewer-comments?repository=o/r&number=1&page=1", http.StatusNotFound, "not_found"},
		{http.MethodPost, "/github/reviewer-review-comments", http.StatusNotFound, "not_found"},
		{http.MethodGet, "/metrics", http.StatusNotFound, "not_found"},
	})
	checkRoutes(t, d.adminHandler(cfg, metricsOK), []routeCase{
		{http.MethodGet, "/healthz", http.StatusOK, ""},
		{http.MethodGet, "/metrics", http.StatusOK, ""},
		{http.MethodPost, "/admin/codex/login", http.StatusUnauthorized, "unauthenticated"},
		{http.MethodGet, "/github/connector-token?repository=o/r", http.StatusUnauthorized, "unauthenticated"},
		{http.MethodGet, "/codex/quota", http.StatusUnauthorized, "unauthenticated"},
		{http.MethodGet, "/claude/quota", http.StatusUnauthorized, "unauthenticated"},
		{http.MethodGet, "/quota/pressure", http.StatusUnauthorized, "unauthenticated"},
		{http.MethodGet, "/github/reviewer-token?repository=o/r", http.StatusNotFound, ""},
		{http.MethodGet, "/github/reviewer-comments?repository=o/r&number=1&page=1", http.StatusNotFound, ""},
		{http.MethodPost, "/github/reviewer-review-comments", http.StatusNotFound, ""},
		{http.MethodPost, "/v1/responses", http.StatusNotFound, ""},
		// The comment token is never served; the proxy writes with it.
		{http.MethodGet, "/github/reviewer-comment-token?repository=o/r", http.StatusNotFound, ""},
	})
}

func checkRoutes(t *testing.T, h http.Handler, cases []routeCase) {
	t.Helper()
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != tc.status {
			t.Fatalf("%s %s = %d, want %d", tc.method, tc.path, rec.Code, tc.status)
		}
		if tc.code != "" {
			var body map[string]string
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			if body["factory_error"] != tc.code {
				t.Fatalf("%s %s factory_error = %q, want %q", tc.method, tc.path, body["factory_error"], tc.code)
			}
		}
	}
}

// The reviewer token route admits only reviewer subjects: the connector,
// the author's identity, is refused, and a reviewer reaches the handler
// (503 here, as no reviewer App key is loaded). The connector's routes
// refuse the reviewer, except for the shared read-only quota endpoint.
func TestReviewerTokenAdmitsOnlyReviewerSubjects(t *testing.T) {
	const connector, reviewer = "system:serviceaccount:factory:factory-connector", "system:serviceaccount:factory:factory-reviewer"
	client := fake.NewSimpleClientset()
	client.PrependReactor("create", "tokenreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		review := action.(k8stesting.CreateAction).GetObject().(*authenticationv1.TokenReview).DeepCopy()
		user := map[string]string{"connector-token": connector, "reviewer-token": reviewer, "actor-token": "system:serviceaccount:factory:actor"}[review.Spec.Token]
		if user != "" {
			review.Status = authenticationv1.TokenReviewStatus{Authenticated: true, Audiences: review.Spec.Audiences, User: authenticationv1.UserInfo{Username: user}}
		}
		return true, review, nil
	})
	idp := fakes.NewIdP(t)
	cfg := config.Defaults()
	cfg.Namespace = "factory"
	cfg.ActorJWT.Issuer = idp.URL
	cfg.TokenReview.ConnectorSubjects = []string{connector}
	cfg.TokenReview.ReviewerSubjects = []string{reviewer}
	d, err := build(context.Background(), cfg, client, quota.NewStore(), metrics.New(), slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	admin := d.adminHandler(cfg, http.NotFoundHandler())
	review := http.NewServeMux()
	d.registerReview(review, cfg)
	for _, tc := range []struct {
		path, token string
		status      int
	}{
		{"/github/reviewer-token?repository=o/r", "connector-token", http.StatusForbidden},
		{"/github/reviewer-token?repository=o/r", "reviewer-token", http.StatusServiceUnavailable},
		{"/github/reviewer-comments?repository=o/r&number=1&page=1", "connector-token", http.StatusForbidden},
		{"/github/reviewer-comments?repository=o/r&number=1&page=1", "reviewer-token", http.StatusServiceUnavailable},
		{"/github/reviewer-review-comments", "connector-token", http.StatusForbidden},
		{"/github/reviewer-review-comments", "actor-token", http.StatusForbidden},
		{"/github/reviewer-review-comments", "unknown-token", http.StatusUnauthorized},
		{"/github/reviewer-review-comments", "reviewer-token", http.StatusServiceUnavailable},
		{"/github/connector-token?repository=o/r", "reviewer-token", http.StatusForbidden},
		{"/runs/reviewer", "connector-token", http.StatusForbidden},
		{"/runs/reviewer", "actor-token", http.StatusForbidden},
		{"/runs/reviewer", "reviewer-token", http.StatusMethodNotAllowed},
		{"/runs/reviewer/task", "actor-token", http.StatusForbidden},
		{"/runs/reviewer/task-pin", "connector-token", http.StatusForbidden},
		{"/runs/reviewer/task-pin", "reviewer-token", http.StatusMethodNotAllowed},
		// Both dispatchers can read quota; unrelated subjects remain refused.
		{"/codex/quota", "reviewer-token", http.StatusOK},
		{"/claude/quota", "reviewer-token", http.StatusOK},
		{"/quota/pressure", "reviewer-token", http.StatusOK},
		{"/codex/quota", "unknown-token", http.StatusUnauthorized},
		{"/claude/quota", "unknown-token", http.StatusUnauthorized},
		{"/quota/pressure", "unknown-token", http.StatusUnauthorized},
		{"/codex/quota", "actor-token", http.StatusForbidden},
		{"/claude/quota", "actor-token", http.StatusForbidden},
		{"/quota/pressure", "actor-token", http.StatusForbidden},
		{"/codex/quota", "connector-token", http.StatusOK},
		{"/claude/quota", "connector-token", http.StatusOK},
		{"/quota/pressure", "connector-token", http.StatusOK},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.Header.Set("Authorization", "Bearer "+tc.token)
		rec := httptest.NewRecorder()
		if strings.HasPrefix(tc.path, "/github/reviewer-") {
			review.ServeHTTP(rec, req)
		} else {
			admin.ServeHTTP(rec, req)
		}
		if rec.Code != tc.status {
			t.Fatalf("%s with %s = %d, want %d", tc.path, tc.token, rec.Code, tc.status)
		}
	}
}

// The comment token comes from its own minter, with only the comment
// permissions, so the check token never gains issues write and an App
// without it fails only the comment. An empty map serves none.
func appKeyFile(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "key.pem")
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	if err := os.WriteFile(path, pemKey, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCommentMinterHoldsOnlyCommentPermissions(t *testing.T) {
	path := appKeyFile(t)
	idp := fakes.NewIdP(t)
	cfg := config.Defaults()
	cfg.Namespace = "factory"
	cfg.ActorJWT.Issuer = idp.URL
	cfg.GitHubReview.PrivateKeyFile, cfg.GitHubReview.AppID, cfg.GitHubReview.InstallationID = path, "9", "3"
	cfg.ReviewBindings = []config.Binding{{Name: "homelab", Repository: "o/r", Namespace: "factory-r-homelab-review"}}
	d, err := build(context.Background(), cfg, fake.NewSimpleClientset(), quota.NewStore(), metrics.New(), slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	// Without the bot login there is no comment proxy and no comment token.
	if d.commentMinter != nil || d.comments != nil {
		t.Fatalf("comment minter without an author = %+v", d.commentMinter)
	}
	cfg.GitHubReview.CommentAuthor = "jomcgi-factory-review[bot]"
	d, err = build(context.Background(), cfg, fake.NewSimpleClientset(), quota.NewStore(), metrics.New(), slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if d.commentMinter == nil || !maps.Equal(d.commentMinter.ConnectorPermissions, map[string]string{"issues": "write", "pull_requests": "write"}) ||
		d.commentMinter.App != d.reviewMinter.App || d.reviewMinter.ConnectorPermissions["issues"] != "" ||
		d.reviewMinter.ConnectorPermissions["pull_requests"] != "read" ||
		d.comments == nil || d.comments.Minter != d.commentMinter || d.comments.Author != "jomcgi-factory-review[bot]" {
		t.Fatalf("comment minter = %+v, review minter permissions %v", d.commentMinter, d.reviewMinter.ConnectorPermissions)
	}
	// commentContentsWrite adds contents write to the comment token only:
	// the reviewer agent's git token and the check token stay read-only on
	// contents, and the config's own map does not change.
	cfg.GitHubReview.CommentContentsWrite = true
	d, err = build(context.Background(), cfg, fake.NewSimpleClientset(), quota.NewStore(), metrics.New(), slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(d.commentMinter.ConnectorPermissions, map[string]string{"issues": "write", "pull_requests": "write", "contents": "write"}) ||
		len(d.commentMinter.AgentPermissions) != 0 ||
		d.reviewMinter.Client != nil || len(d.reviewMinter.AgentPermissions) != 0 ||
		d.reviewMinter.SecretName != "" ||
		!maps.Equal(d.reviewMinter.ConnectorPermissions, config.Defaults().GitHubReview.ConnectorPermissions) ||
		d.reviewMinter.ConnectorPermissions["contents"] != "read" ||
		!maps.Equal(cfg.GitHubReview.CommentPermissions, map[string]string{"issues": "write", "pull_requests": "write"}) {
		t.Fatalf("comment minter with contents write = %v, review minter agent %v connector %v",
			d.commentMinter.ConnectorPermissions, d.reviewMinter.AgentPermissions, d.reviewMinter.ConnectorPermissions)
	}
	cfg.GitHubReview.CommentContentsWrite = false
	cfg.GitHubReview.CommentPermissions = map[string]string{}
	d, err = build(context.Background(), cfg, fake.NewSimpleClientset(), quota.NewStore(), metrics.New(), slog.Default())
	if err != nil || d.commentMinter != nil {
		t.Fatalf("comment minter without permissions = %+v, %v", d.commentMinter, err)
	}
}

func TestBrowserAdmin(t *testing.T) {
	idp := fakes.NewIdP(t)
	key := fakes.NewRSASigner(t, "admin")
	idp.Publish(key)
	caFile := filepath.Join(t.TempDir(), "admin-ca.pem")
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: idp.Certificate().Raw})
	if err := os.WriteFile(caFile, ca, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	cfg.Namespace = "factory"
	cfg.ActorJWT.Issuer = idp.URL
	cfg.AdminJWT.Issuer = idp.URL
	cfg.AdminJWT.CAFile = caFile
	cfg.TokenReview.AdminSubjects = []string{"system:serviceaccount:factory:admin"}
	d, err := build(context.Background(), cfg, fake.NewSimpleClientset(), quota.NewStore(), metrics.New(), slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	h := d.adminHandler(cfg, http.NotFoundHandler())
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{"GET", "/admin/codex/", 200}, {"GET", "/admin/codex/login", 200}, {"POST", "/admin/codex/login", 403}, {"GET", "/v1/models", 404},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("Authorization", "Bearer "+key.Sign(t, map[string]any{"iss": idp.URL, "aud": "factory-edge", "exp": time.Now().Add(time.Minute).Unix(), "groups": []string{"authentik Admins"}, "sub": "operator"}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Errorf("%s %s = %d, want %d", tc.method, tc.path, rec.Code, tc.status)
		}
	}
}

func TestLeaderboardTokenBoundaries(t *testing.T) {
	const repo = "jomcgi-org/homelab"
	const publisher = "system:serviceaccount:factory:factory-leaderboard"
	const connector = "system:serviceaccount:factory:factory-connector"
	var mints atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mints.Add(1)
		var body struct {
			Repositories []string
			Permissions  map[string]string
		}
		if r.Method != http.MethodPost || r.URL.Path != "/app/installations/3/access_tokens" ||
			json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Repositories) != 1 || body.Repositories[0] != "homelab" ||
			!maps.Equal(body.Permissions, map[string]string{"contents": "write", "pull_requests": "write"}) {
			t.Error("unexpected installation token request or scope")
			http.Error(w, "bad request", 400)
			return
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"token":"fixture","expires_at":"2099-01-01T00:00:00Z","repositories":[{"full_name":"jomcgi-org/homelab"}],"permissions":{"contents":"write","pull_requests":"write"}}`)
	}))
	defer api.Close()
	client := fake.NewSimpleClientset()
	client.PrependReactor("create", "tokenreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		review := action.(k8stesting.CreateAction).GetObject().(*authenticationv1.TokenReview).DeepCopy()
		review.Status = authenticationv1.TokenReviewStatus{Authenticated: true, Audiences: review.Spec.Audiences, User: authenticationv1.UserInfo{Username: review.Spec.Token}}
		return true, review, nil
	})
	cfg := config.Defaults()
	cfg.Namespace = "factory"
	cfg.ActorJWT.Issuer = fakes.NewIdP(t).URL
	cfg.GitHub.PrivateKeyFile, cfg.GitHub.AppID, cfg.GitHub.InstallationID = appKeyFile(t), "9", "3"
	cfg.GitHub.APIURL = api.URL
	cfg.Bindings = []config.Binding{{Name: "homelab", Repository: repo}, {Name: "other", Repository: "jomcgi-org/other"}}
	cfg.TokenReview.ConnectorSubjects = []string{connector}
	d, err := build(context.Background(), cfg, client, quota.NewStore(), metrics.New(), slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if d.minter.Client != nil || len(d.minter.AgentPermissions) != 0 || d.minter.SecretName != "" {
		t.Fatal("the author minter must not provision agent Secrets")
	}
	h := d.adminHandler(cfg, http.NotFoundHandler())
	for _, tc := range []struct {
		subject, route, repo string
		status               int
	}{
		{connector, "leaderboard", repo, 403},
		{"system:serviceaccount:other:factory-leaderboard", "leaderboard", repo, 403},
		{publisher, "connector", repo, 403},
		{publisher, "leaderboard", "jomcgi-org/other", 404},
		{publisher, "leaderboard", "jomcgi-org/unbound", 404},
		{publisher, "leaderboard", repo, 200},
	} {
		req := httptest.NewRequest("GET", "/github/"+tc.route+"-token?repository="+tc.repo, nil)
		req.Header.Set("Authorization", "Bearer "+tc.subject)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Errorf("%s %s %s: got %d, want %d", tc.subject, tc.route, tc.repo, rec.Code, tc.status)
		}
	}
	if mints.Load() != 1 {
		t.Errorf("got %d mints, want 1", mints.Load())
	}
}

func TestQuotaMetricProviders(t *testing.T) {
	store := quota.NewStore()
	now := time.Now().UTC()
	want := map[string]float64{"codex": 0, "claude": 1}
	for provider, status := range map[string]string{"codex": "allowed", "claude": "rejected"} {
		if err := store.Put(provider, quota.Observation{Status: status, ObservedAt: now.Format(time.RFC3339Nano)}, now); err != nil {
			t.Fatal(err)
		}
	}
	registry := prometheus.NewPedanticRegistry()
	registry.MustRegister(quotaCollector(store))
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, family := range families {
		if family.GetName() != "factory_broker_quota_exhausted" {
			continue
		}
		for _, metric := range family.Metric {
			for _, label := range metric.Label {
				if label.GetName() == "provider" {
					got[label.GetValue()] = metric.GetGauge().GetValue()
				}
			}
		}
	}
	if !maps.Equal(got, want) {
		t.Fatalf("quota readings = %v, want %v", got, want)
	}
}

func TestRunConfigErrors(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	for _, tc := range []struct {
		name, contents, prefix string
	}{
		{"missing file", "", "read config:"},
		{"malformed YAML", "namespace: [", "parse config:"},
		{"unknown option", "unknownOption: true", "parse config:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "broker.yaml")
			if tc.contents != "" {
				if err := os.WriteFile(path, []byte(tc.contents), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("BROKER_CONFIG", path)
			if err := run(slog.Default()); err == nil || !strings.HasPrefix(err.Error(), tc.prefix) {
				t.Fatalf("run returned %v, want %q", err, tc.prefix)
			}
		})
	}
}

func TestWaitForServersReportsListenerFailure(t *testing.T) {
	failures := make(chan error, 1)
	failures <- io.ErrUnexpectedEOF
	open := errors.New("a call is not settled")
	err := waitForServers(t.Context(), nil, failures, time.Minute, func() error { return open })
	if !errors.Is(err, io.ErrUnexpectedEOF) || !errors.Is(err, open) {
		t.Fatalf("lost an error: %v", err)
	}
}

func TestWaitForServersDrainsAfterCancellation(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(release) }) }
	active := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))
	defer active.Close()
	defer finish()
	idle := httptest.NewServer(http.NotFoundHandler())
	defer idle.Close()
	var draining sync.WaitGroup
	for _, server := range []*httptest.Server{active, idle} {
		draining.Add(1)
		server.Config.RegisterOnShutdown(draining.Done)
	}

	response := make(chan error, 1)
	go func() {
		resp, err := active.Client().Get(active.URL)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode != http.StatusNoContent {
				err = fmt.Errorf("response status %d", resp.StatusCode)
			}
		}
		response <- err
	}()
	deadline, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	select {
	case <-entered:
	case <-deadline.Done():
		t.Fatal("request did not reach handler")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	done := make(chan error, 1)
	go func() {
		done <- waitForServers(ctx, []*http.Server{active.Config, idle.Config}, nil, time.Minute, func() error { return nil })
	}()
	stopped := make(chan struct{})
	go func() { draining.Wait(); close(stopped) }()
	select {
	case <-stopped:
	case <-deadline.Done():
		t.Fatal("a listener still accepts calls while an open one drains")
	}
	finish()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-deadline.Done():
		t.Fatal("shutdown did not finish")
	}
	if err := <-response; err != nil {
		t.Fatal(err)
	}
	if resp, err := idle.Client().Get(idle.URL); err == nil {
		resp.Body.Close()
		t.Fatal("idle listener still accepts requests")
	}
}

// invariant: HOME-2253-2
func TestWaitForServersCutsCallsAfterTheDrain(t *testing.T) {
	for name, call := range map[string]http.HandlerFunc{
		"waits for the provider": func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() },
		"waits for the actor": func(w http.ResponseWriter, _ *http.Request) {
			for err := error(nil); err == nil; {
				_, err = w.Write(make([]byte, 1<<20))
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			ended := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(ended)
				w.(http.Flusher).Flush()
				call(w, r)
			}))
			defer server.Close()
			resp, err := server.Client().Get(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			sigterm, cancel := context.WithCancel(t.Context())
			cancel()
			if err := waitForServers(sigterm, []*http.Server{server.Config}, nil, 10*time.Millisecond, func() error {
				select {
				case <-ended:
					return nil
				case <-time.After(10 * time.Second):
					return errors.New("the call is still open")
				}
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// invariant: HOME-2253-2
func TestShutdownWaitsForOpenReservations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, err := v2grants.Open("host=127.0.0.1 port=1 sslmode=disable") // nothing listens there
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		d := &deps{relay: &relay.Relay{}, claude: &relay.Claude{}}
		settle := d.useV2Grants(&v2grants.Store{DB: db, Logger: slog.New(slog.DiscardHandler)})
		if err := settle(); err != nil {
			t.Fatalf("no call is open: %v", err)
		}
		for name, grants := range map[string]relay.V2GrantEnforcer{"codex": d.relay.V2Grants, "claude": d.claude.V2Grants} {
			if _, err := grants.ReserveCall(t.Context(), name, actorjwt.Identity{ActorUID: "uid"}, name, "model", 1); err == nil {
				t.Fatalf("%s: reserved without Postgres", name)
			}
		}
		begin := time.Now()
		if err := settle(); err == nil || !strings.Contains(err.Error(), "2 v2 reservations") || time.Since(begin) != settleTime {
			t.Errorf("stopped after %s with two open reservations: %v", time.Since(begin), err)
		}
		time.Sleep(2 * time.Hour) // until the store has given up
		if err := settle(); err != nil {
			t.Error(err)
		}
	})
}

func TestBuildTaskPinOwnerOverlap(t *testing.T) {
	for _, tc := range []struct {
		name, coding, review string
		wantRoute, wantError bool
	}{
		{"both disabled", "", "", false, false},
		{"coding only", "https://coding.invalid", "", true, false},
		{"review only", "", "https://review.invalid", true, false},
		{"ambiguous namespace", "https://coding.invalid", "https://review.invalid", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Defaults()
			cfg.ActorJWT.Issuer = "https://issuer.invalid"
			cfg.TaskPinOwnerURL, cfg.ReviewTaskPinOwnerURL = tc.coding, tc.review
			cfg.Bindings = []config.Binding{{Namespace: "shared"}}
			cfg.ReviewBindings = []config.Binding{{Namespace: "shared"}}
			d, err := build(t.Context(), cfg, fake.NewSimpleClientset(), quota.NewStore(), metrics.New(), slog.Default())
			if tc.wantError {
				if d != nil || err == nil || !strings.Contains(err.Error(), "ambiguous task pin owner in shared") {
					t.Fatalf("expected ambiguous owner error, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if (d.taskPin != nil) != tc.wantRoute {
				t.Errorf("task pin handler present = %t, want %t", d.taskPin != nil, tc.wantRoute)
			}
		})
	}
}
