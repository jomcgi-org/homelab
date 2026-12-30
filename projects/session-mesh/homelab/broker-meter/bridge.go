// invariant: FACT-12
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"log/slog"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	meshv1 "github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var (
	invalidReserve = status.Error(codes.InvalidArgument, "invalid reservation")
	conflict       = status.Error(codes.AlreadyExists, "conflicting request or token claim")
	unavailable    = status.Error(codes.Unavailable, "grant store unavailable")
	fenced         = status.Error(codes.FailedPrecondition, "invalid fencing epoch")
	badCounters    = status.Error(codes.FailedPrecondition, "invalid settlement counters")
	badUsage       = status.Error(codes.InvalidArgument, "invalid usage event")
	modelName      = regexp.MustCompile("^[a-zA-Z0-9_./:-]{1,256}$")
	// turnSuffix is the end of a turn ID that names an envelope. See turnEnvelope.
	turnSuffix = regexp.MustCompile(`^(?:\.feature\.(HOME-[1-9][0-9]*))?(?:\.wi\.(HOME-[1-9][0-9]*))?$|` +
		`^(\.perf)?\.exp\.(HOME-[1-9][0-9]*)(?:\.explorer\.(e[1-9][0-9]{0,2})|\.(replay))?$`)
	turnSuffixStart = regexp.MustCompile(`\.(?:feature|wi|perf|exp)\.`)
	envelopeKinds   = []string{"feature", "wi", "exp", "explorer", "replay"}
)

const (
	cash = "provider_cash_exposure"
	// refillEvery bounds how often a sweep asks the ledger for a refill.
	refillEvery = time.Minute
	// infraRetention keeps the maxima of an activation after its last sample. A
	// rollup that goes away before a late sample would count its usage twice.
	infraRetention = 30 * 24 * time.Hour
)

type bridge struct {
	meshv1.UnimplementedMeterServiceServer
	store           LedgerStore
	verifier        *chargeVerifier
	defaultAtespace string
	// accountOnly lists the atespaces whose calls for a user have no turn grant.
	accountOnly []string
	sink        UsageSink
	now         func() time.Time
	auth        callers
	metrics     *meterMetrics
	// refillTried is the time of the last refill call. Only sweep uses it, and
	// one goroutine runs every sweep.
	refillTried time.Time
}

type claim struct {
	Token            *chargeClaims
	Holder           string
	Hash, Basis      []byte
	Cap, Used, Spent uint64
	ExplicitCap      bool
	// The grant can bind an envelope when the signed token names only the actor.
	envelopeKeys
	// Envelope is the path that pays for incurred work (see payer), and the path of
	// a replay. A replica from before the Replay key drops that key when it settles,
	// and then it debits this path.
	Envelope string `json:",omitempty"`
}

type reservation struct {
	Original                      *meshv1.ReserveResponse
	Token                         *chargeClaims
	Holder, Model                 string
	Epoch, Seq, Spent, Authorized uint64
	Expires                       time.Time
	TTL                           time.Duration
	Attempt                       string
	LastSettlement                []byte
	Unresolved, Final, Uncertain  bool
	// AccountOnly marks a call that has no FACT-12 row. The accounts of its
	// tenant, atespace and user are its only budget.
	AccountOnly bool
}

type replay struct {
	JTI         string
	Fingerprint []byte
	Original    *meshv1.ReserveResponse
}

func newBridge(store LedgerStore, verifier *chargeVerifier, atespace string, sink UsageSink) *bridge {
	if sink == nil {
		sink = func(ctx context.Context, envelope UsageEnvelope) error {
			record := slog.NewRecord(time.Now(), slog.LevelInfo, "mesh usage", 0)
			record.AddAttrs(slog.Any("usage", envelope))
			return slog.Default().Handler().Handle(ctx, record)
		}
	}
	return &bridge{store: store, verifier: verifier, defaultAtespace: atespace, sink: sink, now: time.Now, metrics: newMeterMetrics()}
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

// accountUser returns the user that pays for a call without a turn grant. It
// returns an empty user for each call that FACT-12 must reserve: another
// atespace, or no user to charge.
func (b *bridge) accountUser(c *chargeClaims, atespace string) (string, error) {
	if !slices.Contains(b.accountOnly, atespace) {
		return "", nil
	}
	user, found := "", false
	for _, s := range c.Subjects {
		if s.Kind != "user" {
			continue
		}
		if found || !opaque(s.ID) {
			return "", invalidReserve
		}
		user, found = s.ID, true
	}
	if !found {
		return "", nil
	}
	// The debit must reach exactly the accounts of the tenant, the atespace and
	// the user. Another order or an extra kind would name other accounts.
	scope := "tenant=" + c.TenantID + "/atespace=" + atespace
	if !slices.Equal(prefixes(c), []string{"tenant=" + c.TenantID, scope, scope + "/user=" + user}) {
		return "", invalidReserve
	}
	return user, nil
}

// A nil result acknowledges delivery. Sinks must deduplicate by UsageEventID
// if a process exits between the external write and the database commit.
type UsageSink func(context.Context, UsageEnvelope) error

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
	// The deltas are the increase over the maxima of the activation.
	CPUDeltaMS        uint64 `json:"cpu_delta_ms,omitempty"`
	MemoryMiBSecDelta uint64 `json:"memory_mib_sec_delta,omitempty"`
	WallSecDelta      uint64 `json:"wall_sec_delta,omitempty"`
	EgressBytesDelta  uint64 `json:"egress_bytes_delta,omitempty"`
}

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
		t := r.Token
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
		return modelName.MatchString(m) && !ipv4Like.MatchString(m) && (r == nil ||
			(m == r.Model && e.ActorUid == r.Token.ActorUID && e.ActivationId == r.Token.ActivationID &&
				e.SessionId == r.Token.SessionID && e.TraceId == r.Token.TraceID))
	case e.GetInfra() != nil:
		pool := e.GetInfra().PoolClass
		if _, ok := eventTenant(e); !ok {
			return false
		}
		return e.ActorUid != "" && e.ActivationId != "" && (pool == "" || opaque(pool))
	default:
		return false
	}
}

// eventTenant returns the tenant subject, or an empty ID without one. It reports
// false for two different tenants, because the sample then has no single owner.
func eventTenant(e *meshv1.UsageEvent) (string, bool) {
	tenant := ""
	for _, s := range e.Subjects {
		if s.GetKind() != "tenant" {
			continue
		}
		if tenant != "" && tenant != s.GetId() {
			return "", false
		}
		tenant = s.GetId()
	}
	return tenant, true
}

// Every prefix must have a funded account. The tenant is always part of
// the key, including for paths which omit a tenant subject. Actors come and
// go, so an actor inside a zone or atespace spends that scope's account and
// needs none of its own. FACT-12 still bounds each actor UID. An actor
// without a scope keeps its own account and fails closed without one.
//
// The subjects in envelopeKinds name a budget envelope and no scope. The call
// debits only the lowest envelope, because the allocated units of each ancestor
// already contain it. An envelope that nobody opened refuses the call.
func prefixes(token *chargeClaims) []string {
	path := "tenant=" + token.TenantID
	paths := []string{path}
	scoped := slices.ContainsFunc(token.Subjects, func(s chargeSubject) bool {
		return s.Kind == "zone" || s.Kind == "atespace"
	})
	envelope := ""
	for i, s := range token.Subjects {
		if i == 0 && s.Kind == "tenant" && s.ID == token.TenantID {
			continue
		}
		if slices.Contains(envelopeKinds, s.Kind) {
			if envelope == "" {
				envelope = envelopePath(token.TenantID)
			}
			envelope += "/" + s.Kind + "=" + s.ID
			continue
		}
		if scoped && (s.Kind == "actor" || s.Kind == "actor_name" || s.Kind == "actor_uid") {
			continue
		}
		path += "/" + s.Kind + "=" + s.ID
		paths = append(paths, path)
	}
	if envelope != "" {
		paths = append(paths, envelope)
	}
	return paths
}

// envelopeKeys name one envelope of the budget tree. Its JSON is flat in the
// stored claim.
type envelopeKeys struct {
	Perf       bool   `json:",omitempty"` // the experiment is in the perf pool
	Feature    string `json:",omitempty"`
	WorkItem   string `json:",omitempty"`
	Experiment string `json:",omitempty"`
	Explorer   string `json:",omitempty"`
	Replay     string `json:",omitempty"` // "eval": the reviewer replay of the experiment
}

// path is the ledger path of the envelope, or the pool without a key.
func (k envelopeKeys) path(tenant string) string {
	path := envelopePath(tenant)
	if k.Perf {
		path += "/perf"
	}
	for i, id := range []string{k.Feature, k.WorkItem, k.Experiment, k.Explorer, k.Replay} {
		if id != "" {
			path += "/" + envelopeKinds[i] + "=" + id
		}
	}
	return path
}

// turnEnvelope returns the keys that the turn ID of a grant names. The artifact
// path alphabet excludes '=', so the ID ends in one of these suffixes:
//
//	.wi.HOME-N                   a work item directly in the factory pool
//	.feature.HOME-F.wi.HOME-N    a work item of a feature
//	.feature.HOME-F              the orchestrator of a feature
//	.exp.HOME-N                  the orchestrator of an experiment
//	.exp.HOME-N.explorer.eK      an explorer of an experiment
//	.exp.HOME-N.replay           the reviewer replay of an experiment
//	.perf.exp.HOME-N             the same three in the perf pool
//	.perf.exp.HOME-N.explorer.eK
//	.perf.exp.HOME-N.replay
//
// Older grants have no suffix and no envelope.
func turnEnvelope(turnID string) (envelopeKeys, error) {
	at := turnSuffixStart.FindStringIndex(turnID)
	if at == nil {
		return envelopeKeys{}, nil
	}
	m := turnSuffix.FindStringSubmatch(turnID[at[0]:])
	if m == nil {
		return envelopeKeys{}, denied
	}
	keys := envelopeKeys{Feature: m[1], WorkItem: m[2], Perf: m[3] != "", Experiment: m[4], Explorer: m[5]}
	if m[6] != "" {
		keys.Replay = "eval"
	}
	return keys, nil
}

// grantEnvelope returns the keys of the envelope that the grant adds to the
// signed subjects.
func grantEnvelope(turnID string, token *chargeClaims) (envelopeKeys, error) {
	keys, err := turnEnvelope(turnID)
	if err != nil || keys == (envelopeKeys{}) {
		return envelopeKeys{}, err
	}
	if slices.ContainsFunc(token.Subjects, func(s chargeSubject) bool { return slices.Contains(envelopeKinds, s.Kind) }) {
		// An explicit signed envelope must agree. prefixes already charges it.
		if paths := prefixes(token); paths[len(paths)-1] != keys.path(token.TenantID) {
			return envelopeKeys{}, denied
		}
		return envelopeKeys{}, nil
	}
	return keys, nil
}

// payer returns the envelope for incurred work: the lowest one with enough free
// units, else the pool. The envelope of an item is empty after its last turn,
// because a reclaim returned its units, and a late charge must not wait for
// units that never come back. New work has no such fallback.
func payer(tx ledgerTx, tenant string, keys envelopeKeys, units uint64) (string, error) {
	if keys == (envelopeKeys{}) {
		return "", nil
	}
	path := keys.path(tenant)
	for path != envelopePath(tenant) {
		// Read first. A debit above the free units aborts the transaction.
		a, ok, err := tx.balance(path)
		if err != nil {
			return "", err
		}
		if ok && a.Funded-a.Used-a.Allocated >= int64(units) {
			break
		}
		path = path[:strings.LastIndexByte(path, '/')]
	}
	return path, nil
}

// envelope is the path that the claim debits besides its prefixes, or empty.
func (c *claim) envelope() string {
	if c.Envelope != "" || c.envelopeKeys == (envelopeKeys{}) {
		return c.Envelope
	}
	return c.path(c.Token.TenantID)
}

// Include outstanding holds in Used. A late debit first consumes its own
// existing hold. It cannot borrow another reservation's held units.
func (c *claim) change(tx ledgerTx, release, debit uint64) error {
	if release > c.Used || c.Used-release > c.Cap || debit > c.Cap-(c.Used-release) {
		return refusedTokenCap
	}
	delta := int64(debit) - int64(release)
	if delta != 0 {
		paths := prefixes(c.Token)
		if path := c.envelope(); path != "" {
			paths = append(paths, path)
		}
		for _, path := range paths {
			if err := tx.adjust(path, delta); err != nil {
				return err
			}
		}
	}
	c.Used = c.Used - release + debit
	return tx.write("claim", c.Token.JTI, c, time.Unix(c.Token.Expires, 0).Add(retention), nil)
}

func fingerprint(m proto.Message) ([]byte, error) {
	raw, err := (proto.MarshalOptions{Deterministic: true}).Marshal(m)
	if err != nil {
		return nil, invalidReserve
	}
	sum := sha256.Sum256(raw)
	return sum[:], nil
}

func (b *bridge) Reserve(ctx context.Context, req *meshv1.ReserveRequest) (*meshv1.ReserveResponse, error) {
	p, err := b.auth.authenticate(ctx)
	if err != nil {
		return nil, err
	}
	if !p.spends() {
		return nil, denied
	}
	if !opaque(req.GetRequestId()) || !opaque(req.HolderId) || (req.Jti != nil && !opaque(*req.Jti)) || !validSubjects(req.Subjects) ||
		req.UnitKind != cash || !modelName.MatchString(req.CostBasis.GetModel()) || ipv4Like.MatchString(req.CostBasis.Model) ||
		req.MinUnits == 0 || req.MinUnits > req.RequestedUnits || req.RequestedUnits > math.MaxInt64 ||
		req.TtlSeconds == 0 || (req.Jti == nil && req.JtiCap != nil) || (req.BucketPct != nil && (req.GetBucketPct() == 0 || req.GetBucketPct() > 25)) {
		return nil, invalidReserve
	}
	if !p.owns(req.HolderId) {
		return nil, denied
	}
	token, err := b.authenticate(ctx)
	if err != nil {
		return nil, err
	}
	if len(token.Limits) != 1 || token.Limits[0].Kind != cash {
		return nil, status.Error(codes.Unimplemented, "FACT-12 requires a single provider cash limit")
	}
	if req.Jti != nil && req.GetJti() != token.JTI || !matches(req.Subjects, token.Subjects) {
		return nil, denied
	}
	cap := token.Limits[0].Max
	if req.JtiCap != nil {
		if req.GetJtiCap() == 0 || req.GetJtiCap() > cap {
			return nil, denied
		}
		cap = req.GetJtiCap()
	}
	if cap > math.MaxInt64 {
		return nil, invalidReserve
	}
	actor, err := identity(token, b.defaultAtespace)
	if err != nil {
		return nil, err
	}
	user, err := b.accountUser(token, actor.Atespace)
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
	fp.TtlSeconds = 0
	hash, err := fingerprint(fp)
	if err != nil {
		return nil, err
	}
	basis, err := fingerprint(req.CostBasis)
	if err != nil {
		return nil, err
	}

	var result *meshv1.ReserveResponse
	err = b.store.update(ctx, func(tx ledgerTx) error {
		if b.invalid(token) {
			return status.Error(codes.Unauthenticated, "expired or revoked charge token")
		}
		var c claim
		found, err := tx.read("claim", token.JTI, &c)
		if err != nil {
			return err
		}
		if !found {
			c = claim{Token: token, Holder: req.HolderId, Hash: req.RequestHash, Basis: basis, Cap: cap, ExplicitCap: req.JtiCap != nil}
		} else if c.Holder != req.HolderId || !bytes.Equal(c.Hash, req.RequestHash) || !bytes.Equal(c.Basis, basis) ||
			!reflect.DeepEqual(c.Token, token) || c.Cap != cap || c.ExplicitCap != (req.JtiCap != nil) {
			return conflict
		}
		var old replay
		exists, err := tx.read("request", req.RequestId, &old)
		if err != nil {
			return err
		}
		if exists {
			if old.JTI != token.JTI || !bytes.Equal(old.Fingerprint, hash) {
				return conflict
			}
			result = old.Original
			return nil
		}
		// One FACT-12 slot covers one provider call, even when the broker
		// asks for a larger bucket. Never let a second attempt use this slot.
		grant := req.MinUnits
		if user != "" {
			if ok, err := tx.ensureUserAccount(token.TenantID, actor.Atespace, user); err != nil {
				return err
			} else if !ok {
				// The atespace has no account or no default budget, so each of
				// its users gets this answer.
				return refusedBudget
			}
		}
		rid := rand.Text()
		if user == "" {
			turnID, err := tx.reserve(rid, actor, provider, req.CostBasis.Model, int64(grant), req.Incurred)
			if err != nil {
				return err
			}
			// Only a verified FACT-12 grant can add this debit. Keep the signed
			// subjects intact for replay and usage verification.
			keys, err := grantEnvelope(turnID, token)
			if err != nil {
				return err
			}
			switch {
			case !req.Incurred:
				next := claim{Token: token, envelopeKeys: keys}
				if keys.Replay != "" {
					next.Envelope = keys.path(token.TenantID)
				}
				if found && c.envelope() != next.envelope() {
					return conflict
				}
				c.envelopeKeys, c.Envelope = next.envelopeKeys, next.Envelope
			case !found:
				if c.Envelope, err = payer(tx, token.TenantID, keys, grant); err != nil {
					return err
				}
			}
		}
		if err := c.change(tx, 0, grant); err != nil {
			return err
		}
		if b.invalid(token) {
			return status.Error(codes.Unauthenticated, "expired or revoked charge token")
		}
		r := reservation{Token: token, Holder: req.HolderId, Model: req.CostBasis.Model, Epoch: 1, TTL: time.Duration(req.TtlSeconds) * time.Second, AccountOnly: user != ""}
		r.renew(b.now())
		result = &meshv1.ReserveResponse{ReservationId: rid, FencingEpoch: r.Epoch, GrantedUnits: grant, ExpiresAt: timestamppb.New(r.Expires)}
		r.Original = result
		if err := r.save(tx); err != nil {
			return err
		}
		return tx.write("request", req.RequestId, replay{token.JTI, hash, result}, r.retain(), nil)
	})
	if refused := refusal(""); errors.As(err, &refused) {
		slog.WarnContext(ctx, "meter refused a reservation", "reason", string(refused), "incurred", req.Incurred,
			"atespace", actor.Atespace, "actor_uid", actor.ActorUID, "units", req.MinUnits)
	}
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (b *bridge) invalid(c *chargeClaims) bool {
	return b.now().Unix() >= c.Expires || b.verifier.invalidated(c.JTI)
}

func (r *reservation) renew(now time.Time) {
	r.Expires = now.Add(r.TTL)
	if end := time.Unix(r.Token.Expires, 0); end.Before(r.Expires) {
		r.Expires = end
	}
}

func (r *reservation) retain() time.Time { return time.Unix(r.Token.Expires, 0).Add(retention) }

func (r *reservation) save(tx ledgerTx) error {
	var lease *time.Time
	if !r.Final {
		lease = &r.Expires
	}
	return tx.write("reservation", r.Original.ReservationId, r, r.retain(), lease)
}

func (r *reservation) ack() *meshv1.SettleResponse {
	return &meshv1.SettleResponse{SettleSeq: r.Seq, AuthorizedThroughUnits: r.Authorized, ExpiresAt: timestamppb.New(r.Expires), Final: r.Final}
}

func (r *reservation) finish(tx ledgerTx, uncertain bool) error {
	if !r.AccountOnly {
		if err := tx.settle(r.Original.ReservationId, int64(r.Spent), uncertain); err != nil {
			return err
		}
	}
	r.Final, r.Uncertain = true, uncertain
	return nil
}

func (r *reservation) expire(tx ledgerTx) error {
	// A registered call holds exactly one full grant until it resolves.
	// Before dispatch or after resolution, only confirmed spend remains.
	if !r.Unresolved {
		var c claim
		if ok, err := tx.read("claim", r.Token.JTI, &c); err != nil {
			return err
		} else if !ok {
			return unavailable
		}
		if err := c.change(tx, r.Original.GrantedUnits, r.Spent); err != nil {
			return err
		}
	}
	r.Epoch++
	if err := r.finish(tx, r.Unresolved); err != nil {
		return err
	}
	return r.save(tx)
}

// refill has its own transaction and only logs a failure. The migration that
// adds the refill function can land after this binary, and that must not stop
// the start or the refund of expired leases.
func (b *bridge) refill(ctx context.Context, now time.Time) {
	day := func(t time.Time) time.Time { return t.UTC().Truncate(24 * time.Hour) }
	if now.Sub(b.refillTried) < refillEvery && day(now).Equal(day(b.refillTried)) {
		return
	}
	b.refillTried = now
	var n int
	err := b.store.update(ctx, func(tx ledgerTx) error {
		var err error
		n, err = tx.refill(now)
		return err
	})
	if err != nil {
		slog.WarnContext(ctx, "meter budget refill pending", "error", err)
		return
	}
	b.metrics.refills.Add(float64(n))
}

func (b *bridge) sweep(ctx context.Context) error {
	now := b.now()
	b.verifier.prune(now)
	b.refill(ctx, now)
	return b.store.update(ctx, func(tx ledgerTx) error {
		ids, err := tx.due(now)
		if err != nil {
			return err
		}
		for _, id := range ids {
			var r reservation
			ok, err := tx.read("reservation", id, &r)
			if err != nil {
				return err
			}
			if ok && !r.Final && !now.Before(r.Expires) {
				if err := r.expire(tx); err != nil {
					return err
				}
			}
		}
		// A long outage can leave more expired leases than one sweep
		// can close. Keep their claims until all refunds are committed.
		if len(ids) >= expiryBatch {
			return nil
		}
		return tx.prune(now)
	})
}

func (b *bridge) Settle(ctx context.Context, q *meshv1.SettleRequest) (*meshv1.SettleResponse, error) {
	caller, err := b.auth.authenticate(ctx)
	if err != nil {
		return nil, err
	}
	if !caller.spends() {
		return nil, denied
	}
	if !opaque(q.GetReservationId()) {
		return nil, badCounters
	}
	var ack *meshv1.SettleResponse
	var events []UsageEnvelope
	var replyErr error
	err = b.store.update(ctx, func(tx ledgerTx) error {
		var r reservation
		ok, err := tx.read("reservation", q.ReservationId, &r)
		if err != nil {
			return err
		}
		if !ok {
			return status.Error(codes.NotFound, "unknown reservation")
		}
		if !caller.owns(r.Holder) && !(caller.role == "recovery" && q.Final) {
			return denied
		}
		if !r.Final && (!b.now().Before(r.Expires) || b.invalid(r.Token)) {
			if err := r.expire(tx); err != nil {
				return err
			}
		}
		if q.FencingEpoch != r.Original.FencingEpoch {
			return fenced
		}
		if q.FencingEpoch < r.Epoch {
			replyErr = status.Error(codes.FailedPrecondition, "fenced: reservation expired")
		}
		// Outbox recovery can replay a committed final with a higher sequence
		// when the broker lost the acknowledgement.
		payload := proto.CloneOf(q)
		payload.SettleSeq = 0
		hash, err := fingerprint(payload)
		if err != nil {
			return badCounters
		}
		same := bytes.Equal(hash, r.LastSettlement)
		if r.Final && q.Final && same && q.SettleSeq > r.Seq {
			r.Seq = q.SettleSeq
			ack = r.ack()
			return r.save(tx)
		}
		if q.SettleSeq <= r.Seq && r.Seq != 0 && !same && (q.SettleSeq == r.Seq || len(q.UsageEvents) > 0) {
			return conflict
		}
		if q.SettleSeq <= r.Seq && r.Seq != 0 {
			ack = r.ack()
			return nil
		}
		if r.Final && len(q.UsageEvents) == 0 {
			ack = r.ack()
			if q.SpentUnits != r.Spent || q.AuthorizedThroughUnits != r.Authorized || len(q.UnresolvedAttemptIds) > 0 && (len(q.UnresolvedAttemptIds) != 1 || !r.Unresolved || q.UnresolvedAttemptIds[0] != r.Attempt) {
				replyErr = badCounters
			}
			return nil
		}
		var c claim
		ok, err = tx.read("claim", r.Token.JTI, &c)
		if err != nil {
			return err
		}
		if !ok {
			return unavailable
		}
		if err := r.apply(tx, q, &c, b.now()); err != nil {
			return err
		}
		r.LastSettlement = hash
		events, err = b.record(tx, caller, q.UsageEvents, &r)
		if err != nil {
			return err
		}
		ack = r.ack()
		return r.save(tx)
	})
	if err != nil {
		return nil, err
	}
	b.metrics.countTokens(events)
	b.deliverUsage(ctx, events)
	if replyErr != nil {
		return nil, replyErr
	}
	return ack, nil
}

// Dispatch requires a prior non-final registration. An attempt is immutable
// for the lifetime of this one-call reservation, including after fencing.
func (r *reservation) apply(tx ledgerTx, q *meshv1.SettleRequest, c *claim, now time.Time) error {
	if q.SettleSeq == 0 || q.SpentUnits < r.Spent || q.SpentUnits > q.AuthorizedThroughUnits ||
		q.AuthorizedThroughUnits < r.Authorized || q.AuthorizedThroughUnits > r.Original.GrantedUnits ||
		len(q.UnresolvedAttemptIds) > 1 || len(q.UsageEvents) > 1 {
		return badCounters
	}
	open := len(q.UnresolvedAttemptIds) == 1
	if len(q.UnresolvedWorstCaseUnits) > 0 {
		if !open || len(q.UnresolvedWorstCaseUnits) != 1 || q.UnresolvedWorstCaseUnits[q.UnresolvedAttemptIds[0]] != r.Original.GrantedUnits {
			return badCounters
		}
	}
	if open {
		id := q.UnresolvedAttemptIds[0]
		if !opaque(id) || q.SpentUnits != 0 || len(q.UsageEvents) != 0 || q.AuthorizedThroughUnits != r.Original.GrantedUnits ||
			(r.Attempt != "" && (!r.Unresolved || r.Attempt != id)) || r.Final {
			return badCounters
		}
		if r.Attempt == "" {
			if q.Final {
				return badCounters
			}
			var owner string
			if ok, err := tx.read("attempt", id, &owner); err != nil {
				return err
			} else if ok {
				return conflict
			}
			if err := tx.write("attempt", id, q.ReservationId, r.retain(), nil); err != nil {
				return err
			}
			r.Attempt = id
		}
	} else {
		if q.AuthorizedThroughUnits != r.Authorized {
			return badCounters
		}
		if len(q.UsageEvents) > 0 {
			e := q.UsageEvents[0]
			if !r.Unresolved || e.GetAttemptId() != r.Attempt || e.GetTokens() == nil {
				return badCounters
			}
		} else if r.Unresolved || q.SpentUnits != r.Spent {
			return badCounters
		}
	}
	delta := q.SpentUnits - r.Spent
	if c.Spent > c.Cap || delta > c.Cap-c.Spent {
		return refusedTokenCap
	}
	c.Spent += delta
	r.Seq, r.Spent, r.Authorized, r.Unresolved = q.SettleSeq, q.SpentUnits, q.AuthorizedThroughUnits, open
	if r.Final {
		// An uncertain FACT-12 row retains the full estimate until reconciliation.
		// Charge the delta against that hold, never against a new grant.
		if !r.Uncertain || len(q.UsageEvents) != 1 {
			return badCounters
		}
		return c.change(tx, r.Original.GrantedUnits, r.Spent)
	} else if q.Final {
		if err := r.finish(tx, open); err != nil {
			return err
		}
		if !open {
			return c.change(tx, r.Original.GrantedUnits, r.Spent)
		}
	} else {
		r.renew(now)
	}
	return c.change(tx, 0, 0)
}

type eventRecord struct {
	Hash  []byte
	Event UsageEnvelope
}

// infraRollup holds the cumulative maxima of one activation. The samples can
// arrive late or out of order.
type infraRollup struct {
	CPUMs, MemoryMiBSec, WallSec, EgressBytes uint64
	// SnapshotMiB is a gauge: the value of the sample with the highest WallSec.
	SnapshotMiB uint64
}

// rollupInfra raises the maxima of the activation and sets the deltas of item.
// The rollup is observability only. It debits no account (MESH-10).
func (b *bridge) rollupInfra(tx ledgerTx, item *UsageEnvelope, tenant string) error {
	activation := item.ActorUID + "/" + item.ActivationID
	// An opaque ID has no slash, so the two forms of the key cannot collide.
	key := activation
	if tenant != "" {
		key = tenant + "/" + activation
	}
	var prev infraRollup
	_, err := tx.read("infra", key, &prev)
	if err != nil {
		return err
	}
	if tenant == "" {
		// Older replicas kept only the CPU maximum without a tenant. Reconcile
		// against it only for unqualified events so a legacy record cannot cross
		// tenant boundaries, and check on every write in case an older replica
		// advances it during rollout.
		var legacyCPU uint64
		if _, err := tx.read("cpu", activation, &legacyCPU); err != nil {
			return err
		}
		prev.CPUMs = max(prev.CPUMs, legacyCPU)
	}
	sample := item.Infra
	next := infraRollup{
		CPUMs:        max(prev.CPUMs, sample.CpuMs),
		MemoryMiBSec: max(prev.MemoryMiBSec, sample.MemoryMibSec),
		WallSec:      max(prev.WallSec, sample.WallSec),
		EgressBytes:  max(prev.EgressBytes, sample.EgressBytes),
		SnapshotMiB:  prev.SnapshotMiB,
	}
	if sample.WallSec > prev.WallSec {
		next.SnapshotMiB = sample.SnapshotMib
	} else if sample.WallSec == prev.WallSec {
		next.SnapshotMiB = max(prev.SnapshotMiB, sample.SnapshotMib)
	}
	item.CPUDeltaMS = next.CPUMs - prev.CPUMs
	item.MemoryMiBSecDelta = next.MemoryMiBSec - prev.MemoryMiBSec
	item.WallSecDelta = next.WallSec - prev.WallSec
	item.EgressBytesDelta = next.EgressBytes - prev.EgressBytes
	retain := b.now().Add(infraRetention)
	if tenant == "" {
		// Dual-write the legacy unqualified CPU maximum in the same transaction
		// so older replicas do not double-count during a mixed-version rollout.
		if err := tx.write("cpu", activation, next.CPUMs, retain, nil); err != nil {
			return err
		}
	}
	return tx.write("infra", key, next, retain, nil)
}

func (b *bridge) record(tx ledgerTx, p principal, events []*meshv1.UsageEvent, r *reservation) ([]UsageEnvelope, error) {
	var out []UsageEnvelope
	retain := b.now().Add(retention)
	if r != nil && r.retain().After(retain) {
		retain = r.retain()
	}
	for _, e := range events {
		if !validEvent(e, r) {
			return nil, badUsage
		}
		if !p.emits(e, r != nil) {
			return nil, denied
		}
		hash, err := fingerprint(e)
		if err != nil {
			return nil, badUsage
		}
		var prev struct{ Hash []byte }
		if ok, err := tx.read("event", e.UsageEventId, &prev); err != nil {
			return nil, err
		} else if ok {
			if !bytes.Equal(prev.Hash, hash) {
				return nil, conflict
			}
			continue
		}
		item := UsageEnvelope{
			UsageEventID: e.UsageEventId, AttemptID: e.AttemptId, Subjects: e.Subjects,
			SessionID: e.SessionId, TraceID: e.TraceId, ActorUID: e.ActorUid, ActivationID: e.ActivationId,
			Turn: e.GetTurn(), Tokens: e.GetTokens(), Infra: e.GetInfra(),
		}
		switch {
		case item.Turn != nil:
			item.Kind = "turn"
		case item.Tokens != nil:
			item.Kind = "tokens"
		case item.Infra != nil:
			item.Kind = "infra"
			tenant, _ := eventTenant(e) // validEvent refused two tenants
			if err := b.rollupInfra(tx, &item, tenant); err != nil {
				return nil, err
			}
		}
		if err := tx.write("event", e.UsageEventId, eventRecord{hash, item}, retain, nil); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func (b *bridge) EmitUsage(ctx context.Context, req *meshv1.EmitUsageRequest) (*meshv1.EmitUsageResponse, error) {
	caller, err := b.auth.authenticate(ctx)
	if err != nil {
		return nil, err
	}
	var out []UsageEnvelope
	err = b.store.update(ctx, func(tx ledgerTx) error {
		var err error
		out, err = b.record(tx, caller, req.GetUsageEvents(), nil)
		return err
	})
	if err != nil {
		return nil, err
	}
	b.metrics.countTokens(out)
	b.metrics.countInfra(out)
	b.deliverUsage(ctx, out)
	return &meshv1.EmitUsageResponse{}, nil
}

// The RPC acknowledges the durable ledger transaction. A sink outage leaves
// events available for the next worker pass, without reapplying debits.
func (b *bridge) deliverUsage(ctx context.Context, events []UsageEnvelope) {
	for _, e := range events {
		if _, err := b.store.deliver(ctx, e.UsageEventID, b.sink); err != nil {
			slog.WarnContext(ctx, "meter usage delivery pending")
			return
		}
	}
}

// ReplayPendingUsage drains a bounded batch without holding the ledger lock.
func (b *bridge) ReplayPendingUsage(ctx context.Context) error {
	for range 64 {
		delivered, err := b.store.deliver(ctx, "", b.sink)
		if err != nil || !delivered {
			return err
		}
	}
	return nil
}
