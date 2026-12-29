package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	t3MCPPath            = "/mcp"
	t3MCPProtocolVersion = "2025-03-26"
	// t3MCPMaxRequestBytes is more than factory-artifacts takes, so that
	// factory-artifacts owns the limit and its answer goes to the model.
	t3MCPMaxRequestBytes = 1 << 20
	// t3MCPMaxInFlight is the limit of factory-artifacts for one turn. This server
	// refuses more requests before it reads them.
	t3MCPMaxInFlight = 8
	// t3MCPReadLimit is how long a client can take to send its request body.
	t3MCPReadLimit = 10 * time.Second

	rpcParseError     = -32700
	rpcInvalidRequest = -32600
	rpcMethodNotFound = -32601
	rpcRelayFailed    = -32000
)

// t3MCPRelayed are the MCP methods that go to T3 Code.
var t3MCPRelayed = map[string]bool{
	"tools/list":     true,
	"tools/call":     true,
	"resources/list": true,
	"resources/read": true,
	"prompts/list":   true,
	"prompts/get":    true,
}

// MCPError is the error object of an MCP JSON-RPC response.
type MCPError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type mcpRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *MCPError       `json:"error,omitempty"`
}

// t3MCPCaller sends one MCP call to T3 Code.
type t3MCPCaller interface {
	CallT3MCP(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, *MCPError, error)
}

// t3MCPServer is a Streamable HTTP MCP server on loopback. It gives the CLI of
// the turn the tools of T3 Code, and it holds no credential.
type t3MCPServer struct {
	caller t3MCPCaller
	slots  chan struct{}
	http   *http.Server
	url    string
}

// startT3MCPServer listens on a free loopback port. The caller must call Close.
func startT3MCPServer(caller t3MCPCaller) (*t3MCPServer, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen for the T3 Code MCP server: %w", err)
	}
	s := &t3MCPServer{
		caller: caller,
		slots:  make(chan struct{}, t3MCPMaxInFlight),
		url:    "http://" + ln.Addr().String() + t3MCPPath,
	}
	mux := http.NewServeMux()
	mux.HandleFunc(t3MCPPath, s.handle)
	s.http = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := s.http.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("turn-agent: T3 Code MCP server: %v", err)
		}
	}()
	return s, nil
}

// URL is the MCP endpoint for the CLI.
func (s *t3MCPServer) URL() string { return s.url }

// Close stops the server and the calls that are in flight.
func (s *t3MCPServer) Close() { _ = s.http.Close() }

func (s *t3MCPServer) handle(w http.ResponseWriter, r *http.Request) {
	if !loopbackOrigin(r.Header.Get("Origin")) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		// No server-sent event stream and no session, so no GET and no DELETE.
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// The deadline also bounds the unread body of a refused request. The server
	// clears it before the next request of the connection.
	conn := http.NewResponseController(w)
	_ = conn.SetReadDeadline(time.Now().Add(t3MCPReadLimit))
	select {
	case s.slots <- struct{}{}:
	default:
		writeMCPResponse(w, http.StatusTooManyRequests, mcpRPCResponse{
			Error: &MCPError{rpcRelayFailed, fmt.Sprintf("too many calls of T3 Code tools: %d run already, try again later", t3MCPMaxInFlight)},
		})
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, t3MCPMaxRequestBytes))
	_ = conn.SetReadDeadline(time.Time{}) // it would end the context of the call
	status, resp := http.StatusRequestTimeout, mcpRPCResponse{Error: &MCPError{rpcInvalidRequest, "the request body did not arrive"}}
	if err == nil {
		status, resp = s.answer(r.Context(), body)
	} else if errors.As(err, new(*http.MaxBytesError)) {
		status, resp.Error = http.StatusRequestEntityTooLarge, &MCPError{rpcInvalidRequest, "request body is too large"}
	}
	<-s.slots // before the response, because the client can send its next call at once
	if status == http.StatusAccepted {
		w.WriteHeader(status)
		return
	}
	writeMCPResponse(w, status, resp)
}

// answer handles one JSON-RPC message. HTTP 202 has no response.
func (s *t3MCPServer) answer(ctx context.Context, body []byte) (int, mcpRPCResponse) {
	var req mcpRPCRequest
	if err := json.Unmarshal(body, &req); err != nil {
		code := rpcParseError
		if json.Valid(body) {
			code = rpcInvalidRequest // A batch, for example.
		}
		return http.StatusBadRequest, mcpRPCResponse{Error: &MCPError{code, "expected one JSON-RPC 2.0 message"}}
	}
	if len(req.ID) == 0 || bytes.Equal(req.ID, []byte("null")) || req.Method == "" && req.JSONRPC == "2.0" {
		// A notification, or a response to a request that this server never sends.
		return http.StatusAccepted, mcpRPCResponse{}
	}
	resp := mcpRPCResponse{ID: req.ID}
	if req.JSONRPC != "2.0" {
		resp.Error = &MCPError{rpcInvalidRequest, "jsonrpc must be 2.0"}
		return http.StatusBadRequest, resp
	}

	switch {
	case req.Method == "initialize":
		result, err := t3MCPInitializeResult(req.Params)
		if err != nil {
			resp.Error = &MCPError{rpcRelayFailed, err.Error()}
		}
		resp.Result = result
	case req.Method == "ping":
		resp.Result = json.RawMessage(`{}`)
	case t3MCPRelayed[req.Method]:
		resp.Result, resp.Error = s.relay(ctx, req.Method, req.Params)
	default:
		resp.Error = &MCPError{rpcMethodNotFound, "method not found: " + req.Method}
	}
	return http.StatusOK, resp
}

func (s *t3MCPServer) relay(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, *MCPError) {
	result, mcpErr, err := s.caller.CallT3MCP(ctx, method, params)
	if err != nil {
		log.Printf("turn-agent: T3 Code MCP %s: %v", method, err)
		return nil, &MCPError{rpcRelayFailed, "T3 Code did not answer: " + err.Error()}
	}
	if mcpErr != nil {
		return nil, mcpErr
	}
	if len(result) == 0 {
		result = json.RawMessage("null")
	}
	return result, nil
}

func t3MCPInitializeResult(params json.RawMessage) (json.RawMessage, error) {
	var in struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if len(params) > 0 {
		_ = json.Unmarshal(params, &in)
	}
	if in.ProtocolVersion == "" {
		in.ProtocolVersion = t3MCPProtocolVersion
	}
	return json.Marshal(map[string]any{
		"protocolVersion": in.ProtocolVersion,
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"serverInfo":      map[string]string{"name": "t3-code", "version": "1.0.0"},
	})
}

// loopbackOrigin refuses a web page of another host. The CLIs send no Origin.
func loopbackOrigin(origin string) bool {
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
}

func writeMCPResponse(w http.ResponseWriter, status int, resp mcpRPCResponse) {
	resp.JSONRPC = "2.0"
	if len(resp.ID) == 0 {
		resp.ID = json.RawMessage("null")
	}
	raw, err := marshalUnescaped(resp)
	if err != nil {
		http.Error(w, "encode response", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

// marshalUnescaped keeps <, > and & as they are. An escape makes each one six
// bytes, and HTML in a tool call would then go over the size limits.
func marshalUnescaped(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// startT3MCP starts the loopback server when the assignment allows T3 Code
// tools, and records its URL. The returned function stops it.
func startT3MCP(client *ArtifactsClient, a *Assignment) (func(), error) {
	if !a.T3MCP || !cliTakesMCP(a.CLI) {
		return func() {}, nil
	}
	srv, err := startT3MCPServer(client)
	if err != nil {
		return nil, err
	}
	a.T3MCPURL = srv.URL()
	return srv.Close, nil
}

func cliTakesMCP(cli string) bool {
	cli = strings.ToLower(strings.TrimSpace(cli))
	return cli == "claude" || cli == "codex"
}
