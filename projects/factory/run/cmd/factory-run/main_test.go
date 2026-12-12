package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseFlagsValidation(t *testing.T) {
	for _, key := range []string{"CATALOG_FILE", "ADDR", "METRICS_ADDR", "CODE_RUNNER_ATESPACE"} {
		t.Setenv(key, "")
	}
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

func setRequiredEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"CATALOG_FILE", "ATE_API_ENDPOINT", "ATE_API_SERVER_NAME", "ATE_API_TOKEN_FILE",
		"ROUTER_URL", "ROUTER_SERVER_NAME", "CA_FILE", "ROUTER_CERT_FILE",
	} {
		t.Setenv(key, key)
	}
}

func TestParseFlagsRequiredValues(t *testing.T) {
	setRequiredEnv(t)
	for _, tc := range []struct{ key, want string }{
		{"CATALOG_FILE", "--catalog-file"},
		{"ATE_API_ENDPOINT", "--ate-api-endpoint"},
		{"ATE_API_SERVER_NAME", "--ate-api-server-name"},
		{"ATE_API_TOKEN_FILE", "--ate-api-token-file"},
		{"ROUTER_URL", "--router-url"},
		{"ROUTER_SERVER_NAME", "--router-server-name"},
		{"CA_FILE", "--ca-file"},
		{"ROUTER_CERT_FILE", "--router-cert-file"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			t.Setenv(tc.key, " \t ")
			if _, err := parseFlags(nil); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected missing %s, got %v", tc.want, err)
			}
		})
	}
}

func TestParseFlagsMalformedArguments(t *testing.T) {
	setRequiredEnv(t)
	for _, tc := range []struct{ arg, want string }{
		{"--unknown", "flag provided but not defined"},
		{"--addr", "flag needs an argument"},
		{"--run-timeout=10", "invalid value"},
		{"--call-timeout=", "invalid value"},
		{"--discover-ttl=9223372036854775808ns", "invalid value"},
		{"--catalog-file=", "--catalog-file is required"},
	} {
		t.Run(tc.arg, func(t *testing.T) {
			if _, err := parseFlags([]string{tc.arg}); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
		})
	}
}

func TestParseFlagsEnvironmentAndOverrides(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("CATALOG_FILE", " catalog.yaml\n")
	t.Setenv("ADDR", ":1234")
	t.Setenv("METRICS_ADDR", " \t ")
	cfg, err := parseFlags([]string{"--addr=:4321", "--run-timeout=1ns", "--call-timeout=0", "--discover-ttl=1m30s"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CatalogFile != "catalog.yaml" || cfg.Addr != ":4321" || cfg.MetricsAddr != ":9090" {
		t.Errorf("catalog = %q, addr = %q, metrics = %q", cfg.CatalogFile, cfg.Addr, cfg.MetricsAddr)
	}
	if cfg.RunTimeout != time.Nanosecond || cfg.CallTimeout != 0 || cfg.DiscoverTTL != 90*time.Second {
		t.Errorf("run timeout = %v, call timeout = %v, discovery TTL = %v", cfg.RunTimeout, cfg.CallTimeout, cfg.DiscoverTTL)
	}
}

func TestServeStartupErrors(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	t.Setenv("ACTOR_JWT_ISSUER", "")
	for _, tc := range []struct{ name, atespaces, catalog, want string }{
		{"empty allowlist", " ,\t, ", "", "ACTOR_JWT_ATESPACES is required"},
		{"missing catalog", "one", "", "read catalog file"},
		{"malformed catalog", "one", "callers: [", "parse catalog"},
		{"empty catalog", "one", "{}", "catalog must configure at least one caller"},
		{"second caller absent", " one, , two ", "callers: {one: {}}", `entry "two" has no caller policy`},
		{"missing verifier issuer", " one ", "callers: {one: {}}", "actor JWT issuer and audience are required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ACTOR_JWT_ATESPACES", tc.atespaces)
			path := filepath.Join(t.TempDir(), "catalog.yaml")
			if tc.catalog != "" {
				if err := os.WriteFile(path, []byte(tc.catalog), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := serve(config{CatalogFile: path}, slog.Default()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
		})
	}
}
