package experiment

import (
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const (
	reviewModule = "projects/factory/v2/worker/review/"
	egressScan   = "projects/home-cluster/platform/substrate/egress-scan/"
)

// The contract of the renderer parses, and it keeps its judges out of a patch.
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
	checkSkill(t, c, "cachegrind_rust")
	if c.IssueKey != "HOME-2827" || c.TargetArea+"/" != area {
		t.Fatalf("issue %s, area %s", c.IssueKey, c.TargetArea)
	}
	// The count of instructions decides. The time and the allocations only guard it.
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
		area + "BUILD",
		area + "Cargo.toml",
		area + "Cargo.lock",
		area + "src/figure.rs",
		area + "src/html.rs",
		area + "src/main.rs",
		area + "evaluator/compare.py",
		area + "evaluator/gate",
		area + "evaluator/guard.rs",
		area + "evaluator/kani_harness.rs",
		area + "evaluator/microbench.rs",
		area + "evaluator/oracle.rs",
		area + "evaluator/oracle_driver.rs",
		area + "evaluator/renderer.rs",
		area + "fidelity.py",
		area + "fidelity_test.py",
		area + "goldens/bar.json",
		area + "experiment.yaml",
		"projects/shared/design-system/tokens/survey/vega-lite.json",
	} {
		// One editable file does not carry a judge into the patch.
		err := ValidatePatchPaths(c, []string{area + "src/chart.rs", path})
		if err == nil || !strings.Contains(err.Error(), "(immutable)") {
			t.Errorf("%s: err = %v", path, err)
		}
	}
	// A new source file is not immutable, but it is not editable either.
	if err := ValidatePatchPaths(c, []string{area + "src/new.rs"}); err == nil {
		t.Error("the patch can add a file")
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
	checkSkill(t, c, "prompt_eval")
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

// Only the live replay can change prompt modules. Both protect their judges.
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
	checkSkill(t, c, "prompt_eval")
	if c.IssueKey != "HOME-2829" || c.TargetArea+"/" != reviewModule {
		t.Fatalf("issue %s, area %s", c.IssueKey, c.TargetArea)
	}
	want := EvaluatorConfig{
		Mode: EvaluatorBrokerReplay, Model: "claude-sonnet-5-6", ReplayBudgetMicrodollars: 10_000_000,
		MeterMetric: "microdollars_per_pr", UniquePRs: 14,
		Holdout: &HoldoutConfig{Name: "review-v1", MaxPRs: 8},
	}
	if !reflect.DeepEqual(c.Evaluator, want) {
		t.Errorf("evaluator %+v, want %+v", c.Evaluator, want)
	}
	last := c.CorrectnessGate.Checks[len(c.CorrectnessGate.Checks)-1]
	if last.Name != "replay_holdout" || last.Cmd != "/opt/factory-eval/gate stage-holdout" || c.CorrectnessGate.TimeoutS != 2400 {
		t.Errorf("correctness gate = %+v", c.CorrectnessGate)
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
	editable := append(o.EditablePaths, reviewModule+"skills/*.md", reviewModule+"precheck_*.go")
	if !slices.Equal(c.EditablePaths, editable) {
		t.Errorf("editable paths %v, want %v", c.EditablePaths, editable)
	}
	if err := ValidatePatchPaths(c, append(o.EditablePaths, reviewModule+"skills/new.md", reviewModule+"precheck_new.go")); err != nil {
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
		"skill.go", "precheck.go", "precheck_new_test.go",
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
	checkSkill(t, c, "cachegrind_go")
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
