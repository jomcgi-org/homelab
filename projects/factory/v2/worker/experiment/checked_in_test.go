package experiment

import (
	"os"
	"slices"
	"strings"
	"testing"
)

const (
	envoyModule  = "projects/session-mesh/envoy-module/"
	reviewModule = "projects/factory/v2/worker/review/"
	egressScan   = "projects/home-cluster/platform/substrate/egress-scan/"
)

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

// The contract of the review replay parses. A patch changes only what the service
// stages for a turn, and never the policy, the verdict or the judge.
func TestReviewReplayContract(t *testing.T) {
	raw, err := os.ReadFile("../../../../../" + reviewModule + "experiment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c, err := ParseContract(raw)
	if err != nil {
		t.Fatal(err)
	}
	if c.IssueKey != "HOME-2831" || c.TargetArea+"/" != reviewModule {
		t.Fatalf("issue %s, area %s", c.IssueKey, c.TargetArea)
	}
	want := []string{"review_prompt_tokens_per_pr", "review_prompt_bytes_per_pr", "review_stage_allocs"}
	if got := c.BenchmarkGate.metricNames(); !slices.Equal(got, want) {
		t.Errorf("metrics %v, want %v", got, want)
	}
	var editable []string
	for _, name := range []string{"basis", "feedback", "goal_prompt", "prompt", "rules"} {
		editable = append(editable, reviewModule+name+".go")
	}
	if !slices.Equal(c.EditablePaths, editable) {
		t.Errorf("editable paths %v, want %v", c.EditablePaths, editable)
	}
	if err := ValidatePatchPaths(c, editable); err != nil {
		t.Error(err)
	}
	immutable := []string{"REVIEW.md", "projects/factory/REVIEW.md"}
	for _, name := range []string{
		"experiment.yaml", "evaluator/gate", "evaluator/replay_eval.go", "evaluator/corpus/corpus.json", "basis_test.go", "feedback_test.go",
		"activities.go", "bundles.go", "clients.go", "delta.go", "goal.go", "goal_tracker.go", "inline.go", "interfaces.go", "policy.go",
		"reviewers.go", "rounds.go", "shadow.go", "types.go", "verify.go",
	} {
		immutable = append(immutable, reviewModule+name)
	}
	for _, p := range immutable {
		err := ValidatePatchPaths(c, []string{reviewModule + "prompt.go", p})
		if err == nil || !strings.Contains(err.Error(), "(immutable)") {
			t.Errorf("%s: err = %v", p, err)
		}
	}
	// A new source file is not immutable, but it is not editable either.
	if err := ValidatePatchPaths(c, []string{reviewModule + "new.go"}); err == nil {
		t.Error("the patch can add a file")
	}
}

// The live replay changes the same files as the offline contract. Its answers, its
// fixtures and its budget are not among them.
func TestReviewerReplayLiveContract(t *testing.T) {
	const eval = "projects/factory/reviewer/eval/"
	raw, err := os.ReadFile("../../../../../" + eval + "experiment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c, err := ParseContract(raw)
	if err != nil {
		t.Fatal(err)
	}
	if c.IssueKey != "HOME-2829" || c.TargetArea+"/" != reviewModule {
		t.Fatalf("issue %s, area %s", c.IssueKey, c.TargetArea)
	}
	want := EvaluatorConfig{
		Mode: EvaluatorBrokerReplay, Model: "claude-sonnet-5-6", ReplayBudgetMicrodollars: 8_000_000,
		MeterMetric: "microdollars_per_pr", UniquePRs: 14,
	}
	if c.Evaluator != want {
		t.Errorf("evaluator %+v, want %+v", c.Evaluator, want)
	}
	if got := c.printedMetrics(); !slices.Equal(got, []string{"control_false_blocks"}) {
		t.Errorf("the replay prints %v", got)
	}
	offline, err := os.ReadFile("../../../../../" + reviewModule + "experiment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	o, err := ParseContract(offline)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.EditablePaths, o.EditablePaths) {
		t.Errorf("editable paths %v, want %v", c.EditablePaths, o.EditablePaths)
	}
	if err := ValidatePatchPaths(c, c.EditablePaths); err != nil {
		t.Error(err)
	}
	immutable := []string{"REVIEW.md", "projects/factory/REVIEW.md"}
	for _, name := range []string{
		"cases.json", "experiment.yaml", "fixtures/8280.json", "fixtures/manifest.json", "replay_runner.py", "rubrics.json", "score.py",
	} {
		immutable = append(immutable, eval+name)
	}
	for _, name := range []string{
		"experiment.yaml", "evaluator/gate", "evaluator/stage_live.go", "basis_test.go", "feedback_test.go",
		"activities.go", "bundles.go", "clients.go", "delta.go", "goal.go", "goal_tracker.go", "inline.go", "interfaces.go", "policy.go",
		"reviewers.go", "rounds.go", "shadow.go", "types.go", "verify.go",
	} {
		immutable = append(immutable, reviewModule+name)
	}
	for _, p := range immutable {
		err := ValidatePatchPaths(c, []string{reviewModule + "prompt.go", p})
		if err == nil || !strings.Contains(err.Error(), "(immutable)") {
			t.Errorf("%s: err = %v", p, err)
		}
	}
	if err := ValidatePatchPaths(c, []string{reviewModule + "new.go"}); err == nil {
		t.Error("the patch can add a file")
	}
}

// The contract of the egress scanner leaves its rules, settings and tests alone.
func TestEgressScanContract(t *testing.T) {
	raw, err := os.ReadFile("../../../../../" + egressScan + "experiment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c, err := ParseContract(raw)
	if err != nil {
		t.Fatal(err)
	}
	if c.IssueKey != "HOME-2828" || c.TargetArea+"/" != egressScan {
		t.Fatalf("issue %s, area %s", c.IssueKey, c.TargetArea)
	}
	want := []string{"scan_est_cycles", "scan_ns", "scan_allocs", "scan_alloc_bytes"}
	if got := c.BenchmarkGate.metricNames(); !slices.Equal(got, want) {
		t.Errorf("metrics %v, want %v", got, want)
	}
	editable := []string{egressScan + "scan.go", egressScan + "detect/host.go", egressScan + "detect/betterleaks/betterleaks.go"}
	if err := ValidatePatchPaths(c, editable); err != nil {
		t.Error(err)
	}
	for _, p := range []string{
		"experiment.yaml", "BUILD", "README.md", "main.go", "detectors.go", "labels.go", "metrics.go",
		"scan_test.go", "llm_body_test.go", "oracle_test.go",
		"evaluator/gate", "evaluator/cachegrind/cachegrind_amd64.s",
		"chart/values.yaml", "deploy/application.yaml", "gate/pool.go",
		"detect/BUILD", "detect/detect.go", "detect/doc.go", "detect/detect_test.go",
		"detect/detecttest/corpus.go", "detect/gitleaks/matcher.go",
		"detect/betterleaks/BUILD", "detect/betterleaks/extra_rules.toml", "detect/betterleaks/betterleaks_test.go",
	} {
		err := ValidatePatchPaths(c, []string{editable[0], egressScan + p})
		if err == nil || !strings.Contains(err.Error(), "(immutable)") {
			t.Errorf("%s: err = %v", p, err)
		}
	}
	if err := ValidatePatchPaths(c, []string{egressScan + "detect/new.go"}); err == nil {
		t.Error("the patch can add a file")
	}
}
