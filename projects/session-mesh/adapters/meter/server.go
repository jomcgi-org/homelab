package main

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/session-mesh/proto/mesh/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Each RPC and admin mutation is one in-memory transaction. The caller
// owns the returned protobufs and snapshots after the lock is released.
type server struct {
	meshv1.UnimplementedMeterServiceServer
	mu   sync.Mutex
	down bool
	now  func() time.Time
	ledger
}

func newServer(f fixture) (*server, error) {
	pct := uint64(10)
	if f.BucketPct != nil {
		pct = *f.BucketPct
	}
	if pct < 1 || pct > 25 {
		return nil, errors.New("bucket_pct must be between 1 and 25")
	}
	s := &server{now: time.Now, ledger: ledger{
		bucketPct:    pct,
		accounts:     make(map[accountKey]*account),
		claims:       make(map[string]*claim),
		requests:     make(map[string]*reservation),
		reservations: make(map[string]*reservation),
		active:       make(map[string]*reservation),
		events:       make(map[string]*meshv1.UsageEvent),
		cpu:          make(map[string]uint64),
	}}
	for _, spec := range f.Accounts {
		if err := s.addAccount(spec); err != nil {
			return nil, err
		}
	}
	return s, nil
}

var unavailable = status.Error(codes.Unavailable, "ledger offline")

func (s *server) Reserve(_ context.Context, req *meshv1.ReserveRequest) (*meshv1.ReserveResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.down {
		return nil, unavailable
	}
	now := s.now()
	s.sweep(now)
	return s.reserve(req, now)
}

func (s *server) Settle(_ context.Context, req *meshv1.SettleRequest) (*meshv1.SettleResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.down {
		return nil, unavailable
	}
	return s.settle(req, s.now())
}

func (s *server) EmitUsage(_ context.Context, req *meshv1.EmitUsageRequest) (*meshv1.EmitUsageResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.down {
		return nil, unavailable
	}
	if err := s.record(req.GetUsageEvents()); err != nil {
		return nil, err
	}
	return &meshv1.EmitUsageResponse{}, nil
}

type snapshot struct {
	Balances           map[string]json.Number `json:"balances"`
	TotalDebited       map[string]uint64      `json:"total_debited"`
	UsageEventCount    int                    `json:"usage_event_count"`
	UsageEventIDs      []string               `json:"usage_event_ids"`
	JTISpent           map[string]uint64      `json:"jti_spent"`
	InfraCPU           map[string]uint64      `json:"infra_cpu_by_activation"`
	ActiveReservations int                    `json:"active_reservations"`
}

func (s *server) reconcile() snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweep(s.now())
	out := snapshot{
		Balances:           make(map[string]json.Number),
		TotalDebited:       make(map[string]uint64),
		UsageEventCount:    len(s.events),
		UsageEventIDs:      make([]string, 0, len(s.events)),
		JTISpent:           make(map[string]uint64),
		InfraCPU:           maps.Clone(s.cpu),
		ActiveReservations: len(s.active),
	}
	for k, a := range s.accounts {
		key := k.path + "|" + k.unit
		// A postpaid balance can be negative. Keep full uint64 precision.
		if a.used > a.funded {
			out.Balances[key] = json.Number("-" + strconv.FormatUint(a.used-a.funded, 10))
		} else {
			out.Balances[key] = json.Number(strconv.FormatUint(a.funded-a.used, 10))
		}
		out.TotalDebited[key] = a.spent
	}
	for id, c := range s.claims {
		out.JTISpent[id] = c.spent
	}
	out.UsageEventIDs = slices.AppendSeq(out.UsageEventIDs, maps.Keys(s.events))
	slices.Sort(out.UsageEventIDs)
	return out
}
