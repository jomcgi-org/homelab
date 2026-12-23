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

	"github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The server serializes access to the memory ledger. PostgreSQL owns its
// locks so separate requests and separate adapter processes can run together.
type meterStore interface {
	reserveAt(context.Context, *meshv1.ReserveRequest, time.Time) (*meshv1.ReserveResponse, error)
	settleAt(context.Context, *meshv1.SettleRequest, func() time.Time) (*meshv1.SettleResponse, error)
	emitUsage(context.Context, []*meshv1.UsageEvent) error
	fund(context.Context, accountSpec) error
	expireReservations(context.Context, string) error // Empty ID selects all active reservations.
	fence(context.Context, string) (uint64, error)
	snapshotAt(context.Context, time.Time) (snapshot, error)
}

type server struct {
	meshv1.UnimplementedMeterServiceServer
	mu      sync.RWMutex
	down    bool
	now     func() time.Time
	store   meterStore
	*ledger // Only present for the in-memory adapter.
}

func (s *server) lock() func() {
	if s.ledger != nil {
		s.mu.Lock()
		return s.mu.Unlock
	}
	s.mu.RLock()
	return s.mu.RUnlock
}

func newLedger(pct uint64) *ledger {
	return &ledger{
		bucketPct:    pct,
		accounts:     make(map[accountKey]*account),
		claims:       make(map[string]*claim),
		requests:     make(map[string]*reservation),
		reservations: make(map[string]*reservation),
		active:       make(map[string]*reservation),
		events:       make(map[string]*meshv1.UsageEvent),
		cpu:          make(map[string]uint64),
	}
}

func newServer(f fixture) (*server, error) {
	pct := uint64(10)
	if f.BucketPct != nil {
		pct = *f.BucketPct
	}
	if pct < 1 || pct > 25 {
		return nil, errors.New("bucket_pct must be between 1 and 25")
	}
	l := newLedger(pct)
	s := &server{now: time.Now, ledger: l, store: l}
	for _, spec := range f.Accounts {
		if err := s.addAccount(spec); err != nil {
			return nil, err
		}
	}
	return s, nil
}

var unavailable = status.Error(codes.Unavailable, "ledger offline")

func (s *server) Reserve(ctx context.Context, req *meshv1.ReserveRequest) (*meshv1.ReserveResponse, error) {
	defer s.lock()()
	if s.down {
		return nil, unavailable
	}
	return s.store.reserveAt(ctx, req, s.now())
}

func (s *server) Settle(ctx context.Context, req *meshv1.SettleRequest) (*meshv1.SettleResponse, error) {
	defer s.lock()()
	if s.down {
		return nil, unavailable
	}
	return s.store.settleAt(ctx, req, s.now)
}

func (s *server) EmitUsage(ctx context.Context, req *meshv1.EmitUsageRequest) (*meshv1.EmitUsageResponse, error) {
	defer s.lock()()
	if s.down {
		return nil, unavailable
	}
	if err := s.store.emitUsage(ctx, req.GetUsageEvents()); err != nil {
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

func (s *server) snapshot(ctx context.Context) (snapshot, error) {
	defer s.lock()()
	return s.store.snapshotAt(ctx, s.now())
}

func (l *ledger) reserveAt(_ context.Context, req *meshv1.ReserveRequest, now time.Time) (*meshv1.ReserveResponse, error) {
	l.sweep(now)
	return l.reserve(req, now)
}

func (l *ledger) settleAt(_ context.Context, req *meshv1.SettleRequest, clock func() time.Time) (*meshv1.SettleResponse, error) {
	return l.settle(req, clock())
}

func (l *ledger) emitUsage(_ context.Context, events []*meshv1.UsageEvent) error {
	return l.record(events)
}

func (l *ledger) fund(_ context.Context, spec accountSpec) error {
	return l.addAccount(spec)
}

var unknownReservation = status.Error(codes.NotFound, "unknown reservation")

func (l *ledger) expireReservations(_ context.Context, id string) error {
	if id == "" {
		for _, r := range l.active {
			l.expire(r)
		}
	} else if r := l.reservations[id]; r != nil {
		l.expire(r)
	} else {
		return unknownReservation
	}
	return nil
}

func (l *ledger) fence(_ context.Context, id string) (uint64, error) {
	r := l.reservations[id]
	if r == nil {
		return 0, unknownReservation
	}
	r.epoch++
	return r.epoch, nil
}

func (l *ledger) snapshotAt(_ context.Context, now time.Time) (snapshot, error) {
	l.sweep(now)
	out := snapshot{
		Balances:           make(map[string]json.Number),
		TotalDebited:       make(map[string]uint64),
		UsageEventCount:    len(l.events),
		UsageEventIDs:      make([]string, 0, len(l.events)),
		JTISpent:           make(map[string]uint64),
		InfraCPU:           maps.Clone(l.cpu),
		ActiveReservations: len(l.active),
	}
	for k, a := range l.accounts {
		key := k.path + "|" + k.unit
		// A postpaid balance can be negative. Keep full uint64 precision.
		if a.used > a.funded {
			out.Balances[key] = json.Number("-" + strconv.FormatUint(a.used-a.funded, 10))
		} else {
			out.Balances[key] = json.Number(strconv.FormatUint(a.funded-a.used, 10))
		}
		out.TotalDebited[key] = a.spent
	}
	for id, c := range l.claims {
		for unit, limit := range c.limits {
			key := id
			if len(c.limits) > 1 {
				key += "|" + unit
			}
			out.JTISpent[key] = limit.spent
		}
	}
	out.UsageEventIDs = slices.AppendSeq(out.UsageEventIDs, maps.Keys(l.events))
	slices.Sort(out.UsageEventIDs)
	return out, nil
}
