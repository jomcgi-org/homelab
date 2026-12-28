// Package relay forwards Codex Responses and Claude Messages API calls from
// kagent actors with credentials held by the broker. The actor authenticates with
// the Substrate actor JWT the egress gateway injects; provider credentials
// never leave the broker.
package relay

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/klauspost/compress/zstd"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/broker/auth"
	"github.com/jomcgi/homelab/projects/factory/broker/grant"
	"github.com/jomcgi/homelab/projects/factory/broker/metrics"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/provider/codexchatgpt"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/quota"
)

// Error codes in the {"factory_error": ...} body. The connector classifies
// relay failures by these values.
const (
	ErrActorUnauthenticated = "actor_unauthenticated"
	ErrActorKeysUnavailable = "actor_keys_unavailable"
	ErrLoginRequired        = "codex_login_required"
	ErrGrantUnavailable     = "codex_grant_unavailable"
	ErrQuotaExhausted       = "codex_quota_exhausted"
	ErrUpstream             = "codex_upstream_error"
	ErrUpstreamUnreachable  = "codex_upstream_unreachable"
	ErrRequestTooLarge      = "request_too_large"
	ErrRelayBusy            = "relay_busy"
	ErrNotFound             = "not_found"
)

// Defaults for the zero values of the Relay's limits.
const (
	DefaultMaxRequestBytes   = 32 << 20
	DefaultStreamIdleTimeout = 5 * time.Minute
	DefaultMaxConcurrent     = 64
	// DefaultQuotaProbeInterval is how long a usage-limit refusal blocks
	// before one request goes upstream to see whether the limit has lifted.
	DefaultQuotaProbeInterval = 30 * time.Minute
)

// QuotaProvider is the quota store's provider key for Codex observations.
const QuotaProvider = "codex"

type Verifier interface {
	Verify(ctx context.Context, raw string) (actorjwt.Identity, error)
}

type TokenSource interface {
	Grant() string
	AccessToken(ctx context.Context) (grant.Token, error)
	RefreshRejected(ctx context.Context, rejected string) (grant.Token, error)
}

type Relay struct {
	Verifier   Verifier
	Tokens     TokenSource
	TokenUsage TokenRecorder
	V2Grants   V2GrantEnforcer
	// Upstream is the Codex backend prefix, such as
	// https://chatgpt.com/backend-api/codex.
	Upstream        string
	Client          *http.Client
	Quota           *quota.Store
	Metrics         *metrics.Metrics
	Logger          *slog.Logger
	MaxRequestBytes int64
	// StreamIdleTimeout cancels an upstream response that sends nothing
	// for this long. It also caps each write to the actor, and the total
	// time spent reading each 401 or 429 body, even if bytes keep arriving.
	StreamIdleTimeout time.Duration
	// MaxConcurrent caps requests in flight to the backend.
	MaxConcurrent         int
	MaxConcurrentPerActor int
	TraceModels           []string
	AllowedModels         []string
	// ReasoningEffort, when set, replaces reasoning.effort in every
	// /responses request (withEffort).
	ReasoningEffort string
	// QuotaProbeInterval lets one request through a usage-limit block this
	// often, so a reset redeemed before the window's own reset is noticed.
	QuotaProbeInterval time.Duration
	Now                func() time.Time

	actorMu      sync.Mutex
	activeActors map[string]int
	initOnce     sync.Once
	slots        chan struct{}
	quotaRec     *quotaRecorder
	lastProbe    atomic.Int64 // unix nanoseconds of the last probe let through
}

func (rl *Relay) init() {
	rl.initOnce.Do(func() {
		n := rl.MaxConcurrent
		if n <= 0 {
			n = DefaultMaxConcurrent
		}
		rl.activeActors = make(map[string]int)
		if rl.MaxConcurrentPerActor <= 0 {
			rl.MaxConcurrentPerActor = 8
		}
		rl.slots = make(chan struct{}, n)
		if rl.Quota != nil {
			rl.quotaRec = newQuotaRecorder(rl.Quota, rl.Tokens.Grant(), rl.Logger)
		}
	})
}

func (rl *Relay) acquireActor(subject string) bool {
	rl.actorMu.Lock()
	defer rl.actorMu.Unlock()
	if rl.activeActors[subject] >= rl.MaxConcurrentPerActor {
		return false
	}
	rl.activeActors[subject]++
	return true
}

func (rl *Relay) releaseActor(subject string) {
	rl.actorMu.Lock()
	defer rl.actorMu.Unlock()
	rl.activeActors[subject]--
	if rl.activeActors[subject] == 0 {
		delete(rl.activeActors, subject)
	}
}

// route is one relayed endpoint, named by its path under the base URL.
type route struct {
	method, suffix string
}

// Codex calls {baseUrl}/responses; the others are the endpoints it uses
// alongside it [I]. Anything else is refused, so the relay is not a general
// proxy onto the ChatGPT backend.
var routes = map[string]route{
	"responses":         {http.MethodPost, "responses"},
	"responses/compact": {http.MethodPost, "responses/compact"},
	"models":            {http.MethodGet, "models"},
}

func match(r *http.Request) (route, bool) {
	path := strings.TrimPrefix(r.URL.Path, "/v1")
	if rest, ok := strings.CutPrefix(path, "/effort/"); ok {
		effort, suffix, ok := strings.Cut(rest, "/")
		if !ok || !slices.Contains([]string{"low", "medium", "high", "xhigh"}, effort) {
			return route{}, false
		}
		path = suffix
	}
	rt, ok := routes[strings.TrimPrefix(path, "/")]
	if !ok || r.Method != rt.method {
		return route{}, false
	}
	return rt, true
}

// requestHeaders are the only headers forwarded to the backend: the request
// shape and the Codex routing headers. Everything else, including the actor's
// Authorization and any cookies, is dropped.
//
// The ChatGPT backend derives prompt-cache affinity from the session-id
// header. Codex 0.140.0 and later send session-id and thread-id; earlier
// releases sent session_id. Without session-id, calls of one thread land on
// any cache shard and reuse only the shared instructions prefix. Source at
// rust-v0.169.1: codex-rs/codex-api/src/requests/headers.rs (build_session_headers),
// codex-rs/codex-api/src/endpoint/responses.rs (stream_request),
// codex-rs/core/src/responses_metadata.rs (compatibility_headers) and
// codex-rs/core/src/client.rs (responses_session_id).
var requestHeaders = map[string]bool{
	"Accept": true, "Content-Type": true, "Content-Encoding": true, "User-Agent": true,
	"Openai-Beta": true, "Originator": true, "Version": true,
	"Session-Id": true, "Thread-Id": true, "X-Client-Request-Id": true,
	"Session_id": true, "Conversation_id": true,
	"X-Codex-Beta-Features": true, "X-Codex-Turn-State": true, "X-Codex-Turn-Metadata": true,
	"X-Codex-Window-Id": true, "X-Codex-Parent-Thread-Id": true,
	"X-Openai-Subagent": true,
}

func forwardRequestHeader(name string) bool { return requestHeaders[http.CanonicalHeaderKey(name)] }

// hopHeaders are never copied back to the actor.
var hopHeaders = map[string]bool{
	"Connection": true, "Keep-Alive": true, "Proxy-Authenticate": true, "Proxy-Authorization": true,
	"Te": true, "Trailer": true, "Transfer-Encoding": true, "Upgrade": true, "Set-Cookie": true, "Content-Length": true,
}

type outcome struct {
	name   string
	status int
}

func (rl *Relay) now() time.Time {
	if rl.Now != nil {
		return rl.Now()
	}
	return time.Now()
}

func (rl *Relay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := rl.now()
	ctx, span := startRelaySpan(r.Context(), "codex.relay")
	defer span.End()
	var id actorjwt.Identity
	var upstreamID string
	result := rl.serve(w, r.WithContext(ctx), &id, &upstreamID)
	finishSpan(span, rl.Tokens.Grant(), id, result)
	rl.Metrics.RelayRequests.WithLabelValues(result.name, metrics.StatusClass(result.status)).Inc()
	// Never log credentials: the actor JWT, access token and request body
	// stay out of this line.
	logUntraced(span, rl.Logger, slog.LevelInfo, "codex relay", "actor", id.Subject, "atespace", id.Atespace, "actor_uid", id.ActorUID,
		"path", r.URL.Path, "status", result.status, "outcome", result.name,
		"upstream_request_id", upstreamID, "duration_ms", rl.now().Sub(start).Milliseconds())
}

// Unobserved counts are -1 so a missing usage report is distinguishable from zero.
func startRelaySpan(ctx context.Context, name string) (context.Context, trace.Span) {
	return otel.Tracer("factory-broker").Start(ctx, name, trace.WithNewRoot(), trace.WithSpanKind(trace.SpanKindServer), trace.WithAttributes(
		attribute.String("gen_ai.request.model", "unknown"), attribute.String("quota.state", "unknown"),
		attribute.Int64("gen_ai.usage.input_tokens", -1), attribute.Int64("gen_ai.usage.cache_read.input_tokens", -1), attribute.Int64("gen_ai.usage.output_tokens", -1)))
}

func finishSpan(span trace.Span, grant string, id actorjwt.Identity, result outcome) {
	span.SetAttributes(attribute.String("grant.name", grant), attribute.String("binding.namespace", id.Atespace), attribute.String("actor.subject", id.Subject), attribute.String("actor.uid", id.ActorUID), attribute.Int("http.response.status_code", result.status), attribute.String("relay.outcome", result.name))
	if session := id.SessionID(); session != "" {
		span.SetAttributes(attribute.String("factory.session.id", session))
	}
	if result.name == "quota_exhausted" {
		span.SetAttributes(attribute.String("quota.state", "exhausted"))
	}
	if result.name != "ok" {
		span.RecordError(errors.New(result.name))
		span.SetStatus(codes.Error, result.name)
	}
}

func (rl *Relay) serve(w http.ResponseWriter, r *http.Request, id *actorjwt.Identity, upstreamID *string) outcome {
	rl.init()
	rt, ok := match(r)
	if !ok {
		return writeError(w, http.StatusNotFound, ErrNotFound, "not_found", nil)
	}
	raw, ok := auth.BearerToken(r)
	if !ok {
		return refuseActor(w, rl.Metrics, &actorjwt.Error{Reason: actorjwt.ReasonMalformed})
	}
	identity, err := rl.Verifier.Verify(r.Context(), raw)
	if err != nil {
		return refuseActor(w, rl.Metrics, err)
	}
	*id = identity

	if until, blocked := rl.quotaBlock(rl.now(), false); blocked {
		return writeQuota(w, until)
	}
	trace.SpanFromContext(r.Context()).SetAttributes(attribute.String("quota.state", "available"))
	if !rl.acquireActor(identity.Subject) {
		w.Header().Set("Retry-After", "5")
		return writeError(w, http.StatusTooManyRequests, "relay_actor_busy", "actor_busy", nil)
	}
	defer rl.releaseActor(identity.Subject)
	select {
	case rl.slots <- struct{}{}:
		defer func() { <-rl.slots }()
	default:
		w.Header().Set("Retry-After", "5")
		return writeError(w, http.StatusServiceUnavailable, ErrRelayBusy, "busy", nil)
	}

	var body []byte
	if r.Body != nil {
		body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, rl.maxRequestBytes()))
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				return writeError(w, http.StatusRequestEntityTooLarge, ErrRequestTooLarge, "bad_request", nil)
			}
			if r.Context().Err() != nil {
				return outcome{"client_canceled", 499}
			}
			return writeError(w, http.StatusBadRequest, "bad_request", "bad_request", nil)
		}
	}
	span := trace.SpanFromContext(r.Context())
	// Presence only, never the value: shows whether the backend can keep
	// this call on the thread's cache shard.
	span.SetAttributes(attribute.Bool("codex.request.session_id_header", r.Header.Get("Session-Id") != "" || r.Header.Get("Session_id") != ""))
	v2Active := rl.V2Grants != nil && identity.SessionID() == ""
	restrictModels := len(rl.AllowedModels) > 0
	var requestModel string
	if rt.method == http.MethodPost && (restrictModels || v2Active || span.IsRecording()) {
		decoded, err := modelBody(body, strings.Join(r.Header.Values("Content-Encoding"), ","), rl.maxRequestBytes())
		if (restrictModels || v2Active) && (errors.Is(err, errDecodedTooLarge) || errors.Is(err, zstd.ErrWindowSizeExceeded) || errors.Is(err, zstd.ErrDecoderSizeExceeded)) {
			return writeError(w, http.StatusRequestEntityTooLarge, ErrRequestTooLarge, "bad_request", nil)
		}
		var fields map[string]json.RawMessage
		var model string
		valid := err == nil && json.Unmarshal(decoded, &fields) == nil && json.Unmarshal(fields["model"], &model) == nil && model != ""
		allowed := valid && slices.Contains(rl.AllowedModels, model)
		if restrictModels && !allowed {
			return writeError(w, http.StatusBadRequest, "model_not_allowed", "model_not_allowed", nil)
		}
		if v2Active && !valid {
			return writeError(w, http.StatusBadRequest, "bad_request", "bad_request", nil)
		}
		requestModel = model
		span.SetAttributes(attribute.String("gen_ai.request.model", rl.traceModel(valid, allowed, model)))
	}
	if rt.suffix == "responses" {
		effort := rl.ReasoningEffort
		if rest, ok := strings.CutPrefix(r.URL.Path, "/v1/effort/"); ok {
			effort, _, _ = strings.Cut(rest, "/")
			body, err = modelBody(body, strings.Join(r.Header.Values("Content-Encoding"), ","), rl.maxRequestBytes())
			if err != nil || !json.Valid(body) {
				return writeError(w, http.StatusBadRequest, "bad_request", "bad_request", nil)
			}
			r.Header.Del("Content-Encoding")
		}
		body = withEffort(r, body, effort)
	}
	// The server's ReadTimeout bounds the body upload only. net/http
	// already clears the read deadline when the body reaches EOF (its
	// background read); clear it here too so a long stream never depends
	// on that, since an expired deadline would cancel r.Context().
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})

	// FACT-12: enforce durable v2 grant lookup and atomic call reservation
	// BEFORE acquiring provider credentials or dialing upstream.
	var v2Guard *v2CallGuard
	if v2Active {
		if rt.method == http.MethodPost {
			est := rl.V2Grants.EstimateMicros("codex", requestModel, int64(len(body)))
			var failure outcome
			var ok bool
			v2Guard, failure, ok = newV2CallGuard(r.Context(), w, rl.V2Grants, rl.Logger, identity, "codex", requestModel, est)
			if !ok {
				return failure
			}
			defer func() { v2Guard.settle(r.Context()) }()
		} else {
			if strings.TrimSpace(identity.ActorUID) == "" {
				return writeError(w, http.StatusForbidden, ErrV2GrantDenied, "missing_actor_uid", nil)
			}
			_, found, err := rl.V2Grants.LookupGrant(r.Context(), identity)
			if err != nil {
				w.Header().Set("Retry-After", "5")
				return writeError(w, http.StatusServiceUnavailable, ErrV2GrantUnavailable, "v2_grant_unavailable", nil)
			}
			if !found {
				return writeError(w, http.StatusForbidden, ErrV2GrantDenied, "grant_not_found", nil)
			}
		}
	}

	tok, failure, ok := rl.token(w, r.Context())
	if !ok {
		return failure
	}
	// Nothing after this refuses the call, so a claimed probe goes upstream.
	if until, blocked := rl.quotaBlock(rl.now(), true); blocked {
		return writeQuota(w, until)
	}
	var observer *tokenObserver
	if rt.suffix == "responses" || rt.suffix == "responses/compact" {
		observer = rl.observeTokens(r.Context(), identity)
		if v2Guard != nil {
			if observer == nil {
				observer = &tokenObserver{traceOnly: true}
			}
			prevOnUsage := observer.onUsage
			observer.onUsage = func(u TokenUsage) {
				uCopy := u
				v2Guard.observedUsage = &uCopy
				if prevOnUsage != nil {
					prevOnUsage(u)
				}
			}
		}
	}
	if v2Guard != nil {
		v2Guard.dispatched = true
	}
	resp, err := rl.forward(r.Context(), r, rt, body, tok)
	if err != nil {
		return rl.upstreamFailure(w, r, err)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		// The backend refused the access token. Replace it once, sharing
		// the refresh with concurrent callers, and retry.
		trace.SpanFromContext(r.Context()).AddEvent("upstream token rejected")
		drain(resp)
		if err := r.Context().Err(); err != nil {
			return rl.upstreamFailure(w, r, err)
		}
		retry, err := rl.Tokens.RefreshRejected(r.Context(), tok.AccessToken)
		switch {
		case errors.Is(err, grant.ErrLoginRequired):
			if v2Guard != nil {
				v2Guard.cleanZero = true
			}
			return writeError(w, http.StatusUnauthorized, ErrLoginRequired, "login_required", nil)
		case err != nil:
			if v2Guard != nil {
				v2Guard.cleanZero = true
			}
			if r.Context().Err() != nil {
				return outcome{"client_canceled", 499}
			}
			w.Header().Set("Retry-After", "60")
			return writeError(w, http.StatusServiceUnavailable, ErrGrantUnavailable, "grant_unavailable", nil)
		}
		tok = retry
		if resp, err = rl.forward(r.Context(), r, rt, body, retry); err != nil {
			return rl.upstreamFailure(w, r, err)
		}
		if resp.StatusCode == http.StatusUnauthorized {
			// A freshly refreshed token refused again is not proof the
			// refresh token is dead; only invalid_grant is.
			drain(resp)
			if err := r.Context().Err(); err != nil {
				return rl.upstreamFailure(w, r, err)
			}
			if v2Guard != nil {
				v2Guard.cleanZero = true
			}
			span := trace.SpanFromContext(r.Context())
			span.AddEvent("upstream refreshed token rejected")
			logUntraced(span, rl.Logger, slog.LevelError, "codex backend refused a freshly refreshed token", "grant", rl.Tokens.Grant())
			w.Header().Set("Retry-After", "60")
			return writeError(w, http.StatusServiceUnavailable, ErrGrantUnavailable, "grant_unavailable", nil)
		}
	}
	defer resp.Body.Close()

	*upstreamID = resp.Header.Get("X-Request-Id")
	obs, observed := codexchatgpt.ParseQuotaHeaders(resp.Header, resp.StatusCode, rl.now())
	if observed {
		span.SetAttributes(attribute.String("quota.state", obs.Status))
	}
	if (observed || obs.PlanType != "") && rl.quotaRec != nil {
		rl.quotaRec.recordAccount(tok.AccountID, obs, rl.now().UTC())
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		errBody, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if r.Context().Err() != nil {
			return rl.upstreamFailure(w, r, r.Context().Err())
		}
		if isUsageLimit(obs, errBody) {
			if v2Guard != nil {
				v2Guard.cleanZero = true
			}
			return writeQuota(w, latestReset(obs))
		}
		if err != nil {
			return rl.upstreamFailure(w, r, err)
		}
		resp.Body = io.NopCloser(bytes.NewReader(errBody))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		observer = nil
		if v2Guard != nil {
			v2Guard.cleanZero = true
		}
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return writeError(w, http.StatusBadGateway, ErrUpstream, "upstream_error", nil)
	}
	return rl.stream(r.Context(), w, resp, observer)
}

// refuseActor counts and answers a failed actor check. Without a key set the
// broker cannot judge any token, so the actor gets a 503. Retry-After is the
// verifier's default wait between key set fetches.
func refuseActor(w http.ResponseWriter, m *metrics.Metrics, err error) outcome {
	reason := "error"
	var jwtErr *actorjwt.Error
	if errors.As(err, &jwtErr) {
		reason = jwtErr.Reason
	}
	if m != nil {
		m.ActorRejections.WithLabelValues(reason).Inc()
	}
	if reason == actorjwt.ReasonKeysUnavailable {
		w.Header().Set("Retry-After", "30")
		return writeError(w, http.StatusServiceUnavailable, ErrActorKeysUnavailable, "actor_keys_unavailable", nil)
	}
	return writeError(w, http.StatusUnauthorized, ErrActorUnauthenticated, "actor_unauthenticated", nil)
}

func (rl *Relay) upstreamFailure(w http.ResponseWriter, r *http.Request, err error) outcome {
	if r.Context().Err() != nil {
		return outcome{"client_canceled", 499}
	}
	span := trace.SpanFromContext(r.Context())
	errorType := metrics.ErrorType(err)
	span.AddEvent("codex upstream request failed", trace.WithAttributes(attribute.String("error.type", errorType)))
	logUntraced(span, rl.Logger, slog.LevelError, "codex upstream request failed", "error_type", errorType)
	return writeError(w, http.StatusBadGateway, ErrUpstreamUnreachable, "upstream_unreachable", nil)
}

// token gets the grant's access token, answering the classified error when
// it cannot.
func (rl *Relay) token(w http.ResponseWriter, ctx context.Context) (grant.Token, outcome, bool) {
	tok, err := rl.Tokens.AccessToken(ctx)
	switch {
	case errors.Is(err, grant.ErrLoginRequired):
		return tok, writeError(w, http.StatusUnauthorized, ErrLoginRequired, "login_required", nil), false
	case err != nil && ctx.Err() != nil:
		return tok, outcome{"client_canceled", 499}, false
	case err != nil:
		w.Header().Set("Retry-After", "60")
		return tok, writeError(w, http.StatusServiceUnavailable, ErrGrantUnavailable, "grant_unavailable", nil), false
	}
	return tok, outcome{}, true
}

func (rl *Relay) maxRequestBytes() int64 {
	if rl.MaxRequestBytes > 0 {
		return rl.MaxRequestBytes
	}
	return DefaultMaxRequestBytes
}

func (rl *Relay) streamIdleTimeout() time.Duration {
	if rl.StreamIdleTimeout > 0 {
		return rl.StreamIdleTimeout
	}
	return DefaultStreamIdleTimeout
}

var errDecodedTooLarge = errors.New("decoded request exceeds size limit")

// modelBody decodes a copy for inspection. The upstream receives the wire body.
func modelBody(body []byte, encoding string, limit int64) ([]byte, error) {
	var reader io.Reader
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "", "identity":
		return body, nil
	case "gzip":
		decoder, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		defer decoder.Close()
		reader = decoder
	case "zstd":
		// invariant: HOME-2494-1
		decoder, err := zstd.NewReader(bytes.NewReader(body), zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(uint64(max(limit, 1024))), zstd.WithDecodeBuffersBelow(0))
		if err != nil {
			return nil, err
		}
		defer decoder.Close()
		reader = decoder
	default:
		return nil, errors.New("unsupported content encoding")
	}
	decoded, err := io.ReadAll(io.LimitReader(reader, limit))
	if err != nil {
		return nil, err
	}
	if int64(len(decoded)) == limit {
		if n, err := io.CopyN(io.Discard, reader, 1); n != 0 {
			return nil, errDecodedTooLarge
		} else if err != io.EOF {
			return nil, err
		}
	}
	return decoded, nil
}

// withEffort sets reasoning.effort to ReasoningEffort in a /responses
// request, keeping the request's other fields and reasoning settings.
// kagent's Codex harness configures no effort, so without this every turn
// runs at the model's default. A compressed or non-object body is forwarded
// as sent.
func withEffort(r *http.Request, body []byte, selected string) []byte {
	if selected == "" {
		return body
	}
	if enc := r.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
		return body
	}
	var req map[string]json.RawMessage
	if err := json.Unmarshal(body, &req); err != nil || req == nil {
		return body
	}
	reasoning := map[string]json.RawMessage{}
	if raw, ok := req["reasoning"]; ok {
		// null or a non-object reasoning is replaced.
		_ = json.Unmarshal(raw, &reasoning)
		if reasoning == nil {
			reasoning = map[string]json.RawMessage{}
		}
	}
	effort, _ := json.Marshal(selected)
	reasoning["effort"] = effort
	encoded, err := json.Marshal(reasoning)
	if err != nil {
		return body
	}
	req["reasoning"] = encoded
	out, err := json.Marshal(req)
	if err != nil {
		return body
	}
	return out
}

func (rl *Relay) forward(ctx context.Context, r *http.Request, rt route, body []byte, tok grant.Token) (*http.Response, error) {
	// Each attempt owns its cancellation. A timed-out 401 drain must not
	// cancel token refresh or the next attempt.
	ctx, cancel := context.WithCancel(ctx)
	target := strings.TrimRight(rl.Upstream, "/") + "/" + rt.suffix
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	var reader io.Reader
	if rt.method == http.MethodPost {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, rt.method, target, reader)
	if err != nil {
		cancel()
		return nil, err
	}
	for name, values := range r.Header {
		if forwardRequestHeader(name) {
			req.Header[http.CanonicalHeaderKey(name)] = append([]string(nil), values...)
		}
	}
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	req.Header.Set("Chatgpt-Account-Id", tok.AccountID)
	resp, err := WithoutRedirects(rl.Client).Do(req)
	if err != nil {
		cancel()
		return nil, err
	}
	idle := rl.streamIdleTimeout()
	readerBody := &responseBody{
		ReadCloser: resp.Body,
		cancel:     cancel,
		timer:      time.AfterFunc(idle, cancel),
		idle:       idle,
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusTooManyRequests {
		// These bodies are drained or buffered with a 64 KiB limit. Give
		// them a fixed time budget too, including a trickling error body.
		readerBody.idle = 0
	}
	resp.Body = readerBody
	return resp, nil
}

// WithoutRedirects copies a client so that it returns a redirect instead of
// following it. A followed redirect can send the account header, the request
// body and, to a subdomain, the provider credential to another address.
func WithoutRedirects(client *http.Client) *http.Client {
	if client == nil {
		client = http.DefaultClient
	}
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

// responseBody starts its watchdog at response headers, before any read.
// A zero idle keeps the fixed deadline; otherwise progress resets it.
type responseBody struct {
	io.ReadCloser
	cancel context.CancelFunc
	timer  *time.Timer
	idle   time.Duration
}

func (b *responseBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 && b.idle > 0 {
		b.timer.Reset(b.idle)
	}
	if err != nil {
		b.timer.Stop()
	}
	return n, err
}

func (b *responseBody) Close() error {
	b.timer.Stop()
	b.cancel()
	return b.ReadCloser.Close()
}

// stream copies the response to the actor, flushing as bytes arrive so SSE
// events are not held back. The response body owns the idle watchdog.
func (rl *Relay) stream(ctx context.Context, w http.ResponseWriter, resp *http.Response, observer *tokenObserver) outcome {
	if observer != nil {
		observer.sse = isSSE(resp.Header.Get("Content-Type"))
		defer func() {
			if !observer.recorded && !observer.traceOnly {
				rl.Metrics.TokenAccounting.WithLabelValues("missing").Inc()
				// Metadata only: why no completion was read, never the body.
				span := trace.SpanFromContext(resp.Request.Context())
				span.AddEvent("codex usage not observed", trace.WithAttributes(
					attribute.Bool("sse", observer.sse), attribute.Int("events", observer.events), attribute.String("last_event", observer.lastType)))
				logUntraced(span, rl.Logger, slog.LevelInfo, "codex usage not observed",
					"content_type", resp.Header.Get("Content-Type"),
					"sse", observer.sse, "events", observer.events, "last_event", observer.lastType)
			}
		}()
	}
	return streamResponse(ctx, w, resp, rl.Logger, "codex", rl.streamIdleTimeout(), observer)
}

func streamResponse(ctx context.Context, w http.ResponseWriter, resp *http.Response, logger *slog.Logger, provider string, idle time.Duration, observer *tokenObserver) outcome {
	for name, values := range resp.Header {
		if !hopHeaders[http.CanonicalHeaderKey(name)] {
			w.Header()[name] = append([]string(nil), values...)
		}
	}
	w.WriteHeader(resp.StatusCode)
	if werr := writeWithin(w, nil, idle); werr != nil {
		return writeFailure(werr, resp.StatusCode)
	}
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if observer != nil {
				observer.write(buf[:n])
			}
			if werr := writeWithin(w, buf[:n], idle); werr != nil {
				return writeFailure(werr, resp.StatusCode)
			}
		}
		// Codex closes its connection at the last event, so the read can also
		// fail after a complete response.
		if err == io.EOF || err != nil && observer.ended() {
			if observer != nil {
				observer.finish()
				if observer.providerFailed {
					return outcome{"provider_stream_error", resp.StatusCode}
				}
			}
			break
		}
		if err != nil && ctx.Err() != nil {
			return outcome{"client_canceled", resp.StatusCode}
		}
		if err != nil {
			span := trace.SpanFromContext(context.Background())
			if resp.Request != nil {
				span = trace.SpanFromContext(resp.Request.Context())
			}
			span.AddEvent("upstream stream ended early", trace.WithAttributes(attribute.String("idle_timeout", idle.String())))
			logUntraced(span, logger, slog.LevelWarn, "upstream stream ended early", "provider", provider, "idle_timeout", idle.String())
			return outcome{"upstream_stream_error", resp.StatusCode}
		}
	}
	name := "ok"
	if resp.StatusCode >= 300 {
		name = "upstream_error"
	}
	return outcome{name, resp.StatusCode}
}

// writeWithin sends p to the actor and flushes it within the idle budget. An
// actor that stops reading keeps its connection open, so without a deadline
// the write blocks and the request holds its slot. The connection can carry
// another request, so the deadline ends with the write.
func writeWithin(w http.ResponseWriter, p []byte, idle time.Duration) error {
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Now().Add(idle))
	defer func() { _ = rc.SetWriteDeadline(time.Time{}) }()
	if _, err := w.Write(p); err != nil {
		return err
	}
	if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	return nil
}

// writeFailure tells an actor that stopped reading from one that left.
func writeFailure(err error, status int) outcome {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return outcome{"client_stalled", status}
	}
	return outcome{"client_canceled", status}
}

// quotaBlock reports whether the backend's latest answer refused the grant
// for its usage limit, with a full window and a known future reset. A reading
// that shows a full window while the backend still allows requests does not
// block: the backend decides, and a redeemed reset can lift the limit before
// the window resets. A rejection without a reset is left to the backend so a
// stale reading cannot block forever. While blocked, one request per
// QuotaProbeInterval goes upstream, and its answer replaces the reading. A
// request passes a due probe without claim, and takes it with claim. An
// unreadable store, as after a failed restore, blocks nothing: a refused call
// costs nothing.
func (rl *Relay) quotaBlock(now time.Time, claim bool) (time.Time, bool) {
	view := rl.quotaView(now)
	until := quotaReset(view)
	if until.IsZero() || rl.probe(now, view.ReceivedAt, claim) {
		return time.Time{}, false
	}
	return until, true
}

func (rl *Relay) quotaView(now time.Time) quota.View {
	if rl.Quota == nil {
		return quota.View{}
	}
	return rl.Quota.GetGrantAt(rl.Tokens.Grant(), now.UTC())
}

func quotaReset(view quota.View) time.Time {
	if !view.Observed || view.Status != "rejected" {
		return time.Time{}
	}
	var until time.Time
	for _, w := range view.Windows {
		if w.Expired || w.UsedPercent < 100 {
			continue
		}
		if reset, err := time.Parse(time.RFC3339, w.ResetsAt); err == nil && reset.After(until) {
			until = reset
		}
	}
	return until
}

// QuotaStatus is the connector's quota read (HOME-127). A quota failure
// pauses the grant's work in the connector, and the connector resumes it
// once a reading received after the pause no longer refuses calls.
type QuotaStatus struct {
	// Exhausted is the relay's pre-check without its probe.
	Exhausted bool `json:"exhausted"`
	// Warning is true when the provider reported allowed_warning.
	Warning bool `json:"warning,omitempty"`
	// MaxUsedPercent is the highest used_percent across non-expired windows,
	// omitted when no unexpired window reading is stored.
	MaxUsedPercent *int   `json:"max_used_percent,omitempty"`
	ResetsAt       string `json:"resets_at,omitempty"`
	// ReceivedAt is when the broker received the reading, empty before
	// the first one.
	ReceivedAt string `json:"received_at,omitempty"`
	// ShedUntil is when a Claude call of the atespace in the query is next
	// worth a try. It is empty when that is now (HOME-2778).
	ShedUntil string `json:"shed_until,omitempty"`
}

// QuotaHandler serves QuotaStatus. It reads the stored reading only: it
// never calls the backend or claims the relay's probe.
func (rl *Relay) QuotaHandler() http.Handler {
	return quotaHandler(func() quota.View {
		return rl.quotaView(rl.now())
	})
}

func quotaHandler(read func() quota.View) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeQuotaStatus(w, quotaStatus(read()))
	})
}

func writeQuotaStatus(w http.ResponseWriter, out QuotaStatus) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func quotaStatus(view quota.View) QuotaStatus {
	until := quotaReset(view)
	var out QuotaStatus
	if view.Observed && view.Status == "warning" {
		out.Warning = true
	}
	if view.Observed {
		maxPct := -1
		for _, win := range view.Windows {
			if win.Expired {
				continue
			}
			pct := int(win.UsedPercent)
			if pct > maxPct {
				maxPct = pct
			}
		}
		if maxPct >= 0 {
			out.MaxUsedPercent = &maxPct
		}
	}
	if view.Provider == ClaudeQuotaProvider && view.Observed && view.Status == "rejected" {
		out.Exhausted = len(view.Windows) == 0
		// Claude records one unified window. Preserve its elapsed reset so
		// dispatch can retry without waiting for another upstream response.
		if len(view.Windows) == 1 && view.Windows[0].Expired {
			out.ResetsAt = view.Windows[0].ResetsAt
		}
	}
	if !until.IsZero() {
		out.Exhausted, out.ResetsAt = true, until.UTC().Format(time.RFC3339)
	}
	if view.Observed && !view.ReceivedAt.IsZero() {
		out.ReceivedAt = view.ReceivedAt.UTC().Format(time.RFC3339Nano)
	}
	return out
}

// probe reports whether a request may pass a block whose reading, or last
// probe, is at least QuotaProbeInterval old. Only one request can claim it.
func (rl *Relay) probe(now, observed time.Time, claim bool) bool {
	last := rl.lastProbe.Load()
	if now.Before(rl.probeDue(last, observed)) {
		return false
	}
	return !claim || rl.lastProbe.CompareAndSwap(last, now.UnixNano())
}

// probeDue is one QuotaProbeInterval after the last probe or reading.
func (rl *Relay) probeDue(last int64, observed time.Time) time.Time {
	interval := rl.QuotaProbeInterval
	if interval <= 0 {
		interval = DefaultQuotaProbeInterval
	}
	since := observed
	if last != 0 && time.Unix(0, last).After(since) {
		since = time.Unix(0, last)
	}
	return since.Add(interval)
}

func isUsageLimit(obs quota.Observation, body []byte) bool {
	if obs.ReachedType != "" {
		return true
	}
	var payload struct {
		Error struct {
			Type string `json:"type"`
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &payload) == nil {
		for _, v := range []string{payload.Error.Type, payload.Error.Code} {
			if v == "usage_limit_reached" || v == "usage_not_included" {
				return true
			}
		}
	}
	return false
}

func latestReset(obs quota.Observation) time.Time {
	var until time.Time
	for _, w := range obs.Windows {
		if reset, err := time.Parse(time.RFC3339, w.ResetsAt); err == nil && w.UsedPercent >= 100 && reset.After(until) {
			until = reset
		}
	}
	return until
}

// writeQuota refuses a call while the grant is exhausted. It sends no
// Retry-After: Codex sleeps until that deadline, and a window reset is days
// away, so a turn would hold its slot until then. Without the header, Codex
// 0.161.0 does not retry the 429 and ends the turn with "exceeded retry
// limit, last status: 429 Too Many Requests", which the connector classes as
// quota and pauses. The connector's classify.go cites the Codex and kagent
// source.
func writeQuota(w http.ResponseWriter, until time.Time) outcome {
	extra := map[string]string{}
	if !until.IsZero() {
		extra["resets_at"] = until.UTC().Format(time.RFC3339)
	}
	return writeError(w, http.StatusTooManyRequests, ErrQuotaExhausted, "quota_exhausted", extra)
}

func writeError(w http.ResponseWriter, status int, code, name string, extra map[string]string) outcome {
	body := map[string]string{"factory_error": code}
	for k, v := range extra {
		body[k] = v
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
	return outcome{name, status}
}

func drain(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
}

// quotaRecorder commits quota observations off the request path. A
// persistent quota store writes a ConfigMap per commit, so observations are
// coalesced: only the newest pending one is written.
type quotaRecorder struct {
	store  *quota.Store
	grant  string
	logger *slog.Logger

	mu      sync.Mutex
	plans   map[string]*pendingObservation
	pending *pendingObservation
	wake    chan struct{}
}

type pendingObservation struct {
	account    string
	obs        quota.Observation
	receivedAt time.Time
}

// olderThan orders readings as the quota store does: by observation time,
// then by receipt time. Concurrent responses can record out of order.
func (p *pendingObservation) olderThan(other *pendingObservation) bool {
	observed, _ := time.Parse(time.RFC3339, p.obs.ObservedAt)
	otherObserved, _ := time.Parse(time.RFC3339, other.obs.ObservedAt)
	if !observed.Equal(otherObserved) {
		return observed.Before(otherObserved)
	}
	return p.receivedAt.Before(other.receivedAt)
}

func newQuotaRecorder(store *quota.Store, grant string, logger *slog.Logger) *quotaRecorder {
	q := &quotaRecorder{store: store, grant: grant, logger: logger, wake: make(chan struct{}, 1)}
	go q.run()
	return q
}

func (q *quotaRecorder) recordAccount(account string, obs quota.Observation, receivedAt time.Time) {
	q.mu.Lock()
	next := &pendingObservation{obs: obs, receivedAt: receivedAt, account: account}
	if obs.Status != "" && (q.pending == nil || !next.olderThan(q.pending)) {
		q.pending = next
	}
	if obs.PlanType != "" {
		if q.plans == nil {
			q.plans = make(map[string]*pendingObservation)
		}
		if prior := q.plans[account]; prior == nil || !receivedAt.Before(prior.receivedAt) {
			q.plans[account] = next
		}
	}
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *quotaRecorder) run() {
	for range q.wake {
		q.mu.Lock()
		next := q.pending
		plans := q.plans
		q.pending = nil
		q.plans = nil
		q.mu.Unlock()
		for _, plan := range plans {
			if plan == next {
				continue
			}
			metadata := quota.Observation{PlanType: plan.obs.PlanType}
			if err := q.store.PutAccountGrant(q.grant, QuotaProvider, plan.account, metadata, plan.receivedAt); err != nil {
				q.logger.Warn("codex plan not recorded", "err", err)
			}
		}
		if next != nil {
			if err := q.store.PutAccountGrant(q.grant, QuotaProvider, next.account, next.obs, next.receivedAt); err != nil {
				q.logger.Warn("codex quota observation not recorded", "err", err)
			}
		}
	}
}

// traceModel returns the model name for the span. Clients control the
// request body, so only names from trusted configuration (AllowedModels or
// TraceModels) are exported. A missing name is "unknown"; any other name is
// "other", so no request text reaches a span.
func (rl *Relay) traceModel(valid, allowed bool, model string) string {
	switch {
	case !valid:
		return "unknown"
	case allowed || slices.Contains(rl.TraceModels, model):
		return model
	}
	return "other"
}

// logUntraced writes a per-request line only when no tracer records the
// span, so attribution stays available until trace export is enabled. With
// export on, the span holds the actor, binding, status, outcome and failure
// events (HOME-510 comment 7036: traces first). The upstream request ID is
// backend-controlled text, so only this line has it.
func logUntraced(span trace.Span, logger *slog.Logger, level slog.Level, msg string, args ...any) {
	if !span.IsRecording() {
		logger.Log(context.Background(), level, msg, args...)
	}
}
