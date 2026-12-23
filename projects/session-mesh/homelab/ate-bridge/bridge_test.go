package main

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
	"github.com/jomcgi/homelab/projects/session-mesh/proto/mesh/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

type testVerifier struct{}

func (testVerifier) Verify(_ context.Context, raw string) (actorjwt.Identity, error) {
	id := actorjwt.Identity{Atespace: "dev", ActorName: "worker", ActorUID: "u1"}
	switch raw {
	case "valid":
	case "no-uid":
		id.ActorUID = ""
	case "no-space":
		id.Atespace = ""
	case "no-name":
		id.ActorName = ""
	default:
		return actorjwt.Identity{}, errors.New("bad signature")
	}
	return id, nil
}

type fakeControl struct {
	ateapi.UnimplementedControlServer
	mu         sync.Mutex
	actors     map[string]*ateapi.Actor
	resumes    int
	creates    int
	resumeGate <-chan struct{}
}

func (f *fakeControl) find(ref *ateapi.ObjectRef) (*ateapi.Actor, error) {
	a := f.actors[ref.GetName()]
	if a == nil || a.Metadata.Atespace != ref.GetAtespace() {
		return nil, status.Error(codes.NotFound, "no such actor")
	}
	return a, nil
}

func (f *fakeControl) GetActor(_ context.Context, req *ateapi.GetActorRequest) (*ateapi.Actor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, err := f.find(req.Actor)
	if err != nil {
		return nil, err
	}
	return proto.Clone(a).(*ateapi.Actor), nil
}

func (f *fakeControl) ListActors(_ context.Context, req *ateapi.ListActorsRequest) (*ateapi.ListActorsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	// Exercise pagination even with just one actor.
	if req.GetOptions().GetPageToken() == "" {
		return &ateapi.ListActorsResponse{NextPageToken: "last"}, nil
	}
	resp := &ateapi.ListActorsResponse{}
	for _, a := range f.actors {
		if req.Atespace == "" || req.Atespace == a.Metadata.Atespace {
			resp.Actors = append(resp.Actors, proto.Clone(a).(*ateapi.Actor))
		}
	}
	return resp, nil
}

func (f *fakeControl) ResumeActor(ctx context.Context, req *ateapi.ResumeActorRequest) (*ateapi.ResumeActorResponse, error) {
	f.mu.Lock()
	f.resumes++
	gate := f.resumeGate
	f.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	a, err := f.find(req.Actor)
	if err != nil {
		return nil, err
	}
	a.Metadata.Version++
	a.Status.State = ateapi.ActorState_ACTOR_STATE_RUNNING
	return &ateapi.ResumeActorResponse{Actor: proto.Clone(a).(*ateapi.Actor), Resumed: true}, nil
}

func (f *fakeControl) CreateActor(_ context.Context, req *ateapi.CreateActorRequest) (*ateapi.Actor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.creates++
	a := req.GetActor()
	m := a.GetMetadata()
	if m.GetAtespace() != "dev" || m.GetName() != "new" || m.GetUid() != "" ||
		!proto.Equal(a.ActorTemplate, &ateapi.ObjectRef{Atespace: "dev", Name: "base"}) {
		return nil, status.Error(codes.InvalidArgument, "unexpected creation request")
	}
	if f.actors[m.Name] != nil {
		return nil, status.Error(codes.AlreadyExists, "name taken")
	}
	m.Uid, m.Version = "assigned-by-ate", 1
	a.Status = &ateapi.ActorStatus{State: ateapi.ActorState_ACTOR_STATE_SUSPENDED}
	f.actors[m.Name] = a
	return proto.Clone(a).(*ateapi.Actor), nil
}

func setup(t *testing.T, state ateapi.ActorState) (*bridge, *fakeControl) {
	t.Helper()
	f := &fakeControl{actors: map[string]*ateapi.Actor{
		"worker": {
			Metadata: &ateapi.ResourceMetadata{Atespace: "dev", Name: "worker", Uid: "u1", Version: 7},
			Status:   &ateapi.ActorStatus{State: state},
		},
	}}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := grpc.NewServer()
	ateapi.RegisterControlServer(s, f)
	go s.Serve(lis)
	t.Cleanup(s.Stop)
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	b, err := newBridge(Config{
		RouterBaseURL: "https://router.example/",
		ZoneMap:       map[string]string{"dev": "coder"},
		TemplateMap:   map[string]*ateapi.ObjectRef{"coder": {Atespace: "dev", Name: "base"}},
	}, ateapi.NewControlClient(conn), testVerifier{})
	if err != nil {
		t.Fatal(err)
	}
	return b, f
}

func requireCode(t *testing.T, err error, want codes.Code) {
	t.Helper()
	if status.Code(err) != want {
		t.Fatalf("got %v, want %s", err, want)
	}
}

func TestVerifyCaller(t *testing.T) {
	b, f := setup(t, ateapi.ActorState_ACTOR_STATE_RUNNING)
	ctx := t.Context()
	start := time.Now()
	req := &meshv1.VerifyCallerRequest{Credential: "valid"}
	res, err := b.VerifyCaller(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	p := res.Principal
	want := &meshv1.RuntimeBinding{ActorUid: "u1", ActivationId: "v7", RuntimeRef: "dev/worker"}
	if p.TenantId != "homelab" || p.ActorId != "u1" || p.Zone != "coder" ||
		res.GetSessionEpoch() != 7 || !proto.Equal(p.RuntimeBinding, want) ||
		p.ExpiresAt.AsTime().Before(start.Add(5*time.Minute)) || p.ExpiresAt.AsTime().After(time.Now().Add(5*time.Minute)) {
		t.Fatalf("unexpected principal or epoch: %v", res)
	}
	if len(p.AttestedTopics) != 2 ||
		!proto.Equal(p.AttestedTopics[0], &meshv1.Topic{Kind: "role", Key: "coder", Source: meshv1.Topic_ATTESTED}) ||
		!proto.Equal(p.AttestedTopics[1], &meshv1.Topic{Kind: "atespace", Key: "dev", Source: meshv1.Topic_ATTESTED}) {
		t.Fatalf("unexpected topics: %v", p.AttestedTopics)
	}
	for _, token := range []string{"", "invalid", "no-uid", "no-name", "no-space"} {
		_, err := b.VerifyCaller(ctx, &meshv1.VerifyCallerRequest{Credential: token})
		requireCode(t, err, codes.Unauthenticated)
	}
	f.mu.Lock()
	f.actors["worker"].Metadata.Uid = "replacement"
	f.mu.Unlock()
	_, err = b.VerifyCaller(ctx, req)
	requireCode(t, err, codes.Unauthenticated)
	_, err = b.ResolveEndpoint(ctx, &meshv1.ResolveEndpointRequest{TenantId: "homelab", ActorUid: "u1"})
	requireCode(t, err, codes.NotFound)
	_, err = b.Wake(ctx, &meshv1.WakeRequest{TenantId: "homelab", ActorUid: "u1", ActivationId: "v7"})
	requireCode(t, err, codes.NotFound)
	_, err = b.EnsureActor(ctx, &meshv1.EnsureActorRequest{TenantId: "homelab", ActorId: "u1"})
	requireCode(t, err, codes.NotFound)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.creates != 0 || f.resumes != 0 {
		t.Fatal("recycled name caused a create or resume")
	}
}

func TestDefaultZoneAndEpoch(t *testing.T) {
	b, f := setup(t, ateapi.ActorState_ACTOR_STATE_RESUMING)
	b.cfg.ZoneMap = nil
	f.mu.Lock()
	f.actors["worker"].Metadata.Version = 0
	f.mu.Unlock()
	res, err := b.VerifyCaller(t.Context(), &meshv1.VerifyCallerRequest{Credential: "valid"})
	if err != nil || res.Principal.Zone != "dev" || res.GetSessionEpoch() != 1 || res.Principal.RuntimeBinding.ActivationId != "v0" {
		t.Fatalf("unexpected defaults: %v, %v", res, err)
	}
}

func TestResolveEndpointAndRoute(t *testing.T) {
	b, f := setup(t, ateapi.ActorState_ACTOR_STATE_RUNNING)
	ctx := t.Context()
	req := &meshv1.ResolveEndpointRequest{TenantId: "homelab", ActorUid: "u1", ActivationId: "v7"}
	ep, err := b.ResolveEndpoint(ctx, req)
	if err != nil || ep.Parked || ep.UpstreamUri != "https://router.example/actors/u1" ||
		ep.RuntimeBinding.ActorUid != "u1" || ep.RuntimeBinding.ActivationId != "v7" {
		t.Fatalf("resolve on cold index: %v, %v", ep, err)
	}
	route, err := b.LookupRoute(ctx, &meshv1.LookupRouteRequest{TenantId: "homelab", RouteId: "u1"})
	if err != nil || route.ActorUid != "u1" || route.Endpoint != ep.UpstreamUri || route.Zone != "coder" || route.RouteEpoch != 1 {
		t.Fatalf("route: %v, %v", route, err)
	}
	_, err = b.LookupRoute(ctx, &meshv1.LookupRouteRequest{TenantId: "homelab", RouteId: "missing"})
	requireCode(t, err, codes.NotFound)
	req.ActivationId = "v6"
	_, err = b.ResolveEndpoint(ctx, req)
	requireCode(t, err, codes.NotFound)
	req.ActivationId = ""
	f.mu.Lock()
	f.actors["worker"].Status.State = ateapi.ActorState_ACTOR_STATE_CRASHED
	f.mu.Unlock()
	_, err = b.ResolveEndpoint(ctx, req)
	requireCode(t, err, codes.NotFound)
}

func TestTenantIsolation(t *testing.T) {
	b, _ := setup(t, ateapi.ActorState_ACTOR_STATE_RUNNING)
	ctx := t.Context()
	_, err := b.ResolveEndpoint(ctx, &meshv1.ResolveEndpointRequest{TenantId: "other", ActorUid: "u1"})
	requireCode(t, err, codes.NotFound)
	_, err = b.LookupRoute(ctx, &meshv1.LookupRouteRequest{TenantId: "other", RouteId: "u1"})
	requireCode(t, err, codes.NotFound)
	_, err = b.Wake(ctx, &meshv1.WakeRequest{TenantId: "other", ActorUid: "u1", ActivationId: "v7"})
	requireCode(t, err, codes.NotFound)
	_, err = b.EnsureActor(ctx, &meshv1.EnsureActorRequest{TenantId: "other", ActorId: "u1"})
	requireCode(t, err, codes.NotFound)
	_, err = b.Suspend(ctx, &meshv1.SuspendRequest{TenantId: "other", ActorUid: "u1", ActivationId: "v7"})
	requireCode(t, err, codes.NotFound)
}

// activate checks Done after joining the flight. Hold the fake RPC until
// every caller has joined, independent of goroutine scheduling.
type waiter struct {
	context.Context
	once   sync.Once
	joined chan<- struct{}
}

func (w *waiter) Done() <-chan struct{} {
	w.once.Do(func() { w.joined <- struct{}{} })
	return w.Context.Done()
}

func TestConcurrentResume(t *testing.T) {
	for _, method := range []string{"Wake", "EnsureActor"} {
		t.Run(method, func(t *testing.T) {
			b, f := setup(t, ateapi.ActorState_ACTOR_STATE_SUSPENDED)
			gate := make(chan struct{})
			f.mu.Lock()
			f.resumeGate = gate
			f.mu.Unlock()
			const calls = 20
			joined := make(chan struct{}, calls)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			var wg sync.WaitGroup
			for range calls {
				wg.Add(1)
				go func() {
					defer wg.Done()
					w := &waiter{Context: ctx, joined: joined}
					var binding *meshv1.RuntimeBinding
					var err error
					if method == "Wake" {
						var res *meshv1.WakeResponse
						res, err = b.Wake(w, &meshv1.WakeRequest{TenantId: "homelab", ActorUid: "u1", ActivationId: "v7"})
						binding = res.GetRuntimeBinding()
					} else {
						var res *meshv1.EnsureActorResponse
						res, err = b.EnsureActor(w, &meshv1.EnsureActorRequest{TenantId: "homelab", ActorId: "u1"})
						binding = res.GetRuntimeBinding()
					}
					if err != nil || binding.GetActorUid() != "u1" || binding.GetActivationId() != "v8" {
						t.Errorf("resume: %v, %v", binding, err)
					}
				}()
			}
			for range calls {
				select {
				case <-joined:
				case <-ctx.Done():
					close(gate)
					wg.Wait()
					t.Fatal("callers did not join the flight")
				}
			}
			close(gate)
			wg.Wait()
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.resumes != 1 || f.creates != 0 {
				t.Fatalf("got %d resumes and %d creates", f.resumes, f.creates)
			}
		})
	}
}

func TestEnsureActorCreatesFromTemplate(t *testing.T) {
	b, f := setup(t, ateapi.ActorState_ACTOR_STATE_RUNNING)
	for _, id := range []string{"coder/new", "assigned-by-ate"} {
		res, err := b.EnsureActor(t.Context(), &meshv1.EnsureActorRequest{TenantId: "homelab", ActorId: id})
		if err != nil || res.RuntimeBinding.ActorUid != "assigned-by-ate" || res.RuntimeBinding.RuntimeRef != "dev/new" {
			t.Fatalf("ensure %q: %v, %v", id, res, err)
		}
	}
	_, err := b.EnsureActor(t.Context(), &meshv1.EnsureActorRequest{TenantId: "homelab", ActorId: "other/new"})
	requireCode(t, err, codes.NotFound)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.creates != 1 || f.resumes != 2 {
		t.Fatalf("got %d creates and %d resumes", f.creates, f.resumes)
	}
}

func TestEnsureActorWithoutTemplate(t *testing.T) {
	b, _ := setup(t, ateapi.ActorState_ACTOR_STATE_SUSPENDED)
	b.cfg.TemplateMap = nil
	res, err := b.EnsureActor(t.Context(), &meshv1.EnsureActorRequest{TenantId: "homelab", ActorId: "worker"})
	if err != nil || res.RuntimeBinding.ActorUid != "u1" || res.RuntimeBinding.ActivationId != "v8" {
		t.Fatalf("resume by name: %v, %v", res, err)
	}
	_, err = b.EnsureActor(t.Context(), &meshv1.EnsureActorRequest{TenantId: "homelab", ActorId: "new"})
	requireCode(t, err, codes.NotFound)
}

func TestSuspendFencesActivationAndKeepsRoute(t *testing.T) {
	b, _ := setup(t, ateapi.ActorState_ACTOR_STATE_RUNNING)
	ctx := t.Context()
	stop := &meshv1.SuspendRequest{TenantId: "homelab", ActorUid: "u1", ActivationId: "v7"}
	if _, err := b.Suspend(ctx, stop); err != nil {
		t.Fatal(err)
	}
	resolve := &meshv1.ResolveEndpointRequest{TenantId: "homelab", ActorUid: "u1"}
	ep, err := b.ResolveEndpoint(ctx, resolve)
	if err != nil || !ep.Parked || ep.UpstreamUri != "" {
		t.Fatalf("parked endpoint: %v, %v", ep, err)
	}
	route := &meshv1.LookupRouteRequest{TenantId: "homelab", RouteId: "u1"}
	before, err := b.LookupRoute(ctx, route)
	if err != nil {
		t.Fatal(err)
	}
	wake := &meshv1.WakeRequest{TenantId: "homelab", ActorUid: "u1", ActivationId: "v7"}
	res, err := b.Wake(ctx, wake)
	if err != nil || res.RuntimeBinding.ActivationId != "v8" || res.RuntimeBinding.ActorUid != "u1" {
		t.Fatalf("wake: %v, %v", res, err)
	}
	_, err = b.Suspend(ctx, stop)
	requireCode(t, err, codes.NotFound)
	_, err = b.Wake(ctx, wake)
	requireCode(t, err, codes.NotFound)
	ep, err = b.ResolveEndpoint(ctx, resolve)
	if err != nil || ep.Parked || ep.RuntimeBinding.ActivationId != "v8" {
		t.Fatalf("stale suspend changed live endpoint: %v, %v", ep, err)
	}
	after, err := b.LookupRoute(ctx, route)
	if err != nil || !proto.Equal(before, after) {
		t.Fatalf("route changed: %v -> %v, %v", before, after, err)
	}
}
