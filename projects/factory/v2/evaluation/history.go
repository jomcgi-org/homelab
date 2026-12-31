package evaluation

import (
	"encoding/json"
	"fmt"
)

// HistoryInput carries a snapshot on the explorer's grant. The three byte
// slices use base64 in JSON, so even arbitrary Git bytes have a fixed bound.
const (
	HistoryInput     = "history.json"
	MaxHistoryBytes  = 2 << 20
	MaxHistoryTrials = 16
	MaxDiffBytes     = 64 << 10
	MaxTraceBytes    = 16 << 10
	MaxOutcomeBytes  = 8 << 10
)

// HistoryTrial has no paths supplied by an actor. The agent derives all names
// from the trial number and writes the three files outside the checkout.
type HistoryTrial struct {
	Trial   int    `json:"trial"`
	Diff    []byte `json:"diff"`
	Outcome []byte `json:"outcome"`
	Trace   []byte `json:"trace"`
}

// ValidateHistory bounds both the number of files and their decoded sizes.
func ValidateHistory(trials []HistoryTrial) error {
	if len(trials) == 0 || len(trials) > MaxHistoryTrials {
		return fmt.Errorf("invalid trial count in history: %d", len(trials))
	}
	last := 0
	for _, t := range trials {
		var outcome struct {
			Trial int `json:"trial"`
		}
		if t.Trial <= last || len(t.Diff) == 0 || len(t.Diff) > MaxDiffBytes ||
			len(t.Trace) == 0 || len(t.Trace) > MaxTraceBytes || len(t.Outcome) > MaxOutcomeBytes ||
			json.Unmarshal(t.Outcome, &outcome) != nil || outcome.Trial != t.Trial {
			return fmt.Errorf("invalid history for trial %d", t.Trial)
		}
		last = t.Trial
	}
	return nil
}
