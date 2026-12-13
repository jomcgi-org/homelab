package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// MaxSessionRawBytes is the raw size limit for a resumable native .jsonl file (16 MiB).
	MaxSessionRawBytes = 16 * 1024 * 1024
	// MaxSessionGzipBytes is the gzipped size limit for session/cli_state.jsonl.gz (2 MiB).
	MaxSessionGzipBytes = 2 * 1024 * 1024
	// MaxSessionTurns is the maximum turn count eligible for native session resume.
	MaxSessionTurns = 20
	// MaxContextUtilization is the exclusive upper bound (< 80%) for context utilization.
	MaxContextUtilization = 0.80
	// MaxHandoffBriefBytes is the deterministic size cap for handoff_brief.md (32 KiB).
	MaxHandoffBriefBytes = 32 * 1024
)

// ValidationOptions controls pre-archive validation of a native CLI .jsonl session file.
type ValidationOptions struct {
	CLI                string
	SourcePath         string
	ExpectedCLIVersion string
	ObservedCLIVersion string
	ContextWindow      int
}

// ValidationResult reports whether a native CLI .jsonl file is safe to archive
// as session/cli_state.jsonl.gz.
type ValidationResult struct {
	Valid              bool
	Reasons            []string
	RawBytes           int
	GzipBytes          int
	GzippedData        []byte
	Turns              int
	ContextUtilization float64
	DetectedCLIVersion string
	OpenToolCalls      []string
	LastToolOutputs    []string
}

// IsForbiddenSessionFile returns true for SQLite databases, credential files,
// or other files that must never be archived into session/cli_state.jsonl.gz.
func IsForbiddenSessionFile(name string) bool {
	base := strings.ToLower(filepath.Base(name))
	if strings.HasSuffix(base, ".sqlite") ||
		strings.HasSuffix(base, ".sqlite3") ||
		strings.HasSuffix(base, ".sqlite-wal") ||
		strings.HasSuffix(base, ".sqlite-shm") ||
		strings.HasSuffix(base, ".db") ||
		strings.HasSuffix(base, ".db-wal") ||
		strings.HasSuffix(base, ".db-shm") {
		return true
	}
	switch base {
	case ".credentials.json", "credentials.json", "auth.json":
		return true
	}
	if strings.HasPrefix(base, "state_") && strings.Contains(base, ".sqlite") {
		return true
	}
	if strings.HasPrefix(base, "logs_") && strings.Contains(base, ".sqlite") {
		return true
	}
	return false
}

// ValidateSessionJSONL checks all 6 checkpoint-safety invariants from
// projects/factory/v2-architecture.md before archiving a native CLI session file:
//  1. Valid JSON on every line (no truncated/corrupt tail)
//  2. No open/unmatched tool_use or Codex function_call at EOF
//  3. Raw size <= 16 MiB AND gzipped size <= 2 MiB
//  4. Turn count <= 20
//  5. Context utilization < 80%
//  6. CLI version matches expected pinned version
//
// It also rejects forbidden SQLite or credential files.
func ValidateSessionJSONL(raw []byte, opts ValidationOptions) ValidationResult {
	res := ValidationResult{
		RawBytes:           len(raw),
		DetectedCLIVersion: strings.TrimSpace(opts.ObservedCLIVersion),
	}

	if opts.SourcePath != "" && IsForbiddenSessionFile(opts.SourcePath) {
		res.Reasons = append(res.Reasons, fmt.Sprintf("forbidden session source file %q (SQLite and credential files are excluded)", filepath.Base(opts.SourcePath)))
		return res
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		res.Reasons = append(res.Reasons, "empty session transcript")
		return res
	}
	if len(raw) > MaxSessionRawBytes {
		res.Reasons = append(res.Reasons, fmt.Sprintf("raw session size %d exceeds %d byte cap", len(raw), MaxSessionRawBytes))
	}

	openCalls := make(map[string]string) // callID -> toolName
	openOrder := make([]string, 0)
	var toolOutputs []string

	scanner := bufio.NewScanner(bytes.NewReader(raw))
	bufMax := len(raw) + 1024
	if bufMax < 64*1024 {
		bufMax = 64 * 1024
	}
	if bufMax > MaxSessionRawBytes+64*1024 {
		bufMax = MaxSessionRawBytes + 64*1024
	}
	scanner.Buffer(make([]byte, 0, 64*1024), bufMax)

	lineNum := 0
	var maxUtilization float64
	for scanner.Scan() {
		lineNum++
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal(line, &obj); err != nil {
			res.Reasons = append(res.Reasons, fmt.Sprintf("corrupt JSON at line %d: %v", lineNum, err))
			return res
		}

		// Extract CLI version metadata when present.
		if v := extractCLIVersion(obj); v != "" {
			res.DetectedCLIVersion = v
		}

		// Count turns.
		if isAssistantTurnRecord(obj) {
			res.Turns++
		}

		// Track tool calls and matching results across Claude and Codex formats.
		inspectToolState(obj, openCalls, &openOrder, &toolOutputs)

		// Extract context utilization when present.
		if util, ok := extractContextUtilization(obj, opts.ContextWindow); ok && util > maxUtilization {
			maxUtilization = util
		}
	}
	if err := scanner.Err(); err != nil {
		res.Reasons = append(res.Reasons, fmt.Sprintf("scan session JSONL: %v", err))
		return res
	}

	res.ContextUtilization = maxUtilization
	if len(toolOutputs) > 10 {
		res.LastToolOutputs = toolOutputs[len(toolOutputs)-10:]
	} else {
		res.LastToolOutputs = toolOutputs
	}

	// Condition 2: unmatched tool calls.
	if len(openCalls) > 0 {
		var openIDs []string
		for _, id := range openOrder {
			if name, stillOpen := openCalls[id]; stillOpen {
				if name != "" {
					openIDs = append(openIDs, fmt.Sprintf("%s(%s)", id, name))
				} else {
					openIDs = append(openIDs, id)
				}
			}
		}
		sort.Strings(openIDs)
		res.OpenToolCalls = openIDs
		res.Reasons = append(res.Reasons, fmt.Sprintf("unmatched open tool_use/function_call at tail: %s", strings.Join(openIDs, ", ")))
	}

	// Condition 4: turn count <= 20.
	if res.Turns > MaxSessionTurns {
		res.Reasons = append(res.Reasons, fmt.Sprintf("turn count %d exceeds cap %d", res.Turns, MaxSessionTurns))
	}

	// Condition 5: context utilization < 80%.
	if res.ContextUtilization >= MaxContextUtilization {
		res.Reasons = append(res.Reasons, fmt.Sprintf("context utilization %.1f%% meets or exceeds %.0f%% cap", res.ContextUtilization*100, MaxContextUtilization*100))
	}

	// Condition 6: CLI version matches expected pinned version.
	expectedVer := strings.TrimSpace(opts.ExpectedCLIVersion)
	if expectedVer != "" && res.DetectedCLIVersion != "" && res.DetectedCLIVersion != expectedVer {
		res.Reasons = append(res.Reasons, fmt.Sprintf("CLI version mismatch: got %q, expected %q", res.DetectedCLIVersion, expectedVer))
	}

	// Condition 3 (gzip half): gzipped size <= 2 MiB.
	if len(res.Reasons) == 0 {
		gz, err := gzipBytesDeterministic(raw)
		if err != nil {
			res.Reasons = append(res.Reasons, fmt.Sprintf("gzip session JSONL: %v", err))
		} else {
			res.GzipBytes = len(gz)
			if len(gz) > MaxSessionGzipBytes {
				res.Reasons = append(res.Reasons, fmt.Sprintf("gzipped session size %d exceeds %d byte cap", len(gz), MaxSessionGzipBytes))
			} else {
				res.GzippedData = gz
			}
		}
	}

	res.Valid = len(res.Reasons) == 0
	return res
}

func gzipBytesDeterministic(raw []byte) ([]byte, error) {
	var buf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)
	if err != nil {
		return nil, err
	}
	// Clear timestamp for deterministic archives.
	gw.Header.ModTime = gw.Header.ModTime.UTC()
	if _, err := gw.Write(raw); err != nil {
		_ = gw.Close()
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func extractCLIVersion(obj map[string]any) string {
	for _, key := range []string{"cli_version", "version"} {
		if s, ok := obj[key].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	if payload, ok := obj["payload"].(map[string]any); ok {
		for _, key := range []string{"cli_version", "version"} {
			if s, ok := payload[key].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func isAssistantTurnRecord(obj map[string]any) bool {
	typ, _ := obj["type"].(string)
	switch typ {
	case "assistant":
		return true
	case "response_item":
		if payload, ok := obj["payload"].(map[string]any); ok {
			pType, _ := payload["type"].(string)
			role, _ := payload["role"].(string)
			if pType == "message" && role == "assistant" {
				return true
			}
		}
	}
	if msg, ok := obj["message"].(map[string]any); ok {
		if role, _ := msg["role"].(string); role == "assistant" && typ != "assistant" {
			return true
		}
	}
	if role, _ := obj["role"].(string); role == "assistant" && typ == "" {
		return true
	}
	return false
}

func inspectToolState(obj map[string]any, openCalls map[string]string, openOrder *[]string, toolOutputs *[]string) {
	recordOpen := func(id, name string) {
		if id == "" {
			return
		}
		if _, exists := openCalls[id]; !exists {
			*openOrder = append(*openOrder, id)
		}
		openCalls[id] = name
	}
	recordClose := func(id, summary string) {
		if id == "" {
			return
		}
		delete(openCalls, id)
		if summary != "" {
			*toolOutputs = append(*toolOutputs, summary)
		}
	}

	inspectContentBlock := func(block map[string]any) {
		bType, _ := block["type"].(string)
		switch bType {
		case "tool_use":
			id, _ := block["id"].(string)
			name, _ := block["name"].(string)
			recordOpen(id, name)
		case "tool_result":
			id, _ := block["tool_use_id"].(string)
			recordClose(id, summarizeToolOutput(id, block["content"]))
		case "function_call", "custom_tool_call":
			id, _ := block["call_id"].(string)
			name, _ := block["name"].(string)
			recordOpen(id, name)
		case "function_call_output", "custom_tool_call_output":
			id, _ := block["call_id"].(string)
			recordClose(id, summarizeToolOutput(id, block["output"]))
		}
	}

	// Top-level Claude or Codex record.
	inspectContentBlock(obj)

	// Claude nested message.content[] blocks.
	if msg, ok := obj["message"].(map[string]any); ok {
		if blocks, ok := msg["content"].([]any); ok {
			for _, rawBlock := range blocks {
				if m, ok := rawBlock.(map[string]any); ok {
					inspectContentBlock(m)
				}
			}
		}
	}

	// Codex response_item.payload.
	if payload, ok := obj["payload"].(map[string]any); ok {
		inspectContentBlock(payload)
		if blocks, ok := payload["content"].([]any); ok {
			for _, rawBlock := range blocks {
				if m, ok := rawBlock.(map[string]any); ok {
					inspectContentBlock(m)
				}
			}
		}
	}
}

func summarizeToolOutput(id string, content any) string {
	var text string
	switch v := content.(type) {
	case string:
		text = v
	case []any:
		var parts []string
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				if t, ok := m["text"].(string); ok && t != "" {
					parts = append(parts, t)
				}
			}
		}
		text = strings.Join(parts, " ")
	default:
		b, err := json.Marshal(v)
		if err == nil {
			text = string(b)
		}
	}
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > 240 {
		text = text[:240] + "..."
	}
	if text == "" {
		return fmt.Sprintf("[%s] (empty output)", id)
	}
	return fmt.Sprintf("[%s] %s", id, text)
}

func extractContextUtilization(obj map[string]any, fallbackWindow int) (float64, bool) {
	// Direct utilization fields (fraction 0..1 or percentage > 1).
	for _, key := range []string{"context_utilization", "context_window_utilization"} {
		if f, ok := asFloat(obj[key]); ok && f >= 0 {
			if f > 1.0 {
				return f / 100.0, true
			}
			return f, true
		}
	}

	window := fallbackWindow
	if w, ok := asInt(obj["context_window"]); ok && w > 0 {
		window = w
	}
	if w, ok := asInt(obj["model_context_window"]); ok && w > 0 {
		window = w
	}

	// Claude message.usage or top-level usage.
	if msg, ok := obj["message"].(map[string]any); ok {
		if w, ok := asInt(msg["context_window"]); ok && w > 0 {
			window = w
		}
		if usage, ok := msg["usage"].(map[string]any); ok {
			if util, ok := utilizationFromUsageMap(usage, window); ok {
				return util, true
			}
		}
	}
	if usage, ok := obj["usage"].(map[string]any); ok {
		if util, ok := utilizationFromUsageMap(usage, window); ok {
			return util, true
		}
	}

	// Codex event_msg payload (token_count).
	if payload, ok := obj["payload"].(map[string]any); ok {
		if f, ok := asFloat(payload["context_utilization"]); ok && f >= 0 {
			if f > 1.0 {
				return f / 100.0, true
			}
			return f, true
		}
		if info, ok := payload["info"].(map[string]any); ok {
			if w, ok := asInt(info["model_context_window"]); ok && w > 0 {
				window = w
			}
			if lastUsage, ok := info["last_token_usage"].(map[string]any); ok {
				if util, ok := utilizationFromUsageMap(lastUsage, window); ok {
					return util, true
				}
			}
			if totalUsage, ok := info["total_token_usage"].(map[string]any); ok {
				if util, ok := utilizationFromUsageMap(totalUsage, window); ok {
					return util, true
				}
			}
		}
	}

	return 0, false
}

func utilizationFromUsageMap(usage map[string]any, window int) (float64, bool) {
	if w, ok := asInt(usage["context_window"]); ok && w > 0 {
		window = w
	}
	if w, ok := asInt(usage["model_context_window"]); ok && w > 0 {
		window = w
	}
	if f, ok := asFloat(usage["context_utilization"]); ok && f >= 0 {
		if f > 1.0 {
			return f / 100.0, true
		}
		return f, true
	}
	if window <= 0 {
		return 0, false
	}

	if total, ok := asInt(usage["total_tokens"]); ok && total > 0 {
		return float64(total) / float64(window), true
	}
	inTok, _ := asInt(usage["input_tokens"])
	cacheRead, _ := asInt(usage["cache_read_input_tokens"])
	cacheCreate, _ := asInt(usage["cache_creation_input_tokens"])
	cachedIn, _ := asInt(usage["cached_input_tokens"])
	sum := inTok + cacheRead + cacheCreate + cachedIn
	if sum <= 0 {
		return 0, false
	}
	return float64(sum) / float64(window), true
}

func asFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	default:
		return 0, false
	}
}

func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	case int64:
		return int(n), true
	default:
		return 0, false
	}
}

// HandoffInfo carries the deterministic inputs used to render handoff_brief.md
// when session/cli_state.jsonl.gz is dropped.
type HandoffInfo struct {
	TurnID          string
	Role            string
	CLI             string
	BaseSHA         string
	HeadSHA         string
	Reasons         []string
	GitStatus       string
	GitDiffStat     string
	LastToolOutputs []string
}

// BuildHandoffBrief generates a deterministic Markdown handoff brief strictly
// bounded to MaxHandoffBriefBytes (32 KiB).
func BuildHandoffBrief(info HandoffInfo) []byte {
	var b strings.Builder
	b.WriteString("# Handoff Brief\n\n")
	fmt.Fprintf(&b, "- **Turn ID:** `%s`\n", info.TurnID)
	fmt.Fprintf(&b, "- **Role:** `%s`\n", info.Role)
	fmt.Fprintf(&b, "- **CLI:** `%s`\n", info.CLI)
	if info.BaseSHA != "" {
		fmt.Fprintf(&b, "- **Base SHA:** `%s`\n", info.BaseSHA)
	}
	if info.HeadSHA != "" {
		fmt.Fprintf(&b, "- **HEAD SHA:** `%s`\n", info.HeadSHA)
	}
	b.WriteString("\n## Fallback Reason\n\n")
	if len(info.Reasons) == 0 {
		b.WriteString("- Native CLI session resume skipped.\n")
	} else {
		for _, r := range info.Reasons {
			fmt.Fprintf(&b, "- %s\n", strings.TrimSpace(r))
		}
	}

	b.WriteString("\n## Git Status\n\n```text\n")
	status := strings.TrimSpace(info.GitStatus)
	if status == "" {
		status = "(clean working tree)"
	}
	b.WriteString(truncateUTF8(status, 8*1024))
	b.WriteString("\n```\n")

	b.WriteString("\n## Git Diff Stat\n\n```text\n")
	diffStat := strings.TrimSpace(info.GitDiffStat)
	if diffStat == "" {
		diffStat = "(no unstaged or staged diff)"
	}
	b.WriteString(truncateUTF8(diffStat, 8*1024))
	b.WriteString("\n```\n")

	b.WriteString("\n## Last Completed Tool Outputs\n\n")
	if len(info.LastToolOutputs) == 0 {
		b.WriteString("- (none recorded)\n")
	} else {
		for _, out := range info.LastToolOutputs {
			fmt.Fprintf(&b, "- %s\n", truncateUTF8(strings.TrimSpace(out), 512))
		}
	}

	out := []byte(b.String())
	if len(out) <= MaxHandoffBriefBytes {
		return out
	}
	const suffix = "\n\n[truncated to 32 KiB limit]\n"
	limit := MaxHandoffBriefBytes - len(suffix)
	return append([]byte(truncateUTF8(string(out), limit)), []byte(suffix)...)
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	// Walk back to a valid UTF-8 rune boundary.
	cut := maxBytes
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut]
}
