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

// Only exact blocking criterion IDs of the issue are relaxable. The list
// comes from the reviewer's persisted state, so met, fixed or advisory
// criteria named in prose never appear in it.
func TestRelaxableReadsOnlyTheIssuesBlockingCriteria(t *testing.T) {
	blocking := []string{
		"HOME-7:goal:criterion-3", "HOME-7:goal:criterion-4", "HOME-7:goal",
		"HOME-70:goal:criterion-1", "a.go:correctness", "HOME-7:goal:criterion-3",
		"x HOME-7:goal:criterion-5", "HOME-7:goal:criterion-6 (fixed)", "HOME-7:goal:criterion-07",
	}
	if got := Relaxable(blocking, "HOME-7"); !slices.Equal(got, []int{3, 4}) {
		t.Fatalf("Relaxable = %v", got)
	}
	if got := Relaxable(blocking, ""); got != nil {
		t.Fatalf("Relaxable with no key = %v", got)
	}
}

func TestLimitsSendGateSecurityAndInvariantsToJoe(t *testing.T) {
	for _, tc := range []struct {
		ids               []string
		gated, incomplete bool
		want              string
	}{
		{nil, true, false, LimitHumanGate},
		{nil, false, true, LimitReview},
		{[]string{"a.go:security"}, false, false, LimitSecurity},
		{[]string{"unverified:exposure:route"}, false, false, LimitSecurity},
		{[]string{"chart/x.yaml:boundary"}, false, false, LimitSecurity},
		{[]string{"fidelity:invariant:removed"}, false, false, LimitSecurity},
		{[]string{"semgrep:rule-1"}, false, false, LimitSecurity},
		{[]string{"a.go:correctness", "HOME-7:goal:criterion-3"}, false, false, ""},
	} {
		if got := ReviewLimit(tc.ids, tc.gated, tc.incomplete); got != tc.want {
			t.Errorf("ReviewLimit(%v, %v, %v) = %q, want %q", tc.ids, tc.gated, tc.incomplete, got, tc.want)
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

func TestParseRejectsMalformedFinalRuling(t *testing.T) {
	const valid = `{"decision":"escalate","moves":[],"instruction":"","reason":"review"}`
	for _, tc := range []struct{ name, body, want string }{
		{"trailing bracket", valid + "]", BadShape},
		{"trailing brace", valid + " }", BadShape},
		{"null decision", strings.Replace(valid, `"escalate"`, "null", 1), BadShape},
		{"uppercase decision", strings.Replace(valid, "escalate", "ESCALATE", 1), BadDecision},
		{"padded decision", strings.Replace(valid, "escalate", " escalate ", 1), BadDecision},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, invalid := Parse(answer(valid)+answer(tc.body), nil)
			if invalid != tc.want || r.Decision != "" || r.Moves != nil || r.Instruction != "" || r.Reason != "" {
				t.Fatalf("Parse = %+v, %q; want empty ruling, %q", r, invalid, tc.want)
			}
		})
	}
}

func TestParseInstructionBoundary(t *testing.T) {
	for _, tc := range []struct{ name, instruction, want string }{
		{"at byte limit", strings.Repeat("é", MaxInstruction/2), ""},
		{"one byte over", strings.Repeat("é", MaxInstruction/2) + "x", BadInstruction},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"decision":"narrow","moves":[],"instruction":" ` + tc.instruction + ` ","reason":"review"}`
			r, invalid := Parse(answer(body), nil)
			if invalid != tc.want || (invalid == "" && r.Instruction != tc.instruction) {
				t.Fatalf("Parse returned instruction length %d and invalid %q, want %q", len(r.Instruction), invalid, tc.want)
			}
		})
	}
}
