package review_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

func TestFACT11HumanGatesAndJoeExactHeadApproval(t *testing.T) {
	policy := review.GatePolicy{
		HumanApprovers:  []string{"jomcgi"},
		HumanGatePaths:  []string{"AGENTS.md", "projects/**/INVARIANTS.yaml"},
		HumanGateLabels: []string{"human", "needs-human"},
	}

	t0 := time.Date(2026, 12, 14, 1, 0, 0, 0, time.UTC)

	// Gated path with stale-head approval must NOT clear!
	res := review.EvaluateHumanGates(policy, review.GateEvalInput{
		Repository:   "jomcgi-org/homelab",
		HeadSHA:      "head-new",
		ChangedPaths: []string{"AGENTS.md"},
		Reviews: []review.PullRequestReview{
			{ID: 1, Author: "jomcgi", State: "APPROVED", CommitSHA: "head-old", SubmittedAt: t0},
		},
	})
	if !res.Needed || res.Cleared || res.JoeExactHeadApproved {
		t.Fatalf("stale-head approval must not clear human gate: %+v", res)
	}

	// Exact-head APPROVED followed by CHANGES_REQUESTED must NOT clear!
	res = review.EvaluateHumanGates(policy, review.GateEvalInput{
		Repository:   "jomcgi-org/homelab",
		HeadSHA:      "head-new",
		ChangedPaths: []string{"AGENTS.md"},
		Reviews: []review.PullRequestReview{
			{ID: 1, Author: "jomcgi", State: "APPROVED", CommitSHA: "head-new", SubmittedAt: t0},
			{ID: 2, Author: "jomcgi", State: "CHANGES_REQUESTED", CommitSHA: "head-new", SubmittedAt: t0.Add(time.Minute)},
		},
	})
	if !res.Needed || res.Cleared || res.JoeExactHeadApproved {
		t.Fatalf("revoked approval must not clear human gate: %+v", res)
	}

	// Exact-head APPROVED by Joe clears gated path and explicit label hold.
	res = review.EvaluateHumanGates(policy, review.GateEvalInput{
		Repository:   "jomcgi-org/homelab",
		HeadSHA:      "head-new",
		ChangedPaths: []string{"projects/factory/INVARIANTS.yaml"},
		Labels:       []string{"human"},
		Reviews: []review.PullRequestReview{
			{ID: 3, Author: "jomcgi", State: "APPROVED", CommitSHA: "head-new", SubmittedAt: t0.Add(2 * time.Minute)},
		},
	})
	if !res.Needed || !res.Cleared || !res.JoeExactHeadApproved || res.Approver != "jomcgi" {
		t.Fatalf("exact-head Joe approval should clear gate: %+v", res)
	}

	// Authorship waiver clears path-only gate, but NEVER clears explicit label or shared-head hold.
	pathOnly := review.EvaluateHumanGates(policy, review.GateEvalInput{
		Repository:      "jomcgi-org/homelab",
		HeadSHA:         "head-new",
		ChangedPaths:    []string{"AGENTS.md"},
		AuthorWaiver:    true,
		AuthorWaiverWho: "Joe's approval by authorship: author jomcgi, 1 push, all by jomcgi.",
	})
	if !pathOnly.Cleared || !pathOnly.ClearedByAuthorship {
		t.Fatalf("path-only gate should clear via authorship waiver: %+v", pathOnly)
	}
	if pathOnly.AuthorshipReason != "Joe's approval by authorship: author jomcgi, 1 push, all by jomcgi." {
		t.Fatalf("the cleared gate must keep the reason of the waiver: %+v", pathOnly)
	}

	labelHeld := review.EvaluateHumanGates(policy, review.GateEvalInput{
		Repository:      "jomcgi-org/homelab",
		HeadSHA:         "head-new",
		ChangedPaths:    []string{"AGENTS.md"},
		Labels:          []string{"human"},
		AuthorWaiver:    true,
		AuthorWaiverWho: "Joe's approval by authorship: author jomcgi, 1 push, all by jomcgi.",
	})
	if labelHeld.Cleared || !labelHeld.ReviewRequired {
		t.Fatalf("explicit label hold must NOT clear via authorship waiver: %+v", labelHeld)
	}

	sharedHeld := review.EvaluateHumanGates(policy, review.GateEvalInput{
		Repository:      "jomcgi-org/homelab",
		HeadSHA:         "head-new",
		SharedHead:      true,
		AuthorWaiver:    true,
		AuthorWaiverWho: "Joe's approval by authorship: author jomcgi, 1 push, all by jomcgi.",
	})
	if sharedHeld.Cleared || !sharedHeld.ReviewRequired {
		t.Fatalf("shared-head hold must NOT clear via authorship waiver: %+v", sharedHeld)
	}
}

func TestFACT11AuthorApprovedWaiver(t *testing.T) {
	policy := review.GatePolicy{
		HumanApprovers:        []string{"jomcgi"},
		AuthorApprovedEnabled: true,
	}
	baseIn := func() review.AuthorApprovedInput {
		return review.AuthorApprovedInput{
			Repository: "jomcgi-org/homelab",
			PR: review.PullRequest{
				Number:   42,
				Author:   "jomcgi",
				HeadRepo: "jomcgi-org/homelab",
				HeadRef:  "feat/joe-pr",
				HeadSHA:  "sha-2",
				State:    "open",
			},
			RenovateConfig: []byte(`{"gitAuthor": "Renovate Bot <bot@renovateapp.com>"}`),
			Commits: []review.Commit{
				{SHA: "sha-1", AuthorEmail: "joe@jomcgi.dev"},
				{SHA: "sha-2", AuthorEmail: "joe@jomcgi.dev"},
			},
			RefActivity: []review.RefActivity{
				{Ref: "refs/heads/feat/joe-pr", Type: "push", Before: "sha-1", After: "sha-2", ActorLogin: "jomcgi"},
				{Ref: "refs/heads/feat/joe-pr", Type: "branch_creation", After: "sha-1", ActorLogin: "jomcgi"},
			},
		}
	}

	ok, reason := review.EvaluateAuthorApproved(policy, baseIn())
	if !ok || !strings.Contains(reason, "2 pushes") {
		t.Fatalf("expected valid authorApproved waiver, got (%v, %q)", ok, reason)
	}

	// The waiver of a human gate does not depend on the switch that skips the
	// model review, and ComputeVerdict checks Semgrep on its own.
	waiverOnly := policy
	waiverOnly.AuthorApprovedEnabled = false
	noSemgrep := baseIn()
	noSemgrep.SemgrepRequired = true
	for name, in := range map[string]review.AuthorApprovedInput{"valid": baseIn(), "semgrep_required": noSemgrep} {
		if ok, got := review.EvaluateAuthorshipWaiver(waiverOnly, in); !ok || got != reason {
			t.Errorf("%s: got the waiver (%v, %q), want %q", name, ok, got, reason)
		}
	}
	upper := baseIn()
	upper.PR.Author, upper.PR.HeadRepo = "JomcGI", "Jomcgi-Org/Homelab"
	if ok, _ := review.EvaluateAuthorshipWaiver(waiverOnly, upper); !ok {
		t.Error("the author and the repository must match in any case")
	}
	if ok, got := review.EvaluateAuthorApproved(waiverOnly, baseIn()); ok || got != "" {
		t.Errorf("authorApproved is off, but the review is skipped: %q", got)
	}
	if ok, got := review.EvaluateAuthorApproved(policy, noSemgrep); ok || got != "" {
		t.Errorf("Semgrep evidence is missing, but the review is skipped: %q", got)
	}

	rejectCases := []struct {
		name   string
		mutate func(*review.AuthorApprovedInput)
	}{
		{"draft_pr", func(in *review.AuthorApprovedInput) { in.PR.Draft = true }},
		{"closed_pr", func(in *review.AuthorApprovedInput) { in.PR.State = "closed" }},
		{"other_author", func(in *review.AuthorApprovedInput) { in.PR.Author = "jomcgi-factory[bot]" }},
		{"no_author", func(in *review.AuthorApprovedInput) { in.PR.Author = "" }},
		{"no_head_repo", func(in *review.AuthorApprovedInput) { in.PR.HeadRepo = "" }},
		{"no_head_ref", func(in *review.AuthorApprovedInput) { in.PR.HeadRef = "" }},
		{"no_head_sha", func(in *review.AuthorApprovedInput) { in.PR.HeadSHA = "" }},
		{"fork_repo", func(in *review.AuthorApprovedInput) { in.PR.HeadRepo = "evil/homelab" }},
		{"renovate_branch", func(in *review.AuthorApprovedInput) { in.PR.HeadRef = "renovate/go-1.24" }},
		{"renovate_commit_email", func(in *review.AuthorApprovedInput) { in.Commits[1].AuthorEmail = "bot@renovateapp.com" }},
		{"default_renovate_email", func(in *review.AuthorApprovedInput) {
			in.RenovateConfig = nil
			in.Commits[0].AuthorEmail = "renovate@whitesourcesoftware.com"
		}},
		{"maintenance_renovate_email", func(in *review.AuthorApprovedInput) {
			in.RenovateConfig = nil
			in.Commits[0].AuthorEmail = "renovate[bot]@users.noreply.github.com"
		}},
		{"invalid_renovate_config", func(in *review.AuthorApprovedInput) { in.RenovateConfig = []byte("{") }},
		{"invalid_renovate_author", func(in *review.AuthorApprovedInput) { in.RenovateConfig = []byte(`{"gitAuthor": "nobody"}`) }},
		{"third_party_push", func(in *review.AuthorApprovedInput) { in.RefActivity[0].ActorLogin = "jomcgi-factory[bot]" }},
		{"broken_push_chain", func(in *review.AuthorApprovedInput) { in.RefActivity[0].Before = "wrong-sha" }},
		{"newer_push_than_head", func(in *review.AuthorApprovedInput) { in.PR.HeadSHA = "sha-1" }},
		{"no_branch_creation", func(in *review.AuthorApprovedInput) { in.RefActivity = in.RefActivity[:1] }},
		{"no_push_history", func(in *review.AuthorApprovedInput) { in.RefActivity = nil }},
		{"shared_head", func(in *review.AuthorApprovedInput) { in.SharedHead = true }},
		{"gate_label", func(in *review.AuthorApprovedInput) { in.HasGateLabel = true }},
		{"approval_after", func(in *review.AuthorApprovedInput) { in.HasApprovalAfter = true }},
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			in := baseIn()
			tc.mutate(&in)
			if got, _ := review.EvaluateAuthorApproved(policy, in); got {
				t.Fatalf("expected authorApproved to reject %s", tc.name)
			}
			if got, _ := review.EvaluateAuthorshipWaiver(waiverOnly, in); got {
				t.Fatalf("expected the authorship waiver to reject %s", tc.name)
			}
		})
	}
}

func TestWeakensInvariantsRules(t *testing.T) {
	baseYAML := []byte(`invariants:
  - id: FACT-10
    state: unproven
    statement: "Review-apply verifies coverage."
    mechanism:
      - projects/factory/v2/worker/review/verify.go
`)
	promotedYAML := []byte(`invariants:
  - id: FACT-10
    state: live
    test: projects/factory/v2/worker/review/verify_test.go
    statement: "Review-apply verifies coverage."
    mechanism:
      - projects/factory/v2/worker/review/verify.go
`)
	weakenedYAML := []byte(`invariants:
  - id: FACT-10
    state: unproven
    statement: "Weakened statement."
    mechanism:
      - projects/factory/v2/worker/review/verify.go
`)

	if review.WeakensInvariants("INVARIANTS.yaml", baseYAML, promotedYAML, true, nil) {
		t.Fatal("promoting unproven -> live with test must NOT be treated as weakening")
	}
	if !review.WeakensInvariants("INVARIANTS.yaml", baseYAML, weakenedYAML, true, nil) {
		t.Fatal("mutating invariant statement must be flagged as weakening")
	}
	if !review.WeakensInvariants("INVARIANTS.yaml", baseYAML, nil, false, nil) {
		t.Fatal("removing INVARIANTS.yaml must be flagged as weakening")
	}
}

func TestHOME1519RoundClassificationMatrix(t *testing.T) {
	baseFacts := func() review.RoundFacts {
		return review.RoundFacts{
			History:         true,
			ClearedComplete: true,
			PriorIDs:        map[string]bool{"a.go:persistent": true},
			ClearedIDs:      map[string]bool{"a.go:reopened": true},
			SincePrior:      &review.DiffScope{Paths: map[string]bool{"changed.go": true}},
			SinceFirst:      &review.DiffScope{Paths: map[string]bool{"changed.go": true, "mid.go": true}},
		}
	}

	cases := []struct {
		name    string
		facts   func() review.RoundFacts
		finding review.Finding
		want    string
	}{
		{"unknown_no_history", func() review.RoundFacts { f := baseFacts(); f.History = false; return f }, review.Finding{ID: "x:1"}, review.RoundUnknown},
		{"persistent", baseFacts, review.Finding{ID: "a.go:persistent", Path: "a.go"}, review.RoundPersistent},
		{"reopened", baseFacts, review.Finding{ID: "a.go:reopened", Path: "a.go"}, review.RoundReopened},
		{"unknown_incomplete_cleared", func() review.RoundFacts { f := baseFacts(); f.ClearedComplete = false; return f }, review.Finding{ID: "x:1", Path: "changed.go"}, review.RoundUnknown},
		{"rebase", func() review.RoundFacts { f := baseFacts(); f.Rebase = true; return f }, review.Finding{ID: "x:1", Path: "changed.go"}, review.RoundRebase},
		{"new_anchor_touched", baseFacts, review.Finding{ID: "c:1", Path: "changed.go"}, review.RoundNew},
		{"new_by_cause", baseFacts, review.Finding{ID: "caller:1", Path: "other.go", Cause: "broken by signature change in changed.go"}, review.RoundNew},
		{"late_unchanged_since_h1", baseFacts, review.Finding{ID: "old:1", Path: "untouched.go"}, review.RoundLate},
		{"missed_changed_after_h1", baseFacts, review.Finding{ID: "mid:1", Path: "mid.go"}, review.RoundMissed},
		{"missed_rebased_since_h1", func() review.RoundFacts {
			f := baseFacts()
			f.SinceFirst = &review.DiffScope{Rebased: true}
			return f
		}, review.Finding{ID: "old:1", Path: "untouched.go"}, review.RoundMissed},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := review.ClassifyRound(tc.facts(), tc.finding); got != tc.want {
				t.Fatalf("ClassifyRound(%s) = %q, want %q", tc.name, got, tc.want)
			}
		})
	}

	// HOME-1519-3: same-head re-review preserves existing record and skips holds/gates.
	existing := &review.RoundRecord{Head: "h2", Later: true, Blockers: []review.RoundBlocker{{ID: "a.go:persistent", Class: review.RoundPersistent}}}
	kept := review.BuildRoundRecord("h2", "h2", "h1", baseFacts(), []review.Finding{{ID: "x:1"}}, existing)
	if kept != existing {
		t.Fatal("same-head re-review must preserve existing RoundRecord")
	}

	rec := review.BuildRoundRecord("h2", "h1", "h1", baseFacts(), []review.Finding{
		{ID: review.HumanGateFindingID, Severity: review.SeverityHigh, Kind: review.KindHold},
		{ID: "a.go:human-gate:sym", Severity: review.SeverityHigh, Kind: review.KindDefect, Path: "a.go"},
		{ID: review.SemgrepFindingID, Severity: review.SeverityMedium, Kind: review.KindHold},
		{ID: "a.go:persistent", Severity: review.SeverityHigh, Kind: review.KindDefect, Path: "a.go"},
	}, nil)
	if len(rec.Blockers) != 1 || rec.Blockers[0].ID != "a.go:persistent" || rec.Blockers[0].Class != review.RoundPersistent {
		t.Fatalf("unexpected BuildRoundRecord blockers: %+v", rec.Blockers)
	}
}

func TestHOME121SemgrepEvaluationFailClosed(t *testing.T) {
	cfg := &review.SemgrepConfig{AppID: 99, CheckName: "Semgrep"}

	// Missing check fails closed.
	st := review.EvaluateSemgrep(cfg, "sha-1", nil, nil)
	if st.Verified || st.UnavailableReason == "" {
		t.Fatalf("missing Semgrep check must fail closed: %+v", st)
	}

	// Cancelled check fails closed.
	st = review.EvaluateSemgrep(cfg, "sha-1", []review.CheckRun{
		{ID: 1, Name: "Semgrep", AppID: 99, HeadSHA: "sha-1", Status: "completed", Conclusion: "cancelled"},
	}, nil)
	if st.Verified {
		t.Fatalf("cancelled Semgrep check must fail closed: %+v", st)
	}

	// Completed failure check (findings exist) still proves the scan ran and verifies!
	st = review.EvaluateSemgrep(cfg, "sha-1", []review.CheckRun{
		{ID: 2, Name: "Semgrep", AppID: 99, HeadSHA: "sha-1", Status: "completed", Conclusion: "failure"},
	}, nil)
	if !st.Verified || st.Digest == "" {
		t.Fatalf("completed failure Semgrep check should verify scan completion: %+v", st)
	}

	// Comment exceeding 4000 characters fails closed.
	st = review.EvaluateSemgrep(cfg, "sha-1", []review.CheckRun{
		{ID: 2, Name: "Semgrep", AppID: 99, HeadSHA: "sha-1", Status: "completed", Conclusion: "success"},
	}, []review.Comment{
		{ID: 10, Author: "semgrep-code-jomcgi-org[bot]", AuthorAppID: 99, Body: strings.Repeat("x", 4001)},
	})
	if st.Verified {
		t.Fatalf("oversized Semgrep comment must fail closed: %+v", st)
	}

	// Commit statuses must never satisfy Semgrep even when AppID is unpinned (0).
	st = review.EvaluateSemgrep(&review.SemgrepConfig{AppID: 0, CheckName: "semgrep-cloud-platform/scan"}, "sha-1", []review.CheckRun{
		{ID: 3, Name: "semgrep-cloud-platform/scan", HeadSHA: "sha-1", Status: "completed", Conclusion: "success", IsStatus: true},
	}, nil)
	if st.Verified {
		t.Fatalf("commit status must not satisfy Semgrep verification: %+v", st)
	}
}

type staticTokenSource string

func (s staticTokenSource) Token(_ context.Context, _ string) (string, error) {
	return string(s), nil
}

func TestHTTPGitHubClientListCheckRunsIncludesLatestCommitStatuses(t *testing.T) {
	const headSHA = "abc1234567890"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/jomcgi-org/homelab/commits/" + headSHA + "/check-runs":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"check_runs":[{"id":100,"name":"semgrep-cloud-platform/scan","head_sha":"` + headSHA + `","status":"completed","conclusion":"success","external_id":"write-1","app":{"id":42,"slug":"semgrep"}}]}`))
		case "/repos/jomcgi-org/homelab/commits/" + headSHA + "/statuses":
			w.Header().Set("Content-Type", "application/json")
			// GitHub returns statuses newest first: pr-checks succeeded after an earlier pending status.
			_, _ = w.Write([]byte(`[
				{"id":502,"context":"pr-checks","state":"success","description":"Successful in 3m","target_url":"https://bb/2"},
				{"id":501,"context":"pr-checks","state":"pending","description":"Running","target_url":"https://bb/1"},
				{"id":500,"context":"other-check","state":"failure","description":"Failed"}
			]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := &review.HTTPGitHubClient{
		BaseURL:    srv.URL,
		Tokens:     staticTokenSource("tok-test"),
		HTTPClient: srv.Client(),
	}
	checks, err := client.ListCheckRuns(context.Background(), "jomcgi-org", "homelab", headSHA)
	if err != nil {
		t.Fatalf("ListCheckRuns: %v", err)
	}
	// Only a check run has an App, so a status never stands for one.
	for _, c := range checks {
		if run := c.ID == 100; c.IsStatus == run || (c.AppSlug == "semgrep") != run || (c.ExternalID == "write-1") != run {
			t.Errorf("the source of a check is wrong: %+v", c)
		}
	}
	green, pending := review.EvaluateRequiredChecks([]string{"pr-checks"}, headSHA, checks)
	if !green || len(pending) != 0 {
		t.Fatalf("expected pr-checks commit status to satisfy EvaluateRequiredChecks, got green=%v pending=%v checks=%+v", green, pending, checks)
	}
	greenOther, pendingOther := review.EvaluateRequiredChecks([]string{"other-check"}, headSHA, checks)
	if greenOther || len(pendingOther) != 1 || pendingOther[0] != "other-check" {
		t.Fatalf("expected failed commit status to stay pending, got green=%v pending=%v", greenOther, pendingOther)
	}
	semgrep := review.EvaluateSemgrep(&review.SemgrepConfig{AppID: 42, CheckName: "semgrep-cloud-platform/scan"}, headSHA, checks, nil)
	if !semgrep.Verified {
		t.Fatalf("expected Semgrep check run to verify alongside commit statuses: %+v", semgrep)
	}
}
