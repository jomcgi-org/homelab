package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
)

func historyInput(n int) []byte {
	return fmt.Appendf(nil, `[{"trial":%d,"diff":"+trial %d","outcome":{"trial":%d},"trace":{"checks":[]}}]`, n, n, n)
}

func TestHydrateTrialHistory(t *testing.T) {
	work, ws := t.TempDir(), t.TempDir()
	a := &Assignment{Role: "coder", Inputs: []string{evaluation.HistoryInput}}
	if err := HydrateWorkspace(t.Context(), ws, work, a, stagedInputs{evaluation.HistoryInput: historyInput(7)}); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(work, "history")
	t.Cleanup(func() {
		if err := removeHistory(root); err != nil {
			t.Error(err)
		}
	})
	if a.historyDir != root || len(entryNames(t, ws)) != 0 {
		t.Fatalf("history = %q, workspace = %v", a.historyDir, entryNames(t, ws))
	}
	for path, want := range map[string]string{
		"": "", "trial-7": "", "trial-7/patch.diff": "+trial 7",
		"trial-7/outcome.json": `{"trial":7}`, "trial-7/trace.json": `{"checks":[]}`,
	} {
		full := filepath.Join(root, path)
		st, err := os.Lstat(full)
		if err != nil {
			t.Fatal(err)
		}
		if want == "" {
			if !st.IsDir() || st.Mode().Perm() != 0o555 {
				t.Errorf("mode of %s = %s", path, st.Mode())
			}
		} else if data, err := os.ReadFile(full); err != nil || string(data) != want || st.Mode() != 0o444 {
			t.Errorf("%s = %q, %s, %v", path, data, st.Mode(), err)
		}
	}
}

func TestBadTrialHistoryDoesNotWriteFiles(t *testing.T) {
	item := strings.Trim(string(historyInput(1)), "[]")
	for name, input := range map[string]string{
		"missing": "", "null": "null", "duplicate": "[" + item + "," + item + "]",
		"path":     `[{"trial":1,"path":"../../workspace/escape"}]`,
		"negative": string(historyInput(-1)), "missing trace": `[{"trial":1,"diff":"a","outcome":{}}]`,
		"large input": string(historyInput(1)) + strings.Repeat(" ", evaluation.MaxHistoryBytes),
		"large diff":  strings.ReplaceAll(string(historyInput(1)), "+trial 1", strings.Repeat("a", evaluation.MaxDiffBytes+1)),
	} {
		t.Run(name, func(t *testing.T) {
			work := t.TempDir()
			fetcher := stagedInputs{}
			if input != "" {
				fetcher[evaluation.HistoryInput] = []byte(input)
			}
			a := &Assignment{Role: "coder", Inputs: []string{evaluation.HistoryInput}}
			if err := HydrateWorkspace(t.Context(), t.TempDir(), work, a, fetcher); err == nil || len(entryNames(t, work)) != 0 {
				t.Fatalf("hydrated %s: %v", name, err)
			}
		})
	}

	work, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(work, "history")); err != nil {
		t.Fatal(err)
	}
	a := &Assignment{Role: "coder", Inputs: []string{evaluation.HistoryInput}}
	if err := HydrateWorkspace(t.Context(), t.TempDir(), work, a, stagedInputs{evaluation.HistoryInput: historyInput(1)}); err == nil || len(entryNames(t, outside)) > 0 {
		t.Fatalf("accepted a symlink: %v", err)
	}
}

// The CLI has the UID of turn-agent. A read-only mount must prevent even chmod.
// A second request replaces all files. A message wake reuses that request.
func TestIsolatedResidentTrialHistory(t *testing.T) {
	needsNamespaces(t)
	rig := newResidentRig(t, nil)
	t.Setenv("HISTORY", filepath.Join(rig.cfg.WorkDir, "history"))
	installFakeClaudeCLI(t, strings.Replace(residentCLI, `cp README.md`, `
set -- "$HISTORY"/trial-*
[ "$#" -eq 1 ]
if chmod u+w "$1/patch.diff" || touch "$1/x" || rm "$1/trace.json" || mv "$HISTORY" "$HISTORY.old"; then exit 9; fi
grep -q '^CapEff:[[:space:]]*0*$' /proc/self/status
cat "$1/patch.diff" > "$RUN_DIR/history.$n"
cp README.md`, 1))
	rig.base.Inputs = append(rig.base.Inputs, evaluation.HistoryInput)
	rig.store.inputs[evaluation.HistoryInput] = historyInput(1)
	bundle, _ := createGitBundle(t, "second base\n")
	rig.simulate(3, func(n int) {
		if _, err := os.Stat(os.Getenv("HISTORY")); !os.IsNotExist(err) {
			t.Errorf("history remains at park %d: %v", n, err)
		}
		switch n {
		case 1:
			rig.stage(2, map[string][]byte{"base.bundle": bundle, evaluation.HistoryInput: historyInput(2), "prompt.md": []byte("NEXT")})
		case 2:
			rig.mesh.send("one", "coder", "message")
		}
	})
	for i, want := range []string{"+trial 1", "+trial 2", "+trial 2"} {
		if m := rig.manifest(i + 1); m.ExitCode != 0 {
			t.Fatalf("wake %d exited %d: %+v", i+1, m.ExitCode, m)
		}
		if got := rig.file("history", i+1); got != want {
			t.Errorf("wake %d history = %q, want %q", i+1, got, want)
		}
	}
}
