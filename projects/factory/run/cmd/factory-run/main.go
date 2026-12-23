// Command factory-run serves the factory-run MCP server (HOME-928):
// find_tools(intent), run(script) and call(tool, args) over stateless
// Streamable HTTP authenticated with Substrate actor JWTs.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	factoryrun "github.com/jomcgi/homelab/projects/factory/run"
)

// Kubernetes kills the process 30 seconds after SIGTERM, so these limits
// together stay below that.
const (
	// drainTimeout is how long an open request may continue after SIGTERM.
	drainTimeout = 15 * time.Second
	// cleanupTimeout is how long the handler of a canceled request has to
	// delete its child actor and to answer the caller.
	cleanupTimeout = 10 * time.Second
	// flushTimeout bounds the export of the last spans.
	flushTimeout = 4 * time.Second
)

type config struct {
	CatalogFile        string
	Addr               string
	MetricsAddr        string
	ATEAPIEndpoint     string
	ATEAPIServerName   string
	ATEAPITokenFile    string
	RouterURL          string
	RouterServerName   string
	CAFile             string
	RouterCertFile     string
	CodeRunnerAtespace string
	CodeRunnerTemplate string
	PodName            string
	RunTimeout         time.Duration
	CallTimeout        time.Duration
	DiscoverTTL        time.Duration
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envList(key string) []string {
	var out []string
	for _, v := range strings.Split(os.Getenv(key), ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func parseFlags(args []string) (config, error) {
	fs := flag.NewFlagSet("factory-run", flag.ContinueOnError)
	var cfg config
	fs.StringVar(&cfg.CatalogFile, "catalog-file", envOr("CATALOG_FILE", ""), "path to caller policy/endpoint catalog YAML or JSON")
	fs.StringVar(&cfg.Addr, "addr", envOr("ADDR", ":8080"), "MCP HTTP listen address")
	fs.StringVar(&cfg.MetricsAddr, "metrics-addr", envOr("METRICS_ADDR", ":9090"), "admin/metrics HTTP listen address")
	fs.StringVar(&cfg.ATEAPIEndpoint, "ate-api-endpoint", envOr("ATE_API_ENDPOINT", ""), "Substrate ate-api-server gRPC endpoint (e.g. dns:///api.ate-system.svc:443)")
	fs.StringVar(&cfg.ATEAPIServerName, "ate-api-server-name", envOr("ATE_API_SERVER_NAME", ""), "TLS server name for ate-api-server")
	fs.StringVar(&cfg.ATEAPITokenFile, "ate-api-token-file", envOr("ATE_API_TOKEN_FILE", ""), "projected ServiceAccount token file for ate-api-server")
	fs.StringVar(&cfg.RouterURL, "router-url", envOr("ROUTER_URL", ""), "atenet-router HTTPS URL")
	fs.StringVar(&cfg.RouterServerName, "router-server-name", envOr("ROUTER_SERVER_NAME", ""), "TLS server name for atenet-router")
	fs.StringVar(&cfg.CAFile, "ca-file", envOr("CA_FILE", ""), "Substrate servicedns CA trust bundle PEM")
	fs.StringVar(&cfg.RouterCertFile, "router-cert-file", envOr("ROUTER_CERT_FILE", ""), "P-384 podCertificate client credential bundle PEM for atenet-router")
	fs.StringVar(&cfg.CodeRunnerAtespace, "code-runner-atespace", envOr("CODE_RUNNER_ATESPACE", factoryrun.DefaultCodeRunnerAtespace), "Substrate atespace for code-runner fork children")
	fs.StringVar(&cfg.CodeRunnerTemplate, "code-runner-template", envOr("CODE_RUNNER_TEMPLATE", factoryrun.DefaultCodeRunnerTemplate), "Substrate ActorTemplate name for code-runner")
	fs.StringVar(&cfg.PodName, "pod-name", envOr("POD_NAME", "factory-run"), "pod name prefix for child actors")
	fs.DurationVar(&cfg.RunTimeout, "run-timeout", factoryrun.DefaultRunTimeout, "wall timeout for one run(script) call")
	fs.DurationVar(&cfg.CallTimeout, "call-timeout", factoryrun.DefaultCallTimeout, "timeout for one direct call(tool, args) call")
	fs.DurationVar(&cfg.DiscoverTTL, "discover-ttl", factoryrun.DefaultDiscoverTTL, "TTL for cached upstream MCP tool descriptors")
	if err := fs.Parse(args); err != nil {
		return config{}, err
	}
	if cfg.CatalogFile == "" {
		return config{}, errors.New("--catalog-file is required")
	}
	if cfg.ATEAPIEndpoint == "" || cfg.ATEAPIServerName == "" || cfg.ATEAPITokenFile == "" {
		return config{}, errors.New("--ate-api-endpoint, --ate-api-server-name and --ate-api-token-file are required")
	}
	if cfg.RouterURL == "" || cfg.RouterServerName == "" {
		return config{}, errors.New("--router-url and --router-server-name are required")
	}
	if cfg.CAFile == "" || cfg.RouterCertFile == "" {
		return config{}, errors.New("--ca-file and --router-cert-file are required")
	}
	return cfg, nil
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	cfg, err := parseFlags(os.Args[1:])
	if err != nil {
		log.Error("invalid configuration", "err", err)
		os.Exit(2)
	}
	if err := serve(cfg, log); err != nil {
		log.Error("factory-run stopped", "err", err)
		os.Exit(1)
	}
}

func serve(cfg config, log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" || os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") != "" {
		exp, err := otlptracegrpc.New(ctx)
		if err != nil {
			return fmt.Errorf("initialize trace exporter: %w", err)
		}
		serviceName := envOr("OTEL_SERVICE_NAME", "factory-run")
		provider := sdktrace.NewTracerProvider(
			sdktrace.WithBatcher(exp),
			sdktrace.WithResource(resource.NewSchemaless(attribute.String("service.name", serviceName))),
		)
		otel.SetTracerProvider(provider)
		defer func() {
			flush, cancel := context.WithTimeout(context.Background(), flushTimeout)
			defer cancel()
			_ = provider.Shutdown(flush)
		}()
	}

	atespaces := envList("ACTOR_JWT_ATESPACES")
	if len(atespaces) == 0 {
		// An empty allowlist would admit every atespace's actors (FACT-5).
		return errors.New("ACTOR_JWT_ATESPACES is required and must be non-empty")
	}
	audience := envOr("ACTOR_JWT_AUDIENCE", "factory-run")

	catalog, err := factoryrun.LoadCatalogFile(cfg.CatalogFile)
	if err != nil {
		return err
	}
	for _, a := range atespaces {
		if _, ok := catalog.Caller(a); !ok {
			return fmt.Errorf("ACTOR_JWT_ATESPACES entry %q has no caller policy in catalog", a)
		}
	}

	verifier, err := actorjwt.New(actorjwt.Options{
		Issuer:           os.Getenv("ACTOR_JWT_ISSUER"),
		Audience:         audience,
		CAFile:           os.Getenv("ACTOR_JWT_CA_FILE"),
		AllowedAtespaces: atespaces,
		Logger:           log,
	})
	if err != nil {
		return err
	}
	go verifier.Run(ctx)

	tlsSrc := factoryrun.NewTLSSource(cfg.CAFile, cfg.RouterCertFile)
	conn, err := factoryrun.DialATEAPI(cfg.ATEAPIEndpoint, cfg.ATEAPIServerName, cfg.ATEAPITokenFile, tlsSrc)
	if err != nil {
		return err
	}
	defer conn.Close()

	router, err := factoryrun.NewHTTPRouter(cfg.RouterURL, cfg.CodeRunnerTemplate, tlsSrc.Config(cfg.RouterServerName, true), factoryrun.MaxOutputBytes)
	if err != nil {
		return err
	}

	metrics := factoryrun.NewMetrics()
	mcpClient := factoryrun.NewMCPClient(cfg.CallTimeout)
	cache := factoryrun.NewDiscoveryCache(mcpClient, cfg.DiscoverTTL, log)

	handler := &factoryrun.Handler{
		Catalog:            catalog,
		Verifier:           verifier,
		Actors:             factoryrun.NewGRPCActorAPI(conn, cfg.CodeRunnerAtespace, cfg.CodeRunnerTemplate),
		Router:             router,
		MCP:                mcpClient,
		Cache:              cache,
		Metrics:            metrics,
		Log:                log,
		CodeRunnerAtespace: cfg.CodeRunnerAtespace,
		PodPrefix:          cfg.PodName,
		RunTimeout:         cfg.RunTimeout,
		CallTimeout:        cfg.CallTimeout,
	}

	mux := http.NewServeMux()
	mux.Handle("/mcp", handler)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	adminMux := http.NewServeMux()
	adminMux.Handle("/metrics", promhttp.HandlerFor(metrics.Reg, promhttp.HandlerOpts{}))
	adminMux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	mcpSrv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      cfg.RunTimeout + 15*time.Second,
	}
	adminSrv := &http.Server{
		Handler:           adminMux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
	}

	mcpLn, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return err
	}
	adminLn, err := net.Listen("tcp", cfg.MetricsAddr)
	if err != nil {
		return errors.Join(err, mcpLn.Close())
	}

	log.Info("factory-run listening",
		"addr", cfg.Addr,
		"metrics_addr", cfg.MetricsAddr,
		"audience", audience,
		"atespaces", atespaces,
		"code_runner_atespace", cfg.CodeRunnerAtespace,
		"code_runner_template", cfg.CodeRunnerTemplate,
	)
	return serveHTTP(ctx, mcpSrv, mcpLn, adminSrv, adminLn, drainTimeout, cleanupTimeout)
}

// serveHTTP serves until ctx ends or a server fails, then stops both servers.
// Open MCP requests continue for the drain time. The rest are then canceled,
// and their handlers have the cleanup time to delete the child actor and to
// answer. An exit without the cancel leaves the child running until its maximum
// lifetime, and the caller without an answer.
func serveHTTP(ctx context.Context, mcpSrv *http.Server, mcpLn net.Listener, adminSrv *http.Server, adminLn net.Listener, drain, cleanup time.Duration) error {
	requests, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()
	mcpSrv.BaseContext = func(net.Listener) context.Context { return requests }

	errc := make(chan error, 2)
	go func() { errc <- mcpSrv.Serve(mcpLn) }()
	go func() { errc <- adminSrv.Serve(adminLn) }()

	var err error
	select {
	case <-ctx.Done():
	case err = <-errc:
	}

	timer := time.AfterFunc(drain, cancelRequests)
	defer timer.Stop()
	stop, cancel := context.WithTimeout(context.Background(), drain+cleanup)
	defer cancel()
	return errors.Join(err, mcpSrv.Shutdown(stop), adminSrv.Shutdown(stop))
}
