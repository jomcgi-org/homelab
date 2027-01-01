// invariant: HOME-138-1
// invariant: HOME-1513-1

package workflows

import (
	"cmp"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
)

const (
	// AuthorApplyTaskQueue is the dedicated privileged task queue for author-apply.
	AuthorApplyTaskQueue = "author-apply"

	// ReviewerRunnerTaskQueue is the dedicated task queue for pre-push review turns.
	ReviewerRunnerTaskQueue = "reviewer-runner"

	// SignalWorkItemDeliveryEvent wakes WorkItemWorkflow on GitHub PR/CI/merge-queue events.
	SignalWorkItemDeliveryEvent = "work-item-delivery-event"

	// UpdateWorkItemDecide accepts an authenticated operator decision (/decide).
	UpdateWorkItemDecide = "work-item-decide"

	// QueryWorkItemStatus returns a WorkItemStatus.
	QueryWorkItemStatus = "work-item-status"

	defaultAuthorAtespace = "factory-r-homelab"

	defaultWorkItemMaxTurnDuration = 30 * time.Minute
	defaultWorkItemPrePushDuration = 15 * time.Minute
	// A delivery signal wakes the item when its PR changes. The wait is for a
	// lost one.
	defaultWorkItemDeliveryPollWait = 5 * time.Minute
	olderWorkItemDeliveryPollWait   = 30 * time.Second
	// The PR changed between its read and the enqueue, so the item reads it again
	// soon. The signal of that change came before the wait.
	defaultWorkItemDeliveryRecheckWait = 30 * time.Second
	defaultWorkItemBlockerPollWait     = 60 * time.Second
	defaultWorkItemMaxReviewRounds     = 3

	// workItemOutageWindow is how long the run waits for factory-artifacts,
	// GitHub and the tracker before it fails.
	workItemOutageWindow = 24 * time.Hour

	// prePushCIRun is longer than one run in factory-ci-attester, which ends after
	// 50 minutes. prePushCIWindow has the wait for the runs of other work items too.
	// After it the run goes on without a result.
	prePushCIRun    = 55 * time.Minute
	prePushCIWindow = 75 * time.Minute

	// workItemRoundBackoff is the wait after an author round that failed.
	workItemRoundBackoff = 5 * time.Minute
)

// WorkItemStopSignal requests a monotonic operator stop on a work item.
type WorkItemStopSignal struct {
	StopGeneration int    `json:"stop_generation"`
	RequestedBy    string `json:"requested_by"`
	Reason         string `json:"reason"`
}

// WorkItemDeliverySignal wakes a waiting WorkItemWorkflow on delivery events
// (PR checks, review verdicts, merge-queue removal, merge, or blocker unblocked).
type WorkItemDeliverySignal struct {
	EventKind string `json:"event_kind"`
	HeadSHA   string `json:"head_sha,omitempty"`
	PRNumber  int    `json:"pr_number,omitempty"`
	Summary   string `json:"summary,omitempty"`
}

// WorkItemSteerUpdate carries an authenticated compact operator steer request (/steer).
type WorkItemSteerUpdate struct {
	Operator         string `json:"operator"`
	ExpectedHeadSHA  string `json:"expected_head_sha"`
	ExpectedRevision int    `json:"expected_revision"`
	IdempotencyKey   string `json:"idempotency_key"`
	Action           string `json:"action"`
	Instructions     string `json:"instructions,omitempty"`
}

// WorkItemSteerAck acknowledges an accepted operator /steer update.
type WorkItemSteerAck struct {
	Accepted       bool   `json:"accepted"`
	IdempotencyKey string `json:"idempotency_key"`
	Revision       int    `json:"revision"`
	Replayed       bool   `json:"replayed,omitempty"`
}

// WorkItemDecideUpdate carries an authenticated compact operator decision (/decide).
type WorkItemDecideUpdate struct {
	Operator         string `json:"operator"`
	ExpectedHeadSHA  string `json:"expected_head_sha"`
	ExpectedRevision int    `json:"expected_revision"`
	IdempotencyKey   string `json:"idempotency_key"`
	ProposalKey      string `json:"proposal_key,omitempty"`
	Decision         string `json:"decision"`
	Choice           string `json:"choice,omitempty"`
	Comment          string `json:"comment,omitempty"`
}

// WorkItemDecideAck acknowledges an accepted operator /decide update.
type WorkItemDecideAck struct {
	Accepted       bool   `json:"accepted"`
	IdempotencyKey string `json:"idempotency_key"`
	Decision       string `json:"decision"`
	Choice         string `json:"choice,omitempty"`
	Revision       int    `json:"revision"`
	Replayed       bool   `json:"replayed,omitempty"`
}

// WorkItemInput is the compact state carried across WorkItemWorkflow runs
// (including ContinueAsNew boundaries). All fields avoid payloadguard forbidden keys.
type WorkItemInput struct {
	BudgetEnabled         bool                     `json:"budget_enabled,omitempty"`
	BudgetRunID           string                   `json:"budget_run_id,omitempty"`
	Binding               string                   `json:"binding"`
	Project               string                   `json:"project"`
	IssueKey              string                   `json:"issue_key"`
	IssueID               int64                    `json:"issue_id,omitempty"`
	FeatureKey            string                   `json:"feature_key,omitempty"`         // the parent feature, which funds the item
	FeatureWorkflowID     string                   `json:"feature_workflow_id,omitempty"` // the run that gets the end of the item
	Repository            string                   `json:"repository,omitempty"`
	BaseRef               string                   `json:"base_ref,omitempty"`
	BaseSHA               string                   `json:"base_sha,omitempty"`
	Branch                string                   `json:"branch,omitempty"`
	ExpectedTitle         string                   `json:"expected_title,omitempty"`
	AuthorApp             string                   `json:"author_app,omitempty"`
	AuthorAtespace        string                   `json:"author_atespace,omitempty"`
	AuthorTemplate        string                   `json:"author_template,omitempty"`
	AuthorPool            string                   `json:"author_pool,omitempty"`
	AuthorModel           string                   `json:"author_model,omitempty"`
	AuthorCLI             string                   `json:"author_cli,omitempty"`
	ReviewerAtespace      string                   `json:"reviewer_atespace,omitempty"`
	ReviewerTemplate      string                   `json:"reviewer_template,omitempty"`
	ReviewerPool          string                   `json:"reviewer_pool,omitempty"`
	ReviewerModel         string                   `json:"reviewer_model,omitempty"`
	ReviewerCLI           string                   `json:"reviewer_cli,omitempty"`
	ReviewerTaskQueue     string                   `json:"reviewer_task_queue,omitempty"`
	PrePushPriorityTier   int                      `json:"pre_push_priority_tier,omitempty"`
	PrePushStarveSeconds  int                      `json:"pre_push_starve_seconds,omitempty"`
	PrePushMaxConcurrency int                      `json:"pre_push_max_concurrency,omitempty"`
	SkipPrePushReview     bool                     `json:"skip_pre_push_review,omitempty"`
	AllowedOperators      []string                 `json:"allowed_operators,omitempty"`
	Blockers              []author.BlockerInfo     `json:"blockers,omitempty"`
	OpenPulls             []author.OpenPullSummary `json:"open_pulls,omitempty"`
	StopGeneration        int                      `json:"stop_generation"`
	Revision              int                      `json:"revision,omitempty"`
	TurnSequence          int                      `json:"turn_sequence"`
	CurrentHeadSHA        string                   `json:"current_head_sha,omitempty"`
	CurrentTreeSHA        string                   `json:"current_tree_sha,omitempty"`
	LastAuthorTurnID      string                   `json:"last_author_turn_id,omitempty"`
	LastSessionTurnID     string                   `json:"last_session_turn_id,omitempty"`
	LastSessionID         string                   `json:"last_session_id,omitempty"`
	LastSessionBlobKey    string                   `json:"last_session_blob_key,omitempty"`
	PRNumber              int                      `json:"pr_number,omitempty"`
	PRNodeID              string                   `json:"pr_node_id,omitempty"`
	PRHeadSHA             string                   `json:"pr_head_sha,omitempty"`       // the head that the run pushed or read last
	AwaitingDelivery      bool                     `json:"awaiting_delivery,omitempty"` // the PR needs no author round now
	HandledRemovalAt      time.Time                `json:"handled_removal_at,omitzero"` // older removals from the merge queue have their answer
	RequeueCount          int                      `json:"requeue_count,omitempty"`
	ReviewCap             author.ReviewCapState    `json:"review_cap,omitempty"`
	LastSteerKey          string                   `json:"last_steer_key,omitempty"`
	PendingSteerNotes     string                   `json:"pending_steer_notes,omitempty"`
	LastDecideKey         string                   `json:"last_decide_key,omitempty"`
	LastDecision          string                   `json:"last_decision,omitempty"`
	FeedbackSummary       string                   `json:"feedback_summary,omitempty"`
	RebaseRequired        bool                     `json:"rebase_required,omitempty"`
	MaxTurnSeconds        int                      `json:"max_turn_seconds,omitempty"`
	DeliveryPollSeconds   int                      `json:"delivery_poll_seconds,omitempty"`
	BlockerPollSeconds    int                      `json:"blocker_poll_seconds,omitempty"`
	ForceContinueAsNew    bool                     `json:"force_continue_as_new,omitempty"`
	FactoryWorkflowID     string                   `json:"factory_workflow_id,omitempty"` // the factory orchestrator, which gets the outcome
	BaselineUnits         uint64                   `json:"baseline_units,omitempty"`      // what older runs of the item spent
}

// WorkItemStatus answers the work-item-status query.
type WorkItemStatus struct {
	Repository string `json:"repository"`
	PRNumber   int    `json:"pr_number,omitempty"`
	// AwaitingDelivery says that the item waits for the review, the checks or the
	// merge queue of its PR.
	AwaitingDelivery bool `json:"awaiting_delivery,omitempty"`
	// OutsideSince is when the item began its present wait for CI, or for the next
	// change of its PR. Zero: the item waits for nothing outside the factory.
	OutsideSince time.Time `json:"outside_since,omitzero"`
}

// WorkItemResult is the compact terminal receipt of WorkItemWorkflow.
type WorkItemResult struct {
	IssueKey         string `json:"issue_key"`
	StopGeneration   int    `json:"stop_generation"`
	Revision         int    `json:"revision,omitempty"`
	TurnSequence     int    `json:"turn_sequence"`
	PrePushRounds    int    `json:"pre_push_rounds,omitempty"`
	PRNumber         int    `json:"pr_number,omitempty"`
	HeadSHA          string `json:"head_sha,omitempty"`
	RequeueCount     int    `json:"requeue_count,omitempty"`
	ReviewRounds     int    `json:"review_rounds,omitempty"` // rounds after the first push
	Status           string `json:"status"`
	Reason           string `json:"reason,omitempty"`
	CompensatedCount int    `json:"compensated_count,omitempty"`
}

// WorkItemWorkflow orchestrates implementation turns on author-runner, bounded
// hot pre-push review (max 3 rounds via shared AcquireReviewSlot +
// candidate_review_v1), verified patch.bundle publication via author-apply,
// delivery + HOME-1513-1 merge-queue recovery, HOME-1741-1 blocker admission,
// operator /decide and /steer updates, monotonic stop_generation + HOME-138-1
// compensation, and ContinueAsNew at 2,000 events / 15 MiB.
func WorkItemWorkflow(ctx workflow.Context, in WorkItemInput) (WorkItemResult, error) {
	return runWorkItemV2(ctx, in)
}

type authorTurnOutcome struct {
	commit activities.AwaitTurnCommitResult
	err    error
}

// WorkItemAuthorTurnID derives a deterministic author turn ID scoped to the
// workflow run so restarting a failed WorkItemWorkflow execution never
// collides with expired or aborted turn_grant rows from an earlier run.
func WorkItemAuthorTurnID(project, issueKey, runID string, turnSeq int) string {
	if tok := shortRunToken(runID); tok != "" {
		return fmt.Sprintf("wi-%s-%s-%s-t%d", project, issueKey, tok, turnSeq)
	}
	return fmt.Sprintf("wi-%s-%s-t%d", project, issueKey, turnSeq)
}

// WorkItemPrePushTurnID derives a deterministic pre-push review turn ID scoped
// to the workflow run so restarted WorkItemWorkflow executions never collide
// with prior review_admission or turn_grant rows.
func WorkItemPrePushTurnID(project, issueKey, runID string, turnSeq, round int) string {
	if tok := shortRunToken(runID); tok != "" {
		return fmt.Sprintf("prepush-%s-%s-%s-t%d-r%d", project, issueKey, tok, turnSeq, round)
	}
	return fmt.Sprintf("prepush-%s-%s-t%d-r%d", project, issueKey, turnSeq, round)
}

func shortRunToken(runID string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(runID) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			if b.Len() == 8 {
				break
			}
		}
	}
	return b.String()
}

// runWorkItemV2 delivers the item. A stop that the run accepted outlives each
// other end, also a failure: without it the dispatcher starts the item again
// (StopSettled in ../specs/work_item_stop).
func runWorkItemV2(ctx workflow.Context, in WorkItemInput) (WorkItemResult, error) {
	var settleStop func() (settled bool, res WorkItemResult, err error)
	outcome := startOutcome(ctx, author.OutcomeInput{
		Kind: author.OutcomePR, IssueKey: in.IssueKey, FeatureKey: in.FeatureKey, BudgetEnabled: in.BudgetEnabled, BaselineUnits: in.BaselineUnits,
	}, in.FactoryWorkflowID)
	if outcome != nil {
		in.BaselineUnits = outcome.BaselineUnits
	}
	res, err := deliverWorkItem(ctx, in, &settleStop)
	if workflow.IsContinueAsNewError(err) {
		return res, err
	}
	if settleStop != nil {
		if settled, stopRes, stopErr := settleStop(); settled {
			res, err = stopRes, stopErr
		}
	}
	tellFeature(ctx, in, res, err)
	if outcome != nil {
		outcome.Outcome = author.OutcomeAbandoned
		if err == nil && res.Status == "completed" {
			outcome.Outcome = author.OutcomeMerged
		} else if err == nil && res.Status == "stopped" {
			outcome.Outcome = author.OutcomeStopped
		}
		outcome.ReviewRounds = res.ReviewRounds
		settled := recordOutcome(ctx, *outcome)
		tellOrchestrator(ctx, in.FactoryWorkflowID, SignalFactoryWorkItemCompleted, WorkItemCompletedSignal{
			IssueKey: in.IssueKey, FeatureKey: in.FeatureKey, Outcome: outcome.Outcome, ReviewRounds: res.ReviewRounds, SettledUnits: settled,
		})
	}
	return res, err
}

// tellFeature sends the end of the item to its FeatureWorkflow. The feature
// also polls, so a lost signal delays it and does not block it.
func tellFeature(ctx workflow.Context, in WorkItemInput, res WorkItemResult, err error) {
	if in.FeatureWorkflowID == "" {
		return
	}
	event := FeatureChildEvent{
		IssueKey: in.IssueKey, BudgetRunID: in.BudgetRunID, Kind: FeatureChildFailed,
		Status: res.Status, PRNumber: res.PRNumber, Reason: author.CutText(res.Reason, maxFeatureNote),
	}
	switch {
	case err != nil:
		event.Status, event.Reason = "failed", author.CutText(err.Error(), maxFeatureNote)
	case res.Status == "completed":
		event.Kind = FeatureChildMerged
	}
	cleanup, cancel := workflow.NewDisconnectedContext(ctx)
	defer cancel()
	if err := workflow.SignalExternalWorkflow(cleanup, in.FeatureWorkflowID, "", SignalFeatureChildEvent, event).Get(cleanup, nil); err != nil {
		workflow.GetLogger(ctx).Warn("the feature did not get the end of the item", "issue", in.IssueKey, "error", err)
	}
}

// budgetTurnSuffix names the envelope of a metered turn. broker-meter reads it
// from the turn ID of the grant.
func budgetTurnSuffix(state WorkItemInput) string {
	if state.FeatureKey != "" {
		return ".feature." + state.FeatureKey + ".wi." + state.IssueKey
	}
	return ".wi." + state.IssueKey
}

// deliverWorkItem sets *settleStop when its handlers can accept a stop.
func deliverWorkItem(
	ctx workflow.Context,
	in WorkItemInput,
	settleStop *func() (bool, WorkItemResult, error),
) (result WorkItemResult, retErr error) {
	state := in
	defer func() { result.ReviewRounds = state.ReviewCap.ReviewRounds }()
	if state.Repository == "" {
		state.Repository = "jomcgi-org/homelab"
	}
	if state.BaseRef == "" {
		state.BaseRef = "main"
	}
	if state.Branch == "" {
		state.Branch = "factory/" + strings.ToLower(strings.TrimSpace(state.IssueKey))
	}
	if state.AuthorApp == "" {
		state.AuthorApp = "jomcgi-factory[bot]"
	}
	if state.ReviewCap.MaxReviewRounds <= 0 {
		state.ReviewCap.MaxReviewRounds = defaultWorkItemMaxReviewRounds
	}

	workItemKey := WorkItemWorkflowID(state.Binding, state.Project, state.IssueKey)
	var runID string
	if info := workflow.GetInfo(ctx); info != nil {
		if info.WorkflowExecution.ID != "" {
			workItemKey = info.WorkflowExecution.ID
		}
		runID = info.WorkflowExecution.RunID
	}
	runScopedV1 := workflow.GetVersion(ctx, "work-item-run-scoped-turn-id", workflow.DefaultVersion, 1) >= 1
	// stopFirst: the run reads an accepted stop before it starts a GitHub
	// write (NoWriteAfterStop in ../specs/work_item_stop).
	stopFirst := workflow.GetVersion(ctx, "work-item-stop-before-write", workflow.DefaultVersion, 1) >= 1

	activeUpdates := 0
	stopped := false
	stopRequestedBy := ""
	stopReason := ""
	deliveryDirty := false
	wakeCh := workflow.NewBufferedChannel(ctx, 8)
	notifyWake := func() {
		// Non-blocking wakeup for blocker/delivery waits and active turns.
		wakeCh.SendAsync(struct{}{})
	}

	var runnerActs *activities.RunnerActivities
	var authorActs *author.AuthorApplyActivities

	applyAO := workflow.ActivityOptions{
		TaskQueue:           AuthorApplyTaskQueue,
		StartToCloseTimeout: 3 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    2 * time.Second,
			BackoffCoefficient: 2.0,
			MaximumInterval:    30 * time.Second,
			MaximumAttempts:    3,
		},
	}

	var outsideSince time.Time
	deliveryState := ""
	if err := workflow.SetQueryHandler(ctx, QueryWorkItemStatus, func() (WorkItemStatus, error) {
		return WorkItemStatus{Repository: state.Repository, PRNumber: state.PRNumber, AwaitingDelivery: state.AwaitingDelivery, OutsideSince: outsideSince}, nil
	}); err != nil {
		return WorkItemResult{}, err
	}

	// Register operator /steer UpdateWorkflow handler with pre-history validation.
	if err := workflow.SetUpdateHandlerWithOptions(
		ctx,
		UpdateWorkItemSteer,
		func(_ workflow.Context, req WorkItemSteerUpdate) (WorkItemSteerAck, error) {
			activeUpdates++
			defer func() { activeUpdates-- }()
			if req.IdempotencyKey == state.LastSteerKey {
				return WorkItemSteerAck{
					Accepted:       true,
					IdempotencyKey: req.IdempotencyKey,
					Revision:       state.Revision,
					Replayed:       true,
				}, nil
			}
			state.Revision++
			state.LastSteerKey = req.IdempotencyKey
			state.PendingSteerNotes = strings.TrimSpace(req.Instructions)
			if strings.EqualFold(strings.TrimSpace(req.Action), "stop") {
				stopped = true
				stopRequestedBy = req.Operator
				stopReason = firstNonEmpty(req.Instructions, "operator steer stop")
				notifyWake()
			}
			return WorkItemSteerAck{
				Accepted:       true,
				IdempotencyKey: req.IdempotencyKey,
				Revision:       state.Revision,
			}, nil
		},
		workflow.UpdateHandlerOptions{
			Validator: func(_ workflow.Context, req WorkItemSteerUpdate) error {
				if req.IdempotencyKey != "" && req.IdempotencyKey == state.LastSteerKey {
					return author.ValidateOperatorUpdate(author.OperatorUpdateValidationInput{
						Operator:         req.Operator,
						AllowedOperators: state.AllowedOperators,
						ExpectedHeadSHA:  req.ExpectedHeadSHA,
						CurrentHeadSHA:   state.CurrentHeadSHA,
						ExpectedRevision: state.Revision,
						CurrentRevision:  state.Revision,
						IdempotencyKey:   req.IdempotencyKey,
					})
				}
				return author.ValidateOperatorUpdate(author.OperatorUpdateValidationInput{
					Operator:         req.Operator,
					AllowedOperators: state.AllowedOperators,
					ExpectedHeadSHA:  req.ExpectedHeadSHA,
					CurrentHeadSHA:   state.CurrentHeadSHA,
					ExpectedRevision: req.ExpectedRevision,
					CurrentRevision:  state.Revision,
					IdempotencyKey:   req.IdempotencyKey,
				})
			},
		},
	); err != nil {
		return WorkItemResult{}, err
	}

	// Register operator /decide UpdateWorkflow handler with pre-history validation
	// and keyed POST .../decide tracker dispatch (replacing Markdown scraping).
	if err := workflow.SetUpdateHandlerWithOptions(
		ctx,
		UpdateWorkItemDecide,
		func(uCtx workflow.Context, req WorkItemDecideUpdate) (WorkItemDecideAck, error) {
			activeUpdates++
			defer func() { activeUpdates-- }()
			if req.IdempotencyKey == state.LastDecideKey {
				return WorkItemDecideAck{
					Accepted:       true,
					IdempotencyKey: req.IdempotencyKey,
					Decision:       state.LastDecision,
					Choice:         req.Choice,
					Revision:       state.Revision,
					Replayed:       true,
				}, nil
			}
			// Advance state synchronously before yielding on RecordTrackerReceipt so
			// concurrent /decide updates cannot pass the validator on the same revision.
			prevRevision := state.Revision
			prevDecideKey := state.LastDecideKey
			prevDecision := state.LastDecision
			state.Revision++
			state.LastDecideKey = req.IdempotencyKey
			state.LastDecision = req.Decision
			if strings.TrimSpace(req.ProposalKey) != "" {
				actCtx := workflow.WithActivityOptions(uCtx, applyAO)
				var receipt author.RecordTrackerReceiptResult
				if err := workflow.ExecuteActivity(actCtx, authorActs.RecordTrackerReceipt, author.RecordTrackerReceiptInput{
					Kind:           "decide",
					ProjectKey:     state.Project,
					LogicalKey:     req.ProposalKey,
					Decision:       req.Decision,
					Choice:         req.Choice,
					Body:           req.Comment,
					IdempotencyKey: req.IdempotencyKey,
				}).Get(uCtx, &receipt); err != nil {
					state.Revision = prevRevision
					state.LastDecideKey = prevDecideKey
					state.LastDecision = prevDecision
					return WorkItemDecideAck{}, err
				}
			}
			if strings.EqualFold(strings.TrimSpace(req.Decision), "stop") || strings.EqualFold(strings.TrimSpace(req.Decision), "cancel") {
				stopped = true
				stopRequestedBy = req.Operator
				stopReason = firstNonEmpty(req.Comment, "operator decision: "+req.Decision)
				notifyWake()
			}
			return WorkItemDecideAck{
				Accepted:       true,
				IdempotencyKey: req.IdempotencyKey,
				Decision:       req.Decision,
				Choice:         req.Choice,
				Revision:       state.Revision,
			}, nil
		},
		workflow.UpdateHandlerOptions{
			Validator: func(_ workflow.Context, req WorkItemDecideUpdate) error {
				if req.IdempotencyKey != "" && req.IdempotencyKey == state.LastDecideKey {
					return author.ValidateOperatorUpdate(author.OperatorUpdateValidationInput{
						Operator:         req.Operator,
						AllowedOperators: state.AllowedOperators,
						ExpectedHeadSHA:  req.ExpectedHeadSHA,
						CurrentHeadSHA:   state.CurrentHeadSHA,
						ExpectedRevision: state.Revision,
						CurrentRevision:  state.Revision,
						IdempotencyKey:   req.IdempotencyKey,
						RequireDecision:  true,
						Decision:         req.Decision,
					})
				}
				return author.ValidateOperatorUpdate(author.OperatorUpdateValidationInput{
					Operator:         req.Operator,
					AllowedOperators: state.AllowedOperators,
					ExpectedHeadSHA:  req.ExpectedHeadSHA,
					CurrentHeadSHA:   state.CurrentHeadSHA,
					ExpectedRevision: req.ExpectedRevision,
					CurrentRevision:  state.Revision,
					IdempotencyKey:   req.IdempotencyKey,
					RequireDecision:  true,
					Decision:         req.Decision,
				})
			},
		},
	); err != nil {
		return WorkItemResult{}, err
	}

	stopCh := workflow.GetSignalChannel(ctx, SignalWorkItemStop)
	deliveryCh := workflow.GetSignalChannel(ctx, SignalWorkItemDeliveryEvent)

	drainStops := func() bool {
		var sig WorkItemStopSignal
		if !stopCh.ReceiveAsync(&sig) {
			return false
		}
		if sig.StopGeneration > state.StopGeneration {
			state.StopGeneration = sig.StopGeneration
		}
		if sig.RequestedBy != "" {
			stopRequestedBy = sig.RequestedBy
		}
		if sig.Reason != "" {
			stopReason = sig.Reason
		}
		stopped = true
		return true
	}

	drainDelivery := func() bool {
		var sig WorkItemDeliverySignal
		if !deliveryCh.ReceiveAsync(&sig) {
			return false
		}
		if sig.PRNumber > 0 && state.PRNumber == 0 {
			state.PRNumber = sig.PRNumber
		}
		deliveryDirty = true
		return true
	}

	stopHandled := false
	handleStop := func() (WorkItemResult, error) {
		stopHandled = true
		if err := DrainHandlersAndSignals(ctx, &activeUpdates, drainStops, drainDelivery); err != nil {
			return WorkItemResult{}, err
		}
		// Three attempts end in seconds, and a short outage would drop the
		// stop. Both activities can run again without harm.
		stopAO := applyAO
		stopAO.ScheduleToCloseTimeout = workItemOutageWindow
		stopAO.RetryPolicy = &temporal.RetryPolicy{
			InitialInterval:    2 * time.Second,
			BackoffCoefficient: 2.0,
			MaximumInterval:    5 * time.Minute,
		}
		applyCtx := workflow.WithActivityOptions(ctx, stopAO)
		var genRec author.RecordStopGenerationResult
		if err := workflow.ExecuteActivity(applyCtx, authorActs.RecordStopGeneration, author.RecordStopGenerationInput{
			WorkItemKey: workItemKey,
			RequestedBy: stopRequestedBy,
			Reason:      stopReason,
		}).Get(ctx, &genRec); err != nil {
			return WorkItemResult{}, err
		}
		if int(genRec.StopGeneration) > state.StopGeneration {
			state.StopGeneration = int(genRec.StopGeneration)
		}

		var comp author.StopCompensationResult
		if err := workflow.ExecuteActivity(applyCtx, authorActs.CompensateStop, author.StopCompensationInput{
			WorkItemKey:    workItemKey,
			IssueID:        state.IssueID,
			IssueKey:       state.IssueKey,
			Repository:     state.Repository,
			Branch:         state.Branch,
			PRNumber:       state.PRNumber,
			PRNodeID:       state.PRNodeID,
			StopGeneration: int64(state.StopGeneration),
			RequestedBy:    stopRequestedBy,
			Reason:         stopReason,
		}).Get(ctx, &comp); err != nil {
			return WorkItemResult{}, err
		}
		return WorkItemResult{
			IssueKey:         state.IssueKey,
			StopGeneration:   state.StopGeneration,
			Revision:         state.Revision,
			TurnSequence:     state.TurnSequence,
			PRNumber:         state.PRNumber,
			HeadSHA:          state.CurrentHeadSHA,
			RequeueCount:     state.RequeueCount,
			Status:           "stopped",
			Reason:           comp.Summary,
			CompensatedCount: comp.CompensatedCount,
		}, nil
	}

	*settleStop = func() (bool, WorkItemResult, error) {
		if stopHandled {
			return false, WorkItemResult{}, nil
		}
		if err := DrainHandlersAndSignals(ctx, &activeUpdates, drainStops, drainDelivery); err != nil || !stopped {
			return false, WorkItemResult{}, nil
		}
		res, err := handleStop()
		return true, res, err
	}

	// waitOrStop waits for d, and reports true at once when a stop arrives.
	waitOrStop := func(d time.Duration) bool {
		tCtx, cancelTimer := workflow.WithCancel(ctx)
		defer cancelTimer()
		timer := workflow.NewTimer(tCtx, d)
		for {
			signalled := false
			for drainStops() {
				signalled = true
			}
			if signalled || (stopFirst && stopped) {
				return true
			}
			if timer.IsReady() {
				return false
			}
			sel := workflow.NewSelector(ctx)
			sel.AddReceive(stopCh, func(workflow.ReceiveChannel, bool) {})
			if stopFirst {
				// An update sets stopped and wakes the run.
				sel.AddReceive(wakeCh, func(c workflow.ReceiveChannel, _ bool) {
					var wake struct{}
					c.Receive(ctx, &wake)
				})
			}
			sel.AddFuture(timer, func(workflow.Future) {})
			sel.Select(ctx)
		}
	}

	// retried runs an author-apply activity until it succeeds. Its own three
	// attempts end in seconds, and an outage lasts longer. A stop ends the wait,
	// and runWorkItemV2 settles it.
	retried := func(act, in, out any) error {
		applyCtx := workflow.WithActivityOptions(ctx, applyAO)
		start := workflow.Now(ctx)
		for wait := 30 * time.Second; ; wait = min(2*wait, 5*time.Minute) {
			err := workflow.ExecuteActivity(applyCtx, act, in).Get(ctx, out)
			var app *temporal.ApplicationError
			if err == nil || ctx.Err() != nil || (errors.As(err, &app) && app.NonRetryable()) ||
				workflow.Now(ctx).Sub(start) > workItemOutageWindow || waitOrStop(wait) {
				return err
			}
		}
	}

	checkContinueAsNew := func() (bool, error) {
		if !ShouldContinueAsNew(ctx) && !state.ForceContinueAsNew {
			return false, nil
		}
		if err := DrainHandlersAndSignals(ctx, &activeUpdates, drainStops, drainDelivery); err != nil {
			return false, err
		}
		if stopped {
			return false, nil
		}
		state.ForceContinueAsNew = false
		return true, workflow.NewContinueAsNewError(ctx, WorkItemWorkflow, state)
	}

	// The dispatcher records the meter configuration in the workflow input.
	// ContinueAsNew keeps the original allocation until the item ends.
	metered := workflow.GetVersion(ctx, "work-item-budget", workflow.DefaultVersion, 1) >= 1 && state.BudgetEnabled
	if metered {
		open := state.BudgetRunID == ""
		if open {
			state.BudgetRunID = runID
		}
		budget := author.WorkItemBudget{IssueKey: state.IssueKey, RunID: state.BudgetRunID, FeatureKey: state.FeatureKey}
		budgetAO := workflow.ActivityOptions{
			TaskQueue: AuthorApplyTaskQueue, StartToCloseTimeout: 30 * time.Second,
			ScheduleToCloseTimeout: 3 * time.Minute, WaitForCancellation: true,
			RetryPolicy: &temporal.RetryPolicy{InitialInterval: 2 * time.Second, MaximumInterval: time.Minute},
		}
		// Register cleanup before Allocate. The meter may commit a request
		// even if the worker loses its reply.
		defer func() {
			if workflow.IsContinueAsNewError(retErr) {
				return
			}
			cleanup, cancel := workflow.NewDisconnectedContext(ctx)
			defer cancel()
			budgetAO.ScheduleToCloseTimeout = workItemOutageWindow
			if err := workflow.ExecuteActivity(workflow.WithActivityOptions(cleanup, budgetAO), authorActs.ReclaimWorkItemBudget, budget).Get(cleanup, nil); err != nil {
				// A cleanup outage must not restart an already stopped or merged item.
				workflow.GetLogger(ctx).Error("work item budget reclaim failed", "issue", state.IssueKey, "error", err)
			}
		}()
		if open {
			if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, budgetAO), authorActs.AllocateWorkItemBudget, budget).Get(ctx, nil); err != nil {
				return WorkItemResult{}, err
			}
		}
	}

	// 1. Drain initial signals and check immediate stop.
	for drainStops() {
	}
	if stopped {
		return handleStop()
	}

	// 2. HOME-1741-1 blocker admission gate (never mutates blockers).
	for !state.AwaitingDelivery {
		applyCtx := workflow.WithActivityOptions(ctx, applyAO)
		var adm author.BlockerAdmissionDecision
		if err := workflow.ExecuteActivity(applyCtx, authorActs.CheckBlockerAdmission, author.CheckBlockerAdmissionInput{
			WorkItemKey: workItemKey,
			IssueID:     state.IssueID,
			IssueKey:    state.IssueKey,
			Repository:  state.Repository,
			BaseBranch:  state.BaseRef,
			Blockers:    state.Blockers,
			OpenPulls:   state.OpenPulls,
		}).Get(ctx, &adm); err != nil {
			return WorkItemResult{}, err
		}
		if adm.Admitted {
			break
		}
		for drainStops() {
		}
		if stopped {
			return handleStop()
		}
		if can, err := checkContinueAsNew(); can || err != nil {
			return WorkItemResult{}, err
		}

		wait := defaultWorkItemBlockerPollWait
		if state.BlockerPollSeconds > 0 {
			wait = time.Duration(state.BlockerPollSeconds) * time.Second
		}
		tCtx, cancelTimer := workflow.WithCancel(ctx)
		timer := workflow.NewTimer(tCtx, wait)
		sel := workflow.NewSelector(ctx)
		sel.AddReceive(stopCh, func(c workflow.ReceiveChannel, _ bool) {
			var sig WorkItemStopSignal
			c.Receive(ctx, &sig)
			if sig.StopGeneration > state.StopGeneration {
				state.StopGeneration = sig.StopGeneration
			}
			stopRequestedBy = sig.RequestedBy
			stopReason = sig.Reason
			stopped = true
		})
		sel.AddReceive(deliveryCh, func(c workflow.ReceiveChannel, _ bool) {
			var sig WorkItemDeliverySignal
			c.Receive(ctx, &sig)
		})
		sel.AddReceive(wakeCh, func(c workflow.ReceiveChannel, _ bool) {
			var wake struct{}
			c.Receive(ctx, &wake)
		})
		sel.AddFuture(timer, func(workflow.Future) {})
		sel.Select(ctx)
		cancelTimer()
		if stopped {
			return handleStop()
		}
	}

	prePushRoundsTotal := 0
	ended := func(status, reason string) WorkItemResult {
		return WorkItemResult{
			IssueKey:       state.IssueKey,
			StopGeneration: state.StopGeneration,
			Revision:       state.Revision,
			TurnSequence:   state.TurnSequence,
			PrePushRounds:  prePushRoundsTotal,
			PRNumber:       state.PRNumber,
			HeadSHA:        state.CurrentHeadSHA,
			RequeueCount:   state.RequeueCount,
			Status:         status,
			Reason:         reason,
		}
	}

	// toPerson ends the run when a person has the item.
	toPerson := func(key, title, body, reason string) (WorkItemResult, error) {
		if state.Project != "" {
			if err := retried(authorActs.RecordTrackerReceipt, author.RecordTrackerReceiptInput{
				Kind:       "human_gate",
				ProjectKey: state.Project,
				LogicalKey: key,
				Title:      title,
				Body:       body,
			}, nil); err != nil {
				return WorkItemResult{}, err
			}
		}
		return ended("needs_human", reason), nil
	}
	personPushed := func() (WorkItemResult, error) {
		const reason = "the branch has a commit of a person"
		return toPerson(
			fmt.Sprintf("person-commit-%s-pr%d-%s", state.IssueKey, state.PRNumber, shortHash(state.CurrentHeadSHA)),
			fmt.Sprintf("PR #%d for %s needs a change, and a person pushed to it", state.PRNumber, state.IssueKey),
			"An author round would push over the commit, so the run ends here. Make the change on the branch, and queue the PR.",
			reason,
		)
	}

	// backToPR goes back to the PR after a failed round. The same fact about its
	// head starts the next round, up to the cap. Without a PR the run fails, and
	// the dispatcher starts the item again.
	backToPR := func() bool {
		if state.PRNumber == 0 {
			return false
		}
		state.AwaitingDelivery = true
		waitOrStop(workItemRoundBackoff)
		return true
	}

	// 3. Main loop (merge-queue delivery of the PR -> implementation -> hot pre-push review -> guarded publish).
rounds:
	for {
		// 3a. Post-push delivery and HOME-1513-1 merge-queue recovery loop
		// (../specs/work_item_delivery).
		for state.AwaitingDelivery {
			for drainStops() {
			}
			if stopped {
				return handleStop()
			}
			if can, err := checkContinueAsNew(); can || err != nil {
				return WorkItemResult{}, err
			}

			var del author.CheckDeliveryStatusResult
			if err := retried(authorActs.CheckDeliveryStatus, author.CheckDeliveryStatusInput{
				WorkItemKey:      workItemKey,
				Repository:       state.Repository,
				BaseBranch:       state.BaseRef,
				PRNumber:         state.PRNumber,
				ExpectedHeadSHA:  state.PRHeadSHA,
				RequeueCount:     state.RequeueCount,
				HandledRemovalAt: state.HandledRemovalAt,
				Stopped:          stopped,
			}, &del); err != nil {
				return WorkItemResult{}, err
			}
			if stopFirst {
				for drainStops() {
				}
				if stopped {
					return handleStop()
				}
			}
			if del.PRNodeID != "" && state.PRNodeID == "" {
				state.PRNodeID = del.PRNodeID
			}
			if del.HeadSHA != "" {
				state.CurrentHeadSHA = del.HeadSHA
				if del.HeadSHA != state.PRHeadSHA {
					// The formatter or a person pushed. The removal is of an older head.
					state.PRHeadSHA = del.HeadSHA
					state.RequeueCount = 0
					state.HandledRemovalAt = del.RemovalAt
				}
			}

			if now := del.State + " " + state.PRHeadSHA; now != deliveryState {
				deliveryState, outsideSince = now, workflow.Now(ctx)
			}
			needsEnqueue, needsRound := false, false
			switch del.State {
			case "merged":
				if state.IssueID > 0 {
					// The receipt moves the issue to Done. The dispatcher starts an
					// open issue again, also after a run that failed.
					_ = retried(authorActs.RecordTrackerReceipt, author.RecordTrackerReceiptInput{
						Kind:       "run_receipt",
						ProjectKey: state.Project,
						IssueID:    state.IssueID,
						LogicalKey: fmt.Sprintf("merged-pr-%d-%s", state.PRNumber, shortHash(state.CurrentHeadSHA)),
						Status:     "merged",
						Summary:    fmt.Sprintf("PR #%d merged at %s", state.PRNumber, state.CurrentHeadSHA),
					}, nil)
				}
				if err := DrainHandlersAndSignals(ctx, &activeUpdates, drainStops, drainDelivery); err != nil {
					return WorkItemResult{}, err
				}
				return ended("completed", ""), nil

			case "closed":
				return ended("closed", ""), nil

			case "ready_to_enqueue":
				needsEnqueue = true

			case "removed_from_merge_queue":
				switch del.QueueAction {
				case author.QueueActionStopped:
					stopped = true
					return handleStop()

				case author.QueueActionRequeue:
					backoff := del.WaitDuration
					if backoff <= 0 && del.BackoffSeconds > 0 {
						backoff = time.Duration(del.BackoffSeconds) * time.Second
					}
					if backoff > 0 {
						if waitOrStop(backoff) {
							return handleStop()
						}
					}
					state.RequeueCount++
					state.HandledRemovalAt = del.RemovalAt
					needsEnqueue = true

				case author.QueueActionAlertCapped:
					return toPerson(
						fmt.Sprintf("mq-cap-%s-pr%d-%s", state.IssueKey, state.PRNumber, shortHash(state.CurrentHeadSHA)),
						fmt.Sprintf("Merge queue cap reached for %s (PR #%d)", state.IssueKey, state.PRNumber),
						del.AlertMessage,
						del.AlertMessage,
					)

				case author.QueueActionRebaseRound, author.QueueActionReviewRound:
					needsRound = true
				}

			case "changes_requested":
				needsRound = true
			}

			if needsRound {
				if del.OtherCommits {
					if workflow.GetVersion(ctx, "work-item-person-commit", workflow.DefaultVersion, 1) >= 1 {
						return personPushed()
					}
					// An older run started this round. Without a lease the publish
					// looks for the commit again.
					state.PRHeadSHA = ""
				}
				state.ReviewCap.RecordReviewRound(state.CurrentHeadSHA)
				capped := state.ReviewCap.CapReached
				if capped && del.State == "removed_from_merge_queue" {
					// An older run started these rounds at the cap too.
					capped = workflow.GetVersion(ctx, "work-item-queue-round-cap", workflow.DefaultVersion, 1) >= 1
				}
				if capped {
					return toPerson(
						fmt.Sprintf("review-cap-%s-pr%d-%s", state.IssueKey, state.PRNumber, shortHash(state.CurrentHeadSHA)),
						fmt.Sprintf("Review cap reached for %s (PR #%d)", state.IssueKey, state.PRNumber),
						del.FeedbackSummary,
						"structured review round cap reached",
					)
				}
				state.FeedbackSummary = del.FeedbackSummary
				if del.NeedsRebase {
					state.RebaseRequired = true
					state.BaseSHA = firstNonEmpty(del.BaseSHA, state.BaseSHA)
				}
				state.AwaitingDelivery = false
				deliveryState, outsideSince = "", time.Time{}
				continue
			}

			recheck := false
			if needsEnqueue {
				var enq author.EnqueuePullRequestResult
				if err := retried(authorActs.EnqueuePullRequest, author.EnqueuePullRequestInput{
					WorkItemKey:            workItemKey,
					ExpectedStopGeneration: int64(state.StopGeneration),
					Repository:             state.Repository,
					BaseBranch:             state.BaseRef,
					PRNumber:               state.PRNumber,
					PRNodeID:               state.PRNodeID,
					ExpectedHeadSHA:        state.PRHeadSHA,
					HandledRemovalAt:       state.HandledRemovalAt,
					RequeueAttempt:         state.RequeueCount,
				}, &enq); err != nil {
					return WorkItemResult{}, err
				}
				if enq.StaleGeneration {
					stopped = true
					stopReason = "stale stop_generation observed before enqueue"
					return handleStop()
				}
				recheck = enq.Recheck
			}

			// Wait for next delivery signal, stop signal, or poll interval.
			deliveryDirty = false
			for drainDelivery() {
			}
			if deliveryDirty {
				continue
			}
			pollWait := defaultWorkItemDeliveryPollWait
			if state.DeliveryPollSeconds > 0 {
				pollWait = time.Duration(state.DeliveryPollSeconds) * time.Second
			} else if del.NextPollSeconds > 0 {
				pollWait = time.Duration(del.NextPollSeconds) * time.Second
			} else if workflow.GetVersion(ctx, "work-item-delivery-signals", workflow.DefaultVersion, 1) < 1 {
				pollWait = olderWorkItemDeliveryPollWait
			} else if recheck {
				pollWait = defaultWorkItemDeliveryRecheckWait
			}
			tCtx, cancelTimer := workflow.WithCancel(ctx)
			timer := workflow.NewTimer(tCtx, pollWait)
			sel := workflow.NewSelector(ctx)
			sel.AddReceive(stopCh, func(c workflow.ReceiveChannel, _ bool) {
				var sig WorkItemStopSignal
				c.Receive(ctx, &sig)
				if sig.StopGeneration > state.StopGeneration {
					state.StopGeneration = sig.StopGeneration
				}
				stopRequestedBy = sig.RequestedBy
				stopReason = sig.Reason
				stopped = true
			})
			sel.AddReceive(deliveryCh, func(c workflow.ReceiveChannel, _ bool) {
				var sig WorkItemDeliverySignal
				c.Receive(ctx, &sig)
				if sig.PRNumber > 0 && state.PRNumber == 0 {
					state.PRNumber = sig.PRNumber
				}
			})
			sel.AddReceive(wakeCh, func(c workflow.ReceiveChannel, _ bool) {
				var wake struct{}
				c.Receive(ctx, &wake)
			})
			sel.AddFuture(timer, func(workflow.Future) {})
			sel.Select(ctx)
			cancelTimer()
		}

		for drainStops() {
		}
		if stopped {
			return handleStop()
		}
		if can, err := checkContinueAsNew(); can || err != nil {
			return WorkItemResult{}, err
		}

		// 3b. Bounded implementation + hot pre-push review loop (max 3 rounds).
		var blockingNotes []string
		var lastInspected author.InspectAuthorTurnResult
		lastPatchTurnID := ""
		prePushReviewedHeadSHA := ""

		// publishes reports whether the run publishes the patch that it has, and
		// starts no other turn. The review after the push is the gate, so a patch
		// does not wait for a turn that failed. An older run failed here, or it
		// started an author round without a finding.
		publishes := func() bool {
			return lastPatchTurnID != "" && workflow.GetVersion(ctx, "work-item-publishes-patch", workflow.DefaultVersion, 1) >= 1
		}

		for prePushRound := 0; prePushRound < author.MaxPrePushReviewRounds; prePushRound++ {
			for drainStops() {
			}
			if stopped {
				return handleStop()
			}

			state.TurnSequence++
			authorTurnID := fmt.Sprintf("wi-%s-%s-t%d", state.Project, state.IssueKey, state.TurnSequence)
			if runScopedV1 {
				authorTurnID = WorkItemAuthorTurnID(state.Project, state.IssueKey, runID, state.TurnSequence)
			}

			if metered {
				authorTurnID += budgetTurnSuffix(state)
			}

			// Run author implementation turn on author-runner, racing against stop signals.
			turnCtx, cancelTurn := workflow.WithCancel(ctx)
			doneCh := workflow.NewBufferedChannel(ctx, 1)
			workflow.Go(turnCtx, func(gCtx workflow.Context) {
				commit, err := executeAuthorTurn(gCtx, runnerActs, authorActs, applyAO, state, workItemKey, authorTurnID, blockingNotes)
				doneCh.Send(ctx, authorTurnOutcome{commit: commit, err: err})
			})

			var outcome authorTurnOutcome
			finished := false
			for !finished {
				sel := workflow.NewSelector(ctx)
				sel.AddReceive(doneCh, func(c workflow.ReceiveChannel, _ bool) {
					c.Receive(ctx, &outcome)
					finished = true
				})
				sel.AddReceive(stopCh, func(c workflow.ReceiveChannel, _ bool) {
					var sig WorkItemStopSignal
					c.Receive(ctx, &sig)
					if sig.StopGeneration > state.StopGeneration {
						state.StopGeneration = sig.StopGeneration
					}
					stopRequestedBy = sig.RequestedBy
					stopReason = sig.Reason
					stopped = true
					cancelTurn()
				})
				sel.AddReceive(wakeCh, func(c workflow.ReceiveChannel, _ bool) {
					var wake struct{}
					c.Receive(ctx, &wake)
					if stopped {
						cancelTurn()
					}
				})
				sel.Select(ctx)
			}
			cancelTurn()
			if stopped {
				return handleStop()
			}
			if outcome.err != nil {
				if publishes() {
					break
				}
				if backToPR() {
					continue rounds
				}
				return WorkItemResult{}, outcome.err
			}

			state.LastAuthorTurnID = authorTurnID
			state.PendingSteerNotes = ""
			state.FeedbackSummary = ""
			state.RebaseRequired = false

			// Verify patch.bundle in fresh bare repo and freeze candidate_review_v1 basis.
			var insp author.InspectAuthorTurnResult
			if err := retried(authorActs.InspectAuthorTurn, author.InspectAuthorTurnInput{
				WorkItemKey:   workItemKey,
				TurnID:        authorTurnID,
				Binding:       state.Binding,
				Repository:    state.Repository,
				AuthorApp:     state.AuthorApp,
				BaseRef:       state.BaseRef,
				BaseSHA:       state.BaseSHA,
				Branch:        state.Branch,
				ExpectedTitle: state.ExpectedTitle,
				IssueKey:      state.IssueKey,
				ExistingPRNum: state.PRNumber,
				ReviewerModel: state.ReviewerModel,
			}, &insp); err != nil {
				return WorkItemResult{}, err
			}

			if insp.SessionArchived {
				state.LastSessionTurnID = authorTurnID
				state.LastSessionID = insp.SessionID
				state.LastSessionBlobKey = insp.SessionBlobKey
			}

			// Explicit empty-patch / failed-manifest handling (replaces HOME-1524-1 blind idle retry).
			if insp.ArtifactOutcome != author.TurnOutcomeChanges {
				if publishes() {
					state.LastAuthorTurnID = lastPatchTurnID
					break
				}
				if state.IssueID > 0 {
					_ = workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, applyAO), authorActs.RecordTrackerReceipt, author.RecordTrackerReceiptInput{
						Kind:       "run_receipt",
						IssueID:    state.IssueID,
						LogicalKey: authorTurnID + "-" + insp.ArtifactOutcome,
						TurnID:     authorTurnID,
						Status:     insp.ArtifactOutcome,
						Summary:    insp.FailureReason,
					}).Get(ctx, nil)
				}
				if state.PRNumber > 0 {
					return toPerson(
						"no-patch-"+authorTurnID,
						fmt.Sprintf("Author round for %s made no patch (PR #%d)", state.IssueKey, state.PRNumber),
						fmt.Sprintf("PR #%d needs a change, and the author turn ended as %s: %s", state.PRNumber, insp.ArtifactOutcome, insp.FailureReason),
						insp.FailureReason,
					)
				}
				return ended(insp.ArtifactOutcome, insp.FailureReason), nil
			}

			state.CurrentHeadSHA = insp.HeadSHA
			state.CurrentTreeSHA = insp.TreeSHA
			lastInspected = insp
			lastPatchTurnID = authorTurnID

			if state.SkipPrePushReview {
				break
			}

			// Run pr-checks for the patch before a reviewer reads it (RFC 5). A failure
			// goes to the author without a review, as a finding does. No result is no
			// reason to wait: pr-checks on GitHub is the gate.
			if workflow.GetVersion(ctx, "work-item-pre-push-ci", workflow.DefaultVersion, 1) >= 1 {
				outsideSince = workflow.Now(ctx)
				ciCtx, cancelCI := workflow.WithCancel(ctx)
				future := workflow.ExecuteActivity(workflow.WithActivityOptions(ciCtx, workflow.ActivityOptions{
					TaskQueue:              AuthorApplyTaskQueue,
					ScheduleToCloseTimeout: prePushCIWindow,
					StartToCloseTimeout:    prePushCIRun,
					HeartbeatTimeout:       2 * time.Minute,
					RetryPolicy: &temporal.RetryPolicy{
						InitialInterval:    30 * time.Second,
						BackoffCoefficient: 2.0,
						MaximumInterval:    2 * time.Minute,
					},
				}), authorActs.RunCandidateCI, author.RunCandidateCIInput{
					WorkItemKey:  workItemKey,
					AuthorTurnID: authorTurnID,
					Repository:   state.Repository,
					BaseSHA:      insp.BaseSHA,
					HeadSHA:      insp.HeadSHA,
					TreeSHA:      insp.TreeSHA,
				})
				for !stopped && !future.IsReady() {
					sel := workflow.NewSelector(ctx)
					sel.AddFuture(future, func(workflow.Future) {})
					sel.AddReceive(stopCh, func(workflow.ReceiveChannel, bool) {})
					sel.AddReceive(wakeCh, func(c workflow.ReceiveChannel, _ bool) {
						var wake struct{}
						c.Receive(ctx, &wake)
					})
					sel.Select(ctx)
					for drainStops() {
					}
				}
				cancelCI()
				outsideSince = time.Time{}
				if stopped {
					return handleStop()
				}
				var ci author.RunCandidateCIResult
				if err := future.Get(ctx, &ci); err != nil {
					workflow.GetLogger(ctx).Warn("no pr-checks result before the push", "turn_id", authorTurnID, "error", err)
				}
				if ci.Outcome == author.CandidateCIFailed {
					blockingNotes = ci.Notes
					continue
				}
			}

			// Run hot pre-push review through shared AcquireReviewSlot on reviewer-runner.
			prePushRoundsTotal++
			reviewTurnID := fmt.Sprintf("prepush-%s-%s-t%d-r%d", state.Project, state.IssueKey, state.TurnSequence, prePushRound+1)
			if runScopedV1 {
				reviewTurnID = WorkItemPrePushTurnID(state.Project, state.IssueKey, runID, state.TurnSequence, prePushRound+1)
			}

			if metered {
				reviewTurnID += budgetTurnSuffix(state)
			}

			// The staging of the review reads the discussion of the PR, so it has the
			// basis_hash of the prompt. A result of an older worker has none.
			basisHash := insp.BasisHash
			revCtx, cancelRev := workflow.WithCancel(ctx)
			revDone := workflow.NewBufferedChannel(ctx, 1)
			workflow.Go(revCtx, func(gCtx workflow.Context) {
				commit, err := executePrePushReviewTurn(gCtx, runnerActs, authorActs, applyAO, state, workItemKey, authorTurnID, reviewTurnID, insp, &basisHash)
				revDone.Send(ctx, authorTurnOutcome{commit: commit, err: err})
			})

			var revOutcome authorTurnOutcome
			revFinished := false
			for !revFinished {
				sel := workflow.NewSelector(ctx)
				sel.AddReceive(revDone, func(c workflow.ReceiveChannel, _ bool) {
					c.Receive(ctx, &revOutcome)
					revFinished = true
				})
				sel.AddReceive(stopCh, func(c workflow.ReceiveChannel, _ bool) {
					var sig WorkItemStopSignal
					c.Receive(ctx, &sig)
					if sig.StopGeneration > state.StopGeneration {
						state.StopGeneration = sig.StopGeneration
					}
					stopRequestedBy = sig.RequestedBy
					stopReason = sig.Reason
					stopped = true
					cancelRev()
				})
				sel.AddReceive(wakeCh, func(c workflow.ReceiveChannel, _ bool) {
					var wake struct{}
					c.Receive(ctx, &wake)
					if stopped {
						cancelRev()
					}
				})
				sel.Select(ctx)
			}
			cancelRev()
			if stopped {
				return handleStop()
			}
			if revOutcome.err != nil {
				if publishes() {
					break
				}
				if backToPR() {
					continue rounds
				}
				return WorkItemResult{}, revOutcome.err
			}

			var evalRes author.EvaluatePrePushReviewResult
			if err := retried(authorActs.EvaluatePrePushReview, author.EvaluatePrePushReviewInput{
				WorkItemKey:         workItemKey,
				ReviewTurnID:        reviewTurnID,
				Repository:          state.Repository,
				AuthorApp:           state.AuthorApp,
				Branch:              state.Branch,
				BaseSHA:             insp.BaseSHA,
				HeadSHA:             insp.HeadSHA,
				TreeSHA:             insp.TreeSHA,
				BasisHash:           basisHash,
				RulesDigest:         insp.RulesDigest,
				InvariantBaseDigest: insp.InvariantBaseDigest,
				TargetFiles:         insp.TargetFiles,
				ChangedPaths:        insp.ChangedPaths,
				ManifestSHA256:      revOutcome.commit.ManifestSHA256,
				ExistingPRNum:       state.PRNumber,
			}, &evalRes); err != nil {
				return WorkItemResult{}, err
			}

			if evalRes.Passed {
				// Freeze exact reviewed head SHA: rebase between pre-push review and push is forbidden.
				prePushReviewedHeadSHA = insp.HeadSHA
				break
			}
			blockingNotes = evalRes.BlockingFindingNotes
			if len(blockingNotes) == 0 && publishes() {
				break
			}
			if len(blockingNotes) == 0 && !evalRes.CoverageComplete {
				blockingNotes = []string{"Pre-push review coverage was incomplete; confirm all files and retry."}
			}
		}

		for drainStops() {
		}
		if stopped {
			return handleStop()
		}

		// 3c. Publish verified patch.bundle via author-apply (push-guard mTLS + PR create/update).
		var pub author.PublishVerifiedBundleResult
		if err := retried(authorActs.PublishVerifiedBundle, author.PublishVerifiedBundleInput{
			WorkItemKey:            workItemKey,
			IssueKey:               state.IssueKey,
			AuthorTurnID:           state.LastAuthorTurnID,
			ExpectedStopGeneration: int64(state.StopGeneration),
			Repository:             state.Repository,
			BaseRef:                state.BaseRef,
			BaseSHA:                lastInspected.BaseSHA,
			HeadSHA:                lastInspected.HeadSHA,
			TreeSHA:                lastInspected.TreeSHA,
			Branch:                 state.Branch,
			PrePushReviewedHeadSHA: prePushReviewedHeadSHA,
			NoRebaseAfterReview:    prePushReviewedHeadSHA != "",
			ExpectedRemoteTipSHA:   state.PRHeadSHA,
			AllowForceWithLease:    state.PRHeadSHA != "",
			FrozenTitle:            lastInspected.FrozenTitle,
			FrozenBodyKey:          lastInspected.FrozenBodyKey,
			ExistingPRNumber:       state.PRNumber,
		}, &pub); err != nil {
			return WorkItemResult{}, err
		}
		if pub.StaleGeneration {
			stopped = true
			if stopReason == "" {
				stopReason = "stale stop_generation observed before publish"
			}
			return handleStop()
		}
		state.PRNumber = cmp.Or(pub.PRNumber, state.PRNumber)
		if pub.Refused || pub.Held {
			// An older run did not read these two, and went on to the PR.
			if workflow.GetVersion(ctx, "work-item-unpublished-patch", workflow.DefaultVersion, 1) < 1 {
				pub.Recheck, pub.Refused = true, false
			}
		}
		if pub.Refused {
			return toPerson(
				fmt.Sprintf("push-refused-%s-%s", state.IssueKey, shortHash(state.CurrentHeadSHA)),
				fmt.Sprintf("factory-push-guard refused the patch for %s", state.IssueKey),
				fmt.Sprintf("Turn %s has the patch. The guard gives no reason. It refuses a file of more than 1 MiB and protected content.", state.LastAuthorTurnID),
				"factory-push-guard refused the patch",
			)
		}
		if pub.Recheck {
			state.AwaitingDelivery = true
			continue
		}
		state.PRNodeID = pub.PRNodeID
		state.PRHeadSHA = pub.HeadSHA
		state.CurrentHeadSHA = pub.HeadSHA
		state.CurrentTreeSHA = pub.TreeSHA
		if pub.Held {
			return personPushed()
		}
		state.RequeueCount = 0
		state.HandledRemovalAt = workflow.Now(ctx) // the push gave the PR a new head
		state.AwaitingDelivery = true
	}
}

func executeAuthorTurn(
	ctx workflow.Context,
	runnerActs *activities.RunnerActivities,
	authorActs *author.AuthorApplyActivities,
	applyAO workflow.ActivityOptions,
	state WorkItemInput,
	workItemKey string,
	turnID string,
	blockingNotes []string,
) (activities.AwaitTurnCommitResult, error) {
	model := state.AuthorModel
	maxTurnSec := state.MaxTurnSeconds
	if maxTurnSec <= 0 {
		maxTurnSec = int(defaultWorkItemMaxTurnDuration / time.Second)
	}
	pool := firstNonEmpty(state.AuthorPool, "coder-v2")
	return executeActorTurn(ctx, runnerActs, activities.ReserveGrantInput{
		TurnID:         turnID,
		WorkflowID:     workItemKey,
		TurnSeq:        state.TurnSequence,
		Generation:     state.TurnSequence,
		Atespace:       firstNonEmpty(state.AuthorAtespace, defaultAuthorAtespace),
		ActorTemplate:  firstNonEmpty(state.AuthorTemplate, "coder-v2-r13"),
		Pool:           pool,
		PoolName:       pool,
		Role:           "coder",
		ModelAllowlist: modelAllowlist(model),
		Assignment: &activities.TurnAssignment{
			CLI:                firstNonEmpty(state.AuthorCLI, "codex"),
			Model:              model,
			BaseSHA:            state.BaseSHA,
			SessionID:          state.LastSessionID,
			Resume:             state.LastSessionTurnID != "" && state.LastSessionID != "",
			MaxLifetimeSeconds: maxTurnSec,
		},
	}, func() error {
		applyCtx := workflow.WithActivityOptions(ctx, applyAO)
		return workflow.ExecuteActivity(applyCtx, authorActs.StageAuthorInputs, author.StageAuthorInputsInput{
			WorkItemKey:          workItemKey,
			TurnID:               turnID,
			IssueID:              state.IssueID,
			IssueKey:             state.IssueKey,
			FeatureKey:           state.FeatureKey,
			Repository:           state.Repository,
			BaseRef:              state.BaseRef,
			BaseSHA:              state.BaseSHA,
			Branch:               state.Branch,
			PRNumber:             state.PRNumber,
			PriorAuthorTurnID:    state.LastAuthorTurnID,
			PriorSessionTurnID:   state.LastSessionTurnID,
			PriorSessionBlobKey:  state.LastSessionBlobKey,
			FeedbackSummary:      state.FeedbackSummary,
			SteerInstructions:    state.PendingSteerNotes,
			BlockingFindingNotes: blockingNotes,
			RebaseRequired:       state.RebaseRequired,
		}).Get(ctx, nil)
	})
}

func modelAllowlist(model string) []string {
	if model == "" {
		return nil
	}
	return []string{model}
}

// executeActorTurn runs one actor for one turn: it reserves the grant, stages
// the inputs, starts the actor and waits for its commit. It always revokes the
// grant and deletes the actor, also after a cancel of ctx.
func executeActorTurn(
	ctx workflow.Context,
	runnerActs *activities.RunnerActivities,
	grant activities.ReserveGrantInput,
	stage func() error,
) (activities.AwaitTurnCommitResult, error) {
	return runActorTurn(ctx, runnerActs, grant, stage, nil)
}

// runActorTurn is executeActorTurn with keep, which can be nil. It gets an actor
// that committed its turn and stays for a later request. The caller then owns
// the actor and its grant.
func runActorTurn(
	ctx workflow.Context,
	runnerActs *activities.RunnerActivities,
	grant activities.ReserveGrantInput,
	stage func() error,
	keep func(activities.CreateActorResult),
) (res activities.AwaitTurnCommitResult, retErr error) {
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

	turnID, atespace := grant.TurnID, grant.Atespace
	grant.ActorName = activities.DeterministicActorName(turnID, grant.Generation)
	grant.Assignment.MaxLifetimeSeconds = min(grant.Assignment.MaxLifetimeSeconds, 3600)
	maxWait := time.Duration(grant.Assignment.MaxLifetimeSeconds) * time.Second

	var reserved activities.ReserveGrantResult
	if err := workflow.ExecuteActivity(shortCtx, runnerActs.ReserveGrant, grant).Get(ctx, &reserved); err != nil {
		return activities.AwaitTurnCommitResult{}, err
	}

	var actorUID string
	actorCreateAttempted := false
	defer func() {
		if keep != nil && retErr == nil && res.Resident {
			keep(activities.CreateActorResult{ActorName: reserved.ActorName, ActorUID: actorUID})
			return
		}
		cleanupCtx, cancel := workflow.NewDisconnectedContext(ctx)
		defer cancel()
		cleanActCtx := workflow.WithActivityOptions(cleanupCtx, shortAO)
		reason := "completed"
		if ctx.Err() != nil {
			reason = "stopped"
		} else if retErr != nil {
			reason = "failed"
		}
		_ = workflow.ExecuteActivity(cleanActCtx, runnerActs.RevokeGrant, activities.RevokeGrantInput{
			TurnID:  turnID,
			GrantID: reserved.GrantID,
			Reason:  reason,
		}).Get(cleanupCtx, nil)
		if actorCreateAttempted {
			_ = workflow.ExecuteActivity(cleanActCtx, runnerActs.DeleteActor, activities.DeleteActorInput{
				Atespace:  atespace,
				ActorName: reserved.ActorName,
				ActorUID:  actorUID,
			}).Get(cleanupCtx, nil)
		}
	}()

	if err := stage(); err != nil {
		return activities.AwaitTurnCommitResult{}, err
	}

	actorCreateAttempted = true
	var created activities.CreateActorResult
	if err := workflow.ExecuteActivity(shortCtx, runnerActs.CreateActor, activities.CreateActorInput{
		Atespace:      atespace,
		ActorTemplate: grant.ActorTemplate,
		ActorName:     reserved.ActorName,
	}).Get(ctx, &created); err != nil {
		return activities.AwaitTurnCommitResult{}, err
	}
	actorUID = created.ActorUID

	if err := workflow.ExecuteActivity(shortCtx, runnerActs.ActivateGrant, activities.ActivateGrantInput{
		TurnID:    turnID,
		GrantID:   reserved.GrantID,
		Atespace:  atespace,
		ActorName: reserved.ActorName,
		ActorUID:  actorUID,
	}).Get(ctx, nil); err != nil {
		return activities.AwaitTurnCommitResult{}, err
	}

	if err := workflow.ExecuteActivity(shortCtx, runnerActs.CreateActorEgressPolicy, activities.CreateActorEgressPolicyInput{
		Atespace:  atespace,
		ActorName: reserved.ActorName,
	}).Get(ctx, nil); err != nil {
		return activities.AwaitTurnCommitResult{}, err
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
	if err := workflow.ExecuteActivity(resumeCtx, runnerActs.ResumeActor, activities.ResumeActorInput{
		Atespace:  atespace,
		ActorName: reserved.ActorName,
	}).Get(ctx, nil); err != nil {
		return activities.AwaitTurnCommitResult{}, err
	}

	await := activities.AwaitTurnCommitInput{
		TurnID:    turnID,
		Atespace:  atespace,
		ActorName: reserved.ActorName,
	}
	if keep != nil {
		await.Request = 1
	}
	commitCtx := workflow.WithActivityOptions(ctx, awaitCommitOptions(maxWait))
	var committed activities.AwaitTurnCommitResult
	if err := workflow.ExecuteActivity(commitCtx, runnerActs.AwaitTurnCommit, await).Get(ctx, &committed); err != nil {
		return activities.AwaitTurnCommitResult{}, err
	}
	return committed, nil
}

func awaitCommitOptions(maxWait time.Duration) workflow.ActivityOptions {
	return workflow.ActivityOptions{
		ScheduleToCloseTimeout: maxWait,
		StartToCloseTimeout:    maxWait,
		HeartbeatTimeout:       30 * time.Second,
		WaitForCancellation:    true,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    2 * time.Second,
			BackoffCoefficient: 1.5,
			MaximumInterval:    10 * time.Second,
		},
	}
}

func executePrePushReviewTurn(
	ctx workflow.Context,
	runnerActs *activities.RunnerActivities,
	authorActs *author.AuthorApplyActivities,
	applyAO workflow.ActivityOptions,
	state WorkItemInput,
	workItemKey string,
	authorTurnID string,
	reviewTurnID string,
	insp author.InspectAuthorTurnResult,
	basisHash *string,
) (res activities.AwaitTurnCommitResult, retErr error) {
	revQueue := firstNonEmpty(state.ReviewerTaskQueue, ReviewerRunnerTaskQueue)
	shortAO := workflow.ActivityOptions{
		TaskQueue:           revQueue,
		StartToCloseTimeout: 30 * time.Second,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    time.Second,
			BackoffCoefficient: 2.0,
			MaximumInterval:    10 * time.Second,
			MaximumAttempts:    3,
		},
	}

	poolKey := firstNonEmpty(state.ReviewerPool, "reviewer-v2-systrap")
	atespace := firstNonEmpty(state.ReviewerAtespace, "factory-r-homelab-review")
	template := firstNonEmpty(state.ReviewerTemplate, "reviewer-v2-systrap-claude-r4")
	cli := firstNonEmpty(state.ReviewerCLI, "claude")
	model := state.ReviewerModel
	maxConc := state.PrePushMaxConcurrency
	if maxConc <= 0 {
		maxConc = defaultReviewMaxConcurrency
	}
	starveSec := state.PrePushStarveSeconds
	if starveSec <= 0 {
		starveSec = defaultReviewStarveSeconds
	}

	admissionID := "adm-" + reviewTurnID
	admitted := false
	defer func() {
		cleanupCtx, cancel := workflow.NewDisconnectedContext(ctx)
		defer cancel()
		cleanActCtx := workflow.WithActivityOptions(cleanupCtx, slotCleanupOptions(shortAO))
		reason := "completed"
		if ctx.Err() != nil {
			reason = "stopped"
		} else if retErr != nil {
			reason = "failed"
		}
		if admitted {
			_ = workflow.ExecuteActivity(cleanActCtx, runnerActs.ReleaseReviewSlot, activities.ReleaseReviewSlotInput{
				AdmissionID: admissionID,
				Reason:      reason,
			}).Get(cleanupCtx, nil)
		} else {
			_ = workflow.ExecuteActivity(cleanActCtx, runnerActs.CancelReviewSlot, activities.CancelReviewSlotInput{
				AdmissionID: admissionID,
				Reason:      reason,
			}).Get(cleanupCtx, nil)
		}
	}()

	// Reserve through the SAME shared transactional admission table as post-push reviews
	// so coders cannot starve human or external PRs (HOME-1728-1).
	admitCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		TaskQueue:              revQueue,
		ScheduleToCloseTimeout: 2 * time.Hour,
		StartToCloseTimeout:    2 * time.Hour,
		HeartbeatTimeout:       30 * time.Second,
		WaitForCancellation:    true,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    2 * time.Second,
			BackoffCoefficient: 1.5,
			MaximumInterval:    15 * time.Second,
		},
	})
	var slot activities.AcquireReviewSlotResult
	if err := workflow.ExecuteActivity(admitCtx, runnerActs.AcquireReviewSlot, activities.AcquireReviewSlotInput{
		AdmissionID:        admissionID,
		PoolKey:            poolKey,
		RepoKey:            state.Repository,
		PRNumber:           state.PRNumber,
		HeadSHA:            insp.HeadSHA,
		Kind:               "pre_push",
		PriorityTier:       state.PrePushPriorityTier,
		StarveAfterSeconds: starveSec,
		MaxConcurrency:     maxConc,
		LeaseSeconds:       int((defaultWorkItemPrePushDuration + reviewLeaseMargin) / time.Second),
		WorkflowID:         workItemKey,
	}).Get(ctx, &slot); err != nil {
		return activities.AwaitTurnCommitResult{}, err
	}
	admitted = true

	shortCtx := workflow.WithActivityOptions(ctx, shortAO)
	actorName := activities.DeterministicActorName(reviewTurnID, state.TurnSequence)
	var modelAllowlist []string
	if model != "" {
		modelAllowlist = []string{model}
	}
	var reserved activities.ReserveGrantResult
	if err := workflow.ExecuteActivity(shortCtx, runnerActs.ReserveGrant, activities.ReserveGrantInput{
		TurnID:         reviewTurnID,
		WorkflowID:     workItemKey,
		TurnSeq:        state.TurnSequence,
		Generation:     state.TurnSequence,
		Atespace:       atespace,
		ActorTemplate:  template,
		ActorName:      actorName,
		Pool:           poolKey,
		PoolName:       poolKey,
		Role:           "reviewer",
		ModelAllowlist: modelAllowlist,
		Assignment: &activities.TurnAssignment{
			CLI:                cli,
			Model:              model,
			TargetFiles:        insp.TargetFiles,
			MaxLifetimeSeconds: int(defaultWorkItemPrePushDuration / time.Second),
		},
	}).Get(ctx, &reserved); err != nil {
		return activities.AwaitTurnCommitResult{}, err
	}

	var actorUID string
	actorCreateAttempted := false
	defer func() {
		cleanupCtx, cancel := workflow.NewDisconnectedContext(ctx)
		defer cancel()
		cleanActCtx := workflow.WithActivityOptions(cleanupCtx, shortAO)
		reason := "completed"
		if ctx.Err() != nil {
			reason = "stopped"
		} else if retErr != nil {
			reason = "failed"
		}
		_ = workflow.ExecuteActivity(cleanActCtx, runnerActs.RevokeGrant, activities.RevokeGrantInput{
			TurnID:  reviewTurnID,
			GrantID: reserved.GrantID,
			Reason:  reason,
		}).Get(cleanupCtx, nil)
		if actorCreateAttempted {
			_ = workflow.ExecuteActivity(cleanActCtx, runnerActs.DeleteActor, activities.DeleteActorInput{
				Atespace:  atespace,
				ActorName: reserved.ActorName,
				ActorUID:  actorUID,
			}).Get(cleanupCtx, nil)
		}
	}()

	applyCtx := workflow.WithActivityOptions(ctx, applyAO)
	var staged author.StagePrePushReviewInputsResult
	if err := workflow.ExecuteActivity(applyCtx, authorActs.StagePrePushReviewInputs, author.StagePrePushReviewInputsInput{
		WorkItemKey:         workItemKey,
		AuthorTurnID:        authorTurnID,
		ReviewTurnID:        reviewTurnID,
		Repository:          state.Repository,
		BaseRef:             state.BaseRef,
		BaseSHA:             insp.BaseSHA,
		HeadSHA:             insp.HeadSHA,
		FrozenTitle:         insp.FrozenTitle,
		FrozenBodyKey:       insp.FrozenBodyKey,
		RulesDigest:         insp.RulesDigest,
		InvariantBaseDigest: insp.InvariantBaseDigest,
		TargetFiles:         insp.TargetFiles,
		ExistingPRNum:       state.PRNumber,
		Binding:             state.Binding,
		ReviewerModel:       state.ReviewerModel,
	}).Get(ctx, &staged); err != nil {
		return activities.AwaitTurnCommitResult{}, err
	}
	*basisHash = firstNonEmpty(staged.BasisHash, *basisHash)

	actorCreateAttempted = true
	var created activities.CreateActorResult
	if err := workflow.ExecuteActivity(shortCtx, runnerActs.CreateActor, activities.CreateActorInput{
		Atespace:      atespace,
		ActorTemplate: template,
		ActorName:     reserved.ActorName,
	}).Get(ctx, &created); err != nil {
		return activities.AwaitTurnCommitResult{}, err
	}
	actorUID = created.ActorUID

	if err := workflow.ExecuteActivity(shortCtx, runnerActs.ActivateGrant, activities.ActivateGrantInput{
		TurnID:    reviewTurnID,
		GrantID:   reserved.GrantID,
		Atespace:  atespace,
		ActorName: reserved.ActorName,
		ActorUID:  actorUID,
	}).Get(ctx, nil); err != nil {
		return activities.AwaitTurnCommitResult{}, err
	}

	if err := workflow.ExecuteActivity(shortCtx, runnerActs.CreateActorEgressPolicy, activities.CreateActorEgressPolicyInput{
		Atespace:  atespace,
		ActorName: reserved.ActorName,
	}).Get(ctx, nil); err != nil {
		return activities.AwaitTurnCommitResult{}, err
	}

	resumeCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		TaskQueue:              revQueue,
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
		return activities.AwaitTurnCommitResult{}, err
	}

	commitCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		TaskQueue:              revQueue,
		ScheduleToCloseTimeout: defaultWorkItemPrePushDuration,
		StartToCloseTimeout:    defaultWorkItemPrePushDuration,
		HeartbeatTimeout:       30 * time.Second,
		WaitForCancellation:    true,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    2 * time.Second,
			BackoffCoefficient: 1.5,
			MaximumInterval:    10 * time.Second,
		},
	})
	var committed activities.AwaitTurnCommitResult
	if err := workflow.ExecuteActivity(commitCtx, runnerActs.AwaitTurnCommit, activities.AwaitTurnCommitInput{
		TurnID:    reviewTurnID,
		Atespace:  atespace,
		ActorName: reserved.ActorName,
	}).Get(ctx, &committed); err != nil {
		return activities.AwaitTurnCommitResult{}, err
	}
	return committed, nil
}

func shortHash(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 12 {
		return s[:12]
	}
	return s
}
