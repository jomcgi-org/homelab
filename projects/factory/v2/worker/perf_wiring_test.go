// invariant: HOME-2822-1

package main

import (
	"context"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	workflowpb "go.temporal.io/api/workflow/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

func TestLiveExperimentRunner(t *testing.T) {
	temporal := &fakeExperimentClient{runs: 2}
	runner := &liveExperimentRunner{Temporal: temporal}
	in := author.ExperimentStart{
		Binding: "homelab", Project: "HOME", IssueKey: "HOME-7", IssueID: 7, Repository: "o/r", BaseRef: "main", ContractPath: "projects/a/experiment.yaml",
		BaselineSHA: strings.Repeat("a", 40), EvaluatorTemplate: "evaluator", ReplayEvaluatorTemplate: "replay", BudgetPool: author.PerfPool, PerfWorkflowID: "perf-orchestrator/homelab/HOME", RunKey: "mine",
	}
	want := author.ExperimentRun{Open: true, RunKey: "mine", IssueKey: "HOME-7", IssueID: 7, ContractPath: in.ContractPath, BaselineSHA: in.BaselineSHA}
	if got, err := runner.LatestExperiment(t.Context(), "homelab"); err != nil || got != nil {
		t.Fatalf("no run = %+v, %v", got, err)
	}
	if run, err := runner.StartExperiment(t.Context(), in); err != nil || run == nil || *run != want || temporal.started[0] != "exp/homelab" {
		t.Fatalf("run = %+v, %v, %v", run, err, temporal.started)
	}
	got := temporal.lastIn.(workflows.ExperimentInput)
	if got.ExplorerCLI != "" || got.ExplorerModel != "" || got.ExplorerTemplate != "" {
		t.Fatalf("perf overrides the explorer settings: %+v", got)
	}
	if got.BudgetPool != author.PerfPool || got.PerfWorkflowID != in.PerfWorkflowID || got.BaselineSHA != in.BaselineSHA || got.ContractPath != in.ContractPath ||
		got.IssueKey != "HOME-7" || got.IssueID != 7 || got.EvaluatorTemplate != "evaluator" || got.ReplayEvaluatorTemplate != "replay" || temporal.lastStartOpts.TaskQueue != string(roles.RoleAuthorRunner) {
		t.Fatalf("input = %+v", got)
	}

	// The memo of the start gives the run back, with the baseline that it had.
	memo := temporal.lastStartOpts.Memo
	temporal.info = experimentInfo(t, enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, memo[memoBudgetRun].(string), memo[memoExperiment].(author.ExperimentRun))
	want.StartedAt, want.RunID = temporal.info.GetStartTime().AsTime(), "run-1"
	retry := in
	retry.BaselineSHA = strings.Repeat("b", 40)
	if run, err := runner.StartExperiment(t.Context(), retry); err != nil || run == nil || *run != want || len(temporal.started) != 1 {
		t.Fatalf("a retry of the same start = %+v, %v, %v", run, err, temporal.started)
	}
	temporal.already = map[string]bool{"exp/homelab": true}
	other := in
	other.IssueKey, other.RunKey = "HOME-8", "other"
	if run, err := runner.StartExperiment(t.Context(), other); err != nil || run != nil || len(temporal.started) != 1 {
		t.Fatalf("a start next to an open experiment = %+v, %v", run, err)
	}
	if err := runner.StopExperiment(t.Context(), "homelab", "HOME-7", "perf orchestrator", "r"); err != nil || len(temporal.stops) != 2 ||
		temporal.stops[1] != (workflows.ExperimentStopSignal{IssueKey: "HOME-7", RequestedBy: "perf orchestrator", Reason: "r"}) {
		t.Fatalf("stops = %v, %v", temporal.stops, err)
	}
	if n, err := runner.RunningExperiments(t.Context()); err != nil || n != 2 || temporal.query != runningExperiments {
		t.Fatalf("running = %d, %v, query = %s", n, err, temporal.query)
	}

	temporal.info = nil
	if err := runner.StopExperiment(t.Context(), "homelab", "HOME-7", "perf orchestrator", "r"); err != nil {
		t.Fatal(err)
	}
}

func TestExperimentEnd(t *testing.T) {
	stale := &workflows.PerfExperimentCompletedSignal{Outcome: workflows.ExperimentEvaluatorStale, Detail: "d", Trials: 1, PRNumber: 2}
	for name, tc := range map[string]struct {
		status workflows.ExperimentStatus
		err    error
		want   author.ExperimentEnd
		fails  bool
	}{
		"the end that it reported":  {status: workflows.ExperimentStatus{Reason: "plateau", Ended: stale}, want: author.ExperimentEnd{Outcome: "evaluator_stale", Detail: "d", Trials: 1, PRNumber: 2}},
		"only the end of its loop":  {status: workflows.ExperimentStatus{Reason: "plateau", Trials: 4}, want: author.ExperimentEnd{Outcome: "plateau", Trials: 4}},
		"a run without a task":      {err: serviceerror.NewWorkflowNotReady("no task"), want: author.ExperimentEnd{Detail: "the closed run does not give its outcome: no task"}},
		"a history that is deleted": {err: serviceerror.NewNotFound("gone"), want: author.ExperimentEnd{Detail: "the closed run does not give its outcome: gone"}},
		"a replay that fails":       {err: serviceerror.NewQueryFailed("replay"), want: author.ExperimentEnd{Detail: "the closed run does not give its outcome: replay"}},
		"an outage":                 {err: errors.New("down"), fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeExperimentClient{status: tc.status, queryErr: tc.err}
			got, err := (&liveExperimentRunner{Temporal: f}).ExperimentEnd(t.Context(), "homelab", "run-1")
			if (err != nil) != tc.fails || (err == nil && *got != tc.want) {
				t.Fatalf("end = %+v, %v, want %+v", got, err, tc.want)
			}
		})
	}
}

// lockedTemporal keeps one open run of a workflow ID, as Temporal does. Its count
// is always late, and all starts wait for each other after they read it.
type lockedTemporal struct {
	fakeExperimentClient
	mu    sync.Mutex
	open  map[string]bool
	ready sync.WaitGroup
}

func (l *lockedTemporal) ExecuteWorkflow(_ context.Context, opts client.StartWorkflowOptions, _ any, _ ...any) (client.WorkflowRun, error) {
	l.ready.Done()
	l.ready.Wait()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.open[opts.ID] {
		return nil, serviceerror.NewWorkflowExecutionAlreadyStarted("already started", "", "")
	}
	l.open[opts.ID] = true
	return fakeRun{}, nil
}

// The perf orchestrator and two operators start experiments of three issues at the
// same time. Each of them saw no open experiment, and only one starts.
func TestOneExperimentStartsAtATime(t *testing.T) {
	temporal := &lockedTemporal{open: map[string]bool{}}
	temporal.ready.Add(3)
	started := make(chan bool, 3)
	go func() {
		run, err := (&liveExperimentRunner{Temporal: temporal}).StartExperiment(t.Context(), author.ExperimentStart{Binding: experimentBinding, Project: "HOME", IssueKey: "HOME-1", RunKey: "r"})
		if err != nil {
			t.Error(err)
		}
		started <- run != nil
	}()
	for _, issue := range []string{"HOME-2", "HOME-3"} {
		go func() {
			err := experimentCLI{stdout: io.Discard}.startWorkflow(t.Context(), temporal, workflows.ExperimentInput{Binding: experimentBinding, Project: "HOME", IssueKey: issue})
			if err != nil && !strings.Contains(err.Error(), "another experiment runs already") {
				t.Error(err)
			}
			started <- err == nil
		}()
	}
	n := 0
	for range 3 {
		if <-started {
			n++
		}
	}
	if n != 1 || len(temporal.open) != 1 {
		t.Fatalf("%d experiments started: %v", n, temporal.open)
	}
}

func TestLiveRunLister(t *testing.T) {
	const factory = "factory-orchestrator/homelab"
	temporal := &fakeExperimentClient{pages: [][]string{{"feature/homelab/HOME/HOME-1", "wi/homelab/HOME/HOME-2"}, {"wi/homelab/HOME/HOME-3"}}}
	lister := &liveRunLister{Temporal: temporal}
	list := func(want ...author.PortfolioRun) {
		t.Helper()
		if runs, err := lister.OpenRuns(t.Context(), factory); err != nil || !reflect.DeepEqual(runs, want) {
			t.Fatalf("runs = %+v, %v, want %+v", runs, err, want)
		}
	}
	one, two, three := author.PortfolioRun{IssueKey: "HOME-1", Kind: author.OutcomeFeature}, author.PortfolioRun{IssueKey: "HOME-2", Kind: author.OutcomePR}, author.PortfolioRun{IssueKey: "HOME-3", Kind: author.OutcomePR}
	list(one, two, three) // no factory orchestrator
	if !slices.Equal(temporal.lists, []string{openDeliveryRuns, openDeliveryRuns}) {
		t.Fatalf("queries = %v", temporal.lists)
	}

	// The areas of the start intents come from the factory orchestrator. It also has
	// a run that the list does not have yet, but only while it is open.
	fresh := author.PortfolioRun{IssueKey: "HOME-9", Kind: author.OutcomeFeature, Areas: []string{"projects/z"}}
	temporal.factory.Active = []author.PortfolioRun{{IssueKey: "HOME-3", Areas: []string{"projects/a"}}, fresh}
	temporal.info = &workflowpb.WorkflowExecutionInfo{Execution: &commonpb.WorkflowExecution{RunId: "run-1"}, Status: enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING}
	three.Areas = []string{"projects/a"}
	list(one, two, three, fresh)
	temporal.info.Status = enumspb.WORKFLOW_EXECUTION_STATUS_COMPLETED
	list(one, two, three)

	for name, fail := range map[string]func(f *fakeExperimentClient){
		"the list fails":         func(f *fakeExperimentClient) { f.countErr = errors.New("down") },
		"the query fails":        func(f *fakeExperimentClient) { f.queryErr = errors.New("down") },
		"the list is too long":   func(f *fakeExperimentClient) { f.endless = true },
		"an ID without an issue": func(f *fakeExperimentClient) { f.pages = [][]string{{"other"}} },
	} {
		f := &fakeExperimentClient{fakeRunReader: fakeRunReader{info: temporal.info}}
		fail(f)
		if runs, err := (&liveRunLister{Temporal: f}).OpenRuns(t.Context(), factory); err == nil {
			t.Errorf("%s: runs = %+v", name, runs)
		}
	}
}

type perfDeliveryClient struct {
	fakeExperimentClient
	feature fakeFeatureReader
}

func (f *perfDeliveryClient) QueryWorkflow(ctx context.Context, id, runID, query string, args ...any) (converter.EncodedValue, error) {
	if query == workflows.QueryFeatureStatus {
		return f.feature.QueryWorkflow(ctx, id, runID, query, args...)
	}
	return f.fakeExperimentClient.QueryWorkflow(ctx, id, runID, query, args...)
}

func TestPerfDeliveryFeatureStatus(t *testing.T) {
	for name, tc := range map[string]struct {
		status   workflows.FeatureStatus
		err      error
		waiting  bool
		children int
	}{
		"idle":         {status: workflows.FeatureStatus{State: workflows.FeatureAwaitChoice}, waiting: true},
		"child runs":   {status: workflows.FeatureStatus{State: workflows.FeatureAwaitChoice, Children: []workflows.FeatureChildState{{Status: "running"}}}, waiting: true, children: 1},
		"answered":     {status: workflows.FeatureStatus{State: workflows.FeatureAwaitChoice, Answered: true}},
		"active":       {status: workflows.FeatureStatus{State: workflows.FeatureExecute}},
		"query failed": {err: errors.New("no answer")},
	} {
		t.Run(name, func(t *testing.T) {
			f := &perfDeliveryClient{feature: fakeFeatureReader{status: tc.status, err: tc.err}}
			f.info = run(t, enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, "")
			f.info.Execution = &commonpb.WorkflowExecution{RunId: "run-1"}
			f.pages = [][]string{{"feature/homelab/HOME/HOME-7", "wi/homelab/HOME/HOME-8"}}
			// The factory last saw an idle feature. Its areas still count when
			// the feature is active again or the query fails.
			f.factory.Active = []author.PortfolioRun{{IssueKey: "HOME-7", Kind: author.OutcomeFeature, WaitingForHuman: true, Areas: []string{"projects/a"}}}
			runs, err := (&liveRunLister{Temporal: f}).OpenRuns(t.Context(), "factory-orchestrator/homelab")
			want := []author.PortfolioRun{
				{IssueKey: "HOME-7", Kind: author.OutcomeFeature, WaitingForHuman: tc.waiting, ActiveChildren: tc.children, Areas: []string{"projects/a"}},
				{IssueKey: "HOME-8", Kind: author.OutcomePR},
			}
			if err != nil || !reflect.DeepEqual(runs, want) {
				t.Fatalf("runs = %+v, %v, want %+v", runs, err, want)
			}
		})
	}
}

func TestParsePerfContract(t *testing.T) {
	raw := pilotContract(t)
	c, err := parsePerfContract([]byte(raw))
	if err != nil || c.IssueKey != "HOME-2827" || c.TargetArea == "" || c.BudgetUnits != 15_000_000 || c.Metric == "" || c.Direction == "" || c.MinDeltaPct <= 0 {
		t.Fatalf("contract = %+v, %v", c, err)
	}
	if _, err := parsePerfContract([]byte(raw + "extra: 1\n")); err == nil {
		t.Fatal("accepted an unknown field")
	}
}
