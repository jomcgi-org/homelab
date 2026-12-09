package dispatch_test

import (
	"bytes"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/dispatch"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/planner"
)

const doneWhen = "Ship it.\n\nDone when:\n1. a\n2. b"

// syncBuffer keeps the engine's log lines for the test to read.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// delegateEnv is the triage planner env, with a trusted editor on every
// issue and the engine's log kept, so a test reads each action's reason.
func delegateEnv(t *testing.T) (*env, *syncBuffer) {
	v := plannerRuntimeEnv(t)
	v.e.Release()
	logs := &syncBuffer{}
	v.log = slog.New(slog.NewTextHandler(logs, nil))
	v.e = v.engine("triage-delegate")
	v.its.criteriaEditor = "joe-id"
	v.its.projectLabels = []itsaplan.ProjectLabel{{ID: 7, Name: "human"}, {ID: 8, Name: "deferred"}}
	return v, logs
}

// readyIssue adds a HOME issue that meets every delegate precondition, and
// its index row.
func (v *env) readyIssue(id int64) *itsaplan.Issue {
	v.t.Helper()
	key := fmt.Sprintf("HOME-%d", id)
	is := &itsaplan.Issue{ID: id, ProjectID: 1, Identifier: key, Title: key, ColumnID: 1, Description: doneWhen, Links: []itsaplan.IssueLink{}}
	v.its.issues[id] = is
	if _, err := v.st.DB.Exec(`INSERT INTO triage_index(issue_key,issue_id,title,status,description_sha256) VALUES ($1,$2,$1,'Todo','h')`, key, id); err != nil {
		v.t.Fatal(err)
	}
	return is
}

// triageDelegateAction queues one pending delegate action, as
// recordTriageActions does, with the snapshot's state of the target.
func (v *env) triageDelegateAction(target, before string) int64 {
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
 VALUES ('triage-test','delegate',$1,'{}','r',$2,'pending') RETURNING id`, target, before).Scan(&id); err != nil {
		v.t.Fatal(err)
	}
	return id
}

// applyDelegates runs the apply step until no delegate action is pending.
func (v *env) applyDelegates() {
	v.t.Helper()
	for range 10 {
		if err := v.e.ApplyTriageDelegate(v.ctx); err != nil {
			v.t.Fatal(err)
		}
		var n int
		if err := v.st.DB.QueryRow(`SELECT count(*) FROM triage_action WHERE op='delegate' AND result='pending'`).Scan(&n); err != nil {
			v.t.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
	v.t.Fatal("delegate actions still pending")
}

// delegateWhy is the logged reason for one action.
func delegateWhy(logs *syncBuffer, id int64) string {
	m := regexp.MustCompile(fmt.Sprintf(`msg="triage delegate action" id=%d .* why=(\S+)`, id)).FindStringSubmatch(logs.String())
	if m == nil {
		return ""
	}
	return m[1]
}

func delegated(is *itsaplan.Issue) string {
	if is.DelegateUserID == nil {
		return ""
	}
	return *is.DelegateUserID
}

// TestTriageDelegateApplies covers HOME-1634: a ready Todo issue gets the
// binding's coding agent as its delegate, and itsaplan queues the
// delegation run that the claim path takes. A completed blocker does not
// hold it.
func TestTriageDelegateApplies(t *testing.T) {
	v, logs := delegateEnv(t)
	done := v.readyIssue(40)
	done.ColumnID = 3
	is := v.readyIssue(11)
	is.Links = []itsaplan.IssueLink{{Kind: "blocks", Direction: "inward", Issue: itsaplan.IssueRef{ID: 40}}}
	id := v.triageDelegateAction("HOME-11", `{"key":"HOME-11","column":1}`)
	v.applyDelegates()
	if got := v.triageResult(id); got != "done" || delegateWhy(logs, id) != "delegated" {
		t.Fatalf("result %s, why %s", got, delegateWhy(logs, id))
	}
	if delegated(is) != "coder-user" || len(v.its.activationDelegations) != 1 {
		t.Fatalf("delegate %q after %d delegations", delegated(is), len(v.its.activationDelegations))
	}
	var applied bool
	if err := v.st.DB.QueryRow(`SELECT applied_at IS NOT NULL FROM triage_action WHERE id=$1`, id).Scan(&applied); err != nil || !applied {
		t.Fatalf("applied_at set %v: %v", applied, err)
	}

	// A delegation whose run itsaplan has not shown yet still holds.
	v.its.skipActivationRun = true
	late := v.readyIssue(12)
	id = v.triageDelegateAction("HOME-12", `{}`)
	v.applyDelegates()
	if got := v.triageResult(id); got != "done" || delegateWhy(logs, id) != "run_not_seen" || delegated(late) != "coder-user" {
		t.Fatalf("result %s, why %s, delegate %q", got, delegateWhy(logs, id), delegated(late))
	}
}

// TestTriageDelegateRefusesUnmetPreconditions covers each triage.md
// delegate precondition: an issue that misses one is never delegated.
func TestTriageDelegateRefusesUnmetPreconditions(t *testing.T) {
	v, logs := delegateEnv(t)
	cases := map[string]struct {
		why, result, before string
		change              func(*itsaplan.Issue)
	}{
		"HOME-21": {why: "not_indexed", change: func(*itsaplan.Issue) {
			if _, err := v.st.DB.Exec(`DELETE FROM triage_index WHERE issue_key='HOME-21'`); err != nil {
				t.Fatal(err)
			}
		}},
		"HOME-22": {why: "not_todo", change: func(is *itsaplan.Issue) { is.ColumnID = 5 }},
		"HOME-23": {why: "has_delegate", change: func(is *itsaplan.Issue) { is.DelegateUserID = priority("codex-user") }},
		"HOME-24": {why: "human_owned", change: func(is *itsaplan.Issue) { is.AssigneeUserID = "joe-id" }},
		"HOME-25": {why: "human_owned", change: func(is *itsaplan.Issue) { is.LabelIDs = []int64{7} }},
		"HOME-26": {why: "deferred", change: func(is *itsaplan.Issue) { is.LabelIDs = []int64{8} }},
		"HOME-27": {why: "blocked", change: func(is *itsaplan.Issue) {
			v.readyIssue(41)
			is.Links = []itsaplan.IssueLink{{Kind: "blocks", Direction: "inward", Issue: itsaplan.IssueRef{ID: 41}}}
		}},
		"HOME-28": {why: "no_done_when", change: func(is *itsaplan.Issue) { is.Description = "No list here." }},
		"HOME-29": {why: "stopped", change: func(is *itsaplan.Issue) {
			if _, err := v.st.DB.Exec(`INSERT INTO deferred_fence(issue_id,generation,stopped) VALUES ($1,1,true)`, is.ID); err != nil {
				t.Fatal(err)
			}
		}},
		"HOME-30": {why: "not_found", change: func(is *itsaplan.Issue) { is.Identifier = "HOME-99" }},
		"HOME-31": {why: "column_changed", result: "stale", before: `{"key":"HOME-31","column":5}`},
		"HOME-32": {why: "column_changed", result: "stale", before: `{"key":"HOME-32","status":"Backlog"}`},
	}
	ids := map[string]int64{}
	for key, c := range cases {
		var n int64
		fmt.Sscanf(key, "HOME-%d", &n)
		is := v.readyIssue(n)
		if c.change != nil {
			c.change(is)
		}
		before := c.before
		if before == "" {
			before = "{}"
		}
		ids[key] = v.triageDelegateAction(key, before)
	}
	v.applyDelegates()
	for key, c := range cases {
		want := c.result
		if want == "" {
			want = "refused"
		}
		if got, why := v.triageResult(ids[key]), delegateWhy(logs, ids[key]); got != want || why != c.why {
			t.Errorf("%s: result %s, why %s; want %s, %s", key, got, why, want, c.why)
		}
	}
	if len(v.its.activationDelegations) != 0 {
		t.Fatalf("delegated %d issues", len(v.its.activationDelegations))
	}

	// The coding prompt carries both texts, so an untrusted description
	// editor refuses the action.
	v.its.criteriaEditor = "coder-user"
	is := v.readyIssue(33)
	id := v.triageDelegateAction("HOME-33", `{}`)
	v.applyDelegates()
	if got, why := v.triageResult(id), delegateWhy(logs, id); got != "refused" || why != "untrusted_text" || delegated(is) != "" {
		t.Fatalf("untrusted text: result %s, why %s, delegate %q", got, why, delegated(is))
	}
}

// TestTriageDelegateReadsStopAtWrite covers "Stops stand": a stop that
// commits after the first read refuses the write.
func TestTriageDelegateReadsStopAtWrite(t *testing.T) {
	v, logs := delegateEnv(t)
	is := v.readyIssue(11)
	v.its.beforeIssueRead = func(id int64) {
		if _, err := v.st.DB.Exec(`INSERT INTO deferred_fence(issue_id,generation,stopped) VALUES ($1,1,true) ON CONFLICT DO NOTHING`, id); err != nil {
			t.Error(err)
		}
	}
	id := v.triageDelegateAction("HOME-11", `{}`)
	v.applyDelegates()
	if got, why := v.triageResult(id), delegateWhy(logs, id); got != "refused" || why != "stopped" || delegated(is) != "" {
		t.Fatalf("result %s, why %s, delegate %q", got, why, delegated(is))
	}
}

// TestTriageDelegateBoundBySlots covers the per-run bound: free coding
// slots (the coder agent's concurrency is 2), best first.
func TestTriageDelegateBoundBySlots(t *testing.T) {
	v, logs := delegateEnv(t)
	var ids []int64
	for n := int64(11); n <= 13; n++ {
		v.readyIssue(n)
		ids = append(ids, v.triageDelegateAction(fmt.Sprintf("HOME-%d", n), `{}`))
	}
	v.applyDelegates()
	var got []string
	for _, id := range ids {
		got = append(got, v.triageResult(id)+"/"+delegateWhy(logs, id))
	}
	if strings.Join(got, " ") != "done/delegated done/delegated refused/no_free_slot" {
		t.Fatalf("results = %v", got)
	}
	if delegated(v.its.issues[13]) != "" || len(v.its.activationDelegations) != 2 {
		t.Fatalf("delegations = %d", len(v.its.activationDelegations))
	}
}

// TestTriageDelegateRecordsPending covers the record step: at most
// TriageDelegateLimit delegate actions in one run wait for the apply step, and
// the rest are refused.
func TestTriageDelegateRecordsPending(t *testing.T) {
	v := plannerRuntimeEnv(t)
	v.e.Release()
	v.cfg.PlannerSchedules[0].Actions = []string{"delegate"}
	v.e = v.engine("offline")
	var actions []string
	for n := int64(1); n <= dispatch.TriageDelegateLimit+1; n++ {
		v.its.issues[n] = &itsaplan.Issue{ID: n, Identifier: fmt.Sprintf("HOME-%d", n), ColumnID: 1}
		actions = append(actions, fmt.Sprintf(`{"op":"delegate","args":{},"target":"HOME-%d","reason":"ready"}`, n))
	}
	v.cron(900, planner.RunPromptPrefix+"smoke")
	v.tick(v.e)
	if _, err := v.st.DB.Exec(`UPDATE planner_run SET final_message=$1 WHERE itsaplan_run_id=900`,
		`{"actions":[`+strings.Join(actions, ",")+`],"proposals":[],"cards":[]}`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := v.e.ConsumePlannerResultOffline(v.ctx); err != nil {
			t.Fatal(err)
		}
	}
	var results []string
	rows, err := v.st.DB.Query(`SELECT result FROM triage_action JOIN planner_run USING(run_id) WHERE itsaplan_run_id=900 AND op='delegate' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			t.Fatal(err)
		}
		results = append(results, r)
	}
	want := append(slices.Repeat([]string{"pending"}, dispatch.TriageDelegateLimit), "refused")
	if !slices.Equal(results, want) {
		t.Fatalf("results = %v, want %v", results, want)
	}
}

// Refused delegates (here: targets missing from the index) never trip the
// observe hold: a full pool or an untrusted author is not a model error.
func TestTriageDelegateRefusalsDoNotHold(t *testing.T) {
	v := plannerRuntimeEnv(t)
	v.e.Release()
	v.cfg.PlannerSchedules[0].Actions = []string{"delegate", "rank"}
	v.e = v.engine("triage-delegate-hold")
	for i := 0; i < 4; i++ {
		var actions []string
		for n := int64(1); n <= 3; n++ {
			v.its.issues[n] = &itsaplan.Issue{ID: n, ProjectID: 1, Identifier: fmt.Sprintf("HOME-%d", n), ColumnID: 1, Description: doneWhen}
			actions = append(actions, fmt.Sprintf(`{"op":"delegate","args":{},"target":"HOME-%d","reason":"ready"}`, n))
		}
		actions = append(actions, `{"op":"rank","target":"HOME","args":{"order":["HOME-1"]},"reason":"first"}`)
		if _, err := v.st.DB.Exec(`INSERT INTO planner_run(run_id,schedule,triage_snapshot,final_message) VALUES ($1,'smoke','{"Board":{"HOME-1":{"key":"HOME-1"},"HOME-2":{"key":"HOME-2"},"HOME-3":{"key":"HOME-3"}}}',$2)`,
			fmt.Sprint(i), `{"actions":[`+strings.Join(actions, ",")+`],"proposals":[],"cards":[]}`); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			v.tick(v.e)
		}
		if _, err := v.st.DB.Exec("UPDATE planner_run SET finished_at=now() WHERE finished_at IS NULL"); err != nil {
			t.Fatal(err)
		}
	}
	var refused int
	if err := v.st.DB.QueryRow(`SELECT count(*) FROM triage_action WHERE op='delegate' AND result='refused'`).Scan(&refused); err != nil || refused != 12 {
		t.Fatalf("refused delegates = %d err=%v", refused, err)
	}
	var held bool
	var streak int
	if err := v.st.DB.QueryRow("SELECT triage_observe,triage_refusal_streak FROM planner_schedule WHERE name='smoke'").Scan(&held, &streak); err != nil || held || streak != 0 {
		t.Fatalf("held=%v streak=%d err=%v", held, streak, err)
	}
}
