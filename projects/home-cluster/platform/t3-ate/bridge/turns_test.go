package bridge

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

func (f *fakeArtifacts) ListGrants(_ context.Context, atespace, actorName string) ([]GrantRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []GrantRef
	for ref, turn := range f.turns {
		space, name, _ := strings.Cut(ref, "/")
		if space == atespace && (name == actorName || actorName == "" && !turn.ended()) {
			out = append(out, GrantRef{TurnID: turn.Grant.TurnID, WorkflowID: turn.Grant.WorkflowID, ActorName: name, State: turn.Grant.State})
		}
	}
	return out, f.readErr
}

func (f *fakeArtifacts) GetTurn(ctx context.Context, turnID string) (*TurnStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, turn := range f.turns {
		if turn.Grant.TurnID == turnID {
			cp := *turn
			return &cp, ctx.Err()
		}
	}
	return nil, ErrNotFound
}

func (f *fakeArtifacts) OpenInput(ctx context.Context, turnID, name string) (io.ReadCloser, error) {
	return f.OpenBlob(ctx, turnID, name)
}

func (f *fakeArtifacts) OpenBlob(_ context.Context, turnID, name string) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, ok := f.files[turnID+"/"+name]
	if !ok {
		return nil, ErrNotFound
	}
	return io.NopCloser(strings.NewReader(body)), nil
}

// commit ends a turn as turn-agent does.
func (f *fakeArtifacts) commit(ref, transcript string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	turn := f.turns[ref]
	turn.Grant.State, turn.Committed, turn.Outcome = "committed", true, "succeeded"
	f.files[turn.Grant.TurnID+"/"+transcriptBlob] = transcript
}

func zipped(lines ...string) string {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	fmt.Fprint(w, strings.Join(lines, "\n"))
	w.Close()
	return b.String()
}

const coderActor = "factory-r-homelab/turn-0123456789abcdef-g1"

// coderTurn is the active turn of a factory coder.
func coderTurn(interactive bool) *fakeArtifacts {
	turn := &TurnStatus{}
	turn.Grant.TurnID, turn.Grant.State = "t-1", "active"
	turn.Grant.WorkflowID, turn.Grant.Role = "wi/homelab/HOME/HOME-7", "coder"
	turn.Grant.Assignment.Interactive = interactive
	return &fakeArtifacts{
		turns: map[string]*TurnStatus{coderActor: turn},
		files: map[string]string{"t-1/prompt.md": "Issue HOME-7\n"},
	}
}

func turnService(t *testing.T, art *fakeArtifacts, ateCtl *fakeAte) *Service {
	t.Helper()
	svc, err := NewService(testConfig(), nil, &DirectATETurnRunner{Artifacts: art}, ateCtl, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

var claudeTranscript = zipped(
	`{"type":"system","subtype":"init","session_id":"s"}`,
	`{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"hm"},{"type":"text","text":"I read the code."},{"type":"tool_use","id":"a","name":"Bash","input":{"command":"ls"}}]}}`,
	`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"a","content":[{"type":"text","text":"x.go"}]},{"type":"text","text":"a reminder of the CLI"}]}}`,
	`{"type":"assistant","parent_tool_use_id":"b","message":{"content":[{"type":"text","text":"a subagent"}]}}`,
	`{"type":"assistant","message":{"content":[{"type":"text","text":"Done."}]}}`,
	`{"type":"result","result":"Done."}`,
)

func texts(history protocol.HistoryResponse) []string {
	var out []string
	for _, m := range history.Messages {
		out = append(out, m.Role+": "+m.Text)
	}
	return out
}

func TestActorNamesItsTurn(t *testing.T) {
	const space = "factory-r-homelab"
	coder := strings.TrimPrefix(coderActor, space+"/")
	ateCtl := &fakeAte{actors: map[string][]protocol.ActorInfo{space: {
		{Atespace: space, Name: coder, State: "RUNNING"},
		{Atespace: space, Name: "turn-ffffffffffffffff-g1", State: "RUNNING"},
		{Atespace: space, Name: "seed-0", State: "RUNNING"},
		{Atespace: space, Name: "session-1", State: "SUSPENDED"},
	}}}
	art := coderTurn(false)
	h := Handler(turnService(t, art, ateCtl))
	get := func(path string, code int, out any) {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != code {
			t.Fatalf("%s: HTTP %d %s, want %d", path, rec.Code, rec.Body, code)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}

	var list protocol.ActorsResponse
	get("/v1/actors?atespace="+space, http.StatusOK, &list)
	got := map[string]string{}
	for _, a := range list.Actors {
		got[a.Name] = a.TurnID
	}
	if want := map[string]string{coder: "t-1", "turn-ffffffffffffffff-g1": "", "seed-0": "", "session-1": ""}; !reflect.DeepEqual(got, want) {
		t.Errorf("turns of the list = %v, want %v", got, want)
	}

	path := "/v1/actors/" + coderActor
	for _, state := range []string{"RUNNING", protocol.ActorStateDeleted} {
		var detail protocol.ActorDetailResponse
		get(path, http.StatusOK, &detail)
		if detail.State != state || detail.Name != coder || detail.TurnID != "t-1" || detail.WorkflowID != "wi/homelab/HOME/HOME-7" || detail.Role != "coder" {
			t.Errorf("detail = %+v, want the turn of a %s actor", detail.ActorSummary, state)
		}
		// Factory v2 deletes the actor after the commit.
		art.commit(coderActor, claudeTranscript)
		ateCtl.gone = []string{coderActor, space + "/turn-9-g1", space + "/session-1"}
	}

	var refused protocol.ErrorResponse
	for _, name := range []string{"turn-9-g1", "session-1"} {
		get("/v1/actors/"+space+"/"+name, http.StatusNotFound, &refused)
		if refused.Code != "not_found" {
			t.Errorf("%s: code %q, want not_found", name, refused.Code)
		}
	}
	for _, suffix := range []string{"/history", "/watch"} {
		get("/v1/actors/"+space+"/turn-9-g1"+suffix, http.StatusNotFound, &refused)
		get("/v1/actors/elsewhere/turn-1-g1"+suffix, http.StatusForbidden, &refused)
	}
	// The bridge cannot tell whether the actor had a turn. "Not found" would
	// settle the thread for good, without its transcript.
	art.readErr = ErrUnavailable
	get(path, http.StatusServiceUnavailable, &refused)
	get("/v1/actors/"+space+"/session-1", http.StatusNotFound, &refused)
}

func TestActorHistoryOnlyGrows(t *testing.T) {
	space, name, _ := strings.Cut(coderActor, "/")
	for _, interactive := range []bool{false, true} {
		t.Run(fmt.Sprintf("interactive=%v", interactive), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				art := coderTurn(interactive)
				art.streamFn = func(ctx context.Context, _ string, onEvent func(protocol.TurnEvent) error) error {
					if !interactive {
						t.Error("the bridge opened the stream of a turn that sends no events")
					}
					if err := onEvent(protocol.TurnEvent{Type: protocol.EventText, Text: "I read the code."}); err != nil {
						return err
					}
					<-ctx.Done() // the agent works on
					return ctx.Err()
				}
				svc := turnService(t, art, &fakeAte{})
				read := func() []string {
					t.Helper()
					history, err := svc.GetActorHistory(t.Context(), space, name)
					if err != nil {
						t.Fatal(err)
					}
					return texts(history)
				}
				want := []string{"user: Issue HOME-7", "agent: I read the code.", "agent: Done."}
				active := want[:1]
				if interactive {
					active = want[:2]
				}
				if got := read(); !slices.Equal(got, active) {
					t.Errorf("active turn: %q, want %q", got, active)
				}
				art.commit(coderActor, claudeTranscript)
				if got := read(); !slices.Equal(got, want) {
					t.Errorf("committed turn: %q, want %q", got, want)
				}
				delete(art.files, "t-1/"+transcriptBlob)
				if got := read(); !slices.Equal(got, want[:1]) {
					t.Errorf("turn without a transcript: %q, want %q", got, want[:1])
				}
			})
		})
	}
}

func TestWatchActorShowsTheTurnToItsEnd(t *testing.T) {
	space, name, _ := strings.Cut(coderActor, "/")
	text := protocol.TurnEvent{Type: protocol.EventText, Text: "live"}
	transcript := []string{"thought hm", "text I read the code.", "tool_call Bash", "tool_result x.go", "text Done."}
	for _, tc := range []struct {
		name        string
		interactive bool
		commitAfter time.Duration
		sends       []protocol.TurnEvent
		closes      bool // at the end of the turn
		want        []string
		wantErr     error
	}{
		{name: "ended", want: transcript},
		{name: "ends without live events", commitAfter: time.Minute, want: transcript},
		{name: "live", interactive: true, commitAfter: time.Minute, sends: []protocol.TurnEvent{text, {Type: protocol.EventDone}}, want: []string{"text live"}},
		{name: "live without the last event", interactive: true, commitAfter: time.Minute, sends: []protocol.TurnEvent{text}, want: []string{"text live"}},
		{name: "live events lost", interactive: true, commitAfter: time.Minute, want: transcript},
		{name: "only the last event", interactive: true, commitAfter: time.Minute, sends: []protocol.TurnEvent{{Type: protocol.EventDone}}, want: transcript},
		{name: "stream breaks", interactive: true, commitAfter: time.Minute, sends: []protocol.TurnEvent{text}, closes: true, want: []string{"text live"}, wantErr: ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				art := coderTurn(tc.interactive)
				art.streamFn = func(ctx context.Context, _ string, onEvent func(protocol.TurnEvent) error) error {
					for _, ev := range tc.sends {
						if err := onEvent(ev); err != nil || ev.Type == protocol.EventDone {
							return err
						}
					}
					if tc.closes {
						return nil
					}
					<-ctx.Done()
					return ctx.Err()
				}
				if tc.commitAfter == 0 {
					art.commit(coderActor, claudeTranscript)
				} else {
					time.AfterFunc(tc.commitAfter, func() { art.commit(coderActor, claudeTranscript) })
				}
				var got []string
				ends := 0
				start := time.Now()
				err := turnService(t, art, &fakeAte{}).WatchActor(t.Context(), space, name, func(ev protocol.TurnEvent) error {
					switch ev.Type {
					case protocol.EventStarted, protocol.EventPhase:
					case protocol.EventDone:
						ends++
					case protocol.EventToolCall:
						got = append(got, ev.Type+" "+ev.ToolName)
					case protocol.EventToolResult:
						got = append(got, fmt.Sprint(ev.Type, " ", ev.ToolOutput))
					default:
						got = append(got, ev.Type+" "+ev.Text)
					}
					return nil
				})
				if !errors.Is(err, tc.wantErr) || (err == nil) != (ends == 1) {
					t.Errorf("error %v after %d done events, want %v", err, ends, tc.wantErr)
				}
				if !slices.Equal(got, tc.want) {
					t.Errorf("events = %q, want %q", got, tc.want)
				}
				if late := time.Since(start) - tc.commitAfter; late > turnPollInterval {
					t.Errorf("the watch ended %s after the turn", late)
				}
			})
		})
	}
}

func TestWatchActorStopsWithItsCaller(t *testing.T) {
	space, name, _ := strings.Cut(coderActor, "/")
	for _, interactive := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			art := coderTurn(interactive)
			art.streamFn = func(ctx context.Context, _ string, _ func(protocol.TurnEvent) error) error {
				<-ctx.Done()
				return ctx.Err()
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			if err := turnService(t, art, &fakeAte{}).WatchActor(ctx, space, name, func(protocol.TurnEvent) error { return nil }); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("interactive=%v: error %v, want the deadline of the caller", interactive, err)
			}
		})
	}
}

func TestDecodeTranscript(t *testing.T) {
	decode := func(blob string) (out []protocol.TurnEvent, err error) {
		err = decodeTranscript(strings.NewReader(blob), "t-1", func(ev protocol.TurnEvent) error {
			out = append(out, ev)
			return nil
		})
		return out, err
	}
	got, err := decode(zipped(
		`{"type":"thread.started","thread_id":"s"}`,
		`{"type":"item.completed","item":{"id":"0","type":"reasoning","text":"hm"}}`,
		`{"type":"item.started","item":{"id":"1","type":"command_execution","command":"ls","status":"in_progress"}}`,
		`{"type":"item.completed","item":{"id":"1","type":"command_execution","command":"ls","aggregated_output":"`+strings.Repeat("é", maxToolText)+`","status":"failed"}}`,
		``,
		`{"type":"assistant","message":"another shape"}`,
		`{"type":"item.completed","item":{"id":"2","type":"agent_message","text":"`+strings.Repeat("x", maxTranscriptLine)+`"}}`,
		`plain text`,
		`{"type":"item.completed","item":{"id":"3","type":"agent_message","text":"Done."}}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	want := []protocol.TurnEvent{
		{Type: protocol.EventThought, TaskID: "t-1", Text: "hm"},
		{Type: protocol.EventToolCall, TaskID: "t-1", ToolCallID: "1", ToolName: "command_execution", ToolStatus: protocol.ToolStatusInProgress, ToolInput: json.RawMessage(`"ls"`)},
		{Type: protocol.EventToolResult, TaskID: "t-1", ToolCallID: "1", ToolName: "command_execution", ToolStatus: protocol.ToolStatusFailed, ToolOutput: strings.Repeat("é", maxToolText/2) + "…"},
		{Type: protocol.EventText, TaskID: "t-1", Text: "plain text"},
		{Type: protocol.EventText, TaskID: "t-1", Text: "Done."},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("events = %+v\nwant %+v", got, want)
	}
	if _, err := decode(claudeTranscript[:len(claudeTranscript)-12]); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("a cut transcript: %v", err)
	}
	if _, err := decode("no gzip"); err == nil {
		t.Error("a transcript without gzip gives no error")
	}
}
