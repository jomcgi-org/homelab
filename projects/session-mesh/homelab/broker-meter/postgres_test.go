// invariant: FACT-12
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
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

func TestPostgresInfraRollup(t *testing.T) {
	f, db, replica := postgresFixture(t)
	if _, err := db.Exec(`INSERT INTO factory_v2.mesh_meter_records(kind,id,body,retain_until)
 VALUES('cpu','uid1/run1','40',now()+interval '1 day')`); err != nil {
		t.Fatal(err)
	}
	// jsonb must keep each bit of a counter above the int64 range.
	const egress = 1<<63 + 1
	for i, u := range []*meshv1.InfraUsage{
		{CpuMs: 55, MemoryMibSec: 9, WallSec: 3, EgressBytes: egress, SnapshotMib: 2},
		{CpuMs: 30, MemoryMibSec: 12, WallSec: 2, EgressBytes: egress + 1},
	} {
		q := &meshv1.EmitUsageRequest{UsageEvents: []*meshv1.UsageEvent{infraEvent([]string{"a", "b"}[i], u)}}
		for range 2 {
			_, err := replica().EmitUsage(f.ctx, q)
			code(t, err, codes.OK)
		}
	}
	// An unqualified legacy CPU row must not suppress tenant-qualified events.
	if len(f.out) != 2 || f.out[0].CPUDeltaMS != 55 || f.out[0].EgressBytesDelta != egress ||
		f.out[1].CPUDeltaMS != 0 || f.out[1].MemoryMiBSecDelta != 3 || f.out[1].WallSecDelta != 0 || f.out[1].EgressBytesDelta != 1 {
		t.Fatalf("usage = %+v", f.out)
	}
	// An unqualified event reconciles against the legacy CPU row (40 -> 50 = delta 10)
	// and dual-writes the legacy CPU row so older replicas see 50.
	unqual := infraEvent("unqual", &meshv1.InfraUsage{CpuMs: 50, WallSec: 1})
	unqual.Subjects = []*meshv1.Subject{{Kind: "zone", Id: "coder"}}
	_, err := replica().EmitUsage(f.ctx, &meshv1.EmitUsageRequest{UsageEvents: []*meshv1.UsageEvent{unqual}})
	code(t, err, codes.OK)
	if len(f.out) != 3 || f.out[2].CPUDeltaMS != 10 {
		t.Fatalf("unqualified usage = %+v", f.out)
	}
	var legacyCPU uint64
	if err := db.QueryRow(`SELECT body::text FROM factory_v2.mesh_meter_records
 WHERE kind='cpu' AND id='uid1/run1'`).Scan(&legacyCPU); err != nil || legacyCPU != 50 {
		t.Fatalf("dual-written legacy cpu = %d, %v", legacyCPU, err)
	}
	var body string
	var days float64
	if err := db.QueryRow(`SELECT body::text, extract(epoch FROM retain_until-now())/86400 FROM factory_v2.mesh_meter_records
 WHERE kind='infra' AND id='t1/uid1/run1'`).Scan(&body, &days); err != nil {
		t.Fatal(err)
	}
	var got infraRollup
	if err := json.Unmarshal([]byte(body), &got); err != nil || days < 29.9 || days > 30.1 ||
		got != (infraRollup{CPUMs: 55, MemoryMiBSec: 12, WallSec: 3, EgressBytes: egress + 1, SnapshotMiB: 2}) {
		t.Fatalf("rollup = %s for %v days, %v", body, days, err)
	}
	// Infra usage is observability only (MESH-10).
	var used int64
	if err := db.QueryRow(`SELECT (SELECT sum(used) FROM factory_v2.mesh_meter_accounts)
 + (SELECT sum(reserved_spend_micros+settled_spend_micros) FROM factory_v2.turn_grant)`).Scan(&used); err != nil || used != 0 {
		t.Fatalf("infra usage charged %d, %v", used, err)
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

	// The migrations gave each seeded account its daily budget. The perf pool has
	// none, so no refill touches it.
	var seeded, wrong int
	if err := db.QueryRow(`SELECT count(*) FILTER (WHERE daily_budget > 0), count(*) FILTER (WHERE daily_budget <> CASE path
		WHEN 'tenant=homelab' THEN 2500000000
		WHEN 'tenant=homelab/zone=reviewer' THEN 1000000000
		WHEN 'tenant=homelab/atespace=factory-r-homelab-review' THEN 1000000000
		WHEN 'tenant=homelab/zone=coder' THEN 1000000000
		WHEN 'tenant=homelab/atespace=factory-r-homelab' THEN 1000000000
		WHEN 'tenant=homelab/factory-pool' THEN 1000000000
		WHEN 'tenant=homelab/factory-pool/perf' THEN 0
		WHEN 'tenant=homelab/zone=orchestrator' THEN 500000000
		WHEN 'tenant=homelab/zone=factory_orchestrator' THEN 500000000
		WHEN 'tenant=homelab/atespace=factory-r-homelab-orchestrator' THEN 500000000
		WHEN 'tenant=homelab/atespace=factory-r-homelab-factory-orchestrator' THEN 500000000
		WHEN 'tenant=homelab/atespace=live-apps' THEN 25000000
		ELSE 100000000
	END) FROM factory_v2.mesh_meter_accounts WHERE path LIKE 'tenant=homelab%'`).Scan(&seeded, &wrong); err != nil || seeded == 0 || wrong != 0 {
		t.Fatalf("seeded=%d wrong=%d err=%v", seeded, wrong, err)
	}
	// The zone account gets a budget. The tenant account of t1 stays without one.
	const budgeted, unbudgeted = "tenant=t1/zone=coder", "tenant=t1"
	exec(`UPDATE factory_v2.mesh_meter_accounts SET daily_budget=500 WHERE path=$1`, budgeted)
	exec(`UPDATE factory_v2.mesh_meter_accounts SET used=$1 WHERE path='tenant=homelab'`, 60*usd)
	exec(`UPDATE factory_v2.mesh_meter_accounts SET funded=$1,used=$2 WHERE path='tenant=homelab/zone=reviewer'`, 1500*usd, 10*usd)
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
	want("tenant=homelab", account{2500 * usd, 60 * usd})
	want(budgeted, account{500, 40})

	// The next UTC day.
	exec(`UPDATE factory_v2.mesh_meter_accounts SET refilled_at=now()-interval '1 day'`)
	code(t, b.sweep(f.ctx), codes.OK)
	if n := testutil.ToFloat64(b.metrics.refills); n != float64(seeded+1) {
		t.Fatalf("refilled rows = %v, want %d", n, seeded+1)
	}
	want("tenant=homelab", account{2560 * usd, 60 * usd})
	want("tenant=homelab/zone=coder", account{1000 * usd, 0})
	want("tenant=homelab/zone=reviewer", account{1500 * usd, 10 * usd})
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

// openMeterRole connects as the role of broker-meter. Production has this role,
// and pgtest does not create it.
func openMeterRole(t *testing.T, db *sql.DB) *sql.DB {
	t.Helper()
	if _, err := pgtest.OpenAsRole(t, db, "test").Exec(`DO $$ BEGIN
 IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='factory_mesh_meter') THEN
  CREATE ROLE factory_mesh_meter LOGIN NOINHERIT NOBYPASSRLS;
 END IF; END $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`SELECT factory_v2.provision_roles()`); err != nil {
		t.Fatal(err)
	}
	return pgtest.OpenAsRole(t, db, "factory_mesh_meter")
}

// The meter roles can call the refill. They cannot set a budget themselves.
func TestPostgresRefillPrivileges(t *testing.T) {
	_, db, _ := postgresFixture(t)
	openMeterRole(t, db)
	denied := func(role, query string) {
		t.Helper()
		_, err := pgtest.OpenAsRole(t, db, role).Exec(query)
		if e := (*pq.Error)(nil); !errors.As(err, &e) || e.Code != "42501" {
			t.Errorf("%s: %s: got %v, want permission denied", role, query, err)
		}
	}
	const incurred = `SELECT * FROM factory_v2.broker_reserve_incurred('r','coder','none','worker','provider','model-1',1)`
	denied("factory_v2_artifacts", incurred)
	for _, role := range []string{"factory_mesh_meter", "factory_broker_accounting"} {
		if _, err := pgtest.OpenAsRole(t, db, role).Exec(`SELECT factory_v2.mesh_meter_refill_accounts()`); err != nil {
			t.Errorf("%s cannot refill: %v", role, err)
		}
		for _, set := range []string{"funded=funded+1", "daily_budget=daily_budget+1", "default_user_daily_budget=default_user_daily_budget+1", "refilled_at=now()", "allocated=0", "parent_path=NULL"} {
			denied(role, `UPDATE factory_v2.mesh_meter_accounts SET `+set)
		}
		denied(role, `INSERT INTO factory_v2.mesh_meter_accounts(path,funded) VALUES('tenant=homelab/atespace=live-apps/user=x',1)`)
		var opened bool
		if err := pgtest.OpenAsRole(t, db, role).QueryRow(`SELECT factory_v2.mesh_meter_ensure_user_account('homelab','live-apps',$1)`, role).Scan(&opened); err != nil || !opened {
			t.Errorf("%s cannot open a user account: %t, %v", role, opened, err)
		}
		if _, err := pgtest.OpenAsRole(t, db, role).Exec(incurred); err != nil {
			t.Errorf("%s cannot record incurred work: %v", role, err)
		}
	}
	const move = `SELECT * FROM factory_v2.mesh_meter_move_budget('allocate','r','tenant=homelab/factory-pool','tenant=homelab/factory-pool/wi=x',1,'why','me')`
	if _, err := pgtest.OpenAsRole(t, db, "factory_mesh_meter").Exec(move); err != nil {
		t.Errorf("factory_mesh_meter cannot move budget: %v", err)
	}
	denied("factory_broker_accounting", move)
	denied("factory_v2_artifacts", move)
	denied("factory_v2_artifacts", `SELECT factory_v2.mesh_meter_refill_accounts()`)
	denied("factory_v2_artifacts", `SELECT factory_v2.mesh_meter_ensure_user_account('homelab','live-apps','x')`)
}

func TestPostgresEnsureUserAccount(t *testing.T) {
	_, db, _ := postgresFixture(t)
	const scope = "tenant=homelab/atespace=live-apps"
	ensure := func(tenant, atespace, user any) bool {
		t.Helper()
		var ok bool
		if err := db.QueryRow(`SELECT factory_v2.mesh_meter_ensure_user_account($1,$2,$3)`, tenant, atespace, user).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	accounts := func() (n int) {
		t.Helper()
		if err := db.QueryRow(`SELECT count(*) FROM factory_v2.mesh_meter_accounts`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	var funded, daily, perUser int64
	if err := db.QueryRow(`SELECT funded,daily_budget,default_user_daily_budget FROM factory_v2.mesh_meter_accounts WHERE path=$1`, scope).Scan(&funded, &daily, &perUser); err != nil ||
		funded != 25_000_000 || daily != 25_000_000 || perUser != 10_000_000 {
		t.Fatalf("seed = %d, %d, %d, %v", funded, daily, perUser, err)
	}
	before := accounts()
	long := strings.Repeat("a", 129)
	for _, bad := range [][3]any{
		{"homelab", "factory-r-homelab", "ada"}, // no default budget
		{"homelab", "unknown", "ada"},
		{"other", "live-apps", "ada"},
		{"homelab", "live-apps", ""},
		{"homelab", "live-apps", "a/b"},
		{"homelab", "live-apps", "a=b"},
		{"homelab", "live-apps", "ada\n"},
		{"homelab", "live-apps", long},
		{"homelab", "live-apps", nil},
		{"homelab", "", "ada"},
		{"homelab/atespace=live-apps", "live-apps", "ada"},
		{nil, "live-apps", "ada"},
	} {
		if ensure(bad[0], bad[1], bad[2]) {
			t.Errorf("opened an account for %v", bad)
		}
	}
	if n := accounts(); n != before {
		t.Fatalf("refused calls added %d accounts", n-before)
	}
	if !ensure("homelab", "live-apps", "ada") {
		t.Fatal("no account for a valid user")
	}
	// A later call keeps the account as it is.
	if _, err := db.Exec(`UPDATE factory_v2.mesh_meter_accounts SET used=7,daily_budget=5 WHERE path=$1`, scope+"/user=ada"); err != nil {
		t.Fatal(err)
	}
	if !ensure("homelab", "live-apps", "ada") {
		t.Fatal("no account for a known user")
	}
	var used int64
	if err := db.QueryRow(`SELECT funded,daily_budget,used FROM factory_v2.mesh_meter_accounts WHERE path=$1`, scope+"/user=ada").Scan(&funded, &daily, &used); err != nil ||
		funded != 10_000_000 || daily != 5 || used != 7 {
		t.Fatalf("user = %d, %d, %d, %v", funded, daily, used, err)
	}
}

func TestPostgresAccountOnlyUserBudget(t *testing.T) {
	f, db, _ := postgresFixture(t)
	key, set := keyPair(t, "k")
	verifier, err := newChargeVerifier(set, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO factory_v2.mesh_meter_accounts(path,funded,daily_budget,default_user_daily_budget)
 VALUES ('tenant=t1/atespace=apps',250,250,100), ('tenant=t1/atespace=other',250,250,0)`); err != nil {
		t.Fatal(err)
	}
	b := newBridge(postgresLedger{pgtest.OpenAsRole(t, db, "factory_broker_accounting")}, verifier, "", f.sink)
	b.auth.local, b.accountOnly = true, []string{"apps"}
	reserve := func(a appCall) (*meshv1.ReserveResponse, context.Context, *meshv1.ReserveRequest, error) {
		t.Helper()
		ctx, q := a.request(t, key)
		g, err := b.Reserve(ctx, q)
		return g, ctx, q, err
	}
	used := func(want ...int64) {
		t.Helper()
		for i, path := range []string{"tenant=t1", "tenant=t1/atespace=apps", "tenant=t1/atespace=apps/user=ada"} {
			var got int64
			if err := db.QueryRow(`SELECT used FROM factory_v2.mesh_meter_accounts WHERE path=$1`, path).Scan(&got); err != nil || got != want[i] {
				t.Fatalf("%s used %d, want %d (%v)", path, got, want[i], err)
			}
		}
	}

	g, ctx, q, err := reserve(appCall{id: "1", atespace: "apps", user: "ada", units: 80})
	code(t, err, codes.OK)
	used(80, 80, 80)
	register, final := settlement(g, q.Subjects, "1", 30)
	for _, step := range []*meshv1.SettleRequest{register, final, final} {
		_, err = b.Settle(ctx, step)
		code(t, err, codes.OK)
	}
	used(30, 30, 30)
	if len(f.out) != 1 || len(f.out[0].Subjects) != 5 || f.out[0].Subjects[2].Kind != "user" || f.out[0].Subjects[2].Id != "ada" {
		t.Fatalf("usage = %+v", f.out)
	}
	var grants int
	if err := db.QueryRow(`SELECT count(*) FROM factory_v2.turn_reservation`).Scan(&grants); err != nil || grants != 0 {
		t.Fatalf("FACT-12 rows = %d, %v", grants, err)
	}

	_, _, _, err = reserve(appCall{id: "2", atespace: "apps", user: "ada", units: 71})
	code(t, err, codes.ResourceExhausted)
	used(30, 30, 30)
	for _, user := range []string{"bob", "cyd"} {
		_, _, _, err = reserve(appCall{id: user, atespace: "apps", user: user, units: 100})
		code(t, err, codes.OK)
	}
	// The atespace has 20 left, and a new user has 100.
	_, _, _, err = reserve(appCall{id: "3", atespace: "apps", user: "dee", units: 21})
	code(t, err, codes.ResourceExhausted)
	used(230, 230, 30)
	var opened int
	if err := db.QueryRow(`SELECT count(*) FROM factory_v2.mesh_meter_accounts WHERE path LIKE '%/user=dee'`).Scan(&opened); err != nil || opened != 0 {
		t.Fatalf("a refused call opened %d accounts, %v", opened, err)
	}

	// Without a user, or in another atespace, only a turn grant can pay. No
	// grant exists for either call.
	_, _, _, err = reserve(appCall{id: "4", atespace: "apps", units: 1})
	code(t, err, codes.ResourceExhausted)
	if _, err := db.Exec(`INSERT INTO factory_v2.mesh_meter_accounts(path,funded) VALUES('tenant=t1/atespace=other/user=ada',100)`); err != nil {
		t.Fatal(err)
	}
	_, _, _, err = reserve(appCall{id: "5", atespace: "other", user: "ada", units: 1})
	code(t, err, codes.ResourceExhausted)
	used(230, 230, 30)

	// The next UTC day gives the user a new budget above what the user spent.
	if _, err := db.Exec(`UPDATE factory_v2.mesh_meter_accounts SET refilled_at=now()-interval '1 day'`); err != nil {
		t.Fatal(err)
	}
	code(t, b.sweep(f.ctx), codes.OK)
	_, _, _, err = reserve(appCall{id: "6", atespace: "apps", user: "ada", units: 100})
	code(t, err, codes.OK)
	used(330, 330, 130)
	snapshot, err := b.store.snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, account := range snapshot.accounts {
		if strings.Contains(account.path, "user=") {
			t.Fatalf("the metrics name a user: %s", account.path)
		}
	}
}
