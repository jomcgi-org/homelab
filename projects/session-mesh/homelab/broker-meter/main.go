package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/v2grants"
	meshv1 "github.com/jomcgi/homelab/projects/session-mesh/proto/mesh/v1"
	"google.golang.org/grpc"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	listen := flag.String("listen", "127.0.0.1:0", "trusted meter gRPC listener")
	dsn := flag.String("postgres-dsn", os.Getenv("FACTORY_V2_DSN"), "factory_broker_accounting PostgreSQL DSN")
	keys := flag.String("jwks-url", os.Getenv("MESH_CHARGE_JWKS_URL"), "dedicated mesh charge JWKS endpoint")
	atespace := flag.String("default-atespace", os.Getenv("MESH_DEFAULT_ATESPACE"), "atespace for actors without a signed zone")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := serve(ctx, *listen, *dsn, *keys, *atespace); err != nil {
		slog.Error("broker meter stopped", "error", err)
		os.Exit(1)
	}
}

func serve(ctx context.Context, addr, dsn, keys, atespace string) error {
	if dsn == "" {
		return errors.New("missing --postgres-dsn or FACTORY_V2_DSN")
	}
	u, err := url.Parse(keys)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		return errors.New("invalid --jwks-url or MESH_CHARGE_JWKS_URL")
	}
	verifier, err := newChargeVerifier(nil, keys)
	if err != nil {
		return err
	}
	db, err := v2grants.Open(dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	store := &v2grants.Store{DB: db}
	meter := newBridge(store, verifier, atespace, nil)
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	rpc := grpc.NewServer()
	meshv1.RegisterMeterServiceServer(rpc, meter)
	done := make(chan error, 1)
	go func() { done <- rpc.Serve(listener) }()
	fmt.Printf("READY %s\n", listener.Addr())
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-ticker.C:
			meter.sweep(ctx, false)
		case <-ctx.Done():
			rpc.GracefulStop()
			drain, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			meter.sweep(drain, true)
			return store.Drain(drain)
		}
	}
}
