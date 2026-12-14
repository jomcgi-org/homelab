// Package roles defines the six Factory v2 worker roles and shared worker configuration.
package roles

import (
	"errors"
	"fmt"
	"os"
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

	ArtifactsURL       string `yaml:"artifactsUrl"`
	ArtifactsTokenFile string `yaml:"artifactsTokenFile"`
	ArtifactsActorHost string `yaml:"artifactsActorHost"`
	ArtifactsAudience  string `yaml:"artifactsAudience"`
	BrokerActorHost    string `yaml:"brokerActorHost"`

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
	ReviewBrokerURL       string   `yaml:"reviewBrokerUrl"`
	ReviewBrokerTokenFile string   `yaml:"reviewBrokerTokenFile"`
	BrokerURL             string   `yaml:"brokerUrl"`
	BrokerTokenFile       string   `yaml:"brokerTokenFile"`
	GitHubAPIBaseURL      string   `yaml:"githubApiBaseUrl"`
	ModelVerifierURL      string   `yaml:"modelVerifierUrl"`
	ReviewShadowMode      bool     `yaml:"reviewShadowMode"`
	ReviewCheckName       string   `yaml:"reviewCheckName"`
	ReviewerTemplate      string   `yaml:"reviewerTemplate"`
	ReviewerAtespace      string   `yaml:"reviewerAtespace"`
	ReviewerPool          string   `yaml:"reviewerPool"`
	ReviewerModel         string   `yaml:"reviewerModel"`
	ReviewerCLI           string   `yaml:"reviewerCli"`
	SemgrepAPIKeyFile     string   `yaml:"semgrepApiKeyFile"`
	SemgrepCheckName      string   `yaml:"semgrepCheckName"`
	SemgrepAppID          int64    `yaml:"semgrepAppId"`
	HumanApprovers        []string `yaml:"humanApprovers"`
	HumanGatePaths        []string `yaml:"humanGatePaths"`
	HumanGateLabels       []string `yaml:"humanGateLabels"`
	TrustedCommenters     []string `yaml:"trustedCommenters"`
	RequiredChecks        []string `yaml:"requiredChecks"`
	AuthorApproved        bool     `yaml:"authorApproved"`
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
	if strings.TrimSpace(c.TemporalAddress) == "" {
		return errors.New("worker config: temporalAddress is required")
	}
	if c.UseBuildIDForVersioning && strings.TrimSpace(c.BuildID) == "" {
		return errors.New("worker config: buildId is required when useBuildIdForVersioning is true")
	}
	for i, target := range c.CensusTargets {
		if strings.TrimSpace(target.Atespace) == "" || strings.TrimSpace(target.PoolNamespace) == "" || strings.TrimSpace(target.Pool) == "" {
			return fmt.Errorf("worker config: censusTargets[%d] requires atespace, poolNamespace, and pool", i)
		}
		if target.Spare < 0 {
			return fmt.Errorf("worker config: censusTargets[%d] spare must be >= 0", i)
		}
	}
	return nil
}
