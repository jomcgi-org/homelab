package main

import (
	"strings"
	"testing"
)

func TestParseFlagsValidation(t *testing.T) {
	if _, err := parseFlags(nil); err == nil || !strings.Contains(err.Error(), "--catalog-file") {
		t.Fatalf("expected missing --catalog-file error, got %v", err)
	}
	cfg, err := parseFlags([]string{
		"--catalog-file=/etc/factory-run/catalog.yaml",
		"--ate-api-endpoint=dns:///api.ate-system.svc:443",
		"--ate-api-server-name=api.ate-system.svc",
		"--ate-api-token-file=/var/run/secrets/ate/token",
		"--router-url=https://router.ate-system.svc:443",
		"--router-server-name=router.ate-system.svc",
		"--ca-file=/run/servicedns/trust-bundle.pem",
		"--router-cert-file=/run/podcert/credential-bundle.pem",
	})
	if err != nil {
		t.Fatalf("valid flags failed: %v", err)
	}
	if cfg.Addr != ":8080" || cfg.MetricsAddr != ":9090" || cfg.CodeRunnerAtespace != "code-runner" {
		t.Errorf("unexpected defaults: %+v", cfg)
	}
}
