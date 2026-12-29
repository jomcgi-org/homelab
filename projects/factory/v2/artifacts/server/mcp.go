package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/sse"
	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/store"
)

const (
	// MaxMCPRequestBytes bounds the body of POST /v1/mcp/call.
	MaxMCPRequestBytes int64 = 256 << 10
	// MaxMCPResponseBytes bounds the body of an MCP response from the bridge.
	MaxMCPResponseBytes int64 = 2 << 20
	// MaxMCPCallsPerTurn bounds the MCP calls that one turn can have in flight.
	MaxMCPCallsPerTurn = 8
	// DefaultMCPCallTimeout is the longest wait for one MCP response.
	DefaultMCPCallTimeout = 90 * time.Second

	mcpRequestEvent = "mcp_request"
)

// allowedMCPMethods are the MCP methods that an actor can relay to T3 Code.
var allowedMCPMethods = map[string]bool{
	"tools/list":     true,
	"tools/call":     true,
	"resources/list": true,
	"resources/read": true,
	"prompts/list":   true,
	"prompts/get":    true,
	"ping":           true,
}

var (
	errMCPBusy    = errors.New("too many mcp calls in flight for the turn")
	errMCPRevoked = errors.New("turn grant revoked")
	errMCPTimeout = errors.New("mcp call timed out")
)

type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// mcpResponse is the outcome of one MCP call: a result or an error.
type mcpResponse struct {
	Result json.RawMessage `json:"result,omitempty"`
	Error  *mcpError       `json:"error,omitempty"`
}

type mcpWaiter struct {
	reply   chan mcpResponse
	revoked chan struct{}
}

// mcpBroker pairs the MCP calls of actors with the responses that the bridge
// posts. It holds state in memory only, as the SSE hub does, so a call and its
// response must reach the same process.
type mcpBroker struct {
	timeout time.Duration
	maxCall int

	mu    sync.Mutex
	turns map[string]map[string]*mcpWaiter
}

func newMCPBroker(timeout time.Duration) *mcpBroker {
	if timeout <= 0 {
		timeout = DefaultMCPCallTimeout
	}
	return &mcpBroker{
		timeout: timeout,
		maxCall: MaxMCPCallsPerTurn,
		turns:   make(map[string]map[string]*mcpWaiter),
	}
}

// register adds a waiter for a new call of turnID. The caller must call forget.
func (b *mcpBroker) register(turnID string) (string, *mcpWaiter, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", nil, err
	}
	callID := hex.EncodeToString(raw[:])

	b.mu.Lock()
	defer b.mu.Unlock()
	calls := b.turns[turnID]
	if len(calls) >= b.maxCall {
		return "", nil, errMCPBusy
	}
	if calls == nil {
		calls = make(map[string]*mcpWaiter)
		b.turns[turnID] = calls
	}
	w := &mcpWaiter{reply: make(chan mcpResponse, 1), revoked: make(chan struct{})}
	calls[callID] = w
	return callID, w, nil
}

// take removes and returns the waiter, or nil if the call is not pending.
func (b *mcpBroker) take(turnID, callID string) *mcpWaiter {
	b.mu.Lock()
	defer b.mu.Unlock()
	calls := b.turns[turnID]
	w := calls[callID]
	if w == nil {
		return nil
	}
	delete(calls, callID)
	if len(calls) == 0 {
		delete(b.turns, turnID)
	}
	return w
}

func (b *mcpBroker) forget(turnID, callID string) { b.take(turnID, callID) }

// respond delivers resp to the pending call. It reports false for a call that
// is unknown, expired, revoked or already answered.
func (b *mcpBroker) respond(turnID, callID string, resp mcpResponse) bool {
	w := b.take(turnID, callID)
	if w == nil {
		return false
	}
	w.reply <- resp
	return true
}

// cancelTurn fails every pending call of turnID.
func (b *mcpBroker) cancelTurn(turnID string) {
	b.mu.Lock()
	calls := b.turns[turnID]
	delete(b.turns, turnID)
	b.mu.Unlock()
	for _, w := range calls {
		close(w.revoked)
	}
}

func (b *mcpBroker) wait(ctx context.Context, w *mcpWaiter) (mcpResponse, error) {
	timer := time.NewTimer(b.timeout)
	defer timer.Stop()
	select {
	case resp := <-w.reply:
		return resp, nil
	case <-w.revoked:
		return mcpResponse{}, errMCPRevoked
	case <-timer.C:
		return mcpResponse{}, errMCPTimeout
	case <-ctx.Done():
		return mcpResponse{}, ctx.Err()
	}
}

type mcpCallRequest struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

type mcpRequestPayload struct {
	CallID string          `json:"call_id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// grantAllowsMCP reports if the assignment of the grant has t3_mcp set. An
// assignment that is absent or not readable does not allow MCP.
func grantAllowsMCP(grant store.Grant) bool {
	var spec TurnAssignmentSpec
	if len(grant.Assignment) == 0 || json.Unmarshal(grant.Assignment, &spec) != nil {
		return false
	}
	return spec.T3MCP
}

// handleActorMCPCall relays one MCP call of an actor to the bridge that streams
// the turn, and waits for the response.
func (s *Server) handleActorMCPCall(w http.ResponseWriter, r *http.Request) {
	_, grant, ok := s.authenticateActor(w, r, false)
	if !ok {
		return
	}
	if !grantAllowsMCP(grant) {
		writeJSONError(w, http.StatusForbidden, "mcp_not_allowed")
		return
	}
	var req mcpCallRequest
	if err := decodeStrictJSON(w, r, MaxMCPRequestBytes, &req); err != nil {
		writeMCPDecodeError(w, err)
		return
	}
	if !allowedMCPMethods[req.Method] {
		writeJSONError(w, http.StatusBadRequest, "mcp_method_not_allowed")
		return
	}
	if params := bytes.TrimSpace(req.Params); len(params) == 0 || bytes.Equal(params, []byte("null")) {
		req.Params = nil
	} else if params[0] != '{' {
		writeJSONError(w, http.StatusBadRequest, "invalid_mcp_params")
		return
	}

	callID, waiter, err := s.mcp.register(grant.TurnID)
	switch {
	case errors.Is(err, errMCPBusy):
		writeJSONError(w, http.StatusTooManyRequests, "mcp_calls_exceeded")
		return
	case err != nil:
		s.logger.Error("register mcp call failed", "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer s.mcp.forget(grant.TurnID, callID)

	// A revoke between authenticateActor and register found no waiter to cancel.
	current, _, _, err := s.store.GetGrant(r.Context(), grant.TurnID)
	if err != nil {
		s.logger.Error("recheck mcp grant failed", "err", err)
		writeJSONError(w, http.StatusServiceUnavailable, "grant_lookup_unavailable")
		return
	}
	if current.RevokedAt != nil || current.State != "active" {
		writeJSONError(w, http.StatusForbidden, "grant_inactive")
		return
	}

	payload, err := json.Marshal(mcpRequestPayload{CallID: callID, Method: req.Method, Params: req.Params})
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	s.hub.PublishEvent(sse.Event{
		TurnID:   grant.TurnID,
		Type:     mcpRequestEvent,
		ToolID:   callID,
		ToolName: req.Method,
		Payload:  payload,
	})
	s.metrics.Events.WithLabelValues(s.mode, mcpRequestEvent).Inc()

	resp, err := s.mcp.wait(r.Context(), waiter)
	switch {
	case errors.Is(err, errMCPRevoked):
		writeJSONError(w, http.StatusForbidden, "grant_revoked")
	case errors.Is(err, errMCPTimeout):
		writeJSONError(w, http.StatusGatewayTimeout, "mcp_timeout")
	case err != nil:
		// The actor went away, so no one reads a reply.
	default:
		writeJSON(w, http.StatusOK, resp)
	}
}

// handleInternalMCPResponse delivers the response of the bridge to the waiting
// POST /v1/mcp/call.
func (s *Server) handleInternalMCPResponse(w http.ResponseWriter, r *http.Request) {
	turnID, callID := r.PathValue("turn_id"), r.PathValue("call_id")
	if strings.TrimSpace(turnID) == "" || !validMCPCallID(callID) {
		writeJSONError(w, http.StatusBadRequest, "invalid_mcp_call_id")
		return
	}
	var resp mcpResponse
	if err := decodeStrictJSON(w, r, MaxMCPResponseBytes, &resp); err != nil {
		writeMCPDecodeError(w, err)
		return
	}
	if (len(resp.Result) == 0) == (resp.Error == nil) {
		writeJSONError(w, http.StatusBadRequest, "mcp_result_or_error_required")
		return
	}
	if !s.mcp.respond(turnID, callID, resp) {
		writeJSONError(w, http.StatusNotFound, "mcp_call_not_found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"call_id": callID, "status": "delivered"})
}

func validMCPCallID(id string) bool {
	raw, err := hex.DecodeString(id)
	return err == nil && len(raw) == 16
}

func writeMCPDecodeError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "mcp_body_too_large")
		return
	}
	writeJSONError(w, http.StatusBadRequest, "invalid_request")
}
