// invariant: HOME-2806-4

package experiment_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"go.temporal.io/sdk/temporal"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment/experimenttest"
)

// loop is the controller side of an experiment, which ExperimentWorkflow has in
// production.
type loop struct {
	*experimenttest.Lab
	t      *testing.T
	acts   *experiment.Activities
	github *experimenttest.GitHub
	ref    experiment.Ref
	start  map[string]float64
	best   string
	value  map[string]float64
	trials int
}

func newLoop(t *testing.T, edits ...string) *loop {
	t.Helper()
	l := &loop{Lab: experimenttest.New(t, edits...), t: t, github: &experimenttest.GitHub{}}
	l.acts = l.Activities(&author.AuthorApplyActivities{PushGuard: l.github, GitHub: l.github})
	l.ref = experiment.Ref{ExpID: "HOME-100-abc", IssueKey: experimenttest.IssueKey, ContractPath: experimenttest.ContractPath}
	opened, err := l.acts.OpenExperiment(t.Context(), experiment.OpenExperimentInput{Ref: l.ref, BaseRef: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if opened.BaselineSHA != l.Baseline() || opened.Limits.Explorers != 2 || opened.Limits.InboxPollS != 5 || opened.Limits.BudgetUnits != 30_000_000 {
		t.Fatalf("opened = %+v", opened)
	}
	l.ref.BaselineSHA, l.best = opened.BaselineSHA, opened.BaselineSHA
	res, err := l.acts.MeasureBaseline(t.Context(), experiment.MeasureBaselineInput{Ref: l.ref, EvaluatorTemplate: "evaluator"})
	if err != nil {
		t.Fatal(err)
	}
	l.start, l.value = res.Metrics, res.Metrics
	return l
}

// explore runs one turn on the best commit of now.
func (l *loop) explore(turnID string, request int, turn experimenttest.Turn) experiment.ExplorerTurn {
	l.t.Helper()
	if err := l.acts.StageExplorerInputs(l.t.Context(), experiment.StageExplorerInputsInput{
		Ref: l.ref, TurnID: turnID, Request: request, Explorer: "e1", BestSHA: l.best, BestMetrics: l.value,
	}); err != nil {
		l.t.Fatal(err)
	}
	return experiment.ExplorerTurn{TurnID: turnID, ManifestSHA256: l.Commit(turnID, request, turn), BaseSHA: l.best}
}

func (l *loop) input(turn experiment.ExplorerTurn) experiment.RunTrialInput {
	return experiment.RunTrialInput{
		Ref: l.ref, ExplorerTurn: turn, EvaluatorTemplate: "evaluator", Trial: l.trials + 1, Explorer: "e1", Microdollars: 7,
		BestSHA: l.best, BestMetrics: l.value,
	}
}

func (l *loop) trial(turn experiment.ExplorerTurn) experiment.TrialOutcome {
	l.t.Helper()
	out, err := l.acts.RunTrial(l.t.Context(), l.input(turn))
	if err != nil {
		l.t.Fatal(err)
	}
	l.trials++
	l.best, l.value = out.BestSHA, out.BestMetrics
	return out
}

func errorType(err error) string {
	var app *temporal.ApplicationError
	errors.As(err, &app)
	return app.Type()
}

func TestBaselineIsMeasuredByTheEvaluator(t *testing.T) {
	l := newLoop(t)
	if l.start["speed"] != 100 || !slices.Equal(l.Turns, []string{"HOME-100-abc-baseline-gate1", "HOME-100-abc-baseline-confirm"}) {
		t.Fatalf("baseline = %v, evaluator turns = %v", l.start, l.Turns)
	}
	// main moves on, and the pinned baseline stays.
	opened, err := l.acts.OpenExperiment(t.Context(), experiment.OpenExperimentInput{Ref: l.ref, BaseRef: "gone"})
	if err != nil || opened.BaselineSHA != l.ref.BaselineSHA {
		t.Fatalf("opened again = %+v, %v", opened, err)
	}
}

// Exit code 70 of a check is a fault of the evaluator image. It is no failure of
// the baseline, and no decision about a candidate.
func TestAStaleEvaluatorIsNoDecision(t *testing.T) {
	for code, kind := range map[int]string{70: experiment.EvaluatorStale, 1: experiment.BaselineFailed} {
		l := newLoop(t)
		l.GateExit, l.ref.ExpID = code, "HOME-100-new"
		if _, err := l.acts.OpenExperiment(t.Context(), experiment.OpenExperimentInput{Ref: l.ref, BaseRef: "main"}); err != nil {
			t.Fatal(err)
		}
		_, err := l.acts.MeasureBaseline(t.Context(), experiment.MeasureBaselineInput{Ref: l.ref, EvaluatorTemplate: "evaluator-r1"})
		var app *temporal.ApplicationError
		if !errors.As(err, &app) || app.Type() != kind || !app.NonRetryable() {
			t.Fatalf("exit %d: error = %v, want %s", code, err, kind)
		}
		if code == 70 && (!strings.Contains(err.Error(), `"evaluator-r1" does not match baseline `+l.ref.BaselineSHA) || !strings.Contains(err.Error(), `"unit" exited 70`)) {
			t.Fatalf("error = %v", err)
		}
	}

	l := newLoop(t)
	l.GateExit = 70
	if out, err := l.acts.RunTrial(t.Context(), l.input(l.explore("t1", 1, experimenttest.Speed("80", "h")))); err == nil || errorType(err) != experiment.EvaluatorStale || len(l.Log(l.ref.ExpID)) != 0 {
		t.Fatalf("outcome = %+v, %v", out, err)
	}
}

func TestOpenExperimentRejectsAContractThatCannotRun(t *testing.T) {
	for name, edit := range map[string][2]string{
		"another issue": {"HOME-100", "HOME-101"},
		"no metric":     {"  metric: speed\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			lab := experimenttest.New(t, edit[0], edit[1])
			_, err := lab.Activities(&author.AuthorApplyActivities{}).OpenExperiment(t.Context(), experiment.OpenExperimentInput{BaseRef: "main", Ref: experiment.Ref{
				ExpID: "x", IssueKey: experimenttest.IssueKey, ContractPath: experimenttest.ContractPath,
			}})
			if err == nil || errorType(err) != experiment.InvalidContract {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestTrialsMoveTheBestCommit(t *testing.T) {
	l := newLoop(t)
	first := l.explore("t1", 1, experimenttest.Speed("80", "a faster loop"))
	peer := l.explore("t2", 1, experimenttest.Turn{Files: map[string]string{"projects/a/src/notes": "two\n"}, Hypothesis: "notes"})
	clash := l.explore("t3", 1, experimenttest.Speed("85", "another loop"))

	if out := l.trial(first); out.Decision != experiment.DecisionKept || out.GainPct != 20 || out.BestMetrics["speed"] != 80 {
		t.Fatalf("trial 1 = %+v", out)
	}
	kept := l.best
	if kept == l.ref.BaselineSHA {
		t.Fatal("the best commit did not move")
	}
	// The peer started on the old best commit. The factory evaluates its change on
	// the new one, so the gain of trial 1 does not count for it.
	if out := l.trial(peer); out.Decision != experiment.DecisionNoImprovement || out.GainPct != 0 || out.BestSHA != kept {
		t.Fatalf("trial 2 = %+v", out)
	}
	if out := l.trial(clash); out.Decision != experiment.DecisionRejected || !strings.Contains(out.Reason, "does not apply") || out.BestSHA != kept {
		t.Fatalf("trial 3 = %+v", out)
	}
	// The next turn is a request to a parked actor, on the new best commit.
	if out := l.trial(l.explore("t1", 2, experimenttest.Speed("60", "a smaller loop"))); out.Decision != experiment.DecisionKept || out.GainPct != 25 {
		t.Fatalf("trial 4 = %+v", out)
	}

	log := l.Log(l.ref.ExpID)
	if len(log) != 4 || log[0].Hypothesis != "a faster loop" || log[1].BaseSHA != kept || log[2].Gate1Status != "skipped" || log[3].BaseSHA != kept || log[3].Microdollars != 7 {
		t.Fatalf("log = %+v", log)
	}

	pr, err := l.acts.PublishExperiment(t.Context(), experiment.PublishExperimentInput{
		Ref: l.ref, Repository: "jomcgi-org/homelab", BaseRef: "main", BestSHA: l.best, BestMetrics: l.value, BaselineMetrics: l.start, StopReason: "plateau",
	})
	if err != nil {
		t.Fatal(err)
	}
	g := l.github
	if pr.PRNumber != 7 || g.PRs != 1 || len(g.Pushes) != 1 || g.Pushes[0].HeadSHA != l.best || g.Speed != "60" || g.Branch != "factory/exp-home-100-abc" {
		t.Fatalf("pull request = %+v, %+v", pr, g)
	}
	if g.Title != "perf(a): change speed by -40.0% (HOME-100)" {
		t.Errorf("title = %q", g.Title)
	}
	for _, want := range []string{"| `speed` | 100 | 60 |", "Trial 4", "rejected_patch", "`plateau`", "Refs HOME-100"} {
		if !strings.Contains(g.Body, want) {
			t.Errorf("the body has no %q:\n%s", want, g.Body)
		}
	}
}

func TestTrialRejectsAPatchBeforeAnyActor(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"immutable":    {experimenttest.FixtureFile: "two\n"},
		"the contract": {experimenttest.ContractPath: "schema: none\n"},
		"not editable": {"projects/b/x": "x\n"},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLoop(t)
			before := len(l.Turns)
			out := l.trial(l.explore("t1", 1, experimenttest.Turn{Files: files, Hypothesis: "h"}))
			if out.Decision != experiment.DecisionRejected || out.BestSHA != l.ref.BaselineSHA || len(l.Turns) != before {
				t.Fatalf("outcome = %+v, evaluator turns = %v", out, l.Turns)
			}
			if log := l.Log(l.ref.ExpID); len(log) != 1 || log[0].Decision != experiment.DecisionRejected {
				t.Fatalf("log = %+v", log)
			}
		})
	}
}

func TestTrialFailsGate1(t *testing.T) {
	l := newLoop(t)
	out := l.trial(l.explore("t1", 1, experimenttest.Turn{Files: map[string]string{experimenttest.SpeedFile: "1\n", experimenttest.BrokenFile: "x\n"}, Hypothesis: "h"}))
	if out.Decision != experiment.DecisionGate1 || out.Reason != "model" || out.BestSHA != l.ref.BaselineSHA {
		t.Fatalf("outcome = %+v", out)
	}
}

// A fault of the evaluator gives no decision and no line. The next attempt ends
// the same trial, and one more attempt after a lost reply changes nothing.
func TestTrialRunsAgainAfterAFault(t *testing.T) {
	l := newLoop(t)
	turn := l.explore("t1", 1, experimenttest.Speed("80", "h"))
	l.trial(l.explore("t2", 1, experimenttest.Turn{Files: map[string]string{"projects/a/src/other": "x\n"}, Hypothesis: "h"}))
	in := l.input(turn)
	l.Fault = func(turnID string) error {
		if strings.HasSuffix(turnID, "-confirm") {
			return errors.New("no worker")
		}
		return nil
	}
	if _, err := l.acts.RunTrial(t.Context(), in); err == nil || len(l.Log(l.ref.ExpID)) != 1 {
		t.Fatalf("error = %v", err)
	}
	l.Fault = nil
	first, err := l.acts.RunTrial(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	ran := len(l.Turns)
	again, err := l.acts.RunTrial(t.Context(), in)
	if err != nil || again.BestSHA != first.BestSHA || again.Decision != experiment.DecisionKept || len(l.Turns) != ran || len(l.Log(l.ref.ExpID)) != 2 {
		t.Fatalf("again = %+v, %v, want %+v", again, err, first)
	}
}

// Another attempt of a trial on a moved best commit must not make a second commit.
func TestAStaleTrialKeepsItsCommitAcrossAttempts(t *testing.T) {
	l := newLoop(t)
	stale := l.explore("t2", 1, experimenttest.Turn{Files: map[string]string{"projects/a/src/other": "x\n"}, Hypothesis: "h"})
	l.trial(l.explore("t1", 1, experimenttest.Speed("80", "h")))
	in := l.input(stale)
	l.trial(stale)
	first := l.Log(l.ref.ExpID)[1].CandidateSHA
	if _, err := l.acts.RunTrial(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	if log := l.Log(l.ref.ExpID); len(log) != 2 || log[1].CandidateSHA != first || log[1].BaseSHA != in.BestSHA {
		t.Fatalf("log = %+v", log)
	}
}

func TestInspectExplorerTurn(t *testing.T) {
	l := newLoop(t)
	for name, tc := range map[string]struct {
		turn experimenttest.Turn
		want experiment.InspectExplorerTurnResult
	}{
		"a commit":      {experimenttest.Speed("80", "h"), experiment.InspectExplorerTurnResult{Candidate: true}},
		"an escalation": {experimenttest.Turn{Hypothesis: "h", Escalation: "the model\nis wrong"}, experiment.InspectExplorerTurnResult{Escalation: "the model is wrong"}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := l.acts.InspectExplorerTurn(t.Context(), l.explore("t-"+name, 1, tc.turn))
			if err != nil || got != tc.want {
				t.Fatalf("got %+v, %v, want %+v", got, err, tc.want)
			}
		})
	}
	got, err := l.acts.InspectExplorerTurn(t.Context(), l.explore("aborted", 1, experimenttest.Turn{Aborted: true}))
	if err != nil || got.Candidate || !strings.Contains(got.Failed, "137") {
		t.Fatalf("aborted turn = %+v, %v", got, err)
	}
}

// The prompt of an explorer has the contract, the best commit and at most 32 KiB
// of the log, with each kept trial.
func TestExplorerPromptIsBounded(t *testing.T) {
	l := newLoop(t)
	var log []byte
	delta, value := -10.0, 90.0
	for i := range 500 {
		e := experiment.TrialLogEntry{
			Trial: i + 1, Explorer: "exp-HOME-100-e1", BaseSHA: l.best, CandidateSHA: l.best, Hypothesis: strings.Repeat("long @joe ", 40),
			Gate1Status: "pass", Gate2Metric: &value, BaselineMetric: &value, DeltaPct: &delta, Decision: experiment.DecisionNoImprovement,
		}
		if i == 0 {
			e.Decision = experiment.DecisionKept
		}
		line, err := e.Line()
		if err != nil {
			t.Fatal(err)
		}
		log = append(log, line...)
	}
	summary := experiment.LogSummary(mustParse(t, log), 32<<10)
	if len(summary) > 32<<10 || len(summary) < 30<<10 || !strings.HasPrefix(summary, "- Trial 1 ") || !strings.Contains(summary, "- Trial 500 ") || strings.Contains(summary, "- Trial 2 ") {
		t.Fatalf("summary of %d bytes: %.300s", len(summary), summary)
	}
	l.Objects[l.ref.ExpID+"/log.jsonl"] = log
	l.explore("t1", 1, experimenttest.Speed("80", "h"))
	prompt := string(l.Artifacts.Inputs["t1/"+activities.RequestDir(1)+"prompt.md"])
	for _, want := range []string{l.best, "schema: experiment_contract_v1", "## Performance skill (general_perf)", summary, "If `/work/history/` exists", `{"kind":"exp","key":"HOME-100"},{"kind":"area","key":"projects/a"}`} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the prompt has no %.80q", want)
		}
	}
	if len(prompt) > 32<<10+8<<10 {
		t.Errorf("the prompt has %d bytes", len(prompt))
	}

	// A full contract leaves less space for the log. Keep the profile, the
	// instructions and both the first kept trial and the latest trial.
	full := strings.Replace(experimenttest.Contract, "cat projects/a/src/speed", "profile", 1)
	full += "#" + strings.Repeat("x", (8<<10)-len(full)-2) + "\n"
	large := newLoop(t, experimenttest.Contract, full)
	large.Objects[large.ref.ExpID+"/log.jsonl"] = log
	large.explore("t2", 1, experimenttest.Speed("80", "h"))
	prompt = string(large.Artifacts.Inputs["t2/"+activities.RequestDir(1)+"prompt.md"])
	for _, want := range []string{strings.TrimSpace(full), "## Profile", "- Trial 1 ", "- Trial 500 ", "## Performance skill (general_perf)", "## Output"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the large prompt has no %.80q", want)
		}
	}
	if len(prompt) > 40<<10 {
		t.Errorf("the large prompt has %d bytes", len(prompt))
	}
}

func mustParse(t *testing.T, raw []byte) []experiment.TrialLogEntry {
	t.Helper()
	entries, err := experiment.ParseTrialLog(raw)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func TestNoPullRequestWithoutAKeptChange(t *testing.T) {
	l := newLoop(t)
	_, err := l.acts.PublishExperiment(t.Context(), experiment.PublishExperimentInput{Ref: l.ref, BestSHA: l.best, BaselineMetrics: l.start, BestMetrics: l.value})
	if err == nil || l.github.PRs != 0 {
		t.Fatalf("error = %v, pull requests = %d", err, l.github.PRs)
	}
}

func TestPromptsKeepAssignmentAndLastResult(t *testing.T) {
	l := newLoop(t)
	const note, assignment = "Trial 2, your last change: kept.", "## Output reuse buffers"
	if err := l.acts.StageExplorerInputs(t.Context(), experiment.StageExplorerInputsInput{
		Ref: l.ref, TurnID: "explore", Request: 1, Explorer: "e1", BestSHA: l.best, BestMetrics: l.value,
		Notes: note, Assignment: assignment,
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.acts.StageCoordinatorInputs(t.Context(), experiment.StageCoordinatorInputsInput{
		Ref: l.ref, TurnID: "coord", Request: 1, BestSHA: l.best, BestMetrics: l.value,
		Explorers: []experiment.ExplorerNote{{Explorer: "e1", Status: "in a turn", Reason: note, Assignment: assignment}},
	}); err != nil {
		t.Fatal(err)
	}
	for id, wants := range map[string][]string{
		"explore": {"## Assigned hypothesis\n\n> " + assignment, "## Notes for this turn\n\n" + note},
		"coord":   {"e1: in a turn, 0 trials, 0 free units. Last result: " + note + " | Assigned hypothesis: " + assignment},
	} {
		prompt := string(l.Artifacts.Inputs[id+"/"+activities.RequestDir(1)+"prompt.md"])
		for _, want := range wants {
			if !strings.Contains(prompt, want) {
				t.Errorf("%s prompt missing %q", id, want)
			}
		}
		if id == "explore" && strings.Contains(prompt, "\n## Output reuse buffers") {
			t.Errorf("explore prompt left assignment heading unquoted")
		}
	}
}

func TestProfilesFollowTheBestCommit(t *testing.T) {
	l := newLoop(t, "cat projects/a/src/speed", "profile")
	prompt := func(id string) string {
		return string(l.Artifacts.Inputs[id+"/"+activities.RequestDir(1)+"prompt.md"])
	}
	first := l.explore("first", 1, experimenttest.Speed("80", "speed"))
	if got := prompt("first"); !strings.Contains(got, "## Profile\n") || strings.Contains(got, "vs baseline") {
		t.Fatalf("baseline prompt: %s", got)
	}
	l.trial(first)
	l.trial(l.explore("second", 1, experimenttest.Speed("90", "slower")))
	log := l.Log(l.ref.ExpID)
	for _, sha := range []string{l.ref.BaselineSHA, l.best, log[1].CandidateSHA} {
		_, found := l.Objects[l.ref.ExpID+"/profile-"+sha+".json"]
		if found != (sha != log[1].CandidateSHA) {
			t.Fatalf("unexpected profile presence %t for %s", found, sha)
		}
	}
	if err := l.acts.StageCoordinatorInputs(t.Context(), experiment.StageCoordinatorInputsInput{
		Ref: l.ref, TurnID: "coord", Request: 1, BestSHA: l.best, BestMetrics: l.value,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.acts.PublishExperiment(t.Context(), experiment.PublishExperimentInput{
		Ref: l.ref, Repository: "jomcgi-org/homelab", BaseRef: "main", BestSHA: l.best,
		BestMetrics: l.value, BaselineMetrics: l.start, StopReason: "plateau",
	}); err != nil {
		t.Fatal(err)
	}
	for name, out := range map[string]string{"explorer": prompt("second"), "coordinator": prompt("coord"), "PR": l.github.Body} {
		header := "## Profile\n"
		if name == "PR" {
			header = "## Profile attribution\n"
		}
		for _, want := range []string{header, "untrusted evaluator output", "-20.0 vs baseline", "projects/a/src/speed:1"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s missing %q in %s", name, want, out)
			}
		}
	}
}

func (l *loop) stagedHistory(turnID string, request int) []evaluation.HistoryTrial {
	l.t.Helper()
	dir := turnID + "/" + activities.RequestDir(request)
	raw := l.Artifacts.Inputs[dir+evaluation.HistoryInput]
	var history []evaluation.HistoryTrial
	if err := evaluation.DecodeStrict(raw, &history); err != nil || len(raw) > evaluation.MaxHistoryBytes || history == nil {
		l.t.Fatalf("history: %d bytes, %v", len(raw), err)
	}
	return history
}

func TestHistoryUsesLoggedTrialsAndEvaluatedDiffs(t *testing.T) {
	l := newLoop(t)
	first := l.explore("a", 1, experimenttest.Speed("80", "a faster loop"))
	peer := l.explore("b", 1, experimenttest.Turn{Files: map[string]string{"projects/a/src/notes": "second\n"}, Hypothesis: "notes"})
	l.trial(first)
	l.trial(peer)
	l.trial(l.explore("a", 2, experimenttest.Turn{Files: map[string]string{experimenttest.FixtureFile: "immutable\n"}}))
	l.explore("a", 3, experimenttest.Turn{})
	if len(l.stagedHistory("a", 1)) != 0 || len(l.stagedHistory("a", 2)) != 2 {
		t.Fatal("a request received a later trial")
	}
	history := l.stagedHistory("a", 3)
	if len(history) != 3 {
		t.Fatalf("got %d trials", len(history))
	}
	log := l.Log(l.ref.ExpID)
	for i, trial := range history {
		n := 3 - i
		dir := fmt.Sprintf("%s/trials/trial-%d/", l.ref.ExpID, n)
		line, err := log[n-1].Line()
		if err != nil || trial.Trial != n || !bytes.Equal(bytes.TrimSpace(line), trial.Outcome) ||
			string(l.Objects[dir+"patch.diff"]) != trial.Diff || !bytes.Equal(l.Objects[dir+"trace.json"], trial.Trace) {
			t.Fatalf("trial %d = %+v, %v", n, trial, err)
		}
	}
	if !strings.Contains(history[2].Diff, "-100\n+80") || !bytes.Contains(history[2].Trace, []byte(`"stage":"confirm"`)) ||
		!strings.Contains(history[1].Diff, "+second") || strings.Contains(history[1].Diff, "speed") ||
		!strings.Contains(history[0].Diff, "+immutable") || string(history[0].Trace) != "{}" {
		t.Fatalf("wrong files in %s", l.Artifacts.Inputs["a/requests/0003/history.json"])
	}
	if err := l.acts.StageCoordinatorInputs(t.Context(), experiment.StageCoordinatorInputsInput{
		Ref: l.ref, TurnID: "coordinator", BestSHA: l.best, BestMetrics: l.value,
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.Artifacts.Inputs["coordinator/"+evaluation.HistoryInput]; ok {
		t.Fatal("the coordinator got trial history")
	}
}

func TestHistoryBoundsWholeTrialsNewestFirst(t *testing.T) {
	l := newLoop(t)
	l.trial(l.explore("t", 1, experimenttest.Turn{Files: map[string]string{"projects/a/src/large": strings.Repeat("x", evaluation.MaxDiffBytes+1)}}))
	diff := l.Objects[l.ref.ExpID+"/trials/trial-1/patch.diff"]
	if len(diff) > evaluation.MaxDiffBytes || !bytes.HasSuffix(diff, []byte("[diff truncated]\n")) {
		t.Fatalf("large diff: %d bytes", len(diff))
	}
	entry := l.Log(l.ref.ExpID)[0]
	const count = 40
	for i, data := range [][]byte{diff, []byte("small")} {
		var log []byte
		for n := 1; n <= count; n++ {
			entry.Trial = n
			line, err := entry.Line()
			if err != nil {
				t.Fatal(err)
			}
			log = append(log, line...)
			dir := fmt.Sprintf("%s/trials/trial-%d/", l.ref.ExpID, n)
			l.Objects[dir+"patch.diff"], l.Objects[dir+"trace.json"] = data, []byte("{}")
		}
		l.Objects[l.ref.ExpID+"/log.jsonl"] = log
		l.explore("t", i+2, experimenttest.Turn{})
		history := l.stagedHistory("t", i+2)
		want := evaluation.MaxHistoryTrials
		if i == 0 {
			want = evaluation.MaxHistoryBytes/evaluation.MaxDiffBytes - 1
		}
		if len(history) != want {
			t.Fatalf("got %d trials, want %d", len(history), want)
		}
		for j, trial := range history {
			if trial.Trial != count-j || trial.Diff != string(data) {
				t.Fatalf("trial %d is missing or cut", count-j)
			}
		}
	}
}

type failedTraceWrite struct{ experiment.Ledger }

func (f failedTraceWrite) PutExperimentObject(ctx context.Context, expID, name string, data []byte) error {
	if strings.HasSuffix(name, "/trace.json") {
		return errors.New("no trace store")
	}
	return f.Ledger.PutExperimentObject(ctx, expID, name, data)
}

func TestTrialHistoryCommitsWithTheLog(t *testing.T) {
	l := newLoop(t)
	in := l.input(l.explore("t", 1, experimenttest.Speed("80", "faster")))
	l.acts.Ledger = failedTraceWrite{l.Lab}
	if _, err := l.acts.RunTrial(t.Context(), in); err == nil {
		t.Fatal("missing trace accepted")
	}
	l.explore("peer", 1, experimenttest.Turn{})
	if len(l.stagedHistory("peer", 1)) != 0 || len(l.Log(l.ref.ExpID)) != 0 {
		t.Fatal("published a partial trial")
	}
	l.acts.Ledger = l.Lab
	if _, err := l.acts.RunTrial(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	l.explore("peer", 2, experimenttest.Turn{})
	if len(l.stagedHistory("peer", 2)) != 1 {
		t.Fatal("retry did not publish trial")
	}
}

// A peer can append to the log between the history upload and a retry of
// prompt.md. Both inputs of the first attempt must remain reproducible.
func TestExplorerHistoryRetryKeepsItsLogSnapshot(t *testing.T) {
	l := newLoop(t)
	in := experiment.StageExplorerInputsInput{Ref: l.ref, TurnID: "peer", Request: 2, Explorer: "e2", BestSHA: l.best, BestMetrics: l.value}
	stage := func() []byte {
		t.Helper()
		if err := l.acts.StageExplorerInputs(t.Context(), in); err != nil {
			t.Fatal(err)
		}
		dir := in.TurnID + "/" + activities.RequestDir(in.Request)
		return bytes.Join([][]byte{l.Artifacts.Inputs[dir+"prompt.md"], l.Artifacts.Inputs[dir+evaluation.HistoryInput]}, nil)
	}
	before := stage()
	l.trial(l.explore("t", 1, experimenttest.Speed("80", "different loop")))
	if !bytes.Equal(before, stage()) {
		t.Fatal("the retry changed the staged request")
	}
	in.Request++
	if !bytes.Contains(stage(), []byte("different loop")) {
		t.Fatal("the next request did not see the new trial")
	}
}

// A sub-threshold gain is a useful starting point. Its complete Git bundle
// alone can never authorize a push.
func TestArchiveParentCannotPublishWithoutConfirmation(t *testing.T) {
	l := newLoop(t)
	in := l.input(l.explore("step", 1, experimenttest.Speed("98", "two percent")))
	in.BaselineMetrics = l.start
	out, err := l.acts.RunTrial(t.Context(), in)
	if err != nil || out.Decision != experiment.DecisionNoImprovement || out.Candidate == nil || out.Candidate.Kept || out.BestSHA != l.best {
		t.Fatalf("outcome = %+v, %v", out, err)
	}
	_, err = l.acts.PublishExperiment(t.Context(), experiment.PublishExperimentInput{
		Ref: l.ref, BestSHA: out.Candidate.SHA, BaselineMetrics: l.start, BestMetrics: map[string]float64{"speed": 98},
	})
	if err == nil || !strings.Contains(err.Error(), "no kept trial") || len(l.github.Pushes) != 0 {
		t.Fatalf("publish parent = %v, pushes = %v", err, l.github.Pushes)
	}
}

func TestRecordExperimentOutcome(t *testing.T) {
	l := newLoop(t)
	l.trial(l.explore("t1", 1, experimenttest.Speed("80", "h")))
	in := experiment.Outcome{Ref: l.ref, Metric: "speed", BaselineMetrics: l.start, BestMetrics: l.value, TrialsSubmitted: 1}
	for range 2 {
		if err := l.acts.RecordExperimentOutcome(t.Context(), in); err != nil {
			t.Fatal(err)
		}
	}
	var got experiment.Outcome
	if err := json.Unmarshal(l.Objects[in.ExpID+"/outcome.json"], &got); err != nil {
		t.Fatal(err)
	}
	if got.Schema != "experiment_outcome_v1" || got.TrialsKept != 1 || got.TotalMicrodollars != 7 || got.DeltaPct == nil || *got.DeltaPct != -20 {
		t.Fatalf("outcome = %+v", got)
	}
	in.StopReason = "changed"
	if err := l.acts.RecordExperimentOutcome(t.Context(), in); err == nil {
		t.Fatal("replaced immutable receipt")
	}
}
