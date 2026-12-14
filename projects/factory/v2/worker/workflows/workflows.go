// Package workflows defines the Factory v2 Temporal workflows, deterministic
// ContinueAsNew thresholds, signal/update drain helpers, and the Slice 1
// PilotTurnWorkflow for live Systrap and KVM exit-gate validation.
package workflows

import (
	"errors"
	"fmt"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
)

const (
	// MaxHistoryLength is the deterministic ContinueAsNew history event threshold (2,000 events).
	MaxHistoryLength = 2000

	// MaxHistorySizeBytes is the deterministic ContinueAsNew history size threshold (15 MiB).
	MaxHistorySizeBytes = 15 * 1024 * 1024

	// SystrapPlacementWindow is the bounded 90-second placement wait/retry window
	// around ResumeActor to absorb Prometheus scrape, HPA scale-from-zero, and pod startup.
	SystrapPlacementWindow = 90 * time.Second

	// Signal and Update names.
	SignalPRHeadUpdated = "pr-head-updated"
	SignalWorkItemStop  = "work-item-stop"
	UpdateWorkItemSteer = "work-item-steer"
)

// Workflow ID conventions from projects/factory/v2-architecture.md.

// PRReviewWorkflowID formats pr-review/{owner}/{repo}/{pr_number}.
func PRReviewWorkflowID(owner, repo string, prNumber int) string {
	return fmt.Sprintf("pr-review/%s/%s/%d", owner, repo, prNumber)
}

// WorkItemWorkflowID formats wi/{binding}/{project}/{issue_key}.
func WorkItemWorkflowID(binding, project, issueKey string) string {
	return fmt.Sprintf("wi/%s/%s/%s", binding, project, issueKey)
}

// ScheduledPassWorkflowID formats pass/{name}/{bucket}.
func ScheduledPassWorkflowID(name, bucket string) string {
	return fmt.Sprintf("pass/%s/%s", name, bucket)
}

// PilotTurnWorkflowID formats pilot-turn/{atespace}/{turn_id}.
func PilotTurnWorkflowID(atespace, turnID string) string {
	return fmt.Sprintf("pilot-turn/%s/%s", atespace, turnID)
}

// ShouldContinueAsNew reports whether the current workflow run has reached the
// Factory v2 ContinueAsNew limits (2,000 history events, 15 MiB history size, or
// Temporal server suggestion).
func ShouldContinueAsNew(ctx workflow.Context) bool {
	info := workflow.GetInfo(ctx)
	if info == nil {
		return false
	}
	return info.GetCurrentHistoryLength() >= MaxHistoryLength ||
		info.GetCurrentHistorySize() >= MaxHistorySizeBytes ||
		info.GetContinueAsNewSuggested()
}

// DrainHandlersAndSignals waits until all in-flight Update handlers finish
// (*activeUpdates == 0) and drains any buffered signals via drainFns before
// returning ContinueAsNewError.
func DrainHandlersAndSignals(ctx workflow.Context, activeUpdates *int, drainFns ...func() bool) error {
	if activeUpdates != nil {
		if err := workflow.Await(ctx, func() bool { return *activeUpdates == 0 }); err != nil {
			return err
		}
	}
	for _, drain := range drainFns {
		if drain == nil {
			continue
		}
		for drain() {
		}
	}
	return nil
}

// --- PRReviewWorkflow -------------------------------------------------------

// PRHeadSignal carries a compact head SHA update from factory-github-receiver.
type PRHeadSignal struct {
	HeadSHA    string `json:"head_sha"`
	DeliveryID string `json:"delivery_id"`
}

// PRReviewInput is the compact state carried across PRReviewWorkflow runs.
type PRReviewInput struct {
	Owner        string `json:"owner"`
	Repo         string `json:"repo"`
	PRNumber     int    `json:"pr_number"`
	HeadSHA      string `json:"head_sha"`
	ReviewRounds int    `json:"review_rounds"`
	Closed       bool   `json:"closed,omitempty"`
}

// PRReviewResult is the compact terminal receipt of PRReviewWorkflow.
type PRReviewResult struct {
	Owner        string `json:"owner"`
	Repo         string `json:"repo"`
	PRNumber     int    `json:"pr_number"`
	HeadSHA      string `json:"head_sha"`
	ReviewRounds int    `json:"review_rounds"`
	Status       string `json:"status"`
}

// PRReviewWorkflow coordinates head tracking and review rounds for one PR.
// A newer head SHA supersedes any previous head; history rolls over cleanly via ContinueAsNew.
func PRReviewWorkflow(ctx workflow.Context, in PRReviewInput) (PRReviewResult, error) {
	state := in
	headCh := workflow.GetSignalChannel(ctx, SignalPRHeadUpdated)

	drainHeads := func() bool {
		var sig PRHeadSignal
		if !headCh.ReceiveAsync(&sig) {
			return false
		}
		if sig.HeadSHA != "" && sig.HeadSHA != state.HeadSHA {
			state.HeadSHA = sig.HeadSHA
			state.ReviewRounds++
		}
		return true
	}

	// Drain any signals already queued on start/ContinueAsNew.
	for drainHeads() {
	}

	if ShouldContinueAsNew(ctx) && !state.Closed {
		if err := DrainHandlersAndSignals(ctx, nil, drainHeads); err != nil {
			return PRReviewResult{}, err
		}
		return PRReviewResult{}, workflow.NewContinueAsNewError(ctx, PRReviewWorkflow, state)
	}

	if state.HeadSHA != "" && state.ReviewRounds == 0 {
		state.ReviewRounds = 1
	}

	return PRReviewResult{
		Owner:        state.Owner,
		Repo:         state.Repo,
		PRNumber:     state.PRNumber,
		HeadSHA:      state.HeadSHA,
		ReviewRounds: state.ReviewRounds,
		Status:       "reviewed",
	}, nil
}

// --- WorkItemWorkflow -------------------------------------------------------

// WorkItemStopSignal requests a monotonic operator stop on a work item.
type WorkItemStopSignal struct {
	StopGeneration int    `json:"stop_generation"`
	RequestedBy    string `json:"requested_by"`
	Reason         string `json:"reason"`
}

// WorkItemSteerUpdate carries an authenticated compact operator decision/steer receipt.
type WorkItemSteerUpdate struct {
	Operator        string `json:"operator"`
	ExpectedHeadSHA string `json:"expected_head_sha"`
	IdempotencyKey  string `json:"idempotency_key"`
	Action          string `json:"action"`
}

// WorkItemSteerAck acknowledges an accepted operator update.
type WorkItemSteerAck struct {
	Accepted       bool   `json:"accepted"`
	IdempotencyKey string `json:"idempotency_key"`
}

// WorkItemInput is the compact state carried across WorkItemWorkflow runs.
type WorkItemInput struct {
	Binding        string `json:"binding"`
	Project        string `json:"project"`
	IssueKey       string `json:"issue_key"`
	StopGeneration int    `json:"stop_generation"`
	TurnSequence   int    `json:"turn_sequence"`
	LastSteerKey   string `json:"last_steer_key,omitempty"`
}

// WorkItemResult is the compact terminal receipt of WorkItemWorkflow.
type WorkItemResult struct {
	IssueKey       string `json:"issue_key"`
	StopGeneration int    `json:"stop_generation"`
	TurnSequence   int    `json:"turn_sequence"`
	Status         string `json:"status"`
}

// WorkItemWorkflow orchestrates implementation turns, operator updates, and monotonic stops.
func WorkItemWorkflow(ctx workflow.Context, in WorkItemInput) (WorkItemResult, error) {
	state := in
	activeUpdates := 0
	stopped := false

	if err := workflow.SetUpdateHandlerWithOptions(
		ctx,
		UpdateWorkItemSteer,
		func(_ workflow.Context, req WorkItemSteerUpdate) (WorkItemSteerAck, error) {
			activeUpdates++
			defer func() { activeUpdates-- }()
			state.LastSteerKey = req.IdempotencyKey
			return WorkItemSteerAck{Accepted: true, IdempotencyKey: req.IdempotencyKey}, nil
		},
		workflow.UpdateHandlerOptions{
			Validator: func(_ workflow.Context, req WorkItemSteerUpdate) error {
				if req.Operator == "" || req.IdempotencyKey == "" {
					return errors.New("steer update requires operator and idempotency_key")
				}
				return nil
			},
		},
	); err != nil {
		return WorkItemResult{}, err
	}

	stopCh := workflow.GetSignalChannel(ctx, SignalWorkItemStop)
	drainStops := func() bool {
		var sig WorkItemStopSignal
		if !stopCh.ReceiveAsync(&sig) {
			return false
		}
		if sig.StopGeneration > state.StopGeneration {
			state.StopGeneration = sig.StopGeneration
		}
		stopped = true
		return true
	}

	for drainStops() {
	}

	if stopped {
		if err := DrainHandlersAndSignals(ctx, &activeUpdates, drainStops); err != nil {
			return WorkItemResult{}, err
		}
		return WorkItemResult{
			IssueKey:       state.IssueKey,
			StopGeneration: state.StopGeneration,
			TurnSequence:   state.TurnSequence,
			Status:         "stopped",
		}, nil
	}

	if ShouldContinueAsNew(ctx) {
		if err := DrainHandlersAndSignals(ctx, &activeUpdates, drainStops); err != nil {
			return WorkItemResult{}, err
		}
		return WorkItemResult{}, workflow.NewContinueAsNewError(ctx, WorkItemWorkflow, state)
	}

	state.TurnSequence++
	if err := DrainHandlersAndSignals(ctx, &activeUpdates, drainStops); err != nil {
		return WorkItemResult{}, err
	}
	return WorkItemResult{
		IssueKey:       state.IssueKey,
		StopGeneration: state.StopGeneration,
		TurnSequence:   state.TurnSequence,
		Status:         "completed",
	}, nil
}

// --- ScheduledPassWorkflow --------------------------------------------------

// ScheduledPassInput configures one periodic factory pass execution.
type ScheduledPassInput struct {
	PassName string `json:"pass_name"`
	Bucket   string `json:"bucket"`
}

// ScheduledPassResult is the compact receipt of one ScheduledPassWorkflow execution.
type ScheduledPassResult struct {
	PassName string `json:"pass_name"`
	Bucket   string `json:"bucket"`
	Status   string `json:"status"`
}

// ScheduledPassWorkflow executes one bounded periodic pass activity (such as SweepOrphanActors).
func ScheduledPassWorkflow(ctx workflow.Context, in ScheduledPassInput) (ScheduledPassResult, error) {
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

// --- Slice 1 PilotTurnWorkflow ----------------------------------------------

// PilotTurnInput configures a single end-to-end direct-ATE turn against
// factory-artifacts and ate-api-server for the Slice 1 Systrap & KVM exit gate.
type PilotTurnInput struct {
	TurnID        string                `json:"turn_id"`
	Generation    int                   `json:"generation"`
	Atespace      string                `json:"atespace"`
	ActorTemplate string                `json:"actor_template"`
	Pool          string                `json:"pool"`
	PoolNamespace string                `json:"pool_namespace,omitempty"`
	PoolName      string                `json:"pool_name,omitempty"`
	InputManifest string                `json:"input_manifest"`
	InputKeys     []activities.InputRef `json:"input_keys,omitempty"`
	// MaxTurnSeconds bounds AwaitTurnCommit (defaults to 600s when <= 0; capped at 3600s).
	MaxTurnSeconds int `json:"max_turn_seconds,omitempty"`

	// Optional grant & actor assignment parameters persisted on turn_grant.
	Role               string            `json:"role,omitempty"`
	ModelAllowlist     []string          `json:"model_allowlist,omitempty"`
	CLI                string            `json:"cli,omitempty"`
	CLIVersion         string            `json:"cli_version,omitempty"`
	Prompt             string            `json:"prompt,omitempty"`
	Model              string            `json:"model,omitempty"`
	Command            []string          `json:"command,omitempty"`
	BaseSHA            string            `json:"base_sha,omitempty"`
	SessionID          string            `json:"session_id,omitempty"`
	Resume             bool              `json:"resume,omitempty"`
	MaxLifetimeSeconds int               `json:"max_lifetime_seconds,omitempty"`
	ContextWindow      int               `json:"context_window,omitempty"`
	StaticConfigPath   string            `json:"static_config_path,omitempty"`
	Env                map[string]string `json:"env,omitempty"`
	TargetFiles        []string          `json:"target_files,omitempty"`
}

// PilotTurnResult is the compact committed receipt of a Slice 1 pilot turn.
type PilotTurnResult struct {
	TurnID         string `json:"turn_id"`
	GrantID        string `json:"grant_id"`
	ActorName      string `json:"actor_name"`
	ActorUID       string `json:"actor_uid"`
	ManifestKey    string `json:"manifest_key"`
	ManifestSHA256 string `json:"manifest_sha256"`
	Outcome        string `json:"outcome"`
}

func pilotTurnAssignment(in PilotTurnInput) *activities.TurnAssignment {
	if in.CLI == "" && in.CLIVersion == "" && in.Prompt == "" && in.Model == "" &&
		len(in.Command) == 0 && in.BaseSHA == "" && in.SessionID == "" && !in.Resume &&
		in.MaxLifetimeSeconds == 0 && in.ContextWindow == 0 && in.StaticConfigPath == "" &&
		len(in.Env) == 0 && len(in.TargetFiles) == 0 {
		return nil
	}
	return &activities.TurnAssignment{
		CLI:                in.CLI,
		CLIVersion:         in.CLIVersion,
		Model:              in.Model,
		Prompt:             in.Prompt,
		Command:            in.Command,
		BaseSHA:            in.BaseSHA,
		SessionID:          in.SessionID,
		Resume:             in.Resume,
		MaxLifetimeSeconds: in.MaxLifetimeSeconds,
		ContextWindow:      in.ContextWindow,
		StaticConfigPath:   in.StaticConfigPath,
		Env:                in.Env,
		TargetFiles:        in.TargetFiles,
	}
}

// PilotTurnWorkflow runs one complete outbound turn protocol cycle:
// ReserveGrant -> CreateActor -> CreateActorEgressPolicy -> ActivateGrant ->
// ResumeActor (with 90s Systrap placement window) -> AwaitTurnCommit, with
// disconnected cleanup (RevokeGrant + DeleteActor).
func PilotTurnWorkflow(ctx workflow.Context, in PilotTurnInput) (res PilotTurnResult, retErr error) {
	actorName := activities.DeterministicActorName(in.TurnID, in.Generation)
	var acts *activities.RunnerActivities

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

	var workflowID string
	if info := workflow.GetInfo(ctx); info != nil {
		workflowID = info.WorkflowExecution.ID
	}

	var reserved activities.ReserveGrantResult
	if err := workflow.ExecuteActivity(shortCtx, acts.ReserveGrant, activities.ReserveGrantInput{
		TurnID:         in.TurnID,
		WorkflowID:     workflowID,
		Generation:     in.Generation,
		Atespace:       in.Atespace,
		ActorTemplate:  in.ActorTemplate,
		ActorName:      actorName,
		Pool:           in.Pool,
		PoolNamespace:  in.PoolNamespace,
		PoolName:       in.PoolName,
		Role:           in.Role,
		ModelAllowlist: in.ModelAllowlist,
		InputManifest:  in.InputManifest,
		InputKeys:      in.InputKeys,
		Assignment:     pilotTurnAssignment(in),
	}).Get(ctx, &reserved); err != nil {
		return PilotTurnResult{}, err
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
		_ = workflow.ExecuteActivity(cleanActCtx, acts.RevokeGrant, activities.RevokeGrantInput{
			GrantID: reserved.GrantID,
			Reason:  reason,
		}).Get(cleanupCtx, nil)
		_ = workflow.ExecuteActivity(cleanActCtx, acts.DeleteActor, activities.DeleteActorInput{
			Atespace:  in.Atespace,
			ActorName: reserved.ActorName,
			ActorUID:  actorUID,
		}).Get(cleanupCtx, nil)
	}()

	var created activities.CreateActorResult
	if err := workflow.ExecuteActivity(shortCtx, acts.CreateActor, activities.CreateActorInput{
		Atespace:      in.Atespace,
		ActorTemplate: in.ActorTemplate,
		ActorName:     reserved.ActorName,
	}).Get(ctx, &created); err != nil {
		return PilotTurnResult{}, err
	}
	actorUID = created.ActorUID

	if err := workflow.ExecuteActivity(shortCtx, acts.ActivateGrant, activities.ActivateGrantInput{
		GrantID:   reserved.GrantID,
		Atespace:  in.Atespace,
		ActorName: reserved.ActorName,
		ActorUID:  actorUID,
	}).Get(ctx, nil); err != nil {
		return PilotTurnResult{}, err
	}

	// Version-gated so pre-egress-policy golden histories replay deterministically
	// while all new runs attach the actor's Substrate EgressPolicy before ResumeActor.
	if workflow.GetVersion(ctx, "actor-egress-policy", workflow.DefaultVersion, 1) >= 1 {
		if err := workflow.ExecuteActivity(shortCtx, acts.CreateActorEgressPolicy, activities.CreateActorEgressPolicyInput{
			Atespace:  in.Atespace,
			ActorName: reserved.ActorName,
		}).Get(ctx, nil); err != nil {
			return PilotTurnResult{}, err
		}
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
	var resumed activities.ResumeActorResult
	if err := workflow.ExecuteActivity(resumeCtx, acts.ResumeActor, activities.ResumeActorInput{
		Atespace:  in.Atespace,
		ActorName: reserved.ActorName,
	}).Get(ctx, &resumed); err != nil {
		return PilotTurnResult{}, err
	}

	maxWait := time.Duration(in.MaxTurnSeconds) * time.Second
	if maxWait <= 0 {
		maxWait = 10 * time.Minute
	}
	if maxWait > time.Hour {
		maxWait = time.Hour
	}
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
	if err := workflow.ExecuteActivity(commitCtx, acts.AwaitTurnCommit, activities.AwaitTurnCommitInput{
		TurnID:    in.TurnID,
		Atespace:  in.Atespace,
		ActorName: reserved.ActorName,
	}).Get(ctx, &committed); err != nil {
		return PilotTurnResult{}, err
	}

	return PilotTurnResult{
		TurnID:         in.TurnID,
		GrantID:        reserved.GrantID,
		ActorName:      reserved.ActorName,
		ActorUID:       actorUID,
		ManifestKey:    committed.ManifestKey,
		ManifestSHA256: committed.ManifestSHA256,
		Outcome:        committed.Outcome,
	}, nil
}
