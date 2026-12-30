package workflows_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/payloadguard"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

func newGuardedWorkItemEnv(t *testing.T) (*testsuite.TestWorkflowEnvironment, *activities.RunnerActivities, *author.AuthorApplyActivities) {
	t.Helper()
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	env.SetWorkerOptions(worker.Options{
		Interceptors: []interceptor.WorkerInterceptor{payloadguard.NewInterceptor(nil)},
	})
	runnerActs := &activities.RunnerActivities{}
	authorActs := &author.AuthorApplyActivities{}
	env.RegisterWorkflow(workflows.WorkItemWorkflow)
	env.RegisterActivity(runnerActs)
	env.RegisterActivity(authorActs)
	// Each metered run reports its outcome.
	env.OnActivity(authorActs.OutcomeBaseline, mock.Anything, mock.Anything).Return(author.OutcomeSpend{SettledUnits: 1}, nil).Maybe()
	env.OnActivity(authorActs.RecordOutcome, mock.Anything, mock.MatchedBy(func(in author.OutcomeInput) bool {
		return in.Kind == author.OutcomePR && in.RunID != "" && in.BaselineUnits == 1
	})).Return(author.OutcomeSpend{SettledUnits: testSpend}, nil).Maybe()
	return env, runnerActs, authorActs
}

const testSpend = 7

func mockTurnLifecycle(
	env *testsuite.TestWorkflowEnvironment,
	runnerActs *activities.RunnerActivities,
	turnID string,
	actorUID string,
) {
	env.OnActivity(runnerActs.ReserveGrant, mock.Anything, mock.MatchedBy(func(in activities.ReserveGrantInput) bool {
		return in.TurnID == turnID
	})).Return(activities.ReserveGrantResult{GrantID: turnID, ActorName: "actor-" + turnID}, nil).Once()
	env.OnActivity(runnerActs.CreateActor, mock.Anything, mock.MatchedBy(func(in activities.CreateActorInput) bool {
		return in.ActorName == "actor-"+turnID
	})).Return(activities.CreateActorResult{ActorName: "actor-" + turnID, ActorUID: actorUID}, nil).Once()
	env.OnActivity(runnerActs.ActivateGrant, mock.Anything, mock.MatchedBy(func(in activities.ActivateGrantInput) bool {
		return in.TurnID == turnID && in.ActorUID == actorUID
	})).Return(nil).Once()
	env.OnActivity(runnerActs.CreateActorEgressPolicy, mock.Anything, mock.MatchedBy(func(in activities.CreateActorEgressPolicyInput) bool {
		return in.ActorName == "actor-"+turnID
	})).Return(nil).Once()
	env.OnActivity(runnerActs.ResumeActor, mock.Anything, mock.MatchedBy(func(in activities.ResumeActorInput) bool {
		return in.ActorName == "actor-"+turnID
	})).Return(activities.ResumeActorResult{Resumed: true, State: "ACTOR_STATE_RUNNING"}, nil).Once()
	env.OnActivity(runnerActs.AwaitTurnCommit, mock.Anything, mock.MatchedBy(func(in activities.AwaitTurnCommitInput) bool {
		return in.TurnID == turnID
	})).Return(activities.AwaitTurnCommitResult{
		TurnID:         turnID,
		Committed:      true,
		ManifestKey:    "turns/" + turnID + "/manifest.json",
		ManifestSHA256: "man-" + turnID,
		Outcome:        "succeeded",
	}, nil).Once()
	env.OnActivity(runnerActs.RevokeGrant, mock.Anything, mock.MatchedBy(func(in activities.RevokeGrantInput) bool {
		return in.TurnID == turnID
	})).Return(nil).Once()
	env.OnActivity(runnerActs.DeleteActor, mock.Anything, mock.MatchedBy(func(in activities.DeleteActorInput) bool {
		return in.ActorUID == actorUID
	})).Return(nil).Once()
}

func TestWorkItemWorkflowHotPrePushLoopAndDelivery(t *testing.T) {
	env, runnerActs, authorActs := newGuardedWorkItemEnv(t)
	budget := author.WorkItemBudget{IssueKey: "HOME-3100", RunID: "default-test-run-id"}
	env.OnActivity(authorActs.AllocateWorkItemBudget, mock.Anything, budget).Return(nil).Once()
	env.OnActivity(authorActs.ReclaimWorkItemBudget, mock.Anything, budget).Return(nil).Once()

	// Blocker admission passes immediately.
	env.OnActivity(authorActs.CheckBlockerAdmission, mock.Anything, mock.Anything).Return(
		author.BlockerAdmissionDecision{Admitted: true}, nil,
	).Once()

	// Round 1: author turn 1 -> pre-push review finds 1 blocking defect.
	t1 := workflows.WorkItemAuthorTurnID("HOME", "HOME-3100", "default-test-run-id", 1) + ".wi.HOME-3100"
	r1 := workflows.WorkItemPrePushTurnID("HOME", "HOME-3100", "default-test-run-id", 1, 1) + ".wi.HOME-3100"
	mockTurnLifecycle(env, runnerActs, t1, "uid-t1")
	env.OnActivity(authorActs.StageAuthorInputs, mock.Anything, mock.MatchedBy(func(in author.StageAuthorInputsInput) bool {
		return in.TurnID == t1 && in.PriorSessionTurnID == "" && len(in.BlockingFindingNotes) == 0
	})).Return(author.StageAuthorInputsResult{}, nil).Once()
	env.OnActivity(authorActs.InspectAuthorTurn, mock.Anything, mock.MatchedBy(func(in author.InspectAuthorTurnInput) bool {
		return in.TurnID == t1
	})).Return(author.InspectAuthorTurnResult{
		ArtifactOutcome:     author.TurnOutcomeChanges,
		BaseSHA:             "base000",
		HeadSHA:             "head111",
		TreeSHA:             "tree111",
		Branch:              "factory/home-3100",
		SessionArchived:     true,
		SessionBlobKey:      "session/cli_state.jsonl.gz",
		FrozenTitle:         "feat: HOME-3100",
		FrozenBodyKey:       "frozen_pr_body.md",
		BasisHash:           "basis-1",
		RulesDigest:         "rules-1",
		InvariantBaseDigest: "inv-1",
		TargetFiles:         []string{"pkg/a.go"},
	}, nil).Once()

	env.OnActivity(runnerActs.AcquireReviewSlot, mock.Anything, mock.MatchedBy(func(in activities.AcquireReviewSlotInput) bool {
		return in.AdmissionID == "adm-"+r1 && in.Kind == "pre_push"
	})).Return(activities.AcquireReviewSlotResult{Admitted: true, AdmissionID: "adm-" + r1, State: "admitted"}, nil).Once()
	mockTurnLifecycle(env, runnerActs, r1, "uid-r1")
	env.OnActivity(authorActs.StagePrePushReviewInputs, mock.Anything, mock.MatchedBy(func(in author.StagePrePushReviewInputsInput) bool {
		return in.ReviewTurnID == r1 && in.AuthorTurnID == t1
	})).Return(author.StagePrePushReviewInputsResult{PromptInputName: "prompt.md"}, nil).Once()
	env.OnActivity(runnerActs.ReleaseReviewSlot, mock.Anything, mock.MatchedBy(func(in activities.ReleaseReviewSlotInput) bool {
		return in.AdmissionID == "adm-"+r1
	})).Return(nil).Once()
	env.OnActivity(authorActs.EvaluatePrePushReview, mock.Anything, mock.MatchedBy(func(in author.EvaluatePrePushReviewInput) bool {
		return in.ReviewTurnID == r1 && in.ManifestSHA256 == "man-"+r1
	})).Return(author.EvaluatePrePushReviewResult{
		Passed:               false,
		CoverageComplete:     true,
		BlockingCount:        1,
		BlockingFindingNotes: []string{"[high] pkg/a.go:nil-check: guard nil pointer"},
	}, nil).Once()

	// Round 2: author turn 2 resumes .jsonl session with blocking findings -> pre-push review passes!
	t2 := workflows.WorkItemAuthorTurnID("HOME", "HOME-3100", "default-test-run-id", 2) + ".wi.HOME-3100"
	r2 := workflows.WorkItemPrePushTurnID("HOME", "HOME-3100", "default-test-run-id", 2, 2) + ".wi.HOME-3100"
	mockTurnLifecycle(env, runnerActs, t2, "uid-t2")
	env.OnActivity(authorActs.StageAuthorInputs, mock.Anything, mock.MatchedBy(func(in author.StageAuthorInputsInput) bool {
		return in.TurnID == t2 && in.PriorSessionTurnID == t1 && len(in.BlockingFindingNotes) == 1
	})).Return(author.StageAuthorInputsResult{SessionResumed: true}, nil).Once()
	env.OnActivity(authorActs.InspectAuthorTurn, mock.Anything, mock.MatchedBy(func(in author.InspectAuthorTurnInput) bool {
		return in.TurnID == t2
	})).Return(author.InspectAuthorTurnResult{
		ArtifactOutcome:     author.TurnOutcomeChanges,
		BaseSHA:             "base000",
		HeadSHA:             "head222",
		TreeSHA:             "tree222",
		Branch:              "factory/home-3100",
		SessionArchived:     true,
		SessionBlobKey:      "session/cli_state.jsonl.gz",
		FrozenTitle:         "feat: HOME-3100",
		FrozenBodyKey:       "frozen_pr_body.md",
		BasisHash:           "basis-2",
		RulesDigest:         "rules-1",
		InvariantBaseDigest: "inv-1",
		TargetFiles:         []string{"pkg/a.go"},
	}, nil).Once()

	env.OnActivity(runnerActs.AcquireReviewSlot, mock.Anything, mock.MatchedBy(func(in activities.AcquireReviewSlotInput) bool {
		return in.AdmissionID == "adm-"+r2 && in.Kind == "pre_push"
	})).Return(activities.AcquireReviewSlotResult{Admitted: true, AdmissionID: "adm-" + r2, State: "admitted"}, nil).Once()
	mockTurnLifecycle(env, runnerActs, r2, "uid-r2")
	env.OnActivity(authorActs.StagePrePushReviewInputs, mock.Anything, mock.MatchedBy(func(in author.StagePrePushReviewInputsInput) bool {
		return in.ReviewTurnID == r2 && in.AuthorTurnID == t2
	})).Return(author.StagePrePushReviewInputsResult{PromptInputName: "prompt.md"}, nil).Once()
	env.OnActivity(runnerActs.ReleaseReviewSlot, mock.Anything, mock.MatchedBy(func(in activities.ReleaseReviewSlotInput) bool {
		return in.AdmissionID == "adm-"+r2
	})).Return(nil).Once()
	env.OnActivity(authorActs.EvaluatePrePushReview, mock.Anything, mock.MatchedBy(func(in author.EvaluatePrePushReviewInput) bool {
		return in.ReviewTurnID == r2 && in.ManifestSHA256 == "man-"+r2
	})).Return(author.EvaluatePrePushReviewResult{
		Passed:           true,
		CoverageComplete: true,
		CandidateSaved:   true,
	}, nil).Once()

	// PublishVerifiedBundle MUST enforce NoRebaseAfterReview=true and PrePushReviewedHeadSHA="head222".
	env.OnActivity(authorActs.PublishVerifiedBundle, mock.Anything, mock.MatchedBy(func(in author.PublishVerifiedBundleInput) bool {
		return in.AuthorTurnID == t2 && in.NoRebaseAfterReview && in.PrePushReviewedHeadSHA == "head222" && in.HeadSHA == "head222"
	})).Return(author.PublishVerifiedBundleResult{
		Pushed:   true,
		HeadSHA:  "head222",
		TreeSHA:  "tree222",
		Branch:   "factory/home-3100",
		PRNumber: 9100,
		PRNodeID: "PR_9100",
	}, nil).Once()

	// Delivery poll 1: ready_to_enqueue -> EnqueuePullRequest -> poll 2: merged!
	env.OnActivity(authorActs.CheckDeliveryStatus, mock.Anything, mock.Anything).Return(
		author.CheckDeliveryStatusResult{State: "ready_to_enqueue", ReadyToEnqueue: true, PRNodeID: "PR_9100"}, nil,
	).Once()
	env.OnActivity(authorActs.EnqueuePullRequest, mock.Anything, mock.MatchedBy(func(in author.EnqueuePullRequestInput) bool {
		return in.PRNumber == 9100 && in.ExpectedHeadSHA == "head222"
	})).Return(author.EnqueuePullRequestResult{Enqueued: true, QueueState: "QUEUED"}, nil).Once()
	env.OnActivity(authorActs.CheckDeliveryStatus, mock.Anything, mock.Anything).Return(
		author.CheckDeliveryStatusResult{State: "merged", Merged: true, HeadSHA: "head222"}, nil,
	).Once()
	env.OnActivity(authorActs.RecordTrackerReceipt, mock.Anything, mock.MatchedBy(func(in author.RecordTrackerReceiptInput) bool {
		return in.Kind == "run_receipt" && in.Status == "merged"
	})).Return(author.RecordTrackerReceiptResult{ID: 500, Revision: 1, Created: true}, nil).Once()

	env.ExecuteWorkflow(workflows.WorkItemWorkflow, workflows.WorkItemInput{
		BudgetEnabled:       true,
		Binding:             "homelab",
		Project:             "HOME",
		IssueKey:            "HOME-3100",
		IssueID:             3100,
		BaseSHA:             "base000",
		DeliveryPollSeconds: 1,
	})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("WorkItemWorkflow happy path: %v", err)
	}
	var out workflows.WorkItemResult
	if err := env.GetWorkflowResult(&out); err != nil {
		t.Fatalf("GetWorkflowResult: %v", err)
	}
	if out.Status != "completed" || out.TurnSequence != 2 || out.PrePushRounds != 2 || out.PRNumber != 9100 || out.HeadSHA != "head222" {
		t.Fatalf("unexpected WorkItemResult: %+v", out)
	}
	env.AssertExpectations(t)
}

func TestWorkItemWorkflowHOME138StopCancelsRunningTurnAndCompensates(t *testing.T) {
	env, runnerActs, authorActs := newGuardedWorkItemEnv(t)
	budget := author.WorkItemBudget{IssueKey: "HOME-3101", RunID: "default-test-run-id"}
	env.OnActivity(authorActs.AllocateWorkItemBudget, mock.Anything, budget).Return(nil).Once()
	env.OnActivity(authorActs.ReclaimWorkItemBudget, mock.Anything, budget).Return(nil).Once()

	env.OnActivity(authorActs.CheckBlockerAdmission, mock.Anything, mock.Anything).Return(
		author.BlockerAdmissionDecision{Admitted: true}, nil,
	).Once()

	t1 := workflows.WorkItemAuthorTurnID("HOME", "HOME-3101", "default-test-run-id", 1) + ".wi.HOME-3101"
	env.OnActivity(runnerActs.ReserveGrant, mock.Anything, mock.Anything).Return(
		activities.ReserveGrantResult{GrantID: t1, ActorName: "actor-" + t1}, nil,
	).Once()
	env.OnActivity(authorActs.StageAuthorInputs, mock.Anything, mock.Anything).Return(
		author.StageAuthorInputsResult{}, nil,
	).Once()
	env.OnActivity(runnerActs.CreateActor, mock.Anything, mock.Anything).Return(
		activities.CreateActorResult{ActorName: "actor-" + t1, ActorUID: "uid-stop-1"}, nil,
	).Once()
	env.OnActivity(runnerActs.ActivateGrant, mock.Anything, mock.Anything).Return(nil).Once()
	env.OnActivity(runnerActs.CreateActorEgressPolicy, mock.Anything, mock.Anything).Return(nil).Once()
	env.OnActivity(runnerActs.ResumeActor, mock.Anything, mock.Anything).Return(
		activities.ResumeActorResult{Resumed: true}, nil,
	).Once()

	var awaitCancelled atomic.Bool
	env.SetOnActivityCanceledListener(func(info *activity.Info) {
		if info.ActivityType.Name == "AwaitTurnCommit" {
			awaitCancelled.Store(true)
		}
	})
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	env.OnActivity(runnerActs.AwaitTurnCommit, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, _ activities.AwaitTurnCommitInput) (activities.AwaitTurnCommitResult, error) {
			activity.RecordHeartbeat(ctx, "running")
			select {
			case <-ctx.Done():
				return activities.AwaitTurnCommitResult{}, temporal.NewCanceledError("stopped")
			case <-done:
				return activities.AwaitTurnCommitResult{}, temporal.NewCanceledError("test-done")
			}
		},
	).Once()

	// Fire monotonic stop signal while author turn is running!
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(workflows.SignalWorkItemStop, workflows.WorkItemStopSignal{
			StopGeneration: 1,
			RequestedBy:    "joe",
			Reason:         "abort run",
		})
	}, time.Second)

	env.OnActivity(runnerActs.RevokeGrant, mock.Anything, mock.MatchedBy(func(in activities.RevokeGrantInput) bool {
		return in.Reason == "stopped"
	})).Return(nil).Once()
	env.OnActivity(runnerActs.DeleteActor, mock.Anything, mock.MatchedBy(func(in activities.DeleteActorInput) bool {
		return in.ActorUID == "uid-stop-1"
	})).Return(nil).Once()
	env.OnActivity(authorActs.RecordStopGeneration, mock.Anything, mock.Anything).Return(
		author.RecordStopGenerationResult{WorkItemKey: "default-test-workflow-id", StopGeneration: 1, State: "stopped"}, nil,
	).Once()
	env.OnActivity(authorActs.CompensateStop, mock.Anything, mock.MatchedBy(func(in author.StopCompensationInput) bool {
		return in.StopGeneration == 1 && in.RequestedBy == "joe"
	})).Return(author.StopCompensationResult{CompensatedCount: 1, Summary: "closed late PR"}, nil).Once()

	env.ExecuteWorkflow(workflows.WorkItemWorkflow, workflows.WorkItemInput{
		BudgetEnabled: true,
		Binding:       "homelab",
		Project:       "HOME",
		IssueKey:      "HOME-3101",
		IssueID:       3101,
		BaseSHA:       "base000",
	})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("WorkItemWorkflow stop race: %v", err)
	}
	if !awaitCancelled.Load() {
		t.Fatal("expected AwaitTurnCommit cancelled on stop signal")
	}
	var out workflows.WorkItemResult
	if err := env.GetWorkflowResult(&out); err != nil {
		t.Fatalf("GetWorkflowResult: %v", err)
	}
	if out.Status != "stopped" || out.StopGeneration != 1 || out.CompensatedCount != 1 {
		t.Fatalf("unexpected stop result: %+v", out)
	}
	env.AssertExpectations(t)
}

func TestWorkItemWorkflowHOME1513MergeQueueRecoveryCapsAtTwoRequeues(t *testing.T) {
	env, runnerActs, authorActs := newGuardedWorkItemEnv(t)

	env.OnActivity(authorActs.CheckBlockerAdmission, mock.Anything, mock.Anything).Return(
		author.BlockerAdmissionDecision{Admitted: true}, nil,
	).Once()
	t1 := workflows.WorkItemAuthorTurnID("HOME", "HOME-3102", "default-test-run-id", 1)
	mockTurnLifecycle(env, runnerActs, t1, "uid-mq-1")
	env.OnActivity(authorActs.StageAuthorInputs, mock.Anything, mock.Anything).Return(author.StageAuthorInputsResult{}, nil).Once()
	env.OnActivity(authorActs.InspectAuthorTurn, mock.Anything, mock.Anything).Return(author.InspectAuthorTurnResult{
		ArtifactOutcome: author.TurnOutcomeChanges,
		BaseSHA:         "base000",
		HeadSHA:         "head-mq",
		TreeSHA:         "tree-mq",
		Branch:          "factory/home-3102",
		FrozenTitle:     "feat: mq",
		FrozenBodyKey:   "frozen_pr_body.md",
	}, nil).Once()
	env.OnActivity(authorActs.PublishVerifiedBundle, mock.Anything, mock.Anything).Return(author.PublishVerifiedBundleResult{
		Pushed: true, HeadSHA: "head-mq", TreeSHA: "tree-mq", Branch: "factory/home-3102", PRNumber: 9200, PRNodeID: "PR_9200",
	}, nil).Once()

	// Removal 1 -> re-queue #1 (requeue_count 0 -> 1)
	env.OnActivity(authorActs.CheckDeliveryStatus, mock.Anything, mock.MatchedBy(func(in author.CheckDeliveryStatusInput) bool {
		return in.RequeueCount == 0
	})).Return(author.CheckDeliveryStatusResult{
		State: "removed_from_merge_queue", RemovalReason: "failed_checks", RemovalClass: author.RemovalClassInfra,
		QueueAction: author.QueueActionRequeue, BackoffSeconds: 1, PRNodeID: "PR_9200",
	}, nil).Once()
	env.OnActivity(authorActs.EnqueuePullRequest, mock.Anything, mock.MatchedBy(func(in author.EnqueuePullRequestInput) bool {
		return in.RequeueAttempt == 1
	})).Return(author.EnqueuePullRequestResult{Enqueued: true}, nil).Once()

	// Removal 2 -> re-queue #2 (requeue_count 1 -> 2)
	env.OnActivity(authorActs.CheckDeliveryStatus, mock.Anything, mock.MatchedBy(func(in author.CheckDeliveryStatusInput) bool {
		return in.RequeueCount == 1
	})).Return(author.CheckDeliveryStatusResult{
		State: "removed_from_merge_queue", RemovalReason: "failed_checks", RemovalClass: author.RemovalClassInfra,
		QueueAction: author.QueueActionRequeue, BackoffSeconds: 1, PRNodeID: "PR_9200",
	}, nil).Once()
	env.OnActivity(authorActs.EnqueuePullRequest, mock.Anything, mock.MatchedBy(func(in author.EnqueuePullRequestInput) bool {
		return in.RequeueAttempt == 2
	})).Return(author.EnqueuePullRequestResult{Enqueued: true}, nil).Once()

	// Removal 3 (requeue_count == 2) -> alert_capped, files human_gate, exits needs_human!
	env.OnActivity(authorActs.CheckDeliveryStatus, mock.Anything, mock.MatchedBy(func(in author.CheckDeliveryStatusInput) bool {
		return in.RequeueCount == 2
	})).Return(author.CheckDeliveryStatusResult{
		State: "removed_from_merge_queue", RemovalReason: "failed_checks", RemovalClass: author.RemovalClassInfra,
		QueueAction: author.QueueActionAlertCapped, AlertMessage: "re-queue cap 2/2 reached",
	}, nil).Once()
	env.OnActivity(authorActs.RecordTrackerReceipt, mock.Anything, mock.MatchedBy(func(in author.RecordTrackerReceiptInput) bool {
		return in.Kind == "human_gate"
	})).Return(author.RecordTrackerReceiptResult{ID: 777, Revision: 1, Created: true}, nil).Once()

	env.ExecuteWorkflow(workflows.WorkItemWorkflow, workflows.WorkItemInput{
		Binding:             "homelab",
		Project:             "HOME",
		IssueKey:            "HOME-3102",
		BaseSHA:             "base000",
		SkipPrePushReview:   true,
		DeliveryPollSeconds: 1,
	})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("WorkItemWorkflow HOME-1513: %v", err)
	}
	var out workflows.WorkItemResult
	if err := env.GetWorkflowResult(&out); err != nil {
		t.Fatalf("GetWorkflowResult: %v", err)
	}
	if out.Status != "needs_human" || out.RequeueCount != 2 {
		t.Fatalf("unexpected HOME-1513 result: %+v", out)
	}
	env.AssertExpectations(t)
}

func TestWorkItemWorkflowHOME1741BlockerHoldAndOperatorUpdates(t *testing.T) {
	env, _, authorActs := newGuardedWorkItemEnv(t)

	// First blocker check holds; operator sends /steer (unauthorized rejected, authorized accepted)
	// and /decide (decision="stop") which cleanly stops and compensates.
	env.OnActivity(authorActs.CheckBlockerAdmission, mock.Anything, mock.Anything).Return(
		author.BlockerAdmissionDecision{Admitted: false, BlockingKeys: []string{"HOME-999"}}, nil,
	).Once()

	env.OnActivity(authorActs.RecordTrackerReceipt, mock.Anything, mock.MatchedBy(func(in author.RecordTrackerReceiptInput) bool {
		return in.Kind == "decide" && in.LogicalKey == "prop-3103" && in.Decision == "stop"
	})).Return(author.RecordTrackerReceiptResult{ID: 10, Revision: 2, Decided: true, Decision: "stop"}, nil).Once()
	env.OnActivity(authorActs.RecordStopGeneration, mock.Anything, mock.Anything).Return(
		author.RecordStopGenerationResult{WorkItemKey: "default-test-workflow-id", StopGeneration: 1, State: "stopped"}, nil,
	).Once()
	env.OnActivity(authorActs.CompensateStop, mock.Anything, mock.Anything).Return(
		author.StopCompensationResult{Summary: "stopped while blocked"}, nil,
	).Once()

	var unauthErr error
	var steerAck workflows.WorkItemSteerAck
	var decideAck workflows.WorkItemDecideAck

	env.RegisterDelayedCallback(func() {
		env.UpdateWorkflow(workflows.UpdateWorkItemSteer, "u-unauth", &testsuite.TestUpdateCallback{
			OnAccept: func() {},
			OnReject: func(err error) { unauthErr = err },
			OnComplete: func(_ interface{}, err error) {
				if err != nil {
					unauthErr = err
				}
			},
		}, workflows.WorkItemSteerUpdate{
			Operator:         "intruder",
			ExpectedRevision: 0,
			IdempotencyKey:   "k-unauth",
			Action:           "steer",
		})
	}, 2*time.Second)

	env.RegisterDelayedCallback(func() {
		env.UpdateWorkflow(workflows.UpdateWorkItemSteer, "u-steer", &testsuite.TestUpdateCallback{
			OnAccept: func() {},
			OnReject: func(err error) { t.Errorf("valid steer rejected: %v", err) },
			OnComplete: func(res interface{}, err error) {
				if err != nil {
					t.Errorf("valid steer failed: %v", err)
					return
				}
				steerAck = res.(workflows.WorkItemSteerAck)
			},
		}, workflows.WorkItemSteerUpdate{
			Operator:         "joe",
			ExpectedRevision: 0,
			IdempotencyKey:   "k-steer-1",
			Action:           "steer",
			Instructions:     "keep it minimal",
		})
	}, 4*time.Second)

	env.RegisterDelayedCallback(func() {
		env.UpdateWorkflow(workflows.UpdateWorkItemDecide, "u-decide", &testsuite.TestUpdateCallback{
			OnAccept: func() {},
			OnReject: func(err error) { t.Errorf("valid decide rejected: %v", err) },
			OnComplete: func(res interface{}, err error) {
				if err != nil {
					t.Errorf("valid decide failed: %v", err)
					return
				}
				decideAck = res.(workflows.WorkItemDecideAck)
			},
		}, workflows.WorkItemDecideUpdate{
			Operator:         "joesessions",
			ExpectedRevision: 1,
			IdempotencyKey:   "k-decide-1",
			ProposalKey:      "prop-3103",
			Decision:         "stop",
			Comment:          "defer until next sprint",
		})
	}, 6*time.Second)

	env.ExecuteWorkflow(workflows.WorkItemWorkflow, workflows.WorkItemInput{
		Binding:            "homelab",
		Project:            "HOME",
		IssueKey:           "HOME-3103",
		BaseSHA:            "base000",
		BlockerPollSeconds: 10,
	})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("WorkItemWorkflow blocker+updates: %v", err)
	}
	if unauthErr == nil {
		t.Fatal("expected unauthorized /steer update to be rejected")
	}
	if !steerAck.Accepted || steerAck.Revision != 1 {
		t.Fatalf("unexpected steerAck: %+v", steerAck)
	}
	if !decideAck.Accepted || decideAck.Revision != 2 || decideAck.Decision != "stop" {
		t.Fatalf("unexpected decideAck: %+v", decideAck)
	}
	var out workflows.WorkItemResult
	if err := env.GetWorkflowResult(&out); err != nil {
		t.Fatalf("GetWorkflowResult: %v", err)
	}
	if out.Status != "stopped" || out.Revision != 2 {
		t.Fatalf("unexpected result: %+v", out)
	}
	env.AssertExpectations(t)
}

func TestWorkItemWorkflowEmptyPatchAndContinueAsNew(t *testing.T) {
	t.Run("explicit empty-patch terminates cleanly without idle retry", func(t *testing.T) {
		env, runnerActs, authorActs := newGuardedWorkItemEnv(t)

		env.OnActivity(authorActs.CheckBlockerAdmission, mock.Anything, mock.Anything).Return(
			author.BlockerAdmissionDecision{Admitted: true}, nil,
		).Once()
		t1 := workflows.WorkItemAuthorTurnID("HOME", "HOME-3104", "default-test-run-id", 1)
		mockTurnLifecycle(env, runnerActs, t1, "uid-empty")
		env.OnActivity(authorActs.StageAuthorInputs, mock.Anything, mock.Anything).Return(author.StageAuthorInputsResult{}, nil).Once()
		env.OnActivity(authorActs.InspectAuthorTurn, mock.Anything, mock.Anything).Return(author.InspectAuthorTurnResult{
			ArtifactOutcome: author.TurnOutcomeEmptyPatch,
			FailureReason:   "author turn produced no commits beyond base_sha",
			BaseSHA:         "base000",
			HeadSHA:         "base000",
			Branch:          "factory/home-3104",
		}, nil).Once()
		env.OnActivity(authorActs.RecordTrackerReceipt, mock.Anything, mock.MatchedBy(func(in author.RecordTrackerReceiptInput) bool {
			return in.Kind == "run_receipt" && in.Status == author.TurnOutcomeEmptyPatch
		})).Return(author.RecordTrackerReceiptResult{ID: 888, Revision: 1, Created: true}, nil).Once()

		env.ExecuteWorkflow(workflows.WorkItemWorkflow, workflows.WorkItemInput{
			Binding:  "homelab",
			Project:  "HOME",
			IssueKey: "HOME-3104",
			IssueID:  3104,
			BaseSHA:  "base000",
		})
		if err := env.GetWorkflowError(); err != nil {
			t.Fatalf("WorkItemWorkflow empty_patch: %v", err)
		}
		var out workflows.WorkItemResult
		if err := env.GetWorkflowResult(&out); err != nil {
			t.Fatalf("GetWorkflowResult: %v", err)
		}
		if out.Status != author.TurnOutcomeEmptyPatch || out.TurnSequence != 1 {
			t.Fatalf("unexpected empty_patch result: %+v", out)
		}
		env.AssertExpectations(t)
	})

	t.Run("ContinueAsNew drains cleanly and preserves workflow state", func(t *testing.T) {
		env, _, authorActs := newGuardedWorkItemEnv(t)
		budget := author.WorkItemBudget{IssueKey: "HOME-3105", RunID: "default-test-run-id"}
		env.OnActivity(authorActs.AllocateWorkItemBudget, mock.Anything, budget).Return(nil).Once()

		env.OnActivity(authorActs.CheckBlockerAdmission, mock.Anything, mock.Anything).Return(
			author.BlockerAdmissionDecision{Admitted: true}, nil,
		).Once()

		env.ExecuteWorkflow(workflows.WorkItemWorkflow, workflows.WorkItemInput{
			Binding:            "homelab",
			Project:            "HOME",
			IssueKey:           "HOME-3105",
			BaseSHA:            "base000",
			TurnSequence:       4,
			ForceContinueAsNew: true,
			BudgetEnabled:      true,
		})
		err := env.GetWorkflowError()
		var canErr *workflow.ContinueAsNewError
		if !errors.As(err, &canErr) {
			t.Fatalf("expected ContinueAsNewError, got %v", err)
		}
		env.AssertActivityNotCalled(t, "ReclaimWorkItemBudget", mock.Anything, mock.Anything)
		env.AssertExpectations(t)
		var next workflows.WorkItemInput
		if err := converter.GetDefaultDataConverter().FromPayloads(canErr.Input, &next); err != nil || next.BudgetRunID != budget.RunID {
			t.Fatalf("continued budget = %q, %v", next.BudgetRunID, err)
		}
		env, _, authorActs = newGuardedWorkItemEnv(t)
		env.OnActivity(authorActs.CheckBlockerAdmission, mock.Anything, mock.Anything).Return(
			author.BlockerAdmissionDecision{}, temporal.NewNonRetryableApplicationError("admission failed", "failure", nil),
		).Once()
		env.OnActivity(authorActs.ReclaimWorkItemBudget, mock.Anything, budget).Return(nil).Once()
		env.ExecuteWorkflow(workflows.WorkItemWorkflow, next)
		if env.GetWorkflowError() == nil {
			t.Fatal("lost the admission error")
		}
		env.AssertActivityNotCalled(t, "AllocateWorkItemBudget", mock.Anything, mock.Anything)
		env.AssertExpectations(t)
	})
}

func TestWorkItemTurnIDScopedByRunID(t *testing.T) {
	a := workflows.WorkItemAuthorTurnID("HOME", "HOME-2493", "01a28b8a-9fad-7072-bcd3-31ccfee55036", 1)
	b := workflows.WorkItemAuthorTurnID("HOME", "HOME-2493", "01a28b99-1234-7072-bcd3-31ccfee55036", 1)
	if a == b {
		t.Fatalf("expected distinct author turn IDs across runs, both got %q", a)
	}
	pa := workflows.WorkItemPrePushTurnID("HOME", "HOME-2493", "01a28b8a-9fad-7072-bcd3-31ccfee55036", 1, 1)
	pb := workflows.WorkItemPrePushTurnID("HOME", "HOME-2493", "01a28b99-1234-7072-bcd3-31ccfee55036", 1, 1)
	if pa == pb {
		t.Fatalf("expected distinct pre-push turn IDs across runs, both got %q", pa)
	}
	if workflows.WorkItemAuthorTurnID("HOME", "HOME-2493", "", 1) != "wi-HOME-HOME-2493-t1" {
		t.Fatalf("unexpected fallback author turn ID: %q", workflows.WorkItemAuthorTurnID("HOME", "HOME-2493", "", 1))
	}
}

// The reviews before a push and those of a PR share the slots. A slot that a
// dead review keeps is missing for each of them.
func TestPrePushReviewFreesItsSlot(t *testing.T) {
	w := newItemWorld(t)
	refuse("slot.release", 5)(w)
	deliverySteps{}.play(w)
	in := w.input()
	in.SkipPrePushReview = false
	if run := w.run(in); run.err != nil || run.result.Status != "completed" || len(w.slots) != 1 {
		w.broken("the run ended as %q with slots %v: %v", run.result.Status, w.slots, run.err)
	}
	w.check(t)
}

func TestWorkItemBudgetTerminalCleanup(t *testing.T) {
	for _, end := range []string{"closed", "needs_human", "allocation_error"} {
		t.Run(end, func(t *testing.T) {
			env, _, acts := newGuardedWorkItemEnv(t)
			budget := author.WorkItemBudget{IssueKey: "HOME-2795", RunID: "default-test-run-id"}
			var allocErr error
			if end == "allocation_error" {
				allocErr = temporal.NewNonRetryableApplicationError("reply lost", "failure", nil)
			} else {
				delivery := author.CheckDeliveryStatusResult{State: "closed"}
				if end == "needs_human" {
					delivery = author.CheckDeliveryStatusResult{State: "changes_requested", OtherCommits: true}
					env.OnActivity(acts.RecordTrackerReceipt, mock.Anything, mock.Anything).Return(author.RecordTrackerReceiptResult{}, nil).Once()
				}
				env.OnActivity(acts.CheckDeliveryStatus, mock.Anything, mock.Anything).Return(delivery, nil).Once()
			}
			env.OnActivity(acts.AllocateWorkItemBudget, mock.Anything, budget).Return(allocErr).Once()
			env.OnActivity(acts.ReclaimWorkItemBudget, mock.Anything, budget).Return(nil).Once()
			env.ExecuteWorkflow(workflows.WorkItemWorkflow, workflows.WorkItemInput{
				Binding: "homelab", Project: "HOME", IssueKey: budget.IssueKey, AwaitingDelivery: true, PRNumber: 1, BudgetEnabled: true,
			})
			if allocErr != nil {
				if env.GetWorkflowError() == nil {
					t.Fatal("lost the allocation error")
				}
				env.AssertActivityNotCalled(t, "CheckDeliveryStatus", mock.Anything, mock.Anything)
			} else {
				var result workflows.WorkItemResult
				if err := env.GetWorkflowResult(&result); err != nil || result.Status != end {
					t.Fatalf("result = %+v, err = %v", result, err)
				}
			}
			env.AssertExpectations(t)
		})
	}
}

// A signal ends the wait for the merge at once, and the timer is for a lost one.
// The history of an older worker has the shorter timer.
func TestWorkItemDeliveryWaitsForASignal(t *testing.T) {
	const mergedAt = 90 * time.Second
	for name, tc := range map[string]struct {
		version workflow.Version
		signal  bool
		seconds int // DeliveryPollSeconds
		next    int // NextPollSeconds
		recheck bool
		want    time.Duration
	}{
		"the signal of the merge":     {version: 1, signal: true, want: mergedAt},
		"a lost signal":               {version: 1, want: 5 * time.Minute},
		"a run of an older worker":    {version: workflow.DefaultVersion, want: 90 * time.Second},
		"a poll time in the input":    {version: 1, seconds: 100, want: 100 * time.Second},
		"a poll time from the status": {version: 1, next: 50, want: 100 * time.Second},
		"a recheck of the enqueue":    {version: 1, recheck: true, want: 90 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			env, _, authorActs := newGuardedWorkItemEnv(t)
			env.OnGetVersion("work-item-delivery-signals", workflow.DefaultVersion, workflow.Version(1)).Return(tc.version).Maybe()
			start := env.Now()
			var saw time.Duration
			env.OnActivity(authorActs.CheckDeliveryStatus, mock.Anything, mock.Anything).Return(
				func(context.Context, author.CheckDeliveryStatusInput) (author.CheckDeliveryStatusResult, error) {
					saw = env.Now().Sub(start)
					if saw >= mergedAt {
						return author.CheckDeliveryStatusResult{State: "merged", Merged: true, HeadSHA: "head"}, nil
					}
					state := "merging"
					if tc.recheck {
						state = "ready_to_enqueue"
					}
					return author.CheckDeliveryStatusResult{State: state, HeadSHA: "head", NextPollSeconds: tc.next}, nil
				})
			env.OnActivity(authorActs.EnqueuePullRequest, mock.Anything, mock.Anything).Return(author.EnqueuePullRequestResult{Recheck: true}, nil).Maybe()
			if tc.signal {
				env.RegisterDelayedCallback(func() {
					env.SignalWorkflow(workflows.SignalWorkItemDeliveryEvent, workflows.WorkItemDeliverySignal{EventKind: "pull_request", Summary: "closed"})
				}, mergedAt)
			}
			env.ExecuteWorkflow(workflows.WorkItemWorkflow, workflows.WorkItemInput{
				Binding: "homelab", Project: "HOME", IssueKey: "HOME-3104", BaseSHA: "base",
				AwaitingDelivery: true, PRNumber: 9104, PRHeadSHA: "head", DeliveryPollSeconds: tc.seconds,
			})
			var out workflows.WorkItemResult
			if err := env.GetWorkflowError(); err != nil {
				t.Fatal(err)
			}
			if err := env.GetWorkflowResult(&out); err != nil || out.Status != "completed" {
				t.Errorf("the run ended with %+v, %v", out, err)
			}
			if saw < tc.want || saw > tc.want+time.Second {
				t.Errorf("the run saw the merge after %v, want %v", saw, tc.want)
			}
		})
	}
}
