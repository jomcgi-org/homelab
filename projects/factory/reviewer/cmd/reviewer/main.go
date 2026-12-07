// Command reviewer runs the factory reviewer: it gates every PR into each
// bound repository's base branch with the `factory review` check run, posted
// as the reviewer GitHub App, from the findings of a kagent reviewer agent,
// and enqueues heads that pass (projects/factory/ARCHITECTURE.md, "Merge
// authority").
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/reviewer/config"
	"github.com/jomcgi/homelab/projects/factory/reviewer/metrics"
	"github.com/jomcgi/homelab/projects/factory/reviewer/review"
	"github.com/jomcgi/homelab/projects/factory/taskpin"
)

// reviewerTokenPath is the broker endpoint that mints the reviewer App's
// installation tokens; at commentsPath the broker writes its PR comment.
const (
	reviewerTokenPath = "/github/reviewer-token"
	commentsPath      = "/github/reviewer-comments"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	prune := flag.Bool("prune-goal-audit", false, "remove expired private goal replies, then exit")
	flag.Parse()
	if *prune {
		// The retained cleanup job needs only its volume, even after a
		// rollback removes the service's audit support and configuration.
		audit, err := review.OpenGoalAudit(review.GoalAuditDirectory)
		if err == nil {
			err = audit.Prune(time.Now())
		}
		if err != nil {
			log.Error("goal audit retention failed")
			os.Exit(1)
		}
		return
	}
	// A SIGTERM ends the loop with context.Canceled: a clean exit.
	if err := run(log); err != nil && !errors.Is(err, context.Canceled) {
		log.Error("reviewer stopped", "error", err)
		os.Exit(1)
	}
}

// fileToken reads a projected ServiceAccount token from its file on every
// call, so the kubelet's rotation needs no restart.
type fileToken string

func (f fileToken) Token() (string, error) {
	b, err := os.ReadFile(string(f))
	if err != nil {
		return "", fmt.Errorf("read broker token: %w", err)
	}
	t := strings.TrimSpace(string(b))
	if t == "" {
		return "", fmt.Errorf("broker token file %s is empty", f)
	}
	return t, nil
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" || os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") != "" {
		exp, err := otlptracegrpc.New(ctx)
		if err != nil {
			return errors.New("initialize reviewer trace exporter")
		}
		provider := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exp), sdktrace.WithIDGenerator(review.IDGenerator{}), sdktrace.WithResource(resource.NewSchemaless(attribute.String("service.name", os.Getenv("OTEL_SERVICE_NAME")))))
		otel.SetTracerProvider(provider)
		defer func() {
			flush, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = provider.Shutdown(flush)
		}()
	}

	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	audit, err := openGoalAudit(log)
	if err != nil {
		return err
	}
	go audit.Run(ctx, func() { log.Error("goal audit retention failed") })
	if m, ok := audit.(*review.MirrorGoalAudit); ok {
		// The volume-to-bucket copy (HOME-1164). Counts only, never content.
		go m.RunCopy(ctx,
			func(c review.GoalAuditCopy) { log.Info(c.String()) },
			func(c review.GoalAuditCopy, err error) {
				log.Error("goal audit copy failed", "error", err, "summary", c.String())
			})
	}

	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	m := metrics.New(reg)
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	srv := &http.Server{Addr: cfg.MetricsAddr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("metrics server", "error", err)
		}
	}()
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()

	quota := prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "factory_reviewer_github_quota_remaining_ratio",
		Help: "Fraction of primary GitHub quota remaining for an App installation (App ID and account).",
	}, []string{"installation", "resource"})
	reg.MustRegister(quota)
	requests := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "factory_reviewer_github_requests_total",
		Help: "Answered GitHub requests by operation and kind (not_modified, changed, first_read, uncached, write, " +
			"graphql, error). graphql spends the GraphQL budget; changed, first_read, uncached and write spend REST core; " +
			"not_modified and a 401 error are free. first_read is a read with no cached ETag (a restart or an eviction).",
	}, []string{"operation", "kind"})
	reg.MustRegister(requests)
	etags := &github.ETagCache{Observe: func(notModified bool) {
		if notModified {
			m.Conditional.WithLabelValues("not_modified").Inc()
		} else {
			m.Conditional.WithLabelValues("changed").Inc()
		}
	}}
	reg.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "factory_reviewer_github_etag_entries",
		Help: "GitHub responses held in the reviewer's ETag cache.",
	}, func() float64 { return float64(etags.Len()) }))
	reg.MustRegister(prometheus.NewCounterFunc(prometheus.CounterOpts{
		Name: "factory_reviewer_github_etag_evictions_total",
		Help: "ETag cache entries dropped to stay within its bound; the next read of each is a first_read.",
	}, func() float64 { return float64(etags.Evictions()) }))
	gh := &github.Client{
		ObserveRequest: func(o github.RequestObservation) { requests.WithLabelValues(o.Operation, o.Kind).Inc() },
		ObserveQuota: func(repo, resource string, remaining, limit int) {
			owner, _, _ := strings.Cut(repo, "/")
			quota.WithLabelValues(fmt.Sprintf("%d/%s", cfg.AppID, strings.ToLower(owner)), resource).Set(float64(remaining) / float64(limit))
		},
		BaseURL: cfg.GitHubURL,
		Tokens: &github.BrokerTokens{
			URL: cfg.ReviewBrokerURL, Path: reviewerTokenPath, Bearer: fileToken(cfg.ReviewBrokerTokenFile),
		},
		ETags: etags,
	}
	kagentTokens := &kagent.TokenSource{Path: cfg.KagentTokenFile}
	a2a := &kagent.A2A{BaseURL: cfg.KagentURL, Tokens: kagentTokens}
	// SessionService shares the A2A gateway's listener (h2c gRPC), so the
	// reviewer reads sessions at the same address with the same token.
	kagentURL, err := url.Parse(cfg.KagentURL)
	if err != nil || kagentURL.Host == "" {
		return fmt.Errorf("kagentURL %q has no host", cfg.KagentURL)
	}
	sessions, err := kagent.DialSessions(kagentURL.Host, kagentTokens)
	if err != nil {
		return fmt.Errorf("kagent sessions: %w", err)
	}
	defer sessions.Close()
	// The broker writes the PR comment: its token needs pull requests write,
	// which could approve, so it never reaches the reviewer.
	var comments review.Comments
	if cfg.CommentAuthor != "" {
		comments = &github.BrokerComments{
			URL: cfg.ReviewBrokerURL, Path: commentsPath, Prefix: review.CommentMarker, Bearer: fileToken(cfg.ReviewBrokerTokenFile),
		}
	}
	var issues review.Itsaplan
	var evidenceSecret func() (string, error)
	if cfg.ItsaplanURL != "" {
		// The evidence MAC key derives from the same mounted key. The reviewer
		// keeps only private goal replies on disk; this key never leaves the Pod.
		evidenceSecret = fileToken(cfg.ItsaplanKeyFile).Token
		issues = &itsaplan.Client{
			BaseURL: cfg.ItsaplanURL, Coordinator: "factory-reviewer",
			HTTP: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			}},
			KeyFunc: func(string) (string, error) { return fileToken(cfg.ItsaplanKeyFile).Token() },
		}
	}

	var bindings []review.Binding
	var names []string
	for _, b := range cfg.Bindings {
		rb := review.Binding{
			Name: b.Name, Owner: b.Owner, Repo: b.Repo, BaseBranch: b.BaseBranch, Runtime: b.Runtime,
			InterdiffAgent: b.InterdiffAgent,
			Agent:          kagent.AgentRef{Namespace: b.KagentNamespace, Name: b.KagentAgent},
			SkipLabels:     b.SkipLabels, AuthorApproved: b.AuthorApproved, ReviewAuthors: b.ReviewAuthors, ReviewAfterChecks: b.ReviewAfterChecks, EnqueueAuthors: b.EnqueueAuthors,
			HumanGatePaths: b.HumanGatePaths, HumanGateLabels: b.HumanGateLabels, HumanApprovers: b.HumanApprovers,
			TrustedCommenters: b.TrustedCommenters, ContextDocs: b.ContextDocs,
			ItsaplanProject: b.ItsaplanProject, BranchPrefix: b.BranchPrefix, TrustedItsaplanAuthors: b.TrustedItsaplanAuthors,
			GeneratedPaths: b.GeneratedPaths, MaxDiffLines: b.MaxDiffLines, MaxDiffFiles: b.MaxDiffFiles, DeferAtReviewCap: b.DeferAtReviewCap,
		}
		for _, c := range b.RequiredChecks {
			rb.RequiredChecks = append(rb.RequiredChecks, review.Check(c))
		}
		if len(rb.RequiredChecks) == 0 {
			log.Warn("binding requires no checks besides the review; a passing review enqueues alone", "binding", b.Name)
		}
		bindings = append(bindings, rb)
		names = append(names, b.Name)
	}
	var semgrep *review.Semgrep
	if s := cfg.Semgrep; s != nil {
		semgrep = &review.Semgrep{APIKey: os.Getenv("SEMGREP_API_KEY"), AppID: s.AppID, CheckName: s.CheckName, Wait: time.Duration(s.Wait)}
	}
	var arbiter *review.Arbiter
	if a := cfg.Arbiter; a != nil && a.Enabled {
		// Observe mode (HOME-1445): the answer is recorded and changes no
		// verdict. The veto settings are proposals that nothing enforces yet.
		arbiter = &review.Arbiter{
			Agent: kagent.AgentRef{Namespace: a.KagentNamespace, Name: a.KagentAgent}, Timeout: time.Duration(a.Timeout),
			ProposerLogins: a.ProposerLogins, ProposerBranchPrefixes: a.ProposerBranchPrefixes, ProposerIssueAuthors: a.ProposerIssueAuthors,
		}
		log.Info("arbiter enabled in observe mode", "agent", a.KagentNamespace+"/"+a.KagentAgent, "timeout", time.Duration(a.Timeout).String(),
			"veto_window", time.Duration(a.VetoWindow).String(), "overturn_threshold", a.OverturnThreshold, "overturn_window", a.OverturnWindow)
	}
	runs := &github.BrokerRuns{URL: cfg.BrokerURL, Bearer: fileToken(cfg.BrokerTokenFile)}
	eng := review.New(review.Config{
		Runs:                runs,
		TaskPins:            runs,
		Semgrep:             semgrep,
		CheckName:           cfg.CheckName,
		AppID:               cfg.AppID,
		Concurrency:         cfg.Concurrency,
		ModelChecks:         cfg.ModelChecks,
		ReuseUnchangedTree:  cfg.ReuseUnchangedTree,
		HoldRulings:         cfg.HoldRulings,
		TaskPoll:            time.Duration(cfg.Intervals.TaskPoll),
		Reissue:             time.Duration(cfg.Intervals.Reissue),
		Timeout:             time.Duration(cfg.Intervals.Timeout),
		RetryBackoff:        time.Duration(cfg.Intervals.RetryBackoff),
		RuleIDs:             cfg.RuleIDs,
		Bindings:            bindings,
		Comments:            comments,
		CommentAuthor:       cfg.CommentAuthor,
		Sessions:            sessions,
		Cleaner:             sessions,
		Quota:               &github.BrokerQuota{URL: cfg.BrokerURL, Bearer: fileToken(cfg.BrokerTokenFile)},
		QuotaProvider:       cfg.QuotaProvider,
		PauseOnQuotaWarning: cfg.PauseOnQuotaWarning,
		Itsaplan:            issues,
		MACSecret:           evidenceSecret,
		GoalAudit:           audit,
		GoalTasks:           audit,
		GoalSessions:        sessions,
		Arbiter:             arbiter,
		ArbiterAudit:        audit,
	}, gh, a2a, m, log)
	if cfg.GoalReasonsAddr != "" {
		// Apart from /metrics: the network policy admits only the connector.
		internal := http.NewServeMux()
		internal.Handle(review.GoalReasonsPath, review.GoalReasonsHandler(eng))
		queue := eng.ServeQueue
		if peers := os.Getenv("FACTORY_REVIEWER_QUEUE_PEERS"); peers != "" {
			mux := http.NewServeMux()
			pod, err := os.Hostname()
			if err != nil {
				return err
			}
			mux.HandleFunc("GET "+review.QueuePath, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Reviewer-Pod", pod)
				eng.ServeQueue(w, r)
			})
			listener, err := net.Listen("tcp", ":"+peerQueuePort)
			if err != nil {
				return err
			}
			server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
			go func() {
				if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
					log.Error("peer queue listener", "error", err)
					stop()
				}
			}()
			defer server.Close()
			queue = sharedQueue(peers)
		}
		internal.HandleFunc("GET "+review.QueuePath, queue)
		goal := &http.Server{Addr: cfg.GoalReasonsAddr, Handler: internal, ReadHeaderTimeout: 5 * time.Second}
		go func() {
			if err := goal.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("goal reasons server", "error", err)
			}
		}()
		defer func() {
			sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = goal.Shutdown(sctx)
		}()
	}
	if issuer := os.Getenv("FACTORY_TASK_PIN_ACTOR_ISSUER"); issuer != "" {
		pin, err := taskpin.NewOwnerServer(ctx, issuer, eng.ResolveAnalysisMain, log)
		if err != nil {
			return fmt.Errorf("task pin verifier: %w", err)
		}
		go func() {
			if err := pin.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("task pin server", "error", err)
			}
		}()
		defer pin.Close()
	}
	if snap := openETagSnapshot(); snap != nil {
		restoreETags(ctx, snap, etags, log)
		saved := make(chan struct{})
		go func() { defer close(saved); keepETags(ctx, snap, etags, log) }()
		// Cancel first: an early return must start the final save, not wait.
		defer func() { stop(); <-saved }()
	}
	log.Info("reviewer started", "bindings", names, "check", cfg.CheckName, "app_id", cfg.AppID, "comment_author", cfg.CommentAuthor,
		"concurrency", cfg.Concurrency, "poll", time.Duration(cfg.Intervals.Poll).String())
	if dsn := os.Getenv("FACTORY_REVIEWER_DATABASE_URL"); dsn != "" {
		return runGitHubState(ctx, dsn, eng, time.Duration(cfg.Intervals.Poll), cfg.AppID, cfg.CommentAuthor, reg, log)
	}
	return eng.Run(ctx, time.Duration(cfg.Intervals.Poll))
}

// openETagSnapshot keeps the GitHub ETag cache in the goal audit bucket
// when the reviewer has its key (HOME-1411): a restart then revalidates
// its reads (304s are free) instead of reading about 700 paths cold.
func openETagSnapshot() *review.ETagSnapshot {
	switch os.Getenv("FACTORY_REVIEWER_GOAL_AUDIT") {
	case "bucket", "mirror":
		return review.OpenBucketETagSnapshot(goalAuditKeyDir())
	}
	return nil
}

// restoreETags loads the last snapshot. The bucket never stops a start: a
// slow or failed read starts with an empty cache.
func restoreETags(ctx context.Context, snap *review.ETagSnapshot, etags *github.ETagCache, log *slog.Logger) {
	lctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	entries, err := snap.Load(lctx)
	if err != nil {
		log.Warn("github etag cache not restored", "error", err)
		return
	}
	log.Info("github etag cache restored", "entries", etags.Restore(entries))
}

// keepETags saves the cache every 10 minutes and once on shutdown, while
// the reviews drain, so a rollout's next process starts warm.
func keepETags(ctx context.Context, snap *review.ETagSnapshot, etags *github.ETagCache, log *slog.Logger) {
	save := func(final bool) {
		sctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		kept, err := snap.Save(sctx, etags.Entries())
		switch {
		case err != nil:
			log.Warn("github etag cache not saved", "error", err)
		case final:
			log.Info("github etag cache saved", "entries", kept)
		}
	}
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			save(true)
			return
		case <-t.C:
			save(false)
		}
	}
}

// goalAuditStore is every goal audit store's surface the reviewer uses.
type goalAuditStore interface {
	review.ArbiterAudit
	review.GoalAudit
	review.GoalHistory
	review.GoalTasks
	Prune(time.Time) error
	Run(context.Context, func())
}

// goalAuditKeyDir is where the goal audit bucket's key Secret is mounted.
func goalAuditKeyDir() string {
	if dir := os.Getenv("FACTORY_REVIEWER_GOAL_AUDIT_KEY_DIR"); dir != "" {
		return dir
	}
	return "/var/run/secrets/goal-audit-s3"
}

// openGoalAudit opens the store FACTORY_REVIEWER_GOAL_AUDIT names (HOME-1164):
// local (the volume, the default), mirror (the volume, with each write also
// made to the bucket) or bucket. Only the volume can stop the reviewer from
// starting; the bucket is never contacted at startup.
func openGoalAudit(log *slog.Logger) (goalAuditStore, error) {
	mode := os.Getenv("FACTORY_REVIEWER_GOAL_AUDIT")
	if mode == "bucket" {
		audit := review.OpenBucketGoalAudit(goalAuditKeyDir())
		audit.Primary = true // A rollback to mirror then only fills the bucket.
		go func() {
			if err := audit.Prune(time.Now()); err != nil {
				log.Error("goal audit retention failed")
			}
		}()
		return audit, nil
	}
	if mode != "" && mode != "local" && mode != "mirror" {
		return nil, errors.New("FACTORY_REVIEWER_GOAL_AUDIT must be local, mirror or bucket")
	}
	local, err := review.OpenGoalAudit(review.GoalAuditDirectory)
	if err != nil {
		return nil, errors.New("goal audit storage unavailable")
	}
	var audit goalAuditStore = local
	if mode == "mirror" {
		audit = &review.MirrorGoalAudit{
			Local: local, Bucket: review.OpenBucketGoalAudit(goalAuditKeyDir()),
			OnError: func() { log.Error("goal audit bucket mirror failed") },
		}
	}
	if err := local.Prune(time.Now()); err != nil {
		return nil, errors.New("goal audit retention failed")
	}
	return audit, nil
}
