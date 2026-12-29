package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stagedInputs is factory-artifacts for one turn, with the inputs by name.
type stagedInputs map[string][]byte

func (s stagedInputs) GetInput(_ context.Context, name string, dst io.Writer) (bool, error) {
	data, ok := s[name]
	if !ok {
		return false, nil
	}
	_, err := dst.Write(data)
	return true, err
}

// The bundles of a review give the reviewer the tree of the head, with the files
// that the PR does not change, and the diff.
func TestHydrateWorkspaceOfAReview(t *testing.T) {
	ctx := context.Background()
	origin := t.TempDir()
	gitIn := func(dir string, args ...string) string {
		t.Helper()
		out, err := runGit(ctx, dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	git := func(args ...string) string {
		t.Helper()
		return gitIn(origin, args...)
	}
	commit := func(name, text string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(origin, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		git("add", name)
		git("commit", "-qm", "change "+name)
		return git("rev-parse", "HEAD")
	}
	// bundle writes revs of dir, with HEAD at head.
	bundle := func(dir, head, revs string) []byte {
		t.Helper()
		gitIn(dir, "update-ref", "--no-deref", "HEAD", head)
		name := filepath.Join(t.TempDir(), "out.bundle")
		gitIn(dir, "bundle", "create", "-q", name, revs)
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	git("init", "-qb", "main")
	git("config", "user.name", "t")
	git("config", "user.email", "t@example.com")
	commit("caller.go", "caller")
	commit("gone.go", "gone")
	base := commit("a.go", "old")
	git("checkout", "-qb", "change")
	git("rm", "-q", "gone.go")
	git("commit", "-qm", "remove gone.go")
	head := commit("a.go", "new")
	git("checkout", "-q", "main")
	git("merge", "-q", "--no-ff", "--no-edit", "change")
	merged := git("rev-parse", "HEAD")

	// The base bundle has one commit and no history.
	shallow := t.TempDir()
	gitIn(shallow, "init", "-q", "--bare")
	gitIn(shallow, "fetch", "-q", "--depth=1", "file://"+origin, base)
	baseBundle := bundle(shallow, base, "HEAD")

	const patch = "diff --git a/a.go b/a.go\n@@ -1 +1 @@\n-old\n+new\n"
	extra := t.TempDir()
	if err := os.Mkdir(filepath.Join(extra, ".factory-review"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extra, ".factory-review", "pr.patch"), []byte(patch), 0o600); err != nil {
		t.Fatal(err)
	}
	untracked, err := CreateValidatedUntrackedTarGz(extra, []string{".factory-review/pr.patch"}, 0)
	if err != nil {
		t.Fatal(err)
	}

	for name, target := range map[string]string{
		"commits after the base": head,
		"a range with a merge":   merged,
		"the base itself":        base,
	} {
		t.Run(name, func(t *testing.T) {
			inputs := stagedInputs{"base.bundle": baseBundle, "untracked.tar.gz": untracked}
			assignment := &Assignment{Inputs: []string{"base.bundle", "untracked.tar.gz"}}
			if target != base {
				inputs["patch.bundle"] = bundle(origin, target, base+"..HEAD")
				assignment.Inputs = append(assignment.Inputs, "patch.bundle")
			}
			ws := t.TempDir()
			if err := HydrateWorkspace(ctx, ws, t.TempDir(), assignment, inputs); err != nil {
				t.Fatalf("HydrateWorkspace(%v): %v", assignment.Inputs, err)
			}

			got, err := CaptureWorkspace(ctx, ws, t.TempDir(), "")
			if err != nil {
				t.Fatal(err)
			}
			if got.HeadSHA != target || got.TreeSHA != git("rev-parse", target+"^{tree}") || len(got.WIPPatch) != 0 {
				t.Fatalf("the workspace is at %+v, want the clean head %s", got, target)
			}
			want := map[string]string{"caller.go": "caller", "a.go": "new", ".factory-review/pr.patch": patch}
			if target == base {
				want["a.go"], want["gone.go"] = "old", "gone"
			} else if _, err := os.Stat(filepath.Join(ws, "gone.go")); !os.IsNotExist(err) {
				t.Errorf("gone.go: %v, want no file that the PR removes", err)
			}
			for name, text := range want {
				if data, err := os.ReadFile(filepath.Join(ws, name)); err != nil || string(data) != text {
					t.Errorf("%s has %q, %v, want %q", name, data, err, text)
				}
			}
		})
	}

	// A turn without the commits of the change would work on the base alone.
	for name, tc := range map[string]struct {
		inputs stagedInputs
		want   string
	}{
		"no base bundle":     {stagedInputs{}, "required input base.bundle not found"},
		"a bad base bundle":  {stagedInputs{"base.bundle": []byte("bad")}, "git bundle verify base.bundle"},
		"no patch bundle":    {stagedInputs{"base.bundle": baseBundle}, "required input patch.bundle not found"},
		"a bad patch bundle": {stagedInputs{"base.bundle": baseBundle, "patch.bundle": []byte("bad")}, "git bundle verify patch.bundle"},
	} {
		t.Run(name, func(t *testing.T) {
			err := HydrateWorkspace(ctx, t.TempDir(), t.TempDir(), &Assignment{Inputs: []string{"base.bundle", "patch.bundle"}}, tc.inputs)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}
