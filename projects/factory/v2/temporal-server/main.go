// Command temporal-server wraps go.temporal.io/server/temporal.NewServer with
// Factory v2 SPIFFE mTLS ClaimMapper and strict namespace Authorizer, plus
// hermetic PostgreSQL schema initialization and namespace bootstrapping.
package main

import (
	"context"
	"flag"
	"os"
	"strings"

	"go.temporal.io/server/common/authorization"
	"go.temporal.io/server/common/config"
	"go.temporal.io/server/common/log"
	"go.temporal.io/server/common/log/tag"
	// Register Temporal PostgreSQL v12 persistence driver.
	_ "go.temporal.io/server/common/persistence/sql/sqlplugin/postgresql"
	"go.temporal.io/server/temporal"

	"github.com/jomcgi/homelab/projects/factory/v2/temporal-server/auth"
	"github.com/jomcgi/homelab/projects/factory/v2/temporal-server/bootstrap"
)

func main() {
	var (
		configDir           = flag.String("config-dir", envOr("TEMPORAL_CONFIG_DIR", "/etc/temporal/config"), "Temporal config directory")
		configEnv           = flag.String("env", envOr("TEMPORAL_ENV", "production"), "Temporal config environment name")
		configZone          = flag.String("zone", envOr("TEMPORAL_ZONE", ""), "Temporal config zone name")
		configFile          = flag.String("config-file", envOr("TEMPORAL_CONFIG_FILE", ""), "Explicit Temporal YAML config file (overrides --config-dir/--env/--zone)")
		authPolicyPath      = flag.String("auth-policy", envOr("TEMPORAL_AUTH_POLICY", ""), "Optional YAML file overriding default SPIFFE namespace allowlist")
		servicesFlag        = flag.String("services", envOr("TEMPORAL_SERVICES", "frontend,history,matching,worker"), "Comma-separated Temporal services to start")
		setupSchema         = flag.Bool("setup-schema", envBool("TEMPORAL_SETUP_SCHEMA"), "Initialize and migrate PostgreSQL schema before starting")
		setupSchemaOnly     = flag.Bool("setup-schema-only", envBool("TEMPORAL_SETUP_SCHEMA_ONLY"), "Run schema setup (and optional namespace bootstrap) then exit")
		bootstrapNamespaces = flag.String("bootstrap-namespaces", envOr("TEMPORAL_BOOTSTRAP_NAMESPACES", ""), "Comma-separated namespaces to register idempotently (e.g. factory,factory-intsec)")
		namespaceRetention  = flag.Duration("namespace-retention", bootstrap.DefaultNamespaceRetention, "Workflow history retention for bootstrapped namespaces")
	)
	flag.Parse()

	logger := log.NewZapLogger(log.BuildZapLogger(log.Config{Level: envOr("TEMPORAL_LOG_LEVEL", "info")}))

	cfg, err := loadConfig(*configFile, *configDir, *configEnv, *configZone)
	if err != nil {
		logger.Fatal("Failed to load Temporal config", tag.Error(err))
	}

	if *setupSchema || *setupSchemaOnly {
		if err := bootstrap.SetupSchemas(cfg, logger); err != nil {
			logger.Fatal("Failed to initialize Temporal SQL schemas", tag.Error(err))
		}
	}

	if *bootstrapNamespaces != "" {
		nsList := bootstrap.ParseNamespaceList([]string{*bootstrapNamespaces})
		if err := bootstrap.EnsureNamespaces(context.Background(), cfg, nsList, *namespaceRetention, logger); err != nil {
			logger.Fatal("Failed to bootstrap Temporal namespaces", tag.Error(err))
		}
	}

	if *setupSchemaOnly {
		logger.Info("Bootstrap completed; exiting (--setup-schema-only)")
		return
	}

	policy := auth.DefaultPolicy()
	if *authPolicyPath != "" {
		policy, err = auth.LoadPolicy(*authPolicyPath)
		if err != nil {
			logger.Fatal("Failed to load SPIFFE auth policy", tag.Error(err))
		}
	}

	claimMapper, err := auth.NewClaimMapper(policy)
	if err != nil {
		logger.Fatal("Failed to construct SPIFFE ClaimMapper", tag.Error(err))
	}
	authorizer, err := auth.NewAuthorizer(policy)
	if err != nil {
		logger.Fatal("Failed to construct namespace Authorizer", tag.Error(err))
	}

	services := parseServices(*servicesFlag)
	srv, err := temporal.NewServer(
		temporal.WithConfig(cfg),
		temporal.ForServices(services),
		temporal.WithLogger(logger),
		temporal.WithClaimMapper(func(*config.Config) authorization.ClaimMapper {
			return claimMapper
		}),
		temporal.WithAuthorizer(authorizer),
		temporal.InterruptOn(temporal.InterruptCh()),
	)
	if err != nil {
		logger.Fatal("Failed to create Temporal server", tag.Error(err))
	}

	if err := srv.Start(); err != nil {
		logger.Fatal("Temporal server exited with error", tag.Error(err))
	}
}

func loadConfig(configFile, configDir, env, zone string) (*config.Config, error) {
	if strings.TrimSpace(configFile) != "" {
		return config.Load(config.WithConfigFile(configFile))
	}
	return config.Load(
		config.WithConfigDir(configDir),
		config.WithEnv(env),
		config.WithZone(zone),
	)
}

func parseServices(raw string) []string {
	var out []string
	for _, s := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return temporal.Services
	}
	return out
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envBool(key string) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	return v == "1" || v == "true" || v == "yes"
}
