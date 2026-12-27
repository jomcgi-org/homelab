package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/broker/auth"
	"github.com/jomcgi/homelab/projects/factory/broker/metrics"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/quota"
)

const (
	ClaudeQuotaProvider          = "claude"
	ClaudeUpstream               = "https://api.anthropic.com"
	ClaudeOAuthBeta              = "oauth-2025-04-20"
	ErrClaudeClientRequired      = "claude_code_required"
	ErrClaudeModelDenied         = "claude_model_denied"
	ErrClaudeQuotaWarning        = "claude_quota_warning"
	ErrClaudeLoginRequired       = "claude_login_required"
	ErrClaudeTokenUnavailable    = "claude_token_unavailable"
	ErrClaudeUpstream            = "claude_upstream_error"
	ErrClaudeUpstreamUnreachable = "claude_upstream_unreachable"
)

// Claude relays only Claude Code Messages calls. ModelAllowlist keys are exact
// verified JWT subjects (actor/<atespace>/<actorName>), or
// actor/<atespace>/session-* for every kagent session actor of one atespace.
// An exact key wins over the wildcard; an absent actor or model is denied. TokenFile is the broker-only 1Password Secret's token projection.
// It is read for each permitted call so Secret rotation needs no restart.
type Claude struct {
	Quota                  *quota.Store
	Verifier               Verifier
	TokenUsage             TokenRecorder
	V2Grants               V2GrantEnforcer
	APIKeyMode             bool
	TokenFile              string
	ModelAllowlist         map[string][]string
	ShedOnWarningAtespaces []string
	Upstream               string
	Client                 *http.Client
	Metrics                *metrics.Metrics
	Logger                 *slog.Logger
	MaxRequestBytes        int64
	MaxConcurrent          int
	StreamIdleTimeout      time.Duration
	QuotaProbeInterval     time.Duration
	Now                    func() time.Time

	bodyMu       sync.Mutex
	reserved     int64
	once         sync.Once
	slots        chan struct{}
	lastProbe    atomic.Int64 // unix nanoseconds of the last warning probe
	warningReset atomic.Int64 // unix seconds of warning window reset, or 0
}

func (c *Claude) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Claude) init() {
	c.once.Do(func() {
		if c.Logger == nil {
			c.Logger = slog.Default()
		}
		if c.MaxConcurrent <= 0 {
			c.MaxConcurrent = DefaultMaxConcurrent
		}
		if c.MaxRequestBytes <= 0 {
			c.MaxRequestBytes = DefaultMaxRequestBytes
		}
		if c.StreamIdleTimeout <= 0 {
			c.StreamIdleTimeout = DefaultStreamIdleTimeout
		}
		c.slots = make(chan struct{}, min(c.MaxConcurrent, DefaultMaxConcurrent))
	})
}

// SessionWildcard is the only wildcard actor name ModelAllowlist accepts.
const SessionWildcard = "session-*"

// allowedModels returns the models for a verified identity. An exact subject
// key wins, even when its list is empty. Otherwise a session actor
// (session-<ID>) uses its atespace's actor/<atespace>/session-* entry.
func (c *Claude) allowedModels(id actorjwt.Identity) []string {
	if models, ok := c.ModelAllowlist[id.Subject]; ok {
		return models
	}
	if id.SessionID() == "" || id.Atespace == "" || id.Subject != "actor/"+id.Atespace+"/"+id.ActorName {
		return nil
	}
	return c.ModelAllowlist["actor/"+id.Atespace+"/"+SessionWildcard]
}

func (c *Claude) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.init()
	start := c.now()
	ctx, span := startRelaySpan(r.Context(), "claude.relay")
	defer span.End()
	span.SetAttributes(attribute.String("quota.state", "unmanaged"))
	var id actorjwt.Identity
	result := c.serve(w, r.WithContext(ctx), &id)
	finishSpan(span, "claude", id, result)
	if c.Metrics != nil {
		c.Metrics.ClaudeRelayRequests.WithLabelValues(result.name, metrics.StatusClass(result.status)).Inc()
	}
	// No headers, body, token, query, or upstream error text is logged.
	logUntraced(span, c.Logger, slog.LevelInfo, "claude relay", "actor", id.Subject, "atespace", id.Atespace, "actor_uid", id.ActorUID,
		"path", r.URL.Path, "status", result.status, "outcome", result.name,
		"duration_ms", c.now().Sub(start).Milliseconds())
}

func (c *Claude) serve(w http.ResponseWriter, r *http.Request, id *actorjwt.Identity) outcome {
	if r.Method != http.MethodPost || (r.URL.Path != "/anthropic/v1/messages" && r.URL.Path != "/anthropic/v1/messages/count_tokens") {
		return writeError(w, http.StatusNotFound, ErrNotFound, "not_found", nil)
	}
	raw, ok := claudeActorToken(r)
	if !ok {
		return refuseActor(w, c.Metrics, &actorjwt.Error{Reason: actorjwt.ReasonMalformed})
	}
	var err error
	if *id, err = c.Verifier.Verify(r.Context(), raw); err != nil {
		return refuseActor(w, c.Metrics, err)
	}
	// These markers restrict accidental use by other SDKs. Authorization comes
	// from the verified subject's allowlist, never from client-supplied markers.
	if !strings.HasPrefix(r.UserAgent(), "claude-cli/") || r.Header.Get("X-App") != "cli" {
		return writeError(w, http.StatusForbidden, ErrClaudeClientRequired, "client_denied", nil)
	}
	v2Active := c.V2Grants != nil && id.SessionID() == ""
	var allowed []string
	if v2Active {
		if strings.TrimSpace(id.ActorUID) == "" {
			return writeError(w, http.StatusForbidden, ErrV2GrantDenied, "missing_actor_uid", nil)
		}
		v2Grant, found, err := c.V2Grants.LookupGrant(r.Context(), *id)
		if err != nil {
			w.Header().Set("Retry-After", "5")
			return writeError(w, http.StatusServiceUnavailable, ErrV2GrantUnavailable, "v2_grant_unavailable", nil)
		}
		if !found {
			return writeError(w, http.StatusForbidden, ErrV2GrantDenied, "grant_not_found", nil)
		}
		allowed = v2Grant.ModelAllowlist
	} else {
		allowed = c.allowedModels(*id)
	}
	if len(allowed) == 0 {
		return writeError(w, http.StatusForbidden, ErrClaudeModelDenied, "model_denied", nil)
	}
	if refusal, shed := c.shed(w, r, id.Atespace, false); shed {
		return refusal
	}
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	default:
		w.Header().Set("Retry-After", "5")
		return writeError(w, http.StatusServiceUnavailable, ErrRelayBusy, "busy", nil)
	}
	// Inspect the exact model sent upstream. Compressed input cannot bypass
	// inspection; ambiguous model keys are rejected.
	if enc := r.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
		return writeError(w, http.StatusUnsupportedMediaType, "bad_request", "bad_request", nil)
	}
	// invariant: HOME-424-1
	// Reserve before reading. Unknown lengths reserve a full request, and
	// ReadFull below enforces the reservation even for inconsistent lengths.
	size := r.ContentLength
	limit := min(c.MaxRequestBytes, int64(DefaultMaxRequestBytes))
	if size < 0 {
		size = limit
	}
	if size > limit {
		return writeError(w, http.StatusRequestEntityTooLarge, ErrRequestTooLarge, "bad_request", nil)
	}
	c.bodyMu.Lock()
	if size > DefaultMaxRequestBytes-c.reserved {
		c.bodyMu.Unlock()
		w.Header().Set("Retry-After", "5")
		return writeError(w, http.StatusServiceUnavailable, ErrRelayBusy, "busy", nil)
	}
	c.reserved += size
	c.bodyMu.Unlock()
	defer func() { c.bodyMu.Lock(); c.reserved -= size; c.bodyMu.Unlock() }()
	body := make([]byte, size+1)
	n, err := io.ReadFull(r.Body, body)
	if err == nil {
		return writeError(w, http.StatusRequestEntityTooLarge, ErrRequestTooLarge, "bad_request", nil)
	}
	if err != io.EOF && err != io.ErrUnexpectedEOF {
		return writeError(w, http.StatusBadRequest, "bad_request", "bad_request", nil)
	}
	body = body[:n]
	model, denied := claudeRequestModel(body, allowed)
	if denied {
		return writeError(w, http.StatusForbidden, ErrClaudeModelDenied, "model_denied", nil)
	}
	if model == "" {
		return writeError(w, http.StatusBadRequest, "bad_request", "bad_request", nil)
	}
	if !slices.Contains(allowed, model) {
		return writeError(w, http.StatusForbidden, ErrClaudeModelDenied, "model_denied", nil)
	}
	trace.SpanFromContext(r.Context()).SetAttributes(attribute.String("gen_ai.request.model", model))
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})

	// FACT-12: atomically reserve concurrency and estimated spend BEFORE
	// reading provider credentials or dialing Anthropic.
	var v2Guard *v2CallGuard
	if v2Active {
		est := int64(0)
		if r.URL.Path == "/anthropic/v1/messages" {
			est = c.V2Grants.EstimateMicros("claude", model, int64(len(body)))
		}
		var failure outcome
		var ok bool
		v2Guard, failure, ok = newV2CallGuard(r.Context(), w, c.V2Grants, c.Logger, *id, "claude", model, est)
		if !ok {
			return failure
		}
		defer func() { v2Guard.settle(r.Context()) }()
	}

	token, err := os.ReadFile(c.TokenFile)
	credential := strings.TrimSpace(string(token))
	if err != nil || credential == "" || strings.ContainsAny(credential, " \t\r\n") {
		return writeError(w, http.StatusServiceUnavailable, ErrClaudeTokenUnavailable, "token_unavailable", nil)
	}
	// Nothing after this refuses the call, so a claimed probe goes upstream.
	if refusal, shed := c.shed(w, r, id.Atespace, true); shed {
		return refusal
	}
	var observer *tokenObserver
	if r.URL.Path == "/anthropic/v1/messages" {
		observer = c.observeTokens(r.Context(), *id, model)
		if v2Guard != nil {
			if observer == nil {
				observer = &tokenObserver{claude: true, claudeModel: model, traceOnly: true}
			}
			v2Guard.observer = observer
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
	resp, err := c.forward(r, body, credential)
	if err != nil {
		if r.Context().Err() != nil {
			return outcome{"client_canceled", 499}
		}
		return writeError(w, http.StatusBadGateway, ErrClaudeUpstreamUnreachable, "upstream_unreachable", nil)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		// A setup-token has no broker refresh flow. Never retry or expose the
		// upstream error body; the operator replaces the 1Password token.
		if v2Guard != nil {
			v2Guard.cleanZero = true
		}
		return writeError(w, http.StatusUnauthorized, ErrClaudeLoginRequired, "login_required", nil)
	}
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusTooManyRequests {
		if v2Guard != nil {
			v2Guard.cleanZero = true
		}
		status := resp.StatusCode
		if status < 400 {
			status = http.StatusBadGateway
		}
		return writeError(w, status, ErrClaudeUpstream, "upstream_error", nil)
	}
	// A 429 retains its status, body and Retry-After. The caller controls retries. Copy only response metadata needed by Claude Code.
	for name := range resp.Header {
		switch http.CanonicalHeaderKey(name) {
		case "Content-Type", "Retry-After", "Request-Id", "X-Request-Id":
		default:
			delete(resp.Header, name)
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		observer = nil
		if v2Guard != nil {
			v2Guard.cleanZero = true
		}
	} else if r.URL.Path == "/anthropic/v1/messages/count_tokens" {
		if v2Guard != nil {
			v2Guard.cleanZero = true
		}
		if span := trace.SpanFromContext(r.Context()); span.IsRecording() {
			observer = &tokenObserver{claude: true, claudeSpan: span, claudeModel: model, traceOnly: true}
		}
	}
	if observer != nil {
		observer.sse = isSSE(resp.Header.Get("Content-Type"))
		defer func() {
			if !observer.recorded && !observer.traceOnly {
				if c.Metrics != nil {
					c.Metrics.ClaudeTokenAccounting.WithLabelValues("missing").Inc()
				}
				span := trace.SpanFromContext(r.Context())
				span.AddEvent("claude usage not observed", trace.WithAttributes(
					attribute.Bool("sse", observer.sse), attribute.Int("events", observer.events), attribute.String("last_event", observer.lastType)))
				logUntraced(span, c.Logger, slog.LevelInfo, "claude usage not observed",
					"content_type", resp.Header.Get("Content-Type"),
					"sse", observer.sse, "events", observer.events, "last_event", observer.lastType)
			}
		}()
	}
	return streamResponse(r.Context(), w, resp, c.Logger, "claude", c.StreamIdleTimeout, observer)
}

// Walk validated JSON in place so large prompts and wide objects do not
// require a decoded object graph or a second serialized body.
func claudeRequestModel(body []byte, allowed []string) (string, bool) {
	if !json.Valid(body) {
		return "", false
	}
	body = bytes.TrimSpace(body)
	if body[0] != '{' {
		return "", false
	}
	depth := 0
	key, wantModel := false, false
	model := ""
	for i := 0; i < len(body); i++ {
		switch body[i] {
		case '{', '[':
			depth++
			key = depth == 1
		case '}', ']':
			depth--
		case ',':
			key = depth == 1
		case '"':
			start := i
			for i++; body[i] != '"'; i++ {
				if body[i] == '\\' {
					i++
				}
			}
			if depth != 1 {
				continue
			}
			raw := body[start : i+1]
			if key {
				key = false
				// Five JSON-escaped ASCII letters need at most 30 bytes.
				if len(raw) > 32 {
					continue
				}
				var field string
				if json.Unmarshal(raw, &field) == nil && strings.EqualFold(field, "model") {
					if field != "model" {
						return "", false
					}
					if model != "" {
						return "", true
					}
					wantModel = true
				}
			} else if wantModel {
				// Each byte of an allowed UTF-8 name needs at most six
				// bytes as a JSON escape, plus the surrounding quotes.
				longest := 0
				for _, name := range allowed {
					longest = max(longest, len(name))
				}
				if (len(raw)-2+5)/6 > longest {
					return "", true
				}
				if json.Unmarshal(raw, &model) != nil || model == "" {
					return "", false
				}
				wantModel = false
			}
		case ':':
			if wantModel && bytes.TrimLeft(body[i+1:], " \t\r\n")[0] != '"' {
				return "", false
			}
		}
	}
	return model, false
}

// The Claude relay takes the actor JWT in either form (auth.ActorToken).
// Neither form accepts provider keys: both go through the actor JWT verifier.
func claudeActorToken(r *http.Request) (string, bool) {
	return auth.ActorToken(r)
}

func (c *Claude) forward(r *http.Request, body []byte, token string) (*http.Response, error) {
	ctx, cancel := context.WithCancel(r.Context())
	target := strings.TrimRight(c.Upstream, "/") + strings.TrimPrefix(r.URL.Path, "/anthropic")
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		cancel()
		return nil, err
	}
	for _, name := range []string{"Accept", "User-Agent", "X-App", "Anthropic-Version", "Anthropic-Beta"} {
		if values := r.Header.Values(name); len(values) > 0 {
			req.Header[name] = append([]string(nil), values...)
		}
	}
	req.Header.Set("Content-Type", "application/json")
	if req.Header.Get("Anthropic-Version") == "" {
		req.Header.Set("Anthropic-Version", "2023-06-01")
	}
	betas := strings.Join(req.Header.Values("Anthropic-Beta"), ",")
	if c.APIKeyMode {
		req.Header.Set("X-Api-Key", token)
		req.Header.Del("Anthropic-Beta")
		for _, beta := range strings.Split(betas, ",") {
			if flag := strings.TrimSpace(beta); flag != "" && flag != ClaudeOAuthBeta {
				req.Header.Add("Anthropic-Beta", flag)
			}
		}
	} else {
		req.Header.Set("Authorization", "Bearer "+token)
		if !slices.Contains(strings.Split(strings.ReplaceAll(betas, " ", ""), ","), ClaudeOAuthBeta) {
			betas = strings.Trim(betas+","+ClaudeOAuthBeta, ",")
		}
		req.Header.Set("Anthropic-Beta", betas)
	}
	resp, err := WithoutRedirects(c.Client).Do(req)
	if err != nil {
		cancel()
		return nil, err
	}
	c.recordQuota(r.Context(), resp, c.now().UTC())
	resp.Body = &responseBody{
		ReadCloser: resp.Body, cancel: cancel,
		timer: time.AfterFunc(c.StreamIdleTimeout, cancel), idle: c.StreamIdleTimeout,
	}
	return resp, nil
}

// shed refuses a call that a quota warning keeps from the provider.
func (c *Claude) shed(w http.ResponseWriter, r *http.Request, atespace string, claim bool) (outcome, bool) {
	now := c.now()
	until, shed := c.warningShed(now, atespace, c.quotaView(now), claim)
	if !shed {
		return outcome{}, false
	}
	trace.SpanFromContext(r.Context()).SetAttributes(attribute.String("quota.state", "warning"))
	extra := map[string]string{}
	if !until.IsZero() {
		extra["resets_at"] = until.UTC().Format(time.RFC3339)
	}
	return writeError(w, http.StatusTooManyRequests, ErrClaudeQuotaWarning, "quota_shed", extra), true
}

// quotaView is the stored reading of the Claude grant. A decision about a call
// reads it once: a refresh can come between two reads.
func (c *Claude) quotaView(now time.Time) quota.View {
	if c.Quota == nil {
		return quota.View{}
	}
	return c.Quota.GetGrantAt(ClaudeQuotaProvider, now.UTC())
}

// warningShed lets one request per QuotaProbeInterval pass the warning in view.
// A request passes a due probe without claim, and takes it with claim.
func (c *Claude) warningShed(now time.Time, atespace string, view quota.View, claim bool) (time.Time, bool) {
	if !slices.Contains(c.ShedOnWarningAtespaces, atespace) {
		return time.Time{}, false
	}
	if !view.Observed || view.Status != "warning" {
		return time.Time{}, false
	}
	var reset time.Time
	if unix := c.warningReset.Load(); unix > 0 {
		reset = time.Unix(unix, 0).UTC()
		if !reset.After(now) {
			return time.Time{}, false
		}
	}
	if c.probe(now, view.ReceivedAt, claim) {
		return time.Time{}, false
	}
	return reset, true
}

func (c *Claude) probe(now, observed time.Time, claim bool) bool {
	last := c.lastProbe.Load()
	if now.Before(c.probeDue(last, observed)) {
		return false
	}
	return !claim || c.lastProbe.CompareAndSwap(last, now.UnixNano())
}

// probeDue is one QuotaProbeInterval after the last probe or reading.
func (c *Claude) probeDue(last int64, observed time.Time) time.Time {
	interval := c.QuotaProbeInterval
	if interval <= 0 {
		interval = DefaultQuotaProbeInterval
	}
	since := observed
	if last != 0 && time.Unix(0, last).After(since) {
		since = time.Unix(0, last)
	}
	return since.Add(interval)
}

// shedUntil is when view makes a call from atespace next worth a try, or zero
// when that is now. A warning sheds the call here until the next probe is due. After a
// rejection the provider refuses it until the reset. A rejection without a reset
// clears only when a call passes, so that one also gets a try each interval.
func (c *Claude) shedUntil(now time.Time, atespace string, view quota.View) time.Time {
	until := quotaReset(view)
	if reset, shed := c.warningShed(now, atespace, view, false); shed {
		until = c.probeDue(c.lastProbe.Load(), view.ReceivedAt)
		if !reset.IsZero() && reset.Before(until) {
			until = reset
		}
	} else if view.Observed && view.Status == "rejected" && len(view.Windows) == 0 {
		until = c.probeDue(c.lastProbe.Load(), view.ReceivedAt)
	}
	if !until.After(now) {
		return time.Time{}
	}
	return until
}

// QuotaHandler serves QuotaStatus. ShedUntil is about the atespace that the
// query names. A read claims no probe.
func (c *Claude) QuotaHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		now := c.now()
		view := c.quotaView(now)
		out := quotaStatus(view)
		if atespace := r.URL.Query().Get("atespace"); atespace != "" {
			if until := c.shedUntil(now, atespace, view); !until.IsZero() {
				out.ShedUntil = until.UTC().Format(time.RFC3339Nano)
			}
		}
		writeQuotaStatus(w, out)
	})
}

func (c *Claude) recordQuota(ctx context.Context, resp *http.Response, now time.Time) {
	if c.Quota == nil {
		return
	}
	const prefix = "Anthropic-Ratelimit-Unified-"
	status := resp.Header.Get(prefix + "Status")
	var reset time.Time
	if unix, err := strconv.ParseInt(resp.Header.Get(prefix+"Reset"), 10, 64); err == nil {
		reset = time.Unix(unix, 0).UTC()
	}
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		status = "rejected"
		retry := resp.Header.Get("Retry-After")
		if seconds, err := strconv.ParseUint(retry, 10, 32); err == nil {
			reset = now.Add(time.Duration(seconds) * time.Second)
		} else if date, err := http.ParseTime(retry); err == nil {
			reset = date.UTC()
		}
	case resp.StatusCode >= 200 && resp.StatusCode < 300 && status == "":
		prev := c.Quota.GetGrantAt(ClaudeQuotaProvider, now).Status
		if prev != "rejected" && prev != "warning" {
			return
		}
		status = "allowed"
	}
	if status == "allowed_warning" {
		status = "warning"
	}
	if status != "allowed" && status != "warning" && status != "rejected" {
		return
	}
	if status == "warning" && !reset.IsZero() {
		c.warningReset.Store(reset.Unix())
	} else {
		c.warningReset.Store(0)
	}
	trace.SpanFromContext(ctx).SetAttributes(attribute.String("quota.state", status))
	obs := quota.Observation{ObservedAt: now.Format(time.RFC3339Nano), Status: status}
	if status == "rejected" && !reset.IsZero() {
		obs.Windows = []quota.Window{{Name: "unified", UsedPercent: 100, ResetsAt: reset.Format(time.RFC3339Nano)}}
	}
	if err := c.Quota.PutGrant(ClaudeQuotaProvider, ClaudeQuotaProvider, obs, now); err != nil {
		c.Logger.Warn("claude quota observation not recorded", "err", err)
	}
}
