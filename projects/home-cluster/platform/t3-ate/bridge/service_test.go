package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/ate"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

type fakeArtifacts struct {
	reserved  []ReserveGrantRequest
	activated []string
	revoked   []string
	events    []protocol.TurnEvent
	streamFn  func(ctx context.Context, turnID string, onEvent func(protocol.TurnEvent) error) error
	respondFn func(turnID, callID string, resp protocol.MCPCallResponse) error
	reserveFn func(ReserveGrantRequest) error

	mu      sync.Mutex
	turns   map[string]*TurnStatus // by <atespace>/<actor>
	files   map[string]string      // inputs and blobs, by <turn>/<name>
	readErr error                  // of ListGrants
}

func (f *fakeArtifacts) ReserveGrant(_ context.Context, req ReserveGrantRequest) (*GrantReceipt, error) {
	if f.reserveFn != nil {
		if err := f.reserveFn(req); err != nil {
			return nil, err
		}
	}
	for _, old := range f.reserved {
		if old.Atespace == req.Atespace && old.ActorName == req.ActorName {
			return nil, fmt.Errorf("%w: factory-artifacts grant_conflict", ErrConflict)
		}
	}
	f.reserved = append(f.reserved, req)
	return &GrantReceipt{
		TurnID:    req.TurnID,
		Atespace:  req.Atespace,
		ActorName: req.ActorName,
		Status:    "reserved",
	}, nil
}

func (f *fakeArtifacts) ActivateGrant(_ context.Context, turnID, actorName, actorUID string) error {
	f.activated = append(f.activated, fmt.Sprintf("%s:%s:%s", turnID, actorName, actorUID))
	return nil
}

func (f *fakeArtifacts) RevokeGrant(_ context.Context, turnID, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revoked = append(f.revoked, turnID)
	for _, turn := range f.turns {
		if turn.Grant.TurnID == turnID && turn.Grant.State == "active" {
			now := time.Now()
			turn.Grant.State, turn.Grant.RevokedAt = "revoked", &now
		}
	}
	return nil
}

func (f *fakeArtifacts) StreamTurn(ctx context.Context, turnID string, _ int64, onEvent func(protocol.TurnEvent) error) error {
	if f.streamFn != nil {
		return f.streamFn(ctx, turnID, onEvent)
	}
	for _, ev := range f.events {
		if err := onEvent(ev); err != nil {
			return err
		}
	}
	return nil
}

func (f *fakeArtifacts) RespondMCP(_ context.Context, turnID, callID string, resp protocol.MCPCallResponse) error {
	if f.respondFn == nil {
		return fmt.Errorf("%w: mcp_call_not_found", ErrNotFound)
	}
	return f.respondFn(turnID, callID, resp)
}

type fakeAte struct {
	actors       map[string][]protocol.ActorInfo
	gone         []string // <atespace>/<name>
	created      []string
	egressRules  [][]protocol.ActorEgressRuleSpec
	resumed      []string
	deleted      []string
	reverted     []string
	suspend      []string
	resumeErrors []error
}

func (f *fakeAte) CreateActor(_ context.Context, atespace, name, _, templateName string) (*protocol.ActorInfo, error) {
	f.created = append(f.created, fmt.Sprintf("%s/%s:%s", atespace, name, templateName))
	return &protocol.ActorInfo{Atespace: atespace, Name: name, UID: "uid-" + name, State: "SUSPENDED", Available: true}, nil
}

func (f *fakeAte) CreateActorEgressPolicy(_ context.Context, _, _ string, rules []protocol.ActorEgressRuleSpec) error {
	f.egressRules = append(f.egressRules, rules)
	return nil
}

func (f *fakeAte) ResumeActor(_ context.Context, atespace, name string) (*protocol.ActorInfo, error) {
	f.resumed = append(f.resumed, atespace+"/"+name)
	if len(f.resumeErrors) > 0 {
		err := f.resumeErrors[0]
		f.resumeErrors = f.resumeErrors[1:]
		if err != nil {
			return nil, err
		}
	}
	return &protocol.ActorInfo{Atespace: atespace, Name: name, UID: "uid-" + name, State: "RUNNING", Available: true}, nil
}

func (f *fakeAte) DeleteActor(_ context.Context, atespace, name, uid string) error {
	f.deleted = append(f.deleted, fmt.Sprintf("%s/%s:%s", atespace, name, uid))
	return nil
}

func (f *fakeAte) GetActor(_ context.Context, atespace, name string) (*protocol.ActorInfo, error) {
	if slices.Contains(f.gone, atespace+"/"+name) {
		return nil, ate.ErrNotFound
	}
	for _, a := range f.actors[atespace] {
		if a.Name == name {
			cp := a
			return &cp, nil
		}
	}
	return &protocol.ActorInfo{Atespace: atespace, Name: name, State: "RUNNING", Available: true}, nil
}

func (f *fakeAte) ListActors(_ context.Context, atespace string) ([]protocol.ActorInfo, error) {
	return append([]protocol.ActorInfo(nil), f.actors[atespace]...), nil
}

func (f *fakeAte) SuspendActor(_ context.Context, atespace, name, mode string) (*protocol.ActorInfo, error) {
	f.suspend = append(f.suspend, fmt.Sprintf("%s/%s:%s", atespace, name, mode))
	return &protocol.ActorInfo{Atespace: atespace, Name: name, State: "SUSPENDED", Available: true}, nil
}

func (f *fakeAte) RevertActor(_ context.Context, atespace, name string) (*protocol.ActorInfo, error) {
	f.reverted = append(f.reverted, atespace+"/"+name)
	return &protocol.ActorInfo{Atespace: atespace, Name: name, State: "READY", Available: true}, nil
}

func (f *fakeAte) GetActorEgressPolicy(_ context.Context, _, _ string) (*protocol.EgressPolicyInfo, error) {
	return &protocol.EgressPolicyInfo{
		Name:      "default",
		Available: true,
		Rules:     []protocol.EgressRuleInfo{{Protocol: "http", Hostnames: []string{"factory-artifacts"}}},
	}, nil
}

type fakeTemporal struct {
	described []string
	steers    []protocol.WorkflowSteerRequest
	decides   []protocol.WorkflowDecideRequest

	groups     map[string]protocol.WorkGroup
	groupsErr  error
	groupReads int
}

func (f *fakeTemporal) FactoryGroups(context.Context) (map[string]protocol.WorkGroup, error) {
	f.groupReads++
	return f.groups, f.groupsErr
}

func (f *fakeTemporal) DescribeWorkflow(_ context.Context, workflowID, runID string) (*protocol.WorkflowStatusResponse, error) {
	f.described = append(f.described, workflowID)
	return &protocol.WorkflowStatusResponse{
		WorkflowID:   workflowID,
		RunID:        runID,
		Namespace:    "factory",
		WorkflowType: "WorkItemWorkflow",
		Status:       "RUNNING",
		TaskQueue:    "author-runner",
		StartTime:    time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC),
	}, nil
}

func (f *fakeTemporal) SteerWorkflow(_ context.Context, req protocol.WorkflowSteerRequest) (*protocol.WorkflowUpdateResponse, error) {
	f.steers = append(f.steers, req)
	return &protocol.WorkflowUpdateResponse{
		WorkflowID:     req.WorkflowID,
		Accepted:       true,
		IdempotencyKey: req.IdempotencyKey,
		Action:         req.Action,
		Message:        "steered",
	}, nil
}

func (f *fakeTemporal) DecideWorkflow(_ context.Context, req protocol.WorkflowDecideRequest) (*protocol.WorkflowUpdateResponse, error) {
	f.decides = append(f.decides, req)
	return &protocol.WorkflowUpdateResponse{
		WorkflowID:     req.WorkflowID,
		Accepted:       true,
		IdempotencyKey: req.IdempotencyKey,
		Action:         req.Decision,
		Message:        "decided",
	}, nil
}

func testConfig() Config {
	return Config{
		DefaultAgentID:    "t3-operator/t3-operator",
		TemporalNamespace: "factory",
		Agents: []protocol.AgentDescriptor{
			{
				ID:            "t3-operator/t3-operator",
				Namespace:     "t3-operator",
				Name:          "t3-operator",
				DisplayName:   "T3 Operator (Systrap)",
				Atespace:      "t3-operator",
				Pool:          "t3-operator",
				ActorTemplate: "t3-operator",
				PoolClass:     protocol.PoolClassSystrap,
				Harness:       "claude",
				Model:         "claude-test",
			},
			{
				ID:            "factory-r-homelab/coder-v2",
				Namespace:     "factory-r-homelab",
				Name:          "coder-v2",
				DisplayName:   "Homelab Coder v2 (KVM)",
				Atespace:      "factory-r-homelab",
				PoolNamespace: "substrate-coder-v2",
				Pool:          "coder-v2",
				ActorTemplate: "coder-v2",
				PoolClass:     protocol.PoolClassKVM,
				Harness:       "codex",
				Model:         "codex-test",
			},
		},
	}
}

func TestConfigAuthorizedRegistryDefaultsAndValidation(t *testing.T) {
	if _, err := ParseConfig([]byte(`{"agents":[]}`)); err == nil {
		t.Fatal("expected error for empty authorized agent registry")
	}
	for name, agent := range map[string]string{
		"poolClass":     `"model":"m","poolClass":"invalid"`,
		"poolNamespace": `"model":"m","poolNamespace":"Not A Namespace"`,
		"model":         `"model":" "`,
	} {
		raw := `{"agents":[{"namespace":"t3-operator","name":"t3-operator",` + agent + `}]}`
		if _, err := ParseConfig([]byte(raw)); err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("ParseConfig(%s) error = %v, want one that names %s", raw, err, name)
		}
	}

	cfg, err := ParseConfig([]byte(`{
		"agents": [
			{"namespace": "discord-explorer", "name": "explorer", "model": " claude-test "}
		]
	}`))
	if err != nil {
		t.Fatalf("ParseConfig failed: %v", err)
	}
	if cfg.DefaultAgentID != "discord-explorer/explorer" {
		t.Errorf("DefaultAgentID = %q", cfg.DefaultAgentID)
	}
	if cfg.Agents[0].PoolClass != protocol.PoolClassSystrap || cfg.Agents[0].Pool != "explorer" || cfg.Agents[0].TemporalNamespace != "factory" ||
		cfg.Agents[0].PoolNamespace != "discord-explorer" || cfg.Agents[0].Model != "claude-test" {
		t.Errorf("unexpected normalized agent: %+v", cfg.Agents[0])
	}
}

func TestServiceDirectATETurnStreamingAndCrashRecovery(t *testing.T) {
	store := NewMemoryThreadStore()
	art := &fakeArtifacts{
		events: []protocol.TurnEvent{
			{Type: protocol.EventText, Text: "Hello from Systrap direct-ATE"},
			{Type: protocol.EventDone, StopReason: protocol.StopEndTurn, TaskState: "COMPLETED"},
		},
	}
	ateCtl := &fakeAte{}
	tempCtl := &fakeTemporal{}

	svc, err := NewService(testConfig(), store, &DirectATETurnRunner{
		Artifacts:          art,
		Ate:                ateCtl,
		ArtifactsActorHost: "factory-artifacts.factory.svc",
		ClusterDomain:      "cluster.test",
		ResumeTimeout:      2 * time.Second,
		ResumeRetryBackoff: 5 * time.Millisecond,
	}, ateCtl, tempCtl, nil)
	if err != nil {
		t.Fatal(err)
	}
	ateCtl.resumeErrors = []error{ErrUnavailable}

	// Reject unauthorized agent.
	if _, err := svc.CreateThread(context.Background(), protocol.CreateThreadRequest{AgentID: "untrusted/agent"}); !errors.Is(err, ErrAgentNotAllowed) {
		t.Fatalf("expected ErrAgentNotAllowed, got %v", err)
	}

	// Default agent resolves to t3-operator/t3-operator (Systrap).
	detail, err := svc.CreateThread(context.Background(), protocol.CreateThreadRequest{RequestID: "req-1", Title: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if detail.AgentID != "t3-operator/t3-operator" {
		t.Fatalf("default AgentID = %q", detail.AgentID)
	}

	// Simulate crashed thread and confirm RunTurn auto-reverts before streaming.
	if _, err := store.MarkCrashed(context.Background(), detail.SessionID, "oom", "killed"); err != nil {
		t.Fatal(err)
	}

	var got []protocol.TurnEvent
	err = svc.RunTurn(context.Background(), detail.SessionID, protocol.TurnRequest{
		MessageID: "msg-1",
		Text:      "check status",
	}, func(ev protocol.TurnEvent) error {
		got = append(got, ev)
		return nil
	})
	if err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}
	if len(ateCtl.reverted) != 1 {
		t.Fatalf("expected crashed actor revert, got %v", ateCtl.reverted)
	}
	if len(art.reserved) != 1 || art.reserved[0].PoolName != "t3-operator" {
		t.Fatalf("unexpected reserved grants: %+v", art.reserved)
	}
	if len(art.activated) != 1 {
		t.Fatalf("expected 1 activated grant, got %v", art.activated)
	}
	if len(ateCtl.created) != 1 || len(ateCtl.egressRules) != 1 || len(ateCtl.resumed) != 2 || len(ateCtl.deleted) != 1 {
		t.Fatalf("unexpected actor lifecycle: created=%v egress=%d resumed=%v deleted=%v",
			ateCtl.created, len(ateCtl.egressRules), ateCtl.resumed, ateCtl.deleted)
	}
	if rules := ateCtl.egressRules[0]; len(rules) != 2 ||
		rules[0].Hostnames[0] != "factory-artifacts.factory.svc.cluster.test" ||
		rules[1].Hostnames[0] != "factory-broker.factory.svc.cluster.test" {
		t.Fatalf("unexpected egress rules: %+v", rules)
	}
	if len(art.revoked) != 1 || art.revoked[0] != "msg-1" {
		t.Fatalf("expected grant revoked on completion, got %v", art.revoked)
	}

	hist, err := svc.GetHistory(context.Background(), detail.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if len(hist.Messages) != 2 || hist.Messages[0].Role != "user" || hist.Messages[1].Text != "Hello from Systrap direct-ATE" {
		t.Fatalf("unexpected history: %+v", hist.Messages)
	}
}

// factory-broker refuses each Claude call of a grant without a model and reads
// no grant for an actor with the name of a factory v1 session. The autoscaler
// of a pool reads the demand of its own namespace.
func TestTurnGrantNamesTheModelAndThePool(t *testing.T) {
	art := &fakeArtifacts{events: []protocol.TurnEvent{{Type: protocol.EventDone}}}
	svc, err := NewService(testConfig(), NewMemoryThreadStore(), &DirectATETurnRunner{Artifacts: art}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ agent, model, poolNamespace, pool string }{
		{"t3-operator/t3-operator", "claude-test", "t3-operator", "t3-operator"},
		{"factory-r-homelab/coder-v2", "codex-test", "substrate-coder-v2", "coder-v2"},
	} {
		thread, err := svc.CreateThread(context.Background(), protocol.CreateThreadRequest{AgentID: want.agent})
		if err != nil {
			t.Fatal(err)
		}
		art.reserved = nil
		if err := svc.RunTurn(context.Background(), thread.SessionID, protocol.TurnRequest{Text: "hello"}, nil); err != nil {
			t.Fatal(err)
		}
		if len(art.reserved) != 1 {
			t.Fatalf("%s: reserved %d grants, want 1", want.agent, len(art.reserved))
		}
		if actor := art.reserved[0].ActorName; strings.HasPrefix(actor, "session-") {
			t.Errorf("%s: actor %q has the name of a factory v1 session", want.agent, actor)
		}
		raw, err := json.Marshal(art.reserved[0])
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			PoolNamespace  string   `json:"pool_namespace"`
			PoolName       string   `json:"pool_name"`
			ModelAllowlist []string `json:"model_allowlist"`
			Assignment     struct {
				Model string `json:"model"`
			} `json:"assignment"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.PoolNamespace != want.poolNamespace || got.PoolName != want.pool ||
			len(got.ModelAllowlist) != 1 || got.ModelAllowlist[0] != want.model || got.Assignment.Model != want.model {
			t.Errorf("%s: grant = %s", want.agent, raw)
		}
	}
}

// factory-artifacts takes an actor name for one grant only.
func TestEachTurnOfAThreadRunsItsOwnActor(t *testing.T) {
	art, ateCtl := &fakeArtifacts{}, &fakeAte{}
	svc, err := NewService(testConfig(), NewMemoryThreadStore(), &DirectATETurnRunner{Artifacts: art, Ate: ateCtl}, ateCtl, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	thread, err := svc.CreateThread(context.Background(), protocol.CreateThreadRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var shown []string
	art.streamFn = func(ctx context.Context, _ string, onEvent func(protocol.TurnEvent) error) error {
		detail, err := svc.GetThread(ctx, thread.SessionID)
		if err != nil {
			return err
		}
		shown = append(shown, detail.ActorName)
		return onEvent(protocol.TurnEvent{Type: protocol.EventDone})
	}
	var want, wantCreated, wantDeleted []string
	for turn := 1; turn <= 2; turn++ {
		if err := svc.RunTurn(context.Background(), thread.SessionID, protocol.TurnRequest{Text: "hello"}, nil); err != nil {
			t.Fatalf("turn %d: %v", turn, err)
		}
		name := fmt.Sprintf("t3-%s-%d", thread.SessionID, turn)
		want = append(want, name)
		wantCreated = append(wantCreated, "t3-operator/"+name+":t3-operator")
		wantDeleted = append(wantDeleted, "t3-operator/"+name+":uid-"+name)
	}
	if !slices.Equal(shown, want) || !slices.Equal(ateCtl.created, wantCreated) || !slices.Equal(ateCtl.deleted, wantDeleted) {
		t.Fatalf("shown = %v, created = %v, deleted = %v, want %v", shown, ateCtl.created, ateCtl.deleted, want)
	}
	for i, grant := range art.reserved {
		if grant.ActorName != want[i] || grant.Generation != int64(i+1) {
			t.Errorf("grant %d = %+v", i+1, grant)
		}
	}

	// The actor of the first turn still exists. T3 must not take it for a
	// session of its own.
	ateCtl.actors = map[string][]protocol.ActorInfo{
		"t3-operator":       {{Atespace: "t3-operator", Name: want[0]}, {Atespace: "t3-operator", Name: want[1]}, {Atespace: "t3-operator", Name: "turn-1-g1"}},
		"factory-r-homelab": {{Atespace: "factory-r-homelab", Name: want[0]}},
	}
	listed, err := svc.ListActors(t.Context(), "")
	if err != nil || len(listed.Actors) != 4 {
		t.Fatalf("ListActors() = %+v, %v", listed, err)
	}
	for _, actor := range listed.Actors {
		owned := actor.Atespace == "t3-operator" && slices.Contains(want, actor.Name)
		if actor.OwnedByBridge != owned || (actor.SessionID == thread.SessionID) != owned {
			t.Errorf("actor %s/%s of the bridge = %t, session %q", actor.Atespace, actor.Name, actor.OwnedByBridge, actor.SessionID)
		}
		if detail, err := svc.GetActorDetail(t.Context(), actor.Atespace, actor.Name); err != nil || detail.ActorSummary != actor {
			t.Errorf("GetActorDetail() = %+v, %v, want %+v", detail, err, actor)
		}
	}

	if _, err := svc.SuspendThread(t.Context(), thread.SessionID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DeleteThread(t.Context(), thread.SessionID, false); err != nil {
		t.Fatal(err)
	}
	newest := "t3-operator/" + want[1] + ":"
	if !slices.Equal(ateCtl.suspend, []string{newest + "async"}) || !slices.Equal(ateCtl.deleted[2:], []string{newest}) {
		t.Errorf("suspended %v, deleted %v, want the actor of the newest turn", ateCtl.suspend, ateCtl.deleted[2:])
	}
}

func TestHTTPTemporalAttachSteerAndDecide(t *testing.T) {
	tempCtl := &fakeTemporal{}
	svc, err := NewService(testConfig(), NewMemoryThreadStore(), &DirectATETurnRunner{Artifacts: &fakeArtifacts{}}, &fakeAte{}, tempCtl, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := Handler(svc)

	// GET /v1/workflows/status
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/workflows/status?id=wi/homelab/HOME/HOME-1728&runId=run-2", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status endpoint returned %d: %s", rec.Code, rec.Body.String())
	}
	var statusResp protocol.WorkflowStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &statusResp); err != nil {
		t.Fatal(err)
	}
	if statusResp.RunID != "run-2" || statusResp.WorkflowID != "wi/homelab/HOME/HOME-1728" || statusResp.Status != "RUNNING" {
		t.Fatalf("unexpected status response: %+v", statusResp)
	}

	// POST /v1/workflows/steer
	steerBody := `{"workflowId":"wi/homelab/HOME/HOME-1728","operator":"joe","expectedHeadSha":"deadbeef","idempotencyKey":"steer-1","action":"steer","message":"use systrap first"}`
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/workflows/steer", bytes.NewBufferString(steerBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("steer returned %d: %s", rec.Code, rec.Body.String())
	}
	if len(tempCtl.steers) != 1 || tempCtl.steers[0].Message != "use systrap first" {
		t.Fatalf("unexpected steer calls: %+v", tempCtl.steers)
	}

	// POST /v1/workflows/decide
	decideBody := `{"workflowId":"wi/homelab/HOME/HOME-1728","operator":"joe","expectedRevision":2,"idempotencyKey":"decide-1","decision":"approve","reason":"ship it"}`
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/workflows/decide", bytes.NewBufferString(decideBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("decide returned %d: %s", rec.Code, rec.Body.String())
	}
	if len(tempCtl.decides) != 1 || tempCtl.decides[0].Decision != "approve" {
		t.Fatalf("unexpected decide calls: %+v", tempCtl.decides)
	}

	// Invalid decide payload returns 400.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/workflows/decide", strings.NewReader(`{"workflowId":"wi/1"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid decide status = %d, want 400", rec.Code)
	}
}

// The factory accepts a steer or a decision by its operator name. A caller
// without a name of its own is the operator that the live workflows authorize.
func TestSignedInUserIsTheOperator(t *testing.T) {
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("shared"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mode      string
		requested string
		want      string
	}{
		{AuthModeHeader, "", "mallory"},
		{AuthModeHeader, "jomcgi", "mallory"},
		{AuthModeBearer, "", "jomcgi"},
		{AuthModeBearer, "joe", "joe"},
		{AuthModeNone, "", "jomcgi"},
		{AuthModeNone, " ", "jomcgi"},
		{AuthModeNone, "joe", "joe"},
	} {
		temporal := &fakeTemporal{}
		svc, err := NewService(testConfig(), nil, &DirectATETurnRunner{}, nil, temporal, nil)
		if err != nil {
			t.Fatal(err)
		}
		auth, err := NewAuthenticator(AuthConfig{Mode: tc.mode, TokenFile: token, UserHeader: "X-User"})
		if err != nil {
			t.Fatal(err)
		}
		handler := HandlerWithAuth(svc, auth)
		for path, body := range map[string]string{
			"/v1/workflows/steer":  `{"workflowId":"wi/a","operator":"` + tc.requested + `","idempotencyKey":"k","action":"stop"}`,
			"/v1/workflows/decide": `{"workflowId":"wi/a","operator":"` + tc.requested + `","idempotencyKey":"k","decision":"approve"}`,
		} {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			req.Header.Set("X-User", "mallory")
			req.Header.Set("Authorization", "Bearer shared")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("mode %s: %s: HTTP %d %s", tc.mode, path, rec.Code, rec.Body)
			}
		}
		if steer, decide := temporal.steers[0].Operator, temporal.decides[0].Operator; steer != tc.want || decide != tc.want {
			t.Errorf("mode %s, operator %q: steer by %q and decide by %q, want %q", tc.mode, tc.requested, steer, decide, tc.want)
		}
	}
}

func TestSessionMeshAllowlistGrantAndEgressPolicy(t *testing.T) {
	art := &fakeArtifacts{events: []protocol.TurnEvent{{Type: protocol.EventDone}}}
	ateCtl := &fakeAte{}
	runner := &DirectATETurnRunner{
		Artifacts:            art,
		Ate:                  ateCtl,
		ArtifactsURL:         "http://factory-artifacts.factory.svc:8080",
		SessionMeshActorHost: "session-mesh-session-mesh.session-mesh.svc",
		SessionMeshAtespaces: []string{"factory-r-homelab", "t3-operator"},
		ClusterDomain:        "example.test",
	}
	svc, err := NewService(testConfig(), NewMemoryThreadStore(), runner, ateCtl, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Allowlisted atespace (factory-r-homelab) gets SESSION_MESH_URL and x-mesh-authorization rule.
	coderThread, err := svc.CreateThread(context.Background(), protocol.CreateThreadRequest{AgentID: "factory-r-homelab/coder-v2"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RunTurn(context.Background(), coderThread.SessionID, protocol.TurnRequest{Text: "check peers"}, nil); err != nil {
		t.Fatal(err)
	}
	wantURL := "http://session-mesh-session-mesh.session-mesh.svc.example.test:4000/mcp"
	if got := art.reserved[0].Assignment.Env["SESSION_MESH_URL"]; got != wantURL {
		t.Fatalf("coder SESSION_MESH_URL = %q, want %q", got, wantURL)
	}
	coderRules := ateCtl.egressRules[0]
	if len(coderRules) != 3 {
		t.Fatalf("coder egress rules = %d, want 3 (artifacts + broker + session-mesh)", len(coderRules))
	}
	meshRule := coderRules[2]
	wantHosts := []string{"session-mesh-session-mesh.session-mesh.svc.example.test", "session-mesh-session-mesh.session-mesh.svc"}
	if !slices.Equal(meshRule.Hostnames, wantHosts) || !slices.Equal(meshRule.Ports, []int32{4000}) {
		t.Fatalf("unexpected session-mesh rule: %+v", meshRule)
	}
	if len(meshRule.ReplaceHeaders) != 1 ||
		meshRule.ReplaceHeaders[0].Header != "x-mesh-authorization" ||
		meshRule.ReplaceHeaders[0].Prefix != "Bearer " ||
		!slices.Equal(meshRule.ReplaceHeaders[0].Audiences, []string{"session-mesh"}) ||
		meshRule.ReplaceHeaders[0].ExpirationSeconds != 900 {
		t.Fatalf("unexpected session-mesh headers: %+v", meshRule.ReplaceHeaders)
	}

	// So does t3-operator.
	opThread, err := svc.CreateThread(context.Background(), protocol.CreateThreadRequest{AgentID: "t3-operator/t3-operator"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RunTurn(context.Background(), opThread.SessionID, protocol.TurnRequest{Text: "hello"}, nil); err != nil {
		t.Fatal(err)
	}
	if got := art.reserved[1].Assignment.Env["SESSION_MESH_URL"]; got != wantURL {
		t.Fatalf("t3-operator SESSION_MESH_URL = %q, want %q", got, wantURL)
	}
	if got := ateCtl.egressRules[1]; len(got) != 3 || !slices.Equal(got[2].Hostnames, wantHosts) {
		t.Fatalf("t3-operator egress rules = %+v, want session-mesh as the third", got)
	}

	// An atespace that is not in the allowlist gets neither the URL nor the rule.
	runner.SessionMeshAtespaces = []string{"factory-r-homelab"}
	if err := svc.RunTurn(context.Background(), opThread.SessionID, protocol.TurnRequest{Text: "hello"}, nil); err != nil {
		t.Fatal(err)
	}
	if got := art.reserved[2].Assignment.Env["SESSION_MESH_URL"]; got != "" {
		t.Fatalf("t3-operator unexpectedly got SESSION_MESH_URL = %q", got)
	}
	if got := len(ateCtl.egressRules[2]); got != 2 {
		t.Fatalf("t3-operator egress rules = %d, want 2 without session-mesh", got)
	}
}

func TestRemoteExecEgressPolicyAllowlist(t *testing.T) {
	const host, audience = "factory-bazel-remote-ate-ci-runner.ate-system.svc", "factory-bazel-remote"
	newRunner := func() *DirectATETurnRunner {
		return &DirectATETurnRunner{
			ArtifactsURL:        "http://factory-artifacts.factory.svc:8080",
			RemoteExecActorHost: host,
			RemoteExecAudience:  " " + audience + " ",
			// The last two stay closed also when the list has them.
			RemoteExecAtespaces: []string{"factory-r-homelab", "factory-r-homelab-review", intsecAtespace, evaluatorAtespace, replayEvaluatorAtespace},
			ClusterDomain:       "example.test",
		}
	}
	for _, tc := range []struct {
		name, atespace string
		change         func(*DirectATETurnRunner)
		wantPort       int32 // 0: no rule
	}{
		{"coder", "factory-r-homelab", nil, 8080},
		{"reviewer", "factory-r-homelab-review", nil, 8080},
		{"configured port", "factory-r-homelab", func(r *DirectATETurnRunner) { r.RemoteExecPort = 9000 }, 9000},
		{"planner", "factory-r-homelab-planner", nil, 0},
		{"operator", "t3-operator", nil, 0},
		{"intsec", "factory-intsec", nil, 0},
		{"evaluator", " factory-r-homelab-evaluator ", nil, 0},
		{"replay evaluator", " factory-r-homelab-replay-evaluator ", nil, 0},
		{"no atespace", " ", func(r *DirectATETurnRunner) { r.RemoteExecAtespaces = []string{""} }, 0},
		{"no host", "factory-r-homelab", func(r *DirectATETurnRunner) { r.RemoteExecActorHost = " " }, 0},
		{"no audience", "factory-r-homelab", func(r *DirectATETurnRunner) { r.RemoteExecAudience = " " }, 0},
		{"no list", "factory-r-homelab", func(r *DirectATETurnRunner) { r.RemoteExecAtespaces = nil }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := newRunner()
			if tc.change != nil {
				tc.change(runner)
			}
			rules := runner.buildEgressRules(tc.atespace)
			if len(rules) < 2 {
				t.Fatalf("egress rules = %+v, want artifacts and broker first", rules)
			}
			var want []protocol.ActorEgressRuleSpec
			if tc.wantPort != 0 {
				want = []protocol.ActorEgressRuleSpec{{
					Hostnames: []string{host + ".example.test", host},
					Ports:     []int32{tc.wantPort},
					ReplaceHeaders: []protocol.ActorJWTHeaderSpec{{
						Header: "Authorization", Prefix: "Bearer ", Audiences: []string{audience}, ExpirationSeconds: 900,
					}},
				}}
			}
			if got := rules[2:]; len(got) != len(want) || (len(want) > 0 && !reflect.DeepEqual(got, want)) {
				t.Fatalf("rules after artifacts and broker = %+v, want %+v", got, want)
			}
		})
	}
}

// An actor from an older seed sends the last message of the CLI twice.
func TestRepeatedFinalTextIsShownOnce(t *testing.T) {
	text := func(s string) protocol.TurnEvent { return protocol.TurnEvent{Type: protocol.EventText, Text: s} }
	art := &fakeArtifacts{events: []protocol.TurnEvent{
		text("Done."),
		{Type: protocol.EventToolCall, ToolName: "Bash"},
		text("Done."),
		{Type: protocol.EventUsage},
		text("Done."),
		{Type: protocol.EventDone},
	}}
	svc := turnService(t, art, &fakeAte{})
	thread, err := svc.CreateThread(t.Context(), protocol.CreateThreadRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var shown []string
	show := func(ev protocol.TurnEvent) error {
		if ev.Type == protocol.EventText || ev.Type == protocol.EventToolCall {
			shown = append(shown, ev.Type)
		}
		return nil
	}
	want := []string{protocol.EventText, protocol.EventToolCall, protocol.EventText}
	if err := svc.RunTurn(t.Context(), thread.SessionID, protocol.TurnRequest{Text: "hello"}, show); err != nil || !slices.Equal(shown, want) {
		t.Errorf("RunTurn showed %v, %v, want %v", shown, err, want)
	}
	if history, err := svc.GetHistory(t.Context(), thread.SessionID); err != nil || len(history.Messages) != 2 || history.Messages[1].Text != "Done.Done." {
		t.Errorf("history = %+v, %v", history.Messages, err)
	}
	shown = nil
	if err := svc.runner.WatchTurn(t.Context(), &ThreadRecord{ActiveTurnID: "t"}, protocol.AgentDescriptor{}, show); err != nil || !slices.Equal(shown, want) {
		t.Errorf("WatchTurn showed %v, %v, want %v", shown, err, want)
	}
}

// sessionTurns is a factory-artifacts whose turns end their stream before they
// commit, as turn-agent does.
type sessionTurns struct {
	*fakeArtifacts
	svc    *Service
	runner *DirectATETurnRunner
	ate    *fakeAte
	thread string
}

func newSessionTurns(t *testing.T, commitWait time.Duration) *sessionTurns {
	t.Helper()
	s := &sessionTurns{fakeArtifacts: &fakeArtifacts{turns: map[string]*TurnStatus{}}, ate: &fakeAte{}}
	s.streamFn = func(_ context.Context, turnID string, onEvent func(protocol.TurnEvent) error) error {
		turn := &TurnStatus{}
		turn.Grant.TurnID, turn.Grant.State = turnID, "active"
		s.mu.Lock()
		s.turns[turnID] = turn
		s.mu.Unlock()
		return onEvent(protocol.TurnEvent{Type: protocol.EventDone})
	}
	s.runner = &DirectATETurnRunner{Artifacts: s.fakeArtifacts, Ate: s.ate, CommitWait: commitWait, CommitPoll: time.Millisecond}
	svc, err := NewService(testConfig(), nil, s.runner, s.ate, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	thread, err := svc.CreateThread(t.Context(), protocol.CreateThreadRequest{})
	if err != nil {
		t.Fatal(err)
	}
	s.svc, s.thread = svc, thread.SessionID
	return s
}

// commitTurn commits a turn with these blobs. As on the server, a turn with a
// revoked grant cannot commit.
func (s *sessionTurns) commitTurn(turnID, manifest string, blobs ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	turn := s.turns[turnID]
	if turn.Grant.State != "active" {
		return
	}
	raw := fmt.Sprintf(`{"commit":{"manifest_json":%s},"committed":true}`, manifest)
	if err := json.Unmarshal([]byte(raw), turn); err != nil {
		panic(err)
	}
	for _, name := range blobs {
		turn.Blobs = append(turn.Blobs, InputRef{Name: name, S3Key: "turns/" + turnID + "/" + name, SHA256: "sha-" + name})
	}
	turn.Grant.State = "committed"
}

// run sends a prompt as t3-ate-acp does: it closes its request at the done event.
func (s *sessionTurns) run(t *testing.T, turnID string, onDone func()) error {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	return s.svc.RunTurn(ctx, s.thread, protocol.TurnRequest{MessageID: turnID, Text: "hello"}, func(ev protocol.TurnEvent) error {
		if ev.Type == protocol.EventDone {
			cancel()
			if onDone != nil {
				onDone()
			}
		}
		return nil
	})
}

func (s *sessionTurns) record(t *testing.T) *ThreadRecord {
	t.Helper()
	rec, err := s.svc.threads.GetThread(t.Context(), s.thread)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

const archivedManifest = `{"session_id":"cli-1","session_archived":true}`

func TestNextTurnResumesTheCLISession(t *testing.T) {
	s := newSessionTurns(t, 10*time.Second)
	err := s.run(t, "turn-1", func() {
		time.AfterFunc(20*time.Millisecond, func() {
			s.commitTurn("turn-1", archivedManifest, "result.json", sessionBlob, "transcript.jsonl.gz", "untracked.tar.gz")
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.revoked, []string{"turn-1"}) || len(s.ate.deleted) != 1 {
		t.Errorf("revoked %v and deleted %v, want the grant and the actor of turn-1", s.revoked, s.ate.deleted)
	}
	if err := s.run(t, "turn-2", func() { s.commitTurn("turn-2", `{"session_id":"cli-2","session_archived":true}`, sessionBlob) }); err != nil {
		t.Fatal(err)
	}
	if err := s.run(t, "turn-3", func() { s.commitTurn("turn-3", archivedManifest, sessionBlob) }); err != nil {
		t.Fatal(err)
	}

	first, second, third := s.reserved[0], s.reserved[1], s.reserved[2]
	if first.Assignment.Resume || first.Assignment.SessionID != s.thread || first.InputKeys != nil || first.TurnSeq != 1 {
		t.Errorf("turn 1 = %+v with %+v, want a new session", first, first.Assignment)
	}
	want := []InputRef{{Name: sessionBlob, S3Key: "turns/turn-1/" + sessionBlob, SHA256: "sha-" + sessionBlob}}
	if !second.Assignment.Resume || second.Assignment.SessionID != "cli-1" || !slices.Equal(second.InputKeys, want) || second.TurnSeq != 2 {
		t.Errorf("turn 2 = %+v with %+v, want session cli-1 and inputs %+v", second, second.Assignment, want)
	}
	if !third.Assignment.Resume || third.Assignment.SessionID != "cli-2" || len(third.InputKeys) != 1 || third.InputKeys[0].S3Key != "turns/turn-2/"+sessionBlob {
		t.Errorf("turn 3 = %+v with %+v, want session cli-2", third, third.Assignment)
	}
}

// T3 Code can send the next prompt before the last turn committed.
func TestFastFollowUpWaitsForTheCLISession(t *testing.T) {
	for _, interrupt := range []bool{false, true} {
		s := newSessionTurns(t, 10*time.Second)
		waiting, followUp := make(chan struct{}), make(chan error, 1)
		err := s.run(t, "turn-1", func() {
			go func() {
				followUp <- s.svc.RunTurn(t.Context(), s.thread, protocol.TurnRequest{MessageID: "turn-2", Text: "next", InterruptActive: interrupt}, func(ev protocol.TurnEvent) error {
					switch {
					case ev.Phase == "saving_last_turn":
						close(waiting)
					case ev.Type == protocol.EventDone:
						s.commitTurn("turn-2", archivedManifest, sessionBlob)
					}
					return nil
				})
			}()
			go func() {
				<-waiting
				s.commitTurn("turn-1", archivedManifest, sessionBlob)
			}()
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := <-followUp; err != nil {
			t.Fatal(err)
		}
		if len(s.reserved) != 2 || !s.reserved[1].Assignment.Resume || s.reserved[1].Assignment.SessionID != "cli-1" {
			t.Errorf("interrupt %t: turn 2 = %+v, want session cli-1", interrupt, s.reserved[1].Assignment)
		}
		if rec := s.record(t); rec.State != RuntimeReady || rec.ActiveTurnID != "" {
			t.Errorf("interrupt %t: thread = %+v, want it ready", interrupt, rec)
		}
	}
}

// The session of turn 1 must not come back: the user saw the answer of turn 2.
func TestTurnWithoutACLISessionStartsANewOne(t *testing.T) {
	for name, onDone := range map[string]func(*sessionTurns){
		"no commit in time": func(*sessionTurns) {},
		"cancelled": func(s *sessionTurns) {
			_ = s.RevokeGrant(context.Background(), "turn-2", "cancelled")
		},
		"grant is gone": func(s *sessionTurns) {
			s.mu.Lock()
			defer s.mu.Unlock()
			delete(s.turns, "turn-2")
		},
		"no valid session": func(s *sessionTurns) { s.commitTurn("turn-2", `{"session_id":"cli-2"}`, "result.json") },
		"wrong session name": func(s *sessionTurns) {
			s.commitTurn("turn-2", `{"session_id":"--help","session_archived":true}`, sessionBlob)
		},
		"no session blob": func(s *sessionTurns) { s.commitTurn("turn-2", archivedManifest, "result.json") },
		"reverted meanwhile": func(s *sessionTurns) {
			_, _ = s.svc.RevertThread(context.Background(), s.thread)
			s.commitTurn("turn-2", archivedManifest, sessionBlob)
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSessionTurns(t, 50*time.Millisecond)
			if err := s.run(t, "turn-1", func() { s.commitTurn("turn-1", archivedManifest, sessionBlob) }); err != nil {
				t.Fatal(err)
			}
			if err := s.run(t, "turn-2", func() { onDone(s) }); err != nil {
				t.Fatalf("a turn that is done failed: %v", err)
			}
			rec := s.record(t)
			if rec.CLISessionID != "" || rec.ResumeInputs != nil {
				t.Errorf("session %q with %+v, want none", rec.CLISessionID, rec.ResumeInputs)
			}
			if err := s.run(t, "turn-3", func() { s.commitTurn("turn-3", archivedManifest, sessionBlob) }); err != nil {
				t.Fatal(err)
			}
			if next := s.reserved[2]; next.Assignment.Resume || next.InputKeys != nil || next.Assignment.SessionID != s.thread {
				t.Errorf("turn 3 = %+v with %+v, want a new session", next, next.Assignment)
			}
			if !slices.Contains(s.revoked, "turn-2") || len(s.ate.deleted) != 3 {
				t.Errorf("revoked %v and deleted %v, want turn-2 cleaned up", s.revoked, s.ate.deleted)
			}
		})
	}
}

func TestRevertAndDeleteDropTheCLISession(t *testing.T) {
	for name, end := range map[string]func(*Service, string) error{
		"revert": func(svc *Service, id string) error {
			_, err := svc.RevertThread(context.Background(), id)
			return err
		},
		"delete": func(svc *Service, id string) error {
			_, err := svc.DeleteThread(context.Background(), id, false)
			return err
		},
	} {
		s := newSessionTurns(t, time.Second)
		if err := s.run(t, "turn-1", func() { s.commitTurn("turn-1", archivedManifest, sessionBlob) }); err != nil {
			t.Fatal(err)
		}
		if s.record(t).CLISessionID != "cli-1" {
			t.Fatalf("%s: turn 1 saved no session", name)
		}
		if err := end(s.svc, s.thread); err != nil {
			t.Fatal(err)
		}
		if rec := s.record(t); rec.CLISessionID != "" || rec.ResumeInputs != nil {
			t.Errorf("%s kept session %q with %+v", name, rec.CLISessionID, rec.ResumeInputs)
		}
	}
}

// Without the base commit of the turn, git cannot apply these patches, and
// turn-agent stops before it starts the CLI.
func TestPatchesResumeOnlyWithTheirBase(t *testing.T) {
	const withBase = `{"session_id":"cli-1","session_archived":true,"base_sha":"abc"}`
	workspace := []string{"patch.bundle", sessionBlob, "untracked.tar.gz", "wip.patch"}
	for _, tc := range []struct {
		manifest    string
		blobs, want []string
	}{
		{withBase, append([]string{baseBlob}, workspace...), []string{sessionBlob, baseBlob, "patch.bundle", "wip.patch", "untracked.tar.gz"}},
		{withBase, []string{sessionBlob, baseBlob}, []string{sessionBlob, baseBlob}},
		{withBase, workspace, []string{sessionBlob}},
		{archivedManifest, workspace, []string{sessionBlob}},
	} {
		s := newSessionTurns(t, time.Second)
		if err := s.run(t, "turn-1", func() { s.commitTurn("turn-1", tc.manifest, tc.blobs...) }); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, input := range s.record(t).ResumeInputs {
			got = append(got, input.Name)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s with %v: inputs = %v, want %v", tc.manifest, tc.blobs, got, tc.want)
		}
	}
}

// start sends a prompt in the background. The first result is the phase in which
// the turn waits for its place.
func (s *sessionTurns) start(t *testing.T, req protocol.TurnRequest) (<-chan string, <-chan error) {
	phase, result := make(chan string, 8), make(chan error, 1)
	req.Text = "next"
	go func() {
		result <- s.svc.RunTurn(t.Context(), s.thread, req, func(ev protocol.TurnEvent) error {
			if ev.Type == protocol.EventPhase {
				phase <- ev.Phase
			}
			if ev.Type == protocol.EventDone {
				s.commitTurn(req.MessageID, strings.Replace(archivedManifest, "cli-1", "cli-"+req.MessageID, 1), sessionBlob)
			}
			return nil
		})
	}()
	return phase, result
}

func TestFollowUpsRunOneAtATime(t *testing.T) {
	s := newSessionTurns(t, 10*time.Second)
	stream, running := s.streamFn, 0
	s.streamFn = func(ctx context.Context, turnID string, onEvent func(protocol.TurnEvent) error) error {
		s.mu.Lock()
		running++
		if running > 1 {
			t.Errorf("%s runs next to another turn", turnID)
		}
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			running--
		}()
		time.Sleep(time.Millisecond)
		return stream(ctx, turnID, onEvent)
	}
	var results []<-chan error
	if err := s.run(t, "turn-1", func() {
		for i := range 4 {
			phase, result := s.start(t, protocol.TurnRequest{MessageID: fmt.Sprintf("turn-%d", i+2)})
			if got := <-phase; got != "saving_last_turn" {
				t.Errorf("follow-up %d waits in phase %q", i, got)
			}
			results = append(results, result)
		}
		s.commitTurn("turn-1", archivedManifest, sessionBlob)
	}); err != nil {
		t.Fatal(err)
	}
	for _, result := range results {
		if err := <-result; err != nil {
			t.Fatal(err)
		}
	}
	// Each turn continues the session of the turn before it, in the order of the prompts.
	var got []string
	for _, req := range s.reserved {
		got = append(got, req.TurnID+" "+req.Assignment.SessionID)
	}
	if want := []string{"turn-1 " + s.thread, "turn-2 cli-1", "turn-3 cli-turn-2", "turn-4 cli-turn-3", "turn-5 cli-turn-4"}; !slices.Equal(got, want) {
		t.Errorf("turns = %q, want %q", got, want)
	}
	if rec := s.record(t); rec.State != RuntimeReady || rec.ActiveTurnID != "" || len(s.svc.turns) != 0 {
		t.Errorf("thread = %+v with queue %v, want it ready", rec, s.svc.turns)
	}
}

func TestDeleteDuringTheWaitStartsNoActor(t *testing.T) {
	s := newSessionTurns(t, 10*time.Second)
	var results []<-chan error
	if err := s.run(t, "turn-1", func() {
		for _, req := range []protocol.TurnRequest{{MessageID: "turn-2"}, {MessageID: "turn-3"}} {
			phase, result := s.start(t, req)
			<-phase
			results = append(results, result)
		}
		if _, err := s.svc.DeleteThread(t.Context(), s.thread, false); err != nil {
			t.Error(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	for _, result := range results {
		if err := <-result; !errors.Is(err, ErrSessionGone) {
			t.Errorf("follow-up = %v, want ErrSessionGone", err)
		}
	}
	if rec := s.record(t); !rec.Gone() || rec.ActiveTurnID != "" {
		t.Errorf("thread = %+v, want it deleted", rec)
	}
	if len(s.reserved) != 1 || len(s.ate.created) != 1 {
		t.Errorf("grants %v and actors %v, want those of turn-1", s.reserved, s.ate.created)
	}
}

// blockTurn makes turn-1 run until its context ends.
func (s *sessionTurns) blockTurn(t *testing.T) <-chan error {
	stream, streaming := s.streamFn, make(chan struct{})
	s.streamFn = func(ctx context.Context, turnID string, onEvent func(protocol.TurnEvent) error) error {
		if turnID != "turn-1" {
			return stream(ctx, turnID, onEvent)
		}
		close(streaming)
		<-ctx.Done()
		return ctx.Err()
	}
	_, result := s.start(t, protocol.TurnRequest{MessageID: "turn-1"})
	<-streaming
	return result
}

func TestInterruptEndsTheTurnsBeforeIt(t *testing.T) {
	s := newSessionTurns(t, 10*time.Second)
	first := s.blockTurn(t)
	phase, second := s.start(t, protocol.TurnRequest{MessageID: "turn-2"})
	if got := <-phase; got != "waiting_for_active_turn" {
		t.Errorf("turn 2 waits in phase %q", got)
	}
	phase, third := s.start(t, protocol.TurnRequest{MessageID: "turn-3", InterruptActive: true})
	if got := <-phase; got != "cancelling_active_turn" {
		t.Errorf("turn 3 waits in phase %q", got)
	}
	for name, result := range map[string]<-chan error{"turn 1": first, "turn 2": second} {
		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Errorf("%s = %v, want it cancelled", name, err)
		}
	}
	if err := <-third; err != nil {
		t.Fatal(err)
	}
	if len(s.reserved) != 2 || s.reserved[1].TurnID != "turn-3" || !slices.Contains(s.revoked, "turn-1") {
		t.Errorf("grants %+v, revoked %v", s.reserved, s.revoked)
	}
}

// A late cancel names a turn that waits or that is over. The running turn goes on.
func TestCancelEndsOnlyItsTurn(t *testing.T) {
	s := newSessionTurns(t, 10*time.Second)
	first := s.blockTurn(t)
	phase, second := s.start(t, protocol.TurnRequest{MessageID: "turn-2"})
	<-phase
	for _, turnID := range []string{"turn-0", "turn-2"} {
		if _, err := s.svc.CancelTurn(t.Context(), s.thread, turnID); err != nil {
			t.Fatal(err)
		}
	}
	if err := <-second; !errors.Is(err, context.Canceled) {
		t.Errorf("turn 2 = %v, want it cancelled", err)
	}
	select {
	case err := <-first:
		t.Fatalf("turn 1 ended: %v", err)
	default:
	}
	if rec := s.record(t); rec.ActiveTurnID != "turn-1" || rec.State != RuntimeRunning {
		t.Errorf("thread = %+v, want turn-1 active", rec)
	}
	if _, err := s.svc.CancelTurn(t.Context(), s.thread, ""); err != nil {
		t.Fatal(err)
	}
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Errorf("turn 1 = %v, want it cancelled", err)
	}
}

func TestThreadStoreClearsOnlyTheNamedTurn(t *testing.T) {
	ctx, store := t.Context(), NewMemoryThreadStore()
	thread, err := store.CreateThread(ctx, protocol.AgentDescriptor{ID: "a/b"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, turnID := range []string{"old", "new"} {
		if _, err := store.SetActiveTurn(ctx, thread.ID, turnID, "WORKING"); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ clear, active, state string }{
		{"old", "new", RuntimeRunning},
		{"", "new", RuntimeRunning},
		{"new", "", RuntimeReady},
	} {
		if err := store.ClearActiveTurn(ctx, thread.ID, tc.clear); err != nil {
			t.Fatal(err)
		}
		if rec, _ := store.GetThread(ctx, thread.ID); rec.ActiveTurnID != tc.active || rec.State != tc.state {
			t.Errorf("after clear %q: turn %q in state %s, want %q in %s", tc.clear, rec.ActiveTurnID, rec.State, tc.active, tc.state)
		}
	}
	if _, err := store.DeleteThread(ctx, thread.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetActiveTurn(ctx, thread.ID, "late", "WORKING"); !errors.Is(err, ErrSessionGone) {
		t.Errorf("a turn of a deleted thread = %v, want ErrSessionGone", err)
	}
}
