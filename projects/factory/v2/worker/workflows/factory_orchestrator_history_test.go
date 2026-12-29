package workflows_test

import (
	"path/filepath"
	"testing"
	"time"

	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

// The history of a singleton that starts a feature, gets its end as a signal
// and stops. The singleton lives through each rollout, so a change of the order
// of its commands needs workflow.GetVersion.
func TestFactoryOrchestratorGoldenHistoryReplay(t *testing.T) {
	path := filepath.Join("..", "testdata", "factory_orchestrator_workflow.json")
	replayer := worker.NewWorkflowReplayer()
	replayer.RegisterWorkflow(workflows.FactoryOrchestratorWorkflow)
	if err := replayer.ReplayWorkflowHistoryFromJSONFile(nil, path); err != nil {
		t.Fatal(err)
	}

	other := worker.NewWorkflowReplayer()
	other.RegisterWorkflowWithOptions(func(ctx workflow.Context, in workflows.FactoryOrchestratorInput) (workflows.FactoryOrchestratorResult, error) {
		if err := workflow.Sleep(ctx, time.Second); err != nil {
			return workflows.FactoryOrchestratorResult{}, err
		}
		return workflows.FactoryOrchestratorWorkflow(ctx, in)
	}, workflow.RegisterOptions{Name: "FactoryOrchestratorWorkflow"})
	if err := other.ReplayWorkflowHistoryFromJSONFile(nil, path); err == nil {
		t.Fatal("the replay accepted another order of commands")
	}
}
