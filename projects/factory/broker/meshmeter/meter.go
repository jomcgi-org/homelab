// invariant: FACT-12
// Package meshmeter reserves and settles the provider calls of v2 turns through
// the session mesh. In one transaction the mesh meter debits the tenant and
// atespace budgets and calls the same factory_v2 functions as v2grants.Store.
//
// The session mesh owns the reservation: its registration, its journal, each
// retry at the meter and the charge for a cost above the estimate. This client
// admits a call before it goes to the provider, and settles it once after.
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

	"go.opentelemetry.io/otel/trace"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/broker/config"
	"github.com/jomcgi/homelab/projects/factory/broker/relay"
)

const (
	unitKind = "provider_cash_exposure"
	// callLimit bounds ReserveCall, SettleCall and each background attempt.
	callLimit = 5 * time.Second
	// leaseTime must outlast the longest model call. When it ends, the meter
	// counts the estimate of an open call as spent.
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
	http      *http.Client
	url       string // of the meter endpoints
	tokenFile string
	tenant    string
	logger    *slog.Logger

	mu      sync.Mutex
	calls   map[string]*call // admitted calls that have not ended
	pending int              // ended calls that the mesh has not confirmed

	limit, firstRetry time.Duration // the constants when zero
}

// call is one admitted provider call.
type call struct {
	handle string // names the attempt and the mesh replica that has it
	usage  relay.TokenUsage
}

// New returns a client for the session mesh in cfg.
func New(cfg config.MeshMeter, grants Grants, logger *slog.Logger) *Meter {
	return &Meter{
		Grants: grants, http: httpClient(), url: strings.TrimRight(cfg.URL, "/"), tokenFile: cfg.TokenFile,
		tenant: cfg.Tenant, logger: logger, calls: map[string]*call{},
	}
}

// Close closes the idle connections to the session mesh.
func (m *Meter) Close() { m.http.CloseIdleConnections() }

func (m *Meter) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, cmp.Or(m.limit, callLimit))
}

// ReserveCall admits a call with its estimate. The mesh does not say which limit
// refused it, so each refusal counts as the budget. Without an answer it
// releases in the background what the mesh may hold.
func (m *Meter) ReserveCall(ctx context.Context, reservationID string, id actorjwt.Identity, provider, model string, estimatedMicros int64) (relay.V2Reservation, error) {
	if strings.TrimSpace(id.ActorUID) == "" {
		return relay.V2Reservation{ID: reservationID, Reason: "missing_actor_uid"}, nil
	}
	in := admitRequest{
		Subjects: []subject{
			{"tenant", m.tenant}, {"atespace", id.Atespace}, {"actor", id.ActorName}, {"actor_uid", id.ActorUID},
		},
		UnitKind: unitKind, EstimatedUnits: max(estimatedMicros, 1), RequestID: reservationID,
		ActorUID: id.ActorUID, ActivationID: id.ActorUID, SessionID: id.ActorName, TraceID: reservationID,
		CostBasis: costBasis{Model: model, CredentialSource: provider}, TTLSeconds: int(leaseTime.Seconds()),
	}
	if span := trace.SpanContextFromContext(ctx); span.HasTraceID() {
		in.TraceID = span.TraceID().String()
	}
	ctx, cancel := m.bound(ctx)
	defer cancel()
	var out admission
	err := m.post(ctx, "admit", in, &out)
	if err == nil && (!out.Allowed || out.Handle == "" || out.GrantedUnits < in.EstimatedUnits) {
		err = errors.New("session mesh admit: the answer has no admission")
	}
	switch {
	case err == nil:
		m.mu.Lock()
		m.calls[reservationID] = &call{handle: out.Handle}
		m.mu.Unlock()
		return relay.V2Reservation{ID: reservationID, Allowed: true}, nil
	case answered(err) == http.StatusPaymentRequired:
		return relay.V2Reservation{ID: reservationID, Reason: "budget_exceeded"}, nil
	case !final(err) && !errors.Is(err, errCredential):
		// The reservation ID is all that names the call without an answer.
		m.settleLater(reservationID, settleRequest{IdempotencyKey: reservationID})
	}
	return relay.V2Reservation{}, err
}

// RecordUsage keeps the token counts for the settlement.
func (m *Meter) RecordUsage(reservationID string, u relay.TokenUsage) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c := m.calls[reservationID]; c != nil {
		c.usage = u
	}
}

// SettleCall ends a call: with its cost, as uncertain, or with neither when it
// never left the broker. After an error it settles again in the background,
// except after an answer that no retry can change.
func (m *Meter) SettleCall(ctx context.Context, reservationID string, actualMicros *int64, uncertain bool) error {
	m.mu.Lock()
	c := m.calls[reservationID]
	delete(m.calls, reservationID)
	if c == nil {
		m.mu.Unlock()
		return errors.New("unknown mesh meter reservation")
	}
	// Drain counts the call until the mesh has confirmed it.
	m.pending++
	m.mu.Unlock()
	in := settleRequest{Handle: c.handle, Uncertain: uncertain}
	if actualMicros != nil && !uncertain {
		units := max(*actualMicros, 0)
		in.ActualUnits = &units
		in.Tokens = &tokens{
			Input: max(c.usage.Input, 0), Cached: max(c.usage.CachedInput, 0), Output: max(c.usage.Output, 0),
		}
	}
	ctx, cancel := m.bound(ctx)
	defer cancel()
	err := m.post(ctx, "settle", in, nil)
	if err != nil && !final(err) {
		m.settleLater(reservationID, in)
	}
	m.confirmed()
	return err
}

func (m *Meter) confirmed() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pending--
}

// Drain waits until every call has ended and the mesh has confirmed it. Call it
// when no new call can start.
func (m *Meter) Drain(ctx context.Context) error {
	for {
		m.mu.Lock()
		open := len(m.calls) + m.pending
		m.mu.Unlock()
		if open == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%d mesh meter reservations are not closed", open)
		case <-time.After(20 * time.Millisecond):
		}
	}
}
