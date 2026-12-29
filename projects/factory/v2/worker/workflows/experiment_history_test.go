package workflows_test

import (
	"path/filepath"
	"testing"
	"time"

	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

// The history comes from a Temporal server. It has two explorers, a kept trial, a
// coordinate turn that aborts a turn, a plateau, the reclaim and the pull request.
// A change of the order of the commands needs workflow.GetVersion.
func TestExperimentGoldenHistoryReplay(t *testing.T) {
	path := filepath.Join("..", "testdata", "experiment_workflow.json")
	replayer := worker.NewWorkflowReplayer()
	replayer.RegisterWorkflow(workflows.ExperimentWorkflow)
	if err := replayer.ReplayWorkflowHistoryFromJSONFile(nil, path); err != nil {
		t.Fatal(err)
	}

	other := worker.NewWorkflowReplayer()
	other.RegisterWorkflowWithOptions(func(ctx workflow.Context, in workflows.ExperimentInput) (workflows.ExperimentResult, error) {
		if err := workflow.Sleep(ctx, time.Second); err != nil {
			return workflows.ExperimentResult{}, err
		}
		return workflows.ExperimentWorkflow(ctx, in)
	}, workflow.RegisterOptions{Name: "ExperimentWorkflow"})
	if err := other.ReplayWorkflowHistoryFromJSONFile(nil, path); err == nil {
		t.Fatal("the replay accepted another order of commands")
	}
}
