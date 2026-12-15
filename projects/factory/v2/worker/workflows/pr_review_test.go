package workflows_test

import (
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
