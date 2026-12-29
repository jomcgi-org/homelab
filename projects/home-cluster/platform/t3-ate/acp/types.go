// Package acp implements a strict Agent Client Protocol (ACP) JSON-RPC 2.0
// over stdio provider backed by the t3-ate-bridge HTTP/SSE service.
package acp

import "encoding/json"

// JSON-RPC 2.0 constants and standard error codes.
const (
	JSONRPCVersion = "2.0"

	ErrCodeParseError     = -32700
	ErrCodeInvalidRequest = -32600
	ErrCodeMethodNotFound = -32601
	ErrCodeInvalidParams  = -32602
	ErrCodeInternalError  = -32603

	// ErrCodeResourceNotFound is from ACP. ACP reserves -32000 for "authentication required".
	ErrCodeResourceNotFound = -32002
)

// ACP protocol constants.
const (
	ProtocolVersion = 1

	AgentName  = "t3-ate"
	AgentTitle = "kagent / ate.dev"

	ModeAteSandbox            = "ate-sandbox"
	ModeAteSandboxName        = "ate.dev Sandbox"
	ModeAteSandboxDescription = "Permissions and credentials are enforced by Agent Substrate EgressPolicy inside a gVisor sandbox"

	ConfigIDModel = "model"
)

// ACP JSON-RPC method names.
const (
	MethodInitialize             = "initialize"
	MethodAuthenticate           = "authenticate"
	MethodSessionNew             = "session/new"
	MethodSessionList            = "session/list"
	MethodSessionLoad            = "session/load"
	MethodSessionResume          = "session/resume"
	MethodSessionPrompt          = "session/prompt"
	MethodSessionCancel          = "session/cancel"
	MethodSessionSetModel        = "session/set_model"
	MethodSessionSetMode         = "session/set_mode"
	MethodSessionSetConfigOption = "session/set_config_option"
	MethodSessionUpdate          = "session/update"

	// The server calls these on the client, for MCP over ACP.
	MethodMCPConnect    = "mcp/connect"
	MethodMCPMessage    = "mcp/message"
	MethodMCPDisconnect = "mcp/disconnect"
)

// ACP session/update discriminator values.
const (
	UpdateAgentMessageChunk       = "agent_message_chunk"
	UpdateAgentThoughtChunk       = "agent_thought_chunk"
	UpdateUserMessageChunk        = "user_message_chunk"
	UpdateToolCall                = "tool_call"
	UpdateToolCallUpdate          = "tool_call_update"
	UpdateAvailableCommandsUpdate = "available_commands_update"
	UpdateUsageUpdate             = "usage_update"
	UpdateConfigOptionUpdate      = "config_option_update"
)

// Request is an incoming JSON-RPC 2.0 request or notification.
type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// IsNotification reports whether the incoming message has no JSON-RPC id.
func (r *Request) IsNotification() bool {
	return len(r.ID) == 0
}

// Response is an outgoing JSON-RPC 2.0 response.
type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// Notification is an outgoing JSON-RPC 2.0 notification (no id).
type Notification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

// ClientRequest is a JSON-RPC 2.0 request from this server to the client.
type ClientRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      string `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

// RPCError is a JSON-RPC 2.0 error object.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	return e.Message
}

// EmptyObject marshals as `{}` for JSON-RPC results and capability markers.
type EmptyObject struct{}

// Implementation identifies an ACP client or agent.
type Implementation struct {
	Name    string `json:"name"`
	Title   string `json:"title,omitempty"`
	Version string `json:"version"`
}

// InitializeParams are the parameters for the ACP initialize request.
type InitializeParams struct {
	ProtocolVersion    int             `json:"protocolVersion"`
	ClientCapabilities json.RawMessage `json:"clientCapabilities,omitempty"`
	ClientInfo         *Implementation `json:"clientInfo,omitempty"`
}

// SessionCapabilities advertises supported session management methods.
type SessionCapabilities struct {
	List   *EmptyObject `json:"list,omitempty"`
	Resume *EmptyObject `json:"resume,omitempty"`
}

// PromptCapabilities advertises supported prompt content block types.
type PromptCapabilities struct {
	Image           bool `json:"image,omitempty"`
	Audio           bool `json:"audio,omitempty"`
	EmbeddedContext bool `json:"embeddedContext,omitempty"`
}

// MCPCapabilities advertises the MCP transports that sessions accept. T3 Code offers its own tools
// over ACP only if ACP is true.
type MCPCapabilities struct {
	ACP bool `json:"acp,omitempty"`
}

// AgentCapabilities advertises what this ACP provider supports.
type AgentCapabilities struct {
	LoadSession         bool                 `json:"loadSession"`
	SessionCapabilities *SessionCapabilities `json:"sessionCapabilities,omitempty"`
	PromptCapabilities  *PromptCapabilities  `json:"promptCapabilities,omitempty"`
	MCPCapabilities     *MCPCapabilities     `json:"mcpCapabilities,omitempty"`
}

// MCPServerEntry is one entry of mcpServers in session/new, session/load and session/resume. Only an
// entry of type "acp" has a ServerID.
type MCPServerEntry struct {
	Type     string `json:"type"`
	Name     string `json:"name"`
	ServerID string `json:"serverId"`
}

// MCPConnectParams are the parameters of mcp/connect.
type MCPConnectParams struct {
	ServerID string `json:"serverId"`
}

// MCPConnectResult is the client's result of mcp/connect.
type MCPConnectResult struct {
	ConnectionID string `json:"connectionId"`
}

// MCPMessageParams carry one MCP request or notification in mcp/message.
type MCPMessageParams struct {
	ConnectionID string          `json:"connectionId"`
	Method       string          `json:"method"`
	Params       json.RawMessage `json:"params,omitempty"`
}

// MCPDisconnectParams are the parameters of mcp/disconnect.
type MCPDisconnectParams struct {
	ConnectionID string `json:"connectionId"`
}

// AuthMethod describes an ACP authentication method.
type AuthMethod struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// InitializeResult is returned by initialize.
type InitializeResult struct {
	ProtocolVersion   int               `json:"protocolVersion"`
	AgentInfo         Implementation    `json:"agentInfo"`
	AgentCapabilities AgentCapabilities `json:"agentCapabilities"`
	AuthMethods       []AuthMethod      `json:"authMethods"`
}

// AuthenticateParams are the parameters for authenticate.
type AuthenticateParams struct {
	MethodID string `json:"methodId,omitempty"`
}

// ModelInfo describes one selectable kagent Agent exposed as an ACP model.
type ModelInfo struct {
	ModelID     string `json:"modelId"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// SessionModelState holds the active and available models for a session.
type SessionModelState struct {
	CurrentModelID  string      `json:"currentModelId"`
	AvailableModels []ModelInfo `json:"availableModels"`
}

// ModeInfo describes one execution mode for a session.
type ModeInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// SessionModeState holds the active and available modes for a session.
type SessionModeState struct {
	CurrentModeID  string     `json:"currentModeId"`
	AvailableModes []ModeInfo `json:"availableModes"`
}

// ConfigSelectOption is one choice in a select-type ConfigOption.
type ConfigSelectOption struct {
	Value       string `json:"value"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// ConfigOption exposes a selectable session configuration option.
type ConfigOption struct {
	ID           string               `json:"id"`
	Name         string               `json:"name"`
	Description  string               `json:"description,omitempty"`
	Category     string               `json:"category,omitempty"`
	Type         string               `json:"type"`
	CurrentValue string               `json:"currentValue"`
	Options      []ConfigSelectOption `json:"options"`
}

// SessionNewParams are the parameters for session/new.
type SessionNewParams struct {
	Cwd        string          `json:"cwd,omitempty"`
	MCPServers json.RawMessage `json:"mcpServers,omitempty"`
}

// SessionNewResult is returned by session/new.
type SessionNewResult struct {
	SessionID     string             `json:"sessionId"`
	Models        *SessionModelState `json:"models,omitempty"`
	Modes         *SessionModeState  `json:"modes,omitempty"`
	ConfigOptions []ConfigOption     `json:"configOptions,omitempty"`
}

// SessionListParams are the parameters for session/list.
type SessionListParams struct {
	Cwd    string `json:"cwd,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}

// SessionInfo describes one thread returned by session/list.
type SessionInfo struct {
	SessionID string `json:"sessionId"`
	Cwd       string `json:"cwd"`
	Title     string `json:"title,omitempty"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

// SessionListResult is returned by session/list.
type SessionListResult struct {
	Sessions   []SessionInfo `json:"sessions"`
	NextCursor string        `json:"nextCursor,omitempty"`
}

// SessionLoadParams are the parameters for session/load.
type SessionLoadParams struct {
	SessionID  string          `json:"sessionId"`
	Cwd        string          `json:"cwd,omitempty"`
	MCPServers json.RawMessage `json:"mcpServers,omitempty"`
}

// SessionResumeParams are the parameters for session/resume.
type SessionResumeParams struct {
	SessionID  string          `json:"sessionId"`
	Cwd        string          `json:"cwd,omitempty"`
	MCPServers json.RawMessage `json:"mcpServers,omitempty"`
}

// SessionStateResult is returned by session/load and session/resume.
type SessionStateResult struct {
	Models        *SessionModelState `json:"models,omitempty"`
	Modes         *SessionModeState  `json:"modes,omitempty"`
	ConfigOptions []ConfigOption     `json:"configOptions,omitempty"`
}

// SessionSetModelParams are the parameters for session/set_model.
type SessionSetModelParams struct {
	SessionID string `json:"sessionId"`
	ModelID   string `json:"modelId"`
}

// SessionSetModeParams are the parameters for session/set_mode.
type SessionSetModeParams struct {
	SessionID string `json:"sessionId"`
	ModeID    string `json:"modeId"`
}

// SessionSetConfigOptionParams are the parameters for session/set_config_option.
type SessionSetConfigOptionParams struct {
	SessionID string `json:"sessionId"`
	ConfigID  string `json:"configId"`
	Value     string `json:"value"`
}

// SessionSetConfigOptionResult is returned by session/set_config_option.
type SessionSetConfigOptionResult struct {
	ConfigOptions []ConfigOption `json:"configOptions"`
}

// SessionCancelParams are the parameters for session/cancel.
type SessionCancelParams struct {
	SessionID string `json:"sessionId"`
}

// EmbeddedResource carries inline text or binary content inside a "resource" block.
type EmbeddedResource struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType,omitempty"`
	Text     string `json:"text,omitempty"`
	Blob     string `json:"blob,omitempty"`
}

// ContentBlock represents one element of a session/prompt prompt array.
type ContentBlock struct {
	Type        string            `json:"type"`
	Text        string            `json:"text,omitempty"`
	Data        string            `json:"data,omitempty"`
	MimeType    string            `json:"mimeType,omitempty"`
	URI         string            `json:"uri,omitempty"`
	Name        string            `json:"name,omitempty"`
	Title       string            `json:"title,omitempty"`
	Description string            `json:"description,omitempty"`
	Resource    *EmbeddedResource `json:"resource,omitempty"`
}

// SessionPromptParams are the parameters for session/prompt.
type SessionPromptParams struct {
	SessionID string         `json:"sessionId"`
	Prompt    []ContentBlock `json:"prompt"`
}

// SessionPromptResult is returned by session/prompt.
type SessionPromptResult struct {
	StopReason string `json:"stopReason"`
}

// SessionUpdateNotification is the params object for session/update notifications.
type SessionUpdateNotification struct {
	SessionID string `json:"sessionId"`
	Update    any    `json:"update"`
}

// TextContent is a text content block used in message chunk updates.
type TextContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// MessageChunkUpdate emits agent_message_chunk, agent_thought_chunk, or user_message_chunk.
type MessageChunkUpdate struct {
	SessionUpdate string         `json:"sessionUpdate"`
	MessageID     string         `json:"messageId,omitempty"` // chunks without one join the message before
	Content       TextContent    `json:"content"`
	Meta          map[string]any `json:"_meta,omitempty"`
}

// ToolCallUpdate emits an initial tool_call update.
type ToolCallUpdate struct {
	SessionUpdate string `json:"sessionUpdate"`
	ToolCallID    string `json:"toolCallId"`
	Title         string `json:"title"`
	Kind          string `json:"kind,omitempty"`
	Status        string `json:"status"`
	RawInput      any    `json:"rawInput,omitempty"`
}

// ToolCallContent wraps a content block in a tool_call_update.
type ToolCallContent struct {
	Type    string      `json:"type"`
	Content TextContent `json:"content"`
}

// ToolCallStatusUpdate emits a tool_call_update for progress or terminal settlement.
type ToolCallStatusUpdate struct {
	SessionUpdate string            `json:"sessionUpdate"`
	ToolCallID    string            `json:"toolCallId"`
	Title         string            `json:"title,omitempty"`
	Status        string            `json:"status,omitempty"`
	RawOutput     any               `json:"rawOutput,omitempty"`
	Content       []ToolCallContent `json:"content,omitempty"`
}

// CommandInput describes optional arguments for an ACP slash command.
type CommandInput struct {
	Hint string `json:"hint"`
}

// AvailableCommand advertises one ACP slash command.
type AvailableCommand struct {
	Name        string        `json:"name"`
	Description string        `json:"description"`
	Input       *CommandInput `json:"input,omitempty"`
}

// AvailableCommandsUpdate advertises available slash commands for a session.
type AvailableCommandsUpdate struct {
	SessionUpdate     string             `json:"sessionUpdate"`
	AvailableCommands []AvailableCommand `json:"availableCommands"`
}

// UsageUpdate reports token usage during a turn.
type UsageUpdate struct {
	SessionUpdate string         `json:"sessionUpdate"`
	Used          int64          `json:"used"`
	Size          int64          `json:"size,omitempty"`
	Meta          map[string]any `json:"_meta,omitempty"`
}

// ConfigOptionUpdate notifies the client that session config options changed.
type ConfigOptionUpdate struct {
	SessionUpdate string         `json:"sessionUpdate"`
	ConfigOptions []ConfigOption `json:"configOptions"`
}
