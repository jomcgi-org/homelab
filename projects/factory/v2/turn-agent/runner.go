package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// ExecResult summarizes one CLI or command execution.
type ExecResult struct {
	ExitCode         int
	TimedOut         bool
	Aborted          bool // The control plane aborted the turn.
	Duration         time.Duration
	TranscriptGz     []byte
	Usage            UsageSummary
	FinalText        string
	DetectedSession  string
	InspectedFiles   []string
	ToolsExecuted    []string
	LastToolOutputs  []string
	StderrExcerpt    string
	GracefulShutdown bool
}

// stopGrace is the time from SIGTERM to SIGKILL, and drainGrace the time from
// there to the close of the output, which an orphan of the CLI can hold open.
// They are variables for the tests.
var (
	stopGrace  = 10 * time.Second
	drainGrace = 2 * time.Second
)

// abortedExitCode is the exit code of an aborted turn whose CLI ended with 0, so
// that no reader takes its output as a result. It is 128 + SIGTERM.
const abortedExitCode = 143

// defaultLifetimeSeconds is the lifetime of a turn without a limit of its own.
const defaultLifetimeSeconds = 300

// GracefulDeadline computes the CLI execution budget leaving 90s for
// checkpoint validation, artifact capture, and blob upload. When
// maxLifetimeSeconds <= 120s, it clamps sensibly so short test/spike turns
// still have useful execution headroom plus clean upload time.
func GracefulDeadline(maxLifetimeSeconds int) time.Duration {
	if maxLifetimeSeconds <= 0 {
		maxLifetimeSeconds = defaultLifetimeSeconds
	}
	if maxLifetimeSeconds > 120 {
		return time.Duration(maxLifetimeSeconds-90) * time.Second
	}
	if maxLifetimeSeconds <= 5 {
		if maxLifetimeSeconds <= 2 {
			return 1 * time.Second
		}
		return time.Duration(maxLifetimeSeconds-2) * time.Second
	}
	margin := maxLifetimeSeconds / 4
	if margin < 15 {
		margin = 15
	}
	budget := maxLifetimeSeconds - margin
	if budget < 10 {
		budget = 10
		if budget >= maxLifetimeSeconds {
			budget = maxLifetimeSeconds - 2
		}
	}
	return time.Duration(budget) * time.Second
}

// cliUsesStdinPrompt reports whether BuildCLICommand expects assignment.Prompt
// to be streamed over stdin rather than passed as a CLI argument (preventing
// Linux/gVisor MAX_ARG_STRLEN E2BIG failures on prompts > 128 KiB).
func cliUsesStdinPrompt(a *Assignment) bool {
	if a == nil || len(a.Command) > 0 {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(a.CLI)) {
	case "claude", "codex":
		return true
	default:
		return false
	}
}

func resolveSessionMeshURL(a *Assignment) (string, error) {
	return resolveServiceURL(a, "SESSION_MESH_URL")
}

func resolveFactoryRunURL(a *Assignment) (string, error) {
	return resolveServiceURL(a, "FACTORY_RUN_URL")
}

// resolveServiceURL reads a variable from the turn assignment or process
// environment and validates it as an http(s) URL with a non-empty host.
func resolveServiceURL(a *Assignment, name string) (string, error) {
	raw := ""
	if a != nil {
		raw = strings.TrimSpace(a.Env[name])
	}
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv(name))
	}
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.TrimSpace(u.Hostname()) == "" {
		return "", fmt.Errorf("invalid %s %q: expected http(s) URL with host", name, raw)
	}
	return raw, nil
}

// reviewerClaudeArgs keep the change under review from the CLI. Its checkout can
// have hooks, MCP servers, skills and instructions in /workspace, and Claude Code
// would run or follow them. The reviewer needs only the tools that read. Without
// Bash, Claude Code also drops Monitor and offers Glob and Grep.
var reviewerClaudeArgs = []string{
	"--setting-sources", "user",
	"--strict-mcp-config",
	"--disallowedTools", "Bash,Edit,Write,NotebookEdit",
}

func isReviewer(a *Assignment) bool {
	return strings.EqualFold(strings.TrimSpace(a.Role), "reviewer")
}

// BuildCLICommand constructs the argv for the configured CLI ("claude",
// "codex", or "command"). An explicit non-empty a.Command slice always runs
// directly so custom turns and verification probes work cleanly. For "claude"
// and "codex", the prompt is delivered via stdin instead of argv so large
// prompts never hit E2BIG.
func BuildCLICommand(a *Assignment) (string, []string, error) {
	if len(a.Command) > 0 {
		if strings.TrimSpace(a.Command[0]) == "" {
			return "", nil, errors.New("command requires non-empty command[0]")
		}
		return a.Command[0], a.Command[1:], nil
	}
	switch strings.ToLower(strings.TrimSpace(a.CLI)) {
	case "claude":
		args := []string{
			"-p",
			"--dangerously-skip-permissions",
			"--output-format", "stream-json",
			"--verbose",
		}
		if a.Resume && a.SessionID != "" {
			args = append(args, "--resume", a.SessionID)
		}
		if a.Model != "" {
			args = append(args, "--model", a.Model)
		}
		if a.MaxTurns > 0 {
			args = append(args, "--max-turns", fmt.Sprintf("%d", a.MaxTurns))
		}
		if mcpPath := strings.TrimSpace(a.MCPConfigPath); mcpPath != "" {
			args = append(args, "--mcp-config", mcpPath)
		}
		if a.TrustHooks {
			// The seed settings disable all hooks. A resident turn needs the inbox
			// hook that it writes itself, and this flag wins over the settings file.
			args = append(args, "--settings", `{"disableAllHooks":false}`)
		}
		if isReviewer(a) {
			args = append(args, reviewerClaudeArgs...)
		}
		return "claude", args, nil

	case "codex":
		// A Codex reviewer has no such limits: this flag also turns off its
		// read-only sandbox, and no test shows that sandbox inside gVisor. gVisor
		// and the egress policy hold it. The deployed reviewer is Claude.
		var args []string
		if a.Resume && a.SessionID != "" {
			args = []string{"exec", "resume", "--dangerously-bypass-approvals-and-sandbox", "--json", "--skip-git-repo-check"}
		} else {
			args = []string{"exec", "--dangerously-bypass-approvals-and-sandbox", "--json", "--skip-git-repo-check"}
		}
		if a.TrustHooks {
			// Codex skips a hook that no person approved. Only a resident turn
			// sets this, for the inbox hook that it writes itself.
			args = append(args, "--dangerously-bypass-hook-trust")
		}
		baseURL := strings.TrimSpace(a.Env["OPENAI_BASE_URL"])
		if baseURL == "" {
			baseURL = strings.TrimSpace(os.Getenv("OPENAI_BASE_URL"))
		}
		if baseURL != "" {
			args = append(args, "-c", fmt.Sprintf("model_providers.broker.base_url=%q", baseURL))
		}
		if effort := strings.TrimSpace(a.ReasoningEffort); effort != "" {
			args = append(args, "-c", fmt.Sprintf("model_reasoning_effort=%q", effort))
		}
		meshURL, err := resolveSessionMeshURL(a)
		if err != nil {
			return "", nil, err
		}
		if meshURL != "" {
			// Substrate's atenet-egress replaces existing headers via
			// replace_headers, so send the x-mesh-authorization placeholder
			// (never Authorization) and hold zero real credentials.
			args = append(
				args,
				"-c", fmt.Sprintf("mcp_servers.session_mesh.url=%q", meshURL),
				"-c", fmt.Sprintf("mcp_servers.session_mesh.http_headers.x-mesh-authorization=%q", actorJWTPlaceholder),
			)
		}
		factoryRunURL, err := resolveFactoryRunURL(a)
		if err != nil {
			return "", nil, err
		}
		if factoryRunURL != "" {
			args = append(
				args,
				"-c", fmt.Sprintf("mcp_servers.factory_run.url=%q", factoryRunURL),
				"-c", fmt.Sprintf("mcp_servers.factory_run.http_headers.Authorization=%q", factoryRunPlaceholder),
			)
		}
		if t3URL := strings.TrimSpace(a.T3MCPURL); t3URL != "" {
			args = append(args, "-c", fmt.Sprintf("mcp_servers.t3_code.url=%q", t3URL))
		}
		if a.Model != "" {
			args = append(args, "--model", a.Model)
		}
		if a.Resume && a.SessionID != "" {
			args = append(args, a.SessionID, "-")
		} else {
			args = append(args, "-")
		}
		return "codex", args, nil

	case "command":
		if len(a.Command) == 0 || strings.TrimSpace(a.Command[0]) == "" {
			return "", nil, errors.New("cli=command requires non-empty command argv")
		}
		return a.Command[0], a.Command[1:], nil

	default:
		return "", nil, fmt.Errorf("unsupported cli %q (expected claude, codex, or command)", a.CLI)
	}
}

// ExecuteTurnCommand runs the configured CLI/command in workspaceDir, tees
// stdout to gzipped transcript.jsonl.gz, posts incremental stream events
// non-blockingly to POST /v1/events, and emits periodic POST /v1/progress
// heartbeats until the process exits or hits the graceful deadline. With
// assignment.StopOnAbort it also stops the process when a heartbeat shows that
// the control plane aborted the turn.
func ExecuteTurnCommand(
	ctx context.Context,
	assignment *Assignment,
	workspaceDir string,
	extraEnv []string,
	budget time.Duration,
	heartbeatInterval time.Duration,
	client *ArtifactsClient,
) (*ExecResult, error) {
	bin, args, err := BuildCLICommand(assignment)
	if err != nil {
		return nil, err
	}
	if heartbeatInterval <= 0 {
		heartbeatInterval = 15 * time.Second
	}

	cmd := exec.Command(bin, args...)
	cmd.Dir = workspaceDir
	cmd.Env = mergeEnv(os.Environ(), extraEnv, assignment.Env)
	if assignment.historyDir != "" {
		if err := protectHistory(cmd, assignment.historyDir); err != nil {
			return nil, err
		}
	}
	if cliUsesStdinPrompt(assignment) {
		cmd.Stdin = strings.NewReader(assignment.Prompt)
	}

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderrBuf, limit: 64 * 1024}

	start := time.Now()
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", bin, err)
	}

	// Best-effort non-blocking stream event dispatcher (interactive turns only so
	// autonomous batch turns do not spam factory-artifacts' SSE hub).
	var seq atomic.Int64
	eventCh := make(chan StreamEvent, 128)
	var eventWG sync.WaitGroup
	streamEvents := client != nil && assignment.Interactive
	if streamEvents {
		eventWG.Add(1)
		go func() {
			defer eventWG.Done()
			for evt := range eventCh {
				evCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = client.PostEvent(evCtx, evt)
				cancel()
			}
		}()
	}
	emitEvent := func(evt StreamEvent) {
		if !streamEvents {
			return
		}
		evt.TurnID = assignment.TurnID
		evt.Seq = seq.Add(1)
		if evt.Timestamp == "" {
			evt.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
		}
		select {
		case eventCh <- evt:
		default:
			// Drop incremental interactive event rather than blocking CLI stdout.
		}
	}

	// Emit an initial progress heartbeat immediately once the actor process
	// starts so factory-artifacts clears source="pending" demand as soon as
	// the actor is placed, then continue periodic heartbeats while running.
	abortCh := make(chan struct{})
	hbCtx, hbCancel := context.WithCancel(ctx)
	var hbWG sync.WaitGroup
	if client != nil {
		hbWG.Add(1)
		go func() {
			defer hbWG.Done()
			var abort sync.Once
			sendProgress := func() {
				pCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				generation, err := client.PostProgress(pCtx, ProgressReport{
					TurnID:    assignment.TurnID,
					Phase:     "running",
					Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
				})
				cancel()
				if err == nil && assignment.StopOnAbort && generation > assignment.AbortGeneration {
					abort.Do(func() { close(abortCh) })
				}
			}
			sendProgress()
			ticker := time.NewTicker(heartbeatInterval)
			defer ticker.Stop()
			for {
				select {
				case <-hbCtx.Done():
					return
				case <-ticker.C:
					sendProgress()
				}
			}
		}()
	}

	// Watchdog of the deadline and of an abort: SIGTERM first, then SIGKILL.
	var timedOut, aborted, stopping atomic.Bool
	doneCh := make(chan struct{})
	var watchdogWG sync.WaitGroup
	watchdogWG.Add(1)
	go func() {
		defer watchdogWG.Done()
		timer := time.NewTimer(budget)
		defer timer.Stop()
		select {
		case <-doneCh:
			return
		case <-ctx.Done():
		case <-timer.C:
			timedOut.Store(true)
		case <-abortCh:
			aborted.Store(true)
		}
		stopping.Store(true)
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-doneCh:
			return
		case <-time.After(stopGrace):
			_ = cmd.Process.Kill()
		}
		select {
		case <-doneCh:
		case <-time.After(drainGrace):
			_ = stdoutPipe.Close()
		}
	}()

	// Tee stdout to gzipped transcript and parse stream events.
	var transcriptBuf bytes.Buffer
	gw := gzip.NewWriter(&transcriptBuf)
	acc := newStreamAccumulator(assignment)

	scanner := bufio.NewScanner(stdoutPipe)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		_, _ = gw.Write(line)
		_, _ = gw.Write([]byte("\n"))
		for _, evt := range acc.ConsumeLine(line) {
			emitEvent(evt)
		}
	}
	_ = gw.Close()

	cmd.WaitDelay = drainGrace // An orphan can hold stderr open too.
	waitErr := cmd.Wait()
	close(doneCh)
	watchdogWG.Wait()
	hbCancel()
	hbWG.Wait()

	exitCode := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		switch {
		case errors.As(waitErr, &exitErr):
			exitCode = exitErr.ExitCode()
		case errors.Is(waitErr, exec.ErrWaitDelay) && cmd.ProcessState != nil:
			exitCode = cmd.ProcessState.ExitCode()
		default:
			exitCode = 1
		}
	}

	if aborted.Load() && exitCode == 0 {
		exitCode = abortedExitCode
	}

	duration := time.Since(start)
	acc.usage.DurationMS = duration.Milliseconds()
	emitEvent(StreamEvent{
		Type: "done",
		Payload: map[string]any{
			"exit_code":   exitCode,
			"timed_out":   timedOut.Load(),
			"aborted":     aborted.Load(),
			"duration_ms": duration.Milliseconds(),
		},
	})
	close(eventCh)
	eventWG.Wait()

	return &ExecResult{
		ExitCode:         exitCode,
		TimedOut:         timedOut.Load(),
		Aborted:          aborted.Load(),
		Duration:         duration,
		TranscriptGz:     transcriptBuf.Bytes(),
		Usage:            acc.usage,
		FinalText:        acc.finalText,
		DetectedSession:  acc.sessionID,
		InspectedFiles:   acc.SortedInspectedFiles(),
		ToolsExecuted:    acc.SortedToolsExecuted(),
		LastToolOutputs:  acc.LastToolOutputs(),
		StderrExcerpt:    strings.TrimSpace(stderrBuf.String()),
		GracefulShutdown: timedOut.Load() || aborted.Load(),
	}, nil
}

type streamAccumulator struct {
	usage          UsageSummary
	finalText      string
	sessionID      string
	inspectedFiles map[string]struct{}
	toolsExecuted  map[string]struct{}
	toolOutputs    []string
}

func newStreamAccumulator(a *Assignment) *streamAccumulator {
	return &streamAccumulator{
		usage: UsageSummary{
			CLI:           a.CLI,
			Model:         a.Model,
			ContextWindow: a.ContextWindow,
		},
		inspectedFiles: make(map[string]struct{}),
		toolsExecuted:  make(map[string]struct{}),
	}
}

func (s *streamAccumulator) ConsumeLine(raw []byte) []StreamEvent {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		// Non-JSON stdout (e.g. cli=command): emit as text.
		text := string(trimmed)
		s.finalText = text
		return []StreamEvent{{Type: "text", Text: text}}
	}

	if sid, ok := obj["session_id"].(string); ok && sid != "" {
		s.sessionID = sid
	}
	if tid, ok := obj["thread_id"].(string); ok && tid != "" && s.sessionID == "" {
		s.sessionID = tid
	}

	var events []StreamEvent
	typ, _ := obj["type"].(string)

	switch typ {
	case "assistant":
		s.usage.Turns++
		if msg, ok := obj["message"].(map[string]any); ok {
			if usageMap, ok := msg["usage"].(map[string]any); ok {
				s.recordUsage(usageMap)
				events = append(events, StreamEvent{Type: "usage", Payload: usageMap})
			}
			if blocks, ok := msg["content"].([]any); ok {
				for _, rawBlock := range blocks {
					m, ok := rawBlock.(map[string]any)
					if !ok {
						continue
					}
					events = append(events, s.consumeContentBlock(m)...)
				}
			}
		}

	case "user":
		if msg, ok := obj["message"].(map[string]any); ok {
			if blocks, ok := msg["content"].([]any); ok {
				for _, rawBlock := range blocks {
					m, ok := rawBlock.(map[string]any)
					if !ok {
						continue
					}
					events = append(events, s.consumeContentBlock(m)...)
				}
			}
		}

	case "result":
		// Claude repeats its last assistant text here.
		if text, ok := obj["result"].(string); ok && text != "" && text != s.finalText {
			s.finalText = text
			events = append(events, StreamEvent{Type: "text", Text: text})
		}
		if cost, ok := asFloat(obj["total_cost_usd"]); ok && cost > 0 {
			s.usage.CostUSD = cost
		}
		if usageMap, ok := obj["usage"].(map[string]any); ok {
			// Claude stream-json emits aggregate turn totals on "result" after
			// per-message "assistant" events; replace instead of double-counting.
			s.replaceUsage(usageMap)
			events = append(events, StreamEvent{Type: "usage", Payload: usageMap})
		}

	// Codex --json event shapes (item.started / item.completed / turn.completed).
	case "item.started", "item.completed":
		if item, ok := obj["item"].(map[string]any); ok {
			iType, _ := item["type"].(string)
			switch iType {
			case "agent_message":
				if text, ok := item["text"].(string); ok && text != "" {
					s.finalText = text
					events = append(events, StreamEvent{Type: "text", Text: text})
				}
			case "reasoning":
				if text, ok := item["text"].(string); ok && text != "" {
					events = append(events, StreamEvent{Type: "thought", Text: text})
				}
			case "command_execution", "mcp_tool_call", "function_call":
				id, _ := item["id"].(string)
				name, _ := item["name"].(string)
				if name == "" {
					name = iType
				}
				s.toolsExecuted[name] = struct{}{}
				if typ == "item.started" {
					input := make(map[string]any)
					for _, key := range []string{"command", "server", "tool", "arguments"} {
						if v, ok := item[key]; ok && v != nil && v != "" {
							input[key] = v
						}
					}
					events = append(events, StreamEvent{Type: "tool_call", ToolID: id, ToolName: name, Payload: boundedToolInput(input)})
				} else {
					out, _ := item["aggregated_output"].(string)
					if out != "" {
						s.recordToolOutput(summarizeToolOutput(id, out))
					}
					out = truncateUTF8(out, 512)
					events = append(events, StreamEvent{
						Type: "tool_result", ToolID: id, ToolName: name, Text: out,
						Payload: toolResultPayload(item["status"] == "failed", out),
					})
				}
			}
		}

	case "turn.completed":
		s.usage.Turns++
		if usageMap, ok := obj["usage"].(map[string]any); ok {
			// Claude stream-json emits aggregate turn totals on "result" after
			// per-message "assistant" events; replace instead of double-counting.
			s.replaceUsage(usageMap)
			events = append(events, StreamEvent{Type: "usage", Payload: usageMap})
		}

	default:
		events = append(events, s.consumeContentBlock(obj)...)
	}

	return events
}

func (s *streamAccumulator) consumeContentBlock(m map[string]any) []StreamEvent {
	bType, _ := m["type"].(string)
	switch bType {
	case "text":
		if text, ok := m["text"].(string); ok && text != "" {
			s.finalText = text
			return []StreamEvent{{Type: "text", Text: text}}
		}
	case "thinking", "thought":
		text, _ := m["thinking"].(string)
		if text == "" {
			text, _ = m["text"].(string)
		}
		if text != "" {
			return []StreamEvent{{Type: "thought", Text: text}}
		}
	case "tool_use", "function_call":
		id, _ := m["id"].(string)
		if id == "" {
			id, _ = m["call_id"].(string)
		}
		name, _ := m["name"].(string)
		if name != "" {
			s.toolsExecuted[name] = struct{}{}
		}
		recordToolInputPaths := func(input map[string]any) {
			for _, key := range []string{"file_path", "path"} {
				if p, ok := input[key].(string); ok && p != "" {
					s.inspectedFiles[p] = struct{}{}
				}
			}
			if rawPaths, ok := input["paths"].([]any); ok {
				for _, item := range rawPaths {
					if p, ok := item.(string); ok && p != "" {
						s.inspectedFiles[p] = struct{}{}
					}
				}
			}
		}
		input, _ := m["input"].(map[string]any)
		if argsStr, ok := m["arguments"].(string); input == nil && ok && strings.TrimSpace(argsStr) != "" {
			if err := json.Unmarshal([]byte(argsStr), &input); err != nil {
				input = map[string]any{"arguments": argsStr}
			}
		}
		// The tool of an MCP server opens no file of the workspace, so its
		// arguments never count for the coverage (FACT-10).
		if !strings.HasPrefix(name, "mcp__") {
			recordToolInputPaths(input)
		}
		return []StreamEvent{{Type: "tool_call", ToolID: id, ToolName: name, Payload: boundedToolInput(input)}}
	case "tool_result", "function_call_output":
		id, _ := m["tool_use_id"].(string)
		if id == "" {
			id, _ = m["call_id"].(string)
		}
		summary := summarizeToolOutput(id, m["content"])
		if m["content"] == nil && m["output"] != nil {
			summary = summarizeToolOutput(id, m["output"])
		}
		s.recordToolOutput(summary)
		failed, _ := m["is_error"].(bool)
		return []StreamEvent{{Type: "tool_result", ToolID: id, Text: summary, Payload: toolResultPayload(failed, summary)}}
	}
	return nil
}

// maxToolInputBytes limits the JSON of a tool input in a live event. The
// transcript keeps the full input.
const maxToolInputBytes = 4 << 10

// boundedToolInput returns input with its long strings cut, so that a viewer
// still gets each key. An input that stays too large becomes one JSON excerpt.
func boundedToolInput(input map[string]any) map[string]any {
	if len(input) == 0 {
		return nil
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return nil
	}
	if len(raw) <= maxToolInputBytes {
		return input
	}
	for _, limit := range []int{1024, 256} {
		cut, _ := cutStrings(input, limit).(map[string]any)
		if short, err := json.Marshal(cut); err == nil && len(short) <= maxToolInputBytes {
			return cut
		}
	}
	return map[string]any{"truncated": true, "input": truncateUTF8(string(raw), 512) + "…"}
}

// cutStrings copies a JSON value and cuts each string in it to limit bytes.
func cutStrings(v any, limit int) any {
	switch v := v.(type) {
	case string:
		if len(v) > limit {
			return truncateUTF8(v, limit) + "…"
		}
		return v
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = cutStrings(item, limit)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = cutStrings(item, limit)
		}
		return out
	default:
		return v
	}
}

// toolResultPayload is the form that t3-ate-bridge reads the end of a tool call from.
func toolResultPayload(failed bool, output string) map[string]any {
	payload := map[string]any{"status": "completed"}
	if failed {
		payload["status"] = "failed"
	}
	if output != "" {
		payload["output"] = output
	}
	return payload
}

func (s *streamAccumulator) recordUsage(u map[string]any) {
	if v, ok := asInt(u["input_tokens"]); ok {
		s.usage.InputTokens += int64(v)
	}
	if v, ok := asInt(u["output_tokens"]); ok {
		s.usage.OutputTokens += int64(v)
	}
	if v, ok := asInt(u["cache_read_input_tokens"]); ok {
		s.usage.CacheReadInputTokens += int64(v)
	}
	if v, ok := asInt(u["cached_input_tokens"]); ok {
		s.usage.CacheReadInputTokens += int64(v)
	}
	if v, ok := asInt(u["cache_creation_input_tokens"]); ok {
		s.usage.CacheCreationInputTokens += int64(v)
	}
	if util, ok := utilizationFromUsageMap(u, s.usage.ContextWindow); ok && util > s.usage.ContextUtilization {
		s.usage.ContextUtilization = util
	}
}

func (s *streamAccumulator) replaceUsage(u map[string]any) {
	if v, ok := asInt(u["input_tokens"]); ok {
		s.usage.InputTokens = int64(v)
	}
	if v, ok := asInt(u["output_tokens"]); ok {
		s.usage.OutputTokens = int64(v)
	}
	if v, ok := asInt(u["cache_read_input_tokens"]); ok {
		s.usage.CacheReadInputTokens = int64(v)
	} else if v, ok := asInt(u["cached_input_tokens"]); ok {
		s.usage.CacheReadInputTokens = int64(v)
	}
	if v, ok := asInt(u["cache_creation_input_tokens"]); ok {
		s.usage.CacheCreationInputTokens = int64(v)
	}
	if util, ok := utilizationFromUsageMap(u, s.usage.ContextWindow); ok && util > s.usage.ContextUtilization {
		s.usage.ContextUtilization = util
	}
}

func (s *streamAccumulator) recordToolOutput(summary string) {
	s.toolOutputs = append(s.toolOutputs, summary)
	if len(s.toolOutputs) > 10 {
		s.toolOutputs = s.toolOutputs[len(s.toolOutputs)-10:]
	}
}

func (s *streamAccumulator) SortedInspectedFiles() []string {
	out := make([]string, 0, len(s.inspectedFiles))
	for f := range s.inspectedFiles {
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}

func (s *streamAccumulator) SortedToolsExecuted() []string {
	out := make([]string, 0, len(s.toolsExecuted))
	for t := range s.toolsExecuted {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

func (s *streamAccumulator) LastToolOutputs() []string {
	return append([]string(nil), s.toolOutputs...)
}

func mergeEnv(base []string, extra []string, overrides map[string]string) []string {
	m := make(map[string]string, len(base)+len(extra)+len(overrides))
	for _, entry := range base {
		if k, v, ok := strings.Cut(entry, "="); ok {
			m[k] = v
		}
	}
	for _, entry := range extra {
		if k, v, ok := strings.Cut(entry, "="); ok {
			m[k] = v
		}
	}
	for k, v := range overrides {
		m[k] = v
	}
	if strings.TrimSpace(m["OPENAI_BASE_URL"]) != "" && strings.TrimSpace(m["OPENAI_API_KEY"]) == "" {
		m["OPENAI_API_KEY"] = "broker-injected"
	}
	if strings.TrimSpace(m["ANTHROPIC_BASE_URL"]) != "" && strings.TrimSpace(m["ANTHROPIC_API_KEY"]) == "" {
		m["ANTHROPIC_API_KEY"] = "broker-injected"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+m[k])
	}
	return out
}

type limitedWriter struct {
	w       io.Writer
	limit   int
	written int
}

func (lw *limitedWriter) Write(p []byte) (int, error) {
	origLen := len(p)
	if lw.written >= lw.limit {
		return origLen, nil
	}
	rem := lw.limit - lw.written
	if len(p) > rem {
		p = p[:rem]
	}
	n, err := lw.w.Write(p)
	lw.written += n
	if err != nil {
		return n, err
	}
	return origLen, nil
}
