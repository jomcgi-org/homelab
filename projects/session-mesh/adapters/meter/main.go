package main

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type fixture struct {
	BucketPct *uint64       `json:"bucket_pct"`
	Accounts  []accountSpec `json:"accounts"`
}

type accountSpec struct {
	Subjects       []*meshv1.Subject `json:"subjects"`
	UnitKind       string            `json:"unit_kind"`
	Balance        uint64            `json:"balance"`
	OutstandingCap uint64            `json:"outstanding_cap"`
	Strategy       string            `json:"strategy"`
}

func loadServer(path string) (*server, error) {
	return loadServerWithDSN(path, "")
}

func loadServerWithDSN(path, dsn string) (*server, error) {
	var f fixture
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &f); err != nil {
			return nil, err
		}
	}
	if dsn != "" {
		return newPostgresServer(dsn, f)
	}
	return newServer(f)
}

type command struct {
	Down          *bool  `json:"down"`
	ReservationID string `json:"reservation_id"`
	All           bool   `json:"all"`
	accountSpec
}

func (s *server) apply(ctx context.Context, path string, cmd command) (int, any) {
	var err error
	switch path {
	case "/admin/outage":
		if cmd.Down == nil {
			return http.StatusBadRequest, "missing down"
		}
		s.mu.Lock()
		s.down = *cmd.Down
		s.mu.Unlock()
	case "/admin/account":
		defer s.lock()()
		err = s.store.fund(ctx, cmd.accountSpec)
	case "/admin/expire", "/admin/fence":
		all := path == "/admin/expire" && cmd.All && cmd.ReservationID == ""
		if !all && (cmd.All || cmd.ReservationID == "") {
			return http.StatusBadRequest, "expected one reservation ID"
		}
		defer s.lock()()
		if path == "/admin/fence" {
			var epoch uint64
			epoch, err = s.store.fence(ctx, cmd.ReservationID)
			if err == nil {
				return http.StatusOK, map[string]uint64{"fencing_epoch": epoch}
			}
		} else {
			err = s.store.expireReservations(ctx, cmd.ReservationID)
		}
	default:
		return http.StatusNotFound, "unknown command"
	}
	if err != nil {
		switch status.Code(err) {
		case codes.NotFound:
			return http.StatusNotFound, "unknown reservation"
		case codes.Unavailable, codes.Internal:
			return http.StatusServiceUnavailable, "ledger unavailable"
		default:
			return http.StatusBadRequest, err.Error()
		}
	}
	return http.StatusOK, struct{}{}
}

func (s *server) adminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /admin/reconcile", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		out, err := s.snapshot(r.Context())
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			json.NewEncoder(w).Encode("ledger unavailable")
			return
		}
		json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("POST /admin/{action}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var cmd command
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil || json.Unmarshal(data, &cmd) != nil {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode("invalid command")
			return
		}
		code, result := s.apply(r.Context(), r.URL.Path, cmd)
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(result)
	})
	return mux
}

// Check the actual bound IP, including wildcard and dual-stack listeners.
// Deploy bearer-authenticated traffic over a protected transport.
func callerAuth(addr net.Addr, token string, live, dev bool) (grpc.UnaryServerInterceptor, error) {
	if token == "" {
		tcp, ok := addr.(*net.TCPAddr)
		if live || (!dev && (!ok || !tcp.IP.IsLoopback())) {
			return nil, fmt.Errorf("live backend or non-loopback listener requires --auth-token or MESH_ADAPTER_AUTH_TOKEN")
		}
		return nil, nil
	}
	if strings.ContainsAny(token, " \t\r\n") {
		return nil, fmt.Errorf("invalid adapter bearer token")
	}
	want := []byte("Bearer " + token)
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		values := metadata.ValueFromIncomingContext(ctx, "authorization")
		if len(values) != 1 || subtle.ConstantTimeCompare([]byte(values[0]), want) != 1 {
			return nil, status.Error(codes.Unauthenticated, "invalid adapter credential")
		}
		return next(ctx, req)
	}, nil
}

func listenAdmin(addr, fixturePath string, testMode, live bool) (net.Listener, error) {
	if live || (fixturePath == "" && !testMode) {
		return nil, nil
	}
	return net.Listen("tcp", addr)
}

func newRPCServer(auth grpc.UnaryServerInterceptor, certFile, keyFile, caFile string) (*grpc.Server, error) {
	interceptor := grpc.UnaryInterceptor(auth)
	if certFile == "" && keyFile == "" && caFile == "" {
		return grpc.NewServer(interceptor), nil
	}
	if certFile == "" || keyFile == "" {
		return nil, fmt.Errorf("TLS requires both -tls-cert and -tls-key")
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	config := &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, err
		}
		config.ClientCAs = x509.NewCertPool()
		if !config.ClientCAs.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("no client CA certificates in -tls-ca")
		}
		config.ClientAuth = tls.RequireAndVerifyClientCert
	}
	creds := credentials.NewTLS(config)
	return grpc.NewServer(interceptor, grpc.Creds(creds)), nil
}

func main() {
	cert := flag.String("tls-cert", "", "gRPC server certificate chain (PEM)")
	key := flag.String("tls-key", "", "gRPC server private key (PEM)")
	ca := flag.String("tls-ca", "", "require client certificates signed by this CA bundle (PEM)")
	authToken := flag.String("auth-token", "", "caller bearer token (defaults to MESH_ADAPTER_AUTH_TOKEN)")
	dev := flag.Bool("allow-insecure-local", false, "allow unauthenticated in-memory development listeners")
	listen := flag.String("listen", "127.0.0.1:0", "TCP address for gRPC")
	adminListen := flag.String("admin-listen", "127.0.0.1:0", "TCP address for the test admin API")
	path := flag.String("fixture", "", "JSON test fixture (seed only with PostgreSQL)")
	seed := flag.String("seed-fixture", "", "seed accounts from JSON without enabling test mode")
	dsn := flag.String("postgres-dsn", "", "PostgreSQL DSN (empty uses the in-memory ledger)")
	testAdmin := flag.Bool("test-admin", false, "enable the test admin API for in-memory fixtures only")
	flag.Parse()
	if *authToken == "" {
		*authToken = os.Getenv("MESH_ADAPTER_AUTH_TOKEN")
	}
	if *seed != "" && *path != "" {
		log.Fatal("choose --seed-fixture or --fixture")
	}
	if *seed == "" {
		*seed = *path
	}
	liveBackend := *dsn != ""
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	auth, err := callerAuth(listener.Addr(), *authToken, liveBackend, *dev || *path != "")
	if err != nil {
		log.Fatal(err)
	}
	rpc, err := newRPCServer(auth, *cert, *key, *ca)
	if err != nil {
		log.Fatal(err)
	}
	s, err := loadServerWithDSN(*seed, *dsn)
	if err != nil {
		log.Fatal(err)
	}
	meshv1.RegisterMeterServiceServer(rpc, s)
	admin, err := listenAdmin(*adminListen, *path, *testAdmin, liveBackend)
	if err != nil {
		log.Fatal(err)
	}
	if admin != nil {
		httpServer := &http.Server{Handler: s.adminHandler(), ReadHeaderTimeout: 5 * time.Second}
		go func() { log.Fatal(httpServer.Serve(admin)) }()
	}
	fmt.Printf("READY %s\n", listener.Addr())
	if admin != nil {
		fmt.Printf("ADMIN %s\n", admin.Addr())
	}
	if p, ok := s.store.(*postgresStore); ok {
		err = servePostgres(rpc, listener, p)
	} else {
		err = rpc.Serve(listener)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func servePostgres(rpc *grpc.Server, listener net.Listener, p *postgresStore) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	var workers sync.WaitGroup
	workers.Go(func() { p.runSweeper(ctx, time.Second) })
	workers.Go(func() {
		<-ctx.Done()
		rpc.GracefulStop()
	})
	err := rpc.Serve(listener)
	stop()
	workers.Wait()
	if closeErr := p.db.Close(); err == nil {
		return closeErr
	}
	return err
}
