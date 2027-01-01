// Package evaluation holds the contract between author-apply, which orders an
// evaluation, and turn-agent, which runs it in the evaluator actor (RFC 4
// section 4). It uses only the standard library, so turn-agent stays small.
package evaluation

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// Subcommand is the turn-agent command that runs a plan.
	Subcommand = "evaluate"
	// Role is the turn role of an evaluator actor.
	Role = "evaluator"

	PlanSchema   = "evaluation_plan_v1"
	Gate1Schema  = "gate1_report_v1"
	MetricSchema = "metric_report_v1"

	// Gate1Blob and MetricBlob are the artifacts of the two stages.
	Gate1Blob  = "coverage.json"
	MetricBlob = "metric.json"

	StatusComplete = "complete"
	StatusPartial  = "partial"

	CheckPassed = "passed"
	CheckFailed = "failed"

	// EvaluatorMismatchExitCode (EX_SOFTWARE) is how a check reports that the image
	// of the evaluator does not belong to the tree that it must judge.
	EvaluatorMismatchExitCode = 70

	StageGate1 = "gate1"
	StageGate2 = "gate2"

	// StageLive is the last word of an evaluator command that stages the prompts
	// of a candidate for the reviewer replay. After it, turn-agent runs its own
	// replay runner, which calls the model.
	StageLive = "stage-live"

	// StageHoldout stages the private split after StageLive. The experiment
	// replays only the visible split until both HOME-2849 sub-issues land.
	//
	//   - review-prompt-modules adds /opt/factory-eval/gate stage-holdout.
	//     It reads .replay-holdout/ and writes .replay-stage/prompts.json.
	//   - holdout-gate-contract adds the check to Gate 1 and makes the worker
	//     stage HoldoutInput and set HoldoutSHA256 and HoldoutMaxPRs.
	StageHoldout = "stage-holdout"

	HoldoutInput    = "holdout.tar"
	MaxHoldoutBytes = 64 << 20

	maxPlanBytes = 16 << 10
)

// Arm is one side of a paired benchmark.
type Arm string

const (
	ArmBaseline  Arm = "baseline"
	ArmCandidate Arm = "candidate"
)

// Check is one command of Gate 1.
type Check struct {
	Name string `json:"name" yaml:"name"`
	Cmd  string `json:"cmd" yaml:"cmd"`
}

// Plan is the work of one evaluator actor. An actor runs one stage only.
type Plan struct {
	Schema       string `json:"schema"`
	Stage        string `json:"stage"`
	BaseSHA      string `json:"base_sha"`
	CandidateSHA string `json:"candidate_sha"`
	// TimeoutS bounds all checks of Gate 1 together, or each benchmark run of Gate 2.
	TimeoutS int `json:"timeout_s"`

	Checks []Check `json:"checks,omitempty"`

	// Order names the commit of each benchmark run, in sequence.
	Order []Arm  `json:"order,omitempty"`
	Cmd   string `json:"cmd,omitempty"`
	// Metrics are the ones that the benchmark prints. A metric of broker-meter is
	// not in the list, because only the controller reads it.
	Metrics []string `json:"metrics,omitempty"`

	// BrokerReplay lets the replay runner of the image call ReplayModel through
	// factory-broker after StageLive or StageHoldout. The commands of the
	// plan still have no network.
	BrokerReplay bool   `json:"broker_replay,omitempty"`
	ReplayModel  string `json:"replay_model,omitempty"`

	// Gate 1 pins the private input and bounds the number of reviews.
	HoldoutSHA256 string `json:"holdout_sha256,omitempty"`
	HoldoutMaxPRs int    `json:"holdout_max_prs,omitempty"`
}

// InvokesStageLive reports a command that stages prompts for the replay runner.
func InvokesStageLive(cmd string) bool { return invokes(cmd, StageLive) }

// InvokesStageHoldout reports a command that stages the private split.
func InvokesStageHoldout(cmd string) bool { return invokes(cmd, StageHoldout) }

func invokes(cmd, stage string) bool {
	fields := strings.Fields(cmd)
	return len(fields) > 1 && fields[len(fields)-1] == stage
}

// Timeout is TimeoutS as a duration.
func (p Plan) Timeout() time.Duration { return time.Duration(p.TimeoutS) * time.Second }

// SHA names the commit of an arm.
func (p Plan) SHA(arm Arm) string {
	if arm == ArmBaseline {
		return p.BaseSHA
	}
	return p.CandidateSHA
}

var (
	fullSHA    = regexp.MustCompile(`^[0-9a-f]{40}$`)
	sha256Hex  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	metricName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	modelName  = regexp.MustCompile(`^claude-[a-z0-9][a-z0-9.-]{0,63}$`)
	metricLine = regexp.MustCompile(`(?:^|\s)METRIC ([a-z][a-z0-9_]{0,63})=(\S+)\s*$`)
)

// ValidSHA reports whether s is a full lower-case commit ID.
func ValidSHA(s string) bool { return fullSHA.MatchString(s) }

// ValidMetricName reports whether a benchmark can print a metric of this name.
func ValidMetricName(s string) bool { return metricName.MatchString(s) }

// ValidReplayModel reports whether the replay runner can name this model to the
// Claude CLI.
func ValidReplayModel(s string) bool { return modelName.MatchString(s) }

// Validate rejects a plan that an actor cannot run completely.
func (p Plan) Validate() error {
	switch {
	case p.Schema != PlanSchema:
		return fmt.Errorf("evaluation plan: schema %q is not %s", p.Schema, PlanSchema)
	case !ValidSHA(p.BaseSHA) || !ValidSHA(p.CandidateSHA):
		return errors.New("evaluation plan: base_sha and candidate_sha must be full commit IDs")
	case p.TimeoutS <= 0:
		return errors.New("evaluation plan: timeout_s must be positive")
	case p.BrokerReplay && !ValidReplayModel(p.ReplayModel):
		return fmt.Errorf("evaluation plan: broker_replay needs a Claude model, not %q", p.ReplayModel)
	case !p.BrokerReplay && p.ReplayModel != "":
		return errors.New("evaluation plan: replay_model needs broker_replay")
	}
	holdout := p.HoldoutSHA256 != "" || p.HoldoutMaxPRs != 0
	if holdout && (p.Stage != StageGate1 || !p.BrokerReplay || !sha256Hex.MatchString(p.HoldoutSHA256) || p.HoldoutMaxPRs <= 0) {
		return errors.New("evaluation plan: a holdout needs Gate 1 with broker_replay, a SHA-256 digest and a positive PR limit")
	}
	if InvokesStageHoldout(p.Cmd) {
		return errors.New("evaluation plan: stage-holdout is a Gate 1 check only")
	}
	for _, c := range p.Checks {
		if InvokesStageHoldout(c.Cmd) && !holdout {
			return errors.New("evaluation plan: stage-holdout needs holdout_sha256 and holdout_max_prs")
		}
	}
	switch p.Stage {
	case StageGate1:
		if len(p.Checks) == 0 {
			return errors.New("evaluation plan: Gate 1 has no checks")
		}
		for _, c := range p.Checks {
			if strings.TrimSpace(c.Name) == "" || strings.TrimSpace(c.Cmd) == "" {
				return errors.New("evaluation plan: a check needs a name and a command")
			}
		}
	case StageGate2:
		if len(p.Order) == 0 || len(p.Metrics) == 0 || strings.TrimSpace(p.Cmd) == "" {
			return errors.New("evaluation plan: Gate 2 needs a command, metrics and an order")
		}
		for _, arm := range p.Order {
			if arm != ArmBaseline && arm != ArmCandidate {
				return fmt.Errorf("evaluation plan: unknown arm %q", arm)
			}
		}
		for _, name := range p.Metrics {
			if !ValidMetricName(name) {
				return fmt.Errorf("evaluation plan: bad metric name %q", name)
			}
		}
	default:
		return fmt.Errorf("evaluation plan: unknown stage %q", p.Stage)
	}
	return nil
}

// ParsePlan reads the argument of the evaluate subcommand.
func ParsePlan(raw string) (Plan, error) {
	var p Plan
	if len(raw) > maxPlanBytes {
		return p, fmt.Errorf("evaluation plan: %d bytes is over the limit of %d", len(raw), maxPlanBytes)
	}
	if err := DecodeStrict([]byte(raw), &p); err != nil {
		return p, fmt.Errorf("evaluation plan: %w", err)
	}
	return p, p.Validate()
}

// DecodeStrict decodes one JSON document without unknown fields or trailing data.
func DecodeStrict(raw []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data after the JSON document")
	}
	return nil
}

// CheckResult is the result of one Gate 1 command.
type CheckResult struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	ExitCode   int    `json:"exit_code"`
	DurationMS int64  `json:"duration_ms"`
	TimedOut   bool   `json:"timed_out,omitempty"`
}

// EvaluatorMismatch reports a failure that is of the evaluator image, and not of
// the commit.
func (r CheckResult) EvaluatorMismatch() bool {
	return r.Status == CheckFailed && r.ExitCode == EvaluatorMismatchExitCode && !r.TimedOut
}

// Gate1Report is coverage.json of an evaluator turn. A failed check stops the
// gate, so only a gate with no failure can be complete.
type Gate1Report struct {
	Schema    string        `json:"schema"`
	Status    string        `json:"status"`
	CommitSHA string        `json:"commit_sha"`
	Checks    []CheckResult `json:"checks"`
}

// MetricRun is one run of the benchmark on one commit.
type MetricRun struct {
	Profile    *ProfileSummary    `json:"profile,omitempty"`
	Arm        Arm                `json:"arm"`
	CommitSHA  string             `json:"commit_sha"`
	DurationMS int64              `json:"duration_ms"`
	Metrics    map[string]float64 `json:"metrics"`
}

// MetricReport is metric.json: the runs in the order in which they ran.
type MetricReport struct {
	Schema string      `json:"schema"`
	Runs   []MetricRun `json:"runs"`
}

// ParseMetrics reads the wanted metrics from the output of a benchmark. The
// benchmark prints each one time at the end of a line as "METRIC name=value".
// A missing, repeated or non-finite value is an error, never a guess.
func ParseMetrics(output []byte, want []string) (map[string]float64, error) {
	wanted := make(map[string]bool, len(want))
	for _, name := range want {
		wanted[name] = true
	}
	got := make(map[string]float64, len(want))
	for line := range bytes.Lines(output) {
		m := metricLine.FindSubmatch(line)
		if m == nil || !wanted[string(m[1])] {
			continue
		}
		name := string(m[1])
		if _, twice := got[name]; twice {
			return nil, fmt.Errorf("the benchmark printed metric %s more than one time", name)
		}
		value, err := strconv.ParseFloat(string(m[2]), 64)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
			return nil, fmt.Errorf("metric %s has the bad value %q", name, m[2])
		}
		got[name] = value
	}
	for _, name := range want {
		if _, ok := got[name]; !ok {
			return nil, fmt.Errorf("the benchmark did not print metric %s", name)
		}
	}
	return got, nil
}
