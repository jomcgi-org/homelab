package workflows_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/payloadguard"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

func TestWorkflowIDConventions(t *testing.T) {
	if got := workflows.PRReviewWorkflowID("jomcgi-org", "homelab", 42); got != "pr-review/jomcgi-org/homelab/42" {
		t.Errorf("PRReviewWorkflowID = %q", got)
	}
	if got := workflows.WorkItemWorkflowID("homelab", "HOME", "HOME-100"); got != "wi/homelab/HOME/HOME-100" {
		t.Errorf("WorkItemWorkflowID = %q", got)
	}
	if got := workflows.ScheduledPassWorkflowID("orphan-sweep", "2026-12-13T21:00Z"); got != "pass/orphan-sweep/2026-12-13T21:00Z" {
		t.Errorf("ScheduledPassWorkflowID = %q", got)
	}
}

func newGuardedPRReviewEnv(t *testing.T) (*testsuite.TestWorkflowEnvironment, *activities.RunnerActivities, *review.ReviewApplyActivities) {
	t.Helper()
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	env.SetWorkerOptions(worker.Options{
		Interceptors: []interceptor.WorkerInterceptor{payloadguard.NewInterceptor(nil)},
	})
	runnerActs := &activities.RunnerActivities{}
	reviewActs := &review.ReviewApplyActivities{}
	env.RegisterWorkflow(workflows.PRReviewWorkflow)
	env.RegisterActivity(runnerActs)
	env.RegisterActivity(reviewActs)
	return env, runnerActs, reviewActs
}

func TestPRReviewWorkflowShadowModeLifecycle(t *testing.T) {
	env, runnerActs, reviewActs := newGuardedPRReviewEnv(t)

	turnID := "pr-review-jomcgi-org-homelab-9001-r1"
	actorName := activities.DeterministicActorName(turnID, 1)

	env.OnActivity(reviewActs.PrepareReview, mock.Anything, mock.Anything).Return(
		review.PrepareReviewResult{
			Action:              review.ActionReview,
			Owner:               "jomcgi-org",
			Repo:                "homelab",
			PRNumber:            9001,
			HeadSHA:             "abc1234",
			BaseSHA:             "base000",
			BasisHash:           "basis-hash-1",
			RulesDigest:         "rules-1",
			InvariantBaseDigest: "inv-1",
			StagedInputs: []activities.InputRef{
				{Name: "prompt.md", S3Key: "inputs/" + turnID + "/prompt.md", SHA256: "sha-p"},
			},
			TargetFiles:     []string{"pkg/a.go"},
			PromptInputName: "prompt.md",
		}, nil,
	).Once()

	env.OnActivity(runnerActs.AcquireReviewSlot, mock.Anything, mock.Anything).Return(
		activities.AcquireReviewSlotResult{Admitted: true, AdmissionID: "adm-" + turnID, State: "admitted"}, nil,
	).Once()
	env.OnActivity(runnerActs.ReserveGrant, mock.Anything, mock.Anything).Return(
		activities.ReserveGrantResult{GrantID: turnID, ActorName: actorName}, nil,
	).Once()
	env.OnActivity(runnerActs.CreateActor, mock.Anything, mock.Anything).Return(
		activities.CreateActorResult{ActorName: actorName, ActorUID: "uid-rev-1"}, nil,
	).Once()
	env.OnActivity(runnerActs.ActivateGrant, mock.Anything, mock.Anything).Return(nil).Once()
	env.OnActivity(runnerActs.CreateActorEgressPolicy, mock.Anything, mock.Anything).Return(nil).Once()
	env.OnActivity(runnerActs.ResumeActor, mock.Anything, mock.Anything).Return(
		activities.ResumeActorResult{Resumed: true, State: "ACTOR_STATE_RUNNING"}, nil,
	).Once()
	env.OnActivity(runnerActs.AwaitTurnCommit, mock.Anything, mock.Anything).Return(
		activities.AwaitTurnCommitResult{
			TurnID:         turnID,
			Committed:      true,
			ManifestKey:    "turns/" + turnID + "/manifest.json",
			ManifestSHA256: "man-sha-1",
			Outcome:        "succeeded",
		}, nil,
	).Once()
	env.OnActivity(runnerActs.RevokeGrant, mock.Anything, mock.Anything).Return(nil).Once()
	env.OnActivity(runnerActs.DeleteActor, mock.Anything, mock.Anything).Return(nil).Once()
	env.OnActivity(runnerActs.ReleaseReviewSlot, mock.Anything, mock.Anything).Return(nil).Once()

	var sawShadowInput review.VerifyAndPublishInput
	env.OnActivity(reviewActs.VerifyAndPublishReview, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		sawShadowInput = args.Get(1).(review.VerifyAndPublishInput)
		env.SignalWorkflow(workflows.SignalPRHeadUpdated, workflows.PRHeadSignal{
			HeadSHA:    "abc1234",
			DeliveryID: "del-close",
			Action:     "closed",
			Closed:     true,
		})
	}).Return(
		review.VerifyAndPublishResult{
			HeadSHA:           "abc1234",
			Verdict:           review.VerdictApproved,
			Conclusion:        review.ConclusionSuccess,
			ShadowMode:        true,
			ShadowDiffID:      "sdiff-1",
			ShadowParityMatch: true,
		}, nil,
	).Once()

	env.ExecuteWorkflow(workflows.PRReviewWorkflow, workflows.PRReviewInput{
		Owner:         "jomcgi-org",
		Repo:          "homelab",
		PRNumber:      9001,
		HeadSHA:       "abc1234",
		ShadowMode:    true,
		PoolKey:       "reviewer-v2",
		Atespace:      "factory-r-homelab",
		ActorTemplate: "reviewer-v2",
		ReviewerModel: "gpt-5.4",
		ReviewerCLI:   "codex",
	})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("PRReviewWorkflow(shadow): %v", err)
	}
	if !sawShadowInput.ShadowMode || sawShadowInput.ExpectedHeadSHA != "abc1234" || sawShadowInput.ManifestSHA256 != "man-sha-1" {
		t.Fatalf("unexpected VerifyAndPublishInput: %+v", sawShadowInput)
	}
	var out workflows.PRReviewResult
	if err := env.GetWorkflowResult(&out); err != nil {
		t.Fatalf("GetWorkflowResult: %v", err)
	}
	if out.Status != "closed" || out.Verdict != review.VerdictApproved || !out.ShadowMode || out.ReviewRounds != 1 {
		t.Fatalf("unexpected PRReviewResult: %+v", out)
	}
	env.AssertExpectations(t)
}

func TestPRReviewWorkflowActiveModePublish(t *testing.T) {
	env, runnerActs, reviewActs := newGuardedPRReviewEnv(t)

	turnID := "pr-review-jomcgi-org-homelab-9002-r1"
	actorName := activities.DeterministicActorName(turnID, 1)

	env.OnActivity(reviewActs.PrepareReview, mock.Anything, mock.Anything).Return(
		review.PrepareReviewResult{
			Action:      review.ActionReview,
			Owner:       "jomcgi-org",
			Repo:        "homelab",
			PRNumber:    9002,
			HeadSHA:     "sha-active",
			BasisHash:   "basis-active",
			TargetFiles: []string{"main.go"},
		}, nil,
	).Once()
	env.OnActivity(runnerActs.AcquireReviewSlot, mock.Anything, mock.Anything).Return(
		activities.AcquireReviewSlotResult{Admitted: true, AdmissionID: "adm-" + turnID, State: "admitted"}, nil,
	).Once()
	env.OnActivity(runnerActs.ReserveGrant, mock.Anything, mock.Anything).Return(
		activities.ReserveGrantResult{GrantID: turnID, ActorName: actorName}, nil,
	).Once()
	env.OnActivity(runnerActs.CreateActor, mock.Anything, mock.Anything).Return(
		activities.CreateActorResult{ActorName: actorName, ActorUID: "uid-act"}, nil,
	).Once()
	env.OnActivity(runnerActs.ActivateGrant, mock.Anything, mock.Anything).Return(nil).Once()
	env.OnActivity(runnerActs.CreateActorEgressPolicy, mock.Anything, mock.Anything).Return(nil).Once()
	env.OnActivity(runnerActs.ResumeActor, mock.Anything, mock.Anything).Return(
		activities.ResumeActorResult{Resumed: true, State: "ACTOR_STATE_RUNNING"}, nil,
	).Once()
	env.OnActivity(runnerActs.AwaitTurnCommit, mock.Anything, mock.Anything).Return(
		activities.AwaitTurnCommitResult{TurnID: turnID, Committed: true, ManifestSHA256: "man-act", Outcome: "succeeded"}, nil,
	).Once()
	env.OnActivity(runnerActs.RevokeGrant, mock.Anything, mock.Anything).Return(nil).Once()
	env.OnActivity(runnerActs.DeleteActor, mock.Anything, mock.Anything).Return(nil).Once()
	env.OnActivity(runnerActs.ReleaseReviewSlot, mock.Anything, mock.Anything).Return(nil).Once()
	env.OnActivity(reviewActs.VerifyAndPublishReview, mock.Anything, mock.Anything).Return(
		review.VerifyAndPublishResult{
			HeadSHA:             "sha-active",
			Verdict:             review.VerdictApproved,
			Conclusion:          review.ConclusionSuccess,
			ShadowMode:          false,
			PublishedCheckRunID: 123,
			PublishedCommentID:  456,
		}, nil,
	).Once()

	env.ExecuteWorkflow(workflows.PRReviewWorkflow, workflows.PRReviewInput{
		Owner:              "jomcgi-org",
		Repo:               "homelab",
		PRNumber:           9002,
		HeadSHA:            "sha-active",
		ShadowMode:         false,
		IdleTimeoutSeconds: 5,
	})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("PRReviewWorkflow(active): %v", err)
	}
	var out workflows.PRReviewResult
	if err := env.GetWorkflowResult(&out); err != nil {
		t.Fatalf("GetWorkflowResult: %v", err)
	}
	if out.Status != "idle" || out.Verdict != review.VerdictApproved || out.ShadowMode {
		t.Fatalf("unexpected active PRReviewResult: %+v", out)
	}
	env.AssertExpectations(t)
}

func TestPRReviewWorkflowFACT11HeadRaceCancelsRunningActor(t *testing.T) {
	env, runnerActs, reviewActs := newGuardedPRReviewEnv(t)

	// Round 1 (head-old) gets interrupted while blocked in AwaitTurnCommit by head-new signal!
	// Round 2 (head-new) completes cleanly via candidate reuse (or full turn) and publishes!
	env.OnActivity(reviewActs.PrepareReview, mock.Anything, mock.MatchedBy(func(in review.PrepareReviewInput) bool {
		return in.ExpectedHeadSHA == "head-old"
	})).Return(
		review.PrepareReviewResult{
			Action:      review.ActionReview,
			Owner:       "jomcgi-org",
			Repo:        "homelab",
			PRNumber:    9003,
			HeadSHA:     "head-old",
			BasisHash:   "basis-old",
			TargetFiles: []string{"a.go"},
		}, nil,
	).Once()

	env.OnActivity(reviewActs.PrepareReview, mock.Anything, mock.MatchedBy(func(in review.PrepareReviewInput) bool {
		return in.ExpectedHeadSHA == "head-new"
	})).Return(
		review.PrepareReviewResult{
			Action:            review.ActionReuse,
			Owner:             "jomcgi-org",
			Repo:              "homelab",
			PRNumber:          9003,
			HeadSHA:           "head-new",
			BasisHash:         "basis-new",
			CandidateReused:   true,
			ReusedCandidateID: "cand-new",
		}, nil,
	).Once()

	turn1 := "pr-review-jomcgi-org-homelab-9003-r1"
	actor1 := activities.DeterministicActorName(turn1, 1)

	env.OnActivity(runnerActs.AcquireReviewSlot, mock.Anything, mock.Anything).Return(
		activities.AcquireReviewSlotResult{Admitted: true, AdmissionID: "adm-" + turn1, State: "admitted"}, nil,
	).Once()
	env.OnActivity(runnerActs.ReserveGrant, mock.Anything, mock.Anything).Return(
		activities.ReserveGrantResult{GrantID: turn1, ActorName: actor1}, nil,
	).Once()
	env.OnActivity(runnerActs.CreateActor, mock.Anything, mock.Anything).Return(
		activities.CreateActorResult{ActorName: actor1, ActorUID: "uid-old"}, nil,
	).Once()
	env.OnActivity(runnerActs.ActivateGrant, mock.Anything, mock.Anything).Return(nil).Once()
	env.OnActivity(runnerActs.CreateActorEgressPolicy, mock.Anything, mock.Anything).Return(nil).Once()
	env.OnActivity(runnerActs.ResumeActor, mock.Anything, mock.Anything).Return(
		activities.ResumeActorResult{Resumed: true, State: "ACTOR_STATE_RUNNING"}, nil,
	).Once()

	var awaitCancelled atomic.Bool
	env.SetOnActivityCanceledListener(func(info *activity.Info) {
		if info.ActivityType.Name == "AwaitTurnCommit" {
			awaitCancelled.Store(true)
		}
	})
	stopAwait := make(chan struct{})
	t.Cleanup(func() { close(stopAwait) })
	env.OnActivity(runnerActs.AwaitTurnCommit, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, _ activities.AwaitTurnCommitInput) (activities.AwaitTurnCommitResult, error) {
			activity.RecordHeartbeat(ctx, "waiting")
			select {
			case <-ctx.Done():
				return activities.AwaitTurnCommitResult{}, temporal.NewCanceledError("superseded")
			case <-stopAwait:
				return activities.AwaitTurnCommitResult{}, temporal.NewCanceledError("test-done")
			}
		},
	).Once()

	// Fire newer HeadSHA signal 1 second after workflow starts while AwaitTurnCommit is running!
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(workflows.SignalPRHeadUpdated, workflows.PRHeadSignal{
			HeadSHA:    "head-new",
			DeliveryID: "del-race",
			Action:     "synchronize",
		})
	}, time.Second)

	var revokedReason, releasedReason string
	var deletedUID string
	env.OnActivity(runnerActs.RevokeGrant, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		revokedReason = args.Get(1).(activities.RevokeGrantInput).Reason
	}).Return(nil).Once()
	env.OnActivity(runnerActs.DeleteActor, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		deletedUID = args.Get(1).(activities.DeleteActorInput).ActorUID
	}).Return(nil).Once()
	env.OnActivity(runnerActs.ReleaseReviewSlot, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		releasedReason = args.Get(1).(activities.ReleaseReviewSlotInput).Reason
	}).Return(nil).Once()

	// VerifyAndPublishReview must ONLY be called for head-new (NEVER head-old!).
	env.OnActivity(reviewActs.VerifyAndPublishReview, mock.Anything, mock.MatchedBy(func(in review.VerifyAndPublishInput) bool {
		return in.ExpectedHeadSHA == "head-new" && in.CandidateReused
	})).Run(func(_ mock.Arguments) {
		env.SignalWorkflow(workflows.SignalPRHeadUpdated, workflows.PRHeadSignal{
			HeadSHA:    "head-new",
			DeliveryID: "del-close-after-race",
			Action:     "closed",
			Closed:     true,
		})
	}).Return(
		review.VerifyAndPublishResult{
			HeadSHA:    "head-new",
			Verdict:    review.VerdictApproved,
			Conclusion: review.ConclusionSuccess,
		}, nil,
	).Once()

	env.ExecuteWorkflow(workflows.PRReviewWorkflow, workflows.PRReviewInput{
		Owner:              "jomcgi-org",
		Repo:               "homelab",
		PRNumber:           9003,
		HeadSHA:            "head-old",
		IdleTimeoutSeconds: 5,
	})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("PRReviewWorkflow head-race: %v", err)
	}
	if !awaitCancelled.Load() {
		t.Fatal("expected AwaitTurnCommit to be cancelled immediately on newer HeadSHA")
	}
	if revokedReason != "superseded" || releasedReason != "superseded" || deletedUID != "uid-old" {
		t.Fatalf("expected superseded cleanup: revoke=%q release=%q uid=%q", revokedReason, releasedReason, deletedUID)
	}
	var out workflows.PRReviewResult
	if err := env.GetWorkflowResult(&out); err != nil {
		t.Fatalf("GetWorkflowResult: %v", err)
	}
	if out.HeadSHA != "head-new" || out.Verdict != review.VerdictApproved || out.ReviewRounds != 2 {
		t.Fatalf("unexpected head-race result: %+v", out)
	}
	env.AssertExpectations(t)
}

func TestPRReviewWorkflowFACT11HeadRaceCancelsQueuedAdmission(t *testing.T) {
	env, runnerActs, reviewActs := newGuardedPRReviewEnv(t)

	env.OnActivity(reviewActs.PrepareReview, mock.Anything, mock.MatchedBy(func(in review.PrepareReviewInput) bool {
		return in.ExpectedHeadSHA == "head-q1"
	})).Return(
		review.PrepareReviewResult{Action: review.ActionReview, Owner: "jomcgi-org", Repo: "homelab", PRNumber: 9004, HeadSHA: "head-q1"}, nil,
	).Once()

	var admitCancelled atomic.Bool
	env.SetOnActivityCanceledListener(func(info *activity.Info) {
		if info.ActivityType.Name == "AcquireReviewSlot" {
			admitCancelled.Store(true)
		}
	})
	stopAdmit := make(chan struct{})
	t.Cleanup(func() { close(stopAdmit) })
	env.OnActivity(runnerActs.AcquireReviewSlot, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, _ activities.AcquireReviewSlotInput) (activities.AcquireReviewSlotResult, error) {
			activity.RecordHeartbeat(ctx, "queued")
			select {
			case <-ctx.Done():
				return activities.AcquireReviewSlotResult{}, temporal.NewCanceledError("superseded")
			case <-stopAdmit:
				return activities.AcquireReviewSlotResult{}, temporal.NewCanceledError("test-done")
			}
		},
	).Once()

	// Cancel admission when PR closes while queued.
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(workflows.SignalPRHeadUpdated, workflows.PRHeadSignal{
			HeadSHA:    "head-q1",
			DeliveryID: "del-close-queued",
			Action:     "closed",
			Closed:     true,
		})
	}, time.Second)

	var cancelCalled bool
	env.OnActivity(runnerActs.CancelReviewSlot, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		cancelCalled = args.Get(1).(activities.CancelReviewSlotInput).Reason == "superseded"
	}).Return(nil).Once()

	env.ExecuteWorkflow(workflows.PRReviewWorkflow, workflows.PRReviewInput{
		Owner:    "jomcgi-org",
		Repo:     "homelab",
		PRNumber: 9004,
		HeadSHA:  "head-q1",
	})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("PRReviewWorkflow queued cancel: %v", err)
	}
	if !admitCancelled.Load() || !cancelCalled {
		t.Fatalf("expected AcquireReviewSlot cancelled and CancelReviewSlot called: admit=%v cancel=%v", admitCancelled.Load(), cancelCalled)
	}
	var out workflows.PRReviewResult
	if err := env.GetWorkflowResult(&out); err != nil {
		t.Fatalf("GetWorkflowResult: %v", err)
	}
	if out.Status != "closed" {
		t.Fatalf("expected closed status, got %+v", out)
	}
	env.AssertExpectations(t)
}

func TestPRReviewWorkflowAuthorApprovedSkipsTurn(t *testing.T) {
	env, _, reviewActs := newGuardedPRReviewEnv(t)

	env.OnActivity(reviewActs.PrepareReview, mock.Anything, mock.Anything).Return(
		review.PrepareReviewResult{
			Action:               review.ActionAuthorApproved,
			Owner:                "jomcgi-org",
			Repo:                 "homelab",
			PRNumber:             9005,
			HeadSHA:              "joe-head-1",
			AuthorApproved:       true,
			AuthorApprovedReason: "Joe's approval by authorship: author jomcgi, 1 push, all by jomcgi.",
		}, nil,
	).Once()

	// Note: NO AcquireReviewSlot, ReserveGrant, or CreateActor expectations!
	env.OnActivity(reviewActs.VerifyAndPublishReview, mock.Anything, mock.MatchedBy(func(in review.VerifyAndPublishInput) bool {
		return in.AuthorApproved && in.ExpectedHeadSHA == "joe-head-1"
	})).Return(
		review.VerifyAndPublishResult{
			HeadSHA:    "joe-head-1",
			Verdict:    review.VerdictAuthorApproved,
			Conclusion: review.ConclusionSuccess,
		}, nil,
	).Once()

	env.ExecuteWorkflow(workflows.PRReviewWorkflow, workflows.PRReviewInput{
		Owner:              "jomcgi-org",
		Repo:               "homelab",
		PRNumber:           9005,
		HeadSHA:            "joe-head-1",
		IdleTimeoutSeconds: 5,
	})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("PRReviewWorkflow(authorApproved): %v", err)
	}
	var out workflows.PRReviewResult
	if err := env.GetWorkflowResult(&out); err != nil {
		t.Fatalf("GetWorkflowResult: %v", err)
	}
	if out.Verdict != review.VerdictAuthorApproved {
		t.Fatalf("expected author_approved verdict, got %+v", out)
	}
	env.AssertExpectations(t)
}

func TestPRReviewWorkflowCandidateReuseSkipsTurn(t *testing.T) {
	env, _, reviewActs := newGuardedPRReviewEnv(t)

	env.OnActivity(reviewActs.PrepareReview, mock.Anything, mock.Anything).Return(
		review.PrepareReviewResult{
			Action:            review.ActionReuse,
			Owner:             "jomcgi-org",
			Repo:              "homelab",
			PRNumber:          9006,
			HeadSHA:           "reused-head-1",
			BasisHash:         "basis-reuse-1",
			CandidateReused:   true,
			ReusedCandidateID: "cand-prev-1",
		}, nil,
	).Once()

	env.OnActivity(reviewActs.VerifyAndPublishReview, mock.Anything, mock.MatchedBy(func(in review.VerifyAndPublishInput) bool {
		return in.CandidateReused && in.ReusedCandidateID == "cand-prev-1"
	})).Return(
		review.VerifyAndPublishResult{
			HeadSHA:    "reused-head-1",
			Verdict:    review.VerdictApproved,
			Conclusion: review.ConclusionSuccess,
		}, nil,
	).Once()

	env.ExecuteWorkflow(workflows.PRReviewWorkflow, workflows.PRReviewInput{
		Owner:              "jomcgi-org",
		Repo:               "homelab",
		PRNumber:           9006,
		HeadSHA:            "reused-head-1",
		IdleTimeoutSeconds: 5,
	})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("PRReviewWorkflow(candidateReuse): %v", err)
	}
	var out workflows.PRReviewResult
	if err := env.GetWorkflowResult(&out); err != nil {
		t.Fatalf("GetWorkflowResult: %v", err)
	}
	if out.Verdict != review.VerdictApproved {
		t.Fatalf("expected approved verdict on reuse, got %+v", out)
	}
	env.AssertExpectations(t)
}

func TestContinueAsNewDrainsBufferedSignals(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	env.SetWorkerOptions(worker.Options{
		Interceptors: []interceptor.WorkerInterceptor{payloadguard.NewInterceptor(nil)},
	})

	// Test DrainHandlersAndSignals helper directly inside a workflow execution.
	drainTestWF := func(ctx workflow.Context, in workflows.PRReviewInput) (workflows.PRReviewInput, error) {
		state := in
		ch := workflow.GetSignalChannel(ctx, workflows.SignalPRHeadUpdated)
		drain := func() bool {
			var sig workflows.PRHeadSignal
			if !ch.ReceiveAsync(&sig) {
				return false
			}
			if sig.HeadSHA != "" {
				state.HeadSHA = sig.HeadSHA
				state.ReviewRounds++
			}
			return true
		}
		if err := workflows.DrainHandlersAndSignals(ctx, nil, drain); err != nil {
			return workflows.PRReviewInput{}, err
		}
		return state, workflow.NewContinueAsNewError(ctx, "PRReviewWorkflow", state)
	}

	env.RegisterWorkflow(drainTestWF)
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(workflows.SignalPRHeadUpdated, workflows.PRHeadSignal{HeadSHA: "sha-2", DeliveryID: "d2"})
		env.SignalWorkflow(workflows.SignalPRHeadUpdated, workflows.PRHeadSignal{HeadSHA: "sha-3", DeliveryID: "d3"})
	}, 0)

	env.ExecuteWorkflow(drainTestWF, workflows.PRReviewInput{
		Owner:    "jomcgi-org",
		Repo:     "homelab",
		PRNumber: 9007,
		HeadSHA:  "sha-1",
	})
	err := env.GetWorkflowError()
	var canErr *workflow.ContinueAsNewError
	if !errors.As(err, &canErr) {
		t.Fatalf("expected ContinueAsNewError, got %v", err)
	}
}

func TestWorkItemWorkflow(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	env.SetWorkerOptions(worker.Options{
		Interceptors: []interceptor.WorkerInterceptor{payloadguard.NewInterceptor(nil)},
	})
	env.RegisterWorkflow(workflows.WorkItemWorkflow)

	env.ExecuteWorkflow(workflows.WorkItemWorkflow, workflows.WorkItemInput{
		Binding:  "homelab",
		Project:  "HOME",
		IssueKey: "HOME-2000",
	})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("WorkItemWorkflow: %v", err)
	}
	var out workflows.WorkItemResult
	if err := env.GetWorkflowResult(&out); err != nil {
		t.Fatalf("GetWorkflowResult: %v", err)
	}
	if out.TurnSequence != 1 || out.Status != "completed" {
		t.Fatalf("unexpected WorkItemResult: %+v", out)
	}
}

func TestScheduledPassWorkflow(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	env.SetWorkerOptions(worker.Options{
		Interceptors: []interceptor.WorkerInterceptor{payloadguard.NewInterceptor(nil)},
	})
	acts := &activities.RunnerActivities{}
	env.RegisterWorkflow(workflows.ScheduledPassWorkflow)
	env.RegisterActivity(acts)

	env.ExecuteWorkflow(workflows.ScheduledPassWorkflow, workflows.ScheduledPassInput{
		PassName: "orphan-sweep",
		Bucket:   "2026-12-13T21:00Z",
	})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("ScheduledPassWorkflow: %v", err)
	}
	var out workflows.ScheduledPassResult
	if err := env.GetWorkflowResult(&out); err != nil {
		t.Fatalf("GetWorkflowResult: %v", err)
	}
	if out.Status != "completed" || out.PassName != "orphan-sweep" {
		t.Fatalf("unexpected ScheduledPassResult: %+v", out)
	}
}

func TestPilotTurnWorkflowHappyPathAndCleanup(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	env.SetWorkerOptions(worker.Options{
		Interceptors: []interceptor.WorkerInterceptor{payloadguard.NewInterceptor(nil)},
	})
	acts := &activities.RunnerActivities{}
	env.RegisterWorkflow(workflows.PilotTurnWorkflow)
	env.RegisterActivity(acts)

	actorName := activities.DeterministicActorName("pilot-turn-1", 1)
	var gotReserve activities.ReserveGrantInput
	env.OnActivity(acts.ReserveGrant, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		gotReserve = args.Get(1).(activities.ReserveGrantInput)
	}).Return(
		activities.ReserveGrantResult{GrantID: "grant-1", ActorName: actorName}, nil,
	).Once()
	env.OnActivity(acts.CreateActor, mock.Anything, mock.Anything).Return(
		activities.CreateActorResult{ActorName: actorName, ActorUID: "uid-abc"}, nil,
	).Once()
	env.OnActivity(acts.ActivateGrant, mock.Anything, mock.Anything).Return(nil).Once()
	env.OnActivity(acts.CreateActorEgressPolicy, mock.Anything, activities.CreateActorEgressPolicyInput{
		Atespace:  "factory-r-homelab",
		ActorName: actorName,
	}).Return(nil).Once()
	env.OnActivity(acts.ResumeActor, mock.Anything, mock.Anything).Return(
		activities.ResumeActorResult{Resumed: true, State: "ACTOR_STATE_RUNNING"}, nil,
	).Once()
	env.OnActivity(acts.AwaitTurnCommit, mock.Anything, mock.Anything).Return(
		activities.AwaitTurnCommitResult{
			TurnID:         "pilot-turn-1",
			Committed:      true,
			ManifestKey:    "v2/runs/pilot/0001-pilot-turn-1/manifest.json",
			ManifestSHA256: "deadbeef",
			Outcome:        "succeeded",
		}, nil,
	).Once()
	env.OnActivity(acts.RevokeGrant, mock.Anything, activities.RevokeGrantInput{
		GrantID: "grant-1",
		Reason:  "completed",
	}).Return(nil).Once()
	env.OnActivity(acts.DeleteActor, mock.Anything, activities.DeleteActorInput{
		Atespace:  "factory-r-homelab",
		ActorName: actorName,
		ActorUID:  "uid-abc",
	}).Return(nil).Once()

	env.ExecuteWorkflow(workflows.PilotTurnWorkflow, workflows.PilotTurnInput{
		TurnID:        "pilot-turn-1",
		Generation:    1,
		Atespace:      "factory-r-homelab",
		ActorTemplate: "coder-v2",
		Pool:          "coder-v2",
		PoolNamespace: "substrate-pilot-systrap",
		PoolName:      "pilot-systrap",
		InputManifest: "v2/base/homelab/main.bundle",
		InputKeys: []activities.InputRef{
			{Name: "session/cli_state.jsonl.gz", S3Key: "turns/prev/session/cli_state.jsonl.gz", SHA256: "abc123"},
		},
		CLI:            "command",
		Command:        []string{"echo", "hello"},
		ModelAllowlist: []string{"claude-sonnet-4-6"},
	})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("PilotTurnWorkflow: %v", err)
	}
	if gotReserve.Assignment == nil || gotReserve.Assignment.CLI != "command" || len(gotReserve.Assignment.Command) != 2 {
		t.Fatalf("expected PilotTurnWorkflow to forward assignment into ReserveGrant, got %+v", gotReserve.Assignment)
	}
	if gotReserve.PoolNamespace != "substrate-pilot-systrap" || gotReserve.PoolName != "pilot-systrap" {
		t.Fatalf("expected pool fields forwarded, got %+v", gotReserve)
	}
	if len(gotReserve.InputKeys) != 1 || gotReserve.InputKeys[0].S3Key != "turns/prev/session/cli_state.jsonl.gz" {
		t.Fatalf("expected InputKeys forwarded into ReserveGrant, got %+v", gotReserve.InputKeys)
	}
	var out workflows.PilotTurnResult
	if err := env.GetWorkflowResult(&out); err != nil {
		t.Fatalf("GetWorkflowResult: %v", err)
	}
	if out.ActorUID != "uid-abc" || out.ManifestSHA256 != "deadbeef" || out.Outcome != "succeeded" {
		t.Fatalf("unexpected PilotTurnResult: %+v", out)
	}
	env.AssertExpectations(t)
}

func TestPilotTurnWorkflowCleansUpOnFailure(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	acts := &activities.RunnerActivities{}
	env.RegisterWorkflow(workflows.PilotTurnWorkflow)
	env.RegisterActivity(acts)

	actorName := activities.DeterministicActorName("pilot-turn-fail", 1)
	env.OnActivity(acts.ReserveGrant, mock.Anything, mock.Anything).Return(
		activities.ReserveGrantResult{GrantID: "grant-fail", ActorName: actorName}, nil,
	).Once()
	env.OnActivity(acts.CreateActor, mock.Anything, mock.Anything).Return(
		activities.CreateActorResult{ActorName: actorName, ActorUID: "uid-fail"}, nil,
	).Once()
	env.OnActivity(acts.ActivateGrant, mock.Anything, mock.Anything).Return(nil).Once()
	env.OnActivity(acts.CreateActorEgressPolicy, mock.Anything, mock.Anything).Return(nil).Once()
	env.OnActivity(acts.ResumeActor, mock.Anything, mock.Anything).Return(
		activities.ResumeActorResult{Resumed: true, State: "ACTOR_STATE_RUNNING"}, nil,
	).Once()
	env.OnActivity(acts.AwaitTurnCommit, mock.Anything, mock.Anything).Return(
		activities.AwaitTurnCommitResult{}, errors.New("actor crashed"),
	).Once()

	revoked := false
	deleted := false
	env.OnActivity(acts.RevokeGrant, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		in := args.Get(1).(activities.RevokeGrantInput)
		if in.Reason == "failed" {
			revoked = true
		}
	}).Return(nil).Once()
	env.OnActivity(acts.DeleteActor, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		in := args.Get(1).(activities.DeleteActorInput)
		if in.ActorUID == "uid-fail" {
			deleted = true
		}
	}).Return(nil).Once()

	env.ExecuteWorkflow(workflows.PilotTurnWorkflow, workflows.PilotTurnInput{
		TurnID:        "pilot-turn-fail",
		Generation:    1,
		Atespace:      "factory-r-homelab",
		ActorTemplate: "coder-v2",
	})
	if err := env.GetWorkflowError(); err == nil {
		t.Fatal("expected workflow error when AwaitTurnCommit fails")
	}
	if !revoked || !deleted {
		t.Fatalf("expected disconnected cleanup on failure: revoked=%v deleted=%v", revoked, deleted)
	}
}
