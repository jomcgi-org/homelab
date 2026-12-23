package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/pgtest"
)

func TestReviewAdmissionConcurrencyCapAndRelease(t *testing.T) {
	ctx := context.Background()
	ownerDB := openTestDB(t)
	artifactsDB := pgtest.OpenAsRole(t, ownerDB, "factory_v2_artifacts")
	st := &Store{DB: artifactsDB}

	// Prove the concurrency cap under concurrent callers (max_concurrency = 2).
	const totalCallers = 6
	const maxConcurrency = 2

	type res struct {
		adm      ReviewAdmission
		admitted bool
		err      error
	}
	results := make([]res, totalCallers)
	var wg sync.WaitGroup
	for i := range totalCallers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			adm, ok, err := st.AcquireReviewSlot(ctx, AcquireReviewSlotParams{
				AdmissionID:    fmt.Sprintf("adm-conc-%d", idx),
				PoolKey:        "factory-r-homelab-review",
				RepoKey:        "jomcgi-org/homelab",
				PRNumber:       100 + idx,
				HeadSHA:        fmt.Sprintf("%040d", idx),
				Kind:           ReviewKindPostPush,
				PriorityTier:   0,
				WorkflowID:     fmt.Sprintf("pr-review/jomcgi-org/homelab/%d", 100+idx),
				MaxConcurrency: maxConcurrency,
				LeaseSeconds:   300,
			})
			results[idx] = res{adm: adm, admitted: ok, err: err}
		}(i)
	}
	wg.Wait()

	var admittedIDs []string
	var queuedIDs []string
	for _, r := range results {
		if r.err != nil {
			t.Fatalf("AcquireReviewSlot error: %v", r.err)
		}
		if r.admitted {
			if r.adm.State != ReviewStateAdmitted || r.adm.QueuePosition != 0 || r.adm.LeaseExpiresAt == nil {
				t.Fatalf("admitted row invalid: %+v", r.adm)
			}
			admittedIDs = append(admittedIDs, r.adm.AdmissionID)
		} else {
			if r.adm.State != ReviewStateQueued || r.adm.QueuePosition < 1 {
				t.Fatalf("queued row invalid: %+v", r.adm)
			}
			queuedIDs = append(queuedIDs, r.adm.AdmissionID)
		}
	}
	if len(admittedIDs) != maxConcurrency {
		t.Fatalf("admitted count = %d, want %d", len(admittedIDs), maxConcurrency)
	}
	if len(queuedIDs) != totalCallers-maxConcurrency {
		t.Fatalf("queued count = %d, want %d", len(queuedIDs), totalCallers-maxConcurrency)
	}

	// Renewing an admitted lease succeeds without consuming another slot.
	firstAdmitted, err := st.GetReviewAdmission(ctx, admittedIDs[0])
	if err != nil {
		t.Fatal(err)
	}
	renewed, ok, err := st.AcquireReviewSlot(ctx, AcquireReviewSlotParams{
		AdmissionID:    firstAdmitted.AdmissionID,
		PoolKey:        firstAdmitted.PoolKey,
		RepoKey:        firstAdmitted.RepoKey,
		PRNumber:       firstAdmitted.PRNumber,
		HeadSHA:        firstAdmitted.HeadSHA,
		Kind:           firstAdmitted.Kind,
		PriorityTier:   firstAdmitted.PriorityTier,
		WorkflowID:     firstAdmitted.WorkflowID,
		MaxConcurrency: maxConcurrency,
		LeaseSeconds:   600,
	})
	if err != nil || !ok || renewed.State != ReviewStateAdmitted {
		t.Fatalf("renew lease: ok=%v state=%s err=%v", ok, renewed.State, err)
	}

	// Releasing a slot is idempotent, and re-acquiring a released ID returns ErrConflict.
	if err := st.ReleaseReviewSlot(ctx, firstAdmitted.AdmissionID); err != nil {
		t.Fatalf("first ReleaseReviewSlot: %v", err)
	}
	if err := st.ReleaseReviewSlot(ctx, firstAdmitted.AdmissionID); err != nil {
		t.Fatalf("idempotent ReleaseReviewSlot: %v", err)
	}
	if _, _, err := st.AcquireReviewSlot(ctx, AcquireReviewSlotParams{
		AdmissionID:    firstAdmitted.AdmissionID,
		PoolKey:        firstAdmitted.PoolKey,
		RepoKey:        firstAdmitted.RepoKey,
		PRNumber:       firstAdmitted.PRNumber,
		HeadSHA:        firstAdmitted.HeadSHA,
		Kind:           firstAdmitted.Kind,
		PriorityTier:   firstAdmitted.PriorityTier,
		WorkflowID:     firstAdmitted.WorkflowID,
		MaxConcurrency: maxConcurrency,
		LeaseSeconds:   300,
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("re-acquire released slot: err=%v, want ErrConflict", err)
	}

	// Cancelling a queued slot is idempotent and prevents later acquisition.
	cancelTarget, err := st.GetReviewAdmission(ctx, queuedIDs[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CancelReviewSlot(ctx, cancelTarget.AdmissionID); err != nil {
		t.Fatalf("CancelReviewSlot: %v", err)
	}
	if err := st.CancelReviewSlot(ctx, cancelTarget.AdmissionID); err != nil {
		t.Fatalf("idempotent CancelReviewSlot: %v", err)
	}
	cancelledRow, err := st.GetReviewAdmission(ctx, cancelTarget.AdmissionID)
	if err != nil || cancelledRow.State != ReviewStateCancelled {
		t.Fatalf("cancelled row = %+v err=%v, want cancelled", cancelledRow, err)
	}
	if _, _, err := st.AcquireReviewSlot(ctx, AcquireReviewSlotParams{
		AdmissionID:    cancelTarget.AdmissionID,
		PoolKey:        cancelTarget.PoolKey,
		RepoKey:        cancelTarget.RepoKey,
		PRNumber:       cancelTarget.PRNumber,
		HeadSHA:        cancelTarget.HeadSHA,
		Kind:           cancelTarget.Kind,
		PriorityTier:   cancelTarget.PriorityTier,
		WorkflowID:     cancelTarget.WorkflowID,
		MaxConcurrency: maxConcurrency,
		LeaseSeconds:   300,
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("re-acquire cancelled slot: err=%v, want ErrConflict", err)
	}
}

func TestReviewAdmissionStarvationPreemption(t *testing.T) {
	ctx := context.Background()
	ownerDB := openTestDB(t)
	artifactsDB := pgtest.OpenAsRole(t, ownerDB, "factory_v2_artifacts")
	st := &Store{DB: artifactsDB}

	const pool = "homelab"

	// Occupy the single slot first.
	_, ok, err := st.AcquireReviewSlot(ctx, AcquireReviewSlotParams{
		AdmissionID:    "adm-holder",
		PoolKey:        pool,
		RepoKey:        "jomcgi-org/homelab",
		PRNumber:       1,
		HeadSHA:        "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Kind:           ReviewKindPostPush,
		PriorityTier:   0,
		WorkflowID:     "pr-review/jomcgi-org/homelab/1",
		MaxConcurrency: 1,
		LeaseSeconds:   600,
	})
	if err != nil || !ok {
		t.Fatalf("holder acquire: ok=%v err=%v", ok, err)
	}

	// Enqueue a higher-priority pre-push (tier 0) and a lower-priority post-push (tier 2).
	prePush := AcquireReviewSlotParams{
		AdmissionID:        "adm-pre-push-high",
		PoolKey:            pool,
		RepoKey:            "jomcgi-org/homelab",
		PRNumber:           0,
		HeadSHA:            "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		Kind:               ReviewKindPrePush,
		PriorityTier:       0,
		StarveAfterSeconds: 900,
		WorkflowID:         "wi/homelab/HOME/10",
		MaxConcurrency:     1,
		LeaseSeconds:       600,
	}
	postPush := AcquireReviewSlotParams{
		AdmissionID:        "adm-post-push-low",
		PoolKey:            pool,
		RepoKey:            "jomcgi-org/homelab",
		PRNumber:           42,
		HeadSHA:            "cccccccccccccccccccccccccccccccccccccccc",
		Kind:               ReviewKindPostPush,
		PriorityTier:       2,
		StarveAfterSeconds: 900,
		WorkflowID:         "pr-review/jomcgi-org/homelab/42",
		MaxConcurrency:     1,
		LeaseSeconds:       600,
	}

	admPre, ok, err := st.AcquireReviewSlot(ctx, prePush)
	if err != nil || ok || admPre.QueuePosition != 1 {
		t.Fatalf("enqueue pre-push: ok=%v pos=%d err=%v, want false/1", ok, admPre.QueuePosition, err)
	}
	admPost, ok, err := st.AcquireReviewSlot(ctx, postPush)
	if err != nil || ok || admPost.QueuePosition != 2 {
		t.Fatalf("enqueue post-push: ok=%v pos=%d err=%v, want false/2", ok, admPost.QueuePosition, err)
	}

	// Age both entries past 900s: ONLY post_push gets HOME-1728-1 starvation preemption!
	if _, err := artifactsDB.ExecContext(ctx, `
		UPDATE factory_v2.review_admission
		SET enqueued_at = now() - interval '20 minutes'
		WHERE admission_id IN ('adm-pre-push-high', 'adm-post-push-low')
	`); err != nil {
		t.Fatalf("backdate enqueued_at: %v", err)
	}

	// Release holder so 1 slot is free.
	if err := st.ReleaseReviewSlot(ctx, "adm-holder"); err != nil {
		t.Fatalf("release holder: %v", err)
	}

	// Even when the higher-priority pre-push polls first, the starving post_push
	// PR MUST preempt it (pre-push gets pos 2, not admitted).
	admPre, ok, err = st.AcquireReviewSlot(ctx, prePush)
	if err != nil {
		t.Fatalf("poll pre-push after starvation: %v", err)
	}
	if ok || admPre.QueuePosition != 2 {
		t.Fatalf("starved post_push failed to preempt pre_push: pre_push admitted=%v pos=%d, want false/2", ok, admPre.QueuePosition)
	}

	// Now the starving post_push PR acquires the slot immediately.
	admPost, ok, err = st.AcquireReviewSlot(ctx, postPush)
	if err != nil || !ok || admPost.State != ReviewStateAdmitted {
		t.Fatalf("starved post_push acquire: ok=%v state=%s err=%v, want true/admitted", ok, admPost.State, err)
	}

	// Also prove oldest starved post_push wins regardless of priority_tier (HOME-1728-1).
	starvedOlder := AcquireReviewSlotParams{
		AdmissionID:        "adm-starved-older-low",
		PoolKey:            pool,
		RepoKey:            "jomcgi-org/homelab",
		PRNumber:           51,
		HeadSHA:            "dddddddddddddddddddddddddddddddddddddddd",
		Kind:               ReviewKindPostPush,
		PriorityTier:       3,
		StarveAfterSeconds: 900,
		WorkflowID:         "pr-review/jomcgi-org/homelab/51",
		MaxConcurrency:     1,
		LeaseSeconds:       600,
	}
	starvedNewer := AcquireReviewSlotParams{
		AdmissionID:        "adm-starved-newer-urgent",
		PoolKey:            pool,
		RepoKey:            "jomcgi-org/homelab",
		PRNumber:           52,
		HeadSHA:            "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
		Kind:               ReviewKindPostPush,
		PriorityTier:       0,
		StarveAfterSeconds: 900,
		WorkflowID:         "pr-review/jomcgi-org/homelab/52",
		MaxConcurrency:     1,
		LeaseSeconds:       600,
	}
	if _, ok, err := st.AcquireReviewSlot(ctx, starvedNewer); err != nil || ok {
		t.Fatalf("enqueue starvedNewer: ok=%v err=%v", ok, err)
	}
	if _, ok, err := st.AcquireReviewSlot(ctx, starvedOlder); err != nil || ok {
		t.Fatalf("enqueue starvedOlder: ok=%v err=%v", ok, err)
	}
	if _, err := artifactsDB.ExecContext(ctx, `
		UPDATE factory_v2.review_admission SET enqueued_at = now() - interval '45 minutes' WHERE admission_id = 'adm-starved-older-low';
		UPDATE factory_v2.review_admission SET enqueued_at = now() - interval '25 minutes' WHERE admission_id = 'adm-starved-newer-urgent';
	`); err != nil {
		t.Fatal(err)
	}
	if err := st.ReleaseReviewSlot(ctx, postPush.AdmissionID); err != nil {
		t.Fatal(err)
	}
	newerPoll, ok, err := st.AcquireReviewSlot(ctx, starvedNewer)
	if err != nil || ok || newerPoll.QueuePosition != 2 {
		t.Fatalf("newer urgent starved PR jumped older low starved PR: ok=%v pos=%d err=%v, want false/2", ok, newerPoll.QueuePosition, err)
	}
	olderPoll, ok, err := st.AcquireReviewSlot(ctx, starvedOlder)
	if err != nil || !ok || olderPoll.State != ReviewStateAdmitted {
		t.Fatalf("older starved PR failed to win: ok=%v state=%s err=%v", ok, olderPoll.State, err)
	}
}

func TestReviewAdmissionLeaseExpiryReapsStuckSlot(t *testing.T) {
	ctx := context.Background()
	ownerDB := openTestDB(t)
	artifactsDB := pgtest.OpenAsRole(t, ownerDB, "factory_v2_artifacts")
	st := &Store{DB: artifactsDB}

	stuck := AcquireReviewSlotParams{
		AdmissionID:    "adm-stuck-1",
		PoolKey:        "homelab",
		RepoKey:        "jomcgi-org/homelab",
		PRNumber:       10,
		HeadSHA:        "1111111111111111111111111111111111111111",
		Kind:           ReviewKindPostPush,
		PriorityTier:   0,
		WorkflowID:     "pr-review/jomcgi-org/homelab/10",
		MaxConcurrency: 1,
		LeaseSeconds:   60,
	}
	waiting := AcquireReviewSlotParams{
		AdmissionID:    "adm-next-2",
		PoolKey:        "homelab",
		RepoKey:        "jomcgi-org/homelab",
		PRNumber:       11,
		HeadSHA:        "2222222222222222222222222222222222222222",
		Kind:           ReviewKindPostPush,
		PriorityTier:   0,
		WorkflowID:     "pr-review/jomcgi-org/homelab/11",
		MaxConcurrency: 1,
		LeaseSeconds:   60,
	}

	if _, ok, err := st.AcquireReviewSlot(ctx, stuck); err != nil || !ok {
		t.Fatalf("acquire stuck: ok=%v err=%v", ok, err)
	}
	if adm, ok, err := st.AcquireReviewSlot(ctx, waiting); err != nil || ok || adm.QueuePosition != 1 {
		t.Fatalf("enqueue waiting: ok=%v pos=%d err=%v", ok, adm.QueuePosition, err)
	}

	// Expire the stuck lease in Postgres.
	if _, err := artifactsDB.ExecContext(ctx, `
		UPDATE factory_v2.review_admission
		SET lease_expires_at = now() - interval '1 second'
		WHERE admission_id = 'adm-stuck-1'
	`); err != nil {
		t.Fatal(err)
	}

	// Next AcquireReviewSlot automatically reaps adm-stuck-1 and admits adm-next-2.
	admitted, ok, err := st.AcquireReviewSlot(ctx, waiting)
	if err != nil || !ok || admitted.State != ReviewStateAdmitted {
		t.Fatalf("waiting acquire after expiry: ok=%v state=%s err=%v", ok, admitted.State, err)
	}
	reaped, err := st.GetReviewAdmission(ctx, "adm-stuck-1")
	if err != nil || reaped.State != ReviewStateReleased || reaped.ReleasedAt == nil {
		t.Fatalf("stuck slot after reap = %+v err=%v, want released with released_at", reaped, err)
	}
}

func TestReviewAdmissionPassesADeadReview(t *testing.T) {
	for name, set := range map[string]string{
		"its time to ask again ended":         "lease_expires_at = now() - interval '1 second'",
		"an older version queued it":          "lease_expires_at = NULL",
		"it waited past its starvation limit": "lease_expires_at = now() - interval '1 second', enqueued_at = now() - interval '1 day'",
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			artifactsDB := pgtest.OpenAsRole(t, openTestDB(t), "factory_v2_artifacts")
			st := &Store{DB: artifactsDB}
			ask := func(id string, wantAdmitted bool, wantPosition int) {
				t.Helper()
				adm, ok, err := st.AcquireReviewSlot(ctx, AcquireReviewSlotParams{
					AdmissionID:    id,
					PoolKey:        "homelab",
					RepoKey:        "jomcgi-org/homelab",
					HeadSHA:        "1111111111111111111111111111111111111111",
					Kind:           ReviewKindPostPush,
					WorkflowID:     "pr-review/" + id,
					MaxConcurrency: 1,
				})
				if err != nil || ok != wantAdmitted || adm.QueuePosition != wantPosition {
					t.Fatalf("%s: admitted %v at %d, %v; want %v at %d", id, ok, adm.QueuePosition, err, wantAdmitted, wantPosition)
				}
			}
			ask("holder", true, 0)
			ask("dead", false, 1)
			ask("live", false, 2)
			if _, err := artifactsDB.ExecContext(ctx,
				`UPDATE factory_v2.review_admission SET `+set+` WHERE admission_id = 'dead'`,
			); err != nil {
				t.Fatal(err)
			}
			if err := st.ReleaseReviewSlot(ctx, "holder"); err != nil {
				t.Fatal(err)
			}
			ask("live", true, 0)
			ask("last", false, 1)
			// A review that was only away gets its old place back.
			ask("dead", false, 1)
			ask("last", false, 2)
		})
	}
}

func TestReviewCandidateAndShadowDiffPersistence(t *testing.T) {
	ctx := context.Background()
	ownerDB := openTestDB(t)
	artifactsDB := pgtest.OpenAsRole(t, ownerDB, "factory_v2_artifacts")
	st := &Store{DB: artifactsDB}

	// 1. candidate_review_v1 upsert, read, update, and expiry.
	cand := ReviewCandidate{
		BasisHash:        "basis-sha256-0001",
		RepoKey:          "jomcgi-org/homelab",
		AuthorApp:        "jomcgi-factory[bot]",
		Branch:           "feat/example",
		CommitSHA:        "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		TreeSHA:          "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		MergeBase:        "cccccccccccccccccccccccccccccccccccccccc",
		RulesDigest:      "rules-digest-v1",
		TurnID:           "turn-review-1",
		FindingsBlobKey:  "turns/turn-review-1/findings.json",
		FindingsSHA256:   "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		CoverageComplete: true,
		UnresolvedHold:   false,
		ExpiresAt:        time.Now().UTC().Add(time.Hour),
	}
	saved, err := st.PutReviewCandidate(ctx, cand)
	if err != nil {
		t.Fatalf("PutReviewCandidate: %v", err)
	}
	if saved.BasisHash != cand.BasisHash || !saved.CoverageComplete || saved.UnresolvedHold {
		t.Fatalf("unexpected saved candidate: %+v", saved)
	}

	// Idempotent upsert updates fields cleanly.
	cand.UnresolvedHold = true
	updated, err := st.PutReviewCandidate(ctx, cand)
	if err != nil || !updated.UnresolvedHold {
		t.Fatalf("upsert PutReviewCandidate: updated=%+v err=%v", updated, err)
	}

	got, err := st.GetReviewCandidate(ctx, cand.BasisHash)
	if err != nil || got.FindingsBlobKey != cand.FindingsBlobKey || !got.UnresolvedHold {
		t.Fatalf("GetReviewCandidate: got=%+v err=%v", got, err)
	}

	// Expired candidate returns ErrNotFound.
	expiredCand := cand
	expiredCand.BasisHash = "basis-sha256-expired"
	expiredCand.ExpiresAt = time.Now().UTC().Add(-time.Minute)
	if _, err := st.PutReviewCandidate(ctx, expiredCand); err != nil {
		t.Fatalf("PutReviewCandidate(expired): %v", err)
	}
	if _, err := st.GetReviewCandidate(ctx, expiredCand.BasisHash); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetReviewCandidate(expired) err=%v, want ErrNotFound", err)
	}

	// 2. shadow-diff record and list (filtered and newest-first).
	d1, err := st.RecordReviewShadowDiff(ctx, ReviewShadowDiff{
		RepoKey:         "jomcgi-org/homelab",
		PRNumber:        101,
		HeadSHA:         "1111111111111111111111111111111111111111",
		V2Verdict:       "pass",
		V2RoundClass:    "initial",
		V2FindingsCount: 0,
		V2BlockingCount: 0,
		V2GatesJSON:     json.RawMessage(`["ci","review"]`),
		V2MergeGroup:    false,
		V1Verdict:       "pass",
		V1FindingsCount: 0,
		V1GatesJSON:     json.RawMessage(`["ci","review"]`),
		ParityOK:        true,
		DiffSummary:     "exact match",
	})
	if err != nil || d1.DiffID == 0 {
		t.Fatalf("RecordReviewShadowDiff d1: %+v err=%v", d1, err)
	}
	d2, err := st.RecordReviewShadowDiff(ctx, ReviewShadowDiff{
		RepoKey:         "jomcgi-org/homelab",
		PRNumber:        102,
		HeadSHA:         "2222222222222222222222222222222222222222",
		V2Verdict:       "changes_requested",
		V2RoundClass:    "re_review",
		V2FindingsCount: 2,
		V2BlockingCount: 1,
		V2GatesJSON:     json.RawMessage(`["ci"]`),
		V2MergeGroup:    true,
		V1Verdict:       "pass",
		V1FindingsCount: 0,
		V1GatesJSON:     json.RawMessage(`["ci"]`),
		ParityOK:        false,
		DiffSummary:     "v2 blocked on regression",
	})
	if err != nil || d2.DiffID <= d1.DiffID {
		t.Fatalf("RecordReviewShadowDiff d2: %+v err=%v", d2, err)
	}
	if _, err := st.RecordReviewShadowDiff(ctx, ReviewShadowDiff{
		RepoKey:      "jomcgi-org/other",
		PRNumber:     7,
		HeadSHA:      "3333333333333333333333333333333333333333",
		V2Verdict:    "pass",
		V2RoundClass: "initial",
		V1Verdict:    "pass",
		ParityOK:     true,
	}); err != nil {
		t.Fatalf("RecordReviewShadowDiff other: %v", err)
	}

	listed, err := st.ListReviewShadowDiffs(ctx, "jomcgi-org/homelab", 10)
	if err != nil {
		t.Fatalf("ListReviewShadowDiffs: %v", err)
	}
	if len(listed) != 2 || listed[0].DiffID != d2.DiffID || listed[1].DiffID != d1.DiffID {
		t.Fatalf("listed diffs = %+v, want [d2, d1]", listed)
	}
	allListed, err := st.ListReviewShadowDiffs(ctx, "", 10)
	if err != nil || len(allListed) != 3 {
		t.Fatalf("ListReviewShadowDiffs(all) len=%d err=%v, want 3", len(allListed), err)
	}
}

func TestReviewTablesLeastPrivilegeIsolation(t *testing.T) {
	ctx := context.Background()
	ownerDB := openTestDB(t)
	artifactsDB := pgtest.OpenAsRole(t, ownerDB, "factory_v2_artifacts")
	intsecDB := pgtest.OpenAsRole(t, ownerDB, "factory_v2_intsec")
	workerDB := pgtest.OpenAsRole(t, ownerDB, "factory_v2_worker")
	brokerDB := pgtest.OpenAsRole(t, ownerDB, "factory_broker_accounting")

	// Seed one row in each review table as factory_v2_artifacts.
	st := &Store{DB: artifactsDB}
	if _, ok, err := st.AcquireReviewSlot(ctx, AcquireReviewSlotParams{
		AdmissionID:    "adm-priv-1",
		PoolKey:        "homelab",
		RepoKey:        "jomcgi-org/homelab",
		PRNumber:       1,
		HeadSHA:        "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Kind:           ReviewKindPostPush,
		WorkflowID:     "pr-review/jomcgi-org/homelab/1",
		MaxConcurrency: 1,
		LeaseSeconds:   300,
	}); err != nil || !ok {
		t.Fatalf("seed review_admission: ok=%v err=%v", ok, err)
	}
	if _, err := st.PutReviewCandidate(ctx, ReviewCandidate{
		BasisHash:       "basis-priv-1",
		RepoKey:         "jomcgi-org/homelab",
		AuthorApp:       "jomcgi-factory[bot]",
		Branch:          "main",
		CommitSHA:       "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		TreeSHA:         "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		MergeBase:       "cccccccccccccccccccccccccccccccccccccccc",
		RulesDigest:     "rules-1",
		TurnID:          "turn-1",
		FindingsBlobKey: "turns/turn-1/findings.json",
		FindingsSHA256:  "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		ExpiresAt:       time.Now().UTC().Add(time.Hour),
	}); err != nil {
		t.Fatalf("seed review_candidate: %v", err)
	}
	if _, err := st.RecordReviewShadowDiff(ctx, ReviewShadowDiff{
		RepoKey:      "jomcgi-org/homelab",
		PRNumber:     1,
		HeadSHA:      "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		V2Verdict:    "pass",
		V2RoundClass: "initial",
		ParityOK:     true,
	}); err != nil {
		t.Fatalf("seed review_shadow_diff: %v", err)
	}

	// Prove factory_v2_intsec, factory_v2_worker, and factory_broker_accounting
	// have ZERO privileges on all 3 review tables and the shadow-diff sequence.
	restricted := []struct {
		name string
		db   *sql.DB
	}{
		{"factory_v2_intsec", intsecDB},
		{"factory_v2_worker", workerDB},
		{"factory_broker_accounting", brokerDB},
	}
	queries := []string{
		`SELECT admission_id FROM factory_v2.review_admission`,
		`INSERT INTO factory_v2.review_admission (admission_id, pool_key, repo_key, head_sha, kind, state, workflow_id) VALUES ('bad', 'p', 'r', 's', 'post_push', 'queued', 'w')`,
		`SELECT basis_hash FROM factory_v2.review_candidate`,
		`SELECT diff_id FROM factory_v2.review_shadow_diff`,
		`SELECT nextval('factory_v2.review_shadow_diff_diff_id_seq')`,
	}
	for _, role := range restricted {
		for _, q := range queries {
			if _, err := role.db.ExecContext(ctx, q); err == nil {
				t.Fatalf("role %s unexpectedly succeeded on %q; expected permission denied", role.name, q)
			}
		}
	}
}
