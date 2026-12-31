// Package protocol defines the JSON and SSE wire contract shared between the
// in-cluster t3-ate-bridge service and the node-local t3-ate-acp provider.
package protocol

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Event types emitted on POST /v1/threads/{sessionId}/turns (text/event-stream).
const (
	EventPhase      = "phase"
	EventStarted    = "started"
	EventText       = "text"
	EventThought    = "thought"
	EventToolCall   = "tool_call"
	EventToolResult = "tool_result"
	EventUsage      = "usage"
	EventDone       = "done"
	// EventMCPRequest asks the client that owns the turn for one MCP call. The
	// client answers on POST /v1/threads/{id}/turns/{turnId}/mcp/responses/{callId}.
	EventMCPRequest = "mcp_request"
)

// Tool call lifecycle states in TurnEvent.ToolStatus.
const (
	ToolStatusInProgress = "in_progress"
	ToolStatusCompleted  = "completed"
	ToolStatusFailed     = "failed"
)

// Stop reasons in EventDone.
const (
	StopEndTurn   = "end_turn"
	StopCancelled = "cancelled"
	StopRefusal   = "refusal"
	StopMaxTokens = "max_tokens"
)

// Suspend durability modes.
const (
	SuspendAsync = "async"
	SuspendSync  = "sync"
)

// Pool classes for direct-ATE targets.
const (
	PoolClassSystrap = "systrap"
	PoolClassKVM     = "kvm"
)

// AgentDescriptor describes one authorized direct-ATE / Temporal agent target
// that T3 threads can invoke.
type AgentDescriptor struct {
	ID                string   `json:"id"`
	Namespace         string   `json:"namespace"`
	Name              string   `json:"name"`
	DisplayName       string   `json:"displayName"`
	Description       string   `json:"description,omitempty"`
	Atespace          string   `json:"atespace"`
	PoolNamespace     string   `json:"poolNamespace,omitempty"`
	Pool              string   `json:"pool,omitempty"`
	ActorTemplate     string   `json:"actorTemplate,omitempty"`
	PoolClass         string   `json:"poolClass,omitempty"`
	TemporalNamespace string   `json:"temporalNamespace,omitempty"`
	TaskQueue         string   `json:"taskQueue,omitempty"`
	Harness           string   `json:"harness,omitempty"`
	Model             string   `json:"model,omitempty"`
	EgressSummary     string   `json:"egressSummary,omitempty"`
	RepoPatterns      []string `json:"repoPatterns,omitempty"`
	// T3MCP says that the bridge accepts TurnRequest.T3MCP for this agent.
	T3MCP bool `json:"t3Mcp,omitempty"`
}

// AgentsResponse is returned by GET /v1/agents.
type AgentsResponse struct {
	DefaultAgentID string            `json:"defaultAgentId"`
	Agents         []AgentDescriptor `json:"agents"`
}

// ActorInfo describes the Agent Substrate (ate.dev) actor backing a thread or factory run.
type ActorInfo struct {
	// FeatureKnown distinguishes a peer without a feature from failed discovery.
	FeatureKnown bool   `json:"featureKnown,omitempty"`
	FeatureKey   string `json:"featureKey,omitempty"`
	FeatureTitle string `json:"featureTitle,omitempty"`
	// GroupKey is the ID of the folder of the actor in T3. It is empty for an actor
	// that a static route places. All actors with one key have one title.
	GroupKey   string `json:"groupKey,omitempty"`
	GroupTitle string `json:"groupTitle,omitempty"`
	// GroupKnown says that the bridge read the mesh topics of the actor and the
	// names of the factory orchestrator. Without it, a missing group proves nothing.
	GroupKnown    bool   `json:"groupKnown,omitempty"`
	Zone          string `json:"zone,omitempty"`
	Parked        bool   `json:"parked,omitempty"`
	Atespace      string `json:"atespace"`
	Name          string `json:"name"`
	UID           string `json:"uid,omitempty"`
	State         string `json:"state"`
	AssignedNode  string `json:"assignedNode,omitempty"`
	WorkerPool    string `json:"workerPool,omitempty"`
	WorkerPod     string `json:"workerPod,omitempty"`
	CrashMessage  string `json:"crashMessage,omitempty"`
	SnapshotCount int    `json:"snapshotCount,omitempty"`
	Available     bool   `json:"available"`
	Error         string `json:"error,omitempty"`
}

// ActorJWTHeaderSpec configures one HTTP header replaced with a Substrate Actor JWT.
type ActorJWTHeaderSpec struct {
	Header            string
	Prefix            string
	Audiences         []string
	ExpirationSeconds int64
}

// ActorEgressRuleSpec configures one HTTP egress rule on an actor's EgressPolicy.
type ActorEgressRuleSpec struct {
	Hostnames      []string
	Ports          []int32
	ReplaceHeaders []ActorJWTHeaderSpec
}

// ActorSummary enriches an ActorInfo with optional session/agent ownership
// metadata for cluster/factory monitoring views.
type ActorSummary struct {
	ActorInfo
	AgentID       string `json:"agentId,omitempty"`
	SessionID     string `json:"sessionId,omitempty"`
	SessionName   string `json:"sessionName,omitempty"`
	Owner         string `json:"owner,omitempty"`
	OwnedByBridge bool   `json:"ownedByBridge,omitempty"`
	Interactive   bool   `json:"interactive,omitempty"`

	// The Factory v2 turn that the actor runs or ran. An actor runs one turn.
	TurnID     string `json:"turnId,omitempty"`
	TurnState  string `json:"turnState,omitempty"`
	WorkflowID string `json:"workflowId,omitempty"`
	Role       string `json:"role,omitempty"`
}

// ActorsResponse is returned by GET /v1/actors.
type ActorsResponse struct {
	Actors         []ActorSummary    `json:"actors"`
	AtespaceErrors map[string]string `json:"atespaceErrors,omitempty"`
}

// ActorDetailResponse is returned by GET /v1/actors/{atespace}/{name}.
type ActorDetailResponse struct {
	ActorSummary
	EgressPolicy *EgressPolicyInfo `json:"egressPolicy,omitempty"`
}

// EgressRuleInfo summarizes one Substrate EgressPolicy allow rule.
type EgressRuleInfo struct {
	Protocol   string   `json:"protocol"`
	Hostnames  []string `json:"hostnames"`
	Ports      []int32  `json:"ports,omitempty"`
	AllPorts   bool     `json:"allPorts,omitempty"`
	HasEffects bool     `json:"hasEffects,omitempty"`
}

// EgressPolicyInfo summarizes an actor's active Substrate EgressPolicy.
type EgressPolicyInfo struct {
	Name      string           `json:"name"`
	Rules     []EgressRuleInfo `json:"rules,omitempty"`
	Available bool             `json:"available"`
	Error     string           `json:"error,omitempty"`
}

// ThreadSummary represents one direct-ATE session exposed as a T3 thread.
type ThreadSummary struct {
	SessionID    string    `json:"sessionId"`
	ContextID    string    `json:"contextId"`
	AgentID      string    `json:"agentId"`
	Name         string    `json:"name,omitempty"`
	RuntimeState string    `json:"runtimeState"`
	Crashed      bool      `json:"crashed,omitempty"`
	CreatedAt    time.Time `json:"createdAt,omitempty"`
	ActorName    string    `json:"actorName"`
	Owner        string    `json:"owner,omitempty"`
	Delegated    bool      `json:"delegated,omitempty"`
}

// ThreadsResponse is returned by GET /v1/threads.
type ThreadsResponse struct {
	Threads []ThreadSummary `json:"threads"`
}

// CreateThreadRequest is sent to POST /v1/threads.
type CreateThreadRequest struct {
	AgentID   string `json:"agentId"`
	RequestID string `json:"requestId,omitempty"`
	Title     string `json:"title,omitempty"`
}

// ThreadDetail is returned by POST /v1/threads and GET /v1/threads/{sessionId}.
type ThreadDetail struct {
	ThreadSummary
	PreparedRevision string            `json:"preparedRevision,omitempty"`
	FailureReason    string            `json:"failureReason,omitempty"`
	FailureMsg       string            `json:"failureMsg,omitempty"`
	ActiveTaskID     string            `json:"activeTaskId,omitempty"`
	ActiveTaskState  string            `json:"activeTaskState,omitempty"`
	Actor            *ActorInfo        `json:"actor,omitempty"`
	EgressPolicy     *EgressPolicyInfo `json:"egressPolicy,omitempty"`
}

// HistoryMessage is one user or assistant message replayed on session/load.
type HistoryMessage struct {
	Role      string `json:"role"`
	Text      string `json:"text"`
	TaskID    string `json:"taskId,omitempty"`
	Timestamp string `json:"timestamp,omitempty"`
}

// HistoryResponse is returned by GET /v1/threads/{sessionId}/history and by
// GET /v1/actors/{atespace}/{name}/history, where SessionID is the turn ID.
type HistoryResponse struct {
	SessionID string           `json:"sessionId"`
	Messages  []HistoryMessage `json:"messages"`
}

// ImageInput carries an inline image attachment for a prompt turn.
type ImageInput struct {
	Data      []byte `json:"data"`
	MediaType string `json:"mediaType"`
	Filename  string `json:"filename,omitempty"`
}

// TurnRequest is sent to POST /v1/threads/{sessionId}/turns.
type TurnRequest struct {
	MessageID       string       `json:"messageId"`
	Text            string       `json:"text"`
	Images          []ImageInput `json:"images,omitempty"`
	InterruptActive bool         `json:"interruptActive,omitempty"`
	// T3MCP says that the client can relay MCP calls of the actor to T3 Code.
	T3MCP bool `json:"t3Mcp,omitempty"`
}

// TurnEvent is one JSON payload in a text/event-stream turn response.
type TurnEvent struct {
	Type         string `json:"type"`
	TaskID       string `json:"taskId,omitempty"`
	Phase        string `json:"phase,omitempty"`
	Detail       string `json:"detail,omitempty"`
	Text         string `json:"text,omitempty"`
	ArtifactID   string `json:"artifactId,omitempty"`
	ToolCallID   string `json:"toolCallId,omitempty"`
	ToolName     string `json:"toolName,omitempty"`
	ToolInput    any    `json:"toolInput,omitempty"`
	ToolOutput   any    `json:"toolOutput,omitempty"`
	ToolStatus   string `json:"toolStatus,omitempty"`
	InputTokens  int64  `json:"inputTokens,omitempty"`
	OutputTokens int64  `json:"outputTokens,omitempty"`
	CachedTokens int64  `json:"cachedTokens,omitempty"`
	StopReason   string `json:"stopReason,omitempty"`
	TaskState    string `json:"taskState,omitempty"`
	Error        string `json:"error,omitempty"`

	// Set for EventMCPRequest only.
	MCPCallID string          `json:"mcpCallId,omitempty"`
	MCPMethod string          `json:"mcpMethod,omitempty"`
	MCPParams json.RawMessage `json:"mcpParams,omitempty"`
}

// MaxMCPResponseBytes is the limit of the body of one MCP response. It is the
// limit of factory-artifacts too.
const MaxMCPResponseBytes = 2 << 20

// MCPCallError is the JSON-RPC error of an MCP call.
type MCPCallError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// MCPCallResponse answers one EventMCPRequest with a result or an error.
type MCPCallResponse struct {
	Result json.RawMessage `json:"result,omitempty"`
	Error  *MCPCallError   `json:"error,omitempty"`
}

// Encode returns the JSON of the response. It keeps <, > and & as they are,
// because their escapes can take a result with HTML over MaxMCPResponseBytes.
func (r MCPCallResponse) Encode() ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(r); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// CancelRequest is sent to POST /v1/threads/{sessionId}/cancel.
type CancelRequest struct {
	TaskID string `json:"taskId,omitempty"`
}

// SuspendRequest is sent to POST /v1/threads/{sessionId}/suspend.
type SuspendRequest struct {
	Mode string `json:"mode,omitempty"`
}

// ActionResponse is returned by suspend, revert, cancel, and delete endpoints.
type ActionResponse struct {
	SessionID string     `json:"sessionId"`
	Actor     *ActorInfo `json:"actor,omitempty"`
	Message   string     `json:"message,omitempty"`
	Deleted   bool       `json:"deleted,omitempty"`
}

// WorkflowStatusResponse is returned by GET /v1/workflows/status.
type WorkflowStatusResponse struct {
	WorkflowID   string    `json:"workflowId"`
	RunID        string    `json:"runId,omitempty"`
	Namespace    string    `json:"namespace"`
	WorkflowType string    `json:"workflowType,omitempty"`
	Status       string    `json:"status"`
	TaskQueue    string    `json:"taskQueue,omitempty"`
	StartTime    time.Time `json:"startTime,omitempty"`
	ActiveTurnID string    `json:"activeTurnId,omitempty"`
}

// WorkflowSteerRequest is sent to POST /v1/workflows/steer to deliver a
// validated Temporal UpdateWorkflow (/steer) to a running factory workflow.
type WorkflowSteerRequest struct {
	WorkflowID       string `json:"workflowId"`
	Operator         string `json:"operator"`
	ExpectedHeadSHA  string `json:"expectedHeadSha,omitempty"`
	ExpectedRevision int64  `json:"expectedRevision,omitempty"`
	IdempotencyKey   string `json:"idempotencyKey"`
	Action           string `json:"action"`
	Instructions     string `json:"instructions,omitempty"`
	Message          string `json:"message,omitempty"`
}

// WorkflowDecideRequest is sent to POST /v1/workflows/decide to deliver a
// validated Temporal UpdateWorkflow (/decide) to a running factory workflow.
type WorkflowDecideRequest struct {
	WorkflowID       string `json:"workflowId"`
	Operator         string `json:"operator"`
	ExpectedHeadSHA  string `json:"expectedHeadSha,omitempty"`
	ExpectedRevision int64  `json:"expectedRevision,omitempty"`
	IdempotencyKey   string `json:"idempotencyKey"`
	ProposalKey      string `json:"proposalKey,omitempty"`
	Decision         string `json:"decision"`
	Choice           string `json:"choice,omitempty"`
	Comment          string `json:"comment,omitempty"`
	Reason           string `json:"reason,omitempty"`
}

// WorkflowUpdateResponse is returned by POST /v1/workflows/steer and /decide.
type WorkflowUpdateResponse struct {
	WorkflowID     string `json:"workflowId"`
	Accepted       bool   `json:"accepted"`
	IdempotencyKey string `json:"idempotencyKey"`
	Action         string `json:"action,omitempty"`
	Choice         string `json:"choice,omitempty"`
	Revision       int    `json:"revision,omitempty"`
	Replayed       bool   `json:"replayed,omitempty"`
	Message        string `json:"message,omitempty"`
}

// ErrorResponse is the JSON error envelope returned on non-2xx responses.
type ErrorResponse struct {
	Code  string `json:"code,omitempty"`
	Error string `json:"error"`
}

var safeIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// ValidateSessionID rejects empty, path-traversing, or malformed session IDs.
func ValidateSessionID(id string) error {
	if !safeIDRe.MatchString(id) || strings.Contains(id, "..") {
		return fmt.Errorf("invalid session id %q", id)
	}
	return nil
}

// ActorName returns the Agent Substrate actor name of a session or of one of
// its turns. factory-broker takes a name that starts with "session-" for a
// factory v1 session and does not read its turn grant.
func ActorName(id string) string {
	return "t3-" + strings.ToLower(strings.TrimSpace(id))
}

var uuidTailRe = regexp.MustCompile(`-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}(-[0-9]+)?$`)

// ShortActorName keeps the first group of the UUID in an actor name and the
// number of the turn: "t3-ate-01a238bc-42ec-7cbe-9624-2bc7e50f8c5b-2" gives
// "t3-ate-01a238bc-2".
func ShortActorName(name string) string {
	return uuidTailRe.ReplaceAllString(strings.TrimSpace(name), "$1")
}

// ActorStateDeleted is the state of an actor that Agent Substrate no longer has.
const ActorStateDeleted = "DELETED"

// DefaultOperator is the operator that Factory v2 workflows authorize. It signs
// a /steer or a /decide of a caller whom the bridge cannot name.
const DefaultOperator = "jomcgi"

// IsSeedActor reports whether an actor is a KVM fork seed. New factory actors
// start from its memory. It runs no turn, so it is never a thread.
func IsSeedActor(name string) bool {
	return strings.HasPrefix(strings.TrimSpace(name), "seed-")
}

// AgentID formats a canonical "<namespace>/<name>" agent identifier.
func AgentID(namespace, name string) string {
	return namespace + "/" + name
}

// ParseAgentID splits a canonical "<namespace>/<name>" agent identifier.
func ParseAgentID(id string) (namespace, name string, err error) {
	ns, n, ok := strings.Cut(id, "/")
	if !ok || !safeIDRe.MatchString(ns) || !safeIDRe.MatchString(n) || strings.Contains(ns, "..") || strings.Contains(n, "..") {
		return "", "", fmt.Errorf("invalid agent id %q", id)
	}
	return ns, n, nil
}

// ActorMessage targets a live Factory actor. The bridge resolves its UID.
type ActorMessage struct {
	Message   string `json:"message"`
	Mode      string `json:"mode"`
	TimeoutMS int    `json:"timeout_ms,omitempty"`
}

const (
	FactoryOrchestratorSpace = "factory-r-homelab-factory-orchestrator"
	// OrchestratorSpace has the feature, perf and experiment orchestrators.
	OrchestratorSpace = "factory-r-homelab-orchestrator"
)

func FactoryZone(space string) string {
	switch space {
	case FactoryOrchestratorSpace:
		return "factory_orchestrator"
	case OrchestratorSpace:
		return "orchestrator"
	case "factory-r-homelab":
		return "coder"
	case "factory-r-homelab-review":
		return "reviewer"
	case "factory-r-homelab-planner":
		return "planner"
	}
	return ""
}

var featureKey = regexp.MustCompile(`^HOME-[0-9]{1,51}$`)

func ValidFeatureKey(key string) bool { return featureKey.MatchString(key) }

// The start of a GroupKey says where the group comes from.
const (
	FeatureGroup    = "feature-" // of the actors of one feature
	ExperimentGroup = "exp-"     // of the actors of one experiment
	NamedGroup      = "fo-"      // named by the factory orchestrator
)

// WorkGroup is the name that the factory orchestrator gives to the folder of an
// issue. It matches projects/factory/v2/worker/author.WorkGroup.
type WorkGroup struct {
	IssueKey   string `json:"issue_key"`
	GroupKey   string `json:"group_key"`
	GroupTitle string `json:"group_title"`
}

var groupKey = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// ValidGroupKey reports whether T3 Code takes key as the ID of a thread group.
func ValidGroupKey(key string) bool { return groupKey.MatchString(key) }

// MeshActor excludes direct turns, legacy sessions and fork seeds even when
// they share an atespace with Factory workers.
func MeshActor(space, name string) bool {
	return FactoryZone(space) != "" && !IsSeedActor(name) && !strings.HasPrefix(name, "session-") && !strings.HasPrefix(name, ActorName("ate-"))
}
