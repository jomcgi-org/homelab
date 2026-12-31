package main

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	workflowpb "go.temporal.io/api/workflow/v1"
	"go.temporal.io/sdk/client"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

const perfID = "perf-orchestrator/homelab/HOME"

func (f *fakeExperimentClient) perfCommand(t *testing.T, args ...string) (string, error) {
	t.Helper()
	t.Setenv("FACTORY_V2_TEMPORAL_ADDRESS", "temporal:7233")
	return f.call(t, "", experimentCLI.runPerf, args...)
}

func TestPerfStart(t *testing.T) {
	f := &fakeExperimentClient{}
	out, err := f.perfCommand(t, "start", "--heartbeat=2h", "--evaluator-template=evaluator", "--replay-evaluator-template=replay")
	if err != nil || !strings.Contains(out, `"workflow_id": "`+perfID+`"`) {
		t.Fatalf("out = %s, err = %v", out, err)
	}
	in, ok := f.lastIn.(workflows.PerfOrchestratorInput)
	if !ok || f.started[0] != perfID || f.lastStartOpts.TaskQueue != "author-runner" || !f.lastStartOpts.WorkflowExecutionErrorWhenAlreadyStarted {
		t.Fatalf("started %v with %+v", f.started, f.lastStartOpts)
	}
	if in.Binding != "homelab" || in.Project != "HOME" || in.Heartbeat != 2*time.Hour || in.EvaluatorTemplate != "evaluator" || !in.EvaluatorTemplatePinned || in.ReplayEvaluatorTemplate != "replay" || len(in.AllowedOperators) != 1 ||
		in.FactoryWorkflowID != workflows.FactoryOrchestratorWorkflowID("homelab") {
		t.Fatalf("input = %+v", in)
	}

	f = &fakeExperimentClient{fakeRunReader: fakeRunReader{fakeWorkflowStarter: fakeWorkflowStarter{already: map[string]bool{perfID: true}}}}
	if _, err := f.perfCommand(t, "start"); err == nil || !strings.Contains(err.Error(), "already started") {
		t.Fatalf("a second singleton: %v", err)
	}
}

// A start keeps the holds and the open experiment of the last run.
func TestPerfStartAfterAClosedRun(t *testing.T) {
	last := workflows.PerfOrchestratorStatus{
		Revision: 4, EvaluatorTemplate: "old",
		Targets: []author.PerfTarget{{IssueKey: "HOME-7", ContractPath: "p/experiment.yaml", Outcome: workflows.ExperimentStopped}, {IssueKey: "HOME-8", Outcome: workflows.ExperimentPlateau, Plateaus: 2}},
		Active:  &author.PerfRun{IssueKey: "HOME-9", ContractPath: "q/experiment.yaml"},
	}
	closed := func() *fakeExperimentClient {
		f := &fakeExperimentClient{perf: last}
		f.info = &workflowpb.WorkflowExecutionInfo{Execution: &commonpb.WorkflowExecution{RunId: "run-1"}, Status: enumspb.WORKFLOW_EXECUTION_STATUS_COMPLETED}
		return f
	}
	f := closed()
	if _, err := f.perfCommand(t, "start"); err != nil {
		t.Fatal(err)
	}
	in := f.lastIn.(workflows.PerfOrchestratorInput)
	if !slices.Equal(in.Targets, last.Targets) || in.Active == nil || *in.Active != *last.Active || in.EvaluatorTemplate != "" || in.EvaluatorTemplatePinned || in.Revision != 0 {
		t.Fatalf("input = %+v", in)
	}

	// A run that ended before its first workflow task cannot answer. It can have had
	// holds of the run before it, so only --fresh starts without them.
	for _, cause := range []error{serviceerror.NewWorkflowNotReady("no task yet"), errors.New("no worker")} {
		f = closed()
		f.queryErr = cause
		if _, err := f.perfCommand(t, "start"); err == nil || !strings.Contains(err.Error(), cause.Error()) || !strings.Contains(err.Error(), "--fresh") || len(f.started) != 0 {
			t.Fatalf("started = %v, err = %v", f.started, err)
		}
	}
	if _, err := f.perfCommand(t, "start", "--fresh"); err != nil {
		t.Fatal(err)
	}
	if in := f.lastIn.(workflows.PerfOrchestratorInput); in.Targets != nil || in.Active != nil {
		t.Fatalf("input = %+v", in)
	}

	// An open run needs no query, because Temporal refuses the start.
	f = closed()
	f.info.Status, f.queryErr, f.already = enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, errors.New("queried"), map[string]bool{perfID: true}
	if _, err := f.perfCommand(t, "start"); err == nil || !strings.Contains(err.Error(), "already started") {
		t.Fatalf("err = %v", err)
	}
}

func TestPerfUpdate(t *testing.T) {
	f := &fakeExperimentClient{}
	args := []string{"update", "--by=jomcgi", "--evaluator-template=e3", "--replay-evaluator-template=r4", "--orchestrator-template=o6", "--heartbeat=30m", "--key=k"}
	if _, err := f.perfCommand(t, args...); err == nil {
		t.Fatal("updated a perf orchestrator that does not run")
	}
	f.info = &workflowpb.WorkflowExecutionInfo{}
	out, err := f.perfCommand(t, args...)
	if err != nil || !strings.Contains(out, `"accepted": true`) {
		t.Fatalf("out = %s, err = %v", out, err)
	}
	want := workflows.PerfConfigUpdate{Operator: "jomcgi", IdempotencyKey: "k", EvaluatorTemplate: "e3", ReplayEvaluatorTemplate: "r4", OrchestratorTemplate: "o6", Heartbeat: 30 * time.Minute}
	if f.update.WorkflowID != perfID || f.update.UpdateName != workflows.UpdatePerfConfig || f.update.WaitForStage != client.WorkflowUpdateStageCompleted || f.update.Args[0] != want {
		t.Fatalf("update = %+v", f.update)
	}
	if _, err := f.perfCommand(t, "update", "--by=jomcgi", "--heartbeat=1m"); err != nil || f.update.Args[0].(workflows.PerfConfigUpdate).IdempotencyKey == "" {
		t.Fatalf("update = %+v, %v", f.update, err)
	}
}

func TestPerfStatus(t *testing.T) {
	f := &fakeExperimentClient{perf: workflows.PerfOrchestratorStatus{Wakes: 4, EvaluatorTemplate: "e3", Metrics: author.PerfMetrics{PoolAvailable: 5}}}
	if _, err := f.perfCommand(t, "status"); err == nil {
		t.Fatal("a perf orchestrator that does not run has a status")
	}
	f.info = &workflowpb.WorkflowExecutionInfo{
		Execution: &commonpb.WorkflowExecution{RunId: "run-1"}, Status: enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING,
	}
	out, err := f.perfCommand(t, "status")
	if err != nil || !strings.Contains(out, `"status": "Running"`) || !strings.Contains(out, `"wakes": 4`) || !strings.Contains(out, `"evaluator_template": "e3"`) || !strings.Contains(out, `"perf_pool_available": 5`) {
		t.Fatalf("out = %s, err = %v", out, err)
	}
}

func TestPerfSteer(t *testing.T) {
	f := &fakeExperimentClient{}
	args := []string{"steer", "--by=jomcgi", "--instructions=Run HOME-7 again."}
	if _, err := f.perfCommand(t, args...); err == nil {
		t.Fatal("steered a perf orchestrator that does not run")
	}
	f.info = &workflowpb.WorkflowExecutionInfo{}
	out, err := f.perfCommand(t, args...)
	if err != nil || !strings.Contains(out, `"accepted": true`) {
		t.Fatalf("out = %s, err = %v", out, err)
	}
	req := f.update.Args[0].(workflows.HumanSteerUpdate)
	if f.update.WorkflowID != perfID || f.update.UpdateName != workflows.UpdatePerfSteer || f.update.WaitForStage != client.WorkflowUpdateStageCompleted ||
		req.Operator != "jomcgi" || req.Instructions != "Run HOME-7 again." || req.IdempotencyKey == "" || req.Action != "" {
		t.Fatalf("update = %+v", f.update)
	}
	if _, err := f.perfCommand(t, "steer", "--by=jomcgi", "--wake", "--key=k"); err != nil {
		t.Fatal(err)
	}
	if req := f.update.Args[0].(workflows.HumanSteerUpdate); req.Action != "wake" || req.IdempotencyKey != "k" {
		t.Fatalf("update = %+v", req)
	}
}

func TestPerfStop(t *testing.T) {
	f := &fakeExperimentClient{}
	args := []string{"stop", "--by=operator", "--reason=enough"}
	if _, err := f.perfCommand(t, args...); err == nil || !strings.Contains(err.Error(), "does not run") {
		t.Fatalf("err = %v", err)
	}
	f.info = &workflowpb.WorkflowExecutionInfo{}
	if _, err := f.perfCommand(t, args...); err != nil {
		t.Fatal(err)
	}
	want := workflows.PerfStopSignal{RequestedBy: "operator", Reason: "enough"}
	if len(f.stops) != 2 || f.stops[0] != workflows.SignalPerfStop || f.stops[1] != want {
		t.Fatalf("signals = %v", f.stops)
	}
}

func TestPerfCommandRefuses(t *testing.T) {
	for want, args := range map[string][]string{
		"no command": nil, "unknown command": {"pause"}, "one minute": {"start", "--heartbeat=5s"},
		"--by and --evaluator-template": {"update", "--by=jomcgi"}, "are required": {"update", "--heartbeat=1h"}, "must be one minute": {"update", "--by=jomcgi", "--heartbeat=5s"},
		"is not a name":           {"update", "--by=jomcgi", "--evaluator-template=a b"},
		"--by and --instructions": {"steer", "--by=jomcgi"}, "--by and --reason": {"stop"}, "unexpected argument": {"status", "now"},
	} {
		f := &fakeExperimentClient{}
		if _, err := f.perfCommand(t, args...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: err = %v, want %q", args, err, want)
		}
		if f.dialed.Role != "" {
			t.Errorf("%v connected to Temporal", args)
		}
	}
}
