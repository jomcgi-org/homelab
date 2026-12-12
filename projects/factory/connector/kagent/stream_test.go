package kagent

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// sseResult is one SSE event carrying a JSON-RPC result.
func sseResult(result string) string {
	return `data: {"jsonrpc":"2.0","id":"c1","result":` + result + "}\n\n"
}

func TestSubscribeFollowsATaskUntilItSettles(t *testing.T) {
	var method, accept string
	var params map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		method, params, accept = req.Method, req.Params, r.Header.Get("Accept")
		if r.URL.Path != "/agents/ns/bosun" {
			t.Errorf("path = %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(": keep-alive\n\n" +
			sseResult(`{"task":{"id":"t1","contextId":"c","status":{"state":"TASK_STATE_WORKING"},"artifacts":[{"artifactId":"a1","parts":[{"text":"Let"}]}]}}`) +
			sseResult(`{"artifactUpdate":{"taskId":"t1","append":true,"artifact":{"artifactId":"a1","parts":[{"text":" me"}]}}}`) +
			sseResult(`{"artifactUpdate":{"taskId":"t1","artifact":{"artifactId":"tool","parts":[{"data":{"id":"x"}}]}}}`) +
			"event: message\r\ndata: {\"jsonrpc\":\"2.0\",\"id\":\"c1\",\r\ndata: \"result\":{\"artifactUpdate\":{\"taskId\":\"t1\",\"artifact\":{\"artifactId\":\"a2\",\"parts\":[{\"text\":\"\\n\\nHi\"}]}}}}\r\n\r\n" +
			sseResult(`{"statusUpdate":{"taskId":"t1","status":{"state":"TASK_STATE_COMPLETED"}}}`) +
			sseResult(`{"task":{"id":"t1","contextId":"c","status":{"state":"TASK_STATE_COMPLETED","message":{"messageId":"m","role":"ROLE_AGENT","parts":[{"text":"Hi"}]}}}}`) +
			sseResult(`{"artifactUpdate":{"taskId":"t1","artifact":{"artifactId":"late","parts":[{"text":"never read"}]}}}`)))
	}))
	defer srv.Close()
	c := &A2A{BaseURL: srv.URL + "/", HTTP: srv.Client()}
	var text TextOf
	var seen []string
	task, err := c.Subscribe(t.Context(), AgentRef{Namespace: "ns", Name: "bosun"}, "t1", func(e StreamEvent) {
		if text.Add(e) {
			seen = append(seen, text.Text())
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if method != "SubscribeToTask" || params["id"] != "t1" || accept != "text/event-stream" {
		t.Errorf("request = %s %v accept %q", method, params, accept)
	}
	if task.Status.State != StateCompleted || task.Status.Message.Parts[0].Text != "Hi" {
		t.Errorf("task = %+v", task.Status)
	}
	want := []string{"Let", "Let me", "Let me\n\nHi"}
	if strings.Join(seen, "|") != strings.Join(want, "|") {
		t.Errorf("text = %q, want %q", seen, want)
	}
}

func TestSubscribeFailures(t *testing.T) {
	tests := []struct {
		name, contentType, body string
		want                    error
		wantText                string
	}{
		{name: "refused before the stream", contentType: "application/json", body: `{"jsonrpc":"2.0","id":"c1","error":{"code":-32001,"message":"task not found"}}`, want: ErrTaskNotFound},
		{name: "ended before the task settled", contentType: "text/event-stream", body: sseResult(`{"statusUpdate":{"taskId":"t1","status":{"state":"TASK_STATE_WORKING"}}}`), want: ErrStreamEnded},
		{name: "an error event", contentType: "text/event-stream", body: `data: {"jsonrpc":"2.0","id":"c1","error":{"code":-32603,"message":"boom"}}` + "\n\n", wantText: "rpc -32603"},
		{name: "a malformed event", contentType: "text/event-stream", body: "data: {\n\n", wantText: "decode task stream event"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", test.contentType)
				_, _ = w.Write([]byte(test.body))
			}))
			defer srv.Close()
			c := &A2A{BaseURL: srv.URL, HTTP: srv.Client()}
			_, err := c.Subscribe(t.Context(), AgentRef{Namespace: "ns", Name: "bosun"}, "t1", nil)
			if test.want != nil && !errors.Is(err, test.want) {
				t.Fatalf("err = %v, want %v", err, test.want)
			}
			if test.wantText != "" && (err == nil || !strings.Contains(err.Error(), test.wantText)) {
				t.Fatalf("err = %v, want %q", err, test.wantText)
			}
		})
	}
}

// A stream that goes silent ends with ErrStreamIdle, so the caller polls.
func TestSubscribeGivesUpOnASilentStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sseResult(`{"statusUpdate":{"taskId":"t1","status":{"state":"TASK_STATE_WORKING"}}}`)))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	c := &A2A{BaseURL: srv.URL, HTTP: srv.Client(), StreamIdle: 100 * time.Millisecond}
	start := time.Now()
	_, err := c.Subscribe(t.Context(), AgentRef{Namespace: "ns", Name: "bosun"}, "t1", nil)
	if !errors.Is(err, ErrStreamIdle) {
		t.Fatalf("err = %v, want ErrStreamIdle", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("gave up after %s", took)
	}
}

func FuzzReadTaskStream(f *testing.F) {
	terminal := sseResult(`{"task":{"id":"t1","status":{"state":"TASK_STATE_COMPLETED"}}}`)
	f.Add(terminal)
	f.Add(": oversized comment")
	f.Add(strings.TrimSuffix(terminal, "\n"))
	f.Add(sseResult(`{"statusUpdate":{"taskId":"t1","status":{"state":"TASK_STATE_COMPLETED"}}}`))
	f.Add("data: {}\n\n")
	f.Fuzz(func(t *testing.T, input string) {
		read := func(s string) (*Task, error) {
			return readTaskStream(strings.NewReader(s), nil)
		}
		if input == ": oversized comment" {
			// The first line exactly fills the budget. The next line crosses it.
			_, err := read(strings.Repeat(":", maxResponseBytes-1) + "\n:\n")
			if !errors.Is(err, ErrResponseTooLarge) {
				t.Fatalf("oversized stream returned %v", err)
			}
			return
		}
		task, err := read(input)
		if err == nil && (task == nil || !Terminal(task.Status.State)) {
			t.Fatal("success without settled task")
		}
		if input == terminal && err != nil {
			t.Fatalf("complete task returned %v", err)
		}
		if len(input) > maxResponseBytes/8 {
			return
		}
		msg, _ := json.Marshal(input)
		if _, err := read("data: {\"error\":null," + strings.TrimPrefix(terminal, "data: {")); err == nil {
			t.Fatal("accepted null RPC error")
		}
		if _, err := read("data: {\"error\":{\"message\":" + string(msg) + "},\"result\":{\"task\":{\"status\":{\"state\":\"TASK_STATE_COMPLETED\"}}}}\n\n"); err == nil {
			t.Fatal("accepted RPC error")
		}
		for _, partial := range []string{sseResult(`{"statusUpdate":{"taskId":` + string(msg) + `}}`), strings.TrimSuffix(terminal, "\n")} {
			if _, err := read(partial); !errors.Is(err, ErrStreamEnded) {
				t.Fatalf("unfinished stream returned %v", err)
			}
		}
	})
}

func TestStreamTaskStateBoundaries(t *testing.T) {
	for _, tc := range []struct {
		state               string
		terminal, quiescent bool
	}{
		{StateCompleted, true, true},
		{StateCanceled, true, true},
		{StateFailed, true, true},
		{StateRejected, true, true},
		{StateInputRequired, false, true},
		{StateAuthRequired, false, true},
		{StateWorking, false, false},
		{StateSubmitted, false, false},
		{"", false, false},
		{"future", false, false},
	} {
		t.Run(tc.state, func(t *testing.T) {
			frame := sseResult(`{"task":{"status":{"state":"` + tc.state + `"}}}`)
			task, err := readTaskStream(strings.NewReader(frame), nil)
			if tc.terminal {
				if err != nil || task == nil || task.Status.State != tc.state {
					t.Fatalf("terminal snapshot = %+v, %v", task, err)
				}
			} else if task != nil || !errors.Is(err, ErrStreamEnded) {
				t.Fatalf("unfinished stream = %+v, %v", task, err)
			}
			if got := Quiescent(tc.state); got != tc.quiescent {
				t.Errorf("Quiescent(%q) = %t", tc.state, got)
			}
		})
	}
}

func TestSparseArtifactUpdates(t *testing.T) {
	var text TextOf
	for _, tc := range []struct {
		frame, want string
		changed     bool
	}{
		{`{"task":{"artifacts":[null,{},{"artifactId":"a","parts":[{"text":"draft"}]}]}}`, "draft", true},
		{`{"artifactUpdate":{"append":true}}`, "draft", false},
		{`{"artifactUpdate":{"artifact":{"artifactId":"a"}}}`, "", true},
	} {
		var event StreamEvent
		if err := json.Unmarshal([]byte(tc.frame), &event); err != nil {
			t.Fatal(err)
		}
		if changed := text.Add(event); changed != tc.changed || text.Text() != tc.want {
			t.Fatalf("%s: text %q, changed %t", tc.frame, text.Text(), changed)
		}
	}
}

func TestStreamErrorPrecedesTerminalResult(t *testing.T) {
	frame := "data: " + `{"result":{"task":{"status":{"state":"TASK_STATE_COMPLETED"}}},` + "\r\ndata: " + `"error":{"code":-32001,"message":"gone"}}` + "\r\n\r\n"
	task, err := readTaskStream(strings.NewReader(frame), func(StreamEvent) { t.Fatal("delivered result from error frame") })
	if task != nil || !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("error frame = %+v, %v", task, err)
	}
}

func TestSessionFailureBoundaries(t *testing.T) {
	for _, tc := range []struct {
		s             Session
		crashed, gone bool
	}{
		{Session{}, false, false},
		{Session{State: RuntimeFailed, Operation: OperationNone}, false, false},
		{Session{State: RuntimeReady, Operation: OperationRevert}, false, false},
		{Session{State: RuntimeFailed, Operation: OperationRevert}, true, false},
		{Session{State: RuntimeDeleting, FailureReason: ReasonRuntimeCrashed}, true, true},
		{Session{State: RuntimeDeleted}, false, true},
	} {
		if tc.s.Crashed() != tc.crashed || tc.s.Gone() != tc.gone {
			t.Errorf("%+v: crashed %t, gone %t", tc.s, tc.s.Crashed(), tc.s.Gone())
		}
	}
}
