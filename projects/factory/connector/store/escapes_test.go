package store_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

func TestEscapeState(t *testing.T) {
	shown := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		rule     string
		proposed bool
		shown    time.Time
		age      time.Duration
		want     string
	}{
		{store.RuleRevert, true, shown, 0, "rejected"},
		{store.RuleSameIssue, false, shown, 0, "rejected"},
		{store.RulePlannedFollowUp, false, shown, 48 * time.Hour, "rejected"},
		{store.RuleCandidate, true, shown, 0, "confirmed"},
		{store.RuleCandidate, false, shown, time.Hour, "candidate"},
		{store.RuleCandidate, false, shown, store.EscapeJudgeWindow, "unconfirmed"},
		// No snapshot listed it: the judgment window has not started.
		{store.RuleCandidate, false, time.Time{}, 30 * 24 * time.Hour, "candidate"},
	} {
		if got := store.EscapeState(tc.rule, tc.proposed, tc.shown, shown.Add(tc.age)); got != tc.want {
			t.Errorf("%s proposed=%t shown=%v age=%v: %s, want %s", tc.rule, tc.proposed, tc.shown, tc.age, got, tc.want)
		}
	}
}

func TestRecordEscapesKeepsOneRowPerBehaviour(t *testing.T) {
	st := open(t)
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	seedMetrics(t, st, now, []metricsItem{{project: "HOME", key: "HOME-1", state: "done", age: 3 * 24 * time.Hour, merged: 24 * time.Hour}})
	ctx := context.Background()
	late := store.Escape{Behaviour: "home-9", FixSHA: "b", FixedAt: now, Subject: "fix: late", Paths: []string{"a.go"}, Rule: store.RuleRevert}
	early := store.Escape{Behaviour: "home-9", FixSHA: "a", FixedAt: now.Add(-time.Hour), Subject: "fix: early", Paths: []string{"a.go"}, Rule: store.RuleCandidate}
	// The later fix arrives first; the earlier one replaces it, and a
	// replay of either changes nothing.
	for _, batch := range [][]store.Escape{{late}, {early}, {late, early}} {
		if err := store.RecordEscapes(ctx, st.DB, "PR_100", batch, now); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	var sha, rule string
	if err := st.DB.QueryRow(`SELECT count(*), min(fix_sha), min(rule) FROM escaped_defect`).Scan(&n, &sha, &rule); err != nil || n != 1 || sha != "a" || rule != store.RuleCandidate {
		t.Fatalf("rows %d, fix %s, rule %s, %v", n, sha, rule, err)
	}
}

func TestDeliveryMetricsEscapes(t *testing.T) {
	st := open(t)
	// Wednesday 2026-12-02. Weeks start 2026-11-02 to 2026-11-30.
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	seedMetrics(t, st, now, []metricsItem{
		// Week of 2026-11-02 (complete): HOME-1 and HOME-2.
		{project: "HOME", key: "HOME-1", state: "done", age: 30 * day, merged: 29 * day},
		{project: "HOME", key: "HOME-2", state: "done", age: 29 * day, merged: 28 * day},
		// Week of 2026-11-09 (complete): HOME-3, no escapes.
		{project: "HOME", key: "HOME-3", state: "done", age: 23 * day, merged: 22 * day},
		// Week of 2026-11-16: its window is still open.
		{project: "HOME", key: "HOME-4", state: "done", age: 14 * day, merged: 13 * day},
		// Week of 2026-11-30: scanned for one day only.
		{project: "HOME", key: "HOME-5", state: "done", age: 2 * day, merged: day},
	})
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := st.DB.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// Every merge but HOME-5's has a complete scan.
	exec(`INSERT INTO escape_scan(node_id, checked_until) SELECT node_id, merged_at + interval '14 days' FROM delivery_outcome WHERE number < 104`)
	exec(`INSERT INTO escape_scan(node_id, checked_until) SELECT node_id, merged_at + interval '1 day' FROM delivery_outcome WHERE number = 104`)
	rec := func(node, behaviour, rule string, found time.Time) {
		t.Helper()
		e := store.Escape{Behaviour: behaviour, FixSHA: behaviour + "-0123456789abcdef", FixedAt: found, Subject: "fix: " + behaviour, Paths: []string{"a.go", "b.go", "c.go", "d.go"}, Rule: rule}
		if err := store.RecordEscapes(ctx, st.DB, node, []store.Escape{e}, found); err != nil {
			t.Fatal(err)
		}
	}
	rec("PR_100", "home-20", store.RuleCandidate, now.Add(-20*day)) // confirmed below
	rec("PR_100", "home-21", store.RuleCandidate, now.Add(-20*day)) // unconfirmed
	rec("PR_101", "home-22", store.RuleRevert, now.Add(-20*day))    // rejected
	rec("PR_103", "home-23", store.RuleCandidate, now.Add(-time.Hour))
	// Found 10 days ago and never listed: it still waits for judgment.
	rec("PR_103", "home-24", store.RuleCandidate, now.Add(-10*day))
	// Found 12 days ago and listed an hour ago.
	rec("PR_103", "home-25", store.RuleCandidate, now.Add(-12*day))
	shown := func(at time.Time, keys ...string) {
		t.Helper()
		if err := store.MarkEscapesShown(ctx, st.DB, keys, at); err != nil {
			t.Fatal(err)
		}
	}
	shown(now.Add(-20*day), "100-home-20", "100-home-21")
	shown(now.Add(-time.Hour), "103-home-25")
	// A later listing keeps the first time.
	shown(now, "100-home-21")
	exec(`INSERT INTO planner_schedule(name, namespace, ceiling, min_interval, cooldown, per_run) VALUES ('delivery-metrics', 'homelab:metrics', 'delegate', '1 hour', '72 hours', 4)`)
	exec(`INSERT INTO planner_run(run_id, schedule, finished_at) VALUES ('r1', 'delivery-metrics', now())`)
	exec(`INSERT INTO planner_proposal(run_id, fingerprint, disposition, issue_key) VALUES ('r1', $1, 'delegate', 'HOME-99')`, store.EscapeFingerprint+"100-home-20")
	// A reserved but unfiled proposal confirms nothing.
	exec(`INSERT INTO planner_proposal(run_id, fingerprint, disposition) VALUES ('r1', $1, 'delegate')`, store.EscapeFingerprint+"103-home-23")
	// A seeded replay closes without a filed issue and stays out of the rate.
	exec(`INSERT INTO planner_proposal(run_id, fingerprint, disposition, replay_present, closed_at) VALUES ('r1', $1, 'delegate', true, now())`, store.EscapeFingerprint+"100-home-21")

	m, err := st.DeliveryMetrics(ctx, store.DeliveryMetricsQuery{Project: "HOME", Now: now, MaxReviewRounds: 6, MaxRebaseRounds: 6})
	if err != nil {
		t.Fatal(err)
	}
	w := map[string]store.EscapeWeek{}
	for _, week := range m.Escapes.Weeks {
		w[week.Week] = week
	}
	if len(m.Escapes.Weeks) != 5 || m.Escapes.Weeks[0].Week != "2026-11-02" || m.Escapes.Weeks[4].Week != "2026-11-30" {
		t.Fatalf("weeks = %+v", m.Escapes.Weeks)
	}
	first := w["2026-11-02"]
	if !first.Complete || first.Merged != 2 || first.EscapedDefects == nil || *first.EscapedDefects != (store.EscapeCounts{Confirmed: 1, Unconfirmed: 1, Rejected: 1}) || *first.EscapeRate != 0.5 {
		t.Errorf("first week = %+v %+v", first, first.EscapedDefects)
	}
	// A complete week with no escapes reports a real zero.
	if second := w["2026-11-09"]; !second.Complete || *second.EscapeRate != 0 || second.EscapedDefects.Confirmed != 0 {
		t.Errorf("second week = %+v", second)
	}
	// An open window and an incomplete scan report null, never zero.
	for _, name := range []string{"2026-11-16", "2026-11-23", "2026-11-30"} {
		if got := w[name]; got.Complete || got.EscapeRate != nil || got.EscapedDefects != nil {
			t.Errorf("week %s = %+v", name, got)
		}
	}
	if got := w["2026-11-16"]; got.FoundSoFar != 3 || got.Pending != 3 {
		t.Errorf("open week = %+v", got)
	}
	// The planner judges unlisted candidates first, then listed candidates,
	// then unconfirmed defects; each group oldest found first.
	j := m.Escapes.ToJudge
	var keys []string
	for _, r := range j {
		keys = append(keys, r.Key+"/"+r.State)
	}
	if want := []string{"103-home-24/candidate", "103-home-23/candidate", "103-home-25/candidate", "100-home-21/unconfirmed"}; !slices.Equal(keys, want) ||
		j[0].Issue != "HOME-4" || len(j[0].Paths) != 3 || len(j[0].Fix) != 12 {
		t.Errorf("to judge = %v, want %v: %+v", keys, want, j)
	}
	raw, err := m.Encode(store.MaxDeliveryMetricsBytes)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"escape_rate":null`) || strings.Contains(string(raw), "fix_forwards") {
		t.Fatalf("snapshot = %s", raw)
	}
	var back map[string]any
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	// The run marks the keys of the encoded list as shown.
	if got, err := store.EscapeKeysToJudge(raw); err != nil || !slices.Equal(got, []string{"103-home-24", "103-home-23", "103-home-25", "100-home-21"}) {
		t.Fatalf("keys to judge = %v, %v", got, err)
	}
	// Encode shrinks the judge list too, and leaves the snapshot unchanged.
	small, err := m.Encode(len(raw) - 50)
	if err != nil || len(small) > len(raw)-50 || len(m.Escapes.ToJudge) != 4 {
		t.Fatalf("bounded encode: %d bytes, %v", len(small), err)
	}
	if got, err := store.EscapeKeysToJudge(small); err != nil || len(got) >= 4 {
		t.Fatalf("keys of the bounded snapshot = %v, %v", got, err)
	}
}
