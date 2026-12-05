// invariant: HOME-175-1
// invariant: FACT-633
package review

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
)

// Blocked is a finding that blocks the check, or a justified medium that no
// longer does.
type Blocked struct {
	Finding
	// Carried marks a previous round's finding the agent did not report
	// again; Repeated one it reported again.
	Carried  bool
	Repeated bool
	// Note is the agent's note on a previous finding.
	Note string
	// Decision is Joe's comment that justified an accepted finding.
	Decision *DecisionStamp
	// Reason says why a previous finding still blocks.
	Reason string
}

// Assessment is the service's deterministic reading of a report against the
// previous round's blocking findings.
type Assessment struct {
	Conclusion string
	// Incomplete carries missing prior history independently of the model's
	// account of the findings that could be recovered.
	Incomplete bool
	// Overflow carries an earlier review's overflowed checkpoint: its own
	// findings were dropped, so no approval may end Incomplete until a
	// replay restores them.
	Overflow bool
	// TaskID retains the original report for bounded history recovery.
	TaskID string
	// IssueDigest binds the assessment to the service's evidence snapshot.
	IssueDigest string
	// Goal keeps the validated goal answer in the same bounded state.
	Goal *GoalCheck
	// GoalKey identifies the issue even when its goal answer is unavailable.
	GoalKey string
	// Gated are the agent's human-gate findings, at any severity; they block
	// or clear with the head's human gate and never count as low.
	Gated    []Finding
	Blocking []Blocked
	Accepted []Blocked
	Fixed    []Finding
	// Withdrawn are previous findings the agent withdrew as mistaken.
	Withdrawn []Blocked
	// Approved are human-gate findings Approver cleared on this head.
	Approved []Finding
	Approver string
	Optional []Finding
	// Advisories are the reviewer's "yes" answers to the HOME-349 invariant
	// scope question. They are notices, not findings, so they never count
	// against MaxLow or the conclusion, and each one is listed.
	Advisories []InvariantScopeAnswer
	// Deferred are low findings worth a follow-up, including those Scope
	// lowered, which MaxLow never drops.
	Deferred []Finding
	// DroppedLow counts low findings past MaxLow.
	DroppedLow int
	ExtraLow   []Finding
	// Earlier is what earlier heads' reviews cleared; the State carries it
	// on with this review's (clearedOf).
	Earlier []Cleared
	// Carried are the previous head's decisions that still hold.
	Carried []DecisionStamp
	// EarlierPartial carries an incomplete cleared record forward.
	EarlierPartial bool
	// Later marks a review of a later head of the PR, whose new blocking
	// findings each name the change that caused them (REVIEW.md "Later
	// heads").
	Later bool
}

// withdrawn reports a note withdrawing a previous finding.
func withdrawn(note string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(note)), "withdrawn")
}

// Decisions are Joe's comments on one PR: the trusted comments by a
// `humanApprovers` login, which are Joe's accounts (REVIEW.md "Joe
// decides"). Only they can justify a high finding, or a medium one whose
// note starts "decision:" (REVIEW.md "Clearing a finding without a fix").
type Decisions struct {
	Repo     string
	Number   int
	Comments []github.Comment
	// Carried are the decisions the previous head's pass relied on
	// (State.Decisions). Each stays while its comment is unchanged; a
	// changed one restores its finding (AssessDecided).
	Carried []DecisionStamp
}

// DecisionStamp is Joe's comment that justified finding Finding, with a
// hash of its text then: an edit or a deletion revokes it. Severity is the
// finding's severity then; a stamp without one is high.
type DecisionStamp struct {
	UpdatedAt string `json:"updated_at,omitempty"`
	Finding   string `json:"finding,omitempty"`
	ID        int64  `json:"id"`
	Hash      string `json:"hash"`
	Severity  string `json:"severity,omitempty"`
}

// severity is the severity a revoked decision restores its finding at.
func (st DecisionStamp) severity() string {
	if st.Severity == SeverityMedium {
		return SeverityMedium
	}
	return SeverityHigh
}

// decisionNote reports a note that claims Joe's decision.
func decisionNote(note string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(note)), "decision:")
}

func bodyHash(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

// citedIDs reads same-PR conversation links independently of whether the
// comments still exist. Replay also uses them to identify revoked stamps.
func (d Decisions) citedIDs(note string) []int64 {
	if d.Repo == "" || d.Number <= 0 || !decisionNote(note) {
		return nil
	}
	link := regexp.MustCompile(`(?i)https://github\.com/` + regexp.QuoteMeta(d.Repo) + `/(?:pull|issues)/` +
		strconv.Itoa(d.Number) + `#issuecomment-([1-9][0-9]*)\b`)
	var ids []int64
	for _, m := range link.FindAllStringSubmatch(note, -1) {
		if cid, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			ids = append(ids, cid)
		}
	}
	return ids
}

// decided is Joe's comment that note cites to justify finding id at
// severity, or nil. The note starts "decision:" and links the comment on
// this PR (https://github.com/<repo>/pull/<n>#issuecomment-<id>, or
// /issues/), and the comment's text names id. The agent's note alone grants
// nothing.
func (d Decisions) decided(note, id, severity string) *DecisionStamp {
	if strings.TrimSpace(id) == "" {
		return nil
	}
	for _, cid := range d.citedIDs(note) {
		for _, c := range d.Comments {
			if c.UpdatedAt != "" && c.ID == cid && namesID(c.Body, id) {
				return &DecisionStamp{Finding: id, ID: cid, UpdatedAt: c.UpdatedAt, Hash: bodyHash(c.Body), Severity: severity}
			}
		}
	}
	return nil
}

// verified upgrades a hash-only checkpoint when GitHub still reports the
// comment's creation version. A matching body alone could be an edit-and-restore.
func (d Decisions) verified(st DecisionStamp) (DecisionStamp, bool) {
	for _, c := range d.Comments {
		if st.ID <= 0 || c.ID != st.ID || c.UpdatedAt == "" || bodyHash(c.Body) != st.Hash {
			continue
		}
		if st.UpdatedAt == c.UpdatedAt || (st.UpdatedAt == "" && c.CreatedAt == c.UpdatedAt) {
			st.UpdatedAt = c.UpdatedAt
			return st, true
		}
	}
	return st, false
}

func (d Decisions) holds(st DecisionStamp) bool {
	_, ok := d.verified(st)
	return ok
}

// Hold reports that every decision a review relied on still holds.
func (d Decisions) Hold(stamps []DecisionStamp) bool {
	for _, st := range stamps {
		if !d.holds(st) {
			return false
		}
	}
	return true
}

// Revalidate keeps each cleared finding's decision only while Joe's comment
// is unchanged: an edited or deleted comment grants nothing.
func (d Decisions) Revalidate(cleared []Cleared) []Cleared {
	out := slices.Clone(cleared)
	for i := range out {
		if out[i].Decision != nil {
			st, ok := d.verified(*out[i].Decision)
			if ok {
				out[i].Decision = &st
			} else {
				out[i].Decision = nil
			}
		}
	}
	return out
}

// namesID reports text that names the finding id as a whole word: the
// characters around it cannot continue an ID, so `a.go:x` does not name
// `a.go:x-y`. A full stop after it ends a sentence.
func namesID(text, id string) bool {
	text, id = strings.ToLower(text), strings.ToLower(strings.TrimSpace(id))
	idChar := func(r byte) bool {
		return r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || strings.IndexByte("-_:#/", r) >= 0
	}
	for from := 0; from <= len(text)-len(id); {
		i := strings.Index(text[from:], id)
		if i < 0 {
			return false
		}
		start, end := from+i, from+i+len(id)
		before := start == 0 || !(idChar(text[start-1]) || text[start-1] == '.')
		after := end == len(text) || !idChar(text[end]) && (text[end] != '.' || end+1 == len(text) || !idChar(text[end+1]))
		if before && after {
			return true
		}
		from = start + 1
	}
	return false
}

// decisions are Joe's comments that this head's pass relies on, once each:
// those its accepted findings cite, those that keep earlier heads' findings
// cleared (Earlier, already revalidated), and the previous head's that still
// hold (Carried), which the bounded cleared record may have lost.
func (a Assessment) decisions() []DecisionStamp {
	var out []DecisionStamp
	add := func(d *DecisionStamp) {
		if d != nil && !slices.Contains(out, *d) {
			out = append(out, *d)
		}
	}
	for _, b := range a.Accepted {
		add(b.Decision)
	}
	for _, c := range a.Earlier {
		if slices.ContainsFunc(a.Fixed, func(f Finding) bool { return f.ID == c.ID }) {
			continue
		}
		add(c.Decision)
	}
	for i := range a.Carried {
		add(&a.Carried[i])
	}
	return out
}

// MaxLow is how many low findings a check run lists.
const MaxLow = 5

// Assess decides a review: success only when no critical, high or medium
// finding blocks. Human-gate findings are set apart first, whatever their
// severity. A previous blocking finding is resolved when the agent reports
// it fixed, or marks it justified with a note starting "withdrawn" (any
// severity: the finding was wrong). One whose severity on this head is
// medium is also accepted when justified with any note, and one whose
// severity is high when the note cites Joe's comment that names it
// (Decisions.decided). A medium one whose note starts "decision:" needs
// such a comment too, so that an edit or a deletion of it revokes the
// decision. Anything else (open, unaccounted for, a justified critical, a
// justified high or a "decision:" medium without such a comment, a
// justification without a note) still blocks. A previous
// finding reported again keeps the higher of its two severities unless it
// is marked fixed or withdrawn, or the service renders it as an advisory
// criterion finding of a docs, test or spike head (HOME-1127). A previous human-gate finding that is not
// fixed or withdrawn is a human-gate finding of this head too: only a
// person's approval of this head clears it.
func Assess(r *Report, prior []Finding) Assessment {
	return AssessDecided(r, prior, Decisions{})
}

// AssessDecided is Assess with Joe's comments on the PR, which can justify a
// high or a medium finding.
func AssessDecided(r *Report, prior []Finding, d Decisions) Assessment {
	var a Assessment
	status := map[string]Previous{}
	for _, p := range r.Previous {
		if _, ok := status[p.ID]; !ok && p.ID != "" {
			status[p.ID] = p
		}
	}
	priorByID := map[string]Finding{}
	for _, p := range prior {
		priorByID[p.ID] = p
	}
	reauthorizeAfter := map[string]int64{}
	unverifiable := map[string]bool{}
	for _, p := range prior {
		reauthorizeAfter[p.ID] = p.ReauthorizeAfter
		unverifiable[p.ID] = p.ReauthorizeAfter > 0
	}
	// A carried decision whose comment changed cannot clear its finding
	// again: hash-only and versioned stamps alike need a newer comment.
	for _, st := range d.Carried {
		if !d.holds(st) {
			reauthorizeAfter[st.Finding] = max(reauthorizeAfter[st.Finding], st.ID)
			unverifiable[st.Finding] = unverifiable[st.Finding] || st.UpdatedAt == ""
		}
	}
	// justified judges a justification by the finding's severity on this
	// head, so a medium one raised to high needs Joe's decision. A note
	// that claims Joe's decision is checked and stamped at any severity.
	justified := func(id, severity string) (string, *DecisionStamp, bool) {
		p, wasPrior := priorByID[id]
		s, ok := status[id]
		note := strings.TrimSpace(s.Note)
		if !wasPrior || !ok || s.Status != StatusJustified || note == "" || isGate(p) ||
			(severity != SeverityMedium && severity != SeverityHigh) {
			return note, nil, false
		}
		if severity == SeverityMedium && !decisionNote(note) && reauthorizeAfter[id] == 0 {
			return note, nil, !exposureFinding(p)
		}
		st := d.decided(note, id, severity)
		return note, st, st != nil && st.ID > reauthorizeAfter[id]
	}
	cleared := func(id string) bool {
		s, ok := status[id]
		return ok && (s.Status == StatusFixed || (s.Status == StatusJustified && withdrawn(s.Note)))
	}
	reason := map[string]string{}
	repeated := func(f Finding) Blocked {
		_, was := priorByID[f.ID]
		return Blocked{Finding: f, Repeated: was, Note: strings.TrimSpace(status[f.ID].Note), Reason: reason[f.ID]}
	}
	// The previous head's decisions: one that holds stays relied on, even
	// when the bounded cleared record lost its finding. One whose comment
	// changed is revoked, and its finding blocks again at the highest
	// severity it was decided at.
	revoked := map[string]string{}
	for _, st := range d.Carried {
		verified, holds := d.verified(st)
		switch {
		case status[st.Finding].Status == StatusFixed && !slices.ContainsFunc(r.Findings, func(f Finding) bool { return f.ID == st.Finding }):
			if _, was := priorByID[st.Finding]; !was {
				a.Fixed = append(a.Fixed, Finding{ID: st.Finding, Severity: st.severity()})
			}
		case holds:
			a.Carried = append(a.Carried, verified)
		case st.Finding != "":
			if cur, ok := revoked[st.Finding]; !ok || rank(st.severity()) < rank(cur) {
				revoked[st.Finding] = st.severity()
			}
		}
	}
	current := map[string]bool{}
	low := 0
	for _, f := range r.Findings {
		if p, was := priorByID[f.ID]; was && f.Verdict != goalLive && f.Verdict != goalOwned && !f.Advisory && !cleared(f.ID) && rank(p.Severity) < rank(f.Severity) {
			reason[f.ID] = fmt.Sprintf("reported again as %s; it keeps its earlier severity", f.Severity)
			f.Severity = p.Severity
		}
		if isGate(f) {
			current[f.ID] = true
			a.Gated = append(a.Gated, f)
			continue
		}
		current[f.ID] = true
		if sev, ok := revoked[f.ID]; ok && rank(f.Severity) > rank(sev) {
			reason[f.ID] = fmt.Sprintf("reported again as %s after %s; it stays %s", f.Severity, blockDecisionChanged, sev)
			f.Severity, f.Lowered = sev, ""
		}
		switch {
		case exposureFinding(f) && r.acknowledged[f.ID] == f.Title && f.Title != "":
			a.Accepted = append(a.Accepted, Blocked{Finding: f, Repeated: priorByID[f.ID].ID != "", Note: "Trusted issue evidence acknowledges this exposure."})
		case f.Severity == SeverityLow && (f.Lowered != "" || f.Verdict == goalOwned):
			a.Deferred = append(a.Deferred, f)
		case f.Severity == SeverityLow:
			if low++; low > MaxLow {
				a.DroppedLow++
				a.ExtraLow = append(a.ExtraLow, f)
			} else if f.Defer {
				a.Deferred = append(a.Deferred, f)
			} else {
				a.Optional = append(a.Optional, f)
			}
		case f.Severity == SeverityMedium || f.Severity == SeverityHigh:
			if note, cid, ok := justified(f.ID, f.Severity); ok {
				a.Accepted = append(a.Accepted, Blocked{Finding: f, Repeated: true, Note: note, Decision: cid})
			} else {
				a.Blocking = append(a.Blocking, repeated(f))
			}
		default:
			a.Blocking = append(a.Blocking, repeated(f))
		}
	}
	for _, p := range prior {
		s, ok := status[p.ID]
		note := strings.TrimSpace(s.Note)
		if isGate(p) {
			switch {
			case current[p.ID]:
				// Reported again and set apart above.
			case ok && s.Status == StatusFixed:
				a.Fixed = append(a.Fixed, p)
			case ok && s.Status == StatusJustified && withdrawn(note):
				a.Withdrawn = append(a.Withdrawn, Blocked{Finding: p, Carried: true, Note: note})
			default:
				a.Gated = append(a.Gated, p)
			}
			continue
		}
		if current[p.ID] {
			// Reported again and judged above; a withdrawal is still recorded.
			if ok && s.Status == StatusJustified && withdrawn(note) {
				a.Withdrawn = append(a.Withdrawn, Blocked{Finding: p, Note: note})
			}
			continue
		}
		if ok && s.Status == StatusJustified && withdrawn(note) {
			a.Withdrawn = append(a.Withdrawn, Blocked{Finding: p, Carried: true, Note: note})
			continue
		}
		if _, cid, accepted := justified(p.ID, p.Severity); accepted {
			a.Accepted = append(a.Accepted, Blocked{Finding: p, Carried: true, Note: note, Decision: cid})
			continue
		}
		b := Blocked{Finding: p, Carried: true, Note: note}
		switch {
		case !ok:
			b.Reason = blockUnaccounted
		case s.Status == StatusFixed:
			a.Fixed = append(a.Fixed, p)
			continue
		case s.Status == StatusJustified && p.Severity == SeverityHigh:
			b.Reason = "justified, but a high finding needs a note starting \"decision:\" that links Joe's comment naming it"
		case s.Status == StatusJustified && p.Severity != SeverityMedium:
			b.Reason = "justified, but only a medium or a decided high finding can be justified"
		case s.Status == StatusJustified && decisionNote(note):
			b.Reason = "justified as Joe's decision, but the note does not link Joe's comment on this PR naming it"
		case s.Status == StatusJustified:
			b.Reason = "justified without a note"
		default:
			b.Reason = "still open"
		}
		a.Blocking = append(a.Blocking, b)
	}
	// A revoked decision restores its finding as blocking, unless this
	// review reports it (at the decided severity at least, above) or
	// accounts for it.
	for _, st := range d.Carried {
		sev := revoked[st.Finding]
		if sev == "" || current[st.Finding] {
			continue
		}
		if _, was := priorByID[st.Finding]; was {
			continue
		}
		revoked[st.Finding] = "" // Once, for several stamps of one finding.
		a.Blocking = append(a.Blocking, Blocked{
			Finding: Finding{
				ID: st.Finding, Severity: sev, Title: "Joe's decision on this finding was edited or deleted",
				Detail: "An earlier head passed on Joe's decision for this finding. Its comment has changed, so the finding blocks until it is fixed or decided again.",
			},
			Carried: true, Reason: blockDecisionChanged,
		})
	}
	for i := range a.Blocking {
		if cutoff := reauthorizeAfter[a.Blocking[i].ID]; cutoff > 0 {
			a.Blocking[i].ReauthorizeAfter = cutoff
			if unverifiable[a.Blocking[i].ID] {
				a.Blocking[i].Reason = "the original comment version cannot be verified; fix the finding or link a new decision comment from Joe"
			}
		}
	}
	sortBlocked(a.Blocking)
	a.Conclusion = ConclusionSuccess
	if len(a.Blocking) > 0 {
		a.Conclusion = ConclusionFailure
	}
	for _, answer := range r.InvariantScopes {
		if answer.Uncovered {
			a.Advisories = append(a.Advisories, answer)
		}
	}
	return a
}

// Reasons that keep a previous finding blocking at the review-round cap: the
// report did not account for it, or Joe's decision on it changed.
const (
	blockUnaccounted     = "not accounted for"
	blockDecisionChanged = "Joe's decision changed"
)

// AtCap defers the open medium findings of a factory PR at the connector's
// review-round cap to follow-ups, so they no longer block ([Joe's decision],
// HOME-756). Critical and high findings, the human gate, a previous finding
// the report did not account for, and a finding whose decision Joe changed
// keep blocking. stateOf keeps the deferred findings (State.Capped), so the
// next head must still account for them, and the merge files them.
//
// invariant: HOME-756-2
//
// [Joe's decision]: https://factory-plan.jomcgi.dev/factory/issue/HOME-756#comment-10150
func (a *Assessment) AtCap() {
	var keep []Blocked
	for _, b := range a.Blocking {
		if isGate(b.Finding) || b.Severity != SeverityMedium || b.Reason == blockUnaccounted || strings.Contains(b.Reason, blockDecisionChanged) {
			keep = append(keep, b)
			continue
		}
		f := b.Finding
		f.Capped = f.Severity
		a.Deferred = append(a.Deferred, f)
	}
	a.Blocking = keep
	a.Conclusion = ConclusionSuccess
	if len(a.Blocking) > 0 {
		a.Conclusion = ConclusionFailure
	}
}
