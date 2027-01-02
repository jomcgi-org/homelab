// invariant: HOME-278-1

// Package roles defines the six Factory v2 worker roles and shared worker configuration.
package roles

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Role identifies one of the six Factory v2 worker personas served by the v2 worker binary.
type Role string

const (
	RoleAuthorRunner   Role = "author-runner"
	RoleReviewerRunner Role = "reviewer-runner"
	RoleIntsecRunner   Role = "intsec-runner"
	RoleAuthorApply    Role = "author-apply"
	RoleReviewApply    Role = "review-apply"
	RoleIntsecApply    Role = "intsec-apply"

	NamespaceFactory       = "factory"
	NamespaceFactoryIntsec = "factory-intsec"
)

// DefaultHumanGatePaths matches v1 reviewer DefaultHumanGatePaths plus the
// Factory v2 gate, verdict, and role-default paths so PRs touching any gate
// rule, verdict path, or default list require human review.
var (
	DefaultHumanGatePaths = []string{
		"REVIEW.md", "**/REVIEW.md", ".github/CODEOWNERS",
		"projects/factory/reviewer/config/**", "projects/factory/reviewer/review/report.go",
		"projects/factory/reviewer/review/gate.go", "projects/factory/reviewer/review/rules.go",
		"projects/factory/reviewer/review/issues.go",
		"projects/factory/broker/config/**",
		"projects/factory/reviewer/review/verdict.go",
		"projects/factory/reviewer/review/verdict_boundary_test.go",
		"projects/factory/chart/gate/**",
		".bazelrc", ".bazelignore", "bazel/tools/pytest/**",
		"projects/factory/reviewer/review/authorapproved.go",
		"projects/factory/reviewer/cmd/**",
		".github/workflows/pr-checks.yml", ".github/actions/**",
		"buildbuddy.yaml",
		"bazel/tools/ci/local-affected-test.sh",
		"bazel/tools/ci/affected-targets.sh",
		"bazel/tools/ci/ratchets.sh",
		"AGENTS.md",
		"renovate.json",
		// The Arbiter's authority over coder holds: its contract and hard
		// limits, the connector's caller, and the goal check's trust in a
		// relax ruling (ARCHITECTURE.md "Arbiter first on coder holds").
		"projects/factory/connector/holdruling/**",
		"projects/factory/connector/dispatch/hold_arbiter.go",
		"projects/factory/reviewer/review/hold_ruling.go",
		// main.go wires the gate lists into review-apply. The review basis
		// controls reuse, and Finding.IsBlocking in types.go affects the verdict.
		"projects/factory/v2/worker/main.go",
		"projects/factory/v2/worker/review/basis.go",
		"projects/factory/v2/worker/review/types.go",
		"projects/factory/v2/worker/review/policy.go",
		"projects/factory/v2/worker/review/verify.go",
		"projects/factory/v2/worker/review/activities.go",
		"projects/factory/v2/worker/review/rounds.go",
		"projects/factory/v2/worker/review/rules.go",
		"projects/factory/v2/worker/roles/**",
	}
	DefaultHumanGateLabels = []string{"human", "needs-human"}
)

// AllRoles returns all six supported worker roles in canonical order.
func AllRoles() []Role {
	return []Role{
		RoleAuthorRunner,
		RoleReviewerRunner,
		RoleIntsecRunner,
		RoleAuthorApply,
		RoleReviewApply,
		RoleIntsecApply,
	}
}

// Parse validates and returns a Role from its string representation.
func Parse(raw string) (Role, error) {
	r := Role(strings.TrimSpace(raw))
	switch r {
	case RoleAuthorRunner, RoleReviewerRunner, RoleIntsecRunner,
		RoleAuthorApply, RoleReviewApply, RoleIntsecApply:
		return r, nil
	default:
		return "", fmt.Errorf("unknown factory v2 worker role %q", raw)
	}
}

// IsRunner reports whether r is a workflow/actor runner role (runs the HPA actor census).
func (r Role) IsRunner() bool {
	return r == RoleAuthorRunner || r == RoleReviewerRunner || r == RoleIntsecRunner
}

// IsApply reports whether r is a privileged apply role.
func (r Role) IsApply() bool {
	return r == RoleAuthorApply || r == RoleReviewApply || r == RoleIntsecApply
}

// IsIntsec reports whether r belongs to the isolated factory-intsec trust domain.
func (r Role) IsIntsec() bool {
	return r == RoleIntsecRunner || r == RoleIntsecApply
}

// DefaultNamespace returns the Temporal namespace bound to r.
func (r Role) DefaultNamespace() string {
	if r == RoleIntsecRunner || r == RoleIntsecApply {
		return NamespaceFactoryIntsec
	}
	return NamespaceFactory
}

// DefaultTaskQueue returns the default Temporal task queue name for r.
func (r Role) DefaultTaskQueue() string {
	return string(r)
}

// CensusTargetConfig configures one atespace/pool pair monitored by the runner HPA census.
type CensusTargetConfig struct {
	Atespace      string `yaml:"atespace"`
	PoolNamespace string `yaml:"poolNamespace"`
	Pool          string `yaml:"pool"`
	Spare         int    `yaml:"spare"`
}

// Config configures a Factory v2 worker process. Every cluster endpoint must be
// supplied explicitly via YAML, environment variables, or flags (no hardcoded
// in-cluster DNS defaults).
type Config struct {
	Role      Role   `yaml:"role"`
	Namespace string `yaml:"namespace"`
	TaskQueue string `yaml:"taskQueue"`

	BuildID                 string `yaml:"buildId"`
	UseBuildIDForVersioning bool   `yaml:"useBuildIdForVersioning"`

	TemporalAddress    string `yaml:"temporalAddress"`
	TemporalServerName string `yaml:"temporalServerName"`
	TemporalTLSCert    string `yaml:"temporalTlsCert"`
	TemporalTLSKey     string `yaml:"temporalTlsKey"`
	TemporalTLSCA      string `yaml:"temporalTlsCa"`

	ArtifactsURL         string   `yaml:"artifactsUrl"`
	ArtifactsTokenFile   string   `yaml:"artifactsTokenFile"`
	ArtifactsActorHost   string   `yaml:"artifactsActorHost"`
	ArtifactsAudience    string   `yaml:"artifactsAudience"`
	BrokerActorHost      string   `yaml:"brokerActorHost"`
	SessionMeshActorHost string   `yaml:"sessionMeshActorHost"`
	SessionMeshAtespaces []string `yaml:"sessionMeshAtespaces"`
	RemoteExecActorHost  string   `yaml:"remoteExecActorHost"`
	RemoteExecPort       int      `yaml:"remoteExecPort"`
	RemoteExecAudience   string   `yaml:"remoteExecAudience"`
	RemoteExecAtespaces  []string `yaml:"remoteExecAtespaces"`
	FactoryRunActorHost  string   `yaml:"factoryRunActorHost"`
	FactoryRunAudience   string   `yaml:"factoryRunAudience"`
	FactoryRunAtespaces  []string `yaml:"factoryRunAtespaces"`

	FactoryObserveActorHost string   `yaml:"factoryObserveActorHost"`
	FactoryObserveAudience  string   `yaml:"factoryObserveAudience"`
	FactoryObserveAtespaces []string `yaml:"factoryObserveAtespaces"`

	ATEEndpoint   string `yaml:"ateEndpoint"`
	ATEServerName string `yaml:"ateServerName"`
	ATECAFile     string `yaml:"ateCaFile"`
	ATETokenFile  string `yaml:"ateTokenFile"`

	MetricsAddr    string               `yaml:"metricsAddr"`
	CensusInterval time.Duration        `yaml:"censusInterval"`
	CensusMaxAge   time.Duration        `yaml:"censusMaxAge"`
	CensusTargets  []CensusTargetConfig `yaml:"censusTargets"`

	// Optional Slice 2 review-apply and reviewer-runner configuration.
	// All service endpoints must be supplied explicitly (no hardcoded cluster DNS).
	ReviewBrokerURL       string `yaml:"reviewBrokerUrl"`
	ReviewBrokerTokenFile string `yaml:"reviewBrokerTokenFile"`
	BrokerURL             string `yaml:"brokerUrl"`
	BrokerTokenFile       string `yaml:"brokerTokenFile"`
	GitHubAPIBaseURL      string `yaml:"githubApiBaseUrl"`
	ModelVerifierURL      string `yaml:"modelVerifierUrl"`
	ReviewShadowMode      bool   `yaml:"reviewShadowMode"`
	ReviewCheckName       string `yaml:"reviewCheckName"`
	ReviewQuotaPause      bool   `yaml:"reviewQuotaPauseEnabled"`
	ReviewFullCheckout    bool   `yaml:"reviewFullCheckout"`
	// A turn starts on a candidate_ci_v1 record, before GitHub has pr-checks (RFC 5).
	ReviewCandidateCI bool `yaml:"reviewCandidateCIEnabled"`
	// A Claude reviewer stays for the next head of its PR, in an actor of this pool
	// and template (RFC 5).
	ReviewResidentEnabled  bool     `yaml:"reviewResidentEnabled"`
	ReviewResidentPool     string   `yaml:"reviewResidentPool"`
	ReviewResidentTemplate string   `yaml:"reviewResidentTemplate"`
	ReviewerTemplate       string   `yaml:"reviewerTemplate"`
	ReviewerAtespace       string   `yaml:"reviewerAtespace"`
	ReviewerPool           string   `yaml:"reviewerPool"`
	ReviewerModel          string   `yaml:"reviewerModel"`
	ReviewerCLI            string   `yaml:"reviewerCli"`
	SemgrepAPIKeyFile      string   `yaml:"semgrepApiKeyFile"`
	SemgrepCheckName       string   `yaml:"semgrepCheckName"`
	SemgrepAppID           int64    `yaml:"semgrepAppId"`
	HumanApprovers         []string `yaml:"humanApprovers"`
	HumanGatePaths         []string `yaml:"humanGatePaths"`
	HumanGateLabels        []string `yaml:"humanGateLabels"`
	TrustedCommenters      []string `yaml:"trustedCommenters"`
	RequiredChecks         []string `yaml:"requiredChecks"`
	AuthorApproved         bool     `yaml:"authorApproved"`

	// The review binding and diff limits apply only to review-apply.
	ReviewBaseBranches map[string]string `yaml:"reviewBaseBranches"`
	ReviewAuthors      []string          `yaml:"reviewAuthors"`
	SkipLabels         []string          `yaml:"skipLabels"`
	GeneratedPaths     []string          `yaml:"generatedPaths"`
	MaxDiffLines       int               `yaml:"maxDiffLines"`
	MaxDiffFiles       int               `yaml:"maxDiffFiles"`
	RequiredCheckAppID int64             `yaml:"requiredCheckAppId"`
	ReviewAppID        int64             `yaml:"reviewAppId"`

	// Optional Slice 3 author-apply configuration.
	// All service endpoints must be supplied explicitly (no hardcoded cluster DNS).
	PushGuardURL      string `yaml:"pushGuardUrl"`
	PushGuardTLSCert  string `yaml:"pushGuardTlsCert"`
	PushGuardTLSKey   string `yaml:"pushGuardTlsKey"`
	PushGuardTLSCA    string `yaml:"pushGuardTlsCa"`
	ItsaplanURL       string `yaml:"itsaplanUrl"`
	ItsaplanKeyFile   string `yaml:"itsaplanKeyFile"`
	AuthorBaseRepoDir string `yaml:"authorBaseRepoDir"`
	// An empty URL turns off pr-checks before the push (RFC 5).
	CIAttesterURL       string `yaml:"ciAttesterUrl"`
	CIAttesterTokenFile string `yaml:"ciAttesterTokenFile"`

	// Optional Slice 4 scheduled pass reconciliation configuration.
	ReconcileSchedules bool     `yaml:"reconcileSchedules"`
	SchedulesPaused    bool     `yaml:"schedulesPaused"`
	OrphanAtespaces    []string `yaml:"orphanAtespaces"`

	// FactoryOrchestratorEnabled lets FactoryOrchestratorWorkflow pick the work of
	// the portfolio (RFC 3 section 4). author-runner then starts the singleton,
	// and itsaplan-reconcile on author-apply starts nothing. Set it on both roles.
	FactoryOrchestratorEnabled bool `yaml:"factoryOrchestratorEnabled"`

	// Optional subscription quota guardrails (checked pre-dispatch on author-apply).
	// Zero leaves only the priority limits and provider exhaustion checks.
	CodexScheduledMaxUsedPercent int  `yaml:"codexScheduledMaxUsedPercent"`
	CodexCoderMaxUsedPercent     int  `yaml:"codexCoderMaxUsedPercent"`
	ClaudeShedOnWarning          bool `yaml:"claudeShedOnWarning"`

	// Optional Slice 4 isolated INTSEC worker configuration.
	IntsecBundleBucket     string `yaml:"intsecBundleBucket"`
	IntsecProject          string `yaml:"intsecProject"`
	HomeFixProject         string `yaml:"homeFixProject"`
	IntsecAgentKey         string `yaml:"intsecAgentKey"`
	HomeFixAgentKey        string `yaml:"homeFixAgentKey"`
	IntsecItsaplanKeyFile  string `yaml:"intsecItsaplanKeyFile"`
	HomeFixItsaplanKeyFile string `yaml:"homeFixItsaplanKeyFile"`
	IntsecSyncLabel        string `yaml:"intsecSyncLabel"`
	IntsecDismissLabel     string `yaml:"intsecDismissLabel"`
	IntsecAssignee         string `yaml:"intsecAssignee"`
	IntsecMaxIssues        int    `yaml:"intsecMaxIssues"`

	// Optional sources for intsec-apply. Its semgrepApiKeyFile must point to
	// its own key. Only review-apply receives the reviewer key (HOME-121-1).
	IntsecSyncItsaplanKeyFile string `yaml:"intsecSyncItsaplanKeyFile"`
	SemgrepDeployment         string `yaml:"semgrepDeployment"`
	DependabotReadTokenFile   string `yaml:"dependabotReadTokenFile"`
	DependabotTriageTokenFile string `yaml:"dependabotTriageTokenFile"`
	AlertmanagerURL           string `yaml:"alertmanagerUrl"`
	IntsecSyncStateDir        string `yaml:"intsecSyncStateDir"`
}

// LoadConfig reads an optional YAML file and applies defaults for role-derived fields.
func LoadConfig(path string) (Config, error) {
	var cfg Config
	if strings.TrimSpace(path) != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return Config{}, fmt.Errorf("read worker config %q: %w", path, err)
		}
		if err := yaml.Unmarshal(raw, &cfg); err != nil {
			return Config{}, fmt.Errorf("parse worker config %q: %w", path, err)
		}
	}
	return cfg, nil
}

// isEvaluatorAtespace reports the atespaces of activities.IsEvaluatorAtespace.
func isEvaluatorAtespace(sp string) bool {
	return sp == "factory-r-homelab-evaluator" || sp == "factory-r-homelab-replay-evaluator"
}

// NormalizeAndValidate fills safe role-derived defaults and checks required fields.
func (c *Config) NormalizeAndValidate() error {
	r, err := Parse(string(c.Role))
	if err != nil {
		return err
	}
	c.Role = r
	if strings.TrimSpace(c.Namespace) == "" {
		c.Namespace = r.DefaultNamespace()
	}
	if strings.TrimSpace(c.TaskQueue) == "" {
		c.TaskQueue = r.DefaultTaskQueue()
	}
	if strings.TrimSpace(c.MetricsAddr) == "" {
		c.MetricsAddr = ":9090"
	}
	if c.CensusInterval <= 0 {
		c.CensusInterval = 15 * time.Second
	}
	if c.CensusMaxAge <= 0 {
		c.CensusMaxAge = 45 * time.Second
	}
	if c.Role == RoleReviewApply {
		if len(c.HumanGatePaths) == 0 {
			c.HumanGatePaths = slices.Clone(DefaultHumanGatePaths)
		}
		if len(c.HumanGateLabels) == 0 {
			c.HumanGateLabels = slices.Clone(DefaultHumanGateLabels)
		}
	}
	if c.Role == RoleAuthorApply {
		if strings.TrimSpace(c.PushGuardTLSCert) != "" && strings.TrimSpace(c.PushGuardTLSKey) == "" {
			c.PushGuardTLSKey = c.PushGuardTLSCert
		}
		if strings.TrimSpace(c.PushGuardURL) != "" {
			if err := validatePushGuardURL(c.PushGuardURL); err != nil {
				return fmt.Errorf("worker config: %w", err)
			}
		}
	}
	if strings.TrimSpace(c.CIAttesterURL) != "" {
		if c.Role != RoleAuthorApply {
			return fmt.Errorf("worker config: role %s forbids ciAttesterUrl", c.Role)
		}
		if strings.TrimSpace(c.CIAttesterTokenFile) == "" {
			return errors.New("worker config: ciAttesterUrl requires ciAttesterTokenFile")
		}
	}
	if err := c.validateIntsecSources(); err != nil {
		return fmt.Errorf("worker config: %w", err)
	}
	if c.Role.IsIntsec() {
		if c.Namespace != NamespaceFactoryIntsec {
			return fmt.Errorf("worker config: intsec role %s requires namespace %q, got %q", c.Role, NamespaceFactoryIntsec, c.Namespace)
		}
		if strings.TrimSpace(c.BrokerURL) != "" || strings.TrimSpace(c.ReviewBrokerURL) != "" {
			return fmt.Errorf("worker config: intsec role %s forbids broker endpoints", c.Role)
		}
		if strings.TrimSpace(c.PushGuardURL) != "" {
			return fmt.Errorf("worker config: intsec role %s forbids pushGuardUrl", c.Role)
		}
		if c.hasRemoteExec() {
			return fmt.Errorf("worker config: intsec role %s forbids remoteExec configuration", c.Role)
		}
		if c.Role == RoleIntsecApply {
			if strings.TrimSpace(c.SessionMeshActorHost) != "" || len(c.SessionMeshAtespaces) > 0 {
				return fmt.Errorf("worker config: intsec role %s forbids sessionMesh configuration", c.Role)
			}
		} else if strings.TrimSpace(c.SessionMeshActorHost) != "" || len(c.SessionMeshAtespaces) > 0 {
			// RFC 1.1 §6 one-way security-audit write-down: intsec-runner may
			// target session-mesh strictly for atespace factory-intsec.
			if strings.TrimSpace(c.SessionMeshActorHost) == "" {
				return fmt.Errorf("worker config: intsec role %s requires sessionMeshActorHost when sessionMeshAtespaces is set", c.Role)
			}
			if len(c.SessionMeshAtespaces) != 1 || strings.TrimSpace(c.SessionMeshAtespaces[0]) != NamespaceFactoryIntsec {
				return fmt.Errorf("worker config: intsec role %s allows sessionMeshAtespaces [%q] only, got %v", c.Role, NamespaceFactoryIntsec, c.SessionMeshAtespaces)
			}
		}
		if strings.TrimSpace(c.FactoryRunActorHost) != "" || len(c.FactoryRunAtespaces) > 0 {
			return fmt.Errorf("worker config: intsec role %s forbids factoryRun configuration", c.Role)
		}
		if c.hasFactoryObserve() {
			return fmt.Errorf("worker config: intsec role %s forbids factoryObserve configuration", c.Role)
		}
		if strings.TrimSpace(c.IntsecBundleBucket) == "" {
			c.IntsecBundleBucket = "factory-intsec-bundles"
		}
		if c.IntsecBundleBucket != "factory-intsec-bundles" {
			return fmt.Errorf("worker config: intsec role %s requires intsecBundleBucket %q, got %q", c.Role, "factory-intsec-bundles", c.IntsecBundleBucket)
		}
		if strings.TrimSpace(c.ArtifactsURL) != "" {
			if err := validateIntsecArtifactsURL(c.ArtifactsURL); err != nil {
				return fmt.Errorf("worker config: %w", err)
			}
		}
		if c.Role == RoleIntsecApply {
			if strings.TrimSpace(c.IntsecProject) == "" {
				c.IntsecProject = "INTSEC"
			}
			if strings.TrimSpace(c.HomeFixProject) == "" {
				c.HomeFixProject = "HOME"
			}
			if strings.EqualFold(strings.TrimSpace(c.IntsecProject), strings.TrimSpace(c.HomeFixProject)) {
				return fmt.Errorf("worker config: intsecProject %q and homeFixProject %q must differ", c.IntsecProject, c.HomeFixProject)
			}
			if strings.TrimSpace(c.IntsecAgentKey) == "" {
				c.IntsecAgentKey = "homelab-intsec"
			}
			if strings.TrimSpace(c.HomeFixAgentKey) == "" {
				c.HomeFixAgentKey = "homelab-intsec-fix"
			}
			if strings.TrimSpace(c.IntsecAgentKey) == strings.TrimSpace(c.HomeFixAgentKey) {
				return errors.New("worker config: intsecAgentKey and homeFixAgentKey must be distinct identities")
			}
		}
	} else if c.Namespace == NamespaceFactoryIntsec {
		return fmt.Errorf("worker config: non-intsec role %s cannot target namespace %q", c.Role, NamespaceFactoryIntsec)
	}
	if strings.TrimSpace(c.TemporalAddress) == "" {
		return errors.New("worker config: temporalAddress is required")
	}
	if c.UseBuildIDForVersioning && strings.TrimSpace(c.BuildID) == "" {
		return errors.New("worker config: buildId is required when useBuildIdForVersioning is true")
	}
	for i, sp := range c.SessionMeshAtespaces {
		sp = strings.TrimSpace(sp)
		if sp == "" {
			return fmt.Errorf("worker config: sessionMeshAtespaces[%d] must be non-empty", i)
		}
		if sp == NamespaceFactoryIntsec && c.Role != RoleIntsecRunner {
			return fmt.Errorf("worker config: sessionMeshAtespaces forbids %q", NamespaceFactoryIntsec)
		}
		c.SessionMeshAtespaces[i] = sp
	}
	if c.hasRemoteExec() {
		if strings.TrimSpace(c.RemoteExecActorHost) == "" || strings.TrimSpace(c.RemoteExecAudience) == "" {
			return errors.New("worker config: remoteExec requires remoteExecActorHost and remoteExecAudience")
		}
		if c.RemoteExecPort < 0 || c.RemoteExecPort > 65535 {
			return fmt.Errorf("worker config: remoteExecPort %d is not a port", c.RemoteExecPort)
		}
	}
	for i, sp := range c.RemoteExecAtespaces {
		sp = strings.TrimSpace(sp)
		if sp == "" {
			return fmt.Errorf("worker config: remoteExecAtespaces[%d] must be non-empty", i)
		}
		if sp == NamespaceFactoryIntsec || isEvaluatorAtespace(sp) {
			return fmt.Errorf("worker config: remoteExecAtespaces forbids %q", sp)
		}
		c.RemoteExecAtespaces[i] = sp
	}
	for i, sp := range c.FactoryRunAtespaces {
		sp = strings.TrimSpace(sp)
		if sp == "" {
			return fmt.Errorf("worker config: factoryRunAtespaces[%d] must be non-empty", i)
		}
		if sp == NamespaceFactoryIntsec {
			return fmt.Errorf("worker config: factoryRunAtespaces forbids %q", sp)
		}
		c.FactoryRunAtespaces[i] = sp
	}
	if c.hasFactoryObserve() && strings.TrimSpace(c.FactoryObserveActorHost) == "" {
		return errors.New("worker config: factoryObserve requires factoryObserveActorHost")
	}
	for i, sp := range c.FactoryObserveAtespaces {
		sp = strings.TrimSpace(sp)
		if sp == NamespaceFactoryIntsec || isEvaluatorAtespace(sp) {
			return fmt.Errorf("worker config: factoryObserveAtespaces forbids %q", sp)
		}
		if !slices.Contains(c.FactoryRunAtespaces, sp) {
			return fmt.Errorf("worker config: factoryObserveAtespaces[%d] %q is not in factoryRunAtespaces", i, sp)
		}
		c.FactoryObserveAtespaces[i] = sp
	}
	for i, target := range c.CensusTargets {
		if strings.TrimSpace(target.Atespace) == "" || strings.TrimSpace(target.PoolNamespace) == "" || strings.TrimSpace(target.Pool) == "" {
			return fmt.Errorf("worker config: censusTargets[%d] requires atespace, poolNamespace, and pool", i)
		}
		if target.Spare < 0 {
			return fmt.Errorf("worker config: censusTargets[%d] spare must be >= 0", i)
		}
	}
	if c.Role == RoleReviewApply {
		return c.validateReviewLimits()
	}
	return nil
}

func (c *Config) validateReviewLimits() error {
	if len(c.ReviewBaseBranches) == 0 || len(c.ReviewAuthors) == 0 {
		return errors.New("worker config: review-apply needs reviewBaseBranches and reviewAuthors")
	}
	for repo, base := range c.ReviewBaseBranches {
		owner, name, ok := strings.Cut(repo, "/")
		if !ok || owner == "" || name == "" || strings.Contains(name, "/") || strings.TrimSpace(base) == "" {
			return fmt.Errorf("worker config: invalid reviewBaseBranches entry for %q", repo)
		}
	}
	for _, author := range c.ReviewAuthors {
		if strings.TrimSpace(author) == "" {
			return errors.New("worker config: empty login in reviewAuthors")
		}
	}
	if c.MaxDiffLines <= 0 || c.MaxDiffFiles <= 0 {
		return errors.New("worker config: maxDiffLines and maxDiffFiles must be positive")
	}
	if c.ReviewAppID <= 0 || c.RequiredCheckAppID <= 0 || len(c.RequiredChecks) == 0 {
		return errors.New("worker config: review-apply needs reviewAppId, requiredCheckAppId and requiredChecks")
	}
	for _, name := range c.RequiredChecks {
		if strings.TrimSpace(name) == "" {
			return errors.New("worker config: empty name in requiredChecks")
		}
	}
	for _, glob := range c.GeneratedPaths {
		for segment := range strings.SplitSeq(glob, "/") {
			if _, err := path.Match(segment, ""); err != nil || segment == "" {
				return fmt.Errorf("worker config: invalid generatedPaths pattern %q", glob)
			}
		}
	}
	return nil
}

func (c *Config) validateIntsecSources() error {
	if c.Role != RoleIntsecApply {
		if c.Role != RoleReviewApply && strings.TrimSpace(c.SemgrepAPIKeyFile) != "" {
			return fmt.Errorf("role %s forbids semgrepApiKeyFile", c.Role)
		}
		for _, field := range []struct{ name, value string }{
			{"intsecSyncItsaplanKeyFile", c.IntsecSyncItsaplanKeyFile},
			{"semgrepDeployment", c.SemgrepDeployment},
			{"dependabotReadTokenFile", c.DependabotReadTokenFile},
			{"dependabotTriageTokenFile", c.DependabotTriageTokenFile},
			{"alertmanagerUrl", c.AlertmanagerURL},
			{"intsecSyncStateDir", c.IntsecSyncStateDir},
		} {
			if strings.TrimSpace(field.value) != "" {
				return fmt.Errorf("role %s forbids %s", c.Role, field.name)
			}
		}
		return nil
	}

	// A pass checks for missing credentials when it runs.
	sameFile := func(a, b string) bool {
		a, b = strings.TrimSpace(a), strings.TrimSpace(b)
		return a != "" && b != "" && filepath.Clean(a) == filepath.Clean(b)
	}
	if sameFile(c.IntsecItsaplanKeyFile, c.HomeFixItsaplanKeyFile) ||
		sameFile(c.IntsecItsaplanKeyFile, c.IntsecSyncItsaplanKeyFile) ||
		sameFile(c.HomeFixItsaplanKeyFile, c.IntsecSyncItsaplanKeyFile) {
		return errors.New("intsecItsaplanKeyFile, homeFixItsaplanKeyFile and intsecSyncItsaplanKeyFile must differ")
	}
	if sameFile(c.DependabotReadTokenFile, c.DependabotTriageTokenFile) {
		return errors.New("dependabotReadTokenFile and dependabotTriageTokenFile must differ")
	}
	return nil
}

func (c *Config) hasFactoryObserve() bool {
	return strings.TrimSpace(c.FactoryObserveActorHost) != "" || strings.TrimSpace(c.FactoryObserveAudience) != "" ||
		len(c.FactoryObserveAtespaces) > 0
}

func (c *Config) hasRemoteExec() bool {
	return strings.TrimSpace(c.RemoteExecActorHost) != "" || c.RemoteExecPort != 0 ||
		strings.TrimSpace(c.RemoteExecAudience) != "" || len(c.RemoteExecAtespaces) > 0
}

func validatePushGuardURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("invalid pushGuardUrl: %w", err)
	}
	if u.Scheme != "https" {
		return fmt.Errorf("pushGuardUrl must use https, got %q", u.Scheme)
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return errors.New("pushGuardUrl missing host")
	}
	if host == "github.com" || strings.HasSuffix(host, ".github.com") {
		return errors.New("pushGuardUrl must not point directly to github.com")
	}
	if strings.HasSuffix(host, ".cluster.local") {
		return fmt.Errorf("pushGuardUrl %q must use the short .svc DNS name (HOME-804)", host)
	}
	return nil
}

func validateIntsecArtifactsURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("invalid intsec artifactsUrl %q", raw)
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "127.0.0.1" || host == "localhost" || host == "::1" {
		return nil
	}
	if host == "factory-artifacts-intsec" || strings.HasPrefix(host, "factory-artifacts-intsec.") {
		return nil
	}
	return fmt.Errorf("intsec artifactsUrl host %q must target factory-artifacts-intsec", host)
}
