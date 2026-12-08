package review

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jomcgi/homelab/projects/factory/acceptance"
	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
)

// TestGoalVerdictReplaysTheModel replays every scenario from
// projects/factory/reviewer/specs/goal_verdict/goal_verdict.tla against the Go
// implementation (ReplyText, roleVerdicts, goalCall, goalFindings, retryGoal).
func TestGoalVerdictReplaysTheModel(t *testing.T) {
	checks := []acceptance.Criterion{{ID: "CODER-1", Check: "Regression test covers changed behavior."}}

	buildTask := func(narration bool, finalText string) *kagent.Task {
		var artifacts []*kagent.Artifact
		if narration {
			artifacts = append(artifacts,
				&kagent.Artifact{
					ArtifactID: "narr-1",
					Parts:      []kagent.Part{{Text: "CODER-1 met: checking tests first...\n"}},
				},
				&kagent.Artifact{
					ArtifactID: "tool-1",
					Parts: []kagent.Part{{
						Text:     "CODER-1 not_met tool output",
						Metadata: map[string]any{kagent.PartTypeKey: kagent.PartToolCall},
					}},
				},
			)
		}
		artifacts = append(artifacts, &kagent.Artifact{
			ArtifactID: "final",
			Parts: []kagent.Part{
				{Text: "CODER-1 unclear thought", Metadata: map[string]any{thoughtKey: true}},
				{Text: finalText},
			},
		})
		return &kagent.Task{
			ID:        "task-goal-1",
			ContextID: "ctx-goal-1",
			Status:    kagent.TaskStatus{State: kagent.StateCompleted},
			Artifacts: artifacts,
		}
	}

	roleLine := func(roleTrue, style string) string {
		switch style {
		case "plain":
			switch roleTrue {
			case goalMet:
				return "CODER-1 met Covered by unit test.\n"
			case goalNotMet:
				return "CODER-1 not_met Missing regression test.\n"
			case goalUnclear:
				return "CODER-1 unclear Cannot confirm from diff.\n"
			}
		case "punctuated":
			switch roleTrue {
			case goalMet:
				return "- **CODER-1**: met — Covered by unit test.\n"
			case goalNotMet:
				return "CODER-1 not_met: Missing regression test.\n"
			case goalUnclear:
				return "CODER-1: unclear — Cannot confirm from diff.\n"
			}
		case "malformed":
			return "CODER-1 invalid\n"
		}
		t.Fatalf("unknown case %s/%s", roleTrue, style)
		return ""
	}

	for _, issueTrue := range []string{goalMet, goalNotMet} {
		for _, roleTrue := range []string{goalMet, goalNotMet, goalUnclear} {
			for _, narration := range []bool{false, true} {
				for _, style := range []string{"plain", "punctuated", "malformed"} {
					name := fmt.Sprintf("issue=%s/role=%s/narration=%v/style=%s", issueTrue, roleTrue, narration, style)
					t.Run(name, func(t *testing.T) {
						replyBody := roleLine(roleTrue, style) + goalReply(fmt.Sprintf(`{"criteria":[],"overall":%q}`, issueTrue))
						task := buildTask(narration, replyBody)
						extracted := ReplyText(task)
						if extracted != replyBody {
							t.Fatalf("ReplyText corrupted final artifact:\ngot:  %q\nwant: %q", extracted, replyBody)
						}

						roles, rolesOK := roleVerdicts(checks, extracted)
						if style == "plain" || style == "punctuated" {
							if !rolesOK || roles["CODER-1"] != roleTrue {
								t.Fatalf("ValidReplyNotCorrupted violated: roles=%v ok=%v want=%s", roles, rolesOK, roleTrue)
							}
						} else if rolesOK {
							t.Fatalf("malformed role line unexpectedly parsed ok: %v", roles)
						}

						h := newHarness(t)
						h.cfg.MACSecret = func() (string, error) { return strings.Repeat("k", 32), nil }
						e := h.engine()
						e.rolePolicy = fstest.MapFS{"coder.acceptance.txt": {Data: []byte("CODER-1 Check behavior.")}}
						pr := github.PullRequest{Number: 7, HeadSHA: shaA}
						in := &inputs{
							issues:     &IssueContext{digest: strings.Repeat("a", 64), Issue: &IssueEvidence{Key: "HOME-58"}},
							roleChecks: checks,
						}
						h.k.goal = extracted
						g := e.goalCall(context.Background(), &e.cfg.Bindings[0], pr, in, "goal prompt", nil, e.log)

						findings := goalFindings("HOME-58", g)
						r := &Report{Findings: findings}
						assessed := Assess(r, nil)

						// Invariant: NoFalseDefectOnPassingPR.
						if issueTrue == goalMet && roleTrue == goalMet {
							if style == "plain" || style == "punctuated" {
								if g == nil || assessed.Conclusion != ConclusionSuccess || len(assessed.Blocking) != 0 {
									t.Fatalf("passing PR blocked: g=%+v conclusion=%s blocking=%+v", g, assessed.Conclusion, assessed.Blocking)
								}
							} else {
								if g != nil {
									t.Fatalf("malformed role on passing PR returned GoalCheck %+v instead of nil for retry", g)
								}
								if !onlyGoalUnavailable(&assessed, "HOME-58") {
									t.Fatalf("expected onlyGoalUnavailable for retry, got blocking=%+v optional=%+v", assessed.Blocking, assessed.Optional)
								}
								for i := 0; i < maxGoalRetries; i++ {
									if !e.retryGoal(&e.cfg.Bindings[0], shaA) {
										t.Fatalf("retryGoal returned false at attempt %d", i+1)
									}
								}
								if e.retryGoal(&e.cfg.Bindings[0], shaA) {
									t.Fatal("RetriesBounded violated: exceeded maxGoalRetries")
								}
							}
						}

						// Invariant: RealBlockerNeverPasses.
						if issueTrue == goalNotMet {
							if g == nil || assessed.Conclusion != ConclusionFailure || !slices.ContainsFunc(findings, func(f Finding) bool { return f.ID == "HOME-58:goal" }) {
								t.Fatalf("real issue blocker lost: g=%+v findings=%+v", g, findings)
							}
						}
						if (roleTrue == goalNotMet || roleTrue == goalUnclear) && (style == "plain" || style == "punctuated") {
							if g == nil || assessed.Conclusion != ConclusionFailure || !slices.ContainsFunc(findings, func(f Finding) bool { return f.ID == "HOME-58:goal:role-CODER-1" }) {
								t.Fatalf("real role blocker lost: g=%+v findings=%+v", g, findings)
							}
						}
					})
				}
			}
		}
	}
}
