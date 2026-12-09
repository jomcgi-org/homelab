package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/acp"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/syncer"
)

const defaultSocketPath = "/run/t3-ate-client/bridge.sock"

var version = "0.1.0"

func main() {
	var (
		socketFlag        string
		bridgeURLFlag     string
		tokenFileFlag     string
		tokenCmdFlag      string
		projectIDFlag     string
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
		intervalFlag      time.Duration
		onceFlag          bool
		refreshFirstFlag  bool
		showVersion       bool
	)

	fs := flag.NewFlagSet("t3-ate-sync", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&socketFlag, "socket", "", fmt.Sprintf("Unix domain socket path for t3-ate-bridge (env: T3_ATE_SOCKET, default: %s)", defaultSocketPath))
	fs.StringVar(&bridgeURLFlag, "bridge-url", "", "HTTP(S) URL for t3-ate-bridge (env: T3_ATE_BRIDGE_URL)")
	fs.StringVar(&tokenFileFlag, "token-file", "", "Path to bearer token file for HTTP(S) bridge auth (env: T3_ATE_TOKEN_FILE)")
	fs.StringVar(&tokenCmdFlag, "token-cmd", "", "Shell command printing a bearer token for HTTP(S) bridge auth (env: T3_ATE_TOKEN_CMD)")
	fs.StringVar(&projectIDFlag, "project-id", "", "Target T3 Code projectId to import factory threads into (env: T3_PROJECT_ID)")
	fs.StringVar(&instanceIDFlag, "instance-id", "acpRegistry_ate", "T3 Code ACP provider instanceId (env: T3_INSTANCE_ID)")
	fs.StringVar(&atespaceFlag, "atespace", "", "Optional atespace filter for synced actors")
	fs.StringVar(&t3OriginFlag, "t3-origin", "", "T3 Code server HTTP origin (auto-discovered from ~/.t3/userdata/server-runtime.json if empty)")
	fs.StringVar(&t3BinFlag, "t3-bin", "", "Path to local t3 CLI binary used for minting bearer tokens")
	fs.StringVar(&t3TokenFileFlag, "t3-token-file", "", "Optional bearer token file for T3 Code RPC auth")
	fs.StringVar(&t3TokenCmdFlag, "t3-token-cmd", "", "Optional shell command printing a T3 Code bearer token")
	fs.BoolVar(&includeOwnThreads, "include-own-threads", true, "Also import bridge-owned kagent threads into the target project")
	fs.BoolVar(&includeCrashed, "include-crashed", true, "Import crashed factory actors into the target project")
	fs.IntVar(&includeSuspended, "include-suspended", 5, "Maximum number of most-recent suspended factory actors to import (0 disables)")
	fs.BoolVar(&syncTitles, "sync-titles", true, "Update managed actor thread titles when actor state changes (preserves manual renames)")
	fs.BoolVar(&syncSettled, "sync-settled", true, "Reflect actor state in T3 active/settled status (RUNNING/CRASHED=active, SUSPENDED/DELETED=settled)")
	fs.DurationVar(&intervalFlag, "interval", 15*time.Second, "Polling interval in daemon mode")
	fs.BoolVar(&onceFlag, "once", false, "Run a single sync pass and exit")
	fs.BoolVar(&refreshFirstFlag, "refresh-provider", false, "Call server.refreshProviders for the ATE instance before syncing")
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

	s, err := syncer.New(syncer.Config{
		Bridge:            bridgeClient,
		Importer:          t3Client,
		ProjectID:         projectID,
		InstanceID:        instanceID,
		Atespace:          strings.TrimSpace(atespaceFlag),
		IncludeOwnThreads: includeOwnThreads,
		IncludeCrashed:    includeCrashed,
		IncludeSuspended:  includeSuspended,
		SyncTitles:        syncTitles,
		SyncSettled:       syncSettled,
		LogOut:            os.Stderr,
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

	if onceFlag {
		stats, err := s.SyncOnce(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "t3-ate-sync: %v\n", err)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "t3-ate-sync: considered=%d imported=%d existing=%d skipped=%d renamed=%d settled=%d errors=%d\n",
			stats.Considered, stats.Imported, stats.Existing, stats.Skipped, stats.Renamed, stats.SettledChanged, stats.Errors)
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

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
