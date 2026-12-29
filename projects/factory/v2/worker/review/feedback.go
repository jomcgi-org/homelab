package review

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"
)

const (
	// GitHub takes 65,535 characters in the summary of a check, and the comment
	// adds a title.
	maxSummaryBytes       = 60_000
	maxSummaryDetailBytes = 4_000

	// maxNotesBytes bounds the notes for the author in the JSON of a payload.
	// payloadguard refuses more than 16 KiB for all inputs of an activity, and
	// the feedback of a round can have 8 KiB.
	maxNotesBytes      = 6 << 10
	maxNoteDetailBytes = 1_500

	maxTitleBytes = 300
	maxPathBytes  = 200

	cutMark = " …(cut)"
	// moreRoom is for the line that counts the findings without a line.
	moreRoom = 100
)

// formatBlockingSummary lists the findings for GitHub, with the place and the
// detail of each.
func formatBlockingSummary(blocking []Finding) string {
	lines := boundFindings(blocking, maxSummaryBytes, maxSummaryDetailBytes, "\n  > ", summaryHeadline)
	if len(lines) == 0 {
		return ""
	}
	return "- " + strings.Join(lines, "\n- ")
}

// summaryHeadline is one line for GitHub with the place of a finding.
func summaryHeadline(f Finding) string {
	where := ""
	if at := location(f); at != "" {
		where = " `" + at + "`"
	}
	return fmt.Sprintf("[%s] `%s`%s: %s", f.Severity, codeSpan(f.ID, maxFindingIDBytes), where, oneLine(f.Title, maxTitleBytes))
}

// BlockingNotes lists the findings that block for the next author turn. The
// worst findings come first.
func BlockingNotes(findings []Finding) []string {
	blocking := slices.DeleteFunc(slices.Clone(findings), func(f Finding) bool { return !f.IsBlocking() })
	slices.SortStableFunc(blocking, func(a, b Finding) int { return severityRank(a.Severity) - severityRank(b.Severity) })
	return boundFindings(blocking, maxNotesBytes, maxNoteDetailBytes, "\n  ", func(f Finding) string {
		where := ""
		if at := location(f); at != "" {
			where = " (" + at + ")"
		}
		return fmt.Sprintf("[%s] %s%s: %s", f.Severity, codeSpan(f.ID, maxFindingIDBytes), where, oneLine(f.Title, maxTitleBytes))
	})
}

// BoundNote cuts text to n bytes of JSON.
func BoundNote(text string, n int) string { return cutJSON(clean(text), n) }

// boundFindings gives one entry for each finding: its headline, and its detail
// with indent before each line. The headlines take at most half of total, and the
// details share the rest. All sizes are of JSON strings.
func boundFindings(findings []Finding, total, maxDetail int, indent string, headline func(Finding) string) []string {
	var out []string
	left := total - moreRoom
	for _, f := range findings {
		line := headline(f)
		size := jsonLen(line) + jsonLen("\n- ")
		if left-size < total/2 {
			break
		}
		left -= size
		out = append(out, line)
	}
	shown := len(out)
	for i := range shown {
		// Blank lines go, so that each line has the indent and some text.
		var block strings.Builder
		for line := range strings.Lines(clean(findings[i].Detail)) {
			if line = strings.TrimRight(line, " \t\n"); line != "" {
				block.WriteString(indent + line)
			}
		}
		text := cutJSON(block.String(), min(maxDetail, left/(shown-i)))
		out[i] += text
		left -= jsonLen(text)
	}
	if more := len(findings) - shown; more > 0 {
		out = append(out, fmt.Sprintf("%d more finding(s) did not fit here.", more))
	}
	return out
}

// location is path:line, or path for a finding about the whole file.
func location(f Finding) string {
	p := codeSpan(f.Path, maxPathBytes)
	if p == "" || f.Line <= 0 {
		return p
	}
	return fmt.Sprintf("%s:%d", p, f.Line)
}

// codeSpan keeps an @, which names nobody in a code span.
func codeSpan(s string, n int) string {
	return strings.ReplaceAll(oneLine(strings.ReplaceAll(s, "`", "'"), n), "\uff20", "@")
}

func oneLine(s string, n int) string {
	return cutJSON(strings.Join(strings.Fields(clean(s)), " "), n)
}

// clean makes the text of a model safe for a GitHub comment. It names nobody,
// and it has no HTML comment, because CheckVerdict reads those as markers.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r == '\v' || r == '\f' || r == '\u0085' || r == '\u2028' || r == '\u2029':
			return '\n'
		case unicode.IsControl(r):
			return -1
		case r == '@':
			return '＠'
		}
		return r
	}, normalizeLineEndings(strings.ToValidUTF8(s, "")))
	return strings.TrimSpace(strings.ReplaceAll(s, "<!--", "&lt;!--"))
}

func jsonLen(s string) int {
	raw, _ := json.Marshal(s)
	return len(raw) - len(`""`)
}

// cutJSON cuts s to n bytes of JSON.
func cutJSON(s string, n int) string {
	if jsonLen(s) <= n {
		return s
	}
	size, end := jsonLen(cutMark), 0
	for i, r := range s {
		if size += jsonLen(string(r)); size > n {
			break
		}
		end = i + len(string(r))
	}
	if end == 0 {
		return ""
	}
	return strings.TrimRight(s[:end], " \t\n") + cutMark
}
