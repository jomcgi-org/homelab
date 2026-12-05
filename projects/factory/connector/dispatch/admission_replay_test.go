package dispatch_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

// Replay of the admission model (specs/admission/admission.tla) against the
// real engine, its Postgres store and the fake GitHub and itsaplan. Each
// step is a model action on one blocker; "Pass" is one tick. After each
// Pass the harness checks that the run started exactly when the model's
// Satisfied holds for every blocker, and checks the model's properties:
//
//   - NoUnsafeStart: a started run has no blocker with an open PR, a
//     canceled blocker, or a human-labelled blocker that is not Done.
//   - BlockerUnchanged: admission never moves a blocker or its follow-up.
//   - StartResolves: an owed run starts on the first Pass.
//
// The wait_activation trace is the counterexample TLC prints for the
// behaviour before HOME-1741 (admission_bug_wait_activation.cfg): a merge
// with a step that nobody activates. Here the run starts on the first Pass.

type amBlocker struct {
	id, followID int64
	key          string
	pr           string // "open" or "merged"
	col          string // "started", "completed" or "canceled"
	follow       string // "none", "open" or "completed"
	human        bool
	prNumber     int
}

type amReplay struct {
	v        *env
	blockers map[string]*amBlocker
	started  bool
}

const amHumanLabel = 9

func newAdmissionReplay(t *testing.T, names ...string) *amReplay {
	t.Helper()
	v := newDeliveryEnv(t)
	v.its.add(1, "coder", 101, "HL-1", "Do it.")
	v.its.mu.Lock()
	v.its.projectLabels = []itsaplan.ProjectLabel{{ID: amHumanLabel, Name: "needs-human"}}
	v.its.mu.Unlock()
	r := &amReplay{v: v, blockers: map[string]*amBlocker{}}
	for i, name := range names {
		b := &amBlocker{id: int64(102 + 2*i), followID: int64(103 + 2*i), pr: "open", col: "started", follow: "none", prNumber: 50 + i}
		b.key = fmt.Sprintf("HL-%d", b.id-100)
		v.dependency(101, b.id, b.key, 2)
		v.gh.prs = append(v.gh.prs, &fakePR{
			pr:   github.PullRequest{Number: b.prNumber, State: "open", Title: "feat: deliver " + name},
			body: "Factory delivery for " + b.key + ".\n",
		})
		r.blockers[name] = b
	}
	return r
}

func (r *amReplay) col(name string) int64 {
	return map[string]int64{"started": 2, "completed": 3, "canceled": 4}[name]
}

func (r *amReplay) closePRs(b *amBlocker) {
	r.v.gh.mu.Lock()
	defer r.v.gh.mu.Unlock()
	for _, p := range r.v.gh.prs {
		if p.pr.State == "open" && (strings.Contains(p.body, b.key+".") || strings.Contains(p.body, "Refs "+b.key)) {
			p.pr.State, p.pr.Merged = "closed", true
		}
	}
}

func (r *amReplay) satisfied(b *amBlocker) bool {
	return b.col == "completed" || (b.col == "started" && b.follow == "open" && b.pr == "merged" && !b.human)
}

func (r *amReplay) blocks(b *amBlocker) bool {
	return b.pr == "open" || b.col == "canceled" || (b.human && b.col != "completed")
}

func (r *amReplay) step(t *testing.T, action string) {
	t.Helper()
	v := r.v
	verb, name, _ := strings.Cut(action, " ")
	b := r.blockers[strings.TrimSuffix(name, "+step")]
	switch verb {
	case "Merge":
		r.closePRs(b)
		b.pr = "merged"
		if strings.HasSuffix(name, "+step") || b.follow == "open" {
			if b.follow == "none" {
				b.follow = "open"
				v.its.mu.Lock()
				v.its.issues[b.followID] = &itsaplan.Issue{
					ID: b.followID, Identifier: fmt.Sprintf("HL-%d", b.followID-100),
					Title: "Activate " + b.key + ": Ship it", ColumnID: 1, Description: "A step.", Links: []itsaplan.IssueLink{},
				}
				v.its.mu.Unlock()
				v.dependency(b.id, b.followID, "", 1)
				v.its.mu.Lock()
				links := v.its.issues[b.id].Links
				links[len(links)-1].Issue.Title = "Activate " + b.key + ": Ship it"
				v.its.mu.Unlock()
				var work int64
				if err := v.st.DB.QueryRow(`INSERT INTO work_item (binding_name, issue_id, issue_key, branch, agent_key, kagent_namespace, kagent_agent, state)
					VALUES ('homelab', $1, $2, $3, 'coder', 'factory-homelab', 'coder', 'done') RETURNING id`,
					b.id, b.key, "factory/"+b.key).Scan(&work); err != nil {
					t.Fatal(err)
				}
				if _, err := v.st.DB.Exec(`INSERT INTO activation_followup (work_item_id, issue_id, issue_key) VALUES ($1, $2, $3)`,
					work, b.followID, fmt.Sprintf("HL-%d", b.followID-100)); err != nil {
					t.Fatal(err)
				}
			}
		} else {
			b.col = "completed"
			v.its.moveTo(b.id, 3, "")
		}
	case "Activate":
		b.follow, b.col = "completed", "completed"
		v.its.moveTo(b.followID, 3, "")
		v.its.moveTo(b.id, 3, "")
	case "OpenPR":
		b.pr = "open"
		v.gh.mu.Lock()
		v.gh.prs = append(v.gh.prs, &fakePR{pr: github.PullRequest{Number: b.prNumber + 10, State: "open", Title: "fix: follow-up"}, body: "Refs " + b.key})
		v.gh.mu.Unlock()
	case "Cancel":
		b.col = "canceled"
		v.its.moveTo(b.id, 4, "")
	case "Label":
		b.human = !b.human
		v.its.mu.Lock()
		if b.human {
			v.its.issues[b.id].LabelIDs = []int64{amHumanLabel}
		} else {
			v.its.issues[b.id].LabelIDs = nil
		}
		v.its.mu.Unlock()
	case "Pass":
		moves := len(v.its.Moves())
		want := true
		unsafe := false
		for _, b := range r.blockers {
			want = want && r.satisfied(b)
			unsafe = unsafe || r.blocks(b)
		}
		v.tick(v.e)
		got := v.run(1).State == store.RunDispatched || v.kg.Executions() > 0
		if got != (want || r.started) {
			t.Fatalf("after %q: run started = %v, model says %v (hold %q)", action, got, want, v.run(1).HoldReason)
		}
		if got && !r.started && unsafe {
			t.Fatalf("NoUnsafeStart: run started while a blocker blocks it")
		}
		if len(v.its.Moves()) != moves {
			t.Fatalf("BlockerUnchanged: admission moved an issue: %+v", v.its.Moves()[moves:])
		}
		r.started = got
	default:
		t.Fatalf("unknown action %q", action)
	}
}

func TestAdmissionModelReplay(t *testing.T) {
	traces := []struct {
		name     string
		blockers []string
		steps    []string
	}{
		// The wait_activation counterexample: nobody activates.
		{"wait_activation", []string{"b1"}, []string{"Pass", "Merge b1+step", "Pass"}},
		{"activated_first", []string{"b1"}, []string{"Merge b1+step", "Activate b1", "Pass"}},
		{"no_step", []string{"b1"}, []string{"Merge b1", "Pass"}},
		{"open_pr_holds", []string{"b1"}, []string{"Merge b1+step", "OpenPR b1", "Pass", "Merge b1", "Pass"}},
		{"human_holds", []string{"b1"}, []string{"Label b1", "Merge b1+step", "Pass", "Label b1", "Pass"}},
		{"canceled_holds", []string{"b1"}, []string{"Merge b1+step", "Cancel b1", "Pass", "Pass"}},
		{"two_blockers", []string{"b1", "b2"}, []string{"Merge b1+step", "Pass", "Merge b2", "Pass"}},
	}
	for _, tr := range traces {
		t.Run(tr.name, func(t *testing.T) {
			r := newAdmissionReplay(t, tr.blockers...)
			for _, s := range tr.steps {
				r.step(t, s)
			}
		})
	}
}
