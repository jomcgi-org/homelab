package evaluation

import (
	"strings"
	"testing"
)

func TestParseMetrics(t *testing.T) {
	want := []string{"p99_us", "cut_ms"}
	good := "noise\n    loopback_test.go:12: METRIC p99_us=142.8\nMETRIC cut_ms=3e1\nMETRIC other=1\nMETRIC other=2\n"
	got, err := ParseMetrics([]byte(good), want)
	if err != nil || got["p99_us"] != 142.8 || got["cut_ms"] != 30 || len(got) != 2 {
		t.Fatalf("got %v, err = %v", got, err)
	}
	for name, out := range map[string]string{
		"missing":    "METRIC p99_us=1\n",
		"repeated":   good + "METRIC p99_us=1\n",
		"not finite": "METRIC p99_us=NaN\nMETRIC cut_ms=1\n",
		"no number":  "METRIC p99_us=fast\nMETRIC cut_ms=1\n",
		"empty":      "",
	} {
		if got, err := ParseMetrics([]byte(out), want); err == nil {
			t.Errorf("%s: got %v, want an error", name, got)
		}
	}
}

func TestParsePlan(t *testing.T) {
	sha := strings.Repeat("a", 40)
	good := `{"schema":"evaluation_plan_v1","stage":"gate1","base_sha":"` + sha + `","candidate_sha":"` + sha + `","timeout_s":5,"checks":[{"name":"unit","cmd":"true"}]}`
	if _, err := ParsePlan(good); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]string{
		"schema":        strings.Replace(good, "plan_v1", "plan_v2", 1),
		"stage":         strings.Replace(good, `"gate1"`, `"gate3"`, 1),
		"short sha":     strings.Replace(good, sha, "abc", 1),
		"timeout":       strings.Replace(good, `"timeout_s":5`, `"timeout_s":0`, 1),
		"no checks":     strings.Replace(good, `{"name":"unit","cmd":"true"}`, "", 1),
		"empty command": strings.Replace(good, `"cmd":"true"`, `"cmd":" "`, 1),
		"gate 2":        strings.Replace(good, `"gate1"`, `"gate2"`, 1),
		"unknown field": strings.Replace(good, `"timeout_s"`, `"extra":1,"timeout_s"`, 1),
		"trailing data": good + "{}",
	} {
		if _, err := ParsePlan(raw); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}
