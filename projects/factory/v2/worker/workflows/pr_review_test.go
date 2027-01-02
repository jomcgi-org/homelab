package workflows_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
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

	// Signal 2: merge_group destroyed names no group, so the run keeps the last one.
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(workflows.SignalPRHeadUpdated, workflows.PRHeadSignal{
			HeadSHA:        "",
			DeliveryID:     "del-mg-destroyed",
			EventKind:      "merge_group",
			Action:         "destroyed",
			MergeGroupHead: "",
		})
	}, 2*time.Second)

	// Round 3: PrepareReview and VerifyAndPublishReview get the same group again.
	env.OnActivity(reviewActs.PrepareReview, mock.Anything, mock.MatchedBy(func(in review.PrepareReviewInput) bool {
		return in.ReviewRound == 3 && in.ExpectedHeadSHA == prHeadSHA && in.MergeGroupHead == mgHeadSHA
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
		return in.ReviewRound == 3 && in.ExpectedHeadSHA == prHeadSHA && in.MergeGroupHead == mgHeadSHA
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

// The request of a merge group can come late, so the last one can be about an
// old group. The run publishes on the last five.
func TestPRReviewPublishesOnTheLastMergeGroups(t *testing.T) {
	env, _, reviewActs := newGuardedPRReviewEnv(t)
	groups := func(last string, earlier []string) string {
		return strings.Join(append([]string{last}, earlier...), " ")
	}
	var read, published []string
	env.OnActivity(reviewActs.PrepareReview, mock.Anything, mock.Anything).Return(
		func(_ context.Context, in review.PrepareReviewInput) (review.PrepareReviewResult, error) {
			read = append(read, groups(in.MergeGroupHead, in.EarlierGroups))
			return review.PrepareReviewResult{Action: review.ActionAuthorApproved, HeadSHA: "head", AuthorApproved: true}, nil
		})
	env.OnActivity(reviewActs.VerifyAndPublishReview, mock.Anything, mock.Anything).Return(
		func(_ context.Context, in review.VerifyAndPublishInput) (review.VerifyAndPublishResult, error) {
			published = append(published, groups(in.MergeGroupHead, in.EarlierGroups))
			return review.VerifyAndPublishResult{HeadSHA: "head", Verdict: review.VerdictAuthorApproved, Conclusion: review.ConclusionSuccess}, nil
		})
	for n, group := range []string{"g1", "g2", "g3", "g2", "g4", "g5", "g6"} {
		env.RegisterDelayedCallback(func() {
			env.SignalWorkflow(workflows.SignalPRHeadUpdated, workflows.PRHeadSignal{EventKind: "merge_group", Action: "checks_requested", MergeGroupHead: group})
		}, time.Duration(n+1)*time.Second)
	}
	env.ExecuteWorkflow(workflows.PRReviewWorkflow, workflows.PRReviewInput{
		Owner: "jomcgi-org", Repo: "homelab", PRNumber: 10293, HeadSHA: "head", IdleTimeoutSeconds: 10,
	})
	want := []string{"", "g1", "g2 g1", "g3 g1 g2", "g2 g1 g3", "g4 g1 g3 g2", "g5 g1 g3 g2 g4", "g6 g3 g2 g4 g5"}
	if err := env.GetWorkflowError(); err != nil || !slices.Equal(read, want) || !slices.Equal(published, want) {
		t.Errorf("read the merge groups %q and published on %q, %v, want %q", read, published, err, want)
	}
}

// At the rollout an older worker can get a quota_retry_at and start a turn. The
// replay of that history must start the turn too.
func TestPRReviewOlderHistoryIgnoresTheQuota(t *testing.T) {
	for version, want := range map[workflow.Version]int{workflow.DefaultVersion: 1, 1: 0} {
		env, runnerActs, reviewActs := newGuardedPRReviewEnv(t)
		env.OnGetVersion("pr-review-quota-wait", workflow.DefaultVersion, workflow.Version(1)).Return(version)
		env.OnActivity(reviewActs.PrepareReview, mock.Anything, mock.Anything).Return(
			func(context.Context, review.PrepareReviewInput) (review.PrepareReviewResult, error) {
				return review.PrepareReviewResult{
					Action: review.ActionReview, HeadSHA: "head", BasisHash: "basis",
					QuotaRetryAt: env.Now().Add(30 * time.Minute),
				}, nil
			})
		slots := 0
		env.OnActivity(runnerActs.AcquireReviewSlot, mock.Anything, mock.Anything).Return(
			func(context.Context, activities.AcquireReviewSlotInput) (activities.AcquireReviewSlotResult, error) {
				slots++
				env.CancelWorkflow()
				return activities.AcquireReviewSlotResult{}, context.Canceled
			})
		env.OnActivity(runnerActs.CancelReviewSlot, mock.Anything, mock.Anything).Return(nil)
		env.RegisterDelayedCallback(env.CancelWorkflow, 20*time.Minute)
		env.ExecuteWorkflow(workflows.PRReviewWorkflow, workflows.PRReviewInput{Owner: "o", Repo: "r", PRNumber: 1, HeadSHA: "head"})
		if slots != want {
			t.Errorf("version %d: the run took %d slots, want %d", version, slots, want)
		}
	}
}

// The verdict wakes the work item that owns the PR, and only that one. The
// result of the signal changes nothing for the review.
func TestPRReviewWakesTheWorkItemOfThePR(t *testing.T) {
	const branch, repo = "factory/home-3100", "jomcgi-org/homelab"
	approved := workflows.WorkItemDeliverySignal{EventKind: "review_verdict", HeadSHA: "head", Summary: review.VerdictAuthorApproved}
	for name, tc := range map[string]struct {
		branch, repo string
		binding      string
		shadow       bool
		version      workflow.Version
		answer       error
		want         string
	}{
		"a branch of the factory":      {branch: branch, repo: repo, version: 1, want: "wi/homelab/HOME/HOME-3100"},
		"another case and binding":     {branch: "Factory/Home-3100", repo: "Jomcgi-org/homelab", binding: "other", version: 1, want: "wi/other/HOME/HOME-3100"},
		"no open run of the item":      {branch: branch, repo: repo, version: 1, answer: errors.New("not found"), want: "wi/homelab/HOME/HOME-3100"},
		"a branch of a session":        {branch: "t3/home-3100", repo: repo, version: 1},
		"a branch with more text":      {branch: branch + "-fix", repo: repo, version: 1},
		"a fork":                       {branch: branch, repo: "person/homelab", version: 1},
		"a shadow review":              {branch: branch, repo: repo, shadow: true, version: 1},
		"a history of an older worker": {branch: branch, repo: repo, version: workflow.DefaultVersion},
	} {
		t.Run(name, func(t *testing.T) {
			env, _, reviewActs := newGuardedPRReviewEnv(t)
			env.OnGetVersion("pr-review-wakes-work-item", workflow.DefaultVersion, workflow.Version(1)).Return(tc.version)
			env.OnActivity(reviewActs.PrepareReview, mock.Anything, mock.Anything).Return(
				review.PrepareReviewResult{Action: review.ActionAuthorApproved, HeadSHA: "head", HeadRef: tc.branch, HeadRepo: tc.repo, AuthorApproved: true}, nil)
			env.OnActivity(reviewActs.VerifyAndPublishReview, mock.Anything, mock.Anything).Return(
				review.VerifyAndPublishResult{HeadSHA: "head", Verdict: review.VerdictAuthorApproved, Conclusion: review.ConclusionSuccess}, nil)
			var got []string
			env.OnSignalExternalWorkflow(mock.Anything, mock.Anything, "", workflows.SignalWorkItemDeliveryEvent, approved).Return(
				func(_, workflowID, _, _ string, _ any) error {
					got = append(got, workflowID)
					return tc.answer
				})
			env.ExecuteWorkflow(workflows.PRReviewWorkflow, workflows.PRReviewInput{
				Owner: "jomcgi-org", Repo: "homelab", PRNumber: 1, HeadSHA: "head", Binding: tc.binding, ShadowMode: tc.shadow, IdleTimeoutSeconds: 10,
			})
			var out workflows.PRReviewResult
			if err := env.GetWorkflowError(); err != nil {
				t.Fatal(err)
			}
			if err := env.GetWorkflowResult(&out); err != nil || out.Verdict != review.VerdictAuthorApproved {
				t.Errorf("the run ended with %+v, %v", out, err)
			}
			if strings.Join(got, " ") != tc.want {
				t.Errorf("the run signals %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPRReviewWorkflowObservesEvaluationIntegrity(t *testing.T) {
	const id = "experiment.yaml:evaluation-integrity:holdout"
	w := newReviewWorld(t)
	w.passesAtOnce()
	w.files = []worldFile{{path: "experiment.yaml", data: []byte("editable_paths: [holdout]")}}
	w.observeLenses = []string{"evaluation-integrity"}
	w.observations = []review.Finding{{ID: id, Path: "experiment.yaml", Severity: review.SeverityHigh, Title: "Holdout is editable"}}
	reviewSteps{}.play(w)
	w.check(t)
	got := w.published
	if got.Verdict != review.VerdictApproved || got.Conclusion != review.ConclusionSuccess || got.BlockingCount != 0 || len(got.BlockingIDs) != 0 || got.ObservedWouldBlockCount != 1 || !slices.Equal(got.ObservedWouldBlockIDs, []string{id}) {
		t.Fatalf("publish receipt: %+v", got)
	}
	if len(w.checks) == 0 || !strings.Contains(w.checks[0].Summary, id) || len(w.comments) == 0 || !strings.Contains(w.comments[0].Body, "**Observe mode (would block):** 1.") {
		t.Fatalf("check or comment missing observation: %+v %+v", w.checks, w.comments)
	}
	for key, raw := range w.blob {
		if strings.HasSuffix(key, "/prompt.md") && strings.Contains(string(raw), "## Evaluation Integrity") {
			return
		}
	}
	t.Fatal("the staged assignment lacks the lens")
}

func TestPRReviewLimitsNeedNoTurn(t *testing.T) {
	// A change to the base or policy can put a stored review over the
	// limit between preparation and publication.
	for _, action := range []string{review.ActionSkipScope, review.ActionSplit, review.ActionReuse} {
		t.Run(action, func(t *testing.T) {
			env, _, apply := newGuardedPRReviewEnv(t)
			env.OnActivity(apply.PrepareReview, mock.Anything, mock.MatchedBy(func(in review.PrepareReviewInput) bool {
				return in.ExpectedHeadSHA == "head"
			})).Return(review.PrepareReviewResult{Action: action, HeadSHA: "head"}, nil).Once()
			if action != review.ActionSkipScope {
				env.OnActivity(apply.VerifyAndPublishReview, mock.Anything, mock.MatchedBy(func(in review.VerifyAndPublishInput) bool {
					return in.ExpectedHeadSHA == "head" && in.Split == (action == review.ActionSplit) &&
						in.CandidateReused == (action == review.ActionReuse) && !in.AuthorApproved
				})).Return(review.VerifyAndPublishResult{
					HeadSHA: "head", Split: true, Verdict: review.VerdictChangesRequested, Conclusion: review.ConclusionFailure,
				}, nil).Once()
			}
			// A refusal leaves the last completed review intact.
			env.RegisterDelayedCallback(func() {
				env.SignalWorkflow(workflows.SignalPRHeadUpdated, workflows.PRHeadSignal{HeadSHA: "next", Action: "synchronize"})
			}, time.Second)
			env.OnActivity(apply.PrepareReview, mock.Anything, mock.MatchedBy(func(in review.PrepareReviewInput) bool {
				return in.ExpectedHeadSHA == "next" && in.LastReviewedHeadSHA == "prior" && in.FirstReviewedHeadSHA == "first"
			})).Return(review.PrepareReviewResult{Action: review.ActionSkipClosed, HeadSHA: "next"}, nil).Once()
			env.ExecuteWorkflow(workflows.PRReviewWorkflow, workflows.PRReviewInput{
				Owner: "o", Repo: "r", PRNumber: 7, HeadSHA: "head", IdleTimeoutSeconds: 5,
				LastReviewedHeadSHA: "prior", FirstReviewedHeadSHA: "first",
			})
			if err := env.GetWorkflowError(); err != nil {
				t.Fatal(err)
			}
			env.AssertActivityNotCalled(t, "AcquireReviewSlot", mock.Anything, mock.Anything)
			if action == review.ActionSkipScope {
				env.AssertActivityNotCalled(t, "VerifyAndPublishReview", mock.Anything, mock.Anything)
			}
			env.AssertExpectations(t)
		})
	}
}
