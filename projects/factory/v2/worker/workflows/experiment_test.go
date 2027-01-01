// invariant: HOME-2806-4
// invariant: HOME-2806-6

package workflows_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	meshv1 "github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author/featuretest"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment/experimenttest"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/payloadguard"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

const (
	expPath         = featuretest.Pool + "/exp=" + featKey
	evaluationTakes = 10 * time.Minute
)

// expWorld is what ExperimentWorkflow meets outside a run. The real author-apply
// and experiment activities run against a Git repository, an itsaplan API, a
// budget ledger and factory-artifacts in memory. play is the model of the
// explorers, and brain is the model of the orchestrator.
type expWorld struct {
	*world
	lab     *experimenttest.Lab
	github  *experimenttest.GitHub
	tracker *featuretest.Tracker
	meter   *featuretest.Meter
	pool    string // of the budget, or empty for the factory pool
	ended   []workflows.PerfExperimentCompletedSignal

	play           func(explorer string, nth int, prompt string) *move
	brain          func(nth int, prompt string) string
	diagnosisTakes time.Duration

	grantOf map[string]activities.ReserveGrantInput
	turns   map[string]int   // of each explorer, and of the orchestrator ("")
	open    map[string]*move // the turns that run now, by explorer
	aborts  int64
	evals   []span
	evalNow int
	spent   uint64
	replays uint64 // the units that the replays used
}

// A move is one turn of an explorer. inform gets each message of its topics while
// the turn runs, and can change what the turn commits.
type move struct {
	experimenttest.Turn
	takes  time.Duration
	cost   uint64
	inform func(m *move, text string)

	turnID, actor, explorer string
	request                 int
	token                   []byte
	commit                  func() string
}

type span struct{ start, end time.Time }

type expRunner struct {
	worldRunner
	x *expWorld
}

func newExpWorld(t *testing.T, edits ...string) *expWorld {
	x := &expWorld{
		world: newWorld(t), lab: experimenttest.New(t, edits...), github: &experimenttest.GitHub{}, meter: featuretest.NewMeter(poolUnits),
		tracker: featuretest.NewTracker(t, featuretest.Issue{ID: featID, Title: "Faster", Description: "Do it."}),
		grantOf: map[string]activities.ReserveGrantInput{}, turns: map[string]int{}, open: map[string]*move{},
	}
	x.runner = &expRunner{worldRunner{x.world}, x}
	x.begin = x.checkGrant
	x.play = func(explorer string, nth int, _ string) *move { return idea(explorer, nth) }
	x.brain = func(int, string) string { return "" }
	x.around = x.slowEvaluation
	return x
}

// idea is a turn with a commit that does not change the metric. e2 is a little
// slower, so that the candidates always have the same order.
func idea(explorer string, nth int) *move {
	takes := 10 * time.Minute
	if explorer == "e2" {
		takes = 13 * time.Minute
	}
	return &move{takes: takes, Turn: experimenttest.Turn{
		Hypothesis: fmt.Sprintf("idea %d of %s", nth, explorer),
		Files:      map[string]string{"projects/a/src/" + explorer: fmt.Sprintf("%d\n", nth)},
	}}
}

func gain(speed string) *move {
	return &move{takes: 10 * time.Minute, Turn: experimenttest.Speed(speed, "a faster loop")}
}

func explorerOf(workflowID string) string {
	_, id, _ := strings.Cut(workflowID, "/explorer/")
	return id
}

// checkGrant checks the grants: no actor starts before the controller measured
// the baseline (OPT-4), and each explorer is a resident of its topics (OPT-5).
func (x *expWorld) checkGrant(in activities.ReserveGrantInput) {
	x.grantOf[in.TurnID] = in
	x.lab.Artifacts.Flows[in.TurnID], x.lab.Artifacts.Zones[in.TurnID] = in.WorkflowID, in.Role
	if len(x.evals) == 0 || x.evals[0].end.IsZero() {
		x.broken("%s starts before the baseline has a value", in.TurnID)
	}
	explorer := explorerOf(in.WorkflowID)
	if !strings.HasSuffix(in.TurnID, author.ExperimentBudget{Pool: x.pool, IssueKey: featKey, Explorer: explorer}.TurnSuffix()) {
		x.broken("the turn %s does not name the envelope of %q", in.TurnID, explorer)
	}
	want := map[string]string{
		"TURN_AGENT_RESIDENT": "true", "TURN_AGENT_INBOX_POLL_SEC": "5",
		"SESSION_MESH_TOPICS": `[{"kind":"exp","key":"HOME-100"},{"kind":"area","key":"projects/a"}]`,
	}
	role, seconds := author.ExplorerRole, int64(24*3600)
	if explorer == "" {
		want, role, seconds = nil, author.OrchestratorRole, 7*24*3600
		if in.ActorTemplate != "orchestrator-v2-r5" || in.Assignment.CLI != "claude" || in.Assignment.Model != "claude-opus-5-6" ||
			!slices.Equal(in.ModelAllowlist, []string{in.Assignment.Model}) {
			x.broken("unexpected orchestrator grant: %+v, assignment: %+v", in, in.Assignment)
		}
	}
	for name, value := range want {
		if in.Assignment.Env[name] != value {
			x.broken("%s has %s=%q, want %q", in.TurnID, name, in.Assignment.Env[name], value)
		}
	}
	if in.Role != role || in.ExpiresInSeconds != seconds {
		x.broken("%s has the role %q for %d seconds", in.TurnID, in.Role, in.ExpiresInSeconds)
	}
}

// slowEvaluation gives each evaluation a duration, and proves that the one worker
// of the evaluator pool never gets two of them. It also ends an aborted turn.
func (x *expWorld) slowEvaluation(ctx context.Context, info *activity.Info, body func(context.Context) (any, error)) (any, error) {
	out, err := body(ctx)
	switch info.ActivityType.Name {
	case "AbortExplorerTurn":
		for _, m := range x.open {
			if turn := x.lab.Artifacts.Turns[x.grantOf[m.turnID].WorkflowID]; turn.TurnID == m.turnID && turn.AbortGeneration > x.aborts {
				x.aborts = turn.AbortGeneration
				m.Turn = experimenttest.Turn{Aborted: true}
				x.after(0, func() { x.ends(m) })
			}
		}
	case "MeasureBaseline", "RunTrial":
		if err != nil {
			return out, err
		}
		if x.evalNow++; x.evalNow > 1 {
			x.broken("%d evaluations run at one time", x.evalNow)
		}
		at := len(x.evals)
		x.evals = append(x.evals, span{start: x.env.Now()})
		token := info.TaskToken
		x.after(evaluationTakes, func() {
			x.evalNow--
			x.evals[at].end = x.env.Now()
			_ = x.env.CompleteActivity(token, out, nil) // refused after a cancel
		})
		return nil, activity.ErrResultPending
	}
	return out, err
}

func (r *expRunner) AwaitTurnCommit(ctx context.Context, in activities.AwaitTurnCommitInput) (activities.AwaitTurnCommitResult, error) {
	x, grant := r.x, r.x.grantOf[in.TurnID]
	if state := x.actors[in.ActorName]; in.Request < 1 || (in.Request > 1) != (state == "parked") || x.grants[in.TurnID] != "active" {
		x.broken("request %d goes to %s, which is %q", in.Request, in.ActorName, state)
	}
	explorer := explorerOf(grant.WorkflowID)
	prompt := string(x.lab.Artifacts.Inputs[in.TurnID+"/"+activities.RequestDir(in.Request)+"prompt.md"])
	x.turns[explorer]++
	var m *move
	if explorer == "" {
		text := fmt.Sprintf(`{"schema": %q, "experiment_key": %q, "summary": "s", "intents": [%s]}`,
			author.ExperimentIntentsSchema, featKey, x.brain(x.turns[""], prompt))
		m = &move{takes: time.Minute, cost: featUnit / 4}
		if x.turns[""] == 1 && x.diagnosisTakes > 0 {
			m.takes = x.diagnosisTakes
		}
		m.commit = func() string {
			return x.lab.Artifacts.CommitWake(2*in.Request, in.TurnID, author.OrchestratorRole, text)
		}
	} else {
		m = x.play(explorer, x.turns[explorer], prompt)
		if m.cost == 0 {
			m.cost = featUnit
		}
		m.commit = func() string { return x.lab.Commit(in.TurnID, in.Request, m.Turn) }
	}
	m.explorer, m.turnID, m.actor, m.request, m.token = explorer, in.TurnID, in.ActorName, in.Request, activity.GetInfo(ctx).TaskToken
	x.actors[in.ActorName] = "running"
	x.open[explorer] = m
	x.lab.Artifacts.Turns[grant.WorkflowID] = author.ChildTurn{TurnID: in.TurnID, AbortGeneration: x.aborts}
	x.note("%s: turn %d starts", explorer, x.turns[explorer])
	x.after(m.takes, func() { x.ends(m) })
	return activities.AwaitTurnCommitResult{}, activity.ErrResultPending
}

// ends commits a turn that runs, and parks its actor.
func (x *expWorld) ends(m *move) {
	if x.open[m.explorer] != m || x.actors[m.actor] != "running" {
		return
	}
	delete(x.open, m.explorer)
	delete(x.lab.Artifacts.Turns, x.grantOf[m.turnID].WorkflowID)
	path := x.path()
	if m.explorer != "" {
		path += "/explorer=" + m.explorer
	}
	x.meter.Spend(path, m.cost)
	x.spent += m.cost
	x.actors[m.actor] = "parked"
	x.requests = append(x.requests, fmt.Sprintf("%s#%d", m.explorer, m.request))
	res := x.committed(m.turnID)
	res.Resident, res.ManifestSHA256 = true, m.commit()
	if err := x.env.CompleteActivity(m.token, res, nil); err != nil {
		x.t.Error(err)
	}
}

// notify is ate-mesh: the turns that run on the topic of the experiment get the
// message in their next inbox poll.
func (x *expWorld) notify(from, text string) {
	for _, explorer := range []string{"e1", "e2"} {
		m := x.open[explorer]
		if m == nil || explorer == from || m.inform == nil {
			continue
		}
		var topics []review.MeshTopic
		if err := json.Unmarshal([]byte(x.grantOf[m.turnID].Assignment.Env["SESSION_MESH_TOPICS"]), &topics); err != nil {
			x.broken("the topics of %s: %v", explorer, err)
		}
		if slices.Contains(topics, review.MeshTopic{Kind: "exp", Key: featKey}) {
			m.inform(m, text)
		}
	}
}

// path is the envelope of the experiment.
func (x *expWorld) path() string { return cmp.Or(x.pool, featuretest.Pool) + "/exp=" + featKey }

func expInput() workflows.ExperimentInput {
	return workflows.ExperimentInput{
		Binding: "homelab", Project: "HOME", IssueKey: featKey, IssueID: featID, ContractPath: experimenttest.ContractPath, EvaluatorTemplate: "evaluator-v2",
	}
}

func (x *expWorld) start(in workflows.ExperimentInput) error {
	env := x.newEnv(func(string, int) {})
	env.RegisterWorkflow(workflows.ExperimentWorkflow)
	apply := &author.AuthorApplyActivities{
		Meter: x.meter, Artifacts: x.lab.Artifacts, PushGuard: x.github, GitHub: x.github, Tracker: &author.ItsaplanClient{BaseURL: x.tracker.URL, APIKey: "key"},
	}
	x.lab.Charge = func(turnID string, units uint64) {
		if !strings.HasSuffix(turnID, author.ExperimentBudget{Pool: x.pool, IssueKey: featKey, Replay: true}.TurnSuffix()) {
			x.broken("the replay turn %s does not name its account", turnID)
		}
		x.meter.Spend(x.path()+"/replay=eval", units)
		x.lab.Artifacts.Settle(turnID, units)
		x.spent += units
		x.replays += units
	}
	env.RegisterActivity(x.lab.Activities(apply))
	env.RegisterActivity(apply)
	env.OnSignalExternalWorkflow(mock.Anything, perfWorkflowID, "", workflows.SignalPerfExperimentCompleted, mock.Anything).Return(
		func(_, _, _, _ string, arg any) error {
			x.ended = append(x.ended, arg.(workflows.PerfExperimentCompletedSignal))
			if len(x.actors) != 0 {
				x.broken("the perf orchestrator gets the end before the actors %v end", x.actors)
			}
			return nil
		}).Maybe()
	return x.runs(workflows.ExperimentWorkflow, in)
}

// clean checks what each end leaves: no actor, and no free unit outside the pool.
func (x *expWorld) clean(t *testing.T) {
	t.Helper()
	if len(x.actors) != 0 {
		t.Errorf("actors = %v", x.actors)
	}
	if _, _, _, free := x.meter.Balance(cmp.Or(x.pool, featuretest.Pool)); free != poolUnits-x.spent {
		t.Errorf("the pool has %d free units, and the experiment used %d", free, x.spent)
	}
	for _, path := range []string{x.path(), x.path() + "/explorer=e1", x.path() + "/explorer=e2", x.path() + "/replay=eval"} {
		if _, _, _, free := x.meter.Balance(path); free != 0 {
			t.Errorf("%s keeps %d units", path, free)
		}
	}
}

func (x *expWorld) outcome(t *testing.T) experiment.Outcome {
	t.Helper()
	var out experiment.Outcome
	if err := json.Unmarshal(x.lab.Objects[x.status().ExpID+"/outcome.json"], &out); err != nil {
		t.Fatal(err)
	}
	if out.Schema != "experiment_outcome_v1" || out.StartedAt.IsZero() || out.FinishedAt.IsZero() || out.FinishedAt.After(x.env.Now()) {
		t.Fatalf("invalid outcome: %+v", out)
	}
	return out
}

// finish plays the experiment to its end (OPT-6).
func (x *expWorld) finish(t *testing.T, in workflows.ExperimentInput, reason string) workflows.ExperimentResult {
	t.Helper()
	defer x.check(t)
	if err := x.start(in); err != nil {
		t.Fatalf("the experiment failed: %v\n%s", err, strings.Join(x.trace, "\n"))
	}
	var res workflows.ExperimentResult
	if err := x.env.GetWorkflowResult(&res); err != nil || res.Reason != reason {
		t.Fatalf("result = %+v, %v, want %s\n%s", res, err, reason, strings.Join(x.trace, "\n"))
	}
	x.clean(t)
	want := 1
	if res.BestSHA == res.BaselineSHA {
		want = 0
	}
	if x.github.PRs != want || len(x.github.Pushes) != want || (res.PRNumber != 0) != (want == 1) {
		t.Errorf("%d pull requests, want %d: %+v", x.github.PRs, want, res)
	}
	out := x.outcome(t)
	expected := "no_pr"
	if want == 1 {
		expected = "pr_open"
	} else if reason == workflows.ExperimentStopped {
		expected = "stopped"
	}
	if out.Outcome != expected || out.StopReason != reason || out.PRNumber != res.PRNumber || out.PRURL != res.PRURL || out.TrialsSubmitted != res.Trials || out.BestSHA != res.BestSHA {
		t.Errorf("outcome = %+v, result = %+v", out, res)
	}
	if res.BaselineSHA != x.lab.Baseline() || res.BaselineMetrics["speed"] != 100 || x.started["MeasureBaseline"] != 1 {
		t.Errorf("baseline = %+v", res)
	}
	return res
}

func (x *expWorld) status() workflows.ExperimentStatus {
	var out workflows.ExperimentStatus
	value, err := x.env.QueryWorkflow(workflows.QueryExperimentStatus)
	if err == nil {
		err = value.Get(&out)
	}
	if err != nil {
		x.broken("experiment-status: %v", err)
	}
	return out
}

// at runs step outside the lock of the world, as featureWorld.at does.
func (x *expWorld) at(d time.Duration, step func()) {
	x.env.RegisterDelayedCallback(step, d+500*time.Millisecond)
}

// --- The tests. --------------------------------------------------------------

func TestExperimentExplorerGrants(t *testing.T) {
	const (
		codex  = "coder-v2-systrap-r5"
		claude = "coder-v2-systrap-claude-r5"
		sonnet = "\n  explorer_cli: claude\n  explorer_model: claude-sonnet-5-6"
	)
	for name, tc := range map[string]struct {
		contract                         string
		cli, model, template             string
		wantCLI, wantModel, wantTemplate string
	}{
		"default":                           {"", "", "", "", "codex", "gpt-6.3-astra", codex},
		"contract CLI":                      {"\n  explorer_cli: claude", "", "", "", "claude", "claude-opus-5-6", claude},
		"contract model":                    {sonnet, "", "", "", "claude", "claude-sonnet-5-6", claude},
		"input changes CLI":                 {sonnet, "codex", "", "", "codex", "gpt-6.3-astra", codex},
		"input changes model":               {sonnet, "", "claude-opus-5-6", "", "claude", "claude-opus-5-6", claude},
		"Claude template alone":             {"", "", "", claude, "claude", "claude-opus-5-6", claude},
		"Codex template overrides contract": {sonnet, "", "", codex, "codex", "gpt-6.3-astra", codex},
		"explicit r4 Claude":                {"", "", "", "coder-v2-systrap-claude-r4", "claude", "claude-opus-5-6", "coder-v2-systrap-claude-r4"},
		"explicit r4 Codex":                 {sonnet, "", "", "coder-v2-systrap-r4", "codex", "gpt-6.3-astra", "coder-v2-systrap-r4"},
		"custom template":                   {sonnet, "codex", "gpt-6.2-astra", "custom", "codex", "gpt-6.2-astra", "custom"},
	} {
		t.Run(name, func(t *testing.T) {
			x := newExpWorld(t, "max_trials: 8", "max_trials: 1"+tc.contract, "max_parallel_explorers: 2", "max_parallel_explorers: 1")
			in := expInput()
			in.ExplorerCLI, in.ExplorerModel, in.ExplorerTemplate = tc.cli, tc.model, tc.template
			x.finish(t, in, workflows.ExperimentMaxTrials)
			if x.turns[""] != 0 {
				t.Fatal("the single explorer waited for a plan")
			}
			for _, g := range x.grantOf {
				if g.Role != author.ExplorerRole {
					continue
				}
				if g.Pool != "coder-v2-systrap" || g.PoolName != g.Pool || g.ActorTemplate != tc.wantTemplate ||
					g.Assignment.CLI != tc.wantCLI || g.Assignment.Model != tc.wantModel || !slices.Equal(g.ModelAllowlist, []string{tc.wantModel}) {
					t.Fatalf("grant = %+v, assignment = %+v, want %+v", g, g.Assignment, tc)
				}
				return
			}
			t.Fatal("no explorer grant")
		})
	}
}

func TestExperimentInitialDiagnosis(t *testing.T) {
	x := newExpWorld(t, "cat projects/a/src/speed", "profile")
	x.brain = func(nth int, prompt string) string {
		if nth != 1 || x.turns["e1"]+x.turns["e2"] != 0 {
			x.broken("unexpected diagnosis at turns %v", x.turns)
		}
		for _, want := range []string{"## Profile", "Amdahl ceiling", "e1: not started", "e2: not started", "assign_hypothesis", "expected speedup"} {
			if !strings.Contains(prompt, want) {
				x.broken("the initial prompt lacks %q", want)
			}
		}
		return `{"kind":"cancel_work_item","explorer":"e1","mode":"hard_stop","reason":"stop"},
			{"kind":"transfer_budget","explorer":"e2","amount_units":5000000,"reason":"extra"},
			{"kind":"assign_hypothesis","explorer":"e1","reason":"reuse buffers"},
			{"kind":"assign_hypothesis","explorer":"e2","reason":"skip formatting"}`
	}
	x.play = func(explorer string, nth int, prompt string) *move {
		want, other := "reuse buffers", "skip formatting"
		if explorer == "e2" {
			want, other = other, want
		}
		if strings.Contains(prompt, "## Assigned hypothesis\n\n> "+want) != (nth == 1) || strings.Contains(prompt, other) {
			x.broken("wrong assignment for %s on turn %d", explorer, nth)
		}
		return idea(explorer, nth)
	}
	x.finish(t, expInput(), workflows.ExperimentPlateau)
	if x.started["AuthorizeExplorerStop"] != 0 || x.started["TransferExplorerBudget"] != 0 {
		t.Fatalf("the diagnosis applied controls: %v", x.started)
	}
	if x.turns[""] != 1 || x.turns["e1"] == 0 || x.turns["e2"] == 0 {
		t.Fatalf("turns = %v", x.turns)
	}
}

func TestExperimentAssignmentSurvivesNoCommit(t *testing.T) {
	x := newExpWorld(t)
	x.brain = func(int, string) string {
		return `{"kind":"assign_hypothesis","explorer":"e1","reason":"reuse buffers"}`
	}
	x.play = func(explorer string, nth int, prompt string) *move {
		if explorer == "e1" {
			if strings.Contains(prompt, "## Assigned hypothesis\n\n> reuse buffers") != (nth <= 2) {
				x.broken("wrong assignment on turn %d", nth)
			}
			switch nth {
			case 1:
				return &move{takes: time.Minute}
			case 2:
				if !strings.Contains(prompt, "Your last turn gave no commit") {
					x.broken("missing no-commit feedback")
				}
			case 3:
				if !strings.Contains(prompt, "your last change:") || strings.Contains(prompt, "Your last turn gave no commit") {
					x.broken("expected only the latest trial feedback")
				}
			}
		}
		return idea(explorer, nth)
	}
	x.finish(t, expInput(), workflows.ExperimentPlateau)
	if x.turns["e1"] < 3 {
		t.Fatalf("turns = %v", x.turns)
	}
}

func TestExperimentAbortClearsUnreplacedAssignment(t *testing.T) {
	x := newExpWorld(t)
	x.brain = func(nth int, prompt string) string {
		if nth == 1 {
			return `{"kind":"assign_hypothesis","explorer":"e1","reason":"reuse buffers"}`
		}
		if strings.Contains(prompt, "Trial 1 of e2 improved speed") {
			return `{"kind":"cancel_work_item","explorer":"e1","mode":"abort_turn","reason":"stale idea"}`
		}
		return ""
	}
	x.play = func(explorer string, nth int, prompt string) *move {
		switch {
		case explorer == "e2" && nth == 1:
			return gain("80")
		case explorer == "e1" && nth == 1:
			if !strings.Contains(prompt, "## Assigned hypothesis\n\n> reuse buffers") {
				x.broken("e1 missing initial assignment")
			}
			m := idea(explorer, nth)
			m.takes = 25 * time.Minute
			return m
		case explorer == "e1" && nth == 2:
			if strings.Contains(prompt, "## Assigned hypothesis") || strings.Contains(prompt, "reuse buffers") {
				x.broken("abort without replacement kept old assignment: %s", prompt)
			}
			if !strings.Contains(prompt, "The orchestrator ended your last turn: stale idea") {
				x.broken("e1 missing abort note")
			}
		}
		return idea(explorer, nth)
	}
	x.finish(t, expInput(), workflows.ExperimentPlateau)
	if x.aborts != 1 || x.turns["e1"] < 2 {
		t.Fatalf("aborts = %d, turns = %v", x.aborts, x.turns)
	}
}

func TestExperimentTopUpPreservesLastResult(t *testing.T) {
	x := newExpWorld(t)
	sawBoth := false
	x.brain = func(_ int, prompt string) string {
		if strings.Contains(prompt, "e1 used its trial budget") {
			return `{"kind":"transfer_budget","explorer":"e1","amount_units":5000000,"reason":"extra"},
				{"kind":"assign_hypothesis","explorer":"e1","reason":"reuse buffers"}`
		}
		if strings.Contains(prompt, "check the input size") {
			for line := range strings.SplitSeq(prompt, "\n") {
				if strings.Contains(line, "e1: in a turn") && strings.Contains(line, "Last result: Trial 1, your last change:") &&
					strings.Contains(line, "Assigned hypothesis: reuse buffers") {
					sawBoth = true
				}
			}
		}
		return ""
	}
	x.play = func(explorer string, nth int, prompt string) *move {
		m := idea(explorer, nth)
		switch {
		case explorer == "e1" && nth == 1:
			m.cost = 10 * featUnit
		case explorer == "e1" && nth == 2:
			if !strings.Contains(prompt, "## Assigned hypothesis\n\n> reuse buffers") || !strings.Contains(prompt, "Trial 1, your last change:") {
				x.broken("the top-up lost the assignment or the trial result")
			}
		case explorer == "e2" && nth == 1:
			m.takes = 25 * time.Minute // wake the coordinator during e1's second turn
			m.Escalation = "check the input size"
		}
		return m
	}
	x.finish(t, expInput(), workflows.ExperimentPlateau)
	if !sawBoth || x.started["TransferExplorerBudget"] != 1 {
		t.Fatalf("coordinator saw both: %t, activities = %v", sawBoth, x.started)
	}
}

func TestExperimentDiagnosisDeadline(t *testing.T) {
	for name, tc := range map[string]struct {
		hours    string
		stop     bool
		reason   string
		wantPlan bool
	}{
		"baseline exhausted the clock":   {"0.1", false, workflows.ExperimentWallClock, false},
		"clock expires during diagnosis": {"0.2", false, workflows.ExperimentWallClock, true},
		"operator stop":                  {"8", true, workflows.ExperimentStopped, true},
		"plan timeout":                   {"8", false, workflows.ExperimentPlateau, true},
	} {
		t.Run(name, func(t *testing.T) {
			x := newExpWorld(t, "max_wall_clock_h: 8", "max_wall_clock_h: "+tc.hours)
			x.diagnosisTakes = 20 * time.Minute
			x.brain = func(int, string) string {
				if tc.stop {
					x.at(time.Minute, func() {
						x.env.SignalWorkflow(workflows.SignalExperimentStop, workflows.ExperimentStopSignal{IssueKey: featKey})
					})
				}
				return `{"kind":"assign_hypothesis","explorer":"e1","reason":"too late"}`
			}
			x.play = func(explorer string, nth int, prompt string) *move {
				elapsed := x.env.Now().Sub(x.evals[0].end)
				if nth == 1 && (elapsed < 10*time.Minute || elapsed > 11*time.Minute || strings.Contains(prompt, "## Assigned hypothesis")) {
					x.broken("%s started after %s or got a late assignment", explorer, elapsed)
				}
				return idea(explorer, nth)
			}
			x.finish(t, expInput(), tc.reason)
			if (x.turns[""] == 1) != tc.wantPlan || x.started["ReadExperimentIntents"] != 0 {
				t.Fatalf("turns = %v, activities = %v", x.turns, x.started)
			}
			if tc.reason != workflows.ExperimentPlateau && (x.turns["e1"]+x.turns["e2"] != 0 || x.clock.Sub(x.evals[0].end) > 3*time.Minute) {
				t.Fatalf("the experiment did not stop promptly: %v, turns = %v", x.clock, x.turns)
			}
		})
	}
}

func TestExperimentDiagnosisBoundsIntentReadOutage(t *testing.T) {
	x := newExpWorld(t)
	around := x.around
	x.around = func(ctx context.Context, info *activity.Info, body func(context.Context) (any, error)) (any, error) {
		if info.ActivityType.Name == "ReadExperimentIntents" {
			return nil, errors.New("artifacts unavailable")
		}
		return around(ctx, info, body)
	}
	x.play = func(explorer string, nth int, _ string) *move {
		if elapsed := x.env.Now().Sub(x.evals[0].end); nth == 1 && elapsed > 11*time.Minute {
			x.broken("%s waited %s for the diagnosis", explorer, elapsed)
		}
		return idea(explorer, nth)
	}
	x.finish(t, expInput(), workflows.ExperimentPlateau)
	if x.started["ReadExperimentIntents"] < 2 {
		t.Fatal("the intent read did not retry")
	}
}

func TestExperimentStartsAfterFailedDiagnosis(t *testing.T) {
	x := newExpWorld(t)
	x.brain = func(int, string) string {
		return `{"kind":"assign_hypothesis","explorer":"e1","reason":""}`
	}
	x.finish(t, expInput(), workflows.ExperimentPlateau)
	if x.started["ReadExperimentIntents"] != 1 || x.turns["e1"] == 0 || x.turns["e2"] == 0 {
		t.Fatalf("turns = %v, activities = %v", x.turns, x.started)
	}
}

// Two explorers run to a plateau. e2 changes its hypothesis in its turn after a
// message of e1, it submits while the evaluator has the candidate of e1, and the orchestrator aborts one
// turn of e1 after the best commit moved.
func TestExperimentRunsTwoExplorersToAPlateau(t *testing.T) {
	x := newExpWorld(t)
	// The explorer restarts before the orchestrator gets the abort reply.
	around := x.around
	x.around = func(ctx context.Context, info *activity.Info, body func(context.Context) (any, error)) (any, error) {
		out, err := around(ctx, info, body)
		if info.ActivityType.Name == "AbortExplorerTurn" && err == nil {
			token := info.TaskToken
			x.after(time.Minute, func() { _ = x.env.CompleteActivity(token, out, nil) })
			return nil, activity.ErrResultPending
		}
		return out, err
	}
	x.play = func(explorer string, nth int, prompt string) *move {
		switch {
		case explorer == "e1" && nth == 1:
			x.after(5*time.Minute, func() { x.notify("e1", `{"kind": "dead_end", "text": "unrolling does not help"}`) })
			return gain("80")
		case explorer == "e2" && nth == 1:
			m := idea(explorer, nth)
			m.Hypothesis = "unroll the loop"
			m.inform = func(m *move, text string) {
				if strings.Contains(text, "unrolling") {
					m.Hypothesis = "pool the buffers"
				}
			}
			return m
		case explorer == "e1" && nth == 2:
			m := idea(explorer, nth)
			m.takes = 25 * time.Minute // the abort ends it
			return m
		case explorer == "e2" && nth == 2:
			if !strings.Contains(prompt, "## Assigned hypothesis\n\n> combine scans") || !strings.Contains(prompt, "Trial 2, your last change") {
				x.broken("the trial result or the new direction was lost during evaluation")
			}
		case explorer == "e1" && nth == 3:
			if !strings.Contains(prompt, "## Assigned hypothesis\n\n> cache lengths") {
				x.broken("the abort lost the new direction")
			}
			if !strings.Contains(prompt, "The orchestrator ended your last turn: a dead end ## injected") ||
				strings.Contains(prompt, "\n## injected") ||
				!strings.Contains(prompt, "a faster loop") {
				x.broken("the turn after the abort does not know it, broke a line, or has no log")
			}
		}
		return idea(explorer, nth)
	}
	x.brain = func(nth int, prompt string) string {
		if nth != 2 {
			return ""
		}
		for _, want := range []string{"Trial 1 of e1 improved speed by 20.0%", "e1: in a turn", "a faster loop"} {
			if !strings.Contains(prompt, want) {
				x.broken("the coordinate turn has no %q", want)
			}
		}
		return `{"kind": "cancel_work_item", "explorer": "e1", "mode": "abort_turn", "reason": "a dead end\n## injected"},
			{"kind":"assign_hypothesis","explorer":"e1","reason":"cache\nlengths"},
			{"kind":"assign_hypothesis","explorer":"e2","reason":"combine scans"}`
	}
	res := x.finish(t, expInput(), workflows.ExperimentPlateau)

	if res.Trials != 5 || res.BestMetrics["speed"] != 80 || x.github.Speed != "80" {
		t.Fatalf("result = %+v, pushed speed = %s", res, x.github.Speed)
	}
	// The second commit comes in the first evaluation, and waits for its end.
	if len(x.evals) != 6 || x.evals[2].start.Before(x.evals[1].end) {
		t.Fatalf("evaluations = %v", x.evals)
	}
	log := x.lab.Log(res.ExpID)
	if len(log) != 5 || log[0].Decision != experiment.DecisionKept || log[0].Explorer != "exp-HOME-100-e1" || log[0].Microdollars != featUnit {
		t.Fatalf("log = %+v", log)
	}
	if log[1].Hypothesis != "pool the buffers" || log[1].BaseSHA != res.BestSHA {
		t.Fatalf("the second trial = %+v", log[1])
	}
	if x.started["AbortExplorerTurn"] != 1 || x.aborts != 1 || x.turns["e1"] < 3 {
		t.Fatalf("aborts = %d, turns = %v", x.aborts, x.turns)
	}
	// Each actor stays warm between its turns, also after the abort.
	if got := x.lifecycle(); got != "created 3, deleted 3, reserved 3, revoked 3" {
		t.Fatalf("%s for %v", got, x.requests)
	}
	for _, want := range []string{"Trial 1", "pool the buffers", "`plateau`", "Refs HOME-100"} {
		if !strings.Contains(x.github.Body, want) {
			t.Errorf("the pull request has no %q:\n%s", want, x.github.Body)
		}
	}
}

func TestExperimentHardStopsOneExplorer(t *testing.T) {
	for _, hold := range []bool{false, true} {
		t.Run(fmt.Sprintf("hold=%t", hold), func(t *testing.T) {
			x := newExpWorld(t)
			if hold {
				x.tracker.Edit(featID, func(i *featuretest.Issue) { i.Labels = []int64{featuretest.LabelHold} })
			}
			x.play = func(explorer string, nth int, _ string) *move {
				m := idea(explorer, nth)
				if explorer == "e1" && nth == 1 {
					return gain("80")
				}
				if explorer == "e2" && nth == 1 {
					m.takes = 25 * time.Minute // its first turn runs when the stop comes
				}
				return m
			}
			x.brain = func(nth int, prompt string) string {
				if nth == 2 {
					x.after(2*time.Minute, func() {
						_, _, _, free := x.meter.Balance(expPath + "/explorer=e2")
						if stopped := free == 0 && x.open["e2"] != nil && x.actors[x.open["e2"].actor] == ""; stopped == hold {
							x.broken("e2 has %d units after the decision", free)
						}
					})
					return cancelExplorer("e2", "hard_stop")
				}
				return ""
			}
			res := x.finish(t, expInput(), workflows.ExperimentPlateau)
			if _, used, _, _ := x.meter.Balance(expPath + "/explorer=e2"); (used == 0) == hold {
				t.Fatalf("e2 used %d units", used)
			}
			if res.BestMetrics["speed"] != 80 {
				t.Fatalf("result = %+v", res)
			}
		})
	}
}

func cancelExplorer(explorer, mode string) string {
	return fmt.Sprintf(`{"kind": "cancel_work_item", "explorer": %q, "mode": %q, "reason": "a dead end"}`, explorer, mode)
}

func TestExperimentStopConditions(t *testing.T) {
	stop := func(x *expWorld, d time.Duration) {
		x.at(d, func() {
			x.env.SignalWorkflow(workflows.SignalExperimentStop, workflows.ExperimentStopSignal{RequestedBy: "jomcgi", Reason: "enough"})
		})
	}
	better := func(speed string) func(*expWorld) {
		return func(x *expWorld) {
			x.play = func(explorer string, nth int, _ string) *move {
				if explorer == "e1" && nth == 1 {
					return gain(speed)
				}
				return idea(explorer, nth)
			}
		}
	}
	for name, tc := range map[string]struct {
		edits  []string
		set    func(*expWorld)
		reason string
		trials int
		best   float64
	}{
		"target met":                 {nil, better("9"), workflows.ExperimentTargetMet, 1, 9},
		"the baseline has the value": {[]string{"target_value: 10", "target_value: 100"}, func(*expWorld) {}, workflows.ExperimentTargetMet, 0, 100},
		"plateau without a gain":     {nil, func(*expWorld) {}, workflows.ExperimentPlateau, 4, 100},
		"trial cap":                  {[]string{"max_trials: 8", "max_trials: 3", "plateau_limit: 4", "plateau_limit: 3"}, better("80"), workflows.ExperimentMaxTrials, 3, 80},
		"wall clock in a turn":       {[]string{"max_wall_clock_h: 8", "max_wall_clock_h: 0.6"}, better("80"), workflows.ExperimentWallClock, 2, 80},
		"budget": {nil, func(x *expWorld) {
			x.play = func(explorer string, nth int, _ string) *move {
				m := idea(explorer, nth)
				m.cost = 10 * featUnit // the envelope of an explorer
				return m
			}
		}, workflows.ExperimentBudget, 2, 100},
		"operator in a turn": {nil, func(x *expWorld) {
			better("80")(x)
			x.onStart = func(name string, nth, attempt int) {
				if name == "RunTrial" && nth == 2 {
					stop(x, 5*time.Minute)
				}
			}
		}, workflows.ExperimentStopped, 2, 80},
		"a stop of another issue": {nil, func(x *expWorld) {
			x.onStart = func(name string, nth, _ int) {
				if name == "RunTrial" && nth == 1 {
					x.env.SignalWorkflow(workflows.SignalExperimentStop, workflows.ExperimentStopSignal{IssueKey: "HOME-7", RequestedBy: "jomcgi"})
				}
			}
		}, workflows.ExperimentPlateau, 4, 100},
		"operator in the baseline": {nil, func(x *expWorld) {
			x.onStart = func(name string, _, _ int) {
				if name == "AllocateExperimentBudget" {
					stop(x, time.Minute)
				}
			}
		}, workflows.ExperimentStopped, 0, 0},
		"no explorer commits": {nil, func(x *expWorld) {
			x.play = func(string, int, string) *move { return &move{takes: time.Minute} }
		}, workflows.ExperimentExplorersStopped, 0, 100},
		"the evaluator fails": {nil, func(x *expWorld) {
			x.lab.Fault = func(turnID string) error {
				if !strings.Contains(turnID, "baseline") {
					return errors.New("no worker")
				}
				return nil
			}
		}, workflows.ExperimentEvaluatorFailed, 3, 100},
	} {
		t.Run(name, func(t *testing.T) {
			x := newExpWorld(t, tc.edits...)
			tc.set(x)
			if tc.best == 0 { // stopped before the baseline has a value
				defer x.check(t)
				if err := x.start(expInput()); err != nil {
					t.Fatal(err)
				}
				var res workflows.ExperimentResult
				if err := x.env.GetWorkflowResult(&res); err != nil || res.Reason != tc.reason || x.started["ReserveGrant"] != 0 || x.github.PRs != 0 {
					t.Fatalf("result = %+v, %v", res, err)
				}
				x.clean(t)
				return
			}
			res := x.finish(t, expInput(), tc.reason)
			if res.Trials != tc.trials || res.BestMetrics["speed"] != tc.best {
				t.Fatalf("result = %+v\n%s", res, strings.Join(x.trace, "\n"))
			}
		})
	}
}

// Failures of Gate 1 in sequence wake the orchestrator, and so does an explorer
// without units. Its top-up keeps that explorer in the experiment.
func TestExperimentAsksItsOrchestrator(t *testing.T) {
	x := newExpWorld(t)
	x.play = func(explorer string, nth int, _ string) *move {
		m := idea(explorer, nth)
		if explorer == "e1" {
			m.Files[experimenttest.BrokenFile] = fmt.Sprintf("%d\n", nth)
			if m.takes = time.Minute; nth > 2 {
				m.takes = time.Hour
			}
			return m
		}
		m.cost = 5 * featUnit
		m.Escalation = "the check unit is flaky"
		if nth == 1 {
			m.cost = 10 * featUnit // all of its envelope
			m.Files = map[string]string{experimenttest.SpeedFile: "80\n"}
		}
		return m
	}
	var prompts []string
	x.brain = func(_ int, prompt string) string {
		prompts = append(prompts, prompt)
		if strings.Contains(prompt, "e2 used its trial budget") {
			return `{"kind": "transfer_budget", "explorer": "e2", "amount_units": 5000000, "reason": "a good lead"}`
		}
		return ""
	}
	x.finish(t, expInput(), workflows.ExperimentPlateau)
	all := strings.Join(prompts, "\n")
	for _, want := range []string{`e1 failed Gate 1 2 times in sequence, the last time at "model"`, "e2 used its trial budget", "a shared assumption is wrong: the check unit is flaky"} {
		if !strings.Contains(all, want) {
			t.Errorf("no turn had %q", want)
		}
	}
	if x.started["TransferExplorerBudget"] == 0 || x.turns["e2"] < 2 {
		t.Errorf("transfers = %d, turns = %v", x.started["TransferExplorerBudget"], x.turns)
	}
}

func TestExperimentContinuesAsNewWithItsActors(t *testing.T) {
	x := newExpWorld(t)
	plans := 0
	x.brain = func(_ int, prompt string) string {
		if strings.Contains(prompt, "e1: not started") {
			plans++
		}
		return ""
	}
	x.play = func(explorer string, nth int, _ string) *move {
		if explorer == "e1" && nth == 1 {
			return gain("80")
		}
		return idea(explorer, nth)
	}
	x.onStart = func(name string, nth, _ int) {
		if name == "RunTrial" && nth == 2 {
			x.env.SetCurrentHistoryLength(1 << 20)
		}
	}
	err := x.start(expInput())
	var next *workflow.ContinueAsNewError
	if !errors.As(err, &next) {
		t.Fatalf("error = %v\n%s", err, strings.Join(x.trace, "\n"))
	}
	if x.started["RecordExperimentOutcome"]+x.started["ReclaimExperimentBudget"]+x.started["DeleteActor"] != 0 || len(x.parked()) == 0 || x.github.PRs != 0 {
		t.Fatalf("the first run ended the experiment: %s", x.lifecycle())
	}
	var in workflows.ExperimentInput
	if err := converter.GetDefaultDataConverter().FromPayloads(next.Input, &in); err != nil {
		t.Fatal(err)
	}
	if !in.Pareto || len(in.Archive) != 1 || in.Archive.Winner().SHA != in.BestSHA {
		t.Fatalf("the continuation lost the archive: %+v", in.Archive)
	}
	if !in.Planned {
		t.Fatal("the continuation lost the initial diagnosis")
	}
	if in.TurnSequence == 0 {
		t.Fatal("the continuation has no previous turns")
	}
	in.Planned = false // a run started before the initial diagnosis was introduced
	x.onStart = nil
	res := x.finish(t, in, workflows.ExperimentPlateau)
	if plans != 1 {
		t.Fatalf("got %d initial diagnoses, want one", plans)
	}
	if res.Trials != 5 || len(x.lab.Log(res.ExpID)) != 5 || x.started["AllocateExperimentBudget"] != 3 {
		t.Fatalf("result = %+v", res)
	}
}

func TestExperimentCancelReturnsItsUnits(t *testing.T) {
	x := newExpWorld(t)
	x.play = func(explorer string, nth int, _ string) *move {
		if explorer == "e1" && nth == 2 {
			x.at(time.Minute, x.env.CancelWorkflow)
		}
		if explorer == "e1" && nth == 1 {
			return gain("80")
		}
		return idea(explorer, nth)
	}
	defer x.check(t)
	if err := x.start(expInput()); !temporal.IsCanceledError(err) || x.github.PRs != 0 {
		t.Fatalf("error = %v, pull requests = %d", err, x.github.PRs)
	}
	x.clean(t)
	if out := x.outcome(t); out.Outcome != "stopped" || out.StopReason != "cancelled" {
		t.Fatalf("outcome = %+v", out)
	}
}

func TestExperimentStopsBeforeAnActorWithoutABaseline(t *testing.T) {
	for name, broken := range map[string]bool{"the baseline fails Gate 1": true, "the contract is for another issue": false} {
		t.Run(name, func(t *testing.T) {
			x := newExpWorld(t)
			if broken {
				x.lab.Push(map[string]string{experimenttest.BrokenFile: "x\n"})
			} else {
				x.lab.Push(map[string]string{experimenttest.ContractPath: strings.Replace(experimenttest.Contract, featKey, "HOME-7", 1)})
			}
			if err := x.start(expInput()); err == nil {
				t.Fatal("the experiment ran")
			}
			if out := x.outcome(t); broken && (out.Outcome != "baseline_failed" || out.DeltaPct != nil) {
				t.Fatalf("outcome = %+v", out)
			}
			if x.started["ReserveGrant"] != 0 || x.github.PRs != 0 {
				t.Fatalf("started = %v", x.started)
			}
			x.clean(t)
		})
	}
}

func TestExperimentStatusShowsTheQueue(t *testing.T) {
	x := newExpWorld(t)
	seen := false
	x.onStart = func(name string, nth, _ int) {
		if name == "RunTrial" && nth == 1 {
			x.at(5*time.Minute, func() {
				s := x.status()
				seen = s.Evaluating == 1 && s.Queued == 1 && len(s.Explorers) == 2 && s.BestMetrics["speed"] == 100
			})
		}
	}
	x.finish(t, expInput(), workflows.ExperimentPlateau)
	if !seen {
		t.Fatal("the status did not show one evaluation and one candidate that waits")
	}
}

// A second experiment on the same issue starts with earlier spent units still on
// the envelope path. Its first trial logs only its own spend, and its top-up cap
// counts only the units funded in the second run.
func TestExperimentSecondRunIgnoresPriorSpend(t *testing.T) {
	meter := featuretest.NewMeter(poolUnits)

	x1 := newExpWorld(t)
	x1.meter = meter
	x1.play = func(explorer string, nth int, _ string) *move {
		m := idea(explorer, nth)
		m.cost = 10 * featUnit
		return m
	}
	x1.finish(t, expInput(), workflows.ExperimentBudget)

	x2 := newExpWorld(t)
	x2.meter = meter
	x2.spent = x1.spent // pool already reflects run 1's spend
	x2.play = func(explorer string, nth int, _ string) *move {
		m := idea(explorer, nth)
		if explorer == "e1" && nth == 1 {
			m.cost = 10 * featUnit
			m.Files = map[string]string{experimenttest.SpeedFile: "80\n"}
			return m
		}
		if explorer == "e1" {
			m.cost = 2 * featUnit
		}
		return m
	}
	x2.brain = func(_ int, prompt string) string {
		if strings.Contains(prompt, "e1 used its trial budget") {
			return `{"kind": "transfer_budget", "explorer": "e1", "amount_units": 5000000, "reason": "run 2 top-up"}`
		}
		return ""
	}
	in2 := expInput()
	in2.RunID = "second-run-id-1234567890"
	in2.StartedAt = time.Date(2026, 12, 29, 16, 0, 0, 0, time.UTC)
	res2 := x2.finish(t, in2, workflows.ExperimentPlateau)

	log := x2.lab.Log(res2.ExpID)
	if len(log) == 0 || log[0].Explorer != "exp-HOME-100-e1" || log[0].Microdollars != 10*featUnit {
		t.Fatalf("first trial of run 2 = %+v, want %d microdollars", log, 10*featUnit)
	}
	if x2.started["TransferExplorerBudget"] == 0 || x2.turns["e1"] < 2 {
		t.Fatalf("run 2 top-up did not take effect: transfers = %d, turns = %v", x2.started["TransferExplorerBudget"], x2.turns)
	}
}

// If the loop halts while an explorer is inside GetExperimentBudgetBalance after
// InspectExplorerTurn, the explorer must not queue onto a stopped evaluator and
// hang the experiment.
func TestExperimentHaltDuringBalanceDoesNotHang(t *testing.T) {
	x := newExpWorld(t)
	x.play = func(explorer string, nth int, _ string) *move {
		if explorer == "e1" && nth == 1 {
			return gain("80")
		}
		m := idea(explorer, nth)
		if explorer == "e2" && nth == 1 {
			// Finish after e1's turn (10m) and evaluation (10m) so evaluator is idle
			// and exits immediately when the stop signal fires during balance.
			m.takes = 21 * time.Minute
		}
		return m
	}
	inspectedAfterTrial := false
	delayed := false
	baseAround := x.around
	x.around = func(ctx context.Context, info *activity.Info, body func(context.Context) (any, error)) (any, error) {
		out, err := baseAround(ctx, info, body)
		switch info.ActivityType.Name {
		case "InspectExplorerTurn":
			// Baseline is evals[0]; e1's kept trial is evals[1]. Wait until e1's
			// trial finished so evaluator is idle when e2 reaches balance.
			if len(x.evals) >= 2 && !x.evals[1].end.IsZero() {
				inspectedAfterTrial = true
			}
		case "GetExperimentBudgetBalance":
			if inspectedAfterTrial && !delayed && err == nil {
				delayed = true
				token := info.TaskToken
				// Stop the loop before this balance call returns so evaluator exits first.
				x.at(time.Minute, func() {
					x.env.SignalWorkflow(workflows.SignalExperimentStop, workflows.ExperimentStopSignal{RequestedBy: "joe", Reason: "halt race"})
				})
				x.after(5*time.Minute, func() {
					_ = x.env.CompleteActivity(token, out, nil)
				})
				return nil, activity.ErrResultPending
			}
		}
		return out, err
	}
	res := x.finish(t, expInput(), workflows.ExperimentStopped)
	if !delayed {
		t.Fatal("test did not hit the balance-during-halt window")
	}
	if res.BestMetrics["speed"] != 80 || x.github.PRs != 1 {
		t.Fatalf("result = %+v, PRs = %d", res, x.github.PRs)
	}
}

// A broker_replay contract pays for its evaluator from an account of its own, and
// ends when that account cannot pay for one more decision.
func TestExperimentReplaysWithALiveModel(t *testing.T) {
	perf := expInput()
	perf.BudgetPool, perf.ReplayEvaluatorTemplate = author.PerfPool, "replay-evaluator-v2"
	replay := expInput()
	replay.ReplayEvaluatorTemplate = "replay-evaluator-v2"
	better := func(explorer string, nth int, _ string) *move {
		if explorer == "e1" && nth == 1 {
			return gain("80")
		}
		return idea(explorer, nth)
	}
	for name, in := range map[string]workflows.ExperimentInput{"factory pool": replay, "perf pool": perf} {
		t.Run(name, func(t *testing.T) {
			x := newExpWorld(t, experimenttest.ReplayContract()...)
			if x.pool = in.BudgetPool; x.pool != "" {
				if _, err := x.meter.Allocate(t.Context(), &meshv1.AllocateRequest{RequestId: "fund", ParentPath: featuretest.Pool, ChildPath: x.pool, AmountUnits: poolUnits}); err != nil {
					t.Fatal(err)
				}
			}
			x.play = func(explorer string, nth int, prompt string) *move {
				if funded, _, _, _ := x.meter.Balance(x.path() + "/replay=eval"); funded != 6_000_000 {
					x.broken("the replay account has %d units", funded)
				}
				// The explorers share only the rest of the budget.
				if funded, _, _, _ := x.meter.Balance(x.path() + "/explorer=" + explorer); funded != 8_000_000 {
					x.broken("%s has %d units", explorer, funded)
				}
				return better(explorer, nth, prompt)
			}
			res := x.finish(t, in, workflows.ExperimentPlateau)
			if res.BestMetrics["speed"] != 80 || res.BestMetrics["false_blocks"] != 0 || x.replays == 0 {
				t.Fatalf("result = %+v, replays used %d units", res, x.replays)
			}
			for _, turn := range x.lab.Turns {
				if strings.Contains(turn, "-gate2.") || strings.Contains(turn, "-confirm.") {
					t.Errorf("the turn %s has more than one arm", turn)
				}
			}
		})
	}
	t.Run("the account is empty", func(t *testing.T) {
		x := newExpWorld(t, strings.Split(strings.Replace(strings.Join(experimenttest.ReplayContract(), "\x00"), "6000000", "1500", 1), "\x00")...)
		x.play = better
		res := x.finish(t, replay, workflows.ExperimentBudget)
		if x.replays > 1500 || res.Trials != 0 {
			t.Fatalf("result = %+v, replays used %d units", res, x.replays)
		}
	})
	t.Run("a missing holdout stops before funding", func(t *testing.T) {
		x := newExpWorld(t, experimenttest.HoldoutContract()...)
		if err := x.start(replay); err == nil || !strings.Contains(err.Error(), experiment.InvalidContract) ||
			!strings.Contains(err.Error(), "replay-holdout/sample-v1.tar") || x.started["AllocateExperimentBudget"] != 0 ||
			x.started["MeasureBaseline"] != 0 || len(x.lab.Turns) != 0 || len(x.turns) != 0 {
			t.Fatalf("open = %v, activities = %v, turns = %v", err, x.started, x.lab.Turns)
		}
	})
	t.Run("balance covers the maximum private split", func(t *testing.T) {
		// The lab charges 4 for Gate 1 and 800 for two baseline arms.
		// A trial needs (2 * 4 + 8) * 100, even with only two fixtures.
		for budget, want := range map[string]int{"2403": 0, "2404": 1} {
			edits := experimenttest.HoldoutContract()
			edits[len(edits)-1] = strings.Replace(edits[len(edits)-1], "6000000", budget, 1)
			x := newExpWorld(t, edits...)
			x.lab.Objects["replay-holdout/sample-v1.tar"] = experimenttest.HoldoutPackage(t, "opaque")
			res := x.finish(t, replay, workflows.ExperimentBudget)
			if res.Trials != want {
				t.Errorf("budget %s paid for %d trials, want %d", budget, res.Trials, want)
			}
		}
	})
	t.Run("the account has no answer", func(t *testing.T) {
		x := newExpWorld(t, experimenttest.ReplayContract()...)
		reads, told := 0, false
		x.play = func(explorer string, nth int, prompt string) *move {
			told = told || strings.Contains(prompt, "cannot read the replay account")
			x.meter.Read = func(path string) error {
				if !strings.HasSuffix(path, "/replay=eval") {
					return nil
				}
				reads++
				return temporal.NewNonRetryableApplicationError("no such reader", "Refused", nil)
			}
			return better(explorer, nth, prompt)
		}
		res := x.finish(t, replay, workflows.ExperimentEvaluatorFailed)
		if res.Trials != 0 || x.started["RunTrial"] != 0 || reads != 3 || !told {
			t.Fatalf("result = %+v, %d trials started, %d reads, the explorer knows: %t", res, x.started["RunTrial"], reads, told)
		}
	})
	t.Run("a private evaluator error stays out of the next request", func(t *testing.T) {
		x := newExpWorld(t, experimenttest.ReplayContract()...)
		const secret = "/var/lib/review-replay-oracle/private-answer"
		x.lab.Fault = func(turnID string) error {
			if !strings.Contains(turnID, "baseline") {
				return temporal.NewNonRetryableApplicationError(secret, experiment.EvaluatorTurnFailed, nil)
			}
			return nil
		}
		res := x.finish(t, replay, workflows.ExperimentEvaluatorFailed)
		told := false
		for name, data := range x.lab.Artifacts.Inputs {
			if strings.Contains(string(data), secret) {
				t.Errorf("%s contains the replay error", name)
			}
			told = told || strings.Contains(string(data), "the factory has no result for it.")
		}
		if !told || len(x.lab.Log(res.ExpID)) != 0 {
			t.Fatal("the explorer needs a failure note and no trial decision")
		}
	})
	t.Run("a stop during the read of the account", func(t *testing.T) {
		x := newExpWorld(t, experimenttest.ReplayContract()...)
		reading, delayed := false, false
		x.play = func(explorer string, nth int, prompt string) *move {
			x.meter.Read = func(path string) error {
				reading = strings.HasSuffix(path, "/replay=eval")
				return nil
			}
			return better(explorer, nth, prompt)
		}
		around := x.around
		x.around = func(ctx context.Context, info *activity.Info, body func(context.Context) (any, error)) (any, error) {
			out, err := around(ctx, info, body)
			if !reading || delayed || info.ActivityType.Name != "GetExperimentBudgetBalance" {
				return out, err
			}
			delayed = true
			token := info.TaskToken
			x.at(time.Minute, func() {
				x.env.SignalWorkflow(workflows.SignalExperimentStop, workflows.ExperimentStopSignal{RequestedBy: "joe", Reason: "stop"})
			})
			x.after(5*time.Minute, func() { _ = x.env.CompleteActivity(token, out, err) })
			return nil, activity.ErrResultPending
		}
		res := x.finish(t, replay, workflows.ExperimentStopped)
		if !delayed || res.Trials != 0 || x.started["RunTrial"] != 0 {
			t.Fatalf("result = %+v, %d trials started, delayed: %t", res, x.started["RunTrial"], delayed)
		}
	})
	t.Run("no replay template", func(t *testing.T) {
		x := newExpWorld(t, experimenttest.ReplayContract()...)
		if err := x.start(expInput()); err == nil || !strings.Contains(err.Error(), "replay_evaluator_template") || x.started["MeasureBaseline"] != 0 {
			t.Fatalf("error = %v", err)
		}
		x.clean(t)
	})
}

// An experiment of the perf orchestrator takes and returns the units of the perf
// pool, and reports its end after the cleanup.
func TestExperimentOfThePerfOrchestrator(t *testing.T) {
	perf := func(t *testing.T) (*expWorld, workflows.ExperimentInput) {
		x := newExpWorld(t)
		x.pool = author.PerfPool
		if _, err := x.meter.Allocate(t.Context(), &meshv1.AllocateRequest{RequestId: "fund", ParentPath: featuretest.Pool, ChildPath: x.pool, AmountUnits: poolUnits}); err != nil {
			t.Fatal(err)
		}
		in := expInput()
		in.BudgetPool, in.PerfWorkflowID = x.pool, perfWorkflowID
		return x, in
	}
	t.Run("plateau", func(t *testing.T) {
		x, in := perf(t)
		x.play = func(explorer string, nth int, _ string) *move {
			if explorer == "e1" && nth == 1 {
				return gain("80")
			}
			return idea(explorer, nth)
		}
		res := x.finish(t, in, workflows.ExperimentPlateau)
		want := workflows.PerfExperimentCompletedSignal{
			IssueKey: featKey, ContractPath: experimenttest.ContractPath, BaselineSHA: res.BaselineSHA, BestSHA: res.BestSHA,
			Outcome: workflows.ExperimentPlateau, Trials: res.Trials, PRNumber: res.PRNumber,
		}
		if len(x.ended) != 1 || x.ended[0] != want || want.PRNumber == 0 {
			t.Fatalf("signals = %+v, want %+v", x.ended, want)
		}
		if s := x.status(); s.Ended == nil || *s.Ended != want {
			t.Fatalf("the closed run says %+v", s.Ended)
		}
	})
	t.Run("failed", func(t *testing.T) {
		x, in := perf(t)
		x.lab.Push(map[string]string{experimenttest.BrokenFile: "x\n"})
		if err := x.start(in); err == nil {
			t.Fatal("the experiment ran")
		}
		if len(x.ended) != 1 || x.ended[0].Outcome != workflows.ExperimentFailed || !strings.Contains(x.ended[0].Detail, `fails the check "model"`) {
			t.Fatalf("signals = %+v", x.ended)
		}
		x.clean(t)
	})
	t.Run("stale evaluator", func(t *testing.T) {
		x, in := perf(t)
		x.lab.GateExit = 70
		if err := x.start(in); err == nil {
			t.Fatal("the experiment ran")
		}
		if len(x.ended) != 1 || x.ended[0].Outcome != workflows.ExperimentEvaluatorStale || len(x.ended[0].Detail) > 200 ||
			!strings.HasPrefix(x.ended[0].Detail, `evaluator template "evaluator-v2" does not match baseline`) || x.started["MeasureBaseline"] != 1 {
			t.Fatalf("signals = %+v", x.ended)
		}
		if s := x.status(); s.Ended == nil || *s.Ended != x.ended[0] {
			t.Fatalf("the closed run says %+v", s.Ended)
		}
		x.clean(t)
	})
}

// The first trial trades recall for speed. A later turn restores recall on
// that exact parent while a different commit holds the publication lead.
func TestExperimentParetoParentAndWinner(t *testing.T) {
	x := newExpWorld(t, "max_parallel_explorers: 2", "max_parallel_explorers: 1", "max_trials: 8", "max_trials: 4",
		"cat projects/a/src/speed", "speed-and-recall",
		"target_value: 10", "guard_metrics: [{metric: recall, direction: max, max_regression_pct: 0}]")
	x.lab.Push(map[string]string{experimenttest.RecallFile: "100\n"})
	var parent string
	x.brain = func(nth int, prompt string) string {
		if nth != 1 {
			return ""
		}
		_, tail, found := strings.Cut(prompt, "Parent `")
		parent, _, _ = strings.Cut(tail, "`")
		if !found || len(parent) != 40 || !strings.Contains(prompt, "`recall`: 80") {
			x.broken("coordinator lacks the measured parent: %s", prompt)
		}
		return fmt.Sprintf(`{"kind":"assign_hypothesis","explorer":"e1","reason":"restore recall","parent_sha":%q}`, parent)
	}
	x.play = func(explorer string, nth int, prompt string) *move {
		switch nth {
		case 1:
			m := gain("60")
			m.Files[experimenttest.RecallFile] = "80\n"
			return m
		case 2:
			return gain("80")
		case 3:
			if parent == "" || !strings.Contains(prompt, "assigned commit `"+parent+"`") || !strings.Contains(prompt, "> restore recall") || !strings.Contains(prompt, "`speed`: 60") {
				x.broken("explorer missed its parent: %s", prompt)
			}
			m := idea(explorer, nth)
			m.Files[experimenttest.RecallFile] = "100\n"
			return m
		default:
			m := gain("20")
			m.Files[experimenttest.RecallFile] = "70\n"
			return m
		}
	}
	res := x.finish(t, expInput(), workflows.ExperimentMaxTrials)
	log := x.lab.Log(res.ExpID)
	if len(log) != 4 || log[0].CandidateSHA != parent || log[0].Decision != experiment.DecisionGuardRegression ||
		log[1].Decision != experiment.DecisionKept || log[2].Decision != experiment.DecisionKept || log[3].Decision != experiment.DecisionGuardRegression {
		t.Fatalf("unexpected decisions: %+v", log)
	}
	a := x.status().Archive
	if len(a) != 2 || a[0].SHA != log[3].CandidateSHA || a.Winner().SHA != log[2].CandidateSHA ||
		res.BestSHA != a.Winner().SHA || x.github.Speed != "60" || x.github.Pushes[0].HeadSHA != res.BestSHA {
		t.Fatalf("archive = %+v, result = %+v, pushed speed = %s", a, res, x.github.Speed)
	}
}

func TestExperimentRejectsNonArchiveParent(t *testing.T) {
	x := newExpWorld(t, "max_trials: 8", "max_trials: 2", "plateau_limit: 4", "plateau_limit: 2")
	x.brain = func(int, string) string {
		return fmt.Sprintf(`{"kind":"assign_hypothesis","explorer":"e1","reason":"unverified parent","parent_sha":%q},
			{"kind":"assign_hypothesis","explorer":"e2","reason":"valid assignment"}`, strings.Repeat("f", 40))
	}
	x.play = func(explorer string, nth int, prompt string) *move {
		if strings.Contains(prompt, "unverified parent") || (explorer == "e2" && !strings.Contains(prompt, "> valid assignment")) {
			x.broken("bad assignment for %s: %s", explorer, prompt)
		}
		return idea(explorer, nth)
	}
	res := x.finish(t, expInput(), workflows.ExperimentPlateau)
	if res.Trials != 2 || res.BestSHA != res.BaselineSHA {
		t.Fatalf("result = %+v", res)
	}
}

func TestExperimentArchiveFitsTemporalPayloads(t *testing.T) {
	in := expInput()
	in.Pareto = true
	in.BaselineSHA, in.BestSHA = strings.Repeat("a", 40), strings.Repeat("b", 40)
	metrics := map[string]float64{}
	var scores []float64
	for i := range 17 { // primary and all 16 guards, at the metric name limit
		metrics[fmt.Sprintf("m%063d", i)] = 1.2345678901234567e100
		scores = append(scores, -1.2345678901234567e100)
	}
	in.BaselineMetrics, in.BestMetrics = metrics, metrics
	for i := range experiment.ArchiveSize {
		in.Archive = append(in.Archive, experiment.ArchiveEntry{SHA: fmt.Sprintf("%040x", i+1), Scores: scores, Kept: i == 0})
	}
	for i := range 8 {
		in.Explorers = append(in.Explorers, workflows.ExplorerState{
			ID: fmt.Sprintf("e%d", i+1), Status: "running", ParentSHA: in.Archive[i%4].SHA,
			Assignment: strings.Repeat("x", 500), Resident: &workflows.ResidentActor{TurnID: strings.Repeat("t", 80), ActorName: strings.Repeat("a", 63), ActorUID: strings.Repeat("u", 36)},
		})
	}
	for _, value := range []any{in, experiment.RunTrialInput{Archive: in.Archive, BestMetrics: metrics, BaselineMetrics: metrics}} {
		if err := payloadguard.ValidateValues(nil, value); err != nil {
			t.Fatalf("%T: %v", value, err)
		}
	}
}
