package t3ate_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/acp"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/ate"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/bridge"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// fakeKagentSessions is an in-memory kagent SessionStore for full-stack e2e testing.
type fakeKagentSessions struct {
	mu       sync.Mutex
	seq      int
	sessions map[string]*kagent.Session
}

func (f *fakeKagentSessions) CreateSession(_ context.Context, agent kagent.AgentRef, _ string) (*kagent.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sessions == nil {
		f.sessions = map[string]*kagent.Session{}
	}
	f.seq++
	id := fmt.Sprintf("sess-%d", f.seq)
	s := &kagent.Session{
		ID:               id,
		ContextID:        id,
		AgentNamespace:   agent.Namespace,
		AgentName:        agent.Name,
		PreparedRevision: "rev-1",
		State:            kagent.RuntimeReady,
		CreatedAt:        time.Now().UTC(),
	}
	f.sessions[id] = s
	cp := *s
	return &cp, nil
}

func (f *fakeKagentSessions) GetSession(_ context.Context, id string) (*kagent.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[id]
	if !ok {
		return nil, kagent.ErrSessionNotFound
	}
	cp := *s
	return &cp, nil
}

func (f *fakeKagentSessions) RevertSession(_ context.Context, id string) (*kagent.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[id]
	if !ok {
		return nil, kagent.ErrSessionNotFound
	}
	s.State = kagent.RuntimeSuspended
	s.FailureReason = ""
	cp := *s
	return &cp, nil
}

func (f *fakeKagentSessions) ListSessions(_ context.Context, agent kagent.AgentRef, _ string) ([]*kagent.Session, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*kagent.Session
	for _, s := range f.sessions {
		if s.AgentNamespace == agent.Namespace && s.AgentName == agent.Name {
			cp := *s
			out = append(out, &cp)
		}
	}
	return out, "", nil
}

func (f *fakeKagentSessions) DeleteSession(_ context.Context, id string) (*kagent.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[id]
	if !ok {
		return nil, kagent.ErrSessionNotFound
	}
	s.State = kagent.RuntimeDeleted
	cp := *s
	return &cp, nil
}

func (f *fakeKagentSessions) ForceDeleteSession(ctx context.Context, id string) (*kagent.Session, error) {
	return f.DeleteSession(ctx, id)
}

func (f *fakeKagentSessions) NameSession(_ context.Context, id, name string) (*kagent.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[id]
	if !ok {
		return nil, kagent.ErrSessionNotFound
	}
	s.Name = name
	cp := *s
	return &cp, nil
}

type fakeKagentA2A struct {
	mu    sync.Mutex
	tasks map[string]*kagent.Task
}

func (f *fakeKagentA2A) Send(_ context.Context, _ kagent.AgentRef, msg kagent.Message) (*kagent.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tasks == nil {
		f.tasks = map[string]*kagent.Task{}
	}
	id := "task-" + msg.MessageID
	t := &kagent.Task{
		ID:        id,
		ContextID: msg.ContextID,
		Status:    kagent.TaskStatus{State: kagent.StateWorking},
		History:   []*kagent.Message{&msg},
	}
	f.tasks[id] = t
	return t, nil
}

func (f *fakeKagentA2A) GetTask(_ context.Context, _ kagent.AgentRef, taskID string) (*kagent.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[taskID]
	if !ok {
		return nil, kagent.ErrTaskNotFound
	}
	return t, nil
}

func (f *fakeKagentA2A) ListTasks(_ context.Context, _ kagent.AgentRef, contextID, _, _ string) (*kagent.TaskPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var tasks []*kagent.Task
	for _, t := range f.tasks {
		if t.ContextID == contextID {
			tasks = append(tasks, t)
		}
	}
	return &kagent.TaskPage{Tasks: tasks, TotalSize: len(tasks), PageSize: 100}, nil
}

func (f *fakeKagentA2A) CancelTask(_ context.Context, _ kagent.AgentRef, taskID string) (*kagent.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[taskID]
	if !ok {
		return nil, kagent.ErrTaskNotFound
	}
	t.Status.State = kagent.StateCanceled
	return t, nil
}

func (f *fakeKagentA2A) Subscribe(_ context.Context, _ kagent.AgentRef, taskID string, onEvent func(kagent.StreamEvent)) (*kagent.Task, error) {
	// Emit a tool call, tool result, and incremental answer chunks.
	onEvent(kagent.StreamEvent{
		ArtifactUpdate: &kagent.ArtifactUpdateEvent{
			TaskID: taskID,
			Artifact: &kagent.Artifact{
				ArtifactID: "tool-1",
				Parts: []kagent.Part{{
					Data:     map[string]any{"id": "call-1", "name": "read_file", "args": map[string]any{"path": "README.md"}},
					Metadata: map[string]any{kagent.PartTypeKey: kagent.PartToolCall},
				}},
			},
		},
	})
	onEvent(kagent.StreamEvent{
		ArtifactUpdate: &kagent.ArtifactUpdateEvent{
			TaskID: taskID,
			Artifact: &kagent.Artifact{
				ArtifactID: "tool-1",
				Parts: []kagent.Part{{
					Data:     map[string]any{"id": "call-1", "name": "read_file", "response": "ok"},
					Metadata: map[string]any{kagent.PartTypeKey: kagent.PartToolResponse},
				}},
			},
		},
	})
	onEvent(kagent.StreamEvent{
		ArtifactUpdate: &kagent.ArtifactUpdateEvent{
			TaskID: taskID,
			Artifact: &kagent.Artifact{
				ArtifactID: "ans-1",
				Parts:      []kagent.Part{{Text: "Hello from "}},
			},
		},
	})
	onEvent(kagent.StreamEvent{
		ArtifactUpdate: &kagent.ArtifactUpdateEvent{
			TaskID: taskID,
			Append: true,
			Artifact: &kagent.Artifact{
				ArtifactID: "ans-1",
				Parts:      []kagent.Part{{Text: "kagent + ate.dev!"}},
			},
		},
	})

	f.mu.Lock()
	t := f.tasks[taskID]
	t.Status.State = kagent.StateCompleted
	t.Artifacts = []*kagent.Artifact{{
		ArtifactID: "ans-1",
		Parts:      []kagent.Part{{Text: "Hello from kagent + ate.dev!"}},
	}}
	f.mu.Unlock()
	return t, nil
}

// startFakeAteServer starts a real in-process gRPC server implementing
// substrate.ateapi.v1.Control for GetActor, SuspendActor, and GetActorEgressPolicy.
func startFakeAteServer(t *testing.T) (*ate.Client, func()) {
	t.Helper()
	var mu sync.Mutex
	state := uint64(2) // ACTOR_STATE_RUNNING

	encodeActor := func(atespace, name string, st uint64) []byte {
		var meta []byte
		meta = protowire.AppendTag(meta, 1, protowire.BytesType)
		meta = protowire.AppendString(meta, atespace)
		meta = protowire.AppendTag(meta, 2, protowire.BytesType)
		meta = protowire.AppendString(meta, name)

		var wa []byte
		wa = protowire.AppendTag(wa, 2, protowire.BytesType)
		wa = protowire.AppendString(wa, "explorer-pool")
		wa = protowire.AppendTag(wa, 3, protowire.BytesType)
		wa = protowire.AppendString(wa, "explorer-pool-abc")
		wa = protowire.AppendTag(wa, 7, protowire.BytesType)
		wa = protowire.AppendString(wa, "worker-a")

		var status []byte
		status = protowire.AppendTag(status, 1, protowire.VarintType)
		status = protowire.AppendVarint(status, st)
		status = protowire.AppendTag(status, 2, protowire.BytesType)
		status = protowire.AppendBytes(status, wa)

		var actor []byte
		actor = protowire.AppendTag(actor, 1, protowire.BytesType)
		actor = protowire.AppendBytes(actor, meta)
		actor = protowire.AppendTag(actor, 5, protowire.BytesType)
		actor = protowire.AppendBytes(actor, status)
		return actor
	}

	encodeEgress := func() []byte {
		var httpsRule []byte
		httpsRule = protowire.AppendTag(httpsRule, 1, protowire.BytesType)
		httpsRule = protowire.AppendString(httpsRule, "github.com")
		var rule []byte
		rule = protowire.AppendTag(rule, 2, protowire.BytesType)
		rule = protowire.AppendBytes(rule, httpsRule)

		var meta []byte
		meta = protowire.AppendTag(meta, 2, protowire.BytesType)
		meta = protowire.AppendString(meta, "default")

		var ep []byte
		ep = protowire.AppendTag(ep, 1, protowire.BytesType)
		ep = protowire.AppendBytes(ep, meta)
		ep = protowire.AppendTag(ep, 2, protowire.BytesType)
		ep = protowire.AppendBytes(ep, rule)
		return ep
	}

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen fake ate: %v", err)
	}
	srv := grpc.NewServer(grpc.ForceServerCodecV2(ate.RawCodec()))
	srv.RegisterService(&grpc.ServiceDesc{
		ServiceName: "substrate.ateapi.v1.Control",
		HandlerType: (*any)(nil),
		Methods: []grpc.MethodDesc{
			{
				MethodName: "GetActor",
				Handler: func(_ any, _ context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
					var req ate.RawMessage
					if err := dec(&req); err != nil {
						return nil, err
					}
					mu.Lock()
					st := state
					mu.Unlock()
					resp := ate.RawMessage(encodeActor("discord-explorer", "session-sess-1", st))
					return &resp, nil
				},
			},
			{
				MethodName: "SuspendActor",
				Handler: func(_ any, _ context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
					var req ate.RawMessage
					if err := dec(&req); err != nil {
						return nil, err
					}
					mu.Lock()
					state = 4 // ACTOR_STATE_SUSPENDED
					st := state
					mu.Unlock()
					var wrap []byte
					wrap = protowire.AppendTag(wrap, 1, protowire.BytesType)
					wrap = protowire.AppendBytes(wrap, encodeActor("discord-explorer", "session-sess-1", st))
					resp := ate.RawMessage(wrap)
					return &resp, nil
				},
			},
			{
				MethodName: "GetActorEgressPolicy",
				Handler: func(_ any, _ context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
					var req ate.RawMessage
					if err := dec(&req); err != nil {
						return nil, err
					}
					resp := ate.RawMessage(encodeEgress())
					return &resp, nil
				},
			},
			{
				MethodName: "ListActors",
				Handler: func(_ any, _ context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
					var req ate.RawMessage
					if err := dec(&req); err != nil {
						return nil, err
					}
					mu.Lock()
					st := state
					mu.Unlock()
					var listResp []byte
					listResp = protowire.AppendTag(listResp, 1, protowire.BytesType)
					listResp = protowire.AppendBytes(listResp, encodeActor("discord-explorer", "session-sess-1", st))
					resp := ate.RawMessage(listResp)
					return &resp, nil
				},
			},
		},
	}, new(any))

	go func() { _ = srv.Serve(lis) }()

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		srv.Stop()
		t.Fatalf("dial fake ate: %v", err)
	}
	return ate.NewClient(conn), func() {
		_ = conn.Close()
		srv.Stop()
		_ = lis.Close()
	}
}

func TestEndToEndACPToBridgeOverUnixSocket(t *testing.T) {
	ateClient, stopAte := startFakeAteServer(t)
	defer stopAte()

	cfg := bridge.Config{
		DefaultAgentID: "discord-explorer/explorer",
		Agents: []protocol.AgentDescriptor{
			{
				Namespace:   "discord-explorer",
				Name:        "explorer",
				DisplayName: "Explorer (Claude)",
				Description: "Read-only research sandbox",
				Harness:     "claude",
			},
			{
				Namespace:   "factory-discord-operator",
				Name:        "bosun-operator",
				DisplayName: "Bosun Operator",
				Description: "Cluster operator agent",
				Harness:     "codex",
			},
		},
	}

	svc, err := bridge.NewService(cfg, &fakeKagentSessions{}, &fakeKagentA2A{}, ateClient, nil)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	sockDir, err := os.MkdirTemp("/tmp", "t3ate-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "b.sock")
	unixLis, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	httpSrv := &http.Server{Handler: bridge.Handler(svc)}
	go func() { _ = httpSrv.Serve(unixLis) }()
	defer func() {
		_ = httpSrv.Close()
		_ = unixLis.Close()
	}()

	client, err := acp.NewHTTPClient(acp.ClientConfig{SocketPath: sockPath})
	if err != nil {
		t.Fatalf("NewHTTPClient: %v", err)
	}

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	acpSrv, err := acp.NewServer(acp.ServerConfig{
		Bridge:  client,
		In:      inR,
		Out:     outW,
		Version: "test",
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srvDone := make(chan error, 1)
	go func() {
		srvDone <- acpSrv.Serve(ctx)
		_ = outW.Close()
	}()

	lines := make(chan map[string]any, 64)
	scanErr := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(outR)
		scanner.Buffer(make([]byte, 0, 64<<10), 2<<20)
		for scanner.Scan() {
			var obj map[string]any
			if err := json.Unmarshal(scanner.Bytes(), &obj); err != nil {
				scanErr <- err
				close(lines)
				return
			}
			lines <- obj
		}
		scanErr <- scanner.Err()
		close(lines)
	}()

	send := func(msg map[string]any) {
		t.Helper()
		b, err := json.Marshal(msg)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if _, err := fmt.Fprintf(inW, "%s\n", b); err != nil {
			t.Fatalf("write stdin: %v", err)
		}
	}

	readUntilResponse := func(wantID int) (map[string]any, []map[string]any) {
		t.Helper()
		var notes []map[string]any
		timeout := time.After(10 * time.Second)
		for {
			select {
			case obj, ok := <-lines:
				if !ok {
					t.Fatalf("EOF waiting for response id=%d (scanErr=%v)", wantID, <-scanErr)
				}
				if rawID, ok := obj["id"]; ok && rawID != nil {
					if int(rawID.(float64)) == wantID {
						return obj, notes
					}
				}
				notes = append(notes, obj)
			case <-timeout:
				t.Fatalf("timeout waiting for response id=%d", wantID)
			}
		}
	}

	// 1. Initialize
	send(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": 1}})
	resp, _ := readUntilResponse(1)
	if resp["error"] != nil {
		t.Fatalf("initialize error: %v", resp["error"])
	}

	// 2. session/new (lazy, with non-empty mcpServers like T3 Code sends)
	send(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "session/new",
		"params": map[string]any{
			"cwd":        "/repo",
			"mcpServers": []map[string]any{{"name": "t3-code", "command": "/bin/true"}},
		},
	})
	resp, _ = readUntilResponse(2)
	if resp["error"] != nil {
		t.Fatalf("session/new error: %v", resp["error"])
	}
	sessionID := resp["result"].(map[string]any)["sessionId"].(string)

	// 3. Regular prompt turn -> materializes session, runs tool call + streams answer chunks
	send(map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "session/prompt",
		"params": map[string]any{
			"sessionId": sessionID,
			"prompt":    []map[string]any{{"type": "text", "text": "hello"}},
		},
	})
	resp, notes := readUntilResponse(3)
	if resp["error"] != nil {
		t.Fatalf("session/prompt error: %v", resp["error"])
	}
	if got := resp["result"].(map[string]any)["stopReason"]; got != "end_turn" {
		t.Fatalf("stopReason = %v, want end_turn", got)
	}
	var gotText strings.Builder
	var sawToolStart, sawToolDone bool
	for _, n := range notes {
		if n["method"] != "session/update" {
			continue
		}
		upd := n["params"].(map[string]any)["update"].(map[string]any)
		switch upd["sessionUpdate"] {
		case "agent_message_chunk":
			gotText.WriteString(upd["content"].(map[string]any)["text"].(string))
		case "tool_call":
			sawToolStart = true
		case "tool_call_update":
			if upd["status"] == "completed" {
				sawToolDone = true
			}
		}
	}
	if gotText.String() != "Hello from kagent + ate.dev!" {
		t.Fatalf("streamed text = %q, want %q", gotText.String(), "Hello from kagent + ate.dev!")
	}
	if !sawToolStart || !sawToolDone {
		t.Fatalf("expected tool_call (%v) and completed tool_call_update (%v)", sawToolStart, sawToolDone)
	}

	// 4. /ate-status -> queries real ate.Client gRPC and reports RUNNING + github.com egress rule
	send(map[string]any{
		"jsonrpc": "2.0",
		"id":      4,
		"method":  "session/prompt",
		"params": map[string]any{
			"sessionId": sessionID,
			"prompt":    []map[string]any{{"type": "text", "text": "/ate-status"}},
		},
	})
	resp, notes = readUntilResponse(4)
	if resp["error"] != nil {
		t.Fatalf("/ate-status error: %v", resp["error"])
	}
	var statusOut strings.Builder
	for _, n := range notes {
		if n["method"] != "session/update" {
			continue
		}
		upd := n["params"].(map[string]any)["update"].(map[string]any)
		if upd["sessionUpdate"] == "agent_message_chunk" {
			statusOut.WriteString(upd["content"].(map[string]any)["text"].(string))
		}
	}
	if !strings.Contains(statusOut.String(), "RUNNING") || !strings.Contains(statusOut.String(), "github.com") {
		t.Fatalf("/ate-status output missing expected ate actor/egress details:\n%s", statusOut.String())
	}

	// 5. /ate-suspend -> calls real ate.Client SuspendActor gRPC and reports SUSPENDED
	send(map[string]any{
		"jsonrpc": "2.0",
		"id":      5,
		"method":  "session/prompt",
		"params": map[string]any{
			"sessionId": sessionID,
			"prompt":    []map[string]any{{"type": "text", "text": "/ate-suspend sync"}},
		},
	})
	resp, notes = readUntilResponse(5)
	if resp["error"] != nil {
		t.Fatalf("/ate-suspend error: %v", resp["error"])
	}
	var suspendOut strings.Builder
	for _, n := range notes {
		if n["method"] != "session/update" {
			continue
		}
		upd := n["params"].(map[string]any)["update"].(map[string]any)
		if upd["sessionUpdate"] == "agent_message_chunk" {
			suspendOut.WriteString(upd["content"].(map[string]any)["text"].(string))
		}
	}
	if !strings.Contains(suspendOut.String(), "SUSPENDED") {
		t.Fatalf("/ate-suspend output missing SUSPENDED:\n%s", suspendOut.String())
	}

	// 6. /ate-factory -> queries real ate.Client ListActors gRPC and lists session-sess-1 as SUSPENDED
	send(map[string]any{
		"jsonrpc": "2.0",
		"id":      6,
		"method":  "session/prompt",
		"params": map[string]any{
			"sessionId": sessionID,
			"prompt":    []map[string]any{{"type": "text", "text": "/ate-factory"}},
		},
	})
	resp, notes = readUntilResponse(6)
	if resp["error"] != nil {
		t.Fatalf("/ate-factory error: %v", resp["error"])
	}
	var factoryOut strings.Builder
	for _, n := range notes {
		if n["method"] != "session/update" {
			continue
		}
		upd := n["params"].(map[string]any)["update"].(map[string]any)
		if upd["sessionUpdate"] == "agent_message_chunk" {
			factoryOut.WriteString(upd["content"].(map[string]any)["text"].(string))
		}
	}
	if !strings.Contains(factoryOut.String(), "session-sess-1") || !strings.Contains(factoryOut.String(), "SUSPENDED") {
		t.Fatalf("/ate-factory output missing expected actor details:\n%s", factoryOut.String())
	}

	_ = inW.Close()
	if err := <-srvDone; err != nil {
		t.Fatalf("acp server exit: %v", err)
	}
}
