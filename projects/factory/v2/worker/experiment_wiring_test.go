package main

import (
	"context"
	"errors"
	"testing"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	workflowpb "go.temporal.io/api/workflow/v1"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

type evaluatorRun struct {
	client.WorkflowRun
	res workflows.PilotTurnResult
	err error
}

func (r evaluatorRun) Get(_ context.Context, out any) error {
	*out.(*workflows.PilotTurnResult) = r.res
	return r.err
}

type evaluatorTemporal struct {
	workflowStarter
	exists  bool
	run     evaluatorRun
	started []workflows.PilotTurnInput
	opts    client.StartWorkflowOptions
}

func (f *evaluatorTemporal) DescribeWorkflowExecution(context.Context, string, string) (*workflowservice.DescribeWorkflowExecutionResponse, error) {
	if !f.exists {
		return nil, serviceerror.NewNotFound("none")
	}
	return &workflowservice.DescribeWorkflowExecutionResponse{WorkflowExecutionInfo: &workflowpb.WorkflowExecutionInfo{}}, nil
}

func (f *evaluatorTemporal) SignalWorkflow(context.Context, string, string, string, any) error {
	return nil
}

func (f *evaluatorTemporal) GetWorkflow(context.Context, string, string) client.WorkflowRun {
	return f.run
}

func (f *evaluatorTemporal) ExecuteWorkflow(_ context.Context, opts client.StartWorkflowOptions, _ any, args ...any) (client.WorkflowRun, error) {
	f.opts, f.started = opts, append(f.started, args[0].(workflows.PilotTurnInput))
	return f.run, nil
}

func TestLiveEvaluatorRunner(t *testing.T) {
	good := evaluatorRun{res: workflows.PilotTurnResult{ManifestSHA256: "sum"}}
	staged := 0
	turn := experiment.EvaluatorTurn{TurnID: "t7-gate1", ActorTemplate: "tpl", BaseSHA: "base", Command: []string{"turn-agent", "evaluate", "{}"}, MaxTurnSeconds: 600}
	turn.Stage = func(context.Context) ([]activities.InputRef, error) {
		staged++
		return []activities.InputRef{{Name: "base.bundle"}}, nil
	}

	fresh := &evaluatorTemporal{run: good}
	sum, err := (&liveEvaluatorRunner{Temporal: fresh}).RunEvaluatorTurn(t.Context(), turn)
	if err != nil || sum != "sum" || staged != 1 || len(fresh.started) != 1 {
		t.Fatalf("sum = %q, err = %v, staged %d, started %d", sum, err, staged, len(fresh.started))
	}
	in := fresh.started[0]
	if fresh.opts.ID != "pilot-turn/factory-r-homelab-evaluator/t7-gate1" || fresh.opts.TaskQueue != "author-runner" ||
		fresh.opts.WorkflowIDReusePolicy != enumspb.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE ||
		in.Atespace != "factory-r-homelab-evaluator" || in.Pool != "evaluator-v2" || in.PoolNamespace != "substrate-evaluator-v2" ||
		in.Role != "evaluator" || len(in.InputKeys) != 1 || len(in.Env) != 0 {
		t.Fatalf("options = %+v, input = %+v", fresh.opts, in)
	}

	// A retry of the activity reads the turn that is there. It takes no more inputs.
	again := &evaluatorTemporal{exists: true, run: good}
	if sum, err := (&liveEvaluatorRunner{Temporal: again}).RunEvaluatorTurn(t.Context(), turn); err != nil || sum != "sum" || staged != 1 || len(again.started) != 0 {
		t.Fatalf("sum = %q, err = %v, staged %d, started %d", sum, err, staged, len(again.started))
	}

	for name, tc := range map[string]struct {
		run   evaluatorRun
		final bool
	}{
		"failed turn": {evaluatorRun{err: &temporal.WorkflowExecutionError{}}, true},
		"no manifest": {evaluatorRun{}, true},
		"outage":      {evaluatorRun{err: errors.New("unavailable")}, false},
	} {
		_, err := (&liveEvaluatorRunner{Temporal: &evaluatorTemporal{run: tc.run}}).RunEvaluatorTurn(t.Context(), turn)
		var app *temporal.ApplicationError
		if err == nil || (errors.As(err, &app) && app.NonRetryable()) != tc.final {
			t.Errorf("%s: err = %v, want final %t", name, err, tc.final)
		}
	}
}
