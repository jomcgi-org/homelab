package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
)

const (
	// MaxUntrackedTarGzBytes is the gzipped size cap for untracked.tar.gz (8 MiB).
	MaxUntrackedTarGzBytes = 8 * 1024 * 1024
)

// WorkspaceArtifacts holds the git and untracked artifacts captured from /workspace.
type WorkspaceArtifacts struct {
	HeadSHA        string
	TreeSHA        string
	PatchBundle    []byte
	WIPPatch       []byte
	UntrackedTarGz []byte
	GitStatus      string
	GitDiffStat    string
}

// InputFetcher downloads named turn inputs from factory-artifacts.
type InputFetcher interface {
	GetInput(ctx context.Context, name string, dst io.Writer) (bool, error)
}

// HydrateWorkspace prepares workspaceDir from turn inputs (base.bundle and
// optional patch.bundle, wip.patch, untracked.tar.gz). History stays in workDir.
func HydrateWorkspace(ctx context.Context, workspaceDir, workDir string, assignment *Assignment, fetcher InputFetcher) error {
	if err := os.MkdirAll(workspaceDir, 0o755); err != nil {
		return fmt.Errorf("mkdir workspace %s: %w", workspaceDir, err)
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return fmt.Errorf("mkdir work %s: %w", workDir, err)
	}

	inputSet := make(map[string]bool, len(assignment.Inputs))
	for _, name := range assignment.Inputs {
		inputSet[name] = true
	}
	if inputSet[evaluation.HoldoutInput] {
		if err := hydrateHoldout(ctx, assignment, fetcher); err != nil {
			return err
		}
	}

	// Fetch base.bundle only when explicitly listed in turn inputs.
	if inputSet["base.bundle"] {
		bundlePath := filepath.Join(workDir, "base.bundle")
		found, err := fetchToFile(ctx, fetcher, "base.bundle", bundlePath)
		if err != nil {
			return fmt.Errorf("fetch base.bundle: %w", err)
		}
		if found {
			if err := initWorkspaceFromBundle(ctx, workspaceDir, bundlePath, assignment.BaseSHA); err != nil {
				return err
			}
		} else if inputSet["base.bundle"] {
			return errors.New("required input base.bundle not found")
		}
	}

	// Apply prior committed patch.bundle if present.
	if inputSet["patch.bundle"] {
		patchBundlePath := filepath.Join(workDir, "patch.bundle")
		found, err := fetchToFile(ctx, fetcher, "patch.bundle", patchBundlePath)
		if err != nil {
			return fmt.Errorf("fetch patch.bundle: %w", err)
		}
		if !found {
			return errors.New("required input patch.bundle not found")
		}
		if err := applyPatchBundle(ctx, workspaceDir, patchBundlePath); err != nil {
			return err
		}
	}

	// Apply prior wip.patch if present.
	if inputSet["wip.patch"] {
		wipPath := filepath.Join(workDir, "wip.patch")
		found, err := fetchToFile(ctx, fetcher, "wip.patch", wipPath)
		if err != nil {
			return fmt.Errorf("fetch wip.patch: %w", err)
		}
		if found {
			data, err := os.ReadFile(wipPath)
			if err != nil {
				return fmt.Errorf("read wip.patch: %w", err)
			}
			if len(bytes.TrimSpace(data)) > 0 {
				if _, err := runGit(ctx, workspaceDir, "apply", "--whitespace=nowarn", wipPath); err != nil {
					return fmt.Errorf("apply wip.patch: %w", err)
				}
			}
		}
	}

	// Extract prior untracked.tar.gz if present, with strict path validation.
	if inputSet["untracked.tar.gz"] {
		var buf bytes.Buffer
		found, err := fetcher.GetInput(ctx, "untracked.tar.gz", &buf)
		if err != nil {
			return fmt.Errorf("fetch untracked.tar.gz: %w", err)
		}
		if found && buf.Len() > 0 {
			if err := ExtractValidatedTarGz(workspaceDir, buf.Bytes(), MaxUntrackedTarGzBytes); err != nil {
				return fmt.Errorf("extract untracked.tar.gz: %w", err)
			}
		}
	}

	if inputSet[evaluation.HistoryInput] {
		return hydrateHistory(ctx, workDir, assignment, fetcher)
	}
	return nil
}

func fetchToFile(ctx context.Context, fetcher InputFetcher, name, dstPath string) (bool, error) {
	f, err := os.Create(dstPath)
	if err != nil {
		return false, err
	}
	found, err := fetcher.GetInput(ctx, name, f)
	closeErr := f.Close()
	if err != nil {
		_ = os.Remove(dstPath)
		return false, err
	}
	if closeErr != nil {
		_ = os.Remove(dstPath)
		return false, closeErr
	}
	if !found {
		_ = os.Remove(dstPath)
		return false, nil
	}
	return true, nil
}

func initWorkspaceFromBundle(ctx context.Context, workspaceDir, bundlePath, baseSHA string) error {
	if _, err := runGit(ctx, workspaceDir, "init", "--quiet"); err != nil {
		return fmt.Errorf("git init: %w", err)
	}
	if _, err := runGit(ctx, workspaceDir, "config", "core.hooksPath", "/dev/null"); err != nil {
		return fmt.Errorf("disable git hooks: %w", err)
	}
	if _, err := runGit(ctx, workspaceDir, "config", "user.name", "factory-turn-agent"); err != nil {
		return fmt.Errorf("configure git user.name: %w", err)
	}
	if _, err := runGit(ctx, workspaceDir, "config", "user.email", "factory-turn-agent@local"); err != nil {
		return fmt.Errorf("configure git user.email: %w", err)
	}
	if _, err := runGit(ctx, workspaceDir, "bundle", "verify", bundlePath); err != nil {
		return fmt.Errorf("git bundle verify base.bundle: %w", err)
	}
	unbundleOut, err := runGit(ctx, workspaceDir, "bundle", "unbundle", bundlePath)
	if err != nil {
		return fmt.Errorf("git bundle unbundle base.bundle: %w", err)
	}
	resolvedBase := selectBundleHead(unbundleOut, baseSHA)
	if resolvedBase == "" {
		return errors.New("git bundle unbundle base.bundle: bundle advertised no refs")
	}
	// Shallow base.bundle archives (--depth=1) carry the exact base commit and
	// its full tree without ancestor commits. Record a shallow boundary when
	// any parent of resolvedBase is absent so git checkout and diff work cleanly.
	if err := markShallowIfParentMissing(ctx, workspaceDir, filepath.Join(workspaceDir, ".git"), resolvedBase); err != nil {
		return fmt.Errorf("mark shallow base boundary: %w", err)
	}
	if _, err := runGit(ctx, workspaceDir, "update-ref", "refs/factory/base", resolvedBase); err != nil {
		return fmt.Errorf("git update-ref refs/factory/base: %w", err)
	}
	targetRef := resolvedBase
	if baseSHA != "" {
		targetRef = baseSHA
	}
	if _, err := runGit(ctx, workspaceDir, "checkout", "--quiet", "--detach", targetRef); err != nil {
		return fmt.Errorf("git checkout %s: %w", targetRef, err)
	}
	return nil
}

func selectBundleHead(unbundleOut, preferredSHA string) string {
	preferred := strings.ToLower(strings.TrimSpace(preferredSHA))
	var headSHA, firstSHA string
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
		if preferred != "" && sha == preferred {
			return sha
		}
		if ref == "HEAD" {
			headSHA = sha
		}
	}
	if headSHA != "" {
		return headSHA
	}
	return firstSHA
}

func markShallowIfParentMissing(ctx context.Context, repoDir, gitDir, commitSHA string) error {
	parentsOut, err := runGit(ctx, repoDir, "rev-parse", commitSHA+"^@")
	if err != nil {
		return nil
	}
	for _, p := range strings.Fields(parentsOut) {
		if _, err := runGit(ctx, repoDir, "cat-file", "-e", p+"^{commit}"); err != nil {
			return os.WriteFile(filepath.Join(gitDir, "shallow"), []byte(commitSHA+"\n"), 0o600)
		}
	}
	return nil
}

func applyPatchBundle(ctx context.Context, workspaceDir, bundlePath string) error {
	if _, err := runGit(ctx, workspaceDir, "bundle", "verify", bundlePath); err != nil {
		return fmt.Errorf("git bundle verify patch.bundle: %w", err)
	}
	if _, err := runGit(ctx, workspaceDir, "fetch", "--quiet", bundlePath, "HEAD:refs/factory/resume"); err != nil {
		return fmt.Errorf("git fetch patch.bundle: %w", err)
	}
	if _, err := runGit(ctx, workspaceDir, "checkout", "--quiet", "--detach", "refs/factory/resume"); err != nil {
		return fmt.Errorf("git checkout patch.bundle HEAD: %w", err)
	}
	return nil
}

// CaptureWorkspace captures patch.bundle, wip.patch, untracked.tar.gz, and git
// metadata from workspaceDir. If workspaceDir is not a git repository (for
// example, a bare command probe), it returns empty git fields without error.
func CaptureWorkspace(ctx context.Context, workspaceDir, workDir, baseSHA string) (*WorkspaceArtifacts, error) {
	out := &WorkspaceArtifacts{}
	if _, err := os.Stat(filepath.Join(workspaceDir, ".git")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return out, nil
		}
		return nil, err
	}

	headSHA, err := runGit(ctx, workspaceDir, "rev-parse", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("git rev-parse HEAD: %w", err)
	}
	out.HeadSHA = strings.TrimSpace(headSHA)

	treeSHA, err := runGit(ctx, workspaceDir, "rev-parse", "HEAD^{tree}")
	if err != nil {
		return nil, fmt.Errorf("git rev-parse HEAD^{tree}: %w", err)
	}
	out.TreeSHA = strings.TrimSpace(treeSHA)

	// Create patch.bundle if new commits exist beyond base_sha.
	if baseSHA != "" && out.HeadSHA != baseSHA {
		bundlePath := filepath.Join(workDir, "out-patch.bundle")
		revRange := fmt.Sprintf("%s..HEAD", baseSHA)
		if _, err := runGit(ctx, workspaceDir, "bundle", "create", bundlePath, revRange); err != nil {
			return nil, fmt.Errorf("git bundle create %s: %w", revRange, err)
		}
		data, err := os.ReadFile(bundlePath)
		if err != nil {
			return nil, fmt.Errorf("read out-patch.bundle: %w", err)
		}
		out.PatchBundle = data
	}

	// Capture staged + unstaged tracked changes against HEAD.
	wipDiff, err := runGit(ctx, workspaceDir, "diff", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("git diff HEAD: %w", err)
	}
	if len(wipDiff) > 0 {
		out.WIPPatch = []byte(wipDiff)
	}

	// Capture status and diff stat for deterministic Handoff Brief generation.
	statusOut, err := runGit(ctx, workspaceDir, "status", "--short")
	if err == nil {
		out.GitStatus = statusOut
	}
	diffStat, err := runGit(ctx, workspaceDir, "diff", "--stat", "HEAD")
	if err == nil {
		out.GitDiffStat = diffStat
	}

	// Capture untracked non-ignored files with strict path validation and 8 MiB cap.
	untrackedRaw, err := runGit(ctx, workspaceDir, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, fmt.Errorf("git ls-files --others: %w", err)
	}
	var relPaths []string
	for _, entry := range strings.Split(untrackedRaw, "\x00") {
		if entry != "" {
			relPaths = append(relPaths, entry)
		}
	}
	if len(relPaths) > 0 {
		tarGz, err := CreateValidatedUntrackedTarGz(workspaceDir, relPaths, MaxUntrackedTarGzBytes)
		if err != nil {
			return nil, fmt.Errorf("archive untracked files: %w", err)
		}
		out.UntrackedTarGz = tarGz
	}

	return out, nil
}

// ValidateRelativePath rejects empty paths, absolute paths, and any path
// containing ".." traversal segments or NUL bytes.
func ValidateRelativePath(rel string) (string, error) {
	if rel == "" {
		return "", errors.New("empty path")
	}
	if strings.ContainsRune(rel, 0) {
		return "", fmt.Errorf("path %q contains NUL byte", rel)
	}
	if filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, `\`) {
		return "", fmt.Errorf("absolute path rejected: %q", rel)
	}
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == ".." {
			return "", fmt.Errorf("path traversal rejected: %q", rel)
		}
	}
	cleaned := filepath.ToSlash(filepath.Clean(rel))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("invalid relative path: %q", rel)
	}
	return cleaned, nil
}

// CreateValidatedUntrackedTarGz archives relPaths under workspaceDir into a
// deterministic .tar.gz while enforcing path validation, symlink containment,
// and the maxBytes compressed size limit.
func CreateValidatedUntrackedTarGz(workspaceDir string, relPaths []string, maxBytes int) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = MaxUntrackedTarGzBytes
	}
	absRoot, err := filepath.Abs(workspaceDir)
	if err != nil {
		return nil, err
	}
	if resolved, err := filepath.EvalSymlinks(absRoot); err == nil {
		absRoot = resolved
	}

	sorted := append([]string(nil), relPaths...)
	sort.Strings(sorted)

	var buf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)
	if err != nil {
		return nil, err
	}
	tw := tar.NewWriter(gw)

	for _, rawRel := range sorted {
		cleanRel, err := ValidateRelativePath(rawRel)
		if err != nil {
			_ = tw.Close()
			_ = gw.Close()
			return nil, err
		}
		fullPath := filepath.Join(absRoot, filepath.FromSlash(cleanRel))
		if !isWithinRoot(absRoot, fullPath) {
			_ = tw.Close()
			_ = gw.Close()
			return nil, fmt.Errorf("path escapes workspace: %q", rawRel)
		}

		info, err := os.Lstat(fullPath)
		if err != nil {
			_ = tw.Close()
			_ = gw.Close()
			return nil, fmt.Errorf("lstat %q: %w", rawRel, err)
		}

		if info.Mode()&os.ModeSymlink != 0 {
			linkTarget, err := os.Readlink(fullPath)
			if err != nil {
				_ = tw.Close()
				_ = gw.Close()
				return nil, fmt.Errorf("readlink %q: %w", rawRel, err)
			}
			if err := validateSymlinkTarget(absRoot, fullPath, linkTarget); err != nil {
				_ = tw.Close()
				_ = gw.Close()
				return nil, fmt.Errorf("symlink %q: %w", rawRel, err)
			}
			hdr := &tar.Header{
				Name:     cleanRel,
				Typeflag: tar.TypeSymlink,
				Linkname: linkTarget,
				Mode:     0o777,
			}
			if err := tw.WriteHeader(hdr); err != nil {
				_ = tw.Close()
				_ = gw.Close()
				return nil, err
			}
			continue
		}

		if !info.Mode().IsRegular() {
			_ = tw.Close()
			_ = gw.Close()
			return nil, fmt.Errorf("unsupported non-regular file %q (mode %s)", rawRel, info.Mode())
		}

		// Ensure no parent directory component is a symlink escaping workspace.
		resolvedFile, err := filepath.EvalSymlinks(fullPath)
		if err != nil {
			_ = tw.Close()
			_ = gw.Close()
			return nil, fmt.Errorf("resolve %q: %w", rawRel, err)
		}
		if !isWithinRoot(absRoot, resolvedFile) {
			_ = tw.Close()
			_ = gw.Close()
			return nil, fmt.Errorf("resolved path escapes workspace: %q -> %q", rawRel, resolvedFile)
		}

		data, err := os.ReadFile(fullPath)
		if err != nil {
			_ = tw.Close()
			_ = gw.Close()
			return nil, fmt.Errorf("read %q: %w", rawRel, err)
		}
		hdr := &tar.Header{
			Name:     cleanRel,
			Typeflag: tar.TypeReg,
			Mode:     int64(info.Mode().Perm()),
			Size:     int64(len(data)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			_ = tw.Close()
			_ = gw.Close()
			return nil, err
		}
		if _, err := tw.Write(data); err != nil {
			_ = tw.Close()
			_ = gw.Close()
			return nil, err
		}
		if buf.Len() > maxBytes {
			_ = tw.Close()
			_ = gw.Close()
			return nil, fmt.Errorf("untracked.tar.gz exceeds %d byte cap", maxBytes)
		}
	}

	if err := tw.Close(); err != nil {
		_ = gw.Close()
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	if buf.Len() > maxBytes {
		return nil, fmt.Errorf("untracked.tar.gz size %d exceeds %d byte cap", buf.Len(), maxBytes)
	}
	return buf.Bytes(), nil
}

// ExtractValidatedTarGz extracts a validated untracked.tar.gz into workspaceDir,
// rejecting path traversal, absolute paths, symlink escapes, and oversized archives.
func ExtractValidatedTarGz(workspaceDir string, tarGz []byte, maxBytes int) error {
	if maxBytes <= 0 {
		maxBytes = MaxUntrackedTarGzBytes
	}
	if len(tarGz) > maxBytes {
		return fmt.Errorf("untracked.tar.gz size %d exceeds %d byte cap", len(tarGz), maxBytes)
	}
	absRoot, err := filepath.Abs(workspaceDir)
	if err != nil {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(absRoot); err == nil {
		absRoot = resolved
	}

	gr, err := gzip.NewReader(bytes.NewReader(tarGz))
	if err != nil {
		return fmt.Errorf("open gzip: %w", err)
	}
	defer gr.Close()

	tr := tar.NewReader(gr)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar entry: %w", err)
		}
		cleanRel, err := ValidateRelativePath(hdr.Name)
		if err != nil {
			return err
		}
		dst := filepath.Join(absRoot, filepath.FromSlash(cleanRel))
		if !isWithinRoot(absRoot, dst) {
			return fmt.Errorf("tar entry escapes workspace: %q", hdr.Name)
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dst, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode)&0o777)
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, io.LimitReader(tr, int64(maxBytes)*4)); err != nil {
				_ = f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := validateSymlinkTarget(absRoot, dst, hdr.Linkname); err != nil {
				return fmt.Errorf("symlink %q: %w", hdr.Name, err)
			}
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			_ = os.Remove(dst)
			if err := os.Symlink(hdr.Linkname, dst); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported tar entry type %q for %q", hdr.Typeflag, hdr.Name)
		}
	}
	return nil
}

func validateSymlinkTarget(absRoot, linkPath, target string) error {
	if target == "" {
		return errors.New("empty symlink target")
	}
	if filepath.IsAbs(target) {
		return fmt.Errorf("absolute symlink target rejected: %q", target)
	}
	resolved := filepath.Clean(filepath.Join(filepath.Dir(linkPath), target))
	if !isWithinRoot(absRoot, resolved) {
		return fmt.Errorf("symlink target %q escapes workspace", target)
	}
	return nil
}

func isWithinRoot(absRoot, candidate string) bool {
	rel, err := filepath.Rel(absRoot, candidate)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	return runGitEnv(ctx, dir, nil, args...)
}

func runGitEnv(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	cmdArgs := append([]string{"-c", "core.hooksPath=/dev/null", "-c", "safe.directory=*"}, args...)
	cmd := exec.CommandContext(ctx, "git", cmdArgs...)
	cmd.Dir = dir
	// Prevent git from consulting host credential helpers or global config.
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_NOSYSTEM=1",
	)
	cmd.Env = append(cmd.Env, env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("git %s failed: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
