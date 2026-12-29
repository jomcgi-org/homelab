package criteria

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

const Max = 50

func StartsItem(s string) bool   { return listItem.MatchString(s) }
func ContainsHTML(s string) bool { return htmlStart.MatchString(s) }

func Parse(description string, ownership bool) []string {
	return parse(description, ownership, false)
}

// HasAdmissionItem requires at least one item with non-code content.
func HasAdmissionItem(description string) bool {
	return len(parse(description, false, true)) > 0
}

func isHeading(raw string) bool {
	heading := strings.ToLower(strings.Trim(strings.TrimSpace(raw), "#* :"))
	// A line indented four or more is an indented code block, not a heading.
	return (heading == "done when" || heading == "acceptance criteria") && !strings.HasPrefix(strings.ReplaceAll(raw, "\t", "    "), "    ")
}

func normalize(description string) string {
	return strings.ReplaceAll(strings.ReplaceAll(description, "\r\n", "\n"), "\r", "\n")
}

func parse(description string, ownership, admission bool) []string {
	var criteria []string
	includeItem := false
	items, state, style := 0, 0, "" // state: 0 before the heading, 1 in the list, 2 after it
	content := 0                    // the column where the last item's text starts
	text := normalize(description)
	// Comments, code blocks and HTML can hide or fake list items, anywhere
	// in a line. Rather than parse them, count nothing when the issue has an
	// HTML tag start, "```" or "~~~". Such an issue, for example one with a
	// diagram, keeps main's rules. A comparison such as "< 200 ms" counts.
	// Thematic breaks and setext underlines change what nearby lines mean.
	if htmlStart.MatchString(text) || strings.Contains(text, "```") || strings.Contains(text, "~~~") || ruleLine.MatchString(text) {
		return nil
	}
	for raw := range strings.SplitSeq(text, "\n") {
		line := strings.TrimSpace(raw)
		if isHeading(raw) {
			if state != 0 {
				return nil
			}
			state = 1
			continue
		}
		if state == 0 || line == "" {
			continue
		}
		marker := listMarker.MatchString(raw)
		m := listItem.FindStringSubmatch(raw)
		switch {
		case m != nil && state == 1:
			width := len(m[1]) + len(m[2]) + len(m[3])
			gap := raw[width:]
			separator := gap[:len(gap)-len(strings.TrimLeft(gap, " \t"))]
			content = width
			for _, ch := range separator {
				if ch == '\t' {
					content += 4 - content%4
				} else {
					content++
				}
			}
			includeItem = content-width < 5
			if !admission && !includeItem {
				return nil
			}
			if ownership && strings.ContainsRune(separator, '\t') {
				return nil
			}
			if (includeItem || strings.TrimSpace(gap) == "") && !strings.ContainsFunc(gap, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
				return nil
			}
			kind := m[3]
			if m[1] != "" {
				if m[1] != strconv.Itoa(items+1) {
					return nil
				}
				kind = "n" + m[2]
			}
			if (style != "" && style != kind) || items >= Max {
				return nil
			}
			style = kind
			items++
			if includeItem {
				criteria = append(criteria, strings.TrimSpace(listPrefix.ReplaceAllString(raw, "")))
			}
		case marker:
			return nil
		case raw != strings.TrimLeft(raw, " \t"):
			if items == 0 {
				return nil
			}
			// A continuation indented four or more columns past the item's
			// text is a code block inside the item.
			if expanded := strings.ReplaceAll(raw, "\t", "    "); ownership && len(expanded)-len(strings.TrimLeft(expanded, " ")) >= content+4 {
				return nil
			}
			if includeItem {
				criteria[len(criteria)-1] += " " + line
			}
		case items > 0:
			// Unindented prose can continue a Markdown item. Do not transfer
			// ownership based on a partial item.
			if ownership {
				return nil
			}
			state = 2 // The list ended.
		default:
			return nil
		}
	}
	return criteria
}

var (
	// listItem is a top-level item marker: a number and "." or ")", or a
	// bullet. issueCriteria also requires words on the marker line.
	listItem   = regexp.MustCompile(`^(?:([0-9]{1,9})([.)])|([-*+]))(?:[ \t]+(?:\[[ xX]\][ \t]+)?\S|[ \t]*$)`)
	listPrefix = regexp.MustCompile(`^(?:[0-9]+[.)]|[-*+])[ \t]+(?:\[[ xX]\][ \t]+)?`)
	// listMarker includes nested and empty items.
	listMarker = regexp.MustCompile(`^[ \t]*(?:[0-9]{1,9}[.)]|[-*+])(?:[ \t]|$)`)
	// htmlStart is the start of an HTML tag, comment or declaration.
	htmlStart = regexp.MustCompile(`<[A-Za-z/!?]`)
	// ruleLine is a line of only rule characters: a thematic break or a
	// setext heading underline.
	ruleLine = regexp.MustCompile(`(?m)^[ \t]*(?:(?:[-*_][ \t]*){3,}|(?:-+|=+)[ \t]*)$`)
)
