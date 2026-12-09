package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// Sentinel errors returned by Service methods and mapped to HTTP status codes.
var (
	ErrAgentNotAllowed = errors.New("bridge: agent not in allowlist")
	ErrInvalidInput    = errors.New("bridge: invalid input")
	ErrNotFound        = errors.New("bridge: not found")
	ErrConflict        = errors.New("bridge: conflict")
	ErrSessionGone     = errors.New("bridge: session is deleting or deleted")
	ErrAteUnavailable  = errors.New("bridge: ate control plane not configured")
	ErrNoActiveTurn    = errors.New("bridge: no active turn to cancel")
	ErrUnavailable     = errors.New("bridge: upstream unavailable")
)

// SessionStore abstracts kagent's gRPC SessionService for testability.
// It is satisfied directly by *kagent.Sessions.
type SessionStore interface {
	CreateSession(ctx context.Context, agent kagent.AgentRef, requestID string) (*kagent.Session, error)
	GetSession(ctx context.Context, id string) (*kagent.Session, error)
	RevertSession(ctx context.Context, id string) (*kagent.Session, error)
	ListSessions(ctx context.Context, agent kagent.AgentRef, pageToken string) ([]*kagent.Session, string, error)
	DeleteSession(ctx context.Context, id string) (*kagent.Session, error)
	ForceDeleteSession(ctx context.Context, id string) (*kagent.Session, error)
	NameSession(ctx context.Context, id, name string) (*kagent.Session, error)
}

// A2AClient abstracts kagent's A2A v1.0 JSON-RPC/SSE client for testability.
// It is satisfied directly by *kagent.A2A.
type A2AClient interface {
	Send(ctx context.Context, agent kagent.AgentRef, msg kagent.Message) (*kagent.Task, error)
	GetTask(ctx context.Context, agent kagent.AgentRef, taskID string) (*kagent.Task, error)
	ListTasks(ctx context.Context, agent kagent.AgentRef, contextID, state, pageToken string) (*kagent.TaskPage, error)
	CancelTask(ctx context.Context, agent kagent.AgentRef, taskID string) (*kagent.Task, error)
	Subscribe(ctx context.Context, agent kagent.AgentRef, taskID string, onEvent func(kagent.StreamEvent)) (*kagent.Task, error)
}

// AteController abstracts the Agent Substrate actor control plane.
// It is optional (nil allowed) and satisfied directly by *ate.Client.
type AteController interface {
	GetActor(ctx context.Context, atespace, name string) (*protocol.ActorInfo, error)
	ListActors(ctx context.Context, atespace string) ([]protocol.ActorInfo, error)
	SuspendActor(ctx context.Context, atespace, name, mode string) (*protocol.ActorInfo, error)
	RevertActor(ctx context.Context, atespace, name string) (*protocol.ActorInfo, error)
	GetActorEgressPolicy(ctx context.Context, atespace, name string) (*protocol.EgressPolicyInfo, error)
}

var (
	_ SessionStore = (*kagent.Sessions)(nil)
	_ A2AClient    = (*kagent.A2A)(nil)
)

const (
	defaultSendRetryInitial = 500 * time.Millisecond
	defaultSendRetryMax     = 5 * time.Second
	defaultSendRetryBudget  = 2 * time.Minute
	defaultPollInterval     = 1 * time.Second
	maxPaginationPages      = 100
)

// Service implements the core bridge domain operations over kagent and ate.
type Service struct {
	cfg      Config
	agents   map[string]protocol.AgentDescriptor
	sessions SessionStore
	a2a      A2AClient
	ate      AteController
	logger   *slog.Logger

	// Tunable retry/polling timings (populated with defaults by NewService).
	SendRetryInitial time.Duration
	SendRetryMax     time.Duration
	SendRetryBudget  time.Duration
	PollInterval     time.Duration

	mu          sync.Mutex
	activeTasks map[string]string // sessionID -> active taskID
}

// NewService constructs a validated Service. ateCtl may be nil when the bridge
// runs without direct Agent Substrate control-plane access.
func NewService(cfg Config, sessions SessionStore, a2a A2AClient, ateCtl AteController, logger *slog.Logger) (*Service, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	if sessions == nil {
		return nil, fmt.Errorf("bridge: sessions store is required")
	}
	if a2a == nil {
		return nil, fmt.Errorf("bridge: a2a client is required")
	}
	if logger == nil {
		logger = slog.Default()
	}

	agentMap := make(map[string]protocol.AgentDescriptor, len(cfg.Agents))
	agentsCopy := make([]protocol.AgentDescriptor, len(cfg.Agents))
	copy(agentsCopy, cfg.Agents)
	for _, a := range agentsCopy {
		agentMap[a.ID] = a
	}

	monCopy := make([]string, len(cfg.MonitorAtespaces))
	copy(monCopy, cfg.MonitorAtespaces)

	return &Service{
		cfg: Config{
			DefaultAgentID:   cfg.DefaultAgentID,
			Agents:           agentsCopy,
			MonitorAtespaces: monCopy,
		},
		agents:           agentMap,
		sessions:         sessions,
		a2a:              a2a,
		ate:              ateCtl,
		logger:           logger,
		SendRetryInitial: defaultSendRetryInitial,
		SendRetryMax:     defaultSendRetryMax,
		SendRetryBudget:  defaultSendRetryBudget,
		PollInterval:     defaultPollInterval,
		activeTasks:      make(map[string]string),
	}, nil
}

// Agents returns the allowlisted kagent Agents and default agent ID.
func (s *Service) Agents() protocol.AgentsResponse {
	out := make([]protocol.AgentDescriptor, len(s.cfg.Agents))
	copy(out, s.cfg.Agents)
	return protocol.AgentsResponse{
		DefaultAgentID: s.cfg.DefaultAgentID,
		Agents:         out,
	}
}

// ListThreads paginates sessions across allowlisted agents (or a single
// allowlisted agent when agentFilter is non-empty), omits Gone sessions, and
// sorts newest-first by CreatedAt.
func (s *Service) ListThreads(ctx context.Context, agentFilter string) (protocol.ThreadsResponse, error) {
	var targets []protocol.AgentDescriptor
	if filter := strings.TrimSpace(agentFilter); filter != "" {
		a, ok := s.agents[filter]
		if !ok {
			return protocol.ThreadsResponse{}, fmt.Errorf("%w: %s", ErrAgentNotAllowed, filter)
		}
		targets = []protocol.AgentDescriptor{a}
	} else {
		targets = s.cfg.Agents
	}

	threads := make([]protocol.ThreadSummary, 0)
	for _, agent := range targets {
		ref := kagent.AgentRef{Namespace: agent.Namespace, Name: agent.Name}
		var pageToken string
		for page := 0; page < maxPaginationPages; page++ {
			sessions, next, err := s.sessions.ListSessions(ctx, ref, pageToken)
			if err != nil {
				return protocol.ThreadsResponse{}, fmt.Errorf("bridge: list sessions for %s: %w", agent.ID, err)
			}
			for _, sess := range sessions {
				if sess == nil || sess.Gone() {
					continue
				}
				threads = append(threads, sessionSummary(sess, agent))
			}
			if next == "" || next == pageToken {
				break
			}
			pageToken = next
		}
	}

	sort.SliceStable(threads, func(i, j int) bool {
		if !threads[i].CreatedAt.Equal(threads[j].CreatedAt) {
			return threads[i].CreatedAt.After(threads[j].CreatedAt)
		}
		return threads[i].SessionID > threads[j].SessionID
	})

	return protocol.ThreadsResponse{Threads: threads}, nil
}

// CreateThread creates a new kagent session for an allowlisted agent, optionally
// names it, and enriches it with Agent Substrate actor and egress metadata.
func (s *Service) CreateThread(ctx context.Context, req protocol.CreateThreadRequest) (protocol.ThreadDetail, error) {
	agentID := strings.TrimSpace(req.AgentID)
	if agentID == "" {
		agentID = s.cfg.DefaultAgentID
	}
	agent, ok := s.agents[agentID]
	if !ok {
		return protocol.ThreadDetail{}, fmt.Errorf("%w: %s", ErrAgentNotAllowed, agentID)
	}

	reqID := strings.TrimSpace(req.RequestID)
	if reqID == "" {
		reqID = uuid.NewString()
	}

	sess, err := s.sessions.CreateSession(ctx, kagent.AgentRef{
		Namespace: agent.Namespace,
		Name:      agent.Name,
	}, reqID)
	if err != nil {
		return protocol.ThreadDetail{}, fmt.Errorf("bridge: create session: %w", err)
	}

	if title := strings.TrimSpace(req.Title); title != "" {
		named, err := s.sessions.NameSession(ctx, sess.ID, title)
		if err != nil {
			s.logger.Warn("failed to set initial session name", "sessionId", sess.ID, "error", err)
		} else if named != nil {
			sess = named
		}
	}

	return s.enrichSession(ctx, sess, agent), nil
}

// GetThread returns one session's detail enriched with Agent Substrate metadata
// after verifying its agent is in the allowlist.
func (s *Service) GetThread(ctx context.Context, sessionID string) (protocol.ThreadDetail, error) {
	sess, agent, err := s.getAllowedSession(ctx, sessionID)
	if err != nil {
		return protocol.ThreadDetail{}, err
	}
	return s.enrichSession(ctx, sess, agent), nil
}

// GetHistory returns the chronological user/assistant message history for a
// session by paginating its A2A tasks.
func (s *Service) GetHistory(ctx context.Context, sessionID string) (protocol.HistoryResponse, error) {
	sess, agent, err := s.getAllowedSession(ctx, sessionID)
	if err != nil {
		return protocol.HistoryResponse{}, err
	}

	ref := kagent.AgentRef{Namespace: agent.Namespace, Name: agent.Name}
	contextID := sessionContextID(sess)

	var tasks []*kagent.Task
	var pageToken string
	for page := 0; page < maxPaginationPages; page++ {
		tp, err := s.a2a.ListTasks(ctx, ref, contextID, "", pageToken)
		if err != nil {
			if errors.Is(err, kagent.ErrTaskNotFound) {
				break
			}
			return protocol.HistoryResponse{}, fmt.Errorf("bridge: list tasks: %w", err)
		}
		if tp == nil {
			break
		}
		tasks = append(tasks, tp.Tasks...)
		if tp.NextPageToken == "" || tp.NextPageToken == pageToken {
			break
		}
		pageToken = tp.NextPageToken
	}

	// kagent's ListTasks projects away history and artifacts; fetch full tasks
	// when neither is populated.
	fullTasks := make([]*kagent.Task, 0, len(tasks))
	for _, t := range tasks {
		if t == nil {
			continue
		}
		if len(t.History) == 0 && len(t.Artifacts) == 0 && t.Status.Message == nil && t.ID != "" {
			full, err := s.a2a.GetTask(ctx, ref, t.ID)
			if err != nil {
				if errors.Is(err, kagent.ErrTaskNotFound) {
					continue
				}
				return protocol.HistoryResponse{}, fmt.Errorf("bridge: get task %s: %w", t.ID, err)
			}
			if full != nil {
				t = full
			}
		}
		fullTasks = append(fullTasks, t)
	}

	// Order chronologically when task timestamps are available.
	type timedTask struct {
		task *kagent.Task
		ts   time.Time
		hasT bool
	}
	ordered := make([]timedTask, len(fullTasks))
	for i, t := range fullTasks {
		ts, err := parseTaskTimestamp(t.Status.Timestamp)
		ordered[i] = timedTask{task: t, ts: ts, hasT: err == nil}
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].hasT && ordered[j].hasT && !ordered[i].ts.Equal(ordered[j].ts) {
			return ordered[i].ts.Before(ordered[j].ts)
		}
		return false
	})

	messages := make([]protocol.HistoryMessage, 0, len(ordered)*2)
	for _, entry := range ordered {
		t := entry.task
		if userText := extractTaskUserText(t); userText != "" {
			messages = append(messages, protocol.HistoryMessage{
				Role:      "user",
				Text:      userText,
				TaskID:    t.ID,
				Timestamp: t.Status.Timestamp,
			})
		}
		if assistantText := extractTaskAssistantText(t); assistantText != "" {
			messages = append(messages, protocol.HistoryMessage{
				Role:      "assistant",
				Text:      assistantText,
				TaskID:    t.ID,
				Timestamp: t.Status.Timestamp,
			})
		}
	}

	return protocol.HistoryResponse{
		SessionID: sess.ID,
		Messages:  messages,
	}, nil
}

type preparedTurn struct {
	sess  *kagent.Session
	agent protocol.AgentDescriptor
	msg   kagent.Message
}

func (s *Service) prepareTurn(ctx context.Context, sessionID string, req protocol.TurnRequest) (*preparedTurn, error) {
	sess, agent, err := s.getAllowedSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if sess.Gone() {
		return nil, fmt.Errorf("%w: session %s", ErrSessionGone, sess.ID)
	}
	if req.Text == "" && len(req.Images) == 0 {
		return nil, fmt.Errorf("%w: turn request requires text or images", ErrInvalidInput)
	}

	msgID := strings.TrimSpace(req.MessageID)
	if msgID == "" {
		msgID = uuid.NewString()
	}

	parts := make([]kagent.Part, 0, 1+len(req.Images))
	if req.Text != "" {
		parts = append(parts, kagent.Part{Text: req.Text})
	}
	for _, img := range req.Images {
		parts = append(parts, kagent.Part{
			Raw:       img.Data,
			MediaType: img.MediaType,
			Filename:  img.Filename,
		})
	}

	return &preparedTurn{
		sess:  sess,
		agent: agent,
		msg: kagent.Message{
			MessageID: msgID,
			ContextID: sessionContextID(sess),
			Role:      "ROLE_USER",
			Parts:     parts,
		},
	}, nil
}

// RunTurn sends a user turn to a kagent session and streams incremental turn
// events to emit until the task reaches a terminal state.
func (s *Service) RunTurn(ctx context.Context, sessionID string, req protocol.TurnRequest, emit func(protocol.TurnEvent) error) error {
	prepared, err := s.prepareTurn(ctx, sessionID, req)
	if err != nil {
		return err
	}
	return s.executeTurn(ctx, prepared, emit)
}

func (s *Service) executeTurn(ctx context.Context, p *preparedTurn, emit func(protocol.TurnEvent) error) error {
	if emit == nil {
		emit = func(protocol.TurnEvent) error { return nil }
	}
	sess := p.sess
	agent := p.agent
	ref := kagent.AgentRef{Namespace: agent.Namespace, Name: agent.Name}

	if sess.Crashed() {
		if err := emit(protocol.TurnEvent{
			Type:   protocol.EventPhase,
			Phase:  "reverting_crashed_session",
			Detail: sess.FailureMsg,
		}); err != nil {
			return err
		}
		reverted, err := s.sessions.RevertSession(ctx, sess.ID)
		if err != nil {
			return fmt.Errorf("bridge: revert crashed session %s: %w", sess.ID, err)
		}
		if reverted != nil {
			sess = reverted
		}
		if sess.Gone() {
			return fmt.Errorf("%w: session %s", ErrSessionGone, sess.ID)
		}
		p.msg.ContextID = sessionContextID(sess)
	}

	task, err := s.sendWithPlacementRetry(ctx, sess.ID, ref, p.msg, emit)
	if err != nil {
		return err
	}

	s.setActiveTask(sess.ID, task.ID)
	defer s.clearActiveTask(sess.ID, task.ID)

	cancelRemoteOnDisconnect := func() {
		if ctx.Err() == nil {
			return
		}
		cancelCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, cerr := s.a2a.CancelTask(cancelCtx, ref, task.ID); cerr != nil && !errors.Is(cerr, kagent.ErrTaskNotFound) {
			s.logger.Warn("failed to cancel kagent task after client disconnect", "sessionId", sess.ID, "taskId", task.ID, "error", cerr)
		}
	}

	if err := emit(protocol.TurnEvent{
		Type:   protocol.EventStarted,
		TaskID: task.ID,
	}); err != nil {
		cancelRemoteOnDisconnect()
		return err
	}

	tracker := newTurnTracker(task.ID, emit)
	tracker.applyTask(task)
	if tracker.emitErr != nil {
		cancelRemoteOnDisconnect()
		return tracker.emitErr
	}

	if !kagent.Terminal(task.Status.State) {
		subCtx, subCancel := context.WithCancel(ctx)
		finalTask, subErr := s.a2a.Subscribe(subCtx, ref, task.ID, func(ev kagent.StreamEvent) {
			if tracker.emitErr != nil {
				return
			}
			tracker.applyStreamEvent(ev)
			if tracker.emitErr != nil {
				subCancel()
			}
		})
		subCancel()

		if tracker.emitErr != nil {
			cancelRemoteOnDisconnect()
			return tracker.emitErr
		}

		switch {
		case subErr == nil && finalTask != nil:
			task = finalTask
			tracker.applyTask(task)
			if tracker.emitErr != nil {
				return tracker.emitErr
			}
		case errors.Is(subErr, kagent.ErrStreamIdle) || errors.Is(subErr, kagent.ErrStreamEnded):
			polled, pollErr := s.pollUntilTerminal(ctx, ref, task.ID, tracker)
			if pollErr != nil {
				cancelRemoteOnDisconnect()
				return pollErr
			}
			task = polled
		case subErr != nil:
			cancelRemoteOnDisconnect()
			return fmt.Errorf("bridge: subscribe task %s: %w", task.ID, subErr)
		}
	}

	stopReason, errText := mapTerminalState(task)
	return emit(protocol.TurnEvent{
		Type:       protocol.EventDone,
		TaskID:     task.ID,
		StopReason: stopReason,
		TaskState:  task.Status.State,
		Error:      errText,
	})
}

func (s *Service) sendWithPlacementRetry(ctx context.Context, sessionID string, ref kagent.AgentRef, msg kagent.Message, emit func(protocol.TurnEvent) error) (*kagent.Task, error) {
	initial := s.SendRetryInitial
	if initial <= 0 {
		initial = defaultSendRetryInitial
	}
	maxBackoff := s.SendRetryMax
	if maxBackoff <= 0 {
		maxBackoff = defaultSendRetryMax
	}
	budget := s.SendRetryBudget
	if budget <= 0 {
		budget = defaultSendRetryBudget
	}

	deadline := time.Now().Add(budget)
	backoff := initial
	emittedResuming := false
	notAcceptedAttempts := 0
	const maxNotAcceptedRetries = 3

	for {
		task, err := s.a2a.Send(ctx, ref, msg)
		if err == nil {
			return task, nil
		}
		isPlacement := errors.Is(err, kagent.ErrPlacementWait)
		isNotAccepted := !isPlacement && errors.Is(err, kagent.ErrNotAccepted)
		if !isPlacement && !isNotAccepted {
			return nil, fmt.Errorf("bridge: send message: %w", err)
		}
		if isNotAccepted {
			notAcceptedAttempts++
			if sess, getErr := s.sessions.GetSession(ctx, sessionID); getErr == nil && sess != nil {
				if sess.Gone() {
					return nil, fmt.Errorf("%w: session %s", ErrSessionGone, sessionID)
				}
				if sess.Crashed() {
					return nil, fmt.Errorf("%w: session %s crashed", ErrConflict, sessionID)
				}
				if sess.State == kagent.RuntimeReady {
					return nil, fmt.Errorf("%w: session %s did not accept turn", ErrConflict, sessionID)
				}
			}
			if notAcceptedAttempts > maxNotAcceptedRetries {
				return nil, fmt.Errorf("%w: session %s did not accept turn", ErrConflict, sessionID)
			}
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
		if isPlacement && !emittedResuming {
			if emitErr := emit(protocol.TurnEvent{
				Type:   protocol.EventPhase,
				Phase:  "resuming_actor",
				Detail: err.Error(),
			}); emitErr != nil {
				return nil, emitErr
			}
			emittedResuming = true
		}

		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

func (s *Service) pollUntilTerminal(ctx context.Context, ref kagent.AgentRef, taskID string, tracker *turnTracker) (*kagent.Task, error) {
	interval := s.PollInterval
	if interval <= 0 {
		interval = defaultPollInterval
	}

	for {
		task, err := s.a2a.GetTask(ctx, ref, taskID)
		if err != nil {
			return nil, fmt.Errorf("bridge: poll task %s: %w", taskID, err)
		}
		if task != nil {
			tracker.applyTask(task)
			if tracker.emitErr != nil {
				return nil, tracker.emitErr
			}
			if kagent.Terminal(task.Status.State) {
				return task, nil
			}
		}

		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

// CancelTurn requests cancellation of the active (or specified) A2A task for a
// session after verifying the session's agent is allowlisted and the task
// belongs to the session.
func (s *Service) CancelTurn(ctx context.Context, sessionID, taskID string) (protocol.ActionResponse, error) {
	sess, agent, err := s.getAllowedSession(ctx, sessionID)
	if err != nil {
		return protocol.ActionResponse{}, err
	}

	ref := kagent.AgentRef{
		Namespace: agent.Namespace,
		Name:      agent.Name,
	}

	taskID = strings.TrimSpace(taskID)
	activeID := s.getActiveTask(sess.ID)
	if taskID == "" {
		taskID = activeID
	} else if taskID != activeID {
		existing, getErr := s.a2a.GetTask(ctx, ref, taskID)
		if getErr != nil {
			if errors.Is(getErr, kagent.ErrTaskNotFound) {
				return protocol.ActionResponse{}, fmt.Errorf("%w: %w", ErrNotFound, getErr)
			}
			return protocol.ActionResponse{}, fmt.Errorf("bridge: verify task %s: %w", taskID, getErr)
		}
		if existing == nil || existing.ContextID != sessionContextID(sess) {
			return protocol.ActionResponse{}, fmt.Errorf("%w: task %s does not belong to session %s", ErrNotFound, taskID, sess.ID)
		}
	}
	if taskID == "" {
		return protocol.ActionResponse{}, fmt.Errorf("%w: session %s", ErrNoActiveTurn, sess.ID)
	}

	task, err := s.a2a.CancelTask(ctx, ref, taskID)
	if err != nil {
		if errors.Is(err, kagent.ErrTaskNotFound) {
			return protocol.ActionResponse{}, fmt.Errorf("%w: %w", ErrNotFound, err)
		}
		return protocol.ActionResponse{}, fmt.Errorf("bridge: cancel task %s: %w", taskID, err)
	}

	state := ""
	if task != nil {
		state = task.Status.State
	}
	return protocol.ActionResponse{
		SessionID: sess.ID,
		Message:   fmt.Sprintf("cancelled task %s (%s)", taskID, state),
	}, nil
}

// SuspendThread requests Agent Substrate to snapshot and suspend the actor
// backing sessionID.
func (s *Service) SuspendThread(ctx context.Context, sessionID, mode string) (protocol.ActionResponse, error) {
	sess, agent, err := s.getAllowedSession(ctx, sessionID)
	if err != nil {
		return protocol.ActionResponse{}, err
	}
	if sess.Gone() {
		return protocol.ActionResponse{}, fmt.Errorf("%w: session %s", ErrSessionGone, sess.ID)
	}
	if s.ate == nil {
		return protocol.ActionResponse{}, ErrAteUnavailable
	}

	mode = strings.TrimSpace(mode)
	if mode == "" {
		mode = protocol.SuspendAsync
	}
	if mode != protocol.SuspendAsync && mode != protocol.SuspendSync {
		return protocol.ActionResponse{}, fmt.Errorf("%w: invalid suspend mode %q", ErrInvalidInput, mode)
	}

	actor, err := s.ate.SuspendActor(ctx, agent.Atespace, protocol.ActorName(sess.ID), mode)
	if err != nil {
		return protocol.ActionResponse{}, fmt.Errorf("bridge: suspend actor: %w", err)
	}

	return protocol.ActionResponse{
		SessionID: sess.ID,
		Actor:     actor,
		Message:   fmt.Sprintf("suspend requested (%s)", mode),
	}, nil
}

// RevertThread reverts a session to its last durable snapshot via kagent and
// refreshes actor info when the ate controller is configured.
func (s *Service) RevertThread(ctx context.Context, sessionID string) (protocol.ActionResponse, error) {
	sess, agent, err := s.getAllowedSession(ctx, sessionID)
	if err != nil {
		return protocol.ActionResponse{}, err
	}
	if sess.Gone() {
		return protocol.ActionResponse{}, fmt.Errorf("%w: session %s", ErrSessionGone, sess.ID)
	}

	reverted, err := s.sessions.RevertSession(ctx, sess.ID)
	if err != nil {
		return protocol.ActionResponse{}, fmt.Errorf("bridge: revert session %s: %w", sess.ID, err)
	}
	if reverted != nil {
		sess = reverted
	}

	var actor *protocol.ActorInfo
	if s.ate != nil {
		actorName := protocol.ActorName(sess.ID)
		info, aerr := s.ate.GetActor(ctx, agent.Atespace, actorName)
		if aerr != nil {
			actor = &protocol.ActorInfo{
				Atespace:  agent.Atespace,
				Name:      actorName,
				Available: false,
				Error:     aerr.Error(),
			}
		} else {
			actor = info
		}
	}

	return protocol.ActionResponse{
		SessionID: sess.ID,
		Actor:     actor,
		Message:   fmt.Sprintf("reverted (%s)", runtimeStateName(sess.State)),
	}, nil
}

// DeleteThread deletes a kagent session (forcefully when force is true) after
// verifying the session's agent is in the allowlist.
func (s *Service) DeleteThread(ctx context.Context, sessionID string, force bool) (protocol.ActionResponse, error) {
	sess, _, err := s.getAllowedSession(ctx, sessionID)
	if err != nil {
		return protocol.ActionResponse{}, err
	}

	if force {
		_, err = s.sessions.ForceDeleteSession(ctx, sess.ID)
	} else {
		_, err = s.sessions.DeleteSession(ctx, sess.ID)
	}
	if err != nil {
		if errors.Is(err, kagent.ErrSessionNotFound) {
			return protocol.ActionResponse{}, fmt.Errorf("%w: %w", ErrNotFound, err)
		}
		return protocol.ActionResponse{}, fmt.Errorf("bridge: delete session %s: %w", sess.ID, err)
	}

	return protocol.ActionResponse{
		SessionID: sess.ID,
		Deleted:   true,
		Message:   "deleted",
	}, nil
}

// ListActors lists Agent Substrate actors across allowlisted atespaces (or one
// allowlisted atespace when atespaceFilter is non-empty), tagging actors owned
// by the bridge's own kagent sessions and sorting active/crashed actors first.
func (s *Service) ListActors(ctx context.Context, atespaceFilter string) (protocol.ActorsResponse, error) {
	if s.ate == nil {
		return protocol.ActorsResponse{}, ErrAteUnavailable
	}

	var targetSpaces []string
	if filter := strings.TrimSpace(atespaceFilter); filter != "" {
		if err := protocol.ValidateSessionID(filter); err != nil {
			return protocol.ActorsResponse{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
		}
		if !s.cfg.AtespaceAllowed(filter) {
			return protocol.ActorsResponse{}, fmt.Errorf("%w: atespace %s", ErrAgentNotAllowed, filter)
		}
		targetSpaces = []string{filter}
	} else {
		targetSpaces = s.cfg.AllowedAtespaces()
	}

	// Best-effort lookup of the bridge's own kagent sessions so actors started
	// from T3 are clearly distinguished from factory-owned actors.
	ownedByActor := make(map[string]protocol.ThreadSummary)
	if threadsResp, err := s.ListThreads(ctx, ""); err == nil {
		for _, t := range threadsResp.Threads {
			if agent, ok := s.agents[t.AgentID]; ok {
				key := agent.Atespace + "/" + t.ActorName
				ownedByActor[key] = t
			}
		}
	}

	// Map each atespace that uniquely corresponds to one allowlisted agent.
	uniqueAgentBySpace := make(map[string]string, len(s.cfg.Agents))
	spaceCount := make(map[string]int, len(s.cfg.Agents))
	for _, a := range s.cfg.Agents {
		spaceCount[a.Atespace]++
		uniqueAgentBySpace[a.Atespace] = a.ID
	}
	for ns, n := range spaceCount {
		if n > 1 {
			delete(uniqueAgentBySpace, ns)
		}
	}

	actors := make([]protocol.ActorSummary, 0)
	var spaceErrors map[string]string

	for _, ns := range targetSpaces {
		list, err := s.ate.ListActors(ctx, ns)
		if err != nil {
			if spaceErrors == nil {
				spaceErrors = make(map[string]string)
			}
			spaceErrors[ns] = sanitizeClientError(err)
			continue
		}
		for _, info := range list {
			if info.Atespace == "" {
				info.Atespace = ns
			}
			summary := protocol.ActorSummary{
				ActorInfo: info,
			}
			if sess, ok := ownedByActor[info.Atespace+"/"+info.Name]; ok {
				summary.OwnedByBridge = true
				summary.SessionID = sess.SessionID
				summary.AgentID = sess.AgentID
			} else {
				if sid, ok := strings.CutPrefix(info.Name, "session-"); ok && sid != "" {
					summary.SessionID = sid
				}
				if aid, ok := uniqueAgentBySpace[info.Atespace]; ok {
					summary.AgentID = aid
				}
			}
			actors = append(actors, summary)
		}
	}

	sort.SliceStable(actors, func(i, j int) bool {
		ri, rj := actorStateRank(actors[i].State), actorStateRank(actors[j].State)
		if ri != rj {
			return ri < rj
		}
		if actors[i].Atespace != actors[j].Atespace {
			return actors[i].Atespace < actors[j].Atespace
		}
		return actors[i].Name < actors[j].Name
	})

	return protocol.ActorsResponse{
		Actors:         actors,
		AtespaceErrors: spaceErrors,
	}, nil
}

// GetActorDetail fetches live Substrate actor state and EgressPolicy for any
// actor in an allowlisted atespace.
func (s *Service) GetActorDetail(ctx context.Context, atespace, name string) (protocol.ActorDetailResponse, error) {
	if s.ate == nil {
		return protocol.ActorDetailResponse{}, ErrAteUnavailable
	}
	atespace, name, err := s.validateActorRef(atespace, name)
	if err != nil {
		return protocol.ActorDetailResponse{}, err
	}

	info, err := s.ate.GetActor(ctx, atespace, name)
	if err != nil {
		return protocol.ActorDetailResponse{}, err
	}
	if info == nil {
		return protocol.ActorDetailResponse{}, ErrNotFound
	}

	var egress *protocol.EgressPolicyInfo
	ep, eerr := s.ate.GetActorEgressPolicy(ctx, atespace, name)
	if eerr != nil {
		egress = &protocol.EgressPolicyInfo{
			Name:      "default",
			Available: false,
			Error:     sanitizeClientError(eerr),
		}
	} else {
		egress = ep
	}

	summary := protocol.ActorSummary{ActorInfo: *info}
	if sid, ok := strings.CutPrefix(name, "session-"); ok && sid != "" {
		summary.SessionID = sid
		if sess, agent, gerr := s.getAllowedSession(ctx, sid); gerr == nil && sess != nil {
			summary.OwnedByBridge = true
			summary.AgentID = agent.ID
		}
	}
	if summary.AgentID == "" {
		var matched string
		count := 0
		for _, a := range s.cfg.Agents {
			if a.Atespace == atespace {
				matched = a.ID
				count++
			}
		}
		if count == 1 {
			summary.AgentID = matched
		}
	}

	return protocol.ActorDetailResponse{
		ActorSummary: summary,
		EgressPolicy: egress,
	}, nil
}

// SuspendActorByRef suspends a Substrate actor in an allowlisted atespace.
func (s *Service) SuspendActorByRef(ctx context.Context, atespace, name, mode string) (protocol.ActionResponse, error) {
	if s.ate == nil {
		return protocol.ActionResponse{}, ErrAteUnavailable
	}
	atespace, name, err := s.validateActorRef(atespace, name)
	if err != nil {
		return protocol.ActionResponse{}, err
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = protocol.SuspendAsync
	}
	if mode != protocol.SuspendAsync && mode != protocol.SuspendSync {
		return protocol.ActionResponse{}, fmt.Errorf("%w: invalid suspend mode %q", ErrInvalidInput, mode)
	}

	actor, err := s.ate.SuspendActor(ctx, atespace, name, mode)
	if err != nil {
		return protocol.ActionResponse{}, fmt.Errorf("bridge: suspend actor: %w", err)
	}
	sid, _ := strings.CutPrefix(name, "session-")
	return protocol.ActionResponse{
		SessionID: sid,
		Actor:     actor,
		Message:   fmt.Sprintf("suspend requested (%s)", mode),
	}, nil
}

// RevertActorByRef reverts a crashed Substrate actor in an allowlisted atespace.
func (s *Service) RevertActorByRef(ctx context.Context, atespace, name string) (protocol.ActionResponse, error) {
	if s.ate == nil {
		return protocol.ActionResponse{}, ErrAteUnavailable
	}
	atespace, name, err := s.validateActorRef(atespace, name)
	if err != nil {
		return protocol.ActionResponse{}, err
	}

	actor, err := s.ate.RevertActor(ctx, atespace, name)
	if err != nil {
		return protocol.ActionResponse{}, fmt.Errorf("bridge: revert actor: %w", err)
	}
	sid, _ := strings.CutPrefix(name, "session-")
	return protocol.ActionResponse{
		SessionID: sid,
		Actor:     actor,
		Message:   "actor revert requested",
	}, nil
}

func (s *Service) validateActorRef(atespace, name string) (string, string, error) {
	atespace = strings.TrimSpace(atespace)
	name = strings.TrimSpace(name)
	if err := protocol.ValidateSessionID(atespace); err != nil {
		return "", "", fmt.Errorf("%w: invalid atespace %q", ErrInvalidInput, atespace)
	}
	if err := protocol.ValidateSessionID(name); err != nil {
		return "", "", fmt.Errorf("%w: invalid actor name %q", ErrInvalidInput, name)
	}
	if !s.cfg.AtespaceAllowed(atespace) {
		return "", "", fmt.Errorf("%w: atespace %s", ErrAgentNotAllowed, atespace)
	}
	return atespace, name, nil
}

func actorStateRank(state string) int {
	switch strings.ToUpper(strings.TrimSpace(state)) {
	case "CRASHED":
		return 0
	case "RUNNING":
		return 1
	case "RESUMING", "REVERTING", "SUSPENDING":
		return 2
	case "SUSPENDED":
		return 3
	case "DELETING":
		return 4
	default:
		return 5
	}
}

func (s *Service) getAllowedSession(ctx context.Context, sessionID string) (*kagent.Session, protocol.AgentDescriptor, error) {
	if err := protocol.ValidateSessionID(sessionID); err != nil {
		return nil, protocol.AgentDescriptor{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}

	sess, err := s.sessions.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, kagent.ErrSessionNotFound) {
			return nil, protocol.AgentDescriptor{}, fmt.Errorf("%w: %w", ErrNotFound, err)
		}
		return nil, protocol.AgentDescriptor{}, fmt.Errorf("bridge: get session %s: %w", sessionID, err)
	}
	if sess == nil {
		return nil, protocol.AgentDescriptor{}, fmt.Errorf("%w: session %s", ErrNotFound, sessionID)
	}

	agentID := protocol.AgentID(sess.AgentNamespace, sess.AgentName)
	agent, ok := s.agents[agentID]
	if !ok {
		return nil, protocol.AgentDescriptor{}, fmt.Errorf("%w: %s", ErrAgentNotAllowed, agentID)
	}
	return sess, agent, nil
}

func (s *Service) enrichSession(ctx context.Context, sess *kagent.Session, agent protocol.AgentDescriptor) protocol.ThreadDetail {
	detail := protocol.ThreadDetail{
		ThreadSummary:    sessionSummary(sess, agent),
		PreparedRevision: sess.PreparedRevision,
		FailureReason:    sess.FailureReason,
		FailureMsg:       sess.FailureMsg,
	}

	actorName := protocol.ActorName(sess.ID)
	if s.ate == nil {
		detail.Actor = &protocol.ActorInfo{
			Atespace:  agent.Atespace,
			Name:      actorName,
			Available: false,
			Error:     "ate control plane not configured",
		}
		detail.EgressPolicy = &protocol.EgressPolicyInfo{
			Available: false,
			Error:     "ate control plane not configured",
		}
		return detail
	}

	actor, err := s.ate.GetActor(ctx, agent.Atespace, actorName)
	if err != nil {
		detail.Actor = &protocol.ActorInfo{
			Atespace:  agent.Atespace,
			Name:      actorName,
			Available: false,
			Error:     err.Error(),
		}
	} else {
		detail.Actor = actor
	}

	egress, err := s.ate.GetActorEgressPolicy(ctx, agent.Atespace, actorName)
	if err != nil {
		detail.EgressPolicy = &protocol.EgressPolicyInfo{
			Available: false,
			Error:     err.Error(),
		}
	} else {
		detail.EgressPolicy = egress
	}

	return detail
}

func (s *Service) setActiveTask(sessionID, taskID string) {
	if sessionID == "" || taskID == "" {
		return
	}
	s.mu.Lock()
	s.activeTasks[sessionID] = taskID
	s.mu.Unlock()
}

func (s *Service) clearActiveTask(sessionID, taskID string) {
	s.mu.Lock()
	if s.activeTasks[sessionID] == taskID {
		delete(s.activeTasks, sessionID)
	}
	s.mu.Unlock()
}

func (s *Service) getActiveTask(sessionID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.activeTasks[sessionID]
}

func sessionSummary(sess *kagent.Session, agent protocol.AgentDescriptor) protocol.ThreadSummary {
	agentID := agent.ID
	if sess.AgentNamespace != "" && sess.AgentName != "" {
		agentID = protocol.AgentID(sess.AgentNamespace, sess.AgentName)
	}
	return protocol.ThreadSummary{
		SessionID:    sess.ID,
		ContextID:    sessionContextID(sess),
		AgentID:      agentID,
		Name:         sess.Name,
		RuntimeState: runtimeStateName(sess.State),
		Crashed:      sess.Crashed(),
		CreatedAt:    sess.CreatedAt,
		ActorName:    protocol.ActorName(sess.ID),
	}
}

func sessionContextID(sess *kagent.Session) string {
	if sess.ContextID != "" {
		return sess.ContextID
	}
	return sess.ID
}

func runtimeStateName(state int) string {
	switch state {
	case 0:
		return "unspecified"
	case 1:
		return "starting"
	case kagent.RuntimeReady:
		return "ready"
	case kagent.RuntimeSuspended:
		return "suspended"
	case kagent.RuntimeFailed:
		return "failed"
	case kagent.RuntimeDeleting:
		return "deleting"
	case kagent.RuntimeDeleted:
		return "deleted"
	default:
		return fmt.Sprintf("state_%d", state)
	}
}

func parseTaskTimestamp(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, errors.New("empty timestamp")
	}
	return time.Parse(time.RFC3339Nano, raw)
}

func extractTaskUserText(t *kagent.Task) string {
	var b strings.Builder
	for _, m := range t.History {
		if m == nil {
			continue
		}
		if !isUserRole(m.Role) {
			continue
		}
		txt := extractPlainText(m.Parts)
		if txt == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(txt)
	}
	return b.String()
}

func extractTaskAssistantText(t *kagent.Task) string {
	var b strings.Builder
	for _, a := range t.Artifacts {
		if a == nil {
			continue
		}
		txt := extractPlainText(a.Parts)
		if txt != "" {
			b.WriteString(txt)
		}
	}
	if b.Len() > 0 {
		return b.String()
	}
	for _, m := range t.History {
		if m == nil || isUserRole(m.Role) {
			continue
		}
		txt := extractPlainText(m.Parts)
		if txt == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(txt)
	}
	if b.Len() > 0 {
		return b.String()
	}
	if t.Status.State == kagent.StateCompleted && t.Status.Message != nil {
		return extractPlainText(t.Status.Message.Parts)
	}
	return ""
}

func isUserRole(role string) bool {
	return role == "ROLE_USER" || strings.EqualFold(role, "user")
}

func extractPlainText(parts []kagent.Part) string {
	var b strings.Builder
	for _, p := range parts {
		pt, _ := p.Metadata[kagent.PartTypeKey].(string)
		if pt == kagent.PartToolCall || pt == kagent.PartToolResponse || pt == "thought" {
			continue
		}
		if p.Text != "" {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

func extractThoughtText(parts []kagent.Part) string {
	var b strings.Builder
	for _, p := range parts {
		pt, _ := p.Metadata[kagent.PartTypeKey].(string)
		if pt == "thought" && p.Text != "" {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

func statusMessageText(msg *kagent.Message) string {
	if msg == nil {
		return ""
	}
	var b strings.Builder
	for _, p := range msg.Parts {
		if p.Text != "" {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(p.Text)
		}
	}
	return strings.TrimSpace(b.String())
}

func mapTerminalState(task *kagent.Task) (stopReason, errText string) {
	if task == nil {
		return "error", "missing task result"
	}
	switch task.Status.State {
	case kagent.StateCompleted:
		return protocol.StopEndTurn, ""
	case kagent.StateCanceled:
		return protocol.StopCancelled, ""
	case kagent.StateRejected:
		return protocol.StopRefusal, statusMessageText(task.Status.Message)
	case kagent.StateFailed:
		msg := statusMessageText(task.Status.Message)
		if msg == "" {
			msg = "task failed"
		}
		return "error", msg
	default:
		return protocol.StopEndTurn, ""
	}
}

// turnTracker deduplicates and delta-encodes incremental A2A task updates into
// protocol.TurnEvent emissions across both Subscribe streams and GetTask polls.
type turnTracker struct {
	taskID  string
	emit    func(protocol.TurnEvent) error
	emitErr error

	artifactText map[string]string
	emittedText  map[string]string

	artifactThought map[string]string
	emittedThought  map[string]string

	seenToolCalls   map[string]bool
	seenToolResults map[string]bool

	lastIn, lastOut, lastCached int64
	emittedUsage                bool
}

func newTurnTracker(taskID string, emit func(protocol.TurnEvent) error) *turnTracker {
	return &turnTracker{
		taskID:          taskID,
		emit:            emit,
		artifactText:    make(map[string]string),
		emittedText:     make(map[string]string),
		artifactThought: make(map[string]string),
		emittedThought:  make(map[string]string),
		seenToolCalls:   make(map[string]bool),
		seenToolResults: make(map[string]bool),
	}
}

func (t *turnTracker) send(ev protocol.TurnEvent) {
	if t.emitErr != nil {
		return
	}
	if err := t.emit(ev); err != nil {
		t.emitErr = err
	}
}

func (t *turnTracker) applyStreamEvent(ev kagent.StreamEvent) {
	switch {
	case ev.Task != nil:
		t.applyTask(ev.Task)
	case ev.ArtifactUpdate != nil && ev.ArtifactUpdate.Artifact != nil:
		t.applyArtifact(ev.ArtifactUpdate.Artifact, ev.ArtifactUpdate.Append)
	case ev.StatusUpdate != nil:
		if ev.StatusUpdate.Status.Message != nil {
			t.applyUsageFromMetadata(ev.StatusUpdate.Status.Message.Metadata)
		}
	}
}

func (t *turnTracker) applyTask(task *kagent.Task) {
	if task == nil {
		return
	}
	for _, a := range task.Artifacts {
		if a != nil {
			t.applyArtifact(a, false)
		}
	}
	t.applyTaskUsage(task)
}

func (t *turnTracker) applyArtifact(art *kagent.Artifact, appendParts bool) {
	if art == nil {
		return
	}
	id := art.ArtifactID

	if textChunk := extractPlainText(art.Parts); textChunk != "" {
		if appendParts {
			t.artifactText[id] += textChunk
		} else {
			t.artifactText[id] = textChunk
		}
		if delta, next, ok := computeTextDelta(t.emittedText[id], t.artifactText[id]); ok {
			t.emittedText[id] = next
			t.send(protocol.TurnEvent{
				Type:       protocol.EventText,
				TaskID:     t.taskID,
				ArtifactID: id,
				Text:       delta,
			})
		}
	}

	if thoughtChunk := extractThoughtText(art.Parts); thoughtChunk != "" {
		if appendParts {
			t.artifactThought[id] += thoughtChunk
		} else {
			t.artifactThought[id] = thoughtChunk
		}
		if delta, next, ok := computeTextDelta(t.emittedThought[id], t.artifactThought[id]); ok {
			t.emittedThought[id] = next
			t.send(protocol.TurnEvent{
				Type:       protocol.EventThought,
				TaskID:     t.taskID,
				ArtifactID: id,
				Text:       delta,
			})
		}
	}

	unnamedCallIdx := 0
	unnamedRespIdx := 0
	for _, p := range art.Parts {
		pt, _ := p.Metadata[kagent.PartTypeKey].(string)
		if pt != kagent.PartToolCall && pt != kagent.PartToolResponse {
			continue
		}
		data, _ := p.Data.(map[string]any)
		callID, _ := data["id"].(string)
		if callID == "" {
			if pt == kagent.PartToolCall {
				callID = fmt.Sprintf("%s#call-%d", id, unnamedCallIdx)
				unnamedCallIdx++
			} else {
				callID = fmt.Sprintf("%s#call-%d", id, unnamedRespIdx)
				unnamedRespIdx++
			}
		}
		name, _ := data["name"].(string)

		switch pt {
		case kagent.PartToolCall:
			if t.seenToolCalls[callID] {
				continue
			}
			t.seenToolCalls[callID] = true
			t.send(protocol.TurnEvent{
				Type:       protocol.EventToolCall,
				TaskID:     t.taskID,
				ArtifactID: id,
				ToolCallID: callID,
				ToolName:   name,
				ToolInput:  data["args"],
				ToolStatus: protocol.ToolStatusInProgress,
			})
		case kagent.PartToolResponse:
			if t.seenToolResults[callID] {
				continue
			}
			t.seenToolResults[callID] = true
			output, toolStatus := extractToolResult(data)
			t.send(protocol.TurnEvent{
				Type:       protocol.EventToolResult,
				TaskID:     t.taskID,
				ArtifactID: id,
				ToolCallID: callID,
				ToolName:   name,
				ToolOutput: output,
				ToolStatus: toolStatus,
			})
		}
	}

	t.applyUsageFromMetadata(art.Metadata)
}

// computeTextDelta returns the new UTF-8-safe suffix to emit when full extends
// emitted. Non-prefix rewrites emit only the suffix after the longest common
// rune prefix (never slicing inside a multi-byte UTF-8 sequence).
func computeTextDelta(emitted, full string) (delta, next string, ok bool) {
	if full == "" || full == emitted {
		return "", emitted, false
	}
	if strings.HasPrefix(full, emitted) {
		return full[len(emitted):], full, true
	}
	if strings.HasPrefix(emitted, full) {
		return "", emitted, false
	}
	// Divergent non-append rewrite: emit after longest shared rune prefix.
	eRunes := []rune(emitted)
	fRunes := []rune(full)
	common := 0
	for common < len(eRunes) && common < len(fRunes) && eRunes[common] == fRunes[common] {
		common++
	}
	if common >= len(fRunes) {
		return "", emitted, false
	}
	return string(fRunes[common:]), full, true
}

func extractToolResult(data map[string]any) (output any, status string) {
	status = protocol.ToolStatusCompleted
	if data == nil {
		return nil, status
	}
	if errVal, ok := data["error"]; ok && errVal != nil && errVal != "" {
		return errVal, protocol.ToolStatusFailed
	}
	if resp, ok := data["response"]; ok && resp != nil {
		if respMap, ok := resp.(map[string]any); ok {
			if errVal, hasErr := respMap["error"]; hasErr && errVal != nil && errVal != "" {
				status = protocol.ToolStatusFailed
			} else if resMap, ok := respMap["result"].(map[string]any); ok {
				if st, _ := resMap["status"].(string); st == "failed" || st == "error" {
					status = protocol.ToolStatusFailed
				} else if ec, ok := asInt64(resMap["exitCode"]); ok && ec != 0 {
					status = protocol.ToolStatusFailed
				}
			}
		}
		return resp, status
	}
	if res, ok := data["result"]; ok && res != nil {
		return res, status
	}
	return nil, status
}

func (t *turnTracker) applyTaskUsage(task *kagent.Task) {
	var in, out, cached int64
	found := false

	for _, m := range task.History {
		if m == nil {
			continue
		}
		if uIn, uOut, uCached, ok := usageFromMetadata(m.Metadata); ok {
			found = true
			in += uIn
			out += uOut
			cached += uCached
		}
	}
	if !found {
		if uIn, uOut, uCached, ok := usageFromMetadata(task.Metadata); ok {
			found = true
			in, out, cached = uIn, uOut, uCached
		}
	}
	if !found && task.Status.Message != nil {
		if uIn, uOut, uCached, ok := usageFromMetadata(task.Status.Message.Metadata); ok {
			found = true
			in, out, cached = uIn, uOut, uCached
		}
	}
	if found {
		t.emitUsageIfChanged(in, out, cached)
	}
}

func (t *turnTracker) applyUsageFromMetadata(meta map[string]any) {
	if in, out, cached, ok := usageFromMetadata(meta); ok {
		t.emitUsageIfChanged(in, out, cached)
	}
}

func (t *turnTracker) emitUsageIfChanged(in, out, cached int64) {
	if t.emittedUsage && in == t.lastIn && out == t.lastOut && cached == t.lastCached {
		return
	}
	t.emittedUsage = true
	t.lastIn = in
	t.lastOut = out
	t.lastCached = cached
	t.send(protocol.TurnEvent{
		Type:         protocol.EventUsage,
		TaskID:       t.taskID,
		InputTokens:  in,
		OutputTokens: out,
		CachedTokens: cached,
	})
}

func usageFromMetadata(meta map[string]any) (in, out, cached int64, ok bool) {
	if meta == nil {
		return 0, 0, 0, false
	}
	raw, exists := meta[kagent.UsageMetadataKey]
	if !exists || raw == nil {
		return 0, 0, 0, false
	}
	m, isMap := raw.(map[string]any)
	if !isMap || len(m) == 0 {
		return 0, 0, 0, false
	}
	in = firstInt64(m, "inputTokens", "promptTokens", "input_tokens")
	out = firstInt64(m, "outputTokens", "completionTokens", "output_tokens")
	cached = firstInt64(m, "cachedTokens", "cachedInputTokens", "cacheReadInputTokens", "cached_tokens")
	return in, out, cached, true
}

func firstInt64(m map[string]any, keys ...string) int64 {
	for _, k := range keys {
		if v, ok := asInt64(m[k]); ok && v >= 0 {
			return v
		}
	}
	return 0
}

func asInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), true
	case int64:
		return n, true
	case int:
		return int64(n), true
	case int32:
		return int64(n), true
	case uint64:
		return int64(n), true
	}
	return 0, false
}
