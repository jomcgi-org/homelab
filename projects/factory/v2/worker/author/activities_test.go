package author

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	m.blobs[k] = append([]byte(nil), data...)
	sum := sha256.Sum256(data)
	return activities.InputRef{Name: name, S3Key: "inputs/" + k, SHA256: hex.EncodeToString(sum[:])}, nil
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
	if insp.ArtifactOutcome != TurnOutcomeChanges || insp.HeadSHA != headSHA || insp.TreeSHA != treeSHA || insp.BasisHash == "" {
		t.Fatalf("unexpected InspectAuthorTurn: %+v", insp)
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

	// 3. EvaluatePrePushReview saves candidate_review_v1 findings ONLY when coverage is complete.
	covBytes, _ := json.Marshal(review.CoverageReport{
		Status:         "complete",
		TargetFiles:    []string{"hello.txt"},
		InspectedFiles: []string{"/workspace/hello.txt"},
	})
	repBytes, _ := json.Marshal(review.ReviewReport{Summary: "clean", Findings: nil})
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
