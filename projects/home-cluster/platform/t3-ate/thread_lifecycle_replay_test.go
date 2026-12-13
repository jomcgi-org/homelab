package t3ate_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/acp"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/bridge"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// Replay of the thread lifecycle model (specs/thread_lifecycle.tla) against
// the real acp.Server, acp.HTTPClient, bridge.Handler, and bridge.Service over
// a Unix domain socket with controllable fake kagent backends.
//
// The fake SessionStore enforces real kagent idempotency semantics: calling
// CreateSession with a previously consumed requestID returns the original
// session (even if it was deleted). The fake A2AClient records every Send's
// observed kagent session state so the harness can check every TLA+ invariant
// after every step:
//
//   - AgentMatchesBoundSession: bound session's agent never diverges from ACP selection.
//   - NoSendToDeletedSession: Send never runs against a deleted kagent session.
//   - NoStreamingOnCrashedSession: Send never runs against a crashed session without revert.
//   - NoOrphanedToolCalls: every opened tool_call reaches a terminal status before idle.
//   - NoSilentTruncatedTurn: a turn without EventDone never returns end_turn.

type replaySessionStore struct {
	mu          sync.Mutex
	seq         int
	sessions    map[string]*kagent.Session
	byRequestID map[string]string
	beforeCre   func() // optional hook to synchronize CancelDuringCreate
}

func newReplaySessionStore() *replaySessionStore {
	return &replaySessionStore{
		sessions:    make(map[string]*kagent.Session),
		byRequestID: make(map[string]string),
	}
}

func (s *replaySessionStore) CreateSession(_ context.Context, agent kagent.AgentRef, requestID string) (*kagent.Session, error) {
	s.mu.Lock()
	hook := s.beforeCre
	s.beforeCre = nil
	s.mu.Unlock()
	if hook != nil {
		hook()
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if requestID != "" {
		if existingID, ok := s.byRequestID[requestID]; ok {
			cp := *s.sessions[existingID]
			return &cp, nil
		}
	}
	s.seq++
	id := fmt.Sprintf("sess-%d", s.seq)
	sess := &kagent.Session{
		ID:               id,
		ContextID:        id,
		AgentNamespace:   agent.Namespace,
		AgentName:        agent.Name,
		PreparedRevision: "rev-1",
		State:            kagent.RuntimeReady,
		CreatedAt:        time.Now().UTC(),
	}
	s.sessions[id] = sess
	if requestID != "" {
		s.byRequestID[requestID] = id
	}
	cp := *sess
	return &cp, nil
}

func (s *replaySessionStore) GetSession(_ context.Context, id string) (*kagent.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	if !ok {
		return nil, kagent.ErrSessionNotFound
	}
	cp := *sess
	return &cp, nil
}

func (s *replaySessionStore) RevertSession(_ context.Context, id string) (*kagent.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	if !ok {
		return nil, kagent.ErrSessionNotFound
	}
	sess.State = kagent.RuntimeReady
	sess.FailureReason = ""
	sess.FailureMsg = ""
	cp := *sess
	return &cp, nil
}

func (s *replaySessionStore) ListSessions(_ context.Context, agent kagent.AgentRef, _ string) ([]*kagent.Session, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*kagent.Session
	for _, sess := range s.sessions {
		if sess.AgentNamespace == agent.Namespace && sess.AgentName == agent.Name {
			cp := *sess
			out = append(out, &cp)
		}
	}
	return out, "", nil
}

func (s *replaySessionStore) DeleteSession(_ context.Context, id string) (*kagent.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	if !ok {
		return nil, kagent.ErrSessionNotFound
	}
	sess.State = kagent.RuntimeDeleted
	cp := *sess
	return &cp, nil
}

func (s *replaySessionStore) ForceDeleteSession(ctx context.Context, id string) (*kagent.Session, error) {
	return s.DeleteSession(ctx, id)
}

func (s *replaySessionStore) NameSession(_ context.Context, id, name string) (*kagent.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	if !ok {
		return nil, kagent.ErrSessionNotFound
	}
	sess.Name = name
	cp := *sess
	return &cp, nil
}

func (s *replaySessionStore) crash(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess, ok := s.sessions[id]; ok {
		sess.State = kagent.RuntimeFailed
		sess.FailureReason = kagent.ReasonRuntimeCrashed
		sess.FailureMsg = "sandbox OOMKilled"
	}
}

func (s *replaySessionStore) suspend(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess, ok := s.sessions[id]; ok {
		sess.State = kagent.RuntimeSuspended
	}
}

func (s *replaySessionStore) latestSession() *kagent.Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seq == 0 {
		return nil
	}
	sess := s.sessions[fmt.Sprintf("sess-%d", s.seq)]
	if sess == nil {
		return nil
	}
	cp := *sess
	return &cp
}

type replayA2A struct {
	store *replaySessionStore

	mu                    sync.Mutex
	seq                   int
	tasks                 map[string]*kagent.Task
	sentWhileCrashed      bool
	sentWhileDeleted      bool
	cancelCalls           []string
	nextSubscribeBehavior func(ctx context.Context, taskID string, onEvent func(kagent.StreamEvent)) (*kagent.Task, error)
}

func newReplayA2A(store *replaySessionStore) *replayA2A {
	return &replayA2A{
		store: store,
		tasks: make(map[string]*kagent.Task),
	}
}

func (a *replayA2A) Send(_ context.Context, _ kagent.AgentRef, msg kagent.Message) (*kagent.Task, error) {
	sess, err := a.store.GetSession(context.Background(), msg.ContextID)
	a.mu.Lock()
	defer a.mu.Unlock()
	if err == nil && sess != nil {
		if sess.Crashed() {
			a.sentWhileCrashed = true
		}
		if sess.Gone() {
			a.sentWhileDeleted = true
		}
	}
	a.seq++
	id := fmt.Sprintf("task-%d", a.seq)
	t := &kagent.Task{
		ID:        id,
		ContextID: msg.ContextID,
		Status:    kagent.TaskStatus{State: kagent.StateWorking},
		History:   []*kagent.Message{&msg},
	}
	a.tasks[id] = t
	return t, nil
}

func (a *replayA2A) GetTask(_ context.Context, _ kagent.AgentRef, taskID string) (*kagent.Task, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	t, ok := a.tasks[taskID]
	if !ok {
		return nil, kagent.ErrTaskNotFound
	}
	return t, nil
}

func (a *replayA2A) ListTasks(_ context.Context, _ kagent.AgentRef, contextID, _, _ string) (*kagent.TaskPage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var tasks []*kagent.Task
	for _, t := range a.tasks {
		if t.ContextID == contextID {
			tasks = append(tasks, t)
		}
	}
	return &kagent.TaskPage{Tasks: tasks, TotalSize: len(tasks), PageSize: 100}, nil
}

func (a *replayA2A) CancelTask(_ context.Context, _ kagent.AgentRef, taskID string) (*kagent.Task, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cancelCalls = append(a.cancelCalls, taskID)
	t, ok := a.tasks[taskID]
	if !ok {
		return nil, kagent.ErrTaskNotFound
	}
	t.Status.State = kagent.StateCanceled
	return t, nil
}

func (a *replayA2A) Subscribe(ctx context.Context, _ kagent.AgentRef, taskID string, onEvent func(kagent.StreamEvent)) (*kagent.Task, error) {
	a.mu.Lock()
	fn := a.nextSubscribeBehavior
	a.nextSubscribeBehavior = nil
	a.mu.Unlock()
	if fn != nil {
		return fn(ctx, taskID, onEvent)
	}
	onEvent(kagent.StreamEvent{
		ArtifactUpdate: &kagent.ArtifactUpdateEvent{
			TaskID: taskID,
			Artifact: &kagent.Artifact{
				ArtifactID: "ans",
				Parts:      []kagent.Part{{Text: "ok"}},
			},
		},
	})
	a.mu.Lock()
	t := a.tasks[taskID]
	t.Status.State = kagent.StateCompleted
	a.mu.Unlock()
	return t, nil
}

type threadReplay struct {
	t         *testing.T
	store     *replaySessionStore
	a2a       *replayA2A
	inW       *io.PipeWriter
	lines     chan map[string]any
	nextReqID int
	sessionID string
	selected  string
	bound     bool
	openTools map[string]bool
	cleanup   func()
}

func newThreadReplay(t *testing.T, wrapBridge func(http.Handler) http.Handler) *threadReplay {
	t.Helper()
	store := newReplaySessionStore()
	a2a := newReplayA2A(store)
	cfg := bridge.Config{
		DefaultAgentID: "agents/a1",
		Agents: []protocol.AgentDescriptor{
			{Namespace: "agents", Name: "a1", DisplayName: "Agent 1"},
			{Namespace: "agents", Name: "a2", DisplayName: "Agent 2"},
		},
	}
	svc, err := bridge.NewService(cfg, store, a2a, nil, nil)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	svc.SendRetryInitial = 5 * time.Millisecond
	svc.SendRetryMax = 10 * time.Millisecond
	svc.SendRetryBudget = 200 * time.Millisecond

	h := bridge.Handler(svc)
	if wrapBridge != nil {
		h = wrapBridge(h)
	}

	sockDir, err := os.MkdirTemp("/tmp", "t3replay-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	sockPath := filepath.Join(sockDir, "b.sock")
	unixLis, err := net.Listen("unix", sockPath)
	if err != nil {
		_ = os.RemoveAll(sockDir)
		t.Fatalf("listen unix: %v", err)
	}
	httpSrv := &http.Server{Handler: h}
	go func() { _ = httpSrv.Serve(unixLis) }()

	client, err := acp.NewHTTPClient(acp.ClientConfig{SocketPath: sockPath})
	if err != nil {
		_ = httpSrv.Close()
		_ = os.RemoveAll(sockDir)
		t.Fatalf("NewHTTPClient: %v", err)
	}

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	acpSrv, err := acp.NewServer(acp.ServerConfig{
		Bridge:  client,
		In:      inR,
		Out:     outW,
		Version: "replay",
	})
	if err != nil {
		_ = httpSrv.Close()
		_ = os.RemoveAll(sockDir)
		t.Fatalf("NewServer: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	srvDone := make(chan error, 1)
	go func() {
		srvDone <- acpSrv.Serve(ctx)
		_ = outW.Close()
	}()

	lines := make(chan map[string]any, 128)
	go func() {
		scanner := bufio.NewScanner(outR)
		scanner.Buffer(make([]byte, 0, 64<<10), 2<<20)
		for scanner.Scan() {
			var obj map[string]any
			if err := json.Unmarshal(scanner.Bytes(), &obj); err != nil {
				close(lines)
				return
			}
			lines <- obj
		}
		close(lines)
	}()

	r := &threadReplay{
		t:         t,
		store:     store,
		a2a:       a2a,
		inW:       inW,
		lines:     lines,
		openTools: make(map[string]bool),
		cleanup: func() {
			_ = inW.Close()
			cancel()
			<-srvDone
			_ = httpSrv.Close()
			_ = unixLis.Close()
			_ = os.RemoveAll(sockDir)
		},
	}
	t.Cleanup(r.cleanup)

	// Initialize + session/new (model Init).
	resp, _ := r.call("initialize", map[string]any{"protocolVersion": 1})
	if resp["error"] != nil {
		t.Fatalf("initialize: %v", resp["error"])
	}
	resp, _ = r.call("session/new", map[string]any{"cwd": "/repo"})
	if resp["error"] != nil {
		t.Fatalf("session/new: %v", resp["error"])
	}
	r.sessionID = resp["result"].(map[string]any)["sessionId"].(string)
	r.selected = "agents/a1"
	return r
}

func (r *threadReplay) sendAsync(method string, params map[string]any) int {
	r.t.Helper()
	r.nextReqID++
	id := r.nextReqID
	msg := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}
	b, err := json.Marshal(msg)
	if err != nil {
		r.t.Fatalf("marshal: %v", err)
	}
	if _, err := fmt.Fprintf(r.inW, "%s\n", b); err != nil {
		r.t.Fatalf("write stdin: %v", err)
	}
	return id
}

func (r *threadReplay) notify(method string, params map[string]any) {
	r.t.Helper()
	msg := map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	}
	b, err := json.Marshal(msg)
	if err != nil {
		r.t.Fatalf("marshal: %v", err)
	}
	if _, err := fmt.Fprintf(r.inW, "%s\n", b); err != nil {
		r.t.Fatalf("write stdin: %v", err)
	}
}

func (r *threadReplay) waitResponse(wantID int) (map[string]any, []map[string]any) {
	r.t.Helper()
	var notes []map[string]any
	timeout := time.After(10 * time.Second)
	for {
		select {
		case obj, ok := <-r.lines:
			if !ok {
				r.t.Fatalf("EOF waiting for response id=%d", wantID)
			}
			if rawID, ok := obj["id"]; ok && rawID != nil {
				if int(rawID.(float64)) == wantID {
					return obj, notes
				}
			}
			r.observeUpdate(obj)
			notes = append(notes, obj)
		case <-timeout:
			r.t.Fatalf("timeout waiting for response id=%d", wantID)
		}
	}
}

func (r *threadReplay) call(method string, params map[string]any) (map[string]any, []map[string]any) {
	id := r.sendAsync(method, params)
	return r.waitResponse(id)
}

func (r *threadReplay) observeUpdate(obj map[string]any) {
	if obj["method"] != "session/update" {
		return
	}
	upd, _ := obj["params"].(map[string]any)["update"].(map[string]any)
	switch upd["sessionUpdate"] {
	case "tool_call":
		toolID, _ := upd["toolCallId"].(string)
		status, _ := upd["status"].(string)
		if toolID != "" && status != protocol.ToolStatusCompleted && status != protocol.ToolStatusFailed {
			r.openTools[toolID] = true
		}
	case "tool_call_update":
		toolID, _ := upd["toolCallId"].(string)
		status, _ := upd["status"].(string)
		if status == protocol.ToolStatusCompleted || status == protocol.ToolStatusFailed {
			delete(r.openTools, toolID)
		}
	}
}

// checkInvariants asserts the model's safety invariants at idle boundaries.
func (r *threadReplay) checkInvariants(step string) {
	r.t.Helper()
	// NoOrphanedToolCalls
	if len(r.openTools) != 0 {
		r.t.Fatalf("step %s: NoOrphanedToolCalls violated: openTools=%v", step, r.openTools)
	}
	// NoSendToDeletedSession & NoStreamingOnCrashedSession
	r.a2a.mu.Lock()
	crashed := r.a2a.sentWhileCrashed
	deleted := r.a2a.sentWhileDeleted
	r.a2a.mu.Unlock()
	if deleted {
		r.t.Fatalf("step %s: NoSendToDeletedSession violated", step)
	}
	if crashed {
		r.t.Fatalf("step %s: NoStreamingOnCrashedSession violated", step)
	}
	// AgentMatchesBoundSession
	if r.bound {
		sess := r.store.latestSession()
		if sess == nil {
			r.t.Fatalf("step %s: expected materialized kagent session while bound", step)
		}
		gotAgent := protocol.AgentID(sess.AgentNamespace, sess.AgentName)
		if gotAgent != r.selected {
			r.t.Fatalf("step %s: AgentMatchesBoundSession violated: acp=%q kagent=%q", step, r.selected, gotAgent)
		}
	}
}

// TestThreadLifecycleModelReplay replays the full TLA+ witness lifecycle and
// counterexample traces for all 5 bug toggles against the real ACP+Bridge stack.
func TestThreadLifecycleModelReplay(t *testing.T) {
	t.Run("witness_bind_crash_cancel_delete_rebind", func(t *testing.T) {
		r := newThreadReplay(t, nil)

		// 1. SetAgent(a2) while unbound -> allowed.
		resp, _ := r.call("session/set_model", map[string]any{"sessionId": r.sessionID, "modelId": "agents/a2"})
		if resp["error"] != nil {
			t.Fatalf("SetAgent(a2) unbound failed: %v", resp["error"])
		}
		r.selected = "agents/a2"
		r.checkInvariants("SetAgent(a2)")

		// 2. StartCreate + FinishCreate + ReceiveDone + FinishTurn
		resp, _ = r.call("session/prompt", map[string]any{
			"sessionId": r.sessionID,
			"prompt":    []map[string]any{{"type": "text", "text": "turn 1"}},
		})
		if resp["error"] != nil {
			t.Fatalf("turn 1 failed: %v", resp["error"])
		}
		r.bound = true
		firstKagentID := r.store.latestSession().ID
		r.checkInvariants("FinishCreate+FinishTurn")

		// 3. Bug counterexample (switch_agent_while_bound): SetAgent(a1) while bound MUST fail.
		resp, _ = r.call("session/set_model", map[string]any{"sessionId": r.sessionID, "modelId": "agents/a1"})
		if resp["error"] == nil {
			t.Fatalf("SetAgent(a1) while bound unexpectedly succeeded")
		}
		r.checkInvariants("RejectSetAgentWhileBound")

		// 4. Bug counterexample (skip_revert_on_crash): CrashActor -> StartTurn auto-reverts before Send.
		r.store.crash(firstKagentID)
		resp, _ = r.call("session/prompt", map[string]any{
			"sessionId": r.sessionID,
			"prompt":    []map[string]any{{"type": "text", "text": "recover turn"}},
		})
		if resp["error"] != nil {
			t.Fatalf("auto-revert turn failed: %v", resp["error"])
		}
		r.checkInvariants("CrashActor+StartTurn(auto-revert)")

		// 5. Bug counterexample (skip_tool_settlement): EmitToolCall(t1) + CancelStreamingTurn settles t1.
		toolOpened := make(chan struct{})
		r.a2a.mu.Lock()
		r.a2a.nextSubscribeBehavior = func(ctx context.Context, taskID string, onEvent func(kagent.StreamEvent)) (*kagent.Task, error) {
			onEvent(kagent.StreamEvent{
				ArtifactUpdate: &kagent.ArtifactUpdateEvent{
					TaskID: taskID,
					Artifact: &kagent.Artifact{
						ArtifactID: "tool-a",
						Parts: []kagent.Part{{
							Data:     map[string]any{"id": "t1", "name": "bash", "args": map[string]any{"cmd": "sleep 60"}},
							Metadata: map[string]any{kagent.PartTypeKey: kagent.PartToolCall},
						}},
					},
				},
			})
			close(toolOpened)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		r.a2a.mu.Unlock()

		cancelReqID := r.sendAsync("session/prompt", map[string]any{
			"sessionId": r.sessionID,
			"prompt":    []map[string]any{{"type": "text", "text": "long tool"}},
		})
		<-toolOpened
		r.notify("session/cancel", map[string]any{"sessionId": r.sessionID})
		resp, _ = r.waitResponse(cancelReqID)
		if resp["error"] != nil {
			t.Fatalf("cancelled turn returned error: %v", resp["error"])
		}
		if got := resp["result"].(map[string]any)["stopReason"]; got != protocol.StopCancelled {
			t.Fatalf("stopReason = %v, want cancelled", got)
		}
		r.checkInvariants("EmitToolCall+CancelStreamingTurn")

		// 6. Bug counterexample (reuse_create_key_after_delete): DeleteSession -> SetAgent(a1) -> fresh create.
		resp, _ = r.call("session/prompt", map[string]any{
			"sessionId": r.sessionID,
			"prompt":    []map[string]any{{"type": "text", "text": "/ate-delete"}},
		})
		if resp["error"] != nil {
			t.Fatalf("/ate-delete failed: %v", resp["error"])
		}
		r.bound = false
		r.checkInvariants("DeleteSession")

		resp, _ = r.call("session/set_model", map[string]any{"sessionId": r.sessionID, "modelId": "agents/a1"})
		if resp["error"] != nil {
			t.Fatalf("SetAgent(a1) after /ate-delete failed: %v", resp["error"])
		}
		r.selected = "agents/a1"
		r.checkInvariants("SetAgent(a1)AfterDelete")

		resp, _ = r.call("session/prompt", map[string]any{
			"sessionId": r.sessionID,
			"prompt":    []map[string]any{{"type": "text", "text": "fresh gen 2 turn"}},
		})
		if resp["error"] != nil {
			t.Fatalf("gen 2 turn after /ate-delete failed: %v", resp["error"])
		}
		if got := resp["result"].(map[string]any)["stopReason"]; got != protocol.StopEndTurn {
			t.Fatalf("gen 2 stopReason = %v, want end_turn", got)
		}
		r.bound = true
		secondKagentID := r.store.latestSession().ID
		if secondKagentID == firstKagentID {
			t.Fatalf("reused deleted session ID %q after /ate-delete", secondKagentID)
		}
		r.checkInvariants("ReboundAfterDelete(Witness)")
	})

	t.Run("truncated_sse_stream_never_reports_end_turn", func(t *testing.T) {
		// Bug counterexample (silent_truncated_stream): truncate SSE response right after a tool_call
		// without emitting EventDone. Server must settle the tool as failed and return JSON-RPC error.
		r := newThreadReplay(t, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/turns") {
					w.Header().Set("Content-Type", "text/event-stream")
					w.WriteHeader(http.StatusOK)
					ev, _ := json.Marshal(protocol.TurnEvent{
						Type:       protocol.EventToolCall,
						TaskID:     "task-trunc",
						ToolCallID: "t1",
						ToolName:   "bash",
						ToolStatus: protocol.ToolStatusInProgress,
					})
					_, _ = fmt.Fprintf(w, "data: %s\n\n", ev)
					return // premature EOF without EventDone
				}
				next.ServeHTTP(w, req)
			})
		})

		resp, _ := r.call("session/prompt", map[string]any{
			"sessionId": r.sessionID,
			"prompt":    []map[string]any{{"type": "text", "text": "drop mid-stream"}},
		})
		if resp["error"] == nil {
			t.Fatalf("NoSilentTruncatedTurn violated: truncated stream returned result %v instead of error", resp["result"])
		}
		r.bound = true
		r.checkInvariants("StreamTruncated")
	})

	t.Run("cancel_during_create_preserves_binding_and_exits_cancelled", func(t *testing.T) {
		r := newThreadReplay(t, nil)
		inCreate := make(chan struct{})
		releaseCreate := make(chan struct{})
		r.store.mu.Lock()
		r.store.beforeCre = func() {
			close(inCreate)
			<-releaseCreate
		}
		r.store.mu.Unlock()

		reqID := r.sendAsync("session/prompt", map[string]any{
			"sessionId": r.sessionID,
			"prompt":    []map[string]any{{"type": "text", "text": "cancel while creating"}},
		})
		<-inCreate
		r.notify("session/cancel", map[string]any{"sessionId": r.sessionID})
		close(releaseCreate)

		resp, _ := r.waitResponse(reqID)
		if resp["error"] != nil {
			t.Fatalf("cancel during create returned error: %v", resp["error"])
		}
		if got := resp["result"].(map[string]any)["stopReason"]; got != protocol.StopCancelled {
			t.Fatalf("stopReason = %v, want cancelled", got)
		}
		r.checkInvariants("CancelDuringCreate")
	})
}

func TestRetryPromptAfterCreateError(t *testing.T) {
	var rejectOnce sync.Once
	r := newThreadReplay(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method == http.MethodPost && req.URL.Path == "/v1/threads" {
				reject := false
				rejectOnce.Do(func() { reject = true })
				if reject {
					http.Error(w, "session store unavailable", http.StatusServiceUnavailable)
					return
				}
			}
			next.ServeHTTP(w, req)
		})
	})
	params := map[string]any{"sessionId": r.sessionID, "prompt": []map[string]any{{"type": "text", "text": "hello"}}}
	resp, _ := r.call("session/prompt", params)
	rpcErr, _ := resp["error"].(map[string]any)
	message, _ := rpcErr["message"].(string)
	if rpcErr["code"] != float64(acp.ErrCodeServerError) || !strings.Contains(message, "session store unavailable") {
		t.Fatalf("create failure response = %v", resp)
	}
	if sess := r.store.latestSession(); sess != nil {
		t.Fatalf("session created on rejected request: %v", sess.ID)
	}
	resp, _ = r.call("session/prompt", params)
	result, _ := resp["result"].(map[string]any)
	if result["stopReason"] != protocol.StopEndTurn {
		t.Fatalf("retry response = %v, want completed turn", resp)
	}
	r.bound = true
	r.checkInvariants("retry create")
}

func TestServeInputTermination(t *testing.T) {
	readErr := errors.New("input disconnected")
	const request = `{"jsonrpc":"2.0","id":7,"method":"initialize"}`
	for _, tc := range []struct {
		name      string
		input     string
		terminal  error
		wantReply bool
	}{
		{"idle EOF", "", io.EOF, false},
		{"whitespace then failure", " \n\t", readErr, false},
		{"final request at EOF", request, io.EOF, true},
		{"final request with read error", request, readErr, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, err := acp.NewHTTPClient(acp.ClientConfig{SocketPath: filepath.Join(t.TempDir(), "unused.sock")})
			if err != nil {
				t.Fatal(err)
			}
			var out strings.Builder
			in := io.MultiReader(strings.NewReader(tc.input), iotest.ErrReader(tc.terminal))
			srv, err := acp.NewServer(acp.ServerConfig{Bridge: client, In: in, Out: &out})
			if err != nil {
				t.Fatal(err)
			}
			err = srv.Serve(context.Background())
			if tc.terminal == io.EOF && err != nil || tc.terminal != io.EOF && !errors.Is(err, tc.terminal) {
				t.Fatalf("Serve returned %v for terminal read %v", err, tc.terminal)
			}
			if !tc.wantReply {
				if out.Len() != 0 {
					t.Fatalf("unexpected output %q", out.String())
				}
				return
			}
			var reply struct {
				ID     int
				Result acp.InitializeResult
			}
			if err := json.Unmarshal([]byte(out.String()), &reply); err != nil {
				t.Fatal(err)
			}
			if reply.ID != 7 || reply.Result.ProtocolVersion != acp.ProtocolVersion {
				t.Fatalf("unexpected final reply %s", out.String())
			}
		})
	}
}
