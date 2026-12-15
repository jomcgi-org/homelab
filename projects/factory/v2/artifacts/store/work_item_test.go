package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/pgtest"
)

func TestWorkItemStopGenerationAndIntentFencing(t *testing.T) {
	ctx := context.Background()
	ownerDB := openTestDB(t)
	artifactsDB := pgtest.OpenAsRole(t, ownerDB, "factory_v2_artifacts")
	st := &Store{DB: artifactsDB}

	const key = "wi/homelab/HOME/HOME-2100"

	// Unknown work item returns ErrNotFound.
	if _, err := st.GetWorkItemState(ctx, key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetWorkItemState(unknown) = %v, want ErrNotFound", err)
	}

	// Reserve intent at initial generation 0 succeeds.
	intent1, created, err := st.ReserveWriteIntent(ctx, ReserveWriteIntentParams{
		IntentID:               "intent-push-1",
		WorkItemKey:            key,
		ExpectedStopGeneration: 0,
		ActionKind:             "guarded_push",
		PayloadDigest:          "sha256:aaa111",
	})
	if err != nil || !created || intent1.StopGeneration != 0 || intent1.Status != IntentStatusReserved {
		t.Fatalf("ReserveWriteIntent(1) = %+v created=%v err=%v", intent1, created, err)
	}

	// Idempotent retry with identical payload returns created=false.
	intent1Retry, created, err := st.ReserveWriteIntent(ctx, ReserveWriteIntentParams{
		IntentID:               "intent-push-1",
		WorkItemKey:            key,
		ExpectedStopGeneration: 0,
		ActionKind:             "guarded_push",
		PayloadDigest:          "sha256:aaa111",
	})
	if err != nil || created || intent1Retry.IntentID != intent1.IntentID {
		t.Fatalf("idempotent ReserveWriteIntent = %+v created=%v err=%v", intent1Retry, created, err)
	}

	// Conflicting digest for the same intent_id returns ErrConflict.
	if _, _, err := st.ReserveWriteIntent(ctx, ReserveWriteIntentParams{
		IntentID:               "intent-push-1",
		WorkItemKey:            key,
		ExpectedStopGeneration: 0,
		ActionKind:             "guarded_push",
		PayloadDigest:          "sha256:different",
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting digest err = %v, want ErrConflict", err)
	}

	// Settle intent1 to settled, then transition to compensated (HOME-138-1).
	settled, err := st.SettleWriteIntent(ctx, SettleWriteIntentParams{
		IntentID:    "intent-push-1",
		WorkItemKey: key,
		Status:      IntentStatusSettled,
		ExternalID:  "pr#999",
	})
	if err != nil || settled.Status != IntentStatusSettled || settled.ExternalID != "pr#999" || settled.SettledAt == nil {
		t.Fatalf("SettleWriteIntent(settled) = %+v err=%v", settled, err)
	}

	// Stop atomically increments stop_generation to 1.
	gen1, err := st.StopWorkItem(ctx, key)
	if err != nil || gen1.StopGeneration != 1 || gen1.State != WorkItemStateStopped {
		t.Fatalf("StopWorkItem(1) = %+v err=%v", gen1, err)
	}

	// Any write intent under stale generation 0 is rejected with ErrStaleGeneration.
	if _, _, err := st.ReserveWriteIntent(ctx, ReserveWriteIntentParams{
		IntentID:               "intent-pr-stale",
		WorkItemKey:            key,
		ExpectedStopGeneration: 0,
		ActionKind:             "create_pr",
		PayloadDigest:          "sha256:bbb222",
	}); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("stale generation ReserveWriteIntent err = %v, want ErrStaleGeneration", err)
	}

	// Even retrying an earlier intent_id under stale generation 0 returns ErrStaleGeneration.
	if _, _, err := st.ReserveWriteIntent(ctx, ReserveWriteIntentParams{
		IntentID:               "intent-push-1",
		WorkItemKey:            key,
		ExpectedStopGeneration: 0,
		ActionKind:             "guarded_push",
		PayloadDigest:          "sha256:aaa111",
	}); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("stale retry ReserveWriteIntent err = %v, want ErrStaleGeneration", err)
	}

	// Settled intent can transition to compensated after stop.
	comp, err := st.SettleWriteIntent(ctx, SettleWriteIntentParams{
		IntentID:    "intent-push-1",
		WorkItemKey: key,
		Status:      IntentStatusCompensated,
		ExternalID:  "pr#999",
	})
	if err != nil || comp.Status != IntentStatusCompensated {
		t.Fatalf("SettleWriteIntent(compensated) = %+v err=%v", comp, err)
	}

	// Cannot move a compensated intent back to settled.
	if _, err := st.SettleWriteIntent(ctx, SettleWriteIntentParams{
		IntentID:    "intent-push-1",
		WorkItemKey: key,
		Status:      IntentStatusSettled,
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("compensated -> settled err = %v, want ErrConflict", err)
	}

	// GetWorkItemState returns current generation and intents.
	state, err := st.GetWorkItemState(ctx, key)
	if err != nil {
		t.Fatalf("GetWorkItemState: %v", err)
	}
	if state.Generation.StopGeneration != 1 || state.Generation.State != WorkItemStateStopped || len(state.Intents) != 1 {
		t.Fatalf("unexpected WorkItemState: %+v", state)
	}
}

func TestWorkItemStopGenerationConcurrentMonotonicity(t *testing.T) {
	ctx := context.Background()
	ownerDB := openTestDB(t)
	artifactsDB := pgtest.OpenAsRole(t, ownerDB, "factory_v2_artifacts")
	st := &Store{DB: artifactsDB}

	const key = "wi/homelab/HOME/HOME-2101"
	const workers = 8

	var wg sync.WaitGroup
	gens := make([]int64, workers)
	errs := make([]error, workers)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			g, err := st.StopWorkItem(ctx, key)
			gens[idx] = g.StopGeneration
			errs[idx] = err
		}(i)
	}
	wg.Wait()

	seen := make(map[int64]bool, workers)
	for i := range workers {
		if errs[i] != nil {
			t.Fatalf("concurrent StopWorkItem[%d]: %v", i, errs[i])
		}
		if seen[gens[i]] {
			t.Fatalf("duplicate stop_generation %d observed", gens[i])
		}
		seen[gens[i]] = true
	}
	for g := int64(1); g <= workers; g++ {
		if !seen[g] {
			t.Fatalf("missing monotonic generation %d in %v", g, gens)
		}
	}
}

func TestWorkItemTablesRLSDeniesOtherRoles(t *testing.T) {
	ctx := context.Background()
	ownerDB := openTestDB(t)
	artifactsDB := pgtest.OpenAsRole(t, ownerDB, "factory_v2_artifacts")
	st := &Store{DB: artifactsDB}

	const key = "wi/homelab/HOME/HOME-2102"
	if _, err := st.StopWorkItem(ctx, key); err != nil {
		t.Fatalf("seed StopWorkItem: %v", err)
	}

	for _, role := range []string{"factory_v2_intsec", "factory_v2_worker", "factory_broker_accounting"} {
		t.Run(role, func(t *testing.T) {
			roleDB := pgtest.OpenAsRole(t, ownerDB, role)
			for _, tbl := range []string{"factory_v2.work_item_generation", "factory_v2.external_write_intent"} {
				var count int
				if err := roleDB.QueryRowContext(ctx, fmt.Sprintf("SELECT count(*) FROM %s", tbl)).Scan(&count); err == nil {
					t.Fatalf("role %s unexpectedly read %s (count=%d)", role, tbl, count)
				}
			}
		})
	}
}
