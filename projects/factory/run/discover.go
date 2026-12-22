package run

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultDiscoverTTL is how long discovered tool descriptors stay cached
	// per (atespace, endpoint).
	DefaultDiscoverTTL = 5 * time.Minute
	maxDiscoveryBytes  = 1 << 20
	maxListPages       = 10
)

// MCPClient speaks Streamable HTTP MCP (JSON-RPC 2.0 over HTTP POST, handling
// both application/json and text/event-stream replies) to upstream MCP servers
// configured in the caller catalog.
type MCPClient struct {
	Client *http.Client
}

// NewMCPClient constructs an MCPClient with safe defaults (no redirects, bounded
// timeout).
func NewMCPClient(timeout time.Duration) *MCPClient {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &MCPClient{
		Client: &http.Client{
			Timeout:       timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func (c *MCPClient) httpClient() *http.Client {
	if c != nil && c.Client != nil {
		return c.Client
	}
	return &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// CallResult is the decoded MCP tools/call result from an upstream MCP server.
type CallResult struct {
	Content           []ContentItem `json:"content"`
	StructuredContent any           `json:"structuredContent,omitempty"`
	IsError           bool          `json:"isError,omitempty"`
}

// ContentItem is one content block in an MCP tool result.
type ContentItem struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func (c *MCPClient) authHeader(ep Endpoint, callerJWT string) (string, error) {
	switch ep.Auth {
	case "", AuthNone:
		return "", nil
	case AuthForwardBearer:
		if callerJWT == "" {
			return "", errors.New("caller bearer token unavailable")
		}
		return "Bearer " + callerJWT, nil
	case AuthBearerFile:
		b, err := os.ReadFile(ep.BearerFile)
		if err != nil {
			return "", fmt.Errorf("read endpoint bearer file: %w", err)
		}
		tok := strings.TrimSpace(string(b))
		if tok == "" {
			return "", errors.New("endpoint bearer file is empty")
		}
		if strings.Contains(tok, " ") {
			return tok, nil
		}
		return "Bearer " + tok, nil
	default:
		return "", fmt.Errorf("unsupported endpoint auth %q", ep.Auth)
	}
}

func (c *MCPClient) postJSONRPC(ctx context.Context, ep Endpoint, callerJWT, sessionID string, payload any, maxBytes int64) (json.RawMessage, string, error) {
	auth, err := c.authHeader(ep, callerJWT)
	if err != nil {
		return nil, sessionID, err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, sessionID, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep.URL, bytes.NewReader(body))
	if err != nil {
		return nil, sessionID, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("User-Agent", "factory-run")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	if sessionID != "" {
		req.Header.Set("Mcp-Session-Id", sessionID)
	}

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, sessionID, fmt.Errorf("mcp request failed: %w", err)
	}
	defer resp.Body.Close()

	if newSession := resp.Header.Get("Mcp-Session-Id"); newSession != "" {
		sessionID = newSession
	}
	if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent {
		return nil, sessionID, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, sessionID, fmt.Errorf("mcp HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, sessionID, fmt.Errorf("read mcp response: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, sessionID, fmt.Errorf("mcp response exceeded %d bytes", maxBytes)
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	var env rpcEnvelope
	if strings.HasPrefix(ct, "text/event-stream") {
		env, err = parseSSEEnvelope(data)
	} else {
		err = json.Unmarshal(data, &env)
	}
	if err != nil {
		return nil, sessionID, fmt.Errorf("decode mcp response: %w", err)
	}
	if env.Error != nil {
		return nil, sessionID, fmt.Errorf("mcp error %d: %s", env.Error.Code, env.Error.Message)
	}
	return env.Result, sessionID, nil
}

// parseSSEEnvelope extracts the JSON-RPC response message from a Streamable
// HTTP SSE reply.
func parseSSEEnvelope(data []byte) (rpcEnvelope, error) {
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 64<<10), maxDiscoveryBytes)
	var dataLines []string
	var last rpcEnvelope
	var found bool
	flush := func() {
		if len(dataLines) == 0 {
			return
		}
		joined := strings.TrimSpace(strings.Join(dataLines, "\n"))
		dataLines = nil
		if joined == "" {
			return
		}
		var env rpcEnvelope
		if err := json.Unmarshal([]byte(joined), &env); err == nil && (len(env.Result) > 0 || env.Error != nil) {
			last = env
			found = true
		}
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			flush()
			continue
		}
		if payload, ok := strings.CutPrefix(line, "data:"); ok {
			dataLines = append(dataLines, strings.TrimSpace(payload))
		}
	}
	flush()
	if !found {
		return rpcEnvelope{}, errors.New("no JSON-RPC payload in SSE response")
	}
	return last, nil
}

func (c *MCPClient) initialize(ctx context.Context, ep Endpoint, callerJWT string) (string, error) {
	_, sid, err := c.postJSONRPC(ctx, ep, callerJWT, "", map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]string{"name": "factory-run", "version": "1"},
		},
	}, maxDiscoveryBytes)
	if err != nil {
		return "", err
	}
	if sid != "" {
		_, _, _ = c.postJSONRPC(ctx, ep, callerJWT, sid, map[string]any{
			"jsonrpc": "2.0",
			"method":  "notifications/initialized",
		}, maxDiscoveryBytes)
	}
	return sid, nil
}

// ListTools discovers tools from ep and filters them strictly through
// ep.AllowsTool.
func (c *MCPClient) ListTools(ctx context.Context, ep Endpoint, callerJWT string) ([]ToolDescriptor, error) {
	sid, err := c.initialize(ctx, ep, callerJWT)
	if err != nil {
		return nil, err
	}
	var (
		out    []ToolDescriptor
		cursor string
	)
	for page := 0; page < maxListPages; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, nextSID, err := c.postJSONRPC(ctx, ep, callerJWT, sid, map[string]any{
			"jsonrpc": "2.0",
			"id":      page + 2,
			"method":  "tools/list",
			"params":  params,
		}, maxDiscoveryBytes)
		if err != nil {
			return nil, err
		}
		sid = nextSID
		var parsed struct {
			Tools      []ToolDescriptor `json:"tools"`
			NextCursor string           `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return nil, fmt.Errorf("decode tools/list: %w", err)
		}
		for _, t := range parsed.Tools {
			if ep.AllowsTool(t.Name) {
				out = append(out, t)
			}
		}
		if parsed.NextCursor == "" {
			return out, nil
		}
		cursor = parsed.NextCursor
	}
	return out, nil
}

// CallTool executes one direct MCP tools/call on ep for tool with args.
func (c *MCPClient) CallTool(ctx context.Context, ep Endpoint, callerJWT, tool string, args json.RawMessage) (*CallResult, error) {
	sid, err := c.initialize(ctx, ep, callerJWT)
	if err != nil {
		return nil, err
	}
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	raw, _, err := c.postJSONRPC(ctx, ep, callerJWT, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      tool,
			"arguments": args,
		},
	}, maxDiscoveryBytes)
	if err != nil {
		return nil, err
	}
	var res CallResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("decode tools/call result: %w", err)
	}
	return &res, nil
}

// DiscoveryCache caches discovered tool descriptors keyed strictly by
// (atespace, endpoint.Name) so callers never share cached descriptors across
// atespaces.
type DiscoveryCache struct {
	Client *MCPClient
	TTL    time.Duration
	Now    func() time.Time
	Log    *slog.Logger

	mu      sync.Mutex
	entries map[cacheKey]cacheEntry
}

type cacheKey struct {
	atespace string
	endpoint string
}

type cacheEntry struct {
	tools     []ToolDescriptor
	expiresAt time.Time
}

// NewDiscoveryCache creates a DiscoveryCache with ttl (defaults to DefaultDiscoverTTL).
func NewDiscoveryCache(client *MCPClient, ttl time.Duration, log *slog.Logger) *DiscoveryCache {
	if ttl <= 0 {
		ttl = DefaultDiscoverTTL
	}
	if log == nil {
		log = slog.Default()
	}
	return &DiscoveryCache{
		Client:  client,
		TTL:     ttl,
		Now:     time.Now,
		Log:     log,
		entries: map[cacheKey]cacheEntry{},
	}
}

func (d *DiscoveryCache) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// DiscoverCaller returns the allowed ToolDescriptors per endpoint name for one
// verified caller atespace.
func (d *DiscoveryCache) DiscoverCaller(ctx context.Context, atespace string, policy *CallerPolicy, callerJWT string) map[string][]ToolDescriptor {
	result := make(map[string][]ToolDescriptor, len(policy.Endpoints))
	for _, ep := range policy.Endpoints {
		tools := d.discoverEndpoint(ctx, atespace, ep, callerJWT)
		result[ep.Name] = tools
	}
	return result
}

func (d *DiscoveryCache) discoverEndpoint(ctx context.Context, atespace string, ep Endpoint, callerJWT string) []ToolDescriptor {
	// invariant: HOME-928-1
	key := cacheKey{atespace: atespace, endpoint: ep.Name}
	now := d.now()

	d.mu.Lock()
	if ent, ok := d.entries[key]; ok && now.Before(ent.expiresAt) {
		tools := append([]ToolDescriptor(nil), ent.tools...)
		d.mu.Unlock()
		return tools
	}
	d.mu.Unlock()

	var (
		tools []ToolDescriptor
		err   error
	)
	// Endpoints authenticated by Substrate actor JWT require the upstream's own
	// audience (not factory-run's caller JWT), and playwright (browser-mcp) sits
	// behind atenet-egress for egress-scan and Host checks. Use configured static
	// tool descriptors directly when present instead of failing a direct probe.
	if (ep.Auth == AuthForwardBearer || ep.Name == "playwright") && len(ep.StaticTools) > 0 {
		for _, st := range ep.StaticTools {
			if ep.AllowsTool(st.Name) {
				tools = append(tools, st)
			}
		}
	} else {
		if d.Client != nil {
			discoverCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			tools, err = d.Client.ListTools(discoverCtx, ep, callerJWT)
			cancel()
		}
		if err != nil || (d.Client == nil && len(ep.StaticTools) > 0) {
			if err != nil {
				d.Log.Warn("mcp tool discovery failed", "atespace", atespace, "endpoint", ep.Name, "err", err)
			}
			if len(ep.StaticTools) > 0 {
				for _, st := range ep.StaticTools {
					if ep.AllowsTool(st.Name) {
						tools = append(tools, st)
					}
				}
			} else {
				return nil
			}
		}
	}

	d.mu.Lock()
	d.entries[key] = cacheEntry{
		tools:     append([]ToolDescriptor(nil), tools...),
		expiresAt: d.now().Add(d.TTL),
	}
	d.mu.Unlock()
	return tools
}
