package experiment

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"

	"go.temporal.io/sdk/temporal"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
)

const contractYAML = `schema: experiment_contract_v1
issue_key: HOME-2806
target_area: projects/a
editable_paths:
  - projects/a/src/**
  - projects/a/*.txt
immutable_paths:
  - projects/a/src/conformance_test.rs
  - projects/a/bench
correctness_gate:
  timeout_s: 300
  checks:
    - name: unit
      cmd: "ci test -- //projects/a/..."
    - name: model
      cmd: "factory-model check projects/a/specs"
benchmark_gate:
  timeout_s: 180
  cmd: "bench --all"
  metric: p99_us
  direction: min
  min_delta_pct: 5.0
  confirm_runs: 3
  guard_metrics:
    - metric: cut_ms
      max_regression_pct: 5.0
execution:
  max_parallel_explorers: 3
  max_trials: 24
  plateau_limit: 6
  max_wall_clock_h: 8
  explorer_inbox_poll_s: 5
  budget_microdollars: 25000000
`

var (
	baseSHA      = strings.Repeat("a", 40)
	candidateSHA = strings.Repeat("b", 40)
)

func testContract(t *testing.T) Contract {
	t.Helper()
	c, err := ParseContract([]byte(contractYAML))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestParseContractExplorer(t *testing.T) {
	for _, tc := range []struct {
		cli, model string
	}{
		{"", "gpt-6.3-astra"},
		{"codex", "gpt-6.2-astra"},
		{"claude", ""},
		{"claude", "claude-sonnet-5-6"},
	} {
		raw := contractYAML + "  explorer_cli: " + tc.cli + "\n  explorer_model: " + tc.model + "\n"
		c, err := ParseContract([]byte(raw))
		if err != nil || c.Execution.ExplorerCLI != tc.cli || c.Execution.ExplorerModel != tc.model {
			t.Errorf("explorer %+v: got %+v, %v", tc, c.Execution, err)
		}
	}
	for _, fields := range []string{
		"explorer_cli: other",
		"explorer_model: claude-opus-5-6",
		"explorer_cli: codex\n  explorer_model: claude-opus-5-6",
		"explorer_cli: claude\n  explorer_model: gpt-6.3-astra",
		"explorer_model: gpt-",
		"explorer_model: gpt-6.3 astra",
		`explorer_model: "gpt-6.3\n"`,
		"explorer_model: gpt-" + strings.Repeat("a", 65),
	} {
		if _, err := ParseContract([]byte(contractYAML + "  " + fields + "\n")); err == nil || !strings.Contains(err.Error(), "explorer_") {
			t.Errorf("fields %q: got %v, want an explorer error", fields, err)
		}
	}
}

func TestParseContractRejects(t *testing.T) {
	testContract(t)
	for name, edit := range map[string][2]string{
		"schema":             {"contract_v1", "contract_v2"},
		"issue key":          {"HOME-2806", "home"},
		"unknown field":      {"target_area:", "extra: 1\ntarget_area:"},
		"no editable paths":  {"  - projects/a/src/**\n  - projects/a/*.txt\n", ""},
		"traversal":          {"projects/a/src/**", "projects/a/../b/**"},
		"leading traversal":  {"projects/a/src/**", "../b"},
		"absolute":           {"projects/a/src/**", "/etc/**"},
		"control character":  {"  - projects/a/src/**", `  - "projects/a\u0007"`},
		"partial globstar":   {"projects/a/src/**", "projects/a/src**"},
		"immutable escape":   {"projects/a/bench", "a/../bench"},
		"no gate 1":          {"  checks:\n    - name: unit\n      cmd: \"ci test -- //projects/a/...\"\n    - name: model\n      cmd: \"factory-model check projects/a/specs\"\n", ""},
		"empty gate 1 cmd":   {`"ci test -- //projects/a/..."`, `" "`},
		"duplicate check":    {"name: model", "name: unit"},
		"empty gate 2 cmd":   {`"bench --all"`, `""`},
		"direction":          {"direction: min", "direction: down"},
		"confirm runs":       {"confirm_runs: 3", "confirm_runs: 0"},
		"too many pairs":     {"confirm_runs: 3", "confirm_runs: 9"},
		"gate 1 timeout":     {"timeout_s: 300", "timeout_s: 0"},
		"gate 2 timeout":     {"timeout_s: 180", "timeout_s: -1"},
		"overflowing time":   {"timeout_s: 180", "timeout_s: 9223372036854775807"},
		"negative delta":     {"min_delta_pct: 5.0", "min_delta_pct: -1"},
		"delta is NaN":       {"min_delta_pct: 5.0", "min_delta_pct: .nan"},
		"negative guard":     {"max_regression_pct: 5.0", "max_regression_pct: -5"},
		"guard is primary":   {"metric: cut_ms", "metric: p99_us"},
		"metric name":        {"metric: p99_us", "metric: P99"},
		"no trials":          {"max_trials: 24", "max_trials: 0"},
		"no budget":          {"budget_microdollars: 25000000", "budget_microdollars: 0"},
		"second document":    {"schema:", "a: 1\n---\nschema:"},
		"trailing document":  {"25000000\n", "25000000\n---\na: 1\n"},
		"no execution limit": {"  max_wall_clock_h: 8\n", ""},
	} {
		raw := strings.Replace(contractYAML, edit[0], edit[1], 1)
		if raw == contractYAML {
			t.Fatalf("%s: the edit changes nothing", name)
		}
		if _, err := ParseContract([]byte(raw)); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

const replayYAML = `evaluator:
  mode: broker_replay
  model: claude-sonnet-5-6
  replay_budget_microdollars: 8000000
  meter_metric: p99_us
  unique_prs: 13
`

func TestParseContractEvaluator(t *testing.T) {
	live := strings.NewReplacer("bench --all", "gate stage-live", "factory-model check projects/a/specs", "gate stage-live").Replace(contractYAML)
	c, err := ParseContract([]byte(live + replayYAML))
	if err != nil {
		t.Fatal(err)
	}
	want := EvaluatorConfig{Mode: EvaluatorBrokerReplay, Model: "claude-sonnet-5-6", ReplayBudgetMicrodollars: 8_000_000, MeterMetric: "p99_us", UniquePRs: 13}
	if c.Evaluator != want || !slices.Equal(c.printedMetrics(), []string{"cut_ms"}) {
		t.Fatalf("evaluator = %+v, printed = %v", c.Evaluator, c.printedMetrics())
	}
	// Each arm has a turn of its own, so a long pair is legal, and it takes time.
	long := strings.Replace(live, "timeout_s: 180", "timeout_s: 3000", 1)
	if _, err := ParseContract([]byte(long)); err == nil {
		t.Fatal("three pairs of 3000 s fit in one turn")
	}
	if c, err = ParseContract([]byte(long + replayYAML)); err != nil {
		t.Fatal(err)
	}
	if got, min := int(c.MaxEvaluationTime().Seconds()), 300+7*3000+8*turnOverheadSeconds; got != min {
		t.Fatalf("evaluation time = %d s, want %d s", got, min)
	}
	if c, err := ParseContract([]byte(contractYAML + "evaluator: {mode: offline}\n")); err != nil || c.Evaluator.IsBrokerReplay() {
		t.Fatalf("offline = %+v, %v", c.Evaluator, err)
	}

	for name, edit := range map[string][2]string{
		"mode":                       {"broker_replay", "live"},
		"offline with a model":       {"broker_replay", "offline"},
		"no model":                   {"  model: claude-sonnet-5-6\n", ""},
		"another model":              {"claude-sonnet-5-6", "gpt-5"},
		"model with a flag":          {"claude-sonnet-5-6", `"claude-sonnet-5-6 --mcp-config x"`},
		"no replay budget":           {"replay_budget_microdollars: 8000000", "replay_budget_microdollars: 0"},
		"the whole budget":           {"replay_budget_microdollars: 8000000", "replay_budget_microdollars: 25000000"},
		"no meter metric":            {"  meter_metric: p99_us\n", ""},
		"unknown meter metric":       {"meter_metric: p99_us", "meter_metric: cost"},
		"no pull requests":           {"unique_prs: 13", "unique_prs: 0"},
		"too many pull requests":     {"unique_prs: 13", "unique_prs: 1001"},
		"unknown field":              {"unique_prs: 13", "unique_prs: 13\n  cap: 1"},
		"no replay in gate 1":        {`cmd: "ci test -- //projects/a/..."` + "\n    - name: model\n" + `      cmd: "gate stage-live"`, `cmd: "ci test -- //projects/a/..."`},
		"no replay in gate 2":        {"timeout_s: 180\n  cmd: \"gate stage-live\"", "timeout_s: 180\n  cmd: \"gate bench\""},
		"the meter is the only gate": {"  guard_metrics:\n    - metric: cut_ms\n      max_regression_pct: 5.0\n", ""},
	} {
		raw := strings.Replace(live+replayYAML, edit[0], edit[1], 1)
		if raw == live+replayYAML {
			t.Fatalf("%s: the edit changes nothing", name)
		}
		if _, err := ParseContract([]byte(raw)); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestValidatePatchPaths(t *testing.T) {
	c := testContract(t)
	for _, ok := range [][]string{
		{"projects/a/src/lib.rs"},
		{"projects/a/src/deep/er/x.rs", "projects/a/notes.txt"},
	} {
		if err := ValidatePatchPaths(c, ok); err != nil {
			t.Errorf("%v: %v", ok, err)
		}
	}
	c.EditablePaths = append(c.EditablePaths, "projects/a/**", "projects/factory/**")
	for name, paths := range map[string][]string{
		"empty":                   nil,
		"outside":                 {"projects/a/src/lib.rs", "projects/b/x"},
		"immutable wins":          {"projects/a/src/conformance_test.rs"},
		"below an immutable path": {"projects/a/bench/loopback_test.go"},
		"spec":                    {"projects/a/specs/cut.tla"},
		"invariants":              {"projects/a/INVARIANTS.yaml"},
		"evaluator code":          {"projects/factory/v2/worker/experiment/evaluate.go"},
		"evaluator runner":        {"projects/factory/v2/turn-agent/evaluate.go"},
		"traversal":               {"projects/a/src/../../b/x"},
		"absolute":                {"/projects/a/src/x"},
		"control character":       {"projects/a/src/x\ny"},
	} {
		err := ValidatePatchPaths(c, paths)
		wantFault(t, name, err, RejectedImmutableEdit)
		if len(paths) == 0 {
			continue
		}
		last := strings.Split(paths[len(paths)-1], "\n")[0]
		if err != nil && !strings.Contains(err.Error(), last) {
			t.Errorf("%s: %v does not name %s", name, err, last)
		}
	}
	many := slices.Repeat([]string{"x/" + strings.Repeat("y", 4000)}, 500)
	if err := ValidatePatchPaths(c, many); err == nil || len(err.Error()) > 4096 || !strings.Contains(err.Error(), "490 more") {
		t.Errorf("a large patch gives a large error of %d bytes", len(err.Error()))
	}
}

func wantFault(t *testing.T, name string, err error, kind string) {
	t.Helper()
	app, ok := err.(*temporal.ApplicationError) //nolint:errorlint // Temporal reads the outer error.
	if !ok || app.Type() != kind || !app.NonRetryable() {
		t.Errorf("%s: err = %v, want a non-retryable %s", name, err, kind)
	}
}

func TestMatchPath(t *testing.T) {
	for _, tc := range []struct {
		pattern, path string
		want          bool
	}{
		{"a/b", "a/b", true},
		{"a/b", "a/b/c", false},
		{"a/*", "a/b", true},
		{"a/*", "a/b/c", false},
		{"a/**", "a/b/c", true},
		{"a/**", "ab/c", false},
		{"a/**/z.go", "a/z.go", true},
		{"a/**/z.go", "a/b/c/z.go", true},
		{"**/specs/**", "specs/x", true},
		{"**/specs/**", "a/specs/b/x", true},
		{"**/specs/**", "a/myspecs/x", false},
		{"a/*_test.go", "a/x_test.go", true},
		{"a/*_test.go", "a/x_test.go.bak", false},
		{"a/x*x", "a/x", false},
		{"a/*b*c", "a/abxbc", true},
		{"a/[b].ts", "a/b.ts", false},
	} {
		if got := matchPath(tc.pattern, tc.path); got != tc.want {
			t.Errorf("matchPath(%q, %q) = %t", tc.pattern, tc.path, got)
		}
	}
}

// fakeEvaluator returns scripted reports and records the calls.
type fakeEvaluator struct {
	gate1    Gate1Report
	gate1Err error
	single   float64             // p99_us of the first run
	guard    float64             // cut_ms of the first run
	pairs    [][2][2]float64     // for each pair: {base, candidate}, each {p99_us, cut_ms}
	change   func(*MetricReport) // changes each metric report

	gate1Calls int
	orders     [][]evaluation.Arm
}

func (f *fakeEvaluator) Gate1(context.Context) (Gate1Report, error) {
	f.gate1Calls++
	return f.gate1, f.gate1Err
}

func (f *fakeEvaluator) Measure(_ context.Context, order []evaluation.Arm) (MetricReport, error) {
	f.orders = append(f.orders, order)
	report := MetricReport{Schema: evaluation.MetricSchema}
	for i, arm := range order {
		sha, side := candidateSHA, 1
		if arm == evaluation.ArmBaseline {
			sha, side = baseSHA, 0
		}
		values := [2]float64{f.single, f.guard}
		if len(order) > 1 {
			values = f.pairs[i/2][side]
		}
		report.Runs = append(report.Runs, evaluation.MetricRun{
			Arm: arm, CommitSHA: sha, Metrics: map[string]float64{"p99_us": values[0], "cut_ms": values[1]},
		})
	}
	if f.change != nil {
		f.change(&report)
	}
	return report, nil
}

func passedGate1() Gate1Report {
	return Gate1Report{Schema: evaluation.Gate1Schema, Status: evaluation.StatusComplete, CommitSHA: candidateSHA, Checks: []evaluation.CheckResult{
		{Name: "unit", Status: evaluation.CheckPassed}, {Name: "model", Status: evaluation.CheckPassed},
	}}
}

func testTrial() Trial {
	return Trial{
		Number: 7, Explorer: "exp-HOME-2806-e2", BaseSHA: baseSHA, CandidateSHA: candidateSHA, Hypothesis: "pack the lock shard",
		Microdollars: 1840000, BestMetrics: map[string]float64{"p99_us": 100, "cut_ms": 10},
	}
}

func same(pair [2][2]float64) [][2][2]float64 { return slices.Repeat([][2][2]float64{pair}, 3) }

func TestEvaluateCandidate(t *testing.T) {
	good := same([2][2]float64{{100, 10}, {80, 10}})
	for _, tc := range []struct {
		name     string
		ev       fakeEvaluator
		contract func(*Contract)
		decision string
		check    string
		guard    string
		measures int
		delta    float64
	}{
		{name: "confirmed", ev: fakeEvaluator{single: 80, guard: 10, pairs: good}, decision: DecisionKept, measures: 2, delta: -20},
		{
			name: "one noisy pair does not hide a gain", decision: DecisionKept, measures: 2, delta: -20,
			ev: fakeEvaluator{single: 80, guard: 10, pairs: [][2][2]float64{{{100, 10}, {80, 10}}, {{100, 10}, {300, 99}}, {{100, 10}, {80, 10}}}},
		},
		{
			name: "a single spike", decision: DecisionUnconfirmed, measures: 2, delta: -1,
			ev: fakeEvaluator{single: 60, guard: 10, pairs: [][2][2]float64{{{100, 10}, {60, 10}}, {{100, 10}, {99, 10}}, {{100, 10}, {101, 10}}}},
		},
		{name: "a fast node is no gain", ev: fakeEvaluator{single: 60, guard: 10, pairs: same([2][2]float64{{60, 10}, {60, 10}})}, decision: DecisionUnconfirmed, measures: 2},
		{name: "too small", ev: fakeEvaluator{single: 95.1, guard: 10}, decision: DecisionNoImprovement, measures: 1, delta: -4.9},
		{name: "slower", ev: fakeEvaluator{single: 120, guard: 10}, decision: DecisionNoImprovement, measures: 1, delta: 20},
		{name: "guard in the first run", ev: fakeEvaluator{single: 50, guard: 11}, decision: DecisionGuardRegression, guard: "cut_ms", measures: 1, delta: -50},
		{name: "guard in the pairs", ev: fakeEvaluator{single: 80, guard: 10, pairs: same([2][2]float64{{100, 10}, {80, 11}})}, decision: DecisionGuardRegression, guard: "cut_ms", measures: 2, delta: -20},
		{
			name: "more is better", decision: DecisionKept, measures: 2, delta: 20,
			contract: func(c *Contract) { c.BenchmarkGate.Direction = DirectionMax },
			ev:       fakeEvaluator{single: 120, guard: 10, pairs: same([2][2]float64{{100, 10}, {120, 10}})},
		},
		{
			name: "a guard where more is better", decision: DecisionGuardRegression, guard: "cut_ms", measures: 1, delta: -20,
			contract: func(c *Contract) { c.BenchmarkGate.GuardMetrics[0].Direction = DirectionMax },
			ev:       fakeEvaluator{single: 80, guard: 9},
		},
		{
			name: "no change with no minimum", decision: DecisionNoImprovement, measures: 1,
			contract: func(c *Contract) { c.BenchmarkGate.MinDeltaPct = 0 },
			ev:       fakeEvaluator{single: 100, guard: 10},
		},
		{
			name: "gate 1 fails", decision: DecisionGate1, check: "model",
			ev: fakeEvaluator{gate1: Gate1Report{Schema: evaluation.Gate1Schema, Status: evaluation.StatusPartial, CommitSHA: candidateSHA, Checks: []evaluation.CheckResult{
				{Name: "unit", Status: evaluation.CheckPassed}, {Name: "model", Status: evaluation.CheckFailed, ExitCode: 1},
			}}},
		},
		{
			name: "a check did not run", decision: DecisionGate1, check: "model",
			ev: fakeEvaluator{gate1: Gate1Report{Schema: evaluation.Gate1Schema, Status: evaluation.StatusComplete, CommitSHA: candidateSHA, Checks: []evaluation.CheckResult{
				{Name: "unit", Status: evaluation.CheckPassed},
			}}},
		},
		{
			name: "a check timed out", decision: DecisionGate1, check: "unit",
			ev: fakeEvaluator{gate1: Gate1Report{Schema: evaluation.Gate1Schema, Status: evaluation.StatusPartial, CommitSHA: candidateSHA, Checks: []evaluation.CheckResult{
				{Name: "unit", Status: evaluation.CheckPassed, TimedOut: true},
			}}},
		},
		{
			name: "a timeout with the exit code of a stale evaluator", decision: DecisionGate1, check: "unit",
			ev: fakeEvaluator{gate1: Gate1Report{Schema: evaluation.Gate1Schema, Status: evaluation.StatusPartial, CommitSHA: candidateSHA, Checks: []evaluation.CheckResult{
				{Name: "unit", Status: evaluation.CheckFailed, ExitCode: evaluation.EvaluatorMismatchExitCode, TimedOut: true},
			}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, ev, trial := testContract(t), tc.ev, testTrial()
			if tc.contract != nil {
				tc.contract(&c)
			}
			if ev.gate1.Schema == "" {
				ev.gate1 = passedGate1()
			}
			res, err := EvaluateCandidate(t.Context(), c, trial, &ev)
			if err != nil {
				t.Fatal(err)
			}
			if res.Decision != tc.decision || res.FailedCheck != tc.check || res.FailedGuard != tc.guard {
				t.Fatalf("result = %+v", res)
			}
			if ev.gate1Calls != 1 || len(ev.orders) != tc.measures {
				t.Fatalf("%d Gate 1 calls and %d Gate 2 calls, want 1 and %d", ev.gate1Calls, len(ev.orders), tc.measures)
			}
			if kept := tc.decision == DecisionKept; (res.BestSHA == candidateSHA) != kept || (res.BestSHA == baseSHA) == kept {
				t.Fatalf("best_sha = %s after %s", res.BestSHA, res.Decision)
			}
			if tc.decision != DecisionKept && res.BestMetrics["p99_us"] != 100 {
				t.Fatalf("a discarded candidate moved best_metric: %v", res.BestMetrics)
			}
			if tc.measures == 2 && !slices.Equal(ev.orders[1], []evaluation.Arm{"baseline", "candidate", "candidate", "baseline", "baseline", "candidate"}) {
				t.Fatalf("order = %v", ev.orders[1])
			}
			entries, err := ParseTrialLog([]byte(res.LogLine))
			if err != nil || len(entries) != 1 || entries[0].Decision != tc.decision || entries[0].Trial != 7 || entries[0].Microdollars != 1840000 {
				t.Fatalf("log = %s, err = %v", res.LogLine, err)
			}
			if tc.measures > 0 && math.Abs(*entries[0].DeltaPct-tc.delta) > 1e-9 {
				t.Fatalf("delta_pct = %v, want %v", *entries[0].DeltaPct, tc.delta)
			}
		})
	}
}

// A fault of the evaluator is no decision, so it never advances best_sha.
func TestEvaluateCandidateFailsClosed(t *testing.T) {
	outage := errors.New("outage")
	for name, tc := range map[string]struct {
		change   func(*Trial, *fakeEvaluator)
		measures int
	}{
		"gate 1 outage":     {change: func(_ *Trial, f *fakeEvaluator) { f.gate1Err = outage }},
		"other commit":      {change: func(_ *Trial, f *fakeEvaluator) { f.gate1.CommitSHA = baseSHA }},
		"other schema":      {change: func(_ *Trial, f *fakeEvaluator) { f.gate1.Schema = "" }},
		"other check":       {change: func(_ *Trial, f *fakeEvaluator) { f.gate1.Checks[0].Name = "easy" }},
		"partial but green": {change: func(_ *Trial, f *fakeEvaluator) { f.gate1.Status = evaluation.StatusPartial }},
		"stale evaluator": {change: func(_ *Trial, f *fakeEvaluator) {
			f.gate1.Status = evaluation.StatusPartial
			f.gate1.Checks[1].Status, f.gate1.Checks[1].ExitCode = evaluation.CheckFailed, evaluation.EvaluatorMismatchExitCode
		}},
		"missing run":  {measures: 1, change: func(_ *Trial, f *fakeEvaluator) { f.change = func(r *MetricReport) { r.Runs = nil } }},
		"swapped arm":  {measures: 1, change: func(_ *Trial, f *fakeEvaluator) { f.change = func(r *MetricReport) { r.Runs[0].Arm = "baseline" } }},
		"wrong commit": {measures: 1, change: func(_ *Trial, f *fakeEvaluator) { f.change = func(r *MetricReport) { r.Runs[0].CommitSHA = baseSHA } }},
		"missing guard": {measures: 1, change: func(_ *Trial, f *fakeEvaluator) {
			f.change = func(r *MetricReport) { delete(r.Runs[0].Metrics, "cut_ms") }
		}},
		"zero baseline": {measures: 1, change: func(tr *Trial, _ *fakeEvaluator) { tr.BestMetrics["p99_us"] = 0 }},
	} {
		ev, trial := fakeEvaluator{gate1: passedGate1(), single: 80, guard: 10}, testTrial()
		tc.change(&trial, &ev)
		res, err := EvaluateCandidate(t.Context(), testContract(t), trial, &ev)
		if err == nil || res.Decision != "" || res.BestSHA != "" || len(ev.orders) != tc.measures {
			t.Errorf("%s: result = %+v, err = %v, %d measurements", name, res, err, len(ev.orders))
		}
	}
	trial := testTrial()
	delete(trial.BestMetrics, "cut_ms")
	ev := fakeEvaluator{gate1: passedGate1()}
	if _, err := EvaluateCandidate(t.Context(), testContract(t), trial, &ev); err == nil || ev.gate1Calls != 0 {
		t.Errorf("a trial without a guard baseline: err = %v, %d calls", err, ev.gate1Calls)
	}
}

func TestAppendTrialLog(t *testing.T) {
	check, metric := "unit", 80.0
	first := TrialLogEntry{Trial: 1, BaseSHA: baseSHA, CandidateSHA: candidateSHA, Gate1Status: gate1Fail, Gate1FailedCheck: &check, Decision: DecisionGate1}
	log, err := AppendTrialLog(nil, first)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), `"gate2_metric":null`) || strings.Count(string(log), "\n") != 1 {
		t.Fatalf("log = %s", log)
	}
	second := TrialLogEntry{
		Trial: 2, BaseSHA: baseSHA, CandidateSHA: candidateSHA, Hypothesis: strings.Repeat("h\n", 1000), Gate1Status: gate1Pass,
		Gate2Metric: &metric, BaselineMetric: &metric, DeltaPct: &metric, Decision: DecisionKept,
	}
	both, err := AppendTrialLog(log, second)
	if err != nil || !strings.HasPrefix(string(both), string(log)) || strings.Count(string(both), "\n") != 2 {
		t.Fatalf("log = %s, err = %v", both, err)
	}
	if _, err := AppendTrialLog(both, second); err == nil {
		t.Error("trial 2 is in the log two times")
	}
	if _, err := AppendTrialLog(both[:len(both)-1], second); err == nil {
		t.Error("the log accepts a cut line")
	}
	first.Gate2Metric = &metric
	if _, err := AppendTrialLog(nil, first); err == nil {
		t.Error("a Gate 1 discard has a metric")
	}
}

func TestParetoArchive(t *testing.T) {
	g := BenchmarkGate{Metric: "cost", Direction: DirectionMin, GuardMetrics: []GuardMetric{
		{Metric: "recall", Direction: DirectionMax}, {Metric: "allocs"},
	}}
	point := func(sha string, cost, recall, allocs float64, kept bool) ArchiveEntry {
		return g.entry(sha, map[string]float64{"cost": cost, "recall": recall, "allocs": allocs}, kept)
	}
	winner := point("w", 90, 100, 5, true)
	steps := []ArchiveEntry{
		point("b", 60, 80, 6, false),
		point("a", 60, 80, 6, false), // equal scores
		point("d", 65, 79, 6, false), // dominated by a
		point("c", 65, 79, 4, false), // fewer allocations
	}
	var a Archive
	for _, p := range steps {
		a = a.Add(p)
	}
	if len(a) != 2 || a[0].SHA != "a" || a[1].SHA != "c" || a.Winner() != nil {
		t.Fatalf("unexpected frontier before confirmation: %+v", a)
	}
	if values := a[0].metrics(g); values["cost"] != 60 || values["recall"] != 80 || values["allocs"] != 6 {
		t.Fatalf("metrics = %v", values)
	}
	a = a.Add(winner).Add(point("noise", 1, 100, 1, false))
	if len(a) != 3 || a.Winner().SHA != "w" || a.Find("noise") != nil {
		t.Fatalf("a failed confirmation displaced the winner: %+v", a)
	}
	a = a.Add(point("w", 55, 50, 7, false))
	if a.Winner() == nil || !slices.Equal(a.Winner().Scores, winner.Scores) {
		t.Fatalf("a duplicate SHA lost its confirmation: %+v", a)
	}
	a = a.Add(point("better", 50, 100, 3, true))
	if len(a) != 1 || a.Winner().SHA != "better" {
		t.Fatalf("dominated entries survived: %+v", a)
	}
}

func TestParetoArchiveEviction(t *testing.T) {
	points := []ArchiveEntry{
		{SHA: "safe", Scores: []float64{1, 6}, Kept: true},
		{SHA: "b", Scores: []float64{2, 5}},
		{SHA: "c", Scores: []float64{3, 4}},
		{SHA: "d", Scores: []float64{4, 3}},
		{SHA: "e", Scores: []float64{5, 2}},
		{SHA: "f", Scores: []float64{6, 1}},
	}
	for range 2 {
		var a Archive
		for _, p := range points {
			a = a.Add(p)
			if len(a) > 4 {
				t.Fatalf("archive exceeded K: %+v", a)
			}
		}
		if len(a) != 4 || a[0].SHA != "f" || a[1].SHA != "e" || a[2].SHA != "d" || a[3].SHA != "safe" || a.Winner().SHA != "safe" {
			t.Fatalf("eviction changed the frontier: %+v", a)
		}
		slices.Reverse(points)
	}
}

func TestArchiveRejectsCumulativeGuardLoss(t *testing.T) {
	g := BenchmarkGate{Metric: "cost", Direction: DirectionMin, MinDeltaPct: 5, GuardMetrics: []GuardMetric{{Metric: "allocs", MaxRegressionPct: 5}}}
	in := RunTrialInput{BestSHA: baseSHA, BaselineMetrics: map[string]float64{"cost": 100, "allocs": 100}, BestMetrics: map[string]float64{"cost": 80, "allocs": 104}}
	in.Archive = Archive{g.entry(baseSHA, in.BestMetrics, true)}
	result := Result{Decision: DecisionKept, measured: map[string]float64{"cost": 70, "allocs": 108}, Log: TrialLogEntry{CandidateSHA: candidateSHA}}
	step, err := in.archiveCandidate(g, &result)
	if err != nil || step == nil || step.Kept || result.Decision != DecisionGuardRegression || result.FailedGuard != "allocs" || result.BestSHA != baseSHA {
		t.Fatalf("step = %+v, result = %+v, err = %v", step, result, err)
	}
}

func TestHoldoutContract(t *testing.T) {
	const settings = "  holdout: {name: sample-v1, max_prs: 8}\n"
	const last = "    - {name: private, cmd: gate stage-holdout}\n"
	live := strings.NewReplacer("bench --all", "gate stage-live", "factory-model check projects/a/specs", "gate stage-live",
		"benchmark_gate:", last+"benchmark_gate:").Replace(contractYAML)
	raw := live + replayYAML + settings
	if _, err := ParseContract([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string][2]string{
		"missing package setting":      {settings, ""},
		"missing private check":        {last, ""},
		"private before another check": {last, last + "    - {name: later, cmd: true}\n"},
		"repeated":                     {last, "    - {name: extra, cmd: gate stage-holdout}\n" + last},
		"no visible check":             {"gate stage-live", "gate unit"},
		"offline":                      {replayYAML, "evaluator:\n  mode: offline\n"},
		"path":                         {"sample-v1", "../other"},
		"empty":                        {"sample-v1", `""`},
		"missing count":                {", max_prs: 8", ""},
		"too many":                     {"max_prs: 8", "max_prs: 1001"},
		"no controls":                  {"max_prs: 8", "max_prs: 1"},
		"unknown field":                {"max_prs: 8", "max_prs: 8, extra: true"},
	} {
		if _, err := ParseContract([]byte(strings.Replace(raw, edit[0], edit[1], 1))); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	for _, cmd := range []string{"bench --all", "factory-model check projects/a/specs"} {
		if _, err := ParseContract([]byte(strings.Replace(contractYAML, cmd, "gate stage-holdout", 1))); err == nil {
			t.Errorf("accepted stage-holdout instead of %s offline", cmd)
		}
	}
}
