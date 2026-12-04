package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

// TestStalledDeliveries lists work items under their caps whose last round
// closed with no new commit, or whose run had every send refused, for over
// an hour, longest stalled first (HOME-386).
func TestStalledDeliveries(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	// Claim runs 100.. stay open; each PR head is "abc".
	seedMetrics(t, st, now, []metricsItem{
		{project: "HOME", key: "HOME-1", state: "review", age: day, reviews: 2},   // idle 3 h
		{project: "HOME", key: "HOME-2", state: "review", age: day, reviews: 2},   // new commit after the round
		{project: "HOME", key: "HOME-3", state: "review", age: day, reviews: 2},   // idle 30 min
		{project: "HOME", key: "HOME-4", state: "review", age: day, reviews: 6},   // idle at the cap
		{project: "HOME", key: "HOME-5", state: "review", age: day, reviews: 1},   // a later round is open
		{project: "HOME", key: "HOME-6", state: "active", age: day},               // refused 2 h
		{project: "HOME", key: "HOME-7", state: "active", age: day},               // refused, then accepted
		{project: "HOME", key: "HOME-8", state: "active", age: day},               // placement waits only
		{project: "HOME", key: "HOME-9", state: "active", age: day},               // refused 20 min
		{project: "OTHER", key: "OTHER-1", state: "review", age: day, reviews: 1}, // other project
	})
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := st.DB.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// Only review work items keep their claim run closed, so only the
	// round runs below are open where a case needs one.
	exec(`UPDATE run SET state='closed' WHERE id IN (100, 101, 102, 103, 104, 109)`)
	round := func(id, item int64, head, state string, closed time.Duration) {
		t.Helper()
		exec(`INSERT INTO run(id, agent_key, work_item_id, issue_id, issue_key, trigger, prompt, system_prompt, attempt, state, origin, round_head_sha, created_at, updated_at)
 SELECT $1, 'coder', w.id, w.issue_id, w.issue_key, 'review', '', '', 1, $3, 'connector', $4, $5, $5 FROM work_item w JOIN run c ON c.work_item_id = w.id WHERE c.id = $2`,
			id, item, state, head, now.Add(-closed))
	}
	round(200, 100, "abc", "closed", 3*time.Hour)
	round(201, 101, "old", "closed", 3*time.Hour)
	round(202, 102, "abc", "closed", 30*time.Minute)
	round(203, 103, "abc", "closed", 3*time.Hour)
	round(204, 104, "abc", "closed", 4*time.Hour)
	round(205, 104, "abc", "dispatched", 0)
	round(209, 109, "abc", "closed", 5*time.Hour)
	attempt := func(run int64, seq int, state string, possible bool, issues, waits int, first time.Duration) {
		t.Helper()
		exec(`INSERT INTO delivery_attempt(run_id, seq, run_attempt, work_item_epoch, decision_id, kind, message_id,
 kagent_namespace, kagent_agent, state, writer_epoch, execution_possible, issues, placement_waits, first_sent_at, sent_at)
 VALUES ($1, $2, 1, 1, 'd', 'continuation', $3, 'ns', 'coder', $4, 1, $5, $6, $7, $8, $8)`,
			run, seq, fmt.Sprintf("m-%d-%d", run, seq), state, possible, issues, waits, now.Add(-first))
	}
	// HOME-6: an accepted turn, then two attempts kagent refused for 2 h.
	attempt(105, 1, "completed", true, 1, 0, 5*time.Hour)
	attempt(105, 2, "failed", false, 4, 0, 2*time.Hour)
	attempt(105, 3, "sending", false, 2, 1, time.Hour+time.Minute)
	// HOME-7: refused, then a send that may have run.
	attempt(106, 1, "failed", false, 4, 0, 3*time.Hour)
	attempt(106, 2, "accepted", true, 1, 0, 2*time.Hour)
	// HOME-8: no worker for hours is capacity, not refusal.
	attempt(107, 1, "sending", false, 5, 5, 3*time.Hour)
	// HOME-9: refused for 20 minutes only.
	attempt(108, 1, "sending", false, 2, 0, 20*time.Minute)

	rows, total, err := st.StalledDeliveries(ctx, store.StalledDeliveryQuery{Project: "HOME", Now: now, MaxReviewRounds: 6, MaxRebaseRounds: 6, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	want := []store.StalledDelivery{
		{Issue: "HOME-1", PR: 100, Reason: store.StalledIdleRound, Since: now.Add(-3 * time.Hour), Hours: 3},
		{Issue: "HOME-6", PR: 105, Reason: store.StalledRefusedSends, Since: now.Add(-2 * time.Hour), Hours: 2, RefusedSends: 5},
	}
	if total != 2 || len(rows) != len(want) {
		t.Fatalf("stalled = %+v (total %d), want %+v", rows, total, want)
	}
	for i := range want {
		if rows[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, rows[i], want[i])
		}
	}
	// The bound keeps the longest stalled; the total counts every match.
	rows, total, err = st.StalledDeliveries(ctx, store.StalledDeliveryQuery{Project: "HOME", Now: now, MaxReviewRounds: 6, MaxRebaseRounds: 6, Limit: 1})
	if err != nil || total != 2 || len(rows) != 1 || rows[0].Issue != "HOME-1" {
		t.Fatalf("bounded = %+v (total %d): %v", rows, total, err)
	}
}
