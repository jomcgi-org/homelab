package discord

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
)

func TestPreviewTextHidesBlocksTheBridgeActsOn(t *testing.T) {
	for in, want := range map[string]string{
		"Sure.\n```react\n{\"emoji\":[\"👍\"]}\n```\nDone":             "Sure.\n\nDone",
		"Vote:\n```poll\n{\"question\":\"Pizza?\"}\n```":              "Vote:",
		"See:\n```mermaid\ngraph TD; A-->B\n```\nok":                  "See:\n\nok",
		"A thread.\n```thread\n{\"na":                                 "A thread.",
		"Code:\n```go\nfmt.Println(1)\n```":                           "Code:\n```go\nfmt.Println(1)\n```",
		"Code:\n```go\nfmt.Println(1)":                                "Code:",
		"Hi\n``":                                                      "Hi",
		"Inline `x` and ```y``` stay.":                                "Inline `x` and ```y``` stay.",
		"```explore\n{\"question\":\"why\"}\n```":                     "",
		"See:\n```svg\n<svg viewBox=\"0 0 9 9\"></svg>\n```\nok":      "See:\n\nok",
		"See:\n```svg\n<svg viewBox=\"0 0 9 9\">\n<rect":              "See:",
		"See:\n~~~SVG\n<svg><rect":                                    "See:",
		"See:\n<svg viewBox=\"0 0 9 9\"><g/></svg>\nok":               "See:\n\nok",
		"See:\n<svg viewBox=\"0 0 9 9\"><g/>":                         "See:",
		"See:\n<svg wid":                                              "See:",
		"See:\n<sv":                                                   "See:",
		"Discord shows no `<svg>` tags.":                              "Discord shows no `<svg>` tags.",
		"Done.\n```event\n{\"name\":\"Walk\"}\n```\n```share\n{\"x\"": "Done.",
		"Ha.\n" + wrappedReact:                                        "Ha.",
		"Vote:\n" + wrappedPoll + "\nok":                              "Vote:\n\nok",
		"Ha.\n```json\n{\"react\": {\"emo":                            "Ha.",
	} {
		if got := PreviewText(in); got != want {
			t.Errorf("PreviewText(%q) = %q, want %q", in, got, want)
		}
	}
	for _, in := range plainBlocks {
		if got := PreviewText(in); got != in {
			t.Errorf("PreviewText(%q) = %q, want no change", in, got)
		}
	}
}

// liveReplies records posts, edits and deletes with their times.
type liveReplies struct {
	actingReplies
	mu      sync.Mutex
	posts   []Reply
	edits   []Reply
	editIDs []string
	deletes []string
	times   []time.Time
	// refuse makes an edit to this text fail.
	refuse string
}

func (f *liveReplies) Post(ctx context.Context, c string, r Reply) (string, error) {
	f.mu.Lock()
	f.posts = append(f.posts, r)
	f.times = append(f.times, time.Now())
	id := fmt.Sprintf("live-%d", len(f.posts))
	f.mu.Unlock()
	return id, nil
}

func (f *liveReplies) Edit(_ context.Context, _, id string, r Reply) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refuse != "" && replyText(r) == f.refuse {
		return &HTTPError{Status: http.StatusBadRequest}
	}
	f.edits = append(f.edits, r)
	f.editIDs = append(f.editIDs, id)
	f.times = append(f.times, time.Now())
	return nil
}

func (f *liveReplies) Delete(_ context.Context, _, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletes = append(f.deletes, id)
	return nil
}

func replyText(r Reply) string {
	var parts []string
	for _, c := range r.Components {
		if c.Content != "" {
			parts = append(parts, c.Content)
		}
	}
	return strings.Join(parts, "\n")
}

// The first post waits for the delay; edits come at most once per interval
// and show the newest text; the typing indicator stops at the first post.
func TestLivePreviewThrottlesItsEdits(t *testing.T) {
	rep := &liveReplies{}
	b, _, _ := newBridge(&fakeAgent{})
	b.Replies = rep
	b.previewTiming = func() (time.Duration, time.Duration) { return 60 * time.Millisecond, 100 * time.Millisecond }
	typingStopped := make(chan time.Time, 1)
	ctx := context.WithValue(context.Background(), typingKey{}, func() {
		select {
		case typingStopped <- time.Now():
		default:
		}
	})
	p := b.newPreview(ctx, tagged("1", "hi"), time.Time{})
	start := time.Now()
	var answer strings.Builder
	for i := range 60 {
		answer.WriteString(fmt.Sprintf("w%d ", i))
		p.update(answer.String())
		time.Sleep(10 * time.Millisecond)
	}
	id, edits := p.finish()
	if id != "live-1" || len(rep.posts) != 1 {
		t.Fatalf("id %q, posts %d", id, len(rep.posts))
	}
	if first := rep.times[0].Sub(start); first < 60*time.Millisecond {
		t.Errorf("first post after %s, want the delay", first)
	}
	for i := 1; i < len(rep.times); i++ {
		if gap := rep.times[i].Sub(rep.times[i-1]); gap < 95*time.Millisecond {
			t.Errorf("edit %d came %s after the last call", i, gap)
		}
	}
	if edits != len(rep.edits) || edits < 3 || edits > 6 {
		t.Errorf("%d edits over 600 ms at 100 ms", edits)
	}
	if rep.posts[0].MessageReference == nil || rep.posts[0].MessageReference.MessageID != "1" {
		t.Errorf("the live message must reply to the tagged message: %+v", rep.posts[0].MessageReference)
	}
	select {
	case at := <-typingStopped:
		if at.After(rep.times[0]) {
			t.Error("typing must stop before the first post")
		}
	default:
		t.Error("typing did not stop")
	}
}

// A short answer finishes before the delay: no live message.
func TestLivePreviewSkipsAShortAnswer(t *testing.T) {
	rep := &liveReplies{}
	b, _, _ := newBridge(&fakeAgent{})
	b.Replies = rep
	b.previewTiming = func() (time.Duration, time.Duration) { return time.Hour, time.Hour }
	p := b.newPreview(context.Background(), tagged("1", "hi"), time.Time{})
	p.update("quick")
	if id, _ := p.finish(); id != "" || len(rep.posts) != 0 {
		t.Fatalf("id %q, posts %v", id, rep.posts)
	}
}

// streamingAgent writes its answer through the turn's progress function.
type streamingAgent struct {
	parts  []string
	answer string
	err    error
}

func (s *streamingAgent) Turn(ctx context.Context, _, _, _ string, _ ...TurnImage) (string, error) {
	fn := progressOf(ctx)
	var text string
	for _, p := range s.parts {
		text += p
		if fn != nil {
			fn(text)
		}
		time.Sleep(15 * time.Millisecond)
	}
	return s.answer, s.err
}

func liveBridge(agent SessionAgent) (*Bridge, *liveReplies) {
	b, _, _ := newBridge(&fakeAgent{})
	rep := &liveReplies{}
	b.Replies = rep
	b.Servers = map[string]SessionAgent{guild: agent}
	b.previewTiming = func() (time.Duration, time.Duration) { return 10 * time.Millisecond, 20 * time.Millisecond }
	return b, rep
}

// The final answer replaces the live message's text in place: one message,
// with the blocks the bridge acts on done and gone.
func TestATurnFinishesItsLiveMessage(t *testing.T) {
	answer := "The forecast is dry.\n```react\n{\"emoji\":[\"☀️\"]}\n```"
	b, rep := liveBridge(&streamingAgent{parts: []string{"Let me check.", "\n\nThe forecast", " is dry.\n```react\n{\"emo"}, answer: answer})
	b.Turn(context.Background(), tagged("1", "weather?"))
	if len(rep.posts) != 1 || len(rep.deletes) != 0 || len(rep.sent) != 0 {
		t.Fatalf("posts %d deletes %v sends %d", len(rep.posts), rep.deletes, len(rep.sent))
	}
	versions := append(append([]Reply{}, rep.posts...), rep.edits[:len(rep.edits)-1]...)
	for _, r := range versions {
		if strings.Contains(replyText(r), "```") || strings.Contains(replyText(r), "emo") {
			t.Errorf("a live version shows a block: %q", replyText(r))
		}
		if !IsLiveReply(replyText(r)) {
			t.Errorf("a live version without the writing marker: %q", replyText(r))
		}
	}
	last := rep.edits[len(rep.edits)-1]
	if replyText(last) != "The forecast is dry." || rep.editIDs[len(rep.editIDs)-1] != "live-1" {
		t.Errorf("final edit %q of %s", replyText(last), rep.editIDs[len(rep.editIDs)-1])
	}
	if got := strings.Join(rep.actions, ","); got != "react "+channel+"/1 ☀️" {
		t.Errorf("actions = %s", got)
	}
}

// A failed edit of the final answer deletes the live message and posts the
// answer as a new one.
func TestATurnPostsTheAnswerWhenTheFinalEditFails(t *testing.T) {
	b, rep := liveBridge(&streamingAgent{parts: []string{"one", " two"}, answer: "one two three"})
	rep.refuse = "one two three"
	b.Turn(context.Background(), tagged("1", "count"))
	if len(rep.deletes) != 1 || rep.deletes[0] != "live-1" {
		t.Fatalf("deletes %v", rep.deletes)
	}
	if len(rep.posts) != 2 || replyText(rep.posts[1]) != "one two three" || rep.posts[1].MessageReference.MessageID != "1" {
		t.Fatalf("posts %+v", rep.posts)
	}
}

// A refused turn leaves no text: its live message is deleted, and the
// usual blocked reply is posted.
func TestARefusedTurnDeletesItsLiveMessage(t *testing.T) {
	refused := &TurnFailure{State: kagent.StateFailed, Message: "Hermes turn failed: " + ReasonContentPolicy}
	b, rep := liveBridge(&streamingAgent{parts: []string{"Sure, here", " is how to"}, err: refused})
	b.Turn(context.Background(), tagged("1", "something"))
	if len(rep.deletes) != 1 || rep.deletes[0] != "live-1" {
		t.Fatalf("deletes %v", rep.deletes)
	}
	if len(rep.sent) != 1 || replyText(rep.sent[0]) != ReplyBlocked {
		t.Fatalf("sent %+v", rep.sent)
	}
}

// A gloves-off live message carries the gloves-off footer in every version,
// so history readers and the archive treat it as gloves off throughout.
func TestAGlovesOffLiveMessageCarriesItsFooter(t *testing.T) {
	b, rep := liveBridge(&streamingAgent{})
	end := time.Date(2026, 11, 17, 12, 30, 0, 0, time.UTC)
	p := b.newPreview(context.Background(), tagged("1", "hi"), end)
	p.update("unfiltered words")
	time.Sleep(60 * time.Millisecond)
	p.update("unfiltered words, more")
	time.Sleep(60 * time.Millisecond)
	p.finish()
	all := append(append([]Reply{}, rep.posts...), rep.edits...)
	if len(all) < 2 {
		t.Fatalf("versions %d", len(all))
	}
	for _, r := range all {
		if !IsUnsafeReply(replyText(r)) || !IsLiveReply(replyText(r)) {
			t.Errorf("version without the footer or the writing marker: %q", replyText(r))
		}
	}
}

// streamGateway is kagent's A2A gateway for a streamed turn: SendMessage
// opens a working task, SubscribeToTask streams its text and the settled
// task, or fails when broken, and GetTask reads the settled task.
type streamGateway struct {
	broken bool
	mu     sync.Mutex
	reads  int
}

func (g *streamGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     string `json:"id"`
		Method string `json:"method"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	settled := `{"id":"t1","contextId":"ctx","status":{"state":"TASK_STATE_COMPLETED","message":{"messageId":"a","role":"ROLE_AGENT","parts":[{"text":"The answer."}]}}}`
	reply := func(result string) {
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%q,"result":%s}`, req.ID, result)
	}
	switch req.Method {
	case "SendMessage":
		reply(`{"task":{"id":"t1","contextId":"ctx","status":{"state":"TASK_STATE_WORKING"}}}`)
	case "SubscribeToTask":
		if g.broken {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, result := range []string{
			`{"artifactUpdate":{"taskId":"t1","artifact":{"artifactId":"a1","parts":[{"text":"Let me look."}]}}}`,
			`{"artifactUpdate":{"taskId":"t1","append":true,"artifact":{"artifactId":"a1","parts":[{"text":"\n\nThe answer."}]}}}`,
			`{"task":` + settled + `}`,
		} {
			_, _ = fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":%q,\"result\":%s}\n\n", req.ID, result)
		}
	case "GetTask":
		g.mu.Lock()
		g.reads++
		g.mu.Unlock()
		reply(settled)
	default:
		w.WriteHeader(http.StatusBadRequest)
	}
}

// A streamed turn passes its text as it grows and answers with the settled
// task's answer; a failed stream falls back to polling the same task.
func TestKagentOperatorStreamsAndFallsBackToPolling(t *testing.T) {
	for _, broken := range []bool{false, true} {
		gw := &streamGateway{broken: broken}
		srv := httptest.NewServer(gw)
		k := newKagentOperator(t, srv.URL, &fakeSessions{})
		k.Agent = kagent.AgentRef{Namespace: "ns", Name: "hermes"}
		k.Stream = true
		var seen []string
		record := &turnRecord{}
		ctx := context.WithValue(withProgress(context.Background(), func(s string) { seen = append(seen, s) }), turnRecordKey{}, record)
		answer, err := k.turn(ctx, "ctx", "m1", "p", nil)
		srv.Close()
		if err != nil || answer != "The answer." {
			t.Fatalf("broken=%v: answer %q, %v", broken, answer, err)
		}
		if broken {
			if record.stream != "fallback" || gw.reads == 0 || len(seen) != 0 {
				t.Errorf("fallback: stream %q reads %d seen %q", record.stream, gw.reads, seen)
			}
			continue
		}
		if record.stream != "live" || gw.reads != 0 {
			t.Errorf("live: stream %q reads %d", record.stream, gw.reads)
		}
		if strings.Join(seen, "|") != "Let me look.|Let me look.\n\nThe answer." {
			t.Errorf("progress %q", seen)
		}
	}
}

// Edit sends the reply without its reference or nonce, and its files as
// multipart; Delete counts a message already gone as deleted.
func TestRESTEditsAndDeletesMessages(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path+" "+strings.SplitN(r.Header.Get("Content-Type"), ";", 2)[0]+" "+string(data))
		mu.Unlock()
		if r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/gone") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	rest := &REST{Base: srv.URL, Token: func() (string, error) { return "t", nil }}
	ctx := context.Background()
	reply := NewReply("hi", "9")
	reply.Nonce, reply.EnforceNonce = "n", true
	if err := rest.Edit(ctx, "5", "55", reply); err != nil {
		t.Fatal(err)
	}
	if err := rest.Edit(ctx, "5", "55", WithImages(NewReply("chart", "9"), "chart", []File{{Name: "a.png", Data: []byte("png")}})); err != nil {
		t.Fatal(err)
	}
	if err := rest.Delete(ctx, "5", "55"); err != nil {
		t.Fatal(err)
	}
	if err := rest.Delete(ctx, "5", "gone"); err != nil {
		t.Fatalf("a deleted message: %v", err)
	}
	want := `PATCH /channels/5/messages/55 application/json {"flags":32768,"components":[{"type":10,"content":"hi"}],"allowed_mentions":{"parse":[],"replied_user":false}}`
	if calls[0] != want {
		t.Errorf("edit:\n%s\nwant:\n%s", calls[0], want)
	}
	if !strings.HasPrefix(calls[1], "PATCH /channels/5/messages/55 multipart/form-data ") || !strings.Contains(calls[1], `filename="a.png"`) || strings.Contains(calls[1], "message_reference") {
		t.Errorf("edit with files: %s", calls[1])
	}
	if !strings.HasPrefix(calls[2], "DELETE /channels/5/messages/55 ") {
		t.Errorf("delete: %s", calls[2])
	}
}

// A long live message keeps its marker, and with gloves off its footer too.
func TestALongLiveMessageKeepsItsMarker(t *testing.T) {
	long := strings.Repeat("word ", 1000)
	for _, end := range []time.Time{{}, time.Date(2026, 11, 17, 12, 30, 0, 0, time.UTC)} {
		got := replyText(NewReply(liveVersion(long, end), "1"))
		if !IsLiveReply(got) || (!end.IsZero() && !IsUnsafeReply(got)) {
			t.Errorf("end %v: a long version lost its marker or footer: …%q", end, got[len(got)-80:])
		}
	}
}
