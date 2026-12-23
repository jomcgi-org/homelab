// invariant: FACT-12
package main

import (
	"database/sql"
	"os"
	"testing"

	meshv1 "github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/pgtest"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

func TestPostgresSharedGrant(t *testing.T) {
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
