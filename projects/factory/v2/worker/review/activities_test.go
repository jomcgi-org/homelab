package review_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
		ReviewerTemplate: "reviewer-v2-r5",
		ReviewerPool:     "reviewer-v2-pool",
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
		prepDefault.ReviewerTemplate != "reviewer-v2-r5" ||
		prepDefault.ReviewerPool != "reviewer-v2-pool" ||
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
	resultBlob := `{"turn_id":"turn-cand-1","role":"reviewer","cli":"claude","status":"succeeded","exit_code":0,"final_text":"{\"findings\":[{\"id\":\"a.go:bug\",\"severity\":\"high\",\"path\":\"a.go\",\"line\":10,\"title\":\"nil deref\"}]}"}`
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
