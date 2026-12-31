package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/ate"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// Sentinel errors returned by Service methods and mapped to HTTP status codes.
var (
	ErrAgentNotAllowed     = errors.New("bridge: agent not in authorized registry")
	ErrInvalidInput        = errors.New("bridge: invalid input")
	ErrNotFound            = errors.New("bridge: not found")
	ErrConflict            = errors.New("bridge: conflict")
	ErrSessionGone         = errors.New("bridge: session is deleting or deleted")
	ErrAteUnavailable      = errors.New("bridge: ate control plane not configured")
	ErrMeshUnavailable     = errors.New("bridge: operator mesh not configured. Use /steer for workflow updates")
	ErrTemporalUnavailable = errors.New("bridge: temporal control plane not configured")
	ErrNoActiveTurn        = errors.New("bridge: no active turn to cancel")
	ErrUnavailable         = errors.New("bridge: upstream unavailable")
)

// Thread runtime states for direct-ATE threads.
const (
	RuntimeReady     = "READY"
	RuntimeRunning   = "RUNNING"
	RuntimeSuspended = "SUSPENDED"
	RuntimeCrashed   = "CRASHED"
	RuntimeDeleted   = "DELETED"
)

// ThreadRecord represents one bridge-owned direct-ATE session.
type ThreadRecord struct {
	ID               string
	ContextID        string
	AgentID          string
	Atespace         string
	ActorName        string
	Name             string
	State            string
	PreparedRevision string
	FailureReason    string
	FailureMsg       string
	CreatedAt        time.Time
	ActiveTurnID     string
	ActiveTurnState  string
	TurnGeneration   int64

	// The CLI session that the next turn resumes, and the inputs that restore
	// it. Both are empty if the next turn starts a new session.
	CLISessionID string
	ResumeInputs []InputRef
}

// Gone reports whether the thread has been deleted.
func (t *ThreadRecord) Gone() bool {
	return t == nil || strings.EqualFold(t.State, RuntimeDeleted)
}

// ownsActor reports whether a turn of the thread made the actor. The actor of
// the last turn can still exist while the next turn runs.
func (t *ThreadRecord) ownsActor(actor protocol.ActorInfo) bool {
	return !t.Gone() && t.Atespace == actor.Atespace && strings.HasPrefix(actor.Name, protocol.ActorName(t.ID)+"-")
}

// Crashed reports whether the thread is in a crashed state requiring revert.
func (t *ThreadRecord) Crashed() bool {
	return t != nil && strings.EqualFold(t.State, RuntimeCrashed)
}

// ThreadStore persists direct-ATE thread metadata and transcript history.
type ThreadStore interface {
	CreateThread(ctx context.Context, agent protocol.AgentDescriptor, requestID, title string) (*ThreadRecord, error)
	GetThread(ctx context.Context, id string) (*ThreadRecord, error)
	ListThreads(ctx context.Context, agentID string) ([]*ThreadRecord, error)
	// SetActiveTurn starts a turn. It returns ErrSessionGone for a deleted thread.
	SetActiveTurn(ctx context.Context, id, turnID, state string) (*ThreadRecord, error)
	// ClearActiveTurn ends a turn. It changes nothing if turnID is no longer the
	// active turn.
	ClearActiveTurn(ctx context.Context, id, turnID string) error
	// SetResumeState saves what the next turn continues from. It returns
	// ErrConflict if turnID is no longer the active turn, for example after a
	// revert or a delete.
	SetResumeState(ctx context.Context, id, turnID, cliSessionID string, inputs []InputRef) (*ThreadRecord, error)
	MarkCrashed(ctx context.Context, id, reason, msg string) (*ThreadRecord, error)
	RevertThread(ctx context.Context, id string) (*ThreadRecord, error)
	DeleteThread(ctx context.Context, id string, force bool) (*ThreadRecord, error)
	AppendHistory(ctx context.Context, id string, msg protocol.HistoryMessage) error
	GetHistory(ctx context.Context, id string) ([]protocol.HistoryMessage, error)
}

// AteController abstracts the Agent Substrate actor control plane.
// It is optional (nil allowed) and satisfied directly by *ate.Client.
type AteController interface {
	CreateActor(ctx context.Context, atespace, name, templateAtespace, templateName string) (*protocol.ActorInfo, error)
	CreateActorEgressPolicy(ctx context.Context, atespace, name string, rules []protocol.ActorEgressRuleSpec) error
	ResumeActor(ctx context.Context, atespace, name string) (*protocol.ActorInfo, error)
	DeleteActor(ctx context.Context, atespace, name, uid string) error
	GetActor(ctx context.Context, atespace, name string) (*protocol.ActorInfo, error)
	ListActors(ctx context.Context, atespace string) ([]protocol.ActorInfo, error)
	SuspendActor(ctx context.Context, atespace, name, mode string) (*protocol.ActorInfo, error)
	RevertActor(ctx context.Context, atespace, name string) (*protocol.ActorInfo, error)
	GetActorEgressPolicy(ctx context.Context, atespace, name string) (*protocol.EgressPolicyInfo, error)
}

// TurnRunner executes direct-ATE turns and live SSE watches against factory-artifacts.
type TurnRunner interface {
	RunTurn(ctx context.Context, thread *ThreadRecord, agent protocol.AgentDescriptor, req protocol.TurnRequest, emit func(protocol.TurnEvent) error) (turnID string, assistantText string, err error)
	WatchTurn(ctx context.Context, thread *ThreadRecord, agent protocol.AgentDescriptor, emit func(protocol.TurnEvent) error) error
	CancelTurn(ctx context.Context, thread *ThreadRecord, agent protocol.AgentDescriptor, turnID string) error
}

const (
	bridgeOwnerName           = "t3-ate"
	defaultArtifactsAudience  = "factory-artifacts"
	defaultBrokerAudience     = "factory-broker"
	defaultTurnRetryWait      = 250 * time.Millisecond
	defaultResumeColdStartMax = 90 * time.Second
	defaultResumeRetryBackoff = 2 * time.Second
	defaultSteerWaitLimit     = 10 * time.Second
	defaultCommitWait         = 15 * time.Second
	defaultCommitPoll         = 250 * time.Millisecond
)

// MemoryThreadStore is a concurrency-safe in-memory ThreadStore enforcing
// idempotent CreateThread by requestID and monotonic deletion semantics.
type MemoryThreadStore struct {
	mu          sync.Mutex
	seq         int
	threads     map[string]*ThreadRecord
	byRequestID map[string]string
	history     map[string][]protocol.HistoryMessage
}

// NewMemoryThreadStore constructs an empty MemoryThreadStore.
func NewMemoryThreadStore() *MemoryThreadStore {
	return &MemoryThreadStore{
		threads:     make(map[string]*ThreadRecord),
		byRequestID: make(map[string]string),
		history:     make(map[string][]protocol.HistoryMessage),
	}
}

func (m *MemoryThreadStore) CreateThread(_ context.Context, agent protocol.AgentDescriptor, requestID, title string) (*ThreadRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if requestID != "" {
		if existingID, ok := m.byRequestID[requestID]; ok {
			cp := *m.threads[existingID]
			return &cp, nil
		}
	}
	m.seq++
	id := fmt.Sprintf("ate-%s", uuid.NewString())
	rec := &ThreadRecord{
		ID:               id,
		ContextID:        id,
		AgentID:          agent.ID,
		Atespace:         agent.Atespace,
		ActorName:        protocol.ActorName(id),
		Name:             strings.TrimSpace(title),
		State:            RuntimeReady,
		PreparedRevision: "v2-direct-ate",
		CreatedAt:        time.Now().UTC(),
	}
	m.threads[id] = rec
	if requestID != "" {
		m.byRequestID[requestID] = id
	}
	cp := *rec
	return &cp, nil
}

func (m *MemoryThreadStore) GetThread(_ context.Context, id string) (*ThreadRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.threads[id]
	if !ok {
		return nil, ErrNotFound
	}
	cp := *rec
	return &cp, nil
}

func (m *MemoryThreadStore) ListThreads(_ context.Context, agentID string) ([]*ThreadRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*ThreadRecord, 0, len(m.threads))
	for _, rec := range m.threads {
		if agentID != "" && rec.AgentID != agentID {
			continue
		}
		cp := *rec
		out = append(out, &cp)
	}
	return out, nil
}

func (m *MemoryThreadStore) SetActiveTurn(_ context.Context, id, turnID, state string) (*ThreadRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.threads[id]
	if !ok {
		return nil, ErrNotFound
	}
	if turnID == "" {
		return nil, fmt.Errorf("%w: a turn needs an ID", ErrInvalidInput)
	}
	if rec.Gone() {
		return nil, ErrSessionGone
	}
	rec.ActiveTurnID = turnID
	rec.ActiveTurnState = state
	rec.TurnGeneration++
	// factory-artifacts gives one grant to an actor name, so each turn needs a new name.
	rec.ActorName = protocol.ActorName(fmt.Sprintf("%s-%d", rec.ID, rec.TurnGeneration))
	rec.State = RuntimeRunning
	cp := *rec
	return &cp, nil
}

func (m *MemoryThreadStore) ClearActiveTurn(_ context.Context, id, turnID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.threads[id]
	if !ok {
		return ErrNotFound
	}
	if turnID == "" || rec.ActiveTurnID != turnID {
		return nil
	}
	rec.ActiveTurnID, rec.ActiveTurnState = "", ""
	if !rec.Gone() && !rec.Crashed() {
		rec.State = RuntimeReady
	}
	return nil
}

func (m *MemoryThreadStore) SetResumeState(_ context.Context, id, turnID, cliSessionID string, inputs []InputRef) (*ThreadRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.threads[id]
	if !ok {
		return nil, ErrNotFound
	}
	if rec.Gone() || turnID == "" || rec.ActiveTurnID != turnID {
		return nil, fmt.Errorf("%w: turn %s is not active", ErrConflict, turnID)
	}
	rec.CLISessionID = cliSessionID
	rec.ResumeInputs = slices.Clone(inputs) // copies of the record share it, so it never changes in place
	cp := *rec
	return &cp, nil
}

func (m *MemoryThreadStore) MarkCrashed(_ context.Context, id, reason, msg string) (*ThreadRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.threads[id]
	if !ok {
		return nil, ErrNotFound
	}
	rec.State = RuntimeCrashed
	rec.FailureReason = reason
	rec.FailureMsg = msg
	rec.ActiveTurnID = ""
	rec.ActiveTurnState = ""
	cp := *rec
	return &cp, nil
}

func (m *MemoryThreadStore) RevertThread(_ context.Context, id string) (*ThreadRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.threads[id]
	if !ok {
		return nil, ErrNotFound
	}
	if rec.Gone() {
		return nil, ErrSessionGone
	}
	rec.State = RuntimeReady
	rec.FailureReason = ""
	rec.FailureMsg = ""
	rec.ActiveTurnID = ""
	rec.ActiveTurnState = ""
	rec.CLISessionID, rec.ResumeInputs = "", nil
	cp := *rec
	return &cp, nil
}

func (m *MemoryThreadStore) DeleteThread(_ context.Context, id string, _ bool) (*ThreadRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.threads[id]
	if !ok {
		return nil, ErrNotFound
	}
	rec.State = RuntimeDeleted
	rec.ActiveTurnID = ""
	rec.ActiveTurnState = ""
	rec.CLISessionID, rec.ResumeInputs = "", nil
	cp := *rec
	return &cp, nil
}

func (m *MemoryThreadStore) AppendHistory(_ context.Context, id string, msg protocol.HistoryMessage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.threads[id]; !ok {
		return ErrNotFound
	}
	m.history[id] = append(m.history[id], msg)
	return nil
}

func (m *MemoryThreadStore) GetHistory(_ context.Context, id string) ([]protocol.HistoryMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.threads[id]; !ok {
		return nil, ErrNotFound
	}
	src := m.history[id]
	out := make([]protocol.HistoryMessage, len(src))
	copy(out, src)
	return out, nil
}

// DirectATETurnRunner executes turns by reserving a grant on factory-artifacts,
// starting the backing Agent Substrate actor (CreateActor -> EgressPolicy ->
// ActivateGrant -> ResumeActor with cold-start retry), and streaming live SSE
// events from GET /v1/turns/{turn_id}/stream.
type DirectATETurnRunner struct {
	Artifacts            ArtifactsClient
	Ate                  AteController
	ArtifactsURL         string
	ArtifactsActorHost   string
	ArtifactsAudience    string
	BrokerActorHost      string
	SessionMeshActorHost string
	SessionMeshAtespaces []string
	// RemoteExec* open factory-bazel-remote, the Bazel session server, to the
	// actors of RemoteExecAtespaces. A zero port means 8080.
	RemoteExecActorHost string
	RemoteExecPort      int32
	RemoteExecAudience  string
	RemoteExecAtespaces []string
	// T3MCPAtespaces are the atespaces whose actors can call T3 Code tools.
	T3MCPAtespaces     []string
	ClusterDomain      string
	ResumeTimeout      time.Duration
	ResumeRetryBackoff time.Duration
	// Threads keeps the CLI session of each thread. NewService sets it.
	Threads ThreadStore
	// CommitWait limits the wait for the commit of a turn after its done event.
	CommitWait time.Duration
	CommitPoll time.Duration
	Logger     *slog.Logger
}

func (r *DirectATETurnRunner) sessionMeshHost() string {
	if h := strings.TrimSpace(r.SessionMeshActorHost); h != "" {
		return h
	}
	return strings.TrimSpace(os.Getenv("T3_ATE_SESSION_MESH_ACTOR_HOST"))
}

func (r *DirectATETurnRunner) sessionMeshEnabledFor(atespace string) bool {
	if r.sessionMeshHost() == "" {
		return false
	}
	sp := strings.TrimSpace(atespace)
	if sp == "" || sp == intsecAtespace || len(r.SessionMeshAtespaces) == 0 {
		return false
	}
	return slices.Contains(r.SessionMeshAtespaces, sp)
}

// remoteExecEnabledFor reports if the actors of an atespace can call
// factory-bazel-remote. No configuration opens it for INTSEC or the evaluator.
func (r *DirectATETurnRunner) remoteExecEnabledFor(atespace string) bool {
	if strings.TrimSpace(r.RemoteExecActorHost) == "" || strings.TrimSpace(r.RemoteExecAudience) == "" {
		return false
	}
	sp := strings.TrimSpace(atespace)
	return sp != "" && !remoteExecForbidden(sp) && slices.Contains(r.RemoteExecAtespaces, sp)
}

func (r *DirectATETurnRunner) logger() *slog.Logger {
	if r.Logger != nil {
		return r.Logger
	}
	return slog.Default()
}

// t3MCPEnabledFor reports if the actors of an atespace can call T3 Code tools.
func (r *DirectATETurnRunner) t3MCPEnabledFor(atespace string) bool {
	sp := strings.TrimSpace(atespace)
	return sp != "" && sp != intsecAtespace && slices.Contains(r.T3MCPAtespaces, sp)
}

func (r *DirectATETurnRunner) sessionMeshURL() string {
	hosts := expandClusterHosts(r.sessionMeshHost(), r.clusterDomain())
	if len(hosts) == 0 {
		return ""
	}
	return "http://" + hosts[0] + ":4000/mcp"
}

func (r *DirectATETurnRunner) artifactsActorHost() string {
	if h := strings.TrimSpace(r.ArtifactsActorHost); h != "" {
		return h
	}
	if u, err := url.Parse(strings.TrimSpace(r.ArtifactsURL)); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	if hc, ok := r.Artifacts.(*HTTPArtifactsClient); ok && hc != nil {
		if u, err := url.Parse(strings.TrimSpace(hc.BaseURL)); err == nil && u.Hostname() != "" {
			return u.Hostname()
		}
	}
	return ""
}

func (r *DirectATETurnRunner) brokerActorHost() string {
	if h := strings.TrimSpace(r.BrokerActorHost); h != "" {
		return h
	}
	if h := strings.TrimSpace(os.Getenv("T3_ATE_BROKER_ACTOR_HOST")); h != "" {
		return h
	}
	parts := strings.Split(strings.TrimSuffix(r.artifactsActorHost(), "."), ".")
	if len(parts) >= 3 && parts[2] == "svc" && parts[1] != "" {
		return "factory-broker." + parts[1] + ".svc"
	}
	return ""
}

func (r *DirectATETurnRunner) clusterDomain() string {
	if d := strings.Trim(strings.TrimSpace(r.ClusterDomain), "."); d != "" {
		return d
	}
	if d := strings.Trim(strings.TrimSpace(os.Getenv("CLUSTER_DOMAIN")), "."); d != "" {
		return d
	}
	if raw, err := os.ReadFile("/etc/resolv.conf"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 2 || fields[0] != "search" {
				continue
			}
			for _, dom := range fields[1:] {
				dom = strings.Trim(dom, ".")
				if idx := strings.Index(dom, "svc."); idx == 0 && len(dom) > 4 {
					return dom[4:]
				}
				if idx := strings.Index(dom, ".svc."); idx >= 0 && len(dom) > idx+5 {
					return dom[idx+5:]
				}
			}
		}
	}
	return "cluster.local"
}

func expandClusterHosts(host, clusterDomain string) []string {
	h := strings.TrimSuffix(strings.TrimSpace(host), ".")
	if h == "" {
		return nil
	}
	if strings.HasSuffix(h, ".svc") && clusterDomain != "" {
		return []string{h + "." + clusterDomain, h}
	}
	return []string{h}
}

func (r *DirectATETurnRunner) buildEgressRules(atespace string) []protocol.ActorEgressRuleSpec {
	domain := r.clusterDomain()
	aud := strings.TrimSpace(r.ArtifactsAudience)
	if aud == "" {
		aud = defaultArtifactsAudience
	}
	var rules []protocol.ActorEgressRuleSpec
	if artHosts := expandClusterHosts(r.artifactsActorHost(), domain); len(artHosts) > 0 {
		rules = append(rules, protocol.ActorEgressRuleSpec{
			Hostnames: artHosts,
			Ports:     []int32{8080},
			ReplaceHeaders: []protocol.ActorJWTHeaderSpec{
				{
					Header:            "Authorization",
					Prefix:            "Bearer ",
					Audiences:         []string{aud},
					ExpirationSeconds: 900,
				},
			},
		})
	}
	if brokerHosts := expandClusterHosts(r.brokerActorHost(), domain); len(brokerHosts) > 0 {
		rules = append(rules, protocol.ActorEgressRuleSpec{
			Hostnames: brokerHosts,
			Ports:     []int32{80, 8080},
			ReplaceHeaders: []protocol.ActorJWTHeaderSpec{
				{
					Header:            "Authorization",
					Prefix:            "Bearer ",
					Audiences:         []string{defaultBrokerAudience},
					ExpirationSeconds: 900,
				},
				{
					Header:            "x-api-key",
					Prefix:            "",
					Audiences:         []string{defaultBrokerAudience},
					ExpirationSeconds: 900,
				},
			},
		})
	}
	if r.sessionMeshEnabledFor(atespace) {
		if meshHosts := expandClusterHosts(r.sessionMeshHost(), domain); len(meshHosts) > 0 {
			rules = append(rules, protocol.ActorEgressRuleSpec{
				Hostnames: meshHosts,
				Ports:     []int32{4000},
				ReplaceHeaders: []protocol.ActorJWTHeaderSpec{
					{
						Header:            "x-mesh-authorization",
						Prefix:            "Bearer ",
						Audiences:         []string{"session-mesh"},
						ExpirationSeconds: 900,
					},
				},
			})
		}
	}
	// The session server verifies this JWT: its sub owns the session, and its
	// atespace sets the permissions.
	if r.remoteExecEnabledFor(atespace) {
		port := r.RemoteExecPort
		if port <= 0 {
			port = defaultRemoteExecPort
		}
		rules = append(rules, protocol.ActorEgressRuleSpec{
			Hostnames: expandClusterHosts(r.RemoteExecActorHost, domain),
			Ports:     []int32{port},
			ReplaceHeaders: []protocol.ActorJWTHeaderSpec{
				{
					Header:            "Authorization",
					Prefix:            "Bearer ",
					Audiences:         []string{strings.TrimSpace(r.RemoteExecAudience)},
					ExpirationSeconds: 900,
				},
			},
		})
	}
	return rules
}

func (r *DirectATETurnRunner) resumeActorWithRetry(ctx context.Context, atespace, actorName string) error {
	maxWait := r.ResumeTimeout
	if maxWait <= 0 {
		maxWait = defaultResumeColdStartMax
	}
	backoff := r.ResumeRetryBackoff
	if backoff <= 0 {
		backoff = defaultResumeRetryBackoff
	}
	maxBackoff := 5 * time.Second
	if backoff > maxBackoff {
		maxBackoff = backoff
	}
	deadline := time.Now().Add(maxWait)
	for attempt := 1; ; attempt++ {
		_, err := r.Ate.ResumeActor(ctx, atespace, actorName)
		if err == nil {
			return nil
		}
		retryable := errors.Is(err, ate.ErrUnavailable) || errors.Is(err, ErrUnavailable)
		if !retryable || !time.Now().Before(deadline) {
			return fmt.Errorf("%w: resume actor %s/%s: %v", ErrUnavailable, atespace, actorName, err)
		}
		if r.Logger != nil {
			r.Logger.Info("waiting for scale-to-zero Systrap worker before resuming actor",
				"atespace", atespace, "actor", actorName, "attempt", attempt)
		}
		wait := backoff
		if rem := time.Until(deadline); wait > rem {
			wait = rem
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		if backoff < maxBackoff {
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
		}
	}
}

func (r *DirectATETurnRunner) deleteActorBestEffort(atespace, actorName, actorUID string) {
	if r.Ate == nil {
		return
	}
	delCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := r.Ate.DeleteActor(delCtx, atespace, actorName, actorUID); err != nil && r.Logger != nil {
		r.Logger.Warn("failed to delete direct-ATE actor after turn", "atespace", atespace, "actor", actorName, "error", err)
	}
}

// saveResumeState waits until turn-agent committed the turn, and saves its CLI
// session on the thread. The caller must not revoke the grant or delete the
// actor before it returns, because the upload runs after the done event. A turn
// that saves no session clears the one before it. Otherwise the next turn would
// continue from before this turn, and the user would not know.
func (r *DirectATETurnRunner) saveResumeState(ctx context.Context, thread *ThreadRecord, turnID string) {
	if r.Threads == nil {
		return
	}
	logger := r.logger().With("sessionId", thread.ID, "turnId", turnID)
	wait, poll := r.CommitWait, r.CommitPoll
	if wait <= 0 {
		wait = defaultCommitWait
	}
	if poll <= 0 {
		poll = defaultCommitPoll
	}
	// t3-ate-acp closes its request at the done event, so ctx is no longer valid
	// here. A cancel of the turn revokes the grant, and that ends the wait.
	base := context.WithoutCancel(ctx)
	ctx, cancel := context.WithTimeout(base, wait)
	defer cancel()
	save := func(cliSessionID string, inputs []InputRef) {
		saveCtx, cancel := context.WithTimeout(base, 5*time.Second)
		defer cancel()
		if _, err := r.Threads.SetResumeState(saveCtx, thread.ID, thread.ActiveTurnID, cliSessionID, inputs); err != nil {
			logger.Warn("failed to save the CLI session of the turn", "error", err)
		}
	}
	for {
		turn, err := r.Artifacts.GetTurn(ctx, turnID)
		switch {
		case err == nil && turn.Committed:
			cliSessionID, inputs := turn.resumeState()
			if cliSessionID == "" {
				logger.Warn("turn archived no CLI session, so the next turn starts a new one")
			}
			save(cliSessionID, inputs)
			return
		case err == nil && turn.ended():
			logger.Warn("turn ended without a commit, so the next turn starts a new CLI session", "outcome", turn.result())
			save("", nil)
			return
		case isNotFound(err):
			logger.Warn("turn has no grant, so the next turn starts a new CLI session", "error", err)
			save("", nil)
			return
		}
		select {
		case <-ctx.Done():
			logger.Warn("turn did not commit in time, so the next turn starts a new CLI session", "wait", wait, "error", err)
			save("", nil)
			return
		case <-time.After(poll):
		}
	}
}

// dropRepeatedText leaves out a text event that repeats the last one. The CLI
// repeats its last message as the result of the turn, and an actor from an older
// seed sends both.
func dropRepeatedText(emit func(protocol.TurnEvent) error) func(protocol.TurnEvent) error {
	last := ""
	return func(ev protocol.TurnEvent) error {
		switch ev.Type {
		case protocol.EventText:
			if ev.Text != "" && ev.Text == last {
				return nil
			}
			last = ev.Text
		case protocol.EventToolCall:
			last = "" // the agent said the same thing again after more work
		}
		return emit(ev)
	}
}

// dropMCPRequests leaves out the MCP calls of the actor. Only the client that
// started the turn answers them, never one that watches it.
func dropMCPRequests(emit func(protocol.TurnEvent) error) func(protocol.TurnEvent) error {
	return func(ev protocol.TurnEvent) error {
		if ev.Type == protocol.EventMCPRequest {
			return nil
		}
		return emit(ev)
	}
}

func (r *DirectATETurnRunner) RunTurn(
	ctx context.Context,
	thread *ThreadRecord,
	agent protocol.AgentDescriptor,
	req protocol.TurnRequest,
	emit func(protocol.TurnEvent) error,
) (string, string, error) {
	if r.Artifacts == nil {
		return "", "", fmt.Errorf("%w: factory-artifacts client not configured", ErrUnavailable)
	}
	turnID := strings.TrimSpace(req.MessageID)
	if turnID == "" {
		turnID = "turn-" + uuid.NewString()
	}
	if err := protocol.ValidateSessionID(turnID); err != nil {
		turnID = "turn-" + uuid.NewString()
	}

	if err := emit(protocol.TurnEvent{
		Type:   protocol.EventPhase,
		TaskID: turnID,
		Phase:  "reserving_grant",
		Detail: fmt.Sprintf("pool %s/%s (%s)", agent.PoolNamespace, agent.Pool, agent.PoolClass),
	}); err != nil {
		return turnID, "", err
	}

	assignment := &TurnAssignmentSpec{
		CLI:         agent.Harness,
		Model:       agent.Model,
		Prompt:      req.Text,
		SessionID:   thread.ID,
		Interactive: true,
		T3MCP:       req.T3MCP && r.t3MCPEnabledFor(agent.Atespace),
	}
	if r.sessionMeshEnabledFor(agent.Atespace) {
		if meshURL := r.sessionMeshURL(); meshURL != "" {
			assignment.Env = map[string]string{"SESSION_MESH_URL": meshURL}
		}
	}
	var inputs []InputRef
	if thread.CLISessionID != "" && len(thread.ResumeInputs) > 0 {
		assignment.Resume, assignment.SessionID = true, thread.CLISessionID
		inputs = thread.ResumeInputs
	}

	grant := ReserveGrantRequest{
		TurnID:         turnID,
		WorkflowID:     thread.ID,
		TurnSeq:        int(thread.TurnGeneration),
		Atespace:       agent.Atespace,
		PoolNamespace:  agent.PoolNamespace,
		PoolName:       agent.Pool,
		ActorName:      thread.ActorName,
		Generation:     thread.TurnGeneration,
		Role:           agent.Name,
		ModelAllowlist: []string{agent.Model},
		InputKeys:      inputs,
		Assignment:     assignment,
	}
	_, err := r.Artifacts.ReserveGrant(ctx, grant)
	if assignment.T3MCP && errors.Is(err, ErrInvalidInput) {
		// factory-artifacts from before the T3 Code tools refuses an assignment
		// with a field that it does not know. The turn runs without the tools.
		r.logger().Warn("factory-artifacts refused the grant, so the turn tries again without T3 Code tools", "turnId", turnID, "error", err)
		without := *assignment
		without.T3MCP = false
		grant.Assignment = &without
		_, err = r.Artifacts.ReserveGrant(ctx, grant)
	}
	if err != nil {
		return turnID, "", err
	}

	var sawDone bool
	defer func() {
		revokeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		reason := "completed"
		if ctx.Err() != nil && !sawDone {
			reason = "cancelled"
		}
		if rerr := r.Artifacts.RevokeGrant(revokeCtx, turnID, reason); rerr != nil && r.Logger != nil {
			r.Logger.Warn("failed to revoke turn grant", "turnId", turnID, "error", rerr)
		}
	}()

	if r.Ate != nil {
		if err := emit(protocol.TurnEvent{
			Type:   protocol.EventPhase,
			TaskID: turnID,
			Phase:  "starting_actor",
			Detail: fmt.Sprintf("actor %s/%s", agent.Atespace, thread.ActorName),
		}); err != nil {
			return turnID, "", err
		}
		templateName := strings.TrimSpace(agent.ActorTemplate)
		if templateName == "" {
			templateName = strings.TrimSpace(agent.Pool)
		}
		if templateName == "" {
			templateName = strings.TrimSpace(agent.Name)
		}
		actor, err := r.Ate.CreateActor(ctx, agent.Atespace, thread.ActorName, agent.Atespace, templateName)
		if err != nil {
			return turnID, "", fmt.Errorf("%w: create actor %s/%s: %v", ErrUnavailable, agent.Atespace, thread.ActorName, err)
		}
		actorUID := strings.TrimSpace(actor.UID)
		if actorUID == "" {
			return turnID, "", fmt.Errorf("%w: create actor %s/%s returned empty uid", ErrUnavailable, agent.Atespace, thread.ActorName)
		}
		defer r.deleteActorBestEffort(agent.Atespace, thread.ActorName, actorUID)

		if rules := r.buildEgressRules(agent.Atespace); len(rules) > 0 {
			if err := r.Ate.CreateActorEgressPolicy(ctx, agent.Atespace, thread.ActorName, rules); err != nil {
				return turnID, "", fmt.Errorf("%w: create actor egress policy %s/%s: %v", ErrUnavailable, agent.Atespace, thread.ActorName, err)
			}
		}
		if err := r.Artifacts.ActivateGrant(ctx, turnID, thread.ActorName, actorUID); err != nil {
			return turnID, "", err
		}
		if err := r.resumeActorWithRetry(ctx, agent.Atespace, thread.ActorName); err != nil {
			return turnID, "", err
		}
	}

	if err := emit(protocol.TurnEvent{
		Type:   protocol.EventStarted,
		TaskID: turnID,
		Phase:  "streaming",
	}); err != nil {
		return turnID, "", err
	}

	var assistantText strings.Builder
	streamErr := r.Artifacts.StreamTurn(ctx, turnID, 0, dropRepeatedText(func(ev protocol.TurnEvent) error {
		if ev.TaskID == "" {
			ev.TaskID = turnID
		}
		if ev.Type == protocol.EventText {
			assistantText.WriteString(ev.Text)
		}
		if ev.Type == protocol.EventDone {
			sawDone = true
		}
		return emit(ev)
	}))
	if sawDone {
		r.saveResumeState(ctx, thread, turnID)
	}
	if streamErr != nil {
		return turnID, assistantText.String(), streamErr
	}
	if !sawDone {
		return turnID, assistantText.String(), fmt.Errorf("%w: artifacts SSE stream ended before done event", ErrUnavailable)
	}
	return turnID, assistantText.String(), nil
}

func (r *DirectATETurnRunner) WatchTurn(
	ctx context.Context,
	thread *ThreadRecord,
	_ protocol.AgentDescriptor,
	emit func(protocol.TurnEvent) error,
) error {
	if r.Artifacts == nil {
		return fmt.Errorf("%w: factory-artifacts client not configured", ErrUnavailable)
	}
	if thread.ActiveTurnID == "" {
		return ErrNoActiveTurn
	}
	if err := emit(protocol.TurnEvent{
		Type:   protocol.EventStarted,
		TaskID: thread.ActiveTurnID,
		Phase:  "watching",
	}); err != nil {
		return err
	}
	return r.Artifacts.StreamTurn(ctx, thread.ActiveTurnID, 0, dropMCPRequests(dropRepeatedText(emit)))
}

func (r *DirectATETurnRunner) CancelTurn(ctx context.Context, _ *ThreadRecord, _ protocol.AgentDescriptor, turnID string) error {
	if r.Artifacts == nil || turnID == "" {
		return nil
	}
	return r.Artifacts.RevokeGrant(ctx, turnID, "cancelled")
}

// Service implements the core t3-ate-bridge domain operations over the
// authorized direct-ATE agent registry, factory-artifacts SSE, Agent Substrate
// control API, and Factory v2 Temporal server.
type Service struct {
	Mesh      *MeshClient
	cfg       Config
	agents    map[string]protocol.AgentDescriptor
	threads   ThreadStore
	runner    TurnRunner
	artifacts ArtifactsClient // nil if the runner has none
	ate       AteController
	temporal  TemporalController
	logger    *slog.Logger

	mu    sync.Mutex
	turns map[string][]*turnSlot // by session ID: the turn that runs, then those that wait

	groups factoryGroups
}

// turnSlot is the place of one turn in the queue of its thread.
type turnSlot struct {
	turnID    string
	cancel    context.CancelFunc
	ready     chan struct{} // closed when the turn can run
	finishing bool          // the turn sent its done event, and the runner saves its CLI session
}

// NewService constructs a validated Service. ateCtl and temporalCtl may be nil
// when running without those optional control-plane connections.
func NewService(
	cfg Config,
	threads ThreadStore,
	runner TurnRunner,
	ateCtl AteController,
	temporalCtl TemporalController,
	logger *slog.Logger,
) (*Service, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	if threads == nil {
		threads = NewMemoryThreadStore()
	}
	if runner == nil {
		return nil, fmt.Errorf("bridge: turn runner is required")
	}
	if logger == nil {
		logger = slog.Default()
	}

	agentMap := make(map[string]protocol.AgentDescriptor, len(cfg.Agents))
	agentsCopy := cloneAgentDescriptors(cfg.Agents)
	direct, _ := runner.(*DirectATETurnRunner)
	for i := range agentsCopy {
		// The runner decides this, not the config file.
		agentsCopy[i].T3MCP = direct != nil && direct.t3MCPEnabledFor(agentsCopy[i].Atespace)
	}
	for _, a := range agentsCopy {
		agentMap[a.ID] = a
	}

	monCopy := make([]string, len(cfg.MonitorAtespaces))
	copy(monCopy, cfg.MonitorAtespaces)

	var artifacts ArtifactsClient
	if direct != nil {
		artifacts = direct.Artifacts
		if direct.Threads == nil {
			direct.Threads = threads
		}
	}

	return &Service{
		cfg: Config{
			DefaultAgentID:    cfg.DefaultAgentID,
			TemporalNamespace: cfg.TemporalNamespace,
			Agents:            agentsCopy,
			MonitorAtespaces:  monCopy,
		},
		agents:    agentMap,
		threads:   threads,
		runner:    runner,
		artifacts: artifacts,
		ate:       ateCtl,
		temporal:  temporalCtl,
		logger:    logger,
		turns:     make(map[string][]*turnSlot),
	}, nil
}

// Agents returns the authorized direct-ATE / Temporal agent registry.
func (s *Service) Agents() protocol.AgentsResponse {
	return s.AgentsWithContext(context.Background())
}

// AgentsWithContext returns the authorized direct-ATE / Temporal agent registry.
func (s *Service) AgentsWithContext(_ context.Context) protocol.AgentsResponse {
	return protocol.AgentsResponse{
		DefaultAgentID: s.cfg.DefaultAgentID,
		Agents:         cloneAgentDescriptors(s.cfg.Agents),
	}
}

// ListThreads lists non-deleted bridge threads sorted newest-first by CreatedAt.
func (s *Service) ListThreads(ctx context.Context, agentFilter string) (protocol.ThreadsResponse, error) {
	return s.ListThreadsWithOptions(ctx, agentFilter, false)
}

// ListThreadsWithOptions lists bridge threads filtered by optional agentFilter.
func (s *Service) ListThreadsWithOptions(ctx context.Context, agentFilter string, _ bool) (protocol.ThreadsResponse, error) {
	filter := strings.TrimSpace(agentFilter)
	if filter != "" {
		if _, ok := s.agents[filter]; !ok {
			return protocol.ThreadsResponse{}, fmt.Errorf("%w: %s", ErrAgentNotAllowed, filter)
		}
	}
	records, err := s.threads.ListThreads(ctx, filter)
	if err != nil {
		return protocol.ThreadsResponse{}, err
	}
	threads := make([]protocol.ThreadSummary, 0, len(records))
	for _, rec := range records {
		if rec == nil || rec.Gone() {
			continue
		}
		if _, ok := s.agents[rec.AgentID]; !ok {
			continue
		}
		threads = append(threads, threadSummary(rec))
	}
	sort.SliceStable(threads, func(i, j int) bool {
		if !threads[i].CreatedAt.Equal(threads[j].CreatedAt) {
			return threads[i].CreatedAt.After(threads[j].CreatedAt)
		}
		return threads[i].SessionID > threads[j].SessionID
	})
	return protocol.ThreadsResponse{Threads: threads}, nil
}

// CreateThread creates a new direct-ATE thread for an authorized agent.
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
	rec, err := s.threads.CreateThread(ctx, agent, reqID, strings.TrimSpace(req.Title))
	if err != nil {
		return protocol.ThreadDetail{}, fmt.Errorf("bridge: create thread: %w", err)
	}
	return s.enrichThread(ctx, rec, agent), nil
}

// GetThread returns one thread's detail enriched with Agent Substrate metadata.
func (s *Service) GetThread(ctx context.Context, sessionID string) (protocol.ThreadDetail, error) {
	rec, agent, err := s.getAllowedSession(ctx, sessionID)
	if err != nil {
		return protocol.ThreadDetail{}, err
	}
	return s.enrichThread(ctx, rec, agent), nil
}

// GetHistory returns chronological message history for a direct-ATE thread.
func (s *Service) GetHistory(ctx context.Context, sessionID string) (protocol.HistoryResponse, error) {
	rec, _, err := s.getAllowedSession(ctx, sessionID)
	if err != nil {
		return protocol.HistoryResponse{}, err
	}
	msgs, err := s.threads.GetHistory(ctx, rec.ID)
	if err != nil {
		return protocol.HistoryResponse{}, err
	}
	if msgs == nil {
		msgs = []protocol.HistoryMessage{}
	}
	return protocol.HistoryResponse{
		SessionID: rec.ID,
		Messages:  msgs,
	}, nil
}

type preparedTurn struct {
	thread          *ThreadRecord
	agent           protocol.AgentDescriptor
	req             protocol.TurnRequest
	interruptActive bool
}

func (s *Service) prepareTurn(ctx context.Context, sessionID string, req protocol.TurnRequest) (*preparedTurn, error) {
	rec, agent, err := s.getAllowedSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if rec.Gone() {
		return nil, fmt.Errorf("%w: session %s", ErrSessionGone, rec.ID)
	}
	if req.Text == "" && len(req.Images) == 0 {
		return nil, fmt.Errorf("%w: turn request requires text or images", ErrInvalidInput)
	}
	// The runner uses this ID as the turn ID, so it must be valid here already.
	if req.MessageID = strings.TrimSpace(req.MessageID); protocol.ValidateSessionID(req.MessageID) != nil {
		req.MessageID = "turn-" + uuid.NewString()
	}
	return &preparedTurn{
		thread:          rec,
		agent:           agent,
		req:             req,
		interruptActive: req.InterruptActive,
	}, nil
}

// RunTurn executes a direct-ATE turn and streams incremental SSE events to emit.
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
	agent := p.agent
	turnID := p.req.MessageID
	turnCtx, cancel := context.WithCancel(ctx)
	slot := s.enterTurn(p.thread.ID, turnID, cancel)
	defer func() {
		cancel()
		s.leaveTurn(p.thread.ID, slot)
	}()
	waitErr := s.waitForTurn(turnCtx, p, slot, emit)
	// The thread can have changed during the wait. A delete also ends the wait.
	rec, err := s.threads.GetThread(context.WithoutCancel(ctx), p.thread.ID)
	switch {
	case err != nil:
		return err
	case rec.Gone():
		return fmt.Errorf("%w: session %s", ErrSessionGone, rec.ID)
	case waitErr != nil:
		return waitErr
	}

	if rec.Crashed() {
		if err := emit(protocol.TurnEvent{
			Type:   protocol.EventPhase,
			Phase:  "reverting_crashed_session",
			Detail: rec.FailureMsg,
		}); err != nil {
			return err
		}
		if s.ate != nil {
			if _, aerr := s.ate.RevertActor(ctx, agent.Atespace, rec.ActorName); aerr != nil && !errors.Is(aerr, ErrNotFound) {
				s.logger.Warn("ate actor revert failed during crashed turn recovery", "sessionId", rec.ID, "error", aerr)
			}
		}
		reverted, rerr := s.threads.RevertThread(ctx, rec.ID)
		if rerr != nil {
			return fmt.Errorf("bridge: revert crashed session %s: %w", rec.ID, rerr)
		}
		rec = reverted
	}

	started, err := s.threads.SetActiveTurn(ctx, rec.ID, turnID, "WORKING")
	if err != nil {
		return fmt.Errorf("bridge: start turn %s: %w", turnID, err)
	}
	defer func() {
		if err := s.threads.ClearActiveTurn(context.WithoutCancel(ctx), rec.ID, turnID); err != nil {
			s.logger.Warn("failed to clear the active turn", "sessionId", rec.ID, "turnId", turnID, "error", err)
		}
	}()
	rec = started

	nowTS := time.Now().UTC().Format(time.RFC3339)
	if p.req.Text != "" {
		_ = s.threads.AppendHistory(ctx, rec.ID, protocol.HistoryMessage{
			Role:      "user",
			Text:      p.req.Text,
			TaskID:    turnID,
			Timestamp: nowTS,
		})
	}

	actualTurnID, assistantText, err := s.runner.RunTurn(turnCtx, rec, agent, p.req, func(ev protocol.TurnEvent) error {
		if ev.Type == protocol.EventDone {
			s.setFinishing(slot)
		}
		return emit(ev)
	})
	if err != nil {
		return err
	}
	if strings.TrimSpace(assistantText) != "" {
		_ = s.threads.AppendHistory(ctx, rec.ID, protocol.HistoryMessage{
			Role:      "assistant",
			Text:      assistantText,
			TaskID:    actualTurnID,
			Timestamp: time.Now().UTC().Format(time.RFC3339),
		})
	}
	return nil
}

// waitForTurn waits until the turns of the thread before this one are over, so
// that a thread has one actor at a time. A turn that interrupts cancels them. It
// does not cancel one that is past its done event, because the client sends its
// next prompt then, while the runner still saves the CLI session for this turn.
func (s *Service) waitForTurn(ctx context.Context, p *preparedTurn, slot *turnSlot, emit func(protocol.TurnEvent) error) error {
	before, finishing := s.turnsBefore(p.thread.ID, slot)
	if len(before) > 0 {
		ev := protocol.TurnEvent{Type: protocol.EventPhase, TaskID: before[0].turnID, Phase: "waiting_for_active_turn"}
		switch {
		case finishing:
			ev = protocol.TurnEvent{Type: protocol.EventPhase, Phase: "saving_last_turn", Detail: "waiting for the agent session of the last turn"}
		case p.interruptActive:
			ev.Phase = "cancelling_active_turn"
		}
		if err := emit(ev); err != nil {
			return err
		}
	}
	if p.interruptActive {
		for i, other := range before {
			if i == 0 && finishing {
				continue
			}
			other.cancel()
			if i > 0 {
				continue // it has no grant yet
			}
			if err := s.runner.CancelTurn(ctx, p.thread, p.agent, other.turnID); err != nil {
				s.logger.Warn("turn runner cancel returned error", "sessionId", p.thread.ID, "turnId", other.turnID, "error", err)
			}
		}
	}
	select {
	case <-slot.ready:
		return ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

type preparedWatch struct {
	thread *ThreadRecord
	agent  protocol.AgentDescriptor
}

func (s *Service) prepareWatch(ctx context.Context, sessionID string) (*preparedWatch, error) {
	rec, agent, err := s.getAllowedSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if rec.Gone() {
		return nil, fmt.Errorf("%w: session %s", ErrSessionGone, rec.ID)
	}
	if rec.ActiveTurnID == "" {
		if active := s.runningTurn(rec.ID); active != "" {
			rec.ActiveTurnID = active
		}
	}
	if rec.ActiveTurnID == "" {
		return nil, ErrNoActiveTurn
	}
	return &preparedWatch{thread: rec, agent: agent}, nil
}

// WatchThread attaches read-only to a thread's active turn SSE stream on factory-artifacts.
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
	return s.runner.WatchTurn(ctx, p.thread, p.agent, emit)
}

// CancelTurn cancels an in-flight turn on sessionID and revokes its grant.
func (s *Service) CancelTurn(ctx context.Context, sessionID, taskID string) (protocol.ActionResponse, error) {
	rec, agent, err := s.getAllowedSession(ctx, sessionID)
	if err != nil {
		return protocol.ActionResponse{}, err
	}
	targetTurn := strings.TrimSpace(taskID)
	if targetTurn == "" {
		targetTurn = s.runningTurn(rec.ID)
	}
	if targetTurn == "" {
		targetTurn = rec.ActiveTurnID
	}
	if targetTurn == "" {
		return protocol.ActionResponse{}, ErrNoActiveTurn
	}
	s.cancelTurns(rec.ID, targetTurn)
	if err := s.runner.CancelTurn(ctx, rec, agent, targetTurn); err != nil {
		s.logger.Warn("turn runner cancel returned error", "sessionId", rec.ID, "turnId", targetTurn, "error", err)
	}
	return protocol.ActionResponse{
		SessionID: rec.ID,
		Message:   fmt.Sprintf("cancelled turn %s", targetTurn),
	}, nil
}

// RespondMCP answers an MCP call of the actor that runs the active turn of
// sessionID.
func (s *Service) RespondMCP(ctx context.Context, sessionID, turnID, callID string, resp protocol.MCPCallResponse) error {
	rec, _, err := s.getAllowedSession(ctx, sessionID)
	if err != nil {
		return err
	}
	for _, id := range []string{turnID, callID} {
		if err := protocol.ValidateSessionID(id); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidInput, err)
		}
	}
	if (len(resp.Result) == 0) == (resp.Error == nil) {
		return fmt.Errorf("%w: an mcp response has a result or an error", ErrInvalidInput)
	}
	if s.runningTurn(rec.ID) != turnID {
		return fmt.Errorf("%w: turn %s is not active", ErrNoActiveTurn, turnID)
	}
	if s.artifacts == nil {
		return fmt.Errorf("%w: factory-artifacts client not configured", ErrUnavailable)
	}
	return s.artifacts.RespondMCP(ctx, turnID, callID, resp)
}

// SuspendThread suspends the Substrate actor backing sessionID.
func (s *Service) SuspendThread(ctx context.Context, sessionID, mode string) (protocol.ActionResponse, error) {
	rec, agent, err := s.getAllowedSession(ctx, sessionID)
	if err != nil {
		return protocol.ActionResponse{}, err
	}
	if s.ate == nil {
		return protocol.ActionResponse{}, ErrAteUnavailable
	}
	if mode == "" {
		mode = protocol.SuspendAsync
	}
	if mode != protocol.SuspendAsync && mode != protocol.SuspendSync {
		return protocol.ActionResponse{}, fmt.Errorf("%w: invalid suspend mode %q", ErrInvalidInput, mode)
	}
	actor, err := s.ate.SuspendActor(ctx, agent.Atespace, rec.ActorName, mode)
	if err != nil {
		return protocol.ActionResponse{}, err
	}
	return protocol.ActionResponse{
		SessionID: rec.ID,
		Actor:     actor,
		Message:   fmt.Sprintf("suspended actor %s/%s (%s)", agent.Atespace, rec.ActorName, mode),
	}, nil
}

// RevertThread recovers a crashed thread and its backing Substrate actor.
func (s *Service) RevertThread(ctx context.Context, sessionID string) (protocol.ActionResponse, error) {
	rec, agent, err := s.getAllowedSession(ctx, sessionID)
	if err != nil {
		return protocol.ActionResponse{}, err
	}
	var actor *protocol.ActorInfo
	if s.ate != nil {
		a, aerr := s.ate.RevertActor(ctx, agent.Atespace, rec.ActorName)
		if aerr != nil {
			s.logger.Warn("ate revert actor failed", "sessionId", rec.ID, "error", aerr)
		} else {
			actor = a
		}
	}
	if _, err := s.threads.RevertThread(ctx, rec.ID); err != nil {
		return protocol.ActionResponse{}, err
	}
	return protocol.ActionResponse{
		SessionID: rec.ID,
		Actor:     actor,
		Message:   fmt.Sprintf("reverted session %s", rec.ID),
	}, nil
}

// DeleteThread marks a thread deleted and cancels/revokes any active turn.
func (s *Service) DeleteThread(ctx context.Context, sessionID string, force bool) (protocol.ActionResponse, error) {
	rec, agent, err := s.getAllowedSession(ctx, sessionID)
	if err != nil {
		return protocol.ActionResponse{}, err
	}
	// First the mark, so that a turn that waits for its place cannot start.
	if rec, err = s.threads.DeleteThread(ctx, rec.ID, force); err != nil {
		return protocol.ActionResponse{}, err
	}
	active := s.runningTurn(rec.ID)
	s.cancelTurns(rec.ID, "")
	if active != "" {
		_ = s.runner.CancelTurn(ctx, rec, agent, active)
	}
	if s.ate != nil {
		if derr := s.ate.DeleteActor(ctx, agent.Atespace, rec.ActorName, ""); derr != nil && s.logger != nil {
			s.logger.Warn("delete thread actor cleanup failed", "sessionId", rec.ID, "actor", rec.ActorName, "error", derr)
		}
	}
	return protocol.ActionResponse{
		SessionID: rec.ID,
		Deleted:   true,
		Message:   fmt.Sprintf("deleted session %s", rec.ID),
	}, nil
}

// ListActors lists live Substrate actors across authorized and monitored atespaces.
func (s *Service) ListActors(ctx context.Context, atespaceFilter string) (protocol.ActorsResponse, error) {
	if s.ate == nil {
		return protocol.ActorsResponse{}, ErrAteUnavailable
	}
	var targets []string
	if filter := strings.TrimSpace(atespaceFilter); filter != "" {
		if !s.cfg.AtespaceAllowed(filter) {
			return protocol.ActorsResponse{}, fmt.Errorf("%w: atespace %s", ErrAgentNotAllowed, filter)
		}
		targets = []string{filter}
	} else {
		targets = s.cfg.AllowedAtespaces()
	}

	threads, _ := s.threads.ListThreads(ctx, "")
	actors := make([]protocol.ActorSummary, 0)
	atespaceErrors := make(map[string]string)
	for _, ns := range targets {
		listed, err := s.ate.ListActors(ctx, ns)
		if err != nil {
			atespaceErrors[ns] = sanitizeClientError(err)
			continue
		}
		first := len(actors)
		for _, a := range listed {
			actors = append(actors, summarizeActor(a, threads))
		}
		s.addTurns(ctx, ns, actors[first:])
	}

	s.enrichActors(ctx, actors)
	resp := protocol.ActorsResponse{Actors: actors}
	if len(atespaceErrors) > 0 {
		resp.AtespaceErrors = atespaceErrors
	}
	return resp, nil
}

// summarizeActor names the thread that the actor belongs to.
func summarizeActor(actor protocol.ActorInfo, threads []*ThreadRecord) protocol.ActorSummary {
	sum := protocol.ActorSummary{ActorInfo: actor}
	for _, rec := range threads {
		if rec.ownsActor(actor) {
			sum.AgentID, sum.SessionID, sum.SessionName = rec.AgentID, rec.ID, rec.Name
			sum.Owner, sum.OwnedByBridge, sum.Interactive = bridgeOwnerName, true, true
			break
		}
	}
	return sum
}

// GetActorDetail fetches full actor metadata and egress policy for one actor,
// and names its Factory v2 turn. The actor of a turn can be gone.
func (s *Service) GetActorDetail(ctx context.Context, atespace, name string) (protocol.ActorDetailResponse, error) {
	if s.ate == nil {
		return protocol.ActorDetailResponse{}, ErrAteUnavailable
	}
	if err := validateActorRef(atespace, name); err != nil {
		return protocol.ActorDetailResponse{}, err
	}
	if !s.cfg.AtespaceAllowed(atespace) {
		return protocol.ActorDetailResponse{}, fmt.Errorf("%w: atespace %s", ErrAgentNotAllowed, atespace)
	}
	info, err := s.ate.GetActor(ctx, atespace, name)
	if isNotFound(err) {
		return s.deletedActor(ctx, atespace, name, err)
	}
	if err != nil {
		return protocol.ActorDetailResponse{}, err
	}
	threads, _ := s.threads.ListThreads(ctx, "")
	ep, epErr := s.ate.GetActorEgressPolicy(ctx, atespace, name)
	if epErr != nil {
		ep = &protocol.EgressPolicyInfo{
			Name:      "default",
			Available: false,
			Error:     sanitizeClientError(epErr),
		}
	}
	out := protocol.ActorDetailResponse{
		ActorSummary: summarizeActor(*info, threads),
		EgressPolicy: ep,
	}
	if !out.OwnedByBridge {
		turn, err := s.findTurn(ctx, atespace, name)
		switch {
		case err == nil:
			addTurn(&out.ActorSummary, turn)
		case !isNotFound(err):
			s.logger.Warn("read turn of actor failed", "atespace", atespace, "actor", name, "error", err)
		}
		actors := []protocol.ActorSummary{out.ActorSummary}
		s.enrichActors(ctx, actors)
		out.ActorSummary = actors[0]
	}
	return out, nil
}

// SuspendActorByRef suspends an authorized atespace actor directly.
func (s *Service) SuspendActorByRef(ctx context.Context, atespace, name, mode string) (protocol.ActionResponse, error) {
	if s.ate == nil {
		return protocol.ActionResponse{}, ErrAteUnavailable
	}
	if err := validateActorRef(atespace, name); err != nil {
		return protocol.ActionResponse{}, err
	}
	if !s.cfg.AtespaceAllowed(atespace) {
		return protocol.ActionResponse{}, fmt.Errorf("%w: atespace %s", ErrAgentNotAllowed, atespace)
	}
	if mode == "" {
		mode = protocol.SuspendAsync
	}
	if mode != protocol.SuspendAsync && mode != protocol.SuspendSync {
		return protocol.ActionResponse{}, fmt.Errorf("%w: invalid suspend mode %q", ErrInvalidInput, mode)
	}
	actor, err := s.ate.SuspendActor(ctx, atespace, name, mode)
	if err != nil {
		return protocol.ActionResponse{}, err
	}
	return protocol.ActionResponse{
		Actor:   actor,
		Message: fmt.Sprintf("suspended actor %s/%s (%s)", atespace, name, mode),
	}, nil
}

// RevertActorByRef reverts a crashed actor directly.
func (s *Service) RevertActorByRef(ctx context.Context, atespace, name string) (protocol.ActionResponse, error) {
	if s.ate == nil {
		return protocol.ActionResponse{}, ErrAteUnavailable
	}
	if err := validateActorRef(atespace, name); err != nil {
		return protocol.ActionResponse{}, err
	}
	if !s.cfg.AtespaceAllowed(atespace) {
		return protocol.ActionResponse{}, fmt.Errorf("%w: atespace %s", ErrAgentNotAllowed, atespace)
	}
	actor, err := s.ate.RevertActor(ctx, atespace, name)
	if err != nil {
		return protocol.ActionResponse{}, err
	}
	return protocol.ActionResponse{
		Actor:   actor,
		Message: fmt.Sprintf("reverted actor %s/%s", atespace, name),
	}, nil
}

// DescribeWorkflow inspects a Factory v2 Temporal workflow execution for attach/status.
func (s *Service) DescribeWorkflow(ctx context.Context, workflowID, runID string) (*protocol.WorkflowStatusResponse, error) {
	if s.temporal == nil {
		return nil, ErrTemporalUnavailable
	}
	if _, err := validateWorkflowID(workflowID); err != nil {
		return nil, err
	}
	return s.temporal.DescribeWorkflow(ctx, workflowID, runID)
}

// SteerWorkflow delivers a validated /steer Temporal UpdateWorkflow.
func (s *Service) SteerWorkflow(ctx context.Context, req protocol.WorkflowSteerRequest) (*protocol.WorkflowUpdateResponse, error) {
	if s.temporal == nil {
		return nil, ErrTemporalUnavailable
	}
	req.Operator = operator(ctx, req.Operator)
	if _, _, err := validateSteerRequest(req); err != nil {
		return nil, err
	}
	return s.temporal.SteerWorkflow(ctx, req)
}

// DecideWorkflow delivers a validated /decide Temporal UpdateWorkflow.
func (s *Service) DecideWorkflow(ctx context.Context, req protocol.WorkflowDecideRequest) (*protocol.WorkflowUpdateResponse, error) {
	if s.temporal == nil {
		return nil, ErrTemporalUnavailable
	}
	req.Operator = operator(ctx, req.Operator)
	if _, _, err := validateDecideRequest(req); err != nil {
		return nil, err
	}
	return s.temporal.DecideWorkflow(ctx, req)
}

// operator is the name on a workflow update. The factory authorizes the update
// by this name, so a signed-in user cannot give another one. A caller on the
// Unix socket or with the shared token has no name of its own.
func operator(ctx context.Context, requested string) string {
	if p, _ := PrincipalFromContext(ctx); p.Subject != "" {
		return p.Subject
	}
	if requested = strings.TrimSpace(requested); requested != "" {
		return requested
	}
	return protocol.DefaultOperator
}

// getAllowedSession validates sessionID, loads the thread record, and enforces
// that its bound agent is in the authorized agent registry.
func (s *Service) getAllowedSession(ctx context.Context, sessionID string) (*ThreadRecord, protocol.AgentDescriptor, error) {
	if err := protocol.ValidateSessionID(sessionID); err != nil {
		return nil, protocol.AgentDescriptor{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	rec, err := s.threads.GetThread(ctx, sessionID)
	if err != nil {
		return nil, protocol.AgentDescriptor{}, err
	}
	agent, ok := s.agents[rec.AgentID]
	if !ok {
		return nil, protocol.AgentDescriptor{}, fmt.Errorf("%w: %s", ErrAgentNotAllowed, rec.AgentID)
	}
	return rec, agent, nil
}

func (s *Service) enrichThread(ctx context.Context, rec *ThreadRecord, agent protocol.AgentDescriptor) protocol.ThreadDetail {
	detail := protocol.ThreadDetail{
		ThreadSummary:    threadSummary(rec),
		PreparedRevision: rec.PreparedRevision,
		FailureReason:    rec.FailureReason,
		FailureMsg:       rec.FailureMsg,
		ActiveTaskID:     rec.ActiveTurnID,
		ActiveTaskState:  rec.ActiveTurnState,
	}
	if active := s.runningTurn(rec.ID); active != "" && detail.ActiveTaskID == "" {
		detail.ActiveTaskID = active
		detail.ActiveTaskState = "WORKING"
	}
	if s.ate != nil {
		actor, err := s.ate.GetActor(ctx, agent.Atespace, rec.ActorName)
		if err != nil {
			detail.Actor = &protocol.ActorInfo{
				Atespace:  agent.Atespace,
				Name:      rec.ActorName,
				Available: false,
				Error:     sanitizeClientError(err),
			}
		} else {
			detail.Actor = actor
		}
		ep, err := s.ate.GetActorEgressPolicy(ctx, agent.Atespace, rec.ActorName)
		if err != nil {
			detail.EgressPolicy = &protocol.EgressPolicyInfo{
				Name:      "default",
				Available: false,
				Error:     sanitizeClientError(err),
			}
		} else {
			detail.EgressPolicy = ep
		}
	}
	return detail
}

func threadSummary(rec *ThreadRecord) protocol.ThreadSummary {
	return protocol.ThreadSummary{
		SessionID:    rec.ID,
		ContextID:    rec.ContextID,
		AgentID:      rec.AgentID,
		Name:         rec.Name,
		RuntimeState: rec.State,
		Crashed:      rec.Crashed(),
		CreatedAt:    rec.CreatedAt,
		ActorName:    rec.ActorName,
		Owner:        bridgeOwnerName,
	}
}

// enterTurn puts a turn at the end of the queue of its thread.
func (s *Service) enterTurn(sessionID, turnID string, cancel context.CancelFunc) *turnSlot {
	slot := &turnSlot{turnID: turnID, cancel: cancel, ready: make(chan struct{})}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.turns[sessionID] = append(s.turns[sessionID], slot)
	if len(s.turns[sessionID]) == 1 {
		close(slot.ready)
	}
	return slot
}

// leaveTurn takes a turn out of the queue. The next turn starts if this one ran.
func (s *Service) leaveTurn(sessionID string, slot *turnSlot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	queue := s.turns[sessionID]
	i := slices.Index(queue, slot)
	queue = slices.Delete(queue, i, i+1)
	if len(queue) == 0 {
		delete(s.turns, sessionID)
		return
	}
	s.turns[sessionID] = queue
	if i == 0 {
		close(queue[0].ready)
	}
}

// turnsBefore returns the turns in front of slot. The first one runs, and
// finishing says that it is past its done event.
func (s *Service) turnsBefore(sessionID string, slot *turnSlot) (before []*turnSlot, finishing bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	queue := s.turns[sessionID]
	before = slices.Clone(queue[:slices.Index(queue, slot)])
	return before, len(before) > 0 && before[0].finishing
}

// runningTurn returns the turn ID of the first turn in the queue, or "".
func (s *Service) runningTurn(sessionID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if queue := s.turns[sessionID]; len(queue) > 0 {
		return queue[0].turnID
	}
	return ""
}

func (s *Service) setFinishing(slot *turnSlot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	slot.finishing = true
}

// cancelTurns ends the turn with this ID, or all turns of the thread for "".
func (s *Service) cancelTurns(sessionID, turnID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, slot := range s.turns[sessionID] {
		if turnID == "" || slot.turnID == turnID {
			slot.cancel() // it only closes channels, so it can run under the lock
		}
	}
}

func validateActorRef(atespace, name string) error {
	if err := protocol.ValidateSessionID(atespace); err != nil {
		return fmt.Errorf("%w: invalid atespace %q", ErrInvalidInput, atespace)
	}
	if err := protocol.ValidateSessionID(name); err != nil {
		return fmt.Errorf("%w: invalid actor name %q", ErrInvalidInput, name)
	}
	return nil
}

func cloneAgentDescriptors(in []protocol.AgentDescriptor) []protocol.AgentDescriptor {
	if len(in) == 0 {
		return []protocol.AgentDescriptor{}
	}
	out := make([]protocol.AgentDescriptor, len(in))
	for i, a := range in {
		cp := a
		if len(a.RepoPatterns) > 0 {
			cp.RepoPatterns = append([]string(nil), a.RepoPatterns...)
		}
		out[i] = cp
	}
	return out
}
