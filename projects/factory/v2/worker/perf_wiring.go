// invariant: HOME-2822-1

package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

// memoExperiment has the author.ExperimentRun of a run. ContinueAsNew keeps it.
const memoExperiment = "experiment"

// experimentStart gives each start of an experiment its workflow ID, which is the
// same for the perf orchestrator and for an operator. Temporal refuses the second
// one while the first one is open, so no check before the start can be too old.
func experimentStart(in workflows.ExperimentInput, runKey string) client.StartWorkflowOptions {
	return client.StartWorkflowOptions{
		ID:                                       workflows.ExperimentWorkflowID(in.Binding),
		TaskQueue:                                string(roles.RoleAuthorRunner),
		WorkflowIDReusePolicy:                    enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
		WorkflowIDConflictPolicy:                 enumspb.WORKFLOW_ID_CONFLICT_POLICY_FAIL,
		WorkflowExecutionErrorWhenAlreadyStarted: true,
		Memo: map[string]any{memoBudgetRun: runKey, memoExperiment: author.ExperimentRun{
			IssueKey: in.IssueKey, IssueID: in.IssueID, ContractPath: in.ContractPath, BaselineSHA: in.BaselineSHA,
		}},
	}
}

// latestExperiment reads the open experiment, or the last one, or nil.
func latestExperiment(ctx context.Context, temporal workflowDescriber, binding string) (*author.ExperimentRun, error) {
	id := workflows.ExperimentWorkflowID(binding)
	res, err := temporal.DescribeWorkflowExecution(ctx, id, "")
	var notFound *serviceerror.NotFound
	if errors.As(err, &notFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", id, err)
	}
	info := res.GetWorkflowExecutionInfo()
	run := author.ExperimentRun{Open: info.GetStatus() == enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, RunID: info.GetExecution().GetRunId(), StartedAt: info.GetStartTime().AsTime()}
	for name, out := range map[string]any{memoBudgetRun: &run.RunKey, memoExperiment: &run} {
		field := info.GetMemo().GetFields()[name]
		if field == nil {
			return nil, fmt.Errorf("%s has no memo %q", id, name)
		}
		if err := converter.GetDefaultDataConverter().FromPayload(field, out); err != nil {
			return nil, fmt.Errorf("read the memo of %s: %w", id, err)
		}
	}
	return &run, nil
}

// liveExperimentRunner gives author-apply the runs of the experiments.
type liveExperimentRunner struct {
	Temporal workflowStarter
}

var _ author.ExperimentRunner = (*liveExperimentRunner)(nil)

func (r *liveExperimentRunner) LatestExperiment(ctx context.Context, binding string) (*author.ExperimentRun, error) {
	describer, can := r.Temporal.(workflowDescriber)
	if !can {
		return nil, errors.New("the Temporal client cannot read a workflow")
	}
	return latestExperiment(ctx, describer, binding)
}

// ExperimentEnd asks a closed run for its end. A run that cannot answer, such as
// one that an operator terminated, has no outcome, and Detail says why.
func (r *liveExperimentRunner) ExperimentEnd(ctx context.Context, binding, runID string) (*author.ExperimentEnd, error) {
	temporal, can := r.Temporal.(workflowReader)
	if !can {
		return nil, errors.New("the Temporal client cannot query a workflow")
	}
	id := workflows.ExperimentWorkflowID(binding)
	value, err := temporal.QueryWorkflow(ctx, id, runID, workflows.QueryExperimentStatus)
	var (
		notFound *serviceerror.NotFound
		notReady *serviceerror.WorkflowNotReady
		failed   *serviceerror.QueryFailed
	)
	if errors.As(err, &notFound) || errors.As(err, &notReady) || errors.As(err, &failed) {
		return &author.ExperimentEnd{Detail: "the closed run does not give its outcome: " + err.Error()}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("query %s: %w", id, err)
	}
	var status workflows.ExperimentStatus
	if err := value.Get(&status); err != nil {
		return nil, fmt.Errorf("decode the state of %s: %w", id, err)
	}
	if end := status.Ended; end != nil {
		return &author.ExperimentEnd{Outcome: end.Outcome, Detail: end.Detail, Trials: end.Trials, PRNumber: end.PRNumber}, nil
	}
	return &author.ExperimentEnd{Outcome: status.Reason, Trials: status.Trials}, nil
}

func (r *liveExperimentRunner) StartExperiment(ctx context.Context, in author.ExperimentStart) (*author.ExperimentRun, error) {
	mine := func() (*author.ExperimentRun, error) {
		run, err := r.LatestExperiment(ctx, in.Binding)
		if err != nil || run == nil || in.RunKey == "" || run.RunKey != in.RunKey {
			return nil, err
		}
		return run, nil
	}
	if run, err := mine(); err != nil || run != nil {
		return run, err
	}
	input := workflows.ExperimentInput{
		Binding: in.Binding, Project: in.Project, IssueKey: in.IssueKey, IssueID: in.IssueID, Repository: in.Repository, BaseRef: in.BaseRef,
		ContractPath: in.ContractPath, BaselineSHA: in.BaselineSHA, EvaluatorTemplate: in.EvaluatorTemplate,
		BudgetPool: in.BudgetPool, PerfWorkflowID: in.PerfWorkflowID, ReplayEvaluatorTemplate: in.ReplayEvaluatorTemplate,
	}
	options := experimentStart(input, in.RunKey)
	_, err := r.Temporal.ExecuteWorkflow(ctx, options, workflows.ExperimentWorkflow, input)
	var already *serviceerror.WorkflowExecutionAlreadyStarted
	if errors.As(err, &already) {
		return mine() // an operator or an attempt with a lost reply was first
	}
	if err != nil {
		return nil, fmt.Errorf("start %s: %w", options.ID, err)
	}
	return &author.ExperimentRun{
		Open: true, RunKey: in.RunKey, IssueKey: in.IssueKey, IssueID: in.IssueID, ContractPath: in.ContractPath, BaselineSHA: in.BaselineSHA,
	}, nil
}

func (r *liveExperimentRunner) StopExperiment(ctx context.Context, binding, issueKey, requestedBy, reason string) error {
	return signalOpen(ctx, r.Temporal, workflows.ExperimentWorkflowID(binding),
		workflows.SignalExperimentStop, workflows.ExperimentStopSignal{IssueKey: issueKey, RequestedBy: requestedBy, Reason: reason})
}

func (r *liveExperimentRunner) RunningExperiments(ctx context.Context) (int64, error) {
	counter, can := r.Temporal.(workflowCounter)
	if !can {
		return 0, errors.New("the Temporal client cannot count workflows")
	}
	res, err := counter.CountWorkflow(ctx, &workflowservice.CountWorkflowExecutionsRequest{Query: runningExperiments})
	if err != nil {
		return 0, fmt.Errorf("count the running experiments: %w", err)
	}
	return res.GetCount(), nil
}

const (
	openDeliveryRuns = `(WorkflowType = 'FeatureWorkflow' OR WorkflowType = 'WorkItemWorkflow') AND ExecutionStatus = 'Running'`
	deliveryRunPage  = 100
	deliveryRunPages = 5
)

// workflowReader is the part of the Temporal client that liveRunLister uses.
type workflowReader interface {
	workflowDescriber
	ListWorkflow(ctx context.Context, request *workflowservice.ListWorkflowExecutionsRequest) (*workflowservice.ListWorkflowExecutionsResponse, error)
	QueryWorkflow(ctx context.Context, workflowID, runID, queryType string, args ...any) (converter.EncodedValue, error)
}

// liveRunLister gives author-apply the delivery runs that are open now.
type liveRunLister struct {
	Temporal workflowStarter
}

var _ author.RunLister = (*liveRunLister)(nil)

func (r *liveRunLister) OpenRuns(ctx context.Context, factoryWorkflowID string) ([]author.PortfolioRun, error) {
	temporal, can := r.Temporal.(workflowReader)
	if !can {
		return nil, errors.New("the Temporal client cannot list workflows")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var runs []author.PortfolioRun
	type featureRun struct {
		index int
		id    string
	}
	var features []featureRun
	request := &workflowservice.ListWorkflowExecutionsRequest{Query: openDeliveryRuns, PageSize: deliveryRunPage}
	for page := 0; ; page++ {
		if page == deliveryRunPages {
			return nil, fmt.Errorf("more than %d delivery runs are open", deliveryRunPages*deliveryRunPage)
		}
		res, err := temporal.ListWorkflow(ctx, request)
		if err != nil {
			return nil, fmt.Errorf("list the open runs: %w", err)
		}
		for _, info := range res.GetExecutions() {
			id := info.GetExecution().GetWorkflowId()
			run := author.PortfolioRun{IssueKey: id[strings.LastIndex(id, "/")+1:], Kind: author.OutcomePR}
			switch {
			case strings.HasPrefix(id, "feature/"):
				run.Kind = author.OutcomeFeature
				features = append(features, featureRun{len(runs), id})
			case !strings.HasPrefix(id, "wi/"):
				return nil, fmt.Errorf("the open run %q has no issue in its ID", id)
			}
			runs = append(runs, run)
		}
		if request.NextPageToken = res.GetNextPageToken(); len(request.NextPageToken) == 0 {
			break
		}
	}
	known, open, err := factoryRuns(ctx, temporal, factoryWorkflowID)
	if err != nil {
		return nil, err
	}
	for _, run := range known {
		at := slices.IndexFunc(runs, func(o author.PortfolioRun) bool {
			return o.IssueKey == run.IssueKey && (run.Kind == "" || o.Kind == run.Kind)
		})
		if at >= 0 {
			runs[at].Areas = append(runs[at].Areas, run.Areas...)
		} else if open {
			// The list of Temporal is a little late, so it can miss a new run.
			runs = append(runs, run)
		}
	}
	// Finish the required reads first. A slow feature can then use up the
	// deadline without losing the list. Keep the feature for the same-issue
	// gate and its children. An unanswered query keeps its own areas busy.
	for _, f := range features {
		if ctx.Err() != nil {
			break
		}
		if status, err := queryFeature(ctx, r.Temporal, f.id); err == nil {
			runs[f.index].WaitingForHuman, runs[f.index].ActiveChildren = status.WaitingForHuman(), status.ActiveChildren()
		}
	}
	return runs, nil
}

// factoryRuns reads the runs that the factory orchestrator started, with the areas
// of its intents. Its runs go on after it stops, so the state of a closed one also
// has areas. Without a factory orchestrator there are none.
func factoryRuns(ctx context.Context, temporal workflowReader, id string) (runs []author.PortfolioRun, open bool, err error) {
	if id == "" {
		return nil, false, nil
	}
	res, err := temporal.DescribeWorkflowExecution(ctx, id, "")
	var notFound *serviceerror.NotFound
	if errors.As(err, &notFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read %s: %w", id, err)
	}
	info := res.GetWorkflowExecutionInfo()
	value, err := temporal.QueryWorkflow(ctx, id, info.GetExecution().GetRunId(), workflows.QueryFactoryStatus)
	if err != nil {
		return nil, false, fmt.Errorf("query %s: %w", id, err)
	}
	var status workflows.FactoryOrchestratorStatus
	if err := value.Get(&status); err != nil {
		return nil, false, fmt.Errorf("decode the state of %s: %w", id, err)
	}
	return status.Active, info.GetStatus() == enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, nil
}

// parsePerfContract gives the perf orchestrator its view of a contract. The
// evaluator reads the same file with the same parser.
func parsePerfContract(raw []byte) (author.PerfContract, error) {
	c, err := experiment.ParseContract(raw)
	if err != nil {
		return author.PerfContract{}, err
	}
	return author.PerfContract{
		IssueKey: c.IssueKey, TargetArea: c.TargetArea, BudgetUnits: uint64(c.Execution.BudgetMicrodollars), Metric: c.BenchmarkGate.Metric,
		Direction: c.BenchmarkGate.Direction, MinDeltaPct: c.BenchmarkGate.MinDeltaPct, TargetValue: c.BenchmarkGate.TargetValue,
		BrokerReplay: c.Evaluator.IsBrokerReplay(),
	}, nil
}
