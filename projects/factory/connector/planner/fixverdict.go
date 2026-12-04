package planner

import (
	"math"
	"strings"
	"time"
	"unicode"
)

// Fix verdicts (HOME-1522, connector/fix-verdicts.md). A schedule with
// fixVerdicts files proposals that name the delivery metric they should
// move. The connector captures the baseline at filing and writes one final
// verdict after the observation window from verified rollout.

// FixMetrics maps each metric a fix proposal may name to its direction:
// true when a lower value is better. Each name reads one field of a
// store.MetricsWindow, so the baseline and the after window use the same
// delivery-metrics code.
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

// The three final verdicts of a fix.
const (
	FixAccepted     = "accepted"
	FixRejected     = "rejected"
	FixInconclusive = "inconclusive"
)

// The reason that goes with each verdict.
const (
	ReasonMoved      = "moved"      // accepted: the metric moved as predicted
	ReasonNoEffect   = "no_effect"  // rejected: the metric did not move enough
	ReasonRegressed  = "regressed"  // rejected: the metric moved the wrong way
	ReasonReverted   = "reverted"   // rejected: the fix was reverted in the window
	ReasonSuperseded = "superseded" // inconclusive: another fix to the metric rolled out in the window
	ReasonLowSample  = "low_sample" // inconclusive: too few merged PRs, also at the longest window
	ReasonNoData     = "no_data"    // inconclusive: the baseline or the after value has no data
)

// FixPolicy holds the window and the classification thresholds.
type FixPolicy struct {
	// Window is the default observation window from verified rollout.
	Window time.Duration
	// Extend lengthens a window with too few merged PRs, up to MaxWindow.
	Extend    time.Duration
	MaxWindow time.Duration
	// Settle is how long after the window end the connector waits for the
	// revert scan and late receipts before it decides.
	Settle time.Duration
	// MinSample is the fewest merged PRs a window needs for a measured
	// verdict.
	MinSample int
	// MinChange is the relative change that counts as a move.
	MinChange float64
}

// DefaultFixPolicy follows docs/agents/evolution.md: 72 hours from verified
// rollout.
var DefaultFixPolicy = FixPolicy{
	Window:    72 * time.Hour,
	Extend:    24 * time.Hour,
	MaxWindow: 168 * time.Hour,
	Settle:    time.Hour,
	MinSample: 10,
	MinChange: 0.10,
}

// FixFacts are the measured facts of one fix at its window end.
type FixFacts struct {
	Metric string
	// Before is the baseline captured at filing; After is the same metric
	// over [rollout, window end). Nil has no data.
	Before, After             *float64
	BeforeSample, AfterSample int
	// Reverted: a revert of the fix PR landed in the window.
	Reverted bool
	// Superseded: another fix to the same metric rolled out after this
	// rollout and before the window end.
	Superseded bool
	// Window is the window end minus the rollout.
	Window time.Duration
}

// FixOutcome is a verdict with its reason, or Extend for a window that
// needs more merged PRs.
type FixOutcome struct {
	Verdict, Reason string
	Extend          bool
}

// invariant: HOME-1522-4
// ClassifyFix applies the verdict rules in order: revert, then a
// confounding fix, then the sample size, then the measured change.
func ClassifyFix(p FixPolicy, f FixFacts) FixOutcome {
	switch {
	case f.Reverted:
		return FixOutcome{Verdict: FixRejected, Reason: ReasonReverted}
	case f.Superseded:
		return FixOutcome{Verdict: FixInconclusive, Reason: ReasonSuperseded}
	case f.AfterSample < p.MinSample && f.Window+p.Extend <= p.MaxWindow:
		return FixOutcome{Extend: true}
	case f.AfterSample < p.MinSample:
		return FixOutcome{Verdict: FixInconclusive, Reason: ReasonLowSample}
	case f.Before == nil || f.After == nil || f.BeforeSample < p.MinSample:
		return FixOutcome{Verdict: FixInconclusive, Reason: ReasonNoData}
	}
	lowerBetter, known := FixMetrics[f.Metric]
	if !known {
		return FixOutcome{Verdict: FixInconclusive, Reason: ReasonNoData}
	}
	before, after := *f.Before, *f.After
	gain := after - before
	if lowerBetter {
		gain = before - after
	}
	change := gain / math.Max(math.Abs(before), 1e-9)
	switch {
	case change >= p.MinChange:
		return FixOutcome{Verdict: FixAccepted, Reason: ReasonMoved}
	case change <= -p.MinChange:
		return FixOutcome{Verdict: FixRejected, Reason: ReasonRegressed}
	default:
		return FixOutcome{Verdict: FixRejected, Reason: ReasonNoEffect}
	}
}

// MaxCauseBytes bounds a fix proposal's cause.
const MaxCauseBytes = 300

// CauseKey normalizes a cause for comparison: lower case, single spaces.
// A rejected fingerprint is filed again only with a cause whose key differs
// from every rejected cause of that fingerprint.
func CauseKey(cause string) string {
	return strings.Join(strings.Fields(strings.ToLower(cause)), " ")
}

func validCause(cause string) bool {
	return strings.TrimSpace(cause) != "" && len(cause) <= MaxCauseBytes &&
		!strings.ContainsFunc(cause, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) })
}

// MetricFormat is the fixed output contract the connector adds to the task
// of a schedule with fixVerdicts.
const MetricFormat = `Each proposal is exactly {"title":"","body":"","fingerprint":"","fix":"agent|human","priority":"low|medium|high|urgent","evidence":["https://..."],"metric":"<metric>","cause":"<one line>"}. ` +
	`metric is one of start_to_merge_hours_p50, start_to_merge_hours_p90, reviews_per_pr_mean, first_pass_rate, rebase_rounds_mean, ci_fix_rounds_mean, change_failure_rate, coder_tokens_mean, reviewer_tokens_mean: the one the fix should move. ` +
	`cause is the proven cause in one line of at most 300 bytes. The connector rejects a proposal with a missing or unknown metric or an empty cause, ` +
	`a fingerprint whose verdict is pending, and a rejected fingerprint whose cause is not new.`
