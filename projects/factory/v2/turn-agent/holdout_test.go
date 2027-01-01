// invariant: HOME-2829-2

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
)

func privateDir(t *testing.T) {
	t.Helper()
	old := replayHoldoutDir
	replayHoldoutDir = t.TempDir()
	t.Cleanup(func() { replayHoldoutDir = old })
}

func holdoutTar(t *testing.T, extra ...tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	const first = `{"pr":1,"title":"secret-fixture"}`
	const second = `{"pr":2,"title":"second"}`
	manifest := fmt.Sprintf(`{"schema":"reviewer_replay_fixture_v1","cases":[
		{"pr":1,"file":"1.json","sha256":"%x"},{"pr":2,"file":"2.json","sha256":"%x"}]}`,
		sha256.Sum256([]byte(first)), sha256.Sum256([]byte(second)))
	for name, data := range map[string]string{
		"package.json":           `{"schema":"reviewer_replay_holdout_v1","max_control_false_blocks":0}`,
		"cases.json":             `[{"answer":"secret-case"}]`,
		"rubrics.json":           `{"concept_groups":"secret-rubric"}`,
		"fixtures/manifest.json": manifest,
		"fixtures/1.json":        first,
		"fixtures/2.json":        second,
		"replay-cases.bundle":    "secret-bundle",
	} {
		if err := w.WriteHeader(&tar.Header{Name: name, Size: int64(len(data)), Mode: 0o777}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, data); err != nil {
			t.Fatal(err)
		}
	}
	for _, h := range extra {
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(make([]byte, h.Size)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestHoldoutInputRequiresReplayEvaluator(t *testing.T) {
	privateDir(t)
	for _, tc := range []struct{ role, zone string }{
		{"coder", "true"}, {"reviewer", "true"}, {evaluation.Role, "false"}, {evaluation.Role, ""},
	} {
		t.Setenv(replayEvaluatorEnv, tc.zone)
		a := &Assignment{Role: tc.role, Inputs: []string{evaluation.HoldoutInput}}
		if err := HydrateWorkspace(t.Context(), t.TempDir(), t.TempDir(), a, stagedInputs{evaluation.HoldoutInput: holdoutTar(t)}); err == nil {
			t.Errorf("accepted holdout for %s, zone %q", tc.role, tc.zone)
		}
	}
	if len(entryNames(t, replayHoldoutDir)) != 0 {
		t.Fatal("fetched a private input for another turn")
	}
}

func TestHoldoutArchive(t *testing.T) {
	raw := holdoutTar(t)
	if err := extractHoldout(raw, t.TempDir(), 2); err != nil {
		t.Fatal(err)
	}
	if err := extractHoldout(raw, t.TempDir(), 1); err == nil {
		t.Fatal("accepted too many fixtures")
	}
	for _, h := range []tar.Header{
		{Name: "../escape", Size: 1}, {Name: "/absolute", Size: 1},
		{Name: "fixtures/../3.json", Size: 1}, {Name: "fixtures/labels.json", Size: 1},
		{Name: "cases.json", Size: 1}, {Name: "extra", Size: 1},
		{Name: "fixtures/3.json", Typeflag: tar.TypeSymlink, Linkname: "../cases.json"},
		{Name: "fixtures/3.json", Typeflag: tar.TypeLink, Linkname: "rubrics.json"},
		{Name: "fixtures/3.json", Typeflag: tar.TypeFifo},
	} {
		if err := extractHoldout(holdoutTar(t, h), t.TempDir(), 3); err == nil {
			t.Errorf("accepted %+v", h)
		}
	}
	if err := checkFixtureFields("fixtures/1.json", []byte(`{"pr":1,"answer":"secret-case"}`)); err == nil {
		t.Fatal("accepted a label in a fixture")
	}
	if err := extractHoldout(bytes.ReplaceAll(raw, []byte("secret-fixture"), []byte("edited-fixture")), t.TempDir(), 2); err == nil {
		t.Fatal("accepted a fixture with a different digest")
	}
	outside, tree := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(tree, ".replay-holdout")); err != nil {
		t.Fatal(err)
	}
	e := evaluator{holdout: t.TempDir()}
	if err := extractHoldout(raw, e.holdout, 2); err != nil {
		t.Fatal(err)
	}
	if err := e.copyHoldoutFixtures(tree); err == nil || len(entryNames(t, outside)) > 0 {
		t.Fatal("followed a link in the candidate tree")
	}
}

const privateStageScript = `
	test -f .replay-holdout/manifest.json
	test -f .replay-holdout/2.json
	cat .replay-holdout/1.json
	cat .replay-holdout/1.json >&2
	mkdir .replay-stage
	cp .replay-holdout/1.json .replay-stage/prompts.json
`

const privateStage = "sh -ec '" + privateStageScript + "' stage-holdout"

const privateRunner = `
case "$*" in
  *"--bundle "*) grep -q "prompts at 80" "$4"; echo visible; exit 0 ;;
esac
test "$7 $8 ${9} ${10} ${11}" = "--split holdout --max-prs 2 --holdout-dir"
grep -q secret-fixture "$4"
cat "$4" "${12}/cases.json" "${12}/rubrics.json"
cat "${12}/replay-cases.bundle" >&2
`

func holdoutPlan(r evaluationRepo, raw []byte, cmd string) string {
	return r.plan(func(p *evaluation.Plan) {
		p.BrokerReplay, p.ReplayModel = true, replayModel
		p.HoldoutSHA256, p.HoldoutMaxPRs = fmt.Sprintf("%x", sha256.Sum256(raw)), 2
		p.Checks = []evaluation.Check{{Name: "visible", Cmd: stageLive}, {Name: "private", Cmd: cmd}}
	})
}

func TestHoldoutNoDecision(t *testing.T) {
	for _, name := range []string{"missing", "changed", "incomplete", "old gate", "stage fails", "no prompts"} {
		t.Run(name, func(t *testing.T) {
			privateDir(t)
			// Only the incomplete replay should reach the private runner.
			// A successful runner must never rescue a failed stage.
			runner := privateRunner + "exit 0"
			if name == "incomplete" {
				runner = privateRunner + "exit 1"
			}
			r := replayRepo(t, runner)
			raw := holdoutTar(t)
			cmd := privateStage
			switch name {
			case "old gate":
				// A seed that predates the gate mode prints usage and exits 64.
				cmd = "sh -c 'echo usage >&2; exit 64' stage-holdout"
			case "stage fails":
				// Even a complete prompts file cannot turn this into a decision.
				cmd = "sh -ec '" + privateStageScript + "exit 3' stage-holdout"
			case "no prompts":
				cmd = "true stage-holdout"
			}
			plan := holdoutPlan(r, raw, cmd)
			if name == "changed" {
				raw = append(raw, 0)
			}
			if name != "missing" {
				if err := os.WriteFile(filepath.Join(replayHoldoutDir, evaluation.HoldoutInput), raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var log bytes.Buffer
			err := runEvaluation(t.Context(), plan, r.workspace, r.work, "", false, &log)
			blobs, readErr := evaluatorBlobs(r.work)
			if err == nil || readErr != nil || len(blobs) != 0 || strings.Contains(fmt.Sprint(err, log.String()), "secret-") {
				t.Fatalf("err = %v, blobs = %q, log = %s", err, blobs, &log)
			}
			wantLog := "gate 1: visible\nvisible\ngate 1: private replay\n"
			if name == "missing" || name == "changed" {
				wantLog = ""
			}
			if log.String() != wantLog {
				t.Fatalf("log = %q, want %q", log.String(), wantLog)
			}
		})
	}
}

// Exercise the complete turn and upload path with a test runner. Only this
// test binary can run an evaluation with isolation disabled.
func TestHoldoutTurn(t *testing.T) {
	if dir := os.Getenv("TEST_HOLDOUT_DIR"); dir != "" {
		replayHoldoutDir = dir
		if err := runEvaluation(t.Context(), os.Getenv("TEST_PLAN"), os.Getenv("TEST_TREE"), os.Getenv("TEST_WORK"), "", false, os.Stdout); err != nil {
			t.Fatal(err)
		}
		return
	}
	privateDir(t)
	r := replayRepo(t, privateRunner+"exit 3")
	raw := holdoutTar(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SESSION_MESH_URL", "")
	mock, srv := newMockArtifactsServer(Assignment{
		TurnID: "gate1", Role: evaluation.Role, CLI: "command", BaseSHA: r.candidate, Interactive: true,
		Inputs: []string{evaluation.HoldoutInput}, Command: []string{self, "-test.run=^TestHoldoutTurn$"},
		Env: map[string]string{
			"TEST_HOLDOUT_DIR": replayHoldoutDir, "TEST_TREE": r.workspace, "TEST_WORK": r.work,
			"TEST_PLAN": holdoutPlan(r, raw, privateStage),
		},
	}, map[string][]byte{evaluation.HoldoutInput: raw})
	defer srv.Close()
	client, err := NewArtifactsClient(srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{WorkspaceDir: r.workspace, WorkDir: r.work}
	if err := RunTurn(t.Context(), cfg, client); err != nil {
		t.Fatal(err)
	}
	mock.mu.Lock()
	defer mock.mu.Unlock()
	if mock.committed == nil || mock.committed.ExitCode != 0 || strings.Contains(fmt.Sprint(mock.events, mock.committed), "secret-") {
		t.Fatalf("manifest = %+v", mock.committed)
	}
	report := decode[evaluation.Gate1Report](t, mock.blobs[evaluation.Gate1Blob])
	if report.Status != evaluation.StatusPartial || len(report.Checks) != 2 || report.Checks[0].Status != evaluation.CheckPassed ||
		report.Checks[1].Status != evaluation.CheckFailed || report.Checks[1].ExitCode != 3 {
		t.Fatalf("report = %+v", report)
	}
	if len(mock.blobs["transcript.jsonl.gz"]) == 0 || r.git(t, "status", "--porcelain") != "" {
		t.Fatal("missing transcript or changed workspace")
	}
	for name, content := range mock.blobs {
		if strings.HasSuffix(name, ".gz") {
			reader, err := gzip.NewReader(bytes.NewReader(content))
			if err != nil {
				t.Fatal(err)
			}
			content, err = io.ReadAll(reader)
			reader.Close()
			if err != nil {
				t.Fatal(err)
			}
		}
		if name == "transcript.jsonl.gz" && !bytes.Contains(content, []byte("visible\ngate 1: private replay\n")) {
			t.Fatalf("wrong log: %s", content)
		}
		if bytes.Contains(content, []byte("secret-")) {
			t.Errorf("private text in %s", name)
		}
	}
}

func TestReplaySandboxHoldoutStage(t *testing.T) {
	e, tree := isolatedEvaluator(t)
	e.log = io.Discard
	e.holdout = t.TempDir()
	if err := extractHoldout(holdoutTar(t), e.holdout, 2); err != nil {
		t.Fatal(err)
	}
	if err := e.copyHoldoutFixtures(tree); err != nil {
		t.Fatal(err)
	}
	cmd := `set -e
test "$(ls .replay-holdout | wc -l)" -eq 3
grep -q secret-fixture .replay-holdout/1.json
for path in /var /workspace /work cases.json rubrics.json replay-cases.bundle holdout.tar ` + e.holdout + `; do
    test ! -e "$path" || exit 1
done
` + privateStage
	run, err := e.run(t.Context(), tree, cmd, 10*time.Second, nil)
	if err != nil || run.exitCode != 0 {
		t.Fatalf("run = %+v, err = %v", run, err)
	}
}
