package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// hookBridge is a mockBridge whose calls a test can slow down or fail.
type hookBridge struct {
	*mockBridge
	agents       func(context.Context) error
	listThreads  func(context.Context) error
	createThread func(context.Context) error
	getThread    func(context.Context) error
	getHistory   func(context.Context) error
	cancelTurn   func(context.Context) error
	deleteThread error
	getActor     error
}

func (b *hookBridge) Agents(ctx context.Context) (*protocol.AgentsResponse, error) {
	if b.agents != nil {
		if err := b.agents(ctx); err != nil {
			return nil, err
		}
	}
	return b.mockBridge.Agents(ctx)
}

func (b *hookBridge) ListThreads(ctx context.Context, agent string) (*protocol.ThreadsResponse, error) {
	if b.listThreads != nil {
		if err := b.listThreads(ctx); err != nil {
			return nil, err
		}
	}
	return b.mockBridge.ListThreads(ctx, agent)
}

func (b *hookBridge) CreateThread(ctx context.Context, req protocol.CreateThreadRequest) (*protocol.ThreadDetail, error) {
	d, err := b.mockBridge.CreateThread(ctx, req)
	if b.createThread != nil {
		if hookErr := b.createThread(ctx); hookErr != nil {
			return nil, hookErr
		}
	}
	return d, err
}

func (b *hookBridge) GetThread(ctx context.Context, id string) (*protocol.ThreadDetail, error) {
	if b.getThread != nil {
		if err := b.getThread(ctx); err != nil {
			return nil, err
		}
	}
	return b.mockBridge.GetThread(ctx, id)
}

func (b *hookBridge) GetHistory(ctx context.Context, id string) (*protocol.HistoryResponse, error) {
	if b.getHistory != nil {
		if err := b.getHistory(ctx); err != nil {
			return nil, err
		}
	}
	return b.mockBridge.GetHistory(ctx, id)
}

func (b *hookBridge) CancelTurn(ctx context.Context, id, task string) (*protocol.ActionResponse, error) {
	resp, err := b.mockBridge.CancelTurn(ctx, id, task)
	if b.cancelTurn != nil {
		if hookErr := b.cancelTurn(ctx); hookErr != nil {
			return nil, hookErr
		}
	}
	return resp, err
}

func (b *hookBridge) DeleteThread(ctx context.Context, id string, force bool) (*protocol.ActionResponse, error) {
	if b.deleteThread != nil {
		return nil, b.deleteThread
	}
	return b.mockBridge.DeleteThread(ctx, id, force)
}

func (b *hookBridge) GetActor(ctx context.Context, atespace, name string) (*protocol.ActorDetailResponse, error) {
	if b.getActor != nil {
		return nil, b.getActor
	}
	return b.mockBridge.GetActor(ctx, atespace, name)
}

func untilCancelled(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

// play is a turn that sends events like the HTTP client does. The stream then ends as after says.
func play(after func(context.Context) error, events ...protocol.TurnEvent) func(context.Context, string, protocol.TurnRequest, func(protocol.TurnEvent) error) error {
	return func(ctx context.Context, _ string, _ protocol.TurnRequest, onEvent func(protocol.TurnEvent) error) error {
		for _, ev := range events {
			if err := onEvent(ev); err != nil {
				return err
			}
		}
		if after == nil {
			return nil
		}
		return after(ctx)
	}
}

func (h *testHarness) newSession() string {
	h.t.Helper()
	h.sendRequest(1, MethodSessionNew, map[string]any{})
	resp, _ := h.readUntilResponse("1")
	var res SessionNewResult
	if err := json.Unmarshal(resp.Result, &res); err != nil {
		h.t.Fatal(err)
	}
	_ = h.readMessage() // available_commands_update
	return res.SessionID
}

func (h *testHarness) prompt(id int, session, text string) {
	h.t.Helper()
	h.sendRequest(id, MethodSessionPrompt, map[string]any{
		"sessionId": session, "prompt": []map[string]any{{"type": "text", "text": text}},
	})
}

// outcome waits for the response to a prompt. It returns the stop reason or the error message.
func (h *testHarness) outcome(id int) (string, []rawEnvelope) {
	h.t.Helper()
	resp, updates := h.readUntilResponse(fmt.Sprint(id))
	if resp.Error != nil {
		return "error: " + resp.Error.Message, updates
	}
	var res SessionPromptResult
	if err := json.Unmarshal(resp.Result, &res); err != nil {
		h.t.Fatal(err)
	}
	return res.StopReason, updates
}

func TestStopNamesItsOwnTurn(t *testing.T) {
	const message = "the message ID"
	started := protocol.TurnEvent{Type: protocol.EventStarted, TaskID: "turn-2"}
	older := protocol.TurnEvent{Type: protocol.EventPhase, TaskID: "turn-1", Phase: "cancelling_active_turn"}
	for _, tc := range []struct {
		name, text string
		events     []protocol.TurnEvent
		want       []string
	}{
		{"before the first event", "go", nil, []string{message}},
		{"after the turn started", "go", []protocol.TurnEvent{started}, []string{"turn-2"}},
		{"after a start without an ID", "go", []protocol.TurnEvent{{Type: protocol.EventStarted}}, []string{message}},
		{"while the bridge stops an older turn", "/ate-steer go", []protocol.TurnEvent{older}, []string{message}},
		{"after an event of an older turn", "/ate-steer go", []protocol.TurnEvent{started, older}, []string{"turn-2"}},
		{"in a watch", "/ate-watch", []protocol.TurnEvent{started}, nil},
		{"in a command", "/ate-status", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := &hookBridge{mockBridge: newMockBridge()}
				h := startTestHarness(t, b, "")
				session := h.newSession()
				h.prompt(2, session, "bind a thread")
				h.outcome(2)

				b.getThread = untilCancelled
				b.runTurnFn = play(untilCancelled, tc.events...)
				b.watchThreadFn = func(ctx context.Context, id string, onEvent func(protocol.TurnEvent) error) error {
					return b.runTurnFn(ctx, id, protocol.TurnRequest{}, onEvent)
				}
				h.prompt(3, session, tc.text)
				synctest.Wait()
				h.sendNotification(MethodSessionCancel, map[string]any{"sessionId": session})
				h.sendNotification(MethodSessionCancel, map[string]any{"sessionId": session})
				if got, _ := h.outcome(3); got != protocol.StopCancelled {
					t.Errorf("outcome = %q", got)
				}
				var got []string
				for _, c := range b.cancelCalls {
					if c.taskID == b.turnCalls[len(b.turnCalls)-1].req.MessageID {
						c.taskID = message
					}
					got = append(got, c.taskID)
				}
				if !slices.Equal(got, tc.want) {
					t.Errorf("the bridge got cancels for %q, want %q", got, tc.want)
				}
				if h.errBuf.Len() != 0 {
					t.Errorf("stderr: %s", h.errBuf.String())
				}
			})
		})
	}
}

// The stop comes between the end of the turn and the response to its prompt.
func TestStopOfAnEndedTurnStaysLocal(t *testing.T) {
	b := newMockBridge()
	s, err := NewServer(ServerConfig{Bridge: b, In: strings.NewReader(""), Out: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	turn := &activeTurnState{cancel: func() {}}
	turn.begin("ksess-1", "message")
	turn.end()
	s.cancelTurn(t.Context(), turn)
	s.wg.Wait()
	if len(b.cancelCalls) != 0 {
		t.Errorf("the bridge got cancels: %+v", b.cancelCalls)
	}
}

// T3 Code sends the next message when it gets the response to a stopped prompt. It reports a failed
// stop when that takes 10 s.
func TestStoppedPromptWaitsForTheBridge(t *testing.T) {
	for name, tc := range map[string]struct {
		answer time.Duration
		err    error
		want   time.Duration
	}{
		"slow answer": {3 * time.Second, nil, 3 * time.Second},
		"refused":     {time.Second, errors.New("bridge: refused"), time.Second},
		"no answer":   {time.Hour, nil, 8 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := &hookBridge{mockBridge: newMockBridge()}
				b.runTurnFn = func(ctx context.Context, _ string, _ protocol.TurnRequest, onEvent func(protocol.TurnEvent) error) error {
					<-ctx.Done() // the turn ends before the bridge sees the cancel
					return onEvent(protocol.TurnEvent{Type: protocol.EventDone, StopReason: protocol.StopEndTurn})
				}
				b.cancelTurn = func(ctx context.Context) error {
					select {
					case <-time.After(tc.answer):
						return tc.err
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				h := startTestHarness(t, b, "")
				session := h.newSession()
				h.prompt(2, session, "one")
				synctest.Wait()
				start := time.Now()
				h.sendNotification(MethodSessionCancel, map[string]any{"sessionId": session})
				synctest.Wait()
				h.prompt(3, session, "too early")
				if got, _ := h.outcome(3); !strings.Contains(got, "active turn") {
					t.Errorf("a prompt before the bridge answered the cancel: %q", got)
				}
				if got, _ := h.outcome(2); got != protocol.StopCancelled {
					t.Errorf("outcome = %q", got)
				}
				if took := time.Since(start); took != tc.want {
					t.Errorf("the response came after %s, want %s", took, tc.want)
				}
				if tc.err != nil && !strings.Contains(h.errBuf.String(), "cancel turn ksess-1") {
					t.Errorf("stderr does not report the refused cancel: %q", h.errBuf.String())
				}
			})
		})
	}
}

func TestPromptOutcome(t *testing.T) {
	done := func(reason, msg string) []protocol.TurnEvent {
		return []protocol.TurnEvent{{Type: protocol.EventDone, StopReason: reason, Error: msg}}
	}
	cleanUp := func(context.Context) error { time.Sleep(15 * time.Second); return nil }
	broken := func(context.Context) error { return errors.New("connection reset") }
	silent := func(context.Context) error { return errStreamSilent }
	for _, tc := range []struct {
		name   string
		events []protocol.TurnEvent
		after  func(context.Context) error
		want   string
	}{
		{"done, then the bridge cleans up", done("end_turn", ""), cleanUp, "end_turn"},
		{"done, then the stream breaks", done("end_turn", ""), broken, "end_turn"},
		{"done without a reason", done("", ""), cleanUp, "end_turn"},
		{"a reason that ACP has", done("max_tokens", ""), cleanUp, "max_tokens"},
		{"a reason that ACP does not have", done("stop_sequence", ""), cleanUp, "end_turn"},
		{"cancelled by the bridge", done("cancelled", ""), cleanUp, "cancelled"},
		{"failed with a message", done("error", "no worker"), cleanUp, "error: no worker"},
		{"failed without a message", done("error", ""), cleanUp, "error: the agent reported an error"},
		{"no done event", nil, broken, "error: turn failed: connection reset"},
		{"stream ends without a done event", nil, nil, "error: turn stream ended unexpectedly before completion"},
		{"silent connection", nil, silent, "error: turn failed: the bridge sent nothing for 45s"},
	} {
		for _, text := range []string{"go", "/ate-watch"} {
			t.Run(tc.name+": "+text, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b := &hookBridge{mockBridge: newMockBridge(), cancelTurn: context.Context.Err}
					h := startTestHarness(t, b, "")
					session := h.newSession()
					h.prompt(2, session, "bind a thread")
					h.outcome(2)

					open := protocol.TurnEvent{Type: protocol.EventToolCall, ToolCallID: "a"}
					b.runTurnFn = play(tc.after, append([]protocol.TurnEvent{open}, tc.events...)...)
					b.watchThreadFn = func(ctx context.Context, id string, onEvent func(protocol.TurnEvent) error) error {
						return b.runTurnFn(ctx, id, protocol.TurnRequest{}, onEvent)
					}
					start := time.Now()
					h.prompt(3, session, text)
					got, updates := h.outcome(3)
					if got != tc.want {
						t.Errorf("outcome = %q, want %q", got, tc.want)
					}
					settled := "update a completed"
					if got == "cancelled" || strings.HasPrefix(got, "error: ") {
						settled = "update a failed"
					}
					if tools := toolUpdates(t, updates); !slices.Equal(tools, []string{"open a in_progress", settled}) {
						t.Errorf("tools = %q, want the open one to end with %q", tools, settled)
					}
					if took := time.Since(start); took != 0 {
						t.Errorf("the response came %s after the last event", took)
					}
					cancels := 0
					if tc.name == "silent connection" && text == "go" {
						cancels = 1 // the bridge may not see that the connection is gone
					}
					if n := len(b.cancelCalls); n != cancels || h.errBuf.Len() != 0 {
						t.Errorf("the bridge got %d cancels, want %d. stderr: %s", n, cancels, h.errBuf.String())
					}
				})
			})
		}
	}
}

// T3 Code sends the next message as soon as it reads a response.
func TestSessionIsFreeWhenAResponseLeaves(t *testing.T) {
	for name, done := range map[string]protocol.TurnEvent{
		"result": {Type: protocol.EventDone},
		"error":  {Type: protocol.EventDone, Error: "no worker"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newMockBridge()
			turns, finish := make(chan context.Context), make(chan struct{})
			b.runTurnFn = func(ctx context.Context, _ string, _ protocol.TurnRequest, onEvent func(protocol.TurnEvent) error) error {
				turns <- ctx
				<-finish
				return onEvent(done)
			}
			c := startStdio(t, b)
			c.prompt(2, c.open())
			turn := <-turns
			c.server.mu.Lock() // so the session stays busy
			close(finish)
			<-turn.Done()
			c.server.outbox.mu.Lock()
			for _, frame := range c.server.outbox.frames {
				if strings.Contains(string(frame), `"id":2`) {
					t.Errorf("the session is busy when this leaves: %s", frame)
				}
			}
			c.server.outbox.mu.Unlock()
			c.server.mu.Unlock()
			c.read(1)
			if c.reply(2) == "" {
				t.Error("the prompt got no response")
			}
		})
	}
}

var uuidSuffix = regexp.MustCompile(`-[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// toolUpdates lists the tool updates as "open ID status" and "update ID status". A random suffix of
// an ID becomes "-new".
func toolUpdates(t *testing.T, updates []rawEnvelope) []string {
	t.Helper()
	var out []string
	for _, env := range updates {
		_, u := decodeUpdate(t, env)
		kind, ok := map[any]string{UpdateToolCall: "open", UpdateToolCallUpdate: "update"}[u["sessionUpdate"]]
		if ok {
			id, _ := u["toolCallId"].(string)
			out = append(out, fmt.Sprintf("%s %s %s", kind, uuidSuffix.ReplaceAllString(id, "-new"), u["status"]))
		}
	}
	return out
}

func TestToolCallsSettleOnce(t *testing.T) {
	call := func(id, name string) protocol.TurnEvent {
		return protocol.TurnEvent{Type: protocol.EventToolCall, ToolCallID: id, ToolName: name}
	}
	result := func(id, name, status string) protocol.TurnEvent {
		return protocol.TurnEvent{Type: protocol.EventToolResult, ToolCallID: id, ToolName: name, ToolStatus: status}
	}
	for _, tc := range []struct {
		name   string
		events []protocol.TurnEvent
		want   []string
	}{
		{
			"results without an ID settle the oldest call of their tool",
			[]protocol.TurnEvent{call("", "Read"), call("", "Bash"), call("", "Bash"), result("", "Bash", "failed"), result("", "", "")},
			[]string{"open tc-1 in_progress", "open tc-2 in_progress", "open tc-3 in_progress", "update tc-2 failed", "update tc-1 completed", "update tc-3 completed"},
		},
		{
			"a result without an ID and without an open call has no target",
			[]protocol.TurnEvent{result("", "Bash", ""), call("a", "Read"), result("", "Bash", "")},
			[]string{"open a in_progress", "update a completed"},
		},
		{
			"parallel calls settle by ID",
			[]protocol.TurnEvent{call("a", "Bash"), call("b", "Bash"), call("a", "Bash"), result("b", "", "failed")},
			[]string{"open a in_progress", "open b in_progress", "open a in_progress", "update b failed", "update a completed"},
		},
		{
			"a second result of a settled call is dropped",
			[]protocol.TurnEvent{call("a", "Bash"), result("a", "", "failed"), result("a", "", "completed")},
			[]string{"open a in_progress", "update a failed"},
		},
		{
			"a reopened call settles again, once",
			[]protocol.TurnEvent{call("a", "Bash"), result("a", "", ""), call("a", "Bash")},
			[]string{"open a in_progress", "update a completed", "open a in_progress", "update a completed"},
		},
		{
			"a result without a call is shown",
			[]protocol.TurnEvent{result("a", "", ""), result("b", "", "in_progress")},
			[]string{"update a completed", "update b in_progress", "update b completed"},
		},
		{
			"statuses outside ACP",
			[]protocol.TurnEvent{
				{Type: protocol.EventToolCall, ToolCallID: "a", ToolStatus: "queued"},
				result("a", "", "error"),
				{Type: protocol.EventToolCall, ToolCallID: "b", ToolStatus: "completed"},
			},
			[]string{"open a in_progress", "update a failed", "open b completed"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newMockBridge()
				b.runTurnFn = play(nil, append(tc.events, protocol.TurnEvent{Type: protocol.EventDone})...)
				h := startTestHarness(t, b, "")
				session := h.newSession()
				h.prompt(2, session, "go")
				_, updates := h.outcome(2)
				if got := toolUpdates(t, updates); !slices.Equal(got, tc.want) {
					t.Errorf("got  %q\nwant %q", got, tc.want)
				}
			})
		})
	}
}

// T3 Code keys tool calls by session and ID, and codex counts from item_0 in each turn.
func TestToolCallIDsAreUniqueInSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newMockBridge()
		b.runTurnFn = play(nil,
			protocol.TurnEvent{Type: protocol.EventToolCall, ToolCallID: "item_0"},
			protocol.TurnEvent{Type: protocol.EventToolResult, ToolCallID: "item_0", ToolStatus: "failed"},
			protocol.TurnEvent{Type: protocol.EventToolCall},
			protocol.TurnEvent{Type: protocol.EventDone})
		h := startTestHarness(t, b, "")
		session := h.newSession()
		prompt := func(id int, session string, want ...string) {
			t.Helper()
			h.prompt(id, session, "go")
			_, updates := h.outcome(id)
			if got := toolUpdates(t, updates); !slices.Equal(got, want) {
				t.Errorf("prompt %d: got  %q\nwant %q", id, got, want)
			}
		}
		prompt(2, session, "open item_0 in_progress", "update item_0 failed", "open tc-2 in_progress", "update tc-2 completed")
		prompt(3, session, "open item_0-new in_progress", "update item_0-new failed", "open tc-3 in_progress", "update tc-3 completed")

		// An earlier process may have used any ID in a session that the client loads.
		h.sendRequest(4, MethodSessionResume, map[string]any{"sessionId": "ksess-1", "cwd": ""})
		h.readUntilResponse("4")
		_ = h.readMessage() // available_commands_update
		prompt(5, "ksess-1", "open item_0-new in_progress", "update item_0-new failed", "open tc-1-new in_progress", "update tc-1-new completed")
	})
}

func TestLostThreadUnbinds(t *testing.T) {
	notFound := &BridgeError{StatusCode: http.StatusNotFound, Code: "not_found", Message: "bridge: not found"}
	conflict := &BridgeError{StatusCode: http.StatusConflict, Code: "conflict", Message: "bridge: conflict"}
	forget := func(b *mockBridge) { delete(b.details, "ksess-1") }
	for _, tc := range []struct {
		name, text string
		turnErr    error
		change     func(*mockBridge)
		unbinds    bool
	}{
		{"message after a bridge restart", "two", notFound, forget, true},
		{"command after a bridge restart", "/ate-status", nil, forget, true},
		{"message on a deleted thread", "two", conflict, func(b *mockBridge) { b.details["ksess-1"].RuntimeState = "DELETED" }, true},
		{"missing actor", "two", notFound, func(*mockBridge) {}, false},
		{"busy thread", "two", conflict, func(*mockBridge) {}, false},
		{"bridge down", "two", &BridgeError{StatusCode: http.StatusServiceUnavailable}, forget, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newMockBridge()
				h := startTestHarness(t, b, "")
				session := h.newSession()
				h.server.mu.Lock()
				h.server.sessions[session].gitCtx = &GitContext{Branch: "main"}
				h.server.mu.Unlock()
				h.prompt(2, session, "one")
				h.outcome(2)

				tc.change(b)
				b.runTurnFn = func(context.Context, string, protocol.TurnRequest, func(protocol.TurnEvent) error) error {
					return tc.turnErr
				}
				h.prompt(3, session, tc.text)
				got, _ := h.outcome(3)
				if !strings.Contains(got, "bridge error (") || strings.Contains(got, "no longer has thread ksess-1") != tc.unbinds {
					t.Errorf("outcome = %q, want the bridge error, and the lost thread: %v", got, tc.unbinds)
				}

				b.runTurnFn = nil
				h.prompt(4, session, "three")
				if got, _ := h.outcome(4); got != protocol.StopEndTurn {
					t.Errorf("next message: %q", got)
				}
				want := map[bool]string{true: "ksess-2", false: "ksess-1"}[tc.unbinds]
				next := b.turnCalls[len(b.turnCalls)-1]
				if next.sessionID != want {
					t.Errorf("next message ran on thread %s, want %s", next.sessionID, want)
				}
				if got := strings.Contains(next.req.Text, "branch: main"); got != tc.unbinds {
					t.Errorf("next message has the git context: %v, want it only on a new thread", got)
				}
			})
		})
	}
}

func TestLostThreadOfAnActorSession(t *testing.T) {
	lost := func(context.Context) error { return &BridgeError{StatusCode: http.StatusNotFound} }
	for _, text := range []string{"one", "history"} {
		t.Run(text, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := &hookBridge{mockBridge: newMockBridge()}
				b.actorDetails = map[string]*protocol.ActorDetailResponse{"ate/a": {ActorSummary: protocol.ActorSummary{SessionID: "ksess-9", Interactive: true}}}
				h := startTestHarness(t, b, "")
				h.sendRequest(1, MethodSessionLoad, map[string]any{"sessionId": "actor:ate/a"})
				h.readUntilResponse("1")
				_ = h.readMessage() // available_commands_update
				b.runTurnFn, b.getHistory = play(lost), lost
				h.prompt(2, "actor:ate/a", text)
				if got, _ := h.outcome(2); !strings.Contains(got, "no longer has thread ksess-9") || strings.Contains(got, "next message") {
					t.Errorf("outcome = %q, but this session cannot start a thread", got)
				}
			})
		})
	}
}

func TestDeleteUnbindsOnlyALostThread(t *testing.T) {
	for _, tc := range []struct {
		status     int
		want, next string
	}{
		{http.StatusNotFound, protocol.StopEndTurn, "ksess-2"},
		{http.StatusServiceUnavailable, "error: bridge error (503): down", "ksess-1"},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := &hookBridge{mockBridge: newMockBridge(), deleteThread: &BridgeError{StatusCode: tc.status, Message: "down"}}
			h := startTestHarness(t, b, "")
			session := h.newSession()
			h.prompt(2, session, "one")
			h.outcome(2)
			h.prompt(3, session, "/ate-delete")
			if got, _ := h.outcome(3); got != tc.want {
				t.Errorf("/ate-delete with status %d: %q, want %q", tc.status, got, tc.want)
			}
			h.prompt(4, session, "two")
			h.outcome(4)
			if thread := b.turnCalls[len(b.turnCalls)-1].sessionID; thread != tc.next {
				t.Errorf("after a delete with status %d the next message ran on %s, want %s", tc.status, thread, tc.next)
			}
		})
	}
}

func TestActorPromptReportsABridgeError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &hookBridge{mockBridge: newMockBridge()}
		h := startTestHarness(t, b, "")
		h.sendRequest(1, MethodSessionLoad, map[string]any{"sessionId": "actor:kagent/a1"})
		h.readUntilResponse("1")
		_ = h.readMessage() // available_commands_update
		b.getActor = &BridgeError{StatusCode: http.StatusServiceUnavailable, Message: "down"}
		h.prompt(2, "actor:kagent/a1", "status")
		if got, _ := h.outcome(2); got != "error: bridge error (503): down" {
			t.Errorf("outcome = %q", got)
		}
	})
}

// A stop during the create loses the reply, but the bridge may have made the thread. A repeated key
// returns that thread, so the key must change with the agent and only then.
func TestCreateKeyChangesWithTheAgent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &hookBridge{mockBridge: newMockBridge(), createThread: untilCancelled}
		h := startTestHarness(t, b, "")
		session := h.newSession()
		for id, agent := range []string{"kagent/coder", "kagent/coder", "ops/sre"} {
			h.sendRequest(10+id, MethodSessionSetModel, map[string]any{"sessionId": session, "modelId": agent})
			h.readUntilResponse(fmt.Sprint(10 + id))
			_ = h.readMessage() // config_option_update
			h.prompt(20+id, session, "go")
			synctest.Wait()
			h.sendNotification(MethodSessionCancel, map[string]any{"sessionId": session})
			h.outcome(20 + id)
		}
		calls := b.createCalls
		if len(calls) != 3 || calls[0].RequestID != calls[1].RequestID || calls[1].RequestID == calls[2].RequestID {
			t.Errorf("create calls = %+v, want one key for each agent", calls)
		}
	})
}
