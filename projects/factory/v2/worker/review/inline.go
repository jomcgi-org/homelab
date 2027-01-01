package review

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.temporal.io/sdk/activity"
)

const (
	// maxLineComments is the limit of factory-review-broker for one request. The
	// worst findings get a line comment, and the review comment has the others.
	maxLineComments = 25

	maxLineBodyBytes  = 10_000
	maxLineTitleBytes = 120
)

// ErrHeadChanged says that the commit of a line comment is not the head of the PR.
var ErrHeadChanged = errors.New("the head of the PR changed")

// The statuses of a line comment that is on the PR. The broker gives "rejected"
// when GitHub refuses the line.
const (
	LineCreated   = "created"
	LineUpdated   = "updated"
	LineUnchanged = "unchanged"
)

// LineComment is one finding on a line of the diff.
type LineComment struct {
	FindingID string `json:"finding_id"`
	Path      string `json:"path"`
	Line      int    `json:"line"`
	Side      string `json:"side"`
	Body      string `json:"body"`
}

// LineCommentResult is the answer of the broker for one LineComment.
type LineCommentResult struct {
	FindingID string `json:"finding_id"`
	Path      string `json:"path"`
	Line      int    `json:"line"`
	Status    string `json:"status"`
	URL       string `json:"url"`
}

// linePlace names a finding on a line. The broker takes each place once.
type linePlace struct {
	id, path string
	line     int
}

// findingKey tells two findings on one place apart.
type findingKey struct {
	linePlace
	title, detail, unconfirmed string
}

func keyOf(f Finding) findingKey {
	return findingKey{linePlace{f.ID, cleanRepoPath(f.Path), f.Line}, f.Title, f.Detail, f.Unconfirmed}
}

// lineComments are the comments for the findings on an added line or a context
// line of the diff, the worst ones first. The map has the finding of each place.
func lineComments(findings, observed []Finding, files []PullRequestFile) ([]LineComment, map[linePlace]findingKey) {
	hunks := map[string][]lineRange{}
	for _, f := range files {
		if f.Status != "removed" {
			hunks[f.Path] = patchHunks(normalizeLineEndings(f.Patch))
		}
	}
	sorted := slices.Clone(findings)
	slices.SortStableFunc(sorted, compareFindings)
	var out []LineComment
	from := map[linePlace]findingKey{}
	for _, f := range sorted {
		key := keyOf(f)
		at := key.linePlace
		_, taken := from[at]
		inDiff := slices.ContainsFunc(hunks[at.path], func(h lineRange) bool { return h.from <= at.line && at.line <= h.to })
		if !inDiff || taken || strings.TrimSpace(f.ID) == "" || len(f.ID) > 512 || len(out) == maxLineComments {
			continue
		}
		from[at] = key
		out = append(out, LineComment{FindingID: f.ID, Path: at.path, Line: at.line, Side: "RIGHT", Body: lineBody(f, slices.Contains(observed, f))})
	}
	return out, from
}

// lineBody uses the same bounded detail and uncertainty as the summary.
// The ID follows in small text.
func lineBody(f Finding, observed bool) string {
	label := f.Severity
	if observed {
		label += ", observe mode"
	}
	text := boundFindings([]Finding{f}, maxLineBodyBytes, maxSummaryDetailBytes, "\n", "\n", func(f Finding) string {
		return fmt.Sprintf("**[%s]** %s", label, oneLine(f.Title, maxTitleBytes))
	})[0]
	return closeFence(text) + "\n\n<sub>`" + codeSpan(f.ID, maxFindingIDBytes) + "`</sub>"
}

// publishLineComments writes the findings on lines of the diff, and gives the
// links of the comments that are on the PR. The review comment has each other
// finding in full, so a failure of the broker loses none. Only ErrHeadChanged and
// the end of ctx are errors.
func (a *ReviewApplyActivities) publishLineComments(ctx context.Context, in VerifyAndPublishInput, headSHA string, findings, observed []Finding, files []PullRequestFile) (map[findingKey]string, error) {
	comments, from := lineComments(findings, observed, files)
	if len(comments) == 0 {
		return nil, nil
	}
	results, err := a.GitHubWriter.PublishLineComments(ctx, in.Owner, in.Repo, in.PRNumber, headSHA, comments)
	switch {
	case errors.Is(err, ErrHeadChanged):
		return nil, err
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case err != nil:
		if activity.IsActivity(ctx) {
			activity.GetLogger(ctx).Warn("the review comment gets the findings, because the line comments failed", "error", err)
		}
		return nil, nil
	}
	posted := map[findingKey]string{}
	for _, r := range results {
		key, ok := from[linePlace{r.FindingID, r.Path, r.Line}]
		if ok && (r.Status == LineCreated || r.Status == LineUpdated || r.Status == LineUnchanged) {
			posted[key] = r.URL
		}
	}
	return posted, nil
}

// closedFinding is a finding of the last reviewed head that is not open now.
type closedFinding struct {
	Finding
	how string
}

// closedFindings are the prior findings that settle left out, with the reason.
func closedFindings(prior []Finding, account []PreviousAccount, findings []Finding) []closedFinding {
	key := func(id string) string { return untrustedLine(strings.TrimSpace(id)) }
	how := map[string]string{}
	for _, acc := range account {
		switch {
		case hasStatus(acc, StatusFixed):
			how[key(acc.ID)] = "Fixed"
		case clears(acc):
			how[key(acc.ID)] = "Withdrawn"
		default:
			how[key(acc.ID)] = "Accepted"
		}
	}
	var out []closedFinding
	for _, p := range prior {
		if !slices.ContainsFunc(findings, func(f Finding) bool { return key(f.ID) == key(p.ID) }) {
			out = append(out, closedFinding{p, how[key(p.ID)]})
		}
	}
	return out
}

// reviewText is what the comment of a complete review says.
type reviewText struct {
	verdict  VerdictResult
	findings []Finding             // all of the report, after the rules for a later head
	posted   map[findingKey]string // the links of the line comments
	closed   []closedFinding       // since the review of since
	since    string
}

// format fits the text into about room bytes. A finding with a line comment gets
// one line, and each other finding gets its detail.
func (r reviewText) format(room int) string {
	var blocking, advisory []Finding
	classified := map[findingKey]bool{}
	observed := r.verdict.ObservedFindings
	for _, f := range observed {
		classified[keyOf(f)] = true
	}
	for _, f := range r.verdict.BlockingFindings {
		classified[keyOf(f)] = true
		// The lead of this verdict has the reasons of the hold.
		if r.verdict.Verdict != VerdictWaitingHumanGate || f.Title != approvalNeededTitle {
			blocking = append(blocking, f)
		}
	}
	var cleared []Finding
	for _, f := range r.findings {
		switch {
		case classified[keyOf(f)]:
		case IsHumanGateFinding(f):
			// It blocks until an approval or the authorship clears the gate.
			cleared = append(cleared, f)
		default:
			advisory = append(advisory, f)
		}
	}

	fixed := 0
	var closed []Finding
	how := map[string]string{}
	for _, c := range r.closed {
		if c.how == "Fixed" {
			fixed++
		}
		how[c.ID] = c.how
		c.Detail, c.Unconfirmed = "", ""
		closed = append(closed, c.Finding)
	}
	status := fmt.Sprintf("**Open:** %d blocking, %d advisory.", len(blocking), len(advisory))
	if len(observed) > 0 {
		status += fmt.Sprintf(" **Observe mode (would block):** %d.", len(observed))
	}
	if r.since != "" {
		status += fmt.Sprintf(" **Fixed** since `%s`: %d.", shortSHA(r.since), fixed)
		if n := len(closed) - fixed; n > 0 {
			status += fmt.Sprintf(" **Closed without a fix:** %d.", n)
		}
	}
	for _, f := range cleared {
		how[f.ID], f.Detail, f.Unconfirmed = "Human gate cleared", "", ""
		closed = append(closed, f)
	}
	parts := []string{status}
	if r.verdict.Lead != "" {
		parts = append(parts, r.verdict.Lead)
	}
	room -= jsonLen(strings.Join(parts, "\n\n")) + 200 // the headings

	section := func(title string, findings []Finding, room int, headline func(Finding) string) string {
		if len(findings) == 0 {
			return ""
		}
		return title + "\n\n- " + strings.Join(boundFindings(findings, room, maxSummaryDetailBytes, "\n", "\n  ", headline), "\n- ")
	}
	open := func(title string, findings []Finding, room int) string {
		// The findings that are only here come first, so that they fit.
		var here, onLine []Finding
		var links []string
		slices.SortStableFunc(findings, compareFindings)
		for _, f := range findings {
			if link, ok := r.posted[keyOf(f)]; ok {
				f.Title, f.Detail = oneLine(f.Title, maxLineTitleBytes), ""
				onLine, links = append(onLine, f), append(links, link)
			} else {
				here = append(here, f)
			}
		}
		i := -1 // boundFindings asks for the headlines in order
		return section(title, append(here, onLine...), room, func(f Finding) string {
			i++
			if i < len(here) {
				return summaryHeadline(f)
			}
			return summaryHeadline(f) + " ([line comment](" + links[i-len(here)] + "))"
		})
	}
	ended := section("### Fixed and closed findings", closed, room/6, func(f Finding) string {
		return "**" + how[f.ID] + ":** " + summaryHeadline(f)
	})
	room -= jsonLen(ended)
	blocked := open("### Open findings (blocking)", blocking, room*2/3)
	room -= jsonLen(blocked)
	var observation string
	if len(observed) > 0 {
		observation = open(observedHeading, observed, room/2)
		room -= jsonLen(observation)
	}
	for _, s := range []string{blocked, observation, open("### Advisory findings (non-blocking)", advisory, room), ended} {
		if s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "\n\n")
}
