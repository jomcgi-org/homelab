package experiment

import (
	"embed"
	"slices"
	"strings"
)

//go:embed skills/*.md
var skills embed.FS

// SelectSkill chooses one guide from the pinned contract. The actor cannot
// supply a file name or change the guide in its checkout.
func SelectSkill(c Contract) (name, body string) {
	gate := c.BenchmarkGate
	metric := strings.ToLower(gate.Metric)
	cachegrind := strings.HasSuffix(metric, "_est_cycles") || strings.HasSuffix(metric, "_ir") ||
		strings.Contains(gate.Cmd, "microbench")
	hasSource := func(ext string) bool {
		return slices.ContainsFunc(c.EditablePaths, func(p string) bool { return strings.HasSuffix(p, ext) })
	}
	switch {
	case cachegrind && hasSource(".go"):
		name = "cachegrind_go"
	case cachegrind && hasSource(".rs"):
		name = "cachegrind_rust"
	case c.Evaluator.IsBrokerReplay(), strings.Contains(metric, "prompt"), strings.Contains(metric, "token"),
		strings.Contains(metric, "microdollar"), strings.Contains(metric, "cost"):
		name = "prompt_eval"
	default:
		name = "general_perf"
	}
	raw, err := skills.ReadFile("skills/" + name + ".md")
	if err != nil {
		panic(err) // A missing guide is a build error.
	}
	return name, strings.TrimSpace(string(raw))
}
