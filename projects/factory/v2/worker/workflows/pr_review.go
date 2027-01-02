// invariant: HOME-193-1

package workflows

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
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
	defaultReviewStarveSeconds   = 600

	// All review turns share four slots. A parked reviewer can hold a worker
	// during its grace window without holding a slot.
	defaultReviewMaxConcurrency = 4

	// reviewLeaseMargin is the time that a turn holds its slot besides the time
	// of the model.
	reviewLeaseMargin = 30 * time.Minute

	// maxReviewTries is the number of turns in a row that may give no report for
	// one input. Then the check says so, and a turn follows only from time to
	// time (reviewRetryWait).
	maxReviewTries = 3

	maxKnownHeads = 8

	// QueryReviewStatus returns a PRReviewStatus.
	QueryReviewStatus = "review-status"

	// defaultWorkItemBinding is the binding of each work item that v2 starts.
	defaultWorkItemBinding = "homelab"

	// maxEarlierGroups is the number of merge groups that get the check besides
	// the last one. Each of them costs a read of GitHub at each publish.
	maxEarlierGroups = 4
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
	// UpdatedAt is the updated_at of the PR. Only the reconcile pass has it.
	UpdatedAt time.Time `json:"updated_at,omitzero"`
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

	// Heads are the last heads that the run read or heard of.
	Heads []string `json:"heads,omitempty"`
	// EarlierGroups asked for their check before MergeGroupHead. A request can
	// come late, so one of them can be the present group.
	EarlierGroups []string `json:"earlier_groups,omitempty"`
	// ReadAt is the updated_at of the PR that the last complete round read.
	ReadAt time.Time `json:"read_at,omitzero"`
	// Turn is the last turn with a report. Each round can use it for its input.
	Turn *ReviewTurn `json:"turn,omitempty"`
	// GoalTurn is private to this run and survives continue-as-new. The
	// candidate store only has code reviews.
	GoalTurn *ReviewTurn `json:"goal_turn,omitempty"`
	// RejectedReviewID is a stored review that VerifyAndPublishReview rejected.
	RejectedReviewID string `json:"rejected_review_id,omitempty"`
	// NoReport counts the turns without a report.
	NoReport NoReport `json:"no_report,omitzero"`
	// QuotaRetryAt is when the run looks again for the Claude quota that a turn
	// needs. Zero: no turn waits for it.
	QuotaRetryAt time.Time `json:"quota_retry_at,omitzero"`
	// Reviewer is the actor that stays for the next head (RFC 5).
	Reviewer *ResidentReviewActor `json:"reviewer,omitempty"`
	// Coverage is what the last verified turn read. The next head can build on it.
	Coverage *review.CoverageRef `json:"coverage,omitempty"`
}

// ReviewTurn is a committed turn of the reviewer's model.
type ReviewTurn struct {
	GoalDigest          string `json:"goal_digest,omitempty"`
	TurnID              string `json:"turn_id"`
	HeadSHA             string `json:"head_sha"`
	BasisHash           string `json:"basis_hash,omitempty"`
	RulesDigest         string `json:"rules_digest,omitempty"`
	InvariantBaseDigest string `json:"invariant_base_digest,omitempty"`
	ManifestKey         string `json:"manifest_key,omitempty"`
	ManifestSHA256      string `json:"manifest_sha256,omitempty"`
	Outcome             string `json:"outcome,omitempty"`

	// Resident: the turn ran in resident mode. Coverage is the record that its
	// prompt built on.
	Resident bool                `json:"resident,omitempty"`
	Coverage *review.CoverageRef `json:"coverage,omitempty"`
}

// NoReport is about the turns in a row that gave no report for Input.
type NoReport struct {
	Input   string    `json:"input"`
	Turns   int       `json:"turns"`
	Reason  string    `json:"reason"`
	RetryAt time.Time `json:"retry_at,omitzero"` // zero when the next turn may start
	// Refused: the last turn ended because a call got no Claude quota. It does not
	// count when the run now waits for that quota.
	Refused bool `json:"refused,omitempty"`
}

// input keeps retries of a goal separate from retries of the code review.
func (t ReviewTurn) input() string {
	if t.GoalDigest != "" {
		return t.HeadSHA + ":goal:" + t.GoalDigest
	}
	return t.HeadSHA + ":" + t.BasisHash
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

// PRReviewStatus answers the review-status query. An idle run stays open for a
// day, so the open run alone does not say that the PR has work.
type PRReviewStatus struct {
	PRNumber int `json:"pr_number"`
	// WorkingSince is when the present round was due, with its tries again. It is
	// zero while the PR waits for its checks, a person, quota or the next try of a
	// turn.
	WorkingSince time.Time `json:"working_since,omitzero"`
	LastVerdict  string    `json:"last_verdict,omitempty"`
}

// PRReviewWorkflow coordinates head tracking, shared admission, Systrap review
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
	turn           ReviewTurn
	superseded     bool
	noQuota        bool // the provider took no call when the turn got its slot
	currentHeadSHA string
	noReport       bool // the model started, and no bundle came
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

// roundEnd says what follows a round.
type roundEnd int

const (
	roundDone     roundEnd = iota // the next signal, or the next try of a turn
	roundClosed                   // the end of the run
	roundStale                    // a new round, because the PR or the quota changed
	roundRejected                 // a new round, because the review is no good
)

// waitsForQuota says if a turn must wait until retryAt for quota. A history of an
// older worker can have a retryAt that its run did not follow. The version is
// read only then, so that a run that was open at the rollout also waits.
func waitsForQuota(ctx workflow.Context, retryAt time.Time) bool {
	return !retryAt.IsZero() && workflow.GetVersion(ctx, "pr-review-quota-wait", workflow.DefaultVersion, 1) >= 1
}

// waitsForChecks says if a turn must wait until the required checks pass. The
// version is read only then, as in waitsForQuota.
func waitsForChecks(ctx workflow.Context, pending []string) bool {
	return len(pending) > 0 && workflow.GetVersion(ctx, "pr-review-after-checks", workflow.DefaultVersion, 1) >= 1
}

// workItemBranch matches the branch of a work item: factory/ and its issue key
// in lower case.
var workItemBranch = regexp.MustCompile(`(?i)^factory/(([a-z][a-z0-9]*)-[1-9][0-9]*)$`)

// workItemOf returns the workflow ID of the work item that owns a PR, or "". A
// fork can use the same branch name, so the head must be in the repository
// itself.
func workItemOf(state PRReviewInput, prep review.PrepareReviewResult) string {
	m := workItemBranch.FindStringSubmatch(prep.HeadRef)
	if m == nil || !strings.EqualFold(prep.HeadRepo, state.Owner+"/"+state.Repo) {
		return ""
	}
	return WorkItemWorkflowID(firstNonEmpty(state.Binding, defaultWorkItemBinding), strings.ToUpper(m[2]), strings.ToUpper(m[1]))
}

// wakeWorkItem tells the work item of a PR that the check has a verdict. A lost
// signal costs time only, because the item also reads its PR from time to time.
// The version is read only for a signal, as in waitsForQuota.
func wakeWorkItem(ctx workflow.Context, state PRReviewInput, prep review.PrepareReviewResult, pub review.VerifyAndPublishResult) {
	item := workItemOf(state, prep)
	if item == "" || state.ShadowMode || pub.Verdict == "" ||
		workflow.GetVersion(ctx, "pr-review-wakes-work-item", workflow.DefaultVersion, 1) < 1 {
		return
	}
	// The signal names no PR: the item reads GitHub again, and it can follow
	// another PR of its branch.
	event := WorkItemDeliverySignal{EventKind: "review_verdict", HeadSHA: pub.HeadSHA, Summary: pub.Verdict}
	if err := workflow.SignalExternalWorkflow(ctx, item, "", SignalWorkItemDeliveryEvent, event).Get(ctx, nil); err != nil {
		// Also the answer when the item is done, or when a session made the PR.
		workflow.GetLogger(ctx).Warn("no signal to the work item of the PR", "workItem", item, "error", err)
	}
}

// roundPause is the wait after a number of unfinished rounds in a row.
func roundPause(unfinished int) time.Duration {
	if unfinished == 0 {
		return 0
	}
	return min(time.Minute<<min(unfinished-1, 4), 10*time.Minute)
}

// reviewRetryWait is the wait after a number of turns in a row without a report.
// It stays short when the last turn failed, because then the provider can be
// down.
func reviewRetryWait(turns int, failed bool) time.Duration {
	limit := 24 * time.Hour
	if failed {
		limit = time.Hour
	}
	wait := 5 * time.Minute
	for ; turns > 1 && wait < limit; turns-- {
		wait *= 3
	}
	return min(wait, limit)
}

// noReportReason says in one line why a turn gave no report.
func noReportReason(err error) string {
	reason := "the turn failed"
	var appErr *temporal.ApplicationError
	var timeout *temporal.TimeoutError
	if errors.As(err, &appErr) {
		reason = appErr.Message()
	} else if errors.As(err, &timeout) {
		reason = "the turn took too long"
	}
	reason = strings.Join(strings.Fields(reason), " ")
	return strings.ToValidUTF8(reason[:min(len(reason), 300)], "")
}

func runPRReviewV2(ctx workflow.Context, in PRReviewInput) (_ PRReviewResult, retErr error) {
	state := in
	headCh := workflow.GetSignalChannel(ctx, SignalPRHeadUpdated)
	var workingSince time.Time
	if err := workflow.SetQueryHandler(ctx, QueryReviewStatus, func() (PRReviewStatus, error) {
		return PRReviewStatus{PRNumber: state.PRNumber, WorkingSince: workingSince, LastVerdict: state.LastVerdict}, nil
	}); err != nil {
		return PRReviewResult{}, err
	}

	var workflowID, runID string
	if info := workflow.GetInfo(ctx); info != nil {
		workflowID = info.WorkflowExecution.ID
		runID = info.WorkflowExecution.RunID
	}
	runScopedV1 := workflow.GetVersion(ctx, "pr-review-run-scoped-turn-id", workflow.DefaultVersion, 1) >= 1
	// The history of an older run follows each webhook to its head and reads no
	// updated_at. It has a turn in each round without a stored review, and no
	// pause after a stale round.
	recoveryV1 := workflow.GetVersion(ctx, "pr-review-recovery", workflow.DefaultVersion, 1) >= 1

	// toHead makes headSHA the head of the PR. newHead says that the run did not
	// know it.
	newHead := false
	toHead := func(headSHA string) {
		if headSHA == "" {
			return
		}
		state.HeadSHA = headSHA
		if !slices.Contains(state.Heads, headSHA) {
			newHead = true
			state.Heads = append(state.Heads, headSHA)
			state.Heads = state.Heads[max(0, len(state.Heads)-maxKnownHeads):]
		}
	}

	// A webhook can be late, so only PrepareReview says if the PR is closed.
	state.Dirty = state.Dirty || state.Closed || (state.HeadSHA != "" && state.HeadSHA != state.LastReviewedHeadSHA)
	state.Closed = false
	toHead(state.HeadSHA)

	// applySignal notes what a webhook says. It returns true when a running turn
	// must stop: the PR has a new head, or it was closed.
	applySignal := func(sig PRHeadSignal) bool {
		eventKind := strings.ToLower(strings.TrimSpace(sig.EventKind))
		action := strings.ToLower(strings.TrimSpace(sig.Action))
		head, closed := state.HeadSHA, sig.Closed || action == "closed"
		if closed {
			state.Dirty = true
		}
		if group := sig.MergeGroupHead; group != "" {
			earlier := slices.DeleteFunc(append(state.EarlierGroups, state.MergeGroupHead), func(sha string) bool {
				return sha == "" || sha == group
			})
			state.EarlierGroups = earlier[max(0, len(earlier)-maxEarlierGroups):]
			state.MergeGroupHead = group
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
				return closed
			}
			toHead(sig.HeadSHA)
			state.Dirty = true
		case "issue_comment", "merge_group":
			state.Dirty = true
		default:
			if sig.HeadSHA != "" && sig.HeadSHA != state.HeadSHA {
				state.Dirty = true
				// A webhook with a head that the run knows can be a late one.
				if !recoveryV1 || !slices.Contains(state.Heads, sig.HeadSHA) {
					toHead(sig.HeadSHA)
				}
			}
		}
		switch action {
		case "opened", "reopened", "synchronize", "ready_for_review", "labeled", "unlabeled", "edited":
			state.Dirty = true
		case "reconcile":
			// The end of the required checks does not move updated_at.
			if runScopedV1 && state.LastVerdict == review.VerdictWaitingCI || recoveryV1 && sig.UpdatedAt.After(state.ReadAt) {
				state.Dirty = true
			}
		}
		return closed || state.HeadSHA != head
	}

	drainSignals := func() bool {
		var sig PRHeadSignal
		if !headCh.ReceiveAsync(&sig) {
			return false
		}
		applySignal(sig)
		return true
	}

	// waitForSignal waits for the next signal, for at most d. It returns false when
	// none came.
	waitForSignal := func(d time.Duration) bool {
		timerCtx, cancelTimer := workflow.WithCancel(ctx)
		defer cancelTimer()
		heard := false
		sel := workflow.NewSelector(ctx)
		sel.AddReceive(headCh, func(c workflow.ReceiveChannel, _ bool) {
			var sig PRHeadSignal
			c.Receive(ctx, &sig)
			applySignal(sig)
			heard = true
		})
		sel.AddFuture(workflow.NewTimer(timerCtx, d), func(workflow.Future) {})
		sel.Select(ctx)
		return heard
	}

	result := func(status string) PRReviewResult {
		return PRReviewResult{
			Owner:        state.Owner,
			Repo:         state.Repo,
			PRNumber:     state.PRNumber,
			HeadSHA:      state.HeadSHA,
			ReviewRounds: state.ReviewRounds,
			Status:       status,
			Verdict:      state.LastVerdict,
			ShadowMode:   state.ShadowMode,
		}
	}

	var reviewActs *review.ReviewApplyActivities
	var runnerActs *activities.RunnerActivities

	defer func() {
		if !workflow.IsContinueAsNewError(retErr) {
			reason := "completed"
			if retErr != nil {
				reason = "stopped"
			}
			releaseReviewer(ctx, runnerActs, &state.Reviewer, reason)
		}
	}()

	// noReport notes that a turn gave no report for its input.
	noReport := func(turn ReviewTurn, err error) {
		if input := turn.input(); input != state.NoReport.Input {
			state.NoReport = NoReport{Input: input}
		}
		state.NoReport.Turns++
		failed := turn.Outcome == "failed" || turn.Outcome == "" && !temporal.IsTimeoutError(err)
		state.NoReport.RetryAt = workflow.Now(ctx).Add(reviewRetryWait(state.NoReport.Turns, failed))
		state.NoReport.Refused = review.QuotaRefused(err)
		if turn.GoalDigest != "" {
			state.NoReport.Reason = "the goal turn gave no valid answer"
			state.GoalTurn = nil
			return
		} else {
			state.NoReport.Reason = noReportReason(err)
			state.Turn = nil
		}
		if state.NoReport.Refused {
			return // the session is good
		}
		state.Coverage = nil // the next turn reads each file of the PR
		if r := state.Reviewer; r != nil {
			if r.Failed++; r.Failed >= maxReviewerFailures {
				releaseReviewer(ctx, runnerActs, &state.Reviewer, "failed")
			}
		}
	}

	reviewApplyAO := workflow.ActivityOptions{
		TaskQueue:           ReviewApplyTaskQueue,
		StartToCloseTimeout: 3 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    2 * time.Second,
			BackoffCoefficient: 2.0,
			MaximumInterval:    30 * time.Second,
			MaximumAttempts:    review.PublishAttempts,
		},
	}
	applyCtx := workflow.WithActivityOptions(ctx, reviewApplyAO)

	// closeGate makes a check that passes fail when the PR needs a person now. A
	// turn can take hours, and the merge queue does not wait for its end. The
	// result has no verdict when the check still passes.
	closeGate := func() (review.VerifyAndPublishResult, error) {
		var pub review.VerifyAndPublishResult
		err := workflow.ExecuteActivity(applyCtx, reviewActs.VerifyAndPublishReview, review.VerifyAndPublishInput{
			Owner:           state.Owner,
			Repo:            state.Repo,
			PRNumber:        state.PRNumber,
			ExpectedHeadSHA: state.HeadSHA,
			ShadowMode:      state.ShadowMode,
			MergeGroupHead:  state.MergeGroupHead,
			EarlierGroups:   state.EarlierGroups,
			GateOnly:        true,
		}).Get(ctx, &pub)
		return pub, err
	}

	// runTurn runs the Systrap review turn on reviewer-runner, racing against
	// newer heads. It keeps each kind of turn separately. passes says that the PR has
	// a passing check meanwhile.
	runTurn := func(want ReviewTurn, roundNum int, prep review.PrepareReviewResult, passes bool) (roundEnd, error) {
		turnCtx, cancelTurn := workflow.WithCancel(ctx)
		defer cancelTurn()
		doneCh := workflow.NewBufferedChannel(ctx, 1)
		turnState := state
		workflow.Go(turnCtx, func(gCtx workflow.Context) {
			doneCh.Send(ctx, executeReviewTurn(gCtx, runnerActs, reviewActs, reviewApplyAO, turnState, &state.Reviewer, workflowID, want, roundNum, prep))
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
				// FACT-11 head-race cancellation: immediately cancel active admission/actor
				// when a newer HeadSHA arrives or the PR closes!
				if applySignal(sig) {
					superseded = true
					cancelTurn()
				}
			})
			sel.Select(ctx)
			// The signal can be about a hold. After an error the next signal, which
			// can be the one of the reconcile pass, tries again.
			if passes && !turnFinished && !superseded {
				if pub, err := closeGate(); err == nil {
					passes = pub.Verdict == ""
					wakeWorkItem(ctx, state, prep, pub)
				}
			}
		}

		if outcome.err == nil && !outcome.superseded && !outcome.noQuota {
			if want.GoalDigest != "" {
				state.GoalTurn = &outcome.turn
			} else {
				state.Turn = &outcome.turn
			}
		}
		switch {
		case superseded || outcome.superseded:
			toHead(outcome.currentHeadSHA)
			return roundStale, nil
		case outcome.noQuota:
			return roundStale, nil // the next read of the PR says until when to wait
		case outcome.noReport:
			noReport(outcome.turn, outcome.err)
			return roundRejected, nil
		}
		return roundDone, outcome.err
	}

	// round reads the PR, gets a review of it, and publishes the check. An error
	// is an outage: the PR needs the same round again.
	round := func() (roundEnd, error) {
		state.ReviewRounds++
		state.QuotaRetryAt = time.Time{}
		roundNum := state.ReviewRounds
		turnID := fmt.Sprintf("pr-review-%s-%s-%d-r%d", state.Owner, state.Repo, state.PRNumber, roundNum)
		if runScopedV1 {
			turnID = PRReviewTurnID(state.Owner, state.Repo, state.PRNumber, runID, roundNum)
		}

		turnBasis := ""
		if state.Turn != nil {
			turnBasis = state.Turn.BasisHash
		}

		// 1. Authoritative GitHub reread + policy/gate check + candidate lookup.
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
			MergeGroupHead:       state.MergeGroupHead,
			EarlierGroups:        state.EarlierGroups,
			RejectedReviewID:     state.RejectedReviewID,
			TurnBasisHash:        turnBasis,
			Coverage:             state.Coverage,
		}).Get(ctx, &prep); err != nil {
			return roundDone, err
		}
		toHead(prep.HeadSHA)

		switch prep.Action {
		case review.ActionSkipClosed:
			return roundClosed, nil
		case review.ActionSkipDraft, review.ActionSkipScope:
			state.ReadAt = prep.UpdatedAt
			if recoveryV1 {
				state.LastVerdict = "" // the PR waits for no checks now
			}
			return roundDone, nil
		case review.ActionSuperseded:
			return roundStale, nil
		}

		verify := review.VerifyAndPublishInput{
			Owner:                state.Owner,
			Repo:                 state.Repo,
			PRNumber:             state.PRNumber,
			ExpectedHeadSHA:      state.HeadSHA,
			TurnID:               turnID,
			ReviewRound:          roundNum,
			ShadowMode:           state.ShadowMode,
			Binding:              state.Binding,
			PoolKey:              firstNonEmpty(state.PoolKey, prep.ReviewerPool),
			BasisHash:            prep.BasisHash,
			RulesDigest:          prep.RulesDigest,
			InvariantBaseDigest:  prep.InvariantBaseDigest,
			Split:                prep.Action == review.ActionSplit,
			CandidateReused:      prep.Action == review.ActionReuse,
			ReusedCandidateID:    prep.ReusedCandidateID,
			AuthorApproved:       prep.Action == review.ActionAuthorApproved,
			AuthorApprovedReason: prep.AuthorApprovedReason,
			ReviewerModel:        firstNonEmpty(state.ReviewerModel, prep.ReviewerModel),
			ReviewerCLI:          firstNonEmpty(state.ReviewerCLI, prep.ReviewerCLI),
			ReviewerRole:         "reviewer",
			LastReviewedHeadSHA:  state.LastReviewedHeadSHA,
			FirstReviewedHeadSHA: state.FirstReviewedHeadSHA,
			PriorBlockingIDs:     state.PriorBlockingIDs,
			ClearedFindingIDs:    state.ClearedFindingIDs,
		}

		// 2. A stored review replaces only the code turn. Read the version
		// when a goal first needs a turn, including in a run open at rollout.
		var needed []ReviewTurn
		if prep.Action == review.ActionReview {
			if !residentReview(ctx, prep) {
				prep.Resident = nil
			}
			if state.Reviewer != nil && !state.Reviewer.fits(workflow.Now(ctx), reviewTurnLimit(state), state, prep) {
				releaseReviewer(ctx, runnerActs, &state.Reviewer, "replaced")
			}
			needed = append(needed, ReviewTurn{TurnID: turnID, HeadSHA: prep.HeadSHA, BasisHash: prep.BasisHash})
		}
		checkGoal := !verify.AuthorApproved && prep.GoalDigest != "" &&
			workflow.GetVersion(ctx, "pr-review-goal", workflow.DefaultVersion, 1) >= 1
		if checkGoal {
			needed = append(needed, ReviewTurn{TurnID: turnID + "-goal", HeadSHA: prep.HeadSHA, GoalDigest: prep.GoalDigest})
		}
		for _, want := range needed {
			turn := state.Turn
			if want.GoalDigest != "" {
				turn = state.GoalTurn
				// A resident assignment can include a delta outside the PR.
				// The private actor reads the full PR from its prompt and
				// VerifyGoalTurnBundle checks every changed file.
				if prep.Resident != nil && prep.Resident.SessionID != "" {
					prep.TargetFiles = nil
				}
				prep.Resident = nil
			}
			// Older open runs also need to keep their code turn while a
			// goal retries, or each code turn would reset the goal count.
			hasTurn := (recoveryV1 || checkGoal) && (want.BasisHash != "" || want.GoalDigest != "") &&
				turn != nil && want.input() == turn.input()
			if hasTurn {
				continue // keep the retry count of the other turn
			}
			if want.input() != state.NoReport.Input {
				state.NoReport = NoReport{}
			}
			passes := (recoveryV1 || checkGoal) && prep.Passes
			if passes {
				pub, err := closeGate()
				switch {
				case err != nil:
					return roundDone, err
				case pub.Superseded:
					toHead(pub.CurrentHeadSHA)
					return roundStale, nil
				}
				passes = pub.Verdict == ""
				wakeWorkItem(ctx, state, prep, pub)
			}
			noQuota := waitsForQuota(ctx, prep.QuotaRetryAt)
			if noQuota && state.NoReport.Refused {
				state.NoReport.Turns--
				state.NoReport.RetryAt = time.Time{}
			}
			state.NoReport.Refused = false
			switch waits := !state.NoReport.RetryAt.IsZero(); {
			case waitsForChecks(ctx, prep.PendingRequiredChecks):
				// The end of a check wakes the run, and the reconcile pass does it
				// while the verdict says so. A head that fails CI costs no turn.
				state.LastVerdict, state.ReadAt = review.VerdictWaitingCI, prep.UpdatedAt
				return roundDone, nil
			case waits && state.NoReport.Turns < maxReviewTries:
				state.ReadAt = prep.UpdatedAt
				return roundDone, nil
			case waits:
				verify.NoReport, verify.NextTurnAt = state.NoReport.Reason, state.NoReport.RetryAt
			case noQuota:
				state.QuotaRetryAt, state.ReadAt = prep.QuotaRetryAt, prep.UpdatedAt
				return roundDone, nil
			default:
				if end, err := runTurn(want, roundNum, prep, passes); err != nil || end != roundDone {
					return end, err
				}
			}
			if verify.NoReport != "" {
				break
			}
		}
		if verify.NoReport == "" {
			if prep.Action == review.ActionReview {
				verify.TurnID = state.Turn.TurnID
				verify.BasisHash = state.Turn.BasisHash
				verify.RulesDigest = state.Turn.RulesDigest
				verify.InvariantBaseDigest = state.Turn.InvariantBaseDigest
				verify.ManifestKey = state.Turn.ManifestKey
				verify.ManifestSHA256 = state.Turn.ManifestSHA256
				verify.TurnOutcome = state.Turn.Outcome
				verify.Resident, verify.Coverage = state.Turn.Resident, state.Turn.Coverage
			}
			if checkGoal {
				verify.GoalDigest = state.GoalTurn.GoalDigest
				verify.GoalTurnID = state.GoalTurn.TurnID
				verify.GoalManifestSHA256 = state.GoalTurn.ManifestSHA256
			}
		}

		// 3. Verify bundle/coverage (FACT-10), run model-verifier, exact-head proof (FACT-11),
		// and publish (or record shadow diff with zero GitHub writes).
		verify.MergeGroupHead, verify.EarlierGroups = state.MergeGroupHead, state.EarlierGroups
		var pub review.VerifyAndPublishResult
		err := workflow.ExecuteActivity(applyCtx, reviewActs.VerifyAndPublishReview, verify).Get(ctx, &pub)
		var appErr *temporal.ApplicationError
		switch {
		case errors.As(err, &appErr) && appErr.Type() == review.ErrorTypeGoalRejected && state.GoalTurn != nil:
			noReport(*state.GoalTurn, err)
			return roundRejected, nil
		case errors.As(err, &appErr) && appErr.Type() == review.ErrorTypeTurnRejected:
			if verify.CandidateReused {
				state.RejectedReviewID = verify.ReusedCandidateID
			} else {
				noReport(*state.Turn, err)
			}
			return roundRejected, nil
		case err != nil:
			return roundDone, err
		case pub.Superseded:
			toHead(pub.CurrentHeadSHA)
			return roundStale, nil
		}

		state.LastVerdict = pub.Verdict
		state.ReadAt = pub.UpdatedAt
		wakeWorkItem(ctx, state, prep, pub)
		if verify.NoReport != "" || pub.Split {
			return roundDone, nil
		}
		state.NoReport = NoReport{}
		if pub.Coverage != nil || state.Coverage != nil && state.Coverage.HeadSHA != pub.HeadSHA {
			state.Coverage = pub.Coverage // a review without a record leaves none for the next head
		}
		if state.Reviewer != nil && prep.Action == review.ActionReview {
			state.Reviewer.Failed = 0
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
				state.ClearedFindingIDs = review.BoundIDs(cleared)
			}
		}
		state.PriorBlockingIDs = pub.BlockingIDs
		state.LastReviewedHeadSHA = pub.HeadSHA
		if state.FirstReviewedHeadSHA == "" {
			state.FirstReviewedHeadSHA = pub.HeadSHA
		}
		return roundDone, nil
	}

	unfinished := 0
	for {
		// 1. Drain any buffered signals before starting or continuing.
		for drainSignals() {
		}
		if ctx.Err() != nil {
			return PRReviewResult{}, ctx.Err()
		}

		// Check ContinueAsNew threshold after draining signals.
		if ShouldContinueAsNew(ctx) {
			if err := DrainHandlersAndSignals(ctx, nil, drainSignals); err != nil {
				return PRReviewResult{}, err
			}
			return PRReviewResult{}, workflow.NewContinueAsNewError(ctx, PRReviewWorkflow, state)
		}

		if retryAt := state.NoReport.RetryAt; !retryAt.IsZero() && !workflow.Now(ctx).Before(retryAt) {
			state.NoReport.RetryAt = time.Time{}
			state.Dirty = true
		}
		if retryAt := state.QuotaRetryAt; !retryAt.IsZero() && !workflow.Now(ctx).Before(retryAt) {
			state.Dirty = true
		}

		if state.Dirty {
			newHead = false
			if workingSince.IsZero() {
				workingSince = workflow.Now(ctx)
			}
			end, err := round()
			// The round read the PR after each signal that it took. The others wait
			// in the channel.
			state.Dirty = err != nil || end == roundStale || end == roundRejected
			if !state.Dirty {
				workingSince = time.Time{}
			}
			if newHead || !state.Dirty {
				unfinished = 0
			}
			if err != nil || end == roundStale && recoveryV1 {
				waitForSignal(roundPause(unfinished)) // the signal can be about a hold
				unfinished++
			}
			if end == roundClosed {
				for drainSignals() {
				}
				if !state.Dirty {
					return result("closed"), nil
				}
			}
			continue
		}

		// 2. Wait for the next PR signal, the next try of a turn, the quota or the
		// idle timeout.
		wait := DefaultPRReviewIdleTimeout
		if state.IdleTimeoutSeconds > 0 {
			wait = time.Duration(state.IdleTimeoutSeconds) * time.Second
		}
		if retryAt := state.NoReport.RetryAt; !retryAt.IsZero() {
			wait = min(wait, retryAt.Sub(workflow.Now(ctx)))
		}
		if retryAt := state.QuotaRetryAt; !retryAt.IsZero() {
			wait = min(wait, retryAt.Sub(workflow.Now(ctx)))
		}
		if !waitForSignal(wait) {
			for drainSignals() {
			}
			if !state.Dirty && state.NoReport.RetryAt.IsZero() && state.QuotaRetryAt.IsZero() {
				return result("idle"), nil
			}
		}
	}
}

// executeReviewTurn acquires a shared admission slot on reviewer-runner, runs
// the Systrap review turn (ReserveGrant -> StageReviewInputs -> CreateActor ->
// ActivateGrant -> CreateActorEgressPolicy -> ResumeActor -> AwaitTurnCommit),
// and guarantees disconnected cleanup of both the actor/grant and the admission
// slot even when ctx is cancelled by a newer HeadSHA (FACT-11).
func executeReviewTurn(
	ctx workflow.Context,
	acts *activities.RunnerActivities,
	reviewActs *review.ReviewApplyActivities,
	reviewApplyAO workflow.ActivityOptions,
	state PRReviewInput,
	reviewer **ResidentReviewActor,
	workflowID string,
	turn ReviewTurn,
	roundNum int,
	prep review.PrepareReviewResult,
) reviewTurnOutcome {
	turnID := turn.TurnID
	shortAO := workflow.ActivityOptions{
		StartToCloseTimeout: 30 * time.Second,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    time.Second,
			BackoffCoefficient: 2.0,
			MaximumInterval:    10 * time.Second,
			MaximumAttempts:    3,
		},
	}

	resident := prep.Resident
	poolKey := firstNonEmpty(state.PoolKey, prep.ReviewerPool, "reviewer-v2-systrap")
	if resident != nil {
		poolKey = resident.Pool
	}
	atespace := firstNonEmpty(state.Atespace, prep.ReviewerAtespace, "factory-r-homelab-review")
	actorTemplate := firstNonEmpty(state.ActorTemplate, prep.ReviewerTemplate, "reviewer-v2-systrap-claude-r4")
	reviewerModel := firstNonEmpty(state.ReviewerModel, prep.ReviewerModel)
	cli := firstNonEmpty(state.ReviewerCLI, prep.ReviewerCLI, "claude")
	maxConc := state.MaxConcurrency
	if maxConc <= 0 {
		maxConc = defaultReviewMaxConcurrency
	}
	starveSec := state.StarveAfterSeconds
	if starveSec <= 0 {
		starveSec = defaultReviewStarveSeconds
	}
	maxTurn := reviewTurnLimit(state)
	lease := maxTurn + reviewLeaseMargin
	if resident != nil {
		// A new actor can take the turn after the wait for a lost one.
		lease += residentWakeWait(int(maxTurn / time.Second))
	}

	return withReviewSlot(ctx, acts, shortAO, activities.AcquireReviewSlotInput{
		AdmissionID:        fmt.Sprintf("adm-%s", turnID),
		PoolKey:            poolKey,
		RepoKey:            state.Owner + "/" + state.Repo,
		PRNumber:           state.PRNumber,
		HeadSHA:            prep.HeadSHA,
		Kind:               "post_push",
		PriorityTier:       1,
		StarveAfterSeconds: starveSec,
		MaxConcurrency:     maxConc,
		LeaseSeconds:       int(lease / time.Second),
		WorkflowID:         workflowID,
	}, func() reviewTurnOutcome {
		turn := reviewerTurn{
			input: turn,
			acts:  acts, reviewActs: reviewActs, reviewApplyAO: reviewApplyAO, shortAO: shortAO,
			state: state, prep: prep, workflowID: workflowID, turnID: turnID, roundNum: roundNum,
			pool: poolKey, atespace: atespace, template: actorTemplate, model: reviewerModel, cli: cli, maxTurn: maxTurn,
		}
		if resident != nil {
			return turn.runResident(ctx, reviewer)
		}
		return turn.runOnce(ctx)
	})
}

// reviewTurnLimit is the time that the model has for one turn.
func reviewTurnLimit(state PRReviewInput) time.Duration {
	if state.MaxTurnSeconds > 0 {
		return min(time.Duration(state.MaxTurnSeconds)*time.Second, time.Hour)
	}
	return defaultReviewMaxTurnDuration
}

// withReviewSlot runs body while it holds a slot of the pool.
func withReviewSlot(
	ctx workflow.Context,
	acts *activities.RunnerActivities,
	shortAO workflow.ActivityOptions,
	in activities.AcquireReviewSlotInput,
	body func() reviewTurnOutcome,
) (res reviewTurnOutcome) {
	admitted := false
	defer func() {
		cleanupCtx, cancel := workflow.NewDisconnectedContext(ctx)
		defer cancel()
		cleanActCtx := workflow.WithActivityOptions(cleanupCtx, slotCleanupOptions(shortAO))

		reason := "completed"
		if ctx.Err() != nil || res.superseded {
			reason = "superseded"
		} else if res.err != nil {
			reason = "failed"
		}
		if admitted {
			_ = workflow.ExecuteActivity(cleanActCtx, acts.ReleaseReviewSlot, activities.ReleaseReviewSlotInput{
				AdmissionID: in.AdmissionID,
				Reason:      reason,
			}).Get(cleanupCtx, nil)
		} else {
			_ = workflow.ExecuteActivity(cleanActCtx, acts.CancelReviewSlot, activities.CancelReviewSlotInput{
				AdmissionID: in.AdmissionID,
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
	if err := workflow.ExecuteActivity(admitCtx, acts.AcquireReviewSlot, in).Get(ctx, &slot); err != nil {
		return reviewTurnOutcome{err: err}
	}
	admitted = true
	return body()
}

// reviewerTurn has what the actors of one review turn need.
type reviewerTurn struct {
	input         ReviewTurn
	acts          *activities.RunnerActivities
	reviewActs    *review.ReviewApplyActivities
	reviewApplyAO workflow.ActivityOptions
	shortAO       workflow.ActivityOptions
	state         PRReviewInput
	prep          review.PrepareReviewResult
	workflowID    string
	turnID        string
	roundNum      int
	pool          string
	atespace      string
	template      string
	model         string
	cli           string
	maxTurn       time.Duration
}

// runOnce runs the turn in an actor that ends with it.
func (r reviewerTurn) runOnce(ctx workflow.Context) (res reviewTurnOutcome) {
	turn := r.input
	acts, reviewActs, state, prep := r.acts, r.reviewActs, r.state, r.prep
	shortAO, turnID, roundNum, maxTurn := r.shortAO, r.turnID, r.roundNum, r.maxTurn
	poolKey, atespace, actorTemplate, reviewerModel, cli := r.pool, r.atespace, r.template, r.model, r.cli
	shortCtx := workflow.WithActivityOptions(ctx, shortAO)
	actorName := activities.DeterministicActorName(turnID, roundNum)

	var modelAllowlist []string
	if reviewerModel != "" {
		modelAllowlist = []string{reviewerModel}
	}
	var reserved activities.ReserveGrantResult
	if err := workflow.ExecuteActivity(shortCtx, acts.ReserveGrant, activities.ReserveGrantInput{
		TurnID:         turnID,
		WorkflowID:     r.workflowID,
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
			MaxLifetimeSeconds: int(maxTurn / time.Second),
			TargetFiles:        prep.TargetFiles,
		},
	}).Get(ctx, &reserved); err != nil {
		return reviewTurnOutcome{err: err}
	}

	var actorUID string
	actorCreateAttempted := false
	defer func() {
		cleanupCtx, cancel := workflow.NewDisconnectedContext(ctx)
		defer cancel()
		cleanActCtx := workflow.WithActivityOptions(cleanupCtx, shortAO)

		reason := "completed"
		if ctx.Err() != nil || res.superseded {
			reason = "superseded"
		} else if res.err != nil {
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

	// Stage the prompt on review-apply strictly AFTER ReserveGrant
	// creates the turn_grant row and BEFORE CreateActor/ActivateGrant.
	applyCtx := workflow.WithActivityOptions(ctx, r.reviewApplyAO)
	var staged review.StageReviewInputsResult
	stage := reviewActs.StageReviewInputs
	if turn.GoalDigest != "" {
		stage = reviewActs.StageGoalInputs
	}
	if err := workflow.ExecuteActivity(applyCtx, stage, review.StageReviewInputsInput{
		GoalDigest:      turn.GoalDigest,
		Owner:           state.Owner,
		Repo:            state.Repo,
		PRNumber:        state.PRNumber,
		ExpectedHeadSHA: prep.HeadSHA,
		TurnID:          turnID,

		Binding:             state.Binding,
		ReviewerRole:        "reviewer",
		ReviewerModel:       reviewerModel,
		ReviewerCLI:         cli,
		ReviewerAtespace:    atespace,
		InvariantBaseDigest: prep.InvariantBaseDigest,
	}).Get(ctx, &staged); err != nil {
		return reviewTurnOutcome{err: err}
	}
	if staged.Superseded {
		return reviewTurnOutcome{superseded: true, currentHeadSHA: staged.HeadSHA}
	}
	if waitsForQuota(ctx, staged.QuotaRetryAt) {
		return reviewTurnOutcome{noQuota: true}
	}
	if turn.GoalDigest == "" {
		turn.BasisHash = firstNonEmpty(staged.BasisHash, prep.BasisHash)
		turn.RulesDigest = firstNonEmpty(staged.RulesDigest, prep.RulesDigest)
		turn.InvariantBaseDigest = prep.InvariantBaseDigest
	}

	actorCreateAttempted = true
	var created activities.CreateActorResult
	if err := workflow.ExecuteActivity(shortCtx, acts.CreateActor, activities.CreateActorInput{
		Atespace:      atespace,
		ActorTemplate: actorTemplate,
		ActorName:     reserved.ActorName,
	}).Get(ctx, &created); err != nil {
		return reviewTurnOutcome{err: err}
	}
	actorUID = created.ActorUID

	if err := workflow.ExecuteActivity(shortCtx, acts.ActivateGrant, activities.ActivateGrantInput{
		TurnID:    turnID,
		GrantID:   reserved.GrantID,
		Atespace:  atespace,
		ActorName: reserved.ActorName,
		ActorUID:  actorUID,
	}).Get(ctx, nil); err != nil {
		return reviewTurnOutcome{err: err}
	}

	if err := workflow.ExecuteActivity(shortCtx, acts.CreateActorEgressPolicy, activities.CreateActorEgressPolicyInput{
		Atespace:  atespace,
		ActorName: reserved.ActorName,
	}).Get(ctx, nil); err != nil {
		return reviewTurnOutcome{err: err}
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
		return reviewTurnOutcome{err: err}
	}

	commitCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		ScheduleToCloseTimeout: maxTurn,
		StartToCloseTimeout:    maxTurn,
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
		return reviewTurnOutcome{turn: turn, noReport: true, err: err}
	}
	turn.ManifestKey, turn.ManifestSHA256, turn.Outcome = committed.ManifestKey, committed.ManifestSHA256, committed.Outcome
	return reviewTurnOutcome{turn: turn}
}

// slotCleanupOptions makes ao last through an outage of factory-artifacts. A
// lost request leaves the slot, or the place in the queue, to a dead turn.
func slotCleanupOptions(ao workflow.ActivityOptions) workflow.ActivityOptions {
	ao.ScheduleToCloseTimeout = workItemOutageWindow
	ao.RetryPolicy = &temporal.RetryPolicy{
		InitialInterval:    time.Second,
		BackoffCoefficient: 2.0,
		MaximumInterval:    time.Minute,
	}
	return ao
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
