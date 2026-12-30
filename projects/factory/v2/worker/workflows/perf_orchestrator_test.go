// invariant: HOME-2822-1

package workflows_test

import (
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
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author/featuretest"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment/experimenttest"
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
	lab  *experimenttest.Lab
	open map[string]author.ExperimentStart
	runs []author.ExperimentStart
	asks []workflows.BudgetEscalationSignal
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
			in.ActorTemplate != "orchestrator-v2-r5" || in.Pool != "orchestrator-v2" || !in.Assignment.Interactive || !strings.HasPrefix(in.TurnID, "perf-HOME-") {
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

func (p *perfWorld) StartExperiment(_ context.Context, in author.ExperimentStart) (bool, error) {
	if len(p.open) != 0 {
		p.broken("%s starts next to %v", in.IssueKey, p.open)
	}
	if in.BudgetPool != author.PerfPool || in.PerfWorkflowID != perfWorkflowID || in.EvaluatorTemplate != "evaluator-v2-r2" || in.BaselineSHA != p.lab.Baseline() {
		p.broken("the start is %+v", in)
	}
	p.open[in.IssueKey] = in
	p.runs = append(p.runs, in)
	return true, nil
}

func (p *perfWorld) StopExperiment(_ context.Context, _, _, key, _, _ string) error {
	p.stopped = append(p.stopped, key)
	p.after(time.Minute, func() { p.ends(workflows.ExperimentStopped) })
	return nil
}

func (p *perfWorld) ExperimentRun(_ context.Context, _, _, key string) (bool, string, error) {
	in, ok := p.open[key]
	return ok, in.RunKey, nil
}

func (p *perfWorld) RunningExperiments(context.Context) (int64, error) {
	return int64(len(p.open)), nil
}

// ends is the end of the open experiment.
func (p *perfWorld) ends(outcome string) {
	for key, in := range p.open {
		delete(p.open, key)
		p.env.SignalWorkflow(workflows.SignalPerfExperimentCompleted, workflows.PerfExperimentCompletedSignal{
			IssueKey: key, ContractPath: in.ContractPath, BaselineSHA: in.BaselineSHA, Outcome: outcome, Trials: 3,
		})
	}
}

func (p *perfWorld) start(in workflows.PerfOrchestratorInput) error {
	in.Binding, in.Project, in.AllowedOperators, in.FactoryWorkflowID = "homelab", "HOME", []string{"jomcgi"}, factoryID
	env := p.newEnv(func(string, int) {})
	env.RegisterWorkflow(workflows.PerfOrchestratorWorkflow)
	env.SetStartWorkflowOptions(client.StartWorkflowOptions{ID: perfWorkflowID})
	env.RegisterActivity(&author.AuthorApplyActivities{
		Meter: p.meter, Artifacts: p.artifacts, WorkItems: p, Features: p, Quota: p, Peers: p, Experiments: p, BaseRepoDir: p.lab.Dir,
		Now: func() time.Time { return p.env.Now() },
		Contracts: func(raw []byte) (author.PerfContract, error) {
			c, err := experiment.ParseContract(raw)
			if err != nil {
				return author.PerfContract{}, err
			}
			return author.PerfContract{IssueKey: c.IssueKey, TargetArea: c.TargetArea, BudgetUnits: uint64(c.Execution.BudgetMicrodollars)}, nil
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
	if err := p.start(workflows.PerfOrchestratorInput{}); err != nil {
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

func TestPerfContinuesAsNewWithItsState(t *testing.T) {
	p := newPerfWorld(t)
	p.history = 40
	in := workflows.PerfOrchestratorInput{
		MaxHistoryEvents: 40, Notes: strings.Repeat("n", 1000), LastSteerKey: "k", Revision: 3,
		Active: &author.PerfRun{IssueKey: featKey, ContractPath: experimenttest.ContractPath, BaselineSHA: strings.Repeat("a", 40)},
	}
	for i := range 24 {
		in.Targets = append(in.Targets, author.PerfTarget{
			IssueKey: fmt.Sprintf("HOME-%d", 200+i), ContractPath: strings.Repeat("a", 180) + "/experiment.yaml", TargetArea: strings.Repeat("b", 200),
			BaselineSHA: strings.Repeat("c", 40), Tree: strings.Repeat("d", 40), Outcome: workflows.ExperimentPlateau, CooldownUntil: p.clock,
		})
	}
	err := p.start(in)
	var next *workflow.ContinueAsNewError
	if !errors.As(err, &next) {
		t.Fatalf("error = %v, want ContinueAsNew", err)
	}
	var out workflows.PerfOrchestratorInput
	if err := json.Unmarshal(next.Input.Payloads[0].Data, &out); err != nil {
		t.Fatal(err)
	}
	if size := len(next.Input.Payloads[0].Data); size > 13<<10 {
		t.Errorf("the state has %d bytes", size)
	}
	if out.RunID == "" || out.NextWake.IsZero() || out.Revision != 3 || out.LastSteerKey != "k" || out.Notes == "" || *out.Active != *in.Active ||
		len(out.Targets) < 10 || out.Targets[len(out.Targets)-1] != in.Targets[23] {
		t.Fatalf("state = %+v", out)
	}
	p.check(t)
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
