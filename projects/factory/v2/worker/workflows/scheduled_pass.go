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

	// passSetupWindow is how long a pass waits for its grant, its actor and a
	// worker. The passes of a pool share one or two workers, and the turn of
	// another pass takes up to 40 minutes.
	passSetupWindow = time.Hour

	// passCleanupWindow is how long a pass tries to revoke its grant, and then to
	// delete its actor. What stays holds a worker until the grant expires and a
	// sweep finds it. A private pass also sweeps for this long.
	passCleanupWindow = 10 * time.Minute

	// passGrantMargin keeps the grant alive through the last attempts of the
	// steps before the turn, and through the upload of the bundle after it.
	passGrantMargin = 10 * time.Minute

	// The time of one attempt on the runner, and on the apply worker.
	passStepTimeout  = 30 * time.Second
	passApplyTimeout = 3 * time.Minute
)

// errPassCancelled says that the cancel signal ended the steps of a pass.
var errPassCancelled = errors.New("the pass is cancelled")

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

	cancel := &passCancel{ch: workflow.GetSignalChannel(ctx, SignalScheduledPassCancel)}
	for cancel.drain() {
	}
	if cancel.heard {
		return cancelledPass(in), nil
	}

	// Preserve legacy compatibility when callers pass only {PassName, Bucket}
	// with no explicit Mode (e.g. Slice 1 workers registering only RunnerActivities).
	mode := strings.TrimSpace(in.Mode)
	if mode == "" {
		return runScheduledPassLegacy(ctx, in)
	}

	switch schedules.PassMode(mode) {
	case schedules.PassModeControlPlane:
		return runControlPlanePass(ctx, in, cancel)
	case schedules.PassModeAgent:
		return runSystrapAgentPass(ctx, in, cancel)
	case schedules.PassModeIntsec:
		return runIntsecPass(ctx, in, cancel)
	default:
		return ScheduledPassResult{}, temporal.NewNonRetryableApplicationError(
			fmt.Sprintf("scheduled pass: unsupported mode %q", mode),
			"InvalidScheduledPassMode",
			nil,
		)
	}
}

// passCancel is the cancel signal of a run.
type passCancel struct {
	ch    workflow.ReceiveChannel
	heard bool
}

// drain takes a signal that waits in the channel.
func (c *passCancel) drain() bool {
	if !c.ch.ReceiveAsync(nil) {
		return false
	}
	c.heard = true
	return true
}

// cancelledPass is the result of a pass whose last turn is in.TurnSequence.
func cancelledPass(in ScheduledPassInput) ScheduledPassResult {
	return ScheduledPassResult{
		PassName: in.PassName,
		Bucket:   in.Bucket,
		Status:   "cancelled",
		Mode:     in.Mode,
		TurnsRun: in.TurnSequence,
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

func runControlPlanePass(ctx workflow.Context, in ScheduledPassInput, cancel *passCancel) (ScheduledPassResult, error) {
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
		for cancel.drain() {
		}
		if cancel.heard {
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
			if err := DrainHandlersAndSignals(ctx, nil, cancel.drain); err != nil {
				return ScheduledPassResult{}, err
			}
			if cancel.heard {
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

// passRun is one run of a pass with a model turn, in either trust domain
// (../specs/scheduled_pass).
type passRun struct {
	cancel *passCancel
	// recovery: the run hears a cancel in each step, and frees its worker before
	// the apply. An older run did both at its end.
	recovery bool
}

func newPassRun(ctx workflow.Context, cancel *passCancel) passRun {
	return passRun{
		cancel:   cancel,
		recovery: workflow.GetVersion(ctx, "scheduled-pass-recovery", workflow.DefaultVersion, 1) >= 1,
	}
}

// race runs steps until they end or the cancel signal comes. The signal stops
// the step that runs. A last step that ends with the signal counts.
func (r passRun) race(ctx workflow.Context, steps func(workflow.Context) error) error {
	if !r.recovery {
		return steps(ctx)
	}
	stepCtx, stop := workflow.WithCancel(ctx)
	defer stop()
	done, settle := workflow.NewFuture(ctx)
	workflow.Go(stepCtx, func(ctx workflow.Context) { settle.Set(nil, steps(ctx)) })
	for !done.IsReady() {
		sel := workflow.NewSelector(ctx).AddFuture(done, func(workflow.Future) {})
		if !r.cancel.heard {
			sel.AddReceive(r.cancel.ch, func(c workflow.ReceiveChannel, _ bool) {
				c.Receive(ctx, nil)
				r.cancel.heard = true
				stop()
			})
		}
		sel.Select(ctx)
	}
	err := done.Get(ctx, nil)
	if err != nil && r.cancel.heard {
		return errPassCancelled
	}
	return err
}

// passTurn is one model turn of a pass, with the activities of its trust domain.
type passTurn struct {
	grant activities.ReserveGrantInput

	// These activities run on the queue of the workflow.
	reserve, create, activate, allowEgress, resume, await, revoke, remove any

	// These two run on applyQueue.
	applyQueue        string
	stage, stageInput any
	apply             func(ctx workflow.Context, committed activities.AwaitTurnCommitResult) error
}

// turn takes a turn from its grant to the apply of its bundle.
func (r passRun) turn(ctx workflow.Context, t passTurn) (activities.AwaitTurnCommitResult, error) {
	var reserved activities.ReserveGrantResult
	var created activities.CreateActorResult
	var committed activities.AwaitTurnCommitResult

	maxTurn := time.Duration(t.grant.Assignment.MaxLifetimeSeconds) * time.Second
	t.grant.ExpiresInSeconds = int64((passSetupWindow + maxTurn + passGrantMargin) / time.Second)

	err := r.race(ctx, func(ctx workflow.Context) error {
		end := workflow.Now(ctx).Add(passSetupWindow)
		step := func(queue string, attempt time.Duration, activity, in, out any) error {
			left := end.Sub(workflow.Now(ctx))
			if left <= 0 && r.recovery {
				// The grant is too short for a turn that starts later.
				return temporal.NewApplicationError("the turn had no start in "+passSetupWindow.String(), "PassSetupTimeout")
			}
			ctx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
				TaskQueue:              queue,
				ScheduleToCloseTimeout: max(left, attempt),
				StartToCloseTimeout:    attempt,
				WaitForCancellation:    r.recovery,
				RetryPolicy:            passStepRetry(),
			})
			return workflow.ExecuteActivity(ctx, activity, in).Get(ctx, out)
		}
		if err := step("", passStepTimeout, t.reserve, t.grant, &reserved); err != nil {
			return err
		}
		if err := step(t.applyQueue, passApplyTimeout, t.stage, t.stageInput, nil); err != nil {
			return err
		}
		if err := step("", passStepTimeout, t.create, activities.CreateActorInput{
			Atespace:      t.grant.Atespace,
			ActorTemplate: t.grant.ActorTemplate,
			ActorName:     reserved.ActorName,
		}, &created); err != nil {
			return err
		}
		if err := step("", passStepTimeout, t.activate, activities.ActivateGrantInput{
			TurnID:    t.grant.TurnID,
			GrantID:   reserved.GrantID,
			Atespace:  t.grant.Atespace,
			ActorName: reserved.ActorName,
			ActorUID:  created.ActorUID,
		}, nil); err != nil {
			return err
		}
		if err := step("", passStepTimeout, t.allowEgress, activities.CreateActorEgressPolicyInput{
			Atespace:  t.grant.Atespace,
			ActorName: reserved.ActorName,
		}, nil); err != nil {
			return err
		}
		// ResumeActor fails while the pool has no free worker.
		if err := step("", passStepTimeout, t.resume, activities.ResumeActorInput{
			Atespace:  t.grant.Atespace,
			ActorName: reserved.ActorName,
		}, nil); err != nil {
			return err
		}
		ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
			ScheduleToCloseTimeout: maxTurn + passGrantMargin,
			StartToCloseTimeout:    maxTurn + passGrantMargin,
			HeartbeatTimeout:       30 * time.Second,
			WaitForCancellation:    r.recovery,
			RetryPolicy:            passStepRetry(),
		})
		return workflow.ExecuteActivity(ctx, t.await, activities.AwaitTurnCommitInput{
			TurnID:    t.grant.TurnID,
			Atespace:  t.grant.Atespace,
			ActorName: reserved.ActorName,
		}).Get(ctx, &committed)
	})

	// The answer of a reservation can get lost, so the grant goes by its turn.
	cleanup := func() {
		reason := "completed"
		switch {
		case errors.Is(err, errPassCancelled):
			reason = "cancelled"
		case err != nil:
			reason = "failed"
		}
		ctx, stop := workflow.NewDisconnectedContext(ctx)
		defer stop()
		ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
			ScheduleToCloseTimeout: passCleanupWindow,
			StartToCloseTimeout:    passStepTimeout,
			RetryPolicy:            passStepRetry(),
		})
		_ = workflow.ExecuteActivity(ctx, t.revoke, activities.RevokeGrantInput{
			TurnID:  t.grant.TurnID,
			GrantID: reserved.GrantID,
			Reason:  reason,
		}).Get(ctx, nil)
		_ = workflow.ExecuteActivity(ctx, t.remove, activities.DeleteActorInput{
			Atespace:  t.grant.Atespace,
			ActorName: reserved.ActorName,
			ActorUID:  created.ActorUID,
		}).Get(ctx, nil)
	}
	if r.recovery {
		cleanup()
	}
	if err == nil {
		err = t.apply(workflow.WithActivityOptions(ctx, passApplyOptions(t.applyQueue)), committed)
	}
	if !r.recovery {
		cleanup()
	}
	return committed, err
}

func passStepRetry() *temporal.RetryPolicy {
	return &temporal.RetryPolicy{
		InitialInterval:    time.Second,
		BackoffCoefficient: 2.0,
		MaximumInterval:    10 * time.Second,
	}
}

// passApplyOptions make a step on the apply worker last through an outage. The
// schedule starts no other run of the pass in that time.
func passApplyOptions(queue string) workflow.ActivityOptions {
	return workflow.ActivityOptions{
		TaskQueue:              queue,
		ScheduleToCloseTimeout: workItemOutageWindow,
		StartToCloseTimeout:    passApplyTimeout,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    2 * time.Second,
			BackoffCoefficient: 2.0,
			MaximumInterval:    time.Minute,
		},
	}
}

func runSystrapAgentPass(ctx workflow.Context, in ScheduledPassInput, cancel *passCancel) (ScheduledPassResult, error) {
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

	run := newPassRun(ctx, cancel)
	state.TurnSequence++
	if state.Generation <= 0 {
		state.Generation = 1
	}
	turnID := fmt.Sprintf("pass-%s-%s-t%d", sanitizeTurnToken(state.PassName), sanitizeTurnToken(state.Bucket), state.TurnSequence)

	var passActs *schedules.PassActivities
	var runnerActs *activities.RunnerActivities

	var prep schedules.PrepareAgentPassResult
	err := run.race(ctx, func(ctx workflow.Context) error {
		ctx = workflow.WithActivityOptions(ctx, passApplyOptions(applyQueue))
		return workflow.ExecuteActivity(ctx, passActs.PrepareAgentPass, schedules.PrepareAgentPassInput{
			PassName:     state.PassName,
			Bucket:       state.Bucket,
			TurnID:       turnID,
			TurnSequence: state.TurnSequence,
		}).Get(ctx, &prep)
	})
	if cancel.heard {
		return cancelledPass(in), nil
	}
	if err != nil {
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

	var applied schedules.ApplyAgentPassResult
	committed, err := run.turn(ctx, passTurn{
		grant: activities.ReserveGrantInput{
			TurnID:         turnID,
			WorkflowID:     workflowID,
			TurnSeq:        state.TurnSequence,
			Generation:     state.Generation,
			Atespace:       atespace,
			ActorTemplate:  actorTemplate,
			ActorName:      activities.DeterministicActorName(turnID, state.Generation),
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
		},
		reserve:     runnerActs.ReserveGrant,
		create:      runnerActs.CreateActor,
		activate:    runnerActs.ActivateGrant,
		allowEgress: runnerActs.CreateActorEgressPolicy,
		resume:      runnerActs.ResumeActor,
		await:       runnerActs.AwaitTurnCommit,
		revoke:      runnerActs.RevokeGrant,
		remove:      runnerActs.DeleteActor,
		applyQueue:  applyQueue,
		stage:       passActs.StagePassInputs,
		stageInput: schedules.StagePassInputsInput{
			PassName:     state.PassName,
			Bucket:       state.Bucket,
			TurnID:       turnID,
			TurnSequence: state.TurnSequence,
			InputDigest:  prep.InputDigest,
		},
		apply: func(ctx workflow.Context, committed activities.AwaitTurnCommitResult) error {
			return workflow.ExecuteActivity(ctx, passActs.ApplyAgentPassOutcome, schedules.ApplyAgentPassInput{
				PassName:       state.PassName,
				Bucket:         state.Bucket,
				TurnID:         turnID,
				TurnSequence:   state.TurnSequence,
				ManifestKey:    committed.ManifestKey,
				ManifestSHA256: committed.ManifestSHA256,
				Outcome:        committed.Outcome,
			}).Get(ctx, &applied)
		},
	})
	if errors.Is(err, errPassCancelled) {
		return cancelledPass(in), nil
	}
	if err != nil {
		return ScheduledPassResult{}, err
	}

	if applied.ContinueNextTurn && state.TurnSequence < maxTurns {
		state.PreviousSessionKey = applied.NextSessionKey
		state.PreviousSessionSHA256 = applied.NextSessionSHA256
		if err := DrainHandlersAndSignals(ctx, nil, cancel.drain); err != nil {
			return ScheduledPassResult{}, err
		}
		if !cancel.heard {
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

func runIntsecPass(ctx workflow.Context, in ScheduledPassInput, cancel *passCancel) (ScheduledPassResult, error) {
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

	run := newPassRun(ctx, cancel)
	state.TurnSequence++
	if state.Generation <= 0 {
		state.Generation = 1
	}
	turnID := fmt.Sprintf("intsec-%s-%s-t%d", sanitizeTurnToken(state.PassName), sanitizeTurnToken(state.Bucket), state.TurnSequence)

	var intsecRunner *intsec.RunnerActivities
	var intsecApply *intsec.ApplyActivities

	var prep intsec.PrepareIntsecPassResult
	err := run.race(ctx, func(ctx workflow.Context) error {
		if run.recovery {
			// The orphan-sweep pass does not see this atespace. An actor that an
			// earlier run left holds one of its two workers. A sweep that fails
			// does not stop the pass.
			sweepCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
				ScheduleToCloseTimeout: passCleanupWindow,
				StartToCloseTimeout:    passApplyTimeout,
				RetryPolicy:            passStepRetry(),
			})
			_ = workflow.ExecuteActivity(sweepCtx, intsecRunner.SweepIntsecOrphans, schedules.OrphanSweepInput{
				Atespaces: []string{intsec.Atespace},
			}).Get(ctx, nil)
		}
		ctx = workflow.WithActivityOptions(ctx, passApplyOptions(intsec.ApplyTaskQueue))
		return workflow.ExecuteActivity(ctx, intsecApply.PrepareIntsecPass, intsec.PrepareIntsecPassInput{
			PassName:     state.PassName,
			Bucket:       state.Bucket,
			TurnID:       turnID,
			TurnSequence: state.TurnSequence,
			MaxIssues:    state.MaxIssues,
		}).Get(ctx, &prep)
	})
	if cancel.heard {
		return cancelledPass(in), nil
	}
	if err != nil {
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

	poolNamespace := firstNonEmptyStr(state.PoolNamespace, intsec.PoolNamespace)
	cliName := firstNonEmptyStr(state.CLI, "claude")
	modelName := firstNonEmptyStr(state.Model, "claude-sonnet-5-5")
	modelAllow := state.ModelAllowlist
	if len(modelAllow) == 0 && modelName != "" {
		modelAllow = []string{modelName}
	}

	var applied intsec.VerifyAndApplyIntsecResult
	committed, err := run.turn(ctx, passTurn{
		grant: activities.ReserveGrantInput{
			TurnID:         turnID,
			WorkflowID:     workflowID,
			TurnSeq:        state.TurnSequence,
			Generation:     state.Generation,
			Atespace:       intsec.Atespace,
			ActorTemplate:  actorTemplate,
			ActorName:      activities.DeterministicActorName(turnID, state.Generation),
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
		},
		reserve:     intsecRunner.ReserveIntsecGrant,
		create:      intsecRunner.CreateIntsecActor,
		activate:    intsecRunner.ActivateIntsecGrant,
		allowEgress: intsecRunner.CreateIntsecEgressPolicy,
		resume:      intsecRunner.ResumeIntsecActor,
		await:       intsecRunner.AwaitIntsecTurnCommit,
		revoke:      intsecRunner.RevokeIntsecGrant,
		remove:      intsecRunner.DeleteIntsecActor,
		applyQueue:  intsec.ApplyTaskQueue,
		stage:       intsecApply.StageIntsecInputs,
		stageInput: intsec.StageIntsecInputsInput{
			PassName:     state.PassName,
			Bucket:       state.Bucket,
			TurnID:       turnID,
			TurnSequence: state.TurnSequence,
			IssueIDs:     prep.IssueIDs,
		},
		apply: func(ctx workflow.Context, committed activities.AwaitTurnCommitResult) error {
			return workflow.ExecuteActivity(ctx, intsecApply.VerifyAndApplyIntsecPass, intsec.VerifyAndApplyIntsecInput{
				PassName:       state.PassName,
				Bucket:         state.Bucket,
				TurnID:         turnID,
				TurnSequence:   state.TurnSequence,
				ManifestKey:    committed.ManifestKey,
				ManifestSHA256: committed.ManifestSHA256,
				IssueIDs:       prep.IssueIDs,
				TargetFiles:    prep.TargetFiles,
			}).Get(ctx, &applied)
		},
	})
	if errors.Is(err, errPassCancelled) {
		return cancelledPass(in), nil
	}
	if err != nil {
		return ScheduledPassResult{}, err
	}

	if applied.ContinueNextTurn && state.TurnSequence < maxTurns {
		if err := DrainHandlersAndSignals(ctx, nil, cancel.drain); err != nil {
			return ScheduledPassResult{}, err
		}
		if !cancel.heard {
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
