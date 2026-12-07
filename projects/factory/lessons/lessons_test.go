package lessons

import (
	"encoding/json"
	"strings"
	"testing"
)

const head = "0123456789abcdef0123456789abcdef01234567"

func TestSplitsListAndLegacyLines(t *testing.T) {
	answer := "Done.\nPR #1 opened.\n" + `{"head":"` + head + `","lessons":[{"kind":"code","text":"Gazelle needs X."},{"kind":"tool-usage","tool":"mandoline","subcommand":"find","text":"find --lang go is 5x faster."}]}`
	rest, f := Split(answer)
	if rest != "Done.\nPR #1 opened." {
		t.Fatalf("rest %q", rest)
	}
	if f.CodeText() != "Gazelle needs X." || len(f.Of(ToolUsage)) != 1 {
		t.Fatalf("field %+v", f)
	}
	_, legacy := Split("ok\n" + `{"lesson":"Old shape.","head":"` + head + `"}`)
	if legacy.CodeText() != "Old shape." {
		t.Fatalf("legacy %+v", legacy)
	}
}

func TestKeepsAnswersThatAreNotLessonLines(t *testing.T) {
	for _, answer := range []string{
		`[{"title":"proposal"}]`,
		`{"proposals":[],"lessons":[{"kind":"code","text":"x"}]}`,
		"plain text",
		`{"lessons":[]}`,
	} {
		if rest, f := Split(answer); rest != answer || len(f.Lessons) != 0 {
			t.Errorf("%q: rest %q field %+v", answer, rest, f)
		}
	}
}

func TestDropsInvalidLessons(t *testing.T) {
	long := strings.Repeat("a", MaxToolBytes+1)
	l := map[string]any{"lessons": []map[string]string{
		{"kind": "code", "text": "no head"},
		{"kind": "tool-usage", "tool": "mandoline", "subcommand": "MySecretFunction", "text": "x"},
		{"kind": "tool-usage", "tool": "Bad Tool", "text": "x"},
		{"kind": "tool-usage", "tool": "bazel", "text": long},
		{"kind": "secret", "text": "x"},
		{"kind": "tool-usage", "tool": "bazel", "subcommand": "test", "text": "keep me"},
	}}
	b, _ := json.Marshal(l)
	_, f := Split(string(b))
	if f.InvalidToolLessons != 3 || len(f.Lessons) != 1 || f.Lessons[0].Text != "keep me" {
		t.Fatalf("%+v", f)
	}
}

func TestCapsLessonCount(t *testing.T) {
	var xs []map[string]string
	for i := 0; i < MaxItems+3; i++ {
		xs = append(xs, map[string]string{"kind": "tool-usage", "tool": "gh", "text": "lesson"})
	}
	b, _ := json.Marshal(map[string]any{"lessons": xs})
	if _, f := Split(string(b)); len(f.Lessons) != MaxItems || f.ExcessToolLessons != 3 {
		t.Fatalf("%d lessons", len(f.Lessons))
	}
}

func TestToolRetainTagsEachLesson(t *testing.T) {
	_, f := Split(`{"lessons":[{"kind":"tool-usage","tool":"mandoline","subcommand":"outline","text":"Starlark is not parsed."},{"kind":"tool-usage","tool":"gh","text":"Use --json."}]}`)
	body := f.ToolRetain("tool-usage/planner/triage/r9", "planner", "schedule:triage")
	items := body["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("%+v", body)
	}
	first := items[0].(map[string]any)
	if first["document_id"] != "tool-usage/planner/triage/r9/1" {
		t.Fatalf("%+v", first)
	}
	tags := strings.Join(first["tags"].([]string), ",")
	if tags != "kind:tool-usage,tool:mandoline,role:planner,trust:checked,subcommand:outline,schedule:triage" {
		t.Fatalf("tags %s", tags)
	}
	if (Field{}).ToolRetain("x", "coder") != nil {
		t.Fatal("empty field made a body")
	}
}
