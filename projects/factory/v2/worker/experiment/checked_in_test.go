package experiment

import (
	"os"
	"slices"
	"strings"
	"testing"
)

const envoyModule = "projects/session-mesh/envoy-module/"

// The contract of the pilot parses, and it keeps its judges out of a patch.
func TestEnvoyModuleContract(t *testing.T) {
	raw, err := os.ReadFile("../../../../../" + envoyModule + "experiment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c, err := ParseContract(raw)
	if err != nil {
		t.Fatal(err)
	}
	if c.IssueKey != "HOME-2806" || c.TargetArea+"/" != envoyModule {
		t.Fatalf("issue %s, area %s", c.IssueKey, c.TargetArea)
	}
	// The count of instructions decides. The time and the allocations only guard it.
	want := []string{"fast_path_est_cycles", "fast_path_ns", "fast_path_allocs"}
	if got := c.BenchmarkGate.metricNames(); !slices.Equal(got, want) {
		t.Errorf("metrics %v, want %v", got, want)
	}
	for _, name := range []string{"control", "fast_path", "grant", "headers", "lib", "protocol", "state"} {
		if err := ValidatePatchPaths(c, []string{envoyModule + "src/" + name + ".rs"}); err != nil {
			t.Error(err)
		}
	}
	for _, p := range []string{
		envoyModule + "experiment.yaml",
		envoyModule + "evaluator/gate",
		envoyModule + "evaluator/microbench.rs",
		envoyModule + "BUILD",
		envoyModule + "Cargo.toml",
		envoyModule + "Cargo.lock",
		envoyModule + "envoy_test.go",
		envoyModule + "exports.map",
		envoyModule + "src/conformance_test.rs",
		envoyModule + "src/core.rs",
		envoyModule + "src/fast_path_test.rs",
		envoyModule + "src/state_loom_test.rs",
		envoyModule + "src/test_util.rs",
		"projects/session-mesh/control/test/support/fast_path_conformance.json",
		"projects/session-mesh/specs/stream_cut/stream_cut.tla",
		"projects/session-mesh/benchmarks/loopback_test.go",
	} {
		err := ValidatePatchPaths(c, []string{envoyModule + "src/fast_path.rs", p})
		if err == nil || !strings.Contains(err.Error(), "(immutable)") {
			t.Errorf("%s: err = %v", p, err)
		}
	}
	// A new source file is not immutable, but it is not editable either.
	if err := ValidatePatchPaths(c, []string{envoyModule + "src/new.rs"}); err == nil {
		t.Error("the patch can add a file")
	}
}

func TestDiscordRenderContract(t *testing.T) {
	const area = "projects/factory/discord/render/"
	raw, err := os.ReadFile("../../../../../" + area + "experiment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c, err := ParseContract(raw)
	if err != nil {
		t.Fatal(err)
	}
	if c.IssueKey != "HOME-2827" || c.TargetArea+"/" != area {
		t.Fatalf("issue %s, area %s", c.IssueKey, c.TargetArea)
	}
	want := []string{"render_est_cycles", "render_ns", "render_allocs"}
	if got := c.BenchmarkGate.metricNames(); !slices.Equal(got, want) {
		t.Errorf("metrics %v, want %v", got, want)
	}
	editable := []string{area + "src/chart.rs", area + "src/table.rs", area + "src/theme.rs"}
	if !slices.Equal(c.EditablePaths, editable) {
		t.Errorf("editable paths %v, want %v", c.EditablePaths, editable)
	}
	if err := ValidatePatchPaths(c, editable); err != nil {
		t.Error(err)
	}
	for _, path := range []string{
		area + "src/main.rs",
		area + "evaluator/microbench.rs",
		area + "goldens/bar.json",
		area + "experiment.yaml",
		"projects/shared/design-system/tokens/survey/vega-lite.json",
	} {
		if err := ValidatePatchPaths(c, []string{path}); err == nil || !strings.Contains(err.Error(), "(immutable)") {
			t.Errorf("%s: err = %v", path, err)
		}
	}
}
