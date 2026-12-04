package dispatch_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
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
		ID: 2, Identifier: "HOME-2", Title: "Second", UpdatedAt: "2026-12-01T12:30:00Z", ColumnID: 1, Priority: priority("medium"),
		Links: []itsaplan.IssueLink{{Relation: "blocked_by", IssueID: 1}, {Relation: "blocked_by", IssueID: 4}},
	}
	v.its.issues[3] = &itsaplan.Issue{ID: 3, Identifier: "HOME-3", Title: "Joe's", ColumnID: 1, Priority: priority("low"), AssigneeUserID: joe}
	v.its.issues[4] = &itsaplan.Issue{ID: 4, Identifier: "HOME-4", Title: "Done", ColumnID: 3}
	v.its.issues[386] = &itsaplan.Issue{ID: 386, Identifier: "HOME-386", Title: "Triage", ColumnID: 2, Priority: priority("medium")}
	v.cron(900, planner.RunPromptPrefix+"smoke")
	v.tick(v.e)
	sends := v.kg.Sends()
	if len(sends) != 1 {
		t.Fatalf("sends = %d", len(sends))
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
	v.its.issues[2].UpdatedAt = "2026-12-01T12:31:00Z"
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
		"set_priority:HOME-1": "done", "set_priority:HOME-3": "refused", "set_priority:HOME-2": "stale", "set_priority:HOME-386": "refused",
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
	if *v.its.issues[1].Priority != "high" || *v.its.issues[3].Priority != "low" || *v.its.issues[2].Priority != "medium" || v.its.priorityWrites != 1 {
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
	if len(s.Index) != 4 || s.Index[0][0] != "HOME-2" || s.Index[1][0] != "HOME-1" || s.Index[1][1] != "high" || s.Index[1][3] != "S" || s.Index[1][6] != "Adds one so two can start." {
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
		"\nTriage rank, top 2:\n1. HOME-2 (medium, ?) — Second\n2. HOME-1 (high, S) — Adds one so two can start." {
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
	v.clk.Advance(24 * time.Hour)
	for range 3 {
		v.tick(v.e)
	}
	if len(sent) != 2 || sent[1].Day != "2026-11-15" || sent[1].Changes != 0 || len(sent[1].Lines) != 0 || len(sent[1].Ranked) != 2 ||
		sent[1].Ranked[0] != (dispatch.TriageRanked{Rank: 1, Issue: "HOME-2", Priority: "medium", Text: "Second"}) {
		t.Fatalf("notices = %v", sent)
	}
	if len(v.its.Comments()) != comments {
		t.Fatal("a day without changes wrote a comment")
	}
	if msgs := sent[1].DiscordMessages(); len(msgs) != 1 || !strings.HasPrefix(msgs[0], "Triage digest 2026-11-15 (UTC): 0 priority changes applied\n") ||
		!strings.Contains(msgs[0], "\n1. HOME-2 (medium, ?) — Second") {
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

func TestTriageMoveChecksColumnAndSavesPosition(t *testing.T) {
	v := plannerRuntimeEnv(t)
	v.e.Release()
	v.cfg.PlannerSchedules[0].Actions = []string{"move"}
	v.cfg.PlannerSchedules[0].ApplyActions = []string{"move"}
	v.e = v.engine("triage-move")
	for id := int64(1); id <= 3; id++ {
		v.its.issues[id] = &itsaplan.Issue{ID: id, Identifier: fmt.Sprintf("HOME-%d", id), Title: "Move", ColumnID: 1, Position: 5}
	}
	v.cron(901, planner.RunPromptPrefix+"smoke")
	v.tick(v.e)
	v.its.issues[2].ColumnID = 2
	v.its.issues[3].UpdatedAt = "later"
	v.endPlannerTask(kagent.StateCompleted, `{"actions":[{"op":"move","target":"HOME-1","args":{"position":12},"reason":"r"},{"op":"move","target":"HOME-2","args":{"position":12},"reason":"r"},{"op":"move","target":"HOME-3","args":{"position":12},"reason":"r"}],"proposals":[],"cards":[]}`)
	for range 3 {
		v.tick(v.e)
	}
	for id, want := range map[int64]string{1: "done", 2: "refused", 3: "stale"} {
		var result string
		var before float64
		if err := v.st.DB.QueryRow(`SELECT result,(state_before->>'position')::double precision FROM triage_action WHERE target=$1`, fmt.Sprintf("HOME-%d", id)).Scan(&result, &before); err != nil || result != want || before != 5 {
			t.Fatalf("%d: %s before %v: %v", id, result, before, err)
		}
	}
	if v.its.issues[1].Position != 12 || v.its.issues[2].Position != 5 || v.its.issues[3].Position != 5 {
		t.Fatal("wrong move positions")
	}
	var check string
	if err := v.st.DB.QueryRow("SELECT failed_check FROM triage_action WHERE target='HOME-2'").Scan(&check); err != nil || check != "same_column" {
		t.Fatalf("move refusal %q: %v", check, err)
	}
	// Recreate a lost tracker response: the tracker advanced its revision,
	// but the connector never committed the result.
	v.its.issues[1].UpdatedAt = "2026-12-01T12:31:00Z"
	if _, err := v.st.DB.Exec("UPDATE triage_action SET result='board_queued', applied_at=NULL,attempts=5 WHERE target='HOME-1'"); err != nil {
		t.Fatal(err)
	}
	v.e.Release()
	v.cfg.PlannerSchedules[0].Actions = []string{"index"}
	v.e = v.engine("move-disabled")
	// The second action has no receipt and would now pass its column check.
	v.its.issues[2].ColumnID = 1
	if _, err := v.st.DB.Exec("UPDATE triage_action SET result='board_queued',failed_check=NULL,attempts=5 WHERE target='HOME-2'"); err != nil {
		t.Fatal(err)
	}
	v.tick(v.e)
	var disabled string
	if err := v.st.DB.QueryRow("SELECT result FROM triage_action WHERE target='HOME-2'").Scan(&disabled); err != nil || disabled != "observed" || v.its.issues[2].Position != 5 {
		t.Fatalf("disabled move: %s: %v", disabled, err)
	}
	var reconciled string
	if err := v.st.DB.QueryRow("SELECT result FROM triage_action WHERE target='HOME-1'").Scan(&reconciled); err != nil || reconciled != "done" {
		t.Fatalf("lost move response: %q, %v", reconciled, err)
	}
}

func TestTriagePriorityObservedWithoutApplyAction(t *testing.T) {
	for name, allow := range map[string][]string{"omitted": nil, "empty": {}} {
		t.Run(name, func(t *testing.T) {
			v := plannerRuntimeEnv(t)
			v.e.Release()
			v.cfg.PlannerSchedules[0].Actions = []string{"set_priority"}
			v.cfg.PlannerSchedules[0].ApplyActions = allow
			v.e = v.engine("triage-observe-priority")
			v.its.issues[1] = &itsaplan.Issue{ID: 1, Identifier: "HOME-1", ColumnID: 1, Priority: priority("low")}
			v.cron(901, planner.RunPromptPrefix+"smoke")
			v.tick(v.e)
			v.endPlannerTask(kagent.StateCompleted, `{"actions":[{"op":"set_priority","target":"HOME-1","args":{"priority":"high"},"reason":"r"}],"proposals":[],"cards":[]}`)
			for range 3 {
				v.tick(v.e)
			}
			var result string
			if err := v.st.DB.QueryRow(`SELECT result FROM triage_action WHERE op='set_priority'`).Scan(&result); err != nil || result != "observed" || v.its.priorityWrites != 0 {
				t.Fatalf("result %s, writes %d: %v", result, v.its.priorityWrites, err)
			}
		})
	}
}

func TestRollbackCannotConsumeQueuedPriorityAfterEdit(t *testing.T) {
	v := plannerRuntimeEnv(t)
	v.e.Release()
	v.cfg.PlannerSchedules[0].ApplyActions = []string{"set_priority"}
	v.cfg.PlannerSchedules[0].Actions = []string{"set_priority"}
	v.e = v.engine("triage-rollback")
	v.its.issues[1] = &itsaplan.Issue{ID: 1, Identifier: "HOME-1", Title: "First", UpdatedAt: "snapshot", ColumnID: 1, Priority: priority("low")}
	v.cron(901, planner.RunPromptPrefix+"smoke")
	v.tick(v.e)
	v.its.issueErr = errors.New("itsaplan down")
	v.endPlannerTask(kagent.StateCompleted, `{"actions":[{"op":"set_priority","target":"HOME-1","args":{"priority":"high"},"reason":"r"}],"proposals":[],"cards":[]}`)
	for range 3 {
		v.tick(v.e)
	}
	v.its.issues[1].Title = "Edited"
	v.its.issues[1].UpdatedAt = "new revision"
	var queued, legacy int
	// The rollback binary selects only pending priority rows.
	if err := v.st.DB.QueryRow(`SELECT count(*) FILTER (WHERE result='board_queued'), count(*) FILTER (WHERE result='pending') FROM triage_action WHERE op='set_priority'`).Scan(&queued, &legacy); err != nil || queued != 1 || legacy != 0 {
		t.Fatalf("queued=%d rollback candidates=%d: %v", queued, legacy, err)
	}
	v.its.issueErr = nil
	v.tick(v.e)
	var result string
	if err := v.st.DB.QueryRow(`SELECT result FROM triage_action`).Scan(&result); err != nil || result != "stale" || v.its.priorityWrites != 0 {
		t.Fatalf("resumed after edit: %s, writes %d: %v", result, v.its.priorityWrites, err)
	}
}

func TestTriagePriorityRetriesAreBounded(t *testing.T) {
	v := plannerRuntimeEnv(t)
	v.e.Release()
	v.cfg.PlannerSchedules[0].ApplyActions = []string{"set_priority"}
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
	if err := v.st.DB.QueryRow(`SELECT result,attempts FROM triage_action`).Scan(&result, &attempts); err != nil || result != "board_queued" || attempts <= 5 {
		t.Fatalf("result %s after %d attempts: %v", result, attempts, err)
	}
	v.its.issueErr = nil
	v.tick(v.e)
	if err := v.st.DB.QueryRow(`SELECT result FROM triage_action`).Scan(&result); err != nil || result != "refused" {
		t.Fatalf("reconciliation: %s: %v", result, err)
	}
	if v.its.priorityWrites != 0 {
		t.Fatal("a failed read wrote a priority")
	}
	// Recreate a pre-migration proposal without a snapshot revision.
	v.its.issues[1].UpdatedAt = "current"
	if _, err := v.st.DB.Exec(`UPDATE triage_action SET result='board_queued',failed_check=NULL,attempts=0,state_before='{"priority":"low"}'`); err != nil {
		t.Fatal(err)
	}
	v.tick(v.e)

	if err := v.st.DB.QueryRow(`SELECT result FROM triage_action`).Scan(&result); err != nil || result != "stale" || v.its.priorityWrites != 0 {
		t.Fatalf("legacy proposal: %s: %v", result, err)
	}
}

func TestTriageDelegationChecksStopAndUsesReviewedIdentity(t *testing.T) {
	v := plannerRuntimeEnv(t)
	v.e.Release()
	v.cfg.TriageTrustedWriters = []string{"joe"}
	v.cfg.PlannerSchedules[0].Actions = []string{"delegate"}
	v.cfg.PlannerSchedules[0].ApplyActions = []string{"delegate"}
	v.e = v.engine("triage-stops")
	v.its.issues[1] = &itsaplan.Issue{ID: 1, Identifier: "HOME-1", ColumnID: 1, UpdatedAt: "initial"}
	v.cron(901, planner.RunPromptPrefix+"smoke")
	v.tick(v.e)
	_, err := v.st.DB.Exec("INSERT INTO deferred_fence(issue_id,stopped) VALUES (1,true) ON CONFLICT(issue_id) DO UPDATE SET stopped=true")
	if err != nil {
		t.Fatal(err)
	}
	v.endPlannerTask(kagent.StateCompleted, `{"actions":[{"op":"delegate","target":"HOME-1","args":{},"reason":"ready"}],"proposals":[],"cards":[]}`)
	for range 3 {
		v.tick(v.e)
	}
	if len(v.its.boardRequests) != 1 {
		t.Fatalf("requests: %v", v.its.boardRequests)
	}
	r := v.its.boardRequests[0]
	if r.LocalRefusal != "recorded_stop" || r.Delegate != "coder-user" || r.UpdatedAt != "initial" || len(r.Writers) != 1 || r.Writers[0] != "joe-id" {
		t.Fatalf("delegate request: %+v", r)
	}
	var result, check string
	if err := v.st.DB.QueryRow("SELECT result,failed_check FROM triage_action WHERE op='delegate'").Scan(&result, &check); err != nil || result != "refused" || check != "recorded_stop" {
		t.Fatalf("audit: %s/%s, %v", result, check, err)
	}
}

func TestQueuedDelegationRequiresBoundProjectAndCodingAgent(t *testing.T) {
	for _, check := range []string{"bound_project", "coding_agent"} {
		t.Run(check, func(t *testing.T) {
			v := plannerRuntimeEnv(t)
			v.e.Release()
			if check == "bound_project" {
				v.cfg.Bindings[0].ItsaplanProject = "OTHER"
			} else {
				v.cfg.Bindings[0].Agents = []string{"missing-coder"}
			}
			v.cfg.PlannerSchedules[0].Name = "triage"
			v.cfg.PlannerSchedules[0].Actions = []string{"delegate"}
			v.cfg.PlannerSchedules[0].ApplyActions = []string{"delegate"}
			v.e = v.engine("delegate-binding")
			v.tick(v.e)
			v.its.issues[1] = &itsaplan.Issue{ID: 1, Identifier: "HOME-1", ColumnID: 1, UpdatedAt: "snapshot"}
			id := v.insertTriageAction("delegate", "board_queued")
			if _, err := v.st.DB.Exec(`UPDATE triage_action SET target='HOME-1',state_before='{"id":1,"updatedAt":"snapshot"}' WHERE id=$1`, id); err != nil {
				t.Fatal(err)
			}
			v.tick(v.e)
			var got string
			if err := v.st.DB.QueryRow(`SELECT failed_check FROM triage_action WHERE id=$1 AND result='refused'`, id).Scan(&got); err != nil || got != check {
				t.Fatalf("delegation refusal %q: %v", got, err)
			}
		})
	}
}

func TestRevertCompletedBoardActionByID(t *testing.T) {
	v := plannerRuntimeEnv(t)
	id := v.insertTriageAction("set_priority", "board_queued")
	var current *string = priority("high")
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/projects/HOME/issues/1":
			fmt.Fprint(w, `{"id":57,"identifier":"HOME-1"}`)
		case r.Method == "POST" && r.URL.Path == "/issues/57/factory-triage-revert":
			var receipt map[string]string
			if err := json.NewDecoder(r.Body).Decode(&receipt); err != nil || receipt["actionId"] != fmt.Sprint(id) || receipt["op"] != "set_priority" {
				t.Errorf("unexpected revert %v: %v", receipt, err)
			}
			current = nil
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer api.Close()
	client := &itsaplan.Client{BaseURL: api.URL, Coordinator: "coord", Keys: map[string]string{"coord": "test"}}
	if err := dispatch.RevertBoardAction(v.ctx, v.st, client, id); err == nil {
		t.Fatal("reverted pending action")
	}
	_, err := v.st.DB.Exec(`UPDATE triage_action SET target='HOME-1',result='done',state_before='{"priority":null}' WHERE id=$1`, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := dispatch.RevertBoardAction(v.ctx, v.st, client, id); err != nil {
		t.Fatal(err)
	}
	if current != nil || v.triageResult(id) != "done" {
		t.Fatal("expected cleared priority and retained audit")
	}
}

func TestPriorityPreconditionsRecordFailedCheck(t *testing.T) {
	v := plannerRuntimeEnv(t)
	v.e.Release()
	v.cfg.PlannerSchedules[0].Actions = []string{"set_priority"}
	v.e = v.engine("priority-refusals")
	for i := int64(1); i <= 5; i++ {
		v.its.issues[i] = &itsaplan.Issue{ID: i, Identifier: fmt.Sprintf("HOME-%d", i), Title: "Target", ColumnID: 1, Priority: priority("low"), UpdatedAt: "current"}
	}
	v.its.issues[1].Priority = priority("urgent")
	v.its.issues[2].AssigneeUserID = "human-account"
	v.its.issues[4].Priority = priority("high")
	v.cron(903, planner.RunPromptPrefix+"smoke")
	v.tick(v.e)
	v.its.issues[3].ColumnID = 3
	var actions []string
	for i := range 4 {
		actions = append(actions, fmt.Sprintf(`{"op":"set_priority","target":"HOME-%d","args":{"priority":"high"},"reason":"r"}`, i+1))
	}
	actions = append(actions, `{"op":"set_priority","target":"HOME-5","args":{"priority":"unknown"},"reason":"r"}`)
	v.endPlannerTask(kagent.StateCompleted, `{"actions":[`+strings.Join(actions, ",")+`],"proposals":[],"cards":[]}`)
	for range 3 {
		v.tick(v.e)
	}
	for i, want := range []string{"urgent", "human_owned", "open", "priority_unchanged", "priority_value"} {
		var check string
		err := v.st.DB.QueryRow("SELECT failed_check FROM triage_action WHERE target=$1 AND result='refused'", fmt.Sprintf("HOME-%d", i+1)).Scan(&check)
		if err != nil || check != want {
			t.Errorf("target %d: %q, %v", i+1, check, err)
		}
	}
	if v.its.priorityWrites != 0 {
		t.Fatal("refused priority written")
	}
}

func TestSplitRefusesConnectorAttemptAndOpenPR(t *testing.T) {
	v := plannerRuntimeEnv(t)
	v.e.Release()
	v.cfg.PlannerSchedules[0].Name = "triage"
	v.cfg.PlannerSchedules[0].Actions = []string{"split"}
	v.cfg.PlannerSchedules[0].ApplyActions = []string{"split"}
	v.e = v.engine("split-busy")
	v.tick(v.e)
	_, err := v.st.DB.Exec(`INSERT INTO run(id,agent_key,issue_id,trigger,prompt,system_prompt,attempt,state)
 VALUES (815,'coder',11,'recut','','',1,'closed');
 INSERT INTO delivery_attempt(run_id,seq,run_attempt,work_item_epoch,decision_id,kind,message_id,kagent_namespace,kagent_agent,state,writer_epoch)
 VALUES (815,1,1,1,'test','initial','busy-split','ns','coder','accepted',1);
 WITH w AS (INSERT INTO work_item(binding_name,issue_id,issue_key,branch,agent_key,kagent_namespace,kagent_agent,state)
 VALUES ('homelab',12,'HOME-12','factory/HOME-12','coder','factory','coder','review') RETURNING id)
 INSERT INTO pull_request(work_item_id,number,node_id,head_sha,state) SELECT id,12,'pr12','head','open' FROM w`)
	if err != nil {
		t.Fatal(err)
	}
	var actions []int64
	for _, id := range []int64{11, 12} {
		key := fmt.Sprintf("HOME-%d", id)
		v.its.issues[id] = &itsaplan.Issue{ID: id, Identifier: key, ColumnID: 1, UpdatedAt: "snapshot"}
		action := v.insertTriageAction("split", "board_queued")
		if _, err := v.st.DB.Exec(`UPDATE triage_action SET target=$1,state_before=jsonb_build_object('id',$2::bigint,'updatedAt',$3::text) WHERE id=$4`, key, id, v.its.issues[id].UpdatedAt, action); err != nil {
			t.Fatal(err)
		}
		actions = append(actions, action)
	}
	v.tick(v.e)
	for _, action := range actions {
		var check string
		if err := v.st.DB.QueryRow("SELECT failed_check FROM triage_action WHERE id=$1 AND result='refused'", action).Scan(&check); err != nil || check != "active_work" {
			t.Fatalf("%d: %q: %v", action, check, err)
		}
	}
}
