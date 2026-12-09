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
// automatically imported into a T3 Code project.
type Config struct {
	Bridge     acp.BridgeClient
	Importer   T3Importer
	ProjectID  string
	InstanceID string
	Atespace   string

	IncludeOwnThreads bool
	IncludeCrashed    bool
	IncludeSuspended  int
	LogOut            io.Writer
}

// SyncStats summarizes one sync pass.
type SyncStats struct {
	Considered int
	Imported   int
	Existing   int
	Skipped    int
	Errors     int
}

// Syncer polls t3-ate-bridge and imports matching sessions into T3 Code.
type Syncer struct {
	cfg Config

	mu       sync.Mutex
	imported map[string]struct{}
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
		cfg:      cfg,
		imported: make(map[string]struct{}),
	}, nil
}

// SyncOnce performs a single poll-and-import pass.
func (s *Syncer) SyncOnce(ctx context.Context) (SyncStats, error) {
	var stats SyncStats

	candidates, err := s.collectCandidates(ctx)
	if err != nil {
		return stats, err
	}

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
		s.mu.Unlock()

		if res != nil && res.Imported {
			stats.Imported++
			fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: imported %s -> thread %s (%s)\n", cand.SessionID, res.ThreadID, cand.Title)
		} else {
			stats.Existing++
		}
	}

	return stats, nil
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
	SessionID string
	Title     string
	UpdatedAt string
}

func (s *Syncer) collectCandidates(ctx context.Context) ([]syncCandidate, error) {
	var (
		out                []syncCandidate
		seenThreadSessions = make(map[string]struct{})
		seenActorNames     = make(map[string]struct{})
	)

	if s.cfg.IncludeOwnThreads {
		threadsResp, err := s.cfg.Bridge.ListThreads(ctx, "")
		if err != nil {
			return nil, fmt.Errorf("list bridge threads: %w", err)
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
		return nil, fmt.Errorf("list bridge actors: %w", err)
	}

	actors := make([]protocol.ActorSummary, len(actorsResp.Actors))
	copy(actors, actorsResp.Actors)
	acp.SortActorsForSessionList(actors)

	suspendedCount := 0
	for _, a := range actors {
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

		state := strings.ToUpper(strings.TrimSpace(a.State))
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
			SessionID: acp.FormatActorSessionID(a.Atespace, a.Name),
			Title:     acp.FormatActorSessionTitle(a),
		})
	}

	return out, nil
}
