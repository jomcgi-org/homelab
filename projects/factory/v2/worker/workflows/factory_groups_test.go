package workflows_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author/featuretest"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

func withGroup(intent, key, title string) string {
	return strings.TrimSuffix(intent, "}") + fmt.Sprintf(`, "group_key": %q, "group_title": %q}`, key, title)
}

func setGroup(issue, key, title string) string {
	return withGroup(fmt.Sprintf(`{"kind": "set_group", "issue_key": %q}`, issue), key, title)
}

// The names of a start and of set_group come out of the status query, and they
// leave the state after their run.
func TestFactoryNamesItsRuns(t *testing.T) {
	p := newPortfolioWorld(t)
	small := p.tracker.Add(featuretest.Issue{Title: "Small"})
	p.brain = func(turn int, prompt string) string {
		switch turn {
		case 1:
			return withGroup(startIntent("start_feature", featKey, "projects/a"), "gate", "Review gate") + "," +
				startIntent("start_work_item", small.Key(), "projects/b")
		case 2:
			if !strings.Contains(prompt, "  - group: gate\n> Review gate\n") || !strings.Contains(prompt, "  - group: none\n") {
				p.broken("the prompt does not show the names:\n%s", prompt)
			}
			return setGroup(small.Key(), "gate", "Done-when review gate") + "," + setGroup("HOME-999", "gate", "Nothing")
		case 3:
			if !strings.Contains(prompt, "Not done, set_group HOME-999: it has no open run") {
				p.broken("the next turn does not know the refusal")
			}
		}
		return ""
	}
	steer := func(key string) {
		p.steer(key, workflows.HumanSteerUpdate{Operator: "jomcgi", IdempotencyKey: key, Instructions: "Look again."})
	}
	named := func(want ...author.WorkGroup) {
		if s := p.status(); !slices.Equal(s.Groups, want) {
			p.broken("groups = %+v, want %+v", s.Groups, want)
		}
	}
	p.play(t, 100*time.Minute, func() {
		p.at(10*time.Minute, func() {
			named(author.WorkGroup{IssueKey: featKey, GroupKey: "gate", GroupTitle: "Review gate"})
			steer("one")
		})
		p.at(20*time.Minute, func() {
			// One group has one title.
			named(author.WorkGroup{IssueKey: featKey, GroupKey: "gate", GroupTitle: "Done-when review gate"},
				author.WorkGroup{IssueKey: small.Key(), GroupKey: "gate", GroupTitle: "Done-when review gate"})
			if s := p.status(); !strings.HasPrefix(s.LastDecision, "1 of 2 intents applied") {
				p.broken("status = %+v", s)
			}
			// The feature is done, so it leaves Todo.
			delete(p.features, featKey)
			p.tracker.Edit(featID, func(i *featuretest.Issue) { i.Column = featuretest.Done })
			p.env.SignalWorkflow(workflows.SignalFactoryFeatureCompleted, workflows.FeatureCompletedSignal{FeatureKey: featKey, Outcome: author.OutcomeDone})
		})
		p.at(30*time.Minute, func() {
			named(author.WorkGroup{IssueKey: small.Key(), GroupKey: "gate", GroupTitle: "Done-when review gate"})
		})
	})
}

// The same name again is no change, so it asks for no other turn. Older code counted
// each intent that it did not know, and its history keeps that.
func TestFactoryRepeatsNoTurnForTheSameName(t *testing.T) {
	const other = "HOME-200"
	for older, turns := range map[string]int{"": 2, "factory-orchestrator-same-group": 4} {
		t.Run(older, func(t *testing.T) {
			p := newPortfolioWorld(t)
			p.older = older
			p.tracker.Add(featuretest.Issue{ID: 200, Title: "Other", Column: featuretest.Doing, Description: "area:projects/b"})
			p.features[other] = author.FeatureStart{IssueKey: other}
			p.brain = func(int, string) string { return setGroup(other, "x", "X") }
			p.play(t, 210*time.Minute, nil)
			if p.turns != turns {
				t.Fatalf("%d turns, want %d", p.turns, turns)
			}
		})
	}
}

func TestFactoryCarriesItsGroups(t *testing.T) {
	for name, tc := range map[string]struct {
		title string
		all   bool
	}{"small": {"Title", true}, "too big": {strings.Repeat("<", 60), false}} {
		t.Run(name, func(t *testing.T) {
			p := newPortfolioWorld(t)
			p.history = 40
			in := workflows.FactoryOrchestratorInput{MaxHistoryEvents: 40, Notes: "note", Active: []author.PortfolioRun{
				{IssueKey: "HOME-200", Kind: author.OutcomeFeature, Areas: []string{"projects/a"}},
			}}
			for i := range 32 {
				in.Groups = append(in.Groups, author.WorkGroup{IssueKey: fmt.Sprintf("HOME-%d", 200+i), GroupKey: strings.Repeat("k", 48), GroupTitle: tc.title})
			}
			var next *workflow.ContinueAsNewError
			if err := p.start(in); !errors.As(err, &next) {
				t.Fatalf("error = %v, want ContinueAsNew", err)
			}
			var out workflows.FactoryOrchestratorInput
			raw := next.Input.Payloads[0].Data
			if err := json.Unmarshal(raw, &out); err != nil {
				t.Fatal(err)
			}
			if len(raw) > 13<<10 || slices.Equal(out.Groups, in.Groups) != tc.all || len(out.Groups) == 0 {
				t.Fatalf("%d groups in %d bytes", len(out.Groups), len(raw))
			}
			// The name of an open run stays longest, and the names go before the areas.
			if out.Groups[0].IssueKey != "HOME-200" || len(out.Active[0].Areas) != 1 || out.Notes != "note" {
				t.Fatalf("state = %+v", out)
			}
			p.check(t)
		})
	}
}

// The state holds at most 32 names, and a watched issue loses its name first.
func TestFactoryLimitsItsGroups(t *testing.T) {
	p := newPortfolioWorld(t)
	for i := range 32 {
		issue := p.tracker.Add(featuretest.Issue{Title: "Watched", Labels: []int64{featuretest.LabelHold}})
		p.input.Groups = append(p.input.Groups, author.WorkGroup{IssueKey: issue.Key(), GroupKey: fmt.Sprintf("g%d", i), GroupTitle: "G"})
		p.input.Attempts = append(p.input.Attempts, workflows.FactoryAttempts{IssueKey: issue.Key(), Count: 1})
	}
	p.brain = func(int, string) string {
		return withGroup(startIntent("start_feature", featKey, "projects/a"), "new", "New")
	}
	p.play(t, 30*time.Minute, func() {
		p.at(10*time.Minute, func() {
			got := p.status().Groups
			if len(got) != 32 || got[0].GroupKey != "g1" || got[31].IssueKey != featKey {
				p.broken("%d groups: %+v", len(got), got)
			}
		})
	})
}
