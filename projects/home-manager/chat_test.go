package homemanager

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeBroker answers each model call with the next step of a script.
type fakeBroker struct {
	*httptest.Server
	mu       sync.Mutex
	requests []modelRequest
}

func newFakeBroker(t *testing.T, step func(call int, r modelRequest) (int, string)) *fakeBroker {
	b := &fakeBroker{}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in modelRequest
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || r.URL.Path != "/api/v1/chat/completions" {
			t.Errorf("request to %s: %v", r.URL.Path, err)
		}
		if r.Header.Get("Authorization") != "" {
			t.Error("the app must send no credential")
		}
		b.mu.Lock()
		n := len(b.requests)
		b.requests = append(b.requests, in)
		b.mu.Unlock()
		status, body := step(n, in)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(b.Close)
	return b
}

func says(text string) (int, string) {
	raw, _ := json.Marshal(text)
	return 200, fmt.Sprintf(`{"choices":[{"message":{"role":"assistant","content":%s}}]}`, raw)
}

func calls(pairs ...string) (int, string) {
	list := []any{}
	for i := 0; i < len(pairs); i += 2 {
		list = append(list, object{
			"id": fmt.Sprintf("call-%d", i), "type": "function",
			"function": object{"name": pairs[i], "arguments": pairs[i+1]},
		})
	}
	raw, _ := json.Marshal(object{"choices": []any{object{"message": object{
		"role": "assistant", "content": nil, "tool_calls": list, "reasoning_details": []any{object{"type": "x"}},
	}}}})
	return 200, string(raw)
}

type chatReply struct {
	Messages []struct {
		Role, Content, AuthorName string
		ToolCalls                 []ToolOutcome
		BatchID                   *string
		CanUndo                   bool
	}
	Busy string
}

func TestChatAppliesAndUndoesChanges(t *testing.T) {
	var taskID string
	broker := newFakeBroker(t, func(n int, r modelRequest) (int, string) {
		last := r.Messages[len(r.Messages)-1]
		switch n {
		case 0:
			return calls("list_areas", "", "create_area", `{"name":"Loft"}`)
		case 1:
			return calls("create_tasks", `{"tasks":[
				{"title":"Clear the loft","area":"loft","effort_minutes":120,"cost_min_gbp":0,"cost_max_gbp":19.99},
				{"title":"Lay insulation","area":"Loft","blocked_by_index":0,"remind_at":"2027-06-01T09:00","due_date":null}]}`)
		case 2:
			var out struct{ Created []struct{ ID string } }
			if err := json.Unmarshal([]byte(*last.Content), &out); err != nil || len(out.Created) != 2 {
				t.Errorf("create_tasks result = %s", *last.Content)
				return says("stop")
			}
			taskID = out.Created[0].ID
			return calls("update_task", fmt.Sprintf(`{"id":%q,"owner":"anna","cost_max_gbp":null}`, taskID),
				"complete_task", `{"id":"nope"}`, "explode", `{}`, "update_task", `{"id":`)
		default:
			return says("Added two tasks.")
		}
	})
	h := newHarness(t, broker.URL+"/api/v1")
	got := call[chatReply](h, "POST", "/api/chat/messages", `{"message":"plan the loft"}`, 200)
	if len(got.Messages) != 2 || got.Busy != "" {
		t.Fatalf("messages = %+v", got)
	}
	answer := got.Messages[1]
	if answer.Content != "Added two tasks." || !answer.CanUndo || answer.BatchID == nil || len(answer.ToolCalls) != 7 {
		t.Fatalf("answer = %+v", answer)
	}
	for i, want := range []bool{true, true, true, true, false, false, false} {
		if answer.ToolCalls[i].OK != want {
			t.Errorf("tool %d = %+v", i, answer.ToolCalls[i])
		}
	}
	first := broker.requests[0]
	if first.Model != DefaultModel || first.ToolChoice != "auto" || !strings.Contains(*first.Messages[0].Content, "Friday 1 January 2027") ||
		!strings.Contains(*first.Messages[0].Content, "Kitchen") || *first.Messages[1].Content != "Joe: plan the loft" {
		t.Errorf("first request = %+v", first)
	}
	if echoed := broker.requests[1].Messages[2]; len(echoed.ToolCalls) != 2 || string(echoed.ReasoningDetails) != `[{"type":"x"}]` {
		t.Errorf("echoed message = %+v", echoed)
	}

	task := taskOf(t, h.service, taskID)
	if task.AreaName != "Loft" || task.Owner != "anna" || *task.CostMinPence != 0 || task.CostMaxPence != nil {
		t.Errorf("task = %+v", task.Task)
	}
	views, _, _ := h.service.Views(t.Context())
	for _, v := range views {
		if v.Title == "Lay insulation" && (!v.Blocked || v.RemindAt.Format(time.RFC3339) != "2027-06-01T08:00:00Z") {
			t.Errorf("insulation = %+v", v)
		}
	}
	log := must[[]Activity](t)(h.service.Activities(t.Context(), 10))
	if len(log) != 4 {
		t.Fatalf("%d log entries, want 4", len(log))
	}
	for _, a := range log {
		if a.ActorName != "Claude (for Joe)" || a.ActorSub != "sub-joe" || *a.BatchID != *answer.BatchID {
			t.Errorf("entry = %+v", a)
		}
	}

	call[object](h, "POST", "/api/activity/batch/"+*answer.BatchID+"/undo", "", 200)
	if views, areas, _ := h.service.Views(t.Context()); len(views) != 0 || len(areas) != 8 {
		t.Fatalf("after undo: %d tasks, %d areas", len(views), len(areas))
	}
	again := call[chatReply](h, "GET", "/api/chat/messages", "", 200)
	if again.Messages[1].CanUndo {
		t.Error("the undo button must go away")
	}
	if empty := call[chatReply](h, "DELETE", "/api/chat/messages", "", 200); len(empty.Messages) != 0 {
		t.Error("a new thread must be empty")
	}
}

func TestChatStopsAfterSixToolRounds(t *testing.T) {
	broker := newFakeBroker(t, func(_ int, r modelRequest) (int, string) {
		if r.ToolChoice == "none" {
			return says("That is all I found.")
		}
		return calls("list_tasks", `{}`)
	})
	h := newHarness(t, broker.URL+"/api/v1")
	got := call[chatReply](h, "POST", "/api/chat/messages", `{"message":"loop"}`, 200)
	if len(broker.requests) != maxToolRounds+1 || got.Messages[1].Content != "That is all I found." || got.Messages[1].BatchID != nil {
		t.Fatalf("%d calls, answer %+v", len(broker.requests), got.Messages[1])
	}
}

func TestChatFailures(t *testing.T) {
	h := newHarness(t, "")
	if w := h.do("POST", "/api/chat/messages", `{"message":"hi"}`, signedIn); w.Code != 503 || !strings.Contains(w.Body.String(), "AI chat not configured") {
		t.Fatalf("no broker = %d %s", w.Code, w.Body)
	}

	broker := newFakeBroker(t, func(int, modelRequest) (int, string) { return 500, `{"error":"secret detail"}` })
	h = newHarness(t, broker.URL+"/api/v1")
	w := h.do("POST", "/api/chat/messages", `{"message":"hi"}`, signedIn)
	if w.Code != 502 || strings.Contains(w.Body.String(), "secret") {
		t.Fatalf("broken broker = %d %s", w.Code, w.Body)
	}
	if got := call[chatReply](h, "GET", "/api/chat/messages", "", 200); len(got.Messages) != 0 {
		t.Fatal("a turn with no answer must leave no message")
	}
	call[object](h, "POST", "/api/chat/messages", `{"message":"  "}`, 400)

	// The model answers after one busy reply, makes a change and then fails.
	broker = newFakeBroker(t, func(n int, _ modelRequest) (int, string) {
		switch n {
		case 0:
			return 503, `{"error":"broker_busy"}`
		case 1:
			return calls("create_tasks", `{"tasks":[{"title":"Half done"}]}`)
		}
		return 500, `{}`
	})
	h = newHarness(t, broker.URL+"/api/v1")
	got := call[chatReply](h, "POST", "/api/chat/messages", `{"message":"add one"}`, 200)
	if last := got.Messages[1]; !last.CanUndo || !strings.Contains(last.Content, "lost the connection") {
		t.Fatalf("answer = %+v", last)
	}
}

func TestChatTurnOutlivesThePage(t *testing.T) {
	asked, answer := make(chan struct{}), make(chan struct{})
	broker := newFakeBroker(t, func(int, modelRequest) (int, string) {
		close(asked)
		<-answer
		return says("Late answer.")
	})
	h := newHarness(t, broker.URL+"/api/v1")
	page := httptest.NewServer(h.handler)
	defer page.Close()
	req, _ := http.NewRequest("POST", page.URL+"/api/chat/messages", strings.NewReader(`{"message":"hi"}`))
	signedIn(req)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 100 * time.Millisecond}
	if resp, err := client.Do(req); err == nil {
		resp.Body.Close()
		t.Fatal("the page must give up first")
	}
	<-asked
	if got := call[chatReply](h, "GET", "/api/chat/messages", "", 200); got.Busy != "Joe" {
		t.Fatalf("busy = %q", got.Busy)
	}
	call[object](h, "POST", "/api/chat/messages", `{"message":"me too"}`, 409)
	call[object](h, "DELETE", "/api/chat/messages", "", 409)
	close(answer)
	h.chat.Wait(t.Context())
	got := call[chatReply](h, "GET", "/api/chat/messages", "", 200)
	if got.Busy != "" || len(got.Messages) != 2 || got.Messages[1].Content != "Late answer." {
		t.Fatalf("chat = %+v", got)
	}
}

// gateStore stops the next write until the test lets it go on.
type gateStore struct {
	Store
	entered, proceed chan struct{}
	once             sync.Once
}

func (g *gateStore) Write(ctx context.Context, fn func(Tx) error) error {
	g.once.Do(func() { close(g.entered); <-g.proceed })
	return g.Store.Write(ctx, fn)
}

func TestNoTurnStartsDuringAReset(t *testing.T) {
	broker := newFakeBroker(t, func(int, modelRequest) (int, string) { return says("Hello.") })
	h := newHarness(t, broker.URL+"/api/v1")
	call[chatReply](h, "POST", "/api/chat/messages", `{"message":"old"}`, 200)
	gate := &gateStore{Store: h.service.store, entered: make(chan struct{}), proceed: make(chan struct{})}
	h.service.store = gate
	reset := make(chan *httptest.ResponseRecorder)
	go func() { reset <- h.do("DELETE", "/api/chat/messages", "", signedIn) }()
	<-gate.entered
	call[object](h, "POST", "/api/chat/messages", `{"message":"too early"}`, 409)
	close(gate.proceed)
	var empty chatReply
	if w := <-reset; w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &empty) != nil || len(empty.Messages) != 0 || empty.Busy != "" {
		t.Fatalf("reset = %d %s", w.Code, w.Body)
	}
	if got := call[chatReply](h, "POST", "/api/chat/messages", `{"message":"new"}`, 200); len(got.Messages) != 2 {
		t.Fatalf("chat = %+v", got)
	}
	if last := broker.requests[len(broker.requests)-1]; len(broker.requests) != 2 || len(last.Messages) != 2 {
		t.Fatalf("the new turn must not read the old thread: %+v", last.Messages)
	}
}

func TestTurnAnswersInTheThreadItStartedIn(t *testing.T) {
	var h *harness
	broker := newFakeBroker(t, func(int, modelRequest) (int, string) {
		// Another process starts a new thread in the middle of the turn.
		if err := h.service.NewThread(context.Background()); err != nil {
			t.Error(err)
		}
		return says("Late answer.")
	})
	h = newHarness(t, broker.URL+"/api/v1")
	if got := call[chatReply](h, "POST", "/api/chat/messages", `{"message":"hi"}`, 200); len(got.Messages) != 0 {
		t.Fatalf("the new thread got an old turn: %+v", got.Messages)
	}
	saved := h.service.store.(*memStore).state.chat
	if len(saved) != 2 || saved[0].ThreadID != saved[1].ThreadID {
		t.Fatalf("saved = %+v", saved)
	}
}

func TestListTasksKeepsDoneAndArchivedApart(t *testing.T) {
	s := newTestService(newMemStore())
	for _, status := range statuses {
		create(t, s, joe, fmt.Sprintf(`{"title":%q,"status":%q}`, status, status))
	}
	for filter, want := range map[string]string{
		`{}`:                    "in_progress inbox todo waiting",
		`{"status":"open"}`:     "in_progress inbox todo waiting",
		`{"status":"done"}`:     "done",
		`{"status":"archived"}`: "archived",
		`{"status":"all"}`:      "archived done in_progress inbox todo waiting",
	} {
		raw, outcome := s.runTool(t.Context(), joe, "list_tasks", filter)
		var out struct{ Tasks []struct{ Title string } }
		if err := json.Unmarshal([]byte(raw), &out); err != nil || !outcome.OK {
			t.Fatalf("%s: %s", filter, raw)
		}
		titles := []string{}
		for _, row := range out.Tasks {
			titles = append(titles, row.Title)
		}
		slices.Sort(titles)
		if got := strings.Join(titles, " "); got != want {
			t.Errorf("%s = %q, want %q", filter, got, want)
		}
	}
	if _, outcome := s.runTool(t.Context(), joe, "list_tasks", `{"status":"todo"}`); outcome.OK {
		t.Error("an unknown filter must fail")
	}
}
