// invariant: HOME-2829-2

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
)

// A broker_replay plan reviews pinned pull requests with a live model. The two
// compartments below keep the code of the candidate away from the network, and
// the reviewer away from the answers:
//
//	A  the prompt staging command of the plan, in isolatedCommand. The code of the
//	   candidate writes prompts to its tree. It has no network and no /var.
//	B  replayRunner, which the image owns, after each process of A ended. It gives
//	   the prompts to the reviewer through factory-broker and scores the findings.
//	   replay-case starts each reviewer in a sandbox that has the network of the
//	   actor, and that shows only the system directories and one pull request.
//
// Only a file with text goes from A to B.
const (
	replayEvaluatorEnv = "TURN_AGENT_REPLAY_EVALUATOR"
	replayModelEnv     = "REPLAY_MODEL"

	replayOracleDir = "/var/lib/review-replay-oracle"
	replayRunner    = replayOracleDir + "/runner"
	replayBundle    = replayOracleDir + "/replay-cases.bundle"
	// replayRunnerEnv names another runner in a unit test without a sandbox.
	replayRunnerEnv = "REPLAY_RUNNER_BIN"

	stagedPrompts    = ".replay-stage/prompts.json"
	maxStagedPrompts = 64 << 20

	// replayRejected is the code of the runner for a decision against the
	// candidate. Each other code except 0 is an incomplete replay, which is no
	// decision (FACT-10). replay_runner.py has the same code.
	replayRejected = 3
)

// replayEnvNames are the variables that the runner and the reviewer get besides
// commandEnvNames. The broker finds the grant from the identity of the actor.
var replayEnvNames = []string{"ANTHROPIC_BASE_URL", "NODE_EXTRA_CA_CERTS"}

func replayEnv(environ []string) []string {
	out := commandEnv(environ)
	for _, entry := range environ {
		if name, _, _ := strings.Cut(entry, "="); slices.Contains(replayEnvNames, name) {
			out = append(out, entry)
		}
	}
	return out
}

// replay is compartment B for the prompts that compartment A left in tree.
func (e *evaluator) replay(ctx context.Context, tree string, limit time.Duration, capture io.Writer, private bool) (commandRun, error) {
	if limit <= 0 {
		return commandRun{exitCode: -1, timedOut: true}, nil
	}
	work := filepath.Join(e.dir, "replay")
	if err := os.RemoveAll(work); err != nil {
		return commandRun{}, err
	}
	if err := os.Mkdir(work, 0o755); err != nil {
		return commandRun{}, err
	}
	prompts := filepath.Join(e.dir, "prompts.json")
	if err := takeStagedPrompts(tree, prompts); err != nil {
		if private {
			return commandRun{}, errHoldout
		}
		fmt.Fprintf(e.log, "the candidate staged no prompts: %v\n", err)
		return commandRun{exitCode: replayRejected}, nil
	}
	runner := replayRunner
	if other := os.Getenv(replayRunnerEnv); other != "" && !e.isolate {
		runner = other
	} else {
		if err := imageOwned(runner); err != nil {
			return commandRun{}, err
		}
		if err := imageOwned(replayBundle); err != nil {
			return commandRun{}, err
		}
	}
	args := []string{"--mode", e.plan.Stage, "--prompts", prompts, "--work", work}
	if private {
		args = append(args, "--split", "holdout", "--max-prs", strconv.Itoa(e.plan.HoldoutMaxPRs), "--holdout-dir", e.holdout)
	} else {
		args = append(args, "--bundle", replayBundle)
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, runner, args...)
	cmd.Dir = work
	cmd.Env = append(replayEnv(os.Environ()), replayModelEnv+"="+e.plan.ReplayModel, "HOME="+work, "TMPDIR="+work)
	run, err := e.wait(ctx, cmd, capture, func() {}, func() error { return nil })
	switch {
	case err != nil:
		return run, fmt.Errorf("the replay runner: %w", err)
	case run.timedOut || (run.exitCode != 0 && run.exitCode != replayRejected):
		return run, fmt.Errorf("the replay is not complete: code %d, timed out: %t", run.exitCode, run.timedOut)
	}
	return run, nil
}

// takeStagedPrompts copies the prompts out of the tree. The candidate wrote it, so
// a link must not lead to a file of the runner, and a device must not block it.
func takeStagedPrompts(tree, to string) error {
	root, err := os.OpenRoot(tree)
	if err != nil {
		return err
	}
	defer root.Close()
	in, err := root.OpenFile(stagedPrompts, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > maxStagedPrompts {
		return fmt.Errorf("%s is no regular file of at most %d bytes", stagedPrompts, maxStagedPrompts)
	}
	raw, err := io.ReadAll(io.LimitReader(in, maxStagedPrompts+1))
	if err != nil {
		return err
	}
	if len(raw) > maxStagedPrompts {
		return fmt.Errorf("%s is too large", stagedPrompts)
	}
	return os.WriteFile(to, raw, 0o600)
}

// imageOwned proves that root owns a file and each directory above it, and that no
// other user can write them. The runner is a judge of the image (OPT-2).
func imageOwned(file string) error {
	for path := file; ; path = filepath.Dir(path) {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != 0 || info.Mode().Perm()&0o022 != 0 || (path == file) != info.Mode().IsRegular() || (path != file && !info.IsDir()) {
			return fmt.Errorf("%s does not belong to the image", path)
		}
		if path == "/" {
			return nil
		}
	}
}

// --- One reviewer. -----------------------------------------------------------

const (
	replayCaseSubcommand    = "replay-case"
	replaySandboxSubcommand = "replay-sandbox"
	replayStarting          = "starting\n"
	replayWorkspace         = "/workspace"
	replayHome              = "/tmp"
	claudeSettings          = "/etc/factory-v2/claude/settings.json"
)

// replayReviewerCommand is the reviewer of the service, without an MCP server.
func replayReviewerCommand(model string) []string {
	return append([]string{
		"claude", "-p", "--dangerously-skip-permissions", "--output-format", "stream-json", "--verbose", "--model", model,
	}, reviewerClaudeArgs...)
}

// replayCaseMain reviews one workspace: the prompt comes from stdin, and the
// stream of the CLI goes to stdout. root is an empty directory for the mounts.
func replayCaseMain(workspace, root, model string) int {
	if !evaluation.ValidReplayModel(model) {
		fmt.Fprintf(os.Stderr, "turn-agent: %s: %q is not a Claude model\n", replayCaseSubcommand, model)
		return 64
	}
	code, err := replaySandbox(workspace, root, model)
	if err != nil {
		fmt.Fprintf(os.Stderr, "turn-agent: %s: %v\n", replayCaseSubcommand, err)
		return 70
	}
	return code
}

func replaySandbox(workspace, root, model string) (int, error) {
	self, err := os.Executable()
	if err != nil {
		return 0, err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return 0, err
	}
	defer r.Close()
	// The kernel ends the sandbox with the thread that started it.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	cmd := exec.Command(self, replaySandboxSubcommand, workspace, root, model)
	cmd.Dir, cmd.ExtraFiles = "/", []*os.File{w}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	// mergeEnv adds the placeholder key that the broker replaces.
	cmd.Env = mergeEnv(replayEnv(os.Environ()), nil, map[string]string{
		"HOME": replayHome, "TMPDIR": replayHome, "CLAUDE_CONFIG_DIR": replayHome + "/claude",
		// The CLI sees the user ID 0 of the namespace, which has no rights outside.
		"IS_SANDBOX": "1",
	})
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: sandboxNamespaces}
	sandboxUser(cmd.SysProcAttr)
	err = cmd.Start()
	w.Close()
	if err != nil {
		return 0, err
	}
	waitErr := cmd.Wait()
	msg, err := io.ReadAll(io.LimitReader(r, 1024))
	if err != nil {
		return 0, err
	}
	if string(msg) != replayStarting+isolatedReady {
		return 0, fmt.Errorf("the sandbox of the reviewer is not complete: %q", msg)
	}
	var exit *exec.ExitError
	if waitErr != nil && !errors.As(waitErr, &exit) {
		return 0, waitErr
	}
	return exitCode(cmd.ProcessState), nil
}

// replaySandboxMain is PID 1 of the sandbox of one reviewer.
func replaySandboxMain(workspace, root, model string) int {
	status := os.NewFile(3, "status")
	syscall.CloseOnExec(3)
	runtime.LockOSThread()
	fail := func(err error) int {
		fmt.Fprint(status, err)
		return 1
	}
	// Go's SysProcAttr.Pdeathsig compares PIDs across namespaces. PID 1
	// sees parent 0 and would kill itself. Arm the same signal here, then
	// prove that the parent still holds the read end before doing any work.
	const prSetPdeathsig = 1
	if err := prctl(prSetPdeathsig, uintptr(syscall.SIGKILL)); err != nil {
		return fail(err)
	}
	if _, err := status.WriteString(replayStarting); err != nil {
		return 1
	}
	if err := mountSandbox(workspace, root, replayWorkspace); err != nil {
		return fail(fmt.Errorf("mounts: %w", err))
	}
	// Only the prompt builder needs the fixtures of other pull requests. The
	// directory exists in the seed, but can be absent in a local test.
	const flags = syscall.MS_RDONLY | syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC
	if err := syscall.Mount("tmpfs", "/opt/factory-eval", "tmpfs", flags, "mode=0555"); err != nil && !errors.Is(err, syscall.ENOENT) {
		return fail(fmt.Errorf("hide replay fixtures: %w", err))
	}
	if err := dropPrivileges(); err != nil {
		return fail(fmt.Errorf("privileges: %w", err))
	}
	config := os.Getenv("CLAUDE_CONFIG_DIR")
	if err := os.MkdirAll(config, 0o700); err != nil {
		return fail(err)
	}
	if err := copyOptionalFile(claudeSettings, filepath.Join(config, "settings.json")); err != nil {
		return fail(err)
	}
	argv := replayReviewerCommand(model)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = replayWorkspace, os.Environ()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return fail(err)
	}
	fmt.Fprint(status, isolatedReady)
	status.Close()
	_ = cmd.Wait()
	return exitCode(cmd.ProcessState)
}
