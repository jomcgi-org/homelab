package dispatch_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/dispatch"
	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/connector/planner"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

func TestDeletedLines(t *testing.T) {
	patch := "@@ -3,4 +3,3 @@ func f() {\n a\n-b\n-c\n+d\n e\n@@ -20 +19,2 @@\n-x\n+y\n+z\n\\ No newline at end of file"
	if got := dispatch.DeletedLines(patch); !slices.Equal(got, []int{4, 5, 20}) {
		t.Fatalf("deleted lines = %v", got)
	}
	// A pure addition changes no line, so no blame can attribute it.
	if got := dispatch.DeletedLines("@@ -0,0 +1,2 @@\n+a\n+b"); len(got) != 0 {
		t.Fatalf("addition = %v", got)
	}
}

func TestBlamedTo(t *testing.T) {
	ranges := []github.BlameRange{{Start: 1, End: 3, Commit: "other"}, {Start: 4, End: 6, Commit: "MERGE"}}
	if !dispatch.BlamedTo(ranges, []int{2, 5}, "merge") || dispatch.BlamedTo(ranges, []int{2, 7}, "merge") {
		t.Fatal("blame attribution")
	}
}

func TestClassifyEscape(t *testing.T) {
	at := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	orig := "feat(x): add y\n\nFollow-up: HOME-30 adds the alert.\n\nRefs HOME-10"
	for _, tc := range []struct {
		name, fix, behaviour, rule string
	}{
		{"defect", "fix(x): stop the crash\n\nRefs HOME-20, HOME-21", "home-20", store.RuleCandidate},
		{"revert", "revert(x): drop y\n\nRefs HOME-20", "home-20", store.RuleRevert},
		{"github revert", "Revert \"feat(x): add y\"", "abcdef012345", store.RuleRevert},
		{"same issue", "fix(x): finish y\n\nRefs HOME-10", "home-10", store.RuleSameIssue},
		{"planned follow-up", "fix(x): alert on y\n\nRefs HOME-30", "home-30", store.RulePlannedFollowUp},
		// HOME-3 is not HOME-30: keys match as whole words.
		{"prefix is not a key", "fix(x): z\n\nRefs HOME-3", "home-3", store.RuleCandidate},
		{"no refs", "fix: z", "abcdef012345", store.RuleCandidate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := dispatch.ClassifyEscape("HOME-10", orig, tc.fix, "abcdef0123456789", at, []string{"a.go"})
			if got.Behaviour != tc.behaviour || got.Rule != tc.rule || got.FixSHA != "abcdef0123456789" {
				t.Fatalf("escape = %+v", got)
			}
		})
	}
}

func TestGeneratedFile(t *testing.T) {
	for p, want := range map[string]bool{
		"projects/factory/chart/render.sha256":                      true,
		"projects/factory/chart/Chart.lock":                         true,
		"MODULE.bazel.lock":                                         true,
		"projects/x/apko.lock.json":                                 true,
		"projects/web/package-lock.json":                            true,
		"projects/web/pnpm-lock.yaml":                               true,
		"go.sum":                                                    true,
		"projects/factory/connector/specs/x/tla-manifest.lock.json": true,
		"projects/factory/connector/dispatch/escapes.go":            false,
		"projects/x/locker.go":                                      false,
		"projects/x/lock.yaml":                                      false,
	} {
		if got := dispatch.GeneratedFile(p); got != want {
			t.Errorf("GeneratedFile(%q) = %t, want %t", p, got, want)
		}
	}
}

// escapeGitHub adds the scan's reads to the delivery fake.
type escapeGitHub struct {
	*fakeGitHub
	commits  map[string]*github.CommitDetail
	history  map[string][]github.CommitSummary
	blame    map[string][]github.BlameRange
	blameErr error
	calls    int
	paths    []string
}

func (g *escapeGitHub) Commit(_ context.Context, _, sha string, before func() error) (*github.CommitDetail, error) {
	g.calls++
	if err := before(); err != nil {
		return nil, err
	}
	d, ok := g.commits[sha]
	if !ok {
		return nil, errors.New("no commit " + sha)
	}
	return d, nil
}

func (g *escapeGitHub) PathCommits(_ context.Context, _, _, path string, since, until time.Time, before func(int) error) ([]github.CommitSummary, error) {
	g.calls++
	g.paths = append(g.paths, path)
	if err := before(1); err != nil {
		return nil, err
	}
	var out []github.CommitSummary
	for _, c := range g.history[path] {
		if !c.At.Before(since) && !c.At.After(until) {
			out = append(out, c)
		}
	}
	return out, nil
}

func (g *escapeGitHub) Blame(_ context.Context, _, sha, path string, before func() error) ([]github.BlameRange, error) {
	g.calls++
	if err := before(); err != nil {
		return nil, err
	}
	if g.blameErr != nil {
		return nil, g.blameErr
	}
	return g.blame[sha+":"+path], nil
}

// mergedDelivery merges PR 1 as merge-sha and returns its node and merge time.
func mergedDelivery(t *testing.T) (*env, string, time.Time) {
	t.Helper()
	v := newDeliveryEnv(t)
	v.delivered()
	v.gh.merge(1, "merge-sha")
	v.poll()
	var node string
	var merged time.Time
	if err := v.st.DB.QueryRow(`SELECT node_id, merged_at FROM delivery_outcome WHERE number=1 AND NOT abandoned`).Scan(&node, &merged); err != nil {
		t.Fatal(err)
	}
	return v, node, merged
}

// escapeEngine replaces the env's engine with one that reads g.
func escapeEngine(t *testing.T, v *env, g *escapeGitHub) *dispatch.Engine {
	t.Helper()
	v.e.Release()
	e := dispatch.New(v.cfg, v.st, v.its, v.kg, v.kg, g, v.m, v.log)
	if ok, err := e.Acquire(v.ctx); err != nil || !ok {
		t.Fatalf("acquire: %v %v", ok, err)
	}
	t.Cleanup(e.Release)
	return e
}

type scanState struct {
	checked  time.Time
	sha      string
	bound    *time.Time
	failures int
	partial  bool
}

func readScan(t *testing.T, v *env, node string) scanState {
	t.Helper()
	var s scanState
	if err := v.st.DB.QueryRow(`SELECT checked_until, checked_sha, scan_until, failures, partial FROM escape_scan WHERE node_id=$1`, node).
		Scan(&s.checked, &s.sha, &s.bound, &s.failures, &s.partial); err != nil {
		t.Fatal(err)
	}
	return s
}

func escapeRows(t *testing.T, v *env, node string) []string {
	t.Helper()
	r, err := v.st.DB.Query(`SELECT behaviour || '/' || fix_sha || '/' || rule FROM escaped_defect WHERE node_id=$1 ORDER BY behaviour`, node)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var out []string
	for r.Next() {
		var s string
		if err := r.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func fix(sha, msg string, at time.Time) github.CommitSummary {
	return github.CommitSummary{SHA: sha, Message: msg, At: at}
}

const day = 24 * time.Hour

func TestEscapedDefectScan(t *testing.T) {
	v, node, merged := mergedDelivery(t)
	g := &escapeGitHub{
		fakeGitHub: v.gh,
		commits: map[string]*github.CommitDetail{
			"merge-sha": {SHA: "merge-sha", Message: "fix(test): stop the flake\n\nRefs HL-7", Files: []github.CommitChange{{Path: "a.go"}, {Path: "b.go"}}},
			"fix-1":     {SHA: "fix-1", Message: "fix(a): stop the crash\n\nRefs HL-9", Parent: "p1", Files: []github.CommitChange{{Path: "a.go", Patch: "@@ -3,1 +3,1 @@\n-bad\n+good"}}},
			"fix-2":     {SHA: "fix-2", Message: "fix(a): stop the crash again\n\nRefs HL-9", Parent: "p2", Files: []github.CommitChange{{Path: "a.go", Patch: "@@ -4,1 +4,1 @@\n-bad\n+good"}}},
			"fix-3":     {SHA: "fix-3", Message: "fix(b): touch other lines\n\nRefs HL-11", Parent: "p3", Files: []github.CommitChange{{Path: "b.go", Patch: "@@ -9,1 +9,1 @@\n-old\n+new"}}},
			"late":      {SHA: "late", Message: "fix(a): after the window\n\nRefs HL-12", Parent: "p4", Files: []github.CommitChange{{Path: "a.go", Patch: "@@ -3,1 +3,1 @@\n-bad\n+good"}}},
		},
		history: map[string][]github.CommitSummary{
			"a.go": {
				fix("fix-1", "fix(a): stop the crash\n\nRefs HL-9", merged.Add(2*day)),
				fix("chore-1", "chore(a): tidy", merged.Add(2*day)),
				fix("fix-2", "fix(a): stop the crash again\n\nRefs HL-9", merged.Add(3*day)),
				fix("late", "fix(a): after the window\n\nRefs HL-12", merged.Add(15*day)),
			},
			"b.go": {fix("fix-3", "fix(b): touch other lines\n\nRefs HL-11", merged.Add(2*day))},
		},
		blame: map[string][]github.BlameRange{
			"p1:a.go": {{Start: 1, End: 5, Commit: "merge-sha"}},
			"p2:a.go": {{Start: 1, End: 5, Commit: "merge-sha"}},
			"p3:b.go": {{Start: 1, End: 20, Commit: "older-sha"}},
			"p4:a.go": {{Start: 1, End: 5, Commit: "merge-sha"}},
		},
		blameErr: errors.New("blame unavailable"),
	}
	e := escapeEngine(t, v, g)
	rows := func() []string { return escapeRows(t, v, node) }
	checked := func() (time.Time, bool) {
		sc := readScan(t, v, node)
		return sc.checked, sc.partial
	}

	// Before the first day, no scan runs.
	v.clk.Advance(merged.Add(day).Sub(v.clk.Now()))
	if err := e.CheckEscapedDefects(v.ctx); err != nil || g.calls != 0 {
		t.Fatalf("early scan: %d calls, %v", g.calls, err)
	}
	// A failed read keeps the cursor and records nothing; the retry reads
	// the same persisted interval.
	v.clk.Advance(4 * day)
	if err := e.CheckEscapedDefects(v.ctx); err == nil {
		t.Fatal("blame error not returned")
	}
	if at, _ := checked(); !at.Equal(merged) || len(rows()) != 0 {
		t.Fatalf("after failure: checked %v rows %v", at, rows())
	}
	var bound time.Time
	if err := v.st.DB.QueryRow(`SELECT scan_until FROM escape_scan WHERE node_id=$1`, node).Scan(&bound); err != nil {
		t.Fatal(err)
	}
	g.blameErr = nil
	v.clk.Advance(2 * time.Hour)
	if err := e.CheckEscapedDefects(v.ctx); err != nil {
		t.Fatal(err)
	}
	at, partial := checked()
	if !at.Equal(bound) || partial {
		t.Fatalf("cursor %v, want the persisted bound %v; partial %v", at, bound, partial)
	}
	// Two fixes of one behaviour are one defect, and the earliest wins. A fix
	// whose lines blame to an older commit is no escape.
	if got := rows(); !slices.Equal(got, []string{"hl-9/fix-1/candidate"}) {
		t.Fatalf("rows = %v", got)
	}
	// A rescan of the same interval after a restart changes nothing.
	if _, err := v.st.DB.Exec(`UPDATE escape_scan SET checked_until=$2 WHERE node_id=$1`, node, merged); err != nil {
		t.Fatal(err)
	}
	v.clk.Advance(2 * day)
	if err := e.CheckEscapedDefects(v.ctx); err != nil {
		t.Fatal(err)
	}
	if got := rows(); !slices.Equal(got, []string{"hl-9/fix-1/candidate"}) {
		t.Fatalf("rows after rescan = %v", got)
	}
	// After the window, a final scan ends at merge + 14 days and excludes
	// the late fix. No scan runs after it.
	v.clk.Advance(merged.Add(16 * day).Sub(v.clk.Now()))
	for i := 0; i < 3; i++ {
		if err := e.CheckEscapedDefects(v.ctx); err != nil {
			t.Fatal(err)
		}
	}
	if at, _ := checked(); !at.Equal(merged.Add(store.EscapeWindow)) {
		t.Fatalf("final cursor %v", at)
	}
	if got := rows(); !slices.Equal(got, []string{"hl-9/fix-1/candidate"}) {
		t.Fatalf("rows after the window = %v", got)
	}
	calls := g.calls
	v.clk.Advance(3 * day)
	if err := e.CheckEscapedDefects(v.ctx); err != nil || g.calls != calls {
		t.Fatalf("scan after the window: %d calls, %v", g.calls-calls, err)
	}
}

// pagedGitHub has one merge file and n fixes on it, each of its own
// behaviour and each blaming to the merge. Fixes 18 to 20 share one
// committer time, so a page ends inside a tie.
func pagedGitHub(v *env, merged time.Time, n int) *escapeGitHub {
	g := &escapeGitHub{
		fakeGitHub: v.gh,
		commits: map[string]*github.CommitDetail{
			"merge-sha": {SHA: "merge-sha", Message: "feat(a): add a\n\nRefs HL-7", Files: []github.CommitChange{{Path: "a.go"}}},
		},
		history: map[string][]github.CommitSummary{},
		blame:   map[string][]github.BlameRange{},
	}
	for i := 0; i < n; i++ {
		sha := fmt.Sprintf("fix-%02d", i)
		msg := fmt.Sprintf("fix(a): defect %d\n\nRefs HL-%d", i, 100+i)
		at := merged.Add(time.Duration(i+1) * time.Hour)
		if i >= 18 && i <= 20 {
			at = merged.Add(19 * time.Hour)
		}
		parent := "p-" + sha
		g.commits[sha] = &github.CommitDetail{SHA: sha, Message: msg, Parent: parent, Files: []github.CommitChange{{Path: "a.go", Patch: "@@ -3,1 +3,1 @@\n-bad\n+good", Changes: 2}}}
		g.history["a.go"] = append(g.history["a.go"], fix(sha, msg, at))
		g.blame[parent+":a.go"] = []github.BlameRange{{Start: 1, End: 5, Commit: "merge-sha"}}
	}
	return g
}

// A merge with more fixes than one page is read in pages. The cursor ends
// at the page's last fix, inside a tie of committer times, the next page is
// due at once, and the merge is never partial.
func TestEscapedDefectScanPages(t *testing.T) {
	v, node, merged := mergedDelivery(t)
	n := dispatch.MaxEscapeFixes + 5
	g := pagedGitHub(v, merged, n)
	e := escapeEngine(t, v, g)
	v.clk.Advance(merged.Add(16 * day).Sub(v.clk.Now()))

	if err := e.CheckEscapedDefects(v.ctx); err != nil {
		t.Fatal(err)
	}
	first := readScan(t, v, node)
	last := g.history["a.go"][dispatch.MaxEscapeFixes-1]
	if !first.checked.Equal(last.At) || first.sha != last.SHA || first.bound == nil || first.partial {
		t.Fatalf("after page 1: %+v, want cursor (%v, %s) and a bound", first, last.At, last.SHA)
	}
	if got := len(escapeRows(t, v, node)); got != dispatch.MaxEscapeFixes {
		t.Fatalf("page 1 rows = %d", got)
	}
	// The next page is due without a clock step. One pass reads the rest
	// and stops when nothing is due.
	if err := e.EscapePass(v.ctx); err != nil {
		t.Fatal(err)
	}
	done := readScan(t, v, node)
	if !done.checked.Equal(merged.Add(store.EscapeWindow)) || done.sha != "" || done.bound != nil || done.partial {
		t.Fatalf("after the last page: %+v", done)
	}
	rows := escapeRows(t, v, node)
	if len(rows) != n {
		t.Fatalf("rows = %d, want %d: %v", len(rows), n, rows)
	}
	calls := g.calls
	if err := e.EscapePass(v.ctx); err != nil || g.calls != calls {
		t.Fatalf("pass after the window: %d calls, %v", g.calls-calls, err)
	}
}

// The loop stops a pass when the hour's read budget is spent and resumes
// in the next hour.
func TestEscapedDefectLoopBudget(t *testing.T) {
	v, node, merged := mergedDelivery(t)
	g := pagedGitHub(v, merged, 2*dispatch.MaxEscapeFixes+5)
	e := escapeEngine(t, v, g)
	v.clk.Advance(merged.Add(16 * day).Sub(v.clk.Now()))

	// One read left: the pass reads one page, then stops.
	e.SpendEscapeReads(dispatch.EscapeReadsPerHour - 1)
	if err := e.EscapePass(v.ctx); err != nil {
		t.Fatal(err)
	}
	if sc := readScan(t, v, node); sc.bound == nil || len(escapeRows(t, v, node)) != dispatch.MaxEscapeFixes {
		t.Fatalf("after the spent budget: %+v, %d rows", sc, len(escapeRows(t, v, node)))
	}
	calls := g.calls
	if err := e.EscapePass(v.ctx); err != nil || g.calls != calls {
		t.Fatalf("pass with no budget: %d calls, %v", g.calls-calls, err)
	}
	v.clk.Advance(time.Hour)
	if err := e.EscapePass(v.ctx); err != nil {
		t.Fatal(err)
	}
	if sc := readScan(t, v, node); sc.bound != nil || len(escapeRows(t, v, node)) != 2*dispatch.MaxEscapeFixes+5 {
		t.Fatalf("after the next hour: %+v, %d rows", sc, len(escapeRows(t, v, node)))
	}
}

// A read that keeps failing is retried, then the scan skips to the bound
// and marks the merge partial, so the week can never report a rate.
func TestEscapedDefectScanSkipsAfterFailures(t *testing.T) {
	v, node, merged := mergedDelivery(t)
	g := pagedGitHub(v, merged, 2)
	g.blameErr = errors.New("blame unavailable")
	e := escapeEngine(t, v, g)
	v.clk.Advance(merged.Add(16 * day).Sub(v.clk.Now()))
	for i := 1; i < dispatch.MaxEscapeFailures; i++ {
		if err := e.CheckEscapedDefects(v.ctx); err == nil {
			t.Fatalf("failure %d not returned", i)
		}
		if sc := readScan(t, v, node); sc.failures != i || sc.partial || !sc.checked.Equal(merged) {
			t.Fatalf("after failure %d: %+v", i, sc)
		}
		// The retry waits an hour.
		calls := g.calls
		if err := e.CheckEscapedDefects(v.ctx); err != nil || g.calls != calls {
			t.Fatalf("retry before the hour: %d calls, %v", g.calls-calls, err)
		}
		v.clk.Advance(time.Hour)
	}
	if err := e.CheckEscapedDefects(v.ctx); err != nil {
		t.Fatalf("last failure: %v", err)
	}
	sc := readScan(t, v, node)
	if !sc.partial || sc.bound != nil || sc.failures != 0 || !sc.checked.Equal(merged.Add(store.EscapeWindow)) {
		t.Fatalf("after the skip: %+v", sc)
	}
}

// A fix whose diff GitHub omits, or a fix over GitHub's file list, marks
// the merge partial.
func TestEscapedDefectScanPartialFix(t *testing.T) {
	v, node, merged := mergedDelivery(t)
	g := pagedGitHub(v, merged, 2)
	g.commits["fix-00"].Files[0].Patch = ""
	// fix-01 lands after the first scan's bound.
	g.history["a.go"][1].At = merged.Add(3 * day)
	e := escapeEngine(t, v, g)
	v.clk.Advance(merged.Add(day + 7*time.Hour).Sub(v.clk.Now()))
	if err := e.CheckEscapedDefects(v.ctx); err != nil {
		t.Fatal(err)
	}
	if sc := readScan(t, v, node); !sc.partial {
		t.Fatalf("omitted diff: %+v", sc)
	}
	if _, err := v.st.DB.Exec(`UPDATE escape_scan SET partial = false WHERE node_id=$1`, node); err != nil {
		t.Fatal(err)
	}
	g.commits["fix-01"].Truncated = true
	v.clk.Advance(merged.Add(16 * day).Sub(v.clk.Now()))
	if err := e.CheckEscapedDefects(v.ctx); err != nil {
		t.Fatal(err)
	}
	if sc := readScan(t, v, node); !sc.partial {
		t.Fatalf("truncated fix: %+v", sc)
	}
	// The truncated fix still records the lines it lists.
	if got := escapeRows(t, v, node); !slices.Equal(got, []string{"hl-101/fix-01/candidate"}) {
		t.Fatalf("rows = %v", got)
	}
}

func TestEscapedDefectScanRotatesAfterRefusal(t *testing.T) {
	v, first, merged := mergedDelivery(t)
	f := &fixEnv{env: v, binding: v.cfg.Bindings[0].Binding, nextID: 500}
	secondAt := merged.Add(time.Hour)
	second := f.mergePR("HL-501", secondAt, 0, "second-merge")
	g := pagedGitHub(v, merged, 2)
	g.commits["second-merge"] = &github.CommitDetail{SHA: "second-merge", Files: []github.CommitChange{{Path: "a.go"}}}
	g.blameErr = &github.RequestNotSentError{Cause: errors.New("rate limited")}
	e := escapeEngine(t, v, g)
	v.clk.Advance(merged.Add(16 * day).Sub(v.clk.Now()))
	if err := e.EscapePass(v.ctx); err != nil {
		t.Fatal(err)
	}
	before := readScan(t, v, first)
	// Both merges are due again when the refusal backoff expires.
	v.clk.Advance(time.Hour)
	if err := e.EscapePass(v.ctx); err != nil {
		t.Fatal(err)
	}
	after := readScan(t, v, first)
	if before.bound == nil || after.bound == nil || !after.bound.Equal(*before.bound) || !after.checked.Equal(merged) || after.sha != before.sha || after.failures != 0 {
		t.Fatalf("first scan before=%+v after=%+v", before, after)
	}
	if sc := readScan(t, v, second); sc.bound == nil || !sc.checked.Equal(secondAt) {
		t.Fatalf("second scan: %+v", sc)
	}
}

// A request that the client never sent, such as a rate-limit refusal, is no
// failed read: the scan keeps its bound and its failure count, and the next
// pass reads the same page.
func TestEscapedDefectScanRequestNotSent(t *testing.T) {
	v, node, merged := mergedDelivery(t)
	g := pagedGitHub(v, merged, 2)
	g.blameErr = &github.RequestNotSentError{Cause: errors.New("rate limited")}
	e := escapeEngine(t, v, g)
	v.clk.Advance(merged.Add(16 * day).Sub(v.clk.Now()))
	for i := 0; i < 2*dispatch.MaxEscapeFailures; i++ {
		if err := e.EscapePass(v.ctx); err != nil {
			t.Fatalf("pass %d: %v", i, err)
		}
		if sc := readScan(t, v, node); sc.failures != 0 || sc.partial || sc.bound == nil || !sc.checked.Equal(merged) {
			t.Fatalf("after unsent pass %d: %+v", i, sc)
		}
		v.clk.Advance(time.Hour)
	}
	g.blameErr = nil
	if err := e.EscapePass(v.ctx); err != nil {
		t.Fatal(err)
	}
	if sc := readScan(t, v, node); sc.partial || sc.bound != nil || !sc.checked.Equal(merged.Add(store.EscapeWindow)) {
		t.Fatalf("after the limit ends: %+v", sc)
	}
	if got := len(escapeRows(t, v, node)); got != 2 {
		t.Fatalf("rows = %d", got)
	}
}

// A generated file of the merge, such as a render hash or a lock file, is
// out of the scan: a later refresh of it blames to the merge but is no
// defect, and it does not count toward the merge's file bound.
func TestEscapedDefectScanSkipsGeneratedFiles(t *testing.T) {
	v, node, merged := mergedDelivery(t)
	g := pagedGitHub(v, merged, 1)
	files := []github.CommitChange{{Path: "a.go"}, {Path: "chart/render.sha256"}, {Path: "go.sum"}}
	for i := 0; i < dispatch.MaxEscapeFiles-1; i++ {
		files = append(files, github.CommitChange{Path: fmt.Sprintf("chart/r%02d/render.sha256", i)})
	}
	g.commits["merge-sha"].Files = files
	refresh := "fix(chart): refresh the render hash\n\nRefs HL-50"
	g.commits["refresh"] = &github.CommitDetail{
		SHA: "refresh", Message: refresh, Parent: "p-refresh",
		Files: []github.CommitChange{{Path: "chart/render.sha256", Patch: "@@ -1,1 +1,1 @@\n-old\n+new", Changes: 2}},
	}
	g.history["chart/render.sha256"] = []github.CommitSummary{fix("refresh", refresh, merged.Add(2*time.Hour))}
	g.blame["p-refresh:chart/render.sha256"] = []github.BlameRange{{Start: 1, End: 1, Commit: "merge-sha"}}
	e := escapeEngine(t, v, g)
	v.clk.Advance(merged.Add(16 * day).Sub(v.clk.Now()))
	if err := e.EscapePass(v.ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(g.paths, []string{"a.go"}) {
		t.Fatalf("paths read = %v", g.paths)
	}
	if got := escapeRows(t, v, node); !slices.Equal(got, []string{"hl-100/fix-00/candidate"}) {
		t.Fatalf("rows = %v", got)
	}
	if sc := readScan(t, v, node); sc.partial {
		t.Fatalf("generated files made the merge partial: %+v", sc)
	}
}

// A delivery-metrics planner snapshot that lists a candidate in to_judge
// starts its judgment window once the send succeeds. A candidate
// no snapshot listed never lapses.
func TestPlannerSnapshotMarksEscapesShown(t *testing.T) {
	v, node, merged := mergedDelivery(t)
	found := merged.Add(day)
	esc := store.Escape{Behaviour: "hl-9", FixSHA: "fix-1", FixedAt: found, Subject: "fix(a): stop the crash", Paths: []string{"a.go"}, Rule: store.RuleCandidate}
	if err := store.RecordEscapes(v.ctx, v.st.DB, node, []store.Escape{esc}, found); err != nil {
		t.Fatal(err)
	}
	v.e.Release()
	v.cfg.Bindings[0].ItsaplanProject = "HOME"
	v.cfg.Bindings[0].HumanGateAssignee = "joe"
	v.cfg.PlannerSchedules = []planner.Schedule{{
		Name: "metrics", Namespace: "homelab:metrics", Ceiling: "delegate",
		MinInterval: time.Hour, Cooldown: 24 * time.Hour, PerRun: 2,
		IssueTitle: "Metrics", Instructions: "Judge the escapes.", Prompt: "Read the snapshot.",
		Inputs: []string{planner.InputDeliveryMetrics},
	}}
	v.cfg.Planner = &dispatch.PlannerRuntime{
		AgentKey: "planner", Agent: kagent.AgentRef{Namespace: "factory-planner", Name: "planner"},
		RunTimeout: 30 * time.Minute,
	}
	v.e = v.engine("metrics")
	v.clk.Advance(found.Add(3 * day).Sub(v.clk.Now()))
	state := func() (*time.Time, string) {
		t.Helper()
		var shown *time.Time
		if err := v.st.DB.QueryRow(`SELECT shown_at FROM escaped_defect WHERE node_id=$1`, node).Scan(&shown); err != nil {
			t.Fatal(err)
		}
		var at time.Time
		if shown != nil {
			at = *shown
		}
		return shown, store.EscapeState(store.RuleCandidate, false, at, v.clk.Now())
	}
	// Three days after the scan found it, an unlisted candidate still waits.
	if shown, st := state(); shown != nil || st != "candidate" {
		t.Fatalf("before the snapshot: shown %v, state %s", shown, st)
	}
	v.kg.notAccepted = 1
	v.cron(900, planner.RunPromptPrefix+"metrics")
	v.tick(v.e)
	if shown, _ := state(); shown != nil {
		t.Fatalf("refused snapshot marked shown at %v", shown)
	}
	v.clk.Advance(time.Minute)
	listedAt := v.clk.Now()
	sends := len(v.kg.Sends())
	v.tick(v.e)
	if n := len(v.kg.Sends()) - sends; n != 1 {
		t.Fatalf("planner sends = %d", n)
	}
	shown, st := state()
	if shown == nil || !shown.Equal(listedAt) || st != "candidate" {
		t.Fatalf("after the snapshot: shown %v, want %v; state %s", shown, listedAt, st)
	}
	v.clk.Advance(store.EscapeJudgeWindow)
	if _, st := state(); st != "unconfirmed" {
		t.Fatalf("24 h after the listing: %s", st)
	}
}
