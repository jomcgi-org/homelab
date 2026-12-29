package schedules_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
)

type fakeATEControlClient struct {
	ateapi.ControlClient
	pages   map[string][]*ateapi.ListActorsResponse
	deleted []string
	delErr  map[string]error
}

func (f *fakeATEControlClient) ListActors(_ context.Context, req *ateapi.ListActorsRequest, _ ...grpc.CallOption) (*ateapi.ListActorsResponse, error) {
	ps := f.pages[req.GetAtespace()]
	idx := 0
	if req.GetOptions().GetPageToken() == "p2" {
		idx = 1
	}
	if idx >= len(ps) {
		return &ateapi.ListActorsResponse{}, nil
	}
	return ps[idx], nil
}

func (f *fakeATEControlClient) DeleteActor(_ context.Context, req *ateapi.DeleteActorRequest, _ ...grpc.CallOption) (*ateapi.Actor, error) {
	key := req.GetActor().GetAtespace() + "/" + req.GetActor().GetName() + "@" + req.GetOptions().GetUid()
	if err, ok := f.delErr[key]; ok {
		return nil, err
	}
	f.deleted = append(f.deleted, key)
	return &ateapi.Actor{}, nil
}

type fakeGrantLister struct {
	calls  int
	grants func(call int, atespace string) ([]schedules.ActiveGrant, error)
}

func (f *fakeGrantLister) ListActiveGrants(_ context.Context, atespace string) ([]schedules.ActiveGrant, error) {
	f.calls++
	return f.grants(f.calls, atespace)
}

func TestSweepOrphanActorsEnforcesSeedGraceAndRecheck(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	oldTime := timestamppb.New(now.Add(-5 * time.Minute))
	youngTime := timestamppb.New(now.Add(-30 * time.Second))

	ate := &fakeATEControlClient{
		pages: map[string][]*ateapi.ListActorsResponse{
			"factory-r-homelab": {
				{
					NextPageToken: "p2",
					Actors: []*ateapi.Actor{
						// Seed actor: must NEVER be deleted even when old and unowned.
						{
							Metadata: &ateapi.ResourceMetadata{Atespace: "factory-r-homelab", Name: "seed-1", Uid: "uid-seed", CreateTime: oldTime},
							Status:   &ateapi.ActorStatus{Fork: &ateapi.ActorFork{Role: ateapi.ForkRole_FORK_ROLE_SEED}},
						},
						// Owned active actor: must be kept.
						{
							Metadata: &ateapi.ResourceMetadata{Atespace: "factory-r-homelab", Name: "turn-owned", Uid: "uid-owned", CreateTime: oldTime},
							Status:   &ateapi.ActorStatus{Fork: &ateapi.ActorFork{Role: ateapi.ForkRole_FORK_ROLE_FORK}},
						},
						// Young actor inside 90s grace window: must be kept.
						{
							Metadata: &ateapi.ResourceMetadata{Atespace: "factory-r-homelab", Name: "turn-young", Uid: "uid-young", CreateTime: youngTime},
						},
					},
				},
				{
					Actors: []*ateapi.Actor{
						// Genuine orphan: old, non-seed, no grant.
						{
							Metadata: &ateapi.ResourceMetadata{Atespace: "factory-r-homelab", Name: "turn-orphan", Uid: "uid-orphan", CreateTime: oldTime},
						},
						// Stale generation actor: same name as active grant, wrong UID -> must be swept!
						{
							Metadata: &ateapi.ResourceMetadata{Atespace: "factory-r-homelab", Name: "turn-owned", Uid: "uid-stale-gen", CreateTime: oldTime},
						},
						// Newly-granted actor appearing during pagination recheck -> must be kept!
						{
							Metadata: &ateapi.ResourceMetadata{Atespace: "factory-r-homelab", Name: "turn-raced", Uid: "uid-raced", CreateTime: oldTime},
						},
						// Already-gone orphan returning NotFound -> ignored idempotently.
						{
							Metadata: &ateapi.ResourceMetadata{Atespace: "factory-r-homelab", Name: "turn-gone", Uid: "uid-gone", CreateTime: oldTime},
						},
					},
				},
			},
		},
		delErr: map[string]error{
			"factory-r-homelab/turn-gone@uid-gone": status.Error(codes.NotFound, "gone"),
		},
	}

	grants := &fakeGrantLister{
		grants: func(call int, _ string) ([]schedules.ActiveGrant, error) {
			base := []schedules.ActiveGrant{
				{TurnID: "t1", Atespace: "factory-r-homelab", ActorName: "turn-owned", ActorUID: "uid-owned", Generation: 2, State: "active"},
				// Revoked grant must NOT protect turn-orphan.
				{TurnID: "t2", Atespace: "factory-r-homelab", ActorName: "turn-orphan", ActorUID: "uid-orphan", Generation: 1, State: "revoked"},
			}
			if call >= 2 {
				// Recheck sees grant for turn-raced!
				base = append(base, schedules.ActiveGrant{
					TurnID: "t3", Atespace: "factory-r-homelab", ActorName: "turn-raced", ActorUID: "uid-raced", Generation: 1, State: "active",
				})
			}
			return base, nil
		},
	}

	sweeper := &schedules.OrphanSweeper{
		ATEClient: ate,
		Grants:    grants,
		Now:       func() time.Time { return now },
	}
	res, err := sweeper.Sweep(context.Background(), schedules.OrphanSweepInput{
		Atespaces: []string{"factory-r-homelab"},
	})
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if res.AtespacesScanned != 1 || res.ActorsInspected != 7 || res.SeedsSkipped != 1 || res.ActiveKept != 2 || res.GraceSkipped != 1 || res.OrphansDeleted != 2 {
		t.Fatalf("unexpected OrphanSweepResult: %+v", res)
	}
	wantDeleted := []string{
		"factory-r-homelab/turn-orphan@uid-orphan",
		"factory-r-homelab/turn-owned@uid-stale-gen",
	}
	if !slices.Equal(ate.deleted, wantDeleted) {
		t.Fatalf("deleted = %v, want %v", ate.deleted, wantDeleted)
	}
}

func TestSweepOrphanActorsReportsWhatStays(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	actor := func(name string, created *timestamppb.Timestamp) *ateapi.Actor {
		return &ateapi.Actor{Metadata: &ateapi.ResourceMetadata{Atespace: "factory-r-homelab", Name: name, Uid: "u", CreateTime: created}}
	}
	old := timestamppb.New(now.Add(-time.Hour))
	ate := &fakeATEControlClient{
		pages: map[string][]*ateapi.ListActorsResponse{"factory-r-homelab": {{
			Actors: []*ateapi.Actor{actor("turn-no-age", nil), actor("turn-stays", old), actor("turn-orphan", old)},
		}}},
		delErr: map[string]error{"factory-r-homelab/turn-stays@u": status.Error(codes.Unavailable, "down")},
	}
	sweeper := &schedules.OrphanSweeper{
		ATEClient: ate, Now: func() time.Time { return now },
		Grants: &fakeGrantLister{grants: func(int, string) ([]schedules.ActiveGrant, error) { return nil, nil }},
	}
	res, err := sweeper.Sweep(context.Background(), schedules.OrphanSweepInput{Atespaces: []string{"factory-r-homelab"}})
	if !errors.Is(err, ate.delErr["factory-r-homelab/turn-stays@u"]) {
		t.Errorf("got %v, want the error of the delete that failed", err)
	}
	if res.GraceSkipped != 1 || !slices.Equal(ate.deleted, []string{"factory-r-homelab/turn-orphan@u"}) {
		t.Errorf("deleted %v with %+v, want only the orphan with an age", ate.deleted, res)
	}
}

// An orchestrator stays suspended between its turns for hours or days. Its grant
// owns it in this time, whatever the state and the age of the actor are.
func TestSweepKeepsAParkedOrchestratorUntilItsGrantEnds(t *testing.T) {
	const atespace, name, uid = "factory-r-homelab-orchestrator", "turn-parked-g1", "uid-parked"
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	grant := func(state string) []schedules.ActiveGrant {
		return []schedules.ActiveGrant{{TurnID: "feature-t1", Atespace: atespace, ActorName: name, ActorUID: uid, Generation: 1, State: state}}
	}
	for state, tc := range map[string]struct {
		grants  []schedules.ActiveGrant
		kept    int
		deleted []string
	}{
		"active":    {grants: grant("active"), kept: 1},
		"revoked":   {grants: grant("revoked"), deleted: []string{atespace + "/" + name + "@" + uid}},
		"expired":   {grants: grant("expired"), deleted: []string{atespace + "/" + name + "@" + uid}},
		"committed": {grants: grant("committed"), deleted: []string{atespace + "/" + name + "@" + uid}},
		// factory-artifacts lists no ended grant.
		"not listed": {deleted: []string{atespace + "/" + name + "@" + uid}},
	} {
		t.Run(state, func(t *testing.T) {
			ate := &fakeATEControlClient{pages: map[string][]*ateapi.ListActorsResponse{atespace: {{Actors: []*ateapi.Actor{{
				Metadata: &ateapi.ResourceMetadata{Atespace: atespace, Name: name, Uid: uid, CreateTime: timestamppb.New(now.Add(-24 * time.Hour))},
				Status:   &ateapi.ActorStatus{State: ateapi.ActorState_ACTOR_STATE_SUSPENDED},
			}}}}}}
			sweeper := &schedules.OrphanSweeper{
				ATEClient: ate, Now: func() time.Time { return now },
				Grants: &fakeGrantLister{grants: func(int, string) ([]schedules.ActiveGrant, error) { return tc.grants, nil }},
			}
			res, err := sweeper.Sweep(context.Background(), schedules.OrphanSweepInput{Atespaces: []string{atespace}})
			if err != nil {
				t.Fatal(err)
			}
			if res.ActiveKept != tc.kept || res.OrphansDeleted != len(tc.deleted) || !slices.Equal(ate.deleted, tc.deleted) {
				t.Errorf("result = %+v, deleted = %v", res, ate.deleted)
			}
		})
	}
}
