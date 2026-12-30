// invariant: FACT-12
package main

// Seeded stateful tests for the homelab spend ledger (MESH-10). The contract
// has one side: the bridge may refuse a call that the model permits, but it
// must not grant units, charge usage or release a hold that the model does not
// permit.
//
// bridge.go differs on purpose from adapters/meter/ledger.go:
//
//   - A grant is exactly MinUnits. There are no buckets, strategies, postpaid
//     accounts or outstanding caps.
//   - A reservation covers one provider call, thus one attempt and one usage
//     event. An open attempt holds the full grant. A worst case, if present,
//     must equal the grant.
//   - The only unit is provider_cash_exposure.
//   - Each token claim comes from a signed charge JWT. The token expiry limits
//     the lease, and an expired or revoked token closes it.
//   - A call in an accountOnly atespace debits the accounts of its tenant,
//     atespace and user, and has no FACT-12 row. All other calls also need a
//     FACT-12 turn grant.
//   - An account with a daily budget gets a refill once per UTC day, and the
//     records go away one day after their token expires.
//
// Reproduce one failure with MESH_BRIDGE_FUZZ_SEED=<seed> and
// MESH_BRIDGE_FUZZ_SEEDS=1.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	meshv1 "github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/pgtest"
	"github.com/lib/pq"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const (
	bridgeCommands = 70
	zoneScope      = "tenant=t1/zone=coder"
)

// The verifier compares the token expiry with the wall clock. A start in the
// far future keeps every token valid there, so only the test clock counts.
var bridgeStart = time.Date(2040, 1, 1, 0, 0, 0, 123456000, time.UTC)

func bridgeFuzzEnv(t *testing.T, name string, fallback uint64) uint64 {
	t.Helper()
	raw := os.Getenv(name)
	if raw == "" {
		return fallback
	}
	n, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return n
}

// shrink removes ever smaller chunks while the remaining commands still fail.
// The result is minimal: without any one command, the failure disappears.
func shrink[T any](cmds []T, limit time.Duration, fails func([]T) bool) []T {
	deadline := time.Now().Add(limit)
	for size := (len(cmds) + 1) / 2; size > 0; {
		removed := false
		for i := 0; i < len(cmds) && time.Now().Before(deadline); {
			less := slices.Concat(cmds[:i], cmds[min(i+size, len(cmds)):])
			if fails(less) {
				cmds, removed = less, true
			} else {
				i += size
			}
		}
		if !removed || time.Now().After(deadline) {
			size /= 2
		}
	}
	return cmds
}

type bridgeOp string

const (
	doReserve       bridgeOp = "reserve"
	doReplayReserve bridgeOp = "replay-reserve"
	doRegister      bridgeOp = "register"
	doComplete      bridgeOp = "complete"
	doCloseUnused   bridgeOp = "close-unused"
	doCloseOpen     bridgeOp = "close-open"
	doLate          bridgeOp = "late-usage"
	doReplaySettle  bridgeOp = "replay-settle"
	doBadSettle     bridgeOp = "bad-settle"
	doClock         bridgeOp = "clock"
	doSweep         bridgeOp = "sweep"
	doRevoke        bridgeOp = "revoke"
)

var bridgeOps = []struct {
	op     bridgeOp
	weight int
}{
	{doReserve, 28},
	{doReplayReserve, 7},
	{doRegister, 19},
	{doComplete, 11},
	{doCloseUnused, 5},
	{doCloseOpen, 5},
	{doLate, 10},
	{doReplaySettle, 8},
	{doBadSettle, 6},
	{doClock, 9},
	{doSweep, 8},
	{doRevoke, 1},
}

// A command has its own seed and takes its details from the model state when
// it runs. The commands that remain after a removal thus stay meaningful.
type bridgeCmd struct {
	Op   bridgeOp
	Seed uint64
}

type bridgeAccount struct{ funded, daily int64 }

type bridgeToken struct {
	user, atespace string // both empty for the factory zone
	life           time.Duration
	max            uint64
}

type bridgeConfig struct {
	start      time.Time
	tokens     []bridgeToken
	accounts   map[string]bridgeAccount
	userBudget int64
	calls      int // FACT-12 concurrency, zero without a limit
}

func (c bridgeToken) claims(i int, start time.Time) chargeClaims {
	out := testClaims()
	out.JTI, out.Expires = fmt.Sprint("j", i), start.Add(c.life).Unix()
	out.Limits = []chargeLimit{{cash, c.max}}
	if c.atespace != "" {
		out.Subjects = []chargeSubject{{"tenant", "t1"}, {"atespace", c.atespace}}
		if c.user != "" {
			out.Subjects = append(out.Subjects, chargeSubject{"user", c.user})
		}
		out.Subjects = append(out.Subjects, chargeSubject{"actor", "worker"}, chargeSubject{"actor_uid", "uid1"})
	}
	return out
}

func generateBridge(seed uint64) (bridgeConfig, []bridgeCmd) {
	rng := rand.New(rand.NewPCG(seed, 12))
	budget := func(least, spread int64) bridgeAccount {
		a := bridgeAccount{funded: least + rng.Int64N(spread)}
		if rng.IntN(3) != 0 {
			a.daily = 1 + rng.Int64N(a.funded)
		}
		return a
	}
	cfg := bridgeConfig{
		start:      bridgeStart.Add(12 * time.Hour),
		userBudget: 30 + rng.Int64N(120),
		calls:      []int{0, 0, 3, 5}[rng.IntN(4)],
		accounts: map[string]bridgeAccount{
			"tenant=t1": budget(250, 800),
			zoneScope:   budget(80, 400),
			appScope:    budget(80, 400),
		},
	}
	if rng.IntN(2) == 0 {
		cfg.start = bridgeStart.Add(24*time.Hour - time.Minute) // Leases cross the UTC day.
	}
	if rng.IntN(12) == 0 {
		cfg.userBudget = 0
	}
	for _, scope := range [][2]string{{"", ""}, {"", ""}, {"ada", "apps"}, {"ada", "apps"}, {"bob", "apps"}, {"", "apps"}} {
		token := bridgeToken{user: scope[0], atespace: scope[1], max: 20 + rng.Uint64N(180)}
		token.life = time.Duration(60+rng.IntN(600)) * time.Second
		if rng.IntN(5) < 2 {
			token.life = 72 * time.Hour
		}
		cfg.tokens = append(cfg.tokens, token)
	}
	total := 0
	for _, o := range bridgeOps {
		total += o.weight
	}
	cmds := make([]bridgeCmd, bridgeCommands)
	for i := range cmds {
		n := rng.IntN(total)
		for _, o := range bridgeOps {
			if n -= o.weight; n < 0 {
				cmds[i] = bridgeCmd{o.op, rng.Uint64()}
				break
			}
		}
	}
	return cfg, cmds
}

type modelAccount struct {
	funded, daily int64
	refilled      time.Time
}

type modelToken struct {
	claims  chargeClaims
	paths   []string
	scope   string // the atespace of the turn grant, or empty for accountOnly
	revoked bool
	// The first grant fixes these values. Nil until then, and after retention.
	first *meshv1.ReserveRequest
	cap   uint64
}

func (t *modelToken) expired(now time.Time) bool { return now.Unix() >= t.claims.Expires }

type modelCall struct {
	id        string
	token     *modelToken
	req       *meshv1.ReserveRequest
	resp      *meshv1.ReserveResponse
	ttl       time.Duration
	expires   time.Time
	grant     uint64
	hold      uint64 // the units that the accounts and the claim still hold
	spent     uint64
	auth      uint64
	seq       uint64
	epoch     uint64
	attempt   string
	open      bool
	final     bool
	uncertain bool
	closed    uint64 // the spend that the FACT-12 close reported
	last      *meshv1.SettleRequest
	pruned    bool
}

func (r *modelCall) due(now time.Time) bool { return !r.final && !now.Before(r.expires) }

func (r *modelCall) renew(now time.Time) {
	r.expires = now.Add(r.ttl)
	if end := time.Unix(r.token.claims.Expires, 0); end.Before(r.expires) {
		r.expires = end
	}
}

type bridgeModel struct {
	cfg      bridgeConfig
	accounts map[string]*modelAccount
	tokens   []*modelToken
	calls    []*modelCall
	events   map[string]bool
	ids      int
}

func newBridgeModel(cfg bridgeConfig) *bridgeModel {
	m := &bridgeModel{cfg: cfg, accounts: make(map[string]*modelAccount), events: make(map[string]bool)}
	for path, a := range cfg.accounts {
		m.accounts[path] = &modelAccount{a.funded, a.daily, cfg.start}
	}
	for i, token := range cfg.tokens {
		t := &modelToken{claims: token.claims(i, cfg.start), paths: []string{"tenant=t1", zoneScope}, scope: "coder"}
		if token.atespace != "" {
			t.paths, t.scope = []string{"tenant=t1", appScope}, token.atespace
		}
		if token.user != "" {
			t.paths, t.scope = append(t.paths, appScope+"/user="+token.user), ""
		}
		m.tokens = append(m.tokens, t)
	}
	return m
}

func (m *bridgeModel) next(prefix string) string {
	m.ids++
	return fmt.Sprint(prefix, m.ids)
}

func (m *bridgeModel) used(path string) (n int64) {
	for _, r := range m.calls {
		if slices.Contains(r.token.paths, path) {
			n += int64(r.hold)
		}
	}
	return n
}

func (m *bridgeModel) claimSums(t *modelToken) (used, spent uint64) {
	for _, r := range m.calls {
		if r.token == t && !r.pruned {
			used += r.hold
			spent += r.spent
		}
	}
	return used, spent
}

func (m *bridgeModel) find(requestID string) *modelCall {
	for _, r := range m.calls {
		if r.req.RequestId == requestID && !r.pruned {
			return r
		}
	}
	return nil
}

// free returns the units that the accounts of a token leave.
func (m *bridgeModel) free(t *modelToken) int64 {
	free := int64(math.MaxInt64)
	for _, path := range t.paths {
		a := m.accounts[path]
		if a == nil {
			// Only a user account can open by itself.
			if t.scope != "" || !strings.Contains(path, "/user=") {
				return 0
			}
			a = &modelAccount{funded: m.cfg.userBudget}
		}
		free = min(free, a.funded-m.used(path))
	}
	if t.scope == "" && m.cfg.userBudget == 0 {
		return 0
	}
	return free
}

func sameClaim(a, b *meshv1.ReserveRequest) bool {
	return a.HolderId == b.HolderId && bytes.Equal(a.RequestHash, b.RequestHash) && proto.Equal(a.CostBasis, b.CostBasis) &&
		(a.JtiCap == nil) == (b.JtiCap == nil) && a.GetJtiCap() == b.GetJtiCap()
}

func tokenCap(t *modelToken, q *meshv1.ReserveRequest) uint64 {
	if q.JtiCap != nil {
		return *q.JtiCap
	}
	return t.claims.Limits[0].Max
}

// permitGrant returns the reason that a new grant breaks the contract.
func (m *bridgeModel) permitGrant(t *modelToken, q *meshv1.ReserveRequest, grant uint64, now time.Time) error {
	if grant == 0 || grant != q.MinUnits || q.MinUnits > q.RequestedUnits {
		return fmt.Errorf("grant %d for a request of %d to %d", grant, q.MinUnits, q.RequestedUnits)
	}
	if t.revoked || t.expired(now) {
		return errors.New("grant for an expired or revoked token")
	}
	if m.find(q.RequestId) != nil {
		return errors.New("second grant for one request ID")
	}
	if q.JtiCap != nil && (*q.JtiCap == 0 || *q.JtiCap > t.claims.Limits[0].Max) {
		return errors.New("grant for a token cap above the signed limit")
	}
	if t.first != nil && !sameClaim(t.first, q) {
		return errors.New("grant for a conflicting token claim")
	}
	if free := m.free(t); free < 0 || grant > uint64(free) {
		return fmt.Errorf("grant %d overdraws accounts with %d left", grant, free)
	}
	limit := tokenCap(t, q)
	if used, _ := m.claimSums(t); used > limit || grant > limit-used {
		return fmt.Errorf("token cap: grant %d with %d of %d in use", grant, used, limit)
	}
	return nil
}

func (m *bridgeModel) addGrant(t *modelToken, q *meshv1.ReserveRequest, resp *meshv1.ReserveResponse, now time.Time) *modelCall {
	r := &modelCall{
		id: resp.ReservationId, token: t, req: proto.CloneOf(q), resp: resp, grant: resp.GrantedUnits,
		hold: resp.GrantedUnits, epoch: 1, ttl: time.Duration(q.TtlSeconds) * time.Second,
	}
	r.renew(now)
	m.calls = append(m.calls, r)
	for _, path := range t.paths {
		if m.accounts[path] == nil {
			m.accounts[path] = &modelAccount{m.cfg.userBudget, m.cfg.userBudget, now}
		}
	}
	if t.first == nil {
		t.first, t.cap = r.req, tokenCap(t, q)
	}
	return r
}

func (r *modelCall) close(uncertain bool) {
	r.final, r.uncertain, r.closed = true, uncertain, r.spent
	if !uncertain {
		r.hold = r.spent
	}
}

func (r *modelCall) expire() {
	r.epoch++
	r.close(r.open)
}

// settle applies a settlement that the ledger committed. An error means that
// the reference does not permit it.
func (m *bridgeModel) settle(r *modelCall, q *meshv1.SettleRequest, now time.Time) error {
	if q.FencingEpoch != 1 || q.SettleSeq <= r.seq || q.SpentUnits < r.spent || q.SpentUnits > q.AuthorizedThroughUnits ||
		q.AuthorizedThroughUnits < r.auth || q.AuthorizedThroughUnits > r.grant {
		return fmt.Errorf("invalid counters %v", q)
	}
	if len(q.UnresolvedAttemptIds) > 1 || len(q.UsageEvents) > 1 || len(q.UnresolvedAttemptIds)+len(q.UsageEvents) > 1 {
		return errors.New("more than one attempt or event")
	}
	for id, n := range q.UnresolvedWorstCaseUnits {
		if !slices.Contains(q.UnresolvedAttemptIds, id) || n != r.grant {
			return errors.New("worst case differs from the grant")
		}
	}
	wasFinal := r.final
	switch {
	case len(q.UnresolvedAttemptIds) == 1:
		id := q.UnresolvedAttemptIds[0]
		if wasFinal || q.SpentUnits != 0 || q.AuthorizedThroughUnits != r.grant {
			return errors.New("an attempt opened after the close or without the full grant")
		}
		if r.attempt == "" {
			if q.Final {
				return errors.New("a final settlement opened an attempt")
			}
			for _, other := range m.calls {
				if other.attempt == id && !other.pruned {
					return errors.New("one attempt opened for two reservations")
				}
			}
		} else if r.attempt != id || !r.open {
			return errors.New("second attempt for one reservation")
		}
		r.attempt, r.open = id, true
	case len(q.UsageEvents) == 1:
		if e := q.UsageEvents[0]; !r.open || e.AttemptId != r.attempt || q.AuthorizedThroughUnits != r.auth {
			return errors.New("usage for an attempt that is not open")
		}
		if wasFinal && !r.uncertain {
			return errors.New("late usage without a hold")
		}
		r.open = false
		m.events[q.UsageEvents[0].UsageEventId] = true
	default:
		if wasFinal || r.open || q.SpentUnits != r.spent || q.AuthorizedThroughUnits != r.auth {
			return errors.New("a settlement without usage changed the reservation")
		}
	}
	r.seq, r.spent, r.auth, r.last = q.SettleSeq, q.SpentUnits, q.AuthorizedThroughUnits, proto.CloneOf(q)
	switch {
	case wasFinal:
		r.hold = r.spent // Late usage converts the hold. It is not a new debit.
	case q.Final:
		r.close(r.open)
	default:
		r.renew(now)
	}
	return nil
}

func (m *bridgeModel) refill(now time.Time) (count int) {
	for path, a := range m.accounts {
		if m.refillDue(a, now) {
			a.funded, a.refilled = max(a.funded, m.used(path)+a.daily), now
			count++
		}
	}
	return count
}

func (m *bridgeModel) refillDue(a *modelAccount, now time.Time) bool {
	return a.daily > 0 && now.Truncate(24*time.Hour).After(a.refilled.Truncate(24*time.Hour))
}

func (m *bridgeModel) prune(now time.Time) (count int) {
	for _, r := range m.calls {
		// The accounts keep what the call spent after its records are gone.
		if !r.pruned && !now.Before(time.Unix(r.token.claims.Expires, 0).Add(retention)) {
			r.pruned = true
			r.token.first = nil
			count++
		}
	}
	return count
}

func samePayload(q, last *meshv1.SettleRequest) bool {
	if last == nil {
		return false
	}
	q = proto.CloneOf(q)
	q.SettleSeq = last.SettleSeq
	return proto.Equal(q, last)
}

type observedBridge struct {
	free   map[string]int64
	funded map[string]int64 // nil if the store does not keep it
	claims map[string]claim
	calls  map[string]reservation
}

func (o *observedBridge) add(kind, id string, body []byte) error {
	switch kind {
	case "claim":
		var c claim
		err := json.Unmarshal(body, &c)
		o.claims[id] = c
		return err
	case "reservation":
		var r reservation
		err := json.Unmarshal(body, &r)
		o.calls[id] = r
		return err
	}
	return nil
}

func (t *memoryTx) observe() (observedBridge, error) {
	o := observedBridge{free: maps.Clone(t.available), claims: make(map[string]claim), calls: make(map[string]reservation)}
	for key, rec := range t.records {
		kind, id, _ := strings.Cut(key, "/")
		if err := o.add(kind, id, rec.body); err != nil {
			return o, err
		}
	}
	return o, nil
}

func observeBridgeSQL(db *sql.DB) (observedBridge, error) {
	o := observedBridge{
		free: make(map[string]int64), funded: make(map[string]int64),
		claims: make(map[string]claim), calls: make(map[string]reservation),
	}
	rows, err := db.Query(`SELECT 'account',path,'{}',funded,used FROM factory_v2.mesh_meter_accounts WHERE path LIKE 'tenant=t1%'
 UNION ALL SELECT kind,id,body::text,0,0 FROM factory_v2.mesh_meter_records WHERE kind IN ('claim','reservation')`)
	if err != nil {
		return o, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, id string
		var body []byte
		var funded, used int64
		if err := rows.Scan(&kind, &id, &body, &funded, &used); err != nil {
			return o, err
		}
		if kind == "account" {
			o.free[id], o.funded[id] = funded-used, funded
		} else if err := o.add(kind, id, body); err != nil {
			return o, err
		}
	}
	return o, rows.Err()
}

// check asserts conservation on the stored rows. The limits come first, so an
// error names the broken limit and not only a different sum.
func (m *bridgeModel) check(o observedBridge) error {
	for path, a := range m.accounts {
		free, ok := o.free[path]
		used := m.used(path)
		if !ok || used < 0 || used > a.funded || free < 0 || free > a.funded {
			return fmt.Errorf("account %s: %d free, holds of %d, funded %d", path, free, used, a.funded)
		}
		if free != a.funded-used {
			return fmt.Errorf("account %s: %d free, want %d of %d", path, free, a.funded-used, a.funded)
		}
		if o.funded != nil && o.funded[path] != a.funded {
			return fmt.Errorf("account %s: funded %d, want %d", path, o.funded[path], a.funded)
		}
	}
	if len(o.free) != len(m.accounts) {
		return fmt.Errorf("accounts %v, want %d", o.free, len(m.accounts))
	}
	claims := 0
	for _, t := range m.tokens {
		if t.first == nil {
			continue
		}
		claims++
		c, ok := o.claims[t.claims.JTI]
		used, spent := m.claimSums(t)
		if !ok || c.Cap != t.cap {
			return fmt.Errorf("claim %s: cap %d, want %d", t.claims.JTI, c.Cap, t.cap)
		}
		if max(c.Used, used) > c.Cap || c.Spent > c.Used {
			return fmt.Errorf("token cap: %s has spent %d, used %d and holds of %d, cap %d", t.claims.JTI, c.Spent, c.Used, used, c.Cap)
		}
		if c.Used != used || c.Spent != spent {
			return fmt.Errorf("claim %s: used %d spent %d, want %d and %d", t.claims.JTI, c.Used, c.Spent, used, spent)
		}
	}
	if len(o.claims) != claims {
		return fmt.Errorf("%d claims, want %d", len(o.claims), claims)
	}
	calls := 0
	for _, r := range m.calls {
		if r.spent > r.hold || r.hold > r.grant {
			return fmt.Errorf("%s: spent %d, hold %d, grant %d", r.req.RequestId, r.spent, r.hold, r.grant)
		}
		if r.pruned {
			continue
		}
		calls++
		got, ok := o.calls[r.id]
		if !ok || got.Epoch != r.epoch || got.Seq != r.seq || got.Spent != r.spent || got.Authorized != r.auth || got.Attempt != r.attempt ||
			got.Unresolved != r.open || got.Final != r.final || got.Uncertain != r.uncertain || got.AccountOnly != (r.token.scope == "") ||
			!got.Expires.Equal(r.expires) || got.Original.GetGrantedUnits() != r.grant {
			return fmt.Errorf("%s = %+v, want %+v", r.req.RequestId, got, *r)
		}
	}
	if len(o.calls) != calls {
		return fmt.Errorf("%d reservations, want %d", len(o.calls), calls)
	}
	return nil
}

type bridgeCall struct {
	op      bridgeOp
	token   int
	reserve *meshv1.ReserveRequest
	call    *modelCall
	settle  *meshv1.SettleRequest
	advance time.Duration
	fault   string
}

func (c *bridgeCall) String() string {
	out := string(c.op)
	switch {
	case c.reserve != nil:
		out += fmt.Sprintf(" token %d {%v}", c.token, c.reserve)
	case c.settle != nil:
		out += fmt.Sprintf(" %s {%v}", c.call.req.RequestId, c.settle)
	case c.op == doClock:
		out += fmt.Sprintf(" +%v", c.advance)
	case c.op == doRevoke:
		out += fmt.Sprintf(" token %d", c.token)
	}
	if c.fault != "" {
		out += " with fault " + c.fault
	}
	return out
}

func (m *bridgeModel) pick(rng *rand.Rand, ok func(*modelCall) bool) *modelCall {
	var found []*modelCall
	for _, r := range m.calls {
		if !r.pruned && ok(r) {
			found = append(found, r)
		}
	}
	if len(found) == 0 {
		return nil
	}
	return found[rng.IntN(len(found))]
}

func (t *modelToken) subjects() (out []*meshv1.Subject) {
	for _, s := range t.claims.Subjects {
		out = append(out, &meshv1.Subject{Kind: s.Kind, Id: s.ID})
	}
	return out
}

func (r *modelCall) next(rng *rand.Rand) *meshv1.SettleRequest {
	return &meshv1.SettleRequest{
		FencingEpoch: 1, SettleSeq: r.seq + 1 + rng.Uint64N(2),
		SpentUnits: r.spent, AuthorizedThroughUnits: r.auth,
	}
}

func (r *modelCall) register(rng *rand.Rand, id string) *meshv1.SettleRequest {
	q := r.next(rng)
	q.AuthorizedThroughUnits, q.UnresolvedAttemptIds = r.grant, []string{id}
	if rng.IntN(2) == 0 {
		q.UnresolvedWorstCaseUnits = map[string]uint64{id: r.grant}
	}
	return q
}

func (r *modelCall) usage(rng *rand.Rand, id string) *meshv1.SettleRequest {
	q := r.next(rng)
	q.SpentUnits = rng.Uint64N(r.grant + 1)
	e := tokens(id)
	e.AttemptId, e.Subjects = r.attempt, r.token.subjects()
	q.UsageEvents = []*meshv1.UsageEvent{e}
	return q
}

// resolve chooses the details of a command. It returns nil if the command has
// no target in this state.
func (m *bridgeModel) resolve(cmd bridgeCmd, now time.Time) *bridgeCall {
	rng := rand.New(rand.NewPCG(cmd.Seed, 0))
	call := &bridgeCall{op: cmd.Op}
	target := func(ok func(*modelCall) bool) bool {
		call.call = m.pick(rng, ok)
		return call.call != nil
	}
	any := func(*modelCall) bool { return true }
	fault := rng.IntN(12) == 0
	if fault {
		call.fault = "settle"
	}
	switch cmd.Op {
	case doReserve:
		call.token = rng.IntN(len(m.tokens))
		call.reserve = m.resolveReserve(rng, m.tokens[call.token])
		if fault {
			call.fault = []string{"reserve", "deny"}[rng.IntN(2)]
		}
	case doReplayReserve:
		if !target(any) {
			return nil
		}
		call.token = slices.Index(m.tokens, call.call.token)
		q := proto.CloneOf(call.call.req)
		call.reserve = q
		switch rng.IntN(7) {
		case 0:
			q.TtlSeconds++ // Not part of the request identity.
		case 1:
			q.HolderId = "other"
		case 2:
			q.RequestedUnits++
		case 3: // The same request ID for another token.
			call.token = (call.token + 1) % len(m.tokens)
			q.Jti, q.JtiCap = proto.String(m.tokens[call.token].claims.JTI), nil
			q.Subjects = m.tokens[call.token].subjects()
			if first := m.tokens[call.token].first; first != nil {
				q.HolderId, q.RequestHash, q.CostBasis, q.JtiCap = first.HolderId, first.RequestHash, first.CostBasis, first.JtiCap
				call.reserve = proto.CloneOf(q)
			}
		}
	case doRegister:
		if !target(func(r *modelCall) bool { return !r.final && r.attempt == "" }) &&
			!target(func(r *modelCall) bool { return !r.final && r.open }) {
			return nil
		}
		id := call.call.attempt
		if id == "" {
			id = m.next("a")
		}
		call.settle = call.call.register(rng, id)
	case doComplete:
		if !target(func(r *modelCall) bool { return !r.final && r.open }) {
			return nil
		}
		call.settle = call.call.usage(rng, m.next("e"))
		call.settle.Final = rng.IntN(4) != 0
	case doCloseUnused:
		if !target(func(r *modelCall) bool { return !r.final && !r.open }) {
			return nil
		}
		call.settle = call.call.next(rng)
		call.settle.Final = true
	case doCloseOpen:
		if !target(func(r *modelCall) bool { return !r.final && r.open }) {
			return nil
		}
		call.settle = call.call.register(rng, call.call.attempt)
		call.settle.Final = true
	case doLate:
		if !target(func(r *modelCall) bool { return r.open && (r.final || r.due(now)) }) {
			return nil
		}
		call.settle = call.call.usage(rng, m.next("e"))
		call.settle.Final = rng.IntN(3) != 0
	case doReplaySettle:
		if !target(func(r *modelCall) bool { return r.last != nil }) {
			return nil
		}
		call.settle = proto.CloneOf(call.call.last)
		call.settle.SettleSeq += []uint64{0, 0, 1, 3}[rng.IntN(4)]
	case doBadSettle:
		if !target(any) {
			return nil
		}
		r := call.call
		q := r.next(rng)
		if r.open || r.uncertain {
			q = r.usage(rng, m.next("e"))
		} else if r.attempt == "" {
			q = r.register(rng, m.next("a"))
		}
		q.Final = rng.IntN(2) == 0
		call.settle = q
		switch rng.IntN(10) {
		case 0:
			q.SpentUnits, q.AuthorizedThroughUnits = r.grant+1, r.grant+1
		case 1:
			q.SpentUnits = q.AuthorizedThroughUnits + 1
		case 2:
			q.FencingEpoch = 2
		case 3:
			q.SettleSeq = rng.Uint64N(r.seq + 1)
		case 4: // The attempt of another reservation.
			if other := m.pick(rng, func(o *modelCall) bool { return o != r && o.attempt != "" }); other != nil {
				q.UsageEvents, q.SpentUnits, q.AuthorizedThroughUnits = nil, 0, r.grant
				q.UnresolvedAttemptIds, q.Final = []string{other.attempt}, false
			}
		case 5:
			q.UsageEvents, q.UnresolvedAttemptIds, q.UnresolvedWorstCaseUnits = nil, []string{"x", "y"}, nil
		case 6:
			q.UnresolvedAttemptIds = []string{"forged"}
			q.UnresolvedWorstCaseUnits = map[string]uint64{"forged": r.grant + 1}
		case 7:
			for _, e := range q.UsageEvents {
				e.AttemptId = "forged"
			}
		case 8: // A usage event ID that another call already used.
			other := m.pick(rng, func(o *modelCall) bool { return o != r && len(o.last.GetUsageEvents()) > 0 })
			if other != nil && len(q.UsageEvents) > 0 {
				q.UsageEvents[0].UsageEventId = other.last.UsageEvents[0].UsageEventId
			}
		case 9:
			q.SpentUnits, q.UsageEvents = q.AuthorizedThroughUnits, nil
		}
	case doClock:
		midnight := now.Truncate(24 * time.Hour).Add(24*time.Hour + time.Second).Sub(now)
		switch n := rng.IntN(20); {
		case n < 9:
			call.advance = time.Duration(1+rng.IntN(15)) * time.Second
		case n < 15: // The exact expiry, or one microsecond before it.
			if !target(func(r *modelCall) bool { return !r.final && now.Before(r.expires) }) {
				return nil
			}
			call.advance = call.call.expires.Sub(now) - time.Duration(rng.IntN(2))*time.Microsecond
			call.call = nil
		case n < 18:
			call.advance = midnight
		default:
			call.advance = 25 * time.Hour
		}
	case doSweep:
		if fault {
			call.fault = []string{"settle", "refill"}[rng.IntN(2)]
		}
	case doRevoke:
		call.token = rng.IntN(len(m.tokens))
	}
	return call
}

func (m *bridgeModel) resolveReserve(rng *rand.Rand, t *modelToken) *meshv1.ReserveRequest {
	q := request()
	q.RequestId, q.Subjects, q.TtlSeconds = m.next("q"), t.subjects(), 5+rng.Uint32N(40)
	q.Jti, q.JtiCap = nil, nil
	if rng.IntN(2) == 0 {
		q.Jti = proto.String(t.claims.JTI)
	}
	limit := t.claims.Limits[0].Max
	if t.first != nil {
		q.HolderId, q.RequestHash = t.first.HolderId, slices.Clone(t.first.RequestHash)
		if q.JtiCap = t.first.JtiCap; q.JtiCap != nil {
			q.Jti = proto.String(t.claims.JTI)
		}
	} else if rng.IntN(2) == 0 {
		q.Jti, q.JtiCap = proto.String(t.claims.JTI), proto.Uint64(1+rng.Uint64N(limit))
	}
	switch rng.IntN(30) {
	case 0:
		q.HolderId = "other"
	case 1:
		q.RequestHash = []byte("other")
	case 2:
		q.CostBasis.MaxOutputTokens++
	case 3:
		q.Jti, q.JtiCap = proto.String(t.claims.JTI), proto.Uint64(1+rng.Uint64N(limit))
	case 4:
		q.Jti, q.JtiCap = proto.String(t.claims.JTI), proto.Uint64(limit+1)
	}
	used, _ := m.claimSums(t)
	free := min(uint64(max(0, m.free(t))), tokenCap(t, q)-min(used, tokenCap(t, q)))
	switch n := rng.IntN(20); {
	case n < 14:
		q.MinUnits = 1 + rng.Uint64N(25)
	case n < 16:
		q.MinUnits = max(1, free) // The last unit fits.
	case n < 18:
		q.MinUnits = free + 1
	case n < 19:
		q.MinUnits = 1 + rng.Uint64N(200)
	default:
		q.MinUnits = math.MaxInt64
	}
	q.RequestedUnits = q.MinUnits
	if q.MinUnits < 1000 {
		q.RequestedUnits += rng.Uint64N(50)
	}
	return q
}

// refillLedger adds the daily refill of the SQL function to the memory store.
type refillLedger struct {
	*memoryLedger
	now      func() time.Time
	daily    map[string]int64
	user     int64
	refilled map[string]time.Time
}

type refillTx struct {
	*memoryTx
	s *refillLedger
}

func (s *refillLedger) update(ctx context.Context, fn func(ledgerTx) error) error {
	err := s.memoryLedger.update(ctx, func(tx ledgerTx) error { return fn(refillTx{tx.(*memoryTx), s}) })
	s.mu.Lock()
	defer s.mu.Unlock()
	for path := range s.available {
		if _, ok := s.refilled[path]; !ok {
			s.refilled[path], s.daily[path] = s.now(), s.user
		}
	}
	return err
}

func (t refillTx) refill(now time.Time) (int, error) {
	if _, err := t.memoryTx.refill(now); err != nil {
		return 0, err
	}
	n := 0
	for path, budget := range t.s.daily {
		if budget > 0 && now.Truncate(24*time.Hour).After(t.s.refilled[path].Truncate(24*time.Hour)) {
			t.available[path] = max(t.available[path], budget)
			t.s.refilled[path] = now
			n++
		}
	}
	return n, nil
}

// bridgeWorld is one real bridge and store, and the reference model of them.
type bridgeWorld struct {
	b       *bridge
	m       *bridgeModel
	now     time.Time
	raw     []string // the signed charge tokens
	out     []string // the usage events that reached the sink
	seen    map[string]int
	observe func() (observedBridge, error)
	fact    func() error // checks the FACT-12 rows
	// memory is nil for PostgreSQL, which takes no faults.
	memory *memoryLedger
	// beforeSweep moves the refill time of each row to the test clock.
	beforeSweep func() error
}

type bridgeSigner struct {
	key ed25519.PrivateKey
	set []byte
}

func newBridgeWorld(t *testing.T, sign bridgeSigner, store LedgerStore, cfg bridgeConfig, seen map[string]int) (*bridgeWorld, error) {
	verifier, err := newChargeVerifier(sign.set, "")
	if err != nil {
		return nil, err
	}
	w := &bridgeWorld{m: newBridgeModel(cfg), now: cfg.start, seen: seen, beforeSweep: func() error { return nil }}
	w.b = newBridge(store, verifier, "", func(_ context.Context, e UsageEnvelope) error {
		w.out = append(w.out, e.UsageEventID)
		return nil
	})
	w.b.auth.local, w.b.accountOnly = true, []string{"apps"}
	w.b.now = func() time.Time { return w.now }
	for _, token := range w.m.tokens {
		w.raw = append(w.raw, signed(t, sign.key, "k", "mesh-charge+jwt", "EdDSA", token.claims))
	}
	return w, nil
}

type openBridge func(bridgeConfig, map[string]int) (*bridgeWorld, error)

func memoryBridge(t *testing.T) openBridge {
	key, set := keyPair(t, "k")
	return func(cfg bridgeConfig, seen map[string]int) (*bridgeWorld, error) {
		memory := &memoryLedger{memoryTx: memoryTx{
			records: make(map[string]memoryRecord), available: make(map[string]int64), limit: cfg.calls,
			defaultUserDailyBudget: map[string]int64{appScope: cfg.userBudget},
		}}
		store := &refillLedger{memoryLedger: memory, daily: make(map[string]int64), user: cfg.userBudget, refilled: make(map[string]time.Time)}
		for path, a := range cfg.accounts {
			memory.available[path], store.daily[path], store.refilled[path] = a.funded, a.daily, cfg.start
		}
		w, err := newBridgeWorld(t, bridgeSigner{key, set}, store, cfg, seen)
		if err != nil {
			return nil, err
		}
		store.now, w.memory, w.observe = w.b.now, memory, memory.observe
		w.fact = func() error { return w.m.checkMemoryGrant(&memory.memoryTx) }
		return w, nil
	}
}

// checkMemoryGrant compares the FACT-12 calls with the reservations. Each call
// that needs a turn grant has one reserve and at most one close.
func (m *bridgeModel) checkMemoryGrant(t *memoryTx) error {
	var reserves, active int
	var total int64
	closed := make(map[debit]bool)
	for _, r := range m.calls {
		if r.token.scope == "" {
			continue
		}
		reserves++
		total += int64(r.grant)
		if r.final {
			closed[debit{r.id, int64(r.closed), r.uncertain}] = true
		} else {
			active++
		}
	}
	if t.reserves != reserves || t.total != total || t.active != active {
		return fmt.Errorf("FACT-12 has %d calls of %d units and %d active, want %d of %d and %d", t.reserves, t.total, t.active, reserves, total, active)
	}
	if m.cfg.calls > 0 && active > m.cfg.calls {
		return fmt.Errorf("FACT-12 has %d active calls, limit %d", active, m.cfg.calls)
	}
	if len(t.closed) != len(closed) {
		return fmt.Errorf("FACT-12 closes %v, want %v", t.closed, closed)
	}
	for _, d := range t.closed {
		if !closed[d] {
			return fmt.Errorf("FACT-12 close %+v, want one of %v", d, closed)
		}
	}
	return nil
}

func (w *bridgeWorld) count(name string, when bool) {
	if when {
		w.seen[name]++
	}
}

func (w *bridgeWorld) ctx(token int) context.Context {
	return metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-mesh-charge-token", w.raw[token]))
}

func (w *bridgeWorld) inject(fault string) {
	if w.memory == nil {
		return
	}
	w.memory.reserveErr, w.memory.settleErr, w.memory.refillErr, w.memory.deny = nil, nil, nil, fault == "deny"
	switch down := errors.New("DB down"); fault {
	case "reserve":
		w.memory.reserveErr = down
	case "settle":
		w.memory.settleErr = down
	case "refill":
		w.memory.refillErr = down
	}
}

func (w *bridgeWorld) step(call *bridgeCall) (string, error) {
	out := ""
	w.inject(call.fault)
	defer w.inject("")
	switch call.op {
	case doClock:
		w.now = w.now.Add(call.advance)
	case doRevoke:
		t := w.m.tokens[call.token]
		w.b.verifier.Invalidate(t.claims.JTI, t.claims.Expires)
		t.revoked = true
	case doReserve, doReplayReserve:
		resp, err := w.b.Reserve(w.ctx(call.token), proto.CloneOf(call.reserve))
		out = fmt.Sprintf("%v, %v", resp, err)
		w.count("transient reserve error", call.fault == "reserve" && status.Code(err) == codes.Unavailable)
		if err := w.reserved(w.m.tokens[call.token], call.reserve, resp, err); err != nil {
			return out, err
		}
	case doSweep:
		if err := w.beforeSweep(); err != nil {
			return out, err
		}
		tried := w.b.refillTried
		err := w.b.sweep(context.Background())
		out = fmt.Sprint(err)
		if !w.b.refillTried.Equal(tried) && (w.memory == nil || call.fault != "refill") {
			w.count("refill", w.m.refill(w.now) > 0)
		}
		if err != nil {
			if w.memory == nil || call.fault != "settle" {
				return out, fmt.Errorf("sweep: %w", err)
			}
			w.count("transient sweep error", true)
			break
		}
		for _, r := range w.m.calls {
			if r.due(w.now) {
				r.expire()
				w.count("expiry", !r.uncertain)
				w.count("expiry with an open attempt", r.uncertain)
			}
		}
		w.count("prune", w.m.prune(w.now) > 0)
	default:
		q := proto.CloneOf(call.settle)
		q.ReservationId = call.call.id
		ack, err := w.b.Settle(context.Background(), proto.CloneOf(q))
		out = fmt.Sprintf("%v, %v", ack, err)
		if status.Code(err) == codes.Unavailable {
			if w.memory == nil || call.fault != "settle" {
				return out, fmt.Errorf("settle: %w", err)
			}
			// The rollback must leave every row as it was, also an expiry.
			w.count("transient settle error", true)
			break
		}
		got, observeErr := w.observe()
		if observeErr != nil {
			return out, observeErr
		}
		if err := w.settled(call.call, q, ack, err, got.calls[call.call.id]); err != nil {
			return out, err
		}
	}
	return out, w.check()
}

func (w *bridgeWorld) check() error {
	got, err := w.observe()
	if err != nil {
		return err
	}
	if err := w.m.check(got); err != nil {
		return err
	}
	delivered := slices.Sorted(slices.Values(w.out))
	if want := slices.Sorted(maps.Keys(w.m.events)); !slices.Equal(delivered, want) {
		return fmt.Errorf("delivered usage %v, want %v", delivered, want)
	}
	return w.fact()
}

func (w *bridgeWorld) reserved(t *modelToken, q *meshv1.ReserveRequest, resp *meshv1.ReserveResponse, err error) error {
	if prev := w.m.find(q.RequestId); prev != nil {
		same := proto.CloneOf(q)
		same.TtlSeconds = prev.req.TtlSeconds
		if prev.token != t || !proto.Equal(same, prev.req) {
			w.count("request conflict", status.Code(err) == codes.AlreadyExists)
			if err == nil {
				return errors.New("a conflicting request ID got a grant")
			}
			return nil
		}
		if t.revoked || t.expired(w.now) {
			w.count("replay with an invalid token", true)
			if err == nil {
				return errors.New("replay with an expired or revoked token")
			}
			return nil
		}
		w.count("replay", true)
		if err != nil || !proto.Equal(resp, prev.resp) {
			return fmt.Errorf("replay = %v, %v, want %v", resp, err, prev.resp)
		}
		return nil
	}
	if err != nil {
		used, _ := w.m.claimSums(t)
		w.count("exhausted", status.Code(err) == codes.ResourceExhausted)
		w.count("token cap reached", status.Code(err) == codes.ResourceExhausted && used > 0 && used+q.MinUnits > tokenCap(t, q))
		w.count("token conflict", status.Code(err) == codes.AlreadyExists)
		w.count("invalid token", status.Code(err) == codes.Unauthenticated)
		w.count("cap above the signed limit", status.Code(err) == codes.PermissionDenied)
		return nil
	}
	if err := w.m.permitGrant(t, q, resp.GrantedUnits, w.now); err != nil {
		return err
	}
	used, _ := w.m.claimSums(t)
	w.count("shared token grant", used > 0)
	w.count("narrow token cap", q.JtiCap != nil && *q.JtiCap < t.claims.Limits[0].Max)
	w.count("FACT-12 grant", t.scope != "")
	w.count("account-only grant", t.scope == "")
	w.count("new user account", w.m.accounts[t.paths[len(t.paths)-1]] == nil)
	r := w.m.addGrant(t, q, resp, w.now)
	if resp.FencingEpoch != 1 || resp.ReservationId == "" || !resp.ExpiresAt.AsTime().Equal(r.expires) {
		return fmt.Errorf("invalid grant %v", resp)
	}
	return nil
}

// settled compares the committed row with the reply. An error can still come
// with a committed expiry or late charge, so only the row shows the effect.
func (w *bridgeWorld) settled(r *modelCall, q *meshv1.SettleRequest, ack *meshv1.SettleResponse, err error, row reservation) error {
	if row.Epoch != r.epoch {
		if !r.due(w.now) && !(!r.final && (r.token.revoked || r.token.expired(w.now))) {
			return errors.New("the ledger fenced a valid lease")
		}
		r.expire()
		w.count("expiry at settlement", true)
	}
	fencedReply := status.Code(err) == codes.FailedPrecondition && strings.HasPrefix(status.Convert(err).Message(), "fenced:")
	acknowledged := err == nil && r.epoch == 1 || fencedReply && r.epoch > 1
	same := samePayload(q, r.last)
	switch {
	case row.Seq != r.seq && same && q.Final && r.final:
		if q.SettleSeq <= r.seq {
			return errors.New("a replay moved the sequence back")
		}
		r.seq, r.last.SettleSeq = q.SettleSeq, q.SettleSeq
		w.count("final replay with a higher sequence", true)
		if !acknowledged {
			return fmt.Errorf("replay of a committed final returned %v", err)
		}
	case row.Seq != r.seq:
		before := *r
		if err := w.m.settle(r, q, w.now); err != nil {
			return fmt.Errorf("committed settlement: %w", err)
		}
		if r.hold > before.hold || r.spent < before.spent {
			return fmt.Errorf("settlement moved the hold from %d to %d and spent from %d to %d", before.hold, r.hold, before.spent, r.spent)
		}
		if !acknowledged {
			return fmt.Errorf("committed settlement returned %v", err)
		}
		w.count("registered attempt", !before.open && r.open)
		w.count("registration without an amount", !before.open && r.open && len(q.UnresolvedWorstCaseUnits) == 0)
		w.count("usage before the close", before.open && !r.open && !r.final)
		w.count("clean close", !before.final && r.final && !r.uncertain && r.attempt != "")
		w.count("unused close", !before.final && r.final && r.attempt == "")
		w.count("uncertain hold", !before.final && r.uncertain)
		w.count("late usage after expiry", before.final && r.epoch > 1)
		w.count("late usage after a close", before.final && r.epoch == 1)
	case same && q.SettleSeq == r.seq:
		w.count("settlement replay", true)
		if !acknowledged {
			return fmt.Errorf("exact replay returned %v", err)
		}
	case err == nil && (len(q.UsageEvents) > 0 && !same || ack.SettleSeq == q.SettleSeq && !same):
		return errors.New("the ledger acknowledged a settlement that it did not commit")
	default:
		w.count("refused settlement", err != nil)
	}
	if err == nil && (ack.SettleSeq != r.seq || ack.AuthorizedThroughUnits != r.auth || ack.Final != r.final || !ack.ExpiresAt.AsTime().Equal(r.expires)) {
		return fmt.Errorf("acknowledgement %v does not match the reservation", ack)
	}
	return nil
}

func runBridge(cfg bridgeConfig, cmds []bridgeCmd, seen map[string]int, open openBridge) (trace []string, err error) {
	w, err := open(cfg, seen)
	if err != nil {
		return nil, err
	}
	for _, cmd := range cmds {
		call := w.m.resolve(cmd, w.now)
		if call == nil {
			continue
		}
		out, err := w.step(call)
		trace = append(trace, fmt.Sprintf("%v -> %s", call, out))
		if err != nil {
			return trace, err
		}
	}
	// Every run ends with a full expiry, a refill and the end of retention.
	for _, advance := range []time.Duration{time.Hour, 25 * time.Hour, 100 * time.Hour} {
		w.now = w.now.Add(advance)
		out, err := w.step(&bridgeCall{op: doSweep})
		trace = append(trace, fmt.Sprintf("sweep after +%v -> %s", advance, out))
		if err != nil {
			return trace, err
		}
	}
	return trace, nil
}

func fuzzBridge(t *testing.T, seeds uint64, open openBridge) map[string]int {
	t.Helper()
	seen := make(map[string]int)
	first := bridgeFuzzEnv(t, "MESH_BRIDGE_FUZZ_SEED", 1)
	for seed := first; seed-first < seeds; seed++ {
		cfg, cmds := generateBridge(seed)
		if _, err := runBridge(cfg, cmds, seen, open); err != nil {
			small := shrink(cmds, 20*time.Second, func(cmds []bridgeCmd) bool {
				_, err := runBridge(cfg, cmds, map[string]int{}, open)
				return err != nil
			})
			trace, last := runBridge(cfg, small, map[string]int{}, open)
			t.Fatalf("seed %d: %v\n%d commands remain after shrinking: %v\nMESH_BRIDGE_FUZZ_SEED=%d MESH_BRIDGE_FUZZ_SEEDS=1\nconfig %+v\n%s\ncommands: %#v",
				seed, err, len(small), last, seed, cfg, strings.Join(trace, "\n"), small)
		}
	}
	t.Logf("%d seeds from %d: %v", seeds, first, seen)
	return seen
}

func wantBridgeCoverage(t *testing.T, seeds, enough uint64, seen map[string]int, names ...string) {
	t.Helper()
	if seeds < enough {
		return // One seed that reproduces a failure cannot cover everything.
	}
	for _, name := range names {
		if seen[name] == 0 {
			t.Errorf("no run covered %q", name)
		}
	}
}

func TestBridgeStatefulConservation(t *testing.T) {
	seeds := bridgeFuzzEnv(t, "MESH_BRIDGE_FUZZ_SEEDS", 200)
	seen := fuzzBridge(t, seeds, memoryBridge(t))
	wantBridgeCoverage(t, seeds, 100, seen,
		"FACT-12 grant", "account-only grant", "new user account", "shared token grant", "narrow token cap",
		"exhausted", "token cap reached", "request conflict", "token conflict", "invalid token", "cap above the signed limit",
		"replay", "replay with an invalid token",
		"registered attempt", "registration without an amount", "usage before the close", "clean close", "unused close",
		"uncertain hold", "late usage after a close", "late usage after expiry",
		"settlement replay", "final replay with a higher sequence", "refused settlement",
		"expiry", "expiry with an open attempt", "expiry at settlement", "refill", "prune",
		"transient reserve error", "transient settle error", "transient sweep error")
}

func postgresBridge(t *testing.T) (openBridge, *sql.DB) {
	t.Helper()
	_, db, _ := postgresFixture(t)
	store := postgresLedger{pgtest.OpenAsRole(t, db, "factory_broker_accounting")}
	key, set := keyPair(t, "k")
	return func(cfg bridgeConfig, seen map[string]int) (*bridgeWorld, error) {
		if _, err := db.Exec(`TRUNCATE factory_v2.mesh_meter_records, factory_v2.mesh_meter_accounts, factory_v2.turn_grant CASCADE`); err != nil {
			return nil, err
		}
		for path, a := range cfg.accounts {
			perUser := int64(0)
			if path == appScope {
				perUser = cfg.userBudget
			}
			if _, err := db.Exec(`INSERT INTO factory_v2.mesh_meter_accounts(path,funded,daily_budget,default_user_daily_budget)
 VALUES($1,$2,$3,$4)`, path, a.funded, a.daily, perUser); err != nil {
				return nil, err
			}
		}
		for _, atespace := range []string{"coder", "apps"} {
			if _, err := db.Exec(`INSERT INTO factory_v2.turn_grant
 (turn_id,workflow_id,turn_seq,atespace,pool_namespace,pool_name,actor_name,actor_uid,state,role,
 output_prefix,max_concurrency,max_spend_micros,expires_at)
 VALUES ($1,$1,1,$1,'pools','pool','worker','uid1','active','coder','out',$2,100000,now()+interval '1 hour')`, atespace, cfg.calls); err != nil {
				return nil, err
			}
		}
		w, err := newBridgeWorld(t, bridgeSigner{key, set}, store, cfg, seen)
		if err != nil {
			return nil, err
		}
		w.observe = func() (observedBridge, error) { return observeBridgeSQL(db) }
		w.fact = func() error { return w.m.checkTurnGrants(db) }
		w.beforeSweep = func() error {
			// The SQL function clamps to the database clock, so move the
			// rows instead: one day back if a refill is due, else forward.
			var due []string
			for path, a := range w.m.accounts {
				if w.m.refillDue(a, w.now) {
					due = append(due, path)
				}
			}
			_, err := db.Exec(`UPDATE factory_v2.mesh_meter_accounts
 SET refilled_at = now() + CASE WHEN path = ANY($1) THEN interval '-1 day' ELSE interval '1 day' END`, pq.Array(due))
			return err
		}
		return w, nil
	}, db
}

// checkTurnGrants compares the FACT-12 rows with the reservations. An
// uncertain row keeps its estimate, also after late usage arrives.
func (m *bridgeModel) checkTurnGrants(db *sql.DB) error {
	type row struct {
		state  string
		actual int64
	}
	want := make(map[string]row)
	type grant struct{ active, reserved, settled int64 }
	grants := map[string]grant{"coder": {}, "apps": {}}
	for _, r := range m.calls {
		if r.token.scope == "" {
			continue
		}
		g := grants[r.token.scope]
		switch {
		case !r.final:
			want[r.id] = row{"reserved", 0}
			g.active++
			g.reserved += int64(r.grant)
		case r.uncertain:
			want[r.id] = row{"uncertain", 0}
			g.reserved += int64(r.grant)
		default:
			want[r.id] = row{"settled", int64(r.closed)}
			g.settled += int64(r.closed)
		}
		grants[r.token.scope] = g
	}
	rows, err := db.Query(`SELECT reservation_id,state,COALESCE(actual_micros,0) FROM factory_v2.turn_reservation`)
	if err != nil {
		return err
	}
	defer rows.Close()
	got := make(map[string]row)
	for rows.Next() {
		var id string
		var r row
		if err := rows.Scan(&id, &r.state, &r.actual); err != nil {
			return err
		}
		got[id] = r
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !maps.Equal(got, want) {
		return fmt.Errorf("FACT-12 rows %v, want %v", got, want)
	}
	for scope, want := range grants {
		if m.cfg.calls > 0 && want.active > int64(m.cfg.calls) {
			return fmt.Errorf("turn grant %s has %d active calls, limit %d", scope, want.active, m.cfg.calls)
		}
		var got grant
		if err := db.QueryRow(`SELECT active_calls,reserved_spend_micros,settled_spend_micros FROM factory_v2.turn_grant WHERE turn_id=$1`, scope).
			Scan(&got.active, &got.reserved, &got.settled); err != nil || got != want {
			return fmt.Errorf("turn grant %s = %+v, %v, want %+v", scope, got, err, want)
		}
	}
	return nil
}

func TestPostgresBridgeStatefulConservation(t *testing.T) {
	seeds := min(12, bridgeFuzzEnv(t, "MESH_BRIDGE_FUZZ_SEEDS", 12))
	open, _ := postgresBridge(t)
	seen := fuzzBridge(t, seeds, open)
	wantBridgeCoverage(t, seeds, 12, seen, "FACT-12 grant", "account-only grant", "exhausted", "replay", "clean close",
		"expiry", "expiry with an open attempt", "late usage after expiry", "refill", "prune")
}

// racingTx waits after it reads a claim until the other call has read it too.
type racingTx struct {
	ledgerTx
	afterRead func()
}

func (t racingTx) read(kind, id string, dst any) (bool, error) {
	ok, err := t.ledgerTx.read(kind, id, dst)
	if kind == "claim" {
		t.afterRead()
	}
	return ok, err
}

func bothRead() func() {
	var both sync.WaitGroup
	both.Add(2)
	return func() { both.Done(); both.Wait() }
}

// unlockedMemory runs each update on its own copy and does not hold the mutex.
type unlockedMemory struct {
	*memoryLedger
	afterRead func()
}

func (s *unlockedMemory) update(_ context.Context, fn func(ledgerTx) error) error {
	s.mu.Lock()
	before := s.memoryTx
	before.records, before.available = maps.Clone(before.records), maps.Clone(before.available)
	s.mu.Unlock()
	t := before
	t.records, t.available = maps.Clone(t.records), maps.Clone(t.available)
	if err := fn(racingTx{&t, s.afterRead}); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// The SQL debit is relative, so only the claim loses an update.
	for path, n := range t.available {
		if _, ok := s.available[path]; !ok {
			s.available[path] = n // This call opened the user account.
			continue
		}
		funded, ok := before.available[path]
		if !ok {
			funded = s.defaultUserDailyBudget[appScope]
		}
		s.available[path] += n - funded
	}
	for key, rec := range t.records {
		if !bytes.Equal(rec.body, before.records[key].body) {
			s.records[key] = rec
		}
	}
	s.reserves += t.reserves - before.reserves
	s.total += t.total - before.total
	s.active += t.active - before.active
	return nil
}

// unlockedPostgres is postgresLedger.update without its advisory lock.
type unlockedPostgres struct {
	postgresLedger
	afterRead func()
}

func (s unlockedPostgres) update(ctx context.Context, fn func(ledgerTx) error) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(racingTx{postgresTx{ctx, tx}, s.afterRead}); err != nil {
		return err
	}
	return tx.Commit()
}

// race sends two calls of 60 units for one token with a limit of 100.
func (w *bridgeWorld) race(token int) (qs [2]*meshv1.ReserveRequest, resps [2]*meshv1.ReserveResponse, errs [2]error) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range qs {
		q := request()
		q.RequestId, q.Subjects, q.Jti, q.JtiCap = fmt.Sprintf("race%d-%d", token, i), w.m.tokens[token].subjects(), nil, nil
		q.MinUnits = 60
		qs[i] = q
		wg.Go(func() {
			<-start
			resps[i], errs[i] = w.b.Reserve(w.ctx(token), proto.CloneOf(q))
		})
	}
	close(start)
	wg.Wait()
	return qs, resps, errs
}

// Two replicas race for one token. Without the lock around LedgerStore.update
// both read an empty claim, and the checker must see it. The real stores must
// pass the same checker.
func TestBridgeNoJTILockViolatesCap(t *testing.T) {
	cfg := bridgeConfig{start: bridgeStart, userBudget: 5000, accounts: map[string]bridgeAccount{
		"tenant=t1": {funded: 5000}, zoneScope: {funded: 5000}, appScope: {funded: 5000},
	}}
	for i := range 20 {
		token := bridgeToken{life: time.Hour, max: 100}
		if i%2 == 1 {
			token.user, token.atespace = "ada", "apps"
		}
		cfg.tokens = append(cfg.tokens, token)
	}
	postgres, db := postgresBridge(t)
	for name, open := range map[string]openBridge{"memory": memoryBridge(t), "postgres": postgres} {
		t.Run(name, func(t *testing.T) {
			w, err := open(cfg, map[string]int{})
			if err != nil {
				t.Fatal(err)
			}
			for token := range cfg.tokens {
				qs, resps, errs := w.race(token)
				grants := 0
				for i, q := range qs {
					if errs[i] != nil {
						code(t, errs[i], codes.ResourceExhausted)
						continue
					}
					grants++
					if err := w.reserved(w.m.tokens[token], q, resps[i], nil); err != nil {
						t.Fatal(err)
					}
				}
				if err := w.check(); err != nil || grants != 1 {
					t.Fatalf("token %d: %d grants, %v", token, grants, err)
				}
			}
		})
		for token, kind := range []string{"FACT-12", "account-only"} {
			t.Run(name+" without the lock, "+kind, func(t *testing.T) {
				w, err := open(cfg, map[string]int{})
				if err != nil {
					t.Fatal(err)
				}
				if w.memory != nil {
					w.b.store = &unlockedMemory{w.memory, bothRead()}
				} else {
					conn := pgtest.OpenAsRole(t, db, "factory_broker_accounting")
					w.b.store = unlockedPostgres{postgresLedger{conn}, bothRead()}
				}
				qs, resps, errs := w.race(token)
				var violation error
				for i, q := range qs {
					if errs[i] != nil {
						t.Fatalf("unlocked call %d did not read an empty claim: %v", i, errs[i])
					}
					violation = errors.Join(violation, w.m.permitGrant(w.m.tokens[token], q, resps[i].GrantedUnits, w.now))
					w.m.addGrant(w.m.tokens[token], q, resps[i], w.now)
				}
				if violation == nil || !strings.Contains(violation.Error(), "token cap: grant 60 with 60 of 100 in use") {
					t.Fatalf("the model permitted the second grant: %v", violation)
				}
				if err := w.check(); err == nil || !strings.Contains(err.Error(), "token cap: j") {
					t.Fatalf("the checker missed the cap violation: %v", err)
				}
			})
		}
	}
}

// fuzzInfra sends random infra samples to b. The deltas of an activation must
// add up to its maxima, in any order and with replays before and after the
// retention of the event records.
func fuzzInfra(ctx context.Context, b *bridge, out *[]UsageEnvelope, seed uint64) error {
	type sent struct {
		event   *meshv1.UsageEvent
		expires time.Time
	}
	type totals struct{ cpu, memory, wall, egress uint64 }
	rng := rand.New(rand.NewPCG(seed, 0))
	now := time.Now().Truncate(time.Second)
	b.now = func() time.Time { return now }
	b.metrics = newMeterMetrics("small")
	var events []*sent
	want := make(map[string]totals)
	emit := func(e *meshv1.UsageEvent) error {
		_, err := b.EmitUsage(ctx, &meshv1.EmitUsageRequest{UsageEvents: []*meshv1.UsageEvent{e}})
		return err
	}
	for step := range 60 {
		// All steps together stay below infraRetention.
		if rng.IntN(3) == 0 {
			now = now.Add(time.Duration(rng.IntN(12*60)) * time.Minute)
			if err := b.sweep(ctx); err != nil {
				return err
			}
		}
		if len(events) > 0 && rng.IntN(3) == 0 {
			old := events[rng.IntN(len(events))]
			live := now.Before(old.expires)
			if e := proto.CloneOf(old.event); live && rng.IntN(2) == 0 {
				e.GetInfra().CpuMs += 1000
				if err := emit(e); status.Code(err) != codes.AlreadyExists {
					return fmt.Errorf("step %d: conflicting %s = %v", step, e.UsageEventId, err)
				}
				continue
			}
			if err := emit(old.event); err != nil {
				return fmt.Errorf("step %d: replay: %w", step, err)
			}
			if !live {
				old.expires = now.Add(retention)
			}
			continue
		}
		e := infraEvent(fmt.Sprintf("e%d", step), &meshv1.InfraUsage{
			CpuMs: rng.Uint64N(1000), MemoryMibSec: rng.Uint64N(1000), WallSec: rng.Uint64N(1000), EgressBytes: rng.Uint64N(1000),
			PoolClass: []string{"small", "", "other"}[rng.IntN(3)],
		})
		tenant := []string{"t1", "t2", ""}[rng.IntN(3)]
		e.Subjects = []*meshv1.Subject{{Kind: "zone", Id: "coder"}}
		if tenant != "" {
			e.Subjects = append(e.Subjects, &meshv1.Subject{Kind: "tenant", Id: tenant})
		}
		e.ActivationId = fmt.Sprintf("run%d", rng.IntN(2))
		if err := emit(e); err != nil {
			return fmt.Errorf("step %d: %w", step, err)
		}
		events = append(events, &sent{e, now.Add(retention)})
		key, u := tenant+"/"+e.ActivationId, e.GetInfra()
		m := want[key]
		want[key] = totals{max(m.cpu, u.CpuMs), max(m.memory, u.MemoryMibSec), max(m.wall, u.WallSec), max(m.egress, u.EgressBytes)}
	}
	got := make(map[string]totals)
	for _, o := range *out {
		tenant := ""
		if len(o.Subjects) == 2 {
			tenant = o.Subjects[1].Id
		}
		key := tenant + "/" + o.ActivationID
		m := got[key]
		got[key] = totals{m.cpu + o.CPUDeltaMS, m.memory + o.MemoryMiBSecDelta, m.wall + o.WallSecDelta, m.egress + o.EgressBytesDelta}
	}
	if !maps.Equal(got, want) {
		return fmt.Errorf("deltas %+v, want %+v", got, want)
	}
	var cpu, counted float64
	for _, m := range want {
		cpu += float64(m.cpu)
	}
	for _, class := range []string{"small", poolUnspecified, poolUnknown} {
		counted += testutil.ToFloat64(b.metrics.infraCPU.WithLabelValues(class))
	}
	if counted != cpu {
		return fmt.Errorf("counters have %v CPU ms, want %v", counted, cpu)
	}
	return nil
}

func TestInfraStatefulRollup(t *testing.T) {
	first := bridgeFuzzEnv(t, "MESH_BRIDGE_FUZZ_SEED", 1)
	for seed := first; seed < first+bridgeFuzzEnv(t, "MESH_BRIDGE_FUZZ_SEEDS", 100); seed++ {
		f := setup(t)
		if err := fuzzInfra(f.ctx, f.bridge, &f.out, seed); err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
	}
}

func TestPostgresInfraStatefulRollup(t *testing.T) {
	f, _, replica := postgresFixture(t)
	if err := fuzzInfra(f.ctx, replica(), &f.out, bridgeFuzzEnv(t, "MESH_BRIDGE_FUZZ_SEED", 1)); err != nil {
		t.Fatal(err)
	}
}
