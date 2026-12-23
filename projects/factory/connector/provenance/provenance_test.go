package provenance

import (
	"strings"
	"testing"
)

func TestRecordNeedsEachInput(t *testing.T) {
	valid := Record{
		Model:           "model",
		ReasoningEffort: "high",
		Arm:             "control",
		BaseSHA:         strings.Repeat("a", 40),
		PromptHash:      strings.Repeat("b", 64),
		TaskClass:       "unclassified",
	}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Record){
		"no model":          func(r *Record) { r.Model = " " },
		"no effort":         func(r *Record) { r.ReasoningEffort = "" },
		"no arm":            func(r *Record) { r.Arm = "" },
		"short commit":      func(r *Record) { r.BaseSHA = r.BaseSHA[:12] },
		"branch as commit":  func(r *Record) { r.BaseSHA = "main" },
		"short prompt hash": func(r *Record) { r.PromptHash = r.PromptHash[:40] },
		"no task class":     func(r *Record) { r.TaskClass = "" },
	} {
		t.Run(name, func(t *testing.T) {
			r := valid
			change(&r)
			if r.Validate() == nil {
				t.Fatalf("%+v passed", r)
			}
		})
	}
}
