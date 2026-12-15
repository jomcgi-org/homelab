// Package intsec implements Factory v2's isolated intsec-runner and
// intsec-apply Temporal activities strictly scoped to Temporal namespace
// factory-intsec, atespace factory-intsec, factory-artifacts-intsec, and
// Garage bucket factory-intsec-bundles.
package intsec

import (
	"fmt"
	"net/url"
	"strings"

	"go.temporal.io/sdk/temporal"
)

const (
	// Namespace is the sole Temporal namespace permitted for INTSEC workers.
	Namespace = "factory-intsec"

	// Atespace is the sole Substrate atespace permitted for INTSEC actors.
	Atespace = "factory-intsec"

	// PoolNamespace is the Kubernetes namespace owning the intsec-v2 WorkerPool HPA.
	PoolNamespace = "substrate-intsec-v2"

	// BundleBucket is the sole Garage bucket permitted for INTSEC bundles.
	BundleBucket = "factory-intsec-bundles"

	// ArtifactsServiceHostPrefix identifies factory-artifacts-intsec endpoints.
	ArtifactsServiceHostPrefix = "factory-artifacts-intsec"

	// ArtifactsAudience is the sole Actor JWT audience for INTSEC artifacts.
	ArtifactsAudience = "factory-artifacts-intsec"

	// RunnerTaskQueue and ApplyTaskQueue are the isolated INTSEC Temporal queues.
	RunnerTaskQueue = "intsec-runner"
	ApplyTaskQueue  = "intsec-apply"

	// SecurityLabel marks neutral HOME tickets withheld from public surfaces.
	SecurityLabel = "security"

	// ErrorTypeDomainViolation is the non-retryable Temporal error for cross-domain calls.
	ErrorTypeDomainViolation = "IntsecDomainViolation"
)

// DomainConfig binds an INTSEC runner or apply worker strictly to the isolated
// factory-intsec trust domain.
type DomainConfig struct {
	Namespace          string
	Atespace           string
	BundleBucket       string
	ArtifactsURL       string
	ArtifactsActorHost string
	ArtifactsAudience  string
	OTLPEndpoint       string

	// Apply-side identity separation (optional on pure runner, required on apply).
	IntsecProject   string
	HomeFixProject  string
	IntsecAgentKey  string
	HomeFixAgentKey string
}

func domainViolation(format string, args ...any) error {
	return temporal.NewNonRetryableApplicationError(
		fmt.Sprintf("intsec domain guard: "+format, args...),
		ErrorTypeDomainViolation,
		nil,
	)
}

// GuardNamespace rejects any Temporal namespace other than factory-intsec.
func GuardNamespace(ns string) error {
	if strings.TrimSpace(ns) != Namespace {
		return domainViolation("namespace %q rejected; require %q", ns, Namespace)
	}
	return nil
}

// GuardAtespace rejects any Substrate atespace other than factory-intsec.
func GuardAtespace(atespace string) error {
	if strings.TrimSpace(atespace) != Atespace {
		return domainViolation("atespace %q rejected; require %q", atespace, Atespace)
	}
	return nil
}

// GuardPoolNamespace rejects any WorkerPool namespace other than substrate-intsec-v2
// (or the legacy factory-intsec fallback).
func GuardPoolNamespace(poolNS string) error {
	ns := strings.TrimSpace(poolNS)
	if ns != PoolNamespace && ns != Atespace {
		return domainViolation("pool namespace %q rejected; require %q", poolNS, PoolNamespace)
	}
	return nil
}

// GuardBucket rejects any Garage bucket other than factory-intsec-bundles.
func GuardBucket(bucket string) error {
	if strings.TrimSpace(bucket) != BundleBucket {
		return domainViolation("bundle bucket %q rejected; require %q", bucket, BundleBucket)
	}
	return nil
}

// GuardArtifactsURL rejects empty URLs, non-HTTP(S) schemes, or any endpoint
// that does not target factory-artifacts-intsec (or an explicit loopback test server
// when allowLoopback is true).
func GuardArtifactsURL(rawURL string, allowLoopback bool) error {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return domainViolation("artifacts URL is required and must target %s", ArtifactsServiceHostPrefix)
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return domainViolation("artifacts URL %q must be a valid http(s) URL", rawURL)
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return domainViolation("artifacts URL %q missing hostname", rawURL)
	}
	if allowLoopback && (host == "127.0.0.1" || host == "localhost" || host == "::1") {
		return nil
	}
	if !isIntsecArtifactsHost(host) {
		return domainViolation("artifacts host %q rejected; must target %s", host, ArtifactsServiceHostPrefix)
	}
	return nil
}

// GuardArtifactsActorHost rejects any egress hostname that does not belong to
// factory-artifacts-intsec.
func GuardArtifactsActorHost(host string) error {
	h := strings.ToLower(strings.TrimSpace(host))
	if !isIntsecArtifactsHost(h) {
		return domainViolation("artifacts actor host %q rejected; must target %s", host, ArtifactsServiceHostPrefix)
	}
	return nil
}

// GuardArtifactsAudience rejects any Actor JWT audience other than factory-artifacts-intsec.
func GuardArtifactsAudience(aud string) error {
	if strings.TrimSpace(aud) != ArtifactsAudience {
		return domainViolation("artifacts audience %q rejected; require %q", aud, ArtifactsAudience)
	}
	return nil
}

// GuardOTLPDisabled enforces zero OTLP trace/span relay in INTSEC so findings
// never leak into shared Tempo or Grafana instances.
func GuardOTLPDisabled(otlpEndpoint string) error {
	if strings.TrimSpace(otlpEndpoint) != "" {
		return domainViolation("OTLP relay is forbidden in %s (got %q)", Namespace, otlpEndpoint)
	}
	return nil
}

// ValidateRunnerDomain enforces every domain boundary required for intsec-runner.
func ValidateRunnerDomain(cfg DomainConfig, allowLoopback bool) error {
	if err := GuardNamespace(cfg.Namespace); err != nil {
		return err
	}
	if err := GuardAtespace(cfg.Atespace); err != nil {
		return err
	}
	if err := GuardBucket(cfg.BundleBucket); err != nil {
		return err
	}
	if err := GuardArtifactsURL(cfg.ArtifactsURL, allowLoopback); err != nil {
		return err
	}
	if strings.TrimSpace(cfg.ArtifactsActorHost) != "" {
		if err := GuardArtifactsActorHost(cfg.ArtifactsActorHost); err != nil {
			return err
		}
	}
	if strings.TrimSpace(cfg.ArtifactsAudience) != "" {
		if err := GuardArtifactsAudience(cfg.ArtifactsAudience); err != nil {
			return err
		}
	}
	return GuardOTLPDisabled(cfg.OTLPEndpoint)
}

// ValidateApplyDomain enforces every domain boundary required for intsec-apply,
// including strict separation between the private INTSEC identity/project and
// the HOME neutral fix-ticket identity/project.
func ValidateApplyDomain(cfg DomainConfig, allowLoopback bool) error {
	if err := ValidateRunnerDomain(cfg, allowLoopback); err != nil {
		return err
	}
	intsecProj := strings.TrimSpace(cfg.IntsecProject)
	homeProj := strings.TrimSpace(cfg.HomeFixProject)
	if intsecProj == "" || homeProj == "" {
		return domainViolation("both IntsecProject and HomeFixProject are required")
	}
	if strings.EqualFold(intsecProj, homeProj) {
		return domainViolation("HomeFixProject %q must differ from private IntsecProject %q", homeProj, intsecProj)
	}
	intsecKey := strings.TrimSpace(cfg.IntsecAgentKey)
	homeKey := strings.TrimSpace(cfg.HomeFixAgentKey)
	if intsecKey == "" || homeKey == "" {
		return domainViolation("both IntsecAgentKey and HomeFixAgentKey are required")
	}
	if intsecKey == homeKey {
		return domainViolation("IntsecAgentKey and HomeFixAgentKey must be distinct identities")
	}
	return nil
}

func isIntsecArtifactsHost(host string) bool {
	if host == ArtifactsServiceHostPrefix {
		return true
	}
	return strings.HasPrefix(host, ArtifactsServiceHostPrefix+".")
}
