package t3ate_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/acp"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/bridge"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// Replay of the thread lifecycle model (specs/thread_lifecycle.tla) against
// the real acp.Server, acp.HTTPClient, bridge.Handler, and bridge.Service over
// a Unix domain socket backed by direct-ATE MemoryThreadStore and controllable
// TurnRunner.
//
// Invariants checked after every step:
//   - AgentMatchesBoundSession: bound session's agent never diverges from ACP selection.
//   - NoSendToDeletedSession: turns never execute against a deleted thread.
//   - NoStreamingOnCrashedSession: turns never stream on a crashed thread without revert.
//   - NoOrphanedToolCalls: every opened tool_call reaches a terminal status before idle.
//   - NoSilentTruncatedTurn: a turn without EventDone never returns end_turn.

type replayTurnRunner struct {
	mu              sync.Mutex
	store           *bridge.MemoryThreadStore
	truncateNext    bool
	emitToolCall    bool
	sendToDeleted   bool
	streamOnCrashed bool
}

func (r *replayTurnRunner) RunTurn(
	_ context.Context,
	thread *bridge.ThreadRecord,
	_ protocol.AgentDescriptor,
	req protocol.TurnRequest,
	emit func(protocol.TurnEvent) error,
) (string, string, error) {
	r.mu.Lock()
	truncate := r.truncateNext
	r.truncateNext = false
	withTool := r.emitToolCall
	r.emitToolCall = false
	r.mu.Unlock()

	current, err := r.store.GetThread(context.Background(), thread.ID)
	if err == nil {
		if current.Gone() {
			r.mu.Lock()
			r.sendToDeleted = true
			r.mu.Unlock()
		}
		if current.Crashed() {
			r.mu.Lock()
			r.streamOnCrashed = true
			r.mu.Unlock()
		}
	}

	turnID := req.MessageID
	if err := emit(protocol.TurnEvent{Type: protocol.EventStarted, TaskID: turnID}); err != nil {
		return turnID, "", err
	}
	if withTool {
		if err := emit(protocol.TurnEvent{
			Type:       protocol.EventToolCall,
			TaskID:     turnID,
			ToolCallID: "tool-1",
			ToolName:   "bash",
			ToolStatus: protocol.ToolStatusInProgress,
		}); err != nil {
			return turnID, "", err
		}
		if err := emit(protocol.TurnEvent{
			Type:       protocol.EventToolResult,
			TaskID:     turnID,
			ToolCallID: "tool-1",
			ToolName:   "bash",
			ToolStatus: protocol.ToolStatusCompleted,
		}); err != nil {
			return turnID, "", err
		}
	}
	if err := emit(protocol.TurnEvent{Type: protocol.EventText, TaskID: turnID, Text: "ok"}); err != nil {
		return turnID, "", err
	}
	if truncate {
		return turnID, "ok", errors.New("stream truncated before done")
	}
	if err := emit(protocol.TurnEvent{
		Type:       protocol.EventDone,
		TaskID:     turnID,
		StopReason: protocol.StopEndTurn,
		TaskState:  "COMPLETED",
	}); err != nil {
		return turnID, "", err
	}
	return turnID, "ok", nil
}

func (r *replayTurnRunner) WatchTurn(_ context.Context, _ *bridge.ThreadRecord, _ protocol.AgentDescriptor, _ func(protocol.TurnEvent) error) error {
	return nil
}

func (r *replayTurnRunner) CancelTurn(_ context.Context, _ *bridge.ThreadRecord, _ protocol.AgentDescriptor, _ string) error {
	return nil
}

func TestThreadLifecycleReplayInvariants(t *testing.T) {
	store := bridge.NewMemoryThreadStore()
	runner := &replayTurnRunner{store: store}
	cfg := bridge.Config{
		DefaultAgentID: "t3-operator/t3-operator",
		Agents: []protocol.AgentDescriptor{
			{ID: "t3-operator/t3-operator", Namespace: "t3-operator", Name: "t3-operator", Atespace: "t3-operator", PoolClass: protocol.PoolClassSystrap, Model: "test-model"},
			{ID: "factory-r-homelab/coder-v2", Namespace: "factory-r-homelab", Name: "coder-v2", Atespace: "factory-r-homelab", PoolClass: protocol.PoolClassKVM, Model: "test-model"},
		},
	}

	svc, err := bridge.NewService(cfg, store, runner, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	sockDir, err := os.MkdirTemp("/tmp", "t3-ate-replay-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "bridge.sock")

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	httpSrv := &http.Server{Handler: bridge.Handler(svc)}
	go func() { _ = httpSrv.Serve(ln) }()
	t.Cleanup(func() { _ = httpSrv.Close() })

	bridgeClient, err := acp.NewHTTPClient(acp.ClientConfig{SocketPath: sockPath})
	if err != nil {
		t.Fatal(err)
	}

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	acpSrv, err := acp.NewServer(acp.ServerConfig{
		Bridge:            bridgeClient,
		In:                inR,
		Out:               outW,
		Version:           "2.0.0-replay",
		DisableGitContext: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = acpSrv.Serve(ctx) }()

	enc := json.NewEncoder(inW)
	rd := bufio.NewReader(outR)
	seq := 0
	send := func(method string, params any) (json.RawMessage, *acp.RPCError, []string) {
		seq++
		if err := enc.Encode(map[string]any{"jsonrpc": "2.0", "id": seq, "method": method, "params": params}); err != nil {
			t.Fatal(err)
		}
		var notes []string
		for {
			line, err := rd.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			var msg struct {
				ID     *int            `json:"id"`
				Result json.RawMessage `json:"result"`
				Error  *acp.RPCError   `json:"error"`
			}
			if err := json.Unmarshal([]byte(line), &msg); err != nil {
				t.Fatal(err)
			}
			if msg.ID == nil {
				notes = append(notes, line)
				continue
			}
			return msg.Result, msg.Error, notes
		}
	}

	send("initialize", map[string]any{"protocolVersion": 1})
	rawNew, rpcErr, _ := send("session/new", map[string]any{"cwd": t.TempDir()})
	if rpcErr != nil {
		t.Fatalf("session/new error: %+v", rpcErr)
	}
	var newRes struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(rawNew, &newRes)
	sid := newRes.SessionID

	// 1. Turn with tool call settles tool call before returning end_turn (NoOrphanedToolCalls).
	runner.emitToolCall = true
	res, rpcErr, notes := send("session/prompt", map[string]any{
		"sessionId": sid,
		"prompt":    []map[string]any{{"type": "text", "text": "run tool"}},
	})
	if rpcErr != nil || !strings.Contains(string(res), "end_turn") {
		t.Fatalf("first turn failed: res=%s err=%+v", res, rpcErr)
	}
	joinedNotes := strings.Join(notes, "\n")
	if !strings.Contains(joinedNotes, `"tool_call"`) || !strings.Contains(joinedNotes, `"completed"`) {
		t.Fatalf("expected settled tool_call update in %s", joinedNotes)
	}

	// 2. Switching agent while bound is forbidden (AgentMatchesBoundSession).
	_, rpcErr, _ = send("session/set_model", map[string]any{
		"sessionId": sid,
		"modelId":   "factory-r-homelab/coder-v2",
	})
	if rpcErr == nil {
		t.Fatal("expected error switching agent while session is bound")
	}

	// 3. Crashed thread auto-reverts before next turn (NoStreamingOnCrashedSession).
	threads, err := store.ListThreads(context.Background(), "")
	if err != nil || len(threads) != 1 {
		t.Fatalf("expected 1 materialized thread, got %d err=%v", len(threads), err)
	}
	firstThreadID := threads[0].ID
	if _, err := store.MarkCrashed(context.Background(), firstThreadID, "crash", "boom"); err != nil {
		t.Fatal(err)
	}
	res, rpcErr, _ = send("session/prompt", map[string]any{
		"sessionId": sid,
		"prompt":    []map[string]any{{"type": "text", "text": "recover"}},
	})
	if rpcErr != nil || !strings.Contains(string(res), "end_turn") {
		t.Fatalf("crash recovery turn failed: res=%s err=%+v", res, rpcErr)
	}
	if runner.streamOnCrashed {
		t.Fatal("violated NoStreamingOnCrashedSession")
	}

	// 4. Truncated stream never returns silent end_turn (NoSilentTruncatedTurn).
	runner.truncateNext = true
	res, rpcErr, _ = send("session/prompt", map[string]any{
		"sessionId": sid,
		"prompt":    []map[string]any{{"type": "text", "text": "truncate"}},
	})
	if rpcErr == nil && strings.Contains(string(res), "end_turn") {
		t.Fatalf("violated NoSilentTruncatedTurn: got %s", res)
	}

	// 5. /ate-delete unbinds and rotates create request key so next turn creates a brand new thread (NoSendToDeletedSession).
	_, rpcErr, _ = send("session/prompt", map[string]any{
		"sessionId": sid,
		"prompt":    []map[string]any{{"type": "text", "text": "/ate-delete"}},
	})
	if rpcErr != nil {
		t.Fatalf("/ate-delete failed: %+v", rpcErr)
	}
	// Switching agent is allowed again once unbound.
	_, rpcErr, _ = send("session/set_model", map[string]any{
		"sessionId": sid,
		"modelId":   "factory-r-homelab/coder-v2",
	})
	if rpcErr != nil {
		t.Fatalf("expected agent switch after /ate-delete to succeed: %+v", rpcErr)
	}
	res, rpcErr, _ = send("session/prompt", map[string]any{
		"sessionId": sid,
		"prompt":    []map[string]any{{"type": "text", "text": "fresh turn"}},
	})
	if rpcErr != nil || !strings.Contains(string(res), "end_turn") {
		t.Fatalf("post-delete turn failed: res=%s err=%+v", res, rpcErr)
	}
	if runner.sendToDeleted {
		t.Fatal("violated NoSendToDeletedSession")
	}
	allAfter, _ := store.ListThreads(context.Background(), "")
	if len(allAfter) != 2 {
		t.Fatalf("expected 2 distinct threads (1 deleted + 1 fresh), got %d", len(allAfter))
	}

	_ = inW.Close()
	_ = outR.Close()
}
