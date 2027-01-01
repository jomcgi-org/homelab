// Package author implements Factory v2's author-apply Temporal activities,
// bare-repo patch.bundle verification, TLS 1.3 mTLS + Basic push-guard client,
// synthetic guarded-push canary probe, keyed itsaplan client, HOME-138-1
// monotonic stop_generation + compensation, HOME-1513-1 merge-queue recovery,
// HOME-1741-1 blocker admission, structured review-cap state (HOME-756-1..3),
// and explicit empty-patch / failed-manifest classification (HOME-1524-1).
package author

import (
	"context"
	"errors"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

const (
	// DefaultPushGuardURL is the short .svc DNS endpoint for factory-push-guard
	// matching the servicedns.podcert.ate.dev SAN (HOME-804).
	DefaultPushGuardURL = "https://factory-push-guard.factory-r-homelab.svc/jomcgi-org/homelab.git"

	// MaxPrePushReviewRounds bounds the hot pre-push review loop.
	MaxPrePushReviewRounds = 3

	// MaxMergeQueueRequeues bounds re-queues of one green head after infra
	// merge-queue removals (HOME-1513-1).
	MaxMergeQueueRequeues = 2

	// BaseMergeQueueRequeueBackoff is the initial wait after an infra removal;
	// it doubles for each subsequent re-queue (HOME-1513-1).
	BaseMergeQueueRequeueBackoff = 5 * time.Minute

	// Action kinds persisted in factory_v2.external_write_intent.
	IntentActionGuardedPush = "guarded_push"
	IntentActionCreatePR    = "create_pr"
	IntentActionUpdatePR    = "update_pr"
	IntentActionEnqueuePR   = "enqueue_pr"
	IntentActionTrackerNote = "tracker_note"
	IntentActionStopComment = "stop_comment"

	// Intent statuses persisted in factory_v2.external_write_intent.
	IntentStatusReserved    = "reserved"
	IntentStatusSettled     = "settled"
	IntentStatusCompensated = "compensated"
	IntentStatusAborted     = "aborted"

	// Artifact outcomes replacing HOME-1524-1 blind idle retries.
	TurnOutcomeChanges        = "succeeded_with_changes"
	TurnOutcomeEmptyPatch     = "empty_patch"
	TurnOutcomeFailedManifest = "failed_manifest"
	TurnOutcomeTimedOut       = "timed_out"

	// Merge-queue removal classes (HOME-1513-1).
	RemovalClassInfra    = "infra"
	RemovalClassCI       = "ci"
	RemovalClassConflict = "conflict"
	RemovalClassInvalid  = "invalid"
	RemovalClassUnknown  = "unknown"

	// Merge-queue recovery actions (HOME-1513-1).
	QueueActionRequeue     = "requeue"
	QueueActionRebaseRound = "rebase_round"
	QueueActionReviewRound = "review_round"
	QueueActionAlertCapped = "alert_capped"
	QueueActionMerged      = "merged"
	QueueActionStopped     = "stopped"
	QueueActionHeld        = "held"
)

// ErrStaleGeneration indicates that a work item's monotonic stop_generation
// advanced before an external write could be reserved or dispatched.
var ErrStaleGeneration = errors.New("stale work-item stop_generation")

// ErrRebaseAfterPrePushReview indicates a push attempted a different commit SHA
// than the commit frozen and reviewed during candidate_review_v1 pre-push review.
var ErrRebaseAfterPrePushReview = errors.New("rebase forbidden between pre-push review and push")

// ErrBranchMoved indicates that the remote branch is not at the commit that the
// push names in its lease.
var ErrBranchMoved = errors.New("the branch moved")

// ErrPushRefused indicates that factory-push-guard refused the content of a push.
var ErrPushRefused = errors.New("push-guard refused the push")

// --- Compact Activity Payloads (<= 16 KiB, payloadguard-safe) ---------------
// None of these structs may use forbidden JSON keys (prompt, raw_prompt, diff,
// raw_diff, transcript, raw_transcript).

// BlockerSubIssue describes one sub-blocker attached to a blocking issue (HOME-1741-1).
type BlockerSubIssue struct {
	ID         int64  `json:"id"`
	Identifier string `json:"identifier"`
	Title      string `json:"title"`
	StateType  string `json:"state_type"`
	Archived   bool   `json:"archived,omitempty"`
	// MergedAwaitingActivation is true when this Activate follow-up was filed
	// after the blocker's delivery merged.
	MergedAwaitingActivation bool `json:"merged_awaiting_activation,omitempty"`
}

// BlockerInfo summarizes one issue blocking a work item for HOME-1741-1 admission.
type BlockerInfo struct {
	ID         int64             `json:"id"`
	Identifier string            `json:"identifier"`
	Title      string            `json:"title"`
	StateType  string            `json:"state_type"`
	Archived   bool              `json:"archived,omitempty"`
	Labels     []string          `json:"labels,omitempty"`
	SubIssues  []BlockerSubIssue `json:"sub_issues,omitempty"`
}

// OpenPullSummary summarizes one open PR checked during HOME-1741-1 admission.
type OpenPullSummary struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	Body   string `json:"body,omitempty"`
}

// ActivationRelease names a blocker satisfied under HOME-1741-1 Start-on-merge.
type ActivationRelease struct {
	BlockerID     int64  `json:"blocker_id"`
	BlockerKey    string `json:"blocker_key"`
	ActivationKey string `json:"activation_key"`
}

// CheckBlockerAdmissionInput asks author-apply to evaluate HOME-1741-1 admission.
type CheckBlockerAdmissionInput struct {
	WorkItemKey string            `json:"work_item_key"`
	IssueID     int64             `json:"issue_id"`
	IssueKey    string            `json:"issue_key"`
	Repository  string            `json:"repository"`
	BaseBranch  string            `json:"base_branch"`
	Blockers    []BlockerInfo     `json:"blockers,omitempty"`
	OpenPulls   []OpenPullSummary `json:"open_pulls,omitempty"`
}

// BlockerAdmissionDecision is the read-only HOME-1741-1 admission outcome.
type BlockerAdmissionDecision struct {
	Admitted          bool                `json:"admitted"`
	BlockingKeys      []string            `json:"blocking_keys,omitempty"`
	ReleasedBlockers  []ActivationRelease `json:"released_blockers,omitempty"`
	HoldReason        string              `json:"hold_reason,omitempty"`
	MutatedAnyBlocker bool                `json:"mutated_any_blocker"`
}

// ReviewCapState replaces PR-body HTML cap markers (HOME-756-1..3) with
// structured Temporal workflow state.
type ReviewCapState struct {
	ReviewRounds      int      `json:"review_rounds"`
	MaxReviewRounds   int      `json:"max_review_rounds"`
	CapReached        bool     `json:"cap_reached,omitempty"`
	CappedHeadSHA     string   `json:"capped_head_sha,omitempty"`
	DeferredMediumIDs []string `json:"deferred_medium_ids,omitempty"`
	RecutCount        int      `json:"recut_count,omitempty"`
	ClosedPRNumbers   []int    `json:"closed_pr_numbers,omitempty"`
}

// StageAuthorInputsInput requests staging an author turn's instructions and
// optional prior session/feedback blobs into factory-artifacts.
type StageAuthorInputsInput struct {
	WorkItemKey          string   `json:"work_item_key"`
	TurnID               string   `json:"turn_id"`
	IssueID              int64    `json:"issue_id,omitempty"`
	IssueKey             string   `json:"issue_key"`
	FeatureKey           string   `json:"feature_key,omitempty"`
	Repository           string   `json:"repository"`
	BaseRef              string   `json:"base_ref"`
	BaseSHA              string   `json:"base_sha"`
	Branch               string   `json:"branch"`
	PRNumber             int      `json:"pr_number,omitempty"`
	PriorAuthorTurnID    string   `json:"prior_author_turn_id,omitempty"`
	PriorSessionBlobKey  string   `json:"prior_session_blob_key,omitempty"`
	PriorSessionTurnID   string   `json:"prior_session_turn_id,omitempty"`
	FeedbackSummary      string   `json:"feedback_summary,omitempty"`
	SteerInstructions    string   `json:"steer_instructions,omitempty"`
	BlockingFindingNotes []string `json:"blocking_finding_notes,omitempty"`
	RebaseRequired       bool     `json:"rebase_required,omitempty"`
}

// StageAuthorInputsResult returns the compact references staged for the actor.
type StageAuthorInputsResult struct {
	StagedInputs   []activities.InputRef `json:"staged_inputs,omitempty"`
	ResolvedBase   string                `json:"resolved_base,omitempty"`
	SessionResumed bool                  `json:"session_resumed,omitempty"`
}

// InspectAuthorTurnInput asks author-apply to fetch and verify a committed author
// turn's manifest.json and patch.bundle and freeze its candidate_review_v1 basis.
type InspectAuthorTurnInput struct {
	WorkItemKey    string `json:"work_item_key"`
	TurnID         string `json:"turn_id"`
	Binding        string `json:"binding"`
	Repository     string `json:"repository"`
	AuthorApp      string `json:"author_app"`
	BaseRef        string `json:"base_ref"`
	BaseSHA        string `json:"base_sha"`
	Branch         string `json:"branch"`
	ExpectedTitle  string `json:"expected_title"`
	IssueKey       string `json:"issue_key"`
	ExistingPRNum  int    `json:"existing_pr_number,omitempty"`
	ReviewerRole   string `json:"reviewer_role,omitempty"`
	ReviewerModel  string `json:"reviewer_model,omitempty"`
	ReviewerEffort string `json:"reviewer_effort,omitempty"`
	ImageDigest    string `json:"image_digest,omitempty"`
	PromptRevision string `json:"prompt_revision,omitempty"`
	AllowMerge     bool   `json:"allow_merge,omitempty"`
}

// InspectAuthorTurnResult is the compact receipt of an inspected author turn.
type InspectAuthorTurnResult struct {
	ArtifactOutcome     string   `json:"artifact_outcome"`
	FailureReason       string   `json:"failure_reason,omitempty"`
	BaseSHA             string   `json:"base_sha"`
	HeadSHA             string   `json:"head_sha,omitempty"`
	TreeSHA             string   `json:"tree_sha,omitempty"`
	Branch              string   `json:"branch"`
	SessionArchived     bool     `json:"session_archived,omitempty"`
	SessionID           string   `json:"session_id,omitempty"`
	SessionBlobKey      string   `json:"session_blob_key,omitempty"`
	PatchBundleKey      string   `json:"patch_bundle_key,omitempty"`
	FrozenTitle         string   `json:"frozen_title,omitempty"`
	FrozenBodyKey       string   `json:"frozen_body_key,omitempty"`
	FrozenBodySHA256    string   `json:"frozen_body_sha256,omitempty"`
	BasisHash           string   `json:"basis_hash,omitempty"`
	RulesDigest         string   `json:"rules_digest,omitempty"`
	InvariantBaseDigest string   `json:"invariant_base_digest,omitempty"`
	TargetFiles         []string `json:"target_files,omitempty"`
	ChangedPaths        []string `json:"changed_paths,omitempty"`
	ChangedFileCount    int      `json:"changed_file_count,omitempty"`
}

// RunCandidateCIInput asks for pr-checks of the verified patch of an author turn.
type RunCandidateCIInput struct {
	WorkItemKey  string `json:"work_item_key"`
	AuthorTurnID string `json:"author_turn_id"`
	Repository   string `json:"repository"`
	BaseSHA      string `json:"base_sha"`
	HeadSHA      string `json:"head_sha"`
	TreeSHA      string `json:"tree_sha"`
}

// RunCandidateCIResult is the result of pr-checks before the push.
type RunCandidateCIResult struct {
	Outcome       string   `json:"outcome"`
	AttestationID string   `json:"attestation_id,omitempty"` // of a pass
	Reason        string   `json:"reason,omitempty"`         // of a failure or a skip
	Notes         []string `json:"notes,omitempty"`          // of a failure, for the author
}

// StagePrePushReviewInputsInput stages PR-independent prompt.md (omitting PR
// number, URL, and pull ref) and patch inputs for a pre-push reviewer turn.
type StagePrePushReviewInputsInput struct {
	WorkItemKey         string   `json:"work_item_key"`
	AuthorTurnID        string   `json:"author_turn_id"`
	ReviewTurnID        string   `json:"review_turn_id"`
	Repository          string   `json:"repository"`
	BaseRef             string   `json:"base_ref"`
	BaseSHA             string   `json:"base_sha"`
	HeadSHA             string   `json:"head_sha"`
	FrozenTitle         string   `json:"frozen_title"`
	FrozenBodyKey       string   `json:"frozen_body_key"`
	RulesDigest         string   `json:"rules_digest"`
	InvariantBaseDigest string   `json:"invariant_base_digest"`
	TargetFiles         []string `json:"target_files,omitempty"`
	ExistingPRNum       int      `json:"existing_pr_number,omitempty"`
	Binding             string   `json:"binding,omitempty"`
	ReviewerModel       string   `json:"reviewer_model,omitempty"`
}

// StagePrePushReviewInputsResult returns the staged inputs for the reviewer turn.
type StagePrePushReviewInputsResult struct {
	StagedInputs    []activities.InputRef `json:"staged_inputs,omitempty"`
	PromptInputName string                `json:"prompt_input_name,omitempty"`
	TargetFiles     []string              `json:"target_files,omitempty"`
	BasisHash       string                `json:"basis_hash,omitempty"`
}

// EvaluatePrePushReviewInput verifies the pre-push reviewer turn's FACT-10
// coverage and findings and optionally persists candidate_review_v1 findings.
type EvaluatePrePushReviewInput struct {
	WorkItemKey         string   `json:"work_item_key"`
	ReviewTurnID        string   `json:"review_turn_id"`
	Repository          string   `json:"repository"`
	AuthorApp           string   `json:"author_app"`
	Branch              string   `json:"branch"`
	BaseSHA             string   `json:"base_sha"`
	HeadSHA             string   `json:"head_sha"`
	TreeSHA             string   `json:"tree_sha"`
	BasisHash           string   `json:"basis_hash"`
	RulesDigest         string   `json:"rules_digest"`
	InvariantBaseDigest string   `json:"invariant_base_digest"`
	TargetFiles         []string `json:"target_files,omitempty"`
	ChangedPaths        []string `json:"changed_paths,omitempty"`
	ManifestSHA256      string   `json:"manifest_sha256,omitempty"` // without it no review is stored
	ExistingPRNum       int      `json:"existing_pr_number,omitempty"`
}

// EvaluatePrePushReviewResult summarizes pre-push review findings for the hot loop.
type EvaluatePrePushReviewResult struct {
	Passed               bool     `json:"passed"`
	CoverageComplete     bool     `json:"coverage_complete"`
	UnresolvedHold       bool     `json:"unresolved_hold,omitempty"`
	BlockingCount        int      `json:"blocking_count"`
	BlockingFindingNotes []string `json:"blocking_finding_notes,omitempty"`
	CandidateSaved       bool     `json:"candidate_saved,omitempty"`
	Summary              string   `json:"summary,omitempty"`
}

// PublishVerifiedBundleInput pushes a verified patch.bundle via factory-push-guard
// and creates or updates the PR under monotonic stop_generation fencing.
type PublishVerifiedBundleInput struct {
	WorkItemKey            string `json:"work_item_key"`
	IssueKey               string `json:"issue_key"`
	AuthorTurnID           string `json:"author_turn_id"`
	ExpectedStopGeneration int64  `json:"expected_stop_generation"`
	Repository             string `json:"repository"`
	BaseRef                string `json:"base_ref"`
	BaseSHA                string `json:"base_sha"`
	HeadSHA                string `json:"head_sha"`
	TreeSHA                string `json:"tree_sha"`
	Branch                 string `json:"branch"`
	PrePushReviewedHeadSHA string `json:"pre_push_reviewed_head_sha,omitempty"`
	NoRebaseAfterReview    bool   `json:"no_rebase_after_review,omitempty"`
	ExpectedRemoteTipSHA   string `json:"expected_remote_tip_sha,omitempty"`
	AllowForceWithLease    bool   `json:"allow_force_with_lease,omitempty"`
	FrozenTitle            string `json:"frozen_title"`
	FrozenBodyKey          string `json:"frozen_body_key"`
	ExistingPRNumber       int    `json:"existing_pr_number,omitempty"`
}

// PublishVerifiedBundleResult is the compact publication receipt.
type PublishVerifiedBundleResult struct {
	Pushed          bool   `json:"pushed"`
	HeadSHA         string `json:"head_sha"`
	TreeSHA         string `json:"tree_sha"`
	Branch          string `json:"branch"`
	PRNumber        int    `json:"pr_number,omitempty"`
	PRNodeID        string `json:"pr_node_id,omitempty"`
	PRURL           string `json:"pr_url,omitempty"`
	PushIntentID    string `json:"push_intent_id,omitempty"`
	PRIntentID      string `json:"pr_intent_id,omitempty"`
	StaleGeneration bool   `json:"stale_generation,omitempty"`
	Recheck         bool   `json:"recheck,omitempty"` // the branch has another commit
	Held            bool   `json:"held,omitempty"`    // the branch has a commit of a person
	Refused         bool   `json:"refused,omitempty"` // the push guard refused the patch
}

// EnqueuePullRequestInput enqueues a reviewed PR at an exact head SHA under
// stop_generation fencing.
type EnqueuePullRequestInput struct {
	WorkItemKey            string    `json:"work_item_key"`
	ExpectedStopGeneration int64     `json:"expected_stop_generation"`
	Repository             string    `json:"repository"`
	BaseBranch             string    `json:"base_branch"`
	PRNumber               int       `json:"pr_number"`
	PRNodeID               string    `json:"pr_node_id"`
	ExpectedHeadSHA        string    `json:"expected_head_sha"`
	HandledRemovalAt       time.Time `json:"handled_removal_at,omitzero"` // older removals have their answer
	RequeueAttempt         int       `json:"requeue_attempt,omitempty"`
}

// EnqueuePullRequestResult is the compact merge-queue enqueue receipt.
type EnqueuePullRequestResult struct {
	Enqueued        bool   `json:"enqueued"`
	IntentID        string `json:"intent_id,omitempty"`
	QueueState      string `json:"queue_state,omitempty"`
	StaleGeneration bool   `json:"stale_generation,omitempty"`
	Recheck         bool   `json:"recheck,omitempty"` // the PR is not ready any more
}

// CheckDeliveryStatusInput asks author-apply to inspect current PR/merge-queue status.
type CheckDeliveryStatusInput struct {
	WorkItemKey      string    `json:"work_item_key"`
	Repository       string    `json:"repository"`
	BaseBranch       string    `json:"base_branch"`
	PRNumber         int       `json:"pr_number"`
	ExpectedHeadSHA  string    `json:"expected_head_sha"`
	RequeueCount     int       `json:"requeue_count"`
	HandledRemovalAt time.Time `json:"handled_removal_at,omitzero"` // older removals have their answer
	Stopped          bool      `json:"stopped,omitempty"`
}

// CheckDeliveryStatusResult summarizes authoritative GitHub delivery state.
type CheckDeliveryStatusResult struct {
	State               string        `json:"state"`
	HeadSHA             string        `json:"head_sha,omitempty"`
	Merged              bool          `json:"merged,omitempty"`
	Closed              bool          `json:"closed,omitempty"`
	InMergeQueue        bool          `json:"in_merge_queue,omitempty"`
	ReadyToEnqueue      bool          `json:"ready_to_enqueue,omitempty"`
	RequiredChecksGreen bool          `json:"required_checks_green,omitempty"`
	OtherCommits        bool          `json:"other_commits,omitempty"` // the branch has a commit of a person
	RemovalAt           time.Time     `json:"removal_at,omitzero"`
	RemovalReason       string        `json:"removal_reason,omitempty"`
	RemovalClass        string        `json:"removal_class,omitempty"`
	QueueAction         string        `json:"queue_action,omitempty"`
	BackoffSeconds      int           `json:"backoff_seconds,omitempty"`
	FeedbackSummary     string        `json:"feedback_summary,omitempty"`
	NeedsRebase         bool          `json:"needs_rebase,omitempty"`
	BaseSHA             string        `json:"base_sha,omitempty"` // the tip of the base branch, with NeedsRebase
	AlertMessage        string        `json:"alert_message,omitempty"`
	NextPollSeconds     int           `json:"next_poll_seconds,omitempty"`
	ObservedAt          time.Time     `json:"observed_at,omitempty"`
	PRNodeID            string        `json:"pr_node_id,omitempty"`
	WaitDuration        time.Duration `json:"wait_duration,omitempty"`
}

// RecordStopGenerationInput atomically increments stop_generation in Postgres.
type RecordStopGenerationInput struct {
	WorkItemKey string `json:"work_item_key"`
	RequestedBy string `json:"requested_by,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// RecordStopGenerationResult returns the new monotonic stop_generation.
type RecordStopGenerationResult struct {
	WorkItemKey    string `json:"work_item_key"`
	StopGeneration int64  `json:"stop_generation"`
	State          string `json:"state"`
}

// StopCompensationInput triggers HOME-138-1 compensation for a stopped work item.
type StopCompensationInput struct {
	WorkItemKey    string `json:"work_item_key"`
	IssueID        int64  `json:"issue_id"`
	IssueKey       string `json:"issue_key"`
	Repository     string `json:"repository"`
	Branch         string `json:"branch,omitempty"`
	PRNumber       int    `json:"pr_number,omitempty"`
	PRNodeID       string `json:"pr_node_id,omitempty"`
	StopGeneration int64  `json:"stop_generation"`
	RequestedBy    string `json:"requested_by,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

// StopCompensationResult records every reconciliation action taken on stop.
type StopCompensationResult struct {
	DequeuedPRNumbers []int  `json:"dequeued_pr_numbers,omitempty"`
	ClosedPRNumbers   []int  `json:"closed_pr_numbers,omitempty"`
	MergedPRNumbers   []int  `json:"merged_pr_numbers,omitempty"`
	CompensatedCount  int    `json:"compensated_count"`
	MovedIssueToDone  bool   `json:"moved_issue_to_done"`
	RecordedCommentID int64  `json:"recorded_comment_id,omitempty"`
	Summary           string `json:"summary,omitempty"`
}

// RecordTrackerReceiptInput performs a keyed itsaplan upsert or proposal decision.
type RecordTrackerReceiptInput struct {
	Kind             string         `json:"kind"`
	ProjectKey       string         `json:"project_key,omitempty"`
	IssueID          int64          `json:"issue_id,omitempty"`
	LogicalKey       string         `json:"logical_key"`
	Title            string         `json:"title,omitempty"`
	Body             string         `json:"body,omitempty"`
	Status           string         `json:"status,omitempty"`
	RunID            string         `json:"run_id,omitempty"`
	TurnID           string         `json:"turn_id,omitempty"`
	Summary          string         `json:"summary,omitempty"`
	Decision         string         `json:"decision,omitempty"`
	Choice           string         `json:"choice,omitempty"`
	IdempotencyKey   string         `json:"idempotency_key,omitempty"`
	ExpectedRevision *int           `json:"expected_revision,omitempty"`
	AdoptIssueID     *int64         `json:"adopt_issue_id,omitempty"`
	Choices          []string       `json:"choices,omitempty"`
	Metadata         map[string]any `json:"metadata,omitempty"`
}

// RecordTrackerReceiptResult is the compact keyed upsert receipt.
type RecordTrackerReceiptResult struct {
	ID        int64  `json:"id"`
	CommentID int64  `json:"comment_id,omitempty"`
	Revision  int    `json:"revision"`
	Created   bool   `json:"created"`
	Decided   bool   `json:"decided,omitempty"`
	Decision  string `json:"decision,omitempty"`
}

// CanaryProbeInput configures the guarded push canary for author-apply.
type CanaryProbeInput struct {
	ProbeID    string `json:"probe_id"`
	Repository string `json:"repository"`
	ParentSHA  string `json:"parent_sha"`
	Phase      string `json:"phase"` // "full", "publish", or "cleanup"
}

// CanaryProbeResult is the compact receipt of one guarded-push canary probe.
type CanaryProbeResult struct {
	ProbeID   string `json:"probe_id"`
	Ref       string `json:"ref"`
	CommitSHA string `json:"commit_sha,omitempty"`
	Phase     string `json:"phase"`
	Published bool   `json:"published,omitempty"`
	CleanedUp bool   `json:"cleaned_up,omitempty"`
}

// --- External Interfaces for author-apply -----------------------------------

// AuthorArtifactsStore fetches turn manifests/blobs and manages candidate_review_v1
// and work-item stop_generation/intent state on factory-artifacts.
type AuthorArtifactsStore interface {
	PutInput(ctx context.Context, turnID, name string, data []byte, contentType string) (activities.InputRef, error)
	PutBlob(ctx context.Context, turnID, name string, data []byte, contentType string) (string, error)
	GetBlob(ctx context.Context, turnID, name string) ([]byte, string, error)
	SaveReviewCandidate(ctx context.Context, cand review.CandidateReview) error
}

// IssueDetail summarizes an itsaplan issue and its comments/blockers for
// StageAuthorInputs and live HOME-1741-1 blocker admission.
type IssueDetail struct {
	ID          int64
	Identifier  string
	Title       string
	Description string
	Comments    []IssueComment // newest first
	Blockers    []BlockerInfo
}

// IssueComment is one comment on an itsaplan issue.
type IssueComment struct {
	Author    string
	Body      string
	CreatedAt string
}

// IssueReader is optionally implemented by KeyedTrackerClient (such as
// ItsaplanClient) to fetch live issue details, comments, and blockers.
type IssueReader interface {
	GetIssue(ctx context.Context, issueID int64) (*IssueDetail, error)
	GetIssueDetail(ctx context.Context, issueID int64) (*IssueDetail, error)
}

// IssueCompleter is optionally implemented by KeyedTrackerClient (such as
// ItsaplanClient) to move a merged work item to Done and clear its delegate.
type IssueCompleter interface {
	CompleteIssue(ctx context.Context, projectKey string, issueID int64) error
}

// OpenPullLister is optionally implemented by AuthorGitHubClient (such as
// HTTPGitHubClient) to list live open PRs for HOME-1741-1 blocker admission.
type OpenPullLister interface {
	ListOpenPullRequests(ctx context.Context, owner, repo string) ([]OpenPullSummary, error)
}

// WorkItemFencingClient talks to /internal/v1/work-items/* on factory-artifacts.
type WorkItemFencingClient interface {
	StopWorkItem(ctx context.Context, workItemKey string) (WorkItemGenerationRecord, error)
	ReserveWriteIntent(ctx context.Context, workItemKey string, req ReserveIntentRequest) (WriteIntentRecord, bool, error)
	SettleWriteIntent(ctx context.Context, workItemKey, intentID string, req SettleIntentRequest) (WriteIntentRecord, error)
	GetWorkItemState(ctx context.Context, workItemKey string) (WorkItemStateRecord, error)
}

// PullRequestRecord summarizes a GitHub PR returned by AuthorGitHubClient.
type PullRequestRecord struct {
	Number              int
	NodeID              string
	URL                 string
	Title               string
	Body                string
	State               string
	Merged              bool
	HeadRef             string
	HeadSHA             string
	BaseRef             string
	BaseSHA             string
	InMergeQueue        bool
	RequiredChecksGreen bool   // GitHub accepts the head for the merge queue
	MergeUnknown        bool   // GitHub did not compute yet whether the head merges
	Conflict            bool   // the head does not merge with its base branch
	Held                bool   // only a person can move the PR: it is a draft, or somebody holds it
	OtherCommits        bool   // the branch has a commit that is not of the factory
	FailedChecks        string // each required check that failed on the head
	FeedbackSummary     string // the changes that a writer asked for on the head
	RemovalReason       string
	RemovalCIFailure    bool
	RemovalAt           time.Time
}

// AuthorGitHubClient encapsulates scoped GitHub API operations for author-apply
// (separate from the mTLS+Basic push-guard Git transport).
type AuthorGitHubClient interface {
	GetPullRequest(ctx context.Context, owner, repo string, number int) (*PullRequestRecord, error)
	FindOpenPullRequestByBranch(ctx context.Context, owner, repo, branch string) (*PullRequestRecord, error)
	CreatePullRequest(ctx context.Context, owner, repo, title, body, headBranch, baseBranch string) (*PullRequestRecord, error)
	UpdatePullRequest(ctx context.Context, owner, repo string, number int, title, body string) (*PullRequestRecord, error)
	CommentPullRequest(ctx context.Context, owner, repo string, number int, body string) (int64, error)
	ClosePullRequest(ctx context.Context, owner, repo string, number int) error
	EnqueuePullRequest(ctx context.Context, owner, repo, prNodeID, expectedHeadSHA, baseBranch string) (string, error)
	DequeuePullRequest(ctx context.Context, owner, repo, prNodeID string) error
	GetRefSHA(ctx context.Context, owner, repo, ref string) (string, error)
}

// GuardedPusher pushes verified bare-repo commits strictly through factory-push-guard.
type GuardedPusher interface {
	PushBareRepo(ctx context.Context, req GuardedPushRequest) error
	DeleteRef(ctx context.Context, req GuardedDeleteRefRequest) error
}

// TokenSource returns short-lived installation tokens for a repository.
type TokenSource interface {
	Token(ctx context.Context, repository string) (string, error)
}
