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

	mu      sync.Mutex
	turns   map[string]*TurnStatus // by <atespace>/<actor>
	files   map[string]string      // inputs and blobs, by <turn>/<name>
	readErr error                  // of ListGrants
}

func (f *fakeArtifacts) ReserveGrant(_ context.Context, req ReserveGrantRequest) (*GrantReceipt, error) {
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
	f.revoked = append(f.revoked, turnID)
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
		SessionMeshAtespaces: []string{"factory-r-homelab"},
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

	// Non-allowlisted atespace (t3-operator) gets neither SESSION_MESH_URL nor session-mesh egress rule.
	opThread, err := svc.CreateThread(context.Background(), protocol.CreateThreadRequest{AgentID: "t3-operator/t3-operator"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RunTurn(context.Background(), opThread.SessionID, protocol.TurnRequest{Text: "hello"}, nil); err != nil {
		t.Fatal(err)
	}
	if got := art.reserved[1].Assignment.Env["SESSION_MESH_URL"]; got != "" {
		t.Fatalf("t3-operator unexpectedly got SESSION_MESH_URL = %q", got)
	}
	if got := len(ateCtl.egressRules[1]); got != 2 {
		t.Fatalf("t3-operator egress rules = %d, want 2 without session-mesh", got)
	}
}
