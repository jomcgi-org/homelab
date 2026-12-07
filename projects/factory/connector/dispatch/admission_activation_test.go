package dispatch_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// ListPullRequests lists the fake's open PRs, as the release check reads
// them (HOME-1741).
func (g *fakeGitHub) ListPullRequests(_ context.Context, _, _ string) ([]github.PullRequest, bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []github.PullRequest
	for _, p := range g.prs {
		if p.pr.State == "open" {
			pr := p.pr
			pr.Body = p.body
			out = append(out, pr)
		}
	}
	return out, true, nil
}

// mergedBlocker builds HL-1 (run 1) blocked by HL-2, which is In Progress
// and blocked by its Activate ticket HL-3. via "factory" records the
// connector's follow-up for HL-2's merged work item, "session" a merged
// session PR, and "" no merge evidence at all.
func mergedBlocker(t *testing.T, via string) *env {
	t.Helper()
	v := newDeliveryEnv(t)
	v.its.add(1, "coder", 101, "HL-1", "Do it.")
	v.dependency(101, 102, "HL-2", 2)
	v.dependency(102, 103, "HL-3", 1)
	v.its.mu.Lock()
	v.its.issues[102].Links[0].Issue.Title = "Activate HL-2: Ship it"
	v.its.issues[103].Title = "Activate HL-2: Ship it"
	v.its.mu.Unlock()
	switch via {
	case "factory":
		var work int64
		if err := v.st.DB.QueryRow(`INSERT INTO work_item (binding_name, issue_id, issue_key, branch, agent_key, kagent_namespace, kagent_agent, state)
			VALUES ('homelab', 102, 'HL-2', 'factory/HL-2', 'coder', 'factory-homelab', 'coder', 'done') RETURNING id`).Scan(&work); err != nil {
			t.Fatal(err)
		}
		if _, err := v.st.DB.Exec(`INSERT INTO activation_followup (work_item_id, issue_id, issue_key) VALUES ($1, 103, 'HL-3')`, work); err != nil {
			t.Fatal(err)
		}
	case "session":
		if _, err := v.st.DB.Exec(`INSERT INTO session_merge (binding_name, number, issue_key, pr_url, outcome, followup_id, followup_key, seen_at)
			VALUES ('homelab', 77, 'HL-2', 'https://github.com/jomcgi-org/homelab/pull/77', 'followup', 103, 'HL-3', now())`); err != nil {
			t.Fatal(err)
		}
	}
	return v
}

func (v *env) started(id int64) bool {
	v.t.Helper()
	return v.kg.Executions() == 1 && v.run(id).HoldReason == ""
}

func TestMergedBlockerAwaitingActivationReleasesTheRun(t *testing.T) {
	for _, via := range []string{"factory", "session"} {
		t.Run(via, func(t *testing.T) {
			v := mergedBlocker(t, via)
			v.tick(v.e)
			if !v.started(1) {
				t.Fatalf("run = %+v, want started before HL-2's activation", v.run(1))
			}
			if got := testutil.ToFloat64(v.m.ActivationReleases.WithLabelValues("HL-2", "HL-3")); got != 1 {
				t.Fatalf("activation releases = %v, want 1", got)
			}
			var found bool
			for _, c := range v.its.Comments() {
				found = found || (c.issueID == 101 && strings.Contains(c.body, "before blocker HL-2's activation (HL-3)"))
			}
			if !found {
				t.Fatalf("comments = %+v, want the release note on HL-1", v.its.Comments())
			}
			// The blocker does not change: no move of HL-2 or HL-3.
			if len(v.its.Moves()) != 0 {
				t.Fatalf("moves = %+v, want none", v.its.Moves())
			}
			v.kg.finish(v.kg.lastTask(), kagent.StateCompleted, "Done.", nil)
			v.tick(v.e)
			if testutil.ToFloat64(v.m.ActivationReleases.WithLabelValues("HL-2", "HL-3")) != 1 {
				t.Fatal("a later tick counted the release again")
			}
		})
	}
}

func TestMergedBlockerStillHolds(t *testing.T) {
	cases := map[string]func(v *env){
		"no merge evidence": func(v *env) {},
		"open PR refs the blocker": func(v *env) {
			v.gh.prs = append(v.gh.prs, &fakePR{pr: github.PullRequest{Number: 9, State: "open", Title: "fix: more"}, body: "Refs HL-2"})
		},
		"open factory PR for the blocker": func(v *env) {
			v.gh.prs = append(v.gh.prs, &fakePR{pr: github.PullRequest{Number: 9, State: "open", Title: "feat: x"}, body: "Factory delivery for HL-2.\n"})
		},
		"human label": func(v *env) {
			v.its.mu.Lock()
			v.its.projectLabels = []itsaplan.ProjectLabel{{ID: 9, Name: "needs-human"}}
			v.its.issues[102].LabelIDs = []int64{9}
			v.its.mu.Unlock()
		},
		"another open blocker": func(v *env) {
			v.dependency(102, 104, "HL-4", 1)
		},
		"work item delivering again": func(v *env) {
			if _, err := v.st.DB.Exec(`UPDATE work_item SET state = 'review' WHERE issue_id = 102`); err != nil {
				v.t.Fatal(err)
			}
		},
		"blocker canceled":    func(v *env) { v.its.moveTo(102, 4, "") },
		"blocker not started": func(v *env) { v.its.moveTo(102, 1, "") },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			via := "factory"
			if name == "no merge evidence" {
				via = ""
			}
			v := mergedBlocker(t, via)
			setup(v)
			v.tick(v.e)
			v.held(1)
			if !strings.Contains(v.run(1).HoldReason, "HL-2") {
				t.Fatalf("hold = %q, want it to name HL-2", v.run(1).HoldReason)
			}
			if testutil.CollectAndCount(v.m.ActivationReleases) != 0 {
				t.Fatal("a held run counted a release")
			}
		})
	}
}

// An Activate ticket's own PR quotes its parent after its own key; it does
// not keep the parent's dependents waiting.
func TestActivationTicketPRDoesNotHoldTheParentsDependents(t *testing.T) {
	v := mergedBlocker(t, "factory")
	v.gh.prs = append(v.gh.prs, &fakePR{pr: github.PullRequest{Number: 9, State: "open", Title: "HL-3: Activate HL-2: Ship it"}, body: "Factory delivery for HL-3.\n"})
	v.tick(v.e)
	if !v.started(1) {
		t.Fatalf("run = %+v, want started", v.run(1))
	}
}
