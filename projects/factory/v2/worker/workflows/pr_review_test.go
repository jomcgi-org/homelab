package workflows_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

func TestPRReviewWorkflowMergeGroupChecksRequestedAndDestroyed(t *testing.T) {
	const (
		prHeadSHA = "1111111111112222222222223333333333334444"
		mgHeadSHA = "a766689e00001111222233334444555566667777"
	)

	env, _, reviewActs := newGuardedPRReviewEnv(t)

	// Round 1: initial review of PR head before entering the merge queue.
	env.OnActivity(reviewActs.PrepareReview, mock.Anything, mock.MatchedBy(func(in review.PrepareReviewInput) bool {
		return in.ReviewRound == 1 && in.ExpectedHeadSHA == prHeadSHA && in.MergeGroupHead == ""
	})).Return(
		review.PrepareReviewResult{
			Action:               review.ActionAuthorApproved,
			Owner:                "jomcgi-org",
			Repo:                 "homelab",
			PRNumber:             10293,
			HeadSHA:              prHeadSHA,
			AuthorApproved:       true,
			AuthorApprovedReason: "author approved",
		}, nil,
	).Once()
	env.OnActivity(reviewActs.VerifyAndPublishReview, mock.Anything, mock.MatchedBy(func(in review.VerifyAndPublishInput) bool {
		return in.ReviewRound == 1 && in.ExpectedHeadSHA == prHeadSHA && in.MergeGroupHead == ""
	})).Return(
		review.VerifyAndPublishResult{
			HeadSHA:             prHeadSHA,
			Verdict:             review.VerdictAuthorApproved,
			Conclusion:          review.ConclusionSuccess,
			PublishedCheckRunID: 7001,
		}, nil,
	).Once()

	// Signal 1: merge_group checks_requested arrives while workflow is idle (same PR head!).
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(workflows.SignalPRHeadUpdated, workflows.PRHeadSignal{
			HeadSHA:        "",
			DeliveryID:     "del-mg-requested",
			EventKind:      "merge_group",
			Action:         "checks_requested",
			MergeGroupHead: mgHeadSHA,
		})
	}, time.Second)

	// Round 2: wakes up and runs PrepareReview -> VerifyAndPublishReview with MergeGroupHead set
	// and ExpectedHeadSHA preserved as the PR's true head SHA.
	env.OnActivity(reviewActs.PrepareReview, mock.Anything, mock.MatchedBy(func(in review.PrepareReviewInput) bool {
		return in.ReviewRound == 2 && in.ExpectedHeadSHA == prHeadSHA && in.MergeGroupHead == mgHeadSHA
	})).Return(
		review.PrepareReviewResult{
			Action:               review.ActionAuthorApproved,
			Owner:                "jomcgi-org",
			Repo:                 "homelab",
			PRNumber:             10293,
			HeadSHA:              prHeadSHA,
			AuthorApproved:       true,
			AuthorApprovedReason: "author approved",
			MergeGroupActive:     true,
			MergeGroupHeadSHA:    mgHeadSHA,
		}, nil,
	).Once()
	env.OnActivity(reviewActs.VerifyAndPublishReview, mock.Anything, mock.MatchedBy(func(in review.VerifyAndPublishInput) bool {
		return in.ReviewRound == 2 && in.ExpectedHeadSHA == prHeadSHA && in.MergeGroupHead == mgHeadSHA
	})).Return(
		review.VerifyAndPublishResult{
			HeadSHA:                       prHeadSHA,
			Verdict:                       review.VerdictAuthorApproved,
			Conclusion:                    review.ConclusionSuccess,
			PublishedCheckRunID:           7001,
			PublishedMergeGroupCheckRunID: 7002,
		}, nil,
	).Once()

	// Signal 2: merge_group destroyed clears mergeGroupHead even if a stale MergeGroupHead is carried.
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(workflows.SignalPRHeadUpdated, workflows.PRHeadSignal{
			HeadSHA:        "",
			DeliveryID:     "del-mg-destroyed",
			EventKind:      "merge_group",
			Action:         "destroyed",
			MergeGroupHead: "",
		})
	}, 2*time.Second)

	// Round 3: PrepareReview and VerifyAndPublishReview receive cleared MergeGroupHead == "".
	env.OnActivity(reviewActs.PrepareReview, mock.Anything, mock.MatchedBy(func(in review.PrepareReviewInput) bool {
		return in.ReviewRound == 3 && in.ExpectedHeadSHA == prHeadSHA && in.MergeGroupHead == ""
	})).Return(
		review.PrepareReviewResult{
			Action:               review.ActionAuthorApproved,
			Owner:                "jomcgi-org",
			Repo:                 "homelab",
			PRNumber:             10293,
			HeadSHA:              prHeadSHA,
			AuthorApproved:       true,
			AuthorApprovedReason: "author approved",
		}, nil,
	).Once()
	env.OnActivity(reviewActs.VerifyAndPublishReview, mock.Anything, mock.MatchedBy(func(in review.VerifyAndPublishInput) bool {
		return in.ReviewRound == 3 && in.ExpectedHeadSHA == prHeadSHA && in.MergeGroupHead == ""
	})).Return(
		review.VerifyAndPublishResult{
			HeadSHA:             prHeadSHA,
			Verdict:             review.VerdictAuthorApproved,
			Conclusion:          review.ConclusionSuccess,
			PublishedCheckRunID: 7001,
		}, nil,
	).Once()

	env.ExecuteWorkflow(workflows.PRReviewWorkflow, workflows.PRReviewInput{
		Owner:              "jomcgi-org",
		Repo:               "homelab",
		PRNumber:           10293,
		HeadSHA:            prHeadSHA,
		IdleTimeoutSeconds: 10,
	})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("PRReviewWorkflow(merge_group): %v", err)
	}
	var out workflows.PRReviewResult
	if err := env.GetWorkflowResult(&out); err != nil {
		t.Fatalf("GetWorkflowResult: %v", err)
	}
	if out.Status != "idle" || out.HeadSHA != prHeadSHA || out.Verdict != review.VerdictAuthorApproved || out.ReviewRounds != 3 {
		t.Fatalf("unexpected PRReviewResult: %+v", out)
	}
	env.AssertExpectations(t)
}

func TestPRReviewTurnIDScopedByRunIDAndReconcileRechecksWaitingCI(t *testing.T) {
	a := workflows.PRReviewTurnID("jomcgi-org", "homelab", 10329, "ef88e2de-0918-4499-8f8d-769d56b35649", 1)
	b := workflows.PRReviewTurnID("jomcgi-org", "homelab", 10329, "44c67cb2-59ff-4ae5-9db2-0fe562b639db", 1)
	if a == b {
		t.Fatalf("expected distinct turn IDs across workflow runs, both were %q", a)
	}
	if a != "pr-review-jomcgi-org-homelab-10329-ef88e2de-r1" || b != "pr-review-jomcgi-org-homelab-10329-44c67cb2-r1" {
		t.Fatalf("unexpected run-scoped turn IDs: a=%q b=%q", a, b)
	}

	const prHeadSHA = "7225180fbf392fee34b2b10daab18dffa4ac8c46"
	env, _, reviewActs := newGuardedPRReviewEnv(t)

	// Round 1: candidate reused, but pr-checks still pending -> VerdictWaitingCI.
	env.OnActivity(reviewActs.PrepareReview, mock.Anything, mock.MatchedBy(func(in review.PrepareReviewInput) bool {
		return in.ReviewRound == 1 && in.TurnID == workflows.PRReviewTurnID("jomcgi-org", "homelab", 10337, "default-test-run-id", 1)
	})).Return(
		review.PrepareReviewResult{
			Action:            review.ActionReuse,
			Owner:             "jomcgi-org",
			Repo:              "homelab",
			PRNumber:          10337,
			HeadSHA:           prHeadSHA,
			CandidateReused:   true,
			ReusedCandidateID: "cand-1",
		}, nil,
	).Once()
	env.OnActivity(reviewActs.VerifyAndPublishReview, mock.Anything, mock.MatchedBy(func(in review.VerifyAndPublishInput) bool {
		return in.ReviewRound == 1
	})).Return(
		review.VerifyAndPublishResult{
			HeadSHA:             prHeadSHA,
			Verdict:             review.VerdictWaitingCI,
			Conclusion:          review.ConclusionFailure,
			PublishedCheckRunID: 8001,
		}, nil,
	).Once()

	// A 10m reconcile signal wakes up a workflow stuck in VerdictWaitingCI.
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(workflows.SignalPRHeadUpdated, workflows.PRHeadSignal{
			HeadSHA:    prHeadSHA,
			DeliveryID: "reconcile-10337",
			EventKind:  "pull_request",
			Action:     "reconcile",
		})
	}, time.Second)

	// Round 2: re-checks GitHub statuses and flips to VerdictApproved.
	env.OnActivity(reviewActs.PrepareReview, mock.Anything, mock.MatchedBy(func(in review.PrepareReviewInput) bool {
		return in.ReviewRound == 2 && in.TurnID == workflows.PRReviewTurnID("jomcgi-org", "homelab", 10337, "default-test-run-id", 2)
	})).Return(
		review.PrepareReviewResult{
			Action:              review.ActionReuse,
			Owner:               "jomcgi-org",
			Repo:                "homelab",
			PRNumber:            10337,
			HeadSHA:             prHeadSHA,
			CandidateReused:     true,
			ReusedCandidateID:   "cand-1",
			RequiredChecksGreen: true,
		}, nil,
	).Once()
	env.OnActivity(reviewActs.VerifyAndPublishReview, mock.Anything, mock.MatchedBy(func(in review.VerifyAndPublishInput) bool {
		return in.ReviewRound == 2
	})).Return(
		review.VerifyAndPublishResult{
			HeadSHA:             prHeadSHA,
			Verdict:             review.VerdictApproved,
			Conclusion:          review.ConclusionSuccess,
			PublishedCheckRunID: 8001,
		}, nil,
	).Once()

	env.ExecuteWorkflow(workflows.PRReviewWorkflow, workflows.PRReviewInput{
		Owner:              "jomcgi-org",
		Repo:               "homelab",
		PRNumber:           10337,
		HeadSHA:            prHeadSHA,
		IdleTimeoutSeconds: 10,
	})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("PRReviewWorkflow(reconcile waiting_ci): %v", err)
	}
	var out workflows.PRReviewResult
	if err := env.GetWorkflowResult(&out); err != nil {
		t.Fatalf("GetWorkflowResult: %v", err)
	}
	if out.Verdict != review.VerdictApproved || out.ReviewRounds != 2 {
		t.Fatalf("expected VerdictApproved after 2 rounds, got %+v", out)
	}
	env.AssertExpectations(t)
}

// The reconcile pass names a merge group whose own webhook got lost.
func TestPRReviewWorkflowTakesAMergeGroupFromTheReconcilePass(t *testing.T) {
	env, _, reviewActs := newGuardedPRReviewEnv(t)
	env.OnActivity(reviewActs.PrepareReview, mock.Anything, mock.Anything).Return(
		review.PrepareReviewResult{Action: review.ActionAuthorApproved, HeadSHA: "head", AuthorApproved: true}, nil)
	var groups []string
	env.OnActivity(reviewActs.VerifyAndPublishReview, mock.Anything, mock.Anything).Return(
		func(_ context.Context, in review.VerifyAndPublishInput) (review.VerifyAndPublishResult, error) {
			groups = append(groups, in.MergeGroupHead)
			return review.VerifyAndPublishResult{HeadSHA: "head", Verdict: review.VerdictAuthorApproved, Conclusion: review.ConclusionSuccess}, nil
		})
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(workflows.SignalPRHeadUpdated, workflows.PRHeadSignal{
			HeadSHA: "head", EventKind: "pull_request", Action: "reconcile", MergeGroupHead: "group",
		})
	}, time.Second)
	env.ExecuteWorkflow(workflows.PRReviewWorkflow, workflows.PRReviewInput{
		Owner: "jomcgi-org", Repo: "homelab", PRNumber: 10293, HeadSHA: "head", IdleTimeoutSeconds: 10,
	})
	if err, want := env.GetWorkflowError(), []string{"", "group"}; err != nil || !slices.Equal(groups, want) {
		t.Errorf("published for the merge groups %q, %v, want %q", groups, err, want)
	}
}
