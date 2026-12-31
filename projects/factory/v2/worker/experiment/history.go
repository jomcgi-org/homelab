package experiment

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
)

// trialHistory lives only inside RunTrial. Neither a diff nor evaluator output
// enters an activity result or workflow state.
type trialHistory struct {
	diff  boundedDiff
	trace strings.Builder
}

// Drain git's stdout even after the first 64 KiB. A large patch still gets
// the same path checks and evaluation as a small one.
type boundedDiff []byte

func (d *boundedDiff) Write(p []byte) (int, error) {
	n := min(len(p), evaluation.MaxDiffBytes+1-len(*d))
	*d = append(*d, p[:n]...)
	return len(p), nil
}

func excerpt(data []byte, limit int) []byte {
	const marker = "\n[truncated]\n"
	if len(data) <= limit {
		return data
	}
	return append(data[:limit-len(marker)], marker...)
}

// recordOffline reads only the stages that the controller requested. Gate 1
// stdout includes the check's stderr. Only a failed offline check gets text.
func (h *trialHistory) recordOffline(stage string, plan evaluation.Plan, report any, transcript []byte) {
	switch r := report.(type) {
	case *Gate1Report:
		for i, check := range r.Checks[:min(len(r.Checks), len(plan.Checks))] {
			fmt.Fprintf(&h.trace, "gate1 %s exit=%d timeout=%t duration_ms=%d\n", plan.Checks[i].Name, check.ExitCode, check.TimedOut, check.DurationMS)
			if check.Status != evaluation.CheckPassed || check.ExitCode != 0 || check.TimedOut {
				h.trace.WriteString(failureOutput(transcript))
				break
			}
		}
	case *MetricReport:
		for i, run := range r.Runs[:min(len(r.Runs), len(plan.Order))] {
			fmt.Fprintf(&h.trace, "%s %s duration_ms=%d", stage, plan.Order[i], run.DurationMS)
			for _, name := range plan.Metrics {
				fmt.Fprintf(&h.trace, " %s=%g", name, run.Metrics[name])
			}
			h.trace.WriteByte('\n')
		}
	}
}

// An absent or invalid transcript cannot change the decision. Bound expansion
// before taking the tail, where compilers and test runners report failures.
func failureOutput(compressed []byte) string {
	const maxRead = 256 << 10
	r, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return ""
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, maxRead+1))
	if err != nil || len(data) > maxRead {
		return "[output unavailable]\n"
	}
	text := strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, string(data))
	const tail = 12 << 10
	if len(text) > tail {
		text = "[truncated]\n" + strings.ToValidUTF8(text[len(text)-tail:], "?")
	}
	return text
}

func trialDir(trial int) string { return fmt.Sprintf("trials/trial-%d/", trial) }

// decisionTrace is the entire broker_replay trace. Rebuild it from the
// controller's decision and contract at both boundaries. No evaluator text,
// profile, transcript or per-case result is a replay input (OPT-2).
func decisionTrace(c Contract, e TrialLogEntry) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "Decision: %s\nGate 1: %s\n", e.Decision, e.Gate1Status)
	for _, check := range c.CorrectnessGate.Checks {
		if e.Gate1FailedCheck != nil && check.Name == *e.Gate1FailedCheck {
			fmt.Fprintf(&b, "Failed check: %s\n", check.Name)
		}
	}
	if e.Gate2Metric != nil && e.BaselineMetric != nil {
		fmt.Fprintf(&b, "Gate 2: %s baseline=%g candidate=%g\n", c.BenchmarkGate.Metric, *e.BaselineMetric, *e.Gate2Metric)
	}
	return []byte(b.String())
}

// Publish the log line last. Concurrent explorers only see complete trials.
// The store accepts identical retries and rejects conflicting bytes.
func (a *Activities) recordTrial(ctx context.Context, expID string, c Contract, h *trialHistory, e TrialLogEntry) error {
	dir := trialDir(e.Trial)
	diff := excerpt(h.diff, evaluation.MaxDiffBytes)
	if len(diff) == 0 {
		diff = []byte("# No verified change.\n")
	}
	trace := decisionTrace(c, e)
	if !c.Evaluator.IsBrokerReplay() {
		trace = excerpt(append(trace, h.trace.String()...), evaluation.MaxTraceBytes)
	}
	if err := a.Ledger.PutExperimentObject(ctx, expID, dir+"change.diff", diff); err != nil {
		return fmt.Errorf("store trial %d diff: %w", e.Trial, err)
	}
	if err := a.Ledger.PutExperimentObject(ctx, expID, dir+"trace.txt", trace); err != nil {
		return fmt.Errorf("store trial %d trace: %w", e.Trial, err)
	}
	return a.appendTrial(ctx, expID, e)
}

func (a *Activities) explorerHistory(ctx context.Context, c Contract, expID string, entries []TrialLogEntry) ([]byte, error) {
	var trials []evaluation.HistoryTrial
	for _, e := range entries[max(0, len(entries)-evaluation.MaxHistoryTrials):] {
		dir := trialDir(e.Trial)
		diff, err := a.object(ctx, expID, dir+"change.diff")
		if err != nil {
			return nil, err
		}
		if len(diff) == 0 {
			continue // Older experiments have only the log.
		}
		trace := decisionTrace(c, e)
		if !c.Evaluator.IsBrokerReplay() {
			trace, err = a.need(ctx, expID, dir+"trace.txt")
			if err != nil {
				return nil, err
			}
		}
		outcome, err := e.Line()
		if err != nil {
			return nil, err
		}
		trials = append(trials, evaluation.HistoryTrial{Trial: e.Trial, Diff: diff, Trace: trace, Outcome: outcome})
	}
	if len(trials) == 0 {
		return nil, nil
	}
	if err := evaluation.ValidateHistory(trials); err != nil {
		return nil, err
	}
	data, err := json.Marshal(trials)
	if len(data) > evaluation.MaxHistoryBytes {
		return nil, fmt.Errorf("experiment %s history exceeds %d bytes", expID, evaluation.MaxHistoryBytes)
	}
	return data, err
}
