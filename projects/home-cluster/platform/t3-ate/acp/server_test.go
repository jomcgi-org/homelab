package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// mockBridge is an in-memory BridgeClient test double.
type mockBridge struct {
	mu sync.Mutex

	agentsResp  *protocol.AgentsResponse
	threads     []protocol.ThreadSummary
	details     map[string]*protocol.ThreadDetail
	histories   map[string]*protocol.HistoryResponse
	createCalls []protocol.CreateThreadRequest
	byRequestID map[string]*protocol.ThreadDetail
	historyHits int
	cancelCalls []struct {
		sessionID string
		taskID    string
	}
	suspendCalls []struct {
		sessionID string
		mode      string
	}
	revertCalls []string
	revertErr   error
	deleteCalls []struct {
		sessionID string
		force     bool
	}
	turnCalls []struct {
		sessionID string
		req       protocol.TurnRequest
	}
	actorsResp        *protocol.ActorsResponse
	actorDetails      map[string]*protocol.ActorDetailResponse
	actorSuspendCalls []string
	actorRevertCalls  []string
	watchCalls        []string

	nextSeq       int
	runTurnFn     func(ctx context.Context, sessionID string, req protocol.TurnRequest, onEvent func(protocol.TurnEvent) error) error
	watchThreadFn func(ctx context.Context, sessionID string, onEvent func(protocol.TurnEvent) error) error
}

func newMockBridge() *mockBridge {
	return &mockBridge{
		agentsResp: &protocol.AgentsResponse{
			DefaultAgentID: "kagent/coder",
			Agents: []protocol.AgentDescriptor{
				{
					ID:            "kagent/coder",
					Namespace:     "kagent",
					Name:          "coder",
					DisplayName:   "Coder Agent",
					Description:   "General software engineering agent",
					Atespace:      "kagent",
					Harness:       "claude-code",
					EgressSummary: "github.com, api.anthropic.com",
				},
				{
					ID:            "ops/sre",
					Namespace:     "ops",
					Name:          "sre",
					DisplayName:   "SRE Agent",
					Description:   "Cluster operations and diagnostics",
					Atespace:      "ops",
					Harness:       "codex",
					EgressSummary: "kubernetes.default.svc",
				},
			},
		},
		details:     make(map[string]*protocol.ThreadDetail),
		histories:   make(map[string]*protocol.HistoryResponse),
		byRequestID: make(map[string]*protocol.ThreadDetail),
	}
}

func (m *mockBridge) Agents(ctx context.Context) (*protocol.AgentsResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.agentsResp, nil
}

func (m *mockBridge) ListThreads(ctx context.Context, agentFilter string) (*protocol.ThreadsResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []protocol.ThreadSummary
	for _, t := range m.threads {
		if agentFilter == "" || t.AgentID == agentFilter {
			out = append(out, t)
		}
	}
	return &protocol.ThreadsResponse{Threads: out}, nil
}

func (m *mockBridge) CreateThread(ctx context.Context, req protocol.CreateThreadRequest) (*protocol.ThreadDetail, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.createCalls = append(m.createCalls, req)
	if first := m.byRequestID[req.RequestID]; first != nil {
		return first, nil // the bridge does the same, also when that thread is deleted
	}
	m.nextSeq++
	id := fmt.Sprintf("ksess-%d", m.nextSeq)
	summary := protocol.ThreadSummary{
		SessionID:    id,
		ContextID:    "ctx-" + id,
		AgentID:      req.AgentID,
		Name:         req.Title,
		RuntimeState: "ready",
		CreatedAt:    time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC),
		ActorName:    protocol.ActorName(id),
	}
	m.threads = append(m.threads, summary)
	detail := &protocol.ThreadDetail{
		ThreadSummary:    summary,
		PreparedRevision: "rev-42",
		Actor: &protocol.ActorInfo{
			Atespace:      "kagent",
			Name:          summary.ActorName,
			State:         "running",
			AssignedNode:  "worker-01",
			WorkerPool:    "gvisor-pool",
			WorkerPod:     "ate-worker-7f8d",
			SnapshotCount: 3,
			Available:     true,
		},
		EgressPolicy: &protocol.EgressPolicyInfo{
			Name:      "coder-egress",
			Available: true,
			Rules: []protocol.EgressRuleInfo{
				{
					Protocol:   "https",
					Hostnames:  []string{"api.anthropic.com", "github.com"},
					Ports:      []int32{443},
					HasEffects: true,
				},
				{
					Protocol:  "tcp",
					Hostnames: []string{"proxy.golang.org"},
					AllPorts:  true,
				},
			},
		},
	}
	m.details[id] = detail
	m.byRequestID[req.RequestID] = detail
	return detail, nil
}

func (m *mockBridge) GetThread(ctx context.Context, sessionID string) (*protocol.ThreadDetail, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.details[sessionID]
	if !ok {
		return nil, &BridgeError{StatusCode: http.StatusNotFound, Message: "not found"}
	}
	return d, nil
}

func (m *mockBridge) GetHistory(ctx context.Context, sessionID string) (*protocol.HistoryResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.historyHits++
	h, ok := m.histories[sessionID]
	if !ok {
		return &protocol.HistoryResponse{SessionID: sessionID, Messages: []protocol.HistoryMessage{}}, nil
	}
	return h, nil
}

func (m *mockBridge) RunTurn(ctx context.Context, sessionID string, req protocol.TurnRequest, onEvent func(protocol.TurnEvent) error) error {
	m.mu.Lock()
	m.turnCalls = append(m.turnCalls, struct {
		sessionID string
		req       protocol.TurnRequest
	}{sessionID: sessionID, req: req})
	fn := m.runTurnFn
	m.mu.Unlock()

	if fn != nil {
		return fn(ctx, sessionID, req, onEvent)
	}
	if err := onEvent(protocol.TurnEvent{Type: protocol.EventText, Text: "ok"}); err != nil {
		return err
	}
	return onEvent(protocol.TurnEvent{Type: protocol.EventDone, StopReason: protocol.StopEndTurn})
}

func (m *mockBridge) WatchThread(ctx context.Context, sessionID string, onEvent func(protocol.TurnEvent) error) error {
	m.mu.Lock()
	m.watchCalls = append(m.watchCalls, sessionID)
	fn := m.watchThreadFn
	m.mu.Unlock()

	if fn != nil {
		return fn(ctx, sessionID, onEvent)
	}
	if err := onEvent(protocol.TurnEvent{Type: protocol.EventText, Text: "watching"}); err != nil {
		return err
	}
	return onEvent(protocol.TurnEvent{Type: protocol.EventDone, StopReason: protocol.StopEndTurn})
}

func (m *mockBridge) CancelTurn(ctx context.Context, sessionID, taskID string) (*protocol.ActionResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cancelCalls = append(m.cancelCalls, struct {
		sessionID string
		taskID    string
	}{sessionID: sessionID, taskID: taskID})
	return &protocol.ActionResponse{SessionID: sessionID, Message: "cancelled"}, nil
}

func (m *mockBridge) SuspendThread(ctx context.Context, sessionID, mode string) (*protocol.ActionResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.suspendCalls = append(m.suspendCalls, struct {
		sessionID string
		mode      string
	}{sessionID: sessionID, mode: mode})
	return &protocol.ActionResponse{
		SessionID: sessionID,
		Actor:     &protocol.ActorInfo{Name: protocol.ActorName(sessionID), State: "suspended", SnapshotCount: 4, Available: true},
		Message:   "actor suspended (" + mode + ")",
	}, nil
}

func (m *mockBridge) RevertThread(ctx context.Context, sessionID string) (*protocol.ActionResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.revertCalls = append(m.revertCalls, sessionID)
	if m.revertErr != nil {
		return nil, m.revertErr
	}
	return &protocol.ActionResponse{
		SessionID: sessionID,
		Actor:     &protocol.ActorInfo{Name: protocol.ActorName(sessionID), State: "ready", SnapshotCount: 3, Available: true},
		Message:   "restored from snapshot #3",
	}, nil
}

func (m *mockBridge) DeleteThread(ctx context.Context, sessionID string, force bool) (*protocol.ActionResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deleteCalls = append(m.deleteCalls, struct {
		sessionID string
		force     bool
	}{sessionID: sessionID, force: force})
	delete(m.details, sessionID)
	return &protocol.ActionResponse{
		SessionID: sessionID,
		Deleted:   true,
		Message:   "session deleted",
	}, nil
}

func (m *mockBridge) ListActors(ctx context.Context, atespaceFilter string) (*protocol.ActorsResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.actorsResp != nil {
		var filtered []protocol.ActorSummary
		for _, a := range m.actorsResp.Actors {
			if atespaceFilter == "" || a.Atespace == atespaceFilter {
				filtered = append(filtered, a)
			}
		}
		return &protocol.ActorsResponse{
			Actors:         filtered,
			AtespaceErrors: m.actorsResp.AtespaceErrors,
		}, nil
	}
	return &protocol.ActorsResponse{Actors: []protocol.ActorSummary{}}, nil
}

func (m *mockBridge) GetActor(ctx context.Context, atespace, name string) (*protocol.ActorDetailResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.actorDetails != nil {
		if d, ok := m.actorDetails[atespace+"/"+name]; ok {
			return d, nil
		}
	}
	return &protocol.ActorDetailResponse{
		ActorSummary: protocol.ActorSummary{
			ActorInfo: protocol.ActorInfo{
				Atespace:      atespace,
				Name:          name,
				State:         "RUNNING",
				AssignedNode:  "worker-01",
				WorkerPool:    "gvisor-pool",
				SnapshotCount: 2,
				Available:     true,
			},
		},
		EgressPolicy: &protocol.EgressPolicyInfo{
			Name:      "default-egress",
			Available: true,
			Rules: []protocol.EgressRuleInfo{
				{Protocol: "https", Hostnames: []string{"github.com"}, Ports: []int32{443}},
			},
		},
	}, nil
}

func (m *mockBridge) GetActorHistory(_ context.Context, atespace, name string) (*protocol.HistoryResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if h, ok := m.histories[atespace+"/"+name]; ok {
		return h, nil
	}
	return nil, &BridgeError{StatusCode: http.StatusServiceUnavailable, Code: "unavailable", Message: "no answer"}
}

func (m *mockBridge) WatchActor(ctx context.Context, atespace, name string, onEvent func(protocol.TurnEvent) error) error {
	return m.WatchThread(ctx, atespace+"/"+name, onEvent)
}

func (m *mockBridge) SuspendActor(ctx context.Context, atespace, name, mode string) (*protocol.ActionResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.actorSuspendCalls = append(m.actorSuspendCalls, fmt.Sprintf("%s/%s:%s", atespace, name, mode))
	return &protocol.ActionResponse{
		Actor:   &protocol.ActorInfo{Atespace: atespace, Name: name, State: "SUSPENDING", Available: true},
		Message: "actor suspend requested (" + mode + ")",
	}, nil
}

func (m *mockBridge) RevertActor(ctx context.Context, atespace, name string) (*protocol.ActionResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.actorRevertCalls = append(m.actorRevertCalls, atespace+"/"+name)
	return &protocol.ActionResponse{
		Actor:   &protocol.ActorInfo{Atespace: atespace, Name: name, State: "RUNNING", Available: true},
		Message: "actor reverted",
	}, nil
}

// testHarness connects a Server over in-memory io.Pipes so tests can send
// JSON-RPC requests/notifications and read interleaved notifications/responses.
type testHarness struct {
	t      *testing.T
	server *Server
	inW    *io.PipeWriter
	msgs   chan rawEnvelope
	readCh chan error
	errBuf bytes.Buffer
	done   chan error
	cancel context.CancelFunc
}

type rawEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

func startTestHarness(t *testing.T, bridge BridgeClient, defaultAgent string) *testHarness {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	h := &testHarness{
		t:      t,
		inW:    inW,
		msgs:   make(chan rawEnvelope, 256),
		readCh: make(chan error, 1),
		done:   make(chan error, 1),
	}

	srv, err := NewServer(ServerConfig{
		Bridge:       bridge,
		In:           inR,
		Out:          outW,
		Err:          &h.errBuf,
		Version:      "1.2.3-test",
		DefaultAgent: defaultAgent,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h.server = srv

	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() {
		err := srv.Serve(ctx)
		_ = outW.Close()
		h.done <- err
	}()

	go func() {
		reader := bufio.NewReader(outR)
		for {
			line, err := reader.ReadBytes('\n')
			if len(line) > 0 {
				var env rawEnvelope
				if uerr := json.Unmarshal(line, &env); uerr != nil {
					h.readCh <- fmt.Errorf("unmarshal stdout line %q: %w", string(line), uerr)
					close(h.msgs)
					return
				}
				h.msgs <- env
			}
			if err != nil {
				if !errors.Is(err, io.EOF) {
					h.readCh <- err
				}
				close(h.msgs)
				return
			}
		}
	}()

	t.Cleanup(func() {
		_ = h.inW.Close()
		cancel()
		select {
		case <-h.done:
		case <-time.After(3 * time.Second):
			t.Errorf("server did not shut down within timeout")
		}
	})
	return h
}

func (h *testHarness) send(msg any) {
	h.t.Helper()
	raw, err := json.Marshal(msg)
	if err != nil {
		h.t.Fatalf("marshal request: %v", err)
	}
	raw = append(raw, '\n')
	if _, err := h.inW.Write(raw); err != nil {
		h.t.Fatalf("write stdin: %v", err)
	}
}

func (h *testHarness) sendRequest(id any, method string, params any) {
	h.t.Helper()
	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
	}
	if params != nil {
		req["params"] = params
	}
	h.send(req)
}

func (h *testHarness) sendNotification(method string, params any) {
	h.t.Helper()
	notif := map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
	}
	if params != nil {
		notif["params"] = params
	}
	h.send(notif)
}

func (h *testHarness) readMessage() rawEnvelope {
	h.t.Helper()
	select {
	case env, ok := <-h.msgs:
		if !ok {
			select {
			case err := <-h.readCh:
				h.t.Fatalf("stdout reader error: %v", err)
			default:
				h.t.Fatalf("stdout closed unexpectedly")
			}
		}
		return env
	case <-time.After(30 * time.Second):
		h.t.Fatalf("timed out waiting for JSON-RPC message on stdout")
		return rawEnvelope{}
	}
}

func (h *testHarness) readUntilResponse(wantID string) (rawEnvelope, []rawEnvelope) {
	h.t.Helper()
	var notifs []rawEnvelope
	for {
		env := h.readMessage()
		if len(env.ID) == 0 {
			notifs = append(notifs, env)
			continue
		}
		if string(env.ID) == wantID {
			return env, notifs
		}
		h.t.Fatalf("unexpected response id %s (want %s)", string(env.ID), wantID)
	}
}

func decodeUpdate(t *testing.T, env rawEnvelope) (sessionID string, update map[string]any) {
	t.Helper()
	if env.Method != MethodSessionUpdate {
		t.Fatalf("expected method %q, got %q", MethodSessionUpdate, env.Method)
	}
	var params struct {
		SessionID string         `json:"sessionId"`
		Update    map[string]any `json:"update"`
	}
	if err := json.Unmarshal(env.Params, &params); err != nil {
		t.Fatalf("unmarshal session/update params: %v", err)
	}
	return params.SessionID, params.Update
}

func TestInitializeAuthenticateAndLazySessionNew(t *testing.T) {
	bridge := newMockBridge()
	h := startTestHarness(t, bridge, "")

	// 1. initialize
	h.sendRequest(1, MethodInitialize, map[string]any{
		"protocolVersion": 1,
		"clientInfo":      map[string]any{"name": "t3-code", "version": "0.1.9"},
	})
	resp, _ := h.readUntilResponse("1")
	if resp.Error != nil {
		t.Fatalf("initialize error: %+v", resp.Error)
	}
	var initRes InitializeResult
	if err := json.Unmarshal(resp.Result, &initRes); err != nil {
		t.Fatalf("unmarshal InitializeResult: %v", err)
	}
	if initRes.ProtocolVersion != 1 {
		t.Errorf("protocolVersion = %d, want 1", initRes.ProtocolVersion)
	}
	if initRes.AgentInfo.Name != "t3-ate" || initRes.AgentInfo.Title != "kagent / ate.dev" || initRes.AgentInfo.Version != "1.2.3-test" {
		t.Errorf("unexpected agentInfo: %+v", initRes.AgentInfo)
	}
	if !initRes.AgentCapabilities.LoadSession ||
		initRes.AgentCapabilities.SessionCapabilities == nil ||
		initRes.AgentCapabilities.SessionCapabilities.List == nil ||
		initRes.AgentCapabilities.SessionCapabilities.Resume == nil ||
		initRes.AgentCapabilities.PromptCapabilities == nil ||
		!initRes.AgentCapabilities.PromptCapabilities.Image ||
		!initRes.AgentCapabilities.PromptCapabilities.EmbeddedContext ||
		initRes.AgentCapabilities.MCPCapabilities == nil ||
		!initRes.AgentCapabilities.MCPCapabilities.ACP {
		t.Errorf("unexpected agentCapabilities: %+v", initRes.AgentCapabilities)
	}

	// 2. authenticate
	h.sendRequest(2, MethodAuthenticate, map[string]any{"methodId": "none"})
	resp, _ = h.readUntilResponse("2")
	if resp.Error != nil {
		t.Fatalf("authenticate error: %+v", resp.Error)
	}

	// 3. session/new with a stdio server of the host, which must be ignored
	h.sendRequest(3, MethodSessionNew, map[string]any{
		"cwd": "/workspace",
		"mcpServers": []map[string]any{
			{"name": "t3-local", "command": "/usr/local/bin/t3-mcp", "args": []string{"--stdio"}},
		},
	})
	resp, _ = h.readUntilResponse("3")
	if resp.Error != nil {
		t.Fatalf("session/new error: %+v", resp.Error)
	}
	var newRes SessionNewResult
	if err := json.Unmarshal(resp.Result, &newRes); err != nil {
		t.Fatalf("unmarshal SessionNewResult: %v", err)
	}
	if !strings.HasPrefix(newRes.SessionID, "t3-") {
		t.Errorf("sessionId = %q, want t3- prefix", newRes.SessionID)
	}

	// Verify lazy materialization: ZERO CreateThread calls on session/new probe!
	bridge.mu.Lock()
	createCount := len(bridge.createCalls)
	bridge.mu.Unlock()
	if createCount != 0 {
		t.Fatalf("expected 0 CreateThread calls on session/new probe, got %d", createCount)
	}

	// Verify models, honest single mode, and configOptions
	if newRes.Models == nil || newRes.Models.CurrentModelID != "kagent/coder" || len(newRes.Models.AvailableModels) != 2 {
		t.Fatalf("unexpected models: %+v", newRes.Models)
	}
	if !strings.Contains(newRes.Models.AvailableModels[0].Description, "[atespace: kagent]") {
		t.Errorf("expected atespace suffix in model description, got %q", newRes.Models.AvailableModels[0].Description)
	}
	if newRes.Modes == nil || newRes.Modes.CurrentModeID != ModeAteSandbox || len(newRes.Modes.AvailableModes) != 1 {
		t.Fatalf("unexpected modes: %+v", newRes.Modes)
	}
	if newRes.Modes.AvailableModes[0].ID != ModeAteSandbox || newRes.Modes.AvailableModes[0].Name != ModeAteSandboxName {
		t.Errorf("unexpected mode entry: %+v", newRes.Modes.AvailableModes[0])
	}
	if len(newRes.ConfigOptions) != 1 || newRes.ConfigOptions[0].ID != "model" || newRes.ConfigOptions[0].CurrentValue != "kagent/coder" || len(newRes.ConfigOptions[0].Options) != 2 {
		t.Fatalf("unexpected configOptions: %+v", newRes.ConfigOptions)
	}

	// Verify immediate available_commands_update notification after session/new
	cmdNotif := h.readMessage()
	sid, upd := decodeUpdate(t, cmdNotif)
	if sid != newRes.SessionID || upd["sessionUpdate"] != UpdateAvailableCommandsUpdate {
		t.Fatalf("expected available_commands_update for %s, got sid=%s update=%v", newRes.SessionID, sid, upd)
	}
	cmds, _ := upd["availableCommands"].([]any)
	if len(cmds) != 14 {
		t.Errorf("expected 14 slash commands advertised, got %d", len(cmds))
	}
}

func TestModelAndConfigSwitchingBeforeAndAfterMaterialization(t *testing.T) {
	bridge := newMockBridge()
	h := startTestHarness(t, bridge, "")

	h.sendRequest(1, MethodSessionNew, map[string]any{"cwd": "/repo"})
	resp, _ := h.readUntilResponse("1")
	var newRes SessionNewResult
	_ = json.Unmarshal(resp.Result, &newRes)
	_ = h.readMessage() // available_commands_update

	// Switch via session/set_model before first turn -> succeeds and emits config_option_update
	h.sendRequest(2, MethodSessionSetModel, map[string]any{
		"sessionId": newRes.SessionID,
		"modelId":   "ops/sre",
	})
	resp, _ = h.readUntilResponse("2")
	if resp.Error != nil {
		t.Fatalf("session/set_model error: %+v", resp.Error)
	}
	notif := h.readMessage()
	_, upd := decodeUpdate(t, notif)
	if upd["sessionUpdate"] != UpdateConfigOptionUpdate {
		t.Fatalf("expected config_option_update, got %v", upd)
	}

	// Switch back via session/set_config_option before first turn -> succeeds
	h.sendRequest(3, MethodSessionSetConfigOption, map[string]any{
		"sessionId": newRes.SessionID,
		"configId":  "model",
		"value":     "kagent/coder",
	})
	resp, _ = h.readUntilResponse("3")
	if resp.Error != nil {
		t.Fatalf("session/set_config_option error: %+v", resp.Error)
	}
	var cfgRes SessionSetConfigOptionResult
	_ = json.Unmarshal(resp.Result, &cfgRes)
	if len(cfgRes.ConfigOptions) != 1 || cfgRes.ConfigOptions[0].CurrentValue != "kagent/coder" {
		t.Fatalf("unexpected set_config_option result: %+v", cfgRes)
	}
	notif = h.readMessage()
	_, upd = decodeUpdate(t, notif)
	if upd["sessionUpdate"] != UpdateConfigOptionUpdate {
		t.Fatalf("expected config_option_update, got %v", upd)
	}

	// Switch to ops/sre before first prompt so we verify CreateThread uses selected agent
	h.sendRequest(4, MethodSessionSetModel, map[string]any{
		"sessionId": newRes.SessionID,
		"modelId":   "ops/sre",
	})
	resp, _ = h.readUntilResponse("4")
	if resp.Error != nil {
		t.Fatalf("set_model to ops/sre error: %+v", resp.Error)
	}
	_ = h.readMessage() // config_option_update

	// First prompt materializes thread with ops/sre and [t3:<id>] title prefix
	h.sendRequest(5, MethodSessionPrompt, map[string]any{
		"sessionId": newRes.SessionID,
		"prompt":    []map[string]any{{"type": "text", "text": "Check cluster pod health\nsecond line"}},
	})
	resp, _ = h.readUntilResponse("5")
	if resp.Error != nil {
		t.Fatalf("prompt error: %+v", resp.Error)
	}

	bridge.mu.Lock()
	if len(bridge.createCalls) != 1 {
		bridge.mu.Unlock()
		t.Fatalf("expected 1 CreateThread call, got %d", len(bridge.createCalls))
	}
	cc := bridge.createCalls[0]
	bridge.mu.Unlock()
	if cc.AgentID != "ops/sre" {
		t.Errorf("CreateThread AgentID = %q, want ops/sre", cc.AgentID)
	}
	if cc.RequestID == "" || cc.RequestID == newRes.SessionID {
		t.Errorf("CreateThread RequestID = %q, want a new key for the new agent", cc.RequestID)
	}
	wantTitle := "[t3:" + newRes.SessionID + "] Check cluster pod health"
	if cc.Title != wantTitle {
		t.Errorf("CreateThread Title = %q, want %q", cc.Title, wantTitle)
	}

	// Switching agent AFTER binding must fail with a clear JSON-RPC error
	h.sendRequest(6, MethodSessionSetModel, map[string]any{
		"sessionId": newRes.SessionID,
		"modelId":   "kagent/coder",
	})
	resp, _ = h.readUntilResponse("6")
	if resp.Error == nil {
		t.Fatalf("expected error switching agent after materialization")
	}
	if !strings.Contains(resp.Error.Message, "/ate-delete") {
		t.Errorf("expected error message to mention /ate-delete, got %q", resp.Error.Message)
	}

	// Also rejected via session/set_config_option
	h.sendRequest(7, MethodSessionSetConfigOption, map[string]any{
		"sessionId": newRes.SessionID,
		"configId":  "model",
		"value":     "kagent/coder",
	})
	resp, _ = h.readUntilResponse("7")
	if resp.Error == nil {
		t.Fatalf("expected error switching agent via set_config_option after materialization")
	}
}

func TestPromptStreamingAndTerminalToolSettlement(t *testing.T) {
	bridge := newMockBridge()
	bridge.runTurnFn = func(ctx context.Context, sessionID string, req protocol.TurnRequest, onEvent func(protocol.TurnEvent) error) error {
		events := []protocol.TurnEvent{
			{Type: protocol.EventStarted, TaskID: "task-1"},
			{Type: protocol.EventPhase, Phase: "waking", Detail: "Restoring gVisor snapshot"},
			{Type: protocol.EventThought, Text: "Let me inspect the cluster."},
			{Type: protocol.EventToolCall, ToolCallID: "tc-closed", ToolName: "bash_exec", ToolStatus: protocol.ToolStatusInProgress, ToolInput: map[string]any{"cmd": "ls"}},
			{Type: protocol.EventToolResult, ToolCallID: "tc-closed", ToolStatus: protocol.ToolStatusCompleted, ToolOutput: "README.md"},
			// tc-dangling is left open when turn ends cleanly — server must settle it to completed!
			{Type: protocol.EventToolCall, ToolCallID: "tc-dangling", ToolName: "read_file", ToolStatus: protocol.ToolStatusInProgress, ToolInput: map[string]any{"path": "go.mod"}},
			{Type: protocol.EventText, Text: "All checks passed."},
			{Type: protocol.EventUsage, InputTokens: 120, OutputTokens: 45, CachedTokens: 30},
			{Type: protocol.EventDone, StopReason: protocol.StopEndTurn},
		}
		for _, ev := range events {
			if err := onEvent(ev); err != nil {
				return err
			}
		}
		return nil
	}

	h := startTestHarness(t, bridge, "")
	h.sendRequest(1, MethodSessionNew, map[string]any{})
	resp, _ := h.readUntilResponse("1")
	var newRes SessionNewResult
	_ = json.Unmarshal(resp.Result, &newRes)
	_ = h.readMessage() // available_commands_update

	imgBytes := []byte("fake-png-bytes")
	h.sendRequest(2, MethodSessionPrompt, map[string]any{
		"sessionId": newRes.SessionID,
		"prompt": []map[string]any{
			{"type": "text", "text": "Inspect this screenshot"},
			{"type": "image", "data": base64.StdEncoding.EncodeToString(imgBytes), "mimeType": "image/png", "name": "screen.png"},
			{"type": "resource_link", "uri": "file:///repo/README.md", "title": "README"},
			{"type": "resource", "resource": map[string]any{"uri": "file:///repo/main.go", "text": "package main"}},
		},
	})
	resp, notifs := h.readUntilResponse("2")
	if resp.Error != nil {
		t.Fatalf("prompt error: %+v", resp.Error)
	}
	var promptRes SessionPromptResult
	_ = json.Unmarshal(resp.Result, &promptRes)
	if promptRes.StopReason != protocol.StopEndTurn {
		t.Errorf("stopReason = %q, want %q", promptRes.StopReason, protocol.StopEndTurn)
	}

	// Verify converted TurnRequest included text, resource_link, embedded resource, and decoded image
	bridge.mu.Lock()
	if len(bridge.turnCalls) != 1 {
		bridge.mu.Unlock()
		t.Fatalf("expected 1 RunTurn call, got %d", len(bridge.turnCalls))
	}
	tr := bridge.turnCalls[0].req
	bridge.mu.Unlock()
	if !strings.Contains(tr.Text, "Inspect this screenshot") ||
		!strings.Contains(tr.Text, "file:///repo/README.md") ||
		!strings.Contains(tr.Text, "package main") {
		t.Errorf("unexpected TurnRequest text: %q", tr.Text)
	}
	if len(tr.Images) != 1 || !bytes.Equal(tr.Images[0].Data, imgBytes) || tr.Images[0].MediaType != "image/png" {
		t.Errorf("unexpected TurnRequest images: %+v", tr.Images)
	}

	// Verify streamed notifications + terminal settlement of tc-dangling
	var (
		sawThought  bool
		sawMessage  bool
		sawUsage    bool
		sawSettled  bool
		closedCount int
	)
	for _, n := range notifs {
		_, upd := decodeUpdate(t, n)
		switch upd["sessionUpdate"] {
		case UpdateAgentThoughtChunk:
			sawThought = true
		case UpdateAgentMessageChunk:
			sawMessage = true
		case UpdateUsageUpdate:
			sawUsage = true
		case UpdateToolCallUpdate:
			if upd["toolCallId"] == "tc-closed" && upd["status"] == protocol.ToolStatusCompleted {
				closedCount++
			}
			if upd["toolCallId"] == "tc-dangling" && upd["status"] == protocol.ToolStatusCompleted {
				sawSettled = true
			}
		}
	}
	if !sawThought || !sawMessage || !sawUsage {
		t.Errorf("missing expected updates: thought=%v message=%v usage=%v", sawThought, sawMessage, sawUsage)
	}
	if closedCount != 1 {
		t.Errorf("expected tc-closed to be updated exactly once, got %d", closedCount)
	}
	if !sawSettled {
		t.Errorf("expected tc-dangling to be terminally settled to completed before prompt response")
	}

	// Now verify terminal settlement to "failed" when RunTurn errors with an open tool call
	bridge.runTurnFn = func(ctx context.Context, sessionID string, req protocol.TurnRequest, onEvent func(protocol.TurnEvent) error) error {
		_ = onEvent(protocol.TurnEvent{Type: protocol.EventToolCall, ToolCallID: "tc-err", ToolName: "shell", ToolStatus: protocol.ToolStatusInProgress})
		return errors.New("upstream stream dropped")
	}
	h.sendRequest(3, MethodSessionPrompt, map[string]any{
		"sessionId": newRes.SessionID,
		"prompt":    []map[string]any{{"type": "text", "text": "trigger error"}},
	})
	resp, notifs = h.readUntilResponse("3")
	if resp.Error == nil {
		t.Fatalf("expected JSON-RPC error on bridge stream failure")
	}
	var failedSettled bool
	for _, n := range notifs {
		_, upd := decodeUpdate(t, n)
		if upd["sessionUpdate"] == UpdateToolCallUpdate && upd["toolCallId"] == "tc-err" && upd["status"] == protocol.ToolStatusFailed {
			failedSettled = true
		}
	}
	if !failedSettled {
		t.Errorf("expected tc-err to be terminally settled to failed on turn error")
	}
}

func TestInferToolKind(t *testing.T) {
	for name, want := range map[string]string{
		"ToolSearch":  "other",
		"tool_search": "other",
		"WebSearch":   "search",
		"Grep":        "search",
		"Bash":        "execute",
		"Read":        "read",
	} {
		if got := inferToolKind(name); got != want {
			t.Errorf("inferToolKind(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestConcurrentCancelWhilePromptInFlight(t *testing.T) {
	bridge := newMockBridge()
	startedCh := make(chan struct{})
	bridge.runTurnFn = func(ctx context.Context, sessionID string, req protocol.TurnRequest, onEvent func(protocol.TurnEvent) error) error {
		_ = onEvent(protocol.TurnEvent{Type: protocol.EventStarted, TaskID: "task-cancel-99"})
		_ = onEvent(protocol.TurnEvent{Type: protocol.EventToolCall, ToolCallID: "tc-live", ToolName: "bash", ToolStatus: protocol.ToolStatusInProgress})
		close(startedCh)
		<-ctx.Done()
		return ctx.Err()
	}

	h := startTestHarness(t, bridge, "")
	h.sendRequest(1, MethodSessionNew, map[string]any{})
	resp, _ := h.readUntilResponse("1")
	var newRes SessionNewResult
	_ = json.Unmarshal(resp.Result, &newRes)
	_ = h.readMessage() // available_commands_update

	// Launch long-running prompt
	h.sendRequest(2, MethodSessionPrompt, map[string]any{
		"sessionId": newRes.SessionID,
		"prompt":    []map[string]any{{"type": "text", "text": "run a long build"}},
	})

	// Wait until RunTurn is actively streaming and blocked on ctx.Done()
	select {
	case <-startedCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("RunTurn did not start in time")
	}

	// Send session/cancel notification concurrently on stdin while prompt is in flight!
	h.sendNotification(MethodSessionCancel, map[string]any{
		"sessionId": newRes.SessionID,
	})

	// Prompt must respond with stopReason: "cancelled" and settle tc-live as "failed"
	resp, notifs := h.readUntilResponse("2")
	if resp.Error != nil {
		t.Fatalf("expected cancelled result, got error: %+v", resp.Error)
	}
	var promptRes SessionPromptResult
	_ = json.Unmarshal(resp.Result, &promptRes)
	if promptRes.StopReason != protocol.StopCancelled {
		t.Errorf("stopReason = %q, want %q", promptRes.StopReason, protocol.StopCancelled)
	}

	var settledFailed bool
	for _, n := range notifs {
		_, upd := decodeUpdate(t, n)
		if upd["sessionUpdate"] == UpdateToolCallUpdate && upd["toolCallId"] == "tc-live" && upd["status"] == protocol.ToolStatusFailed {
			settledFailed = true
		}
	}
	if !settledFailed {
		t.Errorf("expected open tool call tc-live to settle as failed on cancel")
	}

	// Wait briefly for async CancelTurn call to land on mockBridge
	deadline := time.Now().Add(2 * time.Second)
	for {
		bridge.mu.Lock()
		n := len(bridge.cancelCalls)
		var call struct{ sessionID, taskID string }
		if n > 0 {
			call = bridge.cancelCalls[0]
		}
		bridge.mu.Unlock()
		if n > 0 {
			if call.taskID != "task-cancel-99" {
				t.Errorf("CancelTurn taskID = %q, want task-cancel-99", call.taskID)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected async CancelTurn call on bridge")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSlashCommands(t *testing.T) {
	bridge := newMockBridge()
	h := startTestHarness(t, bridge, "")

	h.sendRequest(1, MethodSessionNew, map[string]any{})
	resp, _ := h.readUntilResponse("1")
	var newRes SessionNewResult
	_ = json.Unmarshal(resp.Result, &newRes)
	_ = h.readMessage() // available_commands_update

	runCmd := func(id int, text string) string {
		t.Helper()
		h.sendRequest(id, MethodSessionPrompt, map[string]any{
			"sessionId": newRes.SessionID,
			"prompt":    []map[string]any{{"type": "text", "text": text}},
		})
		r, notifs := h.readUntilResponse(fmt.Sprintf("%d", id))
		if r.Error != nil {
			t.Fatalf("command %q returned error: %+v", text, r.Error)
		}
		var pr SessionPromptResult
		_ = json.Unmarshal(r.Result, &pr)
		if pr.StopReason != protocol.StopEndTurn {
			t.Errorf("command %q stopReason = %q, want end_turn", text, pr.StopReason)
		}
		var out strings.Builder
		for _, n := range notifs {
			_, upd := decodeUpdate(t, n)
			if upd["sessionUpdate"] == UpdateAgentMessageChunk {
				content, _ := upd["content"].(map[string]any)
				txt, _ := content["text"].(string)
				out.WriteString(txt)
			}
		}
		return out.String()
	}

	// /ate-status before materialization does NOT call CreateThread
	preStatus := runCmd(2, "/ate-status")
	if !strings.Contains(preStatus, "Not materialized yet") || !strings.Contains(preStatus, "kagent/coder") {
		t.Errorf("unexpected pre-materialization /ate-status: %q", preStatus)
	}
	bridge.mu.Lock()
	if len(bridge.createCalls) != 0 {
		bridge.mu.Unlock()
		t.Fatalf("slash command should not materialize thread")
	}
	bridge.mu.Unlock()

	// /ate-agents lists allowlisted agents and atespaces
	agentsOut := runCmd(3, "/ate-agents")
	if !strings.Contains(agentsOut, "kagent/coder") || !strings.Contains(agentsOut, "ops/sre") || !strings.Contains(agentsOut, "atespace: `ops`") {
		t.Errorf("unexpected /ate-agents output: %q", agentsOut)
	}

	// Materialize thread via normal prompt
	_ = runCmd(4, "Hello sandbox")

	// /ate-status after materialization shows actor node, worker, snapshots, egress summary
	statusOut := runCmd(5, "/ate-status")
	for _, want := range []string{"ksess-1", "worker-01", "gvisor-pool", "Snapshots:** 3", "coder-egress"} {
		if !strings.Contains(statusOut, want) {
			t.Errorf("/ate-status missing %q:\n%s", want, statusOut)
		}
	}

	// /ate-egress shows full allowlist rules, ports, credential injection
	egressOut := runCmd(6, "/ate-egress")
	for _, want := range []string{"coder-egress", "HTTPS", "api.anthropic.com", "443", "credential injection", "proxy.golang.org", "all"} {
		if !strings.Contains(egressOut, want) {
			t.Errorf("/ate-egress missing %q:\n%s", want, egressOut)
		}
	}

	// /ate-suspend sync
	suspendOut := runCmd(7, "/ate-suspend sync")
	if !strings.Contains(suspendOut, "suspended") || !strings.Contains(suspendOut, "sync") {
		t.Errorf("unexpected /ate-suspend output: %q", suspendOut)
	}
	bridge.mu.Lock()
	if len(bridge.suspendCalls) != 1 || bridge.suspendCalls[0].mode != protocol.SuspendSync {
		t.Errorf("unexpected suspendCalls: %+v", bridge.suspendCalls)
	}
	bridge.mu.Unlock()

	// /ate-revert
	bridge.mu.Lock()
	bridge.details["ksess-1"].Actor.State = "CRASHED"
	bridge.mu.Unlock()
	revertOut := runCmd(8, "/ate-revert")
	if !strings.Contains(revertOut, "restored from snapshot #3") {
		t.Errorf("unexpected /ate-revert output: %q", revertOut)
	}
	bridge.mu.Lock()
	if len(bridge.revertCalls) != 1 || bridge.revertCalls[0] != "ksess-1" {
		t.Errorf("unexpected revertCalls: %+v", bridge.revertCalls)
	}
	bridge.mu.Unlock()

	// /ate-delete force unbinds session so agent can be switched again!
	deleteOut := runCmd(9, "/ate-delete force")
	if !strings.Contains(deleteOut, "ksess-1") || !strings.Contains(deleteOut, "force") {
		t.Errorf("unexpected /ate-delete output: %q", deleteOut)
	}
	bridge.mu.Lock()
	if len(bridge.deleteCalls) != 1 || !bridge.deleteCalls[0].force {
		t.Errorf("unexpected deleteCalls: %+v", bridge.deleteCalls)
	}
	bridge.mu.Unlock()

	// After /ate-delete, switching model succeeds again!
	h.sendRequest(10, MethodSessionSetModel, map[string]any{
		"sessionId": newRes.SessionID,
		"modelId":   "ops/sre",
	})
	resp, _ = h.readUntilResponse("10")
	if resp.Error != nil {
		t.Fatalf("expected set_model to succeed after /ate-delete, got error: %+v", resp.Error)
	}
	_ = h.readMessage() // config_option_update
}

func TestSessionListLoadAndStatelessResume(t *testing.T) {
	bridge := newMockBridge()
	bridge.threads = []protocol.ThreadSummary{
		{
			SessionID:    "ksess-42",
			ContextID:    "ctx-42",
			AgentID:      "ops/sre",
			Name:         "[t3:t3-alias-uuid] Debug ingress latency",
			RuntimeState: "ready",
			CreatedAt:    time.Date(2026, 12, 8, 15, 30, 0, 0, time.UTC),
			ActorName:    protocol.ActorName("ksess-42"),
		},
	}
	bridge.histories["ksess-42"] = &protocol.HistoryResponse{
		SessionID: "ksess-42",
		Messages: []protocol.HistoryMessage{
			{Role: "user", Text: "Debug ingress latency"},
			{Role: "assistant", Text: "Checking Envoy metrics now."},
		},
	}

	// Fresh Server instance (simulating t3-ate-acp restart with empty in-memory map!)
	h := startTestHarness(t, bridge, "")

	// 1. session/list
	h.sendRequest(1, MethodSessionList, map[string]any{})
	resp, _ := h.readUntilResponse("1")
	if resp.Error != nil {
		t.Fatalf("session/list error: %+v", resp.Error)
	}
	var listRes SessionListResult
	_ = json.Unmarshal(resp.Result, &listRes)
	if len(listRes.Sessions) != 1 || listRes.Sessions[0].SessionID != "ksess-42" || listRes.Sessions[0].UpdatedAt != "2026-12-08T15:30:00Z" {
		t.Fatalf("unexpected session/list result: %+v", listRes)
	}

	// 2. session/resume by [t3:<id>] alias WITHOUT replaying history (and with non-empty mcpServers)
	h.sendRequest(2, MethodSessionResume, map[string]any{
		"sessionId":  "t3-alias-uuid",
		"cwd":        "/repo",
		"mcpServers": []map[string]any{{"name": "t3-local"}},
	})
	resp, notifs := h.readUntilResponse("2")
	if resp.Error != nil {
		t.Fatalf("session/resume error: %+v", resp.Error)
	}
	if len(notifs) != 0 {
		t.Fatalf("expected 0 replay notifications on session/resume, got %d", len(notifs))
	}
	bridge.mu.Lock()
	if bridge.historyHits != 0 {
		bridge.mu.Unlock()
		t.Fatalf("expected 0 GetHistory calls on session/resume, got %d", bridge.historyHits)
	}
	bridge.mu.Unlock()
	var resumeRes SessionStateResult
	_ = json.Unmarshal(resp.Result, &resumeRes)
	if resumeRes.Models == nil || resumeRes.Models.CurrentModelID != "ops/sre" {
		t.Fatalf("unexpected resume models: %+v", resumeRes.Models)
	}
	cmdNotif := h.readMessage()
	sid, upd := decodeUpdate(t, cmdNotif)
	if sid != "t3-alias-uuid" || upd["sessionUpdate"] != UpdateAvailableCommandsUpdate {
		t.Fatalf("expected available_commands_update after resume, got sid=%s upd=%v", sid, upd)
	}

	// 3. session/load on a SECOND fresh server by direct kagent ID replays history with _meta.isReplay: true
	h2 := startTestHarness(t, bridge, "")
	h2.sendRequest(1, MethodSessionLoad, map[string]any{
		"sessionId":  "ksess-42",
		"cwd":        "/repo",
		"mcpServers": []map[string]any{{"name": "t3-local"}},
	})
	resp, notifs = h2.readUntilResponse("1")
	if resp.Error != nil {
		t.Fatalf("session/load error: %+v", resp.Error)
	}
	if len(notifs) != 2 {
		t.Fatalf("expected 2 replayed message chunks before session/load result, got %d", len(notifs))
	}
	_, u0 := decodeUpdate(t, notifs[0])
	_, u1 := decodeUpdate(t, notifs[1])
	if u0["sessionUpdate"] != UpdateUserMessageChunk || u1["sessionUpdate"] != UpdateAgentMessageChunk {
		t.Fatalf("unexpected replay chunk types: %v, %v", u0["sessionUpdate"], u1["sessionUpdate"])
	}
	meta0, _ := u0["_meta"].(map[string]any)
	meta1, _ := u1["_meta"].(map[string]any)
	if meta0["isReplay"] != true || meta1["isReplay"] != true {
		t.Fatalf("expected _meta.isReplay=true on replayed chunks, got %v and %v", meta0, meta1)
	}
	cmdNotif = h2.readMessage()
	_, upd = decodeUpdate(t, cmdNotif)
	if upd["sessionUpdate"] != UpdateAvailableCommandsUpdate {
		t.Fatalf("expected available_commands_update after load, got %v", upd)
	}
}

func TestHTTPClientOverUnixSocketAndSSE(t *testing.T) {
	// Keep the socket path short to satisfy the 108-byte Linux sun_path limit
	// even when Bazel's TEST_TMPDIR path is deeply nested.
	tmpDir, err := os.MkdirTemp("/tmp", "t3ate-")
	if err != nil {
		t.Fatalf("mkdir temp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	sockPath := filepath.Join(tmpDir, "bridge.sock")
	tokenPath := filepath.Join(tmpDir, "token")
	if err := os.WriteFile(tokenPath, []byte("secret-sa-token\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix socket: %v", err)
	}
	defer ln.Close()

	var (
		mu          sync.Mutex
		authHeaders []string
		gotForce    bool
	)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/agents", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(protocol.AgentsResponse{
			DefaultAgentID: "kagent/coder",
			Agents: []protocol.AgentDescriptor{
				{ID: "kagent/coder", Namespace: "kagent", Name: "coder", DisplayName: "Coder", Atespace: "kagent"},
			},
		})
	})
	mux.HandleFunc("GET /v1/threads", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(protocol.ThreadsResponse{
			Threads: []protocol.ThreadSummary{{SessionID: "s1", AgentID: "kagent/coder"}},
		})
	})
	mux.HandleFunc("POST /v1/threads", func(w http.ResponseWriter, r *http.Request) {
		var req protocol.CreateThreadRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		_ = json.NewEncoder(w).Encode(protocol.ThreadDetail{
			ThreadSummary: protocol.ThreadSummary{SessionID: "s1", AgentID: req.AgentID, Name: req.Title},
		})
	})
	mux.HandleFunc("GET /v1/threads/{id}", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(protocol.ThreadDetail{
			ThreadSummary: protocol.ThreadSummary{SessionID: r.PathValue("id"), AgentID: "kagent/coder"},
		})
	})
	mux.HandleFunc("GET /v1/threads/{id}/history", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(protocol.HistoryResponse{
			SessionID: r.PathValue("id"),
			Messages:  []protocol.HistoryMessage{{Role: "user", Text: "hi"}},
		})
	})
	mux.HandleFunc("POST /v1/threads/{id}/turns", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)

		// Emit keepalive comment, text frame, usage frame, and done frame
		_, _ = fmt.Fprint(w, ": keepalive\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		ev1, _ := json.Marshal(protocol.TurnEvent{Type: protocol.EventText, Text: "Hello over unix SSE!"})
		_, _ = fmt.Fprintf(w, "data: %s\n\n", ev1)
		_, _ = fmt.Fprint(w, ": keepalive\n\n")
		ev2, _ := json.Marshal(protocol.TurnEvent{Type: protocol.EventDone, StopReason: protocol.StopEndTurn})
		_, _ = fmt.Fprintf(w, "data: %s\n\n", ev2)
		if flusher != nil {
			flusher.Flush()
		}
	})
	mux.HandleFunc("POST /v1/threads/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(protocol.ActionResponse{SessionID: r.PathValue("id"), Message: "cancelled"})
	})
	mux.HandleFunc("POST /v1/threads/{id}/suspend", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(protocol.ActionResponse{SessionID: r.PathValue("id"), Message: "suspended"})
	})
	mux.HandleFunc("POST /v1/threads/{id}/revert", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(protocol.ActionResponse{SessionID: r.PathValue("id"), Message: "reverted"})
	})
	mux.HandleFunc("DELETE /v1/threads/{id}", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotForce = r.URL.Query().Get("force") == "true"
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(protocol.ActionResponse{SessionID: r.PathValue("id"), Deleted: true})
	})

	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	client, err := NewHTTPClient(ClientConfig{
		SocketPath: sockPath,
		TokenFile:  tokenPath,
	})
	if err != nil {
		t.Fatalf("NewHTTPClient unix: %v", err)
	}

	ctx := context.Background()
	agents, err := client.Agents(ctx)
	if err != nil || len(agents.Agents) != 1 {
		t.Fatalf("Agents over unix socket: %v %+v", err, agents)
	}

	mu.Lock()
	if len(authHeaders) == 0 || authHeaders[0] != "Bearer secret-sa-token" {
		t.Errorf("expected Bearer token header, got %v", authHeaders)
	}
	mu.Unlock()

	if _, err := client.ListThreads(ctx, "kagent/coder"); err != nil {
		t.Fatalf("ListThreads: %v", err)
	}
	if _, err := client.CreateThread(ctx, protocol.CreateThreadRequest{AgentID: "kagent/coder", Title: "test"}); err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	if _, err := client.GetThread(ctx, "s1"); err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	if _, err := client.GetHistory(ctx, "s1"); err != nil {
		t.Fatalf("GetHistory: %v", err)
	}

	var received []protocol.TurnEvent
	if err := client.RunTurn(ctx, "s1", protocol.TurnRequest{MessageID: "m1", Text: "ping"}, func(ev protocol.TurnEvent) error {
		received = append(received, ev)
		return nil
	}); err != nil {
		t.Fatalf("RunTurn SSE over unix socket: %v", err)
	}
	if len(received) != 2 || received[0].Type != protocol.EventText || received[0].Text != "Hello over unix SSE!" || received[1].Type != protocol.EventDone {
		t.Fatalf("unexpected SSE events: %+v", received)
	}

	if _, err := client.CancelTurn(ctx, "s1", "t1"); err != nil {
		t.Fatalf("CancelTurn: %v", err)
	}
	if _, err := client.SuspendThread(ctx, "s1", protocol.SuspendAsync); err != nil {
		t.Fatalf("SuspendThread: %v", err)
	}
	if _, err := client.RevertThread(ctx, "s1"); err != nil {
		t.Fatalf("RevertThread: %v", err)
	}
	if _, err := client.DeleteThread(ctx, "s1", true); err != nil {
		t.Fatalf("DeleteThread: %v", err)
	}
	mu.Lock()
	if !gotForce {
		t.Errorf("expected force=true query param on DeleteThread")
	}
	mu.Unlock()
}

func TestHTTPClientOverHTTPURLAndContextCancel(t *testing.T) {
	streamStarted := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/agents":
			if r.Header.Get("Authorization") != "Bearer my-token" {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(protocol.ErrorResponse{Code: "unauthorized", Error: "missing bearer token"})
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.AgentsResponse{DefaultAgentID: "kagent/coder"})
		case "/v1/threads/s1/turns":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			_, _ = fmt.Fprint(w, ": keepalive\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			close(streamStarted)
			<-r.Context().Done()
		}
	}))
	defer ts.Close()

	client, err := NewHTTPClient(ClientConfig{
		BridgeURL: ts.URL,
		Token:     "my-token",
	})
	if err != nil {
		t.Fatalf("NewHTTPClient http: %v", err)
	}

	if _, err := client.Agents(context.Background()); err != nil {
		t.Fatalf("Agents over HTTP: %v", err)
	}

	// Verify context cancellation unblocks an active SSE stream cleanly
	turnCtx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- client.RunTurn(turnCtx, "s1", protocol.TurnRequest{MessageID: "m1", Text: "wait"}, func(ev protocol.TurnEvent) error {
			return nil
		})
	}()

	select {
	case <-streamStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("SSE stream did not start in time")
	}
	cancel()

	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("RunTurn did not unblock on context cancel")
	}
}

func TestParseSlashCommandRejectsWhitespaceAfterSlash(t *testing.T) {
	for _, input := range []string{"/ ate-status", "/\tate-delete", "/\nate-agents", "/", "   /   "} {
		if cmd, args, ok := parseSlashCommand(input); ok {
			t.Errorf("parseSlashCommand(%q) = (%q, %q, true), want false", input, cmd, args)
		}
	}
	cmd, args, ok := parseSlashCommand("  /ate-suspend   sync  ")
	if !ok || cmd != cmdAteSuspend || args != "sync" {
		t.Errorf("parseSlashCommand valid = (%q, %q, %v), want (%q, %q, true)", cmd, args, ok, cmdAteSuspend, "sync")
	}
}

func TestResolveSessionStrictPrefixAndDualIDAliasing(t *testing.T) {
	bridge := newMockBridge()
	bridge.threads = []protocol.ThreadSummary{
		{
			SessionID:    "ksess-10",
			ContextID:    "ctx-10",
			AgentID:      "ops/sre",
			Name:         "[t3:t3-10] Thread ten",
			RuntimeState: "ready",
		},
		{
			SessionID:    "ksess-1",
			ContextID:    "ctx-1",
			AgentID:      "kagent/coder",
			Name:         "[t3:t3-1] Thread one",
			RuntimeState: "ready",
		},
	}

	h := startTestHarness(t, bridge, "")

	// Resuming "t3-1" must resolve to ksess-1 (NOT ksess-10 despite substring overlap).
	h.sendRequest(1, MethodSessionResume, map[string]any{"sessionId": "t3-1"})
	resp, _ := h.readUntilResponse("1")
	if resp.Error != nil {
		t.Fatalf("session/resume t3-1 error: %+v", resp.Error)
	}
	var res1 SessionStateResult
	_ = json.Unmarshal(resp.Result, &res1)
	if res1.Models == nil || res1.Models.CurrentModelID != "kagent/coder" {
		t.Fatalf("resumed wrong session (expected kagent/coder for ksess-1): %+v", res1.Models)
	}
	_ = h.readMessage() // available_commands_update

	// Resuming the same kagent session by direct ID "ksess-1" must share state with "t3-1".
	h.sendRequest(2, MethodSessionResume, map[string]any{"sessionId": "ksess-1"})
	resp, _ = h.readUntilResponse("2")
	if resp.Error != nil {
		t.Fatalf("session/resume ksess-1 error: %+v", resp.Error)
	}
	_ = h.readMessage() // available_commands_update

	// Deleting via "ksess-1" unbinds the shared session state, so "t3-1" is unbound too.
	h.sendRequest(3, MethodSessionPrompt, map[string]any{
		"sessionId": "ksess-1",
		"prompt":    []map[string]any{{"type": "text", "text": "/ate-delete"}},
	})
	resp, _ = h.readUntilResponse("3")
	if resp.Error != nil {
		t.Fatalf("/ate-delete error: %+v", resp.Error)
	}

	// Switching agent on "t3-1" now succeeds because both aliases shared the same *sessionState.
	h.sendRequest(4, MethodSessionSetModel, map[string]any{
		"sessionId": "t3-1",
		"modelId":   "ops/sre",
	})
	resp, _ = h.readUntilResponse("4")
	if resp.Error != nil {
		t.Fatalf("expected set_model on alias t3-1 to succeed after deleting shared ksess-1: %+v", resp.Error)
	}
	_ = h.readMessage() // config_option_update
}

func TestSetModelRejectedDuringActiveTurn(t *testing.T) {
	bridge := newMockBridge()
	inTurn := make(chan struct{})
	releaseTurn := make(chan struct{})
	bridge.runTurnFn = func(ctx context.Context, _ string, _ protocol.TurnRequest, onEvent func(protocol.TurnEvent) error) error {
		close(inTurn)
		<-releaseTurn
		return onEvent(protocol.TurnEvent{Type: protocol.EventDone, StopReason: protocol.StopEndTurn})
	}

	h := startTestHarness(t, bridge, "")
	h.sendRequest(1, MethodSessionNew, map[string]any{})
	resp, _ := h.readUntilResponse("1")
	var newRes SessionNewResult
	_ = json.Unmarshal(resp.Result, &newRes)
	_ = h.readMessage() // available_commands_update

	h.sendRequest(2, MethodSessionPrompt, map[string]any{
		"sessionId": newRes.SessionID,
		"prompt":    []map[string]any{{"type": "text", "text": "hold turn open"}},
	})
	<-inTurn

	h.sendRequest(3, MethodSessionSetModel, map[string]any{
		"sessionId": newRes.SessionID,
		"modelId":   "ops/sre",
	})
	resp, _ = h.readUntilResponse("3")
	if resp.Error == nil {
		t.Fatalf("expected session/set_model to be rejected while a turn is active")
	}

	close(releaseTurn)
	resp, _ = h.readUntilResponse("2")
	if resp.Error != nil {
		t.Fatalf("in-flight prompt returned error: %+v", resp.Error)
	}
}

func TestServerServeUnblocksOnContextCancel(t *testing.T) {
	bridge := newMockBridge()
	inR, inW := io.Pipe()
	defer inW.Close()
	var outBuf, errBuf bytes.Buffer

	srv, err := NewServer(ServerConfig{
		Bridge: bridge,
		In:     inR,
		Out:    &outBuf,
		Err:    &errBuf,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(ctx)
	}()

	time.Sleep(20 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Serve(ctx) err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("Serve(ctx) remained blocked on stdin after context cancel")
	}
}

func TestSanitizeRemoteURLAndRepoMatching(t *testing.T) {
	cases := []struct {
		raw      string
		wantURL  string
		wantSlug string
	}{
		{
			raw:      "https://user:ghp_secret@github.com/Jomcgi-Org/Homelab.git?foo=1#frag",
			wantURL:  "https://github.com/Jomcgi-Org/Homelab.git",
			wantSlug: "github.com/jomcgi-org/homelab",
		},
		{
			raw:      "git@github.com:jomcgi-org/homelab.git",
			wantURL:  "git@github.com:jomcgi-org/homelab.git",
			wantSlug: "github.com/jomcgi-org/homelab",
		},
		{
			raw:      "git:secret@github.com:jomcgi-org/homelab.git",
			wantURL:  "git@github.com:jomcgi-org/homelab.git",
			wantSlug: "github.com/jomcgi-org/homelab",
		},
		{
			raw:      "ssh://git:pass@github.com:22/jomcgi/homelab.git",
			wantURL:  "ssh://git@github.com:22/jomcgi/homelab.git",
			wantSlug: "github.com/jomcgi/homelab",
		},
	}

	for _, tc := range cases {
		if got := SanitizeRemoteURL(tc.raw); got != tc.wantURL {
			t.Errorf("SanitizeRemoteURL(%q) = %q, want %q", tc.raw, got, tc.wantURL)
		}
		if got := NormalizeRepoSlug(tc.raw); got != tc.wantSlug {
			t.Errorf("NormalizeRepoSlug(%q) = %q, want %q", tc.raw, got, tc.wantSlug)
		}
	}

	agents := []protocol.AgentDescriptor{
		{ID: "a/default"},
		{ID: "factory/homelab-codex", RepoPatterns: []string{"github.com/jomcgi-org/homelab", "jomcgi/homelab"}},
		{ID: "factory/org-wildcard", RepoPatterns: []string{"github.com/acme/*"}},
	}
	if got := MatchAgentByRepo(agents, "github.com/jomcgi-org/homelab"); got != "factory/homelab-codex" {
		t.Errorf("MatchAgentByRepo(exact) = %q", got)
	}
	if got := MatchAgentByRepo(agents, "github.com/jomcgi/homelab"); got != "factory/homelab-codex" {
		t.Errorf("MatchAgentByRepo(owner/repo) = %q", got)
	}
	if got := MatchAgentByRepo(agents, "github.com/acme/service"); got != "factory/org-wildcard" {
		t.Errorf("MatchAgentByRepo(wildcard) = %q", got)
	}
	if got := MatchAgentByRepo(agents, "github.com/other/repo"); got != "" {
		t.Errorf("MatchAgentByRepo(unmatched) = %q, want empty", got)
	}
}

func TestBuildThreadTitleStripsT3Wrappers(t *testing.T) {
	p, err := readPrompt(texts(appNote, firstMessage("Fix the bridge auth middleware\nSecond line"), aboutT3))
	if err != nil {
		t.Fatal(err)
	}
	got := buildThreadTitle("t3-abc", p.message)
	want := "[t3:t3-abc] Fix the bridge auth middleware"
	if got != want {
		t.Fatalf("buildThreadTitle = %q, want %q", got, want)
	}
}

func TestGitContextPropagationAndRepoAutoSelect(t *testing.T) {
	mb := newMockBridge()
	mb.agentsResp.Agents[1].RepoPatterns = []string{"github.com/jomcgi-org/homelab"}

	h := startTestHarness(t, mb, "")
	h.server.gitDetector = func(_ context.Context, cwd string) *GitContext {
		if cwd != "/work/homelab" {
			return nil
		}
		return &GitContext{
			RemoteURL: "https://github.com/jomcgi-org/homelab.git",
			RepoSlug:  "github.com/jomcgi-org/homelab",
			Branch:    "feat/viewer",
			CommitSHA: "abcdef123456",
			Dirty:     true,
		}
	}

	// session/new with matching repo auto-selects ops/sre.
	h.sendRequest(1, MethodSessionNew, SessionNewParams{Cwd: "/work/homelab"})
	res, _ := h.readUntilResponse("1")
	var newRes SessionNewResult
	if err := json.Unmarshal(res.Result, &newRes); err != nil {
		t.Fatalf("unmarshal session/new: %v", err)
	}
	if newRes.Models.CurrentModelID != "ops/sre" {
		t.Fatalf("CurrentModelID = %q, want ops/sre via repoPatterns", newRes.Models.CurrentModelID)
	}

	// First prompt receives <t3_workspace_git_context> preamble and clean title.
	h.sendRequest(2, MethodSessionPrompt, SessionPromptParams{
		SessionID: newRes.SessionID,
		Prompt:    texts(firstMessage("Check cluster health"), aboutT3),
	})
	h.readUntilResponse("2")

	// Second prompt does NOT repeat the git preamble.
	h.sendRequest(3, MethodSessionPrompt, SessionPromptParams{
		SessionID: newRes.SessionID,
		Prompt:    []ContentBlock{{Type: "text", Text: "Follow up question"}},
	})
	h.readUntilResponse("3")

	mb.mu.Lock()
	defer mb.mu.Unlock()
	if len(mb.createCalls) != 1 {
		t.Fatalf("createCalls = %d, want 1", len(mb.createCalls))
	}
	if !strings.HasSuffix(mb.createCalls[0].Title, "] Check cluster health") {
		t.Errorf("CreateThread title = %q, want stripped title", mb.createCalls[0].Title)
	}
	if len(mb.turnCalls) != 2 {
		t.Fatalf("turnCalls = %d, want 2", len(mb.turnCalls))
	}
	firstText := mb.turnCalls[0].req.Text
	if !strings.Contains(firstText, "<t3_workspace_git_context>") ||
		!strings.Contains(firstText, "feat/viewer") ||
		!strings.Contains(firstText, "abcdef123456") ||
		!strings.Contains(firstText, "dirty") {
		t.Errorf("first turn missing git context preamble:\n%s", firstText)
	}
	if strings.Contains(mb.turnCalls[1].req.Text, "<t3_workspace_git_context>") {
		t.Errorf("second turn unexpectedly repeated git context preamble:\n%s", mb.turnCalls[1].req.Text)
	}
}

func TestSlashCommandFactoryViewer(t *testing.T) {
	mb := newMockBridge()
	mb.actorsResp = &protocol.ActorsResponse{
		Actors: []protocol.ActorSummary{
			{
				ActorInfo: protocol.ActorInfo{
					Atespace:      "factory-r-homelab",
					Name:          "session-pr-42",
					State:         "CRASHED",
					AssignedNode:  "worker-02",
					WorkerPool:    "homelab",
					SnapshotCount: 2,
					CrashMessage:  "oom killed",
					Available:     true,
				},
			},
			{
				ActorInfo: protocol.ActorInfo{
					Atespace:      "discord-explorer",
					Name:          "session-t3-1",
					State:         "RUNNING",
					AssignedNode:  "worker-01",
					SnapshotCount: 1,
					Available:     true,
				},
				AgentID:       "discord-explorer/explorer",
				OwnedByBridge: true,
			},
		},
		AtespaceErrors: map[string]string{
			"restricted-space": "permission denied",
		},
	}
	mb.actorDetails = map[string]*protocol.ActorDetailResponse{"factory-r-homelab/session-pr-42": {
		ActorSummary: mb.actorsResp.Actors[0],
		EgressPolicy: &protocol.EgressPolicyInfo{Available: true, Rules: []protocol.EgressRuleInfo{{Hostnames: []string{"github.com"}}}},
	}}

	h := startTestHarness(t, mb, "")

	h.sendRequest(1, MethodSessionNew, SessionNewParams{})
	res, _ := h.readUntilResponse("1")
	var newRes SessionNewResult
	if err := json.Unmarshal(res.Result, &newRes); err != nil {
		t.Fatal(err)
	}

	sendCmd := func(id int, cmd string) string {
		h.sendRequest(id, MethodSessionPrompt, SessionPromptParams{
			SessionID: newRes.SessionID,
			Prompt:    []ContentBlock{{Type: "text", Text: cmd}},
		})
		_, notes := h.readUntilResponse(fmt.Sprintf("%d", id))
		var b strings.Builder
		for _, n := range notes {
			var p SessionUpdateNotification
			if err := json.Unmarshal(n.Params, &p); err != nil {
				continue
			}
			var upd map[string]any
			if raw, err := json.Marshal(p.Update); err == nil {
				_ = json.Unmarshal(raw, &upd)
			}
			if upd["sessionUpdate"] == UpdateAgentMessageChunk {
				if content, ok := upd["content"].(map[string]any); ok {
					if txt, ok := content["text"].(string); ok {
						b.WriteString(txt)
					}
				}
			}
		}
		return b.String()
	}

	listOut := sendCmd(2, "/ate-factory")
	if !strings.Contains(listOut, "session-pr-42") || !strings.Contains(listOut, "**CRASHED**") || !strings.Contains(listOut, "oom killed") || !strings.Contains(listOut, "restricted-space") {
		t.Fatalf("/ate-factory output missing expected details:\n%s", listOut)
	}

	filteredOut := sendCmd(3, "/ate-actors discord-explorer")
	if !strings.Contains(filteredOut, "session-t3-1") || strings.Contains(filteredOut, "session-pr-42") {
		t.Fatalf("/ate-actors filter output unexpected:\n%s", filteredOut)
	}

	inspectOut := sendCmd(4, "/ate-factory inspect factory-r-homelab/session-pr-42")
	if !strings.Contains(inspectOut, "factory-r-homelab/session-pr-42") || !strings.Contains(inspectOut, "github.com") {
		t.Fatalf("/ate-factory inspect output unexpected:\n%s", inspectOut)
	}

	suspOut := sendCmd(5, "/ate-factory suspend factory-r-homelab/session-pr-42 sync")
	if !strings.Contains(suspOut, "SUSPENDING") {
		t.Fatalf("/ate-factory suspend output unexpected:\n%s", suspOut)
	}

	revOut := sendCmd(6, "/ate-factory revert factory-r-homelab/session-pr-42")
	if !strings.Contains(revOut, "reverted") {
		t.Fatalf("/ate-factory revert output unexpected:\n%s", revOut)
	}

	mb.mu.Lock()
	defer mb.mu.Unlock()
	if len(mb.actorSuspendCalls) != 1 || mb.actorSuspendCalls[0] != "factory-r-homelab/session-pr-42:sync" {
		t.Errorf("actorSuspendCalls = %v", mb.actorSuspendCalls)
	}
	if len(mb.actorRevertCalls) != 1 || mb.actorRevertCalls[0] != "factory-r-homelab/session-pr-42" {
		t.Errorf("actorRevertCalls = %v", mb.actorRevertCalls)
	}
}

func TestHTTPClientTokenCmd(t *testing.T) {
	var seenAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"agents":[]}`))
	}))
	defer srv.Close()

	client, err := NewHTTPClient(ClientConfig{
		BridgeURL: srv.URL,
		TokenCmd:  "printf 'exec-tok-42\n'",
	})
	if err != nil {
		t.Fatalf("NewHTTPClient: %v", err)
	}
	if _, err := client.Agents(context.Background()); err != nil {
		t.Fatalf("Agents: %v", err)
	}
	if seenAuth != "Bearer exec-tok-42" {
		t.Fatalf("Authorization = %q, want Bearer exec-tok-42", seenAuth)
	}
}

func TestSessionListAndLoadFactoryActors(t *testing.T) {
	mb := newMockBridge()
	mb.threads = []protocol.ThreadSummary{
		{
			SessionID: "ksess-own-1",
			AgentID:   "discord-explorer/explorer",
			Name:      "Own explorer thread",
			ActorName: "session-own-1",
			CreatedAt: time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC),
		},
	}
	mb.actorsResp = &protocol.ActorsResponse{
		Actors: []protocol.ActorSummary{
			{
				ActorInfo: protocol.ActorInfo{
					Atespace: "factory-r-homelab",
					Name:     "session-01a20001-0000-7000-8000-000000000001",
					State:    "SUSPENDED",
				},
			},
			{
				ActorInfo: protocol.ActorInfo{
					Atespace:      "factory-r-homelab",
					Name:          "session-01a238bc-42ec-7cbe-9624-2bc7e50f8c5b",
					State:         "CRASHED",
					AssignedNode:  "worker-01",
					CrashMessage:  "worker pod evicted",
					SnapshotCount: 2,
					Available:     true,
				},
				AgentID: "factory-r-homelab/homelab-codex",
			},
			{
				ActorInfo: protocol.ActorInfo{
					Atespace: "factory-r-homelab-review",
					Name:     "session-01a259ff-1111-7000-8000-000000000002",
					State:    "RUNNING",
				},
			},
			{
				ActorInfo: protocol.ActorInfo{
					Atespace: "discord-explorer",
					Name:     "session-own-1",
					State:    "RUNNING",
				},
				SessionID:     "ksess-own-1",
				OwnedByBridge: true,
			},
			{
				ActorInfo: protocol.ActorInfo{
					Atespace: "discord-explorer",
					Name:     "t3-ate-own-2-1",
					State:    "CRASHED",
				},
				SessionID:     "ksess-own-2", // a thread that the list does not have
				OwnedByBridge: true,
			},
		},
	}
	mb.actorDetails = map[string]*protocol.ActorDetailResponse{
		"factory-r-homelab/session-01a238bc-42ec-7cbe-9624-2bc7e50f8c5b": {
			ActorSummary: mb.actorsResp.Actors[1],
			EgressPolicy: &protocol.EgressPolicyInfo{
				Name:      "egress-homelab",
				Available: true,
				Rules: []protocol.EgressRuleInfo{
					{Protocol: "https", Hostnames: []string{"github.com"}, Ports: []int32{443}, HasEffects: true},
				},
			},
		},
	}

	h := startTestHarness(t, mb, "")

	// 1. session/list passes cwd through (never empty) and returns own thread + sorted deduplicated factory actors.
	h.sendRequest(1, MethodSessionList, map[string]any{"cwd": "/home/jomcgi/factory"})
	resp, _ := h.readUntilResponse("1")
	if resp.Error != nil {
		t.Fatalf("session/list error: %+v", resp.Error)
	}
	var listRes SessionListResult
	if err := json.Unmarshal(resp.Result, &listRes); err != nil {
		t.Fatalf("unmarshal session/list: %v", err)
	}
	if len(listRes.Sessions) != 4 {
		t.Fatalf("expected 4 sessions (1 own + 3 factory, deduped bridge actor), got %d: %+v", len(listRes.Sessions), listRes.Sessions)
	}
	for _, sess := range listRes.Sessions {
		if sess.Cwd != "/home/jomcgi/factory" {
			t.Fatalf("expected non-empty cwd /home/jomcgi/factory for %s, got %q", sess.SessionID, sess.Cwd)
		}
	}
	if listRes.Sessions[0].SessionID != "ksess-own-1" {
		t.Fatalf("expected own thread first, got %+v", listRes.Sessions[0])
	}
	if listRes.Sessions[1].SessionID != "actor:factory-r-homelab-review/session-01a259ff-1111-7000-8000-000000000002" {
		t.Fatalf("expected RUNNING actor second, got %+v", listRes.Sessions[1])
	}
	if listRes.Sessions[2].SessionID != "actor:factory-r-homelab/session-01a238bc-42ec-7cbe-9624-2bc7e50f8c5b" {
		t.Fatalf("expected CRASHED actor third, got %+v", listRes.Sessions[2])
	}
	if !strings.Contains(listRes.Sessions[2].Title, "session-01a238bc") || !strings.Contains(listRes.Sessions[2].Title, "CRASHED") {
		t.Fatalf("unexpected actor title: %q", listRes.Sessions[2].Title)
	}

	// 2. session/load on an actor session replays live actor overview with _meta.isReplay: true.
	actorSessionID := "actor:factory-r-homelab/session-01a238bc-42ec-7cbe-9624-2bc7e50f8c5b"
	h.sendRequest(2, MethodSessionLoad, map[string]any{
		"sessionId": actorSessionID,
		"cwd":       "/home/jomcgi/factory",
	})
	resp, notifs := h.readUntilResponse("2")
	if resp.Error != nil {
		t.Fatalf("session/load actor error: %+v", resp.Error)
	}
	if len(notifs) != 1 {
		t.Fatalf("expected 1 replay chunk on actor session/load, got %d", len(notifs))
	}
	_, u0 := decodeUpdate(t, notifs[0])
	meta0, _ := u0["_meta"].(map[string]any)
	if meta0["isReplay"] != true {
		t.Fatalf("expected isReplay=true, got %v", meta0)
	}
	content0, _ := u0["content"].(map[string]any)
	text0, _ := content0["text"].(string)
	if !strings.Contains(text0, "worker pod evicted") || !strings.Contains(text0, "Factory actor controls") {
		t.Fatalf("unexpected actor replay text:\n%s", text0)
	}
	// Drain available_commands_update notification.
	_ = h.readMessage()

	sendPrompt := func(id int, text string) string {
		t.Helper()
		h.sendRequest(id, MethodSessionPrompt, map[string]any{
			"sessionId": actorSessionID,
			"prompt":    []map[string]any{{"type": "text", "text": text}},
		})
		r, ns := h.readUntilResponse(fmt.Sprintf("%d", id))
		if r.Error != nil {
			t.Fatalf("prompt %q error: %+v", text, r.Error)
		}
		var b strings.Builder
		for _, n := range ns {
			_, upd := decodeUpdate(t, n)
			if upd["sessionUpdate"] == UpdateAgentMessageChunk {
				if c, ok := upd["content"].(map[string]any); ok {
					if s, ok := c["text"].(string); ok {
						b.WriteString(s)
					}
				}
			}
		}
		return b.String()
	}

	// 3. Plain actor commands & slash commands work directly in the thread.
	if out := sendPrompt(3, "status"); !strings.Contains(out, "worker pod evicted") {
		t.Fatalf("status prompt output unexpected:\n%s", out)
	}
	if out := sendPrompt(4, "suspend sync"); !strings.Contains(out, "SUSPENDING") {
		t.Fatalf("suspend prompt output unexpected:\n%s", out)
	}
	if out := sendPrompt(5, "revert"); !strings.Contains(out, "reverted") {
		t.Fatalf("revert prompt output unexpected:\n%s", out)
	}
	if out := sendPrompt(6, "/ate-egress"); !strings.Contains(out, "github.com") {
		t.Fatalf("/ate-egress output unexpected:\n%s", out)
	}
	if out := sendPrompt(7, "/ate-delete"); !strings.Contains(out, "Cannot delete external factory actor") {
		t.Fatalf("/ate-delete output unexpected:\n%s", out)
	}

	// 4. Post-load model sync (session/set_model / session/set_config_option) succeeds as a no-op on actor sessions.
	h.sendRequest(8, MethodSessionSetModel, map[string]any{
		"sessionId": actorSessionID,
		"modelId":   "ops/sre",
	})
	resp, _ = h.readUntilResponse("8")
	if resp.Error != nil {
		t.Fatalf("expected actor session/set_model to succeed as no-op, got error: %+v", resp.Error)
	}
	// Drain config_option_update notification.
	_ = h.readMessage()
	// Actor binding remains intact after set_model, including when T3 wraps turn-1 prompts with <t3_code_instructions>, <user_request>, and <runtime_info>.
	if out := sendPrompt(9, "<t3_code_instructions>meta</t3_code_instructions>\n\n<user_request>\nstatus\n</user_request> <runtime_info>info</runtime_info>"); !strings.Contains(out, "worker pod evicted") {
		t.Fatalf("wrapped status prompt unexpected:\n%s", out)
	}
	if out := sendPrompt(10, "<t3_code_instructions>meta</t3_code_instructions>\n\n<user_request>\n/ate-egress\n</user_request> <runtime_info>info</runtime_info>"); !strings.Contains(out, "github.com") {
		t.Fatalf("wrapped /ate-egress prompt unexpected:\n%s", out)
	}
}

func TestInteractiveFactoryActorSessionHistoryWatchSteerAndRestart(t *testing.T) {
	mb := newMockBridge()
	const (
		atespace       = "factory-r-homelab"
		actorName      = "session-01a29999-42ec-7cbe-9624-2bc7e50f8c5b"
		kagentSessID   = "01a29999-42ec-7cbe-9624-2bc7e50f8c5b"
		actorSessionID = "actor:factory-r-homelab/session-01a29999-42ec-7cbe-9624-2bc7e50f8c5b"
	)

	actorSummary := protocol.ActorSummary{
		ActorInfo: protocol.ActorInfo{
			Atespace:      atespace,
			Name:          actorName,
			State:         "RUNNING",
			AssignedNode:  "worker-02",
			SnapshotCount: 4,
			Available:     true,
		},
		SessionID:   kagentSessID,
		SessionName: "PR #42: fix ingress TLS",
		AgentID:     "factory-r-homelab/homelab-codex",
		Owner:       "factory/factory-connector",
		Interactive: true,
	}
	mb.actorsResp = &protocol.ActorsResponse{Actors: []protocol.ActorSummary{actorSummary}}
	mb.actorDetails = map[string]*protocol.ActorDetailResponse{
		atespace + "/" + actorName: {ActorSummary: actorSummary},
	}
	mb.details[kagentSessID] = &protocol.ThreadDetail{
		ThreadSummary: protocol.ThreadSummary{
			SessionID:    kagentSessID,
			AgentID:      "factory-r-homelab/homelab-codex",
			Name:         "PR #42: fix ingress TLS",
			Owner:        "factory/factory-connector",
			Delegated:    true,
			RuntimeState: "ready",
		},
		ActiveTaskID:    "task-live-1",
		ActiveTaskState: "WORKING",
	}
	mb.histories[kagentSessID] = &protocol.HistoryResponse{
		SessionID: kagentSessID,
		Messages: []protocol.HistoryMessage{
			{Role: "user", Text: "Please investigate the TLS flake on PR #42"},
			{Role: "agent", Text: "Found the root cause in cert-manager solver."},
		},
	}

	h := startTestHarness(t, mb, "")

	// 1. session/list uses SessionName for the sidebar title.
	h.sendRequest(1, MethodSessionList, map[string]any{"cwd": "/home/jomcgi/factory"})
	resp, _ := h.readUntilResponse("1")
	if resp.Error != nil {
		t.Fatalf("session/list error: %+v", resp.Error)
	}
	var listRes SessionListResult
	if err := json.Unmarshal(resp.Result, &listRes); err != nil {
		t.Fatalf("unmarshal session/list: %v", err)
	}
	if len(listRes.Sessions) != 1 {
		t.Fatalf("expected 1 session, got %d", len(listRes.Sessions))
	}
	wantTitle := "🟢 factory-r-homelab · PR #42: fix ingress TLS (RUNNING)"
	if listRes.Sessions[0].Title != wantTitle {
		t.Fatalf("session/list title = %q, want %q", listRes.Sessions[0].Title, wantTitle)
	}

	// 2. session/load replays actor overview + kagent conversation history.
	h.sendRequest(2, MethodSessionLoad, map[string]any{
		"sessionId": actorSessionID,
		"cwd":       "/home/jomcgi/factory",
	})
	resp, notifs := h.readUntilResponse("2")
	if resp.Error != nil {
		t.Fatalf("session/load error: %+v", resp.Error)
	}
	if len(notifs) != 3 {
		t.Fatalf("expected 3 replay notifications (overview + 2 history msgs), got %d", len(notifs))
	}
	_, u0 := decodeUpdate(t, notifs[0])
	_, u1 := decodeUpdate(t, notifs[1])
	_, u2 := decodeUpdate(t, notifs[2])
	if !strings.Contains(u0["content"].(map[string]any)["text"].(string), "Interactive factory session") {
		t.Fatalf("overview missing interactive hint: %+v", u0)
	}
	if u1["sessionUpdate"] != UpdateUserMessageChunk || !strings.Contains(u1["content"].(map[string]any)["text"].(string), "TLS flake") {
		t.Fatalf("history msg 1 unexpected: %+v", u1)
	}
	if u2["sessionUpdate"] != UpdateAgentMessageChunk || !strings.Contains(u2["content"].(map[string]any)["text"].(string), "cert-manager") {
		t.Fatalf("history msg 2 unexpected: %+v", u2)
	}
	_ = h.readMessage() // drain available_commands_update

	sendPrompt := func(id int, text string) (string, string) {
		t.Helper()
		h.sendRequest(id, MethodSessionPrompt, map[string]any{
			"sessionId": actorSessionID,
			"prompt":    []map[string]any{{"type": "text", "text": text}},
		})
		r, ns := h.readUntilResponse(fmt.Sprintf("%d", id))
		if r.Error != nil {
			t.Fatalf("prompt %q error: %+v", text, r.Error)
		}
		var pr SessionPromptResult
		_ = json.Unmarshal(r.Result, &pr)
		var b strings.Builder
		for _, n := range ns {
			_, upd := decodeUpdate(t, n)
			if upd["sessionUpdate"] == UpdateAgentMessageChunk {
				if c, ok := upd["content"].(map[string]any); ok {
					if s, ok := c["text"].(string); ok {
						b.WriteString(s)
					}
				}
			}
		}
		return b.String(), pr.StopReason
	}

	// 3. /ate-history renders formatted transcript.
	if out, _ := sendPrompt(3, "/ate-history"); !strings.Contains(out, "cert-manager solver") || !strings.Contains(out, "TLS flake") {
		t.Fatalf("/ate-history output unexpected:\n%s", out)
	}

	// 4. /ate-watch attaches read-only; cancelling watch must NOT call bridge.CancelTurn.
	watchStarted := make(chan struct{})
	mb.watchThreadFn = func(ctx context.Context, sessionID string, onEvent func(protocol.TurnEvent) error) error {
		_ = onEvent(protocol.TurnEvent{Type: protocol.EventStarted, TaskID: "task-live-1"})
		_ = onEvent(protocol.TurnEvent{Type: protocol.EventText, Text: "streaming live step..."})
		close(watchStarted)
		<-ctx.Done()
		return ctx.Err()
	}
	h.sendRequest(4, MethodSessionPrompt, map[string]any{
		"sessionId": actorSessionID,
		"prompt":    []map[string]any{{"type": "text", "text": "/ate-watch"}},
	})
	<-watchStarted
	h.sendNotification(MethodSessionCancel, map[string]any{"sessionId": actorSessionID})
	resp, _ = h.readUntilResponse("4")
	if resp.Error != nil {
		t.Fatalf("/ate-watch cancel error: %+v", resp.Error)
	}
	var watchRes SessionPromptResult
	_ = json.Unmarshal(resp.Result, &watchRes)
	if watchRes.StopReason != protocol.StopCancelled {
		t.Fatalf("/ate-watch stopReason = %q, want %q", watchRes.StopReason, protocol.StopCancelled)
	}
	mb.mu.Lock()
	cancelCount := len(mb.cancelCalls)
	mb.mu.Unlock()
	if cancelCount != 0 {
		t.Fatalf("cancelling /ate-watch must NOT call bridge.CancelTurn, got %d cancelCalls", cancelCount)
	}

	// 5. /ate-watch on an idle session (409 Conflict) returns a friendly message instead of RPC error.
	mb.watchThreadFn = func(ctx context.Context, sessionID string, onEvent func(protocol.TurnEvent) error) error {
		return &BridgeError{StatusCode: http.StatusConflict, Code: "no_active_turn", Message: "no active task"}
	}
	if out, sr := sendPrompt(5, "/ate-watch"); sr != protocol.StopEndTurn || !strings.Contains(out, "No active task is currently running") {
		t.Fatalf("idle /ate-watch unexpected: stop=%q out=%q", sr, out)
	}

	// 6. Direct guidance AND /ate-steer both call RunTurn on the backing kagent session with InterruptActive=true.
	if out, sr := sendPrompt(6, "Please add a unit test for the cert solver"); sr != protocol.StopEndTurn || out != "ok" {
		t.Fatalf("direct guidance unexpected: stop=%q out=%q", sr, out)
	}
	if out, sr := sendPrompt(7, "/ate-steer Focus on edge cases"); sr != protocol.StopEndTurn || out != "ok" {
		t.Fatalf("/ate-steer unexpected: stop=%q out=%q", sr, out)
	}
	mb.mu.Lock()
	if len(mb.turnCalls) != 2 {
		mb.mu.Unlock()
		t.Fatalf("expected 2 RunTurn calls, got %d", len(mb.turnCalls))
	}
	if mb.turnCalls[0].sessionID != kagentSessID || !mb.turnCalls[0].req.InterruptActive || mb.turnCalls[0].req.Text != "Please add a unit test for the cert solver" {
		mb.mu.Unlock()
		t.Fatalf("turnCall[0] unexpected: %+v", mb.turnCalls[0])
	}
	if mb.turnCalls[1].sessionID != kagentSessID || !mb.turnCalls[1].req.InterruptActive || mb.turnCalls[1].req.Text != "Focus on edge cases" {
		mb.mu.Unlock()
		t.Fatalf("turnCall[1] unexpected: %+v", mb.turnCalls[1])
	}
	mb.mu.Unlock()

	// 7. /ate-restart <prompt> on a crashed session calls RevertThread first, then RunTurn.
	mb.mu.Lock()
	mb.details[kagentSessID].Actor = &protocol.ActorInfo{State: "CRASHED"}
	mb.mu.Unlock()
	if out, sr := sendPrompt(8, "/ate-restart Re-run bb test now"); sr != protocol.StopEndTurn || out != "ok" {
		t.Fatalf("/ate-restart unexpected: stop=%q out=%q", sr, out)
	}
	mb.mu.Lock()
	if len(mb.revertCalls) != 1 || mb.revertCalls[0] != kagentSessID {
		mb.mu.Unlock()
		t.Fatalf("expected RevertThread on %s before restart turn, got %+v", kagentSessID, mb.revertCalls)
	}
	if len(mb.turnCalls) != 3 || mb.turnCalls[2].req.Text != "Re-run bb test now" || !mb.turnCalls[2].req.InterruptActive {
		mb.mu.Unlock()
		t.Fatalf("restart turnCall unexpected: %+v", mb.turnCalls)
	}
	mb.mu.Unlock()
}

func TestServeRecoversFrameBoundary(t *testing.T) {
	// Put the ID after a parameter that exceeds the reader's 64 KiB buffer.
	input := "{broken\n" + `{"jsonrpc":"2.0","method":"authenticate","params":{"methodId":"` +
		strings.Repeat("a", 128*1024) + `"},"id":17}` + "\n" +
		`{"jsonrpc":"2.0","id":18}` + "\n"
	var out bytes.Buffer
	server, err := NewServer(ServerConfig{Bridge: newMockBridge(), In: strings.NewReader(input), Out: &out})
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Serve(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		id   string
		code int
	}{{"null", ErrCodeParseError}, {"17", 0}, {"18", ErrCodeInvalidRequest}} {
		line, err := out.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var reply rawEnvelope
		if err := json.Unmarshal(line, &reply); err != nil {
			t.Fatal(err)
		}
		if reply.JSONRPC != JSONRPCVersion || string(reply.ID) != want.id {
			t.Fatalf("unexpected envelope: %s", line)
		}
		if want.code == 0 {
			if reply.Error != nil || string(reply.Result) != "{}" {
				t.Fatalf("authenticate response: %s", line)
			}
		} else if reply.Error == nil || reply.Error.Code != want.code {
			t.Fatalf("want error %d, got %s", want.code, line)
		}
	}
	if out.Len() != 0 {
		t.Fatalf("extra output: %s", out.Bytes())
	}
}

func TestServeDisconnectMidFrame(t *testing.T) {
	r, w := io.Pipe()
	defer r.Close()
	go func() {
		_, _ = io.WriteString(w, `{"method":"initialize","id":`)
		_ = w.CloseWithError(io.ErrUnexpectedEOF)
	}()
	var out bytes.Buffer
	server, err := NewServer(ServerConfig{Bridge: newMockBridge(), In: r, Out: &out})
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Serve(context.Background()); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("Serve returned %v, want transport error", err)
	}
	var reply rawEnvelope
	if err := json.Unmarshal(out.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	if string(reply.ID) != "null" || reply.Error == nil || reply.Error.Code != ErrCodeParseError {
		t.Fatalf("partial request response: %s", out.Bytes())
	}
}

func TestCancelRequestBeforeTaskID(t *testing.T) {
	bridge := newMockBridge()
	started := make(chan struct{})
	bridge.runTurnFn = func(ctx context.Context, _ string, _ protocol.TurnRequest, _ func(protocol.TurnEvent) error) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
	h := startTestHarness(t, bridge, "")
	h.sendRequest(1, MethodSessionNew, map[string]any{})
	resp, _ := h.readUntilResponse("1")
	var session SessionNewResult
	if err := json.Unmarshal(resp.Result, &session); err != nil {
		t.Fatal(err)
	}
	h.sendRequest(2, MethodSessionPrompt, map[string]any{
		"sessionId": session.SessionID,
		"prompt":    []map[string]string{{"type": "text", "text": "hello"}},
	})
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("turn did not start")
	}
	h.sendRequest(3, MethodSessionCancel, map[string]string{"sessionId": session.SessionID})
	seen := map[string]bool{}
	for len(seen) < 2 {
		reply := h.readMessage()
		id := string(reply.ID)
		if id == "" {
			continue
		}
		if seen[id] || reply.Error != nil {
			t.Fatalf("unexpected reply: %+v", reply)
		}
		switch id {
		case "2":
			var result SessionPromptResult
			if err := json.Unmarshal(reply.Result, &result); err != nil || result.StopReason != protocol.StopCancelled {
				t.Fatalf("prompt result: %s", reply.Result)
			}
		case "3":
			if string(reply.Result) != "{}" {
				t.Fatalf("cancel result: %s", reply.Result)
			}
		default:
			t.Fatalf("unexpected response ID %s", id)
		}
		seen[id] = true
	}
}

func TestServeFinalFrameAtEOF(t *testing.T) {
	const request = `{"jsonrpc":"2.0","method":"authenticate","id":"last"}`
	type response struct {
		id   string
		code int
	}
	success := response{id: `"last"`}
	parseError := response{id: "null", code: ErrCodeParseError}
	for _, tc := range []struct {
		name  string
		input string
		want  []response
	}{
		{"empty stream", "", nil},
		{"blank frames and trailing whitespace", "\r\n\t\n ", nil},
		{"complete request without newline", request, []response{success}},
		{"truncated request without newline", `{"id":1,"method":`, []response{parseError}},
		{"two objects on one line then final request", request + request + "\r\n" + request, []response{parseError, success}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			server, err := NewServer(ServerConfig{Bridge: newMockBridge(), In: strings.NewReader(tc.input), Out: &out})
			if err != nil {
				t.Fatal(err)
			}
			if err := server.Serve(context.Background()); err != nil {
				t.Fatal(err)
			}
			for _, want := range tc.want {
				line, err := out.ReadBytes('\n')
				if err != nil {
					t.Fatalf("reading response for %s: %v", want.id, err)
				}
				var got rawEnvelope
				if err := json.Unmarshal(line, &got); err != nil {
					t.Fatal(err)
				}
				if got.JSONRPC != JSONRPCVersion || string(got.ID) != want.id {
					t.Fatalf("want JSON-RPC response for %s, got %s", want.id, line)
				}
				if want.code == 0 {
					if got.Error != nil || string(got.Result) != "{}" {
						t.Fatalf("want successful authentication, got %s", line)
					}
				} else if got.Error == nil || got.Error.Code != want.code || got.Result != nil {
					t.Fatalf("want RPC error %d, got %s", want.code, line)
				}
			}
			if out.Len() != 0 {
				t.Fatalf("unexpected trailing output: %q", out.Bytes())
			}
		})
	}
}

func (m *mockBridge) MessageActor(_ context.Context, space, name string, req protocol.ActorMessage, emit func(protocol.TurnEvent) error) error {
	if err := emit(protocol.TurnEvent{Type: protocol.EventText, Text: space + "/" + name + " " + req.Mode + " " + req.Message}); err != nil {
		return err
	}
	return emit(protocol.TurnEvent{Type: protocol.EventDone, StopReason: protocol.StopEndTurn})
}
