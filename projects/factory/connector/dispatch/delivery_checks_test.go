package dispatch

import (
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/buildbuddy"
	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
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

// HOME-1793: the reviewer's own retry hold starts no round and is not a human
// gate, so it never makes a human-gate issue ready for Joe.
func TestReviewRetryHoldIsNotAHumanGate(t *testing.T) {
	p := ReviewPolicy{ReviewerCheck: &Check{Name: "review", AppID: 42}}
	check := func(marker string) []github.CheckRun {
		return []github.CheckRun{{
			ID: 1, Name: "review", AppID: 42, HeadSHA: "abc", Status: "completed", Conclusion: "failure",
			Summary: "Waiting for current issue evidence\n\n" + marker,
		}}
	}
	retry := check(reviewRetryMarker)
	if !reviewerHold(&p, "abc", retry) || reviewerHumanHold(&p, "abc", retry) {
		t.Fatal("a review retry must hold rounds without being a human gate")
	}
	human := check(humanHoldMarker)
	if !reviewerHold(&p, "abc", human) || !reviewerHumanHold(&p, "abc", human) {
		t.Fatal("the human gate must still hold and gate")
	}
	if plain := check(""); reviewerHold(&p, "abc", plain) || reviewerHold(&p, "def", retry) {
		t.Fatal("a plain failure or another head must not hold")
	}

	b := &Binding{Binding: store.Binding{BaseBranch: "main"}, Review: ReviewPolicy{
		ReviewerCheck:  p.ReviewerCheck,
		RequiredChecks: []Check{{Name: "pr-checks", AppID: 7}},
	}}
	d := &github.PullRequestDetail{PullRequest: github.PullRequest{HeadSHA: "abc", BaseRef: "main"}}
	green := github.CheckRun{ID: 2, Name: "pr-checks", AppID: 7, HeadSHA: "abc", Status: "completed", Conclusion: "success"}
	if humanGateReady(b, d, append(retry, green), nil) != nil {
		t.Fatal("a review retry must not open a human gate")
	}
	if humanGateReady(b, d, append(human, green), nil) == nil {
		t.Fatal("the human gate must open on green CI")
	}

	if got := currentReviewWait(&p, d, retry, nil); got != "awaiting_review" {
		t.Fatalf("retry hold wait = %q, want awaiting_review", got)
	}
	p.TrustedReviewers = []string{"jomcgi"}
	d.Reviews = []github.Review{{Author: "jomcgi", State: "CHANGES_REQUESTED", CommitSHA: "abc"}}
	if got := currentReviewWait(&p, d, retry, nil); got != "review_failing" {
		t.Fatalf("retry hold under requested changes wait = %q, want review_failing", got)
	}
}

func TestRoundPromptHeadCI(t *testing.T) {
	p := ReviewPolicy{RequiredChecks: []Check{{Name: "pr-checks", StatusCreator: "ci"}}}
	d := github.PullRequestDetail{PullRequest: github.PullRequest{HeadSHA: "abc"}}
	for _, head := range []string{"abc", "stale", ""} {
		var statuses []github.Status
		if head != "" {
			statuses = []github.Status{{Context: "pr-checks", SHA: head, Creator: "ci", State: "success", URL: "https://ci.example/run/1"}}
		}
		got := roundPrompt(nil, &Binding{Review: p}, &store.WorkItem{}, &store.PullRequest{}, &d, nil, statuses, nil, "Review", 1)
		want := "No recorded CI result for pr-checks on abc"
		if head == "abc" {
			want = "Workflow result on abc: pr-checks success"
		}
		if !strings.Contains(got, want) || strings.Contains(got, "ci.example") || strings.Contains(got, "/commit/abc/checks") != (head == "abc") {
			t.Errorf("observed head %q: %s", head, got)
		}
	}
}

func TestRepairPromptSelectsTrustedCheckRun(t *testing.T) {
	b := Binding{
		Binding: store.Binding{Owner: "example", Repo: "repo"},
		Review:  ReviewPolicy{RequiredChecks: []Check{{Name: "build", AppID: 9}}},
	}
	d := github.PullRequestDetail{PullRequest: github.PullRequest{HeadSHA: "abc"}}
	run := github.CheckRun{ID: 7, Name: "build", AppID: 9, HeadSHA: "abc", Conclusion: "untrusted conclusion", URL: "untrusted URL"}
	stale, foreign, older := run, run, run
	stale.ID, stale.HeadSHA = 10, "old"
	foreign.ID, foreign.AppID = 11, 8
	older.ID, older.Conclusion = 5, "success"
	got := roundPrompt(nil, &b, &store.WorkItem{}, &store.PullRequest{}, &d, []github.CheckRun{run, stale, foreign, older}, nil, nil, "Review", 1)
	if !strings.Contains(got, "build unknown") || !strings.Contains(got, "https://github.com/example/repo/runs/7") || strings.Contains(got, "untrusted") {
		t.Fatal(got)
	}
}

func TestRepairPromptBuildBuddyRunLink(t *testing.T) {
	const prefix = "https://ci.example/invocation/"
	const link = prefix + "0e6dd11c-9ec9-4642-b65c-591c3788d4fc"
	logs := &buildbuddy.Client{InvocationPrefix: prefix}
	check := Check{Name: "pr-checks", StatusCreator: "buildbot"}
	for _, candidate := range []string{link, link + "?untrusted", "https://foreign.example/run"} {
		status := github.Status{Context: check.Name, Creator: check.StatusCreator, SHA: "abc", State: "success", URL: candidate}
		_, got := observedCI(logs, "example/repo", check, "abc", nil, []github.Status{status})
		want := "https://github.com/example/repo/commit/abc/checks"
		if candidate == link {
			want = link
		}
		if got != want {
			t.Errorf("link for %q = %q, want %q", candidate, got, want)
		}
	}
}
