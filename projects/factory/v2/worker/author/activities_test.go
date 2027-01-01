package author

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.temporal.io/sdk/temporal"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

type memArtifacts struct {
	err        error                                    // an outage of GetBlob
	putErr     func(op, name string, stored bool) error // a fault before or after a write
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

// put follows factory-artifacts: a name keeps its first bytes, and other bytes
// get HTTP 409 (projects/factory/v2/artifacts/store/store.go).
func (m *memArtifacts) put(op string, to map[string][]byte, k, name string, data []byte) (string, error) {
	if m.putErr != nil {
		if err := m.putErr(op, name, false); err != nil {
			return "", err
		}
	}
	if old, ok := to[k]; ok && !bytes.Equal(old, data) {
		return "", conflict.WrapHTTPStatus(http.StatusConflict, "factory-artifacts", op+"_conflict")
	}
	to[k] = append([]byte(nil), data...)
	if m.putErr != nil {
		if err := m.putErr(op, name, true); err != nil {
			return "", err
		}
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func (m *memArtifacts) PutInput(_ context.Context, turnID, name string, data []byte, _ string) (activities.InputRef, error) {
	k := turnID + "/" + name
	sum, err := m.put("input", m.inputs, k, name, data)
	return activities.InputRef{Name: name, S3Key: "inputs/" + k, SHA256: sum}, err
}

func (m *memArtifacts) PutBlob(_ context.Context, turnID, name string, data []byte, _ string) (string, error) {
	return m.put("blob", m.blobs, turnID+"/"+name, name, data)
}

func (m *memArtifacts) GetBlob(_ context.Context, turnID, name string) ([]byte, string, error) {
	b, ok := m.blobs[turnID+"/"+name]
	switch {
	case m.err != nil:
		return nil, "", m.err
	case !ok:
		return nil, "", conflict.WrapHTTPStatus(http.StatusNotFound, "factory-artifacts", "blob_not_found")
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
	branchPR   *PullRequestRecord
	main       string
}

func (g *fakeAuthorGH) GetPullRequest(_ context.Context, _, _ string, number int) (*PullRequestRecord, error) {
	return g.prByNum[number], nil
}

func (g *fakeAuthorGH) FindOpenPullRequestByBranch(context.Context, string, string, string) (*PullRequestRecord, error) {
	return g.branchPR, nil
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
	return g.main, nil
}

type recordingPusher struct {
	pushes []GuardedPushRequest
	err    error
	after  func()
}

func (p *recordingPusher) PushBareRepo(_ context.Context, req GuardedPushRequest) error {
	p.pushes = append(p.pushes, req)
	if p.err == nil && p.after != nil {
		p.after()
	}
	return p.err
}
func (p *recordingPusher) DeleteRef(context.Context, GuardedDeleteRefRequest) error { return nil }

// seedReviewTurn stores what turn-agent commits for a review that read files. It
// gives the digest of the manifest.
func seedReviewTurn(art *memArtifacts, turnID, text string, files ...string) string {
	read := make([]string, len(files))
	for i, f := range files {
		read[i] = "/workspace/" + f
	}
	manifest := review.TurnManifest{TurnID: turnID, Role: "reviewer"}
	for _, blob := range []struct {
		name string
		v    any
	}{
		{"coverage.json", review.CoverageReport{Status: "complete", TargetFiles: files, InspectedFiles: read}},
		{"result.json", review.TurnResult{TurnID: turnID, Role: "reviewer", FinalText: text}},
	} {
		data, _ := json.Marshal(blob.v)
		sum := sha256.Sum256(data)
		art.blobs[turnID+"/"+blob.name] = data
		manifest.Artifacts = append(manifest.Artifacts, review.ArtifactEntry{Name: blob.name, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))})
	}
	return putManifest(art, manifest)
}

// putManifest stores the manifest of a turn, and gives its digest.
func putManifest(art *memArtifacts, manifest review.TurnManifest) string {
	data, _ := json.Marshal(manifest)
	art.blobs[manifest.TurnID+"/manifest.json"] = data
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// A turn without a complete report is no review, and no later run uses it.
func TestPrePushReviewNeedsAReport(t *testing.T) {
	for name, tc := range map[string]struct {
		text string
		want bool
	}{
		"a report":         {`{"summary":"ok","findings":[]}`, true},
		"no text":          {"", false},
		"no JSON":          {"All good.", false},
		"no findings list": {`{"summary":"ok"}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			art := newMemArtifacts()
			digest := seedReviewTurn(art, "r", tc.text)
			acts := &AuthorApplyActivities{Artifacts: art}
			got, err := acts.EvaluatePrePushReview(context.Background(), EvaluatePrePushReviewInput{ReviewTurnID: "r", BasisHash: "basis", ManifestSHA256: digest})
			if err != nil || got.Passed != tc.want || got.CoverageComplete != tc.want || (len(art.candidates) == 1) != tc.want {
				t.Errorf("got %+v, %v and %d stored reviews, want a review = %t", got, err, len(art.candidates), tc.want)
			}
		})
	}
}

// The next author turn gets the place and the detail of each blocking finding,
// and the summary of the model is bounded.
func TestPrePushReviewGivesActionableNotes(t *testing.T) {
	report, _ := json.Marshal(review.ReviewReport{
		Summary: "ask @joe " + strings.Repeat("long ", 1000),
		Findings: []review.Finding{
			{ID: "style", Severity: review.SeverityLow, Path: "c.go", Line: 1, Title: "Does not block"},
			{ID: "a:race", Severity: review.SeverityHigh, Path: "a.go", Line: 12, Title: "Lost update", Detail: "Two writers.\nTake the lock."},
		},
	})
	art := newMemArtifacts()
	art.blobs["r/coverage.json"] = []byte(`{"status":"complete"}`)
	art.blobs["r/result.json"], _ = json.Marshal(review.TurnResult{TurnID: "r", FinalText: string(report)})
	acts := &AuthorApplyActivities{Artifacts: art}
	got, err := acts.EvaluatePrePushReview(context.Background(), EvaluatePrePushReviewInput{ReviewTurnID: "r", BasisHash: "basis"})
	if err != nil {
		t.Fatal(err)
	}
	want := "[high] a:race (a.go:12): Lost update\n  Two writers.\n  Take the lock."
	if got.Passed || got.BlockingCount != 1 || len(got.BlockingFindingNotes) != 1 || got.BlockingFindingNotes[0] != want {
		t.Errorf("got %+v, want the note %q", got, want)
	}
	if len(got.Summary) > maxReviewSummaryBytes || strings.Contains(got.Summary, "@") || !strings.HasPrefix(got.Summary, "ask ") {
		t.Errorf("the summary has %d bytes: %.40q", len(got.Summary), got.Summary)
	}
}

// The review before the push reads the rules above each changed path, also above
// a removed file and the old path of a rename. It ends when the rules moved after
// InspectAuthorTurn.
func TestPrePushReviewReadsTheInspectedRules(t *testing.T) {
	ctx := context.Background()
	fx := newBundleFixture(t)
	runTestGit(t, fx.workDir, "checkout", "-q", "-b", "factory/home-3001")
	if err := os.WriteFile(filepath.Join(fx.workDir, "gone.txt"), []byte("a file that goes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, fx.workDir, "add", "gone.txt")
	runTestGit(t, fx.workDir, "commit", "-qm", "chore: add a file")
	base := runTestGit(t, fx.workDir, "rev-parse", "HEAD")
	runTestGit(t, fx.workDir, "push", "-q", fx.baseRepo, "HEAD:refs/heads/main")
	runTestGit(t, fx.workDir, "rm", "-q", "gone.txt")
	if err := os.Mkdir(filepath.Join(fx.workDir, "b"), 0o700); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, fx.workDir, "mv", "hello.txt", "b/hello.txt")
	runTestGit(t, fx.workDir, "commit", "-qm", "feat: move a file", "-m", "Group the greetings so readers can find them.", "-m", "Activation: old step")
	runTestGit(t, fx.workDir, "commit", "--allow-empty", "-qm", "fix: handle nil case from review", "-m", "Activation: none")
	runTestGit(t, fx.workDir, "commit", "--allow-empty", "-qm", "style: apply pre-bundle fixes")
	bPath := filepath.Join(t.TempDir(), "patch.bundle")
	runTestGit(t, fx.workDir, "bundle", "create", bPath, base+"..HEAD")
	patch, err := os.ReadFile(bPath)
	if err != nil {
		t.Fatal(err)
	}
	head := runTestGit(t, fx.workDir, "rev-parse", "HEAD")
	art := newMemArtifacts()
	art.blobs["a/patch.bundle"] = patch
	manifest := review.TurnManifest{
		TurnID: "a", Role: "coder", BaseSHA: base, HeadSHA: head, TreeSHA: runTestGit(t, fx.workDir, "rev-parse", "HEAD^{tree}"),
		SessionID: "private-session", FallbackReason: "private diagnostic",
	}
	manifest.PreBundle.Status = "repaired"
	art.blobs["a/manifest.json"], _ = json.Marshal(manifest)
	tip := "v1"
	var requests []review.RulesRequest
	acts := &AuthorApplyActivities{
		Artifacts: art, BaseRepoDir: fx.baseRepo,
		// The digest covers the changed paths, as the scoped rules do.
		RulesLoader: func(_ context.Context, req review.RulesRequest) (review.BaseRules, error) {
			requests = append(requests, req)
			key := tip
			for _, f := range req.Files {
				key += "|" + f.PreviousPath + ">" + f.Path
			}
			return review.BaseRules{RulesDigest: key, InvariantDigest: "inv"}, nil
		},
	}
	insp, err := acts.InspectAuthorTurn(ctx, InspectAuthorTurnInput{
		TurnID: "a", Binding: "homelab", Repository: "o/r", BaseRef: "main", BaseSHA: base,
		Branch: "factory/home-3001", ExpectedTitle: "feat: move a file", IssueKey: "HOME-3001",
	})
	if err != nil || insp.ArtifactOutcome != TurnOutcomeChanges {
		t.Fatalf("InspectAuthorTurn = %+v, %v", insp, err)
	}
	body := string(art.blobs["a/"+insp.FrozenBodyKey])
	for _, want := range []string{"Group the greetings", "2 files changed", "1 deletion", "Activation: none", "passed after automatic fixes"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in frozen body %q", want, body)
		}
	}
	if strings.Contains(body, "private") || strings.Contains(body, "style:") || strings.Contains(body, "handle nil case") || strings.Contains(body, "old step") {
		t.Errorf("unexpected metadata in frozen body %q", body)
	}
	stage := StagePrePushReviewInputsInput{
		AuthorTurnID: "a", ReviewTurnID: "r", Repository: "o/r", BaseRef: "main", BaseSHA: base, HeadSHA: head,
		FrozenTitle: insp.FrozenTitle, FrozenBodyKey: insp.FrozenBodyKey, RulesDigest: insp.RulesDigest, TargetFiles: insp.TargetFiles,
	}
	if _, err := acts.StagePrePushReviewInputs(ctx, stage); err != nil {
		t.Fatalf("StagePrePushReviewInputs with the same rules: %v", err)
	}
	if want := "v1|hello.txt>b/hello.txt|>gone.txt"; insp.RulesDigest != want {
		t.Errorf("the rules are for %q, want %q", insp.RulesDigest, want)
	}
	for _, req := range requests {
		if req.BaseRef != "main" || req.MergeBase != base {
			t.Errorf("read the rules of %s and the invariants of %s", req.BaseRef, req.MergeBase)
		}
	}

	tip, stage.ReviewTurnID = "v2", "r2"
	_, err = acts.StagePrePushReviewInputs(ctx, stage)
	var app *temporal.ApplicationError
	if !errors.As(err, &app) || app.Type() != "BaseRulesMoved" || !app.NonRetryable() {
		t.Errorf("other rules on main give %v, want an error without a retry", err)
	}
	if _, ok := art.inputs["r2/prompt.md"]; ok {
		t.Error("staged a prompt with other rules")
	}
}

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
	runTestGit(t, fx.workDir, "bundle", "create", bPath, fx.baseSHA+"..HEAD")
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
		RulesLoader: func(context.Context, review.RulesRequest) (review.BaseRules, error) {
			return review.BaseRules{
				RulesDigest: "rules-v1", InvariantDigest: "inv-v1",
				Excerpts: []review.RuleExcerpt{{Path: "REVIEW.md", Content: "be thorough"}},
			}, nil
		},
	}

	// 1. InspectAuthorTurn verifies bundle and freezes PR title/body + basis_hash.
	inspect := InspectAuthorTurnInput{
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
	}
	insp, err := acts.InspectAuthorTurn(ctx, inspect)
	if err != nil {
		t.Fatalf("InspectAuthorTurn: %v", err)
	}
	// A retry gives the same path again, so the author must change it.
	badPath := *acts
	badPath.RulesLoader = func(context.Context, review.RulesRequest) (review.BaseRules, error) {
		return review.BaseRules{}, fmt.Errorf("read base rules: %w", review.ErrChangedPath)
	}
	if got, err := badPath.InspectAuthorTurn(ctx, inspect); err != nil || got.ArtifactOutcome != TurnOutcomeFailedManifest {
		t.Fatalf("InspectAuthorTurn of an invalid path = %+v, %v, want a failed turn", got, err)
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
	if len(staged.StagedInputs) != 3 {
		t.Fatalf("expected patch.bundle, untracked.tar.gz and prompt.md staged, got %+v", staged.StagedInputs)
	}
	promptText := string(art.inputs["review-t1/prompt.md"])
	if strings.Contains(promptText, "refs/pull/") || strings.Contains(promptText, "github.com/jomcgi-org/homelab/pull/") {
		t.Fatalf("pre-push prompt leaked PR URL/ref: %s", promptText)
	}
	if !strings.Contains(promptText, "- hello.txt (modified, +1/-1)\n") || !strings.Contains(promptText, "\n> -base\n> +slice3\n") {
		t.Fatalf("pre-push prompt missing changed file hello.txt: %s", promptText)
	}

	// 3. EvaluatePrePushReview decodes TurnResult envelope and saves candidate_review_v1 findings
	// with FindingsBlobKey == "result.json".
	digest := seedReviewTurn(art, "review-t1", `{"summary":"clean","findings":[]}`, "hello.txt")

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
		ManifestSHA256:      digest,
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
	err    error
}

func (f *fakeIssueTracker) GetIssue(ctx context.Context, id int64) (*IssueDetail, error) {
	return f.GetIssueDetail(ctx, id)
}

func (f *fakeIssueTracker) GetIssueDetail(context.Context, int64) (*IssueDetail, error) {
	return f.detail, f.err
}

func TestAuthorApplyStageInputsBaseBundlePriorWorkspace(t *testing.T) {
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
		PRNumber:          77,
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
	topics := `[{"kind":"task","key":"HOME-42"},{"kind":"pr","key":"jomcgi-org/homelab#77"}]`
	if !strings.Contains(prompt, "## Live Session Mesh Coordination") || !strings.Contains(prompt, topics) || !strings.Contains(prompt, `"kind":"area"`) {
		t.Fatalf("prompt.md missing session-mesh coordination guidance: %s", prompt)
	}
	if !strings.Contains(prompt, "When the `factory-run` MCP server is available, call `find_tools`") {
		t.Fatalf("prompt.md missing factory-run guidance: %s", prompt)
	}
}

func TestStageAuthorInputsStopsWhenPriorPatchIsMissing(t *testing.T) {
	art := newMemArtifacts()
	art.blobs["turn-1/wip.patch"] = []byte("uncommitted edits")
	acts := &AuthorApplyActivities{Artifacts: art}
	_, err := acts.StageAuthorInputs(t.Context(), StageAuthorInputsInput{
		TurnID: "turn-2", PriorAuthorTurnID: "turn-1",
	})
	if err == nil || !strings.Contains(err.Error(), "turn-1") || !strings.Contains(err.Error(), "patch.bundle") {
		t.Fatalf("want missing patch.bundle error for turn-1, got %v", err)
	}
	if _, ok := art.inputs["turn-2/prompt.md"]; ok {
		t.Fatal("staged a prompt without the prior commits")
	}
}

// A prompt without the issue costs a turn that does nothing.
func TestAuthorApplyStageInputsNeedsTheIssue(t *testing.T) {
	art := newMemArtifacts()
	acts := &AuthorApplyActivities{Artifacts: art, Tracker: &fakeIssueTracker{err: errors.New("the tracker is down")}}
	_, err := acts.StageAuthorInputs(t.Context(), StageAuthorInputsInput{TurnID: "turn-1", IssueID: 42, IssueKey: "HOME-42"})
	if err == nil || len(art.inputs) != 0 {
		t.Fatalf("err = %v, inputs = %d, want an error and no input", err, len(art.inputs))
	}
}

// A step that fails leaves the inputs that it stored. Meanwhile main moves, and
// the next attempt must finish the same turn.
func TestAuthorApplyStageInputsAgain(t *testing.T) {
	for _, tc := range []struct {
		op, name string
		stored   bool
	}{
		{"blob", "base.bundle", false},
		{"blob", "base.bundle", true},
		{"input", "base.bundle", false},
		{"input", "base.bundle", true},
		{"input", "patch.bundle", true},
		{"input", "prompt.md", false},
		{"input", "prompt.md", true},
	} {
		t.Run(fmt.Sprintf("%s %s stored=%t", tc.op, tc.name, tc.stored), func(t *testing.T) {
			fx := newBundleFixture(t)
			art := newMemArtifacts()
			art.blobs["turn-1/patch.bundle"] = []byte("prior-patch")
			failed := false
			art.putErr = func(op, name string, stored bool) error {
				if failed || op != tc.op || name != tc.name || stored != tc.stored {
					return nil
				}
				failed = true
				return errors.New("context deadline exceeded")
			}
			acts := &AuthorApplyActivities{Artifacts: art, BaseRepoDir: fx.baseRepo}
			in := StageAuthorInputsInput{TurnID: "turn-2", IssueKey: "HOME-42", Repository: "jomcgi-org/homelab", BaseRef: "main", PriorAuthorTurnID: "turn-1"}
			if _, err := acts.StageAuthorInputs(t.Context(), in); err == nil || !failed {
				t.Fatalf("attempt 1: err = %v, want a failed write", err)
			}
			runTestGit(t, fx.workDir, "commit", "-q", "--allow-empty", "-m", "main moves")
			runTestGit(t, fx.workDir, "push", "-q", fx.baseRepo, "main")
			staged, err := acts.StageAuthorInputs(t.Context(), in)
			if err != nil {
				t.Fatalf("attempt 2: %v", err)
			}
			if !bytes.Equal(art.inputs["turn-2/base.bundle"], art.blobs["turn-2/base.bundle"]) {
				t.Fatal("the turn and its check have different base bundles")
			}
			if head, err := baseBundleHead(art.inputs["turn-2/base.bundle"]); err != nil || head != staged.ResolvedBase {
				t.Fatalf("the base bundle has %q (%v), and the turn starts from %q", head, err, staged.ResolvedBase)
			}
			if prompt := string(art.inputs["turn-2/prompt.md"]); !strings.Contains(prompt, staged.ResolvedBase) {
				t.Fatalf("the prompt does not name the base %s:\n%s", staged.ResolvedBase, prompt)
			}
		})
	}
}

// A request to a resident actor gets the current base next to the first one.
func TestStageBaseBundleOfARequest(t *testing.T) {
	fx := newBundleFixture(t)
	art := newMemArtifacts()
	acts := &AuthorApplyActivities{Artifacts: art, BaseRepoDir: fx.baseRepo}
	_, first, err := acts.stageBaseBundle(t.Context(), "turn", "", "jomcgi-org/homelab", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	runTestGit(t, fx.workDir, "commit", "-q", "--allow-empty", "-m", "main moves")
	runTestGit(t, fx.workDir, "push", "-q", fx.baseRepo, "main")
	_, second, err := acts.stageBaseBundle(t.Context(), "turn", "requests/0002/", "jomcgi-org/homelab", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"turn/base.bundle": first, "turn/requests/0002/base.bundle": second} {
		if head, err := baseBundleHead(art.inputs[name]); err != nil || head != want || first == second {
			t.Errorf("%s has %q (%v), want %q", name, head, err, want)
		}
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

func TestFirstPushHonorsObservePolicy(t *testing.T) {
	for _, tc := range []struct {
		lenses []string
		pass   bool
	}{{nil, false}, {[]string{}, false}, {[]string{"evaluation-integrity"}, true}} {
		art := newMemArtifacts()
		digest := seedReviewTurn(art, "r", `{"summary":"Check holdout","findings":[{"id":"experiment.yaml:evaluation-integrity:holdout","path":"experiment.yaml","severity":"high"}]}`, "experiment.yaml")
		acts := AuthorApplyActivities{Artifacts: art, ReviewPolicy: review.GatePolicy{ObserveModeLenses: tc.lenses}}
		got, err := acts.EvaluatePrePushReview(t.Context(), EvaluatePrePushReviewInput{ReviewTurnID: "r", BasisHash: "basis", ManifestSHA256: digest, TargetFiles: []string{"experiment.yaml"}})
		if err != nil || got.Passed != tc.pass || (got.BlockingCount == 0) != tc.pass || len(art.candidates) != 1 {
			t.Fatalf("pre-push: %+v err=%v candidates=%d", got, err, len(art.candidates))
		}
	}
}

func TestFirstPushObservesDeletedEvaluationFile(t *testing.T) {
	const deleted = "projects/factory/v2/worker/experiment/holdout.go"
	for _, tc := range []struct {
		lenses []string
		pass   bool
	}{{nil, false}, {[]string{}, false}, {[]string{"evaluation-integrity"}, true}} {
		art := newMemArtifacts()
		digest := seedReviewTurn(art, "r-del", `{"summary":"Removed holdout","findings":[{"id":"evaluation-integrity:dropped-holdout","path":"`+deleted+`","severity":"high"}]}`, "main.go")
		acts := AuthorApplyActivities{Artifacts: art, ReviewPolicy: review.GatePolicy{ObserveModeLenses: tc.lenses}}
		got, err := acts.EvaluatePrePushReview(t.Context(), EvaluatePrePushReviewInput{
			ReviewTurnID:   "r-del",
			BasisHash:      "basis-del",
			ManifestSHA256: digest,
			TargetFiles:    []string{"main.go"},
			ChangedPaths:   []string{deleted},
		})
		if err != nil || got.Passed != tc.pass || (got.BlockingCount == 0) != tc.pass || len(art.candidates) != 1 {
			t.Fatalf("deleted file pre-push: %+v err=%v candidates=%d", got, err, len(art.candidates))
		}
	}
}

func TestChangedPathsOfFiltersAndBoundsLargePatches(t *testing.T) {
	var nonEval []review.PullRequestFile
	for i := range 200 {
		nonEval = append(nonEval, review.PullRequestFile{Path: fmt.Sprintf("projects/app/pkg/file_%03d.go", i), Status: "modified"})
	}
	if got := changedPathsOf(nonEval); len(got) != 0 {
		t.Fatalf("expected nil/empty for non-eval files, got %d", len(got))
	}

	var mixed []review.PullRequestFile
	mixed = append(mixed, nonEval...)
	for i := range 100 {
		mixed = append(mixed, review.PullRequestFile{
			Path:         fmt.Sprintf("projects/app/file_%03d.go", i),
			PreviousPath: fmt.Sprintf("projects/factory/v2/worker/experiment/case_%03d_very_long_name.go", i),
			Status:       "renamed",
		})
	}
	got := changedPathsOf(mixed)
	if len(got) == 0 || len(got) >= 100 {
		t.Fatalf("expected bounded subset of eval paths, got %d", len(got))
	}
	raw, err := json.Marshal(got)
	if err != nil || len(raw) > maxObservedChangedPathBytes {
		t.Fatalf("bounded ChangedPaths exceeded limit: bytes=%d err=%v", len(raw), err)
	}
}
