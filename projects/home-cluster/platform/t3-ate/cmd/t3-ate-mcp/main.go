package main

import (
	"context"
	"flag"
	"log"
	"os"
	"strings"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/acp"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/mcp"
)

func main() {
	var cfg acp.ClientConfig
	flag.StringVar(&cfg.SocketPath, "socket", strings.TrimSpace(os.Getenv("T3_ATE_SOCKET")), "bridge Unix socket (default /run/t3-ate-client/bridge.sock)")
	flag.StringVar(&cfg.BridgeURL, "bridge-url", strings.TrimSpace(os.Getenv("T3_ATE_BRIDGE_URL")), "HTTP(S) bridge URL when no socket is set")
	flag.StringVar(&cfg.TokenFile, "token-file", os.Getenv("T3_ATE_TOKEN_FILE"), "bridge bearer token file")
	flag.Parse()
	if cfg.SocketPath == "" && cfg.BridgeURL == "" {
		cfg.SocketPath = "/run/t3-ate-client/bridge.sock"
	}
	client, err := acp.NewHTTPClient(cfg)
	if err != nil {
		log.Fatal(err)
	}
	if err := mcp.Serve(context.Background(), client, os.Stdin, os.Stdout); err != nil {
		log.Fatal(err)
	}
}
