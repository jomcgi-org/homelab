// Package workflows defines the Factory v2 Temporal workflows, deterministic
// ContinueAsNew thresholds, signal/update drain helpers, and the Slice 1
// PilotTurnWorkflow for live Systrap and KVM exit-gate validation.
package workflows

import (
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

// FeatureWorkflowID formats feature/{binding}/{project}/{issue_key}.
func FeatureWorkflowID(binding, project, issueKey string) string {
	return fmt.Sprintf("feature/%s/%s/%s", binding, project, issueKey)
}

// TreasuryWorkflowID names the quota and pool controller of one binding.
func TreasuryWorkflowID(binding string) string { return "treasury/" + binding }

// FactoryOrchestratorWorkflowID formats factory-orchestrator/{binding}.
func FactoryOrchestratorWorkflowID(binding string) string {
	return "factory-orchestrator/" + binding
}

// PerfOrchestratorWorkflowID formats perf-orchestrator/{binding}/{project}.
func PerfOrchestratorWorkflowID(binding, project string) string {
	return fmt.Sprintf("perf-orchestrator/%s/%s", binding, project)
}

// ScheduledPassWorkflowID formats pass/{name}/{bucket}.
func ScheduledPassWorkflowID(name, bucket string) string {
	return fmt.Sprintf("pass/%s/%s", name, bucket)
}

// ExperimentWorkflowID formats exp/{binding}. All experiments share it, because the
// evaluator takes one at a time and Temporal keeps one open run of a workflow ID.
func ExperimentWorkflowID(binding string) string {
	return "exp/" + binding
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

// PRReviewWorkflow and its types live in pr_review.go.

// WorkItemWorkflow and its types live in work_item.go.

// FeatureWorkflow and its types live in feature.go.

// FactoryOrchestratorWorkflow and its types live in factory_orchestrator.go.

// ExperimentWorkflow and its types live in experiment.go.

// ScheduledPassWorkflow and its types live in scheduled_pass.go.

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
	MaxSpendMicros     int64             `json:"max_spend_micros,omitempty"` // of the grant, or no limit when zero
	MaxConcurrency     int               `json:"max_concurrency,omitempty"`  // of the model calls, or one when zero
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

// PilotTurnReserveInput builds the ReserveGrantInput for PilotTurnWorkflow so
// callers that pre-reserve a grant before staging inputs send identical fields.
func PilotTurnReserveInput(workflowID string, in PilotTurnInput) activities.ReserveGrantInput {
	return activities.ReserveGrantInput{
		TurnID:         in.TurnID,
		WorkflowID:     workflowID,
		Generation:     in.Generation,
		Atespace:       in.Atespace,
		ActorTemplate:  in.ActorTemplate,
		ActorName:      activities.DeterministicActorName(in.TurnID, in.Generation),
		Pool:           in.Pool,
		PoolNamespace:  in.PoolNamespace,
		PoolName:       in.PoolName,
		Role:           in.Role,
		ModelAllowlist: in.ModelAllowlist,
		InputManifest:  in.InputManifest,
		InputKeys:      in.InputKeys,
		Assignment:     pilotTurnAssignment(in),
		BudgetMicros:   in.MaxSpendMicros,
		MaxConcurrency: in.MaxConcurrency,
	}
}

// PilotTurnWorkflow runs one complete outbound turn protocol cycle:
// ReserveGrant -> CreateActor -> CreateActorEgressPolicy -> ActivateGrant ->
// ResumeActor (with 90s Systrap placement window) -> AwaitTurnCommit, with
// disconnected cleanup (RevokeGrant + DeleteActor).
func PilotTurnWorkflow(ctx workflow.Context, in PilotTurnInput) (res PilotTurnResult, retErr error) {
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
	if err := workflow.ExecuteActivity(shortCtx, acts.ReserveGrant, PilotTurnReserveInput(workflowID, in)).Get(ctx, &reserved); err != nil {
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
