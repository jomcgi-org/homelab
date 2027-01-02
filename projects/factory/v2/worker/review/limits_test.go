package review_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

func checkNoReviewInputs(t *testing.T, a *review.ReviewApplyActivities, store *fakeArtifactsStore) {
	t.Helper()
	type stage func(context.Context, review.StageReviewInputsInput) (review.StageReviewInputsResult, error)
	for name, run := range map[string]stage{"code": a.StageReviewInputs, "goal": a.StageGoalInputs} {
		staged, err := run(t.Context(), stageOf("head"))
		if err != nil || !staged.Superseded || len(store.stagedInputs) != 0 {
			t.Errorf("stage %s = %+v, %v", name, staged, err)
		}
	}
}

func TestReviewApplyChecksScopeAtEachRead(t *testing.T) {
	for name, change := range map[string]func(*review.GatePolicy, *review.PullRequest){
		"wrong repository": func(p *review.GatePolicy, _ *review.PullRequest) {
			p.ReviewBaseBranches = map[string]string{"o/other": "main"}
		},
		"wrong base":     func(_ *review.GatePolicy, pr *review.PullRequest) { pr.BaseRef = "Main" },
		"unnamed author": func(_ *review.GatePolicy, pr *review.PullRequest) { pr.Author = "visitor" },
		"empty author":   func(_ *review.GatePolicy, pr *review.PullRequest) { pr.Author = "" },
		"skip label":     func(_ *review.GatePolicy, pr *review.PullRequest) { pr.Labels = []string{"other", "PAUSED"} },
	} {
		t.Run(name, func(t *testing.T) {
			gh, store := onePR(), newFakeArtifactsStore()
			a, _ := reviewerOf(gh, store)
			a.GitHubWriter = &strictZeroWriteSpy{t: t}
			a.Policy.ReviewBaseBranches = map[string]string{"o/r": "main"}
			a.Policy.ReviewAuthors = []string{"JomcGi-Factory[bot]"}
			a.Policy.SkipLabels = []string{"paused"}
			prepare(t, a)
			change(&a.Policy, &gh.pr)
			got, err := a.PrepareReview(t.Context(), review.PrepareReviewInput{Owner: "o", Repo: "r", PRNumber: 7})
			if err != nil || got.Action != review.ActionSkipScope || got.BasisHash != "" || got.GoalDigest != "" {
				t.Fatalf("prepare = %+v, %v", got, err)
			}
			checkNoReviewInputs(t, a, store)
			in := publishOf("t", "")
			in.NoReport = "unavailable"
			if pub, err := a.VerifyAndPublishReview(t.Context(), in); err != nil || !pub.Superseded {
				t.Errorf("publish = %+v, %v", pub, err)
			}
		})
	}
}

func TestReviewApplyChecksScopeBeforeWriting(t *testing.T) {
	gh := onePR()
	gh.prSequence = []review.PullRequest{gh.pr, gh.pr}
	gh.prSequence[1].Labels = []string{"paused"}
	a, _ := reviewerOf(gh, newFakeArtifactsStore())
	a.Policy.SkipLabels = []string{"paused"}
	a.GitHubWriter = &strictZeroWriteSpy{t: t}
	in := publishOf("t", "")
	in.NoReport = "unavailable"
	if pub, err := a.VerifyAndPublishReview(t.Context(), in); err != nil || !pub.Superseded {
		t.Errorf("publish = %+v, %v", pub, err)
	}
}

func TestReviewApplyDiffLimits(t *testing.T) {
	// At both limits. A rename out of a generated path counts at its new name.
	atLimit := []review.PullRequestFile{
		{Path: "a.go", Status: "modified", Additions: 2, Deletions: 1},
		{Path: "b.go", PreviousPath: "x.gen", Status: "renamed", Deletions: 1},
		{Path: "pkg/a.gen", Status: "modified", Additions: 5000},
		{Path: "gone.go", Status: "removed", Deletions: 5000},
		{Path: "moved.go", PreviousPath: "dir/moved.go", Status: "renamed"},
	}
	for _, tc := range []struct {
		name         string
		lines, files int
		list         []review.PullRequestFile
		want         string
	}{
		{"line limit", 3, 2, atLimit, "4 changed lines in 2 files"},
		{"file limit", 4, 1, atLimit, "4 changed lines in 2 files"},
		{"cut list", 4, 2, slices.Repeat(atLimit[2:3], 3000), "3000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh, store := onePR(), newFakeArtifactsStore()
			gh.files = tc.list
			a, writer := reviewerOf(gh, store)
			a.Policy.GeneratedPaths = []string{"**/*.gen"}
			a.Policy.MaxDiffLines, a.Policy.MaxDiffFiles = tc.lines, tc.files
			got, err := a.PrepareReview(t.Context(), review.PrepareReviewInput{Owner: "o", Repo: "r", PRNumber: 7})
			if err != nil || got.Action != review.ActionSplit || got.BasisHash != "" || got.GoalDigest != "" {
				t.Fatalf("prepare = %+v, %v", got, err)
			}
			checkNoReviewInputs(t, a, store)
			in := publishOf("t", "")
			in.Split, in.MergeGroupHead = true, "group"
			pub, err := a.VerifyAndPublishReview(t.Context(), in)
			if err != nil || !pub.Split || pub.Conclusion != review.ConclusionFailure || len(writer.checkRuns) != 2 || len(writer.comments) != 1 {
				t.Fatalf("publish = %+v, %v, checks = %+v", pub, err, writer.checkRuns)
			}
			head, group := writer.checkRuns[0], writer.checkRuns[1]
			if head.HeadSHA != "head" || head.Title != "Split this PR" || !strings.Contains(head.Summary, tc.want) ||
				head.Conclusion != review.ConclusionFailure || group.HeadSHA != "group" || group.Conclusion != review.ConclusionFailure ||
				!strings.Contains(writer.comments[0].Body, tc.want) || len(store.candidates) != 0 {
				t.Errorf("checks = %+v, comments = %+v", writer.checkRuns, writer.comments)
			}
		})
	}
	gh := onePR()
	gh.files = atLimit
	a, _ := reviewerOf(gh, newFakeArtifactsStore())
	a.Policy.MaxDiffLines, a.Policy.MaxDiffFiles = 4, 2
	a.Policy.GeneratedPaths = []string{"**/*.gen"}
	if got := prepare(t, a); !slices.Contains(got.TargetFiles, "pkg/a.gen") || !slices.Contains(got.TargetFiles, "moved.go") {
		t.Errorf("size exclusions changed coverage: %v", got.TargetFiles)
	}
	in := publishOf("t", "")
	in.Split = true
	if got, err := a.VerifyAndPublishReview(t.Context(), in); err != nil || !got.Superseded {
		t.Errorf("stale split = %+v, %v", got, err)
	}
}

func TestReviewApplyRechecksSizeBeforeReuse(t *testing.T) {
	gh, store := onePR(), newFakeArtifactsStore()
	gh.files[0].Additions = 2
	a, _ := reviewerOf(gh, store)
	a.Policy.MaxDiffLines, a.Policy.MaxDiffFiles = 2, 1
	in := publishOf("t", seedValidBundle(t, store, "t", readAll("a.go"), `{"summary":"clean","findings":[]}`))
	in.BasisHash = prepare(t, a).BasisHash
	if got, err := a.VerifyAndPublishReview(t.Context(), in); err != nil || !got.CandidateSaved {
		t.Fatalf("seed = %+v, %v", got, err)
	}
	in.CandidateReused, in.ShadowMode = true, true
	a.GitHubWriter = &strictZeroWriteSpy{t: t}
	a.Policy.MaxDiffLines = 1
	if got, err := a.VerifyAndPublishReview(t.Context(), in); err != nil || got.Conclusion != review.ConclusionFailure || !got.Split || !got.ShadowMode {
		t.Errorf("over-budget reuse = %+v, %v", got, err)
	}
}

func TestReviewApplyRequiresTheConfiguredCIApp(t *testing.T) {
	for _, tc := range []struct {
		name          string
		app           int64
		status, green bool
	}{
		{"configured App", 42, false, true},
		{"other App", 43, false, false},
		{"unknown App", 0, false, false},
		{"commit status", 42, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh, store := onePR(), newFakeArtifactsStore()
			gh.checks[0].AppID, gh.checks[0].IsStatus = tc.app, tc.status
			a, _ := reviewerOf(gh, store)
			a.Policy.RequiredCheckAppID = 42
			if got := prepare(t, a); got.RequiredChecksGreen != tc.green || (len(got.PendingRequiredChecks) == 0) != tc.green {
				t.Errorf("prepare = %+v", got)
			}
			in := publishOf("t", seedValidBundle(t, store, "t", readAll("a.go"), `{"summary":"clean","findings":[]}`))
			pub, err := a.VerifyAndPublishReview(t.Context(), in)
			if err != nil || pub.RequiredChecksGreen != tc.green || (pub.Conclusion == review.ConclusionSuccess) != tc.green {
				t.Errorf("publish = %+v, %v", pub, err)
			}
		})
	}
}

func TestReviewApplyRechecksAuthorshipPassLimits(t *testing.T) {
	gh := joesPR()
	a, writer := gatedReviewerOf(gh, newFakeArtifactsStore())
	a.Policy.AuthorApprovedEnabled = true
	a.Policy.RequiredCheckAppID = 42
	in := publishOf("t", "")
	in.AuthorApproved = true
	gh.checks[0].AppID = 43
	if got, err := a.VerifyAndPublishReview(t.Context(), in); err != nil || got.Verdict != review.VerdictWaitingCI || got.Conclusion != review.ConclusionFailure {
		t.Fatalf("wrong CI App = %+v, %v", got, err)
	}
	gh.checks[0].AppID = 42
	a.Policy.AuthorApprovedEnabled = false
	if got, err := a.VerifyAndPublishReview(t.Context(), in); err != nil || !got.Superseded || len(writer.checkRuns) != 1 {
		t.Fatalf("disabled authorship pass = %+v, %v", got, err)
	}
}

func TestReviewApplyRecognizesOnlyItsOwnChecks(t *testing.T) {
	gh := onePR()
	a, _ := reviewerOf(gh, newFakeArtifactsStore())
	a.Policy.ReviewAppID = 43
	check := review.CheckRun{ID: 2, Name: review.DefaultCheckName, HeadSHA: "head", Status: "completed", Conclusion: review.ConclusionSuccess, AppID: 42}
	gh.checks = append(gh.checks, check)
	if prepare(t, a).Passes {
		t.Fatal("another App supplied the review")
	}
	gh.checks[1].AppID = 43
	check.ID, check.Conclusion = 3, review.ConclusionFailure
	gh.checks = append(gh.checks, check)
	if !prepare(t, a).Passes {
		t.Fatal("another App hid the review")
	}
}
