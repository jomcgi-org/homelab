// Command connector runs the factory connector's dispatch loop between
// itsaplan and kagent (projects/factory/ARCHITECTURE.md, "Connector").
//
//	connector                  run the loop
//	connector unblock SCOPE    clear a credential or quota block, for example
//	                           kagent:factory-homelab/coder
//	connector cancel ISSUE [--by NAME]
//	                           stop delivery for an issue, for example HL-7: the
//	                           running connector cancels its running turn and
//	                           dequeues its PR; --by defaults to $USER
//	connector recovery ...    inspect holds or attest operator fencing
//	connector intsec-audit    run the weekly INTSEC audit once (HOME-235)
//	connector intsec-triage   run the daily INTSEC triage once (HOME-86)
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/lib/pq"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/jomcgi/homelab/projects/factory/broker/auth"
	"github.com/jomcgi/homelab/projects/factory/connector/alerts"
	"github.com/jomcgi/homelab/projects/factory/connector/buildbuddy"
	"github.com/jomcgi/homelab/projects/factory/connector/config"
	"github.com/jomcgi/homelab/projects/factory/connector/dispatch"
	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/internal/tracing"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/connector/metrics"
	"github.com/jomcgi/homelab/projects/factory/connector/migrations"
	"github.com/jomcgi/homelab/projects/factory/connector/notify"
	"github.com/jomcgi/homelab/projects/factory/connector/status"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
	"github.com/jomcgi/homelab/projects/factory/taskpin"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	var err error
	switch {
	case len(os.Args) == 2 && os.Args[1] == "runbook-deadline":
		err = runDeadline()
	case len(os.Args) == 2 && os.Args[1] == "runbook-kagent-revert":
		err = runRevert(log)
	case len(os.Args) == 2 && os.Args[1] == "reaper":
		err = runReaper(log)
	case len(os.Args) == 3 && os.Args[1] == "intsec-writer":
		err = serveReminderWriter(os.Args[2])
	case len(os.Args) == 2 && os.Args[1] == "intsec-audit":
		err = runIntsecAudit(log)
	case len(os.Args) == 2 && os.Args[1] == "intsec-triage":
		err = runIntsecTriage(log)
	case len(os.Args) > 1 && os.Args[1] == "recovery":
		err = recoveryCLI(os.Args[2:])
	case len(os.Args) == 3 && os.Args[1] == "drain-routes":
		err = drainRoutes(os.Args[2])
	case len(os.Args) == 3 && os.Args[1] == "unblock":
		err = unblock(os.Args[2])
	case len(os.Args) == 3 && os.Args[1] == "cancel":
		err = cancelIssue(os.Args[2], os.Getenv("USER"))
	case len(os.Args) == 5 && os.Args[1] == "cancel" && os.Args[3] == "--by":
		err = cancelIssue(os.Args[2], os.Args[4])
	case len(os.Args) == 1:
		err = run(context.Background(), log)
	default:
		err = errors.New("usage: connector [drain-routes POOL | unblock SCOPE | cancel ISSUE [--by NAME] | recovery ...]")
	}
	// A SIGTERM ends the loop with context.Canceled: a clean exit.
	if err != nil && !errors.Is(err, context.Canceled) {
		log.Error("connector stopped", "error", err)
		os.Exit(1)
	}
}

// operatorStore opens the database for an operator command.
func operatorStore() (*store.Store, error) {
	dsn := os.Getenv("FACTORY_CONNECTOR_DATABASE_URL")
	if dsn == "" {
		return nil, errors.New("FACTORY_CONNECTOR_DATABASE_URL is required")
	}
	return store.Open(dsn)
}

// cancelIssue is the operator's cancel: it stops delivery for the issue's
// work item and its held runs. The running connector then cancels its review round through
// kagent and keeps it pending until kagent confirms.
func cancelIssue(issueKey, by string) error {
	if by == "" {
		return errors.New("name who cancels with --by")
	}
	st, err := operatorStore()
	if err != nil {
		return err
	}
	defer st.DB.Close()
	stopped, err := st.StopIssue(context.Background(), issueKey, "an operator ("+by+") canceled it with `connector cancel`", "operator:"+by)
	if err != nil {
		return err
	}
	if !stopped.Any() {
		return fmt.Errorf("%s is already stopped or done and has no held run", issueKey)
	}
	fmt.Printf("stopped %s: work item %t, held runs %d\n", issueKey, stopped.WorkItem, stopped.HeldRuns)
	return nil
}

func drainRoutes(pool string) error {
	st, err := operatorStore()
	if err != nil {
		return err
	}
	defer st.DB.Close()
	defer st.WriterDB.Close()
	ctx := context.Background()
	writer, err := st.TryAcquireWriter(ctx, "drain-routes")
	if err != nil {
		return err
	}
	if writer == nil {
		return errors.New("stop the connector writer before draining stored routes")
	}
	defer writer.Release()
	n, err := st.DrainCoderRoutes(ctx, writer, pool)
	if err == nil {
		fmt.Printf("moved %d stored coder routes\n", n)
	}
	return err
}

// unblock is the operator's action that clears a grant block.
func unblock(scope string) error {
	st, err := operatorStore()
	if err != nil {
		return err
	}
	defer st.DB.Close()
	cleared, err := st.ClearGrantBlock(context.Background(), scope)
	if err != nil {
		return err
	}
	if !cleared {
		return fmt.Errorf("no active block for %s", scope)
	}
	fmt.Println("cleared", scope)
	return nil
}

func scrapeHandler(reg *prometheus.Registry, refresh func(context.Context, *metrics.DispatchSnapshot) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		snapshot := metrics.NewDispatchSnapshot()
		scrape := prometheus.NewRegistry()
		success := prometheus.NewGauge(prometheus.GaugeOpts{Name: "factory_connector_dispatch_collection_success", Help: "One if this scrape read the dispatch counts successfully."})
		scrape.MustRegister(success)
		if refresh(ctx, snapshot) == nil {
			success.Set(1)
			scrape.MustRegister(snapshot.OpenWorkItems, snapshot.BusyRuns, snapshot.DispatchedRuns, snapshot.RunnableRuns, snapshot.UnresolvedPRCreates, snapshot.OldestPRCreateTimestamp, snapshot.OldestRefusedSend,
				snapshot.PendingRecoveryHolds, snapshot.OldestRecoveryHold)
		}
		promhttp.HandlerFor(prometheus.Gatherers{reg, scrape}, promhttp.HandlerOpts{}).ServeHTTP(w, r)
	})
}

func run(parent context.Context, log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(parent, syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	tp, err := tracing.Init(ctx)
	if err != nil {
		return err
	}
	if tp != nil {
		defer func() {
			flush, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = tp.Shutdown(flush)
		}()
	}

	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}

	go cfg.WatchFile(ctx, 5*time.Second, func() {
		log.Info("connector configuration changed, restarting")
		stop()
	})

	// Serve readiness throughout migration and writer startup.
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	m := metrics.New(reg)
	mux := http.NewServeMux()
	var dispatchMetrics atomic.Pointer[dispatch.Engine]
	mux.Handle("/metrics", scrapeHandler(reg, func(ctx context.Context, snapshot *metrics.DispatchSnapshot) error {
		eng := dispatchMetrics.Load()
		if eng == nil {
			return errors.New("dispatch metrics are not ready")
		}
		return eng.RefreshDispatchMetrics(ctx, snapshot)
	}))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	var ready readiness
	mux.Handle("/readyz", &ready)
	srv := &http.Server{Addr: cfg.MetricsAddr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("metrics server", "error", err)
		}
	}()
	defer srv.Close()

	st, err := store.Open(cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.DB.Close()
	st.CurrentCrash = currentCrash
	if err := applyMigrations(ctx, log, st.DB); err != nil {
		return err
	}
	// factory_sql's logins (HOME-1170) may appear after this start, when
	// CloudNativePG creates them: grant to them now and every 5 minutes. A
	// failure is logged and never stops the connector, and a grant that waits
	// on a catalog lock gives up after 30 s.
	grantReaders := func() {
		gctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if made, err := migrations.GrantReaders(gctx, st.DB); err != nil {
			log.Warn("factory_sql reader grants failed", "err", err)
		} else if made > 0 {
			log.Info("factory_sql reader grants made", "grants", made)
		}
		// factory_reader's embargo cannot cover another role's relation
		// (HOME-1163); factory-observe refuses its calls while it reads one.
		if unowned, err := migrations.Unowned(gctx, st.DB); err != nil {
			log.Warn("factory_sql ownership check failed", "err", err)
		} else if len(unowned) > 0 {
			log.Warn("factory_sql cannot secure relations owned by another role", "relations", unowned)
		}
	}
	grantReaders()
	go func() {
		t := time.NewTicker(5 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				grantReaders()
			}
		}
	}()

	// Workers the connector's unfinished sends need, per pool.
	// The collector reads on each scrape, so a recorded send shows at once.
	var pools []metrics.Pool
	seenPools := map[metrics.Pool]bool{}
	for _, b := range cfg.File.Bindings {
		if p := (metrics.Pool{Namespace: b.KagentNamespace, Name: b.KagentAgent}); !seenPools[p] {
			seenPools[p] = true
			pools = append(pools, p)
		}
	}
	reg.MustRegister(metrics.NewPoolDemand(pools, func(ctx context.Context) (map[metrics.Pool]int64, error) {
		attempts, err := st.PendingAttempts(ctx)
		if err != nil {
			return nil, err
		}
		out := make(map[metrics.Pool]int64, len(attempts))
		for _, a := range attempts {
			out[metrics.Pool{Namespace: a.Namespace, Name: a.Agent}] += a.Attempts
		}
		return out, nil
	}, func() { m.TickErrors.WithLabelValues("pool_demand").Inc() }))

	// GitHub calls by kind, to compare quota use with and without webhook
	// wakeups (HOME-1096). Kinds as in the reviewer's metric.
	githubRequests := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "factory_connector_github_requests_total",
		Help: "Answered GitHub requests by operation and kind (not_modified, changed, first_read, uncached, write, graphql, error). " +
			"graphql spends the GraphQL budget; changed, first_read, uncached and write spend REST core; not_modified is free.",
	}, []string{"operation", "kind"})
	reg.MustRegister(githubRequests)

	return superviseWriter(ctx, log, time.Duration(cfg.File.Intervals.AcquireRetry), func(posted digestCursor) error {
		return runWriter(ctx, log, cfg, st, m, githubRequests, &dispatchMetrics, posted, &ready, rest.InClusterConfig)
	})
}

// Each invocation owns a distinct engine. Its deferred shutdown drains the
// writer loops and releases the old session before another epoch can start.
func superviseWriter(ctx context.Context, log *slog.Logger, retry time.Duration, run func(digestCursor) error) error {
	posted := digestCursor{}
	for ctx.Err() == nil {
		err := run(posted)
		if !errors.Is(err, store.ErrNotWriter) {
			return err
		}
		log.Warn("writer lost, retrying acquisition", "error", err)
		select {
		case <-ctx.Done():
		case <-time.After(retry):
		}
	}
	return ctx.Err()
}

// Writer epochs run serially, so the poll loop has exclusive access.
type digestCursor map[string]int

func (c digestCursor) deliver(ctx context.Context, day string, msgs []string, post func(context.Context, string) error) error {
	for i := c[day]; i < len(msgs); i++ {
		if err := post(ctx, msgs[i]); err != nil {
			return err
		}
		c[day] = i + 1
	}
	return nil
}

func configureTriageDigest(eng *dispatch.Engine, cfg *config.Config, posted digestCursor, send func(context.Context, string, notify.Text) error) {
	if cfg.TriageDigestWebhookFile != "" {
		webhook := notify.Webhook{File: cfg.TriageDigestWebhookFile}
		eng.NotifyTriageDigest = func(ctx context.Context, d dispatch.TriageDigest) error {
			return posted.deliver(ctx, d.Day, d.DiscordMessages(), webhook.Post)
		}
		return
	}
	if cfg.NotifyURL == "" || eng.HasDeliveryRetrospective() {
		return
	}
	eng.NotifyTriageDigest = func(ctx context.Context, d dispatch.TriageDigest) error {
		day, err := time.Parse(time.DateOnly, d.Day)
		if err != nil {
			return err
		}
		text := notify.Text{Key: "triage-digest/" + d.Day, KeyDate: day, Title: "Scheduled agent digest", Status: "succeeded", Count: min(d.Changes, 9999)}
		if d.IssueID > 0 {
			text.Link = fmt.Sprintf("https://factory-plan.jomcgi.dev/issue/%d", d.IssueID)
		}
		return send(ctx, "info", text)
	}
}

func runWriter(ctx context.Context, log *slog.Logger, cfg *config.Config, st *store.Store, m *metrics.Metrics, githubRequests *prometheus.CounterVec, dispatchMetrics *atomic.Pointer[dispatch.Engine], posted digestCursor, ready *readiness, cluster func() (*rest.Config, error)) error {
	githubWakeups := os.Getenv("FACTORY_CONNECTOR_GITHUB_WAKEUPS") == "true"
	keys := cfg.File.KeyFiles()
	var agents []dispatch.Agent
	for _, a := range cfg.File.Agents {
		agents = append(agents, dispatch.Agent{Key: a.Key, Concurrency: a.Concurrency, Drain: a.Drain})
	}
	var bindings []dispatch.Binding
	for _, b := range cfg.File.Bindings {
		review := dispatch.ReviewPolicy{
			TrustedReviewers: b.TrustedReviewers, MaxReviewRounds: *b.MaxReviewRounds, DoneColumn: b.DoneColumn,
			MaxRebaseRounds: *b.MaxRebaseRounds, MaxSplitRounds: *b.MaxSplitRounds,
			DeferAtReviewCap: b.DeferAtReviewCap, MaxRecuts: *b.MaxRecuts, IdleRetry: *b.IdleRetry,
			HoldLabels: dispatch.DefaultHoldLabels,
		}
		for _, c := range b.RequiredChecks {
			review.RequiredChecks = append(review.RequiredChecks, dispatch.Check(c))
		}
		if b.ReviewerCheck != nil {
			c := dispatch.Check(*b.ReviewerCheck)
			review.ReviewerCheck = &c
		}
		if review.ReviewerCheck == nil && len(review.TrustedReviewers) == 0 {
			log.Warn("binding has no reviewer check or trusted reviewers; its PRs are never enqueued", "binding", b.Name)
		}
		bindings = append(bindings, dispatch.Binding{
			StoppedPRGrace: time.Duration(b.StoppedPRGrace),
			Binding: store.Binding{
				Name: b.Name, Owner: b.Owner, Repo: b.Repo, BaseBranch: b.BaseBranch,
				ItsaplanProject: b.ItsaplanProject, KagentNamespace: b.KagentNamespace,
				KagentAgent: b.KagentAgent, BranchPrefix: b.BranchPrefix,
				MaxEngineeringRetries: *b.MaxEngineeringRetries,
			},
			ComplexityMap:     b.ComplexityMap,
			LiveObserveReads:  b.LiveObserveReads,
			CriteriaHoldFrom:  b.CriteriaHoldFrom,
			Arms:              b.Arms,
			Runtime:           b.Runtime,
			Agents:            b.Agents,
			Review:            review,
			HumanGateAssignee: *b.HumanGateAssignee,
		})
	}

	// Keys are read per call, so a key the bootstrap rotates takes effect
	// without a restart.
	limits := &itsaplan.RequestLimits{}
	its := &itsaplan.Client{Limits: limits, BaseURL: cfg.ItsaplanURL, KeyFunc: keys.Key, Coordinator: cfg.File.Coordinator.Key}
	tokens := &kagent.TokenSource{Path: cfg.KagentTokenFile}
	a2a := &kagent.A2A{BaseURL: cfg.KagentURL, Tokens: tokens, SendTimeout: kagent.CoderSendTimeout}
	sessions, err := kagent.DialSessions(cfg.KagentGRPCTarget, tokens)
	if err != nil {
		return err
	}
	defer sessions.Close()

	// Delivery (PRs, review rounds, merge) needs the broker's GitHub tokens.
	// The broker's quota reading resumes work a quota failure paused.
	githubLimits := &github.RateLimit{Log: log}
	// Repeated REST reads are conditional: GitHub answers an unchanged
	// resource with 304, which costs no rate limit. Delivery re-reads each
	// open PR's statuses and check runs every reviewPoll. At most 256
	// bodies of up to 256 KiB: 64 MiB within the 256 MiB memory limit.
	githubETags := &github.ETagCache{Max: 256, MaxBody: 256 << 10}
	observeRequest := func(o github.RequestObservation) { githubRequests.WithLabelValues(o.Operation, o.Kind).Inc() }
	var gh dispatch.GitHub
	var quota dispatch.QuotaSource
	if cfg.BrokerURL != "" {
		bearer := &kagent.TokenSource{Path: cfg.BrokerTokenFile}
		gh = &github.Client{
			BaseURL: cfg.GitHubURL, RateLimit: githubLimits, ETags: githubETags, ObserveRequest: observeRequest,
			Tokens: &github.BrokerTokens{URL: cfg.BrokerURL, Bearer: bearer},
		}
		quota = &github.BrokerQuota{URL: cfg.BrokerURL, Bearer: bearer}
	} else {
		log.Warn("FACTORY_CONNECTOR_BROKER_URL is unset; delivery (PRs, review and merge) is off")
	}

	var ciLogs dispatch.CILogs
	if bb := cfg.File.BuildBuddy; bb != nil {
		ciLogs = &buildbuddy.Client{
			APIURL: bb.APIURL, InvocationPrefix: bb.InvocationPrefix, KeyFile: bb.APIKeyFile,
			HTTP: &http.Client{Timeout: 30 * time.Second},
		}
	}
	var goalReasons dispatch.GoalReasonsSource
	if u := cfg.File.ReviewerGoalURL; u != "" {
		goalReasons = &dispatch.GoalReasonsClient{BaseURL: u, HTTP: &http.Client{Timeout: 10 * time.Second}}
	}
	var githubWakeRepos map[string]int64
	if value := os.Getenv("FACTORY_GITHUB_WAKE_REPOSITORIES"); value != "" {
		if err := json.Unmarshal([]byte(value), &githubWakeRepos); err != nil {
			return fmt.Errorf("github wake repositories: %w", err)
		}
	}
	caller := &kagent.InvocationCredentials{
		Tokens: tokens, Authority: cfg.KagentAuthority,
		A2AEndpoint: cfg.KagentURL, GRPCTarget: cfg.KagentGRPCTarget,
	}
	eng := dispatch.New(dispatch.Config{
		// Native Codex artifact text reaches itsaplan run events (#8017). The
		// rollback target is chart 0.29.10, which resumes admitted journals
		// but admits no new ones (ARCHITECTURE.md "Rollback transition").
		ArtifactTranscripts: true,

		Caller:                 caller,
		Holder:                 cfg.Holder,
		Agents:                 agents,
		Bindings:               bindings,
		Heartbeat:              time.Duration(cfg.File.Intervals.Heartbeat),
		ReissueInterval:        time.Duration(cfg.File.Intervals.ReissueInterval),
		DispatchWindow:         time.Duration(cfg.File.Intervals.DispatchWindow),
		ReviewPoll:             time.Duration(cfg.File.Intervals.ReviewPoll),
		GitHubFacts:            githubWakeups,
		Quota:                  quota,
		QuotaStall:             time.Duration(cfg.File.Intervals.QuotaStall),
		TaskLease:              time.Duration(cfg.File.Intervals.TaskLease),
		ProgressLease:          time.Duration(cfg.File.Intervals.ProgressLease),
		ToolLease:              time.Duration(cfg.File.Intervals.ToolLease),
		ForceDelete:            time.Duration(cfg.File.Intervals.ForceDelete),
		WorkerWait:             time.Duration(cfg.File.Intervals.WorkerWait),
		Links:                  dispatch.Links(cfg.File.Links),
		CILogs:                 ciLogs,
		GoalReasons:            goalReasons,
		GitHubWakeRepositories: githubWakeRepos,

		BosunRequests:         cfg.File.BosunRequests,
		BosunRequestsAssignee: cfg.File.BosunRequestsAssignee,
		TriageQueue:           cfg.File.TriageQueue,
		PlannerSchedules:      cfg.File.PlannerSchedules,
		PlannerTracked:        cfg.File.PlannerTracked,
		Planner:               plannerRuntime(cfg.File.Planner),
		FixVerdicts:           fixVerdicts(cfg.File.FixVerdicts),
		AutoAttest:            autoAttest(cfg.File.RecoveryAutoAttest),
		SessionMerges:         sessionMerges(cfg.File.SessionMerges),
		HoldArbiter:           holdArbiter(cfg.File.HoldArbiter),
	}, st, its, a2a, sessions, gh, m, log)
	notifier, err := notify.New(notify.Config{
		URL: cfg.NotifyURL, AppPasswordFile: cfg.NotifyPasswordFile,
		BeforeRequest: eng.RecordNotifyAttempt,
	})
	if err != nil {
		return err
	}

	eng.NotifyGateReconciliation = func(ctx context.Context, issueID int64) error {
		return notifier.Notify(ctx, "warn", notify.Text{Key: fmt.Sprintf("gate-comment/%d", issueID), Title: "Joe: verify legacy gate explanation", Status: "blocked", Link: fmt.Sprintf("https://factory-plan.jomcgi.dev/issue/%d", issueID)})
	}
	eng.NotifyOutage = func(ctx context.Context, phase string) error {
		return notifier.Notify(ctx, "error", notify.Text{Key: "itsaplan-outage/" + phase, Title: "Factory itsaplan outage", Status: "failed"})
	}
	// Joe's triage decisions from Bosun go to itsaplan as joesessions, whose
	// password only the connector holds (HOME-386).
	eng.JoeSessions = &itsaplan.Sessions{
		Plan: &itsaplan.Client{
			Limits: limits, BaseURL: cfg.ItsaplanURL, KeyFunc: keys.Key,
			Coordinator: cfg.File.Coordinator.Key, HTTP: &http.Client{Timeout: 30 * time.Second},
		},
		Origin:   os.Getenv("ITSAPLAN_APP_URL"),
		Password: func() (string, error) { return config.ReadKey("/var/run/secrets/joe-sessions/password") },
	}
	// Each decision must come from a Discord message Joe wrote: the
	// connector reads it from the archive with a login that sees only his
	// messages. Unset, decisions stay pending.
	if f := os.Getenv("FACTORY_CONNECTOR_JOE_ARCHIVE_URL_FILE"); f != "" {
		eng.JoeMessages = &dispatch.ArchiveMessages{URLFile: f}
	}
	// Fix verdicts read the rollout from the factory's Argo CD Application
	// (HOME-1522).
	if fv := cfg.File.FixVerdicts; fv != nil {
		releases, err := newArgoRelease(fv.ArgoNamespace, fv.ArgoApplication)
		if err != nil {
			return err
		}
		eng.Releases = releases
	}
	if cfg.NotifyURL != "" {
		eng.NotifyTriageRun = func(ctx context.Context, d dispatch.TriageRunDigest) error {
			return notifier.Notify(ctx, "info", notify.Text{KeyDate: d.StartedAt, Key: "triage-run/" + d.Run, Title: "Scheduled agent digest", Triage: &notify.TriageCounts{Cards: d.Cards, Unresolved: d.Unresolved, Done: d.Done, Refused: d.Refused, Observe: d.Held, PRs: d.PRs, Applied: d.Applied, Rejected: d.Rejected}})
		}
	}
	configureTriageDigest(eng, cfg, posted, notifier.Notify)
	if cfg.NotifyURL != "" {
		eng.NotifyDelivery = func(ctx context.Context, day string, report notify.Delivery) error {
			return notifier.Notify(ctx, "info", notify.Text{Key: "delivery/" + day, Title: "Daily delivery", Delivery: &report})
		}
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	// Status starts only after Acquire. Each outbound request checks the same
	// writer, and loss of it cancels every loop and in-progress read. Wait for
	// the status loop as well as heartbeats before releasing the lock.
	beginAttempt := func(ctx context.Context, messageID string) error {
		err := eng.BeginStatusRead(ctx, messageID)
		if errors.Is(err, store.ErrNotWriter) {
			cancel(err)
		}
		return err
	}
	clusterConfig, err := cluster()
	if err != nil {
		return err
	}
	clusterConfig.NextProtos = []string{"http/1.1"}
	clusterConfig.Wrap(func(next http.RoundTripper) http.RoundTripper {
		return tokenReviewTransport{next: next, begin: beginAttempt}
	})
	kube, err := kubernetes.NewForConfig(clusterConfig)
	if err != nil {
		return err
	}

	var pinServer *http.Server
	var refreshPin func(context.Context)
	if issuer := os.Getenv("FACTORY_TASK_PIN_ACTOR_ISSUER"); issuer != "" {
		pinServer, refreshPin, err = taskpin.PrepareOwnerServer(issuer, eng.ResolveAnalysisMain, log)
		if err != nil {
			return fmt.Errorf("task pin verifier: %w", err)
		}
	}

	for _, binding := range bindings {
		var conflict bool
		err := st.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM repo_binding WHERE name <> $1
			AND (itsaplan_project = $2 OR (owner = $3 AND repo = $4)))`,
			binding.Name, binding.ItsaplanProject, binding.Owner, binding.Repo).Scan(&conflict)
		if err != nil {
			return err
		}
		if conflict {
			return fmt.Errorf("binding %q conflicts with a stored repository or project", binding.Name)
		}
	}
	if missing := keys.Missing(); len(missing) > 0 {
		var established bool
		if err := st.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM writer)`).Scan(&established); err != nil {
			return err
		}
		if established {
			return fmt.Errorf("missing itsaplan API keys: %v", missing)
		}
		if err := keys.WaitForKeys(ctx, 30*time.Second, func(missing []string) {
			ready.set(phaseWaitingKeys)
			log.Info("waiting for itsaplan API keys", "missing", missing)
		}); err != nil {
			return err
		}
		ready.set(phaseStarting)
	}

	// A clean contention result lets the rollout retire the old writer.
	for {
		ok, err := eng.Acquire(ctx)
		ready.acquired(ok, err)
		if err != nil {
			// The database may still be unavailable after a session loss.
			log.Warn("cannot acquire writer", "error", err)
		} else if ok {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(cfg.File.Intervals.AcquireRetry)):
		}
	}
	defer eng.Release()
	dispatchMetrics.Store(eng)
	defer dispatchMetrics.Store(nil)
	defer ready.set(phaseStarting)
	log.Info("writer acquired", "epoch", eng.Epoch(), "holder", cfg.Holder)

	// Leases are kept by their own loop so a slow call in a tick cannot let
	// itsaplan expire a run. Either loop ending stops this epoch.
	// Deferred in this order, the heartbeat loop is stopped and waited for
	// before the deferred Release closes the writer's connection.
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel(nil)
	statusHTTP := &http.Client{Timeout: status.ReadTimeout, Transport: &status.WriterTransport{Begin: beginAttempt}}
	statusPlan := &itsaplan.Client{
		Limits:        limits,
		NeedsYouCache: &itsaplan.NeedsYouCache{},
		BaseURL:       cfg.ItsaplanURL, KeyFunc: keys.Key,
		Coordinator: cfg.File.Coordinator.Key, HTTP: statusHTTP,
	}
	eng.SetHoldReaders(statusPlan, nil)
	var statusGitHub status.GitHub
	if cfg.BrokerURL != "" {
		reader := &github.Client{
			BaseURL: cfg.GitHubURL, HTTP: statusHTTP, RateLimit: githubLimits, ETags: githubETags, ObserveRequest: observeRequest,
			Tokens: &github.BrokerTokens{
				URL: cfg.BrokerURL, HTTP: statusHTTP,
				Bearer: &kagent.TokenSource{Path: cfg.BrokerTokenFile},
			},
		}
		eng.RecoverGuardRef = func(ctx context.Context, agent kagent.AgentRef, session, request, revision, expected string, attempt int) error {
			ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
			defer cancel()
			id := strings.TrimPrefix(request, "guard-")
			branch := "factory/canary-" + id
			message := guardMessage(session, id, revision, os.Getenv("FACTORY_GUARD_ORIGIN"), "cleanup")
			message.MessageID = fmt.Sprintf("%s-retry-%d", message.MessageID, attempt)
			record := func(ctx context.Context, phase string) error {
				return beginAttempt(ctx, "guard-recovery/"+request+"/"+phase)
			}
			_, err := runGuardPhase(ctx, agent, a2a, message, "cleanup", record)
			if err != nil {
				return err
			}
			tip, err := reader.BranchHead(ctx, "jomcgi-org/homelab", branch)
			if errors.Is(err, github.ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			if tip != expected {
				return errors.New("unexpected tip during guard ref recovery")
			}
			return errors.New("guard ref remains after cleanup")
		}
		for _, binding := range cfg.File.Bindings {
			if binding.Name != os.Getenv("FACTORY_GUARDED_BINDING") {
				continue
			}
			releaseReader, err := newArgoRelease(os.Getenv("FACTORY_GUARD_ARGO_NAMESPACE"), os.Getenv("FACTORY_GUARD_ARGO_APPLICATION"))
			if err != nil {
				return err
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				watchGuardRollouts(ctx, log, releaseReader, beginAttempt, m.GuardProbeFailed, time.After, func(ctx context.Context, revision string) error {
					ctx, _, err := caller.Pin(ctx)
					if err != nil {
						return err
					}
					return sharedGuardProbe(ctx, binding.KagentAgent, os.Getenv("FACTORY_GUARD_ORIGIN"), revision, sessions, a2a, reader, eng.TrackGuardSession, eng.SetGuardRef, beginAttempt, m.GuardProbeFailed)
				})
			}()
		}
		eng.SetHoldReaders(statusPlan, reader)
		statusGitHub = reader
		if u := cfg.File.ReviewerGoalURL; u != "" {
			eng.EnableManualGoalFeedback(statusPlan, reader, &dispatch.GoalReasonsClient{BaseURL: u, HTTP: statusHTTP})
		}
	}
	statusSource := &status.Source{
		Store: st, Plan: statusPlan, GitHub: statusGitHub,
		Bindings: cfg.File.Bindings, IssueURL: cfg.File.Links.Issue,
	}
	statusHandler := &status.Handler{Load: statusSource.Load, Log: log}
	wg.Add(1)
	go func() {
		defer wg.Done()
		statusHandler.Run(ctx)
	}()
	decision := &itsaplan.DecisionHandler{
		WithFence: st.WithDecisionFence,
		Plan:      statusPlan,
		Origin:    os.Getenv("ITSAPLAN_APP_URL"),
		Password:  func() (string, error) { return config.ReadKey("/var/run/secrets/joe-sessions/password") },
	}
	for _, b := range cfg.File.Bindings {
		decision.Projects = append(decision.Projects, b.ItsaplanProject)
	}
	statusMux := http.NewServeMux()
	registerStoryboardRoute(statusMux, kube, storyboardNarrative(cfg.KagentURL, tokens, beginAttempt))
	statusMux.Handle("/status", statusHandler)
	statusMux.Handle("POST /decide", decisionAccess(kube, decision))
	statusServer := &http.Server{
		Addr: cfg.StatusAddr, Handler: statusMux,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 35 * time.Second, IdleTimeout: 30 * time.Second,
	}
	go func() {
		if err := statusServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("status server", "error", err)
		}
	}()
	defer statusServer.Close()

	phaseMux := http.NewServeMux()
	phaseMux.HandleFunc("GET /run-phases", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		issueID, err := strconv.ParseInt(r.URL.Query().Get("issueId"), 10, 64)
		if err != nil || issueID < 1 {
			http.Error(w, "Invalid issue ID", http.StatusBadRequest)
			return
		}
		readCtx, cancel := context.WithTimeout(r.Context(), 1500*time.Millisecond)
		defer cancel()
		items, err := eng.RunPhases(readCtx, issueID)
		if err != nil {
			http.Error(w, "Run phases unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			Items []dispatch.RunPhase `json:"items"`
		}{Items: items})
	})
	if reviewer := cfg.File.ReviewerGoalURL; reviewer != "" {
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		phaseMux.HandleFunc("GET /issue-review", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			issueID, err := strconv.ParseInt(r.URL.Query().Get("issueId"), 10, 64)
			if err != nil || issueID < 1 {
				http.Error(w, "Invalid issue ID", http.StatusBadRequest)
				return
			}
			readCtx, cancel := context.WithTimeout(r.Context(), 1500*time.Millisecond)
			defer cancel()
			review, err := eng.IssueReviewQueue(readCtx, issueID, reviewer, client)
			if err != nil {
				http.Error(w, "Review queue unavailable", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(review)
		})
		phaseMux.HandleFunc("GET /project-reviews", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			readCtx, cancel := context.WithTimeout(r.Context(), 1500*time.Millisecond)
			defer cancel()
			reviews, err := eng.ProjectReviews(readCtx, r.URL.Query().Get("project"), reviewer, client)
			if err != nil {
				http.Error(w, "Review queue unavailable", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(reviews)
		})
	}

	phaseServer := &http.Server{
		Addr: ":8085", Handler: phaseMux, ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second,
	}
	go func() {
		if err := phaseServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("run phase server", "error", err)
		}
	}()
	defer phaseServer.Close()

	if pinServer != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			refreshPin(ctx)
		}()
		go func() {
			if err := pinServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("task pin server", "error", err)
			}
		}()
		defer pinServer.Close()
	}

	if at := cfg.File.AlertTickets; at != nil {
		// Each request is journaled and fenced like a status read, and the
		// itsaplan calls share the coordinator key's request limits.
		alertHTTP := &http.Client{Timeout: 30 * time.Second, Transport: &status.WriterTransport{Begin: beginAttempt}}
		syncer := &alerts.Syncer{
			DB: st.DB,
			Plan: &itsaplan.Client{
				Limits: limits, BaseURL: cfg.ItsaplanURL, KeyFunc: keys.Key,
				Coordinator: cfg.File.Coordinator.Key, HTTP: alertHTTP,
			},
			Source: &alerts.Prometheus{BaseURL: at.PrometheusURL, HTTP: alertHTTP},
			Log:    log,
			Now:    time.Now,
			Config: alerts.Config{
				Project: at.Project, Label: at.Label, GrafanaURL: at.GrafanaURL,
				MinFiring: time.Duration(at.MinFiring), Window: time.Duration(at.Window),
				ResolveAfter: time.Duration(at.ResolveAfter), MaxWrites: at.MaxWrites,
				// A flapping alert gets at most one comment a day.
				NoticeGap: 24 * time.Hour,
			},
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			syncer.Run(ctx, time.Duration(at.Interval))
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		err := eng.RunHeartbeats(ctx, time.Duration(cfg.File.Intervals.Heartbeat)/4)
		cancel(err)
	}()

	// The escaped-defect scan has its own loop and read budget, so a long
	// scan or the first backfill never delays the dispatch tick (HOME-1520).
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := eng.RunEscapedDefects(ctx, time.Minute); err != nil && !errors.Is(err, context.Canceled) {
			cancel(err)
		}
	}()

	// With GitHub webhook wakeups, a committed fact starts a tick at once
	// instead of at the next poll (HOME-1096).
	var wake <-chan *pq.Notification
	if githubWakeups || len(githubWakeRepos) > 0 {
		listener := pq.NewListener(cfg.DatabaseURL, time.Second, time.Minute, func(_ pq.ListenerEventType, err error) {
			if err != nil {
				log.Warn("GitHub state listener", "error", err)
			}
		})
		defer listener.Close()
		go func() {
			if err := listener.Listen("github_state"); err != nil {
				log.Warn("cannot listen for GitHub state", "error", err)
			}
		}()
		wake = listener.Notify
	}
	tick := time.NewTicker(time.Duration(cfg.File.Intervals.Poll))
	defer tick.Stop()
	var lastTick time.Time
	smokeDone := false
	for {
		if !smokeDone {
			if err := notifier.Notify(ctx, "info", notify.Text{Key: notify.SmokeKey, Title: "Factory notify sink is live"}); err != nil {
				log.Warn("notify smoke pending", "error", err)
			} else {
				smokeDone = true
			}
		}
		lastTick = time.Now()
		if err := eng.Tick(ctx); err != nil {
			if errors.Is(err, store.ErrNotWriter) {
				// Stop this epoch before reacquiring.
				return err
			}
			if ctx.Err() == nil {
				log.Error("tick", "error", err)
			}
		}
	wait:
		for {
			select {
			case <-ctx.Done():
				if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
					return cause
				}
				return context.Canceled
			case <-tick.C:
				break wait
			case <-wake:
				if githubWakeups {
					gather := time.After(max(250*time.Millisecond, 2*time.Second-time.Since(lastTick)))
					for {
						select {
						case <-wake:
						case <-gather:
							break wait
						case <-ctx.Done():
							break wait
						}
					}
				}
				if err := eng.WakeGitHub(ctx); err != nil {
					if errors.Is(err, store.ErrNotWriter) {
						return err
					}
					log.Error("GitHub wake", "error", err)
				}
			}
		}
	}
}

// storyboardNarrative accepts facts only. The connector owns the destination,
// operation, message identity and credentials used at the trusted listener.
func storyboardNarrative(base string, tokens *kagent.TokenSource, begin func(context.Context, string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		facts, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil || !json.Valid(facts) {
			http.Error(w, "invalid narrative input", http.StatusBadRequest)
			return
		}
		id := fmt.Sprintf("storyboard/%x", sha256.Sum256(append([]byte(r.Header.Get("X-Storyboard-Attempt")+"\x00"), facts...)))
		body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": "SendMessage", "params": map[string]any{
			"configuration": map[string]bool{"returnImmediately": false},
			"message":       map[string]any{"messageId": id, "role": "ROLE_USER", "parts": []map[string]string{{"text": string(facts)}}},
		}})
		if err != nil {
			http.Error(w, "encoding failed", 500)
			return
		}
		req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, base+"/agents/storyboard-agent/storyboard", bytes.NewReader(body))
		if err != nil {
			http.Error(w, "invalid upstream", 500)
			return
		}
		token, err := tokens.Token()
		if err != nil {
			http.Error(w, "upstream credential unavailable", 503)
			return
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("A2A-Version", "1.0")
		client := http.Client{Timeout: 95 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(100 * time.Second)); err != nil {
			http.Error(w, "deadline unavailable", 500)
			return
		}
		if err := begin(req.Context(), id); err != nil {
			http.Error(w, "writer unavailable", http.StatusServiceUnavailable)
			return
		}
		res, err := client.Do(req)
		if err != nil {
			http.Error(w, "agent unavailable", 502)
			return
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			http.Error(w, "agent request failed", 502)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.Copy(w, io.LimitReader(res.Body, 131073))
	}
}

func registerStoryboardRoute(mux *http.ServeMux, kube kubernetes.Interface, dispatch http.Handler) {
	reviewer := auth.Reviewer{Client: kube, Audience: "factory-storyboard-narrative"}
	mux.Handle("POST /storyboard/narrative", reviewer.Require([]string{"system:serviceaccount:factory:factory-storyboard"}, dispatch))
}

func decisionAccess(kube kubernetes.Interface, handler http.Handler) http.Handler {
	reviewer := auth.Reviewer{Client: kube, Audience: "factory-decide"}
	return reviewer.Require([]string{"system:serviceaccount:factory-landing:factory-landing", "system:serviceaccount:factory-discord:discord-bridge"}, handler)
}

type tokenReviewTransport struct {
	next  http.RoundTripper
	begin func(context.Context, string) error
}

func (t tokenReviewTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	const id = "decision/tokenreview"
	if err := t.begin(req.Context(), id); err != nil {
		return nil, err
	}
	req = req.Clone(req.Context())
	req.Close = true // Prevent transport retries on a reused connection.
	req.Header.Set("X-Request-ID", id)
	return t.next.RoundTrip(req)
}

// plannerRuntime maps the planner config. Absent, no planner session starts.
func plannerRuntime(p *config.Planner) *dispatch.PlannerRuntime {
	if p == nil {
		return nil
	}
	rt := &dispatch.PlannerRuntime{
		AgentKey:   p.AgentKey,
		Agent:      kagent.AgentRef{Namespace: p.KagentNamespace, Name: p.KagentAgent},
		RunTimeout: time.Duration(p.RunTimeout),
	}
	for name, a := range p.Agents {
		if rt.Agents == nil {
			rt.Agents = map[string]kagent.AgentRef{}
		}
		rt.Agents[name] = kagent.AgentRef{Namespace: a.KagentNamespace, Name: a.KagentAgent}
	}
	return rt
}

// applyMigrations retries migrations.Apply in process. A first apply of
// HOME-1163 takes short table locks that a long read can refuse (lock
// timeout or deadlock); each migration rolls back whole, so a retry is safe,
// and the pod does not crash-loop on a busy minute.
func applyMigrations(ctx context.Context, log *slog.Logger, db *sql.DB) error {
	const tries = 6
	wait := 5 * time.Second
	var err error
	for i := 1; i <= tries; i++ {
		if err = migrations.Apply(ctx, db); err == nil {
			return nil
		}
		if i == tries {
			break
		}
		log.Warn("migrations failed; retrying", "try", i, "of", tries, "in", wait, "err", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		wait = min(2*wait, 60*time.Second)
	}
	return err
}

func holdArbiter(c *config.HoldArbiter) *dispatch.HoldArbiter {
	if c == nil {
		return nil
	}
	return &dispatch.HoldArbiter{
		Agent:       kagent.AgentRef{Namespace: c.KagentNamespace, Name: c.KagentAgent},
		Timeout:     time.Duration(c.Timeout),
		MaxInFlight: c.MaxInFlight,
	}
}

func sessionMerges(c *config.SessionMerges) *dispatch.SessionMerges {
	if c == nil {
		return nil
	}
	return &dispatch.SessionMerges{
		Project: c.Project, Interval: time.Duration(c.Interval), Lookback: time.Duration(c.Lookback),
		StuckAfter: time.Duration(c.StuckAfter), SessionUser: c.SessionUser,
		OwnerUser: c.OwnerUser, OwnerLogin: c.OwnerLogin,
	}
}
