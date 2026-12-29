package criteria

import (
	"regexp"
	"strings"
)

// Checklist is a native itsaplan checklist, in tracker order.
type Checklist struct {
	Title string          `json:"title"`
	Items []ChecklistItem `json:"items"`
}

type ChecklistItem struct {
	Content string `json:"content"`
}

type ListState int

const (
	NoList ListState = iota
	Readable
	Unreadable
)

// Only the final line written by author.subtaskText is exempt from Parse's
// HTML rule. The slug matches author.slugPattern.
var subtaskMarker = regexp.MustCompile(`(?m)^<!-- factory-subtask: [a-z0-9][a-z0-9-]{0,62} -->\n*\z`)

// Read returns the goal criteria in the order the reviewer must number them.
// A native checklist cannot hide a description that failed to parse.
func Read(description string, checklists []Checklist) ([]string, ListState) {
	text := subtaskMarker.ReplaceAllString(normalize(description), "")
	lines := Parse(text, false)
	if len(lines) == 0 {
		for raw := range strings.SplitSeq(text, "\n") {
			if isHeading(raw) {
				return nil, Unreadable
			}
		}
	}
	for _, list := range checklists {
		if !strings.EqualFold(strings.TrimSpace(list.Title), "Done when") {
			continue
		}
		for _, item := range list.Items {
			if line := strings.TrimSpace(item.Content); line != "" {
				lines = append(lines, line)
			}
		}
	}
	if len(lines) == 0 {
		return nil, NoList
	}
	return lines, Readable
}
