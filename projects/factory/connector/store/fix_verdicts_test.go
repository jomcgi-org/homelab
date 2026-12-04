package store_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/migrations"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

func recordFix(t *testing.T, st *store.Store, r store.FixRecord) {
	t.Helper()
	tx, err := st.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordFix(context.Background(), tx, r); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func fixRecord(key, fp, cause string, now time.Time) store.FixRecord {
	v := 2.5
	return store.FixRecord{
		Issue: key, IssueID: 1, Project: "HOME", Fingerprint: fp, Metric: "reviews_per_pr_mean", Cause: cause,
		Baseline: store.FixBaseline{Value: &v, Sample: 12, From: now.Add(-72 * time.Hour), To: now}, FiledAt: now,
	}
}

func TestFixBaselineUsesTheDeliveryMetricsWindow(t *testing.T) {
	st := open(t)
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	seedMetrics(t, st, now, []metricsItem{
		{project: "HOME", key: "HOME-1", state: "done", age: 3 * day, merged: day, reviews: 1, tokens: true},
		{project: "HOME", key: "HOME-2", state: "done", age: 4 * day, merged: 2 * day, reviews: 3},
		{project: "HOME", key: "HOME-3", state: "done", age: 9 * day, merged: 8 * day},
		{project: "OTHER", key: "OTHER-1", state: "done", age: 2 * day, merged: day, reviews: 5},
	})
	ctx := context.Background()
	b, err := st.MeasureFix(ctx, "HOME", "reviews_per_pr_mean", now.Add(-72*time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	// HOME-1 and HOME-2: (2 + 4) / 2 reviews per PR.
	if b.Sample != 2 || b.Value == nil || *b.Value != 3 {
		t.Fatalf("baseline %+v", b)
	}
	tokens, err := st.MeasureFix(ctx, "HOME", "coder_tokens_mean", now.Add(-72*time.Hour), now)
	if err != nil || tokens.Value == nil || *tokens.Value != 1100 {
		t.Fatalf("tokens %+v, %v", tokens, err)
	}
	empty, err := st.MeasureFix(ctx, "HOME", "reviews_per_pr_mean", now.Add(-30*day), now.Add(-20*day))
	if err != nil || empty.Value != nil || empty.Sample != 0 {
		t.Fatalf("an empty window is null, never zero: %+v, %v", empty, err)
	}
}

func TestFixAdmissionRules(t *testing.T) {
	st := open(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	recordFix(t, st, fixRecord("HOME-10", "homelab:metrics:a:b", "the prompt asks twice", now))
	recordFix(t, st, fixRecord("HOME-11", "homelab:metrics:c:d", "the cache is cold", now))
	// A retry after a lost response changes nothing.
	again := fixRecord("HOME-10", "homelab:metrics:other:fp", "other", now)
	recordFix(t, st, again)
	ctx := context.Background()
	// HOME-11 was rejected after its window.
	if _, err := st.DB.Exec(`UPDATE fix_verdict SET state='decided', merged_at=$1, merge_sha='m', rolled_out_at=$1,
 window_end=$2, verdict='rejected', reason='no_effect', decided_at=$2 WHERE issue_key='HOME-11'`, now, now.Add(72*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, err := store.FixAdmissions(ctx, st.DB, []string{"homelab:metrics:a:b", "homelab:metrics:c:d", "homelab:metrics:new:fp"})
	if err != nil {
		t.Fatal(err)
	}
	if got["homelab:metrics:a:b"].Admits("a new cause") {
		t.Fatal("a pending fingerprint is filed again")
	}
	if got["homelab:metrics:c:d"].Admits("  The cache is COLD ") {
		t.Fatal("a rejected fingerprint is filed again with its old cause")
	}
	if !got["homelab:metrics:c:d"].Admits("the cache key changes each run") {
		t.Fatal("a rejected fingerprint with a new cause is refused")
	}
	if !got["homelab:metrics:new:fp"].Admits("anything") {
		t.Fatal("a new fingerprint is refused")
	}
	rows, err := st.FixVerdicts(ctx, "HOME")
	if err != nil || len(rows) != 2 || rows[0].Issue != "HOME-10" || rows[0].State != "filed" ||
		rows[1].Verdict != "rejected" || rows[1].Reason != "no_effect" || rows[1].After != nil {
		t.Fatalf("snapshot rows %+v, %v", rows, err)
	}
	if rows[0].Fingerprint != "homelab:metrics:a:b" {
		t.Fatalf("a retry replaced the fix: %+v", rows[0])
	}
}

func TestFixVerdictConstraintsHoldTheModel(t *testing.T) {
	st := open(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	recordFix(t, st, fixRecord("HOME-20", "homelab:metrics:a:b", "c", now))
	merged := now.Add(time.Hour)
	if _, err := st.DB.Exec(`UPDATE fix_verdict SET state='merged', merged_at=$1, merge_sha='m', pr_number=7 WHERE issue_key='HOME-20'`, merged); err != nil {
		t.Fatal(err)
	}
	for name, q := range map[string]string{
		// VerdictNeedsRollout.
		"a verdict without a rollout": `UPDATE fix_verdict SET state='decided', verdict='accepted', reason='moved', decided_at=$2 WHERE issue_key='HOME-20'`,
		// WindowFromRollout: a rollout before the merge.
		"a window from before the merge": `UPDATE fix_verdict SET state='observing', rolled_out_at=$1 - interval '1 hour', window_end=$1 + interval '72 hours' WHERE issue_key='HOME-20'`,
		"a window shorter than 72 hours": `UPDATE fix_verdict SET state='observing', rolled_out_at=$1, window_end=$1 + interval '24 hours' WHERE issue_key='HOME-20'`,
	} {
		if _, err := st.DB.Exec(q, merged, now.Add(100*time.Hour)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	rollout := merged.Add(time.Hour)
	end := rollout.Add(72 * time.Hour)
	if _, err := st.DB.Exec(`UPDATE fix_verdict SET state='observing', rolled_out_at=$1, window_end=$2 WHERE issue_key='HOME-20'`, rollout, end); err != nil {
		t.Fatal(err)
	}
	// NoEarlyVerdict.
	if _, err := st.DB.Exec(`UPDATE fix_verdict SET state='decided', verdict='accepted', reason='moved', decided_at=$1 WHERE issue_key='HOME-20'`, end.Add(-time.Minute)); err == nil {
		t.Fatal("a verdict before the window end was accepted")
	}
	if _, err := st.DB.Exec(`UPDATE fix_verdict SET state='decided', verdict='accepted', reason='moved', after_value=2, after_sample=11, decided_at=$1 WHERE issue_key='HOME-20'`, end.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	// VerdictFinal: the trigger refuses a change and a delete.
	for name, q := range map[string]string{
		"a new verdict":   `UPDATE fix_verdict SET verdict='rejected' WHERE issue_key='HOME-20'`,
		"a new after":     `UPDATE fix_verdict SET after_value=9 WHERE issue_key='HOME-20'`,
		"a longer window": `UPDATE fix_verdict SET window_end=window_end + interval '1 day' WHERE issue_key='HOME-20'`,
		"a delete":        `DELETE FROM fix_verdict WHERE issue_key='HOME-20'`,
	} {
		if _, err := st.DB.Exec(q); err == nil || !strings.Contains(err.Error(), "is final") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The comment bookkeeping still updates.
	if _, err := st.DB.Exec(`UPDATE fix_verdict SET comment_started=true, commented_at=now() WHERE issue_key='HOME-20'`); err != nil {
		t.Fatal(err)
	}
}

func TestDeliveryMetricsListsFixVerdicts(t *testing.T) {
	st := open(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	seedMetrics(t, st, now, nil)
	recordFix(t, st, fixRecord("HOME-30", "homelab:metrics:a:b", "c", now))
	m, err := st.DeliveryMetrics(context.Background(), store.DeliveryMetricsQuery{Project: "HOME", Now: now, MaxReviewRounds: 6, MaxRebaseRounds: 6})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := m.Encode(store.MaxDeliveryMetricsBytes)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		FixVerdicts []map[string]any `json:"fix_verdicts"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.FixVerdicts) != 1 {
		t.Fatalf("fix_verdicts %s, %v", raw, err)
	}
	row := out.FixVerdicts[0]
	if row["issue"] != "HOME-30" || row["state"] != "filed" || row["before"] != 2.5 || row["after"] != nil {
		t.Fatalf("row %v", row)
	}
}

// TestFixVerdictBackfill reruns the HOME-1181 backfill over a seeded store,
// as on the live connector, where the fix's proposal and PRs exist.
func TestFixVerdictBackfill(t *testing.T) {
	st := open(t)
	filed := time.Date(2026, 12, 2, 19, 36, 21, 0, time.UTC)
	day := 24 * time.Hour
	seedMetrics(t, st, filed, []metricsItem{
		{project: "HOME", key: "HOME-1", state: "done", age: 2 * day, merged: day, reviews: 1},
		{project: "HOME", key: "HOME-2", state: "done", age: 3 * day, merged: 2 * day, reviews: 3},
		{project: "HOME", key: "HOME-3", state: "done", age: 5 * day, merged: 4 * day, reviews: 9},
	})
	ctx := context.Background()
	if _, err := st.DB.ExecContext(ctx, `
 INSERT INTO planner_schedule(name, namespace, ceiling, min_interval, cooldown, per_run) VALUES ('delivery-metrics', 'homelab:metrics', 'delegate', '1 hour', '72 hours', 5);
 INSERT INTO planner_run(run_id, schedule) VALUES ('r', 'delivery-metrics');
 INSERT INTO planner_proposal(run_id, fingerprint, disposition, issue_key, issue_id) VALUES ('r', 'homelab:metrics:buildbuddy:missing-test-case', 'delegate', 'HOME-1181', 1787)`); err != nil {
		t.Fatal(err)
	}
	// The backfill is the tail of the HOME-1522 migration; run it again
	// now that the proposal exists.
	body, err := migrations.Body("HOME-1522_fix_verdicts")
	if err != nil {
		t.Fatal(err)
	}
	i := strings.Index(body, "-- HOME-1522 backfill:")
	if i < 0 {
		t.Fatal("HOME-1522 migration has no backfill")
	}
	if _, err := st.DB.ExecContext(ctx, body[i:]); err != nil {
		t.Fatal(err)
	}
	var state, metric string
	var baseline float64
	var sample int
	var rollout, end time.Time
	if err := st.DB.QueryRow(`SELECT state, metric, baseline, baseline_sample, rolled_out_at, window_end FROM fix_verdict WHERE issue_key='HOME-1181'`).
		Scan(&state, &metric, &baseline, &sample, &rollout, &end); err != nil {
		t.Fatal(err)
	}
	want, err := st.MeasureFix(ctx, "HOME", "reviews_per_pr_mean", filed.Add(-72*time.Hour), filed)
	if err != nil || want.Value == nil {
		t.Fatal(want, err)
	}
	if state != "observing" || metric != "reviews_per_pr_mean" || baseline != *want.Value || baseline != 3 || sample != 2 ||
		!rollout.Equal(time.Date(2026, 12, 2, 20, 33, 0, 0, time.UTC)) || end.Sub(rollout) != 72*time.Hour {
		t.Fatalf("backfill %s %s %v over %d, %v to %v", state, metric, baseline, sample, rollout, end)
	}
}
