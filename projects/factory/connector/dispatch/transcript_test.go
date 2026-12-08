package dispatch_test

import (
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/dispatch"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
)

func TestClassify(t *testing.T) {
	cases := []struct{ state, msg, want string }{
		{kagent.StateFailed, "relay answered codex_login_required", dispatch.ClassCredential},
		{kagent.StateAuthRequired, "", dispatch.ClassCredential},
		{kagent.StateFailed, "HTTP 401 Unauthorized", dispatch.ClassCredential},
		{kagent.StateFailed, "usage_limit_reached: try again in 3h", dispatch.ClassQuota},
		{kagent.StateFailed, "HTTP 429 Too Many Requests", dispatch.ClassQuota},
		{kagent.StateFailed, "go test exited with status 1", dispatch.ClassEngineering},
		{kagent.StateFailed, "listening on port 4011 failed", dispatch.ClassEngineering},
		{kagent.StateFailed, "quota.go:12: undefined: x", dispatch.ClassEngineering},
		{kagent.StateFailed, "processed 1429 files then crashed", dispatch.ClassEngineering},
		{kagent.StateFailed, "upstream returned status 429", dispatch.ClassQuota},
		{kagent.StateFailed, "exceeded retry limit, last status: 429 Too Many Requests", dispatch.ClassQuota},
		// kagent v1.0.1's status for Codex 0.161.0's RetryLimit, with and
		// without a request ID (classify.go).
		{kagent.StateFailed, "Codex execution failed: exceeded retry limit, last status: 429 Too Many Requests", dispatch.ClassQuota},
		{kagent.StateFailed, "Codex execution failed: exceeded retry limit, last status: 429 Too Many Requests, request id: req_1", dispatch.ClassQuota},
		{kagent.StateFailed, "Codex error: usageLimitExceeded", dispatch.ClassQuota},
		{kagent.StateCanceled, "", dispatch.ClassCanceled},
	}
	for _, c := range cases {
		if got := dispatch.Classify(c.state, c.msg); got != c.want {
			t.Errorf("Classify(%s, %q) = %s, want %s", c.state, c.msg, got, c.want)
		}
	}
}

func TestEventsAreDeterministicAndChunked(t *testing.T) {
	long := strings.Repeat("é", 7000) // 14000 bytes
	task := &kagent.Task{History: []*kagent.Message{
		{MessageID: "u", Role: "ROLE_USER", Parts: []kagent.Part{{Text: "do it"}}},
		{MessageID: "a1", Role: "ROLE_AGENT", Parts: []kagent.Part{{Text: long}}},
		{MessageID: "a2", Role: "ROLE_AGENT", Parts: []kagent.Part{{Data: map[string]any{"x": 1}}}},
	}}
	ev := dispatch.Events(task)
	if len(ev) != 4 {
		t.Fatalf("events = %d, want start, two chunks, end", len(ev))
	}
	if ev[0].Type != "TEXT_MESSAGE_START" || ev[3].Type != "TEXT_MESSAGE_END" {
		t.Fatalf("events = %+v", ev)
	}
	if ev[1].Delta+ev[2].Delta != long || len(ev[1].Delta) > 12000 {
		t.Fatal("chunks do not reassemble the message within the delta limit")
	}
	if again := dispatch.Events(task); len(again) != len(ev) || again[1].Delta != ev[1].Delta {
		t.Fatal("events differ between renders")
	}
}

func TestOutputUsesLastNonToolNonThoughtTextArtifact(t *testing.T) {
	const thoughtKey = "kagent.dev/a2a/thought"
	task := &kagent.Task{
		Artifacts: []*kagent.Artifact{
			{ArtifactID: "a1", Parts: []kagent.Part{{Text: "Let me query factory-db first."}}},
			{ArtifactID: "a2", Parts: []kagent.Part{{
				Text:     "tool call noise",
				Metadata: map[string]any{kagent.PartTypeKey: kagent.PartToolCall},
			}}},
			{ArtifactID: "a3", Parts: []kagent.Part{{
				Text:     "tool response noise",
				Metadata: map[string]any{kagent.PartTypeKey: kagent.PartToolResponse},
			}}},
			{ArtifactID: "a4", Parts: []kagent.Part{
				{Text: "internal reasoning", Metadata: map[string]any{thoughtKey: true}},
				{Text: `[{"title":"finding"}`},
				{Text: `]`},
			}},
			{ArtifactID: "a5", Parts: []kagent.Part{{
				Text:     "trailing thought only",
				Metadata: map[string]any{thoughtKey: true},
			}}},
			{ArtifactID: "a6", Parts: []kagent.Part{{Text: "   \n\t  "}}},
			nil,
		},
	}
	if got, want := dispatch.Output(task), `[{"title":"finding"}]`; got != want {
		t.Fatalf("Output = %q, want %q", got, want)
	}

	// Thought-only and tool-only artifacts yield an empty answer.
	empty := &kagent.Task{
		Artifacts: []*kagent.Artifact{
			{ArtifactID: "t1", Parts: []kagent.Part{{Text: "thinking", Metadata: map[string]any{thoughtKey: true}}}},
			{ArtifactID: "t2", Parts: []kagent.Part{{Text: "call", Metadata: map[string]any{kagent.PartTypeKey: kagent.PartToolCall}}}},
		},
	}
	if got := dispatch.Output(empty); got != "" {
		t.Fatalf("thought/tool-only Output = %q, want empty", got)
	}

	// Status message and history agent messages still take precedence over artifacts.
	task.History = []*kagent.Message{
		{MessageID: "u1", Role: "ROLE_USER", Parts: []kagent.Part{{Text: "prompt"}}},
		{MessageID: "a1", Role: "ROLE_AGENT", Parts: []kagent.Part{{Text: "history answer"}}},
	}
	if got := dispatch.Output(task); got != "history answer" {
		t.Fatalf("history Output = %q, want history answer", got)
	}
	task.Status.Message = &kagent.Message{Parts: []kagent.Part{{Text: "status answer"}}}
	if got := dispatch.Output(task); got != "status answer" {
		t.Fatalf("status Output = %q, want status answer", got)
	}
}
