package review

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
)

// scopeOf builds a scope that changed the given paths throughout.
func scopeOf(rebased bool, paths ...string) *Scope {
	s := &Scope{paths: map[string]bool{}, hunks: map[string][]lineRange{}, Rebased: rebased}
	for _, p := range paths {
		s.add(p, nil)
	}
	return s
}

// caused is a finding on an unchanged line of a.go whose cause names b.go.
func caused(earlier bool) Finding {
	return Finding{ID: "a.go:correctness", Path: "a.go", Line: 4, Cause: "the change to Foo in b.go breaks this caller", Earlier: earlier}
}

func facts(scope, first *Scope) *roundFacts {
	return &roundFacts{
		history: true, clearedComplete: true,
		prior: map[string]bool{"p.go:correctness": true}, cleared: map[string]bool{"r.go:correctness": true},
		rebase: scope != nil && scope.Rebased, scope: scope,
		sinceFirst: func() (*Scope, bool) { return first, false },
	}
}

// TestRoundClassReplaysTheModel replays the cases of review_rounds.tla,
// including the counterexample of each broken classifier, against the Go
// classifier (HOME-1519).
func TestRoundClassReplaysTheModel(t *testing.T) {
	anchor := Finding{ID: "a.go:correctness", Path: "a.go", Line: 4}
	cases := []struct {
		name  string
		f     *roundFacts
		find  Finding
		class string
	}{
		{"history lost", func() *roundFacts { f := facts(scopeOf(false), scopeOf(false)); f.history = false; return f }(), anchor, RoundUnknown},
		{"previous head blocked it", facts(scopeOf(false, "p.go"), nil), Finding{ID: "p.go:correctness", Path: "p.go"}, RoundPersistent},
		{"an earlier head cleared it", facts(scopeOf(false), nil), Finding{ID: "r.go:correctness", Path: "r.go"}, RoundReopened},
		{"cleared record lost entries", func() *roundFacts { f := facts(scopeOf(false), scopeOf(false)); f.clearedComplete = false; return f }(), anchor, RoundUnknown},
		// late_on_rebase: an unchanged anchor on a rebase head is rebase.
		{"rebase head", facts(scopeOf(true), scopeOf(false)), anchor, RoundRebase},
		{"interdiff unreadable", facts(nil, scopeOf(false)), anchor, RoundUnknown},
		{"anchor changed since the previous head", facts(scopeOf(false, "a.go"), scopeOf(false, "a.go")), anchor, RoundNew},
		{"anchor unchanged since H1", facts(scopeOf(false, "b.go"), scopeOf(false, "b.go")), anchor, RoundLate},
		// late_since_previous and no_missed: an intermediate head changed the anchor.
		{"anchor changed after H1 only", facts(scopeOf(false, "b.go"), scopeOf(false, "a.go")), anchor, RoundMissed},
		{"diff since H1 unreadable", facts(scopeOf(false, "b.go"), nil), anchor, RoundUnknown},
		{"a rebase came after H1", facts(scopeOf(false, "b.go"), scopeOf(true)), anchor, RoundMissed},
		{"pathless finding on an empty interdiff", facts(scopeOf(false), scopeOf(false)), Finding{ID: "unverified"}, RoundLate},
		{"pathless finding on a changed head", facts(scopeOf(false, "b.go"), scopeOf(false, "b.go")), Finding{ID: "unverified"}, RoundNew},
		{"goal finding after an issue change", func() *roundFacts { f := facts(scopeOf(false), scopeOf(false)); f.issueChanged = true; return f }(), Finding{ID: "HOME-1:goal", Verdict: goalNotMet}, RoundNew},
		{"goal finding with nothing changed", facts(scopeOf(false), scopeOf(false)), Finding{ID: "HOME-1:goal", Verdict: goalNotMet}, RoundLate},
		// R1: a caller in a.go broken by a change to Foo in b.go.
		{"cause names a changed file", facts(scopeOf(false, "b.go"), scopeOf(false, "b.go")), caused(false), RoundNew},
		{"cause names an unchanged file", facts(scopeOf(false, "b.go"), scopeOf(false, "b.go")), Finding{ID: anchor.ID, Path: "a.go", Line: 4, Cause: "c.go changed"}, RoundLate},
		{"marked earlier on an unchanged line", facts(scopeOf(false, "b.go"), scopeOf(false, "b.go")), caused(true), RoundLate},
		{"marked earlier, anchor changed after H1 only", facts(scopeOf(false, "b.go"), scopeOf(false, "a.go")), caused(true), RoundMissed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.f.class(c.find); got != c.class {
				t.Fatalf("class = %s, want %s", got, c.class)
			}
		})
	}
}

// TestRoundRecordKeepsTheHeadsRecordOnAReReview: a restart or reattach of
// one head keeps that head's record, so the head is never counted twice.
func TestRoundRecordKeepsTheHeadsRecordOnAReReview(t *testing.T) {
	rec := &RoundRecord{Head: shaA, Later: true, Blockers: []RoundBlocker{{ID: "a.go:correctness", Class: RoundLate}}}
	e := &Engine{}
	in := &inputs{priorHead: shaA, prior: State{Rounds: rec}}
	if got := e.roundRecord(context.Background(), nil, github.PullRequest{HeadSHA: shaA}, in, &Assessment{}, slog.Default()); got != rec {
		t.Fatalf("record = %+v, want the head's own record", got)
	}
	in.prior.Rounds = &RoundRecord{Head: strings.Repeat("9", 40)}
	if got := e.roundRecord(context.Background(), nil, github.PullRequest{HeadSHA: shaA}, in, &Assessment{}, slog.Default()); got != nil {
		t.Fatalf("record = %+v, want none: the prior record is another head's", got)
	}
}

// TestRoundRecordChangesNoVerdict shows that the record is observe only: it
// leaves the assessment as it was, and the state drops it before any
// finding when the state is too large.
func TestRoundRecordChangesNoVerdict(t *testing.T) {
	a := &Assessment{
		Conclusion: ConclusionFailure,
		Blocking: []Blocked{
			{Finding: Finding{ID: "a.go:correctness", Severity: SeverityHigh, Path: "a.go", Line: 3}},
			{Finding: Finding{ID: "b.go:" + HumanGateID, Severity: SeverityHigh}},
		},
		Withdrawn: []Blocked{{Finding: Finding{ID: "w.go:correctness"}}},
		Accepted:  []Blocked{{Finding: Finding{ID: "d.go:correctness"}, Decision: &DecisionStamp{ID: 7}}},
		Earlier:   []Cleared{{ID: "r.go:correctness", Status: StatusFixed}},
	}
	before, _ := json.Marshal(a)
	in := &inputs{
		priorHead: strings.Repeat("1", 40), compared: true,
		since: &github.CommitComparison{Status: "ahead", Files: []github.PullRequestFile{{Path: "a.go", Status: "modified"}}},
		prior: State{Round: 1, Blocking: []Finding{{ID: "p.go:correctness"}}},
	}
	rec := (&Engine{}).roundRecord(context.Background(), nil, github.PullRequest{HeadSHA: shaA}, in, a, slog.Default())
	if after, _ := json.Marshal(a); string(after) != string(before) {
		t.Fatalf("roundRecord changed the assessment:\n%s\n%s", before, after)
	}
	want := &RoundRecord{
		Head: shaA, FirstHead: in.priorHead, Later: true,
		Blockers:  []RoundBlocker{{ID: "a.go:correctness", Class: RoundNew}},
		Withdrawn: []string{"w.go:correctness"}, Decided: []string{"d.go:correctness"},
	}
	if got, _ := json.Marshal(rec); string(got) != mustJSON(t, want) {
		t.Fatalf("record = %s, want %s", got, mustJSON(t, want))
	}

	st := State{Blocking: []Finding{{ID: "a.go:correctness", Severity: SeverityHigh, Title: "t"}}, Rounds: &RoundRecord{Head: shaA}}
	for i := 0; i < maxRoundEntries; i++ {
		st.Rounds.Blockers = append(st.Rounds.Blockers, RoundBlocker{ID: strings.Repeat("x", maxState/maxRoundEntries), Class: RoundLate})
	}
	got, _ := LoadState(encodeState(st))
	if got.Rounds != nil || len(got.Blocking) != 1 || got.Blocking[0].Title != "t" || got.Incomplete {
		t.Fatalf("an oversized record must go first: %+v", got)
	}
}

// TestEncodeStateDropsTheRoundRecordBeforeTheFidelityRecord: a state too
// large with both observe-only records drops the round record first and
// keeps the fidelity record when the state then fits.
func TestEncodeStateDropsTheRoundRecordBeforeTheFidelityRecord(t *testing.T) {
	st := State{
		Blocking: []Finding{{ID: "a.go:correctness", Severity: SeverityHigh, Title: "t"}},
		Fidelity: &FidelityObservation{Status: FidelityDeltas, Deltas: []FidelityRef{{Kind: DeltaInvariantChanged, File: "specs/a.tla"}}},
		Rounds:   &RoundRecord{Head: shaA},
	}
	for i := 0; i < maxRoundEntries; i++ {
		st.Rounds.Blockers = append(st.Rounds.Blockers, RoundBlocker{ID: strings.Repeat("x", maxState/maxRoundEntries), Class: RoundLate})
	}
	got, _ := LoadState(encodeState(st))
	if got.Rounds != nil {
		t.Fatal("the oversized round record was kept")
	}
	if got.Fidelity == nil || len(got.Fidelity.Deltas) != 1 || got.Incomplete || len(got.Blocking) != 1 {
		t.Fatalf("the fidelity record or a finding was dropped with the round record: %+v", got)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestGoalFlipsCountsOnlyMetAndNotMet(t *testing.T) {
	before := &GoalCheck{Overall: goalMet, Criteria: []GoalVerdict{{1, goalMet}, {2, goalNotMet}, {3, goalUnclear}}}
	after := &GoalCheck{Overall: goalNotMet, Criteria: []GoalVerdict{{1, goalMet}, {2, goalMet}, {3, goalNotMet}}}
	if n := goalFlips(before, after); n != 2 {
		t.Fatalf("flips = %d, want 2 (overall and criterion 2)", n)
	}
	if n := goalFlips(nil, after); n != 0 {
		t.Fatalf("flips without a previous answer = %d", n)
	}
}

// TestReviewsRecordTheClassOfEachLaterBlocker runs three heads through the
// engine and reads the record from each check's state. The verdicts are the
// ones the reviews give without the record.
func TestReviewsRecordTheClassOfEachLaterBlocker(t *testing.T) {
	h := newHarness(t)
	addPR7(h)
	e, ctx, _ := h.start()
	round := func(sha string, v any) (*fakeCheck, *RoundRecord) {
		t.Helper()
		if sha != shaA {
			h.gh.push(7, sha)
		}
		h.k.finish(runReview(t, h, e, ctx, 7, sha), kagent.StateCompleted, report(t, v))
		eventually(t, "the check on "+sha, func() bool { return h.gh.check(sha).Status == "completed" })
		eventually(t, "the review slot to free", func() bool { return testutil.ToFloat64(h.m.InFlight) == 0 })
		c := h.gh.check(sha)
		st, _ := LoadState(c.Text)
		return c, st.Rounds
	}
	first, rec := round(shaA, map[string]any{"summary": "s", "findings": []any{
		map[string]any{"id": "a.go:correctness", "severity": "high", "path": "a.go", "line": 1, "title": "Stale draft wins"},
	}})
	if first.Conclusion != ConclusionFailure || rec == nil || rec.Later || rec.FirstHead != shaA || len(rec.Blockers) != 0 {
		t.Fatalf("first head: %s, record %+v", first.Conclusion, rec)
	}

	shaB := strings.Repeat("b", 40)
	second, rec := round(shaB, map[string]any{"summary": "s", "findings": []any{
		map[string]any{"id": "a.go:correctness", "severity": "high", "path": "a.go", "line": 1, "title": "Stale draft wins"},
		map[string]any{"id": "interdiff-bbbb.go:validation", "severity": "high", "path": "interdiff-bbbb.go", "title": "No regression test"},
		map[string]any{"id": "c.go:security", "severity": "critical", "path": "c.go", "title": "Token logged"},
	}})
	if second.Conclusion != ConclusionFailure || second.Title != "3 blocking findings (1 critical, 2 high)" {
		t.Fatalf("second = %s: %s", second.Conclusion, second.Title)
	}
	classes := func(r *RoundRecord) map[string]string {
		out := map[string]string{}
		if r != nil {
			for _, b := range r.Blockers {
				out[b.ID] = b.Class
			}
		}
		return out
	}
	if got := classes(rec); !rec.Later || rec.FirstHead != shaA || got["a.go:correctness"] != RoundPersistent ||
		got["interdiff-bbbb.go:validation"] != RoundNew || got["c.go:security"] != RoundLate || len(got) != 3 {
		t.Fatalf("second record = %+v", rec)
	}

	// Since H1 the PR changed d.go, which the head before this one changed.
	shaC := strings.Repeat("c", 40)
	h.gh.mu.Lock()
	if h.gh.compares == nil {
		h.gh.compares = map[string]map[string]any{}
	}
	h.gh.compares[shaA+"..."+shaC] = map[string]any{"status": "ahead", "files": []github.PullRequestFile{
		{Path: "d.go", Status: "modified", Additions: 1}, {Path: "interdiff-cccc.go", Status: "modified", Additions: 1},
	}}
	h.gh.mu.Unlock()
	third, rec := round(shaC, map[string]any{"summary": "s", "findings": []any{
		map[string]any{"id": "d.go:security", "severity": "critical", "path": "d.go", "title": "Key in a log line"},
		map[string]any{"id": "e.go:security", "severity": "critical", "path": "e.go", "title": "Key in a URL"},
	}, "previous": []any{
		map[string]any{"id": "a.go:correctness", "status": "fixed", "note": "Fixed."},
		map[string]any{"id": "interdiff-bbbb.go:validation", "status": "fixed", "note": "Test added."},
		map[string]any{"id": "c.go:security", "status": "fixed", "note": "Removed."},
	}})
	if third.Conclusion != ConclusionFailure || third.Title != "2 blocking findings (2 critical)" {
		t.Fatalf("third = %s: %s", third.Conclusion, third.Title)
	}
	if got := classes(rec); got["d.go:security"] != RoundMissed || got["e.go:security"] != RoundLate || len(got) != 2 {
		t.Fatalf("third record = %+v", rec)
	}
}
