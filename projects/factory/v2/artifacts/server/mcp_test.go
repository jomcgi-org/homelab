package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/sse"
)

const mcpAtespace = "t3-operator"

// newMCPTurn makes an active turn and returns the token of its actor.
func newMCPTurn(t *testing.T, h *testHarness, turnID, assignment string) string {
	t.Helper()
	actor := "actor-" + turnID
	body := fmt.Sprintf(`{
		"turn_id": %q, "workflow_id": %q, "turn_seq": 1, "atespace": %q,
		"pool_namespace": "t3-ate", "pool_name": "operator", "actor_name": %q, "generation": 1,
		"role": "operator", "model_allowlist": ["claude-sonnet-4-5"], "output_prefix": %q,
		"max_concurrency": 1, "max_spend_micros": 500000, "ttl_seconds": 3600, "assignment": %s
	}`, turnID, "wf-"+turnID, mcpAtespace, actor, "turns/"+turnID, assignment)
	if rec := h.do(t, http.MethodPost, "/internal/v1/grants/reserve", "runner-tok", []byte(body), nil); rec.Code != http.StatusCreated {
		t.Fatalf("reserve = %d %s", rec.Code, rec.Body)
	}
	if rec := h.do(t, http.MethodPost, "/internal/v1/grants/"+turnID+"/activate", "runner-tok", []byte(`{"actor_uid":"uid-`+turnID+`"}`), nil); rec.Code != http.StatusOK {
		t.Fatalf("activate = %d %s", rec.Code, rec.Body)
	}
	return h.actorToken(t, mcpAtespace, actor, "uid-"+turnID)
}

func wantError(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if rec.Code != status || !strings.Contains(rec.Body.String(), `"`+code+`"`) {
		t.Fatalf("%s = %d %s, want %d %s", what, rec.Code, rec.Body, status, code)
	}
}

// startMCPCall sends POST /v1/mcp/call and returns its answer later.
func startMCPCall(t *testing.T, h *testHarness, token, body string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	out := make(chan *httptest.ResponseRecorder, 1)
	go func() { out <- h.do(t, http.MethodPost, "/v1/mcp/call", token, []byte(body), nil) }()
	return out
}

func recvWithin[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(20 * time.Second):
		t.Fatalf("no %s", what)
		panic("unreachable")
	}
}

func TestMCPCallRoundTrip(t *testing.T) {
	h := newHarness(t, ModeStandard, "", nil)
	token := newMCPTurn(t, h, "turn-mcp", `{"cli":"claude","t3_mcp":true}`)

	rec := h.do(t, http.MethodGet, "/v1/assignment", token, nil, nil)
	if !strings.Contains(rec.Body.String(), `"t3_mcp":true`) {
		t.Fatalf("assignment = %s, want t3_mcp", rec.Body)
	}

	_, events, unsub := h.srv.hub.Subscribe("turn-mcp", 0)
	defer unsub()

	call := startMCPCall(t, h, token, `{"method":"tools/call","params":{"name":"t3_thread_list","arguments":{}}}`)
	ev := recvWithin[sse.Event](t, "mcp_request event", events)
	var payload mcpRequestPayload
	if err := json.Unmarshal(ev.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if ev.Type != "mcp_request" || ev.ToolName != "tools/call" || ev.ToolID == "" || payload.CallID != ev.ToolID ||
		payload.Method != "tools/call" || string(payload.Params) != `{"name":"t3_thread_list","arguments":{}}` {
		t.Fatalf("event = %+v payload = %s", ev, ev.Payload)
	}

	path := "/internal/v1/turns/turn-mcp/mcp/responses/" + ev.ToolID
	answer := []byte(`{"result":{"content":[]}}`)
	// Only an internal subject can answer. The actor and a stream reader cannot.
	for _, tok := range []string{token, "bridge-tok", "unknown-tok", ""} {
		if rec := h.do(t, http.MethodPost, path, tok, answer, nil); rec.Code != http.StatusForbidden && rec.Code != http.StatusUnauthorized {
			t.Fatalf("answer without internal access = %d %s", rec.Code, rec.Body)
		}
	}
	wantError(t, "answer of another turn", h.do(t, http.MethodPost, "/internal/v1/turns/other/mcp/responses/"+ev.ToolID, "runner-tok", answer, nil), 404, "mcp_call_not_found")
	wantError(t, "empty answer", h.do(t, http.MethodPost, path, "runner-tok", []byte(`{}`), nil), 400, "mcp_result_or_error_required")
	wantError(t, "bad call ID", h.do(t, http.MethodPost, "/internal/v1/turns/turn-mcp/mcp/responses/nope", "runner-tok", answer, nil), 400, "invalid_mcp_call_id")
	big := append(append([]byte(`{"result":"`), bytes.Repeat([]byte("a"), int(MaxMCPResponseBytes))...), `"}`...)
	wantError(t, "large answer", h.do(t, http.MethodPost, path, "runner-tok", big, nil), 413, "mcp_body_too_large")

	if rec := h.do(t, http.MethodPost, path, "runner-tok", answer, nil); rec.Code != http.StatusOK {
		t.Fatalf("answer = %d %s", rec.Code, rec.Body)
	}
	got := recvWithin(t, "answer of the call", call)
	if got.Code != http.StatusOK || strings.TrimSpace(got.Body.String()) != string(answer) {
		t.Fatalf("call = %d %s, want %s", got.Code, got.Body, answer)
	}
	wantError(t, "second answer", h.do(t, http.MethodPost, path, "runner-tok", answer, nil), 404, "mcp_call_not_found")

	// An MCP error goes through as an error.
	call = startMCPCall(t, h, token, `{"method":"tools/list"}`)
	ev = recvWithin[sse.Event](t, "mcp_request event", events)
	h.do(t, http.MethodPost, "/internal/v1/turns/turn-mcp/mcp/responses/"+ev.ToolID, "runner-tok", []byte(`{"error":{"code":-32000,"message":"no"}}`), nil)
	if got := recvWithin(t, "answer of the call", call); strings.TrimSpace(got.Body.String()) != `{"error":{"code":-32000,"message":"no"}}` {
		t.Fatalf("call = %d %s", got.Code, got.Body)
	}
}

func TestMCPCallRefusals(t *testing.T) {
	h := newHarness(t, ModeStandard, "", nil)
	token := newMCPTurn(t, h, "turn-yes", `{"cli":"claude","t3_mcp":true}`)
	off := newMCPTurn(t, h, "turn-no", `{"cli":"claude"}`)
	list := []byte(`{"method":"tools/list"}`)

	wantError(t, "turn without t3_mcp", h.do(t, http.MethodPost, "/v1/mcp/call", off, list, nil), 403, "mcp_not_allowed")
	wantError(t, "no actor token", h.do(t, http.MethodPost, "/v1/mcp/call", "", list, nil), 401, "actor_unauthenticated")
	for _, method := range []string{"initialize", "notifications/initialized", "sampling/createMessage", "resources/list", "resources/read", "prompts/list", "prompts/get", "TOOLS/CALL", ""} {
		body, _ := json.Marshal(map[string]string{"method": method})
		wantError(t, "method "+method, h.do(t, http.MethodPost, "/v1/mcp/call", token, body, nil), 400, "mcp_method_not_allowed")
	}
	wantError(t, "array params", h.do(t, http.MethodPost, "/v1/mcp/call", token, []byte(`{"method":"tools/call","params":["x"]}`), nil), 400, "invalid_mcp_params")
	big := []byte(`{"method":"tools/call","params":{"a":"` + strings.Repeat("a", int(MaxMCPRequestBytes)) + `"}}`)
	wantError(t, "large call", h.do(t, http.MethodPost, "/v1/mcp/call", token, big, nil), 413, "mcp_body_too_large")

	// POST /v1/events must not be a way around t3_mcp and the method list.
	for _, tok := range []string{token, off} {
		wantError(t, "forged event", h.do(t, http.MethodPost, "/v1/events", tok, []byte(`{"type":"mcp_request","payload":{"call_id":"x","method":"tools/call"}}`), nil), 400, "invalid_event_type")
	}
	for _, turn := range []string{"turn-yes", "turn-no"} {
		if replay, _, unsub := h.srv.hub.Subscribe(turn, 0); len(replay) != 0 {
			t.Fatalf("%s: refused calls published %v", turn, replay)
		} else {
			unsub()
		}
	}
}

func TestMCPCallCapAndRevoke(t *testing.T) {
	h := newHarness(t, ModeStandard, "", nil)
	token := newMCPTurn(t, h, "turn-cap", `{"cli":"claude","t3_mcp":true}`)
	_, events, unsub := h.srv.hub.Subscribe("turn-cap", 0)
	defer unsub()

	const list = `{"method":"tools/list"}`
	var calls []<-chan *httptest.ResponseRecorder
	for range MaxMCPCallsPerTurn {
		calls = append(calls, startMCPCall(t, h, token, list))
		recvWithin[sse.Event](t, "mcp_request event", events)
	}
	wantError(t, "call over the cap", h.do(t, http.MethodPost, "/v1/mcp/call", token, []byte(list), nil), 429, "mcp_calls_exceeded")

	if rec := h.do(t, http.MethodPost, "/internal/v1/grants/turn-cap/revoke", "runner-tok", nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("revoke = %d %s", rec.Code, rec.Body)
	}
	for _, call := range calls {
		wantError(t, "call of a revoked turn", recvWithin(t, "answer of the call", call), 403, "grant_revoked")
	}
	h.srv.mcp.mu.Lock()
	defer h.srv.mcp.mu.Unlock()
	if len(h.srv.mcp.turns) != 0 {
		t.Fatalf("waiters left = %v, want none", h.srv.mcp.turns)
	}
}

func TestMCPCallTimesOut(t *testing.T) {
	h := newHarness(t, ModeStandard, "", nil)
	h.srv.mcp = newMCPBroker(50 * time.Millisecond)
	token := newMCPTurn(t, h, "turn-late", `{"cli":"claude","t3_mcp":true}`)
	_, events, unsub := h.srv.hub.Subscribe("turn-late", 0)
	defer unsub()
	wantError(t, "call with no answer", h.do(t, http.MethodPost, "/v1/mcp/call", token, []byte(`{"method":"tools/list"}`), nil), 504, "mcp_timeout")
	ev := recvWithin[sse.Event](t, "mcp_request event", events)
	wantError(t, "late answer", h.do(t, http.MethodPost, "/internal/v1/turns/turn-late/mcp/responses/"+ev.ToolID, "runner-tok", []byte(`{"result":{}}`), nil), 404, "mcp_call_not_found")
}

func TestMCPRelayIsOffInIntsecMode(t *testing.T) {
	h := newHarness(t, ModeIntsec, "", nil)
	token := h.actorToken(t, IntsecAtespace, "a", "u")
	for path, tok := range map[string]string{
		"/v1/mcp/call": token,
		"/internal/v1/turns/t/mcp/responses/00000000000000000000000000000000": "runner-tok",
	} {
		if rec := h.do(t, http.MethodPost, path, tok, []byte(`{"method":"tools/list"}`), nil); rec.Code != http.StatusNotFound {
			t.Errorf("%s = %d, want 404", path, rec.Code)
		}
	}
}
