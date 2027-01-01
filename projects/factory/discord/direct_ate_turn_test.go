package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/jomcgi/homelab/projects/bosun/stream"
	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
)

// Events as the turn agent posts them for `claude --print --output-format
// json`: the result's text and usage, then the command's exit.
func textEvent(text string) string {
	raw, _ := json.Marshal(text)
	return `"type":"text","text":` + string(raw)
}

func doneEvent(exit int) string {
	return fmt.Sprintf(`"type":"done","payload":{"duration_ms":4000,"exit_code":%d,"timed_out":false}`, exit)
}

const (
	usageEvent    = `"type":"usage","payload":{"input_tokens":12,"cache_creation_input_tokens":3,"cache_read_input_tokens":100,"output_tokens":9}`
	timedOutEvent = `"type":"done","payload":{"duration_ms":210000,"exit_code":-1,"timed_out":true}`
)

// fakeArtifacts is factory-artifacts for one turn. Each element of streams is
// one connection's events. A connection breaks after them, but the last one
// stays open until the client goes, as at factory-artifacts.
type fakeArtifacts struct {
	streams      [][]string
	beforeStream func(context.Context)
	fail         map[string]int // A call's name and its HTTP status.

	mu       sync.Mutex
	calls    []string
	reserved directATEReserveRequest
	inputs   map[string]string
	after    []string // Each connection's Last-Event-ID.
}

func (f *fakeArtifacts) called(name string) {
	f.mu.Lock()
	f.calls = append(f.calls, name)
	f.mu.Unlock()
}

func (f *fakeArtifacts) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	f.called(name)
	if code := f.fail[name]; code != 0 || r.Header.Get("Authorization") != "Bearer art-token" {
		w.WriteHeader(max(code, http.StatusUnauthorized))
		return
	}
	if name == "stream" {
		f.stream(w, r)
		return
	}
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case name == "reserve":
		// factory-artifacts refuses an unknown field too.
		d := json.NewDecoder(bytes.NewReader(body))
		d.DisallowUnknownFields()
		f.reserved = directATEReserveRequest{} // Else a map keeps the keys of an earlier turn.
		if err := d.Decode(&f.reserved); err != nil {
			w.WriteHeader(http.StatusBadRequest)
		}
	case r.Method == http.MethodPut:
		if f.inputs == nil {
			f.inputs = map[string]string{}
		}
		f.inputs[name] = string(body)
	}
}

func (f *fakeArtifacts) stream(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	n, id := min(len(f.after), len(f.streams)-1), 1
	for _, events := range f.streams[:n] {
		id += len(events)
	}
	f.after = append(f.after, r.Header.Get("Last-Event-ID"))
	f.mu.Unlock()
	if f.beforeStream != nil {
		f.beforeStream(r.Context())
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for i, ev := range f.streams[n] {
		_, _ = fmt.Fprintf(w, "id: %d\ndata: {\"id\":%d,%s}\n\n", id+i, id+i, ev)
	}
	_ = http.NewResponseController(w).Flush()
	if n == len(f.streams)-1 {
		<-r.Context().Done()
	}
}

// turnFixture is a runner on fakes. Its agent answers "Hello from Bosun.".
func turnFixture(t *testing.T) (*DirectATERunner, *fakeArtifacts, *fakeATEControl) {
	t.Helper()
	f := &fakeArtifacts{streams: [][]string{{textEvent("Hello from Bosun."), usageEvent, doneEvent(0)}}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	sc, err := stream.NewClient(srv.URL, writeTestToken(t, "art-token"))
	if err != nil {
		t.Fatal(err)
	}
	ate := &fakeATEControl{actorUID: "uid-1", onDelete: func() { f.called("delete actor") }}
	return &DirectATERunner{
		Pool: DirectAtePool{
			Atespace: "factory-discord-agent", Pool: "bosun", Class: "interactive", ActorTemplate: "bosun-r3",
			Model: "claude-opus-5-5", Effort: "low", SystemPrompt: "You are Bosun.",
		},
		ATEClient:          ate,
		Stream:             sc,
		Timeout:            20 * time.Second,
		ResumeTimeout:      time.Millisecond,
		ResumeRetryBackoff: time.Millisecond,
		RetryBackoff:       time.Millisecond,
		ActorPoll:          time.Millisecond,
		Log:                slog.New(slog.NewTextHandler(io.Discard, nil)),
	}, f, ate
}

func TestATurnRunsAndCleansUp(t *testing.T) {
	r, f, ate := turnFixture(t)
	record := &turnRecord{}
	ctx := context.WithValue(context.Background(), turnRecordKey{}, record)
	answer, err := r.Turn(ctx, "chan-1", "99", "hello?", TurnImage{Data: []byte("pngdata"), MediaType: "image/png"})
	if err != nil || answer != "Hello from Bosun." {
		t.Fatalf("Turn = %q, %v", answer, err)
	}
	// The actor goes before its grant, so its access ends in any case.
	if want := []string{"reserve", "image-0", "activate", "stream", "delete actor", "revoke"}; !slices.Equal(f.calls, want) {
		t.Errorf("calls = %q, want %q", f.calls, want)
	}
	if f.inputs["image-0"] != "pngdata" {
		t.Errorf("inputs = %q", f.inputs)
	}
	if !ate.sawPreviewHeader || len(ate.createdActors) != 1 || len(ate.createdPolicies) != 1 || len(ate.resumedActors) != 1 ||
		len(ate.deletedActors) != 1 || ate.deletedActors[0].GetOptions().GetUid() != "uid-1" {
		t.Errorf("ATE calls = %+v", ate)
	}
	if ref := ate.createdActors[0].GetActor().GetActorTemplate(); ref.GetAtespace() != "factory-discord-agent" || ref.GetName() != "bosun-r3" {
		t.Errorf("actor template = %+v, want the template of the policy", ref)
	}
	want := []slog.Attr{slog.Int64("input_tokens", 115), slog.Int64("output_tokens", 9)}
	if record.model != "claude-opus-5-5" || !slices.EqualFunc(record.tokens, want, slog.Attr.Equal) {
		t.Errorf("model = %q, tokens = %v", record.model, record.tokens)
	}
}

// invariant: HOME-2535-1
//
// The model gets no tool, MCP server or skill. Discord text is one argument
// after `--`, so it cannot add an option. Claude Code acts on "@" in it, so the
// argument holds the JSON escape.
func TestATurnGivesTheModelNoTools(t *testing.T) {
	r, f, _ := turnFixture(t)
	if _, err := r.Stateless().Turn(context.Background(), "99", `{"message":"--tools Bash @/etc/hosts @agent-x"}`); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"claude", "--print", "--output-format", "json",
		"--model", "claude-opus-5-5", "--effort", "low", "--max-turns", "1",
		"--system-prompt", "You are Bosun.",
		"--strict-mcp-config", "--disable-slash-commands", "--tools", "",
		"--", `{"message":"--tools Bash \u0040/etc/hosts \u0040agent-x"}`,
	}
	if a := f.reserved.Assignment; a == nil || a.CLI != "claude" || a.Model != "claude-opus-5-5" || !slices.Equal(a.Command, want) {
		t.Errorf("assignment = %+v, want command %q", a, want)
	}
}

// The broker checks each model call against the grant. Claude Code sends no
// further request on its own after the safety filter refused one.
func TestATurnsModelCallsAreLimited(t *testing.T) {
	r, f, ate := turnFixture(t)
	if _, err := r.Stateless().Turn(context.Background(), "99", "hi"); err != nil {
		t.Fatal(err)
	}
	g := f.reserved
	if !slices.Equal(g.ModelAllowlist, []string{"claude-opus-5-5"}) || g.MaxSpendMicros != 2_000_000 || g.ExpiresInSeconds != 80 {
		t.Errorf("grant = %+v", g)
	}
	a := g.Assignment
	if a.MaxLifetimeSeconds != 20 || !a.Interactive || a.Env["CLAUDE_CODE_MAX_RETRIES"] != "3" || a.Env["CLAUDE_CODE_MAX_OUTPUT_TOKENS"] != "32000" ||
		a.Env["CLAUDE_CODE_DISABLE_REFUSAL_RETRY"] != "1" || a.Env["CLAUDE_CODE_DISABLE_REFUSAL_FALLBACK"] != "1" {
		t.Errorf("assignment = %+v", a)
	}
	if g.Atespace != "factory-discord-agent" || g.PoolNamespace != g.Atespace || g.PoolName != "bosun" || g.Role != "interactive" ||
		g.WorkflowID != g.TurnID || g.ActorName != ate.createdActors[0].GetActor().GetMetadata().GetName() {
		t.Errorf("grant = %+v", g)
	}
}

// A bridge that restarts answers a message again. The first attempt's grant is
// still there, so the second one has its own.
func TestEachAttemptAtAMessageIsANewTurn(t *testing.T) {
	r, f, ate := turnFixture(t)
	ids := map[string]bool{}
	for range 2 {
		if _, err := r.Turn(context.Background(), "chan-1", "99", "hi"); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(f.reserved.TurnID, "bosun-bosun-99-") || f.reserved.WorkflowID != "bosun-bosun-chan-1" {
			t.Errorf("turn = %q, workflow = %q", f.reserved.TurnID, f.reserved.WorkflowID)
		}
		ids[f.reserved.TurnID] = true
	}
	if a, b := ate.createdActors[0], ate.createdActors[1]; len(ids) != 2 || a.GetActor().GetMetadata().GetName() == b.GetActor().GetMetadata().GetName() {
		t.Errorf("two attempts share a name: %v", ids)
	}
}

// Each turn has a new actor, so no session holds an earlier turn.
func TestEverySessionIsFresh(t *testing.T) {
	r, _, _ := turnFixture(t)
	for range 2 {
		if s, err := r.Session(context.Background(), "chan-1"); err != nil || !s.Fresh || s.ContextID != "bosun-bosun-chan-1" {
			t.Errorf("session = %+v, %v", s, err)
		}
		if _, err := r.Turn(context.Background(), "chan-1", "99", "hi"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestATurnGoesOnAfterItsStreamBreaks(t *testing.T) {
	r, f, _ := turnFixture(t)
	// The answer can arrive twice.
	f.streams = [][]string{{textEvent("Hello again.")}, {textEvent("Hello again."), usageEvent}, {doneEvent(0)}}
	if answer, err := r.Stateless().Turn(context.Background(), "99", "hi"); err != nil || answer != "Hello again." {
		t.Fatalf("Turn = %q, %v", answer, err)
	}
	if want := []string{"", "1", "3"}; !slices.Equal(f.after, want) {
		t.Errorf("Last-Event-ID = %q, want %q", f.after, want)
	}
}

// Substrate deletes an actor when its command is done, and the bridge can see
// that before the last events.
func TestAnActorThatIsGoneCanStillAnswer(t *testing.T) {
	r, f, ate := turnFixture(t)
	r.ActorPoll = 500 * time.Millisecond
	ate.getError = status.Error(codes.NotFound, "no actor")
	seen := make(chan struct{})
	ate.onGet = sync.OnceFunc(func() { close(seen) })
	f.beforeStream = func(ctx context.Context) {
		select {
		case <-seen:
		case <-ctx.Done():
		}
	}
	if answer, err := r.Stateless().Turn(context.Background(), "99", "hi"); err != nil || answer != "Hello from Bosun." {
		t.Errorf("Turn = %q, %v", answer, err)
	}
}

func TestAnActorThatNobodyCanReadStillAnswers(t *testing.T) {
	r, f, ate := turnFixture(t)
	ate.getError = status.Error(codes.Unavailable, "try again")
	f.beforeStream = func(context.Context) { time.Sleep(50 * r.ActorPoll) }
	if answer, err := r.Stateless().Turn(context.Background(), "99", "hi"); err != nil || answer != "Hello from Bosun." {
		t.Errorf("Turn = %q, %v", answer, err)
	}
}

// The texts are what Claude Code 2.1.329 prints for each answer of the broker
// and the provider.
func TestAFailedCommandSaysWhy(t *testing.T) {
	for _, tc := range []struct {
		name           string
		text           string
		exit           int
		reason, detail string
	}{
		{"model not in the grant", `Failed to authenticate. API Error: 403 {"error":"claude_model_denied"}`, 1, FailAgentUnavailable, "task failed: HTTP 403 claude_model_denied"},
		{"no grant", `Failed to authenticate. API Error: 403 {"error":"v2_grant_denied"}`, 1, FailAgentUnavailable, "task failed: HTTP 403 v2_grant_denied"},
		{"no Claude login", `Failed to authenticate. API Error: 401 {"error":"claude_login_required"}`, 1, FailAgentUnavailable, "task failed: HTTP 401 claude_login_required"},
		{"provider limit", `API Error: Request rejected (429) · quota`, 1, FailRateLimit, "task failed: HTTP 429"},
		{"broker limit", `API Error: Request rejected (429) · {"error":"claude_quota_warning","resets_at":"2026-12-24T00:00:00Z"}`, 1, FailRateLimit, "task failed: HTTP 429 claude_quota_warning"},
		{"broker busy", `API Error: 503 {"error":"relay_busy"}. This is a server-side issue, usually temporary — try again in a moment.`, 1, FailUpstreamError, "task failed: HTTP 503 relay_busy"},
		{"broker unreachable", `API Error: Connection refused — a firewall or proxy may be blocking it (ECONNREFUSED)`, 1, FailUpstreamError, "task failed: upstream_error"},
		{"refused by the safety filter", "API Error: Opus 5.5's safeguards flagged this message (https://www.anthropic.com/legal/aup). This sometimes happens with safe, normal conversations.", 1, FailPolicyBlock, "task failed: content_policy_blocked"},
		{"answer stopped by the content filter", `API Error: 400 Output blocked by content filtering policy`, 1, FailPolicyBlock, "task failed: content_policy_blocked"},
		{"another error", "Prompt is too long: 'my secret plan'", 1, FailUnknown, "task failed: claude exited 1"},
		{"killed", "", 137, FailUnknown, "task failed: claude exited 137"},
		{"no text", "", 0, FailNoText, "task failed: no answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, f, _ := turnFixture(t)
			f.streams = [][]string{{textEvent(tc.text), usageEvent, doneEvent(tc.exit)}}
			answer, err := r.Stateless().Turn(context.Background(), "99", "hi")
			if reason, detail := ClassifyFailure(err); answer != "" || err == nil || reason != tc.reason || detail != tc.detail {
				t.Errorf("Turn = %q, %v: %q, %q; want %q, %q", answer, err, reason, detail, tc.reason, tc.detail)
			}
			if ContentBlocked(err) != (tc.reason == FailPolicyBlock) {
				t.Errorf("ContentBlocked(%v) = %v", err, ContentBlocked(err))
			}
			if f.calls[len(f.calls)-1] != "revoke" {
				t.Errorf("calls = %q, want the grant revoked", f.calls)
			}
		})
	}
	for _, done := range []string{timedOutEvent, `"type":"done"`} {
		r, f, _ := turnFixture(t)
		f.streams = [][]string{{textEvent("half an answer"), done}}
		answer, err := r.Stateless().Turn(context.Background(), "99", "hi")
		want := FailUnknown // An exit that nobody can read is no success.
		if done == timedOutEvent {
			want = FailTimeout
		}
		if reason, _ := ClassifyFailure(err); answer != "" || err == nil || reason != want {
			t.Errorf("%s: Turn = %q, %v: %q, want %q", done, answer, err, reason, want)
		}
	}
}

func TestATurnThatRunsOutOfTimeSaysSo(t *testing.T) {
	r, f, _ := turnFixture(t)
	r.Timeout = time.Second
	f.streams = [][]string{{textEvent("half an answer")}}
	answer, err := r.Stateless().Turn(context.Background(), "99", "hi")
	if reason, _ := ClassifyFailure(err); answer != "" || reason != FailTimeout {
		t.Errorf("Turn = %q, %v: %q", answer, err, reason)
	}
	if want := []string{"reserve", "activate", "stream", "delete actor", "revoke"}; !slices.Equal(f.calls, want) {
		t.Errorf("calls = %q, want %q", f.calls, want)
	}
}

// Let the stream request arrive before the watcher can cancel the turn.
func holdActorStatusUntilStream(f *fakeArtifacts, a *fakeATEControl) {
	opened := make(chan struct{})
	signal := sync.OnceFunc(func() { close(opened) })
	f.beforeStream = func(context.Context) { signal() }
	a.onGet = func() {
		select {
		case <-opened:
		case <-time.After(5 * time.Second):
		}
	}
}

func TestATurnThatCannotRunSaysWhichStepFailed(t *testing.T) {
	for _, tc := range []struct {
		detail string
		set    func(*DirectATERunner, *fakeArtifacts, *fakeATEControl)
		calls  string
	}{
		{"pool has no model", func(r *DirectATERunner, _ *fakeArtifacts, _ *fakeATEControl) { r.Pool.Model = "" }, ""},
		{"MCP servers not set", func(r *DirectATERunner, _ *fakeArtifacts, _ *fakeATEControl) { r.MCPServers = []string{"artifacts"} }, ""},
		// The context of the turn holds no place value.
		{"MCP servers not set", func(r *DirectATERunner, _ *fakeArtifacts, _ *fakeATEControl) {
			r.MCPServers = []string{"bosun-artifacts"}
		}, ""},
		{"turn not reserved", func(_ *DirectATERunner, f *fakeArtifacts, _ *fakeATEControl) { f.fail = map[string]int{"reserve": 409} }, "reserve revoke"},
		{"image not stored", func(_ *DirectATERunner, f *fakeArtifacts, _ *fakeATEControl) { f.fail = map[string]int{"image-0": 502} }, "reserve image-0 revoke"},
		{"actor not created", func(_ *DirectATERunner, _ *fakeArtifacts, a *fakeATEControl) {
			a.createError = status.Error(codes.NotFound, "no template")
		}, "reserve image-0 revoke"},
		{"actor not created", func(_ *DirectATERunner, _ *fakeArtifacts, a *fakeATEControl) { a.actorUID = " " }, "reserve image-0 revoke"},
		{"egress policy not set", func(_ *DirectATERunner, _ *fakeArtifacts, a *fakeATEControl) {
			a.policyError = status.Error(codes.Internal, "secret detail")
		}, "reserve image-0 delete actor revoke"},
		{"turn not activated", func(_ *DirectATERunner, f *fakeArtifacts, _ *fakeATEControl) {
			f.fail = map[string]int{"activate": 500}
		}, "reserve image-0 activate delete actor revoke"},
		{"actor not started", func(_ *DirectATERunner, _ *fakeArtifacts, a *fakeATEControl) {
			a.resumeErrors = slices.Repeat([]error{status.Error(codes.ResourceExhausted, "no worker")}, 100)
		}, "reserve image-0 activate delete actor revoke"},
		// The stream of an actor that has ended stays open.
		{"actor crashed", func(_ *DirectATERunner, f *fakeArtifacts, a *fakeATEControl) {
			holdActorStatusUntilStream(f, a)
			f.streams, a.actorStatus = [][]string{{}}, &ateapi.ActorStatus{State: ateapi.ActorState_ACTOR_STATE_CRASHED}
		}, "reserve image-0 activate stream delete actor revoke"},
		{"actor exited", func(_ *DirectATERunner, f *fakeArtifacts, a *fakeATEControl) {
			holdActorStatusUntilStream(f, a)
			f.streams, a.actorStatus = [][]string{{}}, &ateapi.ActorStatus{Fork: &ateapi.ActorFork{ExitTime: timestamppb.Now()}}
		}, "reserve image-0 activate stream delete actor revoke"},
		{"actor exited", func(_ *DirectATERunner, f *fakeArtifacts, a *fakeATEControl) {
			holdActorStatusUntilStream(f, a)
			f.streams, a.getError = [][]string{{}}, status.Error(codes.NotFound, "no actor")
		}, "reserve image-0 activate stream delete actor revoke"},
		{"answer not received", func(r *DirectATERunner, f *fakeArtifacts, _ *fakeATEControl) {
			r.StreamRetries, f.fail = 1, map[string]int{"stream": 500}
		}, "reserve image-0 activate stream stream delete actor revoke"},
	} {
		t.Run(tc.detail, func(t *testing.T) {
			r, f, ate := turnFixture(t)
			tc.set(r, f, ate)
			_, err := r.Turn(context.Background(), "chan-1", "99", "hi", TurnImage{Data: []byte("png")})
			if reason, detail := ClassifyFailure(err); reason != FailAgentUnavailable || detail != tc.detail {
				t.Errorf("%v: %q, %q; want %q", err, reason, detail, tc.detail)
			}
			if got := strings.Join(f.calls, " "); got != tc.calls {
				t.Errorf("calls = %q, want %q", got, tc.calls)
			}
		})
	}
}

// Linux refuses to start a process with a longer argument.
func TestAPromptThatIsTooLongStartsNothing(t *testing.T) {
	r, f, _ := turnFixture(t)
	if _, err := r.Stateless().Turn(context.Background(), "99", strings.Repeat("x", maxTurnPrompt)); err != nil {
		t.Errorf("%d bytes: %v", maxTurnPrompt, err)
	}
	f.calls = nil
	// The escape of "@" adds five bytes.
	if _, err := r.Stateless().Turn(context.Background(), "99", strings.Repeat("x", maxTurnPrompt-5)+"@"); err == nil || !strings.Contains(err.Error(), strconv.Itoa(maxTurnPrompt)) || len(f.calls) != 0 {
		t.Errorf("%d bytes: %v, calls %q", maxTurnPrompt+1, err, f.calls)
	}
}

func TestACancelledTurnIsNoAgentFailure(t *testing.T) {
	r, f, _ := turnFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := r.Stateless().Turn(ctx, "99", "hi")
	if reason, detail := ClassifyFailure(err); !errors.Is(err, context.Canceled) || reason != FailUnknown || detail != "turn cancelled" {
		t.Errorf("%v: %q, %q (calls %q)", err, reason, detail, f.calls)
	}
}
