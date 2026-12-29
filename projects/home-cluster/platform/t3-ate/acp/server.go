package acp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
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
	// T3MCPAllowedTools adds T3 Code tools to those that a sandboxed agent can use by default.
	T3MCPAllowedTools []string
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
	notes           string // of T3 Code, not in a turn yet
	activeTurn      *activeTurnState
	t3MCPServerID   string // empty if T3 Code offers no tools
	mcp             *mcpRelay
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
	t3MCPTools        toolPolicy

	outbox      *outbox
	clientCalls clientCalls
	end         context.CancelCauseFunc // ends Serve

	mu       sync.Mutex
	sessions map[string]*sessionState
	calls    map[string]*callQueue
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
	tools, err := newToolPolicy(cfg.T3MCPAllowedTools)
	if err != nil {
		return nil, err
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
		t3MCPTools:        tools,
		outbox:            newOutbox(),
		sessions:          make(map[string]*sessionState),
		calls:             make(map[string]*callQueue),
		toolIDs:           make(map[string]map[string]bool),
	}, nil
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
			MCPCapabilities: &MCPCapabilities{ACP: true},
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

	agentsResp, err := s.bridge.Agents(ctx)
	if err != nil {
		s.writeFailure(req.ID, fmt.Errorf("list kagent agents: %w", err))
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
		t3MCPServerID:   t3MCPServer(params.MCPServers),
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
		s.writeFailure(req.ID, fmt.Errorf("list threads: %w", err))
		return
	}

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
			if a.Atespace == "" || a.Name == "" || a.OwnedByBridge || protocol.IsSeedActor(a.Name) {
				continue // the session of an actor that the bridge owns is its thread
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

	kagentID, agentID, err := s.resolveSession(ctx, params.SessionID, params.Cwd)
	if err != nil {
		s.writeFailure(req.ID, err)
		return
	}
	s.setT3MCPServer(params.SessionID, params.MCPServers)

	agentsResp, err := s.bridge.Agents(ctx)
	if err != nil {
		s.writeFailure(req.ID, fmt.Errorf("list kagent agents: %w", err))
		return
	}

	if atespace, actorName, isActor := s.sessionActorRef(params.SessionID); isActor {
		detail, detailErr := s.bridge.GetActor(ctx, atespace, actorName)
		if detailErr != nil {
			s.writeFailure(req.ID, fmt.Errorf("load actor %s/%s: %w", atespace, actorName, detailErr))
			return
		}
		overview := formatActorSessionOverview(detail)
		history, histErr := s.actorHistory(ctx, detail.ActorSummary)
		if histErr != nil {
			overview += fmt.Sprintf("\n\n**History unavailable** (%v). Use `/ate-history` to try again.", histErr)
		}
		s.emitSessionUpdate(params.SessionID, MessageChunkUpdate{
			SessionUpdate: UpdateAgentMessageChunk,
			Content:       TextContent{Type: "text", Text: overview},
			Meta:          map[string]any{"isReplay": true},
		})
		if err := s.replayHistory(ctx, params.SessionID, history); err != nil {
			s.writeFailure(req.ID, err)
			return
		}
	} else if kagentID != "" {
		history, err := s.bridge.GetHistory(ctx, kagentID)
		if err != nil {
			s.writeFailure(req.ID, fmt.Errorf("load thread history: %w", err))
			return
		}
		if err := s.replayHistory(ctx, params.SessionID, history); err != nil {
			s.writeFailure(req.ID, err)
			return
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

// replayHistory shows the messages of a loaded thread. T3 Code joins chunks of one role that have no
// message ID, and it appends only whole messages to a thread that it has.
func (s *Server) replayHistory(ctx context.Context, sessionID string, history *protocol.HistoryResponse) error {
	if history == nil {
		return nil
	}
	for i, msg := range history.Messages {
		if err := s.outbox.waitRoom(ctx); err != nil {
			return err
		}
		chunkType := UpdateAgentMessageChunk
		if strings.EqualFold(msg.Role, "user") {
			chunkType = UpdateUserMessageChunk
		}
		s.emitSessionUpdate(sessionID, MessageChunkUpdate{
			SessionUpdate: chunkType,
			MessageID:     fmt.Sprintf("history-%d", i),
			Content:       TextContent{Type: "text", Text: msg.Text},
			Meta:          map[string]any{"isReplay": true},
		})
	}
	return nil
}

func (s *Server) handleSessionResume(ctx context.Context, req *Request) {
	var params SessionResumeParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		s.writeError(req.ID, ErrCodeInvalidParams, "invalid session/resume params: "+err.Error())
		return
	}

	_, agentID, err := s.resolveSession(ctx, params.SessionID, params.Cwd)
	if err != nil {
		s.writeFailure(req.ID, err)
		return
	}
	s.setT3MCPServer(params.SessionID, params.MCPServers)

	agentsResp, err := s.bridge.Agents(ctx)
	if err != nil {
		s.writeFailure(req.ID, fmt.Errorf("list kagent agents: %w", err))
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
	if strings.TrimSpace(params.ModelID) == "" {
		s.writeError(req.ID, ErrCodeInvalidParams, "modelId is required")
		return
	}

	configOptions, err := s.setSessionAgent(ctx, params.SessionID, params.ModelID)
	if err != nil {
		s.writeFailure(req.ID, err)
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
	if params.ConfigID != ConfigIDModel {
		s.writeError(req.ID, ErrCodeInvalidParams, fmt.Sprintf("unsupported config option %q", params.ConfigID))
		return
	}
	if strings.TrimSpace(params.Value) == "" {
		s.writeError(req.ID, ErrCodeInvalidParams, "value is required")
		return
	}

	configOptions, err := s.setSessionAgent(ctx, params.SessionID, params.Value)
	if err != nil {
		s.writeFailure(req.ID, err)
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
		s.writeFailure(req.ID, sessionNotFound(params.SessionID))
		return
	}
	if params.ModeID != ModeAteSandbox {
		s.writeError(req.ID, ErrCodeInvalidParams, fmt.Sprintf("unsupported mode %q: only %q is supported (%s)", params.ModeID, ModeAteSandbox, ModeAteSandboxDescription))
		return
	}
	s.writeResult(req.ID, EmptyObject{})
}

func (s *Server) setSessionAgent(ctx context.Context, sessionID, newAgentID string) ([]ConfigOption, error) {
	agentsResp, err := s.bridge.Agents(ctx)
	if err != nil {
		return nil, fmt.Errorf("list kagent agents: %w", err)
	}
	if !hasAgent(agentsResp.Agents, newAgentID) {
		return nil, &RPCError{Code: ErrCodeInvalidParams, Message: fmt.Sprintf("unknown kagent agent %q", newAgentID)}
	}

	s.mu.Lock()
	sess, ok := s.sessions[sessionID]
	if !ok {
		s.mu.Unlock()
		return nil, sessionNotFound(sessionID)
	}
	if sess.activeTurn != nil {
		s.mu.Unlock()
		return nil, &RPCError{
			Code:    ErrCodeInvalidRequest,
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
			Code:    ErrCodeInvalidParams, // T3 Code then says that the session refused the model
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

// handleSessionPrompt makes a prompt the active turn of its session. The caller holds s.mu.
func (s *Server) handleSessionPrompt(ctx context.Context, sessionID string, req *Request) {
	sess, ok := s.sessions[sessionID]
	if !ok {
		s.writeFailure(req.ID, sessionNotFound(sessionID))
		return
	}
	if sess.activeTurn != nil {
		s.writeError(req.ID, ErrCodeInvalidRequest, fmt.Sprintf("session %q already has an active turn in progress", sessionID))
		return
	}
	turnCtx, cancel := context.WithCancel(ctx)
	turn := &activeTurnState{cancel: cancel}
	sess.activeTurn = turn
	s.wg.Go(func() { s.runPrompt(turnCtx, sessionID, req, turn) })
}

func (s *Server) runPrompt(turnCtx context.Context, sessionID string, req *Request, turnState *activeTurnState) {
	var clearOnce sync.Once
	clearActiveTurn := func() {
		clearOnce.Do(func() {
			turnState.cancel()
			turnState.end()
			s.mu.Lock()
			if sess, ok := s.sessions[sessionID]; ok && sess.activeTurn == turnState {
				sess.activeTurn = nil
			}
			s.mu.Unlock()
		})
	}
	defer clearActiveTurn()

	respondResult := func(res SessionPromptResult) {
		clearActiveTurn()
		s.writeResult(req.ID, res)
	}
	respondFailure := func(err error) {
		clearActiveTurn()
		s.writeFailure(req.ID, err)
	}

	var params SessionPromptParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		respondFailure(&RPCError{Code: ErrCodeInvalidParams, Message: "invalid session/prompt params: " + err.Error()})
		return
	}
	prompt, err := readPrompt(params.Prompt)
	if err != nil {
		respondFailure(&RPCError{Code: ErrCodeInvalidParams, Message: err.Error()})
		return
	}

	sendTurn := func(kagentSessionID string, turnReq protocol.TurnRequest) {
		notes := s.keptNotes(sessionID)
		turnReq.Text = strings.Join(nonEmpty(notes, turnReq.Text), "\n\n")
		turnReq.T3MCP = s.offersT3MCP(turnCtx, sessionID)
		turnState.begin(kagentSessionID, turnReq.MessageID)
		s.streamTurnEvents(turnCtx, sessionID, kagentSessionID, turnState, false, func(res SessionPromptResult) {
			if notes != "" && res.StopReason == protocol.StopEndTurn {
				s.keepNotes(sessionID, "")
			}
			respondResult(res)
		}, respondFailure, func(onEvent func(protocol.TurnEvent) error) error {
			return s.bridge.RunTurn(turnCtx, kagentSessionID, turnReq, onEvent)
		})
	}

	executeAction := func(action actorPromptAction) {
		switch action.kind {
		case actorActionReply:
			s.emitSessionUpdate(sessionID, MessageChunkUpdate{
				SessionUpdate: UpdateAgentMessageChunk,
				Content:       TextContent{Type: "text", Text: action.reply},
			})
			respondResult(SessionPromptResult{StopReason: protocol.StopEndTurn})
		case actorActionMessage, actorActionWatch:
			watched := fallback(action.kagentSessionID, action.actorAtespace+"/"+action.actorName)
			s.streamTurnEvents(turnCtx, sessionID, watched, turnState, true, respondResult, respondFailure, func(onEvent func(protocol.TurnEvent) error) error {
				if action.kind == actorActionMessage {
					return s.bridge.MessageActor(turnCtx, action.actorAtespace, action.actorName, protocol.ActorMessage{Mode: "ask", Message: action.turnReq.Text}, onEvent)
				}
				if action.kagentSessionID == "" {
					return s.bridge.WatchActor(turnCtx, action.actorAtespace, action.actorName, onEvent)
				}
				return s.bridge.WatchThread(turnCtx, action.kagentSessionID, onEvent)
			})
		case actorActionSendTurn:
			sendTurn(action.kagentSessionID, action.turnReq)
		}
	}

	// Built-in /ate-* slash commands run directly without materializing a session.
	if cmd, args, ok := prompt.command(); ok {
		action, cmdErr := s.planSlashCommand(turnCtx, sessionID, prompt.turn.MessageID, cmd, args)
		if cmdErr != nil {
			if turnState.isCancelled() || errors.Is(cmdErr, context.Canceled) {
				respondResult(SessionPromptResult{StopReason: protocol.StopCancelled})
				return
			}
			respondFailure(s.explainLostThread(turnCtx, sessionID, cmdErr))
			return
		}
		executeAction(action)
		return
	}

	// Imported factory Substrate actor sessions support interactive kagent
	// steering, live watch, history, and restart when backed by a delegated
	// identity, with automatic monitor/control fallback otherwise.
	if atespace, actorName, isActor := s.sessionActorRef(sessionID); isActor {
		action, actorErr := s.planActorPrompt(turnCtx, sessionID, atespace, actorName, prompt)
		if actorErr != nil {
			if turnState.isCancelled() || errors.Is(actorErr, context.Canceled) {
				respondResult(SessionPromptResult{StopReason: protocol.StopCancelled})
				return
			}
			respondFailure(s.explainLostThread(turnCtx, sessionID, actorErr))
			return
		}
		if action.kind != actorActionSendTurn {
			// T3 Code counts the notes of an answered prompt as read, but the agent did not get these.
			s.keepNotes(sessionID, strings.Join(nonEmpty(s.keptNotes(sessionID), prompt.appContext), "\n\n"))
		}
		executeAction(action)
		return
	}

	kagentID, agentID, createReqID := s.sessionCreateSnapshot(sessionID)
	if kagentID == "" {
		title := buildThreadTitle(sessionID, prompt.message)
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
			respondFailure(fmt.Errorf("create thread: %w", err))
			return
		}
		kagentID = detail.SessionID
		s.mu.Lock()
		if sess, ok := s.sessions[sessionID]; ok {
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

	turnReq := prompt.turn
	if preamble := s.consumeFirstTurnGitPreamble(turnCtx, sessionID); preamble != "" {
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
	respondFailure func(error),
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
		calls      *mcpTurn
	)
	if !isWatch { // the client that started the turn answers its MCP calls
		calls = s.newMCPTurn(ctx, acpSessionID, kagentSessionID)
	}

	runErr := streamFn(func(ev protocol.TurnEvent) error {
		if err := s.outbox.waitRoom(ctx); err != nil {
			return err
		}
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
		case protocol.EventMCPRequest:
			calls.start(ev)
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
	calls.stop()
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
		if errors.Is(runErr, errStreamSilent) {
			// The bridge may not see that the connection is gone, and then the agent works on unseen.
			s.cancelTurn(context.WithoutCancel(ctx), turnState)
		}
		respondFailure(fmt.Errorf("turn failed: %w", s.explainLostThread(ctx, acpSessionID, runErr)))
		return
	}
	if doneErr != "" {
		respondFailure(errors.New(doneErr))
		return
	}
	if truncated {
		respondFailure(errors.New("turn stream ended unexpectedly before completion"))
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

	s.stopPrompts(ctx, func(sessionID string) bool { return sessionID == params.SessionID })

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
			return "", "", fmt.Errorf("look up actor session %q: %w", requestedID, getErr)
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
			return "", "", fmt.Errorf("look up session %q: %w", requestedID, getErr)
		}
	}

	if kagentID == "" {
		return "", "", sessionNotFound(requestedID)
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

// keptNotes returns the notes of T3 Code that no turn has had yet.
func (s *Server) keptNotes(acpSessionID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess, ok := s.sessions[acpSessionID]; ok {
		return sess.notes
	}
	return ""
}

func (s *Server) keepNotes(acpSessionID, notes string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess, ok := s.sessions[acpSessionID]; ok {
		sess.notes = notes
	}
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

// writeFailure answers with the code of an RPCError. Any other error comes from the bridge.
func (s *Server) writeFailure(id json.RawMessage, err error) {
	code := ErrCodeInternalError
	var rpcErr *RPCError
	switch {
	case errors.As(err, &rpcErr):
		code = rpcErr.Code
	case bridgeStatus(err) == http.StatusNotFound:
		code = ErrCodeResourceNotFound
	}
	s.writeError(id, code, err.Error())
}

func sessionNotFound(id string) error {
	return &RPCError{Code: ErrCodeResourceNotFound, Message: fmt.Sprintf("session %q not found", id)}
}

func (s *Server) writeJSON(msg any) {
	raw, err := json.Marshal(msg)
	if err != nil {
		fmt.Fprintf(s.errOut, "t3-ate-acp: marshal message: %v\n", err)
		return
	}
	if !s.outbox.put(append(raw, '\n')) {
		s.end(fmt.Errorf("the client did not read %d messages", maxOutbox))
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

// promptInput is a prompt from the client. T3 Code puts sections of its own around the message.
type promptInput struct {
	turn       protocol.TurnRequest // all blocks
	message    string               // the user's part, for commands, the title and factory actors
	appContext string               // notes that T3 Code sends once and then counts as read
}

// command returns the slash command of a prompt. A prompt with an image is always for the agent.
func (p promptInput) command() (name, args string, ok bool) {
	if len(p.turn.Images) > 0 {
		return "", "", false
	}
	return parseSlashCommand(p.message)
}

func readPrompt(blocks []ContentBlock) (promptInput, error) {
	var (
		texts, message, appContext []string
		images                     []protocol.ImageInput
	)
	addImage := func(raw, mimeType, name string) error {
		data, mediaType, err := decodeBase64Data(raw, mimeType)
		if err != nil {
			return fmt.Errorf("invalid image %q: %w", name, err)
		}
		images = append(images, protocol.ImageInput{Data: data, MediaType: fallback(mediaType, "image/png"), Filename: name})
		return nil
	}

	for i, b := range blocks {
		var text string
		switch b.Type {
		case "text":
			text = b.Text
		case "image":
			if err := addImage(b.Data, b.MimeType, b.Name); err != nil {
				return promptInput{}, err
			}
		case "resource_link":
			label := fallback(b.Title, fallback(b.Name, b.URI))
			if b.URI != "" {
				text = fmt.Sprintf("[Resource: %s](%s)", label, b.URI)
			} else if label != "" {
				text = fmt.Sprintf("[Resource: %s]", label)
			}
			if b.Description != "" {
				text += " — " + b.Description
			}
		case "resource":
			res := b.Resource
			switch {
			case res == nil:
				return promptInput{}, errors.New("a resource block has no resource")
			case res.Text != "" || res.Blob == "":
				text = fmt.Sprintf("--- %s ---\n%s", fallback(res.URI, "embedded-resource"), res.Text)
			case strings.HasPrefix(strings.ToLower(res.MimeType), "image/"):
				if err := addImage(res.Blob, res.MimeType, res.URI); err != nil {
					return promptInput{}, err
				}
			default:
				return promptInput{}, unsupportedContent(res.URI, res.MimeType)
			}
		default:
			return promptInput{}, unsupportedContent(b.Type, b.MimeType)
		}
		if text == "" {
			continue
		}
		texts = append(texts, text)
		switch {
		case b.Type != "text":
			message = append(message, text)
		case i == len(appContext) && i < len(blocks)-1 && isAppContext(text):
			appContext = append(appContext, text)
		case i == len(blocks)-1 && i > len(appContext) && strings.HasPrefix(text, "<runtime_info>"):
			// T3 Code ends a prompt with a block about itself.
		default:
			message = append(message, userText(text))
		}
	}

	return promptInput{
		turn: protocol.TurnRequest{
			MessageID: uuid.NewString(),
			Text:      strings.Join(texts, "\n\n"),
			Images:    images,
		},
		message:    strings.TrimSpace(strings.Join(message, "\n\n")),
		appContext: strings.Join(appContext, "\n\n"),
	}, nil
}

func unsupportedContent(name, mimeType string) error {
	return fmt.Errorf("a prompt can have only text and images, so the agent cannot get %s", strings.Join(nonEmpty(name, mimeType), " "))
}

// isAppContext reports whether a text block is one <external_KEY> section.
func isAppContext(text string) bool {
	rest, ok := strings.CutPrefix(text, "<external_")
	key := rest[:max(0, strings.IndexAny(rest, " >"))]
	return ok && key != "" && strings.HasSuffix(text, "</external_"+key+">")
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

func buildThreadTitle(acpSessionID, message string) string {
	prefix := "[t3:" + acpSessionID + "]"
	firstLine := ""
	for _, line := range strings.Split(message, "\n") {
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

// promptEnvelope is what T3 Code puts around a message when its own instructions change. The user can
// type each of these tags too, so nothing else is cut from a message.
var promptEnvelope = regexp.MustCompile(`(?s)^<t3_code_instructions>.*?</t3_code_instructions>\s*<user_request>(.*)</user_request>\s*(?:<runtime_info>.*)?$`)

// userText returns what the user typed in a text block.
func userText(block string) string {
	if m := promptEnvelope.FindStringSubmatch(block); m != nil {
		block = m[1]
	}
	return strings.TrimSpace(block)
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
	case strings.Contains(lower, "toolsearch"), strings.Contains(lower, "tool_search"):
		return "other" // it loads tool definitions, and T3 Code shows "search" as a search of files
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
