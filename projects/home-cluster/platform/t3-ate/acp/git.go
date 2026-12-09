package acp

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os/exec"
	"path"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// GitContext holds sanitized repository metadata detected from a local T3
// thread's working directory so remote Substrate sandboxes know which repo,
// branch, and commit the user is working on.
type GitContext struct {
	RemoteURL string
	RepoSlug  string
	Branch    string
	CommitSHA string
	Dirty     bool
}

// GitDetector inspects a local working directory and returns detected git
// metadata (or nil when cwd is not a git repository).
type GitDetector func(ctx context.Context, cwd string) *GitContext

const gitDetectTimeout = 2 * time.Second

// DetectGitContext runs fast read-only git commands in cwd to extract sanitized
// origin remote URL, branch, short HEAD SHA, and dirty status. It returns nil
// if cwd is empty, not a git worktree, or git is unavailable.
func DetectGitContext(ctx context.Context, cwd string) *GitContext {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return nil
	}

	detectCtx, cancel := context.WithTimeout(ctx, gitDetectTimeout)
	defer cancel()

	inside, err := runGit(detectCtx, cwd, "rev-parse", "--is-inside-work-tree")
	if err != nil || inside != "true" {
		return nil
	}

	gc := &GitContext{}
	if rawRemote, err := runGit(detectCtx, cwd, "config", "--get", "remote.origin.url"); err == nil && rawRemote != "" {
		gc.RemoteURL = SanitizeRemoteURL(rawRemote)
		gc.RepoSlug = NormalizeRepoSlug(gc.RemoteURL)
	}
	if branch, err := runGit(detectCtx, cwd, "symbolic-ref", "--short", "HEAD"); err == nil && branch != "" {
		gc.Branch = branch
	}
	if sha, err := runGit(detectCtx, cwd, "rev-parse", "--short=12", "HEAD"); err == nil && sha != "" {
		gc.CommitSHA = sha
	}
	if status, err := runGit(detectCtx, cwd, "status", "--porcelain", "--untracked-files=normal"); err == nil && status != "" {
		gc.Dirty = true
	}

	if gc.RemoteURL == "" && gc.Branch == "" && gc.CommitSHA == "" {
		return nil
	}
	return gc
}

func runGit(ctx context.Context, cwd string, args ...string) (string, error) {
	cmdArgs := append([]string{"-C", cwd}, args...)
	cmd := exec.CommandContext(ctx, "git", cmdArgs...)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return strings.TrimSpace(stdout.String()), nil
}

// SanitizeRemoteURL removes embedded credentials, query parameters, and
// fragments from a git remote URL so tokens/passwords are never forwarded to
// remote agents.
func SanitizeRemoteURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}

	if strings.Contains(trimmed, "://") {
		u, err := url.Parse(trimmed)
		if err != nil {
			return ""
		}
		// Preserve standard SSH username (e.g. "git") without any password;
		// strip all userinfo on HTTP(S) remotes.
		if strings.EqualFold(u.Scheme, "ssh") && u.User != nil {
			if user := u.User.Username(); user != "" {
				u.User = url.User(user)
			} else {
				u.User = nil
			}
		} else {
			u.User = nil
		}
		u.RawQuery = ""
		u.Fragment = ""
		return u.String()
	}

	// SCP-like SSH remote: [user[:pass]@]host:owner/repo.git
	if user, host, repoPath, ok := parseSCPRemote(trimmed); ok {
		if user != "" {
			return user + "@" + host + ":" + repoPath
		}
		return host + ":" + repoPath
	}

	return trimmed
}

func parseSCPRemote(raw string) (user, host, repoPath string, ok bool) {
	// Reject local paths that contain a slash before any colon or at-sign.
	searchStart := 0
	userPart := ""
	if at := strings.IndexByte(raw, '@'); at >= 0 {
		prefix := raw[:at]
		if !strings.Contains(prefix, "/") {
			userPart = prefix
			if pwSep := strings.IndexByte(userPart, ':'); pwSep >= 0 {
				userPart = userPart[:pwSep]
			}
			searchStart = at + 1
		}
	}
	rest := raw[searchStart:]
	colon := strings.IndexByte(rest, ':')
	if colon <= 0 {
		return "", "", "", false
	}
	hostPart := rest[:colon]
	if strings.Contains(hostPart, "/") {
		return "", "", "", false
	}
	pathPart := rest[colon+1:]
	if pathPart == "" {
		return "", "", "", false
	}
	return userPart, hostPart, pathPart, true
}

// NormalizeRepoSlug extracts a canonical lowercase "host/owner/repo" slug
// without a trailing ".git" suffix from an HTTP(S), SSH, or SCP-style git URL.
func NormalizeRepoSlug(raw string) string {
	sanitized := SanitizeRemoteURL(raw)
	if sanitized == "" {
		return ""
	}

	var host, repoPath string
	if strings.Contains(sanitized, "://") {
		u, err := url.Parse(sanitized)
		if err != nil {
			return ""
		}
		host = u.Hostname()
		repoPath = u.Path
	} else if _, h, p, ok := parseSCPRemote(sanitized); ok {
		host = h
		repoPath = p
	} else {
		return ""
	}

	host = strings.ToLower(strings.TrimSpace(host))
	repoPath = strings.Trim(strings.TrimSpace(repoPath), "/")
	repoPath = strings.TrimSuffix(repoPath, ".git")
	repoPath = strings.ToLower(repoPath)
	if host == "" || repoPath == "" {
		return ""
	}
	return host + "/" + repoPath
}

// MatchAgentByRepo returns the ID of the first allowlisted agent whose
// RepoPatterns match repoSlug (or its owner/repo suffix when the pattern does
// not include a hostname). Returns "" if no pattern matches.
func MatchAgentByRepo(agents []protocol.AgentDescriptor, repoSlug string) string {
	slug := strings.ToLower(strings.TrimSpace(repoSlug))
	if slug == "" {
		return ""
	}

	ownerRepo := ""
	if idx := strings.IndexByte(slug, '/'); idx >= 0 && idx+1 < len(slug) {
		ownerRepo = slug[idx+1:]
	}

	for _, agent := range agents {
		for _, rawPattern := range agent.RepoPatterns {
			pat := strings.ToLower(strings.TrimSpace(rawPattern))
			pat = strings.TrimSuffix(pat, ".git")
			pat = strings.Trim(pat, "/")
			if pat == "" {
				continue
			}
			if matchRepoPattern(pat, slug) || (ownerRepo != "" && matchRepoPattern(pat, ownerRepo)) {
				return agent.ID
			}
		}
	}
	return ""
}

func matchRepoPattern(pattern, candidate string) bool {
	if pattern == candidate {
		return true
	}
	ok, err := path.Match(pattern, candidate)
	return err == nil && ok
}

// FormatGitContextPreamble renders a concise workspace context block prepended
// to the first turn of a newly materialized thread.
func FormatGitContextPreamble(gc *GitContext) string {
	if gc == nil {
		return ""
	}
	if gc.RemoteURL == "" && gc.Branch == "" && gc.CommitSHA == "" {
		return ""
	}

	var b strings.Builder
	b.WriteString("<t3_workspace_git_context>\n")
	b.WriteString("Started from a local T3 Code git workspace (this remote Substrate sandbox has its own filesystem and does not share uncommitted local files):\n")
	if gc.RemoteURL != "" {
		b.WriteString(fmt.Sprintf("- remote: %s\n", gc.RemoteURL))
	}
	if gc.Branch != "" {
		b.WriteString(fmt.Sprintf("- branch: %s\n", gc.Branch))
	} else if gc.CommitSHA != "" {
		b.WriteString("- branch: (detached HEAD)\n")
	}
	if gc.CommitSHA != "" {
		b.WriteString(fmt.Sprintf("- head: %s\n", gc.CommitSHA))
	}
	if gc.Dirty {
		b.WriteString("- working_tree: dirty (uncommitted changes exist locally and are not present in this sandbox)\n")
	} else {
		b.WriteString("- working_tree: clean\n")
	}
	b.WriteString("</t3_workspace_git_context>")
	return b.String()
}
