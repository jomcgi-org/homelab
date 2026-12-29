package acp

import (
	"context"
	"io"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// Replay of the stdio transport model (specs/stdio_transport.tla) against the real Server.
//
// The client reads one frame of stdout in each WriteFrame step, and the bridge answers only in a
// BridgeAnswers step. The server does its own steps (StartCall, EndStoppedPrompt, AbortCall) at
// once: the harness waits for them after each step. It then checks the model's invariants:
//
//   - ReaderNeverWaits: the server takes two more frames. One frame can wait behind a busy reader.
//   - StopEndsPrompt: a prompt that the client stopped ended, although the bridge is silent.
//   - OneReply and NoLateUpdate, in the frames that the client read.
//
// exit checks ExitNeverWaits (the clock moves only there) and NothingLost.
//
// To replay a new counterexample, translate each TLC action into the step of the same name.
type transportReplay struct {
	*stdio
	session string
	load    chan struct{}           // closed when the bridge answered the load
	loading atomic.Bool             // the client sent the load, whose answer waits for load
	events  chan protocol.TurnEvent // what the bridge sends in the turn
	sent    map[string]bool         // model: Frames without unsent
	updates int
	asked   bool // the bridge asked for a tool of the client
	stopped bool // the client stopped the prompt
	eof     bool
	term    bool
	blocked bool // the client does not read
	trace   []string
}

const (
	replayInit = 10 + iota
	replayLoad
	replayPrompt
)

func newTransportReplay(t *testing.T) *transportReplay {
	b := newMCPBridge()
	r := &transportReplay{
		stdio:  startStdio(t, b),
		load:   make(chan struct{}),
		events: make(chan protocol.TurnEvent, 2*updateRoom),
		sent:   map[string]bool{},
	}
	r.session = r.open()
	r.server.setT3MCPServer(r.session, []byte(offeredT3))
	synctest.Wait()
	r.got = nil
	b.agents = func(ctx context.Context) error {
		if !r.loading.Load() {
			return nil // a prompt asks too
		}
		select {
		case <-r.load:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	b.runTurnFn = func(ctx context.Context, _ string, _ protocol.TurnRequest, onEvent func(protocol.TurnEvent) error) error {
		for {
			select {
			case ev := <-r.events:
				if err := onEvent(ev); err != nil {
					return err
				}
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return r
}

// call is the model's call["prompt"].
func (r *transportReplay) callPrompt() string {
	r.server.mu.Lock()
	defer r.server.mu.Unlock()
	queue := r.server.calls[r.session]
	switch {
	case !r.sent["prompt"]:
		return "none"
	case queue != nil && slices.ContainsFunc(queue.waiting, func(q *Request) bool { return q.Method == MethodSessionPrompt }):
		return "waiting"
	case r.server.sessions[r.session].activeTurn != nil:
		return "running"
	default:
		return "answered"
	}
}

func (r *transportReplay) send(frame string, write func()) bool {
	if r.sent[frame] || r.eof || r.term {
		return false
	}
	r.sent[frame] = true
	write()
	return true
}

func (r *transportReplay) onSession() string {
	return `{"sessionId":` + strconv.Quote(r.session) + `,"mcpServers":` + offeredT3 + `}`
}

// transportSteps maps TLA+ action names to steps. A step returns false if it is not enabled.
var transportSteps = map[string]func(r *transportReplay) bool{
	"Send(init), ReadLocal": func(r *transportReplay) bool {
		return r.send("init", func() { r.stdio.call(replayInit, MethodAuthenticate, `{}`) })
	},
	"Send(note), ReadNotification": func(r *transportReplay) bool {
		return r.send("note", func() { r.stdio.send(`{"jsonrpc":"2.0","method":"session/new","params":{}}`) })
	},
	"Send(load), ReadCall": func(r *transportReplay) bool {
		return r.send("load", func() {
			r.loading.Store(true)
			r.stdio.call(replayLoad, MethodSessionLoad, r.onSession())
		})
	},
	"Send(prompt), ReadCall": func(r *transportReplay) bool {
		return r.send("prompt", func() { r.stdio.prompt(replayPrompt, r.session) })
	},
	"Send(cancel), ReadCancel": func(r *transportReplay) bool {
		return r.send("cancel", func() {
			r.stopped = r.stopped || r.callPrompt() != "none"
			r.stdio.cancel(r.session)
		})
	},
	"CloseStdin, ReadEOF": func(r *transportReplay) bool {
		if r.eof || r.term {
			return false
		}
		r.eof, r.stopped = true, r.stopped || r.callPrompt() != "none"
		_ = r.in.Close()
		return true
	},
	"Terminate, SeeTerm": func(r *transportReplay) bool {
		if r.term {
			return false
		}
		r.term = true
		r.sigterm()
		return true
	},
	"BlockStdout": func(r *transportReplay) bool {
		enabled := !r.blocked
		r.blocked = true
		return enabled
	},
	// The model has room for two updates.
	"StreamUpdate": func(r *transportReplay) bool {
		if r.updates == 2 || r.callPrompt() != "running" {
			return false
		}
		r.updates++
		r.events <- protocol.TurnEvent{Type: protocol.EventToolCall} // the end of the prompt closes it
		for range updateRoom/2 - 1 {
			r.events <- protocol.TurnEvent{Type: protocol.EventText, Text: "x"}
		}
		return true
	},
	"AskClient": func(r *transportReplay) bool {
		if r.asked || r.callPrompt() != "running" {
			return false
		}
		r.asked = true
		r.events <- protocol.TurnEvent{Type: protocol.EventMCPRequest, TaskID: "turn-1", MCPCallID: "call-1", MCPMethod: "tools/list"}
		return true
	},
	// The client answers the first request. The server then sends the MCP handshake, which gets no
	// answer.
	"Send(answer), ReadAnswer": func(r *transportReplay) bool {
		i := slices.IndexFunc(r.got, func(m rawEnvelope) bool { return m.Method == MethodMCPConnect })
		return i >= 0 && r.send("answer", func() {
			r.stdio.send(`{"jsonrpc":"2.0","id":` + string(r.got[i].ID) + `,"result":{"connectionId":"conn-1"}}`)
		})
	},
	"BridgeAnswers(prompt)": func(r *transportReplay) bool {
		if r.callPrompt() != "running" {
			return false
		}
		select {
		case r.events <- protocol.TurnEvent{Type: protocol.EventDone, StopReason: protocol.StopEndTurn}:
			return true
		default:
			return false
		}
	},
	"BridgeAnswers(load)": func(r *transportReplay) bool {
		select {
		case <-r.load:
			return false
		default:
			close(r.load)
			return true
		}
	},
	"WriteFrame": func(r *transportReplay) bool {
		r.server.outbox.mu.Lock()
		frames := len(r.server.outbox.frames)
		r.server.outbox.mu.Unlock()
		if frames == 0 || r.blocked {
			return false
		}
		r.read(1)
		return true
	},
}

func (r *transportReplay) step(name string) bool {
	r.t.Helper()
	do, known := transportSteps[name]
	if !known {
		r.t.Fatalf("no step %q", name)
	}
	if !do(r) {
		return false
	}
	r.trace = append(r.trace, name)
	synctest.Wait()

	if !r.eof && !r.term {
		taken := false
		go func() {
			_, err := io.WriteString(r.in, "\n\n"+`{"jsonrpc":"2.0","method":"$/probe"}`+"\n")
			if err == nil {
				_, err = io.WriteString(r.in, "\n")
			}
			taken = err == nil
		}()
		synctest.Wait()
		if !taken {
			r.fail("ReaderNeverWaits: the server does not take a frame")
		}
	}
	if state := r.callPrompt(); r.stopped && (state == "waiting" || state == "running") {
		r.fail("StopEndsPrompt: the prompt is still " + state)
	}
	r.checkReplies()
	return true
}

func (r *transportReplay) fail(violation string) {
	r.t.Helper()
	r.t.Fatalf("after %q: %s", r.trace, violation)
}

func (r *transportReplay) checkReplies() {
	r.t.Helper()
	answered := map[string]bool{}
	for _, m := range r.got {
		if m.Method == MethodSessionUpdate {
			_, update := decodeUpdate(r.t, m)
			if update["sessionUpdate"] != UpdateAvailableCommandsUpdate && answered[strconv.Itoa(replayPrompt)] {
				r.fail("NoLateUpdate: an update came after the reply to the prompt")
			}
			continue
		}
		if strings.HasPrefix(m.Method, "mcp/") {
			continue // a request of the server
		}
		id := string(m.ID)
		if n, err := strconv.Atoi(id); err != nil || n < replayInit || n > replayPrompt || answered[id] {
			r.fail("OneReply: a second reply, or a reply to a notification, with ID " + id)
		}
		answered[id] = true
	}
}

// exit ends the trace: EOF if the trace has no end, then the wait for Serve.
func (r *transportReplay) exit() {
	r.t.Helper()
	if !r.eof && !r.term {
		r.step("CloseStdin, ReadEOF")
	}
	if !r.blocked {
		go r.read(-1)
	}
	start := time.Now()
	<-r.served
	if took := time.Since(start); took > exitGrace+flushLimit {
		r.fail("ExitNeverWaits: Serve returned after " + took.String())
	}
	synctest.Wait()
	r.checkReplies()
	if r.blocked {
		return
	}
	for frame, id := range map[string]int{"init": replayInit, "load": replayLoad, "prompt": replayPrompt} {
		if (r.reply(id) != "") != r.sent[frame] {
			r.fail("NothingLost: the reply to " + frame + " is " + strconv.Quote(r.reply(id)))
		}
	}
}

func TestTransportModelReplay(t *testing.T) {
	for _, tc := range []struct {
		name  string // the Bug of the config that prints this trace
		steps []string
	}{
		{"bridge_call_on_reader", []string{"Send(load), ReadCall", "Send(init), ReadLocal"}},
		{"reader_writes", []string{"BlockStdout", "Send(init), ReadLocal", "Send(load), ReadCall"}},
		{"reply_to_notification", []string{"Send(note), ReadNotification"}},
		{"reply_to_answer", []string{
			"Send(prompt), ReadCall", "AskClient", "WriteFrame", "Send(answer), ReadAnswer", "WriteFrame",
		}},
		{"prompt_waits_for_client", []string{"Send(prompt), ReadCall", "AskClient", "Send(cancel), ReadCancel"}},
		{"prompt_waits_for_client at the end of stdin", []string{"Send(prompt), ReadCall", "AskClient", "CloseStdin, ReadEOF"}},
		{"cancel_misses_waiting_prompt", []string{"Send(prompt), ReadCall", "CloseStdin, ReadEOF"}},
		// The real server starts a lone prompt at once, so a load holds this one back.
		{"cancel_misses_waiting_prompt behind a load", []string{
			"Send(load), ReadCall", "Send(prompt), ReadCall", "Send(cancel), ReadCancel", "BridgeAnswers(load)",
		}},
		{"replies_overtake_updates", []string{
			"Send(prompt), ReadCall", "StreamUpdate", "BridgeAnswers(prompt)", "WriteFrame", "WriteFrame",
		}},
		{"eof_waits_for_turn", []string{"Send(prompt), ReadCall", "CloseStdin, ReadEOF"}},
		{"eof_waits_for_turn with a load", []string{"Send(load), ReadCall", "CloseStdin, ReadEOF"}},
		{"exit_waits_for_stdout", []string{"BlockStdout", "Send(init), ReadLocal", "Terminate, SeeTerm"}},
		{"witness", []string{
			"Send(prompt), ReadCall", "BlockStdout", "StreamUpdate", "StreamUpdate", "CloseStdin, ReadEOF",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newTransportReplay(t)
				for _, name := range tc.steps {
					if !r.step(name) {
						t.Fatalf("after %q: %q is not enabled", r.trace, name)
					}
				}
				r.exit()
			})
		})
	}
}

// Random schedules of the same steps. The seed makes a failure repeat.
func TestTransportModelRandomReplay(t *testing.T) {
	names := slices.Sorted(maps.Keys(transportSteps))
	for seed := range uint64(300) {
		synctest.Test(t, func(t *testing.T) {
			r := newTransportReplay(t)
			rng := rand.New(rand.NewPCG(seed, 0))
			for range rng.IntN(40) {
				r.step(names[rng.IntN(len(names))])
			}
			r.exit()
		})
	}
}
