package intsec_test

import (
	"errors"
	"testing"

	"go.temporal.io/sdk/temporal"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/intsec"
)

func validDomain() intsec.DomainConfig {
	return intsec.DomainConfig{
		Namespace:          intsec.Namespace,
		Atespace:           intsec.Atespace,
		BundleBucket:       intsec.BundleBucket,
		ArtifactsURL:       "http://factory-artifacts-intsec.factory-intsec.svc:8080",
		ArtifactsActorHost: "factory-artifacts-intsec.factory-intsec.svc",
		ArtifactsAudience:  intsec.ArtifactsAudience,
		OTLPEndpoint:       "",
		IntsecProject:      "INTSEC",
		HomeFixProject:     "HOME",
		IntsecAgentKey:     "homelab-intsec",
		HomeFixAgentKey:    "homelab-intsec-fix",
	}
}

func assertDomainViolation(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected IntsecDomainViolation error, got nil")
	}
	var appErr *temporal.ApplicationError
	if !errors.As(err, &appErr) || !appErr.NonRetryable() || appErr.Type() != intsec.ErrorTypeDomainViolation {
		t.Fatalf("expected non-retryable %s, got %v", intsec.ErrorTypeDomainViolation, err)
	}
}

func TestValidateDomainGuardsFailClosed(t *testing.T) {
	if err := intsec.ValidateApplyDomain(validDomain(), false); err != nil {
		t.Fatalf("valid domain rejected: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*intsec.DomainConfig)
	}{
		{"wrong namespace factory", func(c *intsec.DomainConfig) { c.Namespace = "factory" }},
		{"wrong atespace planner", func(c *intsec.DomainConfig) { c.Atespace = "factory-r-homelab-planner" }},
		{"wrong bucket factory-bundles", func(c *intsec.DomainConfig) { c.BundleBucket = "factory-bundles" }},
		{"non-intsec artifacts url", func(c *intsec.DomainConfig) { c.ArtifactsURL = "http://factory-artifacts.factory.svc:8080" }},
		{"empty artifacts url", func(c *intsec.DomainConfig) { c.ArtifactsURL = "" }},
		{"non-intsec actor host", func(c *intsec.DomainConfig) { c.ArtifactsActorHost = "factory-artifacts.factory.svc" }},
		{"non-intsec audience", func(c *intsec.DomainConfig) { c.ArtifactsAudience = "factory-artifacts" }},
		{"otlp enabled", func(c *intsec.DomainConfig) { c.OTLPEndpoint = "http://otel-collector:4317" }},
		{"same project", func(c *intsec.DomainConfig) { c.HomeFixProject = "INTSEC" }},
		{"same agent key", func(c *intsec.DomainConfig) { c.HomeFixAgentKey = c.IntsecAgentKey }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validDomain()
			tc.mutate(&cfg)
			assertDomainViolation(t, intsec.ValidateApplyDomain(cfg, false))
		})
	}
}
