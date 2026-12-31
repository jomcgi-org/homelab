package experiment

import (
	"strings"
	"testing"
)

func checkSkill(t *testing.T, c Contract, want string) {
	t.Helper()
	name, body := SelectSkill(c)
	if name != want || strings.TrimSpace(body) == "" {
		t.Fatalf("got skill %q (%d bytes), want %q with a guide", name, len(body), want)
	}
}

func TestSelectSkill(t *testing.T) {
	for _, tc := range []struct {
		metric, cmd, path, want string
	}{
		{"work_ir", "", "src/*.rs", "cachegrind_rust"},
		{"work_est_cycles", "", "src/a.go", "cachegrind_go"},
		{"time", "gate microbench", "src/a.go", "cachegrind_go"},
		{"work_ir", "", "src/a.c", "general_perf"},
		{"time", "", "src/a.go", "general_perf"},
		{"prompt_bytes", "", "src/a.go", "prompt_eval"},
		{"output_tokens", "", "", "prompt_eval"},
		{"microdollars_per_pr", "", "", "prompt_eval"},
		{"total_cost", "", "", "prompt_eval"},
	} {
		t.Run(tc.metric+"/"+tc.path, func(t *testing.T) {
			checkSkill(t, Contract{
				BenchmarkGate: BenchmarkGate{Metric: tc.metric, Cmd: tc.cmd},
				EditablePaths: []string{"README.md", tc.path},
			}, tc.want)
		})
	}
	checkSkill(t, Contract{Evaluator: EvaluatorConfig{Mode: EvaluatorBrokerReplay}}, "prompt_eval")
}
