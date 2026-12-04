package review

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
)

// Round classes (HOME-1519). Each blocking finding on a later head gets one
// class, which says why the PR needed another round. The TLA+ model
// ../specs/review_rounds.tla checks the rules; roundFacts.class implements
// its Guard.
const (
	// RoundPersistent: the previous reviewed head blocked on the same
	// identity, and the coder did not clear it.
	RoundPersistent = "persistent"
	// RoundReopened: an earlier head's review cleared the identity, and it
	// blocks again.
	RoundReopened = "reopened"
	// RoundNew: the finding's anchor changed since the previous reviewed
	// head, or its cause names a path that changed since then (such as a
	// caller broken by a changed function), so the change introduced it.
	RoundNew = "new"
	// RoundLate: the anchor did not change since the first reviewed head
	// (H1), and no rebase came after H1. The review of H1 missed it.
	RoundLate = "late"
	// RoundMissed: the anchor did not change since the previous reviewed
	// head, but it changed after H1, or a rebase came after H1. The review
	// of an intermediate head missed it.
	RoundMissed = "missed"
	// RoundRebase: the head is a rebase or a merge of the base branch.
	RoundRebase = "rebase"
	// RoundUnknown: the history is incomplete, as when the previous state
	// or a diff is unreadable. It never enters a rate.
	RoundUnknown = "unknown"
)

// maxRoundEntries bounds each list of a RoundRecord.
const maxRoundEntries = 50

// RoundRecord is the observe-only record of one reviewed head's extra-round
// causes (HOME-1519). The connector copies it from the check run into
// factory-db for the delivery-metrics snapshot. Nothing in the reviewer
// reads it to decide a verdict, a finding or a severity.
type RoundRecord struct {
	Head string `json:"head"`
	// FirstHead is the first reviewed head (H1), and FirstDigest the issue
	// evidence digest it was reviewed against. Empty when unknown.
	FirstHead   string `json:"first_head,omitempty"`
	FirstDigest string `json:"first_digest,omitempty"`
	// Later marks a head after H1. Only a later head has Blockers.
	Later bool `json:"later,omitempty"`
	// Rebase marks a head that is a rebase or merge of the base branch.
	Rebase   bool           `json:"rebase,omitempty"`
	Blockers []RoundBlocker `json:"blockers,omitempty"`
	// Withdrawn are the identities this review withdrew as mistaken, and
	// Decided the ones Joe's decision comment cleared.
	Withdrawn []string `json:"withdrawn,omitempty"`
	Decided   []string `json:"decided,omitempty"`
	// GoalFlips counts goal verdicts that moved between met and not_met with
	// no change to the diff or the issue since the previous reviewed head.
	GoalFlips int `json:"goal_flips,omitempty"`
	// Partial marks a list cut at maxRoundEntries.
	Partial bool `json:"partial,omitempty"`
}

// RoundBlocker is one blocking finding's class.
type RoundBlocker struct {
	ID    string `json:"id"`
	Class string `json:"class"`
	Goal  bool   `json:"goal,omitempty"`
}

// roundFacts is what the review knows about a later head's history.
type roundFacts struct {
	// history is false when the previous state is missing or incomplete.
	history bool
	// clearedComplete is false when the cleared record lost entries, so a
	// reopened finding can look like a new one.
	clearedComplete bool
	prior, cleared  map[string]bool
	rebase          bool
	// scope is the change since the previous reviewed head; nil when GitHub
	// could not show it.
	scope        *Scope
	issueChanged bool
	// sinceFirst returns the change since H1 and whether the issue changed
	// since H1. A nil scope means that the diff since H1 is unreadable.
	sinceFirst func() (*Scope, bool)
}

// class is the Guard of review_rounds.tla. The switch order makes exactly
// one class apply.
//
// invariant: HOME-1519-1
// invariant: HOME-1519-2
func (f *roundFacts) class(b Finding) string {
	switch {
	case !f.history:
		return RoundUnknown
	case f.prior[b.ID]:
		return RoundPersistent
	case f.cleared[b.ID]:
		return RoundReopened
	case !f.clearedComplete:
		return RoundUnknown
	case f.rebase:
		return RoundRebase
	case f.scope == nil:
		return RoundUnknown
	case anchorTouched(f.scope, b, f.issueChanged):
		return RoundNew
	case !b.Earlier && f.scope.explains(b.Cause):
		// The test Scope.Lower uses: the cause names a changed path. Earlier
		// says the head left the code alone, so it goes to late or missed.
		return RoundNew
	}
	first, changed := f.sinceFirst()
	switch {
	case first == nil:
		return RoundUnknown // The diff since H1 is unreadable.
	case !first.Rebased && !anchorTouched(first, b, changed):
		return RoundLate
	}
	return RoundMissed
}

// anchorTouched reports a change in s to the code finding b points at. A
// goal finding points at the whole diff and the issue. A finding without a
// path points at the whole diff.
func anchorTouched(s *Scope, b Finding, issueChanged bool) bool {
	switch {
	case b.Verdict != "":
		return issueChanged || len(s.paths) > 0
	case cleanPath(b.Path) == "":
		return len(s.paths) > 0
	}
	return s.touched(b.Path, b.Line)
}

// roundScope is the scope since a reviewed head, or nil when GitHub cannot
// show it. A rebase or merge of the base branch gives a scope marked Rebased.
func roundScope(since string, d *github.CommitComparison) *Scope {
	if d == nil {
		return nil
	}
	if d.Status == "diverged" || d.Merged {
		return &Scope{Rebased: true}
	}
	return LaterScope(since, d)
}

// roundRecord builds the head's RoundRecord after its assessment. It reads
// GitHub at most once, for the diff since H1, and only when a finding needs
// it. A re-review of the same head keeps that head's record, so a restart
// or a reattach never counts the head twice.
//
// invariant: HOME-1519-3
func (e *Engine) roundRecord(ctx context.Context, b *Binding, pr github.PullRequest, in *inputs, a *Assessment, l *slog.Logger) *RoundRecord {
	head := pr.HeadSHA
	if in.priorHead == head {
		if r := in.prior.Rounds; r != nil && r.Head == head {
			return r
		}
		return nil
	}
	rec := &RoundRecord{Head: head}
	if in.priorHead == "" && in.priorUnknown == "" && in.prior.Round == 0 {
		rec.FirstHead, rec.FirstDigest = head, a.IssueDigest
		return rec
	}
	rec.Later = true
	switch {
	case in.prior.Round == 1 && in.priorHead != "":
		rec.FirstHead, rec.FirstDigest = in.priorHead, in.prior.IssueDigest
	case in.prior.Rounds != nil:
		rec.FirstHead, rec.FirstDigest = in.prior.Rounds.FirstHead, in.prior.Rounds.FirstDigest
	}
	facts := &roundFacts{
		history:         !in.prior.Incomplete && !in.prior.Overflow && in.priorUnknown == "" && in.priorHead != "",
		clearedComplete: in.prior.ClearedComplete(),
		prior:           map[string]bool{},
		cleared:         map[string]bool{},
		issueChanged:    in.prior.IssueDigest != a.IssueDigest,
	}
	for _, f := range in.prior.Previous() {
		facts.prior[f.ID] = true
	}
	for _, c := range a.Earlier {
		facts.cleared[c.ID] = true
	}
	if in.compared {
		facts.scope = roundScope(in.priorHead, in.since)
	}
	facts.rebase = facts.scope != nil && facts.scope.Rebased
	rec.Rebase = facts.rebase
	var first *Scope
	var firstRead bool
	facts.sinceFirst = func() (*Scope, bool) {
		changed := rec.FirstDigest == "" || rec.FirstDigest != a.IssueDigest
		if rec.FirstHead == in.priorHead {
			return facts.scope, facts.issueChanged
		}
		if !firstRead && rec.FirstHead != "" {
			firstRead = true
			d, err := e.gh.CompareCommits(ctx, b.repo(), rec.FirstHead, head)
			if err != nil && !errors.Is(err, github.ErrNotFound) {
				l.InfoContext(ctx, "round record: the diff since the first reviewed head is unavailable", "first_head", rec.FirstHead, "error", err)
			}
			first = roundScope(rec.FirstHead, d)
		}
		return first, changed
	}
	for _, blk := range a.Blocking {
		if isGate(blk.Finding) || findingKind(blk.Finding) == KindHold {
			continue
		}
		if len(rec.Blockers) == maxRoundEntries {
			rec.Partial = true
			break
		}
		rec.Blockers = append(rec.Blockers, RoundBlocker{ID: clip(blk.ID, maxTitle), Class: facts.class(blk.Finding), Goal: blk.Verdict != ""})
	}
	for _, w := range a.Withdrawn {
		if !isGate(w.Finding) {
			rec.Withdrawn = appendRound(rec, rec.Withdrawn, w.ID)
		}
	}
	for _, acc := range a.Accepted {
		if acc.Decision != nil {
			rec.Decided = appendRound(rec, rec.Decided, acc.ID)
		}
	}
	if facts.history && !facts.rebase && facts.scope != nil && len(facts.scope.paths) == 0 && !facts.issueChanged {
		rec.GoalFlips = goalFlips(in.prior.Goal, a.Goal)
	}
	return rec
}

func appendRound(rec *RoundRecord, list []string, id string) []string {
	if slices.Contains(list, id) {
		return list
	}
	if len(list) == maxRoundEntries {
		rec.Partial = true
		return list
	}
	return append(list, clip(id, maxTitle))
}

// goalFlips counts the verdicts, the overall one and each criterion's, that
// moved between met and not_met from before to after.
func goalFlips(before, after *GoalCheck) int {
	if before == nil || after == nil {
		return 0
	}
	flip := func(a, b string) bool {
		return (a == goalMet && b == goalNotMet) || (a == goalNotMet && b == goalMet)
	}
	n := 0
	if flip(before.Overall, after.Overall) {
		n++
	}
	old := map[int]string{}
	for _, c := range before.Criteria {
		old[c.Criterion] = c.Verdict
	}
	for _, c := range after.Criteria {
		if flip(old[c.Criterion], c.Verdict) {
			n++
		}
	}
	return n
}
