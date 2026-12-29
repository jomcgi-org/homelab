package review_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

// writeOnce follows factory-artifacts: a name keeps its first bytes, and other
// bytes get HTTP 409 (projects/factory/v2/artifacts/store/store.go).
type writeOnce struct {
	*fakeArtifactsStore
	fail string // the PutInput of this name fails
}

func (s *writeOnce) PutInput(ctx context.Context, turnID, name string, data []byte, contentType string) (activities.InputRef, error) {
	if name == s.fail {
		return activities.InputRef{}, conflict.WrapHTTPStatus(http.StatusServiceUnavailable, "factory-artifacts", "outage")
	}
	if old, ok := s.stagedInputs[turnID+"/"+name]; ok && !bytes.Equal(old, data) {
		return activities.InputRef{}, conflict.WrapHTTPStatus(http.StatusConflict, "factory-artifacts", name)
	}
	return s.fakeArtifactsStore.PutInput(ctx, turnID, name, data, contentType)
}

func (s *writeOnce) PutBlob(ctx context.Context, turnID, name string, data []byte, contentType string) (string, error) {
	if old, ok := s.blobs[turnID+"/"+name]; ok && !bytes.Equal(old, data) {
		return "", conflict.WrapHTTPStatus(http.StatusConflict, "factory-artifacts", name)
	}
	return s.fakeArtifactsStore.PutBlob(ctx, turnID, name, data, contentType)
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=/usr/bin:/bin", "HOME=/nonexistent", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit writes text to name and commits it.
func commit(t *testing.T, dir, name, text string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", name)
	git(t, dir, "commit", "-qm", "change "+name)
	return git(t, dir, "rev-parse", "HEAD")
}

// prOf is PR 7 with head and base, which changes a.go.
func prOf(base, head string) *fakeGitHubReader {
	gh := onePR()
	gh.pr.HeadSHA, gh.pr.BaseSHA, gh.pr.HeadRef = head, base, "change"
	gh.comparison = review.CommitComparison{MergeBase: base}
	gh.files = []review.PullRequestFile{{Path: "a.go", Status: "modified", SHA: "x", Patch: "@@ -1 +1 @@\n-old\n+new"}}
	return gh
}

func inputNames(store *writeOnce) []string { return slices.Sorted(maps.Keys(store.stagedInputs)) }

func TestReviewGetsTheRepository(t *testing.T) {
	all := []string{"t/base.bundle", "t/patch.bundle", "t/prompt.md", "t/untracked.tar.gz"}
	snapshot := []string{"t/base.bundle", "t/prompt.md", "t/untracked.tar.gz"}
	for name, tc := range map[string]struct {
		// change makes the PR in the clone dir, and gives its merge base and head.
		change func(t *testing.T, dir string) (base, head string)
		inputs []string
	}{
		"commits": {func(t *testing.T, dir string) (string, string) {
			base := git(t, dir, "rev-parse", "HEAD")
			git(t, dir, "checkout", "-qb", "change")
			commit(t, dir, "a.go", "one")
			return base, commit(t, dir, "a.go", "new")
		}, all},
		"more commits than the first fetch gets": {func(t *testing.T, dir string) (string, string) {
			base := git(t, dir, "rev-parse", "HEAD")
			git(t, dir, "checkout", "-qb", "change")
			for range 40 {
				git(t, dir, "commit", "-q", "--allow-empty", "-m", "empty")
			}
			return base, commit(t, dir, "a.go", "new")
		}, all},
		"main moved": {func(t *testing.T, dir string) (string, string) {
			base := git(t, dir, "rev-parse", "HEAD")
			git(t, dir, "checkout", "-qb", "change")
			head := commit(t, dir, "a.go", "new")
			git(t, dir, "checkout", "-q", "main")
			commit(t, dir, "later.go", "later")
			return base, head
		}, all},
		"a head that only refs/pull has": {func(t *testing.T, dir string) (string, string) {
			base := git(t, dir, "rev-parse", "HEAD")
			git(t, dir, "checkout", "-q", "--detach")
			head := commit(t, dir, "a.go", "new")
			git(t, dir, "update-ref", "refs/pull/7/head", head)
			git(t, dir, "checkout", "-q", "main")
			return base, head
		}, all},
		"a merge of main": {func(t *testing.T, dir string) (string, string) {
			git(t, dir, "checkout", "-qb", "change")
			commit(t, dir, "a.go", "new")
			git(t, dir, "checkout", "-q", "main")
			base := commit(t, dir, "later.go", "later")
			git(t, dir, "checkout", "-q", "change")
			git(t, dir, "merge", "-q", "--no-edit", "main")
			return base, git(t, dir, "rev-parse", "HEAD")
		}, snapshot},
		"no commit of its own": {func(t *testing.T, dir string) (string, string) {
			head := git(t, dir, "rev-parse", "HEAD")
			return head, head
		}, snapshot},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			git(t, dir, "init", "-qb", "main")
			commit(t, dir, "a.go", "old")
			commit(t, dir, "untouched.go", "caller")
			base, head := tc.change(t, dir)

			store := &writeOnce{newFakeArtifactsStore(), "untracked.tar.gz"}
			acts, _ := reviewerOf(prOf(base, head), store)
			acts.BaseRepoDir, acts.FullCheckout = dir, true
			if _, err := acts.StageReviewInputs(context.Background(), stageOf(head)); err == nil {
				t.Fatal("no error for an outage of factory-artifacts")
			}
			// A retry stages the same bytes, also when it can no longer build them.
			store.fail, acts.BaseRepoDir = "", filepath.Join(dir, "gone")
			if _, err := acts.StageReviewInputs(context.Background(), stageOf(head)); err != nil {
				t.Fatalf("retry: %v", err)
			}
			if got := inputNames(store); !slices.Equal(got, tc.inputs) {
				t.Errorf("inputs %v, want %v", got, tc.inputs)
			}
			if got := readTar(t, store.stagedInputs["t/untracked.tar.gz"]); len(got) != 1 ||
				got[".factory-review/pr.patch"] != "diff --git a/a.go b/a.go\n@@ -1 +1 @@\n-old\n+new\n\n" {
				t.Errorf("untracked.tar.gz has %q", got)
			}

			// turn-agent takes the bundles in this way (../../turn-agent/workspace.go).
			ws := t.TempDir()
			git(t, ws, "init", "-q")
			target := unbundle(t, ws, store.stagedInputs["t/base.bundle"])
			if patch := store.stagedInputs["t/patch.bundle"]; patch != nil {
				target = unbundle(t, ws, patch)
			}
			git(t, ws, "checkout", "-q", "--detach", target)
			if target != head || git(t, ws, "status", "--short") != "" || git(t, ws, "show", "HEAD:untouched.go") != "caller" {
				t.Errorf("the workspace has %s, want the clean tree of %s", target, head)
			}
		})
	}
}

// unbundle adds a bundle to the repository ws, and gives the commit of its HEAD.
func unbundle(t *testing.T, ws string, bundle []byte) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "in.bundle")
	if err := os.WriteFile(name, bundle, 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, ws, "bundle", "verify", "-q", name)
	sha, _, _ := strings.Cut(git(t, ws, "bundle", "unbundle", name), " ")
	if _, err := os.Stat(filepath.Join(ws, ".git", "shallow")); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(filepath.Join(ws, ".git", "shallow"), []byte(sha+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return sha
}

func readTar(t *testing.T, data []byte) map[string]string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for tr := tar.NewReader(gz); ; {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return files
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		files[hdr.Name] = string(body)
	}
}

// A failure of git is an error, so that Temporal tries again. The reviewer does
// not get a part of the repository in its place.
func TestReviewWithoutGitObjectsFails(t *testing.T) {
	store := &writeOnce{fakeArtifactsStore: newFakeArtifactsStore()}
	head := strings.Repeat("b", 40)
	acts, _ := reviewerOf(prOf(strings.Repeat("a", 40), head), store)
	acts.BaseRepoDir, acts.FullCheckout = t.TempDir(), true
	if _, err := acts.StageReviewInputs(context.Background(), stageOf(head)); err == nil || len(store.stagedInputs) != 0 {
		t.Errorf("err = %v with inputs %v, want an error and no input", err, inputNames(store))
	}
}

// A PR can have its own .factory-review, also as a symbolic link. Then no
// generated pr.patch goes into the workspace, and the prompt does not name one.
func TestReviewOfTheReviewDirectory(t *testing.T) {
	const own = ".factory-review/pr.patch"
	for name, tc := range map[string]struct {
		full bool
		path string // the file of the PR
		want []string
	}{
		"a file in the checkout":          {true, ".factory-review", []string{"t/base.bundle", "t/patch.bundle", "t/prompt.md"}},
		"a pr.patch in the checkout":      {true, own, []string{"t/base.bundle", "t/patch.bundle", "t/prompt.md"}},
		"a file without a checkout":       {false, ".factory-review", []string{"t/prompt.md", "t/untracked.tar.gz"}},
		"a pr.patch without a checkout":   {false, own, []string{"t/prompt.md", "t/untracked.tar.gz"}},
		"another file without a checkout": {false, ".factory-reviews", []string{"t/prompt.md", "t/untracked.tar.gz"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			git(t, dir, "init", "-qb", "main")
			base := commit(t, dir, "a.go", "old")
			git(t, dir, "checkout", "-qb", "change")
			if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(tc.path)), 0o755); err != nil {
				t.Fatal(err)
			}
			commit(t, dir, tc.path, "of the PR")
			head := commit(t, dir, "a.go", "new")

			store := &writeOnce{fakeArtifactsStore: newFakeArtifactsStore()}
			gh := prOf(base, head)
			gh.files = append(gh.files, review.PullRequestFile{Path: tc.path, Status: "added", Patch: "@@ -0,0 +1 @@\n+of the PR"})
			gh.fileData[head+":a.go"], gh.fileData[head+":"+tc.path] = []byte("new"), []byte("of the PR")
			acts, _ := reviewerOf(gh, store)
			acts.BaseRepoDir, acts.FullCheckout = dir, tc.full
			if _, err := acts.StageReviewInputs(context.Background(), stageOf(head)); err != nil {
				t.Fatal(err)
			}
			if got := inputNames(store); !slices.Equal(got, tc.want) {
				t.Fatalf("inputs %v, want %v", got, tc.want)
			}
			owns := tc.path != ".factory-reviews"
			if archive := store.stagedInputs["t/untracked.tar.gz"]; archive != nil {
				want := map[string]string{"a.go": "new", tc.path: "of the PR"}
				got := readTar(t, archive)
				if !owns {
					want[own] = got[own]
				}
				if !maps.Equal(got, want) || !owns && got[own] == "" {
					t.Errorf("untracked.tar.gz has %q, want %q", got, want)
				}
			}
			if names := strings.Contains(string(store.stagedInputs["t/prompt.md"]), "unified diff at `/workspace/"+own); names == owns {
				t.Errorf("the prompt names %s = %t", own, names)
			}
			if archive, err := review.PatchArchive(gh.files); err != nil || (archive == nil) != owns {
				t.Errorf("an archive of %d bytes, %v, goes into the checkout before the push", len(archive), err)
			}
		})
	}
}

// Without FullCheckout the reviewer gets the changed files alone, although the
// worker could make the bundles.
func TestReviewWithoutFullCheckout(t *testing.T) {
	store := &writeOnce{fakeArtifactsStore: newFakeArtifactsStore()}
	gh := prOf("base", "head")
	gh.fileData["head:a.go"] = []byte("new")
	acts, _ := reviewerOf(gh, store)
	acts.BaseRepoDir = t.TempDir()
	if _, err := acts.StageReviewInputs(context.Background(), stageOf("head")); err != nil {
		t.Fatal(err)
	}
	if got := inputNames(store); !slices.Equal(got, []string{"t/prompt.md", "t/untracked.tar.gz"}) {
		t.Fatalf("inputs %v, want no bundle", got)
	}
	if got := readTar(t, store.stagedInputs["t/untracked.tar.gz"]); got["a.go"] != "new" || got[".factory-review/pr.patch"] == "" {
		t.Errorf("untracked.tar.gz has %q", got)
	}
}
