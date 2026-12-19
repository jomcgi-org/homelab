package main

import (
	"context"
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

	"github.com/actions/scaleset"
	"github.com/actions/scaleset/listener"
	"github.com/google/uuid"

	factoryrun "github.com/jomcgi/homelab/projects/factory/run"
)

func main() {
	cfg := DefaultConfig()
	var labelsCSV string

	flag.StringVar(&cfg.RegistrationURL, "url", cfg.RegistrationURL, "GitHub repository or organization URL for runner scale set registration")
	flag.StringVar(&cfg.ScaleSetName, "name", cfg.ScaleSetName, "Runner scale set name")
	flag.StringVar(&cfg.RunnerGroup, "runner-group", cfg.RunnerGroup, "GitHub Actions runner group name")
	flag.StringVar(&labelsCSV, "labels", "", "Comma-separated runner labels (defaults to --name)")
	flag.IntVar(&cfg.MinRunners, "min-runners", cfg.MinRunners, "Minimum warm runners to keep idle")
	flag.IntVar(&cfg.MaxRunners, "max-runners", cfg.MaxRunners, "Maximum concurrent forked Bazel runners")
	flag.StringVar(&cfg.GitHubSecretDir, "github-secret-dir", cfg.GitHubSecretDir, "Directory holding GitHub App (client-id, installation-id, private-key) or PAT (token) files")
	flag.StringVar(&cfg.ATEAPIEndpoint, "ate-api-endpoint", cfg.ATEAPIEndpoint, "Substrate ate-api-server host:port")
	flag.StringVar(&cfg.ATEAPIServerName, "ate-api-server-name", cfg.ATEAPIServerName, "TLS server name for ate-api-server")
	flag.StringVar(&cfg.ATEAPITokenFile, "ate-api-token-file", cfg.ATEAPITokenFile, "Projected ServiceAccount token path for ate-api-server")
	flag.StringVar(&cfg.RouterURL, "router-url", cfg.RouterURL, "Substrate atenet-router HTTPS URL")
	flag.StringVar(&cfg.RouterServerName, "router-server-name", cfg.RouterServerName, "TLS server name for atenet-router")
	flag.StringVar(&cfg.CAFile, "ca-file", cfg.CAFile, "Rotating servicedns CA trust bundle PEM path")
	flag.StringVar(&cfg.RouterCertFile, "router-cert-file", cfg.RouterCertFile, "Rotating podidentity client certificate bundle PEM path")
	flag.StringVar(&cfg.Atespace, "atespace", cfg.Atespace, "Substrate atespace holding warm Bazel seeds")
	flag.StringVar(&cfg.TemplatePrefix, "template-prefix", cfg.TemplatePrefix, "ActorTemplate name prefix for active warm seeds")
	flag.StringVar(&cfg.ActorPrefix, "actor-prefix", cfg.ActorPrefix, "Prefix for single-use forked child actor names")
	flag.StringVar(&cfg.ClusterDomain, "cluster-domain", cfg.ClusterDomain, "Cluster DNS suffix appended to in-cluster service hosts")
	flag.StringVar(&cfg.NativeLinkService, "nativelink-service", cfg.NativeLinkService, "In-cluster NativeLink service DNS name without cluster domain")
	flag.StringVar(&cfg.MetricsAddr, "metrics-addr", cfg.MetricsAddr, "Listen address for /healthz, /readyz, and /metrics")
	flag.DurationVar(&cfg.ReapInterval, "reap-interval", cfg.ReapInterval, "Interval between background exited-actor sweeps")
	flag.DurationVar(&cfg.SpawnTimeout, "spawn-timeout", cfg.SpawnTimeout, "Per-runner spawn timeout")
	flag.StringVar(&cfg.RunnerWorkDir, "runner-work-dir", cfg.RunnerWorkDir, "Runner work directory inside the forked child")
	flag.Parse()

	if labelsCSV != "" {
		for _, part := range strings.Split(labelsCSV, ",") {
			if s := strings.TrimSpace(part); s != "" {
				cfg.Labels = append(cfg.Labels, s)
			}
		}
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if err := runBridge(cfg, logger); err != nil {
		logger.Error("bridge exited with error", slog.String("error", err.Error()))
		os.Exit(1)
	}
}

func runBridge(cfg Config, logger *slog.Logger) error {
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}
	creds, err := LoadGitHubCredentials(cfg.GitHubSecretDir)
	if err != nil {
		return fmt.Errorf("load GitHub credentials: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	metrics := NewMetrics()
	httpSrv := &http.Server{
		Addr:              cfg.MetricsAddr,
		Handler:           metrics.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		logger.Info("serving metrics and probes", slog.String("addr", cfg.MetricsAddr))
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("metrics server failed", slog.String("error", err.Error()))
		}
	}()
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
	}()

	tlsSrc := factoryrun.NewTLSSource(cfg.CAFile, cfg.RouterCertFile)
	conn, err := factoryrun.DialATEAPI(cfg.ATEAPIEndpoint, cfg.ATEAPIServerName, cfg.ATEAPITokenFile, tlsSrc)
	if err != nil {
		return fmt.Errorf("dial ate-api-server: %w", err)
	}
	defer conn.Close()

	substrate := NewSubstrateClient(conn, cfg.RouterURL, tlsSrc.Config(cfg.RouterServerName, true), cfg, logger.With("component", "substrate"))

	scalesetClient, err := NewScalesetClient(cfg, creds)
	if err != nil {
		return fmt.Errorf("create scaleset client: %w", err)
	}

	scaleSet, err := ensureScaleSet(ctx, scalesetClient, cfg, logger)
	if err != nil {
		return err
	}
	scalesetClient.SetSystemInfo(scaleset.SystemInfo{
		System:     "homelab-bazel-scaleset",
		Subsystem:  "substrate-gvisor-fork",
		CommitSHA:  "main",
		Version:    "0.1.0",
		ScaleSetID: scaleSet.ID,
	})

	hostname, err := os.Hostname()
	if err != nil || strings.TrimSpace(hostname) == "" {
		hostname = "bazel-scaleset-" + uuid.NewString()[:8]
	}

	backoff := 2 * time.Second
	for {
		if ctx.Err() != nil {
			return nil
		}
		err := runSession(ctx, scalesetClient, scaleSet.ID, hostname, cfg, substrate, metrics, logger)
		metrics.SetReady(false)
		if err == nil || errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return nil
		}
		logger.Warn("scaleset session ended; reconnecting", slog.String("error", err.Error()), slog.Duration("backoff", backoff))
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

func ensureScaleSet(ctx context.Context, client *scaleset.Client, cfg Config, logger *slog.Logger) (*scaleset.RunnerScaleSet, error) {
	runnerGroupID := 1
	if cfg.RunnerGroup != "" && cfg.RunnerGroup != scaleset.DefaultRunnerGroup {
		group, err := client.GetRunnerGroupByName(ctx, cfg.RunnerGroup)
		if err != nil {
			return nil, fmt.Errorf("get runner group %q: %w", cfg.RunnerGroup, err)
		}
		runnerGroupID = group.ID
	}

	existing, err := client.GetRunnerScaleSet(ctx, runnerGroupID, cfg.ScaleSetName)
	if err != nil {
		return nil, fmt.Errorf("get runner scale set %q: %w", cfg.ScaleSetName, err)
	}
	if existing != nil {
		logger.Info("reusing existing runner scale set", slog.String("name", existing.Name), slog.Int("id", existing.ID))
		return existing, nil
	}

	created, err := client.CreateRunnerScaleSet(ctx, &scaleset.RunnerScaleSet{
		Name:          cfg.ScaleSetName,
		RunnerGroupID: runnerGroupID,
		Labels:        cfg.EffectiveLabels(),
		RunnerSetting: scaleset.RunnerSetting{
			DisableUpdate: true,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("create runner scale set %q: %w", cfg.ScaleSetName, err)
	}
	logger.Info("created runner scale set", slog.String("name", created.Name), slog.Int("id", created.ID))
	return created, nil
}

func runSession(
	ctx context.Context,
	client *scaleset.Client,
	scaleSetID int,
	ownerName string,
	cfg Config,
	substrate SubstrateAPI,
	metrics *Metrics,
	logger *slog.Logger,
) error {
	sessionClient, err := client.MessageSessionClient(ctx, scaleSetID, ownerName)
	if err != nil {
		return fmt.Errorf("create message session client: %w", err)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = sessionClient.Close(closeCtx)
	}()

	l, err := listener.New(sessionClient, listener.Config{
		ScaleSetID: scaleSetID,
		MaxRunners: cfg.MaxRunners,
		Logger:     logger.With("component", "listener"),
	})
	if err != nil {
		return fmt.Errorf("create listener: %w", err)
	}

	scaler := NewScaler(scaleSetID, cfg, client, sessionClient, substrate, metrics, logger.With("component", "scaler"))
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		scaler.Shutdown(shutCtx)
	}()

	reapCtx, cancelReap := context.WithCancel(ctx)
	defer cancelReap()
	if cfg.ReapInterval > 0 {
		go func() {
			ticker := time.NewTicker(cfg.ReapInterval)
			defer ticker.Stop()
			for {
				select {
				case <-reapCtx.Done():
					return
				case <-ticker.C:
					sweepCtx, cancel := context.WithTimeout(reapCtx, 15*time.Second)
					scaler.Reap(sweepCtx)
					cancel()
				}
			}
		}()
	}

	metrics.SetReady(true)
	logger.Info("listening for GitHub Actions scale set jobs", slog.Int("scale_set_id", scaleSetID), slog.Int("max_runners", cfg.MaxRunners))
	return l.Run(ctx, scaler)
}
