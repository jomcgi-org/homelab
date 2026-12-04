package dispatch

import (
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
)

func TestRequiredCIFailingSameHeadReruns(t *testing.T) {
	policy := ReviewPolicy{RequiredChecks: []Check{{Name: "build", AppID: 42}, {Name: "tests", StatusCreator: "ci"}}}
	failed := github.CheckRun{ID: 1, Name: "build", AppID: 42, HeadSHA: "abc", Status: "completed", Conclusion: "failure"}
	retry := failed
	retry.ID, retry.Conclusion = 2, "success"
	checks := []github.CheckRun{retry, failed}
	status := github.Status{Context: "tests", Creator: "ci", SHA: "abc", State: "error"}
	if !requiredCIFailing(&policy, "abc", checks, []github.Status{status}) {
		t.Fatal("successful build hid failing tests")
	}
	success := status
	success.State = "success"
	statuses := []github.Status{success, status}
	if !requiredCIFailing(&policy, "abc", []github.CheckRun{failed}, statuses) {
		t.Fatal("successful tests hid failing build")
	}
	if requiredCIFailing(&policy, "abc", checks, statuses) {
		t.Fatal("successful retries retained old failures")
	}
}

func TestCurrentReviewWaitSameHead(t *testing.T) {
	p := ReviewPolicy{ReviewerCheck: &Check{Name: "review", AppID: 42}, TrustedReviewers: []string{"reader"}}
	d := github.PullRequestDetail{PullRequest: github.PullRequest{HeadSHA: "abc"}}
	failed := github.CheckRun{ID: 1, Name: "review", AppID: 42, HeadSHA: "abc", Status: "completed", Conclusion: "timed_out"}
	retry := failed
	retry.ID, retry.Status, retry.Conclusion = 2, "in_progress", ""
	checks := []github.CheckRun{failed, retry}
	if got := currentReviewWait(&p, &d, checks, nil); got != "awaiting_review" {
		t.Fatalf("rerun after timeout: %q", got)
	}
	checks[1].Status, checks[1].Conclusion = "completed", "success"
	rv := github.Review{Author: "reader", CommitSHA: "abc", State: "CHANGES_REQUESTED"}
	d.Reviews = append(d.Reviews, rv)
	if got := currentReviewWait(&p, &d, checks, nil); got != "review_failing" {
		t.Fatalf("outstanding change request: %q", got)
	}
	rv.State = "APPROVED"
	d.Reviews = append(d.Reviews, rv)
	if got := currentReviewWait(&p, &d, checks, nil); got != "" {
		t.Fatalf("superseded change request: %q", got)
	}
}

func TestCurrentReviewWaitStatusCreator(t *testing.T) {
	policy := ReviewPolicy{ReviewerCheck: &Check{Name: "review", StatusCreator: "reviewer"}}
	detail := github.PullRequestDetail{PullRequest: github.PullRequest{HeadSHA: "abc"}}
	for state, want := range map[string]string{"success": "", "failure": "review_failing", "error": "review_failing", "pending": "awaiting_review"} {
		statuses := []github.Status{
			{Context: "review", SHA: "abc", Creator: "other", State: "failure"},
			{Context: "review", SHA: "old", Creator: "reviewer", State: "failure"},
			{Context: "ci", SHA: "abc", Creator: "reviewer", State: "failure"},
			{Context: "review", SHA: "abc", Creator: "Reviewer", State: state},
			{Context: "review", SHA: "abc", Creator: "reviewer", State: "success"},
		}
		if got := currentReviewWait(&policy, &detail, nil, statuses); got != want {
			t.Errorf("%s: got %q, want %q", state, got, want)
		}
	}
}
