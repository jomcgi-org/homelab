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

func TestPlannerRequiresCanceledIssueOverride(t *testing.T) {
	for _, tc := range []struct {
		name, rationale, answer, description string
		accepted                             bool
	}{
		{"backlog wait for release", "", "", "", false},
		{"intervening priority", "", "", "", false},
		{"intervening activity", "", "", "", true},
		{"no override", "", "", "", false},
		{"condition still unmet", "Cancel until documentation ships.", "The documentation is still unpublished at https://example.org/doc", "", false},
		{"unrelated assertion", "Cancel until documentation ships.", "please reconsider", "", false},
		{"unrelated cited change", "Cancel until documentation ships.", "The network now supports routing at https://example.org/routing", "", false},
		{"different decision", "A different decision", "Documentation is published at https://example.org/doc", "", false},
		{"previous evidence", "Cancel until documentation ships.", "Documentation is published at https://example.org/doc", "See https://example.org/doc", false},
		{"historical decision", "Last applied cancellation decision (current transition date unavailable): Cancel until documentation ships.", "Documentation is published at https://example.org/doc", "", false},
		{"unknown transition", "Historical cancellation comment (current transition date unavailable): Cancel until documentation ships.", "Documentation is published at https://example.org/doc", "", false},
		{"equivalent URL", "Cancel until documentation ships.", "Documentation is published at https://example.org/doc", "See https://EXAMPLE.ORG/doc", false},
		{"unconfirmed citation", "Cancel until documentation ships.", "Documentation is now published at https://example.org/doc", "", false},
		{"stale confirmation", "Cancel until documentation ships.", "The upstream manual is now published at https://example.org/doc", "", false},
		{"edited confirmation", "Cancel until documentation ships.", "The upstream manual is now published at https://example.org/doc", "", false},
		{"non-maintainer confirmation", "Cancel until documentation ships.", "The upstream manual is now published at https://example.org/doc", "", false},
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
			v.its.decisionComments = []itsaplan.FeedItem{{Kind: "comment", EditedAt: []byte("null"), CreatedAt: "2026-01-01T00:00:00Z", IssueID: 17, ActorUserID: "joe-id", Body: "Cancel until documentation ships."}}
			if tc.name == "backlog wait for release" || tc.name == "intervening activity" || tc.name == "intervening priority" {
				v.its.issues[17].ColumnID = 5
				v.its.issues[17].StatusSince = time.Date(2026, 1, 1, 0, 0, 30, 0, time.UTC)
				v.its.decisionComments[0].Body = "Wait for upstream release"
			}
			if tc.name == "intervening activity" || tc.name == "intervening priority" {
				action := "column"
				if tc.name == "intervening priority" {
					action = "priority"
				}
				v.its.decisionComments = append([]itsaplan.FeedItem{{Kind: "activity", IssueID: 17, Action: action, CreatedAt: "2026-01-01T00:00:15Z"}}, v.its.decisionComments...)
			}
			if tc.name == "unrelated cited change" {
				if _, err := v.st.DB.Exec(`UPDATE planner_run SET final_message=replace(final_message,'https://example.org/doc','https://example.org/routing') WHERE run_id='r'`); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "new evidence" || tc.name == "edited confirmation" || tc.name == "stale confirmation" || tc.name == "non-maintainer confirmation" {
				author, at := "joe-id", "2026-02-01T00:00:00Z"
				if tc.name == "stale confirmation" {
					at = "2025-12-01T00:00:00Z"
				}
				if tc.name == "non-maintainer confirmation" {
					author = "someone-else"
				}
				v.its.decisionComments = append(v.its.decisionComments, itsaplan.FeedItem{Kind: "comment", EditedAt: []byte("null"), IssueID: 17, ActorUserID: author, CreatedAt: at, Body: "Confirm override homelab:docs:file:missing: " + tc.answer})
			}
			if tc.name == "edited confirmation" {
				v.its.decisionComments[1].EditedAt = []byte(`"2026-02-02T00:00:00Z"`)
			}
			if tc.name == "new evidence" {
				tc.rationale += "\nReviewed by 👩\u200d💻."
				v.its.decisionComments[0].Body = tc.rationale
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
			var n int
			if err := v.st.DB.QueryRow("SELECT count(*) FROM triage_read WHERE message_id='admission/r' AND operation='decision_comments' AND target='HOME-17/page/0' AND writer_epoch>0").Scan(&n); err != nil || n != 1 {
				t.Fatalf("journal count %d: %v", n, err)
			}
		})
	}
}

func TestRenamedArchivedRejection(t *testing.T) {
	for _, tc := range []struct {
		title   string
		triage  bool
		creates int
	}{
		{"Synchronize the downstream repositories with upstream", false, 0},
		{"Update downstream repositories to require signed commits", false, 1},
		{"Synchronize the downstream repositories with upstream", true, 0},
		{"Align downstream mirrors with source", true, 0},
		{"Merge fork changes into upstream", true, 1},
		{"Fast-forward our maintained forks to the latest upstream commit", true, 0},
		{"Bring our forks up to date with their parent repositories", false, 0},
		{"Bring our forks up to date with their parent repositories", true, 0},
		{"Update downstream repositories to require signed commits", true, 1},
	} {
		t.Run(tc.title, func(t *testing.T) {
			v := plannerFixture(t)
			v.its.archived = []itsaplan.Issue{{ID: 17, Identifier: "HOME-17", Title: "Rebase downstream forks", ColumnID: 4}}
			v.its.decisionComments = []itsaplan.FeedItem{{Kind: "comment", EditedAt: []byte("null"), IssueID: 17, ActorUserID: "joe-id", Body: "Cancel old plan."}}
			_, err := v.st.DB.Exec(`UPDATE planner_run SET final_message=replace(final_message,'excerpt',$1) WHERE run_id='r'`, tc.title)
			if err != nil {
				t.Fatal(err)
			}
			if tc.triage {
				if _, err := v.st.DB.Exec(`UPDATE planner_run SET triage_snapshot='{}',final_message=jsonb_build_object('actions','[]'::jsonb,'cards','[]'::jsonb,'proposals',final_message::jsonb)::text WHERE run_id='r'`); err != nil {
					t.Fatal(err)
				}
			}
			v.tick(v.e)
			if v.its.activationCreates != tc.creates {
				t.Fatalf("created %d issues, want %d", v.its.activationCreates, tc.creates)
			}
		})
	}
}

func TestShelvedIssueRefusesExactTitle(t *testing.T) {
	for _, mode := range []string{"planner", "triage"} {
		t.Run(mode, func(t *testing.T) {
			v := plannerFixture(t)
			v.its.issues[17] = &itsaplan.Issue{ID: 17, Identifier: "HOME-17", Title: "excerpt", ColumnID: 5, StatusSince: time.Unix(1, 0)}
			v.its.decisionComments = []itsaplan.FeedItem{{Kind: "comment", EditedAt: []byte("null"), IssueID: 17, ActorUserID: "joe-id", CreatedAt: "2026-01-01T00:00:00Z", Body: "This should wait until the release."}}
			if mode == "triage" {
				if _, err := v.st.DB.Exec(`UPDATE planner_run SET triage_snapshot='{}',final_message=jsonb_build_object('actions','[]'::jsonb,'cards','[]'::jsonb,'proposals',final_message::jsonb)::text WHERE run_id='r'`); err != nil {
					t.Fatal(err)
				}
			}
			v.tick(v.e)
			var deduplicated, reservations int
			if err := v.st.DB.QueryRow(`SELECT deduplicated,(SELECT count(*) FROM planner_proposal WHERE run_id='r') FROM planner_run WHERE run_id='r'`).Scan(&deduplicated, &reservations); err != nil || deduplicated != 1 || reservations != 0 || v.its.activationCreates != 0 {
				t.Fatalf("deduplicated=%d reserved=%d created=%d: %v", deduplicated, reservations, v.its.activationCreates, err)
			}
		})
	}
}

func TestFilingChecksDecisionAfterReservation(t *testing.T) {
	v := plannerFixture(t)
	const work = "Emit a notification when the standby loses quorum."
	if _, err := v.st.DB.Exec("UPDATE planner_run SET final_message=replace(final_message,'quoted',$1) WHERE run_id='r'", work); err != nil {
		t.Fatal(err)
	}
	v.its.activationCreateErr = &itsaplan.HTTPError{Status: 403}
	v.tick(v.e)
	v.its.activationCreateErr = nil
	if _, err := v.st.DB.Exec("UPDATE planner_proposal SET next_attempt=now()"); err != nil {
		t.Fatal(err)
	}
	archived := time.Now()
	v.its.archived = []itsaplan.Issue{{ArchivedAt: &archived, ID: 17, Identifier: "HOME-17", Title: "Earlier request", Description: work, ColumnID: 5, StatusSince: time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)}}
	v.its.decisionComments = []itsaplan.FeedItem{{Kind: "comment", EditedAt: []byte("null"), IssueID: 17, ActorUserID: "joe-id", CreatedAt: "2026-01-01T00:00:00Z", Body: "This should wait until the release."}}
	v.tick(v.e)
	var stopped bool
	if err := v.st.DB.QueryRow("SELECT filing_stopped AND NOT create_started FROM planner_proposal WHERE run_id='r'").Scan(&stopped); err != nil || !stopped || v.its.activationCreates != 0 {
		t.Fatalf("stopped=%v creates=%d err=%v", stopped, v.its.activationCreates, err)
	}
}

func TestUnresolvedDispositionHoldsOnlyMatchingProposal(t *testing.T) {
	v := plannerFixture(t)
	v.its.issues[17] = &itsaplan.Issue{ID: 17, Identifier: "HOME-17", Title: "excerpt", ColumnID: 5, StatusSince: time.Unix(1, 0)}
	v.its.exhaustedFeedID = 17
	if _, err := v.e.TriageSnapshot(v.ctx, "bounded-feed", 25); err != nil {
		t.Fatal(err)
	}
	var reason string
	if err := v.st.DB.QueryRow("SELECT rejection_reason FROM triage_index WHERE rejected AND issue_id=17").Scan(&reason); err != nil || !strings.Contains(reason, "unresolved") {
		t.Fatalf("reason=%q err=%v", reason, err)
	}
	if _, err := v.st.DB.Exec(`UPDATE planner_run SET final_message=(final_message::jsonb || jsonb_build_array((final_message::jsonb->0) || '{"title":"Independent change","fingerprint":"homelab:docs:file:other"}'::jsonb))::text WHERE run_id='r'`); err != nil {
		t.Fatal(err)
	}
	v.tick(v.e)
	var deduplicated int
	var fingerprint string
	if err := v.st.DB.QueryRow("SELECT r.deduplicated,p.fingerprint FROM planner_run r JOIN planner_proposal p USING(run_id) WHERE r.processed AND r.run_id='r'").Scan(&deduplicated, &fingerprint); err != nil || deduplicated != 1 || fingerprint != "homelab:docs:file:other" || v.its.activationCreates != 1 {
		t.Fatalf("dedup=%d fingerprint=%q creates=%d err=%v", deduplicated, fingerprint, v.its.activationCreates, err)
	}
}
