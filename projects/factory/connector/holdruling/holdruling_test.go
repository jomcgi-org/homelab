package holdruling

import (
	"slices"
	"strings"
	"testing"
)

func answer(body string) string { return "I read the PR.\n\n```json\n" + body + "\n```\n" }

func TestParseAcceptsEachDecisionInItsShape(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"relax", `{"decision":"relax","moves":[{"criterion":3,"to":"activation"},{"criterion":4,"to":"follow_up"}],"instruction":"","reason":"Live state only."}`, Relax},
		{"narrow", `{"decision":"narrow","moves":[],"instruction":"Drop the dashboard change.","reason":"Two goals in one PR."}`, Narrow},
		{"escalate", `{"decision":"escalate","moves":[],"instruction":"","reason":"Joe owns this."}`, Escalate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, invalid := Parse(answer(tc.body), []int{3, 4})
			if invalid != "" || r.Decision != tc.want {
				t.Fatalf("Parse = %+v, %q", r, invalid)
			}
		})
	}
}

func TestParseRejectsEveryOtherShape(t *testing.T) {
	for _, tc := range []struct{ name, reply, want string }{
		{"no block", "relax criterion 3", BadShape},
		{"other language", "```yaml\ndecision: relax\n```", BadShape},
		{"unknown field", answer(`{"decision":"escalate","moves":[],"instruction":"","reason":"x","override":true}`), BadShape},
		{"missing field", answer(`{"decision":"escalate","moves":[],"reason":"x"}`), BadShape},
		{"two values", answer(`{"decision":"escalate","moves":[],"instruction":"","reason":"x"} {}`), BadShape},
		{"unknown decision", answer(`{"decision":"approve","moves":[],"instruction":"","reason":"x"}`), BadDecision},
		{"no reason", answer(`{"decision":"escalate","moves":[],"instruction":"","reason":" "}`), BadReason},
		{"long reason", answer(`{"decision":"escalate","moves":[],"instruction":"","reason":"` + strings.Repeat("x", MaxReason+1) + `"}`), BadReason},
		{"relax with no move", answer(`{"decision":"relax","moves":[],"instruction":"","reason":"x"}`), BadMoves},
		{"escalate with a move", answer(`{"decision":"escalate","moves":[{"criterion":3,"to":"follow_up"}],"instruction":"","reason":"x"}`), BadMoves},
		{"narrow with no instruction", answer(`{"decision":"narrow","moves":[],"instruction":"","reason":"x"}`), BadInstruction},
		{"relax with an instruction", answer(`{"decision":"relax","moves":[{"criterion":3,"to":"follow_up"}],"instruction":"also this","reason":"x"}`), BadInstruction},
		// Only an open goal criterion moves: never another criterion, the
		// stated problem (0) or a repeat.
		{"closed criterion", answer(`{"decision":"relax","moves":[{"criterion":5,"to":"follow_up"}],"instruction":"","reason":"x"}`), BadCriterion},
		{"stated problem", answer(`{"decision":"relax","moves":[{"criterion":0,"to":"follow_up"}],"instruction":"","reason":"x"}`), BadCriterion},
		{"repeat", answer(`{"decision":"relax","moves":[{"criterion":3,"to":"follow_up"},{"criterion":3,"to":"activation"}],"instruction":"","reason":"x"}`), BadCriterion},
		{"unknown destination", answer(`{"decision":"relax","moves":[{"criterion":3,"to":"nowhere"}],"instruction":"","reason":"x"}`), BadCriterion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, invalid := Parse(tc.reply, []int{3, 4})
			if invalid != tc.want || r.Decision != "" {
				t.Fatalf("Parse = %+v, %q; want %q", r, invalid, tc.want)
			}
		})
	}
}

func TestParseReadsTheLastBlock(t *testing.T) {
	reply := answer(`{"decision":"relax","moves":[{"criterion":3,"to":"follow_up"}],"instruction":"","reason":"x"}`) +
		answer(`{"decision":"escalate","moves":[],"instruction":"","reason":"On reflection, Joe decides."}`)
	if r, invalid := Parse(reply, []int{3}); invalid != "" || r.Decision != Escalate {
		t.Fatalf("Parse = %+v, %q", r, invalid)
	}
}

func TestRelaxableReadsOnlyTheIssuesCriterionFindings(t *testing.T) {
	summary := "- **medium** HOME-7 criterion 3: not met (`HOME-7:goal:criterion-3`)\n" +
		"- **medium** HOME-7 criterion 4: unverified (`HOME-7:goal:criterion-4`)\n" +
		"- **high** HOME-7: stated problem not addressed (`HOME-7:goal`)\n" +
		"- **medium** HOME-70 criterion 1: not met (`HOME-70:goal:criterion-1`)\n" +
		"- **medium** a.go: race (`a.go:correctness`)\n" +
		"repeat (`HOME-7:goal:criterion-3`)"
	if got := Relaxable(summary, "HOME-7"); !slices.Equal(got, []int{3, 4}) {
		t.Fatalf("Relaxable = %v", got)
	}
	if got := Relaxable(summary, ""); got != nil {
		t.Fatalf("Relaxable with no key = %v", got)
	}
}

func TestLimitsSendGateSecurityAndInvariantsToJoe(t *testing.T) {
	const marker = "<!-- factory-review:human-gate-only -->"
	for summary, want := range map[string]string{
		marker:                            LimitHumanGate,
		"- **high** gated (`human-gate`)": LimitHumanGate,
		"- **high** token leak (`a.go:security`)":                     LimitSecurity,
		"- **medium** public (`unverified:exposure:route`)":           LimitSecurity,
		"- **high** scan (`semgrep:rule-1`)":                          LimitSecurity,
		"- **medium** race (`a.go:correctness`)":                      "",
		"- **medium** HOME-7 criterion 3 (`HOME-7:goal:criterion-3`)": "",
	} {
		if got := SummaryLimit(summary, marker); got != want {
			t.Errorf("SummaryLimit(%q) = %q, want %q", summary, got, want)
		}
	}
	for path, want := range map[string]string{
		"REVIEW.md":                          LimitHumanGate,
		"projects/factory/REVIEW.md":         LimitHumanGate,
		".github/CODEOWNERS":                 LimitHumanGate,
		"projects/factory/INVARIANTS.yaml":   LimitInvariants,
		"docs/THREAT-MODEL.md":               LimitInvariants,
		"projects/factory/connector/main.go": "",
		"docs/REVIEW.md.bak":                 "",
	} {
		if got := PathLimit(path); got != want {
			t.Errorf("PathLimit(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestMarkerRoundTripAndStrictShape(t *testing.T) {
	digest := TextDigest("Done when\n1. A\n2. B")
	moves := []Move{{3, ToActivation}, {4, ToFollowUp}}
	body := MarkerLine("HOME-7", digest, moves) + "\nThe Arbiter ruled: relax."
	m, ok := ParseMarker(body)
	if !ok || m.Issue != "HOME-7" || m.Digest != digest || !slices.Equal(m.Moves, moves) {
		t.Fatalf("ParseMarker = %+v, %v", m, ok)
	}
	for _, bad := range []string{
		"text first\n" + MarkerLine("HOME-7", digest, moves),
		MarkerLine("HOME-7", digest[:10], moves),
		MarkerLine("home-7", digest, moves),
		MarkerLine("HOME-7", digest, nil),
		MarkerLine("HOME-7", digest, []Move{{3, "anywhere"}}),
		MarkerLine("HOME-7", digest, []Move{{3, ToFollowUp}, {3, ToActivation}}),
		strings.Replace(MarkerLine("HOME-7", digest, moves), "3:", "03:", 1),
		MarkerLine("HOME-7", digest, moves) + " trailing",
	} {
		if m, ok := ParseMarker(bad); ok {
			t.Errorf("ParseMarker(%q) = %+v", bad, m)
		}
	}
	if _, ok := ParseMarker(Neutralize(body)); ok {
		t.Fatal("a neutralized marker still parses")
	}
}

func TestContractNamesTheAnswerShape(t *testing.T) {
	for _, want := range []string{`"decision"`, `"moves"`, `"instruction"`, `"reason"`, "relax", "narrow", "escalate", "ci-unreadable"} {
		if !strings.Contains(Contract, want) {
			t.Errorf("contract does not name %s", want)
		}
	}
}
