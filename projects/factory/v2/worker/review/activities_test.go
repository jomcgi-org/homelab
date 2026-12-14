package review_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/payloadguard"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

type fakeGitHubReader struct {
	mu          sync.Mutex
	pr          review.PullRequest
	prSequence  []review.PullRequest // optional sequence for testing head-move races
	prCallCount int
	files       []review.PullRequestFile
	comments    []review.Comment
	reviews     []review.PullRequestReview
	commits     []review.Commit
	checks      []review.CheckRun
	comparison  review.CommitComparison
	treeSHA     string
	fileData    map[string][]byte
	refActivity []review.RefActivity
	openPRs     []int
}

func (f *fakeGitHubReader) GetPullRequest(_ context.Context, _, _ string, _ int) (*review.PullRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	idx := f.prCallCount
	f.prCallCount++
	if len(f.prSequence) > 0 {
		if idx >= len(f.prSequence) {
			idx = len(f.prSequence) - 1
		}
		pr := f.prSequence[idx]
		return &pr, nil
	}
	pr := f.pr
	return &pr, nil
}

func (f *fakeGitHubReader) ListPullRequestFiles(_ context.Context, _, _ string, _ int) ([]review.PullRequestFile, error) {
	return f.files, nil
}

func (f *fakeGitHubReader) ListPullRequestComments(_ context.Context, _, _ string, _ int) ([]review.Comment, error) {
	return f.comments, nil
}

func (f *fakeGitHubReader) ListPullRequestReviews(_ context.Context, _, _ string, _ int) ([]review.PullRequestReview, error) {
	return f.reviews, nil
}

func (f *fakeGitHubReader) ListPullRequestCommits(_ context.Context, _, _ string, _ int, _ string) ([]review.Commit, error) {
	return f.commits, nil
}

func (f *fakeGitHubReader) ListCheckRuns(_ context.Context, _, _, _ string) ([]review.CheckRun, error) {
	return f.checks, nil
}

func (f *fakeGitHubReader) CompareCommits(_ context.Context, _, _, _, _ string) (*review.CommitComparison, error) {
	c := f.comparison
	return &c, nil
}

func (f *fakeGitHubReader) GetCommitTree(_ context.Context, _, _, _ string) (string, error) {
	return f.treeSHA, nil
}

func (f *fakeGitHubReader) GetFileContent(_ context.Context, _, _, p, ref string) ([]byte, error) {
	if d, ok := f.fileData[ref+":"+p]; ok {
		return d, nil
	}
	if d, ok := f.fileData[p]; ok {
		return d, nil
	}
	return nil, http.ErrMissingFile
}

func (f *fakeGitHubReader) ListHeadRefActivity(_ context.Context, _, _, _ string) ([]review.RefActivity, error) {
	return f.refActivity, nil
}

func (f *fakeGitHubReader) ListOpenPRsForHead(_ context.Context, _, _, _ string) ([]int, error) {
	return f.openPRs, nil
}

// strictZeroWriteSpy fails the test immediately if ANY GitHub write is attempted.
type strictZeroWriteSpy struct {
	t *testing.T
}

func (s *strictZeroWriteSpy) CreateCheckRun(_ context.Context, _, _ string, req review.CheckRunWrite) (*review.CheckRun, error) {
	s.t.Fatalf("FORBIDDEN: CreateCheckRun called in zero-write mode: %+v", req)
	return nil, nil
}

func (s *strictZeroWriteSpy) UpsertReviewComment(_ context.Context, _, _ string, prNumber int, req review.CommentWrite) (int64, error) {
	s.t.Fatalf("FORBIDDEN: UpsertReviewComment called in zero-write mode for PR #%d: %+v", prNumber, req)
	return 0, nil
}

type recordingGitHubWriter struct {
	checkRuns []review.CheckRunWrite
	comments  []review.CommentWrite
}

func (w *recordingGitHubWriter) CreateCheckRun(_ context.Context, _, _ string, req review.CheckRunWrite) (*review.CheckRun, error) {
	w.checkRuns = append(w.checkRuns, req)
	return &review.CheckRun{ID: 7001, Name: req.Name, HeadSHA: req.HeadSHA, Status: req.Status, Conclusion: req.Conclusion}, nil
}

func (w *recordingGitHubWriter) UpsertReviewComment(_ context.Context, _, _ string, _ int, req review.CommentWrite) (int64, error) {
	w.comments = append(w.comments, req)
	return 8001, nil
}

func TestShadowModeZeroWritesProof(t *testing.T) {
	reader := &fakeGitHubReader{
		pr: review.PullRequest{
			Number:    9001,
			Title:     "feat: shadow test",
			Body:      "Shadow test body",
			State:     "open",
			Author:    "jomcgi-factory[bot]",
			AuthorApp: "jomcgi-factory[bot]",
			BaseRef:   "main",
			BaseSHA:   "base-1",
			HeadRef:   "feat/shadow",
			HeadSHA:   "head-1",
			HeadRepo:  "jomcgi-org/homelab",
		},
		files: []review.PullRequestFile{
			{Path: "pkg/a.go", Status: "modified", Additions: 10, Deletions: 2, SHA: "blob-a"},
		},
		checks: []review.CheckRun{
			{ID: 1, Name: "pr-checks", HeadSHA: "head-1", Status: "completed", Conclusion: review.ConclusionSuccess},
			{ID: 2, Name: review.DefaultCheckName, HeadSHA: "head-1", Status: "completed", Conclusion: review.ConclusionSuccess, Title: "No blocking findings"},
		},
		comparison: review.CommitComparison{MergeBase: "mb-1"},
		treeSHA:    "tree-1",
		fileData: map[string][]byte{
			"AGENTS.md": []byte("be concise"),
			"REVIEW.md": []byte("be strict"),
		},
	}
	store := newFakeArtifactsStore()
	acts := &review.ReviewApplyActivities{
		GitHubReader:      reader,
		GitHubWriter:      &strictZeroWriteSpy{t: t}, // fails immediately if ANY write occurs!
		Artifacts:         store,
		DefaultShadowMode: true,
		Policy: review.GatePolicy{
			HumanApprovers: []string{"jomcgi"},
			RequiredChecks: []string{"pr-checks"},
		},
	}

	ctx := context.Background()
	prep, err := acts.PrepareReview(ctx, review.PrepareReviewInput{
		Owner:           "jomcgi-org",
		Repo:            "homelab",
		PRNumber:        9001,
		ExpectedHeadSHA: "head-1",
		TurnID:          "turn-shadow-1",
		ReviewRound:     1,
		ShadowMode:      true,
		ReviewerModel:   "gpt-5.4",
	})
	if err != nil {
		t.Fatalf("PrepareReview: %v", err)
	}
	if prep.Action != review.ActionReview || prep.BasisHash == "" || len(prep.StagedInputs) != 1 {
		t.Fatalf("unexpected PrepareReviewResult: %+v", prep)
	}
	// Verify staged prompt omits PR number/URL.
	stagedPrompt := string(store.stagedInputs["turn-shadow-1/prompt.md"])
	if strings.Contains(stagedPrompt, "9001") || strings.Contains(stagedPrompt, "/pull/") {
		t.Fatalf("staged prompt.md leaked PR number or URL: %s", stagedPrompt)
	}
	// Verify PrepareReviewResult passes payloadguard (< 16 KiB, zero forbidden keys).
	if err := payloadguard.ValidateValues(nil, prep); err != nil {
		t.Fatalf("PrepareReviewResult failed payloadguard: %v", err)
	}

	manSHA := seedValidBundle(t, store, "turn-shadow-1", review.CoverageReport{
		Status:         "complete",
		TargetFiles:    []string{"pkg/a.go"},
		InspectedFiles: []string{"pkg/a.go"},
	}, `{"summary":"clean","findings":[]}`)

	pub, err := acts.VerifyAndPublishReview(ctx, review.VerifyAndPublishInput{
		Owner:               "jomcgi-org",
		Repo:                "homelab",
		PRNumber:            9001,
		ExpectedHeadSHA:     "head-1",
		TurnID:              "turn-shadow-1",
		ReviewRound:         1,
		ShadowMode:          true,
		BasisHash:           prep.BasisHash,
		RulesDigest:         prep.RulesDigest,
		InvariantBaseDigest: prep.InvariantBaseDigest,
		ManifestSHA256:      manSHA,
		TargetFiles:         prep.TargetFiles,
	})
	if err != nil {
		t.Fatalf("VerifyAndPublishReview(shadow): %v", err)
	}
	if !pub.ShadowMode || !pub.ShadowParityMatch || pub.ShadowDiffID == "" || pub.Verdict != review.VerdictApproved {
		t.Fatalf("unexpected shadow VerifyAndPublishResult: %+v", pub)
	}
	if pub.PublishedCheckRunID != 0 || pub.PublishedCommentID != 0 {
		t.Fatalf("shadow mode must never publish GitHub IDs: %+v", pub)
	}
	if len(store.shadowDiffs) != 1 || !store.shadowDiffs[0].ParityMatch {
		t.Fatalf("expected 1 persisted shadow diff with parity match, got %+v", store.shadowDiffs)
	}
	if err := payloadguard.ValidateValues(nil, pub); err != nil {
		t.Fatalf("VerifyAndPublishResult failed payloadguard: %v", err)
	}
}

func TestFACT11HeadMoveRaceAbortsPublish(t *testing.T) {
	// First GetPullRequest returns head-1, second (immediately before write) returns head-2!
	reader := &fakeGitHubReader{
		prSequence: []review.PullRequest{
			{Number: 9002, State: "open", BaseRef: "main", BaseSHA: "b1", HeadRef: "feat/race", HeadSHA: "head-1", HeadRepo: "jomcgi-org/homelab", Author: "jomcgi-factory[bot]", AuthorApp: "jomcgi-factory[bot]"},
			{Number: 9002, State: "open", BaseRef: "main", BaseSHA: "b1", HeadRef: "feat/race", HeadSHA: "head-2", HeadRepo: "jomcgi-org/homelab", Author: "jomcgi-factory[bot]", AuthorApp: "jomcgi-factory[bot]"},
		},
		files:      []review.PullRequestFile{{Path: "pkg/a.go", Status: "modified"}},
		comparison: review.CommitComparison{MergeBase: "mb-1"},
		treeSHA:    "tree-1",
	}
	store := newFakeArtifactsStore()
	manSHA := seedValidBundle(t, store, "turn-race-1", review.CoverageReport{
		Status:         "complete",
		TargetFiles:    []string{"pkg/a.go"},
		InspectedFiles: []string{"pkg/a.go"},
	}, `{"summary":"clean","findings":[]}`)

	acts := &review.ReviewApplyActivities{
		GitHubReader: reader,
		GitHubWriter: &strictZeroWriteSpy{t: t}, // MUST NOT write when head moved!
		Artifacts:    store,
	}

	pub, err := acts.VerifyAndPublishReview(context.Background(), review.VerifyAndPublishInput{
		Owner:           "jomcgi-org",
		Repo:            "homelab",
		PRNumber:        9002,
		ExpectedHeadSHA: "head-1",
		TurnID:          "turn-race-1",
		ShadowMode:      false,
		ManifestSHA256:  manSHA,
		TargetFiles:     []string{"pkg/a.go"},
	})
	if err != nil {
		t.Fatalf("VerifyAndPublishReview head-move race: %v", err)
	}
	if !pub.Superseded || pub.Verdict != review.VerdictSuperseded || pub.CurrentHeadSHA != "head-2" {
		t.Fatalf("expected superseded on head move, got %+v", pub)
	}
}

func TestActiveModePublishAndCandidateReuse(t *testing.T) {
	reader := &fakeGitHubReader{
		pr: review.PullRequest{
			Number:    9003,
			Title:     "feat: active publish",
			Body:      "Refs HOME-1",
			State:     "open",
			Author:    "jomcgi-factory[bot]",
			AuthorApp: "jomcgi-factory[bot]",
			BaseRef:   "main",
			BaseSHA:   "b1",
			HeadRef:   "feat/active",
			HeadSHA:   "head-active-1",
			HeadRepo:  "jomcgi-org/homelab",
		},
		files:      []review.PullRequestFile{{Path: "pkg/a.go", Status: "modified", SHA: "blob-a"}},
		checks:     []review.CheckRun{{ID: 1, Name: "pr-checks", HeadSHA: "head-active-1", Status: "completed", Conclusion: review.ConclusionSuccess}},
		comparison: review.CommitComparison{MergeBase: "mb-1"},
		treeSHA:    "tree-1",
		fileData:   map[string][]byte{"AGENTS.md": []byte("rules")},
	}
	writer := &recordingGitHubWriter{}
	store := newFakeArtifactsStore()
	acts := &review.ReviewApplyActivities{
		GitHubReader: reader,
		GitHubWriter: writer,
		Artifacts:    store,
		Policy: review.GatePolicy{
			RequiredChecks: []string{"pr-checks"},
		},
	}

	ctx := context.Background()
	prep1, err := acts.PrepareReview(ctx, review.PrepareReviewInput{
		Owner:           "jomcgi-org",
		Repo:            "homelab",
		PRNumber:        9003,
		ExpectedHeadSHA: "head-active-1",
		TurnID:          "turn-act-1",
		ReviewRound:     1,
		ReviewerModel:   "gpt-5.4",
	})
	if err != nil || prep1.Action != review.ActionReview {
		t.Fatalf("prep1 = (%+v, %v)", prep1, err)
	}

	manSHA := seedValidBundle(t, store, "turn-act-1", review.CoverageReport{
		Status:         "complete",
		TargetFiles:    []string{"pkg/a.go"},
		InspectedFiles: []string{"pkg/a.go"},
	}, `{"summary":"clean","findings":[]}`)

	pub1, err := acts.VerifyAndPublishReview(ctx, review.VerifyAndPublishInput{
		Owner:               "jomcgi-org",
		Repo:                "homelab",
		PRNumber:            9003,
		ExpectedHeadSHA:     "head-active-1",
		TurnID:              "turn-act-1",
		BasisHash:           prep1.BasisHash,
		RulesDigest:         prep1.RulesDigest,
		InvariantBaseDigest: prep1.InvariantBaseDigest,
		ManifestSHA256:      manSHA,
		TargetFiles:         prep1.TargetFiles,
	})
	if err != nil {
		t.Fatalf("pub1: %v", err)
	}
	if pub1.Verdict != review.VerdictApproved || pub1.PublishedCheckRunID != 7001 || pub1.PublishedCommentID != 8001 || !pub1.CandidateSaved {
		t.Fatalf("unexpected pub1: %+v", pub1)
	}
	if len(writer.checkRuns) != 1 || writer.checkRuns[0].HeadSHA != "head-active-1" {
		t.Fatalf("check run not published on exact head: %+v", writer.checkRuns)
	}

	// Second PrepareReview on identical inputs hits candidate_review_v1 reuse!
	prep2, err := acts.PrepareReview(ctx, review.PrepareReviewInput{
		Owner:           "jomcgi-org",
		Repo:            "homelab",
		PRNumber:        9003,
		ExpectedHeadSHA: "head-active-1",
		TurnID:          "turn-act-2",
		ReviewRound:     2,
		ReviewerModel:   "gpt-5.4",
	})
	if err != nil || prep2.Action != review.ActionReuse || !prep2.CandidateReused {
		t.Fatalf("expected candidate reuse on identical basis, got (%+v, %v)", prep2, err)
	}
}

func TestBrokerTokenSourceAndHTTPClients(t *testing.T) {
	brokerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/github/reviewer-token" || r.URL.Query().Get("repository") != "jomcgi-org/homelab" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token":      "ghs_reviewer_tok",
			"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		})
	}))
	defer brokerSrv.Close()

	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghs_reviewer_tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/repos/jomcgi-org/homelab/pulls/55" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 55,
				"title":  "HTTP client test",
				"state":  "open",
				"user":   map[string]any{"login": "jomcgi", "type": "User"},
				"base":   map[string]any{"ref": "main", "sha": "b1"},
				"head":   map[string]any{"ref": "feat/x", "sha": "h1", "repo": map[string]any{"full_name": "jomcgi-org/homelab"}},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer ghSrv.Close()

	tokSrc := &review.BrokerTokenSource{BaseURL: brokerSrv.URL, HTTPClient: brokerSrv.Client()}
	ghClient := &review.HTTPGitHubClient{BaseURL: ghSrv.URL, Tokens: tokSrc, HTTPClient: ghSrv.Client()}

	pr, err := ghClient.GetPullRequest(context.Background(), "jomcgi-org", "homelab", 55)
	if err != nil || pr.HeadSHA != "h1" || pr.Author != "jomcgi" {
		t.Fatalf("GetPullRequest = (%+v, %v)", pr, err)
	}
}
