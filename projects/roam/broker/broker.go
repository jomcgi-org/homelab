// Package broker relays allowlisted OpenRouter model calls from Pi Roam
// without exposing the upstream API key or internet egress to the roam pod.
package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	DefaultUpstreamBaseURL      = "https://openrouter.ai/api"
	DefaultMaxRequestBytes      = 16 << 20 // 16 MiB
	DefaultActorMaxRequestBytes = 2 << 20  // 2 MiB (bounds concurrent actor allocations in 128 MiB pod)
	DefaultMaxConcurrent        = 8
	DefaultStreamIdleTimeout    = 5 * time.Minute
	DefaultReferer              = "https://roam.jomcgi.dev"
	DefaultTitle                = "Homelab Pi Roam"
)

// Config configures the cluster-internal Roam model broker.
type Config struct {
	UpstreamBaseURL   string
	KeyFile           string
	AllowedModels     []string
	MCPUpstreamURL    string
	MCPTokenFile      string
	MaxRequestBytes   int64
	MaxConcurrent     int
	StreamIdleTimeout time.Duration
	Referer           string
	Title             string
	// ActorVerifier and ActorAtespaces admit callers of ActorHandler. Set both
	// or neither.
	ActorVerifier  ActorVerifier
	ActorAtespaces []string
	// ActorMeterURL is the meter API of the session mesh, and ActorMeterTokenFile
	// the credential for it. With both, each call of ActorHandler needs a charge
	// handle and goes on the budget of a user. DataHandler has no meter.
	ActorMeterURL       string
	ActorMeterTokenFile string
	Client              *http.Client
	Logger              *slog.Logger
}

// Broker serves OpenAI-compatible and Anthropic Messages endpoints backed by
// OpenRouter, enforcing model allowlists and data_collection: deny, and
// optionally proxies Streamable HTTP MCP calls to session-mesh using a
// pod-bound projected ServiceAccount token.
type Broker struct {
	upstreamBase      string
	keyFile           string
	allowedList       []string
	allowedSet        map[string]struct{}
	mcpUpstreamURL    string
	mcpTokenFile      string
	maxRequestBytes   int64
	streamIdleTimeout time.Duration
	referer           string
	title             string
	actorVerifier     ActorVerifier
	actorAtespaces    []string
	actorMeter        *actorMeter // nil without a meter
	client            *http.Client
	logger            *slog.Logger
	slots             chan struct{}
	actorSlots        chan struct{}
	modelOnlySlots    chan struct{}
	once              sync.Once
}

// New constructs a Broker from cfg.
func New(cfg Config) (*Broker, error) {
	if strings.TrimSpace(cfg.KeyFile) == "" {
		return nil, errors.New("roam-broker: KeyFile is required")
	}
	allowedList := make([]string, 0, len(cfg.AllowedModels))
	allowedSet := make(map[string]struct{}, len(cfg.AllowedModels))
	for _, raw := range cfg.AllowedModels {
		m := strings.TrimSpace(raw)
		if m == "" {
			continue
		}
		if _, dup := allowedSet[m]; dup {
			continue
		}
		allowedSet[m] = struct{}{}
		allowedList = append(allowedList, m)
	}
	if len(allowedList) == 0 {
		return nil, errors.New("roam-broker: AllowedModels must not be empty")
	}

	upstream := strings.TrimRight(strings.TrimSpace(cfg.UpstreamBaseURL), "/")
	if upstream == "" {
		upstream = DefaultUpstreamBaseURL
	}
	maxBytes := cfg.MaxRequestBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxRequestBytes
	}
	maxConc := cfg.MaxConcurrent
	if maxConc <= 0 {
		maxConc = DefaultMaxConcurrent
	}
	idle := cfg.StreamIdleTimeout
	if idle <= 0 {
		idle = DefaultStreamIdleTimeout
	}
	referer := strings.TrimSpace(cfg.Referer)
	if referer == "" {
		referer = DefaultReferer
	}
	title := strings.TrimSpace(cfg.Title)
	if title == "" {
		title = DefaultTitle
	}
	client := cfg.Client
	if client == nil {
		client = &http.Client{
			Transport: &http.Transport{
				Proxy:                 http.ProxyFromEnvironment,
				MaxIdleConns:          32,
				IdleConnTimeout:       90 * time.Second,
				TLSHandshakeTimeout:   10 * time.Second,
				ResponseHeaderTimeout: 180 * time.Second,
			},
		}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

	mcpURL := strings.TrimSpace(cfg.MCPUpstreamURL)
	mcpTokenFile := strings.TrimSpace(cfg.MCPTokenFile)
	if (mcpURL == "") != (mcpTokenFile == "") {
		return nil, errors.New("roam-broker: MCPUpstreamURL and MCPTokenFile must both be set or both be empty")
	}

	if (cfg.ActorVerifier == nil) != (len(cfg.ActorAtespaces) == 0) {
		return nil, errors.New("roam-broker: ActorVerifier and ActorAtespaces must both be set or both be empty")
	}
	if cfg.ActorVerifier != nil {
		if err := checkAtespaces(cfg.ActorAtespaces); err != nil {
			return nil, err
		}
	}

	var meter *actorMeter
	meterURL, meterTokenFile := strings.TrimSpace(cfg.ActorMeterURL), strings.TrimSpace(cfg.ActorMeterTokenFile)
	if (meterURL == "") != (meterTokenFile == "") {
		return nil, errors.New("roam-broker: ActorMeterURL and ActorMeterTokenFile must both be set or both be empty")
	}
	if meterURL != "" {
		if cfg.ActorVerifier == nil {
			return nil, errors.New("roam-broker: ActorMeterURL needs an ActorVerifier")
		}
		var err error
		if meter, err = newActorMeter(meterURL, meterTokenFile, logger); err != nil {
			return nil, err
		}
	}

	return &Broker{
		upstreamBase:      upstream,
		keyFile:           cfg.KeyFile,
		allowedList:       allowedList,
		allowedSet:        allowedSet,
		mcpUpstreamURL:    mcpURL,
		mcpTokenFile:      mcpTokenFile,
		maxRequestBytes:   maxBytes,
		streamIdleTimeout: idle,
		referer:           referer,
		title:             title,
		actorVerifier:     cfg.ActorVerifier,
		actorAtespaces:    cfg.ActorAtespaces,
		actorMeter:        meter,
		client:            client,
		logger:            logger,
		slots:             make(chan struct{}, maxConc),
		actorSlots:        make(chan struct{}, maxConc),
		modelOnlySlots:    make(chan struct{}, maxConc),
	}, nil
}

// ProbeHandler serves /healthz and /readyz on the admin/probe port only.
func (b *Broker) ProbeHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if _, err := b.readKey(); err != nil {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, "key unavailable\n")
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ready\n")
	})
	return mux
}

// Drain waits until each metered call is settled. Call it when no new call can
// start.
func (b *Broker) Drain(ctx context.Context) error {
	if b.actorMeter == nil {
		return nil
	}
	return b.actorMeter.drain(ctx)
}

// DataHandler serves the cluster-internal OpenRouter proxy endpoints.
func (b *Broker) DataHandler() http.Handler {
	return b.dataHandler(true, b.slots)
}

// ModelOnlyHandler shares Roam's inference policy on its own isolated
// concurrency slots. It never serves account metadata or proxies requests with
// the session-mesh credential.
func (b *Broker) ModelOnlyHandler() http.Handler {
	return b.dataHandler(false, b.modelOnlySlots)
}

func (b *Broker) dataHandler(roam bool, slots chan struct{}) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		// Reject browser-originated requests outright (defense-in-depth).
		for _, origin := range r.Header.Values("Origin") {
			if origin != "" {
				writeJSONError(w, http.StatusForbidden, "origin_forbidden")
				b.logCall(r, "", http.StatusForbidden, start)
				return
			}
		}

		switch {
		case roam && r.Method == http.MethodGet && r.URL.Path == "/api/v1/models/user":
			status := b.handleModelsUser(w, r)
			b.logCall(r, "", status, start)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/chat/completions":
			model, status := b.handleInference(w, r, "/v1/chat/completions", false, slots, nil)
			b.logCall(r, model, status, start)
		case r.Method == http.MethodPost && (r.URL.Path == "/api/v1/v1/messages" || r.URL.Path == "/api/v1/messages"):
			model, status := b.handleInference(w, r, "/v1/messages", true, slots, nil)
			b.logCall(r, model, status, start)
		case roam && b.mcpUpstreamURL != "" && r.URL.Path == "/mcp" && (r.Method == http.MethodPost || r.Method == http.MethodGet || r.Method == http.MethodDelete):
			status := b.handleMCP(w, r)
			b.logCall(r, "session-mesh", status, start)
		default:
			writeJSONError(w, http.StatusNotFound, "not_found")
			b.logCall(r, "", http.StatusNotFound, start)
		}
	})
}

func (b *Broker) logCall(r *http.Request, model string, status int, start time.Time, attrs ...any) {
	b.logger.Info("roam-broker request", append([]any{
		"method", r.Method,
		"path", r.URL.Path,
		"model", model,
		"status", status,
		"duration_ms", time.Since(start).Milliseconds(),
	}, attrs...)...)
}

func (b *Broker) readKey() (string, error) {
	return readTokenFile(b.keyFile)
}

func readTokenFile(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	key := strings.TrimSpace(string(raw))
	if key == "" || strings.ContainsAny(key, " \t\r\n") {
		return "", errors.New("empty or invalid key")
	}
	return key, nil
}

func (b *Broker) handleMCP(w http.ResponseWriter, r *http.Request) int {
	// session-mesh serves stateless JSON-RPC over POST /mcp only. Returning 405
	// on GET/DELETE tells Streamable HTTP clients (pi-mcp) there is no SSE stream.
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return http.StatusMethodNotAllowed
	}
	if enc := r.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
		writeJSONError(w, http.StatusUnsupportedMediaType, "unsupported_content_encoding")
		return http.StatusUnsupportedMediaType
	}
	body, err := readBoundedBody(r.Body, b.maxRequestBytes)
	if errors.Is(err, errBodyTooLarge) {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "request_too_large")
		return http.StatusRequestEntityTooLarge
	}
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request")
		return http.StatusBadRequest
	}

	token, err := readTokenFile(b.mcpTokenFile)
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "mesh_token_unavailable")
		return http.StatusServiceUnavailable
	}

	upReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, b.mcpUpstreamURL, bytes.NewReader(body))
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "upstream_request_error")
		return http.StatusInternalServerError
	}
	upReq.ContentLength = int64(len(body))
	if ct := r.Header.Get("Content-Type"); ct != "" {
		upReq.Header.Set("Content-Type", ct)
	} else {
		upReq.Header.Set("Content-Type", "application/json")
	}
	// session-mesh rejects JWTs in Authorization and reads X-Mesh-Authorization.
	upReq.Header.Set("X-Mesh-Authorization", "Bearer "+token)
	for _, h := range []string{"Accept", "MCP-Protocol-Version", "Mcp-Session-Id", "Last-Event-ID"} {
		if v := r.Header.Get(h); v != "" {
			upReq.Header.Set(h, v)
		}
	}

	resp, err := b.client.Do(upReq)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, "mesh_unreachable")
		return http.StatusBadGateway
	}
	defer resp.Body.Close()

	copyResponseHeaders(w.Header(), resp.Header)
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		w.Header().Set("Mcp-Session-Id", sid)
	}
	w.WriteHeader(resp.StatusCode)
	if resp.StatusCode != http.StatusNoContent {
		b.streamBody(w, resp.Body, resp.Body)
	}
	return resp.StatusCode
}

func (b *Broker) handleModelsUser(w http.ResponseWriter, r *http.Request) int {
	key, err := b.readKey()
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "key_unavailable")
		return http.StatusServiceUnavailable
	}

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.upstreamBase+"/v1/models/user", nil)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "upstream_request_error")
		return http.StatusInternalServerError
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")

	resp, err := b.client.Do(req)
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			if readErr == nil {
				if filtered, ok := b.filterModelsPayload(raw); ok {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(filtered)
					return http.StatusOK
				}
			}
		}
	}

	// Fallback: return static allowlist entries so Pi Roam keeps only allowlisted models.
	entries := make([]map[string]string, 0, len(b.allowedList))
	for _, id := range b.allowedList {
		entries = append(entries, map[string]string{"id": id})
	}
	out, _ := json.Marshal(map[string]any{"data": entries})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
	return http.StatusOK
}

func (b *Broker) filterModelsPayload(raw []byte) ([]byte, bool) {
	var payload struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil || payload.Data == nil {
		return nil, false
	}
	filtered := make([]json.RawMessage, 0, len(b.allowedList))
	for _, item := range payload.Data {
		var meta struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(item, &meta); err != nil {
			continue
		}
		if _, ok := b.allowedSet[meta.ID]; ok {
			filtered = append(filtered, item)
		}
	}
	out, err := json.Marshal(map[string]any{"data": filtered})
	if err != nil {
		return nil, false
	}
	return out, true
}

// handleInference meters the call if payer is not nil.
func (b *Broker) handleInference(w http.ResponseWriter, r *http.Request, upstreamPath string, anthropic bool, slots chan struct{}, payer *charge) (string, int) {
	if enc := r.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
		writeJSONError(w, http.StatusUnsupportedMediaType, "unsupported_content_encoding")
		return "", http.StatusUnsupportedMediaType
	}

	// Claim a concurrency slot before allocating/parsing the
	// request body so concurrent uploads cannot exhaust pod memory. Actor
	// calls use their own isolated slot pool and a smaller body bound.
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	default:
		w.Header().Set("Retry-After", "5")
		writeJSONError(w, http.StatusServiceUnavailable, "broker_busy")
		return "", http.StatusServiceUnavailable
	}

	limit := b.maxRequestBytes
	if slots == b.actorSlots && limit > DefaultActorMaxRequestBytes {
		limit = DefaultActorMaxRequestBytes
	}

	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(30 * time.Second))
	body, err := readBoundedBody(r.Body, limit)
	_ = rc.SetReadDeadline(time.Time{})
	if errors.Is(err, errBodyTooLarge) {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "request_too_large")
		return "", http.StatusRequestEntityTooLarge
	}
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request")
		return "", http.StatusBadRequest
	}

	model, err := extractUniqueModel(body)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_json_or_model")
		return "", http.StatusBadRequest
	}
	if _, ok := b.allowedSet[model]; !ok {
		writeJSONError(w, http.StatusForbidden, "model_not_allowed")
		return model, http.StatusForbidden
	}

	forwardBody, err := enforceNoDataCollection(body)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_json")
		return model, http.StatusBadRequest
	}

	var estimate int64
	if payer != nil {
		maxTokens, code := meteredMaxTokens(forwardBody)
		if code != "" {
			writeJSONError(w, http.StatusBadRequest, code)
			return model, http.StatusBadRequest
		}
		estimate = estimateMicros(model, len(forwardBody), maxTokens)
	}

	key, err := b.readKey()
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "key_unavailable")
		return model, http.StatusServiceUnavailable
	}

	upCtx := r.Context()
	if payer != nil {
		var cancel context.CancelFunc
		upCtx, cancel = context.WithTimeout(upCtx, meteredCallDeadline)
		defer cancel()
	}
	upReq, err := http.NewRequestWithContext(upCtx, http.MethodPost, b.upstreamBase+upstreamPath, bytes.NewReader(forwardBody))
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "upstream_request_error")
		return model, http.StatusInternalServerError
	}
	upReq.ContentLength = int64(len(forwardBody))
	upReq.Header.Set("Content-Type", "application/json")
	upReq.Header.Set("Authorization", "Bearer "+key)
	upReq.Header.Set("HTTP-Referer", b.referer)
	upReq.Header.Set("X-Title", b.title)
	if accept := r.Header.Get("Accept"); accept != "" {
		upReq.Header.Set("Accept", accept)
	}
	if anthropic {
		upReq.Header.Set("x-api-key", key)
		if v := r.Header.Get("anthropic-version"); v != "" {
			upReq.Header.Set("anthropic-version", v)
		}
		if beta := r.Header.Get("anthropic-beta"); beta != "" {
			upReq.Header.Set("anthropic-beta", beta)
		}
	}

	var call *meteredCall
	if payer != nil {
		var refused *refusal
		if call, refused = payer.admit(upCtx, model, estimate); refused != nil {
			writeJSONError(w, refused.status, refused.code)
			return model, refused.status
		}
		defer call.finish()
		upReq = call.watch(upReq)
	}

	resp, err := b.client.Do(upReq)
	if err != nil {
		if call != nil && !call.sent.Load() {
			call.free()
		}
		writeJSONError(w, http.StatusBadGateway, "upstream_unreachable")
		return model, http.StatusBadGateway
	}
	defer resp.Body.Close()

	copyResponseHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	if call == nil {
		b.streamBody(w, resp.Body, resp.Body)
		return model, resp.StatusCode
	}
	if resp.StatusCode >= http.StatusBadRequest {
		call.free()
		b.streamBody(w, resp.Body, resp.Body)
		return model, resp.StatusCode
	}
	answer := newUsageReader(resp.Body, resp.Header.Get("Content-Type"))
	b.streamBody(w, answer, resp.Body)
	if usage, ok := answer.usage(); ok {
		call.used(usage)
	}
	return model, resp.StatusCode
}

var errBodyTooLarge = errors.New("body too large")

func readBoundedBody(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errBodyTooLarge
	}
	return data, nil
}

// extractUniqueModel inspects top-level keys of a JSON object and requires
// exactly one string "model" key so duplicate-key smuggling cannot bypass the
// allowlist.
func extractUniqueModel(body []byte) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err != nil {
		return "", err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return "", errors.New("expected JSON object")
	}
	var model string
	seen := false
	for dec.More() {
		kTok, err := dec.Token()
		if err != nil {
			return "", err
		}
		key, ok := kTok.(string)
		if !ok {
			return "", errors.New("expected string key")
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return "", err
		}
		if key == "model" {
			if seen {
				return "", errors.New("duplicate model key")
			}
			var val string
			if err := json.Unmarshal(raw, &val); err != nil || strings.TrimSpace(val) == "" {
				return "", errors.New("invalid model value")
			}
			model = val
			seen = true
		}
	}
	if _, err := dec.Token(); err != nil {
		return "", err
	}
	if !seen {
		return "", errors.New("missing model")
	}
	return model, nil
}

func enforceNoDataCollection(body []byte) ([]byte, error) {
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil || obj == nil {
		return nil, errors.New("expected JSON object")
	}
	provider, ok := obj["provider"].(map[string]any)
	if !ok || provider == nil {
		provider = make(map[string]any)
	}
	provider["data_collection"] = "deny"
	obj["provider"] = provider
	return json.Marshal(obj)
}

func copyResponseHeaders(dst, src http.Header) {
	for _, h := range []string{
		"Content-Type",
		"Cache-Control",
		"X-Request-Id",
		"Retry-After",
	} {
		if v := src.Get(h); v != "" {
			dst.Set(h, v)
		}
	}
}

func (b *Broker) streamBody(w http.ResponseWriter, src io.Reader, closer io.Closer) {
	rc := http.NewResponseController(w)
	idle := b.streamIdleTimeout
	if idle <= 0 {
		idle = DefaultStreamIdleTimeout
	}
	// Close the upstream response if it stalls for longer than streamIdleTimeout,
	// and bound each downstream write so a stalled client cannot hold a slot past
	// the reservation lease.
	timer := time.AfterFunc(idle, func() {
		if closer != nil {
			_ = closer.Close()
		}
	})
	defer timer.Stop()
	buf := make([]byte, 16*1024)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			timer.Reset(idle)
			_ = rc.SetWriteDeadline(time.Now().Add(idle))
			if _, wErr := w.Write(buf[:n]); wErr != nil {
				return
			}
			_ = rc.Flush()
		}
		if err != nil {
			return
		}
	}
}

func writeJSONError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, `{"error":{"type":"roam_broker_error","code":"`+code+`"}}`+"\n")
}
