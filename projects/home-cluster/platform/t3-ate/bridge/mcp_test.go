package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

func TestT3MCPAtespaces(t *testing.T) {
	for csv, want := range map[string][]string{
		"t3-operator":       {"t3-operator"},
		" t3-operator, x ,": {"t3-operator", "x"},
		"":                  nil,
	} {
		if got, err := ParseT3MCPAtespaces(csv); err != nil || !slices.Equal(got, want) {
			t.Errorf("ParseT3MCPAtespaces(%q) = %v, %v; want %v", csv, got, err, want)
		}
	}
	for _, csv := range []string{"factory-intsec", "t3-operator, factory-intsec", "../x"} {
		if got, err := ParseT3MCPAtespaces(csv); err == nil {
			t.Errorf("ParseT3MCPAtespaces(%q) = %v, want an error", csv, got)
		}
	}

	// The runner refuses factory-intsec even if its list has it.
	r := &DirectATETurnRunner{T3MCPAtespaces: []string{"t3-operator", "factory-intsec", ""}}
	for atespace, want := range map[string]bool{"t3-operator": true, "factory-r-homelab": false, "factory-intsec": false, " factory-intsec ": false, "": false} {
		if got := r.t3MCPEnabledFor(atespace); got != want {
			t.Errorf("t3MCPEnabledFor(%q) = %v, want %v", atespace, got, want)
		}
	}
}

func TestT3MCPInTheAssignment(t *testing.T) {
	for _, tc := range []struct {
		name, agent     string
		requested, want bool
	}{
		{"allowed and requested", "t3-operator/t3-operator", true, true},
		{"the client has no relay", "t3-operator/t3-operator", false, false},
		{"atespace not in the list", "factory-r-homelab/coder-v2", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			art := &fakeArtifacts{events: []protocol.TurnEvent{{Type: protocol.EventDone}}}
			runner := &DirectATETurnRunner{Artifacts: art, Ate: &fakeAte{}, T3MCPAtespaces: []string{"t3-operator"}}
			svc, err := NewService(testConfig(), NewMemoryThreadStore(), runner, &fakeAte{}, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			thread, err := svc.CreateThread(context.Background(), protocol.CreateThreadRequest{AgentID: tc.agent})
			if err != nil {
				t.Fatal(err)
			}
			if err := svc.RunTurn(context.Background(), thread.SessionID, protocol.TurnRequest{Text: "hi", T3MCP: tc.requested}, nil); err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(art.reserved[0].Assignment)
			if got := strings.Contains(string(raw), `"t3_mcp":true`); got != tc.want {
				t.Fatalf("assignment = %s, want t3_mcp %v", raw, tc.want)
			}
		})
	}
}

// t3-ate-acp asks for the tools only if the agent has the flag. A config file
// cannot set it.
func TestAgentsAdvertiseT3MCP(t *testing.T) {
	cfg := testConfig()
	for i := range cfg.Agents {
		cfg.Agents[i].T3MCP = true
	}
	for _, tc := range []struct {
		atespaces []string
		want      []string
	}{
		{[]string{"t3-operator"}, []string{"t3-operator/t3-operator"}},
		{nil, nil},
	} {
		svc, err := NewService(cfg, nil, &DirectATETurnRunner{Artifacts: &fakeArtifacts{}, T3MCPAtespaces: tc.atespaces}, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(Handler(svc))
		defer srv.Close()
		resp, err := http.Get(srv.URL + "/v1/agents")
		if err != nil {
			t.Fatal(err)
		}
		var body struct{ Agents []map[string]any }
		err = json.NewDecoder(resp.Body).Decode(&body)
		_ = resp.Body.Close()
		if err != nil || len(body.Agents) != len(cfg.Agents) {
			t.Fatalf("agents = %+v, %v", body, err)
		}
		var got []string
		for _, agent := range body.Agents {
			if agent["t3Mcp"] == true {
				got = append(got, agent["id"].(string))
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("atespaces %v: agents with t3Mcp = %v, want %v", tc.atespaces, got, tc.want)
		}
	}
}

// An older factory-artifacts answers 400 to a field that it does not know.
func TestOlderArtifactsRunsTheTurnWithoutT3MCP(t *testing.T) {
	old := func(req ReserveGrantRequest) error {
		if req.Assignment.T3MCP {
			return fmt.Errorf("%w: unknown field t3_mcp", ErrInvalidInput)
		}
		return nil
	}
	for _, tc := range []struct {
		name      string
		requested bool
		reserve   func(ReserveGrantRequest) error
		tries     int
		want      error
	}{
		{"older server", true, old, 2, nil},
		{"another bad field", true, func(ReserveGrantRequest) error { return ErrInvalidInput }, 2, ErrInvalidInput},
		{"another error", true, func(ReserveGrantRequest) error { return ErrUnavailable }, 1, ErrUnavailable},
		{"no tools in the request", false, func(ReserveGrantRequest) error { return ErrInvalidInput }, 1, ErrInvalidInput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tries := 0
			art := &fakeArtifacts{events: []protocol.TurnEvent{{Type: protocol.EventDone}}, reserveFn: func(req ReserveGrantRequest) error {
				tries++
				return tc.reserve(req)
			}}
			runner := &DirectATETurnRunner{Artifacts: art, Ate: &fakeAte{}, T3MCPAtespaces: []string{"t3-operator"}}
			svc, err := NewService(testConfig(), nil, runner, nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			thread, err := svc.CreateThread(t.Context(), protocol.CreateThreadRequest{AgentID: "t3-operator/t3-operator"})
			if err != nil {
				t.Fatal(err)
			}
			err = svc.RunTurn(t.Context(), thread.SessionID, protocol.TurnRequest{Text: "hi", T3MCP: tc.requested}, nil)
			if !errors.Is(err, tc.want) || tries != tc.tries {
				t.Errorf("turn = %v after %d tries, want %v after %d", err, tries, tc.want, tc.tries)
			}
			if tc.want == nil && (len(art.reserved) != 1 || art.reserved[0].Assignment.T3MCP || art.reserved[0].Assignment.Prompt != "hi") {
				t.Errorf("reserved = %+v, want one grant without t3_mcp", art.reserved)
			}
		})
	}
}

// TestRespondMCPReachesTheActiveTurnOnly runs a turn that waits in an MCP call.
func TestRespondMCPReachesTheActiveTurnOnly(t *testing.T) {
	answered := make(chan string, 1)
	art := &fakeArtifacts{
		streamFn: func(ctx context.Context, turnID string, onEvent func(protocol.TurnEvent) error) error {
			if err := onEvent(protocol.TurnEvent{Type: protocol.EventMCPRequest, TaskID: turnID, MCPCallID: "call-1", MCPMethod: "tools/list"}); err != nil {
				return err
			}
			select {
			case <-answered:
				return onEvent(protocol.TurnEvent{Type: protocol.EventDone})
			case <-ctx.Done():
				return ctx.Err()
			}
		},
		respondFn: func(turnID, callID string, resp protocol.MCPCallResponse) error {
			if callID != "call-1" {
				return ErrNotFound
			}
			answered <- turnID + " " + string(resp.Result)
			return nil
		},
	}
	runner := &DirectATETurnRunner{Artifacts: art, T3MCPAtespaces: []string{"t3-operator"}}
	svc, err := NewService(testConfig(), NewMemoryThreadStore(), runner, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Handler(svc))
	defer srv.Close()
	thread, err := svc.CreateThread(context.Background(), protocol.CreateThreadRequest{AgentID: "t3-operator/t3-operator"})
	if err != nil {
		t.Fatal(err)
	}
	post := func(session, turn, call, body string) int {
		t.Helper()
		resp, err := http.Post(srv.URL+"/v1/threads/"+session+"/turns/"+turn+"/mcp/responses/"+call, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}

	const ok = `{"result":{"tools":[]}}`
	if got := post(thread.SessionID, "turn-1", "call-1", ok); got != http.StatusConflict {
		t.Fatalf("answer without a turn = %d, want 409", got)
	}

	requested, finished := make(chan struct{}), make(chan error, 1)
	go func() {
		finished <- svc.RunTurn(context.Background(), thread.SessionID, protocol.TurnRequest{MessageID: "turn-1", Text: "hi", T3MCP: true}, func(ev protocol.TurnEvent) error {
			if ev.Type == protocol.EventMCPRequest {
				close(requested)
			}
			return nil
		})
	}()
	select {
	case <-requested:
	case <-time.After(10 * time.Second):
		t.Fatal("no mcp_request event")
	}
	for _, tc := range []struct {
		what, session, turn, call, body string
		want                            int
	}{
		{"unknown session", "ate-nope", "turn-1", "call-1", ok, 404},
		{"another turn", thread.SessionID, "turn-2", "call-1", ok, 409},
		{"unknown call", thread.SessionID, "turn-1", "call-2", ok, 404},
		{"no result and no error", thread.SessionID, "turn-1", "call-1", `{}`, 400},
		{"result and error", thread.SessionID, "turn-1", "call-1", `{"result":1,"error":{"code":1,"message":"x"}}`, 400},
		{"too large", thread.SessionID, "turn-1", "call-1", `{"result":"` + strings.Repeat("a", maxMCPBodyBytes) + `"}`, 413},
		{"the pending call", thread.SessionID, "turn-1", "call-1", ok, 200},
	} {
		if got := post(tc.session, tc.turn, tc.call, tc.body); got != tc.want {
			t.Errorf("%s: HTTP %d, want %d", tc.what, got, tc.want)
		}
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
}

func TestWatchersDoNotGetMCPRequests(t *testing.T) {
	art := &fakeArtifacts{events: []protocol.TurnEvent{
		{Type: protocol.EventMCPRequest, MCPCallID: "call-1", MCPMethod: "tools/call"},
		{Type: protocol.EventText, Text: "hi"},
		{Type: protocol.EventDone},
	}}
	var got []string
	emit := func(ev protocol.TurnEvent) error {
		got = append(got, ev.Type)
		return nil
	}
	want := []string{protocol.EventStarted, protocol.EventText, protocol.EventDone}
	runner := &DirectATETurnRunner{Artifacts: art}
	if err := runner.WatchTurn(context.Background(), &ThreadRecord{ActiveTurnID: "turn-1"}, protocol.AgentDescriptor{}, emit); err != nil || !slices.Equal(got, want) {
		t.Errorf("watch of a thread = %v, %v; want %v", got, err, want)
	}

	svc, err := NewService(testConfig(), NewMemoryThreadStore(), runner, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	turn := &TurnStatus{}
	turn.Grant.TurnID, turn.Grant.State, turn.Grant.Assignment.Interactive = "turn-1", "active", true
	got = nil
	if err := svc.watchTurn(context.Background(), turn, emit); err != nil || !slices.Equal(got, want) {
		t.Errorf("watch of an actor = %v, %v; want %v", got, err, want)
	}
}

func TestHTTPArtifactsClientMCP(t *testing.T) {
	var path, body string
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/stream") {
			_, _ = io.WriteString(w, `event: mcp_request
data: {"id":1,"turn_id":"turn-1","type":"mcp_request","tool_id":"abc","tool_name":"tools/call","payload":{"call_id":"abc","method":"tools/call","params":{"name":"t3_thread_list"}}}

data: {"id":2,"turn_id":"turn-1","type":"done"}

`)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		path, body = r.Method+" "+r.URL.Path, string(raw)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"factory_error":"mcp_call_not_found"}`)
	}))
	defer srv.Close()
	client, err := NewHTTPArtifactsClient(srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}

	var first protocol.TurnEvent
	if err := client.StreamTurn(context.Background(), "turn-1", 0, func(ev protocol.TurnEvent) error {
		if first.Type == "" {
			first = ev
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if first.Type != protocol.EventMCPRequest || first.MCPCallID != "abc" || first.MCPMethod != "tools/call" ||
		string(first.MCPParams) != `{"name":"t3_thread_list"}` || first.TaskID != "turn-1" {
		t.Fatalf("event = %+v", first)
	}

	resp := protocol.MCPCallResponse{Result: json.RawMessage(`{"text":"<b>&</b>"}`)}
	if err := client.RespondMCP(context.Background(), "turn-1", "abc", resp); err != nil {
		t.Fatal(err)
	}
	if path != "POST /internal/v1/turns/turn-1/mcp/responses/abc" || body != `{"result":{"text":"<b>&</b>"}}` {
		t.Fatalf("request = %s %s", path, body)
	}
	status = http.StatusNotFound
	if err := client.RespondMCP(context.Background(), "turn-1", "abc", resp); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired call: %v, want ErrNotFound", err)
	}
	if err := client.RespondMCP(context.Background(), "turn-1", "../x", resp); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("bad call ID: %v, want ErrInvalidInput", err)
	}
}
