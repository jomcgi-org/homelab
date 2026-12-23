// invariant: FACT-12
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"math"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/broker/relay"
	meshv1 "github.com/jomcgi/homelab/projects/session-mesh/proto/mesh/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var (
	invalidReserve = status.Error(codes.InvalidArgument, "invalid reservation")
	conflict       = status.Error(codes.AlreadyExists, "conflicting request or token claim")
	exhausted      = status.Error(codes.ResourceExhausted, "grant unavailable")
	unavailable    = status.Error(codes.Unavailable, "grant store unavailable")
	fenced         = status.Error(codes.FailedPrecondition, "invalid fencing epoch")
	badCounters    = status.Error(codes.FailedPrecondition, "invalid settlement counters")
	badUsage       = status.Error(codes.InvalidArgument, "invalid usage event")
	modelName      = regexp.MustCompile("^[a-zA-Z0-9_./:-]{1,256}$")
)

// FACT-12 holds the full grant before we acknowledge any watermark. The
// enforcer has no mesh tables. Route a token's lifetime to one bridge process.
type bridge struct {
	meshv1.UnimplementedMeterServiceServer
	enforcer        relay.V2GrantEnforcer
	verifier        *chargeVerifier
	defaultAtespace string
	sink            UsageSink
	now             func() time.Time

	mu           sync.Mutex
	claims       map[string]*claim
	requests     map[string]*reservation
	reservations map[string]*reservation
	active       map[string]*reservation
	events       map[string]bool
	cpu          map[activation]uint64
}

type claim struct {
	token   *chargeClaims
	holder  string
	hash    []byte
	budgets map[string]*budget
}

type budget struct {
	cap, used, spent uint64
	explicitCap      bool
}

type reservation struct {
	request                       *meshv1.ReserveRequest
	original                      *meshv1.ReserveResponse
	identity                      actorjwt.Identity
	provider                      string
	token                         *chargeClaims
	budget                        *budget
	epoch, seq, spent, authorized uint64
	expires                       time.Time
	ttl                           time.Duration
	settled, final, uncertain     bool
	closeErr                      error
}

func newBridge(enforcer relay.V2GrantEnforcer, verifier *chargeVerifier, atespace string, sink UsageSink) *bridge {
	if sink == nil {
		sink = func(ctx context.Context, envelope UsageEnvelope) {
			slog.InfoContext(ctx, "mesh usage", "usage", envelope)
		}
	}
	return &bridge{
		enforcer: enforcer, verifier: verifier, defaultAtespace: atespace, sink: sink, now: time.Now,
		claims: make(map[string]*claim), requests: make(map[string]*reservation),
		reservations: make(map[string]*reservation), active: make(map[string]*reservation),
		events: make(map[string]bool), cpu: make(map[activation]uint64),
	}
}

func validSubjects(path []*meshv1.Subject) bool {
	for _, s := range path {
		if !subjectKind.MatchString(s.GetKind()) || !opaque(s.GetId()) {
			return false
		}
	}
	return len(path) > 0
}

func matches(path []*meshv1.Subject, signed []chargeSubject) bool {
	return slices.EqualFunc(path, signed, func(s *meshv1.Subject, claim chargeSubject) bool {
		return s.GetKind() == claim.Kind && s.GetId() == claim.ID
	})
}

func (b *bridge) authenticate(ctx context.Context) (*chargeClaims, error) {
	values := metadata.ValueFromIncomingContext(ctx, "x-mesh-charge-token")
	if len(values) != 1 || b.verifier == nil {
		return nil, status.Error(codes.Unauthenticated, "one mesh charge token required")
	}
	c, err := b.verifier.Verify(ctx, values[0])
	if errors.Is(err, errJWKS) {
		return nil, status.Error(codes.Unavailable, "charge keys unavailable")
	}
	if err != nil {
		return nil, status.Error(codes.Unauthenticated, "invalid mesh charge token")
	}
	return c, nil
}

func identity(c *chargeClaims, fallback string) (actorjwt.Identity, error) {
	id := actorjwt.Identity{ActorUID: c.ActorUID}
	for _, s := range c.Subjects {
		switch s.Kind {
		case "zone", "atespace":
			if id.Atespace != "" && id.Atespace != s.ID {
				return id, invalidReserve
			}
			id.Atespace = s.ID
		case "actor", "actor_name":
			if id.ActorName != "" && id.ActorName != s.ID {
				return id, invalidReserve
			}
			id.ActorName = s.ID
		case "actor_uid":
			if s.ID != id.ActorUID {
				return id, invalidReserve
			}
		case "tenant":
			if s.ID != c.TenantID {
				return id, invalidReserve
			}
		}
	}
	if id.Atespace == "" {
		id.Atespace = fallback
	}
	if !opaque(id.ActorUID) || !opaque(id.ActorName) || !opaque(id.Atespace) {
		return id, status.Error(codes.InvalidArgument, "atespace, actor and actor_uid required")
	}
	id.Subject = "actor/" + id.Atespace + "/" + id.ActorName
	return id, nil
}

// The token's request_id identifies the sandbox request. Mesh.Meter.Broker
// creates a separate Reserve request_id for each bucket under that request.
func (b *bridge) Reserve(ctx context.Context, req *meshv1.ReserveRequest) (*meshv1.ReserveResponse, error) {
	if !opaque(req.GetRequestId()) || !opaque(req.HolderId) || !validSubjects(req.Subjects) ||
		!validUnit(req.UnitKind) || !modelName.MatchString(req.CostBasis.GetModel()) ||
		ipv4Like.MatchString(req.CostBasis.Model) || req.MinUnits == 0 || req.MinUnits > req.RequestedUnits ||
		req.RequestedUnits > math.MaxInt64 || req.TtlSeconds == 0 || (req.Jti == nil && req.JtiCap != nil) {
		return nil, invalidReserve
	}
	token, err := b.authenticate(ctx)
	if err != nil {
		return nil, err
	}
	id, err := identity(token, b.defaultAtespace)
	if err != nil {
		return nil, err
	}
	provider := req.CostBasis.CredentialSource
	if provider == "" {
		provider = "mesh"
	}
	if !opaque(provider) {
		return nil, invalidReserve
	}
	fp := proto.CloneOf(req)
	fp.TtlSeconds = 0 // Replays never extend the original lease.
	b.mu.Lock()
	defer b.mu.Unlock()

	// Another reservation can hold the lock for the duration of a DB call.
	if b.verifier.invalidated(token.JTI) || b.now().Unix() >= token.Expires {
		return nil, status.Error(codes.Unauthenticated, "expired or revoked charge token")
	}
	prev := b.requests[req.RequestId]
	if prev != nil && (!proto.Equal(prev.request, fp) || prev.token.JTI != token.JTI) {
		return nil, conflict
	}
	c := b.claims[token.JTI]
	if c == nil {
		c = &claim{token: token, holder: req.HolderId, hash: fp.RequestHash, budgets: make(map[string]*budget)}
	} else if c.holder != req.HolderId || !bytes.Equal(c.hash, req.RequestHash) ||
		c.token.RequestID != token.RequestID || c.token.TenantID != token.TenantID ||
		c.token.ActorUID != token.ActorUID || c.token.ActivationID != token.ActivationID ||
		c.token.SessionID != token.SessionID || c.token.TraceID != token.TraceID ||
		c.token.WorkloadAsserted != token.WorkloadAsserted || c.token.Expires != token.Expires ||
		!slices.Equal(c.token.Subjects, token.Subjects) || !slices.Equal(c.token.Limits, token.Limits) {
		return nil, conflict
	}
	if (req.Jti != nil && req.GetJti() != token.JTI) || !matches(req.Subjects, token.Subjects) {
		return nil, status.Error(codes.PermissionDenied, "charge token attribution mismatch")
	}
	var cap uint64
	for _, l := range token.Limits {
		if l.Kind == req.UnitKind {
			cap = l.Max
		}
	}
	if cap == 0 || req.GetJtiCap() > cap {
		return nil, status.Error(codes.PermissionDenied, "unit limit outside charge token")
	}
	if req.JtiCap != nil {
		cap = req.GetJtiCap()
	}
	account := c.budgets[req.UnitKind]
	if account == nil {
		account = &budget{cap: cap, explicitCap: req.JtiCap != nil}
	} else if cap != account.cap || account.explicitCap != (req.JtiCap != nil) {
		return nil, conflict
	}
	if prev != nil {
		return proto.CloneOf(prev.original), nil
	}
	grant := min(req.RequestedUnits, cap-min(account.used, cap))
	if grant < req.MinUnits {
		return nil, exhausted
	}

	// Publish neither the owner nor the debit until Postgres accepts both
	// the actor's model and the full estimated spend.
	rid := rand.Text()
	res, err := b.enforcer.ReserveCall(ctx, rid, id, provider, req.CostBasis.Model, int64(grant))
	if err != nil {
		return nil, unavailable
	}
	if !res.Allowed {
		return nil, exhausted
	}
	now := b.now()
	if b.verifier.invalidated(token.JTI) || now.Unix() >= token.Expires {
		// The DB call outlived the token. No broker received this grant.
		zero := int64(0)
		if err := b.enforcer.SettleCall(context.WithoutCancel(ctx), rid, &zero, false); err != nil {
			return nil, unavailable
		}
		return nil, status.Error(codes.Unauthenticated, "expired or revoked charge token")
	}
	ttl := time.Duration(req.TtlSeconds) * time.Second
	r := &reservation{
		request: fp, token: token, identity: id, provider: provider, budget: account,
		ttl: ttl, epoch: 1,
	}
	r.renew(now)
	r.original = &meshv1.ReserveResponse{
		ReservationId: rid, FencingEpoch: r.epoch, GrantedUnits: grant, ExpiresAt: timestamppb.New(r.expires),
	}
	account.used += grant
	c.budgets[req.UnitKind] = account
	b.claims[token.JTI] = c
	b.requests[req.RequestId], b.reservations[rid], b.active[rid] = r, r, r
	return proto.CloneOf(r.original), nil
}

func (r *reservation) renew(now time.Time) {
	r.expires = now.Add(r.ttl)
	if end := time.Unix(r.token.Expires, 0); end.Before(r.expires) {
		r.expires = end
	}
}

func (r *reservation) ack() *meshv1.SettleResponse {
	return &meshv1.SettleResponse{
		SettleSeq: r.seq, AuthorizedThroughUnits: r.authorized,
		ExpiresAt: timestamppb.New(r.expires), Final: r.final,
	}
}

// Store owns retries even on error. Calling SettleCall twice also decrements
// its running count twice. Never acknowledge an unconfirmed close.
func (b *bridge) finish(ctx context.Context, r *reservation, uncertain bool) error {
	r.final, r.uncertain = true, uncertain
	delete(b.active, r.original.ReservationId)
	actual := int64(r.spent)
	if err := b.enforcer.SettleCall(context.WithoutCancel(ctx), r.original.ReservationId, &actual, uncertain); err != nil {
		r.closeErr = unavailable
		return unavailable
	}
	if !uncertain {
		r.budget.used -= r.original.GrantedUnits - r.authorized
	}
	return nil
}

func (b *bridge) expire(ctx context.Context, r *reservation) error {
	r.epoch++
	return b.finish(ctx, r, true)
}

// Drain conservatively on shutdown. Without the broker's final attempt list
// the bridge cannot prove which provider calls finished.
func (b *bridge) sweep(ctx context.Context, drain bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, r := range b.active {
		if drain || !b.now().Before(r.expires) || b.verifier.invalidated(r.token.JTI) {
			if err := b.expire(ctx, r); err != nil {
				slog.WarnContext(ctx, "grant close pending", "reservation_id", r.original.ReservationId)
			}
		}
	}
}

func (b *bridge) Settle(ctx context.Context, req *meshv1.SettleRequest) (*meshv1.SettleResponse, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.reservations[req.GetReservationId()]
	if r == nil {
		return nil, status.Error(codes.NotFound, "unknown reservation")
	}
	if r.closeErr != nil {
		return nil, r.closeErr
	}
	if !r.final && (!b.now().Before(r.expires) || b.verifier.invalidated(r.token.JTI)) {
		if err := b.expire(ctx, r); err != nil {
			return nil, err
		}
	}
	if req.FencingEpoch > r.epoch {
		return nil, fenced
	}
	if r.final || req.FencingEpoch < r.epoch {
		return b.recoverUsage(ctx, r, req)
	}
	if r.settled && req.SettleSeq <= r.seq {
		return r.ack(), nil
	}
	if req.SpentUnits < r.spent || req.SpentUnits > req.AuthorizedThroughUnits ||
		req.AuthorizedThroughUnits < r.authorized || req.AuthorizedThroughUnits > r.original.GrantedUnits {
		return nil, badCounters
	}
	for _, attempt := range req.UnresolvedAttemptIds {
		if !opaque(attempt) {
			return nil, badUsage
		}
	}
	if err := b.record(ctx, req.UsageEvents, r); err != nil {
		return nil, err
	}
	r.budget.spent += req.SpentUnits - r.spent
	r.settled = true
	r.seq, r.spent, r.authorized = req.SettleSeq, req.SpentUnits, req.AuthorizedThroughUnits
	if req.Final {
		if err := b.finish(ctx, r, len(req.UnresolvedAttemptIds) > 0); err != nil {
			return nil, err
		}
	} else {
		r.renew(b.now())
	}
	return r.ack(), nil
}

// The broker's durable outbox supplies attempt IDs. It treats a fenced
// response as acknowledgement of those events, never as permission to dial.
func (b *bridge) recoverUsage(ctx context.Context, r *reservation, req *meshv1.SettleRequest) (*meshv1.SettleResponse, error) {
	stale := req.FencingEpoch < r.epoch
	if !stale && req.SettleSeq < r.seq {
		return r.ack(), nil
	}
	var late []*meshv1.UsageEvent
	for _, e := range req.UsageEvents {
		if e.GetAttemptId() != "" {
			late = append(late, e)
		}
	}
	if len(late) != 0 {
		if req.SpentUnits > req.AuthorizedThroughUnits || req.AuthorizedThroughUnits > r.original.GrantedUnits ||
			(req.SpentUnits > r.authorized && req.SpentUnits-r.authorized > math.MaxUint64-r.budget.used) {
			return nil, badCounters
		}
		if err := b.record(ctx, late, r); err != nil {
			return nil, err
		}
		if req.SpentUnits > r.spent {
			delta := req.SpentUnits - r.spent
			// An uncertain row already holds the whole estimate. FACT-12
			// cannot reopen a clean close, so book only the missing delta.
			if r.final && !r.uncertain {
				if err := b.lateDebit(ctx, r, delta); err != nil {
					return nil, err
				}
				if req.SpentUnits > r.authorized {
					r.budget.used += req.SpentUnits - r.authorized
				}
			}
			r.budget.spent += delta
			r.spent = req.SpentUnits
			r.authorized = max(r.authorized, r.spent)
			slog.InfoContext(ctx, "mesh late debit", "reservation_id", r.original.ReservationId,
				"spent_units", r.spent, "uncertain", r.uncertain)
		}
		if !stale {
			r.seq = req.SettleSeq
		}
	}
	if stale {
		return nil, fenced
	}
	return r.ack(), nil
}

func (b *bridge) lateDebit(ctx context.Context, r *reservation, delta uint64) error {
	id, actual := rand.Text(), int64(delta)
	res, err := b.enforcer.ReserveCall(ctx, id, r.identity, r.provider, r.request.CostBasis.Model, actual)
	if err != nil || !res.Allowed {
		return unavailable
	}
	if err := b.enforcer.SettleCall(context.WithoutCancel(ctx), id, &actual, false); err != nil {
		r.closeErr = unavailable
		return unavailable
	}
	return nil
}

// UsageSink receives one structured record per broker-minted event ID.
type UsageSink func(context.Context, UsageEnvelope)

type UsageEnvelope struct {
	Kind         string             `json:"kind"`
	UsageEventID string             `json:"usage_event_id"`
	AttemptID    string             `json:"attempt_id,omitempty"`
	Subjects     []*meshv1.Subject  `json:"subjects"`
	SessionID    string             `json:"session_id"`
	TraceID      string             `json:"trace_id"`
	ActorUID     string             `json:"actor_uid,omitempty"`
	ActivationID string             `json:"activation_id,omitempty"`
	Turn         *meshv1.TurnUsage  `json:"turn,omitempty"`
	Tokens       *meshv1.TokenUsage `json:"tokens,omitempty"`
	Infra        *meshv1.InfraUsage `json:"infra,omitempty"`
	CPUDeltaMS   uint64             `json:"cpu_delta_ms,omitempty"`
}

type activation struct{ actor, id string }

func validEvent(e *meshv1.UsageEvent, r *reservation) bool {
	if !opaque(e.GetUsageEventId()) || !validSubjects(e.Subjects) {
		return false
	}
	for _, id := range []string{e.AttemptId, e.SessionId, e.TraceId, e.ActorUid, e.ActivationId} {
		if id != "" && !opaque(id) {
			return false
		}
	}
	if r != nil {
		t := r.token
		if !matches(e.Subjects, t.Subjects) || (e.ActorUid != "" && e.ActorUid != t.ActorUID) ||
			(e.ActivationId != "" && e.ActivationId != t.ActivationID) ||
			(e.SessionId != "" && e.SessionId != t.SessionID) || (e.TraceId != "" && e.TraceId != t.TraceID) {
			return false
		}
	}
	switch {
	case e.GetTurn() != nil:
		return true
	case e.GetTokens() != nil:
		m := e.GetTokens().Model
		return modelName.MatchString(m) && !ipv4Like.MatchString(m) && (r == nil || m == r.request.CostBasis.Model)
	case e.GetInfra() != nil:
		pool := e.GetInfra().PoolClass
		return e.ActorUid != "" && e.ActivationId != "" && (pool == "" || opaque(pool))
	default:
		return false
	}
}

// Validate the whole batch before it reaches an immutable sink. Event
// deduplication and cumulative settlement counters are independent.
func (b *bridge) record(ctx context.Context, events []*meshv1.UsageEvent, r *reservation) error {
	for _, e := range events {
		if !validEvent(e, r) {
			return badUsage
		}
	}
	for _, e := range events {
		if b.events[e.UsageEventId] {
			continue
		}
		b.events[e.UsageEventId] = true
		out := UsageEnvelope{
			UsageEventID: e.UsageEventId, AttemptID: e.AttemptId, Subjects: e.Subjects,
			SessionID: e.SessionId, TraceID: e.TraceId, ActorUID: e.ActorUid, ActivationID: e.ActivationId,
			Turn: e.GetTurn(), Tokens: e.GetTokens(), Infra: e.GetInfra(),
		}
		switch {
		case out.Turn != nil:
			out.Kind = "turn"
		case out.Tokens != nil:
			out.Kind = "tokens"
		case out.Infra != nil:
			out.Kind = "infra"
			// Keep the raw sample. Summing deltas yields the maximum CPU
			// for each activation even when samples arrive out of order.
			k := activation{e.ActorUid, e.ActivationId}
			previous := b.cpu[k]
			b.cpu[k] = max(previous, out.Infra.CpuMs)
			out.CPUDeltaMS = b.cpu[k] - previous
		}
		b.sink(ctx, out)
	}
	return nil
}

func (b *bridge) EmitUsage(ctx context.Context, req *meshv1.EmitUsageRequest) (*meshv1.EmitUsageResponse, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.record(ctx, req.GetUsageEvents(), nil); err != nil {
		return nil, err
	}
	return &meshv1.EmitUsageResponse{}, nil
}
