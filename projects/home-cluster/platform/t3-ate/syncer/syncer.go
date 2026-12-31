package syncer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/acp"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// Config controls which bridge threads and factory Substrate actors are
// automatically imported and kept in sync inside one or more T3 Code projects.
type Config struct {
	Bridge                 acp.BridgeClient
	Importer               T3Importer
	ProjectID              string
	ProjectRoutes          []ProjectRoute
	DisableFeatureGrouping bool
	GroupRoutes            []GroupRoute
	DefaultGroup           *ThreadGroup
	InstanceID             string
	Atespace               string

	IncludeOwnThreads bool
	IncludeCrashed    bool
	IncludeSuspended  int
	SyncTitles        bool
	SyncSettled       bool
	// SmartTitles inspects kagent session prompts (cached per sessionId) to
	// derive concise "<emoji> HOME-1963 - <Title>" titles and attach native PR,
	// issue, model, and tag metadata when the importer implements T3ThreadEnricher.
	SmartTitles bool
	// LiveHistorySync incrementally refreshes run-less imported threads via
	// server.importAcpRegistrySession(refresh: true) whenever new kagent messages
	// land on active or newly completed actors.
	LiveHistorySync bool
	// StatePath is the file that keeps the record of each thread across
	// restarts. When empty, a restart forgets it.
	StatePath string
	LogOut    io.Writer
}

// SyncStats summarizes one sync pass.
type SyncStats struct {
	Considered       int
	Imported         int
	Existing         int
	Skipped          int
	Renamed          int
	SettledChanged   int
	Enriched         int
	Refreshed        int
	MessagesAppended int
	Errors           int
}

type turnFeature struct {
	key, title           string
	groupKey, groupTitle string
}

// Syncer polls t3-ate-bridge and imports/reconciles matching sessions in T3 Code.
type Syncer struct {
	cfg        Config
	state      *stateFile
	problems   map[string]*problem // by call
	interval   time.Duration       // between the passes, or zero for one pass
	lastImport time.Time           // no import starts after it, unless it is zero

	mu                 sync.Mutex
	metaCache          map[string]SessionMetadata
	enrichedLinks      map[string]struct{}
	lastSyncedMsgCount map[string]int
	turnIDs            map[string]string                // of the actors in the last list, by <atespace>/<name>
	turnFeatures       map[string]turnFeature           // feature and folder of those turns, so an ended turn keeps its folder
	featureTitles      map[string]string                // by feature, from the prompts of the orchestrators
	lastHistory        map[string]protocol.ActorSummary // gone actors whose thread lacks the transcript, by thread
}

// New creates a Syncer.
func New(cfg Config) (*Syncer, error) {
	if cfg.Bridge == nil {
		return nil, fmt.Errorf("bridge client is required")
	}
	if cfg.Importer == nil {
		return nil, fmt.Errorf("T3 importer is required")
	}
	if strings.TrimSpace(cfg.ProjectID) == "" {
		return nil, fmt.Errorf("projectId is required")
	}
	if strings.TrimSpace(cfg.InstanceID) == "" {
		cfg.InstanceID = "acpRegistry_ate"
	}
	if cfg.LogOut == nil {
		cfg.LogOut = io.Discard
	}
	state, err := openState(cfg.StatePath, cfg.LogOut)
	if err != nil {
		return nil, err
	}
	return &Syncer{
		cfg:                cfg,
		state:              state,
		problems:           make(map[string]*problem),
		metaCache:          make(map[string]SessionMetadata),
		enrichedLinks:      make(map[string]struct{}),
		lastSyncedMsgCount: make(map[string]int),
		featureTitles:      make(map[string]string),
		lastHistory:        make(map[string]protocol.ActorSummary),
	}, nil
}

// targetProjectIDs returns the deduplicated list of all T3 project IDs managed
// by this Syncer (default ProjectID plus every ProjectRoute destination).
func (s *Syncer) targetProjectIDs() []string {
	seen := make(map[string]struct{}, 1+len(s.cfg.ProjectRoutes))
	out := make([]string, 0, 1+len(s.cfg.ProjectRoutes))
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, dup := seen[id]; dup {
			return
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	add(s.cfg.ProjectID)
	for _, r := range s.cfg.ProjectRoutes {
		add(r.ProjectID)
	}
	return out
}

// SyncOnce performs one pass: it reconciles the threads that T3 lists and then
// imports the sessions that have none. Without T3's list the pass ends, because
// T3 can have a thread that shows an older state than the import would record.
func (s *Syncer) SyncOnce(ctx context.Context) (SyncStats, error) {
	var stats SyncStats
	view, err := s.readBridge(ctx, &stats)
	if err != nil {
		return stats, err
	}

	mgr, hasMgr := s.cfg.Importer.(T3ThreadManager)
	enricher, hasEnricher := s.cfg.Importer.(T3ThreadEnricher)
	grouper, hasGrouper := s.cfg.Importer.(T3ThreadGrouper)

	var incomplete map[string]bool
	if hasMgr {
		incomplete, err = s.reconcileExistingThreads(ctx, mgr, enricher, hasEnricher, grouper, hasGrouper, view, &stats)
		if err != nil {
			return stats, err
		}
	}

	candidates := s.collectCandidates(view)
	stats.Considered = len(candidates)
	// An import that failed before waits for the others.
	slices.SortStableFunc(candidates, func(a, b syncCandidate) int {
		return s.nextTry("import " + a.SessionID).Compare(s.nextTry("import " + b.SessionID))
	})
	s.limitImports()
	for _, cand := range candidates {
		if ctx.Err() != nil {
			break
		}
		call := "import " + cand.SessionID
		_, known := s.state.get(cand.SessionID)
		if known && !incomplete[cand.SessionID] || s.postponed(call) {
			stats.Skipped++
			continue
		}

		title := cand.Title
		var meta SessionMetadata
		var initialMsgCount int
		if s.cfg.SmartTitles && cand.IsActor {
			meta, initialMsgCount = s.resolveSessionMetadata(ctx, cand.Actor)
			cand.Group = s.actorGroup(cand.Actor) // The prompt can give the title of the folder.
			folder := cand.Group
			if !hasGrouper {
				folder = nil
			}
			title = FormatCompactActorTitle(threadState(cand.Actor, cand.ActorState), actorLabel(cand.Actor, folder, meta))
		}

		res, impErr := s.cfg.Importer.ImportSession(ctx, ImportSessionInput{
			InstanceID: s.cfg.InstanceID,
			ProjectID:  cand.ProjectID,
			SessionID:  cand.SessionID,
			Title:      title,
			UpdatedAt:  cand.UpdatedAt,
		})
		if !s.check(&stats, call, impErr) {
			continue
		}

		s.delay(call) // T3 can answer and load no history. The next try waits then.
		if !known {
			s.remember(cand.SessionID, threadState(cand.Actor, cand.ActorState), &stats)
		}
		if res.Imported && initialMsgCount > 0 {
			s.mu.Lock()
			s.lastSyncedMsgCount[res.ThreadID] = initialMsgCount
			s.mu.Unlock()
		}

		if res.Imported {
			th := ThreadShell{ID: res.ThreadID, ProjectID: cand.ProjectID}
			stats.Imported++
			if !known {
				fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: imported %s -> thread %s (%s)\n", cand.SessionID, res.ThreadID, title)
			} else if cand.IsActor {
				continue // This pass reconciled the thread already.
			}
			if hasMgr && cand.IsActor {
				s.applyState(ctx, mgr, th, cand.SessionID, threadState(cand.Actor, cand.ActorState), false, &stats)
			}
			if hasGrouper && cand.Group != nil {
				if err := grouper.SetThreadGroup(ctx, res.ThreadID, cand.Group); err != nil {
					fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: group %s (%s): %v\n", res.ThreadID, cand.Group.ID, err)
				} else {
					stats.Enriched++
				}
			}
			if hasEnricher && s.cfg.SmartTitles && cand.IsActor {
				s.enrichThread(ctx, enricher, th, cand.Actor, meta, &stats)
			}
		} else {
			stats.Existing++
		}
	}

	s.saveState(&stats)
	s.endPass()
	return stats, ctx.Err()
}

// Forget lets a later pass import the session of a thread again. Call it before
// the thread is deleted: a record without a thread means that the user deleted
// the thread.
func (s *Syncer) Forget(th ThreadShell) error {
	if session, ok := importedSessionID(th, s.cfg.InstanceID); ok {
		s.state.remove(session)
	}
	return s.state.save()
}

// remember records the state that the thread reflects. The file gets it at
// once, because the user can act on the thread before the pass ends.
func (s *Syncer) remember(session, state string, stats *SyncStats) {
	if s.state.set(session, record{State: state}) {
		s.saveState(stats)
	}
}

func (s *Syncer) saveState(stats *SyncStats) {
	s.check(stats, "save state", s.state.save())
}

// transcriptID names what the agent of an actor writes to: its Factory v2 turn
// or its session. It is empty for an actor without a transcript.
func transcriptID(actor protocol.ActorSummary) string {
	if id := strings.TrimSpace(actor.TurnID); id != "" {
		return id
	}
	return strings.TrimSpace(actor.SessionID)
}

func (s *Syncer) readHistory(ctx context.Context, actor protocol.ActorSummary) (*protocol.HistoryResponse, error) {
	if strings.TrimSpace(actor.TurnID) != "" {
		return s.cfg.Bridge.GetActorHistory(ctx, actor.Atespace, actor.Name)
	}
	return s.cfg.Bridge.GetHistory(ctx, strings.TrimSpace(actor.SessionID))
}

func (s *Syncer) resolveSessionMetadata(ctx context.Context, actor protocol.ActorSummary) (SessionMetadata, int) {
	sid := transcriptID(actor)
	if sid != "" {
		s.mu.Lock()
		cached, ok := s.metaCache[sid]
		s.mu.Unlock()
		if ok {
			return cached, 0
		}
	}

	var msgs []protocol.HistoryMessage
	if sid != "" {
		hist, err := s.readHistory(ctx, actor)
		if err == nil && hist != nil {
			msgs = hist.Messages
		}
	}

	meta := ExtractSessionMetadata(actor, msgs)
	// Cache once we actually saw conversation messages (so brand-new actors
	// whose first prompt hasn't landed yet can re-check on the next tick).
	if sid != "" && len(msgs) > 0 {
		s.mu.Lock()
		s.metaCache[sid] = meta
		if meta.role == roleFeature && meta.IssueTitle != "" {
			s.featureTitles[meta.IssueKey] = meta.IssueTitle
		}
		s.mu.Unlock()
	}
	return meta, len(msgs)
}

func (s *Syncer) listManagedThreads(ctx context.Context, mgr T3ThreadManager) ([]ThreadShell, error) {
	projectIDs := s.targetProjectIDs()
	if multi, ok := mgr.(T3MultiProjectThreadManager); ok {
		return multi.ListProjectsThreads(ctx, projectIDs)
	}
	var all []ThreadShell
	for _, pid := range projectIDs {
		list, err := mgr.ListProjectThreads(ctx, pid)
		if err != nil {
			return nil, err
		}
		all = append(all, list...)
	}
	return all, nil
}

// reconcileExistingThreads returns the sessions whose thread lacks its history.
func (s *Syncer) reconcileExistingThreads(
	ctx context.Context,
	mgr T3ThreadManager,
	enricher T3ThreadEnricher,
	hasEnricher bool,
	grouper T3ThreadGrouper,
	hasGrouper bool,
	view *bridgeView,
	stats *SyncStats,
) (map[string]bool, error) {
	threads, err := s.listManagedThreads(ctx, mgr)
	if !s.check(stats, "list T3 threads", err) {
		return nil, err
	}

	s.limitImports()
	incomplete := make(map[string]bool)
	for _, th := range threads {
		if ctx.Err() != nil {
			break
		}
		session, ok := importedSessionID(th, s.cfg.InstanceID)
		if !ok {
			continue
		}
		if th.lacksHistory() {
			incomplete[session] = true
		}
		prev, hasPrev := s.state.get(session)
		wasGone := prev.State == acp.ActorStateDeleted
		atespace, actorName, isActor := acp.ParseActorSessionID(session)
		if !isActor {
			s.state.set(session, record{})
			continue
		}
		if s.cfg.Atespace != "" && atespace != s.cfg.Atespace {
			continue
		}

		var prevLabel, prevTitleState string
		var isManaged bool
		if s.cfg.SmartTitles {
			prevLabel, prevTitleState, _, isManaged = ParseManagedCompactTitle(th.Title, atespace)
		} else {
			prevAtespace, pl, ps, legacyManaged := acp.ParseManagedActorTitle(th.Title)
			isManaged = legacyManaged && prevAtespace == atespace
			prevLabel = pl
			prevTitleState = ps
		}

		if !hasPrev && isManaged && s.cfg.SyncTitles {
			// An older version made the thread, or the state file is gone. The
			// title then has the last state. An older version could also call a
			// live actor deleted, so that state waits for the bridge's answer.
			prev, hasPrev = record{State: prevTitleState}, true
			if prev.State != acp.ActorStateDeleted {
				s.state.set(session, prev)
			}
		}

		actor, exists, known := s.findActor(ctx, view, atespace, actorName, wasGone, stats)
		if !known {
			continue
		}

		var desiredState, desiredTitle string
		var meta SessionMetadata
		var group *ThreadGroup
		var move bool
		if exists {
			desiredState = strings.ToUpper(strings.TrimSpace(actor.State))
			if desiredState == "" {
				desiredState = "UNKNOWN"
			}
			if s.cfg.SmartTitles {
				meta, _ = s.resolveSessionMetadata(ctx, actor)
			}
			folder := th.Group
			if hasGrouper {
				group = s.actorGroup(actor)
				if move = s.changeGroup(actor, th.Group, group); move {
					folder = group
				}
			}
			if s.cfg.SmartTitles {
				desiredTitle = FormatCompactActorTitle(threadState(actor, desiredState), actorLabel(actor, folder, meta))
			} else {
				desiredTitle = acp.FormatActorSessionTitle(actor)
			}
		} else {
			desiredState = acp.ActorStateDeleted
			if s.cfg.SmartTitles {
				label := prevLabel
				if label == "" {
					label = protocol.ShortActorName(actorName)
				}
				desiredTitle = FormatCompactActorTitle(desiredState, label)
			} else {
				deletedActor := protocol.ActorSummary{
					ActorInfo: protocol.ActorInfo{
						Atespace: atespace,
						Name:     actorName,
						State:    acp.ActorStateDeleted,
					},
				}
				if isManaged && prevLabel != "" {
					deletedActor.SessionName = prevLabel
				}
				desiredTitle = acp.FormatActorSessionTitle(deletedActor)
			}
		}

		// The record comes first, because the title stands in for a lost record.
		applied := threadState(actor, desiredState)
		stateChanged := hasPrev && section(prev.State) != section(applied)
		// An orchestrator that parks keeps its section, but its turn has ended.
		parked := applied == stateOrchestratorParked && prev.State != applied
		s.applyState(ctx, mgr, th, session, applied, stateChanged, stats)

		if s.cfg.SyncTitles && isManaged && th.Title != desiredTitle {
			if s.check(stats, "rename "+th.ID, mgr.RenameThread(ctx, th.ID, desiredTitle)) {
				stats.Renamed++
				fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: renamed %s -> %s\n", th.ID, desiredTitle)
			}
		}

		if hasEnricher && s.cfg.SmartTitles && exists {
			s.enrichThread(ctx, enricher, th, actor, meta, stats)
		}

		if move && s.check(stats, "group "+th.ID, grouper.SetThreadGroup(ctx, th.ID, group)) {
			stats.Enriched++
		}

		if s.cfg.LiveHistorySync && exists && th.LatestRunID == nil {
			if parked {
				s.lastHistory[th.ID] = actor
			}
			switch {
			case acp.IsActiveActorState(desiredState) || stateChanged || parked:
				if s.refreshLiveThreadHistory(ctx, th, atespace, actorName, actor, stats) {
					delete(s.lastHistory, th.ID)
				}
			default:
				if _, ok := s.lastHistory[th.ID]; ok && !s.postponed("live-sync "+th.ID) &&
					s.refreshLiveThreadHistory(ctx, th, atespace, actorName, actor, stats) {
					delete(s.lastHistory, th.ID)
				}
			}
		}
		// Factory v2 commits a transcript when the turn ends and deletes the actor
		// soon after, so the thread gets it from an actor that is gone.
		if s.cfg.LiveHistorySync && !exists && th.LatestRunID == nil {
			if !wasGone && actor.TurnID != "" {
				s.lastHistory[th.ID] = actor
			}
			if last, ok := s.lastHistory[th.ID]; ok && !s.postponed("live-sync "+th.ID) &&
				s.refreshLiveThreadHistory(ctx, th, atespace, actorName, last, stats) {
				delete(s.lastHistory, th.ID)
			}
		}
	}
	return incomplete, nil
}

// stateOrchestratorParked is the state that the record keeps for a parked
// orchestrator. A record of an older version has SUSPENDED, which settled the
// thread, so the next pass moves that thread back to Active once.
const stateOrchestratorParked = "ORCHESTRATOR_PARKED"

// threadState is the actor state that decides the section of the thread.
func threadState(actor protocol.ActorSummary, state string) string {
	if state == "SUSPENDED" && persistentOrchestrator(actor) {
		return stateOrchestratorParked
	}
	return state
}

// section names the part of T3's sidebar that an actor state asks for. A
// thread moves only when its actor enters another section, so the user's own
// Settle or Unsettle holds until then. A crash needs the user, so it is a
// section of its own. Other states, such as REVERTING, decide nothing.
func section(state string) string {
	switch {
	case acp.IsActiveActorState(state), state == stateOrchestratorParked:
		return "active"
	case state == "CRASHED":
		return "crashed"
	case state == "DELETING", acp.ActorShouldBeSettled(state):
		return "settled"
	}
	return ""
}

// applyState settles or unsettles the thread when the actor entered another
// section, and records the state.
func (s *Syncer) applyState(ctx context.Context, mgr T3ThreadManager, th ThreadShell, session, state string, changed bool, stats *SyncStats) {
	target := section(state)
	if target == "" {
		return
	}
	settle := target == "settled"
	isSettled := th.SettledOverride != nil && *th.SettledOverride == "settled"
	if s.cfg.SyncSettled && settle != isSettled && (changed || settle && th.SettledOverride == nil) {
		// The file has no state while the thread moves. A crash or a failed call
		// then makes the next pass decide again.
		s.remember(session, "", stats)
		verb := "settle"
		if !settle {
			verb = "unsettle"
		}
		if !s.check(stats, verb+" "+th.ID, mgr.SetThreadSettled(ctx, th.ID, settle)) {
			return
		}
		stats.SettledChanged++
		fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: %sd %s (%s)\n", verb, th.ID, state)
	}
	s.remember(session, state, stats)
}

// refreshLiveThreadHistory adds the new messages of an actor to its thread. It
// returns false if a later try can add more.
func (s *Syncer) refreshLiveThreadHistory(
	ctx context.Context,
	th ThreadShell,
	atespace string,
	actorName string,
	actor protocol.ActorSummary,
	stats *SyncStats,
) bool {
	sid := transcriptID(actor)
	call := "live-sync " + th.ID
	// The refresh after the actor stopped does not wait, because no later pass repeats it.
	if sid == "" || acp.IsActiveActorState(actor.State) && s.postponed(call) {
		return false
	}
	hist, err := s.readHistory(ctx, actor)
	if err != nil || hist == nil {
		if actor.State == acp.ActorStateDeleted || threadState(actor, actor.State) == stateOrchestratorParked {
			s.delay(call)
		}
		return false
	}
	msgCount := len(hist.Messages)
	if msgCount == 0 {
		return true
	}

	s.mu.Lock()
	prevCount, seen := s.lastSyncedMsgCount[th.ID]
	s.mu.Unlock()
	if seen && msgCount <= prevCount {
		return true
	}

	res, err := s.cfg.Importer.ImportSession(ctx, ImportSessionInput{
		InstanceID: s.cfg.InstanceID,
		ProjectID:  th.ProjectID,
		SessionID:  acp.FormatActorSessionID(atespace, actorName),
		Refresh:    true,
	})
	if !s.check(stats, call, err) {
		return false
	}

	s.mu.Lock()
	s.lastSyncedMsgCount[th.ID] = msgCount
	s.mu.Unlock()

	if res != nil && res.AppendedCount > 0 {
		stats.Refreshed++
		stats.MessagesAppended += res.AppendedCount
		fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: live-synced +%d messages -> thread %s (%s/%s)\n", res.AppendedCount, th.ID, atespace, actorName)
	}
	return true
}

func (s *Syncer) enrichThread(
	ctx context.Context,
	enricher T3ThreadEnricher,
	th ThreadShell,
	actor protocol.ActorSummary,
	meta SessionMetadata,
	stats *SyncStats,
) {
	// 1. Align thread model selection with the actor's real kagent agentId.
	if agentID := strings.TrimSpace(actor.AgentID); agentID != "" {
		needModel := th.ModelSelection == nil ||
			th.ModelSelection.InstanceID != s.cfg.InstanceID ||
			th.ModelSelection.Model != agentID
		if needModel && !s.wasEnriched(th.ID, "model:"+agentID) {
			if err := enricher.SetThreadModel(ctx, th.ID, s.cfg.InstanceID, agentID); err != nil {
				fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: set model %s (%s): %v\n", th.ID, agentID, err)
			} else {
				stats.Enriched++
			}
			s.markEnriched(th.ID, "model:"+agentID)
		}

		// 2. Tag thread with agentId so future tag filters / search work cleanly.
		hasTag := false
		for _, tag := range th.Tags {
			if tag == agentID {
				hasTag = true
				break
			}
		}
		if !hasTag && !s.wasEnriched(th.ID, "tag:"+agentID) {
			if err := enricher.SetThreadTag(ctx, th.ID, agentID, true); err != nil {
				fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: tag %s (%s): %v\n", th.ID, agentID, err)
			} else {
				stats.Enriched++
			}
			s.markEnriched(th.ID, "tag:"+agentID)
		}
	}

	// 3. Attach native GitHub PR link if present.
	if meta.PRNumber > 0 && meta.PRRepo != "" && meta.PRURL != "" {
		hasPR := false
		for _, pr := range th.PullRequests {
			if pr.Number == meta.PRNumber && strings.EqualFold(pr.Repository, meta.PRRepo) {
				hasPR = true
				break
			}
		}
		prKey := fmt.Sprintf("pr:%s#%d", meta.PRRepo, meta.PRNumber)
		if !hasPR && !s.wasEnriched(th.ID, prKey) {
			if err := enricher.LinkPullRequest(ctx, th.ID, meta.PRHost, meta.PRRepo, meta.PRNumber, meta.PRURL); err != nil {
				fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: link PR %s (%s): %v\n", th.ID, prKey, err)
			} else {
				stats.Enriched++
			}
			s.markEnriched(th.ID, prKey)
		}
	}

	// 4. Attach native issue link if present (e.g. itsaplan HOME-1963).
	if meta.IssueKey != "" && meta.IssueURL != "" && meta.IssueTracker != "" && th.ProjectID != "" {
		hasIssue := false
		for _, iss := range th.Issues {
			if strings.EqualFold(iss.Key, meta.IssueKey) {
				hasIssue = true
				break
			}
		}
		issKey := "issue:" + meta.IssueKey
		if !hasIssue && !s.wasEnriched(th.ID, issKey) {
			title := meta.IssueTitle
			if title == "" {
				title = meta.Label
			}
			if err := enricher.LinkIssue(
				ctx,
				th.ID,
				th.ProjectID,
				meta.IssueTracker,
				meta.IssueHost,
				meta.IssueScope,
				meta.IssueKey,
				meta.IssueURL,
				meta.IssueKey,
				title,
			); err != nil {
				fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: link issue %s (%s): %v\n", th.ID, meta.IssueKey, err)
			} else {
				stats.Enriched++
			}
			s.markEnriched(th.ID, issKey)
		}
	}
}

func (s *Syncer) wasEnriched(threadID, key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.enrichedLinks[threadID+"|"+key]
	return ok
}

func (s *Syncer) markEnriched(threadID, key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.enrichedLinks[threadID+"|"+key] = struct{}{}
}

// Run loops SyncOnce on the given interval until ctx is canceled.
func (s *Syncer) Run(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		interval = 15 * time.Second
	}

	s.interval = interval
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		_, _ = s.SyncOnce(ctx) // The log has its errors.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

type syncCandidate struct {
	SessionID  string
	ProjectID  string
	Group      *ThreadGroup
	Title      string
	UpdatedAt  string
	IsActor    bool
	ActorState string
	Actor      protocol.ActorSummary
}

// bridgeView is what one pass read from the bridge. A missing row proves
// nothing about an actor: its atespace can fail to list, the list can stop
// early, and the thread can be newer than the list.
type bridgeView struct {
	threads []protocol.ThreadSummary
	actors  []protocol.ActorSummary
	byRef   map[string]protocol.ActorSummary // key: <atespace>/<name>
	failed  map[string]bool                  // atespaces with a failed read of an actor
}

func (s *Syncer) readBridge(ctx context.Context, stats *SyncStats) (*bridgeView, error) {
	view := &bridgeView{byRef: make(map[string]protocol.ActorSummary), failed: make(map[string]bool)}
	if s.cfg.IncludeOwnThreads {
		resp, err := s.cfg.Bridge.ListThreads(ctx, "")
		if !s.check(stats, "list bridge threads", err) {
			return nil, err
		}
		view.threads = resp.Threads
	}
	resp, err := s.cfg.Bridge.ListActors(ctx, s.cfg.Atespace)
	if !s.check(stats, "list bridge actors", err) {
		return nil, err
	}
	for atespace, msg := range resp.AtespaceErrors {
		s.check(stats, "list actors of "+atespace, errors.New(msg))
	}
	view.actors = slices.Clone(resp.Actors)
	acp.SortActorsForSessionList(view.actors)
	turnIDs := make(map[string]string)
	turnFeatures := make(map[string]turnFeature)
	for i := range view.actors {
		a := &view.actors[i]
		ref := a.Atespace + "/" + a.Name
		// The list names active turns only, and the actor outlives its turn for a while.
		if a.TurnID == "" {
			if prevTurn := s.turnIDs[ref]; prevTurn != "" {
				a.TurnID = prevTurn
				prev := s.turnFeatures[ref]
				hadFeature := a.FeatureKey != ""
				if a.FeatureKey == "" {
					a.FeatureKey, a.FeatureTitle = prev.key, prev.title
				}
				if groupRank(&ThreadGroup{ID: a.GroupKey}) < groupRank(&ThreadGroup{ID: prev.groupKey}) {
					prevNamed := strings.HasPrefix(prev.groupKey, protocol.NamedGroup)
					// Honor an authoritative removal of a Factory Orchestrator group
					// when the actor's issue identity is still known.
					if !prevNamed || !a.GroupKnown || !hadFeature {
						a.GroupKey, a.GroupTitle = prev.groupKey, prev.groupTitle
					}
				}
			}
		}
		if a.TurnID != "" {
			turnIDs[ref] = a.TurnID
			turnFeatures[ref] = turnFeature{key: a.FeatureKey, title: a.FeatureTitle, groupKey: a.GroupKey, groupTitle: a.GroupTitle}
		}
		view.byRef[ref] = *a
	}
	s.turnIDs = turnIDs
	s.turnFeatures = turnFeatures
	return view, nil
}

// findActor returns the actor behind a thread, or exists = false for an actor
// that is gone. The summary of a gone actor names at most its turn. known is
// false when the bridge cannot tell. wasGone says that the bridge called the
// actor gone in an earlier pass.
func (s *Syncer) findActor(ctx context.Context, view *bridgeView, atespace, name string, wasGone bool, stats *SyncStats) (actor protocol.ActorSummary, exists, known bool) {
	if a, ok := view.byRef[atespace+"/"+name]; ok {
		return a, true, true
	}
	if wasGone {
		return actor, false, true
	}
	if view.failed[atespace] {
		return actor, false, false
	}
	detail, err := s.cfg.Bridge.GetActor(ctx, atespace, name)
	if err == nil {
		// The bridge still describes the actor of a Factory v2 turn after it is gone.
		return detail.ActorSummary, detail.State != acp.ActorStateDeleted, true
	}
	var bridgeErr *acp.BridgeError
	if errors.As(err, &bridgeErr) && bridgeErr.Code == "not_found" {
		return actor, false, true
	}
	// One failed read is enough. The rest of the atespace waits for the next pass.
	view.failed[atespace] = true
	s.check(stats, "read an actor of "+atespace, fmt.Errorf("%s: %w", name, err))
	return actor, false, false
}

// bridgeActor starts the name of each actor that runs a session of the bridge.
// The bridge marks such an actor as its own only until it restarts, because it
// keeps its sessions in memory.
var bridgeActor = protocol.ActorName("ate-")

func (s *Syncer) collectCandidates(view *bridgeView) []syncCandidate {
	var out []syncCandidate

	if s.cfg.IncludeOwnThreads {
		for _, t := range view.threads {
			if t.SessionID == "" {
				continue
			}
			title := strings.TrimSpace(t.Name)
			if title == "" {
				title = t.SessionID
			}
			updatedAt := ""
			if !t.CreatedAt.IsZero() {
				updatedAt = t.CreatedAt.UTC().Format(time.RFC3339)
			}
			atespace, _, _ := strings.Cut(t.AgentID, "/")
			projectID := ResolveProjectID(s.cfg.ProjectRoutes, s.cfg.ProjectID, atespace, t.AgentID)
			group := ResolveGroup(s.cfg.GroupRoutes, s.cfg.DefaultGroup, atespace, t.AgentID)
			out = append(out, syncCandidate{
				SessionID: t.SessionID,
				ProjectID: projectID,
				Group:     group,
				Title:     title,
				UpdatedAt: updatedAt,
			})
		}
	}

	// Apply IncludeSuspended per (projectID, groupID) bucket so high-volume coder
	// runs do not crowd out reviewer, planner, ops, or Discord folders.
	suspendedByBucket := make(map[string]int)
	for _, a := range view.actors {
		if a.Atespace == "" || a.Name == "" {
			continue
		}
		// A session of the bridge has one thread at most, under its own session ID.
		// A fork seed runs no turn.
		if protocol.IsSeedActor(a.Name) || a.OwnedByBridge || strings.HasPrefix(a.Name, bridgeActor) {
			continue
		}

		projectID := ResolveProjectID(s.cfg.ProjectRoutes, s.cfg.ProjectID, a.Atespace, a.AgentID)
		group := s.actorGroup(a)
		bucket := projectID
		if group != nil {
			bucket += "|" + group.ID
		}
		state := strings.ToUpper(strings.TrimSpace(a.State))
		if state == "" {
			state = "UNKNOWN"
		}
		switch {
		case acp.IsActiveActorState(state), threadState(a, state) == stateOrchestratorParked:
			// Always sync live/running actors and parked orchestrators.
		case state == "CRASHED":
			if !s.cfg.IncludeCrashed {
				continue
			}
		case state == "SUSPENDED":
			if s.cfg.IncludeSuspended <= 0 || suspendedByBucket[bucket] >= s.cfg.IncludeSuspended {
				continue
			}
			suspendedByBucket[bucket]++
		case state == "DELETING":
			continue
		default:
			// Unknown non-suspended states are included so anomalies stay visible.
		}

		out = append(out, syncCandidate{
			SessionID:  acp.FormatActorSessionID(a.Atespace, a.Name),
			ProjectID:  projectID,
			Group:      group,
			Title:      acp.FormatActorSessionTitle(a),
			IsActor:    true,
			ActorState: state,
			Actor:      a,
		})
	}

	return out
}
