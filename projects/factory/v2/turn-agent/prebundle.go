package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const preBundleEnv = "TURN_AGENT_PRE_BUNDLE_CHECKS"

var errFormattingRequired = errors.New("formatting required")

// The assignment selects names, never a shell command or a script in the
// checkout. Only include offline tools with a local repair mode.
type offlineCheck struct {
	name    string
	check   []string
	repair  []string
	matches func(string) bool
	files   []string
}

func configuredChecks(raw string) ([]offlineCheck, error) {
	var checks []offlineCheck
	seen := map[string]bool{}
	for part := range strings.SplitSeq(raw, ",") {
		name := strings.TrimSpace(part)
		if seen[name] {
			return nil, fmt.Errorf("duplicate check %q", name)
		}
		seen[name] = true
		c := offlineCheck{name: name}
		switch name {
		case "gofmt", "gofumpt", "shfmt":
			ext := ".go"
			if name == "shfmt" {
				ext = ".sh"
			}
			c.matches = func(path string) bool { return filepath.Ext(path) == ext }
			c.check = []string{name, "-l"}
			c.repair = []string{name, "-w"}
		case "ruff-check", "ruff-format":
			c.matches = func(path string) bool { return filepath.Ext(path) == ".py" }
			if name == "ruff-check" {
				c.check = []string{"ruff", "check", "--no-cache", "--no-fix"}
				c.repair = []string{"ruff", "check", "--no-cache", "--fix", "--no-unsafe-fixes"}
			} else {
				c.check = []string{"ruff", "format", "--no-cache", "--check"}
				c.repair = []string{"ruff", "format", "--no-cache"}
			}
		case "buildifier":
			c.matches = func(path string) bool {
				switch filepath.Base(path) {
				case "BUILD", "BUILD.bazel", "WORKSPACE", "WORKSPACE.bazel", "MODULE.bazel":
					return true
				}
				return filepath.Ext(path) == ".bzl"
			}
			c.check = []string{name, "-mode=check"}
			c.repair = []string{name, "-mode=fix"}
		default:
			return nil, fmt.Errorf("unknown offline check %.80q", name)
		}
		checks = append(checks, c)
	}
	return checks, nil
}

// preBundle runs at the same point for a single turn and a resident wake.
// Leave the upload reserve intact even when the CLI used its full budget.
func preBundle(ctx context.Context, dir string, a *Assignment, result *ExecResult, deadline time.Time) *PreBundleReport {
	if a.Role != "coder" {
		return nil
	}
	raw := strings.TrimSpace(a.Env[preBundleEnv])
	if raw == "" {
		return nil
	}
	report := &PreBundleReport{Status: "skipped"}
	if result.ExitCode != 0 || result.TimedOut || result.Aborted || a.BaseSHA == "" {
		return report
	}

	ctx, cancel := context.WithTimeout(ctx, min(time.Minute, time.Until(deadline)))
	defer cancel()
	if err := report.verify(ctx, dir, a, raw); err != nil {
		// Keep the workspace for recovery. author-apply refuses a nonzero
		// manifest even when the turn produced a bundle.
		report.Status = "failed"
		result.ExitCode = 1
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			report.Status = "budget_exhausted"
			result.TimedOut = true
			err = ctx.Err()
		}
		result.StderrExcerpt = strings.TrimSpace(fmt.Sprintf("pre-bundle: %.4096s\n%s", err, result.StderrExcerpt))
	}
	return report
}

func (r *PreBundleReport) verify(ctx context.Context, dir string, a *Assignment, raw string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	checks, err := configuredChecks(raw)
	if err != nil {
		return err
	}
	files, err := selectCheckFiles(ctx, dir, a.BaseSHA, checks)
	if err != nil || len(files) == 0 {
		return err
	}

	var lint, formatters []offlineCheck
	needsRepair := false
	for _, c := range checks {
		if len(c.files) == 0 {
			continue
		}
		if c.name == "ruff-check" {
			lint = append(lint, c)
		} else {
			formatters = append(formatters, c)
		}
		if err := r.run(ctx, dir, c, "check"); err != nil {
			var exit *exec.ExitError
			if ctx.Err() != nil || (!errors.Is(err, errFormattingRequired) && !errors.As(err, &exit)) {
				return err
			}
			needsRepair = true
		}
	}
	if !needsRepair {
		r.Status = "passed"
		return nil
	}

	// Removing an import can leave a leading blank line. Run all matching
	// formatters after lint fixes, even if their first check passed.
	var repairErr error
	for _, c := range append(lint, formatters...) {
		if err := r.run(ctx, dir, c, "repair"); err != nil {
			var exit *exec.ExitError
			if ctx.Err() != nil || !errors.As(err, &exit) {
				return err
			}
			// Ruff exits 1 when findings remain after --fix. The formatter
			// can still clear them, so let the recheck decide.
			if c.name == "ruff-check" && exit.ExitCode() == 1 {
				continue
			}
			repairErr = errors.Join(repairErr, err)
		}
	}
	if repairErr != nil {
		return repairErr
	}
	for _, c := range checks {
		if len(c.files) > 0 {
			if err := r.run(ctx, dir, c, "recheck"); err != nil {
				return err
			}
		}
	}

	// Keep the prior head as a parent on resumed turns. --only leaves any
	// unrelated staged edits out of the bundle.
	message := "style: apply pre-bundle fixes"
	if issue := regexp.MustCompile(`\bHOME-[0-9]+\b`).FindString(a.TurnID); issue != "" {
		message += "\n\nRefs " + issue
	}
	args := []string{"--literal-pathspecs", "commit", "--only", "-qm", message, "--"}
	if _, err := runGit(ctx, dir, append(args, files...)...); err != nil {
		return fmt.Errorf("commit repairs: %w", err)
	}
	r.Status = "repaired"
	return nil
}

// selectCheckFiles uses the same range as patch.bundle. With renames off,
// each raw record has one NUL-delimited path, including a rename destination.
func selectCheckFiles(ctx context.Context, dir, base string, checks []offlineCheck) ([]string, error) {
	raw, err := runGit(ctx, dir, "diff", "--raw", "-z", "--no-renames", "--no-ext-diff", "--no-textconv", base, "HEAD", "--")
	if err != nil {
		return nil, err
	}
	var files []string
	for raw != "" {
		header, rest, ok := strings.Cut(raw, "\x00")
		path, tail, found := strings.Cut(rest, "\x00")
		fields := strings.Fields(header)
		if !ok || !found || len(fields) != 5 || path == "" {
			return nil, errors.New("invalid git diff record")
		}
		raw = tail
		if fields[1] != "100644" && fields[1] != "100755" {
			continue // deletion, symlink or submodule
		}
		matched := false
		for i := range checks {
			if checks[i].matches(path) {
				// A leading dash in a filename must never become a flag.
				checks[i].files = append(checks[i].files, "./"+path)
				matched = true
			}
		}
		if matched {
			files = append(files, path)
		}
	}
	if len(files) == 0 {
		return nil, nil
	}
	// A worktree edit could mask a committed failure or get folded into a
	// repair. Refuse to touch any selected file with staged or unstaged edits.
	args := []string{"--literal-pathspecs", "status", "--porcelain", "-z", "--untracked-files=no", "--"}
	status, err := runGit(ctx, dir, append(args, files...)...)
	if err != nil {
		return nil, err
	}
	if status != "" {
		return nil, errors.New("checked files have uncommitted changes")
	}
	return files, nil
}

func (r *PreBundleReport) run(ctx context.Context, dir string, c offlineCheck, phase string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	argv := c.check
	if phase == "repair" {
		argv = c.repair
	}
	cmd := exec.CommandContext(ctx, argv[0], append(argv[1:], c.files...)...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "LC_ALL=C", "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = drainGrace
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &limitedWriter{w: &stdout, limit: 4096}
	cmd.Stderr = &limitedWriter{w: &stderr, limit: 4096}
	err := cmd.Run()
	// The -l formatters report drift on stdout with a zero exit code.
	if err == nil && argv[1] == "-l" && stdout.Len() != 0 {
		err = errFormattingRequired
	}
	run := PreBundleRun{Check: c.name, Phase: phase, Files: len(c.files), Status: "passed"}
	if err != nil {
		run.Status = "failed"
		err = fmt.Errorf("%s %s: %w: %s", c.name, phase, err, strings.TrimSpace(stderr.String()+stdout.String()))
	}
	r.Runs = append(r.Runs, run)
	return err
}
