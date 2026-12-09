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

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/acp"
)

const defaultSocketPath = "/run/t3-ate-client/bridge.sock"

// version may be overridden at link time via -ldflags / Bazel x_defs.
var version = "0.1.0"

func main() {
	var (
		socketFlag    string
		bridgeURLFlag string
		agentFlag     string
		tokenFileFlag string
		showVersion   bool
	)

	fs := flag.NewFlagSet("t3-ate-acp", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&socketFlag, "socket", "", fmt.Sprintf("Unix domain socket path for t3-ate-bridge (env: T3_ATE_SOCKET, default: %s)", defaultSocketPath))
	fs.StringVar(&bridgeURLFlag, "bridge-url", "", "HTTP(S) URL for t3-ate-bridge (env: T3_ATE_BRIDGE_URL)")
	fs.StringVar(&agentFlag, "agent", "", "Default kagent Agent ID override (env: T3_ATE_AGENT)")
	fs.StringVar(&tokenFileFlag, "token-file", "", "Path to bearer token file for HTTP(S) bridge auth (env: T3_ATE_TOKEN_FILE)")
	fs.BoolVar(&showVersion, "version", false, "Print version and exit")

	if err := fs.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		os.Exit(2)
	}

	if showVersion {
		fmt.Fprintf(os.Stdout, "t3-ate-acp %s\n", version)
		return
	}

	socketPath := strings.TrimSpace(socketFlag)
	if socketPath == "" {
		socketPath = strings.TrimSpace(os.Getenv("T3_ATE_SOCKET"))
	}
	bridgeURL := strings.TrimSpace(bridgeURLFlag)
	if bridgeURL == "" {
		bridgeURL = strings.TrimSpace(os.Getenv("T3_ATE_BRIDGE_URL"))
	}
	if socketPath == "" && bridgeURL == "" {
		socketPath = defaultSocketPath
	}

	defaultAgent := strings.TrimSpace(agentFlag)
	if defaultAgent == "" {
		defaultAgent = strings.TrimSpace(os.Getenv("T3_ATE_AGENT"))
	}

	tokenFile := strings.TrimSpace(tokenFileFlag)
	if tokenFile == "" {
		tokenFile = strings.TrimSpace(os.Getenv("T3_ATE_TOKEN_FILE"))
	}

	client, err := acp.NewHTTPClient(acp.ClientConfig{
		SocketPath: socketPath,
		BridgeURL:  bridgeURL,
		TokenFile:  tokenFile,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "t3-ate-acp: configure bridge client: %v\n", err)
		os.Exit(1)
	}

	srv, err := acp.NewServer(acp.ServerConfig{
		Bridge:       client,
		In:           os.Stdin,
		Out:          os.Stdout,
		Err:          os.Stderr,
		Version:      version,
		DefaultAgent: defaultAgent,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "t3-ate-acp: initialize server: %v\n", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := srv.Serve(ctx); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintf(os.Stderr, "t3-ate-acp: %v\n", err)
		os.Exit(1)
	}
}
