// invariant: HOME-2806-7
// invariant: HOME-2829-2

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
)

const (
	evaluationDir      = "evaluation"
	maxBenchmarkOutput = 16 << 20
)

// evaluator runs one stage of a plan in trees that it exports from the hydrated
// workspace. It writes its report last, so a crash leaves no report.
type evaluator struct {
	plan      evaluation.Plan
	workspace string
	dir       string // holds the tree and the report
	holdout   string // verified package, outside the workspace and exported tree
	procRoot  string // not empty only when turn-agent is PID 1 of the actor
	isolate   bool   // only a unit test of the gates turns it off
	log       io.Writer
}

func runEvaluation(ctx context.Context, rawPlan, workspace, workDir, procRoot string, isolate bool, logTo io.Writer) error {
	plan, err := evaluation.ParsePlan(rawPlan)
	if err != nil {
		return err
	}
	e := &evaluator{plan: plan, workspace: workspace, dir: filepath.Join(workDir, evaluationDir), procRoot: procRoot, isolate: isolate, log: logTo}
	if plan.BrokerReplay && os.Getenv(replayEvaluatorEnv) != "true" {
		return errors.New("a broker_replay plan needs an actor of the replay evaluator")
	}
	if err := os.RemoveAll(e.dir); err != nil {
		return err
	}
	if err := os.MkdirAll(e.dir, 0o755); err != nil {
		return err
	}
	if plan.HoldoutSHA256 != "" {
		e.holdout, err = unpackHoldout(plan)
		if err != nil {
			return err
		}
		defer os.RemoveAll(e.holdout)
	}
	head, err := runGit(ctx, workspace, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if got := strings.TrimSpace(head); got != plan.CandidateSHA {
		return fmt.Errorf("the workspace is at %s, want the candidate %s", got, plan.CandidateSHA)
	}
	var report any
	blob := evaluation.Gate1Blob
	if plan.Stage == evaluation.StageGate1 {
		report, err = e.gate1(ctx)
	} else {
		blob = evaluation.MetricBlob
		report, err = e.gate2(ctx)
	}
	if err != nil {
		return err
	}
	// Stop any process left by the last command (including session leaders)
	// before writing the report so it cannot hold stdout open or alter the report.
	if err := stopStrays(e.procRoot); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(e.dir, blob), raw, 0o600)
}

// gate1 runs the checks in order and stops at the first one that fails.
func (e *evaluator) gate1(ctx context.Context) (evaluation.Gate1Report, error) {
	report := evaluation.Gate1Report{Schema: evaluation.Gate1Schema, Status: evaluation.StatusPartial, CommitSHA: e.plan.CandidateSHA}
	end := time.Now().Add(e.plan.Timeout())
	for _, check := range e.plan.Checks {
		tree, err := e.cleanTree(ctx, evaluation.ArmCandidate)
		if err != nil {
			return report, err
		}
		var run commandRun
		if evaluation.InvokesStageHoldout(check.Cmd) {
			fmt.Fprintln(e.log, "gate 1: private replay")
			run, err = e.privateReplay(ctx, tree, check.Cmd, time.Until(end))
		} else {
			fmt.Fprintf(e.log, "gate 1: %s\n", check.Name)
			run, err = e.command(ctx, tree, check.Cmd, time.Until(end), nil)
		}
		if err != nil {
			return report, fmt.Errorf("check %s: %w", check.Name, err)
		}
		res := evaluation.CheckResult{
			Name: check.Name, Status: evaluation.CheckPassed, ExitCode: run.exitCode, TimedOut: run.timedOut, DurationMS: run.took.Milliseconds(),
		}
		if run.exitCode != 0 || run.timedOut {
			res.Status = evaluation.CheckFailed
		}
		report.Checks = append(report.Checks, res)
		if res.Status != evaluation.CheckPassed {
			return report, nil
		}
	}
	report.Status = evaluation.StatusComplete
	return report, nil
}

// gate2 runs the benchmark one time for each arm in the order of the plan. A
// benchmark that fails or prints no metric gives an error and no report.
func (e *evaluator) gate2(ctx context.Context) (evaluation.MetricReport, error) {
	report := evaluation.MetricReport{Schema: evaluation.MetricSchema}
	for i, arm := range e.plan.Order {
		tree, err := e.cleanTree(ctx, arm)
		if err != nil {
			return report, err
		}
		fmt.Fprintf(e.log, "gate 2: run %d of %d, %s\n", i+1, len(e.plan.Order), arm)
		var out bytes.Buffer
		run, err := e.command(ctx, tree, e.plan.Cmd, e.plan.Timeout(), &limitedWriter{w: &out, limit: maxBenchmarkOutput})
		if err != nil {
			return report, fmt.Errorf("run %d (%s): %w", i+1, arm, err)
		}
		if run.timedOut || run.exitCode != 0 {
			return report, fmt.Errorf("run %d (%s): the benchmark ended with code %d, timed out: %t", i+1, arm, run.exitCode, run.timedOut)
		}
		if out.Len() >= maxBenchmarkOutput {
			return report, fmt.Errorf("run %d (%s): the benchmark printed more than %d bytes", i+1, arm, maxBenchmarkOutput)
		}
		metrics, err := evaluation.ParseMetrics(out.Bytes(), e.plan.Metrics)
		if err != nil {
			return report, fmt.Errorf("run %d (%s): %w", i+1, arm, err)
		}
		profile, err := evaluation.ParseProfile(out.Bytes())
		if err != nil {
			fmt.Fprintf(e.log, "gate 2: ignoring invalid profile: %v\n", err)
			profile = nil
		}
		report.Runs = append(report.Runs, evaluation.MetricRun{
			Arm: arm, CommitSHA: e.plan.SHA(arm), DurationMS: run.took.Milliseconds(), Metrics: metrics, Profile: profile,
		})
	}
	return report, nil
}

// cleanTree exports the commit of an arm, without any file of an earlier command.
// No process of an earlier command runs on. The tree has no .git, so a command
// cannot leave a Git configuration that the runner then reads. Both arms have the
// same path, so the path does not change a build.
func (e *evaluator) cleanTree(ctx context.Context, arm evaluation.Arm) (string, error) {
	if err := stopStrays(e.procRoot); err != nil {
		return "", err
	}
	tree, index := filepath.Join(e.dir, "tree"), filepath.Join(e.dir, "index")
	for _, old := range []string{tree, index} {
		if err := os.RemoveAll(old); err != nil {
			return "", err
		}
	}
	if err := os.Mkdir(tree, 0o755); err != nil {
		return "", err
	}
	// The index of the workspace stays as it is.
	env := []string{"GIT_INDEX_FILE=" + index}
	for _, args := range [][]string{
		{"read-tree", e.plan.SHA(arm)},
		{"checkout-index", "--all", "--prefix=" + tree + "/"},
	} {
		if _, err := runGitEnv(ctx, e.workspace, env, args...); err != nil {
			return "", err
		}
	}
	if e.isolate && os.Geteuid() == 0 {
		return tree, filepath.WalkDir(tree, func(path string, _ os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			return os.Lchown(path, candidateID, candidateID)
		})
	}
	return tree, nil
}

type commandRun struct {
	exitCode int
	timedOut bool
	took     time.Duration
}

// command runs one visible command of the plan.
func (e *evaluator) command(ctx context.Context, tree, command string, limit time.Duration, capture io.Writer) (commandRun, error) {
	if !e.plan.BrokerReplay || !evaluation.InvokesStageLive(command) {
		return e.run(ctx, tree, command, limit, capture)
	}
	return e.stageReplay(ctx, tree, command, limit, capture, false)
}

// Both stages only write prompts. The runner of the image gives the result.
func (e *evaluator) stageReplay(ctx context.Context, tree, command string, limit time.Duration, capture io.Writer, private bool) (commandRun, error) {
	staged, err := e.run(ctx, tree, command, limit, nil) // the candidate prints no metric
	if err != nil || staged.exitCode != 0 || staged.timedOut {
		if private {
			return commandRun{}, errHoldout
		}
		return staged, err
	}
	if err := stopStrays(e.procRoot); err != nil {
		return commandRun{}, err
	}
	run, err := e.replay(ctx, tree, limit-staged.took, capture, private)
	run.took += staged.took
	return run, err
}

// run runs one shell command of the candidate.
func (e *evaluator) run(ctx context.Context, dir, command string, limit time.Duration, capture io.Writer) (commandRun, error) {
	if limit <= 0 {
		return commandRun{exitCode: -1, timedOut: true}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.Dir, cmd.Env = dir, commandEnv(os.Environ())
	started, isolated := func() {}, func() error { return nil }
	if e.isolate {
		root := filepath.Join(e.dir, "root")
		if err := os.MkdirAll(root, 0o755); err != nil {
			return commandRun{}, err
		}
		var err error
		if started, isolated, err = isolatedCommand(cmd, dir, root, command); err != nil {
			return commandRun{}, err
		}
		cmd.Env = append(cmd.Env, "HOME=/tmp", "TMPDIR=/tmp") // the last value of a name counts
	}
	return e.wait(ctx, cmd, capture, started, isolated)
}

// wait runs cmd in its own process group and kills the group after it. The output
// goes to the log of the turn, and stdout also to capture.
func (e *evaluator) wait(ctx context.Context, cmd *exec.Cmd, capture io.Writer, started func(), isolated func() error) (commandRun, error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.Stdout, cmd.Stderr = e.log, e.log
	if capture != nil {
		cmd.Stdout = io.MultiWriter(e.log, capture)
	}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	// A child that holds the output open must not hold the evaluation.
	cmd.WaitDelay = 5 * time.Second

	start := time.Now()
	err := cmd.Start()
	started()
	if err != nil {
		return commandRun{}, errors.Join(err, isolated())
	}
	err = cmd.Wait()
	res := commandRun{exitCode: cmd.ProcessState.ExitCode(), took: time.Since(start), timedOut: errors.Is(ctx.Err(), context.DeadlineExceeded)}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) && !errors.Is(err, exec.ErrWaitDelay) && !res.timedOut {
		return res, err
	}
	// Without a complete sandbox, the exit code says nothing about the candidate.
	if err := isolated(); err != nil && !res.timedOut {
		return res, err
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		fmt.Fprintln(e.log, "the command left a process that held its output")
	}
	return res, nil
}

// commandEnvNames are the only variables that a command of the candidate gets.
var commandEnvNames = []string{
	"PATH", "HOME", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "TZ", "TMPDIR", "SSL_CERT_FILE", "SSL_CERT_DIR",
	"XDG_CACHE_HOME", "GOROOT", "GOPATH", "GOCACHE", "GOMODCACHE", "GOTOOLCHAIN", "CARGO_HOME", "RUSTUP_HOME", "JAVA_HOME",
}

// commandEnv drops the address and the token of factory-artifacts, session-mesh,
// factory-run and each other service (OPT-2): the candidate is untrusted code.
// isolate.go hides /proc and the network of the actor.
func commandEnv(environ []string) []string {
	out := []string{}
	for _, entry := range environ {
		if name, _, _ := strings.Cut(entry, "="); slices.Contains(commandEnvNames, name) {
			out = append(out, entry)
		}
	}
	return out
}

// stopStrays kills each process of the actor except turn-agent (PID 1) and this
// one. A process that an earlier command left would disturb the next run.
func stopStrays(procRoot string) error {
	if procRoot == "" {
		return nil
	}
	for end := time.Now().Add(5 * time.Second); ; {
		entries, err := os.ReadDir(procRoot)
		if err != nil {
			return err
		}
		left := 0
		for _, entry := range entries {
			pid, err := strconv.Atoi(entry.Name())
			if err != nil || pid == 1 || pid == os.Getpid() || isZombie(procRoot, pid) {
				continue
			}
			left++
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		if left == 0 {
			return nil
		}
		if time.Now().After(end) {
			return fmt.Errorf("%d processes of an earlier command did not stop", left)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// isZombie also reports a process that is gone.
func isZombie(procRoot string, pid int) bool {
	stat, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return true
	}
	_, rest, ok := bytes.Cut(stat[max(bytes.LastIndexByte(stat, ')'), 0):], []byte(" "))
	return ok && bytes.HasPrefix(rest, []byte("Z"))
}

// evaluatorBlobs reads the report of an evaluator turn. A turn without a report
// commits none, and author-apply then rejects it.
func evaluatorBlobs(workDir string) (map[string][]byte, error) {
	blobs := map[string][]byte{}
	for _, name := range []string{evaluation.Gate1Blob, evaluation.MetricBlob} {
		data, err := os.ReadFile(filepath.Join(workDir, evaluationDir, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		blobs[name] = data
	}
	return blobs, nil
}

func evaluateMain(rawPlan string) {
	procRoot := ""
	if os.Getppid() == 1 {
		procRoot = defaultProcRoot
	}
	err := runEvaluation(context.Background(), rawPlan, envOr("TURN_AGENT_WORKSPACE", "/workspace"), envOr("TURN_AGENT_WORK", "/work"), procRoot, true, os.Stdout)
	if err != nil {
		log.Fatalf("turn-agent: %s: %v", evaluation.Subcommand, err)
	}
}
