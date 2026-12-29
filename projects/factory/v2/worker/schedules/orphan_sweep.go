// invariant: HOME-1457-1
package schedules

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
)

const (
	// DefaultOrphanGraceWindow protects newly created actors and defends against
	// stale ListActors pagination (v2-architecture.md Protocol rule 7).
	DefaultOrphanGraceWindow = 90 * time.Second

	orphanListPageSize = 100
	orphanMaxPages     = 100
)

// ActiveGrant describes one non-terminal turn grant reported by factory-artifacts
// (or factory-artifacts-intsec). SweepOrphanActors never queries Substrate Postgres.
type ActiveGrant struct {
	TurnID     string `json:"turn_id"`
	Atespace   string `json:"atespace"`
	ActorName  string `json:"actor_name"`
	ActorUID   string `json:"actor_uid,omitempty"`
	Generation int64  `json:"generation"`
	State      string `json:"state"`
}

// ActiveGrantLister queries active/reserved turn grants from factory-artifacts
// (or factory-artifacts-intsec) for a single atespace.
type ActiveGrantLister interface {
	ListActiveGrants(ctx context.Context, atespace string) ([]ActiveGrant, error)
}

// OrphanSweepInput configures one SweepOrphanActors pass over owned atespaces.
type OrphanSweepInput struct {
	Atespaces   []string      `json:"atespaces"`
	GraceWindow time.Duration `json:"grace_window,omitempty"`
}

// OrphanSweepResult is the compact (< 16 KiB) summary of an orphan sweep pass.
type OrphanSweepResult struct {
	AtespacesScanned int `json:"atespaces_scanned"`
	ActorsInspected  int `json:"actors_inspected"`
	SeedsSkipped     int `json:"seeds_skipped"`
	ActiveKept       int `json:"active_kept"`
	GraceSkipped     int `json:"grace_skipped"`
	OrphansDeleted   int `json:"orphans_deleted"`
}

// OrphanSweeper sweeps unowned non-seed Substrate actors via ateapi.ListActors
// and ateapi.DeleteActor without reading Substrate Postgres (HOME-1457-1).
type OrphanSweeper struct {
	ATEClient ateapi.ControlClient
	Grants    ActiveGrantLister
	Now       func() time.Time
}

func (s *OrphanSweeper) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Sweep inspects every configured atespace, skips FORK_ROLE_SEED actors, keeps
// actors owned by an active grant (matching actor_name and UID/generation) or
// younger than GraceWindow (default 90s), re-checks ownership before deletion
// to guard against stale ListActors pagination, and deletes orphans with UID fencing.
func (s *OrphanSweeper) Sweep(ctx context.Context, in OrphanSweepInput) (OrphanSweepResult, error) {
	if s.ATEClient == nil {
		return OrphanSweepResult{}, errors.New("orphan sweep: ateapi client not configured")
	}
	if s.Grants == nil {
		return OrphanSweepResult{}, errors.New("orphan sweep: active grant lister not configured")
	}
	grace := in.GraceWindow
	if grace <= 0 {
		grace = DefaultOrphanGraceWindow
	}

	var res OrphanSweepResult
	var errs []error
	outCtx := metadata.AppendToOutgoingContext(ctx, activities.ATEPreviewHeader, "true")

	for _, rawSpace := range in.Atespaces {
		atespace := strings.TrimSpace(rawSpace)
		if atespace == "" {
			continue
		}
		res.AtespacesScanned++

		grants, err := s.Grants.ListActiveGrants(ctx, atespace)
		if err != nil {
			errs = append(errs, fmt.Errorf("list active grants %q: %w", atespace, err))
			continue
		}
		owned := indexActiveGrants(grants)

		actors, err := listAllActors(outCtx, s.ATEClient, atespace)
		if err != nil {
			errs = append(errs, fmt.Errorf("list actors %q: %w", atespace, err))
			continue
		}

		// Re-fetch grants after paginated ListActors to defend against actors
		// whose grant was reserved after the initial grant snapshot.
		var refreshed map[string][]ActiveGrant
		now := s.now()

		for _, actor := range actors {
			if actor == nil {
				continue
			}
			res.ActorsInspected++

			if actor.GetStatus().GetFork().GetRole() == ateapi.ForkRole_FORK_ROLE_SEED {
				res.SeedsSkipped++
				continue
			}

			meta := actor.GetMetadata()
			name := strings.TrimSpace(meta.GetName())
			uid := strings.TrimSpace(meta.GetUid())
			if name == "" {
				continue
			}

			if isActorOwned(owned, name, uid) {
				res.ActiveKept++
				continue
			}

			if createdAt := meta.GetCreateTime(); createdAt != nil {
				if age := now.Sub(createdAt.AsTime()); age < grace {
					res.GraceSkipped++
					continue
				}
			} else {
				// Fail safe when create_time is absent: do not delete an actor
				// whose age cannot be verified against the 90s grace window.
				res.GraceSkipped++
				continue
			}

			// Re-verify against a fresh grant snapshot once per atespace before
			// deleting any candidate to defend against stale ListActors pagination.
			if refreshed == nil {
				latest, rErr := s.Grants.ListActiveGrants(ctx, atespace)
				if rErr != nil {
					errs = append(errs, fmt.Errorf("recheck active grants %q: %w", atespace, rErr))
					break
				}
				refreshed = indexActiveGrants(latest)
			}
			if isActorOwned(refreshed, name, uid) {
				res.ActiveKept++
				continue
			}

			_, delErr := s.ATEClient.DeleteActor(outCtx, &ateapi.DeleteActorRequest{
				Actor: &ateapi.ObjectRef{
					Atespace: atespace,
					Name:     name,
				},
				Options: &ateapi.DeleteOptions{
					Uid: uid,
				},
			})
			if status.Code(delErr) == codes.NotFound {
				continue
			}
			if delErr != nil {
				errs = append(errs, fmt.Errorf("delete orphan actor %s/%s (uid=%s): %w", atespace, name, uid, delErr))
				continue
			}
			res.OrphansDeleted++
		}
	}

	return res, errors.Join(errs...)
}

func indexActiveGrants(grants []ActiveGrant) map[string][]ActiveGrant {
	idx := make(map[string][]ActiveGrant, len(grants))
	for _, g := range grants {
		state := strings.ToLower(strings.TrimSpace(g.State))
		if state == "revoked" || state == "expired" || state == "committed" {
			continue
		}
		name := strings.TrimSpace(g.ActorName)
		if name == "" {
			continue
		}
		idx[name] = append(idx[name], g)
	}
	return idx
}

func isActorOwned(owned map[string][]ActiveGrant, actorName, actorUID string) bool {
	list := owned[actorName]
	if len(list) == 0 {
		return false
	}
	for _, g := range list {
		gUID := strings.TrimSpace(g.ActorUID)
		// A reserved grant (pre-ActivateGrant) has empty ActorUID and owns the
		// deterministic actor_name; an active grant owns only the matching UID
		// so a stale actor from a previous generation is swept. The state of the
		// actor does not count: a parked orchestrator is suspended for days, and
		// its UID stays the same.
		if gUID == "" || gUID == actorUID {
			return true
		}
	}
	return false
}

func listAllActors(ctx context.Context, client ateapi.ControlClient, atespace string) ([]*ateapi.Actor, error) {
	var all []*ateapi.Actor
	var pageToken string
	for page := 0; page < orphanMaxPages; page++ {
		resp, err := client.ListActors(ctx, &ateapi.ListActorsRequest{
			Atespace: atespace,
			Options: &ateapi.ListOptions{
				PageSize:  orphanListPageSize,
				PageToken: pageToken,
			},
		})
		if err != nil {
			return nil, fmt.Errorf("page %d: %w", page, err)
		}
		all = append(all, resp.GetActors()...)
		next := resp.GetNextPageToken()
		if next == "" {
			return all, nil
		}
		if next == pageToken {
			return nil, fmt.Errorf("repeated page token %q", next)
		}
		pageToken = next
	}
	return nil, fmt.Errorf("exceeded %d pages", orphanMaxPages)
}
