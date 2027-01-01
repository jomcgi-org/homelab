// invariant: HOME-278-1
package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
)

// The rules for a later head (REVIEW.md "Later heads"). The comment of the review
// has the findings that are open, so they also reach a run that starts later.
const (
	// reviewerLogin writes the comment. Another account cannot give findings.
	reviewerLogin = DefaultCheckApp + "[bot]"

	reviewStatePrefix = "<!-- factory-review-v2:state "
	reviewStateSuffix = " -->"

	// maxCommentBytes is the limit of factory-broker and GitHub. The state has two
	// lists of findings, and the text of the comment gets the rest.
	maxCommentBytes      = 65_536
	maxOpenBytes         = 20_000
	maxStoredDetailBytes = 500

	// maxCompareFiles is the number of files that GitHub compares at most.
	maxCompareFiles = 300
)

// headReview is the last completed review of one head.
type headReview struct {
	Head string    `json:"head"`
	Open []Finding `json:"open,omitempty"`
}

// reviewState has the last completed review, and the last one of an earlier head.
// A head that gets a second review needs the same prior findings as before.
type reviewState struct {
	Last   headReview `json:"last"`
	Before headReview `json:"before,omitzero"`
}

// prior is the review that a review of head follows.
func (s reviewState) prior(head string) headReview {
	if s.Last.Head != head {
		return s.Last
	}
	return s.Before
}

// after is the state after a completed review of head.
func (s reviewState) after(head string, findings []Finding, lenses, changedPaths []string) reviewState {
	return reviewState{Last: headReview{Head: head, Open: openFindings(findings, lenses, changedPaths)}, Before: s.prior(head)}
}

func readReviewState(comments []Comment) reviewState {
	for _, c := range comments {
		body := strings.TrimSpace(c.Body)
		if !strings.EqualFold(c.Author, reviewerLogin) || c.Editor != "" && !strings.EqualFold(c.Editor, c.Author) ||
			!strings.HasPrefix(body, reviewCommentMarker) {
			continue
		}
		var s reviewState
		at := strings.LastIndex(body, reviewStatePrefix)
		if at < 0 || json.Unmarshal([]byte(strings.TrimSuffix(body[at+len(reviewStatePrefix):], reviewStateSuffix)), &s) != nil {
			return reviewState{}
		}
		// An older report could use a goal ID. It has no authority over
		// the goal and cannot require the code reviewer to account for it.
		s.Last.Open = slices.DeleteFunc(s.Last.Open, goalFinding)
		s.Before.Open = slices.DeleteFunc(s.Before.Open, goalFinding)
		return s
	}
	return reviewState{}
}

// stateJSON is JSON for an HTML comment. encoding/json escapes < and >, so no
// text ends the comment. An @ names nobody.
func stateJSON(v any) string {
	raw, _ := json.Marshal(v) // strings and numbers always marshal
	return strings.ReplaceAll(string(raw), "@", `\u0040`)
}

// openFindings are the findings that the next head must account for, the worst
// ones first. A list that is too large loses its details, and then its last
// findings.
func openFindings(findings []Finding, lenses, changedPaths []string) []Finding {
	var open []Finding
	for _, f := range findings {
		if IsHumanGateFinding(f) || f.IsBlocking() && !IsObserveOnlyFinding(f, lenses, changedPaths) {
			open = append(open, Finding{
				ID: f.ID, Severity: f.Severity, Path: f.Path, Line: f.Line,
				Title: oneLine(f.Title, maxTitleBytes), Detail: BoundNote(f.Detail, maxStoredDetailBytes),
				Unconfirmed: oneLine(f.Unconfirmed, maxTitleBytes),
			})
		}
	}
	slices.SortStableFunc(open, compareFindings)
	if len(stateJSON(open)) > maxOpenBytes {
		for i := range open {
			open[i].Detail, open[i].Unconfirmed = "", ""
		}
	}
	for len(stateJSON(open)) > maxOpenBytes {
		open = open[:len(open)-1]
	}
	return open
}

// reviewComment is the comment of the review, with the state at its end. Without
// a complete review of the head it has only the summary of the verdict.
func reviewComment(verdict VerdictResult, headSHA string, state reviewState, review *reviewText) string {
	end := ""
	if state.Last.Head != "" {
		end = "\n\n" + reviewStatePrefix + stateJSON(state) + reviewStateSuffix
	}
	text := fmt.Sprintf("%s\n### %s (`%s`)\n\n", reviewCommentMarker, verdict.Title, shortSHA(headSHA))
	room := maxCommentBytes - len(end)
	if review != nil {
		text += review.format(room - len(text))
	} else {
		text += verdict.Summary
	}
	if len(text) > room {
		text = strings.ToValidUTF8(text[:room-len(cutMark)], "") + cutMark
	}
	return text + end
}

func basisPriorFindings(prior []Finding) []BasisPriorFinding {
	var out []BasisPriorFinding
	for _, f := range prior {
		out = append(out, BasisPriorFinding{ID: f.ID, Severity: f.Severity, Path: f.Path, Line: f.Line, Kind: f.Kind})
	}
	return out
}

// Discussion is what the comments of a PR give to the review of one head. The
// review before the push and the one after it read it here, so both have the same
// prompt and the same basis_hash.
type Discussion struct {
	Trusted  []BasisComment // in ID order
	prior    headReview
	comments []Comment
	policy   GatePolicy
}

// NewDiscussion applies the review policy even before the first push, when there are no comments.
func NewDiscussion(policy GatePolicy, comments []Comment, headSHA string) Discussion {
	return Discussion{
		Trusted: filterTrustedComments(policy, comments), prior: readReviewState(comments).prior(headSHA),
		comments: comments, policy: policy,
	}
}

// CommentLister reads the comments of a PR. GitHubReader is one.
type CommentLister interface {
	ListPullRequestComments(ctx context.Context, owner, repo string, prNumber int) ([]Comment, error)
}

// ReadDiscussion reads the discussion of a PR for a review of headSHA, also when
// headSHA is not on GitHub yet.
func ReadDiscussion(ctx context.Context, gh CommentLister, policy GatePolicy, owner, repo string, prNumber int, headSHA string) (Discussion, error) {
	comments, err := gh.ListPullRequestComments(ctx, owner, repo, prNumber)
	if err != nil {
		return Discussion{}, fmt.Errorf("list PR comments: %w", err)
	}
	return NewDiscussion(policy, comments, headSHA), nil
}

// PriorFindings are the findings that the last review of an earlier head left open.
func (d Discussion) PriorFindings() []Finding { return d.prior.Open }

// BasisPriorFindings are the PriorFindings of a BasisInput.
func (d Discussion) BasisPriorFindings() []BasisPriorFinding { return basisPriorFindings(d.prior.Open) }

// BeforePush applies the rules for a later head to the findings of a review before
// the push. A finding of the last review stays open until the reviewer accounts
// for it. A human gate from before is not in the result: only a person clears it,
// so it must not keep the author from the push. No new finding becomes low here,
// because GitHub cannot compare a commit that it does not have.
func (d Discussion) BeforePush(reported []Finding, account []PreviousAccount, changedPaths []string) []Finding {
	settled := laterRound{prior: d.prior.Open, account: account, decided: decidedBy(d.policy, d.comments)}.settle(reported)
	return slices.DeleteFunc(settled, func(f Finding) bool {
		if IsObserveOnlyFinding(f, d.policy.ObserveModeLenses, changedPaths) {
			return true
		}
		return IsHumanGateFinding(f) && slices.ContainsFunc(d.prior.Open, func(p Finding) bool { return p.ID == f.ID })
	})
}

// changedLines is a DiffScope with the lines that changed.
type changedLines struct {
	DiffScope
	// hunks are the lines of the new head that a diff shows. A path without an
	// entry has no usable diff, so each of its lines counts as changed.
	hunks map[string][]lineRange
}

type lineRange struct{ from, to int }

var hunkHeaderRE = regexp.MustCompile(`(?m)^@@ -[0-9]+(?:,[0-9]+)? \+([0-9]+)(?:,([0-9]+))? @@`)

// patchHunks reads the lines of the new file in each hunk of a diff.
func patchHunks(patch string) []lineRange {
	var out []lineRange
	for _, m := range hunkHeaderRE.FindAllStringSubmatch(patch, -1) {
		from, err := strconv.Atoi(m[1])
		n := 1
		if err == nil && m[2] != "" {
			n, err = strconv.Atoi(m[2])
		}
		if err != nil {
			return nil
		}
		// A hunk that only deletes has no lines, and changes the place.
		out = append(out, lineRange{from: max(from, 1), to: max(from+n-1, from, 1)})
	}
	return out
}

func (s *changedLines) add(p string, hunks []lineRange) {
	if p = cleanRepoPath(p); p == "" {
		return
	}
	if s.Paths[p] {
		delete(s.hunks, p)
		return
	}
	s.Paths[p] = true
	if hunks != nil {
		s.hunks[p] = hunks
	}
}

// has says if the place of a finding changed.
func (s *changedLines) has(p string, line int) bool {
	hunks, ok := s.hunks[cleanRepoPath(p)]
	return s.Touched(p) && (!ok || slices.ContainsFunc(hunks, func(h lineRange) bool { return h.from <= line && line <= h.to }))
}

// causes says if a cause names a changed path or its file name. After a rebase
// the base moved too, so each cause counts.
func (s *changedLines) causes(cause string) bool {
	if s.Rebased {
		return strings.TrimSpace(cause) != ""
	}
	words := strings.ReplaceAll(cause, "/", " ")
	for p := range s.Paths {
		if name := path.Base(p); strings.Contains(name, ".") && namesWord(words, name) {
			return true
		}
	}
	return s.Explains(cause)
}

// changedSince is what the PR changed after the review of since. It is nil when
// GitHub cannot show that. After a rebase, or a merge of the base branch, it has
// the files whose own diff changed.
func (a *ReviewApplyActivities) changedSince(ctx context.Context, owner, repo, since string, pr *PullRequest, files []PullRequestFile) (*changedLines, error) {
	compare := func(base, head string) (*CommitComparison, error) {
		cmp, err := a.GitHubReader.CompareCommits(ctx, owner, repo, base, head)
		if errors.Is(err, conflict.ErrRefused) || isNotFoundErr(err) {
			return nil, nil // a commit is gone
		}
		if err != nil {
			return nil, fmt.Errorf("compare with the last reviewed head: %w", err)
		}
		if cmp.Files == nil || len(cmp.Files) >= maxCompareFiles {
			return nil, nil
		}
		return cmp, nil
	}
	cmp, err := compare(since, pr.HeadSHA)
	if cmp == nil || err != nil {
		return nil, err
	}
	scope := &changedLines{DiffScope: DiffScope{Paths: map[string]bool{}}, hunks: map[string][]lineRange{}}
	if cmp.Status != "diverged" && !cmp.Merged {
		if cmp.Status != "ahead" {
			return nil, nil
		}
		for _, f := range cmp.Files {
			scope.add(f.Path, patchHunks(f.Patch))
			scope.add(f.PreviousPath, nil)
		}
		return scope, nil
	}
	before, err := compare(pr.BaseRef, since)
	if before == nil || err != nil {
		return nil, err
	}
	old := make(map[string]PullRequestFile, len(before.Files))
	for _, f := range before.Files {
		old[f.Path] = f
	}
	scope.Rebased = true
	for _, f := range files {
		o, ok := old[f.Path]
		delete(old, f.Path)
		if ok && f.Patch != "" && o.Status == f.Status && o.PreviousPath == f.PreviousPath &&
			hunkHeaderRE.ReplaceAllString(o.Patch, "@@") == hunkHeaderRE.ReplaceAllString(f.Patch, "@@") {
			continue
		}
		scope.add(f.Path, nil)
		scope.add(f.PreviousPath, nil)
	}
	for p := range old {
		scope.add(p, nil)
	}
	return scope, nil
}

// laterRound is what a review of a later head must account for.
type laterRound struct {
	prior   []Finding         // open since the last reviewed head
	cleared []string          // the IDs that an earlier head cleared
	account []PreviousAccount // what the reviewer says about prior
	since   *changedLines     // the changes after the last reviewed head
	decided func(id, note string) bool
}

// settle applies REVIEW.md "Later heads" to the findings of a report. A prior
// finding stays open at its severity until the reviewer accounts for it, also when
// the report leaves it out. A new medium finding in code that the last review
// covered becomes low and deferred.
func (r laterRound) settle(reported []Finding) []Finding {
	key := func(id string) string { return untrustedLine(strings.TrimSpace(id)) } // as the prompt shows it
	prior, account := map[string]Finding{}, map[string]PreviousAccount{}
	for _, p := range r.prior {
		prior[key(p.ID)] = p
	}
	// Conflicting accounts give no answer, even if a later entry repeats one.
	conflicted := map[string]bool{}
	for _, acc := range r.account {
		id := key(acc.ID)
		if conflicted[id] {
			continue
		}
		acc.Status = strings.ToLower(strings.TrimSpace(acc.Status))
		acc.Note = strings.TrimSpace(acc.Note)
		if prev, ok := account[id]; ok && (prev.Status != acc.Status || prev.Note != acc.Note) {
			delete(account, id)
			conflicted[id] = true
			continue
		}
		account[id] = acc
	}
	out, seen := slices.Clone(reported), map[string]bool{}
	for i := range out {
		f := &out[i]
		p, was := prior[key(f.ID)]
		seen[key(f.ID)] = true
		if !was {
			r.lower(f)
			continue
		}
		if clears(account[key(f.ID)]) {
			continue
		}
		f.ID, f.Defer = p.ID, false
		if severityRank(p.Severity) < severityRank(f.Severity) {
			f.Severity = p.Severity
		}
		f.Advisory = r.accepts(*f, account[key(f.ID)])
	}
	for _, p := range r.prior {
		if acc := account[key(p.ID)]; !seen[key(p.ID)] && !clears(acc) && !r.accepts(p, acc) {
			p.Kind = KindDefect
			out = append(out, p)
		}
	}
	return out
}

func noteStarts(acc PreviousAccount, word string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(acc.Note)), word)
}

func hasStatus(acc PreviousAccount, status string) bool {
	return strings.EqualFold(strings.TrimSpace(acc.Status), status)
}

// clears says that a prior finding is fixed, or was a mistake.
func clears(acc PreviousAccount) bool {
	return hasStatus(acc, StatusFixed) || hasStatus(acc, StatusJustified) && noteStarts(acc, "withdrawn")
}

// accepts says that a justified finding may stay (REVIEW.md "Clearing a finding
// without a fix"). A high finding and an exposure need the decision of a person.
func (r laterRound) accepts(f Finding, acc PreviousAccount) bool {
	if !hasStatus(acc, StatusJustified) || IsHumanGateFinding(f) {
		return false
	}
	switch {
	case f.Severity != SeverityMedium && f.Severity != SeverityHigh:
		return false
	case noteStarts(acc, "decision:"):
		return r.decided != nil && r.decided(f.ID, acc.Note)
	}
	return f.Severity == SeverityMedium && strings.TrimSpace(acc.Note) != "" && !strings.Contains(strings.ToLower(f.ID), ":unverified:exposure")
}

// lowerableRules are the root rules of REVIEW.md. A rule of a directory sets its
// own severity, and the other root rules are about the review or its gate.
var lowerableRules = []string{"correctness", "security", "boundary", "reachability", "validation", "rollout", "goal"}

var ruleNameRE = regexp.MustCompile(`^[a-z0-9-]*`)

// lowers says if a new finding becomes low when the head left its code alone.
func (r laterRound) lowers(f Finding) bool {
	_, rule, _ := strings.Cut(strings.ToLower(f.ID), ":")
	return f.Severity == SeverityMedium && f.Line > 0 && cleanRepoPath(f.Path) != "" && !IsHumanGateFinding(f) &&
		!slices.Contains(r.cleared, f.ID) && slices.Contains(lowerableRules, ruleNameRE.FindString(strings.TrimSpace(rule)))
}

func (r laterRound) lower(f *Finding) {
	if r.since == nil || !r.lowers(*f) || r.since.has(f.Path, f.Line) || !f.Earlier && r.since.causes(f.Cause) {
		return
	}
	f.Severity, f.Defer = SeverityLow, true
	f.Detail = strings.TrimSpace(f.Detail + "\n\nReported as medium. It is low, because an earlier review covered this code and the new head did not change it.")
}

var commentLinkRE = regexp.MustCompile(`issuecomment-([0-9]+)`)

// decidedBy finds the decision of a person that a note links: a comment on this
// PR that names the finding.
func decidedBy(policy GatePolicy, comments []Comment) func(id, note string) bool {
	return func(id, note string) bool {
		for _, m := range commentLinkRE.FindAllStringSubmatch(note, -1) {
			for _, c := range comments {
				if fmt.Sprint(c.ID) == m[1] && containsFold(policy.HumanApprovers, c.Author) &&
					(c.Editor == "" || strings.EqualFold(c.Editor, c.Author)) && namesWord(c.Body, id) {
					return true
				}
			}
		}
		return false
	}
}

// namesWord says if text has word, and not only as a part of a longer ID or path.
func namesWord(text, word string) bool {
	if word == "" {
		return false
	}
	return regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9_:#/.-])` + regexp.QuoteMeta(word) + `(?:$|\.$|\.?[^A-Za-z0-9_:#/.-])`).MatchString(text)
}
