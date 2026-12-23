package author

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

type memArtifacts struct {
	blobs      map[string][]byte
	inputs     map[string][]byte
	candidates map[string]review.CandidateReview
}

func newMemArtifacts() *memArtifacts {
	return &memArtifacts{
		blobs:      map[string][]byte{},
		inputs:     map[string][]byte{},
		candidates: map[string]review.CandidateReview{},
	}
}

func (m *memArtifacts) PutInput(_ context.Context, turnID, name string, data []byte, _ string) (activities.InputRef, error) {
	k := turnID + "/" + name
	m.inputs[k] = append([]byte(nil), data...)
	sum := sha256.Sum256(data)
	return activities.InputRef{Name: name, S3Key: "inputs/" + k, SHA256: hex.EncodeToString(sum[:])}, nil
}

func (m *memArtifacts) PutBlob(_ context.Context, turnID, name string, data []byte, _ string) (string, error) {
	k := turnID + "/" + name
	m.blobs[k] = append([]byte(nil), data...)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func (m *memArtifacts) GetBlob(_ context.Context, turnID, name string) ([]byte, string, error) {
	b, ok := m.blobs[turnID+"/"+name]
	if !ok {
		return nil, "", errors.New("blob not found: " + turnID + "/" + name)
	}
	sum := sha256.Sum256(b)
	return b, hex.EncodeToString(sum[:]), nil
}

func (m *memArtifacts) SaveReviewCandidate(_ context.Context, cand review.CandidateReview) error {
	m.candidates[cand.BasisHash] = cand
	return nil
}

type fakeAuthorGH struct {
	createdPRs []*PullRequestRecord
	enqueued   []string
	prByNum    map[int]*PullRequestRecord
}

func (g *fakeAuthorGH) GetPullRequest(_ context.Context, _, _ string, number int) (*PullRequestRecord, error) {
	return g.prByNum[number], nil
}

func (g *fakeAuthorGH) FindOpenPullRequestByBranch(context.Context, string, string, string) (*PullRequestRecord, error) {
	return nil, nil
}

func (g *fakeAuthorGH) CreatePullRequest(_ context.Context, _, _, title, body, headBranch, baseBranch string) (*PullRequestRecord, error) {
	pr := &PullRequestRecord{
		Number:  700 + len(g.createdPRs) + 1,
		NodeID:  "PR_NODE_701",
		URL:     "https://github.com/jomcgi-org/homelab/pull/701",
		Title:   title,
		Body:    body,
		State:   "open",
		HeadRef: headBranch,
		BaseRef: baseBranch,
	}
	g.createdPRs = append(g.createdPRs, pr)
	if g.prByNum == nil {
		g.prByNum = map[int]*PullRequestRecord{}
	}
	g.prByNum[pr.Number] = pr
	return pr, nil
}

func (g *fakeAuthorGH) UpdatePullRequest(_ context.Context, _, _ string, number int, title, body string) (*PullRequestRecord, error) {
	pr := g.prByNum[number]
	pr.Title = title
	pr.Body = body
	return pr, nil
}

func (g *fakeAuthorGH) CommentPullRequest(context.Context, string, string, int, string) (int64, error) {
	return 1, nil
}
func (g *fakeAuthorGH) ClosePullRequest(context.Context, string, string, int) error { return nil }
func (g *fakeAuthorGH) EnqueuePullRequest(_ context.Context, _, _, prNodeID, expectedHeadSHA, _ string) (string, error) {
	g.enqueued = append(g.enqueued, prNodeID+"@"+expectedHeadSHA)
	return "QUEUED", nil
}

func (g *fakeAuthorGH) DequeuePullRequest(context.Context, string, string, string) error { return nil }

func (g *fakeAuthorGH) GetRefSHA(context.Context, string, string, string) (string, error) {
	return "", nil
}

type recordingPusher struct {
	pushes []GuardedPushRequest
}

func (p *recordingPusher) PushBareRepo(_ context.Context, req GuardedPushRequest) error {
	p.pushes = append(p.pushes, req)
	return nil
}
func (p *recordingPusher) DeleteRef(context.Context, GuardedDeleteRefRequest) error { return nil }

func TestAuthorApplyInspectPrePushNonReuseAndPublish(t *testing.T) {
	ctx := context.Background()
	fx := newBundleFixture(t)

	// Build a valid candidate commit and patch.bundle.
	runTestGit(t, fx.workDir, "checkout", "-q", "-b", "factory/home-3000")
	if err := os.WriteFile(filepath.Join(fx.workDir, "hello.txt"), []byte("slice3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, fx.workDir, "add", "hello.txt")
	runTestGit(t, fx.workDir, "commit", "-qm", "feat: implement HOME-3000")
	headSHA := runTestGit(t, fx.workDir, "rev-parse", "HEAD")
	treeSHA := runTestGit(t, fx.workDir, "rev-parse", "HEAD^{tree}")

	bPath := filepath.Join(t.TempDir(), "patch.bundle")
	runTestGit(t, fx.workDir, "bundle", "create", bPath, fx.baseSHA+"..refs/heads/factory/home-3000")
	patchBytes, _ := os.ReadFile(bPath)

	art := newMemArtifacts()
	manifestBytes, _ := json.Marshal(review.TurnManifest{
		TurnID:          "author-t1",
		Role:            "coder",
		BaseSHA:         fx.baseSHA,
		HeadSHA:         headSHA,
		TreeSHA:         treeSHA,
		ExitCode:        0,
		SessionID:       "sess-123",
		SessionArchived: true,
	})
	art.blobs["author-t1/manifest.json"] = manifestBytes
	art.blobs["author-t1/patch.bundle"] = patchBytes

	fencing := &fakeFencingClient{gen: 0, state: "active"}
	gh := &fakeAuthorGH{}
	pusher := &recordingPusher{}
	acts := &AuthorApplyActivities{
		Artifacts:   art,
		Fencing:     fencing,
		GitHub:      gh,
		PushGuard:   pusher,
		BaseRepoDir: fx.baseRepo,
		RulesLoader: func(context.Context, string, string) (string, string, []review.RuleExcerpt, error) {
			return "rules-v1", "inv-v1", []review.RuleExcerpt{{Path: "REVIEW.md", Content: "be thorough"}}, nil
		},
	}

	// 1. InspectAuthorTurn verifies bundle and freezes PR title/body + basis_hash.
	insp, err := acts.InspectAuthorTurn(ctx, InspectAuthorTurnInput{
		WorkItemKey:   "wi/homelab/HOME/HOME-3000",
		TurnID:        "author-t1",
		Binding:       "homelab",
		Repository:    "jomcgi-org/homelab",
		AuthorApp:     "jomcgi-factory[bot]",
		BaseRef:       "main",
		BaseSHA:       fx.baseSHA,
		Branch:        "factory/home-3000",
		ExpectedTitle: "feat: implement HOME-3000",
		IssueKey:      "HOME-3000",
		ReviewerModel: "gpt-5.4",
	})
	if err != nil {
		t.Fatalf("InspectAuthorTurn: %v", err)
	}
	if insp.ArtifactOutcome != TurnOutcomeChanges || insp.HeadSHA != headSHA || insp.TreeSHA != treeSHA || insp.BasisHash == "" || insp.SessionID != "sess-123" {
		t.Fatalf("unexpected InspectAuthorTurn: %+v", insp)
	}
	if _, ok := art.blobs["author-t1/frozen_pr_body.md"]; !ok {
		t.Fatal("expected frozen_pr_body.md persisted via PutBlob (not PutInput)")
	}

	// 2. StagePrePushReviewInputs renders PR-independent prompt (no PR number / pull ref).
	staged, err := acts.StagePrePushReviewInputs(ctx, StagePrePushReviewInputsInput{
		WorkItemKey:         "wi/homelab/HOME/HOME-3000",
		AuthorTurnID:        "author-t1",
		ReviewTurnID:        "review-t1",
		Repository:          "jomcgi-org/homelab",
		BaseRef:             "main",
		BaseSHA:             fx.baseSHA,
		HeadSHA:             headSHA,
		FrozenTitle:         insp.FrozenTitle,
		FrozenBodyKey:       insp.FrozenBodyKey,
		RulesDigest:         insp.RulesDigest,
		InvariantBaseDigest: insp.InvariantBaseDigest,
		TargetFiles:         insp.TargetFiles,
	})
	if err != nil {
		t.Fatalf("StagePrePushReviewInputs: %v", err)
	}
	if len(staged.StagedInputs) != 2 {
		t.Fatalf("expected prompt.md and patch.bundle staged, got %+v", staged.StagedInputs)
	}
	promptText := string(art.inputs["review-t1/prompt.md"])
	if strings.Contains(promptText, "refs/pull/") || strings.Contains(promptText, "github.com/jomcgi-org/homelab/pull/") {
		t.Fatalf("pre-push prompt leaked PR URL/ref: %s", promptText)
	}
	if !strings.Contains(promptText, "hello.txt") {
		t.Fatalf("pre-push prompt missing changed file hello.txt: %s", promptText)
	}

	// 3. EvaluatePrePushReview decodes TurnResult envelope and saves candidate_review_v1 findings
	// with FindingsBlobKey == "result.json".
	covBytes, _ := json.Marshal(review.CoverageReport{
		Status:         "complete",
		TargetFiles:    []string{"hello.txt"},
		InspectedFiles: []string{"/workspace/hello.txt"},
	})
	repBytes, _ := json.Marshal(review.TurnResult{
		TurnID:    "review-t1",
		Role:      "reviewer",
		ExitCode:  0,
		FinalText: "```json\n{\"summary\":\"clean\",\"findings\":[]}\n```",
	})
	art.blobs["review-t1/coverage.json"] = covBytes
	art.blobs["review-t1/result.json"] = repBytes

	evalRes, err := acts.EvaluatePrePushReview(ctx, EvaluatePrePushReviewInput{
		WorkItemKey:         "wi/homelab/HOME/HOME-3000",
		ReviewTurnID:        "review-t1",
		Repository:          "jomcgi-org/homelab",
		AuthorApp:           "jomcgi-factory[bot]",
		Branch:              "factory/home-3000",
		BaseSHA:             fx.baseSHA,
		HeadSHA:             headSHA,
		TreeSHA:             treeSHA,
		BasisHash:           insp.BasisHash,
		RulesDigest:         insp.RulesDigest,
		InvariantBaseDigest: insp.InvariantBaseDigest,
		TargetFiles:         insp.TargetFiles,
	})
	if err != nil || !evalRes.Passed || !evalRes.CandidateSaved {
		t.Fatalf("EvaluatePrePushReview = %+v err=%v", evalRes, err)
	}

	// Non-reuse controls (moved merge base, edited rules, mutated PR body, new comments) must all fail ValidateCandidateReuse!
	savedCand := art.candidates[insp.BasisHash]
	if savedCand.FindingsBlobKey != "result.json" {
		t.Fatalf("FindingsBlobKey = %q, want result.json", savedCand.FindingsBlobKey)
	}
	expectMatch := review.ReuseExpectation{
		BasisHash:       insp.BasisHash,
		Repository:      "jomcgi-org/homelab",
		AuthorApp:       "jomcgi-factory[bot]",
		Branch:          "factory/home-3000",
		CommitSHA:       headSHA,
		TreeSHA:         treeSHA,
		MergeBase:       fx.baseSHA,
		RulesDigest:     "rules-v1",
		InvariantDigest: "inv-v1",
	}
	if ok, reason := review.ValidateCandidateReuse(&savedCand, expectMatch); !ok {
		t.Fatalf("exact match reuse rejected: %s", reason)
	}
	// Moved merge base:
	movedBase := expectMatch
	movedBase.MergeBase = strings.Repeat("9", 40)
	if ok, _ := review.ValidateCandidateReuse(&savedCand, movedBase); ok {
		t.Fatal("moved merge base was wrongly reused")
	}
	// Edited rules digest:
	editedRules := expectMatch
	editedRules.RulesDigest = "rules-v2"
	if ok, _ := review.ValidateCandidateReuse(&savedCand, editedRules); ok {
		t.Fatal("edited rules digest was wrongly reused")
	}
	// Mutated PR body changes basis_hash:
	mutatedBasis := review.ComputeBasisHash(review.BasisInput{
		Binding: "homelab", Repository: "jomcgi-org/homelab", ReviewerRole: "reviewer",
		Model: "gpt-5.4", PromptRevision: review.ReviewPromptVersion,
		Title: insp.FrozenTitle, Body: "mutated body",
		RulesDigest: "rules-v1", MergeBaseInvariantDigest: "inv-v1",
	})
	mutatedExpect := expectMatch
	mutatedExpect.BasisHash = mutatedBasis
	if ok, _ := review.ValidateCandidateReuse(&savedCand, mutatedExpect); ok {
		t.Fatal("mutated PR body basis_hash was wrongly reused")
	}

	// 4. PublishVerifiedBundle refuses rebase after pre-push review.
	if _, err := acts.PublishVerifiedBundle(ctx, PublishVerifiedBundleInput{
		WorkItemKey:            "wi/homelab/HOME/HOME-3000",
		IssueKey:               "HOME-3000",
		AuthorTurnID:           "author-t1",
		ExpectedStopGeneration: 0,
		Repository:             "jomcgi-org/homelab",
		BaseRef:                "main",
		BaseSHA:                fx.baseSHA,
		HeadSHA:                headSHA,
		TreeSHA:                treeSHA,
		Branch:                 "factory/home-3000",
		PrePushReviewedHeadSHA: strings.Repeat("f", 40),
		NoRebaseAfterReview:    true,
		FrozenTitle:            insp.FrozenTitle,
		FrozenBodyKey:          insp.FrozenBodyKey,
	}); !errors.Is(err, ErrRebaseAfterPrePushReview) {
		t.Fatalf("expected ErrRebaseAfterPrePushReview, got %v", err)
	}

	// 5. PublishVerifiedBundle succeeds under matching generation 0.
	pubRes, err := acts.PublishVerifiedBundle(ctx, PublishVerifiedBundleInput{
		WorkItemKey:            "wi/homelab/HOME/HOME-3000",
		IssueKey:               "HOME-3000",
		AuthorTurnID:           "author-t1",
		ExpectedStopGeneration: 0,
		Repository:             "jomcgi-org/homelab",
		BaseRef:                "main",
		BaseSHA:                fx.baseSHA,
		HeadSHA:                headSHA,
		TreeSHA:                treeSHA,
		Branch:                 "factory/home-3000",
		PrePushReviewedHeadSHA: headSHA,
		NoRebaseAfterReview:    true,
		FrozenTitle:            insp.FrozenTitle,
		FrozenBodyKey:          insp.FrozenBodyKey,
	})
	if err != nil || !pubRes.Pushed || pubRes.PRNumber != 701 || len(pusher.pushes) != 1 {
		t.Fatalf("PublishVerifiedBundle = %+v pushes=%d err=%v", pubRes, len(pusher.pushes), err)
	}

	// 6. After StopWorkItem increments stop_generation, a stale PublishVerifiedBundle aborts BEFORE pushing!
	_, _ = fencing.StopWorkItem(ctx, "wi/homelab/HOME/HOME-3000")
	stalePub, err := acts.PublishVerifiedBundle(ctx, PublishVerifiedBundleInput{
		WorkItemKey:            "wi/homelab/HOME/HOME-3000",
		IssueKey:               "HOME-3000",
		AuthorTurnID:           "author-t1",
		ExpectedStopGeneration: 0,
		Repository:             "jomcgi-org/homelab",
		BaseRef:                "main",
		BaseSHA:                fx.baseSHA,
		HeadSHA:                headSHA,
		TreeSHA:                treeSHA,
		Branch:                 "factory/home-3000",
		PrePushReviewedHeadSHA: headSHA,
		NoRebaseAfterReview:    true,
		FrozenTitle:            insp.FrozenTitle,
		FrozenBodyKey:          insp.FrozenBodyKey,
	})
	if err != nil || !stalePub.StaleGeneration || stalePub.Pushed || len(pusher.pushes) != 1 {
		t.Fatalf("stale PublishVerifiedBundle should abort before push: res=%+v pushes=%d err=%v", stalePub, len(pusher.pushes), err)
	}
}

type fakeIssueTracker struct {
	KeyedTrackerClient
	detail *IssueDetail
}

func (f *fakeIssueTracker) GetIssueDetail(context.Context, int64) (*IssueDetail, error) {
	return f.detail, nil
}

func TestAuthorApplyStageInputsBaseBundlePriorWorkspaceAndGraphQLDelivery(t *testing.T) {
	ctx := context.Background()
	fx := newBundleFixture(t)
	art := newMemArtifacts()
	art.blobs["turn-1/patch.bundle"] = []byte("prior-patch")
	art.blobs["turn-1/wip.patch"] = []byte("diff --git a/x b/x")
	art.blobs["turn-1/untracked.tar.gz"] = []byte("gzip-bytes")

	acts := &AuthorApplyActivities{
		Artifacts:   art,
		BaseRepoDir: fx.baseRepo,
		Tracker: &fakeIssueTracker{
			detail: &IssueDetail{
				ID:          42,
				Identifier:  "HOME-42",
				Title:       "Fix pre-push reuse",
				Description: "Ensure base.bundle and issue context are staged.",
				Comments:    []IssueComment{{Author: "joe", Body: "include tests", CreatedAt: "2026-12-17T00:00:00Z"}},
				Blockers:    []BlockerInfo{{ID: 10, Identifier: "HOME-10", StateType: "completed"}},
			},
		},
	}

	// Blocker admission refreshes live completed blocker -> admitted.
	adm, err := acts.CheckBlockerAdmission(ctx, CheckBlockerAdmissionInput{
		IssueID:    42,
		IssueKey:   "HOME-42",
		Repository: "jomcgi-org/homelab",
		Blockers:   []BlockerInfo{{ID: 10, Identifier: "HOME-10", StateType: "started"}},
	})
	if err != nil || !adm.Admitted {
		t.Fatalf("CheckBlockerAdmission should refresh live completed blocker: %+v err=%v", adm, err)
	}

	// StageAuthorInputs stages base.bundle, live issue context, and prior Turn 1 artifacts.
	staged, err := acts.StageAuthorInputs(ctx, StageAuthorInputsInput{
		TurnID:            "turn-2",
		IssueID:           42,
		IssueKey:          "HOME-42",
		Repository:        "jomcgi-org/homelab",
		BaseRef:           "main",
		BaseSHA:           fx.baseSHA,
		Branch:            "factory/home-42",
		PriorAuthorTurnID: "turn-1",
	})
	if err != nil {
		t.Fatalf("StageAuthorInputs: %v", err)
	}
	if staged.ResolvedBase != fx.baseSHA {
		t.Fatalf("ResolvedBase = %q, want %q", staged.ResolvedBase, fx.baseSHA)
	}
	for _, want := range []string{"turn-2/base.bundle", "turn-2/prompt.md", "turn-2/patch.bundle", "turn-2/wip.patch", "turn-2/untracked.tar.gz"} {
		if len(art.inputs[want]) == 0 {
			t.Fatalf("missing staged input %q", want)
		}
	}
	if len(art.blobs["turn-2/base.bundle"]) == 0 {
		t.Fatal("expected base.bundle persisted via PutBlob for downstream Inspect/Publish")
	}
	prompt := string(art.inputs["turn-2/prompt.md"])
	if !strings.Contains(prompt, "Fix pre-push reuse") || !strings.Contains(prompt, "include tests") {
		t.Fatalf("prompt.md missing live issue details: %s", prompt)
	}
	if !strings.Contains(prompt, "## Execution Environment") || !strings.Contains(prompt, "Refs HOME-42") || !strings.Contains(prompt, "patch.bundle") {
		t.Fatalf("prompt.md missing Factory v2 sandbox commit instructions: %s", prompt)
	}

	// HTTPGitHubClient.GetPullRequest enriches delivery fields from GraphQL.
	removedAt := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/jomcgi-org/homelab/pulls/99":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number":  99,
				"node_id": "PR_99",
				"state":   "open",
				"merged":  false,
				"head":    map[string]any{"ref": "factory/home-42", "sha": fx.baseSHA},
				"base":    map[string]any{"ref": "main", "sha": fx.baseSHA},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"repository": map[string]any{
						"pullRequest": map[string]any{
							"reviewDecision":  "APPROVED",
							"mergeQueueEntry": nil,
							"commits": map[string]any{
								"nodes": []map[string]any{
									{"commit": map[string]any{"statusCheckRollup": map[string]any{"state": "SUCCESS"}}},
								},
							},
							"reviews": map[string]any{"nodes": []any{}},
							"timelineItems": map[string]any{
								"nodes": []map[string]any{
									{"reason": "MERGE_CHECKS_FAILED", "createdAt": removedAt.Format(time.RFC3339)},
								},
							},
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	gh := &HTTPGitHubClient{BaseURL: srv.URL}
	pr, err := gh.GetPullRequest(ctx, "jomcgi-org", "homelab", 99)
	if err != nil {
		t.Fatalf("GetPullRequest: %v", err)
	}
	if !pr.ReviewApproved || !pr.RequiredChecksGreen || pr.InMergeQueue || pr.RemovalReason != "MERGE_CHECKS_FAILED" || !pr.RemovalCIFailure || !pr.RemovalAt.Equal(removedAt) {
		t.Fatalf("unexpected enriched PR: %+v", pr)
	}
}

type fakeCompletingTracker struct {
	completed []int64
	projects  []string
}

func (f *fakeCompletingTracker) PutHumanGate(context.Context, string, string, HumanGateRequest) (HumanGateResponse, error) {
	return HumanGateResponse{ID: 1, Revision: 1, Created: true}, nil
}

func (f *fakeCompletingTracker) PutRunReceipt(context.Context, int64, string, RunReceiptRequest) (RunReceiptResponse, error) {
	return RunReceiptResponse{ID: 2, Revision: 1, Created: true}, nil
}

func (f *fakeCompletingTracker) PutProposal(context.Context, string, string, ProposalRequest) (ProposalResponse, error) {
	return ProposalResponse{ID: 3, Revision: 1, Created: true}, nil
}

func (f *fakeCompletingTracker) DecideProposal(context.Context, string, string, DecideProposalRequest) (DecideProposalResponse, error) {
	return DecideProposalResponse{ID: 3, Revision: 2, Decided: true}, nil
}

func (f *fakeCompletingTracker) PutComment(context.Context, int64, string, CommentRequest) (CommentResponse, error) {
	return CommentResponse{ID: 4, Revision: 1, Created: true}, nil
}

func (f *fakeCompletingTracker) CompleteIssue(_ context.Context, projectKey string, issueID int64) error {
	f.projects = append(f.projects, projectKey)
	f.completed = append(f.completed, issueID)
	return nil
}

func TestRecordTrackerReceiptCompletesIssueOnlyOnMergedRunReceipt(t *testing.T) {
	ctx := context.Background()
	tr := &fakeCompletingTracker{}
	acts := &AuthorApplyActivities{Tracker: tr}

	if _, err := acts.RecordTrackerReceipt(ctx, RecordTrackerReceiptInput{
		Kind:       "run_receipt",
		ProjectKey: "HOME",
		IssueID:    42,
		LogicalKey: "rcpt-abandoned",
		Status:     "abandoned",
	}); err != nil {
		t.Fatalf("abandoned receipt: %v", err)
	}
	if _, err := acts.RecordTrackerReceipt(ctx, RecordTrackerReceiptInput{
		Kind:       "comment",
		ProjectKey: "HOME",
		IssueID:    42,
		LogicalKey: "cmt-1",
		Status:     "merged",
	}); err != nil {
		t.Fatalf("comment receipt: %v", err)
	}
	if len(tr.completed) != 0 {
		t.Fatalf("unexpected CompleteIssue calls before merged run_receipt: %v", tr.completed)
	}

	if _, err := acts.RecordTrackerReceipt(ctx, RecordTrackerReceiptInput{
		Kind:       "run_receipt",
		ProjectKey: "HOME",
		IssueID:    42,
		LogicalKey: "rcpt-merged",
		Status:     "merged",
	}); err != nil {
		t.Fatalf("merged receipt: %v", err)
	}
	if len(tr.completed) != 1 || tr.completed[0] != 42 || tr.projects[0] != "HOME" {
		t.Fatalf("completed = (%v, %v), want ([42], [HOME])", tr.completed, tr.projects)
	}
}
