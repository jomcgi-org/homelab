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

func TestRegressionComparisonVerdict(t *testing.T) {
	receipt := &regressionReceipt{Base: strings.Repeat("a", 40), Head: strings.Repeat("b", 40), Path: "retry_test.go", Name: "TestRetry", BaseResult: "reported-pass", HeadResult: "reported-pass"}
	report := &Report{Findings: []Finding{{ID: "retry_test.go:regression-proof", Severity: SeverityMedium, Path: receipt.Path, Title: "Regression test checks no behavior"}}}
	assessment := Assess(report, nil)
	receipt.apply(&assessment)
	if len(assessment.Blocking) != 1 || len(assessment.Optional) != 1 || assessment.Optional[0].Severity != SeverityLow {
		t.Fatalf("unexpected assessment: %+v", assessment)
	}
}

func TestPublishedReviewIncludesRegressionComparison(t *testing.T) {
	h := newHarness(t)
	pr := &fakePR{Number: 7, Head: shaA, Files: []github.PullRequestFile{{Path: "retry.ts", Status: "modified", Additions: 1}, {Path: "retry.test.ts", Status: "added", Additions: 1}}}
	h.gh.addPR(pr)
	h.gh.mergeBases = map[string]string{shaA: h.gh.baseHead}
	h.gh.headFiles[shaA+":retry.test.ts"] = "it(\"retries delivery\", () => {});"
	check := Check{Name: regressionCheck, AppID: 123}
	h.cfg.Bindings[0].RegressionAppID = check.AppID
	result := regressionReceipt{Base: h.gh.baseHead, Head: shaA, Path: "retry.test.ts", Line: 1, Name: "retries delivery", BaseResult: "reported-pass", HeadResult: "reported-pass"}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	h.gh.checks = append(h.gh.checks, &fakeCheck{ID: 77, Name: check.Name, SHA: shaA, AppID: check.AppID, Status: "completed", Conclusion: "success", Summary: string(encoded)})
	h.gh.setStatus(shaA, "pr-checks", "success", ciCreator)
	e, ctx, _ := h.start()
	task := runReview(t, h, e, ctx, 7, shaA)
	if prompt := h.k.sent()[0].Parts[0].Text; !strings.Contains(prompt, result.detail()) || !strings.Contains(prompt, "service publishes the comparison note") {
		t.Fatalf("comparison missing from review prompt: %s", prompt)
	}
	h.k.finish(task, kagent.StateCompleted, report(t, map[string]any{"summary": "Reviewed.", "findings": []any{}}))
	eventually(t, "the published comparison finding", func() bool {
		c := h.gh.check(shaA)
		return c != nil && c.Status == "completed" && strings.Contains(c.Summary, "retries delivery") && strings.Contains(c.Summary, result.Base+" reported-pass") && strings.Contains(c.Summary, shaA+" reported-pass")
	})
}

func TestRegressionEvidenceRejectsWrongPublisherRevisionOrTest(t *testing.T) {
	h := newHarness(t)
	binding := &h.cfg.Bindings[0]
	check := Check{Name: regressionCheck, AppID: 123}
	binding.RegressionAppID = check.AppID
	pr := github.PullRequest{BaseSHA: h.gh.baseHead, HeadSHA: shaA}
	h.gh.mergeBases = map[string]string{shaA: h.gh.baseHead}
	files := []github.PullRequestFile{{Path: "retry_test.go", Status: "added"}}
	h.gh.headFiles[shaA+":retry_test.go"] = "func TestRetry(t *testing.T) {}"
	good := regressionReceipt{Base: pr.BaseSHA, Head: shaA, Path: files[0].Path, Name: "TestRetry", Line: 1, BaseResult: "reported-pass", HeadResult: "reported-pass"}
	e, ctx, _ := h.start()
	for _, tc := range []string{"publisher", "merge base", "head", "test", "result"} {
		r := good
		app := check.AppID
		switch tc {
		case "publisher":
			app++
		case "merge base":
			r.Base = "stale"
		case "head":
			r.Head = "previous"
		case "test":
			r.Name = "TestOther"
		case "result":
			r.BaseResult = "other"
		}
		encoded, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		h.gh.withLock(func() {
			h.gh.ignoreAppFilter = true
			h.gh.checks = []*fakeCheck{{ID: 77, Name: check.Name, SHA: shaA, AppID: app, Status: "completed", Conclusion: "success", Summary: string(encoded)}}
		})
		if _, err := e.regressionEvidence(ctx, binding, pr, files); err == nil {
			t.Errorf("accepted incorrect %s", tc)
		}
		if tc != "publisher" && good.revision("agent") == r.revision("agent") {
			t.Errorf("reuse basis ignored changed %s", tc)
		}
	}
}

func TestReviewStartsWithoutComparison(t *testing.T) {
	h := newHarness(t)
	h.cfg.Bindings[0].RegressionAppID = 123
	h.cfg.Bindings[0].ReviewAfterChecks = true
	addPR7(h)
	h.gh.setStatus(shaA, "pr-checks", "success", ciCreator)
	e, ctx, _ := h.start()
	task := runReview(t, h, e, ctx, 7, shaA)
	h.k.finish(task, kagent.StateCompleted, report(t, passing))
	eventually(t, "enqueue without a comparison", func() bool { e.Tick(ctx); return len(h.gh.enqueues()) == 1 })
}

func TestLateComparisonAnnotatesCompletedCheckOnce(t *testing.T) {
	h := newHarness(t)
	b := &h.cfg.Bindings[0]
	b.RegressionAppID = 123
	h.gh.addPR(&fakePR{Number: 7, Head: shaA, Files: []github.PullRequestFile{{Path: "retry_test.go", Status: "added", Additions: 1}}})
	h.gh.mergeBases = map[string]string{shaA: h.gh.baseHead}
	h.gh.headFiles[shaA+":retry_test.go"] = "func TestRetry(t *testing.T) {}"
	h.gh.setStatus(shaA, "pr-checks", "success", ciCreator)
	e, ctx, _ := h.start()
	task := runReview(t, h, e, ctx, 7, shaA)
	h.k.finish(task, kagent.StateCompleted, report(t, map[string]any{"summary": "Reviewed.", "findings": []any{}}))
	eventually(t, "completed review", func() bool {
		c := h.gh.check(shaA)
		return c != nil && c.Conclusion == ConclusionSuccess && testutil.ToFloat64(h.m.InFlight) == 0
	})
	before := h.gh.check(shaA)
	receipt := regressionReceipt{Base: h.gh.baseHead, Head: shaA, Path: "retry_test.go", Line: 1, Name: "TestRetry", BaseResult: "reported-pass", HeadResult: "reported-pass"}
	data, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	h.gh.withLock(func() {
		h.gh.checks = append(h.gh.checks, &fakeCheck{ID: 777, Name: regressionCheck, SHA: shaA, AppID: b.RegressionAppID, Status: "completed", Conclusion: "success", Summary: string(data)})
	})
	e.Tick(ctx)
	e.Tick(ctx)
	after := h.gh.check(shaA)
	if after.ID != before.ID || after.Conclusion != before.Conclusion || len(after.Annotations) != 1 || after.Annotations[0].Message != receipt.detail() || after.Annotations[0].Level != "notice" || len(h.gh.enqueues()) != 1 {
		t.Fatalf("late comparison: check %+v, enqueues %v", after, h.gh.enqueues())
	}
}
