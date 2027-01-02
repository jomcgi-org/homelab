package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const fixtureContract = `schema: experiment_contract_v1
editable_paths: ["area/**/logic.*", "area/*.go"]
immutable_paths: [area/fixed.go, area/tests]
correctness_gate:
  timeout_s: 10
  checks:
    - {name: prepare, cmd: /opt/fixture/gate prepare}
    - {name: unit, cmd: /opt/fixture/gate unit}
benchmark_gate:
  cmd: exit 70
`

func put(t *testing.T, root, name, body string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

type fixture struct {
	root, oracle, mutator string
}

func newFixture(t *testing.T, unit string) fixture {
	t.Helper()
	f := fixture{t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "mutator")}
	put(t, f.root, "experiment.yaml", fixtureContract)
	for _, path := range []string{"area/logic.go", "area/deep/logic.rs", "area/fixed.go", "area/tests/logic.rs", "outside.go", "area/deep/other.go"} {
		put(t, f.root, path, "x < y\n")
	}
	// The language tests exercise tree-sitter. Here, inject a single known
	// byte edit to test the runner and its exit codes independently.
	put(t, filepath.Dir(f.mutator), "mutator", `#!/bin/sh
test "$(cat)" = 'x < y' || exit 1
echo '[{"start":2,"end":3,"kind":"comparison","replacement":"<="}]'
`)
	put(t, f.oracle, "opt/fixture/gate", `#!/bin/sh
set -eu
if [ "$1" = prepare ]; then
    test ! -e prepared || exit 70
    for path in area/fixed.go area/tests/logic.rs outside.go area/deep/other.go; do
        test "$(cat "$path")" = "x < y" || exit 70
    done
    echo private >outside.go
    touch prepared
    exit 0
fi
test ! -e prepared && test "$(cat outside.go)" = 'x < y' || exit 70
go=$(cat area/logic.go)
rs=$(cat area/deep/logic.rs)
[ "$go" = 'x < y' ] || [ "$rs" = 'x < y' ] || exit 70
`+unit+"\n")
	return f
}

func (f fixture) invoke(t *testing.T, want int, opts ...string) string {
	t.Helper()
	var out bytes.Buffer
	args := []string{"--root", f.root, "--oracle-root", f.oracle, "--mutator", f.mutator}
	args = append(args, opts...)
	code, err := run(append(args, "experiment.yaml"), &out)
	if code != want || (err != nil) != (want == 2) {
		t.Fatalf("exit %d, want %d: %v\n%s", code, want, err, out.String())
	}
	if err != nil {
		return err.Error()
	}
	return out.String()
}

func parse(t *testing.T, s string) report {
	t.Helper()
	var r report
	if err := json.Unmarshal([]byte(s), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestIsolationAndStableReports(t *testing.T) {
	f := newFixture(t, `[ "$rs" = 'x < y' ]`)
	first := f.invoke(t, 1, "--format=json")
	if again := f.invoke(t, 1, "--format=json"); first != again {
		t.Fatalf("JSON changed:\n%s\n%s", first, again)
	}
	r := parse(t, first)
	if len(r.Files) != 2 || r.Files[0].Path != "area/deep/logic.rs" || r.Files[1].Path != "area/logic.go" ||
		r.Files[0].Counts[killed] != 1 || r.Files[0].Mutants[0].Check != "unit" || r.Files[1].Counts[surviving] != 1 {
		t.Fatal(first)
	}
	text := f.invoke(t, 1)
	if !strings.Contains(text, `surviving area/logic.go:1:3:comparison:`) || !strings.Contains(text, `"<" -> "<="`) ||
		!strings.Contains(text, "area/deep/logic.rs killed=1 surviving=0 accepted=0 not_compiled=0 not_run=0") {
		t.Fatal(text)
	}
	for _, path := range []string{"area/logic.go", "area/deep/logic.rs", "outside.go"} {
		if data, err := os.ReadFile(filepath.Join(f.root, path)); err != nil || string(data) != "x < y\n" {
			t.Fatalf("source %s changed: %q, %v", path, data, err)
		}
	}
	if _, err := os.Stat(filepath.Join(f.root, "prepared")); !os.IsNotExist(err) {
		t.Fatal("gate wrote to source tree")
	}
}

func TestAcceptedAndStale(t *testing.T) {
	f := newFixture(t, `[ "$rs" = 'x < y' ]`)
	r := parse(t, f.invoke(t, 1, "--format=json"))
	id := r.Files[1].Mutants[0].ID
	entry := fmt.Sprintf("- id: %q\n  reason: equal values are outside the domain\n", id)
	put(t, f.root, "accepted.yaml", entry)
	opts := []string{"--accepted=accepted.yaml", "--format=json"}
	r = parse(t, f.invoke(t, 0, opts...))
	m := r.Files[1].Mutants[0]
	if m.Status != accepted || m.Reason == "" || r.Files[1].Counts[accepted] != 1 || len(r.Unmatched) > 0 {
		t.Fatalf("%+v", r)
	}

	// An unrun entry and an entry that the stronger oracle now kills both fail.
	r = parse(t, f.invoke(t, 1, append(opts, "--max-mutants=1")...))
	if len(r.Unmatched) != 1 || r.Unmatched[0].ID != id {
		t.Fatalf("%+v", r)
	}
	put(t, f.oracle, "opt/fixture/gate", `#!/bin/sh
[ "$(cat area/logic.go)" = 'x < y' ] && [ "$(cat area/deep/logic.rs)" = 'x < y' ]
`)
	r = parse(t, f.invoke(t, 1, opts...))
	if len(r.Unmatched) != 1 || r.Files[1].Counts[killed] != 1 {
		t.Fatalf("%+v", r)
	}
	for _, bad := range []string{entry + entry, fmt.Sprintf("- id: %q\n  reason: '   '\n", id), entry + "---\n[]\n"} {
		put(t, f.root, "accepted.yaml", bad)
		f.invoke(t, 2, opts...)
	}
}

func TestShardsPartitionEditsAndExceptions(t *testing.T) {
	f := newFixture(t, `[ "$rs" = 'x < y' ]`)
	put(t, filepath.Dir(f.mutator), "mutator", `#!/bin/sh
echo '[{"start":2,"end":3,"kind":"comparison","replacement":"<="},
       {"start":2,"end":3,"kind":"comparison","replacement":">"}]'
`)
	full := parse(t, f.invoke(t, 1, "--format=json"))
	id := full.Files[1].Mutants[0].ID
	entry := fmt.Sprintf("- id: %q\n  reason: equal inputs are outside the domain\n", id)
	put(t, f.root, "accepted.yaml", entry)
	opts := []string{"--format=json", "--accepted=accepted.yaml"}
	full = parse(t, f.invoke(t, 1, opts...))
	for i, want := range []int{1, 0, 0} {
		args := append(opts, "--shard-count=3", fmt.Sprintf("--shard-index=%d", i))
		part := parse(t, f.invoke(t, want, args...))
		if len(part.Unmatched) != 0 {
			t.Fatal(part.Unmatched)
		}
		for j, file := range part.Files {
			var expected []mutant
			for k, m := range full.Files[j].Mutants {
				if (2*j+k)%3 == i {
					expected = append(expected, m)
				}
			}
			if !slices.Equal(file.Mutants, expected) {
				t.Fatalf("shard %d: got %+v, want %+v", i, file.Mutants, expected)
			}
		}
	}

	for _, tc := range []struct {
		stale string
		shard int
		limit int
	}{
		{id, 2, 2}, // The global limit excludes the third edit.
		{"no-such-edit", 1, -1},
		{full.Files[0].Mutants[0].ID, 0, -1}, // Killed on its own shard.
	} {
		put(t, f.root, "accepted.yaml", strings.Replace(entry, id, tc.stale, 1))
		args := append(opts, "--shard-count=3", fmt.Sprintf("--shard-index=%d", tc.shard),
			fmt.Sprintf("--max-mutants=%d", tc.limit))
		r := parse(t, f.invoke(t, 1, args...))
		if len(r.Unmatched) != 1 || r.Unmatched[0].ID != tc.stale {
			t.Fatalf("missing stale exception %s: %+v", tc.stale, r)
		}
	}
	for _, arg := range []string{"--shard-count=0", "--shard-index=-1", "--shard-index=1"} {
		f.invoke(t, 2, arg)
	}
}

func TestLimits(t *testing.T) {
	f := newFixture(t, `[ "$go" = 'x < y' ] && [ "$rs" = 'x < y' ]`)
	for _, tc := range []struct {
		option  string
		skipped []int
	}{
		{"--max-mutants=1", []int{0, 1}},
		{"--max-mutants=0", []int{1, 1}},
		{"--time-limit=1ns", []int{1, 1}},
	} {
		r := parse(t, f.invoke(t, 0, "--format=json", tc.option))
		if !reflect.DeepEqual([]int{r.Files[0].Counts[notRun], r.Files[1].Counts[notRun]}, tc.skipped) {
			t.Fatalf("%s: %+v", tc.option, r)
		}
		for _, fr := range r.Files {
			if fr.Counts[notRun] == 1 && fr.Mutants[0].Status != notRun {
				t.Fatal(fr)
			}
		}
	}
}

func TestGateErrors(t *testing.T) {
	for _, tc := range []struct{ unit, want string }{
		{"echo broken; exit 1", "unchanged tree: unit: exit status 1"},
		{"exit 70", "unchanged tree: unit: oracle"},
		{`if [ "$rs" != 'x < y' ]; then exit 70; fi`, "oracle does not belong"},
		{`if [ "$go" != 'x < y' ]; then exit 127; fi`, "exit status 127"},
	} {
		f := newFixture(t, tc.unit)
		if got := f.invoke(t, 2); !strings.Contains(got, tc.want) {
			t.Errorf("want %q, got %q", tc.want, got)
		}
	}
}

func TestHungMutant(t *testing.T) {
	f := newFixture(t, `if [ "$rs" != 'x < y' ]; then sleep 30; fi`)
	put(t, f.root, "experiment.yaml", strings.Replace(fixtureContract, "timeout_s: 10", "timeout_s: 1", 1))
	// A shorter audit budget cannot claim credit for a kill.
	r := parse(t, f.invoke(t, 0, "--format=json", "--time-limit=200ms"))
	if r.Files[0].Counts[notRun] != 1 || r.Files[1].Counts[notRun] != 1 {
		t.Fatal(r)
	}
	// The evaluator rejects a mutant that exceeds the contract's own timeout.
	r = parse(t, f.invoke(t, 0, "--format=json", "--max-mutants=1"))
	if r.Files[0].Counts[killed] != 1 || r.Files[0].Mutants[0].Check != "unit" {
		t.Fatal(r)
	}
}

func TestCompilerDiagnostics(t *testing.T) {
	f := newFixture(t, `if [ "$go" != 'x < y' ]; then echo 'area/logic.go:1:3: invalid operation'; exit 1; fi
if [ "$rs" != 'x < y' ]; then echo 'error[E0308]: mismatched types' >&2; exit 1; fi`)
	r := parse(t, f.invoke(t, 0, "--format=json"))
	for _, fr := range r.Files {
		if fr.Counts[notCompiled] != 1 || fr.Counts[killed] != 0 || fr.Mutants[0].Status != notCompiled {
			t.Fatal(fr)
		}
	}
}

func TestRefuseBadInputs(t *testing.T) {
	for _, pattern := range []string{"../x.go", "/absolute.go", "area/**x.go", "missing.go"} {
		f := newFixture(t, "true")
		put(t, f.root, "experiment.yaml", strings.Replace(fixtureContract, "area/*.go", pattern, 1))
		f.invoke(t, 2)
	}
	f := newFixture(t, "true")
	if err := os.Symlink("../outside.go", filepath.Join(f.root, "area", "alias.go")); err != nil {
		t.Fatal(err)
	}
	if got := f.invoke(t, 2); !strings.Contains(got, "regular file") {
		t.Fatal(got)
	}
}

func TestNoScratchInSource(t *testing.T) {
	f := newFixture(t, "true")
	t.Setenv("TMPDIR", f.root)
	if got := f.invoke(t, 2); !strings.Contains(got, "TMPDIR") {
		t.Fatal(got)
	}
}
