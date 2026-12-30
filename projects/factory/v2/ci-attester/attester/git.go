package attester

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
)

var shaRE = regexp.MustCompile(`^[0-9a-f]{40}$`)

const (
	mainRef      = "refs/heads/main"
	candidateRef = "refs/heads/candidate"
)

// Commit names the commit that a caller wants to attest.
type Commit struct {
	Repository string `json:"repository"`
	MergeBase  string `json:"merge_base"`
	HeadSHA    string `json:"head_sha"`
	TreeSHA    string `json:"tree_sha"`
}

// RefusedError says why a commit gets no attested run. The caller then waits for
// pr-checks on GitHub.
type RefusedError struct{ Code, Detail string }

func (e *RefusedError) Error() string { return e.Code + ": " + e.Detail }

func refuse(code, format string, args ...any) error {
	return &RefusedError{Code: code, Detail: fmt.Sprintf(format, args...)}
}

// Repo keeps a bare copy of main. It never runs the code of a commit.
type Repo struct {
	Repository string // owner/name, the only repository it accepts
	Remote     string
	Dir        string // of the bare copy, on a volume that git can write to
	Depth      int    // commits of main to fetch first. Older merge bases are refused.

	mu sync.Mutex
}

// Candidate is a verified commit.
type Candidate struct {
	Commit
	ProfileDigest string
	// Bundle has the commits merge_base..head_sha, and nothing else.
	Bundle  string
	Command []string
	Env     map[string]string

	dir string
}

// Close removes the files of the candidate.
func (c *Candidate) Close() error { return os.RemoveAll(c.dir) }

// Sync fetches main.
func (r *Repo) Sync(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	args := []string{"fetch", "-q", "--no-tags"}
	if _, err := git(ctx, r.Dir, "rev-parse", "-q", "--verify", mainRef); err != nil {
		if err := os.MkdirAll(r.Dir, 0o700); err != nil {
			return err
		}
		if _, err := git(ctx, r.Dir, "init", "-q", "--bare"); err != nil {
			return err
		}
		args = append(args, fmt.Sprintf("--depth=%d", r.Depth))
	}
	_, err := git(ctx, r.Dir, append(args, r.Remote, "+"+mainRef+":"+mainRef)...)
	return err
}

// Verify proves that bundle holds exactly the commit want on top of main, and
// that the commit leaves the pr-checks profile alone. The caller closes the
// candidate.
func (r *Repo) Verify(ctx context.Context, want Commit, bundle string) (_ *Candidate, err error) {
	if want.Repository != r.Repository {
		return nil, refuse("unknown_repository", "only %s has attested runs", r.Repository)
	}
	for _, sha := range []string{want.MergeBase, want.HeadSHA, want.TreeSHA} {
		if !shaRE.MatchString(sha) {
			return nil, refuse("invalid_commit", "%q is not a full lower-case SHA", sha)
		}
	}
	if err := r.Sync(ctx); err != nil {
		return nil, fmt.Errorf("fetch main: %w", err)
	}

	// The objects of the bundle go to a repository of their own, which borrows
	// those of main. So no bundle can change what the next one is compared with.
	dir, err := os.MkdirTemp("", "candidate-*")
	if err != nil {
		return nil, err
	}
	c := &Candidate{Commit: want, Bundle: filepath.Join(dir, "candidate.bundle"), dir: dir}
	defer func() {
		if err != nil {
			_ = c.Close()
		}
	}()
	repo := filepath.Join(dir, "repo.git")
	if err := r.borrow(ctx, repo); err != nil {
		return nil, err
	}
	run := func(args ...string) (string, error) {
		out, err := git(ctx, repo, args...)
		return strings.TrimSpace(out), err
	}

	if _, err := run("merge-base", "--is-ancestor", want.MergeBase, mainRef); err != nil {
		return nil, refuse("unknown_merge_base", "%s is not one of the last commits of main", want.MergeBase)
	}
	heads, err := run("bundle", "list-heads", bundle)
	if err != nil {
		return nil, refuse("invalid_bundle", "git cannot read the bundle")
	}
	// The name of the ref is text of the caller, so no git command gets it.
	if sha, _, _ := strings.Cut(heads, " "); strings.Contains(heads, "\n") || sha != want.HeadSHA {
		return nil, refuse("invalid_bundle", "want one ref in the bundle, at %s", want.HeadSHA)
	}
	if _, err := run("-c", "fetch.fsckObjects=true", "fetch", "-q", "--no-tags", bundle, want.HeadSHA+":"+candidateRef); err != nil {
		return nil, refuse("invalid_bundle", "the bundle is damaged, or it does not start at a commit of main")
	}
	for _, check := range []struct{ rev, want string }{
		{candidateRef + "^{commit}", want.HeadSHA},
		{candidateRef + "^{tree}", want.TreeSHA},
	} {
		if got, err := run("rev-parse", "--verify", check.rev); err != nil || got != check.want {
			return nil, refuse("commit_mismatch", "%s is %q, want %s", check.rev, got, check.want)
		}
	}
	if got, err := run("merge-base", mainRef, candidateRef); err != nil || got != want.MergeBase || got == want.HeadSHA {
		return nil, refuse("commit_mismatch", "the merge base with main is %q, want %s", got, want.MergeBase)
	}
	if merges, err := run("rev-list", "--merges", "--count", want.MergeBase+".."+candidateRef); err != nil || merges != "0" {
		return nil, refuse("commit_mismatch", "the commits after the merge base must have no merge")
	}

	if err := c.readProfile(ctx, repo); err != nil {
		return nil, err
	}
	// Only the commits that the checks above are about go to the sandbox.
	if _, err := run("-c", "pack.threads=1", "bundle", "create", "-q", c.Bundle, candidateRef, "^"+want.MergeBase); err != nil {
		return nil, err
	}
	return c, nil
}

// borrow makes a bare repository with the objects of main.
func (r *Repo) borrow(ctx context.Context, dir string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	main, err := git(ctx, r.Dir, "rev-parse", "--verify", mainRef+"^{commit}")
	if err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	if _, err := git(ctx, dir, "init", "-q", "--bare"); err != nil {
		return err
	}
	objects, err := filepath.Abs(filepath.Join(r.Dir, "objects"))
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "objects/info/alternates"), []byte(objects+"\n"), 0o600); err != nil {
		return err
	}
	// The history of main ends at the commits in this file.
	shallow, err := os.ReadFile(filepath.Join(r.Dir, "shallow"))
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "shallow"), shallow, 0o600)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, err = git(ctx, dir, "update-ref", mainRef, strings.TrimSpace(main))
	return err
}

// readProfile reads the pr-checks profile of the merge base, and refuses a
// commit that changes one of its files.
func (c *Candidate) readProfile(ctx context.Context, repo string) error {
	show := func(name string) ([]byte, error) {
		out, err := git(ctx, repo, "cat-file", "blob", c.MergeBase+":"+name)
		return []byte(out), err
	}
	list, err := show(profileList)
	if err != nil {
		return refuse("no_profile", "%v", errNoProfile)
	}
	names, err := profileNames(list)
	if err != nil {
		return refuse("no_profile", "%v", err)
	}
	changed, err := git(ctx, repo, "diff-tree", "-r", "-z", "--no-renames", "--name-only", c.MergeBase, candidateRef)
	if err != nil {
		return err
	}
	for name := range strings.SplitSeq(changed, "\x00") {
		if slices.Contains(names, name) {
			return refuse("profile_changed", "the commit changes %s, so GitHub must run pr-checks", name)
		}
	}
	files := make(map[string][]byte, len(names))
	for _, name := range names {
		if files[name], err = show(name); err != nil {
			return refuse("no_profile", "%s names %s, which is not there", profileList, name)
		}
	}
	c.ProfileDigest = profileDigest(files)
	if c.Command, c.Env, err = prChecks(files[workflowFile], c.Commit); err != nil {
		return refuse("no_profile", "%v", err)
	}
	return nil
}

// git runs git in dir without the configuration of the machine, hooks or
// replace objects.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{
		"--no-replace-objects", "-c", "core.hooksPath=/dev/null", "-c", "gc.auto=0", "-c", "maintenance.auto=false",
	}, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=/nonexistent",
		"LANG=C",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
