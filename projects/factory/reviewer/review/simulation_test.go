package review

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/reviewer/reviewsim"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// TestConnectorReviewPeer is the reviewer half of TestSeededReviewDelivery.
// Its engine retains check history and sessions across connector polls.
func TestConnectorReviewPeer(t *testing.T) {
	if os.Getenv("CONNECTOR_REVIEW_PEER") == "" {
		t.Skip("started by connector simulation")
	}
	h := newHarness(t)
	h.cfg.Bindings[0].DeferAtReviewCap = true
	e, ctx, _ := h.start()
	input := json.NewDecoder(os.Stdin)
	pipe := os.NewFile(3, "review checks")
	defer pipe.Close()
	output := json.NewEncoder(pipe)
	var lastHead string
	var prior *fakeCheck
	for {
		var poll reviewsim.Poll
		err := input.Decode(&poll)
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if lastHead == "" {
			path := "main.go"
			if poll.Gated {
				path = "REVIEW.md"
			}
			h.gh.addPR(&fakePR{
				Number: 1, Head: poll.Head, Author: factoryAuthor,
				Files: []github.PullRequestFile{{Path: path, Status: "modified", Additions: 1}},
			})
		} else if poll.Head != lastHead {
			h.gh.push(1, poll.Head)
		}
		h.gh.withLock(func() { h.gh.prs[1].Body = poll.Body })
		if poll.Approval != "" {
			h.gh.review(1, "jomcgi", "APPROVED", poll.Approval, "")
		}
		h.gh.setStatus(poll.Head, "pr-checks", "success", ciCreator)
		e.Tick(ctx)
		eventually(t, "reviewer to publish its check", func() bool {
			h.k.finishOpen(kagent.StateCompleted, "Reviewed.\n\n```json\n"+string(poll.Reply)+"\n```")
			c := h.gh.check(poll.Head)
			return c != nil && c.Status == "completed" && testutil.ToFloat64(h.m.InFlight) == 0
		})
		c := h.gh.check(poll.Head)
		st, ok := LoadState(c.Text)
		if !ok {
			t.Fatal("missing reviewer checkpoint")
		}
		// Fault at the fake GitHub write boundary: when the model has
		// actually fixed the carried finding, persist its old failed output.
		if poll.RetainBlocker && prior != nil && c.Conclusion == ConclusionSuccess && len(st.Cleared) > 0 {
			h.gh.withLock(func() {
				for _, stored := range h.gh.checks {
					if stored.ID == c.ID {
						stored.Conclusion, stored.Title, stored.Summary, stored.Text = prior.Conclusion, prior.Title, prior.Summary, prior.Text
					}
				}
			})
			c = h.gh.check(poll.Head)
			st, _ = LoadState(c.Text)
		}
		prior = c
		result := reviewsim.Check{Conclusion: c.Conclusion, Summary: c.Summary, Capped: st.ReviewCap == capApplied}
		for _, f := range st.Blocking {
			result.Blocking = append(result.Blocking, f.ID)
		}
		if err := output.Encode(result); err != nil {
			t.Fatal(err)
		}
		lastHead = poll.Head
	}
}

func TestRegressionComparisonReviewTask(t *testing.T) {
	base := strings.Repeat("a", 40)
	head := strings.Repeat("b", 40)
	in := PromptInput{SHA: head, Regression: "base " + base + " pass, head pass: TestRetry https://github.com/o/r/blob/" + head + "/retry_test.go#L10"}
	task := Prompt(in)
	for _, evidence := range []string{in.Regression, "TestRetry passed on merge base " + base + " and passed on head " + head, "medium only if the PR names that test", "otherwise low"} {
		if !strings.Contains(task, evidence) {
			t.Fatalf("missing regression finding evidence or rule %q", evidence)
		}
	}
}
