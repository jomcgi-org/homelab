package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

const sample = `
intervals:
  poll: 2s
coordinator:
  key: factory-coordinator
  apiKeyFile: /secrets/coordinator
agents:
  - key: coder
    apiKeyFile: /secrets/coder
bindings:
  - name: homelab
    owner: jomcgi-org
    repo: homelab
    baseBranch: main
    itsaplanProject: HL
    agents: [coder]
    kagentNamespace: factory-homelab
    kagentAgent: coder
    runtime: {model: test-model, reasoningEffort: high, arm: control}
`

func TestParseRejectsNonMainBaseBranch(t *testing.T) {
	cfg := strings.Replace(sample, "baseBranch: main", "baseBranch: release", 1)
	if _, err := Parse([]byte(cfg)); err == nil || !strings.Contains(err.Error(), "baseBranch must be main") {
		t.Fatalf("unexpected result for release base branch: %v", err)
	}
}

func TestNegativeStoppedPRGrace(t *testing.T) {
	_, err := Parse([]byte(sample + "    stoppedPRGrace: -1h\n"))
	if err == nil || !strings.Contains(err.Error(), "stoppedPRGrace must be non-negative") {
		t.Fatalf("negative stoppedPRGrace: %v", err)
	}
}

func TestLoadRequiresTheControllersAuthority(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(sample), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"FACTORY_CONNECTOR_CONFIG":       path,
		"FACTORY_CONNECTOR_DATABASE_URL": "postgres://localhost/factory",
		"FACTORY_CONNECTOR_ITSAPLAN_URL": "http://itsaplan",
		"FACTORY_CONNECTOR_KAGENT_URL":   "http://kagent",
		"FACTORY_CONNECTOR_KAGENT_GRPC":  "kagent:8083",
	}
	getenv := func(name string) string { return env[name] }
	if _, err := Load(getenv); err == nil || !strings.Contains(err.Error(), "FACTORY_CONNECTOR_KAGENT_AUTHORITY") {
		t.Fatalf("missing authority = %v", err)
	}
	env["FACTORY_CONNECTOR_KAGENT_AUTHORITY"] = "kept-controller"
	c, err := Load(getenv)
	if err != nil || c.KagentAuthority != "kept-controller" {
		t.Fatalf("authority = %+v, %v", c, err)
	}
	if c.FileChanged() {
		t.Fatal("loaded configuration reported as changed")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.WatchFile(ctx, time.Millisecond, cancel)
	cutover := strings.Replace(sample, "kagentAgent: coder", "kagentAgent: factory-agents", 1)
	if err := os.WriteFile(path+".new", []byte(cutover), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not request shutdown")
	}
	if !c.FileChanged() {
		t.Fatal("missed the mounted pool routing change")
	}
}

func TestArmProvider(t *testing.T) {
	input := sample + "    arms:\n      - name: trial\n"
	f, err := Parse([]byte(input))
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Bindings[0].Arms[0].Provider; got != "codex" {
		t.Fatalf("default provider = %q", got)
	}
	if _, err := Parse([]byte(input + "        provider: unknown\n")); err == nil {
		t.Fatal("accepted unknown provider")
	}
}

func TestParseAppliesDefaults(t *testing.T) {
	f, err := Parse([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	if time.Duration(f.Intervals.Poll) != 2*time.Second || time.Duration(f.Intervals.Heartbeat) != time.Minute {
		t.Fatalf("intervals = %+v", f.Intervals)
	}
	b := f.Bindings[0]
	if b.BranchPrefix != "factory/" || *b.MaxEngineeringRetries != 2 || f.Agents[0].Concurrency != 1 {
		t.Fatalf("binding = %+v agents = %+v", b, f.Agents)
	}
}

// The tool lease bounds a turn whose tool call stays open (HOME-159): it is
// 60 minutes unless set, and must be positive.
func TestParseToolLease(t *testing.T) {
	for value, want := range map[string]time.Duration{"": time.Hour, "  toolLease: 45m\n": 45 * time.Minute} {
		f, err := Parse([]byte(strings.Replace(sample, "  poll: 2s\n", "  poll: 2s\n"+value, 1)))
		if err != nil || time.Duration(f.Intervals.ToolLease) != want {
			t.Fatalf("toolLease %q: config = %+v, error = %v; want %s", value, f, err, want)
		}
	}
	if _, err := Parse([]byte(strings.Replace(sample, "  poll: 2s\n", "  poll: 2s\n  toolLease: -1m\n", 1))); err == nil {
		t.Fatal("negative toolLease accepted")
	}
}

func TestHumanGateAssigneeDefaultsToJoeOnlyForHOME(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{sample, ""},
		{strings.Replace(sample, "itsaplanProject: HL", "itsaplanProject: HOME", 1), "joe"},
		{strings.Replace(sample, "itsaplanProject: HL", "itsaplanProject: HOME", 1) + "    humanGateAssignee: ''\n", ""},
		{sample + "    humanGateAssignee: other\n", "other"},
	} {
		f, err := Parse([]byte(tc.input))
		if err != nil {
			t.Fatal(err)
		}
		if got := *f.Bindings[0].HumanGateAssignee; got != tc.want {
			t.Fatalf("assignee = %q, want %q", got, tc.want)
		}
	}
}

func TestParseRejectsUnknownAgentAndFields(t *testing.T) {
	if _, err := Parse([]byte(strings.Replace(sample, "agents: [coder]", "agents: [other]", 1))); err == nil {
		t.Fatal("unknown agent accepted")
	}
	if _, err := Parse([]byte(sample + "extra: true\n")); err == nil {
		t.Fatal("unknown field accepted")
	}
	if _, err := Parse([]byte(strings.Replace(sample, "    repo: homelab\n", "", 1))); err == nil {
		t.Fatal("binding without repo accepted")
	}
	if _, err := Parse([]byte(strings.Replace(sample, "poll: 2s", "poll: 2s\n  dispatchWindow: 150s", 1))); err == nil {
		t.Fatal("dispatch window shorter than timeout plus reservation accepted")
	}
	if _, err := Parse([]byte(strings.Replace(sample, "poll: 2s", "poll: 2s\n  dispatchWindow: 6m", 1))); err == nil {
		t.Fatal("task lease shorter than the dispatch window accepted")
	}
	if _, err := Parse([]byte(strings.Replace(sample, "poll: 2s", "poll: 2s\n  dispatchWindow: 6m\n  taskLease: 6m", 1))); err != nil {
		t.Fatalf("task lease equal to the dispatch window: %v", err)
	}
}

func TestParseReviewPolicy(t *testing.T) {
	review := sample + `    trustedReviewers: [reviewer]
    requiredChecks:
      - name: test
        appId: 15368
      - name: ci/lint
        statusCreator: lint-bot
    reviewerCheck:
      name: semgrep-review
      appId: 4242
links:
  issue: https://plan.example/issue/{issue}
`
	f, err := Parse([]byte(review))
	if err != nil {
		t.Fatal(err)
	}
	b := f.Bindings[0]
	if *b.MaxReviewRounds != 3 || *b.MaxRebaseRounds != 3 || *b.MaxSplitRounds != 1 || len(b.RequiredChecks) != 2 || b.ReviewerCheck.AppID != 4242 || b.TrustedReviewers[0] != "reviewer" {
		t.Fatalf("binding = %+v", b)
	}
	if time.Duration(f.Intervals.ReviewPoll) != time.Minute || time.Duration(f.Intervals.QuotaStall) != 10*time.Minute ||
		time.Duration(f.Intervals.TaskLease) != 5*time.Minute || time.Duration(f.Intervals.ProgressLease) != 20*time.Minute ||
		time.Duration(f.Intervals.ForceDelete) != 10*time.Minute || f.Links.Issue == "" {
		t.Fatalf("intervals = %+v links = %+v", f.Intervals, f.Links)
	}
	if _, err := Parse([]byte(strings.Replace(review, "        statusCreator: lint-bot\n", "", 1))); err == nil {
		t.Fatal("check without appId or statusCreator accepted")
	}
	for _, bound := range []int{0, 5, -1} {
		f, err := Parse([]byte(sample + fmt.Sprintf("    maxRebaseRounds: %d\n", bound)))
		if bound < 0 {
			if err == nil {
				t.Fatal("negative rebase bound accepted")
			}
		} else if err != nil || *f.Bindings[0].MaxRebaseRounds != bound {
			t.Fatalf("maxRebaseRounds %d: config = %+v, error = %v", bound, f, err)
		}
		f, err = Parse([]byte(sample + fmt.Sprintf("    maxSplitRounds: %d\n", bound)))
		if bound < 0 {
			if err == nil {
				t.Fatal("negative split bound accepted")
			}
		} else if err != nil || *f.Bindings[0].MaxSplitRounds != bound {
			t.Fatalf("maxSplitRounds %d: config = %+v, error = %v", bound, f, err)
		}
		// HOME-756: 0 turns re-cuts off; the default is 2.
		f, err = Parse([]byte(sample + fmt.Sprintf("    maxRecuts: %d\n", bound)))
		if bound < 0 {
			if err == nil {
				t.Fatal("negative re-cut bound accepted")
			}
		} else if err != nil || *f.Bindings[0].MaxRecuts != bound {
			t.Fatalf("maxRecuts %d: config = %+v, error = %v", bound, f, err)
		}
	}
	if f, err := Parse([]byte(sample)); err != nil || *f.Bindings[0].MaxRecuts != 2 {
		t.Fatalf("default maxRecuts: config = %+v, error = %v", f, err)
	}
}

func TestKeyFilesWaitAndReread(t *testing.T) {
	dir := t.TempDir()
	coord, coder := filepath.Join(dir, "coord"), filepath.Join(dir, "coder")
	keys := KeyFiles{"coord": coord, "coder": coder}
	if err := os.WriteFile(coord, []byte("k1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// An empty projected file is a key not written yet.
	if err := os.WriteFile(coder, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := keys.Missing(); len(got) != 1 || got[0] != coder {
		t.Fatalf("missing = %v", got)
	}
	reports := 0
	err := keys.WaitForKeys(context.Background(), time.Second, func(missing []string) {
		reports++
		if err := os.WriteFile(coder, []byte("k2"), 0o600); err != nil {
			t.Error(err)
		}
	})
	if err != nil || reports != 1 {
		t.Fatalf("wait = %v after %d reports", err, reports)
	}
	if k, err := keys.Key("coder"); err != nil || k != "k2" {
		t.Fatalf("key = %q, %v", k, err)
	}
	// A rotated key is read on the next lookup.
	if err := os.WriteFile(coder, []byte("k3"), 0o600); err != nil {
		t.Fatal(err)
	}
	if k, _ := keys.Key("coder"); k != "k3" {
		t.Fatalf("rotated key = %q", k)
	}
	if _, err := keys.Key("nobody"); err == nil {
		t.Fatal("unknown agent has a key")
	}
}

func TestWaitForKeysStopsWithContext(t *testing.T) {
	keys := KeyFiles{"coord": filepath.Join(t.TempDir(), "absent")}
	ctx, cancel := context.WithCancel(context.Background())
	err := keys.WaitForKeys(ctx, time.Second, func([]string) { cancel() })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestParseBuildBuddy(t *testing.T) {
	const good = `
buildbuddy:
  apiURL: https://example.buildbuddy.io
  invocationPrefix: https://example.buildbuddy.io/invocation/
  apiKeyFile: /secrets/buildbuddy/api-key
`
	f, err := Parse([]byte(sample + good))
	if err != nil {
		t.Fatal(err)
	}
	if f.BuildBuddy == nil || f.BuildBuddy.APIKeyFile != "/secrets/buildbuddy/api-key" {
		t.Fatalf("buildbuddy = %+v", f.BuildBuddy)
	}
	if f, err := Parse([]byte(sample)); err != nil || f.BuildBuddy != nil {
		t.Fatalf("without buildbuddy: %+v, %v", f, err)
	}
	for _, bad := range []string{
		strings.Replace(good, "https://example.buildbuddy.io\n", "http://example.buildbuddy.io\n", 1),
		strings.Replace(good, "https://example.buildbuddy.io\n", "https://example.buildbuddy.io/api\n", 1),
		strings.Replace(good, "https://example.buildbuddy.io\n", "https://user:pw@example.buildbuddy.io\n", 1),
		strings.Replace(good, "/invocation/\n", "/invocation\n", 1),
		strings.Replace(good, "  apiKeyFile: /secrets/buildbuddy/api-key\n", "", 1),
		good + "  extra: true\n",
	} {
		if _, err := Parse([]byte(sample + bad)); err == nil {
			t.Errorf("accepted:\n%s", bad)
		}
	}
}

func TestParseReviewerGoalURL(t *testing.T) {
	f, err := Parse([]byte(sample + "reviewerGoalURL: http://factory-reviewer.factory.svc:8091\n"))
	if err != nil || f.ReviewerGoalURL != "http://factory-reviewer.factory.svc:8091" {
		t.Fatalf("reviewerGoalURL = %+v, %v", f, err)
	}
	for _, bad := range []string{
		"https://factory-reviewer.factory.svc:8091",
		"http://reviewer.example.com:8091",
		"http://factory-reviewer.factory.svc:8091/v1",
		"http://u:p@factory-reviewer.factory.svc:8091",
		"http://factory-reviewer.factory.svc:8091?x=1",
	} {
		if _, err := Parse([]byte(sample + "reviewerGoalURL: " + bad + "\n")); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestParseAlertTickets(t *testing.T) {
	const good = `alertTickets:
  prometheusURL: http://prometheus.prometheus.svc:9090
  grafanaURL: https://factory-grafana.jomcgi.dev
  project: HOME
  label: Alerts
  interval: 5m
  minFiring: 24h
  window: 168h
  resolveAfter: 1h
  maxWrites: 5
`
	f, err := Parse([]byte(sample + good))
	if err != nil || f.AlertTickets == nil || time.Duration(f.AlertTickets.MinFiring) != 24*time.Hour || f.AlertTickets.MaxWrites != 5 {
		t.Fatalf("alertTickets = %+v, %v", f.AlertTickets, err)
	}
	f, err = Parse([]byte(sample))
	if err != nil || f.AlertTickets != nil {
		t.Fatalf("absent alertTickets = %+v, %v", f.AlertTickets, err)
	}
	for _, bad := range []string{
		strings.Replace(good, "http://prometheus.prometheus.svc:9090", "http://prometheus.example.com:9090", 1),
		strings.Replace(good, "https://factory-grafana", "http://factory-grafana", 1),
		strings.Replace(good, "label: Alerts", "label: \"\"", 1),
		strings.Replace(good, "interval: 5m", "interval: 10s", 1),
		strings.Replace(good, "window: 168h", "window: 1h", 1),
		strings.Replace(good, "maxWrites: 5", "maxWrites: 0", 1),
		good + "  extra: true\n",
	} {
		if _, err := Parse([]byte(sample + bad)); err == nil {
			t.Errorf("accepted:\n%s", bad)
		}
	}
}

func TestParseFixVerdicts(t *testing.T) {
	const good = `fixVerdicts:
  chart: projects/factory/chart
  argoNamespace: argocd
  argoApplication: software-factory
`
	f, err := Parse([]byte(sample + good))
	if err != nil || f.FixVerdicts == nil || f.FixVerdicts.ArgoApplication != "software-factory" {
		t.Fatalf("fixVerdicts = %+v, %v", f.FixVerdicts, err)
	}
	for _, bad := range []string{
		strings.Replace(good, "projects/factory/chart", "projects/../chart", 1),
		strings.Replace(good, "projects/factory/chart", "/etc/chart", 1),
		strings.Replace(good, "argoNamespace: argocd", "argoNamespace: Argo_CD", 1),
		strings.Replace(good, "argoApplication: software-factory", "argoApplication: \"\"", 1),
		good + "  extra: true\n",
	} {
		if _, err := Parse([]byte(sample + bad)); err == nil {
			t.Errorf("accepted:\n%s", bad)
		}
	}
}

func TestParsePlannerSchedules(t *testing.T) {
	const schedule = `  - name: delivery-health
    namespace: homelab:factory
    ceiling: typo
    minInterval: 3h
    cooldown: 72h
    perRun: 2
    issueTitle: Check delivery health
    instructions: Verify the finding before changing the connector.
`
	const key = "plannerSchedules:\n"
	f, err := Parse([]byte(sample + key + schedule))
	if err != nil {
		t.Fatal(err)
	}
	if got := f.PlannerSchedules; len(got) != 1 || got[0].MinInterval != 3*time.Hour ||
		got[0].Cooldown != 72*time.Hour || got[0].EffectiveCeiling() != "backlog" {
		t.Fatalf("planner schedules = %+v", got)
	}
	for _, input := range []string{
		schedule + schedule,
		strings.Replace(schedule, "homelab:factory", "homelab", 1),
		strings.Replace(schedule, "3h", "0s", 1),
		strings.Replace(schedule, "perRun: 2", "perRun: 6", 1),
		schedule + "    privilege: admin\n",
	} {
		if _, err := Parse([]byte(sample + key + input)); err == nil {
			t.Fatalf("invalid planner schedule accepted: %s", input)
		}
	}
}

func TestParsePlannerRuntime(t *testing.T) {
	const planner = `planner:
  agentKey: homelab-planner
  apiKeyFile: /keys/planner
  kagentNamespace: factory-r-homelab-planner
  kagentAgent: homelab-planner
plannerTracked:
  - fingerprint: homelab:delivery:ci:flaky
    issue: HOME-4
`
	f, err := Parse([]byte(sample + planner))
	if err != nil {
		t.Fatal(err)
	}
	if f.Planner == nil || f.Planner.RunTimeout != Duration(DefaultPlannerRunTimeout) || len(f.PlannerTracked) != 1 {
		t.Fatalf("planner = %+v, tracked = %+v", f.Planner, f.PlannerTracked)
	}
	if got, _ := f.KeyFiles().Key("homelab-planner"); got != "" {
		t.Fatalf("unexpected key %q", got)
	}
	if f.KeyFiles()["homelab-planner"] != "/keys/planner" {
		t.Fatal("planner key file missing from KeyFiles")
	}
	for name, input := range map[string]string{
		"no namespace":    strings.Replace(planner, "kagentNamespace: factory-r-homelab-planner\n", "", 1),
		"short timeout":   planner + "  runTimeout: 10s\n",
		"coordinator key": strings.Replace(planner, "homelab-planner", "factory-coordinator", 1),
		"bad fingerprint": strings.Replace(planner, "homelab:delivery:ci:flaky", "homelab", 1),
		"bad issue":       strings.Replace(planner, "HOME-4", "four", 1),
		"unknown key":     planner + "  extra: 1\n",
	} {
		if _, err := Parse([]byte(sample + input)); err == nil {
			t.Errorf("%s: invalid planner config accepted", name)
		}
	}
	// A coding agent cannot also be the planner agent: its claims would run
	// as coding work.
	both := strings.Replace(sample, "key: coder", "key: homelab-planner", 1) + planner
	if _, err := Parse([]byte(both)); err == nil {
		t.Error("planner agent accepted as a coding agent")
	}
}

func TestParsePlannerAgents(t *testing.T) {
	const runtime = `planner:
  agentKey: homelab-planner
  apiKeyFile: /keys/planner
  kagentNamespace: factory-r-homelab-planner
  kagentAgent: homelab-planner
`
	const agents = `  agents:
    fable:
      kagentNamespace: factory-fable
      kagentAgent: fable
`
	const schedule = `plannerSchedules:
  - name: fable-reliability
    namespace: homelab:fable
    minInterval: 144h
    cooldown: 720h
    perRun: 5
    issueTitle: Check a reliability finding
    instructions: Verify the finding on main.
    inputs: [reliability-evidence]
    reproGate: true
`
	// Without agents, the planner block and its schedules parse as before.
	f, err := Parse([]byte(sample + runtime + schedule))
	if err != nil {
		t.Fatal(err)
	}
	if f.Planner.Agents != nil || f.PlannerSchedules[0].Agent != "" || !f.PlannerSchedules[0].ReproGate {
		t.Fatalf("planner = %+v, schedules = %+v", f.Planner, f.PlannerSchedules)
	}
	f, err = Parse([]byte(sample + runtime + agents + schedule + "    agent: fable\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Planner.Agents["fable"]; got != (PlannerAgent{KagentNamespace: "factory-fable", KagentAgent: "fable"}) || f.PlannerSchedules[0].Agent != "fable" {
		t.Fatalf("agents = %+v, schedules = %+v", f.Planner.Agents, f.PlannerSchedules)
	}
	for name, input := range map[string]string{
		"unknown agent":        runtime + agents + schedule + "    agent: mythos\n",
		"agent with no map":    runtime + schedule + "    agent: fable\n",
		"agent of wrong case":  runtime + agents + schedule + "    agent: Fable\n",
		"agent no namespace":   runtime + strings.Replace(agents, "      kagentNamespace: factory-fable\n", "", 1) + schedule,
		"agent no name":        runtime + strings.Replace(agents, "      kagentAgent: fable\n", "", 1) + schedule,
		"agent key shape":      runtime + strings.Replace(agents, "    fable:", "    Fable/x:", 1) + schedule,
		"agent unknown field":  runtime + agents + "      model: claude\n" + schedule,
		"gate of another type": runtime + strings.Replace(schedule, "reproGate: true", "reproGate: strict", 1),
		"unknown input":        runtime + strings.Replace(schedule, "reliability-evidence", "reliability", 1),
	} {
		if _, err := Parse([]byte(sample + input)); err == nil {
			t.Errorf("%s: invalid planner config accepted", name)
		}
	}
	// With the runtime off no schedule runs, so the chart's rendering of a
	// schedule that names an agent still parses.
	if _, err := Parse([]byte(sample + schedule + "    agent: fable\n")); err != nil {
		t.Fatalf("schedule with an agent and no planner block: %v", err)
	}
}

func TestParseDrainAgent(t *testing.T) {
	drain := strings.Replace(sample, "agents:\n  - key: coder\n", "agents:\n  - key: retired\n    apiKeyFile: /keys/retired\n    drain: true\n  - key: coder\n", 1)
	f, err := Parse([]byte(drain))
	if err != nil {
		t.Fatal(err)
	}
	if !f.Agents[0].Drain || f.Agents[1].Drain {
		t.Fatalf("agents = %+v, want only retired draining", f.Agents)
	}
	if _, ok := f.KeyFiles()["retired"]; !ok {
		t.Fatal("drain agent has no key file")
	}
	bound := strings.Replace(drain, "agents: [coder]", "agents: [coder, retired]", 1)
	if _, err := Parse([]byte(bound)); err == nil || !strings.Contains(err.Error(), "drain agent") {
		t.Fatalf("binding a drain agent: err = %v", err)
	}
}

func TestParseRecoveryAutoAttest(t *testing.T) {
	const good = `
recoveryAutoAttest:
  prometheusURL: http://prometheus.prometheus.svc:9090
  tries: 5
  interval: 5m
`
	f, err := Parse([]byte(sample + good))
	if err != nil {
		t.Fatal(err)
	}
	if a := f.RecoveryAutoAttest; a == nil || a.Tries != 5 || a.Interval != Duration(5*time.Minute) {
		t.Fatalf("recoveryAutoAttest = %+v", a)
	}
	for _, bad := range []string{
		strings.Replace(good, "http://prometheus.prometheus.svc:9090", "https://prometheus.example.com", 1),
		strings.Replace(good, "tries: 5", "tries: 0", 1),
		strings.Replace(good, "interval: 5m", "interval: 10s", 1),
	} {
		if _, err := Parse([]byte(sample + bad)); err == nil {
			t.Errorf("accepted:\n%s", bad)
		}
	}
}

func TestParseHoldArbiter(t *testing.T) {
	const good = `
holdArbiter:
  kagentNamespace: factory-arbiter
  kagentAgent: arbiter
  timeout: 15m
`
	f, err := Parse([]byte(sample + good))
	if err != nil {
		t.Fatal(err)
	}
	if a := f.HoldArbiter; a == nil || a.KagentNamespace != "factory-arbiter" || a.KagentAgent != "arbiter" || a.Timeout != Duration(15*time.Minute) {
		t.Fatalf("holdArbiter = %+v", a)
	}
	if f, err := Parse([]byte(sample)); err != nil || f.HoldArbiter != nil {
		t.Fatalf("no holdArbiter key = %+v, %v", f.HoldArbiter, err)
	}
	for _, bad := range []string{
		strings.Replace(good, "kagentNamespace: factory-arbiter", "kagentNamespace: Factory_Arbiter", 1),
		strings.Replace(good, "  kagentAgent: arbiter\n", "", 1),
		strings.Replace(good, "timeout: 15m", "timeout: 10s", 1),
		strings.Replace(good, "timeout: 15m", "timeout: 3h", 1),
		good + "  maxInFlight: 11\n",
		good + "  maxInFlight: -1\n",
	} {
		if _, err := Parse([]byte(sample + bad)); err == nil {
			t.Errorf("accepted:\n%s", bad)
		}
	}
}

func FuzzParse(f *testing.F) {
	const minimal = "coordinator: {key: c, apiKeyFile: /c}\n"
	const plannerStart = minimal + "planner: {agentKey: p, apiKeyFile: /p, kagentNamespace: ns, kagentAgent: p, agents: {"
	const runtime = "{kagentNamespace: ns, kagentAgent: a}"
	const plannerAgents = plannerStart + "a: " + runtime + "}}"
	const nullAgent = plannerStart + "null: " + runtime + "}}"
	const duplicateNames = "&name a: &runtime " + runtime + ", *name : *runtime"
	const shadowedMerge = "coordinator: {key: c, apiKeyFile: /c, <<: {key: {}}}"
	// Snapshot of config.yaml from the factory-connector ConfigMap rendered with deploy/values.yaml.
	deploy, err := os.ReadFile("testdata/deploy.yaml")
	if err != nil {
		f.Fatal(err)
	}
	for _, seed := range []struct {
		input string
		valid bool
	}{
		{minimal, true},
		{plannerAgents, true},
		{plannerStart + duplicateNames + "}}", false},
		{plannerStart + "<<: {" + duplicateNames + "}}}", false},
		{plannerStart + "&name a: " + runtime + ", b: {kagentNamespace: ns, kagentAgent: *name}}}", true},
		{shadowedMerge, true},
		{minimal + "<<: [{coordinator: {key: other}}]", true},
		{minimal + "<<: [{coordinator: {typo: other}}]", false},
		{strings.Replace(shadowedMerge, "key: {}", "key: {typo: x}", 1), false},
		{nullAgent, true},
		{plannerStart + "null: {typo: a}}}", false},
		{plannerStart + "null: {kagentAgent: a, kagentAgent: b}}}", false},
		{"!!merge " + minimal, true},
		{string(deploy), true},
		{sample, true},
		{minimal + "unknown: true", false},
		{minimal + "coordinator: {}", false},
		{minimal + "agents: wrong", false},
		{minimal + "agents: " + strings.Repeat("[", 64) + "0" + strings.Repeat("]", 64), false},
		{"coordinator: &agent {key: c, apiKeyFile: /c}\nagents: [*agent]\n", true},
		{minimal + "---\nunknown: true", false},
		{minimal + "buildbuddy: {}", false},
		{minimal + "planner: {agentKey: p, apiKeyFile: /p, kagentNamespace: ns, kagentAgent: p, agents: {a: {}, b: {}}}", false},
	} {
		_, err := Parse([]byte(seed.input))
		if (err == nil) != seed.valid {
			f.Fatalf("unexpected seed result: %v", err)
		}
		f.Add([]byte(seed.input), uint32(0))
		if seed.valid {
			// Exercise a nested mapping during ordinary seed-only test runs.
			f.Add([]byte(seed.input), uint32(1))
		}
	}
	// Select the name-keyed map and its schema-defined entry in seed-only runs.
	f.Add([]byte(plannerAgents), uint32(3))
	f.Add([]byte(plannerAgents), uint32(4))
	f.Add([]byte(shadowedMerge), uint32(3))
	f.Add([]byte(nullAgent), uint32(4))
	f.Fuzz(func(t *testing.T, input []byte, selector uint32) {
		// An escaping panic fails the fuzz case and preserves its input.
		got, err := Parse(input)
		again, err2 := Parse(input)
		if fmt.Sprint(err) != fmt.Sprint(err2) || !reflect.DeepEqual(got, again) {
			t.Fatal("inconsistent parse results")
		}
		if err != nil {
			if got != nil {
				t.Fatal("error returned a partial config")
			}
			return
		}
		if got == nil {
			t.Fatal("success returned nil")
		}
		if err := got.validateAndDefault(); err != nil || !reflect.DeepEqual(got, again) {
			t.Fatalf("revalidation changed config or failed: %v", err)
		}

		var doc yaml.Node
		if err := yaml.Unmarshal(input, &doc); err != nil {
			t.Fatal(err)
		}
		type mapping struct {
			node        *yaml.Node
			namedAgents bool
		}
		var mappings []mapping
		var visit func(*yaml.Node, string)
		visit = func(n *yaml.Node, path string) {
			if n.Kind == yaml.MappingNode {
				mappings = append(mappings, mapping{n, path == "/planner/agents"})
				for i := 0; i < len(n.Content); i += 2 {
					key := n.Content[i]
					if key.Kind == yaml.AliasNode {
						key = key.Alias
					}
					if isMergeKey(n.Content[i]) {
						visit(n.Content[i+1], path)
						continue
					}
					var name string
					if err := key.Decode(&name); err != nil {
						t.Fatal(err)
					}
					visit(n.Content[i+1], path+"/"+name)
				}
				return
			}
			for _, child := range n.Content {
				visit(child, path)
			}
		}
		visit(&doc, "")
		target := mappings[int(uint64(selector)%uint64(len(mappings)))]
		m := target.node
		original := m.Content
		reject := func(key, value *yaml.Node) {
			m.Content = append(original, key, value)
			mutated, err := yaml.Marshal(&doc)
			if err != nil {
				t.Fatal(err)
			}
			if cfg, err := Parse(mutated); err == nil || cfg != nil {
				t.Fatal("invalid mapping accepted")
			}
		}
		if !target.namedAgents {
			reject(&yaml.Node{Kind: yaml.ScalarNode, Value: "__unknown_field"}, &yaml.Node{Kind: yaml.ScalarNode, Value: "x"})
		}
		if len(original) > 0 {
			reject(original[0], original[1])
			const anchor = "fuzzDuplicateKey"
			key := original[0]
			if key.Kind == yaml.ScalarNode && key.Anchor == "" && !strings.Contains(string(input), anchor) {
				key.Anchor = anchor
				reject(&yaml.Node{Kind: yaml.AliasNode, Value: anchor, Alias: key}, original[1])
			}
		}
	})
}

func TestParseBindingIdentityCollisions(t *testing.T) {
	_, binding, ok := strings.Cut(sample, "bindings:\n")
	if !ok {
		t.Fatal("sample has no bindings")
	}
	for _, tc := range []struct {
		name, owner, project, wantError string
	}{
		{"second", "another-owner", "OTHER", ""},
		{"homelab", "another-owner", "OTHER", "duplicate binding name or repository"},
		{"second", "jomcgi-org", "OTHER", "duplicate binding name or repository"},
		{"second", "another-owner", "HL", "project HL has two bindings"},
	} {
		t.Run(tc.name+"/"+tc.owner+"/"+tc.project, func(t *testing.T) {
			second := strings.NewReplacer("name: homelab", "name: "+tc.name, "owner: jomcgi-org", "owner: "+tc.owner, "itsaplanProject: HL", "itsaplanProject: "+tc.project).Replace(binding)
			cfg, err := Parse([]byte(sample + second))
			if tc.wantError == "" {
				if err != nil || len(cfg.Bindings) != 2 {
					t.Fatalf("expected both bindings, got %v, %v", cfg, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantError) || cfg != nil {
				t.Fatalf("Parse returned %v, %v; want nil and %q", cfg, err, tc.wantError)
			}
		})
	}
}

func TestParseNestedCheckFields(t *testing.T) {
	for _, tc := range []struct{ field, wantError string }{
		{"requiredChecks: [{name: ci, appId: 1, appID: 2}]", `unknown field "appID"`},
		{"reviewerCheck: {name: review, <<: {appID: 2}}", `unknown field "appID"`},
		{"reviewerCheck: {name: review, appId: 1, statusCreator: bot}", "exactly one"},
		{"requiredChecks: [{appId: 1}]", "needs a name"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			cfg, err := Parse([]byte(sample + "    " + tc.field + "\n"))
			if cfg != nil || err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("Parse returned %v, %v; want nil and %q", cfg, err, tc.wantError)
			}
		})
	}
}

func TestParseEngineeringRetryBounds(t *testing.T) {
	for _, n := range []int64{-1, 0, 2147483647, 2147483648} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			cfg, err := Parse([]byte(sample + fmt.Sprintf("    maxEngineeringRetries: %d\n", n)))
			if n < 0 || n > 2147483647 {
				if err == nil || cfg != nil {
					t.Fatalf("accepted out-of-range retry limit %d", n)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.Bindings[0].MaxEngineeringRetries; got == nil || int64(*got) != n {
				t.Errorf("retry limit did not retain %d", n)
			}
		})
	}
}
