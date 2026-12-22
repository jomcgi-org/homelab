package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
)

type fakeControlServer struct {
	ateapi.UnimplementedControlServer
	mu         sync.Mutex
	actors     []*ateapi.Actor
	templates  []*ateapi.ActorTemplate
	created    []string
	policies   map[string]*ateapi.EgressPolicy
	resumed    []string
	deleted    []string
	resumeFail bool
}

func (f *fakeControlServer) ListActorTemplates(_ context.Context, _ *ateapi.ListActorTemplatesRequest) (*ateapi.ListActorTemplatesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &ateapi.ListActorTemplatesResponse{ActorTemplates: append([]*ateapi.ActorTemplate(nil), f.templates...)}, nil
}

func (f *fakeControlServer) ListActors(_ context.Context, _ *ateapi.ListActorsRequest) (*ateapi.ListActorsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &ateapi.ListActorsResponse{Actors: append([]*ateapi.Actor(nil), f.actors...)}, nil
}

func (f *fakeControlServer) CreateActor(_ context.Context, req *ateapi.CreateActorRequest) (*ateapi.Actor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := req.GetActor().GetMetadata().GetName()
	f.created = append(f.created, name)
	return req.GetActor(), nil
}

func (f *fakeControlServer) CreateActorEgressPolicy(_ context.Context, req *ateapi.CreateActorEgressPolicyRequest) (*ateapi.EgressPolicy, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.policies == nil {
		f.policies = make(map[string]*ateapi.EgressPolicy)
	}
	f.policies[req.GetActor().GetName()] = req.GetEgressPolicy()
	return req.GetEgressPolicy(), nil
}

func (f *fakeControlServer) ResumeActor(_ context.Context, req *ateapi.ResumeActorRequest) (*ateapi.ResumeActorResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.resumeFail {
		return nil, status.Error(codes.Unavailable, "worker busy")
	}
	f.resumed = append(f.resumed, req.GetActor().GetName())
	return &ateapi.ResumeActorResponse{Resumed: true}, nil
}

func (f *fakeControlServer) DeleteActor(_ context.Context, req *ateapi.DeleteActorRequest) (*ateapi.Actor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := req.GetActor().GetName()
	f.deleted = append(f.deleted, name)
	if name == "gh-bazel-missing" {
		return nil, status.Error(codes.NotFound, "not found")
	}
	return &ateapi.Actor{Metadata: &ateapi.ResourceMetadata{Name: name}}, nil
}

func dialFakeControl(t *testing.T, srv ateapi.ControlServer) *grpc.ClientConn {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	gs := grpc.NewServer()
	ateapi.RegisterControlServer(gs, srv)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(func() {
		gs.Stop()
		_ = lis.Close()
	})
	conn, err := grpc.NewClient(
		"passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			return lis.Dial()
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("dial bufconn: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestActiveSeedTemplateSelectsNewestRunningSeed(t *testing.T) {
	older := time.Now().Add(-20 * time.Minute)
	newer := time.Now().Add(-2 * time.Minute)
	fake := &fakeControlServer{
		actors: []*ateapi.Actor{
			{
				Metadata:      &ateapi.ResourceMetadata{Name: "seed-old", CreateTime: timestamppb.New(older)},
				ActorTemplate: &ateapi.ObjectRef{Name: "bazel-rbe-111111111111"},
				Status: &ateapi.ActorStatus{
					State: ateapi.ActorState_ACTOR_STATE_RUNNING,
					Fork:  &ateapi.ActorFork{Role: ateapi.ForkRole_FORK_ROLE_SEED},
				},
			},
			{
				Metadata:      &ateapi.ResourceMetadata{Name: "seed-new", CreateTime: timestamppb.New(newer)},
				ActorTemplate: &ateapi.ObjectRef{Name: "bazel-rbe-222222222222"},
				Status: &ateapi.ActorStatus{
					State: ateapi.ActorState_ACTOR_STATE_RUNNING,
					Fork:  &ateapi.ActorFork{Role: ateapi.ForkRole_FORK_ROLE_SEED},
				},
			},
			{
				Metadata:      &ateapi.ResourceMetadata{Name: "seed-resuming", CreateTime: timestamppb.New(time.Now())},
				ActorTemplate: &ateapi.ObjectRef{Name: "bazel-rbe-333333333333"},
				Status: &ateapi.ActorStatus{
					State: ateapi.ActorState_ACTOR_STATE_RESUMING,
					Fork:  &ateapi.ActorFork{Role: ateapi.ForkRole_FORK_ROLE_SEED},
				},
			},
		},
	}
	conn := dialFakeControl(t, fake)
	client := NewSubstrateClient(conn, "https://unused", nil, DefaultConfig(), nil)

	tpl, err := client.ActiveSeedTemplate(context.Background())
	if err != nil {
		t.Fatalf("ActiveSeedTemplate() error: %v", err)
	}
	if tpl != "bazel-rbe-222222222222" {
		t.Fatalf("ActiveSeedTemplate() = %q, want bazel-rbe-222222222222", tpl)
	}
}

func TestActiveSeedTemplatePrefersNewestReadyGoldenSnapshot(t *testing.T) {
	older := time.Now().Add(-20 * time.Minute)
	newer := time.Now().Add(-2 * time.Minute)
	newest := time.Now().Add(-30 * time.Second)
	fake := &fakeControlServer{
		templates: []*ateapi.ActorTemplate{
			{
				Metadata: &ateapi.ResourceMetadata{Name: "bazel-rbe-gs-111111111111", CreateTime: timestamppb.New(older)},
				Status: &ateapi.ActorTemplateStatus{
					GoldenSnapshotStatus: &ateapi.GoldenSnapshotStatus{
						GoldenTag: &ateapi.ObjectRef{Atespace: "bazel-rbe", Name: "uid-1"},
					},
				},
			},
			{
				Metadata: &ateapi.ResourceMetadata{Name: "bazel-rbe-gs-222222222222", CreateTime: timestamppb.New(newer)},
				Status: &ateapi.ActorTemplateStatus{
					GoldenSnapshotStatus: &ateapi.GoldenSnapshotStatus{
						GoldenTag: &ateapi.ObjectRef{Atespace: "bazel-rbe", Name: "uid-2"},
					},
				},
			},
			{
				Metadata: &ateapi.ResourceMetadata{Name: "bazel-rbe-gs-333333333333", CreateTime: timestamppb.New(newest)},
				Status: &ateapi.ActorTemplateStatus{
					GoldenSnapshotStatus: &ateapi.GoldenSnapshotStatus{
						ErrorMessage: "wakeupProbe timed out",
					},
				},
			},
			{
				Metadata: &ateapi.ResourceMetadata{Name: "bazel-rbe-gs-444444444444", CreateTime: timestamppb.New(newest)},
				Status:   &ateapi.ActorTemplateStatus{},
			},
		},
		actors: []*ateapi.Actor{
			{
				Metadata:      &ateapi.ResourceMetadata{Name: "seed-legacy", CreateTime: timestamppb.New(newest)},
				ActorTemplate: &ateapi.ObjectRef{Name: "bazel-rbe-legacy000000"},
				Status: &ateapi.ActorStatus{
					State: ateapi.ActorState_ACTOR_STATE_RUNNING,
					Fork:  &ateapi.ActorFork{Role: ateapi.ForkRole_FORK_ROLE_SEED},
				},
			},
		},
	}
	conn := dialFakeControl(t, fake)
	client := NewSubstrateClient(conn, "https://unused", nil, DefaultConfig(), nil)

	tpl, err := client.ActiveSeedTemplate(context.Background())
	if err != nil {
		t.Fatalf("ActiveSeedTemplate() error: %v", err)
	}
	if tpl != "bazel-rbe-gs-222222222222" {
		t.Fatalf("ActiveSeedTemplate() = %q, want bazel-rbe-gs-222222222222", tpl)
	}
}

func TestSpawnRunnerEndToEndAndRollback(t *testing.T) {
	var gotTarget string
	var gotBody runJITRequest
	statusCode := http.StatusAccepted
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/run-jit" {
			http.NotFound(w, r)
			return
		}
		gotTarget = r.Header.Get(targetActorHeader)
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(statusCode)
		_, _ = w.Write([]byte(`{"ok":true,"runner_pid":99}`))
	}))
	defer routerSrv.Close()

	fake := &fakeControlServer{}
	conn := dialFakeControl(t, fake)
	cfg := DefaultConfig()
	client := NewSubstrateClient(conn, routerSrv.URL, nil, cfg, nil)

	jit := base64.StdEncoding.EncodeToString([]byte(`{".runner":"{}"}`))
	dur, err := client.SpawnRunner(context.Background(), "gh-bazel-1234", "bazel-rbe-aaaaaaaaaaaa", jit)
	if err != nil {
		t.Fatalf("SpawnRunner() error: %v", err)
	}
	if dur <= 0 {
		t.Fatalf("expected positive duration, got %v", dur)
	}
	if gotTarget != "bazel-rbe/gh-bazel-1234" {
		t.Fatalf("ate-target-actor = %q, want bazel-rbe/gh-bazel-1234", gotTarget)
	}
	if gotBody.JITConfig != jit || gotBody.RunnerName != "gh-bazel-1234" || gotBody.NativeLinkEndpoint != cfg.NativeLinkEndpoint() {
		t.Fatalf("unexpected /run-jit payload: %+v", gotBody)
	}
	pol := fake.policies["gh-bazel-1234"]
	if pol == nil || pol.GetMetadata().GetName() != "default" || len(pol.Rules) != 2 {
		t.Fatalf("expected default egress policy with 2 rules (NativeLink + GitHub TLS passthrough), got %+v", pol)
	}
	if pol.Rules[0].GetHttp().GetHostnames()[0] != cfg.NativeLinkHost() {
		t.Fatalf("unexpected NativeLink host in policy: %+v", pol.Rules[0])
	}
	tlsHosts := pol.Rules[1].GetTlsPassthrough().GetHostnames()
	if len(tlsHosts) == 0 {
		t.Fatalf("expected GitHub and Bazel archive TLS passthrough hostnames in policy")
	}
	hostSet := make(map[string]bool, len(tlsHosts))
	for _, h := range tlsHosts {
		hostSet[h] = true
	}
	for _, want := range []string{
		"github.com",
		"api.github.com",
		"bcr.bazel.build",
		"bcr.cloudflaremirrors.com",
		"ghcr.io",
		"pkg-containers.githubusercontent.com",
		"registry-1.docker.io",
		"gcr.io",
	} {
		if !hostSet[want] {
			t.Fatalf("expected %q in child TLS passthrough hosts, got %v", want, tlsHosts)
		}
	}
	if len(fake.deleted) != 0 {
		t.Fatalf("expected no rollback delete on success, got %v", fake.deleted)
	}

	// If /run-jit fails with 400, SpawnRunner must roll back by deleting the actor.
	statusCode = http.StatusBadRequest
	if _, err := client.SpawnRunner(context.Background(), "gh-bazel-bad", "bazel-rbe-aaaaaaaaaaaa", jit); err == nil {
		t.Fatal("expected error on 400 /run-jit")
	}
	if len(fake.deleted) != 1 || fake.deleted[0] != "gh-bazel-bad" {
		t.Fatalf("expected rollback DeleteActor(gh-bazel-bad), got %v", fake.deleted)
	}

	// DeleteRunner treats NotFound as nil.
	if err := client.DeleteRunner(context.Background(), "gh-bazel-missing"); err != nil {
		t.Fatalf("DeleteRunner(NotFound) should return nil, got %v", err)
	}
}

func TestListActiveRunnersSeparatesActiveAndExited(t *testing.T) {
	fake := &fakeControlServer{
		actors: []*ateapi.Actor{
			{
				Metadata: &ateapi.ResourceMetadata{Name: "seed-1"},
				Status: &ateapi.ActorStatus{
					State: ateapi.ActorState_ACTOR_STATE_RUNNING,
					Fork:  &ateapi.ActorFork{Role: ateapi.ForkRole_FORK_ROLE_SEED},
				},
			},
			{
				Metadata: &ateapi.ResourceMetadata{Name: "gh-bazel-live"},
				Status: &ateapi.ActorStatus{
					State: ateapi.ActorState_ACTOR_STATE_RUNNING,
					Fork:  &ateapi.ActorFork{Role: ateapi.ForkRole_FORK_ROLE_FORK},
				},
			},
			{
				Metadata: &ateapi.ResourceMetadata{Name: "gh-bazel-done"},
				Status: &ateapi.ActorStatus{
					State: ateapi.ActorState_ACTOR_STATE_RUNNING,
					Fork:  &ateapi.ActorFork{Role: ateapi.ForkRole_FORK_ROLE_FORK, ExitTime: timestamppb.Now()},
				},
			},
			{
				Metadata: &ateapi.ResourceMetadata{Name: "gh-bazel-crashed"},
				Status: &ateapi.ActorStatus{
					State: ateapi.ActorState_ACTOR_STATE_CRASHED,
					Fork:  &ateapi.ActorFork{Role: ateapi.ForkRole_FORK_ROLE_FORK},
				},
			},
			{
				Metadata: &ateapi.ResourceMetadata{Name: "gh-bazel-golden-live"},
				Status: &ateapi.ActorStatus{
					State: ateapi.ActorState_ACTOR_STATE_RUNNING,
				},
			},
			{
				Metadata: &ateapi.ResourceMetadata{Name: "gh-bazel-golden-done"},
				Status: &ateapi.ActorStatus{
					State: ateapi.ActorState_ACTOR_STATE_SUSPENDED,
				},
			},
		},
	}
	conn := dialFakeControl(t, fake)
	client := NewSubstrateClient(conn, "https://unused", nil, DefaultConfig(), nil)

	active, exited, err := client.ListActiveRunners(context.Background())
	if err != nil {
		t.Fatalf("ListActiveRunners() error: %v", err)
	}
	if len(active) != 2 || !active["gh-bazel-live"] || !active["gh-bazel-golden-live"] {
		t.Fatalf("unexpected active map: %+v", active)
	}
	if len(exited) != 3 {
		t.Fatalf("expected 3 exited actors, got %v", exited)
	}
}
