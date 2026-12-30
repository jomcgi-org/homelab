package main

import (
	"context"
	"errors"
	"reflect"
	"testing"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	workflowpb "go.temporal.io/api/workflow/v1"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

type fakeGrantStore struct {
	grants map[string]activities.ReserveGrantInput
}

func newFakeGrantStore() *fakeGrantStore {
	return &fakeGrantStore{grants: map[string]activities.ReserveGrantInput{}}
}

func (s *fakeGrantStore) ReserveGrant(_ context.Context, in activities.ReserveGrantInput) (activities.ReserveGrantResult, error) {
	if existing, ok := s.grants[in.TurnID]; ok {
		if !reflect.DeepEqual(existing, in) {
			return activities.ReserveGrantResult{}, conflict.NewConflictError(errors.New("reservation mismatch"))
		}
		return activities.ReserveGrantResult{GrantID: in.TurnID, ActorName: in.ActorName}, nil
	}
	s.grants[in.TurnID] = in
	return activities.ReserveGrantResult{GrantID: in.TurnID, ActorName: in.ActorName}, nil
}

func (s *fakeGrantStore) putInput(turnID string, ref activities.InputRef) error {
	g, ok := s.grants[turnID]
	if !ok {
		return conflict.WrapHTTPStatus(404, "factory-artifacts", `{"error":"grant_not_found"}`)
	}
	for _, existing := range g.InputKeys {
		if existing.Name == ref.Name {
			if existing == ref {
				return nil
			}
			return conflict.NewConflictError(errors.New("input conflict"))
		}
	}
	g.InputKeys = append(g.InputKeys, ref)
	s.grants[turnID] = g
	return nil
}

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
	cancels []string
}

func (f *evaluatorTemporal) CancelWorkflow(ctx context.Context, id, _ string) error {
	f.cancels = append(f.cancels, id)
	return ctx.Err()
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
	grants := newFakeGrantStore()
	refs := []activities.InputRef{
		{Name: "base.bundle", S3Key: "inputs/t7-gate1/base.bundle", SHA256: "aaa"},
		{Name: "patch.bundle", S3Key: "inputs/t7-gate1/patch.bundle", SHA256: "bbb"},
	}
	turn := experiment.EvaluatorTurn{TurnID: "t7-gate1", ActorTemplate: "tpl", BaseSHA: "base", Command: []string{"turn-agent", "evaluate", "{}"}, MaxTurnSeconds: 600}
	turn.Stage = func(context.Context) ([]activities.InputRef, error) {
		staged++
		for _, ref := range refs {
			if err := grants.putInput(turn.TurnID, ref); err != nil {
				return nil, err
			}
		}
		return refs, nil
	}

	fresh := &evaluatorTemporal{run: good}
	sum, err := (&liveEvaluatorRunner{Temporal: fresh, Grants: grants}).RunEvaluatorTurn(t.Context(), turn)
	if err != nil || sum != "sum" || staged != 1 || len(fresh.started) != 1 {
		t.Fatalf("sum = %q, err = %v, staged %d, started %d", sum, err, staged, len(fresh.started))
	}
	in := fresh.started[0]
	if fresh.opts.ID != "pilot-turn/factory-r-homelab-evaluator/t7-gate1" || fresh.opts.TaskQueue != "author-runner" ||
		fresh.opts.WorkflowIDReusePolicy != enumspb.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE ||
		in.Atespace != "factory-r-homelab-evaluator" || in.Pool != "evaluator-v2" || in.PoolNamespace != "substrate-evaluator-v2" ||
		in.Role != "evaluator" || len(in.InputKeys) != 2 || len(in.Env) != 0 {
		t.Fatalf("options = %+v, input = %+v", fresh.opts, in)
	}
	// PilotTurnWorkflow's own ReserveGrant must match the pre-reserved grant with staged InputKeys.
	if _, err := grants.ReserveGrant(t.Context(), workflows.PilotTurnReserveInput(fresh.opts.ID, in)); err != nil {
		t.Fatalf("PilotTurnWorkflow ReserveGrant conflict: %v", err)
	}

	// A retry after staging succeeded (before ExecuteWorkflow started the workflow)
	// sees 409 on the initial empty-inputs ReserveGrant, confirms all fields after
	// idempotent Stage, and starts PilotTurnWorkflow cleanly.
	retryAfterStage := &evaluatorTemporal{run: good}
	if sum, err := (&liveEvaluatorRunner{Temporal: retryAfterStage, Grants: grants}).RunEvaluatorTurn(t.Context(), turn); err != nil || sum != "sum" || len(retryAfterStage.started) != 1 {
		t.Fatalf("retry after stage: sum = %q, err = %v, started %d", sum, err, len(retryAfterStage.started))
	}

	// A conflicting pre-existing grant for the same turn ID must fail without starting the workflow.
	badGrants := newFakeGrantStore()
	badGrants.grants[turn.TurnID] = activities.ReserveGrantInput{TurnID: turn.TurnID, WorkflowID: "other-workflow", Role: "coder"}
	badTemporal := &evaluatorTemporal{run: good}
	if _, err := (&liveEvaluatorRunner{Temporal: badTemporal, Grants: badGrants}).RunEvaluatorTurn(t.Context(), turn); !conflict.IsConflict(err) || len(badTemporal.started) != 0 {
		t.Fatalf("conflicting grant: err = %v, started %d", err, len(badTemporal.started))
	}

	// A retry of the activity reads the turn that is there. It takes no more inputs.
	stagedBefore := staged
	again := &evaluatorTemporal{exists: true, run: good}
	if sum, err := (&liveEvaluatorRunner{Temporal: again, Grants: grants}).RunEvaluatorTurn(t.Context(), turn); err != nil || sum != "sum" || staged != stagedBefore || len(again.started) != 0 {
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
		g := newFakeGrantStore()
		tTurn := turn
		tTurn.Stage = func(context.Context) ([]activities.InputRef, error) {
			for _, ref := range refs {
				if err := g.putInput(tTurn.TurnID, ref); err != nil {
					return nil, err
				}
			}
			return refs, nil
		}
		_, err := (&liveEvaluatorRunner{Temporal: &evaluatorTemporal{run: tc.run}, Grants: g}).RunEvaluatorTurn(t.Context(), tTurn)
		var app *temporal.ApplicationError
		if err == nil || (errors.As(err, &app) && app.NonRetryable()) != tc.final {
			t.Errorf("%s: err = %v, want final %t", name, err, tc.final)
		}
	}
}

// A replay turn goes to its own zone, with a grant for one model and a spend cap.
func TestLiveEvaluatorRunnerRoutesAReplay(t *testing.T) {
	grants := newFakeGrantStore()
	turn := experiment.EvaluatorTurn{
		TurnID: "t7-gate2-1.exp.HOME-7.replay", ActorTemplate: "tpl", BaseSHA: "base", Command: []string{"turn-agent", "evaluate", "{}"}, MaxTurnSeconds: 600,
		BrokerReplay: true, Model: "claude-sonnet-5-6", MaxSpendMicros: 8_000_000,
		Stage: func(context.Context) ([]activities.InputRef, error) { return nil, nil },
	}
	f := &evaluatorTemporal{run: evaluatorRun{res: workflows.PilotTurnResult{ManifestSHA256: "sum"}}}
	if _, err := (&liveEvaluatorRunner{Temporal: f, Grants: grants}).RunEvaluatorTurn(t.Context(), turn); err != nil || len(f.started) != 1 {
		t.Fatalf("err = %v, started %d", err, len(f.started))
	}
	in := f.started[0]
	if f.opts.ID != "pilot-turn/factory-r-homelab-replay-evaluator/"+turn.TurnID || in.Atespace != "factory-r-homelab-replay-evaluator" ||
		in.Pool != "replay-evaluator-v2" || in.PoolNamespace != "substrate-replay-evaluator-v2" || in.Role != "evaluator" || len(in.Env) != 0 {
		t.Fatalf("options = %+v, input = %+v", f.opts, in)
	}
	grant := grants.grants[turn.TurnID]
	if !reflect.DeepEqual(grant.ModelAllowlist, []string{turn.Model}) || grant.BudgetMicros != turn.MaxSpendMicros || grant.MaxConcurrency != experiment.ReplayConcurrency {
		t.Fatalf("grant = %+v", grant)
	}
	for name, edit := range map[string]func(*experiment.EvaluatorTurn){
		"no model": func(turn *experiment.EvaluatorTurn) { turn.Model = "" },
		"no cap":   func(turn *experiment.EvaluatorTurn) { turn.MaxSpendMicros = 0 },
	} {
		bad, f := turn, &evaluatorTemporal{}
		edit(&bad)
		if _, err := (&liveEvaluatorRunner{Temporal: f, Grants: newFakeGrantStore()}).RunEvaluatorTurn(t.Context(), bad); err == nil || len(f.started) != 0 {
			t.Errorf("%s: err = %v, started %d", name, err, len(f.started))
		}
	}
}

// A cancel of the activity frees the one worker of the evaluator pool. A restart
// of author-apply does not, because the next attempt reads the same turn.
func TestLiveEvaluatorRunnerCancelsItsTurn(t *testing.T) {
	for name, tc := range map[string]struct {
		cause error
		want  int
	}{"cancelled": {temporal.NewCanceledError(), 1}, "worker restart": {errors.New("worker shutdown"), 0}} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			cancel(tc.cause)
			f := &evaluatorTemporal{exists: true, run: evaluatorRun{err: context.Canceled}}
			if _, err := (&liveEvaluatorRunner{Temporal: f}).RunEvaluatorTurn(ctx, experiment.EvaluatorTurn{TurnID: "t"}); err == nil || len(f.cancels) != tc.want {
				t.Fatalf("error = %v, cancels = %v", err, f.cancels)
			}
		})
	}
}
