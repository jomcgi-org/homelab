package workflows_test

import (
	"path/filepath"
	"testing"
	"time"

	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

func TestGoldenHistoryReplayDeterminism(t *testing.T) {
	replayer := worker.NewWorkflowReplayer()
	replayer.RegisterWorkflow(workflows.PRReviewWorkflow)
	replayer.RegisterWorkflow(workflows.WorkItemWorkflow)
	replayer.RegisterWorkflow(workflows.ScheduledPassWorkflow)
	replayer.RegisterWorkflow(workflows.PilotTurnWorkflow)

	goldenFiles := []string{
		"pr_review_workflow.json",
		// An open run of an older worker. It reviews one input twice, and a late
		// webhook cancels its turn. It does not pause after two stale rounds, and
		// reads no updated_at. The current code does each of these another way.
		"pr_review_open_run.json",
		"work_item_workflow.json",
		// An open run of an older worker, with answers of the current author-apply.
		// The run goes on after a publish that a person must look at. It starts a
		// round over the cap and over a commit of a person, and queues the PR
		// after a stop. The current code does each of these another way.
		"work_item_open_run.json",
		"scheduled_pass_workflow.json",
		// An open run of an older worker. It does not sweep, a cancel does not stop
		// its turn, and it frees its worker after the apply. The current code does
		// each of these another way.
		"scheduled_pass_open_run.json",
		// An open run of an older worker that a person cancels in Temporal. It
		// revokes its grant in the task of the cancel. The current code waits for
		// the turn to end first.
		"scheduled_pass_temporal_cancel.json",
		// The model commits its bundle at the time of the cancel, and the run
		// applies it. The test environment cannot give this order.
		"scheduled_pass_commit_with_cancel.json",
		"pilot_turn_workflow.json",
	}

	for _, name := range goldenFiles {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join("..", "testdata", name)
			if err := replayer.ReplayWorkflowHistoryFromJSONFile(nil, path); err != nil {
				t.Fatalf("replay failed for %s: %v", path, err)
			}
		})
	}
}

func TestWorkflowReplayerDetectsNondeterminism(t *testing.T) {
	// Register a mutated ScheduledPassWorkflow that inserts an unexpected timer
	// before calling ExecuteScheduledPass; replay of the golden history must fail.
	brokenScheduledPass := func(ctx workflow.Context, in workflows.ScheduledPassInput) (workflows.ScheduledPassResult, error) {
		if err := workflow.Sleep(ctx, time.Second); err != nil {
			return workflows.ScheduledPassResult{}, err
		}
		return workflows.ScheduledPassWorkflow(ctx, in)
	}

	replayer := worker.NewWorkflowReplayer()
	replayer.RegisterWorkflowWithOptions(brokenScheduledPass, workflow.RegisterOptions{
		Name: "ScheduledPassWorkflow",
	})

	path := filepath.Join("..", "testdata", "scheduled_pass_workflow.json")
	if err := replayer.ReplayWorkflowHistoryFromJSONFile(nil, path); err == nil {
		t.Fatal("expected WorkflowReplayer to detect nondeterministic change in ScheduledPassWorkflow")
	}
}
