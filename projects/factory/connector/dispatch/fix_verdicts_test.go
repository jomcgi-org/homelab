package dispatch_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/dispatch"
	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/planner"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

// fixGitHub adds the verdict step's reads to the delivery fake: each values
// revision's chart receipt, and which chart sources hold the fix merge.
type fixGitHub struct {
	*fakeGitHub
	mu      sync.Mutex
	pubs    map[string]*github.ChartPublication
	holds   map[string]bool // chart source -> holds the merge
	compare int
}

func (g *fixGitHub) ChartPublication(_ context.Context, _, ref, chart string) (*github.ChartPublication, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if chart != "projects/factory/chart" {
		return nil, fmt.Errorf("chart %s", chart)
	}
	return g.pubs[ref], nil
}

func (g *fixGitHub) CompareCommits(_ context.Context, _, base, head string) (*github.CommitComparison, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.compare++
	if base != "merge-sha" {
		return nil, fmt.Errorf("base %s", base)
	}
	if g.holds[head] {
		return &github.CommitComparison{Status: "ahead"}, nil
	}
	return &github.CommitComparison{Status: "behind"}, nil
}

type fakeReleases struct {
	mu  sync.Mutex
	rel dispatch.Release
}

func (f *fakeReleases) Release(context.Context) (*dispatch.Release, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.rel
	r.History = append([]dispatch.Deployment(nil), f.rel.History...)
	return &r, nil
}

type fixEnv struct {
	*env
	gh       *fixGitHub
	releases *fakeReleases
	binding  store.Binding
	merged   time.Time
	nextID   int64
}

func newFixEnv(t *testing.T) *fixEnv {
	v := newEnv(t)
	v.e.Release()
	v.cfg.Bindings[0].ItsaplanProject = "HOME"
	v.cfg.FixVerdicts = &dispatch.FixVerdicts{Policy: planner.DefaultFixPolicy, Chart: "projects/factory/chart", NotMerged: 14 * 24 * time.Hour}
	f := &fixEnv{
		env: v, binding: v.cfg.Bindings[0].Binding, nextID: 500,
		gh:       &fixGitHub{fakeGitHub: newFakeGitHub(), pubs: map[string]*github.ChartPublication{}, holds: map[string]bool{}},
		releases: &fakeReleases{},
	}
	f.binding.ItsaplanProject = "HOME"
	f.e = f.engine("fix-a")
	return f
}

func (f *fixEnv) engine(holder string) *dispatch.Engine {
	f.t.Helper()
	cfg := f.cfg
	cfg.Holder = holder
	e := dispatch.New(cfg, f.st, f.its, f.kg, f.kg, f.gh, f.m, f.log)
	e.Releases = f.releases
	deadline := time.Now().Add(5 * time.Second)
	for {
		ok, err := e.Acquire(f.ctx)
		if err != nil {
			f.t.Fatal(err)
		}
		if ok {
			break
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("%s did not acquire the writer lock", holder)
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.t.Cleanup(e.Release)
	return e
}

func (f *fixEnv) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.st.DB.ExecContext(f.ctx, q, args...); err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
}

// mergePR records a merged connector PR for key with the given review
// rounds, and returns its node ID.
func (f *fixEnv) mergePR(key string, at time.Time, reviews int, sha string) string {
	f.t.Helper()
	f.nextID++
	id := f.nextID
	if _, _, err := f.st.RecordClaim(f.ctx, store.ClaimedRun{ID: id, AgentKey: "coder", IssueID: id, IssueKey: key, Attempt: 1}); err != nil {
		f.t.Fatal(err)
	}
	w, _, err := f.st.ResolveWorkItem(f.ctx, id, store.NewWorkItem{Binding: f.binding, IssueID: id, IssueKey: key, AgentKey: "coder"})
	if err != nil {
		f.t.Fatal(err)
	}
	node := fmt.Sprintf("PR_fix_%d", id)
	pr, err := f.st.RecordPullRequest(f.ctx, f.st.DB, store.PullRequest{WorkItemID: w.ID, Number: int(id), NodeID: node, URL: "https://example.test/pr", HeadSHA: "h", State: "open"})
	if err != nil {
		f.t.Fatal(err)
	}
	f.exec(`UPDATE work_item SET state='done', review_rounds=$2, created_at=$3 WHERE id=$1`, w.ID, reviews, at.Add(-2*time.Hour))
	f.exec(`UPDATE pull_request SET state='merged', merged_at=$2, merge_commit_sha=$3 WHERE id=$1`, pr.ID, at, sha)
	return node
}

func (f *fixEnv) file(key, fp string, at time.Time) {
	f.t.Helper()
	v := 2.5
	tx, err := f.st.DB.Begin()
	if err != nil {
		f.t.Fatal(err)
	}
	if err := store.RecordFix(f.ctx, tx, store.FixRecord{
		Issue: key, IssueID: 7, Project: "HOME", Fingerprint: fp,
		Metric: "reviews_per_pr_mean", Cause: "the prompt asks twice",
		Baseline: store.FixBaseline{Value: &v, Sample: 12, From: at.Add(-72 * time.Hour), To: at}, FiledAt: at,
	}); err != nil {
		f.t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixEnv) state(key string) (state, verdict, reason string, rollout *time.Time) {
	f.t.Helper()
	if err := f.st.DB.QueryRow(`SELECT state, coalesce(verdict,''), coalesce(reason, dropped_reason, ''), rolled_out_at FROM fix_verdict WHERE issue_key=$1`, key).
		Scan(&state, &verdict, &reason, &rollout); err != nil {
		f.t.Fatal(err)
	}
	return
}

// step advances the clock past the per-fix check spacing and ticks.
func (f *fixEnv) step() {
	f.t.Helper()
	f.clk.Advance(11 * time.Minute)
	f.tick(f.e)
}

// rolledOut files HOME-7, merges its PR and deploys it: an older chart
// built before the merge first, then a chart built after it.
func (f *fixEnv) rolledOut() (node string, rollout time.Time) {
	f.t.Helper()
	filed := f.clk.Now()
	for i := range 12 {
		f.mergePR(fmt.Sprintf("HOME-baseline-%d", i), filed.Add(-time.Hour), 2, fmt.Sprintf("base%d", i))
	}
	f.file("HOME-7", "homelab:metrics:review:rounds", filed)
	f.merged = filed.Add(time.Hour)
	node = f.mergePR("HOME-7", f.merged, 0, "merge-sha")
	f.clk.Advance(2 * time.Hour)
	f.step()
	if s, _, _, _ := f.state("HOME-7"); s != "merged" {
		f.t.Fatalf("state %s after the merge", s)
	}
	f.gh.pubs["values-old"] = &github.ChartPublication{Version: "0.2.0", Source: "source-old"}
	f.gh.pubs["values-new"] = &github.ChartPublication{Version: "0.2.1", Source: "source-new"}
	f.gh.holds["source-new"] = true
	rollout = f.merged.Add(50 * time.Minute)
	f.releases.rel = dispatch.Release{Synced: false, Healthy: true, History: []dispatch.Deployment{
		{Chart: "0.1.0", Revision: "values-older", DeployedAt: filed.Add(-time.Hour)},
		// The values hold the merge, but the chart was built before it.
		{Chart: "0.2.0", Revision: "values-old", DeployedAt: f.merged.Add(20 * time.Minute)},
		{Chart: "0.2.1", Revision: "values-new", DeployedAt: rollout},
	}}
	f.step()
	if s, _, _, _ := f.state("HOME-7"); s != "merged" {
		f.t.Fatalf("rollout verified while the application is out of sync: %s", s)
	}
	f.releases.mu.Lock()
	f.releases.rel.Synced = true
	f.releases.mu.Unlock()
	f.step()
	s, _, _, got := f.state("HOME-7")
	if s != "observing" || got == nil || !got.Equal(rollout) {
		f.t.Fatalf("state %s, rollout %v, want %v (never the merge %v)", s, got, rollout, f.merged)
	}
	return node, rollout
}

// traffic merges n PRs with one review round each inside the window.
func (f *fixEnv) traffic(from time.Time, n int) {
	for i := range n {
		f.mergePR(fmt.Sprintf("HOME-%d", 900+i+int(f.nextID)), from.Add(time.Duration(i+1)*time.Hour), 0, fmt.Sprintf("t%d", i))
	}
}

func TestFixVerdictLifecycle(t *testing.T) {
	f := newFixEnv(t)
	node, rollout := f.rolledOut()
	end := rollout.Add(72 * time.Hour)
	f.traffic(rollout, 12)
	f.exec(`UPDATE delivery_outcome SET checked_until=$2 WHERE node_id=$1`, node, end)
	// The window ends, but not its settle hour.
	f.clk.Advance(end.Sub(f.clk.Now()))
	f.step()
	if s, _, _, _ := f.state("HOME-7"); s != "observing" {
		t.Fatalf("decided before the window settled: %s", s)
	}
	f.clk.Advance(time.Hour)
	f.step()
	s, verdict, reason, _ := f.state("HOME-7")
	if s != "decided" || verdict != "accepted" || reason != "moved" {
		t.Fatalf("verdict %s %s %s", s, verdict, reason)
	}
	var after float64
	var sample int
	if err := f.st.DB.QueryRow(`SELECT after_value, after_sample FROM fix_verdict WHERE issue_key='HOME-7'`).Scan(&after, &sample); err != nil || after != 1 || sample != 12 {
		t.Fatalf("after %v over %d PRs: %v", after, sample, err)
	}
	f.step()
	f.step()
	// A second writer after a restart posts nothing and writes nothing.
	f.e.Release()
	f.e = f.engine("fix-b")
	f.step()
	var comments []string
	for _, c := range f.its.Comments() {
		if c.issueID == 7 {
			comments = append(comments, c.body)
		}
	}
	if len(comments) != 1 || !strings.Contains(comments[0], "**accepted** (moved)") || !strings.Contains(comments[0], "3 before (12 merged PRs") || !strings.Contains(comments[0], "0.2.1@values-new") ||
		!strings.Contains(comments[0], "<!-- factory-fix-verdict:HOME-7 -->") {
		t.Fatalf("comments %q", comments)
	}
	if s2, v2, _, _ := f.state("HOME-7"); s2 != "decided" || v2 != "accepted" {
		t.Fatalf("verdict changed to %s %s", s2, v2)
	}
}

func TestFixVerdictRevertInWindowRejects(t *testing.T) {
	f := newFixEnv(t)
	node, rollout := f.rolledOut()
	end := rollout.Add(72 * time.Hour)
	f.traffic(rollout, 12)
	f.exec(`UPDATE delivery_outcome SET reverted_at=$2, checked_until=$2 WHERE node_id=$1`, node, rollout.Add(5*time.Hour))
	f.clk.Advance(end.Add(time.Hour).Sub(f.clk.Now()))
	f.step()
	if s, verdict, reason, _ := f.state("HOME-7"); s != "decided" || verdict != "rejected" || reason != "reverted" {
		t.Fatalf("verdict %s %s %s", s, verdict, reason)
	}
}

func TestFixVerdictSettlesWithFiledPeerMissingMergeSHA(t *testing.T) {
	f := newFixEnv(t)
	node, rollout := f.rolledOut()
	end := rollout.Add(72 * time.Hour)
	f.traffic(rollout, 12)
	f.exec(`UPDATE delivery_outcome SET checked_until=$2 WHERE node_id=$1`, node, end)
	f.file("HOME-8", "homelab:metrics:cache:cold", rollout.Add(time.Hour))
	peer := f.mergePR("HOME-8", rollout.Add(2*time.Hour), 0, "peer")
	f.exec(`UPDATE pull_request SET merge_commit_sha=NULL WHERE node_id=$1`, peer)
	f.exec(`UPDATE fix_verdict SET checked_at=$1 WHERE issue_key='HOME-8'`, end.Add(24*time.Hour))

	f.clk.Advance(end.Add(time.Hour).Sub(f.clk.Now()))
	f.step()
	if s, _, _, _ := f.state("HOME-8"); s != "filed" {
		t.Fatalf("peer without merge SHA is %s", s)
	}
	if s, _, _, _ := f.state("HOME-7"); s != "decided" {
		t.Fatalf("settled fix is %s", s)
	}
}

func TestFixVerdictWaitsForAPeerRolloutThenIsInconclusive(t *testing.T) {
	f := newFixEnv(t)
	node, rollout := f.rolledOut()
	end := rollout.Add(72 * time.Hour)
	f.traffic(rollout, 12)
	f.exec(`UPDATE delivery_outcome SET checked_until=$2 WHERE node_id=$1`, node, end)
	// Another fix to the same metric merged in the window. Its rollout is
	// not verified yet.
	f.file("HOME-8", "homelab:metrics:cache:cold", rollout.Add(time.Hour))
	peer := rollout.Add(2 * time.Hour)
	f.mergePR("HOME-8", peer, 0, "peer")
	f.exec(`UPDATE fix_verdict SET checked_at=$1 WHERE issue_key='HOME-8'`, f.clk.Now().Add(365*24*time.Hour))
	f.clk.Advance(end.Add(time.Hour).Sub(f.clk.Now()))
	f.step()
	if s, _, _, _ := f.state("HOME-7"); s != "observing" {
		t.Fatalf("decided while a peer's rollout was unverified: %s", s)
	}
	// The peer rolled out inside HOME-7's window.
	f.exec(`UPDATE fix_verdict SET state='observing', merged_at=$3, merge_sha='peer', pr_number=1, rolled_out_at=$1, window_end=$2 WHERE issue_key='HOME-8'`, peer.Add(time.Hour), peer.Add(73*time.Hour), peer)
	f.step()
	if s, verdict, reason, _ := f.state("HOME-7"); s != "decided" || verdict != "inconclusive" || reason != "superseded" {
		t.Fatalf("verdict %s %s %s", s, verdict, reason)
	}
}

func TestFixVerdictLowTrafficExtendsThenIsInconclusive(t *testing.T) {
	f := newFixEnv(t)
	node, rollout := f.rolledOut()
	f.traffic(rollout, 3)
	f.exec(`UPDATE delivery_outcome SET checked_until=$2 WHERE node_id=$1`, node, rollout.Add(400*time.Hour))
	var end time.Time
	for range 8 {
		f.clk.Advance(25 * time.Hour)
		f.step()
	}
	s, verdict, reason, _ := f.state("HOME-7")
	if err := f.st.DB.QueryRow(`SELECT window_end FROM fix_verdict WHERE issue_key='HOME-7'`).Scan(&end); err != nil {
		t.Fatal(err)
	}
	if s != "decided" || verdict != "inconclusive" || reason != "low_sample" || !end.Equal(rollout.Add(168*time.Hour)) {
		t.Fatalf("verdict %s %s %s, window end %v", s, verdict, reason, end)
	}
}

func TestFixVerdictDropsARevertBeforeRollout(t *testing.T) {
	f := newFixEnv(t)
	f.file("HOME-7", "homelab:metrics:review:rounds", f.clk.Now())
	node := f.mergePR("HOME-7", f.clk.Now().Add(time.Hour), 0, "merge-sha")
	f.clk.Advance(2 * time.Hour)
	f.step()
	f.exec(`UPDATE delivery_outcome SET reverted_at=merged_at + interval '10 minutes' WHERE node_id=$1`, node)
	f.step()
	if s, verdict, reason, _ := f.state("HOME-7"); s != "dropped" || verdict != "" || reason != "reverted_before_rollout" {
		t.Fatalf("state %s %s %s", s, verdict, reason)
	}
}

func TestParseArgoRelease(t *testing.T) {
	raw := []byte(`{"spec":{"sources":[{"chart":"factory","repoURL":"ghcr.io/x"},{"ref":"values","repoURL":"https://github.com/x"}]},
 "status":{"sync":{"status":"Synced"},"health":{"status":"Healthy"},"history":[
  {"id":693,"deployedAt":"2026-12-04T07:21:22Z","revisions":["0.351.3","5f2fd006"],
   "sources":[{"chart":"factory","repoURL":"ghcr.io/x"},{"ref":"values","repoURL":"https://github.com/x"}]},
  {"id":692,"deployedAt":"2026-12-04T07:08:46Z","revisions":["0.350.0","fd0f815e"]},
  {"id":691,"deployedAt":"2026-12-04T07:02:01Z","revisions":["0.349.21"]}]}}`)
	rel, err := dispatch.ParseArgoRelease(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !rel.Synced || !rel.Healthy || len(rel.History) != 2 {
		t.Fatalf("release %+v", rel)
	}
	if rel.History[0].Chart != "0.350.0" || rel.History[1].Revision != "5f2fd006" ||
		!rel.History[1].DeployedAt.Equal(time.Date(2026, 12, 4, 7, 21, 22, 0, time.UTC)) {
		t.Fatalf("history %+v", rel.History)
	}
}

func TestPlannerFilesAFixWithItsBaselineOnce(t *testing.T) {
	v := newEnv(t)
	v.e.Release()
	v.cfg.Bindings[0].ItsaplanProject = "HOME"
	v.cfg.PlannerSchedules = []planner.Schedule{{
		Name: "delivery-metrics", Namespace: "homelab:metrics", Ceiling: "backlog",
		MinInterval: time.Microsecond, Cooldown: time.Microsecond, PerRun: 2, FixVerdicts: true,
		Inputs:     []string{planner.InputDeliveryMetrics},
		IssueTitle: "Improve a factory delivery metric", Instructions: "Verify the cause.",
	}}
	v.e = v.engine("planner-fix")
	proposal := func(fp, metric, cause string) string {
		return fmt.Sprintf(`{"title":"t","body":"b","evidence":["https://example.org/1"],"priority":"low","fix":"agent","fingerprint":%q,"metric":%q,"cause":%q}`, fp, metric, cause)
	}
	run := func(id string, items ...string) {
		t.Helper()
		var admitted bool
		if err := v.st.DB.QueryRow("SELECT admit_planner_run('delivery-metrics',$1)", id).Scan(&admitted); err != nil || !admitted {
			t.Fatalf("admission %v, %v", admitted, err)
		}
		if _, err := v.st.DB.Exec(`UPDATE planner_run SET final_message=$2 WHERE run_id=$1`, id, "["+strings.Join(items, ",")+"]"); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			v.tick(v.e)
		}
	}
	run("r1", proposal("homelab:metrics:review:rounds", "reviews_per_pr_mean", "the prompt asks twice"),
		proposal("homelab:metrics:bad:metric", "lines_of_code", "c"))
	var key, metric, cause string
	var sample int
	if err := v.st.DB.QueryRow(`SELECT issue_key, metric, cause, baseline_sample FROM fix_verdict`).Scan(&key, &metric, &cause, &sample); err != nil {
		t.Fatal(err)
	}
	if key != "HOME-1001" || metric != "reviews_per_pr_mean" || cause != "the prompt asks twice" || sample != 0 {
		t.Fatalf("fix %s %s %q %d", key, metric, cause, sample)
	}
	if !strings.Contains(v.its.issues[1001].Description, `"Metric":"reviews_per_pr_mean"`) {
		t.Fatal("the evidence block has no metric")
	}
	// The issue is Done, so no open issue covers the fingerprint. The
	// verdict is pending, so it is not filed again, even with a new cause.
	v.its.mu.Lock()
	v.its.issues[1001].ColumnID = 3
	v.its.mu.Unlock()
	// The proposal closed and its cooldown passed.
	if _, err := v.st.DB.Exec(`UPDATE planner_proposal SET closed_at=now() - interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	v.clk.Advance(2 * time.Hour)
	run("r2", proposal("homelab:metrics:review:rounds", "reviews_per_pr_mean", "another cause"))
	var fixes, deduplicated int
	if err := v.st.DB.QueryRow(`SELECT (SELECT count(*) FROM fix_verdict), deduplicated FROM planner_run WHERE run_id='r2'`).Scan(&fixes, &deduplicated); err != nil {
		t.Fatal(err)
	}
	if fixes != 1 || deduplicated != 1 || v.its.activationCreates != 1 {
		t.Fatalf("fixes %d, deduplicated %d, creates %d", fixes, deduplicated, v.its.activationCreates)
	}
}
