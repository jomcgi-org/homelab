package acp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// stdio is a client in a synctest bubble. It reads stdout only in read, so stdout blocks before that.
// After synctest.Wait, got holds each message that it read.
type stdio struct {
	t       *testing.T
	server  *Server
	in      *io.PipeWriter
	out     *io.PipeReader
	lines   *bufio.Reader
	sigterm context.CancelFunc
	served  chan error

	mu  sync.Mutex
	got []rawEnvelope
}

func startStdio(t *testing.T, b BridgeClient) *stdio {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	s, err := NewServer(ServerConfig{Bridge: b, In: inR, Out: outW, DisableGitContext: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, sigterm := context.WithCancel(context.Background())
	c := &stdio{t: t, server: s, in: inW, out: outR, lines: bufio.NewReader(outR), sigterm: sigterm, served: make(chan error, 1)}
	go func() {
		err := s.Serve(ctx)
		_ = outW.Close()
		c.served <- err
	}()
	t.Cleanup(func() {
		sigterm()
		_ = inW.Close()
		_ = outR.Close()
	})
	return c
}

func (c *stdio) send(frame string) {
	c.t.Helper()
	if _, err := io.WriteString(c.in, frame+"\n"); err != nil {
		c.t.Errorf("write stdin: %v", err)
	}
}

func (c *stdio) call(id int, method, params string) {
	c.t.Helper()
	c.send(fmt.Sprintf(`{"jsonrpc":"2.0","method":%q,"params":%s,"id":%d}`, method, params, id))
}

func (c *stdio) prompt(id int, session string) {
	c.t.Helper()
	c.call(id, MethodSessionPrompt, fmt.Sprintf(`{"sessionId":%q,"prompt":[{"type":"text","text":"go"}]}`, session))
}

func (c *stdio) cancel(session string) {
	c.t.Helper()
	c.send(fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":%q}}`, session))
}

// read takes n messages, or each message until the end of stdout if n is -1.
func (c *stdio) read(n int) {
	for ; n != 0; n-- {
		line, err := c.lines.ReadBytes('\n')
		if err != nil {
			return
		}
		var m rawEnvelope
		if err := json.Unmarshal(line, &m); err != nil {
			c.t.Errorf("stdout has %q: %v", line, err)
		}
		c.mu.Lock()
		c.got = append(c.got, m)
		c.mu.Unlock()
	}
}

// open makes a session and reads both of its messages.
func (c *stdio) open() string {
	c.t.Helper()
	c.call(1, MethodSessionNew, `{}`)
	c.read(2)
	var res SessionNewResult
	if err := json.Unmarshal(c.got[len(c.got)-2].Result, &res); err != nil {
		c.t.Fatal(err)
	}
	return res.SessionID
}

const cancelled = `{"stopReason":"cancelled"}`

// reply returns the result or the error code of a request, or "" while there is none.
func (c *stdio) reply(id int) string {
	c.t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	got := ""
	for _, m := range c.got {
		if string(m.ID) != strconv.Itoa(id) {
			continue
		}
		if got != "" {
			c.t.Errorf("request %d got a second reply", id)
		}
		if got = string(m.Result); m.Error != nil {
			got = strconv.Itoa(m.Error.Code)
		}
	}
	return got
}

func (c *stdio) wantReply(id int, want string) {
	c.t.Helper()
	synctest.Wait()
	if got := c.reply(id); got != want {
		c.t.Errorf("reply to request %d = %q, want %q", id, got, want)
	}
}

// T3 Code closes stdin or sends SIGTERM and then forgets the process.
func TestServeEnds(t *testing.T) {
	ignoresTheStop := func(context.Context) error { time.Sleep(time.Hour); return nil }
	closeStdin := func(c *stdio) { _ = c.in.Close() }
	sigterm := func(c *stdio) { c.sigterm() }
	both := func(c *stdio) { closeStdin(c); time.AfterFunc(exitGrace/4, c.sigterm) }
	for _, tc := range []struct {
		name         string
		turn, cancel func(context.Context) error
		read         bool
		end          func(*stdio)
		within       time.Duration
		err          error
		cancels      int    // that the bridge gets
		prompt, list string // the list takes 1 s
	}{
		{"EOF", untilCancelled, nil, true, closeStdin, time.Second, nil, 1, cancelled, "a result"},
		{"EOF, and the bridge does not answer the cancel", untilCancelled, untilCancelled, true, closeStdin, exitGrace, nil, 1, cancelled, "a result"},
		{"EOF, and the turn does not end", ignoresTheStop, nil, true, closeStdin, exitGrace + flushLimit, nil, 1, "", "a result"},
		{"EOF, then SIGTERM, and the turn does not end", ignoresTheStop, nil, true, both, exitGrace/4 + flushLimit, nil, 1, "", "-32603"},
		{"EOF, and nobody reads stdout", untilCancelled, nil, false, closeStdin, time.Second + flushLimit, nil, 1, "", ""},
		{"SIGTERM", untilCancelled, nil, true, sigterm, 0, context.Canceled, 0, cancelled, "-32603"},
		{"SIGTERM, and nobody reads stdout", untilCancelled, nil, false, sigterm, flushLimit, context.Canceled, 0, "", ""},
		{"stdout closes", untilCancelled, nil, false, func(c *stdio) { _ = c.out.Close() }, 0, io.ErrClosedPipe, 0, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := &hookBridge{mockBridge: newMockBridge(), cancelTurn: tc.cancel, listThreads: slow(time.Second)}
				b.runTurnFn = play(tc.turn, protocol.TurnEvent{Type: protocol.EventText, Text: "x"})
				c := startStdio(t, b)
				session := c.open()
				if tc.read {
					go c.read(-1)
				}
				c.prompt(2, session)
				c.call(3, MethodSessionList, `{}`)
				synctest.Wait()

				start := time.Now()
				tc.end(c)
				if err := <-c.served; !errors.Is(err, tc.err) {
					t.Errorf("Serve returned %v, want %v", err, tc.err)
				}
				if took := time.Since(start); took != tc.within {
					t.Errorf("Serve returned after %s, want %s", took, tc.within)
				}
				synctest.Wait()
				if n := len(b.cancelCalls); n != tc.cancels {
					t.Errorf("the bridge got %d cancels, want %d", n, tc.cancels)
				}
				list := c.reply(3)
				if strings.HasPrefix(list, "{") {
					list = "a result"
				}
				if prompt := c.reply(2); prompt != tc.prompt || list != tc.list {
					t.Errorf("replies to the prompt = %q and to the list = %q, want %q and %q", prompt, list, tc.prompt, tc.list)
				}
				time.Sleep(time.Hour) // the turn that ignores the stop ends
			})
		})
	}
}

// slow is a bridge call that takes d.
func slow(d time.Duration) func(context.Context) error {
	return func(ctx context.Context) error {
		select {
		case <-time.After(d):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func TestSlowCallHoldsOnlyItsSession(t *testing.T) {
	for _, tc := range []struct{ method, params string }{
		{MethodSessionNew, `{}`},
		{MethodSessionList, `{}`},
		{MethodSessionLoad, `{"sessionId":%q}`},
		{MethodSessionResume, `{"sessionId":%q}`},
		{MethodSessionSetModel, `{"sessionId":%q,"modelId":"ops/sre"}`},
		{MethodSessionSetConfigOption, `{"sessionId":%q,"configId":"model","value":"ops/sre"}`},
	} {
		t.Run(tc.method, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := &hookBridge{mockBridge: newMockBridge()}
				b.runTurnFn = play(untilCancelled)
				c := startStdio(t, b)
				waits, runs, idle := c.open(), c.open(), c.open()
				go c.read(-1)
				c.prompt(2, runs)
				synctest.Wait()

				b.agents, b.listThreads = slow(time.Minute), slow(time.Minute)
				if strings.Contains(tc.params, "%q") {
					tc.params = fmt.Sprintf(tc.params, waits)
				}
				c.call(3, tc.method, tc.params)
				c.cancel(runs)
				c.prompt(4, idle)
				c.wantReply(2, cancelled)
				c.wantReply(3, "")
				if n := len(b.turnCalls); n != 2 {
					t.Errorf("the bridge got %d turns, want 2", n)
				}
				time.Sleep(time.Minute)
				synctest.Wait()
				if got := c.reply(3); !strings.HasPrefix(got, "{") {
					t.Errorf("the slow call ended with %q", got)
				}
			})
		})
	}
}

// T3 Code sends the selected model just before the first prompt.
func TestCallsOfASessionKeepTheirOrder(t *testing.T) {
	for _, tc := range []struct{ method, params, agent string }{
		{MethodSessionLoad, "", "kagent/coder"},
		{MethodSessionResume, "", "kagent/coder"},
		{MethodSessionSetModel, `,"modelId":"ops/sre"`, "ops/sre"},
		{MethodSessionSetConfigOption, `,"configId":"model","value":"ops/sre"`, "ops/sre"},
	} {
		t.Run(tc.method, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := &hookBridge{mockBridge: newMockBridge()}
				c := startStdio(t, b)
				session := c.open()
				go c.read(-1)
				b.agents = slow(time.Second)
				c.call(3, tc.method, fmt.Sprintf(`{"sessionId":%q%s}`, session, tc.params))
				c.prompt(4, session)
				c.call(5, MethodSessionSetMode, fmt.Sprintf(`{"sessionId":%q,"modeId":"ate-sandbox"}`, session))
				c.wantReply(4, "")
				c.wantReply(5, "")
				time.Sleep(time.Second)
				c.wantReply(4, `{"stopReason":"end_turn"}`)
				c.wantReply(5, "{}")
				if len(b.createCalls) != 1 || b.createCalls[0].AgentID != tc.agent {
					t.Errorf("the prompt made %+v, want a thread of %s", b.createCalls, tc.agent)
				}
			})
		})
	}
}

func TestStopEndsTheRunningAndTheWaitingPrompt(t *testing.T) {
	for name, stop := range map[string]func(*stdio, string){
		"cancel": (*stdio).cancel,
		"EOF":    func(c *stdio, _ string) { _ = c.in.Close() },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := &hookBridge{mockBridge: newMockBridge()}
				b.runTurnFn = play(untilCancelled)
				c := startStdio(t, b)
				session := c.open()
				go c.read(-1)
				c.prompt(2, session)
				synctest.Wait()
				b.agents = slow(time.Minute)
				c.call(3, MethodSessionResume, fmt.Sprintf(`{"sessionId":%q}`, session))
				c.prompt(4, session)
				synctest.Wait()
				stop(c, session)
				c.wantReply(2, cancelled)
				c.wantReply(4, cancelled)
				c.wantReply(3, "")
			})
		})
	}
}

func TestCancelEndsAWaitingPrompt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &hookBridge{mockBridge: newMockBridge()}
		c := startStdio(t, b)
		session, other := c.open(), c.open()
		go c.read(-1)
		b.agents = slow(time.Minute)
		c.call(10, MethodSessionResume, fmt.Sprintf(`{"sessionId":%q}`, session))
		c.call(11, MethodSessionResume, fmt.Sprintf(`{"sessionId":%q}`, other))
		c.prompt(2, session)
		c.call(12, MethodSessionSetMode, fmt.Sprintf(`{"sessionId":%q,"modeId":"ate-sandbox"}`, session))
		c.prompt(3, other)
		c.send(fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/set_mode","params":{"sessionId":%q}}`, session))
		c.wantReply(2, "")
		c.cancel(session)
		c.prompt(4, session)
		c.wantReply(2, cancelled)
		c.wantReply(3, "")
		c.wantReply(4, "")
		time.Sleep(time.Minute)
		c.wantReply(3, `{"stopReason":"end_turn"}`)
		c.wantReply(4, `{"stopReason":"end_turn"}`)
		c.wantReply(12, "{}")
		if n := len(b.turnCalls); n != 2 {
			t.Errorf("the bridge got %d turns, want 2", n)
		}
	})
}

// A client that does not read holds the streams back, but not the cancels. It gets each update when
// it reads again.
func TestSlowClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const updates = 1000
		b := newMockBridge()
		sent := 0
		b.runTurnFn = func(ctx context.Context, _ string, _ protocol.TurnRequest, onEvent func(protocol.TurnEvent) error) error {
			for ; sent < updates; sent++ {
				if err := onEvent(protocol.TurnEvent{Type: protocol.EventText, Text: strconv.Itoa(sent)}); err != nil {
					return err
				}
			}
			return onEvent(protocol.TurnEvent{Type: protocol.EventDone, StopReason: protocol.StopEndTurn})
		}
		c := startStdio(t, b)
		stopped, session := c.open(), c.open()
		c.prompt(2, session)
		synctest.Wait()
		if sent > updateRoom+1 {
			t.Errorf("the turn sent %d updates to a client that does not read", sent)
		}
		c.prompt(3, stopped)
		c.cancel(stopped)
		time.Sleep(time.Hour)

		c.got = nil
		go c.read(-1)
		c.wantReply(2, `{"stopReason":"end_turn"}`)
		c.wantReply(3, cancelled)
		next := 0
		for i, m := range c.got {
			if string(m.ID) == "2" && i != len(c.got)-1 {
				t.Errorf("%d messages came after the reply", len(c.got)-1-i)
			}
			if m.Method != MethodSessionUpdate {
				continue
			}
			if id, update := decodeUpdate(t, m); id == session {
				if text := update["content"].(map[string]any)["text"]; text != strconv.Itoa(next) {
					t.Fatalf("update %d is %q", next, text)
				}
				next++
			}
		}
		if next != updates {
			t.Errorf("the client got %d updates, want %d", next, updates)
		}
	})
}

func TestHistoryWaitsForTheClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newMockBridge()
		c := startStdio(t, b)
		session := c.open()
		go c.read(4) // an update and the reply of the prompt, and then the overview of the actor
		c.prompt(2, session)
		synctest.Wait()
		b.histories["ksess-1"] = &protocol.HistoryResponse{Messages: make([]protocol.HistoryMessage, 10*updateRoom)}
		b.actorDetails = map[string]*protocol.ActorDetailResponse{"ate/a": {ActorSummary: protocol.ActorSummary{SessionID: "ksess-1", Interactive: true}}}
		c.call(3, MethodSessionLoad, fmt.Sprintf(`{"sessionId":%q}`, session))
		c.call(4, MethodSessionLoad, `{"sessionId":"actor:ate/a"}`)
		synctest.Wait()
		if n := len(c.server.outbox.frames); n > updateRoom+2 {
			t.Errorf("%d messages wait for a client that does not read", n)
		}
		c.sigterm()
		go c.read(-1)
		c.wantReply(3, "-32603")
		c.wantReply(4, "-32603")
	})
}

func TestServeEndsWithAFullOutbox(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := startStdio(t, newMockBridge())
		go func() {
			frame := `{"jsonrpc":"2.0","method":"authenticate","params":{},"id":1}` + "\n"
			for i := 0; i < maxOutbox+2; i++ {
				_, _ = io.WriteString(c.in, frame)
			}
		}()
		synctest.Wait()
		time.Sleep(flushLimit)
		synctest.Wait()
		select {
		case err := <-c.served:
			if err == nil {
				t.Error("Serve returned no error")
			}
		default:
			t.Errorf("Serve still runs with %d frames that nobody reads", maxOutbox)
		}
	})
}

func TestFrameReplies(t *testing.T) {
	for _, tc := range []struct{ name, frame, id, want string }{
		{"no version", `{"id":7,"method":"initialize"}`, "7", "-32600"},
		{"other version", `{"jsonrpc":"1.0","id":7,"method":"initialize"}`, "7", "-32600"},
		{"broken JSON", `{`, "null", "-32700"},
		{"wrong type", `{"jsonrpc":"2.0","id":7,"method":5}`, "7", "-32600"},
		{"batch", `[{"jsonrpc":"2.0","id":7,"method":"initialize"}]`, "null", "-32600"},
		{"no method", `{"jsonrpc":"2.0","id":7}`, "7", "-32600"},
		{"a result that nobody waits for", `{"jsonrpc":"2.0","id":"acp-mcp-9","result":{}}`, "", ""},
		{"an error that nobody waits for", `{"jsonrpc":"2.0","id":7,"error":{"code":1,"message":"x"}}`, "", ""},
		{"an error without a known ID", `{"jsonrpc":"2.0","id":null,"error":{"code":1,"message":"x"}}`, "", ""},
		{"unknown method", `{"jsonrpc":"2.0","id":7,"method":"session/fork"}`, "7", "-32601"},
		{"no session", `{"jsonrpc":"2.0","id":7,"method":"session/prompt","params":{"prompt":[]}}`, "7", "-32602"},
		{"wrong parameters", `{"jsonrpc":"2.0","id":7,"method":"session/load","params":[]}`, "7", "-32602"},
		{"a null ID", `{"jsonrpc":"2.0","id":null,"method":"authenticate"}`, "null", "{}"},
		{"a cancel with an ID", `{"jsonrpc":"2.0","id":7,"method":"session/cancel","params":{"sessionId":"x"}}`, "7", "{}"},
		{"a cancel", `{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"x"}}`, "", ""},
		{"a broken cancel", `{"jsonrpc":"2.0","method":"session/cancel","params":[]}`, "", ""},
		{"a call without an ID", `{"jsonrpc":"2.0","method":"session/list","params":{}}`, "", ""},
		{"an unknown notification", `{"jsonrpc":"2.0","method":"$/cancel_request","params":{}}`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &hookBridge{mockBridge: newMockBridge()}
			b.listThreads = func(context.Context) error {
				t.Error("the call ran")
				return nil
			}
			var out bytes.Buffer
			s, err := NewServer(ServerConfig{Bridge: b, In: strings.NewReader(tc.frame + "\n"), Out: &out})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Serve(t.Context()); err != nil {
				t.Fatal(err)
			}
			var id, got string
			if out.Len() != 0 {
				var m rawEnvelope
				if err := json.Unmarshal(out.Bytes(), &m); err != nil {
					t.Fatalf("stdout %q: %v", out.String(), err)
				}
				if id, got = string(m.ID), string(m.Result); m.Error != nil {
					got = strconv.Itoa(m.Error.Code)
				}
			}
			if id != tc.id || got != tc.want {
				t.Errorf("reply %q to ID %q, want %q to %q", got, id, tc.want, tc.id)
			}
		})
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// FuzzServe sends any lines to a server whose bridge refuses the calls that failing says. Each
// request gets one reply before EOF, and a notification gets none.
func FuzzServe(f *testing.F) {
	const bound, fresh = "bound", "fresh"
	call := func(method, params string) string {
		return fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":%s}`, method, params)
	}
	on := func(method, session, more string) string {
		return call(method, fmt.Sprintf(`{"sessionId":%q%s}`, session, more))
	}
	say := func(session, text string) string {
		return on(MethodSessionPrompt, session, fmt.Sprintf(`,"prompt":[{"type":"text","text":%q}]`, text))
	}
	const stop = `{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"bound"}}`
	for _, lines := range [][]string{
		{`{`, `[]`, `5`, ``, `{"jsonrpc":"1.0","id":1}`, `{"jsonrpc":"2.0","method":5}`, `{"jsonrpc":"2.0","id":1}`, `{"jsonrpc":"2.0","id":"acp-mcp-1","result":{}}`, stop},
		{call(MethodInitialize, `{"protocolVersion":1}`), call(MethodAuthenticate, `{}`), call(MethodSessionNew, `{"cwd":"/repo"}`), call(MethodSessionList, `{}`)},
		{on(MethodSessionLoad, bound, ""), on(MethodSessionResume, fresh, ""), on(MethodSessionLoad, "gone", ""), on(MethodSessionLoad, actorSession, "")},
		{on(MethodSessionSetMode, fresh, `,"modeId":"ate-sandbox"`), on(MethodSessionSetModel, fresh, `,"modelId":"ops/sre"`), on(MethodSessionSetConfigOption, fresh, `,"configId":"model","value":"ops/sre"`)},
		{say(fresh, "go"), say(bound, "go"), stop, say(bound, "/ate-steer go"), say(bound, "/ate-steer go"), on(MethodSessionCancel, bound, "")},
		{say(bound, "/ate-restart go"), say(bound, "/ate-delete"), say(actorSession, "status"), say(actorSession, "revert"), say(actorSession, "look")},
		{on(MethodSessionPrompt, bound, `,"prompt":[{"type":"text","text":"look"},{"type":"image","data":"aGk="},{"type":"resource_link","uri":"file:///a"},{"type":"resource","resource":{"uri":"file:///b","text":"b"}}]`)},
	} {
		f.Add(strings.Join(lines, "\n"), uint8(0))
		f.Add(strings.Join(lines, "\n"), uint8(0xff))
	}
	f.Fuzz(func(t *testing.T, input string, failing uint8) {
		lines := strings.Split(input, "\n")
		if len(lines) > maxOutbox/4 {
			t.Skip("the replies do not fit in the outbox")
		}
		want := 0
		for _, line := range lines {
			var req Request
			if line = strings.TrimSpace(line); line == "" {
				continue
			}
			if json.Unmarshal([]byte(line), &req) != nil || req.JSONRPC != JSONRPCVersion {
				want++
			} else if response := req.Method == "" && new(clientCalls).answer(req.ID, []byte(line)); !req.IsNotification() && !response {
				want++
			}
		}

		b := &hookBridge{mockBridge: newMockBridge()}
		thread, err := b.CreateThread(t.Context(), protocol.CreateThreadRequest{AgentID: "kagent/coder"})
		if err != nil {
			t.Fatal(err)
		}
		refuses := func(bit, status int) func(context.Context) error {
			return func(context.Context) error {
				if failing>>bit&1 == 0 {
					return nil
				}
				return &BridgeError{StatusCode: status}
			}
		}
		b.agents, b.listThreads = refuses(0, http.StatusServiceUnavailable), refuses(1, http.StatusServiceUnavailable)
		b.createThread, b.cancelTurn = refuses(2, http.StatusServiceUnavailable), refuses(3, http.StatusServiceUnavailable)
		b.getThread, b.getHistory = refuses(4, http.StatusNotFound), refuses(5, http.StatusNotFound)
		b.getActor = refuses(6, http.StatusNotFound)(t.Context())
		if refuses(7, http.StatusConflict)(t.Context()) != nil {
			b.runTurnFn = play(refuses(7, http.StatusConflict))
		}

		replies, replied := 0, make(chan struct{})
		if want == 0 {
			close(replied)
		}
		in, client := io.Pipe()
		defer in.Close()
		s, err := NewServer(ServerConfig{Bridge: b, In: in, DisableGitContext: true, Out: writerFunc(func(frame []byte) (int, error) {
			var m rawEnvelope
			if err := json.Unmarshal(frame, &m); err != nil || m.JSONRPC != JSONRPCVersion || bytes.IndexByte(frame, '\n') != len(frame)-1 {
				t.Errorf("stdout has %q: %v", frame, err)
			}
			if m.Method == "" {
				if replies++; replies == want {
					close(replied)
				}
			}
			return len(frame), nil
		})})
		if err != nil {
			t.Fatal(err)
		}
		s.sessions[bound] = &sessionState{acpSessionID: bound, agentID: "kagent/coder", kagentSessionID: thread.SessionID}
		s.sessions[fresh] = &sessionState{acpSessionID: fresh, agentID: "kagent/coder"}
		s.sessions[actorSession] = &sessionState{acpSessionID: actorSession, actorAtespace: "ate", actorName: "a"}
		go func() {
			_, _ = io.WriteString(client, input+"\n")
			select {
			case <-replied:
			case <-time.After(10 * time.Second):
				t.Error("a request waits for a reply")
			}
			_ = client.Close()
		}()
		if err := s.Serve(t.Context()); err != nil {
			t.Errorf("Serve: %v", err)
		}
		if replies != want {
			t.Errorf("%d replies to %d requests", replies, want)
		}
	})
}

func TestReadFrame(t *testing.T) {
	const limit = 40 // more than one read of the 16 byte buffer
	for _, tc := range []struct {
		name, input, want string
		err               error
	}{
		{"at the limit", strings.Repeat("a", limit-1) + "\nnext\n", strings.Repeat("a", limit-1) + "\n", nil},
		{"above the limit", strings.Repeat("a", limit) + "\nnext\n", "", errFrameTooLong},
		{"without a newline", strings.Repeat("a", limit), strings.Repeat("a", limit), io.EOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := readFrame(bufio.NewReaderSize(strings.NewReader(tc.input), 16), limit)
			if string(got) != tc.want || !errors.Is(err, tc.err) {
				t.Errorf("readFrame = %q, %v; want %q, %v", got, err, tc.want, tc.err)
			}
		})
	}
}

// The ID of a message that is too long is not known, so its request cannot get an error.
func TestTooLongFrameEndsTheConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const frame = `{"jsonrpc":"2.0","method":"authenticate","id":1}` + "\n"
		in := strings.NewReader(frame + strings.Repeat("x", len(frame)) + "\n" + frame)
		s, err := NewServer(ServerConfig{Bridge: newMockBridge(), In: in, Out: io.Discard})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := s.readFrames(ctx, len(frame)); !errors.Is(err, errFrameTooLong) || len(s.outbox.frames) != 1 {
			t.Errorf("the reader ended with %v and %d replies, want %v and 1", err, len(s.outbox.frames), errFrameTooLong)
		}
	})
}

// T3 Code reads -32000 as "sign in first", and -32602 for a model as "the agent refused it".
func TestErrorCodes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &hookBridge{mockBridge: newMockBridge()}
		c := startStdio(t, b)
		fresh, bound, busy := c.open(), c.open(), c.open()
		go c.read(-1)
		c.prompt(2, bound)
		synctest.Wait()
		b.runTurnFn = play(untilCancelled)
		c.prompt(3, busy)
		synctest.Wait()

		on := func(session, more string) string { return fmt.Sprintf(`{"sessionId":%q%s}`, session, more) }
		text := `,"prompt":[{"type":"text","text":"go"}]`
		model := func(id string) string { return fmt.Sprintf(`,"modelId":%q`, id) }
		option := func(id string) string { return fmt.Sprintf(`,"configId":"model","value":%q`, id) }
		id := 10
		check := func(name, method, params string, want int) {
			t.Helper()
			id++
			c.call(id, method, params)
			synctest.Wait()
			if got := c.reply(id); got != strconv.Itoa(want) {
				t.Errorf("%s: %s gets %q, want %d", name, method, got, want)
			}
		}
		for _, tc := range []struct{ method, more string }{
			{MethodSessionLoad, ""},
			{MethodSessionResume, ""},
			{MethodSessionPrompt, text},
			{MethodSessionSetMode, `,"modeId":"ate-sandbox"`},
			{MethodSessionSetModel, model("ops/sre")},
			{MethodSessionSetConfigOption, option("ops/sre")},
		} {
			check("unknown session", tc.method, on("gone", tc.more), ErrCodeResourceNotFound)
		}
		check("running prompt", MethodSessionPrompt, on(busy, text), ErrCodeInvalidRequest)
		check("running prompt", MethodSessionSetModel, on(busy, model("ops/sre")), ErrCodeInvalidRequest)
		check("bound thread", MethodSessionSetModel, on(bound, model("ops/sre")), ErrCodeInvalidParams)
		check("bound thread", MethodSessionSetConfigOption, on(bound, option("ops/sre")), ErrCodeInvalidParams)
		check("unknown agent", MethodSessionSetModel, on(fresh, model("none")), ErrCodeInvalidParams)
		check("no model", MethodSessionSetModel, on(fresh, model("")), ErrCodeInvalidParams)
		check("wrong prompt", MethodSessionPrompt, on(fresh, `,"prompt":5`), ErrCodeInvalidParams)
		check("broken image", MethodSessionPrompt, on(fresh, `,"prompt":[{"type":"image","data":"%"}]`), ErrCodeInvalidParams)
		check("audio", MethodSessionPrompt, on(fresh, `,"prompt":[{"type":"audio","data":"aGk="}]`), ErrCodeInvalidParams)
		c.call(5, MethodSessionLoad, on("actor:ate/a", ""))
		synctest.Wait()

		down := func(context.Context) error { return errors.New("connection refused") }
		b.getHistory, b.getActor = down, errors.New("connection refused")
		check("no history", MethodSessionLoad, on(bound, ""), ErrCodeInternalError)
		check("no actor", MethodSessionLoad, on("actor:ate/a", ""), ErrCodeInternalError)
		b.agents, b.listThreads, b.createThread = down, down, down
		b.runTurnFn = play(down)
		check("no bridge", MethodSessionNew, `{}`, ErrCodeInternalError)
		check("no bridge", MethodSessionList, `{}`, ErrCodeInternalError)
		check("no bridge", MethodSessionLoad, on("gone", ""), ErrCodeInternalError)
		check("no bridge", MethodSessionResume, on(bound, ""), ErrCodeInternalError)
		check("no bridge", MethodSessionPrompt, on(fresh, text), ErrCodeInternalError)
		check("no bridge", MethodSessionPrompt, on(bound, text), ErrCodeInternalError)
		check("no bridge", MethodSessionSetModel, on(fresh, model("ops/sre")), ErrCodeInternalError)
	})
}

// slowBody sends each part after its delay. Then it is silent until the request ends.
type slowBody struct {
	ctx   context.Context
	parts []bodyPart
}

type bodyPart struct {
	after time.Duration
	data  string
}

func (b *slowBody) Read(p []byte) (int, error) {
	if len(b.parts) == 0 {
		return 0, untilCancelled(b.ctx)
	}
	if err := slow(b.parts[0].after)(b.ctx); err != nil {
		return 0, err
	}
	n := copy(p, b.parts[0].data)
	b.parts = b.parts[1:]
	return n, nil
}

func (b *slowBody) Close() error { return nil }

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A connection can go away without a word, for example when a laptop sleeps or a VPN ends.
func TestSilentStreamEnds(t *testing.T) {
	const event, done = `data: {"type":"text","text":"x"}` + "\n\n", `data: {"type":"done"}` + "\n\n"
	keepalives := make([]bodyPart, 100)
	for i := range keepalives {
		keepalives[i] = bodyPart{20 * time.Second, ": keepalive\n\n"}
	}
	for _, tc := range []struct {
		name          string
		headers, stop time.Duration
		body          []bodyPart
		perEvent      time.Duration // time that the client needs for an event
		image         int           // bytes in the prompt
		want          error
		after         time.Duration
	}{
		{"no headers", time.Hour, 0, nil, 0, 0, errStreamSilent, streamSilence},
		{"nothing after an event", time.Second, 0, []bodyPart{{time.Second, event}}, 0, 0, errStreamSilent, 2*time.Second + streamSilence},
		{"keepalives", 0, 0, append(keepalives, bodyPart{0, done}), 0, 0, errTurnDone, 2000 * time.Second},
		{"a slow client", 0, 0, []bodyPart{{0, event}, {0, event}, {0, done}}, time.Minute, 0, errTurnDone, 2 * time.Minute},
		{"an image over 1 Mbit/s", 64 * time.Second, 0, []bodyPart{{0, done}}, 0, 6 << 20, errTurnDone, 64 * time.Second},
		{"an image and no headers", time.Hour, 0, nil, 0, 3 << 20, errStreamSilent, streamSilence + 64*time.Second},
		{"a stop", 0, time.Second, nil, 0, 0, context.Canceled, time.Second},
		{"a stop before the headers", time.Hour, time.Second, nil, 0, 0, context.Canceled, time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, err := NewHTTPClient(ClientConfig{BridgeURL: "http://bridge.test"})
				if err != nil {
					t.Fatal(err)
				}
				c.streamHTTP.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
					if err := slow(tc.headers)(r.Context()); err != nil {
						return nil, err
					}
					return &http.Response{StatusCode: http.StatusOK, Body: &slowBody{r.Context(), tc.body}}, nil
				})
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				if tc.stop != 0 {
					time.AfterFunc(tc.stop, stop)
				}
				start := time.Now()
				turn := protocol.TurnRequest{Images: []protocol.ImageInput{{Data: make([]byte, tc.image)}}}
				err = c.RunTurn(ctx, "t3-1", turn, func(ev protocol.TurnEvent) error {
					if ev.Type == protocol.EventDone {
						return errTurnDone
					}
					time.Sleep(tc.perEvent)
					return nil
				})
				if took := time.Since(start); !errors.Is(err, tc.want) || took != tc.after {
					t.Errorf("the stream ended after %s with %v, want %s with %v", took, err, tc.after, tc.want)
				}
			})
		})
	}
}

// A dead connection must not get the next request too.
func TestEndedStreamClosesItsConnection(t *testing.T) {
	closed := make(chan struct{}, 1)
	bridge := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "data: {}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	bridge.EnableHTTP2 = true
	bridge.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			closed <- struct{}{}
		}
	}
	bridge.StartTLS()
	defer bridge.Close()
	c, err := NewHTTPClient(ClientConfig{BridgeURL: bridge.URL})
	if err != nil {
		t.Fatal(err)
	}
	transport := c.streamHTTP.Transport.(*http.Transport)
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{}
	}
	transport.TLSClientConfig.RootCAs = x509.NewCertPool()
	transport.TLSClientConfig.RootCAs.AddCert(bridge.Certificate())
	err = c.WatchThread(t.Context(), "t3-1", func(protocol.TurnEvent) error { return errTurnDone })
	if !errors.Is(err, errTurnDone) {
		t.Fatal(err)
	}
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Error("the connection is still open")
	}
}

// The bridge gives a snapshot 150 s.
func TestSyncSuspendLimit(t *testing.T) {
	for _, tc := range []struct {
		mode        string
		takes, want time.Duration
	}{
		{protocol.SuspendSync, 150 * time.Second, 150 * time.Second},
		{protocol.SuspendSync, time.Hour, 180 * time.Second},
		{protocol.SuspendAsync, 150 * time.Second, 60 * time.Second},
	} {
		synctest.Test(t, func(t *testing.T) {
			c, err := NewHTTPClient(ClientConfig{SocketPath: "/unused"})
			if err != nil {
				t.Fatal(err)
			}
			c.controlHTTP.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
				if err := slow(tc.takes)(r.Context()); err != nil {
					return nil, err
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
			})
			for name, suspend := range map[string]func() (*protocol.ActionResponse, error){
				"thread": func() (*protocol.ActionResponse, error) { return c.SuspendThread(t.Context(), "t3-1", tc.mode) },
				"actor":  func() (*protocol.ActionResponse, error) { return c.SuspendActor(t.Context(), "ate", "a", tc.mode) },
			} {
				start := time.Now()
				resp, err := suspend()
				if took := time.Since(start); took != tc.want || (err == nil) != (tc.takes == tc.want) || (resp == nil) == (err == nil) {
					t.Errorf("%s suspend of a %s that needs %s ended after %s with %v", tc.mode, name, tc.takes, took, err)
				}
			}
		})
	}
}

// A call must not wait for each stuck call before it.
func TestWaitForTheTokenIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, err := NewHTTPClient(ClientConfig{SocketPath: "/unused", TokenCmd: "echo tok"})
		if err != nil {
			t.Fatal(err)
		}
		c.tokenSlot <- struct{}{} // another call holds it
		start := time.Now()
		err = c.RunTurn(t.Context(), "t3-1", protocol.TurnRequest{}, nil)
		if took := time.Since(start); took != defaultTokenCmdTimeout || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the turn ended after %s with %v", took, err)
		}
	})
}

// These two tests use real processes and real time.
func TestTokenCommandRunsOnce(t *testing.T) {
	runs := filepath.Join(t.TempDir(), "runs")
	c, err := NewHTTPClient(ClientConfig{SocketPath: "/unused", TokenCmd: "echo >> " + runs + "; sleep 0.2; echo tok"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var calls sync.WaitGroup
	for range 3 {
		calls.Go(func() {
			if tok, err := c.bearerToken(ctx); tok != "tok" || err != nil {
				t.Errorf("token %q, %v", tok, err)
			}
		})
	}
	calls.Wait()
	if got, err := os.ReadFile(runs); string(got) != "\n" {
		t.Errorf("the command ran %d times for three calls: %v", len(got), err)
	}
	c.tokenCmd, c.cachedCmdToken = "echo tok; exit 1", ""
	if tok, err := c.bearerToken(ctx); err == nil {
		t.Errorf("a command that fails gave the token %q", tok)
	}
	c.tokenCmd = "echo tok"
	if tok, err := c.bearerToken(ctx); tok != "tok" || err != nil {
		t.Errorf("the call after the failure gave %q, %v", tok, err)
	}
}

func TestTokenCommandIsBounded(t *testing.T) {
	const limit = 4 * time.Second // the commands need 5 s
	start := time.Now()
	c, err := NewHTTPClient(ClientConfig{SocketPath: "/unused", TokenCmd: "sleep 5 & echo tok"})
	if err != nil {
		t.Fatal(err)
	}
	if tok, err := c.bearerToken(t.Context()); tok != "tok" || err != nil || time.Since(start) > limit {
		t.Errorf("a command with a process in the background gave %q, %v after %s", tok, err, time.Since(start))
	}

	c.tokenCmd, c.cachedCmdToken = "sleep 5", ""
	first, stop := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = c.bearerToken(first)
	}()
	time.Sleep(100 * time.Millisecond)
	start = time.Now()
	second, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := c.bearerToken(second); err == nil || time.Since(start) > limit {
		t.Errorf("a call with a 100 ms context waited %s for the call before it: %v", time.Since(start), err)
	}
	stop()
	<-ended
	if took := time.Since(start); took > limit {
		t.Errorf("a stopped command ended after %s", took)
	}
}
