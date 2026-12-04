package planner

import (
	"strings"
	"testing"
	"time"
)

func f(v float64) *float64 { return &v }

func TestClassifyFix(t *testing.T) {
	p := DefaultFixPolicy
	base := FixFacts{Metric: "reviews_per_pr_mean", Before: f(4), After: f(3), BeforeSample: 20, AfterSample: 20, Window: 72 * time.Hour}
	cases := []struct {
		name string
		edit func(*FixFacts)
		want FixOutcome
	}{
		{"lower is better and fell 25%", func(*FixFacts) {}, FixOutcome{Verdict: FixAccepted, Reason: ReasonMoved}},
		{"moved less than the threshold", func(x *FixFacts) { x.After = f(3.8) }, FixOutcome{Verdict: FixRejected, Reason: ReasonNoEffect}},
		{"moved the wrong way", func(x *FixFacts) { x.After = f(5) }, FixOutcome{Verdict: FixRejected, Reason: ReasonRegressed}},
		{"higher is better", func(x *FixFacts) { x.Metric, x.Before, x.After = "first_pass_rate", f(0.4), f(0.6) }, FixOutcome{Verdict: FixAccepted, Reason: ReasonMoved}},
		{"higher is better and fell", func(x *FixFacts) { x.Metric, x.Before, x.After = "first_pass_rate", f(0.6), f(0.4) }, FixOutcome{Verdict: FixRejected, Reason: ReasonRegressed}},
		{"a revert rejects first", func(x *FixFacts) { x.Reverted, x.Superseded, x.AfterSample = true, true, 0 }, FixOutcome{Verdict: FixRejected, Reason: ReasonReverted}},
		{"a confounding fix", func(x *FixFacts) { x.Superseded = true }, FixOutcome{Verdict: FixInconclusive, Reason: ReasonSuperseded}},
		{"too few PRs extends", func(x *FixFacts) { x.AfterSample = 3 }, FixOutcome{Extend: true}},
		{"too few PRs at the last step extends", func(x *FixFacts) { x.AfterSample, x.Window = 3, 144*time.Hour }, FixOutcome{Extend: true}},
		{"too few PRs at the longest window", func(x *FixFacts) { x.AfterSample, x.Window = 3, 168*time.Hour }, FixOutcome{Verdict: FixInconclusive, Reason: ReasonLowSample}},
		{"no after value is not a zero", func(x *FixFacts) { x.After = nil }, FixOutcome{Verdict: FixInconclusive, Reason: ReasonNoData}},
		{"no baseline", func(x *FixFacts) { x.Before = nil }, FixOutcome{Verdict: FixInconclusive, Reason: ReasonNoData}},
		{"a thin baseline", func(x *FixFacts) { x.BeforeSample = 2 }, FixOutcome{Verdict: FixInconclusive, Reason: ReasonNoData}},
		{"a zero baseline that grows", func(x *FixFacts) { x.Metric, x.Before, x.After = "change_failure_rate", f(0), f(0.1) }, FixOutcome{Verdict: FixRejected, Reason: ReasonRegressed}},
		{"a zero baseline that stays", func(x *FixFacts) { x.Metric, x.Before, x.After = "change_failure_rate", f(0), f(0) }, FixOutcome{Verdict: FixRejected, Reason: ReasonNoEffect}},
		{"an unknown metric", func(x *FixFacts) { x.Metric = "lines_of_code" }, FixOutcome{Verdict: FixInconclusive, Reason: ReasonNoData}},
	}
	for _, c := range cases {
		x := base
		c.edit(&x)
		if got := ClassifyFix(p, x); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestParseMetricNeedsMetricAndCause(t *testing.T) {
	item := func(extra string) string {
		return `{"title":"t","body":"b","fingerprint":"homelab:metrics:review:rounds","fix":"agent","priority":"high","evidence":["https://github.com/x"]` + extra + `}`
	}
	msg := "[" + strings.Join([]string{
		item(`,"metric":"reviews_per_pr_mean","cause":"the prompt asks for a second pass"`),
		item(`,"metric":"lines_of_code","cause":"c"`),
		item(`,"metric":"reviews_per_pr_mean","cause":"  "`),
		item(`,"metric":"reviews_per_pr_mean"`),
		item(`,"metric":"reviews_per_pr_mean","cause":"` + strings.Repeat("x", MaxCauseBytes+1) + `"`),
		item(`,"metric":"reviews_per_pr_mean","cause":"two\nlines"`),
	}, ",") + "]"
	got, dropped, err := ParseMetric([]byte(msg), "homelab:metrics")
	if err != nil || len(got) != 1 || dropped != 5 {
		t.Fatalf("got %d, dropped %d, error %v", len(got), dropped, err)
	}
	if got[0].Metric != "reviews_per_pr_mean" || got[0].Cause != "the prompt asks for a second pass" {
		t.Fatalf("parsed %+v", got[0])
	}
	// Without the gate the two fields are unknown, so the proposal drops.
	if plain, dropped, _ := Parse([]byte("["+item(`,"metric":"reviews_per_pr_mean","cause":"c"`)+"]"), "homelab:metrics"); len(plain) != 0 || dropped != 1 {
		t.Fatalf("plain parse kept %d, dropped %d", len(plain), dropped)
	}
	d, ok := got[0].Description("Verify.")
	if !ok || !strings.Contains(d, `"Metric":"reviews_per_pr_mean"`) {
		t.Fatalf("description %q", d)
	}
}

func TestCauseKey(t *testing.T) {
	if CauseKey("  The Prompt\tasks  twice ") != CauseKey("the prompt asks twice") {
		t.Fatal("case and spaces change the key")
	}
	if CauseKey("the prompt asks twice") == CauseKey("the cache is cold") {
		t.Fatal("different causes share a key")
	}
}

func TestScheduleFixVerdicts(t *testing.T) {
	s := Schedule{
		Name: "delivery-metrics", Namespace: "homelab:metrics", MinInterval: time.Hour, Cooldown: time.Hour,
		PerRun: 5, IssueTitle: "t", Instructions: "i", Inputs: []string{InputDeliveryMetrics}, FixVerdicts: true,
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	noInput := s
	noInput.Inputs = nil
	gated := s
	gated.ReproGate = true
	for name, bad := range map[string]Schedule{"no input": noInput, "repro gate": gated} {
		if bad.Validate() == nil {
			t.Errorf("%s: schedule accepted", name)
		}
	}
	if !strings.Contains(MetricFormat, `"metric"`) {
		t.Fatal("format names no metric field")
	}
	for name := range FixMetrics {
		if !strings.Contains(MetricFormat, name) {
			t.Errorf("format omits %s", name)
		}
	}
}
