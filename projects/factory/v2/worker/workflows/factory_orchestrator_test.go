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

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author/featuretest"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

// portfolioWorld is what FactoryOrchestratorWorkflow meets outside a run. The
// real author-apply activities run in it. HOME-100 is in Todo.
type portfolioWorld struct {
	*world
	tracker   *featuretest.Tracker
	meter     *featuretest.Meter
	artifacts *featuretest.Artifacts

	brain    func(turn int, prompt string) string // the intents of a turn
	quota    int
	peers    []author.AreaPeer
	turns    int
	history  int                            // events
	features map[string]author.FeatureStart // open runs
	waits    map[string]author.FeatureRunStatus
	input    workflows.FactoryOrchestratorInput // of play
	items    map[string]author.WorkItemStart
	grants   []workflows.FeatureBudgetGrant
	stopped  []string
	updates  int
}

type portfolioRunner struct {
	worldRunner
	p *portfolioWorld
}

func (r *portfolioRunner) AwaitTurnCommit(ctx context.Context, in activities.AwaitTurnCommitInput) (activities.AwaitTurnCommitResult, error) {
	res, err := r.worldRunner.AwaitTurnCommit(ctx, in)
	if err != nil {
		return res, err
	}
	r.p.turns++
	prompt := string(r.p.artifacts.Inputs[in.TurnID+"/"+activities.RequestDir(in.Request)+"prompt.md"])
	text := fmt.Sprintf(`{"schema": %q, "summary": "s", "intents": [%s]}`, author.FactoryIntentsSchema, r.p.brain(r.p.turns, prompt))
	if res.Resident {
		res.ManifestSHA256 = r.p.artifacts.CommitWake(in.Request, in.TurnID, author.FactoryOrchestratorRole, text)
	} else {
		res.ManifestSHA256 = r.p.artifacts.Commit(in.TurnID, author.FactoryOrchestratorRole, text)
	}
	return res, nil
}

func newPortfolioWorld(t *testing.T) *portfolioWorld {
	p := &portfolioWorld{
		world: newWorld(t), meter: featuretest.NewMeter(poolUnits), artifacts: featuretest.NewArtifacts(), quota: 10,
		features: map[string]author.FeatureStart{}, items: map[string]author.WorkItemStart{}, waits: map[string]author.FeatureRunStatus{},
		tracker: featuretest.NewTracker(t, featuretest.Issue{ID: featID, Title: "Top", Priority: "medium"}),
	}
	p.resident = true
	p.commit = func(string) error { return nil }
	p.begin = func(in activities.ReserveGrantInput) {
		if in.Role != author.FactoryOrchestratorRole || !in.Assignment.Interactive || in.Atespace != "factory-r-homelab-factory-orchestrator" || in.Pool != "orchestrator-v2" {
			p.broken("the grant is %+v", in)
		}
		if in.ActorTemplate != "factory-orchestrator-v2-r5" || in.Assignment.CLI != "claude" || !slices.Equal(in.ModelAllowlist, []string{in.Assignment.Model}) || in.Assignment.Model != "claude-opus-5-6" {
			p.broken("the grant has the template %q, the CLI %q and the models %q", in.ActorTemplate, in.Assignment.CLI, in.ModelAllowlist)
		}
	}
	p.runner = &portfolioRunner{worldRunner{p.world}, p}
	p.brain = func(int, string) string { return "" }
	return p
}

func (p *portfolioWorld) StartFeature(_ context.Context, in author.FeatureStart) (bool, error) {
	p.features[in.IssueKey] = in
	return true, nil
}

func (p *portfolioWorld) FeatureRunning(_ context.Context, _, _, key string) (bool, error) {
	_, ok := p.features[key]
	return ok, nil
}

func (p *portfolioWorld) FeatureStatus(_ context.Context, _, _, key string) (author.FeatureRunStatus, error) {
	out := p.waits[key]
	_, out.Open = p.features[key]
	return out, nil
}

func (p *portfolioWorld) StartWorkItem(_ context.Context, in author.WorkItemStart) (bool, error) {
	p.items[in.IssueKey] = in
	return true, nil
}

func (p *portfolioWorld) StopWorkItem(_ context.Context, _, _, key, _, _ string) error {
	p.stopped = append(p.stopped, "item "+key)
	delete(p.items, key)
	return nil
}

func (p *portfolioWorld) StopFeature(_ context.Context, _, _, key, _, _ string) error {
	p.stopped = append(p.stopped, "feature "+key)
	delete(p.features, key)
	return nil
}

func (p *portfolioWorld) WorkItemRunning(_ context.Context, _, _, key string) (bool, error) {
	_, ok := p.items[key]
	return ok, nil
}

func (p *portfolioWorld) QuotaPressure(context.Context) (map[string]author.QuotaPressure, error) {
	return map[string]author.QuotaPressure{"codex": {MaxUsedPercent: &p.quota}}, nil
}

func (p *portfolioWorld) AreaPeers(context.Context) ([]author.AreaPeer, error) { return p.peers, nil }

func (p *portfolioWorld) start(in workflows.FactoryOrchestratorInput) error {
	in.Binding, in.Project, in.BudgetEnabled, in.AllowedOperators = "homelab", "HOME", true, []string{"jomcgi"}
	env := p.newEnv(func(string, int) {})
	env.RegisterWorkflow(workflows.FactoryOrchestratorWorkflow)
	env.RegisterActivity(&author.AuthorApplyActivities{
		Meter: p.meter, Artifacts: p.artifacts, WorkItems: p, Features: p, Quota: p, Peers: p,
		Tracker: &author.ItsaplanClient{BaseURL: p.tracker.URL, APIKey: "key"},
	})
	env.SetCurrentHistoryLength(p.history)
	env.OnSignalExternalWorkflow(mock.Anything, mock.Anything, "", workflows.SignalFeatureBudgetGranted, mock.Anything).Return(
		func(_, _, _, _ string, arg any) error {
			p.grants = append(p.grants, arg.(workflows.FeatureBudgetGrant))
			return nil
		}).Maybe()
	return p.runs(workflows.FactoryOrchestratorWorkflow, in)
}

// play runs the singleton until the stop signal at the time end.
func (p *portfolioWorld) play(t *testing.T, end time.Duration, setup func()) workflows.FactoryOrchestratorResult {
	t.Helper()
	defer p.check(t)
	newRun := p.onStart
	first := true
	p.onStart = func(name string, nth, attempt int) {
		if first {
			first = false
			p.at(end, func() {
				p.env.SignalWorkflow(workflows.SignalFactoryStop, workflows.FactoryStopSignal{RequestedBy: "jomcgi", Reason: "end"})
			})
			if setup != nil {
				setup()
			}
		}
		if newRun != nil {
			newRun(name, nth, attempt)
		}
	}
	if err := p.start(p.input); err != nil {
		t.Fatalf("the singleton failed: %v\n%s", err, strings.Join(p.trace, "\n"))
	}
	var res workflows.FactoryOrchestratorResult
	if err := p.env.GetWorkflowResult(&res); err != nil || res.Reason != "end" {
		t.Fatalf("result = %+v, %v", res, err)
	}
	if len(p.actors) != 0 {
		t.Errorf("actors = %v", p.actors)
	}
	return res
}

func (p *portfolioWorld) at(d time.Duration, step func()) {
	p.env.RegisterDelayedCallback(step, d+500*time.Millisecond)
}

func (p *portfolioWorld) status() workflows.FactoryOrchestratorStatus {
	var out workflows.FactoryOrchestratorStatus
	value, err := p.env.QueryWorkflow(workflows.QueryFactoryStatus)
	if err == nil {
		err = value.Get(&out)
	}
	if err != nil {
		p.broken("status: %v", err)
	}
	return out
}

func (p *portfolioWorld) steer(id string, in workflows.HumanSteerUpdate) *updateAnswer {
	u := &updateAnswer{}
	p.env.UpdateWorkflow(workflows.UpdateFactorySteer, id, u, in)
	return u
}

func startIntent(kind, key, area string) string {
	return fmt.Sprintf(`{"kind": %q, "issue_key": %q, "areas": [%q], "reason": "r"}`, kind, key, area)
}

func poolTransfer(units uint64) string {
	return fmt.Sprintf(`{"kind": "transfer_budget", "from_key": "factory-pool", "to_key": %q, "amount_units": %d, "reason": "r"}`, featKey, units)
}

func escalation(units uint64) workflows.BudgetEscalationSignal {
	return workflows.BudgetEscalationSignal{
		RequestKey: "ask-1", WorkflowID: workflows.FeatureWorkflowID("homelab", "HOME", featKey), FeatureKey: featKey,
		Kind: workflows.EscalateFeatureBudget, AmountUnits: units, Reason: "the envelope is empty",
	}
}

func TestFactoryActiveLimit(t *testing.T) {
	for name, tc := range map[string]struct {
		older       string
		limit, want int
	}{
		"default":        {"", 0, 6},
		"older history":  {"factory-orchestrator-max-active", 0, 4},
		"explicit limit": {"", 4, 4},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPortfolioWorld(t)
			p.older, p.input.MaxActive = tc.older, tc.limit
			intents := p.addItems(7)
			p.brain = func(int, string) string { return intents }
			p.play(t, 30*time.Minute, nil)
			if len(p.items) != tc.want || p.started["StartPortfolioIssue"] != tc.want {
				t.Fatalf("started %d items in %d calls, want %d", len(p.items), p.started["StartPortfolioIssue"], tc.want)
			}
		})
	}
}

// configure gives each call its own update ID, so only the workflow can find a
// repeated key.
func (p *portfolioWorld) configure(in workflows.FactoryConfigUpdate) *updateAnswer {
	u := &updateAnswer{}
	p.updates++
	p.env.UpdateWorkflow(workflows.UpdateFactoryConfig, fmt.Sprint("config-", p.updates), u, in)
	return u
}

// addItems puts n more issues into Todo and gives the intents that start them.
func (p *portfolioWorld) addItems(n int) string {
	var intents []string
	for i := range n {
		area := fmt.Sprintf("projects/area%d", i)
		issue := p.tracker.Add(featuretest.Issue{Title: area, Description: "area:" + area})
		intents = append(intents, startIntent("start_work_item", issue.Key(), area))
	}
	return strings.Join(intents, ",")
}

// renew runs the singleton until it continues as new, and gives its next input.
func (p *portfolioWorld) renew(t *testing.T, in workflows.FactoryOrchestratorInput, setup func()) workflows.FactoryOrchestratorInput {
	t.Helper()
	defer p.check(t)
	old, first := p.onStart, true
	defer func() { p.onStart = old }()
	p.onStart = func(string, int, int) {
		if first {
			first = false
			setup()
		}
	}
	err := p.start(in)
	var next *workflow.ContinueAsNewError
	if !errors.As(err, &next) {
		t.Fatalf("error = %v, want ContinueAsNew", err)
	}
	var out workflows.FactoryOrchestratorInput
	if err := json.Unmarshal(next.Input.Payloads[0].Data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// A singleton with the stored limit 4 gets the default of a new worker, and starts
// more work at once.
func TestFactoryTakesANewLimitWhileItRuns(t *testing.T) {
	p := newPortfolioWorld(t)
	intents := p.addItems(8)
	p.brain = func(int, string) string { return intents }
	p.input = p.renew(t, workflows.FactoryOrchestratorInput{MaxActive: 4}, func() {
		p.at(10*time.Minute, func() {
			s := p.status()
			if len(p.items) != 4 || s.MaxActive != 4 || s.MaxActivePinned || s.Metrics.EffectiveMaxActive != 4 {
				p.broken("%d items, status = %+v", len(p.items), s)
			}
			p.configure(workflows.FactoryConfigUpdate{
				Operator: workflows.FactoryConfigReconciler, IdempotencyKey: "sync", ExpectedRevision: &s.Revision, MaxActive: workflows.DefaultFactoryMaxActive,
			})
		})
	})
	if in := p.input; in.MaxActive != 6 || in.MaxActivePinned || in.Revision != 1 || !in.Due {
		t.Fatalf("next input = %+v", in)
	}
	p.play(t, 10*time.Minute, func() {
		p.at(5*time.Minute, func() {
			if s := p.status(); len(p.items) != 6 || s.MaxActive != 6 || s.Metrics.EffectiveMaxActive != 6 {
				p.broken("%d items after the update, status = %+v", len(p.items), s)
			}
		})
	})
}

func TestFactoryConfigUpdate(t *testing.T) {
	p := newPortfolioWorld(t)
	stale := 7
	var denied []*updateAnswer
	config := func(operator, key string, limit int) workflows.FactoryConfigUpdate {
		return workflows.FactoryConfigUpdate{Operator: operator, IdempotencyKey: key, MaxActive: limit}
	}
	state := workflows.FactoryOrchestratorInput{Heartbeat: 10 * time.Hour}
	// Each accepted update ends the run, and the next run has its settings.
	step := func(update workflows.FactoryConfigUpdate, limit int, pinned bool, revision int) workflows.FeatureUpdateAck {
		t.Helper()
		var answer *updateAnswer
		state = p.renew(t, state, func() {
			p.at(10*time.Minute, func() { answer = p.configure(update) })
		})
		if state.MaxActive != limit || state.MaxActivePinned != pinned || state.Revision != revision {
			t.Fatalf("limit %d, pinned %t, revision %d after %+v", state.MaxActive, state.MaxActivePinned, state.Revision, update)
		}
		ack, ok := answer.ack.(workflows.FeatureUpdateAck)
		if !ok || !ack.Accepted || ack.Revision != revision {
			t.Fatalf("answer = %+v", answer)
		}
		return ack
	}
	state = p.renew(t, state, func() {
		p.at(10*time.Minute, func() {
			for _, in := range []workflows.FactoryConfigUpdate{
				config("mallory", "a", 5),
				config("", "b", 5),
				config("jomcgi", "", 5),
				config("jomcgi", "c", 0),
				config("jomcgi", "d", -1),
				config("jomcgi", "e", 9),
				{Operator: "jomcgi", IdempotencyKey: "f", Heartbeat: time.Second},
				{Operator: "jomcgi", IdempotencyKey: "g", Heartbeat: -time.Hour},
				{Operator: "jomcgi", IdempotencyKey: "h", MaxActive: 5, ExpectedRevision: &stale},
				{Operator: "jomcgi", IdempotencyKey: "i", MaxActive: 5, UnpinMaxActive: true},
				{Operator: workflows.FactoryConfigReconciler, IdempotencyKey: "j", UnpinMaxActive: true},
			} {
				denied = append(denied, p.configure(in))
			}
		})
		p.at(20*time.Minute, func() {
			if s := p.status(); s.MaxActive != 6 || s.MaxActivePinned || s.Revision != 0 || s.Heartbeat != 10*time.Hour {
				p.broken("a refused update changed the status: %+v", s)
			}
			p.configure(config("jomcgi", "pin", 3))
		})
	})
	for i, u := range denied {
		if u.refused == nil {
			t.Errorf("update %d passed", i)
		}
	}
	if state.MaxActive != 3 || !state.MaxActivePinned || state.Revision != 1 || state.Due {
		t.Fatalf("state = %+v", state)
	}
	if ack := step(config("jomcgi", "pin", 8), 3, true, 1); !ack.Replayed {
		t.Fatalf("a second call with the same key gives %+v", ack)
	}
	step(config(workflows.FactoryConfigReconciler, "sync", 6), 3, true, 2) // the pin stays
	step(workflows.FactoryConfigUpdate{Operator: "jomcgi", IdempotencyKey: "unpin", UnpinMaxActive: true, Heartbeat: 30 * time.Minute}, 6, false, 3)
	if state.Heartbeat != 30*time.Minute || state.NextWake.Sub(p.env.Now()) > 30*time.Minute || !state.Due {
		t.Fatalf("state = %+v at %s", state, p.env.Now())
	}
	step(config(workflows.FactoryConfigReconciler, "sync-2", 5), 5, false, 4)
}

// A new limit during a turn does not discard the result of the turn, but the lower
// limit holds for its starts.
func TestFactoryConfigUpdateKeepsAnOpenTurn(t *testing.T) {
	p := newPortfolioWorld(t)
	intents := p.addItems(5)
	p.brain = func(int, string) string {
		p.configure(workflows.FactoryConfigUpdate{Operator: "jomcgi", IdempotencyKey: "pin", MaxActive: 2})
		return intents
	}
	state := p.renew(t, workflows.FactoryOrchestratorInput{}, func() {})
	if p.turns != 1 || len(p.items) != 2 || state.MaxActive != 2 || len(state.Active) != 2 || state.Resident == nil {
		t.Fatalf("%d turns, %d items, state = %+v", p.turns, len(p.items), state)
	}
}

// The limit follows the quota in the two directions, with no change of the
// configured one.
func TestFactoryLimitFollowsTheQuota(t *testing.T) {
	p := newPortfolioWorld(t)
	p.quota = 50
	intents := p.addItems(8)
	p.brain = func(int, string) string { return intents }
	p.play(t, 90*time.Minute, func() {
		p.at(30*time.Minute, func() {
			if s := p.status(); len(p.items) != 4 || s.MaxActive != 6 || s.Metrics.EffectiveMaxActive != 4 {
				p.broken("%d items at 50%%, status = %+v", len(p.items), s)
			}
			p.quota = 13
		})
	})
	if len(p.items) != 6 {
		t.Fatalf("%d items at 13%%, want 6", len(p.items))
	}
}

func TestFactoryStartsAFeatureAndAFastPathItem(t *testing.T) {
	p := newPortfolioWorld(t)
	small := p.tracker.Add(featuretest.Issue{Title: "Small"})
	p.tracker.Add(featuretest.Issue{Title: "Later", Column: featuretest.Backlog})
	p.brain = func(int, string) string {
		return startIntent("start_feature", featKey, "projects/a") + "," + startIntent("start_work_item", small.Key(), "projects/b")
	}
	p.play(t, 90*time.Minute, func() {
		p.at(30*time.Minute, func() {
			s := p.status()
			if s.Wakes != 1 || s.TurnSequence != 1 || len(s.Active) != 2 || !strings.HasPrefix(s.LastDecision, "2 of 2 intents applied") || s.Metrics.Todo != 2 {
				p.broken("status = %+v", s)
			}
		})
	})
	if in := p.features[featKey]; in.FactoryWorkflowID == "" || in.BudgetUnits != author.FeatureBudgetMicros {
		t.Fatalf("feature = %+v", in)
	}
	if in := p.items[small.Key()]; in.FeatureKey != "" || in.BudgetRunID == "" || len(p.features) != 1 {
		t.Fatalf("item = %+v, features = %v", in, p.features)
	}
	// Both runs are open at the heartbeat, so no second turn starts.
	if p.turns != 1 || p.started["InspectPortfolio"] != 2 {
		t.Fatalf("%d turns, %d snapshots", p.turns, p.started["InspectPortfolio"])
	}
}

// The factory orchestrator cancels only an open run of its portfolio, and an
// abort goes to the orchestrator of a feature.
func TestFactoryCancelsItsOpenRuns(t *testing.T) {
	p := newPortfolioWorld(t)
	small := p.tracker.Add(featuretest.Issue{Title: "Small"})
	idle := p.tracker.Add(featuretest.Issue{Title: "Idle"})
	featureRun := workflows.FeatureWorkflowID("homelab", "HOME", featKey)
	p.artifacts.Turns[featureRun] = author.ChildTurn{TurnID: "turn"}
	p.brain = func(turn int, prompt string) string {
		switch turn {
		case 1:
			return startIntent("start_feature", featKey, "projects/a") + "," + startIntent("start_work_item", small.Key(), "projects/b")
		case 2:
			return cancel(featKey, "abort_turn") + "," + cancel(small.Key(), "hard_stop") + "," + cancel(idle.Key(), "hard_stop")
		}
		if !strings.Contains(prompt, idle.Key()+" is not a child of the factory orchestrator") {
			p.broken("the next turn does not know the refusal")
		}
		return cancel(featKey, "hard_stop")
	}
	steer := func(key string) {
		p.steer(key, workflows.HumanSteerUpdate{Operator: "jomcgi", IdempotencyKey: key, Instructions: "The goal changed."})
	}
	p.play(t, 50*time.Minute, func() {
		p.at(10*time.Minute, func() { steer("one") })
		p.at(20*time.Minute, func() {
			if s := p.status(); !strings.HasPrefix(s.LastDecision, "2 of 3 intents applied") {
				p.broken("status = %+v", s)
			}
			steer("two")
		})
	})
	if want := []string{"item " + small.Key(), "feature " + featKey}; !slices.Equal(p.stopped, want) || p.artifacts.Turns[featureRun].AbortGeneration != 1 {
		t.Fatalf("stopped = %v, want %v, turns = %v", p.stopped, want, p.artifacts.Turns)
	}
}

// A hard stop of a feature also drops its open budget escalation, so the same
// wake does not give the ask of a stopped feature to a person.
func TestFactoryHardStopDropsTheEscalationOfAFeature(t *testing.T) {
	p := newPortfolioWorld(t)
	p.brain = func(turn int, _ string) string {
		switch turn {
		case 1:
			return startIntent("start_feature", featKey, "projects/a")
		case 2:
			p.after(10*time.Minute, func() {
				if s := p.status(); len(s.Escalations) != 1 {
					p.broken("the second turn answers nothing, escalations = %+v", s.Escalations)
				}
			})
			return ""
		case 3:
			p.after(10*time.Minute, func() {
				if s := p.status(); len(s.Escalations) != 0 {
					p.broken("the escalation outlived its feature: %+v", s.Escalations)
				}
			})
			return cancel(featKey, "hard_stop")
		}
		return ""
	}
	p.play(t, 4*time.Hour, func() {
		p.at(10*time.Minute, func() { p.env.SignalWorkflow(workflows.SignalFactoryBudgetEscalation, escalation(20*featUnit)) })
	})
	if want := []string{"feature " + featKey}; !slices.Equal(p.stopped, want) {
		t.Fatalf("stopped = %v, want %v", p.stopped, want)
	}
	if issue := p.tracker.Get(featID); len(issue.Comments) != 0 || len(p.grants) != 0 {
		t.Fatalf("a person got the ask of a stopped feature: %+v, grants = %+v", issue, p.grants)
	}
}

// When an operator steer names an open issue to stop, steer() forgets its
// attempts entry before the turn emits cancel_work_item. cancelRun still marks
// the issue Stopped so the factory does not fund and restart it on the next wake.
func TestFactorySteeredHardStopStaysStopped(t *testing.T) {
	p := newPortfolioWorld(t)
	small := p.tracker.Add(featuretest.Issue{Title: "Small"})
	p.brain = func(turn int, prompt string) string {
		switch turn {
		case 1:
			return startIntent("start_work_item", small.Key(), "projects/b")
		case 2:
			return cancel(small.Key(), "hard_stop")
		default:
			return startIntent("start_work_item", small.Key(), "projects/b")
		}
	}
	p.play(t, 50*time.Minute, func() {
		p.at(10*time.Minute, func() {
			p.steer("stop-small", workflows.HumanSteerUpdate{
				Operator:       "jomcgi",
				IdempotencyKey: "stop-small",
				Instructions:   small.Key() + " is useless now, stop it.",
			})
		})
		p.at(20*time.Minute, func() {
			p.env.SignalWorkflow(workflows.SignalFactoryWorkItemCompleted, workflows.WorkItemCompletedSignal{
				IssueKey: small.Key(),
				Outcome:  author.OutcomeStopped,
			})
		})
		p.at(30*time.Minute, func() {
			p.steer("wake-only", workflows.HumanSteerUpdate{
				Operator:       "jomcgi",
				IdempotencyKey: "wake-only",
				Instructions:   "Check the portfolio.",
			})
		})
	})
	if len(p.stopped) != 1 || p.stopped[0] != "item "+small.Key() {
		t.Fatalf("stopped = %v, want [item %s]", p.stopped, small.Key())
	}
	if p.started["StartPortfolioIssue"] != 1 {
		t.Fatalf("StartPortfolioIssue ran %d times, want 1 (must not restart stopped issue)", p.started["StartPortfolioIssue"])
	}
	st := p.status()
	found := false
	for _, a := range st.Attempts {
		if a.IssueKey == small.Key() && a.Stopped {
			found = true
		}
	}
	if !found {
		t.Fatalf("attempts = %+v, want %s marked Stopped", st.Attempts, small.Key())
	}
}

func TestFactoryNeverStartsBacklogOrSubIssues(t *testing.T) {
	p := newPortfolioWorld(t)
	later := p.tracker.Add(featuretest.Issue{Title: "Later", Column: featuretest.Backlog})
	child := p.tracker.Add(featuretest.Issue{Title: "Child", Parent: featID})
	p.brain = func(turn int, prompt string) string {
		if turn == 1 {
			return startIntent("start_feature", later.Key(), "projects/a") + "," + startIntent("start_work_item", child.Key(), "projects/b")
		}
		if !strings.Contains(prompt, later.Key()+" is not in Todo") || !strings.Contains(prompt, child.Key()+" is a sub-issue") {
			p.broken("the next turn does not know the refusals")
		}
		return ""
	}
	p.play(t, 90*time.Minute, nil)
	if len(p.features)+len(p.items) != 0 || p.turns != 2 {
		t.Fatalf("features = %v, items = %v, turns = %d", p.features, p.items, p.turns)
	}
}

func TestFactoryWaitsForQuotaAndAreas(t *testing.T) {
	p := newPortfolioWorld(t)
	p.tracker.Edit(featID, func(i *featuretest.Issue) { i.Description = "area:projects/a" })
	p.quota = 70
	p.brain = func(int, string) string { return startIntent("start_feature", featKey, "projects/a") }
	p.play(t, 5*time.Hour, func() {
		p.after(90*time.Minute, func() {
			if p.turns != 0 {
				p.broken("a turn ran at 70%% quota")
			}
			p.quota, p.peers = 10, []author.AreaPeer{{Area: "projects/a", Owner: "a session"}}
		})
		p.after(150*time.Minute, func() {
			if p.turns != 0 {
				p.broken("a turn ran while the area was busy")
			}
			p.peers = nil
		})
	})
	if p.turns != 1 || len(p.features) != 1 {
		t.Fatalf("%d turns, features = %v", p.turns, p.features)
	}
}

func TestFactoryGrantsBudgetFromThePool(t *testing.T) {
	p := newPortfolioWorld(t)
	p.features[featKey] = author.FeatureStart{IssueKey: featKey}
	p.brain = func(int, string) string { return poolTransfer(20 * featUnit) }
	p.play(t, 50*time.Minute, func() {
		p.at(10*time.Minute, func() { p.env.SignalWorkflow(workflows.SignalFactoryBudgetEscalation, escalation(20*featUnit)) })
		p.at(20*time.Minute, func() {
			if s := p.status(); len(s.Escalations) != 0 || s.Wakes != 2 {
				p.broken("status = %+v", s)
			}
		})
	})
	if _, _, _, free := p.meter.Balance(featPath); free != 20*featUnit {
		t.Fatalf("the feature has %d free units", free)
	}
	want := workflows.FeatureBudgetGrant{RequestKey: "ask-1", AmountUnits: 20 * featUnit, Reason: "r"}
	if len(p.grants) != 1 || p.grants[0] != want {
		t.Fatalf("grants = %+v", p.grants)
	}
}

func TestFactoryAsksAPersonWhenThePoolIsEmpty(t *testing.T) {
	p := newPortfolioWorld(t)
	p.meter.Spend(featuretest.Pool, 95*featUnit)
	p.features[featKey] = author.FeatureStart{IssueKey: featKey}
	p.brain = func(int, string) string { return poolTransfer(20 * featUnit) }
	p.play(t, 3*time.Hour, func() {
		p.at(10*time.Minute, func() { p.env.SignalWorkflow(workflows.SignalFactoryBudgetEscalation, escalation(20*featUnit)) })
	})
	issue := p.tracker.Get(featID)
	if len(issue.Comments) != 1 || !strings.Contains(issue.Comments[0], "$20.00 more") || issue.Assignee != featuretest.Joe {
		t.Fatalf("feature = %+v", issue)
	}
	if len(p.grants) != 1 || p.grants[0].AmountUnits != 0 || p.grants[0].Marks == nil || !p.grants[0].Marks.Labelled {
		t.Fatalf("grants = %+v", p.grants)
	}
	if _, _, _, free := p.meter.Balance(featuretest.Pool); free != 5*featUnit || p.turns != 1 {
		t.Fatalf("the pool has %d free units after %d turns", free, p.turns)
	}
}

func TestFactoryAsksAPersonAboutAnOldEscalation(t *testing.T) {
	p := newPortfolioWorld(t)
	p.features[featKey] = author.FeatureStart{IssueKey: featKey}
	p.play(t, 3*time.Hour, func() {
		p.at(10*time.Minute, func() { p.env.SignalWorkflow(workflows.SignalFactoryBudgetEscalation, escalation(20*featUnit)) })
	})
	// The first turn answers nothing, and the second wake gives it to a person.
	if issue := p.tracker.Get(featID); len(issue.Comments) != 1 || p.turns != 2 || len(p.grants) != 1 {
		t.Fatalf("feature = %+v, turns = %d, grants = %+v", issue, p.turns, p.grants)
	}
}

func TestFactoryStopHandsOverItsEscalations(t *testing.T) {
	p := newPortfolioWorld(t)
	p.features[featKey] = author.FeatureStart{IssueKey: featKey}
	p.play(t, 20*time.Minute, func() {
		p.at(10*time.Minute, func() { p.env.SignalWorkflow(workflows.SignalFactoryBudgetEscalation, escalation(20*featUnit)) })
	})
	if issue := p.tracker.Get(featID); len(issue.Comments) != 1 || len(p.features) != 1 {
		t.Fatalf("feature = %+v, open = %v", issue, p.features)
	}
}

func TestFactoryGivesAFailingIssueToAPerson(t *testing.T) {
	p := newPortfolioWorld(t)
	p.brain = func(int, string) string {
		p.after(10*time.Minute, func() {
			delete(p.items, featKey)
			p.env.SignalWorkflow(workflows.SignalFactoryWorkItemCompleted, workflows.WorkItemCompletedSignal{
				IssueKey: featKey, Outcome: author.OutcomeAbandoned, SettledUnits: 2 * featUnit,
			})
		})
		return startIntent("start_work_item", featKey, "projects/a")
	}
	p.play(t, 4*time.Hour, func() {
		p.at(3*time.Hour, func() {
			if s := p.status(); s.Outcomes.LostPRs != 3 || s.Outcomes.AbandonRatio != 1 || len(s.Attempts) != 0 {
				p.broken("status = %+v", s)
			}
		})
	})
	if issue := p.tracker.Get(featID); p.turns != 3 || len(issue.Comments) != 1 || issue.Assignee != featuretest.Joe {
		t.Fatalf("%d turns, issue = %+v", p.turns, issue)
	}
}

func TestFactoryDoesNotRestartWhatAnOperatorStopped(t *testing.T) {
	p := newPortfolioWorld(t)
	p.brain = func(int, string) string { return startIntent("start_feature", featKey, "projects/a") }
	p.play(t, 5*time.Hour, func() {
		p.after(10*time.Minute, func() {
			delete(p.features, featKey)
			p.env.SignalWorkflow(workflows.SignalFactoryFeatureCompleted, workflows.FeatureCompletedSignal{FeatureKey: featKey, Outcome: author.OutcomeStopped})
		})
		p.at(3*time.Hour, func() {
			if p.turns != 1 {
				p.broken("%d turns before the steer", p.turns)
			}
			p.steer("u", workflows.HumanSteerUpdate{Operator: "jomcgi", IdempotencyKey: "k", Instructions: "Run " + featKey + " again."})
		})
	})
	if p.turns != 2 || len(p.features) != 1 {
		t.Fatalf("%d turns, features = %v", p.turns, p.features)
	}
}

func TestFactorySteerNeedsAnOperator(t *testing.T) {
	p := newPortfolioWorld(t)
	p.tracker.Edit(featID, func(i *featuretest.Issue) { i.Column = featuretest.Backlog })
	p.brain = func(_ int, prompt string) string {
		if !strings.Contains(prompt, "Look at the docs.") {
			p.broken("the turn does not know the instruction")
		}
		return ""
	}
	one := 1
	bad := map[string]*updateAnswer{}
	p.play(t, 50*time.Minute, func() {
		p.at(10*time.Minute, func() {
			for name, in := range map[string]workflows.HumanSteerUpdate{
				"another person": {Operator: "mallory", IdempotencyKey: "x", Instructions: "i"},
				"no key":         {Operator: "jomcgi", Instructions: "i"},
				"no text":        {Operator: "jomcgi", IdempotencyKey: "x"},
				"unknown action": {Operator: "jomcgi", IdempotencyKey: "x", Action: "start"},
				"old revision":   {Operator: "jomcgi", IdempotencyKey: "x", Instructions: "i", ExpectedRevision: &one},
			} {
				bad[name] = p.steer(name, in)
			}
			good := workflows.HumanSteerUpdate{Operator: "jomcgi", IdempotencyKey: "k", Instructions: "Look at the docs."}
			p.steer("good", good)
			p.steer("again", good)
		})
		p.at(20*time.Minute, func() {
			if s := p.status(); s.Revision != 1 || s.Wakes != 2 {
				p.broken("status = %+v", s)
			}
		})
	})
	if p.turns != 1 || len(bad) != 5 {
		t.Fatalf("%d turns", p.turns)
	}
	for name, u := range bad {
		if u.refused == nil {
			t.Errorf("%s: the update was accepted", name)
		}
	}
}

func TestFactoryLivesThroughAnOutage(t *testing.T) {
	p := newPortfolioWorld(t)
	p.commit = func(string) error {
		if p.turns == 0 && len(p.ends) < 2 {
			return errDown
		}
		return nil
	}
	p.brain = func(int, string) string { return startIntent("start_feature", featKey, "projects/a") }
	res := p.play(t, 50*time.Minute, nil)
	if res.Wakes < 2 || len(p.features) != 1 {
		t.Fatalf("result = %+v, features = %v", res, p.features)
	}
}

func TestFactoryContinuesAsNewWithItsState(t *testing.T) {
	p := newPortfolioWorld(t)
	p.history = 40
	day := author.OutcomeDay{Day: p.clock.Format(time.DateOnly), Merged: 2, PRUnits: 6 * featUnit}
	in := workflows.FactoryOrchestratorInput{MaxHistoryEvents: 40, Days: []author.OutcomeDay{day}, Notes: strings.Repeat("n", 1000), LastSteerKey: "k", Revision: 3}
	for i := range 8 {
		run := author.PortfolioRun{IssueKey: fmt.Sprintf("HOME-%d", 200+i), Kind: author.OutcomeFeature}
		for a := range 4 {
			run.Areas = append(run.Areas, fmt.Sprintf("projects/%s-%d", strings.Repeat("a", 60), a))
		}
		in.Active = append(in.Active, run)
		ask := workflows.FactoryEscalation{RequestKey: strings.Repeat("k", 60), WorkflowID: "feature/homelab/HOME/" + run.IssueKey, Kind: workflows.EscalateChildCap}
		ask.FeatureKey, ask.Reason = run.IssueKey, strings.Repeat("é", 100)
		in.Escalations = append(in.Escalations, ask)
	}
	for i := range 24 {
		in.Attempts = append(in.Attempts, workflows.FactoryAttempts{IssueKey: fmt.Sprintf("HOME-%d", 300+i), Count: 1})
	}
	for i := range 13 {
		in.Days = append([]author.OutcomeDay{{
			Day: p.clock.AddDate(0, 0, -1-i).Format(time.DateOnly), Merged: 10, LostPRs: 10, ReviewRounds: 10, Done: 10, LostFeatures: 10, FirstPass: 10,
			PRUnits: 1e9, LostPRUnits: 1e9, FeatureUnits: 1e9,
		}}, in.Days...)
	}
	err := p.start(in)
	var next *workflow.ContinueAsNewError
	if !errors.As(err, &next) {
		t.Fatalf("error = %v, want ContinueAsNew", err)
	}
	var out workflows.FactoryOrchestratorInput
	if err := json.Unmarshal(next.Input.Payloads[0].Data, &out); err != nil {
		t.Fatal(err)
	}
	if size := len(next.Input.Payloads[0].Data); size > 13<<10 {
		t.Errorf("the state has %d bytes", size)
	}
	if out.RunID == "" || out.NextWake.IsZero() || out.Revision != 3 || out.LastSteerKey != "k" || len(out.Active) != 8 || len(out.Escalations) != 8 ||
		len(out.Attempts) != 24 || !slices.Equal(out.Days, in.Days) || out.Notes == "" {
		t.Fatalf("state = %+v", out)
	}
	p.check(t)
}

// The actor of the singleton stays parked between heartbeats and through
// ContinueAsNew. Only the stop ends it.
func TestFactoryParksItsActorAcrossRuns(t *testing.T) {
	p := newPortfolioWorld(t)
	defer p.check(t)
	var actor []string
	p.brain = func(turn int, prompt string) string {
		if !strings.Contains(prompt, "# Factory Orchestrator") {
			p.broken("turn %d has no task", turn)
		}
		p.after(10*time.Minute, func() { // between two heartbeats
			if now := p.parked(); len(now) != 1 || (actor != nil && now[0] != actor[0]) {
				p.broken("the actors after turn %d are %v, want %v", turn, now, actor)
			}
			actor = p.parked()
			// The next heartbeat has something new to decide.
			p.tracker.Edit(featID, func(i *featuretest.Issue) { i.Description = fmt.Sprintf("After turn %d.", turn) })
			switch turn {
			case 2, 3:
				p.env.SetCurrentHistoryLength(1 << 20)
			case 4:
				p.env.SignalWorkflow(workflows.SignalFactoryStop, workflows.FactoryStopSignal{RequestedBy: "jomcgi", Reason: "end"})
			}
		})
		return ""
	}
	in := workflows.FactoryOrchestratorInput{}
	for run := 1; run <= 2; run++ {
		err := p.start(in)
		var next *workflow.ContinueAsNewError
		if !errors.As(err, &next) {
			t.Fatalf("run %d: error = %v, want ContinueAsNew", run, err)
		}
		in = workflows.FactoryOrchestratorInput{}
		if err := json.Unmarshal(next.Input.Payloads[0].Data, &in); err != nil {
			t.Fatal(err)
		}
		if in.Resident == nil || in.Resident.ActorName != actor[0] || in.Resident.ActorUID != "uid-"+actor[0] ||
			in.LastFingerprint == "" || in.Resident.Request != run+1 || p.world.grants[in.Resident.TurnID] != "active" {
			t.Fatalf("run %d carries %+v, and the actor is %v", run, in.Resident, actor)
		}
		if p.started["DeleteActor"]+p.started["RevokeGrant"] != 0 {
			t.Fatalf("run %d: %s", run, p.lifecycle())
		}
	}
	if err := p.start(in); err != nil {
		t.Fatal(err)
	}
	if got := p.lifecycle(); got != oneActor || len(p.requests) != 4 || p.requests[3] != actor[0]+"#4" || len(p.actors) != 0 {
		t.Fatalf("%s, requests = %v, actors = %v", got, p.requests, p.actors)
	}
}

// A grant that ends soon gets no other request.
func TestFactoryReplacesAnActorBeforeItsGrantEnds(t *testing.T) {
	p := newPortfolioWorld(t)
	in := workflows.FactoryOrchestratorInput{Resident: &workflows.ResidentActor{
		TurnID: "old", Atespace: "factory-r-homelab-factory-orchestrator", ActorName: "old-actor", ActorUID: "u", Request: 4, ExpiresAt: p.clock.Add(30 * time.Minute),
	}}
	p.world.grants["old"], p.actors["old-actor"] = "active", "parked"
	p.brain = func(int, string) string {
		p.after(time.Minute, func() {
			p.env.SignalWorkflow(workflows.SignalFactoryStop, workflows.FactoryStopSignal{RequestedBy: "jomcgi", Reason: "end"})
		})
		return ""
	}
	if err := p.start(in); err != nil {
		t.Fatal(err)
	}
	p.check(t)
	if p.world.grants["old"] != "revoked" || len(p.actors) != 0 || len(p.requests) != 1 || strings.HasPrefix(p.requests[0], "old-actor") {
		t.Fatalf("grants = %v, actors = %v, requests = %v", p.world.grants, p.actors, p.requests)
	}
}

// The perf orchestrator asks for units, and the factory orchestrator decides.
func TestFactoryFillsThePerfPool(t *testing.T) {
	p := newPortfolioWorld(t)
	p.tracker.Edit(featID, func(i *featuretest.Issue) { i.Column = featuretest.Backlog }) // nothing else to decide
	p.brain = func(_ int, prompt string) string {
		if !strings.Contains(prompt, "asks for 15000000 units") || !strings.Contains(prompt, "a faster filter") {
			p.broken("the turn does not know the ask:\n%s", prompt)
		}
		return `{"kind": "transfer_budget", "from_key": "factory-pool", "to_key": "perf-pool", "amount_units": 15000000, "reason": "r"}`
	}
	ask := workflows.BudgetEscalationSignal{
		RequestKey: "k", WorkflowID: perfWorkflowID, FeatureKey: author.PerfPoolKey, Kind: workflows.EscalatePerfPool, AmountUnits: 15 * featUnit, Reason: "a faster filter",
	}
	p.play(t, 100*time.Minute, func() {
		p.at(10*time.Minute, func() {
			other := ask
			other.WorkflowID = "perf-orchestrator/other/HOME"
			p.env.SignalWorkflow(workflows.SignalFactoryBudgetEscalation, other)
		})
		p.at(20*time.Minute, func() {
			if p.turns != 0 {
				p.broken("an ask of another workflow started a turn")
			}
			p.env.SignalWorkflow(workflows.SignalFactoryBudgetEscalation, ask)
		})
		p.at(90*time.Minute, func() {
			if s := p.status(); s.Metrics.PerfAvailable != 15*featUnit || len(s.Escalations) != 0 {
				p.broken("status = %+v", s)
			}
		})
	})
	if _, _, _, free := p.meter.Balance(author.PerfPool); free != 15*featUnit || p.turns != 1 || len(p.grants) != 0 {
		t.Fatalf("the perf pool has %d units after %d turns, grants = %+v", free, p.turns, p.grants)
	}
}

// One turn cannot give the perf pool the units of a feature that it starts, because
// that feature opens its envelope a little later.
func TestFactoryKeepsTheUnitsOfANewFeatureFromThePerfPool(t *testing.T) {
	give := func(units uint64) string {
		return fmt.Sprintf(`{"kind": "transfer_budget", "from_key": "factory-pool", "to_key": "perf-pool", "amount_units": %d, "reason": "r"}`, units)
	}
	const feature = author.FeatureBudgetMicros
	for name, tc := range map[string]struct {
		intents string
		started int
		perf    uint64
		checks  int
	}{
		"too many units after a feature": {startIntent("start_feature", featKey, "projects/a") + "," + give(poolUnits-feature+1), 1, 0, 1},
		"the rest after a feature":       {startIntent("start_feature", featKey, "projects/a") + "," + give(poolUnits-feature), 1, poolUnits - feature, 1},
		"a feature after too many units": {give(poolUnits-feature+1) + "," + startIntent("start_feature", featKey, "projects/a"), 0, poolUnits - feature + 1, 0},
		"no feature":                     {give(poolUnits), 0, poolUnits, 0},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPortfolioWorld(t)
			p.brain = func(int, string) string { return tc.intents }
			p.play(t, 30*time.Minute, nil)
			if _, _, _, free := p.meter.Balance(author.PerfPool); free != tc.perf || len(p.features) != tc.started || p.started["CheckPoolReserve"] != tc.checks {
				t.Fatalf("the perf pool has %d units, features = %+v, %d checks", free, p.features, p.started["CheckPoolReserve"])
			}
		})
	}
}

const requestsVersion = "factory-orchestrator-bosun-fr-v1"

// fileRequests files n feature requests, and leaves nothing else to decide.
func (p *portfolioWorld) fileRequests(n int) []*featuretest.Issue {
	p.tracker.Edit(featID, func(i *featuretest.Issue) { i.Column = featuretest.Backlog })
	label := p.tracker.AddLabel("bosun-fr")
	var out []*featuretest.Issue
	for range n {
		out = append(out, p.tracker.Add(featuretest.Issue{Title: "Request", Column: featuretest.Backlog, Labels: []int64{label}}))
	}
	return out
}

func triageIntent(key, decision string) string {
	more := ""
	switch decision {
	case author.RequestAdmit:
		more = `, "title": "T", "description": "Done when it works.", "areas": ["projects/a"], "priority": "low"`
	case author.RequestEscalate:
		more = `, "question": "Q?", "options": [{"label": "a", "detail": "", "recommended": true}, {"label": "b", "detail": ""}]`
	}
	return fmt.Sprintf(`{"kind": "triage_feature_request", "issue_key": %q, "decision": %q, "reason": "r"%s}`, key, decision, more)
}

// An admitted request makes a wake at once, where the gates of a start apply.
func TestFactoryTriagesFeatureRequests(t *testing.T) {
	p := newPortfolioWorld(t)
	fr := p.fileRequests(3)
	p.brain = func(turn int, prompt string) string {
		if turn == 1 {
			return triageIntent(fr[0].Key(), author.RequestAdmit) + "," + triageIntent(fr[1].Key(), author.RequestEscalate) + "," + triageIntent(fr[2].Key(), author.RequestDecline)
		}
		if !strings.Contains(prompt, "## Pending Feature Requests (Backlog, untrusted)\n\nNone.") {
			p.broken("the requests are still in the second turn")
		}
		return startIntent("start_work_item", fr[0].Key(), "projects/a")
	}
	p.play(t, 50*time.Minute, func() {
		p.at(30*time.Minute, func() {
			if s := p.status(); s.Wakes != 2 || s.TurnSequence != 2 || s.Metrics.PendingRequests != 0 || len(s.Active) != 1 {
				p.broken("status = %+v", s)
			}
		})
	})
	for i, want := range []struct {
		column int64
		status string
	}{{featuretest.Todo, "accepted"}, {featuretest.Todo, "needs_review"}, {featuretest.Canceled, "declined"}} {
		got := p.tracker.Get(fr[i].ID)
		if got.Column != want.column || len(got.Comments) != 1 || !strings.HasPrefix(got.Comments[0], "<!-- bosun-fr-status: "+want.status+" -->\nr") {
			t.Errorf("request %d = %+v, want %+v", i, got, want)
		}
	}
	if len(p.items) != 1 || p.started["TriageFeatureRequest"] != 3 {
		t.Fatalf("items = %v, %d triages", p.items, p.started["TriageFeatureRequest"])
	}
}

// An ordinary Backlog issue starts no turn, and a request waits for the heartbeat.
func TestFactoryIgnoresOrdinaryBacklog(t *testing.T) {
	p := newPortfolioWorld(t)
	p.fileRequests(0)
	p.play(t, 90*time.Minute, nil)
	if p.turns != 0 || p.started["InspectPortfolio"] != 2 {
		t.Fatalf("%d turns, %d snapshots", p.turns, p.started["InspectPortfolio"])
	}
}

func TestFactoryAdmitsAtMostTwoRequestsInADay(t *testing.T) {
	p := newPortfolioWorld(t)
	fr := p.fileRequests(3)
	p.quota = 70 // nothing starts
	refusals, last := 0, 0
	p.brain = func(turn int, prompt string) string {
		last = turn
		if strings.Contains(prompt, "admits at most 2 requests in a day") {
			refusals++
		}
		var intents []string
		for _, r := range fr {
			if strings.Contains(prompt, "\n- "+r.Key()+"\n") {
				intents = append(intents, triageIntent(r.Key(), author.RequestAdmit))
			}
		}
		return strings.Join(intents, ",")
	}
	admitted := func() (n int) {
		for _, r := range fr {
			if p.tracker.Get(r.ID).Column == featuretest.Todo {
				n++
			}
		}
		return n
	}
	// The count of the day before does not matter, and the count of this day does.
	now := p.clock.UTC()
	untilTomorrow := now.Truncate(24 * time.Hour).Add(24 * time.Hour).Sub(now)
	p.play(t, untilTomorrow+2*time.Hour, func() {
		p.at(untilTomorrow-time.Minute, func() {
			if got := admitted(); got != 2 {
				p.broken("%d requests admitted on the first day", got)
			}
		})
	})
	if admitted() != 3 || refusals == 0 || last < 3 {
		t.Fatalf("%d requests admitted, %d refusals in %d turns", admitted(), refusals, last)
	}
}

func TestFactoryCarriesTheAdmitCount(t *testing.T) {
	for name, tc := range map[string]struct {
		day  func(now time.Time) string
		want int64
	}{
		"today":     {func(now time.Time) string { return now.UTC().Format(time.DateOnly) }, featuretest.Backlog},
		"yesterday": {func(now time.Time) string { return now.UTC().AddDate(0, 0, -1).Format(time.DateOnly) }, featuretest.Todo},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPortfolioWorld(t)
			fr := p.fileRequests(1)
			p.brain = func(turn int, _ string) string {
				if turn > 1 {
					return ""
				}
				p.after(10*time.Minute, func() {
					p.env.SignalWorkflow(workflows.SignalFactoryStop, workflows.FactoryStopSignal{RequestedBy: "jomcgi", Reason: "end"})
				})
				return triageIntent(fr[0].Key(), author.RequestAdmit)
			}
			if err := p.start(workflows.FactoryOrchestratorInput{FRAdmittedDay: tc.day(p.clock), FRAdmittedCount: 2}); err != nil {
				t.Fatal(err)
			}
			p.check(t)
			if got := p.tracker.Get(fr[0].ID); got.Column != tc.want {
				t.Fatalf("request = %+v", got)
			}
		})
	}
}

// A history from before the triage keeps its commands, also when the apply worker
// already counts requests: they start no turn, and an intent runs no activity.
func TestFactoryKeepsTheCommandsOfAnOlderHistory(t *testing.T) {
	p := newPortfolioWorld(t)
	p.older = requestsVersion
	fr := p.fileRequests(1)
	p.brain = func(int, string) string { return triageIntent(fr[0].Key(), author.RequestAdmit) }
	p.play(t, 3*time.Hour, func() {
		p.at(90*time.Minute, func() {
			if p.turns != 0 {
				p.broken("a request started a turn")
			}
			p.steer("u", workflows.HumanSteerUpdate{Operator: "jomcgi", IdempotencyKey: "k", Instructions: "Look at the requests."})
		})
	})
	if got := p.tracker.Get(fr[0].ID); p.turns != 1 || p.started["TriageFeatureRequest"] != 0 || got.Column != featuretest.Backlog {
		t.Fatalf("%d turns, %d triages, request = %+v", p.turns, p.started["TriageFeatureRequest"], got)
	}
}

// A feature that asks a person gives its area and its slot back at once.
func TestFactoryUsesTheAreaOfAWaitingFeature(t *testing.T) {
	const waiting, slots = "factory-orchestrator-feature-waiting", "factory-orchestrator-stalled-slots"
	for name, tc := range map[string]struct {
		older    string
		children int
		early    int // turns before the heartbeat
		turns    int
		items    int
	}{
		"no sub-issue runs":                   {"", 0, 1, 1, 1},
		"a sub-issue runs":                    {"", 1, 0, 0, 0},
		"a history without the signal":        {waiting, 0, 0, 1, 1},
		"a history that counted waiting runs": {slots, 0, 1, 2, 0},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPortfolioWorld(t)
			p.older = tc.older
			p.input.MaxActive = 1
			p.tracker.Edit(featID, func(i *featuretest.Issue) { i.Column, i.Description = featuretest.Doing, "area:projects/a" })
			p.features[featKey] = author.FeatureStart{IssueKey: featKey}
			next := p.tracker.Add(featuretest.Issue{Title: "Next", Description: "area:projects/a"})
			p.brain = func(int, string) string { return startIntent("start_work_item", next.Key(), "projects/a") }
			p.play(t, 90*time.Minute, func() {
				p.after(10*time.Minute, func() {
					if p.turns != 0 {
						p.broken("a turn ran while the area was busy")
					}
					p.waits[featKey] = author.FeatureRunStatus{WaitingForHuman: true, WaitReason: "Which one?", ActiveChildren: tc.children}
					p.env.SignalWorkflow(workflows.SignalFactoryFeatureWaiting, workflows.FeatureWaitingSignal{FeatureKey: featKey})
				})
				p.at(20*time.Minute, func() {
					if p.turns != tc.early {
						p.broken("%d turns after the signal, want %d", p.turns, tc.early)
					}
				})
			})
			if p.turns != tc.turns || len(p.items) != tc.items {
				t.Fatalf("%d turns, items = %v", p.turns, p.items)
			}
		})
	}
}

func TestFactorySkipsATurnWithoutAChange(t *testing.T) {
	other := "HOME-200"
	for name, tc := range map[string]struct {
		change func(p *portfolioWorld) // after the second heartbeat
		turns  int
	}{
		"nothing":       {func(*portfolioWorld) {}, 1},
		"quota percent": {func(p *portfolioWorld) { p.quota = 20 }, 1},
		"a candidate":   {func(p *portfolioWorld) { p.tracker.Add(featuretest.Issue{Title: "New"}) }, 2},
		"a feature waits": {func(p *portfolioWorld) {
			p.waits[other] = author.FeatureRunStatus{WaitingForHuman: true}
		}, 2},
		"a signal of a waiting feature": {func(p *portfolioWorld) {
			p.env.SignalWorkflow(workflows.SignalFactoryFeatureWaiting, workflows.FeatureWaitingSignal{FeatureKey: other})
		}, 2},
		"the end of a sub-issue": {func(p *portfolioWorld) {
			p.env.SignalWorkflow(workflows.SignalFactoryWorkItemCompleted, workflows.WorkItemCompletedSignal{IssueKey: "HOME-7", FeatureKey: other, Outcome: author.OutcomeMerged})
		}, 2},
		"an operator": {func(p *portfolioWorld) {
			p.at(0, func() {
				p.steer("u", workflows.HumanSteerUpdate{Operator: "jomcgi", IdempotencyKey: "k", Action: "wake"})
			})
		}, 2},
		"an older history": {func(*portfolioWorld) {}, 4},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPortfolioWorld(t)
			if name == "an older history" {
				p.older = "factory-orchestrator-skip-unchanged"
			}
			p.tracker.Add(featuretest.Issue{ID: 200, Title: "Other", Column: featuretest.Doing, Description: "area:projects/b"})
			p.features[other] = author.FeatureStart{IssueKey: other}
			p.play(t, 210*time.Minute, func() {
				p.at(80*time.Minute, func() {
					if s := p.status(); p.older == "" && (s.Wakes != 2 || s.TurnSequence != 1 || s.LastDecision != "Nothing changed since last decision.") {
						p.broken("status = %+v", s)
					}
				})
				p.after(90*time.Minute, func() { tc.change(p) })
			})
			if p.turns != tc.turns {
				t.Fatalf("%d turns, want %d", p.turns, tc.turns)
			}
		})
	}
}

// A turn that changed the portfolio, or whose intent was refused, gets another one.
func TestFactoryDecidesAgainAfterAnIntent(t *testing.T) {
	p := newPortfolioWorld(t)
	p.brain = func(turn int, _ string) string {
		if turn == 1 {
			return poolTransferToPerf(featUnit)
		}
		return ""
	}
	p.play(t, 150*time.Minute, nil)
	if p.turns != 2 || p.started["InspectPortfolio"] != 3 {
		t.Fatalf("%d turns, %d snapshots", p.turns, p.started["InspectPortfolio"])
	}
}

func poolTransferToPerf(units uint64) string {
	return fmt.Sprintf(`{"kind": "transfer_budget", "from_key": "factory-pool", "to_key": "perf-pool", "amount_units": %d, "reason": "r"}`, units)
}

// A request edited while triage runs is not admitted with unreviewed text; the
// next triage pass sees the updated text and applies it.
func TestFactoryRefusesTriageOfRequestEditedMidTurn(t *testing.T) {
	p := newPortfolioWorld(t)
	fr := p.fileRequests(1)
	p.brain = func(turn int, prompt string) string {
		if turn == 1 {
			p.tracker.Edit(fr[0].ID, func(i *featuretest.Issue) { i.Description = "Edited mid-turn." })
			return triageIntent(fr[0].Key(), author.RequestAdmit)
		}
		if turn == 2 {
			if !strings.Contains(prompt, "Edited mid-turn.") {
				p.broken("second triage did not see the updated text")
			}
			return triageIntent(fr[0].Key(), author.RequestAdmit)
		}
		return ""
	}
	p.play(t, 2*time.Hour, func() {
		p.at(10*time.Minute, func() {
			if got := p.tracker.Get(fr[0].ID); got.Column != featuretest.Backlog || len(got.Comments) != 0 {
				p.broken("mid-turn edit was admitted on turn 1: %+v", got)
			}
		})
	})
	if got := p.tracker.Get(fr[0].ID); got.Column != featuretest.Todo || !strings.Contains(got.Description, "Edited mid-turn.") {
		t.Fatalf("after second triage = %+v", got)
	}
}
