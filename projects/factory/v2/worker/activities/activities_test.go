package activities_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
)

type fakeATE struct {
	ateapi.UnimplementedControlServer
	previewSeen atomic.Int32
	deletedUID  string
}

func (f *fakeATE) checkPreview(ctx context.Context) {
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		for _, v := range md.Get(activities.ATEPreviewHeader) {
			if v == "true" {
				f.previewSeen.Add(1)
				return
			}
		}
	}
}

func (f *fakeATE) CreateActor(ctx context.Context, req *ateapi.CreateActorRequest) (*ateapi.Actor, error) {
	f.checkPreview(ctx)
	return &ateapi.Actor{
		Metadata: &ateapi.ResourceMetadata{
			Atespace: req.GetActor().GetMetadata().GetAtespace(),
			Name:     req.GetActor().GetMetadata().GetName(),
			Uid:      "actor-uid-123",
		},
	}, nil
}

func (f *fakeATE) ResumeActor(ctx context.Context, req *ateapi.ResumeActorRequest) (*ateapi.ResumeActorResponse, error) {
	f.checkPreview(ctx)
	return &ateapi.ResumeActorResponse{
		Resumed: true,
		Actor: &ateapi.Actor{
			Metadata: &ateapi.ResourceMetadata{Name: req.GetActor().GetName(), Uid: "actor-uid-123"},
			Status:   &ateapi.ActorStatus{State: ateapi.ActorState_ACTOR_STATE_RUNNING},
		},
	}, nil
}

func (f *fakeATE) GetActor(ctx context.Context, req *ateapi.GetActorRequest) (*ateapi.Actor, error) {
	f.checkPreview(ctx)
	return &ateapi.Actor{
		Metadata: &ateapi.ResourceMetadata{
			Atespace: req.GetActor().GetAtespace(),
			Name:     req.GetActor().GetName(),
			Uid:      "actor-uid-reconciled",
		},
	}, nil
}

func (f *fakeATE) DeleteActor(ctx context.Context, req *ateapi.DeleteActorRequest) (*ateapi.Actor, error) {
	f.checkPreview(ctx)
	f.deletedUID = req.GetOptions().GetUid()
	return &ateapi.Actor{}, nil
}

func TestRunnerActivitiesLifecycleAndConflict(t *testing.T) {
	ateSrv := &fakeATE{}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	grpcSrv := grpc.NewServer()
	ateapi.RegisterControlServer(grpcSrv, ateSrv)
	go func() { _ = grpcSrv.Serve(lis) }()
	t.Cleanup(grpcSrv.Stop)

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	var commitPolls atomic.Int32
	var forceConflict atomic.Bool
	artSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if forceConflict.Load() {
			http.Error(w, "manifest digest conflict", http.StatusConflict)
			return
		}
		switch r.URL.Path {
		case "/v1/grants/reserve":
			_ = json.NewEncoder(w).Encode(activities.ReserveGrantResult{GrantID: "grant-1"})
		case "/v1/grants/activate", "/v1/grants/revoke":
			w.WriteHeader(http.StatusOK)
		case "/v1/turns/turn-pilot-1/commit":
			n := commitPolls.Add(1)
			_ = json.NewEncoder(w).Encode(activities.AwaitTurnCommitResult{
				TurnID:         "turn-pilot-1",
				Committed:      n >= 2,
				ManifestKey:    "v2/runs/abc/0001-turn-pilot-1/manifest.json",
				ManifestSHA256: "sha256-deadbeef",
				Outcome:        "succeeded",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(artSrv.Close)

	acts := &activities.RunnerActivities{
		ATEClient:    ateapi.NewControlClient(conn),
		ArtifactsURL: artSrv.URL,
		HTTPClient:   artSrv.Client(),
	}
	ctx := context.Background()

	actorName := activities.DeterministicActorName("turn-pilot-1", 1)
	if actorName != activities.DeterministicActorName("turn-pilot-1", 1) {
		t.Fatal("DeterministicActorName must be deterministic")
	}

	reserved, err := acts.ReserveGrant(ctx, activities.ReserveGrantInput{
		TurnID:        "turn-pilot-1",
		Generation:    1,
		Atespace:      "factory-r-homelab",
		ActorTemplate: "coder-v2",
		ActorName:     actorName,
	})
	if err != nil || reserved.GrantID != "grant-1" {
		t.Fatalf("ReserveGrant = (%+v, %v)", reserved, err)
	}

	created, err := acts.CreateActor(ctx, activities.CreateActorInput{
		Atespace:      "factory-r-homelab",
		ActorTemplate: "coder-v2",
		ActorName:     actorName,
	})
	if err != nil || created.ActorUID != "actor-uid-123" {
		t.Fatalf("CreateActor = (%+v, %v)", created, err)
	}

	if err := acts.ActivateGrant(ctx, activities.ActivateGrantInput{
		GrantID:   reserved.GrantID,
		Atespace:  "factory-r-homelab",
		ActorName: actorName,
		ActorUID:  created.ActorUID,
	}); err != nil {
		t.Fatalf("ActivateGrant: %v", err)
	}

	resumed, err := acts.ResumeActor(ctx, activities.ResumeActorInput{
		Atespace:  "factory-r-homelab",
		ActorName: actorName,
	})
	if err != nil || !resumed.Resumed {
		t.Fatalf("ResumeActor = (%+v, %v)", resumed, err)
	}

	commit, err := acts.AwaitTurnCommit(ctx, activities.AwaitTurnCommitInput{
		TurnID:       "turn-pilot-1",
		PollInterval: 5 * time.Millisecond,
	})
	if err != nil || !commit.Committed || commit.ManifestSHA256 != "sha256-deadbeef" {
		t.Fatalf("AwaitTurnCommit = (%+v, %v)", commit, err)
	}

	if err := acts.RevokeGrant(ctx, activities.RevokeGrantInput{GrantID: reserved.GrantID, Reason: "completed"}); err != nil {
		t.Fatalf("RevokeGrant: %v", err)
	}

	if err := acts.DeleteActor(ctx, activities.DeleteActorInput{
		Atespace:  "factory-r-homelab",
		ActorName: actorName,
	}); err != nil {
		t.Fatalf("DeleteActor: %v", err)
	}
	if ateSrv.deletedUID != "actor-uid-reconciled" {
		t.Fatalf("expected DeleteActor to reconcile UID via GetActor, got %q", ateSrv.deletedUID)
	}
	if ateSrv.previewSeen.Load() < 4 {
		t.Fatalf("expected ate-preview-allowed header on every ATE RPC, saw %d", ateSrv.previewSeen.Load())
	}

	// Verify 409 Conflict from factory-artifacts becomes non-retryable HTTPConflict.
	forceConflict.Store(true)
	_, err = acts.ReserveGrant(ctx, activities.ReserveGrantInput{
		TurnID:   "turn-conflict",
		Atespace: "factory-r-homelab",
	})
	if !conflict.IsConflict(err) {
		t.Fatalf("expected non-retryable conflict error on HTTP 409, got %v", err)
	}
}
