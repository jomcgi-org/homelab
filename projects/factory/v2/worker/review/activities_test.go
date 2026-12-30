package review_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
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
	checksBySHA map[string][]review.CheckRun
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

func (f *fakeGitHubReader) ListCheckRuns(_ context.Context, _, _, headSHA string) ([]review.CheckRun, error) {
	if f.checksBySHA != nil {
		if runs, ok := f.checksBySHA[headSHA]; ok {
			return runs, nil
		}
		return nil, nil
	}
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

func (s *strictZeroWriteSpy) PublishLineComments(_ context.Context, _, _ string, prNumber int, _ string, comments []review.LineComment) ([]review.LineCommentResult, error) {
	s.t.Fatalf("FORBIDDEN: PublishLineComments called in zero-write mode for PR #%d: %+v", prNumber, comments)
	return nil, nil
}

type recordingGitHubWriter struct {
	lineBroker
	checkRuns []review.CheckRunWrite
	comments  []review.CommentWrite
}

func (w *recordingGitHubWriter) CreateCheckRun(_ context.Context, _, _ string, req review.CheckRunWrite) (*review.CheckRun, error) {
	w.checkRuns = append(w.checkRuns, req)
	return &review.CheckRun{ID: 7000 + int64(len(w.checkRuns)), Name: req.Name, HeadSHA: req.HeadSHA, Status: req.Status, Conclusion: req.Conclusion}, nil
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
	if prep.Action != review.ActionReview || prep.BasisHash == "" || len(prep.StagedInputs) != 0 {
		t.Fatalf("unexpected PrepareReviewResult (must not stage inputs before ReserveGrant): %+v", prep)
	}
	if len(store.stagedInputs) != 0 {
		t.Fatalf("PrepareReview must not call PutInput before ReserveGrant, got %d staged inputs", len(store.stagedInputs))
	}
	// Verify PrepareReviewResult passes payloadguard (< 16 KiB, zero forbidden keys).
	if err := payloadguard.ValidateValues(nil, prep); err != nil {
		t.Fatalf("PrepareReviewResult failed payloadguard: %v", err)
	}

	stageIn := review.StageReviewInputsInput{
		Owner:           "jomcgi-org",
		Repo:            "homelab",
		PRNumber:        9001,
		ExpectedHeadSHA: "head-1",
		TurnID:          "turn-shadow-1",
	}
	staged, err := acts.StageReviewInputs(ctx, stageIn)
	if err != nil {
		t.Fatalf("StageReviewInputs: %v", err)
	}
	if staged.Superseded || staged.PromptInputName != "prompt.md" || len(staged.StagedInputs) != 1 {
		t.Fatalf("unexpected StageReviewInputsResult: %+v", staged)
	}
	// Verify staged prompt omits PR number/URL.
	stagedPrompt := string(store.stagedInputs["turn-shadow-1/prompt.md"])
	if strings.Contains(stagedPrompt, "9001") || strings.Contains(stagedPrompt, "/pull/") {
		t.Fatalf("staged prompt.md leaked PR number or URL: %s", stagedPrompt)
	}
	// Verify StageReviewInputs payloads are compact (< 2 KiB) and pass payloadguard.
	if err := payloadguard.ValidateValues(nil, stageIn, staged); err != nil {
		t.Fatalf("StageReviewInputs failed payloadguard: %v", err)
	}
	if rawIn, _ := json.Marshal(stageIn); len(rawIn) >= 2048 {
		t.Fatalf("StageReviewInputsInput too large: %d bytes", len(rawIn))
	}
	if rawOut, _ := json.Marshal(staged); len(rawOut) >= 2048 {
		t.Fatalf("StageReviewInputsResult too large: %d bytes", len(rawOut))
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
		ReviewerModel:       "gpt-5.4",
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
		ReviewerCLI:  "claude",
		ClaudeQuota:  shedFor{until: time.Now().Add(time.Hour)},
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
	if err != nil || prep1.Action != review.ActionReview || prep1.QuotaRetryAt.IsZero() {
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
		ReviewerModel:       "gpt-5.4",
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
	if len(writer.comments) != 1 || writer.comments[0].Marker != "<!-- factory-review-v2 -->" || !strings.HasPrefix(writer.comments[0].Body, writer.comments[0].Marker) {
		t.Fatalf("review comment must start with prefix marker: %+v", writer.comments)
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
	if err != nil || prep2.Action != review.ActionReuse || !prep2.CandidateReused || !prep2.QuotaRetryAt.IsZero() {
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

				"updated_at": "2026-12-23T01:02:03Z",
			})
			return
		}
		if r.URL.Path == "/repos/jomcgi-org/homelab/contents/down.md" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		http.NotFound(w, r)
	}))
	defer ghSrv.Close()

	tokSrc := &review.BrokerTokenSource{BaseURL: brokerSrv.URL, HTTPClient: brokerSrv.Client()}
	ghClient := &review.HTTPGitHubClient{BaseURL: ghSrv.URL, Tokens: tokSrc, HTTPClient: ghSrv.Client()}

	pr, err := ghClient.GetPullRequest(context.Background(), "jomcgi-org", "homelab", 55)
	if err != nil || pr.HeadSHA != "h1" || pr.Author != "jomcgi" || !pr.UpdatedAt.Equal(time.Date(2026, 12, 23, 1, 2, 3, 0, time.UTC)) {
		t.Fatalf("GetPullRequest = (%+v, %v)", pr, err)
	}
	// A file that is not there is an answer. An outage is none.
	for name, gone := range map[string]bool{"gone.md": true, "down.md": false} {
		if _, err := ghClient.GetFileContent(context.Background(), "jomcgi-org", "homelab", name, "main"); err == nil || errors.Is(err, conflict.ErrNotFound) != gone {
			t.Errorf("%s: got %v, want not found = %t", name, err, gone)
		}
	}
}

func TestPrepareReviewConfiguredRuntimeDefaultsAndStageSuperseded(t *testing.T) {
	reader := &fakeGitHubReader{
		pr: review.PullRequest{
			Number:    9010,
			Title:     "feat: runtime defaults",
			Body:      "Refs HOME-1",
			State:     "open",
			Author:    "jomcgi-factory[bot]",
			AuthorApp: "jomcgi-factory[bot]",
			BaseRef:   "main",
			BaseSHA:   "base-1",
			HeadRef:   "feat/defaults",
			HeadSHA:   "head-def-1",
			HeadRepo:  "jomcgi-org/homelab",
		},
		files:      []review.PullRequestFile{{Path: "pkg/b.go", Status: "modified", SHA: "blob-b"}},
		comparison: review.CommitComparison{MergeBase: "mb-1"},
		treeSHA:    "tree-def",
		fileData:   map[string][]byte{"AGENTS.md": []byte("rules")},
	}
	store := newFakeArtifactsStore()
	acts := &review.ReviewApplyActivities{
		GitHubReader:     reader,
		Artifacts:        store,
		ReviewerAtespace: "factory-r-homelab-review",
		ReviewerTemplate: "reviewer-v2-systrap-r4",
		ReviewerPool:     "reviewer-v2-systrap",
		ReviewerModel:    "gpt-5.4",
		ReviewerCLI:      "codex",
	}

	ctx := context.Background()
	// Empty runtime fields in PrepareReviewInput should fall back to configured defaults.
	prepDefault, err := acts.PrepareReview(ctx, review.PrepareReviewInput{
		Owner:           "jomcgi-org",
		Repo:            "homelab",
		PRNumber:        9010,
		ExpectedHeadSHA: "head-def-1",
		TurnID:          "turn-def-1",
		ReviewRound:     1,
	})
	if err != nil {
		t.Fatalf("PrepareReview(defaults): %v", err)
	}
	if prepDefault.ReviewerAtespace != "factory-r-homelab-review" ||
		prepDefault.ReviewerTemplate != "reviewer-v2-systrap-r4" ||
		prepDefault.ReviewerPool != "reviewer-v2-systrap" ||
		prepDefault.ReviewerModel != "gpt-5.4" ||
		prepDefault.ReviewerCLI != "codex" {
		t.Fatalf("expected configured defaults on PrepareReviewResult, got %+v", prepDefault)
	}
	if len(store.stagedInputs) != 0 {
		t.Fatalf("PrepareReview must not stage inputs before ReserveGrant")
	}

	// Explicit overrides on PrepareReviewInput win over configured defaults.
	prepOverride, err := acts.PrepareReview(ctx, review.PrepareReviewInput{
		Owner:            "jomcgi-org",
		Repo:             "homelab",
		PRNumber:         9010,
		ExpectedHeadSHA:  "head-def-1",
		TurnID:           "turn-def-2",
		ReviewRound:      1,
		ReviewerAtespace: "custom-atespace",
		ReviewerTemplate: "custom-template",
		PoolKey:          "custom-pool",
		ReviewerModel:    "claude-opus-4-6",
		ReviewerCLI:      "claude",
	})
	if err != nil {
		t.Fatalf("PrepareReview(override): %v", err)
	}
	if prepOverride.ReviewerAtespace != "custom-atespace" ||
		prepOverride.ReviewerTemplate != "custom-template" ||
		prepOverride.ReviewerPool != "custom-pool" ||
		prepOverride.ReviewerModel != "claude-opus-4-6" ||
		prepOverride.ReviewerCLI != "claude" {
		t.Fatalf("expected explicit overrides on PrepareReviewResult, got %+v", prepOverride)
	}
	if prepOverride.BasisHash == prepDefault.BasisHash {
		t.Fatalf("expected distinct basis_hash when reviewer model changes (%q)", prepOverride.BasisHash)
	}

	// StageReviewInputs aborts without calling PutInput if PR head moved.
	staged, err := acts.StageReviewInputs(ctx, review.StageReviewInputsInput{
		Owner:           "jomcgi-org",
		Repo:            "homelab",
		PRNumber:        9010,
		ExpectedHeadSHA: "head-stale",
		TurnID:          "turn-def-1",
	})
	if err != nil {
		t.Fatalf("StageReviewInputs(superseded): %v", err)
	}
	if !staged.Superseded || staged.HeadSHA != "head-def-1" {
		t.Fatalf("expected superseded StageReviewInputsResult, got %+v", staged)
	}
	if len(store.stagedInputs) != 0 {
		t.Fatalf("superseded StageReviewInputs must not stage prompt.md")
	}
}

func TestUpsertReviewCommentViaCommentProxy(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "sa.jwt")
	if err := os.WriteFile(tokenFile, []byte("sa-jwt-review-broker\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("find hit patches existing comment", func(t *testing.T) {
		var calls []string
		proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/github/reviewer-comments" {
				http.NotFound(w, r)
				return
			}
			if got := r.Header.Get("Authorization"); got != "Bearer sa-jwt-review-broker" {
				http.Error(w, "unauthorized: "+got, http.StatusUnauthorized)
				return
			}
			calls = append(calls, r.Method)
			switch r.Method {
			case http.MethodGet:
				q := r.URL.Query()
				if q.Get("repository") != "jomcgi-org/homelab" || q.Get("number") != "77" || q.Get("prefix") != "<!-- factory-review-v2 -->" {
					http.Error(w, "bad query: "+r.URL.RawQuery, http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"comment": map[string]any{
						"id":     4242,
						"author": "jomcgi-reviewer[bot]",
						"body":   "<!-- factory-review-v2 -->\nold body",
					},
					"complete": true,
				})
			case http.MethodPatch:
				var in struct {
					Repository string `json:"repository"`
					ID         int64  `json:"id"`
					Body       string `json:"body"`
				}
				dec := json.NewDecoder(r.Body)
				dec.DisallowUnknownFields()
				if err := dec.Decode(&in); err != nil {
					http.Error(w, "bad patch json: "+err.Error(), http.StatusBadRequest)
					return
				}
				if in.Repository != "jomcgi-org/homelab" || in.ID != 4242 || !strings.HasPrefix(in.Body, "<!-- factory-review-v2 -->") {
					http.Error(w, "unexpected patch payload", http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id":     4242,
					"author": "jomcgi-reviewer[bot]",
					"body":   in.Body,
				})
			default:
				http.Error(w, "unexpected method "+r.Method, http.StatusMethodNotAllowed)
			}
		}))
		defer proxySrv.Close()

		ghClient := &review.HTTPGitHubClient{
			BaseURL:                "http://127.0.0.1:1", // must never be dialed when CommentProxyURL is set
			CommentProxyURL:        proxySrv.URL + "/github/reviewer-comments",
			CommentProxyBearerFile: tokenFile,
			HTTPClient:             proxySrv.Client(),
		}

		id, err := ghClient.UpsertReviewComment(context.Background(), "jomcgi-org", "homelab", 77, review.CommentWrite{
			Marker: "<!-- factory-review-v2 -->",
			Body:   "<!-- factory-review-v2 -->\n### Approved (`abc1234`)\n\nClean.",
		})
		if err != nil {
			t.Fatalf("UpsertReviewComment(patch): %v", err)
		}
		if id != 4242 {
			t.Fatalf("got comment id %d, want 4242", id)
		}
		if strings.Join(calls, ",") != "GET,PATCH" {
			t.Fatalf("calls = %v, want [GET PATCH]", calls)
		}
	})

	t.Run("find miss creates new comment", func(t *testing.T) {
		var calls []string
		proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/github/reviewer-comments" {
				http.NotFound(w, r)
				return
			}
			if got := r.Header.Get("Authorization"); got != "Bearer sa-jwt-review-broker" {
				http.Error(w, "unauthorized: "+got, http.StatusUnauthorized)
				return
			}
			calls = append(calls, r.Method)
			switch r.Method {
			case http.MethodGet:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"comment":  nil,
					"complete": true,
				})
			case http.MethodPost:
				var in struct {
					Repository string `json:"repository"`
					Number     int    `json:"number"`
					Body       string `json:"body"`
				}
				dec := json.NewDecoder(r.Body)
				dec.DisallowUnknownFields()
				if err := dec.Decode(&in); err != nil {
					http.Error(w, "bad post json: "+err.Error(), http.StatusBadRequest)
					return
				}
				if in.Repository != "jomcgi-org/homelab" || in.Number != 78 || !strings.HasPrefix(in.Body, "<!-- factory-review-v2 -->") {
					http.Error(w, "unexpected post payload", http.StatusBadRequest)
					return
				}
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id":     5151,
					"author": "jomcgi-reviewer[bot]",
					"body":   in.Body,
				})
			default:
				http.Error(w, "unexpected method "+r.Method, http.StatusMethodNotAllowed)
			}
		}))
		defer proxySrv.Close()

		ghClient := &review.HTTPGitHubClient{
			BaseURL:                "http://127.0.0.1:1",
			CommentProxyURL:        proxySrv.URL + "/github/reviewer-comments",
			CommentProxyBearerFile: tokenFile,
			HTTPClient:             proxySrv.Client(),
		}

		id, err := ghClient.UpsertReviewComment(context.Background(), "jomcgi-org", "homelab", 78, review.CommentWrite{
			Marker: "<!-- factory-review-v2 -->",
			Body:   "<!-- factory-review-v2 -->\n### Approved (`def5678`)\n\nFirst comment.",
		})
		if err != nil {
			t.Fatalf("UpsertReviewComment(create): %v", err)
		}
		if id != 5151 {
			t.Fatalf("got comment id %d, want 5151", id)
		}
		if strings.Join(calls, ",") != "GET,POST" {
			t.Fatalf("calls = %v, want [GET POST]", calls)
		}
	})

	t.Run("incomplete lookup refuses duplicate create", func(t *testing.T) {
		var calls []string
		proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls = append(calls, r.Method)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"comment":  nil,
				"complete": false,
			})
		}))
		defer proxySrv.Close()

		ghClient := &review.HTTPGitHubClient{
			CommentProxyURL:        proxySrv.URL + "/github/reviewer-comments",
			CommentProxyBearerFile: tokenFile,
			HTTPClient:             proxySrv.Client(),
		}

		if _, err := ghClient.UpsertReviewComment(context.Background(), "jomcgi-org", "homelab", 79, review.CommentWrite{
			Marker: "<!-- factory-review-v2 -->",
			Body:   "<!-- factory-review-v2 -->\nbody",
		}); err == nil {
			t.Fatal("expected error when CommentProxy find returns complete=false")
		}
		if strings.Join(calls, ",") != "GET" {
			t.Fatalf("calls = %v, want [GET]", calls)
		}
	})

	t.Run("direct GitHub API fallback when CommentProxyURL is empty", func(t *testing.T) {
		var calls []string
		ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls = append(calls, r.Method+" "+r.URL.Path)
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/repos/jomcgi-org/homelab/issues/88/comments":
				_ = json.NewEncoder(w).Encode([]map[string]any{})
			case r.Method == http.MethodPost && r.URL.Path == "/repos/jomcgi-org/homelab/issues/88/comments":
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{"id": 9901})
			default:
				http.NotFound(w, r)
			}
		}))
		defer ghSrv.Close()

		ghClient := &review.HTTPGitHubClient{
			BaseURL:    ghSrv.URL,
			HTTPClient: ghSrv.Client(),
		}
		id, err := ghClient.UpsertReviewComment(context.Background(), "jomcgi-org", "homelab", 88, review.CommentWrite{
			Marker: "<!-- factory-review-v2 -->",
			Body:   "<!-- factory-review-v2 -->\nfallback",
		})
		if err != nil {
			t.Fatalf("UpsertReviewComment(direct fallback): %v", err)
		}
		if id != 9901 {
			t.Fatalf("got id %d, want 9901", id)
		}
		if len(calls) != 2 || calls[0] != "GET /repos/jomcgi-org/homelab/issues/88/comments" || calls[1] != "POST /repos/jomcgi-org/homelab/issues/88/comments" {
			t.Fatalf("unexpected direct GitHub calls: %v", calls)
		}
	})
}

func TestVerifyAndPublishReviewActiveIdempotentSkipsDuplicateWrites(t *testing.T) {
	headSHA := "abcdef1234567890abcdef1234567890abcdef12"
	reason := "Joe's approval by authorship: author jomcgi, 1 push, all by jomcgi."
	expectedCommentBody := "<!-- factory-review-v2 -->\n### Review skipped: author approves (`abcdef123456`)\n\n" + reason

	gh := &fakeGitHubReader{
		pr: review.PullRequest{
			Number:   99,
			State:    "open",
			Author:   "jomcgi",
			BaseRef:  "main",
			BaseSHA:  "1111111111111111111111111111111111111111",
			HeadRef:  "feat/idempotent",
			HeadSHA:  headSHA,
			HeadRepo: "jomcgi-org/homelab",
		},
		checks: []review.CheckRun{
			{
				ID:         77001,
				Name:       review.DefaultCheckName,
				HeadSHA:    headSHA,
				Status:     "completed",
				Conclusion: review.ConclusionSuccess,
				Title:      review.AuthorApprovedNote,
				Summary:    reason,
			},
		},
		comments: []review.Comment{
			{
				ID:   88002,
				Body: expectedCommentBody,
			},
		},
		comparison: review.CommitComparison{MergeBase: "1111111111111111111111111111111111111111"},
		treeSHA:    "2222222222222222222222222222222222222222",
	}

	acts := &review.ReviewApplyActivities{
		GitHubReader: gh,
		GitHubWriter: &strictZeroWriteSpy{t: t},
		Policy: review.GatePolicy{
			HumanApprovers:        []string{"jomcgi"},
			AuthorApprovedEnabled: true,
		},
	}

	res, err := acts.VerifyAndPublishReview(context.Background(), review.VerifyAndPublishInput{
		Owner:                "jomcgi-org",
		Repo:                 "homelab",
		PRNumber:             99,
		ExpectedHeadSHA:      headSHA,
		TurnID:               "turn-idempotent-1",
		ShadowMode:           false,
		AuthorApproved:       true,
		AuthorApprovedReason: reason,
	})
	if err != nil {
		t.Fatalf("VerifyAndPublishReview(idempotent): %v", err)
	}
	if res.PublishedCheckRunID != 77001 {
		t.Fatalf("PublishedCheckRunID = %d, want 77001", res.PublishedCheckRunID)
	}
	if res.PublishedCommentID != 88002 {
		t.Fatalf("PublishedCommentID = %d, want 88002", res.PublishedCommentID)
	}
}

func TestHTTPArtifactsStoreReviewWireContract(t *testing.T) {
	resultBlob := `{"turn_id":"turn-cand-1","role":"reviewer","cli":"claude","status":"succeeded","exit_code":0,"final_text":"{\"summary\":\"one bug\",\"findings\":[{\"id\":\"a.go:bug\",\"severity\":\"high\",\"path\":\"a.go\",\"line\":10,\"title\":\"nil deref\"}]}"}`
	var storedCand map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/review/shadow-diffs":
			var req struct {
				RepoKey         string          `json:"repo_key"`
				PRNumber        int             `json:"pr_number"`
				HeadSHA         string          `json:"head_sha"`
				V2Verdict       string          `json:"v2_verdict"`
				V2RoundClass    string          `json:"v2_round_class"`
				V2FindingsCount int             `json:"v2_findings_count"`
				V2BlockingCount int             `json:"v2_blocking_count"`
				V2GatesJSON     json.RawMessage `json:"v2_gates_json,omitempty"`
				V2MergeGroup    bool            `json:"v2_merge_group"`
				V1Verdict       string          `json:"v1_verdict,omitempty"`
				V1FindingsCount int             `json:"v1_findings_count,omitempty"`
				V1GatesJSON     json.RawMessage `json:"v1_gates_json,omitempty"`
				ParityOK        bool            `json:"parity_ok"`
				DiffSummary     string          `json:"diff_summary,omitempty"`
			}
			dec := json.NewDecoder(r.Body)
			dec.DisallowUnknownFields()
			if err := dec.Decode(&req); err != nil {
				http.Error(w, "strict shadow diff decode failed: "+err.Error(), http.StatusBadRequest)
				return
			}
			if req.RepoKey != "jomcgi-org/homelab" || req.PRNumber != 10281 || req.V2RoundClass == "" || !req.ParityOK {
				http.Error(w, "unexpected shadow diff payload", http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"diff_id": 42})

		case r.Method == http.MethodPut && r.URL.Path == "/internal/v1/review/candidates/basis-abc":
			var req struct {
				BasisHash        string `json:"basis_hash,omitempty"`
				RepoKey          string `json:"repo_key"`
				AuthorApp        string `json:"author_app"`
				Branch           string `json:"branch"`
				CommitSHA        string `json:"commit_sha"`
				TreeSHA          string `json:"tree_sha"`
				MergeBase        string `json:"merge_base"`
				RulesDigest      string `json:"rules_digest"`
				TurnID           string `json:"turn_id"`
				FindingsBlobKey  string `json:"findings_blob_key"`
				FindingsSHA256   string `json:"findings_sha256"`
				CoverageComplete bool   `json:"coverage_complete"`
				UnresolvedHold   bool   `json:"unresolved_hold"`
			}
			dec := json.NewDecoder(r.Body)
			dec.DisallowUnknownFields()
			if err := dec.Decode(&req); err != nil {
				http.Error(w, "strict candidate decode failed: "+err.Error(), http.StatusBadRequest)
				return
			}
			storedCand = map[string]any{
				"basis_hash":        req.BasisHash,
				"repo_key":          req.RepoKey,
				"author_app":        req.AuthorApp,
				"branch":            req.Branch,
				"commit_sha":        req.CommitSHA,
				"tree_sha":          req.TreeSHA,
				"merge_base":        req.MergeBase,
				"rules_digest":      req.RulesDigest,
				"turn_id":           req.TurnID,
				"findings_blob_key": req.FindingsBlobKey,
				"findings_sha256":   req.FindingsSHA256,
				"coverage_complete": req.CoverageComplete,
				"unresolved_hold":   req.UnresolvedHold,
			}
			_ = json.NewEncoder(w).Encode(storedCand)

		case r.Method == http.MethodGet && r.URL.Path == "/internal/v1/review/candidates/basis-abc":
			_ = json.NewEncoder(w).Encode(storedCand)

		case r.Method == http.MethodGet && r.URL.Path == "/internal/v1/turns/turn-cand-1/blobs/result.json":
			_, _ = w.Write([]byte(resultBlob))

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store := &review.HTTPArtifactsStore{
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	}

	diffID, err := store.RecordShadowDiff(context.Background(), review.ShadowDiffRecord{
		Repository:   "jomcgi-org/homelab",
		PRNumber:     10281,
		HeadSHA:      "8f4f948371260000000000000000000000000000",
		V1Verdict:    review.VerdictAuthorApproved,
		V2Verdict:    review.VerdictAuthorApproved,
		V1Conclusion: review.ConclusionSuccess,
		V2Conclusion: review.ConclusionSuccess,
		ParityMatch:  true,
		RecordedAt:   time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("RecordShadowDiff: %v", err)
	}
	if diffID != "42" {
		t.Fatalf("diffID = %q, want 42", diffID)
	}

	// Verify SaveCandidate + FetchCandidate strict wire contract & ValidateCandidateReuse round-trip.
	sum := sha256.Sum256([]byte(resultBlob))
	blobSHA := hex.EncodeToString(sum[:])
	if err := store.SaveCandidate(context.Background(), review.CandidateReview{
		CandidateID:      "turn-cand-1",
		BasisHash:        "basis-abc",
		Repository:       "jomcgi-org/homelab",
		AuthorApp:        "jomcgi-factory[bot]",
		Branch:           "factory/home-1",
		CommitSHA:        "aaaa1111",
		TreeSHA:          "bbbb2222",
		MergeBase:        "cccc3333",
		RulesDigest:      "rules-1",
		InvariantDigest:  "inv-1",
		CoverageStatus:   "complete",
		CoverageComplete: true,
		FindingsBlobKey:  "result.json",
		FindingsSHA256:   blobSHA,
	}); err != nil {
		t.Fatalf("SaveCandidate: %v", err)
	}
	fetched, found, err := store.FetchCandidate(context.Background(), "basis-abc")
	if err != nil || !found {
		t.Fatalf("FetchCandidate: found=%v err=%v", found, err)
	}
	ok, reason := review.ValidateCandidateReuse(fetched, review.ReuseExpectation{
		BasisHash:       "basis-abc",
		Repository:      "jomcgi-org/homelab",
		AuthorApp:       "jomcgi-factory[bot]",
		Branch:          "factory/home-1",
		CommitSHA:       "aaaa1111",
		TreeSHA:         "bbbb2222",
		MergeBase:       "cccc3333",
		RulesDigest:     "rules-1",
		InvariantDigest: "inv-1",
	})
	if !ok {
		t.Fatalf("ValidateCandidateReuse failed: %s", reason)
	}
	if len(fetched.Findings) != 1 || fetched.Findings[0].ID != "a.go:bug" {
		t.Fatalf("unexpected fetched findings: %+v", fetched.Findings)
	}
}

func TestStageReviewInputsStagesWorkspaceArchiveAndPatch(t *testing.T) {
	headSHA := "feedface1234567890abcdef1234567890abcdef"
	gh := &fakeGitHubReader{
		pr: review.PullRequest{
			Number:  55,
			State:   "open",
			Title:   "fix: sample",
			Body:    "sample body",
			BaseRef: "main",
			BaseSHA: "0000111122223333444455556666777788889999",
			HeadRef: "feat/sample",
			HeadSHA: headSHA,
		},
		files: []review.PullRequestFile{
			{Path: "pkg/foo.go", Status: "modified", Additions: 2, Deletions: 1, Patch: "@@ -1 +1 @@\n-old\n+new"},
			{Path: "pkg/old.go", Status: "removed", Deletions: 3, Patch: "@@ -1,3 +0,0 @@\n-gone"},
		},
		comparison: review.CommitComparison{MergeBase: "0000111122223333444455556666777788889999"},
		fileData: map[string][]byte{
			headSHA + ":pkg/foo.go": []byte("package pkg\nfunc New() {}\n"),
		},
	}

	staged := map[string][]byte{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/internal/v1/grants/turn-stage-ws/inputs/") {
			name := strings.TrimPrefix(r.URL.Path, "/internal/v1/grants/turn-stage-ws/inputs/")
			raw, _ := io.ReadAll(r.Body)
			staged[name] = raw
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"name": name})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	acts := &review.ReviewApplyActivities{
		GitHubReader: gh,
		Artifacts: &review.HTTPArtifactsStore{
			BaseURL:    srv.URL,
			HTTPClient: srv.Client(),
		},
	}

	res, err := acts.StageReviewInputs(context.Background(), review.StageReviewInputsInput{
		Owner:           "jomcgi-org",
		Repo:            "homelab",
		PRNumber:        55,
		ExpectedHeadSHA: headSHA,
		TurnID:          "turn-stage-ws",
	})
	if err != nil {
		t.Fatalf("StageReviewInputs: %v", err)
	}
	if len(res.StagedInputs) != 2 {
		t.Fatalf("StagedInputs = %+v, want prompt.md + untracked.tar.gz", res.StagedInputs)
	}
	if !strings.Contains(string(staged["prompt.md"]), "+new") || !strings.Contains(string(staged["prompt.md"]), "/workspace/<path>") {
		t.Fatalf("prompt.md missing unified diff or workspace instructions:\n%s", string(staged["prompt.md"]))
	}

	gz, err := gzip.NewReader(bytes.NewReader(staged["untracked.tar.gz"]))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	gotFiles := map[string]string{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar next: %v", err)
		}
		content, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("tar read: %v", err)
		}
		gotFiles[hdr.Name] = string(content)
	}
	if gotFiles["pkg/foo.go"] != "package pkg\nfunc New() {}\n" {
		t.Fatalf("staged pkg/foo.go = %q", gotFiles["pkg/foo.go"])
	}
	if _, exists := gotFiles["pkg/old.go"]; exists {
		t.Fatalf("removed file pkg/old.go should not be staged in workspace archive")
	}
	if !strings.Contains(gotFiles[".factory-review/pr.patch"], "diff --git a/pkg/foo.go b/pkg/foo.go") ||
		!strings.Contains(gotFiles[".factory-review/pr.patch"], "diff --git a/pkg/old.go b/pkg/old.go") {
		t.Fatalf("missing unified diffs in .factory-review/pr.patch:\n%s", gotFiles[".factory-review/pr.patch"])
	}
}

func TestVerifyAndPublishReviewMergeGroupCheckRun(t *testing.T) {
	const (
		prHeadSHA = "1111111111112222222222223333333333334444"
		mgHeadSHA = "a766689e00001111222233334444555566667777"
		baseSHA   = "0000000000000000000000000000000000000001"
	)

	makePR := func() review.PullRequest {
		return review.PullRequest{
			Number:    10293,
			Title:     "fix: merge group check",
			Body:      "Refs HOME-1728",
			State:     "open",
			Author:    "jomcgi-factory[bot]",
			AuthorApp: "jomcgi-factory[bot]",
			BaseRef:   "main",
			BaseSHA:   baseSHA,
			HeadRef:   "fix/merge-group",
			HeadSHA:   prHeadSHA,
			HeadRepo:  "jomcgi-org/homelab",
		}
	}

	t.Run("active mode posts factory review on both PR head and merge_group head", func(t *testing.T) {
		reader := &fakeGitHubReader{
			pr:    makePR(),
			files: []review.PullRequestFile{{Path: "pkg/a.go", Status: "modified", SHA: "blob-a"}},
			checksBySHA: map[string][]review.CheckRun{
				prHeadSHA: {
					{ID: 1, Name: "pr-checks", HeadSHA: prHeadSHA, Status: "completed", Conclusion: review.ConclusionSuccess},
				},
				mgHeadSHA: {},
			},
			comparison: review.CommitComparison{MergeBase: baseSHA},
			treeSHA:    "tree-1",
		}
		writer := &recordingGitHubWriter{}
		store := newFakeArtifactsStore()
		manSHA := seedValidBundle(t, store, "turn-mg-1", review.CoverageReport{
			Status:         "complete",
			TargetFiles:    []string{"pkg/a.go"},
			InspectedFiles: []string{"pkg/a.go"},
		}, `{"summary":"clean","findings":[]}`)

		acts := &review.ReviewApplyActivities{
			GitHubReader: reader,
			GitHubWriter: writer,
			Artifacts:    store,
			Policy: review.GatePolicy{
				RequiredChecks: []string{"pr-checks"},
			},
		}

		res, err := acts.VerifyAndPublishReview(context.Background(), review.VerifyAndPublishInput{
			Owner:           "jomcgi-org",
			Repo:            "homelab",
			PRNumber:        10293,
			ExpectedHeadSHA: prHeadSHA,
			TurnID:          "turn-mg-1",
			ShadowMode:      false,
			ManifestSHA256:  manSHA,
			MergeGroupHead:  mgHeadSHA,
		})
		if err != nil {
			t.Fatalf("VerifyAndPublishReview(merge_group): %v", err)
		}
		if res.Verdict != review.VerdictApproved || res.Conclusion != review.ConclusionSuccess {
			t.Fatalf("expected approved/success verdict, got %+v", res)
		}
		if res.PublishedCheckRunID != 7001 || res.PublishedMergeGroupCheckRunID != 7002 {
			t.Fatalf("expected PR check run 7001 and merge-group check run 7002, got %+v", res)
		}
		if len(writer.checkRuns) != 2 {
			t.Fatalf("got %d check runs, want 2: %+v", len(writer.checkRuns), writer.checkRuns)
		}
		prRun := writer.checkRuns[0]
		if prRun.HeadSHA != prHeadSHA || prRun.Name != review.DefaultCheckName || prRun.Conclusion != review.ConclusionSuccess {
			t.Fatalf("unexpected PR check run: %+v", prRun)
		}
		mgRun := writer.checkRuns[1]
		wantSummary := "This merge group commit adds PR #10293, whose head 111111111111 passed `factory review`."
		wantExternalID := "jomcgi-org/homelab#10293@merge-group:" + mgHeadSHA
		if mgRun.HeadSHA != mgHeadSHA ||
			mgRun.Name != review.DefaultCheckName ||
			mgRun.Status != "completed" ||
			mgRun.Conclusion != review.ConclusionSuccess ||
			mgRun.Title != "Reviewed in the queued PR" ||
			mgRun.Summary != wantSummary ||
			mgRun.ExternalID != wantExternalID {
			t.Fatalf("unexpected merge-group check run: %+v", mgRun)
		}
		if err := payloadguard.ValidateValues(nil, res); err != nil {
			t.Fatalf("VerifyAndPublishResult failed payloadguard: %v", err)
		}
	})

	t.Run("idempotent dedupe skips duplicate merge_group check run on repeat webhook", func(t *testing.T) {
		reason := "Joe's approval by authorship: author jomcgi, 1 push, all by jomcgi."
		commentBody := "<!-- factory-review-v2 -->\n### Review skipped: author approves (`111111111111`)\n\n" + reason
		mgSummary := "This merge group commit adds PR #10293, whose head 111111111111 passed `factory review`."

		reader := &fakeGitHubReader{
			pr:    makePR(),
			files: []review.PullRequestFile{{Path: "pkg/a.go", Status: "modified", SHA: "blob-a"}},
			checksBySHA: map[string][]review.CheckRun{
				prHeadSHA: {
					{
						ID:         501,
						Name:       review.DefaultCheckName,
						HeadSHA:    prHeadSHA,
						Status:     "completed",
						Conclusion: review.ConclusionSuccess,
						Title:      review.AuthorApprovedNote,
						Summary:    reason,
					},
				},
				mgHeadSHA: {
					{
						ID:         602,
						Name:       review.DefaultCheckName,
						HeadSHA:    mgHeadSHA,
						Status:     "completed",
						Conclusion: review.ConclusionSuccess,
						Title:      "Reviewed in the queued PR",
						Summary:    mgSummary,
					},
				},
			},
			comments:   []review.Comment{{ID: 703, Body: commentBody}},
			comparison: review.CommitComparison{MergeBase: baseSHA},
			treeSHA:    "tree-1",
		}

		acts := &review.ReviewApplyActivities{
			GitHubReader: reader,
			GitHubWriter: &strictZeroWriteSpy{t: t}, // MUST NOT write duplicates!
			Policy: review.GatePolicy{
				HumanApprovers:        []string{"jomcgi"},
				AuthorApprovedEnabled: true,
			},
		}

		res, err := acts.VerifyAndPublishReview(context.Background(), review.VerifyAndPublishInput{
			Owner:                "jomcgi-org",
			Repo:                 "homelab",
			PRNumber:             10293,
			ExpectedHeadSHA:      prHeadSHA,
			TurnID:               "turn-mg-dedupe",
			ShadowMode:           false,
			AuthorApproved:       true,
			AuthorApprovedReason: reason,
			MergeGroupHead:       mgHeadSHA,
		})
		if err != nil {
			t.Fatalf("VerifyAndPublishReview(dedupe): %v", err)
		}
		if res.PublishedCheckRunID != 501 || res.PublishedMergeGroupCheckRunID != 602 || res.PublishedCommentID != 703 {
			t.Fatalf("expected deduped IDs (501, 602, 703), got %+v", res)
		}
	})

	t.Run("failure verdict posts failure on merge_group commit", func(t *testing.T) {
		reader := &fakeGitHubReader{
			pr:    makePR(),
			files: []review.PullRequestFile{{Path: "pkg/a.go", Status: "modified", SHA: "blob-a"}},
			checksBySHA: map[string][]review.CheckRun{
				prHeadSHA: {
					{ID: 1, Name: "pr-checks", HeadSHA: prHeadSHA, Status: "completed", Conclusion: review.ConclusionSuccess},
				},
				mgHeadSHA: {},
			},
			comparison: review.CommitComparison{MergeBase: baseSHA},
			treeSHA:    "tree-1",
		}
		writer := &recordingGitHubWriter{}
		store := newFakeArtifactsStore()
		manSHA := seedValidBundle(t, store, "turn-mg-fail", review.CoverageReport{
			Status:         "complete",
			TargetFiles:    []string{"pkg/a.go"},
			InspectedFiles: []string{"pkg/a.go"},
		}, `{"summary":"bug found","findings":[{"id":"pkg/a.go:nil","severity":"high","path":"pkg/a.go","line":5,"title":"nil deref"}]}`)

		acts := &review.ReviewApplyActivities{
			GitHubReader: reader,
			GitHubWriter: writer,
			Artifacts:    store,
			Policy: review.GatePolicy{
				RequiredChecks: []string{"pr-checks"},
			},
		}

		res, err := acts.VerifyAndPublishReview(context.Background(), review.VerifyAndPublishInput{
			Owner:           "jomcgi-org",
			Repo:            "homelab",
			PRNumber:        10293,
			ExpectedHeadSHA: prHeadSHA,
			TurnID:          "turn-mg-fail",
			ShadowMode:      false,
			ManifestSHA256:  manSHA,
			MergeGroupHead:  mgHeadSHA,
		})
		if err != nil {
			t.Fatalf("VerifyAndPublishReview(failure): %v", err)
		}
		if res.Verdict != review.VerdictChangesRequested || res.Conclusion != review.ConclusionFailure {
			t.Fatalf("expected changes_requested/failure, got %+v", res)
		}
		if len(writer.checkRuns) != 2 {
			t.Fatalf("got %d check runs, want 2", len(writer.checkRuns))
		}
		mgRun := writer.checkRuns[1]
		wantSummary := "PR #10293's head 111111111111 has no passing `factory review`, so this merge group cannot merge."
		if mgRun.HeadSHA != mgHeadSHA ||
			mgRun.Conclusion != review.ConclusionFailure ||
			mgRun.Title != "Queued PR not reviewed" ||
			mgRun.Summary != wantSummary {
			t.Fatalf("unexpected failing merge-group check run: %+v", mgRun)
		}
	})

	t.Run("previously passing merge_group posts failure when queued PR no longer passes", func(t *testing.T) {
		reader := &fakeGitHubReader{
			pr:    makePR(),
			files: []review.PullRequestFile{{Path: "pkg/a.go", Status: "modified", SHA: "blob-a"}},
			checksBySHA: map[string][]review.CheckRun{
				prHeadSHA: {}, // required check missing -> waiting_ci (failure)
				mgHeadSHA: {
					{
						ID:         901,
						Name:       review.DefaultCheckName,
						HeadSHA:    mgHeadSHA,
						Status:     "completed",
						Conclusion: review.ConclusionSuccess,
						Title:      "Reviewed in the queued PR",
						Summary:    "This merge group commit adds PR #10293, whose head 111111111111 passed `factory review`.",
					},
				},
			},
			comparison: review.CommitComparison{MergeBase: baseSHA},
			treeSHA:    "tree-1",
		}
		writer := &recordingGitHubWriter{}
		store := newFakeArtifactsStore()
		manSHA := seedValidBundle(t, store, "turn-mg-regress", review.CoverageReport{
			Status:         "complete",
			TargetFiles:    []string{"pkg/a.go"},
			InspectedFiles: []string{"pkg/a.go"},
		}, `{"summary":"clean","findings":[]}`)

		acts := &review.ReviewApplyActivities{
			GitHubReader: reader,
			GitHubWriter: writer,
			Artifacts:    store,
			Policy: review.GatePolicy{
				RequiredChecks: []string{"pr-checks"},
			},
		}

		res, err := acts.VerifyAndPublishReview(context.Background(), review.VerifyAndPublishInput{
			Owner:           "jomcgi-org",
			Repo:            "homelab",
			PRNumber:        10293,
			ExpectedHeadSHA: prHeadSHA,
			TurnID:          "turn-mg-regress",
			ShadowMode:      false,
			ManifestSHA256:  manSHA,
			MergeGroupHead:  mgHeadSHA,
		})
		if err != nil {
			t.Fatalf("VerifyAndPublishReview(regression): %v", err)
		}
		if res.Conclusion != review.ConclusionFailure {
			t.Fatalf("expected failure conclusion, got %+v", res)
		}
		if len(writer.checkRuns) != 2 {
			t.Fatalf("got %d check runs, want 2", len(writer.checkRuns))
		}
		mgRun := writer.checkRuns[1]
		wantSummary := "PR #10293's head 111111111111 no longer passes `factory review` (a hold or a newer review), so this merge group cannot merge."
		if mgRun.HeadSHA != mgHeadSHA ||
			mgRun.Conclusion != review.ConclusionFailure ||
			mgRun.Title != "Queued PR no longer passes" ||
			mgRun.Summary != wantSummary {
			t.Fatalf("unexpected regression merge-group check run: %+v", mgRun)
		}
	})

	t.Run("shadow mode posts zero check runs even when merge_group is active", func(t *testing.T) {
		reader := &fakeGitHubReader{
			pr:    makePR(),
			files: []review.PullRequestFile{{Path: "pkg/a.go", Status: "modified", SHA: "blob-a"}},
			checksBySHA: map[string][]review.CheckRun{
				prHeadSHA: {
					{ID: 1, Name: "pr-checks", HeadSHA: prHeadSHA, Status: "completed", Conclusion: review.ConclusionSuccess},
					{ID: 2, Name: review.DefaultCheckName, HeadSHA: prHeadSHA, Status: "completed", Conclusion: review.ConclusionSuccess, Title: "No blocking findings"},
				},
				mgHeadSHA: {},
			},
			comparison: review.CommitComparison{MergeBase: baseSHA},
			treeSHA:    "tree-1",
		}
		store := newFakeArtifactsStore()
		manSHA := seedValidBundle(t, store, "turn-mg-shadow", review.CoverageReport{
			Status:         "complete",
			TargetFiles:    []string{"pkg/a.go"},
			InspectedFiles: []string{"pkg/a.go"},
		}, `{"summary":"clean","findings":[]}`)

		acts := &review.ReviewApplyActivities{
			GitHubReader:      reader,
			GitHubWriter:      &strictZeroWriteSpy{t: t}, // MUST NEVER write in shadow mode!
			Artifacts:         store,
			DefaultShadowMode: true,
			Policy: review.GatePolicy{
				RequiredChecks: []string{"pr-checks"},
			},
		}

		res, err := acts.VerifyAndPublishReview(context.Background(), review.VerifyAndPublishInput{
			Owner:           "jomcgi-org",
			Repo:            "homelab",
			PRNumber:        10293,
			ExpectedHeadSHA: prHeadSHA,
			TurnID:          "turn-mg-shadow",
			ShadowMode:      true,
			ManifestSHA256:  manSHA,
			MergeGroupHead:  mgHeadSHA,
		})
		if err != nil {
			t.Fatalf("VerifyAndPublishReview(shadow merge_group): %v", err)
		}
		if !res.ShadowMode || res.Verdict != review.VerdictApproved || res.Conclusion != review.ConclusionSuccess {
			t.Fatalf("expected shadow approved/success without merge-group head-mismatch, got %+v", res)
		}
		if res.PublishedCheckRunID != 0 || res.PublishedMergeGroupCheckRunID != 0 || res.PublishedCommentID != 0 {
			t.Fatalf("shadow mode must publish zero GitHub IDs, got %+v", res)
		}
		if len(store.shadowDiffs) != 1 || !store.shadowDiffs[0].MergeGroupActive || !store.shadowDiffs[0].ParityMatch {
			t.Fatalf("expected 1 shadow diff with MergeGroupActive=true and ParityMatch=true, got %+v", store.shadowDiffs)
		}
	})
}

type spyModelVerifier struct {
	gotReqs []review.ModelVerifyRequest
}

func (s *spyModelVerifier) Verify(_ context.Context, req review.ModelVerifyRequest) (*review.ModelVerifyReceipt, error) {
	s.gotReqs = append(s.gotReqs, req)
	return &review.ModelVerifyReceipt{
		Head:   req.Head,
		Mode:   req.Mode,
		Config: req.Config,
		Status: "complete",
	}, nil
}

func TestVerifyAndPublishReviewPopulatesModelVerifierBlobs(t *testing.T) {
	const headSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	reader := &fakeGitHubReader{
		pr: review.PullRequest{
			Number:  10400,
			State:   "open",
			BaseRef: "main",
			BaseSHA: "base-1",
			HeadRef: "feat/model",
			HeadSHA: headSHA,
		},
		files: []review.PullRequestFile{
			{Path: "projects/factory/connector/specs/work_item_writer.tla", Status: "modified"},
		},
		treeSHA:    "tree-1",
		comparison: review.CommitComparison{MergeBase: "base-1"},
		checks: []review.CheckRun{
			{Name: "pr-checks", HeadSHA: headSHA, Status: "completed", Conclusion: "success"},
		},
		fileData: map[string][]byte{
			headSHA + ":projects/factory/connector/specs/work_item_writer.tla": []byte("---- MODULE work_item_writer ----\n===="),
			headSHA + ":projects/factory/connector/specs/work_item_writer.cfg": []byte("INIT Init\nNEXT Next\n"),
		},
	}
	store := newFakeArtifactsStore()
	reportJSON := fmt.Sprintf(`{"summary":"ok","findings":[],"model_runs":[{"head":%q,"mode":"check","config":"work_item_writer.cfg","status":"complete"}]}`, headSHA)
	manSHA := seedValidBundle(t, store, "turn-model-1", review.CoverageReport{
		Status:         "complete",
		TargetFiles:    []string{"projects/factory/connector/specs/work_item_writer.tla"},
		InspectedFiles: []string{"projects/factory/connector/specs/work_item_writer.tla"},
	}, reportJSON)

	spy := &spyModelVerifier{}
	acts := &review.ReviewApplyActivities{
		GitHubReader:  reader,
		GitHubWriter:  &recordingGitHubWriter{},
		Artifacts:     store,
		ModelVerifier: spy,
		Policy:        review.GatePolicy{RequiredChecks: []string{"pr-checks"}},
	}
	res, err := acts.VerifyAndPublishReview(context.Background(), review.VerifyAndPublishInput{
		Owner:           "jomcgi-org",
		Repo:            "homelab",
		PRNumber:        10400,
		ExpectedHeadSHA: headSHA,
		TurnID:          "turn-model-1",
		ManifestSHA256:  manSHA,
	})
	if err != nil {
		t.Fatalf("VerifyAndPublishReview: %v", err)
	}
	if !res.ModelVerifierPassed || len(spy.gotReqs) != 1 {
		t.Fatalf("expected ModelVerifierPassed=true with 1 verify call, got res=%+v reqs=%d", res, len(spy.gotReqs))
	}
	gotBlobs := spy.gotReqs[0].Blobs
	if len(gotBlobs["work_item_writer.tla"]) == 0 || len(gotBlobs["work_item_writer.cfg"]) == 0 {
		t.Fatalf("ModelVerifyRequest.Blobs missing expected TLA/CFG blobs: %+v", gotBlobs)
	}
}

func TestHTTPGitHubClientPagination(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/jomcgi-org/homelab/pulls/77/files" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("page") == "2" {
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"filename": "b.go", "status": "modified", "sha": "sha-b"},
			})
			return
		}
		w.Header().Set("Link", fmt.Sprintf(`<%s/repos/jomcgi-org/homelab/pulls/77/files?per_page=100&page=2>; rel="next"`, srv.URL))
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"filename": "a.go", "status": "added", "sha": "sha-a"},
		})
	}))
	defer srv.Close()

	client := &review.HTTPGitHubClient{BaseURL: srv.URL, HTTPClient: srv.Client()}
	files, err := client.ListPullRequestFiles(context.Background(), "jomcgi-org", "homelab", 77)
	if err != nil {
		t.Fatalf("ListPullRequestFiles: %v", err)
	}
	if len(files) != 2 || files[0].Path != "a.go" || files[1].Path != "b.go" {
		t.Fatalf("paginated files = %+v, want [a.go, b.go]", files)
	}
}

func TestPrepareReviewNo64FileCap(t *testing.T) {
	const headSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	files := make([]review.PullRequestFile, 0, 80)
	for i := 0; i < 80; i++ {
		files = append(files, review.PullRequestFile{
			Path:   fmt.Sprintf("pkg/file_%03d.go", i),
			Status: "modified",
		})
	}
	reader := &fakeGitHubReader{
		pr: review.PullRequest{
			Number:  10401,
			State:   "open",
			BaseRef: "main",
			BaseSHA: "base-1",
			HeadRef: "feat/many-files",
			HeadSHA: headSHA,
		},
		files:      files,
		treeSHA:    "tree-many",
		comparison: review.CommitComparison{MergeBase: "base-1"},
	}
	acts := &review.ReviewApplyActivities{
		GitHubReader: reader,
		Artifacts:    newFakeArtifactsStore(),
	}
	res, err := acts.PrepareReview(context.Background(), review.PrepareReviewInput{
		Owner:           "jomcgi-org",
		Repo:            "homelab",
		PRNumber:        10401,
		ExpectedHeadSHA: headSHA,
		TurnID:          "turn-many-1",
	})
	if err != nil {
		t.Fatalf("PrepareReview: %v", err)
	}
	if len(res.TargetFiles) != 80 {
		t.Fatalf("len(TargetFiles) = %d, want 80 (no silent 64-file truncation)", len(res.TargetFiles))
	}
}

// countsAuthorship counts the reads of the evidence of an authorship.
type countsAuthorship struct {
	review.GitHubReader
	reads int
}

func (c *countsAuthorship) ListPullRequestCommits(ctx context.Context, owner, repo string, number int, headSHA string) ([]review.Commit, error) {
	c.reads++
	return c.GitHubReader.ListPullRequestCommits(ctx, owner, repo, number, headSHA)
}

func (c *countsAuthorship) ListHeadRefActivity(ctx context.Context, owner, repo, headRef string) ([]review.RefActivity, error) {
	c.reads++
	return c.GitHubReader.ListHeadRefActivity(ctx, owner, repo, headRef)
}

// joesGatedPR is a PR that Joe wrote and pushed. It changes a gated file.
func joesGatedPR() *fakeGitHubReader {
	gh := onePR()
	gh.pr.Author, gh.pr.AuthorApp = "jomcgi", ""
	gh.files = []review.PullRequestFile{{Path: "REVIEW.md", Status: "modified", SHA: "blob-r"}}
	gh.commits = []review.Commit{{SHA: "head", AuthorEmail: "noreply@anthropic.com"}}
	gh.refActivity = []review.RefActivity{{Ref: "refs/heads/factory/home-1", Type: "branch_creation", ActorLogin: "jomcgi", After: "head"}}
	return gh
}

// gatedReviewerOf reviews each PR, also one of Joe: authorApproved is off.
func gatedReviewerOf(gh review.GitHubReader, store review.ArtifactsStore) (*review.ReviewApplyActivities, *recordingGitHubWriter) {
	acts, writer := reviewerOf(gh, store)
	acts.Policy.HumanGatePaths = []string{"REVIEW.md"}
	acts.Policy.HumanGateLabels = []string{"hold"}
	return acts, writer
}

// With authorApproved off, Joe's authorship clears a gate and skips no review. The
// review reads the authorship of each PR of Joe, and of no other PR.
func TestPrepareReviewWithoutAuthorApproved(t *testing.T) {
	for name, tc := range map[string]struct {
		change  func(*fakeGitHubReader)
		enabled bool
		reads   int
		needed  bool
		cleared bool
		action  string
	}{
		"Joe's gated PR": {reads: 2, needed: true, cleared: true, action: review.ActionReview},
		"Joe's PR without a gate": {
			change: func(gh *fakeGitHubReader) { gh.files[0].Path = "a.go" }, reads: 2, action: review.ActionReview,
		},
		"Joe approved the head": {
			change: func(gh *fakeGitHubReader) {
				gh.reviews = []review.PullRequestReview{{Author: "jomcgi", State: "APPROVED", CommitSHA: "head"}}
			}, reads: 2, needed: true, cleared: true, action: review.ActionReview,
		},
		"a gated PR of the factory": {
			change: func(gh *fakeGitHubReader) { gh.pr.Author = "jomcgi-factory[bot]" }, needed: true, action: review.ActionReview,
		},
		"a PR of the factory without a gate": {
			change: func(gh *fakeGitHubReader) { gh.pr.Author, gh.files[0].Path = "jomcgi-factory[bot]", "a.go" }, action: review.ActionReview,
		},
		"a PR of the factory with authorApproved on": {
			change: func(gh *fakeGitHubReader) { gh.pr.Author = "jomcgi-factory[bot]" }, enabled: true, needed: true, action: review.ActionReview,
		},
		"a Renovate branch": {
			change: func(gh *fakeGitHubReader) { gh.pr.HeadRef = "renovate/go" }, needed: true, action: review.ActionReview,
		},
		"a fork": {
			change: func(gh *fakeGitHubReader) { gh.pr.HeadRepo = "fork/r" }, needed: true, action: review.ActionReview,
		},
		"another PR has the head": {
			change: func(gh *fakeGitHubReader) { gh.openPRs = []int{7, 8} }, needed: true, action: review.ActionReview,
		},
		"a hold": {
			change: func(gh *fakeGitHubReader) { gh.pr.Labels = []string{"hold"} }, needed: true, action: review.ActionReview,
		},
		"a push of the factory": {
			change: func(gh *fakeGitHubReader) { gh.refActivity[0].ActorLogin = "jomcgi-factory[bot]" }, reads: 2, needed: true, action: review.ActionReview,
		},
		"authorApproved is on": {enabled: true, reads: 2, needed: true, cleared: true, action: review.ActionAuthorApproved},
	} {
		t.Run(name, func(t *testing.T) {
			pr := joesGatedPR()
			if tc.change != nil {
				tc.change(pr)
			}
			gh := &countsAuthorship{GitHubReader: pr}
			acts, _ := gatedReviewerOf(gh, newFakeArtifactsStore())
			acts.Policy.AuthorApprovedEnabled = tc.enabled
			prep, err := acts.PrepareReview(context.Background(), review.PrepareReviewInput{Owner: "o", Repo: "r", PRNumber: 7, TurnID: "t"})
			if err != nil {
				t.Fatal(err)
			}
			if prep.Action != tc.action || prep.HumanGateNeeded != tc.needed || prep.HumanGateCleared != tc.cleared {
				t.Errorf("got %s, gate needed = %t, cleared = %t, want %s, %t, %t",
					prep.Action, prep.HumanGateNeeded, prep.HumanGateCleared, tc.action, tc.needed, tc.cleared)
			}
			if skips := tc.action == review.ActionAuthorApproved; prep.AuthorApproved != skips || (prep.AuthorApprovedReason != "") != skips {
				t.Errorf("got authorApproved = %t, %q", prep.AuthorApproved, prep.AuthorApprovedReason)
			}
			if gh.reads != tc.reads {
				t.Errorf("read the authorship %d times, want %d", gh.reads, tc.reads)
			}
		})
	}
}

// The publish reads the authorship of the head again: the turn can take hours.
func TestPublishReadsTheAuthorshipAgain(t *testing.T) {
	const (
		clean    = `{"summary":"clean","findings":[]}`
		defect   = `{"summary":"a bug","findings":[{"id":"REVIEW.md:bug","severity":"high","path":"REVIEW.md","title":"a bug"}]}`
		approved = "Human gate cleared by authorship"
		waits    = "Waiting for human approval on this exact head"
		outage   = "outage"
	)
	for name, tc := range map[string]struct {
		change func(*fakeGitHubReader)
		report string
		read   string // the read that GitHub answers with status
		status int
		want   string // a verdict, or outage
		title  string
	}{
		"a clean review": {report: clean, want: review.VerdictApproved, title: approved},
		"a finding":      {report: defect, want: review.VerdictChangesRequested, title: "1 blocking finding(s)"},
		"CI is pending": {
			change: func(gh *fakeGitHubReader) { gh.checks = nil }, report: clean, want: review.VerdictWaitingCI, title: "Waiting for required checks",
		},
		"a push of the factory": {
			change: func(gh *fakeGitHubReader) {
				gh.refActivity = append([]review.RefActivity{{
					Ref: "refs/heads/factory/home-1", Type: "push", ActorLogin: "jomcgi-factory[bot]", Before: "old", After: "head",
				}}, review.RefActivity{Ref: "refs/heads/factory/home-1", Type: "branch_creation", ActorLogin: "jomcgi", After: "old"})
			}, report: clean, want: review.VerdictWaitingHumanGate, title: waits,
		},
		"a commit of Renovate": {
			change: func(gh *fakeGitHubReader) { gh.commits[0].AuthorEmail = "renovate@whitesourcesoftware.com" },
			report: clean, want: review.VerdictWaitingHumanGate, title: waits,
		},
		"a commit of the configured Renovate": {
			change: func(gh *fakeGitHubReader) {
				gh.fileData["main:renovate.json"] = []byte(`{"gitAuthor": "Bot <bot@example.com>"}`)
				gh.commits[0].AuthorEmail = "bot@example.com"
			}, report: clean, want: review.VerdictWaitingHumanGate, title: waits,
		},
		"a hold": {
			change: func(gh *fakeGitHubReader) { gh.pr.Labels = []string{"hold"} }, report: clean, want: review.VerdictWaitingHumanGate, title: waits,
		},
		"another PR has the head": {
			change: func(gh *fakeGitHubReader) { gh.openPRs = []int{7, 8} }, report: clean, want: review.VerdictWaitingHumanGate, title: waits,
		},
		"a gated PR of the factory": {
			change: func(gh *fakeGitHubReader) { gh.pr.Author = "jomcgi-factory[bot]" }, report: clean, want: review.VerdictWaitingHumanGate, title: waits,
		},
		"a model human-gate finding clears by authorship": {
			report: `{"summary":"gated edit","findings":[{"id":"REVIEW.md:human-gate","severity":"high","path":"REVIEW.md","line":1,"title":"Changes REVIEW.md"}]}`,
			want:   review.VerdictApproved, title: "Human gate cleared by authorship",
		},
		"a model human-gate finding on a factory PR waits for approval": {
			change: func(gh *fakeGitHubReader) { gh.pr.Author = "jomcgi-factory[bot]" },
			report: `{"summary":"gated edit","findings":[{"id":"REVIEW.md:human-gate","severity":"high","path":"REVIEW.md","line":1,"title":"Changes REVIEW.md"}]}`,
			want:   review.VerdictWaitingHumanGate, title: waits,
		},
		"a model human-gate finding plus a defect still blocks": {
			report: `{"summary":"gated with bug","findings":[{"id":"REVIEW.md:human-gate","severity":"high","path":"REVIEW.md","line":1,"title":"Changes REVIEW.md"},{"id":"REVIEW.md:correctness","severity":"high","path":"REVIEW.md","line":2,"title":"broken"}]}`,
			want:   review.VerdictChangesRequested, title: "1 blocking finding(s)",
		},
		"the pushes have an outage":       {report: clean, read: "activity", status: http.StatusBadGateway, want: outage},
		"the commits have an outage":      {report: clean, read: "commits", status: http.StatusBadGateway, want: outage},
		"GitHub does not have the pushes": {report: clean, read: "activity", status: http.StatusNotFound, want: review.VerdictWaitingHumanGate, title: waits},
		"GitHub refuses the commits":      {report: clean, read: "commits", status: http.StatusUnprocessableEntity, want: review.VerdictWaitingHumanGate, title: waits},
	} {
		t.Run(name, func(t *testing.T) {
			gh, store := joesGatedPR(), newFakeArtifactsStore()
			if tc.change != nil {
				tc.change(gh)
			}
			acts, writer := gatedReviewerOf(failsRead{gh, tc.read, tc.status}, store)
			pub, err := acts.VerifyAndPublishReview(context.Background(), publishOf("t", seedValidBundle(t, store, "t", readAll("REVIEW.md"), tc.report)))
			if tc.want == outage {
				if err == nil || errors.Is(err, conflict.ErrRefused) || len(writer.checkRuns)+len(writer.comments) > 0 {
					t.Fatalf("got %+v, %v and %d checks, want an error and no check", pub, err, len(writer.checkRuns))
				}
				return
			}
			if err != nil || len(writer.checkRuns) != 1 {
				t.Fatalf("got %+v, %v and %d checks, want one check", pub, err, len(writer.checkRuns))
			}
			run, conclusion := writer.checkRuns[0], review.ConclusionFailure
			if tc.want == review.VerdictApproved {
				conclusion = review.ConclusionSuccess
				if !strings.Contains(run.Summary, "author jomcgi, 1 push, all by jomcgi") {
					t.Errorf("the check says %q", run.Summary)
				}
			}
			if pub.Verdict != tc.want || run.Conclusion != conclusion || run.Title != tc.title {
				t.Errorf("published %s with %s: %q, want %s with %s: %q", pub.Verdict, run.Conclusion, run.Title, tc.want, conclusion, tc.title)
			}
		})
	}
}

// A Renovate PR changes a workflow and the model reports the gate with the path
// in the ID. Joe's approval of the exact head clears it, as PR #11093 needed.
func TestApprovalClearsTheModelGateFinding(t *testing.T) {
	const (
		workflow = ".github/workflows/pr-checks.yml"
		report   = `{"summary":"gated","findings":[{"id":"` + workflow + `:human-gate","severity":"%s","path":"` + workflow + `","line":1,"title":"Gated path changed"}]}`
	)
	for name, tc := range map[string]struct {
		severity string
		paths    []string
	}{
		"a gated path":                 {review.SeverityHigh, []string{".github/**"}},
		"only the finding":             {review.SeverityHigh, nil},
		"only a finding at low":        {review.SeverityLow, nil},
		"a gated path, finding at low": {review.SeverityLow, []string{".github/**"}},
	} {
		t.Run(name, func(t *testing.T) {
			gh, store := onePR(), newFakeArtifactsStore()
			gh.pr.Author, gh.pr.AuthorApp = "jomcgi-factory-renovate[bot]", "jomcgi-factory-renovate[bot]"
			gh.files = []review.PullRequestFile{{Path: workflow, Status: "modified", SHA: "blob-w"}}
			acts, writer := reviewerOf(gh, store)
			acts.Policy.HumanGatePaths = tc.paths
			in := publishOf("t", seedValidBundle(t, store, "t", readAll(workflow), fmt.Sprintf(report, tc.severity)))

			approval := review.PullRequestReview{Author: "jomcgi", State: "APPROVED", CommitSHA: "head"}
			oldHead, otherAuthor := approval, approval
			oldHead.CommitSHA, otherAuthor.Author = "old", "someone"
			for i, step := range []struct {
				reviews []review.PullRequestReview
				want    string
				title   string
			}{
				{nil, review.VerdictWaitingHumanGate, "Waiting for human approval on this exact head"},
				{[]review.PullRequestReview{oldHead, otherAuthor}, review.VerdictWaitingHumanGate, "Waiting for human approval on this exact head"},
				{[]review.PullRequestReview{approval}, review.VerdictApproved, "Human gate cleared by jomcgi"},
			} {
				gh.reviews = step.reviews
				pub, err := acts.VerifyAndPublishReview(context.Background(), in)
				if err != nil || pub.Verdict != step.want || len(writer.checkRuns) != i+1 {
					t.Fatalf("step %d: got %+v, %v and %d checks, want %s", i, pub, err, len(writer.checkRuns), step.want)
				}
				run, waits := writer.checkRuns[i], step.want == review.VerdictWaitingHumanGate
				if run.Title != step.title || (run.Conclusion == review.ConclusionFailure) != waits || strings.Contains(run.Summary, workflow+":human-gate") != waits {
					t.Errorf("step %d: published %s: %q, %q", i, run.Conclusion, run.Title, run.Summary)
				}
				comment := writer.comments[len(writer.comments)-1].Body
				if strings.Contains(comment, "### Advisory findings") || strings.Contains(comment, "**Human gate cleared:**") == waits {
					t.Errorf("step %d: the comment is\n%s", i, comment)
				}
			}
		})
	}
}

// A check that passes by authorship stays during a new turn, and fails when the
// authorship does not hold any more.
func TestGateOnlyReadsTheAuthorship(t *testing.T) {
	for actor, writes := range map[string]int{"jomcgi": 0, "jomcgi-factory[bot]": 1} {
		gh := joesGatedPR()
		gh.refActivity[0].ActorLogin = actor
		acts, writer := gatedReviewerOf(gh, newFakeArtifactsStore())
		in := publishOf("", "")
		in.GateOnly = true
		pub, err := acts.VerifyAndPublishReview(context.Background(), in)
		if err != nil || (pub.Verdict == "") != (writes == 0) || len(writer.checkRuns) != writes || len(writer.comments) != writes {
			t.Errorf("a push of %s: got %+v, %v and %d checks, want %d", actor, pub, err, len(writer.checkRuns), writes)
		}
	}
}

// A stored review is used again only with the authorship that it was made for.
func TestReusedReviewReadsTheAuthorship(t *testing.T) {
	ctx, gh, store := context.Background(), joesGatedPR(), newFakeArtifactsStore()
	acts, writer := gatedReviewerOf(gh, store)
	prepare := review.PrepareReviewInput{Owner: "o", Repo: "r", PRNumber: 7, TurnID: "t"}
	prep, err := acts.PrepareReview(ctx, prepare)
	if err != nil {
		t.Fatal(err)
	}
	in := publishOf("t", seedValidBundle(t, store, "t", readAll("REVIEW.md"), `{"summary":"clean","findings":[]}`))
	in.BasisHash, in.RulesDigest, in.InvariantBaseDigest, in.ReviewerModel = prep.BasisHash, prep.RulesDigest, prep.InvariantBaseDigest, prep.ReviewerModel
	if pub, err := acts.VerifyAndPublishReview(ctx, in); err != nil || pub.Verdict != review.VerdictApproved || !pub.CandidateSaved {
		t.Fatalf("got %+v, %v, want a stored review that passes", pub, err)
	}

	if prep, err = acts.PrepareReview(ctx, prepare); err != nil || prep.Action != review.ActionReuse || prep.AuthorApproved {
		t.Fatalf("prepared %+v, %v, want the stored review", prep, err)
	}
	in.TurnID, in.ManifestSHA256, in.CandidateReused, in.ReusedCandidateID = "t2", "", true, prep.ReusedCandidateID
	for actor, want := range map[string]string{"jomcgi": review.VerdictApproved, "jomcgi-factory[bot]": review.VerdictSuperseded} {
		gh.refActivity[0].ActorLogin = actor
		pub, err := acts.VerifyAndPublishReview(ctx, in)
		if err != nil || pub.Verdict != want {
			t.Errorf("a push of %s: got %+v, %v, want %s", actor, pub, err, want)
		}
	}
	if title := writer.checkRuns[0].Title; title != "Human gate cleared by authorship" {
		t.Errorf("the check says %q", title)
	}
}

// notVerified changes Joe's PR so that the full rules apply to it.
var notVerified = map[string]func(*fakeGitHubReader){
	"a PR of the factory": func(gh *fakeGitHubReader) {
		gh.pr.Author, gh.pr.AuthorApp = "jomcgi-factory[bot]", "jomcgi-factory[bot]"
	},
	"a Renovate branch": func(gh *fakeGitHubReader) {
		gh.pr.HeadRef, gh.refActivity[0].Ref = "renovate/go", "refs/heads/renovate/go"
	},
	"a commit of Renovate":    func(gh *fakeGitHubReader) { gh.commits[0].AuthorEmail = "renovate@whitesourcesoftware.com" },
	"a fork":                  func(gh *fakeGitHubReader) { gh.pr.HeadRepo = "fork/r" },
	"a push of the factory":   func(gh *fakeGitHubReader) { gh.refActivity[0].ActorLogin = "jomcgi-factory[bot]" },
	"no push history":         func(gh *fakeGitHubReader) { gh.refActivity = nil },
	"a hold":                  func(gh *fakeGitHubReader) { gh.pr.Labels = []string{"hold"} },
	"another PR has the head": func(gh *fakeGitHubReader) { gh.openPRs = []int{7, 8} },
}

// joesPR is a PR of Joe that changes no gated file.
func joesPR() *fakeGitHubReader {
	gh := joesGatedPR()
	gh.files = []review.PullRequestFile{{Path: "a.go", Status: "modified", SHA: "blob-a"}}
	return gh
}

func TestStagedPromptNamesTheVerifiedMaintainer(t *testing.T) {
	const header = "Verified maintainer author: jomcgi\n"
	run := func(t *testing.T, change func(*fakeGitHubReader)) (prompt, prepared, staged string, reads int) {
		t.Helper()
		pr, store := joesPR(), newFakeArtifactsStore()
		if change != nil {
			change(pr)
		}
		gh := &countsAuthorship{GitHubReader: pr}
		acts, _ := gatedReviewerOf(gh, store)
		prep, err := acts.PrepareReview(context.Background(), review.PrepareReviewInput{Owner: "o", Repo: "r", PRNumber: 7, TurnID: "t"})
		if err != nil {
			t.Fatal(err)
		}
		gh.reads = 0
		res, err := acts.StageReviewInputs(context.Background(), review.StageReviewInputsInput{
			Owner: "o", Repo: "r", PRNumber: 7, ExpectedHeadSHA: "head", TurnID: "t", InvariantBaseDigest: prep.InvariantBaseDigest,
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(store.stagedInputs["t/prompt.md"]), prep.BasisHash, res.BasisHash, gh.reads
	}

	prompt, prepared, verified, _ := run(t, nil)
	if strings.Count(prompt, header) != 1 || verified == "" || prepared != verified {
		t.Fatalf("prepared %q and staged %q with the prompt %s", prepared, verified, prompt)
	}
	for name, change := range notVerified {
		t.Run(name, func(t *testing.T) {
			prompt, prepared, staged, reads := run(t, change)
			if strings.Contains(prompt, header) || prepared != staged || staged == verified {
				t.Errorf("prepared %q and staged %q, verified %q, with the prompt %s", prepared, staged, verified, prompt)
			}
			reading := name == "a commit of Renovate" || name == "a push of the factory" || name == "no push history"
			if want := map[bool]int{true: 2}[reading]; reads != want {
				t.Errorf("read the authorship %d times, want %d", reads, want)
			}
		})
	}
}

// On a verified PR of Joe, a medium finding advises (HOME-3488). On each other PR
// it blocks.
func TestMediumFindingOnAVerifiedPR(t *testing.T) {
	const report = `{"summary":"s","findings":[{"id":"a.go:correctness","severity":"%s","path":"a.go","line":3,"title":"Loses a row","detail":"An empty input drops the last row."}]}`
	publish := func(t *testing.T, gh *fakeGitHubReader, severity string) (review.VerifyAndPublishResult, *recordingGitHubWriter) {
		t.Helper()
		store := newFakeArtifactsStore()
		acts, writer := gatedReviewerOf(gh, store)
		pub, err := acts.VerifyAndPublishReview(context.Background(), publishOf("t", seedValidBundle(t, store, "t", readAll("a.go"), fmt.Sprintf(report, severity))))
		if err != nil || len(writer.checkRuns) != 1 || len(writer.comments) != 1 {
			t.Fatalf("got %+v, %v, %d checks and %d comments", pub, err, len(writer.checkRuns), len(writer.comments))
		}
		return pub, writer
	}

	pub, writer := publish(t, joesPR(), review.SeverityMedium)
	run := writer.checkRuns[0]
	if pub.Verdict != review.VerdictApproved || run.Conclusion != review.ConclusionSuccess || pub.BlockingCount != 0 {
		t.Errorf("a medium finding: got %+v and %+v", pub, run)
	}
	for _, text := range []string{run.Summary, writer.comments[0].Body} {
		for _, want := range []string{"### Advisory findings (non-blocking)", "[medium]", "a.go:3", "Loses a row", "An empty input drops the last row."} {
			if !strings.Contains(text, want) {
				t.Errorf("%q is not in %q", want, text)
			}
		}
	}
	for _, severity := range []string{review.SeverityCritical, review.SeverityHigh} {
		if pub, writer := publish(t, joesPR(), severity); pub.Verdict != review.VerdictChangesRequested || writer.checkRuns[0].Conclusion != review.ConclusionFailure {
			t.Errorf("a %s finding: got %+v", severity, pub)
		}
	}
	for name, change := range notVerified {
		gh := joesPR()
		change(gh)
		if pub, writer := publish(t, gh, review.SeverityMedium); pub.Verdict != review.VerdictChangesRequested || writer.checkRuns[0].Conclusion != review.ConclusionFailure {
			t.Errorf("%s: got %+v, want a medium finding that blocks", name, pub)
		}
	}
}

// The authorship can end while the model reviews. The review was made under other
// rules then, so it is not published.
func TestAuthorshipThatEndsDuringTheReview(t *testing.T) {
	ctx := context.Background()
	for name, change := range notVerified {
		t.Run(name, func(t *testing.T) {
			gh, store := joesPR(), newFakeArtifactsStore()
			acts, writer := gatedReviewerOf(gh, store)
			prep, err := acts.PrepareReview(ctx, review.PrepareReviewInput{Owner: "o", Repo: "r", PRNumber: 7, TurnID: "t"})
			if err != nil {
				t.Fatal(err)
			}
			staged, err := acts.StageReviewInputs(ctx, review.StageReviewInputsInput{
				Owner: "o", Repo: "r", PRNumber: 7, ExpectedHeadSHA: "head", TurnID: "t", InvariantBaseDigest: prep.InvariantBaseDigest,
			})
			if err != nil {
				t.Fatal(err)
			}
			in := publishOf("t", seedValidBundle(t, store, "t", readAll("a.go"), `{"summary":"s","findings":[{"id":"a.go:bug","severity":"medium","path":"a.go","title":"a bug"}]}`))
			in.BasisHash, in.RulesDigest, in.InvariantBaseDigest = staged.BasisHash, staged.RulesDigest, prep.InvariantBaseDigest

			change(gh)
			pub, err := acts.VerifyAndPublishReview(ctx, in)
			if err != nil || !pub.Superseded || len(writer.checkRuns)+len(writer.comments)+len(store.candidates) > 0 {
				t.Errorf("got %+v, %v and %d checks, want superseded and no write", pub, err, len(writer.checkRuns))
			}
		})
	}
}
