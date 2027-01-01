package evaluation

import (
	"encoding/json"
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
		"schema":                 strings.Replace(good, "plan_v1", "plan_v2", 1),
		"stage":                  strings.Replace(good, `"gate1"`, `"gate3"`, 1),
		"short sha":              strings.Replace(good, sha, "abc", 1),
		"timeout":                strings.Replace(good, `"timeout_s":5`, `"timeout_s":0`, 1),
		"no checks":              strings.Replace(good, `{"name":"unit","cmd":"true"}`, "", 1),
		"empty command":          strings.Replace(good, `"cmd":"true"`, `"cmd":" "`, 1),
		"gate 2":                 strings.Replace(good, `"gate1"`, `"gate2"`, 1),
		"unknown field":          strings.Replace(good, `"timeout_s"`, `"extra":1,"timeout_s"`, 1),
		"trailing data":          good + "{}",
		"replay without a model": strings.Replace(good, `"timeout_s"`, `"broker_replay":true,"timeout_s"`, 1),
		"replay with an option":  strings.Replace(good, `"timeout_s"`, `"broker_replay":true,"replay_model":"--mcp-config","timeout_s"`, 1),
		"replay with a space":    strings.Replace(good, `"timeout_s"`, `"broker_replay":true,"replay_model":"claude-a b","timeout_s"`, 1),
		"a model alone":          strings.Replace(good, `"timeout_s"`, `"replay_model":"claude-sonnet-5-6","timeout_s"`, 1),
	} {
		if _, err := ParsePlan(raw); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

// A plan without a replay has the same JSON as before.
func TestReplayPlan(t *testing.T) {
	sha := strings.Repeat("a", 40)
	p := Plan{Schema: PlanSchema, Stage: StageGate1, BaseSHA: sha, CandidateSHA: sha, TimeoutS: 5, Checks: []Check{{Name: "unit", Cmd: "true"}}}
	raw, err := json.Marshal(p)
	if err != nil || strings.Contains(string(raw), "replay") {
		t.Fatalf("plan = %s, %v", raw, err)
	}
	p.BrokerReplay, p.ReplayModel = true, "claude-sonnet-5-6"
	if raw, err = json.Marshal(p); err != nil {
		t.Fatal(err)
	}
	if got, err := ParsePlan(string(raw)); err != nil || !got.BrokerReplay || got.ReplayModel != p.ReplayModel {
		t.Fatalf("plan = %+v, %v", got, err)
	}
	for cmd, want := range map[string]bool{
		"/opt/factory-eval/gate stage-live": true, " gate  stage-live ": true,
		"stage-live": false, "gate stage-live now": false, "gate stage-lively": false, "gate replay": false, "": false,
	} {
		if InvokesStageLive(cmd) != want {
			t.Errorf("InvokesStageLive(%q) = %t", cmd, !want)
		}
	}
}

func TestHoldoutPlan(t *testing.T) {
	sha := strings.Repeat("a", 40)
	const cmd = "/opt/factory-eval/gate stage-holdout"
	p := Plan{
		Schema: PlanSchema, BaseSHA: sha, CandidateSHA: sha, TimeoutS: 1, Stage: StageGate1,
		BrokerReplay: true, ReplayModel: "claude-test",
		Checks: []Check{
			{Name: "visible", Cmd: "/opt/factory-eval/gate stage-live"},
			{Name: "private", Cmd: cmd},
		},
		HoldoutSHA256: strings.Repeat("b", 64), HoldoutMaxPRs: 2,
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParsePlan(string(raw))
	if err != nil || got.HoldoutSHA256 != p.HoldoutSHA256 || got.HoldoutMaxPRs != 2 {
		t.Fatalf("plan = %+v, %v", got, err)
	}
	for name, change := range map[string]func(*Plan){
		"offline":        func(p *Plan) { p.BrokerReplay, p.ReplayModel = false, "" },
		"no digest":      func(p *Plan) { p.HoldoutSHA256 = "" },
		"short digest":   func(p *Plan) { p.HoldoutSHA256 = sha },
		"bad digest":     func(p *Plan) { p.HoldoutSHA256 = strings.Repeat("x", 64) },
		"no limit":       func(p *Plan) { p.HoldoutMaxPRs = 0 },
		"negative limit": func(p *Plan) { p.HoldoutMaxPRs = -1 },
		"no fields":      func(p *Plan) { p.HoldoutSHA256, p.HoldoutMaxPRs = "", 0 },
		"benchmark with fields": func(p *Plan) {
			p.Stage, p.Cmd, p.Checks = StageGate2, "gate stage-live", nil
			p.Order, p.Metrics = []Arm{ArmCandidate}, []string{"a"}
		},
		"benchmark without fields": func(p *Plan) {
			p.Stage, p.Cmd, p.Checks = StageGate2, cmd, nil
			p.Order, p.Metrics = []Arm{ArmCandidate}, []string{"a"}
			p.HoldoutSHA256, p.HoldoutMaxPRs = "", 0
		},
	} {
		bad := p
		change(&bad)
		if bad.Validate() == nil {
			t.Errorf("%s: accepted invalid plan", name)
		}
	}
	if !InvokesStageHoldout("  gate  stage-holdout ") || InvokesStageHoldout("gate stage-holdout other") || InvokesStageLive(cmd) {
		t.Fatal("wrong replay stage")
	}
}
