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

// DelegatedClient binds an allowlisted factory caller identity to its kagent
// SessionStore and A2AClient pair minted via Kubernetes TokenRequest.
type DelegatedClient struct {
	Owner    string
	AgentIDs []string
	Sessions SessionStore
	A2A      A2AClient
}

type sessionOwner struct {
	owner     string
	delegated bool
	sessions  SessionStore
	a2a       A2AClient
	agentIDs  map[string]struct{}
}

func (o sessionOwner) allowsAgent(agentID string) bool {
	if len(o.agentIDs) == 0 {
		return true
	}
	_, ok := o.agentIDs[agentID]
	return ok
}

const (
	defaultSendRetryInitial = 500 * time.Millisecond
	defaultSendRetryMax     = 5 * time.Second
	defaultSendRetryBudget  = 2 * time.Minute
	defaultPollInterval     = 1 * time.Second
	defaultSteerCancelWait  = 30 * time.Second
	maxPaginationPages      = 100
	maxListConcurrency      = 8
	bridgeOwnerName         = "t3-ate"
)

// Service implements the core bridge domain operations over kagent and ate.
type Service struct {
	cfg               Config
	agents            map[string]protocol.AgentDescriptor
	excludeNamespaces map[string]struct{}
	excludeAgents     map[string]struct{}
	sessions          SessionStore
	a2a               A2AClient
	ate               AteController
	logger            *slog.Logger

	// Tunable retry/polling timings (populated with defaults by NewService).
	SendRetryInitial time.Duration
	SendRetryMax     time.Duration
	SendRetryBudget  time.Duration
	PollInterval     time.Duration
	SteerCancelWait  time.Duration

	mu             sync.Mutex
	activeTasks    map[string]string // sessionID -> active taskID
	delegated      []sessionOwner
	sessionOwners  map[string]string // sessionID -> owner key
	discoverer     AgentDiscoverer
	lastDiscovered []protocol.AgentDescriptor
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
	agentsCopy := cloneAgentDescriptors(cfg.Agents)
	if agentsCopy == nil {
		agentsCopy = []protocol.AgentDescriptor{}
	}
	for _, a := range agentsCopy {
		agentMap[a.ID] = a
	}

	exNS := make(map[string]struct{}, len(cfg.ExcludeNamespaces))
	exNSCopy := make([]string, len(cfg.ExcludeNamespaces))
	copy(exNSCopy, cfg.ExcludeNamespaces)
	for _, ns := range exNSCopy {
		exNS[ns] = struct{}{}
	}

	exAgents := make(map[string]struct{}, len(cfg.ExcludeAgents))
	exAgentsCopy := make([]string, len(cfg.ExcludeAgents))
	copy(exAgentsCopy, cfg.ExcludeAgents)
	for _, aid := range exAgentsCopy {
		exAgents[aid] = struct{}{}
	}

	monCopy := make([]string, len(cfg.MonitorAtespaces))
	copy(monCopy, cfg.MonitorAtespaces)

	delegCopy := make([]DelegatedIdentity, len(cfg.DelegatedIdentities))
	copy(delegCopy, cfg.DelegatedIdentities)

	return &Service{
		cfg: Config{
			DefaultAgentID:      cfg.DefaultAgentID,
			DiscoverAllAgents:   cfg.DiscoverAllAgents,
			ExcludeNamespaces:   exNSCopy,
			ExcludeAgents:       exAgentsCopy,
			Agents:              agentsCopy,
			MonitorAtespaces:    monCopy,
			DelegatedIdentities: delegCopy,
		},
		agents:            agentMap,
		excludeNamespaces: exNS,
		excludeAgents:     exAgents,
		sessions:          sessions,
		a2a:               a2a,
		ate:               ateCtl,
		logger:            logger,
		SendRetryInitial:  defaultSendRetryInitial,
		SendRetryMax:      defaultSendRetryMax,
		SendRetryBudget:   defaultSendRetryBudget,
		PollInterval:      defaultPollInterval,
		SteerCancelWait:   defaultSteerCancelWait,
		activeTasks:       make(map[string]string),
		sessionOwners:     make(map[string]string),
	}, nil
}

// SetAgentDiscoverer attaches a dynamic cluster AgentDiscoverer so the service
// enumerates all live kagent Agents (merged with any static cfg.Agents
// metadata overrides). Passing nil disables dynamic discovery.
func (s *Service) SetAgentDiscoverer(d AgentDiscoverer) {
	s.mu.Lock()
	s.discoverer = d
	s.lastDiscovered = nil
	s.mu.Unlock()
}

// AddDelegatedClient registers a delegated factory caller identity so the bridge
// can inspect, watch, revert, and steer sessions owned by that ServiceAccount.
func (s *Service) AddDelegatedClient(dc DelegatedClient) error {
	owner := strings.TrimSpace(dc.Owner)
	if owner == "" || owner == bridgeOwnerName {
		return fmt.Errorf("bridge: invalid delegated owner %q", dc.Owner)
	}
	if dc.Sessions == nil || dc.A2A == nil {
		return fmt.Errorf("bridge: delegated client %q requires both Sessions and A2A", owner)
	}
	var allowed map[string]struct{}
	if len(dc.AgentIDs) > 0 {
		wildcard := false
		parsed := make(map[string]struct{}, len(dc.AgentIDs))
		for _, aid := range dc.AgentIDs {
			aid = strings.TrimSpace(aid)
			if aid == "" {
				continue
			}
			if aid == WildcardAgentID {
				wildcard = true
				continue
			}
			if _, _, err := protocol.ParseAgentID(aid); err != nil {
				return fmt.Errorf("bridge: delegated client %q: invalid agent %q: %w", owner, aid, err)
			}
			if !s.cfg.DiscoverAllAgents {
				if _, ok := s.agents[aid]; !ok {
					return fmt.Errorf("bridge: delegated client %q: agent %q not in allowlist", owner, aid)
				}
			}
			parsed[aid] = struct{}{}
		}
		if !wildcard && len(parsed) > 0 {
			allowed = parsed
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.delegated {
		if existing.owner == owner {
			return fmt.Errorf("bridge: duplicate delegated client %q", owner)
		}
	}
	s.delegated = append(s.delegated, sessionOwner{
		owner:     owner,
		delegated: true,
		sessions:  dc.Sessions,
		a2a:       dc.A2A,
		agentIDs:  allowed,
	})
	return nil
}

func (s *Service) primaryOwner() sessionOwner {
	return sessionOwner{
		owner:     bridgeOwnerName,
		delegated: false,
		sessions:  s.sessions,
		a2a:       s.a2a,
	}
}

func (s *Service) delegatedOwnersSnapshot() []sessionOwner {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.delegated) == 0 {
		return nil
	}
	out := make([]sessionOwner, len(s.delegated))
	copy(out, s.delegated)
	return out
}

func (s *Service) isExcluded(agent protocol.AgentDescriptor) bool {
	if _, ok := s.excludeNamespaces[agent.Namespace]; ok {
		return true
	}
	if _, ok := s.excludeAgents[agent.ID]; ok {
		return true
	}
	return false
}

// currentCatalog returns the active Agent catalog (static allowlist, or merged
// static overrides + dynamically discovered cluster kagent Agents), an ID
// lookup map, and the effective default agent ID.
func (s *Service) currentCatalog(ctx context.Context) ([]protocol.AgentDescriptor, map[string]protocol.AgentDescriptor, string) {
	s.mu.Lock()
	disc := s.discoverer
	s.mu.Unlock()

	if disc == nil {
		out := cloneAgentDescriptors(s.cfg.Agents)
		if out == nil {
			out = []protocol.AgentDescriptor{}
		}
		return out, s.agents, s.cfg.DefaultAgentID
	}

	discovered, err := disc.ListAgents(ctx)
	if err != nil {
		s.logger.Warn("failed to discover cluster kagent agents; falling back to cached catalog", "error", err)
		s.mu.Lock()
		discovered = cloneAgentDescriptors(s.lastDiscovered)
		s.mu.Unlock()
	} else {
		s.mu.Lock()
		s.lastDiscovered = cloneAgentDescriptors(discovered)
		s.mu.Unlock()
	}

	discByID := make(map[string]protocol.AgentDescriptor, len(discovered))
	for _, a := range discovered {
		if s.isExcluded(a) {
			continue
		}
		discByID[a.ID] = a
	}

	merged := make([]protocol.AgentDescriptor, 0, len(s.cfg.Agents)+len(discByID))
	byID := make(map[string]protocol.AgentDescriptor, len(s.cfg.Agents)+len(discByID))

	// Static configured agents come first (preserving operator ordering and
	// optional displayName/egressSummary/repoPatterns overrides), inheriting any
	// missing native CRD fields (description, harness) from live discovery.
	for _, static := range s.cfg.Agents {
		if s.isExcluded(static) {
			continue
		}
		entry := static
		if len(static.RepoPatterns) > 0 {
			entry.RepoPatterns = append([]string(nil), static.RepoPatterns...)
		}
		if live, ok := discByID[entry.ID]; ok {
			if entry.Description == "" {
				entry.Description = live.Description
			}
			if entry.Harness == "" {
				entry.Harness = live.Harness
			}
		}
		merged = append(merged, entry)
		byID[entry.ID] = entry
	}

	// Append all remaining dynamically discovered agents sorted by ID.
	extra := make([]protocol.AgentDescriptor, 0, len(discByID))
	for id, live := range discByID {
		if _, exists := byID[id]; exists {
			continue
		}
		extra = append(extra, live)
	}
	sort.Slice(extra, func(i, j int) bool {
		return extra[i].ID < extra[j].ID
	})
	for _, a := range extra {
		merged = append(merged, a)
		byID[a.ID] = a
	}

	defaultID := s.cfg.DefaultAgentID
	if defaultID != "" {
		if _, ok := byID[defaultID]; !ok && len(merged) > 0 {
			defaultID = merged[0].ID
		}
	} else if len(merged) > 0 {
		defaultID = merged[0].ID
	}

	return merged, byID, defaultID
}

func (s *Service) allowedAtespaces(ctx context.Context) []string {
	agents, _, _ := s.currentCatalog(ctx)
	seen := make(map[string]struct{}, len(agents)+len(s.cfg.MonitorAtespaces))
	out := make([]string, 0, len(agents)+len(s.cfg.MonitorAtespaces))
	for _, a := range agents {
		if a.Atespace == "" {
			continue
		}
		if _, ok := seen[a.Atespace]; !ok {
			seen[a.Atespace] = struct{}{}
			out = append(out, a.Atespace)
		}
	}
	for _, ns := range s.cfg.MonitorAtespaces {
		if ns == "" {
			continue
		}
		if _, ok := seen[ns]; !ok {
			seen[ns] = struct{}{}
			out = append(out, ns)
		}
	}
	return out
}

func (s *Service) atespaceAllowed(ctx context.Context, atespace string) bool {
	for _, ns := range s.allowedAtespaces(ctx) {
		if ns == atespace {
			return true
		}
	}
	return false
}

// Agents returns the available kagent Agents and default agent ID.
func (s *Service) Agents() protocol.AgentsResponse {
	return s.AgentsWithContext(context.Background())
}

// AgentsWithContext returns the available kagent Agents (including dynamically
// discovered cluster Agents when configured) and default agent ID.
func (s *Service) AgentsWithContext(ctx context.Context) protocol.AgentsResponse {
	agents, _, defaultID := s.currentCatalog(ctx)
	return protocol.AgentsResponse{
		DefaultAgentID: defaultID,
		Agents:         agents,
	}
}

// ListThreads paginates bridge-owned sessions across allowlisted agents (or a
// single allowlisted agent when agentFilter is non-empty), omits Gone sessions,
// and sorts newest-first by CreatedAt.
func (s *Service) ListThreads(ctx context.Context, agentFilter string) (protocol.ThreadsResponse, error) {
	return s.ListThreadsWithOptions(ctx, agentFilter, false)
}

// ListThreadsWithOptions lists bridge-owned sessions and, when includeDelegated
// is true, also lists sessions owned by configured delegated factory identities.
func (s *Service) ListThreadsWithOptions(ctx context.Context, agentFilter string, includeDelegated bool) (protocol.ThreadsResponse, error) {
	agents, byID, _ := s.currentCatalog(ctx)

	var targets []protocol.AgentDescriptor
	if filter := strings.TrimSpace(agentFilter); filter != "" {
		a, ok := byID[filter]
		if !ok {
			return protocol.ThreadsResponse{}, fmt.Errorf("%w: %s", ErrAgentNotAllowed, filter)
		}
		targets = []protocol.AgentDescriptor{a}
	} else {
		targets = agents
	}

	type listJob struct {
		owner   sessionOwner
		agent   protocol.AgentDescriptor
		primary bool
	}
	type listResult struct {
		threads []protocol.ThreadSummary
		err     error
	}

	primary := s.primaryOwner()
	jobs := make([]listJob, 0, len(targets))
	for _, agent := range targets {
		jobs = append(jobs, listJob{owner: primary, agent: agent, primary: true})
	}
	if includeDelegated {
		for _, owner := range s.delegatedOwnersSnapshot() {
			for _, agent := range targets {
				if !owner.allowsAgent(agent.ID) {
					continue
				}
				jobs = append(jobs, listJob{owner: owner, agent: agent, primary: false})
			}
		}
	}

	results := make([]listResult, len(jobs))
	if len(jobs) <= 1 {
		for i, job := range jobs {
			listed, err := s.listOwnerAgentSessions(ctx, job.owner, job.agent)
			results[i] = listResult{threads: listed, err: err}
		}
	} else {
		workers := maxListConcurrency
		if len(jobs) < workers {
			workers = len(jobs)
		}
		jobCh := make(chan int, len(jobs))
		for i := range jobs {
			jobCh <- i
		}
		close(jobCh)

		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				for idx := range jobCh {
					job := jobs[idx]
					listed, err := s.listOwnerAgentSessions(ctx, job.owner, job.agent)
					results[idx] = listResult{threads: listed, err: err}
				}
			}()
		}
		wg.Wait()
	}

	threads := make([]protocol.ThreadSummary, 0)
	seenSessions := make(map[string]struct{})
	for i, job := range jobs {
		res := results[i]
		if res.err != nil {
			if job.primary {
				return protocol.ThreadsResponse{}, fmt.Errorf("bridge: list sessions for %s: %w", job.agent.ID, res.err)
			}
			s.logger.Warn("failed to list delegated kagent sessions", "owner", job.owner.owner, "agent", job.agent.ID, "error", res.err)
			continue
		}
		for _, t := range res.threads {
			if _, dup := seenSessions[t.SessionID]; dup {
				continue
			}
			seenSessions[t.SessionID] = struct{}{}
			threads = append(threads, t)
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

func (s *Service) listOwnerAgentSessions(ctx context.Context, owner sessionOwner, agent protocol.AgentDescriptor) ([]protocol.ThreadSummary, error) {
	ref := kagent.AgentRef{Namespace: agent.Namespace, Name: agent.Name}
	var (
		out       []protocol.ThreadSummary
		pageToken string
	)
	for page := 0; page < maxPaginationPages; page++ {
		sessions, next, err := owner.sessions.ListSessions(ctx, ref, pageToken)
		if err != nil {
			return nil, err
		}
		for _, sess := range sessions {
			if sess == nil || sess.Gone() {
				continue
			}
			s.setSessionOwner(sess.ID, owner.owner)
			out = append(out, sessionSummary(sess, agent, owner))
		}
		if next == "" || next == pageToken {
			break
		}
		pageToken = next
	}
	return out, nil
}

// CreateThread creates a new kagent session for an allowlisted or discovered
// agent, optionally names it, and enriches it with Agent Substrate actor and
// egress metadata.
func (s *Service) CreateThread(ctx context.Context, req protocol.CreateThreadRequest) (protocol.ThreadDetail, error) {
	_, byID, defaultID := s.currentCatalog(ctx)

	agentID := strings.TrimSpace(req.AgentID)
	if agentID == "" {
		agentID = defaultID
	}
	agent, ok := byID[agentID]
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

	primary := s.primaryOwner()
	s.setSessionOwner(sess.ID, primary.owner)
	return s.enrichSession(ctx, sess, agent, primary), nil
}

// GetThread returns one session's detail enriched with Agent Substrate metadata
// after verifying its agent is in the allowlist.
func (s *Service) GetThread(ctx context.Context, sessionID string) (protocol.ThreadDetail, error) {
	sess, agent, owner, err := s.resolveAllowedSession(ctx, sessionID)
	if err != nil {
		return protocol.ThreadDetail{}, err
	}
	return s.enrichSession(ctx, sess, agent, owner), nil
}

// GetHistory returns the chronological user/assistant message history for a
// session by paginating its A2A tasks.
func (s *Service) GetHistory(ctx context.Context, sessionID string) (protocol.HistoryResponse, error) {
	sess, agent, owner, err := s.resolveAllowedSession(ctx, sessionID)
	if err != nil {
		return protocol.HistoryResponse{}, err
	}

	ref := kagent.AgentRef{Namespace: agent.Namespace, Name: agent.Name}
	contextID := sessionContextID(sess)

	var tasks []*kagent.Task
	var pageToken string
	for page := 0; page < maxPaginationPages; page++ {
		tp, err := owner.a2a.ListTasks(ctx, ref, contextID, "", pageToken)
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
			full, err := owner.a2a.GetTask(ctx, ref, t.ID)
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
	sess            *kagent.Session
	agent           protocol.AgentDescriptor
	owner           sessionOwner
	msg             kagent.Message
	interruptActive bool
}

func (s *Service) prepareTurn(ctx context.Context, sessionID string, req protocol.TurnRequest) (*preparedTurn, error) {
	sess, agent, owner, err := s.resolveAllowedSession(ctx, sessionID)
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
		sess:            sess,
		agent:           agent,
		owner:           owner,
		interruptActive: req.InterruptActive,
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
	owner := p.owner
	ref := kagent.AgentRef{Namespace: agent.Namespace, Name: agent.Name}

	if sess.Crashed() {
		if err := emit(protocol.TurnEvent{
			Type:   protocol.EventPhase,
			Phase:  "reverting_crashed_session",
			Detail: sess.FailureMsg,
		}); err != nil {
			return err
		}
		reverted, err := owner.sessions.RevertSession(ctx, sess.ID)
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

	if p.interruptActive {
		if _, err := s.interruptActiveTask(ctx, owner, ref, sess.ID, p.msg.ContextID, emit); err != nil {
			return err
		}
	}

	task, err := s.sendWithPlacementRetry(ctx, owner, sess.ID, ref, p.msg, p.interruptActive, emit)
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
		if _, cerr := owner.a2a.CancelTask(cancelCtx, ref, task.ID); cerr != nil && !errors.Is(cerr, kagent.ErrTaskNotFound) {
			s.logger.Warn("failed to cancel kagent task after client disconnect", "sessionId", sess.ID, "taskId", task.ID, "error", cerr)
		}
	}

	return s.streamTaskToTerminal(ctx, owner.a2a, ref, task, emit, cancelRemoteOnDisconnect)
}

type preparedWatch struct {
	sess  *kagent.Session
	agent protocol.AgentDescriptor
	owner sessionOwner
	task  *kagent.Task
}

func (s *Service) prepareWatch(ctx context.Context, sessionID string) (*preparedWatch, error) {
	sess, agent, owner, err := s.resolveAllowedSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if sess.Gone() {
		return nil, fmt.Errorf("%w: session %s", ErrSessionGone, sess.ID)
	}
	ref := kagent.AgentRef{Namespace: agent.Namespace, Name: agent.Name}
	active, err := s.findActiveTask(ctx, owner.a2a, ref, sess.ID, sessionContextID(sess))
	if err != nil {
		return nil, fmt.Errorf("bridge: find active task for %s: %w", sess.ID, err)
	}
	if active == nil {
		return nil, fmt.Errorf("%w: session %s has no active task", ErrNoActiveTurn, sess.ID)
	}
	return &preparedWatch{
		sess:  sess,
		agent: agent,
		owner: owner,
		task:  active,
	}, nil
}

// WatchThread attaches read-only to a session's currently running A2A task and
// streams incremental TurnEvents until the task completes or ctx is cancelled.
// Unlike RunTurn, disconnecting a watch stream never cancels the remote task.
func (s *Service) WatchThread(ctx context.Context, sessionID string, emit func(protocol.TurnEvent) error) error {
	prepared, err := s.prepareWatch(ctx, sessionID)
	if err != nil {
		return err
	}
	return s.executeWatch(ctx, prepared, emit)
}

func (s *Service) executeWatch(ctx context.Context, p *preparedWatch, emit func(protocol.TurnEvent) error) error {
	if emit == nil {
		emit = func(protocol.TurnEvent) error { return nil }
	}
	ref := kagent.AgentRef{Namespace: p.agent.Namespace, Name: p.agent.Name}
	task := p.task
	if len(task.Artifacts) == 0 && task.ID != "" {
		if full, err := p.owner.a2a.GetTask(ctx, ref, task.ID); err == nil && full != nil {
			task = full
		}
	}
	// Disconnecting a read-only watcher must NEVER cancel the remote factory task.
	return s.streamTaskToTerminal(ctx, p.owner.a2a, ref, task, emit, nil)
}

func (s *Service) streamTaskToTerminal(
	ctx context.Context,
	a2aClient A2AClient,
	ref kagent.AgentRef,
	task *kagent.Task,
	emit func(protocol.TurnEvent) error,
	onDisconnect func(),
) error {
	notifyDisconnect := func() {
		if onDisconnect != nil {
			onDisconnect()
		}
	}

	if err := emit(protocol.TurnEvent{
		Type:   protocol.EventStarted,
		TaskID: task.ID,
	}); err != nil {
		notifyDisconnect()
		return err
	}

	tracker := newTurnTracker(task.ID, emit)
	tracker.applyTask(task)
	if tracker.emitErr != nil {
		notifyDisconnect()
		return tracker.emitErr
	}

	if !kagent.Terminal(task.Status.State) {
		subCtx, subCancel := context.WithCancel(ctx)
		finalTask, subErr := a2aClient.Subscribe(subCtx, ref, task.ID, func(ev kagent.StreamEvent) {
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
			notifyDisconnect()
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
			polled, pollErr := s.pollUntilTerminal(ctx, a2aClient, ref, task.ID, tracker)
			if pollErr != nil {
				notifyDisconnect()
				return pollErr
			}
			task = polled
		case subErr != nil:
			notifyDisconnect()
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

func (s *Service) interruptActiveTask(
	ctx context.Context,
	owner sessionOwner,
	ref kagent.AgentRef,
	sessionID, contextID string,
	emit func(protocol.TurnEvent) error,
) (bool, error) {
	active, err := s.findActiveTask(ctx, owner.a2a, ref, sessionID, contextID)
	if err != nil {
		s.logger.Warn("failed to check active task before steering", "sessionId", sessionID, "error", err)
		return false, nil
	}
	if active == nil {
		return false, nil
	}

	if emitErr := emit(protocol.TurnEvent{
		Type:   protocol.EventPhase,
		TaskID: active.ID,
		Phase:  "steering",
		Detail: fmt.Sprintf("canceling active task %s before sending guidance", active.ID),
	}); emitErr != nil {
		return false, emitErr
	}

	task, err := owner.a2a.CancelTask(ctx, ref, active.ID)
	if err != nil && !errors.Is(err, kagent.ErrTaskNotFound) {
		return false, fmt.Errorf("bridge: cancel active task %s for steering: %w", active.ID, err)
	}
	if task != nil && kagent.Terminal(task.Status.State) {
		return true, nil
	}

	if err := s.waitForTaskTerminal(ctx, owner.a2a, ref, active.ID); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) findActiveTask(ctx context.Context, a2aClient A2AClient, ref kagent.AgentRef, sessionID, contextID string) (*kagent.Task, error) {
	if localID := s.getActiveTask(sessionID); localID != "" {
		if t, err := a2aClient.GetTask(ctx, ref, localID); err == nil && t != nil && !kagent.Terminal(t.Status.State) {
			return t, nil
		}
	}

	var pageToken string
	for page := 0; page < maxPaginationPages; page++ {
		tp, err := a2aClient.ListTasks(ctx, ref, contextID, "", pageToken)
		if err != nil {
			if errors.Is(err, kagent.ErrTaskNotFound) {
				return nil, nil
			}
			return nil, err
		}
		if tp == nil {
			return nil, nil
		}
		for _, t := range tp.Tasks {
			if t == nil || t.ID == "" {
				continue
			}
			if t.Status.State != "" && !kagent.Terminal(t.Status.State) {
				return t, nil
			}
		}
		if tp.NextPageToken == "" || tp.NextPageToken == pageToken {
			break
		}
		pageToken = tp.NextPageToken
	}
	return nil, nil
}

func (s *Service) waitForTaskTerminal(ctx context.Context, a2aClient A2AClient, ref kagent.AgentRef, taskID string) error {
	interval := s.PollInterval
	if interval <= 0 {
		interval = defaultPollInterval
	}
	waitBudget := s.SteerCancelWait
	if waitBudget <= 0 {
		waitBudget = defaultSteerCancelWait
	}
	deadline := time.Now().Add(waitBudget)

	for {
		task, err := a2aClient.GetTask(ctx, ref, taskID)
		if err != nil {
			if errors.Is(err, kagent.ErrTaskNotFound) {
				return nil
			}
			return fmt.Errorf("bridge: wait for cancelled task %s: %w", taskID, err)
		}
		if task == nil || kagent.Terminal(task.Status.State) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w: active task %s did not terminate after cancel", ErrConflict, taskID)
		}

		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (s *Service) sendWithPlacementRetry(
	ctx context.Context,
	owner sessionOwner,
	sessionID string,
	ref kagent.AgentRef,
	msg kagent.Message,
	interruptActive bool,
	emit func(protocol.TurnEvent) error,
) (*kagent.Task, error) {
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
	steeredOnConflict := false
	const maxNotAcceptedRetries = 3

	for {
		task, err := owner.a2a.Send(ctx, ref, msg)
		if err == nil {
			return task, nil
		}
		isPlacement := errors.Is(err, kagent.ErrPlacementWait)
		isNotAccepted := !isPlacement && errors.Is(err, kagent.ErrNotAccepted)
		if !isPlacement && !isNotAccepted {
			return nil, fmt.Errorf("bridge: send message: %w", err)
		}
		if isNotAccepted {
			if interruptActive && !steeredOnConflict {
				steeredOnConflict = true
				interrupted, ierr := s.interruptActiveTask(ctx, owner, ref, sessionID, msg.ContextID, emit)
				if ierr != nil {
					return nil, ierr
				}
				if interrupted {
					continue
				}
			}
			notAcceptedAttempts++
			if sess, getErr := owner.sessions.GetSession(ctx, sessionID); getErr == nil && sess != nil {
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

func (s *Service) pollUntilTerminal(ctx context.Context, a2aClient A2AClient, ref kagent.AgentRef, taskID string, tracker *turnTracker) (*kagent.Task, error) {
	interval := s.PollInterval
	if interval <= 0 {
		interval = defaultPollInterval
	}

	for {
		task, err := a2aClient.GetTask(ctx, ref, taskID)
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
	sess, agent, owner, err := s.resolveAllowedSession(ctx, sessionID)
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
		if taskID == "" {
			if active, ferr := s.findActiveTask(ctx, owner.a2a, ref, sess.ID, sessionContextID(sess)); ferr == nil && active != nil {
				taskID = active.ID
			}
		}
	} else if taskID != activeID {
		existing, getErr := owner.a2a.GetTask(ctx, ref, taskID)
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

	task, err := owner.a2a.CancelTask(ctx, ref, taskID)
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
	sess, agent, _, err := s.resolveAllowedSession(ctx, sessionID)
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
	sess, agent, owner, err := s.resolveAllowedSession(ctx, sessionID)
	if err != nil {
		return protocol.ActionResponse{}, err
	}
	if sess.Gone() {
		return protocol.ActionResponse{}, fmt.Errorf("%w: session %s", ErrSessionGone, sess.ID)
	}

	reverted, err := owner.sessions.RevertSession(ctx, sess.ID)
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
// verifying the session's agent is in the allowlist. Delegated factory sessions
// require force=true to prevent accidental destruction of factory runs.
func (s *Service) DeleteThread(ctx context.Context, sessionID string, force bool) (protocol.ActionResponse, error) {
	sess, _, owner, err := s.resolveAllowedSession(ctx, sessionID)
	if err != nil {
		return protocol.ActionResponse{}, err
	}
	if owner.delegated && !force {
		return protocol.ActionResponse{}, fmt.Errorf("%w: refusing to delete delegated session %s owned by %s without force=true", ErrConflict, sess.ID, owner.owner)
	}

	if force {
		_, err = owner.sessions.ForceDeleteSession(ctx, sess.ID)
	} else {
		_, err = owner.sessions.DeleteSession(ctx, sess.ID)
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

// ListActors lists Agent Substrate actors across allowlisted or discovered
// atespaces (or one atespace when atespaceFilter is non-empty), tagging actors
// owned by the bridge or configured delegated identities and sorting
// active/crashed actors first.
func (s *Service) ListActors(ctx context.Context, atespaceFilter string) (protocol.ActorsResponse, error) {
	if s.ate == nil {
		return protocol.ActorsResponse{}, ErrAteUnavailable
	}

	agents, byID, _ := s.currentCatalog(ctx)

	allowedSpaces := make([]string, 0, len(agents)+len(s.cfg.MonitorAtespaces))
	allowedSpaceSet := make(map[string]struct{}, len(agents)+len(s.cfg.MonitorAtespaces))
	for _, a := range agents {
		if a.Atespace == "" {
			continue
		}
		if _, ok := allowedSpaceSet[a.Atespace]; !ok {
			allowedSpaceSet[a.Atespace] = struct{}{}
			allowedSpaces = append(allowedSpaces, a.Atespace)
		}
	}
	for _, ns := range s.cfg.MonitorAtespaces {
		if ns == "" {
			continue
		}
		if _, ok := allowedSpaceSet[ns]; !ok {
			allowedSpaceSet[ns] = struct{}{}
			allowedSpaces = append(allowedSpaces, ns)
		}
	}

	var targetSpaces []string
	if filter := strings.TrimSpace(atespaceFilter); filter != "" {
		if err := protocol.ValidateSessionID(filter); err != nil {
			return protocol.ActorsResponse{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
		}
		if _, ok := allowedSpaceSet[filter]; !ok {
			return protocol.ActorsResponse{}, fmt.Errorf("%w: atespace %s", ErrAgentNotAllowed, filter)
		}
		targetSpaces = []string{filter}
	} else {
		targetSpaces = allowedSpaces
	}

	// Best-effort lookup of bridge-owned AND delegated kagent sessions so actors
	// carry their real kagent session names, owners, and interactive capabilities.
	sessionsByActor := make(map[string]protocol.ThreadSummary)
	if threadsResp, err := s.ListThreadsWithOptions(ctx, "", true); err == nil {
		for _, t := range threadsResp.Threads {
			if agent, ok := byID[t.AgentID]; ok {
				key := agent.Atespace + "/" + t.ActorName
				sessionsByActor[key] = t
			}
		}
	}

	// Map each atespace that uniquely corresponds to one known agent.
	uniqueAgentBySpace := make(map[string]string, len(agents))
	spaceCount := make(map[string]int, len(agents))
	for _, a := range agents {
		spaceCount[a.Atespace]++
		uniqueAgentBySpace[a.Atespace] = a.ID
	}
	for ns, n := range spaceCount {
		if n > 1 {
			delete(uniqueAgentBySpace, ns)
		}
	}

	type spaceResult struct {
		list []protocol.ActorInfo
		err  error
	}
	spaceResults := make([]spaceResult, len(targetSpaces))
	if len(targetSpaces) <= 1 {
		for i, ns := range targetSpaces {
			list, err := s.ate.ListActors(ctx, ns)
			spaceResults[i] = spaceResult{list: list, err: err}
		}
	} else {
		workers := maxListConcurrency
		if len(targetSpaces) < workers {
			workers = len(targetSpaces)
		}
		idxCh := make(chan int, len(targetSpaces))
		for i := range targetSpaces {
			idxCh <- i
		}
		close(idxCh)

		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				for idx := range idxCh {
					list, err := s.ate.ListActors(ctx, targetSpaces[idx])
					spaceResults[idx] = spaceResult{list: list, err: err}
				}
			}()
		}
		wg.Wait()
	}

	actors := make([]protocol.ActorSummary, 0)
	var spaceErrors map[string]string

	for i, ns := range targetSpaces {
		res := spaceResults[i]
		if res.err != nil {
			if spaceErrors == nil {
				spaceErrors = make(map[string]string)
			}
			spaceErrors[ns] = sanitizeClientError(res.err)
			continue
		}
		for _, info := range res.list {
			if info.Atespace == "" {
				info.Atespace = ns
			}
			summary := protocol.ActorSummary{
				ActorInfo: info,
			}
			if sess, ok := sessionsByActor[info.Atespace+"/"+info.Name]; ok {
				summary.OwnedByBridge = !sess.Delegated
				summary.Owner = sess.Owner
				summary.SessionID = sess.SessionID
				summary.SessionName = sess.Name
				summary.AgentID = sess.AgentID
				summary.Interactive = true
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
// actor in an allowlisted or discovered atespace.
func (s *Service) GetActorDetail(ctx context.Context, atespace, name string) (protocol.ActorDetailResponse, error) {
	if s.ate == nil {
		return protocol.ActorDetailResponse{}, ErrAteUnavailable
	}
	atespace, name, err := s.validateActorRef(ctx, atespace, name)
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
		if sess, agent, owner, gerr := s.resolveAllowedSession(ctx, sid); gerr == nil && sess != nil {
			summary.OwnedByBridge = !owner.delegated
			summary.Owner = owner.owner
			summary.SessionName = sess.Name
			summary.AgentID = agent.ID
			summary.Interactive = true
		}
	}
	if summary.AgentID == "" {
		agents, _, _ := s.currentCatalog(ctx)
		var matched string
		count := 0
		for _, a := range agents {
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

// SuspendActorByRef suspends a Substrate actor in an allowlisted or discovered atespace.
func (s *Service) SuspendActorByRef(ctx context.Context, atespace, name, mode string) (protocol.ActionResponse, error) {
	if s.ate == nil {
		return protocol.ActionResponse{}, ErrAteUnavailable
	}
	atespace, name, err := s.validateActorRef(ctx, atespace, name)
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

// RevertActorByRef reverts a crashed Substrate actor in an allowlisted or discovered atespace.
func (s *Service) RevertActorByRef(ctx context.Context, atespace, name string) (protocol.ActionResponse, error) {
	if s.ate == nil {
		return protocol.ActionResponse{}, ErrAteUnavailable
	}
	atespace, name, err := s.validateActorRef(ctx, atespace, name)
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

func (s *Service) validateActorRef(ctx context.Context, atespace, name string) (string, string, error) {
	atespace = strings.TrimSpace(atespace)
	name = strings.TrimSpace(name)
	if err := protocol.ValidateSessionID(atespace); err != nil {
		return "", "", fmt.Errorf("%w: invalid atespace %q", ErrInvalidInput, atespace)
	}
	if err := protocol.ValidateSessionID(name); err != nil {
		return "", "", fmt.Errorf("%w: invalid actor name %q", ErrInvalidInput, name)
	}
	if !s.atespaceAllowed(ctx, atespace) {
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
	sess, agent, _, err := s.resolveAllowedSession(ctx, sessionID)
	return sess, agent, err
}

func (s *Service) resolveAllowedSession(ctx context.Context, sessionID string) (*kagent.Session, protocol.AgentDescriptor, sessionOwner, error) {
	if err := protocol.ValidateSessionID(sessionID); err != nil {
		return nil, protocol.AgentDescriptor{}, sessionOwner{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}

	_, byID, _ := s.currentCatalog(ctx)

	validateMatch := func(sess *kagent.Session, owner sessionOwner) (*kagent.Session, protocol.AgentDescriptor, sessionOwner, error) {
		agentID := protocol.AgentID(sess.AgentNamespace, sess.AgentName)
		agent, ok := byID[agentID]
		if !ok {
			return nil, protocol.AgentDescriptor{}, sessionOwner{}, fmt.Errorf("%w: %s", ErrAgentNotAllowed, agentID)
		}
		if owner.delegated && !owner.allowsAgent(agentID) {
			return nil, protocol.AgentDescriptor{}, sessionOwner{}, fmt.Errorf("%w: %s for owner %s", ErrAgentNotAllowed, agentID, owner.owner)
		}
		s.setSessionOwner(sess.ID, owner.owner)
		return sess, agent, owner, nil
	}

	delegated := s.delegatedOwnersSnapshot()
	cachedOwner := s.getSessionOwner(sessionID)

	// Fast path: if we already know this session belongs to a delegated owner,
	// query that owner directly first.
	if cachedOwner != "" && cachedOwner != bridgeOwnerName {
		for _, owner := range delegated {
			if owner.owner != cachedOwner {
				continue
			}
			sess, err := owner.sessions.GetSession(ctx, sessionID)
			if err == nil && sess != nil {
				return validateMatch(sess, owner)
			}
			if err != nil && !errors.Is(err, kagent.ErrSessionNotFound) {
				s.logger.Warn("cached delegated session lookup failed", "sessionId", sessionID, "owner", owner.owner, "error", err)
			}
			break
		}
	}

	primary := s.primaryOwner()
	sess, err := primary.sessions.GetSession(ctx, sessionID)
	if err == nil && sess != nil {
		return validateMatch(sess, primary)
	}
	if err != nil && !errors.Is(err, kagent.ErrSessionNotFound) {
		return nil, protocol.AgentDescriptor{}, sessionOwner{}, fmt.Errorf("bridge: get session %s: %w", sessionID, err)
	}

	for _, owner := range delegated {
		if owner.owner == cachedOwner {
			continue
		}
		dsess, derr := owner.sessions.GetSession(ctx, sessionID)
		if derr == nil && dsess != nil {
			return validateMatch(dsess, owner)
		}
		if derr != nil && !errors.Is(derr, kagent.ErrSessionNotFound) {
			s.logger.Warn("delegated session lookup failed", "sessionId", sessionID, "owner", owner.owner, "error", derr)
		}
	}

	if err != nil {
		return nil, protocol.AgentDescriptor{}, sessionOwner{}, fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	return nil, protocol.AgentDescriptor{}, sessionOwner{}, fmt.Errorf("%w: session %s", ErrNotFound, sessionID)
}

func (s *Service) enrichSession(ctx context.Context, sess *kagent.Session, agent protocol.AgentDescriptor, owner sessionOwner) protocol.ThreadDetail {
	detail := protocol.ThreadDetail{
		ThreadSummary:    sessionSummary(sess, agent, owner),
		PreparedRevision: sess.PreparedRevision,
		FailureReason:    sess.FailureReason,
		FailureMsg:       sess.FailureMsg,
	}

	ref := kagent.AgentRef{Namespace: agent.Namespace, Name: agent.Name}
	if active, err := s.findActiveTask(ctx, owner.a2a, ref, sess.ID, sessionContextID(sess)); err == nil && active != nil {
		detail.ActiveTaskID = active.ID
		detail.ActiveTaskState = active.Status.State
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

func (s *Service) setSessionOwner(sessionID, owner string) {
	if sessionID == "" || owner == "" {
		return
	}
	s.mu.Lock()
	s.sessionOwners[sessionID] = owner
	s.mu.Unlock()
}

func (s *Service) getSessionOwner(sessionID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionOwners[sessionID]
}

func sessionSummary(sess *kagent.Session, agent protocol.AgentDescriptor, owner sessionOwner) protocol.ThreadSummary {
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
		Owner:        owner.owner,
		Delegated:    owner.delegated,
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
