package main

import (
	"bytes"
	"crypto/rand"
	"errors"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/session-mesh/proto/mesh/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type accountKey struct{ path, unit string }

type account struct {
	strategy                 string
	funded, cap, outstanding uint64
	// Used includes grants and final holds. Spent counts confirmed usage only.
	used, spent uint64
}

type claim struct {
	owner       *meshv1.ReserveRequest
	used, spent uint64
}

type reservation struct {
	request                       *meshv1.ReserveRequest
	original                      *meshv1.ReserveResponse
	accounts                      []*account
	claim                         *claim
	epoch, seq, spent, authorized uint64
	unresolved                    []string
	expires                       time.Time
	ttl                           time.Duration
	final                         bool
}

type ledger struct {
	bucketPct    uint64
	accounts     map[accountKey]*account
	claims       map[string]*claim
	requests     map[string]*reservation
	reservations map[string]*reservation
	active       map[string]*reservation
	events       map[string]*meshv1.UsageEvent
	cpu          map[string]uint64
}

var (
	subjectKind = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)
	opaqueID    = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,256}$`)
	ipv4Like    = regexp.MustCompile(`^[0-9]{1,3}(\.[0-9]{1,3}){3}$`)
)

func validateSubjects(subjects []*meshv1.Subject) error {
	for _, subject := range subjects {
		if !subjectKind.MatchString(subject.GetKind()) || !opaqueID.MatchString(subject.GetId()) || ipv4Like.MatchString(subject.GetId()) {
			return status.Error(codes.InvalidArgument, "expected opaque subject kind and ID")
		}
	}
	return nil
}

// Separators are outside the subject alphabet. The same keys appear in /admin/reconcile.
func accountKeys(subjects []*meshv1.Subject, unit string) ([]accountKey, error) {
	switch unit {
	case "customer_credits", "execution_budget", "provider_cash_exposure":
	default:
		return nil, status.Error(codes.InvalidArgument, "unknown unit kind")
	}
	if len(subjects) == 0 {
		return nil, status.Error(codes.InvalidArgument, "missing subjects")
	}
	if err := validateSubjects(subjects); err != nil {
		return nil, err
	}
	keys := make([]accountKey, len(subjects))
	var path strings.Builder
	for i, subject := range subjects {
		if i != 0 {
			path.WriteByte('/')
		}
		path.WriteString(subject.Kind)
		path.WriteByte(':')
		path.WriteString(subject.Id)
		keys[i] = accountKey{path.String(), unit}
	}
	return keys, nil
}

func (l *ledger) addAccount(spec accountSpec) error {
	keys, err := accountKeys(spec.Subjects, spec.UnitKind)
	if err != nil {
		return err
	}
	key := keys[len(keys)-1]
	switch spec.Strategy {
	case "", "bucket", "exact", "postpaid":
	default:
		return errors.New("unknown strategy")
	}
	a := l.accounts[key]
	if a == nil {
		a = &account{}
		l.accounts[key] = a
	}
	if spec.Balance > math.MaxUint64-a.funded {
		return errors.New("balance overflow")
	}
	a.funded += spec.Balance
	if spec.Strategy != "" {
		a.strategy = spec.Strategy
	} else if a.strategy == "" {
		a.strategy = "bucket"
	}
	if spec.OutstandingCap != 0 {
		a.cap = spec.OutstandingCap
	}
	return nil
}

var exhausted = status.Error(codes.ResourceExhausted, "insufficient capacity")

func remaining(limit, used uint64) uint64 {
	return limit - min(limit, used)
}

// The most specific account selects the strategy. Every prepaid ancestor
// still limits admission, even if a descendant allows postpaid spend.
func (l *ledger) sizeGrant(req *meshv1.ReserveRequest, keys []accountKey, c *claim) (uint64, error) {
	strategy := "bucket"
	balance, limit := uint64(math.MaxUint64), uint64(math.MaxUint64)
	missing := false
	for _, key := range keys {
		a := l.accounts[key]
		if a == nil {
			missing = true
			continue
		}
		if a.strategy == "" {
			// An implicit prefix tracks postpaid usage. It grants no
			// postpaid rights to siblings of the configured account.
			missing = true
		} else {
			strategy = a.strategy
			if strategy != "postpaid" {
				balance = min(balance, remaining(a.funded, a.used))
			}
		}
		limit = min(limit, math.MaxUint64-a.used)
		if a.cap > 0 {
			limit = min(limit, remaining(a.cap, a.outstanding))
		}
	}
	if missing && strategy != "postpaid" {
		return 0, exhausted
	}
	if c != nil {
		limit = min(limit, math.MaxUint64-c.used)
		if req.JtiCap != nil {
			limit = min(limit, remaining(*req.JtiCap, c.used))
		}
	}
	grant := req.RequestedUnits
	switch strategy {
	case "bucket":
		// Divide first so a large uint64 balance cannot wrap.
		bucket := balance/100*l.bucketPct + balance%100*l.bucketPct/100
		grant = max(req.MinUnits, min(grant, bucket))
	case "exact":
		grant = req.MinUnits
	}
	grant = min(grant, limit)
	if grant < req.MinUnits || grant > balance {
		return 0, exhausted
	}
	return grant, nil
}

func (l *ledger) reserve(req *meshv1.ReserveRequest, now time.Time) (*meshv1.ReserveResponse, error) {
	if req.GetRequestId() == "" || req.HolderId == "" || req.MinUnits == 0 ||
		req.RequestedUnits < req.MinUnits || req.TtlSeconds == 0 || req.CostBasis.GetModel() == "" ||
		(req.Jti != nil && *req.Jti == "") || (req.Jti == nil && req.JtiCap != nil) {
		return nil, status.Error(codes.InvalidArgument, "invalid reserve request")
	}
	keys, err := accountKeys(req.Subjects, req.UnitKind)
	if err != nil {
		return nil, err
	}
	// The TTL is not part of the request fingerprint. Replays never renew it.
	fingerprint := proto.CloneOf(req)
	fingerprint.TtlSeconds = 0
	if prev := l.requests[req.RequestId]; prev != nil {
		if !proto.Equal(prev.request, fingerprint) {
			return nil, status.Error(codes.AlreadyExists, "conflicting request ID")
		}
		return proto.CloneOf(prev.original), nil
	}
	var c *claim
	if req.Jti != nil {
		c = l.claims[*req.Jti]
		if c == nil {
			c = &claim{owner: fingerprint}
		} else if c.owner.HolderId != req.HolderId || !bytes.Equal(c.owner.RequestHash, req.RequestHash) ||
			(c.owner.JtiCap == nil) != (req.JtiCap == nil) || c.owner.GetJtiCap() != req.GetJtiCap() {
			return nil, status.Error(codes.AlreadyExists, "conflicting token claim")
		}
	}
	grant, err := l.sizeGrant(req, keys, c)
	if err != nil {
		return nil, err
	}

	// No mutation of the claim or any prefix until all checks pass.
	ttl := time.Duration(req.TtlSeconds) * time.Second
	r := &reservation{request: fingerprint, claim: c, epoch: 1, ttl: ttl, expires: now.Add(ttl)}
	r.original = &meshv1.ReserveResponse{
		ReservationId: rand.Text(), FencingEpoch: r.epoch, GrantedUnits: grant, ExpiresAt: timestamppb.New(r.expires),
	}
	for _, key := range keys {
		a := l.accounts[key]
		if a == nil {
			a = &account{}
			l.accounts[key] = a
		}
		a.used += grant
		a.outstanding += grant
		r.accounts = append(r.accounts, a)
	}
	if c != nil {
		l.claims[*req.Jti] = c
		c.used += grant
	}
	l.requests[req.RequestId] = r
	l.reservations[r.original.ReservationId] = r
	l.active[r.original.ReservationId] = r
	return proto.CloneOf(r.original), nil
}

// A final watermark includes the worst-case cost of all unresolved attempts.
// Only the unacknowledged part of the reservation can return to the pool.
func (l *ledger) finish(r *reservation) {
	if r.final {
		return
	}
	release := r.original.GrantedUnits - r.authorized
	for _, a := range r.accounts {
		a.used -= release
		a.outstanding -= r.original.GrantedUnits
	}
	if r.claim != nil {
		r.claim.used -= release
	}
	r.final = true
	delete(l.active, r.original.ReservationId)
}

func (l *ledger) expire(r *reservation) {
	if !r.final {
		r.epoch++
		l.finish(r)
	}
}

func (l *ledger) sweep(now time.Time) {
	for _, r := range l.active {
		if !now.Before(r.expires) {
			l.expire(r)
		}
	}
}

// A reported spend converts a hold into a charge. Only late usage above
// a closed reservation's hold needs another debit from available funds.
func (r *reservation) charge(spent uint64) {
	if spent <= r.spent {
		return
	}
	delta := spent - r.spent
	var extra uint64
	if r.final && spent > r.authorized {
		extra = spent - r.authorized
	}
	for _, a := range r.accounts {
		a.spent += delta
		a.used += extra
	}
	if r.claim != nil {
		r.claim.spent += delta
		r.claim.used += extra
	}
	r.spent = spent
	r.authorized = max(r.authorized, spent)
}

func (r *reservation) response() *meshv1.SettleResponse {
	return &meshv1.SettleResponse{
		SettleSeq: r.seq, AuthorizedThroughUnits: r.authorized,
		ExpiresAt: timestamppb.New(r.expires), Final: r.final,
	}
}

// Recovered attempts can arrive after the released funds were reused.
// Check for overflow before committing the event or changing any prefix.
func (r *reservation) canRecover(spent uint64) bool {
	if spent > r.original.GrantedUnits {
		return false
	}
	if !r.final || spent <= r.authorized {
		return true
	}
	extra := spent - r.authorized
	for _, a := range r.accounts {
		if extra > math.MaxUint64-a.used {
			return false
		}
	}
	return r.claim == nil || extra <= math.MaxUint64-r.claim.used
}

func (l *ledger) settle(req *meshv1.SettleRequest, now time.Time) (*meshv1.SettleResponse, error) {
	r := l.reservations[req.GetReservationId()]
	if r == nil {
		return nil, status.Error(codes.NotFound, "unknown reservation")
	}
	if !now.Before(r.expires) {
		l.expire(r)
	}
	if req.FencingEpoch != r.epoch {
		if req.FencingEpoch < r.epoch && r.canRecover(req.SpentUnits) {
			var late []*meshv1.UsageEvent
			for _, event := range req.UsageEvents {
				if event.GetAttemptId() != "" {
					late = append(late, event)
				}
			}
			if err := l.record(late); err != nil {
				return nil, err
			}
			// EmitUsage may have delivered the event before this settlement.
			// The cumulative counter deduplicates the charge independently.
			if len(late) != 0 {
				r.charge(req.SpentUnits)
			}
		}
		return nil, status.Error(codes.FailedPrecondition, "invalid fencing epoch")
	}
	if r.final {
		if req.SettleSeq >= r.seq && r.canRecover(req.SpentUnits) {
			var late []*meshv1.UsageEvent
			for _, event := range req.UsageEvents {
				if event.GetAttemptId() != "" {
					late = append(late, event)
				}
			}
			if len(late) != 0 {
				if err := l.record(late); err != nil {
					return nil, err
				}
				r.charge(req.SpentUnits)
				resolved := make(map[string]struct{}, len(late))
				for _, event := range late {
					resolved[event.GetAttemptId()] = struct{}{}
				}
				r.unresolved = slices.DeleteFunc(r.unresolved, func(id string) bool {
					_, ok := resolved[id]
					return ok
				})
				r.seq = req.SettleSeq
			}
		}
		return r.response(), nil
	}
	if req.SettleSeq < r.seq {
		return r.response(), nil
	}
	if req.SpentUnits < r.spent || req.SpentUnits > req.AuthorizedThroughUnits ||
		req.AuthorizedThroughUnits < r.authorized || req.AuthorizedThroughUnits > r.original.GrantedUnits {
		return nil, status.Error(codes.FailedPrecondition, "invalid settlement counters")
	}
	if err := l.record(req.UsageEvents); err != nil {
		return nil, err
	}
	r.charge(req.SpentUnits)
	r.authorized = req.AuthorizedThroughUnits
	r.seq = req.SettleSeq
	r.unresolved = slices.Clone(req.UnresolvedAttemptIds)
	if req.Final {
		l.finish(r)
	} else {
		r.expires = now.Add(r.ttl)
	}
	return r.response(), nil
}

// Validate the entire batch before inserting any events.
func (l *ledger) record(events []*meshv1.UsageEvent) error {
	for _, event := range events {
		if event.GetUsageEventId() == "" {
			return status.Error(codes.InvalidArgument, "missing usage event ID")
		}
		if err := validateSubjects(event.Subjects); err != nil {
			return err
		}
	}
	for _, event := range events {
		id := event.UsageEventId
		if l.events[id] != nil {
			continue
		}
		l.events[id] = proto.CloneOf(event)
		if infra := event.GetInfra(); infra != nil {
			key := url.QueryEscape(event.ActorUid) + ":" + url.QueryEscape(event.ActivationId)
			l.cpu[key] = max(l.cpu[key], infra.CpuMs)
		}
	}
	return nil
}
