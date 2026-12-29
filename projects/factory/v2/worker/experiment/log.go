package experiment

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
)

// Decisions of a trial.
const (
	DecisionKept            = "kept"
	DecisionGate1           = "discarded_gate1"
	DecisionNoImprovement   = "discarded_no_improvement"
	DecisionUnconfirmed     = "discarded_unconfirmed"
	DecisionGuardRegression = "discarded_guard_regression"
)

const (
	gate1Pass = "pass"
	gate1Fail = "fail"

	maxHypothesisBytes = 500
)

// TrialLogEntry is one line of experiment_log.jsonl (RFC 4 section 6). A field
// that has no value is null: a trial that failed Gate 1 has no metric.
type TrialLogEntry struct {
	Trial            int      `json:"trial"`
	Explorer         string   `json:"explorer"`
	BaseSHA          string   `json:"base_sha"`
	CandidateSHA     string   `json:"candidate_sha"`
	Hypothesis       string   `json:"hypothesis"`
	Gate1Status      string   `json:"gate1_status"`
	Gate1FailedCheck *string  `json:"gate1_failed_check"`
	Gate2Metric      *float64 `json:"gate2_metric"`
	BaselineMetric   *float64 `json:"baseline_metric"`
	DeltaPct         *float64 `json:"delta_pct"`
	Decision         string   `json:"decision"`
	Microdollars     int64    `json:"microdollars"`
}

func (e TrialLogEntry) validate() error {
	switch {
	case e.Trial < 1:
		return fmt.Errorf("trial %d is not positive", e.Trial)
	case !evaluation.ValidSHA(e.BaseSHA) || !evaluation.ValidSHA(e.CandidateSHA):
		return errors.New("a commit ID is not full")
	case e.Microdollars < 0:
		return errors.New("microdollars is negative")
	}
	measured := e.Gate2Metric != nil && e.BaselineMetric != nil && e.DeltaPct != nil
	switch e.Decision {
	case DecisionGate1:
		if e.Gate1Status != gate1Fail || e.Gate1FailedCheck == nil || e.Gate2Metric != nil || e.DeltaPct != nil {
			return errors.New("a Gate 1 discard needs a failed check and no metric")
		}
	case DecisionKept, DecisionNoImprovement, DecisionUnconfirmed, DecisionGuardRegression:
		if e.Gate1Status != gate1Pass || e.Gate1FailedCheck != nil || !measured {
			return fmt.Errorf("%s needs a passed Gate 1 and a metric", e.Decision)
		}
	default:
		return fmt.Errorf("unknown decision %q", e.Decision)
	}
	return nil
}

// Line formats the entry as one JSON line with its newline.
func (e TrialLogEntry) Line() ([]byte, error) {
	e.Hypothesis = author.CutText(strings.ToValidUTF8(e.Hypothesis, "?"), maxHypothesisBytes)
	if err := e.validate(); err != nil {
		return nil, fmt.Errorf("trial log: %w", err)
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return nil, fmt.Errorf("trial log: %w", err)
	}
	return append(raw, '\n'), nil
}

// ParseTrialLog reads experiment_log.jsonl and rejects a line that is cut,
// invalid or out of sequence.
func ParseTrialLog(raw []byte) ([]TrialLogEntry, error) {
	var entries []TrialLogEntry
	for line := range bytes.Lines(raw) {
		n := len(entries) + 1
		if !bytes.HasSuffix(line, []byte("\n")) {
			return nil, fmt.Errorf("trial log line %d: no newline", n)
		}
		var e TrialLogEntry
		if err := evaluation.DecodeStrict(line, &e); err != nil {
			return nil, fmt.Errorf("trial log line %d: %w", n, err)
		}
		if err := e.validate(); err != nil {
			return nil, fmt.Errorf("trial log line %d: %w", n, err)
		}
		if len(entries) > 0 && e.Trial <= entries[len(entries)-1].Trial {
			return nil, fmt.Errorf("trial log line %d: trial %d is not after trial %d", n, e.Trial, entries[len(entries)-1].Trial)
		}
		entries = append(entries, e)
	}
	return entries, nil
}

// AppendTrialLog returns the log with one more line. It never changes a line
// that is there, and it refuses a trial that is not new.
func AppendTrialLog(existing []byte, e TrialLogEntry) ([]byte, error) {
	line, err := e.Line()
	if err != nil {
		return nil, err
	}
	out := append(bytes.Clone(existing), line...)
	if _, err := ParseTrialLog(out); err != nil {
		return nil, err
	}
	return out, nil
}
