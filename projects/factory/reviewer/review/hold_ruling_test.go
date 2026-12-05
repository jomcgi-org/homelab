package review

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/holdruling"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
)

func rulingSetup(t *testing.T) (*Engine, *Binding, *issueAPI, github.PullRequest) {
	t.Helper()
	e, b, api, pr := issueSetup()
	e.cfg.HoldRulings = true
	api.project.Assignees = append(api.project.Assignees, itsaplan.Assignee{UserID: "coordinator", Username: "factory-coordinator", Kind: "agent"})
	return e, b, api, pr
}

func rulingComment(id int64, actor, issue, digest string, edited bool, moves ...holdruling.Move) *itsaplan.FeedItem {
	stamp := []byte("null")
	if edited {
		stamp = []byte(`"2026-12-05"`)
	}
	return &itsaplan.FeedItem{
		ID: id, IssueID: 95, Kind: "comment", ActorUserID: actor, EditedAt: stamp,
		Body: holdruling.MarkerLine(issue, digest, moves) + "\nArbiter ruling: **relax**.",
	}
}

// The goal check trusts only an unedited relax comment by the factory
// coordinator, for this issue and its current description.
func TestHoldRulingTrustsOnlyTheCoordinatorsCurrentRuling(t *testing.T) {
	e, b, api, pr := rulingSetup(t)
	digest := holdruling.TextDigest(api.issue.Description)
	moves := []holdruling.Move{{Criterion: 2, To: holdruling.ToFollowUp}}
	api.comments = map[int64]*itsaplan.FeedItem{
		1: rulingComment(1, "someone-else", "HOME-58", digest, false, moves...),
		2: rulingComment(2, "coordinator", "HOME-58", digest, true, moves...),
		3: rulingComment(3, "coordinator", "HOME-58", holdruling.TextDigest("older text"), false, moves...),
		4: rulingComment(4, "coordinator", "HOME-59", digest, false, moves...),
		5: {
			ID: 5, IssueID: 95, Kind: "comment", ActorUserID: "coordinator", EditedAt: []byte("null"),
			Body: "quoted:\n" + holdruling.MarkerLine("HOME-58", digest, moves),
		},
	}
	ctx := context.Background()
	before := e.issueContext(ctx, b, pr, nil)
	if len(before.Rulings) != 0 || len(before.Pending) != 0 {
		t.Fatalf("untrusted rulings accepted: %+v pending %+v", before.Rulings, before.Pending)
	}
	api.comments[6] = rulingComment(6, "coordinator", "HOME-58", digest, false, holdruling.Move{Criterion: 3, To: holdruling.ToActivation})
	after := e.issueContext(ctx, b, pr, nil)
	if len(after.Rulings) != 1 || after.Rulings[0].Comment != 6 || after.Rulings[0].Moves[0].Criterion != 3 {
		t.Fatalf("rulings = %+v", after.Rulings)
	}
	if issueDigest(before) == issueDigest(after) {
		t.Fatal("a new ruling did not change the evidence digest")
	}
	// Off by default, and never on a head that touches the gate or the
	// invariant catalogues.
	e.cfg.HoldRulings = false
	if in := e.issueContext(ctx, b, pr, nil); len(in.Rulings) != 0 {
		t.Fatalf("rulings read with HoldRulings off: %+v", in.Rulings)
	}
	e.cfg.HoldRulings = true
	b.HumanGatePaths = []string{"projects/factory/reviewer/config/**"}
	for _, path := range []string{"projects/factory/REVIEW.md", "projects/x/INVARIANTS.yaml", "docs/THREAT-MODEL.md", "projects/factory/reviewer/config/config.go"} {
		files := []github.PullRequestFile{{Path: path, Status: "modified"}}
		if in := e.issueContext(ctx, b, pr, files); len(in.Rulings) != 0 {
			t.Fatalf("rulings read on a head that touches %s: %+v", path, in.Rulings)
		}
	}
}

// A ruling moves only the criteria it names, and only from not_met or
// unclear. The stated problem keeps its verdict. Each moved criterion
// becomes a low deferred finding: a follow-up issue after the merge.
func TestApplyRulingsMovesOnlyNamedOpenCriteria(t *testing.T) {
	in := &IssueContext{Rulings: []RulingEvidence{
		{Comment: 7, Moves: []holdruling.Move{{Criterion: 1, To: holdruling.ToFollowUp}, {Criterion: 2, To: holdruling.ToFollowUp}, {Criterion: 3, To: holdruling.ToActivation}}},
		{Comment: 9, Moves: []holdruling.Move{{Criterion: 2, To: holdruling.ToActivation}}},
	}}
	g := &GoalCheck{Overall: goalNotMet, Criteria: []GoalVerdict{
		{Criterion: 1, Verdict: goalMet},
		{Criterion: 2, Verdict: goalNotMet},
		{Criterion: 3, Verdict: goalUnclear},
		{Criterion: 4, Verdict: goalNotMet},
	}}
	applyRulings(g, in)
	applyRulings(g, in) // Idempotent: a cached answer is applied again.
	got := []string{}
	for _, c := range g.Criteria {
		got = append(got, c.Verdict)
	}
	if want := []string{goalMet, goalOwned, goalLive, goalNotMet}; !slices.Equal(got, want) || g.Overall != goalNotMet {
		t.Fatalf("verdicts = %v overall %s, want %v", got, g.Overall, want)
	}
	if g.Ruled["2"] != holdruling.ToFollowUp || g.Ruled["3"] != holdruling.ToActivation || len(g.Ruled) != 2 {
		t.Fatalf("ruled = %v", g.Ruled)
	}
	findings := map[string]Finding{}
	for _, f := range goalFindings("HOME-58", g) {
		findings[f.ID] = f
	}
	for _, id := range []string{"HOME-58:goal:criterion-2", "HOME-58:goal:criterion-3"} {
		if f := findings[id]; f.Severity != SeverityLow || !f.Defer || !strings.Contains(f.Title, "Arbiter ruling") {
			t.Errorf("%s = %+v, want a low deferred ruling finding", id, f)
		}
	}
	if f := findings["HOME-58:goal:criterion-4"]; f.Severity != SeverityMedium {
		t.Errorf("unnamed criterion = %+v, want medium", f)
	}
	if f := findings["HOME-58:goal"]; f.Severity != SeverityHigh {
		t.Errorf("stated problem = %+v, want high", f)
	}
	// A deferred ruling finding blocks nothing and goes to the follow-up
	// list, even past MaxLow other low findings: the overflow files nothing.
	r := &Report{}
	for i := range MaxLow + 3 {
		r.Findings = append(r.Findings, Finding{ID: "f" + strconv.Itoa(i) + ".go:style", Severity: SeverityLow, Title: "nit"})
	}
	r.Findings = append(r.Findings, goalFindings("HOME-58", g)...)
	a := Assess(r, nil)
	for _, f := range a.ExtraLow {
		if strings.Contains(f.Title, "Arbiter ruling") {
			t.Fatalf("a ruled criterion fell into the low overflow: %+v", f)
		}
	}
	deferred := 0
	for _, f := range a.Deferred {
		if strings.Contains(f.Title, "Arbiter ruling") {
			deferred++
		}
	}
	if deferred != 2 {
		t.Fatalf("deferred ruling findings = %d, want 2: %+v", deferred, a.Deferred)
	}
	if p := rulingPrompt(in); !strings.Contains(p, "- criterion 2: moved to a follow-up issue") || !strings.Contains(p, "- criterion 3: moved to a step after rollout") ||
		!strings.Contains(p, "a moved criterion never makes it addressed") || strings.Contains(p, "do not count") {
		t.Fatalf("prompt = %q", p)
	}
}

// The goal check's own answer cannot claim a ruling.
func TestGoalAnswerCannotSetRuled(t *testing.T) {
	reply := "```json\n{\"criteria\":[{\"criterion\":1,\"verdict\":\"not_met\"}],\"overall\":\"met\",\"ruled\":{\"1\":\"follow_up\"}}\n```"
	if _, err := ParseGoal(reply); err == nil {
		t.Fatal("a goal answer with ruled parsed")
	}
}
