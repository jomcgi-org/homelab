// invariant: HOME-193-1

package workflows

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

const (
	// ReviewApplyTaskQueue is the dedicated privileged task queue for review-apply.
	ReviewApplyTaskQueue = "review-apply"

	// DefaultPRReviewIdleTimeout bounds how long an idle PRReviewWorkflow waits
	// for another PR signal before completing cleanly.
	DefaultPRReviewIdleTimeout = 24 * time.Hour

	defaultReviewMaxTurnDuration = 15 * time.Minute
	defaultReviewLeaseSeconds    = 900
	defaultReviewStarveSeconds   = 600

	// defaultReviewMaxConcurrency is the room of the pool reviewer-v2: one
	// worker with one active child. A review above it finds no worker and fails
	// after SystrapPlacementWindow, and a review in the queue waits.
	defaultReviewMaxConcurrency = 1
)

// PRHeadSignal carries a compact head SHA or PR lifecycle update from
// factory-github-receiver. New fields are omitempty for Slice 1 compatibility.
type PRHeadSignal struct {
	HeadSHA        string `json:"head_sha"`
	DeliveryID     string `json:"delivery_id"`
	EventKind      string `json:"event_kind,omitempty"`
	Action         string `json:"action,omitempty"`
	MergeGroupHead string `json:"merge_group_head,omitempty"`
	Closed         bool   `json:"closed,omitempty"`
	Draft          bool   `json:"draft,omitempty"`
}

// PRReviewInput is the compact state carried across PRReviewWorkflow runs.
// All Slice 2 fields are omitempty for Slice 1 golden-history compatibility.
type PRReviewInput struct {
	Owner                string   `json:"owner"`
	Repo                 string   `json:"repo"`
	PRNumber             int      `json:"pr_number"`
	HeadSHA              string   `json:"head_sha"`
	ReviewRounds         int      `json:"review_rounds"`
	Closed               bool     `json:"closed,omitempty"`
	ShadowMode           bool     `json:"shadow_mode,omitempty"`
	PoolKey              string   `json:"pool_key,omitempty"`
	Atespace             string   `json:"atespace,omitempty"`
	ActorTemplate        string   `json:"actor_template,omitempty"`
	MaxConcurrency       int      `json:"max_concurrency,omitempty"`
	StarveAfterSeconds   int      `json:"starve_after_seconds,omitempty"`
	ReviewerModel        string   `json:"reviewer_model,omitempty"`
	ReviewerCLI          string   `json:"reviewer_cli,omitempty"`
	LastReviewedHeadSHA  string   `json:"last_reviewed_head_sha,omitempty"`
	LastVerdict          string   `json:"last_verdict,omitempty"`
	FirstReviewedHeadSHA string   `json:"first_reviewed_head_sha,omitempty"`
	Binding              string   `json:"binding,omitempty"`
	PoolNamespace        string   `json:"pool_namespace,omitempty"`
	IdleTimeoutSeconds   int      `json:"idle_timeout_seconds,omitempty"`
	MaxTurnSeconds       int      `json:"max_turn_seconds,omitempty"`
	MergeGroupHead       string   `json:"merge_group_head,omitempty"`
	Dirty                bool     `json:"dirty,omitempty"`
	PriorBlockingIDs     []string `json:"prior_blocking_ids,omitempty"`
	ClearedFindingIDs    []string `json:"cleared_finding_ids,omitempty"`
}

// PRReviewResult is the compact terminal receipt of PRReviewWorkflow.
type PRReviewResult struct {
	Owner        string `json:"owner"`
	Repo         string `json:"repo"`
	PRNumber     int    `json:"pr_number"`
	HeadSHA      string `json:"head_sha"`
	ReviewRounds int    `json:"review_rounds"`
	Status       string `json:"status"`
	Verdict      string `json:"verdict,omitempty"`
	ShadowMode   bool   `json:"shadow_mode,omitempty"`
}

// PRReviewWorkflow coordinates head tracking, shared admission, KVM fork review
// turns, FACT-10/FACT-11 verification, and shadow/active publishing for one PR.
// Version-gated so Slice 1 golden histories replay identically.
func PRReviewWorkflow(ctx workflow.Context, in PRReviewInput) (PRReviewResult, error) {
	if workflow.GetVersion(ctx, "pr-review-v2-engine", workflow.DefaultVersion, 1) == workflow.DefaultVersion {
		return runPRReviewLegacy(ctx, in)
	}
	return runPRReviewV2(ctx, in)
}

// runPRReviewLegacy preserves exact Slice 1 determinism for testdata/pr_review_workflow.json.
func runPRReviewLegacy(ctx workflow.Context, in PRReviewInput) (PRReviewResult, error) {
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

type reviewTurnOutcome struct {
	commit         activities.AwaitTurnCommitResult
	superseded     bool
	currentHeadSHA string
	err            error
}

// PRReviewTurnID derives a deterministic turn ID scoped to the workflow run so
// restarting a failed PRReviewWorkflow execution never collides with released
// review_admission or turn_grant rows from an earlier run on the same PR.
func PRReviewTurnID(owner, repo string, prNumber int, runID string, round int) string {
	var b strings.Builder
	for _, r := range strings.ToLower(runID) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			if b.Len() == 8 {
				break
			}
		}
	}
	if b.Len() > 0 {
		return fmt.Sprintf("pr-review-%s-%s-%d-%s-r%d", owner, repo, prNumber, b.String(), round)
	}
	return fmt.Sprintf("pr-review-%s-%s-%d-r%d", owner, repo, prNumber, round)
}

func runPRReviewV2(ctx workflow.Context, in PRReviewInput) (PRReviewResult, error) {
	state := in
	headCh := workflow.GetSignalChannel(ctx, SignalPRHeadUpdated)

	var workflowID, runID string
	if info := workflow.GetInfo(ctx); info != nil {
		workflowID = info.WorkflowExecution.ID
		runID = info.WorkflowExecution.RunID
	}
	runScopedV1 := workflow.GetVersion(ctx, "pr-review-run-scoped-turn-id", workflow.DefaultVersion, 1) >= 1

	dirty := state.Dirty || (state.HeadSHA != "" && state.HeadSHA != state.LastReviewedHeadSHA)
	mergeGroupHead := state.MergeGroupHead

	applySignal := func(sig PRHeadSignal) {
		if sig.Closed || strings.EqualFold(sig.Action, "closed") {
			state.Closed = true
		}
		eventKind := strings.ToLower(strings.TrimSpace(sig.EventKind))
		action := strings.ToLower(strings.TrimSpace(sig.Action))
		if eventKind == "merge_group" && action == "destroyed" {
			mergeGroupHead = ""
			state.MergeGroupHead = ""
		} else if sig.MergeGroupHead != "" {
			mergeGroupHead = sig.MergeGroupHead
			state.MergeGroupHead = sig.MergeGroupHead
			dirty = true
			state.Dirty = true
		}

		// Only authoritative pull_request signals (or manual/initial empty-kind
		// signals, or when no HeadSHA is tracked yet) may advance state.HeadSHA.
		// Out-of-order check_run / check_suite / status / pull_request_review
		// webhooks carrying an older commit SHA must never overwrite state.HeadSHA
		// or cancel a newer-head review turn.
		switch eventKind {
		case "pull_request_review", "check_suite", "check_run", "status":
			if sig.HeadSHA != "" && state.HeadSHA != "" && sig.HeadSHA != state.HeadSHA {
				return
			}
			if sig.HeadSHA != "" && state.HeadSHA == "" {
				state.HeadSHA = sig.HeadSHA
			}
			dirty = true
			state.Dirty = true
		case "issue_comment", "merge_group":
			dirty = true
			state.Dirty = true
		default:
			if sig.HeadSHA != "" && sig.HeadSHA != state.HeadSHA {
				state.HeadSHA = sig.HeadSHA
				dirty = true
				state.Dirty = true
			}
		}
		switch action {
		case "opened", "reopened", "synchronize", "ready_for_review", "labeled", "unlabeled", "edited":
			dirty = true
			state.Dirty = true
		case "reconcile":
			if runScopedV1 && state.LastVerdict == review.VerdictWaitingCI {
				dirty = true
				state.Dirty = true
			}
		}
	}

	drainSignals := func() bool {
		var sig PRHeadSignal
		if !headCh.ReceiveAsync(&sig) {
			return false
		}
		applySignal(sig)
		return true
	}

	var reviewActs *review.ReviewApplyActivities
	var runnerActs *activities.RunnerActivities

	reviewApplyAO := workflow.ActivityOptions{
		TaskQueue:           ReviewApplyTaskQueue,
		StartToCloseTimeout: 3 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    2 * time.Second,
			BackoffCoefficient: 2.0,
			MaximumInterval:    30 * time.Second,
			MaximumAttempts:    3,
		},
	}

	for {
		// 1. Drain any buffered signals before starting or continuing.
		for drainSignals() {
		}
		if state.Closed {
			return PRReviewResult{
				Owner:        state.Owner,
				Repo:         state.Repo,
				PRNumber:     state.PRNumber,
				HeadSHA:      state.HeadSHA,
				ReviewRounds: state.ReviewRounds,
				Status:       "closed",
				Verdict:      state.LastVerdict,
				ShadowMode:   state.ShadowMode,
			}, nil
		}

		// Check ContinueAsNew threshold after draining signals.
		if ShouldContinueAsNew(ctx) {
			if err := DrainHandlersAndSignals(ctx, nil, drainSignals); err != nil {
				return PRReviewResult{}, err
			}
			if state.Closed {
				return PRReviewResult{
					Owner:        state.Owner,
					Repo:         state.Repo,
					PRNumber:     state.PRNumber,
					HeadSHA:      state.HeadSHA,
					ReviewRounds: state.ReviewRounds,
					Status:       "closed",
					Verdict:      state.LastVerdict,
					ShadowMode:   state.ShadowMode,
				}, nil
			}
			return PRReviewResult{}, workflow.NewContinueAsNewError(ctx, PRReviewWorkflow, state)
		}

		if dirty {
			state.ReviewRounds++
			roundNum := state.ReviewRounds
			turnID := fmt.Sprintf("pr-review-%s-%s-%d-r%d", state.Owner, state.Repo, state.PRNumber, roundNum)
			if runScopedV1 {
				turnID = PRReviewTurnID(state.Owner, state.Repo, state.PRNumber, runID, roundNum)
			}

			// 2. Authoritative GitHub reread + policy/gate check + candidate lookup.
			applyCtx := workflow.WithActivityOptions(ctx, reviewApplyAO)
			var prep review.PrepareReviewResult
			if err := workflow.ExecuteActivity(applyCtx, reviewActs.PrepareReview, review.PrepareReviewInput{
				Owner:                state.Owner,
				Repo:                 state.Repo,
				PRNumber:             state.PRNumber,
				ExpectedHeadSHA:      state.HeadSHA,
				TurnID:               turnID,
				ReviewRound:          roundNum,
				ShadowMode:           state.ShadowMode,
				PoolKey:              state.PoolKey,
				Binding:              state.Binding,
				ReviewerRole:         "reviewer",
				ReviewerAtespace:     state.Atespace,
				ReviewerTemplate:     state.ActorTemplate,
				ReviewerModel:        state.ReviewerModel,
				ReviewerCLI:          state.ReviewerCLI,
				LastReviewedHeadSHA:  state.LastReviewedHeadSHA,
				FirstReviewedHeadSHA: state.FirstReviewedHeadSHA,
				MergeGroupHead:       mergeGroupHead,
			}).Get(ctx, &prep); err != nil {
				return PRReviewResult{}, err
			}

			if prep.HeadSHA != "" {
				state.HeadSHA = prep.HeadSHA
			}

			switch prep.Action {
			case review.ActionSkipClosed:
				state.Closed = true
				return PRReviewResult{
					Owner:        state.Owner,
					Repo:         state.Repo,
					PRNumber:     state.PRNumber,
					HeadSHA:      state.HeadSHA,
					ReviewRounds: state.ReviewRounds,
					Status:       "closed",
					Verdict:      state.LastVerdict,
					ShadowMode:   state.ShadowMode,
				}, nil

			case review.ActionSkipDraft:
				dirty = false
				continue

			case review.ActionSuperseded:
				dirty = true
				continue
			}

			activeHeadSHA := state.HeadSHA
			var commitRes activities.AwaitTurnCommitResult

			// 3. Execute KVM fork review turn on reviewer-runner if needed, racing against newer heads.
			if prep.Action == review.ActionReview {
				turnCtx, cancelTurn := workflow.WithCancel(ctx)
				doneCh := workflow.NewBufferedChannel(ctx, 1)

				workflow.Go(turnCtx, func(gCtx workflow.Context) {
					res, turnSup, curHead, err := executeReviewTurn(gCtx, runnerActs, reviewActs, reviewApplyAO, state, workflowID, turnID, roundNum, prep)
					doneCh.Send(ctx, reviewTurnOutcome{commit: res, superseded: turnSup, currentHeadSHA: curHead, err: err})
				})

				var outcome reviewTurnOutcome
				turnFinished := false
				superseded := false

				for !turnFinished {
					sel := workflow.NewSelector(ctx)
					sel.AddReceive(doneCh, func(c workflow.ReceiveChannel, _ bool) {
						c.Receive(ctx, &outcome)
						turnFinished = true
					})
					sel.AddReceive(headCh, func(c workflow.ReceiveChannel, _ bool) {
						var sig PRHeadSignal
						c.Receive(ctx, &sig)
						applySignal(sig)
						// FACT-11 head-race cancellation: immediately cancel active admission/actor
						// when a newer HeadSHA arrives or the PR closes!
						if state.Closed || (state.HeadSHA != "" && state.HeadSHA != activeHeadSHA) {
							superseded = true
							cancelTurn()
						}
					})
					sel.Select(ctx)
				}
				cancelTurn()

				if superseded || outcome.superseded {
					if outcome.currentHeadSHA != "" && outcome.currentHeadSHA != state.HeadSHA {
						state.HeadSHA = outcome.currentHeadSHA
					}
					if state.Closed {
						return PRReviewResult{
							Owner:        state.Owner,
							Repo:         state.Repo,
							PRNumber:     state.PRNumber,
							HeadSHA:      state.HeadSHA,
							ReviewRounds: state.ReviewRounds,
							Status:       "closed",
							Verdict:      state.LastVerdict,
							ShadowMode:   state.ShadowMode,
						}, nil
					}
					dirty = true
					state.Dirty = true
					continue
				}
				if outcome.err != nil {
					return PRReviewResult{}, outcome.err
				}
				commitRes = outcome.commit
			}

			// 4. Verify bundle/coverage (FACT-10), run model-verifier, exact-head proof (FACT-11),
			// and publish (or record shadow diff with zero GitHub writes).
			var pub review.VerifyAndPublishResult
			if err := workflow.ExecuteActivity(applyCtx, reviewActs.VerifyAndPublishReview, review.VerifyAndPublishInput{
				Owner:                state.Owner,
				Repo:                 state.Repo,
				PRNumber:             state.PRNumber,
				ExpectedHeadSHA:      activeHeadSHA,
				TurnID:               turnID,
				ReviewRound:          roundNum,
				ShadowMode:           state.ShadowMode,
				Binding:              state.Binding,
				PoolKey:              firstNonEmpty(state.PoolKey, prep.ReviewerPool),
				BasisHash:            prep.BasisHash,
				RulesDigest:          prep.RulesDigest,
				InvariantBaseDigest:  prep.InvariantBaseDigest,
				CandidateReused:      prep.Action == review.ActionReuse,
				ReusedCandidateID:    prep.ReusedCandidateID,
				AuthorApproved:       prep.Action == review.ActionAuthorApproved,
				AuthorApprovedReason: prep.AuthorApprovedReason,
				ManifestKey:          commitRes.ManifestKey,
				ManifestSHA256:       commitRes.ManifestSHA256,
				TurnOutcome:          commitRes.Outcome,
				ReviewerModel:        firstNonEmpty(state.ReviewerModel, prep.ReviewerModel),
				ReviewerRole:         "reviewer",
				LastReviewedHeadSHA:  state.LastReviewedHeadSHA,
				FirstReviewedHeadSHA: state.FirstReviewedHeadSHA,
				MergeGroupHead:       mergeGroupHead,
				TargetFiles:          prep.TargetFiles,
				PriorBlockingIDs:     state.PriorBlockingIDs,
				ClearedFindingIDs:    state.ClearedFindingIDs,
			}).Get(ctx, &pub); err != nil {
				return PRReviewResult{}, err
			}

			if pub.Superseded {
				if pub.CurrentHeadSHA != "" && pub.CurrentHeadSHA != state.HeadSHA {
					state.HeadSHA = pub.CurrentHeadSHA
				}
				dirty = true
				state.Dirty = true
				continue
			}

			if state.LastReviewedHeadSHA != "" && state.LastReviewedHeadSHA != pub.HeadSHA {
				curSet := make(map[string]bool, len(pub.BlockingIDs))
				for _, id := range pub.BlockingIDs {
					curSet[id] = true
				}
				clearedSet := make(map[string]bool, len(state.ClearedFindingIDs))
				for _, id := range state.ClearedFindingIDs {
					clearedSet[id] = true
				}
				for _, id := range state.PriorBlockingIDs {
					if !curSet[id] {
						clearedSet[id] = true
					}
				}
				if len(clearedSet) > 0 {
					cleared := make([]string, 0, len(clearedSet))
					for id := range clearedSet {
						cleared = append(cleared, id)
					}
					sort.Strings(cleared)
					state.ClearedFindingIDs = cleared
				}
			}
			state.PriorBlockingIDs = pub.BlockingIDs
			state.LastReviewedHeadSHA = pub.HeadSHA
			if state.FirstReviewedHeadSHA == "" {
				state.FirstReviewedHeadSHA = pub.HeadSHA
			}
			state.LastVerdict = pub.Verdict
			dirty = false
			state.Dirty = false
		}

		// Drain any signals that arrived while VerifyAndPublishReview ran.
		for drainSignals() {
		}
		if state.Closed {
			return PRReviewResult{
				Owner:        state.Owner,
				Repo:         state.Repo,
				PRNumber:     state.PRNumber,
				HeadSHA:      state.HeadSHA,
				ReviewRounds: state.ReviewRounds,
				Status:       "closed",
				Verdict:      state.LastVerdict,
				ShadowMode:   state.ShadowMode,
			}, nil
		}
		if dirty {
			continue
		}

		// Check ContinueAsNew before sleeping idle.
		if ShouldContinueAsNew(ctx) {
			if err := DrainHandlersAndSignals(ctx, nil, drainSignals); err != nil {
				return PRReviewResult{}, err
			}
			if state.Closed {
				return PRReviewResult{
					Owner:        state.Owner,
					Repo:         state.Repo,
					PRNumber:     state.PRNumber,
					HeadSHA:      state.HeadSHA,
					ReviewRounds: state.ReviewRounds,
					Status:       "closed",
					Verdict:      state.LastVerdict,
					ShadowMode:   state.ShadowMode,
				}, nil
			}
			return PRReviewResult{}, workflow.NewContinueAsNewError(ctx, PRReviewWorkflow, state)
		}

		// 5. Wait for next PR signal or idle timeout.
		idleWait := DefaultPRReviewIdleTimeout
		if state.IdleTimeoutSeconds > 0 {
			idleWait = time.Duration(state.IdleTimeoutSeconds) * time.Second
		}
		timerCtx, cancelTimer := workflow.WithCancel(ctx)
		idleTimer := workflow.NewTimer(timerCtx, idleWait)

		timedOut := false
		sel := workflow.NewSelector(ctx)
		sel.AddReceive(headCh, func(c workflow.ReceiveChannel, _ bool) {
			var sig PRHeadSignal
			c.Receive(ctx, &sig)
			applySignal(sig)
		})
		sel.AddFuture(idleTimer, func(workflow.Future) {
			timedOut = true
		})
		sel.Select(ctx)
		cancelTimer()

		if timedOut {
			for drainSignals() {
			}
			if state.Closed {
				return PRReviewResult{
					Owner:        state.Owner,
					Repo:         state.Repo,
					PRNumber:     state.PRNumber,
					HeadSHA:      state.HeadSHA,
					ReviewRounds: state.ReviewRounds,
					Status:       "closed",
					Verdict:      state.LastVerdict,
					ShadowMode:   state.ShadowMode,
				}, nil
			}
			if dirty {
				continue
			}
			return PRReviewResult{
				Owner:        state.Owner,
				Repo:         state.Repo,
				PRNumber:     state.PRNumber,
				HeadSHA:      state.HeadSHA,
				ReviewRounds: state.ReviewRounds,
				Status:       "idle",
				Verdict:      state.LastVerdict,
				ShadowMode:   state.ShadowMode,
			}, nil
		}
	}
}

// executeReviewTurn acquires a shared admission slot on reviewer-runner, runs
// the KVM fork review turn (ReserveGrant -> StageReviewInputs -> CreateActor ->
// ActivateGrant -> CreateActorEgressPolicy -> ResumeActor -> AwaitTurnCommit),
// and guarantees disconnected cleanup of both the actor/grant and the admission
// slot even when ctx is cancelled by a newer HeadSHA (FACT-11).
func executeReviewTurn(
	ctx workflow.Context,
	acts *activities.RunnerActivities,
	reviewActs *review.ReviewApplyActivities,
	reviewApplyAO workflow.ActivityOptions,
	state PRReviewInput,
	workflowID string,
	turnID string,
	roundNum int,
	prep review.PrepareReviewResult,
) (res activities.AwaitTurnCommitResult, turnSuperseded bool, currentHeadSHA string, retErr error) {
	shortAO := workflow.ActivityOptions{
		StartToCloseTimeout: 30 * time.Second,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    time.Second,
			BackoffCoefficient: 2.0,
			MaximumInterval:    10 * time.Second,
			MaximumAttempts:    3,
		},
	}

	poolKey := firstNonEmpty(state.PoolKey, prep.ReviewerPool, "reviewer-v2")
	atespace := firstNonEmpty(state.Atespace, prep.ReviewerAtespace, "factory-r-homelab-review")
	actorTemplate := firstNonEmpty(state.ActorTemplate, prep.ReviewerTemplate, "reviewer-v2-claude-r11")
	reviewerModel := firstNonEmpty(state.ReviewerModel, prep.ReviewerModel)
	cli := firstNonEmpty(state.ReviewerCLI, prep.ReviewerCLI, "codex")
	maxConc := state.MaxConcurrency
	if maxConc <= 0 {
		maxConc = defaultReviewMaxConcurrency
	}
	starveSec := state.StarveAfterSeconds
	if starveSec <= 0 {
		starveSec = defaultReviewStarveSeconds
	}

	admissionID := fmt.Sprintf("adm-%s", turnID)
	admitted := false
	defer func() {
		cleanupCtx, cancel := workflow.NewDisconnectedContext(ctx)
		defer cancel()
		cleanActCtx := workflow.WithActivityOptions(cleanupCtx, shortAO)

		reason := "completed"
		if ctx.Err() != nil || turnSuperseded {
			reason = "superseded"
		} else if retErr != nil {
			reason = "failed"
		}
		if admitted {
			_ = workflow.ExecuteActivity(cleanActCtx, acts.ReleaseReviewSlot, activities.ReleaseReviewSlotInput{
				AdmissionID: admissionID,
				Reason:      reason,
			}).Get(cleanupCtx, nil)
		} else {
			_ = workflow.ExecuteActivity(cleanActCtx, acts.CancelReviewSlot, activities.CancelReviewSlotInput{
				AdmissionID: admissionID,
				Reason:      reason,
			}).Get(cleanupCtx, nil)
		}
	}()

	admitCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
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
	if err := workflow.ExecuteActivity(admitCtx, acts.AcquireReviewSlot, activities.AcquireReviewSlotInput{
		AdmissionID:        admissionID,
		PoolKey:            poolKey,
		RepoKey:            state.Owner + "/" + state.Repo,
		PRNumber:           state.PRNumber,
		HeadSHA:            prep.HeadSHA,
		Kind:               "post_push",
		PriorityTier:       1,
		StarveAfterSeconds: starveSec,
		MaxConcurrency:     maxConc,
		LeaseSeconds:       defaultReviewLeaseSeconds,
		WorkflowID:         workflowID,
	}).Get(ctx, &slot); err != nil {
		return activities.AwaitTurnCommitResult{}, false, "", err
	}
	admitted = true

	shortCtx := workflow.WithActivityOptions(ctx, shortAO)
	actorName := activities.DeterministicActorName(turnID, roundNum)

	var modelAllowlist []string
	if reviewerModel != "" {
		modelAllowlist = []string{reviewerModel}
	}
	maxTurnSec := state.MaxTurnSeconds
	if maxTurnSec <= 0 {
		maxTurnSec = int(defaultReviewMaxTurnDuration / time.Second)
	}
	var reserved activities.ReserveGrantResult
	if err := workflow.ExecuteActivity(shortCtx, acts.ReserveGrant, activities.ReserveGrantInput{
		TurnID:         turnID,
		WorkflowID:     workflowID,
		TurnSeq:        roundNum,
		Generation:     roundNum,
		Atespace:       atespace,
		ActorTemplate:  actorTemplate,
		ActorName:      actorName,
		Pool:           poolKey,
		PoolNamespace:  state.PoolNamespace,
		PoolName:       poolKey,
		Role:           "reviewer",
		ModelAllowlist: modelAllowlist,
		Assignment: &activities.TurnAssignment{
			CLI:                cli,
			Model:              reviewerModel,
			MaxLifetimeSeconds: maxTurnSec,
			TargetFiles:        prep.TargetFiles,
		},
	}).Get(ctx, &reserved); err != nil {
		return activities.AwaitTurnCommitResult{}, false, "", err
	}

	var actorUID string
	actorCreateAttempted := false
	defer func() {
		cleanupCtx, cancel := workflow.NewDisconnectedContext(ctx)
		defer cancel()
		cleanActCtx := workflow.WithActivityOptions(cleanupCtx, shortAO)

		reason := "completed"
		if ctx.Err() != nil || turnSuperseded {
			reason = "superseded"
		} else if retErr != nil {
			reason = "failed"
		}
		_ = workflow.ExecuteActivity(cleanActCtx, acts.RevokeGrant, activities.RevokeGrantInput{
			TurnID:  turnID,
			GrantID: reserved.GrantID,
			Reason:  reason,
		}).Get(cleanupCtx, nil)
		if actorCreateAttempted {
			_ = workflow.ExecuteActivity(cleanActCtx, acts.DeleteActor, activities.DeleteActorInput{
				Atespace:  atespace,
				ActorName: reserved.ActorName,
				ActorUID:  actorUID,
			}).Get(cleanupCtx, nil)
		}
	}()

	// Stage PR-independent prompt.md on review-apply strictly AFTER ReserveGrant
	// creates the turn_grant row and BEFORE CreateActor/ActivateGrant.
	applyCtx := workflow.WithActivityOptions(ctx, reviewApplyAO)
	var staged review.StageReviewInputsResult
	if err := workflow.ExecuteActivity(applyCtx, reviewActs.StageReviewInputs, review.StageReviewInputsInput{
		Owner:           state.Owner,
		Repo:            state.Repo,
		PRNumber:        state.PRNumber,
		ExpectedHeadSHA: prep.HeadSHA,
		TurnID:          turnID,
	}).Get(ctx, &staged); err != nil {
		return activities.AwaitTurnCommitResult{}, false, "", err
	}
	if staged.Superseded {
		return activities.AwaitTurnCommitResult{}, true, staged.HeadSHA, nil
	}

	actorCreateAttempted = true
	var created activities.CreateActorResult
	if err := workflow.ExecuteActivity(shortCtx, acts.CreateActor, activities.CreateActorInput{
		Atespace:      atespace,
		ActorTemplate: actorTemplate,
		ActorName:     reserved.ActorName,
	}).Get(ctx, &created); err != nil {
		return activities.AwaitTurnCommitResult{}, false, "", err
	}
	actorUID = created.ActorUID

	if err := workflow.ExecuteActivity(shortCtx, acts.ActivateGrant, activities.ActivateGrantInput{
		TurnID:    turnID,
		GrantID:   reserved.GrantID,
		Atespace:  atespace,
		ActorName: reserved.ActorName,
		ActorUID:  actorUID,
	}).Get(ctx, nil); err != nil {
		return activities.AwaitTurnCommitResult{}, false, "", err
	}

	if err := workflow.ExecuteActivity(shortCtx, acts.CreateActorEgressPolicy, activities.CreateActorEgressPolicyInput{
		Atespace:  atespace,
		ActorName: reserved.ActorName,
	}).Get(ctx, nil); err != nil {
		return activities.AwaitTurnCommitResult{}, false, "", err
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
	if err := workflow.ExecuteActivity(resumeCtx, acts.ResumeActor, activities.ResumeActorInput{
		Atespace:  atespace,
		ActorName: reserved.ActorName,
	}).Get(ctx, nil); err != nil {
		return activities.AwaitTurnCommitResult{}, false, "", err
	}

	maxWait := defaultReviewMaxTurnDuration
	if state.MaxTurnSeconds > 0 {
		maxWait = time.Duration(state.MaxTurnSeconds) * time.Second
	}
	if maxWait > time.Hour {
		maxWait = time.Hour
	}
	commitCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		ScheduleToCloseTimeout: maxWait,
		StartToCloseTimeout:    maxWait,
		HeartbeatTimeout:       30 * time.Second,
		WaitForCancellation:    true,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    2 * time.Second,
			BackoffCoefficient: 1.5,
			MaximumInterval:    10 * time.Second,
		},
	})
	var committed activities.AwaitTurnCommitResult
	if err := workflow.ExecuteActivity(commitCtx, acts.AwaitTurnCommit, activities.AwaitTurnCommitInput{
		TurnID:    turnID,
		Atespace:  atespace,
		ActorName: reserved.ActorName,
	}).Get(ctx, &committed); err != nil {
		return activities.AwaitTurnCommitResult{}, false, "", err
	}
	return committed, false, "", nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
