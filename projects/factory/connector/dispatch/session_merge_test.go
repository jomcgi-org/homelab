package dispatch_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/jomcgi/homelab/projects/factory/connector/dispatch"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
)

func (f *fakeItsaplan) GetIssueByNumber(ctx context.Context, project string, number int64) (*itsaplan.Issue, error) {
	f.mu.Lock()
	var id int64
	for i, is := range f.issues {
		if is.Identifier == project+"-"+strconv.FormatInt(number, 10) {
			id = i
		}
	}
	f.mu.Unlock()
	if id == 0 {
		return nil, itsaplan.ErrNotFound
	}
	return f.GetIssue(ctx, id)
}

func (g *fakeGitHub) PullRequestCommits(_ context.Context, _ string, number int, head string) ([]github.PullRequestCommit, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls++
	commits := g.commits[number]
	if len(commits) == 0 || commits[len(commits)-1].SHA != head {
		return nil, fmt.Errorf("PR %d commits do not end at %s", number, head)
	}
	return append([]github.PullRequestCommit(nil), commits...), nil
}

// sessionEnv is newEnv with the session merge healer on for project HL.
func sessionEnv(t *testing.T) *env {
	t.Helper()
	return sessionEnvForProject(t, "HL")
}

func sessionEnvForProject(t *testing.T, project string) *env {
	t.Helper()
	v := newEnv(t)
	v.gh = newFakeGitHub()
	v.gh.commits = map[int][]github.PullRequestCommit{}
	v.its.extraAssignees = []itsaplan.Assignee{
		{UserID: "sessions-id", Username: "joesessions", Kind: "member"},
		{UserID: "ana-id", Username: "ana", Kind: "member"},
	}
	v.its.projectLabels = []itsaplan.ProjectLabel{{ID: 9, Name: "human"}}
	v.cfg.Bindings[0].ItsaplanProject = project
	v.cfg.SessionMerges = &dispatch.SessionMerges{
		Project: project, Interval: 10 * time.Minute, Lookback: 72 * time.Hour, StuckAfter: time.Hour, SessionUser: "joesessions",
		OwnerUser: "joe", OwnerLogin: "jomcgi",
	}
	v.e.Release()
	v.e = v.engine("session-merges")
	return v
}

// issue adds an open issue in the started column.
func (v *env) issue(id int64, key, assignee string, labels ...int64) {
	v.its.mu.Lock()
	defer v.its.mu.Unlock()
	v.its.issues[id] = &itsaplan.Issue{
		ID: id, Identifier: key, ColumnID: 2, Title: "Issue " + key,
		AssigneeUserID: assignee, LabelIDs: labels, Links: []itsaplan.IssueLink{},
	}
}

// merge lists a merged session PR by Joe's account with one commit.
func (v *env) merge(number int, body, commitMessage string) {
	v.mergeBy(number, "jomcgi", body, commitMessage)
}

// mergeBy is merge with another PR author.
func (v *env) mergeBy(number int, author, body, commitMessage string) {
	sha := fmt.Sprintf("%040d", number)
	pr := github.PullRequest{
		Number: number, URL: fmt.Sprintf("https://github.com/jomcgi-org/homelab/pull/%d", number),
		State: "closed", Merged: true, HeadSHA: sha, BaseRef: "main", Title: "fix: session work", Body: body,
		Author: author, MergeSHA: fmt.Sprintf("%040x", number),
	}
	c := github.PullRequestCommit{SHA: sha}
	c.Commit.Message = commitMessage
	c.Commit.Author.Email = "noreply@example.com"
	v.gh.mu.Lock()
	v.gh.mergedListing = append(v.gh.mergedListing, pr)
	v.gh.commits[number] = []github.PullRequestCommit{c}
	v.gh.mu.Unlock()
}

func (v *env) ticks(n int) {
	v.t.Helper()
	for range n {
		v.tick(v.e)
	}
}

func (v *env) outcome(number int, key string) string {
	v.t.Helper()
	var o string
	if err := v.st.DB.QueryRow(`SELECT outcome || coalesce('/' || reason, '') FROM session_merge
		WHERE number = $1 AND issue_key = $2`, number, key).Scan(&o); err != nil {
		return "none"
	}
	return o
}

func (v *env) commentsOn(id int64) []string {
	var out []string
	for _, c := range v.its.Comments() {
		if c.issueID == id {
			out = append(out, c.body)
		}
	}
	return out
}

func (v *env) movesOf(id int64) []int64 {
	var out []int64
	for _, m := range v.its.Moves() {
		if m.issueID == id {
			out = append(out, m.columnID)
		}
	}
	return out
}

func sessionCount(v *env, outcome, reason string) float64 {
	return testutil.ToFloat64(v.m.SessionMerges.WithLabelValues(outcome, reason))
}

func TestClosingKeysReadOnlyCloseLines(t *testing.T) {
	body := "## Why\nFixes the alert. Closes HOME-9 in prose is not a line.\n\nCloses HOME-1, HOME-2.\nRefs HOME-3. Parent HOME-4.\n" +
		"```text\nCloses HOME-5\n```\nCloses INTSEC-7\nCloses HOME-10. Refs HOME-11, HOME-1.\nCloses HOME-12. See HOME-13.\nCloses HOME-14. Refs\n"
	closes, related := dispatch.ClosingKeys(body, "feat: x\n\nRefs HOME-1\nCloses: HOME-6")
	if want := []string{"HOME-1", "HOME-2", "INTSEC-7", "HOME-10", "HOME-14", "HOME-6"}; !slices.Equal(closes, want) {
		t.Fatalf("closes = %v, want %v", closes, want)
	}
	if want := []string{"HOME-3", "HOME-4", "HOME-11"}; !slices.Equal(related, want) {
		t.Fatalf("related = %v, want %v", related, want)
	}
	if dispatch.SessionActivation("Closes HOME-1") || dispatch.SessionActivation("Activation: none.") {
		t.Fatal("no line or none must leave no step")
	}
	if !dispatch.SessionActivation("x\n\nActivation: enable the flag after the chart deploys") {
		t.Fatal("a step must be pending")
	}
}

func TestSessionMergeClosesIssueOnce(t *testing.T) {
	v := sessionEnv(t)
	v.issue(101, "HL-7", "sessions-id")
	v.issue(102, "HL-8", "")
	v.merge(50, "Closes HL-7\n\nRefs HL-8", "fix: x\n\nRefs HL-7")
	v.ticks(3)
	if got := v.movesOf(101); !slices.Equal(got, []int64{3}) {
		t.Fatalf("HL-7 moves = %v, want Done once", got)
	}
	cs := v.commentsOn(101)
	if len(cs) != 1 || !strings.Contains(cs[0], "Merged: HL-7 is done.") || !strings.Contains(cs[0], "pull/50") ||
		!strings.Contains(cs[0], "session merge healer") || !strings.Contains(cs[0], "started by start") {
		t.Fatalf("HL-7 comments = %q", cs)
	}
	if len(v.movesOf(102)) != 0 || len(v.commentsOn(102)) != 0 {
		t.Fatal("a Refs line must leave HL-8 unchanged")
	}
	if got := v.outcome(50, "HL-7"); got != "done" {
		t.Fatalf("outcome = %s", got)
	}
	if sessionCount(v, "done", "") != 1 || sessionCount(v, "skipped", "related_only") != 1 {
		t.Fatal("metrics must count the close and the related-only reference")
	}
	// A person reopens it; repeated scans and events never move it again.
	v.its.moveTo(101, 2, "")
	v.clk.Advance(11 * time.Minute)
	v.ticks(3)
	if got := v.movesOf(101); len(got) != 1 {
		t.Fatalf("HL-7 moved %d times, want once", len(got))
	}
}

func TestSessionMergeCommitRefsVisibility(t *testing.T) {
	v := sessionEnvForProject(t, "HOME")
	v.issue(101, "HOME-7", "sessions-id")
	v.merge(50, "See https://factory-plan.jomcgi.dev/issue/103 and other-9.\nCloses HOME-7", "fix: session work\n\nRefs OTHER-8")
	v.ticks(3)

	const countRows = `SELECT count(*) FROM outbox WHERE dedupe_key IN
		('session-merge/homelab/50/HOME-7','comment/session-merge/homelab/50/HOME-7')`
	for _, login := range []string{"bosun_reader", "bosun_gloves_reader"} {
		db, err := sql.Open("postgres", strings.Replace(v.dsn, "user=factory_connector", "user="+login, 1))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		for _, key := range []string{"OTHER-8", "OTHER-9", "OTHER-10"} {
			for _, withheld := range []bool{true, false} {
				if _, err := v.st.DB.Exec(`INSERT INTO factory_private.issue_withheld (issue_key, issue_id, withheld)
					VALUES ($1, CASE WHEN $1 = 'OTHER-10' THEN 103 ELSE 102 END, $2) ON CONFLICT (issue_key) DO UPDATE SET withheld = excluded.withheld`, key, withheld); err != nil {
					t.Fatal(err)
				}
				want := 2
				if withheld {
					want = 0
				}
				var rows int
				if err := db.QueryRow(countRows).Scan(&rows); err != nil || rows != want {
					t.Fatalf("%s with %s withheld=%t reads %d rows, want %d: %v", login, key, withheld, rows, want, err)
				}
			}
		}
	}
}

func TestSessionMergeLeavesHumanAndClosedIssues(t *testing.T) {
	v := sessionEnv(t)
	v.issue(101, "HL-1", "ana-id") // a person's, no delegate
	v.issue(102, "HL-2", "", 9)    // human label
	v.issue(103, "HL-3", "")       // already done
	v.its.moveTo(103, 3, "")
	v.merge(51, "Closes HL-1, HL-2, HL-3, HL-404", "fix: y")
	v.ticks(3)
	for _, id := range []int64{101, 102, 103} {
		if len(v.movesOf(id)) != 0 || len(v.commentsOn(id)) != 0 {
			t.Fatalf("issue %d changed", id)
		}
	}
	for key, want := range map[string]string{
		"HL-1": "skipped/human_owned", "HL-2": "skipped/human_owned",
		"HL-3": "skipped/already_done", "HL-404": "skipped/not_found",
	} {
		if got := v.outcome(51, key); got != want {
			t.Errorf("%s outcome = %s, want %s", key, got, want)
		}
	}
}

func TestSessionMergeActivationFollowup(t *testing.T) {
	v := sessionEnv(t)
	v.issue(101, "HL-7", "")
	v.merge(52, "Closes HL-7\nActivation: turn the healer on after the chart deploys", "feat: z")
	v.ticks(4)
	if len(v.movesOf(101)) != 0 {
		t.Fatal("the parent must stay open while the step is pending")
	}
	if v.its.activationCreates != 1 {
		t.Fatalf("follow-ups = %d, want 1", v.its.activationCreates)
	}
	follow := v.its.issues[1001]
	if !strings.HasPrefix(follow.Title, "Activate HL-7: ") || !strings.Contains(follow.Description, "session-merge=jomcgi-org/homelab#52 issue=HL-7") ||
		follow.DelegateUserID != nil || len(follow.Links) != 1 || follow.Links[0].Issue.ID != 101 {
		t.Fatalf("follow-up = %+v", follow)
	}
	if got := v.outcome(52, "HL-7"); got != "followup/HL-1001" {
		t.Fatalf("outcome = %s", got)
	}
	cs := v.commentsOn(101)
	if len(cs) != 1 || !strings.Contains(cs[0], "still needs activation") || !strings.Contains(cs[0], "HL-1001") {
		t.Fatalf("comments = %q", cs)
	}
	// Repeated observations neither create nor move.
	v.clk.Advance(6 * time.Minute)
	v.ticks(2)
	if v.its.activationCreates != 1 || len(v.movesOf(101)) != 0 {
		t.Fatal("observation must not write")
	}
	// The follow-up completes: the parent moves to Done.
	v.its.moveTo(1001, 3, "")
	v.clk.Advance(6 * time.Minute)
	v.ticks(3)
	if got := v.movesOf(101); !slices.Equal(got, []int64{3}) {
		t.Fatalf("parent moves = %v, want Done", got)
	}
	if got := v.outcome(52, "HL-7"); got != "done" {
		t.Fatalf("outcome = %s", got)
	}
}

func TestSessionMergePeriodicScanFindsMissedWebhook(t *testing.T) {
	v := sessionEnv(t)
	v.issue(101, "HL-7", "")
	v.ticks(1) // the start scan finds nothing
	v.merge(53, "Closes HL-7", "fix: w")
	v.ticks(3) // no webhook: nothing happens before the interval
	if len(v.movesOf(101)) != 0 {
		t.Fatal("closed before any scan")
	}
	v.clk.Advance(10 * time.Minute)
	v.ticks(3)
	if got := v.movesOf(101); !slices.Equal(got, []int64{3}) {
		t.Fatalf("moves = %v, want Done after the periodic scan", got)
	}
	if testutil.ToFloat64(v.m.SessionMergeScans.WithLabelValues("periodic")) != 1 {
		t.Fatal("periodic scan not counted")
	}
}

func TestSessionMergeWebhookStartsScan(t *testing.T) {
	v := sessionEnv(t)
	v.cfg.GitHubFacts = true
	v.e.Release()
	v.e = v.engine("session-merges-facts")
	v.issue(101, "HL-7", "")
	v.ticks(1)
	v.merge(54, "Closes HL-7", "fix: v")
	if _, err := v.st.DB.Exec(`INSERT INTO github_fact(repository,kind,object_key,source_version,fact,refresh,change_version)
		VALUES (1,'pull_request','[54]',1,'{"merged":true,"state":"closed"}',false,nextval('github_change'))`); err != nil {
		t.Fatal(err)
	}
	v.ticks(3)
	if got := v.movesOf(101); !slices.Equal(got, []int64{3}) {
		t.Fatalf("moves = %v, want Done before the interval", got)
	}
	if !strings.Contains(v.commentsOn(101)[0], "started by webhook") {
		t.Fatal("comment must name the webhook")
	}
}

func TestSessionMergeGivesUpThenClearsStuck(t *testing.T) {
	v := sessionEnv(t)
	v.issue(101, "HL-7", "")
	v.its.columnsErr = errors.New("itsaplan down")
	v.merge(55, "Closes HL-7", "fix: u")
	for range 30 {
		v.e.Tick(v.ctx) //nolint:errcheck // phases fail while itsaplan is down
		v.clk.Advance(11 * time.Minute)
	}
	if got := v.outcome(55, "HL-7"); !strings.HasPrefix(got, "error/") {
		t.Fatalf("outcome = %s, want error", got)
	}
	v.e.Tick(v.ctx) //nolint:errcheck
	if testutil.ToFloat64(v.m.SessionMergesStuck) != 1 {
		t.Fatal("a given-up issue must count as stuck")
	}
	// A person closes it; the next scan settles the row and the gauge clears.
	v.its.columnsErr = nil
	v.its.moveTo(101, 3, "")
	v.clk.Advance(11 * time.Minute)
	v.ticks(1)
	if got := v.outcome(55, "HL-7"); got != "skipped/closed_elsewhere" || testutil.ToFloat64(v.m.SessionMergesStuck) != 0 {
		t.Fatalf("outcome = %s, stuck = %v", got, testutil.ToFloat64(v.m.SessionMergesStuck))
	}
}

func TestSessionMergeWaitsForAnOpenActivateBlocker(t *testing.T) {
	v := sessionEnv(t)
	v.issue(101, "HL-7", "")
	v.issue(900, "HL-900", "")
	v.its.moveTo(900, 1, "")
	v.its.mu.Lock()
	l := itsaplan.IssueLink{Kind: "blocks", Direction: "inward"}
	l.Issue.ID, l.Issue.Title = 900, "Activate HL-7: earlier step"
	v.its.issues[101].Links = []itsaplan.IssueLink{l}
	v.its.mu.Unlock()
	v.merge(56, "Closes HL-7", "fix: later PR, no step")
	v.ticks(4)
	if len(v.movesOf(101)) != 0 || v.its.activationCreates != 0 {
		t.Fatal("an open Activate blocker must keep the parent open and be reused")
	}
	if got := v.outcome(56, "HL-7"); got != "followup/HL-900" {
		t.Fatalf("outcome = %s", got)
	}
}

func TestSessionMergeReadsActivationFromEveryCommit(t *testing.T) {
	v := sessionEnv(t)
	v.issue(101, "HL-7", "")
	v.merge(57, "fix", "fix: head")
	first := github.PullRequestCommit{SHA: "first"}
	first.Commit.Message = "feat: x\n\nCloses HL-7\nActivation: apply the migration"
	first.Commit.Author.Email = "noreply@example.com"
	v.gh.mu.Lock()
	v.gh.commits[57] = append([]github.PullRequestCommit{first}, v.gh.commits[57]...)
	v.gh.mu.Unlock()
	v.ticks(4)
	if len(v.movesOf(101)) != 0 || v.its.activationCreates != 1 {
		t.Fatalf("moves %v, follow-ups %d: a step in any commit must file a follow-up", v.movesOf(101), v.its.activationCreates)
	}
}

func TestSessionMergeUnreadablePRDoesNotBlockOthers(t *testing.T) {
	v := sessionEnv(t)
	v.issue(101, "HL-7", "")
	v.issue(102, "HL-8", "")
	v.merge(58, "Closes HL-8", "fix: a")
	v.gh.mu.Lock()
	delete(v.gh.commits, 58) // commit reads fail
	v.gh.mu.Unlock()
	v.merge(59, "Closes HL-7", "fix: b")
	for range 3 {
		v.e.Tick(v.ctx) //nolint:errcheck // the unreadable PR fails the phase
	}
	if got := v.movesOf(101); !slices.Equal(got, []int64{3}) {
		t.Fatalf("HL-7 moves = %v, want Done despite the unreadable PR", got)
	}
	// After three failed scans the body alone decides.
	for range 4 {
		v.clk.Advance(11 * time.Minute)
		for range 3 {
			v.e.Tick(v.ctx) //nolint:errcheck
		}
	}
	if got := v.movesOf(102); !slices.Equal(got, []int64{3}) {
		t.Fatalf("HL-8 moves = %v, want Done from the body", got)
	}
}

func TestSessionMergeJoeOwnership(t *testing.T) {
	v := sessionEnv(t)
	v.issue(101, "HL-1", "joe-id") // Joe's, no delegate: his own PR closes it
	v.issue(102, "HL-2", "joe-id") // Joe's, no delegate: another author's PR does not
	v.issue(103, "HL-3", "joe-id", 9)
	v.merge(60, "Closes HL-1, HL-3", "fix: joe")
	v.mergeBy(61, "someone", "Closes HL-2", "fix: other")
	v.ticks(4)
	if got := v.movesOf(101); !slices.Equal(got, []int64{3}) {
		t.Fatalf("HL-1 moves = %v, want Done: Joe's Closes line is his instruction", got)
	}
	for _, id := range []int64{102, 103} {
		if len(v.movesOf(id)) != 0 || len(v.commentsOn(id)) != 0 {
			t.Fatalf("issue %d changed", id)
		}
	}
	for key, want := range map[string]string{"HL-1": "done", "HL-3": "skipped/human_owned"} {
		if got := v.outcome(60, key); got != want {
			t.Errorf("%s outcome = %s, want %s", key, got, want)
		}
	}
	if got := v.outcome(61, "HL-2"); got != "skipped/human_owned" {
		t.Errorf("HL-2 outcome = %s", got)
	}
}

func TestSessionMergeOwnerRuleOff(t *testing.T) {
	v := sessionEnv(t)
	v.cfg.SessionMerges.OwnerUser, v.cfg.SessionMerges.OwnerLogin = "", ""
	v.e.Release()
	v.e = v.engine("session-merges-owner-off")
	v.issue(101, "HL-1", "joe-id")
	v.merge(62, "Closes HL-1", "fix: joe")
	v.ticks(4)
	if got := v.outcome(62, "HL-1"); got != "skipped/human_owned" || len(v.movesOf(101)) != 0 {
		t.Fatalf("outcome = %s, moves = %v: without the owner rule Joe's issue is his", got, v.movesOf(101))
	}
}

func TestSessionMergeSeedsSkipReasons(t *testing.T) {
	v := sessionEnv(t)
	// Every reason exists at zero before the first skip, so increase() sees
	// the first one after a restart.
	if n := testutil.CollectAndCount(v.m.SessionMerges, "factory_connector_session_merges_total"); n != len(dispatch.SessionMergeSkipReasons)+3 {
		t.Fatalf("series = %d, want every skip reason seeded", n)
	}
}

func TestSessionMergeUnclosedCountsSkipsUntilResolved(t *testing.T) {
	v := sessionEnv(t)
	v.issue(101, "HL-1", "ana-id")
	v.issue(102, "HL-2", "ana-id")
	v.merge(63, "Closes HL-1, HL-2", "fix: x")
	v.ticks(3)
	unclosed := func() float64 { return testutil.ToFloat64(v.m.SessionMergesUnclosed) }
	if unclosed() != 0 {
		t.Fatal("a skip counts only after StuckAfter")
	}
	v.clk.Advance(61 * time.Minute)
	v.ticks(1)
	if unclosed() != 2 {
		t.Fatalf("unclosed = %v, want 2 skipped issues still open", unclosed())
	}
	// A person closes one, and moves the other after the scan.
	v.its.moveTo(101, 3, "")
	v.its.mu.Lock()
	v.its.issues[102].StatusSince = v.clk.Now()
	v.its.mu.Unlock()
	v.clk.Advance(11 * time.Minute)
	v.ticks(1)
	if unclosed() != 0 {
		t.Fatalf("unclosed = %v, want 0 after a person acted", unclosed())
	}
	if len(v.movesOf(102)) != 0 {
		t.Fatal("the healer must not write a person's issue")
	}
}

func TestSessionMergeUnclosedWindowEnds(t *testing.T) {
	v := sessionEnv(t)
	v.issue(101, "HL-1", "ana-id")
	v.merge(64, "Closes HL-1", "fix: x")
	v.ticks(3)
	v.clk.Advance(2 * time.Hour)
	v.ticks(1)
	if testutil.ToFloat64(v.m.SessionMergesUnclosed) != 1 {
		t.Fatal("want the open skip counted")
	}
	v.clk.Advance(23 * time.Hour)
	v.ticks(1)
	if testutil.ToFloat64(v.m.SessionMergesUnclosed) != 0 {
		t.Fatal("a skip counts for 24 h only")
	}
}

func (g *fakeGitHub) PullRequestComments(_ context.Context, _ string, _ int, before func() error) ([]github.Comment, error) {
	if err := before(); err != nil {
		return nil, err
	}
	if g.mediumAuthStatus != 0 {
		return nil, &github.HTTPError{Status: g.mediumAuthStatus}
	}
	return nil, errors.New("authorization unavailable")
}
