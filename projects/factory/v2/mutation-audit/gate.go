package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
)

// The packed gates call go tool compile or rustc with set -e. They return
// the same status for a compiler error and a failed assertion. Recognize
// compiler diagnostics, not stack frames or test log lines.
var compilerError = regexp.MustCompile(`(?m)^(?:\S+\.go:\d+:\d+: |error\[E\d+\]:|error: aborting due to |FAIL\s+.*\[build failed\])`)

// Limit output from a failing test. Keep draining the pipe after the limit.
type gateLog []byte

func (l *gateLog) Write(p []byte) (int, error) {
	n := len(p)
	if left := 64*1024 - len(*l); left > 0 {
		*l = append(*l, p[:min(left, n)]...)
	}
	return n, nil
}

type candidate struct {
	tree snapshot
	path string // empty for the baseline
	data []byte
}

// As in turn-agent/evaluate.go, even two checks on the same candidate
// start from a clean tree. They share one Gate 1 deadline.
func (g gate) run(ctx context.Context, tmp, oracle string, c candidate) (string, string, error) {
	gateCtx, cancel := context.WithTimeout(ctx, time.Duration(g.Timeout)*time.Second)
	defer cancel()
	for _, check := range g.Checks {
		status, err := c.check(gateCtx, tmp, oracle, check.Cmd)
		if errors.Is(err, context.DeadlineExceeded) {
			// Only the contract's own timeout can reject a candidate.
			if ctx.Err() != nil {
				return "", "", ctx.Err()
			}
			if c.path != "" {
				return killed, check.Name, nil
			}
			err = fmt.Errorf("Gate 1 timed out after %ds", g.Timeout)
		}
		if err != nil {
			return "", "", fmt.Errorf("%s: %w", check.Name, err)
		}
		if status != surviving {
			return status, check.Name, nil
		}
	}
	return surviving, "", nil
}

func (c candidate) check(ctx context.Context, tmp, oracle, command string) (string, error) {
	work, err := os.MkdirTemp(tmp, "mutation-audit-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(work)
	dir := filepath.Join(work, "tree")
	for _, file := range c.tree.files {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		dst := filepath.Join(dir, file.path)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return "", err
		}
		content := file.data
		if file.path == c.path {
			content = c.data
		}
		if err := os.WriteFile(dst, content, file.mode|0o600); err != nil {
			return "", err
		}
	}

	command = strings.TrimSpace(command)
	if oracle != "" && strings.HasPrefix(command, "/opt/") {
		command = `"$ORACLE_ROOT"` + command
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + work, "TMPDIR=" + work,
		"ORACLE_ROOT=" + oracle, "LC_ALL=C", "GOPROXY=off", "GOTOOLCHAIN=local", "CARGO_NET_OFFLINE=true"}
	var log gateLog
	cmd.Stdout, cmd.Stderr = &log, &log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	err = cmd.Run()
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == evaluation.EvaluatorMismatchExitCode {
		return "", fmt.Errorf("oracle does not belong to this tree (exit 70)\n%s", log)
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err == nil {
		return surviving, nil
	}
	var exit *exec.ExitError
	if c.path == "" || !errors.As(err, &exit) || exit.ExitCode() < 0 || exit.ExitCode() == 126 || exit.ExitCode() == 127 {
		return "", fmt.Errorf("%w\n%s", err, log)
	}
	if exit.ExitCode() == 65 || compilerError.Match(log) {
		return notCompiled, nil
	}
	return killed, nil
}
