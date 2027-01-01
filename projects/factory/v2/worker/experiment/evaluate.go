// invariant: HOME-2806-2
// invariant: HOME-2849-2

package experiment

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
)

// The reports have one definition, which the evaluator actor also uses.
type (
	// Gate1Report is coverage.json of the evaluator.
	Gate1Report = evaluation.Gate1Report
	// MetricReport is metric.json of the evaluator.
	MetricReport = evaluation.MetricReport
)

// Evaluator runs the stages of one candidate. Each call uses one actor, so all
// runs of one Measure call share one node.
type Evaluator interface {
	Gate1(ctx context.Context) (Gate1Report, error)
	Measure(ctx context.Context, order []evaluation.Arm) (MetricReport, error)
}

// Trial is one verified candidate and the best commit that it must beat.
type Trial struct {
	Number       int
	Explorer     string
	BaseSHA      string // best_sha: the base of the candidate and the A side of each pair
	CandidateSHA string
	Hypothesis   string
	Microdollars int64
	// BestMetrics has best_metric and the value of each guard at BaseSHA.
	BestMetrics map[string]float64
}

// Result is the decision of the controller about a trial. BestSHA and
// BestMetrics are those of the candidate only when it is kept.
type Result struct {
	// measured stays inside RunTrial, including for a discarded trial.
	measured    map[string]float64
	Decision    string             `json:"decision"`
	FailedCheck string             `json:"failed_check,omitempty"`
	FailedGuard string             `json:"failed_guard,omitempty"`
	BestSHA     string             `json:"best_sha"`
	BestMetrics map[string]float64 `json:"best_metrics"`
	Log         TrialLogEntry      `json:"log"`
	// LogLine is the line for experiment_log.jsonl.
	LogLine string                     `json:"log_line"`
	Profile *evaluation.ProfileSummary `json:"profile,omitempty"`
}

// EvaluateCandidate grades one candidate:
//
//	Gate 1 -> one run against best_metric -> confirm_runs A/B pairs -> kept
//
// A failure of the evaluator is an error. It is no decision about the candidate
// (FACT-10).
func EvaluateCandidate(ctx context.Context, c Contract, t Trial, ev Evaluator) (Result, error) {
	gate := c.BenchmarkGate
	if err := t.validate(gate); err != nil {
		return Result{}, err
	}
	result := func(decision string, change func(*Result)) (Result, error) {
		res := Result{Decision: decision, BestSHA: t.BaseSHA, BestMetrics: t.BestMetrics, Log: TrialLogEntry{
			Trial: t.Number, Explorer: t.Explorer, BaseSHA: t.BaseSHA, CandidateSHA: t.CandidateSHA,
			Hypothesis: t.Hypothesis, Gate1Status: gate1Pass, Decision: decision, Microdollars: t.Microdollars,
		}}
		change(&res)
		line, err := res.Log.Line()
		if err != nil {
			return Result{}, err
		}
		res.LogLine = string(line)
		return res, nil
	}

	// An error of the evaluator goes back unwrapped, so Temporal sees its type.
	report, err := ev.Gate1(ctx)
	if err != nil {
		return Result{}, err
	}
	failed, err := c.failedCheck(t.CandidateSHA, report)
	if err != nil {
		return Result{}, badReport("gate 1", err)
	}
	if mismatched(report, failed) {
		// The baseline of an experiment fails first, and a patch cannot change a file
		// that the evaluator pins. So this says nothing about the candidate.
		return Result{}, fault(EvaluatorStale, fmt.Errorf("the evaluator template does not match candidate %s (check %q exited %d): update evaluator_template",
			t.CandidateSHA, failed, evaluation.EvaluatorMismatchExitCode))
	}
	if failed != "" {
		return result(DecisionGate1, func(r *Result) {
			r.FailedCheck = failed
			r.Log.Gate1Status, r.Log.Gate1FailedCheck = gate1Fail, &failed
		})
	}

	_, first, err := measure(ctx, ev, gate, t, []evaluation.Arm{evaluation.ArmCandidate})
	if err != nil {
		return Result{}, err
	}
	cmp, err := compare(gate, t.BestMetrics, first.metrics[0])
	if err != nil {
		return Result{}, badReport("gate 2", err)
	}
	profile := first.profile
	measured := func(decision string, cmp comparison, base, candidate float64, change func(*Result)) (Result, error) {
		return result(decision, func(r *Result) {
			r.Profile = profile
			r.Log.BaselineMetric, r.Log.Gate2Metric, r.Log.DeltaPct = &base, &candidate, &cmp.delta
			change(r)
		})
	}
	single := func(decision, guard string) (Result, error) {
		return measured(decision, cmp, t.BestMetrics[gate.Metric], first.metrics[0][gate.Metric], func(r *Result) {
			r.FailedGuard, r.measured = guard, first.metrics[0]
		})
	}
	if !cmp.improves(gate) {
		return single(DecisionNoImprovement, "")
	}
	if guard := cmp.regressed(gate); guard != "" {
		return single(DecisionGuardRegression, guard)
	}

	base, candidate, err := measure(ctx, ev, gate, t, pairedOrder(gate.ConfirmRuns))
	if err != nil {
		return Result{}, err
	}
	if candidate.profile != nil {
		profile = candidate.profile
	}
	confirmed, err := comparePairs(gate, base.metrics, candidate.metrics)
	if err != nil {
		return Result{}, badReport("confirm", err)
	}
	baseMedians, best := medians(gate.metricNames(), base.metrics), medians(gate.metricNames(), candidate.metrics)
	paired := func(decision string, change func(*Result)) (Result, error) {
		return measured(decision, confirmed, baseMedians[gate.Metric], best[gate.Metric], func(r *Result) {
			r.measured = best
			change(r)
		})
	}
	if !confirmed.improves(gate) {
		return paired(DecisionUnconfirmed, func(*Result) {})
	}
	if guard := confirmed.regressed(gate); guard != "" {
		return paired(DecisionGuardRegression, func(r *Result) { r.FailedGuard = guard })
	}
	return paired(DecisionKept, func(r *Result) { r.BestSHA, r.BestMetrics = t.CandidateSHA, best })
}

// badReport is a fault that a second attempt cannot repair, because an evaluator
// turn runs one time.
func badReport(stage string, err error) error {
	return fault(EvaluatorTurnFailed, fmt.Errorf("%s: %w", stage, err))
}

func (t Trial) validate(g BenchmarkGate) error {
	if !evaluation.ValidSHA(t.BaseSHA) || !evaluation.ValidSHA(t.CandidateSHA) || t.BaseSHA == t.CandidateSHA {
		return errors.New("trial: base and candidate must be two full commit IDs")
	}
	for _, name := range g.metricNames() {
		if v, ok := t.BestMetrics[name]; !ok || !finite(v) {
			return fmt.Errorf("trial: the best commit has no value for %s", name)
		}
	}
	return nil
}

// failedCheck names the first check that did not pass. It returns "" only when
// the report is complete and holds each check of the contract, passed.
func (c Contract) failedCheck(sha string, r Gate1Report) (string, error) {
	g := c.CorrectnessGate
	invalid := func(format string, args ...any) (string, error) {
		if c.Evaluator.Holdout != nil {
			return "", errors.New("invalid private replay report")
		}
		return "", fmt.Errorf(format, args...)
	}
	if r.Schema != evaluation.Gate1Schema {
		return invalid("the report has the schema %q", r.Schema)
	}
	if r.CommitSHA != sha {
		return invalid("the report is about commit %q", r.CommitSHA)
	}
	if len(r.Checks) > len(g.Checks) {
		return "", errors.New("the report has more checks than the contract")
	}
	for i, got := range r.Checks {
		if got.Name != g.Checks[i].Name {
			return invalid("the report has check %q in place of %q", got.Name, g.Checks[i].Name)
		}
		if got.Status != evaluation.CheckPassed || got.ExitCode != 0 || got.TimedOut {
			return got.Name, nil
		}
	}
	if len(r.Checks) < len(g.Checks) {
		return g.Checks[len(r.Checks)].Name, nil // it did not run
	}
	if r.Status != evaluation.StatusComplete {
		return invalid("each check passed, but the report is %q", r.Status)
	}
	return "", nil
}

// mismatched reports whether the failed check blames the image of the evaluator.
func mismatched(r Gate1Report, failed string) bool {
	return slices.ContainsFunc(r.Checks, func(c evaluation.CheckResult) bool { return c.Name == failed && c.EvaluatorMismatch() })
}

// Each arm keeps the first available profile as one sample. The decision
// still uses every metric run.
type measurement struct {
	metrics []map[string]float64
	profile *evaluation.ProfileSummary
}

// measure runs the benchmark in the given order. It returns the metrics of each
// side in the order of the pairs.
func measure(ctx context.Context, ev Evaluator, g BenchmarkGate, t Trial, order []evaluation.Arm) (base, candidate measurement, err error) {
	report, err := ev.Measure(ctx, slices.Clone(order))
	if err != nil {
		return base, candidate, err
	}
	refuse := func(format string, args ...any) (measurement, measurement, error) {
		return measurement{}, measurement{}, badReport("gate 2", fmt.Errorf(format, args...))
	}
	if report.Schema != evaluation.MetricSchema {
		return refuse("the report has the schema %q", report.Schema)
	}
	if len(report.Runs) != len(order) {
		return refuse("the report has %d runs, want %d", len(report.Runs), len(order))
	}
	for i, run := range report.Runs {
		sha := t.CandidateSHA
		if order[i] == evaluation.ArmBaseline {
			sha = t.BaseSHA
		}
		if run.Arm != order[i] || run.CommitSHA != sha {
			return refuse("run %d is %s at %q, want %s at %s", i+1, run.Arm, run.CommitSHA, order[i], sha)
		}
		for _, name := range g.metricNames() {
			if v, ok := run.Metrics[name]; !ok || !finite(v) {
				return refuse("run %d has no value for %s", i+1, name)
			}
		}
		side := &candidate
		if run.Arm == evaluation.ArmBaseline {
			side = &base
		}
		side.metrics = append(side.metrics, run.Metrics)
		if side.profile == nil {
			side.profile = run.Profile
		}
	}
	return base, candidate, nil
}
