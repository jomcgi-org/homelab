// Package review implements Factory v2's review-apply Temporal activities,
// authoritative GitHub reread/publish/shadow-diff logic, candidate_review_v1
// basis hashing and exact-basis reuse verification, FACT-10 bundle/coverage
// verification, FACT-11 exact-head/human-gate/authorApproved policy,
// HOME-1519-1..3 round classification, HOME-121-1 Semgrep evaluation, and
// model-verifier sidecar corroboration.
package review

import (
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
)

// Review verdicts produced by review-apply.
const (
	VerdictApproved         = "approved"
	VerdictChangesRequested = "changes_requested"
	VerdictWaitingCI        = "waiting_ci"
	VerdictWaitingHumanGate = "waiting_human_gate"
	VerdictSuperseded       = "superseded"
	VerdictAuthorApproved   = "author_approved"
	VerdictNoReport         = "no_report" // no turn gave a complete report
)

// GitHub check run conclusions (never neutral or skipped).
const (
	ConclusionSuccess   = "success"
	ConclusionFailure   = "failure"
	ConclusionCancelled = "cancelled"
)

// PrepareReview actions returned to PRReviewWorkflow.
const (
	ActionReview         = "review"
	ActionReuse          = "reuse"
	ActionAuthorApproved = "author_approved"
	ActionSkipClosed     = "skip_closed"
	ActionSkipDraft      = "skip_draft"
	ActionSkipScope      = "skip_scope"
	ActionSplit          = "split"
	ActionSuperseded     = "superseded"
)

// Finding severities matching v1 semantics.
const (
	SeverityCritical = "critical"
	SeverityHigh     = "high"
	SeverityMedium   = "medium"
	SeverityLow      = "low"
)

// Finding kinds.
const (
	KindDefect   = "defect"
	KindHold     = "hold"
	KindEvidence = "evidence"
)

// Finding statuses in previous-round accounting.
const (
	StatusFixed     = "fixed"
	StatusJustified = "justified"
	StatusOpen      = "open"
)

// Service-owned finding IDs.
const (
	HumanGateFindingID = "human-gate"
	SemgrepFindingID   = "semgrep:unverified"
	ModelFindingPrefix = "model:"
	AuthorApprovedNote = "Review skipped: author approves"
	DefaultCheckName   = "factory review"
	DefaultCheckApp    = "jomcgi-factory-review" // the slug of the reviewer App
)

// PublishAttempts is the number of attempts that VerifyAndPublishReview gets.
const PublishAttempts = 3

// Round classes (HOME-1519-1..3).
const (
	RoundPersistent = "persistent"
	RoundReopened   = "reopened"
	RoundNew        = "new"
	RoundLate       = "late"
	RoundMissed     = "missed"
	RoundRebase     = "rebase"
	RoundUnknown    = "unknown"
)

// --- Compact Activity Payloads (< 4 KiB, payloadguard-safe) -----------------

// PrepareReviewInput requests an authoritative GitHub reread, policy/gate
// evaluation, and candidate_review_v1 lookup on review-apply.
type PrepareReviewInput struct {
	Owner                string `json:"owner"`
	Repo                 string `json:"repo"`
	PRNumber             int    `json:"pr_number"`
	ExpectedHeadSHA      string `json:"expected_head_sha,omitempty"`
	TurnID               string `json:"turn_id"`
	ReviewRound          int    `json:"review_round"`
	ShadowMode           bool   `json:"shadow_mode,omitempty"`
	PoolKey              string `json:"pool_key,omitempty"`
	Binding              string `json:"binding,omitempty"`
	ReviewerRole         string `json:"reviewer_role,omitempty"`
	ReviewerAtespace     string `json:"reviewer_atespace,omitempty"`
	ReviewerTemplate     string `json:"reviewer_template,omitempty"`
	ReviewerModel        string `json:"reviewer_model,omitempty"`
	ReviewerCLI          string `json:"reviewer_cli,omitempty"`
	LastReviewedHeadSHA  string `json:"last_reviewed_head_sha,omitempty"`
	FirstReviewedHeadSHA string `json:"first_reviewed_head_sha,omitempty"`
	MergeGroupHead       string `json:"merge_group_head,omitempty"`
	// EarlierGroups are merge groups that asked for their check before it.
	EarlierGroups []string `json:"earlier_groups,omitempty"`
	// RejectedReviewID is a stored review that VerifyAndPublishReview rejected.
	RejectedReviewID string `json:"rejected_review_id,omitempty"`
	// TurnBasisHash is the basis of a finished turn that the run still has to
	// publish. That turn keeps its reviewer when the quota changes.
	TurnBasisHash string `json:"turn_basis_hash,omitempty"`
	// Coverage is the record of the last verified turn. It lets a later head need
	// fewer reads.
	Coverage *CoverageRef `json:"coverage,omitempty"`
}

// CoverageRef names a CoverageRecord on factory-artifacts. VerifyAndPublishReview
// makes it. The digest proves the bytes, because an actor can write blobs on its
// own turn.
type CoverageRef struct {
	TurnID  string `json:"turn_id"`
	Name    string `json:"name"`
	SHA256  string `json:"sha256"`
	HeadSHA string `json:"head_sha"`
}

// ResidentTurn asks for a turn in a reviewer actor that stays for the next head.
type ResidentTurn struct {
	Pool     string `json:"pool"`
	Template string `json:"template"`
	// Topics is the JSON of the session-mesh topics that the harness claims.
	Topics string `json:"topics,omitempty"`
	// SessionID is the session of the last verified turn. It is set when the turn
	// can resume that session and read only what changed since then. TargetFiles
	// then has these files.
	SessionID string `json:"session_id,omitempty"`
}

// PrepareReviewResult is the compact (< 4 KiB) receipt returned by PrepareReview.
// It strictly omits raw PR body, diff, and prompt text so Temporal history stays
// payloadguard-compliant.
type PrepareReviewResult struct {
	// GoalDigest is empty when the issue needs no model turn.
	GoalDigest string `json:"goal_digest,omitempty"`
	Action     string `json:"action"`

	Owner    string `json:"owner"`
	Repo     string `json:"repo"`
	PRNumber int    `json:"pr_number"`

	HeadSHA   string `json:"head_sha"`
	BaseRef   string `json:"base_ref,omitempty"`
	BaseSHA   string `json:"base_sha,omitempty"`
	MergeBase string `json:"merge_base,omitempty"`
	TreeSHA   string `json:"tree_sha,omitempty"`
	HeadRef   string `json:"head_ref,omitempty"`
	HeadRepo  string `json:"head_repo,omitempty"`
	Author    string `json:"author,omitempty"`
	AuthorApp string `json:"author_app,omitempty"`
	Draft     bool   `json:"draft,omitempty"`
	Closed    bool   `json:"closed,omitempty"`
	// UpdatedAt is the time of the last change that the read shows.
	UpdatedAt time.Time `json:"updated_at,omitzero"`

	BasisHash           string `json:"basis_hash,omitempty"`
	RulesDigest         string `json:"rules_digest,omitempty"`
	InvariantBaseDigest string `json:"invariant_base_digest,omitempty"`
	RoundPhase          string `json:"round_phase,omitempty"`

	HumanGateNeeded      bool     `json:"human_gate_needed,omitempty"`
	HumanGatePaths       []string `json:"human_gate_paths,omitempty"`
	HumanGateLabels      []string `json:"human_gate_labels,omitempty"`
	HumanGateCleared     bool     `json:"human_gate_cleared,omitempty"`
	SharedHead           bool     `json:"shared_head,omitempty"`
	JoeExactHeadApproved bool     `json:"joe_exact_head_approved,omitempty"`
	JoeApprover          string   `json:"joe_approver,omitempty"`
	AuthorApproved       bool     `json:"author_approved,omitempty"`
	AuthorApprovedReason string   `json:"author_approved_reason,omitempty"`

	RequiredChecksGreen bool `json:"required_checks_green,omitempty"`
	// PendingRequiredChecks are the checks that the turn waits for. It has no
	// pr-checks when CandidateCIAttestationID names a record of its pass.
	PendingRequiredChecks    []string `json:"pending_required_checks,omitempty"`
	CandidateCIAttestationID string   `json:"candidate_ci_attestation_id,omitempty"`
	MergeGroupActive         bool     `json:"merge_group_active,omitempty"`
	MergeGroupHeadSHA        string   `json:"merge_group_head_sha,omitempty"`

	SemgrepVerified          bool   `json:"semgrep_verified,omitempty"`
	SemgrepDigest            string `json:"semgrep_digest,omitempty"`
	SemgrepUnavailableReason string `json:"semgrep_unavailable_reason,omitempty"`

	// Passes: the head, or one of its merge groups, has a passing review check.
	// It is false in shadow mode.
	Passes bool `json:"passes,omitempty"`

	// QuotaRetryAt is when a code or goal turn can start. Zero: now.
	QuotaRetryAt time.Time `json:"quota_retry_at,omitzero"`

	CandidateReused       bool   `json:"candidate_reused,omitempty"`
	ReusedCandidateID     string `json:"reused_candidate_id,omitempty"`
	CandidateRejectReason string `json:"candidate_reject_reason,omitempty"`

	StagedInputs []activities.InputRef `json:"staged_inputs,omitempty"`
	// TargetFiles is empty when the list does not fit into a payload.
	TargetFiles      []string `json:"target_files,omitempty"`
	PromptInputName  string   `json:"prompt_input_name,omitempty"`
	ReviewerAtespace string   `json:"reviewer_atespace,omitempty"`
	ReviewerTemplate string   `json:"reviewer_template,omitempty"`
	ReviewerPool     string   `json:"reviewer_pool,omitempty"`
	ReviewerModel    string   `json:"reviewer_model,omitempty"`
	ReviewerCLI      string   `json:"reviewer_cli,omitempty"`

	// Resident is nil for a turn in an actor of its own.
	Resident *ResidentTurn `json:"resident,omitempty"`
}

// StageReviewInputsInput requests staging the PR-independent prompt.md
// artifact into factory-artifacts for an already-reserved turn grant.
type StageReviewInputsInput struct {
	GoalDigest      string `json:"goal_digest,omitempty"`
	Owner           string `json:"owner"`
	Repo            string `json:"repo"`
	PRNumber        int    `json:"pr_number"`
	ExpectedHeadSHA string `json:"expected_head_sha,omitempty"`
	TurnID          string `json:"turn_id"`

	Binding             string `json:"binding,omitempty"`
	ReviewerRole        string `json:"reviewer_role,omitempty"`
	ReviewerModel       string `json:"reviewer_model,omitempty"`
	ReviewerCLI         string `json:"reviewer_cli,omitempty"`
	ReviewerAtespace    string `json:"reviewer_atespace,omitempty"`
	InvariantBaseDigest string `json:"invariant_base_digest,omitempty"`

	// Resident says that the harness keeps the actor on session-mesh. Request is the
	// number of the turn on its grant, and 0 or 1 is the first one.
	Resident bool `json:"resident,omitempty"`
	Request  int  `json:"request,omitempty"`
	// Coverage asks for a turn that reads only what changed since that record.
	// The first turn of an actor then also gets the archived session.
	Coverage *CoverageRef `json:"coverage,omitempty"`
}

// StageReviewInputsResult is the compact (< 2 KiB) receipt returned by StageReviewInputs.
type StageReviewInputsResult struct {
	HeadSHA string `json:"head_sha,omitempty"`
	// BasisHash and RulesDigest are about the prompt. The PR can change after
	// PrepareReview read it.
	BasisHash   string `json:"basis_hash,omitempty"`
	RulesDigest string `json:"rules_digest,omitempty"`
	Superseded  bool   `json:"superseded,omitempty"`
	// QuotaRetryAt is when the turn can start. Zero: now. The turn can wait two
	// hours for its slot, so PrepareReview read an older quota.
	QuotaRetryAt    time.Time             `json:"quota_retry_at,omitzero"`
	StagedInputs    []activities.InputRef `json:"staged_inputs,omitempty"`
	PromptInputName string                `json:"prompt_input_name,omitempty"`
	// Coverage is the record that the prompt builds on. Without it the reviewer
	// must read each file of the PR.
	Coverage *CoverageRef `json:"coverage,omitempty"`
}

// VerifyAndPublishInput requests FACT-10 bundle verification, model-verifier
// sidecar checks, FACT-11 exact-head reread, and either shadow-diff recording
// (ShadowMode == true) or authoritative GitHub check/comment publication.
type VerifyAndPublishInput struct {
	GoalDigest           string   `json:"goal_digest,omitempty"`
	GoalTurnID           string   `json:"goal_turn_id,omitempty"`
	GoalManifestSHA256   string   `json:"goal_manifest_sha256,omitempty"`
	Owner                string   `json:"owner"`
	Repo                 string   `json:"repo"`
	PRNumber             int      `json:"pr_number"`
	ExpectedHeadSHA      string   `json:"expected_head_sha"`
	TurnID               string   `json:"turn_id"`
	ReviewRound          int      `json:"review_round"`
	ShadowMode           bool     `json:"shadow_mode,omitempty"`
	Binding              string   `json:"binding,omitempty"`
	PoolKey              string   `json:"pool_key,omitempty"`
	BasisHash            string   `json:"basis_hash,omitempty"`
	RulesDigest          string   `json:"rules_digest,omitempty"`
	InvariantBaseDigest  string   `json:"invariant_base_digest,omitempty"`
	CandidateReused      bool     `json:"candidate_reused,omitempty"`
	ReusedCandidateID    string   `json:"reused_candidate_id,omitempty"`
	AuthorApproved       bool     `json:"author_approved,omitempty"`
	AuthorApprovedReason string   `json:"author_approved_reason,omitempty"`
	ManifestKey          string   `json:"manifest_key,omitempty"`
	ManifestSHA256       string   `json:"manifest_sha256,omitempty"`
	TurnOutcome          string   `json:"turn_outcome,omitempty"`
	ReviewerModel        string   `json:"reviewer_model,omitempty"`
	ReviewerCLI          string   `json:"reviewer_cli,omitempty"`
	ReviewerRole         string   `json:"reviewer_role,omitempty"`
	LastReviewedHeadSHA  string   `json:"last_reviewed_head_sha,omitempty"`
	FirstReviewedHeadSHA string   `json:"first_reviewed_head_sha,omitempty"`
	MergeGroupHead       string   `json:"merge_group_head,omitempty"`
	EarlierGroups        []string `json:"earlier_groups,omitempty"`
	PriorBlockingIDs     []string `json:"prior_blocking_ids,omitempty"`
	ClearedFindingIDs    []string `json:"cleared_finding_ids,omitempty"`

	// NoReport says why the last turns for this input gave no report. It makes
	// the check say so, and names the time of the next turn.
	NoReport   string    `json:"no_report,omitempty"`
	NextTurnAt time.Time `json:"next_turn_at,omitzero"`

	// Split asks for a failing check without a turn. The activity checks the size again.
	Split bool `json:"split,omitempty"`

	// GateOnly publishes no review. The check fails when the PR needs a person
	// now. Otherwise the activity writes nothing and gives no verdict.
	GateOnly bool `json:"gate_only,omitempty"`

	// Resident asks for a coverage record, for the next head. Coverage is the
	// record that the turn built on.
	Resident bool         `json:"resident,omitempty"`
	Coverage *CoverageRef `json:"coverage,omitempty"`

	// PendingGates are gates of this process that did not pass. They hold the
	// verdict as a required check does, and no check run on GitHub can clear
	// them. The workflow never sets them.
	PendingGates []string `json:"-"`
}

// VerifyAndPublishResult is the compact (< 4 KiB) receipt returned by VerifyAndPublishReview.
type VerifyAndPublishResult struct {
	// Split means the current diff exceeded the budget, even if it fit at preparation.
	Split bool `json:"split,omitempty"`

	HeadSHA    string `json:"head_sha"`
	Verdict    string `json:"verdict"`
	Conclusion string `json:"conclusion"`

	Superseded     bool      `json:"superseded,omitempty"`
	CurrentHeadSHA string    `json:"current_head_sha,omitempty"`
	UpdatedAt      time.Time `json:"updated_at,omitzero"`

	ShadowMode                    bool           `json:"shadow_mode,omitempty"`
	ShadowDiffID                  string         `json:"shadow_diff_id,omitempty"`
	ShadowParityMatch             bool           `json:"shadow_parity_match,omitempty"`
	PublishedCheckRunID           int64          `json:"published_check_run_id,omitempty"`
	PublishedMergeGroupCheckRunID int64          `json:"published_merge_group_check_run_id,omitempty"`
	PublishedCommentID            int64          `json:"published_comment_id,omitempty"`
	ObservedWouldBlockCount       int            `json:"observed_would_block_count,omitempty"`
	ObservedWouldBlockIDs         []string       `json:"observed_would_block_ids,omitempty"`
	BlockingCount                 int            `json:"blocking_count,omitempty"`
	HumanGatePending              bool           `json:"human_gate_pending,omitempty"`
	RequiredChecksGreen           bool           `json:"required_checks_green,omitempty"`
	SemgrepVerified               bool           `json:"semgrep_verified,omitempty"`
	ModelVerifierPassed           bool           `json:"model_verifier_passed,omitempty"`
	RoundBlockers                 []RoundBlocker `json:"round_blockers,omitempty"`
	BlockingIDs                   []string       `json:"blocking_ids,omitempty"`
	CandidateSaved                bool           `json:"candidate_saved,omitempty"`
	Coverage                      *CoverageRef   `json:"coverage,omitempty"`
}

// --- Domain Types -----------------------------------------------------------

// Finding represents one code-review or service-enforced finding.
type Finding struct {
	ID              string `json:"id"`
	Severity        string `json:"severity"`
	Path            string `json:"path,omitempty"`
	Line            int    `json:"line,omitempty"`
	StartLine       int    `json:"start_line,omitempty"`
	Title           string `json:"title"`
	Detail          string `json:"detail,omitempty"`
	Unconfirmed     string `json:"unconfirmed,omitempty"`
	Defer           bool   `json:"defer,omitempty"`
	Earlier         bool   `json:"earlier,omitempty"`
	Cause           string `json:"cause,omitempty"`
	Kind            string `json:"kind,omitempty"`
	LiveOnly        bool   `json:"live_only,omitempty"`
	RolloutEvidence string `json:"rollout_evidence,omitempty"`
	RolloutCheck    string `json:"rollout_check,omitempty"`
	DecisionOption  string `json:"decision_option,omitempty"`
	Verdict         string `json:"-"`
	Advisory        bool   `json:"-"`
}

// IsBlocking reports whether f blocks a clean pass under v1/v2 severity rules
// (critical, high, or medium non-deferred; low never blocks).
func (f Finding) IsBlocking() bool {
	if f.Defer || f.Advisory {
		return false
	}
	switch f.Severity {
	case SeverityCritical, SeverityHigh, SeverityMedium:
		return true
	default:
		return false
	}
}

// PreviousAccount records how the reviewer accounted for an earlier finding.
type PreviousAccount struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Note   string `json:"note,omitempty"`
}

// ModelRun records one TLA+ / Everystate model-checker run.
type ModelRun struct {
	Head      string `json:"head"`
	Mode      string `json:"mode"`
	Config    string `json:"config"`
	Input     string `json:"input,omitempty"`
	Status    string `json:"status,omitempty"`
	Invariant string `json:"invariant,omitempty"`
	Trace     string `json:"trace,omitempty"`
}

// ReviewReport is the structured findings report parsed from result.json.
// Any agent-declared verdict or closure_eligible field is intentionally ignored.
type ReviewReport struct {
	Summary        string            `json:"summary"`
	Findings       []Finding         `json:"findings"`
	Previous       []PreviousAccount `json:"previous,omitempty"`
	ModelRuns      []ModelRun        `json:"model_runs,omitempty"`
	SimulationHead string            `json:"simulation_head,omitempty"`
	Activation     string            `json:"activation,omitempty"`
}

// CoverageReport matches turn-agent's coverage.json contract (FACT-10).
// Any child-reported closure_eligible field carries zero authority.
type CoverageReport struct {
	Status          string   `json:"status"`
	TargetFiles     []string `json:"target_files"`
	InspectedFiles  []string `json:"inspected_files"`
	SkippedFiles    []string `json:"skipped_files"`
	ToolsExecuted   []string `json:"tools_executed"`
	DegradedReasons []string `json:"degraded_reasons"`
	ClosureEligible bool     `json:"closure_eligible,omitempty"`
}

// ArtifactEntry describes one uploaded blob inside manifest.json.
type ArtifactEntry struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// TurnManifest matches turn-agent's committed manifest.json contract.
type TurnManifest struct {
	PreBundle struct {
		Status string `json:"status"`
	} `json:"pre_bundle,omitzero"`
	TurnID           string          `json:"turn_id"`
	Role             string          `json:"role"`
	CLI              string          `json:"cli"`
	SessionID        string          `json:"session_id,omitempty"`
	BaseSHA          string          `json:"base_sha,omitempty"`
	HeadSHA          string          `json:"head_sha,omitempty"`
	TreeSHA          string          `json:"tree_sha,omitempty"`
	ExitCode         int             `json:"exit_code"`
	TimedOut         bool            `json:"timed_out,omitempty"`
	Aborted          bool            `json:"aborted,omitempty"`
	SessionArchived  bool            `json:"session_archived"`
	HandoffBriefUsed bool            `json:"handoff_brief_used"`
	FallbackReason   string          `json:"fallback_reason,omitempty"`
	Artifacts        []ArtifactEntry `json:"artifacts"`
}

// TurnResult matches turn-agent's result.json contract.
type TurnResult struct {
	TurnID    string `json:"turn_id"`
	Role      string `json:"role"`
	CLI       string `json:"cli"`
	Status    string `json:"status"`
	ExitCode  int    `json:"exit_code"`
	TimedOut  bool   `json:"timed_out,omitempty"`
	FinalText string `json:"final_text,omitempty"`
	Error     string `json:"error,omitempty"`
	BaseSHA   string `json:"base_sha,omitempty"`
	HeadSHA   string `json:"head_sha,omitempty"`
	TreeSHA   string `json:"tree_sha,omitempty"`
}

// CandidateReview is the full candidate_review_v1 record persisted on factory-artifacts.
// It stores code-review findings only — NEVER verdicts or approvals.
type CandidateReview struct {
	CandidateID      string     `json:"candidate_id"`
	BasisHash        string     `json:"basis_hash"`
	Repository       string     `json:"repository"`
	AuthorApp        string     `json:"author_app"`
	Branch           string     `json:"branch"`
	CommitSHA        string     `json:"commit_sha"`
	TreeSHA          string     `json:"tree_sha"`
	MergeBase        string     `json:"merge_base"`
	RulesDigest      string     `json:"rules_digest"`
	InvariantDigest  string     `json:"invariant_digest"`
	CoverageStatus   string     `json:"coverage_status"`
	CoverageComplete bool       `json:"coverage_complete"`
	UnresolvedHold   bool       `json:"unresolved_hold"`
	FindingsBlobKey  string     `json:"findings_blob_key,omitempty"`
	FindingsSHA256   string     `json:"findings_sha256,omitempty"`
	Findings         []Finding  `json:"findings,omitempty"`
	ModelRuns        []ModelRun `json:"model_runs,omitempty"`
	// Previous is what the reviewer said about the findings of the last head.
	Previous  []PreviousAccount `json:"previous,omitempty"`
	CreatedAt time.Time         `json:"created_at,omitempty"`
}

// id names one review. A resident actor writes the reports of several heads under
// one turn ID, each in the directory of its wake.
func (c CandidateReview) id() string {
	if key := strings.TrimSpace(c.FindingsBlobKey); key != "" && key != "result.json" {
		return c.CandidateID + "/" + key
	}
	return c.CandidateID
}

// RoundBlocker classifies one blocking finding on a later head (HOME-1519-1..3).
type RoundBlocker struct {
	ID    string `json:"id"`
	Class string `json:"class"`
	Goal  bool   `json:"goal,omitempty"`
}

// RoundRecord captures observe-only round classification facts (HOME-1519).
type RoundRecord struct {
	Head        string         `json:"head"`
	FirstHead   string         `json:"first_head,omitempty"`
	FirstDigest string         `json:"first_digest,omitempty"`
	Later       bool           `json:"later,omitempty"`
	Rebase      bool           `json:"rebase,omitempty"`
	Blockers    []RoundBlocker `json:"blockers,omitempty"`
	Partial     bool           `json:"partial,omitempty"`
}

// PullRequest is the authoritative PR state read directly from GitHub.
type PullRequest struct {
	Number    int
	Title     string
	Body      string
	State     string
	Draft     bool
	Author    string
	AuthorApp string
	BaseRef   string
	BaseSHA   string
	HeadRef   string
	HeadSHA   string
	HeadRepo  string
	Labels    []string
	UpdatedAt time.Time
}

// Closed reports whether the PR is closed or merged.
func (p PullRequest) Closed() bool {
	return p.State == "closed" || p.State == "merged"
}

// PullRequestFile is one changed file in a PR.
type PullRequestFile struct {
	Path         string
	PreviousPath string
	Status       string
	Additions    int
	Deletions    int
	SHA          string
	Patch        string
}

// Comment is one PR conversation comment.
type Comment struct {
	ID          int64
	Author      string
	AuthorAppID int64
	Body        string
	UpdatedAt   string
	Editor      string
}

// PullRequestReview is one GitHub pull request review submission.
type PullRequestReview struct {
	ID          int64
	NodeID      string
	Author      string
	State       string
	CommitSHA   string
	Body        string
	SubmittedAt time.Time
}

// Commit is one commit on a PR.
type Commit struct {
	SHA         string
	AuthorEmail string
	AuthorLogin string
	Message     string
}

// CheckRun is one GitHub check run on a commit.
type CheckRun struct {
	ID         int64
	Name       string
	AppID      int64
	AppSlug    string // the App that made the check run; empty for a status
	ExternalID string
	HeadSHA    string
	Status     string
	Conclusion string
	Title      string
	Summary    string
	Text       string
	URL        string
	IsStatus   bool
}

// CommitComparison is the GitHub compare result between base and head.
type CommitComparison struct {
	Status    string
	MergeBase string
	Merged    bool
	Files     []PullRequestFile
}

// RefActivity is one GitHub branch activity entry (used for authorApproved proof).
type RefActivity struct {
	Ref        string
	Type       string
	Before     string
	After      string
	ActorLogin string
}

// CheckRunWrite is the payload for creating a GitHub check run.
type CheckRunWrite struct {
	Name        string     `json:"name"`
	HeadSHA     string     `json:"head_sha"`
	ExternalID  string     `json:"external_id,omitempty"`
	Status      string     `json:"status"`
	Conclusion  string     `json:"conclusion,omitempty"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
	Title       string     `json:"title,omitempty"`
	Summary     string     `json:"summary,omitempty"`
	Text        string     `json:"text,omitempty"`
}

// CommentWrite is the payload for posting/updating a PR review comment.
type CommentWrite struct {
	Marker string
	Body   string
}

// ModelVerifyRequest is sent to the loopback model-verifier sidecar.
type ModelVerifyRequest struct {
	Head   string            `json:"Head"`
	Mode   string            `json:"Mode"`
	Config string            `json:"Config"`
	Input  string            `json:"Input"` // the sidecar needs the key
	Blobs  map[string][]byte `json:"Blobs"`
}

// ModelVerifyReceipt is returned by the loopback model-verifier sidecar.
type ModelVerifyReceipt struct {
	Head      string `json:"head"`
	Mode      string `json:"mode"`
	Config    string `json:"config"`
	Input     string `json:"input,omitempty"`
	Status    string `json:"status"`
	Invariant string `json:"invariant,omitempty"`
	Trace     string `json:"trace,omitempty"`
}

// ShadowFieldDifference records one field mismatch between v1 and v2 in shadow mode.
type ShadowFieldDifference struct {
	Field   string `json:"field"`
	V1Value string `json:"v1_value"`
	V2Value string `json:"v2_value"`
}

// ShadowDiffRecord is persisted to POST /internal/v1/review/shadow-diffs.
// It uses "differences" (never "diff") to remain safe under payloadguard.
type ShadowDiffRecord struct {
	Repository       string                  `json:"repository"`
	PRNumber         int                     `json:"pr_number"`
	HeadSHA          string                  `json:"head_sha"`
	BasisHash        string                  `json:"basis_hash,omitempty"`
	V1Verdict        string                  `json:"v1_verdict,omitempty"`
	V2Verdict        string                  `json:"v2_verdict"`
	V1Conclusion     string                  `json:"v1_conclusion,omitempty"`
	V2Conclusion     string                  `json:"v2_conclusion"`
	V1BlockingCount  int                     `json:"v1_blocking_count,omitempty"`
	V2BlockingCount  int                     `json:"v2_blocking_count,omitempty"`
	V1HumanGate      bool                    `json:"v1_human_gate,omitempty"`
	V2HumanGate      bool                    `json:"v2_human_gate,omitempty"`
	SharedHead       bool                    `json:"shared_head,omitempty"`
	MergeGroupActive bool                    `json:"merge_group_active,omitempty"`
	RoundBlockers    []RoundBlocker          `json:"round_blockers,omitempty"`
	ParityMatch      bool                    `json:"parity_match"`
	Differences      []ShadowFieldDifference `json:"differences,omitempty"`
	RecordedAt       time.Time               `json:"recorded_at"`
}
