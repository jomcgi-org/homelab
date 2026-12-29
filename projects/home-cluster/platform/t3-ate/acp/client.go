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
	"os/exec"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// TemporalBridgeClient is an optional extension of BridgeClient for Factory v2
// Temporal workflow attach, /steer, and /decide updates.
type TemporalBridgeClient interface {
	DescribeWorkflow(ctx context.Context, workflowID string) (*protocol.WorkflowStatusResponse, error)
	SteerWorkflow(ctx context.Context, req protocol.WorkflowSteerRequest) (*protocol.WorkflowUpdateResponse, error)
	DecideWorkflow(ctx context.Context, req protocol.WorkflowDecideRequest) (*protocol.WorkflowUpdateResponse, error)
}

// MCPResponderBridgeClient is an optional extension of BridgeClient that answers the MCP calls of an
// actor. Without it, a turn gets no T3 Code tools.
type MCPResponderBridgeClient interface {
	RespondMCP(ctx context.Context, sessionID, turnID, callID string, resp protocol.MCPCallResponse) error
}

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
	WatchThread(ctx context.Context, sessionID string, onEvent func(protocol.TurnEvent) error) error
	CancelTurn(ctx context.Context, sessionID, taskID string) (*protocol.ActionResponse, error)
	SuspendThread(ctx context.Context, sessionID, mode string) (*protocol.ActionResponse, error)
	RevertThread(ctx context.Context, sessionID string) (*protocol.ActionResponse, error)
	DeleteThread(ctx context.Context, sessionID string, force bool) (*protocol.ActionResponse, error)
	ListActors(ctx context.Context, atespaceFilter string) (*protocol.ActorsResponse, error)
	GetActor(ctx context.Context, atespace, name string) (*protocol.ActorDetailResponse, error)
	GetActorHistory(ctx context.Context, atespace, name string) (*protocol.HistoryResponse, error)
	MessageActor(ctx context.Context, atespace, name string, req protocol.ActorMessage, onEvent func(protocol.TurnEvent) error) error
	WatchActor(ctx context.Context, atespace, name string, onEvent func(protocol.TurnEvent) error) error
	SuspendActor(ctx context.Context, atespace, name, mode string) (*protocol.ActionResponse, error)
	RevertActor(ctx context.Context, atespace, name string) (*protocol.ActionResponse, error)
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
	// TokenCmd is an optional shell command (executed via "sh -c") that prints a
	// short-lived bearer token on stdout (e.g. OIDC/kubectl token helper). Output
	// is cached for TokenCmdTTL (default 60s).
	TokenCmd string
	// TokenCmdTTL overrides the cache TTL for TokenCmd output (defaults to 60s).
	TokenCmdTTL time.Duration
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

// bridgeStatus returns the HTTP status of a bridge error, or 0 for any other error.
func bridgeStatus(err error) int {
	var bErr *BridgeError
	if errors.As(err, &bErr) {
		return bErr.StatusCode
	}
	return 0
}

const (
	defaultTokenCmdTTL     = 60 * time.Second
	defaultTokenCmdTimeout = 10 * time.Second

	// tokenCmdPipeWait bounds the wait for a process that the token command left behind with its stdout.
	tokenCmdPipeWait = 500 * time.Millisecond

	// syncSuspendLimit covers the 150 s that the bridge gives a snapshot.
	syncSuspendLimit = 3 * time.Minute

	// streamSilence is more than two of the bridge's 20 s keepalives.
	streamSilence = 45 * time.Second
)

var errStreamSilent = fmt.Errorf("the bridge sent nothing for %s", streamSilence)

// HTTPClient is a BridgeClient backed by HTTP/SSE over Unix domain sockets or HTTP(S).
type HTTPClient struct {
	baseURL     string
	token       string
	tokenFile   string
	tokenCmd    string
	tokenCmdTTL time.Duration
	controlHTTP *http.Client
	streamHTTP  *http.Client

	tokenSlot      chan struct{} // held by the one call that reads the cache or runs tokenCmd
	cachedCmdToken string
	cachedCmdUntil time.Time
}

// NewHTTPClient constructs an HTTPClient from cfg.
func NewHTTPClient(cfg ClientConfig) (*HTTPClient, error) {
	timeout := cfg.RequestTimeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	tokenCmdTTL := cfg.TokenCmdTTL
	if tokenCmdTTL <= 0 {
		tokenCmdTTL = defaultTokenCmdTTL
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
		// With HTTP/1.1 only, a request that fails closes its connection. A dead HTTP/2 connection
		// would also get the next requests.
		transport.Protocols = new(http.Protocols)
		transport.Protocols.SetHTTP1(true)
		transport.TLSClientConfig = nil // the clone offers HTTP/2
	default:
		return nil, errors.New("either socket path or bridge URL must be configured")
	}

	return &HTTPClient{
		baseURL:     baseURL,
		token:       strings.TrimSpace(cfg.Token),
		tokenFile:   strings.TrimSpace(cfg.TokenFile),
		tokenCmd:    strings.TrimSpace(cfg.TokenCmd),
		tokenCmdTTL: tokenCmdTTL,
		tokenSlot:   make(chan struct{}, 1),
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

func (c *HTTPClient) bearerToken(ctx context.Context) (string, error) {
	if c.tokenCmd != "" {
		return c.execTokenCmd(ctx)
	}
	if c.tokenFile != "" {
		raw, err := os.ReadFile(c.tokenFile)
		if err != nil {
			return "", fmt.Errorf("read token file %q: %w", c.tokenFile, err)
		}
		return strings.TrimSpace(string(raw)), nil
	}
	return c.token, nil
}

// execTokenCmd gives a call defaultTokenCmdTimeout for the wait and the command together.
func (c *HTTPClient) execTokenCmd(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, defaultTokenCmdTimeout)
	defer cancel()
	select {
	case c.tokenSlot <- struct{}{}:
		defer func() { <-c.tokenSlot }()
	case <-ctx.Done():
		return "", fmt.Errorf("wait for the token command: %w", ctx.Err())
	}

	if c.cachedCmdToken != "" && time.Now().Before(c.cachedCmdUntil) {
		return c.cachedCmdToken, nil
	}

	cmd := exec.CommandContext(ctx, "sh", "-c", c.tokenCmd)
	cmd.WaitDelay = tokenCmdPipeWait
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		errMsg := strings.TrimSpace(stderr.String())
		if errMsg != "" {
			return "", fmt.Errorf("run token command: %w (%s)", err, errMsg)
		}
		return "", fmt.Errorf("run token command: %w", err)
	}
	tok := strings.TrimSpace(stdout.String())
	if tok == "" {
		return "", errors.New("token command returned empty output")
	}
	c.cachedCmdToken = tok
	c.cachedCmdUntil = time.Now().Add(c.tokenCmdTTL)
	return tok, nil
}

// encodedBody is a request body that is JSON already.
type encodedBody []byte

func (c *HTTPClient) newRequest(ctx context.Context, method, path string, body any) (*http.Request, error) {
	var bodyReader io.Reader
	if body != nil {
		raw, encoded := body.(encodedBody)
		if !encoded {
			var err error
			if raw, err = json.Marshal(body); err != nil {
				return nil, fmt.Errorf("marshal request body: %w", err)
			}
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

	tok, err := c.bearerToken(ctx)
	if err != nil {
		return nil, err
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	return req, nil
}

func (c *HTTPClient) doJSON(ctx context.Context, method, path string, reqBody, respOut any) error {
	return c.doJSONWith(ctx, c.controlHTTP, method, path, reqBody, respOut)
}

func (c *HTTPClient) doJSONWith(ctx context.Context, client *http.Client, method, path string, reqBody, respOut any) error {
	req, err := c.newRequest(ctx, method, path, reqBody)
	if err != nil {
		return err
	}

	resp, err := client.Do(req)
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
	return c.stream(ctx, http.MethodPost, "/v1/threads/"+url.PathEscape(sessionID)+"/turns", req, onEvent)
}

// WatchThread streams SSE TurnEvent frames from GET /v1/threads/{sessionId}/watch.
func (c *HTTPClient) WatchThread(ctx context.Context, sessionID string, onEvent func(protocol.TurnEvent) error) error {
	return c.stream(ctx, http.MethodGet, "/v1/threads/"+url.PathEscape(sessionID)+"/watch", nil, onEvent)
}

// stream reads SSE frames until the bridge closes the stream, onEvent fails, ctx ends or the
// connection is silent for streamSilence.
func (c *HTTPClient) stream(ctx context.Context, method, path string, body any, onEvent func(protocol.TurnEvent) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	req, err := c.newRequest(ctx, method, path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")

	// The bridge answers after it has the whole request. The images get 1 s for 64 KiB.
	upload := time.Duration(req.ContentLength>>16) * time.Second
	silence := time.AfterFunc(streamSilence+upload, func() { cancel(errStreamSilent) })
	defer silence.Stop()

	resp, err := c.streamHTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return decodeBridgeError(resp)
	}

	return readSSEStream(ctx, silenceReader{resp.Body, silence}, onEvent)
}

// silenceReader runs the timer only during a read, because onEvent can wait long for the client.
type silenceReader struct {
	io.Reader
	timer *time.Timer
}

func (r silenceReader) Read(p []byte) (int, error) {
	r.timer.Reset(streamSilence)
	defer r.timer.Stop()
	return r.Reader.Read(p)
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
				return context.Cause(ctx)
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

// RespondMCP answers an MCP call of an actor via
// POST /v1/threads/{sessionId}/turns/{turnId}/mcp/responses/{callId}.
func (c *HTTPClient) RespondMCP(ctx context.Context, sessionID, turnID, callID string, resp protocol.MCPCallResponse) error {
	body, err := resp.Encode()
	if err != nil {
		return fmt.Errorf("marshal mcp response: %w", err)
	}
	path := "/v1/threads/" + url.PathEscape(sessionID) + "/turns/" + url.PathEscape(turnID) + "/mcp/responses/" + url.PathEscape(callID)
	return c.doJSON(ctx, http.MethodPost, path, encodedBody(body), nil)
}

// SuspendThread suspends the backing Substrate actor via POST /v1/threads/{sessionId}/suspend.
func (c *HTTPClient) SuspendThread(ctx context.Context, sessionID, mode string) (*protocol.ActionResponse, error) {
	return c.suspend(ctx, "/v1/threads/"+url.PathEscape(sessionID)+"/suspend", mode)
}

func (c *HTTPClient) suspend(ctx context.Context, path, mode string) (*protocol.ActionResponse, error) {
	client := *c.controlHTTP
	if mode == protocol.SuspendSync {
		client.Timeout = max(client.Timeout, syncSuspendLimit)
	}
	var out protocol.ActionResponse
	if err := c.doJSONWith(ctx, &client, http.MethodPost, path, protocol.SuspendRequest{Mode: mode}, &out); err != nil {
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

// ListActors lists live Substrate actors across allowlisted atespaces via GET /v1/actors.
func (c *HTTPClient) ListActors(ctx context.Context, atespaceFilter string) (*protocol.ActorsResponse, error) {
	path := "/v1/actors"
	if atespaceFilter != "" {
		path += "?atespace=" + url.QueryEscape(atespaceFilter)
	}
	var out protocol.ActorsResponse
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetActor fetches full actor metadata and egress policy via GET /v1/actors/{atespace}/{name}.
func (c *HTTPClient) GetActor(ctx context.Context, atespace, name string) (*protocol.ActorDetailResponse, error) {
	var out protocol.ActorDetailResponse
	if err := c.doJSON(ctx, http.MethodGet, actorPath(atespace, name), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func actorPath(atespace, name string) string {
	return "/v1/actors/" + url.PathEscape(atespace) + "/" + url.PathEscape(name)
}

// GetActorHistory fetches the messages of an actor's turn via GET /v1/actors/{atespace}/{name}/history.
func (c *HTTPClient) GetActorHistory(ctx context.Context, atespace, name string) (*protocol.HistoryResponse, error) {
	var out protocol.HistoryResponse
	if err := c.doJSON(ctx, http.MethodGet, actorPath(atespace, name)+"/history", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WatchActor streams the turn of an actor from GET /v1/actors/{atespace}/{name}/watch.
func (c *HTTPClient) WatchActor(ctx context.Context, atespace, name string, onEvent func(protocol.TurnEvent) error) error {
	return c.stream(ctx, http.MethodGet, actorPath(atespace, name)+"/watch", nil, onEvent)
}

// SuspendActor suspends an actor via POST /v1/actors/{atespace}/{name}/suspend.
func (c *HTTPClient) SuspendActor(ctx context.Context, atespace, name, mode string) (*protocol.ActionResponse, error) {
	return c.suspend(ctx, actorPath(atespace, name)+"/suspend", mode)
}

// RevertActor reverts a crashed actor via POST /v1/actors/{atespace}/{name}/revert.
func (c *HTTPClient) RevertActor(ctx context.Context, atespace, name string) (*protocol.ActionResponse, error) {
	var out protocol.ActionResponse
	if err := c.doJSON(ctx, http.MethodPost, actorPath(atespace, name)+"/revert", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DescribeWorkflow attaches/inspects a Temporal workflow via GET /v1/workflows/status.
func (c *HTTPClient) DescribeWorkflow(ctx context.Context, workflowID string) (*protocol.WorkflowStatusResponse, error) {
	return c.DescribeWorkflowRun(ctx, workflowID, "")
}

// DescribeWorkflowRun selects a Temporal run. Older bridges ignore runId.
func (c *HTTPClient) DescribeWorkflowRun(ctx context.Context, workflowID, runID string) (*protocol.WorkflowStatusResponse, error) {
	var out protocol.WorkflowStatusResponse
	path := "/v1/workflows/status?id=" + url.QueryEscape(workflowID)
	if runID != "" {
		path += "&runId=" + url.QueryEscape(runID)
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	if runID != "" && out.RunID != runID {
		return nil, fmt.Errorf("bridge returned run %q, requested %q", out.RunID, runID)
	}
	return &out, nil
}

// SteerWorkflow sends a Temporal /steer update via POST /v1/workflows/steer.
func (c *HTTPClient) SteerWorkflow(ctx context.Context, req protocol.WorkflowSteerRequest) (*protocol.WorkflowUpdateResponse, error) {
	var out protocol.WorkflowUpdateResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/workflows/steer", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DecideWorkflow sends a Temporal /decide update via POST /v1/workflows/decide.
func (c *HTTPClient) DecideWorkflow(ctx context.Context, req protocol.WorkflowDecideRequest) (*protocol.WorkflowUpdateResponse, error) {
	var out protocol.WorkflowUpdateResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/workflows/decide", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *HTTPClient) MessageActor(ctx context.Context, atespace, name string, req protocol.ActorMessage, onEvent func(protocol.TurnEvent) error) error {
	return c.stream(ctx, http.MethodPost, actorPath(atespace, name)+"/message", req, onEvent)
}
