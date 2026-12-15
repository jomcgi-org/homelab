package workflows_test

import (
	"path/filepath"
	"testing"
	"time"

	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

func TestScheduledPassGoldenHistoryReplay(t *testing.T) {
	replayer := worker.NewWorkflowReplayer()
	replayer.RegisterWorkflow(workflows.ScheduledPassWorkflow)

	path := filepath.Join("..", "testdata", "scheduled_pass_workflow.json")
	if err := replayer.ReplayWorkflowHistoryFromJSONFile(nil, path); err != nil {
		t.Fatalf("ScheduledPassWorkflow replay failed for %s: %v", path, err)
	}
}

func TestScheduledPassReplayDetectsUnexpectedMutation(t *testing.T) {
	mutated := func(ctx workflow.Context, in workflows.ScheduledPassInput) (workflows.ScheduledPassResult, error) {
		if err := workflow.Sleep(ctx, 5*time.Second); err != nil {
			return workflows.ScheduledPassResult{}, err
		}
		return workflows.ScheduledPassWorkflow(ctx, in)
	}

	replayer := worker.NewWorkflowReplayer()
	replayer.RegisterWorkflowWithOptions(mutated, workflow.RegisterOptions{
		Name: "ScheduledPassWorkflow",
	})

	path := filepath.Join("..", "testdata", "scheduled_pass_workflow.json")
	if err := replayer.ReplayWorkflowHistoryFromJSONFile(nil, path); err == nil {
		t.Fatal("expected WorkflowReplayer to reject nondeterministic mutation in ScheduledPassWorkflow")
	}
}
