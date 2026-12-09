package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// BridgeClient defines the transport contract used by Server to communicate
// with t3-ate-bridge. Implementations can use HTTP/SSE (over Unix domain socket
// or TCP/TLS) or an in-memory test double.
type BridgeClient interface {
	Agents(ctx context.Context) (*protocol.AgentsResponse, error)
	ListThreads(ctx context.Context, agentFilter string) (*protocol.ThreadsResponse, error)
	CreateThread(ctx context.Context, req protocol.CreateThreadRequest) (*protocol.ThreadDetail, error)
	GetThread(ctx context.Context, sessionID string) (*protocol.ThreadDetail, error)
	GetHistory(ctx context.Context, sessionID string) (*protocol.HistoryResponse, error)
	RunTurn(ctx context.Context, sessionID string, req protocol.TurnRequest, onEvent func(protocol.TurnEvent) error) error
	CancelTurn(ctx context.Context, sessionID, taskID string) (*protocol.ActionResponse, error)
	SuspendThread(ctx context.Context, sessionID, mode string) (*protocol.ActionResponse, error)
	RevertThread(ctx context.Context, sessionID string) (*protocol.ActionResponse, error)
	DeleteThread(ctx context.Context, sessionID string, force bool) (*protocol.ActionResponse, error)
}

// ClientConfig configures an HTTP/SSE BridgeClient.
type ClientConfig struct {
	// SocketPath connects to t3-ate-bridge over a Unix domain socket when non-empty.
	SocketPath string
	// BridgeURL connects to t3-ate-bridge over HTTP(S) when SocketPath is empty.
	BridgeURL string
	// Token is an optional static bearer token sent on each request.
	Token string
	// TokenFile is an optional path to a file containing a bearer token (re-read per request for rotation).
	TokenFile string
	// RequestTimeout is the timeout for non-streaming control API requests (defaults to 60s).
	// Streaming turn calls never enforce a client-level timeout.
	RequestTimeout time.Duration
}

// BridgeError represents a non-2xx error response from t3-ate-bridge.
type BridgeError struct {
	StatusCode int
	Code       string
	Message    string
}

func (e *BridgeError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("bridge error (%d %s): %s", e.StatusCode, e.Code, e.Message)
	}
	return fmt.Sprintf("bridge error (%d): %s", e.StatusCode, e.Message)
}

// HTTPClient is a BridgeClient backed by HTTP/SSE over Unix domain sockets or HTTP(S).
type HTTPClient struct {
	baseURL     string
	token       string
	tokenFile   string
	controlHTTP *http.Client
	streamHTTP  *http.Client
}

// NewHTTPClient constructs an HTTPClient from cfg.
func NewHTTPClient(cfg ClientConfig) (*HTTPClient, error) {
	timeout := cfg.RequestTimeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}

	var (
		baseURL   string
		transport *http.Transport
	)

	switch {
	case cfg.SocketPath != "":
		baseURL = "http://unix"
		socketPath := cfg.SocketPath
		dialer := &net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}
		transport = &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", socketPath)
			},
			MaxIdleConns:          16,
			IdleConnTimeout:       90 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		}
	case cfg.BridgeURL != "":
		trimmed := strings.TrimRight(strings.TrimSpace(cfg.BridgeURL), "/")
		parsed, err := url.Parse(trimmed)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return nil, fmt.Errorf("invalid bridge URL %q", cfg.BridgeURL)
		}
		baseURL = trimmed
		transport = http.DefaultTransport.(*http.Transport).Clone()
	default:
		return nil, errors.New("either socket path or bridge URL must be configured")
	}

	return &HTTPClient{
		baseURL:   baseURL,
		token:     strings.TrimSpace(cfg.Token),
		tokenFile: strings.TrimSpace(cfg.TokenFile),
		controlHTTP: &http.Client{
			Transport: transport,
			Timeout:   timeout,
		},
		// No client-level Timeout on streaming turn calls; cancellation is driven by ctx.
		streamHTTP: &http.Client{
			Transport: transport,
			Timeout:   0,
		},
	}, nil
}

func (c *HTTPClient) bearerToken() (string, error) {
	if c.tokenFile != "" {
		raw, err := os.ReadFile(c.tokenFile)
		if err != nil {
			return "", fmt.Errorf("read token file %q: %w", c.tokenFile, err)
		}
		return strings.TrimSpace(string(raw)), nil
	}
	return c.token, nil
}

func (c *HTTPClient) newRequest(ctx context.Context, method, path string, body any) (*http.Request, error) {
	var bodyReader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshal request body: %w", err)
		}
		bodyReader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("create request %s %s: %w", method, path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")

	tok, err := c.bearerToken()
	if err != nil {
		return nil, err
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	return req, nil
}

func (c *HTTPClient) doJSON(ctx context.Context, method, path string, reqBody, respOut any) error {
	req, err := c.newRequest(ctx, method, path, reqBody)
	if err != nil {
		return err
	}

	resp, err := c.controlHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return decodeBridgeError(resp)
	}

	if respOut == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(respOut); err != nil {
		return fmt.Errorf("decode %s %s response: %w", method, path, err)
	}
	return nil
}

func decodeBridgeError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	var env protocol.ErrorResponse
	if err := json.Unmarshal(raw, &env); err == nil && env.Error != "" {
		return &BridgeError{
			StatusCode: resp.StatusCode,
			Code:       env.Code,
			Message:    env.Error,
		}
	}
	msg := strings.TrimSpace(string(raw))
	if msg == "" {
		msg = http.StatusText(resp.StatusCode)
	}
	return &BridgeError{
		StatusCode: resp.StatusCode,
		Message:    msg,
	}
}

// Agents fetches the allowlisted kagent Agents from GET /v1/agents.
func (c *HTTPClient) Agents(ctx context.Context) (*protocol.AgentsResponse, error) {
	var out protocol.AgentsResponse
	if err := c.doJSON(ctx, http.MethodGet, "/v1/agents", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListThreads fetches threads from GET /v1/threads.
func (c *HTTPClient) ListThreads(ctx context.Context, agentFilter string) (*protocol.ThreadsResponse, error) {
	path := "/v1/threads"
	if agentFilter != "" {
		path += "?agent=" + url.QueryEscape(agentFilter)
	}
	var out protocol.ThreadsResponse
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateThread creates a new kagent session via POST /v1/threads.
func (c *HTTPClient) CreateThread(ctx context.Context, req protocol.CreateThreadRequest) (*protocol.ThreadDetail, error) {
	var out protocol.ThreadDetail
	if err := c.doJSON(ctx, http.MethodPost, "/v1/threads", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetThread fetches details for one thread via GET /v1/threads/{sessionId}.
func (c *HTTPClient) GetThread(ctx context.Context, sessionID string) (*protocol.ThreadDetail, error) {
	var out protocol.ThreadDetail
	path := "/v1/threads/" + url.PathEscape(sessionID)
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetHistory fetches message history via GET /v1/threads/{sessionId}/history.
func (c *HTTPClient) GetHistory(ctx context.Context, sessionID string) (*protocol.HistoryResponse, error) {
	var out protocol.HistoryResponse
	path := "/v1/threads/" + url.PathEscape(sessionID) + "/history"
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RunTurn streams SSE TurnEvent frames from POST /v1/threads/{sessionId}/turns.
func (c *HTTPClient) RunTurn(ctx context.Context, sessionID string, req protocol.TurnRequest, onEvent func(protocol.TurnEvent) error) error {
	path := "/v1/threads/" + url.PathEscape(sessionID) + "/turns"
	httpReq, err := c.newRequest(ctx, http.MethodPost, path, req)
	if err != nil {
		return err
	}
	httpReq.Header.Set("Accept", "text/event-stream")
	httpReq.Header.Set("Cache-Control", "no-cache")

	resp, err := c.streamHTTP.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return decodeBridgeError(resp)
	}

	return readSSEStream(ctx, resp.Body, onEvent)
}

func readSSEStream(ctx context.Context, r io.Reader, onEvent func(protocol.TurnEvent) error) error {
	reader := bufio.NewReaderSize(r, 64*1024)
	var dataLines []string

	dispatch := func() error {
		if len(dataLines) == 0 {
			return nil
		}
		payload := strings.Join(dataLines, "\n")
		dataLines = dataLines[:0]
		if strings.TrimSpace(payload) == "" {
			return nil
		}
		var ev protocol.TurnEvent
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			return fmt.Errorf("decode SSE turn event: %w", err)
		}
		if onEvent != nil {
			return onEvent(ev)
		}
		return nil
	}

	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			trimmed := strings.TrimRight(line, "\r\n")
			switch {
			case trimmed == "":
				if derr := dispatch(); derr != nil {
					return derr
				}
			case strings.HasPrefix(trimmed, ":"):
				// SSE comment (e.g. ": keepalive") — ignore.
			case strings.HasPrefix(trimmed, "data:"):
				data := strings.TrimPrefix(trimmed, "data:")
				if strings.HasPrefix(data, " ") {
					data = data[1:]
				}
				dataLines = append(dataLines, data)
			}
		}

		if err != nil {
			if errors.Is(err, io.EOF) {
				if derr := dispatch(); derr != nil {
					return derr
				}
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("read SSE stream: %w", err)
		}
	}
}

// CancelTurn requests cancellation of an active turn via POST /v1/threads/{sessionId}/cancel.
func (c *HTTPClient) CancelTurn(ctx context.Context, sessionID, taskID string) (*protocol.ActionResponse, error) {
	var out protocol.ActionResponse
	path := "/v1/threads/" + url.PathEscape(sessionID) + "/cancel"
	if err := c.doJSON(ctx, http.MethodPost, path, protocol.CancelRequest{TaskID: taskID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SuspendThread suspends the backing Substrate actor via POST /v1/threads/{sessionId}/suspend.
func (c *HTTPClient) SuspendThread(ctx context.Context, sessionID, mode string) (*protocol.ActionResponse, error) {
	var out protocol.ActionResponse
	path := "/v1/threads/" + url.PathEscape(sessionID) + "/suspend"
	if err := c.doJSON(ctx, http.MethodPost, path, protocol.SuspendRequest{Mode: mode}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RevertThread recovers a crashed session/actor via POST /v1/threads/{sessionId}/revert.
func (c *HTTPClient) RevertThread(ctx context.Context, sessionID string) (*protocol.ActionResponse, error) {
	var out protocol.ActionResponse
	path := "/v1/threads/" + url.PathEscape(sessionID) + "/revert"
	if err := c.doJSON(ctx, http.MethodPost, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteThread deletes a kagent session and Substrate actor via DELETE /v1/threads/{sessionId}.
func (c *HTTPClient) DeleteThread(ctx context.Context, sessionID string, force bool) (*protocol.ActionResponse, error) {
	var out protocol.ActionResponse
	path := "/v1/threads/" + url.PathEscape(sessionID)
	if force {
		path += "?force=true"
	}
	if err := c.doJSON(ctx, http.MethodDelete, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
