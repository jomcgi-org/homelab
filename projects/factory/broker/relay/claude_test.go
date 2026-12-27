package relay

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/broker/internal/fakes"
	"github.com/jomcgi/homelab/projects/factory/broker/metrics"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/quota"
)

const (
	claudeSubject = "actor/factory-intsec/audit"
	claudeModel   = "claude-test-model"
	claudeBody    = `{"model":"claude-test-model","max_tokens":16,"messages":[{"role":"user","content":"private prompt"}],"stream":true}`
	claudeToken   = "test-subscription-token"
)

type claudeHarness struct {
	*Claude
	idp    *fakes.IdP
	signer fakes.Signer
	calls  atomic.Int32
	logs   bytes.Buffer
	logMu  sync.Mutex
}

func newClaudeHarness(t *testing.T, respond http.HandlerFunc) *claudeHarness {
	t.Helper()
	h := &claudeHarness{idp: fakes.NewIdP(t), signer: fakes.NewECSigner(t, "claude-test")}
	h.idp.Publish(h.signer)
	logger := slog.New(slog.NewJSONHandler(lockedWriter{&h.logMu, &h.logs}, nil))
	verifier, err := actorjwt.New(actorjwt.Options{Issuer: h.idp.URL, Audience: audience, HTTPClient: h.idp.Client(), Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.calls.Add(1)
		if respond != nil {
			respond(w, r)
		}
	}))
	t.Cleanup(upstream.Close)
	h.Claude = &Claude{
		Verifier: verifier, Upstream: upstream.URL, Client: upstream.Client(), Logger: logger, Metrics: metrics.New(),
		TokenFile: filepath.Join(t.TempDir(), "token"), ModelAllowlist: map[string][]string{claudeSubject: {claudeModel}},
	}
	h.setToken(t, claudeToken+"\n")
	return h
}

func (h *claudeHarness) setToken(t *testing.T, token string) {
	t.Helper()
	if err := os.WriteFile(h.TokenFile, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (h *claudeHarness) request(t *testing.T, path, body string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("X-Api-Key", h.signer.Sign(t, fakes.ActorClaims(h.idp.URL, audience, "factory-intsec", "audit", time.Now())))
	r.Header.Set("User-Agent", "claude-cli/2.1.285 (external, cli)")
	r.Header.Set("X-App", "cli")
	r.Header.Set("Content-Type", "application/json")
	return r
}

func claudeError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != status || body["factory_error"] != code {
		t.Fatalf("response = %d %s, want %d %s", rec.Code, rec.Body, status, code)
	}
}

func TestClaudeAuthenticatesAndDefaultsToDeny(t *testing.T) {
	h := newClaudeHarness(t, nil)
	for _, path := range []string{"/anthropic/v1/messages", "/anthropic/v1/messages/count_tokens"} {
		for _, tc := range []struct {
			name   string
			change func(*http.Request)
			status int
			code   string
		}{
			{"missing", func(r *http.Request) { r.Header.Del("X-Api-Key") }, 401, ErrActorUnauthenticated},
			{"provider key", func(r *http.Request) { r.Header.Set("X-Api-Key", "not-an-actor-jwt") }, 401, ErrActorUnauthenticated},
			{"ambiguous", func(r *http.Request) { r.Header.Set("Authorization", "Bearer anything") }, 401, ErrActorUnauthenticated},
			{"duplicate", func(r *http.Request) { r.Header.Add("X-Api-Key", r.Header.Get("X-Api-Key")) }, 401, ErrActorUnauthenticated},
			{"audience", func(r *http.Request) {
				r.Header.Set("X-Api-Key", h.signer.Sign(t, fakes.ActorClaims(h.idp.URL, "other", "factory-intsec", "audit", time.Now())))
			}, 401, ErrActorUnauthenticated},
			{"expired", func(r *http.Request) {
				r.Header.Set("X-Api-Key", h.signer.Sign(t, fakes.ActorClaims(h.idp.URL, audience, "factory-intsec", "audit", time.Now().Add(-time.Hour))))
			}, 401, ErrActorUnauthenticated},
			{"signature", func(r *http.Request) {
				signer := fakes.NewECSigner(t, h.signer.Kid)
				r.Header.Set("X-Api-Key", signer.Sign(t, fakes.ActorClaims(h.idp.URL, audience, "factory-intsec", "audit", time.Now())))
			}, 401, ErrActorUnauthenticated},
			{"other actor", func(r *http.Request) {
				r.Header.Set("X-Api-Key", h.signer.Sign(t, fakes.ActorClaims(h.idp.URL, audience, "factory-intsec", "other", time.Now())))
			}, 403, ErrClaudeModelDenied},
			{"other namespace", func(r *http.Request) {
				r.Header.Set("X-Api-Key", h.signer.Sign(t, fakes.ActorClaims(h.idp.URL, audience, "other", "audit", time.Now())))
			}, 403, ErrClaudeModelDenied},
			{"SDK", func(r *http.Request) { r.Header.Set("User-Agent", "anthropic-sdk") }, 403, ErrClaudeClientRequired},
			{"no app", func(r *http.Request) { r.Header.Del("X-App") }, 403, ErrClaudeClientRequired},
		} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				r := h.request(t, path, claudeBody)
				tc.change(r)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, r)
				claudeError(t, rec, tc.status, tc.code)
			})
		}
		h.ModelAllowlist = nil
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, h.request(t, path, claudeBody))
		claudeError(t, rec, 403, ErrClaudeModelDenied)
		h.ModelAllowlist = map[string][]string{claudeSubject: {claudeModel}}
	}
	if h.calls.Load() != 0 {
		t.Fatal("denied request reached upstream")
	}
}

func TestClaudeValidatesModelAndRoutesBeforeUpstream(t *testing.T) {
	h := newClaudeHarness(t, nil)
	h.MaxRequestBytes = 512
	for _, path := range []string{"/anthropic/v1/messages", "/anthropic/v1/messages/count_tokens"} {
		for _, tc := range []struct {
			body   string
			status int
			code   string
		}{
			{`{"model":"other"}`, 403, ErrClaudeModelDenied},
			{`{"model":"claude-test-model","model":"other"}`, 403, ErrClaudeModelDenied},
			{`{"Model":"other","model":"claude-test-model"}`, 400, "bad_request"},
			{`{"model":null}`, 400, "bad_request"},
			{`{"model":[]}`, 400, "bad_request"},
			{`{}`, 400, "bad_request"},
			{`null`, 400, "bad_request"},
			{`[]`, 400, "bad_request"},
			{`{"model":"claude-test-model"} {}`, 400, "bad_request"},
			{strings.Repeat(" ", 513), 413, ErrRequestTooLarge},
		} {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, h.request(t, path, tc.body))
			claudeError(t, rec, tc.status, tc.code)
		}
	}
	for _, path := range []string{"/anthropic/v1/models", "/anthropic/v1/messages/", "/anthropic/v1/messages/batches"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, h.request(t, path, claudeBody))
		claudeError(t, rec, 404, ErrNotFound)
	}
	r := h.request(t, "/anthropic/v1/messages", claudeBody)
	r.Method = http.MethodGet
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	claudeError(t, rec, 404, ErrNotFound)
	r = h.request(t, "/anthropic/v1/messages", claudeBody)
	r.Header.Set("Content-Encoding", "gzip")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	claudeError(t, rec, 415, "bad_request")
	if h.calls.Load() != 0 {
		t.Fatal("invalid request reached upstream")
	}
}

func TestClaudeForwardsOnlyProviderCredentialAndRotatesFile(t *testing.T) {
	wantToken := claudeToken
	h := newClaudeHarness(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages/count_tokens" || r.URL.RawQuery != "beta=true" {
			t.Errorf("target = %s", r.URL)
		}
		if r.Header.Get("Authorization") != "Bearer "+wantToken {
			t.Error("upstream did not receive the current subscription token")
		}
		for _, name := range []string{"X-Api-Key", "Cookie", "X-Forwarded-For", "Proxy-Authorization", "Chatgpt-Account-Id"} {
			if r.Header.Get(name) != "" {
				t.Errorf("forwarded forbidden header %s", name)
			}
		}
		if r.Header.Get("Anthropic-Version") != "2023-06-01" || r.Header.Get("Anthropic-Beta") != "claude-code-20250219,"+ClaudeOAuthBeta || r.Header.Get("X-App") != "cli" {
			t.Error("lost Claude Code protocol headers")
		}
		var payload map[string]any
		if json.NewDecoder(r.Body).Decode(&payload) != nil || payload["model"] != claudeModel || payload["messages"] == nil {
			t.Error("lost request payload")
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "private=upstream")
		w.Header().Set("Authorization", "must-not-return")
		_, _ = io.WriteString(w, `{"input_tokens":8}`)
	})
	for _, bearer := range []bool{false, true} {
		r := h.request(t, "/anthropic/v1/messages/count_tokens?beta=true", claudeBody)
		r.Header.Set("Anthropic-Beta", "claude-code-20250219")
		r.Header.Set("Cookie", "sandbox-cookie")
		r.Header.Set("X-Forwarded-For", "spoofed")
		jwt := r.Header.Get("X-Api-Key")
		if bearer {
			wantToken = "rotated-subscription-token"
			h.setToken(t, wantToken)
			r.Header.Del("X-Api-Key")
			r.Header.Set("Authorization", "Bearer "+jwt)
		}
		exporter := traceExporter(t)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != 200 || rec.Body.String() != `{"input_tokens":8}` || rec.Header().Get("Set-Cookie") != "" || rec.Header().Get("Authorization") != "" {
			t.Fatalf("count_tokens response = %d %s", rec.Code, rec.Body)
		}
		if spans := exporter.GetSpans(); len(spans) != 1 || !slices.Contains(spans[0].Attributes, attribute.String("actor.subject", claudeSubject)) {
			t.Fatal("missing actor attribution on the relay span")
		}
		if strings.Contains(h.logs.String(), claudeSubject) {
			t.Fatal("relay logged per-request attribution")
		}
		for _, secret := range []string{jwt, claudeToken, wantToken, "private prompt", "sandbox-cookie"} {
			if strings.Contains(h.logs.String(), secret) {
				t.Fatal("credential or request content logged")
			}
		}
	}
}

func TestClaudeStreamsBeforeCompletion(t *testing.T) {
	gate := make(chan struct{})
	var release sync.Once
	defer release.Do(func() { close(gate) })
	first := "event: message_start\ndata: {\"type\":\"message_start\"}\n\n"
	last := "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	h := newClaudeHarness(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, first)
		w.(http.Flusher).Flush()
		select {
		case <-gate:
			_, _ = io.WriteString(w, last)
		case <-r.Context().Done():
		}
	})
	srv := httptest.NewServer(h)
	defer srv.Close()
	r := h.request(t, srv.URL+"/anthropic/v1/messages", claudeBody)
	r.RequestURI = ""
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := srv.Client().Do(r.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	reader := bufio.NewReader(resp.Body)
	got := make([]byte, len(first))
	if _, err := io.ReadFull(reader, got); err != nil || string(got) != first {
		t.Fatalf("first event was not streamed: %q, %v", got, err)
	}
	release.Do(func() { close(gate) })
	rest, err := io.ReadAll(reader)
	if err != nil || string(rest) != last || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream completion = %q, %v", rest, err)
	}
}

func TestClaudeUpstreamErrors(t *testing.T) {
	for _, status := range []int{401, 403, 429, 500} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			const body = `{"type":"error","error":{"type":"rate_limit_error","message":"retry"}}`
			h := newClaudeHarness(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", "17")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, body)
			})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, h.request(t, "/anthropic/v1/messages", claudeBody))
			if status == 429 {
				if rec.Code != status || rec.Body.String() != body || rec.Header().Get("Retry-After") != "17" {
					t.Fatalf("429 not passed through: %d %s", rec.Code, rec.Body)
				}
			} else {
				code := ErrClaudeUpstream
				if status == 401 {
					code = ErrClaudeLoginRequired
				}
				claudeError(t, rec, status, code)
			}
			if h.calls.Load() != 1 {
				t.Fatal("upstream error was retried")
			}
		})
	}
}

func TestClaudeOAuthBetaIsAlwaysPresentOnce(t *testing.T) {
	h := newClaudeHarness(t, func(w http.ResponseWriter, r *http.Request) {
		betas := strings.Split(r.Header.Get("Anthropic-Beta"), ",")
		count := 0
		for _, beta := range betas {
			if strings.TrimSpace(beta) == ClaudeOAuthBeta {
				count++
			}
		}
		if count != 1 {
			t.Errorf("OAuth beta count = %d, want 1", count)
		}
	})
	for _, beta := range []string{"", ClaudeOAuthBeta, "claude-code-20250219"} {
		r := h.request(t, "/anthropic/v1/messages", claudeBody)
		if beta != "" {
			r.Header.Set("Anthropic-Beta", beta)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != 200 {
			t.Fatalf("request with beta %q returned %d", beta, rec.Code)
		}
	}
	// Invalid upstream configuration exercises the classified error without
	// making a network request or logging the transport's raw error text.
	h.Upstream = "https://[invalid"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, h.request(t, "/anthropic/v1/messages", claudeBody))
	claudeError(t, rec, 502, ErrClaudeUpstreamUnreachable)
	if h.calls.Load() != 3 {
		t.Fatal("failed request reached upstream")
	}
}

func TestClaudeTokenUnavailableAndNoRedirect(t *testing.T) {
	h := newClaudeHarness(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/credential-leak", http.StatusTemporaryRedirect)
	})
	for _, token := range []string{"", "invalid\ncredential"} {
		h.setToken(t, token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, h.request(t, "/anthropic/v1/messages", claudeBody))
		claudeError(t, rec, 503, ErrClaudeTokenUnavailable)
	}
	if err := os.Remove(h.TokenFile); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, h.request(t, "/anthropic/v1/messages", claudeBody))
	claudeError(t, rec, 503, ErrClaudeTokenUnavailable)
	if h.calls.Load() != 0 {
		t.Fatal("missing token reached upstream")
	}
	h.setToken(t, claudeToken)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, h.request(t, "/anthropic/v1/messages", claudeBody))
	claudeError(t, rec, 502, ErrClaudeUpstream)
	if h.calls.Load() != 1 || rec.Header().Get("Location") != "" {
		t.Fatal("redirect followed or exposed")
	}
}

func TestClaudeIdleTimeoutCancellationAndConcurrency(t *testing.T) {
	started := make(chan struct{}, 1)
	canceled := make(chan struct{}, 1)
	h := newClaudeHarness(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		started <- struct{}{}
		<-r.Context().Done()
		canceled <- struct{}{}
	})
	h.MaxConcurrent = 1
	h.StreamIdleTimeout = time.Second
	for _, cancelActor := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		r := h.request(t, "/anthropic/v1/messages", claudeBody).WithContext(ctx)
		go func() {
			h.ServeHTTP(httptest.NewRecorder(), r)
			close(done)
		}()
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			cancel()
			t.Fatal("upstream never started")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, h.request(t, "/anthropic/v1/messages/count_tokens", claudeBody))
		claudeError(t, rec, 503, ErrRelayBusy)
		if cancelActor {
			cancel()
		}
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			cancel()
			t.Fatal("idle or canceled stream held a slot")
		}
		cancel()
		select {
		case <-canceled:
		case <-time.After(5 * time.Second):
			t.Fatal("upstream was not canceled")
		}
	}
	if h.calls.Load() != 2 {
		t.Fatal("slot was not released")
	}
}

func TestClaudeTrace(t *testing.T) {
	exporter := traceExporter(t)
	h := newClaudeHarness(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: "+`{"type":"message_start","message":{"usage":{"input_tokens":10,"cache_read_input_tokens":5,"output_tokens":1}}}`+"\n\n")
		io.WriteString(w, "data: "+`{"type":"message_delta","usage":{"output_tokens":8}}`+"\n\n")
	})
	req := h.request(t, "/anthropic/v1/messages", claudeBody)
	parent, endParent := requestParent(req)
	defer endParent()
	req = req.WithContext(parent)
	req.Header.Set("Session_id", "private-client-session")

	h.ServeHTTP(httptest.NewRecorder(), req)
	spans := exporter.GetSpans()
	if len(spans) != 1 || spans[0].Parent.IsValid() || spans[0].SpanContext.TraceID() == trace.SpanContextFromContext(parent).TraceID() {
		t.Fatal("expected one root span")
	}
	attrs := attribute.NewSet(spans[0].Attributes...)
	for key, want := range map[string]string{"grant.name": "claude", "binding.namespace": "factory-intsec", "quota.state": "unmanaged", "http.response.status_code": "200", "gen_ai.request.model": claudeModel, "gen_ai.usage.input_tokens": "15", "gen_ai.usage.cache_read.input_tokens": "5", "gen_ai.usage.output_tokens": "8"} {
		v, ok := attrs.Value(attribute.Key(key))
		if !ok || v.Emit() != want {
			t.Errorf("incorrect attribute %s", key)
		}
	}
	for _, attr := range spans[0].Attributes {
		for _, secret := range []string{req.Header.Get("X-Api-Key"), claudeToken, "private prompt", "private-client-session"} {
			if strings.Contains(attr.Value.Emit(), secret) {
				t.Fatal("credential or payload in span")
			}
		}
	}
}

func TestClaudeBodyBudget(t *testing.T) {
	var h *claudeHarness
	h = newClaudeHarness(t, func(http.ResponseWriter, *http.Request) {
		if h.calls.Load() != 1 {
			t.Error("over-budget request reached upstream")
			return
		}
		// The first handler holds its reservation until this upstream returns.
		next := h.request(t, "/anthropic/v1/messages/count_tokens", claudeBody)
		unread := strings.NewReader(claudeBody)
		next.Body = io.NopCloser(unread)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, next)
		if rec.Code != http.StatusServiceUnavailable || unread.Len() != len(claudeBody) {
			t.Errorf("saturated relay returned %d and read %d bytes", rec.Code, len(claudeBody)-unread.Len())
		}
	})
	r := h.request(t, "/anthropic/v1/messages", claudeBody)
	r.ContentLength = -1 // Chunked callers reserve the full possible body.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK || h.calls.Load() != 1 {
		t.Fatalf("first request returned %d, upstream calls = %d", rec.Code, h.calls.Load())
	}
}

func TestClaudeRequestModelIgnoresNestedKeys(t *testing.T) {
	body := []byte(`{"items":[{"model":"other","text":"},\"model\""}],"m\u006fdel":"allowed"}`)
	model, ambiguous := claudeRequestModel(body, []string{"allowed"})
	if model != "allowed" || ambiguous {
		t.Fatalf("model = %q, ambiguous = %v", model, ambiguous)
	}
}

func TestClaudeRejectsOverlongModelToken(t *testing.T) {
	body := []byte(`{"model":"` + strings.Repeat(`\u0061`, 1<<16) + `"}`)
	if model, denied := claudeRequestModel(body, []string{"a"}); !denied || model != "" {
		t.Fatal("overlong model was decoded")
	}
}

func TestClaudeUsageAfterLargeContent(t *testing.T) {
	exporter := traceExporter(t)
	body := `{"content":[{"text":"` + strings.Repeat("x", 128<<10) + `","usage":{"output_tokens":99}}],"usage":{"input_tokens":7,"output_tokens":3}}`
	h := newClaudeHarness(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, h.request(t, "/anthropic/v1/messages", claudeBody))
	spans := exporter.GetSpans()
	if rec.Body.String() != body || len(spans) != 1 || !slices.Contains(spans[0].Attributes, attribute.Int64("gen_ai.usage.input_tokens", 7)) || !slices.Contains(spans[0].Attributes, attribute.Int64("gen_ai.usage.output_tokens", 3)) {
		t.Fatal("large response or its usage was lost")
	}
}

func TestClaudeSessionWildcardAllowlist(t *testing.T) {
	const planner = "homelab-planner"
	h := newClaudeHarness(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":1}`)
	})
	h.ModelAllowlist = map[string][]string{
		"actor/" + planner + "/session-*":       {claudeModel},
		"actor/" + planner + "/session-pinned":  {"claude-other-model"},
		"actor/" + planner + "/session-revoked": {},
	}
	for _, tc := range []struct {
		name, atespace, actor, model string
		status                       int
	}{
		{"wildcard match", planner, "session-0f8e2c", claudeModel, 200},
		{"wildcard unlisted model", planner, "session-0f8e2c", "claude-other-model", 403},
		{"other atespace", "factory-intsec", "session-0f8e2c", claudeModel, 403},
		{"no session prefix", planner, "audit", claudeModel, 403},
		{"prefix only", planner, "session-", claudeModel, 403},
		{"prefix without dash", planner, "sessionx", claudeModel, 403},
		{"exact beats wildcard", planner, "session-pinned", "claude-other-model", 200},
		{"exact denies wildcard model", planner, "session-pinned", claudeModel, 403},
		{"empty exact denies", planner, "session-revoked", claudeModel, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := h.request(t, "/anthropic/v1/messages/count_tokens", `{"model":"`+tc.model+`"}`)
			r.Header.Set("X-Api-Key", h.signer.Sign(t, fakes.ActorClaims(h.idp.URL, audience, tc.atespace, tc.actor, time.Now())))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			if tc.status == 200 {
				if rec.Code != 200 {
					t.Fatalf("response = %d %s, want 200", rec.Code, rec.Body)
				}
				return
			}
			claudeError(t, rec, tc.status, ErrClaudeModelDenied)
		})
	}
	if got := h.calls.Load(); got != 2 {
		t.Fatalf("upstream calls = %d, want 2", got)
	}
}

func TestClaudeQuotaRecovery(t *testing.T) {
	reset := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	elapsed := reset.Add(-2 * time.Hour)
	var calls atomic.Int32
	h := newClaudeHarness(t, func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			w.Header().Set("Retry-After", reset.Format(http.TimeFormat))
			w.WriteHeader(429)
		case 2:
			w.Header().Set("Retry-After", elapsed.Format(http.TimeFormat))
			fallthrough
		case 3:
			w.WriteHeader(429)
		}
	})
	h.Quota = quota.NewStore()
	for _, want := range []struct {
		code      int
		exhausted bool
		reset     string
	}{
		{429, true, reset.Format(time.RFC3339)},
		{429, false, elapsed.Format(time.RFC3339)},
		{429, true, ""},
		{200, false, ""},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, h.request(t, "/anthropic/v1/messages", claudeBody))
		if rec.Code != want.code {
			t.Fatalf("response %d: %s", rec.Code, rec.Body)
		}
		rec = httptest.NewRecorder()
		h.QuotaHandler().ServeHTTP(rec, httptest.NewRequest("GET", "/claude/quota", nil))
		var status QuotaStatus
		if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
			t.Fatal(err)
		}
		if status.ReceivedAt == "" || status.Exhausted != want.exhausted || status.ResetsAt != want.reset {
			t.Fatalf("after %d: %+v", want.code, status)
		}
	}
}

func TestClaudeAPIKeyMode(t *testing.T) {
	h := newClaudeHarness(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "test-api-key" || len(r.Header.Values("Authorization")) != 0 || strings.Join(r.Header.Values("Anthropic-Beta"), ",") != "other" {
			t.Error("unexpected upstream credential or beta flags")
		}
	})
	h.APIKeyMode = true
	h.setToken(t, "test-api-key\n")
	r := h.request(t, "/anthropic/v1/messages", claudeBody)
	r.Header.Set("Anthropic-Beta", ClaudeOAuthBeta+", other")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK || h.calls.Load() != 1 {
		t.Fatal("request did not reach upstream")
	}
}

type claudeTokenSink struct {
	mu          sync.Mutex
	actors      []actorjwt.Identity
	usage       []TokenUsage
	calls       []int64
	beginErr    error
	completeErr error
	onComplete  func(TokenUsage)
}

func (s *claudeTokenSink) Begin(_ context.Context, id actorjwt.Identity) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.beginErr != nil {
		return 0, s.beginErr
	}
	s.actors = append(s.actors, id)
	return int64(len(s.actors)), nil
}

func (s *claudeTokenSink) Complete(_ context.Context, call int64, u TokenUsage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.completeErr != nil {
		return s.completeErr
	}
	s.calls = append(s.calls, call)
	s.usage = append(s.usage, u)
	if s.onComplete != nil {
		s.onComplete(u)
	}
	return nil
}

func TestClaudeRecordsTokenUsageForJSONAndSSE(t *testing.T) {
	var respond func(http.ResponseWriter, *http.Request)
	h := newClaudeHarness(t, func(w http.ResponseWriter, r *http.Request) {
		respond(w, r)
	})
	sink := &claudeTokenSink{}
	h.TokenUsage = sink

	// 1. SSE stream persists usage before forwarding message_stop to client.
	persistedBeforeStop := false
	const sseStart = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_sse_1\",\"model\":\"claude-opus-4-6\",\"usage\":{\"input_tokens\":100,\"cache_read_input_tokens\":40,\"cache_creation_input_tokens\":10,\"output_tokens\":1,\"service_tier\":\"standard\"}}}\n\n"
	const sseDelta = "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":25}}\n\n"
	const sseStop = "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	respond = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sseStart+sseDelta+sseStop)
	}
	rec := httptest.NewRecorder()
	sink.onComplete = func(TokenUsage) {
		persistedBeforeStop = !strings.Contains(rec.Body.String(), "message_stop")
	}
	h.ServeHTTP(rec, h.request(t, "/anthropic/v1/messages", claudeBody))
	sink.onComplete = nil
	if rec.Code != 200 || !persistedBeforeStop {
		t.Fatalf("SSE status=%d persistedBeforeStop=%v", rec.Code, persistedBeforeStop)
	}

	// 2. SSE without message_stop still persists on EOF.
	respond = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_sse_eof\",\"model\":\"claude-opus-4-6\",\"usage\":{\"input_tokens\":10,\"output_tokens\":2}}}\n\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":9}}\n\n")
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, h.request(t, "/anthropic/v1/messages", claudeBody))
	if rec.Code != 200 {
		t.Fatalf("SSE EOF status=%d", rec.Code)
	}

	// 3. Non-streaming JSON with 128 KiB content preserves body and records usage.
	largeJSON := `{"id":"msg_json_1","model":"claude-sonnet-4-6","content":[{"text":"` + strings.Repeat("x", 128<<10) + `"}],"usage":{"input_tokens":7,"cache_read_input_tokens":3,"cache_creation_input_tokens":2,"output_tokens":11,"service_tier":"priority"}}`
	respond = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, largeJSON)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, h.request(t, "/anthropic/v1/messages", claudeBody))
	if rec.Code != 200 || rec.Body.String() != largeJSON {
		t.Fatalf("JSON status=%d len=%d", rec.Code, rec.Body.Len())
	}

	// 4. count_tokens does not record a call or increment missing.
	respond = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":42}`)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, h.request(t, "/anthropic/v1/messages/count_tokens", claudeBody))
	if rec.Code != 200 {
		t.Fatalf("count_tokens status=%d", rec.Code)
	}

	// 5. Missing usage on 2xx increments missing metric.
	respond = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_no_usage"}`)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, h.request(t, "/anthropic/v1/messages", claudeBody))
	if rec.Code != 200 {
		t.Fatalf("missing usage status=%d", rec.Code)
	}

	// 6. Upstream 429 does not record usage or increment missing.
	respond = func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"type":"error"}`)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, h.request(t, "/anthropic/v1/messages", claudeBody))
	if rec.Code != 429 {
		t.Fatalf("429 status=%d", rec.Code)
	}

	// 7. Begin and Complete failures do not break the response.
	respond = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_err","model":"claude-test-model","usage":{"input_tokens":5,"output_tokens":2}}`)
	}
	sink.beginErr = errors.New("db down")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, h.request(t, "/anthropic/v1/messages", claudeBody))
	if rec.Code != 200 {
		t.Fatalf("begin error status=%d", rec.Code)
	}
	sink.beginErr = nil

	sink.completeErr = errors.New("write failed")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, h.request(t, "/anthropic/v1/messages", claudeBody))
	if rec.Code != 200 {
		t.Fatalf("complete error status=%d", rec.Code)
	}
	sink.completeErr = nil

	wantUsage := []TokenUsage{
		{ResponseID: "msg_sse_1", Input: 150, CachedInput: 40, Output: 25, Model: "claude-opus-4-6", ServiceTier: "standard"},
		{ResponseID: "msg_sse_eof", Input: 10, CachedInput: 0, Output: 9, Model: "claude-opus-4-6"},
		{ResponseID: "msg_json_1", Input: 12, CachedInput: 3, Output: 11, Model: "claude-sonnet-4-6", ServiceTier: "priority"},
	}
	if !reflect.DeepEqual(sink.usage, wantUsage) || !reflect.DeepEqual(sink.calls, []int64{1, 2, 3}) {
		t.Fatalf("recorded calls=%v usage=%+v, want %+v", sink.calls, sink.usage, wantUsage)
	}
	if len(sink.actors) != 6 {
		t.Fatalf("Begin calls = %d, want 6 (excluding count_tokens and beginErr)", len(sink.actors))
	}
	for label, want := range map[string]float64{"recorded": 3, "missing": 1, "start_error": 1, "write_error": 1} {
		if got := testutil.ToFloat64(h.Metrics.ClaudeTokenAccounting.WithLabelValues(label)); got != want {
			t.Fatalf("metric outcome=%s got %v, want %v", label, got, want)
		}
	}
}

func TestClaudeTokenObserverChunkBoundaries(t *testing.T) {
	sse := "event: message_start\r\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_c1\",\"model\":\"claude-test\",\"usage\":{\"input_tokens\":5,\"cache_read_input_tokens\":2,\"output_tokens\":1}}}\r\n\r\n" +
		"event: message_delta\r\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":7}}\r\n\r\n" +
		"event: message_stop\r\ndata: {\"type\":\"message_stop\"}\r\n\r\n"
	js := `{"id":"msg_c2","model":"claude-test","content":[{"text":"hello"}],"usage":{"input_tokens":5,"cache_read_input_tokens":2,"output_tokens":7}}`
	for _, tc := range []struct {
		name, body, id string
		sse            bool
	}{
		{"sse", sse, "msg_c1", true},
		{"json", js, "msg_c2", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []TokenUsage
			obs := &tokenObserver{claude: true, sse: tc.sse, onUsage: func(u TokenUsage) { got = append(got, u) }}
			for i := 0; i < len(tc.body); i++ {
				obs.write([]byte{tc.body[i]})
			}
			obs.finish()
			want := []TokenUsage{{ResponseID: tc.id, Input: 7, CachedInput: 2, Output: 7, Model: "claude-test"}}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}
}

func TestClaudeShedsConfiguredAtespacesOnWarning(t *testing.T) {
	now := time.Date(2026, 4, 18, 12, 0, 0, 0, time.UTC)
	reset := now.Add(2 * time.Hour)
	var statusHeader string
	var resetHeader string
	h := newClaudeHarness(t, func(w http.ResponseWriter, _ *http.Request) {
		if statusHeader != "" {
			w.Header().Set("Anthropic-Ratelimit-Unified-Status", statusHeader)
		}
		if resetHeader != "" {
			w.Header().Set("Anthropic-Ratelimit-Unified-Reset", resetHeader)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","usage":{"input_tokens":1,"output_tokens":1}}`)
	})
	h.Quota = quota.NewStore()
	h.Now = func() time.Time { return now }
	h.QuotaProbeInterval = 30 * time.Minute
	h.ShedOnWarningAtespaces = []string{"factory-r-homelab-review"}
	h.ModelAllowlist = map[string][]string{
		"actor/factory-r-homelab-review/session-*":  {claudeModel},
		"actor/factory-r-homelab-planner/session-*": {claudeModel},
	}
	reqFor := func(atespace string) *http.Request {
		r := h.request(t, "/anthropic/v1/messages", claudeBody)
		r.Header.Set("X-Api-Key", h.signer.Sign(t, fakes.ActorClaims(h.idp.URL, audience, atespace, "session-1", time.Now())))
		return r
	}
	quotaStatus := func() QuotaStatus {
		rec := httptest.NewRecorder()
		h.QuotaHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/claude/quota", nil))
		var s QuotaStatus
		if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil {
			t.Fatal(err)
		}
		return s
	}

	// Upstream enters allowed_warning with a reset timestamp.
	statusHeader = "allowed_warning"
	resetHeader = strconv.FormatInt(reset.Unix(), 10)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, reqFor("factory-r-homelab-planner"))
	if rec.Code != 200 || h.calls.Load() != 1 {
		t.Fatalf("seed warning call = %d, upstream=%d", rec.Code, h.calls.Load())
	}
	if qs := quotaStatus(); !qs.Warning || qs.Exhausted {
		t.Fatalf("quota status during warning = %+v, want Warning=true Exhausted=false", qs)
	}

	// Configured bulk atespace is shed locally with 429 and no Retry-After.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, reqFor("factory-r-homelab-review"))
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != 429 ||
		body["factory_error"] != ErrClaudeQuotaWarning ||
		body["resets_at"] != reset.Format(time.RFC3339) ||
		rec.Header().Get("Retry-After") != "" ||
		h.calls.Load() != 1 {
		t.Fatalf("shed response = %d %s headers=%v calls=%d", rec.Code, rec.Body, rec.Header(), h.calls.Load())
	}
	if got := testutil.ToFloat64(h.Metrics.ClaudeRelayRequests.WithLabelValues("quota_shed", "4xx")); got != 1 {
		t.Fatalf("quota_shed metric = %v, want 1", got)
	}

	// Non-shed atespace continues to pass through during warning.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, reqFor("factory-r-homelab-planner"))
	if rec.Code != 200 || h.calls.Load() != 2 {
		t.Fatalf("planner call during warning = %d, calls=%d", rec.Code, h.calls.Load())
	}

	// After QuotaProbeInterval, one probe from the shed atespace passes through;
	// a second immediate request is shed again.
	now = now.Add(30 * time.Minute)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, reqFor("factory-r-homelab-review"))
	if rec.Code != 200 || h.calls.Load() != 3 {
		t.Fatalf("probe call = %d, calls=%d", rec.Code, h.calls.Load())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, reqFor("factory-r-homelab-review"))
	if rec.Code != 429 || h.calls.Load() != 3 {
		t.Fatalf("post-probe shed = %d, calls=%d", rec.Code, h.calls.Load())
	}

	// Once the warning reset timestamp passes, shedding lifts; a clean 200 clears warning.
	now = reset.Add(time.Second)
	statusHeader = ""
	resetHeader = ""
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, reqFor("factory-r-homelab-review"))
	if rec.Code != 200 || h.calls.Load() != 4 {
		t.Fatalf("post-reset call = %d, calls=%d", rec.Code, h.calls.Load())
	}
	if qs := quotaStatus(); qs.Warning || qs.Exhausted {
		t.Fatalf("quota status after clean 200 = %+v, want Warning=false Exhausted=false", qs)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, reqFor("factory-r-homelab-review"))
	if rec.Code != 200 || h.calls.Load() != 5 {
		t.Fatalf("steady-state call after clear = %d, calls=%d", rec.Code, h.calls.Load())
	}
}

// A caller that waits for shed_until is the one that clears the warning, so the
// time must be the one when the relay lets its call pass (HOME-2778).
func TestClaudeQuotaSaysWhenTheRelayAcceptsACall(t *testing.T) {
	const shedSpace, otherSpace = "factory-r-homelab-review", "factory-r-homelab-planner"
	start := time.Date(2026, 4, 18, 12, 0, 0, 0, time.UTC)
	now := start
	status, reset, code := "allowed_warning", time.Time{}, http.StatusOK
	h := newClaudeHarness(t, func(w http.ResponseWriter, _ *http.Request) {
		if status != "" {
			w.Header().Set("Anthropic-Ratelimit-Unified-Status", status)
		}
		if !reset.IsZero() {
			w.Header().Set("Anthropic-Ratelimit-Unified-Reset", strconv.FormatInt(reset.Unix(), 10))
		}
		w.WriteHeader(code)
	})
	h.Quota = quota.NewStore()
	h.Now = func() time.Time { return now }
	h.ShedOnWarningAtespaces = []string{shedSpace}
	h.ModelAllowlist = map[string][]string{
		"actor/" + shedSpace + "/session-*":  {claudeModel},
		"actor/" + otherSpace + "/session-*": {claudeModel},
	}
	call := func(atespace string, want int) {
		t.Helper()
		r := h.request(t, "/anthropic/v1/messages", claudeBody)
		r.Header.Set("X-Api-Key", h.signer.Sign(t, fakes.ActorClaims(h.idp.URL, audience, atespace, "session-1", time.Now())))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != want {
			t.Fatalf("a call from %s at %s = %d, want %d", atespace, now, rec.Code, want)
		}
	}
	shows := func(atespace string, want time.Time) {
		t.Helper()
		rec := httptest.NewRecorder()
		h.QuotaHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/claude/quota?atespace="+atespace, nil))
		var got QuotaStatus
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		text := ""
		if !want.IsZero() {
			text = want.Format(time.RFC3339Nano)
		}
		if got.ShedUntil != text {
			t.Fatalf("%s at %s: shed_until = %q, want %q", atespace, now, got.ShedUntil, text)
		}
	}

	shows(shedSpace, time.Time{}) // no reading
	call(otherSpace, 200)
	shows(otherSpace, time.Time{})
	shows(shedSpace, start.Add(DefaultQuotaProbeInterval))
	call(shedSpace, 429)

	// The probe is due. A read does not claim it, and a probe that finds the
	// warning again moves the time.
	now = start.Add(DefaultQuotaProbeInterval)
	shows(shedSpace, time.Time{})
	shows(shedSpace, time.Time{})
	call(shedSpace, 200)
	shows(shedSpace, now.Add(DefaultQuotaProbeInterval))
	call(shedSpace, 429)

	// A probe that the provider does not answer leaves no reading.
	now = now.Add(DefaultQuotaProbeInterval)
	status, code = "", http.StatusInternalServerError
	call(shedSpace, 500)
	shows(shedSpace, now.Add(DefaultQuotaProbeInterval))

	// The window of the warning ends before the next probe.
	status, code, reset = "allowed_warning", 200, now.Add(5*time.Minute)
	call(otherSpace, 200)
	shows(shedSpace, reset)
	now = reset
	shows(shedSpace, time.Time{})
	call(shedSpace, 200)

	// A rejection is about each atespace, until its reset.
	now = now.Add(time.Minute)
	status, code, reset = "rejected", 429, now.Add(2*time.Hour)
	call(otherSpace, 429)
	shows(shedSpace, reset)
	shows(otherSpace, reset)
	now = reset
	shows(shedSpace, time.Time{})

	// One without a reset does not stop all calls for ever.
	reset = time.Time{}
	call(otherSpace, 429)
	shows(shedSpace, now.Add(DefaultQuotaProbeInterval))
	now = now.Add(DefaultQuotaProbeInterval)
	shows(shedSpace, time.Time{})

	status, code = "allowed", 200
	call(shedSpace, 200)
	shows(shedSpace, time.Time{})
}

// The time and the decision to shed must come from one reading: another caller
// can refresh the warning between two (HOME-2778).
func TestClaudeShedUntilUsesOneReading(t *testing.T) {
	const shedSpace = "factory-r-homelab-review"
	start := time.Date(2026, 4, 18, 12, 0, 0, 0, time.UTC)
	now := start.Add(DefaultQuotaProbeInterval)
	store := quota.NewStore()
	c := &Claude{Quota: store, ShedOnWarningAtespaces: []string{shedSpace}}
	reads := func(at time.Time) quota.View {
		t.Helper()
		obs := quota.Observation{ObservedAt: at.Format(time.RFC3339Nano), Status: "warning"}
		if err := store.PutGrant(ClaudeQuotaProvider, ClaudeQuotaProvider, obs, at); err != nil {
			t.Fatal(err)
		}
		return c.quotaView(now)
	}
	old := reads(start)
	fresh := reads(now.Add(-time.Minute)) // the store has this one from here on

	for name, tc := range map[string]struct {
		view quota.View
		want time.Time
	}{
		"the probe of the old reading is due": {old, time.Time{}},
		"the fresh reading sheds the call":    {fresh, now.Add(DefaultQuotaProbeInterval - time.Minute)},
		"no reading":                          {quota.View{}, time.Time{}},
	} {
		until := c.shedUntil(now, shedSpace, tc.view)
		_, shed := c.warningShed(now, shedSpace, tc.view, false)
		if !until.Equal(tc.want) || shed == until.IsZero() {
			t.Errorf("%s: shed_until = %s and shed = %t, want %s", name, until, shed, tc.want)
		}
	}
}
