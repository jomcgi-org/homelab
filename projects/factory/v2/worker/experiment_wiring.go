package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

const (
	evaluatorHeartbeat = 10 * time.Second
	// meterSettle is the time between two equal reads of the replay account.
	meterSettle = 5 * time.Second
)

type workflowGetter interface {
	GetWorkflow(ctx context.Context, workflowID, runID string) client.WorkflowRun
	CancelWorkflow(ctx context.Context, workflowID, runID string) error
}

type grantReserver interface {
	ReserveGrant(ctx context.Context, in activities.ReserveGrantInput) (activities.ReserveGrantResult, error)
}

// liveEvaluatorRunner runs an evaluator turn as a PilotTurnWorkflow of
// author-runner, because author-apply cannot create actors. It reserves the
// grant before staging inputs so factory-artifacts accepts PutInput, and passes
// the staged InputKeys to PilotTurnWorkflow so its ReserveGrant matches.
type liveEvaluatorRunner struct {
	Temporal workflowStarter
	Grants   grantReserver
}

var (
	_ experiment.EvaluatorRunner = (*liveEvaluatorRunner)(nil)
	_ workflowGetter             = client.Client(nil)
)

func (r *liveEvaluatorRunner) RunEvaluatorTurn(ctx context.Context, turn experiment.EvaluatorTurn) (string, error) {
	getter, can := r.Temporal.(workflowGetter)
	if !can {
		return "", errors.New("the Temporal client cannot read the result of a workflow")
	}
	atespace, pool, poolNamespace := experiment.EvaluatorAtespace, experiment.EvaluatorPool, experiment.EvaluatorPoolNamespace
	if turn.BrokerReplay {
		if turn.Model == "" || turn.MaxSpendMicros <= 0 {
			return "", fmt.Errorf("replay turn %s has no model or no spend cap", turn.TurnID)
		}
		atespace, pool, poolNamespace = experiment.ReplayEvaluatorAtespace, experiment.ReplayEvaluatorPool, experiment.ReplayEvaluatorPoolNamespace
	}
	id := workflows.PilotTurnWorkflowID(atespace, turn.TurnID)
	_, _, started, err := latestRun(ctx, r.Temporal, id)
	if err != nil {
		return "", err
	}
	var run client.WorkflowRun
	if started {
		run = getter.GetWorkflow(ctx, id, "")
	} else {
		if r.Grants == nil {
			return "", errors.New("the evaluator runner has no grant reserver")
		}
		pilotIn := workflows.PilotTurnInput{
			TurnID:             turn.TurnID,
			Generation:         1,
			Atespace:           atespace,
			ActorTemplate:      turn.ActorTemplate,
			Pool:               pool,
			PoolNamespace:      poolNamespace,
			MaxTurnSeconds:     turn.MaxTurnSeconds,
			MaxLifetimeSeconds: turn.MaxTurnSeconds,
			Role:               evaluation.Role,
			CLI:                "command",
			Command:            turn.Command,
			BaseSHA:            turn.BaseSHA,
		}
		if turn.BrokerReplay {
			pilotIn.ModelAllowlist = []string{turn.Model}
			pilotIn.MaxSpendMicros, pilotIn.MaxConcurrency = turn.MaxSpendMicros, experiment.ReplayConcurrency
		}
		_, resErr := r.Grants.ReserveGrant(ctx, workflows.PilotTurnReserveInput(id, pilotIn))
		if resErr != nil && !conflict.IsConflict(resErr) {
			return "", fmt.Errorf("reserve grant %s: %w", turn.TurnID, resErr)
		}
		inputs, err := turn.Stage(ctx)
		if err != nil {
			return "", err
		}
		pilotIn.InputKeys = inputs
		if conflict.IsConflict(resErr) {
			// A prior attempt may have reserved the grant and staged some or all
			// inputs before starting the workflow. Verify that every field of the
			// existing grant matches now that all inputs are staged.
			if _, err := r.Grants.ReserveGrant(ctx, workflows.PilotTurnReserveInput(id, pilotIn)); err != nil {
				return "", fmt.Errorf("confirm grant %s: %w", turn.TurnID, err)
			}
		}
		run, err = r.Temporal.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
			ID:                    id,
			TaskQueue:             string(roles.RoleAuthorRunner),
			WorkflowIDReusePolicy: enumspb.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE,
		}, workflows.PilotTurnWorkflow, pilotIn)
		if err != nil {
			return "", fmt.Errorf("start %s: %w", id, err)
		}
	}

	stop := heartbeat(ctx)
	defer stop()
	var res workflows.PilotTurnResult
	err = run.Get(ctx, &res)
	if err != nil && temporal.IsCanceledError(context.Cause(ctx)) {
		// The experiment ended, and the pool has only one worker. A restart of this
		// worker has another cause, and then the next attempt reads the turn.
		stopCtx, done := context.WithTimeout(context.WithoutCancel(ctx), evaluatorHeartbeat)
		defer done()
		if stopErr := getter.CancelWorkflow(stopCtx, id, ""); stopErr != nil {
			return "", errors.Join(err, fmt.Errorf("cancel %s: %w", id, stopErr))
		}
		return "", err
	}
	var failed *temporal.WorkflowExecutionError
	switch {
	case errors.As(err, &failed):
		return "", temporal.NewNonRetryableApplicationError(author.CutText(err.Error(), 1000), experiment.EvaluatorTurnFailed, nil)
	case err != nil:
		return "", fmt.Errorf("wait for %s: %w", id, err)
	case res.ManifestSHA256 == "":
		return "", temporal.NewNonRetryableApplicationError(id+" committed no manifest", experiment.EvaluatorTurnFailed, nil)
	}
	return res.ManifestSHA256, nil
}

// heartbeat keeps an activity alive while it waits for a workflow.
func heartbeat(ctx context.Context) (stop func()) {
	if !activity.IsActivity(ctx) {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		tick := time.NewTicker(evaluatorHeartbeat)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				activity.RecordHeartbeat(ctx)
			}
		}
	}()
	return cancel
}
