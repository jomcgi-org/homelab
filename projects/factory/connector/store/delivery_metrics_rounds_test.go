package store_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

func sha(c byte) string { return strings.Repeat(string(c), 40) }

// TestDeliveryMetricsRoundCauses reads the review and CI round causes of
// merged PRs (HOME-1519). An unknown class and an unrecorded head stay out
// of every rate, a flake needs a pass on the identical tree, and a re-review
// of one head keeps the head's first record.
func TestDeliveryMetricsRoundCauses(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	seedMetrics(t, st, now, []metricsItem{
		{project: "HOME", key: "HOME-1", state: "done", age: 3 * day, merged: day, reviews: 4},
		{project: "HOME", key: "HOME-2", state: "done", age: 12 * day, merged: 9 * day, reviews: 1},
		{project: "OTHER", key: "OTHER-1", state: "done", age: 2 * day, merged: day, reviews: 1},
		{project: "HOME", key: "HOME-3", state: "done", age: 2 * day, merged: day},
	})
	prID := func(number int) int64 {
		var id int64
		if err := st.DB.QueryRowContext(ctx, `SELECT id FROM pull_request WHERE number = $1`, number).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	home1, home2, other := prID(100), prID(101), prID(102)
	if err := st.RecordCITargets(ctx, prID(103), sha('8'), []string{"//a:test"}); err != nil {
		t.Fatal(err)
	}
	t0 := now.Add(-2 * day)
	verdict := func(pr int64, head string, at time.Time, rounds string) {
		t.Helper()
		var raw json.RawMessage
		if rounds != "" {
			raw = json.RawMessage(rounds)
		}
		if err := st.RecordVerdict(ctx, store.ReviewVerdict{
			PullRequestID: pr, HeadSHA: head, Number: 1, Conclusion: "failure",
			Title: "t", Summary: "s", CompletedAt: at, Rounds: raw,
		}); err != nil {
			t.Fatal(err)
		}
	}
	ci := func(pr int64, head, tree, parent string, failed, passed bool, at time.Time) {
		t.Helper()
		if err := st.RecordCIHead(ctx, store.CIHead{PullRequestID: pr, HeadSHA: head, Tree: tree, Parent: parent, Failed: failed, Passed: passed, At: at}); err != nil {
			t.Fatal(err)
		}
	}
	rec := func(head string, later, rebase bool, blockers string, extra string) string {
		return fmt.Sprintf(`{"head":%q,"later":%t,"rebase":%t,"blockers":[%s]%s}`, head, later, rebase, blockers, extra)
	}
	b := func(id, class string) string { return fmt.Sprintf(`{"id":%q,"class":%q}`, id, class) }

	// HOME-1: five reviewed heads.
	verdict(home1, sha('1'), t0, rec(sha('1'), false, false, "", `,"first_head":"`+sha('1')+`"`))
	verdict(home1, sha('2'), t0.Add(time.Hour), rec(sha('2'), true, false, b("a:correctness", "persistent")+","+b("b:correctness", "late")+","+b("c:correctness", "new"), ""))
	// A re-review of the same head keeps the first record, and an empty
	// record never clears it.
	verdict(home1, sha('2'), t0.Add(90*time.Minute), rec(sha('2'), true, false, b("a:correctness", "unknown"), ""))
	verdict(home1, sha('2'), t0.Add(100*time.Minute), "")
	verdict(home1, sha('3'), t0.Add(2*time.Hour), rec(sha('3'), true, false, b("d:correctness", "unknown"), `,"withdrawn":["x"],"decided":["y"]`))
	verdict(home1, sha('4'), t0.Add(3*time.Hour), "")
	verdict(home1, sha('5'), t0.Add(4*time.Hour), rec(sha('5'), true, true, b("e:correctness", "rebase"), `,"withdrawn":["x"],"goal_flips":1`))
	// A record of another head is ignored.
	verdict(home1, sha('6'), t0.Add(5*time.Hour), rec(sha('7'), true, false, b("f:correctness", "late"), ""))

	// Head 1 fails; head 2 has the same tree and passes: a flake.
	ci(home1, sha('1'), "tree-1", "", true, false, t0.Add(time.Minute))
	if err := st.RecordCITargets(ctx, home1, sha('1'), []string{"//a:test"}); err != nil {
		t.Fatal(err)
	}
	ci(home1, sha('2'), "tree-1", sha('1'), false, true, t0.Add(61*time.Minute))
	// Head 3 fails; head 4 is a rebase, not its child: unknown.
	ci(home1, sha('3'), "tree-3", sha('2'), true, false, t0.Add(121*time.Minute))
	ci(home1, sha('4'), "tree-4", "", false, true, t0.Add(181*time.Minute))
	// Head 5 fails, then a rerun on the same head passes: a flake.
	ci(home1, sha('5'), "tree-5", "", true, false, t0.Add(241*time.Minute))
	ci(home1, sha('5'), "tree-5", "", true, false, t0.Add(242*time.Minute))
	ci(home1, sha('5'), "tree-5", "", false, true, t0.Add(243*time.Minute))
	ci(home1, sha('5'), "tree-5", "", false, true, t0.Add(244*time.Minute))
	if err := st.RecordCITargets(ctx, home1, sha('5'), []string{"//a:test", "//b:test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, `UPDATE run SET queue_ci_fix = true WHERE issue_key = 'HOME-1'`); err != nil {
		t.Fatal(err)
	}

	// HOME-2 (prior window): head 1 fails, its child head 2 changes code
	// and stays pending; its child passes.
	t2 := now.Add(-10 * day)
	verdict(home2, sha('a'), t2, rec(sha('a'), false, false, "", ""))
	ci(home2, sha('a'), "tree-a", "", true, false, t2.Add(time.Minute))
	verdict(home2, sha('b'), t2.Add(time.Hour), rec(sha('b'), true, false, "", ""))
	ci(home2, sha('b'), "tree-b", sha('a'), false, false, t2.Add(61*time.Minute))
	ci(home2, sha('c'), "tree-c", sha('b'), false, true, t2.Add(62*time.Minute))

	// OTHER is another project.
	verdict(other, sha('c'), t0, rec(sha('c'), false, false, "", ""))
	verdict(other, sha('d'), t0.Add(time.Hour), rec(sha('d'), true, false, b("z:correctness", "late"), ""))

	m, err := st.DeliveryMetrics(ctx, store.DeliveryMetricsQuery{Project: "HOME", Now: now, MaxReviewRounds: 6, MaxRebaseRounds: 6})
	if err != nil {
		t.Fatal(err)
	}
	cur, prior := m.Windows[0].RoundCauses, m.Windows[1].RoundCauses
	// Later heads 2, 3, 4, 5 and 6. Head 3 has an unknown class; heads 4
	// and 6 have no record of their own.
	if cur.LaterHeads != 5 || cur.RecordedHeads != 2 || cur.UnrecordedHeads != 2 {
		t.Errorf("heads = %d later, %d recorded, %d unrecorded", cur.LaterHeads, cur.RecordedHeads, cur.UnrecordedHeads)
	}
	want := map[string]int{"persistent": 1, "late": 1, "new": 1, "rebase": 1, "unknown": 1}
	for class, n := range want {
		if cur.Blockers[class] != n {
			t.Errorf("blockers[%s] = %d, want %d (%v)", class, cur.Blockers[class], n, cur.Blockers)
		}
	}
	if r := cur.PerLaterHead["late"]; r == nil || *r != 0.5 {
		t.Errorf("late per later head = %v", r)
	}
	if _, ok := cur.PerLaterHead["unknown"]; ok {
		t.Error("unknown has a rate")
	}
	if cur.Withdrawn != 1 || cur.DecisionCleared != 1 || cur.GoalFlips != 1 {
		t.Errorf("withdrawn %d, decided %d, flips %d", cur.Withdrawn, cur.DecisionCleared, cur.GoalFlips)
	}
	c := cur.CI
	if c.FailedHeads != 3 || c.Flakes != 2 || c.RealFixes != 0 || c.Unknown != 1 || c.MergeGroupFailures != 1 {
		t.Errorf("ci = %+v", c)
	}
	if len(c.FlakyTargets) != 2 || c.FlakyTargets[0] != (store.TargetCount{Target: "//a:test", Heads: 2}) || c.FlakyTargets[1].Target != "//b:test" {
		t.Errorf("flaky targets = %+v", c.FlakyTargets)
	}
	if c.RecordedPRs != 1 || c.UnrecordedPRs != 1 {
		t.Errorf("ci PRs = %d recorded, %d unrecorded", c.RecordedPRs, c.UnrecordedPRs)
	}
	if prior.CI.RealFixes != 1 || prior.CI.Flakes != 0 || prior.RecordedHeads != 1 || *prior.PerLaterHead["late"] != 0 {
		t.Errorf("prior = %+v", prior)
	}
	if o := m.Outliers.ByLate; len(o) != 1 || o[0].Issue != "HOME-1" || o[0].LateBlockers != 1 {
		t.Errorf("late outliers = %+v", o)
	}
	raw, err := m.Encode(store.MaxDeliveryMetricsBytes)
	if err != nil || strings.Contains(string(raw), "z:correctness") || !strings.Contains(string(raw), `"by_late_blockers"`) {
		t.Fatalf("encode: %s, %v", raw, err)
	}
}

// TestDeliveryMetricsRoundCausesWithoutHeads: no later head gives null
// rates, never zero.
func TestDeliveryMetricsRoundCausesWithoutHeads(t *testing.T) {
	st := open(t)
	m, err := st.DeliveryMetrics(context.Background(), store.DeliveryMetricsQuery{Project: "HOME", Now: time.Now(), MaxReviewRounds: 6, MaxRebaseRounds: 6})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(m.Windows[0].RoundCauses)
	if !strings.Contains(string(raw), `"late":null`) || !strings.Contains(string(raw), `"recorded_heads":0`) || !strings.Contains(string(raw), `"ci":null`) {
		t.Fatalf("empty round causes = %s", raw)
	}
}
