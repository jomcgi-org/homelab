package main

// Seeded stateful tests for MESH-10. Each run sends random commands to a real
// ledger and to a small reference model. The contract has one side: the ledger
// may refuse a call that the model permits, but it must not grant units,
// charge usage or release a hold that the model does not permit.
//
// The model keeps no running balance. It keeps one row for each reservation
// and adds the rows again after every command. The ledger must show those sums
// on each account and token claim.
//
// Reproduce one failure with MESH_LEDGER_FUZZ_SEED=<seed> and
// MESH_LEDGER_FUZZ_SEEDS=1.

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/bits"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"github.com/lib/pq"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const (
	fuzzCommands   = 60
	executionUnits = "execution_budget"
)

var fuzzStart = time.Unix(1_000_000, 123_456_789).UTC()

func fuzzEnv(t *testing.T, name string, fallback uint64) uint64 {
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

type ledgerOp string

const (
	opReserve       ledgerOp = "reserve"
	opReplayReserve ledgerOp = "replay-reserve"
	opSettle        ledgerOp = "settle"
	opFinal         ledgerOp = "final"
	opLate          ledgerOp = "late-usage"
	opReplaySettle  ledgerOp = "replay-settle"
	opBadSettle     ledgerOp = "bad-settle"
	opClock         ledgerOp = "clock"
	opSweep         ledgerOp = "sweep"
	opExpire        ledgerOp = "expire"
	opFence         ledgerOp = "fence"
	opFund          ledgerOp = "fund"
	opRecord        ledgerOp = "record"
	opSnapshot      ledgerOp = "snapshot"
)

var ledgerOps = []struct {
	op     ledgerOp
	weight int
}{
	{opReserve, 26},
	{opReplayReserve, 6},
	{opSettle, 20},
	{opFinal, 10},
	{opLate, 11},
	{opReplaySettle, 7},
	{opBadSettle, 6},
	{opClock, 7},
	{opSweep, 2},
	{opExpire, 2},
	{opFence, 3},
	{opFund, 3},
	{opRecord, 2},
	{opSnapshot, 2},
}

// A command has its own seed and takes its details from the model state when
// it runs. The commands that remain after a removal thus stay meaningful.
type ledgerCmd struct {
	Op   ledgerOp
	Seed uint64
}

type ledgerConfig struct {
	pct      uint64
	accounts []accountSpec
}

func subjects(ids ...string) []*meshv1.Subject {
	var out []*meshv1.Subject
	for i, id := range ids {
		out = append(out, &meshv1.Subject{Kind: []string{"tenant", "customer", "actor"}[i], Id: id})
	}
	return out
}

var fuzzPaths = [][]string{
	{"t0"},
	{"t0", "c0"},
	{"t0", "c1"},
	{"t0", "c0", "a0"},
	{"t0", "c0", "a1"},
	{"t0", "c1", "a0"},
	{"t1"},
	{"t1", "c0"},
}

func generateLedger(seed uint64) (ledgerConfig, []ledgerCmd) {
	rng := rand.New(rand.NewPCG(seed, 10))
	cfg := ledgerConfig{pct: 1 + rng.Uint64N(25)}
	add := func(ids []string, unit string) {
		if rng.IntN(100) < 6 {
			return // A missing prefix.
		}
		spec := accountSpec{Subjects: subjects(ids...), UnitKind: unit}
		spec.Strategy = []string{"bucket", "bucket", "bucket", "exact", "exact", "postpaid"}[rng.IntN(6)]
		switch n := rng.IntN(100); {
		case n < 5: // No balance.
		case n < 35:
			spec.Balance = 1 + rng.Uint64N(60)
		case n < 90:
			spec.Balance = 100 + rng.Uint64N(2000)
		default:
			spec.Balance = math.MaxUint64
		}
		if rng.IntN(3) == 0 {
			spec.OutstandingCap = 1 + rng.Uint64N(100)
		}
		cfg.accounts = append(cfg.accounts, spec)
	}
	for _, ids := range fuzzPaths {
		add(ids, credits)
	}
	for _, ids := range fuzzPaths[:2] {
		add(ids, executionUnits)
	}
	total := 0
	for _, o := range ledgerOps {
		total += o.weight
	}
	cmds := make([]ledgerCmd, fuzzCommands)
	for i := range cmds {
		n := rng.IntN(total)
		for _, o := range ledgerOps {
			if n -= o.weight; n < 0 {
				cmds[i] = ledgerCmd{o.op, rng.Uint64()}
				break
			}
		}
	}
	return cfg, cmds
}

// upTo returns a value in [0, n], including for n = MaxUint64.
func upTo(rng *rand.Rand, n uint64) uint64 {
	if n == math.MaxUint64 {
		return rng.Uint64()
	}
	return rng.Uint64N(n + 1)
}

type modelAccount struct {
	strategy    string
	funded, cap uint64
	// An implicit postpaid prefix can already hold debt when it gets a
	// prepaid balance. The balance limit applies again after the debt is gone.
	debt bool
}

type modelClaim struct {
	holder, path string
	hash         []byte
	basis        *meshv1.CostBasis
	subjects     []*meshv1.Subject
	caps         map[string]*uint64
}

type modelReservation struct {
	id       string
	req      *meshv1.ReserveRequest
	resp     *meshv1.ReserveResponse
	keys     []accountKey
	ttl      time.Duration
	expires  time.Time
	grant    uint64
	hold     uint64 // the units that the accounts and the claim still hold
	spent    uint64
	auth     uint64
	seq      uint64
	epoch    uint64
	openedAt uint64 // the epoch that registered the open attempts
	open     []string
	amounts  map[string]uint64
	history  []*meshv1.SettleRequest
	final    bool
	expired  bool
}

func (r *modelReservation) jti() string { return r.req.GetJti() }

func (r *modelReservation) due(now time.Time) bool { return !r.final && !now.Before(r.expires) }

func (r *modelReservation) last() *meshv1.SettleRequest {
	if len(r.history) == 0 {
		return nil
	}
	return r.history[len(r.history)-1]
}

type ledgerModel struct {
	pct      uint64
	accounts map[accountKey]*modelAccount
	claims   map[string]*modelClaim
	res      []*modelReservation
	events   map[string]bool
	ids      int
}

func newLedgerModel(cfg ledgerConfig) *ledgerModel {
	m := &ledgerModel{
		pct: cfg.pct, accounts: make(map[accountKey]*modelAccount),
		claims: make(map[string]*modelClaim), events: make(map[string]bool),
	}
	for _, spec := range cfg.accounts {
		m.fund(spec)
	}
	return m
}

func (m *ledgerModel) next(prefix string) string {
	m.ids++
	return fmt.Sprint(prefix, m.ids)
}

func pathKeys(path []*meshv1.Subject, unit string) []accountKey {
	var keys []accountKey
	prefix := ""
	for _, s := range path {
		if prefix != "" {
			prefix += "/"
		}
		prefix += s.Kind + ":" + s.Id
		keys = append(keys, accountKey{prefix, unit})
	}
	return keys
}

func prepaid(strategy string) bool { return strategy == "bucket" || strategy == "exact" }

func (m *ledgerModel) fund(spec accountSpec) {
	keys := pathKeys(spec.Subjects, spec.UnitKind)
	key := keys[len(keys)-1]
	a := m.accounts[key]
	if a == nil {
		a = &modelAccount{}
		m.accounts[key] = a
	}
	before := a.strategy
	a.strategy = cmp.Or(spec.Strategy, a.strategy, "bucket")
	a.funded += spec.Balance
	a.cap = cmp.Or(spec.OutstandingCap, a.cap)
	if !prepaid(before) && prepaid(a.strategy) {
		used, _, _, err := m.sums(key)
		a.debt = err != nil || used > a.funded
	}
}

func addUnits(sum *uint64, n uint64) error {
	total, carry := bits.Add64(*sum, n, 0)
	if carry != 0 {
		return errors.New("a sum of holds exceeds uint64")
	}
	*sum = total
	return nil
}

func (m *ledgerModel) sums(key accountKey) (used, spent, outstanding uint64, err error) {
	for _, r := range m.res {
		if !slices.Contains(r.keys, key) {
			continue
		}
		err = errors.Join(err, addUnits(&used, r.hold), addUnits(&spent, r.spent))
		if !r.final {
			err = errors.Join(err, addUnits(&outstanding, r.grant))
		}
	}
	return used, spent, outstanding, err
}

func (m *ledgerModel) claimSums(jti, unit string) (used, spent uint64, err error) {
	for _, r := range m.res {
		if r.req.Jti != nil && r.jti() == jti && r.req.UnitKind == unit {
			err = errors.Join(err, addUnits(&used, r.hold), addUnits(&spent, r.spent))
		}
	}
	return used, spent, err
}

func (m *ledgerModel) find(requestID string) *modelReservation {
	for _, r := range m.res {
		if r.req.RequestId == requestID {
			return r
		}
	}
	return nil
}

func sameCap(a, b *uint64) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

// allowance returns the units that the prepaid balances and the outstanding
// caps leave for one path. The generator also uses it for boundary amounts.
func (m *ledgerModel) allowance(keys []accountKey) (balance, limit uint64, strategy string, missing bool) {
	balance, limit = math.MaxUint64, math.MaxUint64
	for _, key := range keys {
		used, _, outstanding, _ := m.sums(key)
		limit = min(limit, math.MaxUint64-used)
		a := m.accounts[key]
		if a == nil {
			missing = true
			continue
		}
		if a.strategy == "" {
			missing = true
		} else {
			strategy = a.strategy
		}
		if prepaid(a.strategy) {
			balance = min(balance, a.funded-min(a.funded, used))
		}
		if a.cap > 0 {
			limit = min(limit, a.cap-min(a.cap, outstanding))
		}
	}
	return balance, limit, strategy, missing
}

// permitGrant returns the reason that a new grant breaks the contract.
func (m *ledgerModel) permitGrant(q *meshv1.ReserveRequest, grant uint64) error {
	if q.MinUnits == 0 || grant < q.MinUnits || grant > q.RequestedUnits || q.TtlSeconds == 0 {
		return fmt.Errorf("grant %d is outside [%d, %d]", grant, q.MinUnits, q.RequestedUnits)
	}
	pct := m.pct
	if q.BucketPct != nil {
		if pct = uint64(*q.BucketPct); pct < 1 || pct > 25 {
			return fmt.Errorf("bucket_pct %d granted", pct)
		}
	}
	if m.find(q.RequestId) != nil {
		return errors.New("second grant for one request ID")
	}
	keys := pathKeys(q.Subjects, q.UnitKind)
	balance, limit, strategy, missing := m.allowance(keys)
	if strategy == "" || (missing && strategy != "postpaid") {
		return errors.New("grant without a funded prefix")
	}
	if grant > balance {
		return fmt.Errorf("grant %d overdraws a prepaid balance of %d", grant, balance)
	}
	if grant > limit {
		return fmt.Errorf("grant %d exceeds the outstanding limit of %d", grant, limit)
	}
	switch strategy {
	case "exact":
		if grant != q.MinUnits {
			return fmt.Errorf("exact account granted %d for %d", grant, q.MinUnits)
		}
	case "bucket":
		hi, lo := bits.Mul64(balance, pct)
		bucket, _ := bits.Div64(hi, lo, 100)
		if grant > max(q.MinUnits, bucket) {
			return fmt.Errorf("grant %d exceeds a bucket of %d", grant, bucket)
		}
	}
	if q.Jti == nil {
		if q.JtiCap != nil {
			return errors.New("token cap without a token")
		}
		return nil
	}
	if c := m.claims[*q.Jti]; c != nil {
		if c.holder != q.HolderId || c.path != keys[len(keys)-1].path || !bytes.Equal(c.hash, q.RequestHash) || !proto.Equal(c.basis, q.CostBasis) {
			return errors.New("grant for a conflicting token claim")
		}
		if cap, ok := c.caps[q.UnitKind]; ok && !sameCap(cap, q.JtiCap) {
			return errors.New("grant for a conflicting token cap")
		}
	}
	used, _, err := m.claimSums(*q.Jti, q.UnitKind)
	if err != nil {
		return err
	}
	if q.JtiCap != nil && (used > *q.JtiCap || grant > *q.JtiCap-used) {
		return fmt.Errorf("token cap: grant %d with %d of %d in use", grant, used, *q.JtiCap)
	}
	if grant > math.MaxUint64-used {
		return errors.New("token counter overflow")
	}
	return nil
}

func (m *ledgerModel) addGrant(q *meshv1.ReserveRequest, resp *meshv1.ReserveResponse, now time.Time) {
	r := &modelReservation{
		id: resp.ReservationId, req: proto.CloneOf(q), resp: resp, keys: pathKeys(q.Subjects, q.UnitKind),
		grant: resp.GrantedUnits, hold: resp.GrantedUnits, epoch: 1, openedAt: 1,
		ttl: time.Duration(q.TtlSeconds) * time.Second,
	}
	r.expires = now.Add(r.ttl)
	m.res = append(m.res, r)
	for _, key := range r.keys {
		if m.accounts[key] == nil {
			m.accounts[key] = &modelAccount{}
		}
	}
	if q.Jti == nil {
		return
	}
	c := m.claims[*q.Jti]
	if c == nil {
		c = &modelClaim{
			holder: q.HolderId, path: r.keys[len(r.keys)-1].path, hash: q.RequestHash,
			basis: r.req.CostBasis, subjects: r.req.Subjects, caps: make(map[string]*uint64),
		}
		m.claims[*q.Jti] = c
	}
	if _, ok := c.caps[q.UnitKind]; !ok {
		c.caps[q.UnitKind] = r.req.JtiCap
	}
}

func (m *ledgerModel) expire(r *modelReservation) {
	if !r.final {
		r.epoch++
		r.final, r.expired, r.hold = true, true, r.auth
	}
}

// needed returns the units that a settlement must keep: its confirmed spend
// and the worst case of each attempt that is still open.
func needed(q *meshv1.SettleRequest) (uint64, error) {
	if q.SpentUnits > q.AuthorizedThroughUnits {
		return 0, errors.New("spent exceeds authorized")
	}
	seen := make(map[string]bool)
	total := q.SpentUnits
	for _, id := range q.UnresolvedAttemptIds {
		if seen[id] {
			return 0, errors.New("duplicate open attempt")
		}
		seen[id] = true
		if n := q.UnresolvedWorstCaseUnits[id]; len(q.UnresolvedWorstCaseUnits) > 0 {
			if n == 0 {
				return 0, errors.New("open attempt without an amount")
			}
			if err := addUnits(&total, n); err != nil {
				return 0, err
			}
		}
	}
	if n := len(q.UnresolvedWorstCaseUnits); n > 0 && n != len(seen) {
		return 0, errors.New("amount for an unknown attempt")
	}
	if total > q.AuthorizedThroughUnits {
		return 0, errors.New("worst case exceeds authorized")
	}
	for _, e := range q.UsageEvents {
		if seen[e.AttemptId] {
			return 0, errors.New("usage for an attempt that stays open")
		}
	}
	if len(seen) > 0 && len(q.UnresolvedWorstCaseUnits) == 0 {
		total = q.AuthorizedThroughUnits
	}
	return total, nil
}

// settle applies a settlement that the ledger committed. An error means that
// the reference does not permit it.
func (m *ledgerModel) settle(r *modelReservation, q *meshv1.SettleRequest, now time.Time) error {
	keep, err := needed(q)
	if err != nil {
		return err
	}
	if q.SettleSeq <= r.seq || q.SpentUnits < r.spent || q.AuthorizedThroughUnits > r.grant {
		return fmt.Errorf("counters moved back or above the grant: %v", q)
	}
	for _, e := range q.UsageEvents {
		if len(e.Subjects) > 0 {
			if keys := pathKeys(e.Subjects, r.req.UnitKind); keys[len(keys)-1] != r.keys[len(r.keys)-1] {
				return errors.New("usage of another subject")
			}
		}
	}
	if q.FencingEpoch == r.epoch && !r.final {
		if q.AuthorizedThroughUnits < r.auth {
			return errors.New("authorized watermark moved back")
		}
		r.auth, r.openedAt = q.AuthorizedThroughUnits, r.epoch
		r.open, r.amounts = slices.Clone(q.UnresolvedAttemptIds), maps.Clone(q.UnresolvedWorstCaseUnits)
		if q.Final {
			r.final, r.hold = true, keep
		} else {
			r.expires = now.Add(r.ttl)
		}
	} else {
		// Late usage converts a recorded hold. It cannot create one.
		limit := r.auth
		if r.final {
			limit = r.hold
		}
		if q.FencingEpoch != r.openedAt || len(q.UsageEvents) == 0 || q.SpentUnits > limit || q.AuthorizedThroughUnits > r.auth {
			return fmt.Errorf("late usage exceeds its hold of %d: %v", limit, q)
		}
		known := len(r.amounts) > 0
		var allowed uint64
		for _, e := range q.UsageEvents {
			i := slices.Index(r.open, e.AttemptId)
			if i < 0 {
				return fmt.Errorf("late usage for attempt %q, which is not open", e.AttemptId)
			}
			r.open = slices.Delete(r.open, i, i+1)
			allowed += r.amounts[e.AttemptId]
			delete(r.amounts, e.AttemptId)
		}
		if known && q.SpentUnits-r.spent > allowed {
			return fmt.Errorf("late usage charges %d for attempts of %d", q.SpentUnits-r.spent, allowed)
		}
		if r.final && !r.expired && (known || len(r.open) == 0) {
			r.hold = q.SpentUnits
			for _, n := range r.amounts {
				r.hold += n
			}
		}
	}
	r.spent, r.seq = q.SpentUnits, q.SettleSeq
	r.history = append(r.history, proto.CloneOf(q))
	for _, e := range q.UsageEvents {
		m.events[e.UsageEventId] = true
	}
	return nil
}

// sameSettlement reports a replay. Crash recovery can send a final again in
// another order and with a higher sequence.
func sameSettlement(q, last *meshv1.SettleRequest) bool {
	if last == nil {
		return false
	}
	q, last = proto.CloneOf(q), proto.CloneOf(last)
	if q.Final && last.Final && q.SettleSeq >= last.SettleSeq {
		q.SettleSeq = last.SettleSeq
		for _, p := range []*meshv1.SettleRequest{q, last} {
			slices.Sort(p.UnresolvedAttemptIds)
			slices.SortFunc(p.UsageEvents, func(a, b *meshv1.UsageEvent) int { return strings.Compare(a.UsageEventId, b.UsageEventId) })
		}
	}
	return proto.Equal(q, last)
}

type observedReservation struct {
	epoch, seq, spent, auth, hold uint64
	final, expired                bool
	expires                       time.Time
}

type observedLedger struct {
	accounts map[accountKey]account
	claims   map[[2]string]budget // token and unit kind
	res      map[string]observedReservation
	events   map[string]bool
}

func newObservedLedger() observedLedger {
	return observedLedger{
		make(map[accountKey]account), make(map[[2]string]budget),
		make(map[string]observedReservation), make(map[string]bool),
	}
}

func observeMemory(l *ledger) observedLedger {
	o := newObservedLedger()
	for k, a := range l.accounts {
		o.accounts[k] = *a
	}
	for id, c := range l.claims {
		for unit, b := range c.limits {
			o.claims[[2]string{id, unit}] = *b
		}
	}
	for id, r := range l.reservations {
		o.res[id] = observedReservation{r.epoch, r.seq, r.spent, r.authorized, r.held, r.final, r.expired, r.expires}
	}
	for id := range l.events {
		o.events[id] = true
	}
	return o
}

func observePostgres(db *sql.DB) (observedLedger, error) {
	o := newObservedLedger()
	each := func(query string, scan func(*sql.Rows) error) error {
		rows, err := db.Query(query)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err := scan(rows); err != nil {
				return err
			}
		}
		return rows.Err()
	}
	return o, errors.Join(
		each(`SELECT path,unit_kind,strategy,funded,outstanding_cap,outstanding,used,spent FROM mesh_meter_accounts`, func(rows *sql.Rows) error {
			var k accountKey
			var a account
			err := rows.Scan(&k.path, &k.unit, &a.strategy, &a.funded, &a.cap, &a.outstanding, &a.used, &a.spent)
			o.accounts[k] = a
			return err
		}),
		each(`SELECT jti,unit_kind,has_cap,jti_cap,used,spent FROM mesh_meter_limits`, func(rows *sql.Rows) error {
			var k [2]string
			var hasCap bool
			var cap uint64
			var b budget
			err := rows.Scan(&k[0], &k[1], &hasCap, &cap, &b.used, &b.spent)
			if hasCap {
				b.cap = &cap
			}
			o.claims[k] = b
			return err
		}),
		each(`SELECT reservation_id,epoch,seq,spent,authorized,COALESCE(held,authorized),final,expired,expires_at,expires_submicro
			FROM mesh_meter_reservations`, func(rows *sql.Rows) error {
			var id string
			var submicro int
			var r observedReservation
			err := rows.Scan(&id, &r.epoch, &r.seq, &r.spent, &r.auth, &r.hold, &r.final, &r.expired, &r.expires, &submicro)
			r.expires = r.expires.Add(time.Duration(submicro))
			o.res[id] = r
			return err
		}),
		each(`SELECT usage_event_id FROM mesh_meter_usage_events`, func(rows *sql.Rows) error {
			var id string
			err := rows.Scan(&id)
			o.events[id] = true
			return err
		}),
	)
}

// check asserts conservation on the stored counters. The limits come first,
// so an error names the broken limit and not only a different sum.
func (m *ledgerModel) check(o observedLedger) error {
	for key, a := range m.accounts {
		got, ok := o.accounts[key]
		if !ok {
			return fmt.Errorf("account %v is missing", key)
		}
		used, spent, outstanding, err := m.sums(key)
		if err != nil {
			return fmt.Errorf("account %v: %w", key, err)
		}
		if used <= a.funded {
			a.debt = false
		}
		if got.spent > got.used {
			return fmt.Errorf("account %v: spent %d exceeds used %d", key, got.spent, got.used)
		}
		if prepaid(a.strategy) && !a.debt && max(got.used, used) > got.funded {
			return fmt.Errorf("account %v: used %d and holds of %d, funded %d", key, got.used, used, got.funded)
		}
		if got.cap > 0 && max(got.outstanding, outstanding) > got.cap {
			return fmt.Errorf("account %v: outstanding %d and grants of %d, cap %d", key, got.outstanding, outstanding, got.cap)
		}
		if want := (account{a.strategy, a.funded, a.cap, outstanding, used, spent}); got != want {
			return fmt.Errorf("account %v = %+v, want %+v", key, got, want)
		}
	}
	if len(o.accounts) != len(m.accounts) {
		return fmt.Errorf("%d accounts, want %d", len(o.accounts), len(m.accounts))
	}
	limits := 0
	for jti, c := range m.claims {
		for unit, cap := range c.caps {
			limits++
			got, ok := o.claims[[2]string{jti, unit}]
			if !ok || !sameCap(got.cap, cap) {
				return fmt.Errorf("token %s/%s lost its limit", jti, unit)
			}
			used, spent, err := m.claimSums(jti, unit)
			if err != nil {
				return fmt.Errorf("token %s/%s: %w", jti, unit, err)
			}
			if cap != nil && max(got.used, used) > *cap {
				return fmt.Errorf("token cap: %s/%s has used %d and holds of %d, cap %d", jti, unit, got.used, used, *cap)
			}
			if got.spent > got.used || got.used != used || got.spent != spent {
				return fmt.Errorf("token %s/%s used %d spent %d, want %d and %d", jti, unit, got.used, got.spent, used, spent)
			}
		}
	}
	if len(o.claims) != limits {
		return fmt.Errorf("%d token limits, want %d", len(o.claims), limits)
	}
	for _, r := range m.res {
		got, ok := o.res[r.id]
		want := observedReservation{r.epoch, r.seq, r.spent, r.auth, r.hold, r.final, r.expired, r.expires}
		if !r.final {
			got.hold = want.hold // The row stores a hold only after it closes.
		}
		if !ok || !got.expires.Equal(want.expires) {
			return fmt.Errorf("reservation of %s: expiry %v, want %v", r.req.RequestId, got.expires, want.expires)
		}
		got.expires = want.expires
		if got != want {
			return fmt.Errorf("reservation of %s = %+v, want %+v", r.req.RequestId, got, want)
		}
		if r.spent > r.hold || r.hold > r.grant || r.spent > r.auth {
			return fmt.Errorf("reservation of %s: spent %d, hold %d, authorized %d, grant %d", r.req.RequestId, r.spent, r.hold, r.auth, r.grant)
		}
	}
	if len(o.res) != len(m.res) {
		return fmt.Errorf("%d reservations, want %d", len(o.res), len(m.res))
	}
	if !maps.Equal(o.events, m.events) {
		return fmt.Errorf("usage events %v, want %v", o.events, m.events)
	}
	return nil
}

// ledgerCall is a command with its details. Reservations have an index,
// because each store creates its own reservation IDs.
type ledgerCall struct {
	op      ledgerOp
	reserve *meshv1.ReserveRequest
	settle  *meshv1.SettleRequest
	res     int // -1 selects all, or an unknown reservation
	advance time.Duration
	fund    accountSpec
	events  []*meshv1.UsageEvent
}

func (c *ledgerCall) String() string {
	out := string(c.op)
	switch {
	case c.reserve != nil:
		out += fmt.Sprintf(" {%v}", c.reserve)
	case c.settle != nil:
		out += fmt.Sprintf(" #%d {%v}", c.res, c.settle)
	case c.op == opClock:
		out += fmt.Sprintf(" +%v", c.advance)
	case c.op == opFund:
		out += fmt.Sprintf(" %+v", c.fund)
	case c.op == opRecord:
		out += fmt.Sprintf(" %v", c.events)
	case c.op == opExpire || c.op == opFence:
		out += fmt.Sprintf(" #%d", c.res)
	}
	return out
}

func (m *ledgerModel) pick(rng *rand.Rand, ok func(*modelReservation) bool) int {
	var found []int
	for i, r := range m.res {
		if ok(r) {
			found = append(found, i)
		}
	}
	if len(found) == 0 {
		return -1
	}
	return found[rng.IntN(len(found))]
}

// resolve chooses the details of a command. It returns nil if the command has
// no target in this state.
func (m *ledgerModel) resolve(cmd ledgerCmd, now time.Time) *ledgerCall {
	rng := rand.New(rand.NewPCG(cmd.Seed, 0))
	call := &ledgerCall{op: cmd.Op, res: -1}
	any := func(*modelReservation) bool { return true }
	active := func(r *modelReservation) bool { return !r.final }
	settled := func(r *modelReservation) bool { return len(r.history) > 0 }
	switch cmd.Op {
	case opReserve:
		call.reserve = m.resolveReserve(rng)
	case opReplayReserve:
		if call.res = m.pick(rng, any); call.res < 0 {
			return nil
		}
		q := proto.CloneOf(m.res[call.res].req)
		call.reserve = q
		switch rng.IntN(7) {
		case 0:
			q.TtlSeconds++ // Not part of the request identity.
		case 1:
			q.HolderId += "x"
		case 2:
			q.RequestedUnits += min(1, math.MaxUint64-q.RequestedUnits)
			q.CostBasis.PriceVersion = "p2"
		case 3:
			q.RequestHash = []byte("other")
		}
	case opSettle, opFinal:
		if call.res = m.pick(rng, active); call.res < 0 {
			return nil
		}
		call.settle = m.resolveSettle(rng, m.res[call.res], cmd.Op == opFinal)
	case opLate:
		call.res = m.pick(rng, func(r *modelReservation) bool {
			return len(r.open) > 0 && (r.final || r.epoch != r.openedAt || r.due(now))
		})
		if call.res < 0 {
			return nil
		}
		call.settle = m.resolveLate(rng, m.res[call.res])
	case opReplaySettle:
		if call.res = m.pick(rng, settled); call.res < 0 {
			return nil
		}
		history := m.res[call.res].history
		q := proto.CloneOf(history[len(history)-1])
		if rng.IntN(5) == 0 {
			q = proto.CloneOf(history[rng.IntN(len(history))])
		}
		call.settle = q
		switch rng.IntN(6) {
		case 0, 1:
			q.SettleSeq += rng.Uint64N(4)
			slices.Reverse(q.UsageEvents)
			slices.Reverse(q.UnresolvedAttemptIds)
		case 2:
			q.SpentUnits += min(1, math.MaxUint64-q.SpentUnits)
		}
	case opBadSettle:
		call.res = m.pick(rng, any)
		if call.res < 0 || rng.IntN(20) == 0 {
			call.res = -1
			call.settle = &meshv1.SettleRequest{FencingEpoch: 1, SettleSeq: 1}
			break
		}
		r := m.res[call.res]
		q := m.resolveSettle(rng, r, rng.IntN(2) == 0)
		call.settle = q
		switch rng.IntN(9) {
		case 0:
			q.SpentUnits = q.AuthorizedThroughUnits + 1
		case 1:
			q.AuthorizedThroughUnits = r.grant + 1
		case 2:
			q.SettleSeq = upTo(rng, r.seq)
		case 3:
			q.UnresolvedAttemptIds, q.UnresolvedWorstCaseUnits = []string{"d", "d"}, nil
		case 4:
			q.UnresolvedAttemptIds, q.UnresolvedWorstCaseUnits = []string{"d", "e"}, map[string]uint64{"d": 1}
		case 5:
			q.UnresolvedAttemptIds = []string{"d", "e"}
			q.UnresolvedWorstCaseUnits = map[string]uint64{"d": math.MaxUint64, "e": 2}
		case 6:
			q.FencingEpoch += 1 + rng.Uint64N(2)
		case 7:
			q.SpentUnits, q.UsageEvents = r.spent-min(r.spent, 1), nil
		case 8:
			q.UnresolvedAttemptIds, q.UnresolvedWorstCaseUnits = []string{"d"}, nil
			q.UsageEvents = []*meshv1.UsageEvent{{UsageEventId: m.next("e"), AttemptId: "d"}}
		}
	case opClock:
		call.advance = time.Duration(1 + rng.Int64N(int64(6*time.Second)))
		if i := m.pick(rng, func(r *modelReservation) bool { return !r.final && now.Before(r.expires) }); i >= 0 && rng.IntN(2) == 0 {
			// The exact expiry, or one nanosecond before it.
			call.advance = max(0, m.res[i].expires.Sub(now)-time.Duration(rng.IntN(2)))
		}
	case opExpire:
		if rng.IntN(4) != 0 {
			if call.res = m.pick(rng, any); call.res < 0 {
				return nil
			}
		}
	case opFence:
		if call.res = m.pick(rng, any); call.res < 0 {
			return nil
		}
		if i := m.pick(rng, func(r *modelReservation) bool { return !r.final && len(r.open) > 0 }); i >= 0 {
			call.res = i
		}
	case opFund:
		ids := fuzzPaths[rng.IntN(len(fuzzPaths))]
		call.fund = accountSpec{Subjects: subjects(ids...), UnitKind: credits}
		keys := pathKeys(call.fund.Subjects, credits)
		var before modelAccount
		if a := m.accounts[keys[len(keys)-1]]; a != nil {
			before = *a
		}
		call.fund.Balance = min(1+rng.Uint64N(200), math.MaxUint64-before.funded)
		if before.cap > 0 && rng.IntN(2) == 0 {
			// A lower cap can be under the grants that are already open.
			call.fund.OutstandingCap = before.cap + rng.Uint64N(20)
		}
		if prepaid(before.strategy) && rng.IntN(3) == 0 {
			call.fund.Strategy = []string{"bucket", "exact"}[rng.IntN(2)]
		}
	case opRecord:
		e := &meshv1.UsageEvent{UsageEventId: m.next("e"), ActorUid: "a", ActivationId: fmt.Sprint("x", rng.IntN(2))}
		e.Kind = &meshv1.UsageEvent_Infra{Infra: &meshv1.InfraUsage{CpuMs: rng.Uint64N(100)}}
		if known := slices.Sorted(maps.Keys(m.events)); len(known) > 0 && rng.IntN(3) == 0 {
			e.UsageEventId = known[rng.IntN(len(known))]
		}
		call.events = []*meshv1.UsageEvent{e}
	}
	return call
}

func (m *ledgerModel) resolveReserve(rng *rand.Rand) *meshv1.ReserveRequest {
	q := &meshv1.ReserveRequest{
		RequestId: m.next("q"), HolderId: "h0", UnitKind: credits, TtlSeconds: 1 + rng.Uint32N(20),
		Subjects:  subjects(fuzzPaths[rng.IntN(len(fuzzPaths))]...),
		CostBasis: &meshv1.CostBasis{Model: "model-1"},
	}
	if rng.IntN(8) == 0 {
		q.UnitKind = executionUnits
		q.Subjects = subjects(fuzzPaths[rng.IntN(2)]...)
	}
	if rng.IntN(5) < 3 {
		q.Jti = proto.String(fmt.Sprint("j", rng.IntN(4)))
		if rng.IntN(4) != 0 {
			q.JtiCap = proto.Uint64([]uint64{0, 1, 5, 20, 20, 60, 60, 200, math.MaxUint64}[rng.IntN(9)])
		}
		if c := m.claims[*q.Jti]; c != nil {
			q.HolderId, q.RequestHash, q.Subjects, q.CostBasis = c.holder, c.hash, c.subjects, c.basis
			if cap, ok := c.caps[q.UnitKind]; ok && rng.IntN(12) != 0 {
				q.JtiCap = cap
			}
			q = proto.CloneOf(q)
			switch rng.IntN(25) {
			case 0:
				q.HolderId = "h1"
			case 1:
				q.RequestHash = []byte("other")
			case 2:
				q.CostBasis.InputTokensEst++
			case 3:
				q.Subjects = subjects("t0", "c0", "a1")
			}
		} else if rng.IntN(2) == 0 {
			q.RequestHash = []byte("hash")
		}
	}
	balance, limit, _, _ := m.allowance(pathKeys(q.Subjects, q.UnitKind))
	free := min(balance, limit)
	if q.JtiCap != nil {
		used, _, _ := m.claimSums(*q.Jti, q.UnitKind)
		free = min(free, *q.JtiCap-min(*q.JtiCap, used))
	}
	switch n := rng.IntN(20); {
	case n < 10:
		q.MinUnits = 1 + rng.Uint64N(4)
	case n < 15:
		q.MinUnits = 1 + rng.Uint64N(40)
	case n < 17:
		q.MinUnits = max(1, free) // The last unit fits.
	case n < 19:
		q.MinUnits = free + min(1, math.MaxUint64-free) // One unit too many.
	default:
		q.MinUnits = math.MaxUint64
	}
	extra := []uint64{0, rng.Uint64N(20), rng.Uint64N(200), math.MaxUint64}[rng.IntN(4)]
	q.RequestedUnits = q.MinUnits + min(extra, math.MaxUint64-q.MinUnits)
	if rng.IntN(4) == 0 {
		q.BucketPct = proto.Uint32(1 + rng.Uint32N(25))
	}
	switch rng.IntN(60) {
	case 0:
		q.MinUnits = 0
	case 1:
		q.BucketPct = proto.Uint32(26)
	case 2:
		q.RequestedUnits = q.MinUnits - 1
	}
	return q
}

func (m *ledgerModel) resolveSettle(rng *rand.Rand, r *modelReservation, final bool) *meshv1.SettleRequest {
	q := &meshv1.SettleRequest{
		FencingEpoch: r.epoch, SettleSeq: r.seq + 1 + rng.Uint64N(2), Final: final,
		AuthorizedThroughUnits: r.grant,
	}
	if rng.IntN(3) != 0 {
		q.AuthorizedThroughUnits = r.auth + upTo(rng, r.grant-r.auth)
	}
	if q.SpentUnits = r.spent; rng.IntN(3) != 0 {
		q.SpentUnits += upTo(rng, q.AuthorizedThroughUnits-r.spent)
	}
	for _, id := range r.open {
		if rng.IntN(5) < 3 {
			q.UnresolvedAttemptIds = append(q.UnresolvedAttemptIds, id)
			continue
		}
		e := &meshv1.UsageEvent{UsageEventId: m.next("e"), AttemptId: id}
		if rng.IntN(3) == 0 {
			e.Subjects = r.req.Subjects
		}
		q.UsageEvents = append(q.UsageEvents, e)
	}
	for range rng.IntN(3) {
		q.UnresolvedAttemptIds = append(q.UnresolvedAttemptIds, m.next("a"))
	}
	if rng.IntN(3) != 0 {
		left := q.AuthorizedThroughUnits - q.SpentUnits
		n := uint64(len(q.UnresolvedAttemptIds))
		if n > left { // Each open attempt needs at least one unit.
			n = left
			q.UnresolvedAttemptIds = q.UnresolvedAttemptIds[:n]
		}
		q.UnresolvedWorstCaseUnits = make(map[string]uint64)
		for _, id := range q.UnresolvedAttemptIds {
			q.UnresolvedWorstCaseUnits[id] = 1 + upTo(rng, left/n-1)
		}
	}
	return q
}

func (m *ledgerModel) resolveLate(rng *rand.Rand, r *modelReservation) *meshv1.SettleRequest {
	q := &meshv1.SettleRequest{
		FencingEpoch: r.openedAt, SettleSeq: r.seq + 1 + rng.Uint64N(3),
		AuthorizedThroughUnits: r.auth, Final: rng.IntN(2) == 0,
	}
	open := slices.Clone(r.open)
	rng.Shuffle(len(open), func(i, j int) { open[i], open[j] = open[j], open[i] })
	limit := r.auth
	if r.final {
		limit = r.hold
	}
	allowed := limit - r.spent
	var sum uint64
	for _, id := range open[:1+rng.IntN(len(open))] {
		sum += r.amounts[id]
		q.UsageEvents = append(q.UsageEvents, &meshv1.UsageEvent{UsageEventId: m.next("e"), AttemptId: id, Subjects: r.req.Subjects})
	}
	if len(r.amounts) > 0 {
		allowed = min(allowed, sum)
	}
	q.SpentUnits = r.spent + upTo(rng, allowed)
	switch rng.IntN(16) {
	case 0: // One unit more than the attempts can hold.
		q.SpentUnits = r.spent + allowed + min(1, math.MaxUint64-r.spent-allowed)
		q.AuthorizedThroughUnits = max(q.SpentUnits, r.auth)
	case 1:
		q.UsageEvents[0].AttemptId = "forged"
	case 2:
		q.UsageEvents[0].Subjects = subjects("t9")
	case 3:
		q.UsageEvents = append(q.UsageEvents, &meshv1.UsageEvent{UsageEventId: m.next("e"), AttemptId: q.UsageEvents[0].AttemptId})
	case 4:
		q.UsageEvents = nil
	case 5:
		q.FencingEpoch++
	}
	return q
}

// ledgerWorld is one real store and the reference model of that store.
type ledgerWorld struct {
	name  string
	s     *server
	m     *ledgerModel
	now   time.Time
	sweep func(time.Time) error
	// PostgreSQL closes only the due leases that can block a reservation.
	scoped  bool
	observe func() (observedLedger, error)
	seen    map[string]int
}

func newLedgerWorld(name string, s *server, cfg ledgerConfig, seen map[string]int) *ledgerWorld {
	w := &ledgerWorld{name: name, s: s, m: newLedgerModel(cfg), now: fuzzStart, seen: seen}
	s.now = func() time.Time { return w.now }
	return w
}

func memoryWorld(cfg ledgerConfig, seen map[string]int) (*ledgerWorld, error) {
	s, err := newServer(fixture{BucketPct: &cfg.pct, Accounts: cfg.accounts})
	if err != nil {
		return nil, err
	}
	w := newLedgerWorld("memory", s, cfg, seen)
	w.sweep = func(now time.Time) error { s.ledger.sweep(now); return nil }
	w.observe = func() (observedLedger, error) { return observeMemory(s.ledger), nil }
	return w, nil
}

func (w *ledgerWorld) count(name string, when bool) {
	if when {
		w.seen[name]++
	}
}

// step runs one call and checks the store. The result has every part of the
// reply that must be equal in all stores.
func (w *ledgerWorld) step(call *ledgerCall) (string, error) {
	ctx := context.Background()
	out := ""
	var settled *modelReservation
	var settledBefore modelReservation
	var settlement *meshv1.SettleRequest
	var ack *meshv1.SettleResponse
	var ackErr error
	switch call.op {
	case opClock:
		w.now = w.now.Add(call.advance)
	case opReserve, opReplayReserve:
		w.expireForReserve(call.reserve)
		resp, err := w.s.Reserve(ctx, proto.CloneOf(call.reserve))
		out = fmt.Sprintf("%v %d %v", status.Code(err), resp.GetGrantedUnits(), resp.GetExpiresAt().AsTime())
		if err := w.reserved(call.reserve, resp, err); err != nil {
			return out, err
		}
	case opSettle, opFinal, opLate, opReplaySettle, opBadSettle:
		q := proto.CloneOf(call.settle)
		q.ReservationId = "unknown"
		if call.res >= 0 {
			settled = w.m.res[call.res]
			q.ReservationId = settled.id
			if settled.due(w.now) {
				w.m.expire(settled)
				w.count("expiry at settlement", true)
			}
			settledBefore = *settled
		}
		ack, ackErr = w.s.Settle(ctx, proto.CloneOf(q))
		out = fmt.Sprintf("%v %d %d %t %v", status.Code(ackErr), ack.GetSettleSeq(), ack.GetAuthorizedThroughUnits(), ack.GetFinal(), ack.GetExpiresAt().AsTime())
		if settled == nil && status.Code(ackErr) != codes.NotFound {
			return out, fmt.Errorf("unknown reservation: %v", ackErr)
		}
		settlement = q
	case opSweep:
		if err := w.sweep(w.now); err != nil {
			return out, err
		}
		w.expireDue(func(*modelReservation) bool { return true })
	case opExpire:
		id := ""
		for i, r := range w.m.res {
			if call.res < 0 || i == call.res {
				w.m.expire(r)
				if call.res >= 0 {
					id = r.id
				}
			}
		}
		if err := w.s.store.expireReservations(ctx, id); err != nil {
			return out, err
		}
	case opFence:
		r := w.m.res[call.res]
		r.epoch++
		if epoch, err := w.s.store.fence(ctx, r.id); err != nil || epoch != r.epoch {
			return out, fmt.Errorf("fence = %d, %v, want %d", epoch, err, r.epoch)
		}
	case opFund:
		if err := w.s.store.fund(ctx, call.fund); err != nil {
			return out, err
		}
		w.m.fund(call.fund)
	case opRecord:
		if _, err := w.s.EmitUsage(ctx, &meshv1.EmitUsageRequest{UsageEvents: call.events}); err != nil {
			return out, err
		}
		for _, e := range call.events {
			w.m.events[e.UsageEventId] = true
		}
	case opSnapshot:
		got, err := w.s.snapshot(ctx)
		if err != nil {
			return out, err
		}
		w.expireDue(func(*modelReservation) bool { return true })
		if err := w.m.checkSnapshot(got); err != nil {
			return out, err
		}
		out = fmt.Sprintf("%+v", got)
	}
	got, err := w.observe()
	if err != nil {
		return out, err
	}
	if settled != nil {
		if err := w.settled(settled, settledBefore, settlement, ack, ackErr, got.res[settled.id]); err != nil {
			return out, err
		}
	}
	return out, w.m.check(got)
}

func (w *ledgerWorld) expireDue(ok func(*modelReservation) bool) {
	for _, r := range w.m.res {
		if r.due(w.now) && ok(r) {
			w.m.expire(r)
			w.count("expiry", true)
		}
	}
}

func (w *ledgerWorld) expireForReserve(q *meshv1.ReserveRequest) {
	if w.scoped && validateReserve(q) != nil {
		return // PostgreSQL refuses an invalid request before the sweep.
	}
	keys := pathKeys(q.Subjects, q.UnitKind)
	w.expireDue(func(r *modelReservation) bool {
		return !w.scoped || (q.Jti != nil && r.req.Jti != nil && r.jti() == *q.Jti) ||
			slices.ContainsFunc(r.keys, func(k accountKey) bool { return slices.Contains(keys, k) })
	})
}

func (w *ledgerWorld) reserved(q *meshv1.ReserveRequest, resp *meshv1.ReserveResponse, err error) error {
	if prev := w.m.find(q.RequestId); prev != nil {
		same := proto.CloneOf(q)
		same.TtlSeconds = prev.req.TtlSeconds
		if !proto.Equal(same, prev.req) {
			w.count("request conflict", err != nil)
			if err == nil {
				return errors.New("a conflicting request ID got a grant")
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
		w.count("exhausted", status.Code(err) == codes.ResourceExhausted)
		w.count("token conflict", status.Code(err) == codes.AlreadyExists)
		w.count("invalid request", status.Code(err) == codes.InvalidArgument)
		if q.JtiCap != nil && status.Code(err) == codes.ResourceExhausted {
			used, _, _ := w.m.claimSums(*q.Jti, q.UnitKind)
			w.count("token cap reached", used > 0 && used+q.MinUnits > *q.JtiCap)
		}
		return nil
	}
	if err := w.m.permitGrant(q, resp.GrantedUnits); err != nil {
		return err
	}
	_, _, strategy, _ := w.m.allowance(pathKeys(q.Subjects, q.UnitKind))
	w.count("grant", true)
	w.count(strategy+" grant", true)
	w.count("three level grant", len(q.Subjects) == 3)
	if q.Jti != nil {
		used, _, _ := w.m.claimSums(*q.Jti, q.UnitKind)
		w.count("shared token grant", used > 0)
	}
	w.m.addGrant(q, resp, w.now)
	r := w.m.res[len(w.m.res)-1]
	if resp.FencingEpoch != 1 || resp.ReservationId == "" || !resp.ExpiresAt.AsTime().Equal(r.expires) {
		return fmt.Errorf("invalid grant %v", resp)
	}
	return nil
}

// settled compares the committed row with the reply. A fenced reply can still
// charge late usage, so only the row shows if the settlement had an effect.
func (w *ledgerWorld) settled(r *modelReservation, before modelReservation, q *meshv1.SettleRequest, ack *meshv1.SettleResponse, err error, row observedReservation) error {
	stale := q.FencingEpoch != r.epoch
	replay := sameSettlement(q, r.last())
	switch {
	case row.seq != r.seq:
		if err := w.m.settle(r, q, w.now); err != nil {
			return fmt.Errorf("committed settlement: %w", err)
		}
		if r.hold > before.hold || r.spent < before.spent {
			return fmt.Errorf("settlement moved the hold from %d to %d and spent from %d to %d", before.hold, r.hold, before.spent, r.spent)
		}
		if stale && status.Code(err) != codes.FailedPrecondition || !stale && err != nil {
			return fmt.Errorf("committed settlement returned %v", err)
		}
		late := stale || before.final
		w.count("fenced late usage", stale)
		w.count("late usage after expiry", late && before.expired)
		w.count("late usage after a final", late && before.final && !before.expired)
		w.count("late usage before a final", late && !before.final)
		w.count("clean final", !late && r.final && len(r.open) == 0)
		w.count("final with open attempts", !late && r.final && len(r.open) > 0)
		w.count("open attempts without amounts", !late && len(r.open) > 0 && len(r.amounts) == 0)
		w.count("incremental settlement", !late && !r.final && before.seq > 0)
	case err == nil && !replay:
		return errors.New("the ledger acknowledged a settlement that it did not commit")
	case err != nil && replay && !stale:
		return fmt.Errorf("exact replay returned %v", err)
	default:
		w.count("settlement replay", replay)
		w.count("final replay with a higher sequence", replay && err == nil && q.SettleSeq > r.seq)
		w.count("refused settlement", !replay)
		w.count("refused stale epoch", !replay && stale)
	}
	if err == nil && (ack.SettleSeq != r.seq || ack.AuthorizedThroughUnits != r.auth || ack.Final != r.final || !ack.ExpiresAt.AsTime().Equal(r.expires)) {
		return fmt.Errorf("acknowledgement %v does not match the reservation", ack)
	}
	return nil
}

func (m *ledgerModel) checkSnapshot(got snapshot) error {
	want := snapshot{Balances: map[string]json.Number{}, TotalDebited: map[string]uint64{}, JTISpent: map[string]uint64{}}
	for key, a := range m.accounts {
		used, spent, _, err := m.sums(key)
		if err != nil {
			return err
		}
		name := key.path + "|" + key.unit
		want.Balances[name] = json.Number(strconv.FormatUint(a.funded-min(a.funded, used), 10))
		if used > a.funded {
			want.Balances[name] = json.Number("-" + strconv.FormatUint(used-a.funded, 10))
		}
		want.TotalDebited[name] = spent
	}
	for jti, c := range m.claims {
		for unit := range c.caps {
			name := jti
			if len(c.caps) > 1 {
				name += "|" + unit
			}
			_, want.JTISpent[name], _ = m.claimSums(jti, unit)
		}
	}
	for _, r := range m.res {
		if !r.final {
			want.ActiveReservations++
		}
	}
	if !maps.Equal(got.Balances, want.Balances) || !maps.Equal(got.TotalDebited, want.TotalDebited) ||
		!maps.Equal(got.JTISpent, want.JTISpent) || got.ActiveReservations != want.ActiveReservations || got.UsageEventCount != len(m.events) {
		return fmt.Errorf("snapshot %+v, want %+v and %d events", got, want, len(m.events))
	}
	return nil
}

type openWorld func(ledgerConfig, map[string]int) (*ledgerWorld, error)

// runLedger sends the same calls to each store and compares the replies.
func runLedger(cfg ledgerConfig, cmds []ledgerCmd, seen map[string]int, open ...openWorld) (trace []string, err error) {
	var worlds []*ledgerWorld
	for i, fn := range open {
		counts := seen
		if i > 0 {
			counts = map[string]int{}
		}
		w, err := fn(cfg, counts)
		if err != nil {
			return nil, err
		}
		worlds = append(worlds, w)
	}
	// Every run ends with the same full expiry and snapshot.
	for _, cmd := range slices.Concat(cmds, []ledgerCmd{{opSnapshot, 0}, {opExpire, 7}, {opSnapshot, 0}}) {
		call := worlds[0].m.resolve(cmd, worlds[0].now)
		if call == nil {
			continue
		}
		var first string
		for i, w := range worlds {
			got, err := w.step(call)
			if i == 0 {
				first = got
				trace = append(trace, fmt.Sprintf("%v -> %s", call, got))
			}
			if err != nil {
				return trace, fmt.Errorf("%s: %w", w.name, err)
			}
			if got != first {
				return trace, fmt.Errorf("%s replied %q and %s replied %q", worlds[0].name, first, w.name, got)
			}
		}
	}
	return trace, nil
}

func fuzzLedger(t *testing.T, seeds uint64, open ...openWorld) map[string]int {
	t.Helper()
	seen := make(map[string]int)
	first := fuzzEnv(t, "MESH_LEDGER_FUZZ_SEED", 1)
	for seed := first; seed-first < seeds; seed++ {
		cfg, cmds := generateLedger(seed)
		if _, err := runLedger(cfg, cmds, seen, open...); err != nil {
			fails := func(cmds []ledgerCmd) bool {
				_, err := runLedger(cfg, cmds, map[string]int{}, open...)
				return err != nil
			}
			small := shrink(cmds, 20*time.Second, fails)
			trace, last := runLedger(cfg, small, map[string]int{}, open...)
			t.Fatalf("seed %d: %v\n%d commands remain after shrinking: %v\nMESH_LEDGER_FUZZ_SEED=%d MESH_LEDGER_FUZZ_SEEDS=1\nbucket_pct %d, accounts %+v\n%s\ncommands: %#v",
				seed, err, len(small), last, seed, cfg.pct, cfg.accounts, strings.Join(trace, "\n"), small)
		}
	}
	t.Logf("%d seeds from %d: %v", seeds, first, seen)
	return seen
}

func wantCoverage(t *testing.T, seeds, enough uint64, seen map[string]int, names ...string) {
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

func TestLedgerStatefulConservation(t *testing.T) {
	seeds := fuzzEnv(t, "MESH_LEDGER_FUZZ_SEEDS", 200)
	seen := fuzzLedger(t, seeds, memoryWorld)
	wantCoverage(t, seeds, 100, seen,
		"grant", "bucket grant", "exact grant", "postpaid grant", "three level grant", "shared token grant",
		"exhausted", "token cap reached", "request conflict", "token conflict", "invalid request", "replay",
		"incremental settlement", "clean final", "final with open attempts", "open attempts without amounts",
		"settlement replay", "final replay with a higher sequence", "refused settlement", "refused stale epoch",
		"expiry", "expiry at settlement", "fenced late usage", "late usage after expiry", "late usage after a final", "late usage before a final")
}

// postgresWorlds shares one database. Each run starts with empty tables.
func postgresWorlds(t *testing.T) openWorld {
	t.Helper()
	s := postgresServer(t, postgresDSN(t))
	p := s.store.(*postgresStore)
	return func(cfg ledgerConfig, seen map[string]int) (*ledgerWorld, error) {
		if _, err := p.db.Exec(`TRUNCATE mesh_meter_accounts, mesh_meter_jti_claims, mesh_meter_limits,
			mesh_meter_reservations, mesh_meter_usage_events, mesh_meter_infra_cpu`); err != nil {
			return nil, err
		}
		p.bucketPct = cfg.pct
		for _, spec := range cfg.accounts {
			if err := p.fund(context.Background(), spec); err != nil {
				return nil, err
			}
		}
		w := newLedgerWorld("postgres", s, cfg, seen)
		w.scoped = true
		w.sweep = func(now time.Time) error { return p.sweepBatch(context.Background(), now, 128) }
		w.observe = func() (observedLedger, error) { return observePostgres(p.db) }
		return w, nil
	}
}

func TestPostgresLedgerStatefulConservation(t *testing.T) {
	seeds := min(16, fuzzEnv(t, "MESH_LEDGER_FUZZ_SEEDS", 16))
	seen := fuzzLedger(t, seeds, memoryWorld, postgresWorlds(t))
	wantCoverage(t, seeds, 16, seen, "grant", "exhausted", "replay", "clean final", "expiry", "fenced late usage")
}

func raceRequest(id, jti string) *meshv1.ReserveRequest {
	q := request(id)
	q.MinUnits, q.Jti, q.JtiCap = 7, proto.String(jti), proto.Uint64(10)
	q.Subjects = subjects("t0", "c0")
	return q
}

var raceConfig = ledgerConfig{pct: 10, accounts: []accountSpec{
	{Subjects: subjects("t0"), UnitKind: credits, Balance: 1000, Strategy: "exact"},
	{Subjects: subjects("t0", "c0"), UnitKind: credits, Balance: 1000, Strategy: "exact"},
}}

// unlockedTx is a transaction that reads its claims without a lock. The
// accounts and the claims come from one committed state.
func unlockedTx(l *ledger) *ledger {
	tx := newLedger(l.bucketPct)
	for k, a := range l.accounts {
		row := *a
		tx.accounts[k] = &row
	}
	for id, c := range l.claims {
		row := *c
		row.limits = make(map[string]*budget)
		for unit, b := range c.limits {
			limit := *b
			row.limits[unit] = &limit
		}
		tx.claims[id] = &row
	}
	return tx
}

// Two pods race for one capped token, as in
// specs/spend_conservation/spend_conservation_bug_no_jti_lock.cfg. Without the
// claim lock both read an empty claim, and the checker must see it. The real
// ledgers must pass the same checker.
func TestNoJTILockViolatesCap(t *testing.T) {
	for _, write := range []string{"lost update", "increment"} {
		t.Run(write, func(t *testing.T) {
			w, err := memoryWorld(raceConfig, map[string]int{})
			if err != nil {
				t.Fatal(err)
			}
			base := w.s.ledger
			txs := []*ledger{unlockedTx(base), unlockedTx(base)}
			var violation error
			for i, tx := range txs {
				q := raceRequest(fmt.Sprint("race", i), "token")
				resp, err := tx.reserve(q, w.now)
				if err != nil {
					t.Fatalf("the unlocked transaction %d did not read an empty claim: %v", i, err)
				}
				violation = errors.Join(violation, w.m.permitGrant(q, resp.GrantedUnits))
				w.m.addGrant(q, resp, w.now)
				// The account rows keep their locks, so only the claim is wrong.
				for k, a := range tx.accounts {
					base.accounts[k].used += a.used
					base.accounts[k].outstanding += a.outstanding
				}
				if c := base.claims["token"]; c != nil && write == "increment" {
					c.limits[credits].used += tx.claims["token"].limits[credits].used
				} else {
					base.claims["token"] = tx.claims["token"]
				}
				maps.Copy(base.reservations, tx.reservations)
				maps.Copy(base.active, tx.active)
				maps.Copy(base.requests, tx.requests)
			}
			if violation == nil || !strings.Contains(violation.Error(), "token cap: grant 7 with 7 of 10 in use") {
				t.Fatalf("the model permitted the second grant: %v", violation)
			}
			if err := w.m.check(observeMemory(base)); err == nil || !strings.Contains(err.Error(), "token cap: token/") {
				t.Fatalf("the checker missed the cap violation: %v", err)
			}
		})
	}
	for name, open := range map[string]openWorld{"memory": memoryWorld, "postgres": postgresWorlds(t)} {
		t.Run(name, func(t *testing.T) {
			w, err := open(raceConfig, map[string]int{})
			if err != nil {
				t.Fatal(err)
			}
			for round := range 20 {
				var qs [2]*meshv1.ReserveRequest
				var resps [2]*meshv1.ReserveResponse
				var errs [2]error
				start := make(chan struct{})
				var wg sync.WaitGroup
				for i := range qs {
					qs[i] = raceRequest(fmt.Sprintf("race%d-%d", round, i), fmt.Sprint("token", round))
					wg.Go(func() {
						<-start
						resps[i], errs[i] = w.s.Reserve(t.Context(), qs[i])
					})
				}
				close(start)
				wg.Wait()
				grants := 0
				for i, q := range qs {
					if errs[i] != nil {
						checkCode(t, errs[i], codes.ResourceExhausted)
						continue
					}
					grants++
					if err := w.reserved(q, resps[i], nil); err != nil {
						t.Fatal(err)
					}
				}
				got, err := w.observe()
				if err != nil {
					t.Fatal(err)
				}
				if err := w.m.check(got); err != nil || grants != 1 {
					t.Fatalf("round %d: %d grants, %v", round, grants, err)
				}
			}
			if w.scoped {
				// The schema is the last guard on the same limit.
				_, err := w.s.store.(*postgresStore).db.Exec(`UPDATE mesh_meter_limits SET used=used+7 WHERE jti='token0'`)
				if e := (*pq.Error)(nil); !errors.As(err, &e) || e.Code != "23514" {
					t.Fatalf("the schema accepted a used counter above the cap: %v", err)
				}
			}
		})
	}
}
