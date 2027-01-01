// Package outcome defines the internal Outcome Auditor API shared by the worker and artifacts.
package outcome

import (
	"encoding/json"
	"fmt"
	"time"
)

type Merge struct {
	NodeID              string    `json:"node_id"`
	Repo                string    `json:"repo"`
	Branch              string    `json:"branch"`
	PRNumber            int       `json:"pr_number"`
	MergeSHA            string    `json:"merge_sha"`
	IssueKey            string    `json:"issue_key"`
	AuthorLogin         string    `json:"author_login"`
	IsFactory           bool      `json:"is_factory"`
	MergedAt            time.Time `json:"merged_at"`
	ReviewRounds        *int      `json:"review_rounds"`
	CIFixRounds         *int      `json:"ci_fix_rounds"`
	StartToMergeSeconds *int64    `json:"start_to_merge_seconds"`
	RebaseRounds        *int      `json:"rebase_rounds"`
	CoderTokens         *int64    `json:"coder_tokens"`
	ReviewerTokens      *int64    `json:"reviewer_tokens"`
	RevertsPR           int       `json:"reverts_pr"`
	RevertsSHA          string    `json:"reverts_sha"`
}

type StepIn struct {
	StepInID   string    `json:"step_in_id"`
	Kind       string    `json:"kind"`
	IssueKey   string    `json:"issue_key"`
	PRNumber   int       `json:"pr_number"`
	Actor      string    `json:"actor"`
	OccurredAt time.Time `json:"occurred_at"`
}

type MergeBatch struct {
	Merges        []Merge   `json:"merges"`
	StepIns       []StepIn  `json:"step_ins"`
	SyncedThrough time.Time `json:"synced_through"`
}

type ScanBound struct {
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
}

type ScanPage struct {
	Found   []EscapeFinding `json:"found"`
	Next    time.Time       `json:"next"`
	NextSHA string          `json:"next_sha"`
	Done    bool            `json:"done"`
	Partial bool            `json:"partial"`
	At      time.Time       `json:"at"`
}

type ScanFailure struct {
	DeferOnly bool      `json:"defer_only,omitempty"`
	RetryAt   time.Time `json:"retry_at"`
}

// ArgoRelease is the live software-factory status with oldest deployment first.
type ArgoRelease struct {
	Synced  bool             `json:"synced"`
	Healthy bool             `json:"healthy"`
	History []ArgoDeployment `json:"history"`
}

type ArgoDeployment struct {
	Chart      string    `json:"chart"`
	Revision   string    `json:"revision"`
	DeployedAt time.Time `json:"deployed_at"`
}

type Transition struct {
	Action            string            `json:"action"`
	PR                MergedFixPR       `json:"pr"`
	FromState         string            `json:"from_state"`
	Reason            string            `json:"reason"`
	At                time.Time         `json:"at"`
	Revision          string            `json:"revision"`
	ExpectedWindowEnd time.Time         `json:"expected_window_end"`
	WindowEnd         time.Time         `json:"window_end"`
	Outcome           FixOutcome        `json:"outcome"`
	Before            MetricMeasurement `json:"before"`
	After             MetricMeasurement `json:"after"`
}

type PassState struct {
	LastRun      *time.Time           `json:"last_run"`
	Runs24h      int                  `json:"runs24h"`
	Runs7d       int                  `json:"runs7d"`
	Created24h   int                  `json:"created24h"`
	Created7d    int                  `json:"created7d"`
	Delegated24h int                  `json:"delegated24h"`
	Fingerprints map[string]time.Time `json:"fingerprints"`
}

type Proposal struct {
	Fingerprint string     `json:"fingerprint"`
	IssueKey    string     `json:"issue_key"`
	IssueID     int64      `json:"issue_id"`
	Disposition string     `json:"disposition"`
	Fix         *FixRecord `json:"fix"`
}

type PassRun struct {
	ShownEscapeKeys []string        `json:"shown_escape_keys,omitempty"`
	TurnID          string          `json:"turn_id"`
	PassName        string          `json:"pass_name"`
	Bucket          string          `json:"bucket"`
	Status          string          `json:"status"`
	SkipReason      string          `json:"skip_reason"`
	InputDigest     string          `json:"input_digest"`
	Evidence        json.RawMessage `json:"evidence"`
	Outcome         json.RawMessage `json:"outcome"`
	ItemsProcessed  int             `json:"items_processed"`
	ItemsCreated    int             `json:"items_created"`
	ItemsSkipped    int             `json:"items_skipped"`
	Proposals       []Proposal      `json:"proposals"`
	CreatedAt       time.Time       `json:"created_at"`
}

type Defect struct {
	Key      string `json:"key"`
	PRNumber int    `json:"pr_number"`
	MergeSHA string `json:"merge_sha"`
	EscapeFinding
}

type VerdictCount struct {
	State   string `json:"state"`
	Verdict string `json:"verdict"`
	Count   int    `json:"count"`
}

type FailedRun struct {
	PassName string `json:"pass_name"`
	Bucket   string `json:"bucket"`
	Status   string `json:"status"`
}

type Summary struct {
	SyncedThrough        *time.Time          `json:"synced_through"`
	EscapeWeeks          []EscapeWeekSummary `json:"escape_weeks"`
	EscapeRate           *float64            `json:"escape_rate"`
	DefectCounts         map[string]int      `json:"defect_counts"`
	ToJudge              []Defect            `json:"to_judge"`
	RecentDefects        []Defect            `json:"recent_defects"`
	StepIns7d            int                 `json:"step_ins_7d"`
	FactoryMerges7d      int                 `json:"factory_merges_7d"`
	StepInsPerMergedItem *float64            `json:"step_ins_per_merged_item"`
	FixVerdicts          []FixRecord         `json:"fix_verdicts"`
	VerdictCounts        []VerdictCount      `json:"verdict_counts"`
	FailedRuns           []FailedRun         `json:"failed_runs"`
	Reverts              []int               `json:"reverts"`
}

type EscapeFinding struct {
	NodeID    string    `json:"node_id"`
	Behaviour string    `json:"behaviour"`
	FixSHA    string    `json:"fix_sha"`
	FixedAt   time.Time `json:"fixed_at"`
	Subject   string    `json:"subject"`
	Paths     []string  `json:"paths"`
	Rule      string    `json:"rule"`
}

type DueEscapeScan struct {
	NodeID   string    `json:"node_id"`
	Repo     string    `json:"repo"`
	Branch   string    `json:"branch"`
	MergeSHA string    `json:"merge_sha"`
	IssueKey string    `json:"issue_key"`
	MergedAt time.Time `json:"merged_at"`
	Since    time.Time `json:"since"`
	SinceSHA string    `json:"since_sha"`
	Until    time.Time `json:"until"`
	Failures int       `json:"failures"`
}

const (
	EscapeWindow            = 14 * 24 * time.Hour
	EscapeLag               = 6 * time.Hour
	EscapeBackfill          = 35 * 24 * time.Hour
	EscapeJudgeWindow       = 24 * time.Hour
	EscapeFingerprintPrefix = "homelab:metrics:escape:"
	MaxEscapeFiles          = 60
	MaxEscapeFixes          = 20
	MaxEscapeFailures       = 6

	EscapeRuleCandidate       = "candidate"
	EscapeRuleRevert          = "revert"
	EscapeRuleSameIssue       = "same_issue"
	EscapeRulePlannedFollowUp = "planned_follow_up"

	EscapeStateCandidate   = "candidate"
	EscapeStateConfirmed   = "confirmed"
	EscapeStateUnconfirmed = "unconfirmed"
	EscapeStateRejected    = "rejected"
)

// EscapeKey formats the canonical defect key "{pr}-{behaviour}".
func EscapeKey(prNumber int, behaviour string) string {
	return fmt.Sprintf("%d-%s", prNumber, behaviour)
}

// DeriveEscapeState derives a defect's state (HOME-1520-2):
// non-candidates are rejected; candidates confirm ONLY when a replay-case
// proposal has been filed; unconfirmed only 24h after first shown to planner.
func DeriveEscapeState(rule string, replayProposalFiled bool, shownAt, now time.Time) string {
	switch {
	case rule != EscapeRuleCandidate:
		return EscapeStateRejected
	case replayProposalFiled:
		return EscapeStateConfirmed
	case shownAt.IsZero() || now.Sub(shownAt) < EscapeJudgeWindow:
		return EscapeStateCandidate
	default:
		return EscapeStateUnconfirmed
	}
}

// EscapeWeekCounts holds confirmed/unconfirmed/rejected counts for a complete merge week.
type EscapeWeekCounts struct {
	Confirmed   int `json:"confirmed"`
	Unconfirmed int `json:"unconfirmed"`
	Rejected    int `json:"rejected"`
}

// EscapeWeekSummary reports one UTC Monday merge week (HOME-1520-3).
// EscapedDefects and EscapeRate MUST remain nil until every merge in the week
// has a complete (non-partial) 14-day scan and zero candidates await judgment.
type EscapeWeekSummary struct {
	Week           string            `json:"week"`
	Merged         int               `json:"merged"`
	Scanned        int               `json:"scanned"`
	Partial        int               `json:"partial"`
	Pending        int               `json:"pending"`
	Complete       bool              `json:"complete"`
	FoundSoFar     int               `json:"found_so_far"`
	EscapedDefects *EscapeWeekCounts `json:"escaped_defects"`
	EscapeRate     *float64          `json:"escape_rate"`
}

// WeeklyMergeScanRecord summarizes one merged PR's 14-day scan completion and defects.
type WeeklyMergeScanRecord struct {
	MergedAt     time.Time `json:"merged_at"`
	ScanComplete bool      `json:"scan_complete"`
	Partial      bool      `json:"partial"`
	DefectStates []string  `json:"defect_states"`
}

// ComputeWeeklyEscapeSummary computes HOME-1520-3 week metrics, enforcing nil
// counts and rate whenever any merge is unscanned, partial, or has pending candidates.
func ComputeWeeklyEscapeSummary(week string, merges []WeeklyMergeScanRecord) EscapeWeekSummary {
	s := EscapeWeekSummary{
		Week:   week,
		Merged: len(merges),
	}
	var counts EscapeWeekCounts
	for _, m := range merges {
		if m.Partial {
			s.Partial++
		} else if m.ScanComplete {
			s.Scanned++
		}
		for _, st := range m.DefectStates {
			s.FoundSoFar++
			switch st {
			case EscapeStateCandidate:
				s.Pending++
			case EscapeStateConfirmed:
				counts.Confirmed++
			case EscapeStateUnconfirmed:
				counts.Unconfirmed++
			case EscapeStateRejected:
				counts.Rejected++
			}
		}
	}
	s.Complete = s.Merged > 0 && s.Scanned == s.Merged && s.Partial == 0 && s.Pending == 0
	if s.Complete {
		c := counts
		rate := float64(c.Confirmed) / float64(s.Merged)
		s.EscapedDefects = &c
		s.EscapeRate = &rate
	}
	return s
}

type FixOutcome struct {
	Verdict string `json:"verdict"`
	Reason  string `json:"reason"`
	Extend  bool   `json:"extend"`
}

type FixRecord struct {
	IssueKey       string     `json:"issue_key"`
	Project        string     `json:"project"`
	Fingerprint    string     `json:"fingerprint"`
	Metric         string     `json:"metric"`
	Cause          string     `json:"cause"`
	State          string     `json:"state"`
	IssueID        int64      `json:"issue_id"`
	Baseline       *float64   `json:"baseline"`
	BaselineSample int        `json:"baseline_sample"`
	BaselineFrom   time.Time  `json:"baseline_from"`
	BaselineTo     time.Time  `json:"baseline_to"`
	FiledAt        time.Time  `json:"filed_at"`
	PRNumber       int        `json:"pr_number"`
	MergeSHA       string     `json:"merge_sha"`
	MergedAt       time.Time  `json:"merged_at"`
	RolledOutAt    time.Time  `json:"rolled_out_at"`
	WindowEnd      time.Time  `json:"window_end"`
	LiveRevision   string     `json:"live_revision"`
	AfterValue     *float64   `json:"after_value"`
	AfterSample    int        `json:"after_sample"`
	Verdict        string     `json:"verdict"`
	Reason         string     `json:"reason"`
	DroppedReason  string     `json:"dropped_reason"`
	CommentedAt    *time.Time `json:"commented_at"`
}

type MetricMeasurement struct {
	Value  *float64 `json:"value"`
	Sample int      `json:"sample"`
}

type FixSettlementStatus struct {
	RevertedInWindow bool `json:"reverted_in_window"`
	RevertScanDone   bool `json:"revert_scan_done"`
	SupersededByPeer bool `json:"superseded_by_peer"`
	UnverifiedPeers  int  `json:"unverified_peers"`
}

type MergedFixPR struct {
	Number   int       `json:"number"`
	MergeSHA string    `json:"merge_sha"`
	MergedAt time.Time `json:"merged_at"`
}
