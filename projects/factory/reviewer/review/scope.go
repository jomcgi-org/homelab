package review

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
)

// Scope is what a later head changed since the previous reviewed head. A new
// finding on code that review covered and this head left alone is high,
// critical or low with defer (REVIEW.md "Later heads"); Scope enforces that
// for the medium findings it can place, down to the changed hunks.
type Scope struct {
	paths map[string]bool
	// hunks are the head-side line ranges each changed file's patch
	// touches, with its context lines. A changed file without an entry has
	// no usable patch (binary, too large, renamed from, or rebased), so
	// every line of it counts as changed.
	hunks map[string][]lineRange
	// Rebased marks a scope read from the PR's own diff before and after a
	// rebase (RebasedScope): the base moved too, so a cause need not name a
	// path the PR changed.
	Rebased bool
}

// lineRange is a head-side line range [from, to].
type lineRange struct{ from, to int }

var hunkHeader = regexp.MustCompile(`(?m)^@@ -[0-9]+(?:,[0-9]+)? \+([0-9]+)(?:,([0-9]+))? @@`)

// patchHunks reads the head-side line ranges of a unified diff's hunks, or
// nil when the patch is empty or has no hunk header.
func patchHunks(patch string) []lineRange {
	var out []lineRange
	for _, m := range hunkHeader.FindAllStringSubmatch(patch, -1) {
		from, err := strconv.Atoi(m[1])
		if err != nil {
			return nil
		}
		n := 1
		if m[2] != "" {
			if n, err = strconv.Atoi(m[2]); err != nil {
				return nil
			}
		}
		// A pure deletion (n == 0) changes the lines around where it was.
		out = append(out, lineRange{from: max(from, 1), to: max(from+n-1, from)})
	}
	return out
}

// invariant: FACT-REVIEW-1

// LaterScope is the scope of a head reviewed after since, or nil when there
// is none to enforce: a first review, or an interdiff that is missing,
// truncated or spans a rebase (RebasedScope covers a rebase).
func LaterScope(since string, d *github.CommitComparison) *Scope {
	// An answer with no file list at all, unlike an empty one, shows nothing.
	if since == "" || d == nil || d.Status != "ahead" || d.Truncated || d.Files == nil {
		return nil
	}
	s := &Scope{paths: map[string]bool{}, hunks: map[string][]lineRange{}}
	for _, f := range d.Files {
		if f.Path == "" || f.Status == "" || (f.Status == "renamed" && f.PreviousPath == "") {
			return nil
		}
		s.add(f.Path, patchHunks(f.Patch))
		if f.PreviousPath != "" {
			s.add(f.PreviousPath, nil)
		}
	}
	return s
}

// RebasedScope is the scope of a head reviewed after since when the PR was
// rebased in between: the files whose own diff against the base differs
// between before (since's diff against the base) and after (the head's),
// each changed throughout. It is nil when either list is missing or
// truncated, so the whole change is reviewed again.
func RebasedScope(since string, before, after []github.PullRequestFile, complete bool) *Scope {
	if since == "" || !complete || before == nil || after == nil {
		return nil
	}
	old := map[string]github.PullRequestFile{}
	for _, f := range before {
		old[f.Path] = f
	}
	s := &Scope{paths: map[string]bool{}, hunks: map[string][]lineRange{}, Rebased: true}
	for _, f := range after {
		o, ok := old[f.Path]
		delete(old, f.Path)
		if ok && f.Patch != "" && o.Status == f.Status && o.PreviousPath == f.PreviousPath && samePatch(o.Patch, f.Patch) {
			continue
		}
		s.add(f.Path, nil)
		if f.PreviousPath != "" {
			s.add(f.PreviousPath, nil)
		}
	}
	for p := range old { // A file the PR no longer changes.
		s.add(p, nil)
	}
	return s
}

// samePatch reports two diffs of one file that make the same change, though
// a rebase may have moved their hunks' line numbers.
func samePatch(a, b string) bool {
	strip := func(p string) string { return hunkHeader.ReplaceAllString(p, "@@") }
	return strip(a) == strip(b)
}

func (s *Scope) add(p string, hunks []lineRange) {
	if p = cleanPath(p); p == "" {
		return
	}
	if s.paths[p] {
		delete(s.hunks, p) // Two entries for one path: count it changed throughout.
		return
	}
	s.paths[p] = true
	if hunks != nil {
		s.hunks[p] = hunks
	}
}

// Paths are the changed paths, sorted.
func (s *Scope) Paths() []string {
	if s == nil {
		return nil
	}
	out := make([]string, 0, len(s.paths))
	for p := range s.paths {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// touched reports a finding's place that a change since the previous head
// touched: a line inside a changed hunk of its file, or any place in a
// changed file the service cannot narrow (no line, or no usable patch).
func (s *Scope) touched(p string, line int) bool {
	p = cleanPath(p)
	if p == "" || !s.paths[p] {
		return false
	}
	hunks, ok := s.hunks[p]
	if !ok || line <= 0 {
		return true
	}
	return slices.ContainsFunc(hunks, func(h lineRange) bool { return line >= h.from && line <= h.to })
}

// explains reports a cause that names a path changed since the previous
// head, as a whole word, so the claim points at a change the service can
// see. After a rebase the base moved too, so any stated cause counts.
func (s *Scope) explains(cause string) bool {
	cause = strings.TrimSpace(cause)
	if cause == "" {
		return false
	}
	if s.Rebased {
		return true
	}
	for p := range s.paths {
		if namesPath(cause, p) {
			return true
		}
	}
	return false
}

// namesPath reports text that names path p, or its file name when that is
// unique enough to point at it (it has an extension), as a whole word.
func namesPath(text, p string) bool {
	if namesID(text, p) {
		return true
	}
	base := p[strings.LastIndex(p, "/")+1:]
	return strings.Contains(base, ".") && namesID(text, base)
}

// Lower returns r with each new medium finding lowered to a deferred low
// one when it sits on code an earlier review covered and this head left
// alone: outside every changed hunk, or in an unchanged file. Such a
// finding keeps its severity only when its cause names a change since the
// previous head that introduced or exposed it, such as a caller broken by
// a changed function, and the agent does not mark it earlier. High and
// critical findings, human-gate findings, the previous round's IDs, IDs an
// earlier review recorded as fixed (a regression), findings without a path or positive line number
// and findings under any rule but lowerableRules keep their severity, so
// neither a missing cause nor a regression missed on an intervening head
// lowers a serious one. A nil Scope lowers nothing.
func (s *Scope) Lower(r *Report, prior []Finding, cleared []Cleared) *Report {
	if s == nil {
		return r
	}
	known := map[string]bool{}
	for _, p := range prior {
		known[p.ID] = true
	}
	for _, c := range cleared {
		if c.Status == StatusFixed {
			known[c.ID] = true
		}
	}
	out := *r
	out.Findings = slices.Clone(r.Findings)
	for i := range out.Findings {
		f := &out.Findings[i]
		if f.Severity != SeverityMedium || isGate(*f) || known[f.ID] ||
			f.Line <= 0 || strings.TrimSpace(f.Path) == "" || !lowerable(*f) || s.touched(f.Path, f.Line) {
			continue
		}
		if !f.Earlier && s.explains(f.Cause) {
			continue
		}
		f.Lowered, f.Severity, f.Defer = f.Severity, SeverityLow, true
	}
	return &out
}

// lowerableRules are the root contract rules whose late findings Lower may
// lower. Any other rule keeps its severity: a scoped rule sets its own, and
// unverified, unreviewed, review-injection, gate and human-gate findings are
// about the review or its gate, not a place in earlier-reviewed code.
var lowerableRules = []string{"correctness", "security", "boundary", "reachability", "validation", "rollout", "goal"}

// lowerable reports a finding whose rule, the first segment after its path,
// is in lowerableRules.
func lowerable(f Finding) bool {
	segs := ruleSegments(f.ID)
	return len(segs) > 0 && slices.Contains(lowerableRules, ruleName(segs[0]))
}

func sortBlocked(bs []Blocked) {
	// Stable insertion sort by severity keeps the agent's order within one.
	for i := 1; i < len(bs); i++ {
		for j := i; j > 0 && rank(bs[j].Severity) < rank(bs[j-1].Severity); j-- {
			bs[j], bs[j-1] = bs[j-1], bs[j]
		}
	}
}
