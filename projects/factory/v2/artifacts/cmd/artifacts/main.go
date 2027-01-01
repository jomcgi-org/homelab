// Command artifacts runs factory-artifacts (--mode=standard) or
// factory-artifacts-intsec (--mode=intsec) from one Go binary.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	_ "github.com/lib/pq"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/broker/auth"
	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/migrations"
	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/s3"
	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/server"
	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/store"
	"github.com/jomcgi/homelab/projects/factory/v2/outcome"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(os.Args[1:], os.Getenv, logger); err != nil {
		logger.Error("factory-artifacts stopped", "err", err)
		os.Exit(1)
	}
}

func run(args []string, getenv func(string) string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("factory-artifacts", flag.ContinueOnError)
	mode := fs.String("mode", envOr(getenv, "ARTIFACTS_MODE", server.ModeStandard), "instance mode: standard or intsec")
	listenAddr := fs.String("listen", envOr(getenv, "ARTIFACTS_LISTEN_ADDR", ":8080"), "HTTP listen address")
	metricsListenAddr := fs.String("metrics-listen", envOr(getenv, "ARTIFACTS_METRICS_LISTEN_ADDR", ":9090"), "dedicated Prometheus metrics HTTP listen address (empty to disable)")
	databaseURL := fs.String("database-url", envOr(getenv, "ARTIFACTS_DATABASE_URL", ""), "PostgreSQL DSN")
	migrateOnly := fs.Bool("migrate", false, "apply embedded factory_v2 migrations and exit")
	migrateOnStart := fs.Bool("migrate-on-start", false, "apply embedded factory_v2 migrations before serving")

	s3CredsDir := fs.String("s3-creds-dir", envOr(getenv, "ARTIFACTS_S3_CREDS_DIR", ""), "directory containing garage-init S3 credential files")
	actorJWTIssuer := fs.String("actor-jwt-issuer", envOr(getenv, "ARTIFACTS_ACTOR_JWT_ISSUER", ""), "Substrate actor JWT issuer URL")
	actorJWTAudience := fs.String("actor-jwt-audience", envOr(getenv, "ARTIFACTS_ACTOR_JWT_AUDIENCE", "factory-artifacts"), "Substrate actor JWT audience")
	actorJWTCAFile := fs.String("actor-jwt-ca-file", envOr(getenv, "ARTIFACTS_ACTOR_JWT_CA_FILE", ""), "CA bundle for actor JWT issuer TLS")
	tokenReviewAudience := fs.String("token-review-audience", envOr(getenv, "ARTIFACTS_TOKEN_REVIEW_AUDIENCE", "factory-artifacts"), "Kubernetes TokenReview audience")

	allowedInternalSubjects := fs.String("allowed-internal-subjects", envOr(getenv, "ARTIFACTS_ALLOWED_INTERNAL_SUBJECTS", ""), "comma-separated allowed Kubernetes ServiceAccount subjects")
	allowedInternalSPIFFE := fs.String("allowed-internal-spiffe-ids", envOr(getenv, "ARTIFACTS_ALLOWED_INTERNAL_SPIFFE_IDS", ""), "comma-separated allowed client mTLS SPIFFE IDs")
	allowedStreamSubjects := fs.String("allowed-stream-subjects", envOr(getenv, "ARTIFACTS_ALLOWED_STREAM_SUBJECTS", ""), "comma-separated additional subjects allowed on GET /v1/turns/{turn_id}/stream")
	allowedStreamSPIFFE := fs.String("allowed-stream-spiffe-ids", envOr(getenv, "ARTIFACTS_ALLOWED_STREAM_SPIFFE_IDS", ""), "comma-separated additional SPIFFE IDs allowed on GET /v1/turns/{turn_id}/stream")
	ciAttesterSubjects := fs.String("ci-attester-subjects", envOr(getenv, "ARTIFACTS_CI_ATTESTER_SUBJECTS", ""), "comma-separated ServiceAccount subjects that can write candidate_ci_v1 (empty: nobody; forbidden in intsec mode)")
	storyboardReaderSubjects := fs.String("storyboard-reader-subjects", envOr(getenv, "ARTIFACTS_STORYBOARD_READER_SUBJECTS", ""), "comma-separated ServiceAccount subjects for read-only storyboard experiment routes in standard mode")
	ciReaderSubjects := fs.String("ci-reader-subjects", envOr(getenv, "ARTIFACTS_CI_READER_SUBJECTS", ""), "comma-separated additional ServiceAccount subjects that can read candidate_ci_v1 (forbidden in intsec mode)")
	ciReaderAtespaces := fs.String("ci-reader-atespaces", envOr(getenv, "ARTIFACTS_CI_READER_ATESPACES", ""), "comma-separated atespaces whose actors can read candidate_ci_v1 (empty: none; forbidden in intsec mode)")
	ownedPoolsRaw := fs.String("owned-pools", envOr(getenv, "ARTIFACTS_OWNED_POOLS", ""), "comma-separated pool_namespace/pool_name entries for zero-series pending demand metrics")
	otlpEndpoint := fs.String("otlp-endpoint", envOr(getenv, "ARTIFACTS_OTLP_ENDPOINT", ""), "allowlisted OTLP/HTTP traces relay endpoint (forbidden in intsec mode)")

	tlsCertFile := fs.String("tls-cert", envOr(getenv, "ARTIFACTS_TLS_CERT", ""), "optional server TLS certificate file")
	tlsKeyFile := fs.String("tls-key", envOr(getenv, "ARTIFACTS_TLS_KEY", ""), "optional server TLS key file")
	tlsClientCAFile := fs.String("tls-client-ca", envOr(getenv, "ARTIFACTS_TLS_CLIENT_CA", ""), "optional client mTLS CA bundle file")

	if err := fs.Parse(args); err != nil {
		return err
	}

	// Hard-forbid any OTLP configuration in intsec mode (app flag or standard OTel env vars).
	if *mode == server.ModeIntsec {
		if strings.TrimSpace(*otlpEndpoint) != "" ||
			strings.TrimSpace(getenv("OTEL_EXPORTER_OTLP_ENDPOINT")) != "" ||
			strings.TrimSpace(getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT")) != "" {
			return errors.New("otlp trace relay and OTel OTLP exporters are forbidden in intsec mode")
		}
	}

	if *databaseURL == "" {
		return errors.New("database-url (or ARTIFACTS_DATABASE_URL) is required")
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	db, err := sql.Open("postgres", *databaseURL)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer db.Close()
	// A rollout runs two pods, and both together must stay within the connection
	// limit of the database role: 16, or 8 for intsec. ListenWakes holds one more
	// connection in each pod.
	maxConns := 7
	if *mode == server.ModeIntsec {
		maxConns = 3
	}
	db.SetMaxOpenConns(maxConns)
	db.SetMaxIdleConns(min(maxConns, 4))

	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("ping database: %w", err)
	}

	if *migrateOnly || *migrateOnStart {
		if err := migrations.Apply(ctx, db); err != nil {
			return fmt.Errorf("apply migrations: %w", err)
		}
		logger.Info("factory_v2 migrations applied")
		if *migrateOnly {
			return nil
		}
	}

	if *actorJWTIssuer == "" {
		return errors.New("actor-jwt-issuer (or ARTIFACTS_ACTOR_JWT_ISSUER) is required")
	}

	var s3Creds func() (s3.Credentials, error)
	if *s3CredsDir != "" {
		s3Creds = s3.CredentialsFromDir(*s3CredsDir)
	} else {
		s3Creds = s3.StaticCredentials(s3.Credentials{
			Endpoint: getenv("AWS_ENDPOINT_URL"),
			Region:   getenv("AWS_REGION"),
			Bucket:   getenv("BUCKET"),
			KeyID:    getenv("AWS_ACCESS_KEY_ID"),
			Secret:   getenv("AWS_SECRET_ACCESS_KEY"),
		})
	}
	objStore := s3.NewClient(s3Creds)

	var allowedAtespaces []string
	if *mode == server.ModeIntsec {
		allowedAtespaces = []string{server.IntsecAtespace}
	}
	verifier, err := actorjwt.New(actorjwt.Options{
		Issuer:           *actorJWTIssuer,
		Audience:         *actorJWTAudience,
		CAFile:           *actorJWTCAFile,
		AllowedAtespaces: allowedAtespaces,
		RequireActorUID:  true,
		Logger:           logger,
	})
	if err != nil {
		return fmt.Errorf("actor jwt verifier: %w", err)
	}
	go verifier.Run(ctx)

	var reviewer server.TokenReviewer
	var argoReleases func(context.Context) (*outcome.ArgoRelease, error)
	if restCfg, err := rest.InClusterConfig(); err == nil {
		k8sClient, err := kubernetes.NewForConfig(restCfg)
		if err != nil {
			return fmt.Errorf("kubernetes client: %w", err)
		}
		if *mode == server.ModeStandard {
			argoReleases = func(ctx context.Context) (*outcome.ArgoRelease, error) {
				const path = "/apis/argoproj.io/v1alpha1/namespaces/argocd/applications/software-factory"
				raw, err := k8sClient.Discovery().RESTClient().Get().AbsPath(path).DoRaw(ctx)
				if err != nil {
					return nil, err
				}
				return server.ParseArgoRelease(raw)
			}
		}
		reviewer = &auth.Reviewer{
			Client:   k8sClient,
			Audience: *tokenReviewAudience,
			Logger:   logger,
		}
	} else if len(splitCSV(*allowedInternalSPIFFE)) == 0 {
		return fmt.Errorf("in-cluster kubernetes config unavailable and no mTLS SPIFFE IDs configured: %w", err)
	}

	st := &store.Store{DB: db}
	ownedPools, err := parseOwnedPools(*ownedPoolsRaw)
	if err != nil {
		return err
	}

	reg := prometheus.NewRegistry()
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	m := server.NewMetrics()
	m.Register(reg, st, ownedPools, logger)

	metricsHandler := promhttp.HandlerFor(reg, promhttp.HandlerOpts{})
	srv, err := server.New(server.Config{
		ArgoReleases:             argoReleases,
		Mode:                     *mode,
		Store:                    st,
		Objects:                  objStore,
		ActorVerifier:            verifier,
		TokenReviewer:            reviewer,
		AllowedInternalSubjects:  splitCSV(*allowedInternalSubjects),
		AllowedInternalSPIFFEIDs: splitCSV(*allowedInternalSPIFFE),
		AllowedStreamSubjects:    splitCSV(*allowedStreamSubjects),
		AllowedStreamSPIFFEIDs:   splitCSV(*allowedStreamSPIFFE),
		CIAttesterSubjects:       splitCSV(*ciAttesterSubjects),
		StoryboardReaderSubjects: splitCSV(*storyboardReaderSubjects),
		CIReaderSubjects:         splitCSV(*ciReaderSubjects),
		CIReaderAtespaces:        splitCSV(*ciReaderAtespaces),
		OTLPEndpoint:             *otlpEndpoint,
		Metrics:                  m,
		MetricsHandler:           metricsHandler,
		Logger:                   logger,
	})
	if err != nil {
		return err
	}

	httpServer := &http.Server{
		Addr:              *listenAddr,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	// A wait must not hold up a rollout: its caller asks the next pod.
	httpServer.RegisterOnShutdown(srv.StopWaits)
	go st.ListenWakes(ctx, *databaseURL, *mode == server.ModeIntsec, logger)

	var metricsServer *http.Server
	if addr := strings.TrimSpace(*metricsListenAddr); addr != "" && addr != strings.TrimSpace(*listenAddr) {
		metricsMux := http.NewServeMux()
		metricsMux.Handle("/metrics", metricsHandler)
		metricsMux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok\n"))
		})
		metricsServer = &http.Server{
			Addr:              addr,
			Handler:           metricsMux,
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       2 * time.Minute,
		}
	}

	if *tlsCertFile != "" || *tlsKeyFile != "" {
		if *tlsCertFile == "" || *tlsKeyFile == "" {
			return errors.New("both tls-cert and tls-key must be set")
		}
		tlsCfg := &tls.Config{MinVersion: tls.VersionTLS13}
		if *tlsClientCAFile != "" {
			pemBytes, err := os.ReadFile(*tlsClientCAFile)
			if err != nil {
				return fmt.Errorf("read tls-client-ca: %w", err)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pemBytes) {
				return errors.New("tls-client-ca holds no certificates")
			}
			tlsCfg.ClientCAs = pool
			tlsCfg.ClientAuth = tls.VerifyClientCertIfGiven
		}
		httpServer.TLSConfig = tlsCfg
	}

	errc := make(chan error, 2)
	go func() {
		logger.Info("factory-artifacts listening", "addr", *listenAddr, "mode", *mode)
		if httpServer.TLSConfig != nil {
			errc <- httpServer.ListenAndServeTLS(*tlsCertFile, *tlsKeyFile)
		} else {
			errc <- httpServer.ListenAndServe()
		}
	}()
	if metricsServer != nil {
		go func() {
			logger.Info("factory-artifacts metrics listening", "addr", metricsServer.Addr, "mode", *mode)
			errc <- metricsServer.ListenAndServe()
		}()
	}

	select {
	case err := <-errc:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	}

	shutdownCtx, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	if metricsServer != nil {
		_ = metricsServer.Shutdown(shutdownCtx)
	}
	if err := httpServer.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func envOr(getenv func(string) string, key, fallback string) string {
	if v := strings.TrimSpace(getenv(key)); v != "" {
		return v
	}
	return fallback
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func parseOwnedPools(raw string) ([]store.PoolKey, error) {
	items := splitCSV(raw)
	out := make([]store.PoolKey, 0, len(items))
	for _, item := range items {
		ns, name, ok := strings.Cut(item, "/")
		if !ok || ns == "" || name == "" || strings.Contains(name, "/") {
			return nil, fmt.Errorf("invalid owned-pools entry %q: expected namespace/pool", item)
		}
		out = append(out, store.PoolKey{PoolNamespace: ns, PoolName: name})
	}
	return out, nil
}
