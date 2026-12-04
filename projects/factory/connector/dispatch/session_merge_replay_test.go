package dispatch_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
)

// Replay of the session merge model (specs/session_merge/session_merge.tla)
// against the real engine, its Postgres store and the fake GitHub, itsaplan
// and clock. Each step is a model action. "Pass" advances the clock by half
// the scan interval and runs three ticks, enough for a scan, the comment and
// the move. After every step the harness checks the model's properties on
// the implementation's state:
//
//   - NoDoneWhilePending: an issue with a step moved only after its
//     follow-up completed.
//   - HumanUnchanged: no move or comment after a person took the issue.
//     Joe's assignment counts only when someone else wrote the PR.
//   - MovedOnce: at most one healer move per issue.
//   - RelatedUnchanged: no write to an issue named only in a Refs line.
//   - MergedResolves: an owed issue is Done within two passes.
//
// The no_scan trace is the counterexample TLC prints for the protocol with
// no periodic scan (session_merge_bug_no_scan.cfg): a lost webhook after the
// start scan. It passes here because the periodic scan finds the merge.

type smIssue struct {
	id      int64
	key     string
	pr      int
	related bool
	act     bool
	merged  bool
	// byJoe: Joe's GitHub account wrote the PR. human: a person owns the
	// issue, the model's Guarded.
	byJoe bool
	human bool
	// writes counts moves and comments when the person took the issue.
	writes     int
	followDone bool
	stall      int
}

type smReplay struct {
	v      *env
	issues map[string]*smIssue
}

func (r *smReplay) writes(is *smIssue) int {
	return len(r.v.movesOf(is.id)) + len(r.v.commentsOn(is.id))
}

func (r *smReplay) state(is *smIssue) int64 {
	r.v.its.mu.Lock()
	defer r.v.its.mu.Unlock()
	return r.v.its.issues[is.id].ColumnID
}

func (r *smReplay) check(action string) {
	t := r.v.t
	t.Helper()
	for name, is := range r.issues {
		moves := r.v.movesOf(is.id)
		if len(moves) > 1 {
			t.Fatalf("after %s: MovedOnce: %s moved %v", action, name, moves)
		}
		if len(moves) > 0 && is.act && !is.followDone {
			t.Fatalf("after %s: NoDoneWhilePending: %s moved with its step open", action, name)
		}
		if is.human && r.writes(is) > is.writes {
			t.Fatalf("after %s: HumanUnchanged: %s written after a person took it", action, name)
		}
		if is.related && r.writes(is) > 0 {
			t.Fatalf("after %s: RelatedUnchanged: %s written", action, name)
		}
	}
}

// pass is the model's Pass, and counts each owed issue still open after it.
func (r *smReplay) pass() {
	r.v.clk.Advance(5 * time.Minute)
	r.v.ticks(3)
	for name, is := range r.issues {
		owed := is.merged && !is.related && !is.human && (!is.act || is.followDone) && r.state(is) == 2 &&
			!strings.HasPrefix(r.v.outcome(is.pr, is.key), "error/")
		if !owed {
			is.stall = 0
			continue
		}
		if is.stall++; is.stall > 2 {
			r.v.t.Fatalf("MergedResolves: %s still open after %d passes", name, is.stall)
		}
	}
	r.check("Pass")
}

func (r *smReplay) fact(is *smIssue) {
	if _, err := r.v.st.DB.Exec(`INSERT INTO github_fact(repository,kind,object_key,source_version,fact,refresh,change_version)
		VALUES (1,'pull_request',$1,$2,'{"merged":true,"state":"closed"}',false,nextval('github_change'))
		ON CONFLICT (repository,kind,object_key) DO UPDATE SET source_version = excluded.source_version,
			change_version = excluded.change_version`,
		fmt.Sprintf("[%d]", is.pr), r.v.clk.Now().UnixMicro()); err != nil {
		r.v.t.Fatal(err)
	}
}

type smStep func(r *smReplay)

var smPass smStep = func(r *smReplay) { r.pass() }

func smMerge(name string, hook bool) smStep { return smMergeBy(name, "jomcgi", hook) }

func smMergeBy(name, author string, hook bool) smStep {
	return func(r *smReplay) {
		is := r.issues[name]
		body := "Closes " + is.key
		if is.related {
			body = "Refs " + is.key
		}
		if is.act {
			body += "\nActivation: enable it after the deploy"
		}
		r.v.mergeBy(is.pr, author, body, "fix: "+is.key)
		is.merged, is.byJoe = true, author == "jomcgi"
		if hook {
			r.fact(is)
		}
		r.check("Merge")
	}
}

func smRepeat(name string) smStep {
	return func(r *smReplay) { r.fact(r.issues[name]); r.check("Repeat") }
}

// smTake is Take by a person other than Joe.
func smTake(name string) smStep {
	return func(r *smReplay) {
		is := r.issues[name]
		r.v.its.mu.Lock()
		r.v.its.issues[is.id].AssigneeUserID = "ana-id"
		r.v.its.mu.Unlock()
		is.human, is.writes = true, r.writes(is)
		r.check("Take")
	}
}

// smTakeJoe is Take by Joe with no delegate: his issue only when someone
// else wrote the PR (HOME-1706).
func smTakeJoe(name string) smStep {
	return func(r *smReplay) {
		is := r.issues[name]
		r.v.its.mu.Lock()
		r.v.its.issues[is.id].AssigneeUserID = "joe-id"
		r.v.its.mu.Unlock()
		is.human, is.writes = is.human || !is.byJoe, r.writes(is)
		r.check("Take(joe)")
	}
}

func smReopen(name string) smStep {
	return func(r *smReplay) { r.v.its.moveTo(r.issues[name].id, 2, ""); r.check("Reopen") }
}

func smFinishFollowup(name, state string) smStep {
	return func(r *smReplay) {
		column := int64(4)
		if state == "completed" {
			column = 3
			r.issues[name].followDone = true
		}
		r.v.its.moveTo(1001, column, "")
		r.check("FinishFollowup(" + state + ")")
	}
}

// smCrash loses the settle of a committed move: the row and its outbox item
// read as before the settle, with the started move recorded.
func smCrash(name string) smStep {
	return func(r *smReplay) {
		is := r.issues[name]
		if _, err := r.v.st.DB.Exec(`UPDATE session_merge SET outcome = 'pending', settled_at = NULL
			WHERE number = $1 AND issue_key = $2 AND move_started_at IS NOT NULL`, is.pr, is.key); err != nil {
			r.v.t.Fatal(err)
		}
		if _, err := r.v.st.DB.Exec(`UPDATE outbox SET delivered_at = NULL WHERE dedupe_key = $1`,
			fmt.Sprintf("session-merge/homelab/%d/%s", is.pr, is.key)); err != nil {
			r.v.t.Fatal(err)
		}
	}
}

func smExpect(what string, ok func(r *smReplay) bool) smStep {
	return func(r *smReplay) {
		r.v.t.Helper()
		if !ok(r) {
			r.v.t.Fatalf("%s: moves %v, comments %d", what, r.v.its.Moves(), len(r.v.its.Comments()))
		}
	}
}

func smDone(name string, n int) smStep {
	return smExpect(fmt.Sprintf("%s moved %d times", name, n), func(r *smReplay) bool {
		return len(r.v.movesOf(r.issues[name].id)) == n
	})
}

func TestSessionMergeModelReplay(t *testing.T) {
	traces := []struct {
		name  string
		setup func(is map[string]*smIssue)
		steps []smStep
	}{
		{
			"no_scan counterexample: lost webhook", nil,
			[]smStep{smPass, smMerge("i1", false), smPass, smPass, smDone("i1", 1)},
		},
		{
			"duplicate events and a reopen move once", nil,
			[]smStep{smMerge("i1", true), smPass, smDone("i1", 1), smReopen("i1"), smRepeat("i1"), smPass, smPass, smDone("i1", 1)},
		},
		{
			"a person takes the issue first", nil,
			[]smStep{smPass, smMerge("i1", false), smTake("i1"), smPass, smPass, smPass, smDone("i1", 0)},
		},
		{
			"Joe takes the issue; his own Closes line closes it", nil,
			[]smStep{smPass, smMerge("i1", false), smTakeJoe("i1"), smPass, smPass, smDone("i1", 1)},
		},
		{
			"Joe takes the issue; another author's Closes line leaves it", nil,
			[]smStep{smPass, smMergeBy("i1", "someone", false), smTakeJoe("i1"), smPass, smPass, smPass, smDone("i1", 0)},
		},
		{
			"activation step, then the follow-up completes", func(is map[string]*smIssue) { is["i1"].act = true },
			[]smStep{smMerge("i1", true), smPass, smPass, smDone("i1", 0), smFinishFollowup("i1", "completed"), smPass, smPass, smDone("i1", 1)},
		},
		{
			"activation follow-up canceled", func(is map[string]*smIssue) { is["i1"].act = true },
			[]smStep{smMerge("i1", true), smPass, smFinishFollowup("i1", "canceled"), smPass, smPass, smDone("i1", 0)},
		},
		{
			"a Refs line closes nothing", func(is map[string]*smIssue) { is["i2"].related = true },
			[]smStep{smMerge("i2", true), smPass, smPass, smPass, smDone("i2", 0)},
		},
		{
			"a lost settle and a reopen move once", nil,
			[]smStep{
				smMerge("i1", true), smPass, smDone("i1", 1), smCrash("i1"), smReopen("i1"), smPass, smPass, smDone("i1", 1),
				smExpect("surfaced", func(r *smReplay) bool { return strings.HasPrefix(r.v.outcome(50, "HL-7"), "error/") }),
			},
		},
	}
	for _, tr := range traces {
		t.Run(tr.name, func(t *testing.T) {
			v := sessionEnv(t)
			v.cfg.GitHubFacts = true
			v.e.Release()
			v.e = v.engine("session-merge-replay")
			r := &smReplay{v: v, issues: map[string]*smIssue{
				"i1": {id: 101, key: "HL-7", pr: 50},
				"i2": {id: 102, key: "HL-8", pr: 51},
			}}
			for _, is := range r.issues {
				v.issue(is.id, is.key, "")
			}
			v.its.mu.Lock()
			v.its.issues[101].Links = []itsaplan.IssueLink{}
			v.its.mu.Unlock()
			if tr.setup != nil {
				tr.setup(r.issues)
			}
			for _, s := range tr.steps {
				s(r)
			}
		})
	}
}
