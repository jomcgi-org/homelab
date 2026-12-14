package workflows_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/payloadguard"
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

func TestPRReviewWorkflow(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	env.SetWorkerOptions(worker.Options{
		Interceptors: []interceptor.WorkerInterceptor{payloadguard.NewInterceptor(nil)},
	})
	env.RegisterWorkflow(workflows.PRReviewWorkflow)

	env.ExecuteWorkflow(workflows.PRReviewWorkflow, workflows.PRReviewInput{
		Owner:    "jomcgi-org",
		Repo:     "homelab",
		PRNumber: 9001,
		HeadSHA:  "abc1234",
	})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("PRReviewWorkflow: %v", err)
	}
	var out workflows.PRReviewResult
	if err := env.GetWorkflowResult(&out); err != nil {
		t.Fatalf("GetWorkflowResult: %v", err)
	}
	if out.HeadSHA != "abc1234" || out.ReviewRounds != 1 || out.Status != "reviewed" {
		t.Fatalf("unexpected PRReviewResult: %+v", out)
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
	_ = context.Background()
}
