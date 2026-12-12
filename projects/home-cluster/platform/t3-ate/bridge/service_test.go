package bridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/ate"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// --- Fakes ---

type fakeSessions struct {
	mu          sync.Mutex
	sessions    map[string]*kagent.Session
	listPages   map[string]map[string]listPage // agentID -> pageToken -> page
	createSeq   int
	lastReqID   string
	namedCalls  map[string]string
	revertCalls []string
	deleteCalls []string
	forceCalls  []string
	createErr   error
	getErr      error
	revertErr   error
	deleteErr   error
}

type listPage struct {
	sessions []*kagent.Session
	next     string
}

func newFakeSessions() *fakeSessions {
	return &fakeSessions{
		sessions:   make(map[string]*kagent.Session),
		listPages:  make(map[string]map[string]listPage),
		namedCalls: make(map[string]string),
	}
}

func (f *fakeSessions) add(s *kagent.Session) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := *s
	f.sessions[s.ID] = &cp
}

func (f *fakeSessions) CreateSession(_ context.Context, agent kagent.AgentRef, requestID string) (*kagent.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return nil, f.createErr
	}
	f.createSeq++
	f.lastReqID = requestID
	id := fmt.Sprintf("sess-%d", f.createSeq)
	s := &kagent.Session{
		ID:               id,
		ContextID:        id,
		AgentNamespace:   agent.Namespace,
		AgentName:        agent.Name,
		PreparedRevision: "rev-1",
		State:            kagent.RuntimeReady,
		CreatedAt:        time.Date(2026, 4, 1, 12, 0, f.createSeq, 0, time.UTC),
	}
	f.sessions[id] = s
	cp := *s
	return &cp, nil
}

func (f *fakeSessions) GetSession(_ context.Context, id string) (*kagent.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return nil, f.getErr
	}
	s, ok := f.sessions[id]
	if !ok {
		return nil, kagent.ErrSessionNotFound
	}
	cp := *s
	return &cp, nil
}

func (f *fakeSessions) RevertSession(_ context.Context, id string) (*kagent.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.revertErr != nil {
		return nil, f.revertErr
	}
	s, ok := f.sessions[id]
	if !ok {
		return nil, kagent.ErrSessionNotFound
	}
	f.revertCalls = append(f.revertCalls, id)
	s.State = kagent.RuntimeReady
	s.Operation = kagent.OperationNone
	s.FailureReason = ""
	s.FailureMsg = ""
	cp := *s
	return &cp, nil
}

func (f *fakeSessions) ListSessions(_ context.Context, agent kagent.AgentRef, pageToken string) ([]*kagent.Session, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	agentID := protocol.AgentID(agent.Namespace, agent.Name)
	if pages, ok := f.listPages[agentID]; ok {
		p := pages[pageToken]
		return p.sessions, p.next, nil
	}
	var out []*kagent.Session
	for _, s := range f.sessions {
		if s.AgentNamespace == agent.Namespace && s.AgentName == agent.Name {
			cp := *s
			out = append(out, &cp)
		}
	}
	return out, "", nil
}

func (f *fakeSessions) DeleteSession(_ context.Context, id string) (*kagent.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteErr != nil {
		return nil, f.deleteErr
	}
	s, ok := f.sessions[id]
	if !ok {
		return nil, kagent.ErrSessionNotFound
	}
	f.deleteCalls = append(f.deleteCalls, id)
	s.State = kagent.RuntimeDeleted
	cp := *s
	return &cp, nil
}

func (f *fakeSessions) ForceDeleteSession(_ context.Context, id string) (*kagent.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteErr != nil {
		return nil, f.deleteErr
	}
	s, ok := f.sessions[id]
	if !ok {
		return nil, kagent.ErrSessionNotFound
	}
	f.forceCalls = append(f.forceCalls, id)
	s.State = kagent.RuntimeDeleted
	cp := *s
	return &cp, nil
}

func (f *fakeSessions) NameSession(_ context.Context, id, name string) (*kagent.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[id]
	if !ok {
		return nil, kagent.ErrSessionNotFound
	}
	f.namedCalls[id] = name
	s.Name = name
	cp := *s
	return &cp, nil
}

type fakeA2A struct {
	mu           sync.Mutex
	sendFn       func(ctx context.Context, agent kagent.AgentRef, msg kagent.Message) (*kagent.Task, error)
	getTaskFn    func(ctx context.Context, agent kagent.AgentRef, taskID string) (*kagent.Task, error)
	listTasksFn  func(ctx context.Context, agent kagent.AgentRef, contextID, state, pageToken string) (*kagent.TaskPage, error)
	cancelTaskFn func(ctx context.Context, agent kagent.AgentRef, taskID string) (*kagent.Task, error)
	subscribeFn  func(ctx context.Context, agent kagent.AgentRef, taskID string, onEvent func(kagent.StreamEvent)) (*kagent.Task, error)

	tasks       map[string]*kagent.Task
	sendCount   int
	lastMsg     kagent.Message
	cancelCalls []string
}

func newFakeA2A() *fakeA2A {
	return &fakeA2A{
		tasks: make(map[string]*kagent.Task),
	}
}

func (f *fakeA2A) Send(ctx context.Context, agent kagent.AgentRef, msg kagent.Message) (*kagent.Task, error) {
	f.mu.Lock()
	f.sendCount++
	f.lastMsg = msg
	fn := f.sendFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, agent, msg)
	}
	return &kagent.Task{ID: "task-1", ContextID: msg.ContextID, Status: kagent.TaskStatus{State: kagent.StateCompleted}}, nil
}

func (f *fakeA2A) GetTask(ctx context.Context, agent kagent.AgentRef, taskID string) (*kagent.Task, error) {
	f.mu.Lock()
	fn := f.getTaskFn
	var found *kagent.Task
	if f.tasks != nil {
		if t, ok := f.tasks[taskID]; ok {
			cp := *t
			found = &cp
		}
	}
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, agent, taskID)
	}
	if found != nil {
		return found, nil
	}
	return nil, kagent.ErrTaskNotFound
}

func (f *fakeA2A) ListTasks(ctx context.Context, agent kagent.AgentRef, contextID, state, pageToken string) (*kagent.TaskPage, error) {
	f.mu.Lock()
	fn := f.listTasksFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, agent, contextID, state, pageToken)
	}
	return &kagent.TaskPage{Tasks: []*kagent.Task{}, PageSize: 100}, nil
}

func (f *fakeA2A) CancelTask(ctx context.Context, agent kagent.AgentRef, taskID string) (*kagent.Task, error) {
	f.mu.Lock()
	f.cancelCalls = append(f.cancelCalls, taskID)
	fn := f.cancelTaskFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, agent, taskID)
	}
	return &kagent.Task{ID: taskID, Status: kagent.TaskStatus{State: kagent.StateCanceled}}, nil
}

func (f *fakeA2A) Subscribe(ctx context.Context, agent kagent.AgentRef, taskID string, onEvent func(kagent.StreamEvent)) (*kagent.Task, error) {
	f.mu.Lock()
	fn := f.subscribeFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, agent, taskID, onEvent)
	}
	return &kagent.Task{ID: taskID, Status: kagent.TaskStatus{State: kagent.StateCompleted}}, nil
}

type fakeAte struct {
	mu               sync.Mutex
	actor            *protocol.ActorInfo
	actorErr         error
	actorsByAtespace map[string][]protocol.ActorInfo
	listErrors       map[string]error
	egress           *protocol.EgressPolicyInfo
	egressErr        error
	suspendCalls     []suspendCall
	suspendErr       error
	revertCalls      []string
}

type suspendCall struct {
	atespace string
	name     string
	mode     string
}

func (f *fakeAte) GetActor(_ context.Context, atespace, name string) (*protocol.ActorInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.actorErr != nil {
		return nil, f.actorErr
	}
	if f.actor != nil {
		cp := *f.actor
		return &cp, nil
	}
	return &protocol.ActorInfo{
		Atespace:  atespace,
		Name:      name,
		State:     "RUNNING",
		Available: true,
	}, nil
}

func (f *fakeAte) ListActors(_ context.Context, atespace string) ([]protocol.ActorInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err, ok := f.listErrors[atespace]; ok {
		return nil, err
	}
	out := make([]protocol.ActorInfo, len(f.actorsByAtespace[atespace]))
	copy(out, f.actorsByAtespace[atespace])
	return out, nil
}

func (f *fakeAte) SuspendActor(_ context.Context, atespace, name, mode string) (*protocol.ActorInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.suspendCalls = append(f.suspendCalls, suspendCall{atespace: atespace, name: name, mode: mode})
	if f.suspendErr != nil {
		return nil, f.suspendErr
	}
	return &protocol.ActorInfo{
		Atespace:  atespace,
		Name:      name,
		State:     "SUSPENDING",
		Available: true,
	}, nil
}

func (f *fakeAte) RevertActor(_ context.Context, atespace, name string) (*protocol.ActorInfo, error) {
	f.mu.Lock()
	f.revertCalls = append(f.revertCalls, atespace+"/"+name)
	f.mu.Unlock()
	return &protocol.ActorInfo{Atespace: atespace, Name: name, State: "RUNNING", Available: true}, nil
}

func (f *fakeAte) GetActorEgressPolicy(_ context.Context, _, _ string) (*protocol.EgressPolicyInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.egressErr != nil {
		return nil, f.egressErr
	}
	if f.egress != nil {
		cp := *f.egress
		return &cp, nil
	}
	return &protocol.EgressPolicyInfo{
		Name:      "coder-egress",
		Available: true,
		Rules: []protocol.EgressRuleInfo{
			{Protocol: "https", Hostnames: []string{"github.com"}, Ports: []int32{443}},
		},
	}, nil
}

func testConfig() Config {
	return Config{
		Agents: []protocol.AgentDescriptor{
			{Namespace: "agents", Name: "coder", DisplayName: "Coder"},
			{Namespace: "agents", Name: "reviewer"},
		},
	}
}

func newTestService(t *testing.T, sessions SessionStore, a2a A2AClient, ateCtl AteController) *Service {
	t.Helper()
	svc, err := NewService(testConfig(), sessions, a2a, ateCtl, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	svc.SendRetryInitial = 5 * time.Millisecond
	svc.SendRetryMax = 10 * time.Millisecond
	svc.SendRetryBudget = 200 * time.Millisecond
	svc.PollInterval = 5 * time.Millisecond
	return svc
}

// --- Tests ---

func TestConfigNormalizeAndValidation(t *testing.T) {
	cfg, err := ParseConfig([]byte(`{
		"agents": [
			{"namespace": "agents", "name": "coder"},
			{"namespace": "ops", "name": "triage", "atespace": "ops-ate", "displayName": "Triage Bot"}
		]
	}`))
	if err != nil {
		t.Fatalf("ParseConfig valid: %v", err)
	}
	if cfg.DefaultAgentID != "agents/coder" {
		t.Fatalf("DefaultAgentID = %q, want agents/coder", cfg.DefaultAgentID)
	}
	if cfg.Agents[0].ID != "agents/coder" || cfg.Agents[0].Atespace != "agents" || cfg.Agents[0].DisplayName != "agents/coder" {
		t.Fatalf("unexpected normalized agent[0]: %+v", cfg.Agents[0])
	}
	if cfg.Agents[1].Atespace != "ops-ate" || cfg.Agents[1].DisplayName != "Triage Bot" {
		t.Fatalf("unexpected normalized agent[1]: %+v", cfg.Agents[1])
	}

	cases := []struct {
		name string
		raw  string
	}{
		{"empty allowlist", `{"agents": []}`},
		{"duplicate id", `{"agents": [{"namespace":"a","name":"b"},{"namespace":"a","name":"b"}]}`},
		{"bad default", `{"defaultAgentId":"a/other","agents":[{"namespace":"a","name":"b"}]}`},
		{"missing name", `{"agents":[{"namespace":"a"}]}`},
		{"mismatched id", `{"agents":[{"id":"x/y","namespace":"a","name":"b"}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseConfig([]byte(tc.raw)); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestAllowlistEnforcementAcrossAllOperations(t *testing.T) {
	fs := newFakeSessions()
	fs.add(&kagent.Session{
		ID:             "foreign-sess",
		ContextID:      "foreign-sess",
		AgentNamespace: "secret-ns",
		AgentName:      "admin-agent",
		State:          kagent.RuntimeReady,
	})
	fa := &fakeA2A{}
	fate := &fakeAte{}
	svc := newTestService(t, fs, fa, fate)
	ctx := context.Background()

	if _, err := svc.CreateThread(ctx, protocol.CreateThreadRequest{AgentID: "secret-ns/admin-agent"}); !errors.Is(err, ErrAgentNotAllowed) {
		t.Errorf("CreateThread err = %v, want ErrAgentNotAllowed", err)
	}
	if _, err := svc.ListThreads(ctx, "secret-ns/admin-agent"); !errors.Is(err, ErrAgentNotAllowed) {
		t.Errorf("ListThreads err = %v, want ErrAgentNotAllowed", err)
	}
	if _, err := svc.GetThread(ctx, "foreign-sess"); !errors.Is(err, ErrAgentNotAllowed) {
		t.Errorf("GetThread err = %v, want ErrAgentNotAllowed", err)
	}
	if _, err := svc.GetHistory(ctx, "foreign-sess"); !errors.Is(err, ErrAgentNotAllowed) {
		t.Errorf("GetHistory err = %v, want ErrAgentNotAllowed", err)
	}
	if err := svc.RunTurn(ctx, "foreign-sess", protocol.TurnRequest{Text: "hi"}, nil); !errors.Is(err, ErrAgentNotAllowed) {
		t.Errorf("RunTurn err = %v, want ErrAgentNotAllowed", err)
	}
	if _, err := svc.CancelTurn(ctx, "foreign-sess", "task-1"); !errors.Is(err, ErrAgentNotAllowed) {
		t.Errorf("CancelTurn err = %v, want ErrAgentNotAllowed", err)
	}
	if _, err := svc.SuspendThread(ctx, "foreign-sess", protocol.SuspendAsync); !errors.Is(err, ErrAgentNotAllowed) {
		t.Errorf("SuspendThread err = %v, want ErrAgentNotAllowed", err)
	}
	if _, err := svc.RevertThread(ctx, "foreign-sess"); !errors.Is(err, ErrAgentNotAllowed) {
		t.Errorf("RevertThread err = %v, want ErrAgentNotAllowed", err)
	}
	if _, err := svc.DeleteThread(ctx, "foreign-sess", false); !errors.Is(err, ErrAgentNotAllowed) {
		t.Errorf("DeleteThread err = %v, want ErrAgentNotAllowed", err)
	}
	if _, err := svc.DeleteThread(ctx, "foreign-sess", true); !errors.Is(err, ErrAgentNotAllowed) {
		t.Errorf("DeleteThread(force) err = %v, want ErrAgentNotAllowed", err)
	}
}

func TestListThreadsPaginationFiltersGoneAndSortsNewestFirst(t *testing.T) {
	fs := newFakeSessions()
	t1 := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 4, 1, 11, 0, 0, 0, time.UTC)

	fs.listPages["agents/coder"] = map[string]listPage{
		"": {
			sessions: []*kagent.Session{
				{ID: "s-old", ContextID: "s-old", AgentNamespace: "agents", AgentName: "coder", State: kagent.RuntimeReady, CreatedAt: t1},
				{ID: "s-gone", ContextID: "s-gone", AgentNamespace: "agents", AgentName: "coder", State: kagent.RuntimeDeleting, CreatedAt: t2},
			},
			next: "page-2",
		},
		"page-2": {
			sessions: []*kagent.Session{
				{ID: "s-new", ContextID: "s-new", AgentNamespace: "agents", AgentName: "coder", State: kagent.RuntimeSuspended, CreatedAt: t2},
			},
		},
	}
	fs.listPages["agents/reviewer"] = map[string]listPage{
		"": {
			sessions: []*kagent.Session{
				{ID: "s-mid", ContextID: "s-mid", AgentNamespace: "agents", AgentName: "reviewer", State: kagent.RuntimeReady, CreatedAt: t3},
			},
		},
	}

	svc := newTestService(t, fs, &fakeA2A{}, nil)
	resp, err := svc.ListThreads(context.Background(), "")
	if err != nil {
		t.Fatalf("ListThreads: %v", err)
	}
	if len(resp.Threads) != 3 {
		t.Fatalf("got %d threads, want 3: %+v", len(resp.Threads), resp.Threads)
	}
	gotIDs := []string{resp.Threads[0].SessionID, resp.Threads[1].SessionID, resp.Threads[2].SessionID}
	wantIDs := []string{"s-new", "s-mid", "s-old"}
	for i := range wantIDs {
		if gotIDs[i] != wantIDs[i] {
			t.Fatalf("got order %v, want %v", gotIDs, wantIDs)
		}
	}
	if resp.Threads[0].RuntimeState != "suspended" {
		t.Errorf("s-new RuntimeState = %q, want suspended", resp.Threads[0].RuntimeState)
	}
}

func TestCreateAndGetThreadEnrichmentGracefulDegradation(t *testing.T) {
	fs := newFakeSessions()
	fate := &fakeAte{
		actorErr:  ate.ErrUnavailable,
		egressErr: ate.ErrUnavailable,
	}
	svc := newTestService(t, fs, &fakeA2A{}, fate)

	detail, err := svc.CreateThread(context.Background(), protocol.CreateThreadRequest{
		Title: "Debug build",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	if detail.AgentID != "agents/coder" {
		t.Errorf("AgentID = %q, want default agents/coder", detail.AgentID)
	}
	if detail.Name != "Debug build" {
		t.Errorf("Name = %q, want Debug build", detail.Name)
	}
	if fs.lastReqID == "" {
		t.Errorf("expected generated UUID requestId")
	}
	if detail.Actor == nil || detail.Actor.Available || detail.Actor.Error == "" {
		t.Errorf("expected unavailable actor error metadata, got %+v", detail.Actor)
	}
	if detail.EgressPolicy == nil || detail.EgressPolicy.Available || detail.EgressPolicy.Error == "" {
		t.Errorf("expected unavailable egress error metadata, got %+v", detail.EgressPolicy)
	}

	// Now with nil ate controller.
	svcNilAte := newTestService(t, fs, &fakeA2A{}, nil)
	got, err := svcNilAte.GetThread(context.Background(), detail.SessionID)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	if got.Actor == nil || got.Actor.Available {
		t.Errorf("expected unavailable actor with nil ate, got %+v", got.Actor)
	}
}

func TestGetHistoryPaginationAndChronologicalOrder(t *testing.T) {
	fs := newFakeSessions()
	fs.add(&kagent.Session{
		ID: "s1", ContextID: "ctx-1", AgentNamespace: "agents", AgentName: "coder", State: kagent.RuntimeReady,
	})

	fa := &fakeA2A{
		listTasksFn: func(_ context.Context, _ kagent.AgentRef, contextID, _, pageToken string) (*kagent.TaskPage, error) {
			if contextID != "ctx-1" {
				t.Errorf("contextID = %q, want ctx-1", contextID)
			}
			if pageToken == "" {
				return &kagent.TaskPage{
					Tasks:         []*kagent.Task{{ID: "t2", ContextID: "ctx-1"}},
					TotalSize:     2,
					PageSize:      1,
					NextPageToken: "p2",
				}, nil
			}
			return &kagent.TaskPage{
				Tasks:     []*kagent.Task{{ID: "t1", ContextID: "ctx-1"}},
				TotalSize: 2,
				PageSize:  1,
			}, nil
		},
		getTaskFn: func(_ context.Context, _ kagent.AgentRef, taskID string) (*kagent.Task, error) {
			if taskID == "t1" {
				return &kagent.Task{
					ID:     "t1",
					Status: kagent.TaskStatus{State: kagent.StateCompleted, Timestamp: "2026-04-01T10:00:00Z"},
					History: []*kagent.Message{
						{Role: "ROLE_USER", Parts: []kagent.Part{{Text: "first prompt"}}},
					},
					Artifacts: []*kagent.Artifact{
						{ArtifactID: "a1", Parts: []kagent.Part{{Text: "first answer"}}},
					},
				}, nil
			}
			return &kagent.Task{
				ID:     "t2",
				Status: kagent.TaskStatus{State: kagent.StateCompleted, Timestamp: "2026-04-01T10:05:00Z"},
				History: []*kagent.Message{
					{Role: "ROLE_USER", Parts: []kagent.Part{{Text: "second prompt"}}},
				},
				Artifacts: []*kagent.Artifact{
					{ArtifactID: "a2", Parts: []kagent.Part{{Text: "second answer"}}},
				},
			}, nil
		},
	}

	svc := newTestService(t, fs, fa, nil)
	hist, err := svc.GetHistory(context.Background(), "s1")
	if err != nil {
		t.Fatalf("GetHistory: %v", err)
	}
	if len(hist.Messages) != 4 {
		t.Fatalf("got %d messages, want 4: %+v", len(hist.Messages), hist.Messages)
	}
	want := []struct{ role, text string }{
		{"user", "first prompt"},
		{"assistant", "first answer"},
		{"user", "second prompt"},
		{"assistant", "second answer"},
	}
	for i, w := range want {
		if hist.Messages[i].Role != w.role || hist.Messages[i].Text != w.text {
			t.Errorf("msg[%d] = %+v, want %+v", i, hist.Messages[i], w)
		}
	}
}

func TestRunTurnAutoRevertCrashedSessionAndPlacementWaitRetry(t *testing.T) {
	fs := newFakeSessions()
	fs.add(&kagent.Session{
		ID:             "crashed-sess",
		ContextID:      "crashed-sess",
		AgentNamespace: "agents",
		AgentName:      "coder",
		State:          kagent.RuntimeFailed,
		FailureReason:  kagent.ReasonRuntimeCrashed,
		FailureMsg:     "OOMKilled",
	})

	attempts := 0
	fa := &fakeA2A{
		sendFn: func(_ context.Context, _ kagent.AgentRef, msg kagent.Message) (*kagent.Task, error) {
			attempts++
			if attempts <= 2 {
				return nil, fmt.Errorf("%w: waking actor", kagent.ErrPlacementWait)
			}
			if len(msg.Parts) != 2 || msg.Parts[0].Text != "fix it" || string(msg.Parts[1].Raw) != "pngbytes" {
				t.Errorf("unexpected sent parts: %+v", msg.Parts)
			}
			return &kagent.Task{
				ID:        "task-99",
				ContextID: msg.ContextID,
				Status:    kagent.TaskStatus{State: kagent.StateCompleted},
				Artifacts: []*kagent.Artifact{
					{ArtifactID: "a1", Parts: []kagent.Part{{Text: "fixed"}}},
				},
			}, nil
		},
	}

	svc := newTestService(t, fs, fa, nil)
	var events []protocol.TurnEvent
	err := svc.RunTurn(context.Background(), "crashed-sess", protocol.TurnRequest{
		Text: "fix it",
		Images: []protocol.ImageInput{
			{Data: []byte("pngbytes"), MediaType: "image/png", Filename: "err.png"},
		},
	}, func(ev protocol.TurnEvent) error {
		events = append(events, ev)
		return nil
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if len(fs.revertCalls) != 1 || fs.revertCalls[0] != "crashed-sess" {
		t.Fatalf("expected 1 RevertSession call, got %v", fs.revertCalls)
	}
	if attempts != 3 {
		t.Fatalf("expected 3 Send attempts, got %d", attempts)
	}

	var phases []string
	var gotText, gotDone string
	for _, ev := range events {
		switch ev.Type {
		case protocol.EventPhase:
			phases = append(phases, ev.Phase)
		case protocol.EventText:
			gotText += ev.Text
		case protocol.EventDone:
			gotDone = ev.StopReason
		}
	}
	if len(phases) != 2 || phases[0] != "reverting_crashed_session" || phases[1] != "resuming_actor" {
		t.Fatalf("phases = %v, want [reverting_crashed_session resuming_actor]", phases)
	}
	if gotText != "fixed" {
		t.Errorf("text = %q, want fixed", gotText)
	}
	if gotDone != protocol.StopEndTurn {
		t.Errorf("stopReason = %q, want %q", gotDone, protocol.StopEndTurn)
	}
}

func TestRunTurnStreamingDeltasToolsUsageWithoutDuplication(t *testing.T) {
	fs := newFakeSessions()
	fs.add(&kagent.Session{
		ID: "s1", ContextID: "s1", AgentNamespace: "agents", AgentName: "coder", State: kagent.RuntimeReady,
	})

	toolCallPart := kagent.Part{
		Data:     map[string]any{"id": "tc-1", "name": "command_execution", "args": map[string]any{"command": "go test ./..."}},
		Metadata: map[string]any{kagent.PartTypeKey: kagent.PartToolCall},
	}
	toolRespPart := kagent.Part{
		Data: map[string]any{
			"id":       "tc-1",
			"name":     "command_execution",
			"response": map[string]any{"result": map[string]any{"status": "completed", "exitCode": float64(0), "output": "ok"}},
		},
		Metadata: map[string]any{kagent.PartTypeKey: kagent.PartToolResponse},
	}

	fa := &fakeA2A{
		sendFn: func(_ context.Context, _ kagent.AgentRef, msg kagent.Message) (*kagent.Task, error) {
			return &kagent.Task{ID: "t-stream", ContextID: msg.ContextID, Status: kagent.TaskStatus{State: kagent.StateWorking}}, nil
		},
		subscribeFn: func(_ context.Context, _ kagent.AgentRef, taskID string, onEvent func(kagent.StreamEvent)) (*kagent.Task, error) {
			// Append chunk 1
			onEvent(kagent.StreamEvent{
				ArtifactUpdate: &kagent.ArtifactUpdateEvent{
					TaskID:   taskID,
					Append:   true,
					Artifact: &kagent.Artifact{ArtifactID: "ans", Parts: []kagent.Part{{Text: "Hello "}}},
				},
			})
			// Tool call arrives twice (must dedupe!)
			onEvent(kagent.StreamEvent{
				ArtifactUpdate: &kagent.ArtifactUpdateEvent{
					TaskID:   taskID,
					Artifact: &kagent.Artifact{ArtifactID: "tool-1", Parts: []kagent.Part{toolCallPart}},
				},
			})
			onEvent(kagent.StreamEvent{
				ArtifactUpdate: &kagent.ArtifactUpdateEvent{
					TaskID:   taskID,
					Artifact: &kagent.Artifact{ArtifactID: "tool-1", Parts: []kagent.Part{toolCallPart, toolRespPart}},
				},
			})
			// Non-append cumulative snapshot extending text
			onEvent(kagent.StreamEvent{
				ArtifactUpdate: &kagent.ArtifactUpdateEvent{
					TaskID:   taskID,
					Append:   false,
					Artifact: &kagent.Artifact{ArtifactID: "ans", Parts: []kagent.Part{{Text: "Hello world"}}},
				},
			})
			// Final settled task repeating full text + tool parts + usage
			final := &kagent.Task{
				ID:     taskID,
				Status: kagent.TaskStatus{State: kagent.StateCompleted},
				Artifacts: []*kagent.Artifact{
					{ArtifactID: "ans", Parts: []kagent.Part{{Text: "Hello world!"}}},
					{ArtifactID: "tool-1", Parts: []kagent.Part{toolCallPart, toolRespPart}},
				},
				History: []*kagent.Message{
					{
						Role: "ROLE_AGENT",
						Metadata: map[string]any{
							kagent.UsageMetadataKey: map[string]any{
								"inputTokens":  float64(120),
								"outputTokens": float64(45),
								"cachedTokens": float64(30),
							},
						},
					},
				},
			}
			return final, nil
		},
	}

	svc := newTestService(t, fs, fa, nil)
	var events []protocol.TurnEvent
	if err := svc.RunTurn(context.Background(), "s1", protocol.TurnRequest{Text: "hi"}, func(ev protocol.TurnEvent) error {
		events = append(events, ev)
		return nil
	}); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}

	var textChunks []string
	var toolCalls, toolResults int
	var usage *protocol.TurnEvent
	var done *protocol.TurnEvent
	for i := range events {
		ev := events[i]
		switch ev.Type {
		case protocol.EventText:
			textChunks = append(textChunks, ev.Text)
		case protocol.EventToolCall:
			toolCalls++
			if ev.ToolCallID != "tc-1" || ev.ToolName != "command_execution" || ev.ToolStatus != protocol.ToolStatusInProgress {
				t.Errorf("unexpected tool_call event: %+v", ev)
			}
		case protocol.EventToolResult:
			toolResults++
			if ev.ToolCallID != "tc-1" || ev.ToolStatus != protocol.ToolStatusCompleted {
				t.Errorf("unexpected tool_result event: %+v", ev)
			}
		case protocol.EventUsage:
			cp := ev
			usage = &cp
		case protocol.EventDone:
			cp := ev
			done = &cp
		}
	}

	if got := strings.Join(textChunks, ""); got != "Hello world!" {
		t.Errorf("joined text chunks = %q (chunks=%q), want %q", got, textChunks, "Hello world!")
	}
	if len(textChunks) != 3 || textChunks[0] != "Hello " || textChunks[1] != "world" || textChunks[2] != "!" {
		t.Errorf("textChunks = %q, want [\"Hello \" \"world\" \"!\"]", textChunks)
	}
	if toolCalls != 1 || toolResults != 1 {
		t.Errorf("toolCalls=%d toolResults=%d, want 1 and 1", toolCalls, toolResults)
	}
	if usage == nil || usage.InputTokens != 120 || usage.OutputTokens != 45 || usage.CachedTokens != 30 {
		t.Errorf("usage = %+v, want in=120 out=45 cached=30", usage)
	}
	if done == nil || done.StopReason != protocol.StopEndTurn || done.TaskState != kagent.StateCompleted {
		t.Errorf("done = %+v, want end_turn/COMPLETED", done)
	}
}

func TestRunTurnStreamIdleFallbackToPolling(t *testing.T) {
	fs := newFakeSessions()
	fs.add(&kagent.Session{
		ID: "s1", ContextID: "s1", AgentNamespace: "agents", AgentName: "coder", State: kagent.RuntimeReady,
	})

	pollCount := 0
	fa := &fakeA2A{
		sendFn: func(_ context.Context, _ kagent.AgentRef, msg kagent.Message) (*kagent.Task, error) {
			return &kagent.Task{ID: "t-idle", ContextID: msg.ContextID, Status: kagent.TaskStatus{State: kagent.StateWorking}}, nil
		},
		subscribeFn: func(_ context.Context, _ kagent.AgentRef, taskID string, onEvent func(kagent.StreamEvent)) (*kagent.Task, error) {
			onEvent(kagent.StreamEvent{
				ArtifactUpdate: &kagent.ArtifactUpdateEvent{
					TaskID:   taskID,
					Append:   true,
					Artifact: &kagent.Artifact{ArtifactID: "a1", Parts: []kagent.Part{{Text: "part1-"}}},
				},
			})
			return nil, kagent.ErrStreamIdle
		},
		getTaskFn: func(_ context.Context, _ kagent.AgentRef, taskID string) (*kagent.Task, error) {
			pollCount++
			if pollCount == 1 {
				return &kagent.Task{
					ID:        taskID,
					Status:    kagent.TaskStatus{State: kagent.StateWorking},
					Artifacts: []*kagent.Artifact{{ArtifactID: "a1", Parts: []kagent.Part{{Text: "part1-part2-"}}}},
				}, nil
			}
			return &kagent.Task{
				ID:        taskID,
				Status:    kagent.TaskStatus{State: kagent.StateFailed, Message: &kagent.Message{Parts: []kagent.Part{{Text: "rate limit"}}}},
				Artifacts: []*kagent.Artifact{{ArtifactID: "a1", Parts: []kagent.Part{{Text: "part1-part2-part3"}}}},
			}, nil
		},
	}

	svc := newTestService(t, fs, fa, nil)
	var text string
	var done protocol.TurnEvent
	if err := svc.RunTurn(context.Background(), "s1", protocol.TurnRequest{Text: "go"}, func(ev protocol.TurnEvent) error {
		switch ev.Type {
		case protocol.EventText:
			text += ev.Text
		case protocol.EventDone:
			done = ev
		}
		return nil
	}); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}

	if pollCount != 2 {
		t.Errorf("pollCount = %d, want 2", pollCount)
	}
	if text != "part1-part2-part3" {
		t.Errorf("text = %q, want part1-part2-part3", text)
	}
	if done.StopReason != "error" || done.TaskState != kagent.StateFailed || done.Error != "rate limit" {
		t.Errorf("done = %+v, want error/FAILED/rate limit", done)
	}
}

func TestCancelSuspendRevertDeleteActions(t *testing.T) {
	fs := newFakeSessions()
	fs.add(&kagent.Session{
		ID: "s1", ContextID: "s1", AgentNamespace: "agents", AgentName: "coder", State: kagent.RuntimeReady,
	})

	started := make(chan struct{})
	release := make(chan struct{})
	fa := &fakeA2A{
		sendFn: func(_ context.Context, _ kagent.AgentRef, msg kagent.Message) (*kagent.Task, error) {
			return &kagent.Task{ID: "t-active", ContextID: msg.ContextID, Status: kagent.TaskStatus{State: kagent.StateWorking}}, nil
		},
		subscribeFn: func(_ context.Context, _ kagent.AgentRef, taskID string, _ func(kagent.StreamEvent)) (*kagent.Task, error) {
			close(started)
			<-release
			return &kagent.Task{ID: taskID, Status: kagent.TaskStatus{State: kagent.StateCanceled}}, nil
		},
	}
	fate := &fakeAte{}
	svc := newTestService(t, fs, fa, fate)

	// Start an in-flight turn so active task lookup is tested.
	turnDone := make(chan error, 1)
	var stopReason string
	go func() {
		turnDone <- svc.RunTurn(context.Background(), "s1", protocol.TurnRequest{Text: "long"}, func(ev protocol.TurnEvent) error {
			if ev.Type == protocol.EventDone {
				stopReason = ev.StopReason
			}
			return nil
		})
	}()

	<-started
	cancelResp, err := svc.CancelTurn(context.Background(), "s1", "")
	if err != nil {
		t.Fatalf("CancelTurn: %v", err)
	}
	if cancelResp.SessionID != "s1" || len(fa.cancelCalls) != 1 || fa.cancelCalls[0] != "t-active" {
		t.Fatalf("unexpected cancel result: resp=%+v calls=%v", cancelResp, fa.cancelCalls)
	}
	close(release)
	if err := <-turnDone; err != nil {
		t.Fatalf("RunTurn after cancel: %v", err)
	}
	if stopReason != protocol.StopCancelled {
		t.Errorf("stopReason = %q, want %q", stopReason, protocol.StopCancelled)
	}

	// Cancel with no active turn returns ErrNoActiveTurn.
	if _, err := svc.CancelTurn(context.Background(), "s1", ""); !errors.Is(err, ErrNoActiveTurn) {
		t.Errorf("CancelTurn when idle err = %v, want ErrNoActiveTurn", err)
	}

	// SuspendThread
	suspResp, err := svc.SuspendThread(context.Background(), "s1", protocol.SuspendSync)
	if err != nil {
		t.Fatalf("SuspendThread: %v", err)
	}
	if suspResp.Actor == nil || suspResp.Actor.Name != "session-s1" {
		t.Errorf("unexpected suspend actor: %+v", suspResp.Actor)
	}
	if len(fate.suspendCalls) != 1 || fate.suspendCalls[0] != (suspendCall{atespace: "agents", name: "session-s1", mode: "sync"}) {
		t.Errorf("unexpected suspendCalls: %+v", fate.suspendCalls)
	}

	// RevertThread
	revResp, err := svc.RevertThread(context.Background(), "s1")
	if err != nil {
		t.Fatalf("RevertThread: %v", err)
	}
	if revResp.Actor == nil || !revResp.Actor.Available {
		t.Errorf("expected refreshed actor on revert: %+v", revResp.Actor)
	}

	// DeleteThread (normal & force)
	delResp, err := svc.DeleteThread(context.Background(), "s1", false)
	if err != nil || !delResp.Deleted || len(fs.deleteCalls) != 1 {
		t.Fatalf("DeleteThread(false) resp=%+v err=%v calls=%v", delResp, err, fs.deleteCalls)
	}
	delForceResp, err := svc.DeleteThread(context.Background(), "s1", true)
	if err != nil || !delForceResp.Deleted || len(fs.forceCalls) != 1 {
		t.Fatalf("DeleteThread(true) resp=%+v err=%v calls=%v", delForceResp, err, fs.forceCalls)
	}
}

func TestHTTPAndSSERoundTrip(t *testing.T) {
	origKeepalive := sseKeepaliveInterval
	sseKeepaliveInterval = 15 * time.Millisecond
	t.Cleanup(func() { sseKeepaliveInterval = origKeepalive })

	fs := newFakeSessions()
	fa := &fakeA2A{
		sendFn: func(_ context.Context, _ kagent.AgentRef, msg kagent.Message) (*kagent.Task, error) {
			return &kagent.Task{ID: "t-http", ContextID: msg.ContextID, Status: kagent.TaskStatus{State: kagent.StateWorking}}, nil
		},
		subscribeFn: func(_ context.Context, _ kagent.AgentRef, taskID string, onEvent func(kagent.StreamEvent)) (*kagent.Task, error) {
			time.Sleep(35 * time.Millisecond) // allow at least one SSE keepalive comment
			onEvent(kagent.StreamEvent{
				ArtifactUpdate: &kagent.ArtifactUpdateEvent{
					TaskID:   taskID,
					Append:   true,
					Artifact: &kagent.Artifact{ArtifactID: "a1", Parts: []kagent.Part{{Text: "streamed reply"}}},
				},
			})
			return &kagent.Task{
				ID:        taskID,
				Status:    kagent.TaskStatus{State: kagent.StateCompleted},
				Artifacts: []*kagent.Artifact{{ArtifactID: "a1", Parts: []kagent.Part{{Text: "streamed reply"}}}},
			}, nil
		},
	}
	fate := &fakeAte{}
	svc := newTestService(t, fs, fa, fate)

	srv := httptest.NewServer(Handler(svc))
	defer srv.Close()

	// HealthHandler check: serves /healthz and /readyz, rejects /v1/agents
	healthSrv := httptest.NewServer(HealthHandler())
	defer healthSrv.Close()
	if resp, err := http.Get(healthSrv.URL + "/healthz"); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("HealthHandler /healthz err=%v resp=%v", err, resp)
	}
	if resp, err := http.Get(healthSrv.URL + "/v1/agents"); err != nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("HealthHandler /v1/agents want 404, got err=%v resp=%v", err, resp)
	}

	// GET /v1/agents
	resp, err := http.Get(srv.URL + "/v1/agents")
	if err != nil {
		t.Fatalf("GET /v1/agents: %v", err)
	}
	var agentsResp protocol.AgentsResponse
	if err := json.NewDecoder(resp.Body).Decode(&agentsResp); err != nil {
		t.Fatalf("decode agents: %v", err)
	}
	resp.Body.Close()
	if agentsResp.DefaultAgentID != "agents/coder" || len(agentsResp.Agents) != 2 {
		t.Fatalf("unexpected agentsResp: %+v", agentsResp)
	}

	// POST /v1/threads (unallowed agent -> 403)
	resp, err = http.Post(srv.URL+"/v1/threads", "application/json", strings.NewReader(`{"agentId":"evil/agent"}`))
	if err != nil {
		t.Fatalf("POST /v1/threads unallowed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("unallowed agent status = %d, want 403", resp.StatusCode)
	}

	// POST /v1/threads (oversized control body > 64 KiB -> 413)
	bigBody := `{"title":"` + strings.Repeat("a", maxControlBodyBytes+100) + `"}`
	resp, err = http.Post(srv.URL+"/v1/threads", "application/json", strings.NewReader(bigBody))
	if err != nil {
		t.Fatalf("POST /v1/threads oversized: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized status = %d, want 413", resp.StatusCode)
	}

	// POST /v1/threads (valid)
	resp, err = http.Post(srv.URL+"/v1/threads", "application/json", strings.NewReader(`{"agentId":"agents/coder","title":"E2E"}`))
	if err != nil {
		t.Fatalf("POST /v1/threads: %v", err)
	}
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /v1/threads status = %d, want 201", resp.StatusCode)
	}
	var created protocol.ThreadDetail
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatalf("decode created: %v", err)
	}
	resp.Body.Close()

	// POST /v1/threads/{id}/turns (SSE round-trip)
	turnBody, _ := json.Marshal(protocol.TurnRequest{Text: "hello via sse"})
	resp, err = http.Post(srv.URL+"/v1/threads/"+created.SessionID+"/turns", "application/json", bytes.NewReader(turnBody))
	if err != nil {
		t.Fatalf("POST turns: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST turns status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}

	var sseEvents []protocol.TurnEvent
	sawKeepalive := false
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if line == ": keepalive" {
			sawKeepalive = true
			continue
		}
		if strings.HasPrefix(line, "data: ") {
			var ev protocol.TurnEvent
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev); err != nil {
				t.Fatalf("unmarshal SSE event %q: %v", line, err)
			}
			sseEvents = append(sseEvents, ev)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan SSE: %v", err)
	}
	if !sawKeepalive {
		t.Errorf("expected at least one SSE keepalive comment")
	}
	if len(sseEvents) != 3 || sseEvents[0].Type != protocol.EventStarted || sseEvents[1].Type != protocol.EventText || sseEvents[1].Text != "streamed reply" || sseEvents[2].Type != protocol.EventDone {
		t.Fatalf("unexpected SSE events: %+v", sseEvents)
	}

	// POST /v1/threads/{id}/suspend
	resp, err = http.Post(srv.URL+"/v1/threads/"+created.SessionID+"/suspend", "application/json", strings.NewReader(`{"mode":"async"}`))
	if err != nil {
		t.Fatalf("POST suspend: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST suspend status = %d, want 200", resp.StatusCode)
	}

	// DELETE /v1/threads/{id}?force=true
	req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/v1/threads/"+created.SessionID+"?force=true", nil)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("DELETE thread: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE thread status = %d, want 200", resp.StatusCode)
	}
	if len(fs.forceCalls) != 1 {
		t.Fatalf("expected ForceDeleteSession to be called once, got %v", fs.forceCalls)
	}
}

func TestTurnTrackerToolOnlyNonAppendUTF8AndUnnamedToolCalls(t *testing.T) {
	fs := newFakeSessions()
	fs.add(&kagent.Session{
		ID: "s1", ContextID: "s1", AgentNamespace: "agents", AgentName: "coder", State: kagent.RuntimeReady,
	})

	unnamedCall0 := kagent.Part{
		Data:     map[string]any{"name": "search", "args": map[string]any{"q": "a"}},
		Metadata: map[string]any{kagent.PartTypeKey: kagent.PartToolCall},
	}
	unnamedCall1 := kagent.Part{
		Data:     map[string]any{"name": "search", "args": map[string]any{"q": "b"}},
		Metadata: map[string]any{kagent.PartTypeKey: kagent.PartToolCall},
	}
	unnamedResp0 := kagent.Part{
		Data:     map[string]any{"name": "search", "response": map[string]any{"result": map[string]any{"status": "completed"}}},
		Metadata: map[string]any{kagent.PartTypeKey: kagent.PartToolResponse},
	}
	unnamedResp1 := kagent.Part{
		Data:     map[string]any{"name": "search", "response": map[string]any{"result": map[string]any{"status": "completed"}}},
		Metadata: map[string]any{kagent.PartTypeKey: kagent.PartToolResponse},
	}

	fa := &fakeA2A{
		sendFn: func(_ context.Context, _ kagent.AgentRef, msg kagent.Message) (*kagent.Task, error) {
			return &kagent.Task{ID: "t-utf8", ContextID: msg.ContextID, Status: kagent.TaskStatus{State: kagent.StateWorking}}, nil
		},
		subscribeFn: func(_ context.Context, _ kagent.AgentRef, taskID string, onEvent func(kagent.StreamEvent)) (*kagent.Task, error) {
			// Initial multi-byte UTF-8 text chunk.
			onEvent(kagent.StreamEvent{
				ArtifactUpdate: &kagent.ArtifactUpdateEvent{
					TaskID:   taskID,
					Append:   true,
					Artifact: &kagent.Artifact{ArtifactID: "ans", Parts: []kagent.Part{{Text: "café — "}}},
				},
			})
			// Non-append tool-only update on the SAME artifact ID must NOT wipe emittedText.
			onEvent(kagent.StreamEvent{
				ArtifactUpdate: &kagent.ArtifactUpdateEvent{
					TaskID:   taskID,
					Append:   false,
					Artifact: &kagent.Artifact{ArtifactID: "ans", Parts: []kagent.Part{unnamedCall0, unnamedCall1}},
				},
			})
			// Subsequent cumulative text snapshot must emit only the new suffix.
			onEvent(kagent.StreamEvent{
				ArtifactUpdate: &kagent.ArtifactUpdateEvent{
					TaskID:   taskID,
					Append:   false,
					Artifact: &kagent.Artifact{ArtifactID: "ans", Parts: []kagent.Part{{Text: "café — done ✓"}, unnamedResp0, unnamedResp1}},
				},
			})
			return &kagent.Task{
				ID:     taskID,
				Status: kagent.TaskStatus{State: kagent.StateCompleted},
				Artifacts: []*kagent.Artifact{
					{ArtifactID: "ans", Parts: []kagent.Part{{Text: "café — done ✓"}, unnamedCall0, unnamedCall1, unnamedResp0, unnamedResp1}},
				},
			}, nil
		},
	}

	svc := newTestService(t, fs, fa, nil)
	var textChunks []string
	var callIDs, resultIDs []string
	if err := svc.RunTurn(context.Background(), "s1", protocol.TurnRequest{Text: "go"}, func(ev protocol.TurnEvent) error {
		switch ev.Type {
		case protocol.EventText:
			textChunks = append(textChunks, ev.Text)
		case protocol.EventToolCall:
			callIDs = append(callIDs, ev.ToolCallID)
		case protocol.EventToolResult:
			resultIDs = append(resultIDs, ev.ToolCallID)
		}
		return nil
	}); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}

	if got := strings.Join(textChunks, ""); got != "café — done ✓" {
		t.Fatalf("joined text = %q (chunks=%q), want %q", got, textChunks, "café — done ✓")
	}
	if len(callIDs) != 2 || callIDs[0] == callIDs[1] {
		t.Fatalf("expected 2 distinct unnamed tool call IDs, got %v", callIDs)
	}
	if len(resultIDs) != 2 || resultIDs[0] == resultIDs[1] {
		t.Fatalf("expected 2 distinct unnamed tool result IDs, got %v", resultIDs)
	}
}

func TestCancelTurnRejectsCrossSessionTaskOwnership(t *testing.T) {
	fs := newFakeSessions()
	fs.add(&kagent.Session{ID: "s1", ContextID: "ctx-1", AgentNamespace: "agents", AgentName: "coder", State: kagent.RuntimeReady})
	fs.add(&kagent.Session{ID: "s2", ContextID: "ctx-2", AgentNamespace: "agents", AgentName: "coder", State: kagent.RuntimeReady})

	fa := &fakeA2A{
		getTaskFn: func(_ context.Context, _ kagent.AgentRef, taskID string) (*kagent.Task, error) {
			if taskID == "task-of-s2" {
				return &kagent.Task{ID: taskID, ContextID: "ctx-2", Status: kagent.TaskStatus{State: kagent.StateWorking}}, nil
			}
			if taskID == "task-of-s1" {
				return &kagent.Task{ID: taskID, ContextID: "ctx-1", Status: kagent.TaskStatus{State: kagent.StateWorking}}, nil
			}
			return nil, kagent.ErrTaskNotFound
		},
	}

	svc := newTestService(t, fs, fa, nil)

	// Canceling s2's task via s1 must be rejected with ErrNotFound and must not call CancelTask.
	if _, err := svc.CancelTurn(context.Background(), "s1", "task-of-s2"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("CancelTurn cross-session err = %v, want ErrNotFound", err)
	}
	if len(fa.cancelCalls) != 0 {
		t.Fatalf("expected 0 CancelTask calls on cross-session task, got %v", fa.cancelCalls)
	}

	// Canceling s1's own explicit task succeeds.
	if _, err := svc.CancelTurn(context.Background(), "s1", "task-of-s1"); err != nil {
		t.Fatalf("CancelTurn own task err = %v, want nil", err)
	}
	if len(fa.cancelCalls) != 1 || fa.cancelCalls[0] != "task-of-s1" {
		t.Fatalf("expected CancelTask([task-of-s1]), got %v", fa.cancelCalls)
	}
}

func TestRunTurnNotAcceptedFailsPromptlyAndDisconnectCancelsRemoteTask(t *testing.T) {
	t.Run("ErrNotAccepted on ready session returns ErrConflict quickly", func(t *testing.T) {
		fs := newFakeSessions()
		fs.add(&kagent.Session{ID: "s1", ContextID: "s1", AgentNamespace: "agents", AgentName: "coder", State: kagent.RuntimeReady})

		attempts := 0
		fa := &fakeA2A{
			sendFn: func(_ context.Context, _ kagent.AgentRef, _ kagent.Message) (*kagent.Task, error) {
				attempts++
				return nil, fmt.Errorf("%w: concurrent turn busy", kagent.ErrNotAccepted)
			},
		}
		svc := newTestService(t, fs, fa, nil)
		svc.SendRetryBudget = 10 * time.Second // large budget to prove we fail fast

		err := svc.RunTurn(context.Background(), "s1", protocol.TurnRequest{Text: "hi"}, func(protocol.TurnEvent) error { return nil })
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("RunTurn err = %v, want ErrConflict", err)
		}
		if attempts > 3 {
			t.Fatalf("expected prompt ErrConflict in <=3 attempts, got %d", attempts)
		}
	})

	t.Run("Client disconnect propagates CancelTask with detached context", func(t *testing.T) {
		fs := newFakeSessions()
		fs.add(&kagent.Session{ID: "s1", ContextID: "s1", AgentNamespace: "agents", AgentName: "coder", State: kagent.RuntimeReady})

		subStarted := make(chan struct{})
		cancelSawLiveCtx := false
		fa := &fakeA2A{
			sendFn: func(_ context.Context, _ kagent.AgentRef, msg kagent.Message) (*kagent.Task, error) {
				return &kagent.Task{ID: "task-disconnect", ContextID: msg.ContextID, Status: kagent.TaskStatus{State: kagent.StateWorking}}, nil
			},
			subscribeFn: func(ctx context.Context, _ kagent.AgentRef, _ string, _ func(kagent.StreamEvent)) (*kagent.Task, error) {
				close(subStarted)
				<-ctx.Done()
				return nil, ctx.Err()
			},
			cancelTaskFn: func(ctx context.Context, _ kagent.AgentRef, taskID string) (*kagent.Task, error) {
				cancelSawLiveCtx = ctx.Err() == nil
				return &kagent.Task{ID: taskID, Status: kagent.TaskStatus{State: kagent.StateCanceled}}, nil
			},
		}

		svc := newTestService(t, fs, fa, nil)
		ctx, cancel := context.WithCancel(context.Background())
		doneCh := make(chan error, 1)
		go func() {
			doneCh <- svc.RunTurn(ctx, "s1", protocol.TurnRequest{Text: "stream"}, func(protocol.TurnEvent) error { return nil })
		}()

		<-subStarted
		cancel()
		err := <-doneCh
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("RunTurn err = %v, want context.Canceled", err)
		}
		if len(fa.cancelCalls) != 1 || fa.cancelCalls[0] != "task-disconnect" {
			t.Fatalf("expected remote CancelTask for task-disconnect, got %v", fa.cancelCalls)
		}
		if !cancelSawLiveCtx {
			t.Errorf("expected CancelTask to receive a non-cancelled detached context")
		}
	})
}

func TestHTTPHandlerSanitizesInternalErrors(t *testing.T) {
	fs := newFakeSessions()
	fs.getErr = errors.New("dial tcp upstream-secret-detail: connection refused")
	svc := newTestService(t, fs, &fakeA2A{}, nil)

	srv := httptest.NewServer(Handler(svc))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/v1/threads/s1")
	if err != nil {
		t.Fatalf("GET /v1/threads/s1: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(body), "upstream-secret-detail") {
		t.Fatalf("HTTP error response leaked internal error: %s", string(body))
	}
	if !strings.Contains(string(body), "internal bridge error") {
		t.Fatalf("expected sanitized error message, got: %s", string(body))
	}
}

func TestActorsViewerAndControl(t *testing.T) {
	fs := newFakeSessions()
	fs.sessions["s-owned"] = &kagent.Session{
		ID:             "s-owned",
		ContextID:      "s-owned",
		AgentNamespace: "factory-r-homelab",
		AgentName:      "coder",
		State:          kagent.RuntimeReady,
	}
	fate := &fakeAte{
		actorsByAtespace: map[string][]protocol.ActorInfo{
			"factory-r-homelab": {
				{Atespace: "factory-r-homelab", Name: "session-s-owned", State: "RUNNING", AssignedNode: "w1", SnapshotCount: 2, Available: true},
				{Atespace: "factory-r-homelab", Name: "session-factory-pr99", State: "CRASHED", CrashMessage: "exit 137", SnapshotCount: 1, Available: true},
			},
			"factory-extra": {
				{Atespace: "factory-extra", Name: "session-extra-1", State: "SUSPENDED", SnapshotCount: 4, Available: true},
			},
		},
	}

	cfg := Config{
		DefaultAgentID:   "factory-r-homelab/coder",
		MonitorAtespaces: []string{"factory-extra"},
		Agents: []protocol.AgentDescriptor{
			{
				ID:        "factory-r-homelab/coder",
				Namespace: "factory-r-homelab",
				Name:      "coder",
				Atespace:  "factory-r-homelab",
			},
		},
	}
	svc, err := NewService(cfg, fs, &fakeA2A{}, fate, nil)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	srv := httptest.NewServer(Handler(svc))
	defer srv.Close()

	// 1. GET /v1/actors aggregates allowlisted + monitorAtespaces, sorted CRASHED > RUNNING > SUSPENDED.
	resp, err := http.Get(srv.URL + "/v1/actors")
	if err != nil {
		t.Fatalf("GET /v1/actors: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/actors status = %d, want 200", resp.StatusCode)
	}
	var list protocol.ActorsResponse
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		t.Fatalf("decode actors: %v", err)
	}
	if len(list.Actors) != 3 {
		t.Fatalf("len(actors) = %d, want 3: %+v", len(list.Actors), list.Actors)
	}
	if list.Actors[0].Name != "session-factory-pr99" || list.Actors[0].State != "CRASHED" || list.Actors[0].OwnedByBridge {
		t.Errorf("actors[0] = %+v, want crashed factory actor first", list.Actors[0])
	}
	if list.Actors[1].Name != "session-s-owned" || !list.Actors[1].OwnedByBridge || list.Actors[1].SessionID != "s-owned" {
		t.Errorf("actors[1] = %+v, want owned running actor second", list.Actors[1])
	}
	if list.Actors[2].Name != "session-extra-1" || list.Actors[2].Atespace != "factory-extra" {
		t.Errorf("actors[2] = %+v, want monitored suspended actor third", list.Actors[2])
	}

	// 2. Non-allowlisted atespace returns 403.
	resp403, err := http.Get(srv.URL + "/v1/actors?atespace=kube-system")
	if err != nil {
		t.Fatalf("GET disallowed atespace: %v", err)
	}
	resp403.Body.Close()
	if resp403.StatusCode != http.StatusForbidden {
		t.Fatalf("disallowed atespace status = %d, want 403", resp403.StatusCode)
	}

	// 3. GET /v1/actors/{atespace}/{name} returns actor + egress policy.
	detailResp, err := http.Get(srv.URL + "/v1/actors/factory-r-homelab/session-s-owned")
	if err != nil {
		t.Fatalf("GET actor detail: %v", err)
	}
	defer detailResp.Body.Close()
	if detailResp.StatusCode != http.StatusOK {
		t.Fatalf("actor detail status = %d, want 200", detailResp.StatusCode)
	}
	var detail protocol.ActorDetailResponse
	if err := json.NewDecoder(detailResp.Body).Decode(&detail); err != nil {
		t.Fatalf("decode detail: %v", err)
	}
	if !detail.OwnedByBridge || detail.EgressPolicy == nil || !detail.EgressPolicy.Available {
		t.Fatalf("unexpected actor detail: %+v", detail)
	}

	// 4. POST suspend and revert on an allowlisted actor.
	suspResp, err := http.Post(srv.URL+"/v1/actors/factory-r-homelab/session-factory-pr99/suspend", "application/json", strings.NewReader(`{"mode":"sync"}`))
	if err != nil {
		t.Fatalf("POST suspend actor: %v", err)
	}
	suspResp.Body.Close()
	if suspResp.StatusCode != http.StatusOK {
		t.Fatalf("suspend actor status = %d, want 200", suspResp.StatusCode)
	}
	revResp, err := http.Post(srv.URL+"/v1/actors/factory-r-homelab/session-factory-pr99/revert", "application/json", nil)
	if err != nil {
		t.Fatalf("POST revert actor: %v", err)
	}
	revResp.Body.Close()
	if revResp.StatusCode != http.StatusOK {
		t.Fatalf("revert actor status = %d, want 200", revResp.StatusCode)
	}
	if len(fate.suspendCalls) != 1 || fate.suspendCalls[0].mode != "sync" {
		t.Fatalf("suspendCalls = %+v, want 1 sync call", fate.suspendCalls)
	}
	if len(fate.revertCalls) != 1 || fate.revertCalls[0] != "factory-r-homelab/session-factory-pr99" {
		t.Fatalf("revertCalls = %+v", fate.revertCalls)
	}
}

func TestAuthMiddleware(t *testing.T) {
	svc := newTestService(t, newFakeSessions(), &fakeA2A{}, &fakeAte{})

	t.Run("bearer_file", func(t *testing.T) {
		tokPath := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(tokPath, []byte("secret-token-123\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		auth, err := NewAuthenticator(AuthConfig{Mode: "bearer", TokenFile: tokPath})
		if err != nil {
			t.Fatalf("NewAuthenticator: %v", err)
		}
		srv := httptest.NewServer(HandlerWithAuth(svc, auth))
		defer srv.Close()

		// Healthz bypasses auth.
		hz, err := http.Get(srv.URL + "/healthz")
		if err != nil {
			t.Fatal(err)
		}
		hz.Body.Close()
		if hz.StatusCode != http.StatusOK {
			t.Fatalf("/healthz status = %d, want 200", hz.StatusCode)
		}

		// Missing token -> 401.
		unauth, err := http.Get(srv.URL + "/v1/agents")
		if err != nil {
			t.Fatal(err)
		}
		unauth.Body.Close()
		if unauth.StatusCode != http.StatusUnauthorized {
			t.Fatalf("unauthenticated /v1/agents status = %d, want 401", unauth.StatusCode)
		}

		// Valid bearer token -> 200.
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/agents", nil)
		req.Header.Set("Authorization", "Bearer secret-token-123")
		okResp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		okResp.Body.Close()
		if okResp.StatusCode != http.StatusOK {
			t.Fatalf("authenticated /v1/agents status = %d, want 200", okResp.StatusCode)
		}
	})

	t.Run("trusted_header", func(t *testing.T) {
		auth, err := NewAuthenticator(AuthConfig{
			Mode:         "header",
			UserHeader:   "X-Auth-User",
			GroupsHeader: "X-Auth-Groups",
		})
		if err != nil {
			t.Fatalf("NewAuthenticator: %v", err)
		}
		var seenPrincipal Principal
		h := AuthMiddleware(auth, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seenPrincipal, _ = PrincipalFromContext(r.Context())
			w.WriteHeader(http.StatusOK)
		}))
		srv := httptest.NewServer(h)
		defer srv.Close()

		r1, _ := http.Get(srv.URL + "/v1/agents")
		r1.Body.Close()
		if r1.StatusCode != http.StatusUnauthorized {
			t.Fatalf("missing user header status = %d, want 401", r1.StatusCode)
		}

		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/agents", nil)
		req.Header.Set("X-Auth-User", "alice@example.com")
		req.Header.Set("X-Auth-Groups", "platform, sre")
		r2, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r2.Body.Close()
		if r2.StatusCode != http.StatusOK {
			t.Fatalf("header auth status = %d, want 200", r2.StatusCode)
		}
		if seenPrincipal.Subject != "alice@example.com" || len(seenPrincipal.Groups) != 2 {
			t.Fatalf("unexpected principal: %+v", seenPrincipal)
		}
	})
}

func TestDelegatedIdentitySessionEnrichmentSteeringWatchAndDeleteGuardrail(t *testing.T) {
	cfg := Config{
		DefaultAgentID: "factory-r-homelab/homelab-codex",
		Agents: []protocol.AgentDescriptor{
			{
				ID:        "factory-r-homelab/homelab-codex",
				Namespace: "factory-r-homelab",
				Name:      "homelab-codex",
				Atespace:  "factory-r-homelab",
			},
			{
				ID:        "discord-explorer/explorer",
				Namespace: "discord-explorer",
				Name:      "explorer",
				Atespace:  "discord-explorer",
			},
		},
		DelegatedIdentities: []DelegatedIdentity{
			{
				Namespace:      "factory",
				ServiceAccount: "factory-connector",
				AgentIDs:       []string{"factory-r-homelab/homelab-codex"},
			},
		},
	}

	primarySessions := newFakeSessions()
	primaryA2A := newFakeA2A()

	delegSessions := newFakeSessions()
	delegSessions.sessions["fact-sess-1"] = &kagent.Session{
		ID:             "fact-sess-1",
		ContextID:      "fact-sess-1",
		AgentNamespace: "factory-r-homelab",
		AgentName:      "homelab-codex",
		Name:           "Fix bazel cache in PR #9790",
		State:          kagent.RuntimeReady,
		CreatedAt:      time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC),
	}

	delegA2A := newFakeA2A()
	activeState := kagent.StateWorking
	delegA2A.tasks["task-running"] = &kagent.Task{
		ID:        "task-running",
		ContextID: "fact-sess-1",
		Status:    kagent.TaskStatus{State: activeState, Timestamp: "2026-12-09T09:05:00Z"},
		History: []*kagent.Message{
			{Role: "ROLE_USER", Parts: []kagent.Part{{Text: "Fix bazel cache"}}},
		},
		Artifacts: []*kagent.Artifact{
			{ArtifactID: "a0", Parts: []kagent.Part{{Text: "Inspecting WORKSPACE..."}}},
		},
	}
	delegA2A.listTasksFn = func(_ context.Context, _ kagent.AgentRef, contextID, _, _ string) (*kagent.TaskPage, error) {
		if contextID != "fact-sess-1" {
			return &kagent.TaskPage{}, nil
		}
		delegA2A.mu.Lock()
		defer delegA2A.mu.Unlock()
		return &kagent.TaskPage{Tasks: []*kagent.Task{delegA2A.tasks["task-running"]}}, nil
	}
	delegA2A.cancelTaskFn = func(_ context.Context, _ kagent.AgentRef, taskID string) (*kagent.Task, error) {
		delegA2A.mu.Lock()
		defer delegA2A.mu.Unlock()
		if taskID == "task-running" {
			delegA2A.tasks["task-running"].Status.State = kagent.StateCanceled
			return delegA2A.tasks["task-running"], nil
		}
		return &kagent.Task{ID: taskID, Status: kagent.TaskStatus{State: kagent.StateCanceled}}, nil
	}

	ateFake := &fakeAte{
		actorsByAtespace: map[string][]protocol.ActorInfo{
			"factory-r-homelab": {
				{
					Atespace:  "factory-r-homelab",
					Name:      "session-fact-sess-1",
					State:     "RUNNING",
					Available: true,
				},
			},
		},
		actor: &protocol.ActorInfo{
			Atespace:  "factory-r-homelab",
			Name:      "session-fact-sess-1",
			State:     "RUNNING",
			Available: true,
		},
	}

	svc, err := NewService(cfg, primarySessions, primaryA2A, ateFake, nil)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	svc.PollInterval = 5 * time.Millisecond
	svc.SendRetryInitial = 5 * time.Millisecond

	if err := svc.AddDelegatedClient(DelegatedClient{
		Owner:    "factory/factory-connector",
		AgentIDs: []string{"factory-r-homelab/homelab-codex"},
		Sessions: delegSessions,
		A2A:      delegA2A,
	}); err != nil {
		t.Fatalf("AddDelegatedClient: %v", err)
	}

	// 1. ListActors enriches delegated factory session metadata.
	actorsResp, err := svc.ListActors(context.Background(), "")
	if err != nil {
		t.Fatalf("ListActors: %v", err)
	}
	if len(actorsResp.Actors) != 1 {
		t.Fatalf("actors count = %d, want 1", len(actorsResp.Actors))
	}
	a := actorsResp.Actors[0]
	if a.OwnedByBridge || !a.Interactive || a.Owner != "factory/factory-connector" || a.SessionName != "Fix bazel cache in PR #9790" || a.SessionID != "fact-sess-1" {
		t.Fatalf("unexpected enriched actor: %+v", a)
	}

	// 2. GetThread and GetHistory resolve transparently via delegated owner.
	detail, err := svc.GetThread(context.Background(), "fact-sess-1")
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	if !detail.Delegated || detail.Owner != "factory/factory-connector" || detail.ActiveTaskID != "task-running" {
		t.Fatalf("unexpected thread detail: %+v", detail)
	}

	hist, err := svc.GetHistory(context.Background(), "fact-sess-1")
	if err != nil {
		t.Fatalf("GetHistory: %v", err)
	}
	if len(hist.Messages) != 2 || hist.Messages[0].Role != "user" || hist.Messages[1].Text != "Inspecting WORKSPACE..." {
		t.Fatalf("unexpected history: %+v", hist.Messages)
	}

	// 3. WatchThread streams active task and disconnecting NEVER cancels the remote task.
	watchCtx, watchCancel := context.WithCancel(context.Background())
	watchStarted := make(chan struct{})
	delegA2A.subscribeFn = func(ctx context.Context, _ kagent.AgentRef, taskID string, onEvent func(kagent.StreamEvent)) (*kagent.Task, error) {
		if taskID == "task-running" {
			close(watchStarted)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return &kagent.Task{ID: taskID, Status: kagent.TaskStatus{State: kagent.StateCompleted}}, nil
	}
	watchDone := make(chan error, 1)
	go func() {
		watchDone <- svc.WatchThread(watchCtx, "fact-sess-1", func(protocol.TurnEvent) error { return nil })
	}()
	<-watchStarted
	watchCancel()
	<-watchDone
	delegA2A.mu.Lock()
	cancelCountAfterWatch := len(delegA2A.cancelCalls)
	delegA2A.mu.Unlock()
	if cancelCountAfterWatch != 0 {
		t.Fatalf("WatchThread disconnect cancelled remote task! cancelCalls=%d", cancelCountAfterWatch)
	}

	// A fresh watcher rediscovers the running task and receives its terminal event.
	delegA2A.subscribeFn = func(_ context.Context, _ kagent.AgentRef, id string, _ func(kagent.StreamEvent)) (*kagent.Task, error) {
		if id != "task-running" {
			t.Fatalf("resubscribed to %q", id)
		}
		return &kagent.Task{ID: id, Status: kagent.TaskStatus{State: kagent.StateCompleted}}, nil
	}
	var last protocol.TurnEvent
	if err := svc.WatchThread(context.Background(), "fact-sess-1", func(ev protocol.TurnEvent) error {
		last = ev
		return nil
	}); err != nil || last.Type != protocol.EventDone || last.TaskID != "task-running" {
		t.Fatalf("reconnected watch ended with %+v, err=%v", last, err)
	}

	// 4. DeleteThread refuses delegated session unless force=true.
	if _, err := svc.DeleteThread(context.Background(), "fact-sess-1", false); !errors.Is(err, ErrConflict) {
		t.Fatalf("DeleteThread(force=false) err = %v, want ErrConflict", err)
	}

	// 5. RunTurn with InterruptActive cancels active task, emits [steering], and dispatches guidance.
	delegA2A.sendFn = func(_ context.Context, _ kagent.AgentRef, msg kagent.Message) (*kagent.Task, error) {
		return &kagent.Task{
			ID:        "task-steered",
			ContextID: msg.ContextID,
			Status:    kagent.TaskStatus{State: kagent.StateCompleted},
			Artifacts: []*kagent.Artifact{
				{ArtifactID: "a1", Parts: []kagent.Part{{Text: "Understood, pivoting now."}}},
			},
		}, nil
	}
	var events []protocol.TurnEvent
	if err := svc.RunTurn(context.Background(), "fact-sess-1", protocol.TurnRequest{
		Text:            "Focus on the Helm chart instead",
		InterruptActive: true,
	}, func(ev protocol.TurnEvent) error {
		events = append(events, ev)
		return nil
	}); err != nil {
		t.Fatalf("RunTurn(InterruptActive): %v", err)
	}
	sawSteering := false
	sawText := false
	for _, ev := range events {
		if ev.Type == protocol.EventPhase && ev.Phase == "steering" {
			sawSteering = true
		}
		if ev.Type == protocol.EventText && strings.Contains(ev.Text, "pivoting now") {
			sawText = true
		}
	}
	if !sawSteering || !sawText {
		t.Fatalf("expected steering phase and steered reply, got events=%+v", events)
	}
	delegA2A.mu.Lock()
	cancelCalls := append([]string(nil), delegA2A.cancelCalls...)
	delegA2A.mu.Unlock()
	if len(cancelCalls) != 1 || cancelCalls[0] != "task-running" {
		t.Fatalf("cancelCalls = %v, want [task-running]", cancelCalls)
	}

	// 6. HTTP GET /v1/threads/{id}/watch returns 409 conflict when no active task is running.
	srv := httptest.NewServer(Handler(svc))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/v1/threads/fact-sess-1/watch")
	if err != nil {
		t.Fatalf("GET /watch: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("GET /watch idle status = %d, want 409", resp.StatusCode)
	}

	// 7. HTTP GET /v1/threads?includeDelegated=true returns the delegated session.
	resp2, err := http.Get(srv.URL + "/v1/threads?includeDelegated=true")
	if err != nil {
		t.Fatalf("GET /threads?includeDelegated=true: %v", err)
	}
	defer resp2.Body.Close()
	var listResp protocol.ThreadsResponse
	if err := json.NewDecoder(resp2.Body).Decode(&listResp); err != nil {
		t.Fatalf("decode threads: %v", err)
	}
	if len(listResp.Threads) != 1 || listResp.Threads[0].SessionID != "fact-sess-1" || !listResp.Threads[0].Delegated {
		t.Fatalf("unexpected delegated threads response: %+v", listResp.Threads)
	}
}

func TestListThreadsRepeatedSessionAcrossPages(t *testing.T) {
	fs := newFakeSessions()
	fs.listPages["agents/coder"] = map[string]listPage{
		"":     {sessions: []*kagent.Session{{ID: "shared", Name: "first"}}, next: "next"},
		"next": {sessions: []*kagent.Session{{ID: "shared", Name: "second"}, {ID: "unique"}}},
	}
	svc := newTestService(t, fs, newFakeA2A(), nil)
	list, err := svc.ListThreadsWithOptions(context.Background(), "agents/coder", false)
	if err != nil || len(list.Threads) != 2 {
		t.Fatalf("list = %+v, err = %v", list, err)
	}
	if list.Threads[0].SessionID != "unique" || list.Threads[1].SessionID != "shared" || list.Threads[1].Name != "first" {
		t.Fatalf("unexpected merged pages: %+v", list.Threads)
	}
}

func TestGetThreadActorErrorPreservesPolicy(t *testing.T) {
	fs := newFakeSessions()
	fs.add(&kagent.Session{ID: "one", AgentNamespace: "agents", AgentName: "coder"})
	svc := newTestService(t, fs, newFakeA2A(), &fakeAte{actorErr: errors.New("actor unavailable")})
	detail, err := svc.GetThread(context.Background(), "one")
	if err != nil || detail.Actor == nil || detail.Actor.Available || detail.Actor.Error != "actor unavailable" {
		t.Fatalf("actor = %+v, err = %v", detail.Actor, err)
	}
	if detail.EgressPolicy == nil || !detail.EgressPolicy.Available || detail.EgressPolicy.Name != "coder-egress" {
		t.Fatalf("egress = %+v", detail.EgressPolicy)
	}
}
