package acp

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// ServerConfig configures an ACP stdio JSON-RPC 2.0 server.
type ServerConfig struct {
	Bridge            BridgeClient
	In                io.Reader
	Out               io.Writer
	Err               io.Writer
	Version           string
	DefaultAgent      string
	DisableGitContext bool
	GitDetector       GitDetector
}

type sessionState struct {
	acpSessionID    string
	kagentSessionID string
	createRequestID string
	agentID         string
	actorAtespace   string
	actorName       string
	cwd             string
	gitCtx          *GitContext
	gitContextSent  bool
	activeTurn      *activeTurnState
}

func (st *sessionState) isActorSession() bool {
	return st != nil && st.actorAtespace != "" && st.actorName != ""
}

// Server runs an ACP JSON-RPC 2.0 loop over stdio backed by a BridgeClient.
type Server struct {
	bridge            BridgeClient
	in                io.Reader
	out               io.Writer
	errOut            io.Writer
	version           string
	defaultAgent      string
	disableGitContext bool
	gitDetector       GitDetector

	writeMu sync.Mutex

	mu       sync.Mutex
	sessions map[string]*sessionState
	toolIDs  map[string]map[string]bool // session/new session ID to its tool call IDs

	wg sync.WaitGroup
}

// NewServer creates a new ACP Server.
func NewServer(cfg ServerConfig) (*Server, error) {
	if cfg.Bridge == nil {
		return nil, errors.New("bridge client is required")
	}
	if cfg.In == nil || cfg.Out == nil {
		return nil, errors.New("input and output streams are required")
	}
	errOut := cfg.Err
	if errOut == nil {
		errOut = io.Discard
	}
	version := strings.TrimSpace(cfg.Version)
	if version == "" {
		version = "dev"
	}
	detector := cfg.GitDetector
	if detector == nil {
		detector = DetectGitContext
	}
	return &Server{
		bridge:            cfg.Bridge,
		in:                cfg.In,
		out:               cfg.Out,
		errOut:            errOut,
		version:           version,
		defaultAgent:      strings.TrimSpace(cfg.DefaultAgent),
		disableGitContext: cfg.DisableGitContext,
		gitDetector:       detector,
		sessions:          make(map[string]*sessionState),
		toolIDs:           make(map[string]map[string]bool),
	}, nil
}

// Serve reads newline-delimited JSON-RPC 2.0 messages until EOF or ctx cancellation.
// Active prompt turns run in background goroutines so session/cancel notifications
// on stdin are processed immediately.
func (s *Server) Serve(ctx context.Context) error {
	type readResult struct {
		line []byte
		err  error
	}

	lineCh := make(chan readResult, 1)
	go func() {
		defer close(lineCh)
		reader := bufio.NewReaderSize(s.in, 64*1024)
		for {
			line, err := reader.ReadBytes('\n')
			select {
			case lineCh <- readResult{line: line, err: err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()

	defer s.wg.Wait()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case res, ok := <-lineCh:
			if !ok {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return nil
			}
			if len(res.line) > 0 {
				trimmed := strings.TrimSpace(string(res.line))
				if trimmed != "" {
					s.handleLine(ctx, []byte(trimmed))
				}
			}
			if res.err != nil {
				if errors.Is(res.err, io.EOF) {
					return nil
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return fmt.Errorf("read stdin: %w", res.err)
			}
		}
	}
}

func (s *Server) handleLine(ctx context.Context, raw []byte) {
	var req Request
	if err := json.Unmarshal(raw, &req); err != nil {
		s.writeError(json.RawMessage("null"), ErrCodeParseError, "parse error: "+err.Error())
		return
	}
	if req.JSONRPC != "" && req.JSONRPC != JSONRPCVersion {
		if !req.IsNotification() {
			s.writeError(req.ID, ErrCodeInvalidRequest, "unsupported jsonrpc version")
		}
		return
	}
	if req.Method == "" {
		if !req.IsNotification() {
			s.writeError(req.ID, ErrCodeInvalidRequest, "missing method")
		}
		return
	}

	switch req.Method {
	case MethodInitialize:
		s.handleInitialize(&req)
	case MethodAuthenticate:
		s.handleAuthenticate(&req)
	case MethodSessionNew:
		s.handleSessionNew(ctx, &req)
	case MethodSessionList:
		s.handleSessionList(ctx, &req)
	case MethodSessionLoad:
		s.handleSessionLoad(ctx, &req)
	case MethodSessionResume:
		s.handleSessionResume(ctx, &req)
	case MethodSessionSetModel:
		s.handleSessionSetModel(ctx, &req)
	case MethodSessionSetMode:
		s.handleSessionSetMode(&req)
	case MethodSessionSetConfigOption:
		s.handleSessionSetConfigOption(ctx, &req)
	case MethodSessionPrompt:
		s.handleSessionPrompt(ctx, &req)
	case MethodSessionCancel:
		s.handleSessionCancel(ctx, &req)
	default:
		if !req.IsNotification() {
			s.writeError(req.ID, ErrCodeMethodNotFound, fmt.Sprintf("method not found: %s", req.Method))
		}
	}
}

func (s *Server) handleInitialize(req *Request) {
	if len(req.Params) > 0 && string(req.Params) != "null" {
		var params InitializeParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			s.writeError(req.ID, ErrCodeInvalidParams, "invalid initialize params: "+err.Error())
			return
		}
	}

	res := InitializeResult{
		ProtocolVersion: ProtocolVersion,
		AgentInfo: Implementation{
			Name:    AgentName,
			Title:   AgentTitle,
			Version: s.version,
		},
		AgentCapabilities: AgentCapabilities{
			LoadSession: true,
			SessionCapabilities: &SessionCapabilities{
				List:   &EmptyObject{},
				Resume: &EmptyObject{},
			},
			PromptCapabilities: &PromptCapabilities{
				Image:           true,
				EmbeddedContext: true,
			},
		},
		AuthMethods: []AuthMethod{},
	}
	s.writeResult(req.ID, res)
}

func (s *Server) handleAuthenticate(req *Request) {
	if len(req.Params) > 0 && string(req.Params) != "null" {
		var params AuthenticateParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			s.writeError(req.ID, ErrCodeInvalidParams, "invalid authenticate params: "+err.Error())
			return
		}
	}
	s.writeResult(req.ID, EmptyObject{})
}

func (s *Server) handleSessionNew(ctx context.Context, req *Request) {
	var params SessionNewParams
	if len(req.Params) > 0 && string(req.Params) != "null" {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			s.writeError(req.ID, ErrCodeInvalidParams, "invalid session/new params: "+err.Error())
			return
		}
	}
	// params.MCPServers is intentionally accepted and ignored: kagent sandboxes
	// use ate-controlled MCPs rather than host-local T3 stdio MCP servers.

	agentsResp, err := s.bridge.Agents(ctx)
	if err != nil {
		s.writeError(req.ID, ErrCodeServerError, fmt.Sprintf("list kagent agents: %v", err))
		return
	}

	var gitCtx *GitContext
	var repoSlug string
	if !s.disableGitContext && params.Cwd != "" {
		gitCtx = s.gitDetector(ctx, params.Cwd)
		if gitCtx != nil {
			repoSlug = gitCtx.RepoSlug
		}
	}

	selectedAgent := selectDefaultAgent(agentsResp, s.defaultAgent, repoSlug)
	acpSessionID := "t3-" + uuid.NewString()

	// Lazy materialization: record session locally WITHOUT calling POST /v1/threads.
	// This keeps passive T3 probes zero-cost and allows session/set_model or
	// session/set_config_option to select the desired kagent Agent before first turn.
	s.mu.Lock()
	s.sessions[acpSessionID] = &sessionState{
		acpSessionID:    acpSessionID,
		createRequestID: acpSessionID,
		agentID:         selectedAgent,
		cwd:             params.Cwd,
		gitCtx:          gitCtx,
	}
	s.toolIDs[acpSessionID] = make(map[string]bool)
	s.mu.Unlock()

	models, modes, configOptions := buildSessionMetadata(agentsResp.Agents, selectedAgent)
	s.writeResult(req.ID, SessionNewResult{
		SessionID:     acpSessionID,
		Models:        models,
		Modes:         modes,
		ConfigOptions: configOptions,
	})
	s.emitAvailableCommands(acpSessionID)
}

func (s *Server) handleSessionList(ctx context.Context, req *Request) {
	var params SessionListParams
	if len(req.Params) > 0 && string(req.Params) != "null" {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			s.writeError(req.ID, ErrCodeInvalidParams, "invalid session/list params: "+err.Error())
			return
		}
	}

	fallbackCwd := strings.TrimSpace(params.Cwd)
	if fallbackCwd == "" {
		fallbackCwd = "/"
	}

	threadsResp, err := s.bridge.ListThreads(ctx, "")
	if err != nil {
		s.writeError(req.ID, ErrCodeServerError, fmt.Sprintf("list threads: %v", err))
		return
	}

	seenThreadSessions := make(map[string]struct{}, len(threadsResp.Threads))
	seenActorNames := make(map[string]struct{}, len(threadsResp.Threads))
	sessions := make([]SessionInfo, 0, len(threadsResp.Threads))
	for _, t := range threadsResp.Threads {
		title := strings.TrimSpace(t.Name)
		if title == "" {
			title = t.SessionID
		}
		updatedAt := ""
		if !t.CreatedAt.IsZero() {
			updatedAt = t.CreatedAt.UTC().Format(time.RFC3339)
		}
		cwd := strings.TrimSpace(s.knownCwd(t.SessionID))
		if cwd == "" {
			cwd = fallbackCwd
		}
		sessions = append(sessions, SessionInfo{
			SessionID: t.SessionID,
			Cwd:       cwd,
			Title:     title,
			UpdatedAt: updatedAt,
		})
		if t.SessionID != "" {
			seenThreadSessions[t.SessionID] = struct{}{}
		}
		if t.ActorName != "" {
			seenActorNames[t.ActorName] = struct{}{}
		}
	}

	// Best-effort: surface cluster & factory Substrate actors in session/list so
	// operators can import and monitor/control them as native T3 threads.
	if actorsResp, actErr := s.bridge.ListActors(ctx, ""); actErr == nil && actorsResp != nil && len(actorsResp.Actors) > 0 {
		actors := make([]protocol.ActorSummary, len(actorsResp.Actors))
		copy(actors, actorsResp.Actors)
		SortActorsForSessionList(actors)
		for _, a := range actors {
			if len(sessions) >= maxListedSessions {
				break
			}
			if a.Atespace == "" || a.Name == "" {
				continue
			}
			if a.OwnedByBridge {
				if _, dup := seenThreadSessions[a.SessionID]; dup {
					continue
				}
				if _, dup := seenActorNames[a.Name]; dup {
					continue
				}
			}
			sessions = append(sessions, SessionInfo{
				SessionID: FormatActorSessionID(a.Atespace, a.Name),
				Cwd:       fallbackCwd,
				Title:     FormatActorSessionTitle(a),
			})
		}
	} else if actErr != nil {
		fmt.Fprintf(s.errOut, "t3-ate-acp: list actors during session/list: %v\n", actErr)
	}

	if len(sessions) > maxListedSessions {
		sessions = sessions[:maxListedSessions]
	}
	s.writeResult(req.ID, SessionListResult{Sessions: sessions})
}

func (s *Server) handleSessionLoad(ctx context.Context, req *Request) {
	var params SessionLoadParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		s.writeError(req.ID, ErrCodeInvalidParams, "invalid session/load params: "+err.Error())
		return
	}
	if strings.TrimSpace(params.SessionID) == "" {
		s.writeError(req.ID, ErrCodeInvalidParams, "sessionId is required")
		return
	}

	kagentID, agentID, err := s.resolveSession(ctx, params.SessionID, params.Cwd)
	if err != nil {
		s.writeError(req.ID, ErrCodeServerError, err.Error())
		return
	}

	agentsResp, err := s.bridge.Agents(ctx)
	if err != nil {
		s.writeError(req.ID, ErrCodeServerError, fmt.Sprintf("list kagent agents: %v", err))
		return
	}

	if atespace, actorName, isActor := s.sessionActorRef(params.SessionID); isActor {
		detail, detailErr := s.bridge.GetActor(ctx, atespace, actorName)
		if detailErr != nil {
			s.writeError(req.ID, ErrCodeServerError, fmt.Sprintf("load actor %s/%s: %v", atespace, actorName, detailErr))
			return
		}
		s.emitSessionUpdate(params.SessionID, MessageChunkUpdate{
			SessionUpdate: UpdateAgentMessageChunk,
			Content:       TextContent{Type: "text", Text: formatActorSessionOverview(detail)},
			Meta:          map[string]any{"isReplay": true},
		})
		if detail != nil && detail.Interactive && detail.SessionID != "" {
			if history, histErr := s.bridge.GetHistory(ctx, detail.SessionID); histErr == nil && history != nil {
				for _, msg := range history.Messages {
					chunkType := UpdateAgentMessageChunk
					if strings.EqualFold(msg.Role, "user") {
						chunkType = UpdateUserMessageChunk
					}
					s.emitSessionUpdate(params.SessionID, MessageChunkUpdate{
						SessionUpdate: chunkType,
						Content:       TextContent{Type: "text", Text: msg.Text},
						Meta:          map[string]any{"isReplay": true},
					})
				}
			} else if histErr != nil {
				fmt.Fprintf(s.errOut, "t3-ate-acp: load history for actor %s/%s (session %s): %v\n", atespace, actorName, detail.SessionID, histErr)
			}
		}
	} else if kagentID != "" {
		history, err := s.bridge.GetHistory(ctx, kagentID)
		if err != nil {
			s.writeError(req.ID, ErrCodeServerError, fmt.Sprintf("load thread history: %v", err))
			return
		}
		for _, msg := range history.Messages {
			chunkType := UpdateAgentMessageChunk
			if strings.EqualFold(msg.Role, "user") {
				chunkType = UpdateUserMessageChunk
			}
			s.emitSessionUpdate(params.SessionID, MessageChunkUpdate{
				SessionUpdate: chunkType,
				Content:       TextContent{Type: "text", Text: msg.Text},
				Meta:          map[string]any{"isReplay": true},
			})
		}
	}

	if agentID == "" || !hasAgent(agentsResp.Agents, agentID) {
		agentID = selectDefaultAgent(agentsResp, s.defaultAgent, "")
	}
	models, modes, configOptions := buildSessionMetadata(agentsResp.Agents, agentID)
	s.writeResult(req.ID, SessionStateResult{
		Models:        models,
		Modes:         modes,
		ConfigOptions: configOptions,
	})
	s.emitAvailableCommands(params.SessionID)
}

func (s *Server) handleSessionResume(ctx context.Context, req *Request) {
	var params SessionResumeParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		s.writeError(req.ID, ErrCodeInvalidParams, "invalid session/resume params: "+err.Error())
		return
	}
	if strings.TrimSpace(params.SessionID) == "" {
		s.writeError(req.ID, ErrCodeInvalidParams, "sessionId is required")
		return
	}

	_, agentID, err := s.resolveSession(ctx, params.SessionID, params.Cwd)
	if err != nil {
		s.writeError(req.ID, ErrCodeServerError, err.Error())
		return
	}

	agentsResp, err := s.bridge.Agents(ctx)
	if err != nil {
		s.writeError(req.ID, ErrCodeServerError, fmt.Sprintf("list kagent agents: %v", err))
		return
	}

	if agentID == "" || !hasAgent(agentsResp.Agents, agentID) {
		agentID = selectDefaultAgent(agentsResp, s.defaultAgent, "")
	}
	// Resume resolves the session WITHOUT replaying message history.
	models, modes, configOptions := buildSessionMetadata(agentsResp.Agents, agentID)
	s.writeResult(req.ID, SessionStateResult{
		Models:        models,
		Modes:         modes,
		ConfigOptions: configOptions,
	})
	s.emitAvailableCommands(params.SessionID)
}

func (s *Server) handleSessionSetModel(ctx context.Context, req *Request) {
	var params SessionSetModelParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		s.writeError(req.ID, ErrCodeInvalidParams, "invalid session/set_model params: "+err.Error())
		return
	}
	if strings.TrimSpace(params.SessionID) == "" || strings.TrimSpace(params.ModelID) == "" {
		s.writeError(req.ID, ErrCodeInvalidParams, "sessionId and modelId are required")
		return
	}

	configOptions, rpcErr := s.setSessionAgent(ctx, params.SessionID, params.ModelID)
	if rpcErr != nil {
		s.writeError(req.ID, rpcErr.Code, rpcErr.Message)
		return
	}

	s.writeResult(req.ID, EmptyObject{})
	s.emitSessionUpdate(params.SessionID, ConfigOptionUpdate{
		SessionUpdate: UpdateConfigOptionUpdate,
		ConfigOptions: configOptions,
	})
}

func (s *Server) handleSessionSetConfigOption(ctx context.Context, req *Request) {
	var params SessionSetConfigOptionParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		s.writeError(req.ID, ErrCodeInvalidParams, "invalid session/set_config_option params: "+err.Error())
		return
	}
	if strings.TrimSpace(params.SessionID) == "" || strings.TrimSpace(params.ConfigID) == "" {
		s.writeError(req.ID, ErrCodeInvalidParams, "sessionId and configId are required")
		return
	}
	if params.ConfigID != ConfigIDModel {
		s.writeError(req.ID, ErrCodeInvalidParams, fmt.Sprintf("unsupported config option %q", params.ConfigID))
		return
	}
	if strings.TrimSpace(params.Value) == "" {
		s.writeError(req.ID, ErrCodeInvalidParams, "value is required")
		return
	}

	configOptions, rpcErr := s.setSessionAgent(ctx, params.SessionID, params.Value)
	if rpcErr != nil {
		s.writeError(req.ID, rpcErr.Code, rpcErr.Message)
		return
	}

	s.writeResult(req.ID, SessionSetConfigOptionResult{ConfigOptions: configOptions})
	s.emitSessionUpdate(params.SessionID, ConfigOptionUpdate{
		SessionUpdate: UpdateConfigOptionUpdate,
		ConfigOptions: configOptions,
	})
}

func (s *Server) handleSessionSetMode(req *Request) {
	var params SessionSetModeParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		s.writeError(req.ID, ErrCodeInvalidParams, "invalid session/set_mode params: "+err.Error())
		return
	}
	s.mu.Lock()
	_, ok := s.sessions[params.SessionID]
	s.mu.Unlock()
	if !ok {
		s.writeError(req.ID, ErrCodeServerError, fmt.Sprintf("session %q not found", params.SessionID))
		return
	}
	if params.ModeID != ModeAteSandbox {
		s.writeError(req.ID, ErrCodeInvalidParams, fmt.Sprintf("unsupported mode %q: only %q is supported (%s)", params.ModeID, ModeAteSandbox, ModeAteSandboxDescription))
		return
	}
	s.writeResult(req.ID, EmptyObject{})
}

func (s *Server) setSessionAgent(ctx context.Context, sessionID, newAgentID string) ([]ConfigOption, *RPCError) {
	agentsResp, err := s.bridge.Agents(ctx)
	if err != nil {
		return nil, &RPCError{Code: ErrCodeServerError, Message: fmt.Sprintf("list kagent agents: %v", err)}
	}
	if !hasAgent(agentsResp.Agents, newAgentID) {
		return nil, &RPCError{Code: ErrCodeInvalidParams, Message: fmt.Sprintf("unknown kagent agent %q", newAgentID)}
	}

	s.mu.Lock()
	sess, ok := s.sessions[sessionID]
	if !ok {
		s.mu.Unlock()
		return nil, &RPCError{Code: ErrCodeServerError, Message: fmt.Sprintf("session %q not found", sessionID)}
	}
	if sess.activeTurn != nil {
		s.mu.Unlock()
		return nil, &RPCError{
			Code:    ErrCodeServerError,
			Message: fmt.Sprintf("cannot switch kagent agent while session %q has an active turn in progress", sessionID),
		}
	}
	if sess.isActorSession() {
		// T3 Code unconditionally calls session/set_config_option(model) after
		// session/load on imported threads to sync the project's default model.
		// Keep the actor binding unchanged and return valid config options so
		// opening an imported factory actor thread succeeds cleanly.
		current := sess.agentID
		s.mu.Unlock()
		if current == "" || !hasAgent(agentsResp.Agents, current) {
			current = newAgentID
		}
		_, _, configOptions := buildSessionMetadata(agentsResp.Agents, current)
		return configOptions, nil
	}
	if sess.kagentSessionID != "" && sess.agentID != newAgentID {
		current := sess.agentID
		s.mu.Unlock()
		return nil, &RPCError{
			Code:    ErrCodeServerError,
			Message: fmt.Sprintf("cannot switch kagent agent from %q to %q: this thread is already bound to its kagent agent and atespace; start a new thread or run /ate-delete", current, newAgentID),
		}
	}
	if sess.agentID != newAgentID {
		// The bridge answers a repeated create key with the first thread, whatever its agent.
		sess.createRequestID = uuid.NewString()
	}
	sess.agentID = newAgentID
	s.mu.Unlock()

	_, _, configOptions := buildSessionMetadata(agentsResp.Agents, newAgentID)
	return configOptions, nil
}

func (s *Server) handleSessionPrompt(ctx context.Context, req *Request) {
	var params SessionPromptParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		s.writeError(req.ID, ErrCodeInvalidParams, "invalid session/prompt params: "+err.Error())
		return
	}
	if strings.TrimSpace(params.SessionID) == "" {
		s.writeError(req.ID, ErrCodeInvalidParams, "sessionId is required")
		return
	}

	turnCtx, cancel := context.WithCancel(ctx)
	turnState := &activeTurnState{cancel: cancel}

	s.mu.Lock()
	sess, ok := s.sessions[params.SessionID]
	if !ok {
		s.mu.Unlock()
		cancel()
		s.writeError(req.ID, ErrCodeServerError, fmt.Sprintf("session %q not found", params.SessionID))
		return
	}
	if sess.activeTurn != nil {
		s.mu.Unlock()
		cancel()
		s.writeError(req.ID, ErrCodeServerError, fmt.Sprintf("session %q already has an active turn in progress", params.SessionID))
		return
	}
	sess.activeTurn = turnState
	s.mu.Unlock()

	// Copy req.ID so the goroutine owns its slice cleanly.
	reqID := append(json.RawMessage(nil), req.ID...)
	s.wg.Add(1)
	go s.runPrompt(turnCtx, reqID, params, turnState)
}

func (s *Server) runPrompt(turnCtx context.Context, reqID json.RawMessage, params SessionPromptParams, turnState *activeTurnState) {
	var clearOnce sync.Once
	clearActiveTurn := func() {
		clearOnce.Do(func() {
			turnState.cancel()
			turnState.end()
			s.mu.Lock()
			if sess, ok := s.sessions[params.SessionID]; ok && sess.activeTurn == turnState {
				sess.activeTurn = nil
			}
			s.mu.Unlock()
		})
	}
	defer func() {
		clearActiveTurn()
		s.wg.Done()
	}()

	respondResult := func(res SessionPromptResult) {
		clearActiveTurn()
		s.writeResult(reqID, res)
	}
	respondError := func(code int, msg string) {
		clearActiveTurn()
		s.writeError(reqID, code, msg)
	}

	turnReq, err := buildTurnRequest(params.Prompt)
	if err != nil {
		respondError(ErrCodeInvalidParams, err.Error())
		return
	}

	sendTurn := func(kagentSessionID string, turnReq protocol.TurnRequest) {
		turnState.begin(kagentSessionID, turnReq.MessageID)
		s.streamTurnEvents(turnCtx, params.SessionID, kagentSessionID, turnState, false, respondResult, respondError, func(onEvent func(protocol.TurnEvent) error) error {
			return s.bridge.RunTurn(turnCtx, kagentSessionID, turnReq, onEvent)
		})
	}

	executeAction := func(action actorPromptAction) {
		switch action.kind {
		case actorActionReply:
			s.emitSessionUpdate(params.SessionID, MessageChunkUpdate{
				SessionUpdate: UpdateAgentMessageChunk,
				Content:       TextContent{Type: "text", Text: action.reply},
			})
			respondResult(SessionPromptResult{StopReason: protocol.StopEndTurn})
		case actorActionWatch:
			s.streamTurnEvents(turnCtx, params.SessionID, action.kagentSessionID, turnState, true, respondResult, respondError, func(onEvent func(protocol.TurnEvent) error) error {
				return s.bridge.WatchThread(turnCtx, action.kagentSessionID, onEvent)
			})
		case actorActionSendTurn:
			sendTurn(action.kagentSessionID, action.turnReq)
		}
	}

	// Built-in /ate-* slash commands run directly without materializing a session.
	if len(turnReq.Images) == 0 {
		if cmd, args, ok := parseSlashCommand(turnReq.Text); ok {
			action, cmdErr := s.planSlashCommand(turnCtx, params.SessionID, turnReq.MessageID, cmd, args)
			if cmdErr != nil {
				if turnState.isCancelled() || errors.Is(cmdErr, context.Canceled) {
					respondResult(SessionPromptResult{StopReason: protocol.StopCancelled})
					return
				}
				respondError(ErrCodeServerError, s.explainLostThread(turnCtx, params.SessionID, cmdErr).Error())
				return
			}
			executeAction(action)
			return
		}
	}

	// Imported factory Substrate actor sessions support interactive kagent
	// steering, live watch, history, and restart when backed by a delegated
	// identity, with automatic monitor/control fallback otherwise.
	if atespace, actorName, isActor := s.sessionActorRef(params.SessionID); isActor {
		action, actorErr := s.planActorPrompt(turnCtx, params.SessionID, atespace, actorName, turnReq)
		if actorErr != nil {
			if turnState.isCancelled() || errors.Is(actorErr, context.Canceled) {
				respondResult(SessionPromptResult{StopReason: protocol.StopCancelled})
				return
			}
			respondError(ErrCodeServerError, s.explainLostThread(turnCtx, params.SessionID, actorErr).Error())
			return
		}
		executeAction(action)
		return
	}

	kagentID, agentID, createReqID := s.sessionCreateSnapshot(params.SessionID)
	if kagentID == "" {
		title := buildThreadTitle(params.SessionID, turnReq.Text)
		detail, err := s.bridge.CreateThread(turnCtx, protocol.CreateThreadRequest{
			AgentID:   agentID,
			RequestID: createReqID,
			Title:     title,
		})
		if err != nil {
			if turnState.isCancelled() || errors.Is(err, context.Canceled) {
				respondResult(SessionPromptResult{StopReason: protocol.StopCancelled})
				return
			}
			respondError(ErrCodeServerError, fmt.Sprintf("create thread: %v", err))
			return
		}
		kagentID = detail.SessionID
		s.mu.Lock()
		if sess, ok := s.sessions[params.SessionID]; ok {
			sess.kagentSessionID = kagentID
			if detail.AgentID != "" {
				sess.agentID = detail.AgentID
			}
		}
		s.mu.Unlock()

		// If cancel arrived right as CreateThread succeeded, keep the bound
		// kagentSessionID so it is not orphaned, and exit cleanly as cancelled.
		if turnState.isCancelled() || turnCtx.Err() != nil {
			respondResult(SessionPromptResult{StopReason: protocol.StopCancelled})
			return
		}
	}

	if preamble := s.consumeFirstTurnGitPreamble(turnCtx, params.SessionID); preamble != "" {
		if strings.TrimSpace(turnReq.Text) != "" {
			turnReq.Text = preamble + "\n\n" + turnReq.Text
		} else {
			turnReq.Text = preamble
		}
	}

	sendTurn(kagentID, turnReq)
}

func (s *Server) streamTurnEvents(
	ctx context.Context,
	acpSessionID string,
	kagentSessionID string,
	turnState *activeTurnState,
	isWatch bool,
	respondResult func(SessionPromptResult),
	respondError func(int, string),
	streamFn func(onEvent func(protocol.TurnEvent) error) error,
) {
	tools := toolCalls{
		newID: func(agentID string) string { return s.claimToolID(acpSessionID, agentID) },
		ids:   make(map[string]string),
	}
	var (
		stopReason string
		doneErr    string
		sawDone    bool
	)

	runErr := streamFn(func(ev protocol.TurnEvent) error {
		switch ev.Type {
		case protocol.EventStarted:
			// Other events can carry the ID of an older turn that this one interrupts.
			turnState.setTaskID(ev.TaskID)
		case protocol.EventPhase:
			msg := formatPhaseMessage(ev.Phase, ev.Detail)
			if msg != "" {
				s.emitSessionUpdate(acpSessionID, MessageChunkUpdate{
					SessionUpdate: UpdateAgentThoughtChunk,
					Content:       TextContent{Type: "text", Text: msg},
				})
			}
		case protocol.EventThought:
			if ev.Text != "" {
				s.emitSessionUpdate(acpSessionID, MessageChunkUpdate{
					SessionUpdate: UpdateAgentThoughtChunk,
					Content:       TextContent{Type: "text", Text: ev.Text},
				})
			}
		case protocol.EventText:
			if ev.Text != "" {
				s.emitSessionUpdate(acpSessionID, MessageChunkUpdate{
					SessionUpdate: UpdateAgentMessageChunk,
					Content:       TextContent{Type: "text", Text: ev.Text},
				})
			}
		case protocol.EventToolCall:
			status := ev.ToolStatus
			if !isTerminalToolStatus(status) {
				status = protocol.ToolStatusInProgress
			}
			title := ev.ToolName
			if title == "" {
				title = "tool"
			}
			s.emitSessionUpdate(acpSessionID, ToolCallUpdate{
				SessionUpdate: UpdateToolCall,
				ToolCallID:    tools.call(ev.ToolCallID, ev.ToolName, status),
				Title:         title,
				Kind:          inferToolKind(title),
				Status:        status,
				RawInput:      ev.ToolInput,
			})
		case protocol.EventToolResult:
			status := ev.ToolStatus
			switch status {
			case "":
				status = protocol.ToolStatusCompleted
			case protocol.ToolStatusInProgress, protocol.ToolStatusCompleted:
			default:
				status = protocol.ToolStatusFailed
			}
			toolID, open := tools.result(ev.ToolCallID, ev.ToolName, status)
			if !open {
				return nil
			}
			update := ToolCallStatusUpdate{
				SessionUpdate: UpdateToolCallUpdate,
				ToolCallID:    toolID,
				Status:        status,
				RawOutput:     ev.ToolOutput,
				Content:       formatToolOutputContent(ev.ToolOutput),
			}
			s.emitSessionUpdate(acpSessionID, update)
		case protocol.EventUsage:
			s.emitSessionUpdate(acpSessionID, UsageUpdate{
				SessionUpdate: UpdateUsageUpdate,
				Used:          ev.InputTokens + ev.OutputTokens,
				Meta: map[string]any{
					"inputTokens":  ev.InputTokens,
					"outputTokens": ev.OutputTokens,
					"cachedTokens": ev.CachedTokens,
				},
			})
		case protocol.EventDone:
			sawDone = true
			stopReason, doneErr = ev.StopReason, ev.Error
			if stopReason == "error" && doneErr == "" {
				doneErr = "the agent reported an error"
			}
			return errTurnDone
		}
		return nil
	})
	if sawDone {
		runErr = nil
	}

	wasCancelled := turnState.isCancelled() || errors.Is(runErr, context.Canceled) || stopReason == protocol.StopCancelled
	truncated := runErr == nil && !sawDone && !wasCancelled

	// Terminal settlement: guarantee every still-open tool call transitions to a
	// terminal status before returning the session/prompt JSON-RPC response.
	settleStatus := protocol.ToolStatusCompleted
	if wasCancelled || runErr != nil || doneErr != "" || truncated {
		settleStatus = protocol.ToolStatusFailed
	}
	for _, tool := range tools.open {
		s.emitSessionUpdate(acpSessionID, ToolCallStatusUpdate{
			SessionUpdate: UpdateToolCallUpdate,
			ToolCallID:    tool.id,
			Status:        settleStatus,
		})
	}

	if wasCancelled {
		respondResult(SessionPromptResult{StopReason: protocol.StopCancelled})
		return
	}
	if runErr != nil {
		if isWatch {
			var bErr *BridgeError
			if errors.As(runErr, &bErr) {
				switch bErr.StatusCode {
				case http.StatusConflict:
					s.emitSessionUpdate(acpSessionID, MessageChunkUpdate{
						SessionUpdate: UpdateAgentMessageChunk,
						Content: TextContent{
							Type: "text",
							Text: fmt.Sprintf("No active task is currently running on session `%s`. Use `/ate-history` to review past messages or send a message to continue.", kagentSessionID),
						},
					})
					respondResult(SessionPromptResult{StopReason: protocol.StopEndTurn})
					return
				case http.StatusNotFound:
					s.emitSessionUpdate(acpSessionID, MessageChunkUpdate{
						SessionUpdate: UpdateAgentMessageChunk,
						Content: TextContent{
							Type: "text",
							Text: fmt.Sprintf("Live watch is unavailable for session `%s` (%s).", kagentSessionID, bErr.Message),
						},
					})
					respondResult(SessionPromptResult{StopReason: protocol.StopEndTurn})
					return
				}
			}
		}
		respondError(ErrCodeServerError, fmt.Sprintf("turn failed: %v", s.explainLostThread(ctx, acpSessionID, runErr)))
		return
	}
	if doneErr != "" {
		respondError(ErrCodeServerError, doneErr)
		return
	}
	if truncated {
		respondError(ErrCodeServerError, "turn stream ended unexpectedly before completion")
		return
	}
	respondResult(SessionPromptResult{StopReason: acpStopReason(stopReason)})
}

func (s *Server) handleSessionCancel(ctx context.Context, req *Request) {
	var params SessionCancelParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		if !req.IsNotification() {
			s.writeError(req.ID, ErrCodeInvalidParams, "invalid session/cancel params: "+err.Error())
		}
		return
	}

	var activeTurn *activeTurnState
	s.mu.Lock()
	if sess, ok := s.sessions[params.SessionID]; ok {
		activeTurn = sess.activeTurn
	}
	s.mu.Unlock()

	if activeTurn != nil {
		s.cancelTurn(ctx, activeTurn)
	}

	if !req.IsNotification() {
		s.writeResult(req.ID, EmptyObject{})
	}
}

func (s *Server) resolveSession(ctx context.Context, requestedID, cwd string) (kagentID, agentID string, err error) {
	s.mu.Lock()
	if existing, ok := s.sessions[requestedID]; ok {
		if cwd != "" {
			existing.cwd = cwd
		}
		kID := existing.kagentSessionID
		aID := existing.agentID
		s.mu.Unlock()
		return kID, aID, nil
	}
	for _, existing := range s.sessions {
		if existing.kagentSessionID != "" && existing.kagentSessionID == requestedID {
			if cwd != "" {
				existing.cwd = cwd
			}
			s.sessions[requestedID] = existing
			kID := existing.kagentSessionID
			aID := existing.agentID
			s.mu.Unlock()
			return kID, aID, nil
		}
	}
	s.mu.Unlock()

	if atespace, actorName, ok := ParseActorSessionID(requestedID); ok {
		detail, getErr := s.bridge.GetActor(ctx, atespace, actorName)
		if getErr != nil {
			return "", "", fmt.Errorf("actor session %q not found (%v)", requestedID, getErr)
		}
		resolvedKagentID := ""
		if detail != nil && detail.Interactive && detail.SessionID != "" {
			resolvedKagentID = detail.SessionID
		}
		s.mu.Lock()
		s.sessions[requestedID] = &sessionState{
			acpSessionID:    requestedID,
			kagentSessionID: resolvedKagentID,
			agentID:         detail.AgentID,
			actorAtespace:   atespace,
			actorName:       actorName,
			cwd:             cwd,
			gitContextSent:  true,
		}
		s.mu.Unlock()
		return resolvedKagentID, detail.AgentID, nil
	}

	threadsResp, err := s.bridge.ListThreads(ctx, "")
	if err != nil {
		return "", "", fmt.Errorf("list threads while resolving %q: %w", requestedID, err)
	}

	// Pass 1: exact kagent SessionID match.
	for _, t := range threadsResp.Threads {
		if t.SessionID == requestedID {
			kagentID = t.SessionID
			agentID = t.AgentID
			break
		}
	}
	// Pass 2: strict [t3:<acpSessionID>] title prefix match.
	if kagentID == "" {
		aliasTag := "[t3:" + requestedID + "]"
		for _, t := range threadsResp.Threads {
			if t.Name == aliasTag || strings.HasPrefix(t.Name, aliasTag+" ") {
				kagentID = t.SessionID
				agentID = t.AgentID
				break
			}
		}
	}

	if kagentID == "" && protocol.ValidateSessionID(requestedID) == nil {
		detail, getErr := s.bridge.GetThread(ctx, requestedID)
		if getErr == nil {
			kagentID = detail.SessionID
			agentID = detail.AgentID
		} else {
			var bErr *BridgeError
			if !errors.As(getErr, &bErr) || bErr.StatusCode != http.StatusNotFound {
				return "", "", fmt.Errorf("session %q not found (%v)", requestedID, getErr)
			}
		}
	}

	if kagentID == "" {
		return "", "", fmt.Errorf("session %q not found", requestedID)
	}

	var detectedGit *GitContext
	if !s.disableGitContext && cwd != "" {
		detectedGit = s.gitDetector(ctx, cwd)
	}

	s.mu.Lock()
	var shared *sessionState
	for _, existing := range s.sessions {
		if existing.kagentSessionID == kagentID {
			shared = existing
			break
		}
	}
	if shared != nil {
		if cwd != "" {
			shared.cwd = cwd
		}
		if detectedGit != nil {
			shared.gitCtx = detectedGit
		}
		s.sessions[requestedID] = shared
	} else {
		s.sessions[requestedID] = &sessionState{
			acpSessionID:    requestedID,
			kagentSessionID: kagentID,
			createRequestID: uuid.NewString(),
			agentID:         agentID,
			cwd:             cwd,
			gitCtx:          detectedGit,
			gitContextSent:  true,
		}
	}
	s.mu.Unlock()

	return kagentID, agentID, nil
}

func (s *Server) sessionActorRef(acpSessionID string) (atespace, actorName string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess, exists := s.sessions[acpSessionID]; exists && sess.isActorSession() {
		return sess.actorAtespace, sess.actorName, true
	}
	return "", "", false
}

func (s *Server) sessionSnapshot(acpSessionID string) (kagentSessionID, agentID string) {
	kagentSessionID, agentID, _ = s.sessionCreateSnapshot(acpSessionID)
	return kagentSessionID, agentID
}

func (s *Server) sessionCreateSnapshot(acpSessionID string) (kagentSessionID, agentID, createRequestID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess, ok := s.sessions[acpSessionID]; ok {
		if sess.createRequestID == "" {
			sess.createRequestID = uuid.NewString()
		}
		return sess.kagentSessionID, sess.agentID, sess.createRequestID
	}
	return "", "", uuid.NewString()
}

func (s *Server) unbindSession(acpSessionID string) {
	s.mu.Lock()
	if sess, ok := s.sessions[acpSessionID]; ok {
		sess.kagentSessionID = ""
		sess.createRequestID = uuid.NewString()
		sess.gitContextSent = false
	}
	s.mu.Unlock()
}

// runtimeStateDeleted is the state of a deleted thread that the bridge can still describe.
const runtimeStateDeleted = "DELETED"

// explainLostThread checks a failed bridge call. The bridge keeps threads in memory, so a restart
// loses them. The session then unbinds, because no later call on that thread can succeed.
func (s *Server) explainLostThread(ctx context.Context, acpSessionID string, err error) error {
	threadID, _ := s.sessionSnapshot(acpSessionID)
	status := bridgeStatus(err)
	if threadID == "" || (status != http.StatusNotFound && status != http.StatusConflict) {
		return err
	}
	detail, getErr := s.bridge.GetThread(ctx, threadID)
	unknown := bridgeStatus(getErr) == http.StatusNotFound
	if deleted := getErr == nil && detail.RuntimeState == runtimeStateDeleted; !unknown && !deleted {
		return err
	}
	s.unbindSession(acpSessionID)
	next := "The next message starts a new one"
	if _, _, isActor := s.sessionActorRef(acpSessionID); isActor {
		next = "The actor can still be viewed, suspended and reverted here"
	}
	return fmt.Errorf("%w. The bridge no longer has thread %s, so its history is gone. %s", err, threadID, next)
}

func (s *Server) consumeFirstTurnGitPreamble(ctx context.Context, acpSessionID string) string {
	if s.disableGitContext {
		return ""
	}
	s.mu.Lock()
	sess, ok := s.sessions[acpSessionID]
	if !ok || sess.gitContextSent {
		s.mu.Unlock()
		return ""
	}
	cwd := sess.cwd
	cached := sess.gitCtx
	s.mu.Unlock()

	gc := cached
	if cwd != "" {
		if fresh := s.gitDetector(ctx, cwd); fresh != nil {
			gc = fresh
		}
	}

	s.mu.Lock()
	if sess, ok := s.sessions[acpSessionID]; ok {
		if gc != nil {
			sess.gitCtx = gc
		}
		sess.gitContextSent = true
	}
	s.mu.Unlock()

	return FormatGitContextPreamble(gc)
}

func (s *Server) sessionGitContext(acpSessionID string) *GitContext {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess, ok := s.sessions[acpSessionID]; ok && sess.gitCtx != nil {
		cp := *sess.gitCtx
		return &cp
	}
	return nil
}

func (s *Server) knownCwd(sessionID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess, ok := s.sessions[sessionID]; ok {
		return sess.cwd
	}
	for _, sess := range s.sessions {
		if sess.kagentSessionID == sessionID {
			return sess.cwd
		}
	}
	return ""
}

func (s *Server) emitAvailableCommands(sessionID string) {
	s.emitSessionUpdate(sessionID, AvailableCommandsUpdate{
		SessionUpdate:     UpdateAvailableCommandsUpdate,
		AvailableCommands: availableCommands(),
	})
}

func (s *Server) emitSessionUpdate(sessionID string, update any) {
	s.writeJSON(Notification{
		JSONRPC: JSONRPCVersion,
		Method:  MethodSessionUpdate,
		Params: SessionUpdateNotification{
			SessionID: sessionID,
			Update:    update,
		},
	})
}

func (s *Server) writeResult(id json.RawMessage, result any) {
	if result == nil {
		result = EmptyObject{}
	}
	s.writeJSON(Response{
		JSONRPC: JSONRPCVersion,
		ID:      id,
		Result:  result,
	})
}

func (s *Server) writeError(id json.RawMessage, code int, message string) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	s.writeJSON(Response{
		JSONRPC: JSONRPCVersion,
		ID:      id,
		Error: &RPCError{
			Code:    code,
			Message: message,
		},
	})
}

func (s *Server) writeJSON(msg any) {
	raw, err := json.Marshal(msg)
	if err != nil {
		fmt.Fprintf(s.errOut, "t3-ate-acp: marshal message: %v\n", err)
		return
	}
	raw = append(raw, '\n')

	s.writeMu.Lock()
	_, werr := s.out.Write(raw)
	s.writeMu.Unlock()
	if werr != nil {
		fmt.Fprintf(s.errOut, "t3-ate-acp: write stdout: %v\n", werr)
	}
}

func selectDefaultAgent(resp *protocol.AgentsResponse, override, repoSlug string) string {
	if override != "" && hasAgent(resp.Agents, override) {
		return override
	}
	if repoSlug != "" {
		if matched := MatchAgentByRepo(resp.Agents, repoSlug); matched != "" {
			return matched
		}
	}
	if resp.DefaultAgentID != "" && hasAgent(resp.Agents, resp.DefaultAgentID) {
		return resp.DefaultAgentID
	}
	if len(resp.Agents) > 0 {
		return resp.Agents[0].ID
	}
	if override != "" {
		return override
	}
	return resp.DefaultAgentID
}

func hasAgent(agents []protocol.AgentDescriptor, id string) bool {
	for _, a := range agents {
		if a.ID == id {
			return true
		}
	}
	return false
}

func buildSessionMetadata(agents []protocol.AgentDescriptor, currentAgentID string) (*SessionModelState, *SessionModeState, []ConfigOption) {
	availableModels := make([]ModelInfo, 0, len(agents))
	selectOptions := make([]ConfigSelectOption, 0, len(agents))

	for _, a := range agents {
		name := fallback(a.DisplayName, a.ID)
		desc := formatAgentDescription(a)
		availableModels = append(availableModels, ModelInfo{
			ModelID:     a.ID,
			Name:        name,
			Description: desc,
		})
		selectOptions = append(selectOptions, ConfigSelectOption{
			Value:       a.ID,
			Name:        name,
			Description: desc,
		})
	}

	models := &SessionModelState{
		CurrentModelID:  currentAgentID,
		AvailableModels: availableModels,
	}

	// Expose a single honest mode: Substrate EgressPolicy enforces permissions
	// and credentials inside gVisor; never fake host-side approval modes.
	modes := &SessionModeState{
		CurrentModeID: ModeAteSandbox,
		AvailableModes: []ModeInfo{
			{
				ID:          ModeAteSandbox,
				Name:        ModeAteSandboxName,
				Description: ModeAteSandboxDescription,
			},
		},
	}

	configOptions := []ConfigOption{
		{
			ID:           ConfigIDModel,
			Name:         "kagent Agent",
			Category:     "model",
			Type:         "select",
			CurrentValue: currentAgentID,
			Options:      selectOptions,
		},
	}

	return models, modes, configOptions
}

func formatAgentDescription(a protocol.AgentDescriptor) string {
	atespace := fallback(a.Atespace, a.Namespace)
	if a.Description != "" && atespace != "" {
		return a.Description + " [atespace: " + atespace + "]"
	}
	if atespace != "" {
		return "[atespace: " + atespace + "]"
	}
	return a.Description
}

func buildTurnRequest(blocks []ContentBlock) (protocol.TurnRequest, error) {
	var (
		textParts []string
		images    []protocol.ImageInput
	)

	for _, b := range blocks {
		switch b.Type {
		case "text":
			if b.Text != "" {
				textParts = append(textParts, b.Text)
			}
		case "image":
			data, mediaType, err := decodeBase64Data(b.Data, b.MimeType)
			if err != nil {
				return protocol.TurnRequest{}, fmt.Errorf("invalid image block: %w", err)
			}
			if mediaType == "" {
				mediaType = "image/png"
			}
			images = append(images, protocol.ImageInput{
				Data:      data,
				MediaType: mediaType,
				Filename:  b.Name,
			})
		case "resource_link":
			label := fallback(b.Title, fallback(b.Name, b.URI))
			var entry strings.Builder
			if b.URI != "" {
				entry.WriteString(fmt.Sprintf("[Resource: %s](%s)", label, b.URI))
			} else if label != "" {
				entry.WriteString(fmt.Sprintf("[Resource: %s]", label))
			}
			if b.Description != "" {
				entry.WriteString(" — " + b.Description)
			}
			if entry.Len() > 0 {
				textParts = append(textParts, entry.String())
			}
		case "resource":
			if b.Resource == nil {
				continue
			}
			if b.Resource.Text != "" {
				header := b.Resource.URI
				if header == "" {
					header = "embedded-resource"
				}
				textParts = append(textParts, fmt.Sprintf("--- %s ---\n%s", header, b.Resource.Text))
			} else if b.Resource.Blob != "" && strings.HasPrefix(strings.ToLower(b.Resource.MimeType), "image/") {
				data, mediaType, err := decodeBase64Data(b.Resource.Blob, b.Resource.MimeType)
				if err != nil {
					return protocol.TurnRequest{}, fmt.Errorf("invalid embedded image resource: %w", err)
				}
				images = append(images, protocol.ImageInput{
					Data:      data,
					MediaType: mediaType,
					Filename:  b.Resource.URI,
				})
			}
		}
	}

	return protocol.TurnRequest{
		MessageID: uuid.NewString(),
		Text:      strings.Join(textParts, "\n\n"),
		Images:    images,
	}, nil
}

func decodeBase64Data(raw, mimeType string) ([]byte, string, error) {
	cleaned := strings.TrimSpace(raw)
	if strings.HasPrefix(cleaned, "data:") {
		if comma := strings.IndexByte(cleaned, ','); comma != -1 {
			meta := cleaned[len("data:"):comma]
			if semi := strings.IndexByte(meta, ';'); semi != -1 && mimeType == "" {
				mimeType = meta[:semi]
			}
			cleaned = cleaned[comma+1:]
		}
	}
	cleaned = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, cleaned)

	data, err := base64.StdEncoding.DecodeString(cleaned)
	if err != nil {
		data, err = base64.RawStdEncoding.DecodeString(cleaned)
		if err != nil {
			return nil, "", err
		}
	}
	return data, mimeType, nil
}

func buildThreadTitle(acpSessionID, promptText string) string {
	prefix := "[t3:" + acpSessionID + "]"
	cleaned := stripPromptWrappers(promptText)
	firstLine := ""
	for _, line := range strings.Split(cleaned, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			firstLine = trimmed
			break
		}
	}
	if firstLine == "" {
		return prefix
	}
	return prefix + " " + truncateRunes(firstLine, 80)
}

var promptWrapperTags = []string{
	"t3_code_instructions",
	"runtime_info",
	"t3_workspace_git_context",
	"pull_request_linking",
	"ADDITIONAL_METADATA",
}

var promptUnwrapTags = []string{
	"user_request",
	"USER_REQUEST",
}

func stripPromptWrappers(text string) string {
	out := text
	for _, tag := range promptWrapperTags {
		openTag := "<" + tag + ">"
		closeTag := "</" + tag + ">"
		for {
			start := strings.Index(out, openTag)
			if start < 0 {
				break
			}
			end := strings.Index(out[start+len(openTag):], closeTag)
			if end < 0 {
				out = out[:start]
				break
			}
			after := start + len(openTag) + end + len(closeTag)
			out = out[:start] + out[after:]
		}
	}
	for _, tag := range promptUnwrapTags {
		out = strings.ReplaceAll(out, "<"+tag+">", "")
		out = strings.ReplaceAll(out, "</"+tag+">", "")
	}
	return out
}

func truncateRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes])
}

func formatPhaseMessage(phase, detail string) string {
	phase = strings.TrimSpace(phase)
	detail = strings.TrimSpace(detail)
	switch {
	case phase != "" && detail != "":
		return fmt.Sprintf("[%s] %s\n", phase, detail)
	case detail != "":
		return detail + "\n"
	case phase != "":
		return fmt.Sprintf("[%s]\n", phase)
	default:
		return ""
	}
}

func isTerminalToolStatus(status string) bool {
	return status == protocol.ToolStatusCompleted || status == protocol.ToolStatusFailed
}

func inferToolKind(toolName string) string {
	lower := strings.ToLower(toolName)
	switch {
	case strings.Contains(lower, "bash"), strings.Contains(lower, "exec"), strings.Contains(lower, "shell"), strings.Contains(lower, "run"), strings.Contains(lower, "command"):
		return "execute"
	case strings.Contains(lower, "read"), strings.Contains(lower, "view"), strings.Contains(lower, "cat"), strings.Contains(lower, "get"):
		return "read"
	case strings.Contains(lower, "edit"), strings.Contains(lower, "write"), strings.Contains(lower, "patch"), strings.Contains(lower, "replace"):
		return "edit"
	case strings.Contains(lower, "delete"), strings.Contains(lower, "remove"), strings.Contains(lower, "rm"):
		return "delete"
	case strings.Contains(lower, "search"), strings.Contains(lower, "grep"), strings.Contains(lower, "find"), strings.Contains(lower, "glob"):
		return "search"
	case strings.Contains(lower, "fetch"), strings.Contains(lower, "http"), strings.Contains(lower, "curl"), strings.Contains(lower, "web"):
		return "fetch"
	default:
		return "other"
	}
}

func formatToolOutputContent(out any) []ToolCallContent {
	if out == nil {
		return nil
	}
	var text string
	switch v := out.(type) {
	case string:
		text = v
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			text = fmt.Sprintf("%v", v)
		} else {
			text = string(raw)
		}
	}
	if text == "" {
		return nil
	}
	return []ToolCallContent{
		{
			Type: "content",
			Content: TextContent{
				Type: "text",
				Text: text,
			},
		},
	}
}
