package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

const (
	offeredT3 = `[{"type":"stdio","name":"local","command":"x"},{"type":"acp","name":"t3-code","serverId":"t3-code"}]`
	offerT3   = `{"mcpServers":` + offeredT3 + `}`
)

// mcpBridge is a bridge whose turns make MCP calls.
type mcpBridge struct {
	*hookBridge
	mu      sync.Mutex
	answers map[string]protocol.MCPCallResponse // by <thread>/<turn>/<call>
	arrived chan struct{}
}

func newMCPBridge() *mcpBridge {
	b := &mcpBridge{
		hookBridge: &hookBridge{mockBridge: newMockBridge()},
		answers:    map[string]protocol.MCPCallResponse{},
		arrived:    make(chan struct{}, 64),
	}
	for i := range b.agentsResp.Agents {
		b.agentsResp.Agents[i].T3MCP = true
	}
	return b
}

func (b *mcpBridge) RespondMCP(_ context.Context, sessionID, turnID, callID string, resp protocol.MCPCallResponse) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.answers[sessionID+"/"+turnID+"/"+callID] = resp
	b.arrived <- struct{}{}
	return nil
}

// answer returns the one response to a call ID as JSON, or "" without one.
func (b *mcpBridge) answer(callID string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	for key, resp := range b.answers {
		if strings.HasSuffix(key, "/turn-1/"+callID) {
			raw, _ := resp.Encode()
			return string(raw)
		}
	}
	return ""
}

// callsThenDone runs a turn that makes the MCP calls and ends when n responses came.
func (b *mcpBridge) callsThenDone(n int, calls ...protocol.TurnEvent) {
	b.runTurnFn = func(ctx context.Context, _ string, _ protocol.TurnRequest, onEvent func(protocol.TurnEvent) error) error {
		for _, ev := range calls {
			ev.Type, ev.TaskID = protocol.EventMCPRequest, "turn-1"
			if err := onEvent(ev); err != nil {
				return err
			}
		}
		for range n {
			select {
			case <-b.arrived:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return onEvent(protocol.TurnEvent{Type: protocol.EventDone, StopReason: protocol.StopEndTurn})
	}
}

func mcpCall(id, method, params string) protocol.TurnEvent {
	return protocol.TurnEvent{MCPCallID: id, MCPMethod: method, MCPParams: json.RawMessage(params)}
}

// t3Client answers the mcp/* requests of the server as T3 Code does.
type t3Client struct {
	*stdio
	mu    sync.Mutex
	asked []string                                       // "<method> <params>" in order
	reply func(method string, p MCPMessageParams) string // the rest of the response frame, "" for no response
}

func startT3(t *testing.T, b BridgeClient) *t3Client {
	return &t3Client{stdio: startStdio(t, b), reply: func(method string, p MCPMessageParams) string {
		switch {
		case method == MethodMCPConnect:
			return `"result":{"connectionId":"conn-1"}`
		case method == MethodMCPMessage && p.Method == "tools/list":
			return `"result":{"tools":[{"name":"t3_thread_list"}]}`
		default:
			return `"result":{}`
		}
	}}
}

func (c *t3Client) openSession(params string) string {
	c.t.Helper()
	c.call(1, MethodSessionNew, params)
	c.stdio.read(2)
	var res SessionNewResult
	if err := json.Unmarshal(c.got[0].Result, &res); err != nil {
		c.t.Fatal(err)
	}
	go c.serve()
	return res.SessionID
}

// serve reads stdout until its end and answers the requests of the server.
func (c *t3Client) serve() {
	for {
		c.stdio.mu.Lock()
		before := len(c.got)
		c.stdio.mu.Unlock()
		c.read(1)
		c.stdio.mu.Lock()
		if len(c.got) == before {
			c.stdio.mu.Unlock()
			return
		}
		m := c.got[before]
		c.stdio.mu.Unlock()
		if !strings.HasPrefix(m.Method, "mcp/") {
			continue
		}
		var p MCPMessageParams
		_ = json.Unmarshal(m.Params, &p)
		c.mu.Lock()
		c.asked = append(c.asked, m.Method+" "+string(m.Params))
		body := c.reply(m.Method, p)
		c.mu.Unlock()
		if len(m.ID) > 0 && body != "" {
			go func() { _, _ = io.WriteString(c.in, `{"jsonrpc":"2.0","id":`+string(m.ID)+`,`+body+"}\n") }()
		}
	}
}

func (c *t3Client) askedLog() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.asked)
}

func TestMCPRelayConnectsOnceAndAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newMCPBridge()
		c := startT3(t, b)
		session := c.openSession(offerT3)
		synctest.Wait()
		if asked := c.askedLog(); len(asked) != 0 {
			t.Fatalf("the server connected without a call: %q", asked)
		}

		b.callsThenDone(2,
			mcpCall("a", "tools/list", ``),
			mcpCall("b", "tools/call", `{"name":"t3_thread_list","arguments":{}}`),
			mcpCall("b", "tools/call", `{"name":"t3_thread_list","arguments":{}}`), // a repeated event
		)
		c.prompt(2, session)
		synctest.Wait()
		if got := c.stdio.reply(2); got != `{"stopReason":"end_turn"}` {
			t.Fatalf("prompt reply = %q", got)
		}
		if !b.turnCalls[0].req.T3MCP {
			t.Error("the turn request has no t3Mcp")
		}
		if got := b.answer("a"); got != `{"result":{"tools":[{"name":"t3_thread_list"}]}}` {
			t.Errorf("tools/list = %s", got)
		}
		if got := b.answer("b"); got != `{"result":{}}` {
			t.Errorf("tools/call = %s", got)
		}

		asked := c.askedLog()
		want := []string{
			`mcp/connect {"serverId":"t3-code"}`,
			`mcp/message {"connectionId":"conn-1","method":"initialize","params":{"capabilities":{},"clientInfo":{"name":"t3-ate-acp","version":"dev"},"protocolVersion":"2025-03-26"}}`,
			`mcp/message {"connectionId":"conn-1","method":"notifications/initialized"}`,
		}
		if len(asked) != 5 || !slices.Equal(asked[:3], want) {
			t.Fatalf("requests to T3 Code = %q, want the handshake %q and two calls", asked, want)
		}
		for _, call := range []string{
			`mcp/message {"connectionId":"conn-1","method":"tools/list"}`,
			`mcp/message {"connectionId":"conn-1","method":"tools/call","params":{"name":"t3_thread_list","arguments":{}}}`,
		} {
			if !slices.Contains(asked[3:], call) {
				t.Errorf("T3 Code did not get %s: %q", call, asked)
			}
		}

		// The next turn uses the same connection, and the end of stdin closes it.
		b.callsThenDone(1, mcpCall("c", "ping", `{}`))
		c.prompt(3, session)
		synctest.Wait()
		_ = c.in.Close()
		<-c.served
		synctest.Wait()
		if last := c.askedLog()[5:]; !slices.Equal(last, []string{
			`mcp/message {"connectionId":"conn-1","method":"ping","params":{}}`,
			`mcp/disconnect {"connectionId":"conn-1"}`,
		}) {
			t.Errorf("last requests = %q", last)
		}
	})
}

func TestT3MCPFollowsTheOffer(t *testing.T) {
	b := newMCPBridge()
	for _, tc := range []struct {
		name, params string
		bridge       BridgeClient
		want         bool
	}{
		{"offered", offerT3, b, true},
		{"no servers", `{}`, b, false},
		{"another server", `{"mcpServers":[{"type":"acp","name":"x","serverId":"x"}]}`, b, false},
		{"another transport", `{"mcpServers":[{"type":"http","name":"t3-code","serverId":"t3-code","url":"http://127.0.0.1/mcp"}]}`, b, false},
		{"not a list", `{"mcpServers":{"t3-code":{}}}`, b, false},
		{"a bridge without the relay", offerT3, b.hookBridge, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := startT3(t, tc.bridge)
				session := c.openSession(tc.params)
				if got := c.server.mcpRelayOf(session) != nil; got != tc.want {
					t.Errorf("relay = %v, want %v", got, tc.want)
				}
			})
		})
	}

	// A load and a resume set the offer again. T3 Code can also withdraw it.
	synctest.Test(t, func(t *testing.T) {
		c := startT3(t, newMCPBridge())
		session := c.openSession(`{}`)
		for id, tc := range []struct {
			method, servers string
			want            bool
		}{
			{MethodSessionLoad, offerT3, true},
			{MethodSessionResume, `{}`, false},
			{MethodSessionResume, offerT3, true},
			{MethodSessionLoad, `{}`, false},
		} {
			c.call(10+id, tc.method, fmt.Sprintf(`{"sessionId":%q,%s`, session, strings.TrimPrefix(strings.Replace(tc.servers, `{}`, `{"mcpServers":[]}`, 1), "{")))
			synctest.Wait()
			if got := c.server.mcpRelayOf(session) != nil; got != tc.want {
				t.Errorf("%s with %s: relay = %v, want %v", tc.method, tc.servers, got, tc.want)
			}
		}
	})
}

func TestToolPolicy(t *testing.T) {
	policy, err := newToolPolicy([]string{" t3_thread_send ", ""})
	if err != nil {
		t.Fatal(err)
	}
	type toolCase struct{ params, want string }
	cases := []toolCase{
		{`{"name":"t3_thread_send"}`, ""}, // the operator allows it
		{`{"name":"tool_call","arguments":{"name":"t3_thread_send"}}`, ""},
		{`{"name":"tool_call","arguments":{"name":"t3_thread_list","arguments":{"name":"request_secret"}}}`, ""},

		{`{"name":"pull_request_merge"}`, "refused"},
		{`{"name":"a_tool_of_next_year"}`, "refused"},
		{`{"name":"T3_Thread_List"}`, "refused"},
		{`{"name":"request_secret"}`, "refused"},
		{`{"name":"Device_Open"}`, "refused"},
		{`{"name":"tool_call","arguments":{"name":"pull_request_merge"}}`, "refused"},
		{`{"name":"tool_call","arguments":{"name":"request_secret","arguments":{}}}`, "refused"},
		{`{"name":"tool_call","arguments":{"name":"tool_call","arguments":{"name":"request_secret"}}}`, "refused"},
		{`{"name":"Tool_Call","arguments":{"name":"t3_thread_list"}}`, "refused"},
		{`{"name":"t3_thread_list","name":"request_secret"}`, "refused"},

		// T3 Code trims a name and reads exact keys, so these must not pass as other names.
		{`{"name":" t3_thread_list "}`, "invalid"},
		{`{"name":"tool_call","arguments":{"name":" t3_thread_list"}}`, "invalid"},
		{`{"name":"tool_call","arguments":{"name":"t3_thread_list\ufeff"}}`, "invalid"},
		{`{"name":"request_secret","NAME":"t3_thread_list"}`, "refused"},
		{`{"name":"tool_call","arguments":{"name":"request_secret","Name":"t3_thread_list"}}`, "refused"},
		{`{"name":"tool_call"}`, "invalid"},
		{`{"name":"tool_call","arguments":{}}`, "invalid"},
		{`{"name":"tool_call","arguments":{"name":""}}`, "invalid"},
		{`{"name":"tool_call","arguments":{"name":7}}`, "invalid"},
		{`{"name":"tool_call","arguments":"{\"name\":\"t3_thread_list\"}"}`, "invalid"},
		{`{"name":["t3_thread_list"]}`, "invalid"},
		{`{"name":""}`, "invalid"},
		{`{}`, "invalid"},
		{`[]`, "invalid"},
		{`null`, "invalid"},
		{``, "invalid"},
	}
	for _, name := range defaultAllowedTools {
		if name != mcpToolProxy {
			cases = append(cases, toolCase{`{"name":"` + name + `"}`, ""}, toolCase{`{"name":"tool_call","arguments":{"name":"` + name + `"}}`, ""})
		}
	}
	for _, tc := range cases {
		err := policy.check(json.RawMessage(tc.params))
		got := ""
		var refused toolRefusedError
		var invalid *RPCError
		switch {
		case errors.As(err, &refused):
			got = "refused"
		case errors.As(err, &invalid):
			got = "invalid"
		case err != nil:
			got = err.Error()
		}
		if got != tc.want {
			t.Errorf("check(%s) = %q, want %q", tc.params, got, tc.want)
		}
	}

	got, err := policy.filter(json.RawMessage(`{"nextCursor":"n","tools":[
		{"name":"t3_thread_list","description":"<b>"},{"name":"request_secret"},{"name":"device_open"},{"name":"t3_thread_send"},
		{"name":"pull_request_merge"},{"name":" t3_thread_list"},{"name":"T3_THREAD_LIST"},{"title":"no name"},{"name":"tool_call"}]}`))
	if want := `{"nextCursor":"n","tools":[{"name":"t3_thread_list","description":"<b>"},{"name":"t3_thread_send"},{"name":"tool_call"}]}`; err != nil || string(got) != want {
		t.Errorf("filter = %s, %v; want %s", got, err, want)
	}
	for _, bad := range []string{`{}`, `[]`, `null`, `{"tools":{}}`} {
		if got, err := policy.filter(json.RawMessage(bad)); err == nil && string(got) != `{"tools":[]}` {
			t.Errorf("filter(%s) = %s, want an error or no tools", bad, got)
		}
	}
}

func TestOperatorCannotAllowHardDeniedTools(t *testing.T) {
	for _, name := range []string{"request_secret", "t3_mcp_server_update", "t3_environment_link", "device_open", "DEVICE_LIST", "two names", "*"} {
		if _, err := NewServer(ServerConfig{Bridge: newMockBridge(), In: strings.NewReader(""), Out: io.Discard, T3MCPAllowedTools: []string{name}}); err == nil {
			t.Errorf("the server allows %q", name)
		}
	}
	// The policy refuses them too, whatever its list says.
	policy := toolPolicy{"request_secret": true}
	if err := policy.check(json.RawMessage(`{"name":"request_secret"}`)); err == nil {
		t.Error("a listed request_secret passes")
	}
}

func TestDeniedToolsStayOffT3Code(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newMCPBridge()
		c := startT3(t, b)
		answer := c.reply
		c.reply = func(method string, p MCPMessageParams) string {
			if p.Method == "tools/list" {
				return `"result":{"tools":[{"name":"request_secret"},{"name":"t3_thread_list"},{"name":"device_open"}]}`
			}
			return answer(method, p)
		}
		session := c.openSession(offerT3)
		b.callsThenDone(6,
			mcpCall("method", "Tools/Call", `{"name":"request_secret"}`),
			mcpCall("list", "tools/list", `{}`),
			mcpCall("direct", "tools/call", `{"name":"request_secret","arguments":{"label":"x"}}`),
			mcpCall("proxy", "tools/call", `{"name":"tool_call","arguments":{"name":"device_open","arguments":{}}}`),
			mcpCall("unknown", "tools/call", `{"name":"pull_request_merge","arguments":{}}`),
			mcpCall("broken", "tools/call", `{"arguments":{}}`),
		)
		c.prompt(2, session)
		synctest.Wait()
		if got := b.answer("list"); got != `{"result":{"tools":[{"name":"t3_thread_list"}]}}` {
			t.Errorf("tools/list = %s", got)
		}
		for id, tool := range map[string]string{"direct": "request_secret", "proxy": "device_open", "unknown": "pull_request_merge"} {
			if got := b.answer(id); !strings.Contains(got, `"isError":true`) || !strings.Contains(got, tool) {
				t.Errorf("%s = %s, want a refusal that names %s", id, got, tool)
			}
		}
		if got := b.answer("broken"); !strings.Contains(got, `"code":-32602`) {
			t.Errorf("broken = %s, want -32602", got)
		}
		if got := b.answer("method"); !strings.Contains(got, `"code":-32601`) {
			t.Errorf("method = %s, want -32601", got)
		}

		b.callsThenDone(4,
			mcpCall("reslist", "resources/list", `{}`),
			mcpCall("resread", "resources/read", `{"uri":"file:///etc/hosts"}`),
			mcpCall("promptlist", "prompts/list", `{}`),
			mcpCall("promptget", "prompts/get", `{"name":"x"}`),
		)
		c.prompt(3, session)
		synctest.Wait()
		for _, id := range []string{"reslist", "resread", "promptlist", "promptget"} {
			if got := b.answer(id); !strings.Contains(got, `"code":-32601`) {
				t.Errorf("%s = %s, want -32601", id, got)
			}
		}
		for _, asked := range c.askedLog() {
			lower := strings.ToLower(asked)
			if strings.Contains(lower, "tools/call") || strings.Contains(lower, "resources/") || strings.Contains(lower, "prompts/") {
				t.Errorf("T3 Code got a denied call: %s", asked)
			}
		}
	})
}

func TestMCPRelayErrors(t *testing.T) {
	for _, tc := range []struct {
		name, failure string
		connects      int
		calls         int
		disconnects   int
		want          string
	}{
		{"lost connection", `Unknown MCP-over-ACP connection \"conn-1\".`, 2, 2, 0, `{"result":{"ok":true}}`},
		{"lost session", `T3 Code MCP endpoint responded with HTTP 404.`, 2, 2, 1, `{"result":{"ok":true}}`},
		// The call may have run, so it does not run again.
		{"broken endpoint", `T3 Code MCP endpoint responded with HTTP 502.`, 1, 1, 1, `{"error":{"code":-32603,"message":"T3 Code MCP endpoint responded with HTTP 502."}}`},
		{"tool error", `no such thread`, 1, 1, 0, `{"error":{"code":-32603,"message":"no such thread"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newMCPBridge()
				c := startT3(t, b)
				connects, calls, disconnects := 0, 0, 0
				c.reply = func(method string, p MCPMessageParams) string {
					switch {
					case method == MethodMCPConnect:
						connects++
						return fmt.Sprintf(`"result":{"connectionId":"conn-%d"}`, connects)
					case method == MethodMCPDisconnect:
						disconnects++
					case p.Method == "tools/call":
						if calls++; calls == 1 {
							return `"error":{"code":-32603,"message":"` + tc.failure + `"}`
						}
						return `"result":{"ok":true}`
					}
					return `"result":{}`
				}
				session := c.openSession(offerT3)
				b.callsThenDone(1, mcpCall("a", "tools/call", `{"name":"t3_thread_read"}`))
				c.prompt(2, session)
				synctest.Wait()
				if got := b.answer("a"); got != tc.want {
					t.Errorf("answer = %s, want %s", got, tc.want)
				}
				c.mu.Lock()
				defer c.mu.Unlock()
				if connects != tc.connects || calls != tc.calls || disconnects != tc.disconnects {
					t.Errorf("connects, calls, disconnects = %d, %d, %d; want %d, %d, %d", connects, calls, disconnects, tc.connects, tc.calls, tc.disconnects)
				}
			})
		})
	}
}

func TestLargeMCPResultBecomesAnError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newMCPBridge()
		c := startT3(t, b)
		answer := c.reply
		c.reply = func(method string, p MCPMessageParams) string {
			if p.Method == "tools/call" {
				return `"result":"` + strings.Repeat("a", protocol.MaxMCPResponseBytes) + `"`
			}
			return answer(method, p)
		}
		session := c.openSession(offerT3)
		b.callsThenDone(1, mcpCall("a", "tools/call", `{"name":"t3_thread_read"}`))
		c.prompt(2, session)
		synctest.Wait()
		if got := b.answer("a"); !strings.Contains(got, `"code":-32000`) || !strings.Contains(got, "limit") {
			t.Errorf("answer = %.200s, want an error with the limit", got)
		}
	})
}

// T3 Code never answers here. The events of the turn, a cancel and the exit must not wait for it.
func TestSilentClientHoldsNoTurn(t *testing.T) {
	for _, end := range []string{"done", "cancel", "eof"} {
		t.Run(end, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newMCPBridge()
				c := startT3(t, b)
				c.reply = func(string, MCPMessageParams) string { return "" }
				session := c.openSession(offerT3)
				var calls []protocol.TurnEvent
				for i := range 3 * maxMCPCalls {
					calls = append(calls, mcpCall(fmt.Sprintf("c%d", i), "tools/list", `{}`))
				}
				responses := 0 // the turn ends with calls in flight
				if end != "done" {
					responses = len(calls) // more than the refused calls get
				}
				b.callsThenDone(responses, calls...)
				start := time.Now()
				c.prompt(2, session)
				synctest.Wait()
				want := cancelled
				switch end {
				case "done":
					want = `{"stopReason":"end_turn"}`
				case "cancel":
					c.cancel(session)
				case "eof":
					_ = c.in.Close()
					<-c.served
				}
				synctest.Wait()
				if got := c.stdio.reply(2); got != want {
					t.Errorf("prompt reply = %q, want %q", got, want)
				}
				if took := time.Since(start); took > 0 {
					t.Errorf("the end of the turn waited %s", took)
				}
			})
		})
	}
}

// T3 Code holds the first calls here. The relay refuses the next ones at once, bounds those too, and
// takes calls again after a response.
func TestMCPCallsOfATurnAreBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newMCPBridge()
		c := startT3(t, b)
		var held []string
		c.reply = func(method string, p MCPMessageParams) string {
			switch {
			case method == MethodMCPConnect:
				return `"result":{"connectionId":"conn-1"}`
			case p.Method == "tools/call":
				held = append(held, string(p.Params))
				return ""
			default:
				return `"result":{}`
			}
		}
		session := c.openSession(offerT3)
		const call = `{"name":"t3_thread_list"}`
		next, finish := make(chan struct{}), make(chan struct{})
		b.runTurnFn = func(ctx context.Context, _ string, _ protocol.TurnRequest, onEvent func(protocol.TurnEvent) error) error {
			send := func(id string) error {
				ev := mcpCall(id, "tools/call", call)
				ev.Type, ev.TaskID = protocol.EventMCPRequest, "turn-1"
				return onEvent(ev)
			}
			for i := range maxMCPCalls {
				if err := send(fmt.Sprintf("held%d", i)); err != nil {
					return err
				}
			}
			for i := range maxMCPCalls {
				if err := send(fmt.Sprintf("extra%d", i)); err != nil {
					return err
				}
			}
			<-next
			if err := send("later"); err != nil {
				return err
			}
			<-finish
			return onEvent(protocol.TurnEvent{Type: protocol.EventDone, StopReason: protocol.StopEndTurn})
		}
		c.prompt(2, session)
		synctest.Wait()
		c.mu.Lock()
		if len(held) != maxMCPCalls {
			t.Errorf("calls in flight = %d, want %d", len(held), maxMCPCalls)
		}
		c.mu.Unlock()
		for i := range maxMCPCalls {
			if got := b.answer(fmt.Sprintf("extra%d", i)); !strings.Contains(got, `"code":-32000`) || !strings.Contains(got, "too many calls") {
				t.Errorf("extra%d = %q, want a refusal", i, got)
			}
		}

		// The deadline ends the calls that T3 Code holds.
		time.Sleep(mcpCallLimit)
		synctest.Wait()
		close(next)
		synctest.Wait()
		c.mu.Lock()
		if len(held) != maxMCPCalls+1 {
			t.Errorf("T3 Code got %d calls, want one more than %d", len(held), maxMCPCalls)
		}
		c.mu.Unlock()
		close(finish)
	})
}

// stuckBridge holds each response until the test takes one from the channel.
type stuckBridge struct {
	*mcpBridge
	take chan struct{}
}

func (b stuckBridge) RespondMCP(context.Context, string, string, string, protocol.MCPCallResponse) error {
	<-b.take
	return nil
}

// A bridge that does not deliver the responses gets a bounded number of goroutines.
func TestUndeliveredMCPAnswersAreBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := stuckBridge{newMCPBridge(), make(chan struct{})}
		c := startT3(t, b)
		session := c.openSession(offerT3)
		turn := c.server.newMCPTurn(t.Context(), session, "thread")
		for i := range 4 * maxMCPAnswers {
			ev := mcpCall(fmt.Sprintf("c%d", i), "nothing", `{}`)
			ev.TaskID = "turn-1"
			turn.start(ev)
		}
		synctest.Wait()
		if got := len(turn.answers); got != maxMCPAnswers {
			t.Errorf("calls with no delivered response = %d, want %d", got, maxMCPAnswers)
		}
		for range maxMCPAnswers {
			b.take <- struct{}{}
		}
		synctest.Wait()
		if got := len(turn.answers) + len(turn.slots); got != 0 {
			t.Errorf("%d places stay taken", got)
		}
		turn.stop()
	})
}

// A call whose context has ended must not reach T3 Code.
func TestCancelledCallIsNotSent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := startT3(t, newMCPBridge())
		session := c.openSession(offerT3)
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := c.server.callClient(ctx, MethodMCPConnect, MCPConnectParams{ServerID: t3MCPServerID}); !errors.Is(err, context.Canceled) {
			t.Errorf("callClient = %v, want context.Canceled", err)
		}
		if resp := c.server.mcpRelayOf(session).call(ctx, "tools/list", nil); resp.Error == nil {
			t.Errorf("call = %+v, want an error", resp)
		}
		synctest.Wait()
		if asked := c.askedLog(); len(asked) != 0 {
			t.Errorf("T3 Code got %q", asked)
		}
	})
}

// T3 Code offers its tools and takes them back, before and after the connect ends.
func TestWithdrawnOfferDisconnects(t *testing.T) {
	const disconnect = `mcp/disconnect {"connectionId":"conn-1"}`
	for _, method := range []string{MethodSessionLoad, MethodSessionResume} {
		for _, connecting := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, connecting %v", method, connecting), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b := newMCPBridge()
					c := startT3(t, b)
					answer := c.reply
					c.reply = func(m string, p MCPMessageParams) string {
						if connecting && m == MethodMCPConnect {
							time.Sleep(time.Second)
						}
						return answer(m, p)
					}
					session := c.openSession(offerT3)
					relay := c.server.mcpRelayOf(session)
					called := make(chan protocol.MCPCallResponse, 2)
					go func() { called <- relay.call(t.Context(), "tools/list", nil) }()
					synctest.Wait()

					withdraw := func(id int) {
						c.call(id, method, fmt.Sprintf(`{"sessionId":%q,"mcpServers":[]}`, session))
					}
					withdraw(10)
					time.Sleep(2 * time.Second)
					synctest.Wait()
					if resp := <-called; (resp.Error != nil) != connecting {
						t.Errorf("the first call = %+v", resp)
					}
					if c.server.mcpRelayOf(session) != nil {
						t.Error("the session still has a relay")
					}
					if resp := relay.call(t.Context(), "tools/list", nil); resp.Error == nil {
						t.Error("a call after the withdrawal connected again")
					}
					withdraw(11)
					synctest.Wait()
					disconnects := 0
					for _, asked := range c.askedLog() {
						if asked == disconnect {
							disconnects++
						}
					}
					if disconnects != 1 {
						t.Errorf("disconnects = %d, want 1: %q", disconnects, c.askedLog())
					}
				})
			})
		}
	}
}

// An older bridge refuses a turn request with a field that it does not know.
func TestT3MCPNeedsTheAgentFlag(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(*mcpBridge)
		want    bool
	}{
		{"the bridge offers it", func(*mcpBridge) {}, true},
		{"an older bridge", func(b *mcpBridge) {
			for i := range b.agentsResp.Agents {
				b.agentsResp.Agents[i].T3MCP = false
			}
		}, false},
		{"only another agent", func(b *mcpBridge) { b.agentsResp.Agents[0].T3MCP = false }, false},
		{"no agents", func(b *mcpBridge) {
			b.agents = func(context.Context) error { return errors.New("no agents") }
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newMCPBridge()
				c := startT3(t, b)
				session := c.openSession(offerT3)
				synctest.Wait()
				tc.prepare(b) // a rollback after the session started
				b.callsThenDone(0)
				c.prompt(2, session)
				synctest.Wait()
				if got := c.stdio.reply(2); got != `{"stopReason":"end_turn"}` {
					t.Fatalf("prompt reply = %q", got)
				}
				raw, err := json.Marshal(b.turnCalls[0].req)
				if err != nil {
					t.Fatal(err)
				}
				if got := strings.Contains(string(raw), "t3Mcp"); got != tc.want {
					t.Errorf("turn request = %s, want t3Mcp: %v", raw, tc.want)
				}
			})
		})
	}
}

func TestWatchRunsNoMCPCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newMCPBridge()
		c := startT3(t, b)
		session := c.openSession(offerT3)
		b.callsThenDone(0, mcpCall("a", "tools/list", `{}`))
		turn := &activeTurnState{cancel: func() {}}
		c.server.streamTurnEvents(t.Context(), session, "thread", turn, true, func(SessionPromptResult) {}, func(err error) { t.Error(err) }, func(onEvent func(protocol.TurnEvent) error) error {
			return b.runTurnFn(t.Context(), "", protocol.TurnRequest{}, onEvent)
		})
		synctest.Wait()
		if asked := c.askedLog(); len(asked) != 0 {
			t.Errorf("a watch asked T3 Code: %q", asked)
		}
	})
}
