package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"maps"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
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
	holder, path string
	hash, basis  []byte
	limits       map[string]*budget
}

type budget struct {
	cap         *uint64
	used, spent uint64
}

type reservation struct {
	request                       *meshv1.ReserveRequest
	original                      *meshv1.ReserveResponse
	accounts                      []*account
	subjectPath                   string
	claim                         *budget
	held, attemptEpoch            uint64
	amounts                       map[string]uint64
	lastHash                      []byte
	epoch, seq, spent, authorized uint64
	unresolved                    []string
	expires                       time.Time
	ttl                           time.Duration
	final, expired                bool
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
	opaqueID    = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	ipv4Like    = regexp.MustCompile(`^[0-9]{1,3}(\.[0-9]{1,3}){3}$`)
)

func opaque(id string) bool {
	return opaqueID.MatchString(id) && !ipv4Like.MatchString(id)
}

func validateSubjects(subjects []*meshv1.Subject) error {
	for _, subject := range subjects {
		if !subjectKind.MatchString(subject.GetKind()) || !opaque(subject.GetId()) {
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
func (l *ledger) sizeGrant(req *meshv1.ReserveRequest, keys []accountKey, c *budget) (uint64, error) {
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
		pct := l.bucketPct
		if req.BucketPct != nil {
			pct = uint64(*req.BucketPct)
		}
		bucket := balance/100*pct + balance%100*pct/100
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

func validateReserve(req *meshv1.ReserveRequest) error {
	if !opaque(req.GetRequestId()) || !opaque(req.HolderId) || req.MinUnits == 0 ||
		req.RequestedUnits < req.MinUnits || req.TtlSeconds == 0 || req.CostBasis.GetModel() == "" ||
		(req.Jti != nil && !opaque(*req.Jti)) || (req.Jti == nil && req.JtiCap != nil) ||
		(req.BucketPct != nil && (*req.BucketPct < 1 || *req.BucketPct > 25)) {
		return status.Error(codes.InvalidArgument, "invalid reserve request")
	}
	return nil
}

func digest(m proto.Message) ([]byte, error) {
	data, err := (proto.MarshalOptions{Deterministic: true}).Marshal(m)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid message")
	}
	sum := sha256.Sum256(data)
	return sum[:], nil
}

func newClaim(req *meshv1.ReserveRequest, path string) (*claim, error) {
	basis, err := digest(req.CostBasis)
	if err != nil {
		return nil, err
	}
	return &claim{holder: req.HolderId, path: path, hash: bytes.Clone(req.RequestHash), basis: basis, limits: make(map[string]*budget)}, nil
}

func (c *claim) matches(other *claim) bool {
	return c.holder == other.holder && c.path == other.path && bytes.Equal(c.hash, other.hash) && bytes.Equal(c.basis, other.basis)
}

func (l *ledger) reserve(req *meshv1.ReserveRequest, now time.Time) (*meshv1.ReserveResponse, error) {
	if err := validateReserve(req); err != nil {
		return nil, err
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
	var owner *claim
	var c *budget
	if req.Jti != nil {
		candidate, err := newClaim(req, keys[len(keys)-1].path)
		if err != nil {
			return nil, err
		}
		owner = l.claims[*req.Jti]
		if owner == nil {
			owner = candidate
		} else if !owner.matches(candidate) {
			return nil, status.Error(codes.AlreadyExists, "conflicting token claim")
		}
		c = owner.limits[req.UnitKind]
		if c == nil {
			c = &budget{cap: fingerprint.JtiCap}
		} else if (c.cap == nil) != (req.JtiCap == nil) || (c.cap != nil && *c.cap != req.GetJtiCap()) {
			return nil, status.Error(codes.AlreadyExists, "conflicting token limit")
		}
	}
	grant, err := l.sizeGrant(req, keys, c)
	if err != nil {
		return nil, err
	}

	// No mutation of the claim or any prefix until all checks pass.
	ttl := time.Duration(req.TtlSeconds) * time.Second
	r := &reservation{
		request: fingerprint, claim: c, subjectPath: keys[len(keys)-1].path,
		epoch: 1, ttl: ttl, expires: now.Add(ttl),
	}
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
		l.claims[*req.Jti] = owner
		owner.limits[req.UnitKind] = c
		c.used += grant
	}
	l.requests[req.RequestId] = r
	l.reservations[r.original.ReservationId] = r
	l.active[r.original.ReservationId] = r
	return proto.CloneOf(r.original), nil
}

// Expiry retains the full watermark. A clean close retains only confirmed
// spend and the worst case of the attempts still in flight.
func (r *reservation) retain(held uint64) {
	release := r.held - held
	for _, a := range r.accounts {
		a.used -= release
	}
	if r.claim != nil {
		r.claim.used -= release
	}
	r.held = held
}

func (l *ledger) finish(r *reservation, held uint64) {
	r.held = r.original.GrantedUnits
	r.retain(held)
	for _, a := range r.accounts {
		a.outstanding -= r.original.GrantedUnits
	}
	r.final = true
	delete(l.active, r.original.ReservationId)
}

func (l *ledger) expire(r *reservation) {
	if !r.final {
		r.epoch++
		r.expired = true
		l.finish(r, r.authorized)
	}
}

func (l *ledger) sweep(now time.Time) {
	for _, r := range l.active {
		if !now.Before(r.expires) {
			l.expire(r)
		}
	}
}

// Spend only converts existing holds. No settlement can create a new debit.
func (r *reservation) charge(spent uint64) {
	delta := spent - r.spent
	for _, a := range r.accounts {
		a.spent += delta
	}
	if r.claim != nil {
		r.claim.spent += delta
	}
	r.spent = spent
}

func (r *reservation) response() *meshv1.SettleResponse {
	return &meshv1.SettleResponse{
		SettleSeq: r.seq, AuthorizedThroughUnits: r.authorized,
		ExpiresAt: timestamppb.New(r.expires), Final: r.final,
	}
}

var (
	invalidSettlement = status.Error(codes.InvalidArgument, "invalid settlement counters or sequence")
	fenced            = status.Error(codes.FailedPrecondition, "fenced: invalid fencing epoch")
)

func validateEvents(events []*meshv1.UsageEvent) error {
	for _, event := range events {
		if !opaque(event.GetUsageEventId()) {
			return status.Error(codes.InvalidArgument, "invalid usage event ID")
		}
		// Token calls always have complete pre-dispatch attribution. Raw
		// infrastructure and turn events can omit unrelated identifiers.
		for _, id := range []string{event.AttemptId, event.ActorUid, event.SessionId, event.ActivationId, event.TraceId} {
			if (event.GetTokens() != nil || id != "") && !opaque(id) {
				return status.Error(codes.InvalidArgument, "invalid usage identifier")
			}
		}
		if err := validateSubjects(event.Subjects); err != nil {
			return err
		}
	}
	return nil
}

// The repeated IDs preserve compatibility with clients that do not provide
// amounts. When provided, amounts must cover precisely the same set.
func unresolvedHold(req *meshv1.SettleRequest) (uint64, error) {
	if req.SpentUnits > req.AuthorizedThroughUnits {
		return 0, invalidSettlement
	}
	held := req.SpentUnits
	amounts := req.UnresolvedWorstCaseUnits
	seen := make(map[string]bool)
	for _, id := range req.UnresolvedAttemptIds {
		if !opaque(id) || seen[id] {
			return 0, invalidSettlement
		}
		seen[id] = true
		if len(amounts) == 0 {
			held = req.AuthorizedThroughUnits
			continue
		}
		if amounts[id] == 0 || amounts[id] > req.AuthorizedThroughUnits-held {
			return 0, invalidSettlement
		}
		held += amounts[id]
	}
	if len(amounts) != 0 && len(amounts) != len(seen) {
		return 0, invalidSettlement
	}
	for _, event := range req.UsageEvents {
		if seen[event.AttemptId] {
			return 0, invalidSettlement
		}
	}
	return held, nil
}

// Recovery is a conversion of recorded holds under the reservation and
// claim locks. Removing the IDs in the same transaction makes it single-use.
func (r *reservation) recover(req *meshv1.SettleRequest) error {
	limit := r.authorized
	if r.final {
		limit = r.held
	}
	if req.FencingEpoch != r.attemptEpoch || req.SpentUnits > limit || req.AuthorizedThroughUnits > r.authorized ||
		len(req.UsageEvents) == 0 {
		return invalidSettlement
	}
	// Used already includes the entire hold. Late usage can only move
	// units from the unspent part of that hold into the spent counter.
	delta := req.SpentUnits - r.spent
	if c := r.claim; c != nil {
		if delta > remaining(c.used, c.spent) || (c.cap != nil && c.used > *c.cap) {
			return invalidSettlement
		}
	}
	resolved := make(map[string]bool)
	var allowed uint64
	for _, event := range req.UsageEvents {
		id := event.AttemptId
		if resolved[id] || !slices.Contains(r.unresolved, id) {
			return invalidSettlement
		}
		resolved[id] = true
		allowed += r.amounts[id]
	}
	if len(r.amounts) > 0 && delta > allowed {
		return invalidSettlement
	}
	r.unresolved = slices.DeleteFunc(r.unresolved, func(id string) bool { return resolved[id] })
	for id := range resolved {
		delete(r.amounts, id)
	}
	r.charge(req.SpentUnits)
	if r.final && !r.expired {
		if len(r.unresolved) == 0 {
			r.retain(r.spent)
		} else if len(r.amounts) > 0 {
			held := r.spent
			for _, n := range r.amounts {
				held += n
			}
			r.retain(held)
		}
	}
	return nil
}

func (l *ledger) settle(req *meshv1.SettleRequest, now time.Time) (*meshv1.SettleResponse, error) {
	if !opaque(req.GetReservationId()) {
		return nil, invalidSettlement
	}
	r := l.reservations[req.ReservationId]
	if r == nil {
		return nil, unknownReservation
	}
	if !now.Before(r.expires) {
		l.expire(r)
	}
	if err := validateEvents(req.UsageEvents); err != nil {
		return nil, err
	}
	for _, event := range req.UsageEvents {
		if len(event.Subjects) > 0 {
			keys, err := accountKeys(event.Subjects, r.request.UnitKind)
			if err != nil || keys[len(keys)-1].path != r.subjectPath {
				return nil, invalidSettlement
			}
		}
	}
	held, err := unresolvedHold(req)
	if err != nil {
		return nil, err
	}
	stale := req.FencingEpoch != r.epoch
	if stale && len(req.UsageEvents) == 0 {
		return nil, fenced
	}
	// Crash recovery rebuilds a final from the journal, in attempt ID
	// order, and can skip sequence numbers. Compare the entire payload
	// against this reservation's durable digest at its committed sequence.
	payload := req
	if req.Final {
		payload = proto.CloneOf(req)
		if r.final && !stale && req.SettleSeq >= r.seq {
			// Older writers hashed the original event order.
			payload.SettleSeq = r.seq
			original, err := digest(payload)
			if err != nil {
				return nil, err
			}
			if bytes.Equal(original, r.lastHash) {
				return r.response(), nil
			}
		}
		slices.Sort(payload.UnresolvedAttemptIds)
		slices.SortFunc(payload.UsageEvents, func(a, b *meshv1.UsageEvent) int {
			return strings.Compare(a.UsageEventId, b.UsageEventId)
		})
		if payload.SettleSeq != req.SettleSeq {
			committed, err := digest(payload)
			if err != nil {
				return nil, err
			}
			if bytes.Equal(committed, r.lastHash) {
				return r.response(), nil
			}
			payload.SettleSeq = req.SettleSeq
		}
	}
	hash, err := digest(payload)
	if err != nil {
		return nil, err
	}
	if bytes.Equal(hash, r.lastHash) {
		if stale {
			return nil, fenced
		}
		return r.response(), nil
	}
	if req.SettleSeq <= r.seq || req.SpentUnits < r.spent || req.AuthorizedThroughUnits > r.original.GrantedUnits {
		return nil, invalidSettlement
	}
	if stale || r.final {
		if err := r.recover(req); err != nil {
			return nil, err
		}
	} else {
		if req.AuthorizedThroughUnits < r.authorized {
			return nil, invalidSettlement
		}
		r.charge(req.SpentUnits)
		r.authorized = req.AuthorizedThroughUnits
		r.unresolved = slices.Clone(req.UnresolvedAttemptIds)
		r.amounts = maps.Clone(req.UnresolvedWorstCaseUnits)
		r.attemptEpoch = r.epoch
		if req.Final {
			l.finish(r, held)
		} else {
			r.expires = now.Add(r.ttl)
		}
	}
	l.insertEvents(req.UsageEvents)
	r.seq = req.SettleSeq
	r.lastHash = hash
	if stale {
		return nil, fenced
	}
	return r.response(), nil
}

func (l *ledger) record(events []*meshv1.UsageEvent) error {
	if err := validateEvents(events); err != nil {
		return err
	}
	l.insertEvents(events)
	return nil
}

func (l *ledger) insertEvents(events []*meshv1.UsageEvent) {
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
}
