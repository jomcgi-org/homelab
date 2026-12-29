// invariant: HOME-2806-7

package main

import (
	"io"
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

// namespaceProbe makes TestMain mount in the new namespaces. AppArmor can let a
// user create them and then refuse each mount.
const namespaceProbe = "namespace-probe"

// needsNamespaces skips a test on a developer machine that does not let a user
// create namespaces. In Bazel, the test must run.
func needsNamespaces(t *testing.T) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, namespaceProbe)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{HostID: os.Geteuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{HostID: os.Getegid(), Size: 1}},
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatalf("no namespaces: %v: %s", err, out)
		}
		t.Skipf("no namespaces: %v: %s", err, out)
	}
}

// openDir gives a directory that the user of the commands can pass, as /work is
// in an actor. The parent of t.TempDir has mode 0700.
func openDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// isolatedEvaluator gives an evaluator with a report of an earlier run beside
// the tree.
func isolatedEvaluator(t *testing.T) (e *evaluator, tree string) {
	t.Helper()
	needsNamespaces(t)
	e = &evaluator{dir: openDir(t), isolate: true, log: t.Output()}
	tree = filepath.Join(e.dir, "tree")
	if err := os.Mkdir(tree, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.dir, evaluation.Gate1Blob), []byte("report"), 0o600); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(tree, candidateID, candidateID); err != nil {
			t.Fatal(err)
		}
	}
	return e, tree
}

func TestIsolatedCommandReachesNothingOfTheRunner(t *testing.T) {
	t.Setenv("FACTORY_ARTIFACTS_TOKEN_FILE", "leak")
	e, tree := isolatedEvaluator(t)
	service, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	port := strconv.Itoa(service.Addr().(*net.TCPAddr).Port)
	self := strconv.Itoa(os.Getpid())

	proc, err := e.run(t.Context(), tree, "test -e /proc/self", 20*time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	hasProc := proc.exitCode == 0

	for name, cmd := range map[string]string{
		"tree is writable":        `test "$PWD" = /src && echo x > made && mkdir /tmp/a && echo x > /dev/shm/a && echo x > /dev/null`,
		"report":                  `test ! -e ` + e.dir,
		"other directories":       `test ! -e /work && test ! -e /workspace && test ! -e /run && test ! -e /var && test ! -e /home && test ! -e /.old`,
		"system is read-only":     `! touch /usr/x 2>/dev/null && ! touch /etc/x 2>/dev/null && ! touch /x 2>/dev/null`,
		"runner is not in proc":   `test "$(ls /proc | grep -c '^[0-9]')" -lt 10 && ! cat /proc/*/environ 2>/dev/null | tr '\0' '\n' | grep -q leak`,
		"sandbox init is closed":  `! cat /proc/1/environ 2>/dev/null && ! ls /proc/1/root/ 2>/dev/null`,
		"runner gets no signal":   `test ` + self + ` -lt 100 || ! kill -0 ` + self + ` 2>/dev/null`,
		"no service on loopback":  `! bash -c 'echo > /dev/tcp/127.0.0.1/` + port + `' 2>/dev/null`,
		"loopback only":           `test "$(tail -n +3 /proc/net/dev | grep -vc '^ *lo:')" = 0 && test "$(tail -n +2 /proc/net/route | wc -l)" = 0`,
		"no capability":           `grep -q '^CapEff:[[:space:]]*0*$' /proc/self/status && grep -q '^CapBnd:[[:space:]]*0*$' /proc/self/status && grep -q '^NoNewPrivs:[[:space:]]*1$' /proc/self/status`,
		"no new mount":            `! mount -t tmpfs none /tmp 2>/dev/null && ! mount -o remount,rw /usr 2>/dev/null`,
		"no file of the runner":   `test ! -e /proc/self/fd/3`,
		"environment has only it": `test "$HOME" = /tmp && ! env | grep -q leak`,
	} {
		t.Run(name, func(t *testing.T) {
			if strings.Contains(cmd, "/proc/") && !hasProc {
				t.Skip("this container masks /proc, so the sandbox has none")
			}
			run, err := e.run(t.Context(), tree, cmd, 20*time.Second, nil)
			if err != nil || run.exitCode != 0 || run.timedOut {
				t.Fatalf("run = %+v, err = %v", run, err)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(tree, "made")); err != nil {
		t.Error(err)
	}
	if report, err := os.ReadFile(filepath.Join(e.dir, evaluation.Gate1Blob)); err != nil || string(report) != "report" {
		t.Errorf("report = %q, %v", report, err)
	}
	if left, err := os.ReadDir(filepath.Join(e.dir, "root")); err != nil || len(left) != 0 {
		t.Errorf("the mounts reached the runner: %v, %v", left, err)
	}
}

func TestIsolatedCommandResult(t *testing.T) {
	e, tree := isolatedEvaluator(t)
	for cmd, want := range map[string]commandRun{
		"true":       {},
		"exit 7":     {exitCode: 7},
		"kill -9 $$": {exitCode: 137},
		"sleep 30":   {exitCode: -1, timedOut: true},
	} {
		run, err := e.run(t.Context(), tree, cmd, 3*time.Second, nil)
		run.took = 0
		if err != nil || run != want {
			t.Errorf("%s: run = %+v, err = %v, want %+v", cmd, run, err, want)
		}
	}
	// Linux ignores the signal. gVisor ends the sandbox, and that is no success.
	if run, err := e.run(t.Context(), tree, "kill -9 1; sleep 0.2; exit 7", 20*time.Second, nil); err != nil || run.exitCode == 0 {
		t.Errorf("kill of PID 1: run = %+v, err = %v", run, err)
	}
	var out strings.Builder
	if _, err := e.run(t.Context(), tree, "echo METRIC a=1; echo no >&2", 20*time.Second, &out); err != nil || out.String() != "METRIC a=1\n" {
		t.Errorf("stdout = %q, err = %v", out.String(), err)
	}
}

// A daemon in its own session ends with the sandbox.
func TestIsolatedCommandLeavesNoProcess(t *testing.T) {
	e, tree := isolatedEvaluator(t)
	run, err := e.run(t.Context(), tree, `setsid sh -c 'touch started; sleep 1; touch late' >/dev/null 2>&1 & while ! test -e started; do sleep 0.05; done`, 20*time.Second, nil)
	if err != nil || run.exitCode != 0 {
		t.Fatalf("run = %+v, err = %v", run, err)
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(tree, "late")); err == nil {
		t.Fatal("the daemon still ran")
	}
}

// A sandbox that is not complete is no result of the candidate.
func TestIncompleteSandboxIsAnError(t *testing.T) {
	e, tree := isolatedEvaluator(t)
	if run, err := e.run(t.Context(), tree+"-gone", "true", 20*time.Second, nil); err == nil || !strings.Contains(err.Error(), "not complete") {
		t.Fatalf("run = %+v, err = %v", run, err)
	}
}

func TestEvaluateInSandbox(t *testing.T) {
	needsNamespaces(t)
	r := newEvaluationRepo(t)
	r.work = openDir(t)
	plan := r.plan(func(p *evaluation.Plan) {
		p.Stage, p.Metrics = evaluation.StageGate2, []string{"p99_us"}
		p.Cmd = `test ! -e .git && test ! -e dirt && echo dirt > dirt && echo "METRIC p99_us=$(cat speed)"`
		p.Order = []evaluation.Arm{evaluation.ArmBaseline, evaluation.ArmCandidate}
	})
	if err := runEvaluation(t.Context(), plan, r.workspace, r.work, "", true, io.Discard); err != nil {
		t.Fatal(err)
	}
	blobs, err := evaluatorBlobs(r.work)
	if err != nil {
		t.Fatal(err)
	}
	report := decode[evaluation.MetricReport](t, blobs[evaluation.MetricBlob])
	if len(report.Runs) != 2 || report.Runs[0].Metrics["p99_us"] != 100 || report.Runs[1].Metrics["p99_us"] != 80 {
		t.Fatalf("report = %+v", report)
	}
}

func TestUnescapeMount(t *testing.T) {
	if got := unescapeMount(`/a\040b\134c`); got != `/a b\c` {
		t.Fatal(got)
	}
}
