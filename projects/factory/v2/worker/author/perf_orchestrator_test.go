// invariant: HOME-2822-1

package author_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	meshv1 "github.com/jomcgi-org/ate-mesh/proto/mesh/v1"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author/featuretest"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment/experimenttest"
)

const (
	perfWorkflow = "perf-orchestrator/homelab/HOME"
	perfPath     = featuretest.Pool + "/perf"
)

// fakeExperiments has one workflow ID for all experiments, as Temporal does.
type fakeExperiments struct {
	started []author.ExperimentStart
	latest  *author.ExperimentRun
	running int64                 // what Temporal lists
	first   *author.ExperimentRun // starts just before the next start
	lost    bool                  // the next start works, and its reply is lost
	stops   []string
	end     *author.ExperimentEnd // of each closed run
	endErr  error
	ends    []string // the runs whose end was read
}

type fakeDelivery struct {
	runs    []author.PortfolioRun
	err     error
	factory string
}

func (r *fakeDelivery) OpenRuns(_ context.Context, factoryWorkflowID string) ([]author.PortfolioRun, error) {
	r.factory = factoryWorkflowID
	return slices.Clone(r.runs), r.err
}

func (r *fakeExperiments) StartExperiment(_ context.Context, in author.ExperimentStart) (*author.ExperimentRun, error) {
	if r.first != nil {
		r.latest, r.first = r.first, nil
	}
	if r.latest != nil && r.latest.RunKey == in.RunKey {
		return r.latest, nil
	}
	if r.latest != nil && r.latest.Open {
		return nil, nil
	}
	r.started = append(r.started, in)
	r.latest = &author.ExperimentRun{
		Open: true, RunKey: in.RunKey, IssueKey: in.IssueKey, IssueID: in.IssueID, ContractPath: in.ContractPath, BaselineSHA: in.BaselineSHA,
	}
	if r.lost {
		r.lost = false
		return nil, errors.New("the reply is lost")
	}
	return r.latest, nil
}

func (r *fakeExperiments) StopExperiment(_ context.Context, _, issueKey, by, reason string) error {
	r.stops = append(r.stops, issueKey+"|"+by+"|"+reason)
	r.latest.Open = false
	return nil
}

func (r *fakeExperiments) LatestExperiment(context.Context, string) (*author.ExperimentRun, error) {
	return r.latest, nil
}

func (r *fakeExperiments) ExperimentEnd(_ context.Context, _, runID string) (*author.ExperimentEnd, error) {
	r.ends = append(r.ends, runID)
	return r.end, r.endErr
}

func (r *fakeExperiments) RunningExperiments(context.Context) (int64, error) {
	return r.running, nil
}

// parseContract is parsePerfContract of the worker binary.
func parseContract(raw []byte) (author.PerfContract, error) {
	c, err := experiment.ParseContract(raw)
	if err != nil {
		return author.PerfContract{}, err
	}
	return author.PerfContract{
		IssueKey: c.IssueKey, TargetArea: c.TargetArea, BudgetUnits: uint64(c.Execution.BudgetMicrodollars), Metric: c.BenchmarkGate.Metric,
		Direction: c.BenchmarkGate.Direction, MinDeltaPct: c.BenchmarkGate.MinDeltaPct, TargetValue: c.BenchmarkGate.TargetValue,
		BrokerReplay: c.Evaluator.IsBrokerReplay(),
	}, nil
}

// perfWorld is a repository with one contract on HOME-100, which is in Todo. Its
// budget is $30, and the perf pool has $40.
type perfWorld struct {
	*portfolioWorld
	lab  *experimenttest.Lab
	exps *fakeExperiments
	runs *fakeDelivery
}

func newPerf(t *testing.T) *perfWorld {
	p := &perfWorld{portfolioWorld: newPortfolio(t), lab: experimenttest.New(t), exps: &fakeExperiments{}, runs: &fakeDelivery{}}
	p.Experiments, p.Runs, p.Contracts, p.BaseRepoDir = p.exps, p.runs, parseContract, p.lab.Dir
	p.fund(40 * usd)
	return p
}

func (p *perfWorld) fund(units uint64) {
	p.t.Helper()
	if _, err := p.meter.Allocate(p.t.Context(), &meshv1.AllocateRequest{
		RequestId: fmt.Sprintf("fund-%d", units), ParentPath: featuretest.Pool, ChildPath: perfPath, AmountUnits: units,
	}); err != nil {
		p.t.Fatal(err)
	}
}

// replay gives the contract a broker_replay evaluator.
func (p *perfWorld) replay() {
	p.lab.Push(map[string]string{experimenttest.ContractPath: strings.NewReplacer(experimenttest.ReplayContract()...).Replace(experimenttest.Contract)})
}

func (p *perfWorld) input() author.PerfInput {
	return author.PerfInput{Binding: "homelab", Project: "HOME", Repository: "o/r", BaseRef: "main", EvaluatorTemplate: "evaluator"}
}

func (p *perfWorld) inspect(in author.PerfInput) author.PerfState {
	p.t.Helper()
	st, err := p.InspectPerf(p.t.Context(), in)
	if err != nil {
		p.t.Fatal(err)
	}
	return st
}

func (p *perfWorld) begin(edit func(*author.StartPerfExperimentInput)) (author.StartPerfExperimentResult, error) {
	in := author.StartPerfExperimentInput{
		PerfInput: p.input(), ContractPath: experimenttest.ContractPath, PerfWorkflowID: perfWorkflow, RunKey: "run-1",
	}
	if edit != nil {
		edit(&in)
	}
	return p.StartPerfExperiment(p.t.Context(), in)
}

// target is a run of the contract that ended.
func (p *perfWorld) target(outcome string) author.PerfTarget {
	return author.PerfTarget{
		IssueKey: featureKey, ContractPath: experimenttest.ContractPath, TargetArea: experimenttest.Area, BaselineSHA: p.lab.Baseline(), Outcome: outcome, Plateaus: 1,
	}
}

func (p *perfWorld) commitPerf(text string) author.PerfTurnRef {
	p.turns++
	ref := author.PerfTurnRef{TurnID: fmt.Sprintf("perf-%d", p.turns), WorkflowID: perfWorkflow}
	ref.ManifestSHA256 = p.artifacts.Commit(ref.TurnID, author.PerfOrchestratorRole, text)
	p.artifacts.Flows[ref.TurnID] = perfWorkflow
	return ref
}

func perfDocument(intents string) string {
	return fmt.Sprintf(`{"schema": %q, "summary": "s", "intents": [%s]}`, author.PerfIntentsSchema, intents)
}

func TestReadPerfIntents(t *testing.T) {
	p := newPerf(t)
	const (
		start = `{"kind": "start_experiment", "contract_path": "projects/a/experiment.yaml", "reason": "r\nx"}`
		stop  = `{"kind": "stop_experiment", "issue_key": "HOME-7", "reason": "r"}`
		ask   = `{"kind": "request_budget", "amount_units": 5, "reason": "r"}`
		idle  = `{"kind": "idle", "reason": "r"}`
	)
	res, err := p.ReadPerfIntents(t.Context(), p.commitPerf(perfDocument(start+","+stop+","+ask)))
	if err != nil || len(res.Intents) != 3 || res.Intents[0].Reason != "r x" || res.Intents[2].AmountUnits != 5 {
		t.Fatalf("intents = %+v, %v", res, err)
	}
	if res, err := p.ReadPerfIntents(t.Context(), p.commitPerf(perfDocument(idle))); err != nil || len(res.Intents) != 1 {
		t.Fatalf("idle = %+v, %v", res, err)
	}
	for name, text := range map[string]string{
		"another schema":     strings.Replace(perfDocument(idle), "perf_", "factory_", 1),
		"another kind":       perfDocument(`{"kind": "start_feature", "issue_key": "HOME-7", "reason": "r"}`),
		"an unknown field":   perfDocument(strings.Replace(idle, "}", `, "force": true}`, 1)),
		"a foreign field":    perfDocument(strings.Replace(idle, "}", `, "issue_key": "HOME-7"}`, 1)),
		"no reason":          perfDocument(strings.Replace(idle, `"r"`, `" "`, 1)),
		"two starts":         perfDocument(start + "," + start),
		"idle and a start":   perfDocument(idle + "," + start),
		"another file":       perfDocument(strings.Replace(start, "experiment.yaml", "values.yaml", 1)),
		"a path with dots":   perfDocument(strings.Replace(start, "projects/a", "projects/../a", 1)),
		"an absolute path":   perfDocument(strings.Replace(start, "projects/a", "/projects/a", 1)),
		"a private issue":    perfDocument(strings.Replace(stop, "HOME-7", "INTSEC-7", 1)),
		"no amount":          perfDocument(strings.Replace(ask, "5", "0", 1)),
		"more than the most": perfDocument(strings.Replace(ask, "5", "100000001", 1)),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := p.ReadPerfIntents(t.Context(), p.commitPerf(text))
			refused(t, err, author.RefusedTurn)
		})
	}

	// Only a turn of this workflow with the perf role counts.
	other := p.commitPerf(perfDocument(idle))
	p.artifacts.Flows[other.TurnID] = "factory-orchestrator/homelab"
	_, err = p.ReadPerfIntents(t.Context(), other)
	refused(t, err, author.RefusedTurn)
	other = p.commitPerf(perfDocument(idle))
	p.artifacts.Zones[other.TurnID] = author.FactoryOrchestratorRole
	_, err = p.ReadPerfIntents(t.Context(), other)
	refused(t, err, author.RefusedTurn)
}

// Each gate holds in the snapshot and in the start, whatever the model asks.
func TestPerfGates(t *testing.T) {
	now := time.Now()
	for name, tc := range map[string]struct {
		edit  func(p *perfWorld, in *author.PerfInput)
		want  author.PerfMetrics // the four statuses
		cause string             // of the refusal, or none
	}{
		"free": {want: author.PerfMetrics{Ready: 1}},
		"an open experiment": {
			func(p *perfWorld, in *author.PerfInput) {
				p.exps.latest = &author.ExperimentRun{Open: true, RunKey: "other", IssueKey: "HOME-7"}
				in.Active = &author.PerfRun{IssueKey: "HOME-7"}
			}, author.PerfMetrics{Waiting: 1}, "only one experiment runs",
		},
		"an experiment that Temporal does not list yet": {
			func(p *perfWorld, _ *author.PerfInput) {
				p.exps.latest = &author.ExperimentRun{Open: true, IssueKey: "HOME-7"}
			}, author.PerfMetrics{Waiting: 1}, "one at a time",
		},
		"an experiment of an operator": {
			func(p *perfWorld, _ *author.PerfInput) { p.exps.running = 1 }, author.PerfMetrics{Waiting: 1}, "one at a time",
		},
		"a plateau": {
			func(p *perfWorld, in *author.PerfInput) { in.Targets = []author.PerfTarget{p.target("plateau")} },
			author.PerfMetrics{Saturated: 1},
			"did not change",
		},
		"a met target": {
			func(p *perfWorld, in *author.PerfInput) { in.Targets = []author.PerfTarget{p.target("target_met")} },
			author.PerfMetrics{Saturated: 1},
			"did not change",
		},
		"a steered plateau": {
			func(p *perfWorld, in *author.PerfInput) {
				target := p.target("plateau")
				target.Rerun, target.CooldownUntil = true, now.Add(time.Hour)
				in.Targets = []author.PerfTarget{target}
			}, author.PerfMetrics{Ready: 1}, "",
		},
		"a plateau before a change of the area": {
			func(p *perfWorld, in *author.PerfInput) {
				in.Targets = []author.PerfTarget{p.target("plateau")}
				p.lab.Push(map[string]string{experimenttest.SpeedFile: "90\n"})
			}, author.PerfMetrics{Ready: 1}, "",
		},
		"a cooldown": {
			func(p *perfWorld, in *author.PerfInput) {
				target := p.target("budget")
				target.CooldownUntil = now.Add(time.Hour)
				in.Targets = []author.PerfTarget{target}
			}, author.PerfMetrics{Waiting: 1}, "cools down",
		},
		"an operator stop": {
			func(p *perfWorld, in *author.PerfInput) { in.Targets = []author.PerfTarget{p.target("operator_stop")} },
			author.PerfMetrics{Waiting: 1},
			"steer",
		},
		"a stale evaluator": {
			func(p *perfWorld, in *author.PerfInput) {
				// Neither the time nor a change of the area lifts it.
				target := p.target("evaluator_stale")
				target.EvaluatorTemplate, target.CooldownUntil = "evaluator", now.Add(-time.Hour)
				in.Targets = []author.PerfTarget{target}
				p.lab.Push(map[string]string{experimenttest.SpeedFile: "90\n"})
			}, author.PerfMetrics{Waiting: 1}, "evaluator template evaluator does not match the oracle; update --evaluator-template",
		},
		"a stale evaluator without a name": {
			func(p *perfWorld, in *author.PerfInput) {
				in.Targets = []author.PerfTarget{p.target("evaluator_stale")}
			},
			author.PerfMetrics{Waiting: 1},
			"does not match the oracle",
		},
		"a stale evaluator before another template": {
			func(p *perfWorld, in *author.PerfInput) {
				target := p.target("evaluator_stale")
				target.EvaluatorTemplate, target.CooldownUntil = "evaluator-old", now.Add(time.Hour)
				in.Targets = []author.PerfTarget{target}
			}, author.PerfMetrics{Ready: 1}, "",
		},
		"a steered stale evaluator": {
			func(p *perfWorld, in *author.PerfInput) {
				target := p.target("evaluator_stale")
				target.EvaluatorTemplate, target.Rerun = "evaluator", true
				in.Targets = []author.PerfTarget{target}
			}, author.PerfMetrics{Ready: 1}, "",
		},
		"a replay without its evaluator": {
			func(p *perfWorld, _ *author.PerfInput) { p.replay() },
			author.PerfMetrics{Waiting: 1},
			"no replay evaluator template is configured",
		},
		"a replay with its evaluator": {
			func(p *perfWorld, in *author.PerfInput) {
				p.replay()
				in.ReplayEvaluatorTemplate = "replay-evaluator"
			}, author.PerfMetrics{Ready: 1}, "",
		},
		"a stale replay evaluator": {
			func(p *perfWorld, in *author.PerfInput) {
				p.replay()
				target := p.target("evaluator_stale")
				target.EvaluatorTemplate, in.ReplayEvaluatorTemplate = "replay-evaluator", "replay-evaluator"
				in.Targets = []author.PerfTarget{target}
			}, author.PerfMetrics{Waiting: 1}, "evaluator template replay-evaluator does not match the oracle; update --replay-evaluator-template",
		},
		"a done issue": {
			func(p *perfWorld, _ *author.PerfInput) {
				p.tracker.Edit(featureID, func(i *featuretest.Issue) { i.Column = featuretest.Done })
			}, author.PerfMetrics{Ready: 1}, "",
		},
		"an issue in Backlog": {
			func(p *perfWorld, _ *author.PerfInput) {
				p.tracker.Edit(featureID, func(i *featuretest.Issue) { i.Column = featuretest.Backlog })
			}, author.PerfMetrics{Ready: 1}, "",
		},
		"a canceled issue": {
			func(p *perfWorld, _ *author.PerfInput) {
				p.tracker.Edit(featureID, func(i *featuretest.Issue) { i.Column = featuretest.Canceled })
			}, author.PerfMetrics{Waiting: 1}, "is canceled",
		},
		"a done issue with a label of a person": {
			func(p *perfWorld, _ *author.PerfInput) {
				p.tracker.Edit(featureID, func(i *featuretest.Issue) {
					i.Column, i.Labels = featuretest.Done, []int64{featuretest.LabelHuman}
				})
			}, author.PerfMetrics{Waiting: 1}, "is held: label human",
		},
		"a done issue of a person": {
			func(p *perfWorld, _ *author.PerfInput) {
				p.tracker.Edit(featureID, func(i *featuretest.Issue) { i.Column, i.Assignee = featuretest.Done, featuretest.Joe })
			}, author.PerfMetrics{Waiting: 1}, "is held: assigned to a person",
		},
		"an issue of an agent": {
			func(p *perfWorld, _ *author.PerfInput) {
				p.tracker.Edit(featureID, func(i *featuretest.Issue) { i.Assignee = featuretest.Bot })
			}, author.PerfMetrics{Ready: 1}, "",
		},
		"a contract without an issue": {
			func(p *perfWorld, _ *author.PerfInput) {
				p.lab.Push(map[string]string{experimenttest.ContractPath: strings.Replace(experimenttest.Contract, "HOME-100", "HOME-10", 1)})
			}, author.PerfMetrics{Waiting: 1}, "the tracker has no HOME-10",
		},
		"a done issue without priority on day six": {
			func(p *perfWorld, _ *author.PerfInput) {
				p.tracker.Edit(featureID, func(i *featuretest.Issue) { i.Column = featuretest.Done })
				now := time.Unix(1, 0)
				p.Now = func() time.Time { return now }
				used := 70
				p.quota.pressure["codex"] = author.QuotaPressure{MaxUsedPercent: &used, Windows: []author.QuotaWindow{
					{Name: "week", WindowMinutes: 10080, UsedPercent: 70, ResetsAt: now.Add(24 * time.Hour).Format(time.RFC3339)},
				}}
			}, author.PerfMetrics{Ready: 1}, "",
		},
		"the reserve floor": {
			func(p *perfWorld, _ *author.PerfInput) { p.quota.used(75) }, author.PerfMetrics{Waiting: 1}, "reserve",
		},
		"a held issue": {
			func(p *perfWorld, _ *author.PerfInput) {
				p.tracker.Edit(featureID, func(i *featuretest.Issue) { i.Labels = []int64{featuretest.LabelHold} })
			}, author.PerfMetrics{Waiting: 1}, "is held",
		},
		"a delivery run on the issue": {
			func(p *perfWorld, _ *author.PerfInput) { p.runs.runs = []author.PortfolioRun{{IssueKey: featureKey}} }, author.PerfMetrics{Waiting: 1}, "open delivery run",
		},
		"an idle feature on the contract issue": {
			func(p *perfWorld, _ *author.PerfInput) {
				p.runs.runs = []author.PortfolioRun{{IssueKey: featureKey, Kind: author.OutcomeFeature, WaitingForHuman: true}}
			}, author.PerfMetrics{Waiting: 1}, "open delivery run",
		},
		"an idle feature releases its intent and tracker areas": {
			func(p *perfWorld, _ *author.PerfInput) {
				other := p.tracker.Add(featuretest.Issue{Description: "area:projects/a/src", Column: featuretest.Doing})
				p.runs.runs = []author.PortfolioRun{{IssueKey: other.Key(), Kind: author.OutcomeFeature, WaitingForHuman: true, Areas: []string{"projects/a"}}}
			}, author.PerfMetrics{Ready: 1}, "",
		},
		"an idle feature without an area": {
			func(p *perfWorld, _ *author.PerfInput) {
				other := p.tracker.Add(featuretest.Issue{Title: "Waiting"})
				p.runs.runs = []author.PortfolioRun{{IssueKey: other.Key(), Kind: author.OutcomeFeature, WaitingForHuman: true}}
			}, author.PerfMetrics{Ready: 1}, "",
		},
		"a waiting feature with a running child": {
			func(p *perfWorld, _ *author.PerfInput) {
				other := p.tracker.Add(featuretest.Issue{Description: "area:projects/a/src"})
				p.runs.runs = []author.PortfolioRun{{IssueKey: other.Key(), Kind: author.OutcomeFeature, WaitingForHuman: true, ActiveChildren: 1}}
			}, author.PerfMetrics{Waiting: 1}, "projects/a/src",
		},
		"a running work item under an idle feature": {
			func(p *perfWorld, _ *author.PerfInput) {
				parent := p.tracker.Add(featuretest.Issue{Title: "Waiting"})
				child := p.tracker.Add(featuretest.Issue{Parent: parent.ID, Description: "area:projects/a/src"})
				p.runs.runs = []author.PortfolioRun{{IssueKey: parent.Key(), Kind: author.OutcomeFeature, WaitingForHuman: true}, {IssueKey: child.Key(), Kind: author.OutcomePR}}
			}, author.PerfMetrics{Waiting: 1}, "projects/a/src",
		},
		"a running child cannot rely on released areas": {
			func(p *perfWorld, _ *author.PerfInput) {
				parent := p.tracker.Add(featuretest.Issue{Title: "Waiting"})
				child := p.tracker.Add(featuretest.Issue{Parent: parent.ID, Title: "Child"})
				p.runs.runs = []author.PortfolioRun{{IssueKey: parent.Key(), Kind: author.OutcomeFeature, WaitingForHuman: true, Areas: []string{"projects/a"}}, {IssueKey: child.Key(), Kind: author.OutcomePR}}
			}, author.PerfMetrics{Waiting: 1}, "names no area",
		},
		"a feature in the area": {
			func(p *perfWorld, _ *author.PerfInput) {
				other := p.tracker.Add(featuretest.Issue{Title: "Other", Description: "area:projects/a/src", Column: featuretest.Doing})
				p.runs.runs = []author.PortfolioRun{{IssueKey: other.Key()}}
			}, author.PerfMetrics{Waiting: 1}, "projects/a/src",
		},
		"the last of many runs in the area, with a done issue": {
			func(p *perfWorld, _ *author.PerfInput) {
				for i := range 90 {
					other := p.tracker.Add(featuretest.Issue{Title: "Other", Description: fmt.Sprintf("area:projects/x%d", i)})
					p.runs.runs = append(p.runs.runs, author.PortfolioRun{IssueKey: other.Key()})
				}
				last := p.tracker.Add(featuretest.Issue{
					Title: "Last", Description: "area:b area:c area:d area:e area:projects/a/src", Priority: "low", Column: featuretest.Done,
				})
				p.runs.runs = append(p.runs.runs, author.PortfolioRun{IssueKey: last.Key()})
			}, author.PerfMetrics{Waiting: 1}, "projects/a/src",
		},
		"a run whose area only the factory orchestrator knows": {
			func(p *perfWorld, _ *author.PerfInput) {
				other := p.tracker.Add(featuretest.Issue{Title: "Other"})
				p.runs.runs = []author.PortfolioRun{{IssueKey: other.Key(), Areas: []string{"projects/a"}}}
			}, author.PerfMetrics{Waiting: 1}, "works on area:projects/a",
		},
		"a run without an area": {
			func(p *perfWorld, _ *author.PerfInput) {
				other := p.tracker.Add(featuretest.Issue{Title: "Other"})
				p.runs.runs = []author.PortfolioRun{{IssueKey: other.Key()}}
			}, author.PerfMetrics{Waiting: 1}, "names no area",
		},
		"a sub-issue without an area next to its feature": {
			func(p *perfWorld, _ *author.PerfInput) {
				parent := p.tracker.Add(featuretest.Issue{Title: "Parent"})
				child := p.tracker.Add(featuretest.Issue{Title: "Child", Parent: parent.ID})
				p.runs.runs = []author.PortfolioRun{{IssueKey: child.Key()}, {IssueKey: parent.Key(), Areas: []string{"projects/b"}}}
			}, author.PerfMetrics{Ready: 1}, "",
		},
		"no list of the open runs": {
			func(p *perfWorld, _ *author.PerfInput) {
				p.runs.err = errors.New("more than 500 delivery runs are open")
			},
			author.PerfMetrics{Waiting: 1},
			"more than 500",
		},
		"a feature in another area": {
			func(p *perfWorld, _ *author.PerfInput) {
				other := p.tracker.Add(featuretest.Issue{Title: "Other", Description: "area:projects/ab", Column: featuretest.Doing})
				p.runs.runs = []author.PortfolioRun{{IssueKey: other.Key()}}
			}, author.PerfMetrics{Ready: 1}, "",
		},
		"a live peer in the area": {
			func(p *perfWorld, _ *author.PerfInput) {
				p.peers.peers = []author.AreaPeer{{Area: "projects/a", Owner: "session-1"}}
			}, author.PerfMetrics{Waiting: 1}, "session-1",
		},
		"an exhausted provider": {
			func(p *perfWorld, _ *author.PerfInput) {
				p.quota.pressure = map[string]author.QuotaPressure{"codex": {Exhausted: true}}
			}, author.PerfMetrics{Waiting: 1}, "exhausted",
		},
		"the default orchestrator exhausted its quota": {
			func(p *perfWorld, _ *author.PerfInput) {
				p.quota.pressure["claude"] = author.QuotaPressure{Exhausted: true}
			}, author.PerfMetrics{Waiting: 1}, "Treasury paused elastic work (claude: exhausted)",
		},
		"the orchestrator is in reserve": {
			func(p *perfWorld, in *author.PerfInput) {
				in.OrchestratorCLI = " Claude "
				p.quota.pressure["claude"] = author.QuotaPressure{Warning: true}
			}, author.PerfMetrics{Waiting: 1}, "Treasury paused elastic work (claude: reserve)",
		},
		"only codex runs": {
			func(p *perfWorld, in *author.PerfInput) {
				in.OrchestratorCLI = "codex"
				p.quota.pressure["claude"] = author.QuotaPressure{Exhausted: true}
			}, author.PerfMetrics{Ready: 1}, "",
		},
		"no separate reading for the orchestrator": {
			func(p *perfWorld, _ *author.PerfInput) {
				delete(p.quota.pressure, "claude")
			}, author.PerfMetrics{Ready: 1}, "",
		},
		"an empty pool": {
			func(p *perfWorld, _ *author.PerfInput) { p.meter.Spend(perfPath, 11*usd) }, author.PerfMetrics{Short: 1}, "perf pool has",
		},
		"two contracts of one issue": {
			func(p *perfWorld, _ *author.PerfInput) {
				p.lab.Push(map[string]string{"projects/z/experiment.yaml": experimenttest.Contract})
			}, author.PerfMetrics{Ready: 1, Waiting: 1}, "",
		},
		"a bad contract": {
			func(p *perfWorld, _ *author.PerfInput) {
				p.lab.Push(map[string]string{experimenttest.ContractPath: experimenttest.Contract + "extra: 1\n"})
			}, author.PerfMetrics{Waiting: 1}, "not valid",
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPerf(t)
			in := p.input()
			if tc.edit != nil {
				tc.edit(p, &in)
			}
			m := p.inspect(in).Metrics
			if got := (author.PerfMetrics{Ready: m.Ready, Short: m.Short, Saturated: m.Saturated, Waiting: m.Waiting}); got != tc.want {
				t.Fatalf("metrics = %+v, want %+v", m, tc.want)
			}
			res, err := p.begin(func(s *author.StartPerfExperimentInput) { s.PerfInput = in })
			if tc.cause == "" {
				if err != nil || !res.Started || len(p.exps.started) != 1 {
					t.Fatalf("result = %+v, %v", res, err)
				}
				return
			}
			refused(t, err, author.RefusedForNow)
			if _, text := author.Refusal(err); !strings.Contains(text, tc.cause) || len(p.exps.started) != 0 {
				t.Fatalf("refusal = %q, want %q, started = %+v", text, tc.cause, p.exps.started)
			}
		})
	}
}

func TestStartPerfExperiment(t *testing.T) {
	p := newPerf(t)
	p.exps.lost = true
	if _, err := p.begin(nil); err == nil {
		t.Fatal("the lost reply is not an error")
	}
	first := p.lab.Baseline()
	// The target area changes, and the contract moves to another area, before the
	// next attempt. It finds its own run with the baseline and the tree of its start.
	p.lab.Push(map[string]string{
		experimenttest.SpeedFile: "90\n", "projects/b/src/speed": "1\n",
		experimenttest.ContractPath: strings.ReplaceAll(experimenttest.Contract, "projects/a", "projects/b"),
	})
	res, err := p.begin(nil)
	if err != nil || !res.Started || len(p.exps.started) != 1 {
		t.Fatalf("result = %+v, %v, started = %+v", res, err, p.exps.started)
	}
	want := author.ExperimentStart{
		Binding: "homelab", Project: "HOME", IssueKey: featureKey, IssueID: featureID, Repository: "o/r", BaseRef: "main", ContractPath: experimenttest.ContractPath,
		BaselineSHA: first, EvaluatorTemplate: "evaluator", BudgetPool: author.PerfPool, PerfWorkflowID: perfWorkflow, RunKey: "run-1",
	}
	if p.exps.started[0] != want {
		t.Fatalf("start = %+v, want %+v", p.exps.started[0], want)
	}
	if run := res.Run; run.BaselineSHA != first || run.Tree != p.lab.Tree(first, experimenttest.Area) || run.Tree == p.lab.Tree("main", experimenttest.Area) || run.TargetArea != experimenttest.Area || run.IssueID != featureID || run.EvaluatorTemplate != "evaluator" {
		t.Fatalf("run = %+v", run)
	}
	_, err = p.begin(func(in *author.StartPerfExperimentInput) { in.RunKey = "run-2" })
	refused(t, err, author.RefusedForNow)

	p = newPerf(t)
	_, err = p.begin(func(in *author.StartPerfExperimentInput) { in.ContractPath = "projects/b/experiment.yaml" })
	refused(t, err, author.RefusedIntent)
	_, err = p.begin(func(in *author.StartPerfExperimentInput) { in.PerfWorkflowID = "" })
	refused(t, err, author.RefusedIntent)
	p.exps.first = &author.ExperimentRun{Open: true, IssueKey: "HOME-7"}
	if res, err := p.begin(nil); err != nil || res.Started {
		t.Fatalf("an operator was first: %+v, %v", res, err)
	}

	// Another attempt of the same start was first, on an older commit.
	p = newPerf(t)
	first = p.lab.Baseline()
	p.lab.Push(map[string]string{experimenttest.SpeedFile: "90\n"})
	p.exps.first = &author.ExperimentRun{
		Open: true, RunKey: "run-1", IssueKey: featureKey, IssueID: featureID, ContractPath: experimenttest.ContractPath, BaselineSHA: first,
	}
	if res, err := p.begin(nil); err != nil || !res.Started || res.Run.BaselineSHA != first || res.Run.Tree != p.lab.Tree(first, experimenttest.Area) {
		t.Fatalf("result = %+v, %v", res, err)
	}
}

func TestStopPerfExperiment(t *testing.T) {
	p := newPerf(t)
	in := author.StopPerfExperimentInput{Binding: "homelab", Project: "HOME", IssueKey: featureKey, IssueID: featureID, Reason: "useless"}
	if done, err := p.StopPerfExperiment(t.Context(), in); done || err != nil {
		t.Fatalf("no open run: %t, %v", done, err)
	}
	p.exps.latest = &author.ExperimentRun{Open: true, IssueKey: "HOME-7"}
	if done, err := p.StopPerfExperiment(t.Context(), in); done || err != nil {
		t.Fatalf("the run of another issue: %t, %v", done, err)
	}
	p.exps.latest = &author.ExperimentRun{Open: true, RunKey: "run-1", IssueKey: featureKey}
	p.tracker.Edit(featureID, func(i *featuretest.Issue) { i.Labels = []int64{featuretest.LabelHold} })
	_, err := p.StopPerfExperiment(t.Context(), in)
	refused(t, err, author.RefusedIntent)
	p.tracker.Edit(featureID, func(i *featuretest.Issue) { i.Labels = nil })
	if done, err := p.StopPerfExperiment(t.Context(), in); !done || err != nil || !slices.Equal(p.exps.stops, []string{featureKey + "|perf orchestrator|useless"}) {
		t.Fatalf("stop = %t, %v, %v", done, err, p.exps.stops)
	}
}

func TestStagePerf(t *testing.T) {
	p := newPerf(t)
	in := p.input()
	in.TurnID, in.Notes = "turn", "The operator says:\nfaster"
	in.Targets = []author.PerfTarget{p.target("plateau")}
	in.Targets[0].Rerun, in.Targets[0].Detail = true, "no gain"
	res, err := p.StagePerf(t.Context(), in)
	if err != nil || !reflect.DeepEqual(res.State, p.inspect(in)) || res.State.BaseSHA != p.lab.Baseline() {
		t.Fatalf("state = %+v, %v", res.State, err)
	}
	if m := res.State.Metrics; m.Contracts != 1 || m.PoolAvailable != 40*usd || m.QuotaPercent != 10 || !m.PeersLive {
		t.Fatalf("metrics = %+v", m)
	}
	prompt := string(p.artifacts.Inputs["turn/prompt.md"])
	for _, want := range []string{
		"`projects/a/experiment.yaml`: ready", "issue: HOME-100 A feature", "speed (min, at least 5%), target 10", "budget: 30000000 units",
		"last run: plateau, 1 plateaus in sequence", "why it failed: no gain", "Free in the perf pool: 40000000 units", "faster", author.PerfIntentsSchema, "Base commit: " + p.lab.Baseline(),
		"Keep each `reason` non-empty and at most 500 bytes.",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the prompt has no %q:\n%s", want, prompt)
		}
	}
	var snapshot struct {
		Schema             string                     `json:"schema"`
		Candidates         []struct{ Status string }  `json:"candidates"`
		Quota              map[string]json.RawMessage `json:"quota"`
		OrchestratorPacing *author.ToolPacing         `json:"orchestrator_pacing"`
	}
	if err := json.Unmarshal(p.artifacts.Inputs["turn/perf.json"], &snapshot); err != nil || snapshot.Schema != "perf_snapshot_v1" || len(snapshot.Candidates) != 1 || len(snapshot.Quota) != 2 {
		t.Fatalf("snapshot = %+v, %v", snapshot, err)
	}
	if tp := snapshot.OrchestratorPacing; tp == nil || tp.Tool != "claude" || !tp.AllowElastic {
		t.Errorf("orchestrator pacing = %+v", tp)
	}
	if len(p.artifacts.Inputs["turn/base.bundle"]) == 0 {
		t.Fatal("the turn has no base")
	}

	// A retry stages the first snapshot, and a later request has its own files.
	p.meter.Spend(perfPath, 20*usd)
	if _, err := p.StagePerf(t.Context(), in); err != nil || string(p.artifacts.Inputs["turn/prompt.md"]) != prompt {
		t.Fatalf("the retry changed the prompt: %v", err)
	}
	in.Request = 2
	if _, err := p.StagePerf(t.Context(), in); err != nil || !strings.Contains(string(p.artifacts.Inputs["turn/requests/0002/prompt.md"]), "the perf pool has 20000000 free units, and it needs 30000000") {
		t.Fatalf("the second request: %v\n%s", err, p.artifacts.Inputs["turn/requests/0002/prompt.md"])
	}
	in.TurnID = ""
	_, err = p.StagePerf(t.Context(), in)
	refused(t, err, author.RefusedTurn)
}

// The snapshot says why nothing can start, and which targets have no contract.
func TestPerfSnapshotOfWhatIsMissing(t *testing.T) {
	p := newPerf(t)
	in := p.input()
	in.TurnID, in.FactoryWorkflowID = "turn", "factory-orchestrator/homelab"
	gone := p.target("operator_stop")
	gone.ContractPath = "projects/old/experiment.yaml"
	in.Targets = []author.PerfTarget{gone, p.target("budget")}
	p.runs.err = errors.New("no visibility")
	res, err := p.StagePerf(t.Context(), in)
	if err != nil || !strings.Contains(res.State.Blind, "no visibility") || !slices.Equal(res.State.Gone, []string{gone.ContractPath}) || p.runs.factory != in.FactoryWorkflowID {
		t.Fatalf("state = %+v, %v", res.State, err)
	}
	if prompt := string(p.artifacts.Inputs["turn/prompt.md"]); !strings.Contains(prompt, "nothing can start: the list of the open runs failed: no visibility") {
		t.Fatalf("the prompt does not say why:\n%s", prompt)
	}
}

// A closed run of the perf orchestrator gives its end. An open run, a run of an
// operator and another run do not.
func TestPerfReadsTheEndOfAClosedRun(t *testing.T) {
	p := newPerf(t)
	run := author.ExperimentRun{RunID: "run-1", RunKey: "k", IssueKey: featureKey, ContractPath: experimenttest.ContractPath, BaselineSHA: p.lab.Baseline()}
	in := p.input()
	in.Active = &author.PerfRun{IssueKey: run.IssueKey, ContractPath: run.ContractPath, BaselineSHA: run.BaselineSHA}
	p.exps.end = &author.ExperimentEnd{Outcome: "plateau", Trials: 3}
	for name, edit := range map[string]func(*author.ExperimentRun){
		"open": func(r *author.ExperimentRun) { r.Open = true }, "of an operator": func(r *author.ExperimentRun) { r.RunKey = "" },
		"of another issue": func(r *author.ExperimentRun) { r.IssueKey = "HOME-7" }, "of another baseline": func(r *author.ExperimentRun) { r.BaselineSHA = "b" },
	} {
		other := run
		edit(&other)
		p.exps.latest = &other
		if st := p.inspect(in); st.Ended != nil || len(p.exps.ends) != 0 {
			t.Errorf("a run %s has the end %+v", name, st.Ended)
		}
	}
	p.exps.latest = &run
	if st := p.inspect(in); st.Open || st.Ended == nil || *st.Ended != *p.exps.end || !slices.Equal(p.exps.ends, []string{"run-1"}) {
		t.Fatalf("state = %+v, read %v", st, p.exps.ends)
	}
	p.exps.endErr = errors.New("no worker")
	if _, err := p.InspectPerf(t.Context(), in); err == nil {
		t.Fatal("an end that cannot be read now is lost")
	}
}

// The digest is the same until the contracts that can start change.
func TestPerfDigest(t *testing.T) {
	p := newPerf(t)
	first := p.inspect(p.input()).Digest
	p.lab.Push(map[string]string{"docs/a.md": "x\n"})
	if again := p.inspect(p.input()).Digest; again != first {
		t.Fatal("a change outside the target area changed the digest")
	}
	p.meter.Spend(perfPath, 20*usd)
	short := p.inspect(p.input()).Digest
	p.lab.Push(map[string]string{experimenttest.SpeedFile: "90\n"})
	if changed := p.inspect(p.input()).Digest; short == first || changed == short {
		t.Fatalf("digests = %s, %s, %s", first, short, changed)
	}
}

func TestPerfNeedsItsParts(t *testing.T) {
	for name, remove := range map[string]func(p *perfWorld){
		"runner": func(p *perfWorld) { p.Experiments = nil }, "meter": func(p *perfWorld) { p.Meter = nil },
		"parser": func(p *perfWorld) { p.Contracts = nil }, "quota": func(p *perfWorld) { p.Quota = nil },
	} {
		p := newPerf(t)
		remove(p)
		if _, err := p.InspectPerf(t.Context(), p.input()); err == nil {
			t.Errorf("a snapshot without its %s", name)
		}
	}
}

func TestOnlyTreasuryMovesUnitsBetweenThePools(t *testing.T) {
	p := newPortfolio(t)
	move := func(key, from, to string, units uint64) error {
		return p.TransferTreasuryPool(t.Context(), author.TreasuryTransferInput{
			Binding: "homelab", Project: "HOME", FromKey: from, ToKey: to, RequestKey: key, AmountUnits: units, WakePerf: true,
		})
	}
	refused(t, move("none", author.PerfPoolKey, author.PoolKey, usd), author.RefusedIntent) // it has no envelope
	for range 2 {                                                                           // the second one is a retry after a lost reply
		if err := move("in", author.PoolKey, author.PerfPoolKey, 40*usd); err != nil {
			t.Fatal(err)
		}
	}
	if units, err := author.PerfPoolAvailable(t.Context(), p.meter); err != nil || units != 40*usd {
		t.Fatalf("the perf pool has %d units, %v", units, err)
	}
	if err := move("out", author.PerfPoolKey, author.PoolKey, 15*usd); err != nil {
		t.Fatal(err)
	}
	refused(t, move("much", author.PerfPoolKey, author.PoolKey, 26*usd), author.RefusedBudgetEmpty)
	refused(t, move("more", author.PoolKey, author.PerfPoolKey, 76*usd), author.RefusedBudgetEmpty)
	if _, _, _, free := p.meter.Balance(featuretest.Pool); free != 75*usd {
		t.Fatalf("the pool has %d free units", free)
	}

	for _, intent := range []string{
		`{"kind": "transfer_budget", "from_key": "factory-pool", "to_key": "perf-pool", "amount_units": 5, "reason": "r"}`,
		`{"kind": "transfer_budget", "from_key": "factory-pool", "to_key": "perf-pool", "child_key": "HOME-7", "amount_units": 5, "reason": "r"}`,
		`{"kind": "transfer_budget", "from_key": "perf-pool", "to_key": "HOME-7", "amount_units": 5, "reason": "r"}`,
		`{"kind": "transfer_budget", "from_key": "HOME-7", "to_key": "perf-pool", "amount_units": 5, "reason": "r"}`,
		`{"kind": "transfer_budget", "from_key": "perf-pool", "to_key": "perf-pool", "amount_units": 5, "reason": "r"}`,
	} {
		_, err := p.ReadFactoryIntents(t.Context(), p.commitFactory(intent))
		refused(t, err, author.RefusedTurn)
	}

	in := author.PortfolioInput{
		TurnID: "turn", Binding: "homelab", Project: "HOME", Repository: "o/r", BaseRef: "main", MaxActive: 3,
	}
	if _, err := p.StagePortfolio(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	if prompt := string(p.artifacts.Inputs["turn/prompt.md"]); strings.Contains(prompt, "perf pool") || strings.Contains(prompt, "perf-pool") {
		t.Fatal("factory turn still owns the perf pool")
	}
}

func TestExperimentBudgetOfThePerfPool(t *testing.T) {
	p := newPerf(t)
	exp := author.ExperimentBudget{Pool: author.PerfPool, IssueKey: featureKey, RunID: "run", AmountUnits: 30 * usd}
	e1 := exp
	e1.Explorer, e1.AmountUnits = "e1", 10*usd
	for _, in := range []author.ExperimentBudget{exp, e1} {
		if err := p.AllocateExperimentBudget(t.Context(), in); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.TransferExplorerBudget(t.Context(), author.ExplorerBudgetTransferInput{
		Pool: author.PerfPool, IssueKey: featureKey, Explorer: "e1", RequestKey: "k", InitialAmountUnits: 10 * usd, FundedUnits: 10 * usd, AmountUnits: 5 * usd,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, free := p.meter.Balance(perfPath + "/exp=HOME-100/explorer=e1"); free != 15*usd {
		t.Fatalf("the explorer has %d units", free)
	}
	for _, in := range []author.ExperimentBudget{e1, exp} {
		if err := p.ReclaimExperimentBudget(t.Context(), in); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, _, free := p.meter.Balance(perfPath); free != 40*usd {
		t.Fatalf("the perf pool has %d units", free)
	}
	for in, want := range map[author.ExperimentBudget]string{
		exp: ".perf.exp.HOME-100", e1: ".perf.exp.HOME-100.explorer.e1", {IssueKey: featureKey, Explorer: "e1"}: ".exp.HOME-100.explorer.e1",
	} {
		if got := in.TurnSuffix(); got != want {
			t.Errorf("suffix = %q, want %q", got, want)
		}
	}
	exp.Pool = featuretest.Pool + "/feature=HOME-1"
	refused(t, p.AllocateExperimentBudget(t.Context(), exp), author.RefusedIntent)
}
