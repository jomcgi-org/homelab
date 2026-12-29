package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	workflowpb "go.temporal.io/api/workflow/v1"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/converter"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

type fakeRunReader struct {
	fakeWorkflowStarter
	info  *workflowpb.WorkflowExecutionInfo // the latest run, or nil
	stops []any
}

func (f *fakeRunReader) DescribeWorkflowExecution(context.Context, string, string) (*workflowservice.DescribeWorkflowExecutionResponse, error) {
	if f.info == nil {
		return nil, serviceerror.NewNotFound("no run")
	}
	return &workflowservice.DescribeWorkflowExecutionResponse{WorkflowExecutionInfo: f.info}, nil
}

func (f *fakeRunReader) SignalWorkflow(_ context.Context, _, _, name string, arg any) error {
	if f.info == nil {
		return serviceerror.NewNotFound("no run")
	}
	f.stops = append(f.stops, name, arg)
	return nil
}

func run(t *testing.T, status enumspb.WorkflowExecutionStatus, budgetRunID string) *workflowpb.WorkflowExecutionInfo {
	t.Helper()
	payload, err := converter.GetDefaultDataConverter().ToPayload(budgetRunID)
	if err != nil {
		t.Fatal(err)
	}
	return &workflowpb.WorkflowExecutionInfo{Status: status, Memo: &commonpb.Memo{Fields: map[string]*commonpb.Payload{memoBudgetRun: payload}}}
}

func TestLiveFeatureRunner(t *testing.T) {
	temporal := &fakeRunReader{}
	runner := &liveFeatureRunner{Temporal: temporal}
	in := author.FeatureStart{
		Binding: "homelab", Project: "HOME", IssueKey: "HOME-7", IssueID: 7, FactoryWorkflowID: "factory-orchestrator/homelab", RunKey: "mine",
		BudgetEnabled: true, BudgetUnits: 5,
	}
	if ok, err := runner.StartFeature(t.Context(), in); err != nil || !ok || temporal.started[0] != "feature/homelab/HOME/HOME-7" {
		t.Fatalf("started = %t, %v, %v", ok, err, temporal.started)
	}
	if got := temporal.lastIn.(workflows.FeatureInput); got.FactoryWorkflowID != in.FactoryWorkflowID || !got.BudgetEnabled || got.BudgetUnits != 5 || got.IssueID != 7 {
		t.Fatalf("input = %+v", got)
	}
	temporal.info = run(t, enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, "other")
	if ok, err := runner.StartFeature(t.Context(), in); err != nil || ok || len(temporal.started) != 1 {
		t.Fatalf("started = %t, %v", ok, err)
	}
	if open, err := runner.FeatureRunning(t.Context(), "homelab", "HOME", "HOME-7"); err != nil || !open {
		t.Fatalf("open = %t, %v", open, err)
	}
	if err := runner.StopFeature(t.Context(), "homelab", "HOME", "HOME-7", "factory orchestrator", "r"); err != nil || len(temporal.stops) != 2 || temporal.stops[0] != workflows.SignalFeatureStop {
		t.Fatalf("stops = %v, %v", temporal.stops, err)
	}
	temporal.info = nil
	if err := runner.StopFeature(t.Context(), "homelab", "HOME", "HOME-7", "factory orchestrator", "r"); err != nil {
		t.Fatal(err)
	}
}

func TestReconcileFactoryOrchestrator(t *testing.T) {
	cfg := roles.Config{Role: roles.RoleAuthorRunner}
	temporal := &fakeRunReader{}
	reconcile := func() {
		t.Helper()
		if err := reconcileFactoryOrchestrator(t.Context(), temporal, cfg); err != nil {
			t.Fatal(err)
		}
	}
	reconcile() // off, and there is no run
	cfg.FactoryOrchestratorEnabled = true
	reconcile()
	if len(temporal.started) != 1 || temporal.started[0] != workflows.FactoryOrchestratorWorkflowID("homelab") {
		t.Fatalf("started = %v", temporal.started)
	}
	if in := temporal.lastIn.(workflows.FactoryOrchestratorInput); !in.BudgetEnabled || in.Project != "HOME" || len(in.AllowedOperators) == 0 {
		t.Fatalf("input = %+v", in)
	}
	temporal.info = run(t, enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, "")
	reconcile()
	if len(temporal.started) != 1 {
		t.Fatal("a second singleton started")
	}
	cfg.FactoryOrchestratorEnabled = false
	reconcile()
	if len(temporal.stops) != 2 || temporal.stops[0] != workflows.SignalFactoryStop {
		t.Fatalf("signals = %v", temporal.stops)
	}
	cfg.FactoryOrchestratorEnabled = true
	temporal.info = run(t, enumspb.WORKFLOW_EXECUTION_STATUS_COMPLETED, "")
	reconcile()
	if len(temporal.started) != 2 {
		t.Fatal("the singleton did not start again after its stop")
	}
	cfg.Role = roles.RoleAuthorApply
	reconcile()
	if len(temporal.started) != 2 {
		t.Fatal("author-apply started the singleton")
	}
}

func TestItsaplanReconcilePausesForTheFactoryOrchestrator(t *testing.T) {
	if _, ok := buildAuthorApplyPassActivities(roles.Config{}, nil, nil).ItsaplanReconciler.(*liveItsaplanReconciler); !ok {
		t.Fatal("the flag is off, and itsaplan-reconcile does not run")
	}
	acts := buildAuthorApplyPassActivities(roles.Config{FactoryOrchestratorEnabled: true}, nil, nil)
	if res, err := acts.ItsaplanReconciler.ReconcileItsaplan(t.Context(), "", ""); err != nil || res.Status != "skipped:factory_orchestrator" {
		t.Fatalf("result = %+v, %v", res, err)
	}
}

func TestQuotaPressure(t *testing.T) {
	body := `{"codex": {"max_used_percent": 70, "warning": true}, "claude": {"exhausted": true, "resets_at": "2026-12-30T00:00:00Z"}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/quota/pressure" || body == "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()
	quota := &liveBrokerQuotaClient{BaseURL: srv.URL}
	got, err := quota.QuotaPressure(t.Context())
	if err != nil || *got["codex"].MaxUsedPercent != 70 || !got["codex"].Warning || !got["claude"].Exhausted {
		t.Fatalf("pressure = %+v, %v", got, err)
	}
	body = ""
	if _, err := quota.QuotaPressure(t.Context()); err == nil {
		t.Fatal("no answer opened the quota gate")
	}
}

func TestLiveWorkItemRunnerStartsOneRunForEachRequest(t *testing.T) {
	const (
		open   = enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING
		closed = enumspb.WORKFLOW_EXECUTION_STATUS_COMPLETED
	)
	in := author.WorkItemStart{
		Binding: "homelab", Project: "HOME", IssueKey: "HOME-7", IssueID: 7, Title: "T", Repository: "o/r", BaseRef: "main",
		FeatureKey: "HOME-1", FeatureWorkflowID: "feature/homelab/HOME/HOME-1", BudgetEnabled: true, BudgetRunID: "mine",
	}
	for name, tc := range map[string]struct {
		latest           *workflowpb.WorkflowExecutionInfo
		started, execute bool
	}{
		"no run":                {nil, true, true},
		"an ended run":          {run(t, closed, "older"), true, true},
		"an open run of others": {run(t, open, "other"), false, false},
		"a lost reply":          {run(t, open, "mine"), true, false},
		"a run that ended fast": {run(t, closed, "mine"), true, false},
	} {
		t.Run(name, func(t *testing.T) {
			temporal := &fakeRunReader{info: tc.latest}
			got, err := (&liveWorkItemRunner{Temporal: temporal}).StartWorkItem(t.Context(), in)
			if err != nil || got != tc.started || (len(temporal.started) == 1) != tc.execute {
				t.Fatalf("started = %t, %v, runs = %v", got, err, temporal.started)
			}
			if !tc.execute {
				return
			}
			item := temporal.lastIn.(workflows.WorkItemInput)
			if item.FeatureKey != "HOME-1" || item.BudgetRunID != "mine" || !item.BudgetEnabled || item.Branch != "factory/home-7" || item.AuthorTemplate == "" {
				t.Fatalf("input = %+v", item)
			}
			if temporal.started[0] != workflows.WorkItemWorkflowID("homelab", "HOME", "HOME-7") || temporal.lastStartOpts.Memo[memoBudgetRun] != "mine" {
				t.Fatalf("options = %+v", temporal.lastStartOpts)
			}
		})
	}

	temporal := &fakeRunReader{}
	runner := &liveWorkItemRunner{Temporal: temporal}
	if err := runner.StopWorkItem(t.Context(), "homelab", "HOME", "HOME-7", "jomcgi", "stop"); err != nil {
		t.Fatal(err)
	}
	if running, err := runner.WorkItemRunning(t.Context(), "homelab", "HOME", "HOME-7"); err != nil || running {
		t.Fatalf("running = %t, %v", running, err)
	}
	temporal.info = run(t, open, "mine")
	if err := runner.StopWorkItem(t.Context(), "homelab", "HOME", "HOME-7", "jomcgi", "stop"); err != nil || len(temporal.stops) != 2 {
		t.Fatalf("stops = %v, %v", temporal.stops, err)
	}
	if running, err := runner.WorkItemRunning(t.Context(), "homelab", "HOME", "HOME-7"); err != nil || !running {
		t.Fatalf("running = %t, %v", running, err)
	}
	if _, err := (&liveWorkItemRunner{}).StartWorkItem(t.Context(), in); err == nil {
		t.Fatal("started without a Temporal client")
	}
}
