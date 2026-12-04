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
	items, _ := parse(description, ownership)
	return items
}

// Absent reports whether parsing found no heading and encountered no ambiguity.
func Absent(description string) bool {
	_, absent := parse(description, false)
	return absent
}

func parse(description string, ownership bool) ([]string, bool) {
	var criteria []string
	items, state, style := 0, 0, "" // state: 0 before the heading, 1 in the list, 2 after it
	content := 0                    // the column where the last item's text starts
	text := strings.ReplaceAll(strings.ReplaceAll(description, "\r\n", "\n"), "\r", "\n")
	// Comments, code blocks and HTML can hide or fake list items, anywhere
	// in a line. Rather than parse them, count nothing when the issue has an
	// HTML tag start, "```" or "~~~". Such an issue, for example one with a
	// diagram, keeps main's rules. A comparison such as "< 200 ms" counts.
	// Thematic breaks and setext underlines change what nearby lines mean.
	if htmlStart.MatchString(text) || strings.Contains(text, "```") || strings.Contains(text, "~~~") || ruleLine.MatchString(text) {
		return nil, false
	}
	for raw := range strings.SplitSeq(text, "\n") {
		line := strings.TrimSpace(raw)
		heading := strings.ToLower(strings.Trim(line, "#* :"))
		// A line indented four or more is an indented code block, not a heading.
		if (heading == "done when" || heading == "acceptance criteria") && !strings.HasPrefix(strings.ReplaceAll(raw, "\t", "    "), "    ") {
			if state != 0 {
				return nil, false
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
			// The words start after the marker: m[1]+m[2] or m[3].
			if !strings.ContainsFunc(raw[len(m[1])+len(m[2])+len(m[3]):], func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
				return nil, false // An item needs words; "* * *" is a thematic break.
			}
			// Five or more columns, or a tab, after the marker start an
			// indented code block in the item, not a task.
			width := len(m[1]) + len(m[2]) + len(m[3])
			gap := raw[width:]
			spaces := len(gap) - len(strings.TrimLeft(gap, " "))
			if ownership && (spaces >= 5 || strings.HasPrefix(gap[spaces:], "\t")) {
				return nil, false
			}
			content = width + spaces
			kind := m[3]
			if m[1] != "" {
				if m[1] != strconv.Itoa(items+1) {
					return nil, false
				}
				kind = "n" + m[2]
			}
			if (style != "" && style != kind) || items >= Max {
				return nil, false
			}
			style = kind
			items++
			criteria = append(criteria, strings.TrimSpace(listPrefix.ReplaceAllString(raw, "")))
		case marker:
			return nil, false
		case raw != strings.TrimLeft(raw, " \t"):
			if items == 0 {
				return nil, false
			}
			// A continuation indented four or more columns past the item's
			// text is a code block inside the item.
			if expanded := strings.ReplaceAll(raw, "\t", "    "); ownership && len(expanded)-len(strings.TrimLeft(expanded, " ")) >= content+4 {
				return nil, false
			}
			criteria[items-1] += " " + line
		case items > 0:
			// Unindented prose can continue a Markdown item. Do not transfer
			// ownership based on a partial item.
			if ownership {
				return nil, false
			}
			state = 2 // The list ended.
		default:
			return nil, false
		}
	}
	return criteria, state == 0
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
	ruleLine = regexp.MustCompile(`(?m)^[ \t]*(?:(?:[-*_][ \t]*){3,}|=+[ \t]*)$`)
)
