package workflows_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/intsec"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/payloadguard"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

func newGuardedScheduledPassEnv(t *testing.T) (
	*testsuite.TestWorkflowEnvironment,
	*activities.RunnerActivities,
	*schedules.PassActivities,
	*intsec.RunnerActivities,
	*intsec.ApplyActivities,
) {
	t.Helper()
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	env.SetWorkerOptions(worker.Options{
		Interceptors: []interceptor.WorkerInterceptor{payloadguard.NewInterceptor(nil)},
	})
	runnerActs := &activities.RunnerActivities{}
	passActs := &schedules.PassActivities{}
	intsecRunner := &intsec.RunnerActivities{}
	intsecApply := &intsec.ApplyActivities{}
	env.RegisterWorkflow(workflows.ScheduledPassWorkflow)
	env.RegisterActivity(runnerActs)
	env.RegisterActivity(passActs)
	env.RegisterActivity(intsecRunner)
	env.RegisterActivity(intsecApply)
	return env, runnerActs, passActs, intsecRunner, intsecApply
}

func TestScheduledPassControlPlaneAndContinueAsNew(t *testing.T) {
	env, _, passActs, _, _ := newGuardedScheduledPassEnv(t)

	calls := 0
	env.OnActivity(passActs.ExecuteControlPlanePass, mock.Anything, mock.Anything).Return(
		func(_ context.Context, in schedules.ControlPlanePassInput) (schedules.ControlPlanePassResult, error) {
			calls++
			if want := []string{"", "page-2"}[calls-1]; in.Cursor != want {
				t.Errorf("step %d reads the page %q, want %q", calls, in.Cursor, want)
			}
			if calls == 1 {
				return schedules.ControlPlanePassResult{
					PassName:       in.PassName,
					Bucket:         in.Bucket,
					Status:         "running",
					ItemsProcessed: 10,
					ItemsCreated:   2,
					HasMore:        true,
					NextCursor:     "page-2",
				}, nil
			}
			return schedules.ControlPlanePassResult{
				PassName:       in.PassName,
				Bucket:         in.Bucket,
				Status:         "completed",
				ItemsProcessed: 5,
				ItemsCreated:   1,
				HasMore:        false,
			}, nil
		},
	).Twice()

	env.ExecuteWorkflow(workflows.ScheduledPassWorkflow, workflows.ScheduledPassInput{
		PassName:       schedules.PassEscapedDefectScan,
		Bucket:         "2026-12-15T12:00Z",
		Mode:           string(schedules.PassModeControlPlane),
		Namespace:      roles.NamespaceFactory,
		ApplyTaskQueue: string(roles.RoleAuthorApply),
	})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("ScheduledPassWorkflow(control_plane): %v", err)
	}
	var out workflows.ScheduledPassResult
	if err := env.GetWorkflowResult(&out); err != nil {
		t.Fatalf("GetWorkflowResult: %v", err)
	}
	if out.Status != "completed" || out.TurnsRun != 2 || out.ItemsProcessed != 15 || out.ItemsCreated != 3 {
		t.Fatalf("unexpected ScheduledPassResult: %+v", out)
	}
	env.AssertExpectations(t)
}

func TestScheduledPassControlPlaneStopsBetweenPages(t *testing.T) {
	env, _, passActs, _, _ := newGuardedScheduledPassEnv(t)
	env.OnActivity(passActs.ExecuteControlPlanePass, mock.Anything, mock.Anything).Run(func(mock.Arguments) {
		env.SignalWorkflow(workflows.SignalScheduledPassCancel, workflows.ScheduledPassCancelSignal{RequestedBy: "jomcgi"})
	}).Return(schedules.ControlPlanePassResult{ItemsProcessed: 10, HasMore: true, NextCursor: "page-2"}, nil).Once()

	env.ExecuteWorkflow(workflows.ScheduledPassWorkflow, workflows.ScheduledPassInput{
		PassName: schedules.PassEscapedDefectScan, Bucket: "b", Mode: string(schedules.PassModeControlPlane), Namespace: roles.NamespaceFactory,
	})
	var out workflows.ScheduledPassResult
	if err := env.GetWorkflowResult(&out); err != nil || out.Status != "cancelled" || out.ItemsProcessed != 10 {
		t.Fatalf("got %+v, %v, want a cancelled pass with one page", out, err)
	}
}

func TestScheduledPassSystrapAgentLifecycleAndMultiTurnContinueAsNew(t *testing.T) {
	env, runnerActs, passActs, _, _ := newGuardedScheduledPassEnv(t)

	var order []string
	var stageQueue string

	env.OnActivity(passActs.PrepareAgentPass, mock.Anything, mock.Anything).Run(func(_ mock.Arguments) {
		order = append(order, "PrepareAgentPass")
	}).Return(schedules.PrepareAgentPassResult{
		Action:         "run",
		Atespace:       schedules.AtespaceFable,
		ActorTemplate:  "fable-v2",
		Pool:           "fable-v2",
		MaxTurnSeconds: 1800,
		MaxTurns:       2,
		InputDigest:    "dig-1",
	}, nil).Once()

	env.OnActivity(runnerActs.ReserveGrant, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		order = append(order, "ReserveGrant")
		in := args.Get(1).(activities.ReserveGrantInput)
		if in.Atespace != schedules.AtespaceFable || in.Assignment.MaxLifetimeSeconds != 1800 {
			t.Errorf("unexpected ReserveGrantInput: %+v", in)
		}
	}).Return(activities.ReserveGrantResult{GrantID: "g-fable-1", ActorName: "actor-fable-1"}, nil).Once()

	env.OnActivity(passActs.StagePassInputs, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		order = append(order, "StagePassInputs")
		stageQueue = activity.GetInfo(args.Get(0).(context.Context)).TaskQueue
	}).Return(schedules.StagePassInputsResult{
		StagedInputs: []activities.InputRef{{Name: "prompt.md", S3Key: "v2/inputs/prompt.md", SHA256: "sha1"}},
	}, nil).Once()

	env.OnActivity(runnerActs.CreateActor, mock.Anything, mock.Anything).Run(func(_ mock.Arguments) {
		order = append(order, "CreateActor")
	}).Return(activities.CreateActorResult{ActorName: "actor-fable-1", ActorUID: "uid-fable-1"}, nil).Once()

	env.OnActivity(runnerActs.ActivateGrant, mock.Anything, mock.Anything).Return(nil).Once()
	env.OnActivity(runnerActs.CreateActorEgressPolicy, mock.Anything, mock.Anything).Return(nil).Once()
	env.OnActivity(runnerActs.ResumeActor, mock.Anything, mock.Anything).Return(
		activities.ResumeActorResult{Resumed: true, State: "ACTOR_STATE_RUNNING"}, nil,
	).Once()
	env.OnActivity(runnerActs.AwaitTurnCommit, mock.Anything, mock.Anything).Return(
		activities.AwaitTurnCommitResult{
			TurnID:         "t1",
			Committed:      true,
			ManifestKey:    "v2/runs/fable/manifest.json",
			ManifestSHA256: "man-fable-1",
			Outcome:        "succeeded",
		}, nil,
	).Once()
	env.OnActivity(runnerActs.RevokeGrant, mock.Anything, mock.Anything).Return(nil).Once()
	env.OnActivity(runnerActs.DeleteActor, mock.Anything, mock.Anything).Return(nil).Once()

	env.OnActivity(passActs.ApplyAgentPassOutcome, mock.Anything, mock.Anything).Return(
		schedules.ApplyAgentPassResult{
			Status:            "continuing",
			ItemsProcessed:    2,
			ContinueNextTurn:  true,
			NextSessionKey:    "v2/runs/fable/session/cli_state.jsonl.gz",
			NextSessionSHA256: "sess-sha-1",
		}, nil,
	).Once()

	env.ExecuteWorkflow(workflows.ScheduledPassWorkflow, workflows.ScheduledPassInput{
		PassName:       schedules.PassFable,
		Bucket:         "2026-12-15T04:35Z",
		Mode:           string(schedules.PassModeAgent),
		Namespace:      roles.NamespaceFactory,
		ApplyTaskQueue: workflows.DefaultAuthorApplyTaskQueue,
		MaxTurns:       2,
	})

	err := env.GetWorkflowError()
	var canErr *workflow.ContinueAsNewError
	if !errors.As(err, &canErr) {
		t.Fatalf("expected ContinueAsNewError for multi-turn agent pass, got %v", err)
	}
	if stageQueue != workflows.DefaultAuthorApplyTaskQueue {
		t.Fatalf("StagePassInputs task queue = %q, want %q", stageQueue, workflows.DefaultAuthorApplyTaskQueue)
	}
	wantOrder := []string{"PrepareAgentPass", "ReserveGrant", "StagePassInputs", "CreateActor"}
	if !slices.Equal(order, wantOrder) {
		t.Fatalf("order = %v, want %v", order, wantOrder)
	}
	env.AssertExpectations(t)

	// The next turn resumes the session, and a turn has a limit.
	var next workflows.ScheduledPassInput
	if err := converter.GetDefaultDataConverter().FromPayloads(canErr.Input, &next); err != nil {
		t.Fatal(err)
	}
	env, runnerActs, passActs, _, _ = newGuardedScheduledPassEnv(t)
	env.OnActivity(passActs.PrepareAgentPass, mock.Anything, mock.Anything).Return(schedules.PrepareAgentPassResult{
		Action: "run", Atespace: schedules.AtespaceFable, MaxTurnSeconds: 7200,
	}, nil).Once()
	var grant activities.ReserveGrantInput
	env.OnActivity(runnerActs.ReserveGrant, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		grant = args.Get(1).(activities.ReserveGrantInput)
	}).Return(activities.ReserveGrantResult{}, temporal.NewNonRetryableApplicationError("enough", "Stop", nil)).Once()
	env.OnActivity(runnerActs.RevokeGrant, mock.Anything, mock.Anything).Return(nil).Once()
	env.OnActivity(runnerActs.DeleteActor, mock.Anything, mock.Anything).Return(nil).Once()
	env.ExecuteWorkflow(workflows.ScheduledPassWorkflow, next)

	session := activities.InputRef{Name: "session/cli_state.jsonl.gz", S3Key: "v2/runs/fable/session/cli_state.jsonl.gz", SHA256: "sess-sha-1"}
	if grant.TurnSeq != 2 || !grant.Assignment.Resume || !slices.Equal(grant.InputKeys, []activities.InputRef{session}) {
		t.Errorf("the second turn has the grant %+v and the assignment %+v, want the session of the first one", grant, grant.Assignment)
	}
	if grant.Assignment.MaxLifetimeSeconds != workflows.MaxChildTurnSeconds {
		t.Errorf("a turn can take %d seconds, want %d", grant.Assignment.MaxLifetimeSeconds, workflows.MaxChildTurnSeconds)
	}
}

func TestScheduledPassIntsecIsolationAndEndToEnd(t *testing.T) {
	env, _, _, intsecRunner, intsecApply := newGuardedScheduledPassEnv(t)

	var applyQueue string
	env.OnActivity(intsecApply.PrepareIntsecPass, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		applyQueue = activity.GetInfo(args.Get(0).(context.Context)).TaskQueue
	}).Return(intsec.PrepareIntsecPassResult{
		Action:         "run",
		Atespace:       intsec.Atespace,
		ActorTemplate:  "intsec-v2",
		Pool:           "intsec-v2",
		MaxTurnSeconds: 3600,
		MaxTurns:       4,
		IssueIDs:       []int64{10, 11},
		FindingKeys:    []string{"sast/101", "sast/202"},
		TargetFiles:    []string{"sast/101", "sast/202"},
	}, nil).Once()

	env.OnActivity(intsecRunner.ReserveIntsecGrant, mock.Anything, mock.MatchedBy(func(in activities.ReserveGrantInput) bool {
		return in.Atespace == intsec.Atespace && in.PoolNamespace == intsec.PoolNamespace && in.Assignment != nil && in.Assignment.CLI == "claude"
	})).Return(activities.ReserveGrantResult{GrantID: "g-intsec-1", ActorName: "actor-intsec-1"}, nil).Once()

	env.OnActivity(intsecApply.StageIntsecInputs, mock.Anything, mock.Anything).Return(
		intsec.StageIntsecInputsResult{
			StagedInputs: []activities.InputRef{{Name: "prompt.md", S3Key: "v2/intsec/prompt.md", SHA256: "sha-p"}},
		}, nil,
	).Once()
	env.OnActivity(intsecRunner.CreateIntsecActor, mock.Anything, mock.Anything).Return(
		activities.CreateActorResult{ActorName: "actor-intsec-1", ActorUID: "uid-intsec-1"}, nil,
	).Once()
	env.OnActivity(intsecRunner.ActivateIntsecGrant, mock.Anything, mock.Anything).Return(nil).Once()
	env.OnActivity(intsecRunner.CreateIntsecEgressPolicy, mock.Anything, mock.Anything).Return(nil).Once()
	env.OnActivity(intsecRunner.ResumeIntsecActor, mock.Anything, mock.Anything).Return(
		activities.ResumeActorResult{Resumed: true, State: "ACTOR_STATE_RUNNING"}, nil,
	).Once()
	env.OnActivity(intsecRunner.AwaitIntsecTurnCommit, mock.Anything, mock.Anything).Return(
		activities.AwaitTurnCommitResult{
			TurnID:         "intsec-t1",
			Committed:      true,
			ManifestKey:    "v2/intsec/manifest.json",
			ManifestSHA256: "man-intsec-1",
			Outcome:        "succeeded",
		}, nil,
	).Once()
	env.OnActivity(intsecRunner.RevokeIntsecGrant, mock.Anything, mock.Anything).Return(nil).Once()
	env.OnActivity(intsecRunner.DeleteIntsecActor, mock.Anything, mock.Anything).Return(nil).Once()
	env.OnActivity(intsecApply.VerifyAndApplyIntsecPass, mock.Anything, mock.Anything).Return(
		intsec.VerifyAndApplyIntsecResult{
			Status:          "completed",
			VerdictsApplied: 2,
			TicketsFiled:    1,
			FindingsIgnored: 1,
		}, nil,
	).Once()

	env.ExecuteWorkflow(workflows.ScheduledPassWorkflow, workflows.ScheduledPassInput{
		PassName:       schedules.PassIntsecTriage,
		Bucket:         "2026-12-15T12:15Z",
		Mode:           string(schedules.PassModeIntsec),
		Namespace:      intsec.Namespace,
		ApplyTaskQueue: intsec.ApplyTaskQueue,
		Atespace:       intsec.Atespace,
	})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("ScheduledPassWorkflow(intsec): %v", err)
	}
	if applyQueue != intsec.ApplyTaskQueue {
		t.Fatalf("intsec apply queue = %q, want %q", applyQueue, intsec.ApplyTaskQueue)
	}
	var out workflows.ScheduledPassResult
	if err := env.GetWorkflowResult(&out); err != nil {
		t.Fatalf("GetWorkflowResult: %v", err)
	}
	if out.Status != "completed" || out.Mode != string(schedules.PassModeIntsec) || out.ItemsProcessed != 2 || out.ItemsCreated != 2 {
		t.Fatalf("unexpected INTSEC result: %+v", out)
	}
	env.AssertExpectations(t)
}

func TestScheduledPassCrossDomainRejection(t *testing.T) {
	// INTSEC pass in non-intsec namespace MUST fail closed with non-retryable domain violation.
	env, _, _, _, _ := newGuardedScheduledPassEnv(t)
	env.ExecuteWorkflow(workflows.ScheduledPassWorkflow, workflows.ScheduledPassInput{
		PassName:  schedules.PassIntsecTriage,
		Bucket:    "2026-12-15T12:15Z",
		Mode:      string(schedules.PassModeIntsec),
		Namespace: roles.NamespaceFactory,
	})
	err := env.GetWorkflowError()
	var appErr *temporal.ApplicationError
	if !errors.As(err, &appErr) || appErr.Type() != intsec.ErrorTypeDomainViolation {
		t.Fatalf("expected %s for cross-namespace INTSEC pass, got %v", intsec.ErrorTypeDomainViolation, err)
	}

	// Non-INTSEC agent pass targeting factory-intsec atespace MUST fail closed.
	env2, _, _, _, _ := newGuardedScheduledPassEnv(t)
	env2.ExecuteWorkflow(workflows.ScheduledPassWorkflow, workflows.ScheduledPassInput{
		PassName:  schedules.PassFable,
		Bucket:    "2026-12-15T04:35Z",
		Mode:      string(schedules.PassModeAgent),
		Namespace: roles.NamespaceFactory,
		Atespace:  intsec.Atespace,
	})
	err = env2.GetWorkflowError()
	if !errors.As(err, &appErr) || appErr.Type() != intsec.ErrorTypeDomainViolation {
		t.Fatalf("expected %s for agent pass targeting factory-intsec, got %v", intsec.ErrorTypeDomainViolation, err)
	}
}

func TestScheduledPassResolvesPlaceholderScheduledBucketToUniqueTurnID(t *testing.T) {
	env, _, passActs, _, _ := newGuardedScheduledPassEnv(t)
	var seenTurnID string
	var seenBucket string
	env.OnActivity(passActs.PrepareAgentPass, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		in := args.Get(1).(schedules.PrepareAgentPassInput)
		seenBucket = in.Bucket
		seenTurnID = in.TurnID
	}).Return(schedules.PrepareAgentPassResult{
		Action: "skip", SkipReason: "test",
	}, nil).Once()

	env.ExecuteWorkflow(workflows.ScheduledPassWorkflow, workflows.ScheduledPassInput{
		PassName:       schedules.PassFactoryMemoryAudit,
		Bucket:         "scheduled",
		Mode:           string(schedules.PassModeAgent),
		Namespace:      roles.NamespaceFactory,
		ApplyTaskQueue: string(roles.RoleAuthorApply),
	})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("ScheduledPassWorkflow: %v", err)
	}
	if seenBucket == "" || seenBucket == "scheduled" {
		t.Fatalf("expected placeholder bucket 'scheduled' to resolve to unique timestamp/workflow bucket, got %q", seenBucket)
	}
	if seenTurnID == "pass-factory-memory-audit-scheduled-t1" {
		t.Fatalf("expected per-run TurnID, got static colliding TurnID %q", seenTurnID)
	}
}
