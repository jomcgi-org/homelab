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

type metricsItem struct {
	project      string
	key          string
	state        string
	age, merged  time.Duration // before now; merged 0 means not merged
	reviews      int
	rebases      int
	tokens       bool // the coder run has measured totals
	reverted     bool
	reviewerRuns bool
}

func seedMetrics(t *testing.T, st *store.Store, now time.Time, items []metricsItem) {
	t.Helper()
	ctx := context.Background()
	for _, project := range []string{"HOME", "OTHER"} {
		b := store.Binding{Name: strings.ToLower(project), Owner: "org", Repo: strings.ToLower(project), BaseBranch: "main", ItsaplanProject: project, KagentNamespace: "ns", KagentAgent: "coder", BranchPrefix: "factory/"}
		if err := st.UpsertBinding(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	for i, it := range items {
		id := int64(100 + i)
		b := store.Binding{Name: strings.ToLower(it.project), Owner: "org", Repo: strings.ToLower(it.project), BaseBranch: "main", ItsaplanProject: it.project, KagentNamespace: "ns", KagentAgent: "coder", BranchPrefix: "factory/"}
		if _, _, err := st.RecordClaim(ctx, store.ClaimedRun{ID: id, AgentKey: "coder", IssueID: id, IssueKey: it.key, Attempt: 1}); err != nil {
			t.Fatal(err)
		}
		w, _, err := st.ResolveWorkItem(ctx, id, store.NewWorkItem{Binding: b, IssueID: id, IssueKey: it.key, AgentKey: "coder"})
		if err != nil {
			t.Fatal(err)
		}
		pr, err := st.RecordPullRequest(ctx, st.DB, store.PullRequest{WorkItemID: w.ID, Number: int(id), NodeID: fmt.Sprintf("PR_%d", id), URL: "https://example.test/pr", HeadSHA: "abc", State: "open"})
		if err != nil {
			t.Fatal(err)
		}
		exec := func(q string, args ...any) {
			t.Helper()
			if _, err := st.DB.ExecContext(ctx, q, args...); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		exec(`UPDATE work_item SET created_at=$2, review_rounds=$3, rebase_rounds=$4, state=$5 WHERE id=$1`,
			w.ID, now.Add(-it.age), it.reviews, it.rebases, it.state)
		if it.tokens {
			exec(`UPDATE run SET input_tokens=1000, cached_input_tokens=800, output_tokens=100 WHERE id=$1`, id)
		}
		if it.reviewerRuns {
			exec(`INSERT INTO run(id, agent_key, work_item_id, issue_id, issue_key, trigger, prompt, system_prompt, attempt, state, origin, input_tokens, cached_input_tokens, output_tokens)
 VALUES ($1, 'reviewer', $2, $3, $4, 'review', '', '', 1, 'closed', 'reviewer', 500, 0, 50)`, id+1000, w.ID, id, it.key)
		}
		if it.merged > 0 {
			at := now.Add(-it.merged)
			exec(`UPDATE pull_request SET state='merged', merged_at=$2, merge_commit_sha='m' WHERE id=$1`, pr.ID, at)
			if it.reverted {
				exec(`UPDATE delivery_outcome SET reverted_at=$2 WHERE node_id=$1`, pr.NodeID, at.Add(time.Hour))
			}
		}
	}
}

func TestDeliveryMetricsSnapshot(t *testing.T) {
	st := open(t)
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	seedMetrics(t, st, now, []metricsItem{
		{project: "HOME", key: "HOME-1", state: "done", age: 3 * day, merged: day, tokens: true, reviewerRuns: true},
		{project: "HOME", key: "HOME-2", state: "done", age: 12 * day, merged: 2 * day, reviews: 2, rebases: 1, reverted: true},
		{project: "HOME", key: "HOME-3", state: "done", age: 10 * day, merged: 9 * day, reviews: 1},
		{project: "HOME", key: "HOME-4", state: "review", age: 5 * day, reviews: 6},
		{project: "HOME", key: "HOME-5", state: "active", age: day},
		{project: "OTHER", key: "OTHER-1", state: "done", age: 2 * day, merged: day, tokens: true},
	})
	m, err := st.DeliveryMetrics(context.Background(), store.DeliveryMetricsQuery{Project: "HOME", Now: now, MaxReviewRounds: 6, MaxRebaseRounds: 6})
	if err != nil {
		t.Fatal(err)
	}
	cur, prior := m.Windows[0], m.Windows[1]
	if cur.Name != "last_7d" || cur.Merged != 2 || prior.Merged != 1 {
		t.Fatalf("windows = %+v / %+v", cur, prior)
	}
	// 48 h and 240 h, interpolated as percentile_cont.
	if *cur.StartToMergeHours.P50 != 144 || *cur.StartToMergeHours.P90 != 220.8 {
		t.Errorf("start to merge = %v / %v", *cur.StartToMergeHours.P50, *cur.StartToMergeHours.P90)
	}
	if *cur.FirstPassRate != 0.5 || cur.ReviewsPerPR["1"] != 1 || cur.ReviewsPerPR["3"] != 1 || *cur.ReviewsPerPRMean != 2 {
		t.Errorf("reviews = %+v first pass %v", cur.ReviewsPerPR, *cur.FirstPassRate)
	}
	if cur.Reverted != 1 || *cur.ChangeFailureRate != 0.5 || prior.Reverted != 0 {
		t.Errorf("reverts = %d rate %v", cur.Reverted, *cur.ChangeFailureRate)
	}
	// HOME-2's coder run has no totals: it is unmeasured, never a zero.
	ct := cur.CoderTokens
	if ct.MeasuredItems != 1 || ct.UnmeasuredItems != 1 || *ct.InputMean != 1000 || *ct.CachedInputMean != 800 || *ct.OutputMean != 100 {
		t.Errorf("coder tokens = %+v", ct)
	}
	rt := cur.ReviewerTokens
	if rt.MeasuredItems != 1 || rt.NoRunItems != 1 || *rt.InputMean != 500 {
		t.Errorf("reviewer tokens = %+v", rt)
	}
	if pt := prior.CoderTokens; pt.MeasuredItems != 0 || pt.InputMean != nil {
		t.Errorf("prior coder tokens = %+v", pt)
	}
	if o := m.Outliers; len(o.ByReviews) != 1 || o.ByReviews[0].Issue != "HOME-2" || o.ByReviews[0].PR != 101 ||
		len(o.ByTokens) != 1 || o.ByTokens[0].Issue != "HOME-1" || *o.ByTokens[0].CoderTokens != 1100 ||
		len(o.ByHours) != 2 || o.ByHours[0].Issue != "HOME-2" {
		t.Errorf("outliers = %+v", o)
	}
	if o := m.Open; o.Count != 2 || o.AtCapCount != 1 || o.AtCap[0].Issue != "HOME-4" || o.Oldest[0].Issue != "HOME-4" || o.Oldest[0].Hours != 120 {
		t.Errorf("open = %+v", o)
	}
	if m.Unavailable["issue_to_merge_hours"] == "" {
		t.Error("issue to merge time is not marked unavailable")
	}
	raw, err := m.Encode(store.MaxDeliveryMetricsBytes)
	if err != nil || len(raw) > store.MaxDeliveryMetricsBytes || strings.Contains(string(raw), "OTHER-1") {
		t.Fatalf("encode: %d bytes, %v", len(raw), err)
	}
	var back map[string]any
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
}

func TestDeliveryMetricsEmptyAndBounded(t *testing.T) {
	st := open(t)
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	m, err := st.DeliveryMetrics(context.Background(), store.DeliveryMetricsQuery{Project: "HOME", Now: now, MaxReviewRounds: 6, MaxRebaseRounds: 6})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := m.Encode(store.MaxDeliveryMetricsBytes)
	if err != nil {
		t.Fatal(err)
	}
	// No merges: rates and quantiles are null, not zero.
	if !strings.Contains(string(raw), `"first_pass_rate":null`) || !strings.Contains(string(raw), `"p50":null`) {
		t.Fatalf("empty snapshot = %s", raw)
	}
	// Long item lists shrink until the snapshot fits.
	for i := 0; i < 10; i++ {
		row := store.ItemRow{Issue: strings.Repeat("H", 900), PR: i}
		m.Outliers.ByHours = append(m.Outliers.ByHours, row)
		m.Open.Oldest = append(m.Open.Oldest, row)
	}
	limit := len(raw) + 4000
	small, err := m.Encode(limit)
	if err != nil || len(small) > limit {
		t.Fatalf("bounded encode: %d bytes, %v", len(small), err)
	}
	if len(m.Outliers.ByHours) != 10 {
		t.Fatal("Encode changed the snapshot")
	}
	if _, err := m.Encode(100); err == nil {
		t.Fatal("aggregates over the limit encoded")
	}
}

func TestOpenWaitClasses(t *testing.T) {
	for _, tc := range []struct{ wait, state, setup string }{
		{"stopped", "stopped", ""},
		{"human_gate", "review", "UPDATE pull_request SET held_since=now()"},
		{"at_review_cap", "review", "UPDATE work_item SET review_rounds=6,rebase_rounds=6"},
		{"at_review_cap", "review", "UPDATE work_item SET review_rounds=4,idle_unused_rounds=2"},
		{"at_rebase_bound", "review", "UPDATE work_item SET rebase_rounds=6"},
		{"conflict", "review", "UPDATE pull_request SET mergeable='CONFLICTING'"},
		{"awaiting_review", "review", "UPDATE run SET state='closed',origin='connector',trigger='review',round_head_sha='abc'"},
		{"awaiting_review", "review", `UPDATE pull_request SET polled_wait='awaiting_review';
			UPDATE run SET state='closed',origin='connector',trigger='review',round_head_sha='abc';
			INSERT INTO review_verdict SELECT id,head_sha,number,'success','','',now() FROM pull_request`},
		{"idle_round", "review", "UPDATE pull_request SET polled_wait='idle_round'; UPDATE run SET state='closed',origin='connector',trigger='review',round_head_sha='abc'"},
		{"ci_failing", "review", "UPDATE pull_request SET ci_failing=true"},
		{"in_queue", "merging", `INSERT INTO review_event(pull_request_id,github_node_id,commit_sha,author,kind,disposition,source) SELECT id,'ev','abc','ci','status_failed','acted','ci' FROM pull_request`},
		{"review_failing", "review", `INSERT INTO review_verdict SELECT id,head_sha,number,'failure','','',now() FROM pull_request`},
		{"awaiting_review", "review", `UPDATE pull_request SET review_wait='awaiting_review';
            INSERT INTO review_verdict SELECT id,head_sha,number,'failure','','',now() FROM pull_request`},
		{"awaiting_ci", "review", `UPDATE pull_request SET review_wait='';
            INSERT INTO review_event(pull_request_id,github_node_id,commit_sha,author,kind,disposition,source) SELECT id,'ev',head_sha,'reviewer','changes_requested','acted','reviewer' FROM pull_request`},
		{"awaiting_review", "review", ""},
		{"awaiting_ci", "review", `INSERT INTO review_verdict SELECT id,head_sha,number,'success','','',now() FROM pull_request`},
		{"in_queue", "merging", ""},
		{"running", "active", "UPDATE run SET state='dispatched',origin='connector',trigger='rebase'; UPDATE pull_request SET mergeable='CONFLICTING'"},
		{"running", "active", "UPDATE run SET state='dispatched'; UPDATE pull_request SET ci_failing=true"},
		{"running", "active", "UPDATE run SET state='dispatched'; UPDATE pull_request SET review_wait='review_failing'"},
		{"no_pr", "active", "DELETE FROM pull_request"},
	} {
		t.Run(tc.wait, func(t *testing.T) {
			st := open(t)
			now := time.Now()
			seedMetrics(t, st, now, []metricsItem{{project: "HOME", key: "HOME-1", state: tc.state}})
			if tc.setup != "" {
				if _, err := st.DB.Exec(tc.setup); err != nil {
					t.Fatal(err)
				}
			}
			q := store.DeliveryMetricsQuery{Project: "HOME", Now: now, MaxReviewRounds: 6, MaxRebaseRounds: 6}
			m, err := st.DeliveryMetrics(context.Background(), q)
			if err != nil {
				t.Fatal(err)
			}
			counts, err := st.BindingWaitCounts(context.Background(), "home", q)
			if err != nil {
				t.Fatal(err)
			}
			for wait, count := range m.Open.ByWait {
				want := 0
				if wait == tc.wait {
					want = 1
				}
				gauge, ok := counts[wait]
				if !ok || gauge != want || count != want {
					t.Errorf("wait %s: planner=%d gauge=%d present=%t want=%d", wait, count, gauge, ok, want)
				}
			}
			if m.Open.Count != 1 || len(counts) != 13 || len(m.Open.ByWait) != 13 || m.Open.ByWait[tc.wait] != 1 || len(m.Open.Oldest) != 1 || m.Open.Oldest[0].Wait != tc.wait {
				t.Fatalf("open=%+v gauge=%v", m.Open, counts)
			}
		})
	}
}

func TestOpenWaitCountsBeyondOldestList(t *testing.T) {
	st := open(t)
	now := time.Now()
	var items []metricsItem
	for i := 0; i < 12; i++ {
		items = append(items, metricsItem{project: "HOME", key: fmt.Sprintf("HOME-%d", i+1), state: "review", age: time.Hour})
	}
	items = append(items, metricsItem{project: "HOME", key: "HOME-13", state: "stopped"})
	seedMetrics(t, st, now, items)
	q := store.DeliveryMetricsQuery{Project: "HOME", Now: now, MaxReviewRounds: 6, MaxRebaseRounds: 6}
	m, err := st.DeliveryMetrics(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	if m.Open.Count != 13 || len(m.Open.Oldest) != 10 || m.Open.ByWait["awaiting_review"] != 12 || m.Open.ByWait["stopped"] != 1 {
		t.Fatalf("bounded open backlog = %+v", m.Open)
	}
	for _, row := range m.Open.Oldest {
		if row.Wait != "awaiting_review" {
			t.Errorf("listed %s with wait %q", row.Issue, row.Wait)
		}
	}
}
