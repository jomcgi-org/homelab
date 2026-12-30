package main

import (
	"context"
	"errors"
	"fmt"

	"go.temporal.io/api/workflowservice/v1"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

// liveExperimentRunner gives author-apply the runs of the experiments.
type liveExperimentRunner struct {
	Temporal workflowStarter
}

var _ author.ExperimentRunner = (*liveExperimentRunner)(nil)

func (r *liveExperimentRunner) StartExperiment(ctx context.Context, in author.ExperimentStart) (bool, error) {
	id := workflows.ExperimentWorkflowID(in.Binding, in.Project, in.IssueKey)
	return startOnce(ctx, r.Temporal, id, in.RunKey, workflows.ExperimentWorkflow, workflows.ExperimentInput{
		Binding: in.Binding, Project: in.Project, IssueKey: in.IssueKey, IssueID: in.IssueID, Repository: in.Repository, BaseRef: in.BaseRef,
		ContractPath: in.ContractPath, BaselineSHA: in.BaselineSHA, EvaluatorTemplate: in.EvaluatorTemplate,
		BudgetPool: in.BudgetPool, PerfWorkflowID: in.PerfWorkflowID,
	})
}

func (r *liveExperimentRunner) StopExperiment(ctx context.Context, binding, project, issueKey, requestedBy, reason string) error {
	return signalOpen(ctx, r.Temporal, workflows.ExperimentWorkflowID(binding, project, issueKey),
		workflows.SignalExperimentStop, workflows.ExperimentStopSignal{RequestedBy: requestedBy, Reason: reason})
}

func (r *liveExperimentRunner) ExperimentRun(ctx context.Context, binding, project, issueKey string) (bool, string, error) {
	open, runKey, _, err := latestRun(ctx, r.Temporal, workflows.ExperimentWorkflowID(binding, project, issueKey))
	return open, runKey, err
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
	}, nil
}
