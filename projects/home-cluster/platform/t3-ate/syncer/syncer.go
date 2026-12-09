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
// automatically imported and kept in sync inside a T3 Code project.
type Config struct {
	Bridge     acp.BridgeClient
	Importer   T3Importer
	ProjectID  string
	InstanceID string
	Atespace   string

	IncludeOwnThreads bool
	IncludeCrashed    bool
	IncludeSuspended  int
	SyncTitles        bool
	SyncSettled       bool
	LogOut            io.Writer
}

// SyncStats summarizes one sync pass.
type SyncStats struct {
	Considered     int
	Imported       int
	Existing       int
	Skipped        int
	Renamed        int
	SettledChanged int
	Errors         int
}

// Syncer polls t3-ate-bridge and imports/reconciles matching sessions in T3 Code.
type Syncer struct {
	cfg Config

	mu        sync.Mutex
	imported  map[string]struct{}
	lastState map[string]string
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
		cfg:       cfg,
		imported:  make(map[string]struct{}),
		lastState: make(map[string]string),
	}, nil
}

// SyncOnce performs a single poll, import, and state-reconciliation pass.
func (s *Syncer) SyncOnce(ctx context.Context) (SyncStats, error) {
	var stats SyncStats

	candidates, actorsByRef, err := s.collectCandidates(ctx)
	if err != nil {
		return stats, err
	}

	mgr, hasMgr := s.cfg.Importer.(T3ThreadManager)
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

		res, impErr := s.cfg.Importer.ImportSession(ctx, ImportSessionInput{
			InstanceID: s.cfg.InstanceID,
			ProjectID:  s.cfg.ProjectID,
			SessionID:  cand.SessionID,
			Title:      cand.Title,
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
		}
		s.mu.Unlock()

		if res != nil && res.Imported {
			stats.Imported++
			newlyImported[res.ThreadID] = struct{}{}
			fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: imported %s -> thread %s (%s)\n", cand.SessionID, res.ThreadID, cand.Title)
			if hasMgr && s.cfg.SyncSettled && cand.IsActor && acp.ActorShouldBeSettled(cand.ActorState) {
				if err := mgr.SetThreadSettled(ctx, res.ThreadID, true); err != nil {
					stats.Errors++
					fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: settle %s: %v\n", res.ThreadID, err)
				} else {
					stats.SettledChanged++
				}
			}
		} else {
			stats.Existing++
		}
	}

	if hasMgr && (s.cfg.SyncTitles || s.cfg.SyncSettled) {
		s.reconcileExistingThreads(ctx, mgr, actorsByRef, newlyImported, &stats)
	}

	return stats, nil
}

func (s *Syncer) reconcileExistingThreads(
	ctx context.Context,
	mgr T3ThreadManager,
	actorsByRef map[string]protocol.ActorSummary,
	newlyImported map[string]struct{},
	stats *SyncStats,
) {
	threads, err := mgr.ListProjectThreads(ctx, s.cfg.ProjectID)
	if err != nil {
		stats.Errors++
		fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: list project threads: %v\n", err)
		return
	}

	for _, th := range threads {
		if _, fresh := newlyImported[th.ID]; fresh {
			continue
		}
		atespace, actorName, ok := ParseImportedActorSessionID(th.ID, s.cfg.InstanceID)
		if !ok {
			continue
		}
		if s.cfg.Atespace != "" && atespace != s.cfg.Atespace {
			continue
		}

		prevAtespace, prevLabel, prevTitleState, titleManaged := acp.ParseManagedActorTitle(th.Title)
		isManaged := titleManaged && prevAtespace == atespace

		var desiredState, desiredTitle string
		if actor, exists := actorsByRef[atespace+"/"+actorName]; exists {
			desiredState = strings.ToUpper(strings.TrimSpace(actor.State))
			if desiredState == "" {
				desiredState = "UNKNOWN"
			}
			desiredTitle = acp.FormatActorSessionTitle(actor)
		} else {
			desiredState = acp.ActorStateDeleted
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

		s.mu.Lock()
		prevKnownState, hasKnownState := s.lastState[th.ID]
		s.mu.Unlock()

		var stateChanged bool
		switch {
		case isManaged:
			stateChanged = prevTitleState != desiredState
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

		if !reconcileErr {
			s.mu.Lock()
			s.lastState[th.ID] = desiredState
			s.mu.Unlock()
		}
	}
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
	Title      string
	UpdatedAt  string
	IsActor    bool
	ActorState string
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
			out = append(out, syncCandidate{
				SessionID: t.SessionID,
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

	suspendedCount := 0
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
			if s.cfg.IncludeSuspended <= 0 || suspendedCount >= s.cfg.IncludeSuspended {
				continue
			}
			suspendedCount++
		default:
			// Unknown non-suspended states are included so anomalies stay visible.
		}

		out = append(out, syncCandidate{
			SessionID:  acp.FormatActorSessionID(a.Atespace, a.Name),
			Title:      acp.FormatActorSessionTitle(a),
			IsActor:    true,
			ActorState: state,
		})
	}

	return out, actorsByRef, nil
}
