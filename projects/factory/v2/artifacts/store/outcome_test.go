package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/pgtest"
	"github.com/jomcgi/homelab/projects/factory/v2/outcome"
)

func TestAuditorScanReceiptAndRoles(t *testing.T) {
	ctx := t.Context()
	owner := openTestDB(t)
	admin := pgtest.OpenAsRole(t, owner, "test")
	if _, err := admin.Exec("DO $$ BEGIN IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname='factory_mesh_meter') THEN CREATE ROLE factory_mesh_meter; END IF; END $$"); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec("SELECT factory_v2.provision_roles()"); err != nil {
		t.Fatal(err)
	}
	s := Store{DB: pgtest.OpenAsRole(t, owner, "factory_v2_artifacts")}
	for _, role := range []string{"factory_v2_worker", "factory_v2_intsec", "factory_broker_accounting", "factory_mesh_meter"} {
		for _, table := range []string{"outcome_merge", "escape_scan", "escaped_defect", "fix_verdict", "human_step_in", "scheduled_pass_run", "pass_proposal"} {
			var has bool
			if err := owner.QueryRow(`SELECT has_table_privilege($1,'factory_v2.'||$2,'SELECT,INSERT,UPDATE,DELETE')`, role, table).Scan(&has); err != nil || has {
				t.Fatalf("%s on %s: %v %v", role, table, has, err)
			}
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	m := outcome.Merge{NodeID: "a", Repo: "o/r", Branch: "main", PRNumber: 1, MergeSHA: "sha", IssueKey: "HOME-1", IsFactory: true, MergedAt: now.Add(-18 * 24 * time.Hour)}
	b := outcome.MergeBatch{Merges: []outcome.Merge{m}, StepIns: []outcome.StepIn{{StepInID: "rev", Actor: "joe", OccurredAt: now.Add(-time.Hour)}}, SyncedThrough: now}
	for range 2 {
		if err := s.SyncMerges(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	a, err := s.OutcomeSummary(ctx, now)
	if err != nil || a.StepIns7d != 1 || a.StepInsPerMergedItem != nil || a.EscapeRate != nil {
		t.Fatalf("initial summary %+v %v", a, err)
	}
	d, err := s.NextDueScan(ctx, now)
	if err != nil || d == nil || !d.Until.Equal(m.MergedAt.Add(outcome.EscapeWindow)) {
		t.Fatalf("due %+v %v", d, err)
	}
	if err := s.BoundScan(ctx, "a", outcome.ScanBound{Since: d.Since, Until: d.Until}); err != nil {
		t.Fatal(err)
	}
	if err := s.FailScan(ctx, "a", outcome.ScanFailure{RetryAt: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if next, err := s.NextDueScan(ctx, now); err != nil || next != nil {
		t.Fatalf("retry %+v %v", next, err)
	}
	next, err := s.NextDueScan(ctx, now.Add(2*time.Hour))
	if err != nil || next.Failures != 1 || !next.Until.Equal(d.Until) {
		t.Fatalf("retry %+v %v", next, err)
	}
	for i := range outcome.MaxEscapeFailures {
		retry := now.Add(time.Duration(i+3) * time.Hour)
		if err := s.FailScan(ctx, "a", outcome.ScanFailure{DeferOnly: true, RetryAt: retry}); err != nil {
			t.Fatal(err)
		}
		if due, err := s.NextDueScan(ctx, retry.Add(-time.Second)); err != nil || due != nil {
			t.Fatalf("not deferred: %+v %v", due, err)
		}
		if due, err := s.NextDueScan(ctx, retry); err != nil || due == nil || due.Failures != 1 || !due.Until.Equal(d.Until) || !due.Since.Equal(d.Since) {
			t.Fatalf("deferral changed scan: %+v %v", due, err)
		}
	}
	page := outcome.ScanPage{Next: d.Until, Done: true, Found: []outcome.EscapeFinding{{NodeID: "other", Behaviour: "bug", FixSHA: "fix", Rule: "candidate", FixedAt: d.Until.Add(-time.Hour), Paths: []string{"x"}}}}
	if err := s.CommitScan(ctx, "a", page); !errors.Is(err, ErrInvalidInput) {
		t.Fatal(err)
	}
	page.Found[0].NodeID = "a"
	for range 2 {
		if err := s.CommitScan(ctx, "a", page); err != nil {
			t.Fatal(err)
		}
	}
	a, err = s.OutcomeSummary(ctx, now)
	if err != nil || a.EscapeRate != nil || len(a.ToJudge) != 1 || a.ToJudge[0].Key != "1-bug" {
		t.Fatalf("pending %+v %v", a, err)
	}
	evidence, err := json.Marshal(map[string]any{"outcome_auditor": a})
	if err != nil {
		t.Fatal(err)
	}
	run := outcome.PassRun{PassName: "delivery-metrics", TurnID: "turn", Bucket: "day", Status: "staged", Evidence: evidence}
	if ok, err := s.RecordPassRun(ctx, run); err != nil || !ok {
		t.Fatal(err)
	}
	assertShown := func(want bool) {
		t.Helper()
		var shown bool
		if err := s.DB.QueryRow("SELECT shown_at IS NOT NULL FROM factory_v2.escaped_defect WHERE node_id='a'").Scan(&shown); err != nil || shown != want {
			t.Fatalf("shown = %v, want %v: %v", shown, want, err)
		}
	}
	assertShown(false)
	bad := run
	bad.Status, bad.Evidence, bad.ShownEscapeKeys = "failed", nil, []string{"1-bug"}
	if _, err := s.RecordPassRun(ctx, bad); !errors.Is(err, ErrInvalidInput) {
		t.Fatal(err)
	}
	assertShown(false)
	run.Status = "completed"
	run.ShownEscapeKeys = []string{"1-bug"}
	// The worker encodes absent evidence as JSON null on the HTTP wire.
	run.Evidence = json.RawMessage("null")
	run.ItemsCreated = 1
	run.Proposals = []outcome.Proposal{{IssueKey: "HOME-2", IssueID: 2, Fingerprint: "homelab:metrics:escape:1-bug", Disposition: "delegate"}}
	for i := range 2 {
		if ok, err := s.RecordPassRun(ctx, run); err != nil || ok != (i == 0) {
			t.Fatalf("receipt %t %v", ok, err)
		}
	}
	assertShown(true)
	got, err := s.GetPassRun(ctx, "turn")
	if err != nil || got.Status != "completed" || len(got.Evidence) == 0 {
		t.Fatalf("run %+v %v", got, err)
	}
	st, err := s.GetPassState(ctx, run.PassName)
	if err != nil || st.Created24h != 1 || st.Runs7d != 1 || st.Delegated24h != 1 || len(st.Fingerprints) != 1 {
		t.Fatalf("state %+v %v", st, err)
	}
	a, err = s.OutcomeSummary(ctx, now)
	if err != nil || a.EscapeRate == nil || *a.EscapeRate != 1 || len(a.ToJudge) != 0 {
		t.Fatalf("confirmed %+v %v", a, err)
	}
}

func TestAuditorVerdictTransitions(t *testing.T) {
	ctx := t.Context()
	s := Store{DB: pgtest.OpenAsRole(t, openTestDB(t), "factory_v2_artifacts")}
	now := time.Now().UTC().Truncate(time.Second)
	start := now.Add(-120 * time.Hour)
	seconds := int64(7200)
	m := outcome.Merge{NodeID: "a", Repo: "o/r", Branch: "main", PRNumber: 1, MergeSHA: "sha", IssueKey: "HOME-1", IsFactory: true, MergedAt: start, StartToMergeSeconds: &seconds}
	revert := outcome.Merge{NodeID: "b", Repo: "o/r", Branch: "main", PRNumber: 2, MergeSHA: "r", RevertsPR: 1, MergedAt: start.Add(2 * time.Hour)}
	if err := s.SyncMerges(ctx, outcome.MergeBatch{Merges: []outcome.Merge{revert}}); err != nil {
		t.Fatal(err)
	}
	if a, err := s.OutcomeSummary(ctx, now); err != nil || a.SyncedThrough != nil {
		t.Fatalf("intermediate watermark: %+v %v", a, err)
	}
	if err := s.SyncMerges(ctx, outcome.MergeBatch{Merges: []outcome.Merge{m}, SyncedThrough: now}); err != nil {
		t.Fatal(err)
	}
	a, err := s.OutcomeSummary(ctx, now)
	if err != nil || a.FactoryMerges7d != 1 || a.StepInsPerMergedItem == nil || *a.StepInsPerMergedItem != 0 {
		t.Fatalf("summary %+v %v", a, err)
	}
	f := outcome.FixRecord{IssueKey: m.IssueKey, IssueID: 1, Fingerprint: "homelab:metrics:one:two", Metric: "start_to_merge_hours_p50", Cause: "cause", Project: "HOME", BaselineFrom: start.Add(-72 * time.Hour), BaselineTo: start, FiledAt: start}
	for metric := range metricSQL {
		v, err := s.MeasureMetric(ctx, "HOME", metric, start, now)
		measured := metric == "start_to_merge_hours_p50" || metric == "start_to_merge_hours_p90" || metric == "change_failure_rate"
		if err != nil || measured && (v.Sample != 1 || v.Value == nil) || !measured && (v.Sample != 0 || v.Value != nil) || metric == f.Metric && *v.Value != 2 {
			t.Fatalf("%s %+v %v", metric, v, err)
		}
	}
	if err := s.FileFix(ctx, f); err != nil {
		t.Fatal(err)
	}
	pr, err := s.FindMergedPR(ctx, m.IssueKey)
	if err != nil || pr == nil {
		t.Fatal(err)
	}
	move := func(tr outcome.Transition, want bool) {
		t.Helper()
		ok, err := s.TransitionFix(ctx, m.IssueKey, tr)
		if err != nil || ok != want {
			t.Fatalf("%s %v %v", tr.Action, ok, err)
		}
	}
	move(outcome.Transition{Action: "mark_merged", PR: *pr}, true)
	edited := m
	edited.IssueKey = "HOME-99"
	if err := s.SyncMerges(ctx, outcome.MergeBatch{Merges: []outcome.Merge{edited}}); err != nil {
		t.Fatal(err)
	}
	if reverted, err := s.IsPRReverted(ctx, pr.Number); err != nil || !reverted {
		t.Fatalf("revert after body edit: %t %v", reverted, err)
	}
	end := start.Add(72 * time.Hour)
	move(outcome.Transition{Action: "mark_observing", At: start, Revision: "1@sha", WindowEnd: end}, true)
	st, err := s.Settlement(ctx, m.IssueKey)
	if err != nil || !st.RevertedInWindow || !st.RevertScanDone {
		t.Fatalf("settle %+v %v", st, err)
	}
	move(outcome.Transition{Action: "extend_window", ExpectedWindowEnd: end, WindowEnd: end.Add(24 * time.Hour)}, true)
	verdict := outcome.Transition{Action: "write_verdict_once", ExpectedWindowEnd: end, At: now, Outcome: outcome.FixOutcome{Verdict: "rejected", Reason: "reverted"}}
	move(verdict, false)
	verdict.ExpectedWindowEnd = end.Add(24 * time.Hour)
	move(verdict, true)
	move(verdict, false)
	if err := s.FileFix(ctx, f); err != nil {
		t.Fatal(err)
	}
	due, err := s.ListFixes(ctx, "HOME", "", &now, 10)
	if err != nil || len(due) != 1 || due[0].Verdict != "rejected" {
		t.Fatalf("due %+v %v", due, err)
	}
	move(outcome.Transition{Action: "mark_commented", At: now}, true)
	due, err = s.ListFixes(ctx, "HOME", "", &now, 10)
	if err != nil || len(due) != 0 {
		t.Fatalf("after comment %+v %v", due, err)
	}
}

func TestAuditorCommittedUsage(t *testing.T) {
	ctx := t.Context()
	owner := openTestDB(t)
	s := Store{DB: pgtest.OpenAsRole(t, owner, "factory_v2_artifacts")}
	now := time.Now().UTC().Truncate(time.Second)
	m := outcome.Merge{NodeID: "n", Repo: "o/r", PRNumber: 1, Branch: "main", IssueKey: "HOME-1", MergeSHA: "abc", MergedAt: now, IsFactory: true}
	if err := s.SyncMerges(ctx, outcome.MergeBatch{Merges: []outcome.Merge{m}}); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"input_tokens":20,"output_tokens":30}`)
	sha := fmt.Sprintf("%x", sha256.Sum256(raw))
	for role, workflow := range map[string]string{"coder": "wi/homelab/HOME/HOME-1", "reviewer": "pr-review/o/r/1"} {
		if _, err := owner.Exec(`INSERT INTO factory_v2.turn_grant(turn_id,workflow_id,turn_seq,atespace,pool_namespace,pool_name,actor_name,state,role,output_prefix,expires_at)
 VALUES($1,$2,1,'factory-r-homelab','p','p',$1,'committed',$1,'out',now())`, role, workflow); err != nil {
			t.Fatal(err)
		}
		if _, err := owner.Exec(`INSERT INTO factory_v2.turn_blob(turn_id,name,s3_key,sha256,size_bytes) VALUES($1,'usage.json',$1,$2,$3)`, role, sha, len(raw)); err != nil {
			t.Fatal(err)
		}
		if _, err := owner.Exec(`INSERT INTO factory_v2.turn_commit(turn_id,manifest_sha256,manifest_json,committed_at) VALUES($1,'manifest',$2,$3)`, role, fmt.Sprintf(`{"artifacts":[{"name":"usage.json","sha256":%q,"size":%d}]}`, sha, len(raw)), now); err != nil {
			t.Fatal(err)
		}
		from := now.Add(-time.Hour)
		metric := role + "_tokens_mean"
		calls := 0
		for range 2 {
			if err := s.CollectUsage(ctx, metric, from, now, func(_ context.Context, key string) ([]byte, error) {
				if key != role {
					t.Error(key)
				}
				calls++
				return raw, nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		v, err := s.MeasureMetric(ctx, "HOME", metric, from, now)
		if err != nil || calls != 1 || v.Sample != 1 || v.Value == nil || *v.Value != 50 {
			t.Fatalf("usage %s %+v %v calls=%d", role, v, err, calls)
		}
	}
}

func TestMetricSamplesExcludeUnknownRounds(t *testing.T) {
	ctx := t.Context()
	s := Store{DB: pgtest.OpenAsRole(t, openTestDB(t), "factory_v2_artifacts")}
	now := time.Now().UTC().Truncate(time.Second)
	var batch outcome.MergeBatch
	for i := range 3 {
		m := outcome.Merge{NodeID: fmt.Sprint(i), Repo: "o/r", Branch: "main", PRNumber: i + 1, MergeSHA: fmt.Sprint(i), IsFactory: true, MergedAt: now}
		if i < 2 {
			m.ReviewRounds = &i
			m.CIFixRounds = &i
		}
		batch.Merges = append(batch.Merges, m)
	}
	if err := s.SyncMerges(ctx, batch); err != nil {
		t.Fatal(err)
	}
	for metric, want := range map[string]float64{"first_pass_rate": 0.5, "reviews_per_pr_mean": 1.5, "ci_fix_rounds_mean": 0.5} {
		v, err := s.MeasureMetric(ctx, "HOME", metric, now.Add(-time.Hour), now)
		if err != nil || v.Sample != 2 || v.Value == nil || *v.Value != want {
			t.Fatalf("%s: %+v %v", metric, v, err)
		}
	}
}

func TestToJudgeDrainsOldestUnshownAcrossRuns(t *testing.T) {
	ctx := t.Context()
	s := Store{DB: pgtest.OpenAsRole(t, openTestDB(t), "factory_v2_artifacts")}
	now := time.Now().UTC().Truncate(time.Second)
	var batch outcome.MergeBatch
	for i := 1; i <= 7; i++ {
		at := now.Add(-time.Duration(10-i) * 24 * time.Hour)
		batch.Merges = append(batch.Merges, outcome.Merge{
			NodeID: fmt.Sprintf("n%d", i), Repo: "o/r", Branch: "main",
			PRNumber: i, MergeSHA: fmt.Sprintf("sha%d", i), IssueKey: fmt.Sprintf("HOME-%d", i),
			IsFactory: true, MergedAt: at,
		})
	}
	if err := s.SyncMerges(ctx, batch); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 7; i++ {
		nodeID := fmt.Sprintf("n%d", i)
		at := now.Add(-time.Duration(10-i) * 24 * time.Hour)
		if err := s.BoundScan(ctx, nodeID, outcome.ScanBound{Since: at, Until: at.Add(outcome.EscapeWindow)}); err != nil {
			t.Fatal(err)
		}
		if err := s.CommitScan(ctx, nodeID, outcome.ScanPage{
			Found: []outcome.EscapeFinding{{
				NodeID: nodeID, Behaviour: "b1", FixSHA: fmt.Sprintf("fix%d", i),
				FixedAt: at.Add(time.Hour), Subject: "fix: bug", Paths: []string{"a.go"}, Rule: outcome.EscapeRuleCandidate,
			}},
			Next: at.Add(outcome.EscapeWindow), Done: true, At: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Run 1 receives all 7 unshown candidates oldest-first; capping to PerRun=5 marks the 5 oldest shown.
	sum1, err := s.OutcomeSummary(ctx, now)
	if err != nil || len(sum1.ToJudge) != 7 {
		t.Fatalf("sum1 = (%d, %v), want 7 unshown", len(sum1.ToJudge), err)
	}
	var shownBatch []string
	sum1.ToJudge = sum1.ToJudge[:5]
	for i, d := range sum1.ToJudge {
		want := fmt.Sprintf("%d-b1", i+1)
		if d.Key != want {
			t.Fatalf("sum1.ToJudge[%d] = %q, want %q (oldest first)", i, d.Key, want)
		}
		shownBatch = append(shownBatch, d.Key)
	}
	evidence, err := json.Marshal(map[string]any{"outcome_auditor": sum1})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.RecordPassRun(ctx, outcome.PassRun{
		TurnID: "turn-1", PassName: "delivery-metrics", Bucket: "b1", Status: "staged",
		Evidence: evidence,
	}); err != nil || !ok {
		t.Fatalf("stage run: ok=%v err=%v", ok, err)
	}
	if ok, err := s.RecordPassRun(ctx, outcome.PassRun{
		TurnID: "turn-1", PassName: "delivery-metrics", Bucket: "b1", Status: "completed",
		ShownEscapeKeys: shownBatch,
	}); err != nil || !ok {
		t.Fatalf("complete run: ok=%v err=%v", ok, err)
	}
	// Run 2 (within the 24h judgment window) receives only the remaining 2 unshown candidates.
	sum2, err := s.OutcomeSummary(ctx, now.Add(time.Hour))
	if err != nil || len(sum2.ToJudge) != 2 || sum2.ToJudge[0].Key != "6-b1" || sum2.ToJudge[1].Key != "7-b1" {
		t.Fatalf("sum2.ToJudge = %+v, err=%v, want [6-b1 7-b1]", sum2.ToJudge, err)
	}
}
