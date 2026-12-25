// invariant: FACT-12
// Package meshmeter reserves and settles the provider calls of v2 turns through
// the session mesh meter. In one transaction the meter debits the tenant and
// atespace budgets and calls the same factory_v2 functions as v2grants.Store.
//
// A call takes three steps before it reaches the provider: the session mesh
// mints a charge token, the meter reserves the estimate and the broker registers
// its one attempt. After the call the broker settles with the cost.
package meshmeter

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	meshv1 "github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/broker/config"
	"github.com/jomcgi/homelab/projects/factory/broker/relay"
)

const (
	unitKind = "provider_cash_exposure"
	// callLimit bounds ReserveCall, SettleCall and each background attempt.
	callLimit = 5 * time.Second
	// leaseTime is the life of a charge token and of its reservation. The meter
	// ends a lease with its token, so it must outlast the longest model call. A
	// broker that stops without a settle leaves its reservation open until then.
	leaseTime = time.Hour
)

// Grants reads the turn grants and prices the calls.
type Grants interface {
	LookupGrant(ctx context.Context, id actorjwt.Identity) (relay.V2Grant, bool, error)
	EstimateMicros(provider, model string, requestBytes int64) int64
	ActualMicros(provider, model string, u relay.TokenUsage) int64
}

// Meter implements relay.V2GrantEnforcer and relay.V2UsageRecorder.
type Meter struct {
	Grants
	rpc            meshv1.MeterServiceClient
	conn           *grpc.ClientConn
	mint           *http.Client
	mintURL        string
	mintTokenFile  string
	tenant, holder string
	logger         *slog.Logger

	mu       sync.Mutex
	calls    map[string]*call // calls that hold a reservation
	ended    []*call          // calls whose reservation is not closed yet, next try first
	retrying bool

	limit, firstRetry time.Duration // the constants when zero
}

// call is one reservation and how far it has come. A step that got no answer is
// repeated with the same content, which the meter answers as it did before.
type call struct {
	id, provider, model string
	actor               actorjwt.Identity
	traceID             string
	units               uint64

	token      string // charge token
	grant      *meshv1.ReserveResponse
	attempted  bool // the registration may have reached the meter
	registered bool

	// How the call ended. Without a dispatch all of these are zero.
	spent     uint64
	uncertain bool
	usage     relay.TokenUsage
	// rest marks a charge for the part of a cost above its estimate.
	rest  bool
	since time.Time
}

// New connects to the meter in cfg. The connection opens with the first call.
func New(cfg config.MeshMeter, grants Grants, logger *slog.Logger) (*Meter, error) {
	conn, err := dial(cfg)
	if err != nil {
		return nil, err
	}
	return &Meter{
		Grants: grants, rpc: meshv1.NewMeterServiceClient(conn), conn: conn,
		mint: mintClient(), mintURL: cfg.ChargeTokenURL, mintTokenFile: cfg.MintTokenFile,
		tenant: cfg.Tenant, holder: cfg.Holder, logger: logger, calls: map[string]*call{},
	}, nil
}

// Close closes the connection to the meter.
func (m *Meter) Close() error { return m.conn.Close() }

func (m *Meter) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, cmp.Or(m.limit, callLimit))
}

// ReserveCall reserves the estimate and registers the attempt. The meter does
// not say which limit refused a call, so each refusal counts as the budget.
// After an error it releases in the background what the meter may hold.
func (m *Meter) ReserveCall(ctx context.Context, reservationID string, id actorjwt.Identity, provider, model string, estimatedMicros int64) (relay.V2Reservation, error) {
	if strings.TrimSpace(id.ActorUID) == "" {
		return relay.V2Reservation{ID: reservationID, Reason: "missing_actor_uid"}, nil
	}
	c := &call{
		id: reservationID, provider: provider, model: model, actor: id,
		traceID: reservationID, units: uint64(max(estimatedMicros, 1)),
	}
	if span := trace.SpanContextFromContext(ctx); span.HasTraceID() {
		c.traceID = span.TraceID().String()
	}
	ctx, cancel := m.bound(ctx)
	defer cancel()
	if err := m.mintToken(ctx, c); err != nil {
		return relay.V2Reservation{}, err
	}
	m.mu.Lock()
	m.calls[c.id] = c
	m.mu.Unlock()
	err := m.reserve(ctx, c)
	if err == nil {
		err = m.register(ctx, c)
	}
	if err == nil {
		return relay.V2Reservation{ID: reservationID, Allowed: true}, nil
	}
	if c.grant == nil && answered(err) {
		m.forget(c)
		if refused(err) {
			return relay.V2Reservation{ID: reservationID, Reason: "budget_exceeded"}, nil
		}
		return relay.V2Reservation{}, err
	}
	m.closeLater(c)
	return relay.V2Reservation{}, err
}

// RecordUsage keeps the token counts for the usage event of the settlement.
func (m *Meter) RecordUsage(reservationID string, u relay.TokenUsage) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c := m.calls[reservationID]; c != nil {
		c.usage = u
	}
}

// SettleCall closes the reservation: with its cost, as uncertain, or with
// nothing spent when the call never left the broker. The meter accepts no cost
// above the reservation, so SettleCall charges the rest as a second reservation.
// After an error it settles again in the background.
func (m *Meter) SettleCall(ctx context.Context, reservationID string, actualMicros *int64, uncertain bool) error {
	m.mu.Lock()
	c := m.calls[reservationID]
	if c == nil {
		m.mu.Unlock()
		return errors.New("unknown mesh meter reservation")
	}
	var rest *call
	c.uncertain = uncertain
	if actualMicros != nil && !uncertain {
		cost := uint64(max(*actualMicros, 0))
		c.spent = min(cost, c.grant.GrantedUnits)
		if cost > c.spent {
			rest = &call{
				id: c.id + "-rest", provider: c.provider, model: c.model, actor: c.actor,
				traceID: c.traceID, units: cost - c.spent, spent: cost - c.spent, rest: true,
			}
			m.calls[rest.id] = rest
		}
	}
	m.mu.Unlock()
	ctx, cancel := m.bound(ctx)
	defer cancel()
	err := m.finish(ctx, c)
	if rest != nil {
		err = errors.Join(err, m.finish(ctx, rest))
	}
	return err
}

func (m *Meter) finish(ctx context.Context, c *call) error {
	err := m.close(ctx, c)
	if err == nil || final(err) {
		m.forget(c)
	} else {
		m.closeLater(c)
	}
	return err
}

func (m *Meter) forget(c *call) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.calls, c.id)
}

// close takes the steps that are left until the meter has closed c.
func (m *Meter) close(ctx context.Context, c *call) error {
	if c.token == "" {
		if err := m.mintToken(ctx, c); err != nil {
			return err
		}
	}
	if c.grant == nil {
		// Without this answer the broker cannot name the reservation. A refusal
		// here means that the first request holds nothing.
		if err := m.reserve(ctx, c); err != nil {
			if answered(err) && !c.rest {
				return nil
			}
			return err
		}
	}
	settle := m.settlement(c)
	settle.Final = true
	if !c.attempted && c.spent == 0 && !c.uncertain {
		_, err := m.rpc.Settle(ctx, settle)
		return err
	}
	if !c.registered {
		if err := m.register(ctx, c); err != nil {
			return err
		}
	}
	settle.SettleSeq = 2
	settle.AuthorizedThroughUnits = c.grant.GrantedUnits
	if c.uncertain {
		settle.UnresolvedAttemptIds = []string{c.id}
	} else {
		// The meter releases a registered attempt only with its usage.
		settle.SpentUnits = c.spent
		settle.UsageEvents = []*meshv1.UsageEvent{{
			UsageEventId: c.id, AttemptId: c.id, Subjects: m.subjects(c),
			SessionId: c.actor.ActorName, ActorUid: c.actor.ActorUID, ActivationId: c.actor.ActorUID, TraceId: c.traceID,
			Kind: &meshv1.UsageEvent_Tokens{Tokens: &meshv1.TokenUsage{
				Model:       c.model,
				InputTokens: count(c.usage.Input), CachedTokens: count(c.usage.CachedInput), OutputTokens: count(c.usage.Output),
			}},
		}}
	}
	_, err := m.rpc.Settle(ctx, settle)
	return err
}

func (m *Meter) reserve(ctx context.Context, c *call) error {
	grant, err := m.rpc.Reserve(metadata.AppendToOutgoingContext(ctx, "x-mesh-charge-token", c.token), &meshv1.ReserveRequest{
		RequestId: c.id, HolderId: m.holder, Subjects: m.subjects(c),
		UnitKind: unitKind, RequestedUnits: c.units, MinUnits: c.units, TtlSeconds: uint32(leaseTime.Seconds()),
		CostBasis: &meshv1.CostBasis{Model: c.model, CredentialSource: c.provider},
	})
	if err != nil {
		return err
	}
	c.grant = grant
	if grant.GrantedUnits < c.units {
		return fmt.Errorf("the meter granted %d of %d units", grant.GrantedUnits, c.units)
	}
	return nil
}

// register names the one attempt of the reservation. From then on an expired
// lease counts the estimate as spent instead of giving it back.
func (m *Meter) register(ctx context.Context, c *call) error {
	c.attempted = true
	settle := m.settlement(c)
	settle.AuthorizedThroughUnits = c.grant.GrantedUnits
	settle.UnresolvedAttemptIds = []string{c.id}
	if _, err := m.rpc.Settle(ctx, settle); err != nil {
		return err
	}
	c.registered = true
	return nil
}

func (m *Meter) settlement(c *call) *meshv1.SettleRequest {
	return &meshv1.SettleRequest{ReservationId: c.grant.ReservationId, FencingEpoch: c.grant.FencingEpoch, SettleSeq: 1}
}

func (m *Meter) subjects(c *call) []*meshv1.Subject {
	return []*meshv1.Subject{
		{Kind: "tenant", Id: m.tenant},
		{Kind: "atespace", Id: c.actor.Atespace},
		{Kind: "actor", Id: c.actor.ActorName},
		{Kind: "actor_uid", Id: c.actor.ActorUID},
	}
}

func count(n int64) uint64 { return uint64(max(n, 0)) }

// refused reports that a budget, the grant or its concurrency has no room.
func refused(err error) bool { return status.Code(err) == codes.ResourceExhausted }

// answered reports that the meter did refuse a request. After any other error
// the request may still have taken effect.
func answered(err error) bool {
	switch status.Code(err) {
	case codes.Unauthenticated, codes.PermissionDenied, codes.Unimplemented:
		return true
	}
	return refused(err) || final(err)
}

// final reports an answer that no retry can change. The meter answers
// FailedPrecondition once the lease has ended. It has then closed the
// reservation itself, and has still counted the usage of a late settlement.
func final(err error) bool {
	switch status.Code(err) {
	case codes.FailedPrecondition, codes.NotFound, codes.InvalidArgument, codes.AlreadyExists:
		return true
	}
	return false
}
