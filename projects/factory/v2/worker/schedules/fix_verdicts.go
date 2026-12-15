// invariant: HOME-1522-1
// invariant: HOME-1522-2
// invariant: HOME-1522-3
// invariant: HOME-1522-4
package schedules

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Fix verdicts (HOME-1522-1..4, projects/factory/connector/fix-verdicts.md).
// State transitions:
//
//	filed ── merged ── observing ── decided
//	  │        │
//	  └────────┴── dropped (canceled, closed_without_merge, not_merged > 14d, or reverted_before_rollout)

const (
	FixStateFiled     = "filed"
	FixStateMerged    = "merged"
	FixStateObserving = "observing"
	FixStateDecided   = "decided"
	FixStateDropped   = "dropped"

	FixVerdictAccepted     = "accepted"
	FixVerdictRejected     = "rejected"
	FixVerdictInconclusive = "inconclusive"

	FixReasonMoved      = "moved"
	FixReasonNoEffect   = "no_effect"
	FixReasonRegressed  = "regressed"
	FixReasonReverted   = "reverted"
	FixReasonSuperseded = "superseded"
	FixReasonLowSample  = "low_sample"
	FixReasonNoData     = "no_data"

	FixDropNotMerged           = "not_merged"
	FixDropCanceled            = "canceled"
	FixDropClosedWithoutMerge  = "closed_without_merge"
	FixDropRevertedBeforeRoll  = "reverted_before_rollout"
	DefaultFixVerdictCheckGap  = 10 * time.Minute
	DefaultFixNotMergedTimeout = 14 * 24 * time.Hour
	MaxFixCauseBytes           = 300
)

// FixMetrics maps each allowed delivery-metrics fix metric to lowerBetter.
var FixMetrics = map[string]bool{
	"start_to_merge_hours_p50": true,
	"start_to_merge_hours_p90": true,
	"reviews_per_pr_mean":      true,
	"first_pass_rate":          false,
	"rebase_rounds_mean":       true,
	"ci_fix_rounds_mean":       true,
	"change_failure_rate":      true,
	"coder_tokens_mean":        true,
	"reviewer_tokens_mean":     true,
}

// FixPolicy configures the observation window and verdict thresholds.
type FixPolicy struct {
	Window           time.Duration
	Extend           time.Duration
	MaxWindow        time.Duration
	Settle           time.Duration
	MinSample        int
	MinChange        float64
	NotMergedTimeout time.Duration
	CheckInterval    time.Duration
}

// DefaultFixPolicy matches docs/agents/evolution.md and connector/fix-verdicts.md:
// 72h baseline & window, 24h extensions up to 168h, 1h settlement, 10 PR min sample, 10% move.
var DefaultFixPolicy = FixPolicy{
	Window:           72 * time.Hour,
	Extend:           24 * time.Hour,
	MaxWindow:        168 * time.Hour,
	Settle:           time.Hour,
	MinSample:        10,
	MinChange:        0.10,
	NotMergedTimeout: DefaultFixNotMergedTimeout,
	CheckInterval:    DefaultFixVerdictCheckGap,
}

// FixFacts holds the measured window inputs for ClassifyFix.
type FixFacts struct {
	Metric       string
	Before       *float64
	After        *float64
	BeforeSample int
	AfterSample  int
	Reverted     bool
	Superseded   bool
	Window       time.Duration
}

// FixOutcome is either an Extend directive or one final (Verdict, Reason).
type FixOutcome struct {
	Verdict string
	Reason  string
	Extend  bool
}

// ClassifyFix evaluates verdict rules in strict priority order (HOME-1522-4):
// revert -> superseded -> extend/low_sample -> no_data -> +/-10% move -> no_effect.
func ClassifyFix(p FixPolicy, f FixFacts) FixOutcome {
	switch {
	case f.Reverted:
		return FixOutcome{Verdict: FixVerdictRejected, Reason: FixReasonReverted}
	case f.Superseded:
		return FixOutcome{Verdict: FixVerdictInconclusive, Reason: FixReasonSuperseded}
	case f.AfterSample < p.MinSample && f.Window+p.Extend <= p.MaxWindow:
		return FixOutcome{Extend: true}
	case f.AfterSample < p.MinSample:
		return FixOutcome{Verdict: FixVerdictInconclusive, Reason: FixReasonLowSample}
	case f.Before == nil || f.After == nil || f.BeforeSample < p.MinSample:
		return FixOutcome{Verdict: FixVerdictInconclusive, Reason: FixReasonNoData}
	}
	lowerBetter, known := FixMetrics[f.Metric]
	if !known {
		return FixOutcome{Verdict: FixVerdictInconclusive, Reason: FixReasonNoData}
	}
	before, after := *f.Before, *f.After
	gain := after - before
	if lowerBetter {
		gain = before - after
	}
	change := gain / math.Max(math.Abs(before), 1e-9)
	switch {
	case change >= p.MinChange:
		return FixOutcome{Verdict: FixVerdictAccepted, Reason: FixReasonMoved}
	case change <= -p.MinChange:
		return FixOutcome{Verdict: FixVerdictRejected, Reason: FixReasonRegressed}
	default:
		return FixOutcome{Verdict: FixVerdictRejected, Reason: FixReasonNoEffect}
	}
}

// NormalizeCauseKey canonicalizes a proposal cause for HOME-1522-3 comparison.
func NormalizeCauseKey(cause string) string {
	return strings.Join(strings.Fields(strings.ToLower(cause)), " ")
}

// ValidateFixProposal checks metric/cause validity and enforces HOME-1522-3
// refiling rules against existing fixes for the same fingerprint.
func ValidateFixProposal(metric, cause string, existingForFingerprint []FixRecord) error {
	if _, ok := FixMetrics[metric]; !ok {
		return fmt.Errorf("unknown fix metric %q", metric)
	}
	if strings.TrimSpace(cause) == "" || len(cause) > MaxFixCauseBytes ||
		strings.ContainsFunc(cause, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) {
		return errors.New("fix proposal cause must be non-empty, <= 300 bytes, and contain no control characters")
	}
	newCauseKey := NormalizeCauseKey(cause)
	for _, r := range existingForFingerprint {
		switch r.State {
		case FixStateFiled, FixStateMerged, FixStateObserving:
			return fmt.Errorf("fingerprint already has active fix %s in state %s", r.IssueKey, r.State)
		case FixStateDecided:
			if r.Verdict == FixVerdictAccepted {
				return fmt.Errorf("fingerprint already accepted by %s", r.IssueKey)
			}
			if r.Verdict == FixVerdictRejected && NormalizeCauseKey(r.Cause) == newCauseKey {
				return fmt.Errorf("fingerprint was rejected by %s with the same cause", r.IssueKey)
			}
		}
	}
	return nil
}

// FixRecord represents one row of fix_verdict state.
type FixRecord struct {
	IssueKey       string
	Project        string
	Fingerprint    string
	Metric         string
	Cause          string
	State          string
	IssueID        int64
	Baseline       *float64
	BaselineSample int
	BaselineFrom   time.Time
	BaselineTo     time.Time
	FiledAt        time.Time
	PRNumber       int
	MergeSHA       string
	MergedAt       time.Time
	RolledOutAt    time.Time
	WindowEnd      time.Time
	LiveRevision   string
	AfterValue     *float64
	AfterSample    int
	Verdict        string
	Reason         string
	DroppedReason  string
	CommentedAt    *time.Time
}

// ArgoRelease represents the Argo CD software-factory Application sync/health
// state and deployment history (oldest first).
type ArgoRelease struct {
	Synced  bool
	Healthy bool
	History []ArgoDeployment
}

// ArgoDeployment is one completed Argo CD deployment entry.
type ArgoDeployment struct {
	Chart      string
	Revision   string
	DeployedAt time.Time
}

// ChartPublicationReceipt is the chart write-back receipt at a values revision.
type ChartPublicationReceipt struct {
	Version string
	Source  string
}

// MetricMeasurement is the measured metric value and merged PR count over a window.
type MetricMeasurement struct {
	Value  *float64
	Sample int
}

// FixSettlementStatus captures revert-scan completion and peer-fix confounding status.
type FixSettlementStatus struct {
	RevertedInWindow bool
	RevertScanDone   bool
	SupersededByPeer bool
	UnverifiedPeers  int
}

// FixIssueStatus describes the tracker status of a filed fix issue.
type FixIssueStatus struct {
	Found    bool
	Archived bool
	Canceled bool
	Done     bool
}

// MergedFixPR identifies a merged PR associated with a fix issue.
type MergedFixPR struct {
	Number   int
	MergeSHA string
	MergedAt time.Time
}

// FixVerdictStore abstracts durable fix_verdict reads and conditional writes.
type FixVerdictStore interface {
	ListDueFixes(ctx context.Context, project string, checkedBefore time.Time, limit int) ([]FixRecord, error)
	FindMergedPR(ctx context.Context, issueKey string) (*MergedFixPR, error)
	IsPRReverted(ctx context.Context, issueKey string, prNumber int) (bool, error)
	ReadSettlement(ctx context.Context, r FixRecord) (FixSettlementStatus, error)
	MeasureMetric(ctx context.Context, project, metric string, from, to time.Time) (MetricMeasurement, error)
	MarkMerged(ctx context.Context, issueKey string, pr MergedFixPR) error
	MarkDropped(ctx context.Context, issueKey, fromState, reason string) error
	MarkObserving(ctx context.Context, issueKey string, rolledOutAt time.Time, liveRevision string, windowEnd time.Time) error
	ExtendWindow(ctx context.Context, issueKey string, expectedWindowEnd, newWindowEnd time.Time) error
	WriteVerdictOnce(ctx context.Context, issueKey string, expectedWindowEnd time.Time, out FixOutcome, before, after MetricMeasurement, decidedAt time.Time) (bool, error)
	MarkCommented(ctx context.Context, issueKey string, at time.Time) error
	TouchChecked(ctx context.Context, issueKey string, at time.Time) error
}

// FixReleaseReader reads Argo CD software-factory Application status.
type FixReleaseReader interface {
	GetRelease(ctx context.Context) (*ArgoRelease, error)
}

// FixGitHubReader checks chart publication receipts and commit ancestry.
type FixGitHubReader interface {
	ChartPublication(ctx context.Context, repo, ref, chartDir string) (*ChartPublicationReceipt, error)
	IsAncestor(ctx context.Context, repo, ancestorSHA, headSHA string) (bool, error)
}

// FixIssueTracker reads filed issue status and posts idempotent verdict comments.
type FixIssueTracker interface {
	GetIssueStatus(ctx context.Context, issueID int64) (FixIssueStatus, error)
	PostVerdictComment(ctx context.Context, issueID int64, idempotencyKey, marker, body string) error
}

// FixVerdictStepResult is the compact (< 16 KiB) summary of one fix_verdicts pass.
type FixVerdictStepResult struct {
	Checked   int `json:"checked"`
	Merged    int `json:"merged"`
	Dropped   int `json:"dropped"`
	Observing int `json:"observing"`
	Extended  int `json:"extended"`
	Decided   int `json:"decided"`
	Commented int `json:"commented"`
}

// FixVerdictRunner advances due fix_verdict rows through their full lifecycle.
type FixVerdictRunner struct {
	Store    FixVerdictStore
	Releases FixReleaseReader
	GitHub   FixGitHubReader
	Tracker  FixIssueTracker
	Policy   FixPolicy
	Project  string
	Repo     string
	ChartDir string
	Batch    int
	Now      func() time.Time
}

func (r *FixVerdictRunner) now() time.Time {
	if r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}

func (r *FixVerdictRunner) policy() FixPolicy {
	p := r.Policy
	if p.Window <= 0 {
		p.Window = DefaultFixPolicy.Window
	}
	if p.Extend <= 0 {
		p.Extend = DefaultFixPolicy.Extend
	}
	if p.MaxWindow <= 0 {
		p.MaxWindow = DefaultFixPolicy.MaxWindow
	}
	if p.Settle <= 0 {
		p.Settle = DefaultFixPolicy.Settle
	}
	if p.MinSample <= 0 {
		p.MinSample = DefaultFixPolicy.MinSample
	}
	if p.MinChange <= 0 {
		p.MinChange = DefaultFixPolicy.MinChange
	}
	if p.NotMergedTimeout <= 0 {
		p.NotMergedTimeout = DefaultFixPolicy.NotMergedTimeout
	}
	if p.CheckInterval <= 0 {
		p.CheckInterval = DefaultFixPolicy.CheckInterval
	}
	return p
}

// Step advances up to Batch due fixes and returns a compact summary.
func (r *FixVerdictRunner) Step(ctx context.Context) (FixVerdictStepResult, error) {
	if r.Store == nil || r.Releases == nil || r.GitHub == nil {
		return FixVerdictStepResult{}, errors.New("fix verdicts: store, releases, and github readers are required")
	}
	p := r.policy()
	project := r.Project
	if project == "" {
		project = "HOME"
	}
	chartDir := r.ChartDir
	if chartDir == "" {
		chartDir = "projects/factory/chart"
	}
	batch := r.Batch
	if batch <= 0 {
		batch = 5
	}

	now := r.now()
	due, err := r.Store.ListDueFixes(ctx, project, now.Add(-p.CheckInterval), batch)
	if err != nil {
		return FixVerdictStepResult{}, err
	}

	var res FixVerdictStepResult
	var errs []error
	for _, rec := range due {
		res.Checked++
		var stepErr error
		switch rec.State {
		case FixStateFiled:
			stepErr = r.advanceFiled(ctx, p, rec, now, &res)
		case FixStateMerged:
			stepErr = r.verifyRollout(ctx, p, chartDir, rec, &res)
		case FixStateObserving:
			stepErr = r.decideOrExtend(ctx, p, rec, now, &res)
		case FixStateDecided:
			stepErr = r.commentVerdict(ctx, rec, now, &res)
		}
		if stepErr != nil {
			errs = append(errs, fmt.Errorf("%s (%s): %w", rec.IssueKey, rec.State, stepErr))
		}
		if touchErr := r.Store.TouchChecked(ctx, rec.IssueKey, now); touchErr != nil {
			errs = append(errs, fmt.Errorf("%s touch checked: %w", rec.IssueKey, touchErr))
		}
	}
	return res, errors.Join(errs...)
}

func (r *FixVerdictRunner) advanceFiled(ctx context.Context, p FixPolicy, rec FixRecord, now time.Time, res *FixVerdictStepResult) error {
	pr, err := r.Store.FindMergedPR(ctx, rec.IssueKey)
	if err != nil {
		return err
	}
	if pr != nil && strings.TrimSpace(pr.MergeSHA) != "" {
		if err := r.Store.MarkMerged(ctx, rec.IssueKey, *pr); err != nil {
			return err
		}
		res.Merged++
		return nil
	}

	reason := ""
	if p.NotMergedTimeout > 0 && now.Sub(rec.FiledAt) > p.NotMergedTimeout {
		reason = FixDropNotMerged
	} else if rec.IssueID > 0 && r.Tracker != nil {
		st, err := r.Tracker.GetIssueStatus(ctx, rec.IssueID)
		if err != nil {
			return err
		}
		switch {
		case !st.Found || st.Archived || st.Canceled:
			reason = FixDropCanceled
		case st.Done:
			reason = FixDropClosedWithoutMerge
		}
	}
	if reason == "" {
		return nil
	}
	if err := r.Store.MarkDropped(ctx, rec.IssueKey, FixStateFiled, reason); err != nil {
		return err
	}
	res.Dropped++
	return nil
}

func (r *FixVerdictRunner) verifyRollout(ctx context.Context, p FixPolicy, chartDir string, rec FixRecord, res *FixVerdictStepResult) error {
	reverted, err := r.Store.IsPRReverted(ctx, rec.IssueKey, rec.PRNumber)
	if err != nil {
		return err
	}
	if reverted {
		if err := r.Store.MarkDropped(ctx, rec.IssueKey, FixStateMerged, FixDropRevertedBeforeRoll); err != nil {
			return err
		}
		res.Dropped++
		return nil
	}

	rel, err := r.Releases.GetRelease(ctx)
	if err != nil {
		return err
	}
	dep, err := FirstFixDeployment(ctx, r.GitHub, r.Repo, chartDir, rec.MergeSHA, rec.MergedAt, rel)
	if err != nil || dep == nil {
		return err
	}
	liveRev := dep.Chart + "@" + dep.Revision
	windowEnd := dep.DeployedAt.Add(p.Window)
	if err := r.Store.MarkObserving(ctx, rec.IssueKey, dep.DeployedAt, liveRev, windowEnd); err != nil {
		return err
	}
	res.Observing++
	return nil
}

// FirstFixDeployment returns the oldest deployment of the newest contiguous run
// of deployments holding mergeSHA while the Argo CD Application is Synced and Healthy
// (HOME-1522-1). The merge timestamp never starts the observation window.
func FirstFixDeployment(ctx context.Context, gh FixGitHubReader, repo, chartDir, mergeSHA string, mergedAt time.Time, rel *ArgoRelease) (*ArgoDeployment, error) {
	if rel == nil || !rel.Synced || !rel.Healthy || strings.TrimSpace(mergeSHA) == "" {
		return nil, nil
	}
	cache := make(map[string]bool)
	var first *ArgoDeployment
	for i := len(rel.History) - 1; i >= 0; i-- {
		d := rel.History[i]
		if d.DeployedAt.Before(mergedAt) {
			break
		}
		key := d.Chart + "@" + d.Revision
		holds, seen := cache[key]
		if !seen {
			pub, err := gh.ChartPublication(ctx, repo, d.Revision, chartDir)
			if err != nil {
				return nil, err
			}
			if pub != nil && pub.Version == d.Chart {
				ok, err := gh.IsAncestor(ctx, repo, mergeSHA, pub.Source)
				if err != nil {
					return nil, err
				}
				holds = ok
			}
			cache[key] = holds
		}
		if !holds {
			break
		}
		depCopy := d
		first = &depCopy
	}
	return first, nil
}

func (r *FixVerdictRunner) decideOrExtend(ctx context.Context, p FixPolicy, rec FixRecord, now time.Time, res *FixVerdictStepResult) error {
	if rec.WindowEnd.IsZero() || now.Before(rec.WindowEnd.Add(p.Settle)) {
		return nil
	}
	settle, err := r.Store.ReadSettlement(ctx, rec)
	if err != nil {
		return err
	}
	if !settle.RevertScanDone || settle.UnverifiedPeers > 0 {
		return nil
	}

	after, err := r.Store.MeasureMetric(ctx, rec.Project, rec.Metric, rec.RolledOutAt, rec.WindowEnd)
	if err != nil {
		return err
	}
	before, err := r.Store.MeasureMetric(ctx, rec.Project, rec.Metric, rec.BaselineFrom, rec.BaselineTo)
	if err != nil {
		return err
	}

	outcome := ClassifyFix(p, FixFacts{
		Metric:       rec.Metric,
		Before:       before.Value,
		After:        after.Value,
		BeforeSample: before.Sample,
		AfterSample:  after.Sample,
		Reverted:     settle.RevertedInWindow,
		Superseded:   settle.SupersededByPeer,
		Window:       rec.WindowEnd.Sub(rec.RolledOutAt),
	})
	if outcome.Extend {
		if err := r.Store.ExtendWindow(ctx, rec.IssueKey, rec.WindowEnd, rec.WindowEnd.Add(p.Extend)); err != nil {
			return err
		}
		res.Extended++
		return nil
	}

	written, err := r.Store.WriteVerdictOnce(ctx, rec.IssueKey, rec.WindowEnd, outcome, before, after, now)
	if err != nil {
		return err
	}
	if written {
		res.Decided++
	}
	return nil
}

func (r *FixVerdictRunner) commentVerdict(ctx context.Context, rec FixRecord, now time.Time, res *FixVerdictStepResult) error {
	if rec.IssueID <= 0 || rec.CommentedAt != nil || r.Tracker == nil {
		return nil
	}
	marker := FixCommentMarker(rec.IssueKey)
	body := FormatFixComment(rec)
	idempotencyKey := "fix-verdict/" + rec.IssueKey
	if err := r.Tracker.PostVerdictComment(ctx, rec.IssueID, idempotencyKey, marker, body); err != nil {
		return err
	}
	if err := r.Store.MarkCommented(ctx, rec.IssueKey, now); err != nil {
		return err
	}
	res.Commented++
	return nil
}

// FixCommentMarker returns the deterministic HTML comment marker for a fix verdict.
func FixCommentMarker(issueKey string) string {
	return fmt.Sprintf("<!-- factory-fix-verdict:%s -->", issueKey)
}

// FormatFixComment deterministically formats the verdict comment from the stored row.
func FormatFixComment(r FixRecord) string {
	num := func(v *float64) string {
		if v == nil {
			return "no data"
		}
		return strconv.FormatFloat(*v, 'f', -1, 64)
	}
	return fmt.Sprintf("Fix verdict: **%s** (%s).\n\n"+
		"- Metric `%s`: %s before (%d merged PRs, the 72 h before filing), %s after (%d merged PRs, %s to %s).\n"+
		"- Rollout: Argo CD deployment `%s` of PR #%d, not the merge.\n\n"+
		"Factory v2 wrote this verdict once; it is final (projects/factory/connector/fix-verdicts.md).\n"+
		"%s",
		r.Verdict, r.Reason, r.Metric,
		num(r.Baseline), r.BaselineSample,
		num(r.AfterValue), r.AfterSample,
		r.RolledOutAt.UTC().Format(time.RFC3339),
		r.WindowEnd.UTC().Format(time.RFC3339),
		r.LiveRevision, r.PRNumber,
		FixCommentMarker(r.IssueKey),
	)
}
