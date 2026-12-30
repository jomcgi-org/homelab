// invariant: HOME-193-1

package workflows

import (
	"errors"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

const (
	// residentReviewChange is the workflow.GetVersion change of the reviewer actor
	// that stays between the heads of a PR.
	residentReviewChange = "pr-review-resident-actor"

	// maxReviewerFailures is the number of failed turns in a row after which the
	// next turn gets a new actor. The session can be the cause.
	maxReviewerFailures = 2
)

// errReviewNotStaged ends a turn before its actor gets the request.
var errReviewNotStaged = errors.New("the review turn was not staged")

// ResidentReviewActor is the reviewer actor of a PR and what it was made for. An
// actor never changes its CLI or its model. A new base makes its session old.
type ResidentReviewActor struct {
	Actor               *ResidentActor `json:"actor"`
	Pool                string         `json:"pool"`
	Template            string         `json:"template"`
	Model               string         `json:"model,omitempty"`
	CLI                 string         `json:"cli,omitempty"`
	MergeBase           string         `json:"merge_base,omitempty"`
	RulesDigest         string         `json:"rules_digest,omitempty"`
	InvariantBaseDigest string         `json:"invariant_base_digest,omitempty"`
	// Failed counts the turns in a row without a report.
	Failed int `json:"failed,omitempty"`
}

// residentReview says if the turn of prep runs in resident mode. The version is
// read only for such a turn, as in waitsForQuota.
func residentReview(ctx workflow.Context, prep review.PrepareReviewResult) bool {
	return prep.Resident != nil && workflow.GetVersion(ctx, residentReviewChange, workflow.DefaultVersion, 1) >= 1
}

// newResidentReviewer names what the actor of the turn of prep is made for.
func newResidentReviewer(state PRReviewInput, prep review.PrepareReviewResult) ResidentReviewActor {
	return ResidentReviewActor{
		Pool:                prep.Resident.Pool,
		Template:            prep.Resident.Template,
		Model:               firstNonEmpty(state.ReviewerModel, prep.ReviewerModel),
		CLI:                 firstNonEmpty(state.ReviewerCLI, prep.ReviewerCLI, "claude"),
		MergeBase:           prep.MergeBase,
		RulesDigest:         prep.RulesDigest,
		InvariantBaseDigest: prep.InvariantBaseDigest,
	}
}

// fits says if the actor can take the turn of prep.
func (r *ResidentReviewActor) fits(now time.Time, maxTurn time.Duration, state PRReviewInput, prep review.PrepareReviewResult) bool {
	if prep.Resident == nil || r.Actor == nil || r.Actor.Request >= maxResidentRequests ||
		!now.Add(residentWakeWait(int(maxTurn/time.Second))).Before(r.Actor.ExpiresAt) {
		return false
	}
	want := newResidentReviewer(state, prep)
	want.Actor, want.Failed = r.Actor, r.Failed
	return *r == want
}

// releaseReviewer ends the kept reviewer, if there is one.
func releaseReviewer(ctx workflow.Context, runner *activities.RunnerActivities, kept **ResidentReviewActor, reason string) {
	r := *kept
	if r == nil {
		return
	}
	*kept = nil
	releaseResidentActor(ctx, runner, &r.Actor, reason)
}

// runResident runs the turn in the kept reviewer, or else in a new one that stays:
//
//	no actor -> start -> commit -> kept -> request -> commit -> kept -> release
//	   ^                                      |
//	   +--------- the actor is lost ----------+
//
// A turn that stops after its request leaves the model at work, so its actor ends.
// The next actor resumes the archived session of the last verified turn.
func (r reviewerTurn) runResident(ctx workflow.Context, kept **ResidentReviewActor) reviewTurnOutcome {
	if *kept != nil {
		a := (*kept).Actor
		a.Request++ // a number never repeats, also when its inputs are not complete
		out, err := r.stage(ctx, a.TurnID, a.Request)
		if err == nil {
			var res activities.AwaitTurnCommitResult
			if res, err = awaitRequest(ctx, r.acts, a, residentWakeWait(int(r.maxTurn/time.Second))); err == nil {
				if !res.Resident {
					releaseReviewer(ctx, r.acts, kept, "completed")
				}
				return committedReview(out.turn, res)
			}
			out.err, out.noReport = err, true
		}
		if errors.Is(err, errReviewNotStaged) {
			return out // the actor did not get the request
		}
		if ctx.Err() != nil {
			releaseReviewer(ctx, r.acts, kept, "superseded")
			return out
		}
		lost := residentActorLost(err)
		if !lost && !out.noReport {
			return out // an outage, and no prompt woke the actor
		}
		releaseReviewer(ctx, r.acts, kept, "failed")
		if !lost {
			return out
		}
		workflow.GetLogger(ctx).Warn("the resident reviewer is lost, a new one takes the turn", "actor", a.ActorName, "error", err)
	}

	env := map[string]string{"TURN_AGENT_RESIDENT": "true"}
	if topics := r.prep.Resident.Topics; topics != "" {
		env["SESSION_MESH_TOPICS"] = topics
	}
	session := r.prep.Resident.SessionID
	expires := workflow.Now(ctx).Add(residentCoderGrantTTL)
	var out reviewTurnOutcome
	res, err := runActorTurn(ctx, r.acts, activities.ReserveGrantInput{
		TurnID:           r.turnID,
		WorkflowID:       r.workflowID,
		TurnSeq:          r.roundNum,
		Generation:       r.roundNum,
		Atespace:         r.atespace,
		ActorTemplate:    r.prep.Resident.Template,
		Pool:             r.pool,
		PoolNamespace:    r.state.PoolNamespace,
		PoolName:         r.pool,
		Role:             "reviewer",
		ModelAllowlist:   modelAllowlist(r.model),
		ExpiresInSeconds: int64(residentCoderGrantTTL / time.Second),
		Assignment: &activities.TurnAssignment{
			CLI:                r.cli,
			Model:              r.model,
			SessionID:          session,
			Resume:             session != "",
			MaxLifetimeSeconds: int(r.maxTurn / time.Second),
			Env:                env,
			TargetFiles:        r.prep.TargetFiles,
		},
	}, func() (err error) {
		out, err = r.stage(ctx, r.turnID, 1)
		return err
	}, func(actor activities.CreateActorResult) {
		next := newResidentReviewer(r.state, r.prep)
		next.Actor = &ResidentActor{
			TurnID: r.turnID, Atespace: r.atespace, ActorName: actor.ActorName, ActorUID: actor.ActorUID, Request: 1, ExpiresAt: expires,
		}
		*kept = &next
	})
	switch {
	case err == nil:
		return committedReview(out.turn, res)
	case !errors.Is(err, errReviewNotStaged):
		out.err, out.noReport = err, endedInAwait(err)
	}
	return out
}

// stage puts the inputs of one request on factory-artifacts. The error is
// errReviewNotStaged when the PR or the quota says that no turn can start.
func (r reviewerTurn) stage(ctx workflow.Context, turnID string, request int) (reviewTurnOutcome, error) {
	in := review.StageReviewInputsInput{
		Owner:               r.state.Owner,
		Repo:                r.state.Repo,
		PRNumber:            r.state.PRNumber,
		ExpectedHeadSHA:     r.prep.HeadSHA,
		TurnID:              turnID,
		Binding:             r.state.Binding,
		ReviewerRole:        "reviewer",
		ReviewerModel:       r.model,
		ReviewerCLI:         r.cli,
		ReviewerAtespace:    r.atespace,
		InvariantBaseDigest: r.prep.InvariantBaseDigest,
		Resident:            true,
		Request:             request,
	}
	if r.prep.Resident.SessionID != "" {
		in.Coverage = r.state.Coverage
	}
	var staged review.StageReviewInputsResult
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, r.reviewApplyAO), r.reviewActs.StageReviewInputs, in).Get(ctx, &staged); err != nil {
		return reviewTurnOutcome{err: err}, err
	}
	switch {
	case staged.Superseded:
		return reviewTurnOutcome{superseded: true, currentHeadSHA: staged.HeadSHA}, errReviewNotStaged
	case waitsForQuota(ctx, staged.QuotaRetryAt):
		return reviewTurnOutcome{noQuota: true}, errReviewNotStaged
	}
	return reviewTurnOutcome{turn: ReviewTurn{
		TurnID:              turnID,
		HeadSHA:             r.prep.HeadSHA,
		BasisHash:           firstNonEmpty(staged.BasisHash, r.prep.BasisHash),
		RulesDigest:         firstNonEmpty(staged.RulesDigest, r.prep.RulesDigest),
		InvariantBaseDigest: r.prep.InvariantBaseDigest,
		Resident:            true,
		Coverage:            staged.Coverage,
	}}, nil
}

// committedReview is the outcome of a turn with a commit.
func committedReview(turn ReviewTurn, res activities.AwaitTurnCommitResult) reviewTurnOutcome {
	turn.ManifestKey, turn.ManifestSHA256, turn.Outcome = res.ManifestKey, res.ManifestSHA256, res.Outcome
	return reviewTurnOutcome{turn: turn}
}

// endedInAwait says if err ended the wait for the commit: the model had started.
func endedInAwait(err error) bool {
	var act *temporal.ActivityError
	return errors.As(err, &act) && act.ActivityType().GetName() == "AwaitTurnCommit"
}
