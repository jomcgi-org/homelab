package main

import (
	"strings"
	"testing"
	"time"

	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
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
	out, err := f.perfCommand(t, "start", "--heartbeat=2h", "--evaluator-template=evaluator")
	if err != nil || !strings.Contains(out, `"workflow_id": "`+perfID+`"`) {
		t.Fatalf("out = %s, err = %v", out, err)
	}
	in, ok := f.lastIn.(workflows.PerfOrchestratorInput)
	if !ok || f.started[0] != perfID || f.lastStartOpts.TaskQueue != "author-runner" || !f.lastStartOpts.WorkflowExecutionErrorWhenAlreadyStarted {
		t.Fatalf("started %v with %+v", f.started, f.lastStartOpts)
	}
	if in.Binding != "homelab" || in.Project != "HOME" || in.Heartbeat != 2*time.Hour || in.EvaluatorTemplate != "evaluator" || len(in.AllowedOperators) != 1 ||
		in.FactoryWorkflowID != workflows.FactoryOrchestratorWorkflowID("homelab") {
		t.Fatalf("input = %+v", in)
	}

	f = &fakeExperimentClient{fakeRunReader: fakeRunReader{fakeWorkflowStarter: fakeWorkflowStarter{already: map[string]bool{perfID: true}}}}
	if _, err := f.perfCommand(t, "start"); err == nil || !strings.Contains(err.Error(), "already started") {
		t.Fatalf("a second singleton: %v", err)
	}
}

func TestPerfStatus(t *testing.T) {
	f := &fakeExperimentClient{perf: workflows.PerfOrchestratorStatus{Wakes: 4, Metrics: author.PerfMetrics{PoolAvailable: 5}}}
	if _, err := f.perfCommand(t, "status"); err == nil {
		t.Fatal("a perf orchestrator that does not run has a status")
	}
	f.info = &workflowpb.WorkflowExecutionInfo{
		Execution: &commonpb.WorkflowExecution{RunId: "run-1"}, Status: enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING,
	}
	out, err := f.perfCommand(t, "status")
	if err != nil || !strings.Contains(out, `"status": "Running"`) || !strings.Contains(out, `"wakes": 4`) || !strings.Contains(out, `"perf_pool_available": 5`) {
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
