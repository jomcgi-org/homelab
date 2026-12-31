// invariant: HOME-2829-3

package experiment_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment/experimenttest"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

// account is the replay account of broker-meter.
type account struct {
	used  uint64
	reads int
	want  author.ExperimentBudget
	err   error
}

func (a *account) GetExperimentBudgetBalance(_ context.Context, in author.ExperimentBudget) (author.BudgetBalance, error) {
	a.reads++
	if in != a.want {
		return author.BudgetBalance{}, errors.New("another account")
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
	reads int // of the grants
}

func newReplay(t *testing.T) *replayWorld {
	t.Helper()
	lab := experimenttest.New(t, experimenttest.ReplayContract()...)
	w := &replayWorld{
		loop:  &loop{Lab: lab, t: t, github: &experimenttest.GitHub{}},
		meter: &account{want: author.ExperimentBudget{Pool: author.PerfPool, IssueKey: "HOME-100", RunID: "HOME-100-abc", Replay: true}},
		zone:  &replays{Lab: lab},
	}
	lab.Charge = func(turnID string, units uint64) {
		w.meter.used += units
		lab.Artifacts.Settle(turnID, units)
	}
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
		"no charge":            {func(w *replayWorld) { w.Charge = func(string, uint64) {} }, experiment.EvaluatorTurnFailed, "has no charge"},
		"another account pays": {func(w *replayWorld) { w.Charge = w.Artifacts.Settle }, experiment.EvaluatorTurnFailed, "the replay account used 0 units"},
		"no meter":             {func(w *replayWorld) { w.acts.Budget = nil }, experiment.InvalidEvaluation, "reader of broker-meter"},
		"no reader of the grant": {func(w *replayWorld) {
			w.acts.Artifacts = struct{ author.AuthorArtifactsStore }{w.Artifacts}
		}, experiment.InvalidEvaluation, "reader of its grant"},
		"an outage of the meter": {
			func(w *replayWorld) { w.meter.err = errors.New("no route") }, "", "no route",
		},
		// The balance has the hold, so each read of it is the same.
		"an open call": {func(w *replayWorld) {
			w.acts.MeterSettle = time.Millisecond
			w.Artifacts.ReadGrant = func(_ string, g *author.TurnGrant) { g.ActiveCalls, g.ReservedSpendMicros = 1, 50 }
		}, experiment.EvaluatorTurnFailed, "1 open calls and 50 held"},
		"an uncertain call": {func(w *replayWorld) {
			w.Artifacts.ReadGrant = func(_ string, g *author.TurnGrant) { g.ReservedSpendMicros = 50 }
		}, experiment.EvaluatorTurnFailed, "0 open calls and 50 held"},
		"an open call without an estimate": {func(w *replayWorld) {
			w.Artifacts.ReadGrant = func(_ string, g *author.TurnGrant) { g.ActiveCalls = 1 }
		}, experiment.EvaluatorTurnFailed, "is not settled"},
		"a cost that never stops": {func(w *replayWorld) {
			w.acts.MeterSettle = time.Millisecond
			w.Artifacts.ReadGrant = func(turnID string, g *author.TurnGrant) {
				w.reads++
				g.SettledSpendMicros += int64(w.reads)
			}
		}, experiment.EvaluatorTurnFailed, "is not settled"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newReplay(t)
			tc.edit(w)
			res, err := w.baseline()
			if err == nil || !strings.Contains(err.Error(), tc.want) || (tc.kind != "" && errorType(err) != tc.kind) {
				t.Fatalf("baseline = %+v, %v", res, err)
			}
			for name := range w.Objects {
				if strings.Contains(name, "/meter-") {
					t.Errorf("the ledger keeps %s", name)
				}
			}
		})
	}
	w := newReplay(t)
	if _, err := w.acts.MeasureBaseline(t.Context(), experiment.MeasureBaselineInput{Ref: w.ref, EvaluatorTemplate: "evaluator"}); err == nil || errorType(err) != experiment.InvalidEvaluation || len(w.zone.turns) != 0 {
		t.Fatalf("no replay template: %v", err)
	}
}

// The next attempt gets the result of the turn that ran, and must not lose its
// cost. The ledger keeps each confirmed cost.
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

// The broker can settle the last call after the end of the turn, and can then
// charge what the call cost above its estimate. Each arm gets its own cost: a hold
// of one turn never reaches the next one.
func TestReplayWaitsForTheSettlement(t *testing.T) {
	const hold, estimate, late = 5000, 60, 8
	w := newReplay(t)
	w.acts.MeterSettle = time.Millisecond
	charge, reads := w.Charge, map[string]int{}
	w.Charge = func(turnID string, units uint64) {
		charge(turnID, units)
		w.meter.used += hold
	}
	w.Artifacts.ReadGrant = func(turnID string, g *author.TurnGrant) {
		if g.SettledSpendMicros == 0 || strings.Contains(turnID, "-gate1.") {
			return
		}
		switch reads[turnID]++; reads[turnID] {
		case 1, 2: // the call is open
			g.ActiveCalls, g.ReservedSpendMicros, g.SettledSpendMicros = 1, hold, g.SettledSpendMicros-estimate-late
		case 3: // the estimate is settled, and the rest is not reserved yet
			g.SettledSpendMicros -= late
			w.meter.used -= hold
		}
	}
	res, err := w.baseline()
	if err != nil || res.Metrics["speed"] != 100 {
		t.Fatalf("baseline = %+v, %v", res, err)
	}
	var stored []string
	for name, raw := range w.Objects {
		if strings.Contains(name, "/meter-") {
			stored = append(stored, string(raw))
		}
	}
	if want := slices.Repeat([]string{`{"settled_spend_micros":400}`}, 2); !slices.Equal(stored, want) {
		t.Fatalf("the ledger has %v, want %v", stored, want)
	}
	for turnID, n := range reads {
		if n != 5 {
			t.Errorf("%d reads of the grant of %s, want 5", n, turnID)
		}
	}
}

// Put private text in a committed transcript and in free-form fields of the
// reports. The manifest digests must match so the worker actually reads them.
type noisyEvaluator struct {
	*experimenttest.Lab
	output string
}

func (r noisyEvaluator) RunEvaluatorTurn(ctx context.Context, turn experiment.EvaluatorTurn) (string, error) {
	if _, err := r.Lab.RunEvaluatorTurn(ctx, turn); err != nil {
		return "", err
	}
	raw, _, err := r.Artifacts.GetBlob(ctx, turn.TurnID, "manifest.json")
	if err != nil {
		return "", err
	}
	var m review.TurnManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return "", err
	}
	put := func(file *review.ArtifactEntry, data []byte) {
		file.Size = int64(len(data))
		file.SHA256, _ = r.Artifacts.PutBlob(ctx, turn.TurnID, file.Name, data, "")
	}
	for i, file := range m.Artifacts {
		data, _, err := r.Artifacts.GetBlob(ctx, turn.TurnID, file.Name)
		if err != nil {
			return "", err
		}
		switch file.Name {
		case evaluation.Gate1Blob:
			var report evaluation.Gate1Report
			if err := json.Unmarshal(data, &report); err != nil {
				return "", err
			}
			if report.Status == evaluation.StatusPartial {
				report.Status = r.output
				report.Checks[0].Status = r.output
				data, _ = json.Marshal(report)
			}
		case evaluation.MetricBlob:
			var report evaluation.MetricReport
			if err := json.Unmarshal(data, &report); err != nil {
				return "", err
			}
			report.Runs[0].Metrics[r.output] = 42
			data, _ = json.Marshal(report)
		}
		put(&m.Artifacts[i], data)
	}
	var transcript bytes.Buffer
	z := gzip.NewWriter(&transcript)
	_, _ = z.Write([]byte(r.output))
	_ = z.Close()
	file := review.ArtifactEntry{Name: "transcript.jsonl.gz"}
	put(&file, transcript.Bytes())
	m.Artifacts = append(m.Artifacts, file)
	raw, _ = json.Marshal(m)
	return r.Artifacts.PutBlob(ctx, turn.TurnID, "manifest.json", raw, "")
}

func TestBrokerReplayHistoryExcludesOracleAnswers(t *testing.T) {
	w := newReplay(t)
	res, err := w.baseline()
	if err != nil {
		t.Fatal(err)
	}
	w.value = res.Metrics
	const private = "/var/lib/review-replay-oracle/rubrics.json case_hidden_123 answer_hidden_456"
	w.acts.Runner = noisyEvaluator{w.Lab, private}
	for i, code := range []int{1, 0} {
		w.GateExit = code
		in := w.input(w.explore("coder", i+1, experimenttest.Speed("80", "new loop")))
		in.ReplayEvaluatorTemplate, in.BudgetPool = "replay-evaluator", author.PerfPool
		out, err := w.acts.RunTrial(t.Context(), in)
		if err != nil || out.Decision != []string{experiment.DecisionGate1, experiment.DecisionKept}[i] {
			t.Fatalf("decision %d: %+v, %v", i+1, out, err)
		}
		w.trials++
		w.best, w.value = out.BestSHA, out.BestMetrics
	}
	w.explore("coder", 3, experimenttest.Turn{})
	for _, files := range []map[string][]byte{w.Objects, w.Artifacts.Inputs} {
		for name, data := range files {
			for _, secret := range strings.Fields(private) {
				if bytes.Contains(data, []byte(secret)) {
					t.Errorf("%s contains %q", name, secret)
				}
			}
		}
	}
	history := w.stagedHistory("coder", 3)
	if len(history) != 2 || !bytes.Contains(history[1].Trace, []byte(`"exit_code":1`)) ||
		!bytes.Contains(history[0].Trace, []byte(`"false_blocks":0`)) || !bytes.Contains(history[0].Trace, []byte(`"speed":80`)) ||
		bytes.Contains(history[1].Trace, []byte("failure_output")) {
		t.Fatalf("replay history = %+v", history)
	}
}

func TestOfflineHistoryShowsTheFailedCheckOutput(t *testing.T) {
	l := newLoop(t)
	l.acts.Runner = noisyEvaluator{l.Lab, strings.Repeat("x", 10000) + "\x00\x1bunit failed at line 5\n"}
	l.GateExit = 1
	l.trial(l.explore("t", 1, experimenttest.Speed("80", "try")))
	l.explore("t", 2, experimenttest.Turn{})
	trace := l.stagedHistory("t", 2)[0].Trace
	var result struct {
		Output string `json:"failure_output"`
	}
	if err := json.Unmarshal(trace, &result); err != nil || len(result.Output) > 8<<10 ||
		!strings.HasSuffix(result.Output, "unit failed at line 5\n") || strings.ContainsAny(result.Output, "\x00\x1b") {
		t.Fatalf("offline trace: %.150s, %v", trace, err)
	}
}
