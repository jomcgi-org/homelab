// Package experiment holds the immutable oracle of RFC 4: the experiment
// contract, the path check of a candidate, and the two-stage evaluation. It
// runs in author-apply. An explorer never grades itself (OPT-2, OPT-4).
package experiment

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
)

// ContractSchema is the only schema that ParseContract accepts.
const ContractSchema = "experiment_contract_v1"

// Directions of a metric.
const (
	DirectionMin = "min"
	DirectionMax = "max"
)

const (
	maxContractBytes = 8 << 10
	maxPatterns      = 64
	maxChecks        = 32
	maxGuards        = 16
	maxNameBytes     = 64
	maxConfirmRuns   = 32

	// The limits below bound the state and the log of ExperimentWorkflow.
	maxParallelExplorers = 8
	maxTrialsLimit       = 500

	defaultInboxPollS = 5

	// maxTurnSeconds is below the lifetime of a turn grant (one hour).
	maxTurnSeconds = 3300
	// turnOverheadSeconds covers the actor start, the checkouts and the upload.
	turnOverheadSeconds = 300
)

// Contract is experiment_contract_v1 (RFC 4 section 4).
type Contract struct {
	Schema          string          `yaml:"schema"`
	IssueKey        string          `yaml:"issue_key"`
	TargetArea      string          `yaml:"target_area"`
	EditablePaths   []string        `yaml:"editable_paths"`
	ImmutablePaths  []string        `yaml:"immutable_paths"`
	CorrectnessGate CorrectnessGate `yaml:"correctness_gate"`
	BenchmarkGate   BenchmarkGate   `yaml:"benchmark_gate"`
	Execution       ExecutionLimits `yaml:"execution"`
}

// CorrectnessGate is Gate 1. TimeoutS bounds all checks together.
type CorrectnessGate struct {
	TimeoutS int                `yaml:"timeout_s"`
	Checks   []evaluation.Check `yaml:"checks"`
}

// BenchmarkGate is Gate 2. TimeoutS bounds each run of the benchmark.
type BenchmarkGate struct {
	TimeoutS     int           `yaml:"timeout_s"`
	Cmd          string        `yaml:"cmd"`
	Metric       string        `yaml:"metric"`
	Direction    string        `yaml:"direction"`
	MinDeltaPct  float64       `yaml:"min_delta_pct"`
	ConfirmRuns  int           `yaml:"confirm_runs"`
	TargetValue  *float64      `yaml:"target_value"`
	GuardMetrics []GuardMetric `yaml:"guard_metrics"`
}

// GuardMetric bounds the regression of a second metric. Its direction is min
// when the contract gives none.
type GuardMetric struct {
	Metric           string  `yaml:"metric"`
	Direction        string  `yaml:"direction"`
	MaxRegressionPct float64 `yaml:"max_regression_pct"`
}

// ExecutionLimits bound the loop of ExperimentWorkflow.
type ExecutionLimits struct {
	MaxParallelExplorers int     `yaml:"max_parallel_explorers"`
	MaxTrials            int     `yaml:"max_trials"`
	PlateauLimit         int     `yaml:"plateau_limit"`
	MaxWallClockH        float64 `yaml:"max_wall_clock_h"`
	ExplorerInboxPollS   int     `yaml:"explorer_inbox_poll_s"`
	BudgetMicrodollars   int64   `yaml:"budget_microdollars"`
}

var issueKeyRE = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[0-9]+$`)

// ParseContract decodes one strict YAML document and validates it.
func ParseContract(raw []byte) (Contract, error) {
	var c Contract
	if len(raw) > maxContractBytes {
		return c, fmt.Errorf("experiment contract: %d bytes is over the limit of %d", len(raw), maxContractBytes)
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return Contract{}, fmt.Errorf("experiment contract: %w", err)
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return Contract{}, errors.New("experiment contract: want exactly one YAML document")
	}
	if c.Execution.ExplorerInboxPollS == 0 {
		c.Execution.ExplorerInboxPollS = defaultInboxPollS
	}
	if err := c.Validate(); err != nil {
		return Contract{}, err
	}
	return c, nil
}

// Validate reports every fault of the contract together.
func (c Contract) Validate() error {
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if c.Schema != ContractSchema {
		bad("schema %q is not %s", c.Schema, ContractSchema)
	}
	if !issueKeyRE.MatchString(c.IssueKey) {
		bad("issue_key %q is not an issue key", c.IssueKey)
	}
	if err := checkRelativePath(c.TargetArea); err != nil {
		bad("target_area: %w", err)
	}
	if len(c.EditablePaths) == 0 {
		bad("editable_paths is empty")
	}
	for _, list := range []struct {
		name     string
		patterns []string
	}{{"editable_paths", c.EditablePaths}, {"immutable_paths", c.ImmutablePaths}} {
		if len(list.patterns) > maxPatterns {
			bad("%s has more than %d entries", list.name, maxPatterns)
		}
		for _, p := range list.patterns {
			if err := checkPattern(p); err != nil {
				bad("%s: %w", list.name, err)
			}
		}
	}
	errs = append(errs, c.CorrectnessGate.validate()...)
	errs = append(errs, c.BenchmarkGate.validate()...)
	errs = append(errs, c.Execution.validate()...)
	if len(errs) > 0 {
		return fmt.Errorf("experiment contract: %w", errors.Join(errs...))
	}
	return nil
}

func (g CorrectnessGate) validate() (errs []error) {
	bad := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf("correctness_gate: "+format, args...))
	}
	if limit := maxTurnSeconds - turnOverheadSeconds; g.TimeoutS <= 0 || g.TimeoutS > limit {
		bad("timeout_s must be 1 to %d", limit)
	}
	if len(g.Checks) == 0 || len(g.Checks) > maxChecks {
		bad("needs 1 to %d checks", maxChecks)
	}
	seen := map[string]bool{}
	for _, check := range g.Checks {
		if strings.TrimSpace(check.Name) == "" || len(check.Name) > maxNameBytes || !printable(check.Name) {
			bad("a check has the bad name %q", check.Name)
		}
		if seen[check.Name] {
			bad("check %q is there two times", check.Name)
		}
		seen[check.Name] = true
		if err := checkCommand(check.Cmd); err != nil {
			bad("check %q: %w", check.Name, err)
		}
	}
	return errs
}

func (g BenchmarkGate) validate() (errs []error) {
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf("benchmark_gate: "+format, args...)) }
	limit := maxTurnSeconds - turnOverheadSeconds
	switch {
	case g.TimeoutS <= 0 || g.TimeoutS > limit:
		bad("timeout_s must be 1 to %d", limit)
	case g.ConfirmRuns < 1 || g.ConfirmRuns > maxConfirmRuns:
		bad("confirm_runs must be 1 to %d", maxConfirmRuns)
	case 2*g.ConfirmRuns*g.TimeoutS > limit:
		// One actor runs all pairs, so that they share one node.
		bad("%d pairs of %d s do not fit in one turn of %d s", g.ConfirmRuns, g.TimeoutS, limit)
	}
	if err := checkCommand(g.Cmd); err != nil {
		bad("%w", err)
	}
	if !validDirection(g.Direction) {
		bad("direction %q must be min or max", g.Direction)
	}
	if !finite(g.MinDeltaPct) || g.MinDeltaPct < 0 {
		bad("min_delta_pct must be zero or more")
	}
	if g.TargetValue != nil && !finite(*g.TargetValue) {
		bad("target_value must be a finite number")
	}
	if len(g.GuardMetrics) > maxGuards {
		bad("guard_metrics has more than %d entries", maxGuards)
	}
	seen := map[string]bool{}
	for _, name := range g.metricNames() {
		if !evaluation.ValidMetricName(name) {
			bad("bad metric name %q", name)
		}
		if seen[name] {
			bad("metric %q is there two times", name)
		}
		seen[name] = true
	}
	for _, guard := range g.GuardMetrics {
		if guard.Direction != "" && !validDirection(guard.Direction) {
			bad("guard %q: direction %q must be min or max", guard.Metric, guard.Direction)
		}
		if !finite(guard.MaxRegressionPct) || guard.MaxRegressionPct < 0 {
			bad("guard %q: max_regression_pct must be zero or more", guard.Metric)
		}
	}
	return errs
}

func (l ExecutionLimits) validate() (errs []error) {
	for _, v := range []struct {
		name string
		ok   bool
	}{
		{"max_parallel_explorers", l.MaxParallelExplorers > 0},
		{"max_trials", l.MaxTrials > 0},
		{"plateau_limit", l.PlateauLimit > 0},
		{"max_wall_clock_h", finite(l.MaxWallClockH) && l.MaxWallClockH > 0},
		{"explorer_inbox_poll_s", l.ExplorerInboxPollS > 0},
		{"budget_microdollars", l.BudgetMicrodollars > 0},
	} {
		if !v.ok {
			errs = append(errs, fmt.Errorf("execution: %s must be positive", v.name))
		}
	}
	if l.MaxParallelExplorers > maxParallelExplorers {
		errs = append(errs, fmt.Errorf("execution: max_parallel_explorers is over %d", maxParallelExplorers))
	}
	if l.MaxTrials > maxTrialsLimit {
		errs = append(errs, fmt.Errorf("execution: max_trials is over %d", maxTrialsLimit))
	}
	return errs
}

// metricNames lists the primary metric first, then the guards.
func (g BenchmarkGate) metricNames() []string {
	names := []string{g.Metric}
	for _, guard := range g.GuardMetrics {
		names = append(names, guard.Metric)
	}
	return names
}

func validDirection(d string) bool { return d == DirectionMin || d == DirectionMax }

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

func printable(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

func checkCommand(cmd string) error {
	if strings.TrimSpace(cmd) == "" {
		return errors.New("cmd is empty")
	}
	if !printable(cmd) {
		return errors.New("cmd has a control character")
	}
	return nil
}

// checkRelativePath accepts only a clean path below the repository root.
func checkRelativePath(p string) error {
	switch {
	case p == "" || p == ".":
		return errors.New("the path is empty")
	case !printable(p):
		return fmt.Errorf("%q has a control character", p)
	case strings.Contains(p, `\`):
		return fmt.Errorf("%q has a backslash", p)
	case path.IsAbs(p) || path.Clean(p) != p || slices.Contains(strings.Split(p, "/"), ".."):
		return fmt.Errorf("%q is not a clean relative path", p)
	}
	return nil
}

func checkPattern(p string) error {
	if err := checkRelativePath(p); err != nil {
		return err
	}
	for _, segment := range strings.Split(p, "/") {
		if strings.Contains(segment, "**") && segment != "**" {
			return fmt.Errorf("%q: ** must be a full path segment", p)
		}
	}
	return nil
}
