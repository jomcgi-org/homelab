package observe

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

// triageDB fills a migrated database as the connector and returns it read
// through the factory_observe login, so the test checks the grants.
func triageDB(t *testing.T) (owner, observer *sql.DB) {
	t.Helper()
	owner, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { owner.Close() })
	for _, q := range []string{
		`INSERT INTO planner_schedule(name,namespace,ceiling,min_interval,cooldown,per_run) VALUES ('triage','ns','delegate','1h','1h',1),('other','ns','delegate','1h','1h',1)`,
		`INSERT INTO planner_run(run_id,schedule,started_at,finished_at,report_status,dropped,triage_snapshot,final_message)
		 VALUES ('old','triage',now()-interval '3 days',now()-interval '3 days','success',0,'{}',NULL),
		        ('quiet','triage',now()-interval '2 hours',now()-interval '2 hours','success',3,'{}',NULL),
		        ('busy','triage',now()-interval '1 hour',now()-interval '1 hour','success',0,'{}','secret final message'),
		        ('plain','other',now()-interval '1 hour',NULL,NULL,0,NULL,NULL)`,
		`INSERT INTO triage_index(issue_key,issue_id,title,priority,status,blocked_by,description_sha256,size,summary,rank)
		 VALUES ('HOME-2','2','Second','high','Todo','HOME-1','h','M','Two first.',1),
		        ('HOME-1','1','First',NULL,'Backlog','','h',NULL,NULL,2),
		        ('HOME-9','9','Unranked','low','Todo','','h',NULL,NULL,NULL)`,
		`INSERT INTO triage_action(run_id,op,target,args,reason,state_before,result,attempts,applied_at)
		 VALUES ('old','set_priority','HOME-1','{"priority":"low"}','old','{}','done',1,now()-interval '3 days'),
		        ('busy','set_priority','HOME-1','{"priority":"high"}','blocks two','{"priority":null}','done',1,now()),
		        ('busy','set_priority','HOME-9','{"priority":"low"}','same','{"priority":"low"}','refused',0,NULL),
		        ('busy','rank','HOME','{"order":["HOME-2","HOME-1"]}','order','{}','done',0,NULL)`,
	} {
		if _, err := owner.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return owner, pgtest.AsRole(t, owner, "factory_observe")
}

// TestTriageShowsJoesDecisionsAndAgreement covers Joe's decisions in the
// index and the override score (HOME-386): Joe set HOME-1 back to low, so
// that override is reverted; the pin's override stands.
func TestTriageShowsJoesDecisionsAndAgreement(t *testing.T) {
	owner, db := triageDB(t)
	for _, q := range []string{
		`INSERT INTO joe_decision(issue_key,field,new_value,joe_words,guild_id,channel_id,message_id,author_id,state,applied_at,rationale,verified_at,confirmed_at)
		 VALUES ('HOME-1','priority','low','Cost first.','1','2','3','4','done',now()-interval '5 hours','Bosun summary.',now(),now()),
		        ('HOME-2','rank','top','Next up.','1','2','4','4','done',now()-interval '5 hours','Bosun summary.',now(),now()),
		        ('HOME-1','note','Pairs with two.','Context.','1','2','5','4','pending',NULL,'Bosun summary.',NULL,NULL)`,
		`INSERT INTO triage_action(run_id,op,target,args,reason,state_before,result,overrides,applied_at)
		 VALUES ('busy','set_priority','HOME-1','{"priority":"high","overrides":1}','Cost matters less than the release.','{}','done',1,now()-interval '1 hour'),
		        ('busy','rank','HOME-2','{"decision":2}','Two waits on one.','{}','done',2,now()-interval '1 hour')`,
		`INSERT INTO joe_decision(issue_key,field,new_value,joe_words,guild_id,channel_id,message_id,author_id,state,applied_at,rationale,verified_at,confirmed_at)
		 VALUES ('HOME-1','priority','low','Still cost first.','1','2','6','4','done',now(),'Bosun summary.',now(),now())`,
	} {
		if _, err := owner.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	out, err := (&Reader{TriageDB: db}).Triage(context.Background(), TriageArgs{Actions: new(int)}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	joe := map[string]*JoeDecision{}
	for _, x := range out.Index {
		joe[x.Key] = x.Joe
	}
	if j := joe["HOME-1"]; j == nil || j.Field != "priority" || j.Rationale != "Still cost first." || j.AgeHours != 0 {
		t.Fatalf("HOME-1 joe = %+v", j)
	}
	if j := joe["HOME-2"]; j == nil || j.Value != "top" || j.AgeHours != 5 || joe["HOME-9"] != nil {
		t.Fatalf("joe = %+v", joe)
	}
	if out.Agreement != (TriageAgreement{Overrides: 2, Kept: 1, Reverted: 1, KeptPct: 50, RevertedPct: 50}) {
		t.Fatalf("agreement = %+v", out.Agreement)
	}
	if len(out.Overrides) != 2 || out.Overrides[1].Outcome != "reverted" || out.Overrides[1].Triage != "high" ||
		out.Overrides[0].Outcome != "standing" || out.Overrides[0].Joe != "top" || out.Overrides[0].Answer != "Two waits on one." {
		t.Fatalf("overrides = %+v", out.Overrides)
	}
}

// TestTriageReadsRankRunsAndActions covers the triage tool (HOME-386): the
// index in rank order, each triage run in the window with its action
// counts, so a run that emitted none shows, and the actions with reasons.
func TestTriageReadsRankRunsAndActions(t *testing.T) {
	_, db := triageDB(t)
	r := &Reader{TriageDB: db}
	ctx := context.Background()
	out, err := r.Triage(ctx, TriageArgs{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if out.Open != 3 || len(out.Index) != 3 || out.Index[0].Key != "HOME-2" || *out.Index[0].Rank != 1 || out.Index[0].Summary != "Two first." ||
		out.Index[1].Key != "HOME-1" || out.Index[1].Priority != "" || out.Index[2].Key != "HOME-9" || out.Index[2].Rank != nil {
		t.Fatalf("index = %+v", out.Index)
	}
	if len(out.Runs) != 2 || out.Runs[0].RunID != "busy" || out.Runs[1].RunID != "quiet" || out.Runs[1].Dropped != 3 || len(out.Runs[1].Actions) != 0 ||
		out.Runs[0].Actions["set_priority:done"] != 1 || out.Runs[0].Actions["set_priority:refused"] != 1 || out.Runs[0].Actions["rank:done"] != 1 {
		t.Fatalf("runs = %+v", out.Runs)
	}
	if len(out.Actions) != 3 || out.Actions[0].Op != "rank" || out.Actions[2].Reason != "blocks two" || out.Actions[2].AppliedAt == nil ||
		string(out.Actions[2].StateBefore) != `{"priority": null}` {
		t.Fatalf("actions = %+v", out.Actions)
	}

	out, err = r.Triage(ctx, TriageArgs{Limit: 1, Since: "96h", Result: "done", Op: "set_priority"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Index) != 1 || len(out.Runs) != 3 || len(out.Actions) != 2 || out.Actions[1].Reason != "old" {
		t.Fatalf("filtered = %+v", out)
	}
	none := 0
	if out, err = r.Triage(ctx, TriageArgs{Actions: &none}, time.Now()); err != nil || len(out.Actions) != 0 || len(out.Runs) != 2 {
		t.Fatalf("no actions = %+v, %v", out, err)
	}

	for _, a := range []TriageArgs{{Limit: 201}, {Since: "200h"}, {Since: "x"}, {Result: "maybe"}, {Actions: new(int)}} {
		if a.Actions != nil {
			*a.Actions = -1
		}
		var pe *ParamError
		if _, err := r.Triage(ctx, a, time.Now()); !errors.As(err, &pe) {
			t.Errorf("%+v: %v", a, err)
		}
	}

	// The login reads nothing else: not the snapshots, final messages or
	// other connector tables.
	for _, q := range []string{`SELECT final_message FROM planner_run`, `SELECT 1 FROM work_item`, `UPDATE triage_index SET rank=NULL`} {
		if _, err := db.Exec(q); err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("%s: %v", q, err)
		}
	}
}

// TestTriageToolListedOnlyWithDatabase keeps the tool out of tools/list and
// refuses calls when no login is set.
func TestTriageToolListedOnlyWithDatabase(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := &Handler{Reader: &Reader{}, Verifier: fakeVerifier{}, Log: log}
	_, out := call(t, h, "Bearer x", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	for _, tool := range out["result"].(map[string]any)["tools"].([]any) {
		if tool.(map[string]any)["name"] == "triage" {
			t.Fatal("triage listed without a database")
		}
	}
	_, out = call(t, h, "Bearer x", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"triage","arguments":{}}}`)
	if out["result"].(map[string]any)["isError"] != true {
		t.Fatalf("triage answered without a database: %v", out)
	}

	_, db := triageDB(t)
	h.Reader.TriageDB = db
	_, out = call(t, h, "Bearer x", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"triage","arguments":{"limit":2}}}`)
	text := out["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, `"key":"HOME-2"`) || strings.Contains(text, `"key":"HOME-9"`) || strings.Contains(text, "secret final message") {
		t.Fatalf("triage text = %s", text)
	}
}
