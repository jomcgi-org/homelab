package workflows

import (
	"errors"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
)

const (
	// residentActorChange is the workflow.GetVersion change that keeps the actor
	// of an orchestrator between turns.
	residentActorChange = "resident-orchestrator-actor-v1"

	// residentGrantTTL is the parked TTL of the orchestrator zones in
	// session-mesh, and the longest grant that factory-artifacts gives these roles.
	residentGrantTTL = 7 * 24 * time.Hour

	// residentCoderGrantTTL is the longest grant of each other role, for example
	// of an explorer. A longer experiment gets new actors.
	residentCoderGrantTTL = 24 * time.Hour

	// maxResidentRequests bounds the inputs and the blobs of one grant. The next
	// turn after it gets a new actor.
	maxResidentRequests = 50

	// residentReleaseWindow bounds the end of an actor in an outage. After it,
	// the grant expires, and the orphan sweep deletes the actor.
	residentReleaseWindow = 5 * time.Minute
)

// ResidentActor is an orchestrator actor that stays parked between the turns of
// its workflow. ContinueAsNew carries it.
type ResidentActor struct {
	TurnID    string    `json:"turn_id"` // the first turn, which names the grant
	Atespace  string    `json:"atespace"`
	ActorName string    `json:"actor_name"`
	ActorUID  string    `json:"actor_uid"`
	Request   int       `json:"request"` // the number of the last turn, from 1
	ExpiresAt time.Time `json:"expires_at"`
}

// residentTurn is the committed turn of an orchestrator. TurnID names the grant
// that has its blobs. Request is 0 without a resident actor.
type residentTurn struct {
	activities.AwaitTurnCommitResult
	TurnID  string
	Request int
}

// orchestratorTurn runs one turn of an actor that stays between turns, which is an
// orchestrator or an explorer, and cancels it when its workflow stops. The first
// turn starts the actor. A later turn gives the parked actor a new request on the
// same grant and wakes it:
//
//	no actor -> start -> commit -> parked -> request -> commit -> parked -> release
//	   ^                                       |
//	   +--------- the actor is lost -----------+
//
// Each actor that ends in a turn is gone when orchestratorTurn returns. The
// workflow releases a kept actor when it ends. An actor that cannot stay
// resident, for example without session-mesh, ends with its turn.
func orchestratorTurn(
	parent workflow.Context,
	runner *activities.RunnerActivities,
	kept **ResidentActor,
	grant activities.ReserveGrantInput,
	stage func(ctx workflow.Context, turnID string, request int) error,
	watch stopWatch,
) (residentTurn, error) {
	if workflow.GetVersion(parent, residentActorChange, workflow.DefaultVersion, 1) < 1 {
		res, err := stoppable(parent, watch, func(ctx workflow.Context) (activities.AwaitTurnCommitResult, error) {
			return executeActorTurn(ctx, runner, grant, func() error { return stage(ctx, grant.TurnID, 0) })
		})
		return residentTurn{AwaitTurnCommitResult: res, TurnID: grant.TurnID}, err
	}

	wait := residentWakeWait(grant.Assignment.MaxLifetimeSeconds)
	if a := *kept; a != nil && (a.Request >= maxResidentRequests || !workflow.Now(parent).Add(wait).Before(a.ExpiresAt)) {
		releaseResidentActor(parent, runner, kept, "replaced")
	}
	if a := *kept; a != nil {
		// A number never repeats, also when its inputs are not complete.
		a.Request++
		turn := residentTurn{TurnID: a.TurnID, Request: a.Request}
		staged := false
		res, err := stoppable(parent, watch, func(ctx workflow.Context) (activities.AwaitTurnCommitResult, error) {
			if err := stage(ctx, a.TurnID, a.Request); err != nil {
				return activities.AwaitTurnCommitResult{}, err
			}
			staged = true
			return awaitRequest(ctx, runner, a, wait)
		})
		turn.AwaitTurnCommitResult = res
		if err == nil {
			if !res.Resident {
				releaseResidentActor(parent, runner, kept, "completed")
			}
			return turn, nil
		}
		if watch.stopped() || parent.Err() != nil {
			return turn, err // the end of the workflow releases the actor
		}
		lost := residentActorLost(err)
		if !staged && !lost {
			return turn, err // the actor did not get the request
		}
		releaseResidentActor(parent, runner, kept, "failed")
		if !lost {
			return turn, err
		}
		workflow.GetLogger(parent).Warn("the resident actor is lost, a new one takes the turn", "actor", a.ActorName, "error", err)
	}

	turn := residentTurn{TurnID: grant.TurnID, Request: 1}
	ttl := residentGrantTTL
	if grant.Role == author.ExplorerRole {
		ttl = residentCoderGrantTTL
	}
	grant.ExpiresInSeconds = int64(ttl / time.Second)
	expires := workflow.Now(parent).Add(ttl)
	res, err := stoppable(parent, watch, func(ctx workflow.Context) (activities.AwaitTurnCommitResult, error) {
		return runActorTurn(ctx, runner, grant, func() error { return stage(ctx, grant.TurnID, 1) }, func(actor activities.CreateActorResult) {
			*kept = &ResidentActor{
				TurnID: grant.TurnID, Atespace: grant.Atespace, ActorName: actor.ActorName, ActorUID: actor.ActorUID, Request: 1, ExpiresAt: expires,
			}
		})
	})
	turn.AwaitTurnCommitResult = res
	return turn, err
}

// residentWakeWait is the longest wait for an answer of a parked actor. The
// actor can first finish a turn for a session-mesh message.
func residentWakeWait(turnSeconds int) time.Duration {
	return 2*time.Duration(min(turnSeconds, 3600))*time.Second + SystrapPlacementWindow
}

// awaitRequest wakes the actor and waits for the wake that has the request.
func awaitRequest(ctx workflow.Context, runner *activities.RunnerActivities, a *ResidentActor, wait time.Duration) (activities.AwaitTurnCommitResult, error) {
	var res activities.AwaitTurnCommitResult
	err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, awaitCommitOptions(wait)), runner.AwaitTurnCommit, activities.AwaitTurnCommitInput{
		TurnID: a.TurnID, Atespace: a.Atespace, ActorName: a.ActorName, Request: a.Request,
	}).Get(ctx, &res)
	return res, err
}

// residentActorLost reports that the actor or its grant can take no request.
func residentActorLost(err error) bool {
	var app *temporal.ApplicationError
	if !errors.As(err, &app) {
		return false
	}
	switch app.Type() {
	case "ActorNotFound", "ActorCrashed", "ActorDeleting", "ActorExitedWithoutCommit", "GrantTerminated", conflict.ErrorTypeConflict:
		return true
	}
	return false
}

// releaseResidentActor revokes the grant and deletes the actor, also after a
// cancel of parent. It does nothing without an actor.
func releaseResidentActor(parent workflow.Context, runner *activities.RunnerActivities, kept **ResidentActor, reason string) {
	a := *kept
	if a == nil {
		return
	}
	*kept = nil
	ctx, cancel := workflow.NewDisconnectedContext(parent)
	defer cancel()
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout:    30 * time.Second,
		ScheduleToCloseTimeout: residentReleaseWindow,
		RetryPolicy:            &temporal.RetryPolicy{InitialInterval: time.Second, BackoffCoefficient: 2, MaximumInterval: 30 * time.Second},
	})
	log := workflow.GetLogger(ctx)
	if err := workflow.ExecuteActivity(ctx, runner.RevokeGrant, activities.RevokeGrantInput{TurnID: a.TurnID, GrantID: a.TurnID, Reason: reason}).Get(ctx, nil); err != nil {
		log.Error("the grant of a resident actor was not revoked", "turn", a.TurnID, "error", err)
	}
	if err := workflow.ExecuteActivity(ctx, runner.DeleteActor, activities.DeleteActorInput{
		Atespace: a.Atespace, ActorName: a.ActorName, ActorUID: a.ActorUID,
	}).Get(ctx, nil); err != nil {
		log.Error("a resident actor was not deleted", "actor", a.ActorName, "error", err)
	}
}
