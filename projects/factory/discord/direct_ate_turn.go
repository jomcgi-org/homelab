package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/bosun/stream"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
)

// A direct turn is one headless call of Claude Code on a Substrate actor. The
// turn agent there (projects/factory/v2/turn-agent) runs the assignment's
// command and posts what it prints as events:
//
//	bridge -> grant + assignment -> turn agent -> claude -> broker -> model
//	bridge <- events <- factory-artifacts <- turn agent
//
// The command gives the model no tools, no MCP servers and no skills, and
// attaches no file that the prompt names. Text from Discord can change what an
// answer says, and nothing else.
const (
	// maxTurnPrompt is the longest argument that Linux and gVisor pass to a
	// new process.
	maxTurnPrompt = 128<<10 - 1
	// turnMaxSpend caps what a turn's model calls cost, in micro-dollars.
	turnMaxSpend = 2_000_000
	// grantMargin is how long a turn's grant outlives its deadline.
	grantMargin = time.Minute
)

// assignment is what the turn agent runs for prompt.
func (p DirectAtePool) assignment(prompt string, timeout time.Duration) (*directATEAssignment, error) {
	if p.Model == "" {
		return nil, &AgentUnavailable{Step: "pool has no model", Err: errors.New(p.Atespace + "/" + p.Pool)}
	}
	// Claude Code attaches the file behind an `@/path`, and copies other
	// `@names` into a system message. A prompt holds Discord text as JSON,
	// where this escape is the same character.
	prompt = strings.ReplaceAll(prompt, "@", `\u0040`)
	if len(prompt) > maxTurnPrompt {
		return nil, fmt.Errorf("discord: prompt of %d bytes is over %d", len(prompt), maxTurnPrompt)
	}
	return &directATEAssignment{
		CLI:   "claude",
		Model: p.Model,
		// invariant: HOME-2535-1
		Command: []string{
			"claude", "--print", "--output-format", "json",
			"--model", p.Model, "--effort", p.Effort, "--max-turns", "1",
			"--system-prompt", p.SystemPrompt,
			"--strict-mcp-config", "--disable-slash-commands", "--tools", "",
			"--", prompt,
		},
		Env: map[string]string{
			// Else Claude Code asks again after the safety filter refused, and
			// the bridge does not learn that it did.
			"CLAUDE_CODE_DISABLE_REFUSAL_RETRY":    "1",
			"CLAUDE_CODE_DISABLE_REFUSAL_FALLBACK": "1",
			"CLAUDE_CODE_MAX_OUTPUT_TOKENS":        "32000",
			"CLAUDE_CODE_MAX_RETRIES":              "3",
		},
		Interactive:        true, // Else the turn agent posts no events.
		MaxLifetimeSeconds: int(timeout / time.Second),
	}, nil
}

// turnOutput collects the events of one turn.
type turnOutput struct {
	// text is the command's result: the answer, or why there is none.
	text  string
	usage struct {
		Input         int64 `json:"input_tokens"`
		CacheCreation int64 `json:"cache_creation_input_tokens"`
		CacheRead     int64 `json:"cache_read_input_tokens"`
		Output        int64 `json:"output_tokens"`
	}
	exit struct {
		Code     int  `json:"exit_code"`
		TimedOut bool `json:"timed_out"`
	}
}

func (o *turnOutput) add(ev stream.Event) error {
	switch ev.Type {
	case "text":
		o.text = strings.TrimSpace(ev.Text)
	case "usage":
		_ = json.Unmarshal(ev.Payload, &o.usage)
	case "done":
		o.exit.Code = -1 // An unreadable exit is a failure.
		_ = json.Unmarshal(ev.Payload, &o.exit)
	}
	return nil
}

// answer is the answer of a turn that is done, or why the turn failed.
func (o *turnOutput) answer() (string, error) {
	switch {
	case o.exit.TimedOut:
		return "", fmt.Errorf("discord: the agent ran out of time: %w", context.DeadlineExceeded)
	case o.exit.Code != 0:
		return "", &TurnFailure{State: kagent.StateFailed, Message: o.failure()}
	case o.text == "":
		return "", &TurnFailure{State: kagent.StateFailed, Message: "no answer"}
	}
	return o.text, nil
}

var (
	// apiStatus is the HTTP status in Claude Code's report of a refused
	// request: `API Error: 403 {"error":"claude_model_denied"}` or
	// `API Error: Request rejected (429) · {"error":"claude_quota_warning"}`.
	apiStatus = regexp.MustCompile(`API Error: (?:Request rejected \()?([1-5][0-9]{2})\b`)
	// brokerCode is the broker's reason in that report.
	brokerCode = regexp.MustCompile(`"error":"([a-z0-9_]{1,40})"`)
)

// failure names why the command failed. It holds a reason code, an HTTP status
// and the broker's code, or the exit code, and no other part of the text.
func (o *turnOutput) failure() string {
	status := apiStatus.FindStringSubmatch(o.text)
	switch {
	case strings.Contains(o.text, "https://www.anthropic.com/legal/aup"),
		strings.Contains(o.text, "content filtering policy"):
		return ReasonContentPolicy // The provider refused the prompt or the answer.
	case status != nil:
		msg := "HTTP " + status[1]
		if code := brokerCode.FindStringSubmatch(o.text); code != nil {
			msg += " " + code[1]
		}
		return msg
	case strings.Contains(o.text, "API Error: "):
		return FailUpstreamError
	}
	return "claude exited " + strconv.Itoa(o.exit.Code)
}

// tokens is the turn's token use for its log line. The input includes what the
// provider's cache served.
func (o *turnOutput) tokens() []slog.Attr {
	u := o.usage
	return []slog.Attr{
		slog.Int64("input_tokens", u.Input+u.CacheCreation+u.CacheRead),
		slog.Int64("output_tokens", u.Output),
	}
}
