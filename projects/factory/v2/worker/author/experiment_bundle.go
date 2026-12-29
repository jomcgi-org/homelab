package author

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrPatchConflict reports that a patch does not apply on the new best commit.
var ErrPatchConflict = errors.New("the patch does not apply on the best commit")

// bundleRepo is a bare repository without hooks that has the commits of some
// bundles. A base bundle has one commit without its parents, so that commit is a
// shallow boundary.
type bundleRepo struct{ dir, git string }

func openBundles(ctx context.Context, bundles ...[]byte) (*bundleRepo, func(), error) {
	dir, err := os.MkdirTemp("", "factory-experiment-*")
	if err != nil {
		return nil, nil, err
	}
	clean := func() { _ = os.RemoveAll(dir) }
	r := &bundleRepo{dir: dir, git: filepath.Join(dir, "repo.git")}
	if err := r.add(ctx, bundles); err != nil {
		clean()
		return nil, nil, fmt.Errorf("open bundles: %w", err)
	}
	return r, clean, nil
}

func (r *bundleRepo) add(ctx context.Context, bundles [][]byte) error {
	if _, err := runGit(ctx, r.dir, "init", "--bare", "-q", r.git); err != nil {
		return err
	}
	var boundary strings.Builder
	for i, data := range bundles {
		if len(data) == 0 {
			continue
		}
		file := filepath.Join(r.dir, fmt.Sprintf("%d.bundle", i))
		if err := os.WriteFile(file, data, 0o600); err != nil {
			return err
		}
		heads, err := runGit(ctx, r.git, "bundle", "unbundle", file)
		if err != nil {
			return err
		}
		sha, _, _ := strings.Cut(heads, " ")
		parents, err := runGit(ctx, r.git, "cat-file", "-p", sha)
		if err != nil {
			return err
		}
		for line := range strings.Lines(parents) {
			parent, ok := strings.CutPrefix(strings.TrimSpace(line), "parent ")
			if !ok {
				if line == "\n" {
					break // the message
				}
				continue
			}
			if _, err := runGit(ctx, r.git, "cat-file", "-e", parent); err != nil {
				boundary.WriteString(sha + "\n")
				break
			}
		}
		if boundary.Len() > 0 {
			if err := os.WriteFile(filepath.Join(r.git, "shallow"), []byte(boundary.String()), 0o600); err != nil {
				return err
			}
		}
	}
	return nil
}

// bundle packs sha as HEAD, without the history of since when it is not empty.
func (r *bundleRepo) bundle(ctx context.Context, sha, since string) ([]byte, error) {
	const ref = "refs/heads/best"
	if _, err := runGit(ctx, r.git, "update-ref", ref, sha); err != nil {
		return nil, err
	}
	if _, err := runGit(ctx, r.git, "symbolic-ref", "HEAD", ref); err != nil {
		return nil, err
	}
	file := filepath.Join(r.dir, "out.bundle")
	args := []string{"bundle", "create", "-q", file, "HEAD"}
	if since != "" {
		args = append(args, "^"+since)
	}
	if _, err := runGit(ctx, r.git, args...); err != nil {
		return nil, err
	}
	return os.ReadFile(file)
}

func (r *bundleRepo) line(ctx context.Context, args ...string) (string, error) {
	out, err := runGit(ctx, r.git, args...)
	return strings.TrimSpace(out), err
}

// BundleHead names the commit of a base bundle.
func BundleHead(bundle []byte) (string, error) { return baseBundleHead(bundle) }

// BundleFile reads a file at a commit that the bundles have together.
func BundleFile(ctx context.Context, sha, path string, bundles ...[]byte) ([]byte, error) {
	r, clean, err := openBundles(ctx, bundles...)
	if err != nil {
		return nil, err
	}
	defer clean()
	out, err := runGit(ctx, r.git, "cat-file", "blob", sha+":"+path)
	return []byte(out), err
}

// BundleTree names the tree of a commit that the bundles have together.
func BundleTree(ctx context.Context, sha string, bundles ...[]byte) (string, error) {
	r, clean, err := openBundles(ctx, bundles...)
	if err != nil {
		return "", err
	}
	defer clean()
	return r.line(ctx, "rev-parse", "--verify", sha+"^{tree}")
}

// RebasePatch puts the change from base to head on the commit onto, as one
// commit. An explorer that started before a peer improved the best commit keeps
// its work this way. The result is a patch bundle.
func RebasePatch(ctx context.Context, baseBundle, patch []byte, base, head string, ontoBundle []byte, onto string) ([]byte, error) {
	r, clean, err := openBundles(ctx, baseBundle, patch, ontoBundle)
	if err != nil {
		return nil, err
	}
	defer clean()
	diff := filepath.Join(r.dir, "change.diff")
	if _, err := runGit(ctx, r.git, "diff", "--binary", "--full-index", "--no-renames", "--no-ext-diff", "--no-textconv", "--output="+diff, base, head); err != nil {
		return nil, err
	}
	if _, err := runGit(ctx, r.git, "read-tree", onto); err != nil {
		return nil, err
	}
	if info, err := os.Stat(diff); err != nil {
		return nil, err
	} else if info.Size() > 0 {
		if _, err := runGit(ctx, r.git, "apply", "--cached", "--whitespace=nowarn", diff); err != nil {
			if ctx.Err() != nil {
				return nil, err
			}
			return nil, fmt.Errorf("%w: %v", ErrPatchConflict, err)
		}
	}
	tree, err := r.line(ctx, "write-tree")
	if err != nil {
		return nil, err
	}
	message, err := r.line(ctx, "show", "-s", "--format=%B", head)
	if err != nil {
		return nil, err
	}
	commit, err := r.line(ctx, "-c", "user.name=factory-turn-agent", "-c", "user.email=factory-turn-agent@local",
		"commit-tree", tree, "-p", onto, "-m", message)
	if err != nil {
		return nil, err
	}
	return r.bundle(ctx, commit, onto)
}

// AdvanceBest makes the two bundles of a new best commit. base has only that
// commit, and the next explorer turns start from it. patch has each commit after
// the baseline, for the pull request. earlier is patch of the old best commit, or
// nothing.
func AdvanceBest(ctx context.Context, baselineBundle []byte, baseline string, earlier, candidate []byte, head string) (base, patch []byte, err error) {
	r, clean, err := openBundles(ctx, baselineBundle, earlier, candidate)
	if err != nil {
		return nil, nil, err
	}
	defer clean()
	if _, err := runGit(ctx, r.git, "merge-base", "--is-ancestor", baseline, head); err != nil {
		return nil, nil, fmt.Errorf("the best commit %s does not come from the baseline: %w", head, err)
	}
	if patch, err = r.bundle(ctx, head, baseline); err != nil {
		return nil, nil, err
	}
	if err := os.WriteFile(filepath.Join(r.git, "shallow"), []byte(head+"\n"), 0o600); err != nil {
		return nil, nil, err
	}
	base, err = r.bundle(ctx, head, "")
	return base, patch, err
}
