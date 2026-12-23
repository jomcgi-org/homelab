package acp

import (
	"slices"
	"strings"
	"testing"
)

// The blocks that T3 Code puts around a message: notes before it, and a block about itself at the end.
const (
	appNote = `<external_diagnostics updated_at="2026-12-23T08:00:00Z">two errors</external_diagnostics>`
	aboutT3 = "<runtime_info>You are running in T3 Code.</runtime_info>\n\n<pull_request_linking>Link it.</pull_request_linking>\nReport problems with t3_feedback."
)

// firstMessage wraps a message like T3 Code does at the start of a thread.
func firstMessage(message string) string {
	return "<t3_code_instructions>\nBe brief.\n</t3_code_instructions>\n\n<user_request>\n" + message + "\n</user_request>"
}

func texts(blocks ...string) []ContentBlock {
	out := make([]ContentBlock, len(blocks))
	for i, text := range blocks {
		out[i] = ContentBlock{Type: "text", Text: text}
	}
	return out
}

func TestReadPrompt(t *testing.T) {
	image := []ContentBlock{{Type: "image", Data: "aGk="}}
	file := func(text string) ContentBlock {
		return ContentBlock{Type: "resource", Resource: &EmbeddedResource{URI: "file:///a.go", Text: text}}
	}
	for _, tc := range []struct {
		name                string
		blocks              []ContentBlock
		message, appContext string
	}{
		{"a message", texts(" go\n", aboutT3), "go", ""},
		{"the first message of a thread", texts(appNote, appNote, firstMessage("go"), aboutT3), "go", appNote + "\n\n" + appNote},
		{"only an image", slices.Concat(texts(appNote), image, texts(aboutT3)), "", appNote},
		{"a note and a message", texts(appNote, "go"), "go", appNote},
		{"one block with each section", texts(firstMessage("go") + " <runtime_info>x</runtime_info>"), "go", ""},
		{"a message that names a tag", texts("why does <runtime_info> show up twice?"), "why does <runtime_info> show up twice?", ""},
		{"a message with a section", texts("does <runtime_info>x</runtime_info> help?", aboutT3), "does <runtime_info>x</runtime_info> help?", ""},
		{"a message that starts with a section", texts(appNote, "<runtime_info>x</runtime_info> go"), "<runtime_info>x</runtime_info> go", appNote},
		{"a message about the wrapper", texts(firstMessage("why <user_request>a</user_request> <runtime_info>?"), aboutT3), "why <user_request>a</user_request> <runtime_info>?", ""},
		{"a wrapper in the first message", texts(firstMessage(firstMessage("go")), aboutT3), firstMessage("go"), ""},
		{"half of a wrapper", texts("<user_request>go</user_request>"), "<user_request>go</user_request>", ""},
		{"text after a wrapper", texts(firstMessage("go") + " on"), firstMessage("go") + " on", ""},
		{"a message that is a note", texts(appNote), appNote, ""},
		{"a note after the message", texts("go", appNote, aboutT3), "go\n\n" + appNote, ""},
		{"a note without a key", texts("<external_>x</external_>", "go"), "<external_>x</external_>\n\ngo", ""},
		{"half of a note", texts("<external_", "go"), "<external_\n\ngo", ""},
		{"a note with another end", texts("<external_a>x</external_b>", "go"), "<external_a>x</external_b>\n\ngo", ""},
		{"files and links", []ContentBlock{
			file("package a"), file(""),
			{Type: "resource", Resource: &EmbeddedResource{Text: "x"}},
			{Type: "resource_link", URI: "https://example.com", Title: "Docs", Description: "read this"},
			{Type: "resource_link", Name: "Notes"},
		}, "--- file:///a.go ---\npackage a\n\n--- file:///a.go ---\n\n\n--- embedded-resource ---\nx\n\n[Resource: Docs](https://example.com) — read this\n\n[Resource: Notes]", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := readPrompt(tc.blocks)
			if err != nil {
				t.Fatal(err)
			}
			if p.message != tc.message || p.appContext != tc.appContext {
				t.Errorf("message %q, app context %q\nwant    %q, %q", p.message, p.appContext, tc.message, tc.appContext)
			}
		})
	}
}

func TestContentThatTheAgentCannotRead(t *testing.T) {
	file := func(mimeType string) ContentBlock {
		return ContentBlock{Type: "resource", Resource: &EmbeddedResource{URI: "file:///r", MimeType: mimeType, Blob: "aGk="}}
	}
	const refused = "a prompt can have only text and images, so the agent cannot get "
	for _, tc := range []struct {
		block ContentBlock
		want  string
	}{
		{file("Image/png"), ""},
		{file("application/pdf"), refused + "file:///r application/pdf"},
		{ContentBlock{Type: "resource", Resource: &EmbeddedResource{URI: "file:///r", MimeType: "image/png", Blob: "%"}}, `invalid image "file:///r": illegal base64 data at input byte 0`},
		{ContentBlock{Type: "audio", MimeType: "audio/wav"}, refused + "audio audio/wav"},
		{ContentBlock{Type: "hologram"}, refused + "hologram"},
		{ContentBlock{Type: "resource"}, "a resource block has no resource"},
		{ContentBlock{Type: "image", Name: "a.png", Data: "%"}, `invalid image "a.png": illegal base64 data at input byte 0`},
	} {
		p, err := readPrompt(append(texts("read this"), tc.block))
		got := ""
		if err != nil {
			got = err.Error()
		}
		if got != tc.want || err == nil && (len(p.turn.Images) != 1 || string(p.turn.Images[0].Data) != "hi") {
			t.Errorf("%s: error %q, want %q; images %+v", tc.block.Type, got, tc.want, p.turn.Images)
		}
	}
}

// FuzzReadPrompt wraps a message in the blocks of T3 Code. Each word must reach the agent, and the
// message must come out as the user typed it.
func FuzzReadPrompt(f *testing.F) {
	for _, message := range []string{
		"", "go", " go\n", "/ate-steer go", "why does <runtime_info> show up twice?", "<user_request>x</user_request>",
		"</t3_code_instructions>", "a <runtime_info>x</runtime_info> b", "restart the server", "suspend sync",
	} {
		f.Add(message, true, true)
		f.Add(message, false, false)
	}
	f.Fuzz(func(t *testing.T, message string, first, noted bool) {
		block := message
		if first {
			block = firstMessage(message)
		}
		all := []string{block, aboutT3}
		if noted {
			all = slices.Insert(all, 0, appNote)
		}
		p, err := readPrompt(texts(all...))
		if err != nil {
			t.Fatal(err)
		}
		if want := strings.Join(nonBlank(all), "\n\n"); p.turn.Text != want {
			t.Errorf("the agent of the thread gets %q, want %q", p.turn.Text, want)
		}
		if cmd, _, ok := plainCommand(p.message); ok && len(strings.Fields(p.message)) > 2 {
			t.Errorf("%q is the command %s", p.message, cmd)
		}
		if cmd, args, ok := parseSlashCommand(p.message); ok {
			if after := strings.TrimPrefix(p.message, strings.Fields(p.message)[0]); args != strings.TrimSpace(after) {
				t.Errorf("%q is /%s with the arguments %q", p.message, cmd, args)
			}
		}
		if !first && promptEnvelope.MatchString(strings.TrimSpace(message)) || strings.Contains(message, "<external_") {
			return // it looks like a block of T3 Code
		}
		if p.message != strings.TrimSpace(message) {
			t.Errorf("message %q, want %q", p.message, strings.TrimSpace(message))
		}
	})
}

// nonBlank drops empty blocks, like readPrompt does.
func nonBlank(blocks []string) []string {
	return slices.DeleteFunc(slices.Clone(blocks), func(text string) bool { return text == "" })
}
