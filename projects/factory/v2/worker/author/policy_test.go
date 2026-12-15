package author

import (
	"testing"
	"time"
)

func TestEvaluateBlockerAdmissionHOME1741(t *testing.T) {
	t.Run("admitted when all blockers completed or merged awaiting activation", func(t *testing.T) {
		dec := EvaluateBlockerAdmission([]BlockerInfo{
			{ID: 1, Identifier: "HOME-10", StateType: "completed"},
			{
				ID:         2,
				Identifier: "HOME-11",
				StateType:  "started",
				SubIssues: []BlockerSubIssue{
					{
						ID:                       20,
						Identifier:               "HOME-12",
						Title:                    "Activate HOME-11: roll out config",
						StateType:                "unstarted",
						MergedAwaitingActivation: true,
					},
				},
			},
		}, nil)
		if !dec.Admitted || dec.MutatedAnyBlocker {
			t.Fatalf("expected admitted without mutating blockers, got %+v", dec)
		}
		if len(dec.ReleasedBlockers) != 1 || dec.ReleasedBlockers[0].BlockerKey != "HOME-11" || dec.ReleasedBlockers[0].ActivationKey != "HOME-12" {
			t.Fatalf("unexpected released blockers: %+v", dec.ReleasedBlockers)
		}
	})

	t.Run("holds when started blocker has open PR naming it", func(t *testing.T) {
		dec := EvaluateBlockerAdmission([]BlockerInfo{
			{
				ID:         2,
				Identifier: "HOME-11",
				StateType:  "started",
				SubIssues: []BlockerSubIssue{
					{ID: 20, Identifier: "HOME-12", Title: "Activate HOME-11: roll out", StateType: "unstarted", MergedAwaitingActivation: true},
				},
			},
		}, []OpenPullSummary{
			{Number: 55, Title: "feat: follow-up", Body: "Refs HOME-11"},
		})
		if dec.Admitted || len(dec.BlockingKeys) != 1 || dec.BlockingKeys[0] != "HOME-11" {
			t.Fatalf("expected hold when open PR names blocker, got %+v", dec)
		}
	})

	t.Run("holds when blocker has human or needs-human label or is canceled", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			blocker BlockerInfo
		}{
			{
				name: "human label",
				blocker: BlockerInfo{
					ID: 3, Identifier: "HOME-13", StateType: "started", Labels: []string{"human"},
					SubIssues: []BlockerSubIssue{{ID: 30, Identifier: "HOME-30", Title: "Activate HOME-13: x", StateType: "unstarted", MergedAwaitingActivation: true}},
				},
			},
			{
				name: "needs-human label",
				blocker: BlockerInfo{
					ID: 4, Identifier: "HOME-14", StateType: "started", Labels: []string{"needs-human"},
					SubIssues: []BlockerSubIssue{{ID: 40, Identifier: "HOME-40", Title: "Activate HOME-14: x", StateType: "unstarted", MergedAwaitingActivation: true}},
				},
			},
			{
				name:    "canceled blocker",
				blocker: BlockerInfo{ID: 5, Identifier: "HOME-15", StateType: "canceled"},
			},
			{
				name: "unmerged activate follow-up",
				blocker: BlockerInfo{
					ID: 6, Identifier: "HOME-16", StateType: "started",
					SubIssues: []BlockerSubIssue{{ID: 60, Identifier: "HOME-60", Title: "Activate HOME-16: x", StateType: "unstarted", MergedAwaitingActivation: false}},
				},
			},
			{
				name: "extra non-activate open sub-blocker",
				blocker: BlockerInfo{
					ID: 7, Identifier: "HOME-17", StateType: "started",
					SubIssues: []BlockerSubIssue{
						{ID: 70, Identifier: "HOME-70", Title: "Activate HOME-17: x", StateType: "unstarted", MergedAwaitingActivation: true},
						{ID: 71, Identifier: "HOME-71", Title: "Fix migration bug", StateType: "started", MergedAwaitingActivation: false},
					},
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dec := EvaluateBlockerAdmission([]BlockerInfo{tc.blocker}, nil)
				if dec.Admitted {
					t.Fatalf("%s: expected hold, got admitted: %+v", tc.name, dec)
				}
			})
		}
	})
}

func TestEvaluateMergeQueueRemovalHOME1513(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	// Re-queue 1 (requeue_count=0): 5m backoff.
	dec1 := EvaluateMergeQueueRemoval(MergeQueueRemovalInput{
		Reason:              "failed_checks",
		CIFailedInGroup:     false,
		RequiredChecksGreen: true,
		RequeueCount:        0,
		RemovedAt:           now,
		Now:                 now,
		HeadSHA:             "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	})
	if dec1.Class != RemovalClassInfra || dec1.Action != QueueActionRequeue || dec1.WaitBackoff != 5*time.Minute {
		t.Fatalf("requeue 1 = %+v", dec1)
	}

	// Re-queue 2 (requeue_count=1): 10m backoff.
	dec2 := EvaluateMergeQueueRemoval(MergeQueueRemovalInput{
		Reason:              "failed_checks",
		CIFailedInGroup:     false,
		RequiredChecksGreen: true,
		RequeueCount:        1,
		RemovedAt:           now,
		Now:                 now,
		HeadSHA:             "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	})
	if dec2.Action != QueueActionRequeue || dec2.WaitBackoff != 10*time.Minute {
		t.Fatalf("requeue 2 = %+v", dec2)
	}

	// Third infra removal (requeue_count=2 >= MaxMergeQueueRequeues) alerts and never parks silently.
	decCap := EvaluateMergeQueueRemoval(MergeQueueRemovalInput{
		Reason:              "failed_checks",
		CIFailedInGroup:     false,
		RequiredChecksGreen: true,
		RequeueCount:        2,
		HeadSHA:             "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	})
	if decCap.Action != QueueActionAlertCapped || decCap.AlertMessage == "" {
		t.Fatalf("capped removal = %+v", decCap)
	}

	// Stopped delivery never re-queues.
	decStop := EvaluateMergeQueueRemoval(MergeQueueRemovalInput{
		Reason:              "failed_checks",
		RequiredChecksGreen: true,
		RequeueCount:        0,
		Stopped:             true,
	})
	if decStop.Action != QueueActionStopped {
		t.Fatalf("stopped removal = %+v, want stopped", decStop)
	}

	// CI failure schedules review round.
	decCI := EvaluateMergeQueueRemoval(MergeQueueRemovalInput{
		Reason:              "failed_checks",
		CIFailedInGroup:     true,
		RequiredChecksGreen: false,
	})
	if decCI.Class != RemovalClassCI || decCI.Action != QueueActionReviewRound {
		t.Fatalf("ci removal = %+v", decCI)
	}

	// merge_conflict and invalid_merge_commit schedule rebase round.
	for _, reason := range []string{"merge_conflict", "invalid_merge_commit"} {
		dec := EvaluateMergeQueueRemoval(MergeQueueRemovalInput{Reason: reason, BaseBranch: "main"})
		if dec.Action != QueueActionRebaseRound || !dec.NeedsRebase {
			t.Fatalf("%s removal = %+v, want rebase_round", reason, dec)
		}
	}
}

func TestStructuredReviewCapStateReplacesPRBodyMarkers(t *testing.T) {
	capState := ReviewCapState{MaxReviewRounds: 2}
	capState.RecordReviewRound("head-1")
	if capState.CapReached {
		t.Fatal("cap reached too early on round 1")
	}
	if capState.DeferMediumAtCap("head-1", []string{"med-1"}) {
		t.Fatal("should not defer medium before cap reached")
	}
	capState.RecordReviewRound("head-2")
	if !capState.CapReached || capState.CappedHeadSHA != "head-2" {
		t.Fatalf("expected cap reached at head-2, got %+v", capState)
	}
	if !capState.DeferMediumAtCap("head-2", []string{"med-2", "med-1"}) {
		t.Fatal("expected DeferMediumAtCap to succeed at capped head")
	}
	if len(capState.DeferredMediumIDs) != 2 || capState.DeferredMediumIDs[0] != "med-1" {
		t.Fatalf("unexpected deferred medium IDs: %+v", capState.DeferredMediumIDs)
	}
	capState.RecordRecut(42)
	if capState.RecutCount != 1 || capState.CapReached || len(capState.ClosedPRNumbers) != 1 || capState.ClosedPRNumbers[0] != 42 {
		t.Fatalf("unexpected recut state: %+v", capState)
	}
}

func TestValidateOperatorUpdate(t *testing.T) {
	valid := OperatorUpdateValidationInput{
		Operator:         "joe",
		ExpectedHeadSHA:  "abc123",
		CurrentHeadSHA:   "abc123",
		ExpectedRevision: 2,
		CurrentRevision:  2,
		IdempotencyKey:   "op-key-1",
		RequireDecision:  true,
		Decision:         "approve",
	}
	if err := ValidateOperatorUpdate(valid); err != nil {
		t.Fatalf("valid operator update rejected: %v", err)
	}

	// joesessions is also allowed by default.
	js := valid
	js.Operator = "joesessions"
	if err := ValidateOperatorUpdate(js); err != nil {
		t.Fatalf("joesessions update rejected: %v", err)
	}

	// Unauthorized actor rejected.
	unauth := valid
	unauth.Operator = "random-bot"
	if err := ValidateOperatorUpdate(unauth); err == nil {
		t.Fatal("expected unauthorized operator to be rejected")
	}

	// Head SHA mismatch rejected.
	badHead := valid
	badHead.ExpectedHeadSHA = "stale-head"
	if err := ValidateOperatorUpdate(badHead); err == nil {
		t.Fatal("expected head_sha mismatch to be rejected")
	}

	// Revision mismatch rejected.
	badRev := valid
	badRev.ExpectedRevision = 1
	if err := ValidateOperatorUpdate(badRev); err == nil {
		t.Fatal("expected revision mismatch to be rejected")
	}

	// Missing idempotency_key rejected.
	badKey := valid
	badKey.IdempotencyKey = ""
	if err := ValidateOperatorUpdate(badKey); err == nil {
		t.Fatal("expected empty idempotency_key to be rejected")
	}

	// Missing decision when required rejected.
	badDec := valid
	badDec.Decision = ""
	if err := ValidateOperatorUpdate(badDec); err == nil {
		t.Fatal("expected missing decision to be rejected")
	}
}
