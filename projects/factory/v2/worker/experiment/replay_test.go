// invariant: HOME-2829-3

package experiment_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment/experimenttest"
)

// account is the replay account of broker-meter.
type account struct {
	used  uint64
	reads int
	want  author.ExperimentBudget
	err   error
	late  []uint64 // charges that come between two reads
}

func (a *account) GetExperimentBudgetBalance(_ context.Context, in author.ExperimentBudget) (author.BudgetBalance, error) {
	a.reads++
	if in != a.want {
		return author.BudgetBalance{}, errors.New("another account")
	}
	if len(a.late) > 0 {
		a.used, a.late = a.used+a.late[0], a.late[1:]
	}
	return author.BudgetBalance{UsedUnits: a.used}, a.err
}

// replays records the turns, and is the evaluator zone of a replay.
type replays struct {
	*experimenttest.Lab
	turns []experiment.EvaluatorTurn
}

func (r *replays) RunEvaluatorTurn(ctx context.Context, turn experiment.EvaluatorTurn) (string, error) {
	r.turns = append(r.turns, turn)
	return r.Lab.RunEvaluatorTurn(ctx, turn)
}

type replayWorld struct {
	*loop
	meter *account
	zone  *replays
}

func newReplay(t *testing.T) *replayWorld {
	t.Helper()
	lab := experimenttest.New(t, experimenttest.ReplayContract()...)
	w := &replayWorld{
		loop:  &loop{Lab: lab, t: t, github: &experimenttest.GitHub{}},
		meter: &account{want: author.ExperimentBudget{Pool: author.PerfPool, IssueKey: "HOME-100", RunID: "HOME-100-abc", Replay: true}},
		zone:  &replays{Lab: lab},
	}
	lab.Charge = func(_ string, units uint64) { w.meter.used += units }
	w.acts = lab.Activities(&author.AuthorApplyActivities{PushGuard: w.github, GitHub: w.github})
	w.acts.Runner, w.acts.Budget = w.zone, w.meter
	w.ref = experiment.Ref{ExpID: "HOME-100-abc", IssueKey: experimenttest.IssueKey, ContractPath: experimenttest.ContractPath}
	opened, err := w.acts.OpenExperiment(t.Context(), experiment.OpenExperimentInput{Ref: w.ref, BaseRef: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if l := opened.Limits; !l.BrokerReplay || l.ReplayModel != "claude-sonnet-5-6" || l.ReplayBudgetUnits != 6_000_000 || l.MeterMetric != "speed" || l.UniquePRs != experimenttest.ReplayPRs {
		t.Fatalf("limits = %+v", l)
	}
	w.ref.BaselineSHA, w.best = opened.BaselineSHA, opened.BaselineSHA
	return w
}

func (w *replayWorld) baseline() (experiment.MeasureBaselineResult, error) {
	return w.acts.MeasureBaseline(w.t.Context(), experiment.MeasureBaselineInput{
		Ref: w.ref, EvaluatorTemplate: "evaluator", ReplayEvaluatorTemplate: "replay-evaluator", BudgetPool: author.PerfPool,
	})
}

// The controller computes the metric from the charges, and each arm has a turn of
// its own in the replay zone.
func TestReplayTakesItsCostFromTheMeter(t *testing.T) {
	w := newReplay(t)
	w.meter.used = 12345 // an earlier run of the issue
	res, err := w.baseline()
	if err != nil || res.Metrics["speed"] != 100 || res.Metrics["false_blocks"] != 0 {
		t.Fatalf("baseline = %+v, %v", res, err)
	}
	w.start, w.value = res.Metrics, res.Metrics
	in := w.input(w.explore("t1", 1, experimenttest.Speed("80", "h")))
	in.ReplayEvaluatorTemplate, in.BudgetPool = "replay-evaluator", author.PerfPool
	out, err := w.acts.RunTrial(t.Context(), in)
	if err != nil || out.Decision != experiment.DecisionKept || out.BestMetrics["speed"] != 80 {
		t.Fatalf("outcome = %+v, %v", out, err)
	}

	const suffix = ".perf.exp.HOME-100.replay"
	var got []string
	for _, turn := range w.zone.turns {
		id, ok := strings.CutSuffix(turn.TurnID, suffix)
		plan, err := evaluation.ParsePlan(turn.Command[2])
		if !ok || err != nil {
			t.Fatalf("turn = %+v, %v", turn, err)
		}
		if turn.ActorTemplate != "replay-evaluator" || !turn.BrokerReplay || turn.Model != "claude-sonnet-5-6" || turn.MaxSpendMicros != 6_000_000 {
			t.Errorf("turn = %+v", turn)
		}
		if !plan.BrokerReplay || plan.ReplayModel != turn.Model || len(plan.Order) > 1 || slices.Contains(plan.Metrics, "speed") {
			t.Errorf("plan of %s = %+v", id, plan)
		}
		got = append(got, strings.TrimPrefix(id, "HOME-100-abc-"))
	}
	want := []string{
		"baseline-gate1", "baseline-confirm-1", "baseline-confirm-2",
		"t1-gate1", "t1-gate2-1", "t1-confirm-1", "t1-confirm-2", "t1-confirm-3", "t1-confirm-4",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("turns = %v, want %v", got, want)
	}
}

func TestReplayFailsClosed(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(*replayWorld)
		kind string
		want string
	}{
		"no charge": {func(w *replayWorld) { w.Charge = func(string, uint64) {} }, experiment.EvaluatorTurnFailed, "has no charge"},
		"no meter":  {func(w *replayWorld) { w.acts.Budget = nil }, experiment.InvalidEvaluation, "reader of broker-meter"},
		"an outage of the meter": {
			func(w *replayWorld) { w.meter.err = errors.New("no route") }, "", "no route",
		},
		"a cost that never settles": {func(w *replayWorld) {
			w.acts.MeterSettle, w.meter.late = time.Millisecond, slices.Repeat([]uint64{1}, 100)
		}, "", "still changes"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newReplay(t)
			tc.edit(w)
			res, err := w.baseline()
			if err == nil || !strings.Contains(err.Error(), tc.want) || (tc.kind != "" && errorType(err) != tc.kind) {
				t.Fatalf("baseline = %+v, %v", res, err)
			}
		})
	}
	w := newReplay(t)
	if _, err := w.acts.MeasureBaseline(t.Context(), experiment.MeasureBaselineInput{Ref: w.ref, EvaluatorTemplate: "evaluator"}); err == nil || errorType(err) != experiment.InvalidEvaluation || len(w.zone.turns) != 0 {
		t.Fatalf("no replay template: %v", err)
	}
}

// The balance before a turn stays in the ledger. The next attempt gets the result
// of the turn that ran, and must not lose its cost.
func TestReplayKeepsItsCostAcrossAttempts(t *testing.T) {
	w := newReplay(t)
	fail := true
	charge := w.Charge
	w.Charge = func(turnID string, units uint64) {
		charge(turnID, units)
		if fail && strings.Contains(turnID, "-confirm-1.") {
			w.meter.err = errors.New("the worker restarts after the turn")
		}
	}
	if _, err := w.baseline(); err == nil {
		t.Fatal("the first attempt has a result")
	}
	fail, w.meter.err = false, nil
	res, err := w.baseline()
	if err != nil || res.Metrics["speed"] != 100 {
		t.Fatalf("second attempt = %+v, %v", res, err)
	}
	// A third attempt reads the ledger only.
	reads := w.meter.reads
	if res, err = w.baseline(); err != nil || res.Metrics["speed"] != 100 || w.meter.reads != reads {
		t.Fatalf("third attempt = %+v, %v, %d reads", res, err, w.meter.reads-reads)
	}
}

// The broker can settle the last call after the end of the turn.
func TestReplayWaitsForTheLastCharge(t *testing.T) {
	w := newReplay(t)
	w.acts.MeterSettle = time.Millisecond
	charge := w.Charge
	w.Charge = func(turnID string, units uint64) {
		charge(turnID, units-8)
		w.meter.late = []uint64{0, 8}
	}
	if res, err := w.baseline(); err != nil || res.Metrics["speed"] != 100 {
		t.Fatalf("baseline = %+v, %v", res, err)
	}
}
