package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
)

// evaluationRepo has a base commit with speed 100 and a candidate with speed 80.
type evaluationRepo struct {
	workspace, work, base, candidate string
}

func (r evaluationRepo) git(t *testing.T, args ...string) string {
	t.Helper()
	out, err := runGit(t.Context(), r.workspace, append([]string{"-c", "user.name=t", "-c", "user.email=t@example.test"}, args...)...)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(out)
}

func newEvaluationRepo(t *testing.T) evaluationRepo {
	t.Helper()
	r := evaluationRepo{workspace: t.TempDir(), work: t.TempDir()}
	r.git(t, "init", "--quiet")
	commit := func(speed string) string {
		if err := os.WriteFile(filepath.Join(r.workspace, "speed"), []byte(speed), 0o600); err != nil {
			t.Fatal(err)
		}
		r.git(t, "add", "speed")
		r.git(t, "commit", "--quiet", "-m", "speed "+speed)
		return r.git(t, "rev-parse", "HEAD")
	}
	r.base, r.candidate = commit("100"), commit("80")
	return r
}

func (r evaluationRepo) plan(change func(*evaluation.Plan)) string {
	p := evaluation.Plan{Schema: evaluation.PlanSchema, Stage: evaluation.StageGate1, BaseSHA: r.base, CandidateSHA: r.candidate, TimeoutS: 20}
	change(&p)
	raw, err := json.Marshal(p)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func (r evaluationRepo) evaluate(t *testing.T, plan string) (map[string][]byte, error) {
	t.Helper()
	runErr := runEvaluation(t.Context(), plan, r.workspace, r.work, "", false, io.Discard)
	blobs, err := evaluatorBlobs(r.work)
	if err != nil {
		t.Fatal(err)
	}
	return blobs, runErr
}

func decode[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var out T
	if err := evaluation.DecodeStrict(raw, &out); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return out
}

func TestEvaluateGate1(t *testing.T) {
	r := newEvaluationRepo(t)
	ran := filepath.Join(t.TempDir(), "ran")
	for _, tc := range []struct {
		name    string
		timeout int
		cmds    []string
		status  string
		checks  int
	}{
		{"pass", 20, []string{`test "$(cat speed)" = 80; echo dirt > dirt; echo 1 > speed`, `test ! -e dirt && test "$(cat speed)" = 80`}, evaluation.StatusComplete, 2},
		{"fail stops the gate", 20, []string{"exit 3", "touch " + ran}, evaluation.StatusPartial, 1},
		{"timeout", 1, []string{"sleep 30", "touch " + ran}, evaluation.StatusPartial, 1},
		{"a child that stays", 20, []string{"sleep 30 & exit 0"}, evaluation.StatusComplete, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			blobs, err := r.evaluate(t, r.plan(func(p *evaluation.Plan) {
				p.TimeoutS = tc.timeout
				for i, cmd := range tc.cmds {
					p.Checks = append(p.Checks, evaluation.Check{Name: "c" + strconv.Itoa(i), Cmd: cmd})
				}
			}))
			if err != nil {
				t.Fatal(err)
			}
			report := decode[evaluation.Gate1Report](t, blobs[evaluation.Gate1Blob])
			if report.Status != tc.status || len(report.Checks) != tc.checks || report.CommitSHA != r.candidate || len(blobs) != 1 {
				t.Fatalf("report = %+v", report)
			}
			last := report.Checks[len(report.Checks)-1]
			if passed := last.Status == evaluation.CheckPassed; passed != (tc.status == evaluation.StatusComplete) || last.TimedOut != (tc.timeout == 1) {
				t.Fatalf("last check = %+v", last)
			}
			if _, err := os.Stat(ran); err == nil {
				t.Fatal("a check ran after a failed one")
			}
		})
	}
}

func TestEvaluateGate2(t *testing.T) {
	r := newEvaluationRepo(t)
	gate2 := func(cmd string) string {
		return r.plan(func(p *evaluation.Plan) {
			p.Stage, p.Cmd, p.Metrics = evaluation.StageGate2, cmd, []string{"p99_us"}
			p.Order = []evaluation.Arm{evaluation.ArmBaseline, evaluation.ArmCandidate, evaluation.ArmCandidate, evaluation.ArmBaseline}
		})
	}
	blobs, err := r.evaluate(t, gate2(`test ! -e dirt; echo dirt > dirt; echo "METRIC p99_us=$(cat speed)"`))
	if err != nil {
		t.Fatal(err)
	}
	report := decode[evaluation.MetricReport](t, blobs[evaluation.MetricBlob])
	if len(report.Runs) != 4 || len(blobs) != 1 {
		t.Fatalf("report = %+v", report)
	}
	for i, want := range []struct {
		sha   string
		value float64
	}{{r.base, 100}, {r.candidate, 80}, {r.candidate, 80}, {r.base, 100}} {
		if run := report.Runs[i]; run.CommitSHA != want.sha || run.Metrics["p99_us"] != want.value {
			t.Fatalf("run %d = %+v, want %+v", i+1, run, want)
		}
	}
	blobs, err = r.evaluate(t, gate2(`echo "METRIC p99_us=$(cat speed)"
if test "$(cat speed)" = 80; then
    echo 'PROFILE_JSON {"schema":"cachegrind_profile_v1","total_est_cycles":42,"total_ir":42,"total_l1_misses":0,"total_ll_misses":0,"functions":[],"lines":[]}'
fi`))
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range decode[evaluation.MetricReport](t, blobs[evaluation.MetricBlob]).Runs {
		if run.Arm == evaluation.ArmCandidate && (run.Profile == nil || run.Profile.TotalIR != 42) ||
			run.Arm == evaluation.ArmBaseline && run.Profile != nil {
			t.Fatalf("wrong profile on run %+v", run)
		}
	}
	for name, cmd := range map[string]string{
		"malformed": `echo PROFILE_JSON bad`,
		"oversized": `printf 'PROFILE_JSON %016385d\n' 0`,
	} {
		t.Run(name, func(t *testing.T) {
			var log bytes.Buffer
			plan := gate2("echo METRIC p99_us=1; " + cmd)
			if err := runEvaluation(t.Context(), plan, r.workspace, r.work, "", false, &log); err != nil {
				t.Fatal(err)
			}
			blobs, err := evaluatorBlobs(r.work)
			if err != nil {
				t.Fatal(err)
			}
			runs := decode[evaluation.MetricReport](t, blobs[evaluation.MetricBlob]).Runs
			if len(runs) != 4 || strings.Count(log.String(), "gate 2: ignoring invalid profile:") != len(runs) {
				t.Fatalf("got %d runs, log: %s", len(runs), log.String())
			}
			for _, run := range runs {
				if run.Profile != nil || run.Metrics["p99_us"] != 1 {
					t.Fatalf("unexpected result: %+v", run)
				}
			}
		})
	}
	// A benchmark that fails gives no report, and it removes the report of an earlier run.
	for name, cmd := range map[string]string{
		"exit code":        `echo METRIC p99_us=1; exit 1`,
		"no metric":        `echo fast`,
		"only on one side": `test "$(cat speed)" = 100 && echo METRIC p99_us=1`,
	} {
		if blobs, err := r.evaluate(t, gate2(cmd)); err == nil || len(blobs) != 0 {
			t.Errorf("%s: err = %v, blobs = %v", name, err, blobs)
		}
	}
}

func TestEvaluateRejectsAnotherWorkspace(t *testing.T) {
	r := newEvaluationRepo(t)
	r.git(t, "checkout", "--quiet", "--detach", r.base)
	plan := r.plan(func(p *evaluation.Plan) { p.Checks = []evaluation.Check{{Name: "a", Cmd: "true"}} })
	if blobs, err := r.evaluate(t, plan); err == nil || len(blobs) != 0 {
		t.Fatalf("err = %v, blobs = %v", err, blobs)
	}
}

func TestStopStrays(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// The fake procfs names only the child, so the test kills nothing else.
	proc := t.TempDir()
	dir := filepath.Join(proc, strconv.Itoa(cmd.Process.Pid))
	for _, d := range []string{dir, filepath.Join(proc, "1"), filepath.Join(proc, "self")} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte("7 (a) b) S 1"), 0o600); err != nil {
		t.Fatal(err)
	}
	gone := make(chan error, 1)
	go func() {
		gone <- cmd.Wait()
		_ = os.WriteFile(filepath.Join(dir, "stat"), []byte("7 (a) b) Z 1"), 0o600)
	}()
	if err := stopStrays(proc); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Fatal("the stray process still runs")
	}
}

// runEvaluation stops stray processes (such as a session-leader daemon left by
// the last command) before writing the report and returning.
func TestEvaluateStopsStraysAfterLastCommand(t *testing.T) {
	r := newEvaluationRepo(t)
	proc := t.TempDir()
	for _, d := range []string{filepath.Join(proc, "1"), filepath.Join(proc, "self")} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	daemon := exec.Command("sleep", "60")
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	gone := make(chan error, 1)
	pidDir := filepath.Join(proc, strconv.Itoa(daemon.Process.Pid))
	plan := r.plan(func(p *evaluation.Plan) {
		// Simulate the last command leaving behind a session-leader daemon by
		// publishing its PID into the fake procfs while the check runs.
		p.Checks = []evaluation.Check{{
			Name: "spawn-daemon",
			Cmd:  fmt.Sprintf("mkdir -p %q && printf '7 (d) S 1' > %q", pidDir, filepath.Join(pidDir, "stat")),
		}}
	})
	go func() {
		gone <- daemon.Wait()
		_ = os.WriteFile(filepath.Join(pidDir, "stat"), []byte("7 (d) Z 1"), 0o600)
	}()
	var logBuf bytes.Buffer
	if err := runEvaluation(t.Context(), plan, r.workspace, r.work, proc, false, &logBuf); err != nil {
		t.Fatalf("runEvaluation: %v", err)
	}
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		_ = daemon.Process.Kill()
		t.Fatal("stray process left by the last command still runs")
	}
	blobs, err := evaluatorBlobs(r.work)
	if err != nil {
		t.Fatal(err)
	}
	report := decode[evaluation.Gate1Report](t, blobs[evaluation.Gate1Blob])
	if report.Status != evaluation.StatusComplete || len(report.Checks) != 1 {
		t.Fatalf("report = %+v", report)
	}
}

// An evaluator turn uploads the report of its stage in the committed manifest.
func TestEvaluatorTurn(t *testing.T) {
	needsNamespaces(t)
	r := newEvaluationRepo(t)
	bundle := func(name string, revs ...string) []byte {
		file := filepath.Join(t.TempDir(), name)
		r.git(t, append([]string{"bundle", "create", "--quiet", file}, revs...)...)
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	patch := bundle("patch.bundle", r.base+"..HEAD")
	r.git(t, "checkout", "--quiet", "--detach", r.base)
	base := bundle("base.bundle", "HEAD")

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{WorkspaceDir: filepath.Join(t.TempDir(), "workspace"), WorkDir: filepath.Join(openDir(t), "work"), HeartbeatInterval: 50 * time.Millisecond}
	mock, srv := newMockArtifactsServer(Assignment{
		TurnID: "e1-gate1", Role: evaluation.Role, CLI: "command", BaseSHA: r.base, MaxLifetimeSeconds: 180,
		Inputs: []string{"base.bundle", "patch.bundle"},
		Env:    map[string]string{"TURN_AGENT_WORKSPACE": cfg.WorkspaceDir, "TURN_AGENT_WORK": cfg.WorkDir},
		Command: []string{self, evaluation.Subcommand, r.plan(func(p *evaluation.Plan) {
			p.Checks = []evaluation.Check{{Name: "speed", Cmd: `test "$(cat speed)" = 80`}}
		})},
	}, map[string][]byte{"base.bundle": base, "patch.bundle": patch})
	defer srv.Close()
	client, err := NewArtifactsClient(srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if err := RunTurn(t.Context(), cfg, client); err != nil {
		t.Fatal(err)
	}
	mock.mu.Lock()
	defer mock.mu.Unlock()
	if mock.committed == nil || mock.committed.ExitCode != 0 || mock.committed.HeadSHA != r.candidate || mock.committed.BaseSHA != r.base {
		t.Fatalf("manifest = %+v", mock.committed)
	}
	report := decode[evaluation.Gate1Report](t, mock.blobs[evaluation.Gate1Blob])
	if report.Status != evaluation.StatusComplete || len(report.Checks) != 1 {
		t.Fatalf("report = %+v", report)
	}
}

// The candidate is untrusted code, so its commands do not get the address or a
// token of a service. The workflow measures the baseline with the same commit on
// both sides.
func TestEvaluatorCommandsGetNoServiceEnvironment(t *testing.T) {
	for _, name := range []string{"FACTORY_ARTIFACTS_URL", "FACTORY_ARTIFACTS_TOKEN_FILE", "SESSION_MESH_URL", "FACTORY_RUN_URL", "MESH_TOKEN", "TURN_AGENT_MODE"} {
		t.Setenv(name, "leak")
	}
	r := newEvaluationRepo(t)
	const check = `test -n "$PATH" && ! env | grep -q leak`
	blobs, err := r.evaluate(t, r.plan(func(p *evaluation.Plan) {
		p.BaseSHA = r.candidate
		p.Checks = []evaluation.Check{{Name: "env", Cmd: check}}
	}))
	if err != nil {
		t.Fatal(err)
	}
	if report := decode[evaluation.Gate1Report](t, blobs[evaluation.Gate1Blob]); report.Status != evaluation.StatusComplete {
		t.Fatalf("report = %+v", report)
	}
	r = newEvaluationRepo(t)
	blobs, err = r.evaluate(t, r.plan(func(p *evaluation.Plan) {
		p.BaseSHA, p.Stage, p.Metrics, p.Order = r.candidate, evaluation.StageGate2, []string{"ok"}, []evaluation.Arm{evaluation.ArmBaseline}
		p.Cmd = check + ` && echo "METRIC ok=1"`
	}))
	if err != nil {
		t.Fatal(err)
	}
	if report := decode[evaluation.MetricReport](t, blobs[evaluation.MetricBlob]); len(report.Runs) != 1 || report.Runs[0].Metrics["ok"] != 1 {
		t.Fatalf("report = %+v", report)
	}
}
