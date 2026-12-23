package main

import (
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
	return newServer(f)
}

type command struct {
	Down          *bool  `json:"down"`
	ReservationID string `json:"reservation_id"`
	All           bool   `json:"all"`
	accountSpec
}

func (s *server) apply(path string, cmd command) (int, any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch path {
	case "/admin/outage":
		if cmd.Down == nil {
			return http.StatusBadRequest, "missing down"
		}
		s.down = *cmd.Down
	case "/admin/account":
		if err := s.addAccount(cmd.accountSpec); err != nil {
			return http.StatusBadRequest, err.Error()
		}
	case "/admin/expire", "/admin/fence":
		if path == "/admin/expire" && cmd.All && cmd.ReservationID == "" {
			for _, r := range s.active {
				s.expire(r)
			}
			break
		}
		if cmd.ReservationID == "" || cmd.All {
			return http.StatusBadRequest, "expected one reservation ID"
		}
		r := s.reservations[cmd.ReservationID]
		if r == nil {
			return http.StatusNotFound, "unknown reservation"
		}
		if path == "/admin/fence" {
			r.epoch++
			return http.StatusOK, map[string]uint64{"fencing_epoch": r.epoch}
		}
		s.expire(r)
	default:
		return http.StatusNotFound, "unknown command"
	}
	return http.StatusOK, struct{}{}
}

func (s *server) adminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /admin/reconcile", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(s.reconcile())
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
		code, result := s.apply(r.URL.Path, cmd)
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(result)
	})
	return mux
}

func main() {
	listen := flag.String("listen", "127.0.0.1:0", "TCP address for gRPC")
	adminListen := flag.String("admin-listen", "127.0.0.1:0", "TCP address for the test admin API")
	path := flag.String("fixture", "", "JSON file with initial accounts")
	flag.Parse()
	s, err := loadServer(*path)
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
