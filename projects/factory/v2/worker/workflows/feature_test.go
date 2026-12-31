package workflows_test

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author/featuretest"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

const (
	featID    = 100
	featKey   = "HOME-100"
	featPath  = featuretest.Pool + "/feature=" + featKey
	featUnit  = 1_000_000 // $1
	poolUnits = 100 * featUnit
	factoryID = "factory-orchestrator/homelab"
)

// featureWorld is what FeatureWorkflow meets outside a run. The real
// author-apply activities run against an itsaplan API, a budget ledger and
// factory-artifacts in memory. brain is the model of the orchestrator, and work
// is what the coders do.
type featureWorld struct {
	*world
	tracker   *featuretest.Tracker
	meter     *featuretest.Meter
	artifacts *featuretest.Artifacts

	brain func(purpose, prompt string) string
	work  func(child author.WorkItemStart, nth int)
	mocks func() // sets the mocks of the environment before the run

	purposes []string
	open     map[string]author.WorkItemStart
	starts   map[string]int
	stopped  []string
	order    []string // "start HOME-N" and "end HOME-N"
	most     int      // the most runs that were open at one time
}

type featureRunner struct {
	worldRunner
	f *featureWorld
}

var turnPurpose = regexp.MustCompile(`(?m)^## Task \((\w+)\)$`)

func (r *featureRunner) AwaitTurnCommit(ctx context.Context, in activities.AwaitTurnCommitInput) (activities.AwaitTurnCommitResult, error) {
	res, err := r.worldRunner.AwaitTurnCommit(ctx, in)
	if err != nil {
		return res, err
	}
	prompt := string(r.f.artifacts.Inputs[in.TurnID+"/"+activities.RequestDir(in.Request)+"prompt.md"])
	purpose := turnPurpose.FindStringSubmatch(prompt)[1]
	r.f.purposes = append(r.f.purposes, purpose)
	text := fmt.Sprintf(`{"schema": %q, "feature_key": %q, "summary": "s", "intents": [%s]}`, author.OrchestratorIntentsSchema, featKey, r.f.brain(purpose, prompt))
	if res.Resident {
		// A wake for a mesh message comes between two requests.
		res.ManifestSHA256 = r.f.artifacts.CommitWake(2*in.Request, in.TurnID, author.OrchestratorRole, text)
	} else {
		res.ManifestSHA256 = r.f.artifacts.Commit(in.TurnID, author.OrchestratorRole, text)
	}
	return res, nil
}

func newFeatureWorld(t *testing.T) *featureWorld {
	f := &featureWorld{
		world: newWorld(t), meter: featuretest.NewMeter(poolUnits), artifacts: featuretest.NewArtifacts(),
		open: map[string]author.WorkItemStart{}, starts: map[string]int{},
		tracker: featuretest.NewTracker(t, featuretest.Issue{ID: featID, Title: "A feature", Description: "Do it.\n\n## Done when\n\n- It works.\n"}),
	}
	f.resident = true
	f.commit = func(string) error { return nil }
	f.begin = func(in activities.ReserveGrantInput) {
		if in.Role != author.OrchestratorRole || !in.Assignment.Interactive {
			f.broken("the grant of %s has the role %q (interactive: %t)", in.TurnID, in.Role, in.Assignment.Interactive)
		}
		if in.ActorTemplate != "orchestrator-v2-r5" || in.Assignment.CLI != "claude" || !slices.Equal(in.ModelAllowlist, []string{in.Assignment.Model}) || in.Assignment.Model != "claude-opus-5-6" {
			f.broken("the grant of %s has the template %q, the CLI %q and the models %q", in.TurnID, in.ActorTemplate, in.Assignment.CLI, in.ModelAllowlist)
		}
	}
	f.runner = &featureRunner{worldRunner{f.world}, f}
	f.brain = func(purpose, prompt string) string {
		switch purpose {
		case author.PurposePlan:
			return planOf("a", "b", "c>a")
		case author.PurposeVerify:
			return accept(prompt)
		}
		t.Errorf("a %s turn was not expected", purpose)
		return ""
	}
	f.work = func(child author.WorkItemStart, _ int) { f.after(10*time.Minute, func() { f.merge(child) }) }
	return f
}

// planOf is a sync_subtasks intent. "c>a" is the subtask c, blocked by a.
func planOf(subtasks ...string) string {
	var out []string
	for _, s := range subtasks {
		slug, blocker, _ := strings.Cut(s, ">")
		blocked := "[]"
		if blocker != "" {
			blocked = fmt.Sprintf("[%q]", blocker)
		}
		out = append(out, fmt.Sprintf(`{"slug": %q, "title": "Subtask %s", "description": "d", "areas": ["projects/%s"], "blocked_by": %s}`, slug, slug, slug, blocked))
	}
	return `{"kind": "sync_subtasks", "subtasks": [` + strings.Join(out, ",") + `]}`
}

var doneWhenDigest = regexp.MustCompile(`"done_when_digest": "([0-9a-f]+)"`)

func accept(prompt string) string {
	return fmt.Sprintf(`{"kind": "close_feature", "summary": "It works.", "done_when_digest": %q, "report": [{"item": 1, "verdict": "pass", "evidence": "a test"}]}`,
		doneWhenDigest.FindStringSubmatch(prompt)[1])
}

const askJoe = `{"kind": "request_human_choice", "question": "Which one?", "options": [
	{"label": "First", "detail": "d", "recommended": true}, {"label": "Second", "detail": "d"}]}`

// --- author.WorkItemRunner. --------------------------------------------------

func (f *featureWorld) StartWorkItem(_ context.Context, in author.WorkItemStart) (bool, error) {
	if run, ok := f.open[in.IssueKey]; ok {
		return run.BudgetRunID == in.BudgetRunID, nil
	}
	f.open[in.IssueKey] = in
	f.starts[in.IssueKey]++
	f.order = append(f.order, "start "+in.IssueKey)
	f.most = max(f.most, len(f.open))
	f.note("coder: start %s", in.IssueKey)
	f.work(in, f.starts[in.IssueKey])
	return true, nil
}

func (f *featureWorld) StopWorkItem(_ context.Context, _, _, issueKey, _, _ string) error {
	f.stopped = append(f.stopped, issueKey)
	delete(f.open, issueKey)
	return nil
}

func (f *featureWorld) WorkItemRunning(_ context.Context, _, _, issueKey string) (bool, error) {
	_, ok := f.open[issueKey]
	return ok, nil
}

func (f *featureWorld) childPath(key string) string { return featPath + "/wi=" + key }

func (f *featureWorld) tell(child author.WorkItemStart, kind, reason string) {
	f.env.SignalWorkflow(workflows.SignalFeatureChildEvent, workflows.FeatureChildEvent{
		IssueKey: child.IssueKey, BudgetRunID: child.BudgetRunID, Kind: kind, Reason: reason,
	})
}

// ends ends the run of a sub-issue, which spent $2.
func (f *featureWorld) endsRun(child author.WorkItemStart, kind, reason string) {
	if _, ok := f.open[child.IssueKey]; !ok {
		return
	}
	delete(f.open, child.IssueKey)
	f.order = append(f.order, "end "+child.IssueKey)
	if child.BudgetEnabled {
		f.meter.Spend(f.childPath(child.IssueKey), 2*featUnit)
	}
	f.tell(child, kind, reason)
}

func (f *featureWorld) merge(child author.WorkItemStart) {
	if _, ok := f.open[child.IssueKey]; ok {
		f.tracker.Edit(child.IssueID, func(i *featuretest.Issue) { i.Column = featuretest.Done })
	}
	f.endsRun(child, workflows.FeatureChildMerged, "")
}

// --- The run. ----------------------------------------------------------------

func featureInput() workflows.FeatureInput {
	return workflows.FeatureInput{
		Binding: "homelab", Project: "HOME", IssueKey: featKey, IssueID: featID, BudgetEnabled: true, AllowedOperators: []string{"jomcgi"},
	}
}

func (f *featureWorld) start(in workflows.FeatureInput) error {
	env := f.newEnv(func(string, int) {})
	env.RegisterWorkflow(workflows.FeatureWorkflow)
	env.RegisterActivity(&author.AuthorApplyActivities{
		Meter: f.meter, Artifacts: f.artifacts, WorkItems: f, Tracker: &author.ItsaplanClient{BaseURL: f.tracker.URL, APIKey: "key"},
	})
	if f.mocks != nil {
		f.mocks()
	}
	return f.runs(workflows.FeatureWorkflow, in)
}

// finish plays the feature to its end, and checks what each end must leave: no
// open sub-issue, no actor, and no free unit outside the pool.
func (f *featureWorld) finish(t *testing.T, in workflows.FeatureInput, state string) workflows.FeatureResult {
	t.Helper()
	defer f.check(t)
	if err := f.start(in); err != nil {
		t.Fatalf("the feature failed: %v\n%s", err, strings.Join(f.trace, "\n"))
	}
	var res workflows.FeatureResult
	if err := f.env.GetWorkflowResult(&res); err != nil || res.State != state {
		t.Fatalf("result = %+v, %v, want %s\n%s", res, err, state, strings.Join(f.trace, "\n"))
	}
	if len(f.open) != 0 || len(f.actors) != 0 {
		t.Errorf("open runs = %v, actors = %v", f.open, f.actors)
	}
	if _, _, allocated, free := f.meter.Balance(featPath); allocated != f.spent() || free != 0 {
		t.Errorf("the feature still has %d allocated and %d free units", allocated, free)
	}
	if _, _, _, free := f.meter.Balance(featuretest.Pool); free != poolUnits-f.spent() {
		t.Errorf("the pool has %d free units, and the sub-issues used %d", free, f.spent())
	}
	return res
}

func (f *featureWorld) spent() uint64 {
	total := uint64(0)
	for _, c := range f.tracker.Children(featID) {
		_, used, _, _ := f.meter.Balance(f.childPath(c.Key()))
		total += used
	}
	return total
}

func (f *featureWorld) status() workflows.FeatureStatus {
	var out workflows.FeatureStatus
	value, err := f.env.QueryWorkflow(workflows.QueryFeatureStatus)
	if err == nil {
		err = value.Get(&out)
	}
	if err != nil {
		f.broken("feature-status: %v", err)
	}
	return out
}

// at runs step outside the lock of the world, because an update and a query
// need the main loop.
func (f *featureWorld) at(d time.Duration, step func()) {
	f.env.RegisterDelayedCallback(step, d+500*time.Millisecond)
}

type updateAnswer struct {
	refused error
	ack     any
	err     error
}

func (u *updateAnswer) Accept()                 {}
func (u *updateAnswer) Reject(err error)        { u.refused = err }
func (u *updateAnswer) Complete(v any, e error) { u.ack, u.err = v, e }

func (f *featureWorld) update(name, id string, in any) *updateAnswer {
	u := &updateAnswer{}
	f.env.UpdateWorkflow(name, id, u, in)
	return u
}

// --- The tests. --------------------------------------------------------------

func TestFeatureOrchestratorOverrides(t *testing.T) {
	for _, tc := range []struct{ cli, model, template, wantModel string }{
		{"claude", "", "orchestrator-v2-r5", "claude-opus-5-6"},
		{"claude", "claude-sonnet-5-6", "orchestrator-v2-r5", "claude-sonnet-5-6"},
		{"codex", "", "orchestrator-v2-r3", "gpt-6.3-astra"},
	} {
		t.Run(tc.wantModel, func(t *testing.T) {
			f := newFeatureWorld(t)
			in := featureInput()
			in.OrchestratorCLI, in.OrchestratorModel, in.OrchestratorTemplate = tc.cli, tc.model, tc.template
			f.begin = func(grant activities.ReserveGrantInput) {
				if grant.ActorTemplate != tc.template || grant.Assignment.CLI != tc.cli || grant.Assignment.Model != tc.wantModel || !slices.Equal(grant.ModelAllowlist, []string{tc.wantModel}) {
					f.broken("unexpected orchestrator grant for %s: %s %s %s %v", grant.TurnID, grant.ActorTemplate, grant.Assignment.CLI, grant.Assignment.Model, grant.ModelAllowlist)
				}
			}
			f.finish(t, in, workflows.FeatureDone)
		})
	}
}

func TestFeaturePlansDispatchesVerifiesAndCloses(t *testing.T) {
	f := newFeatureWorld(t)
	res := f.finish(t, featureInput(), workflows.FeatureDone)
	if res.ChildrenDone != 3 || !slices.Equal(f.purposes, []string{"plan", "verify"}) {
		t.Fatalf("result = %+v, turns = %v", res, f.purposes)
	}
	// a and b run at the same time, and c waits for a.
	if !slices.Equal(f.order[:2], []string{"start HOME-101", "start HOME-102"}) || f.most != 2 ||
		slices.Index(f.order, "start HOME-103") < slices.Index(f.order, "end HOME-101") {
		t.Fatalf("order = %v", f.order)
	}
	if issue := f.tracker.Get(featID); issue.Column != featuretest.Done || len(issue.Comments) != 1 {
		t.Fatalf("feature = %+v", issue)
	}
}

const (
	oneActor  = "created 1, deleted 1, reserved 1, revoked 1"
	twoActors = "created 2, deleted 2, reserved 2, revoked 2"
)

// flaky makes the first run of the only sub-issue fail, so the feature has the
// turns plan, coordinate and verify. parked runs while a sub-issue runs.
func (f *featureWorld) flaky(parked func(run int)) {
	accepts := f.brain
	f.brain = func(purpose, prompt string) string {
		switch purpose {
		case author.PurposePlan:
			return planOf("a")
		case author.PurposeCoordinate:
			return `{"kind": "start_work_item", "issue_key": "HOME-101"}`
		}
		return accepts(purpose, prompt)
	}
	f.work = func(c author.WorkItemStart, nth int) {
		f.after(time.Minute, func() {
			parked(nth)
			if nth == 1 {
				f.endsRun(c, workflows.FeatureChildFailed, "the tests failed")
			} else {
				f.merge(c)
			}
		})
	}
}

func TestFeatureParksOneActorBetweenItsTurns(t *testing.T) {
	stop := workflows.FeatureStopSignal{StopGeneration: 1, RequestedBy: "jomcgi", Reason: "wrong goal"}
	for state, turns := range map[string][]string{
		workflows.FeatureDone:    {"plan", "coordinate", "verify"},
		workflows.FeatureStopped: {"plan", "coordinate"},
	} {
		t.Run(state, func(t *testing.T) {
			f := newFeatureWorld(t)
			begin := f.begin
			f.begin = func(in activities.ReserveGrantInput) {
				begin(in)
				if in.ExpiresInSeconds != 7*24*3600 {
					f.broken("the grant ends after %d seconds", in.ExpiresInSeconds)
				}
			}
			var actor []string
			f.flaky(func(run int) {
				actor = f.parked()
				if len(actor) != 1 || f.started["DeleteActor"]+f.started["RevokeGrant"] != 0 {
					f.broken("actors = %v while a sub-issue runs, %s", f.actors, f.lifecycle())
				}
				if run == 2 && state == workflows.FeatureStopped {
					f.env.SignalWorkflow(workflows.SignalFeatureStop, stop)
				}
			})
			f.finish(t, featureInput(), state)
			want := []string{}
			for i := range turns {
				want = append(want, fmt.Sprintf("%s#%d", actor[0], i+1))
			}
			if !slices.Equal(f.purposes, turns) || !slices.Equal(f.requests, want) {
				t.Fatalf("turns = %v, requests = %v, want %v", f.purposes, f.requests, want)
			}
			if got := f.lifecycle(); got != oneActor || f.started["ResumeActor"] != 1 {
				t.Fatalf("%s, want %s", got, oneActor)
			}
		})
	}
}

func TestFeatureReplacesAParkedActorThatIsLost(t *testing.T) {
	for name, lose := range map[string]func(f *featureWorld, turnID string){
		"vanished": func(f *featureWorld, _ string) { clear(f.actors) },
		"crashed": func(f *featureWorld, turnID string) {
			f.ends[turnID+"/requests/0002/"] = temporal.NewNonRetryableApplicationError("crashed", "ActorCrashed", nil)
		},
		"grant revoked": func(f *featureWorld, turnID string) {
			f.ends[turnID+"/requests/0002/"] = temporal.NewNonRetryableApplicationError("revoked", "GrantTerminated", nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFeatureWorld(t)
			first := ""
			begin := f.begin
			f.begin = func(in activities.ReserveGrantInput) {
				begin(in)
				if first == "" {
					first = in.TurnID
				} else if f.grants[first] != "revoked" {
					f.broken("the new actor starts next to the lost one")
				}
			}
			f.flaky(func(run int) {
				if run == 1 {
					lose(f, first)
				}
			})
			f.finish(t, featureInput(), workflows.FeatureDone)
			if !slices.Equal(f.purposes, []string{"plan", "coordinate", "verify"}) {
				t.Fatalf("turns = %v", f.purposes)
			}
			// The new actor takes the turn of the lost one, and then parks.
			if got := f.lifecycle(); got != twoActors || len(f.requests) != 3 ||
				!strings.HasSuffix(f.requests[1], "#1") || !strings.HasSuffix(f.requests[2], "#2") || f.requests[0] == f.requests[1] {
				t.Fatalf("%s for the requests %v, want %s", got, f.requests, twoActors)
			}
		})
	}
}

// Without session-mesh, or in a run from before the change, each turn has its
// own actor.
func TestFeatureWithoutAResidentActorEndsItAfterEachTurn(t *testing.T) {
	for name, set := range map[string]func(*featureWorld){
		"not resident": func(f *featureWorld) { f.resident = false },
		"an older run": func(f *featureWorld) { f.older = "resident-orchestrator-actor-v1" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFeatureWorld(t)
			set(f)
			f.finish(t, featureInput(), workflows.FeatureDone)
			if got := f.lifecycle(); got != twoActors || !slices.Equal(f.purposes, []string{"plan", "verify"}) {
				t.Fatalf("%s for the turns %v, want %s", got, f.purposes, twoActors)
			}
		})
	}
}

func TestFeatureAdoptsItsSubIssues(t *testing.T) {
	f := newFeatureWorld(t)
	done := f.tracker.Add(featuretest.Issue{Title: "Already done", Parent: featID, Column: featuretest.Done})
	todo := f.tracker.Add(featuretest.Issue{Title: "Still to do", Parent: featID})
	f.finish(t, featureInput(), workflows.FeatureDone)
	if n := len(f.tracker.Children(featID)); n != 2 || !slices.Equal(f.purposes, []string{"verify"}) {
		t.Fatalf("%d sub-issues, turns = %v", n, f.purposes)
	}
	if f.starts[done.Key()] != 0 || f.starts[todo.Key()] != 1 {
		t.Fatalf("starts = %v", f.starts)
	}
}

func TestFeatureParallelLimit(t *testing.T) {
	for name, tc := range map[string]struct {
		older       string
		limit, want int
	}{
		"default":        {"", 0, 3},
		"older history":  {"feature-parallelism", 0, 2},
		"explicit limit": {"", 1, 1},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFeatureWorld(t)
			f.older = tc.older
			for _, area := range []string{"a", "b", "c", "d"} {
				f.tracker.Add(featuretest.Issue{Title: area, Parent: featID, Description: "area:projects/" + area})
			}
			in := featureInput()
			in.MaxParallel, in.BudgetUnits = tc.limit, 4*author.WorkItemBudgetMicros
			f.finish(t, in, workflows.FeatureDone)
			if f.most != tc.want || len(f.starts) != 4 {
				t.Fatalf("peak = %d, want %d across four starts, order = %v", f.most, tc.want, f.order)
			}
		})
	}
}

func TestFeatureRunsOverlappingAreasOneAtATime(t *testing.T) {
	f := newFeatureWorld(t)
	f.tracker.Add(featuretest.Issue{Title: "One", Parent: featID, Description: "area:projects/x"})
	f.tracker.Add(featuretest.Issue{Title: "Two", Parent: featID, Description: "area:projects/x/y"})
	f.finish(t, featureInput(), workflows.FeatureDone)
	if f.most != 1 {
		t.Fatalf("order = %v", f.order)
	}
}

func TestFeatureWaitsForTheChoiceBeforeItSpends(t *testing.T) {
	f := newFeatureWorld(t)
	plan := f.brain
	f.brain = func(purpose, prompt string) string {
		if purpose == author.PurposePlan && !strings.Contains(prompt, "Choice: Second") {
			return askJoe
		}
		return plan(purpose, prompt)
	}
	var stranger *updateAnswer
	f.onStart = func(name string, nth, attempt int) {
		if name != "RequestFeatureChoice" || nth != 1 || attempt != 1 {
			return
		}
		f.at(3*time.Hour, func() {
			if s := f.status(); s.State != workflows.FeatureAwaitChoice || len(f.starts) != 0 {
				f.broken("state = %+v, starts = %v", s, f.starts)
			}
			if issue := f.tracker.Get(featID); issue.Assignee != featuretest.Joe || len(issue.Labels) != 1 {
				f.broken("feature = %+v", issue)
			}
			decide := workflows.FeatureDecideUpdate{Operator: "mallory", IdempotencyKey: "k1", Decision: "approve", Choice: "Second"}
			stranger = f.update(workflows.UpdateFeatureDecide, "u1", decide)
			decide.Operator = "jomcgi"
			f.update(workflows.UpdateFeatureDecide, "u2", decide)
			f.update(workflows.UpdateFeatureDecide, "u3", decide) // the same key
		})
		f.at(3*time.Hour+time.Second, func() {
			if stranger.refused == nil {
				f.broken("a stranger decided")
			}
			if s := f.status(); s.Revision != 1 {
				f.broken("revision = %d after one decision and its replay", s.Revision)
			}
		})
	}
	f.finish(t, featureInput(), workflows.FeatureDone)
	if !slices.Equal(f.purposes, []string{"plan", "plan", "verify"}) {
		t.Fatalf("turns = %v", f.purposes)
	}
	if issue := f.tracker.Get(featID); issue.Assignee != "" || len(issue.Labels) != 0 {
		t.Fatalf("feature = %+v", issue)
	}
}

func transfer(key string, units int) string {
	return fmt.Sprintf(`{"kind": "transfer_budget", "issue_key": %q, "amount_units": %s, "reason": "a large migration"}`, key, strconv.Itoa(units))
}

func TestFeatureTopsUpAChildAndEscalatesAboveTheCap(t *testing.T) {
	f := newFeatureWorld(t)
	child := f.tracker.Add(featuretest.Issue{Title: "Large", Parent: featID})
	var run author.WorkItemStart
	f.work = func(c author.WorkItemStart, _ int) {
		run = c
		f.after(time.Minute, func() { f.tell(c, workflows.FeatureChildBudget, "") })
	}
	coordinations := 0
	plan := f.brain
	f.brain = func(purpose, prompt string) string {
		if purpose != author.PurposeCoordinate {
			return plan(purpose, prompt)
		}
		coordinations++
		switch coordinations {
		case 1:
			f.after(time.Hour, func() {
				if funded, _, _, _ := f.meter.Balance(f.childPath(child.Key())); funded != 15*featUnit {
					f.broken("the child has %d units after its top-up", funded)
				}
				f.tell(run, workflows.FeatureChildBudget, "")
			})
			return transfer(child.Key(), 5*featUnit)
		case 2:
			return transfer(child.Key(), 6*featUnit) // $21 of the $20
		}
		if !strings.Contains(prompt, "granted 6000000 units") {
			f.broken("the turn after the grant does not know it")
		}
		f.after(time.Minute, func() { f.merge(run) })
		return fmt.Sprintf(`{"kind": "start_work_item", "issue_key": %q}`, child.Key())
	}
	in := featureInput()
	in.FactoryWorkflowID = factoryID
	var asked workflows.FeatureEscalation
	var ended workflows.FeatureCompletedSignal
	f.mocks = func() {
		f.env.OnSignalExternalWorkflow(mock.Anything, factoryID, "", workflows.SignalFactoryFeatureCompleted, mock.Anything).Return(
			func(_, _, _, _ string, arg any) error {
				ended = arg.(workflows.FeatureCompletedSignal)
				return nil
			}).Once()
		f.env.OnSignalExternalWorkflow(mock.Anything, factoryID, "", workflows.SignalFactoryBudgetEscalation, mock.Anything).Return(
			func(_, _, _, _ string, arg any) error {
				asked = arg.(workflows.FeatureEscalation)
				f.at(time.Hour, func() {
					if s := f.status(); s.State != workflows.FeatureAwaitChoice || s.Escalation == nil {
						f.broken("status = %+v", s)
					}
					if funded, _, _, _ := f.meter.Balance(f.childPath(child.Key())); funded != 15*featUnit {
						f.broken("the refused top-up moved units: the child has %d", funded)
					}
					f.env.SignalWorkflow(workflows.SignalFeatureBudgetGranted, workflows.FeatureBudgetGrant{RequestKey: asked.RequestKey, AmountUnits: 6 * featUnit})
				})
				return nil
			})
	}
	f.finish(t, in, workflows.FeatureDone)
	if want := (workflows.FeatureCompletedSignal{FeatureKey: featKey, Outcome: author.OutcomeDone, SettledUnits: f.spent()}); ended != want {
		t.Fatalf("outcome = %+v, want %+v", ended, want)
	}
	if asked.Kind != workflows.EscalateChildCap || asked.IssueKey != child.Key() || asked.AmountUnits != 6*featUnit {
		t.Fatalf("escalation = %+v", asked)
	}
	if len(f.tracker.Get(featID).Labels) != 0 || f.started["RequestFeatureChoice"] != 0 {
		t.Fatal("a person got a question that the factory orchestrator answers")
	}
}

func cancel(key, mode string) string {
	return fmt.Sprintf(`{"kind": "cancel_work_item", "issue_key": %q, "mode": %q, "reason": "a sibling has the answer"}`, key, mode)
}

// The actor of a coder does not stay between turns yet, so the abort is refused.
// The hard stop returns the units, and the next turn starts the sub-issue again.
func TestFeatureCancelsAChildAndReusesItsBudget(t *testing.T) {
	f := newFeatureWorld(t)
	child := f.tracker.Add(featuretest.Issue{Title: "Obsolete", Parent: featID})
	f.artifacts.OneShot = true
	f.artifacts.Turns[workflows.WorkItemWorkflowID("homelab", "HOME", child.Key())] = author.ChildTurn{TurnID: "turn"}
	f.work = func(c author.WorkItemStart, nth int) {
		f.after(time.Minute, func() {
			if nth == 1 {
				f.tell(c, workflows.FeatureChildBudget, "")
			} else {
				f.merge(c)
			}
		})
	}
	plan, coordinations := f.brain, 0
	f.brain = func(purpose, prompt string) string {
		if purpose != author.PurposeCoordinate {
			return plan(purpose, prompt)
		}
		coordinations++
		switch coordinations {
		case 1:
			return cancel(child.Key(), "abort_turn")
		case 2:
			if !strings.Contains(prompt, "use hard_stop") || len(f.stopped) != 0 {
				f.broken("the turn does not know the refusal, or the run stopped: %v", f.stopped)
			}
			return cancel(child.Key(), "hard_stop")
		}
		if !strings.Contains(prompt, "you cancelled the run: a sibling has the answer") {
			f.broken("the turn after the cancel does not know it")
		}
		if _, _, _, free := f.meter.Balance(f.childPath(child.Key())); free != 0 {
			f.broken("the cancelled run keeps %d units", free)
		}
		return fmt.Sprintf(`{"kind": "start_work_item", "issue_key": %q}`, child.Key())
	}
	f.finish(t, featureInput(), workflows.FeatureDone)
	if coordinations != 3 || !slices.Equal(f.stopped, []string{child.Key()}) || f.starts[child.Key()] != 2 {
		t.Fatalf("%d turns, stopped = %v, starts = %v", coordinations, f.stopped, f.starts)
	}
}

// A lost reply does not abort twice, and the run of the child goes on.
func TestFeatureAbortsOneTurnOfAChild(t *testing.T) {
	f := newFeatureWorld(t)
	child := f.tracker.Add(featuretest.Issue{Title: "Warm", Parent: featID})
	id := workflows.WorkItemWorkflowID("homelab", "HOME", child.Key())
	f.artifacts.Turns[id], f.artifacts.LostAcks = author.ChildTurn{TurnID: "turn", AbortGeneration: 3}, 1
	var run author.WorkItemStart
	f.work = func(c author.WorkItemStart, _ int) {
		run = c
		f.after(time.Minute, func() { f.tell(c, workflows.FeatureChildBudget, "") })
	}
	plan := f.brain
	f.brain = func(purpose, prompt string) string {
		if purpose != author.PurposeCoordinate {
			return plan(purpose, prompt)
		}
		f.after(time.Hour, func() { f.merge(run) })
		return cancel(child.Key(), "abort_turn")
	}
	f.finish(t, featureInput(), workflows.FeatureDone)
	if got := f.artifacts.Turns[id].AbortGeneration; got != 4 || len(f.stopped) != 0 || f.starts[child.Key()] != 1 {
		t.Fatalf("abort generation = %d, stopped = %v, starts = %v", got, f.stopped, f.starts)
	}
}

func TestFeatureDoesNotCancelAnIssueOfAnotherParent(t *testing.T) {
	f := newFeatureWorld(t)
	child := f.tracker.Add(featuretest.Issue{Title: "Mine", Parent: featID})
	other := f.tracker.Add(featuretest.Issue{Title: "Not mine"})
	f.open[other.Key()] = author.WorkItemStart{IssueKey: other.Key()}
	var run author.WorkItemStart
	f.work = func(c author.WorkItemStart, _ int) {
		run = c
		f.after(time.Minute, func() { f.tell(c, workflows.FeatureChildBudget, "") })
	}
	plan, coordinations := f.brain, 0
	f.brain = func(purpose, prompt string) string {
		if purpose != author.PurposeCoordinate {
			return plan(purpose, prompt)
		}
		if coordinations++; coordinations == 1 {
			return cancel(other.Key(), "hard_stop")
		}
		if !strings.Contains(prompt, other.Key()+" is not a child of "+featKey) || len(f.stopped) != 0 {
			f.broken("the turn does not know the refusal, or a run stopped: %v", f.stopped)
		}
		delete(f.open, other.Key())
		f.after(time.Minute, func() { f.merge(run) })
		return transfer(child.Key(), featUnit)
	}
	f.finish(t, featureInput(), workflows.FeatureDone)
	if coordinations != 2 {
		t.Fatalf("%d turns", coordinations)
	}
}

func TestFeatureAsksAPersonWithoutAFactoryOrchestrator(t *testing.T) {
	f := newFeatureWorld(t)
	f.tracker.Add(featuretest.Issue{Title: "Child", Parent: featID})
	in := featureInput()
	in.BudgetUnits = 5 * featUnit // less than one child needs
	f.onStart = func(name string, nth, attempt int) {
		if name == "RequestFeatureChoice" && nth == 1 && attempt == 1 {
			f.at(time.Hour, func() {
				f.update(workflows.UpdateFeatureDecide, "u", workflows.FeatureDecideUpdate{Operator: "jomcgi", IdempotencyKey: "k", Decision: "stop"})
			})
		}
	}
	f.finish(t, in, workflows.FeatureStopped)
	if issue := f.tracker.Get(featID); len(f.starts) != 0 || len(issue.Comments) != 1 || !strings.Contains(issue.Comments[0], "## Choices") {
		t.Fatalf("starts = %v, feature = %+v", f.starts, issue)
	}
}

func TestFeatureStartsAFailedChildAgainInsideItsCap(t *testing.T) {
	f := newFeatureWorld(t)
	child := f.tracker.Add(featuretest.Issue{Title: "Flaky", Parent: featID})
	f.work = func(c author.WorkItemStart, nth int) {
		f.after(time.Minute, func() {
			if nth < 3 {
				f.endsRun(c, workflows.FeatureChildFailed, "the tests failed")
			} else {
				f.merge(c)
			}
		})
	}
	plan := f.brain
	f.brain = func(purpose, prompt string) string {
		if purpose != author.PurposeCoordinate {
			return plan(purpose, prompt)
		}
		if !strings.Contains(prompt, "the tests failed") {
			f.broken("the turn does not have the reason")
		}
		return fmt.Sprintf(`{"kind": "start_work_item", "issue_key": %q}`, child.Key())
	}
	f.finish(t, featureInput(), workflows.FeatureDone)
	if f.starts[child.Key()] != 3 || f.spent() != 6*featUnit {
		t.Fatalf("starts = %v, spent = %d", f.starts, f.spent())
	}
}

func TestFeatureDoesNotCloseWithoutItsReport(t *testing.T) {
	f := newFeatureWorld(t)
	f.tracker.Add(featuretest.Issue{Title: "Child", Parent: featID})
	verifies := 0
	f.brain = func(purpose, prompt string) string {
		if purpose != author.PurposeVerify {
			t.Errorf("a %s turn was not expected", purpose)
		}
		verifies++
		switch verifies {
		case 1: // no evidence
			return strings.Replace(accept(prompt), "a test", "", 1)
		case 2: // a gap
			if !strings.Contains(prompt, "has no evidence") {
				f.broken("the turn does not have the refusal")
			}
			return planOf("gap")
		}
		if f.tracker.Get(featID).Column == featuretest.Done {
			f.broken("the feature is Done before its acceptance")
		}
		return accept(prompt)
	}
	f.finish(t, featureInput(), workflows.FeatureDone)
	if n := len(f.tracker.Children(featID)); n != 2 || verifies != 3 {
		t.Fatalf("%d sub-issues after %d checks", n, verifies)
	}
}

func TestFeatureStopEndsTheChildrenAndReturnsTheBudget(t *testing.T) {
	stop := workflows.FeatureStopSignal{StopGeneration: 4, RequestedBy: "jomcgi", Reason: "wrong goal"}
	t.Run("while the sub-issues run", func(t *testing.T) {
		f := newFeatureWorld(t)
		f.work = func(c author.WorkItemStart, _ int) {
			if c.IssueKey == "HOME-102" {
				f.after(time.Minute, func() { f.env.SignalWorkflow(workflows.SignalFeatureStop, stop) })
			}
		}
		res := f.finish(t, featureInput(), workflows.FeatureStopped)
		if !slices.Equal(f.stopped, []string{"HOME-101", "HOME-102"}) || res.StopGeneration != 4 || res.Reason != "wrong goal" {
			t.Fatalf("stopped = %v, result = %+v", f.stopped, res)
		}
		if f.tracker.Get(featID).Column != featuretest.Todo {
			t.Fatal("a stop moved the feature")
		}
	})
	t.Run("while the start of a sub-issue loses its reply", func(t *testing.T) {
		f := newFeatureWorld(t)
		f.work = func(c author.WorkItemStart, _ int) {
			f.env.SignalWorkflow(workflows.SignalFeatureStop, stop)
		}
		f.finish(t, featureInput(), workflows.FeatureStopped)
		if len(f.stopped) == 0 {
			t.Fatal("the run stayed open")
		}
	})
	t.Run("before the first step", func(t *testing.T) {
		f := newFeatureWorld(t)
		f.onStart = func(name string, _, _ int) {
			if name == "AllocateFeatureBudget" {
				f.env.SignalWorkflow(workflows.SignalFeatureStop, stop)
			}
		}
		f.finish(t, featureInput(), workflows.FeatureStopped)
		if len(f.purposes) != 0 || len(f.starts) != 0 {
			t.Fatalf("turns = %v, starts = %v", f.purposes, f.starts)
		}
	})
}

func TestFeatureContinuesAsNewWithItsEnvelope(t *testing.T) {
	f := newFeatureWorld(t)
	f.work = func(author.WorkItemStart, int) {
		f.after(time.Minute, func() { f.env.SetCurrentHistoryLength(1 << 20) })
	}
	err := f.start(featureInput())
	if !workflow.IsContinueAsNewError(err) {
		t.Fatalf("error = %v", err)
	}
	if funded, _, _, _ := f.meter.Balance(featPath); funded != 30*featUnit || len(f.open) != 2 || f.started["ReclaimFeatureBudget"] != 0 {
		t.Fatalf("funded = %d, open = %v", funded, f.open)
	}
	if len(f.parked()) != 1 {
		t.Fatalf("actors = %v, want the parked orchestrator", f.actors)
	}

	// The next run knows its sub-issues and its envelope, and ends the feature.
	var next *workflow.ContinueAsNewError
	var in workflows.FeatureInput
	if !errors.As(err, &next) {
		t.Fatal(err)
	}
	if err := converter.GetDefaultDataConverter().FromPayloads(next.Input, &in); err != nil {
		t.Fatal(err)
	}
	f.work = func(child author.WorkItemStart, _ int) { f.after(time.Minute, func() { f.merge(child) }) }
	f.mocks = func() {
		for _, child := range f.open {
			f.after(time.Minute, func() { f.merge(child) })
		}
	}
	f.finish(t, in, workflows.FeatureDone)
	if f.started["AllocateFeatureBudget"] != 1 || f.starts["HOME-101"] != 1 {
		t.Fatalf("starts = %v", f.starts)
	}
	if got := f.lifecycle(); got != oneActor || len(f.requests) != 2 {
		t.Fatalf("%s for the requests %v, want %s", got, f.requests, oneActor)
	}
}

// The run of a sub-issue uses the envelope that its feature opened, and tells
// the feature how it ended. A feature that is gone does not fail the run.
func TestWorkItemOfAFeatureReportsItsEnd(t *testing.T) {
	const parent = "feature/homelab/HOME/HOME-100"
	for state, kind := range map[string]string{"merged": workflows.FeatureChildMerged, "closed": workflows.FeatureChildFailed} {
		for _, lost := range []error{nil, errors.New("no such workflow")} {
			t.Run(fmt.Sprintf("%s/%v", state, lost), func(t *testing.T) {
				env, _, acts := newGuardedWorkItemEnv(t)
				env.OnActivity(acts.CheckDeliveryStatus, mock.Anything, mock.Anything).
					Return(author.CheckDeliveryStatusResult{State: state, Merged: state == "merged"}, nil).Once()
				env.OnActivity(acts.RecordTrackerReceipt, mock.Anything, mock.Anything).Return(author.RecordTrackerReceiptResult{}, nil).Maybe()
				env.OnActivity(acts.ReclaimWorkItemBudget, mock.Anything, author.WorkItemBudget{
					IssueKey: "HOME-101", RunID: "run-1", FeatureKey: featKey,
				}).Return(nil).Once()
				env.OnSignalExternalWorkflow(mock.Anything, parent, "", workflows.SignalFeatureChildEvent, mock.MatchedBy(func(e workflows.FeatureChildEvent) bool {
					return e.IssueKey == "HOME-101" && e.BudgetRunID == "run-1" && e.Kind == kind && e.PRNumber == 1
				})).Return(lost).Once()
				outcome := map[string]string{"merged": author.OutcomeMerged, "closed": author.OutcomeAbandoned}[state]
				env.OnSignalExternalWorkflow(mock.Anything, factoryID, "", workflows.SignalFactoryWorkItemCompleted, workflows.WorkItemCompletedSignal{
					IssueKey: "HOME-101", FeatureKey: featKey, Outcome: outcome, SettledUnits: testSpend,
				}).Return(lost).Once()
				env.ExecuteWorkflow(workflows.WorkItemWorkflow, workflows.WorkItemInput{
					FactoryWorkflowID: factoryID,
					Binding:           "homelab", Project: "HOME", IssueKey: "HOME-101", AwaitingDelivery: true, PRNumber: 1,
					BudgetEnabled: true, BudgetRunID: "run-1", FeatureKey: featKey, FeatureWorkflowID: parent,
				})
				if err := env.GetWorkflowError(); err != nil {
					t.Fatal(err)
				}
				env.AssertActivityNotCalled(t, "AllocateWorkItemBudget", mock.Anything, mock.Anything)
				env.AssertExpectations(t)
			})
		}
	}
}

// The signal of a feature that asks a person reaches the factory orchestrator once.
// A lost signal does not stop the feature, and an older history sends none.
func TestFeatureTellsTheFactoryThatItWaits(t *testing.T) {
	for name, tc := range map[string]struct {
		older string
		err   error
		want  int
	}{
		"a new run":        {"", nil, 1},
		"no orchestrator":  {"", errors.New("not found"), 1},
		"an older history": {"feature-waiting-signal", nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFeatureWorld(t)
			f.older = tc.older
			plan := f.brain
			f.brain = func(purpose, prompt string) string {
				if purpose == author.PurposePlan && !strings.Contains(prompt, "Choice: Second") {
					return askJoe
				}
				return plan(purpose, prompt)
			}
			var got []workflows.FeatureWaitingSignal
			f.mocks = func() {
				f.env.OnSignalExternalWorkflow(mock.Anything, factoryID, "", workflows.SignalFactoryFeatureCompleted, mock.Anything).Return(nil)
				f.env.OnSignalExternalWorkflow(mock.Anything, factoryID, "", workflows.SignalFactoryFeatureWaiting, mock.Anything).Return(
					func(_, _, _, _ string, arg any) error {
						got = append(got, arg.(workflows.FeatureWaitingSignal))
						return tc.err
					}).Maybe()
			}
			f.onStart = func(name string, nth, attempt int) {
				if name != "RequestFeatureChoice" || nth != 1 || attempt != 1 {
					return
				}
				f.at(3*time.Hour, func() {
					if s := f.status(); !s.WaitingForHuman() || s.ActiveChildren() != 0 {
						f.broken("status = %+v", s)
					}
					f.update(workflows.UpdateFeatureDecide, "u", workflows.FeatureDecideUpdate{Operator: "jomcgi", IdempotencyKey: "k", Decision: "approve", Choice: "Second"})
				})
			}
			in := featureInput()
			in.FactoryWorkflowID = factoryID
			f.finish(t, in, workflows.FeatureDone)
			if len(got) != tc.want || (tc.want == 1 && got[0].FeatureKey != featKey) {
				t.Fatalf("signals = %+v, want %d", got, tc.want)
			}
		})
	}
}

func TestFeatureStatusForTheFactory(t *testing.T) {
	s := workflows.FeatureStatus{State: workflows.FeatureAwaitChoice, Children: []workflows.FeatureChildState{
		{Status: "running"}, {Status: "running", Ended: true}, {Status: "other"}, {Status: "ended"}, {Status: "retry"}, {Status: "done"},
	}}
	if !s.WaitingForHuman() || s.ActiveChildren() != 2 {
		t.Fatalf("waiting = %t, active = %d", s.WaitingForHuman(), s.ActiveChildren())
	}
	s.Answered = true
	if s.WaitingForHuman() {
		t.Fatal("an answered feature is resuming, not waiting on a person")
	}
	s.Answered = false
	s.Escalation = &workflows.FeatureEscalation{}
	if s.WaitingForHuman() {
		t.Fatal("the factory orchestrator answers an escalation")
	}
	s.Escalation, s.State = nil, workflows.FeatureExecute
	if s.WaitingForHuman() {
		t.Fatal("the feature works")
	}
}
