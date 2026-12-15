// Command factory-observe serves read-only MCP tools on the factory cluster
// (projects/factory/observe, HOME-504): PromQL and alerts from Prometheus,
// pod logs, Argo CD and Kargo rollout status, and allowlisted Kubernetes
// objects (including ATE WorkerPools), the triage planner's ranking and action
// audit in factory_v2, read-only SQL on factory-db, and filtered BuildBuddy CI
// logs. Callers are agents whose actor JWT Substrate's egress gateway
// injects.
package main

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	_ "github.com/lib/pq"
	"k8s.io/client-go/rest"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/observe"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("factory-observe stopped", "err", err)
		os.Exit(1)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func list(name string) []string {
	var out []string
	for _, v := range strings.Split(os.Getenv(name), ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

type errorString string

func (e errorString) Error() string { return string(e) }

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	atespaces := list("ACTOR_JWT_ATESPACES")
	// Keep ci_log on the original audience until a repository opts into reads.
	factoryAtespaces := list("FACTORY_AGENT_ATESPACES")
	limits := observe.AtespaceLimits(list("CI_LOG_ATESPACES"), factoryAtespaces)
	admitted := append([]string(nil), atespaces...)
	for a := range limits {
		if contains(atespaces, a) {
			return errorString("FACTORY_AGENT_ATESPACES must not repeat an ACTOR_JWT_ATESPACES entry")
		}
		admitted = append(admitted, a)
	}
	if len(admitted) == 0 && len(list("OBSERVE_READ_ATESPACES")) == 0 {
		// An empty list would admit every atespace's actors.
		return errorString("ACTOR_JWT_ATESPACES is required")
	}
	namespaces := list("OBSERVE_NAMESPACES")
	if len(namespaces) == 0 {
		return errorString("OBSERVE_NAMESPACES is required")
	}
	promURL := os.Getenv("PROMETHEUS_URL")
	if promURL == "" {
		return errorString("PROMETHEUS_URL is required")
	}
	argocd := os.Getenv("ARGOCD_NAMESPACE")
	if argocd == "" {
		argocd = "argocd"
	}

	cfg, err := rest.InClusterConfig()
	if err != nil {
		return err
	}
	kubeClient, err := rest.HTTPClientFor(cfg)
	if err != nil {
		return err
	}
	kubeClient.Timeout = 30 * time.Second

	reader := &observe.Reader{
		Kube:       &observe.Kube{Host: cfg.Host, Client: kubeClient},
		Prom:       &observe.Prom{URL: promURL, Client: &http.Client{Timeout: 30 * time.Second}},
		Namespaces: observe.NewNamespaces(namespaces),
		ArgoCDNS:   argocd,
	}
	// Factory agents (HOME-1163) read with factory_reader. An atespace is
	// never both a factory agent's and the gloves-off agent's.
	reader.FactoryAtespaces = factoryAtespaces
	for _, a := range list("GLOVES_OFF_ATESPACES") {
		if contains(reader.FactoryAtespaces, a) {
			return errorString("FACTORY_AGENT_ATESPACES must not list the gloves-off atespace " + a)
		}
	}
	// triage is on when its SELECT-only login is set (HOME-386).
	if dsn := os.Getenv("TRIAGE_DATABASE_URL"); dsn != "" {
		db, err := sql.Open("postgres", dsn)
		if err != nil {
			return errorString("TRIAGE_DATABASE_URL is not a connection string")
		}
		defer db.Close()
		db.SetMaxOpenConns(2)
		db.SetConnMaxIdleTime(5 * time.Minute)
		reader.DB = db
	}
	// factory_schema and factory_sql are on when the normal agent's read-all
	// login is set (HOME-1170). The gloves-off agent's atespaces read with
	// their own login, which row security does not filter (HOME-938).
	if urlFile := os.Getenv("FACTORY_SQL_DATABASE_URL_FILE"); urlFile != "" {
		databases := list("FACTORY_SQL_DATABASES")
		if len(databases) == 0 {
			return errorString("FACTORY_SQL_DATABASES is required with FACTORY_SQL_DATABASE_URL_FILE")
		}
		for _, refused := range observe.RefusedDatabases {
			if contains(databases, refused) {
				return errorString("FACTORY_SQL_DATABASES must not list " + refused)
			}
		}
		host := os.Getenv("FACTORY_SQL_HOST")
		reader.SQL = &observe.FactorySQL{
			Normal:             &observe.FactoryDB{URLFile: urlFile, Host: host},
			GlovesOffAtespaces: list("GLOVES_OFF_ATESPACES"),
			FactoryAtespaces:   reader.FactoryAtespaces,
			Databases:          databases,
		}
		defer reader.SQL.Normal.Close()
		if g := os.Getenv("FACTORY_SQL_GLOVES_OFF_DATABASE_URL_FILE"); g != "" {
			reader.SQL.GlovesOff = &observe.FactoryDB{URLFile: g, Host: host}
			defer reader.SQL.GlovesOff.Close()
		}
		// The factory's coder, reviewer and planner agents read with
		// factory_reader (HOME-1163).
		if f := os.Getenv("FACTORY_SQL_FACTORY_DATABASE_URL_FILE"); f != "" {
			// Each call first checks that the replica holds the embargo.
			reader.SQL.Factory = &observe.FactoryDB{
				URLFile: f,
				Host:    host,
				Ready:   observe.FactoryReaderReady,
				ReadyByDatabase: map[string]string{
					observe.FactoryV2Database: observe.FactoryV2ReaderReady,
				},
			}
			defer reader.SQL.Factory.Close()
		}
	}
	// ci_log is on when a BuildBuddy key is mounted (HOME-566).
	if keyFile := os.Getenv("BUILDBUDDY_API_KEY_FILE"); keyFile != "" {
		apiURL := os.Getenv("BUILDBUDDY_API_URL")
		if !strings.HasPrefix(apiURL, "https://") {
			return errorString("BUILDBUDDY_API_URL must be an https URL")
		}
		reader.CI = &observe.CI{APIURL: apiURL, KeyFile: keyFile, Client: &http.Client{Timeout: 30 * time.Second}}
	}
	if file := os.Getenv("HONEYCOMB_TOKEN_FILE"); file != "" {
		reader.Honeycomb = observe.NewHoneycomb(file)
	}
	mux := http.NewServeMux()
	if len(admitted) > 0 {
		verifier, err := actorjwt.New(actorjwt.Options{
			Issuer:           os.Getenv("ACTOR_JWT_ISSUER"),
			Audience:         os.Getenv("ACTOR_JWT_AUDIENCE"),
			CAFile:           os.Getenv("ACTOR_JWT_CA_FILE"),
			AllowedAtespaces: admitted,
			Logger:           log,
		})
		if err != nil {
			return err
		}
		go verifier.Run(ctx)
		mux.Handle("/mcp", &observe.Handler{Reader: reader, Verifier: verifier, Log: log, Limits: limits})
	}

	if err := registerRepository(ctx, mux, reader, log, limits, atespaces); err != nil {
		return err
	}
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	addr := os.Getenv("ADDR")
	if addr == "" {
		addr = ":8080"
	}
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: time.Minute, WriteTimeout: time.Minute}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	log.Info("listening", "addr", addr, "namespaces", namespaces, "atespaces", atespaces, "ci_log_atespaces", list("CI_LOG_ATESPACES"), "factory_atespaces", reader.FactoryAtespaces, "prometheus", promURL, "triage", reader.DB != nil, "factory_sql", reader.SQL != nil, "factory_sql_gloves_off", reader.SQL != nil && reader.SQL.GlovesOff != nil, "factory_sql_factory_agents", reader.SQL != nil && reader.SQL.Factory != nil, "ci_log", reader.CI != nil)
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		return err
	}
	return nil
}

func registerRepository(ctx context.Context, mux *http.ServeMux, reader *observe.Reader, log *slog.Logger, limits map[string][]string, atespaces []string) error {
	repoLimits := observe.AtespaceLimits(list("REPOSITORY_CI_LOG_ATESPACES"), nil)
	namespaceLimits := map[string]observe.Namespaces{}
	for _, a := range list("OBSERVE_READ_ATESPACES") {
		if _, overlap := limits[a]; overlap {
			return errorString("repository readers cannot have legacy endpoint grants")
		}
		reads, namespaces := observe.RepositoryReads(a)
		repoLimits[a] = append(repoLimits[a], reads...)
		namespaceLimits[a] = namespaces
	}
	var repoActors []string
	for a := range repoLimits {
		if contains(atespaces, a) || strings.Contains(a, "discord") {
			return errorString("repository readers require separate non-Discord atespaces")
		}
		repoActors = append(repoActors, a)
	}
	if len(repoActors) > 0 {
		repoVerifier, err := actorjwt.New(actorjwt.Options{Issuer: os.Getenv("ACTOR_JWT_ISSUER"), Audience: "factory-observe-repository", CAFile: os.Getenv("ACTOR_JWT_CA_FILE"), AllowedAtespaces: repoActors, Logger: log})
		if err != nil {
			return err
		}
		go repoVerifier.Run(ctx)
		mux.Handle("/tool-guidance/mcp", &observe.Handler{Reader: reader, Verifier: repoVerifier, Log: log, GuidanceOnly: true})
		mux.Handle("/repository/mcp", &observe.Handler{Reader: reader, Verifier: repoVerifier, Log: log, Limits: repoLimits, NamespaceLimits: namespaceLimits})
	}
	return nil
}
