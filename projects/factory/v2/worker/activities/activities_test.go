package activities_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.temporal.io/sdk/temporal"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
)

type fakeATE struct {
	ateapi.UnimplementedControlServer
	mu                sync.Mutex
	previewSeen       atomic.Int32
	deletedUID        string
	egressPolicies    []*ateapi.CreateActorEgressPolicyRequest
	egressAlreadyOnce atomic.Bool
	actorState        ateapi.ActorState
	forkStatus        *ateapi.ActorFork
	getActorErr       error
	resumeErr         error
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

func (f *fakeATE) CreateActorEgressPolicy(ctx context.Context, req *ateapi.CreateActorEgressPolicyRequest) (*ateapi.EgressPolicy, error) {
	f.checkPreview(ctx)
	if f.egressAlreadyOnce.CompareAndSwap(true, false) {
		return nil, status.Error(codes.AlreadyExists, "already exists")
	}
	f.mu.Lock()
	f.egressPolicies = append(f.egressPolicies, req)
	f.mu.Unlock()
	return req.GetEgressPolicy(), nil
}

func (f *fakeATE) ResumeActor(ctx context.Context, req *ateapi.ResumeActorRequest) (*ateapi.ResumeActorResponse, error) {
	f.checkPreview(ctx)
	if f.resumeErr != nil {
		return nil, f.resumeErr
	}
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
	f.mu.Lock()
	st := f.actorState
	fork := f.forkStatus
	getErr := f.getActorErr
	f.mu.Unlock()
	if getErr != nil {
		return nil, getErr
	}
	if st == ateapi.ActorState_ACTOR_STATE_UNSPECIFIED {
		st = ateapi.ActorState_ACTOR_STATE_RUNNING
	}
	return &ateapi.Actor{
		Metadata: &ateapi.ResourceMetadata{
			Atespace: req.GetActor().GetAtespace(),
			Name:     req.GetActor().GetName(),
			Uid:      "actor-uid-reconciled",
		},
		Status: &ateapi.ActorStatus{State: st, Fork: fork},
	}, nil
}

func (f *fakeATE) DeleteActor(ctx context.Context, req *ateapi.DeleteActorRequest) (*ateapi.Actor, error) {
	f.checkPreview(ctx)
	f.mu.Lock()
	f.deletedUID = req.GetOptions().GetUid()
	f.mu.Unlock()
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
	var sawActivateActorName string
	var sawPutInputBody string
	artSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if forceConflict.Load() {
			http.Error(w, "manifest digest conflict", http.StatusConflict)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/grants/reserve":
			var req map[string]any
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"turn_id":    req["turn_id"],
				"actor_name": req["actor_name"],
			})
		case r.Method == http.MethodPut && r.URL.Path == "/internal/v1/grants/turn-pilot-1/inputs/repo.bundle":
			b, _ := io.ReadAll(r.Body)
			sawPutInputBody = string(b)
			_ = json.NewEncoder(w).Encode(activities.InputRef{
				Name:   "repo.bundle",
				S3Key:  "inputs/turn-pilot-1/repo.bundle",
				SHA256: r.Header.Get("X-Content-SHA256"),
				Path:   "/v1/inputs/repo.bundle",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/grants/turn-pilot-1/activate":
			var req struct {
				ActorUID  string `json:"actor_uid"`
				ActorName string `json:"actor_name"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ActorUID == "" {
				http.Error(w, "bad activate", http.StatusBadRequest)
				return
			}
			sawActivateActorName = req.ActorName
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/grants/turn-pilot-1/revoke":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/internal/v1/grants/turn-pilot-1":
			n := commitPolls.Add(1)
			state := "active"
			if n >= 2 {
				state = "committed"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"grant": map[string]any{
					"turn_id": "turn-pilot-1",
					"state":   state,
				},
				"committed":       n >= 2,
				"manifest_key":    "v2/runs/abc/0001-turn-pilot-1/manifest.json",
				"manifest_sha256": "sha256-deadbeef",
				"outcome":         "succeeded",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(artSrv.Close)

	acts := &activities.RunnerActivities{
		ATEClient:          ateapi.NewControlClient(conn),
		ArtifactsURL:       artSrv.URL,
		ArtifactsActorHost: "factory-artifacts.factory.example.test",
		ArtifactsAudience:  "factory-artifacts",
		BrokerActorHost:    "factory-broker.factory.example.test",
		HTTPClient:         artSrv.Client(),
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
		Assignment: &activities.TurnAssignment{
			CLI:     "command",
			Command: []string{"echo", "ok"},
		},
	})
	if err != nil || reserved.GrantID != "turn-pilot-1" {
		t.Fatalf("ReserveGrant = (%+v, %v)", reserved, err)
	}

	staged, err := acts.PutInput(ctx, activities.PutInputInput{
		TurnID: "turn-pilot-1",
		Name:   "repo.bundle",
		Data:   []byte("bundle-bytes"),
	})
	if err != nil || staged.Name != "repo.bundle" || sawPutInputBody != "bundle-bytes" {
		t.Fatalf("PutInput = (%+v, %v) body=%q", staged, err, sawPutInputBody)
	}

	created, err := acts.CreateActor(ctx, activities.CreateActorInput{
		Atespace:      "factory-r-homelab",
		ActorTemplate: "coder-v2",
		ActorName:     actorName,
	})
	if err != nil || created.ActorUID != "actor-uid-123" {
		t.Fatalf("CreateActor = (%+v, %v)", created, err)
	}

	// CreateActorEgressPolicy creates both artifacts and broker rules, and treats AlreadyExists idempotently.
	if err := acts.CreateActorEgressPolicy(ctx, activities.CreateActorEgressPolicyInput{
		Atespace:  "factory-r-homelab",
		ActorName: actorName,
	}); err != nil {
		t.Fatalf("CreateActorEgressPolicy: %v", err)
	}
	ateSrv.egressAlreadyOnce.Store(true)
	if err := acts.CreateActorEgressPolicy(ctx, activities.CreateActorEgressPolicyInput{
		Atespace:  "factory-r-homelab",
		ActorName: actorName,
	}); err != nil {
		t.Fatalf("CreateActorEgressPolicy AlreadyExists retry: %v", err)
	}
	if len(ateSrv.egressPolicies) != 1 {
		t.Fatalf("expected 1 stored egress policy, got %d", len(ateSrv.egressPolicies))
	}
	if gotName := ateSrv.egressPolicies[0].GetEgressPolicy().GetMetadata().GetName(); gotName != "default" {
		t.Fatalf("egress policy name = %q, want %q", gotName, "default")
	}
	rules := ateSrv.egressPolicies[0].GetEgressPolicy().GetRules()
	if len(rules) != 2 {
		t.Fatalf("expected 2 egress rules (artifacts + broker), got %d", len(rules))
	}
	if got := rules[0].GetHttp().GetHostnames(); len(got) != 1 || got[0] != "factory-artifacts.factory.example.test" {
		t.Fatalf("artifacts egress hostnames = %v", got)
	}
	if got := rules[0].GetHttp().GetEffects().GetReplaceHeaders(); len(got) != 1 ||
		got[0].GetHeader() != "Authorization" || got[0].GetPrefix() != "Bearer " ||
		got[0].GetActorJwt().GetAudiences()[0] != "factory-artifacts" ||
		got[0].GetActorJwt().GetExpirationSeconds() != 900 {
		t.Fatalf("unexpected artifacts replace_headers: %+v", got)
	}
	if got := rules[1].GetHttp().GetHostnames(); len(got) != 1 || got[0] != "factory-broker.factory.example.test" {
		t.Fatalf("broker egress hostnames = %v", got)
	}
	if got := rules[1].GetHttp().GetEffects().GetReplaceHeaders(); len(got) != 2 ||
		got[0].GetHeader() != "Authorization" || got[0].GetPrefix() != "Bearer " ||
		got[0].GetActorJwt().GetExpirationSeconds() != 900 ||
		got[1].GetHeader() != "x-api-key" || got[1].GetPrefix() != "" ||
		got[1].GetActorJwt().GetAudiences()[0] != "factory-broker" ||
		got[1].GetActorJwt().GetExpirationSeconds() != 900 {
		t.Fatalf("unexpected broker replace_headers: %+v", got)
	}

	if err := acts.ActivateGrant(ctx, activities.ActivateGrantInput{
		GrantID:   reserved.GrantID,
		Atespace:  "factory-r-homelab",
		ActorName: actorName,
		ActorUID:  created.ActorUID,
	}); err != nil {
		t.Fatalf("ActivateGrant: %v", err)
	}
	if sawActivateActorName != actorName {
		t.Fatalf("ActivateGrant actor_name = %q, want %q", sawActivateActorName, actorName)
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
		Atespace:     "factory-r-homelab",
		ActorName:    actorName,
		PollInterval: 5 * time.Millisecond,
	})
	if err != nil || !commit.Committed || commit.ManifestSHA256 != "sha256-deadbeef" || commit.Outcome != "succeeded" {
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
	if ateSrv.previewSeen.Load() < 6 {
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

func TestAwaitTurnCommitNonRetryableOnActorExitWithoutCommit(t *testing.T) {
	ctx := context.Background()
	ateSrv := &fakeATE{
		actorState: ateapi.ActorState_ACTOR_STATE_SUSPENDED,
		forkStatus: &ateapi.ActorFork{
			ExitCode: 1,
			ExitTime: timestamppb.Now(),
		},
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	grpcSrv := grpc.NewServer()
	ateapi.RegisterControlServer(grpcSrv, ateSrv)
	go func() { _ = grpcSrv.Serve(lis) }()
	defer grpcSrv.Stop()

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	artSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"grant":     map[string]any{"turn_id": "turn-exited", "state": "active"},
			"committed": false,
		})
	}))
	defer artSrv.Close()

	acts := &activities.RunnerActivities{
		ArtifactsURL: artSrv.URL,
		HTTPClient:   artSrv.Client(),
		ATEClient:    ateapi.NewControlClient(conn),
	}
	_, err = acts.AwaitTurnCommit(ctx, activities.AwaitTurnCommitInput{
		TurnID:       "turn-exited",
		Atespace:     "factory-r-homelab",
		ActorName:    "turn-exited-g1",
		PollInterval: 5 * time.Millisecond,
	})
	var appErr *temporal.ApplicationError
	if !errors.As(err, &appErr) || !appErr.NonRetryable() || appErr.Type() != "ActorExitedWithoutCommit" {
		t.Fatalf("AwaitTurnCommit err = %v, want NonRetryable ActorExitedWithoutCommit", err)
	}
}

func TestAwaitTurnCommitNonRetryableOnActorNotFound(t *testing.T) {
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	ateSrv := &fakeATE{
		getActorErr: status.Error(codes.NotFound, "Actor factory-r-homelab-review/turn-gone-g1 not found"),
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	grpcSrv := grpc.NewServer()
	ateapi.RegisterControlServer(grpcSrv, ateSrv)
	go func() { _ = grpcSrv.Serve(lis) }()
	defer grpcSrv.Stop()

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	code := http.StatusOK
	artSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"grant":     map[string]any{"turn_id": "turn-gone", "state": "active"},
			"committed": false,
		})
	}))
	defer artSrv.Close()

	acts := &activities.RunnerActivities{
		ArtifactsURL: artSrv.URL,
		HTTPClient:   artSrv.Client(),
		ATEClient:    ateapi.NewControlClient(conn),
	}
	// 404 is an answer: factory-artifacts has no grant for the turn.
	for _, code = range []int{http.StatusOK, http.StatusNotFound} {
		_, err = acts.AwaitTurnCommit(ctx, activities.AwaitTurnCommitInput{
			TurnID:       "turn-gone",
			Atespace:     "factory-r-homelab-review",
			ActorName:    "turn-gone-g1",
			PollInterval: 5 * time.Millisecond,
		})
		var appErr *temporal.ApplicationError
		if !errors.As(err, &appErr) || !appErr.NonRetryable() || appErr.Type() != "ActorNotFound" {
			t.Fatalf("AwaitTurnCommit with HTTP %d for the grant: %v, want NonRetryable ActorNotFound", code, err)
		}
	}
}

// The actor commits and exits, and factory-artifacts is down at the next poll.
func TestAwaitTurnCommitKeepsPaidTurnThroughOutage(t *testing.T) {
	for name, ate := range map[string]*fakeATE{
		"exited": {forkStatus: &ateapi.ActorFork{ExitTime: timestamppb.Now()}},
		"gone":   {getActorErr: status.Error(codes.NotFound, "not found")},
	} {
		t.Run(name, func(t *testing.T) {
			lis, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			grpcSrv := grpc.NewServer()
			ateapi.RegisterControlServer(grpcSrv, ate)
			go func() { _ = grpcSrv.Serve(lis) }()
			defer grpcSrv.Stop()
			conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			var reads atomic.Int32
			artSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if reads.Add(1) <= 5 {
					http.Error(w, "database is down", http.StatusServiceUnavailable)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"committed": true, "manifest_sha256": "sha-1"})
			}))
			defer artSrv.Close()

			acts := &activities.RunnerActivities{
				ArtifactsURL: artSrv.URL,
				HTTPClient:   artSrv.Client(),
				ATEClient:    ateapi.NewControlClient(conn),
			}
			res, err := acts.AwaitTurnCommit(context.Background(), activities.AwaitTurnCommitInput{
				TurnID:       "turn-1",
				Atespace:     "factory-r-homelab",
				ActorName:    "turn-1-g1",
				PollInterval: 5 * time.Millisecond,
			})
			if err != nil || !res.Committed || res.ManifestSHA256 != "sha-1" {
				t.Fatalf("AwaitTurnCommit = %+v, %v, want the bundle of the turn", res, err)
			}
		})
	}
}

// A resident turn-agent commits a wake as a blob, and its grant stays active.
func TestAwaitTurnCommitTakesTheLatestWakeOfAResidentTurn(t *testing.T) {
	blob := func(name, sum string) map[string]any { return map[string]any{"name": name, "sha256": sum} }
	wakes := []map[string]any{
		blob("wakes/0001/manifest.json", "sha-1"), blob("wakes/0002/manifest.json", "sha-2"),
		blob("wakes/0003/result.json", "sha-3"), blob("x/wakes/0004/manifest.json", "sha-4"),
	}
	for name, tc := range map[string]struct {
		resident, state string
		blobs           []map[string]any
		want            string
	}{
		"resident":                     {"true", "active", wakes, "sha-2"},
		"the grant ended after a wake": {"true", "expired", wakes, "sha-2"},
		"a wake without its manifest":  {"true", "active", wakes[2:], ""},
		"not resident":                 {"", "active", wakes, ""},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"committed": false, "blobs": tc.blobs, "grant": map[string]any{
					"turn_id": "t", "state": tc.state, "output_prefix": "turns/t",
					"assignment": map[string]any{"env": map[string]string{"TURN_AGENT_RESIDENT": tc.resident}},
				}})
			}))
			defer srv.Close()
			ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
			if tc.want == "" {
				stop()
				ctx, stop = context.WithTimeout(t.Context(), 100*time.Millisecond)
			}
			defer stop()
			acts := &activities.RunnerActivities{ArtifactsURL: srv.URL, HTTPClient: srv.Client()}
			res, err := acts.AwaitTurnCommit(ctx, activities.AwaitTurnCommitInput{TurnID: "t", PollInterval: 5 * time.Millisecond})
			if tc.want == "" {
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("AwaitTurnCommit = %+v, %v, want no commit", res, err)
				}
				return
			}
			if err != nil || !res.Committed || res.ManifestSHA256 != tc.want || res.ManifestKey != "turns/t/wakes/0002/manifest.json" {
				t.Fatalf("AwaitTurnCommit = %+v, %v", res, err)
			}
		})
	}
}

// parkedATE is an actor that suspends again after its first wake call fails.
type parkedATE struct {
	fakeATE
	wakes atomic.Int32
}

func (f *parkedATE) ResumeActor(ctx context.Context, req *ateapi.ResumeActorRequest) (*ateapi.ResumeActorResponse, error) {
	if f.wakes.Add(1) == 1 {
		return nil, status.Error(codes.ResourceExhausted, "no worker")
	}
	f.mu.Lock()
	f.actorState = ateapi.ActorState_ACTOR_STATE_RUNNING
	f.mu.Unlock()
	return f.fakeATE.ResumeActor(ctx, req)
}

// The wait for a later request wakes the parked actor, and takes only the wake
// that carried this request.
func TestAwaitTurnCommitWakesAParkedActorForItsRequest(t *testing.T) {
	ate := &parkedATE{}
	ate.actorState = ateapi.ActorState_ACTOR_STATE_SUSPENDED
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	grpcSrv := grpc.NewServer()
	ateapi.RegisterControlServer(grpcSrv, ate)
	go func() { _ = grpcSrv.Serve(lis) }()
	defer grpcSrv.Stop()
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	var blobs []map[string]any
	for _, name := range []string{
		"wakes/0001/request-0001", "wakes/0001/manifest.json",
		"wakes/0002/manifest.json", // for a mesh message
		"wakes/0003/request-0002",  // its manifest comes after the wake
	} {
		blobs = append(blobs, map[string]any{"name": name, "sha256": "sha-" + name})
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		seen := blobs
		if ate.wakes.Load() > 1 {
			seen = append(slices.Clone(blobs), map[string]any{"name": "wakes/0003/manifest.json", "sha256": "sha-3"},
				map[string]any{"name": "wakes/0004/manifest.json", "sha256": "sha-4"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"committed": false, "blobs": seen, "grant": map[string]any{
			"turn_id": "t", "state": "active", "output_prefix": "turns/t",
			"assignment": map[string]any{"env": map[string]string{"TURN_AGENT_RESIDENT": "true"}},
		}})
	}))
	defer srv.Close()
	acts := &activities.RunnerActivities{ArtifactsURL: srv.URL, HTTPClient: srv.Client(), ATEClient: ateapi.NewControlClient(conn)}
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	res, err := acts.AwaitTurnCommit(ctx, activities.AwaitTurnCommitInput{
		TurnID: "t", Atespace: "a", ActorName: "n", PollInterval: 5 * time.Millisecond, Request: 2,
	})
	if err != nil || !res.Resident || res.ManifestSHA256 != "sha-3" || res.ManifestKey != "turns/t/wakes/0003/manifest.json" {
		t.Fatalf("AwaitTurnCommit = %+v, %v", res, err)
	}
	if n := ate.wakes.Load(); n != 2 {
		t.Errorf("%d wake calls, want one that fails and one that works", n)
	}
}

// An actor in its grace window is still in memory, and turn-agent hears of the
// request itself. So the activity starts no actor and only waits for the answer.
func TestAwaitTurnCommitLeavesARunningActorAlone(t *testing.T) {
	ate := &parkedATE{}
	ate.actorState = ateapi.ActorState_ACTOR_STATE_RUNNING
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	grpcSrv := grpc.NewServer()
	ateapi.RegisterControlServer(grpcSrv, ate)
	go func() { _ = grpcSrv.Serve(lis) }()
	defer grpcSrv.Stop()
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	var reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		blobs := []map[string]any{{"name": "wakes/0001/request-0001", "sha256": "a"}, {"name": "wakes/0001/manifest.json", "sha256": "b"}}
		if reads.Add(1) > 5 {
			blobs = append(blobs, map[string]any{"name": "wakes/0002/request-0002", "sha256": "c"}, map[string]any{"name": "wakes/0002/manifest.json", "sha256": "d"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"committed": false, "blobs": blobs, "grant": map[string]any{
			"turn_id": "t", "state": "active", "output_prefix": "turns/t",
			"assignment": map[string]any{"env": map[string]string{"TURN_AGENT_RESIDENT": "true"}},
		}})
	}))
	defer srv.Close()
	acts := &activities.RunnerActivities{ArtifactsURL: srv.URL, HTTPClient: srv.Client(), ATEClient: ateapi.NewControlClient(conn)}
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	res, err := acts.AwaitTurnCommit(ctx, activities.AwaitTurnCommitInput{
		TurnID: "t", Atespace: "a", ActorName: "n", PollInterval: 5 * time.Millisecond, Request: 2,
	})
	if err != nil || !res.Resident || res.ManifestKey != "turns/t/wakes/0002/manifest.json" {
		t.Fatalf("AwaitTurnCommit = %+v, %v", res, err)
	}
	if n := ate.wakes.Load(); n != 0 {
		t.Errorf("%d wake calls for an actor that runs", n)
	}
}

// The first request also gets an answer from a turn-agent without markers, and
// its actor then takes no other request.
func TestAwaitTurnCommitKnowsWhichActorStaysResident(t *testing.T) {
	for name, tc := range map[string]struct {
		blobs     []string
		committed bool
		resident  bool
	}{
		"with a marker":    {blobs: []string{"wakes/0001/request-0001", "wakes/0001/manifest.json", "wakes/0002/manifest.json"}, resident: true},
		"without a marker": {blobs: []string{"wakes/0001/manifest.json"}},
		"one turn only":    {committed: true},
	} {
		t.Run(name, func(t *testing.T) {
			var blobs []map[string]any
			for _, b := range tc.blobs {
				blobs = append(blobs, map[string]any{"name": b, "sha256": "sha"})
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"committed": tc.committed, "blobs": blobs, "grant": map[string]any{
					"turn_id": "t", "state": "active", "output_prefix": "turns/t",
					"assignment": map[string]any{"env": map[string]string{"TURN_AGENT_RESIDENT": "true"}},
				}})
			}))
			defer srv.Close()
			ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
			defer stop()
			acts := &activities.RunnerActivities{ArtifactsURL: srv.URL, HTTPClient: srv.Client()}
			res, err := acts.AwaitTurnCommit(ctx, activities.AwaitTurnCommitInput{TurnID: "t", PollInterval: 5 * time.Millisecond, Request: 1})
			if err != nil || !res.Committed || res.Resident != tc.resident {
				t.Fatalf("AwaitTurnCommit = %+v, %v", res, err)
			}
			if tc.resident && res.ManifestKey != "turns/t/wakes/0001/manifest.json" {
				t.Errorf("the answer is %s", res.ManifestKey)
			}
		})
	}
}

// Only an orchestrator with a session-mesh runs in the resident mode.
func TestReserveGrantTurnsOnTheResidentMode(t *testing.T) {
	var env map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Assignment activities.TurnAssignment `json:"assignment"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		env = req.Assignment.Env
		_, _ = w.Write([]byte(`{"turn_id": "t"}`))
	}))
	defer srv.Close()
	for name, tc := range map[string]struct {
		role, atespace, set, want string
	}{
		"feature orchestrator":     {"orchestrator", "mesh", "", "true"},
		"factory orchestrator":     {"factory_orchestrator", "mesh", "", "true"},
		"perf orchestrator":        {"perf_orchestrator", "mesh", "", "true"},
		"the assignment turns off": {"orchestrator", "mesh", "false", "false"},
		"no mesh":                  {"orchestrator", "other", "", ""},
		"coder":                    {"coder", "mesh", "", ""},
		"reviewer":                 {"reviewer", "mesh", "", ""},
		"reviewer that opts in":    {"reviewer", "mesh", "true", "true"},
		"coder that opts in":       {"coder", "mesh", "true", "true"},
	} {
		t.Run(name, func(t *testing.T) {
			in := activities.ReserveGrantInput{TurnID: "t", Atespace: tc.atespace, Role: tc.role, Assignment: &activities.TurnAssignment{CLI: "codex"}}
			if tc.set != "" {
				in.Assignment.Env = map[string]string{"TURN_AGENT_RESIDENT": tc.set}
			}
			acts := &activities.RunnerActivities{
				ArtifactsURL: srv.URL, HTTPClient: srv.Client(), SessionMeshActorHost: "mesh.example", SessionMeshAtespaces: []string{"mesh"},
			}
			if _, err := acts.ReserveGrant(t.Context(), in); err != nil || env["TURN_AGENT_RESIDENT"] != tc.want {
				t.Fatalf("TURN_AGENT_RESIDENT = %q, %v, want %q", env["TURN_AGENT_RESIDENT"], err, tc.want)
			}
			grace := ""
			if tc.role == "reviewer" && tc.want == "true" {
				grace = "120000"
			}
			if got := env["TURN_AGENT_PARK_GRACE_MS"]; got != grace {
				t.Errorf("TURN_AGENT_PARK_GRACE_MS = %q, want %q", got, grace)
			}
		})
	}
}

// Agent Substrate refuses each later start of an actor that crashed at its start.
func TestResumeActorNonRetryableOnCrashedActor(t *testing.T) {
	for name, tc := range map[string]struct {
		ate  *fakeATE
		want string
	}{
		"the pool is full":            {&fakeATE{actorState: ateapi.ActorState_ACTOR_STATE_SUSPENDED}, ""},
		"Agent Substrate is down":     {&fakeATE{getActorErr: status.Error(codes.Unavailable, "down")}, ""},
		"the start crashed the actor": {&fakeATE{actorState: ateapi.ActorState_ACTOR_STATE_CRASHED}, "ActorCrashed"},
		"a sweep deletes the actor":   {&fakeATE{actorState: ateapi.ActorState_ACTOR_STATE_DELETING}, "ActorDeleting"},
		"a sweep deleted the actor":   {&fakeATE{getActorErr: status.Error(codes.NotFound, "not found")}, "ActorNotFound"},
	} {
		t.Run(name, func(t *testing.T) {
			tc.ate.resumeErr = status.Error(codes.FailedPrecondition, "no start")
			lis, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			grpcSrv := grpc.NewServer()
			ateapi.RegisterControlServer(grpcSrv, tc.ate)
			go func() { _ = grpcSrv.Serve(lis) }()
			defer grpcSrv.Stop()
			conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			acts := &activities.RunnerActivities{ATEClient: ateapi.NewControlClient(conn)}
			_, err = acts.ResumeActor(context.Background(), activities.ResumeActorInput{Atespace: "factory-r-homelab", ActorName: "turn-1-g1"})
			got := ""
			if appErr := (*temporal.ApplicationError)(nil); errors.As(err, &appErr) && appErr.NonRetryable() {
				got = appErr.Type()
			}
			if got != tc.want || !strings.Contains(fmt.Sprint(err, errors.Unwrap(err)), "no start") {
				t.Errorf("ResumeActor err = %v, want type %q with the reason of the failed start", err, tc.want)
			}
		})
	}
}

func TestRevokeGrantWithoutReservation(t *testing.T) {
	code := http.StatusNotFound
	artSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no answer", code)
	}))
	defer artSrv.Close()
	acts := &activities.RunnerActivities{ArtifactsURL: artSrv.URL, HTTPClient: artSrv.Client()}

	in := activities.RevokeGrantInput{TurnID: "turn-1", Reason: "failed"}
	if err := acts.RevokeGrant(context.Background(), in); err != nil {
		t.Errorf("revoke of a turn without a grant: %v, want done", err)
	}
	for _, code = range []int{http.StatusBadRequest, http.StatusServiceUnavailable} {
		if err := acts.RevokeGrant(context.Background(), in); err == nil {
			t.Errorf("a revoke with HTTP %d is done, want an error", code)
		}
	}
}

func TestReserveGrantSetsEffortBaseURLForCodex(t *testing.T) {
	var gotBaseURL string
	artSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Assignment struct {
				Env map[string]string `json:"env"`
			} `json:"assignment"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode reserve request: %v", err)
		}
		gotBaseURL = body.Assignment.Env["OPENAI_BASE_URL"]
		_ = json.NewEncoder(w).Encode(map[string]string{
			"turn_id":    "turn-effort-1",
			"actor_name": "turn-effort-1-g1",
		})
	}))
	defer artSrv.Close()

	acts := &activities.RunnerActivities{
		ArtifactsURL:    artSrv.URL,
		BrokerActorHost: "factory-broker.factory.example.test",
		HTTPClient:      artSrv.Client(),
	}
	_, err := acts.ReserveGrant(context.Background(), activities.ReserveGrantInput{
		TurnID:        "turn-effort-1",
		Atespace:      "factory-arbiter",
		ActorTemplate: "arbiter-v2",
		ActorName:     "turn-effort-1-g1",
		Assignment: &activities.TurnAssignment{
			CLI:             "codex",
			Model:           "gpt-6.3-astra",
			ReasoningEffort: "medium",
		},
	})
	if err != nil {
		t.Fatalf("ReserveGrant: %v", err)
	}
	want := "http://factory-broker.factory.example.test/v1/effort/medium"
	if gotBaseURL != want {
		t.Fatalf("OPENAI_BASE_URL = %q, want %q", gotBaseURL, want)
	}
}

func TestSessionMeshGrantAndEgressPolicyAllowlist(t *testing.T) {
	ctx := context.Background()
	ateSrv := &fakeATE{}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	grpcSrv := grpc.NewServer()
	ateapi.RegisterControlServer(grpcSrv, ateSrv)
	go func() { _ = grpcSrv.Serve(lis) }()
	defer grpcSrv.Stop()

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	var gotEnvs []map[string]string
	artSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Assignment struct {
				Env map[string]string `json:"env"`
			} `json:"assignment"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode reserve request: %v", err)
		}
		gotEnvs = append(gotEnvs, body.Assignment.Env)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"turn_id":    "turn-mesh",
			"actor_name": "turn-mesh-g1",
		})
	}))
	defer artSrv.Close()

	acts := &activities.RunnerActivities{
		ATEClient:            ateapi.NewControlClient(conn),
		ArtifactsURL:         artSrv.URL,
		ArtifactsActorHost:   "factory-artifacts.factory.example.test",
		ArtifactsAudience:    "factory-artifacts",
		BrokerActorHost:      "factory-broker.factory.example.test",
		SessionMeshActorHost: "session-mesh-session-mesh.session-mesh.svc.example.test",
		SessionMeshAtespaces: []string{"factory-r-homelab", "factory-r-homelab-review"},
		HTTPClient:           artSrv.Client(),
	}

	// 1. Allowlisted atespace gets SESSION_MESH_URL and x-mesh-authorization rule (never Authorization).
	if _, err := acts.ReserveGrant(ctx, activities.ReserveGrantInput{
		TurnID:     "turn-mesh-allow",
		Atespace:   "factory-r-homelab",
		ActorName:  "turn-mesh-allow-g1",
		Assignment: &activities.TurnAssignment{CLI: "claude"},
	}); err != nil {
		t.Fatalf("ReserveGrant allowlisted: %v", err)
	}
	wantURL := "http://session-mesh-session-mesh.session-mesh.svc.example.test:4000/mcp"
	if got := gotEnvs[0]["SESSION_MESH_URL"]; got != wantURL {
		t.Fatalf("allowlisted SESSION_MESH_URL = %q, want %q", got, wantURL)
	}
	if err := acts.CreateActorEgressPolicy(ctx, activities.CreateActorEgressPolicyInput{
		Atespace:  "factory-r-homelab",
		ActorName: "turn-mesh-allow-g1",
	}); err != nil {
		t.Fatalf("CreateActorEgressPolicy allowlisted: %v", err)
	}
	rules := ateSrv.egressPolicies[0].GetEgressPolicy().GetRules()
	if len(rules) != 3 {
		t.Fatalf("expected 3 egress rules (artifacts + broker + session-mesh), got %d", len(rules))
	}
	meshRule := rules[2].GetHttp()
	wantHosts := []string{
		"session-mesh-session-mesh.session-mesh.svc.example.test",
		"session-mesh-session-mesh.session-mesh.svc",
	}
	if got := meshRule.GetHostnames(); len(got) != 2 || got[0] != wantHosts[0] || got[1] != wantHosts[1] {
		t.Fatalf("session-mesh hostnames = %v, want %v", got, wantHosts)
	}
	if got := meshRule.GetPorts().GetNumbers(); len(got) != 1 || got[0] != 4000 {
		t.Fatalf("session-mesh ports = %v, want [4000]", got)
	}
	hdrs := meshRule.GetEffects().GetReplaceHeaders()
	if len(hdrs) != 1 ||
		hdrs[0].GetHeader() != "x-mesh-authorization" ||
		hdrs[0].GetPrefix() != "Bearer " ||
		len(hdrs[0].GetActorJwt().GetAudiences()) != 1 ||
		hdrs[0].GetActorJwt().GetAudiences()[0] != "session-mesh" ||
		hdrs[0].GetActorJwt().GetExpirationSeconds() != 900 {
		t.Fatalf("unexpected session-mesh replace_headers: %+v", hdrs)
	}

	// 2. Non-allowlisted atespace and factory-intsec get neither SESSION_MESH_URL nor egress rule.
	for _, sp := range []string{"factory-arbiter", "factory-intsec"} {
		idx := len(gotEnvs)
		if _, err := acts.ReserveGrant(ctx, activities.ReserveGrantInput{
			TurnID:     "turn-mesh-deny-" + sp,
			Atespace:   sp,
			ActorName:  "turn-mesh-deny-g1",
			Assignment: &activities.TurnAssignment{CLI: "claude"},
		}); err != nil {
			t.Fatalf("ReserveGrant %s: %v", sp, err)
		}
		if got := gotEnvs[idx]["SESSION_MESH_URL"]; got != "" {
			t.Fatalf("%s unexpectedly got SESSION_MESH_URL = %q", sp, got)
		}
		pIdx := len(ateSrv.egressPolicies)
		if err := acts.CreateActorEgressPolicy(ctx, activities.CreateActorEgressPolicyInput{
			Atespace:  sp,
			ActorName: "turn-mesh-deny-g1",
		}); err != nil {
			t.Fatalf("CreateActorEgressPolicy %s: %v", sp, err)
		}
		if got := len(ateSrv.egressPolicies[pIdx].GetEgressPolicy().GetRules()); got != 2 {
			t.Fatalf("%s expected 2 egress rules without session-mesh, got %d", sp, got)
		}
	}

	// 3. Explicit intsec-runner opt-in (AllowIntsecSessionMesh + factory-intsec allowlist) enables session-mesh.
	intsecActs := *acts
	intsecActs.AllowIntsecSessionMesh = true
	intsecActs.SessionMeshAtespaces = []string{"factory-intsec"}
	idx := len(gotEnvs)
	if _, err := intsecActs.ReserveGrant(ctx, activities.ReserveGrantInput{
		TurnID:     "turn-mesh-intsec-allow",
		Atespace:   "factory-intsec",
		ActorName:  "turn-mesh-intsec-g1",
		Assignment: &activities.TurnAssignment{CLI: "claude"},
	}); err != nil {
		t.Fatalf("ReserveGrant intsec allowlisted: %v", err)
	}
	if got := gotEnvs[idx]["SESSION_MESH_URL"]; got != wantURL {
		t.Fatalf("intsec SESSION_MESH_URL = %q, want %q", got, wantURL)
	}
	pIdx := len(ateSrv.egressPolicies)
	if err := intsecActs.CreateActorEgressPolicy(ctx, activities.CreateActorEgressPolicyInput{
		Atespace:  "factory-intsec",
		ActorName: "turn-mesh-intsec-g1",
	}); err != nil {
		t.Fatalf("CreateActorEgressPolicy intsec allowlisted: %v", err)
	}
	if got := len(ateSrv.egressPolicies[pIdx].GetEgressPolicy().GetRules()); got != 3 {
		t.Fatalf("intsec expected 3 egress rules with session-mesh opt-in, got %d", got)
	}
}

// The JWT of an actor names it as the owner of its Bazel session. No
// configuration opens the session server for INTSEC or an evaluator.
func TestRemoteExecEgressPolicyAllowlist(t *testing.T) {
	ateSrv := &fakeATE{}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	grpcSrv := grpc.NewServer()
	ateapi.RegisterControlServer(grpcSrv, ateSrv)
	go func() { _ = grpcSrv.Serve(lis) }()
	defer grpcSrv.Stop()
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	const (
		host     = "factory-bazel-remote-ate-ci-runner.ate-system.svc.example.test"
		short    = "factory-bazel-remote-ate-ci-runner.ate-system.svc"
		audience = "factory-bazel-remote"
	)
	base := activities.RunnerActivities{
		ATEClient:           ateapi.NewControlClient(conn),
		ArtifactsActorHost:  "factory-artifacts.factory.example.test",
		BrokerActorHost:     "factory-broker.factory.example.test",
		RemoteExecActorHost: host,
		RemoteExecAudience:  audience,
		// INTSEC and the evaluator are a configuration error here.
		RemoteExecAtespaces: []string{
			"factory-r-homelab", "factory-r-homelab-review", "factory-r-homelab-orchestrator",
			"factory-r-homelab-factory-orchestrator", "factory-intsec", activities.EvaluatorAtespace,
		},
	}
	for _, tc := range []struct {
		name, atespace string
		change         func(*activities.RunnerActivities)
		wantPort       int32 // 0 for no rule
	}{
		{"coder", "factory-r-homelab", nil, 8080},
		{"reviewer", "factory-r-homelab-review", nil, 8080},
		{"orchestrator", "factory-r-homelab-orchestrator", nil, 8080},
		{"factory-orchestrator", "factory-r-homelab-factory-orchestrator", nil, 8080},
		{"configured port", "factory-r-homelab", func(a *activities.RunnerActivities) { a.RemoteExecPort = 9000 }, 9000},
		{"intsec", "factory-intsec", nil, 0},
		{"intsec with session-mesh", "factory-intsec", func(a *activities.RunnerActivities) { a.AllowIntsecSessionMesh = true }, 0},
		{"evaluator", "factory-r-homelab-evaluator", nil, 0},
		{"not on the list", "factory-r-homelab-planner", nil, 0},
		{"no host", "factory-r-homelab", func(a *activities.RunnerActivities) { a.RemoteExecActorHost = " " }, 0},
		{"no audience", "factory-r-homelab", func(a *activities.RunnerActivities) { a.RemoteExecAudience = "" }, 0},
		{"no list", "factory-r-homelab", func(a *activities.RunnerActivities) { a.RemoteExecAtespaces = nil }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			acts := base
			if tc.change != nil {
				tc.change(&acts)
			}
			idx := len(ateSrv.egressPolicies)
			if err := acts.CreateActorEgressPolicy(t.Context(), activities.CreateActorEgressPolicyInput{
				Atespace: tc.atespace, ActorName: "turn-1-g1",
			}); err != nil {
				t.Fatal(err)
			}
			var found []*ateapi.HttpRule
			for _, rule := range ateSrv.egressPolicies[idx].GetEgressPolicy().GetRules() {
				http := rule.GetHttp()
				named := slices.ContainsFunc(http.GetHostnames(), func(h string) bool { return strings.Contains(h, audience) })
				if named || slices.ContainsFunc(http.GetEffects().GetReplaceHeaders(), func(h *ateapi.CredentialHeader) bool {
					return slices.Contains(h.GetActorJwt().GetAudiences(), audience)
				}) {
					found = append(found, http)
				}
			}
			if tc.wantPort == 0 {
				if len(found) != 0 {
					t.Fatalf("%s got a factory-bazel-remote rule: %v", tc.atespace, found)
				}
				return
			}
			if len(found) != 1 {
				t.Fatalf("factory-bazel-remote rules = %v, want 1", found)
			}
			if got := found[0].GetHostnames(); !slices.Equal(got, []string{host, short}) {
				t.Errorf("hostnames = %v", got)
			}
			if got := found[0].GetPorts().GetNumbers(); !slices.Equal(got, []int32{tc.wantPort}) {
				t.Errorf("ports = %v, want [%d]", got, tc.wantPort)
			}
			hdrs := found[0].GetEffects().GetReplaceHeaders()
			if len(hdrs) != 1 || hdrs[0].GetHeader() != "Authorization" || hdrs[0].GetPrefix() != "Bearer " ||
				!slices.Equal(hdrs[0].GetActorJwt().GetAudiences(), []string{audience}) ||
				hdrs[0].GetActorJwt().GetExpirationSeconds() != 900 {
				t.Errorf("replace_headers = %v", hdrs)
			}
		})
	}
}

// OPT-1: an evaluator actor gets a token for factory-artifacts only, and a replay
// evaluator one for factory-broker too, even when a configuration error puts their
// atespaces on each other list.
// invariant: HOME-2829-1
func TestEvaluatorEgressHoldsOnlyItsHosts(t *testing.T) {
	ateSrv := &fakeATE{}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	grpcSrv := grpc.NewServer()
	ateapi.RegisterControlServer(grpcSrv, ateSrv)
	go func() { _ = grpcSrv.Serve(lis) }()
	defer grpcSrv.Stop()
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var env map[string]string
	artSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var grant activities.ReserveGrantInput
		if err := json.NewDecoder(r.Body).Decode(&grant); err != nil || grant.Assignment == nil {
			t.Errorf("grant = %+v, err = %v", grant, err)
		} else {
			env = grant.Assignment.Env
		}
		_, _ = io.WriteString(w, `{"turn_id":"turn-1"}`)
	}))
	defer artSrv.Close()
	spaces := []string{activities.EvaluatorAtespace, activities.ReplayEvaluatorAtespace}
	acts := &activities.RunnerActivities{
		ATEClient: ateapi.NewControlClient(conn), ArtifactsURL: artSrv.URL,
		ArtifactsActorHost: "artifacts.example.test", BrokerActorHost: "broker.example.test",
		SessionMeshActorHost: "mesh.example.test", SessionMeshAtespaces: spaces,
		FactoryRunActorHost: "run.example.test", FactoryRunAtespaces: spaces,
		FactoryObserveActorHost: "observe.example.test", FactoryObserveAtespaces: spaces,
		RemoteExecActorHost: "exec.example.test", RemoteExecAudience: "exec", RemoteExecAtespaces: spaces,
	}
	for atespace, want := range map[string][]string{
		activities.EvaluatorAtespace:       {"artifacts.example.test"},
		activities.ReplayEvaluatorAtespace: {"artifacts.example.test", "broker.example.test"},
	} {
		if _, err := acts.ReserveGrant(t.Context(), activities.ReserveGrantInput{
			TurnID: "turn-1", Atespace: atespace, Role: "evaluator", Assignment: &activities.TurnAssignment{CLI: "command"},
		}); err != nil {
			t.Fatal(err)
		}
		if len(env) != 0 {
			t.Errorf("%s: env = %v", atespace, env)
		}
		seen := len(ateSrv.egressPolicies)
		if err := acts.CreateActorEgressPolicy(t.Context(), activities.CreateActorEgressPolicyInput{Atespace: atespace, ActorName: "a"}); err != nil {
			t.Fatal(err)
		}
		var hosts []string
		for _, rule := range ateSrv.egressPolicies[seen].GetEgressPolicy().GetRules() {
			hosts = append(hosts, rule.GetHttp().GetHostnames()...)
		}
		if !slices.Equal(hosts, want) {
			t.Errorf("%s: hosts = %q, want %q", atespace, hosts, want)
		}
	}
}

// The assignment and the egress policy agree: an actor gets the URL and the token
// of factory-run together, or neither.
// invariant: HOME-2512-1
func TestFactoryRunRouteFailsClosed(t *testing.T) {
	ateSrv := &fakeATE{}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	grpcSrv := grpc.NewServer()
	ateapi.RegisterControlServer(grpcSrv, ateSrv)
	go func() { _ = grpcSrv.Serve(lis) }()
	defer grpcSrv.Stop()
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var env map[string]string
	artSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var grant activities.ReserveGrantInput
		if err := json.NewDecoder(r.Body).Decode(&grant); err != nil || grant.Assignment == nil {
			t.Errorf("grant = %+v, err = %v", grant, err)
		} else {
			env = grant.Assignment.Env
		}
		_, _ = io.WriteString(w, `{"turn_id":"turn-1"}`)
	}))
	defer artSrv.Close()

	const (
		coder    = "factory-r-homelab"
		reviewer = "factory-r-homelab-review"
		host     = "factory-run.factory.svc.example.test"
		runURL   = "http://factory-run.factory.svc.example.test:8080/mcp"
	)
	for _, tc := range []struct {
		name, atespace, host, audience string
		allowed                        []string
		preset                         string
		wantURL, wantAudience          string
		wantHosts                      []string
	}{
		{name: "coder", atespace: coder, host: host, allowed: []string{coder}, wantURL: runURL, wantAudience: "factory-run", wantHosts: []string{host, "factory-run.factory.svc"}},
		{name: "own audience and a plain host", atespace: coder, host: "run.example.test", audience: "other", allowed: []string{coder}, wantURL: "http://run.example.test:8080/mcp", wantAudience: "other", wantHosts: []string{"run.example.test"}},
		{name: "a set URL stays", atespace: coder, host: host, allowed: []string{coder}, preset: "http://preset.example/mcp", wantURL: "http://preset.example/mcp", wantAudience: "factory-run", wantHosts: []string{host, "factory-run.factory.svc"}},
		{name: "no host", atespace: coder, host: " ", allowed: []string{coder}},
		{name: "empty list", atespace: coder, host: host},
		{name: "reviewer", atespace: reviewer, host: host, allowed: []string{coder, reviewer}, wantURL: runURL, wantAudience: "factory-run", wantHosts: []string{host, "factory-run.factory.svc"}},
		{name: "reviewer not on the list", atespace: reviewer, host: host, allowed: []string{coder}},
		{name: "planner not on the list", atespace: "factory-r-homelab-planner", host: host, allowed: []string{coder}},
		{name: "evaluator on the list", atespace: activities.EvaluatorAtespace, host: host, allowed: []string{activities.EvaluatorAtespace}},
		{name: "intsec on the list", atespace: "factory-intsec", host: host, allowed: []string{"factory-intsec"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			acts := &activities.RunnerActivities{
				ATEClient: ateapi.NewControlClient(conn), ArtifactsURL: artSrv.URL, ArtifactsActorHost: "artifacts.example.test",
				FactoryRunActorHost: tc.host, FactoryRunAudience: tc.audience, FactoryRunAtespaces: tc.allowed,
				AllowIntsecSessionMesh: true,
			}
			in := activities.TurnAssignment{CLI: "claude"}
			if tc.preset != "" {
				in.Env = map[string]string{"FACTORY_RUN_URL": tc.preset}
			}
			if _, err := acts.ReserveGrant(t.Context(), activities.ReserveGrantInput{TurnID: "turn-1", Atespace: tc.atespace, Assignment: &in}); err != nil {
				t.Fatal(err)
			}
			if got := env["FACTORY_RUN_URL"]; got != tc.wantURL {
				t.Errorf("FACTORY_RUN_URL = %q, want %q", got, tc.wantURL)
			}
			seen := len(ateSrv.egressPolicies)
			if err := acts.CreateActorEgressPolicy(t.Context(), activities.CreateActorEgressPolicyInput{Atespace: tc.atespace, ActorName: "a"}); err != nil {
				t.Fatal(err)
			}
			rules := ateSrv.egressPolicies[seen].GetEgressPolicy().GetRules()
			if tc.wantHosts == nil {
				if len(rules) != 1 {
					t.Fatalf("rules = %v, want only factory-artifacts", rules)
				}
				return
			}
			if len(rules) != 2 {
				t.Fatalf("rules = %v, want factory-artifacts and factory-run", rules)
			}
			rule := rules[1].GetHttp()
			if !slices.Equal(rule.GetHostnames(), tc.wantHosts) || !slices.Equal(rule.GetPorts().GetNumbers(), []int32{8080}) {
				t.Errorf("rule = %v, want hosts %v and port 8080", rule, tc.wantHosts)
			}
			hdrs := rule.GetEffects().GetReplaceHeaders()
			if len(hdrs) != 1 || hdrs[0].GetHeader() != "Authorization" || hdrs[0].GetPrefix() != "Bearer " ||
				!slices.Equal(hdrs[0].GetActorJwt().GetAudiences(), []string{tc.wantAudience}) || hdrs[0].GetActorJwt().GetExpirationSeconds() != 900 {
				t.Errorf("replace_headers = %v", hdrs)
			}
		})
	}
}

// A run of factory-run starts a child that inherits the rules of the turn, so the
// turn needs its own rule for factory-observe.
// invariant: HOME-2512-1
func TestFactoryObserveRouteFailsClosed(t *testing.T) {
	ateSrv := &fakeATE{}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	grpcSrv := grpc.NewServer()
	ateapi.RegisterControlServer(grpcSrv, ateSrv)
	go func() { _ = grpcSrv.Serve(lis) }()
	defer grpcSrv.Stop()
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	const (
		coder       = "factory-r-homelab"
		reviewer    = "factory-r-homelab-review"
		runHost     = "factory-run.factory.svc.example.test"
		observeHost = "factory-observe.factory-discord.svc.example.test"
	)
	run := []string{runHost, "factory-run.factory.svc"}
	observe := []string{observeHost, "factory-observe.factory-discord.svc"}
	all := []string{coder, reviewer, activities.EvaluatorAtespace, "factory-intsec"}
	type route struct {
		hosts    []string
		audience string
	}
	for _, tc := range []struct {
		name, atespace, host, audience string
		run, observe                   []string
		want                           []route
	}{
		{"coder", coder, observeHost, "", []string{coder}, []string{coder}, []route{{run, "factory-run"}, {observe, "factory-observe-repository"}}},
		{"own audience", coder, observeHost, "other", []string{coder}, []string{coder}, []route{{run, "factory-run"}, {observe, "other"}}},
		{"no host", coder, " ", "", []string{coder}, []string{coder}, []route{{run, "factory-run"}}},
		{"not on the observe list", coder, observeHost, "", []string{coder}, []string{reviewer}, []route{{run, "factory-run"}}},
		{"no route to factory-run", coder, observeHost, "", nil, []string{coder}, nil},
		{"reviewer", reviewer, observeHost, "", []string{coder, reviewer}, []string{coder, reviewer}, []route{{run, "factory-run"}, {observe, "factory-observe-repository"}}},
		{"reviewer not on a list", reviewer, observeHost, "", []string{coder}, []string{coder}, nil},
		{"evaluator on each list", activities.EvaluatorAtespace, observeHost, "", all, all, nil},
		{"intsec on each list", "factory-intsec", observeHost, "", all, all, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			acts := &activities.RunnerActivities{
				ATEClient: ateapi.NewControlClient(conn), ArtifactsActorHost: "artifacts.example.test",
				FactoryRunActorHost: runHost, FactoryRunAtespaces: tc.run,
				FactoryObserveActorHost: tc.host, FactoryObserveAudience: tc.audience, FactoryObserveAtespaces: tc.observe,
			}
			seen := len(ateSrv.egressPolicies)
			if err := acts.CreateActorEgressPolicy(t.Context(), activities.CreateActorEgressPolicyInput{Atespace: tc.atespace, ActorName: "a"}); err != nil {
				t.Fatal(err)
			}
			rules := ateSrv.egressPolicies[seen].GetEgressPolicy().GetRules()
			if len(rules) != 1+len(tc.want) {
				t.Fatalf("rules = %v, want factory-artifacts and %v", rules, tc.want)
			}
			for i, want := range tc.want {
				rule := rules[i+1].GetHttp()
				hdrs := rule.GetEffects().GetReplaceHeaders()
				if !slices.Equal(rule.GetHostnames(), want.hosts) || !slices.Equal(rule.GetPorts().GetNumbers(), []int32{8080}) ||
					len(hdrs) != 1 || hdrs[0].GetHeader() != "Authorization" || hdrs[0].GetPrefix() != "Bearer " ||
					!slices.Equal(hdrs[0].GetActorJwt().GetAudiences(), []string{want.audience}) || hdrs[0].GetActorJwt().GetExpirationSeconds() != 900 {
					t.Errorf("rule %d = %v, want %v", i+1, rule, want)
				}
			}
		})
	}
}

func TestReserveGrantLiveEvents(t *testing.T) {
	for _, tc := range []struct {
		role, space string
		stream      bool
	}{
		{"coder", "factory-r-homelab", true},
		{"reviewer", "factory-r-homelab-review", true},
		{"planner", "factory-r-homelab-planner", true},
		{"triage", "factory-r-homelab-planner", true},
		{"orchestrator", "factory-r-homelab-orchestrator", true},
		{"factory_orchestrator", "factory-r-homelab-factory-orchestrator", true},
		{"perf_orchestrator", "factory-r-homelab-orchestrator", true},
		{"intsec", "factory-intsec", false},
		{"coder", "factory-intsec", false},
		{"arbiter", "factory-arbiter", false},
		{"evaluator", "factory-r-homelab-evaluator", false},
	} {
		t.Run(tc.role+"/"+tc.space, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var grant activities.ReserveGrantInput
				if err := json.NewDecoder(r.Body).Decode(&grant); err != nil || grant.Assignment == nil || grant.Assignment.Interactive != tc.stream {
					t.Errorf("assignment = %+v, err = %v, want interactive %t", grant.Assignment, err, tc.stream)
				}
				_, _ = io.WriteString(w, `{"turn_id":"turn-1"}`)
			}))
			defer srv.Close()
			acts := activities.RunnerActivities{ArtifactsURL: srv.URL}
			in := activities.ReserveGrantInput{
				TurnID: "turn-1", Atespace: tc.space, Role: tc.role,
				Assignment: &activities.TurnAssignment{Interactive: !tc.stream},
			}
			if _, err := acts.ReserveGrant(t.Context(), in); err != nil {
				t.Fatal(err)
			}
			if in.Assignment.Interactive == tc.stream {
				t.Fatal("mutated workflow input")
			}
		})
	}
}

func TestReserveGrantPoolNamespace(t *testing.T) {
	for _, tc := range []struct {
		pool, namespace, want string
	}{
		{"orchestrator-v2", "", "substrate-orchestrator-v2"},
		{"coder-v2-systrap", "", "substrate-coder-v2-systrap"},
		{"reviewer-v2-systrap", "", "substrate-reviewer-v2-systrap"},
		{"evaluator-v2", "", "substrate-evaluator-v2"},
		{"replay-evaluator-v2", "", "substrate-replay-evaluator-v2"},
		{"orchestrator-v2", "custom", "custom"},
		{"other", "", "actor-space"},
	} {
		t.Run(tc.pool+"/"+tc.want, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var grant struct {
					PoolNamespace string `json:"pool_namespace"`
				}
				if err := json.NewDecoder(r.Body).Decode(&grant); err != nil {
					t.Error(err)
				} else if grant.PoolNamespace != tc.want {
					t.Errorf("pool_namespace = %q, want %q", grant.PoolNamespace, tc.want)
				}
				_, _ = io.WriteString(w, `{"turn_id":"turn-1"}`)
			}))
			defer srv.Close()
			acts := activities.RunnerActivities{ArtifactsURL: srv.URL}
			_, err := acts.ReserveGrant(t.Context(), activities.ReserveGrantInput{
				TurnID: "turn-1", Atespace: "actor-space", PoolName: tc.pool, PoolNamespace: tc.namespace,
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}
