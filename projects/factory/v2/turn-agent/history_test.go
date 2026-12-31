package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
)

func historyInput(t *testing.T, numbers ...int) []byte {
	t.Helper()
	var trials []evaluation.HistoryTrial
	for _, n := range numbers {
		trials = append(trials, evaluation.HistoryTrial{
			Trial: n, Diff: []byte("+fast\n"), Trace: []byte("exit=1\n"),
			Outcome: []byte(fmt.Sprintf(`{"trial":%d}`, n)),
		})
	}
	raw, err := json.Marshal(trials)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestHydrateExplorerHistory(t *testing.T) {
	workspace, work := t.TempDir(), t.TempDir()
	a := &Assignment{Inputs: []string{evaluation.HistoryInput}}
	in := stagedInputs{evaluation.HistoryInput: historyInput(t, 2, 7)}
	if err := HydrateWorkspace(t.Context(), workspace, work, a, in); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(work, "history")
	t.Cleanup(func() {
		if err := removeHistory(root); err != nil {
			t.Error(err)
		}
	})
	for _, dir := range []string{"", "trial-2", "trial-7"} {
		info, err := os.Stat(filepath.Join(root, dir))
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0o555 {
			t.Fatalf("directory %s: %v %v", dir, info, err)
		}
	}
	for name, want := range map[string]string{
		"trial-2/change.diff": "+fast\n", "trial-7/outcome.json": `{"trial":7}`, "trial-7/trace.txt": "exit=1\n",
	} {
		path := filepath.Join(root, name)
		data, err := os.ReadFile(path)
		if err != nil || string(data) != want {
			t.Fatalf("%s: %q %v", name, data, err)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o444 {
			t.Fatalf("%s: %v %v", name, info, err)
		}
	}
	if entries, err := os.ReadDir(workspace); err != nil || len(entries) != 0 {
		t.Fatalf("history reached the checkout: %v %v", entries, err)
	}
}

func TestHistoryRejectsUnsafeOrOversizedInputs(t *testing.T) {
	input := func(diff, trace int, outcome string) []byte {
		trial := evaluation.HistoryTrial{Trial: 1, Outcome: []byte(outcome), Trace: make([]byte, trace), Diff: make([]byte, diff)}
		raw, err := json.Marshal([]evaluation.HistoryTrial{trial})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	const valid = `{"trial":1}`
	var numbers []int
	for n := range evaluation.MaxHistoryTrials + 1 {
		numbers = append(numbers, n+1)
	}
	for name, raw := range map[string][]byte{
		"wire size":     append(historyInput(t, 1), bytes.Repeat([]byte(" "), evaluation.MaxHistoryBytes)...),
		"diff size":     input(evaluation.MaxDiffBytes+1, 1, valid),
		"trace size":    input(1, evaluation.MaxTraceBytes+1, valid),
		"outcome size":  input(1, 1, valid+strings.Repeat(" ", evaluation.MaxOutcomeBytes)),
		"wrong outcome": input(1, 1, `{"trial":2}`),
		"count":         historyInput(t, numbers...),
		"duplicate":     historyInput(t, 1, 1),
		"negative":      historyInput(t, -2),
		"path":          []byte(`[{"trial":1,"path":"../outside"}]`),
		"missing":       nil,
		"existing link": historyInput(t, 1),
	} {
		t.Run(name, func(t *testing.T) {
			work, outside := t.TempDir(), t.TempDir()
			if name == "existing link" {
				if err := os.Symlink(outside, filepath.Join(work, "history")); err != nil {
					t.Fatal(err)
				}
			}
			in := stagedInputs{}
			if raw != nil {
				in[evaluation.HistoryInput] = raw
			}
			if err := HydrateWorkspace(t.Context(), t.TempDir(), work, &Assignment{Inputs: []string{evaluation.HistoryInput}}, in); err == nil {
				t.Fatal("accepted history")
			}
			if entries, err := os.ReadDir(outside); err != nil || len(entries) > 0 {
				t.Fatalf("wrote outside history: %v %v", entries, err)
			}
		})
	}
}

func TestIsolatedExplorerHistory(t *testing.T) {
	needsNamespaces(t)
	workspace, work := t.TempDir(), t.TempDir()
	a := &Assignment{Inputs: []string{evaluation.HistoryInput}}
	if err := HydrateWorkspace(t.Context(), workspace, work, a, stagedInputs{evaluation.HistoryInput: historyInput(t, 1)}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = removeHistory(a.historyDir) })
	a.Command = []string{"/bin/sh", "-ec", `
		test "$(cat "$1/trial-1/change.diff")" = "+fast"
		if chmod u+w "$1/trial-1/change.diff" || touch "$1/new" || rm "$1/trial-1/trace.txt" || mv "$1" "$1.old"; then exit 1; fi
		echo ok > writable
	`, "test", a.historyDir}
	result, err := ExecuteTurnCommand(t.Context(), a, workspace, nil, 20*time.Second, 0, nil)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("explorer: %+v %v", result, err)
	}
	if _, err := os.Stat(filepath.Join(workspace, "writable")); err != nil {
		t.Fatal(err)
	}
}

func TestIsolatedResidentHistory(t *testing.T) {
	needsNamespaces(t)
	rig := newResidentRig(t, nil)
	t.Setenv("HISTORY", filepath.Join(rig.cfg.WorkDir, "history"))
	installFakeClaudeCLI(t, strings.Replace(residentCLI, "cat > \"$RUN_DIR/prompt.$n\"", `
if [ -d "$HISTORY" ]; then ls "$HISTORY"; else echo none; fi > "$RUN_DIR/history.$n"
cat > "$RUN_DIR/prompt.$n"`, 1))
	bundle, _ := createBaseGitBundle(t)
	rig.simulate(4, func(n int) {
		if _, err := os.Stat(os.Getenv("HISTORY")); !os.IsNotExist(err) {
			t.Fatalf("history stayed after wake %d: %v", n, err)
		}
		switch n {
		case 1, 3:
			rig.stage(n/2+2, map[string][]byte{"base.bundle": bundle, "prompt.md": []byte("NEXT"), evaluation.HistoryInput: historyInput(t, n)})
		case 2:
			rig.mesh.send("note", "coder", "message only")
		case 4:
			rig.stage(4, map[string][]byte{"base.bundle": bundle, "prompt.md": []byte("LAST")})
		}
	})
	for i, want := range []string{"none", "trial-1", "trial-1", "trial-3", "none"} {
		if got := strings.TrimSpace(rig.file("history", i+1)); got != want {
			t.Errorf("wake %d history %q, want %q", i+1, got, want)
		}
	}
}
