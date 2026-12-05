package dispatch_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/planner"
)

func plannerFixture(t *testing.T) *env {
	v := newEnv(t)
	v.e.Release()
	v.cfg.Bindings[0].ItsaplanProject = "HOME"
	v.cfg.PlannerSchedules = []planner.Schedule{{
		Name: "smoke", Namespace: "homelab:docs", Ceiling: "unknown",
		MinInterval: time.Hour, Cooldown: 24 * time.Hour, PerRun: 1,
		IssueTitle: "Check documentation", Instructions: "Verify the documented claim.",
	}}
	v.e = v.engine("planner-test")
	var admitted bool
	if err := v.st.DB.QueryRow("SELECT admit_planner_run('smoke','r')").Scan(&admitted); err != nil || !admitted {
		t.Fatalf("planner admission = %v, %v", admitted, err)
	}
	_, err := v.st.DB.Exec(`UPDATE planner_run SET final_message='[{"title":"excerpt","body":"quoted","evidence":["https://example.org/doc"],"priority":"low","fix":"agent","fingerprint":"homelab:docs:file:missing"}]' WHERE run_id='r'`)
	if err != nil {
		t.Fatal(err)
	}
	return v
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

func TestPlannerRequiresCanceledIssueOverride(t *testing.T) {
	for _, tc := range []struct {
		name, rationale, answer, description string
		accepted                             bool
	}{
		{"no override", "", "", "", false},
		{"unrelated assertion", "Cancel until documentation ships.", "please reconsider", "", false},
		{"unrelated cited change", "Cancel until documentation ships.", "The network now supports routing at https://example.org/routing", "", false},
		{"different decision", "A different decision", "Documentation is published at https://example.org/doc", "", false},
		{"previous evidence", "Cancel until documentation ships.", "Documentation is published at https://example.org/doc", "See https://example.org/doc", false},
		{"historical decision", "Last applied cancellation decision (current transition date unavailable): Cancel until documentation ships.", "Documentation is published at https://example.org/doc", "", false},
		{"unknown transition", "Historical cancellation comment (current transition date unavailable): Cancel until documentation ships.", "Documentation is published at https://example.org/doc", "", false},
		{"equivalent URL", "Cancel until documentation ships.", "Documentation is published at https://example.org/doc", "See https://EXAMPLE.ORG/doc", false},
		{"new evidence", "Cancel until documentation ships.", "The upstream manual is now published at https://example.org/doc", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := plannerFixture(t)
			v.its.issues[17] = &itsaplan.Issue{ID: 17, Identifier: "HOME-17", StatusSince: time.Unix(1, 0), Title: "excerpt", ColumnID: 4, Description: tc.description}
			if tc.name == "unknown transition" || tc.name == "historical decision" {
				v.its.issues[17].StatusSince = time.Time{}
			}
			if tc.name == "historical decision" {
				id := v.joeDecides(nil, 17, "HOME-17", "cancel", "canceled", "Cancel until documentation ships.")
				if _, err := v.st.DB.Exec(`UPDATE joe_decision SET state='done',verified_at=now(),confirmed_at=now(),field_written_at=now(),applied_at=now(),joe_words=rationale WHERE id=$1`, id); err != nil {
					t.Fatal(err)
				}
			}
			v.its.decisionComments = []itsaplan.FeedItem{{CreatedAt: "2026-01-01T00:00:00Z", IssueID: 17, ActorUserID: "joe-id", Body: "Cancel until documentation ships."}}
			if tc.name == "unrelated cited change" {
				if _, err := v.st.DB.Exec(`UPDATE planner_run SET final_message=replace(final_message,'https://example.org/doc','https://example.org/routing') WHERE run_id='r'`); err != nil {
					t.Fatal(err)
				}
			}
			if tc.answer != "" {
				_, err := v.st.DB.Exec(`UPDATE planner_run SET final_message=jsonb_set(final_message::jsonb,'{0,override}',jsonb_build_object('issue','HOME-17','rationale',$1::text,'reason',$2::text))::text WHERE run_id='r'`, tc.rationale, tc.answer)
				if err != nil {
					t.Fatal(err)
				}
			}
			v.tick(v.e)
			if (v.its.activationCreates == 1) != tc.accepted {
				t.Fatalf("creates %d", v.its.activationCreates)
			}
			wantPages := 1
			if tc.name == "historical decision" {
				wantPages = 0
			}

			var n int
			if err := v.st.DB.QueryRow("SELECT count(*) FROM triage_read WHERE message_id='admission/r' AND target='HOME-17/page/0' AND writer_epoch>0").Scan(&n); err != nil || n != wantPages {
				t.Fatalf("journal count %d: %v", n, err)
			}
		})
	}
}

func TestRenamedArchivedRejection(t *testing.T) {
	v := plannerFixture(t)
	v.its.archived = []itsaplan.Issue{{ID: 17, Identifier: "HOME-17", Title: "Rebase documentation forks", ColumnID: 4}}
	v.its.decisionComments = []itsaplan.FeedItem{{IssueID: 17, ActorUserID: "joe-id", Body: "Cancel old plan."}}
	_, err := v.st.DB.Exec(`UPDATE planner_run SET final_message=replace(final_message,'excerpt','Refresh forks with a documentation rebase') WHERE run_id='r'`)
	if err != nil {
		t.Fatal(err)
	}
	v.tick(v.e)
	if v.its.activationCreates != 0 {
		t.Fatal("renamed archived cancellation was refiled")
	}
}
