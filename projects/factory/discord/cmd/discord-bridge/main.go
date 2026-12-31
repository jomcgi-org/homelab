// discord-bridge connects Bosun to Discord's gateway (HOME-162): it answers
// messages that tag the bot in allowlisted servers, with memory from
// hindsight-discord and direct Agent Substrate turns streaming SSE events from
// factory-artifacts. When the policy sets `openrouter`, the default agent's
// turns are direct calls to OpenRouter instead (HOME-2799). In a server whose
// policy sets `ingest`, it also stores every human message (HOME-833). With BACKFILL_ENABLED, it also replays the
// history of each server with `history: true` into its bank in the background
// (HOME-164, HOME-836). With ARCHIVE_DATABASE_URL_FILE, it also keeps the
// verbatim archive of every message for Bosun's history tools (HOME-909). With
// PEER_MCP_AUDIENCE, it serves the peer tools at POST /peers/mcp (HOME-2791).
// With `openrouter.peers` in the policy, OpenRouter turns call the same tools
// inside the bridge. The bridge also runs the memory, history and reminder tools of
// those turns, and posts each reminder when it is due. With SESSION_MESH_CONTROL_URL,
// it makes live apps for the servers whose policy sets `apps` (HOME-2798). With
// FACTORY_RUN_EVAL_URL, OpenRouter turns can run scripts in a sandbox of factory-run.
// With BOSUN_FETCH_URL, they can read web pages through bosun-fetch, and with
// DISCORD_PDF_URL, PDFs through bosun-pdf.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"k8s.io/client-go/kubernetes"
	k8srest "k8s.io/client-go/rest"

	"github.com/jomcgi/homelab/projects/bosun/stream"
	"github.com/jomcgi/homelab/projects/factory/broker/auth"
	"github.com/jomcgi/homelab/projects/factory/discord"
	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("discord bridge stopped", "error", err)
		os.Exit(1)
	}
}

// fileValue reads a mounted Secret file on each use, so a rotated value
// applies without a restart.
func fileValue(path string) func() (string, error) {
	return func() (string, error) {
		if path == "" {
			return "", os.ErrNotExist
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		v := strings.TrimSpace(string(b))
		if v == "" {
			return "", fmt.Errorf("%s is empty", path)
		}
		return v, nil
	}
}

func env(name string) (string, error) {
	v := os.Getenv(name)
	if v == "" {
		return "", fmt.Errorf("%s is not set", name)
	}
	return v, nil
}

func firstEnv(names ...string) string {
	for _, name := range names {
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			return v
		}
	}
	return ""
}

// durationEnv reads a Go duration, or def when name is unset.
func durationEnv(name string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(name)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", name, err)
	}
	return d, nil
}

func notifyAuthenticator(log *slog.Logger) (func(context.Context, string) (string, error), []string) {
	rawSubjects := strings.TrimSpace(os.Getenv("FACTORY_NOTIFY_ALLOWED_SUBJECTS"))
	if rawSubjects == "" {
		return nil, nil
	}
	var allowed []string
	for _, s := range strings.Split(rawSubjects, ",") {
		if s = strings.TrimSpace(s); s != "" {
			allowed = append(allowed, s)
		}
	}
	if len(allowed) == 0 {
		return nil, nil
	}
	audience := strings.TrimSpace(os.Getenv("FACTORY_NOTIFY_TOKEN_AUDIENCE"))
	if audience == "" {
		audience = "bosun-notify"
	}
	cfg, err := k8srest.InClusterConfig()
	if err != nil {
		log.Warn("notify token review unavailable outside cluster", "error", err)
		return nil, allowed
	}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		log.Warn("notify token review client failed", "error", err)
		return nil, allowed
	}
	reviewer := &auth.Reviewer{Client: client, Audience: audience, Logger: log}
	return reviewer.Review, allowed
}

// reminderEvery is how often the bridge posts the reminders that are due.
const reminderEvery = 15 * time.Second

// usageWait bounds how long the start waits for the ticket threads and the earlier
// spend (HOME-2799, HOME-2862).
const usageWait = 15 * time.Second

type runOptions struct {
	restBase string
	onListen func(addr string)
	// onBridge gets the bridge when its agents are set.
	onBridge func(b *discord.Bridge)
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return runContext(ctx, log, runOptions{})
}

func runContext(ctx context.Context, log *slog.Logger, opts runOptions) error {
	var cfg struct {
		policy, token              string
		hindsightURL, hindsightKey string
		artifactsURL, artifactsTok string
		ateEndpoint, ateServerName string
		ateCAFile, ateTokenFile    string
		health                     string
	}
	for name, dst := range map[string]*string{
		"DISCORD_POLICY_FILE":  &cfg.policy,
		"DISCORD_TOKEN_FILE":   &cfg.token,
		"HINDSIGHT_URL":        &cfg.hindsightURL,
		"HINDSIGHT_KEY_FILE":   &cfg.hindsightKey,
		"ARTIFACTS_URL":        &cfg.artifactsURL,
		"ARTIFACTS_TOKEN_FILE": &cfg.artifactsTok,
		"ATE_ENDPOINT":         &cfg.ateEndpoint,
		"ATE_SERVER_NAME":      &cfg.ateServerName,
		"ATE_CA_FILE":          &cfg.ateCAFile,
		"ATE_TOKEN_FILE":       &cfg.ateTokenFile,
		"HEALTH_ADDR":          &cfg.health,
	} {
		v, err := env(name)
		if err != nil {
			return err
		}
		*dst = v
	}
	data, err := os.ReadFile(cfg.policy)
	if err != nil {
		return err
	}
	policy, err := discord.ParsePolicy(data)
	if err != nil {
		return err
	}
	streamClient, err := stream.NewClient(cfg.artifactsURL, cfg.artifactsTok)
	if err != nil {
		return err
	}
	ateConn, err := discord.DialATE(discord.ATEConfig{
		Endpoint:   cfg.ateEndpoint,
		ServerName: cfg.ateServerName,
		CAFile:     cfg.ateCAFile,
		TokenFile:  cfg.ateTokenFile,
	})
	if err != nil {
		return err
	}
	defer ateConn.Close()

	peerVerifier, err := newPeerVerifier(log)
	if err != nil {
		return err
	}
	factory := &directATEFactory{
		ate:                  ateapi.NewControlClient(ateConn),
		stream:               streamClient,
		cfg:                  policy.DirectAte,
		sessionMeshActorHost: strings.TrimSpace(os.Getenv("SESSION_MESH_ACTOR_HOST")),
		sessionMeshAtespaces: listEnv("SESSION_MESH_ATESPACES"),
		log:                  log,
	}
	if peerVerifier != nil {
		factory.peerAllowed = policy.Peers.HasTargets
	}
	defaultPool := factory.pool(defaultPoolName, discord.DirectAtePool{
		Atespace: "factory-discord-agent",
		Pool:     "bosun",
		Class:    "interactive",
	})

	botToken := fileValue(cfg.token)
	rest := &discord.REST{Base: opts.restBase, Token: botToken}
	memory := &discord.Hindsight{BaseURL: strings.TrimSuffix(cfg.hindsightURL, "/"), Key: fileValue(cfg.hindsightKey), RecallTokens: 600}
	bridge := &discord.Bridge{
		Config:  policy,
		Agent:   factory.defaultRunner(defaultPool).Stateless(),
		Memory:  memory,
		Replies: rest,
		Log:     log,
		// Only allowlisted servers are cached: anyone can add the bot.
		Places: &discord.Places{Keep: func(id string) bool { _, ok := policy.Guilds[id]; return ok }},
		// History reads a channel's conversation since Bosun's last
		// message; Lookup names a mentioned user that no message named.
		History: rest,
		Lookup:  &discord.UserLookup{Users: rest},
		// Which server each server agent session serves, for the notes
		// tools (HOME-918, GET /sessions/{id}).
		SessionPlaces: &discord.SessionPlaces{},
		// Server agent turns see the images Joe sends (HOME-939).
		Images: &discord.ImageFetcher{HTTP: &http.Client{Timeout: 30 * time.Second}},
	}
	if peerVerifier != nil {
		bridge.PeerAgent = factory.peerRunner(defaultPool).Stateless()
	}
	if u := os.Getenv("DISCORD_RENDER_URL"); u != "" {
		bridge.Render = &discord.HTTPRenderer{BaseURL: u}
		log.Info("renderer on", "url", u)
	}
	if err := wireCodeRun(log, bridge); err != nil {
		return err
	}
	if err := wireWebFetch(log, bridge); err != nil {
		return err
	}
	if err := wirePDF(log, bridge); err != nil {
		return err
	}
	if err := wireOpenRouter(log, bridge); err != nil {
		return err
	}
	wireOperatorUser(log, bridge)
	wireShare(log, bridge)
	wireServerAgents(log, bridge, factory)
	wireUnsafe(log, bridge, factory)
	wireExplorer(log, bridge, factory)
	if err := wireOperator(log, bridge, rest, factory); err != nil {
		return err
	}
	warnPlaceServers(log, policy.DirectAte)
	// Turns run on work, not ctx: on SIGTERM the gateway closes, so no new
	// turn starts, and the bridge drains the in-flight turns before work
	// ends (Bridge.Drain).
	work, stopWork := context.WithCancel(context.Background())
	defer stopWork()
	drain, err := durationEnv("DISCORD_DRAIN_TIMEOUT", 5*time.Minute)
	if err != nil {
		return err
	}
	catchUp, err := durationEnv("DISCORD_CATCHUP_WINDOW", discord.CatchUpWindow)
	if err != nil {
		return err
	}

	// A server with `ingest` stores every human message (HOME-833). The
	// ingestor outlives the gateway so the last turns' lines are stored.
	intents := discord.IntentsFor(policy)
	// Joe's ✅ confirms a triage decision proposal (discord/proposals.go).
	proposals := os.Getenv("DISCORD_DECISION_PROPOSALS") == "on" && os.Getenv("DISCORD_REQUESTS_URL") != "" &&
		os.Getenv("ARCHIVE_DATABASE_URL_FILE") != ""
	if bridge.Share != nil || bridge.Unsafe != nil || proposals {
		// Joe's ✅ confirms a share link (discord/share.go); his 🥊 takes a
		// gloves-off offer (discord/offer.go).
		intents |= discord.IntentGuildMessageReactions
	}

	reg := prometheus.NewRegistry()
	backfill, err := newBackfill(log, policy, rest, bridge.Places, cfg.hindsightURL, fileValue(cfg.hindsightKey), reg)
	if err != nil {
		return err
	}
	// The verbatim archive (HOME-909) outlives the gateway, as the ingestor
	// does, so the last events are written.
	bridge.TurnMetrics = discord.NewTurnMetrics(reg)
	archiver, archiveStore := newArchive(log, policy, bridge.Places, reg)
	if err := wireImageIndex(archiver, archiveStore, bridge.Images); err != nil {
		return err
	}
	if proposals && archiveStore != nil {
		bridge.Proposals = archiveStore
	}
	if archiver != nil {
		archiver.Unsafe = bridge       // Unsafe mode turns are never archived (HOME-938).
		bridge.Archive = archiver      // A refused message's row is cleared (HOME-938).
		bridge.Failures = archiveStore // Each failed turn's reason (HOME-504).
		// The history and reminder tools of OpenRouter turns.
		bridge.HistoryReader, bridge.Reminders = archiveStore, archiveStore
		// invariant: HOME-2854-1
		if archiver.ImageIndex != nil {
			bridge.ImageReader = archiveStore
		}
		bridge.Stats = archiveStore // server_activity and bosun_usage (HOME-2808).
		bridge.Notes = archiveStore // note_set, note_get, note_list and note_delete.
		wireTickets(bridge, rest, archiver, archiveStore, backfill)
	}
	if err := wireApps(log, bridge, archiveStore); err != nil {
		return err
	}
	if bridge.Apps != nil && bridge.Channels == nil {
		bridge.Channels = rest
	}
	// The archive's database also keeps what each turn cost, so the cost limits
	// hold across restarts (HOME-2799).
	var usage discord.UsageStore
	if archiveStore != nil {
		usage = archiveStore
	}
	bridge.Costs = discord.NewCostLimiter(policy, usage, log)
	if opts.onBridge != nil {
		opts.onBridge(bridge)
	}

	ln, err := net.Listen("tcp", cfg.health)
	if err != nil {
		return fmt.Errorf("listen %s: %w", cfg.health, err)
	}

	ingestDone := make(chan struct{})
	stopIngest := func() {}
	if intents&discord.IntentMessageContent != 0 {
		bridge.Ingest = &discord.Ingestor{Memory: memory, Log: log}
		ictx, cancel := context.WithCancel(context.Background())
		stopIngest = cancel
		go func() {
			defer close(ingestDone)
			bridge.Ingest.Run(ictx)
		}()
	} else {
		close(ingestDone)
	}

	archiveDone := make(chan struct{})
	stopArchive := func() {}
	if archiver != nil {
		if backfill != nil {
			backfill.Importer.Archive = archiver
		}
		actx, cancel := context.WithCancel(context.Background())
		stopArchive = cancel
		go func() {
			defer close(archiveDone)
			router, _ := bridge.Agent.(*discord.OpenRouterAgent)
			runArchive(actx, log, archiver, archiveStore, router)
		}()
	} else {
		close(archiveDone)
	}
	costsDone := make(chan struct{})
	costsCtx, stopCosts := context.WithCancel(context.Background())
	defer stopCosts()
	go func() {
		defer close(costsDone)
		bridge.Costs.Run(costsCtx)
	}()
	// The backfill starts once the gateway is ready, with Bosun's user ID
	// from READY. It stops with ctx.
	ready := make(chan struct{})
	var readyOnce sync.Once
	onReady := func(u discord.User) {
		bridge.SetBot(u)
		if archiver != nil {
			archiver.SetBot(u)
		}
		readyOnce.Do(func() {
			if backfill != nil {
				backfill.Importer.BotID = u.ID
			}
			close(ready)
		})
	}
	// After a restart, answer Joe's tags that the old bridge left
	// unanswered, once, after READY.
	go func() {
		select {
		case <-ready:
			bridge.CatchUp(work, rest, catchUp)
		case <-ctx.Done():
		}
	}()
	// After READY, so the bridge knows the channels when it posts a reminder.
	go func() {
		select {
		case <-ready:
			bridge.RunReminders(ctx, reminderEvery)
		case <-ctx.Done():
		}
	}()
	// Explorer sessions past the TTL or the cap are deleted each hour.
	go bridge.RunExploreSweep(ctx, time.Hour)
	if u := os.Getenv("DISCORD_REQUESTS_URL"); u != "" {
		// Replies to Joe's finished factory requests (HOME-943).
		replies := &discord.RequestReplies{
			URL: u, REST: rest, Log: log,
			Allowed: func(g string) bool { _, ok := policy.Guilds[g]; return ok },
		}
		go replies.Run(ctx)
		log.Info("request replies on", "url", u)
		if bridge.Proposals != nil {
			// Joe's triage decision proposals (HOME-963).
			dp := &discord.DecisionProposals{
				URL: u, REST: rest, Store: archiveStore, Log: log,
				Allowed: func(g string) bool { _, ok := policy.Guilds[g]; return ok },
			}
			go dp.Run(ctx)
			log.Info("decision proposals on")
		}
	}
	if backfill != nil {
		// Nothing waits for its end: the next pass finds what this one left.
		go backfill.Run(ctx, ready)
	}

	gateway := &discord.Gateway{
		REST:      rest,
		Token:     botToken,
		OnReady:   onReady,
		OnMessage: func(m discord.Message) { bridge.Handle(work, m) },
		// Off the gateway's reader: a confirmed share signs and posts.
		OnReaction: func(r discord.ReactionAdd) { go bridge.HandleReaction(work, r) },
		Places:     bridge.Places,
		Log:        log,
		Intents:    intents,
	}
	if base := os.Getenv("DISCORD_DECISION_CONNECTOR"); base != "" {
		user, err := fileValue(firstEnv("DISCORD_OPERATOR_USER_FILE", "OPERATOR_USER_ID_FILE"))()
		if err != nil || user == "" {
			log.Error("escalation recipient unavailable")
		} else {
			tokenPath := firstEnv("DISCORD_DECISION_TOKEN_FILE")
			if tokenPath == "" {
				tokenPath = cfg.artifactsTok
			}
			gateway.Decisions = &discord.Decisions{REST: rest, Base: base, Operator: user, Token: fileValue(tokenPath)}
			go gateway.Decisions.Run(ctx, log)
		}
	}
	if archiver != nil {
		gateway.OnArchive = archiver.Event
	}
	reg.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "factory_discord_gateway_connected",
		Help: "Whether the current Discord gateway session is ready or resumed.",
	}, func() float64 {
		if gateway.Connected() {
			return 1
		}
		return 0
	}))

	notifyAuth, notifySubjects := notifyAuthenticator(log)
	mux := http.NewServeMux()
	if err := wireFactoryTools(ctx, log, mux, bridge, rest, archiveStore); err != nil {
		return err
	}
	mux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	mux.Handle("POST /notify", discord.NotificationHandler(policy.NotificationChannels, notifyAuth, notifySubjects, rest))
	mux.Handle("GET /sessions/{id}", bridge.SessionPlaces)
	mux.HandleFunc("GET /places", bridge.Places.ServeNames)
	if peerVerifier != nil {
		go peerVerifier.Run(ctx)
		mux.Handle("/peers/mcp", &discord.PeersHandler{Bridge: bridge, Verifier: peerVerifier, Log: log.With("service", "peers")})
	}
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("health server", "error", err)
		}
	}()
	defer server.Close()
	if opts.onListen != nil {
		opts.onListen(ln.Addr().String())
	}

	// The bridge registers no slash commands. Clear any the old hub bot left,
	// so the picker lists none. A failure only logs: the bridge works without it.
	if err := rest.ClearCommands(ctx); err != nil {
		log.Warn("clear stale slash commands", "error", err)
	}

	mode := "direct-ate"
	if policy.OpenRouter != nil {
		mode = "openrouter"
	}
	log.Info("discord bridge starting",
		"guilds", len(policy.Guilds),
		"mode", mode,
		"ate_endpoint", cfg.ateEndpoint,
		"artifacts_url", cfg.artifactsURL,
		"default_pool", defaultPool.Atespace+"/"+defaultPool.Pool,
		"direct_ate_mode", os.Getenv("BOSUN_DIRECT_ATE_MODE"),
		"intents", intents,
		"backfill", backfill != nil,
		"archive", archiver != nil,
	)
	// Until the ticket threads are read, the bridge holds the messages of each
	// thread. Give the database time first, as for the earlier spend.
	began := time.Now()
	if !bridge.Tickets.WaitLoaded(ctx, usageWait) && ctx.Err() == nil {
		log.Warn("the ticket threads are not read yet; messages in threads wait until they are")
	}
	// Without the earlier spend, the limiter refuses each turn that has a cost
	// limit. Give the database time first, so that a restart refuses nobody.
	if !bridge.Costs.WaitLoaded(ctx, usageWait-time.Since(began)) && ctx.Err() == nil {
		log.Warn("the earlier spend is not read yet; turns with a cost limit are refused until it is")
	}
	err = gateway.Run(ctx)
	bridge.Drain(drain)
	stopWork()
	bridge.Wait()
	stopIngest()
	<-ingestDone
	// Before the archive closes the database.
	stopCosts()
	<-costsDone
	stopArchive()
	<-archiveDone
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}
