package review

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
)

// The refs of the repository that workspaceBundles makes.
const (
	bundleBaseRef = "refs/factory/base"
	bundleHeadRef = "refs/factory/head"
)

// The blobs that keep the bundles for a retry. The turn agent writes no blob with
// these names.
const (
	stagedBaseBlob  = "staged/base.bundle"
	stagedPatchBlob = "staged/patch.bundle"
)

// headDepths are the depths of the fetches that look for the merge base.
var headDepths = []int{32, 256, 2048}

var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// stageWorkspace stages the files that the reviewer reads: with FullCheckout the
// whole repository at the head of the PR, and else the changed files only. Both
// have the diff in .factory-review/pr.patch, but for a change that ownsReviewDir.
//
// Codex loads AGENTS.md, skills and settings from its workspace, and no flag of
// turn-agent stops that. So a Codex reviewer never gets the repository, and no
// file of the change that controls an agent. The review of such a change then
// fails its coverage check.
//
// dir is the directory of a later request to a resident actor, or empty. Its bundles
// replace the workspace of the last head.
func (a *ReviewApplyActivities) stageWorkspace(ctx context.Context, turnID, dir, cli, owner, repo string, pr *PullRequest, mergeBase string, files []PullRequestFile) ([]activities.InputRef, error) {
	var refs []activities.InputRef
	put := func(name string, data []byte, contentType string) error {
		if len(data) == 0 {
			return nil
		}
		ref, err := a.Artifacts.PutInput(ctx, turnID, dir+name, data, contentType)
		if err != nil {
			return fmt.Errorf("stage %s: %w", dir+name, err)
		}
		refs = append(refs, ref)
		return nil
	}

	if isCodex(cli) {
		files = slices.DeleteFunc(slices.Clone(files), controlsAgent)
	}
	if !a.fullCheckout(cli) {
		archive, err := a.buildReviewWorkspaceArchive(ctx, owner, repo, pr.HeadSHA, files)
		if err != nil {
			return nil, fmt.Errorf("build untracked.tar.gz: %w", err)
		}
		err = put("untracked.tar.gz", archive, "application/gzip")
		return refs, err
	}

	base, patch, err := a.workspaceBundles(ctx, turnID, dir, owner+"/"+repo, pr, mergeBase)
	if err != nil {
		return nil, fmt.Errorf("build the bundles of %s: %w", pr.HeadSHA, err)
	}
	archive, err := PatchArchive(files)
	if err != nil {
		return nil, fmt.Errorf("build untracked.tar.gz: %w", err)
	}
	err = errors.Join(
		put("base.bundle", base, "application/octet-stream"),
		put("patch.bundle", patch, "application/octet-stream"),
		put("untracked.tar.gz", archive, "application/gzip"),
	)
	return refs, err
}

// workspaceBundles gives the bundles from which turn-agent checks out the head.
//
// factory-artifacts refuses other bytes under a name that it has, and git can
// pack the same commits again in another way. So the blobs come first, with
// base.bundle last, and a retry uses them.
func (a *ReviewApplyActivities) workspaceBundles(ctx context.Context, turnID, dir, repository string, pr *PullRequest, mergeBase string) (base, patch []byte, err error) {
	stagedBaseBlob, stagedPatchBlob := dir+stagedBaseBlob, dir+stagedPatchBlob
	blob := func(name string) ([]byte, error) {
		data, err := a.Artifacts.GetBlob(ctx, turnID, name)
		if isNotFoundErr(err) {
			return nil, nil
		}
		return data, err
	}
	if base, err = blob(stagedBaseBlob); err != nil {
		return nil, nil, err
	}
	if patch, err = blob(stagedPatchBlob); err != nil {
		return nil, nil, err
	}
	if len(base) > 0 {
		baseHead, _ := bundleRange(base)
		if baseHead == pr.HeadSHA {
			return base, nil, nil
		}
		if head, from := bundleRange(patch); head == pr.HeadSHA && slices.Equal(from, []string{baseHead}) {
			return base, patch, nil
		}
		return nil, nil, errors.New("the stored bundles are of another commit")
	}

	newBase, newPatch, err := a.buildBundles(ctx, repository, pr, mergeBase)
	if err != nil {
		return nil, nil, err
	}
	if len(newPatch) > 0 {
		head, from := bundleRange(patch)
		if head != pr.HeadSHA || !slices.Equal(from, []string{mergeBase}) {
			patch = newPatch
			if _, err := a.Artifacts.PutBlob(ctx, turnID, stagedPatchBlob, patch, "application/octet-stream"); err != nil {
				return nil, nil, fmt.Errorf("store patch.bundle: %w", err)
			}
		}
	} else {
		patch = nil
	}
	if _, err := a.Artifacts.PutBlob(ctx, turnID, stagedBaseBlob, newBase, "application/octet-stream"); err != nil {
		return nil, nil, fmt.Errorf("store base.bundle: %w", err)
	}
	return newBase, patch, nil
}

// bundleRange reads the header of a bundle: the commit of its HEAD, and the
// commits that a repository must have before it takes the bundle.
func bundleRange(bundle []byte) (head string, from []string) {
	header, _, _ := bytes.Cut(bundle, []byte("\n\n"))
	for line := range strings.Lines(string(header)) {
		line = strings.TrimSpace(line)
		if sha, ok := strings.CutSuffix(line, " HEAD"); ok {
			head = sha
		} else if sha, ok := strings.CutPrefix(line, "-"); ok {
			sha, _, _ = strings.Cut(sha, " ")
			from = append(from, sha)
		}
	}
	return head, from
}

// buildBundles makes base.bundle with the merge base alone, and patch.bundle with
// the commits from there to the head.
//
// turn-agent has no commit before base.bundle, so it cannot take a range with a
// merge of another line of history. Then, and when the merge base is too far
// away, base.bundle has the head itself and there is no patch.bundle.
func (a *ReviewApplyActivities) buildBundles(ctx context.Context, repository string, pr *PullRequest, mergeBase string) (base, patch []byte, err error) {
	head := pr.HeadSHA
	if !fullSHA.MatchString(head) || !fullSHA.MatchString(mergeBase) {
		return nil, nil, fmt.Errorf("%q and %q are not two commits", mergeBase, head)
	}
	dir, err := os.MkdirTemp("", "factory-review-bundles-*")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(dir)
	src, err := a.newBundleSource(ctx, dir, repository)
	if err != nil {
		return nil, nil, err
	}

	// A PR from a fork has its head only under refs/pull.
	headRefs := []string{fmt.Sprintf("refs/pull/%d/head", pr.Number), "refs/heads/" + pr.HeadRef}
	if head == mergeBase {
		if err := src.fetch(ctx, head, bundleHeadRef, 1, headRefs); err != nil {
			return nil, nil, err
		}
		base, err = src.snapshot(ctx, bundleHeadRef)
		return base, nil, err
	}
	if err := src.fetch(ctx, mergeBase, bundleBaseRef, 1, []string{"refs/heads/" + pr.BaseRef}); err != nil {
		return nil, nil, err
	}
	// The next fetches add history to the repository, so base.bundle is first.
	if base, err = src.snapshot(ctx, bundleBaseRef); err != nil {
		return nil, nil, err
	}
	for _, depth := range headDepths {
		if err := src.fetch(ctx, head, bundleHeadRef, depth, headRefs); err != nil {
			return nil, nil, err
		}
		if _, err := src.git(ctx, "merge-base", "--is-ancestor", mergeBase, head); err != nil {
			continue
		}
		merges, err := src.git(ctx, "rev-list", "--merges", "--count", mergeBase+".."+head)
		if err != nil {
			return nil, nil, err
		}
		if strings.TrimSpace(merges) != "0" {
			break
		}
		patch, err := src.bundle(ctx, src.dir, head, mergeBase+"..HEAD")
		return base, patch, err
	}
	base, err = src.snapshot(ctx, bundleHeadRef)
	return base, nil, err
}

// bundleSource is a bare repository with commits from GitHub, or from a mirror.
type bundleSource struct {
	work, dir string
	remote    string
	args, env []string
}

func (a *ReviewApplyActivities) newBundleSource(ctx context.Context, work, repository string) (*bundleSource, error) {
	s := &bundleSource{work: work, dir: filepath.Join(work, "repo.git")}
	if mirror := strings.TrimSpace(a.BaseRepoDir); mirror != "" {
		s.remote = "file://" + mirror
		s.args = []string{"--upload-pack=git -c uploadpack.allowAnySHA1InWant=true upload-pack"}
	} else {
		s.remote = "https://github.com/" + repository + ".git"
		token, err := a.Tokens.Token(ctx, repository)
		if err != nil {
			return nil, fmt.Errorf("mint a GitHub token: %w", err)
		}
		// Other processes can read the arguments of git, but not its environment.
		s.env = []string{
			"GIT_CONFIG_COUNT=1",
			"GIT_CONFIG_KEY_0=http.https://github.com/.extraHeader",
			"GIT_CONFIG_VALUE_0=Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token)),
		}
	}
	_, err := runGit(ctx, work, nil, "init", "--bare", "-q", s.dir)
	return s, err
}

func (s *bundleSource) git(ctx context.Context, args ...string) (string, error) {
	return runGit(ctx, s.dir, nil, args...)
}

// fetch gets the commit sha as ref. When the remote does not give a commit by its
// name, one of refs can have it.
func (s *bundleSource) fetch(ctx context.Context, sha, ref string, depth int, refs []string) error {
	var errs []error
	for _, want := range append([]string{sha}, refs...) {
		args := append([]string{"fetch", "-q", "--no-tags", fmt.Sprintf("--depth=%d", depth)}, s.args...)
		if _, err := runGit(ctx, s.dir, s.env, append(args, s.remote, want)...); err != nil {
			errs = append(errs, err)
			continue
		}
		if _, err := s.git(ctx, "update-ref", ref, sha); err != nil {
			errs = append(errs, fmt.Errorf("%s does not have %s: %w", want, sha, err))
			continue
		}
		return nil
	}
	return fmt.Errorf("fetch %s: %w", sha, errors.Join(errs...))
}

// snapshot bundles the commit of ref without its history.
func (s *bundleSource) snapshot(ctx context.Context, ref string) ([]byte, error) {
	sha, err := s.git(ctx, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(s.work, "snapshot-*")
	if err != nil {
		return nil, err
	}
	if _, err := runGit(ctx, dir, nil, "init", "--bare", "-q"); err != nil {
		return nil, err
	}
	if _, err := runGit(ctx, dir, nil, "fetch", "-q", "--no-tags", "--depth=1", "file://"+s.dir, ref); err != nil {
		return nil, err
	}
	return s.bundle(ctx, dir, strings.TrimSpace(sha), "HEAD")
}

// bundle writes revs of the repository dir to a bundle, with HEAD at head.
// turn-agent reads the HEAD of each bundle.
func (s *bundleSource) bundle(ctx context.Context, dir, head, revs string) ([]byte, error) {
	if _, err := runGit(ctx, dir, nil, "update-ref", "--no-deref", "HEAD", head); err != nil {
		return nil, err
	}
	name := filepath.Join(s.work, "out.bundle")
	if _, err := runGit(ctx, dir, nil, "-c", "pack.threads=1", "bundle", "create", "-q", name, revs); err != nil {
		return nil, err
	}
	return os.ReadFile(name)
}

// runGit runs git in dir without the configuration of the machine.
func runGit(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-replace-objects", "-c", "core.hooksPath=/dev/null", "-c", "gc.auto=0"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append([]string{
		"PATH=/usr/bin:/bin",
		"HOME=/nonexistent",
		"LANG=C",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
	}, env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
