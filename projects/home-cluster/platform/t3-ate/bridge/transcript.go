package bridge

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

const (
	maxTranscriptBytes = 256 << 20 // after decompression
	maxTranscriptLine  = 4 << 20   // a longer line is left out
	maxToolText        = 2 << 10   // of one tool input or output
	maxPromptText      = 64 << 10
)

// transcriptLine is one line of the output of `claude --output-format
// stream-json` or of `codex exec --json`. turn-agent's runner.go reads the same
// formats.
type transcriptLine struct {
	Type   string  `json:"type"`
	Parent *string `json:"parent_tool_use_id"` // set in the messages of a Claude subagent

	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Result string `json:"result"`

	Item struct {
		ID        string          `json:"id"`
		Type      string          `json:"type"`
		Name      string          `json:"name"`
		Tool      string          `json:"tool"`
		Text      string          `json:"text"`
		Command   json.RawMessage `json:"command"`
		Arguments json.RawMessage `json:"arguments"`
		Output    string          `json:"aggregated_output"`
		Status    string          `json:"status"`
	} `json:"item"`
}

type transcriptBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

// decodeTranscript turns a gzipped transcript into the events of its turn. It
// reads line by line, because a transcript can be larger than the bridge's memory.
func decodeTranscript(r io.Reader, turnID string, onEvent func(protocol.TurnEvent) error) error {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("bridge: open transcript: %w", err)
	}
	defer zr.Close()
	lines := bufio.NewReaderSize(io.LimitReader(zr, maxTranscriptBytes), 64<<10)
	for {
		line, err := readTranscriptLine(lines)
		for _, ev := range transcriptEvents(line) {
			ev.TaskID = turnID
			if err := onEvent(ev); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("bridge: read transcript: %w", err)
		}
	}
}

// readTranscriptLine returns the next line, or nothing for a line that is too long.
func readTranscriptLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	tooLong := false
	for {
		part, err := r.ReadSlice('\n')
		if tooLong = tooLong || len(line)+len(part) > maxTranscriptLine; tooLong {
			line = nil
		} else {
			line = append(line, part...)
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, err
		}
	}
}

func transcriptEvents(raw []byte) []protocol.TurnEvent {
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return nil
	}
	var line transcriptLine
	if err := json.Unmarshal([]byte(text), &line); err != nil {
		if strings.HasPrefix(text, "{") {
			return nil // a shape that this version does not know
		}
		return []protocol.TurnEvent{{Type: protocol.EventText, Text: text}} // cli=command prints plain text
	}
	if line.Parent != nil && *line.Parent != "" {
		return nil
	}
	switch line.Type {
	case "assistant", "user":
		return messageEvents(line.Type, line.Message.Content)
	case "result":
		return textEvent(protocol.EventText, line.Result)
	case "item.started", "item.completed":
		return itemEvents(&line)
	}
	return nil
}

func messageEvents(role string, content json.RawMessage) []protocol.TurnEvent {
	var blocks []transcriptBlock
	if json.Unmarshal(content, &blocks) != nil {
		return nil
	}
	var out []protocol.TurnEvent
	for _, b := range blocks {
		switch {
		case b.Type == "tool_result":
			status := protocol.ToolStatusCompleted
			if b.IsError {
				status = protocol.ToolStatusFailed
			}
			out = append(out, protocol.TurnEvent{Type: protocol.EventToolResult, ToolCallID: b.ToolUseID, ToolStatus: status, ToolOutput: toolOutput(b.Content)})
		case role == "user":
			// The CLI writes its own reminders as text of the user.
		case b.Type == "text":
			out = append(out, textEvent(protocol.EventText, b.Text)...)
		case b.Type == "thinking":
			out = append(out, textEvent(protocol.EventThought, b.Thinking)...)
		case b.Type == "tool_use":
			out = append(out, toolCall(b.ID, b.Name, b.Input))
		}
	}
	return out
}

func itemEvents(line *transcriptLine) []protocol.TurnEvent {
	item := &line.Item
	completed := line.Type == "item.completed"
	switch item.Type {
	case "agent_message":
		if completed {
			return textEvent(protocol.EventText, item.Text)
		}
	case "reasoning":
		if completed {
			return textEvent(protocol.EventThought, item.Text)
		}
	case "command_execution", "mcp_tool_call", "function_call":
		name := item.Name
		if name == "" {
			name = item.Tool
		}
		if name == "" {
			name = item.Type
		}
		if !completed {
			input := item.Command
			if len(input) == 0 {
				input = item.Arguments
			}
			return []protocol.TurnEvent{toolCall(item.ID, name, input)}
		}
		status := protocol.ToolStatusCompleted
		if item.Status == "failed" {
			status = protocol.ToolStatusFailed
		}
		ev := protocol.TurnEvent{Type: protocol.EventToolResult, ToolCallID: item.ID, ToolName: name, ToolStatus: status}
		if item.Output != "" {
			ev.ToolOutput = clip(item.Output, maxToolText)
		}
		return []protocol.TurnEvent{ev}
	}
	return nil
}

func textEvent(kind, text string) []protocol.TurnEvent {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	return []protocol.TurnEvent{{Type: kind, Text: text}}
}

func toolCall(id, name string, input json.RawMessage) protocol.TurnEvent {
	ev := protocol.TurnEvent{Type: protocol.EventToolCall, ToolCallID: id, ToolName: name, ToolStatus: protocol.ToolStatusInProgress}
	if len(input) > maxToolText {
		ev.ToolInput = clip(string(input), maxToolText)
	} else if len(input) > 0 {
		ev.ToolInput = input
	}
	return ev
}

// toolOutput is the text of a tool result: a string, or a list of text blocks.
func toolOutput(content json.RawMessage) any {
	var text string
	if json.Unmarshal(content, &text) != nil {
		var blocks []transcriptBlock
		if json.Unmarshal(content, &blocks) != nil {
			return nil
		}
		var parts []string
		for _, b := range blocks {
			if b.Text != "" {
				parts = append(parts, b.Text)
			}
		}
		text = strings.Join(parts, "\n")
	}
	if text == "" {
		return nil
	}
	return clip(text, maxToolText)
}

func clip(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit] + "…"
}
