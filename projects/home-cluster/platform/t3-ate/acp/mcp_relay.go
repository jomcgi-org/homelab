package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// The relay gives an actor the MCP tools of T3 Code. The actor asks in an mcp_request event of its
// turn. T3 Code answers over ACP, so neither the actor nor the cluster holds a credential of the host.
const (
	t3MCPServerID        = "t3-code"
	t3MCPProtocolVersion = "2025-03-26"

	// maxMCPCalls is the limit of factory-artifacts for one turn.
	maxMCPCalls = 8
	// maxMCPAnswers bounds the calls of one turn that have no delivered response, with those that the
	// relay refuses because maxMCPCalls run.
	maxMCPAnswers = 2 * maxMCPCalls
	// mcpCallLimit is how long factory-artifacts waits for a response.
	mcpCallLimit = 90 * time.Second
	// mcpConnectLimit bounds the connect and the MCP handshake.
	mcpConnectLimit = 15 * time.Second
	// mcpAgentsLimit bounds the look at the agents of the bridge before a turn.
	mcpAgentsLimit = 10 * time.Second

	mcpUnknownMethod = -32601
	mcpInvalidParams = -32602
	mcpRelayFailed   = -32000

	mcpToolsList = "tools/list"
	mcpToolsCall = "tools/call"
	// mcpToolProxy is the T3 Code tool that calls another tool by its name.
	mcpToolProxy = "tool_call"
)

// mcpMethods are the methods that an actor can call. factory-artifacts has the same list.
var mcpMethods = []string{mcpToolsList, mcpToolsCall, "resources/list", "resources/read", "prompts/list", "prompts/get", "ping"}

// defaultAllowedTools are the T3 Code tools that a sandbox can use. Someone reviewed each name: they
// find tools or read the state of T3 Code. A new T3 Code tool stays off until it is in this list or
// in ServerConfig.T3MCPAllowedTools.
var defaultAllowedTools = []string{
	"tool_search", mcpToolProxy, "orchestrator_capabilities",

	"t3_environment_links", "t3_thread_read", "t3_thread_list", "t3_thread_search",
	"t3_project_list", "t3_project_read", "t3_worktree_list", "t3_worktree_status",
	"task_status", "list_scheduled_tasks",
	"pull_request_read", "pull_request_list", "list_thread_pull_requests", "read_pull_request_guide", "ci_logs",
	"read_issue", "list_issues", "list_thread_issues",
}

// hardDeniedTools take a secret from the user, or change what the host trusts. No configuration can
// allow them, and none of the tools with a prefix in hardDeniedToolPrefixes.
var (
	hardDeniedTools        = []string{"request_secret", "t3_mcp_server_update", "t3_environment_link", "t3_environment_unlink"}
	hardDeniedToolPrefixes = []string{"device_"}

	toolName = regexp.MustCompile(`^[A-Za-z0-9_./-]{1,128}$`)
)

func hardDenied(name string) bool {
	name = strings.ToLower(name)
	return slices.Contains(hardDeniedTools, name) ||
		slices.ContainsFunc(hardDeniedToolPrefixes, func(prefix string) bool { return strings.HasPrefix(name, prefix) })
}

// toolPolicy holds the exact names of the tools that a sandbox can use.
type toolPolicy map[string]bool

// newToolPolicy adds the tools of the operator to the default list. It skips empty names.
func newToolPolicy(extra []string) (toolPolicy, error) {
	policy := toolPolicy{}
	for _, name := range defaultAllowedTools {
		policy[name] = true
	}
	for _, name := range extra {
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		if !toolName.MatchString(name) {
			return nil, fmt.Errorf("allow T3 Code tools: %q is not a tool name", name)
		}
		if hardDenied(name) {
			return nil, fmt.Errorf("allow T3 Code tools: a sandbox can never use %q", name)
		}
		policy[name] = true
	}
	return policy, nil
}

func (p toolPolicy) allows(name string) bool { return p[name] && !hardDenied(name) }

// check refuses the parameters of a tools/call that name a tool outside the policy, also behind the
// proxy tool. It refuses what it cannot read.
func (p toolPolicy) check(params json.RawMessage) error {
	for {
		// A map keeps the exact keys. A struct would also take "NAME", which T3 Code ignores.
		var call map[string]json.RawMessage
		var name string
		// T3 Code trims a tool name, so a name with a space could mean another tool there.
		if json.Unmarshal(params, &call) != nil || json.Unmarshal(call["name"], &name) != nil || !toolName.MatchString(name) {
			return &RPCError{Code: mcpInvalidParams, Message: "a tool call needs an object with a valid tool name"}
		}
		if !p.allows(name) {
			return toolRefusedError(name)
		}
		if name != mcpToolProxy {
			return nil
		}
		params = call["arguments"]
	}
}

type toolRefusedError string

func (e toolRefusedError) Error() string {
	return fmt.Sprintf("The T3 Code tool %q is not available to a sandboxed agent.", string(e))
}

// filter keeps only the tools of the policy in a tools/list result.
func (p toolPolicy) filter(result json.RawMessage) (json.RawMessage, error) {
	var list map[string]json.RawMessage
	var tools []json.RawMessage
	if json.Unmarshal(result, &list) != nil || json.Unmarshal(list["tools"], &tools) != nil {
		return nil, errors.New("T3 Code sent a tool list that is not valid")
	}
	allowed := make([]json.RawMessage, 0, len(tools))
	for _, raw := range tools {
		var tool map[string]json.RawMessage
		var name string
		if json.Unmarshal(raw, &tool) == nil && json.Unmarshal(tool["name"], &name) == nil && p.allows(name) {
			allowed = append(allowed, raw)
		}
	}
	var err error
	if list["tools"], err = marshalUnescaped(allowed); err != nil {
		return nil, err
	}
	return marshalUnescaped(list)
}

// marshalUnescaped keeps <, > and &, whose escapes could take a list over the size limit.
func marshalUnescaped(v any) (json.RawMessage, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSpace(buf.Bytes()), nil
}

// t3MCPServer returns the server ID of T3 Code from the mcpServers of a session, or "". T3 Code also
// lists stdio and HTTP servers of the host, which a sandbox cannot reach.
func t3MCPServer(raw json.RawMessage) string {
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil {
		return ""
	}
	for _, rawEntry := range entries {
		var entry MCPServerEntry
		if json.Unmarshal(rawEntry, &entry) == nil && entry.Type == "acp" && entry.ServerID == t3MCPServerID {
			return entry.ServerID
		}
	}
	return ""
}

// setT3MCPServer records what T3 Code offers in the last load or resume of a session. It closes the
// connection of an offer that T3 Code withdrew, because T3 Code limits the open connections.
func (s *Server) setT3MCPServer(acpSessionID string, mcpServers json.RawMessage) {
	var withdrawn *mcpRelay
	s.mu.Lock()
	if sess, ok := s.sessions[acpSessionID]; ok {
		sess.t3MCPServerID = t3MCPServer(mcpServers)
		if sess.t3MCPServerID == "" {
			withdrawn, sess.mcp = sess.mcp, nil
		}
	}
	s.mu.Unlock()
	if withdrawn != nil {
		withdrawn.close()
	}
}

// mcpRelayOf returns the relay of a session. It returns nil if T3 Code offers no tools, or if the
// bridge client cannot carry the responses.
func (s *Server) mcpRelayOf(acpSessionID string) *mcpRelay {
	if _, ok := s.bridge.(MCPResponderBridgeClient); !ok {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[acpSessionID]
	if !ok || sess.t3MCPServerID == "" {
		return nil
	}
	if sess.mcp == nil {
		sess.mcp = &mcpRelay{server: s, serverID: sess.t3MCPServerID}
	}
	return sess.mcp
}

// offersT3MCP reports if a turn of the session can use the T3 Code tools: T3 Code offers them, and
// the bridge takes them for the agent. An older bridge does not advertise them, and it refuses a turn
// request with a field that it does not know. The bridge can change, so each turn asks again.
func (s *Server) offersT3MCP(ctx context.Context, acpSessionID string) bool {
	if s.mcpRelayOf(acpSessionID) == nil {
		return false
	}
	_, agentID, _ := s.sessionCreateSnapshot(acpSessionID)
	ctx, cancel := context.WithTimeout(ctx, mcpAgentsLimit)
	defer cancel()
	resp, err := s.bridge.Agents(ctx)
	if err != nil {
		fmt.Fprintf(s.errOut, "t3-ate-acp: this turn has no T3 Code tools: list agents: %v\n", err)
		return false
	}
	return slices.ContainsFunc(resp.Agents, func(a protocol.AgentDescriptor) bool { return a.ID == agentID && a.T3MCP })
}

// mcpRelay is the MCP client of one ACP session. It connects at the first call.
type mcpRelay struct {
	server   *Server
	serverID string

	mu     sync.Mutex
	conn   *mcpConnection
	closed bool
}

// mcpConnection has its ID or its error when ready closes.
type mcpConnection struct {
	ready chan struct{}
	id    string
	err   error
}

var errMCPClosed = errors.New("T3 Code does not offer its tools to this session any more")

// connection returns the open connection, or makes one. The connect goes on if its caller leaves,
// because T3 Code keeps a connection whose ID got lost.
func (r *mcpRelay) connection(ctx context.Context) (*mcpConnection, error) {
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, errMCPClosed
	}
	conn := r.conn
	if conn == nil {
		conn = &mcpConnection{ready: make(chan struct{})}
		r.conn = conn
		r.server.wg.Go(func() {
			id, err := r.connect()
			r.mu.Lock()
			defer r.mu.Unlock()
			if err == nil && r.closed {
				r.server.disconnectMCP(id)
				err = errMCPClosed
			}
			conn.id, conn.err = id, err
			if err != nil && r.conn == conn {
				r.conn = nil
			}
			close(conn.ready)
		})
	}
	r.mu.Unlock()
	select {
	case <-conn.ready:
		return conn, conn.err
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// close disconnects and lets no later call connect again. It never waits: a connect in progress
// disconnects itself when it ends. A disconnect does not stop a tool call that T3 Code runs.
func (r *mcpRelay) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	conn := r.conn
	r.closed, r.conn = true, nil
	if conn == nil {
		return
	}
	select {
	case <-conn.ready:
		if conn.err == nil {
			r.server.disconnectMCP(conn.id)
		}
	default:
	}
}

func (r *mcpRelay) drop(conn *mcpConnection) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.conn == conn {
		r.conn = nil
	}
}

func (r *mcpRelay) connect() (string, error) {
	// The end of Serve fails each call to the client, so this needs no other context.
	ctx, cancel := context.WithTimeout(context.Background(), mcpConnectLimit)
	defer cancel()
	raw, err := r.server.callClient(ctx, MethodMCPConnect, MCPConnectParams{ServerID: r.serverID})
	if err != nil {
		return "", fmt.Errorf("connect to the T3 Code tools: %w", err)
	}
	var res MCPConnectResult
	if err := json.Unmarshal(raw, &res); err != nil || res.ConnectionID == "" {
		return "", errors.New("connect to the T3 Code tools: the response has no connection ID")
	}
	if _, err := r.server.callClient(ctx, MethodMCPMessage, MCPMessageParams{
		ConnectionID: res.ConnectionID,
		Method:       MethodInitialize,
		Params: encodeJSON(map[string]any{
			"protocolVersion": t3MCPProtocolVersion,
			"capabilities":    EmptyObject{},
			"clientInfo":      Implementation{Name: "t3-ate-acp", Version: r.server.version},
		}),
	}); err != nil {
		r.server.disconnectMCP(res.ConnectionID)
		return "", fmt.Errorf("initialize the T3 Code tools: %w", err)
	}
	r.server.writeJSON(Notification{
		JSONRPC: JSONRPCVersion,
		Method:  MethodMCPMessage,
		Params:  MCPMessageParams{ConnectionID: res.ConnectionID, Method: "notifications/initialized"},
	})
	return res.ConnectionID, nil
}

// disconnectMCP does not wait for the response. A response with no waiting call is dropped.
func (s *Server) disconnectMCP(connectionID string) {
	s.writeJSON(ClientRequest{
		JSONRPC: JSONRPCVersion,
		ID:      s.clientCalls.nextID(),
		Method:  MethodMCPDisconnect,
		Params:  MCPDisconnectParams{ConnectionID: connectionID},
	})
}

// disconnectAllMCP closes the connections of all sessions at the end of Serve.
func (s *Server) disconnectAllMCP() {
	s.mu.Lock()
	var relays []*mcpRelay
	for _, sess := range s.sessions {
		if sess.mcp != nil && !slices.Contains(relays, sess.mcp) { // two IDs can share a session
			relays = append(relays, sess.mcp)
		}
	}
	s.mu.Unlock()
	for _, relay := range relays {
		relay.close()
	}
}

// How a T3 Code error says that its connection is of no use. The error has no code for this.
const (
	// T3 Code does not know the ID, for example after a restart of its provider session.
	mcpUnknownConnection = "Unknown MCP-over-ACP connection"
	// The MCP endpoint of T3 Code refused the message.
	mcpEndpointRefused = "T3 Code MCP endpoint responded with HTTP "
	// The endpoint has lost the MCP session.
	mcpSessionLost = mcpEndpointRefused + "404"
)

// message sends one MCP request to T3 Code. It connects again if the connection is lost, and repeats
// the request only when T3 Code did not run it.
func (r *mcpRelay) message(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	for attempt := 0; ; attempt++ {
		conn, err := r.connection(ctx)
		if err != nil {
			return nil, err
		}
		result, err := r.server.callClient(ctx, MethodMCPMessage, MCPMessageParams{ConnectionID: conn.id, Method: method, Params: params})
		var rpcErr *RPCError
		if !errors.As(err, &rpcErr) {
			return result, err
		}
		unknown := strings.Contains(rpcErr.Message, mcpUnknownConnection)
		refused := strings.Contains(rpcErr.Message, mcpEndpointRefused)
		if unknown || refused {
			r.drop(conn)
		}
		if refused {
			r.server.disconnectMCP(conn.id)
		}
		if notRun := unknown || strings.Contains(rpcErr.Message, mcpSessionLost); !notRun || attempt > 0 {
			return nil, err
		}
	}
}

// call runs one MCP call of an actor under the tool policy.
func (r *mcpRelay) call(ctx context.Context, method string, params json.RawMessage) protocol.MCPCallResponse {
	if !slices.Contains(mcpMethods, method) {
		return mcpFailure(&RPCError{Code: mcpUnknownMethod, Message: fmt.Sprintf("the MCP method %q is not available", method)})
	}
	if method == mcpToolsCall {
		if err := r.server.t3MCPTools.check(params); err != nil {
			var refused toolRefusedError
			if errors.As(err, &refused) {
				fmt.Fprintf(r.server.errOut, "t3-ate-acp: refused T3 Code tool %q for a sandbox\n", string(refused))
				return protocol.MCPCallResponse{Result: encodeJSON(map[string]any{
					"content": []TextContent{{Type: "text", Text: refused.Error()}},
					"isError": true,
				})}
			}
			return mcpFailure(err)
		}
	}
	result, err := r.message(ctx, method, params)
	if err == nil && method == mcpToolsList {
		result, err = r.server.t3MCPTools.filter(result)
	}
	if err != nil {
		return mcpFailure(err)
	}
	if len(bytes.TrimSpace(result)) == 0 {
		result = json.RawMessage("null")
	}
	return protocol.MCPCallResponse{Result: result}
}

func mcpFailure(err error) protocol.MCPCallResponse {
	code := mcpRelayFailed
	var rpcErr *RPCError
	if errors.As(err, &rpcErr) && rpcErr.Code != 0 {
		code = rpcErr.Code
	}
	return protocol.MCPCallResponse{Error: &protocol.MCPCallError{Code: code, Message: err.Error()}}
}

// mcpTurn runs the MCP calls of one turn next to its event stream. A nil mcpTurn ignores them.
type mcpTurn struct {
	relay    *mcpRelay
	bridge   MCPResponderBridgeClient
	threadID string

	ctx     context.Context
	cancel  context.CancelFunc
	slots   chan struct{}   // calls that T3 Code runs
	answers chan struct{}   // calls with no delivered response
	seen    map[string]bool // call IDs, used only by the event stream
	wg      sync.WaitGroup
}

func (s *Server) newMCPTurn(ctx context.Context, acpSessionID, threadID string) *mcpTurn {
	relay := s.mcpRelayOf(acpSessionID)
	if relay == nil {
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	return &mcpTurn{
		relay:    relay,
		bridge:   s.bridge.(MCPResponderBridgeClient),
		threadID: threadID,
		ctx:      ctx,
		cancel:   cancel,
		slots:    make(chan struct{}, maxMCPCalls),
		answers:  make(chan struct{}, maxMCPAnswers),
		seen:     make(map[string]bool),
	}
}

// start runs one call and never waits, so that the event stream goes on. It refuses a call at once if
// maxMCPCalls run. A stream can repeat an event, and a call can have an effect, so each call ID runs
// once.
func (t *mcpTurn) start(ev protocol.TurnEvent) {
	if t == nil || ev.MCPCallID == "" || t.seen[ev.MCPCallID] {
		return
	}
	t.seen[ev.MCPCallID] = true
	select {
	case t.answers <- struct{}{}:
	default:
		// factory-artifacts lets fewer calls wait, so only a broken bridge gets here.
		fmt.Fprintf(t.relay.server.errOut, "t3-ate-acp: dropped MCP call %s of turn %s: %d calls have no response\n", ev.MCPCallID, ev.TaskID, maxMCPAnswers)
		return
	}
	run := false
	select {
	case t.slots <- struct{}{}:
		run = true
	default:
	}
	ctx, cancel := context.WithTimeout(t.ctx, mcpCallLimit)
	t.wg.Go(func() {
		defer func() { <-t.answers }()
		defer cancel()
		resp := mcpFailure(fmt.Errorf("too many calls of T3 Code tools: %d run already, try again later", maxMCPCalls))
		if run {
			resp = t.relay.call(ctx, ev.MCPMethod, ev.MCPParams)
			<-t.slots // before the response, because the agent can send its next call at once
		}
		if ctx.Err() != nil {
			return // The turn ended, or factory-artifacts does not wait any more.
		}
		if raw, err := resp.Encode(); err != nil {
			resp = mcpFailure(fmt.Errorf("T3 Code sent a result that is not valid: %w", err))
		} else if len(raw) > protocol.MaxMCPResponseBytes {
			resp = mcpFailure(fmt.Errorf("the T3 Code result has %d bytes, and the limit is %d", len(raw), protocol.MaxMCPResponseBytes))
		}
		if err := t.bridge.RespondMCP(ctx, t.threadID, ev.TaskID, ev.MCPCallID, resp); err != nil && t.ctx.Err() == nil {
			fmt.Fprintf(t.relay.server.errOut, "t3-ate-acp: answer MCP call %s of turn %s: %v\n", ev.MCPCallID, ev.TaskID, err)
		}
	})
}

// stop ends the wait for the calls that still run. ACP cannot cancel one MCP request, so T3 Code can
// finish a tool call that it got before, and the server drops the response.
func (t *mcpTurn) stop() {
	if t != nil {
		t.cancel()
		t.wg.Wait()
	}
}

// encodeJSON marshals a value of this package, which cannot fail.
func encodeJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}
