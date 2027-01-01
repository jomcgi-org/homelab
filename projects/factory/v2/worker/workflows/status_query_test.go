package workflows_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

// statusAt reads a status of the run after a time.
func statusAt[T any](t *testing.T, env *testsuite.TestWorkflowEnvironment, after time.Duration, query string, check func(T)) {
	t.Helper()
	env.RegisterDelayedCallback(func() {
		var out T
		value, err := env.QueryWorkflow(query)
		if err == nil {
			err = value.Get(&out)
		}
		if err != nil {
			t.Errorf("%s after %v: %v", query, after, err)
			return
		}
		check(out)
	}, after)
}

// An idle review and one that cannot end a round are both open runs.
func TestReviewStatus(t *testing.T) {
	for name, outage := range map[string]bool{"idle": false, "an outage": true} {
		t.Run(name, func(t *testing.T) {
			env, _, acts := newGuardedPRReviewEnv(t)
			env.OnActivity(acts.PrepareReview, mock.Anything, mock.Anything).Return(
				func(context.Context, review.PrepareReviewInput) (review.PrepareReviewResult, error) {
					if outage {
						return review.PrepareReviewResult{}, errors.New("HTTP 502")
					}
					return review.PrepareReviewResult{Action: review.ActionAuthorApproved, HeadSHA: "head", AuthorApproved: true}, nil
				})
			env.OnActivity(acts.VerifyAndPublishReview, mock.Anything, mock.Anything).Return(
				review.VerifyAndPublishResult{HeadSHA: "head", Verdict: review.VerdictWaitingHumanGate}, nil).Maybe()
			start, asked := env.Now(), false
			statusAt(t, env, 30*time.Minute, workflows.QueryReviewStatus, func(s workflows.PRReviewStatus) {
				asked = true
				// The tries again belong to the first round.
				late := s.WorkingSince.IsZero() || s.WorkingSince.Sub(start) > time.Minute
				if s.PRNumber != 7 || outage && late || !outage && (!s.WorkingSince.IsZero() || s.LastVerdict != review.VerdictWaitingHumanGate) {
					t.Errorf("got %+v, and the run began at %v", s, start)
				}
			})
			env.RegisterDelayedCallback(env.CancelWorkflow, 40*time.Minute)
			env.ExecuteWorkflow(workflows.PRReviewWorkflow, workflows.PRReviewInput{Owner: "o", Repo: "r", PRNumber: 7, HeadSHA: "head"})
			if !asked {
				t.Error("the run ended before the query")
			}
		})
	}
}

// The wait for the merge queue begins again with each change of the PR.
func TestWorkItemStatusInDelivery(t *testing.T) {
	env, _, acts := newGuardedWorkItemEnv(t)
	start := env.Now()
	since := func() time.Duration { return env.Now().Sub(start) }
	env.OnActivity(acts.CheckDeliveryStatus, mock.Anything, mock.Anything).Return(
		func(context.Context, author.CheckDeliveryStatusInput) (author.CheckDeliveryStatusResult, error) {
			switch at := since(); {
			case at > 2*time.Hour:
				return author.CheckDeliveryStatusResult{State: "merged", Merged: true, HeadSHA: "head"}, nil
			case at > time.Hour:
				return author.CheckDeliveryStatusResult{State: "merging", HeadSHA: "head"}, nil
			}
			return author.CheckDeliveryStatusResult{State: "waiting", HeadSHA: "head"}, nil
		})
	for after, want := range map[time.Duration]time.Duration{50 * time.Minute: 0, 110 * time.Minute: time.Hour} {
		statusAt(t, env, after, workflows.QueryWorkItemStatus, func(s workflows.WorkItemStatus) {
			if got := s.OutsideSince.Sub(start); !s.AwaitingDelivery || s.PRNumber != 7 || s.Repository != "jomcgi-org/homelab" || got < want || got > want+5*time.Minute {
				t.Errorf("after %v: got %+v, which waits since %v", after, s, got)
			}
		})
	}
	env.ExecuteWorkflow(workflows.WorkItemWorkflow, workflows.WorkItemInput{
		Binding: "homelab", Project: "HOME", IssueKey: "HOME-1", BaseSHA: "base", AwaitingDelivery: true, PRNumber: 7, PRHeadSHA: "head", DeliveryPollSeconds: 60,
	})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
}

func TestWorkItemStatusDuringCI(t *testing.T) {
	r := newPrePushCIRun(t, ciActivity(func(context.Context, author.RunCandidateCIInput) (author.RunCandidateCIResult, error) {
		return author.RunCandidateCIResult{}, temporal.NewApplicationErrorWithOptions("busy", "AttesterBusy", temporal.ApplicationErrorOptions{NextRetryDelay: time.Minute})
	}))
	asked := false
	// The test environment ends an activity after ten attempts.
	statusAt(t, r.env, 5*time.Minute, workflows.QueryWorkItemStatus, func(s workflows.WorkItemStatus) {
		asked = true
		if s.AwaitingDelivery || s.OutsideSince.IsZero() {
			t.Errorf("got %+v", s)
		}
	})
	if r.execute(t); !asked {
		t.Error("the run ended before the query")
	}
}

// An item that waits for its blocker is open work of the factory.
func TestWorkItemStatusBeforeAdmission(t *testing.T) {
	env, _, acts := newGuardedWorkItemEnv(t)
	env.OnActivity(acts.CheckBlockerAdmission, mock.Anything, mock.Anything).Return(author.BlockerAdmissionDecision{}, nil)
	asked := false
	statusAt(t, env, 20*time.Minute, workflows.QueryWorkItemStatus, func(s workflows.WorkItemStatus) {
		asked = true
		if s.AwaitingDelivery || !s.OutsideSince.IsZero() {
			t.Errorf("got %+v", s)
		}
	})
	env.RegisterDelayedCallback(env.CancelWorkflow, 30*time.Minute)
	env.ExecuteWorkflow(workflows.WorkItemWorkflow, workflows.WorkItemInput{Binding: "homelab", Project: "HOME", IssueKey: "HOME-1", BaseSHA: "base"})
	if !asked {
		t.Error("the run ended before the query")
	}
}
