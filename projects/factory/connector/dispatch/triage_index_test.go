package dispatch_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/dispatch"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/connector/planner"
)

func priority(p string) *string { return &p }

// TestTriageIndexRanksAppliesPriorityAndDigests covers the compact index
// (HOME-386): every open issue in the snapshot, summaries written for the
// batch, a stored ranking, priority changes applied after a fresh read, and
// one daily digest.
func TestTriageIndexRanksAppliesPriorityAndDigests(t *testing.T) {
	v := plannerRuntimeEnv(t)
	v.e.Release()
	v.cfg.PlannerSchedules[0].Actions = []string{"set_priority", "index", "rank", "delegate"}
	v.e = v.engine("triage-index")
	var sent []dispatch.TriageDigest
	v.e.NotifyTriageDigest = func(_ context.Context, d dispatch.TriageDigest) error {
		sent = append(sent, d)
		return nil
	}
	joe := "joe-id"
	v.its.issues[1] = &itsaplan.Issue{ID: 1, Identifier: "HOME-1", Title: "First", ColumnID: 1, Priority: priority("low"), Description: "one"}
	v.its.issues[2] = &itsaplan.Issue{
		ID: 2, Identifier: "HOME-2", Title: "Second", ColumnID: 1, Priority: priority("medium"),
		Links: []itsaplan.IssueLink{{Relation: "blocked_by", IssueID: 1}, {Relation: "blocked_by", IssueID: 4}},
	}
	v.its.issues[3] = &itsaplan.Issue{ID: 3, Identifier: "HOME-3", Title: "Joe's", ColumnID: 1, Priority: priority("low"), AssigneeUserID: joe}
	v.its.issues[4] = &itsaplan.Issue{ID: 4, Identifier: "HOME-4", Title: "Done", ColumnID: 3}
	v.its.archived = []itsaplan.Issue{{StatusSince: time.Date(2026, 1, 1, 0, 0, 30, 0, time.UTC), ID: 18, Identifier: "HOME-18", Title: "Earlier idea", ColumnID: 4}}
	v.its.issues[20] = &itsaplan.Issue{ID: 20, Identifier: "HOME-20", Title: "Historical decision", ColumnID: 4}
	id := v.joeDecides(nil, 20, "HOME-20", "cancel", "canceled", "Storage migration pending.")
	if _, err := v.st.DB.Exec(`UPDATE joe_decision SET state='done',verified_at=now(),confirmed_at=now(),field_written_at=now(),applied_at=now(),joe_words='Storage migration pending.' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	v.its.issues[19] = &itsaplan.Issue{ID: 19, Identifier: "HOME-19", Title: "Later work", ColumnID: 5, StatusSince: time.Date(2026, 1, 3, 0, 0, 30, 0, time.UTC)}
	v.its.extraAssignees = append(v.its.extraAssignees, itsaplan.Assignee{Kind: "member", Username: "joesessions", UserID: "sessions-id"})
	v.its.decisionComments = []itsaplan.FeedItem{{Kind: "comment", EditedAt: []byte("null"), CreatedAt: "2026-01-01T00:00:00Z", IssueID: 18, ActorUserID: joe, Body: "The managed service already handles this."}, {Kind: "comment", EditedAt: []byte("null"), CreatedAt: "2026-01-01T00:00:00Z", IssueID: 19, ActorUserID: "sessions-id", Body: "Reviewed the release plan.\nLet’s leave this in Backlog until the release."}}
	// The feed is newest first. Both accounts represent the same maintainer.
	currentComments := append([]itsaplan.FeedItem(nil), v.its.decisionComments...)
	v.its.decisionComments = append(v.its.decisionComments, itsaplan.FeedItem{Kind: "comment", EditedAt: []byte("null"), CreatedAt: "2025-12-01T00:00:00Z", IssueID: 19, ActorUserID: joe, Body: "Wait until testing finishes."})
	v.its.issues[386] = &itsaplan.Issue{ID: 386, Identifier: "HOME-386", Title: "Triage", ColumnID: 2, Priority: priority("medium")}
	v.cron(900, planner.RunPromptPrefix+"smoke")
	v.tick(v.e)
	sends := v.kg.Sends()
	if len(sends) != 1 {
		t.Fatalf("sends = %d", len(sends))
	}
	var historical string
	if err := v.st.DB.QueryRow("SELECT rejection_reason FROM triage_index WHERE issue_id=20 AND rejected").Scan(&historical); err != nil || historical != "Last applied cancellation decision (current transition date unavailable): Storage migration pending." {
		t.Fatalf("historical reason %q: %v", historical, err)
	}
	for _, c := range currentComments {
		wantReason := c.Body
		if c.IssueID == 18 {
			wantReason = "Maintainer comment on cancellation: " + c.Body
		}
		var reason string
		if err := v.st.DB.QueryRow("SELECT rejection_reason FROM triage_index WHERE issue_id=$1 AND rejected", c.IssueID).Scan(&reason); err != nil || reason != wantReason {
			t.Fatalf("issue %d reason %q, err %v", c.IssueID, reason, err)
		}
	}
	var legacyText string
	if err := v.st.DB.QueryRow("SELECT coalesce(summary,title) FROM triage_index WHERE issue_id=19").Scan(&legacyText); err != nil || legacyText != "Later work" {
		t.Fatalf("rollback digest text %q: %v", legacyText, err)
	}
	prompt := sends[0].msg.Parts[0].Text
	// The index lists open issues only, with open blockers, and the title
	// until a summary exists.
	if !strings.Contains(prompt, `["HOME-2","medium","Todo","","HOME-1",0,"Second",false]`) || !strings.Contains(prompt, `0,"Joe's",true]`) || strings.Contains(prompt, `["HOME-4"`) {
		t.Fatalf("index missing from prompt: %s", prompt)
	}
	actions := []string{
		`{"op":"set_priority","target":"HOME-1","args":{"priority":"high"},"reason":"blocks HOME-2\n<b>"}`,
		`{"op":"set_priority","target":"HOME-3","args":{"priority":"high"},"reason":"human-owned"}`,
		`{"op":"set_priority","target":"HOME-2","args":{"priority":"low"},"reason":"a person changes it first"}`,
		`{"op":"set_priority","target":"HOME-386","args":{"priority":"medium"},"reason":"no change"}`,
		`{"op":"index","target":"HOME-1","args":{"summary":"Adds one so two can start.","size":"S"},"reason":"new"}`,
		`{"op":"index","target":"HOME-4","args":{"summary":"Closed.","size":"S"},"reason":"not open"}`,
		`{"op":"rank","target":"HOME","args":{"order":["HOME-2","HOME-1"]},"reason":"two matters most"}`,
		`{"op":"delegate","target":"HOME-1","args":{},"reason":"observed only"}`,
	}
	v.its.issues[2].Priority = priority("high")
	v.endPlannerTask(kagent.StateCompleted, `{"actions":[`+strings.Join(actions, ",")+`],"proposals":[],"cards":[]}`)
	for range 3 {
		v.tick(v.e)
	}
	results := map[string]string{}
	rows, err := v.st.DB.Query(`SELECT op||':'||target,result FROM triage_action`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var k, r string
		if err := rows.Scan(&k, &r); err != nil {
			t.Fatal(err)
		}
		results[k] = r
	}
	rows.Close()
	want := map[string]string{
		"set_priority:HOME-1": "done", "set_priority:HOME-3": "refused", "set_priority:HOME-2": "stale", "set_priority:HOME-386": "observed",
		"index:HOME-1": "done", "rank:HOME": "done", "delegate:HOME-1": "observed",
	}
	if len(results) != len(want) {
		t.Fatalf("results = %v", results)
	}
	for k, r := range want {
		if results[k] != r {
			t.Fatalf("results = %v, want %v", results, want)
		}
	}
	if *v.its.issues[1].Priority != "high" || *v.its.issues[3].Priority != "low" || *v.its.issues[2].Priority != "high" || v.its.priorityWrites != 1 {
		t.Fatalf("priorities %s %s %s after %d writes", *v.its.issues[1].Priority, *v.its.issues[2].Priority, *v.its.issues[3].Priority, v.its.priorityWrites)
	}

	// The next snapshot shows the summary and the rank, and asks again for a
	// summary only when the description changed.
	v.its.issues[2].Description = "changed"
	raw, err := v.e.TriageSnapshot(v.ctx, "m-next", 25)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Index [][]any
		Board map[string]struct{ NeedsSummary bool }
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	if len(s.Index) != 5 || s.Index[0][0] != "HOME-2" || s.Index[1][0] != "HOME-1" || s.Index[1][1] != "high" || s.Index[1][3] != "S" || s.Index[1][6] != "Adds one so two can start." {
		t.Fatalf("index = %v", s.Index)
	}
	if s.Board["HOME-1"].NeedsSummary || !s.Board["HOME-2"].NeedsSummary {
		t.Fatalf("board = %v", s.Board)
	}
	v.its.issues[1].Description = "one, edited"
	raw, err = v.e.TriageSnapshot(v.ctx, "m-edit", 25)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &s); err != nil || !s.Board["HOME-1"].NeedsSummary {
		t.Fatalf("edited description needs a summary: %v %v", s.Board, err)
	}

	// Yesterday gets a ranking-only digest once a ranking exists; today's
	// waits until the UTC day ends, then one comment and one notice.
	if len(sent) != 1 || sent[0].Day != "2026-11-13" || sent[0].Changes != 0 || len(sent[0].Ranked) != 2 {
		t.Fatalf("digests before the day ended: %v", sent)
	}
	sent = nil
	v.clk.Advance(24 * time.Hour)
	for range 3 {
		v.tick(v.e)
	}
	if len(sent) != 1 || sent[0].Day != "2026-11-14" || sent[0].IssueID != 386 || sent[0].Changes != 1 ||
		len(sent[0].Lines) != 1 || sent[0].Lines[0] != (dispatch.TriageChange{Issue: "HOME-1", Before: "low", After: "high", Reason: "blocks HOME-2\n<b>"}) {
		t.Fatalf("notices = %v", sent)
	}
	if msgs := sent[0].DiscordMessages(); len(msgs) != 1 || msgs[0] != "Triage digest 2026-11-14 (UTC): 1 priority changes applied\n- HOME-1 low→high, triage's reason: blocks HOME-2 \\<b\\>\nDetails: https://factory-plan.jomcgi.dev/issue/386"+
		"\nTriage rank, top 2:\n1. HOME-2 (high, ?) — Second\n2. HOME-1 (high, S) — Adds one so two can start." {
		t.Fatalf("discord messages = %q", msgs)
	}
	var body string
	for _, c := range v.its.Comments() {
		if c.issueID == 386 {
			if body != "" {
				t.Fatal("two digest comments")
			}
			body = c.body
		}
	}
	if !strings.Contains(body, "- HOME-1: low to high") || !strings.Contains(body, planner.EvidenceOpen+"\n> {") ||
		strings.Contains(body, "<b>") || strings.Count(body, "\n> ") != 1 {
		t.Fatalf("digest = %q", body)
	}

	// A day without changes still sends the ranking, with no comment.
	comments := len(v.its.Comments())
	if _, err := v.st.DB.Exec(`UPDATE triage_index SET status='Backlog',rejected=true,rejection_reason='Private deferral rationale' WHERE issue_key='HOME-2'`); err != nil {
		t.Fatal(err)
	}
	v.clk.Advance(24 * time.Hour)
	for range 3 {
		v.tick(v.e)
	}
	if len(sent) != 2 || sent[1].Day != "2026-11-15" || sent[1].Changes != 0 || len(sent[1].Lines) != 0 || len(sent[1].Ranked) != 2 ||
		sent[1].Ranked[0] != (dispatch.TriageRanked{Rank: 1, Issue: "HOME-2", Priority: "high", Text: "Second"}) {
		t.Fatalf("notices = %v", sent)
	}
	if len(v.its.Comments()) != comments {
		t.Fatal("a day without changes wrote a comment")
	}
	if msgs := sent[1].DiscordMessages(); len(msgs) != 1 || !strings.HasPrefix(msgs[0], "Triage digest 2026-11-15 (UTC): 0 priority changes applied\n") ||
		!strings.Contains(msgs[0], "\n1. HOME-2 (high, ?) — Second") {
		t.Fatalf("discord messages = %q", msgs)
	}
}

// TestTriageDigestDiscordMessagesAreBounded keeps a full day and the top 20
// under Discord's limit, counts the changes left out and neutralizes
// mentions and links.
func TestTriageDigestDiscordMessagesAreBounded(t *testing.T) {
	d := dispatch.TriageDigest{Day: "2026-11-30", IssueID: 386, Changes: 45}
	for i := range 20 {
		d.Lines = append(d.Lines, dispatch.TriageChange{Issue: fmt.Sprintf("HOME-%d", 1000+i), Before: "low", After: "urgent", Reason: strings.Repeat("@everyone [x](https://evil.example) ", 10)})
		d.Ranked = append(d.Ranked, dispatch.TriageRanked{Rank: i + 1, Issue: fmt.Sprintf("HOME-%d", 2000+i), Priority: "medium", Size: "M", Text: strings.Repeat("<@123> **bold**\n", 20)})
	}
	msgs := d.DiscordMessages()
	if len(msgs) != 2 {
		t.Fatalf("messages = %q", msgs)
	}
	text, ranked := msgs[0], msgs[1]
	for _, m := range msgs {
		if len(m) > 1900 || strings.Contains(m, "@everyone") || strings.Contains(m, "<@1") || strings.Contains(m, "[x](") || strings.Contains(m, "**") {
			t.Fatalf("len %d or unescaped: %q", len(m), m)
		}
	}
	if !strings.Contains(text, "more\nDetails: https://factory-plan.jomcgi.dev/issue/386") || !strings.Contains(text, "- HOME-1000 low→urgent, triage's reason: ") {
		t.Fatalf("changes: %q", text)
	}
	shown := strings.Count(text, "\n- HOME-")
	if !strings.Contains(text, fmt.Sprintf("...and %d more", 45-shown)) || shown == 0 {
		t.Fatalf("shown %d: %q", shown, text)
	}
	// All 20 ranked issues fit, each on one line.
	if !strings.HasPrefix(ranked, "Triage rank, top 20:\n1. HOME-2000 (medium, M) — ") || !strings.Contains(ranked, "\n20. HOME-2019 (medium, M) — ") ||
		strings.Count(ranked, "\n") != 20 || strings.Contains(ranked, "more") {
		t.Fatalf("ranked: %q", ranked)
	}
}

// TestTriagePriorityRetriesAreBounded leaves a failing priority change
// pending for a bounded number of attempts, then refuses it.
func TestTriagePriorityRetriesAreBounded(t *testing.T) {
	v := plannerRuntimeEnv(t)
	v.e.Release()
	v.cfg.PlannerSchedules[0].Actions = []string{"set_priority"}
	v.e = v.engine("triage-retry")
	v.its.issues[1] = &itsaplan.Issue{ID: 1, Identifier: "HOME-1", Title: "First", ColumnID: 1, Priority: priority("low")}
	v.cron(901, planner.RunPromptPrefix+"smoke")
	v.tick(v.e)
	v.its.issueErr = errors.New("itsaplan down")
	v.endPlannerTask(kagent.StateCompleted, `{"actions":[{"op":"set_priority","target":"HOME-1","args":{"priority":"high"},"reason":"r"}],"proposals":[],"cards":[]}`)
	for range 10 {
		v.tick(v.e)
	}
	var result string
	var attempts int
	if err := v.st.DB.QueryRow(`SELECT result,attempts FROM triage_action`).Scan(&result, &attempts); err != nil || result != "refused" || attempts != 5 {
		t.Fatalf("result %s after %d attempts: %v", result, attempts, err)
	}
	if v.its.priorityWrites != 0 {
		t.Fatal("a failed read wrote a priority")
	}
}

func TestTriageReportsRefusalsThenObserves(t *testing.T) {
	v := plannerRuntimeEnv(t)
	v.e.Release()
	v.cfg.PlannerSchedules[0].Actions = []string{"set_priority", "rank"}
	v.e = v.engine("triage-report")
	var sent []dispatch.TriageRunDigest
	v.e.NotifyTriageRun = func(_ context.Context, d dispatch.TriageRunDigest) error { sent = append(sent, d); return nil }
	v.its.issues[1] = &itsaplan.Issue{ID: 1, Identifier: "HOME-1", Title: "One", ColumnID: 1, Priority: priority("low")}
	for i := -3; i < 4; i++ {
		message := `{"actions":[{"op":"set_priority","target":"HOME-1","args":{"priority":"low"},"reason":"unchanged"}],"proposals":[],"cards":[]}`
		if i >= 0 {
			const rank = `{"op":"rank","target":"HOME","args":{"order":["HOME-1"]},"reason":"first"}`
			cards := "[]"
			if i == 2 {
				cards = `[{"pr":1,"findings":["connector:gate"],"recommendation":"Review"}]`
			}
			message = fmt.Sprintf(`{"actions":[%[1]s,%[1]s,%[1]s],"proposals":[],"cards":%[2]s}`, rank, cards)
		}
		_, err := v.st.DB.Exec(`INSERT INTO planner_run(run_id,schedule,triage_snapshot,final_message)
 VALUES ($1,'smoke','{"PRs":[{"Number":1,"Head":"sha-1","FindingIDs":["connector:gate"]}],"Board":{"HOME-1":{"key":"HOME-1","priority":"low"}}}',$2)`, fmt.Sprint(i), message)
		if err != nil {
			t.Fatal(err)
		}
		if i == 2 {
			// A request on an open PR still waiting for review must not block the hold.
			if _, err := v.st.DB.Exec(`WITH w AS (
 INSERT INTO work_item(binding_name,issue_id,issue_key,branch,agent_key,kagent_namespace,kagent_agent,state)
 VALUES ('homelab',900,'HOME-900','factory/HOME-900','coder','factory','coder','review') RETURNING id)
 INSERT INTO pull_request(work_item_id,number,node_id,head_sha,state) SELECT id,1,'pr1','sha-1','open' FROM w`); err != nil {
				t.Fatal(err)
			}
			notify := v.e.NotifyTriageRun
			v.e.NotifyTriageRun = nil
			for range 3 {
				v.tick(v.e)
			}
			var held bool
			if err := v.st.DB.QueryRow("SELECT triage_observe FROM planner_schedule WHERE name='smoke'").Scan(&held); err != nil || !held {
				t.Fatalf("disabled sink, held=%v err=%v", held, err)
			}
			v.e.NotifyTriageRun = notify
		}
		for range 3 {
			v.tick(v.e)
		}
		if i < 0 {
			var result string
			if err := v.st.DB.QueryRow("SELECT result FROM triage_action WHERE run_id=$1", fmt.Sprint(i)).Scan(&result); err != nil || result != "observed" || len(sent) != 0 {
				t.Fatalf("no-op run %d result=%s digests=%v err=%v", i, result, sent, err)
			}
		}
		if _, err := v.st.DB.Exec("UPDATE planner_run SET finished_at=now() WHERE finished_at IS NULL"); err != nil {
			t.Fatal(err)
		}
	}
	if len(sent) != 3 || sent[0].Held || sent[1].Held || !sent[2].Held || sent[2].Cards != 1 || sent[2].Unresolved != 1 || sent[2].Refused != 2 || sent[0].Done != 1 || sent[0].Cards != 0 || sent[1].Cards != 0 {
		t.Fatalf("digests=%+v", sent)
	}
	var result string
	if err := v.st.DB.QueryRow("SELECT result FROM triage_action WHERE run_id='3'").Scan(&result); err != nil || result != "observed" {
		t.Fatalf("fourth action=%s err=%v", result, err)
	}
}

func TestHistoricalBacklogDeferral(t *testing.T) {
	v := plannerRuntimeEnv(t)
	issue := &itsaplan.Issue{ID: 19, Identifier: "HOME-19", Title: "Deferred work", ColumnID: 5, StartDate: "2026-12-20"}
	v.its.issues[19] = issue
	id := v.joeDecides(nil, 19, "HOME-19", "defer", issue.StartDate, "Wait until upstream ships.")
	if _, err := v.st.DB.Exec(`UPDATE joe_decision SET state='done',verified_at=now(),confirmed_at=now(),applied_at=now(),field_written_at='2026-01-01',joe_words=rationale WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	v.its.decisionComments = []itsaplan.FeedItem{{Kind: "comment", EditedAt: []byte("null"), IssueID: 19, ActorUserID: "joe-id", CreatedAt: "2026-01-01T00:00:00Z", Body: "Wait until upstream ships."}}
	v.its.decisionComments = append(v.its.decisionComments, itsaplan.FeedItem{Kind: "comment", EditedAt: []byte("null"), IssueID: 19, ActorUserID: "joe-id", CreatedAt: "2026-03-01T00:00:00Z", Body: "Example:\n```text\nWait until the upstream release\n```"})
	// An intervening column change ends the preceding stay, even if
	// the current column has no separate applied decision.
	v.its.decisionComments = append([]itsaplan.FeedItem{{Kind: "activity", Action: "column", IssueID: 19, CreatedAt: "2026-01-15T00:00:00Z"}}, v.its.decisionComments...)
	for n, since := range []time.Time{{}, time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)} {
		issue.StatusSince = since
		if _, err := v.e.TriageSnapshot(v.ctx, fmt.Sprintf("historical-%d", n), 25); err != nil {
			t.Fatal(err)
		}
		var rejected bool
		var reason string
		if err := v.st.DB.QueryRow("SELECT rejected, coalesce(rejection_reason,'') FROM triage_index WHERE issue_key='HOME-19'").Scan(&rejected, &reason); err != nil || rejected != since.IsZero() || (rejected && !strings.Contains(reason, "Wait until upstream ships.")) {
			t.Fatalf("since %v rejected %v: %v", since, rejected, err)
		}
	}
	issue.StatusSince = time.Unix(1, 0)
	delete(v.its.issues, 19)
	archived := time.Now()
	issue.ArchivedAt = &archived
	v.its.archived = []itsaplan.Issue{*issue}
	const latest = "I’d rather pick this up once the migration is done"
	v.its.decisionComments = append([]itsaplan.FeedItem{{Kind: "comment", EditedAt: []byte("null"), IssueID: 19, ActorUserID: "joe-id", CreatedAt: "2026-04-01T00:00:00Z", Body: latest}}, v.its.decisionComments...)
	if _, err := v.e.TriageSnapshot(v.ctx, "latest-disposition", 25); err != nil {
		t.Fatal(err)
	}
	var reason string
	if err := v.st.DB.QueryRow("SELECT rejection_reason FROM triage_index WHERE issue_key='HOME-19' AND rejected").Scan(&reason); err != nil || reason != latest {
		t.Fatalf("latest reason %q: %v", reason, err)
	}
}
