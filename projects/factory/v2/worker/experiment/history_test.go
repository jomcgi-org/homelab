package experiment_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment/experimenttest"
)

func transcript(t *testing.T, text string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func (l *loop) history(turn string, request int) []evaluation.HistoryTrial {
	l.t.Helper()
	if err := l.acts.StageExplorerInputs(l.t.Context(), experiment.StageExplorerInputsInput{
		Ref: l.ref, BestSHA: l.best, BestMetrics: l.value, TurnID: turn, Request: request, Explorer: "e2",
	}); err != nil {
		l.t.Fatal(err)
	}
	key := turn + "/" + activities.RequestDir(request)
	raw := l.Artifacts.Inputs[key+evaluation.HistoryInput]
	if len(raw) == 0 {
		return nil
	}
	if len(raw) > evaluation.MaxHistoryBytes || !bytes.Contains(l.Artifacts.Inputs[key+"prompt.md"], []byte("/work/history/trial-N/")) {
		l.t.Fatalf("history size %d or missing prompt instructions", len(raw))
	}
	var trials []evaluation.HistoryTrial
	if err := evaluation.DecodeStrict(raw, &trials); err != nil {
		l.t.Fatal(err)
	}
	if err := evaluation.ValidateHistory(trials); err != nil {
		l.t.Fatal(err)
	}
	return trials
}

func TestExplorerHistoryUsesEvaluatedDiffAndFailureOutput(t *testing.T) {
	l := newLoop(t)
	if l.history("peer", 1) != nil {
		t.Fatal("the first turn has history")
	}
	output := transcript(t, strings.Repeat("tests\n", 4000)+"\x00failed assertion in model\n")
	l.EvaluatorOutput = func(_ evaluation.Plan, blobs map[string][]byte) { blobs["transcript.jsonl.gz"] = output }
	stale := l.explore("t1", 1, experimenttest.Turn{Files: map[string]string{experimenttest.BrokenFile: "broken\n"}})
	l.trial(l.explore("t2", 1, experimenttest.Speed("80", "faster")))
	l.trial(stale)
	l.trial(l.explore("t3", 1, experimenttest.Turn{Files: map[string]string{experimenttest.FixtureFile: "private fixture"}}))
	trials := l.history("peer", 2)
	log := l.Log(l.ref.ExpID)
	if len(trials) != 3 || log[1].BaseSHA != log[0].CandidateSHA {
		t.Fatalf("history has %d trials, log = %+v", len(trials), log)
	}
	for i, trial := range trials {
		line, err := log[i].Line()
		dir := fmt.Sprintf("%s/trials/trial-%d/", l.ref.ExpID, i+1)
		if err != nil || !bytes.Equal(line, trial.Outcome) || !bytes.Equal(trial.Diff, l.Objects[dir+"change.diff"]) || !bytes.Equal(trial.Trace, l.Objects[dir+"trace.txt"]) {
			t.Fatalf("trial %d differs from ledger", i+1)
		}
	}
	if !bytes.Contains(trials[0].Diff, []byte("-100\n+80")) || !bytes.Contains(trials[0].Trace, []byte("confirm candidate")) ||
		bytes.Contains(trials[0].Trace, []byte("failed assertion")) {
		t.Fatalf("kept trial: %s %s", trials[0].Diff, trials[0].Trace)
	}
	failed := trials[1]
	if !bytes.Contains(failed.Diff, []byte("+broken")) || bytes.Contains(failed.Diff, []byte("+80")) ||
		!bytes.Contains(failed.Trace, []byte("model exit=1")) || !bytes.Contains(failed.Trace, []byte("failed assertion")) ||
		bytes.Contains(failed.Trace, []byte{0}) || !bytes.Contains(failed.Trace, []byte("[truncated]")) {
		t.Fatalf("failed trial: %s %.250s", failed.Diff, failed.Trace)
	}
	if bytes.Contains(trials[2].Diff, []byte("private fixture")) || !bytes.Contains(trials[2].Trace, []byte("skipped")) {
		t.Fatalf("immutable edit: %s %s", trials[2].Diff, trials[2].Trace)
	}
	if err := l.acts.StageCoordinatorInputs(t.Context(), experiment.StageCoordinatorInputsInput{
		Ref: l.ref, TurnID: "coordinate", BestSHA: l.best, BestMetrics: l.value, Request: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.Artifacts.Inputs["coordinate/"+evaluation.HistoryInput]; ok {
		t.Fatal("the coordinator received explorer history")
	}
}

func TestBrokerReplayHistoryExcludesOracleOutput(t *testing.T) {
	w := newReplay(t)
	const oracle = "/var/lib/review-replay-oracle/rubrics.json"
	const label = "case-887-label-sensitive"
	const answer = "Only block the striped blue widget"
	private := oracle + "\n" + label + "\n" + answer
	raw := transcript(t, private)
	w.EvaluatorOutput = func(plan evaluation.Plan, blobs map[string][]byte) {
		blobs["transcript.jsonl.gz"] = raw
		blobs["rubrics.json"] = []byte(private)
		blobs["result.json"] = []byte(private)
		if plan.Stage == evaluation.StageGate2 {
			var r evaluation.MetricReport
			if err := json.Unmarshal(blobs[evaluation.MetricBlob], &r); err != nil {
				t.Fatal(err)
			}
			r.Runs[0].Profile = &evaluation.ProfileSummary{Functions: []evaluation.ProfileFunction{{Name: answer, File: oracle}}}
			r.Runs[0].Metrics[label] = 1
			blobs[evaluation.MetricBlob], _ = json.Marshal(r)
		}
	}
	baseline, err := w.baseline()
	if err != nil {
		t.Fatal(err)
	}
	w.value = baseline.Metrics
	for _, turn := range []experimenttest.Turn{experimenttest.Speed("80", "smaller"), {Files: map[string]string{experimenttest.BrokenFile: "broken"}}} {
		in := w.input(w.explore("e1", w.trials+1, turn))
		in.ReplayEvaluatorTemplate, in.BudgetPool = "replay-evaluator", author.PerfPool
		out, err := w.acts.RunTrial(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		w.trials++
		w.best, w.value = out.BestSHA, out.BestMetrics
	}
	check := func(name string, data []byte) {
		t.Helper()
		for _, secret := range []string{oracle, label, answer} {
			if bytes.Contains(data, []byte(secret)) || bytes.Contains(data, raw) {
				t.Fatalf("oracle output reached %s", name)
			}
		}
	}
	for name, data := range w.Objects {
		if strings.Contains(name, "/trials/") || strings.Contains(name, "/profile-") {
			check(name, data)
		}
	}
	// Even a stale trace or profile from an earlier worker must stay private.
	w.Objects[w.ref.ExpID+"/trials/trial-2/trace.txt"] = []byte(private)
	w.Objects[w.ref.ExpID+"/profile-"+w.best+".json"] = []byte(private)
	trials := w.history("peer", 1)
	if len(trials) != 2 || string(trials[1].Trace) != "Decision: discarded_gate1\nGate 1: fail\nFailed check: model\n" ||
		!bytes.Contains(trials[0].Trace, []byte("speed baseline=100 candidate=80")) {
		t.Fatalf("wrong replay history: %+v", trials)
	}
	for _, trial := range trials {
		check("change.diff", trial.Diff)
		check("trace.txt", trial.Trace)
		check("outcome.json", trial.Outcome)
	}
	for name, data := range w.Artifacts.Inputs {
		if strings.HasPrefix(name, "peer/") || strings.HasPrefix(name, "e1/") {
			check(name, data)
		}
	}
}

func TestExplorerHistoryLimits(t *testing.T) {
	l := newLoop(t)
	l.trial(l.explore("t1", 1, experimenttest.Turn{Files: map[string]string{experimenttest.BrokenFile: strings.Repeat("z", 2*evaluation.MaxDiffBytes)}}))
	dir := l.ref.ExpID + "/trials/trial-1/"
	diff := l.Objects[dir+"change.diff"]
	if len(diff) != evaluation.MaxDiffBytes || !bytes.HasSuffix(diff, []byte("[truncated]\n")) {
		t.Fatalf("diff has %d bytes, missing truncation marker", len(diff))
	}
	entry := l.Log(l.ref.ExpID)[0]
	const total = evaluation.MaxHistoryTrials + 5
	for n := 2; n <= total; n++ {
		entry.Trial = n
		line, err := entry.Line()
		if err != nil {
			t.Fatal(err)
		}
		log := l.ref.ExpID + "/log.jsonl"
		l.Objects[log] = append(l.Objects[log], line...)
		key := fmt.Sprintf("%s/trials/trial-%d/", l.ref.ExpID, n)
		l.Objects[key+"change.diff"] = diff
		l.Objects[key+"trace.txt"] = bytes.Repeat([]byte("x"), evaluation.MaxTraceBytes)
	}
	trials := l.history("e2", 1)
	if len(trials) != evaluation.MaxHistoryTrials || trials[0].Trial != 6 || trials[len(trials)-1].Trial != total {
		t.Fatalf("wrong trial window (%d trials)", len(trials))
	}
}

type traceOutage struct{ experiment.Ledger }

func (s traceOutage) PutExperimentObject(ctx context.Context, id, name string, data []byte) error {
	if strings.HasSuffix(name, "/trace.txt") {
		return errors.New("trace store unavailable")
	}
	return s.Ledger.PutExperimentObject(ctx, id, name, data)
}

func TestTrialHistoryIsPublishedWithTheDecision(t *testing.T) {
	l := newLoop(t)
	in := l.input(l.explore("t1", 1, experimenttest.Speed("80", "faster")))
	l.acts.Ledger = traceOutage{l.Lab}
	if _, err := l.acts.RunTrial(t.Context(), in); err == nil || !strings.Contains(err.Error(), "trace store unavailable") {
		t.Fatalf("expected trace write failure, got %v", err)
	}
	if len(l.Log(l.ref.ExpID)) != 0 || l.history("peer", 1) != nil {
		t.Fatal("partial history visible")
	}
	l.acts.Ledger = l.Lab
	for range 2 {
		if _, err := l.acts.RunTrial(t.Context(), in); err != nil {
			t.Fatal(err)
		}
	}
	if trials := l.history("peer", 2); len(trials) != 1 {
		t.Fatalf("got %d trials after retry", len(trials))
	}
}
