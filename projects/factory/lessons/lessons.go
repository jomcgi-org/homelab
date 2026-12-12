// Package lessons reads the optional lesson line that ends an agent's final
// result, and builds the Hindsight retain items for it. Agents never write
// memory directly: the component that reads a role's result checks each
// lesson here and queues the retain.
//
// The line is one JSON object, the last line of the result:
//
//	{"head":"<40-hex pushed head>","lessons":[
//	  {"kind":"code","text":"..."},
//	  {"kind":"tool-usage","tool":"mandoline","subcommand":"find","text":"..."}]}
//
// Code lessons need head and are retained only after that head merges.
// Tool-usage lessons are retained when the run ends. The legacy
// {"lesson":"...","head":"..."} line is one code lesson.
package lessons

import (
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/mandoline/telemetry"
)

const (
	// MaxItems bounds the lessons kept from one result.
	MaxItems = 5
	// MaxCodeBytes bounds one code lesson.
	MaxCodeBytes = 4096
	// MaxToolBytes bounds one tool-usage lesson.
	MaxToolBytes = 1024

	Code      = "code"
	ToolUsage = "tool-usage"
)

var (
	headSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)
	word    = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
)

// Lesson is one checked lesson.
type Lesson struct {
	Kind       string `json:"kind"`
	Tool       string `json:"tool,omitempty"`
	Subcommand string `json:"subcommand,omitempty"`
	Text       string `json:"text"`
}

// Field is the parsed lesson line. Lessons holds only valid lessons, at
// most MaxItems, and code lessons only when Head is a full SHA.
type Field struct {
	InvalidToolLessons, ExcessToolLessons int
	Head                                  string
	Lessons                               []Lesson
}

type line struct {
	Head    string   `json:"head"`
	Lesson  string   `json:"lesson"`
	Lessons []Lesson `json:"lessons"`
}

// Split removes an optional final lesson line from answer, before any
// display clipping. A last line that is not a lesson object stays.
func Split(answer string) (string, Field) {
	trimmed := strings.TrimSpace(answer)
	start := strings.LastIndexByte(trimmed, '\n') + 1
	dec := json.NewDecoder(bytes.NewReader([]byte(trimmed[start:])))
	dec.DisallowUnknownFields()
	var l line
	if dec.Decode(&l) != nil || dec.Decode(new(any)) != io.EOF || (l.Lesson == "" && len(l.Lessons) == 0) {
		return answer, Field{}
	}
	all := l.Lessons
	if l.Lesson != "" {
		all = append([]Lesson{{Kind: Code, Text: l.Lesson}}, all...)
	}
	f := Field{Head: l.Head}
	for _, x := range all {
		if len(f.Lessons) == MaxItems {
			if x.Kind == ToolUsage {
				f.ExcessToolLessons++
			}
			continue
		}
		x.Text = strings.TrimSpace(x.Text)
		if valid(x, headSHA.MatchString(l.Head)) {
			f.Lessons = append(f.Lessons, x)
		} else if x.Kind == ToolUsage {
			f.InvalidToolLessons++
		}
	}
	return strings.TrimSpace(trimmed[:start]), f
}

func valid(x Lesson, hasHead bool) bool {
	if x.Text == "" || strings.ContainsRune(x.Text, 0) {
		return false
	}
	switch x.Kind {
	case Code:
		return hasHead && x.Tool == "" && x.Subcommand == "" && len(x.Text) <= MaxCodeBytes
	case ToolUsage:
		if len(x.Text) > MaxToolBytes || !word.MatchString(x.Tool) {
			return false
		}
		if x.Subcommand == "" {
			return true
		}
		if x.Tool == "mandoline" {
			return slices.Contains(telemetry.Subcommands, x.Subcommand)
		}
		return word.MatchString(x.Subcommand)
	}
	return false
}

// Of returns the lessons of one kind.
func (f Field) Of(kind string) []Lesson {
	var out []Lesson
	for _, x := range f.Lessons {
		if x.Kind == kind {
			out = append(out, x)
		}
	}
	return out
}

// CodeText joins the code lessons into one document body, or "".
func (f Field) CodeText() string {
	var parts []string
	for _, x := range f.Of(Code) {
		parts = append(parts, x.Text)
	}
	return strings.Join(parts, "\n\n")
}

// ToolRetain returns the Hindsight retain body for the tool-usage lessons,
// or nil when there are none. Each is tagged trust:checked: the connector
// checked it, but no merge did. docPrefix names the run, such as
// "tool-usage/coder/HOME-12/a34"; each lesson gets docPrefix/<n>. role is a
// telemetry role; extra tags are added as given.
func (f Field) ToolRetain(docPrefix, role string, extra ...string) map[string]any {
	var items []any
	for i, x := range f.Of(ToolUsage) {
		tags := []string{"kind:" + ToolUsage, "tool:" + x.Tool, "role:" + role, "trust:checked"}
		if x.Subcommand != "" {
			tags = append(tags, "subcommand:"+x.Subcommand)
		}
		tags = append(tags, extra...)
		items = append(items, map[string]any{
			"content":     x.Text,
			"document_id": docPrefix + "/" + strconv.Itoa(i+1),
			"update_mode": "replace",
			"tags":        tags,
		})
	}
	if len(items) == 0 {
		return nil
	}
	return map[string]any{"async": true, "items": items}
}
