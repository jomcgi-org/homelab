package workflows

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/intsec"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
)

const (
	// SignalScheduledPassCancel cancels a running or multi-turn ScheduledPassWorkflow cleanly.
	SignalScheduledPassCancel = "scheduled-pass-cancel"

	// DefaultAuthorApplyTaskQueue is the default privileged task queue for non-INTSEC passes.
	DefaultAuthorApplyTaskQueue = "author-apply"

	// MaxChildTurnSeconds caps any single ATE child turn at 3600s (Slice 1 bounded child lifetime).
	MaxChildTurnSeconds     = 3600
	defaultChildTurnSeconds = 1200
	maxControlPlaneSteps    = 25
)

// ScheduledPassCancelSignal requests graceful cancellation of a scheduled pass.
type ScheduledPassCancelSignal struct {
	RequestedBy string `json:"requested_by,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// ScheduledPassInput configures one periodic factory pass execution
// (Workflow ID: pass/{name}/{bucket}). All Slice 4 fields are omitempty for
// Slice 1 golden-history and caller compatibility, and strictly omit raw
// prompt, diff, and transcript content for 16 KiB payloadguard compliance.
type ScheduledPassInput struct {
	PassName string `json:"pass_name"`
	Bucket   string `json:"bucket"`

	Mode            string   `json:"mode,omitempty"`
	Namespace       string   `json:"namespace,omitempty"`
	ApplyTaskQueue  string   `json:"apply_task_queue,omitempty"`
	Atespace        string   `json:"atespace,omitempty"`
	ActorTemplate   string   `json:"actor_template,omitempty"`
	Pool            string   `json:"pool,omitempty"`
	PoolNamespace   string   `json:"pool_namespace,omitempty"`
	PoolName        string   `json:"pool_name,omitempty"`
	Model           string   `json:"model,omitempty"`
	CLI             string   `json:"cli,omitempty"`
	ReasoningEffort string   `json:"reasoning_effort,omitempty"`
	ModelAllowlist  []string `json:"model_allowlist,omitempty"`

	Atespaces             []string `json:"atespaces,omitempty"`
	Cursor                string   `json:"cursor,omitempty"`
	TurnSequence          int      `json:"turn_sequence,omitempty"`
	MaxTurns              int      `json:"max_turns,omitempty"`
	MaxTurnSeconds        int      `json:"max_turn_seconds,omitempty"`
	Generation            int      `json:"generation,omitempty"`
	PreviousSessionKey    string   `json:"previous_session_key,omitempty"`
	PreviousSessionSHA256 string   `json:"previous_session_sha256,omitempty"`
	MaxIssues             int      `json:"max_issues,omitempty"`
}

// ScheduledPassResult is the compact (< 16 KiB) receipt of one ScheduledPassWorkflow execution.
type ScheduledPassResult struct {
	PassName       string `json:"pass_name"`
	Bucket         string `json:"bucket"`
	Status         string `json:"status"`
	Mode           string `json:"mode,omitempty"`
	TurnsRun       int    `json:"turns_run,omitempty"`
	ItemsProcessed int    `json:"items_processed,omitempty"`
	ItemsCreated   int    `json:"items_created,omitempty"`
	ItemsSkipped   int    `json:"items_skipped,omitempty"`
	ManifestSHA256 string `json:"manifest_sha256,omitempty"`
	Outcome        string `json:"outcome,omitempty"`
}

// ScheduledPassWorkflow executes periodic Factory v2 passes:
//   - deterministic control-plane passes (GitHub reconcile, itsaplan reconcile,
//     SweepOrphanActors, HOME-1572-1 Closes scan, HOME-1520-1..4 escaped-defect
//     scan, HOME-1522-1..4 fix_verdicts, tla-checks, semgrep-sync);
//   - scale-to-zero Systrap direct-ATE agent passes (9 planners, Fable, Arbiter,
//     factory-memory-audit, storyboard-narrative);
//   - isolated INTSEC passes inside Temporal namespace factory-intsec on
//     intsec-runner and intsec-apply (intsec-triage, intsec-audit).
//
// Version-gated so Slice 1 golden histories replay deterministically.
func ScheduledPassWorkflow(ctx workflow.Context, in ScheduledPassInput) (ScheduledPassResult, error) {
	if workflow.GetVersion(ctx, "scheduled-pass-v2-engine", workflow.DefaultVersion, 1) == workflow.DefaultVersion {
		return runScheduledPassLegacy(ctx, in)
	}
	return runScheduledPassV2(ctx, in)
}

func runScheduledPassLegacy(ctx workflow.Context, in ScheduledPassInput) (ScheduledPassResult, error) {
	ao := workflow.ActivityOptions{
		StartToCloseTimeout: 2 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    time.Second,
			BackoffCoefficient: 2.0,
			MaximumInterval:    30 * time.Second,
			MaximumAttempts:    3,
		},
	}
	actCtx := workflow.WithActivityOptions(ctx, ao)
	var acts *activities.RunnerActivities
	var out activities.ScheduledPassOutput
	if err := workflow.ExecuteActivity(actCtx, acts.ExecuteScheduledPass, activities.ScheduledPassInput{
		PassName: in.PassName,
		Bucket:   in.Bucket,
	}).Get(ctx, &out); err != nil {
		return ScheduledPassResult{}, err
	}
	return ScheduledPassResult{
		PassName: out.PassName,
		Bucket:   out.Bucket,
		Status:   out.Status,
	}, nil
}

func runScheduledPassV2(ctx workflow.Context, in ScheduledPassInput) (ScheduledPassResult, error) {
	if strings.TrimSpace(in.PassName) == "" {
		return ScheduledPassResult{}, temporal.NewNonRetryableApplicationError("scheduled pass: pass_name is required", "InvalidScheduledPassInput", nil)
	}
	in.Bucket = effectivePassBucket(ctx, in.PassName, in.Bucket)

	cancelCh := workflow.GetSignalChannel(ctx, SignalScheduledPassCancel)
	cancelled := false
	drainCancel := func() bool {
		var sig ScheduledPassCancelSignal
		if !cancelCh.ReceiveAsync(&sig) {
			return false
		}
		cancelled = true
		return true
	}
	for drainCancel() {
	}
	if cancelled {
		return ScheduledPassResult{
			PassName: in.PassName,
			Bucket:   in.Bucket,
			Status:   "cancelled",
			Mode:     in.Mode,
		}, nil
	}

	// Preserve legacy compatibility when callers pass only {PassName, Bucket}
	// with no explicit Mode (e.g. Slice 1 workers registering only RunnerActivities).
	mode := strings.TrimSpace(in.Mode)
	if mode == "" {
		return runScheduledPassLegacy(ctx, in)
	}

	switch schedules.PassMode(mode) {
	case schedules.PassModeControlPlane:
		return runControlPlanePass(ctx, in, drainCancel, &cancelled)
	case schedules.PassModeAgent:
		return runSystrapAgentPass(ctx, in, drainCancel, &cancelled)
	case schedules.PassModeIntsec:
		return runIntsecPass(ctx, in, drainCancel, &cancelled)
	default:
		return ScheduledPassResult{}, temporal.NewNonRetryableApplicationError(
			fmt.Sprintf("scheduled pass: unsupported mode %q", mode),
			"InvalidScheduledPassMode",
			nil,
		)
	}
}

func effectivePassBucket(ctx workflow.Context, passName, rawBucket string) string {
	b := strings.TrimSpace(rawBucket)
	if b != "" && b != "scheduled" {
		return b
	}
	if info := workflow.GetInfo(ctx); info != nil {
		wfID := strings.TrimSpace(info.WorkflowExecution.ID)
		prefix := "pass/" + strings.TrimSpace(passName) + "-"
		if rest, ok := strings.CutPrefix(wfID, prefix); ok && rest != "" {
			return rest
		}
		if wfID != "" && wfID != "default-test-workflow-id" {
			return wfID
		}
	}
	return workflow.Now(ctx).UTC().Format("2006-01-02T15:04:05Z")
}

func runControlPlanePass(
	ctx workflow.Context,
	in ScheduledPassInput,
	drainCancel func() bool,
	cancelled *bool,
) (ScheduledPassResult, error) {
	state := in
	if state.Namespace == roles.NamespaceFactoryIntsec || state.Atespace == intsec.Atespace {
		return ScheduledPassResult{}, temporal.NewNonRetryableApplicationError(
			"control-plane pass cannot run inside factory-intsec trust domain",
			intsec.ErrorTypeDomainViolation,
			nil,
		)
	}

	ao := workflow.ActivityOptions{
		StartToCloseTimeout: 5 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    2 * time.Second,
			BackoffCoefficient: 2.0,
			MaximumInterval:    30 * time.Second,
			MaximumAttempts:    3,
		},
	}
	if q := strings.TrimSpace(state.ApplyTaskQueue); q != "" {
		ao.TaskQueue = q
	}
	actCtx := workflow.WithActivityOptions(ctx, ao)

	var passActs *schedules.PassActivities
	var totalProcessed, totalCreated, totalSkipped int
	steps := 0

	for {
		for drainCancel() {
		}
		if *cancelled {
			return ScheduledPassResult{
				PassName:       state.PassName,
				Bucket:         state.Bucket,
				Status:         "cancelled",
				Mode:           string(schedules.PassModeControlPlane),
				ItemsProcessed: totalProcessed,
				ItemsCreated:   totalCreated,
				ItemsSkipped:   totalSkipped,
			}, nil
		}

		var out schedules.ControlPlanePassResult
		if err := workflow.ExecuteActivity(actCtx, passActs.ExecuteControlPlanePass, schedules.ControlPlanePassInput{
			PassName:  state.PassName,
			Bucket:    state.Bucket,
			Cursor:    state.Cursor,
			Atespaces: state.Atespaces,
		}).Get(ctx, &out); err != nil {
			return ScheduledPassResult{}, err
		}

		totalProcessed += out.ItemsProcessed
		totalCreated += out.ItemsCreated
		totalSkipped += out.ItemsSkipped
		steps++

		if !out.HasMore {
			status := out.Status
			if status == "" {
				status = "completed"
			}
			return ScheduledPassResult{
				PassName:       state.PassName,
				Bucket:         state.Bucket,
				Status:         status,
				Mode:           string(schedules.PassModeControlPlane),
				TurnsRun:       steps,
				ItemsProcessed: totalProcessed,
				ItemsCreated:   totalCreated,
				ItemsSkipped:   totalSkipped,
			}, nil
		}

		state.Cursor = out.NextCursor
		if ShouldContinueAsNew(ctx) || steps >= maxControlPlaneSteps {
			if err := DrainHandlersAndSignals(ctx, nil, drainCancel); err != nil {
				return ScheduledPassResult{}, err
			}
			if *cancelled {
				return ScheduledPassResult{
					PassName:       state.PassName,
					Bucket:         state.Bucket,
					Status:         "cancelled",
					Mode:           string(schedules.PassModeControlPlane),
					ItemsProcessed: totalProcessed,
					ItemsCreated:   totalCreated,
					ItemsSkipped:   totalSkipped,
				}, nil
			}
			return ScheduledPassResult{}, workflow.NewContinueAsNewError(ctx, ScheduledPassWorkflow, state)
		}
	}
}

func runSystrapAgentPass(
	ctx workflow.Context,
	in ScheduledPassInput,
	drainCancel func() bool,
	cancelled *bool,
) (res ScheduledPassResult, retErr error) {
	state := in
	if state.Namespace == roles.NamespaceFactoryIntsec || state.Atespace == intsec.Atespace {
		return ScheduledPassResult{}, temporal.NewNonRetryableApplicationError(
			"non-INTSEC agent pass cannot target factory-intsec",
			intsec.ErrorTypeDomainViolation,
			nil,
		)
	}

	applyQueue := strings.TrimSpace(state.ApplyTaskQueue)
	if applyQueue == "" {
		applyQueue = DefaultAuthorApplyTaskQueue
	}
	if applyQueue == intsec.ApplyTaskQueue {
		return ScheduledPassResult{}, temporal.NewNonRetryableApplicationError(
			"non-INTSEC agent pass cannot dispatch to intsec-apply",
			intsec.ErrorTypeDomainViolation,
			nil,
		)
	}

	state.TurnSequence++
	if state.Generation <= 0 {
		state.Generation = 1
	}
	turnID := fmt.Sprintf("pass-%s-%s-t%d", sanitizeTurnToken(state.PassName), sanitizeTurnToken(state.Bucket), state.TurnSequence)
	actorName := activities.DeterministicActorName(turnID, state.Generation)

	var passActs *schedules.PassActivities
	var runnerActs *activities.RunnerActivities

	applyAO := workflow.ActivityOptions{
		TaskQueue:           applyQueue,
		StartToCloseTimeout: 3 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    2 * time.Second,
			BackoffCoefficient: 2.0,
			MaximumInterval:    30 * time.Second,
			MaximumAttempts:    3,
		},
	}
	applyCtx := workflow.WithActivityOptions(ctx, applyAO)

	var prep schedules.PrepareAgentPassResult
	if err := workflow.ExecuteActivity(applyCtx, passActs.PrepareAgentPass, schedules.PrepareAgentPassInput{
		PassName:     state.PassName,
		Bucket:       state.Bucket,
		TurnID:       turnID,
		TurnSequence: state.TurnSequence,
	}).Get(ctx, &prep); err != nil {
		return ScheduledPassResult{}, err
	}
	if prep.Action == "skip" {
		return ScheduledPassResult{
			PassName: state.PassName,
			Bucket:   state.Bucket,
			Status:   "skipped",
			Mode:     string(schedules.PassModeAgent),
			Outcome:  prep.SkipReason,
		}, nil
	}

	atespace := firstNonEmptyStr(prep.Atespace, state.Atespace)
	if atespace == intsec.Atespace {
		return ScheduledPassResult{}, temporal.NewNonRetryableApplicationError(
			"non-INTSEC agent pass resolved forbidden atespace factory-intsec",
			intsec.ErrorTypeDomainViolation,
			nil,
		)
	}
	actorTemplate := firstNonEmptyStr(prep.ActorTemplate, state.ActorTemplate)
	pool := firstNonEmptyStr(prep.Pool, state.Pool)
	poolNamespace := firstNonEmptyStr(prep.PoolNamespace, state.PoolNamespace)
	poolName := firstNonEmptyStr(state.PoolName, pool)
	cliName := firstNonEmptyStr(state.CLI, prep.CLI)
	modelName := firstNonEmptyStr(state.Model, prep.Model)
	reasoningEffort := firstNonEmptyStr(state.ReasoningEffort, prep.ReasoningEffort)
	maxTurns := state.MaxTurns
	if maxTurns <= 0 {
		maxTurns = prep.MaxTurns
	}
	if maxTurns <= 0 {
		maxTurns = 1
	}
	maxTurnSec := clampChildTurnSeconds(firstPositiveInt(state.MaxTurnSeconds, prep.MaxTurnSeconds))

	var workflowID string
	if info := workflow.GetInfo(ctx); info != nil {
		workflowID = info.WorkflowExecution.ID
	}

	shortAO := workflow.ActivityOptions{
		StartToCloseTimeout: 30 * time.Second,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    time.Second,
			BackoffCoefficient: 2.0,
			MaximumInterval:    10 * time.Second,
			MaximumAttempts:    3,
		},
	}
	shortCtx := workflow.WithActivityOptions(ctx, shortAO)

	var inputKeys []activities.InputRef
	if state.PreviousSessionKey != "" {
		inputKeys = append(inputKeys, activities.InputRef{
			Name:   "session/cli_state.jsonl.gz",
			S3Key:  state.PreviousSessionKey,
			SHA256: state.PreviousSessionSHA256,
		})
	}
	modelAllow := state.ModelAllowlist
	if len(modelAllow) == 0 {
		modelAllow = prep.ModelAllowlist
	}
	if len(modelAllow) == 0 && modelName != "" {
		modelAllow = []string{modelName}
	}

	var reserved activities.ReserveGrantResult
	if err := workflow.ExecuteActivity(shortCtx, runnerActs.ReserveGrant, activities.ReserveGrantInput{
		TurnID:         turnID,
		WorkflowID:     workflowID,
		TurnSeq:        state.TurnSequence,
		Generation:     state.Generation,
		Atespace:       atespace,
		ActorTemplate:  actorTemplate,
		ActorName:      actorName,
		Pool:           pool,
		PoolNamespace:  poolNamespace,
		PoolName:       poolName,
		Role:           state.PassName,
		ModelAllowlist: modelAllow,
		InputKeys:      inputKeys,
		Assignment: &activities.TurnAssignment{
			CLI:                cliName,
			Model:              modelName,
			ReasoningEffort:    reasoningEffort,
			Resume:             state.PreviousSessionKey != "",
			MaxLifetimeSeconds: maxTurnSec,
			TargetFiles:        prep.TargetFiles,
		},
	}).Get(ctx, &reserved); err != nil {
		return ScheduledPassResult{}, err
	}

	var actorUID string
	defer func() {
		cleanupCtx, cancel := workflow.NewDisconnectedContext(ctx)
		defer cancel()
		cleanActCtx := workflow.WithActivityOptions(cleanupCtx, shortAO)
		reason := "completed"
		if retErr != nil {
			reason = "failed"
		}
		_ = workflow.ExecuteActivity(cleanActCtx, runnerActs.RevokeGrant, activities.RevokeGrantInput{
			TurnID:  turnID,
			GrantID: reserved.GrantID,
			Reason:  reason,
		}).Get(cleanupCtx, nil)
		_ = workflow.ExecuteActivity(cleanActCtx, runnerActs.DeleteActor, activities.DeleteActorInput{
			Atespace:  atespace,
			ActorName: reserved.ActorName,
			ActorUID:  actorUID,
		}).Get(cleanupCtx, nil)
	}()

	var staged schedules.StagePassInputsResult
	if err := workflow.ExecuteActivity(applyCtx, passActs.StagePassInputs, schedules.StagePassInputsInput{
		PassName:     state.PassName,
		Bucket:       state.Bucket,
		TurnID:       turnID,
		TurnSequence: state.TurnSequence,
		InputDigest:  prep.InputDigest,
	}).Get(ctx, &staged); err != nil {
		return ScheduledPassResult{}, err
	}

	var created activities.CreateActorResult
	if err := workflow.ExecuteActivity(shortCtx, runnerActs.CreateActor, activities.CreateActorInput{
		Atespace:      atespace,
		ActorTemplate: actorTemplate,
		ActorName:     reserved.ActorName,
	}).Get(ctx, &created); err != nil {
		return ScheduledPassResult{}, err
	}
	actorUID = created.ActorUID

	if err := workflow.ExecuteActivity(shortCtx, runnerActs.ActivateGrant, activities.ActivateGrantInput{
		TurnID:    turnID,
		GrantID:   reserved.GrantID,
		Atespace:  atespace,
		ActorName: reserved.ActorName,
		ActorUID:  actorUID,
	}).Get(ctx, nil); err != nil {
		return ScheduledPassResult{}, err
	}

	if err := workflow.ExecuteActivity(shortCtx, runnerActs.CreateActorEgressPolicy, activities.CreateActorEgressPolicyInput{
		Atespace:  atespace,
		ActorName: reserved.ActorName,
	}).Get(ctx, nil); err != nil {
		return ScheduledPassResult{}, err
	}

	// Bounded 90-second placement window for scale-to-zero Systrap pools.
	resumeCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		ScheduleToCloseTimeout: SystrapPlacementWindow,
		StartToCloseTimeout:    30 * time.Second,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    2 * time.Second,
			BackoffCoefficient: 1.5,
			MaximumInterval:    10 * time.Second,
		},
	})
	if err := workflow.ExecuteActivity(resumeCtx, runnerActs.ResumeActor, activities.ResumeActorInput{
		Atespace:  atespace,
		ActorName: reserved.ActorName,
	}).Get(ctx, nil); err != nil {
		return ScheduledPassResult{}, err
	}

	maxWait := time.Duration(maxTurnSec) * time.Second
	commitCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		ScheduleToCloseTimeout: maxWait,
		StartToCloseTimeout:    maxWait,
		HeartbeatTimeout:       30 * time.Second,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    2 * time.Second,
			BackoffCoefficient: 1.5,
			MaximumInterval:    10 * time.Second,
		},
	})
	var committed activities.AwaitTurnCommitResult
	if err := workflow.ExecuteActivity(commitCtx, runnerActs.AwaitTurnCommit, activities.AwaitTurnCommitInput{
		TurnID:    turnID,
		Atespace:  atespace,
		ActorName: reserved.ActorName,
	}).Get(ctx, &committed); err != nil {
		return ScheduledPassResult{}, err
	}

	var applied schedules.ApplyAgentPassResult
	if err := workflow.ExecuteActivity(applyCtx, passActs.ApplyAgentPassOutcome, schedules.ApplyAgentPassInput{
		PassName:       state.PassName,
		Bucket:         state.Bucket,
		TurnID:         turnID,
		TurnSequence:   state.TurnSequence,
		ManifestKey:    committed.ManifestKey,
		ManifestSHA256: committed.ManifestSHA256,
		Outcome:        committed.Outcome,
	}).Get(ctx, &applied); err != nil {
		return ScheduledPassResult{}, err
	}

	for drainCancel() {
	}
	if !*cancelled && applied.ContinueNextTurn && state.TurnSequence < maxTurns {
		state.PreviousSessionKey = applied.NextSessionKey
		state.PreviousSessionSHA256 = applied.NextSessionSHA256
		if err := DrainHandlersAndSignals(ctx, nil, drainCancel); err != nil {
			return ScheduledPassResult{}, err
		}
		if !*cancelled {
			return ScheduledPassResult{}, workflow.NewContinueAsNewError(ctx, ScheduledPassWorkflow, state)
		}
	}

	status := applied.Status
	if status == "" {
		status = "completed"
	}
	return ScheduledPassResult{
		PassName:       state.PassName,
		Bucket:         state.Bucket,
		Status:         status,
		Mode:           string(schedules.PassModeAgent),
		TurnsRun:       state.TurnSequence,
		ItemsProcessed: applied.ItemsProcessed,
		ItemsCreated:   applied.ItemsCreated,
		ItemsSkipped:   applied.ItemsSkipped,
		ManifestSHA256: committed.ManifestSHA256,
		Outcome:        committed.Outcome,
	}, nil
}

func runIntsecPass(
	ctx workflow.Context,
	in ScheduledPassInput,
	drainCancel func() bool,
	cancelled *bool,
) (res ScheduledPassResult, retErr error) {
	state := in
	if err := intsec.GuardNamespace(state.Namespace); err != nil {
		return ScheduledPassResult{}, err
	}
	if state.Atespace != "" {
		if err := intsec.GuardAtespace(state.Atespace); err != nil {
			return ScheduledPassResult{}, err
		}
	}
	applyQueue := strings.TrimSpace(state.ApplyTaskQueue)
	if applyQueue == "" {
		applyQueue = intsec.ApplyTaskQueue
	}
	if applyQueue != intsec.ApplyTaskQueue {
		return ScheduledPassResult{}, temporal.NewNonRetryableApplicationError(
			fmt.Sprintf("INTSEC pass must dispatch apply activities to %q, got %q", intsec.ApplyTaskQueue, applyQueue),
			intsec.ErrorTypeDomainViolation,
			nil,
		)
	}

	state.TurnSequence++
	if state.Generation <= 0 {
		state.Generation = 1
	}
	turnID := fmt.Sprintf("intsec-%s-%s-t%d", sanitizeTurnToken(state.PassName), sanitizeTurnToken(state.Bucket), state.TurnSequence)
	actorName := activities.DeterministicActorName(turnID, state.Generation)

	var intsecRunner *intsec.RunnerActivities
	var intsecApply *intsec.ApplyActivities

	applyAO := workflow.ActivityOptions{
		TaskQueue:           intsec.ApplyTaskQueue,
		StartToCloseTimeout: 3 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    2 * time.Second,
			BackoffCoefficient: 2.0,
			MaximumInterval:    30 * time.Second,
			MaximumAttempts:    3,
		},
	}
	applyCtx := workflow.WithActivityOptions(ctx, applyAO)

	var prep intsec.PrepareIntsecPassResult
	if err := workflow.ExecuteActivity(applyCtx, intsecApply.PrepareIntsecPass, intsec.PrepareIntsecPassInput{
		PassName:     state.PassName,
		Bucket:       state.Bucket,
		TurnID:       turnID,
		TurnSequence: state.TurnSequence,
		MaxIssues:    state.MaxIssues,
	}).Get(ctx, &prep); err != nil {
		return ScheduledPassResult{}, err
	}
	if prep.Action == "skip" {
		return ScheduledPassResult{
			PassName: state.PassName,
			Bucket:   state.Bucket,
			Status:   "skipped",
			Mode:     string(schedules.PassModeIntsec),
			Outcome:  prep.SkipReason,
		}, nil
	}
	if err := intsec.GuardAtespace(prep.Atespace); err != nil {
		return ScheduledPassResult{}, err
	}

	actorTemplate := firstNonEmptyStr(prep.ActorTemplate, state.ActorTemplate)
	pool := firstNonEmptyStr(prep.Pool, state.Pool)
	maxTurns := state.MaxTurns
	if maxTurns <= 0 {
		maxTurns = prep.MaxTurns
	}
	if maxTurns <= 0 {
		maxTurns = 1
	}
	maxTurnSec := clampChildTurnSeconds(firstPositiveInt(state.MaxTurnSeconds, prep.MaxTurnSeconds))

	var workflowID string
	if info := workflow.GetInfo(ctx); info != nil {
		workflowID = info.WorkflowExecution.ID
	}

	shortAO := workflow.ActivityOptions{
		StartToCloseTimeout: 30 * time.Second,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    time.Second,
			BackoffCoefficient: 2.0,
			MaximumInterval:    10 * time.Second,
			MaximumAttempts:    3,
		},
	}
	shortCtx := workflow.WithActivityOptions(ctx, shortAO)

	poolNamespace := firstNonEmptyStr(state.PoolNamespace, intsec.PoolNamespace)
	cliName := firstNonEmptyStr(state.CLI, "claude")
	modelName := firstNonEmptyStr(state.Model, "claude-sonnet-5-5")
	modelAllow := state.ModelAllowlist
	if len(modelAllow) == 0 && modelName != "" {
		modelAllow = []string{modelName}
	}

	var reserved activities.ReserveGrantResult
	if err := workflow.ExecuteActivity(shortCtx, intsecRunner.ReserveIntsecGrant, activities.ReserveGrantInput{
		TurnID:         turnID,
		WorkflowID:     workflowID,
		TurnSeq:        state.TurnSequence,
		Generation:     state.Generation,
		Atespace:       intsec.Atespace,
		ActorTemplate:  actorTemplate,
		ActorName:      actorName,
		Pool:           pool,
		PoolNamespace:  poolNamespace,
		PoolName:       pool,
		Role:           state.PassName,
		ModelAllowlist: modelAllow,
		Assignment: &activities.TurnAssignment{
			CLI:                cliName,
			Model:              modelName,
			Resume:             state.PreviousSessionKey != "",
			MaxLifetimeSeconds: maxTurnSec,
			TargetFiles:        prep.TargetFiles,
		},
	}).Get(ctx, &reserved); err != nil {
		return ScheduledPassResult{}, err
	}

	var actorUID string
	defer func() {
		cleanupCtx, cancel := workflow.NewDisconnectedContext(ctx)
		defer cancel()
		cleanActCtx := workflow.WithActivityOptions(cleanupCtx, shortAO)
		reason := "completed"
		if retErr != nil {
			reason = "failed"
		}
		_ = workflow.ExecuteActivity(cleanActCtx, intsecRunner.RevokeIntsecGrant, activities.RevokeGrantInput{
			TurnID:  turnID,
			GrantID: reserved.GrantID,
			Reason:  reason,
		}).Get(cleanupCtx, nil)
		_ = workflow.ExecuteActivity(cleanActCtx, intsecRunner.DeleteIntsecActor, activities.DeleteActorInput{
			Atespace:  intsec.Atespace,
			ActorName: reserved.ActorName,
			ActorUID:  actorUID,
		}).Get(cleanupCtx, nil)
	}()

	var staged intsec.StageIntsecInputsResult
	if err := workflow.ExecuteActivity(applyCtx, intsecApply.StageIntsecInputs, intsec.StageIntsecInputsInput{
		PassName:     state.PassName,
		Bucket:       state.Bucket,
		TurnID:       turnID,
		TurnSequence: state.TurnSequence,
		IssueIDs:     prep.IssueIDs,
	}).Get(ctx, &staged); err != nil {
		return ScheduledPassResult{}, err
	}

	var created activities.CreateActorResult
	if err := workflow.ExecuteActivity(shortCtx, intsecRunner.CreateIntsecActor, activities.CreateActorInput{
		Atespace:      intsec.Atespace,
		ActorTemplate: actorTemplate,
		ActorName:     reserved.ActorName,
	}).Get(ctx, &created); err != nil {
		return ScheduledPassResult{}, err
	}
	actorUID = created.ActorUID

	if err := workflow.ExecuteActivity(shortCtx, intsecRunner.ActivateIntsecGrant, activities.ActivateGrantInput{
		TurnID:    turnID,
		GrantID:   reserved.GrantID,
		Atespace:  intsec.Atespace,
		ActorName: reserved.ActorName,
		ActorUID:  actorUID,
	}).Get(ctx, nil); err != nil {
		return ScheduledPassResult{}, err
	}

	if err := workflow.ExecuteActivity(shortCtx, intsecRunner.CreateIntsecEgressPolicy, activities.CreateActorEgressPolicyInput{
		Atespace:  intsec.Atespace,
		ActorName: reserved.ActorName,
	}).Get(ctx, nil); err != nil {
		return ScheduledPassResult{}, err
	}

	resumeCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		ScheduleToCloseTimeout: SystrapPlacementWindow,
		StartToCloseTimeout:    30 * time.Second,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    2 * time.Second,
			BackoffCoefficient: 1.5,
			MaximumInterval:    10 * time.Second,
		},
	})
	if err := workflow.ExecuteActivity(resumeCtx, intsecRunner.ResumeIntsecActor, activities.ResumeActorInput{
		Atespace:  intsec.Atespace,
		ActorName: reserved.ActorName,
	}).Get(ctx, nil); err != nil {
		return ScheduledPassResult{}, err
	}

	maxWait := time.Duration(maxTurnSec) * time.Second
	commitCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		ScheduleToCloseTimeout: maxWait,
		StartToCloseTimeout:    maxWait,
		HeartbeatTimeout:       30 * time.Second,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    2 * time.Second,
			BackoffCoefficient: 1.5,
			MaximumInterval:    10 * time.Second,
		},
	})
	var committed activities.AwaitTurnCommitResult
	if err := workflow.ExecuteActivity(commitCtx, intsecRunner.AwaitIntsecTurnCommit, activities.AwaitTurnCommitInput{
		TurnID:    turnID,
		Atespace:  intsec.Atespace,
		ActorName: reserved.ActorName,
	}).Get(ctx, &committed); err != nil {
		return ScheduledPassResult{}, err
	}

	var applied intsec.VerifyAndApplyIntsecResult
	if err := workflow.ExecuteActivity(applyCtx, intsecApply.VerifyAndApplyIntsecPass, intsec.VerifyAndApplyIntsecInput{
		PassName:       state.PassName,
		Bucket:         state.Bucket,
		TurnID:         turnID,
		TurnSequence:   state.TurnSequence,
		ManifestKey:    committed.ManifestKey,
		ManifestSHA256: committed.ManifestSHA256,
		IssueIDs:       prep.IssueIDs,
		TargetFiles:    prep.TargetFiles,
	}).Get(ctx, &applied); err != nil {
		return ScheduledPassResult{}, err
	}

	for drainCancel() {
	}
	if !*cancelled && applied.ContinueNextTurn && state.TurnSequence < maxTurns {
		if err := DrainHandlersAndSignals(ctx, nil, drainCancel); err != nil {
			return ScheduledPassResult{}, err
		}
		if !*cancelled {
			return ScheduledPassResult{}, workflow.NewContinueAsNewError(ctx, ScheduledPassWorkflow, state)
		}
	}

	status := applied.Status
	if status == "" {
		status = "completed"
	}
	return ScheduledPassResult{
		PassName:       state.PassName,
		Bucket:         state.Bucket,
		Status:         status,
		Mode:           string(schedules.PassModeIntsec),
		TurnsRun:       state.TurnSequence,
		ItemsProcessed: applied.VerdictsApplied + applied.VerdictsRejected,
		ItemsCreated:   applied.TicketsFiled + applied.FindingsIgnored + applied.AlertsDismissed,
		ItemsSkipped:   applied.VerdictsRejected + applied.NeedsDismissal,
		ManifestSHA256: committed.ManifestSHA256,
		Outcome:        committed.Outcome,
	}, nil
}

func clampChildTurnSeconds(sec int) int {
	if sec <= 0 {
		return defaultChildTurnSeconds
	}
	if sec > MaxChildTurnSeconds {
		return MaxChildTurnSeconds
	}
	return sec
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func firstPositiveInt(vals ...int) int {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}

func sanitizeTurnToken(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "pass"
	}
	if len(out) > 32 {
		return out[:32]
	}
	return out
}

// ValidateScheduledPassInput checks static domain constraints before workflow start.
func ValidateScheduledPassInput(in ScheduledPassInput) error {
	if strings.TrimSpace(in.PassName) == "" {
		return errors.New("pass_name is required")
	}
	if in.Mode == string(schedules.PassModeIntsec) {
		if err := intsec.GuardNamespace(in.Namespace); err != nil {
			return err
		}
		if in.Atespace != "" {
			if err := intsec.GuardAtespace(in.Atespace); err != nil {
				return err
			}
		}
	}
	return nil
}
