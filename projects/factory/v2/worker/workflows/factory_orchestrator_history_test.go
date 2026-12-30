package workflows_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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

// An older worker leaves the signal of a waiting feature in its channel, and its
// timer goes on. The new code must replay that without another command.
func TestFactoryOrchestratorReplaysAnUnreadWaitingSignal(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "testdata", "factory_orchestrator_workflow.json"))
	if err != nil {
		t.Fatal(err)
	}
	var history struct {
		Events []map[string]any `json:"events"`
	}
	if err := json.Unmarshal(raw, &history); err != nil {
		t.Fatal(err)
	}
	// The end of the feature comes while the timer runs. The other signal and its
	// workflow task, which has no command, go in front of it.
	at := 0
	for i, e := range history.Events {
		if at == 0 && e["eventType"] == "EVENT_TYPE_WORKFLOW_EXECUTION_SIGNALED" {
			at = i
		}
	}
	if at == 0 || history.Events[at-1]["eventType"] != "EVENT_TYPE_TIMER_STARTED" {
		t.Fatalf("the first signal is event %d", at+1)
	}
	copied, err := json.Marshal(history.Events[at : at+4])
	if err != nil {
		t.Fatal(err)
	}
	var added []map[string]any
	if err := json.Unmarshal(copied, &added); err != nil {
		t.Fatal(err)
	}
	added[0]["workflowExecutionSignaledEventAttributes"].(map[string]any)["signalName"] = workflows.SignalFactoryFeatureWaiting
	for _, e := range history.Events[at:] {
		shiftEventIDs(t, e, at+1, len(added))
	}
	history.Events = append(history.Events[:at:at], append(added, history.Events[at:]...)...)
	if raw, err = json.Marshal(history); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "history.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	replayer := worker.NewWorkflowReplayer()
	replayer.RegisterWorkflow(workflows.FactoryOrchestratorWorkflow)
	if err := replayer.ReplayWorkflowHistoryFromJSONFile(nil, path); err != nil {
		t.Fatal(err)
	}
}

// shiftEventIDs adds by to each event ID in v that is from or later.
func shiftEventIDs(t *testing.T, v map[string]any, from, by int) {
	t.Helper()
	for key, value := range v {
		switch value := value.(type) {
		case map[string]any:
			shiftEventIDs(t, value, from, by)
		case string:
			// The SDK names an activity and a timer after an event ID.
			if !strings.HasSuffix(strings.ToLower(key), "eventid") && key != "activityId" && key != "timerId" {
				continue
			}
			id, err := strconv.Atoi(value)
			if err != nil {
				t.Fatal(err)
			}
			if id >= from {
				v[key] = strconv.Itoa(id + by)
			}
		}
	}
}
