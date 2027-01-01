// invariant: HOME-2849-1

package experiment

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
)

// trialHistory lives only inside RunTrial. Neither the workflow nor its activity
// results carry the diff, the reports or the turn transcripts.
type trialHistory struct {
	diff  []byte
	trace trialTrace
}

// Write takes a bounded prefix from git diff in the verified bare repository.
func (h *trialHistory) Write(p []byte) (int, error) {
	n := min(len(p), evaluation.MaxDiffBytes+1-len(h.diff))
	h.diff = append(h.diff, p[:n]...)
	return len(p), nil
}

// trialTrace allows only contract names and measurements. Offline checks can
// also show their failure output. No replay output belongs in this field (OPT-2).
type trialTrace struct {
	Checks        []evaluation.CheckResult `json:"checks,omitempty"`
	Runs          []traceRun               `json:"runs,omitempty"`
	FailedGuard   string                   `json:"failed_guard,omitempty"`
	FailureOutput string                   `json:"failure_output,omitempty"`
}

type traceRun struct {
	Stage      string             `json:"stage"`
	Arm        evaluation.Arm     `json:"arm"`
	DurationMS int64              `json:"duration_ms"`
	Metrics    map[string]float64 `json:"metrics"`
}

func (h *trialHistory) checks(c Contract, report Gate1Report, transcript []byte) {
	for i, check := range report.Checks {
		if i >= len(c.CorrectnessGate.Checks) {
			break // the controller rejects this report
		}
		if evaluation.InvokesStageHoldout(c.CorrectnessGate.Checks[i].Cmd) {
			break // only the log can name the failure, without timings or exit codes
		}
		result := evaluation.CheckResult{
			Name: c.CorrectnessGate.Checks[i].Name, Status: evaluation.CheckPassed,
			ExitCode: check.ExitCode, TimedOut: check.TimedOut, DurationMS: check.DurationMS,
		}
		if check.Status != evaluation.CheckPassed || check.ExitCode != 0 || check.TimedOut {
			result.Status = evaluation.CheckFailed
		}
		h.trace.Checks = append(h.trace.Checks, result)
		if result.Status == evaluation.CheckFailed {
			if !c.Evaluator.IsBrokerReplay() {
				h.trace.FailureOutput = failureOutput(transcript)
			}
			break
		}
	}
}

// failureOutput reads at most 1 MiB of the offline gate log. Keep the last
// 8 KiB of that excerpt and remove terminal control characters.
func failureOutput(compressed []byte) string {
	z, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return ""
	}
	defer z.Close()
	data, err := io.ReadAll(io.LimitReader(z, 1<<20))
	if err != nil {
		return ""
	}
	output := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, string(data[max(0, len(data)-(8<<10)):]))
	return author.CutText(output, 8<<10)
}

func (h *trialHistory) metrics(gate BenchmarkGate, stage string, report MetricReport) {
	for _, run := range report.Runs {
		metrics := make(map[string]float64)
		for _, name := range gate.metricNames() {
			metrics[name] = run.Metrics[name]
		}
		h.trace.Runs = append(h.trace.Runs, traceRun{stage, run.Arm, run.DurationMS, metrics})
	}
}

func trialDir(trial int) string { return fmt.Sprintf("trials/trial-%d/", trial) }

// recordTrial publishes both immutable files before the log makes them visible.
// A retry must produce identical bytes. A conflicting object is an error.
func (a *Activities) recordTrial(ctx context.Context, expID string, entry TrialLogEntry, h *trialHistory) error {
	diff := strings.ToValidUTF8(string(h.diff), "?")
	if len(h.diff) > evaluation.MaxDiffBytes {
		const marker = "\n[diff truncated]\n"
		diff = author.CutText(diff, evaluation.MaxDiffBytes-len(marker)) + marker
	}
	if diff == "" {
		diff = "[no verified diff]\n"
	}
	trace, err := json.Marshal(h.trace)
	if err != nil {
		return err
	}
	if len(trace) > evaluation.MaxTraceBytes {
		return fault(InvalidEvaluation, fmt.Errorf("trial %d trace exceeds the size limit", entry.Trial))
	}
	dir := trialDir(entry.Trial)
	if err := a.Ledger.PutExperimentObject(ctx, expID, dir+"patch.diff", []byte(diff)); err != nil {
		return fmt.Errorf("store trial %d diff: %w", entry.Trial, err)
	}
	if err := a.Ledger.PutExperimentObject(ctx, expID, dir+"trace.json", trace); err != nil {
		return fmt.Errorf("store trial %d trace: %w", entry.Trial, err)
	}
	return a.appendTrial(ctx, expID, entry)
}

// explorerLog pins the length of the append-only log for this request. If a
// peer finishes while the worker retries an upload, both write-once inputs
// (history and prompt) must still match the first attempt.
func (a *Activities) explorerLog(ctx context.Context, in StageExplorerInputsInput) ([]TrialLogEntry, error) {
	_, entries, err := a.log(ctx, in.ExpID)
	if err != nil {
		return nil, err
	}
	name := fmt.Sprintf("history-%s-%d.count", digest([]byte(in.TurnID)), in.Request)
	if err := a.putOnce(ctx, in.ExpID, name, []byte(strconv.Itoa(len(entries)))); err != nil {
		return nil, err
	}
	raw, err := a.need(ctx, in.ExpID, name)
	if err != nil {
		return nil, err
	}
	n, err := strconv.Atoi(string(raw))
	if err != nil || n < 0 || n > len(entries) {
		return nil, fmt.Errorf("experiment %s: invalid log length in %s", in.ExpID, name)
	}
	return entries[:n], nil
}

// history selects whole trials, newest first, from the same log snapshot as the
// prompt. Entries from before history was available have no files.
func (a *Activities) history(ctx context.Context, expID string, entries []TrialLogEntry) ([]byte, error) {
	raw := []byte{'['}
	for i := len(entries) - 1; i >= max(0, len(entries)-evaluation.MaxHistoryTrials); i-- {
		entry := entries[i]
		dir := trialDir(entry.Trial)
		diff, err := a.object(ctx, expID, dir+"patch.diff")
		if err != nil {
			return nil, err
		}
		if len(diff) == 0 {
			continue
		}
		trace, err := a.need(ctx, expID, dir+"trace.json")
		if err != nil {
			return nil, err
		}
		if len(diff) > evaluation.MaxDiffBytes || len(trace) > evaluation.MaxTraceBytes {
			return nil, fault(InvalidEvaluation, fmt.Errorf("trial %d exceeds the history limits", entry.Trial))
		}
		line, err := entry.Line()
		if err != nil {
			return nil, err
		}
		item, err := json.Marshal(evaluation.HistoryTrial{Trial: entry.Trial, Diff: string(diff), Outcome: line, Trace: trace})
		if err != nil {
			return nil, err
		}
		if len(raw)+len(item)+2 > evaluation.MaxHistoryBytes {
			break
		}
		if len(raw) > 1 {
			raw = append(raw, ',')
		}
		raw = append(raw, item...)
	}
	return append(raw, ']'), nil
}
