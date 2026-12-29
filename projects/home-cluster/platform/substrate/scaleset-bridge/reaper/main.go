// Command reaper retries unfinished deletes for the Bazel CI scaleset.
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
	"sync/atomic"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/substrate/egress-scan/gate/ateapi"
)

// Reload both projected files on each pass so CA and token rotation do
// not require a pod restart.
func (r *reaper) runOnce(ctx context.Context, endpoint, serverName string) error {
	creds, err := credentials.NewClientTLSFromFile("/var/run/ate/ca.pem", serverName)
	if err != nil {
		return fmt.Errorf("read API trust bundle: %w", err)
	}
	token, err := os.ReadFile("/var/run/ate/token")
	if err != nil || len(token) == 0 {
		return errors.New("cannot read API token")
	}
	conn, err := grpc.NewClient(endpoint, grpc.WithTransportCredentials(creds))
	if err != nil {
		return fmt.Errorf("open API connection: %w", err)
	}
	defer conn.Close()
	ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+strings.TrimSpace(string(token)), "ate-preview-allowed", "true")
	return r.Reap(ctx, ateapi.NewControlClient(conn), time.Now())
}

func main() {
	endpoint := flag.String("endpoint", "", "Substrate API address")
	serverName := flag.String("server-name", "", "Substrate API TLS name")
	atespace := flag.String("atespace", "", "CI atespace")
	prefix := flag.String("prefix", "", "CI runner actor prefix")
	interval := flag.Duration("interval", 15*time.Second, "time between lists")
	flag.Parse()
	if *endpoint == "" || *serverName == "" || *atespace == "" || *prefix == "" || *interval <= 0 {
		flag.Usage()
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	reg := prometheus.NewRegistry()
	r := newReaper(*atespace, *prefix, reg)
	var ready atomic.Bool
	metrics := promhttp.HandlerFor(reg, promhttp.HandlerOpts{})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, req *http.Request) {
		// Let the scrape alert catch list failures instead of reporting a
		// stale zero while the API is unreachable.
		if !ready.Load() {
			http.Error(w, "runner list unavailable", http.StatusServiceUnavailable)
			return
		}
		metrics.ServeHTTP(w, req)
	})
	server := &http.Server{Addr: ":9090", Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			slog.Error("metrics listener failed", "error", err)
			stop()
		}
	}()
	defer server.Close()
	ticker := time.NewTicker(*interval)
	defer ticker.Stop()
	for {
		err := r.runOnce(ctx, *endpoint, *serverName)
		ready.Store(err == nil)
		if err != nil {
			slog.Warn("cannot reap runners", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
