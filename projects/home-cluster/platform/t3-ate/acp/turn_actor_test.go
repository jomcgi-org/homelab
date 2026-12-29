package acp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

func turnActor(state string) protocol.ActorSummary {
	return protocol.ActorSummary{
		ActorInfo:  protocol.ActorInfo{Atespace: "factory-r-homelab", Name: "turn-1-g1", State: state},
		TurnID:     "t-1",
		TurnState:  "active",
		WorkflowID: "wi/homelab/HOME/HOME-7",
		Role:       "coder",
	}
}

func TestSessionListLeavesOutForkSeeds(t *testing.T) {
	mb := newMockBridge()
	seed := turnActor("RUNNING")
	seed.Name, seed.TurnID = "seed-0", ""
	mb.actorsResp = &protocol.ActorsResponse{Actors: []protocol.ActorSummary{seed, turnActor("RUNNING")}}
	h := startTestHarness(t, mb, "")
	h.sendRequest(1, MethodSessionList, map[string]any{})
	resp, _ := h.readUntilResponse("1")
	var res SessionListResult
	if err := json.Unmarshal(resp.Result, &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Sessions) != 1 || res.Sessions[0].SessionID != "actor:factory-r-homelab/turn-1-g1" {
		t.Errorf("sessions = %+v, want only the actor of the turn", res.Sessions)
	}
}

// T3 Code imports a session only if initialize names all three capabilities.
// It reads the JSON, so an omitted empty object counts as missing.
func TestInitializeNamesLoadListAndResume(t *testing.T) {
	h := startTestHarness(t, newMockBridge(), "")
	h.sendRequest(1, MethodInitialize, map[string]any{"protocolVersion": 1})
	resp, _ := h.readUntilResponse("1")
	var res struct {
		AgentCapabilities struct {
			LoadSession         bool                       `json:"loadSession"`
			SessionCapabilities map[string]json.RawMessage `json:"sessionCapabilities"`
		} `json:"agentCapabilities"`
	}
	if err := json.Unmarshal(resp.Result, &res); err != nil {
		t.Fatal(err)
	}
	caps := res.AgentCapabilities
	if !caps.LoadSession || string(caps.SessionCapabilities["list"]) != "{}" || string(caps.SessionCapabilities["resume"]) != "{}" {
		t.Errorf("initialize = %s", resp.Result)
	}
}

func TestTurnActorSession(t *testing.T) {
	const (
		ref     = "factory-r-homelab/turn-1-g1"
		session = "actor:" + ref
	)
	for _, state := range []string{"RUNNING", ActorStateDeleted} {
		t.Run(state, func(t *testing.T) {
			mb := newMockBridge()
			mb.actorDetails = map[string]*protocol.ActorDetailResponse{ref: {ActorSummary: turnActor(state)}}
			mb.histories[ref] = &protocol.HistoryResponse{SessionID: "t-1", Messages: []protocol.HistoryMessage{
				{Role: "user", Text: "Issue HOME-7"},
				{Role: "agent", Text: "I read the code."},
				{Role: "agent", Text: "Done."},
			}}
			h := startTestHarness(t, mb, "")
			h.sendRequest(1, MethodSessionLoad, map[string]any{"sessionId": session, "cwd": "/w"})
			resp, notes := h.readUntilResponse("1")
			if resp.Error != nil {
				t.Fatalf("session/load: %+v", resp.Error)
			}
			var replay, ids []string
			for _, n := range notes {
				_, u := decodeUpdate(t, n)
				id, _ := u["messageId"].(string)
				ids = append(ids, id)
				content, _ := u["content"].(map[string]any)
				text, _ := content["text"].(string)
				replay = append(replay, text)
			}
			if len(replay) != 4 || !slices.Equal(replay[1:], []string{"Issue HOME-7", "I read the code.", "Done."}) {
				t.Fatalf("replay = %q", replay)
			}
			for _, want := range []string{"`t-1` (coder, active)", "`/steer wi/homelab/HOME/HOME-7 <message>`"} {
				if !strings.Contains(replay[0], want) {
					t.Errorf("the overview has no %s:\n%s", want, replay[0])
				}
			}
			// T3 Code joins two messages of the agent that have no ID of their own.
			if !slices.Equal(ids, []string{"", "history-0", "history-1", "history-2"}) {
				t.Errorf("message IDs = %q", ids)
			}
			_ = h.readMessage() // available_commands_update

			ask := func(id int, text string) string {
				t.Helper()
				h.prompt(id, session, text)
				_, updates := h.outcome(id)
				return agentText(t, updates)
			}
			if got := ask(2, "history 1"); !strings.Contains(got, "Done.") || strings.Contains(got, "I read the code.") {
				t.Errorf("history 1 gives %q", got)
			}
			if got := ask(3, "/ate-watch"); got != "watching" || !slices.Equal(mb.watchCalls, []string{ref}) {
				t.Errorf("watch gives %q from %q", got, mb.watchCalls)
			}
			if state == "RUNNING" {
				if got := ask(4, "use the other API"); got != ref+" ask use the other API" || len(mb.turnCalls) != 0 {
					t.Errorf("mesh response = %q", got)
				}
			} else if got := ask(4, "use the other API"); !strings.Contains(got, "did not get this message") || !strings.Contains(got, "/steer wi/homelab/HOME/HOME-7") || len(mb.turnCalls) != 0 {
				t.Errorf("a message gives %q and %d turns", got, len(mb.turnCalls))
			}
		})
	}
}

func TestSessionLoadWithoutTheTranscript(t *testing.T) {
	mb := newMockBridge()
	mb.actorDetails = map[string]*protocol.ActorDetailResponse{"factory-r-homelab/turn-1-g1": {ActorSummary: turnActor("RUNNING")}}
	h := startTestHarness(t, mb, "")
	h.sendRequest(1, MethodSessionLoad, map[string]any{"sessionId": "actor:factory-r-homelab/turn-1-g1", "cwd": "/w"})
	resp, notes := h.readUntilResponse("1")
	if resp.Error != nil || len(notes) != 1 {
		t.Fatalf("session/load: error %+v and %d updates, want the overview", resp.Error, len(notes))
	}
	if _, u := decodeUpdate(t, notes[0]); !strings.Contains(string(mustJSON(t, u)), "History unavailable") {
		t.Errorf("overview = %v", u)
	}
	_ = h.readMessage() // available_commands_update
}

func TestHTTPClientReadsTheTurnOfAnActor(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/actors/space/turn-1-g1/history":
			_, _ = w.Write([]byte(`{"sessionId":"t-1","messages":[{"role":"agent","text":"Done."}]}`))
		case "GET /v1/actors/space/turn-1-g1/watch":
			_, _ = w.Write([]byte("data: {\"type\":\"text\",\"text\":\"live\"}\n\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client, err := NewHTTPClient(ClientConfig{BridgeURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	history, err := client.GetActorHistory(t.Context(), "space", "turn-1-g1")
	if err != nil || history.SessionID != "t-1" || len(history.Messages) != 1 {
		t.Errorf("history = %+v, %v", history, err)
	}
	var got []string
	err = client.WatchActor(t.Context(), "space", "turn-1-g1", func(ev protocol.TurnEvent) error {
		got = append(got, ev.Text)
		return nil
	})
	if err != nil || !slices.Equal(got, []string{"live"}) {
		t.Errorf("watch = %q, %v", got, err)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
