package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	workflowpb "go.temporal.io/api/workflow/v1"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/client"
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

// fakeFeatureReader also answers feature-status.
type fakeFeatureReader struct {
	fakeRunReader
	status workflows.FeatureStatus
	err    error
}

func (f *fakeFeatureReader) QueryWorkflow(ctx context.Context, id, _, queryType string, _ ...any) (converter.EncodedValue, error) {
	if _, ok := ctx.Deadline(); !ok || id != "feature/homelab/HOME/HOME-7" || queryType != workflows.QueryFeatureStatus {
		return nil, serviceerror.NewInvalidArgument("another query, or no deadline")
	}
	if f.err != nil {
		return nil, f.err
	}
	payloads, err := converter.GetDefaultDataConverter().ToPayloads(f.status)
	return client.NewValue(payloads), err
}

func TestLiveFeatureStatus(t *testing.T) {
	temporal := &fakeFeatureReader{status: workflows.FeatureStatus{
		State: workflows.FeatureAwaitChoice, WaitReason: "Which one?", Children: []workflows.FeatureChildState{{Status: "running"}, {Status: "ended"}},
	}}
	runner := &liveFeatureRunner{Temporal: temporal}
	read := func(want author.FeatureRunStatus) {
		t.Helper()
		if got, err := runner.FeatureStatus(t.Context(), "homelab", "HOME", "HOME-7"); err != nil || got != want {
			t.Fatalf("status = %+v, %v, want %+v", got, err, want)
		}
	}
	read(author.FeatureRunStatus{}) // no run
	temporal.info = run(t, enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, "")
	read(author.FeatureRunStatus{Open: true, WaitingForHuman: true, WaitReason: "Which one?", ActiveChildren: 1})
	temporal.err = errors.New("no worker answers")
	read(author.FeatureRunStatus{Open: true}) // the run stays in the portfolio
	temporal.info = run(t, enumspb.WORKFLOW_EXECUTION_STATUS_COMPLETED, "")
	read(author.FeatureRunStatus{})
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
	if _, ok := buildAuthorApplyPassActivities(roles.Config{}, nil, nil, nil).ItsaplanReconciler.(*liveItsaplanReconciler); !ok {
		t.Fatal("the flag is off, and itsaplan-reconcile does not run")
	}
	acts := buildAuthorApplyPassActivities(roles.Config{FactoryOrchestratorEnabled: true}, nil, nil, nil)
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
	body = `{"codex":{"windows":[{"name":"weekly","used_percent":24.5,"window_minutes":10080,"resets_at":"2027-01-02T00:00:00Z","expired":false}],"received_at":"a","resets_at":"b","shed_until":"c"}}`
	got, err = quota.QuotaPressure(t.Context())
	if q := got["codex"]; err != nil || len(q.Windows) != 1 || q.Windows[0].WindowMinutes != 10080 || q.Windows[0].UsedPercent != 24.5 || q.Windows[0].ResetsAt == "" || q.ReceivedAt != "a" || q.ResetsAt != "b" || q.ShedUntil != "c" {
		t.Fatalf("window pressure = %+v, %v", q, err)
	}
	body = ""
	if _, err := quota.QuotaPressure(t.Context()); err == nil {
		t.Fatal("no answer opened the quota gate")
	}
}

type fakeRefSHAReader struct {
	sha   string
	err   error
	calls int
	owner string
	repo  string
	ref   string
}

func (f *fakeRefSHAReader) GetRefSHA(_ context.Context, owner, repo, ref string) (string, error) {
	f.calls++
	f.owner, f.repo, f.ref = owner, repo, ref
	return f.sha, f.err
}

func TestLiveWorkItemRunnerStartsOneRunForEachRequest(t *testing.T) {
	const (
		open   = enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING
		closed = enumspb.WORKFLOW_EXECUTION_STATUS_COMPLETED
		tipSHA = "6215c67455d2164f6efe025cb746e069071bd85b"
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
			refs := &fakeRefSHAReader{sha: tipSHA}
			got, err := (&liveWorkItemRunner{Temporal: temporal, GitHub: refs}).StartWorkItem(t.Context(), in)
			if err != nil || got != tc.started || (len(temporal.started) == 1) != tc.execute {
				t.Fatalf("started = %t, %v, runs = %v", got, err, temporal.started)
			}
			if !tc.execute {
				if refs.calls != 0 {
					t.Fatalf("GetRefSHA called %d times when no run started", refs.calls)
				}
				return
			}
			if refs.calls != 1 || refs.owner != "o" || refs.repo != "r" || refs.ref != "refs/heads/main" {
				t.Fatalf("GetRefSHA = (%d, %q, %q, %q)", refs.calls, refs.owner, refs.repo, refs.ref)
			}
			item := temporal.lastIn.(workflows.WorkItemInput)
			if item.FeatureKey != "HOME-1" || item.BudgetRunID != "mine" || !item.BudgetEnabled || item.Branch != "factory/home-7" || item.AuthorTemplate == "" || item.BaseSHA != tipSHA {
				t.Fatalf("input = %+v", item)
			}
			if temporal.started[0] != workflows.WorkItemWorkflowID("homelab", "HOME", "HOME-7") || temporal.lastStartOpts.Memo[memoBudgetRun] != "mine" {
				t.Fatalf("options = %+v", temporal.lastStartOpts)
			}
		})
	}

	t.Run("missing or failing base SHA does not start workflow", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			gh   refSHAReader
		}{
			{"nil github", nil},
			{"github error", &fakeRefSHAReader{err: errors.New("boom")}},
			{"empty sha", &fakeRefSHAReader{sha: "   "}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				temporal := &fakeRunReader{}
				started, err := (&liveWorkItemRunner{Temporal: temporal, GitHub: tc.gh}).StartWorkItem(t.Context(), in)
				if err == nil || started || len(temporal.started) != 0 {
					t.Fatalf("started = %t, err = %v, runs = %v", started, err, temporal.started)
				}
			})
		}
	})

	temporal := &fakeRunReader{}
	runner := &liveWorkItemRunner{Temporal: temporal, GitHub: &fakeRefSHAReader{sha: tipSHA}}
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

// fakeUpdater is a singleton that answers its status and takes updates.
type fakeUpdater struct {
	fakeRunReader
	status  workflows.FactoryOrchestratorStatus
	updates []client.UpdateWorkflowOptions
	older   int // updates that the worker of the last version still refuses
}

func (f *fakeUpdater) QueryWorkflow(ctx context.Context, id, _, queryType string, _ ...any) (converter.EncodedValue, error) {
	if _, ok := ctx.Deadline(); !ok || id != workflows.FactoryOrchestratorWorkflowID("homelab") || queryType != workflows.QueryFactoryStatus {
		return nil, serviceerror.NewInvalidArgument("another query, or no deadline")
	}
	if f.info == nil {
		return nil, serviceerror.NewNotFound("no run")
	}
	payloads, err := converter.GetDefaultDataConverter().ToPayloads(f.status)
	return client.NewValue(payloads), err
}

func (f *fakeUpdater) UpdateWorkflow(_ context.Context, opts client.UpdateWorkflowOptions) (client.WorkflowUpdateHandle, error) {
	if f.info == nil {
		return nil, serviceerror.NewNotFound("no run")
	}
	f.updates = append(f.updates, opts)
	if len(f.updates) <= f.older {
		return refusedUpdate{}, nil
	}
	if req, ok := opts.Args[0].(workflows.FactoryConfigUpdate); ok {
		f.status.MaxActive = req.MaxActive
		f.status.Revision++
	}
	return fakeUpdate{ack: workflows.FeatureUpdateAck{Accepted: true}}, nil
}

type refusedUpdate struct{ client.WorkflowUpdateHandle }

func (refusedUpdate) Get(context.Context, any) error { return errors.New("unknown update") }

func TestSyncFactoryConfig(t *testing.T) {
	on := roles.Config{Role: roles.RoleAuthorRunner, FactoryOrchestratorEnabled: true}
	for name, tc := range map[string]struct {
		cfg    roles.Config
		status workflows.FactoryOrchestratorStatus
		closed bool
		older  int
		want   int // updates
	}{
		"an old limit":               {cfg: on, status: workflows.FactoryOrchestratorStatus{MaxActive: 4, Revision: 9}, want: 1},
		"the worker is still old":    {cfg: on, status: workflows.FactoryOrchestratorStatus{Revision: 9}, older: 2, want: 3},
		"the default":                {cfg: on, status: workflows.FactoryOrchestratorStatus{MaxActive: workflows.DefaultFactoryMaxActive}},
		"a pin of an operator":       {cfg: on, status: workflows.FactoryOrchestratorStatus{MaxActive: 3, MaxActivePinned: true}},
		"no run":                     {cfg: on, closed: true},
		"the orchestrator is off":    {cfg: roles.Config{Role: roles.RoleAuthorRunner}, status: workflows.FactoryOrchestratorStatus{MaxActive: 4}},
		"another role":               {cfg: roles.Config{Role: roles.RoleAuthorApply, FactoryOrchestratorEnabled: true}, status: workflows.FactoryOrchestratorStatus{MaxActive: 4}},
		"an update that never works": {cfg: on, status: workflows.FactoryOrchestratorStatus{MaxActive: 4}, older: 1000, want: factoryConfigTries},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeUpdater{status: tc.status, older: tc.older}
			if !tc.closed {
				f.info = run(t, enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, "")
			}
			keepFactoryConfig(t.Context(), f, tc.cfg, 0)
			if len(f.updates) != tc.want {
				t.Fatalf("%d updates, want %d", len(f.updates), tc.want)
			}
			if tc.want == 0 {
				return
			}
			got := f.updates[0]
			req := got.Args[0].(workflows.FactoryConfigUpdate)
			if got.WorkflowID != workflows.FactoryOrchestratorWorkflowID("homelab") || got.UpdateName != workflows.UpdateFactoryConfig || got.UpdateID != req.IdempotencyKey ||
				req.Operator != workflows.FactoryConfigReconciler || req.MaxActive != workflows.DefaultFactoryMaxActive || *req.ExpectedRevision != tc.status.Revision {
				t.Fatalf("update = %+v with %+v", got, req)
			}
		})
	}
}

func TestLivePerfWaker(t *testing.T) {
	f := &fakeUpdater{}
	waker := &livePerfWaker{Temporal: f}
	if err := waker.WakePerf(t.Context(), "homelab", "HOME", "run-1"); err == nil {
		t.Fatal("woke a perf orchestrator that does not run")
	}
	f.info = run(t, enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, "")
	if err := waker.WakePerf(t.Context(), "homelab", "HOME", "run-1"); err != nil {
		t.Fatal(err)
	}
	const key = "author-apply-perf-pool-run-1"
	want := workflows.HumanSteerUpdate{Operator: "jomcgi", IdempotencyKey: key, Action: "wake"}
	if got := f.updates[0]; got.WorkflowID != "perf-orchestrator/homelab/HOME" || got.UpdateName != workflows.UpdatePerfSteer || got.UpdateID != key || got.Args[0] != want {
		t.Fatalf("update = %+v", got)
	}
	f.older = 5
	if err := waker.WakePerf(t.Context(), "homelab", "HOME", "run-2"); err == nil {
		t.Fatal("a refused wake is no error")
	}
}
