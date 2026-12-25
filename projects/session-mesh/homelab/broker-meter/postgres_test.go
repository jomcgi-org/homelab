// invariant: FACT-12
package main

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	meshv1 "github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/pgtest"
	"github.com/lib/pq"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

func postgresFixture(t *testing.T) (*fixture, *sql.DB, func() *bridge) {
	t.Helper()
	f := setup(t)
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO factory_v2.turn_grant
 (turn_id,workflow_id,turn_seq,atespace,pool_namespace,pool_name,actor_name,actor_uid,state,role,
 output_prefix,max_concurrency,max_spend_micros,expires_at)
 VALUES ('t','w',1,'coder','coder','pool','worker','uid1','active','coder','out',1,1000,now()+interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	c := testClaims()
	for _, path := range prefixes(&c) {
		if _, err := db.Exec(`INSERT INTO factory_v2.mesh_meter_accounts(path,funded) VALUES($1,500)`, path); err != nil {
			t.Fatal(err)
		}
	}
	replica := func() *bridge {
		conn := pgtest.OpenAsRole(t, db, "factory_broker_accounting")
		b := newBridge(postgresLedger{conn}, f.verifier, "", f.sink)
		b.auth.local = true
		return b
	}
	return f, db, replica
}

func TestPostgresSharedGrant(t *testing.T) {
	f, db, replica := postgresFixture(t)
	c := testClaims()
	a, b := replica(), replica()
	q := request()
	q.MinUnits = 40
	grant, err := a.Reserve(f.ctx, q)
	code(t, err, codes.OK)
	again, err := b.Reserve(f.ctx, q)
	code(t, err, codes.OK)
	if !proto.Equal(grant, again) {
		t.Fatal("lost replay across replicas")
	}
	q.RequestId = "parallel"
	_, err = b.Reserve(f.ctx, q)
	code(t, err, codes.ResourceExhausted)
	settle := &meshv1.SettleRequest{
		ReservationId: grant.ReservationId, FencingEpoch: grant.FencingEpoch,
		SettleSeq: 1, AuthorizedThroughUnits: 40, UnresolvedAttemptIds: []string{"attempt"},
	}
	_, err = b.Settle(f.ctx, settle)
	code(t, err, codes.OK)
	complete(settle, 23)
	// An invalid event rolls back both the FACT-12 close and prefix refund.
	settle.UsageEvents[0].ActorUid = "wrong"
	_, err = a.Settle(f.ctx, settle)
	code(t, err, codes.InvalidArgument)
	_, err = b.Reserve(f.ctx, q)
	code(t, err, codes.ResourceExhausted)
	settle.UsageEvents[0].ActorUid = "uid1"
	for _, server := range []*bridge{a, replica()} {
		ack, err := server.Settle(f.ctx, settle)
		code(t, err, codes.OK)
		if !ack.Final {
			t.Fatal("missing durable close")
		}
	}
	if len(f.out) != 1 {
		t.Fatal("duplicate event")
	}
	q.MinUnits = 78
	_, err = replica().Reserve(f.ctx, q)
	code(t, err, codes.ResourceExhausted)
	q.MinUnits = 77
	_, err = b.Reserve(f.ctx, q)
	code(t, err, codes.OK)
	var active, held, spent int
	if err := db.QueryRow(`SELECT active_calls,reserved_spend_micros,settled_spend_micros FROM factory_v2.turn_grant WHERE turn_id='t'`).Scan(&active, &held, &spent); err != nil || active != 1 || held != 77 || spent != 23 {
		t.Fatalf("FACT-12 calls=%d held=%d spent=%d err=%v", active, held, spent, err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM factory_v2.mesh_meter_accounts WHERE used=100`).Scan(&count); err != nil || count != len(prefixes(&c)) {
		t.Fatalf("prefixes=%d err=%v", count, err)
	}
}

func TestPostgresExpiryRefund(t *testing.T) {
	f, db, replica := postgresFixture(t)
	for i, resolved := range []bool{false, true} {
		b := replica()
		q := request()
		q.RequestId = []string{"unused", "resolved"}[i]
		q.MinUnits = 100
		g, err := b.Reserve(f.ctx, q)
		code(t, err, codes.OK)
		spent := 0
		if resolved {
			reg := &meshv1.SettleRequest{ReservationId: g.ReservationId, FencingEpoch: g.FencingEpoch, SettleSeq: 1, AuthorizedThroughUnits: 100, UnresolvedAttemptIds: []string{"attempt"}}
			_, err = b.Settle(f.ctx, reg)
			code(t, err, codes.OK)
			spent = 24
			complete(reg, uint64(spent))
			reg.Final = false
			_, err = b.Settle(f.ctx, reg)
			code(t, err, codes.OK)
		}
		b.now = func() time.Time { return time.Now().Add(time.Minute) }
		code(t, b.sweep(f.ctx), codes.OK)
		var active, held, actual, used, wrong int
		if err := db.QueryRow(`SELECT active_calls,reserved_spend_micros,settled_spend_micros FROM factory_v2.turn_grant WHERE turn_id='t'`).Scan(&active, &held, &actual); err != nil || active != 0 || held != 0 || actual != spent {
			t.Fatalf("active=%d held=%d actual=%d err=%v", active, held, actual, err)
		}
		if err := db.QueryRow(`SELECT (body->>'Used')::int FROM factory_v2.mesh_meter_records WHERE kind='claim' AND id='j1'`).Scan(&used); err != nil || used != spent {
			t.Fatalf("used=%d err=%v", used, err)
		}
		if err := db.QueryRow(`SELECT count(*) FROM factory_v2.mesh_meter_accounts WHERE path LIKE 'tenant=t1%' AND used<>$1`, spent).Scan(&wrong); err != nil || wrong != 0 {
			t.Fatalf("wrong prefixes=%d err=%v", wrong, err)
		}
	}
}

func TestPostgresReplayPendingUsage(t *testing.T) {
	f, db, replica := postgresFixture(t)
	b := replica()
	// The sink rejects the settlement record before the process stops.
	b.sink = func(context.Context, UsageEnvelope) error { return errors.New("sink offline") }
	q := request()
	grant, err := b.Reserve(f.ctx, q)
	code(t, err, codes.OK)
	reg := &meshv1.SettleRequest{ReservationId: grant.ReservationId, FencingEpoch: grant.FencingEpoch, SettleSeq: 1, AuthorizedThroughUnits: grant.GrantedUnits, UnresolvedAttemptIds: []string{"attempt"}}
	_, err = b.Settle(f.ctx, reg)
	code(t, err, codes.OK)
	complete(reg, 6)
	_, err = b.Settle(f.ctx, reg)
	code(t, err, codes.OK)
	e := tokens("infra")
	e.Kind = &meshv1.UsageEvent_Infra{Infra: &meshv1.InfraUsage{CpuMs: 22}}
	// Commit the raw usage transaction, then stop before the first sink call.
	err = b.store.update(f.ctx, func(tx ledgerTx) error {
		_, err := b.record(tx, principal{role: "infra"}, []*meshv1.UsageEvent{e}, nil)
		return err
	})
	code(t, err, codes.OK)
	pending := func(want int) {
		t.Helper()
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM factory_v2.mesh_meter_records WHERE kind='event' AND NOT delivered`).Scan(&n); err != nil || n != want {
			t.Fatalf("pending=%d want=%d err=%v", n, want, err)
		}
	}
	pending(2)
	// Retention must not discard unacknowledged events.
	b.now = func() time.Time { return time.Now().Add(retention + time.Hour) }
	code(t, b.sweep(f.ctx), codes.OK)
	pending(2)
	for range 2 {
		code(t, replica().ReplayPendingUsage(f.ctx), codes.OK)
	}
	pending(0)
	if len(f.out) != 2 || f.out[0].UsageEventID != "infra" || f.out[0].CPUDeltaMS != 22 || f.out[1].UsageEventID != "usage" || f.out[1].Tokens.GetOutputTokens() != 12 {
		t.Fatalf("replay=%+v", f.out)
	}
}

// Factory actors get a new name per turn. The seeded tenant and atespace
// accounts must be enough for them, and nothing less may be.
func TestPostgresDynamicActors(t *testing.T) {
	_, db, _ := postgresFixture(t)
	key, set := keyPair(t, "k")
	verifier, err := newChargeVerifier(set, "")
	if err != nil {
		t.Fatal(err)
	}
	b := newBridge(postgresLedger{pgtest.OpenAsRole(t, db, "factory_broker_accounting")}, verifier, "", nil)
	b.auth.local = true
	reserve := func(tenant, atespace, actor string) error {
		t.Helper()
		if _, err := db.Exec(`INSERT INTO factory_v2.turn_grant
 (turn_id,workflow_id,turn_seq,atespace,pool_namespace,pool_name,actor_name,actor_uid,state,role,
 output_prefix,max_concurrency,max_spend_micros,expires_at)
 VALUES ($1,$1,1,$2,'pools','pool',$1,$3,'active','coder','out',1,1000,now()+interval '1 hour')`, actor, atespace, "uid-"+actor); err != nil {
			t.Fatal(err)
		}
		c := testClaims()
		c.JTI, c.TenantID, c.ActorUID = "jti-"+actor, tenant, "uid-"+actor
		c.Subjects = []chargeSubject{{"tenant", tenant}, {"atespace", atespace}, {"actor", actor}, {"actor_uid", "uid-" + actor}}
		q := request()
		q.RequestId, q.Jti, q.JtiCap, q.MinUnits, q.Subjects = "r-"+actor, nil, nil, 40, nil
		for _, s := range c.Subjects {
			q.Subjects = append(q.Subjects, &meshv1.Subject{Kind: s.Kind, Id: s.ID})
		}
		ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("x-mesh-charge-token", signed(t, key, "k", "mesh-charge+jwt", "EdDSA", c)))
		_, err := b.Reserve(ctx, q)
		return err
	}
	used := func(path string) (n int64) {
		t.Helper()
		if err := db.QueryRow(`SELECT used FROM factory_v2.mesh_meter_accounts WHERE path=$1`, path).Scan(&n); err != nil {
			t.Fatal(path, err)
		}
		return n
	}

	code(t, reserve("homelab", "factory-r-homelab", "coder-turn-1"), codes.OK)
	code(t, reserve("homelab", "factory-r-homelab", "coder-turn-2"), codes.OK)
	code(t, reserve("homelab", "factory-fable", "fable-turn-1"), codes.OK)
	if n := used("tenant=homelab/atespace=factory-r-homelab"); n != 80 {
		t.Fatalf("atespace used = %d", n)
	}
	code(t, reserve("homelab", "not-funded", "stray"), codes.ResourceExhausted)
	code(t, reserve("other", "factory-r-homelab", "foreign"), codes.ResourceExhausted)
	if n := used("tenant=homelab"); n != 120 {
		t.Fatalf("a refused call debited the tenant: %d", n)
	}
	if _, err := db.Exec(`UPDATE factory_v2.mesh_meter_accounts SET funded=used+39 WHERE path='tenant=homelab/atespace=factory-r-homelab'`); err != nil {
		t.Fatal(err)
	}
	code(t, reserve("homelab", "factory-r-homelab", "coder-turn-3"), codes.ResourceExhausted)
	if n := used("tenant=homelab"); n != 120 {
		t.Fatalf("a refused call debited the tenant: %d", n)
	}
}

func TestPostgresDailyRefill(t *testing.T) {
	f, db, replica := postgresFixture(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	type account struct{ funded, used int64 }
	read := func(path string) (a account) {
		t.Helper()
		if err := db.QueryRow(`SELECT funded,used FROM factory_v2.mesh_meter_accounts WHERE path=$1`, path).Scan(&a.funded, &a.used); err != nil {
			t.Fatal(path, err)
		}
		return a
	}
	want := func(path string, a account) {
		t.Helper()
		if got := read(path); got != a {
			t.Errorf("%s = %+v, want %+v", path, got, a)
		}
	}
	refill := func(b *bridge, now time.Time) (n int) {
		t.Helper()
		code(t, b.store.update(f.ctx, func(tx ledgerTx) error {
			var err error
			n, err = tx.refill(now)
			return err
		}), codes.OK)
		return n
	}
	const usd = 1_000_000

	// The migration gave each seeded account its first funding as the budget.
	var seeded, wrong int
	if err := db.QueryRow(`SELECT count(*), count(*) FILTER (WHERE daily_budget <> 100000000)
 FROM factory_v2.mesh_meter_accounts WHERE path LIKE 'tenant=homelab%'`).Scan(&seeded, &wrong); err != nil || seeded == 0 || wrong != 0 {
		t.Fatalf("seeded=%d wrong=%d err=%v", seeded, wrong, err)
	}
	// The zone account gets a budget. The tenant account of t1 stays without one.
	const budgeted, unbudgeted = "tenant=t1/zone=coder", "tenant=t1"
	exec(`UPDATE factory_v2.mesh_meter_accounts SET daily_budget=500 WHERE path=$1`, budgeted)
	exec(`UPDATE factory_v2.mesh_meter_accounts SET used=$1 WHERE path='tenant=homelab'`, 60*usd)
	exec(`UPDATE factory_v2.mesh_meter_accounts SET funded=$1,used=$2 WHERE path='tenant=homelab/zone=reviewer'`, 500*usd, 10*usd)
	b := replica()
	q := request()
	q.MinUnits = 40
	grant, err := b.Reserve(f.ctx, q)
	code(t, err, codes.OK)

	// Same UTC day, also for a caller that claims a later one.
	exec(`UPDATE factory_v2.mesh_meter_accounts SET refilled_at=now()`)
	for _, now := range []time.Time{time.Now(), time.Now().Add(72 * time.Hour)} {
		if n := refill(b, now); n != 0 {
			t.Fatalf("same-day refill at %s = %d", now, n)
		}
	}
	want("tenant=homelab", account{100 * usd, 60 * usd})
	want(budgeted, account{500, 40})

	// The next UTC day.
	exec(`UPDATE factory_v2.mesh_meter_accounts SET refilled_at=now()-interval '1 day'`)
	code(t, b.sweep(f.ctx), codes.OK)
	if n := testutil.ToFloat64(b.metrics.refills); n != float64(seeded+1) {
		t.Fatalf("refilled rows = %v, want %d", n, seeded+1)
	}
	want("tenant=homelab", account{160 * usd, 60 * usd})
	want("tenant=homelab/zone=coder", account{100 * usd, 0})
	want("tenant=homelab/zone=reviewer", account{500 * usd, 10 * usd})
	want(budgeted, account{540, 40})
	want(unbudgeted, account{500, 40})
	var stamped bool
	if err := db.QueryRow(`SELECT refilled_at < now()-interval '1 hour' FROM factory_v2.mesh_meter_accounts WHERE path=$1`, unbudgeted).Scan(&stamped); err != nil || !stamped {
		t.Fatalf("the refill touched an account without a budget: %v", err)
	}
	// A second replica finds nothing left to refill.
	if n := refill(replica(), time.Now()); n != 0 {
		t.Fatalf("second refill = %d", n)
	}

	// The hold from before the refill still settles to its real spend.
	reg := &meshv1.SettleRequest{ReservationId: grant.ReservationId, FencingEpoch: grant.FencingEpoch, SettleSeq: 1, AuthorizedThroughUnits: 40, UnresolvedAttemptIds: []string{"attempt"}}
	_, err = b.Settle(f.ctx, reg)
	code(t, err, codes.OK)
	complete(reg, 23)
	_, err = b.Settle(f.ctx, reg)
	code(t, err, codes.OK)
	want(budgeted, account{540, 23})
	want(unbudgeted, account{500, 23})
}

// The meter roles can call the refill. They cannot set a budget themselves.
func TestPostgresRefillPrivileges(t *testing.T) {
	_, db, _ := postgresFixture(t)
	// Production has this role, and pgtest does not create it.
	if _, err := pgtest.OpenAsRole(t, db, "test").Exec(`DO $$ BEGIN
 IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='factory_mesh_meter') THEN
  CREATE ROLE factory_mesh_meter LOGIN NOINHERIT NOBYPASSRLS;
 END IF; END $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`SELECT factory_v2.provision_roles()`); err != nil {
		t.Fatal(err)
	}
	denied := func(role, query string) {
		t.Helper()
		_, err := pgtest.OpenAsRole(t, db, role).Exec(query)
		if e := (*pq.Error)(nil); !errors.As(err, &e) || e.Code != "42501" {
			t.Errorf("%s: %s: got %v, want permission denied", role, query, err)
		}
	}
	for _, role := range []string{"factory_mesh_meter", "factory_broker_accounting"} {
		if _, err := pgtest.OpenAsRole(t, db, role).Exec(`SELECT factory_v2.mesh_meter_refill_accounts()`); err != nil {
			t.Errorf("%s cannot refill: %v", role, err)
		}
		for _, set := range []string{"funded=funded+1", "daily_budget=daily_budget+1", "refilled_at=now()"} {
			denied(role, `UPDATE factory_v2.mesh_meter_accounts SET `+set)
		}
	}
	denied("factory_v2_artifacts", `SELECT factory_v2.mesh_meter_refill_accounts()`)
}
