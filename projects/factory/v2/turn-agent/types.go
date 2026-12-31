package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// StringOrNamedInputList unmarshals turn input lists encoded either as plain
// strings (["base.bundle"]) or as structured objects
// ([{"name":"base.bundle","sha256":"...","path":"/v1/inputs/base.bundle"}]).
type StringOrNamedInputList []string

// UnmarshalJSON parses either []string or []{name, sha256, path}.
func (l *StringOrNamedInputList) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*l = nil
		return nil
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return err
	}
	out := make([]string, 0, len(raw))
	for i, elem := range raw {
		var s string
		if err := json.Unmarshal(elem, &s); err == nil {
			if strings.TrimSpace(s) != "" {
				out = append(out, s)
			}
			continue
		}
		var obj struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(elem, &obj); err != nil {
			return fmt.Errorf("inputs[%d]: expected string or object with name: %w", i, err)
		}
		if strings.TrimSpace(obj.Name) == "" {
			return fmt.Errorf("inputs[%d]: object missing non-empty name", i)
		}
		out = append(out, obj.Name)
	}
	*l = out
	return nil
}

// Assignment describes a single turn fetched from GET /v1/assignment on
// factory-artifacts or factory-artifacts-intsec.
type Assignment struct {
	historyDir         string                 // set locally after hydration, never by an assignment
	TurnID             string                 `json:"turn_id"`
	WorkflowHash       string                 `json:"workflow_hash,omitempty"`
	TurnSeq            int                    `json:"turn_seq,omitempty"`
	Role               string                 `json:"role"`
	CLI                string                 `json:"cli"`
	CLIVersion         string                 `json:"cli_version,omitempty"`
	Model              string                 `json:"model,omitempty"`
	ReasoningEffort    string                 `json:"reasoning_effort,omitempty"`
	Prompt             string                 `json:"prompt,omitempty"`
	BaseSHA            string                 `json:"base_sha,omitempty"`
	SessionID          string                 `json:"session_id,omitempty"`
	Resume             bool                   `json:"resume,omitempty"`
	Interactive        bool                   `json:"interactive,omitempty"`
	MaxLifetimeSeconds int                    `json:"max_lifetime_seconds,omitempty"`
	MaxTurns           int                    `json:"max_turns,omitempty"`
	ContextWindow      int                    `json:"context_window,omitempty"`
	Inputs             StringOrNamedInputList `json:"inputs,omitempty"`
	Command            []string               `json:"command,omitempty"`
	Env                map[string]string      `json:"env,omitempty"`
	StaticConfigPath   string                 `json:"static_config_path,omitempty"`
	TargetFiles        []string               `json:"target_files,omitempty"`
	// AbortGeneration is the number of aborts of the grant when the turn began.
	// A higher number in the answer to a heartbeat stops a turn with StopOnAbort,
	// which only the resident mode sets.
	AbortGeneration int64  `json:"abort_generation,omitempty"`
	StopOnAbort     bool   `json:"-"`
	MCPConfigPath   string `json:"-"`
	T3MCP           bool   `json:"t3_mcp,omitempty"`
	T3MCPURL        string `json:"-"`
	TrustHooks      bool   `json:"-"`
}

// StreamEvent is posted incrementally to POST /v1/events for live SSE fan-out.
type StreamEvent struct {
	TurnID    string         `json:"turn_id"`
	Seq       int64          `json:"seq"`
	Type      string         `json:"type"`
	Timestamp string         `json:"timestamp"`
	Text      string         `json:"text,omitempty"`
	ToolName  string         `json:"tool_name,omitempty"`
	ToolID    string         `json:"tool_id,omitempty"`
	Payload   map[string]any `json:"payload,omitempty"`
}

// ProgressReport is posted periodically to POST /v1/progress as a liveness heartbeat.
type ProgressReport struct {
	TurnID    string `json:"turn_id"`
	Phase     string `json:"phase"`
	Message   string `json:"message,omitempty"`
	Timestamp string `json:"timestamp"`
}

// UsageSummary records token and turn metrics written to usage.json.
type UsageSummary struct {
	CLI                      string  `json:"cli"`
	Model                    string  `json:"model,omitempty"`
	Turns                    int     `json:"turns"`
	InputTokens              int64   `json:"input_tokens"`
	OutputTokens             int64   `json:"output_tokens"`
	CacheReadInputTokens     int64   `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64   `json:"cache_creation_input_tokens"`
	ContextWindow            int     `json:"context_window,omitempty"`
	ContextUtilization       float64 `json:"context_utilization,omitempty"`
	CostUSD                  float64 `json:"cost_usd,omitempty"`
	DurationMS               int64   `json:"duration_ms"`
}

// CoverageReport is written to coverage.json for review and scanner roles.
type CoverageReport struct {
	Status          string   `json:"status"`
	TargetFiles     []string `json:"target_files"`
	InspectedFiles  []string `json:"inspected_files"`
	SkippedFiles    []string `json:"skipped_files"`
	ToolsExecuted   []string `json:"tools_executed"`
	DegradedReasons []string `json:"degraded_reasons"`
}

// TurnResult is written to result.json describing the completed turn.
type TurnResult struct {
	TurnID           string `json:"turn_id"`
	Role             string `json:"role"`
	CLI              string `json:"cli"`
	SessionID        string `json:"session_id,omitempty"`
	Status           string `json:"status"`
	ExitCode         int    `json:"exit_code"`
	TimedOut         bool   `json:"timed_out,omitempty"`
	Aborted          bool   `json:"aborted,omitempty"`
	FinalText        string `json:"final_text,omitempty"`
	Error            string `json:"error,omitempty"`
	BaseSHA          string `json:"base_sha,omitempty"`
	HeadSHA          string `json:"head_sha,omitempty"`
	TreeSHA          string `json:"tree_sha,omitempty"`
	SessionArchived  bool   `json:"session_archived"`
	HandoffBriefUsed bool   `json:"handoff_brief_used"`
	FallbackReason   string `json:"fallback_reason,omitempty"`
}

// ArtifactEntry describes one uploaded blob inside manifest.json.
type ArtifactEntry struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// PreBundleReport records each invocation without copying tool output into
// the manifest. The diagnostic of a failed turn goes in result.json.
type PreBundleReport struct {
	Status string         `json:"status"`
	Runs   []PreBundleRun `json:"runs,omitempty"`
}

type PreBundleRun struct {
	Check  string `json:"check"`
	Phase  string `json:"phase"`
	Files  int    `json:"files"`
	Status string `json:"status"`
}

// Manifest is committed last via POST /v1/commit after every blob upload succeeds.
type Manifest struct {
	TurnID           string          `json:"turn_id"`
	Role             string          `json:"role"`
	CLI              string          `json:"cli"`
	SessionID        string          `json:"session_id,omitempty"`
	BaseSHA          string          `json:"base_sha,omitempty"`
	HeadSHA          string          `json:"head_sha,omitempty"`
	TreeSHA          string          `json:"tree_sha,omitempty"`
	ExitCode         int             `json:"exit_code"`
	TimedOut         bool            `json:"timed_out,omitempty"`
	Aborted          bool            `json:"aborted,omitempty"`
	SessionArchived  bool            `json:"session_archived"`
	HandoffBriefUsed bool            `json:"handoff_brief_used"`
	FallbackReason   string          `json:"fallback_reason,omitempty"`
	Artifacts        []ArtifactEntry `json:"artifacts"`

	PreBundle *PreBundleReport `json:"pre_bundle,omitempty"`
}
