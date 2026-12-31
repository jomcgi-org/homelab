package evaluation

import "encoding/json"

// HistoryInput is one request-scoped snapshot. Both the worker and turn-agent
// bound the encoded input. No file name or mode comes from a trial.
const (
	HistoryInput     = "history.json"
	MaxHistoryBytes  = 1 << 20
	MaxHistoryTrials = 32
	MaxDiffBytes     = 128 << 10
	MaxTraceBytes    = 128 << 10
)

// HistoryTrial supplies the three files of history/trial-N/. Outcome is the
// controller's log entry. Trace is the public projection of the evaluator runs.
type HistoryTrial struct {
	Trial   int             `json:"trial"`
	Diff    string          `json:"diff"`
	Outcome json.RawMessage `json:"outcome"`
	Trace   json.RawMessage `json:"trace"`
}
