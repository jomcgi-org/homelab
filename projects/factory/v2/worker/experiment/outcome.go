package experiment

import (
	"context"
	"encoding/json"
	"math"
	"time"
)

// Outcome is the terminal receipt. Missing measurements stay null.
type Outcome struct {
	Ref
	Schema            string             `json:"schema"`
	TargetArea        string             `json:"target_area"`
	BestSHA           string             `json:"best_sha"`
	Metric            string             `json:"metric"`
	Direction         string             `json:"direction"`
	BaselineMetrics   map[string]float64 `json:"baseline_metrics"`
	BestMetrics       map[string]float64 `json:"best_metrics"`
	DeltaPct          *float64           `json:"delta_pct"`
	Outcome           string             `json:"outcome"`
	StopReason        string             `json:"stop_reason"`
	PRNumber          int                `json:"pr_number"`
	PRURL             string             `json:"pr_url"`
	TrialsSubmitted   int                `json:"trials_submitted"`
	TrialsKept        int                `json:"trials_kept"`
	TotalMicrodollars int64              `json:"total_microdollars"`
	StartedAt         time.Time          `json:"started_at"`
	FinishedAt        time.Time          `json:"finished_at"`
}

// RecordExperimentOutcome reads the complete log across continuations. The
// artifact service accepts a retry only when it writes the same receipt.
func (a *Activities) RecordExperimentOutcome(ctx context.Context, out Outcome) error {
	_, entries, err := a.log(ctx, out.ExpID)
	if err != nil {
		return err
	}
	out.Schema = "experiment_outcome_v1"
	out.TrialsKept, out.TotalMicrodollars = 0, 0
	for _, entry := range entries {
		if entry.Decision == DecisionKept {
			out.TrialsKept++
		}
		out.TotalMicrodollars += entry.Microdollars
	}
	base, measured := out.BaselineMetrics[out.Metric]
	best, confirmed := out.BestMetrics[out.Metric]
	if measured && confirmed {
		delta, err := deltaPct(base, best)
		if err != nil {
			return err
		}
		if !math.IsInf(delta, 0) {
			out.DeltaPct = &delta
		}
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return err
	}
	return a.Ledger.PutExperimentObject(ctx, out.ExpID, "outcome.json", raw)
}
