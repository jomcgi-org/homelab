package dispatch_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/dispatch"

	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/planner"
)

func plannerFixture(t *testing.T) *env {
	return namedPlannerFixture(t, "smoke")
}

func namedPlannerFixture(t *testing.T, name string) *env {
	v := newEnv(t)
	v.e.Release()
	v.cfg.Bindings[0].ItsaplanProject = "HOME"
	v.cfg.PlannerSchedules = []planner.Schedule{{
		Name: name, Namespace: "homelab:docs", Ceiling: "unknown",
		MinInterval: time.Hour, Cooldown: 24 * time.Hour, PerRun: 1,
		IssueTitle: "Check documentation", Instructions: "Verify the documented claim.",
	}}
	v.e = v.engine("planner-test")
	var admitted bool
	if err := v.st.DB.QueryRow("SELECT admit_planner_run($1,'r')", name).Scan(&admitted); err != nil || !admitted {
		t.Fatalf("planner admission = %v, %v", admitted, err)
	}
	_, err := v.st.DB.Exec(`UPDATE planner_run SET final_message='[{"title":"excerpt","body":"quoted","evidence":["https://example.org/doc"],"priority":"low","fix":"agent","fingerprint":"homelab:docs:file:missing"}]' WHERE run_id='r'`)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestPlannerClosesSeededReplayProposal(t *testing.T) {
	v := plannerFixture(t)
	if _, err := v.st.DB.Exec(`UPDATE planner_schedule SET low_yield=3, namespace='homelab:metrics' WHERE name='smoke'`); err != nil {
		t.Fatal(err)
	}
	if _, err := v.st.DB.Exec(`UPDATE planner_run SET final_message=replace(final_message,'homelab:docs:file:missing','homelab:metrics:escape:8318-home-644') WHERE run_id='r'`); err != nil {
		t.Fatal(err)
	}
	v.tick(v.e)
	var confirmed bool
	if err := v.st.DB.QueryRow(`SELECT replay_present AND closed_at IS NOT NULL AND issue_key IS NULL FROM planner_proposal WHERE run_id='r'`).Scan(&confirmed); err != nil || !confirmed || v.its.activationCreates != 0 {
		t.Fatalf("seeded replay confirmed=%v creates=%d err=%v", confirmed, v.its.activationCreates, err)
	}
	v.tick(v.e)
	var streak int
	if err := v.st.DB.QueryRow(`SELECT low_yield FROM planner_schedule s JOIN planner_run r ON r.schedule=s.name WHERE r.run_id='r' AND r.finished_at IS NOT NULL`).Scan(&streak); err != nil || streak != 0 {
		t.Fatalf("finished seeded run: low_yield=%d err=%v", streak, err)
	}
}

func TestPlannerReconcilesLostBacklogCreate(t *testing.T) {
	v := plannerFixture(t)
	v.its.activationCreateErr = &itsaplan.HTTPError{Status: 403}
	v.tick(v.e)
	v.its.activationCreateErr = nil
	if _, err := v.st.DB.Exec("UPDATE planner_proposal SET next_attempt=now()"); err != nil {
		t.Fatal(err)
	}
	v.its.loseActivationCreate = true
	v.tick(v.e)
	if _, err := v.st.DB.Exec("UPDATE planner_proposal SET next_attempt=now()"); err != nil {
		t.Fatal(err)
	}
	v.tick(v.e)
	v.tick(v.e)
	var key string
	if err := v.st.DB.QueryRow("SELECT issue_key FROM planner_proposal WHERE run_id='r'").Scan(&key); err != nil {
		t.Fatal(err)
	}
	if key != "HOME-1001" || v.its.activationCreates != 1 {
		t.Fatalf("receipt %q, creates %d", key, v.its.activationCreates)
	}
	var reads int
	if err := v.st.DB.QueryRow("SELECT attempts FROM planner_tracker_attempt WHERE operation='GetIssue' AND resource='1001' AND writer_epoch>0").Scan(&reads); err != nil || reads != 1 {
		t.Fatalf("candidate attempts %d, error %v", reads, err)
	}
	is := v.its.issues[1001]
	if is.Title != "Check documentation" || is.ColumnID != 5 || is.DelegateUserID != nil || !strings.Contains(is.Description, "<untrusted-evidence>") {
		t.Fatal("incorrect Backlog issue")
	}
}

func TestPlannerPersistentCreateRefusalReleasesRun(t *testing.T) {
	v := plannerFixture(t)
	v.its.activationCreateErr = &itsaplan.HTTPError{Status: 403}
	for range 14 {
		v.tick(v.e)
		if _, err := v.st.DB.Exec("UPDATE planner_proposal SET next_attempt=now()"); err != nil {
			t.Fatal(err)
		}
	}
	var attempts int
	if err := v.st.DB.QueryRow(`SELECT a.attempts FROM planner_tracker_attempt a JOIN planner_run r USING(run_id)
 WHERE operation='CreateIssue' AND finished_at IS NOT NULL`).Scan(&attempts); err != nil || attempts != 12 {
		t.Fatalf("create attempts %d, error %v", attempts, err)
	}
}

func TestPlannerReceiptAfterCredentialRecovery(t *testing.T) {
	v := plannerFixture(t)
	v.its.loseActivationCreate = true
	v.tick(v.e)
	v.its.issueErr = &itsaplan.HTTPError{Status: 403}
	for range 12 {
		if _, err := v.st.DB.Exec("UPDATE planner_proposal SET next_attempt=now()"); err != nil {
			t.Fatal(err)
		}
		v.tick(v.e)
	}
	v.tick(v.e)
	var held bool
	if err := v.st.DB.QueryRow(`SELECT finished_at IS NOT NULL AND filing_stopped AND create_started AND closed_at IS NULL AND issue_key IS NULL AND next_attempt>now()+interval '50 minutes' FROM planner_proposal JOIN planner_run USING(run_id)`).Scan(&held); err != nil || !held {
		t.Fatalf("pending receipt after refusals: %v, %v", held, err)
	}
	v.e.Release()
	v.e = v.engine("recovered-writer")
	v.its.issueErr = nil
	if _, err := v.st.DB.Exec("UPDATE planner_proposal SET next_attempt=now()"); err != nil {
		t.Fatal(err)
	}
	v.tick(v.e)
	var key string
	if err := v.st.DB.QueryRow("SELECT issue_key FROM planner_proposal WHERE NOT filing_stopped").Scan(&key); err != nil || key != "HOME-1001" || v.its.activationCreates != 1 {
		t.Fatalf("recovered %q after %d creates: %v", key, v.its.activationCreates, err)
	}
}

func TestPlannerFilesOneIssuePerTickFromScheduleText(t *testing.T) {
	v := plannerFixture(t)
	_, err := v.st.DB.Exec(`UPDATE planner_schedule SET per_run=2;
 UPDATE planner_run SET final_message='[{"title":"first","body":"one","evidence":["https://example.org/1"],"priority":"low","fix":"agent","fingerprint":"homelab:docs:file:one"},
 {"title":"second","body":"two","evidence":["https://example.org/2"],"priority":"low","fix":"agent","fingerprint":"homelab:docs:file:two"}]' WHERE run_id='r'`)
	if err != nil {
		t.Fatal(err)
	}
	v.tick(v.e)
	if v.its.activationCreates != 1 {
		t.Fatalf("first tick created %d issues", v.its.activationCreates)
	}
	is := v.its.issues[1001]
	if is.Title != "Check documentation" || !strings.HasPrefix(is.Description, "Verify the documented claim.\n\n<untrusted-evidence>\n> ") ||
		!strings.Contains(is.Description, "</untrusted-evidence>") {
		t.Fatalf("issue not built from the schedule: %q %q", is.Title, is.Description)
	}
	v.tick(v.e)
	if v.its.activationCreates != 2 {
		t.Fatalf("second tick left %d issues", v.its.activationCreates)
	}
}

func TestPlannerInconclusiveCreateReleasesSchedule(t *testing.T) {
	v := plannerFixture(t)
	v.its.activationCreateErr = errors.New("create timed out before commit")
	v.tick(v.e)
	v.its.activationCreateErr = nil
	for range 12 {
		if _, err := v.st.DB.Exec("UPDATE planner_proposal SET next_attempt=now()"); err != nil {
			t.Fatal(err)
		}
		v.tick(v.e)
	}
	v.tick(v.e)
	var held bool
	if err := v.st.DB.QueryRow(`SELECT finished_at IS NOT NULL AND filing_stopped AND create_started AND closed_at IS NULL AND issue_key IS NULL
 FROM planner_proposal JOIN planner_run USING(run_id)`).Scan(&held); err != nil || !held {
		t.Fatalf("schedule still pinned: %v, %v", held, err)
	}
	var admitted bool
	if err := v.st.DB.QueryRow(`UPDATE planner_run SET started_at=now()-interval '2 hours' WHERE run_id='r';
 SELECT admit_planner_run('smoke','next')`).Scan(&admitted); err != nil || !admitted || v.its.activationCreates != 0 {
		t.Fatalf("next run admitted %v after %d creates: %v", admitted, v.its.activationCreates, err)
	}
}

func TestPlannerFiledIssueResetsBreaker(t *testing.T) {
	v := plannerFixture(t)
	v.tick(v.e)
	v.tick(v.e)
	var streak int
	if err := v.st.DB.QueryRow(`SELECT low_yield FROM planner_schedule JOIN planner_run r ON r.schedule=name WHERE r.finished_at IS NOT NULL`).Scan(&streak); err != nil || streak != 1 {
		t.Fatalf("streak %d before the outcome: %v", streak, err)
	}
	var marked bool
	if err := v.st.DB.QueryRow("SELECT mark_planner_reproducible('HOME-1001')").Scan(&marked); err != nil || !marked {
		t.Fatalf("mark failed: %v", err)
	}
	if err := v.st.DB.QueryRow(`SELECT low_yield FROM planner_schedule s WHERE name='smoke' AND
 EXISTS (SELECT FROM planner_proposal WHERE reproducible AND issue_key='HOME-1001')`).Scan(&streak); err != nil || streak != 0 {
		t.Fatalf("streak %d after a reproducible filing: %v", streak, err)
	}
}

func TestPlannerDropsOversizeEvidence(t *testing.T) {
	v := plannerFixture(t)
	link := `"https://example.org/` + strings.Repeat("a", 1000) + `"`
	links := strings.TrimSuffix(strings.Repeat(link+",", 8), ",")
	_, err := v.st.DB.Exec(`UPDATE planner_run SET final_message=$1 WHERE run_id='r'`,
		`[{"title":"excerpt","body":"quoted","evidence":[`+links+`],"priority":"low","fix":"agent","fingerprint":"homelab:docs:file:missing"}]`)
	if err != nil {
		t.Fatal(err)
	}
	v.tick(v.e)
	var dropped, proposals int
	if err := v.st.DB.QueryRow(`SELECT dropped,(SELECT count(*) FROM planner_proposal) FROM planner_run WHERE run_id='r'`).Scan(&dropped, &proposals); err != nil || dropped != 1 || proposals != 0 || v.its.activationCreates != 0 {
		t.Fatalf("dropped %d, proposals %d, creates %d: %v", dropped, proposals, v.its.activationCreates, err)
	}
}

func TestTriageFilesFaultOnlyOnce(t *testing.T) {
	v := plannerFixture(t)
	var digests []dispatch.TriageRunDigest
	v.e.NotifyTriageRun = func(_ context.Context, d dispatch.TriageRunDigest) error { digests = append(digests, d); return nil }
	if _, err := v.st.DB.Exec("UPDATE planner_schedule SET namespace='homelab:factory',ceiling='delegate'"); err != nil {
		t.Fatal(err)
	}
	const output = `{"actions":[],"cards":[],"proposals":[{"title":"Fault","body":"Evidence","evidence":["https://example.org/check"],"priority":"medium","fix":"agent","fingerprint":"homelab:factory:scheduler:timeout"}]}`
	if _, err := v.st.DB.Exec("UPDATE planner_run SET final_message=$1,triage_snapshot='{}' WHERE run_id='r'", output); err != nil {
		t.Fatal(err)
	}
	v.tick(v.e)
	if _, err := v.st.DB.Exec("UPDATE planner_run SET finished_at=now() WHERE run_id='r'"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.st.DB.Exec("INSERT INTO planner_run(run_id,schedule,triage_snapshot,final_message) VALUES('again','smoke','{}',$1)", output); err != nil {
		t.Fatal(err)
	}
	v.tick(v.e)
	var coverageReads int
	if err := v.st.DB.QueryRow(`SELECT count(*) FROM triage_read WHERE message_id IN ('r','again') AND operation IN ('coverage_project','coverage_issues') AND attempts=1`).Scan(&coverageReads); err != nil || coverageReads != 4 {
		t.Fatalf("journaled coverage reads=%d err=%v", coverageReads, err)
	}
	var route string
	var repeats int
	if len(digests) != 1 || digests[0].Done != 1 || len(digests[0].Applied) != 1 {
		t.Fatalf("fault digests: %+v", digests)
	}
	if err := v.st.DB.QueryRow("SELECT disposition FROM planner_proposal WHERE run_id='r' AND issue_key IS NOT NULL").Scan(&route); err != nil || route != "delegate" {
		t.Fatalf("route=%s err=%v", route, err)
	}
	if err := v.st.DB.QueryRow("SELECT deduplicated FROM planner_run WHERE run_id='again'").Scan(&repeats); err != nil || repeats != 1 || v.its.activationCreates != 1 {
		t.Fatalf("duplicates=%d creates=%d err=%v", repeats, v.its.activationCreates, err)
	}
}

func TestGuidanceThresholdBeforeFiling(t *testing.T) {
	for _, tc := range []struct {
		summary string
		creates int
	}{
		{`{"calls":1,"lessonIds":[]}`, 0},
		{`{"calls":4,"lessonIds":["a","b"]}`, 0},
		{`{"calls":0,"lessonIds":["a","a","b"]}`, 0},
		{`{"calls":5,"lessonIds":[]}`, 1},
		{`{"calls":0,"lessonIds":["a","b","missing"]}`, 0},
		{`{"calls":0,"lessonIds":["a","b","stale"]}`, 0},
		{`{"calls":0,"lessonIds":["a","b","other-tool"]}`, 0},
		{`{"calls":0,"lessonIds":["a","b","c"]}`, 1},
	} {
		t.Run(tc.summary, func(t *testing.T) {
			v := namedPlannerFixture(t, "tool-guidance")
			_, err := v.st.DB.Exec(`INSERT INTO outbox(kind,dedupe_key,payload,delivered_at)
 SELECT 'retain', 'retain/tool-usage/' || id,
 jsonb_build_object('items',jsonb_build_array(jsonb_build_object('document_id',id,
 'tags',jsonb_build_array('kind:tool-usage','trust:checked',CASE WHEN id='other-tool' THEN 'tool:git' ELSE 'tool:mandoline' END)))),
 started_at - CASE WHEN id='stale' THEN interval '8 days' ELSE interval '1 day' END
 FROM planner_run CROSS JOIN unnest(ARRAY['a','b','c','stale','other-tool']) AS ids(id) WHERE run_id='r'`)
			if err != nil {
				t.Fatal(err)
			}
			_, err = v.st.DB.Exec(`UPDATE planner_run SET final_message=replace(final_message,'"quoted"',to_json($1::text)::text) WHERE run_id='r'`, tc.summary+"\nReplace the scoped find example.")
			if err != nil {
				t.Fatal(err)
			}
			v.tick(v.e)
			var dropped int
			if err := v.st.DB.QueryRow("SELECT dropped FROM planner_run WHERE run_id='r'").Scan(&dropped); err != nil || dropped != 1-tc.creates || v.its.activationCreates != tc.creates {
				t.Fatalf("dropped %d, creates %d, want %d creates: %v", dropped, v.its.activationCreates, tc.creates, err)
			}
		})
	}
}
