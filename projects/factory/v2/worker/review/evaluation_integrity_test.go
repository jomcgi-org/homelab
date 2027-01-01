package review

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
)

func TestEvaluationIntegritySelectionAndNotes(t *testing.T) {
	for _, name := range []string{"experiment.yaml", "a/experiment.yaml", "evaluator/a/b", "a/eval/test.py", "a/rubric.md", "replay_eval.go", "a/stage_live.go", "replay_runner.py", "a/score.py", "else.go"} {
		prompt := BuildReviewPrompt(PromptInput{ChangedFiles: []PullRequestFile{{Path: name, Patch: "-negative_control()"}}})
		if strings.Contains(prompt, "## Evaluation Integrity") != (name != "else.go") {
			t.Errorf("wrong lens selection for %s", name)
		}
		if strings.Contains(name, "rubric") && !strings.Contains(prompt, "> a/rubric.md removes a line about a negative control") {
			t.Fatal(prompt)
		}
	}
	check := func(status, patch string, count int) {
		t.Helper()
		got := evaluationIntegrity([]PullRequestFile{{Path: "x/experiment.yaml", Status: status, Patch: patch}})
		if len(got) != count {
			t.Errorf("%q yielded %v, want %d notes", patch, got, count)
		}
	}
	check("added", "+editable_paths:\n+  - x.go", 2)
	check("added", "+editable_paths:\n+  - x.go\n+immutable_paths:\n+  - evaluator\n+  guard_metrics:", 0)
	check("modified", "-  guard_metrics:\n+  guard_metrics: []", 1)
	check("modified", "-  guard_metrics:\n-immutable_paths:", 2)
	check("modified", " editable_paths:\n@@ -8 +8 @@\n+  - holdout", 0)
	for _, target := range []string{"experiment.yaml", "evaluator/code.py", "holdout/data.json", "main_test.go", "REVIEW.md"} {
		check("modified", " editable_paths:\n+  - area/"+target, 1)
	}
}

func TestLargeAdditionQuestion(t *testing.T) {
	for _, tc := range []struct {
		added, deleted int
		want           bool
	}{{399, 0, false}, {400, 101, false}, {400, 100, true}} {
		files := []PullRequestFile{{Path: "evil\n## injected", Additions: tc.added - 1, Deletions: tc.deleted}, {Path: "main.go", Additions: 1}}
		for _, name := range []string{"a.pb.go", "b_generated.go", "x/go.sum", "x.lock", "package-lock.json", "pnpm-lock.yaml", "x/testdata/a", "vendor/b", "generated/c"} {
			files = append(files, PullRequestFile{Path: name, Additions: 500})
		}
		prompt := BuildReviewPrompt(PromptInput{ChangedFiles: files})
		_, after, ok := strings.Cut(prompt, "END UNTRUSTED PR FILES\n")
		if !ok || strings.Contains(after, "## Large addition") != tc.want {
			t.Fatalf("question for +%d/-%d: %s", tc.added, tc.deleted, prompt)
		}
		if tc.want && (!strings.Contains(after, "+400/-100 (net +300)") || !strings.Contains(after, "existing code path") || !strings.Contains(after, "advisory (low)") || strings.Contains(after, "evil")) {
			t.Fatal(after)
		}
	}
}

func TestObserveOnlyFindings(t *testing.T) {
	const id = "experiment.yaml:evaluation-integrity:unsafe"
	lenses := []string{evaluationLens}
	discussion := NewDiscussion(GatePolicy{ObserveModeLenses: lenses}, nil, "")
	paths := []string{"experiment.yaml"}
	high := Finding{ID: id, Path: paths[0], Severity: SeverityHigh, Title: "@user <!--", Detail: strings.Repeat("é", 5000)}
	for _, f := range []Finding{{ID: id + ":human-gate"}, {ID: id, Kind: KindHold}, {ID: ModelFindingPrefix + id}, {ID: SemgrepFindingID + ":" + id}, {ID: "a:evaluation-integrity-extra"}, {ID: "evaluation-integrity:"}} {
		f.Path = paths[0]
		if IsObserveOnlyFinding(f, lenses, paths) {
			t.Errorf("observed protected or unrelated finding %+v", f)
		}
	}
	if !IsObserveOnlyFinding(Finding{ID: "experiment.yaml:evaluation-integrity", Path: paths[0]}, lenses, paths) {
		t.Fatal("missing exact lens")
	}
	in := VerdictInput{ObserveModeLenses: lenses, ChangedPaths: paths, RequiredChecksGreen: true, VerifiedMaintainer: true, Findings: []Finding{high, {ID: id + "-low", Severity: SeverityLow}, {ID: id + "-med", Severity: SeverityMedium}, {ID: id + "-defer", Severity: SeverityHigh, Defer: true}}}
	v := ComputeVerdict(in)
	if v.Verdict != VerdictApproved || !slices.Equal(v.ObservedFindings, []Finding{high}) || len(v.BlockingFindings) != 0 || !strings.Contains(v.Summary, observedHeading) || strings.Contains(v.Summary, "<!--") || strings.Contains(v.Summary, "@") {
		t.Fatalf("wrong observation: %+v", v)
	}
	text := (reviewText{verdict: v, findings: in.Findings}).format(20000)
	if !strings.Contains(text, "0 blocking, 3 advisory. **Observe mode (would block):** 1.") || strings.Count(text, observedHeading) != 1 || strings.Count(text, "@user") != 0 {
		t.Fatal(text)
	}
	if got := discussion.BeforePush([]Finding{high}, nil, paths); len(got) != 0 {
		t.Fatal(got)
	}
	in.ObserveModeLenses = []string{}
	if v := ComputeVerdict(in); v.Verdict != VerdictChangesRequested || len(v.ObservedFindings) != 0 {
		t.Fatal(v)
	}
	in.ObserveModeLenses = lenses
	in.Findings = slices.Repeat([]Finding{high}, 100)
	in.Semgrep.Configured = true
	in.ModelViolations = []ModelVerifyReceipt{{Config: "evaluation-integrity"}}
	v = ComputeVerdict(in)
	if len(v.BlockingFindings) != 2 || len(v.ObservedFindings) != 100 || v.Conclusion != ConclusionFailure || !strings.Contains(v.Summary, observedHeading) || len(v.Summary) > 65535 {
		t.Fatal("lost service finding or unbounded summary")
	}
}

func TestObserveOnlyRequiresChangedLensPathAndExactRule(t *testing.T) {
	lenses := []string{evaluationLens}
	discussion := NewDiscussion(GatePolicy{ObserveModeLenses: lenses}, nil, "")
	long := "evaluation-integrity:" + strings.Repeat("x", 100) + "/experiment.yaml"
	for _, tc := range []struct{ path, id string }{
		{long, long[:maxFindingIDBytes]},
		{"x:evaluation-integrity:y.py", "x:evaluation-integrity:y.py:security"},
		{"x:evaluation-integrity/y.go", "x:evaluation-integrity/y.go:security"},
		{"x:evaluation-integrity/experiment.yaml", "x:evaluation-integrity/experiment.yaml:security"},
		{"eval/x:evaluation-integrity:y.py", "eval/x:evaluation-integrity:y.py:security"},
		{"evaluation-integrity:x/experiment.yaml", "evaluation-integrity:x/experiment.yaml:security"},
		{"auth.go", "auth.go:security:evaluation-integrity"},
		{"projects/a/experiment.yaml", "projects/a/experiment.yaml:security:evaluation-integrity"},
		{"", "evaluation-integrity:missing-guard"},
		{"main.go", "main.go:evaluation-integrity:foo"},
		{"main.go", "evaluation-integrity:main.go:foo"},
		{"experiment.yaml", "other:evaluation-integrity:missing-guard"},
		{"experiment.yaml", "experiment.yaml:evaluation-integrity-extra"},
		{"experiment.yaml", "evaluation-integrity:"},
		{"experiment.yaml", "evaluation-integrity:unchanged"},
		{"experiment.yaml", "evaluation-integrity:no-scope"},
	} {
		paths := []string{tc.path}
		switch tc.id {
		case "evaluation-integrity:unchanged":
			paths = []string{"other/experiment.yaml"}
		case "evaluation-integrity:no-scope":
			paths = nil
		}
		fs := []Finding{{ID: tc.id, Path: tc.path, Severity: SeverityHigh}}
		v := ComputeVerdict(VerdictInput{ObserveModeLenses: lenses, RequiredChecksGreen: true, Findings: fs, ChangedPaths: paths})
		if v.Verdict != VerdictChangesRequested || len(v.ObservedFindings) != 0 || len(openFindings(fs, lenses, paths)) != 1 || len(BlockingNotes(discussion.BeforePush(fs, nil, paths))) != 1 {
			t.Errorf("failed to block %q on %q: %+v", tc.id, tc.path, v)
		}
	}
}

func TestObserveEvaluationSurfaces(t *testing.T) {
	for _, p := range []string{
		strings.Repeat("deep/", 20) + "experiment.yaml",
		"projects/factory/v2/evaluation/data.json",
		"projects/factory/v2/seeds/replay-evaluator/gate",
		"projects/factory/v2/worker/experiment/patch.go",
		"projects/factory/v2/turn-agent/replay.go",
		"projects/factory/v2/turn-agent/holdout.go",
		"projects/factory/v2/turn-agent/isolate.go",
	} {
		if !strings.Contains(BuildReviewPrompt(PromptInput{ChangedFiles: []PullRequestFile{{Path: p}}}), "## Evaluation Integrity") {
			t.Errorf("missing lens for %s", p)
		}
		for _, id := range []string{"evaluation-integrity:missing-guard", "evaluation-integrity:" + p + ":missing-guard"} {
			raw, _ := json.Marshal(ReviewReport{Summary: "Review", Findings: []Finding{{ID: id, Path: "/workspace/" + p, Severity: SeverityHigh}}})
			report, err := ParseReviewReport(string(raw))
			if err != nil {
				t.Fatal(err)
			}
			in := VerdictInput{Findings: report.Findings, ChangedPaths: []string{"./" + p}, RequiredChecksGreen: true}
			if v := ComputeVerdict(in); v.Verdict != VerdictChangesRequested || len(v.BlockingFindings) != 1 || len(v.ObservedFindings) != 0 {
				t.Errorf("default policy for %s: %+v", p, v)
			}
			in.ObserveModeLenses = []string{evaluationLens}
			v := ComputeVerdict(in)
			if v.Verdict != VerdictApproved || len(v.ObservedFindings) != 1 || len(report.Findings[0].ID) > 100 {
				t.Errorf("%s: %+v", p, v)
			}
		}
	}
}

func TestObservedInlineLabel(t *testing.T) {
	f := Finding{ID: "evaluation-integrity:guard", Path: "experiment.yaml", Line: 1, Severity: SeverityHigh}
	files := []PullRequestFile{{Path: f.Path, Patch: "@@ -0,0 +1 @@\n+guard_metrics: []"}}
	for _, observe := range []bool{true, false} {
		var observed []Finding
		if observe {
			observed = []Finding{f}
		}
		lines, _ := lineComments([]Finding{f}, observed, files)
		if len(lines) != 1 || strings.HasPrefix(lines[0].Body, "**[high, observe mode]**") != observe {
			t.Errorf("%v: %+v", observe, lines)
		}
	}
}

func TestLargeAdditionExcludesDocsAndTests(t *testing.T) {
	for _, p := range []string{"README.md", "guide.MD", "a_test.go", "a_test.py", "test_a.py", "x.test.ts", "x.spec.js", "x_test.sql", "x_spec.rb", "tests/main.py", "pkg/__tests__/a.ts", "testdata/a.json", "conftest.py"} {
		var b strings.Builder
		writeReplacementQuestion(&b, []PullRequestFile{{Path: p, Additions: 500}})
		if b.Len() != 0 {
			t.Errorf("asked about %s", p)
		}
	}
}

type observationStore struct {
	ArtifactsStore
	blobs    map[string][]byte
	lastKey  string
	lastData []byte
}

func (s *observationStore) PutBlob(_ context.Context, turn, name string, data []byte, _ string) (string, error) {
	if s.blobs == nil {
		s.blobs = map[string][]byte{}
	}
	key := turn + "/" + name
	if _, exists := s.blobs[key]; exists {
		return "", conflict.WrapHTTPStatus(409, "artifacts", "exists")
	}
	s.blobs[key] = append([]byte(nil), data...)
	s.lastKey, s.lastData = key, s.blobs[key]
	return "", nil
}

func (s *observationStore) GetBlob(_ context.Context, turn, name string) ([]byte, error) {
	if data, ok := s.blobs[turn+"/"+name]; ok {
		return data, nil
	}
	return nil, conflict.ErrNotFound
}

func TestEvaluationIntegrityObservationBlob(t *testing.T) {
	for _, ids := range [][]string{{}, {"evaluation-integrity:guard"}} {
		store := &observationStore{}
		a := ReviewApplyActivities{Artifacts: store, Policy: GatePolicy{ObserveModeLenses: []string{evaluationLens}}}
		out := VerifyAndPublishResult{HeadSHA: "head", Verdict: VerdictApproved, ObservedWouldBlockCount: len(ids), ObservedWouldBlockIDs: ids}
		err := a.recordObservation(t.Context(), "turn", "wakes/0002/", "o/r", 7, []string{"main.go", "experiment.yaml"}, out)
		var got lensObservation
		if err != nil || store.lastKey != "turn/wakes/0002/observe-lens-pr-7.json" || json.Unmarshal(store.lastData, &got) != nil ||
			got.Lens != "evaluation-integrity" || got.Repository != "o/r" || got.PRNumber != 7 || got.HeadSHA != "head" || got.Verdict != VerdictApproved ||
			!slices.Equal(got.MatchedPaths, []string{"experiment.yaml"}) || got.WouldBlockCount != len(ids) || got.WouldBlockIDs == nil || !slices.Equal(got.WouldBlockIDs, ids) || got.RecordedAt.IsZero() {
			t.Fatalf("observation %s = %s, %v", store.lastKey, store.lastData, err)
		}
		// Reusing the same turn for a second PR writes its own blob.
		if err := a.recordObservation(t.Context(), "turn", "wakes/0002/", "o/r", 8, []string{"experiment.yaml"}, out); err != nil || store.blobs["turn/wakes/0002/observe-lens-pr-8.json"] == nil {
			t.Fatalf("second PR reuse: err=%v blobs=%v", err, store.blobs)
		}
		// An unexpected conflict on the same PR blob does not fail publication.
		store.blobs["turn/wakes/0002/observe-lens-pr-9.json"] = []byte(`{"lens":"other"}`)
		if err := a.recordObservation(t.Context(), "turn", "wakes/0002/", "o/r", 9, []string{"experiment.yaml"}, out); err != nil {
			t.Fatalf("unexpected conflict must not fail publish: %v", err)
		}
	}
}
