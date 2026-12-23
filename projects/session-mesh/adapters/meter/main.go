package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/jomcgi/homelab/projects/session-mesh/proto/mesh/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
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

func main() {
	listen := flag.String("listen", "127.0.0.1:0", "TCP address for gRPC")
	adminListen := flag.String("admin-listen", "127.0.0.1:0", "TCP address for the test admin API")
	path := flag.String("fixture", "", "JSON file with initial accounts")
	dsn := flag.String("postgres-dsn", "", "PostgreSQL DSN (empty uses the in-memory ledger)")
	flag.Parse()
	s, err := loadServerWithDSN(*path, *dsn)
	if err != nil {
		log.Fatal(err)
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	admin, err := net.Listen("tcp", *adminListen)
	if err != nil {
		log.Fatal(err)
	}
	rpc := grpc.NewServer()
	meshv1.RegisterMeterServiceServer(rpc, s)
	httpServer := &http.Server{Handler: s.adminHandler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		log.Fatal(httpServer.Serve(admin))
	}()
	fmt.Printf("READY %s\nADMIN %s\n", listener.Addr(), admin.Addr())
	log.Fatal(rpc.Serve(listener))
}
