package review

import (
	"strings"
	"testing"
)

func TestAuthorApprovedSkipsTheModelReview(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
		change  func(*harness, *fakePR)
		skip    bool
	}{
		{name: "Joe's own PR", enabled: true, skip: true},
		{name: "disabled binding reviews as before"},
		{name: "factory author", enabled: true, change: func(_ *harness, pr *fakePR) { pr.Author = "jomcgi-factory[bot]" }},
		{name: "other pusher", enabled: true, change: func(_ *harness, pr *fakePR) { pr.Activity[0].Actor.Login = "someone" }},
		{name: "fork", enabled: true, change: func(_ *harness, pr *fakePR) { pr.HeadRepo = "jomcgi/fork" }},
		{name: "Renovate branch", enabled: true, change: func(_ *harness, pr *fakePR) { pr.HeadRef = "renovate/dependency" }},
		{name: "activity read error", enabled: true, change: func(h *harness, _ *fakePR) { h.gh.failWith("GET /repos/"+testRepo+"/activity", 502) }},
		{name: "human label", enabled: true, change: func(_ *harness, pr *fakePR) { pr.Labels = []string{"human"} }},
		{name: "needs-human label", enabled: true, change: func(_ *harness, pr *fakePR) { pr.Labels = []string{"needs-human"} }},
		{name: "skip label", enabled: true, change: func(_ *harness, pr *fakePR) { pr.Labels = []string{"no-review"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.Bindings[0].AuthorApproved = tc.enabled
			pr := authoredPR()
			if tc.change != nil {
				tc.change(h, pr)
			}
			h.gh.addPR(pr)
			h.gh.setStatus(shaA, "pr-checks", "success", ciCreator)
			e, ctx, _ := h.start()
			e.Tick(ctx)
			if !tc.skip {
				// A review that is not skipped starts a model task, or none for a skip label.
				if c := h.gh.check(shaA); c != nil && strings.Contains(c.Title, authorApprovedTitle) {
					t.Fatalf("skipped a review that needs one: %+v", c)
				}
				return
			}
			eventually(t, "the author pass", func() bool {
				c := h.gh.check(shaA)
				return c != nil && c.Conclusion == ConclusionSuccess
			})
			c := h.gh.check(shaA)
			if !strings.Contains(c.Summary, authorshipPrefix) {
				t.Fatalf("pass does not name the authorship evidence: %s", c.Summary)
			}
			if got := h.taskOn(7, shaA, 1); got != "" { // no model task
				t.Fatalf("a review task ran for a skipped head: %s", got)
			}
			if len(h.k.sent()) != 0 {
				t.Fatalf("the model received a message for a skipped head: %d", len(h.k.sent()))
			}
		})
	}
}

// The pass must survive later polls on a binding that reads itsaplan issues,
// where reconcileIssues compares the stored evidence digest on every poll.
func TestAuthorApprovedPassSurvivesIssueReconciliation(t *testing.T) {
	h := newHarness(t)
	h.cfg.Bindings[0].AuthorApproved = true
	h.cfg.Bindings[0].ItsaplanProject = "HOME"
	pr := authoredPR()
	h.gh.addPR(pr)
	h.gh.setStatus(shaA, "pr-checks", "success", ciCreator)
	e, ctx, _ := h.start()
	e.Tick(ctx)
	eventually(t, "the author pass", func() bool {
		c := h.gh.check(shaA)
		return c != nil && c.Conclusion == ConclusionSuccess
	})
	// A PR on a human-gate path gets one "cleared by authorship" check from
	// the gate reconciliation; after that the verdict must stay put.
	for range 2 {
		e.Tick(ctx)
	}
	settled := h.gh.check(shaA).ID
	for range 4 {
		e.Tick(ctx)
	}
	c := h.gh.check(shaA)
	if c.Conclusion != ConclusionSuccess || c.ID != settled {
		t.Fatalf("the pass was withdrawn or kept changing: id %d -> %d, %s, %s", settled, c.ID, c.Conclusion, c.Title)
	}
	if got := h.taskOn(7, shaA, 1); got != "" {
		t.Fatalf("a review task ran after the skip: %s", got)
	}
}

func TestAuthorApprovedUngatedPassRechecksActivity(t *testing.T) {
	h := newHarness(t)
	h.cfg.Bindings[0].AuthorApproved = true
	pr := authoredPR()
	pr.Files[0].Path = "docs/example.md"
	h.gh.addPR(pr)
	h.gh.setStatus(shaA, "pr-checks", "success", ciCreator)
	e, ctx, _ := h.start()
	e.Tick(ctx)
	eventually(t, "the author pass", func() bool {
		c := h.gh.check(shaA)
		return c != nil && c.Title == authorApprovedTitle && c.Conclusion == ConclusionSuccess
	})
	h.gh.failWith("GET /repos/"+testRepo+"/activity", 502)
	e.Tick(ctx)
	c := h.gh.check(shaA)
	if c.Conclusion != ConclusionFailure || c.Title != "Waiting for verified authorship" {
		t.Fatalf("unexpected verdict after activity read failed: %s, %s", c.Conclusion, c.Title)
	}
}

func TestPausedAllowsAuthorApprovedAndSkipsModelReview(t *testing.T) {
	h := newHarness(t)
	h.cfg.Paused = true
	h.cfg.Bindings[0].AuthorApproved = true
	own := authoredPR()
	bot := authoredPR()
	bot.Number = 8
	bot.HeadSHA = shaB
	bot.Author = "jomcgi-factory[bot]"
	h.gh.addPR(own)
	h.gh.addPR(bot)
	h.gh.setStatus(shaA, "pr-checks", "success", ciCreator)
	h.gh.setStatus(shaB, "pr-checks", "success", ciCreator)

	e, ctx, _ := h.start()
	e.Tick(ctx)
	eventually(t, "the author pass while paused", func() bool {
		c := h.gh.check(shaA)
		return c != nil && c.Title == authorApprovedTitle && c.Conclusion == ConclusionSuccess
	})
	if c := h.gh.check(shaB); c != nil {
		t.Fatalf("paused reviewer created a check run for a non-author PR: %+v", c)
	}
	if len(h.k.sent()) != 0 {
		t.Fatalf("paused reviewer sent a model message: %d", len(h.k.sent()))
	}
}
