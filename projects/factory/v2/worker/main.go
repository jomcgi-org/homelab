// Command worker runs the Factory v2 Temporal worker for any of the six roles
// (author-runner, reviewer-runner, intsec-runner, author-apply, review-apply,
// intsec-apply), enforcing the 16 KiB payload guard, Worker Versioning BuildIDs,
// and the 15-second ateapi.ListActors HPA actor census on runner roles.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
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

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/worker"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/census"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/clusterop"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/intsec"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/payloadguard"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/pressure"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/versioning"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

// operatorCommands run in place of the worker.
var operatorCommands = map[string]func(ctx context.Context, args []string) error{
	experimentCommand: runExperimentCommand,
	perfCommand:       runPerfCommand,
}

func main() {
	if len(os.Args) > 1 {
		if run := operatorCommands[os.Args[1]]; run != nil {
			if err := run(context.Background(), os.Args[2:]); err != nil {
				fmt.Fprintf(os.Stderr, "worker %s: %v\n", os.Args[1], err)
				os.Exit(1)
			}
			return
		}
	}
	var (
		configPath                 = flag.String("config", envOr("FACTORY_V2_CONFIG", ""), "Path to worker YAML config file")
		roleFlag                   = flag.String("role", envOr("FACTORY_V2_ROLE", ""), "Worker role (author-runner|reviewer-runner|intsec-runner|author-apply|review-apply|intsec-apply)")
		namespaceFlag              = flag.String("namespace", envOr("FACTORY_V2_TEMPORAL_NAMESPACE", ""), "Temporal namespace override")
		taskQueueFlag              = flag.String("task-queue", envOr("FACTORY_V2_TASK_QUEUE", ""), "Temporal task queue override")
		buildIDFlag                = flag.String("build-id", envOr("FACTORY_V2_BUILD_ID", ""), "Temporal Worker Versioning BuildID")
		useBuildIDFlag             = flag.Bool("use-build-id-versioning", envBool("FACTORY_V2_USE_BUILD_ID_VERSIONING"), "Enable BuildID worker versioning")
		temporalAddrFlag           = flag.String("temporal-address", envOr("FACTORY_V2_TEMPORAL_ADDRESS", ""), "Temporal frontend host:port")
		temporalServerNameFlag     = flag.String("temporal-server-name", envOr("FACTORY_V2_TEMPORAL_SERVER_NAME", ""), "Temporal TLS server name")
		temporalCertFlag           = flag.String("temporal-tls-cert", envOr("FACTORY_V2_TEMPORAL_TLS_CERT", ""), "Temporal mTLS client certificate PEM")
		temporalKeyFlag            = flag.String("temporal-tls-key", envOr("FACTORY_V2_TEMPORAL_TLS_KEY", ""), "Temporal mTLS client key PEM (defaults to cert path for bundle)")
		temporalCAFlag             = flag.String("temporal-tls-ca", envOr("FACTORY_V2_TEMPORAL_TLS_CA", ""), "Temporal TLS CA bundle PEM")
		artifactsURLFlag           = flag.String("artifacts-url", envOr("FACTORY_V2_ARTIFACTS_URL", ""), "factory-artifacts HTTP(S) base URL")
		artifactsTokenFlag         = flag.String("artifacts-token-file", envOr("FACTORY_V2_ARTIFACTS_TOKEN_FILE", ""), "Projected SA JWT path for factory-artifacts")
		artifactsActorHostFlag     = flag.String("artifacts-actor-host", envOr("FACTORY_V2_ARTIFACTS_ACTOR_HOST", ""), "Actor-facing FQDN for factory-artifacts egress policy")
		artifactsAudienceFlag      = flag.String("artifacts-audience", envOr("FACTORY_V2_ARTIFACTS_AUDIENCE", ""), "Actor JWT audience for factory-artifacts egress policy")
		brokerActorHostFlag        = flag.String("broker-actor-host", envOr("FACTORY_V2_BROKER_ACTOR_HOST", ""), "Actor-facing FQDN for factory-broker egress policy")
		sessionMeshActorHostFlag   = flag.String("session-mesh-actor-host", envOr("FACTORY_V2_SESSION_MESH_ACTOR_HOST", ""), "Actor-facing FQDN for session-mesh egress policy")
		sessionMeshAtespacesFlag   = flag.String("session-mesh-atespaces", envOr("FACTORY_V2_SESSION_MESH_ATESPACES", ""), "Comma-separated atespaces allowed to access session-mesh")
		remoteExecActorHostFlag    = flag.String("remote-exec-actor-host", envOr("FACTORY_V2_REMOTE_EXEC_ACTOR_HOST", ""), "Actor-facing FQDN for factory-bazel-remote egress policy")
		remoteExecPortFlag         = flag.Int("remote-exec-port", 0, "Port of factory-bazel-remote for the egress policy (default 8080)")
		remoteExecAudienceFlag     = flag.String("remote-exec-audience", envOr("FACTORY_V2_REMOTE_EXEC_AUDIENCE", ""), "Actor JWT audience for factory-bazel-remote egress policy")
		remoteExecAtespacesFlag    = flag.String("remote-exec-atespaces", envOr("FACTORY_V2_REMOTE_EXEC_ATESPACES", ""), "Comma-separated atespaces allowed to access factory-bazel-remote")
		factoryRunActorHostFlag    = flag.String("factory-run-actor-host", envOr("FACTORY_V2_FACTORY_RUN_ACTOR_HOST", ""), "Actor-facing FQDN for factory-run egress policy")
		factoryRunAudienceFlag     = flag.String("factory-run-audience", envOr("FACTORY_V2_FACTORY_RUN_AUDIENCE", ""), "Actor JWT audience for factory-run egress policy")
		factoryRunAtespacesFlag    = flag.String("factory-run-atespaces", envOr("FACTORY_V2_FACTORY_RUN_ATESPACES", ""), "Comma-separated atespaces allowed to access factory-run")
		observeActorHostFlag       = flag.String("factory-observe-actor-host", envOr("FACTORY_V2_FACTORY_OBSERVE_ACTOR_HOST", ""), "Actor-facing FQDN for factory-observe egress policy")
		observeAudienceFlag        = flag.String("factory-observe-audience", envOr("FACTORY_V2_FACTORY_OBSERVE_AUDIENCE", ""), "Actor JWT audience for factory-observe egress policy")
		observeAtespacesFlag       = flag.String("factory-observe-atespaces", envOr("FACTORY_V2_FACTORY_OBSERVE_ATESPACES", ""), "Comma-separated atespaces allowed to access factory-observe")
		ateEndpointFlag            = flag.String("ate-endpoint", envOr("FACTORY_V2_ATE_ENDPOINT", ""), "Agent Substrate ate-api-server gRPC endpoint")
		ateServerNameFlag          = flag.String("ate-server-name", envOr("FACTORY_V2_ATE_SERVER_NAME", ""), "Agent Substrate TLS server name")
		ateCAFlag                  = flag.String("ate-ca-file", envOr("FACTORY_V2_ATE_CA_FILE", ""), "Agent Substrate ClusterTrustBundle PEM path")
		ateTokenFlag               = flag.String("ate-token-file", envOr("FACTORY_V2_ATE_TOKEN_FILE", ""), "Projected SA JWT path for ate-api-server")
		metricsAddrFlag            = flag.String("metrics-addr", envOr("FACTORY_V2_METRICS_ADDR", ""), "HTTP listen address for /metrics, /healthz, /readyz")
		reviewBrokerURLFlag        = flag.String("review-broker-url", envOr("FACTORY_V2_REVIEW_BROKER_URL", ""), "factory-review-broker base URL")
		reviewBrokerTokenFlag      = flag.String("review-broker-token-file", envOr("FACTORY_V2_REVIEW_BROKER_TOKEN_FILE", ""), "Projected SA JWT path for factory-review-broker")
		brokerURLFlag              = flag.String("broker-url", envOr("FACTORY_V2_BROKER_URL", ""), "factory-broker base URL")
		brokerTokenFlag            = flag.String("broker-token-file", envOr("FACTORY_V2_BROKER_TOKEN_FILE", ""), "Projected SA JWT path for factory-broker")
		githubAPIBaseURLFlag       = flag.String("github-api-base-url", envOr("FACTORY_V2_GITHUB_API_BASE_URL", ""), "GitHub REST API base URL")
		modelVerifierURLFlag       = flag.String("model-verifier-url", envOr("FACTORY_V2_MODEL_VERIFIER_URL", ""), "Loopback model-verifier sidecar URL")
		reviewShadowModeFlag       = flag.Bool("review-shadow-mode", envBool("FACTORY_V2_REVIEW_SHADOW_MODE"), "Run review-apply in strict zero-write shadow mode")
		reviewQuotaPauseFlag       = flag.Bool("review-quota-pause-enabled", envBool("FACTORY_V2_REVIEW_QUOTA_PAUSE_ENABLED"), "Let a PR review wait while Claude quota is shed")
		reviewCheckNameFlag        = flag.String("review-check-name", envOr("FACTORY_V2_REVIEW_CHECK_NAME", ""), "GitHub check run name for factory review")
		reviewerTemplateFlag       = flag.String("reviewer-template", envOr("FACTORY_V2_REVIEWER_TEMPLATE", ""), "Default Substrate actor template for reviewer turns")
		reviewerAtespaceFlag       = flag.String("reviewer-atespace", envOr("FACTORY_V2_REVIEWER_ATESPACE", ""), "Default Substrate atespace for reviewer turns")
		reviewerPoolFlag           = flag.String("reviewer-pool", envOr("FACTORY_V2_REVIEWER_POOL", ""), "Default shared admission pool key for reviewer turns")
		reviewerModelFlag          = flag.String("reviewer-model", envOr("FACTORY_V2_REVIEWER_MODEL", ""), "Default reviewer LLM model")
		reviewerCLIFlag            = flag.String("reviewer-cli", envOr("FACTORY_V2_REVIEWER_CLI", ""), "Default reviewer agent CLI")
		semgrepAPIKeyFileFlag      = flag.String("semgrep-api-key-file", envOr("FACTORY_V2_SEMGREP_API_KEY_FILE", ""), "Optional Semgrep API key file path")
		semgrepCheckNameFlag       = flag.String("semgrep-check-name", envOr("FACTORY_V2_SEMGREP_CHECK_NAME", ""), "Optional Semgrep GitHub check name")
		pushGuardURLFlag           = flag.String("push-guard-url", envOr("FACTORY_V2_PUSH_GUARD_URL", ""), "factory-push-guard HTTPS short .svc URL")
		pushGuardTLSCertFlag       = flag.String("push-guard-tls-cert", envOr("FACTORY_V2_PUSH_GUARD_TLS_CERT", ""), "Push-guard mTLS client certificate PEM")
		pushGuardTLSKeyFlag        = flag.String("push-guard-tls-key", envOr("FACTORY_V2_PUSH_GUARD_TLS_KEY", ""), "Push-guard mTLS client key PEM")
		pushGuardTLSCAFlag         = flag.String("push-guard-tls-ca", envOr("FACTORY_V2_PUSH_GUARD_TLS_CA", ""), "Push-guard server CA bundle PEM")
		itsaplanURLFlag            = flag.String("itsaplan-url", envOr("FACTORY_V2_ITSAPLAN_URL", ""), "itsaplan API base URL")
		itsaplanKeyFileFlag        = flag.String("itsaplan-key-file", envOr("FACTORY_V2_ITSAPLAN_KEY_FILE", ""), "itsaplan API key file path")
		ciAttesterURLFlag          = flag.String("ci-attester-url", envOr("FACTORY_V2_CI_ATTESTER_URL", ""), "factory-ci-attester base URL for pr-checks before the push (author-apply)")
		ciAttesterTokenFlag        = flag.String("ci-attester-token-file", envOr("FACTORY_V2_CI_ATTESTER_TOKEN_FILE", ""), "Token file for factory-ci-attester")
		authorBaseRepoDirFlag      = flag.String("author-base-repo-dir", envOr("FACTORY_V2_AUTHOR_BASE_REPO_DIR", ""), "Optional local bare repository mirror for bundle verification")
		reconcileSchedulesFlag     = flag.Bool("reconcile-schedules", envBool("FACTORY_V2_RECONCILE_SCHEDULES"), "Idempotently reconcile Temporal Schedules on startup")
		schedulesPausedFlag        = flag.Bool("schedules-paused", envBool("FACTORY_V2_SCHEDULES_PAUSED"), "Create/update reconciled Temporal Schedules in paused state")
		factoryOrchestratorFlag    = flag.Bool("factory-orchestrator-enabled", envBool("FACTORY_V2_FACTORY_ORCHESTRATOR_ENABLED"), "Let the factory orchestrator pick the work instead of itsaplan-reconcile")
		intsecItsaplanKeyFileFlag  = flag.String("intsec-itsaplan-key-file", envOr("FACTORY_V2_INTSEC_ITSAPLAN_KEY_FILE", ""), "Private INTSEC project itsaplan API key file")
		homeFixItsaplanKeyFileFlag = flag.String("home-fix-itsaplan-key-file", envOr("FACTORY_V2_HOME_FIX_ITSAPLAN_KEY_FILE", ""), "Neutral HOME fix ticket itsaplan API key file")
	)
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	cfg, err := roles.LoadConfig(*configPath)
	if err != nil {
		logger.Error("load worker config failed", "err", err)
		os.Exit(1)
	}
	applyOverrides(&cfg, overrideValues{
		role:                   *roleFlag,
		namespace:              *namespaceFlag,
		taskQueue:              *taskQueueFlag,
		buildID:                *buildIDFlag,
		useBuildID:             *useBuildIDFlag,
		temporalAddr:           *temporalAddrFlag,
		temporalServerName:     *temporalServerNameFlag,
		temporalCert:           *temporalCertFlag,
		temporalKey:            *temporalKeyFlag,
		temporalCA:             *temporalCAFlag,
		artifactsURL:           *artifactsURLFlag,
		artifactsToken:         *artifactsTokenFlag,
		artifactsActorHost:     *artifactsActorHostFlag,
		artifactsAudience:      *artifactsAudienceFlag,
		brokerActorHost:        *brokerActorHostFlag,
		sessionMeshActorHost:   *sessionMeshActorHostFlag,
		sessionMeshAtespaces:   *sessionMeshAtespacesFlag,
		remoteExecActorHost:    *remoteExecActorHostFlag,
		remoteExecPort:         *remoteExecPortFlag,
		remoteExecAudience:     *remoteExecAudienceFlag,
		remoteExecAtespaces:    *remoteExecAtespacesFlag,
		factoryRunActorHost:    *factoryRunActorHostFlag,
		factoryRunAudience:     *factoryRunAudienceFlag,
		factoryRunAtespaces:    *factoryRunAtespacesFlag,
		observeActorHost:       *observeActorHostFlag,
		observeAudience:        *observeAudienceFlag,
		observeAtespaces:       *observeAtespacesFlag,
		ateEndpoint:            *ateEndpointFlag,
		ateServerName:          *ateServerNameFlag,
		ateCA:                  *ateCAFlag,
		ateToken:               *ateTokenFlag,
		metricsAddr:            *metricsAddrFlag,
		reviewBrokerURL:        *reviewBrokerURLFlag,
		reviewBrokerTokenFile:  *reviewBrokerTokenFlag,
		brokerURL:              *brokerURLFlag,
		brokerTokenFile:        *brokerTokenFlag,
		githubAPIBaseURL:       *githubAPIBaseURLFlag,
		modelVerifierURL:       *modelVerifierURLFlag,
		reviewShadowMode:       *reviewShadowModeFlag,
		reviewQuotaPause:       *reviewQuotaPauseFlag,
		reviewCheckName:        *reviewCheckNameFlag,
		reviewerTemplate:       *reviewerTemplateFlag,
		reviewerAtespace:       *reviewerAtespaceFlag,
		reviewerPool:           *reviewerPoolFlag,
		reviewerModel:          *reviewerModelFlag,
		reviewerCLI:            *reviewerCLIFlag,
		semgrepAPIKeyFile:      *semgrepAPIKeyFileFlag,
		semgrepCheckName:       *semgrepCheckNameFlag,
		pushGuardURL:           *pushGuardURLFlag,
		pushGuardTLSCert:       *pushGuardTLSCertFlag,
		pushGuardTLSKey:        *pushGuardTLSKeyFlag,
		pushGuardTLSCA:         *pushGuardTLSCAFlag,
		itsaplanURL:            *itsaplanURLFlag,
		itsaplanKeyFile:        *itsaplanKeyFileFlag,
		ciAttesterURL:          *ciAttesterURLFlag,
		ciAttesterTokenFile:    *ciAttesterTokenFlag,
		authorBaseRepoDir:      *authorBaseRepoDirFlag,
		reconcileSchedules:     *reconcileSchedulesFlag,
		schedulesPaused:        *schedulesPausedFlag,
		factoryOrchestrator:    *factoryOrchestratorFlag,
		intsecItsaplanKeyFile:  *intsecItsaplanKeyFileFlag,
		homeFixItsaplanKeyFile: *homeFixItsaplanKeyFileFlag,
	})
	if err := cfg.NormalizeAndValidate(); err != nil {
		logger.Error("invalid worker config", "err", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	reg := prometheus.NewRegistry()
	var ateClient ateapi.ControlClient
	var ateConn *grpc.ClientConn
	if cfg.ATEEndpoint != "" {
		ateConn, err = dialATE(cfg)
		if err != nil {
			logger.Error("dial ate-api-server failed", "err", err)
			os.Exit(1)
		}
		defer ateConn.Close()
		ateClient = ateapi.NewControlClient(ateConn)
	}

	if cfg.Role.IsRunner() && len(cfg.CensusTargets) > 0 {
		if ateClient == nil {
			logger.Error("runner role with censusTargets requires ateEndpoint")
			os.Exit(1)
		}
		targets := make([]census.Target, 0, len(cfg.CensusTargets))
		for _, t := range cfg.CensusTargets {
			targets = append(targets, census.Target{
				Atespace:      t.Atespace,
				PoolNamespace: t.PoolNamespace,
				Pool:          t.Pool,
				Spare:         t.Spare,
			})
		}
		exp := census.NewExporter(
			ateClient,
			targets,
			census.WithInterval(cfg.CensusInterval),
			census.WithMaxAge(cfg.CensusMaxAge),
			census.WithLogger(logger),
		)
		reg.MustRegister(exp)
		go exp.Run(ctx)
	}

	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	httpSrv := &http.Server{
		Addr:              cfg.MetricsAddr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("metrics server failed", "err", err)
		}
	}()
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
	}()

	temporalClient, err := dialTemporal(cfg)
	if err != nil {
		logger.Error("connect to Temporal failed", "err", err)
		os.Exit(1)
	}
	defer temporalClient.Close()

	workerOpts := worker.Options{
		Interceptors: []interceptor.WorkerInterceptor{payloadguard.NewInterceptor(payloadguard.NewGuardedDataConverter(nil))},
	}
	if err := versioning.Apply(&workerOpts, versioning.Options{
		BuildID:                 cfg.BuildID,
		UseBuildIDForVersioning: cfg.UseBuildIDForVersioning,
	}); err != nil {
		logger.Error("configure worker versioning failed", "err", err)
		os.Exit(1)
	}

	var meter author.BudgetMeter
	if cfg.Role == roles.RoleAuthorApply {
		endpoint, token, ca := os.Getenv("BROKER_METER_ENDPOINT"), os.Getenv("BROKER_METER_TOKEN_FILE"), os.Getenv("BROKER_METER_CA_FILE")
		if endpoint != "" || token != "" || ca != "" {
			var closeMeter func() error
			meter, closeMeter, err = author.NewBudgetMeter(endpoint, token, ca)
			if err != nil {
				logger.Error("configure budget meter failed", "err", err)
				os.Exit(1)
			}
			defer closeMeter()
		}
	}

	w := worker.New(temporalClient, cfg.TaskQueue, workerOpts)
	if err := registerRoleHandlersWithClient(w, cfg, ateClient, temporalClient, meter, reg); err != nil {
		logger.Error("register worker role handlers failed", "role", string(cfg.Role), "err", err)
		os.Exit(1)
	}

	if err := reconcileWorkerSchedules(ctx, schedules.WrapTemporalScheduleClient(temporalClient.ScheduleClient()), cfg, logger); err != nil {
		logger.Error("reconcile temporal schedules failed", "role", string(cfg.Role), "namespace", cfg.Namespace, "err", err)
		os.Exit(1)
	}

	// The other workflows do not need the singleton, so a failure stops nothing.
	// The next start of a worker tries again.
	if err := reconcileTreasuryWorkflow(ctx, temporalClient, cfg); err != nil {
		logger.Error("reconcile Treasury failed", "enabled", cfg.FactoryOrchestratorEnabled, "err", err)
	}
	if err := reconcileFactoryOrchestrator(ctx, temporalClient, cfg); err != nil {
		logger.Error("reconcile the factory orchestrator failed", "enabled", cfg.FactoryOrchestratorEnabled, "err", err)
	}

	logger.Info("starting factory v2 worker",
		"role", string(cfg.Role),
		"namespace", cfg.Namespace,
		"task_queue", cfg.TaskQueue,
		"build_id", workerOpts.BuildID,
		"build_id_versioning", workerOpts.UseBuildIDForVersioning,
	)

	errCh := make(chan error, 1)
	go func() {
		errCh <- w.Run(worker.InterruptCh())
	}()
	// The singleton answers only through a worker, so this cannot come before Run.
	go keepFactoryConfig(ctx, temporalClient, cfg, 30*time.Second)

	select {
	case <-ctx.Done():
		w.Stop()
	case err := <-errCh:
		if err != nil {
			logger.Error("temporal worker exited with error", "err", err)
			os.Exit(1)
		}
	}
}

func registerRoleHandlers(w worker.Worker, cfg roles.Config, ateClient ateapi.ControlClient) error {
	return registerRoleHandlersWithClient(w, cfg, ateClient, nil, nil, prometheus.NewRegistry())
}

func registerRoleHandlersWithClient(w worker.Worker, cfg roles.Config, ateClient ateapi.ControlClient, temporalClient workflowStarter, meter author.BudgetMeter, reg prometheus.Registerer) error {
	runnerActs := &activities.RunnerActivities{
		ATEClient:              ateClient,
		ArtifactsURL:           cfg.ArtifactsURL,
		ArtifactsTokenFile:     cfg.ArtifactsTokenFile,
		ArtifactsActorHost:     cfg.ArtifactsActorHost,
		ArtifactsAudience:      cfg.ArtifactsAudience,
		BrokerActorHost:        cfg.BrokerActorHost,
		SessionMeshActorHost:   cfg.SessionMeshActorHost,
		SessionMeshAtespaces:   cfg.SessionMeshAtespaces,
		AllowIntsecSessionMesh: cfg.Role == roles.RoleIntsecRunner,
		RemoteExecActorHost:    cfg.RemoteExecActorHost,
		RemoteExecPort:         cfg.RemoteExecPort,
		RemoteExecAudience:     cfg.RemoteExecAudience,
		RemoteExecAtespaces:    cfg.RemoteExecAtespaces,
		FactoryRunActorHost:    cfg.FactoryRunActorHost,
		FactoryRunAudience:     cfg.FactoryRunAudience,
		FactoryRunAtespaces:    cfg.FactoryRunAtespaces,

		FactoryObserveActorHost: cfg.FactoryObserveActorHost,
		FactoryObserveAudience:  cfg.FactoryObserveAudience,
		FactoryObserveAtespaces: cfg.FactoryObserveAtespaces,
	}

	switch cfg.Role {
	case roles.RoleAuthorRunner:
		w.RegisterWorkflow(workflows.WorkItemWorkflow)
		w.RegisterWorkflow(workflows.FeatureWorkflow)
		w.RegisterWorkflow(workflows.FactoryOrchestratorWorkflow)
		w.RegisterWorkflow(workflows.TreasuryWorkflow)
		w.RegisterWorkflow(workflows.ExperimentWorkflow)
		w.RegisterWorkflow(workflows.PerfOrchestratorWorkflow)
		w.RegisterWorkflow(workflows.ScheduledPassWorkflow)
		w.RegisterWorkflow(workflows.PilotTurnWorkflow)
		w.RegisterActivity(runnerActs)
		passActs := buildAuthorRunnerPassActivities(cfg, ateClient)
		w.RegisterActivity(passActs.ExecuteControlPlanePass)
	case roles.RoleReviewerRunner:
		w.RegisterWorkflow(workflows.PRReviewWorkflow)
		w.RegisterWorkflow(workflows.PilotTurnWorkflow)
		w.RegisterActivity(runnerActs)
	case roles.RoleIntsecRunner:
		intsecRunnerActs, err := buildIntsecRunnerActivities(cfg, runnerActs, ateClient)
		if err != nil {
			return err
		}
		w.RegisterWorkflow(workflows.ScheduledPassWorkflow)
		w.RegisterWorkflow(workflows.PilotTurnWorkflow)
		w.RegisterActivity(intsecRunnerActs)
		w.RegisterActivity(runnerActs)
	case roles.RoleAuthorApply:
		authorActs, err := buildAuthorApplyActivities(cfg)
		if err != nil {
			return err
		}
		authorActs.Meter = meter
		authorActs.Treasury = &liveTreasuryClient{Temporal: temporalClient}
		authorActs.WorkItems = &liveWorkItemRunner{Temporal: temporalClient, GitHub: authorActs.GitHub}
		authorActs.Features = &liveFeatureRunner{Temporal: temporalClient}
		authorActs.Runs = &liveRunLister{Temporal: temporalClient}
		authorActs.Perf = &livePerfWaker{Temporal: temporalClient}
		authorActs.Experiments, authorActs.Contracts = &liveExperimentRunner{Temporal: temporalClient}, parsePerfContract
		authorActs.Outcomes = author.NewOutcomeMetrics(reg)
		if base := prometheusURL(); base != "" {
			authorActs.Pressure = pressure.PrometheusProvider{URL: base}
		}
		if base := strings.TrimRight(strings.TrimSpace(cfg.BrokerURL), "/"); base != "" {
			authorActs.Quota = &liveBrokerQuotaClient{BaseURL: base, TokenFile: cfg.BrokerTokenFile}
		}
		w.RegisterActivity(authorActs)
		ledger, _ := authorActs.Artifacts.(experiment.Ledger)
		w.RegisterActivity(&experiment.Activities{
			Artifacts: authorActs.Artifacts, Runner: &liveEvaluatorRunner{Temporal: temporalClient, Grants: runnerActs}, Ledger: ledger, Author: authorActs,
			Budget: authorActs, MeterSettle: meterSettle,
		})
		passActs := buildAuthorApplyPassActivities(cfg, temporalClient, meter, newOutcomeAuditorMetrics(reg))
		passActs.ClusterIncidents = buildClusterIncidents(cfg, temporalClient, func() *clusterop.IncidentMetrics { return clusterop.NewIncidentMetrics(reg) })
		w.RegisterActivity(passActs)
		w.RegisterActivity(runnerActs.ExecuteScheduledPass)
	case roles.RoleReviewApply:
		reviewer, err := buildPRReviewer(cfg, clusterop.NewReviewMetrics(reg))
		if err != nil {
			return err
		}
		if reviewer.GoalTracker == nil {
			slog.Warn("review-apply skips the goal check because the itsaplan URL is empty")
		}
		w.RegisterActivity(reviewer)
		w.RegisterActivity(runnerActs.ExecuteScheduledPass)
	case roles.RoleIntsecApply:
		intsecApplyActs, err := buildIntsecApplyActivities(cfg)
		if err != nil {
			return err
		}
		w.RegisterActivity(intsecApplyActs)
		w.RegisterActivity(runnerActs.ExecuteScheduledPass)
	default:
		return fmt.Errorf("unsupported worker role %q", cfg.Role)
	}
	return nil
}

func reconcileWorkerSchedules(ctx context.Context, sc schedules.ScheduleClient, cfg roles.Config, logger *slog.Logger) error {
	if !cfg.ReconcileSchedules {
		return nil
	}
	if cfg.Role != roles.RoleAuthorRunner && cfg.Role != roles.RoleIntsecRunner {
		return nil
	}
	var paused []string
	if cfg.FactoryOrchestratorEnabled {
		paused = []string{schedules.PassItsaplanReconcile}
	}
	res, err := schedules.ReconcileSchedules(ctx, sc, schedules.ReconcileSchedulesOptions{
		PausedPasses: paused,
		Namespace:    cfg.Namespace,
		Paused:       cfg.SchedulesPaused,
	})
	if err != nil {
		return err
	}
	if logger != nil {
		logger.Info("reconciled factory v2 temporal schedules",
			"role", string(cfg.Role),
			"namespace", cfg.Namespace,
			"paused", cfg.SchedulesPaused,
			"created", res.Created,
			"updated", res.Updated,
			"retired", res.Retired,
		)
		if len(res.PausedByPerson) > 0 {
			logger.Warn("a person paused these passes, and they stay paused", "passes", res.PausedByPerson)
		}
	}
	return nil
}

func buildAuthorApplyActivities(cfg roles.Config) (*author.AuthorApplyActivities, error) {
	var tokenSrc author.TokenSource
	if brokerBase := strings.TrimRight(strings.TrimSpace(cfg.BrokerURL), "/"); brokerBase != "" {
		tokenSrc = &review.BrokerTokenSource{
			BaseURL:    brokerBase,
			TokenPath:  "/github/connector-token",
			BearerFile: cfg.BrokerTokenFile,
		}
	}
	var artifactsStore author.AuthorArtifactsStore
	var fencingClient author.WorkItemFencingClient
	if strings.TrimSpace(cfg.ArtifactsURL) != "" {
		artifactsStore = &author.HTTPArtifactsAdapter{
			Store: &review.HTTPArtifactsStore{
				BaseURL:   cfg.ArtifactsURL,
				TokenFile: cfg.ArtifactsTokenFile,
			},
		}
		fencingClient = &author.HTTPWorkItemFencingClient{
			BaseURL:   cfg.ArtifactsURL,
			TokenFile: cfg.ArtifactsTokenFile,
		}
	}
	var pushGuard author.GuardedPusher
	if strings.TrimSpace(cfg.PushGuardTLSCert) != "" || strings.TrimSpace(cfg.PushGuardTLSCA) != "" || strings.TrimSpace(cfg.PushGuardURL) != "" {
		pg, err := author.NewPushGuardClient(author.PushGuardConfig{
			URL:            cfg.PushGuardURL,
			ClientCertFile: cfg.PushGuardTLSCert,
			ClientKeyFile:  cfg.PushGuardTLSKey,
			CAFile:         cfg.PushGuardTLSCA,
			Tokens:         tokenSrc,
		})
		if err != nil {
			return nil, fmt.Errorf("configure author-apply push-guard client: %w", err)
		}
		pushGuard = pg
	}
	var tracker author.KeyedTrackerClient
	if strings.TrimSpace(cfg.ItsaplanURL) != "" {
		tracker = &author.ItsaplanClient{
			BaseURL:    cfg.ItsaplanURL,
			APIKeyFile: cfg.ItsaplanKeyFile,
		}
	}
	ghClient := &author.HTTPGitHubClient{
		BaseURL:         cfg.GitHubAPIBaseURL,
		Tokens:          tokenSrc,
		RequiredChecks:  cfg.RequiredChecks,
		ReviewCheckName: cfg.ReviewCheckName,
	}
	var rulesLoader func(ctx context.Context, req review.RulesRequest) (review.BaseRules, error)
	if tokenSrc != nil {
		reader := &review.HTTPGitHubClient{BaseURL: cfg.GitHubAPIBaseURL, Tokens: tokenSrc}
		rulesLoader = func(ctx context.Context, req review.RulesRequest) (review.BaseRules, error) {
			return review.LoadBaseRules(ctx, reader, req)
		}
	}
	acts := &author.AuthorApplyActivities{
		Artifacts:   artifactsStore,
		Fencing:     fencingClient,
		GitHub:      ghClient,
		PushGuard:   pushGuard,
		Tracker:     tracker,
		Tokens:      tokenSrc,
		BaseRepoDir: cfg.AuthorBaseRepoDir,
		RulesLoader: rulesLoader,
		// The same lists as in buildReviewApplyActivities, or no hash is equal.
		ReviewPolicy: review.GatePolicy{HumanApprovers: cfg.HumanApprovers, TrustedCommenters: cfg.TrustedCommenters},
	}
	// An empty list trusts each commenter, so it gives the reviewer no comments.
	if tokenSrc != nil && len(cfg.TrustedCommenters) > 0 {
		acts.Comments = &review.HTTPGitHubClient{BaseURL: cfg.GitHubAPIBaseURL, Tokens: tokenSrc}
	}
	if base := strings.TrimSpace(cfg.CIAttesterURL); base != "" {
		acts.CandidateCI = &author.HTTPCandidateCI{BaseURL: base, TokenFile: cfg.CIAttesterTokenFile}
	}
	return acts, nil
}

func buildAuthorRunnerPassActivities(cfg roles.Config, ateClient ateapi.ControlClient) *schedules.PassActivities {
	atespaces := cfg.OrphanAtespaces
	if len(atespaces) == 0 {
		raw := make([]string, 0, len(cfg.CensusTargets))
		for _, t := range cfg.CensusTargets {
			if sp := strings.TrimSpace(t.Atespace); sp != "" && sp != intsec.Atespace {
				raw = append(raw, sp)
			}
		}
		atespaces = filterAuthorRunnerSweepAtespaces(raw)
	}
	var grants schedules.ActiveGrantLister
	if strings.TrimSpace(cfg.ArtifactsURL) != "" {
		grants = &httpActiveGrantLister{
			BaseURL:   cfg.ArtifactsURL,
			TokenFile: cfg.ArtifactsTokenFile,
		}
	}
	return &schedules.PassActivities{
		OrphanSweeper: &schedules.OrphanSweeper{
			ATEClient: ateClient,
			Grants:    grants,
		},
		DefaultAtespaces: atespaces,
	}
}

func buildAuthorApplyPassActivities(cfg roles.Config, temporalClient workflowStarter, meter author.BudgetMeter, metrics *outcomeAuditorMetrics) *schedules.PassActivities {
	var tokenSrc author.TokenSource
	var quotaClient *liveBrokerQuotaClient
	if brokerBase := strings.TrimRight(strings.TrimSpace(cfg.BrokerURL), "/"); brokerBase != "" {
		tokenSrc = &review.BrokerTokenSource{
			BaseURL:    brokerBase,
			TokenPath:  "/github/connector-token",
			BearerFile: cfg.BrokerTokenFile,
		}
		quotaClient = &liveBrokerQuotaClient{
			BaseURL:   brokerBase,
			TokenFile: cfg.BrokerTokenFile,
		}
	}
	ghREST := &liveGitHubREST{
		BaseURL: cfg.GitHubAPIBaseURL,
		Tokens:  tokenSrc,
	}
	var trackerREST *liveItsaplanREST
	var keyedTracker *author.ItsaplanClient
	if strings.TrimSpace(cfg.ItsaplanURL) != "" {
		trackerREST = &liveItsaplanREST{
			BaseURL:    cfg.ItsaplanURL,
			APIKeyFile: cfg.ItsaplanKeyFile,
		}
		keyedTracker = &author.ItsaplanClient{
			BaseURL:    cfg.ItsaplanURL,
			APIKeyFile: cfg.ItsaplanKeyFile,
		}
	}
	var artifactsStore *review.HTTPArtifactsStore
	if strings.TrimSpace(cfg.ArtifactsURL) != "" {
		artifactsStore = &review.HTTPArtifactsStore{
			BaseURL:   cfg.ArtifactsURL,
			TokenFile: cfg.ArtifactsTokenFile,
		}
	}
	auditor := &httpOutcomeAuditorClient{BaseURL: cfg.ArtifactsURL, TokenFile: cfg.ArtifactsTokenFile}
	det := liveDeterministicPassRunner{}
	acts := &schedules.PassActivities{
		GitHubReconciler: &liveGitHubReconciler{
			GitHub:   ghREST,
			Temporal: temporalClient,
			Owner:    defaultRepoOwner,
			Repo:     defaultRepoName,
		},
		ItsaplanReconciler: &liveItsaplanReconciler{
			Meter:               meter,
			Keyed:               keyedTracker,
			Tracker:             trackerREST,
			GitHub:              ghREST,
			Temporal:            temporalClient,
			Quota:               quotaClient,
			CodexMaxUsedPercent: cfg.CodexCoderMaxUsedPercent,
			Project:             defaultHomeProject,
			Repo:                defaultRepoFull,
			BaseBranch:          defaultBaseBranch,
			MaxPerTick:          1,
			MaxConcurrent:       2,
		},
		SessionMerges: &schedules.SessionMergeScanner{
			Store:      newMemSessionMergeStore(ghREST, defaultRepoFull),
			GitHub:     &liveSessionMergeGitHub{GitHub: ghREST},
			Tracker:    &liveSessionMergeTracker{Tracker: trackerREST, Keyed: keyedTracker},
			Binding:    "homelab",
			Repo:       defaultRepoFull,
			BaseBranch: defaultBaseBranch,
		},
		SyncOutcomes: func(ctx context.Context, cursor string) (string, error) {
			return auditor.sync(ctx, ghREST, metrics, cursor)
		},
		EscapedDefects: &schedules.EscapeDefectScanner{
			Store:    auditor,
			GitHub:   &liveEscapeGitHub{GitHub: ghREST},
			MaxPages: 2,
		},
		FixVerdicts: &schedules.FixVerdictRunner{
			Store:    auditor,
			Releases: auditor,
			GitHub:   liveFixGitHub{ghREST},
			Tracker:  liveFixTracker{Tracker: trackerREST, Keyed: keyedTracker, Outcome: auditor},
			Project:  defaultHomeProject,
			Repo:     defaultRepoFull,
			ChartDir: factoryChartDir,
		},
		TLAChecker:    det,
		SemgrepSyncer: det,
		AgentBackend: &liveAgentPassBackend{
			Outcome:             auditor,
			Metrics:             metrics,
			GitHub:              ghREST,
			Tracker:             trackerREST,
			Keyed:               keyedTracker,
			BosunNotifyURL:      os.Getenv("BOSUN_NOTIFY_URL"),
			Artifacts:           artifactsStore,
			Quota:               quotaClient,
			CodexMaxUsedPercent: cfg.CodexScheduledMaxUsedPercent,
			ClaudeShedOnWarning: cfg.ClaudeShedOnWarning,
		},
	}
	if cfg.FactoryOrchestratorEnabled {
		acts.ItsaplanReconciler = pausedItsaplanReconciler{}
	}
	return acts
}

func buildIntsecRunnerActivities(cfg roles.Config, runnerActs *activities.RunnerActivities, ateClient ateapi.ControlClient) (*intsec.RunnerActivities, error) {
	if err := intsec.GuardNamespace(cfg.Namespace); err != nil {
		return nil, err
	}
	bucket := strings.TrimSpace(cfg.IntsecBundleBucket)
	if bucket == "" {
		bucket = intsec.BundleBucket
	}
	domain := intsec.DomainConfig{
		Namespace:          cfg.Namespace,
		Atespace:           intsec.Atespace,
		BundleBucket:       bucket,
		ArtifactsURL:       cfg.ArtifactsURL,
		ArtifactsActorHost: cfg.ArtifactsActorHost,
		ArtifactsAudience:  cfg.ArtifactsAudience,
	}
	if strings.TrimSpace(cfg.ArtifactsURL) != "" {
		if err := intsec.ValidateRunnerDomain(domain, false); err != nil {
			return nil, err
		}
	}
	var grants schedules.ActiveGrantLister
	if strings.TrimSpace(cfg.ArtifactsURL) != "" {
		grants = &httpActiveGrantLister{
			BaseURL:   cfg.ArtifactsURL,
			TokenFile: cfg.ArtifactsTokenFile,
		}
	}
	return &intsec.RunnerActivities{
		Domain: domain,
		Runner: runnerActs,
		OrphanSweeper: &schedules.OrphanSweeper{
			ATEClient: ateClient,
			Grants:    grants,
		},
	}, nil
}

func buildIntsecApplyActivities(cfg roles.Config) (*intsec.ApplyActivities, error) {
	if err := intsec.GuardNamespace(cfg.Namespace); err != nil {
		return nil, err
	}
	bucket := strings.TrimSpace(cfg.IntsecBundleBucket)
	if bucket == "" {
		bucket = intsec.BundleBucket
	}
	domain := intsec.DomainConfig{
		Namespace:       cfg.Namespace,
		Atespace:        intsec.Atespace,
		BundleBucket:    bucket,
		ArtifactsURL:    cfg.ArtifactsURL,
		IntsecProject:   cfg.IntsecProject,
		HomeFixProject:  cfg.HomeFixProject,
		IntsecAgentKey:  cfg.IntsecAgentKey,
		HomeFixAgentKey: cfg.HomeFixAgentKey,
	}
	var artifactsStore intsec.IntsecArtifactsStore
	if strings.TrimSpace(cfg.ArtifactsURL) != "" {
		if err := intsec.ValidateApplyDomain(domain, false); err != nil {
			return nil, err
		}
		artifactsStore = &intsec.HTTPArtifactsStore{
			BaseURL:   cfg.ArtifactsURL,
			TokenFile: cfg.ArtifactsTokenFile,
		}
	}
	var intsecStore intsec.IntsecTracker
	var homeFixes intsec.HomeFixTracker
	if strings.TrimSpace(cfg.ItsaplanURL) != "" {
		if strings.TrimSpace(cfg.IntsecItsaplanKeyFile) != "" {
			intsecStore = &liveIntsecTracker{
				REST: &liveItsaplanREST{
					BaseURL:    cfg.ItsaplanURL,
					APIKeyFile: cfg.IntsecItsaplanKeyFile,
				},
				Keyed: &author.ItsaplanClient{
					BaseURL:    cfg.ItsaplanURL,
					APIKeyFile: cfg.IntsecItsaplanKeyFile,
				},
			}
		}
		if strings.TrimSpace(cfg.HomeFixItsaplanKeyFile) != "" {
			homeFixes = &liveHomeFixTracker{
				REST: &liveItsaplanREST{
					BaseURL:    cfg.ItsaplanURL,
					APIKeyFile: cfg.HomeFixItsaplanKeyFile,
				},
				Keyed: &author.ItsaplanClient{
					BaseURL:    cfg.ItsaplanURL,
					APIKeyFile: cfg.HomeFixItsaplanKeyFile,
				},
			}
		}
	}
	return &intsec.ApplyActivities{
		Domain:       domain,
		Artifacts:    artifactsStore,
		IntsecStore:  intsecStore,
		HomeFixes:    homeFixes,
		AuditStore:   liveAuditFindingRecorder{},
		SyncLabel:    cfg.IntsecSyncLabel,
		DismissLabel: cfg.IntsecDismissLabel,
		Assignee:     cfg.IntsecAssignee,
		MaxIssues:    cfg.IntsecMaxIssues,
	}, nil
}

func buildReviewApplyActivities(cfg roles.Config) *review.ReviewApplyActivities {
	var tokenSrc review.TokenSource
	var commentProxyURL, lineCommentURL string
	if brokerBase := strings.TrimRight(strings.TrimSpace(cfg.ReviewBrokerURL), "/"); brokerBase != "" {
		tokenSrc = &review.BrokerTokenSource{
			BaseURL:    brokerBase,
			BearerFile: cfg.ReviewBrokerTokenFile,
		}
		commentProxyURL = brokerBase + "/github/reviewer-comments"
		lineCommentURL = brokerBase + "/github/reviewer-review-comments"
	}
	ghClient := &review.HTTPGitHubClient{
		BaseURL:                cfg.GitHubAPIBaseURL,
		Tokens:                 tokenSrc,
		CommentProxyURL:        commentProxyURL,
		LineCommentURL:         lineCommentURL,
		CommentProxyBearerFile: cfg.ReviewBrokerTokenFile,
	}
	var artifactsStore review.ArtifactsStore
	if strings.TrimSpace(cfg.ArtifactsURL) != "" {
		artifactsStore = &review.HTTPArtifactsStore{
			BaseURL:   cfg.ArtifactsURL,
			TokenFile: cfg.ArtifactsTokenFile,
		}
	}
	// The tiers are for Claude: another CLI has one model for each PR.
	var codeModel string
	if strings.EqualFold(cfg.ReviewerCLI, "claude") {
		codeModel = review.CodeReviewModel
	}
	var claudeQuota review.ClaudeQuota
	var fallback *review.CodexFallback
	if brokerBase := strings.TrimRight(strings.TrimSpace(cfg.BrokerURL), "/"); cfg.ReviewQuotaPause && brokerBase != "" {
		quota := &liveBrokerQuotaClient{BaseURL: brokerBase, TokenFile: cfg.BrokerTokenFile}
		claudeQuota = quota
		fallback = &review.CodexFallback{
			Template: review.CodexFallbackTemplate,
			Model:    review.CodexFallbackModel,
			Quota:    quota,
		}
	}
	var modelVerifier review.ModelVerifier
	if strings.TrimSpace(cfg.ModelVerifierURL) != "" {
		modelVerifier = &review.HTTPModelVerifier{
			Endpoint: cfg.ModelVerifierURL,
		}
	}
	var semgrepCfg *review.SemgrepConfig
	if strings.TrimSpace(cfg.SemgrepCheckName) != "" && cfg.SemgrepAppID > 0 {
		semgrepCfg = &review.SemgrepConfig{
			AppID:     cfg.SemgrepAppID,
			CheckName: cfg.SemgrepCheckName,
		}
	}
	var resident *review.ResidentReviewer
	if cfg.ReviewResidentEnabled {
		resident = &review.ResidentReviewer{Pool: cfg.ReviewResidentPool, Template: cfg.ReviewResidentTemplate}
	}
	var tracker review.GoalTracker
	if url := strings.TrimSpace(cfg.ItsaplanURL); url != "" {
		tracker = &review.HTTPGoalTracker{BaseURL: url, APIKeyFile: cfg.ItsaplanKeyFile}
	}
	return &review.ReviewApplyActivities{
		GoalTracker:        tracker,
		Resident:           resident,
		GitHubReader:       ghClient,
		GitHubWriter:       ghClient,
		Artifacts:          artifactsStore,
		FullCheckout:       cfg.ReviewFullCheckout,
		CandidateCIEnabled: cfg.ReviewCandidateCI,
		Tokens:             tokenSrc,
		ModelVerifier:      modelVerifier,
		ClaudeQuota:        claudeQuota,
		CheckName:          cfg.ReviewCheckName,
		DefaultShadowMode:  cfg.ReviewShadowMode,
		ReviewerAtespace:   cfg.ReviewerAtespace,
		ReviewerTemplate:   cfg.ReviewerTemplate,
		ReviewerPool:       cfg.ReviewerPool,
		ReviewerModel:      cfg.ReviewerModel,
		ReviewerCLI:        cfg.ReviewerCLI,
		CodeReviewerModel:  codeModel,
		CodexFallback:      fallback,
		Policy: review.GatePolicy{
			HumanApprovers:        cfg.HumanApprovers,
			HumanGatePaths:        cfg.HumanGatePaths,
			HumanGateLabels:       cfg.HumanGateLabels,
			TrustedCommenters:     cfg.TrustedCommenters,
			ReviewBaseBranches:    cfg.ReviewBaseBranches,
			ReviewAuthors:         cfg.ReviewAuthors,
			SkipLabels:            cfg.SkipLabels,
			GeneratedPaths:        cfg.GeneratedPaths,
			MaxDiffLines:          cfg.MaxDiffLines,
			MaxDiffFiles:          cfg.MaxDiffFiles,
			RequiredCheckAppID:    cfg.RequiredCheckAppID,
			ReviewAppID:           cfg.ReviewAppID,
			AuthorApprovedEnabled: cfg.AuthorApproved,
			RequiredChecks:        cfg.RequiredChecks,
			Semgrep:               semgrepCfg,
		},
	}
}

// dialTemporal connects with the certificate and the payload guard of a worker.
func dialTemporal(cfg roles.Config) (client.Client, error) {
	guardedDC := payloadguard.NewGuardedDataConverter(nil)
	opts := client.Options{
		HostPort:      cfg.TemporalAddress,
		Namespace:     cfg.Namespace,
		DataConverter: guardedDC,
		Interceptors:  []interceptor.ClientInterceptor{payloadguard.NewInterceptor(guardedDC)},
	}
	if cfg.TemporalTLSCert != "" || cfg.TemporalTLSCA != "" {
		tlsCfg, err := buildTemporalTLS(cfg)
		if err != nil {
			return nil, fmt.Errorf("configure Temporal TLS: %w", err)
		}
		opts.ConnectionOptions = client.ConnectionOptions{TLS: tlsCfg}
	}
	c, err := client.Dial(opts)
	if err != nil {
		return nil, fmt.Errorf("dial Temporal: %w", err)
	}
	return c, nil
}

func buildTemporalTLS(cfg roles.Config) (*tls.Config, error) {
	keyPath := cfg.TemporalTLSKey
	if keyPath == "" {
		keyPath = cfg.TemporalTLSCert
	}
	var rootCAs *x509.CertPool
	if cfg.TemporalTLSCA != "" {
		raw, err := os.ReadFile(cfg.TemporalTLSCA)
		if err != nil {
			return nil, fmt.Errorf("read Temporal CA %q: %w", cfg.TemporalTLSCA, err)
		}
		rootCAs = x509.NewCertPool()
		if !rootCAs.AppendCertsFromPEM(raw) {
			return nil, fmt.Errorf("parse Temporal CA %q", cfg.TemporalTLSCA)
		}
	}
	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS13,
		ServerName: cfg.TemporalServerName,
		RootCAs:    rootCAs,
	}
	if cfg.TemporalTLSCert != "" {
		// Validate cert is readable on startup and reload dynamically on rotation.
		if _, err := tls.LoadX509KeyPair(cfg.TemporalTLSCert, keyPath); err != nil {
			return nil, fmt.Errorf("load Temporal client cert: %w", err)
		}
		certPath := cfg.TemporalTLSCert
		tlsCfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			cert, err := tls.LoadX509KeyPair(certPath, keyPath)
			if err != nil {
				return nil, err
			}
			return &cert, nil
		}
	}
	return tlsCfg, nil
}

type bearerTokenFile struct{ path string }

func (b bearerTokenFile) GetRequestMetadata(_ context.Context, _ ...string) (map[string]string, error) {
	if b.path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(b.path)
	if err != nil {
		return nil, fmt.Errorf("read bearer token %q: %w", b.path, err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return nil, errors.New("bearer token file is empty")
	}
	return map[string]string{"authorization": "Bearer " + token}, nil
}

func (b bearerTokenFile) RequireTransportSecurity() bool { return true }

func dialATE(cfg roles.Config) (*grpc.ClientConn, error) {
	if cfg.ATECAFile == "" {
		return nil, errors.New("ateCaFile is required when ateEndpoint is set")
	}
	raw, err := os.ReadFile(cfg.ATECAFile)
	if err != nil {
		return nil, fmt.Errorf("read ATE CA %q: %w", cfg.ATECAFile, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(raw) {
		return nil, fmt.Errorf("parse ATE CA %q", cfg.ATECAFile)
	}
	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS13,
		ServerName: cfg.ATEServerName,
		RootCAs:    pool,
	}
	opts := []grpc.DialOption{
		grpc.WithTransportCredentials(credentials.NewTLS(tlsCfg)),
	}
	if cfg.ATETokenFile != "" {
		opts = append(opts, grpc.WithPerRPCCredentials(bearerTokenFile{path: cfg.ATETokenFile}))
	}
	return grpc.NewClient(cfg.ATEEndpoint, opts...)
}

type overrideValues struct {
	role                   string
	namespace              string
	taskQueue              string
	buildID                string
	useBuildID             bool
	temporalAddr           string
	temporalServerName     string
	temporalCert           string
	temporalKey            string
	temporalCA             string
	artifactsURL           string
	artifactsToken         string
	artifactsActorHost     string
	artifactsAudience      string
	brokerActorHost        string
	sessionMeshActorHost   string
	sessionMeshAtespaces   string
	remoteExecActorHost    string
	remoteExecPort         int
	remoteExecAudience     string
	remoteExecAtespaces    string
	factoryRunActorHost    string
	factoryRunAudience     string
	factoryRunAtespaces    string
	observeActorHost       string
	observeAudience        string
	observeAtespaces       string
	ateEndpoint            string
	ateServerName          string
	ateCA                  string
	ateToken               string
	metricsAddr            string
	reviewBrokerURL        string
	reviewBrokerTokenFile  string
	brokerURL              string
	brokerTokenFile        string
	githubAPIBaseURL       string
	modelVerifierURL       string
	reviewShadowMode       bool
	reviewQuotaPause       bool
	reviewCheckName        string
	reviewerTemplate       string
	reviewerAtespace       string
	reviewerPool           string
	reviewerModel          string
	reviewerCLI            string
	semgrepAPIKeyFile      string
	semgrepCheckName       string
	pushGuardURL           string
	pushGuardTLSCert       string
	pushGuardTLSKey        string
	pushGuardTLSCA         string
	itsaplanURL            string
	itsaplanKeyFile        string
	ciAttesterURL          string
	ciAttesterTokenFile    string
	authorBaseRepoDir      string
	reconcileSchedules     bool
	schedulesPaused        bool
	factoryOrchestrator    bool
	intsecItsaplanKeyFile  string
	homeFixItsaplanKeyFile string
}

func applyOverrides(cfg *roles.Config, o overrideValues) {
	if o.role != "" {
		cfg.Role = roles.Role(o.role)
	}
	if o.namespace != "" {
		cfg.Namespace = o.namespace
	}
	if o.taskQueue != "" {
		cfg.TaskQueue = o.taskQueue
	}
	if o.buildID != "" {
		cfg.BuildID = o.buildID
	}
	if o.useBuildID {
		cfg.UseBuildIDForVersioning = true
	}
	if o.temporalAddr != "" {
		cfg.TemporalAddress = o.temporalAddr
	}
	if o.temporalServerName != "" {
		cfg.TemporalServerName = o.temporalServerName
	}
	if o.temporalCert != "" {
		cfg.TemporalTLSCert = o.temporalCert
	}
	if o.temporalKey != "" {
		cfg.TemporalTLSKey = o.temporalKey
	}
	if o.temporalCA != "" {
		cfg.TemporalTLSCA = o.temporalCA
	}
	if o.artifactsURL != "" {
		cfg.ArtifactsURL = o.artifactsURL
	}
	if o.artifactsToken != "" {
		cfg.ArtifactsTokenFile = o.artifactsToken
	}
	if o.artifactsActorHost != "" {
		cfg.ArtifactsActorHost = o.artifactsActorHost
	}
	if o.artifactsAudience != "" {
		cfg.ArtifactsAudience = o.artifactsAudience
	}
	if o.brokerActorHost != "" {
		cfg.BrokerActorHost = o.brokerActorHost
	}
	if o.sessionMeshActorHost != "" {
		cfg.SessionMeshActorHost = o.sessionMeshActorHost
	}
	if o.sessionMeshAtespaces != "" {
		cfg.SessionMeshAtespaces = splitList(o.sessionMeshAtespaces)
	}
	if o.remoteExecActorHost != "" {
		cfg.RemoteExecActorHost = o.remoteExecActorHost
	}
	if o.remoteExecPort != 0 {
		cfg.RemoteExecPort = o.remoteExecPort
	}
	if o.remoteExecAudience != "" {
		cfg.RemoteExecAudience = o.remoteExecAudience
	}
	if o.remoteExecAtespaces != "" {
		cfg.RemoteExecAtespaces = splitList(o.remoteExecAtespaces)
	}
	if o.factoryRunActorHost != "" {
		cfg.FactoryRunActorHost = o.factoryRunActorHost
	}
	if o.factoryRunAudience != "" {
		cfg.FactoryRunAudience = o.factoryRunAudience
	}
	if o.factoryRunAtespaces != "" {
		cfg.FactoryRunAtespaces = splitList(o.factoryRunAtespaces)
	}
	if o.observeActorHost != "" {
		cfg.FactoryObserveActorHost = o.observeActorHost
	}
	if o.observeAudience != "" {
		cfg.FactoryObserveAudience = o.observeAudience
	}
	if o.observeAtespaces != "" {
		cfg.FactoryObserveAtespaces = splitList(o.observeAtespaces)
	}
	if o.ateEndpoint != "" {
		cfg.ATEEndpoint = o.ateEndpoint
	}
	if o.ateServerName != "" {
		cfg.ATEServerName = o.ateServerName
	}
	if o.ateCA != "" {
		cfg.ATECAFile = o.ateCA
	}
	if o.ateToken != "" {
		cfg.ATETokenFile = o.ateToken
	}
	if o.metricsAddr != "" {
		cfg.MetricsAddr = o.metricsAddr
	}
	if o.reviewBrokerURL != "" {
		cfg.ReviewBrokerURL = o.reviewBrokerURL
	}
	if o.reviewBrokerTokenFile != "" {
		cfg.ReviewBrokerTokenFile = o.reviewBrokerTokenFile
	}
	if o.brokerURL != "" {
		cfg.BrokerURL = o.brokerURL
	}
	if o.brokerTokenFile != "" {
		cfg.BrokerTokenFile = o.brokerTokenFile
	}
	if o.githubAPIBaseURL != "" {
		cfg.GitHubAPIBaseURL = o.githubAPIBaseURL
	}
	if o.modelVerifierURL != "" {
		cfg.ModelVerifierURL = o.modelVerifierURL
	}
	if o.reviewShadowMode {
		cfg.ReviewShadowMode = true
	}
	if o.reviewQuotaPause {
		cfg.ReviewQuotaPause = true
	}
	if o.reviewCheckName != "" {
		cfg.ReviewCheckName = o.reviewCheckName
	}
	if o.reviewerTemplate != "" {
		cfg.ReviewerTemplate = o.reviewerTemplate
	}
	if o.reviewerAtespace != "" {
		cfg.ReviewerAtespace = o.reviewerAtespace
	}
	if o.reviewerPool != "" {
		cfg.ReviewerPool = o.reviewerPool
	}
	if o.reviewerModel != "" {
		cfg.ReviewerModel = o.reviewerModel
	}
	if o.reviewerCLI != "" {
		cfg.ReviewerCLI = o.reviewerCLI
	}
	if o.semgrepAPIKeyFile != "" {
		cfg.SemgrepAPIKeyFile = o.semgrepAPIKeyFile
	}
	if o.semgrepCheckName != "" {
		cfg.SemgrepCheckName = o.semgrepCheckName
	}
	if o.pushGuardURL != "" {
		cfg.PushGuardURL = o.pushGuardURL
	}
	if o.pushGuardTLSCert != "" {
		cfg.PushGuardTLSCert = o.pushGuardTLSCert
	}
	if o.pushGuardTLSKey != "" {
		cfg.PushGuardTLSKey = o.pushGuardTLSKey
	}
	if o.pushGuardTLSCA != "" {
		cfg.PushGuardTLSCA = o.pushGuardTLSCA
	}
	if o.itsaplanURL != "" {
		cfg.ItsaplanURL = o.itsaplanURL
	}
	if o.itsaplanKeyFile != "" {
		cfg.ItsaplanKeyFile = o.itsaplanKeyFile
	}
	if o.ciAttesterURL != "" {
		cfg.CIAttesterURL = o.ciAttesterURL
	}
	if o.ciAttesterTokenFile != "" {
		cfg.CIAttesterTokenFile = o.ciAttesterTokenFile
	}
	if o.authorBaseRepoDir != "" {
		cfg.AuthorBaseRepoDir = o.authorBaseRepoDir
	}
	if o.reconcileSchedules {
		cfg.ReconcileSchedules = true
	}
	if o.schedulesPaused {
		cfg.SchedulesPaused = true
	}
	if o.factoryOrchestrator {
		cfg.FactoryOrchestratorEnabled = true
	}
	if o.intsecItsaplanKeyFile != "" {
		cfg.IntsecItsaplanKeyFile = o.intsecItsaplanKeyFile
	}
	if o.homeFixItsaplanKeyFile != "" {
		cfg.HomeFixItsaplanKeyFile = o.homeFixItsaplanKeyFile
	}
}

// splitList returns the non-empty items of a comma-separated list.
func splitList(raw string) []string {
	var items []string
	for _, part := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			items = append(items, trimmed)
		}
	}
	return items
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
