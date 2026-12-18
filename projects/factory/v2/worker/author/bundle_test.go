package author

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=/usr/bin:/bin",
		"HOME=/nonexistent",
		"LANG=C",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=tester",
		"GIT_AUTHOR_EMAIL=tester@example.com",
		"GIT_COMMITTER_NAME=tester",
		"GIT_COMMITTER_EMAIL=tester@example.com",
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, string(out))
	}
	return strings.TrimSpace(string(out))
}

type bundleFixture struct {
	baseRepo string
	workDir  string
	baseSHA  string
}

func newBundleFixture(t *testing.T) bundleFixture {
	t.Helper()
	tmp := t.TempDir()
	work := filepath.Join(tmp, "work")
	baseBare := filepath.Join(tmp, "base.git")
	runTestGit(t, tmp, "init", "-q", "-b", "main", work)
	if err := os.WriteFile(filepath.Join(work, "hello.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, work, "add", "hello.txt")
	runTestGit(t, work, "commit", "-qm", "base commit")
	baseSHA := runTestGit(t, work, "rev-parse", "HEAD")
	runTestGit(t, tmp, "clone", "-q", "--bare", work, baseBare)
	return bundleFixture{baseRepo: baseBare, workDir: work, baseSHA: baseSHA}
}

func TestVerifyBundleValidAndRejections(t *testing.T) {
	ctx := context.Background()
	fx := newBundleFixture(t)
	const branchRef = "refs/heads/factory/home-2000"

	// Create one linear commit on branch.
	runTestGit(t, fx.workDir, "checkout", "-q", "-b", "factory/home-2000")
	if err := os.WriteFile(filepath.Join(fx.workDir, "hello.txt"), []byte("updated\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, fx.workDir, "add", "hello.txt")
	runTestGit(t, fx.workDir, "commit", "-qm", "implement HOME-2000")
	headSHA := runTestGit(t, fx.workDir, "rev-parse", "HEAD")
	treeSHA := runTestGit(t, fx.workDir, "rev-parse", "HEAD^{tree}")

	bundlePath := filepath.Join(t.TempDir(), "patch.bundle")
	runTestGit(t, fx.workDir, "bundle", "create", bundlePath, fx.baseSHA+".."+branchRef)
	patchBytes, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatal(err)
	}

	goodManifest := review.TurnManifest{
		TurnID:   "turn-1",
		Role:     "coder",
		BaseSHA:  fx.baseSHA,
		HeadSHA:  headSHA,
		TreeSHA:  treeSHA,
		ExitCode: 0,
	}

	// 1. Valid bundle passes verification.
	verified, err := VerifyBundle(ctx, BundleVerifyRequest{
		BaseRepoDir:            fx.baseRepo,
		PatchBundle:            patchBytes,
		Manifest:               goodManifest,
		ExpectedBaseSHA:        fx.baseSHA,
		ExpectedRef:            branchRef,
		PrePushReviewedHeadSHA: headSHA,
	})
	if err != nil {
		t.Fatalf("valid bundle rejected: %v", err)
	}
	if verified.HeadSHA != headSHA || verified.TreeSHA != treeSHA || verified.EmptyPatch || len(verified.ChangedFilePaths) != 1 || verified.ChangedFilePaths[0] != "hello.txt" {
		t.Fatalf("unexpected verified bundle: %+v", verified)
	}

	// 2. Rejects tree SHA mismatch against manifest.json.
	badTreeManifest := goodManifest
	badTreeManifest.TreeSHA = strings.Repeat("a", 40)
	if _, err := VerifyBundle(ctx, BundleVerifyRequest{
		BaseRepoDir:     fx.baseRepo,
		PatchBundle:     patchBytes,
		Manifest:        badTreeManifest,
		ExpectedBaseSHA: fx.baseSHA,
		ExpectedRef:     branchRef,
	}); err == nil {
		t.Fatal("expected tree SHA mismatch to fail")
	}

	// 3. Rejects commit SHA mismatch against manifest.json.
	badHeadManifest := goodManifest
	badHeadManifest.HeadSHA = strings.Repeat("b", 40)
	if _, err := VerifyBundle(ctx, BundleVerifyRequest{
		BaseRepoDir:     fx.baseRepo,
		PatchBundle:     patchBytes,
		Manifest:        badHeadManifest,
		ExpectedBaseSHA: fx.baseSHA,
		ExpectedRef:     branchRef,
	}); err == nil {
		t.Fatal("expected commit SHA mismatch to fail")
	}

	// 4. Rejects rebase between pre-push review and push.
	if _, err := VerifyBundle(ctx, BundleVerifyRequest{
		BaseRepoDir:            fx.baseRepo,
		PatchBundle:            patchBytes,
		Manifest:               goodManifest,
		ExpectedBaseSHA:        fx.baseSHA,
		ExpectedRef:            branchRef,
		PrePushReviewedHeadSHA: strings.Repeat("c", 40),
	}); !errors.Is(err, ErrRebaseAfterPrePushReview) {
		t.Fatalf("expected ErrRebaseAfterPrePushReview, got %v", err)
	}

	// 5. Rejects unexpected ref in bundle.
	if _, err := VerifyBundle(ctx, BundleVerifyRequest{
		BaseRepoDir:     fx.baseRepo,
		PatchBundle:     patchBytes,
		Manifest:        goodManifest,
		ExpectedBaseSHA: fx.baseSHA,
		ExpectedRef:     "refs/heads/factory/other-branch",
	}); err == nil {
		t.Fatal("expected unexpected ref to be rejected")
	}

	// 6. Rejects protected main ref.
	if _, err := VerifyBundle(ctx, BundleVerifyRequest{
		BaseRepoDir:     fx.baseRepo,
		PatchBundle:     patchBytes,
		Manifest:        goodManifest,
		ExpectedBaseSHA: fx.baseSHA,
		ExpectedRef:     "refs/heads/main",
	}); err == nil {
		t.Fatal("expected refs/heads/main to be rejected")
	}

	// 7. Rejects bundle containing multiple refs.
	multiPath := filepath.Join(t.TempDir(), "multi.bundle")
	runTestGit(t, fx.workDir, "branch", "factory/extra", "HEAD")
	runTestGit(t, fx.workDir, "bundle", "create", multiPath, fx.baseSHA+".."+branchRef, fx.baseSHA+"..refs/heads/factory/extra")
	multiBytes, _ := os.ReadFile(multiPath)
	if _, err := VerifyBundle(ctx, BundleVerifyRequest{
		BaseRepoDir:     fx.baseRepo,
		PatchBundle:     multiBytes,
		Manifest:        goodManifest,
		ExpectedBaseSHA: fx.baseSHA,
		ExpectedRef:     branchRef,
	}); err == nil {
		t.Fatal("expected multi-ref bundle to be rejected")
	}
}

func TestVerifyBundleRejectsNonFastForwardAndMergeCommit(t *testing.T) {
	ctx := context.Background()
	fx := newBundleFixture(t)

	// Commit A on branch-a (pushed into base repo as existing parent).
	runTestGit(t, fx.workDir, "checkout", "-q", "-b", "factory/existing")
	if err := os.WriteFile(filepath.Join(fx.workDir, "a.txt"), []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, fx.workDir, "add", "a.txt")
	runTestGit(t, fx.workDir, "commit", "-qm", "commit A")
	commitA := runTestGit(t, fx.workDir, "rev-parse", "HEAD")
	runTestGit(t, fx.workDir, "push", "-q", fx.baseRepo, "HEAD:refs/heads/factory/existing")

	// Divergent commit B from baseSHA (non-fast-forward relative to commitA).
	runTestGit(t, fx.workDir, "checkout", "-q", "-b", "factory/diverged", fx.baseSHA)
	if err := os.WriteFile(filepath.Join(fx.workDir, "b.txt"), []byte("b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, fx.workDir, "add", "b.txt")
	runTestGit(t, fx.workDir, "commit", "-qm", "commit B")
	commitB := runTestGit(t, fx.workDir, "rev-parse", "HEAD")
	treeB := runTestGit(t, fx.workDir, "rev-parse", "HEAD^{tree}")

	divBundlePath := filepath.Join(t.TempDir(), "div.bundle")
	runTestGit(t, fx.workDir, "bundle", "create", divBundlePath, fx.baseSHA+"..refs/heads/factory/diverged")
	divBytes, _ := os.ReadFile(divBundlePath)

	manifestB := review.TurnManifest{BaseSHA: fx.baseSHA, HeadSHA: commitB, TreeSHA: treeB}
	if _, err := VerifyBundle(ctx, BundleVerifyRequest{
		BaseRepoDir:       fx.baseRepo,
		PatchBundle:       divBytes,
		Manifest:          manifestB,
		ExpectedBaseSHA:   fx.baseSHA,
		ExpectedRef:       "refs/heads/factory/diverged",
		ExpectedParentSHA: commitA,
		AllowForce:        false,
	}); err == nil {
		t.Fatal("expected non-fast-forward bundle to be rejected when AllowForce=false")
	}

	// Merge commit is rejected unless AllowMergeCommits=true.
	runTestGit(t, fx.workDir, "merge", "--no-ff", "-m", "merge A into B", commitA)
	mergeHead := runTestGit(t, fx.workDir, "rev-parse", "HEAD")
	mergeTree := runTestGit(t, fx.workDir, "rev-parse", "HEAD^{tree}")
	mergeBundlePath := filepath.Join(t.TempDir(), "merge.bundle")
	runTestGit(t, fx.workDir, "bundle", "create", mergeBundlePath, fx.baseSHA+"..refs/heads/factory/diverged")
	mergeBytes, _ := os.ReadFile(mergeBundlePath)

	if _, err := VerifyBundle(ctx, BundleVerifyRequest{
		BaseRepoDir:       fx.baseRepo,
		PatchBundle:       mergeBytes,
		Manifest:          review.TurnManifest{BaseSHA: fx.baseSHA, HeadSHA: mergeHead, TreeSHA: mergeTree},
		ExpectedBaseSHA:   fx.baseSHA,
		ExpectedRef:       "refs/heads/factory/diverged",
		AllowMergeCommits: false,
	}); err == nil {
		t.Fatal("expected merge commit to be rejected")
	}
}

func TestClassifyTurnArtifactOutcome(t *testing.T) {
	base := strings.Repeat("1", 40)
	head := strings.Repeat("2", 40)

	if out, _ := ClassifyTurnArtifactOutcome(review.TurnManifest{TimedOut: true}, false); out != TurnOutcomeTimedOut {
		t.Errorf("timed out = %q", out)
	}
	if out, _ := ClassifyTurnArtifactOutcome(review.TurnManifest{ExitCode: 1}, false); out != TurnOutcomeFailedManifest {
		t.Errorf("exit 1 = %q", out)
	}
	if out, _ := ClassifyTurnArtifactOutcome(review.TurnManifest{BaseSHA: base, HeadSHA: base}, false); out != TurnOutcomeEmptyPatch {
		t.Errorf("equal base/head = %q", out)
	}
	if out, _ := ClassifyTurnArtifactOutcome(review.TurnManifest{BaseSHA: base, HeadSHA: head}, false); out != TurnOutcomeFailedManifest {
		t.Errorf("missing patch bundle = %q", out)
	}
	if out, _ := ClassifyTurnArtifactOutcome(review.TurnManifest{BaseSHA: base, HeadSHA: head}, true); out != TurnOutcomeChanges {
		t.Errorf("valid changes = %q", out)
	}
}

func TestVerifyBundleAcceptsShallowBaseBundle(t *testing.T) {
	ctx := context.Background()
	fx := newBundleFixture(t)

	// Add a second commit on main so a --depth=1 fetch omits the root parent.
	if err := os.WriteFile(filepath.Join(fx.workDir, "README.md"), []byte("v2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, fx.workDir, "add", "README.md")
	runTestGit(t, fx.workDir, "commit", "-qm", "second base commit")
	shallowBaseSHA := runTestGit(t, fx.workDir, "rev-parse", "HEAD")
	runTestGit(t, fx.workDir, "push", "-q", fx.baseRepo, "HEAD:refs/heads/main")

	shallowBare := filepath.Join(t.TempDir(), "shallow-base.git")
	runTestGit(t, t.TempDir(), "init", "--bare", "-q", shallowBare)
	runTestGit(t, shallowBare, "fetch", "--no-tags", "--depth=1", "file://"+fx.baseRepo, "refs/heads/main:refs/heads/main")
	runTestGit(t, shallowBare, "symbolic-ref", "HEAD", "refs/heads/main")
	baseBundlePath := filepath.Join(t.TempDir(), "base.bundle")
	runTestGit(t, shallowBare, "bundle", "create", baseBundlePath, "HEAD", "refs/heads/main")
	baseBundleBytes, err := os.ReadFile(baseBundlePath)
	if err != nil {
		t.Fatal(err)
	}

	// Create a candidate commit on top of shallowBaseSHA.
	runTestGit(t, fx.workDir, "checkout", "-q", "-b", "factory/shallow-test", shallowBaseSHA)
	if err := os.WriteFile(filepath.Join(fx.workDir, "change.txt"), []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, fx.workDir, "add", "change.txt")
	runTestGit(t, fx.workDir, "commit", "-qm", "feat: shallow change")
	headSHA := runTestGit(t, fx.workDir, "rev-parse", "HEAD")
	treeSHA := runTestGit(t, fx.workDir, "rev-parse", "HEAD^{tree}")
	patchPath := filepath.Join(t.TempDir(), "patch.bundle")
	runTestGit(t, fx.workDir, "bundle", "create", patchPath, shallowBaseSHA+"..refs/heads/factory/shallow-test")
	patchBytes, err := os.ReadFile(patchPath)
	if err != nil {
		t.Fatal(err)
	}

	verified, err := VerifyBundle(ctx, BundleVerifyRequest{
		BaseBundle:      baseBundleBytes,
		PatchBundle:     patchBytes,
		Manifest:        review.TurnManifest{BaseSHA: shallowBaseSHA, HeadSHA: headSHA, TreeSHA: treeSHA},
		ExpectedBaseSHA: shallowBaseSHA,
		ExpectedRef:     "refs/heads/factory/shallow-test",
	})
	if err != nil {
		t.Fatalf("VerifyBundle(shallow base.bundle): %v", err)
	}
	if verified.HeadSHA != headSHA || verified.TreeSHA != treeSHA || len(verified.ChangedFilePaths) != 1 || verified.ChangedFilePaths[0] != "change.txt" {
		t.Fatalf("unexpected verified bundle: %+v", verified)
	}
}
