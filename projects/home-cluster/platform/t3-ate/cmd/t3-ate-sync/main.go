package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/acp"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/syncer"
)

const defaultSocketPath = "/run/t3-ate-client/bridge.sock"

var version = "0.1.0"

type stringSliceFlag []string

func (f *stringSliceFlag) String() string { return strings.Join(*f, ",") }
func (f *stringSliceFlag) Set(v string) error {
	*f = append(*f, v)
	return nil
}

func main() {
	var (
		socketFlag        string
		bridgeURLFlag     string
		tokenFileFlag     string
		tokenCmdFlag      string
		projectIDFlag     string
		projectRouteFlags stringSliceFlag
		groupRouteFlags   stringSliceFlag
		featureGrouping   bool
		defaultGroupFlag  string
		instanceIDFlag    string
		atespaceFlag      string
		t3OriginFlag      string
		t3BinFlag         string
		t3TokenFileFlag   string
		t3TokenCmdFlag    string
		includeOwnThreads bool
		includeCrashed    bool
		includeSuspended  int
		syncTitles        bool
		syncSettled       bool
		smartTitles       bool
		liveHistorySync   bool
		intervalFlag      time.Duration
		onceFlag          bool
		refreshFirstFlag  bool
		migrateFromFlag   string
		showVersion       bool
	)

	fs := flag.NewFlagSet("t3-ate-sync", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&socketFlag, "socket", "", fmt.Sprintf("Unix domain socket path for t3-ate-bridge (env: T3_ATE_SOCKET, default: %s)", defaultSocketPath))
	fs.StringVar(&bridgeURLFlag, "bridge-url", "", "HTTP(S) URL for t3-ate-bridge (env: T3_ATE_BRIDGE_URL)")
	fs.StringVar(&tokenFileFlag, "token-file", "", "Path to bearer token file for HTTP(S) bridge auth (env: T3_ATE_TOKEN_FILE)")
	fs.StringVar(&tokenCmdFlag, "token-cmd", "", "Shell command printing a bearer token for HTTP(S) bridge auth (env: T3_ATE_TOKEN_CMD)")
	fs.StringVar(&projectIDFlag, "project-id", "", "Default target T3 Code projectId to import factory threads into (env: T3_PROJECT_ID)")
	fs.Var(&projectRouteFlags, "project-route", "Repeatable <pattern>=<projectId> route mapping an atespace/agentId glob to a T3 project (env: T3_PROJECT_ROUTES, comma-separated)")
	fs.BoolVar(&featureGrouping, "feature-grouping", true, "Group Factory actors by feature before applying static routes")
	fs.Var(&groupRouteFlags, "group-route", "Repeatable <pattern>=<groupId>:<groupName> route placing matching threads in a collapsible sidebar folder inside the project (env: T3_GROUP_ROUTES, comma-separated)")
	fs.StringVar(&defaultGroupFlag, "default-group", "", "Optional fallback <groupId>:<groupName> sidebar folder for threads not matching any --group-route (env: T3_DEFAULT_GROUP)")
	fs.StringVar(&instanceIDFlag, "instance-id", "acpRegistry_ate", "T3 Code ACP provider instanceId (env: T3_INSTANCE_ID)")
	fs.StringVar(&atespaceFlag, "atespace", "", "Optional atespace filter for synced actors")
	fs.StringVar(&t3OriginFlag, "t3-origin", "", "T3 Code server HTTP origin (if empty, each call reads userdata/server-runtime.json in $T3CODE_HOME or ~/.t3)")
	fs.StringVar(&t3BinFlag, "t3-bin", "", "Path to local t3 CLI binary used for minting bearer tokens")
	fs.StringVar(&t3TokenFileFlag, "t3-token-file", "", "Optional bearer token file for T3 Code RPC auth")
	fs.StringVar(&t3TokenCmdFlag, "t3-token-cmd", "", "Optional shell command printing a T3 Code bearer token")
	fs.BoolVar(&includeOwnThreads, "include-own-threads", true, "Also import bridge-owned kagent threads into the target project")
	fs.BoolVar(&includeCrashed, "include-crashed", true, "Import crashed factory actors into the target project")
	fs.IntVar(&includeSuspended, "include-suspended", 5, "Maximum number of most-recent suspended factory actors to import per project/group bucket (0 disables)")
	fs.BoolVar(&syncTitles, "sync-titles", true, "Update managed actor thread titles when actor state changes (preserves manual renames)")
	fs.BoolVar(&syncSettled, "sync-settled", true, "Reflect actor state in T3 active/settled status (RUNNING/CRASHED=active, SUSPENDED/DELETED=settled)")
	fs.BoolVar(&smartTitles, "smart-titles", true, "Derive concise issue/PR titles from kagent prompts and attach model/tag/PR/issue metadata")
	fs.BoolVar(&liveHistorySync, "live-history-sync", true, "Incrementally refresh run-less imported threads with new kagent messages via importAcpRegistrySession(refresh: true)")
	fs.DurationVar(&intervalFlag, "interval", 15*time.Second, "Polling interval in daemon mode")
	fs.BoolVar(&onceFlag, "once", false, "Run a single sync pass and exit")
	fs.BoolVar(&refreshFirstFlag, "refresh-provider", false, "Call server.refreshProviders for the ATE instance before syncing")
	fs.StringVar(&migrateFromFlag, "migrate-from", "", "One-shot cleanup: delete 0-run auto-imported threads for this instanceId in the given legacy projectId before syncing (requires --once)")
	fs.BoolVar(&showVersion, "version", false, "Print version and exit")

	if err := fs.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		os.Exit(2)
	}

	if showVersion {
		fmt.Fprintf(os.Stdout, "t3-ate-sync %s\n", version)
		return
	}

	socketPath := firstNonEmpty(socketFlag, os.Getenv("T3_ATE_SOCKET"))
	bridgeURL := firstNonEmpty(bridgeURLFlag, os.Getenv("T3_ATE_BRIDGE_URL"))
	if socketPath == "" && bridgeURL == "" {
		socketPath = defaultSocketPath
	}
	projectID := firstNonEmpty(projectIDFlag, os.Getenv("T3_PROJECT_ID"))
	if projectID == "" {
		fmt.Fprintln(os.Stderr, "t3-ate-sync: --project-id (or T3_PROJECT_ID) is required")
		os.Exit(2)
	}
	instanceID := firstNonEmpty(instanceIDFlag, os.Getenv("T3_INSTANCE_ID"), "acpRegistry_ate")

	bridgeClient, err := acp.NewHTTPClient(acp.ClientConfig{
		SocketPath: socketPath,
		BridgeURL:  bridgeURL,
		TokenFile:  firstNonEmpty(tokenFileFlag, os.Getenv("T3_ATE_TOKEN_FILE")),
		TokenCmd:   firstNonEmpty(tokenCmdFlag, os.Getenv("T3_ATE_TOKEN_CMD")),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "t3-ate-sync: configure bridge client: %v\n", err)
		os.Exit(1)
	}

	t3Client, err := syncer.NewT3RPCClient(syncer.T3ClientConfig{
		Origin:    firstNonEmpty(t3OriginFlag, os.Getenv("T3_ORIGIN")),
		T3Bin:     t3BinFlag,
		TokenFile: t3TokenFileFlag,
		TokenCmd:  t3TokenCmdFlag,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "t3-ate-sync: configure T3 client: %v\n", err)
		os.Exit(1)
	}

	var rawRoutes []string
	if envRoutes := strings.TrimSpace(os.Getenv("T3_PROJECT_ROUTES")); envRoutes != "" {
		for _, entry := range strings.Split(envRoutes, ",") {
			if t := strings.TrimSpace(entry); t != "" {
				rawRoutes = append(rawRoutes, t)
			}
		}
	}
	rawRoutes = append(rawRoutes, projectRouteFlags...)
	projectRoutes := make([]syncer.ProjectRoute, 0, len(rawRoutes))
	for _, raw := range rawRoutes {
		route, err := syncer.ParseProjectRoute(raw)
		if err != nil {
			fmt.Fprintf(os.Stderr, "t3-ate-sync: %v\n", err)
			os.Exit(2)
		}
		projectRoutes = append(projectRoutes, route)
	}

	var rawGroupRoutes []string
	if envGroupRoutes := strings.TrimSpace(os.Getenv("T3_GROUP_ROUTES")); envGroupRoutes != "" {
		for _, entry := range strings.Split(envGroupRoutes, ",") {
			if t := strings.TrimSpace(entry); t != "" {
				rawGroupRoutes = append(rawGroupRoutes, t)
			}
		}
	}
	rawGroupRoutes = append(rawGroupRoutes, groupRouteFlags...)
	groupRoutes := make([]syncer.GroupRoute, 0, len(rawGroupRoutes))
	for _, raw := range rawGroupRoutes {
		route, err := syncer.ParseGroupRoute(raw)
		if err != nil {
			fmt.Fprintf(os.Stderr, "t3-ate-sync: %v\n", err)
			os.Exit(2)
		}
		groupRoutes = append(groupRoutes, route)
	}

	var defaultGroup *syncer.ThreadGroup
	if rawDefaultGroup := firstNonEmpty(defaultGroupFlag, os.Getenv("T3_DEFAULT_GROUP")); rawDefaultGroup != "" {
		parsed, err := syncer.ParseThreadGroup(rawDefaultGroup)
		if err != nil {
			fmt.Fprintf(os.Stderr, "t3-ate-sync: --default-group: %v\n", err)
			os.Exit(2)
		}
		defaultGroup = &parsed
	}

	state, err := statePath(instanceID, projectID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "t3-ate-sync: locate state directory: %v\n", err)
		os.Exit(1)
	}
	lock, err := lockState(state)
	if err != nil {
		fmt.Fprintf(os.Stderr, "t3-ate-sync: %v\n", err)
		os.Exit(1)
	}
	defer lock.Close()

	s, err := syncer.New(syncer.Config{
		Bridge:                 bridgeClient,
		Importer:               t3Client,
		ProjectID:              projectID,
		ProjectRoutes:          projectRoutes,
		DisableFeatureGrouping: !featureGrouping,
		GroupRoutes:            groupRoutes,
		DefaultGroup:           defaultGroup,
		InstanceID:             instanceID,
		Atespace:               strings.TrimSpace(atespaceFlag),
		IncludeOwnThreads:      includeOwnThreads,
		IncludeCrashed:         includeCrashed,
		IncludeSuspended:       includeSuspended,
		SyncTitles:             syncTitles,
		SyncSettled:            syncSettled,
		SmartTitles:            smartTitles,
		LiveHistorySync:        liveHistorySync,
		StatePath:              state,
		LogOut:                 os.Stderr,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "t3-ate-sync: initialize syncer: %v\n", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if refreshFirstFlag {
		if err := t3Client.RefreshProviders(ctx, instanceID); err != nil {
			fmt.Fprintf(os.Stderr, "t3-ate-sync: warning: refresh provider %s: %v\n", instanceID, err)
		}
	}

	if migrateFromFlag != "" {
		if !onceFlag {
			fmt.Fprintln(os.Stderr, "t3-ate-sync: --migrate-from requires --once")
			os.Exit(2)
		}
		oldThreads, err := t3Client.ListProjectThreads(ctx, migrateFromFlag)
		if err != nil {
			fmt.Fprintf(os.Stderr, "t3-ate-sync: migrate-from list %s: %v\n", migrateFromFlag, err)
			os.Exit(1)
		}
		deleted, skipped := 0, 0
		for _, th := range oldThreads {
			if th.ProviderInstanceID != instanceID || th.LatestRunID != nil {
				skipped++
				continue
			}
			if err := s.Forget(th); err != nil {
				fmt.Fprintf(os.Stderr, "t3-ate-sync: migrate-from save state: %v\n", err)
				os.Exit(1)
			}
			if err := t3Client.DeleteThread(ctx, th.ID); err != nil {
				fmt.Fprintf(os.Stderr, "t3-ate-sync: migrate-from delete %s: %v\n", th.ID, err)
				continue
			}
			deleted++
		}
		fmt.Fprintf(os.Stderr, "t3-ate-sync: migrated from %s: deleted=%d preserved=%d\n", migrateFromFlag, deleted, skipped)
	}

	if onceFlag {
		stats, err := s.SyncOnce(ctx)
		if err != nil {
			os.Exit(1) // The log has the error.
		}
		fmt.Fprintf(os.Stderr, "t3-ate-sync: considered=%d imported=%d existing=%d skipped=%d renamed=%d settled=%d enriched=%d refreshed=%d appended=%d errors=%d\n",
			stats.Considered, stats.Imported, stats.Existing, stats.Skipped, stats.Renamed, stats.SettledChanged, stats.Enriched, stats.Refreshed, stats.MessagesAppended, stats.Errors)
		if stats.Errors > 0 {
			os.Exit(1)
		}
		return
	}

	if err := s.Run(ctx, intervalFlag); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintf(os.Stderr, "t3-ate-sync: %v\n", err)
		os.Exit(1)
	}
}

// statePath returns the state file of one provider instance and project.
func statePath(instanceID, projectID string) (string, error) {
	base := os.Getenv("XDG_STATE_HOME")
	if !filepath.IsAbs(base) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "t3-ate-sync", url.PathEscape(instanceID), url.PathEscape(projectID)+".json"), nil
}

// lockState reserves the state file until the process ends. Two processes would
// overwrite each other's records.
func lockState(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lock.Close()
		return nil, fmt.Errorf("another t3-ate-sync uses %s: %w", path, err)
	}
	return lock, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
