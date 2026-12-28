package acp

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

const actorSession = "actor:ate/a"

// addActor adds the factory actor of actorSession. An interactive one has a thread that takes messages.
func (m *mockBridge) addActor(state string, interactive bool) {
	actor := protocol.ActorSummary{ActorInfo: protocol.ActorInfo{Atespace: "ate", Name: "a", State: state}}
	if interactive {
		actor.Interactive, actor.SessionID = true, "ksess-9"
		m.details["ksess-9"] = &protocol.ThreadDetail{ThreadSummary: protocol.ThreadSummary{SessionID: "ksess-9"}, Actor: &actor.ActorInfo}
	}
	m.actorDetails = map[string]*protocol.ActorDetailResponse{"ate/a": {ActorSummary: actor}}
}

// did lists the calls that change something.
func (m *mockBridge) did() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, c := range m.turnCalls {
		if c.req.MessageID == "" {
			out = append(out, "a turn without an ID")
		}
		out = append(out, "turn: "+c.req.Text)
	}
	for _, id := range m.watchCalls {
		out = append(out, "watch "+id)
	}
	for _, id := range m.revertCalls {
		out = append(out, "revert thread "+id)
	}
	for _, ref := range m.actorRevertCalls {
		out = append(out, "revert actor "+ref)
	}
	for _, ref := range m.actorSuspendCalls {
		out = append(out, "suspend "+ref)
	}
	return out
}

// loadActor opens actorSession and returns what it shows.
func (h *testHarness) loadActor() string {
	h.t.Helper()
	h.sendRequest(1, MethodSessionLoad, map[string]any{"sessionId": actorSession})
	resp, updates := h.readUntilResponse("1")
	if resp.Error != nil {
		h.t.Fatal(resp.Error)
	}
	_ = h.readMessage() // available_commands_update
	return agentText(h.t, updates)
}

func agentText(t *testing.T, updates []rawEnvelope) string {
	t.Helper()
	var out strings.Builder
	for _, env := range updates {
		if _, u := decodeUpdate(t, env); u["sessionUpdate"] == UpdateAgentMessageChunk {
			content, _ := u["content"].(map[string]any)
			text, _ := content["text"].(string)
			if content["type"] != "text" {
				t.Errorf("content = %v", content)
			}
			out.WriteString(text)
		}
	}
	return out.String()
}

// In the session of a factory actor a command needs no slash, but it must be the whole message.
func TestPlainCommands(t *testing.T) {
	const overview = "### Substrate Actor"
	for _, tc := range []struct{ text, did, says string }{
		{"restart the web server and run the tests", "turn: restart the web server and run the tests", "ok"},
		{"Restart is failing in CI, why?", "turn: Restart is failing in CI, why?", "ok"},
		{"revert the last commit", "turn: revert the last commit", "ok"},
		{"recover?", "turn: recover?", "ok"},
		{"suspend the job", "turn: suspend the job", "ok"},
		{"history 5 commits back", "turn: history 5 commits back", "ok"},
		{"history lesson", "turn: history lesson", "ok"},
		{"watch out", "turn: watch out", "ok"},
		{"status of the build is red, fix it", "turn: status of the build is red, fix it", "ok"},
		{"steer clear of the old API", "turn: steer clear of the old API", "ok"},
		{"does <runtime_info>x</runtime_info> help?", "turn: does <runtime_info>x</runtime_info> help?", "ok"},
		{"status", "", overview},
		{" Refresh\n", "", overview},
		{" \n", "", overview},
		{"inspect", "", overview},
		{"info", "", overview},
		{"help", "", overview},
		{"?", "", overview},
		{"history", "", "### Session History"},
		{"history  ALL", "", "### Session History"},
		{"history 5", "", "### Session History"},
		{"history 0", "", "Usage: `/ate-history"},
		{"watch", "watch ksess-9", "watching"},
		{"tail", "watch ksess-9", "watching"},
		{"attach", "watch ksess-9", "watching"},
		{"restart", "", "### Session Restart Ready"},
		{"suspend", "suspend ate/a:async", "SUSPENDING"},
		{"Suspend Sync", "suspend ate/a:sync", "SUSPENDING"},
		{"/ate-suspend SYNC", "suspend ate/a:sync", "SUSPENDING"},
		{"/ate-suspend now", "", "Usage: `/ate-suspend"},
		{"/ate-steer  look  <runtime_info>x</runtime_info>", "turn: look  <runtime_info>x</runtime_info>", "ok"},
		{"/ate-revert now", "", "Usage: `/ate-revert`"},
		{"/ate-steer", "", "Usage: `/ate-steer"},
	} {
		t.Run(tc.text, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newMockBridge()
				b.addActor("RUNNING", true)
				h := startTestHarness(t, b, "")
				h.loadActor()
				h.prompt(2, actorSession, tc.text)
				_, updates := h.outcome(2)
				if got := strings.Join(b.did(), "; "); got != tc.did {
					t.Errorf("the bridge got %q, want %q", got, tc.did)
				}
				if got := agentText(t, updates); !strings.HasPrefix(got, tc.says) && !strings.Contains(got, "`"+tc.says+"`") {
					t.Errorf("the user reads %q, want %q", got, tc.says)
				}
			})
		})
	}
}

// An actor without a thread on the bridge can be viewed and controlled, but it takes no messages.
func TestActorWithoutAThread(t *testing.T) {
	for _, tc := range []struct{ text, says string }{
		{"go", "This thread is attached to factory Substrate actor `ate/a` in monitor/control mode"},
		{"history", "`/ate-history` is unavailable for `ate/a`"},
		{"watch", "`/ate-watch` is unavailable for `ate/a`"},
		{"/ate-steer go", "`/ate-steer` is unavailable for `ate/a`"},
		{"status", "### Substrate Actor `ate/a`"},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newMockBridge()
			b.addActor("RUNNING", false)
			h := startTestHarness(t, b, "")
			h.loadActor()
			h.prompt(2, actorSession, tc.text)
			_, updates := h.outcome(2)
			if got := agentText(t, updates); !strings.HasPrefix(got, tc.says) || len(b.did()) != 0 {
				t.Errorf("%q: the user reads %q, want %q; the bridge got %q", tc.text, got, tc.says, b.did())
			}
		})
	}
}

func TestActorStatusNamesTheRunningTask(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newMockBridge()
		b.addActor("RUNNING", true)
		b.details["ksess-9"].ActiveTaskID = "task-1"
		h := startTestHarness(t, b, "")
		h.loadActor()
		h.prompt(2, actorSession, "status")
		_, updates := h.outcome(2)
		if got := agentText(t, updates); !strings.HasPrefix(got, "**Active kagent task:** `task-1` (`WORKING`)") {
			t.Errorf("the user reads %q", got)
		}
	})
}

type refusingBridge struct{ *mockBridge }

func (refusingBridge) SuspendActor(context.Context, string, string, string) (*protocol.ActionResponse, error) {
	return nil, &BridgeError{StatusCode: http.StatusForbidden, Message: "denied"}
}

func (refusingBridge) RevertActor(context.Context, string, string) (*protocol.ActionResponse, error) {
	return nil, &BridgeError{StatusCode: http.StatusForbidden, Message: "denied"}
}

func TestRefusedActorCommandFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := refusingBridge{newMockBridge()}
		b.addActor("CRASHED", false)
		h := startTestHarness(t, b, "")
		h.loadActor()
		for id, text := range []string{"suspend", "revert"} {
			h.prompt(10+id, actorSession, text)
			if got, _ := h.outcome(10 + id); got != "error: bridge error (403): denied" {
				t.Errorf("%s: %s", text, got)
			}
		}
	})
}

// Substrate also reverts a running actor, and the work since its last snapshot is then lost.
func TestRevertNeedsACrashedActor(t *testing.T) {
	for _, state := range []string{"RUNNING", "SUSPENDED", "", "CRASHED"} {
		for _, interactive := range []bool{false, true} {
			for _, text := range []string{"revert", "recover", "restart", "/ate-revert", "/ate-restart", "/ate-factory revert ate/a"} {
				synctest.Test(t, func(t *testing.T) {
					b := newMockBridge()
					b.addActor(state, interactive)
					h := startTestHarness(t, b, "")
					h.loadActor()
					h.prompt(2, actorSession, text)
					_, updates := h.outcome(2)
					did, says := "", "Nothing changed: `ate/a` is in state"
					if state == "CRASHED" {
						did, says = "revert actor ate/a", "### Substrate Actor Reverted (`ate/a`)"
					}
					if interactive && state != "CRASHED" && strings.HasSuffix(text, "restart") {
						says = "### Session Restart Ready"
					}
					if got := strings.Join(b.did(), "; "); got != did {
						t.Errorf("%q in state %q, interactive %v: the bridge got %q, want %q", text, state, interactive, got, did)
					}
					if got := agentText(t, updates); !strings.HasPrefix(got, says) {
						t.Errorf("%q in state %q, interactive %v: the user reads %q, want %q", text, state, interactive, got, says)
					}
				})
			}
		}
	}
}

// Each turn can have an actor of its own, so the actor of the session is not always the last one of the thread.
func TestRestartRevertsACrashedThread(t *testing.T) {
	for _, tc := range []struct {
		actor, last, text string
		refused           int // the status that the bridge answers to a revert
		did, says         string
	}{
		{"SUSPENDED", "CRASHED", "restart", 0, "revert thread ksess-9", "**Recovery:** restored from snapshot #3"},
		{"SUSPENDED", "CRASHED", "/ate-restart go", 0, "turn: go; revert thread ksess-9", ""},
		{"SUSPENDED", "CRASHED", "/ate-restart go", http.StatusConflict, "turn: go; revert thread ksess-9", ""},
		{"SUSPENDED", "CRASHED", "/ate-restart go", http.StatusBadGateway, "revert thread ksess-9", ""},
		{"CRASHED", "RUNNING", "restart", 0, "revert actor ate/a", "### Substrate Actor Reverted (`ate/a`)"},
		{"CRASHED", "RUNNING", "/ate-restart go", 0, "turn: go", ""},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newMockBridge()
			b.addActor(tc.actor, true)
			b.details["ksess-9"].Actor = &protocol.ActorInfo{State: tc.last}
			if tc.refused != 0 {
				b.revertErr = &BridgeError{StatusCode: tc.refused, Message: "refused"}
			}
			h := startTestHarness(t, b, "")
			h.loadActor()
			h.prompt(2, actorSession, tc.text)
			stop, updates := h.outcome(2)
			if failed := strings.HasPrefix(stop, "error: "); failed != (tc.refused == http.StatusBadGateway) {
				t.Errorf("%+v: the prompt ends with %q", tc, stop)
			}
			if got := agentText(t, updates); !strings.Contains(got, tc.says) {
				t.Errorf("%+v: the user reads %q", tc, got)
			}
			if got := strings.Join(b.did(), "; "); got != tc.did {
				t.Errorf("%+v: the bridge got %q", tc, got)
			}
		})
	}
}

func TestRevertNeedsACrashedThread(t *testing.T) {
	const reverted = "### Substrate Actor Reverted (`ksess-1`)"
	for _, tc := range []struct {
		actor *protocol.ActorInfo
		says  string
	}{
		{&protocol.ActorInfo{State: "RUNNING"}, "Nothing changed: `ksess-1` is in state `RUNNING`."},
		{&protocol.ActorInfo{Error: "down"}, "Nothing changed: `ksess-1` is in state `unknown`."},
		{nil, "Nothing changed: `ksess-1` is in state `ready`."},
		{&protocol.ActorInfo{State: "CRASHED"}, reverted},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newMockBridge()
			h := startTestHarness(t, b, "")
			session := h.newSession()
			h.prompt(2, session, "go")
			h.outcome(2)
			b.details["ksess-1"].Actor = tc.actor
			h.prompt(3, session, "/ate-status")
			_, status := h.outcome(3)
			h.prompt(4, session, "/ate-revert")
			_, updates := h.outcome(4)
			crashed := tc.says == reverted
			if got := agentText(t, updates); !strings.HasPrefix(got, tc.says) || slices.Contains(b.did(), "revert thread ksess-1") != crashed {
				t.Errorf("actor %+v: the user reads %q, want %q; the bridge got %q", tc.actor, got, tc.says, b.did())
			}
			if got := agentText(t, status); strings.Contains(got, "run `/ate-revert`") != crashed {
				t.Errorf("actor %+v: the status is %q", tc.actor, got)
			}
		})
	}
}

// T3 Code counts the notes of an answered prompt as read, so they wait for a turn that ends well.
func TestNotesWaitForATurn(t *testing.T) {
	const newNote = "<external_diagnostics>no errors</external_diagnostics>"
	const both = appNote + "\n\n" + newNote + "\n\n"
	refused := protocol.TurnEvent{Type: protocol.EventDone, StopReason: protocol.StopRefusal}
	synctest.Test(t, func(t *testing.T) {
		b := newMockBridge()
		b.addActor("RUNNING", true)
		h := startTestHarness(t, b, "")
		h.loadActor()
		for id, step := range []struct {
			blocks []ContentBlock
			turn   func(context.Context, string, protocol.TurnRequest, func(protocol.TurnEvent) error) error
			want   string
		}{
			{texts(appNote, "status", aboutT3), nil, ""},
			{texts(newNote, "history"), nil, ""},
			{texts("go"), play(func(context.Context) error { return &BridgeError{StatusCode: http.StatusBadGateway} }), both + "go"},
			{texts("go"), play(nil, refused), both + "go"},
			{texts("/ate-steer go on"), nil, both + "go on"},
			{texts("more"), nil, "more"},
		} {
			b.turnCalls, b.runTurnFn = nil, step.turn
			h.sendRequest(10+id, MethodSessionPrompt, SessionPromptParams{SessionID: actorSession, Prompt: step.blocks})
			h.outcome(10 + id)
			if got := strings.TrimPrefix(strings.Join(b.did(), "; "), "turn: "); got != step.want {
				t.Errorf("prompt %d: the agent got %q, want %q", id, got, step.want)
			}
		}
	})
}

func TestActorGetsNotesAndImages(t *testing.T) {
	image := []ContentBlock{{Type: "image", Data: "aGk="}}
	for _, tc := range []struct {
		name   string
		blocks []ContentBlock
		want   string
		images int
	}{
		{"the first message", texts(appNote, firstMessage("fix it"), aboutT3), appNote + "\n\nfix it", 0},
		{"a word with an image", slices.Concat(texts("status"), image, texts(aboutT3)), "status", 1},
		{"a slash command with an image", slices.Concat(texts("/ate-status"), image, texts(aboutT3)), "/ate-status", 1},
		{"only an image", slices.Concat(image, texts(aboutT3)), "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newMockBridge()
				b.addActor("RUNNING", true)
				h := startTestHarness(t, b, "")
				h.loadActor()
				h.sendRequest(2, MethodSessionPrompt, SessionPromptParams{SessionID: actorSession, Prompt: tc.blocks})
				h.outcome(2)
				if len(b.turnCalls) != 1 {
					t.Fatalf("the agent got %d turns", len(b.turnCalls))
				}
				if req := b.turnCalls[0].req; req.Text != tc.want || len(req.Images) != tc.images || !req.InterruptActive {
					t.Errorf("the agent got %+v, want %q and %d images", req, tc.want, tc.images)
				}
			})
		})
	}
}

func TestActorLoadSaysThatTheHistoryIsMissing(t *testing.T) {
	for _, interactive := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			b := &hookBridge{mockBridge: newMockBridge()}
			b.addActor("RUNNING", interactive)
			b.getHistory = func(context.Context) error {
				return &BridgeError{StatusCode: http.StatusServiceUnavailable, Message: "down"}
			}
			got := startTestHarness(t, b, "").loadActor()
			overview, note, said := strings.Cut(got, "\n\n**History unavailable** ")
			if said != interactive || said && note != "(bridge error (503): down). Use `/ate-history` to try again." || !strings.HasPrefix(overview, "### Substrate Actor") {
				t.Errorf("interactive %v: the user reads %q", interactive, got)
			}
		})
	}
}

type workflowBridge struct {
	*mockBridge
	keys   []string
	steer  protocol.WorkflowSteerRequest
	decide protocol.WorkflowDecideRequest
}

// update refuses a key that it knows. The workflow accepts it again, but does nothing with the update.
func (b *workflowBridge) update(key *string) (*protocol.WorkflowUpdateResponse, error) {
	if *key == "" || slices.Contains(b.keys, *key) {
		return nil, &BridgeError{StatusCode: http.StatusConflict, Message: "key " + *key}
	}
	b.keys, *key = append(b.keys, *key), ""
	return &protocol.WorkflowUpdateResponse{Accepted: true, Revision: 4}, nil
}

func (b *workflowBridge) DescribeWorkflow(context.Context, string) (*protocol.WorkflowStatusResponse, error) {
	return &protocol.WorkflowStatusResponse{}, nil
}

func (b *workflowBridge) SteerWorkflow(_ context.Context, req protocol.WorkflowSteerRequest) (*protocol.WorkflowUpdateResponse, error) {
	resp, err := b.update(&req.IdempotencyKey)
	b.steer = req
	return resp, err
}

func (b *workflowBridge) DecideWorkflow(_ context.Context, req protocol.WorkflowDecideRequest) (*protocol.WorkflowUpdateResponse, error) {
	resp, err := b.update(&req.IdempotencyKey)
	b.decide = req
	return resp, err
}

// A workflow refuses an update that does not name its revision and its pushed head.
func TestWorkflowUpdatesNameRevisionAndHead(t *testing.T) {
	for _, tc := range []struct {
		args             string
		revision         int64
		head             string
		message          string
		decision, reason string
	}{
		{"wi/1 stop it now", 0, "", "stop it now", "stop", "it now"},
		{"wi/1\nstop", 0, "", "stop", "stop", ""},
		{"wi/1 rev=0 stop", 0, "", "stop", "stop", ""},
		{"wi/1 rev=12 head=0123abcd stop  two\n lines", 12, "0123abcd", "stop  two\n lines", "stop", "two\n lines"},
		{"wi/1 HEAD=0123ABCD Rev=3 Stop", 3, "0123abcd", "Stop", "Stop", ""},
		{"wi/1 rev=0 rev=3 is wrong", 0, "", "rev=3 is wrong", "rev=3", "is wrong"},
		{"wi/1 head=0123abcd head= is empty", 0, "0123abcd", "head= is empty", "head=", "is empty"},
		{"wi/1 head=0123abcd rev=2 x=1 rev=5", 2, "0123abcd", "x=1 rev=5", "x=1", "rev=5"},
		{"wi/1 head for the exit", 0, "", "head for the exit", "head", "for the exit"},
		{"wi/1 rev it up", 0, "", "rev it up", "rev", "it up"},
		{args: ""},
		{args: "wi/1"},
		{args: "wi/1 rev=3"},
		{args: "wi/1 rev=x stop"},
		{args: "wi/1 rev=-1 stop"},
	} {
		t.Run(tc.args, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := &workflowBridge{mockBridge: newMockBridge()}
				h := startTestHarness(t, b, "")
				session := h.newSession()
				says := "- **Revision:** `4` *(the next update needs `rev=4`)*"
				wantSteer := protocol.WorkflowSteerRequest{
					WorkflowID: "wi/1", Operator: "jomcgi", ExpectedRevision: tc.revision, ExpectedHeadSHA: tc.head, Action: "steer", Message: tc.message,
				}
				wantDecide := protocol.WorkflowDecideRequest{
					WorkflowID: "wi/1", Operator: "jomcgi", ExpectedRevision: tc.revision, ExpectedHeadSHA: tc.head, Decision: tc.decision, Reason: tc.reason,
				}
				if tc.message == "" {
					says, wantSteer, wantDecide = "Usage: `/", protocol.WorkflowSteerRequest{}, protocol.WorkflowDecideRequest{}
				}
				for id, cmd := range []string{"/steer ", "/decide ", "/steer ", "/decide "} {
					h.prompt(10+id, session, cmd+tc.args)
					_, updates := h.outcome(10 + id)
					if got := agentText(t, updates); !strings.Contains(got, says) {
						t.Errorf("%s: the user reads %q, want %q", cmd, got, says)
					}
				}
				if b.steer != wantSteer {
					t.Errorf("/steer sends %+v\nwant %+v", b.steer, wantSteer)
				}
				if b.decide != wantDecide {
					t.Errorf("/decide sends %+v\nwant %+v", b.decide, wantDecide)
				}
			})
		})
	}
}
