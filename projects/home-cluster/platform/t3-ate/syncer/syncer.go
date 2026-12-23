package syncer

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/acp"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// Config controls which bridge threads and factory Substrate actors are
// automatically imported and kept in sync inside one or more T3 Code projects.
type Config struct {
	Bridge        acp.BridgeClient
	Importer      T3Importer
	ProjectID     string
	ProjectRoutes []ProjectRoute
	GroupRoutes   []GroupRoute
	DefaultGroup  *ThreadGroup
	InstanceID    string
	Atespace      string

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
	LogOut          io.Writer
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

// Syncer polls t3-ate-bridge and imports/reconciles matching sessions in T3 Code.
type Syncer struct {
	cfg Config

	mu                 sync.Mutex
	imported           map[string]struct{}
	lastState          map[string]string
	metaCache          map[string]SessionMetadata
	enrichedLinks      map[string]struct{}
	lastSyncedMsgCount map[string]int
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
	return &Syncer{
		cfg:                cfg,
		imported:           make(map[string]struct{}),
		lastState:          make(map[string]string),
		metaCache:          make(map[string]SessionMetadata),
		enrichedLinks:      make(map[string]struct{}),
		lastSyncedMsgCount: make(map[string]int),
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

// SyncOnce performs a single poll, import, and state-reconciliation pass.
func (s *Syncer) SyncOnce(ctx context.Context) (SyncStats, error) {
	var stats SyncStats

	candidates, actorsByRef, err := s.collectCandidates(ctx)
	if err != nil {
		return stats, err
	}

	mgr, hasMgr := s.cfg.Importer.(T3ThreadManager)
	enricher, hasEnricher := s.cfg.Importer.(T3ThreadEnricher)
	grouper, hasGrouper := s.cfg.Importer.(T3ThreadGrouper)
	newlyImported := make(map[string]struct{})

	stats.Considered = len(candidates)
	for _, cand := range candidates {
		s.mu.Lock()
		_, already := s.imported[cand.SessionID]
		s.mu.Unlock()
		if already {
			stats.Skipped++
			continue
		}

		title := cand.Title
		var meta SessionMetadata
		var initialMsgCount int
		if s.cfg.SmartTitles && cand.IsActor {
			meta, initialMsgCount = s.resolveSessionMetadata(ctx, cand.Actor)
			title = FormatCompactActorTitle(cand.ActorState, meta.Label)
		}

		res, impErr := s.cfg.Importer.ImportSession(ctx, ImportSessionInput{
			InstanceID: s.cfg.InstanceID,
			ProjectID:  cand.ProjectID,
			SessionID:  cand.SessionID,
			Title:      title,
			UpdatedAt:  cand.UpdatedAt,
		})
		if impErr != nil {
			stats.Errors++
			fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: import %s: %v\n", cand.SessionID, impErr)
			continue
		}

		s.mu.Lock()
		s.imported[cand.SessionID] = struct{}{}
		if res != nil && res.ThreadID != "" && cand.IsActor {
			s.lastState[res.ThreadID] = cand.ActorState
			if res.Imported && initialMsgCount > 0 {
				s.lastSyncedMsgCount[res.ThreadID] = initialMsgCount
			}
		}
		s.mu.Unlock()

		if res != nil && res.Imported {
			stats.Imported++
			newlyImported[res.ThreadID] = struct{}{}
			fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: imported %s -> thread %s (%s)\n", cand.SessionID, res.ThreadID, title)
			if hasMgr && s.cfg.SyncSettled && cand.IsActor && acp.ActorShouldBeSettled(cand.ActorState) {
				if err := mgr.SetThreadSettled(ctx, res.ThreadID, true); err != nil {
					stats.Errors++
					fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: settle %s: %v\n", res.ThreadID, err)
				} else {
					stats.SettledChanged++
				}
			}
			if hasGrouper && res.ThreadID != "" && cand.Group != nil {
				if err := grouper.SetThreadGroup(ctx, res.ThreadID, cand.Group); err != nil {
					fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: group %s (%s): %v\n", res.ThreadID, cand.Group.ID, err)
				} else {
					stats.Enriched++
				}
			}
			if hasEnricher && s.cfg.SmartTitles && cand.IsActor && res.ThreadID != "" {
				s.enrichThread(ctx, enricher, ThreadShell{
					ID:        res.ThreadID,
					ProjectID: cand.ProjectID,
				}, cand.Actor, meta, &stats)
			}
		} else {
			stats.Existing++
		}
	}

	hasGroupConfig := len(s.cfg.GroupRoutes) > 0 || s.cfg.DefaultGroup != nil
	if hasMgr && (s.cfg.SyncTitles || s.cfg.SyncSettled || (s.cfg.SmartTitles && hasEnricher) || (hasGroupConfig && hasGrouper) || s.cfg.LiveHistorySync) {
		s.reconcileExistingThreads(ctx, mgr, enricher, hasEnricher, grouper, hasGrouper, actorsByRef, newlyImported, &stats)
	}

	return stats, nil
}

func (s *Syncer) resolveSessionMetadata(ctx context.Context, actor protocol.ActorSummary) (SessionMetadata, int) {
	sid := strings.TrimSpace(actor.SessionID)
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
		hist, err := s.cfg.Bridge.GetHistory(ctx, sid)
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

func (s *Syncer) reconcileExistingThreads(
	ctx context.Context,
	mgr T3ThreadManager,
	enricher T3ThreadEnricher,
	hasEnricher bool,
	grouper T3ThreadGrouper,
	hasGrouper bool,
	actorsByRef map[string]protocol.ActorSummary,
	newlyImported map[string]struct{},
	stats *SyncStats,
) {
	threads, err := s.listManagedThreads(ctx, mgr)
	if err != nil {
		stats.Errors++
		fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: list project threads: %v\n", err)
		return
	}

	for _, th := range threads {
		if _, fresh := newlyImported[th.ID]; fresh {
			continue
		}
		atespace, actorName, ok := ResolveImportedActorRef(th, s.cfg.InstanceID)
		if !ok {
			continue
		}
		if s.cfg.Atespace != "" && atespace != s.cfg.Atespace {
			continue
		}

		actor, exists := actorsByRef[atespace+"/"+actorName]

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

		var desiredState, desiredTitle string
		var meta SessionMetadata
		if exists {
			desiredState = strings.ToUpper(strings.TrimSpace(actor.State))
			if desiredState == "" {
				desiredState = "UNKNOWN"
			}
			if s.cfg.SmartTitles {
				meta, _ = s.resolveSessionMetadata(ctx, actor)
				desiredTitle = FormatCompactActorTitle(desiredState, meta.Label)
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

		s.mu.Lock()
		prevKnownState, hasKnownState := s.lastState[th.ID]
		s.mu.Unlock()

		var stateChanged bool
		switch {
		case isManaged:
			if s.cfg.SmartTitles {
				stateChanged = ActorStateEmoji(prevTitleState) != ActorStateEmoji(desiredState)
			} else {
				stateChanged = prevTitleState != desiredState
			}
		case hasKnownState:
			stateChanged = prevKnownState != desiredState
		default:
			stateChanged = false
		}

		reconcileErr := false
		if s.cfg.SyncTitles && isManaged && th.Title != desiredTitle {
			if err := mgr.RenameThread(ctx, th.ID, desiredTitle); err != nil {
				stats.Errors++
				reconcileErr = true
				fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: rename %s: %v\n", th.ID, err)
			} else {
				stats.Renamed++
				fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: renamed %s -> %s\n", th.ID, desiredTitle)
			}
		}

		if s.cfg.SyncSettled {
			wantSettled := acp.ActorShouldBeSettled(desiredState)
			isSettled := th.SettledOverride != nil && *th.SettledOverride == "settled"
			isUntouched := th.SettledOverride == nil

			switch {
			case wantSettled && !isSettled && (isUntouched || stateChanged):
				if err := mgr.SetThreadSettled(ctx, th.ID, true); err != nil {
					stats.Errors++
					reconcileErr = true
					fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: settle %s: %v\n", th.ID, err)
				} else {
					stats.SettledChanged++
					fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: settled %s (%s)\n", th.ID, desiredState)
				}
			case !wantSettled && isSettled && stateChanged:
				if err := mgr.SetThreadSettled(ctx, th.ID, false); err != nil {
					stats.Errors++
					reconcileErr = true
					fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: unsettle %s: %v\n", th.ID, err)
				} else {
					stats.SettledChanged++
					fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: unsettled %s (%s)\n", th.ID, desiredState)
				}
			}
		}

		if hasEnricher && s.cfg.SmartTitles && exists {
			s.enrichThread(ctx, enricher, th, actor, meta, stats)
		}

		if hasGrouper {
			agentID := ""
			if exists {
				agentID = actor.AgentID
			}
			if desiredGroup := ResolveGroup(s.cfg.GroupRoutes, s.cfg.DefaultGroup, atespace, agentID); desiredGroup != nil {
				groupChanged := th.Group == nil || th.Group.ID != desiredGroup.ID || th.Group.Name != desiredGroup.Name
				groupKey := "group:" + desiredGroup.ID + ":" + desiredGroup.Name
				if groupChanged && !s.wasEnriched(th.ID, groupKey) {
					if err := grouper.SetThreadGroup(ctx, th.ID, desiredGroup); err != nil {
						fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: group %s (%s): %v\n", th.ID, desiredGroup.ID, err)
					} else {
						stats.Enriched++
					}
					s.markEnriched(th.ID, groupKey)
				}
			}
		}

		if s.cfg.LiveHistorySync && exists && th.LatestRunID == nil && (acp.IsActiveActorState(desiredState) || stateChanged) {
			s.refreshLiveThreadHistory(ctx, th, atespace, actorName, actor, stats)
		}

		if !reconcileErr {
			s.mu.Lock()
			s.lastState[th.ID] = desiredState
			s.mu.Unlock()
		}
	}
}

func (s *Syncer) refreshLiveThreadHistory(
	ctx context.Context,
	th ThreadShell,
	atespace string,
	actorName string,
	actor protocol.ActorSummary,
	stats *SyncStats,
) {
	sid := strings.TrimSpace(actor.SessionID)
	if sid == "" {
		return
	}
	hist, err := s.cfg.Bridge.GetHistory(ctx, sid)
	if err != nil || hist == nil {
		return
	}
	msgCount := len(hist.Messages)
	if msgCount == 0 {
		return
	}

	s.mu.Lock()
	prevCount, seen := s.lastSyncedMsgCount[th.ID]
	s.mu.Unlock()
	if seen && msgCount <= prevCount {
		return
	}

	res, err := s.cfg.Importer.ImportSession(ctx, ImportSessionInput{
		InstanceID: s.cfg.InstanceID,
		ProjectID:  th.ProjectID,
		SessionID:  acp.FormatActorSessionID(atespace, actorName),
		Refresh:    true,
	})
	if err != nil {
		stats.Errors++
		fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: live-sync %s (%s/%s): %v\n", th.ID, atespace, actorName, err)
		return
	}

	s.mu.Lock()
	s.lastSyncedMsgCount[th.ID] = msgCount
	s.mu.Unlock()

	if res != nil && res.AppendedCount > 0 {
		stats.Refreshed++
		stats.MessagesAppended += res.AppendedCount
		fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: live-synced +%d messages -> thread %s (%s/%s)\n", res.AppendedCount, th.ID, atespace, actorName)
	}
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

	if _, err := s.SyncOnce(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: initial sync error: %v\n", err)
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if _, err := s.SyncOnce(ctx); err != nil && ctx.Err() == nil {
				fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: sync error: %v\n", err)
			}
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

func (s *Syncer) collectCandidates(ctx context.Context) ([]syncCandidate, map[string]protocol.ActorSummary, error) {
	var (
		out                []syncCandidate
		seenThreadSessions = make(map[string]struct{})
		seenActorNames     = make(map[string]struct{})
		actorsByRef        = make(map[string]protocol.ActorSummary)
	)

	if s.cfg.IncludeOwnThreads {
		threadsResp, err := s.cfg.Bridge.ListThreads(ctx, "")
		if err != nil {
			return nil, nil, fmt.Errorf("list bridge threads: %w", err)
		}
		for _, t := range threadsResp.Threads {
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
			seenThreadSessions[t.SessionID] = struct{}{}
			if t.ActorName != "" {
				seenActorNames[t.ActorName] = struct{}{}
			}
		}
	}

	actorsResp, err := s.cfg.Bridge.ListActors(ctx, s.cfg.Atespace)
	if err != nil {
		return nil, nil, fmt.Errorf("list bridge actors: %w", err)
	}

	actors := make([]protocol.ActorSummary, len(actorsResp.Actors))
	copy(actors, actorsResp.Actors)
	acp.SortActorsForSessionList(actors)

	// Apply IncludeSuspended per (projectID, groupID) bucket so high-volume coder
	// runs do not crowd out reviewer, planner, ops, or Discord folders.
	suspendedByBucket := make(map[string]int)
	for _, a := range actors {
		if a.Atespace == "" || a.Name == "" {
			continue
		}
		actorsByRef[a.Atespace+"/"+a.Name] = a

		if a.OwnedByBridge {
			if _, dup := seenThreadSessions[a.SessionID]; dup {
				continue
			}
			if _, dup := seenActorNames[a.Name]; dup {
				continue
			}
		}

		projectID := ResolveProjectID(s.cfg.ProjectRoutes, s.cfg.ProjectID, a.Atespace, a.AgentID)
		group := ResolveGroup(s.cfg.GroupRoutes, s.cfg.DefaultGroup, a.Atespace, a.AgentID)
		bucket := projectID
		if group != nil {
			bucket += "|" + group.ID
		}
		state := strings.ToUpper(strings.TrimSpace(a.State))
		if state == "" {
			state = "UNKNOWN"
		}
		switch {
		case acp.IsActiveActorState(state):
			// Always sync live/running actors.
		case state == "CRASHED":
			if !s.cfg.IncludeCrashed {
				continue
			}
		case state == "SUSPENDED":
			if s.cfg.IncludeSuspended <= 0 || suspendedByBucket[bucket] >= s.cfg.IncludeSuspended {
				continue
			}
			suspendedByBucket[bucket]++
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

	return out, actorsByRef, nil
}
