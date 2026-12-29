package criteria

import (
	"slices"
	"testing"
)

func TestReadSubtaskAndNativeChecklists(t *testing.T) {
	const description = "**Done when**\r\n- [ ] first\r\n  continued\r\n\r\nAreas: area:projects/factory\r\n\r\n<!-- factory-subtask: goal-check-functions -->\r\n"
	lists := []Checklist{
		{Title: "Done when", Items: []ChecklistItem{{"second"}, {"third"}}},
		{Title: "Also done when", Items: []ChecklistItem{{"ignore"}}},
		{Title: "Done when", Items: []ChecklistItem{{"fourth"}}},
	}
	lines, state := Read(description, lists)
	if state != Readable || !slices.Equal(lines, []string{"first continued", "second", "third", "fourth"}) {
		t.Fatalf("Read = %q, %v", lines, state)
	}
	if len(Parse(description, false)) != 0 || HasAdmissionItem(description) {
		t.Fatal("the v1 reader accepted an HTML comment")
	}
	lines, state = Read("No heading", lists)
	if state != Readable || !slices.Equal(lines, []string{"second", "third", "fourth"}) {
		t.Fatalf("native checklists = %q, %v", lines, state)
	}
}

func TestReadListState(t *testing.T) {
	const heading = "## Done when:\n"
	const marker = "<!-- factory-subtask: valid -->"
	for _, tc := range []struct {
		text string
		want ListState
	}{
		{"No list", NoList},
		{"    Done when\n- example", NoList},
		{"<!-- note -->", NoList},
		{heading, Unreadable},
		{heading + "1. one\n3. three", Unreadable},
		{heading + "- a\n<!-- other -->\n" + marker, Unreadable},
		{heading + "- a\n" + marker + "\nmore", Unreadable},
		{heading + "- a\n" + marker + "\n" + marker, Unreadable},
		{heading + "- a\n<!-- factory-subtask: x --> <b> -->", Unreadable},
		{heading + "- a " + marker, Unreadable},
		{heading + "- a\n<div>", Unreadable},
		{"Acceptance criteria:\r- yes", Readable},
	} {
		_, state := Read(tc.text, nil)
		if state != tc.want {
			t.Errorf("Read(%q) = %v, want %v", tc.text, state, tc.want)
		}
	}
	lists := []Checklist{{Title: "Done when", Items: []ChecklistItem{{"native"}}}}
	if _, state := Read(heading+"- <b>other</b>", lists); state != Unreadable {
		t.Fatal("a native checklist hid an unreadable list")
	}
}
