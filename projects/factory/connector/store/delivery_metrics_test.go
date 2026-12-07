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

func TestDeliveryMetricsSlotOverlap(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	edge := now.Add(-7 * 24 * time.Hour)
	seedMetrics(t, st, now, []metricsItem{{project: "HOME", key: "HOME-1", state: "active"}, {project: "HOME", key: "HOME-2", state: "active"}})
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO delivery_attempt(run_id,seq,run_attempt,work_item_epoch,decision_id,kind,message_id,
 kagent_namespace,kagent_agent,state,writer_epoch,first_sent_at,finished_at)
 SELECT id,1,1,1,'first','initial','msg'||id,'ns','coder','completed',1,CASE WHEN id=100 THEN $3::timestamptz ELSE $1::timestamptz END,$2 FROM run WHERE id IN (100,101)`, edge.Add(-time.Hour), edge.Add(time.Hour), edge.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	// A continuation overlaps the first send on run 101. It uses the same slot.
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO delivery_attempt(run_id,seq,run_attempt,work_item_epoch,decision_id,kind,message_id,
 kagent_namespace,kagent_agent,state,writer_epoch,first_sent_at,finished_at)
 SELECT run_id,2,run_attempt,work_item_epoch,'second','continuation','msg-cont',kagent_namespace,kagent_agent,state,writer_epoch,$1,finished_at
 FROM delivery_attempt WHERE run_id=101 AND seq=1`, edge); err != nil {
		t.Fatal(err)
	}
	// Both claims precede their sends. Finishing retains each slot until release.
	for _, state := range []string{"finishing", "waiting"} {
		var occupied int
		if err := st.DB.QueryRowContext(ctx, `SELECT count(*) FROM factory_private.coder_slot_interval
 WHERE run_id IN (100,101) AND ended_at IS NULL`).Scan(&occupied); err != nil || occupied != 2 {
			t.Fatalf("occupied before transition to %s = %d, err = %v", state, occupied, err)
		}
		if _, err := st.DB.ExecContext(ctx, `UPDATE run SET state=$1 WHERE id IN (100,101)`, state); err != nil {
			t.Fatal(err)
		}
	}
	// Place the trigger-recorded intervals around the historical window boundary.
	if _, err := st.DB.ExecContext(ctx, `UPDATE factory_private.coder_slot_interval SET started_at=$1, ended_at=$2
 WHERE run_id IN (100,101) AND ended_at IS NOT NULL`, edge.Add(-2*time.Hour), edge.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO factory_private.coder_pool_history VALUES ($1,'{"coder":1}',2),($2,'{"coder":3}',3)`, edge, edge.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, `UPDATE schema_migrations SET applied_at=$1 WHERE version='HOME-1230_admission_history'`, edge); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.RecordClaim(ctx, store.ClaimedRun{ID: 102, AgentKey: "coder", IssueID: 102, IssueKey: "HOME-3", Attempt: 1}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetAdmissionHold(ctx, st.DB, 102, "Run held until the issue description has a countable Done when list from a trusted editor.", now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, `DELETE FROM run WHERE id=102`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, `UPDATE factory_private.admission_hold_interval SET started_at=$1, ended_at=$2 WHERE run_id=102 AND ended_at IS NOT NULL`, edge, edge.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := st.SetAdmissionHold(ctx, st.DB, 100, "Run held until the issue description has a countable Done when list from a trusted editor.", now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, `UPDATE run SET state='claimed' WHERE id=101`); err != nil {
		t.Fatal(err)
	}
	m, err := st.DeliveryMetrics(ctx, store.DeliveryMetricsQuery{Project: "HOME", Now: now, CoderPools: map[string]int{"coder": 3}})
	if err != nil {
		t.Fatal(err)
	}
	cur, prior := m.Windows[0], m.Windows[1]
	if m.Open.Runnable != 1 || m.Open.Running != 0 || m.Open.Held["countable Done when list"] != 1 {
		t.Fatalf("open = %+v", m.Open.CoderCounts)
	}
	if cur.Busy == nil || cur.Idle == nil || *cur.Busy != 2 || cur.OverCapacity == nil || *cur.OverCapacity != 2 || cur.Sent == nil || *cur.Sent != 1.5 || prior.Busy != nil || prior.OverCapacity != nil || cur.Held["countable Done when list"] != 1 || *cur.Idle != 453 || prior.Idle != nil || prior.Held != nil {
		t.Fatalf("windows = %+v", m.Windows)
	}
	start := edge.Add(-7 * 24 * time.Hour)
	if _, err := st.DB.ExecContext(ctx, `UPDATE schema_migrations SET applied_at=$1 WHERE version='HOME-1230_admission_history'`, start); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO factory_private.coder_pool_history VALUES ($1,'{"coder":2}',1)`, start); err != nil {
		t.Fatal(err)
	}
	m, err = st.DeliveryMetrics(ctx, store.DeliveryMetricsQuery{Project: "HOME", Now: now, CoderPools: map[string]int{"coder": 3}})
	if err != nil {
		t.Fatal(err)
	}
	prior = m.Windows[1]
	if prior.OverCapacity == nil || *prior.OverCapacity != 0 || prior.Busy == nil || *prior.Busy != 4 || prior.Sent == nil || *prior.Sent != 1 || prior.Idle == nil || *prior.Idle != 332 || prior.Held == nil || len(prior.Held) != 0 {
		t.Fatalf("prior window = %+v", prior)
	}
	// A rollback between two declarations invalidates even a partial week.
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO factory_private.coder_pool_history VALUES ($1,NULL,4)`, edge.Add(12*time.Hour)); err != nil {
		t.Fatal(err)
	}
	m, err = st.DeliveryMetrics(ctx, store.DeliveryMetricsQuery{Project: "HOME", Now: now, CoderPools: map[string]int{"coder": 3}})
	if err != nil {
		t.Fatal(err)
	}
	if w := m.Windows[0]; w.Busy != nil || w.Sent != nil || w.Idle != nil || w.Held != nil {
		t.Fatalf("uncovered window = %+v", w)
	}
}

func TestOpenWaitClasses(t *testing.T) {
	for _, tc := range []struct{ wait, state, setup string }{
		{"stopped", "stopped", ""},
		{"human_gate", "review", "UPDATE pull_request SET held_since=now()"},
		{"at_review_cap", "review", "UPDATE work_item SET review_rounds=6,rebase_rounds=6"},
		{"at_review_cap", "review", "UPDATE work_item SET review_rounds=4,idle_unused_rounds=2"},
		{"at_rebase_bound", "review", "UPDATE work_item SET rebase_rounds=6; UPDATE pull_request SET mergeable='CONFLICTING'"},
		{"awaiting_review", "review", "UPDATE work_item SET rebase_rounds=6; UPDATE pull_request SET mergeable='MERGEABLE'"},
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
		{"awaiting_review", "merging", "UPDATE pull_request SET review_wait='awaiting_review',merge_queue_state='queued'"},
		{"ci_failing", "merging", "UPDATE pull_request SET ci_failing=true,review_wait='review_failing',merge_queue_state='queued'"},
		{"review_failing", "merging", "UPDATE pull_request SET review_wait='review_failing',merge_queue_state='queued'"},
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
			if tc.wait == "awaiting_review" && (m.Open.AtCapCount != 0 || len(m.Open.AtCap) != 0) {
				t.Fatalf("review wait included in cap list: %+v", m.Open)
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

func TestApprovalStepInRate(t *testing.T) {
	st := open(t)
	now := time.Now().UTC()
	seedMetrics(t, st, now, []metricsItem{{project: "HOME", key: "HOME-1", state: "done", age: 48 * time.Hour, merged: time.Hour}})
	var pr store.PullRequest
	if err := st.DB.QueryRow("SELECT id,number,work_item_id FROM pull_request").Scan(&pr.ID, &pr.Number, &pr.WorkItemID); err != nil {
		t.Fatal(err)
	}
	for _, observation := range []struct{ head, state string }{{"abc", "Todo"}, {"ungated", "Backlog"}, {"ungated", "Done"}} {
		if _, err := st.ObserveHumanGate(context.Background(), "jomcgi-org/homelab", &pr, observation.head, observation.state, ""); err != nil {
			t.Fatal(err)
		}
	}
	_, err := st.DB.Exec(`UPDATE repo_binding SET owner='jomcgi-org',repo='homelab' WHERE name='home';
 INSERT INTO github_fact(repository,kind,object_key,source_version,fact,refresh,change_version)
 SELECT 847803371,'pull_request_review',jsonb_build_array(100,head,n),floor(extract(epoch from now()-interval '1 day')*1000000)::bigint,
 jsonb_build_object('state','APPROVED','reviewer',actor),false,n
 FROM (VALUES (1,'abc','jomcgi'),(2,'ungated','jomcgi'),(4,'ungated','jomcgi'),(3,'abc','bot')) v(n,head,actor)`)
	if err != nil {
		t.Fatal(err)
	}
	m, err := st.DeliveryMetrics(context.Background(), store.DeliveryMetricsQuery{Project: "HOME", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	rate := m.Windows[0].StepInsPerMergedItem
	if rate == nil || *rate != 1 || m.Windows[1].StepInsPerMergedItem != nil {
		t.Fatalf("unexpected step-in rates: %+v", m.Windows)
	}
	replacement := store.PullRequest{WorkItemID: pr.WorkItemID, Number: pr.Number + 1, NodeID: "PR_recut", HeadSHA: "replacement", State: "open"}
	if _, err := st.RecordPullRequest(context.Background(), st.DB, replacement); err != nil {
		t.Fatal(err)
	}
	var approvedPR int
	if err := st.DB.QueryRow("SELECT pr FROM factory_private.step_in WHERE kind='approval' AND issue_key='HOME-1'").Scan(&approvedPR); err != nil {
		t.Fatal(err)
	}
	if approvedPR != pr.Number {
		t.Fatalf("approval attributed to PR %d after re-cut, want %d", approvedPR, pr.Number)
	}
}

func TestDeliveryMetricsTruncatedWindow(t *testing.T) {
	st := open(t)
	now := time.Now().UTC()
	seedMetrics(t, st, now, nil)
	_, err := st.DB.Exec(`WITH items AS (
		INSERT INTO work_item(binding_name, issue_id, issue_key, branch, agent_key, kagent_namespace, kagent_agent, state)
		SELECT 'home', i, 'HOME-' || i, 'branch-' || i, 'coder', 'ns', 'coder', 'done'
		FROM generate_series(1, 2001) i RETURNING id, issue_id)
		INSERT INTO pull_request(work_item_id, number, node_id, head_sha, state, merged_at)
		SELECT id, issue_id, 'pr-' || issue_id, 'abc', 'merged',
		$1::timestamptz - CASE WHEN issue_id = 1 THEN interval '8 days' ELSE interval '1 day' END FROM items`, now)
	if err != nil {
		t.Fatal(err)
	}
	m, err := st.DeliveryMetrics(context.Background(), store.DeliveryMetricsQuery{Project: "HOME", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	current, prior := m.Windows[0], m.Windows[1]
	if current.Merged != 2000 || current.Truncated || prior.Merged != 0 || !prior.Truncated {
		t.Fatalf("current = %+v, prior = %+v", current, prior)
	}
	fix, err := st.MetricsWindowFor(context.Background(), "HOME", now.AddDate(0, 0, -14), now)
	if err != nil {
		t.Fatal(err)
	}
	if fix.Merged != 2000 || !fix.Truncated {
		t.Fatalf("fix window merged = %d, truncated = %t", fix.Merged, fix.Truncated)
	}
}
