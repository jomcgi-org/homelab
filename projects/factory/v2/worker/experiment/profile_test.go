package experiment

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
)

func TestCandidateProfile(t *testing.T) {
	first := &evaluation.ProfileSummary{TotalIR: 1}
	confirm := &evaluation.ProfileSummary{TotalIR: 2}
	for _, paired := range []bool{true, false} {
		ev := &fakeEvaluator{
			gate1: passedGate1(), single: 80, guard: 10,
			pairs: same([2][2]float64{{100, 10}, {80, 10}}),
			change: func(r *MetricReport) {
				for i, run := range r.Runs {
					switch {
					case len(r.Runs) == 1:
						r.Runs[i].Profile = first
					case run.Arm == evaluation.ArmBaseline:
						r.Runs[i].Profile = &evaluation.ProfileSummary{TotalIR: 3}
					case paired && i > 1:
						r.Runs[i].Profile = confirm
					}
				}
			},
		}
		res, err := EvaluateCandidate(t.Context(), testContract(t), testTrial(), ev)
		want := first
		if paired {
			want = confirm
		}
		if err != nil || res.Decision != DecisionKept || res.Profile != want {
			t.Fatalf("paired %t: profile %+v, error %v", paired, res.Profile, err)
		}
	}
}

func TestProfileOrigin(t *testing.T) {
	c := testContract(t)
	c.EditablePaths = append(c.EditablePaths, "projects/a/detect/scan.go")
	for _, tc := range []struct{ file, name, origin string }{
		{"/tmp/work/projects/a/src/chart.rs", "alloc::fmt", OriginEditable},
		{"./src/conformance_test.rs", "renderer::chart::paint", OriginProjectImmutable},
		{"projects/other/src/lib.rs", "renderer::chart::paint", OriginProjectImmutable},
		{"src/chart.rs", "f", OriginEditable},
		{"???", "a::chart::paint", OriginEditable},
		{"", "a::conformance_test::test", OriginProjectImmutable},
		{"scan.go", goModule + "projects/a/detect.(*Host).Run", OriginEditable},
		{"???", goModule + "projects/a/detect.Run", OriginEditable},
		{"", goModule + "projects/b.Run", OriginProjectImmutable},
		{"???", "github.com/other/dep.Scan", OriginDependency},
		{"/cargo/registry/src/serde_json/src/lib.rs", "serde_json::read", OriginDependency},
		{"???", "runtime.mallocgc", OriginRuntime},
		{"???", "encoding/json.Unmarshal", OriginRuntime},
		{"???", "core::fmt::write", OriginRuntime},
		{"???", "alloc::vec::Vec", OriginRuntime},
		{"???", "__memcpy_avx_unaligned", OriginRuntime},
		{"???", "malloc", OriginRuntime},
		{"./src/internal/bytealg/indexbyte_amd64.s", "indexbytebody", OriginRuntime},
		{"./$GOROOT/src/strings/strings.go", "third.party/lib.F", OriginRuntime},
		{"/tmp/tree/./external/crates/serde/src/lib.rs", "serde::f", OriginDependency},
		{"???", "???", OriginOther},
	} {
		if got := profileOrigin(c, tc.file, tc.name); got != tc.origin {
			t.Errorf("%q %q: got %s, want %s", tc.file, tc.name, got, tc.origin)
		}
	}
}

func TestRustProfileSymbols(t *testing.T) {
	for _, tc := range []struct{ area, symbol, want string }{
		{"projects/factory/discord/render", "renderer::chart::paint", OriginEditable},
		{"projects/factory/discord/render", "renderer::figure::paint", OriginProjectImmutable},
		{"projects/factory/discord/render", "other::chart::paint", OriginDependency},
		{"projects/plot-data", "plot_data::chart::paint", OriginEditable},
		{"projects/plot-data", "renderer::chart::paint", OriginDependency},
	} {
		c := Contract{TargetArea: tc.area, EditablePaths: []string{tc.area + "/src/chart.rs"}}
		if got := profileOrigin(c, "???", tc.symbol); got != tc.want {
			t.Errorf("%s in %s: got %s, want %s", tc.symbol, tc.area, got, tc.want)
		}
	}
}

func TestFormatProfileSummary(t *testing.T) {
	c := testContract(t)
	f := evaluation.ProfileFunction{Name: "@joe\n```oops", File: "projects/a/src/x.rs", EstCycles: 50, Pct: 25}
	current := &evaluation.ProfileSummary{
		TotalEstCycles: 200, TotalIR: 70, TotalL1Misses: 3, TotalLLMisses: 1,
		Functions: []evaluation.ProfileFunction{f, {Name: "runtime.scan", EstCycles: 30, Pct: 15}, {Name: "???", EstCycles: 10, Pct: 5}},
		Lines: []evaluation.ProfileLine{
			{File: "projects/a/src/conformance_test.rs", Fn: "hidden", Line: 1},
			{File: "projects/a/src/x\n@joe`.rs", Fn: f.Name, Line: 7, EstCycles: 40, Pct: 20},
		},
	}
	f.EstCycles = 100
	baseline := &evaluation.ProfileSummary{TotalEstCycles: 250, Functions: []evaluation.ProfileFunction{f}}
	out := FormatProfileSummary(c, current, baseline, 1<<20)
	for _, want := range []string{"est_cycles 200.0", "Ir 70.0", "10*L1 30.0", "100*LL 100.0", "| editable_paths | 50.0 | 25.0% |", "Amdahl", "| other/tail | 120.0 | 60.0% |", "-50.0 vs baseline", "outside baseline top list", "rs:7"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
	for _, bad := range []string{"@joe", "\n```", "joe`", "hidden", "\noops"} {
		if strings.Contains(out, bad) {
			t.Errorf("unexpected %q in %s", bad, out)
		}
	}
	for range 40 {
		current.Functions = append(current.Functions, evaluation.ProfileFunction{Name: strings.Repeat("名", 300), File: strings.Repeat("文", 300)})
	}
	for _, limit := range []int{0, 10, 1000, 1 << 20} {
		if got := FormatProfileSummary(c, current, nil, limit); len(got) > min(limit, maxProfileBytes) || !utf8.ValidString(got) {
			t.Errorf("bad summary for limit %d: %q", limit, got)
		}
	}
}
