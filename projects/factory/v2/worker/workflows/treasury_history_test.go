package workflows_test

import (
	"path/filepath"
	"testing"
	"time"

	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

// Captured from a Temporal dev server. InspectTreasury triggers a refill,
// QueryPacing reads it, and RequestFunds reclaims the shortfall for delivery.
// ClusterPressure wakes the next inspection before SignalTreasuryStop.
func TestTreasuryGoldenHistoryReplay(t *testing.T) {
	path := filepath.Join("..", "testdata", "treasury_workflow.json")
	replayer := worker.NewWorkflowReplayer()
	replayer.RegisterWorkflow(workflows.TreasuryWorkflow)
	if err := replayer.ReplayWorkflowHistoryFromJSONFile(nil, path); err != nil {
		t.Fatal(err)
	}
	changed := worker.NewWorkflowReplayer()
	changed.RegisterWorkflowWithOptions(func(ctx workflow.Context, in workflows.TreasuryInput) error {
		if err := workflow.Sleep(ctx, time.Second); err != nil {
			return err
		}
		return workflows.TreasuryWorkflow(ctx, in)
	}, workflow.RegisterOptions{Name: "TreasuryWorkflow"})
	if err := changed.ReplayWorkflowHistoryFromJSONFile(nil, path); err == nil {
		t.Fatal("replay accepted a timer before the inspection")
	}
}
