package workflows_test

import (
	"path/filepath"
	"testing"
	"time"

	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

// The history comes from a Temporal server. The singleton starts an experiment,
// asks the factory orchestrator for budget, gets the plateau as a signal, takes an
// update and stops with a parked actor. It lives through each rollout, so a
// change of the order of its commands needs workflow.GetVersion.
func TestPerfOrchestratorGoldenHistoryReplay(t *testing.T) {
	path := filepath.Join("..", "testdata", "perf_orchestrator_workflow.json")
	replayer := worker.NewWorkflowReplayer()
	replayer.RegisterWorkflow(workflows.PerfOrchestratorWorkflow)
	if err := replayer.ReplayWorkflowHistoryFromJSONFile(nil, path); err != nil {
		t.Fatal(err)
	}

	other := worker.NewWorkflowReplayer()
	other.RegisterWorkflowWithOptions(func(ctx workflow.Context, in workflows.PerfOrchestratorInput) (workflows.PerfOrchestratorResult, error) {
		if err := workflow.Sleep(ctx, time.Second); err != nil {
			return workflows.PerfOrchestratorResult{}, err
		}
		return workflows.PerfOrchestratorWorkflow(ctx, in)
	}, workflow.RegisterOptions{Name: "PerfOrchestratorWorkflow"})
	if err := other.ReplayWorkflowHistoryFromJSONFile(nil, path); err == nil {
		t.Fatal("the replay accepted another order of commands")
	}
}
