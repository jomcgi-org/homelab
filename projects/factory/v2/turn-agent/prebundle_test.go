package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Supply the seed tool on the process PATH. The tool log stays outside the
// checkout, so the test can tell a skipped invocation from a successful one.
func installCheck(t *testing.T, name, script string) string {
	t.Helper()
	bin := t.TempDir()
	script = "#!/bin/sh\nset -eu\necho \"$@\" >> \"${0%/*}/calls\"\n" + script
	if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return filepath.Join(bin, "calls")
}

func preBundleTurn(t *testing.T, role, checks, script string) *mockArtifactsServer {
	t.Helper()
	t.Setenv("SESSION_MESH_URL", "")
	t.Setenv("FACTORY_RUN_URL", "")
	base, sha := createBaseGitBundle(t)
	mock, srv := newMockArtifactsServer(Assignment{
		TurnID: "wi-HOME-HOME-2846-test-t1", Role: role, CLI: "command",
		Command: []string{"/bin/sh", "-ec", script}, BaseSHA: sha,
		Inputs: []string{"base.bundle"}, Env: map[string]string{preBundleEnv: checks},
	}, map[string][]byte{"base.bundle": base})
	defer srv.Close()
	cfg := Config{WorkspaceDir: t.TempDir(), WorkDir: t.TempDir()}
	if err := RunTurn(t.Context(), cfg, quickClient(t, srv.URL)); err != nil {
		t.Fatal(err)
	}
	if mock.committed == nil {
		t.Fatal("missing manifest")
	}
	return mock
}

const commitSource = `
printf 'bad\n' > './-a file.go'
ln -s README.md link.go
git add -- '-a file.go' link.go
git commit -qm 'feat: add source' -m 'Refs HOME-2846'
`

func TestPreBundleBeforeCapture(t *testing.T) {
	for _, tc := range []struct {
		name, status, source, calls string
		runs                        []PreBundleRun
	}{
		{"pass", "passed", "good", "-l ./-a file.go\n", []PreBundleRun{
			{"gofumpt", "check", 1, "passed"},
		}},
		{"auto-repair", "repaired", "bad", "-l ./-a file.go\n-w ./-a file.go\n-l ./-a file.go\n", []PreBundleRun{
			{"gofumpt", "check", 1, "failed"},
			{"gofumpt", "repair", 1, "passed"},
			{"gofumpt", "recheck", 1, "passed"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := installCheck(t, "gofumpt", `
[ "$#" = 2 ] && [ "$2" = "./-a file.go" ] || exit 2
case "$1" in
  -l) if grep -q bad "$2"; then echo "$2"; fi ;;
  -w) printf 'good\n' > "$2" ;;
  *) exit 2 ;;
esac
`)
			mock := preBundleTurn(t, "coder", "gofumpt,ruff-check", strings.Replace(commitSource, "bad", tc.source, 1)+`
echo staged >> README.md
git add README.md
echo untracked > untracked.go
`)
			m := mock.committed
			if m.ExitCode != 0 || m.PreBundle == nil || m.PreBundle.Status != tc.status || !slices.Equal(m.PreBundle.Runs, tc.runs) {
				t.Fatalf("exit %d, report %+v, result %s", m.ExitCode, m.PreBundle, mock.blobs["result.json"])
			}
			if calls, err := os.ReadFile(log); err != nil || string(calls) != tc.calls {
				t.Fatalf("calls = %q, %v", calls, err)
			}

			// Read the uploaded bundle independently. A fix left only in the
			// worktree would disappear on the way to author-apply.
			ws := t.TempDir()
			a := &Assignment{BaseSHA: m.BaseSHA, Inputs: []string{"base.bundle", "patch.bundle"}}
			inputs := stagedInputs{"base.bundle": mock.inputs["base.bundle"], "patch.bundle": mock.blobs["patch.bundle"]}
			if err := HydrateWorkspace(t.Context(), ws, t.TempDir(), a, inputs); err != nil {
				t.Fatal(err)
			}
			for path, want := range map[string]string{"-a file.go": "good\n", "README.md": "hello v2\n"} {
				if got, err := os.ReadFile(filepath.Join(ws, path)); err != nil || string(got) != want {
					t.Errorf("%s = %q, %v, want %q", path, got, err, want)
				}
			}
			if wip := string(mock.blobs["wip.patch"]); !strings.Contains(wip, "+staged") || strings.Contains(wip, "file.go") {
				t.Errorf("wip.patch = %s", wip)
			}
			head, err := runGit(t.Context(), ws, "log", "-1", "--format=%H %T %B")
			if err != nil || !strings.HasPrefix(head, m.HeadSHA+" "+m.TreeSHA+" ") || !strings.Contains(head, "Refs HOME-2846") {
				t.Errorf("bundle head = %q, %v, manifest = %+v", head, err, m)
			}
		})
	}
}

func TestPreBundleStopsAfterOneRepair(t *testing.T) {
	log := installCheck(t, "ruff", `
case "$*" in
  "check --no-cache --no-fix ./bad.py") echo "unresolved finding"; exit 1 ;;
  "check --no-cache --fix --no-unsafe-fixes ./bad.py") echo partial > "$5"; exit 1 ;;
  *) exit 2 ;;
esac
`)
	mock := preBundleTurn(t, "coder", "ruff-check", `
echo bad > bad.py
git add bad.py
git commit -qm 'feat: add python'
`)
	m := mock.committed
	if m.ExitCode == 0 || m.PreBundle == nil || m.PreBundle.Status != "failed" || len(m.PreBundle.Runs) != 3 {
		t.Fatalf("exit %d, report %+v", m.ExitCode, m.PreBundle)
	}
	calls, err := os.ReadFile(log)
	if err != nil || strings.Count(string(calls), "--fix ") != 1 || strings.Count(string(calls), "--no-fix ") != 2 {
		t.Fatalf("calls = %q, %v", calls, err)
	}
	var result TurnResult
	if err := json.Unmarshal(mock.blobs["result.json"], &result); err != nil {
		t.Fatal(err)
	}
	if result.Status != "failed" || result.ExitCode != m.ExitCode || !strings.Contains(result.Error, "unresolved finding") {
		t.Fatalf("result = %+v", result)
	}
	if !strings.Contains(string(mock.blobs["wip.patch"]), "+partial") {
		t.Error("a failed repair must stay out of the committed patch")
	}
}

// Ruff reports E701 after --fix, but the formatter can split the statement.
func TestPreBundleFormatterClearsRemainingLint(t *testing.T) {
	installCheck(t, "ruff", `
case "$*" in
  "check --no-cache --no-fix ./source.py"|"format --no-cache --check ./source.py")
    ! grep -q 'if x: return y' "$4" ;;
  "check --no-cache --fix --no-unsafe-fixes ./source.py") echo E701; exit 1 ;;
  "format --no-cache ./source.py") printf 'def f(x, y):\n    if x:\n        return y\n' > "$3" ;;
  *) exit 2 ;;
esac
`)
	mock := preBundleTurn(t, "coder", "ruff-check,ruff-format", `
printf 'def f(x, y):\n    if x: return y\n' > source.py
git add source.py
git commit -qm 'feat: add source'
`)
	want := []PreBundleRun{
		{"ruff-check", "check", 1, "failed"},
		{"ruff-format", "check", 1, "failed"},
		{"ruff-check", "repair", 1, "failed"},
		{"ruff-format", "repair", 1, "passed"},
		{"ruff-check", "recheck", 1, "passed"},
		{"ruff-format", "recheck", 1, "passed"},
	}
	m := mock.committed
	if m.ExitCode != 0 || m.PreBundle == nil || m.PreBundle.Status != "repaired" || !slices.Equal(m.PreBundle.Runs, want) {
		t.Fatalf("exit %d, report %+v, result %s", m.ExitCode, m.PreBundle, mock.blobs["result.json"])
	}
	if len(mock.blobs["patch.bundle"]) == 0 || len(mock.blobs["wip.patch"]) != 0 {
		t.Fatal("expected a committed repair with no worktree edits")
	}
}

func TestPreBundleStopsOnToolErrors(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		runs         int
	}{
		{"cannot start", "", 1},
		{"ruff error", `if [ "$3" = "--no-fix" ]; then exit 1; fi; exit 2`, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := installCheck(t, "ruff", tc.script)
			if tc.script == "" {
				// The executable exists but the kernel cannot start it.
				tool := filepath.Join(filepath.Dir(log), "ruff")
				if err := os.WriteFile(tool, []byte("#!/missing-interpreter\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			mock := preBundleTurn(t, "coder", "ruff-check", `
echo bad > bad.py
git add bad.py
git commit -qm 'feat: add python'
`)
			m := mock.committed
			if m.ExitCode == 0 || m.PreBundle == nil || m.PreBundle.Status != "failed" || len(m.PreBundle.Runs) != tc.runs {
				t.Fatalf("exit %d, report %+v", m.ExitCode, m.PreBundle)
			}
		})
	}
}

// Removing the only import leaves a leading blank line, even if the file
// passed the first format check. A single repair pass must fix both issues.
func TestPreBundleRepairsLintBeforeFormat(t *testing.T) {
	for _, tc := range []struct {
		checks, source, formatStatus string
	}{
		{"ruff-check,ruff-format", "value = 42", "passed"},
		{"ruff-format,ruff-check", "value=42", "failed"},
	} {
		t.Run(tc.checks, func(t *testing.T) {
			installCheck(t, "ruff", `
case "$*" in
  "check --no-cache --no-fix ./source.py") ! grep -qx 'import os' "$4" ;;
  "format --no-cache --check ./source.py") test -n "$(head -n 1 "$4")" && grep -qx 'value = 42' "$4" ;;
  "check --no-cache --fix --no-unsafe-fixes ./source.py") sed -i '/^import os$/d' "$5" ;;
  "format --no-cache ./source.py") sed -i '1{ /^$/d; }; s/^value=42$/value = 42/' "$3" ;;
  *) exit 2 ;;
esac
`)
			mock := preBundleTurn(t, "coder", tc.checks, `
printf 'import os\n\n`+tc.source+`\n' > source.py
git add source.py
git commit -qm 'feat: add source'
`)
			first, second, _ := strings.Cut(tc.checks, ",")
			initial := map[string]string{"ruff-check": "failed", "ruff-format": tc.formatStatus}
			want := []PreBundleRun{
				{first, "check", 1, initial[first]},
				{second, "check", 1, initial[second]},
				{"ruff-check", "repair", 1, "passed"},
				{"ruff-format", "repair", 1, "passed"},
				{first, "recheck", 1, "passed"},
				{second, "recheck", 1, "passed"},
			}
			m := mock.committed
			if m.ExitCode != 0 || m.PreBundle == nil || m.PreBundle.Status != "repaired" || !slices.Equal(m.PreBundle.Runs, want) {
				t.Fatalf("exit %d, report %+v, result %s", m.ExitCode, m.PreBundle, mock.blobs["result.json"])
			}
			if len(mock.blobs["patch.bundle"]) == 0 || len(mock.blobs["wip.patch"]) != 0 {
				t.Fatal("expected a committed repair with no worktree edits")
			}
		})
	}
}

func TestPreBundleSkips(t *testing.T) {
	t.Setenv(preBundleEnv, "gofumpt") // A process setting cannot opt in a turn.
	for _, tc := range []struct {
		role, config string
	}{
		{"reviewer", "gofumpt"},
		{"intsec", "gofumpt"},
		{"coder", ""},
	} {
		t.Run(tc.role, func(t *testing.T) {
			log := installCheck(t, "gofumpt", "exit 1")
			mock := preBundleTurn(t, tc.role, tc.config, commitSource)
			if m := mock.committed; m.ExitCode != 0 || m.PreBundle != nil {
				t.Fatalf("manifest = %+v", m)
			}
			if _, err := os.Stat(log); !os.IsNotExist(err) {
				t.Errorf("check ran for %s, stat = %v", tc.role, err)
			}
		})
	}
}

func TestPreBundleBudgetExhausted(t *testing.T) {
	log := installCheck(t, "gofumpt", `
case "$1" in
  -l) echo "$2" ;;
  -w) sleep 30 ;;
esac
`)
	base, sha := createBaseGitBundle(t)
	a := &Assignment{Role: "coder", CLI: "command", BaseSHA: sha, Inputs: []string{"base.bundle"}, Env: map[string]string{preBundleEnv: "gofumpt"}}
	cfg := Config{WorkspaceDir: t.TempDir(), WorkDir: t.TempDir()}
	if err := HydrateWorkspace(t.Context(), cfg.WorkspaceDir, cfg.WorkDir, a, stagedInputs{"base.bundle": base}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.WorkspaceDir, "bad.go"), []byte("bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "bad.go"}, {"commit", "-qm", "feat: add source"}} {
		if _, err := runGit(t.Context(), cfg.WorkspaceDir, args...); err != nil {
			t.Fatal(err)
		}
	}
	turn, err := captureTurn(t.Context(), cfg, a, "", &ExecResult{}, time.Now().Add(-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	m := turn.manifest
	if m.ExitCode == 0 || !m.TimedOut || m.PreBundle == nil || m.PreBundle.Status != "budget_exhausted" || len(m.PreBundle.Runs) != 0 {
		t.Fatalf("manifest = %+v, report = %+v", m, m.PreBundle)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Errorf("check ran with no budget, stat = %v", err)
	}

	// A failed check must not reset the clock for its repair.
	start := time.Now()
	turn, err = captureTurn(t.Context(), cfg, a, "", &ExecResult{}, start.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	m = turn.manifest
	want := []PreBundleRun{{"gofumpt", "check", 1, "failed"}, {"gofumpt", "repair", 1, "failed"}}
	if !m.TimedOut || m.ExitCode == 0 || m.PreBundle == nil || m.PreBundle.Status != "budget_exhausted" || !slices.Equal(m.PreBundle.Runs, want) {
		t.Fatalf("manifest = %+v, report = %+v", m, m.PreBundle)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second || len(turn.blobs["patch.bundle"]) == 0 {
		t.Errorf("capture after timeout took %v, bundle size = %d", elapsed, len(turn.blobs["patch.bundle"]))
	}
}

func TestPreBundleSkipsFailedCLIAndUnmatchedFiles(t *testing.T) {
	log := installCheck(t, "gofumpt", "exit 1")
	for _, tc := range []struct {
		script string
		exit   int
	}{
		{commitSource + "exit 7", 7},
		{"echo note >> README.md; git commit -qam 'docs: add note'", 0},
	} {
		mock := preBundleTurn(t, "coder", "gofumpt", tc.script)
		if m := mock.committed; m.ExitCode != tc.exit || m.PreBundle == nil || m.PreBundle.Status != "skipped" || len(m.PreBundle.Runs) != 0 {
			t.Fatalf("manifest = %+v", m)
		}
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Errorf("unexpected check, stat = %v", err)
	}
}

func TestPreBundleRejectsDirtyInputAndUnknownCommands(t *testing.T) {
	for _, tc := range []struct {
		name, config, script, reason string
	}{
		{"unstaged", "gofumpt", commitSource + "echo wip >> './-a file.go'", "uncommitted changes"},
		{"staged", "gofumpt", commitSource + "echo wip >> './-a file.go'; git add -- '-a file.go'", "uncommitted changes"},
		{"unknown", "gofumpt,./lint.sh", commitSource, "unknown offline check"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := installCheck(t, "gofumpt", "exit 1")
			mock := preBundleTurn(t, "coder", tc.config, tc.script)
			if m := mock.committed; m.ExitCode == 0 || m.PreBundle == nil || m.PreBundle.Status != "failed" || !strings.Contains(string(mock.blobs["result.json"]), tc.reason) {
				t.Fatalf("manifest = %+v, result = %s", m, mock.blobs["result.json"])
			}
			if _, err := os.Stat(log); !os.IsNotExist(err) {
				t.Errorf("check ran, stat = %v", err)
			}
		})
	}
}
