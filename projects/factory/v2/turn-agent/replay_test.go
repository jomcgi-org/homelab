// invariant: HOME-2829-2

package main

import (
	"bytes"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
)

const replayModel = "claude-sonnet-5-6"

// replayRepo has a repository, and a runner that a shell script plays.
func replayRepo(t *testing.T, runner string) evaluationRepo {
	t.Helper()
	file := filepath.Join(t.TempDir(), "runner")
	if err := os.WriteFile(file, []byte("#!/bin/sh\nset -eu\n"+runner), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(replayEvaluatorEnv, "true")
	t.Setenv(replayRunnerEnv, file)
	return newEvaluationRepo(t)
}

const (
	stageScript = `mkdir .replay-stage && echo "prompts at $(cat speed)" > .replay-stage/prompts.json`
	stageLive   = `sh -c '` + stageScript + `' stage-live`
)

func replayGate2(r evaluationRepo, cmd string) string {
	return r.plan(func(p *evaluation.Plan) {
		p.Stage, p.Cmd, p.Metrics = evaluation.StageGate2, cmd, []string{"control_false_blocks"}
		p.Order = []evaluation.Arm{evaluation.ArmCandidate}
		p.BrokerReplay, p.ReplayModel = true, replayModel
	})
}

func replayGate1(r evaluationRepo, cmds ...string) string {
	return r.plan(func(p *evaluation.Plan) {
		for i, cmd := range cmds {
			p.Checks = append(p.Checks, evaluation.Check{Name: "c" + strconv.Itoa(i), Cmd: cmd})
		}
		p.BrokerReplay, p.ReplayModel = true, replayModel
	})
}

func TestReplayRunsTheRunnerOnTheStagedPrompts(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "seen")
	r := replayRepo(t, `{ echo "$@"; cat "$4"; env; } > `+seen+`
echo METRIC control_false_blocks=2
`)
	t.Setenv("ANTHROPIC_BASE_URL", "http://broker.test/anthropic")
	t.Setenv("FACTORY_ARTIFACTS_TOKEN_FILE", "leak")
	// Only the runner gives a metric: a line of the candidate would be the second one.
	blobs, err := r.evaluate(t, replayGate2(r, `sh -c '`+stageScript+`; echo METRIC control_false_blocks=0; test -z "${ANTHROPIC_BASE_URL-}"' stage-live`))
	if err != nil {
		t.Fatal(err)
	}
	report := decode[evaluation.MetricReport](t, blobs[evaluation.MetricBlob])
	if len(report.Runs) != 1 || report.Runs[0].CommitSHA != r.candidate || report.Runs[0].Metrics["control_false_blocks"] != 2 {
		t.Fatalf("report = %+v", report)
	}
	raw, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"--mode gate2 --prompts ",
		"--bundle /var/lib/review-replay-oracle/replay-cases.bundle",
		"prompts at 80",
		"REPLAY_MODEL=" + replayModel,
		"ANTHROPIC_BASE_URL=http://broker.test/anthropic",
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("the runner did not see %q:\n%s", want, raw)
		}
	}
	if strings.Contains(string(raw), "leak") {
		t.Errorf("the runner has the token of a service:\n%s", raw)
	}
}

// Code 3 of the runner is a decision against the candidate. Each other failure is
// an incomplete replay, which gives no report.
func TestReplayGate1(t *testing.T) {
	for name, tc := range map[string]struct {
		runner, stage string
		timeout       int
		status        string // empty without a report
	}{
		"pass":            {"exit 0", stageLive, 20, evaluation.StatusComplete},
		"rejected":        {"exit 3", stageLive, 20, evaluation.StatusPartial},
		"incomplete":      {"exit 1", stageLive, 20, ""},
		"budget":          {"exit 75", stageLive, 20, ""},
		"timeout":         {"sleep 30", stageLive, 1, ""},
		"no prompts":      {"exit 0", `true stage-live`, 20, evaluation.StatusPartial},
		"stage fails":     {"exit 0", `sh -c 'exit 70' stage-live`, 20, evaluation.StatusPartial},
		"a link":          {"exit 0", `sh -c 'mkdir .replay-stage && ln -s /etc/passwd .replay-stage/prompts.json' stage-live`, 20, evaluation.StatusPartial},
		"a directory":     {"exit 0", `mkdir -p .replay-stage/prompts.json stage-live`, 20, evaluation.StatusPartial},
		"a pipe":          {"exit 0", `sh -c 'mkdir .replay-stage && mkfifo .replay-stage/prompts.json' stage-live`, 20, evaluation.StatusPartial},
		"a linked parent": {"exit 0", `sh -c 'ln -s /etc .replay-stage' stage-live`, 20, evaluation.StatusPartial},
	} {
		t.Run(name, func(t *testing.T) {
			r := replayRepo(t, tc.runner)
			plan := replayGate1(r, "true", tc.stage)
			plan = strings.Replace(plan, `"timeout_s":20`, `"timeout_s":`+strconv.Itoa(tc.timeout), 1)
			blobs, err := r.evaluate(t, plan)
			if tc.status == "" {
				if err == nil || len(blobs) != 0 {
					t.Fatalf("err = %v, blobs = %s", err, blobs)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			report := decode[evaluation.Gate1Report](t, blobs[evaluation.Gate1Blob])
			if report.Status != tc.status || len(report.Checks) != 2 {
				t.Fatalf("report = %+v", report)
			}
			if report.Checks[1].EvaluatorMismatch() != (name == "stage fails") {
				t.Fatalf("report = %+v", report)
			}
		})
	}
}

func TestReplayNeedsItsZone(t *testing.T) {
	r := replayRepo(t, "echo METRIC control_false_blocks=0")
	t.Setenv(replayEvaluatorEnv, "")
	if blobs, err := r.evaluate(t, replayGate2(r, stageLive)); err == nil || !strings.Contains(err.Error(), "replay evaluator") || len(blobs) != 0 {
		t.Fatalf("err = %v, blobs = %v", err, blobs)
	}
	// An offline plan with the same command starts no runner.
	offline := r.plan(func(p *evaluation.Plan) { p.Checks = []evaluation.Check{{Name: "a", Cmd: "true stage-live"}} })
	t.Setenv(replayRunnerEnv, "/nonexistent")
	if blobs, err := r.evaluate(t, offline); err != nil || len(blobs) != 1 {
		t.Fatalf("err = %v, blobs = %v", err, blobs)
	}
}

// With a sandbox, the environment cannot name another runner.
func TestReplayRunnerBelongsToTheImage(t *testing.T) {
	r := replayRepo(t, "echo METRIC control_false_blocks=0")
	tree := t.TempDir()
	if err := os.Mkdir(filepath.Join(tree, ".replay-stage"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree, stagedPrompts), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := &evaluator{dir: r.work, isolate: true, log: t.Output(), plan: evaluation.Plan{Stage: evaluation.StageGate1, ReplayModel: replayModel}}
	if run, err := e.replay(t.Context(), tree, time.Minute, nil, false); err == nil {
		t.Fatalf("run = %+v", run)
	}
	if err := imageOwned("/etc/passwd"); err != nil {
		t.Error(err)
	}
	mine := filepath.Join(t.TempDir(), "runner")
	if err := os.WriteFile(mine, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{mine, "/etc", "/nonexistent"} {
		if err := imageOwned(file); err == nil {
			t.Errorf("%s belongs to the image", file)
		}
	}
}

func TestReplayReviewerCommand(t *testing.T) {
	want := "claude -p --dangerously-skip-permissions --output-format stream-json --verbose --model claude-sonnet-5-6 " +
		"--setting-sources user --strict-mcp-config --disallowedTools Bash,Edit,Write,NotebookEdit"
	if got := strings.Join(replayReviewerCommand(replayModel), " "); got != want {
		t.Fatalf("command = %s", got)
	}
	if code := replayCaseMain(t.TempDir(), t.TempDir(), "--mcp-config=x"); code != 64 {
		t.Fatalf("code = %d", code)
	}
}

// The reviewer sees one pull request and the network of the actor. It sees neither
// the labels below /var nor the files of the runner.
func TestReplaySandboxShowsOnlyTheWorkspace(t *testing.T) {
	needsNamespaces(t)
	dir := openDir(t)
	workspace, root := filepath.Join(dir, "workspace"), filepath.Join(dir, "root")
	for _, d := range []string{
		filepath.Join(workspace, "bin"), root,
		filepath.Join(dir, "replay.git"), filepath.Join(dir, "later", "workspace"),
		filepath.Join(dir, "tree", ".replay-holdout"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"later/workspace/other-pr", "tree/.replay-holdout/1.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("private fixture"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	service, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	port := strconv.Itoa(service.Addr().(*net.TCPAddr).Port)
	claude := `#!/bin/bash
fail() { echo "failed: $1"; exit 9; }
test "$(cat)" = "the prompt" || fail prompt
test "$PWD" = /workspace -a -e /workspace/bin/claude || fail workspace
for d in /var /work /home /run /src /.old /opt/factory-eval/live-fixtures \
         /workspace/.replay-holdout /workspace/../tree /workspace/other-pr \
         /workspace/.git /workspace/../replay.git /workspace/../later ` + dir + `; do
    test ! -e "$d" || fail "$d"
done
touch /usr/x 2>/dev/null && fail "system directory"
test "$HOME" = /tmp -a -d "$CLAUDE_CONFIG_DIR" -a "$IS_SANDBOX" = 1 || fail environment
env | grep -q leak && fail "service token"
test -e /proc/self/fd/3 && fail descriptor
if test -e /proc/self/status; then grep -q '^CapEff:[[:space:]]*0*$' /proc/self/status || fail capability; fi
echo > /dev/tcp/127.0.0.1/` + port + ` || fail network
echo "args: $*"
exit 7
`
	if err := os.WriteFile(filepath.Join(workspace, "bin", "claude"), []byte(claude), 0o755); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, replayCaseSubcommand, workspace, root, replayModel)
	cmd.Env = []string{"PATH=/workspace/bin:/usr/bin:/bin", "ANTHROPIC_BASE_URL=http://broker.test", "FACTORY_ARTIFACTS_TOKEN_FILE=leak"}
	cmd.Stdin = strings.NewReader("the prompt")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	_ = cmd.Run()
	if code := exitCode(cmd.ProcessState); code != 7 || !strings.Contains(out.String(), "args: -p --dangerously-skip-permissions") {
		t.Fatalf("code = %d: %s", code, out.String())
	}
}

// A runner that stops waiting for a reviewer ends its whole sandbox.
func TestReplaySandboxEndsWithItsParent(t *testing.T) {
	needsNamespaces(t)
	dir := openDir(t)
	workspace, root := filepath.Join(dir, "workspace"), filepath.Join(dir, "root")
	for _, d := range []string{filepath.Join(workspace, "bin"), root} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(workspace, 0o777); err != nil {
		t.Fatal(err)
	}
	claude := "#!/bin/sh\ntouch started; sleep 2; touch late\n"
	if err := os.WriteFile(filepath.Join(workspace, "bin", "claude"), []byte(claude), 0o755); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, replayCaseSubcommand, workspace, root, replayModel)
	cmd.Env = []string{"PATH=/workspace/bin:/usr/bin:/bin"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(workspace, "started")); err == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the reviewer did not start")
		}
	}
	_ = cmd.Process.Signal(syscall.SIGKILL)
	_ = cmd.Wait()
	time.Sleep(3 * time.Second)
	if _, err := os.Stat(filepath.Join(workspace, "late")); err == nil {
		t.Fatal("the reviewer still ran")
	}
}
