// invariant: HOME-278-1

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const sample = `
brokerURL: http://factory-broker.factory.svc.cluster.local:8081/
kagentURL: http://kagent-controller.kagent.svc.cluster.local:8083
appId: 5758326
bindings:
  - name: homelab
    owner: jomcgi-org
    repo: homelab
    baseBranch: main
    kagentNamespace: factory-review
    kagentAgent: reviewer
    runtime: {model: test-model, reasoningEffort: high, arm: control}
    requiredChecks:
      - name: pr-checks
        statusCreator: buildbuddy-io[bot]
`

func TestParseAppliesDefaults(t *testing.T) {
	c, err := Parse([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	if c.BrokerURL != "http://factory-broker.factory.svc.cluster.local:8081" || c.GitHubURL != "https://api.github.com" ||
		c.BrokerTokenFile != "/var/run/secrets/factory-broker/token" || c.KagentTokenFile != "/var/run/secrets/kagent/token" ||
		c.MetricsAddr != ":9090" {
		t.Fatalf("endpoints = %+v", c)
	}
	if c.CheckName != "factory review" || c.Concurrency != 2 || c.CommentAuthor != "" {
		t.Fatalf("check %q, concurrency %d, comment author %q", c.CheckName, c.Concurrency, c.CommentAuthor)
	}
	c, err = Parse([]byte(sample + "commentAuthor: ' jomcgi-factory-review[bot] '\n"))
	if err != nil || c.CommentAuthor != "jomcgi-factory-review[bot]" {
		t.Fatalf("comment author = %q, %v", c.CommentAuthor, err)
	}
	if c.ReuseUnchangedTree {
		t.Fatal("reuse of an unchanged tree is on by default")
	}
	if on, err := Parse([]byte(sample + "reuseUnchangedTree: true\n")); err != nil || !on.ReuseUnchangedTree {
		t.Fatalf("reuseUnchangedTree = %+v, %v", on.ReuseUnchangedTree, err)
	}
	iv := c.Intervals
	if time.Duration(iv.Poll) != 30*time.Second || time.Duration(iv.TaskPoll) != 15*time.Second ||
		time.Duration(iv.Reissue) != 15*time.Second || time.Duration(iv.Timeout) != 45*time.Minute ||
		time.Duration(iv.RetryBackoff) != 5*time.Minute {
		t.Fatalf("intervals = %+v", iv)
	}
	b := c.Bindings[0]
	if strings.Join(b.TrustedItsaplanAuthors, ",") != "joe,joesessions" || b.BranchPrefix != "factory/" {
		t.Fatalf("issue defaults = %+v", b)
	}
	if len(b.SkipLabels) != 0 || b.RequiredChecks[0].StatusCreator != "buildbuddy-io[bot]" {
		t.Fatalf("binding = %+v", b)
	}
	gated := "REVIEW.md,**/REVIEW.md,.github/CODEOWNERS,projects/factory/reviewer/config/**," +
		"projects/factory/reviewer/review/report.go,projects/factory/reviewer/review/gate.go," +
		"projects/factory/reviewer/review/rules.go,projects/factory/reviewer/review/issues.go,projects/factory/broker/config/**," +
		"projects/factory/reviewer/review/verdict.go," +
		"projects/factory/reviewer/review/verdict_boundary_test.go,projects/factory/chart/gate/**," +
		".bazelrc,.bazelignore,bazel/tools/pytest/**," +
		"projects/factory/reviewer/review/authorapproved.go," +
		"projects/factory/reviewer/cmd/**,buildbuddy.yaml," +
		"bazel/tools/ci/local-affected-test.sh,bazel/tools/ci/affected-targets.sh," +
		"bazel/tools/ci/ratchets.sh,AGENTS.md,renovate.json," +
		"projects/factory/connector/holdruling/**,projects/factory/connector/dispatch/hold_arbiter.go," +
		"projects/factory/reviewer/review/hold_ruling.go"
	if strings.Join(b.EnqueueAuthors, ",") != "jomcgi" || strings.Join(b.HumanGatePaths, ",") != gated ||
		strings.Join(b.HumanGateLabels, ",") != "human,needs-human" || strings.Join(b.HumanApprovers, ",") != "jomcgi" ||
		strings.Join(b.TrustedCommenters, ",") != "jomcgi" || strings.Join(b.ContextDocs, ",") != "AGENTS.md,docs/agents/reference.md" ||
		b.MaxDiffLines != 2500 || b.MaxDiffFiles != 150 || len(b.GeneratedPaths) == 0 {
		t.Fatalf("binding defaults = %+v", b)
	}
}

func TestParseKeepsExplicitEmptyLists(t *testing.T) {
	c, err := Parse([]byte(sample + "    humanGateLabels: []\n    enqueueAuthors: []\n    maxDiffLines: 10\nruleIds: [nil-deref]\n"))
	if err != nil {
		t.Fatal(err)
	}
	b := c.Bindings[0]
	if b.HumanGateLabels == nil || len(b.HumanGateLabels) != 0 || len(b.EnqueueAuthors) != 0 || b.MaxDiffLines != 10 || c.RuleIDs[0] != "nil-deref" {
		t.Fatalf("binding = %+v", b)
	}
}

func TestParseRejectsInvalidFiles(t *testing.T) {
	for name, file := range map[string]string{
		"unknown field":       sample + "extra: true\n",
		"unknown binding key": strings.Replace(sample, "    repo: homelab\n", "    repo: homelab\n    authors: [jomcgi]\n", 1),
		"no app id":           strings.Replace(sample, "appId: 5758326\n", "", 1),
		"no broker":           strings.Replace(sample, "brokerURL: http://factory-broker.factory.svc.cluster.local:8081/\n", "", 1),
		"no repo":             strings.Replace(sample, "    repo: homelab\n", "", 1),
		"no agent":            strings.Replace(sample, "    kagentAgent: reviewer\n", "", 1),
		"check with both":     strings.Replace(sample, "statusCreator: buildbuddy-io[bot]", "statusCreator: x\n        appId: 1", 1),
		"check with neither":  strings.Replace(sample, "        statusCreator: buildbuddy-io[bot]\n", "", 1),
		"review as required":  strings.Replace(sample, "name: pr-checks", "name: factory review", 1),
		"negative interval":   sample + "intervals:\n  poll: -1s\n",
		"bad duration":        sample + "intervals:\n  timeout: soon\n",
		"no bindings":         strings.Split(sample, "bindings:")[0],
		"duplicate binding":   sample + strings.SplitN(sample, "bindings:\n", 2)[1],
		"bad glob":            sample + "    humanGatePaths: [\"[\"]\n",
		"gate, no approvers":  sample + "    humanApprovers: []\n",
		"negative budget":     sample + "    maxDiffFiles: -1\n",
		"bad comment author":  sample + "commentAuthor: some one\n",
	} {
		if _, err := Parse([]byte(file)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestLoadReadsTheNamedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(sample+"concurrency: 3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(func(k string) string {
		if k == "FACTORY_REVIEWER_CONFIG" {
			return path
		}
		return ""
	})
	if err != nil || c.Concurrency != 3 {
		t.Fatalf("load = %+v, %v", c, err)
	}
}

func TestItsaplanConfiguration(t *testing.T) {
	withIssue := sample + "    itsaplanProject: HOME\n    trustedItsaplanAuthors: []\n    branchPrefix: delivery/\n"
	if _, err := Parse([]byte(withIssue)); err == nil {
		t.Fatal("issue binding accepted without API")
	}
	c, err := Parse([]byte(withIssue + "itsaplanURL: http://itsaplan:3000/\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.ItsaplanURL != "http://itsaplan:3000" || c.ItsaplanKeyFile != "/var/run/secrets/itsaplan/apiKey" || len(c.Bindings[0].TrustedItsaplanAuthors) != 0 || c.Bindings[0].BranchPrefix != "delivery/" {
		t.Fatalf("issue config = %+v", c)
	}
}

func TestSemgrepConfig(t *testing.T) {
	c, err := Parse([]byte(sample))
	if err != nil || c.Semgrep != nil {
		t.Fatalf("unset must be off: %+v, %v", c, err)
	}
	for _, tc := range []struct {
		value string
		valid bool
		wait  time.Duration
	}{
		{"{appId: 4746654, checkName: semgrep-cloud-platform/scan}", true, 10 * time.Minute},
		{"{appId: 4746654, checkName: semgrep-cloud-platform/scan, wait: 2m}", true, 2 * time.Minute},
		{"{}", false, 0},
		{"{appId: 4746654}", false, 0},
		{"{appId: -1, checkName: scan}", false, 0},
		{"{appId: 4746654, checkName: scan, wait: -1m}", false, 0},
		{"{appId: 4746654, checkName: scan, tokenFile: secret}", false, 0},
	} {
		c, err := Parse([]byte(sample + "semgrep: " + tc.value + "\n"))
		if (err == nil) != tc.valid {
			t.Fatalf("%s: %v", tc.value, err)
		}
		if tc.valid && time.Duration(c.Semgrep.Wait) != tc.wait {
			t.Fatalf("wait = %s", time.Duration(c.Semgrep.Wait))
		}
	}
}

func TestArbiterIsOffByDefaultAndTakesDefaults(t *testing.T) {
	c, err := Parse([]byte(sample))
	if err != nil || c.Arbiter != nil {
		t.Fatalf("arbiter = %+v, %v", c.Arbiter, err)
	}
	c, err = Parse([]byte(sample + "arbiter: {}\n"))
	if err != nil {
		t.Fatal(err)
	}
	a := c.Arbiter
	if a.Enabled || a.KagentNamespace != "factory-arbiter" || a.KagentAgent != "arbiter" ||
		time.Duration(a.Timeout) != 15*time.Minute || time.Duration(a.VetoWindow) != 24*time.Hour ||
		a.OverturnThreshold != 2 || a.OverturnWindow != 10 || len(a.ProposerLogins)+len(a.ProposerBranchPrefixes)+len(a.ProposerIssueAuthors) != 0 {
		t.Fatalf("arbiter defaults = %+v", a)
	}
	c, err = Parse([]byte(sample + `arbiter:
  enabled: true
  kagentNamespace: judges
  kagentAgent: second
  timeout: 5m
  vetoWindow: 48h
  overturnThreshold: 3
  overturnWindow: 20
  proposerLogins: ["fable[bot]"]
  proposerBranchPrefixes: [fable/]
  proposerIssueAuthors: [fable]
`))
	if err != nil {
		t.Fatal(err)
	}
	a = c.Arbiter
	if !a.Enabled || a.KagentNamespace != "judges" || a.KagentAgent != "second" || time.Duration(a.Timeout) != 5*time.Minute ||
		time.Duration(a.VetoWindow) != 48*time.Hour || a.OverturnThreshold != 3 || a.OverturnWindow != 20 ||
		strings.Join(a.ProposerLogins, ",") != "fable[bot]" || strings.Join(a.ProposerBranchPrefixes, ",") != "fable/" ||
		strings.Join(a.ProposerIssueAuthors, ",") != "fable" {
		t.Fatalf("arbiter = %+v", a)
	}
}

func TestArbiterRejectsBadSettings(t *testing.T) {
	for name, block := range map[string]string{
		"enabled with no proposer": "arbiter: {enabled: true}\n",
		"unknown key":              "arbiter: {enabled: true, veto: 24h}\n",
		"negative window":          "arbiter: {vetoWindow: -1h}\n",
		"negative timeout":         "arbiter: {timeout: -1m}\n",
		"threshold over window":    "arbiter: {overturnThreshold: 11}\n",
		"negative threshold":       "arbiter: {overturnThreshold: -1}\n",
		"empty proposer":           "arbiter: {proposerLogins: [\" \"]}\n",
		"the binding's own agent":  "arbiter: {kagentNamespace: factory-review, kagentAgent: reviewer}\n",
	} {
		if _, err := Parse([]byte(sample + block)); err == nil {
			t.Errorf("%s: accepted %q", name, block)
		}
	}
}

func TestQuotaProviderConfig(t *testing.T) {
	c, err := Parse([]byte(sample))
	if err != nil || c.QuotaProvider != "codex" || c.PauseOnQuotaWarning {
		t.Fatalf("defaults = provider %q pauseOnWarning %v err %v", c.QuotaProvider, c.PauseOnQuotaWarning, err)
	}
	c, err = Parse([]byte(sample + "quotaProvider: claude\npauseOnQuotaWarning: true\n"))
	if err != nil || c.QuotaProvider != "claude" || !c.PauseOnQuotaWarning {
		t.Fatalf("claude = provider %q pauseOnWarning %v err %v", c.QuotaProvider, c.PauseOnQuotaWarning, err)
	}
	if _, err := Parse([]byte(sample + "quotaProvider: other\n")); err == nil {
		t.Fatal("accepted invalid quotaProvider")
	}
}

func TestParseValidationBoundaries(t *testing.T) {
	_, binding, _ := strings.Cut(sample, "bindings:\n")
	other := strings.Replace(binding, "name: homelab", "name: other", 1)
	for _, tc := range []struct {
		name, file, wantError string
	}{
		{"missing owner", strings.Replace(sample, "    owner: jomcgi-org\n", "", 1), "binding 0: owner is required"},
		{"missing namespace", strings.Replace(sample, "    kagentNamespace: factory-review\n", "", 1), "binding 0: kagentNamespace is required"},
		{"unitless retry", sample + "intervals: {retryBackoff: 15}", "missing unit"},
		{"negative reissue", sample + "intervals: {reissue: -1ns}", "intervals must be positive"},
		{"duplicate name across branches", sample + strings.Replace(binding, "baseBranch: main", "baseBranch: next", 1), "duplicate binding \"homelab\""},
		{"duplicate target across names", sample + strings.Replace(other, "repo: homelab", "repo: HomeLab", 1), "is bound twice"},
		{"distinct branches", sample + strings.Replace(other, "baseBranch: main", "baseBranch: next", 1), ""},
		{"one veto in one decision", sample + "arbiter: {overturnThreshold: 1, overturnWindow: 1}", ""},
		{"two vetoes in one decision", sample + "arbiter: {overturnThreshold: 2, overturnWindow: 1}", "arbiter.overturnThreshold"},
		{"minimum diff budgets", sample + "    maxDiffLines: 1\n    maxDiffFiles: 1", ""},
		{"negative line budget", sample + "    maxDiffLines: -1", "diff budgets must be positive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.file))
			if tc.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("Parse error = %v, want %q", err, tc.wantError)
			}
		})
	}
}
