package schedules_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
)

func TestEscapedDefectRulesAndMetrics(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	// Generated files excluded.
	for _, gen := range []string{"foo/render.sha256", "Chart.lock", "apko.lock.json", "pnpm-lock.yaml", "go.sum"} {
		if !schedules.IsGeneratedFile(gen) {
			t.Errorf("IsGeneratedFile(%q) = false, want true", gen)
		}
	}
	if schedules.IsGeneratedFile("projects/factory/v2/worker/main.go") {
		t.Fatal("Go source file must not be treated as generated")
	}

	// DeletedLines + BlamedTo.
	patch := "@@ -10,4 +10,4 @@\n unchanged\n-buggy1\n-buggy2\n+fixed1\n unchanged\n"
	lines := schedules.DeletedLines(patch)
	if len(lines) != 2 || lines[0] != 11 || lines[1] != 12 {
		t.Fatalf("DeletedLines = %v, want [11 12]", lines)
	}
	if !schedules.BlamedTo([]schedules.BlameRange{{Start: 10, End: 15, Commit: "merge-orig"}}, lines, "merge-orig") {
		t.Fatal("expected BlamedTo true")
	}
	if schedules.BlamedTo([]schedules.BlameRange{{Start: 1, End: 5, Commit: "merge-orig"}}, lines, "merge-orig") {
		t.Fatal("expected BlamedTo false for non-overlapping range")
	}

	// HOME-1520-2 deterministic classification rules.
	rev := schedules.ClassifyEscape("n1", "HOME-100", "feat: add x", "Revert \"feat: add x\"\n\nRefs HOME-200", "sha-rev", now, []string{"a.go"})
	if rev.Rule != schedules.EscapeRuleRevert {
		t.Fatalf("revert rule = %q, want revert", rev.Rule)
	}
	same := schedules.ClassifyEscape("n1", "HOME-100", "feat: add x", "fix: patch edge\n\nRefs HOME-100", "sha-same", now, []string{"a.go"})
	if same.Rule != schedules.EscapeRuleSameIssue {
		t.Fatalf("same issue rule = %q, want same_issue", same.Rule)
	}
	planned := schedules.ClassifyEscape("n1", "HOME-100", "feat: add x (follow-up HOME-101)", "fix: finish follow-up\n\nRefs HOME-101", "sha-plan", now, []string{"a.go"})
	if planned.Rule != schedules.EscapeRulePlannedFollowUp {
		t.Fatalf("planned follow-up rule = %q, want planned_follow_up", planned.Rule)
	}
	cand := schedules.ClassifyEscape("n1", "HOME-100", "feat: add x", "fix: null deref\n\nRefs HOME-250", "sha-cand", now, []string{"a.go"})
	if cand.Rule != schedules.EscapeRuleCandidate || cand.Behaviour != "home-250" {
		t.Fatalf("candidate = %+v, want rule=candidate behaviour=home-250", cand)
	}

	// HOME-1520-2 state derivation: confirmed only when replay proposal filed.
	if got := schedules.DeriveEscapeState(schedules.EscapeRuleRevert, true, now, now); got != schedules.EscapeStateRejected {
		t.Fatalf("revert state = %q, want rejected", got)
	}
	if got := schedules.DeriveEscapeState(schedules.EscapeRuleCandidate, false, time.Time{}, now); got != schedules.EscapeStateCandidate {
		t.Fatalf("unshown candidate state = %q, want candidate", got)
	}
	if got := schedules.DeriveEscapeState(schedules.EscapeRuleCandidate, false, now.Add(-25*time.Hour), now); got != schedules.EscapeStateUnconfirmed {
		t.Fatalf("expired candidate state = %q, want unconfirmed", got)
	}
	if got := schedules.DeriveEscapeState(schedules.EscapeRuleCandidate, true, now.Add(-25*time.Hour), now); got != schedules.EscapeStateConfirmed {
		t.Fatalf("proposed candidate state = %q, want confirmed", got)
	}

	// HOME-1520-3 weekly summary: nil until all merges complete, non-partial, zero pending.
	incomplete := schedules.ComputeWeeklyEscapeSummary("2026-12-07", []schedules.WeeklyMergeScanRecord{
		{ScanComplete: true, DefectStates: []string{schedules.EscapeStateConfirmed}},
		{ScanComplete: true, DefectStates: []string{schedules.EscapeStateCandidate}}, // pending judgment
	})
	if incomplete.Complete || incomplete.EscapedDefects != nil || incomplete.EscapeRate != nil {
		t.Fatalf("incomplete week must have nil counts/rate: %+v", incomplete)
	}
	partialWeek := schedules.ComputeWeeklyEscapeSummary("2026-12-07", []schedules.WeeklyMergeScanRecord{
		{ScanComplete: true, Partial: true},
	})
	if partialWeek.Complete || partialWeek.EscapeRate != nil {
		t.Fatalf("partial week must stay incomplete: %+v", partialWeek)
	}
	complete := schedules.ComputeWeeklyEscapeSummary("2026-11-30", []schedules.WeeklyMergeScanRecord{
		{ScanComplete: true, DefectStates: []string{schedules.EscapeStateConfirmed, schedules.EscapeStateRejected}},
		{ScanComplete: true, DefectStates: []string{schedules.EscapeStateUnconfirmed}},
	})
	if !complete.Complete || complete.EscapedDefects == nil || complete.EscapeRate == nil {
		t.Fatalf("complete week should report counts & rate: %+v", complete)
	}
	if complete.EscapedDefects.Confirmed != 1 || *complete.EscapeRate != 0.5 {
		t.Fatalf("unexpected complete week metrics: %+v rate=%v", complete.EscapedDefects, *complete.EscapeRate)
	}

	// HOME-1520-4 eval case validation.
	if err := schedules.ValidateEvalEscapeCases([]schedules.EvalEscapeCase{
		{ID: "c1", EscapeKey: "9001-home-250", Answer: "block on nil"},
		{ID: "c2", EscapeKey: "9001-home-250", Answer: "dup"},
	}); err == nil {
		t.Fatal("expected duplicate escape eval case error")
	}
	if err := schedules.ValidateEvalEscapeCases([]schedules.EvalEscapeCase{
		{ID: "c1", EscapeKey: "9001-home-250", Answer: "   "},
	}); err == nil {
		t.Fatal("expected missing answer escape eval case error")
	}
	if err := schedules.ValidateEvalEscapeCases([]schedules.EvalEscapeCase{
		{ID: "c1", EscapeKey: "9001-home-250", Answer: "block on nil"},
	}); err != nil {
		t.Fatalf("valid eval case rejected: %v", err)
	}
}

type fakeEscapeStore struct {
	due      []*schedules.DueEscapeScan
	recorded []schedules.EscapeFinding
	partials int
	failures int
	deferred []time.Time
}

func (f *fakeEscapeStore) NextDueScan(_ context.Context, _ time.Time) (*schedules.DueEscapeScan, error) {
	if len(f.due) == 0 {
		return nil, nil
	}
	next := f.due[0]
	f.due = f.due[1:]
	return next, nil
}

func (f *fakeEscapeStore) PersistScanBound(_ context.Context, _ string, _, _ time.Time) error {
	return nil
}

func (f *fakeEscapeStore) CommitEscapePage(_ context.Context, _ string, found []schedules.EscapeFinding, _ time.Time, _ string, _, partial bool, _ time.Time) error {
	f.recorded = append(f.recorded, found...)
	if partial {
		f.partials++
	}
	return nil
}

func (f *fakeEscapeStore) RecordScanFailure(_ context.Context, _ string, _ time.Time) error {
	f.failures++
	return nil
}

func (f *fakeEscapeStore) DeferScan(_ context.Context, _ string, retry time.Time) error {
	f.deferred = append(f.deferred, retry)
	return nil
}

func TestRateLimitsNeverConsumeScanFailures(t *testing.T) {
	now := time.Now()
	st := &fakeEscapeStore{}
	gh := &fakeEscapeGitHub{err: errors.Join(errors.New("blame"), schedules.ErrEscapeRateLimited)}
	scanner := schedules.EscapeDefectScanner{Store: st, GitHub: gh, Now: func() time.Time { return now }}
	for i := range schedules.MaxEscapeFailures {
		st.due = []*schedules.DueEscapeScan{{NodeID: "node", Failures: schedules.MaxEscapeFailures - 1}}
		res, err := scanner.Scan(t.Context())
		if err != nil || res != (schedules.EscapeScanResult{}) || st.failures != 0 || st.partials != 0 || len(st.deferred) != i+1 || !st.deferred[i].Equal(now.Add(time.Hour)) {
			t.Fatalf("attempt %d: %+v %v store %+v", i, res, err, st)
		}
		now = now.Add(time.Hour)
	}
}

type fakeEscapeGitHub struct {
	commits map[string]*schedules.EscapeCommitDetail
	history map[string][]schedules.EscapeCommitSummary
	blames  map[string][]schedules.BlameRange
	err     error
}

func (f *fakeEscapeGitHub) GetCommit(_ context.Context, _, sha string) (*schedules.EscapeCommitDetail, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.commits[sha], nil
}

func (f *fakeEscapeGitHub) ListPathCommits(_ context.Context, _, _, filePath string, _, _ time.Time) ([]schedules.EscapeCommitSummary, error) {
	return f.history[filePath], nil
}

func (f *fakeEscapeGitHub) GetBlame(_ context.Context, _, sha, filePath string) ([]schedules.BlameRange, error) {
	return f.blames[sha+"/"+filePath], nil
}

func TestEscapeDefectScannerRecordsBlamedCandidateAndHandlesMaxFailures(t *testing.T) {
	merged := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	fixAt := merged.Add(48 * time.Hour)
	now := merged.Add(72 * time.Hour)

	st := &fakeEscapeStore{
		due: []*schedules.DueEscapeScan{
			{
				NodeID:   "PR_1",
				Repo:     "jomcgi-org/homelab",
				Branch:   "main",
				MergeSHA: "orig-sha",
				IssueKey: "HOME-500",
				MergedAt: merged,
				Since:    merged,
				Until:    now.Add(-schedules.EscapeLag),
			},
		},
	}
	gh := &fakeEscapeGitHub{
		commits: map[string]*schedules.EscapeCommitDetail{
			"orig-sha": {
				SHA:     "orig-sha",
				Message: "feat: add parser",
				Files: []schedules.EscapeCommitFile{
					{Path: "pkg/parser.go"},
					{Path: "go.sum"}, // generated: excluded
				},
			},
			"fix-sha": {
				SHA:       "fix-sha",
				ParentSHA: "parent-sha",
				Message:   "fix: handle empty input\n\nRefs HOME-512",
				Files: []schedules.EscapeCommitFile{
					{Path: "pkg/parser.go", Patch: "@@ -4,2 +4,2 @@\n-old\n+new\n"},
				},
			},
		},
		history: map[string][]schedules.EscapeCommitSummary{
			"pkg/parser.go": {{SHA: "fix-sha", Message: "fix: handle empty input\n\nRefs HOME-512", At: fixAt}},
		},
		blames: map[string][]schedules.BlameRange{
			"parent-sha/pkg/parser.go": {{Start: 1, End: 10, Commit: "orig-sha"}},
		},
	}

	scanner := &schedules.EscapeDefectScanner{Store: st, GitHub: gh, Now: func() time.Time { return now }}
	res, err := scanner.Scan(context.Background())
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if res.PagesScanned != 1 || res.FindingsRecorded != 1 || len(st.recorded) != 1 || st.recorded[0].Behaviour != "home-512" || st.recorded[0].Rule != schedules.EscapeRuleCandidate {
		t.Fatalf("unexpected scan result: res=%+v recorded=%+v", res, st.recorded)
	}

	// After 6th failure (Failures == MaxEscapeFailures-1), scan marks partial and skips to bound.
	st2 := &fakeEscapeStore{
		due: []*schedules.DueEscapeScan{{
			NodeID: "PR_2", Repo: "jomcgi-org/homelab", Branch: "main", MergeSHA: "bad-sha",
			MergedAt: merged, Since: merged, Until: now, Failures: schedules.MaxEscapeFailures - 1,
		}},
	}
	gh2 := &fakeEscapeGitHub{err: errors.New("github 502")}
	res2, err := (&schedules.EscapeDefectScanner{Store: st2, GitHub: gh2, Now: func() time.Time { return now }}).Scan(context.Background())
	if err != nil || res2.PartialScans != 1 || st2.partials != 1 {
		t.Fatalf("max failures fallback: res=%+v err=%v partials=%d", res2, err, st2.partials)
	}
}
