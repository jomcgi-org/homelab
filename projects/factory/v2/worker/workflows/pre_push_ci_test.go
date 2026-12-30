package workflows_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

// prePushCIRun runs a work item up to its publish. Each author turn makes a patch,
// and each review passes. ci gives the result of pr-checks for each turn.
type prePushCIRun struct {
	env      *testsuite.TestWorkflowEnvironment
	acts     *author.AuthorApplyActivities
	notes    [][]string // of each author turn
	reviewed []string   // the author turn of each review
	hashes   []string   // the basis_hash of each stored review
	stopped  bool
}

func newPrePushCIRun(t *testing.T, ci any) *prePushCIRun {
	env, runner, acts := newGuardedWorkItemEnv(t)
	r := &prePushCIRun{env: env, acts: acts}
	env.OnActivity(acts.CheckBlockerAdmission, mock.Anything, mock.Anything).Return(author.BlockerAdmissionDecision{Admitted: true}, nil)
	env.OnActivity(runner.ReserveGrant, mock.Anything, mock.Anything).Return(func(_ context.Context, in activities.ReserveGrantInput) (activities.ReserveGrantResult, error) {
		return activities.ReserveGrantResult{GrantID: in.TurnID, ActorName: "a"}, nil
	})
	env.OnActivity(runner.CreateActor, mock.Anything, mock.Anything).Return(activities.CreateActorResult{ActorName: "a", ActorUID: "u"}, nil)
	env.OnActivity(runner.ActivateGrant, mock.Anything, mock.Anything).Return(nil)
	env.OnActivity(runner.CreateActorEgressPolicy, mock.Anything, mock.Anything).Return(nil)
	env.OnActivity(runner.ResumeActor, mock.Anything, mock.Anything).Return(activities.ResumeActorResult{Resumed: true}, nil)
	env.OnActivity(runner.AwaitTurnCommit, mock.Anything, mock.Anything).Return(activities.AwaitTurnCommitResult{Committed: true, ManifestSHA256: "m", Outcome: "succeeded"}, nil)
	env.OnActivity(runner.RevokeGrant, mock.Anything, mock.Anything).Return(nil)
	env.OnActivity(runner.DeleteActor, mock.Anything, mock.Anything).Return(nil)
	env.OnActivity(runner.AcquireReviewSlot, mock.Anything, mock.Anything).Return(activities.AcquireReviewSlotResult{Admitted: true, State: "admitted"}, nil).Maybe()
	env.OnActivity(runner.ReleaseReviewSlot, mock.Anything, mock.Anything).Return(nil).Maybe()

	env.OnActivity(acts.StageAuthorInputs, mock.Anything, mock.Anything).Return(func(_ context.Context, in author.StageAuthorInputsInput) (author.StageAuthorInputsResult, error) {
		r.notes = append(r.notes, in.BlockingFindingNotes)
		return author.StageAuthorInputsResult{}, nil
	})
	env.OnActivity(acts.InspectAuthorTurn, mock.Anything, mock.Anything).Return(func(_ context.Context, in author.InspectAuthorTurnInput) (author.InspectAuthorTurnResult, error) {
		return author.InspectAuthorTurnResult{
			ArtifactOutcome: author.TurnOutcomeChanges, BaseSHA: "base", HeadSHA: "head-" + in.TurnID, TreeSHA: "tree-" + in.TurnID, BasisHash: "inspected",
		}, nil
	})
	if ci != nil {
		env.OnActivity(acts.RunCandidateCI, mock.Anything, mock.Anything).Return(ci)
	}
	env.OnActivity(acts.StagePrePushReviewInputs, mock.Anything, mock.Anything).Return(func(_ context.Context, in author.StagePrePushReviewInputsInput) (author.StagePrePushReviewInputsResult, error) {
		r.reviewed = append(r.reviewed, in.AuthorTurnID)
		return author.StagePrePushReviewInputsResult{PromptInputName: "prompt.md", BasisHash: "staged"}, nil
	}).Maybe()
	env.OnActivity(acts.EvaluatePrePushReview, mock.Anything, mock.Anything).Return(func(_ context.Context, in author.EvaluatePrePushReviewInput) (author.EvaluatePrePushReviewResult, error) {
		r.hashes = append(r.hashes, in.BasisHash)
		return author.EvaluatePrePushReviewResult{Passed: true, CoverageComplete: true}, nil
	}).Maybe()
	env.OnActivity(acts.PublishVerifiedBundle, mock.Anything, mock.Anything).Return(func(_ context.Context, in author.PublishVerifiedBundleInput) (author.PublishVerifiedBundleResult, error) {
		return author.PublishVerifiedBundleResult{Pushed: true, HeadSHA: in.HeadSHA, PRNumber: 7, PRNodeID: "PR_7"}, nil
	}).Maybe()
	env.OnActivity(acts.CompensateStop, mock.Anything, mock.Anything).Return(func(context.Context, author.StopCompensationInput) (author.StopCompensationResult, error) {
		r.stopped = true
		return author.StopCompensationResult{}, nil
	}).Maybe()
	env.OnActivity(acts.RecordStopGeneration, mock.Anything, mock.Anything).Return(author.RecordStopGenerationResult{StopGeneration: 1, State: "stopped"}, nil).Maybe()
	env.OnActivity(acts.CheckDeliveryStatus, mock.Anything, mock.Anything).Return(author.CheckDeliveryStatusResult{State: "merged", Merged: true}, nil).Maybe()
	env.OnActivity(acts.RecordTrackerReceipt, mock.Anything, mock.Anything).Return(author.RecordTrackerReceiptResult{}, nil).Maybe()
	return r
}

func (r *prePushCIRun) execute(t *testing.T) workflows.WorkItemResult {
	t.Helper()
	r.env.ExecuteWorkflow(workflows.WorkItemWorkflow, workflows.WorkItemInput{
		Binding: "homelab", Project: "HOME", IssueKey: "HOME-5000", IssueID: 5000, BaseSHA: "base", DeliveryPollSeconds: 1,
	})
	var out workflows.WorkItemResult
	if err := r.env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	if err := r.env.GetWorkflowResult(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

type ciActivity = func(context.Context, author.RunCandidateCIInput) (author.RunCandidateCIResult, error)

// Failed checks go to the author, and no reviewer reads that patch.
func TestFailedChecksGoToTheAuthorWithoutAReview(t *testing.T) {
	var asked []author.RunCandidateCIInput
	r := newPrePushCIRun(t, ciActivity(func(_ context.Context, in author.RunCandidateCIInput) (author.RunCandidateCIResult, error) {
		if asked = append(asked, in); len(asked) == 1 {
			return author.RunCandidateCIResult{Outcome: author.CandidateCIFailed, Notes: []string{"//a:b FAILED"}}, nil
		}
		return author.RunCandidateCIResult{Outcome: author.CandidateCIPassed, AttestationID: "cci-1"}, nil
	}))
	out := r.execute(t)
	if out.TurnSequence != 2 || len(r.notes) != 2 || len(r.notes[0]) != 0 || !slices.Equal(r.notes[1], []string{"//a:b FAILED"}) {
		t.Errorf("%d author turns with the notes %q, want the failure in the second", out.TurnSequence, r.notes)
	}
	if len(asked) != 2 || asked[0].AuthorTurnID == asked[1].AuthorTurnID || asked[1].HeadSHA != "head-"+asked[1].AuthorTurnID || asked[1].BaseSHA != "base" {
		t.Errorf("CI ran for %+v, want each patch", asked)
	}
	if len(r.reviewed) != 1 || r.reviewed[0] != asked[1].AuthorTurnID || out.PrePushRounds != 1 {
		t.Errorf("reviews of %q in %d rounds, want only the patch that passed", r.reviewed, out.PrePushRounds)
	}
	if !slices.Equal(r.hashes, []string{"staged"}) {
		t.Errorf("reviews stored under %q, want the hash of the prompt", r.hashes)
	}
}

// The rounds end also when no patch passes. Then pr-checks on GitHub decides.
func TestChecksThatAlwaysFailDoNotStopTheRun(t *testing.T) {
	r := newPrePushCIRun(t, ciActivity(func(context.Context, author.RunCandidateCIInput) (author.RunCandidateCIResult, error) {
		return author.RunCandidateCIResult{Outcome: author.CandidateCIFailed, Notes: []string{"no"}}, nil
	}))
	if out := r.execute(t); out.Status != "completed" || out.TurnSequence != author.MaxPrePushReviewRounds || len(r.reviewed) != 0 {
		t.Errorf("%+v with %d reviews", out, len(r.reviewed))
	}
}

// Without a result of CI, the review before the push starts as before.
func TestNoCIResultStartsTheReview(t *testing.T) {
	attempts := 0
	for name, ci := range map[string]ciActivity{
		"skipped": func(context.Context, author.RunCandidateCIInput) (author.RunCandidateCIResult, error) {
			return author.RunCandidateCIResult{Outcome: author.CandidateCISkipped, Reason: "profile_changed"}, nil
		},
		"refused": func(context.Context, author.RunCandidateCIInput) (author.RunCandidateCIResult, error) {
			return author.RunCandidateCIResult{}, temporal.NewNonRetryableApplicationError("no", "AttesterRefused", nil)
		},
		"busy for hours": func(context.Context, author.RunCandidateCIInput) (author.RunCandidateCIResult, error) {
			attempts++
			return author.RunCandidateCIResult{}, temporal.NewApplicationErrorWithOptions("busy", "AttesterBusy", temporal.ApplicationErrorOptions{NextRetryDelay: time.Minute})
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPrePushCIRun(t, ci)
			if out := r.execute(t); out.Status != "completed" || out.TurnSequence != 1 || len(r.reviewed) != 1 || len(r.notes) != 1 {
				t.Errorf("%+v with %d reviews and %d author turns", out, len(r.reviewed), len(r.notes))
			}
		})
	}
	if attempts < 2 {
		t.Errorf("%d attempts at a busy attester, want more", attempts)
	}
}

func TestAStopEndsTheCIBeforeThePush(t *testing.T) {
	cancelled := false
	started := make(chan struct{})
	var r *prePushCIRun
	r = newPrePushCIRun(t, ciActivity(func(ctx context.Context, _ author.RunCandidateCIInput) (author.RunCandidateCIResult, error) {
		close(started)
		r.env.SignalWorkflow(workflows.SignalWorkItemStop, workflows.WorkItemStopSignal{StopGeneration: 1, RequestedBy: "joe"})
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
		}
		return author.RunCandidateCIResult{}, ctx.Err()
	}))
	r.env.SetOnActivityCanceledListener(func(info *activity.Info) { cancelled = cancelled || info.ActivityType.Name == "RunCandidateCI" })
	out := r.execute(t)
	<-started
	if out.Status != "stopped" || !r.stopped || !cancelled || len(r.reviewed) != 0 {
		t.Errorf("%+v, compensated: %t, CI cancelled: %t, %d reviews", out, r.stopped, cancelled, len(r.reviewed))
	}
}

// A run that an older worker started past this point does not ask for CI.
func TestAnOlderRunHasNoCIBeforeThePush(t *testing.T) {
	r := newPrePushCIRun(t, ciActivity(func(context.Context, author.RunCandidateCIInput) (author.RunCandidateCIResult, error) {
		t.Error("CI ran")
		return author.RunCandidateCIResult{}, nil
	}))
	r.env.OnGetVersion("work-item-pre-push-ci", workflow.DefaultVersion, workflow.Version(1)).Return(workflow.DefaultVersion)
	if out := r.execute(t); out.Status != "completed" || len(r.reviewed) != 1 {
		t.Errorf("%+v with %d reviews", out, len(r.reviewed))
	}
}
