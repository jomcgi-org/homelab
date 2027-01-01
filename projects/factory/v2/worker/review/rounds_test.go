package review_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

// laterHeads reviews one PR head after head. As on GitHub, the comment of the
// reviewer stays on the PR.
type laterHeads struct {
	t      *testing.T
	gh     *fakeGitHubReader
	store  *fakeArtifactsStore
	acts   *review.ReviewApplyActivities
	writer *recordingGitHubWriter
	turns  int
	prompt string
	basis  string
}

func newLaterHeads(t *testing.T) *laterHeads {
	gh, store := onePR(), newFakeArtifactsStore()
	acts, writer := reviewerOf(gh, store)
	return &laterHeads{t: t, gh: gh, store: store, acts: acts, writer: writer}
}

// push makes a new head that changed lines 10 to 12 of a.go.
func (l *laterHeads) push(head string) {
	l.gh.pr.HeadSHA = head
	l.gh.checks[0].HeadSHA = head
	l.gh.comparison = review.CommitComparison{Status: "ahead", MergeBase: "base", Files: []review.PullRequestFile{
		{Path: "a.go", Status: "modified", Patch: "@@ -10,2 +10,3 @@ func a() {\n a\n+b\n c"},
	}}
}

// reads prepares and stages the turn. Both must have the same inputs.
func (l *laterHeads) reads() {
	l.t.Helper()
	l.turns++
	head, turn := l.gh.pr.HeadSHA, fmt.Sprintf("turn-%d", l.turns)
	prep, err := l.acts.PrepareReview(context.Background(), review.PrepareReviewInput{Owner: "o", Repo: "r", PRNumber: 7, ExpectedHeadSHA: head, TurnID: turn})
	if err != nil {
		l.t.Fatal(err)
	}
	in := stageOf(head)
	in.TurnID, in.ReviewerModel, in.InvariantBaseDigest = turn, prep.ReviewerModel, prep.InvariantBaseDigest
	staged, err := l.acts.StageReviewInputs(context.Background(), in)
	if err != nil || prep.BasisHash == "" || staged.BasisHash != prep.BasisHash {
		l.t.Fatalf("prepared %q and staged %q, %v", prep.BasisHash, staged.BasisHash, err)
	}
	l.basis, l.prompt = prep.BasisHash, string(l.store.stagedInputs[turn+"/prompt.md"])
}

// publishes publishes a review of the present head, and gives the findings that
// the comment keeps for the next head.
func (l *laterHeads) publishes(in review.VerifyAndPublishInput) (check review.CheckRunWrite, open []review.Finding) {
	l.t.Helper()
	in.ExpectedHeadSHA, in.BasisHash, in.ReviewerModel = l.gh.pr.HeadSHA, l.basis, "gpt-5.4"
	res, err := l.acts.VerifyAndPublishReview(context.Background(), in)
	if err != nil || res.Superseded {
		l.t.Fatalf("publish = %+v, %v", res, err)
	}
	body := l.writer.comments[len(l.writer.comments)-1].Body
	l.gh.comments = []review.Comment{{ID: 8001, Author: "jomcgi-factory-review[bot]", Body: body}}
	_, state, _ := strings.Cut(body, "<!-- factory-review-v2:state ")
	var kept struct {
		Last struct{ Open []review.Finding }
	}
	if err := json.Unmarshal([]byte(strings.TrimSuffix(state, " -->")), &kept); err != nil {
		l.t.Fatalf("the comment has no state: %v\n%s", err, body)
	}
	return l.writer.checkRuns[len(l.writer.checkRuns)-1], kept.Last.Open
}

func (l *laterHeads) reviews(report review.ReviewReport, cleared ...string) (review.CheckRunWrite, []review.Finding) {
	l.t.Helper()
	l.reads()
	report.Summary = "Done."
	if report.Findings == nil {
		report.Findings = []review.Finding{}
	}
	text, err := json.Marshal(report)
	if err != nil {
		l.t.Fatal(err)
	}
	in := publishOf(fmt.Sprintf("turn-%d", l.turns), "")
	in.ManifestSHA256 = seedValidBundle(l.t, l.store, in.TurnID, readAll(l.gh.files[0].Path), string(text))
	in.ClearedFindingIDs = cleared
	return l.publishes(in)
}

func finding(id, severity string, line int) review.Finding {
	return review.Finding{ID: id, Severity: severity, Path: "a.go", Line: line, Title: "A title of " + id, Detail: "A detail of " + id}
}

func found(findings ...review.Finding) review.ReviewReport {
	return review.ReviewReport{Findings: findings}
}

func passes(check review.CheckRunWrite) bool { return check.Conclusion == review.ConclusionSuccess }

func TestTheNextHeadGetsTheOpenFindings(t *testing.T) {
	l := newLaterHeads(t)
	if check, _ := l.reviews(found(finding("a.go:correctness", "medium", 3), finding("a.go:style", "low", 4))); passes(check) {
		t.Fatalf("the first head passes: %+v", check)
	}
	first := l.basis
	if strings.Contains(l.prompt, "Prior Findings To Account For") {
		t.Errorf("the first head has prior findings:\n%s", l.prompt)
	}

	// A second review of the same head reads the same inputs as the first one.
	if l.reads(); l.basis != first {
		t.Error("the review of a head changed the inputs of that head")
	}

	l.push("head-2")
	l.reads()
	for _, want := range []string{"a.go:correctness [medium] A title of a.go:correctness (a.go:3)", "A detail of a.go:correctness"} {
		if !strings.Contains(l.prompt, want) {
			t.Errorf("the prompt of the next head does not have %q:\n%s", want, l.prompt)
		}
	}
	if strings.Contains(l.prompt, "a.go:style") {
		t.Error("the prompt has a finding that does not block")
	}

	// The findings are an input, so a stored review without them does not count.
	with := l.basis
	kept := l.gh.comments
	l.gh.comments = nil
	if l.reads(); l.basis == with {
		t.Error("the basis hash does not have the prior findings")
	}

	// Only the comment of the reviewer has findings.
	for name, change := range map[string]func(*review.Comment){
		"another author": func(c *review.Comment) { c.Author = "someone" },
		"an edit":        func(c *review.Comment) { c.Editor = "someone" },
	} {
		forged := kept[0]
		change(&forged)
		l.gh.comments = []review.Comment{forged}
		if l.reads(); strings.Contains(l.prompt, "A title of a.go:correctness") {
			t.Errorf("%s: the prompt has the findings of a forged comment", name)
		}
	}
}

func TestAPriorFindingStaysUntilTheReviewAccountsForIt(t *testing.T) {
	const id = "a.go:correctness"
	says := func(status, note string) []review.PreviousAccount {
		return []review.PreviousAccount{{ID: id, Status: status, Note: note}}
	}
	duplicates := func(first, second, note string) review.ReviewReport {
		return review.ReviewReport{Previous: []review.PreviousAccount{
			{ID: id, Status: first, Note: note}, {ID: " " + id + " ", Status: second, Note: " " + note + " "},
		}}
	}
	decision := review.Comment{ID: 42, Author: "jomcgi", Body: "Accept " + id + "."}
	for _, tc := range []struct {
		name     string
		severity string
		report   review.ReviewReport
		comment  review.Comment
		open     string // the severity that stays open
	}{
		{name: "left out", severity: "medium", open: "medium"},
		{name: "open then fixed", severity: "medium", report: duplicates("open", "fixed", ""), open: "medium"},
		{name: "fixed then open", severity: "medium", report: duplicates("fixed", "open", ""), open: "medium"},
		{name: "justified then open", severity: "medium", report: duplicates("justified", "open", "By design."), open: "medium"},
		{name: "open then justified", severity: "medium", report: duplicates("open", "justified", "By design."), open: "medium"},
		{name: "conflicting notes stay conflicted", severity: "medium", report: review.ReviewReport{Previous: []review.PreviousAccount{
			{ID: id, Status: "justified", Note: "By design."}, {ID: id, Status: "justified", Note: "Withdrawn."}, {ID: id, Status: "justified", Note: "By design."},
		}}, open: "medium"},
		{name: "same fix twice", severity: "high", report: duplicates("fixed", " FIXED ", "Done.")},
		{name: "same justification twice", severity: "medium", report: duplicates("justified", "justified", "By design.")},
		{name: "open", severity: "medium", report: review.ReviewReport{Previous: says("open", "")}, open: "medium"},
		{name: "reported as low", severity: "high", report: found(finding(id, "low", 3)), open: "high"},
		{name: "deferred", severity: "medium", report: found(review.Finding{ID: id, Severity: "medium", Path: "a.go", Line: 3, Title: "t", Defer: true}), open: "medium"},
		{name: "worse now", severity: "medium", report: found(finding(id, "high", 3)), open: "high"},
		{name: "fixed", severity: "high", report: review.ReviewReport{Previous: says("fixed", "")}},
		{name: "withdrawn", severity: "high", report: review.ReviewReport{Previous: says("justified", "Withdrawn: the caller checks it.")}},
		{name: "medium with a reason", severity: "medium", report: review.ReviewReport{Previous: says("justified", "The PR gives the evidence.")}},
		{name: "medium without a reason", severity: "medium", report: review.ReviewReport{Previous: says("justified", "")}, open: "medium"},
		{name: "high with a reason", severity: "high", report: review.ReviewReport{Previous: says("justified", "The PR gives the evidence.")}, open: "high"},
		{name: "high with a decision", severity: "high", report: review.ReviewReport{Previous: says("justified", "decision: issuecomment-42")}, comment: decision},
		{
			name: "a decision of another person", severity: "high", report: review.ReviewReport{Previous: says("justified", "decision: issuecomment-42")},
			comment: review.Comment{ID: 42, Author: "someone", Body: decision.Body}, open: "high",
		},
		{
			name: "a decision about another finding", severity: "high", report: review.ReviewReport{Previous: says("justified", "decision: issuecomment-42")},
			comment: review.Comment{ID: 42, Author: "jomcgi", Body: "Accept " + id + "-2."}, open: "high",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLaterHeads(t)
			l.reviews(found(finding(id, tc.severity, 3)))
			l.push("head-2")
			if tc.comment.ID != 0 {
				l.gh.comments = append(l.gh.comments, tc.comment)
			}
			check, open := l.reviews(tc.report)
			if tc.open == "" {
				if !passes(check) || len(open) != 0 {
					t.Errorf("the check is %+v with the open findings %+v, want none", check, open)
				}
				return
			}
			if passes(check) || len(open) != 1 || open[0].ID != id || open[0].Severity != tc.open {
				t.Errorf("the check is %+v with the open findings %+v, want one %s", check, open, tc.open)
			}
		})
	}
}

func TestANewMediumFindingInOldCodeBecomesLow(t *testing.T) {
	with := func(f review.Finding, change func(*review.Finding)) review.Finding {
		change(&f)
		return f
	}
	old := finding("a.go:correctness", "medium", 50)
	for _, tc := range []struct {
		name    string
		finding review.Finding
		cleared string
		change  func(*laterHeads)
		lowered bool
	}{
		{name: "medium outside the hunks", finding: old, lowered: true},
		{name: "a file that the head left alone", finding: with(old, func(f *review.Finding) { f.Path = "b.go" }), lowered: true},
		{name: "medium in a hunk", finding: finding("a.go:correctness", "medium", 11)},
		{name: "high", finding: finding("a.go:correctness", "high", 50)},
		{name: "critical", finding: finding("a.go:security", "critical", 50)},
		{name: "a cause in the change", finding: with(old, func(f *review.Finding) { f.Cause = "a.go now calls it twice" })},
		{name: "a cause in an earlier change", finding: with(old, func(f *review.Finding) { f.Cause, f.Earlier = "a.go calls it twice", true }), lowered: true},
		{name: "no line", finding: with(old, func(f *review.Finding) { f.Line = 0 })},
		{name: "a finding that came back", finding: old, cleared: old.ID},
		{name: "the rule of a directory", finding: finding("a.go:house-colours", "medium", 50)},
		{name: "GitHub cannot compare the heads", finding: old, change: func(l *laterHeads) { l.gh.comparison.Files = nil }},
		{name: "a diff without a patch", finding: old, change: func(l *laterHeads) { l.gh.comparison.Files[0].Patch = "" }},
		{name: "the head went back", finding: old, change: func(l *laterHeads) { l.gh.comparison.Status = "behind" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLaterHeads(t)
			l.reviews(found())
			l.push("head-2")
			if tc.change != nil {
				tc.change(l)
			}
			check, open := l.reviews(found(tc.finding), tc.cleared)
			if passes(check) != tc.lowered || (len(open) == 0) != tc.lowered {
				t.Fatalf("the check is %+v with the open findings %+v, want lowered = %v", check, open, tc.lowered)
			}
			if stored := l.store.candidates[l.basis]; stored == nil || stored.Findings[0].Severity != tc.finding.Severity {
				t.Fatalf("the stored review is %+v, want the finding as reported", stored)
			}
			// A stored review gets the same rules.
			again, _ := l.publishes(review.VerifyAndPublishInput{Owner: "o", Repo: "r", PRNumber: 7, CandidateReused: true, ClearedFindingIDs: []string{tc.cleared}})
			if passes(again) != tc.lowered {
				t.Errorf("the check of the stored review is %+v", again)
			}
		})
	}

	t.Run("the first head", func(t *testing.T) {
		if check, _ := newLaterHeads(t).reviews(found(old)); passes(check) {
			t.Errorf("a first review lowered a finding: %+v", check)
		}
	})
}

// The patch of each PR says what a rebase changed, because the two heads also
// differ by the commits of main.
func TestARebaseComparesThePatches(t *testing.T) {
	for _, tc := range []struct {
		name    string
		patch   string
		lowered bool
	}{
		{"the same patch at another line", "@@ -30,1 +30,2 @@\n a\n+b", true},
		{"another patch", "@@ -3,1 +3,2 @@\n a\n+c", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLaterHeads(t)
			l.reviews(found())
			l.push("head-2")
			l.gh.comparison.Status = "diverged"
			l.gh.comparison.Files[0].Patch = "@@ -3,1 +3,2 @@\n a\n+b"
			l.gh.files[0].Patch = tc.patch
			if check, _ := l.reviews(found(finding("a.go:correctness", "medium", 50))); passes(check) != tc.lowered {
				t.Errorf("the check is %+v, want lowered = %v", check, tc.lowered)
			}
		})
	}
}

func TestTheCommentHasRoomForItsState(t *testing.T) {
	l := newLaterHeads(t)
	var many []review.Finding
	for i := range 400 {
		f := finding(fmt.Sprintf("a.go:correctness-%d", i), "medium", 3)
		f.Detail = strings.Repeat("--> @someone ", 40)
		many = append(many, f)
	}
	many[399].Severity = "high"
	_, open := l.reviews(found(many...))
	body := l.gh.comments[0].Body
	if len(open) == 0 || open[0].ID != many[399].ID || len(body) > 65_536 {
		t.Errorf("the comment has %d bytes and %d open findings", len(body), len(open))
	}
	_, state, _ := strings.Cut(body, "<!-- factory-review-v2:state ")
	if strings.Count(state, "-->") != 1 || strings.Contains(state, "@") {
		t.Error("the text of a finding ends the state, or names an account")
	}
}

func TestObservedCandidateUsesPolicyAtPublish(t *testing.T) {
	l := newLaterHeads(t)
	l.acts.Policy.ObserveModeLenses = []string{"evaluation-integrity"}
	l.gh.files[0].Path = "experiment.yaml"
	l.acts.Artifacts = &writeOnce{fakeArtifactsStore: l.store}
	f := finding("evaluation-integrity:stale", review.SeverityHigh, 11)
	f.Path = "experiment.yaml"
	check, open := l.reviews(found(f))
	if !passes(check) || len(open) != 0 || !strings.Contains(check.Summary, f.ID) {
		t.Fatalf("observation: %+v open=%v", check, open)
	}
	if stored := l.store.candidates[l.basis]; stored == nil || len(stored.Findings) != 1 || !stored.Findings[0].IsBlocking() {
		t.Fatalf("candidate lost raw finding: %+v", stored)
	}
	first := string(l.store.blobs["turn-1/observe-lens-pr-7.json"])
	if !strings.Contains(first, f.ID) {
		t.Fatal(first)
	}
	l.publishes(review.VerifyAndPublishInput{Owner: "o", Repo: "r", PRNumber: 7, CandidateReused: true})
	if string(l.store.blobs["turn-1/observe-lens-pr-7.json"]) != first || l.store.blobs["/observe-lens-pr-7.json"] != nil {
		t.Fatal("reuse replaced the observation")
	}
	l.publishes(review.VerifyAndPublishInput{Owner: "o", Repo: "r", PRNumber: 8, CandidateReused: true})
	if second := string(l.store.blobs["turn-1/observe-lens-pr-8.json"]); !strings.Contains(second, `"pr_number":8`) {
		t.Fatalf("second PR reuse observation: %q", second)
	}
	l.acts.Policy.ObserveModeLenses = nil
	again, open := l.publishes(review.VerifyAndPublishInput{Owner: "o", Repo: "r", PRNumber: 7, CandidateReused: true})
	if passes(again) || len(open) != 1 || open[0].ID != f.ID {
		t.Fatalf("enforcement: %+v open=%v", again, open)
	}
}

func TestPublishRecordsCleanLensReviewsOnlyInActiveMode(t *testing.T) {
	gh, store := onePR(), newFakeArtifactsStore()
	gh.files[0].Path = "experiment.yaml"
	a, writer := reviewerOf(gh, store)
	a.Policy.ObserveModeLenses = []string{"evaluation-integrity"}
	in := publishOf("clean", seedValidBundle(t, store, "clean", readAll("experiment.yaml"), `{"summary":"OK","findings":[]}`))
	in.ShadowMode = true
	if _, err := a.VerifyAndPublishReview(t.Context(), in); err != nil || store.blobs["clean/observe-lens-pr-7.json"] != nil || len(writer.comments)+len(writer.checkRuns) != 0 {
		t.Fatalf("shadow publish: %v", err)
	}
	in.ShadowMode = false
	out, err := a.VerifyAndPublishReview(t.Context(), in)
	raw := store.blobs["clean/observe-lens-pr-7.json"]
	if err != nil || out.Verdict != review.VerdictApproved || !strings.Contains(string(raw), `"would_block_count":0`) || !strings.Contains(string(raw), `"matched_paths":["experiment.yaml"]`) {
		t.Fatalf("active publish: %s %v", raw, err)
	}
}

func TestPriorUnconfirmedRoundTripsAndDropsUnderStateCap(t *testing.T) {
	l := newLaterHeads(t)
	f := finding("a.go:correctness", review.SeverityHigh, 3)
	f.Unconfirmed = "Could not verify whether caller checks nil."
	_, open := l.reviews(found(f))
	if len(open) != 1 || open[0].Unconfirmed != f.Unconfirmed {
		t.Fatalf("stored open findings = %+v", open)
	}
	l.push("head-2")
	l.reads()
	if !strings.Contains(l.prompt, "Unconfirmed: Could not verify whether caller checks nil.") {
		t.Fatalf("next-round prompt omitted Unconfirmed:\n%s", l.prompt)
	}

	// Overflow the open-findings state cap and confirm Unconfirmed is dropped alongside Detail.
	big := newLaterHeads(t)
	var many []review.Finding
	for i := range 40 {
		item := finding(fmt.Sprintf("a.go:correctness-%d", i), review.SeverityHigh, 3)
		item.Detail = strings.Repeat("d", 600)
		item.Unconfirmed = "Unverified caller path."
		many = append(many, item)
	}
	_, stored := big.reviews(found(many...))
	if len(stored) == 0 {
		t.Fatal("expected stored findings")
	}
	for _, s := range stored {
		if s.Detail != "" || s.Unconfirmed != "" {
			t.Fatalf("expected Detail and Unconfirmed dropped under cap, got %+v", s)
		}
	}
}
