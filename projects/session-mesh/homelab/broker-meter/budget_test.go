// invariant: FACT-12
package main

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	meshv1 "github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/pgtest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const (
	testPool = "tenant=t1/factory-pool"
	featureA = testPool + "/feature=A"
	featureB = testPool + "/feature=B"
	itemA1   = featureA + "/wi=1"
	itemA2   = featureA + "/wi=2"
	itemB1   = featureB + "/wi=1"
	fastItem = testPool + "/wi=9"
)

// envelopeFixture has a pool of 1000 units without a daily budget. The other
// accounts of a call never limit it.
type envelopeFixture struct {
	db       *sql.DB
	conn     *sql.DB
	key      ed25519.PrivateKey
	verifier *chargeVerifier
}

func newEnvelopeFixture(t *testing.T) *envelopeFixture {
	t.Helper()
	_, db, _ := postgresFixture(t)
	key, set := keyPair(t, "k")
	verifier, err := newChargeVerifier(set, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`UPDATE factory_v2.mesh_meter_accounts SET funded=1000000000 WHERE path LIKE 'tenant=t1%'`,
		`UPDATE factory_v2.turn_grant SET max_concurrency=0,max_spend_micros=1000000000`,
		`INSERT INTO factory_v2.mesh_meter_accounts(path,funded) VALUES('` + testPool + `',1000)`,
	} {
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	return &envelopeFixture{db, openMeterRole(t, db), key, verifier}
}

func (f *envelopeFixture) replica() *bridge {
	b := newBridge(postgresLedger{f.conn}, f.verifier, "", func(context.Context, UsageEnvelope) error { return nil })
	b.auth.local = true
	return b
}

// call builds one request that spends from the envelope.
func (f *envelopeFixture) call(t *testing.T, envelope, id string, units uint64) (context.Context, *meshv1.ReserveRequest) {
	t.Helper()
	subjects := []chargeSubject{{"tenant", "t1"}, {"zone", "coder"}}
	for part := range strings.SplitSeq(strings.TrimPrefix(envelope, testPool+"/"), "/") {
		kind, name, _ := strings.Cut(part, "=")
		subjects = append(subjects, chargeSubject{kind, name})
	}
	subjects = append(subjects, chargeSubject{"actor", "worker"}, chargeSubject{"actor_uid", "uid1"})
	return appCall{id: id, units: units, subjects: subjects}.request(t, f.key)
}

type envelope struct{ funded, used, allocated int64 }

func (f *envelopeFixture) read() (map[string]envelope, error) {
	rows, err := f.db.Query(`SELECT path,funded,used,allocated FROM factory_v2.mesh_meter_accounts WHERE path LIKE $1`, testPool+"%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]envelope)
	for rows.Next() {
		var path string
		var e envelope
		if err := rows.Scan(&path, &e.funded, &e.used, &e.allocated); err != nil {
			return nil, err
		}
		out[path] = e
	}
	return out, rows.Err()
}

func parentOf(path string) string { return path[:strings.LastIndex(path, "/")] }

// conserved checks one snapshot. The funds of the whole tree equal the funds of
// the pool, and each unit is spent, free or in one child.
func conserved(tree map[string]envelope, pool int64) error {
	if got := tree[testPool].funded; got != pool {
		return fmt.Errorf("the pool has %d units, want %d", got, pool)
	}
	children := make(map[string]int64)
	var used, free int64
	for path, e := range tree {
		if path != testPool {
			children[parentOf(path)] += e.funded
		}
		if e.used < 0 || e.allocated < 0 || e.used+e.allocated > e.funded {
			return fmt.Errorf("%s is overdrawn: %+v", path, e)
		}
		used, free = used+e.used, free+e.funded-e.used-e.allocated
	}
	for path, e := range tree {
		if children[path] != e.allocated {
			return fmt.Errorf("%s allocated %d, but its children have %d", path, e.allocated, children[path])
		}
	}
	if used+free != pool {
		return fmt.Errorf("%d used and %d free units, want %d", used, free, pool)
	}
	return nil
}

func (f *envelopeFixture) want(t *testing.T, want map[string]envelope) {
	t.Helper()
	got, err := f.read()
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("envelopes = %+v, %v, want %+v", got, err, want)
	}
}

func allocate(id, parent, child string, units uint64) *meshv1.AllocateRequest {
	return &meshv1.AllocateRequest{RequestId: id, ParentPath: parent, ChildPath: child, AmountUnits: units, Reason: "size S"}
}

func transfer(id, from, to string, units uint64) *meshv1.TransferRequest {
	return &meshv1.TransferRequest{RequestId: id, FromPath: from, ToPath: to, AmountUnits: units, Reason: "top up"}
}

func reclaim(id, child string) *meshv1.ReclaimRequest {
	return &meshv1.ReclaimRequest{RequestId: id, ChildPath: child, ParentPath: parentOf(child), Reason: "done"}
}

func TestPostgresBudgetMoves(t *testing.T) {
	f := newEnvelopeFixture(t)
	b, other, ctx := f.replica(), f.replica(), t.Context()
	first, err := b.Allocate(ctx, allocate("a", testPool, featureA, 600))
	code(t, err, codes.OK)
	if p, c := first.Parent, first.Child; p.Path != testPool || p.Allocated != 600 || p.Available != 400 || c.Path != featureA || c.Funded != 600 || c.Available != 600 {
		t.Fatalf("allocate = %v", first)
	}
	for _, q := range []*meshv1.AllocateRequest{
		allocate("b", testPool, featureB, 100), allocate("a1", featureA, itemA1, 200), allocate("b1", featureB, itemB1, 40),
	} {
		_, err = b.Allocate(ctx, q)
		code(t, err, codes.OK)
	}
	f.want(t, map[string]envelope{
		testPool: {1000, 0, 700}, featureA: {600, 0, 200}, itemA1: {200, 0, 0}, featureB: {100, 0, 40}, itemB1: {40, 0, 0},
	})

	// A replay moves nothing, also at another replica and after more moves.
	again, err := other.Allocate(ctx, allocate("a", testPool, featureA, 600))
	code(t, err, codes.OK)
	if !proto.Equal(first, again) {
		t.Fatalf("replay = %v, want %v", again, first)
	}
	changed := allocate("a", testPool, featureA, 600)
	changed.Reason = "other"
	for _, q := range []*meshv1.AllocateRequest{allocate("a", testPool, featureA, 601), allocate("a", testPool, featureB, 600), changed} {
		_, err = b.Allocate(ctx, q)
		code(t, err, codes.AlreadyExists)
	}
	_, err = b.Transfer(ctx, transfer("a", testPool, featureA, 600))
	code(t, err, codes.AlreadyExists)

	// Between cousins the units pass through both parents.
	moved, err := b.Transfer(ctx, transfer("t", itemA1, itemB1, 50))
	code(t, err, codes.OK)
	if moved.Source.Available != 150 || moved.Destination.Available != 90 {
		t.Fatalf("transfer = %v", moved)
	}
	f.want(t, map[string]envelope{
		testPool: {1000, 0, 700}, featureA: {550, 0, 150}, itemA1: {150, 0, 0}, featureB: {150, 0, 90}, itemB1: {90, 0, 0},
	})
	// A top-up from the parent, and one from the pool past the feature.
	for _, q := range []*meshv1.TransferRequest{transfer("t2", featureA, itemA1, 400), transfer("t3", testPool, itemB1, 300)} {
		_, err = b.Transfer(ctx, q)
		code(t, err, codes.OK)
	}
	full := map[string]envelope{
		testPool: {1000, 0, 1000}, featureA: {550, 0, 550}, itemA1: {550, 0, 0}, featureB: {450, 0, 390}, itemB1: {390, 0, 0},
	}
	f.want(t, full)

	// Nothing is left, and a refused move opens no account.
	_, err = b.Allocate(ctx, allocate("x", testPool, fastItem, 1))
	code(t, err, codes.ResourceExhausted)
	_, err = b.Transfer(ctx, transfer("x", featureA, itemB1, 1))
	code(t, err, codes.ResourceExhausted)
	_, err = b.Transfer(ctx, transfer("x", itemA1, itemA2, 1))
	code(t, err, codes.NotFound)
	_, err = b.Allocate(ctx, allocate("x", testPool+"/feature=C", testPool+"/feature=C/wi=1", 1))
	code(t, err, codes.NotFound)
	_, err = b.Reclaim(ctx, reclaim("x", fastItem))
	code(t, err, codes.NotFound)
	f.want(t, full)

	// A refused request ID is still free.
	back, err := b.Reclaim(ctx, reclaim("x", itemA1))
	code(t, err, codes.OK)
	if back.ReclaimedUnits != 550 || back.Child.Funded != 0 || back.Parent.Available != 550 {
		t.Fatalf("reclaim = %v", back)
	}
	replay, err := other.Reclaim(ctx, reclaim("x", itemA1))
	code(t, err, codes.OK)
	if !proto.Equal(back, replay) {
		t.Fatalf("replay = %v, want %v", replay, back)
	}
	balance, err := b.GetBalance(ctx, &meshv1.GetBalanceRequest{Path: featureB})
	code(t, err, codes.OK)
	if a := balance.Balance; a.Path != featureB || a.Funded != 450 || a.Used != 0 || a.Allocated != 390 || a.Available != 60 || a.DailyBudget != 0 || a.RefilledAt.AsTime().IsZero() {
		t.Fatalf("balance = %v", a)
	}
	_, err = b.GetBalance(ctx, &meshv1.GetBalanceRequest{Path: fastItem})
	code(t, err, codes.NotFound)

	// Each committed move has one record, and retention keeps it.
	b.now = func() time.Time { return time.Now().Add(1000 * retention) }
	code(t, b.sweep(ctx), codes.OK)
	var records int
	var audit string
	if err := f.db.QueryRow(`SELECT count(*), max(concat_ws(' ', body->'request'->>'op', body->'request'->>'from', body->'request'->>'to', body->>'amount', body->'request'->>'reason', body->>'caller')) FILTER (WHERE id='x')
 FROM factory_v2.mesh_meter_records WHERE kind='budget'`).Scan(&records, &audit); err != nil || records != 8 || audit != "reclaim "+itemA1+" "+featureA+" 550 done local" {
		t.Fatalf("%d records, %q, %v", records, audit, err)
	}
}

func TestPostgresBudgetValidation(t *testing.T) {
	f := newEnvelopeFixture(t)
	b, ctx := f.replica(), t.Context()
	_, err := b.Allocate(ctx, allocate("a", testPool, featureA, 10))
	code(t, err, codes.OK)
	before, err := f.read()
	if err != nil {
		t.Fatal(err)
	}
	const zone = "tenant=t1/zone=coder"
	for name, q := range map[string]*meshv1.AllocateRequest{
		"no request ID":     allocate("", testPool, featureB, 1),
		"zero units":        allocate("x", testPool, featureB, 0),
		"too many units":    allocate("x", testPool, featureB, 1<<63),
		"itself":            allocate("x", testPool, testPool, 1),
		"no direct child":   allocate("x", testPool, itemA1, 1),
		"child to parent":   allocate("x", featureA, testPool, 1),
		"sibling":           allocate("x", featureA, featureB, 1),
		"another tenant":    allocate("x", testPool, "tenant=t2/factory-pool/feature=A", 1),
		"below a work item": allocate("x", fastItem, fastItem+"/wi=2", 1),
		"nested feature":    allocate("x", featureA, featureA+"/feature=B", 1),
		"unknown kind":      allocate("x", testPool, testPool+"/team=x", 1),
		"exp in a feature":  allocate("x", featureA, featureA+"/exp=1", 1),
		"item in an exp":    allocate("x", testPool+"/exp=1", testPool+"/exp=1/wi=1", 1),
		"explorer alone":    allocate("x", testPool, testPool+"/explorer=e1", 1),
		"empty name":        allocate("x", testPool, testPool+"/wi=", 1),
		"line end":          allocate("x", testPool, fastItem+"\n", 1),
		"from the tenant":   allocate("x", "tenant=t1", testPool, 1),
		"from a zone":       allocate("x", zone, zone+"/wi=1", 1),
		"no reason":         {RequestId: "x", ParentPath: testPool, ChildPath: featureB, AmountUnits: 1},
		"long reason":       {RequestId: "x", ParentPath: testPool, ChildPath: featureB, AmountUnits: 1, Reason: strings.Repeat("a", maxReason+1)},
		"zero byte":         {RequestId: "x", ParentPath: testPool, ChildPath: featureB, AmountUnits: 1, Reason: "a\x00"},
	} {
		if _, err := b.Allocate(ctx, q); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, q := range map[string]*meshv1.TransferRequest{
		"into the tree":  transfer("x", zone, featureA, 1),
		"out of it":      transfer("x", featureA, zone, 1),
		"another tenant": transfer("x", featureA, "tenant=homelab/factory-pool", 1),
		"itself":         transfer("x", featureA, featureA, 1),
	} {
		if _, err := b.Transfer(ctx, q); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
	skipped := reclaim("x", itemA1)
	skipped.ParentPath = testPool
	_, err = b.Reclaim(ctx, skipped)
	code(t, err, codes.InvalidArgument)
	_, err = b.GetBalance(ctx, &meshv1.GetBalanceRequest{Path: "x"})
	code(t, err, codes.InvalidArgument)

	// The role can call the SQL function without the bridge.
	for _, args := range []string{
		`'mint','x',NULL,'` + featureA + `',1,'why','me'`,
		`'mint','x','` + testPool + `','` + featureA + `',1,'why','me'`,
		`'transfer','x','` + testPool + `','` + featureA + `',-1,'why','me'`,
		`'transfer','x','` + testPool + `','` + featureA + `',NULL,'why','me'`,
		`'reclaim','x','` + featureA + `','` + testPool + `',1,'why','me'`,
		`'transfer','x','` + testPool + `','` + featureA + `',1,NULL,'me'`,
		`'transfer','x','` + testPool + `','` + featureA + `',1,'why',''`,
		`'transfer',NULL,'` + testPool + `','` + featureA + `',1,'why','me'`,
	} {
		var outcome string
		if err := f.conn.QueryRow(`SELECT outcome FROM factory_v2.mesh_meter_move_budget(` + args + `)`).Scan(&outcome); err != nil || outcome != "invalid" {
			t.Errorf("move(%s) = %q, %v", args, outcome, err)
		}
	}
	f.want(t, before)
}

// Only the budget role moves budget, and it does nothing else.
func TestBudgetCallers(t *testing.T) {
	f := setup(t)
	f.auth = callers{}
	if err := f.auth.configure([]credential{
		{Role: "broker", Holder: "pod", Token: "broker"},
		{Role: "infra", Token: "infra"},
		{Role: "recovery", Token: "recovery"},
		{Role: "turn", Token: "turn"},
		{Role: "budget", Token: "budget"},
	}); err != nil {
		t.Fatal(err)
	}
	as := func(token string) context.Context {
		md, _ := metadata.FromIncomingContext(f.ctx)
		md.Set("authorization", "Bearer "+token)
		return metadata.NewIncomingContext(t.Context(), md)
	}
	calls := map[string]func(context.Context) error{
		"Allocate": func(ctx context.Context) error {
			_, err := f.Allocate(ctx, allocate("r", testPool, featureA, 1))
			return err
		},
		"Transfer": func(ctx context.Context) error {
			_, err := f.Transfer(ctx, transfer("r", testPool, featureA, 1))
			return err
		},
		"Reclaim": func(ctx context.Context) error { _, err := f.Reclaim(ctx, reclaim("r", featureA)); return err },
		"GetBalance": func(ctx context.Context) error {
			_, err := f.GetBalance(ctx, &meshv1.GetBalanceRequest{Path: testPool})
			return err
		},
	}
	for name, call := range calls {
		for token, want := range map[string]codes.Code{
			"broker": codes.PermissionDenied, "infra": codes.PermissionDenied, "recovery": codes.PermissionDenied, "turn": codes.PermissionDenied,
			"unknown": codes.Unauthenticated,
			// The memory ledger has no budget moves, so this call passed the check.
			"budget": codes.Unavailable,
		} {
			if err := call(as(token)); status.Code(err) != want {
				t.Errorf("%s as %s: %v, want %v", name, token, err, want)
			}
		}
	}
	_, err := f.Reserve(as("budget"), request())
	code(t, err, codes.PermissionDenied)
}

// A reclaim during a call leaves the units that the call holds. The late usage
// then fits, and a second reclaim returns the rest.
func TestPostgresReclaimKeepsHolds(t *testing.T) {
	f := newEnvelopeFixture(t)
	b := f.replica()
	_, err := b.Allocate(t.Context(), allocate("a", testPool, fastItem, 100))
	code(t, err, codes.OK)
	ctx, q := f.call(t, fastItem, "1", 40)
	g, err := b.Reserve(ctx, q)
	code(t, err, codes.OK)
	register, final := settlement(g, q.Subjects, "1", 15)
	_, err = b.Settle(ctx, register)
	code(t, err, codes.OK)

	back, err := b.Reclaim(ctx, reclaim("r1", fastItem))
	code(t, err, codes.OK)
	if back.ReclaimedUnits != 60 {
		t.Fatalf("reclaim = %v", back)
	}
	f.want(t, map[string]envelope{testPool: {1000, 0, 40}, fastItem: {40, 40, 0}})
	late, over := f.call(t, fastItem, "2", 1)
	_, err = b.Reserve(late, over)
	code(t, err, codes.ResourceExhausted)

	_, err = b.Settle(ctx, final)
	code(t, err, codes.OK)
	f.want(t, map[string]envelope{testPool: {1000, 0, 40}, fastItem: {40, 15, 0}})
	back, err = b.Reclaim(ctx, reclaim("r2", fastItem))
	code(t, err, codes.OK)
	if back.ReclaimedUnits != 25 {
		t.Fatalf("second reclaim = %v", back)
	}
	// The pool keeps the spend of the child as allocated.
	f.want(t, map[string]envelope{testPool: {1000, 0, 15}, fastItem: {15, 15, 0}})
}

// A parent cannot spend what it gave to a child.
func TestPostgresAllocatedUnitsAreNotSpendable(t *testing.T) {
	f := newEnvelopeFixture(t)
	b := f.replica()
	for _, q := range []*meshv1.AllocateRequest{allocate("a", testPool, featureA, 100), allocate("a1", featureA, itemA1, 70)} {
		_, err := b.Allocate(t.Context(), q)
		code(t, err, codes.OK)
	}
	for _, step := range []struct {
		id    string
		units uint64
		want  codes.Code
	}{{"1", 31, codes.ResourceExhausted}, {"2", 30, codes.OK}, {"3", 1, codes.ResourceExhausted}} {
		ctx, q := f.call(t, featureA, step.id, step.units)
		_, err := b.Reserve(ctx, q)
		code(t, err, step.want)
	}
	f.want(t, map[string]envelope{testPool: {1000, 0, 100}, featureA: {100, 30, 70}, itemA1: {70, 0, 0}})
	// Nobody opened this envelope.
	ctx, q := f.call(t, itemB1, "4", 1)
	_, err := b.Reserve(ctx, q)
	code(t, err, codes.ResourceExhausted)
}

func TestPostgresPoolRefill(t *testing.T) {
	f := newEnvelopeFixture(t)
	b := f.replica()
	var funded, daily int64
	for path, wantBudget := range map[string]int64{
		"tenant=homelab/factory-pool":                                    1_000_000_000,
		"tenant=homelab/zone=orchestrator":                               500_000_000,
		"tenant=homelab/zone=factory_orchestrator":                       500_000_000,
		"tenant=homelab/atespace=factory-r-homelab-orchestrator":         500_000_000,
		"tenant=homelab/atespace=factory-r-homelab-factory-orchestrator": 500_000_000,
	} {
		if err := f.db.QueryRow(`SELECT funded,daily_budget FROM factory_v2.mesh_meter_accounts WHERE path=$1 AND parent_path IS NULL`, path).Scan(&funded, &daily); err != nil || funded != wantBudget || daily != wantBudget {
			t.Fatalf("seed %s = %d, %d, %v (want %d)", path, funded, daily, err, wantBudget)
		}
	}
	if _, err := f.db.Exec(`UPDATE factory_v2.mesh_meter_accounts SET daily_budget=300 WHERE path=$1`, testPool); err != nil {
		t.Fatal(err)
	}
	_, err := b.Allocate(t.Context(), allocate("a", testPool, featureA, 900))
	code(t, err, codes.OK)
	ctx, q := f.call(t, featureA, "1", 50)
	_, err = b.Reserve(ctx, q)
	code(t, err, codes.OK)
	if _, err := f.db.Exec(`UPDATE factory_v2.mesh_meter_accounts SET refilled_at=now()-interval '1 day'`); err != nil {
		t.Fatal(err)
	}
	code(t, b.sweep(t.Context()), codes.OK)
	// The pool gets a full day above what it allocated. The child gets nothing.
	f.want(t, map[string]envelope{testPool: {1200, 0, 900}, featureA: {900, 50, 0}})
	// A child with its own refill would add units that no parent holds.
	if _, err := f.db.Exec(`UPDATE factory_v2.mesh_meter_accounts SET daily_budget=1 WHERE path=$1`, featureA); err == nil {
		t.Fatal("a child account got a daily budget")
	}
}

// envelopeModel is an independent reference: a move walks from each end up to
// the first common ancestor.
type envelopeModel map[string]envelope

func (m envelopeModel) add(path string, funded, used, allocated int64) {
	e := m[path]
	m[path] = envelope{e.funded + funded, e.used + used, e.allocated + allocated}
}

func (m envelopeModel) free(path string) int64 {
	return m[path].funded - m[path].used - m[path].allocated
}

func (m envelopeModel) move(from, to string, units int64) {
	walk := func(path, other string, units int64) {
		for ; !strings.HasPrefix(other+"/", path+"/"); path = parentOf(path) {
			m.add(path, units, 0, 0)
			m.add(parentOf(path), 0, 0, units)
		}
	}
	walk(from, to, -units)
	walk(to, from, units)
}

func TestPostgresEnvelopeStatefulConservation(t *testing.T) {
	f := newEnvelopeFixture(t)
	bridges := []*bridge{f.replica(), f.replica()}
	children := []string{featureA, featureB, itemA1, itemA2, itemB1, fastItem}
	all := append([]string{testPool}, children...)
	seen := make(map[string]int)
	for seed := range uint64(6) {
		if _, err := f.db.Exec(`DELETE FROM factory_v2.mesh_meter_records`); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.Exec(`DELETE FROM factory_v2.mesh_meter_accounts WHERE parent_path IS NOT NULL`); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.Exec(`UPDATE factory_v2.mesh_meter_accounts SET funded=1000,used=0,allocated=0 WHERE path=$1`, testPool); err != nil {
			t.Fatal(err)
		}
		rng := rand.New(rand.NewPCG(seed, 2795))
		m := envelopeModel{testPool: {funded: 1000}}
		type open struct {
			path  string
			ctx   context.Context
			q     *meshv1.ReserveRequest
			grant *meshv1.ReserveResponse
		}
		var calls []open
		for step := range 120 {
			b, id := bridges[rng.IntN(2)], fmt.Sprintf("s%d-%d", seed, step)
			units := 1 + rng.Int64N(400)
			var trace string
			// apply sends a move twice. The second answer must be the same.
			apply := func(from, to string, known bool, units int64, send func(*bridge) (proto.Message, error)) {
				t.Helper()
				resp, err := send(b)
				want := codes.OK
				switch {
				case !known:
					want = codes.NotFound
				case units > m.free(from):
					want = codes.ResourceExhausted
				}
				seen[strings.Fields(trace)[0]+" "+want.String()]++
				if status.Code(err) != want {
					t.Fatalf("seed %d step %d: %s = %v, want %v with %+v", seed, step, trace, err, want, m)
				}
				if want != codes.OK {
					return
				}
				m.move(from, to, units)
				again, err := send(bridges[rng.IntN(2)])
				if err != nil || !proto.Equal(resp, again) {
					t.Fatalf("seed %d step %d: replay of %s = %v, %v, want %v", seed, step, trace, again, err, resp)
				}
			}
			switch n := rng.IntN(20); {
			case n < 6:
				child := children[rng.IntN(len(children))]
				parent := parentOf(child)
				_, known := m[parent]
				trace = fmt.Sprintf("allocate %s %d", child, units)
				apply(parent, child, known, units, func(b *bridge) (proto.Message, error) {
					return b.Allocate(t.Context(), allocate(id, parent, child, uint64(units)))
				})
			case n < 10:
				from, to := all[rng.IntN(len(all))], all[rng.IntN(len(all))]
				if from == to {
					continue
				}
				_, a := m[from]
				_, z := m[to]
				trace = fmt.Sprintf("transfer %s %s %d", from, to, units)
				apply(from, to, a && z, units, func(b *bridge) (proto.Message, error) {
					return b.Transfer(t.Context(), transfer(id, from, to, uint64(units)))
				})
			case n < 12:
				child := children[rng.IntN(len(children))]
				_, known := m[child]
				trace = "reclaim " + child
				apply(child, parentOf(child), known, m.free(child), func(b *bridge) (proto.Message, error) {
					return b.Reclaim(t.Context(), reclaim(id, child))
				})
			case n < 17:
				path := children[rng.IntN(len(children))]
				units = 1 + units/4
				trace = fmt.Sprintf("reserve %s %d", path, units)
				ctx, q := f.call(t, path, id, uint64(units))
				g, err := b.Reserve(ctx, q)
				want := codes.OK
				if units > m.free(path) {
					want = codes.ResourceExhausted
				}
				seen["reserve "+want.String()]++
				if status.Code(err) != want {
					t.Fatalf("seed %d step %d: %s = %v, want %v with %+v", seed, step, trace, err, want, m)
				}
				if err == nil {
					m.add(path, 0, units, 0)
					calls = append(calls, open{path, ctx, q, g})
				}
			default:
				if len(calls) == 0 {
					continue
				}
				i := rng.IntN(len(calls))
				call := calls[i]
				calls = slices.Delete(calls, i, i+1)
				held := int64(call.grant.GrantedUnits)
				spent := rng.Int64N(held + 1)
				trace = fmt.Sprintf("settle %s %d of %d", call.path, spent, held)
				register, final := settlement(call.grant, call.q.Subjects, id, uint64(spent))
				for _, q := range []*meshv1.SettleRequest{register, final} {
					if _, err := b.Settle(call.ctx, q); err != nil {
						t.Fatalf("seed %d step %d: %s: %v", seed, step, trace, err)
					}
				}
				seen["settle"]++
				m.add(call.path, 0, spent-held, 0)
			}
			got, err := f.read()
			if err != nil || !maps.Equal(got, map[string]envelope(m)) {
				t.Fatalf("seed %d step %d: after %s\n got %+v, %v\nwant %+v", seed, step, trace, got, err, m)
			}
			if err := conserved(got, 1000); err != nil {
				t.Fatalf("seed %d step %d: after %s: %v", seed, step, trace, err)
			}
		}
	}
	for _, name := range []string{
		"allocate OK", "allocate NotFound", "allocate ResourceExhausted", "transfer OK", "transfer NotFound", "transfer ResourceExhausted",
		"reclaim OK", "reclaim NotFound", "reserve OK", "reserve ResourceExhausted", "settle",
	} {
		if seen[name] == 0 {
			t.Errorf("no run covered %q: %v", name, seen)
		}
	}
}

// Many callers at two replicas move, spend and return units at the same time.
func TestPostgresEnvelopeRaces(t *testing.T) {
	f := newEnvelopeFixture(t)
	replicas := []*bridge{f.replica(), f.replica()}
	for _, q := range []*meshv1.AllocateRequest{
		allocate("a", testPool, featureA, 300), allocate("b", testPool, featureB, 300),
		allocate("a1", featureA, itemA1, 100), allocate("a2", featureA, itemA2, 100), allocate("b1", featureB, itemB1, 100),
	} {
		_, err := replicas[0].Allocate(t.Context(), q)
		code(t, err, codes.OK)
	}
	const workers, steps = 8, 25
	paths := []string{featureA, featureB, itemA1, itemA2, itemB1}
	all := append([]string{testPool}, paths...)
	var mu sync.Mutex
	spent, oks := make(map[string]int64), make(map[string]int)
	stop := make(chan struct{})
	watched := make(chan error, 1)
	go func() {
		// Each read is one snapshot, so it must hold during the race too.
		for {
			tree, err := f.read()
			if err == nil {
				err = conserved(tree, 1000)
			}
			if err != nil {
				watched <- err
				return
			}
			select {
			case <-stop:
				watched <- nil
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	var wg sync.WaitGroup
	for worker := range workers {
		wg.Go(func() {
			rng := rand.New(rand.NewPCG(uint64(worker), 3))
			b := replicas[worker%2]
			for step := range steps {
				id, units := fmt.Sprintf("w%d-%d", worker, step), 1+rng.Uint64N(60)
				path, kind := paths[rng.IntN(len(paths))], ""
				var err error
				switch rng.IntN(5) {
				case 0:
					kind = "allocate"
					_, err = b.Allocate(t.Context(), allocate(id, parentOf(path), path, units))
				case 1:
					from := all[rng.IntN(len(all))]
					if from == path {
						continue
					}
					kind = "transfer"
					_, err = b.Transfer(t.Context(), transfer(id, from, path, units))
				case 2:
					kind = "reclaim"
					_, err = b.Reclaim(t.Context(), reclaim(id, path))
				default:
					kind = "reserve"
					ctx, q := f.call(t, path, id, units)
					var g *meshv1.ReserveResponse
					if g, err = b.Reserve(ctx, q); err != nil {
						break
					}
					cost := rng.Uint64N(units/4 + 1)
					register, final := settlement(g, q.Subjects, id, cost)
					for _, s := range []*meshv1.SettleRequest{register, final} {
						if _, err := b.Settle(ctx, s); err != nil {
							t.Errorf("settle %s: %v", id, err)
							return
						}
					}
					mu.Lock()
					spent[path] += int64(cost)
					mu.Unlock()
				}
				if err != nil && status.Code(err) != codes.ResourceExhausted {
					t.Errorf("%s %s: %v", kind, id, err)
					return
				}
				if err == nil {
					mu.Lock()
					oks[kind]++
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	close(stop)
	if err := <-watched; err != nil {
		t.Fatal(err)
	}
	tree, err := f.read()
	if err != nil {
		t.Fatal(err)
	}
	if err := conserved(tree, 1000); err != nil {
		t.Fatal(err)
	}
	for path, e := range tree {
		if e.used != spent[path] {
			t.Errorf("%s used %d, but its calls spent %d", path, e.used, spent[path])
		}
	}
	for _, kind := range []string{"allocate", "transfer", "reclaim", "reserve"} {
		if oks[kind] == 0 {
			t.Errorf("no %s passed: %v", kind, oks)
		}
	}

	// One request at both replicas moves the units once.
	for i, path := range []string{itemA1, itemA2, itemB1, featureA, featureB} {
		_, err := replicas[0].Reclaim(t.Context(), reclaim(fmt.Sprint("end", i), path))
		code(t, err, codes.OK)
	}
	before, err := f.read()
	if err != nil {
		t.Fatal(err)
	}
	for i := range 8 {
		wg.Go(func() {
			if _, err := replicas[i%2].Allocate(t.Context(), allocate("same", testPool, fastItem, 1)); err != nil {
				t.Errorf("shared request: %v", err)
			}
		})
	}
	wg.Wait()
	after, err := f.read()
	if err != nil || after[fastItem].funded != 1 || after[testPool].allocated != before[testPool].allocated+1 {
		t.Fatalf("shared request: %+v, %v, before %+v", after, err, before)
	}
}

func TestTurnEnvelope(t *testing.T) {
	const turn = "feature-HOME-HOME-2793-12345678-t1"
	for id, want := range map[string]struct {
		feature, item, exp, explorer, replay string
		perf, denied                         bool
	}{
		turn:                                       {},
		turn + ".exp.HOME-2900":                    {exp: "HOME-2900"},
		turn + ".exp.HOME-2900.explorer.e2":        {exp: "HOME-2900", explorer: "e2"},
		turn + ".perf.exp.HOME-2900":               {perf: true, exp: "HOME-2900"},
		turn + ".perf.exp.HOME-2900.explorer.e2":   {perf: true, exp: "HOME-2900", explorer: "e2"},
		turn + ".exp.HOME-2900.replay":             {exp: "HOME-2900", replay: "eval"},
		turn + ".perf.exp.HOME-2900.replay":        {perf: true, exp: "HOME-2900", replay: "eval"},
		turn + ".exp.HOME-1.explorer.e1.replay":    {denied: true},
		turn + ".exp.HOME-1.replay.explorer.e1":    {denied: true},
		turn + ".exp.HOME-1.replay.extra":          {denied: true},
		turn + ".exp.HOME-1.replay.x":              {denied: true},
		turn + ".exp.HOME-1.replay.":               {denied: true},
		turn + ".exp.HOME-1.replay.replay":         {denied: true},
		turn + ".exp.HOME-1.replay=eval":           {denied: true},
		turn + ".exp.HOME-1.replays":               {denied: true},
		turn + ".perf.replay":                      {denied: true},
		turn + ".wi.HOME-1.replay":                 {denied: true},
		turn + ".perf.":                            {denied: true},
		turn + ".perf.exp.":                        {denied: true},
		turn + ".perf.wi.HOME-1":                   {denied: true},
		turn + ".perf.perf.exp.HOME-1":             {denied: true},
		turn + ".exp.HOME-1.perf.exp.HOME-1":       {denied: true},
		turn + ".exp.":                             {denied: true},
		turn + ".exp.HOME-0":                       {denied: true},
		turn + ".exp.HOME-1.explorer.":             {denied: true},
		turn + ".exp.HOME-1.explorer.e0":           {denied: true},
		turn + ".exp.HOME-1.explorer.e1.x":         {denied: true},
		turn + ".exp.HOME-1.wi.HOME-2":             {denied: true},
		turn + ".exp.HOME-1.feature.HOME-2":        {denied: true},
		turn + ".feature.HOME-1.exp.HOME-2":        {denied: true},
		turn + ".wi.HOME-1.exp.HOME-2":             {denied: true},
		turn + ".wi.HOME-2795":                     {item: "HOME-2795"},
		turn + ".feature.HOME-2793":                {feature: "HOME-2793"},
		turn + ".feature.HOME-2793.wi.HOME-2794":   {feature: "HOME-2793", item: "HOME-2794"},
		turn + ".wi.":                              {denied: true},
		turn + ".wi.HOME-0":                        {denied: true},
		turn + ".wi.HOME-012":                      {denied: true},
		turn + ".wi.HOME-":                         {denied: true},
		turn + ".wi.OTHER-1":                       {denied: true},
		turn + ".wi.HOME-1/wi=HOME-2":              {denied: true},
		turn + ".wi.HOME-1\n":                      {denied: true},
		turn + ".wi.HOME-1.wi.HOME-2":              {denied: true},
		turn + ".wi.HOME-1.feature.HOME-2":         {denied: true},
		turn + ".feature.":                         {denied: true},
		turn + ".feature.HOME-0":                   {denied: true},
		turn + ".feature.home-1":                   {denied: true},
		turn + ".feature..wi.HOME-1":               {denied: true},
		turn + ".feature.HOME-1.wi.":               {denied: true},
		turn + ".feature.HOME-1.wi.x":              {denied: true},
		turn + ".feature.HOME-1.feature.HOME-2":    {denied: true},
		turn + ".feature.HOME-1.x.wi.HOME-2":       {denied: true},
		turn + ".feature.HOME-1.wi.HOME-2.trailer": {denied: true},
	} {
		got, err := turnEnvelope(id)
		if got != (envelopeKeys{want.perf, want.feature, want.item, want.exp, want.explorer, want.replay}) || (err != nil) != want.denied {
			t.Errorf("turnEnvelope(%q) = %+v, %v, want %+v", id, got, err, want)
		}
	}
}

func TestGrantEnvelopeMatchesSignedSubjects(t *testing.T) {
	token := testClaims()
	token.Subjects = append(token.Subjects, chargeSubject{Kind: "feature", ID: "HOME-2793"}, chargeSubject{Kind: "wi", ID: "HOME-2794"})
	if keys, err := grantEnvelope("t.feature.HOME-2793.wi.HOME-2794", &token); err != nil || keys != (envelopeKeys{}) {
		t.Fatalf("same envelope: %+v, %v", keys, err)
	}
	for _, id := range []string{"t.wi.HOME-2794", "t.feature.HOME-2793", "t.feature.HOME-2795.wi.HOME-2794", "t.exp.HOME-2794"} {
		_, err := grantEnvelope(id, &token)
		code(t, err, codes.PermissionDenied)
	}
}

func TestPostgresGrantChargesEnvelope(t *testing.T) {
	const (
		feature = testPool + "/feature=HOME-2793"
		child   = feature + "/wi=HOME-2794"
		item    = testPool + "/wi=HOME-2795"
		exp     = testPool + "/exp=HOME-2900"
		perf    = testPool + "/perf"
		perfExp = perf + "/exp=HOME-2900"
	)
	for turn, tc := range map[string]struct{ parent, path string }{
		"wi-HOME-HOME-2795-12345678-t1.wi.HOME-2795":                    {testPool, item},
		"prepush-HOME-HOME-2795-12345678-t1-r1.wi.HOME-2795":            {testPool, item},
		"feature-HOME-HOME-2793-12345678-t1.feature.HOME-2793":          {testPool, feature},
		"wi-HOME-HOME-2794-12345678-t1.feature.HOME-2793.wi.HOME-2794":  {feature, child},
		"exp-HOME-HOME-2900-12345678-t1.exp.HOME-2900":                  {testPool, exp},
		"exp-HOME-HOME-2900-12345678-e2-t1.exp.HOME-2900.explorer.e2":   {exp, exp + "/explorer=e2"},
		"exp-HOME-2900-123456789012-e2-t1.perf.exp.HOME-2900":           {perf, perfExp},
		"exp-HOME-2900-123456789012-e2-t1-gate2-1.exp.HOME-2900.replay": {exp, exp + "/replay=eval"},
	} {
		t.Run(turn, func(t *testing.T) {
			f := newEnvelopeFixture(t)
			if _, err := f.db.Exec(`UPDATE factory_v2.turn_grant SET turn_id=$1`, turn); err != nil {
				t.Fatal(err)
			}
			b := f.replica()
			// The broker signs the scope and actor without an envelope.
			call := appCall{id: "grant", units: 40, subjects: testClaims().Subjects}
			ctx, q := call.request(t, f.key)
			_, err := b.Reserve(ctx, q)
			code(t, err, codes.ResourceExhausted)
			want := map[string]envelope{testPool: {1000, 0, 40}, tc.path: {40, 40, 0}}
			if tc.parent != testPool {
				// An envelope of the same item directly in the pool pays nothing.
				_, err = b.Allocate(ctx, allocate("other", testPool, testPool+"/wi=HOME-2794", 40))
				code(t, err, codes.OK)
				_, err = b.Allocate(ctx, allocate("parent", testPool, tc.parent, 50))
				code(t, err, codes.OK)
				want[testPool] = envelope{1000, 0, 90}
				want[tc.parent] = envelope{50, 0, 40}
				want[testPool+"/wi=HOME-2794"] = envelope{40, 0, 0}
			}
			_, err = b.Allocate(ctx, allocate("open", tc.parent, tc.path, 40))
			code(t, err, codes.OK)
			g, err := b.Reserve(ctx, q)
			code(t, err, codes.OK)
			f.want(t, want)
			register, final := settlement(g, q.Subjects, call.id, 15)
			_, err = b.Settle(ctx, register)
			code(t, err, codes.OK)
			_, err = f.replica().Settle(ctx, final)
			code(t, err, codes.OK)
			back, err := b.Reclaim(ctx, reclaim("close", tc.path))
			code(t, err, codes.OK)
			if back.ReclaimedUnits != 25 {
				t.Fatalf("reclaimed %d, want 25", back.ReclaimedUnits)
			}
			otherCtx, other := f.call(t, fastItem, "other", 1)
			_, err = b.Reserve(otherCtx, other)
			code(t, err, codes.PermissionDenied)
		})
	}
}

// A call of the replay evaluator debits the seeded account of its atespace and the
// replay account of the experiment. Another replica can settle it, also one from
// before the Replay key, which drops the key from each claim that it writes.
func TestPostgresReplayEvaluatorCall(t *testing.T) {
	const (
		atespace = "factory-r-homelab-replay-evaluator"
		scope    = "tenant=homelab/atespace=" + atespace
		pool     = "tenant=homelab/factory-pool"
	)
	for name, tc := range map[string]struct {
		parent, suffix string
		older          bool
	}{
		"factory pool":  {pool, ".exp.HOME-2829.replay", false},
		"perf pool":     {pool + "/perf", ".perf.exp.HOME-2829.replay", false},
		"older replica": {pool + "/perf", ".perf.exp.HOME-2829.replay", true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newEnvelopeFixture(t)
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := f.db.Exec(query, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`UPDATE factory_v2.turn_grant SET turn_id=$1,atespace=$2,max_spend_micros=6000000`, "HOME-2829-abc-t1-gate2-1"+tc.suffix, atespace)
			exp := tc.parent + "/exp=HOME-2829"
			account := exp + "/replay=eval"
			b := f.replica()
			if tc.parent != pool {
				_, err := b.Allocate(t.Context(), allocate("perf", pool, tc.parent, 2000))
				code(t, err, codes.OK)
			}
			for _, q := range []*meshv1.AllocateRequest{allocate("exp", tc.parent, exp, 1000), allocate("replay", exp, account, 500)} {
				_, err := b.Allocate(t.Context(), q)
				code(t, err, codes.OK)
			}
			used := func(want int64) {
				t.Helper()
				for _, path := range []string{"tenant=homelab", scope, account} {
					var got int64
					if err := f.db.QueryRow(`SELECT used FROM factory_v2.mesh_meter_accounts WHERE path=$1`, path).Scan(&got); err != nil || got != want {
						t.Errorf("%s used %d, want %d, %v", path, got, want, err)
					}
				}
			}
			var funded, daily int64
			if err := f.db.QueryRow(`SELECT funded,daily_budget FROM factory_v2.mesh_meter_accounts WHERE path=$1`, scope).Scan(&funded, &daily); err != nil || funded != 100_000_000 || daily != 100_000_000 {
				t.Fatalf("seed %s = %d, %d, %v", scope, funded, daily, err)
			}

			claims := testClaims()
			claims.TenantID, claims.Limits = "homelab", []chargeLimit{{cash, 1000}}
			claims.Subjects = []chargeSubject{{"tenant", "homelab"}, {"atespace", atespace}, {"actor", "worker"}, {"actor_uid", "uid1"}}
			ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("x-mesh-charge-token", signed(t, f.key, "k", "mesh-charge+jwt", "EdDSA", claims)))
			reserve := func(id string, units uint64) *meshv1.ReserveRequest {
				q := request()
				q.RequestId, q.Jti, q.JtiCap, q.MinUnits, q.RequestedUnits, q.Subjects = id, nil, nil, units, units, nil
				for _, s := range claims.Subjects {
					q.Subjects = append(q.Subjects, &meshv1.Subject{Kind: s.Kind, Id: s.ID})
				}
				return q
			}
			dropKey := func() {
				t.Helper()
				if !tc.older {
					return
				}
				res, err := f.db.Exec(`UPDATE factory_v2.mesh_meter_records SET body=body-'Replay' WHERE kind='claim' AND body ? 'Replay'`)
				if err != nil {
					t.Fatal(err)
				}
				if n, err := res.RowsAffected(); err != nil || n != 1 {
					t.Fatalf("%d claims had the key, %v", n, err)
				}
			}
			settle := func(g *meshv1.ReserveResponse, q *meshv1.ReserveRequest, spent uint64) {
				t.Helper()
				register, final := settlement(g, q.Subjects, q.RequestId, spent)
				for _, s := range []*meshv1.SettleRequest{register, final} {
					_, err := f.replica().Settle(ctx, s)
					code(t, err, codes.OK)
				}
			}

			first := reserve("one", 40)
			g, err := b.Reserve(ctx, first)
			code(t, err, codes.OK)
			used(40)
			dropKey()
			settle(g, first, 15)
			used(15)
			// The next call of the same token finds the claim without its key.
			second := reserve("two", 30)
			g, err = b.Reserve(ctx, second)
			code(t, err, codes.OK)
			used(45)
			dropKey()
			settle(g, second, 5)
			used(20)

			var active, held, spent int64
			if err := f.db.QueryRow(`SELECT active_calls,reserved_spend_micros,settled_spend_micros FROM factory_v2.turn_grant`).Scan(&active, &held, &spent); err != nil || active != 0 || held != 0 || spent != 20 {
				t.Errorf("grant = %d active, %d held, %d spent, %v", active, held, spent, err)
			}
		})
	}
}

func wantRefusal(t *testing.T, err error, want refusal) {
	t.Helper()
	code(t, err, codes.ResourceExhausted)
	if got := refusal(""); !errors.As(err, &got) || got != want {
		t.Fatalf("refused by %q, want %q", got, want)
	}
}

// A charge for work that is done reaches the budgets while the only slot of the
// turn is busy, and after the turn has ended.
func TestPostgresIncurredCharge(t *testing.T) {
	const (
		turn = "wi-HOME-HOME-2795-12345678-t1.wi.HOME-2795"
		item = testPool + "/wi=HOME-2795"
	)
	f := newEnvelopeFixture(t)
	update := func(set string) {
		t.Helper()
		if _, err := f.db.Exec(`UPDATE factory_v2.turn_grant SET ` + set); err != nil {
			t.Fatal(err)
		}
	}
	update(`turn_id='` + turn + `',max_concurrency=1,max_spend_micros=45`)
	b := f.replica()
	reserve := func(id string, units uint64, incurred bool) (func(uint64), error) {
		t.Helper()
		ctx, q := appCall{id: id, units: units, subjects: testClaims().Subjects}.request(t, f.key)
		q.Incurred = incurred
		g, err := b.Reserve(ctx, q)
		if again, errAgain := b.Reserve(ctx, q); status.Code(errAgain) != status.Code(err) || !proto.Equal(g, again) {
			t.Fatalf("replay = %v, %v, want %v, %v", again, errAgain, g, err)
		}
		return func(spent uint64) {
			t.Helper()
			register, final := settlement(g, q.Subjects, id, spent)
			for _, s := range []*meshv1.SettleRequest{register, final} {
				_, err := f.replica().Settle(ctx, s)
				code(t, err, codes.OK)
			}
		}, err
	}
	grant := func(active, held, spent int64) {
		t.Helper()
		var got [3]int64
		if err := f.db.QueryRow(`SELECT active_calls,reserved_spend_micros,settled_spend_micros FROM factory_v2.turn_grant`).
			Scan(&got[0], &got[1], &got[2]); err != nil || got != [3]int64{active, held, spent} {
			t.Fatalf("grant = %v, %v, want %d active, %d held, %d spent", got, err, active, held, spent)
		}
	}

	_, err := b.Allocate(t.Context(), allocate("open", testPool, item, 40))
	code(t, err, codes.OK)
	settleCall, err := reserve("call", 40, false)
	code(t, err, codes.OK)
	grant(1, 40, 0)
	_, err = reserve("sibling", 1, false)
	wantRefusal(t, err, "concurrency_exceeded")

	// The item has no free unit, so its parent pays. The charge also passes the
	// spend limit of the turn.
	settleFirst, err := reserve("late", 10, true)
	code(t, err, codes.OK)
	grant(1, 50, 0)
	f.want(t, map[string]envelope{testPool: {1000, 10, 40}, item: {40, 40, 0}})
	settleFirst(8)
	grant(1, 40, 8) // The call still holds its slot.
	f.want(t, map[string]envelope{testPool: {1000, 8, 40}, item: {40, 40, 0}})

	settleCall(30)
	grant(0, 0, 38)
	_, err = reserve("above", 8, false)
	wantRefusal(t, err, "budget_exceeded")

	// An open envelope with free units pays before the pool.
	settleSecond, err := reserve("second", 4, true)
	code(t, err, codes.OK)
	settleSecond(4)
	f.want(t, map[string]envelope{testPool: {1000, 8, 40}, item: {40, 34, 0}})

	update(`state='revoked',revoked_at=now(),expires_at=now()-interval '1 hour',model_allowlist='{other}'`)
	_, err = b.Reclaim(t.Context(), reclaim("close", item))
	code(t, err, codes.OK)
	_, err = reserve("new", 1, false)
	wantRefusal(t, err, "grant_revoked")
	settleLast, err := reserve("last", 5, true)
	code(t, err, codes.OK)
	settleLast(5)
	grant(0, 0, 47)
	f.want(t, map[string]envelope{testPool: {1000, 13, 34}, item: {34, 34, 0}})

	// The budgets still apply.
	_, err = reserve("pool", 954, true)
	wantRefusal(t, err, refusedEnvelope)
	if _, err := f.db.Exec(`UPDATE factory_v2.mesh_meter_accounts SET funded=used WHERE path='tenant=t1/zone=coder'`); err != nil {
		t.Fatal(err)
	}
	_, err = reserve("account", 1, true)
	wantRefusal(t, err, refusedBudget)
	update(`actor_uid='uid2'`)
	_, err = reserve("stranger", 1, true)
	wantRefusal(t, err, "grant_not_found")
}

// The envelope of an item passes a charge to its feature before the pool. A
// charge without an outcome keeps its units and leaves the slot of the call.
func TestPostgresIncurredChargeOfFeature(t *testing.T) {
	const (
		turn    = "wi-HOME-HOME-2794-12345678-t1.feature.HOME-2793.wi.HOME-2794"
		feature = testPool + "/feature=HOME-2793"
		item    = feature + "/wi=HOME-2794"
	)
	f := newEnvelopeFixture(t)
	if _, err := f.db.Exec(`UPDATE factory_v2.turn_grant SET max_concurrency=1,turn_id=$1`, turn); err != nil {
		t.Fatal(err)
	}
	b := f.replica()
	_, err := b.Allocate(t.Context(), allocate("feature", testPool, feature, 50))
	code(t, err, codes.OK)
	_, err = b.Allocate(t.Context(), allocate("item", feature, item, 40))
	code(t, err, codes.OK)

	ctx, q := appCall{id: "call", units: 40, subjects: testClaims().Subjects}.request(t, f.key)
	_, err = b.Reserve(ctx, q)
	code(t, err, codes.OK)
	ctx, q = appCall{id: "late", units: 10, subjects: testClaims().Subjects}.request(t, f.key)
	q.Incurred = true
	g, err := b.Reserve(ctx, q)
	code(t, err, codes.OK)
	want := map[string]envelope{testPool: {1000, 0, 50}, feature: {50, 10, 40}, item: {40, 40, 0}}
	f.want(t, want)

	register, _ := settlement(g, q.Subjects, "late", 0)
	_, err = b.Settle(ctx, register)
	code(t, err, codes.OK)
	register.SettleSeq, register.Final = 2, true
	_, err = b.Settle(ctx, register)
	code(t, err, codes.OK)
	f.want(t, want)
	var active, held int
	if err := f.db.QueryRow(`SELECT active_calls,reserved_spend_micros FROM factory_v2.turn_grant`).Scan(&active, &held); err != nil || active != 1 || held != 50 {
		t.Fatalf("grant has %d active and %d held, %v, want 1 and 50", active, held, err)
	}
}

func TestRefusedAccount(t *testing.T) {
	for path, want := range map[string]refusal{
		"tenant=t1":                            refusedBudget,
		"tenant=t1/atespace=apps":              refusedBudget,
		"tenant=t1/atespace=apps/user=ada":     refusedUserAccount,
		testPool:                               refusedEnvelope,
		featureA:                               refusedEnvelope,
		"tenant=t1/atespace=factory-pool-test": refusedBudget,
	} {
		if got := refusedAccount(path); got != want {
			t.Errorf("%s is %q, want %q", path, got, want)
		}
	}
	if got := refusedGrant("a reason of a later migration"); got != refusedOther {
		t.Errorf("unknown reason is %q", got)
	}
}

// The units of an experiment move between its explorers and return to the pool.
func TestPostgresExperimentEnvelopes(t *testing.T) {
	const (
		exp = testPool + "/exp=HOME-2900"
		e1  = exp + "/explorer=e1"
		e2  = exp + "/explorer=e2"
	)
	f := newEnvelopeFixture(t)
	b, ctx := f.replica(), t.Context()
	for _, q := range []*meshv1.AllocateRequest{
		allocate("exp", testPool, exp, 100), allocate("e1", exp, e1, 40), allocate("e2", exp, e2, 40),
	} {
		_, err := b.Allocate(ctx, q)
		code(t, err, codes.OK)
	}
	_, err := b.Allocate(ctx, allocate("e3", exp, exp+"/explorer=e3", 40))
	code(t, err, codes.ResourceExhausted)
	_, err = b.Transfer(ctx, transfer("top-up", exp, e2, 20))
	code(t, err, codes.OK)
	f.want(t, map[string]envelope{testPool: {1000, 0, 100}, exp: {100, 0, 100}, e1: {40, 0, 0}, e2: {60, 0, 0}})
	for _, path := range []string{e1, e2, exp} {
		_, err := b.Reclaim(ctx, reclaim("end"+path[len(path)-2:], path))
		code(t, err, codes.OK)
	}
	f.want(t, map[string]envelope{testPool: {1000, 0, 0}, exp: {}, e1: {}, e2: {}})
}

// The factory pool funds the perf pool, which pays for its own experiments and
// gives its free units back.
func TestPostgresPerfPool(t *testing.T) {
	const (
		perf = testPool + "/perf"
		exp  = perf + "/exp=HOME-2900"
		e1   = exp + "/explorer=e1"
	)
	f := newEnvelopeFixture(t)
	b, ctx := f.replica(), t.Context()
	for _, q := range []*meshv1.AllocateRequest{
		allocate("perf", testPool, perf, 100), allocate("exp", perf, exp, 80), allocate("e1", exp, e1, 40),
	} {
		_, err := b.Allocate(ctx, q)
		code(t, err, codes.OK)
	}
	f.want(t, map[string]envelope{testPool: {1000, 0, 100}, perf: {100, 0, 80}, exp: {80, 0, 40}, e1: {40, 0, 0}})
	_, err := b.Allocate(ctx, allocate("more", perf, perf+"/exp=HOME-2901", 40))
	code(t, err, codes.ResourceExhausted)
	for _, q := range []*meshv1.AllocateRequest{
		allocate("wi", perf, perf+"/wi=HOME-1", 1), allocate("feature", perf, perf+"/feature=HOME-1", 1),
		allocate("nested", perf, perf+"/perf", 1), allocate("skip", testPool, perf+"/exp=HOME-2901", 1),
	} {
		_, err := b.Allocate(ctx, q)
		code(t, err, codes.InvalidArgument)
	}
	for _, path := range []string{e1, exp} {
		_, err := b.Reclaim(ctx, reclaim("end"+path[len(path)-2:], path))
		code(t, err, codes.OK)
	}
	_, err = b.Transfer(ctx, transfer("back", perf, testPool, 60))
	code(t, err, codes.OK)
	f.want(t, map[string]envelope{testPool: {1000, 0, 40}, perf: {40, 0, 0}, exp: {}, e1: {}})

	var funded, daily int64
	if err := f.db.QueryRow(`SELECT funded,daily_budget FROM factory_v2.mesh_meter_accounts
		WHERE path='tenant=homelab/factory-pool/perf' AND parent_path='tenant=homelab/factory-pool'`).Scan(&funded, &daily); err != nil || funded != 0 || daily != 0 {
		t.Fatalf("the seeded perf pool has %d units and a daily budget of %d, %v", funded, daily, err)
	}
}

// The replay account caps the reviewer replay of an experiment apart from its
// explorers.
func TestPostgresReplayAccount(t *testing.T) {
	const (
		perf   = testPool + "/perf"
		exp    = perf + "/exp=HOME-2829"
		e1     = exp + "/explorer=e1"
		replay = exp + "/replay=eval"
	)
	f := newEnvelopeFixture(t)
	if _, err := f.db.Exec(`UPDATE factory_v2.turn_grant SET turn_id=$1`, "exp-HOME-2829-t1-gate2-1.perf.exp.HOME-2829.replay"); err != nil {
		t.Fatal(err)
	}
	b, ctx := f.replica(), t.Context()
	for _, q := range []*meshv1.AllocateRequest{
		allocate("perf", testPool, perf, 100), allocate("exp", perf, exp, 90), allocate("e1", exp, e1, 40), allocate("replay", exp, replay, 30),
	} {
		_, err := b.Allocate(ctx, q)
		code(t, err, codes.OK)
	}
	for i, path := range []string{
		perf + "/replay=eval", testPool + "/replay=eval", testPool + "/wi=HOME-1/replay=eval", e1 + "/replay=eval",
		exp + "/replay=other", exp + "/replay=eval2", replay + "/explorer=e1", replay + "/replay=eval",
	} {
		_, err := b.Allocate(ctx, allocate(fmt.Sprint("bad", i), path[:strings.LastIndex(path, "/")], path, 1))
		code(t, err, codes.InvalidArgument)
	}

	call := appCall{id: "over", units: 31, subjects: testClaims().Subjects}
	callCtx, q := call.request(t, f.key)
	// The experiment has 20 free units, but the replay cannot take them.
	_, err := b.Reserve(callCtx, q)
	code(t, err, codes.ResourceExhausted)
	call = appCall{id: "fits", units: 30, subjects: testClaims().Subjects}
	callCtx, q = call.request(t, f.key)
	g, err := b.Reserve(callCtx, q)
	code(t, err, codes.OK)
	f.want(t, map[string]envelope{testPool: {1000, 0, 100}, perf: {100, 0, 90}, exp: {90, 0, 70}, e1: {40, 0, 0}, replay: {30, 30, 0}})
	register, final := settlement(g, q.Subjects, call.id, 12)
	for _, s := range []*meshv1.SettleRequest{register, final} {
		_, err := b.Settle(callCtx, s)
		code(t, err, codes.OK)
	}
	f.want(t, map[string]envelope{testPool: {1000, 0, 100}, perf: {100, 0, 90}, exp: {90, 0, 70}, e1: {40, 0, 0}, replay: {30, 12, 0}})
	back, err := b.Reclaim(ctx, reclaim("close", replay))
	code(t, err, codes.OK)
	if back.ReclaimedUnits != 18 {
		t.Fatalf("reclaimed %d, want 18", back.ReclaimedUnits)
	}
}

// The migrations and schema.sql must define the same function.
func TestPostgresBudgetFunctionMatchesSchema(t *testing.T) {
	db, err := sql.Open("postgres", pgtest.NewDB(t)) // has only the migrations
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var body string
	if err := db.QueryRow(`SELECT prosrc FROM pg_proc WHERE proname='mesh_meter_move_budget'`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(schema, "AS $$"+body+"$$;") {
		t.Fatal("the last migration of mesh_meter_move_budget is not the text of schema.sql")
	}
}
