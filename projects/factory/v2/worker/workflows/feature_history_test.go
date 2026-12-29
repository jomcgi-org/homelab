package workflows_test

import (
	"path/filepath"
	"testing"
	"time"

	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

// The history of a feature that adopts one sub-issue, gets its merge as a
// signal, verifies and closes. A change of the order of the commands needs
// workflow.GetVersion.
func TestFeatureGoldenHistoryReplay(t *testing.T) {
	path := filepath.Join("..", "testdata", "feature_workflow.json")
	replayer := worker.NewWorkflowReplayer()
	replayer.RegisterWorkflow(workflows.FeatureWorkflow)
	if err := replayer.ReplayWorkflowHistoryFromJSONFile(nil, path); err != nil {
		t.Fatal(err)
	}

	other := worker.NewWorkflowReplayer()
	other.RegisterWorkflowWithOptions(func(ctx workflow.Context, in workflows.FeatureInput) (workflows.FeatureResult, error) {
		if err := workflow.Sleep(ctx, time.Second); err != nil {
			return workflows.FeatureResult{}, err
		}
		return workflows.FeatureWorkflow(ctx, in)
	}, workflow.RegisterOptions{Name: "FeatureWorkflow"})
	if err := other.ReplayWorkflowHistoryFromJSONFile(nil, path); err == nil {
		t.Fatal("the replay accepted another order of commands")
	}
}
