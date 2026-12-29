package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/lib/pq"

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/pgtest"
)

func TestMain(m *testing.M) {
	os.Exit(pgtest.Main(m))
}

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestRLSIsolatesArtifactsAndIntsecRoles(t *testing.T) {
	ctx := context.Background()
	ownerDB := openTestDB(t)
	artifactsDB := pgtest.OpenAsRole(t, ownerDB, "factory_v2_artifacts")
	intsecDB := pgtest.OpenAsRole(t, ownerDB, "factory_v2_intsec")
	workerDB := pgtest.OpenAsRole(t, ownerDB, "factory_v2_worker")

	artifactsStore := &Store{DB: artifactsDB}
	intsecStore := &Store{DB: intsecDB}

	expires := time.Now().UTC().Add(time.Hour)

	// 1. factory_v2_artifacts inserts a standard grant and activates it.
	stdGrant, created, err := artifactsStore.ReserveGrant(ctx, ReserveGrantParams{
		TurnID:         "turn-std-1",
		WorkflowID:     "wi/homelab/HOME/1",
		TurnSeq:        1,
		Atespace:       "factory-r-homelab",
		PoolNamespace:  "factory-r-homelab",
		PoolName:       "coder-v2",
		ActorName:      "turn-std-1-g1",
		Generation:     1,
		Role:           "coder",
		ModelAllowlist: []string{"claude-sonnet-4-5"},
		TaskPin:        "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		InputKeys:      []InputRef{{Name: "prompt.md", S3Key: "v2/runs/wf/0001-turn-std-1/prompt.md"}},
		OutputPrefix:   "v2/runs/wf/0001-turn-std-1",
		MaxConcurrency: 2,
		MaxSpendMicros: 500_000,
		ExpiresAt:      expires,
	})
	if err != nil || !created {
		t.Fatalf("reserve standard grant: created=%v err=%v", created, err)
	}
	if _, err := artifactsStore.ActivateGrant(ctx, stdGrant.TurnID, "uid-std-1"); err != nil {
		t.Fatalf("activate standard grant: %v", err)
	}

	// 2. factory_v2_intsec inserts a factory-intsec grant and activates it.
	intsecGrant, created, err := intsecStore.ReserveGrant(ctx, ReserveGrantParams{
		TurnID:         "turn-intsec-1",
		WorkflowID:     "pass/intsec/2026-12-13",
		TurnSeq:        1,
		Atespace:       "factory-intsec",
		PoolNamespace:  "factory-intsec",
		PoolName:       "intsec",
		ActorName:      "turn-intsec-1-g1",
		Generation:     1,
		Role:           "intsec",
		ModelAllowlist: []string{"claude-opus-4-5"},
		TaskPin:        "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		InputKeys:      []InputRef{{Name: "prompt.md", S3Key: "v2/runs/intsec/0001-turn-intsec-1/prompt.md"}},
		OutputPrefix:   "v2/runs/intsec/0001-turn-intsec-1",
		MaxConcurrency: 1,
		MaxSpendMicros: 1_000_000,
		ExpiresAt:      expires,
	})
	if err != nil || !created {
		t.Fatalf("reserve intsec grant: created=%v err=%v", created, err)
	}
	if _, err := intsecStore.ActivateGrant(ctx, intsecGrant.TurnID, "uid-intsec-1"); err != nil {
		t.Fatalf("activate intsec grant: %v", err)
	}

	// 3. Prove factory_v2_artifacts CANNOT SELECT, INSERT, UPDATE, or DELETE factory-intsec rows.
	var count int
	if err := artifactsDB.QueryRowContext(ctx, `SELECT count(*) FROM factory_v2.turn_grant WHERE atespace = 'factory-intsec'`).Scan(&count); err != nil {
		t.Fatalf("artifacts select intsec: %v", err)
	}
	if count != 0 {
		t.Fatalf("factory_v2_artifacts saw %d factory-intsec grants, want 0", count)
	}
	if _, err := artifactsDB.ExecContext(ctx, `
		INSERT INTO factory_v2.turn_grant (
			turn_id, workflow_id, turn_seq, atespace, pool_namespace, pool_name,
			actor_name, state, role, output_prefix, expires_at
		) VALUES ('turn-illegal-1', 'wf', 1, 'factory-intsec', 'factory-intsec', 'intsec', 'a1', 'reserved', 'intsec', 'v2/x', now() + interval '1 hour')
	`); err == nil {
		t.Fatal("factory_v2_artifacts inserted factory-intsec row; expected RLS violation")
	}
	res, err := artifactsDB.ExecContext(ctx, `UPDATE factory_v2.turn_grant SET state = 'revoked' WHERE turn_id = 'turn-intsec-1'`)
	if err != nil {
		t.Fatalf("artifacts update intsec errored unexpectedly: %v", err)
	}
	if n, _ := res.RowsAffected(); n != 0 {
		t.Fatalf("factory_v2_artifacts updated %d factory-intsec rows, want 0", n)
	}
	res, err = artifactsDB.ExecContext(ctx, `DELETE FROM factory_v2.turn_grant WHERE turn_id = 'turn-intsec-1'`)
	if err != nil {
		t.Fatalf("artifacts delete intsec errored unexpectedly: %v", err)
	}
	if n, _ := res.RowsAffected(); n != 0 {
		t.Fatalf("factory_v2_artifacts deleted %d factory-intsec rows, want 0", n)
	}

	// 4. Prove factory_v2_intsec CANNOT SELECT, INSERT, UPDATE, or DELETE non-factory-intsec rows.
	if err := intsecDB.QueryRowContext(ctx, `SELECT count(*) FROM factory_v2.turn_grant WHERE atespace <> 'factory-intsec'`).Scan(&count); err != nil {
		t.Fatalf("intsec select std: %v", err)
	}
	if count != 0 {
		t.Fatalf("factory_v2_intsec saw %d non-intsec grants, want 0", count)
	}
	if _, err := intsecDB.ExecContext(ctx, `
		INSERT INTO factory_v2.turn_grant (
			turn_id, workflow_id, turn_seq, atespace, pool_namespace, pool_name,
			actor_name, state, role, output_prefix, expires_at
		) VALUES ('turn-illegal-2', 'wf', 1, 'factory-r-homelab', 'factory-r-homelab', 'coder-v2', 'a2', 'reserved', 'coder', 'v2/x', now() + interval '1 hour')
	`); err == nil {
		t.Fatal("factory_v2_intsec inserted non-intsec row; expected RLS violation")
	}
	res, err = intsecDB.ExecContext(ctx, `UPDATE factory_v2.turn_grant SET state = 'revoked' WHERE turn_id = 'turn-std-1'`)
	if err != nil {
		t.Fatalf("intsec update std errored unexpectedly: %v", err)
	}
	if n, _ := res.RowsAffected(); n != 0 {
		t.Fatalf("factory_v2_intsec updated %d non-intsec rows, want 0", n)
	}
	res, err = intsecDB.ExecContext(ctx, `DELETE FROM factory_v2.turn_grant WHERE turn_id = 'turn-std-1'`)
	if err != nil {
		t.Fatalf("intsec delete std errored unexpectedly: %v", err)
	}
	if n, _ := res.RowsAffected(); n != 0 {
		t.Fatalf("factory_v2_intsec deleted %d non-intsec rows, want 0", n)
	}

	// 5. Prove cross-domain turn_blob and turn_commit isolation under RLS.
	if _, _, err := intsecStore.PutBlob(ctx, "turn-intsec-1", "findings.jsonl", "v2/runs/intsec/findings.jsonl", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", 12, func(context.Context) error { return nil }); err != nil {
		t.Fatalf("intsec put blob: %v", err)
	}
	if _, err := artifactsStore.GetBlob(ctx, "turn-intsec-1", "findings.jsonl"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("factory_v2_artifacts read intsec blob: err=%v, want ErrNotFound", err)
	}
	if _, err := artifactsDB.ExecContext(ctx, `INSERT INTO factory_v2.turn_blob (turn_id, name, s3_key, sha256, size_bytes) VALUES ('turn-intsec-1', 'evil', 'k', '0', 1)`); err == nil {
		t.Fatal("factory_v2_artifacts inserted blob for intsec turn; expected RLS violation")
	}

	// 6. Prove factory_v2_worker has zero direct table privileges.
	if _, err := workerDB.QueryContext(ctx, `SELECT turn_id FROM factory_v2.turn_grant`); err == nil {
		t.Fatal("factory_v2_worker queried turn_grant directly; expected permission denied")
	}
}

func TestBrokerAccountingPrivilegesAndSecurityDefinerFunctions(t *testing.T) {
	ctx := context.Background()
	ownerDB := openTestDB(t)
	artifactsDB := pgtest.OpenAsRole(t, ownerDB, "factory_v2_artifacts")
	intsecDB := pgtest.OpenAsRole(t, ownerDB, "factory_v2_intsec")
	brokerDB := pgtest.OpenAsRole(t, ownerDB, "factory_broker_accounting")

	artifactsStore := &Store{DB: artifactsDB}
	intsecStore := &Store{DB: intsecDB}
	expires := time.Now().UTC().Add(time.Hour)

	// Seed one standard grant and one factory-intsec grant.
	if _, _, err := artifactsStore.ReserveGrant(ctx, ReserveGrantParams{
		TurnID:         "turn-brk-std",
		WorkflowID:     "wf-std",
		TurnSeq:        1,
		Atespace:       "factory-r-homelab",
		PoolNamespace:  "factory-r-homelab",
		PoolName:       "coder-v2",
		ActorName:      "coder-turn-1",
		Role:           "coder",
		ModelAllowlist: []string{"claude-sonnet-4-5", "gpt-5-codex"},
		TaskPin:        "1111111111111111111111111111111111111111",
		InputKeys:      []InputRef{{Name: "prompt.md", S3Key: "v2/prompt.md"}},
		OutputPrefix:   "v2/runs/std/1",
		MaxConcurrency: 1,
		MaxSpendMicros: 200_000,
		ExpiresAt:      expires,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := artifactsStore.ActivateGrant(ctx, "turn-brk-std", "uid-std-1"); err != nil {
		t.Fatal(err)
	}

	if _, _, err := intsecStore.ReserveGrant(ctx, ReserveGrantParams{
		TurnID:         "turn-brk-intsec",
		WorkflowID:     "wf-intsec",
		TurnSeq:        1,
		Atespace:       "factory-intsec",
		PoolNamespace:  "factory-intsec",
		PoolName:       "intsec",
		ActorName:      "intsec-turn-1",
		Role:           "intsec",
		ModelAllowlist: []string{"claude-opus-4-5"},
		TaskPin:        "2222222222222222222222222222222222222222",
		InputKeys:      []InputRef{{Name: "prompt.md", S3Key: "v2/intsec/prompt.md"}},
		OutputPrefix:   "v2/runs/intsec/1",
		MaxConcurrency: 1,
		MaxSpendMicros: 150_000,
		ExpiresAt:      expires,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := intsecStore.ActivateGrant(ctx, "turn-brk-intsec", "uid-intsec-1"); err != nil {
		t.Fatal(err)
	}

	// 1. factory_broker_accounting MUST have zero direct SELECT/UPDATE/INSERT/DELETE on tables.
	for _, q := range []string{
		`SELECT turn_id FROM factory_v2.turn_grant`,
		`UPDATE factory_v2.turn_grant SET input_keys = '[]'::jsonb, output_prefix = 'pwned' WHERE turn_id = 'turn-brk-std'`,
		`SELECT reservation_id FROM factory_v2.turn_reservation`,
		`SELECT turn_id FROM factory_v2.turn_blob`,
		`SELECT turn_id FROM factory_v2.turn_commit`,
	} {
		if _, err := brokerDB.ExecContext(ctx, q); err == nil {
			t.Fatalf("factory_broker_accounting succeeded on direct query %q; expected permission denied", q)
		}
	}

	// 2. broker_lookup_grant succeeds for BOTH standard and factory-intsec, and fails closed on empty UID.
	for _, tc := range []struct {
		atespace, uid, actor, wantTurn, wantPin string
	}{
		{"factory-r-homelab", "uid-std-1", "coder-turn-1", "turn-brk-std", "1111111111111111111111111111111111111111"},
		{"factory-intsec", "uid-intsec-1", "intsec-turn-1", "turn-brk-intsec", "2222222222222222222222222222222222222222"},
	} {
		var turnID, role, taskPin, state string
		var models []string
		var maxConc int
		var maxSpend int64
		err := brokerDB.QueryRowContext(ctx,
			`SELECT turn_id, role, model_allowlist, task_pin, state, max_concurrency, max_spend_micros FROM factory_v2.broker_lookup_grant($1, $2, $3)`,
			tc.atespace, tc.uid, tc.actor,
		).Scan(&turnID, &role, pq.Array(&models), &taskPin, &state, &maxConc, &maxSpend)
		if err != nil {
			t.Fatalf("broker_lookup_grant(%s): %v", tc.atespace, err)
		}
		if turnID != tc.wantTurn || taskPin != tc.wantPin || state != "active" {
			t.Fatalf("unexpected lookup result: turn=%s pin=%s state=%s", turnID, taskPin, state)
		}
	}

	var dummy string
	if err := brokerDB.QueryRowContext(ctx, `SELECT turn_id FROM factory_v2.broker_lookup_grant('factory-r-homelab', '', 'coder-turn-1')`).Scan(&dummy); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("empty actor_uid lookup returned err=%v, want sql.ErrNoRows", err)
	}

	// 3. broker_reserve_call enforces model allowlist, concurrency, idempotency, budget, and uncertain settlement.
	var allowed bool
	var reason, turnID string
	var remaining int64

	// Disallowed model -> rejected.
	if err := brokerDB.QueryRowContext(ctx,
		`SELECT allowed, reason, turn_id, remaining_micros FROM factory_v2.broker_reserve_call('res-bad-model', 'factory-intsec', 'uid-intsec-1', 'intsec-turn-1', 'claude', 'gpt-5-codex', 50000)`,
	).Scan(&allowed, &reason, &turnID, &remaining); err != nil {
		t.Fatal(err)
	}
	if allowed || reason != "model_not_allowed" {
		t.Fatalf("disallowed model got allowed=%v reason=%q, want false/model_not_allowed", allowed, reason)
	}

	// Reserve call 1 on standard grant (100_000 of 200_000, concurrency 1/1).
	if err := brokerDB.QueryRowContext(ctx,
		`SELECT allowed, reason, turn_id, remaining_micros FROM factory_v2.broker_reserve_call('res-1', 'factory-r-homelab', 'uid-std-1', 'coder-turn-1', 'claude', 'claude-sonnet-4-5', 100000)`,
	).Scan(&allowed, &reason, &turnID, &remaining); err != nil {
		t.Fatal(err)
	}
	if !allowed || reason != "ok" || remaining != 100_000 {
		t.Fatalf("res-1 got allowed=%v reason=%q remaining=%d", allowed, reason, remaining)
	}

	// Idempotent retry of res-1 succeeds without double-charging.
	if err := brokerDB.QueryRowContext(ctx,
		`SELECT allowed, reason, turn_id, remaining_micros FROM factory_v2.broker_reserve_call('res-1', 'factory-r-homelab', 'uid-std-1', 'coder-turn-1', 'claude', 'claude-sonnet-4-5', 100000)`,
	).Scan(&allowed, &reason, &turnID, &remaining); err != nil {
		t.Fatal(err)
	}
	if !allowed || remaining != 100_000 {
		t.Fatalf("idempotent retry res-1 got allowed=%v remaining=%d", allowed, remaining)
	}

	// Second concurrent call fails with concurrency_exceeded.
	if err := brokerDB.QueryRowContext(ctx,
		`SELECT allowed, reason, turn_id, remaining_micros FROM factory_v2.broker_reserve_call('res-2', 'factory-r-homelab', 'uid-std-1', 'coder-turn-1', 'claude', 'claude-sonnet-4-5', 50000)`,
	).Scan(&allowed, &reason, &turnID, &remaining); err != nil {
		t.Fatal(err)
	}
	if allowed || reason != "concurrency_exceeded" {
		t.Fatalf("concurrent res-2 got allowed=%v reason=%q, want false/concurrency_exceeded", allowed, reason)
	}

	// Settle res-1 as UNCERTAIN -> active_calls drops to 0, but 100_000 stays conservatively reserved!
	var settled bool
	if err := brokerDB.QueryRowContext(ctx, `SELECT factory_v2.broker_settle_call('res-1', NULL, true)`).Scan(&settled); err != nil || !settled {
		t.Fatalf("settle uncertain res-1: settled=%v err=%v", settled, err)
	}

	// Next call asking for 120_000 fails budget_exceeded (only 100_000 remains after uncertain res-1!).
	if err := brokerDB.QueryRowContext(ctx,
		`SELECT allowed, reason, turn_id, remaining_micros FROM factory_v2.broker_reserve_call('res-3', 'factory-r-homelab', 'uid-std-1', 'coder-turn-1', 'claude', 'claude-sonnet-4-5', 120000)`,
	).Scan(&allowed, &reason, &turnID, &remaining); err != nil {
		t.Fatal(err)
	}
	if allowed || reason != "budget_exceeded" || remaining != 100_000 {
		t.Fatalf("budget exceeded res-3 got allowed=%v reason=%q remaining=%d", allowed, reason, remaining)
	}

	// Next call asking for 80_000 succeeds and settles at actual 40_000.
	if err := brokerDB.QueryRowContext(ctx,
		`SELECT allowed, reason, turn_id, remaining_micros FROM factory_v2.broker_reserve_call('res-4', 'factory-r-homelab', 'uid-std-1', 'coder-turn-1', 'claude', 'claude-sonnet-4-5', 80000)`,
	).Scan(&allowed, &reason, &turnID, &remaining); err != nil {
		t.Fatal(err)
	}
	if !allowed || remaining != 20_000 {
		t.Fatalf("res-4 got allowed=%v remaining=%d", allowed, remaining)
	}
	if err := brokerDB.QueryRowContext(ctx, `SELECT factory_v2.broker_settle_call('res-4', 40000, false)`).Scan(&settled); err != nil || !settled {
		t.Fatalf("settle res-4: settled=%v err=%v", settled, err)
	}

	// Verify immutable fields (input_keys, output_prefix) untouched and accounting exact.
	g, _, _, err := artifactsStore.GetGrant(ctx, "turn-brk-std")
	if err != nil {
		t.Fatal(err)
	}
	if g.OutputPrefix != "v2/runs/std/1" || len(g.InputKeys) != 1 || g.InputKeys[0].S3Key != "v2/prompt.md" {
		t.Fatalf("immutable grant fields mutated: %+v", g)
	}
	if g.ActiveCalls != 0 || g.ReservedSpendMicros != 100_000 || g.SettledSpendMicros != 40_000 {
		t.Fatalf("unexpected accounting state: active=%d reserved=%d settled=%d", g.ActiveCalls, g.ReservedSpendMicros, g.SettledSpendMicros)
	}
}

func TestPendingDemandByPoolCoversUnplacedActiveGrant(t *testing.T) {
	ctx := context.Background()
	ownerDB := openTestDB(t)
	artifactsDB := pgtest.OpenAsRole(t, ownerDB, "factory_v2_artifacts")
	artifactsStore := &Store{DB: artifactsDB}
	expires := time.Now().UTC().Add(time.Hour)
	key := PoolKey{PoolNamespace: "substrate-pilot-systrap", PoolName: "pilot-systrap"}

	if _, _, err := artifactsStore.ReserveGrant(ctx, ReserveGrantParams{
		TurnID:         "turn-scale-zero-1",
		WorkflowID:     "wf-scale-zero",
		TurnSeq:        1,
		Atespace:       "pilot-systrap",
		PoolNamespace:  key.PoolNamespace,
		PoolName:       key.PoolName,
		ActorName:      "turn-scale-zero-1-g1",
		Role:           "coder",
		ModelAllowlist: []string{"claude-sonnet-5-5"},
		OutputPrefix:   "turns/turn-scale-zero-1",
		MaxConcurrency: 1,
		MaxSpendMicros: 50_000,
		ExpiresAt:      expires,
	}); err != nil {
		t.Fatalf("ReserveGrant: %v", err)
	}

	// 1. Reserved grant counts as pending demand.
	demand, err := artifactsStore.PendingDemandByPool(ctx)
	if err != nil {
		t.Fatalf("PendingDemandByPool(reserved): %v", err)
	}
	if demand[key] != 1 {
		t.Fatalf("reserved pending demand = %d, want 1", demand[key])
	}

	// 2. Active grant BEFORE first actor progress STILL counts as pending demand
	// so scale-to-zero Systrap pools wake during ResumeActor retries.
	if _, err := artifactsStore.ActivateGrant(ctx, "turn-scale-zero-1", "uid-scale-1"); err != nil {
		t.Fatalf("ActivateGrant: %v", err)
	}
	demand, err = artifactsStore.PendingDemandByPool(ctx)
	if err != nil {
		t.Fatalf("PendingDemandByPool(active-unplaced): %v", err)
	}
	if demand[key] != 1 {
		t.Fatalf("active unplaced pending demand = %d, want 1", demand[key])
	}

	// 3. Once the actor starts and posts progress, pending demand clears to 0
	// so census source="actors" owns the demand without double-counting.
	if _, err := artifactsStore.RecordProgress(ctx, "turn-scale-zero-1", "running"); err != nil {
		t.Fatalf("RecordProgress: %v", err)
	}
	demand, err = artifactsStore.PendingDemandByPool(ctx)
	if err != nil {
		t.Fatalf("PendingDemandByPool(after-progress): %v", err)
	}
	if demand[key] != 0 {
		t.Fatalf("post-progress pending demand = %d, want 0", demand[key])
	}
}

// A resident grant takes a new request while it is active. The request is demand
// for a worker until the actor reports, and the grant stays in the list that the
// orphan sweep reads.
func TestResidentGrantTakesRequestsAndStaysListed(t *testing.T) {
	ctx := context.Background()
	st := &Store{DB: pgtest.OpenAsRole(t, openTestDB(t), "factory_v2_artifacts")}
	const atespace, turnID = "factory-r-homelab-orchestrator", "feature-t1"
	key := PoolKey{PoolNamespace: "substrate-orchestrator-v2", PoolName: "orchestrator-v2"}
	if _, _, err := st.ReserveGrant(ctx, ReserveGrantParams{
		TurnID: turnID, WorkflowID: "feature", TurnSeq: 1, Atespace: atespace, PoolNamespace: key.PoolNamespace, PoolName: key.PoolName,
		ActorName: "turn-parked-g1", Role: "orchestrator", OutputPrefix: "turns/" + turnID, MaxConcurrency: 1,
		ExpiresAt: time.Now().UTC().Add(7 * 24 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	add := func(name, sum string) error {
		_, _, err := st.AddInputKey(ctx, turnID, InputRef{Name: name, S3Key: "inputs/" + turnID + "/" + name, SHA256: sum}, func(context.Context) error { return nil })
		return err
	}
	pending := func() int64 {
		t.Helper()
		demand, err := st.PendingDemandByPool(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return demand[key]
	}
	listed := func() []GrantSummary {
		t.Helper()
		grants, err := st.ListGrants(ctx, atespace, "", "")
		if err != nil {
			t.Fatal(err)
		}
		return grants
	}
	if err := add("prompt.md", "s1"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ActivateGrantWithActor(ctx, turnID, "uid-1", "turn-parked-g1"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordProgress(ctx, turnID, "parking"); err != nil {
		t.Fatal(err)
	}
	if n := pending(); n != 0 {
		t.Fatalf("a parked actor is %d pending demand", n)
	}
	if got := listed(); len(got) != 1 || got[0].ActorUID != "uid-1" || got[0].State != "active" {
		t.Fatalf("grants = %+v", got)
	}

	// The inputs of the first turn stay as they are.
	if err := add("base.bundle", "s2"); !errors.Is(err, ErrConflict) {
		t.Fatalf("a late input of the first turn: %v", err)
	}
	if err := add("requests/0002/prompt.md", "s3"); err != nil {
		t.Fatal(err)
	}
	if n := pending(); n != 1 {
		t.Fatalf("the request is %d pending demand, want 1", n)
	}
	if _, err := st.RecordProgress(ctx, turnID, "running"); err != nil {
		t.Fatal(err)
	}
	// The retry of a request after a lost answer is no new demand.
	if err := add("requests/0002/prompt.md", "s3"); err != nil || pending() != 0 {
		t.Fatalf("retry: %v, %d pending", err, pending())
	}
	if err := add("requests/0002/prompt.md", "s4"); !errors.Is(err, ErrConflict) {
		t.Fatalf("other bytes: %v", err)
	}

	if _, err := st.RevokeGrant(ctx, turnID); err != nil {
		t.Fatal(err)
	}
	if err := add("requests/0003/prompt.md", "s5"); !errors.Is(err, ErrConflict) {
		t.Fatalf("a request after the revoke: %v", err)
	}
	if got := listed(); len(got) != 0 {
		t.Fatalf("grants after the revoke = %+v", got)
	}
}

// An abort raises the generation once for each target, on an active grant only,
// and only with the role that owns the atespace of the grant.
func TestAbortGrantTurn(t *testing.T) {
	ctx := context.Background()
	ownerDB := openTestDB(t)
	artifacts := &Store{DB: pgtest.OpenAsRole(t, ownerDB, "factory_v2_artifacts")}
	intsec := &Store{DB: pgtest.OpenAsRole(t, ownerDB, "factory_v2_intsec")}
	reserve := func(st *Store, turnID, atespace string) {
		t.Helper()
		if _, _, err := st.ReserveGrant(ctx, ReserveGrantParams{
			TurnID: turnID, WorkflowID: "wf-" + turnID, TurnSeq: 1, Atespace: atespace, PoolNamespace: "ns", PoolName: "pool",
			ActorName: turnID + "-g1", Role: "orchestrator", OutputPrefix: "turns/" + turnID, MaxConcurrency: 1,
			ExpiresAt: time.Now().UTC().Add(time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
	}
	activate := func(st *Store, turnID string) {
		t.Helper()
		if _, err := st.ActivateGrant(ctx, turnID, "uid-"+turnID); err != nil {
			t.Fatal(err)
		}
	}
	abort := func(st *Store, turnID string, generation, want int64, wantErr error) {
		t.Helper()
		g, err := st.AbortGrantTurn(ctx, turnID, generation)
		if !errors.Is(err, wantErr) || g.AbortGeneration != want {
			t.Fatalf("abort %s to %d = %d, %v; want %d, %v", turnID, generation, g.AbortGeneration, err, want, wantErr)
		}
	}

	reserve(artifacts, "a", "factory-r-homelab")
	reserve(artifacts, "b", "factory-r-homelab")
	abort(artifacts, "a", 1, 0, ErrGrantInactive) // still reserved
	activate(artifacts, "a")
	activate(artifacts, "b")

	abort(artifacts, "a", 0, 0, ErrInvalidInput)
	abort(artifacts, "a", 2, 0, ErrConflict)
	abort(artifacts, "a", 1, 1, nil)
	abort(artifacts, "a", 1, 1, nil) // the retry after a lost answer
	abort(artifacts, "a", 2, 2, nil)
	abort(artifacts, "a", 1, 0, ErrConflict)
	abort(artifacts, "missing", 1, 0, ErrNotFound)
	for turnID, want := range map[string]int64{"a": 2, "b": 0} {
		if got, err := artifacts.RecordProgress(ctx, turnID, "running"); err != nil || got != want {
			t.Fatalf("progress of %s = %d, %v; want %d", turnID, got, err, want)
		}
	}

	reserve(intsec, "i", "factory-intsec")
	activate(intsec, "i")
	abort(artifacts, "i", 1, 0, ErrNotFound)
	abort(intsec, "a", 3, 0, ErrNotFound)
	abort(intsec, "i", 1, 1, nil)

	grants, err := artifacts.ListGrants(ctx, "factory-r-homelab", "", "wf-a")
	if err != nil || len(grants) != 1 || grants[0].TurnID != "a" || grants[0].WorkflowID != "wf-a" {
		t.Fatalf("grants of the workflow = %+v, %v", grants, err)
	}
	if _, err := artifacts.RevokeGrant(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	abort(artifacts, "a", 3, 0, ErrGrantInactive)
}
