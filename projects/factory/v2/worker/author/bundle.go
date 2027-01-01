// invariant: HOME-404-1

package author

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

// BundleVerifyRequest describes a patch.bundle verification inside a fresh
// hookless bare repository.
type BundleVerifyRequest struct {
	BaseBundle             []byte
	BaseRepoDir            string
	PatchBundle            []byte
	Manifest               review.TurnManifest
	ExpectedBaseSHA        string
	ExpectedRef            string
	ExpectedParentSHA      string
	PrePushReviewedHeadSHA string
	AllowForce             bool
	AllowMergeCommits      bool
	KeepBareRepo           bool
	// WithDiffs adds the diff and the line counts to each changed file.
	WithDiffs     bool
	WithPRContext bool
	// Diff receives the unified diff of the verified commits before cleanup.
	Diff io.Writer
}

// VerifiedBundle holds the cryptographically verified Git identities extracted
// from patch.bundle inside a fresh bare repository.
type VerifiedBundle struct {
	BareRepoDir      string
	BaseSHA          string
	HeadSHA          string
	TreeSHA          string
	BundleRef        string
	ChangedFiles     []review.PullRequestFile
	ChangedFilePaths []string
	EmptyPatch       bool
	CommitMessage    string
	CommitMessages   []string
	ShortStat        string
}

// ClassifyTurnArtifactOutcome replaces HOME-1524-1 blind idle retries with
// explicit manifest and bundle classification.
func ClassifyTurnArtifactOutcome(manifest review.TurnManifest, hasPatchBundle bool) (string, string) {
	if manifest.TimedOut {
		return TurnOutcomeTimedOut, "author turn timed out"
	}
	if manifest.ExitCode != 0 {
		return TurnOutcomeFailedManifest, fmt.Sprintf("author turn exited with status %d", manifest.ExitCode)
	}
	head := strings.TrimSpace(manifest.HeadSHA)
	base := strings.TrimSpace(manifest.BaseSHA)
	if !hasPatchBundle {
		if head != "" && base != "" && head == base {
			return TurnOutcomeEmptyPatch, "author turn produced no commits beyond base_sha"
		}
		return TurnOutcomeFailedManifest, "manifest missing patch.bundle artifact"
	}
	if head == "" {
		return TurnOutcomeFailedManifest, "manifest missing head_sha"
	}
	if base != "" && head == base {
		return TurnOutcomeEmptyPatch, "author turn head_sha equals base_sha"
	}
	return TurnOutcomeChanges, ""
}

// VerifyBundle unpacks patch.bundle inside a fresh bare repository with hooks
// disabled (core.hooksPath=/dev/null), runs `git bundle verify`, confirms
// ancestry from pinned base_sha, confirms exact commit and tree SHAs match
// manifest.json, rejects unexpected refs, rejects non-fast-forward updates
// unless AllowForce is set, and rejects any rebase after pre-push review.
func VerifyBundle(ctx context.Context, req BundleVerifyRequest) (*VerifiedBundle, error) {
	baseSHA := strings.ToLower(strings.TrimSpace(req.ExpectedBaseSHA))
	if !isFullGitSHA(baseSHA) {
		return nil, fmt.Errorf("bundle verify: invalid expected base_sha %q", req.ExpectedBaseSHA)
	}
	expectedRef := strings.TrimSpace(req.ExpectedRef)
	if expectedRef == "" {
		return nil, errors.New("bundle verify: expected_ref is required")
	}
	if !isAllowedBundleTargetRef(expectedRef) {
		return nil, fmt.Errorf("bundle verify: disallowed expected ref %q", expectedRef)
	}
	if len(req.PatchBundle) == 0 {
		return nil, errors.New("bundle verify: empty patch.bundle")
	}
	if req.Manifest.TimedOut {
		return nil, errors.New("bundle verify: manifest reports timed_out turn")
	}
	if req.Manifest.ExitCode != 0 {
		return nil, fmt.Errorf("bundle verify: manifest reports non-zero exit_code %d", req.Manifest.ExitCode)
	}
	manifestHead := strings.ToLower(strings.TrimSpace(req.Manifest.HeadSHA))
	if !isFullGitSHA(manifestHead) {
		return nil, fmt.Errorf("bundle verify: invalid manifest head_sha %q", req.Manifest.HeadSHA)
	}
	manifestTree := strings.ToLower(strings.TrimSpace(req.Manifest.TreeSHA))
	if !isFullGitSHA(manifestTree) {
		return nil, fmt.Errorf("bundle verify: invalid manifest tree_sha %q", req.Manifest.TreeSHA)
	}
	if mb := strings.ToLower(strings.TrimSpace(req.Manifest.BaseSHA)); mb != "" && mb != baseSHA {
		return nil, fmt.Errorf("bundle verify: manifest base_sha %s does not match pinned %s", mb, baseSHA)
	}
	if reviewed := strings.ToLower(strings.TrimSpace(req.PrePushReviewedHeadSHA)); reviewed != "" && reviewed != manifestHead {
		return nil, fmt.Errorf("%w: reviewed %s vs candidate %s", ErrRebaseAfterPrePushReview, reviewed, manifestHead)
	}

	workDir, err := os.MkdirTemp("", "factory-author-verify-*")
	if err != nil {
		return nil, fmt.Errorf("bundle verify: create temp dir: %w", err)
	}
	keepDir := false
	defer func() {
		if !keepDir {
			_ = os.RemoveAll(workDir)
		}
	}()

	bareDir := filepath.Join(workDir, "repo.git")
	if _, err := runGit(ctx, workDir, "init", "--bare", "-q", bareDir); err != nil {
		return nil, fmt.Errorf("bundle verify: git init --bare: %w", err)
	}
	// Explicitly lock hooksPath to /dev/null on the bare repo config as well as CLI flags.
	if _, err := runGit(ctx, bareDir, "config", "core.hooksPath", "/dev/null"); err != nil {
		return nil, fmt.Errorf("bundle verify: disable hooks: %w", err)
	}

	// Seed the bare repo with base objects from either BaseBundle or BaseRepoDir.
	switch {
	case len(req.BaseBundle) > 0:
		basePath := filepath.Join(workDir, "base.bundle")
		if err := os.WriteFile(basePath, req.BaseBundle, 0o600); err != nil {
			return nil, fmt.Errorf("bundle verify: write base.bundle: %w", err)
		}
		if _, err := runGit(ctx, bareDir, "bundle", "verify", basePath); err != nil {
			return nil, fmt.Errorf("bundle verify: base bundle verify failed: %w", err)
		}
		unbundleOut, err := runGit(ctx, bareDir, "bundle", "unbundle", basePath)
		if err != nil {
			return nil, fmt.Errorf("bundle verify: unbundle base.bundle: %w", err)
		}
		if err := markShallowBoundaryIfMissingParents(ctx, bareDir, unbundleOut, baseSHA); err != nil {
			return nil, fmt.Errorf("bundle verify: mark shallow base boundary: %w", err)
		}
	case strings.TrimSpace(req.BaseRepoDir) != "":
		if _, err := runGit(ctx, bareDir, "fetch", "--no-tags", req.BaseRepoDir, "refs/heads/*:refs/factory-base/heads/*"); err != nil {
			return nil, fmt.Errorf("bundle verify: fetch base repo: %w", err)
		}
	default:
		return nil, errors.New("bundle verify: base bundle or base repo dir is required")
	}

	if _, err := runGit(ctx, bareDir, "cat-file", "-e", baseSHA+"^{commit}"); err != nil {
		return nil, fmt.Errorf("bundle verify: pinned base_sha %s missing from base repository", baseSHA)
	}

	patchPath := filepath.Join(workDir, "patch.bundle")
	if err := os.WriteFile(patchPath, req.PatchBundle, 0o600); err != nil {
		return nil, fmt.Errorf("bundle verify: write patch.bundle: %w", err)
	}

	// 1. Verify bundle prerequisites and pack integrity with hooks disabled.
	if _, err := runGit(ctx, bareDir, "bundle", "verify", patchPath); err != nil {
		return nil, fmt.Errorf("bundle verify: git bundle verify failed: %w", err)
	}

	// 2. Inspect advertised refs and reject unexpected or multiple refs.
	headsOut, err := runGit(ctx, bareDir, "bundle", "list-heads", patchPath)
	if err != nil {
		return nil, fmt.Errorf("bundle verify: git bundle list-heads failed: %w", err)
	}
	bundleRef, bundleHeadSHA, err := parseSingleBundleHead(headsOut, expectedRef)
	if err != nil {
		return nil, err
	}
	if bundleHeadSHA != manifestHead {
		return nil, fmt.Errorf("bundle verify: bundle head_sha %s does not match manifest %s", bundleHeadSHA, manifestHead)
	}

	// 3. Unbundle strictly into a quarantined local ref inside the bare repo.
	const verifiedRef = "refs/factory-verified/head"
	if _, err := runGit(ctx, bareDir, "fetch", "--no-tags", patchPath, bundleRef+":"+verifiedRef); err != nil {
		return nil, fmt.Errorf("bundle verify: fetch patch.bundle ref %s: %w", bundleRef, err)
	}

	actualHead, err := runGit(ctx, bareDir, "rev-parse", "--verify", verifiedRef+"^{commit}")
	if err != nil {
		return nil, fmt.Errorf("bundle verify: rev-parse head commit: %w", err)
	}
	actualHead = strings.ToLower(strings.TrimSpace(actualHead))
	if actualHead != manifestHead {
		return nil, fmt.Errorf("bundle verify: unbundled head_sha %s != manifest %s", actualHead, manifestHead)
	}

	actualTree, err := runGit(ctx, bareDir, "rev-parse", "--verify", verifiedRef+"^{tree}")
	if err != nil {
		return nil, fmt.Errorf("bundle verify: rev-parse head tree: %w", err)
	}
	actualTree = strings.ToLower(strings.TrimSpace(actualTree))
	if actualTree != manifestTree {
		return nil, fmt.Errorf("bundle verify: unbundled tree_sha %s != manifest %s", actualTree, manifestTree)
	}

	// 4. Confirm ancestry from pinned base_sha.
	if _, err := runGit(ctx, bareDir, "merge-base", "--is-ancestor", baseSHA, actualHead); err != nil {
		return nil, fmt.Errorf("bundle verify: head %s is not a descendant of pinned base_sha %s", actualHead, baseSHA)
	}

	// 5. Reject non-fast-forward updates against ExpectedParentSHA when AllowForce is false.
	if parent := strings.ToLower(strings.TrimSpace(req.ExpectedParentSHA)); parent != "" {
		if !isFullGitSHA(parent) {
			return nil, fmt.Errorf("bundle verify: invalid expected_parent_sha %q", req.ExpectedParentSHA)
		}
		if !req.AllowForce {
			if _, err := runGit(ctx, bareDir, "merge-base", "--is-ancestor", parent, actualHead); err != nil {
				return nil, fmt.Errorf("bundle verify: non-fast-forward update from %s to %s rejected", parent, actualHead)
			}
		}
	}

	// 6. Reject merge commits unless explicitly allowed (homelab merges by rebase).
	if !req.AllowMergeCommits {
		mergeCount, err := runGit(ctx, bareDir, "rev-list", "--merges", "--count", baseSHA+".."+actualHead)
		if err != nil {
			return nil, fmt.Errorf("bundle verify: count merge commits: %w", err)
		}
		if strings.TrimSpace(mergeCount) != "0" {
			return nil, fmt.Errorf("bundle verify: candidate contains %s merge commit(s); rebase-only branch required", strings.TrimSpace(mergeCount))
		}
	}

	// 7. Re-check pre-push reviewed head against verified commit SHA.
	if reviewed := strings.ToLower(strings.TrimSpace(req.PrePushReviewedHeadSHA)); reviewed != "" && reviewed != actualHead {
		return nil, fmt.Errorf("%w: reviewed %s vs unbundled %s", ErrRebaseAfterPrePushReview, reviewed, actualHead)
	}

	// 8. Compute changed files and detect empty patch cleanly.
	baseTree, err := runGit(ctx, bareDir, "rev-parse", "--verify", baseSHA+"^{tree}")
	if err != nil {
		return nil, fmt.Errorf("bundle verify: rev-parse base tree: %w", err)
	}
	emptyPatch := actualHead == baseSHA || strings.EqualFold(strings.TrimSpace(baseTree), actualTree)

	changedFiles, changedPaths, err := changedFilesBetween(ctx, bareDir, baseSHA, actualHead)
	if err != nil {
		return nil, fmt.Errorf("bundle verify: list changed files: %w", err)
	}
	if req.WithDiffs {
		if err := addDiffs(ctx, bareDir, baseSHA, actualHead, changedFiles); err != nil {
			return nil, fmt.Errorf("bundle verify: diff: %w", err)
		}
	}
	if req.Diff != nil {
		if err := runGitTo(ctx, bareDir, req.Diff, "diff", "-M", "--no-color", "--no-ext-diff", "--no-textconv", baseSHA, actualHead); err != nil {
			return nil, fmt.Errorf("bundle verify: diff: %w", err)
		}
	}

	res := &VerifiedBundle{
		BaseSHA:          baseSHA,
		HeadSHA:          actualHead,
		TreeSHA:          actualTree,
		BundleRef:        bundleRef,
		ChangedFiles:     changedFiles,
		ChangedFilePaths: changedPaths,
		EmptyPatch:       emptyPatch,
	}
	if req.WithPRContext {
		// Read coder commits oldest-first so round-2 fix commits preserve the
		// original rationale while newer commits can update trailers. When
		// pre-bundle auto-repair added a trailing mechanical commit, exclude it.
		revRange := baseSHA + ".." + actualHead
		if req.Manifest.PreBundle.Status == "repaired" {
			countRaw, cErr := runGit(ctx, bareDir, "rev-list", "--count", revRange)
			if cErr != nil {
				return nil, fmt.Errorf("bundle verify: commit count: %w", cErr)
			}
			if n := strings.TrimSpace(countRaw); n != "0" && n != "1" {
				revRange = baseSHA + ".." + actualHead + "~1"
			}
		}
		rawMsgs, mErr := runGit(ctx, bareDir, "log", "--reverse", "--format=%B%x00", revRange)
		if mErr != nil {
			return nil, fmt.Errorf("bundle verify: commit message: %w", mErr)
		}
		for part := range strings.SplitSeq(rawMsgs, "\x00") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				res.CommitMessages = append(res.CommitMessages, trimmed)
			}
		}
		if len(res.CommitMessages) > 0 {
			res.CommitMessage = res.CommitMessages[0]
		}
		res.ShortStat, err = runGit(ctx, bareDir, "diff", "--shortstat", "--no-ext-diff", "--no-textconv", baseSHA, actualHead)
		if err != nil {
			return nil, fmt.Errorf("bundle verify: shortstat: %w", err)
		}
	}
	if req.KeepBareRepo {
		keepDir = true
		res.BareRepoDir = bareDir
	}
	return res, nil
}

func parseSingleBundleHead(raw, expectedRef string) (string, string, error) {
	var heads [][2]string
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return "", "", fmt.Errorf("bundle verify: malformed bundle head line %q", line)
		}
		heads = append(heads, [2]string{strings.ToLower(fields[0]), fields[1]})
	}
	if len(heads) != 1 {
		return "", "", fmt.Errorf("bundle verify: expected exactly 1 ref in patch.bundle, got %d", len(heads))
	}
	sha, ref := heads[0][0], heads[0][1]
	if !isFullGitSHA(sha) {
		return "", "", fmt.Errorf("bundle verify: invalid commit sha %q in bundle", sha)
	}
	if ref != expectedRef && ref != "HEAD" {
		return "", "", fmt.Errorf("bundle verify: unexpected ref %q in patch.bundle (expected %q or HEAD)", ref, expectedRef)
	}
	return ref, sha, nil
}

func isAllowedBundleTargetRef(ref string) bool {
	if !strings.HasPrefix(ref, "refs/heads/") {
		return false
	}
	branch := strings.TrimPrefix(ref, "refs/heads/")
	if branch == "" || branch == "main" || branch == "master" {
		return false
	}
	if strings.Contains(branch, "..") || strings.ContainsAny(branch, " \t\r\n~^:?*[\\") {
		return false
	}
	return true
}

func isFullGitSHA(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func changedFilesBetween(ctx context.Context, bareDir, baseSHA, headSHA string) ([]review.PullRequestFile, []string, error) {
	// Use --raw so each changed file includes its exact git blob SHA, matching
	// GitHub's PullRequestFile.SHA used by review-apply's ComputeBasisHash.
	// With -z git does not quote the paths.
	out, err := runGit(ctx, bareDir, "diff-tree", "--no-commit-id", "-r", "-M", "--raw", "--no-abbrev", "-z", baseSHA, headSHA)
	if err != nil {
		return nil, nil, err
	}
	var files []review.PullRequestFile
	var paths []string
	for fields := strings.Split(out, "\x00"); len(fields) >= 2; {
		metaFields := strings.Fields(fields[0])
		if len(metaFields) < 5 {
			return nil, nil, fmt.Errorf("git diff-tree: unexpected entry %q", fields[0])
		}
		newBlobSHA := strings.ToLower(metaFields[3])
		code := metaFields[4]
		pathFields := fields[1:2]
		if strings.HasPrefix(code, "R") && len(fields) >= 3 {
			pathFields = fields[1:3]
		}
		fields = fields[1+len(pathFields):]
		switch {
		case strings.HasPrefix(code, "R") && len(pathFields) >= 2:
			files = append(files, review.PullRequestFile{
				Path:         pathFields[1],
				PreviousPath: pathFields[0],
				Status:       "renamed",
				SHA:          newBlobSHA,
			})
			paths = append(paths, pathFields[1])
		case code == "A":
			files = append(files, review.PullRequestFile{
				Path:   pathFields[0],
				Status: "added",
				SHA:    newBlobSHA,
			})
			paths = append(paths, pathFields[0])
		case code == "D":
			files = append(files, review.PullRequestFile{
				Path:   pathFields[0],
				Status: "removed",
				SHA:    "",
			})
		default:
			files = append(files, review.PullRequestFile{
				Path:   pathFields[0],
				Status: "modified",
				SHA:    newBlobSHA,
			})
			paths = append(paths, pathFields[0])
		}
	}
	return files, paths, nil
}

// addDiffs gives each file its diff as GitHub does: from the first hunk, and
// empty for a file without one. files is in the order of git.
func addDiffs(ctx context.Context, bareDir, baseSHA, headSHA string, files []review.PullRequestFile) error {
	out, err := runGit(ctx, bareDir, "diff", "-M", "--no-color", "--no-ext-diff", "--no-textconv", baseSHA, headSHA)
	if err != nil {
		return err
	}
	const start = "diff --git "
	var names, diffs []string
	for part := range strings.SplitSeq("\n"+out, "\n"+start) {
		name, body, _ := strings.Cut(part, "\n")
		_, hunks, ok := strings.Cut("\n"+body, "\n@@")
		if ok {
			hunks = "@@" + hunks
		}
		switch {
		case name == "":
		case len(names) > 0 && names[len(names)-1] == name:
			// git shows a file that becomes a link as two diffs.
			diffs[len(diffs)-1] += "\n" + hunks
		default:
			names, diffs = append(names, name), append(diffs, hunks)
		}
	}
	if len(diffs) != len(files) {
		return nil // the reviewer reads the files
	}
	for i := range files {
		files[i].Patch = diffs[i]
		for line := range strings.Lines(diffs[i]) {
			switch line[0] {
			case '+':
				files[i].Additions++
			case '-':
				files[i].Deletions++
			}
		}
	}
	return nil
}

// BuildBaseBundle creates a git bundle containing the pinned base commit (and
// history) either from a local bare mirror (baseRepoDir) or by fetching from
// GitHub HTTPS using short-lived installation tokens when BaseRepoDir is unset.
func BuildBaseBundle(ctx context.Context, baseRepoDir, repository, baseRef, baseSHA string, tokens TokenSource) ([]byte, string, error) {
	workDir, err := os.MkdirTemp("", "factory-base-bundle-*")
	if err != nil {
		return nil, "", fmt.Errorf("base bundle: create temp dir: %w", err)
	}
	defer os.RemoveAll(workDir)

	bundlePath := filepath.Join(workDir, "base.bundle")
	ref := strings.TrimSpace(baseRef)
	if ref == "" {
		ref = "main"
	}
	shortRef := strings.TrimPrefix(ref, "refs/heads/")
	fullRef := "refs/heads/" + shortRef
	targetSHA := strings.ToLower(strings.TrimSpace(baseSHA))

	if strings.TrimSpace(baseRepoDir) != "" {
		rev := targetSHA
		if rev == "" {
			rev = fullRef
		}
		resolved, err := runGit(ctx, baseRepoDir, "rev-parse", "--verify", rev+"^{commit}")
		if err != nil {
			return nil, "", fmt.Errorf("base bundle: resolve %s in %s: %w", rev, baseRepoDir, err)
		}
		resolved = strings.ToLower(strings.TrimSpace(resolved))
		bareDir := filepath.Join(workDir, "mirror.git")
		if _, err := runGit(ctx, workDir, "init", "--bare", "-q", bareDir); err != nil {
			return nil, "", fmt.Errorf("base bundle: init bare: %w", err)
		}
		if _, err := runGit(ctx, bareDir, "fetch", "--no-tags", baseRepoDir, resolved+":"+fullRef); err != nil {
			if _, err2 := runGit(ctx, bareDir, "fetch", "--no-tags", baseRepoDir, "refs/heads/*:refs/heads/*"); err2 != nil {
				return nil, "", fmt.Errorf("base bundle: fetch local mirror: %w", err)
			}
		}
		if _, err := runGit(ctx, bareDir, "update-ref", fullRef, resolved); err != nil {
			return nil, "", fmt.Errorf("base bundle: pin %s: %w", fullRef, err)
		}
		if _, err := runGit(ctx, bareDir, "symbolic-ref", "HEAD", fullRef); err != nil {
			return nil, "", fmt.Errorf("base bundle: set HEAD: %w", err)
		}
		if _, err := runGit(ctx, bareDir, "bundle", "create", bundlePath, "HEAD", fullRef); err != nil {
			return nil, "", fmt.Errorf("base bundle: create from local mirror: %w", err)
		}
		raw, err := os.ReadFile(bundlePath)
		if err != nil {
			return nil, "", fmt.Errorf("base bundle: read bundle: %w", err)
		}
		return raw, resolved, nil
	}

	if strings.TrimSpace(repository) == "" {
		return nil, "", errors.New("base bundle: repository or base repo dir is required")
	}
	bareDir := filepath.Join(workDir, "remote.git")
	if _, err := runGit(ctx, workDir, "init", "--bare", "-q", bareDir); err != nil {
		return nil, "", fmt.Errorf("base bundle: init bare: %w", err)
	}
	remoteURL := fmt.Sprintf("https://github.com/%s.git", strings.TrimSuffix(strings.TrimSpace(repository), ".git"))
	extraArgs := []string{}
	if tokens != nil {
		tok, err := tokens.Token(ctx, repository)
		if err != nil {
			return nil, "", fmt.Errorf("base bundle: mint github token: %w", err)
		}
		basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + tok))
		extraArgs = append(extraArgs, "-c", "http.https://github.com/.extraHeader=Authorization: Basic "+basic)
	}

	fetchSpec := fullRef + ":" + fullRef
	fetchArgs := append(append([]string{}, extraArgs...), "fetch", "--no-tags", "--depth=1", remoteURL, fetchSpec)
	if _, err := runGit(ctx, bareDir, fetchArgs...); err != nil {
		return nil, "", fmt.Errorf("base bundle: fetch %s %s: %w", repository, fullRef, err)
	}
	if targetSHA != "" {
		if _, err := runGit(ctx, bareDir, "cat-file", "-e", targetSHA+"^{commit}"); err != nil {
			// Fallback to direct SHA fetch if pinned commit differs from branch tip.
			shaArgs := append(append([]string{}, extraArgs...), "fetch", "--no-tags", "--depth=1", remoteURL, targetSHA)
			if _, err2 := runGit(ctx, bareDir, shaArgs...); err2 != nil {
				return nil, "", fmt.Errorf("base bundle: fetch pinned %s: %w", targetSHA, err2)
			}
		}
		if _, err := runGit(ctx, bareDir, "update-ref", fullRef, targetSHA); err != nil {
			return nil, "", fmt.Errorf("base bundle: pin %s: %w", fullRef, err)
		}
	}
	resolved, err := runGit(ctx, bareDir, "rev-parse", "--verify", fullRef+"^{commit}")
	if err != nil {
		return nil, "", fmt.Errorf("base bundle: rev-parse %s: %w", fullRef, err)
	}
	resolved = strings.ToLower(strings.TrimSpace(resolved))
	if _, err := runGit(ctx, bareDir, "symbolic-ref", "HEAD", fullRef); err != nil {
		return nil, "", fmt.Errorf("base bundle: set HEAD: %w", err)
	}
	if _, err := runGit(ctx, bareDir, "bundle", "create", bundlePath, "HEAD", fullRef); err != nil {
		return nil, "", fmt.Errorf("base bundle: create: %w", err)
	}
	raw, err := os.ReadFile(bundlePath)
	if err != nil {
		return nil, "", fmt.Errorf("base bundle: read: %w", err)
	}
	return raw, resolved, nil
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	var stdout bytes.Buffer
	if err := runGitTo(ctx, dir, &stdout, args...); err != nil {
		return "", err
	}
	return stdout.String(), nil
}

func runGitTo(ctx context.Context, dir string, stdout io.Writer, args ...string) error {
	fullArgs := append([]string{"--no-replace-objects", "-c", "core.hooksPath=/dev/null"}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=/usr/bin:/bin",
		"HOME=/nonexistent",
		"LANG=C",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_NO_REPLACE_OBJECTS=1",
	}
	var stderr bytes.Buffer
	cmd.Stdout = stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// baseBundleHead reads the base commit of a bundle that BuildBaseBundle made.
func baseBundleHead(bundle []byte) (string, error) {
	header, _, _ := bytes.Cut(bundle, []byte("\n\n"))
	for line := range strings.Lines(string(header[:min(len(header), 4096)])) {
		if sha, ok := strings.CutSuffix(strings.TrimSpace(line), " HEAD"); ok && isFullGitSHA(sha) {
			return sha, nil
		}
	}
	return "", errors.New("the stored base bundle names no HEAD")
}

// markShallowBoundaryIfMissingParents registers shallow graft commits in bareDir
// when an unbundled base.bundle was built from a --depth=1 fetch (missing parent
// commits). Full-history bundles have all parents present and leave bareDir
// non-shallow.
func markShallowBoundaryIfMissingParents(ctx context.Context, bareDir, unbundleOut, preferredSHA string) error {
	var headSHA, firstSHA string
	matchedPreferred := ""
	for _, line := range strings.Split(unbundleOut, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		sha := strings.ToLower(fields[0])
		ref := fields[1]
		if firstSHA == "" {
			firstSHA = sha
		}
		if preferredSHA != "" && sha == preferredSHA {
			matchedPreferred = sha
		}
		if ref == "HEAD" {
			headSHA = sha
		}
	}
	target := matchedPreferred
	if target == "" {
		target = headSHA
	}
	if target == "" {
		target = firstSHA
	}
	if target == "" {
		return errors.New("base bundle advertised no refs")
	}
	parentsOut, err := runGit(ctx, bareDir, "rev-parse", target+"^@")
	if err == nil {
		for _, p := range strings.Fields(parentsOut) {
			if _, err := runGit(ctx, bareDir, "cat-file", "-e", p+"^{commit}"); err != nil {
				if writeErr := os.WriteFile(filepath.Join(bareDir, "shallow"), []byte(target+"\n"), 0o600); writeErr != nil {
					return writeErr
				}
				break
			}
		}
	}
	_, err = runGit(ctx, bareDir, "update-ref", "refs/factory-base/HEAD", target)
	return err
}
