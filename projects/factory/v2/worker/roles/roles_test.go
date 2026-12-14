package roles_test

import (
	"os"
	"path/filepath"
	"testing"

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
reviewCheckName: factory review
reviewerTemplate: reviewer-v2
reviewerAtespace: factory-r-homelab
reviewerPool: reviewer-v2
reviewerModel: gpt-5.4
reviewerCli: codex
semgrepApiKeyFile: /var/run/secrets/semgrep/api-key
semgrepCheckName: Semgrep
semgrepAppId: 12345
authorApproved: true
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
	if !cfg.ReviewShadowMode || !cfg.AuthorApproved || cfg.ModelVerifierURL != "http://127.0.0.1:8085/verify" {
		t.Fatalf("review config fields not parsed: %+v", cfg)
	}
	if cfg.SemgrepAppID != 12345 || len(cfg.HumanApprovers) != 1 || len(cfg.RequiredChecks) != 1 {
		t.Fatalf("review policy fields not parsed: %+v", cfg)
	}
	if cfg.ReviewerCLI != "codex" || cfg.ReviewerModel != "gpt-5.4" || cfg.ReviewerTemplate != "reviewer-v2" || cfg.ReviewerAtespace != "factory-r-homelab" || cfg.ReviewerPool != "reviewer-v2" {
		t.Fatalf("reviewer runtime fields not parsed: %+v", cfg)
	}
}
