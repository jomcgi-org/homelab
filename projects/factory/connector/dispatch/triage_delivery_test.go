package dispatch_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/dispatch"
	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

// reviewerFindings sets the reviewer check's blocking findings on a commit
// as "id:severity" pairs.
func (g *fakeGitHub) reviewerFindings(sha string, findings ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	blocking := []map[string]string{}
	for _, f := range findings {
		id, severity, _ := strings.Cut(f, ":")
		blocking = append(blocking, map[string]string{"id": id, "severity": severity})
	}
	raw, _ := json.Marshal(map[string]any{"blocking": blocking})
	for i := range g.checks[sha] {
		if g.checks[sha][i].Name == "semgrep-review" {
			g.checks[sha][i].Text = github.ReviewStatePrefix + base64.StdEncoding.EncodeToString(raw) + github.ReviewStateSuffix
		}
	}
}

// PullRequestHeads lists the PR branch's pushed heads, oldest first, as
// GitHub's timeline keeps them after a force push. A head is Checked when it
// has a completed, uncancelled run of the filter's check.
func (g *fakeGitHub) PullRequestHeads(_ context.Context, _ string, number int, f github.CheckRunFilter) (*github.HeadHistory, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.byNumber(number)
	if p == nil || g.branches[p.pr.HeadRef] == nil {
		return nil, errors.New("fake: no PR branch")
	}
	h := &github.HeadHistory{}
	for _, sha := range g.branches[p.pr.HeadRef].history {
		head := github.Head{SHA: sha}
		for _, c := range g.checks[sha] {
			if c.Name == f.Name && c.AppID == f.AppID && c.Status == "completed" && c.Conclusion != "cancelled" {
				head.Checked = true
			}
		}
		h.Heads = append(h.Heads, head)
	}
	return h, nil
}

// triageDeliveryAction queues one pending triage action, as recordTriageActions
// does for an allowed grant_round or recut.
func (v *env) triageDeliveryAction(op string) int64 {
	v.t.Helper()
	if _, err := v.st.DB.Exec(`INSERT INTO planner_schedule(name,namespace,ceiling,min_interval,cooldown,per_run)
 VALUES ('triage','homelab:factory','backlog','1h','1h',1) ON CONFLICT DO NOTHING`); err != nil {
		v.t.Fatal(err)
	}
	if _, err := v.st.DB.Exec(`INSERT INTO planner_run(run_id,schedule,finished_at) VALUES ('triage-test','triage',now()) ON CONFLICT DO NOTHING`); err != nil {
		v.t.Fatal(err)
	}
	var id int64
	if err := v.st.DB.QueryRow(`INSERT INTO triage_action(run_id,op,target,args,reason,state_before,result)
 VALUES ('triage-test',$1,'HL-7','{}','r','{}','pending') RETURNING id`, op).Scan(&id); err != nil {
		v.t.Fatal(err)
	}
	return id
}

func (v *env) triageResult(id int64) string {
	v.t.Helper()
	var result string
	if err := v.st.DB.QueryRow(`SELECT result FROM triage_action WHERE id=$1`, id).Scan(&result); err != nil {
		v.t.Fatal(err)
	}
	return result
}

// TestTriageGrantRoundAddsOneRound covers HOME-566: a grant at the cap on a
// head with only a high finding adds one round, the poll then starts that
// round, and a second grant on the work item is refused.
func TestTriageGrantRoundAddsOneRound(t *testing.T) {
	v := newDeliveryEnv(t)
	v.delivered()
	head := capRounds(v, 1)
	v.gh.check(head, "semgrep-review", 200, "failure")
	v.gh.reviewerState(head, false, "high")
	v.poll()
	if w := v.work(101); w.ReviewRounds != 2 || w.State != store.WorkReview {
		t.Fatalf("work item at the cap = %+v", w)
	}
	id := v.triageDeliveryAction("grant_round")
	if err := v.e.ApplyTriageDelivery(v.ctx); err != nil {
		t.Fatal(err)
	}
	if got := v.triageResult(id); got != "done" {
		t.Fatalf("grant result = %s", got)
	}
	v.poll()
	if w := v.work(101); w.GrantedRounds != 1 || w.ReviewRounds != 3 {
		t.Fatalf("work item after the grant = %+v", w)
	}
	again := v.triageDeliveryAction("grant_round")
	if err := v.e.ApplyTriageDelivery(v.ctx); err != nil {
		t.Fatal(err)
	}
	if got := v.triageResult(again); got != "refused" {
		t.Fatalf("second grant result = %s", got)
	}
}

type heldGrantReader struct {
	*fakeGitHub
	reads []string
}

func (g *heldGrantReader) PullRequestDetail(ctx context.Context, repo string, number int) (*github.PullRequestDetail, error) {
	g.reads = append(g.reads, "detail")
	return g.fakeGitHub.PullRequestDetail(ctx, repo, number)
}

func (g *heldGrantReader) PullRequestHeads(ctx context.Context, repo string, number int, f github.CheckRunFilter) (*github.HeadHistory, error) {
	g.reads = append(g.reads, "heads")
	return g.fakeGitHub.PullRequestHeads(ctx, repo, number, f)
}

func (g *heldGrantReader) CheckRuns(ctx context.Context, repo, sha string) ([]github.CheckRun, error) {
	g.reads = append(g.reads, "checks/"+sha)
	return g.fakeGitHub.CheckRuns(ctx, repo, sha)
}

func TestHeldDelegationRequiresGrantAndTrustedEdit(t *testing.T) {
	for _, editFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("editFirst=%t", editFirst), func(t *testing.T) {
			v := newDeliveryEnv(t)
			v.delivered()
			v.gh.check("sha-1", "semgrep-review", 200, "failure")
			v.gh.reviewerState("sha-1", false, "high")
			if _, err := v.st.DB.Exec(`UPDATE work_item SET state='blocked',blocked_class='decision',coder_hold_at=$1,coder_history_id=0,updated_at=$1,review_rounds=2 WHERE issue_id=101`, v.clk.Now()); err != nil {
				t.Fatal(err)
			}
			v.its.deferredProject = &itsaplan.Project{Assignees: []itsaplan.Assignee{{Kind: "member", Username: "joe", UserID: "member-1"}}}
			v.its.add(3, "coder", 101, "HL-7", "Continue.")
			v.tick(v.e)
			if _, err := v.st.DB.Exec(`INSERT INTO run (id, agent_key, issue_id, issue_key, trigger, prompt, system_prompt, attempt, state)
 SELECT 2, 'prior-agent', issue_id, issue_key, trigger, prompt, system_prompt, attempt, 'claimed' FROM run WHERE id=3`); err != nil {
				t.Fatal(err)
			}
			edit := itsaplan.FeedItem{ID: 1, Action: "description", ActorUserID: "member-1"}
			wantClass := "decision"
			if editFirst {
				wantClass = "round-cap"
				v.its.historyEdit = edit
			}
			v.poll()
			if w := v.work(101); w.State != store.WorkBlocked || w.BlockedClass != wantClass {
				t.Fatalf("before grant: %+v", w)
			}
			reader := &heldGrantReader{fakeGitHub: v.gh}
			v.e.SetHoldReaders(v.its, reader)
			v.gh.push("factory/HL-7", "sha-2", "fix: follow-up")
			id := v.triageDeliveryAction("grant_round")
			if err := v.e.ApplyTriageDelivery(v.ctx); err != nil {
				t.Fatal(err)
			}
			if v.triageResult(id) != "done" {
				t.Fatal("eligible grant refused")
			}
			if got := strings.Join(reader.reads, ","); got != "detail,checks/sha-2,heads,checks/sha-1" {
				t.Fatalf("held grant reader calls = %s", got)
			}
			if !editFirst {
				v.poll()
			}
			if w := v.work(101); w.State != store.WorkBlocked || w.GrantedRounds != 1 || w.ReviewRounds != 2 {
				t.Fatalf("grant alone released work: %+v", w)
			}
			if editFirst {
				v.its.historyEdit = itsaplan.FeedItem{}
			} else {
				v.its.historyEdit = edit
			}
			v.poll()
			v.tick(v.e)
			if w := v.work(101); w.State != store.WorkActive || w.BlockedClass != "" || w.ReviewRounds != 3 || v.run(3).State != store.RunDispatched {
				t.Fatalf("after release: %+v", w)
			}
		})
	}
}

func TestHeldGrantAndReleaseSkipSupersededCandidate(t *testing.T) {
	v := newDeliveryEnv(t)
	v.delivered()
	if _, err := v.st.DB.Exec(`UPDATE work_item SET state='blocked', blocked_class='round-cap', review_rounds=2 WHERE issue_id=101`); err != nil {
		t.Fatal(err)
	}
	if _, err := v.st.DB.Exec(`INSERT INTO run (id, agent_key, issue_id, trigger, prompt, system_prompt, attempt, state)
 VALUES (2,'prior-agent',101,'delegation','','',1,'claimed'),
 (3,'coder',101,'delegation','','',1,'closed')`); err != nil {
		t.Fatal(err)
	}
	reader := &heldGrantReader{fakeGitHub: v.gh}
	v.e.SetHoldReaders(v.its, reader)
	id := v.triageDeliveryAction("grant_round")
	if err := v.e.ApplyTriageDelivery(v.ctx); err != nil {
		t.Fatal(err)
	}
	if result := v.triageResult(id); result != "refused" || len(reader.reads) != 0 {
		t.Fatalf("grant result = %s, GitHub reads = %v", result, reader.reads)
	}
	if _, err := v.st.DB.Exec(`UPDATE work_item SET blocked_class='decision', coder_hold_at=$1, coder_history_id=0, review_rounds=1 WHERE issue_id=101`, v.clk.Now()); err != nil {
		t.Fatal(err)
	}
	v.its.deferredProject = &itsaplan.Project{Assignees: []itsaplan.Assignee{{Kind: "member", Username: "joe", UserID: "member-1"}}}
	// Finish an admission pass before release so the test covers both
	// phases even when the admission worker wins the race with delivery.
	v.poll()
	if r := v.run(2); r.State != store.RunWaiting {
		t.Fatalf("superseded delegation before release: %+v", r)
	}
	active, err := v.st.CountActiveRuns(v.ctx, "prior-agent")
	if err != nil || active != 0 {
		t.Fatalf("prior agent active runs = %d, err = %v", active, err)
	}
	v.its.historyEdit = itsaplan.FeedItem{ID: 1, Action: "description", ActorUserID: "member-1"}
	v.poll()
	if w := v.work(101); w.State != store.WorkReview || w.ReviewRounds != 1 {
		t.Fatalf("after release: %+v", w)
	}
	var rounds int
	if err := v.st.DB.QueryRow(`SELECT count(*) FROM run WHERE issue_id=101 AND trigger='review'`).Scan(&rounds); err != nil {
		t.Fatal(err)
	}
	if rounds != 0 {
		t.Fatalf("release created %d review rounds", rounds)
	}
}

// TestTriageGrantRoundRefusesCriticalOrGate covers HOME-566: a critical
// finding or the human gate on the head refuses the grant.
func TestTriageGrantRoundRefusesCriticalOrGate(t *testing.T) {
	for _, finding := range []string{"critical", "gate"} {
		t.Run(finding, func(t *testing.T) {
			v := newDeliveryEnv(t)
			v.delivered()
			head := capRounds(v, 1)
			v.gh.check(head, "semgrep-review", 200, "failure")
			if finding == "gate" {
				v.gh.reviewerFindings(head, "human-gate:high")
			} else {
				v.gh.reviewerState(head, false, "critical")
			}
			v.poll()
			id := v.triageDeliveryAction("grant_round")
			if err := v.e.ApplyTriageDelivery(v.ctx); err != nil {
				t.Fatal(err)
			}
			if got := v.triageResult(id); got != "refused" {
				t.Fatalf("grant result = %s", got)
			}
			if w := v.work(101); w.GrantedRounds != 0 {
				t.Fatalf("work item = %+v", w)
			}
		})
	}
}

// TestTriageRecutOnCIAtCap covers Joe's 2026-12-01 decision: at the cap,
// pr-checks failing on the head re-cuts the PR in a fresh session. The
// reviewer does not review a head with failing checks (reviewAfterChecks),
// so the newest earlier review decides: no blocking finding re-cuts, a high
// finding refuses. A work item out of review is refused afterwards.
func TestTriageRecutOnCIAtCap(t *testing.T) {
	for _, tc := range []struct{ earlier, source string }{
		{"clean", "verdict"},
		{"high", "verdict"},
		// After a rebase, only the PR timeline names the reviewed heads.
		{"clean", "timeline"},
		{"high", "timeline"},
	} {
		earlier := tc.earlier
		t.Run(earlier+"/"+tc.source, func(t *testing.T) {
			v := newDeliveryEnv(t)
			goal := &fakeGoalReasons{issue: "HL-7", reasons: "Explain the retry path."}
			v.cfg.GoalReasons = goal
			v.cfg.Bindings[0].Review.MaxRecuts = 2
			v.cfg.Bindings[0].Review.RequiredChecks = append(v.cfg.Bindings[0].Review.RequiredChecks,
				dispatch.Check{Name: "pr-checks", StatusCreator: "buildbuddy"})
			v.e.Release()
			v.e = v.engine("connector-a")
			v.delivered()
			head := capRounds(v, 1)
			if earlier == "clean" {
				v.gh.check("sha-2", "semgrep-review", 200, "success")
			}
			for _, sha := range []string{"sha-1", "sha-2"} {
				if earlier == "clean" {
					v.gh.reviewerState(sha, false)
				} else {
					v.gh.reviewerState(sha, false, "high")
				}
			}
			if tc.source == "timeline" {
				if _, err := v.st.DB.Exec(`UPDATE work_item SET rebase_rounds=1 WHERE id=101`); err != nil {
					t.Fatal(err)
				}
			}
			if earlier == "clean" {
				v.gh.summarize("sha-2", "semgrep-review", "Deferred finding (`HL-7:goal:criterion-2`)")
			}
			// The connector records a verdict when it polls a reviewed head.
			for i, sha := range []string{"sha-1", "sha-2"} {
				if tc.source != "verdict" {
					break
				}
				if _, err := v.st.DB.Exec(`INSERT INTO review_verdict(pull_request_id,head_sha,number,conclusion,title,summary,completed_at)
 SELECT id,$1,number,'failure','t','s',now()+make_interval(secs=>$2) FROM pull_request WHERE number=1
 ON CONFLICT (pull_request_id,head_sha) DO UPDATE SET completed_at=excluded.completed_at`, sha, i); err != nil {
					t.Fatal(err)
				}
			}
			v.gh.status(head, "pr-checks", "buildbuddy", "failure")
			v.poll()
			id := v.triageDeliveryAction("recut")
			if err := v.e.ApplyTriageDelivery(v.ctx); err != nil {
				t.Fatal(err)
			}
			if earlier == "high" {
				if got := v.triageResult(id); got != "refused" {
					t.Fatalf("re-cut over a high finding = %s", got)
				}
				return
			}
			if got := v.triageResult(id); got != "done" {
				t.Fatalf("re-cut result = %s", got)
			}
			w := v.work(101)
			if w.Recuts != 1 || w.RecutPR != 1 || w.ReviewRounds != 0 {
				t.Fatalf("work item after the re-cut = %+v", w)
			}
			if prs := v.gh.PRs(); prs[0].pr.State != "closed" {
				t.Fatalf("re-cut PR = %s", prs[0].pr.State)
			}
			sends := v.kg.Sends()
			last := sends[len(sends)-1].msg
			if goal.calls() != 1 || goal.asked[0] != "sha-2" || !strings.Contains(last.Parts[0].Text, goal.reasons) {
				t.Fatalf("prior review feedback missing: heads=%v prompt=%s", goal.asked, last.Parts[0].Text)
			}
			if last.ContextID != "" || !strings.Contains(last.Parts[0].Text, "pr-checks still fails on its head") {
				t.Fatalf("re-cut send = %+v", last)
			}
			again := v.triageDeliveryAction("recut")
			if err := v.e.ApplyTriageDelivery(v.ctx); err != nil {
				t.Fatal(err)
			}
			if got := v.triageResult(again); got != "refused" {
				t.Fatalf("second re-cut result = %s", got)
			}
		})
	}
}

// TestTriageRecutNeedsACause covers HOME-566: a PR at the cap with green CI
// and no conflict or lost history is not re-cut.
func TestTriageRecutNeedsACause(t *testing.T) {
	v := newDeliveryEnv(t)
	v.delivered()
	head := capRounds(v, 1)
	v.gh.check(head, "semgrep-review", 200, "failure")
	v.gh.reviewerState(head, false, "medium")
	v.poll()
	id := v.triageDeliveryAction("recut")
	if err := v.e.ApplyTriageDelivery(v.ctx); err != nil {
		t.Fatal(err)
	}
	if got := v.triageResult(id); got != "refused" {
		t.Fatalf("re-cut result = %s", got)
	}
	if w := v.work(101); w.Recuts != 0 || w.State != store.WorkReview {
		t.Fatalf("work item = %+v", w)
	}
}

// TestTriageRecutOnCIAtCapNeverReviewed covers a capped, rebased PR whose
// checks failed on every head, so the reviewer, which waits for green
// checks, never reviewed it: no finding is known, and the re-cut goes ahead.
func TestTriageRecutOnCIAtCapNeverReviewed(t *testing.T) {
	v := newDeliveryEnv(t)
	v.cfg.Bindings[0].Review.MaxRecuts = 2
	v.cfg.Bindings[0].Review.RequiredChecks = append(v.cfg.Bindings[0].Review.RequiredChecks,
		dispatch.Check{Name: "pr-checks", StatusCreator: "buildbuddy"})
	v.e.Release()
	v.e = v.engine("connector-a")
	v.delivered()
	for i := 1; i <= 2; i++ {
		head := fmt.Sprintf("sha-%d", i)
		v.gh.status(head, "pr-checks", "buildbuddy", "failure")
		v.poll()
		v.gh.push("factory/HL-7", fmt.Sprintf("sha-%d", i+1), "fix: ci")
		v.kg.finish(v.kg.lastTask(), kagent.StateCompleted, "done", nil)
		v.clk.Advance(5 * time.Second)
		v.tick(v.e)
	}
	v.gh.status("sha-3", "pr-checks", "buildbuddy", "failure")
	v.poll()
	if w := v.work(101); w.ReviewRounds != 2 || w.State != store.WorkReview {
		t.Fatalf("work item at the cap = %+v", w)
	}
	// A rebase force-push is no cause to refuse: the timeline lists every head.
	if _, err := v.st.DB.Exec(`UPDATE work_item SET rebase_rounds=2 WHERE id=101`); err != nil {
		t.Fatal(err)
	}
	id := v.triageDeliveryAction("recut")
	if err := v.e.ApplyTriageDelivery(v.ctx); err != nil {
		t.Fatal(err)
	}
	if got := v.triageResult(id); got != "done" {
		t.Fatalf("re-cut of a never-reviewed PR = %s", got)
	}
	if w := v.work(101); w.Recuts != 1 {
		t.Fatalf("work item after the re-cut = %+v", w)
	}
}
