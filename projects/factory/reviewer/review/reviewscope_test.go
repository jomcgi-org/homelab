package review

import (
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
)

var shaOther = strings.Repeat("e", 40)

// Only the named authors get a review; another author's PR gets no check.
func TestReviewAuthorsLimitsWhoIsReviewed(t *testing.T) {
	h := newHarness(t)
	h.cfg.Bindings[0].ReviewAuthors = []string{"jomcgi", "jomcgi-factory[bot]"}
	h.gh.addPR(&fakePR{Number: 1, Author: "stranger", Head: shaA})
	h.gh.addPR(&fakePR{Number: 2, Author: "JomcGi-Factory[bot]", Head: shaOther})
	h.gh.setStatus(shaA, "pr-checks", "success", ciCreator)
	h.gh.setStatus(shaOther, "pr-checks", "success", ciCreator)
	e, ctx, _ := h.start()
	e.Tick(ctx)
	eventually(t, "the named author's review task", func() bool { return h.taskOn(2, shaOther, 1) != "" })
	if c := h.gh.check(shaA); c != nil {
		t.Fatalf("a PR by an unnamed author got a check: %+v", c)
	}
	if got := h.taskOn(1, shaA, 1); got != "" {
		t.Fatalf("a review ran for an unnamed author: %s", got)
	}
}

// A head that has not passed its required checks starts no model review. It
// starts once they pass, and a head that fails them never does.
func TestReviewAfterChecksHoldsTheReviewUntilCIIsGreen(t *testing.T) {
	h := newHarness(t)
	h.cfg.Bindings[0].ReviewAfterChecks = true
	addPR7(h)
	e, ctx, _ := h.start()
	e.Tick(ctx) // No status yet: CI is pending.
	if c := h.gh.check(shaA); c != nil || h.taskOn(7, shaA, 1) != "" {
		t.Fatalf("review started before CI: check %+v", c)
	}
	h.gh.setStatus(shaA, "pr-checks", "failure", ciCreator)
	e.Tick(ctx)
	if c := h.gh.check(shaA); c != nil || h.taskOn(7, shaA, 1) != "" {
		t.Fatalf("review started on a failed head: check %+v", c)
	}
	h.gh.setStatus(shaA, "pr-checks", "success", ciCreator)
	runReview(t, h, e, ctx, 7, shaA)
}

// HOME-800: review.scope names what the prompt asks the agent to review again.
// Each case that Prompt answers with "review the whole change" is full.
func TestReviewScopeFollowsThePrompt(t *testing.T) {
	ahead := &github.CommitComparison{Status: "ahead"}
	diverged := &github.CommitComparison{Status: "diverged"}
	for _, tc := range []struct {
		name string
		in   PromptInput
		want string
	}{
		{"first review", PromptInput{}, ScopeFull},
		{"earlier head gone", PromptInput{PreviousHead: shaA, Scope: &Scope{}}, ScopeFull},
		{"truncated interdiff", PromptInput{PreviousHead: shaA, Interdiff: ahead}, ScopeFull},
		{"lost history", PromptInput{PreviousHead: shaA, Interdiff: ahead, Scope: &Scope{}, PreviousUnknown: "expired"}, ScopeFull},
		{"rebase with no earlier diff", PromptInput{PreviousHead: shaA, Interdiff: diverged}, ScopeFull},
		{"interdiff", PromptInput{PreviousHead: shaA, Interdiff: ahead, Scope: &Scope{}}, ScopeInterdiff},
		{"rebase", PromptInput{PreviousHead: shaA, Interdiff: diverged, Scope: &Scope{}}, ScopeRebased},
	} {
		if got := tc.in.ReviewScope(); got != tc.want {
			t.Errorf("%s: scope %q, want %q", tc.name, got, tc.want)
		}
		full := strings.Contains(Prompt(tc.in), "review the whole change again") || tc.in.PreviousHead == "" ||
			tc.in.PreviousUnknown != "" || strings.Contains(Prompt(tc.in), "The list is incomplete")
		if full != (tc.want == ScopeFull) {
			t.Errorf("%s: scope %q disagrees with the prompt", tc.name, tc.want)
		}
	}
}
