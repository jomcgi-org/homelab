package syncer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"nhooyr.io/websocket"
)

// T3ClientConfig configures a local T3 Code WebSocket RPC client.
type T3ClientConfig struct {
	// Origin is the HTTP(S) origin of the T3 Code server (e.g. http://127.0.0.1:3773).
	// When empty, DiscoverOrigin reads ~/.t3/userdata/server-runtime.json and falls
	// back to http://127.0.0.1:3773.
	Origin string
	// T3Bin is the path to the local `t3` binary used to mint scoped bearer tokens
	// when neither TokenFile nor TokenCmd is configured.
	T3Bin string
	// TokenFile optionally reads a static bearer token from disk.
	TokenFile string
	// TokenCmd optionally runs a shell command printing a bearer token to stdout.
	TokenCmd string
	// TokenTTL controls how long an auto-minted `t3 auth session issue` token stays valid.
	TokenTTL time.Duration
	// HTTPClient optionally overrides the HTTP client used for ticket requests.
	HTTPClient *http.Client
}

// ImportSessionInput matches T3 Code's AcpRegistryImportSessionInput contract.
type ImportSessionInput struct {
	InstanceID string `json:"instanceId"`
	ProjectID  string `json:"projectId"`
	SessionID  string `json:"sessionId"`
	Title      string `json:"title,omitempty"`
	UpdatedAt  string `json:"updatedAt,omitempty"`
}

// ImportSessionResult matches T3 Code's AcpRegistryImportSessionResult contract.
type ImportSessionResult struct {
	ThreadID string `json:"threadId"`
	Imported bool   `json:"imported"`
}

// T3Importer imports native ACP sessions into a T3 Code project.
type T3Importer interface {
	ImportSession(ctx context.Context, input ImportSessionInput) (*ImportSessionResult, error)
}

// T3RPCClient calls T3 Code's Effect RPC endpoints over WebSocket.
type T3RPCClient struct {
	origin     string
	t3Bin      string
	tokenFile  string
	tokenCmd   string
	tokenTTL   time.Duration
	httpClient *http.Client

	reqSeq atomic.Uint64

	tokenMu     sync.Mutex
	cachedToken string
	tokenExpiry time.Time
}

// NewT3RPCClient creates a T3 Code RPC client.
func NewT3RPCClient(cfg T3ClientConfig) (*T3RPCClient, error) {
	origin := strings.TrimRight(strings.TrimSpace(cfg.Origin), "/")
	if origin == "" {
		origin = DiscoverT3Origin()
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid T3 origin %q", origin)
	}

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	ttl := cfg.TokenTTL
	if ttl <= 0 {
		ttl = 30 * time.Minute
	}

	return &T3RPCClient{
		origin:     origin,
		t3Bin:      strings.TrimSpace(cfg.T3Bin),
		tokenFile:  strings.TrimSpace(cfg.TokenFile),
		tokenCmd:   strings.TrimSpace(cfg.TokenCmd),
		tokenTTL:   ttl,
		httpClient: httpClient,
	}, nil
}

// DiscoverT3Origin reads ~/.t3/userdata/server-runtime.json if available, falling
// back to http://127.0.0.1:3773.
func DiscoverT3Origin() string {
	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		raw, err := os.ReadFile(filepath.Join(home, ".t3", "userdata", "server-runtime.json"))
		if err == nil {
			var state struct {
				Origin string `json:"origin"`
				Port   int    `json:"port"`
			}
			if json.Unmarshal(raw, &state) == nil {
				if strings.TrimSpace(state.Origin) != "" {
					return strings.TrimRight(strings.TrimSpace(state.Origin), "/")
				}
				if state.Port > 0 {
					return fmt.Sprintf("http://127.0.0.1:%d", state.Port)
				}
			}
		}
	}
	return "http://127.0.0.1:3773"
}

// ImportSession calls T3 Code's server.importAcpRegistrySession RPC.
func (c *T3RPCClient) ImportSession(ctx context.Context, input ImportSessionInput) (*ImportSessionResult, error) {
	raw, err := c.Call(ctx, "server.importAcpRegistrySession", input)
	if err != nil {
		return nil, err
	}
	var out ImportSessionResult
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode importAcpRegistrySession result: %w", err)
	}
	return &out, nil
}

// RefreshProviders triggers server.refreshProviders on the local T3 server.
func (c *T3RPCClient) RefreshProviders(ctx context.Context, instanceID string) error {
	payload := map[string]any{}
	if strings.TrimSpace(instanceID) != "" {
		payload["instanceId"] = strings.TrimSpace(instanceID)
	}
	_, err := c.Call(ctx, "server.refreshProviders", payload)
	return err
}

// Call opens an authenticated WebSocket connection to T3 Code, executes one
// Effect RPC request, and returns the raw JSON success value.
func (c *T3RPCClient) Call(ctx context.Context, tag string, payload any) (json.RawMessage, error) {
	token, err := c.getBearerToken(ctx)
	if err != nil {
		return nil, err
	}

	wsURL, headers, err := c.resolveWebSocketTarget(ctx, token)
	if err != nil {
		// If a cached token was rejected, clear it and retry once.
		if errors.Is(err, errUnauthorized) {
			c.invalidateCachedToken()
			token, err = c.getBearerToken(ctx)
			if err != nil {
				return nil, err
			}
			wsURL, headers, err = c.resolveWebSocketTarget(ctx, token)
		}
		if err != nil {
			return nil, err
		}
	}

	dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	conn, _, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
		HTTPHeader: headers,
	})
	if err != nil {
		return nil, fmt.Errorf("dial T3 websocket %s: %w", sanitizeWSURL(wsURL), err)
	}
	defer func() {
		_ = conn.Close(websocket.StatusNormalClosure, "done")
	}()
	conn.SetReadLimit(16 << 20)

	reqID := strconv.FormatUint(c.reqSeq.Add(1), 10)
	reqFrame := map[string]any{
		"_tag":    "Request",
		"id":      reqID,
		"tag":     tag,
		"payload": payload,
		"headers": []any{},
	}
	encoded, err := json.Marshal(reqFrame)
	if err != nil {
		return nil, fmt.Errorf("marshal RPC request %s: %w", tag, err)
	}

	if err := conn.Write(ctx, websocket.MessageText, encoded); err != nil {
		return nil, fmt.Errorf("write RPC request %s: %w", tag, err)
	}

	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return nil, fmt.Errorf("read RPC response for %s: %w", tag, err)
		}
		msgs, err := decodeRPCMessages(data)
		if err != nil {
			continue
		}
		for _, msg := range msgs {
			if msg.Tag != "Exit" {
				continue
			}
			if msg.RequestID != reqID {
				continue
			}
			if msg.Exit.Tag == "Success" {
				return msg.Exit.Value, nil
			}
			return nil, fmt.Errorf("T3 RPC %s failed: %s", tag, compactError(msg.Exit.Cause))
		}
	}
}

var errUnauthorized = errors.New("unauthorized")

func (c *T3RPCClient) resolveWebSocketTarget(ctx context.Context, token string) (string, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.origin+"/api/auth/websocket-ticket/rpc", bytes.NewReader([]byte("{}")))
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("request T3 websocket ticket: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "", nil, fmt.Errorf("%w: HTTP %d from websocket-ticket endpoint", errUnauthorized, resp.StatusCode)
	}

	wsBase, err := httpToWSURL(c.origin + "/ws")
	if err != nil {
		return "", nil, err
	}

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		var ticketResp struct {
			Ticket string `json:"ticket"`
		}
		if err := json.Unmarshal(body, &ticketResp); err == nil && strings.TrimSpace(ticketResp.Ticket) != "" {
			u, _ := url.Parse(wsBase)
			q := u.Query()
			q.Set("wsTicket", strings.TrimSpace(ticketResp.Ticket))
			q.Set("orchestrationProtocol", "2")
			q.Set("clientSurface", "cli")
			u.RawQuery = q.Encode()
			hdr := http.Header{}
			hdr.Set("x-t3-orchestration-protocol", "2")
			return u.String(), hdr, nil
		}
	}

	// Fallback: direct bearer header (for servers or test mocks without ticket endpoint).
	u, _ := url.Parse(wsBase)
	q := u.Query()
	q.Set("orchestrationProtocol", "2")
	q.Set("clientSurface", "cli")
	u.RawQuery = q.Encode()
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer "+token)
	hdr.Set("x-t3-orchestration-protocol", "2")
	return u.String(), hdr, nil
}

func (c *T3RPCClient) getBearerToken(ctx context.Context) (string, error) {
	if c.tokenFile != "" {
		raw, err := os.ReadFile(c.tokenFile)
		if err != nil {
			return "", fmt.Errorf("read T3 token file %q: %w", c.tokenFile, err)
		}
		tok := strings.TrimSpace(string(raw))
		if tok == "" {
			return "", fmt.Errorf("T3 token file %q is empty", c.tokenFile)
		}
		return tok, nil
	}

	if envTok := strings.TrimSpace(os.Getenv("T3_AUTH_TOKEN")); envTok != "" && c.tokenCmd == "" {
		return envTok, nil
	}

	c.tokenMu.Lock()
	if c.cachedToken != "" && time.Now().Add(2*time.Minute).Before(c.tokenExpiry) {
		tok := c.cachedToken
		c.tokenMu.Unlock()
		return tok, nil
	}
	c.tokenMu.Unlock()

	var (
		tok string
		err error
	)
	if c.tokenCmd != "" {
		tok, err = runTokenCommand(ctx, c.tokenCmd)
	} else {
		tok, err = c.mintLocalSessionToken(ctx)
	}
	if err != nil {
		return "", err
	}

	c.tokenMu.Lock()
	c.cachedToken = tok
	c.tokenExpiry = time.Now().Add(c.tokenTTL)
	c.tokenMu.Unlock()
	return tok, nil
}

func (c *T3RPCClient) invalidateCachedToken() {
	c.tokenMu.Lock()
	c.cachedToken = ""
	c.tokenExpiry = time.Time{}
	c.tokenMu.Unlock()
}

func (c *T3RPCClient) mintLocalSessionToken(ctx context.Context) (string, error) {
	t3Bin := c.resolveT3Bin()
	ttlArg := fmt.Sprintf("%dm", int(c.tokenTTL.Minutes()))
	if c.tokenTTL < time.Minute {
		ttlArg = "5m"
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	cmd := exec.CommandContext(
		cmdCtx,
		t3Bin,
		"auth", "session", "issue",
		"--scope", "orchestration:read",
		"--scope", "orchestration:operate",
		"--scope", "providers:manage",
		"--ttl", ttlArg,
		"--label", "t3-ate-sync",
		"--token-only",
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("mint T3 session token via %q: %w (%s)", t3Bin, err, strings.TrimSpace(stderr.String()))
	}
	tok := strings.TrimSpace(stdout.String())
	if tok == "" {
		return "", fmt.Errorf("t3 auth session issue returned empty token")
	}
	return tok, nil
}

func (c *T3RPCClient) resolveT3Bin() string {
	if c.t3Bin != "" {
		return c.t3Bin
	}
	if p, err := exec.LookPath("t3"); err == nil {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidate := filepath.Join(home, ".local", "bin", "t3")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return "t3"
}

func runTokenCommand(ctx context.Context, command string) (string, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, "sh", "-c", command)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("t3 token command failed: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	tok := strings.TrimSpace(stdout.String())
	if tok == "" {
		return "", errors.New("t3 token command returned empty token")
	}
	return tok, nil
}

type rpcServerMessage struct {
	Tag       string          `json:"_tag"`
	RequestID string          `json:"requestId"`
	Exit      rpcExitEnvelope `json:"exit"`
}

type rpcExitEnvelope struct {
	Tag   string          `json:"_tag"`
	Value json.RawMessage `json:"value"`
	Cause json.RawMessage `json:"cause"`
}

func decodeRPCMessages(raw []byte) ([]rpcServerMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, errors.New("empty frame")
	}
	if trimmed[0] == '[' {
		var list []rpcServerMessage
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, err
		}
		return list, nil
	}
	var single rpcServerMessage
	if err := json.Unmarshal(trimmed, &single); err != nil {
		return nil, err
	}
	return []rpcServerMessage{single}, nil
}

func httpToWSURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	return u.String(), nil
}

func sanitizeWSURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if u.RawQuery != "" {
		u.RawQuery = "redacted"
	}
	return u.String()
}

func compactError(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "unknown error"
	}
	s := strings.TrimSpace(string(raw))
	if len(s) > 400 {
		return s[:400] + "..."
	}
	return s
}
