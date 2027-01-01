// invariant: HOME-2822-1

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
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author/featuretest"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment/experimenttest"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/payloadguard"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/pressure"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

const (
	perfWorkflowID = "perf-orchestrator/homelab/HOME"
	startPerf      = `{"kind": "start_experiment", "contract_path": "projects/a/experiment.yaml", "reason": "r"}`
	idlePerf       = `{"kind": "idle", "reason": "r"}`
)

// perfWorld is what PerfOrchestratorWorkflow meets outside a run. The real
// author-apply activities run in it, on a repository with one contract for
// HOME-100. The perf pool has $40, and the contract needs $30.
type perfWorld struct {
	*portfolioWorld
	lab      *experimenttest.Lab
	open     map[string]author.ExperimentStart
	runs     []author.ExperimentStart
	asks     []workflows.BudgetEscalationSignal
	treasury author.TreasuryClient

	delivery    []author.PortfolioRun
	deliveryErr error

	evaluator string // of the next start, or the default
	agent     string // the template of the next actor, or the default
	end       *author.ExperimentEnd
	updates   int
}

type perfRunner struct {
	worldRunner
	p *perfWorld
}

func (r *perfRunner) AwaitTurnCommit(ctx context.Context, in activities.AwaitTurnCommitInput) (activities.AwaitTurnCommitResult, error) {
	res, err := r.worldRunner.AwaitTurnCommit(ctx, in)
	if err != nil {
		return res, err
	}
	p := r.p
	p.turns++
	prompt := string(p.artifacts.Inputs[in.TurnID+"/"+activities.RequestDir(in.Request)+"prompt.md"])
	text := fmt.Sprintf(`{"schema": %q, "summary": "s", "intents": [%s]}`, author.PerfIntentsSchema, p.brain(p.turns, prompt))
	if res.Resident {
		res.ManifestSHA256 = p.artifacts.CommitWake(in.Request, in.TurnID, author.PerfOrchestratorRole, text)
	} else {
		res.ManifestSHA256 = p.artifacts.Commit(in.TurnID, author.PerfOrchestratorRole, text)
	}
	return res, nil
}

func newPerfWorld(t *testing.T) *perfWorld {
	p := &perfWorld{portfolioWorld: newPortfolioWorld(t), lab: experimenttest.New(t), open: map[string]author.ExperimentStart{}}
	p.fund(40 * featUnit)
	p.begin = func(in activities.ReserveGrantInput) {
		p.artifacts.Flows[in.TurnID], p.artifacts.Zones[in.TurnID] = in.WorkflowID, in.Role
		if in.Role != author.PerfOrchestratorRole || in.WorkflowID != perfWorkflowID || in.Atespace != "factory-r-homelab-orchestrator" ||
			in.ActorTemplate != cmp.Or(p.agent, "orchestrator-v2-r5") || in.Pool != "orchestrator-v2" || !in.Assignment.Interactive || !strings.HasPrefix(in.TurnID, "perf-HOME-") {
			p.broken("the grant is %+v", in)
		}
	}
	p.runner = &perfRunner{worldRunner{p.world}, p}
	return p
}

func (p *perfWorld) fund(units uint64) {
	if _, err := p.meter.Allocate(context.Background(), &meshv1.AllocateRequest{
		RequestId: fmt.Sprint("fund-", units), ParentPath: featuretest.Pool, ChildPath: author.PerfPool, AmountUnits: units,
	}); err != nil {
		p.t.Error(err)
	}
}

func (p *perfWorld) StartExperiment(_ context.Context, in author.ExperimentStart) (*author.ExperimentRun, error) {
	if len(p.open) != 0 {
		p.broken("%s starts next to %v", in.IssueKey, p.open)
	}
	if in.BudgetPool != author.PerfPool || in.PerfWorkflowID != perfWorkflowID || in.EvaluatorTemplate != cmp.Or(p.evaluator, "evaluator-v2-r7") || in.BaselineSHA != p.lab.Baseline() {
		p.broken("the start is %+v", in)
	}
	p.open[in.IssueKey] = in
	p.runs = append(p.runs, in)
	return p.LatestExperiment(context.Background(), in.Binding)
}

func (p *perfWorld) StopExperiment(_ context.Context, _, key, _, _ string) error {
	p.stopped = append(p.stopped, key)
	p.after(time.Minute, func() { p.ends(workflows.ExperimentStopped) })
	return nil
}

func (p *perfWorld) LatestExperiment(context.Context, string) (*author.ExperimentRun, error) {
	if len(p.runs) == 0 {
		return nil, nil
	}
	in := p.runs[len(p.runs)-1]
	_, open := p.open[in.IssueKey]
	return &author.ExperimentRun{
		Open: open, RunKey: in.RunKey, IssueKey: in.IssueKey, IssueID: in.IssueID, ContractPath: in.ContractPath, BaselineSHA: in.BaselineSHA,
	}, nil
}

func (p *perfWorld) ExperimentEnd(context.Context, string, string) (*author.ExperimentEnd, error) {
	return p.end, nil
}

func (p *perfWorld) OpenRuns(_ context.Context, id string) ([]author.PortfolioRun, error) {
	if id != factoryID {
		p.broken("the factory orchestrator is %q", id)
	}
	return slices.Clone(p.delivery), p.deliveryErr
}

func (p *perfWorld) RunningExperiments(context.Context) (int64, error) {
	return int64(len(p.open)), nil
}

// ends is the end of the open experiment.
func (p *perfWorld) ends(outcome string) { p.endsWith(outcome, "") }

func (p *perfWorld) endsWith(outcome, detail string) {
	for key, in := range p.open {
		delete(p.open, key)
		p.env.SignalWorkflow(workflows.SignalPerfExperimentCompleted, workflows.PerfExperimentCompletedSignal{
			IssueKey: key, ContractPath: in.ContractPath, BaselineSHA: in.BaselineSHA, Outcome: outcome, Detail: detail, Trials: 3,
		})
	}
}

func (p *perfWorld) start(in workflows.PerfOrchestratorInput) error {
	in.Binding, in.Project, in.AllowedOperators, in.FactoryWorkflowID = "homelab", "HOME", []string{"jomcgi"}, factoryID
	env := p.newEnv(func(string, int) {})
	env.RegisterWorkflow(workflows.PerfOrchestratorWorkflow)
	env.SetStartWorkflowOptions(client.StartWorkflowOptions{ID: perfWorkflowID})
	env.RegisterActivity(&author.AuthorApplyActivities{
		Pressure: p.pressure,
		Treasury: p.treasury, Meter: p.meter, Artifacts: p.artifacts, WorkItems: p, Features: p, Quota: p, Peers: p, Experiments: p, Runs: p, BaseRepoDir: p.lab.Dir,
		Now: func() time.Time { return p.env.Now() },
		Contracts: func(raw []byte) (author.PerfContract, error) {
			c, err := experiment.ParseContract(raw)
			if err != nil {
				return author.PerfContract{}, err
			}
			return author.PerfContract{IssueKey: c.IssueKey, TargetArea: c.TargetArea, BudgetUnits: uint64(c.Execution.BudgetMicrodollars), BrokerReplay: c.Evaluator.IsBrokerReplay()}, nil
		},
		Tracker: &author.ItsaplanClient{BaseURL: p.tracker.URL, APIKey: "key"},
	})
	env.SetCurrentHistoryLength(p.history)
	env.OnSignalExternalWorkflow(mock.Anything, factoryID, "", workflows.SignalFactoryBudgetEscalation, mock.Anything).Return(
		func(_, _, _, _ string, arg any) error {
			p.asks = append(p.asks, arg.(workflows.BudgetEscalationSignal))
			return nil
		}).Maybe()
	return p.world.runs(workflows.PerfOrchestratorWorkflow, in)
}

func (p *perfWorld) stop() {
	p.env.SignalWorkflow(workflows.SignalPerfStop, workflows.PerfStopSignal{RequestedBy: "jomcgi", Reason: "end"})
}

// play runs the singleton until the stop signal at the time end.
func (p *perfWorld) play(t *testing.T, end time.Duration, setup func()) {
	t.Helper()
	p.playFrom(t, workflows.PerfOrchestratorInput{}, end, setup)
}

func (p *perfWorld) playFrom(t *testing.T, in workflows.PerfOrchestratorInput, end time.Duration, setup func()) {
	t.Helper()
	defer p.check(t)
	first := true
	p.onStart = func(string, int, int) {
		if !first {
			return
		}
		first = false
		p.at(end, p.stop)
		if setup != nil {
			setup()
		}
	}
	if err := p.start(in); err != nil {
		t.Fatalf("the singleton failed: %v\n%s", err, strings.Join(p.trace, "\n"))
	}
	var res workflows.PerfOrchestratorResult
	if err := p.env.GetWorkflowResult(&res); err != nil || res.Reason != "end" {
		t.Fatalf("result = %+v, %v", res, err)
	}
	if len(p.actors) != 0 {
		t.Errorf("actors = %v", p.actors)
	}
}

func (p *perfWorld) status() workflows.PerfOrchestratorStatus {
	var out workflows.PerfOrchestratorStatus
	value, err := p.env.QueryWorkflow(workflows.QueryPerfStatus)
	if err == nil {
		err = value.Get(&out)
	}
	if err != nil {
		p.broken("status: %v", err)
	}
	return out
}

func (p *perfWorld) steer(id string, in workflows.HumanSteerUpdate) *updateAnswer {
	u := &updateAnswer{}
	p.env.UpdateWorkflow(workflows.UpdatePerfSteer, id, u, in)
	return u
}

// A plateau saturates the contract, so no turn starts it again until the target
// area changes.
func TestPerfRunsAContractUntilItsPlateau(t *testing.T) {
	p := newPerfWorld(t)
	p.brain = func(int, string) string { return startPerf }
	p.play(t, 100*time.Hour, func() {
		p.at(30*time.Minute, func() {
			s := p.status()
			if s.Active == nil || s.Active.IssueKey != featKey || s.Active.Tree == "" || p.turns != 1 {
				p.broken("status = %+v", s)
			}
		})
		p.at(5*time.Hour, func() { p.ends(workflows.ExperimentPlateau) })
		p.at(60*time.Hour, func() {
			s := p.status()
			if s.Active != nil || len(s.Targets) != 1 || s.Targets[0].Plateaus != 1 || s.Metrics.Saturated != 1 || p.turns != 1 || len(p.runs) != 1 {
				p.broken("after the plateau: %+v, %d turns", s, p.turns)
			}
			p.lab.Push(map[string]string{experimenttest.SpeedFile: "90\n"})
		})
		p.at(70*time.Hour, func() { p.ends(workflows.ExperimentPlateau) })
		p.at(80*time.Hour, func() {
			if s := p.status(); len(s.Targets) != 1 || s.Targets[0].Plateaus != 2 || s.Targets[0].CooldownUntil.Sub(p.env.Now()) < 30*time.Hour {
				p.broken("after the second plateau: %+v", s.Targets)
			}
		})
	})
	if len(p.runs) != 2 || p.turns != 2 || p.runs[0].RunKey == p.runs[1].RunKey || p.runs[0].BaselineSHA == p.runs[1].BaselineSHA {
		t.Fatalf("%d turns, runs = %+v", p.turns, p.runs)
	}
}

// The model decides once for the same contracts, not at each heartbeat.
func TestPerfIdleLastsUntilAChange(t *testing.T) {
	p := newPerfWorld(t)
	p.brain = func(int, string) string { return idlePerf }
	p.play(t, 26*time.Hour, func() {
		p.at(10*time.Hour, func() {
			if s := p.status(); p.turns != 1 || s.Wakes < 9 {
				p.broken("%d turns in %d wakes", p.turns, s.Wakes)
			}
			p.lab.Push(map[string]string{experimenttest.SpeedFile: "90\n"})
		})
	})
	if p.turns != 2 || len(p.runs) != 0 {
		t.Fatalf("%d turns, runs = %+v", p.turns, p.runs)
	}
}

func TestPerfStartsNoTurnWithoutAContract(t *testing.T) {
	p := newPerfWorld(t)
	p.quota = 95
	p.play(t, 5*time.Hour, nil)
	if p.turns != 0 || len(p.runs) != 0 || p.started["ReserveGrant"] != 0 {
		t.Fatalf("%d turns, runs = %+v", p.turns, p.runs)
	}
}

// A contract that is short of units leads to an ask, and the units start it.
func TestPerfAsksTheFactoryForUnits(t *testing.T) {
	p := newPerfWorld(t)
	p.older = "perf-orchestrator-treasury-v1"
	p.meter.Spend(author.PerfPool, 20*featUnit)
	p.brain = func(turn int, prompt string) string {
		if turn > 1 {
			return startPerf
		}
		if !strings.Contains(prompt, "`projects/a/experiment.yaml`: short") {
			p.broken("the prompt does not show the lack of units:\n%s", prompt)
		}
		return startPerf + `,{"kind": "request_budget", "amount_units": 10000000, "reason": "a faster loop"}`
	}
	p.play(t, 5*time.Hour, func() {
		p.at(30*time.Minute, func() {
			if s := p.status(); s.Active != nil || !strings.HasPrefix(s.LastDecision, "1 of 2 intents applied") {
				p.broken("status = %+v", s)
			}
			p.fund(10 * featUnit)
		})
	})
	if len(p.asks) != 1 || p.asks[0].Kind != workflows.EscalatePerfPool || p.asks[0].AmountUnits != 10*featUnit || p.asks[0].WorkflowID != perfWorkflowID || p.asks[0].FeatureKey != author.PerfPoolKey {
		t.Fatalf("asks = %+v", p.asks)
	}
	if len(p.runs) != 1 {
		t.Fatalf("runs = %+v", p.runs)
	}
}

// A steer reaches the open experiment, and a second start does not.
func TestPerfSteerStopsAndRunsAgain(t *testing.T) {
	p := newPerfWorld(t)
	p.brain = func(turn int, prompt string) string {
		switch turn {
		case 1:
			return startPerf
		case 2:
			if !strings.Contains(prompt, "Stop it.") {
				p.broken("the turn does not know the operator")
			}
			return startPerf + `,{"kind": "stop_experiment", "issue_key": "HOME-100", "reason": "useless"}`
		}
		return startPerf
	}
	say := func(key, text string) {
		p.steer(key, workflows.HumanSteerUpdate{Operator: "jomcgi", IdempotencyKey: key, Instructions: text})
	}
	var denied *updateAnswer
	p.play(t, 60*time.Hour, func() {
		p.at(20*time.Minute, func() {
			denied = p.steer("x", workflows.HumanSteerUpdate{Operator: "mallory", IdempotencyKey: "x", Instructions: "Stop it."})
			say("one", "Stop it.")
		})
		p.at(50*time.Hour, func() { // the cooldown is over, and only a person starts it again
			if s := p.status(); s.Active != nil || len(p.runs) != 1 || len(s.Targets) != 1 || s.Targets[0].Outcome != workflows.ExperimentStopped {
				p.broken("after the stop: %+v", s)
			}
			say("two", "Run HOME-100 again.")
		})
	})
	if denied.refused == nil {
		t.Error("a stranger steered the perf orchestrator")
	}
	if !slices.Equal(p.stopped, []string{featKey}) || len(p.runs) != 2 || p.turns != 3 {
		t.Fatalf("stopped = %v, %d turns, runs = %+v", p.stopped, p.turns, p.runs)
	}
}

// The heartbeat finds the end of an experiment whose signal got lost, and it does
// not take the signal of another experiment.
func TestPerfFindsALostEnd(t *testing.T) {
	p := newPerfWorld(t)
	p.brain = func(int, string) string { return startPerf }
	p.play(t, 10*time.Hour, func() {
		p.at(20*time.Minute, func() {
			p.env.SignalWorkflow(workflows.SignalPerfExperimentCompleted, workflows.PerfExperimentCompletedSignal{IssueKey: "HOME-7", Outcome: workflows.ExperimentPlateau})
		})
		p.at(30*time.Minute, func() {
			if s := p.status(); s.Active == nil || len(s.Targets) != 0 {
				p.broken("the end of another experiment counts: %+v", s)
			}
			clear(p.open)
		})
		p.at(5*time.Hour, func() {
			if s := p.status(); s.Active != nil || len(s.Targets) != 1 || s.Targets[0].Outcome != workflows.ExperimentUnknown {
				p.broken("status = %+v", s)
			}
		})
	})
	if len(p.runs) != 1 {
		t.Fatalf("no cooldown: %+v", p.runs)
	}
}

func TestPerfLivesThroughABadTurn(t *testing.T) {
	p := newPerfWorld(t)
	p.brain = func(turn int, prompt string) string {
		if turn == 1 {
			return `{"kind": "start_feature", "reason": "r"}`
		}
		if !strings.Contains(prompt, "The factory did not take your last result") {
			p.broken("the next turn does not know the refusal")
		}
		return startPerf
	}
	p.play(t, 3*time.Hour, nil)
	if len(p.runs) != 1 || p.turns != 2 {
		t.Fatalf("%d turns, runs = %+v", p.turns, p.runs)
	}
}

// perfTargets are runs that ended. Each has a long path, and none has a contract in
// the repository.
func perfTargets(n, long int, outcome string, until time.Time) []author.PerfTarget {
	var out []author.PerfTarget
	for i := range n {
		out = append(out, author.PerfTarget{
			IssueKey: fmt.Sprintf("HOME-%d", 200+i), ContractPath: fmt.Sprintf("p%02d/%s/experiment.yaml", i, strings.Repeat("a", long)), TargetArea: strings.Repeat("b", long),
			BaselineSHA: strings.Repeat("c", 40), Tree: strings.Repeat("d", 40), Outcome: outcome, Plateaus: 2, CooldownUntil: until,
		})
	}
	return out
}

// contracts puts a contract of the issue of each target on main.
func (p *perfWorld) contracts(targets []author.PerfTarget) {
	files := map[string]string{}
	for _, target := range targets {
		files[target.ContractPath] = strings.Replace(experimenttest.Contract, featKey, target.IssueKey, 1)
	}
	p.lab.Push(files)
}

// continued runs the singleton until ContinueAsNew.
func (p *perfWorld) continued(t *testing.T, in workflows.PerfOrchestratorInput) (out workflows.PerfOrchestratorInput, size int) {
	t.Helper()
	p.history, in.MaxHistoryEvents = 40, 40
	err := p.start(in)
	var next *workflow.ContinueAsNewError
	if !errors.As(err, &next) {
		t.Fatalf("error = %v, want ContinueAsNew", err)
	}
	if err := json.Unmarshal(next.Input.Payloads[0].Data, &out); err != nil {
		t.Fatal(err)
	}
	p.check(t)
	return out, len(next.Input.Payloads[0].Data)
}

// A state that is too large loses the targets without a contract and then its
// notes, but no target that has a contract.
func TestPerfContinuesAsNewWithItsState(t *testing.T) {
	p := newPerfWorld(t)
	in := workflows.PerfOrchestratorInput{
		Notes: strings.Repeat("n", 1000), LastSteerKey: "k", Revision: 3, Targets: perfTargets(24, 150, workflows.ExperimentStopped, p.clock),
		Active: &author.PerfRun{IssueKey: featKey, ContractPath: experimenttest.ContractPath, BaselineSHA: strings.Repeat("a", 40)},
	}
	for i := 12; i < 24; i++ {
		in.Targets[i].Gone = true
	}
	out, size := p.continued(t, in)
	if size > 12<<10 || out.RunID == "" || out.NextWake.IsZero() || out.Revision != 3 || out.LastSteerKey != "k" || out.Notes != in.Notes || *out.Active != *in.Active ||
		len(out.Targets) < 13 || len(out.Targets) == 24 || !slices.Equal(out.Targets[:12], in.Targets[:12]) {
		t.Fatalf("%d bytes, state = %+v", size, out)
	}

	// All of them have a contract, so only the notes go. They are over the limit of
	// the state, but one payload holds them.
	p = newPerfWorld(t)
	in.Targets = perfTargets(24, 150, workflows.ExperimentStopped, p.clock)
	out, size = p.continued(t, in)
	if size <= 12<<10 || size > payloadguard.MaxPayloadBytes || out.Notes != "" || !slices.Equal(out.Targets, in.Targets) {
		t.Fatalf("%d bytes, %d targets, notes = %q", size, len(out.Targets), out.Notes)
	}
}

// Without room for one more target nothing starts, and no target of a contract gets
// lost. The first snapshot finds the targets whose contract is gone.
func TestPerfStartsNothingWithoutRoomInItsState(t *testing.T) {
	for name, gone := range map[string]int{"each target has a contract": 0, "some contracts are gone": 8} {
		t.Run(name, func(t *testing.T) {
			p := newPerfWorld(t)
			targets := perfTargets(22, 160, workflows.ExperimentStopped, p.clock)
			p.contracts(targets[gone:])
			p.brain = func(int, string) string { return startPerf }
			var s workflows.PerfOrchestratorStatus
			p.onStart = func(activity string, nth, _ int) {
				if activity == "InspectPerf" && nth == 1 {
					p.at(30*time.Minute, func() { s = p.status(); p.stop() })
				}
			}
			if err := p.start(workflows.PerfOrchestratorInput{Targets: targets}); err != nil {
				t.Fatal(err)
			}
			p.check(t)
			for i, target := range targets[gone:] {
				if !slices.Contains(s.Targets, target) {
					t.Errorf("the stop of %d is lost", i+gone)
				}
			}
			if full := gone == 0; full != strings.Contains(s.LastDecision, "no room for one more run") || full == (len(p.runs) == 1) {
				t.Fatalf("%d runs, decision = %q", len(p.runs), s.LastDecision)
			}
		})
	}
}

// A stop that arrives while author-apply reads or applies the intents stops each
// intent after it.
func TestPerfStopBeforeAnIntent(t *testing.T) {
	for _, activity := range []string{"ReadPerfIntents", "StopPerfExperiment"} {
		t.Run(activity, func(t *testing.T) {
			p := newPerfWorld(t)
			p.brain = func(int, string) string {
				if activity == "ReadPerfIntents" {
					return startPerf
				}
				return `{"kind": "stop_experiment", "issue_key": "HOME-100", "reason": "r"},{"kind": "request_budget", "amount_units": 5, "reason": "r"}`
			}
			in := workflows.PerfOrchestratorInput{Notes: "n"}
			if activity == "StopPerfExperiment" {
				run := author.ExperimentStart{RunKey: "r", IssueKey: featKey, IssueID: featID, ContractPath: experimenttest.ContractPath}
				p.runs, p.open[featKey] = append(p.runs, run), run
				in.Active, in.Steered = &author.PerfRun{IssueKey: featKey, IssueID: featID, ContractPath: experimenttest.ContractPath}, true
			}
			before := len(p.runs)
			p.onStart = func(name string, _, _ int) {
				if name == activity {
					p.stop()
				}
			}
			if err := p.start(in); err != nil {
				t.Fatal(err)
			}
			p.check(t)
			if p.started[activity] != 1 || p.started["StartPerfExperiment"] != 0 || len(p.runs) != before || len(p.asks) != 0 {
				t.Fatalf("activities = %v, runs = %+v, asks = %+v", p.started, p.runs, p.asks)
			}
		})
	}
}

// Without the list of the open runs nothing starts on that wake, and the status
// says why. The next wake with a list starts the experiment.
func TestPerfStartsNothingBlind(t *testing.T) {
	p := newPerfWorld(t)
	p.deliveryErr = errors.New("no visibility")
	p.brain = func(int, string) string { return startPerf }
	p.play(t, 3*time.Hour, func() {
		p.at(90*time.Minute, func() {
			if s := p.status(); len(p.runs) != 0 || p.turns != 0 || !strings.Contains(s.LastDecision, "no visibility") {
				p.broken("%d turns, status = %+v", p.turns, s)
			}
			p.deliveryErr = nil
		})
	})
	if len(p.runs) != 1 {
		t.Fatalf("runs = %+v", p.runs)
	}
}

// The actor stays parked between two turns, and the stop deletes it.
func TestPerfKeepsItsActor(t *testing.T) {
	p := newPerfWorld(t)
	p.brain = func(int, string) string { return idlePerf }
	p.play(t, 3*time.Hour, func() {
		p.at(90*time.Minute, func() {
			if len(p.parked()) != 1 {
				p.broken("parked = %v", p.parked())
			}
			p.steer("one", workflows.HumanSteerUpdate{Operator: "jomcgi", IdempotencyKey: "one", Instructions: "Look again."})
		})
	})
	if got := p.lifecycle(); got != oneActor || p.turns != 2 || len(p.requests) != 2 {
		t.Fatalf("%s, %d turns, requests = %v", got, p.turns, p.requests)
	}
}

// configure gives each call its own update ID, so only the workflow can find a
// repeated key.
func (p *perfWorld) configure(in workflows.PerfConfigUpdate) *updateAnswer {
	u := &updateAnswer{}
	in.Operator = cmp.Or(in.Operator, "jomcgi")
	p.updates++
	p.env.UpdateWorkflow(workflows.UpdatePerfConfig, fmt.Sprint("config-", p.updates), u, in)
	return u
}

// A rollout lifts the stale hold before the next heartbeat.
func TestPerfAdvancesTheEvaluatorOnInspection(t *testing.T) {
	p := newPerfWorld(t)
	p.brain = func(int, string) string { return startPerf }
	in := workflows.PerfOrchestratorInput{
		RunID: "previous", EvaluatorTemplate: "evaluator-v2-r6", ReplayEvaluatorTemplate: "replay",
		Targets: []author.PerfTarget{{
			IssueKey: featKey, ContractPath: experimenttest.ContractPath,
			Outcome: workflows.ExperimentEvaluatorStale, EvaluatorTemplate: "evaluator-v2-r6",
		}},
	}
	p.playFrom(t, in, 30*time.Minute, nil)
	s := p.status()
	if len(p.runs) != 1 || p.runs[0].EvaluatorTemplate != "evaluator-v2-r7" || s.EvaluatorTemplate != "evaluator-v2-r7" ||
		s.EvaluatorTemplatePinned || s.Revision != 0 || s.ReplayEvaluatorTemplate != "replay" || len(s.Targets) != 1 || s.Targets[0].EvaluatorTemplate != "evaluator-v2-r6" {
		t.Fatalf("runs = %+v, status = %+v", p.runs, s)
	}
}

// Old inspections have no default. A rollout in the same workflow execution
// changes the next start, even if an older worker answers the next inspection.
func TestPerfFollowsRolloutsWhileAnExperimentRuns(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterActivity(&author.AuthorApplyActivities{})
	const old = "evaluator-v2-r6"
	for _, step := range []struct{ current, deployed string }{
		{old, ""}, {old, "evaluator-v2-r10"}, {"evaluator-v2-r10", "evaluator-v2-r7"}, {"evaluator-v2-r10", "evaluator-v2-r10"},
	} {
		env.OnActivity("InspectPerf", mock.Anything, mock.MatchedBy(func(in author.PerfInput) bool {
			return in.OrchestratorCLI == "codex" && in.EvaluatorTemplate == step.current && in.Active.EvaluatorTemplate == old
		})).Return(author.PerfState{Open: true, DefaultEvaluatorTemplate: step.deployed}, nil).Once()
	}
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(workflows.SignalPerfStop, workflows.PerfStopSignal{})
	}, 150*time.Minute)
	env.ExecuteWorkflow(workflows.PerfOrchestratorWorkflow, workflows.PerfOrchestratorInput{
		OrchestratorCLI: "codex", EvaluatorTemplate: old, Active: &author.PerfRun{IssueKey: featKey, EvaluatorTemplate: old},
	})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	env.AssertExpectations(t)
}

func TestPerfPreservesEvaluatorChoices(t *testing.T) {
	for name, tc := range map[string]struct {
		template string
		pinned   bool
	}{
		"numbered pin":           {"evaluator-v2-r6", true},
		"legacy custom template": {"custom", false},
		"custom suffix":          {"evaluator-v2-r6-dev", false},
		"newer worker was first": {"evaluator-v2-r10", false},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPerfWorld(t)
			p.evaluator = tc.template
			p.brain = func(int, string) string { return startPerf }
			in := workflows.PerfOrchestratorInput{EvaluatorTemplate: tc.template, EvaluatorTemplatePinned: tc.pinned}
			p.playFrom(t, in, 90*time.Minute, nil)
			if s := p.status(); len(p.runs) != 1 || s.EvaluatorTemplate != tc.template || s.EvaluatorTemplatePinned != tc.pinned {
				t.Fatalf("runs = %+v, status = %+v", p.runs, s)
			}
		})
	}
}

// An update that arrives while the old snapshot is in flight wins, even if
// it pins the same template. The pin travels with ContinueAsNew.
func TestPerfPinsEvaluatorDuringInspection(t *testing.T) {
	for _, template := range []string{"evaluator-v2-r6", "custom"} {
		t.Run(template, func(t *testing.T) {
			p := newPerfWorld(t)
			p.quota = 95
			p.onStart = func(activity string, nth, _ int) {
				if activity == "InspectPerf" && nth == 1 {
					p.configure(workflows.PerfConfigUpdate{IdempotencyKey: "pin", EvaluatorTemplate: template})
					p.env.SetCurrentHistoryLength(1 << 20)
				}
			}
			err := p.start(workflows.PerfOrchestratorInput{EvaluatorTemplate: "evaluator-v2-r6"})
			var next *workflow.ContinueAsNewError
			if !errors.As(err, &next) {
				t.Fatalf("error = %v, want ContinueAsNew", err)
			}
			p.check(t)
			var in workflows.PerfOrchestratorInput
			if err := json.Unmarshal(next.Input.Payloads[0].Data, &in); err != nil {
				t.Fatal(err)
			}
			if !in.EvaluatorTemplatePinned || in.EvaluatorTemplate != template || in.Revision != 1 {
				t.Fatalf("continued with %+v", in)
			}
		})
	}
}

// A stale evaluator holds its contract for more than the cooldown, and a new
// evaluator template starts it again at once.
func TestPerfWaitsForAnotherEvaluator(t *testing.T) {
	p := newPerfWorld(t)
	p.brain = func(int, string) string { return startPerf }
	const detail = `evaluator template "evaluator-v2-r7" does not match baseline`
	p.play(t, 90*time.Hour, func() {
		p.at(time.Hour, func() { p.endsWith(workflows.ExperimentEvaluatorStale, detail) })
		p.at(time.Hour+time.Second, func() {
			if s := p.status(); !strings.Contains(s.LastDecision, "evaluator_stale. "+detail) {
				p.broken("decision = %q", s.LastDecision)
			}
		})
		p.at(80*time.Hour, func() {
			s := p.status()
			if len(p.runs) != 1 || p.turns != 1 || s.Metrics.Waiting != 1 || len(s.Targets) != 1 || s.Targets[0].Outcome != workflows.ExperimentEvaluatorStale ||
				s.Targets[0].EvaluatorTemplate != "evaluator-v2-r7" || s.Targets[0].Detail != detail || !s.Targets[0].CooldownUntil.IsZero() {
				p.broken("%d turns, runs = %+v, status = %+v", p.turns, p.runs, s)
			}
			p.configure(workflows.PerfConfigUpdate{IdempotencyKey: "same", EvaluatorTemplate: "evaluator-v2-r7"})
		})
		p.at(82*time.Hour, func() {
			if s := p.status(); len(p.runs) != 1 || !s.EvaluatorTemplatePinned {
				p.broken("after pinning the same template: runs = %+v, status = %+v", p.runs, s)
			}
			p.evaluator = "evaluator-v2-r8"
			p.configure(workflows.PerfConfigUpdate{IdempotencyKey: "new", EvaluatorTemplate: p.evaluator})
		})
		p.at(82*time.Hour+10*time.Minute, func() {
			if s := p.status(); len(p.runs) != 2 || s.Active == nil || s.Active.EvaluatorTemplate != p.evaluator || s.EvaluatorTemplate != p.evaluator {
				p.broken("after the update: runs = %+v, status = %+v", p.runs, s)
			}
		})
	})
}

// A broker_replay contract waits until an update names its evaluator template.
func TestPerfWaitsForAReplayEvaluator(t *testing.T) {
	p := newPerfWorld(t)
	p.lab.Push(map[string]string{experimenttest.ContractPath: strings.NewReplacer(experimenttest.ReplayContract()...).Replace(experimenttest.Contract)})
	p.brain = func(int, string) string { return startPerf }
	p.play(t, 10*time.Hour, func() {
		p.at(4*time.Hour, func() {
			if s := p.status(); len(p.runs) != 0 || s.Metrics.Waiting != 1 || s.ReplayEvaluatorTemplate != "" {
				p.broken("runs = %+v, status = %+v", p.runs, s)
			}
			p.configure(workflows.PerfConfigUpdate{IdempotencyKey: "replay", ReplayEvaluatorTemplate: "replay-evaluator-v2-r3"})
		})
		p.at(5*time.Hour, func() {
			s := p.status()
			if len(p.runs) != 1 || p.runs[0].ReplayEvaluatorTemplate != "replay-evaluator-v2-r3" || p.runs[0].EvaluatorTemplate != "evaluator-v2-r7" ||
				s.ReplayEvaluatorTemplate != "replay-evaluator-v2-r3" || s.Active == nil || s.Active.EvaluatorTemplate != "replay-evaluator-v2-r3" {
				p.broken("runs = %+v, status = %+v", p.runs, s)
			}
		})
	})
}

// An update changes the settings one time, and only an operator can send it.
func TestPerfTakesNewSettings(t *testing.T) {
	p := newPerfWorld(t)
	p.brain = func(int, string) string { return idlePerf }
	stale := 7
	var denied []*updateAnswer
	var first, again *updateAnswer
	p.playFrom(t, workflows.PerfOrchestratorInput{Heartbeat: 10 * time.Hour}, 6*time.Hour, func() {
		p.at(time.Hour, func() {
			if s := p.status(); s.Heartbeat != 10*time.Hour || s.OrchestratorTemplate != "orchestrator-v2-r5" || s.EvaluatorTemplate != "evaluator-v2-r7" {
				p.broken("settings = %+v", s)
			}
			for _, in := range []workflows.PerfConfigUpdate{
				{IdempotencyKey: "a", Operator: "mallory", Heartbeat: time.Hour},
				{Heartbeat: time.Hour},
				{IdempotencyKey: "b"},
				{IdempotencyKey: "c", Heartbeat: time.Second},
				{IdempotencyKey: "d", Heartbeat: -time.Hour},
				{IdempotencyKey: "e", EvaluatorTemplate: strings.Repeat("x", 129)},
				{IdempotencyKey: "f", Heartbeat: time.Hour, ExpectedRevision: &stale},
			} {
				denied = append(denied, p.configure(in))
			}
			first = p.configure(workflows.PerfConfigUpdate{IdempotencyKey: "one", Heartbeat: 30 * time.Minute})
		})
		p.at(time.Hour+time.Minute, func() {
			s := p.status()
			if s.Revision != 1 || s.Heartbeat != 30*time.Minute || s.NextWake.Sub(p.env.Now()) > 30*time.Minute || s.Wakes != 1 {
				p.broken("after the update: %+v", s)
			}
			again = p.configure(workflows.PerfConfigUpdate{IdempotencyKey: "one", Heartbeat: 5 * time.Hour})
		})
		p.at(3*time.Hour, func() {
			if s := p.status(); s.Wakes < 4 || s.Heartbeat != 30*time.Minute || s.Revision != 1 || p.turns != 1 {
				p.broken("the heartbeat is not shorter: %+v, %d turns", s, p.turns)
			}
			// The parked actor has the old template, so the next turn gets a new one.
			p.agent = "orchestrator-v2-r6"
			p.configure(workflows.PerfConfigUpdate{IdempotencyKey: "two", OrchestratorTemplate: p.agent})
			p.steer("three", workflows.HumanSteerUpdate{Operator: "jomcgi", IdempotencyKey: "three", Instructions: "Look again."})
		})
	})
	for i, u := range denied {
		if u.refused == nil {
			t.Errorf("update %d passed", i)
		}
	}
	if ack, ok := first.ack.(workflows.FeatureUpdateAck); !ok || !ack.Accepted || ack.Replayed || ack.Revision != 1 {
		t.Errorf("ack = %+v", first)
	}
	if ack, ok := again.ack.(workflows.FeatureUpdateAck); !ok || !ack.Replayed || ack.Revision != 1 {
		t.Errorf("second ack = %+v", again)
	}
	if p.turns != 2 || p.started["ReserveGrant"] != 2 || p.status().OrchestratorTemplate != p.agent {
		t.Errorf("%d turns, activities = %v", p.turns, p.started)
	}
}

// stoppedPerf runs the singleton until it has an open experiment, and gives what
// "worker perf start" takes from the closed run.
func stoppedPerf(t *testing.T) (workflows.PerfOrchestratorInput, author.ExperimentStart) {
	t.Helper()
	p := newPerfWorld(t)
	p.brain = func(int, string) string { return startPerf }
	p.play(t, time.Hour, nil)
	s := p.status()
	if s.Active == nil || len(p.runs) != 1 {
		t.Fatalf("status = %+v", s)
	}
	return workflows.PerfOrchestratorInput{Targets: s.Targets, Active: s.Active}, p.runs[0]
}

// An experiment goes on through a stop and a start, and its end keeps its hold:
// from the signal, or from the closed run when nothing took the signal.
func TestPerfKeepsAnExperimentAcrossARestart(t *testing.T) {
	for name, tc := range map[string]struct {
		outcome string
		missed  bool
		end     *author.ExperimentEnd
		want    string
	}{
		"a late plateau":        {outcome: workflows.ExperimentPlateau, want: workflows.ExperimentPlateau},
		"a late stop":           {outcome: workflows.ExperimentStopped, want: workflows.ExperimentStopped},
		"a missed plateau":      {missed: true, end: &author.ExperimentEnd{Outcome: workflows.ExperimentPlateau, Trials: 3}, want: workflows.ExperimentPlateau},
		"a missed stop":         {missed: true, end: &author.ExperimentEnd{Outcome: workflows.ExperimentStopped}, want: workflows.ExperimentStopped},
		"a missed stale image":  {missed: true, end: &author.ExperimentEnd{Outcome: workflows.ExperimentEvaluatorStale, Detail: "d"}, want: workflows.ExperimentEvaluatorStale},
		"an end without a word": {missed: true, end: &author.ExperimentEnd{Detail: "d"}, want: workflows.ExperimentUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			in, run := stoppedPerf(t)
			p := newPerfWorld(t)
			// The repository of the second world has other commits.
			in.Active.BaselineSHA, in.Active.Tree = p.lab.Baseline(), p.lab.Tree("main", experimenttest.Area)
			run.BaselineSHA = in.Active.BaselineSHA
			p.runs, p.end = append(p.runs, run), tc.end
			if !tc.missed {
				p.open[run.IssueKey] = run
			}
			p.brain = func(int, string) string { return idlePerf }
			p.playFrom(t, in, 23*time.Hour, func() {
				if !tc.missed {
					p.at(2*time.Hour, func() {
						if s := p.status(); s.Active == nil || *s.Active != *in.Active {
							p.broken("the experiment is lost: %+v", s)
						}
						p.ends(tc.outcome)
					})
				}
				p.at(22*time.Hour, func() {
					s := p.status()
					if s.Active != nil || len(s.Targets) != 1 || s.Targets[0].Outcome != tc.want || s.Metrics.Ready != 0 || (tc.want == workflows.ExperimentPlateau) != (s.Targets[0].Plateaus == 1) {
						p.broken("status = %+v", s)
					}
					if tc.end != nil && s.Targets[0].Detail != tc.end.Detail {
						p.broken("detail = %q", s.Targets[0].Detail)
					}
				})
			})
			if p.turns != 0 || len(p.runs) != 1 {
				t.Fatalf("%d turns, runs = %+v", p.turns, p.runs)
			}
		})
	}
}

type perfTreasury struct {
	p        *perfWorld
	approved bool
	requests []author.TreasuryFundsRequest
}

func (c *perfTreasury) QueryPacing(context.Context, string, author.TreasuryPacingRequest) (author.TreasuryPacingResponse, error) {
	return author.TreasuryPacingResponse{Pacing: author.ToolPacing{Mode: author.PacingNormal, AllowElastic: true}}, nil
}

func (c *perfTreasury) RequestFunds(_ context.Context, _ string, req author.TreasuryFundsRequest) (author.TreasuryFundsResponse, error) {
	c.requests = append(c.requests, req)
	if c.approved {
		c.p.fund(req.Units)
	}
	return author.TreasuryFundsResponse{Approved: c.approved, Reason: "no spare units"}, nil
}

func TestPerfAsksTreasuryAndWakesOnApproval(t *testing.T) {
	for _, approved := range []bool{true, false} {
		p := newPerfWorld(t)
		c := &perfTreasury{p: p, approved: approved}
		p.treasury = c
		p.meter.Spend(author.PerfPool, 20*featUnit)
		p.brain = func(turn int, _ string) string {
			if turn == 1 {
				return `{"kind":"request_budget","amount_units":10000000,"reason":"a faster loop"}`
			}
			return startPerf
		}
		p.play(t, 15*time.Minute, nil)
		if len(p.asks) != 0 || len(c.requests) != 1 || (len(p.runs) == 1) != approved {
			t.Fatalf("approved %t, runs %v, requests %v", approved, p.runs, c.requests)
		}
		if req := c.requests[0]; req.Consumer != "perf-orchestrator" || req.Tool != "codex" || req.Priority != "elastic" || req.Units != 10*featUnit || req.TargetPool != author.PerfPoolKey || req.IdempotencyKey == "" {
			t.Fatalf("request %+v", req)
		}
	}
}

func TestPerfPressureDefersStartsAndAsks(t *testing.T) {
	for _, level := range []pressure.Level{pressure.LevelShedElastic, pressure.LevelShedDelivery} {
		t.Run(string(level), func(t *testing.T) {
			p := newPerfWorld(t)
			p.pressure = &clusterSample{level: level}
			p.brain = func(int, string) string { return startPerf }
			p.play(t, 3*time.Hour, nil)
			if p.turns != 0 || len(p.runs) != 0 || len(p.asks) != 0 {
				t.Fatalf("%d turns, %d starts, %d asks", p.turns, len(p.runs), len(p.asks))
			}
		})
	}
}
