package author

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
)

const (
	// The kinds of a delivery outcome (RFC 3 section 6).
	OutcomePR      = "pr"
	OutcomeFeature = "feature"

	OutcomeMerged    = "merged"    // a PR on the base branch
	OutcomeDone      = "done"      // a feature with a passed acceptance check
	OutcomeAbandoned = "abandoned" // the run failed
	OutcomeStopped   = "stopped"   // an operator or a person ended the run

	// outcomeWindowDays is the length of the summary for the factory orchestrator.
	outcomeWindowDays = 14

	// maxSeenOutcomes bounds the runs that a worker remembers for retries.
	maxSeenOutcomes = 4096
)

// OutcomeInput is the end of one WorkItemWorkflow or FeatureWorkflow run.
type OutcomeInput struct {
	Kind          string `json:"kind"`
	Outcome       string `json:"outcome,omitempty"`
	IssueKey      string `json:"issue_key"`
	FeatureKey    string `json:"feature_key,omitempty"` // the parent of a work item
	RunID         string `json:"run_id"`
	ReviewRounds  int    `json:"review_rounds,omitempty"` // for a feature, the failed acceptance checks
	BudgetEnabled bool   `json:"budget_enabled,omitempty"`
	// BaselineUnits is what older runs of the issue spent. An envelope keeps its
	// spend when a later run opens it again.
	BaselineUnits uint64 `json:"baseline_units,omitempty"`
}

// OutcomeSpend is the settled spend of an envelope in microdollars.
type OutcomeSpend struct {
	SettledUnits uint64 `json:"settled_units"`
}

// OutcomeMetrics exports the cost of each outcome.
type OutcomeMetrics struct {
	settled, rounds, outcomes, firstPass *prometheus.CounterVec

	mu   sync.Mutex
	seen []string
}

// NewOutcomeMetrics registers the outcome counters.
func NewOutcomeMetrics(reg prometheus.Registerer) *OutcomeMetrics {
	counter := func(name, help string, labels ...string) *prometheus.CounterVec {
		c := prometheus.NewCounterVec(prometheus.CounterOpts{Name: name, Help: help}, labels)
		reg.MustRegister(c)
		return c
	}
	return &OutcomeMetrics{
		settled:   counter("factory_v2_outcome_settled_microdollars_total", "Settled spend of the runs that ended. A feature includes its work items.", "kind", "outcome"),
		rounds:    counter("factory_v2_outcome_review_rounds_total", "Review rounds after the first push, and failed acceptance checks of features.", "kind", "outcome"),
		outcomes:  counter("factory_v2_outcomes_total", "Runs of work items and features that ended.", "kind", "outcome"),
		firstPass: counter("factory_v2_feature_first_pass_acceptance_total", "Delivered features by whether the first acceptance check passed.", "passed"),
	}
}

// Record counts one run. A second call for the same run is a retry of the
// activity after a lost reply, and counts nothing.
func (m *OutcomeMetrics) Record(in OutcomeInput, settled uint64) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	run := in.Kind + "/" + in.IssueKey + "/" + in.RunID
	if slices.Contains(m.seen, run) {
		return
	}
	if m.seen = append(m.seen, run); len(m.seen) > maxSeenOutcomes {
		m.seen = slices.Delete(m.seen, 0, maxSeenOutcomes/2)
	}
	m.settled.WithLabelValues(in.Kind, in.Outcome).Add(float64(settled))
	m.rounds.WithLabelValues(in.Kind, in.Outcome).Add(float64(max(in.ReviewRounds, 0)))
	m.outcomes.WithLabelValues(in.Kind, in.Outcome).Inc()
	if in.Kind == OutcomeFeature && in.Outcome == OutcomeDone {
		m.firstPass.WithLabelValues(fmt.Sprint(in.ReviewRounds == 0)).Inc()
	}
}

// OutcomeBaseline reads what the envelope spent before a run.
func (a *AuthorApplyActivities) OutcomeBaseline(ctx context.Context, in OutcomeInput) (OutcomeSpend, error) {
	in.BaselineUnits = 0
	return a.outcomeSpend(ctx, in)
}

// RecordOutcome exports the end of a run, and returns its settled spend. The
// run must have returned its unspent units before.
func (a *AuthorApplyActivities) RecordOutcome(ctx context.Context, in OutcomeInput) (OutcomeSpend, error) {
	valid := map[string][]string{
		OutcomePR:      {OutcomeMerged, OutcomeAbandoned, OutcomeStopped},
		OutcomeFeature: {OutcomeDone, OutcomeAbandoned, OutcomeStopped},
	}
	if !slices.Contains(valid[in.Kind], in.Outcome) || in.IssueKey == "" || in.RunID == "" {
		return OutcomeSpend{}, refuse(RefusedIntent, "%q is no outcome of a %q run", in.Outcome, in.Kind)
	}
	spend, err := a.outcomeSpend(ctx, in)
	if err != nil {
		return OutcomeSpend{}, err
	}
	a.Outcomes.Record(in, spend.SettledUnits)
	return spend, nil
}

func (a *AuthorApplyActivities) outcomeSpend(ctx context.Context, in OutcomeInput) (OutcomeSpend, error) {
	if !in.BudgetEnabled {
		return OutcomeSpend{}, nil
	}
	if a.Meter == nil {
		return OutcomeSpend{}, errors.New("the spend of an outcome requires a meter")
	}
	path, err := featurePath(in.IssueKey)
	if in.Kind != OutcomeFeature {
		_, path, err = a.budgetPaths(WorkItemBudget{IssueKey: in.IssueKey, RunID: in.RunID, FeatureKey: in.FeatureKey})
	}
	if err != nil {
		return OutcomeSpend{}, err
	}
	balance, err := a.balance(ctx, path)
	if grpcstatus.Code(err) == codes.NotFound {
		return OutcomeSpend{}, nil
	}
	if err != nil {
		return OutcomeSpend{}, err
	}
	// After the reclaim of the work items, the allocated units of a feature are
	// what they spent.
	total := balance.UsedUnits + balance.AllocatedUnits
	return OutcomeSpend{SettledUnits: total - min(total, in.BaselineUnits)}, nil
}

// --- The rolling summary. ----------------------------------------------------

// OutcomeDay has the outcomes of one UTC day. FactoryOrchestratorWorkflow keeps
// the days in its state, so that a restart of a worker loses none.
type OutcomeDay struct {
	Day          string `json:"day"`
	Merged       int    `json:"merged,omitempty"`
	LostPRs      int    `json:"lost_prs,omitempty"`
	ReviewRounds int    `json:"review_rounds,omitempty"`
	Done         int    `json:"done,omitempty"`
	LostFeatures int    `json:"lost_features,omitempty"`
	FirstPass    int    `json:"first_pass,omitempty"`
	PRUnits      uint64 `json:"pr_units,omitempty"`
	LostPRUnits  uint64 `json:"lost_pr_units,omitempty"`
	FeatureUnits uint64 `json:"feature_units,omitempty"`
}

// AddOutcome adds an outcome to its day and drops the days before the window.
func AddOutcome(days []OutcomeDay, now time.Time, in OutcomeInput, settled uint64) []OutcomeDay {
	days = outcomeWindow(days, now)
	today := now.UTC().Format(time.DateOnly)
	if len(days) == 0 || days[len(days)-1].Day != today {
		days = append(days, OutcomeDay{Day: today})
	}
	d := &days[len(days)-1]
	switch {
	case in.Kind == OutcomeFeature && in.Outcome == OutcomeDone:
		d.Done++
		d.FeatureUnits += settled
		if in.ReviewRounds == 0 {
			d.FirstPass++
		}
	case in.Kind == OutcomeFeature:
		d.LostFeatures++
		d.FeatureUnits += settled
	case in.Outcome == OutcomeMerged:
		d.Merged++
		d.PRUnits += settled
		d.ReviewRounds += in.ReviewRounds
	default:
		d.LostPRs++
		d.PRUnits += settled
		d.LostPRUnits += settled
	}
	return days
}

func outcomeWindow(days []OutcomeDay, now time.Time) []OutcomeDay {
	first := now.UTC().AddDate(0, 0, 1-outcomeWindowDays).Format(time.DateOnly)
	var out []OutcomeDay
	for _, d := range days {
		if d.Day >= first {
			out = append(out, d)
		}
	}
	return out
}

// OutcomeSummary is the cost per outcome of the last 14 days. A cost has the
// spend of the lost runs too, because the merged ones must pay for it.
type OutcomeSummary struct {
	Merged              int     `json:"merged"`
	LostPRs             int     `json:"lost_prs"`
	Done                int     `json:"done"`
	LostFeatures        int     `json:"lost_features"`
	UnitsPerMergedPR    uint64  `json:"units_per_merged_pr"`
	UnitsPerDoneFeature uint64  `json:"units_per_done_feature"`
	ReworkRatio         float64 `json:"rework_ratio"`  // review rounds after the push for each merged PR
	AbandonRatio        float64 `json:"abandon_ratio"` // the part of the PR spend that merged nothing
	FirstPassRatio      float64 `json:"first_pass_ratio"`
}

// SummarizeOutcomes adds the days of the window.
func SummarizeOutcomes(days []OutcomeDay, now time.Time) OutcomeSummary {
	var t OutcomeDay
	for _, d := range outcomeWindow(days, now) {
		t.Merged += d.Merged
		t.LostPRs += d.LostPRs
		t.ReviewRounds += d.ReviewRounds
		t.Done += d.Done
		t.LostFeatures += d.LostFeatures
		t.FirstPass += d.FirstPass
		t.PRUnits += d.PRUnits
		t.LostPRUnits += d.LostPRUnits
		t.FeatureUnits += d.FeatureUnits
	}
	return OutcomeSummary{
		Merged: t.Merged, LostPRs: t.LostPRs, Done: t.Done, LostFeatures: t.LostFeatures,
		UnitsPerMergedPR: t.PRUnits / uint64(max(t.Merged, 1)), UnitsPerDoneFeature: t.FeatureUnits / uint64(max(t.Done, 1)),
		ReworkRatio:  ratio(float64(t.ReviewRounds), float64(t.Merged)),
		AbandonRatio: ratio(float64(t.LostPRUnits), float64(t.PRUnits)), FirstPassRatio: ratio(float64(t.FirstPass), float64(t.Done)),
	}
}

func ratio(part, whole float64) float64 {
	if whole == 0 {
		return 0
	}
	return math.Round(100*part/whole) / 100
}

// String is the summary in the instructions of the orchestrator.
func (s OutcomeSummary) String() string {
	usd := func(units uint64) string { return fmt.Sprintf("$%.2f", float64(units)/1e6) }
	return fmt.Sprintf("PRs: %d merged, %d lost, %s for each merged PR, %.2f review rounds for each merged PR, %.0f%% of the spend lost.\n"+
		"Features: %d done, %d lost, %s for each done feature, %.0f%% passed the first acceptance check.",
		s.Merged, s.LostPRs, usd(s.UnitsPerMergedPR), s.ReworkRatio, 100*s.AbandonRatio,
		s.Done, s.LostFeatures, usd(s.UnitsPerDoneFeature), 100*s.FirstPassRatio)
}
