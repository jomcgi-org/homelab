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
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

const evaluatorHeartbeat = 10 * time.Second

type workflowGetter interface {
	GetWorkflow(ctx context.Context, workflowID, runID string) client.WorkflowRun
}

// liveEvaluatorRunner runs an evaluator turn as a PilotTurnWorkflow of
// author-runner, because author-apply cannot create actors. The workflow ends by
// its own time limit when the activity that waits for it is gone.
type liveEvaluatorRunner struct {
	Temporal workflowStarter
}

var _ experiment.EvaluatorRunner = (*liveEvaluatorRunner)(nil)

func (r *liveEvaluatorRunner) RunEvaluatorTurn(ctx context.Context, turn experiment.EvaluatorTurn) (string, error) {
	getter, can := r.Temporal.(workflowGetter)
	if !can {
		return "", errors.New("the Temporal client cannot read the result of a workflow")
	}
	id := workflows.PilotTurnWorkflowID(experiment.EvaluatorAtespace, turn.TurnID)
	_, _, started, err := latestRun(ctx, r.Temporal, id)
	if err != nil {
		return "", err
	}
	var run client.WorkflowRun
	if started {
		run = getter.GetWorkflow(ctx, id, "")
	} else {
		inputs, err := turn.Stage(ctx)
		if err != nil {
			return "", err
		}
		run, err = r.Temporal.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
			ID:                    id,
			TaskQueue:             string(roles.RoleAuthorRunner),
			WorkflowIDReusePolicy: enumspb.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE,
		}, workflows.PilotTurnWorkflow, workflows.PilotTurnInput{
			TurnID:             turn.TurnID,
			Generation:         1,
			Atespace:           experiment.EvaluatorAtespace,
			ActorTemplate:      turn.ActorTemplate,
			Pool:               experiment.EvaluatorPool,
			PoolNamespace:      experiment.EvaluatorPoolNamespace,
			InputKeys:          inputs,
			MaxTurnSeconds:     turn.MaxTurnSeconds,
			MaxLifetimeSeconds: turn.MaxTurnSeconds,
			Role:               evaluation.Role,
			CLI:                "command",
			Command:            turn.Command,
			BaseSHA:            turn.BaseSHA,
		})
		if err != nil {
			return "", fmt.Errorf("start %s: %w", id, err)
		}
	}

	stop := heartbeat(ctx)
	defer stop()
	var res workflows.PilotTurnResult
	err = run.Get(ctx, &res)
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
