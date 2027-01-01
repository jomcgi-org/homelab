// invariant: HOME-278-1

package roles_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/reviewer/config/gatetest"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
)

func TestAllSixRolesNamespacesAndKinds(t *testing.T) {
	all := roles.AllRoles()
	if len(all) != 6 {
		t.Fatalf("expected 6 roles, got %d", len(all))
	}
	wantNS := map[roles.Role]string{
		roles.RoleAuthorRunner:   roles.NamespaceFactory,
		roles.RoleReviewerRunner: roles.NamespaceFactory,
		roles.RoleAuthorApply:    roles.NamespaceFactory,
		roles.RoleReviewApply:    roles.NamespaceFactory,
		roles.RoleIntsecRunner:   roles.NamespaceFactoryIntsec,
		roles.RoleIntsecApply:    roles.NamespaceFactoryIntsec,
	}
	for _, r := range all {
		parsed, err := roles.Parse(string(r))
		if err != nil || parsed != r {
			t.Errorf("Parse(%q) = (%q, %v)", r, parsed, err)
		}
		if got := r.DefaultNamespace(); got != wantNS[r] {
			t.Errorf("%s DefaultNamespace() = %q, want %q", r, got, wantNS[r])
		}
		if r.IsRunner() == r.IsApply() {
			t.Errorf("%s must be exclusively runner or apply", r)
		}
	}
	if _, err := roles.Parse("unknown-role"); err == nil {
		t.Error("expected error for unknown role")
	}
}

func TestConfigLoadAndValidate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "worker.yaml")
	content := `
role: intsec-runner
buildId: v2-test-1
useBuildIdForVersioning: true
temporalAddress: 127.0.0.1:7233
censusTargets:
  - atespace: factory-intsec
    poolNamespace: factory-intsec
    pool: intsec-systrap
    spare: 0
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := roles.LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if err := cfg.NormalizeAndValidate(); err != nil {
		t.Fatalf("NormalizeAndValidate: %v", err)
	}
	if cfg.Namespace != roles.NamespaceFactoryIntsec {
		t.Errorf("Namespace = %q, want %q", cfg.Namespace, roles.NamespaceFactoryIntsec)
	}
	if cfg.TaskQueue != "intsec-runner" {
		t.Errorf("TaskQueue = %q, want intsec-runner", cfg.TaskQueue)
	}
}

func TestReviewApplyConfigFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "review-apply.yaml")
	content := `
role: review-apply
temporalAddress: 127.0.0.1:7233
reviewBrokerUrl: https://review-broker.example.test
reviewBrokerTokenFile: /var/run/secrets/review-broker/token
githubApiBaseUrl: https://api.github.com
modelVerifierUrl: http://127.0.0.1:8085/verify
reviewShadowMode: true
reviewQuotaPauseEnabled: true
reviewFullCheckout: true
reviewCandidateCIEnabled: true
reviewResidentEnabled: true
reviewResidentPool: reviewer-v2-systrap
reviewResidentTemplate: reviewer-v2-systrap-claude
reviewCheckName: factory review
reviewerTemplate: reviewer-v2-systrap-r4
reviewerAtespace: factory-r-homelab
reviewerPool: reviewer-v2-systrap
reviewerModel: gpt-5.4
reviewerCli: codex
semgrepApiKeyFile: /var/run/secrets/semgrep/api-key
semgrepCheckName: Semgrep
semgrepAppId: 12345
authorApproved: true
reviewBaseBranches: {o/r: release}
reviewAuthors: [maintainer]
skipLabels: [paused]
generatedPaths: ["**/generated/*"]
maxDiffLines: 40
maxDiffFiles: 3
requiredCheckAppId: 42
reviewAppId: 43
humanApprovers:
  - jomcgi
humanGatePaths:
  - "AGENTS.md"
  - "**/INVARIANTS.yaml"
humanGateLabels:
  - human
requiredChecks:
  - pr-checks
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := roles.LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if err := cfg.NormalizeAndValidate(); err != nil {
		t.Fatalf("NormalizeAndValidate: %v", err)
	}
	if cfg.TaskQueue != "review-apply" || cfg.Namespace != roles.NamespaceFactory {
		t.Fatalf("unexpected defaults: ns=%q tq=%q", cfg.Namespace, cfg.TaskQueue)
	}
	if !cfg.ReviewShadowMode || !cfg.ReviewQuotaPause || !cfg.ReviewFullCheckout || !cfg.ReviewCandidateCI || !cfg.AuthorApproved || cfg.ModelVerifierURL != "http://127.0.0.1:8085/verify" {
		t.Fatalf("review config fields not parsed: %+v", cfg)
	}
	if !cfg.ReviewResidentEnabled || cfg.ReviewResidentPool != "reviewer-v2-systrap" || cfg.ReviewResidentTemplate != "reviewer-v2-systrap-claude" {
		t.Fatalf("resident reviewer fields not parsed: %+v", cfg)
	}
	if cfg.ReviewBaseBranches["o/r"] != "release" || !slices.Equal(cfg.ReviewAuthors, []string{"maintainer"}) ||
		!slices.Equal(cfg.SkipLabels, []string{"paused"}) || !slices.Equal(cfg.GeneratedPaths, []string{"**/generated/*"}) ||
		cfg.MaxDiffLines != 40 || cfg.MaxDiffFiles != 3 || cfg.RequiredCheckAppID != 42 || cfg.ReviewAppID != 43 {
		t.Fatalf("review limits not parsed: %+v", cfg)
	}
	if cfg.SemgrepAppID != 12345 || len(cfg.HumanApprovers) != 1 || len(cfg.RequiredChecks) != 1 {
		t.Fatalf("review policy fields not parsed: %+v", cfg)
	}
	if cfg.ReviewerCLI != "codex" || cfg.ReviewerModel != "gpt-5.4" || cfg.ReviewerTemplate != "reviewer-v2-systrap-r4" || cfg.ReviewerAtespace != "factory-r-homelab" || cfg.ReviewerPool != "reviewer-v2-systrap" {
		t.Fatalf("reviewer runtime fields not parsed: %+v", cfg)
	}
	if !slices.Equal(cfg.HumanGatePaths, []string{"AGENTS.md", "**/INVARIANTS.yaml"}) {
		t.Fatalf("explicit HumanGatePaths overwritten: %v", cfg.HumanGatePaths)
	}
	if !slices.Equal(cfg.HumanGateLabels, []string{"human"}) {
		t.Fatalf("explicit HumanGateLabels overwritten: %v", cfg.HumanGateLabels)
	}
}

func TestPRChecksRequireHumanReview(t *testing.T) {
	policy := review.GatePolicy{HumanGatePaths: roles.DefaultHumanGatePaths}
	for _, p := range gatetest.PRCheckPaths(t, "../../../../..") {
		got := review.EvaluateHumanGates(policy, review.GateEvalInput{ChangedPaths: []string{p}})
		if !got.Needed {
			t.Errorf("default human gate misses %q", p)
		}
	}
}

func reviewConfig() roles.Config {
	return roles.Config{
		Role: roles.RoleReviewApply, TemporalAddress: "127.0.0.1:7233",
		ReviewBaseBranches: map[string]string{"o/r": "main"}, ReviewAuthors: []string{"maintainer"},
		MaxDiffLines: 40, MaxDiffFiles: 3, RequiredChecks: []string{"ci"}, RequiredCheckAppID: 42, ReviewAppID: 43,
	}
}

func TestReviewApplyRequiresLimits(t *testing.T) {
	for name, change := range map[string]func(*roles.Config){
		"missing binding":     func(c *roles.Config) { c.ReviewBaseBranches = nil },
		"missing base":        func(c *roles.Config) { c.ReviewBaseBranches["o/r"] = "" },
		"missing owner":       func(c *roles.Config) { c.ReviewBaseBranches["r"] = "main" },
		"empty author list":   func(c *roles.Config) { c.ReviewAuthors = []string{} },
		"empty login":         func(c *roles.Config) { c.ReviewAuthors = []string{" "} },
		"no line limit":       func(c *roles.Config) { c.MaxDiffLines = 0 },
		"negative file limit": func(c *roles.Config) { c.MaxDiffFiles = -1 },
		"bad glob":            func(c *roles.Config) { c.GeneratedPaths = []string{"**/["} },
		"no CI":               func(c *roles.Config) { c.RequiredChecks = nil },
		"empty check":         func(c *roles.Config) { c.RequiredChecks = []string{" "} },
		"no CI App":           func(c *roles.Config) { c.RequiredCheckAppID = 0 },
		"no reviewer App":     func(c *roles.Config) { c.ReviewAppID = 0 },
	} {
		c := reviewConfig()
		change(&c)
		if err := c.NormalizeAndValidate(); err == nil {
			t.Errorf("%s: review-apply accepted invalid limits", name)
		}
	}
}

func TestDefaultGateProtectsReviewApply(t *testing.T) {
	cfg := reviewConfig()
	if err := cfg.NormalizeAndValidate(); err != nil {
		t.Fatal(err)
	}
	policy := review.GatePolicy{HumanGatePaths: cfg.HumanGatePaths}
	for _, path := range []string{
		"projects/factory/v2/worker/roles/roles.go",
		"projects/factory/v2/worker/main.go",
		"projects/factory/v2/worker/review/activities.go",
		"projects/factory/v2/worker/review/basis.go",
		"projects/factory/v2/worker/review/policy.go",
		"projects/factory/v2/worker/review/rounds.go",
		"projects/factory/v2/worker/review/rules.go",
		"projects/factory/v2/worker/review/types.go",
		"projects/factory/v2/worker/review/verify.go",
		"projects/factory/chart/gate/gate_config.json",
		"projects/factory/chart/gate/gate_config_test.py",
		".github/workflows/pr-checks.yml",
		".github/actions/example/action.yml",
	} {
		gate := review.EvaluateHumanGates(policy, review.GateEvalInput{ChangedPaths: []string{path}})
		got := review.ComputeVerdict(review.VerdictInput{Gate: gate, RequiredChecksGreen: true})
		if got.Verdict != review.VerdictWaitingHumanGate || got.Conclusion != review.ConclusionFailure {
			t.Errorf("%s without approval: got %s (%s)", path, got.Verdict, got.Conclusion)
		}
	}
	prompt := review.GateEvalInput{ChangedPaths: []string{"projects/factory/v2/worker/review/prompt.go"}}
	if gate := review.EvaluateHumanGates(policy, prompt); gate.Needed {
		t.Errorf("a prompt change alone needs normal review: %+v", gate)
	}
}

func TestReviewApplyHumanGateDefaults(t *testing.T) {
	t.Run("populates default paths and labels when empty", func(t *testing.T) {
		cfg := reviewConfig()
		if err := cfg.NormalizeAndValidate(); err != nil {
			t.Fatalf("NormalizeAndValidate: %v", err)
		}

		wantPaths := []string{
			"AGENTS.md",
			"REVIEW.md",
			"**/REVIEW.md",
			".github/CODEOWNERS",
			".github/workflows/pr-checks.yml",
			".github/actions/**",
			"buildbuddy.yaml",
			"projects/factory/broker/config/**",
			"projects/factory/chart/gate/**",
			"projects/factory/v2/worker/review/policy.go",
			"projects/factory/v2/worker/review/verify.go",
			"projects/factory/v2/worker/review/activities.go",
			"projects/factory/v2/worker/review/rounds.go",
			"projects/factory/v2/worker/review/rules.go",
			"projects/factory/v2/worker/roles/**",
		}
		for _, p := range wantPaths {
			if !slices.Contains(cfg.HumanGatePaths, p) {
				t.Errorf("default HumanGatePaths missing %q", p)
			}
		}
		if !slices.Equal(cfg.HumanGatePaths, roles.DefaultHumanGatePaths) {
			t.Fatalf("HumanGatePaths = %v, want %v", cfg.HumanGatePaths, roles.DefaultHumanGatePaths)
		}
		if !slices.Equal(cfg.HumanGateLabels, []string{"human", "needs-human"}) {
			t.Fatalf("HumanGateLabels = %v, want [human needs-human]", cfg.HumanGateLabels)
		}

		// Verify fresh copies are returned so caller mutations do not affect package defaults.
		origPath0 := roles.DefaultHumanGatePaths[0]
		origLabel0 := roles.DefaultHumanGateLabels[0]
		cfg.HumanGatePaths[0] = "mutated"
		cfg.HumanGateLabels[0] = "mutated"
		if roles.DefaultHumanGatePaths[0] != origPath0 {
			t.Fatalf("mutating cfg.HumanGatePaths mutated DefaultHumanGatePaths")
		}
		if roles.DefaultHumanGateLabels[0] != origLabel0 {
			t.Fatalf("mutating cfg.HumanGateLabels mutated DefaultHumanGateLabels")
		}
	})

	t.Run("preserves non-empty explicit paths and labels verbatim", func(t *testing.T) {
		wantPaths := []string{"custom/path.go", "other/**"}
		wantLabels := []string{"custom-hold"}
		cfg := reviewConfig()
		cfg.HumanGatePaths, cfg.HumanGateLabels = slices.Clone(wantPaths), slices.Clone(wantLabels)
		if err := cfg.NormalizeAndValidate(); err != nil {
			t.Fatalf("NormalizeAndValidate: %v", err)
		}
		if !slices.Equal(cfg.HumanGatePaths, wantPaths) {
			t.Fatalf("HumanGatePaths = %v, want %v", cfg.HumanGatePaths, wantPaths)
		}
		if !slices.Equal(cfg.HumanGateLabels, wantLabels) {
			t.Fatalf("HumanGateLabels = %v, want %v", cfg.HumanGateLabels, wantLabels)
		}
	})

	t.Run("non-review-apply roles do not populate human gate defaults", func(t *testing.T) {
		for _, r := range roles.AllRoles() {
			if r == roles.RoleReviewApply {
				continue
			}
			cfg := roles.Config{
				Role:            r,
				TemporalAddress: "127.0.0.1:7233",
			}
			if err := cfg.NormalizeAndValidate(); err != nil {
				t.Fatalf("NormalizeAndValidate(%s): %v", r, err)
			}
			if len(cfg.HumanGatePaths) != 0 {
				t.Errorf("role %s unexpectedly populated HumanGatePaths: %v", r, cfg.HumanGatePaths)
			}
			if len(cfg.HumanGateLabels) != 0 {
				t.Errorf("role %s unexpectedly populated HumanGateLabels: %v", r, cfg.HumanGateLabels)
			}
		}
	})
}

func TestAuthorApplyAndScheduleConfigFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "author-apply.yaml")
	content := `
role: author-apply
temporalAddress: temporal-server.factory.svc:7233
artifactsUrl: http://factory-artifacts.factory.svc:8080
artifactsTokenFile: /var/run/artifacts/token
brokerUrl: http://factory-broker.factory.svc:8081
brokerTokenFile: /var/run/broker/token
githubApiBaseUrl: https://api.github.com
pushGuardUrl: https://factory-push-guard.factory-r-homelab.svc/jomcgi-org/homelab.git
pushGuardTlsCert: /run/podidentity.podcert.ate.dev/credential-bundle.pem
pushGuardTlsCa: /run/servicedns.podcert.ate.dev/trust-bundle.pem
itsaplanUrl: http://factory-itsaplan-api.factory.svc:3000
itsaplanKeyFile: /var/run/secrets/itsaplan/apiKey
authorBaseRepoDir: /var/lib/factory-author/base.git
reconcileSchedules: true
schedulesPaused: true
orphanAtespaces:
  - factory-r-homelab
  - pilot-systrap
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := roles.LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if err := cfg.NormalizeAndValidate(); err != nil {
		t.Fatalf("NormalizeAndValidate: %v", err)
	}
	if cfg.PushGuardTLSKey != cfg.PushGuardTLSCert {
		t.Fatalf("PushGuardTLSKey = %q, want defaulted to %q", cfg.PushGuardTLSKey, cfg.PushGuardTLSCert)
	}
	if cfg.ItsaplanURL != "http://factory-itsaplan-api.factory.svc:3000" || cfg.ItsaplanKeyFile != "/var/run/secrets/itsaplan/apiKey" {
		t.Fatalf("itsaplan fields not parsed: %+v", cfg)
	}
	if !cfg.ReconcileSchedules || !cfg.SchedulesPaused || len(cfg.OrphanAtespaces) != 2 {
		t.Fatalf("schedule fields not parsed: %+v", cfg)
	}

	// Reject direct github.com pushGuardUrl.
	bad := cfg
	bad.PushGuardURL = "https://github.com/jomcgi-org/homelab.git"
	if err := bad.NormalizeAndValidate(); err == nil {
		t.Fatal("expected error for github.com pushGuardUrl")
	}

	// Only author-apply asks for CI before the push, and it needs a token.
	attested := cfg
	attested.CIAttesterURL = "http://factory-ci-attester.factory.svc:8080"
	if err := attested.NormalizeAndValidate(); err == nil {
		t.Fatal("expected error for ciAttesterUrl without a token file")
	}
	attested.CIAttesterTokenFile = "/var/run/ci-attester/token"
	if err := attested.NormalizeAndValidate(); err != nil {
		t.Fatalf("ciAttesterUrl of author-apply: %v", err)
	}
	attested.Role, attested.TaskQueue = roles.RoleReviewApply, ""
	if err := attested.NormalizeAndValidate(); err == nil {
		t.Fatal("expected error for ciAttesterUrl of review-apply")
	}

	// Reject non-intsec role targeting factory-intsec namespace.
	cross := cfg
	cross.Namespace = roles.NamespaceFactoryIntsec
	if err := cross.NormalizeAndValidate(); err == nil {
		t.Fatal("expected error for author-apply targeting factory-intsec")
	}
}

func TestIntsecConfigIsolationValidation(t *testing.T) {
	cfg := roles.Config{
		Role:                      roles.RoleIntsecApply,
		TemporalAddress:           "temporal-server.factory.svc:7233",
		ArtifactsURL:              "http://factory-artifacts-intsec.factory.svc:8080",
		ItsaplanURL:               "http://factory-itsaplan-api.factory.svc:3000",
		IntsecItsaplanKeyFile:     "/var/run/secrets/itsaplan/apiKey",
		HomeFixItsaplanKeyFile:    "/var/run/secrets/itsaplan-fix/apiKey",
		IntsecSyncItsaplanKeyFile: "/var/run/secrets/itsaplan-sync/apiKey",
		DependabotReadTokenFile:   "/var/run/secrets/dependabot-read/token",
		DependabotTriageTokenFile: "/var/run/secrets/dependabot-triage/token",
	}
	if err := cfg.NormalizeAndValidate(); err != nil {
		t.Fatalf("NormalizeAndValidate valid intsec-apply: %v", err)
	}
	if cfg.Namespace != roles.NamespaceFactoryIntsec || cfg.IntsecBundleBucket != "factory-intsec-bundles" {
		t.Fatalf("unexpected intsec defaults: %+v", cfg)
	}
	if cfg.IntsecProject != "INTSEC" || cfg.HomeFixProject != "HOME" {
		t.Fatalf("unexpected intsec projects: %+v", cfg)
	}
	if cfg.IntsecAgentKey != "homelab-intsec" || cfg.HomeFixAgentKey != "homelab-intsec-fix" {
		t.Fatalf("unexpected intsec agent keys: %+v", cfg)
	}

	// Cross-namespace intsec worker rejected.
	badNS := cfg
	badNS.Namespace = roles.NamespaceFactory
	if err := badNS.NormalizeAndValidate(); err == nil {
		t.Fatal("expected error when intsec-apply targets factory namespace")
	}

	// Standard artifacts endpoint rejected on intsec worker.
	badArt := cfg
	badArt.ArtifactsURL = "http://factory-artifacts.factory.svc:8080"
	if err := badArt.NormalizeAndValidate(); err == nil {
		t.Fatal("expected error when intsec-apply targets standard factory-artifacts")
	}

	// Broker endpoint rejected on intsec worker.
	badBroker := cfg
	badBroker.BrokerURL = "http://factory-broker.factory.svc:8081"
	if err := badBroker.NormalizeAndValidate(); err == nil {
		t.Fatal("expected error when intsec-apply sets brokerUrl")
	}

	// Identical INTSEC and HOME agent keys rejected.
	sameKey := cfg
	sameKey.HomeFixAgentKey = sameKey.IntsecAgentKey
	if err := sameKey.NormalizeAndValidate(); err == nil {
		t.Fatal("expected error when intsecAgentKey == homeFixAgentKey")
	}
}

func TestIntsecSourceFieldsByRole(t *testing.T) {
	dir := t.TempDir()
	for _, field := range []struct {
		key, value string
		get        func(*roles.Config) string
	}{
		{"intsecSyncItsaplanKeyFile", "/keys/sync", func(c *roles.Config) string { return c.IntsecSyncItsaplanKeyFile }},
		{"semgrepApiKeyFile", "/keys/semgrep", func(c *roles.Config) string { return c.SemgrepAPIKeyFile }},
		{"semgrepDeployment", "homelab", func(c *roles.Config) string { return c.SemgrepDeployment }},
		{"dependabotReadTokenFile", "/tokens/read", func(c *roles.Config) string { return c.DependabotReadTokenFile }},
		{"dependabotTriageTokenFile", "/tokens/triage", func(c *roles.Config) string { return c.DependabotTriageTokenFile }},
		{"alertmanagerUrl", "https://alerts.example.test", func(c *roles.Config) string { return c.AlertmanagerURL }},
		{"intsecSyncStateDir", "/state", func(c *roles.Config) string { return c.IntsecSyncStateDir }},
	} {
		path := filepath.Join(dir, field.key+".yaml")
		if err := os.WriteFile(path, []byte(field.key+": "+field.value+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := roles.LoadConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := field.get(&cfg); got != field.value {
			t.Errorf("LoadConfig: %s = %q, want %q", field.key, got, field.value)
		}
		for _, role := range roles.AllRoles() {
			t.Run(string(role)+"/"+field.key, func(t *testing.T) {
				c := cfg
				if role == roles.RoleReviewApply && field.key == "semgrepApiKeyFile" {
					c = reviewConfig()
					c.SemgrepAPIKeyFile = cfg.SemgrepAPIKeyFile
				}
				c.Role = role
				c.TemporalAddress = "127.0.0.1:7233"
				allowed := role == roles.RoleIntsecApply || (role == roles.RoleReviewApply && field.key == "semgrepApiKeyFile")
				err := c.NormalizeAndValidate()
				if allowed && err != nil {
					t.Fatal(err)
				}
				if !allowed && (err == nil || !strings.Contains(err.Error(), field.key)) {
					t.Fatalf("got %v, want rejection of %s", err, field.key)
				}
			})
		}
	}
}

func TestIntsecApplyCredentialFiles(t *testing.T) {
	for name, cfg := range map[string]roles.Config{
		"INTSEC and HOME":  {IntsecItsaplanKeyFile: "/key", HomeFixItsaplanKeyFile: "/key"},
		"INTSEC and sync":  {IntsecItsaplanKeyFile: "/key", IntsecSyncItsaplanKeyFile: "/key"},
		"HOME and sync":    {HomeFixItsaplanKeyFile: "/key", IntsecSyncItsaplanKeyFile: "/key"},
		"read and triage":  {DependabotReadTokenFile: "/token", DependabotTriageTokenFile: "/token"},
		"equivalent paths": {DependabotReadTokenFile: "/keys/token", DependabotTriageTokenFile: " /keys/./token "},
	} {
		t.Run(name, func(t *testing.T) {
			cfg.Role = roles.RoleIntsecApply
			cfg.TemporalAddress = "127.0.0.1:7233"
			if err := cfg.NormalizeAndValidate(); err == nil {
				t.Fatal("expected rejection of a shared credential file")
			}
		})
	}
}

func TestSessionMeshConfigValidation(t *testing.T) {
	valid := roles.Config{
		Role:                 roles.RoleAuthorRunner,
		TemporalAddress:      "127.0.0.1:7233",
		SessionMeshActorHost: "session-mesh-session-mesh.session-mesh.svc.example.test",
		SessionMeshAtespaces: []string{" factory-r-homelab ", "factory-r-homelab-planner"},
	}
	if err := valid.NormalizeAndValidate(); err != nil {
		t.Fatalf("valid author-runner sessionMesh config rejected: %v", err)
	}
	if !slices.Equal(valid.SessionMeshAtespaces, []string{"factory-r-homelab", "factory-r-homelab-planner"}) {
		t.Fatalf("SessionMeshAtespaces = %v", valid.SessionMeshAtespaces)
	}

	// intsec-runner accepts sessionMesh ONLY when scoped strictly to factory-intsec
	// (RFC 1.1 §6 one-way security-audit write-down).
	intsecHostOnly := roles.Config{
		Role:                 roles.RoleIntsecRunner,
		TemporalAddress:      "127.0.0.1:7233",
		SessionMeshActorHost: "session-mesh-session-mesh.session-mesh.svc.example.test",
	}
	if err := intsecHostOnly.NormalizeAndValidate(); err == nil {
		t.Fatal("expected error when intsec-runner sets sessionMeshActorHost without factory-intsec allowlist")
	}
	intsecWrongSpace := intsecHostOnly
	intsecWrongSpace.SessionMeshAtespaces = []string{"factory-r-homelab"}
	if err := intsecWrongSpace.NormalizeAndValidate(); err == nil {
		t.Fatal("expected error when intsec-runner sets non-intsec sessionMeshAtespaces")
	}
	intsecValid := intsecHostOnly
	intsecValid.SessionMeshAtespaces = []string{" factory-intsec "}
	if err := intsecValid.NormalizeAndValidate(); err != nil {
		t.Fatalf("valid intsec-runner sessionMesh config rejected: %v", err)
	}
	if !slices.Equal(intsecValid.SessionMeshAtespaces, []string{"factory-intsec"}) {
		t.Fatalf("intsecValid.SessionMeshAtespaces = %v", intsecValid.SessionMeshAtespaces)
	}
	intsecApply := roles.Config{
		Role:                 roles.RoleIntsecApply,
		TemporalAddress:      "127.0.0.1:7233",
		SessionMeshActorHost: "session-mesh-session-mesh.session-mesh.svc.example.test",
		SessionMeshAtespaces: []string{"factory-intsec"},
	}
	if err := intsecApply.NormalizeAndValidate(); err == nil {
		t.Fatal("expected error when intsec-apply sets sessionMesh configuration")
	}

	// Non-intsec runners must still reject factory-intsec in sessionMeshAtespaces.
	badSpace := valid
	badSpace.SessionMeshAtespaces = []string{"factory-r-homelab", "factory-intsec"}
	if err := badSpace.NormalizeAndValidate(); err == nil {
		t.Fatal("expected error when sessionMeshAtespaces includes factory-intsec")
	}
}

func TestRemoteExecConfigValidation(t *testing.T) {
	config := func(change func(*roles.Config)) *roles.Config {
		cfg := &roles.Config{
			Role:                roles.RoleAuthorRunner,
			TemporalAddress:     "127.0.0.1:7233",
			RemoteExecActorHost: "factory-bazel-remote-ate-ci-runner.ate-system.svc.example.test",
			RemoteExecPort:      8080,
			RemoteExecAudience:  "factory-bazel-remote",
			RemoteExecAtespaces: []string{" factory-r-homelab ", "factory-r-homelab-factory-orchestrator"},
		}
		if change != nil {
			change(cfg)
		}
		return cfg
	}
	valid := config(nil)
	if err := valid.NormalizeAndValidate(); err != nil {
		t.Fatalf("valid remoteExec config rejected: %v", err)
	}
	if !slices.Equal(valid.RemoteExecAtespaces, []string{"factory-r-homelab", "factory-r-homelab-factory-orchestrator"}) {
		t.Fatalf("RemoteExecAtespaces = %v", valid.RemoteExecAtespaces)
	}
	for name, change := range map[string]func(*roles.Config){
		"no host":         func(c *roles.Config) { c.RemoteExecActorHost = "" },
		"no audience":     func(c *roles.Config) { c.RemoteExecAudience = " " },
		"port":            func(c *roles.Config) { c.RemoteExecPort = 65536 },
		"empty atespace":  func(c *roles.Config) { c.RemoteExecAtespaces = []string{" "} },
		"intsec space":    func(c *roles.Config) { c.RemoteExecAtespaces = []string{" factory-intsec "} },
		"evaluator space": func(c *roles.Config) { c.RemoteExecAtespaces = []string{" factory-r-homelab-evaluator "} },
		"replay evaluator space": func(c *roles.Config) {
			c.RemoteExecAtespaces = []string{" factory-r-homelab-replay-evaluator "}
		},
		"intsec-runner": func(c *roles.Config) { c.Role = roles.RoleIntsecRunner },
		"intsec-apply":  func(c *roles.Config) { c.Role = roles.RoleIntsecApply },
	} {
		if err := config(change).NormalizeAndValidate(); err == nil || !strings.Contains(err.Error(), "remoteExec") {
			t.Errorf("%s: err = %v, want a remoteExec error", name, err)
		}
	}
}

func TestFactoryRunConfigValidation(t *testing.T) {
	const host = "factory-run.factory.svc.example.test"
	for _, tc := range []struct {
		name string
		cfg  roles.Config
		ok   bool
	}{
		{"author-runner", roles.Config{Role: roles.RoleAuthorRunner, FactoryRunActorHost: host, FactoryRunAtespaces: []string{" factory-r-homelab "}}, true},
		{"empty atespace", roles.Config{Role: roles.RoleAuthorRunner, FactoryRunActorHost: host, FactoryRunAtespaces: []string{" "}}, false},
		{"intsec atespace", roles.Config{Role: roles.RoleAuthorRunner, FactoryRunActorHost: host, FactoryRunAtespaces: []string{"factory-intsec"}}, false},
		{"intsec-runner with a host", roles.Config{Role: roles.RoleIntsecRunner, FactoryRunActorHost: host}, false},
		{"intsec-runner with a list", roles.Config{Role: roles.RoleIntsecRunner, FactoryRunAtespaces: []string{"factory-intsec"}}, false},
		{"intsec-apply with a host", roles.Config{Role: roles.RoleIntsecApply, FactoryRunActorHost: host}, false},
	} {
		tc.cfg.TemporalAddress = "temporal.example.test:7233"
		err := tc.cfg.NormalizeAndValidate()
		if (err == nil) != tc.ok || !tc.ok && !strings.Contains(err.Error(), "factoryRun") {
			t.Errorf("%s: %v, want valid %v", tc.name, err, tc.ok)
		}
		if tc.ok && !slices.Equal(tc.cfg.FactoryRunAtespaces, []string{"factory-r-homelab"}) {
			t.Errorf("%s: atespaces = %q", tc.name, tc.cfg.FactoryRunAtespaces)
		}
	}
}

func TestFactoryObserveConfigValidation(t *testing.T) {
	const host = "factory-observe.factory-discord.svc.example.test"
	coder := []string{"factory-r-homelab"}
	for _, tc := range []struct {
		name string
		cfg  roles.Config
		ok   bool
	}{
		{"author-runner", roles.Config{Role: roles.RoleAuthorRunner, FactoryRunAtespaces: coder, FactoryObserveActorHost: host, FactoryObserveAtespaces: []string{" factory-r-homelab "}}, true},
		{"no host", roles.Config{Role: roles.RoleAuthorRunner, FactoryRunAtespaces: coder, FactoryObserveAtespaces: coder}, false},
		{"empty atespace", roles.Config{Role: roles.RoleAuthorRunner, FactoryRunAtespaces: coder, FactoryObserveActorHost: host, FactoryObserveAtespaces: []string{" "}}, false},
		{"not on the factory-run list", roles.Config{Role: roles.RoleAuthorRunner, FactoryObserveActorHost: host, FactoryObserveAtespaces: coder}, false},
		{"intsec atespace", roles.Config{Role: roles.RoleAuthorRunner, FactoryObserveActorHost: host, FactoryObserveAtespaces: []string{"factory-intsec"}}, false},
		{"evaluator atespace", roles.Config{Role: roles.RoleAuthorRunner, FactoryRunAtespaces: []string{"factory-r-homelab-evaluator"}, FactoryObserveActorHost: host, FactoryObserveAtespaces: []string{"factory-r-homelab-evaluator"}}, false},
		{"replay evaluator atespace", roles.Config{Role: roles.RoleAuthorRunner, FactoryRunAtespaces: []string{"factory-r-homelab-replay-evaluator"}, FactoryObserveActorHost: host, FactoryObserveAtespaces: []string{"factory-r-homelab-replay-evaluator"}}, false},
		{"intsec-runner with a host", roles.Config{Role: roles.RoleIntsecRunner, FactoryObserveActorHost: host}, false},
		{"intsec-runner with an audience", roles.Config{Role: roles.RoleIntsecRunner, FactoryObserveAudience: "factory-observe-repository"}, false},
		{"intsec-runner with a list", roles.Config{Role: roles.RoleIntsecRunner, FactoryObserveAtespaces: []string{"factory-intsec"}}, false},
		{"intsec-apply with a host", roles.Config{Role: roles.RoleIntsecApply, FactoryObserveActorHost: host}, false},
	} {
		tc.cfg.TemporalAddress = "temporal.example.test:7233"
		err := tc.cfg.NormalizeAndValidate()
		if (err == nil) != tc.ok || !tc.ok && !strings.Contains(err.Error(), "factoryObserve") {
			t.Errorf("%s: %v, want valid %v", tc.name, err, tc.ok)
		}
		if tc.ok && !slices.Equal(tc.cfg.FactoryObserveAtespaces, coder) {
			t.Errorf("%s: atespaces = %q", tc.name, tc.cfg.FactoryObserveAtespaces)
		}
	}
}
