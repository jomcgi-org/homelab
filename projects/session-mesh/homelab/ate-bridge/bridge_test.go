package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

var validJWT = "header." + base64.RawURLEncoding.EncodeToString([]byte(`{"exp":2000000000}`)) + ".signature"

type testVerifier struct{}

func (testVerifier) Verify(_ context.Context, raw string) (actorjwt.Identity, error) {
	id := actorjwt.Identity{Atespace: "dev", ActorName: "worker", ActorUID: "u1"}
	switch raw {
	case validJWT:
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
	mu           sync.Mutex
	actors       map[string]*ateapi.Actor
	resumes      int
	suspends     int
	suspendErr   error
	resumeResult *ateapi.Actor
	creates      int
	resumeGate   <-chan struct{}
	// resumeErr can refuse the nth resume, from 1. It runs with mu held.
	resumeErr   func(n int, a *ateapi.Actor) error
	onGet       func(a *ateapi.Actor) // runs before each read, with mu held
	createState ateapi.ActorState     // state of a created actor; default SUSPENDED
	listErrs    map[string]error      // by atespace
	policies    map[string]*ateapi.EgressPolicy
	policyErr   error
	calls       []string // policy writes and resumes, in order
}

// The policy methods follow ATE: create refuses a second policy, and update
// needs the stored UID and version.
func (f *fakeControl) CreateActorEgressPolicy(_ context.Context, req *ateapi.CreateActorEgressPolicyRequest) (*ateapi.EgressPolicy, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.policyErr != nil {
		return nil, f.policyErr
	}
	if _, err := f.find(req.Actor); err != nil {
		return nil, status.Error(codes.FailedPrecondition, "parent Actor does not exist")
	}
	m := req.GetEgressPolicy().GetMetadata()
	if m.GetAtespace() != req.Actor.Atespace || m.GetName() != "default" {
		return nil, status.Error(codes.InvalidArgument, "bad policy metadata")
	}
	if f.policies[req.Actor.Name] != nil {
		return nil, status.Error(codes.AlreadyExists, "EgressPolicy already exists")
	}
	p := proto.CloneOf(req.EgressPolicy)
	p.Metadata.Uid, p.Metadata.Version = "policy-uid", 1
	if f.policies == nil {
		f.policies = map[string]*ateapi.EgressPolicy{}
	}
	f.policies[req.Actor.Name] = p
	f.calls = append(f.calls, "create-policy")
	return proto.CloneOf(p), nil
}

func (f *fakeControl) GetActorEgressPolicy(_ context.Context, req *ateapi.GetActorEgressPolicyRequest) (*ateapi.EgressPolicy, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.policies[req.Actor.GetName()]
	if p == nil || req.Name != "default" {
		return nil, status.Error(codes.NotFound, "no policy")
	}
	return proto.CloneOf(p), nil
}

func (f *fakeControl) UpdateActorEgressPolicy(_ context.Context, req *ateapi.UpdateActorEgressPolicyRequest) (*ateapi.EgressPolicy, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, m := f.policies[req.Actor.GetName()], req.GetEgressPolicy().GetMetadata()
	if p == nil {
		return nil, status.Error(codes.NotFound, "no policy")
	}
	if m.GetUid() == "" || m.GetVersion() == 0 {
		return nil, status.Error(codes.InvalidArgument, "EgressPolicy UID and version are required")
	}
	if m.Uid != p.Metadata.Uid || m.Version != p.Metadata.Version {
		return nil, status.Error(codes.Aborted, "EgressPolicy version conflict")
	}
	p.Rules = proto.CloneOf(req.EgressPolicy).Rules
	p.Metadata.Version++
	f.calls = append(f.calls, "update-policy")
	return proto.CloneOf(p), nil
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
	if f.onGet != nil {
		f.onGet(a)
	}
	return proto.Clone(a).(*ateapi.Actor), nil
}

func (f *fakeControl) ListActors(_ context.Context, req *ateapi.ListActorsRequest) (*ateapi.ListActorsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.listErrs[req.Atespace]; err != nil {
		return nil, err
	}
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

func (f *fakeControl) SuspendActor(_ context.Context, req *ateapi.SuspendActorRequest) (*ateapi.SuspendActorResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.suspends++
	a, err := f.find(req.Actor)
	if err != nil {
		return nil, err
	}
	if req.Options.GetMode() != ateapi.DurabilityMode_DURABILITY_MODE_ASYNCHRONOUS {
		return nil, status.Error(codes.InvalidArgument, "expected asynchronous suspend")
	}
	if req.Options.GetUid() != a.Metadata.Uid || req.Options.GetVersion() != a.Metadata.Version {
		return nil, status.Error(codes.Aborted, "stale actor")
	}
	if f.suspendErr != nil {
		return nil, f.suspendErr
	}
	a.Metadata.Version++
	a.Status = &ateapi.ActorStatus{State: ateapi.ActorState_ACTOR_STATE_SUSPENDED}
	return &ateapi.SuspendActorResponse{Actor: proto.CloneOf(a)}, nil
}

func (f *fakeControl) ResumeActor(ctx context.Context, req *ateapi.ResumeActorRequest) (*ateapi.ResumeActorResponse, error) {
	f.mu.Lock()
	f.resumes++
	f.calls = append(f.calls, "resume")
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
	if a.Metadata.Uid != req.Options.GetUid() || a.Metadata.Version != req.Options.GetVersion() {
		return nil, status.Error(codes.Aborted, "stale actor")
	}
	if f.resumeErr != nil {
		if err := f.resumeErr(f.resumes, a); err != nil {
			return nil, err
		}
	}
	if f.resumeResult != nil {
		return &ateapi.ResumeActorResponse{Actor: proto.CloneOf(f.resumeResult)}, nil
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
	if f.createState != ateapi.ActorState_ACTOR_STATE_UNSPECIFIED {
		a.Status.State = f.createState
	}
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
	b.now = func() time.Time { return time.Unix(1999999900, 0) }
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

	req := &meshv1.VerifyCallerRequest{Credential: validJWT}
	res, err := b.VerifyCaller(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	p := res.Principal
	want := &meshv1.RuntimeBinding{ActorUid: "u1", ActivationId: "v7", RuntimeRef: "dev/worker"}
	if p.TenantId != "homelab" || p.ActorId != "u1" || p.Zone != "coder" ||
		res.GetSessionEpoch() != 7 || !proto.Equal(p.RuntimeBinding, want) ||
		!p.ExpiresAt.AsTime().Equal(time.Unix(2000000000, 0)) {
		t.Fatalf("unexpected principal or epoch: %v", res)
	}
	b.now = func() time.Time { return time.Unix(1999999999, 0) }
	again, err := b.VerifyCaller(ctx, req)
	if err != nil || !proto.Equal(again.Principal.ExpiresAt, p.ExpiresAt) {
		t.Fatalf("expiry moved: %v, %v", again, err)
	}
	b.now = func() time.Time { return time.Unix(2000000000, 0) }
	_, err = b.VerifyCaller(ctx, req)
	requireCode(t, err, codes.Unauthenticated)
	b.now = func() time.Time { return time.Unix(1999999999, 0) }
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

func TestPrivilegedZones(t *testing.T) {
	b, f := setup(t, ateapi.ActorState_ACTOR_STATE_RUNNING)
	f.mu.Lock()
	f.actors["worker"].Metadata.Atespace = "intsec"
	f.mu.Unlock()
	b.verifier = spaceVerifier{"intsec"}
	_, err := b.VerifyCaller(t.Context(), &meshv1.VerifyCallerRequest{Credential: validJWT})
	requireCode(t, err, codes.Unauthenticated)
	for _, zone := range []string{"human_operator", "custom_admin"} {
		_, err := newBridge(Config{RouterBaseURL: "https://example.org", ZoneMap: map[string]string{"dev": zone}, HumanAdminZones: []string{"custom_admin"}}, nil, nil)
		if err == nil {
			t.Fatalf("accepted actor mapping to %s", zone)
		}
	}
}

type spaceVerifier struct{ space string }

func (v spaceVerifier) Verify(context.Context, string) (actorjwt.Identity, error) {
	return actorjwt.Identity{Atespace: v.space, ActorName: "worker", ActorUID: "u1"}, nil
}

func TestRequireFencedResume(t *testing.T) {
	b, f := setup(t, ateapi.ActorState_ACTOR_STATE_SUSPENDED)
	for _, id := range []string{"worker", "new", "missing-uid"} {
		_, err := b.EnsureActor(t.Context(), &meshv1.EnsureActorRequest{TenantId: "homelab", ActorId: id})
		requireCode(t, err, codes.NotFound)
	}
	for _, a := range []actor{{uid: "u1"}, {version: 7}} {
		_, err := b.resume(t.Context(), a, b.suspendCount())
		requireCode(t, err, codes.FailedPrecondition)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.creates != 0 || f.resumes != 0 {
		t.Fatal("unfenced mutation")
	}
}

func TestResumeRejectsReplacementOrNewVersion(t *testing.T) {
	b, f := setup(t, ateapi.ActorState_ACTOR_STATE_SUSPENDED)
	a, err := b.lookup(t.Context(), "u1")
	requireCode(t, err, codes.OK)
	for _, m := range []*ateapi.ResourceMetadata{
		{Atespace: "dev", Name: "worker", Uid: "u2", Version: 7},
		{Atespace: "dev", Name: "worker", Uid: "u1", Version: 8},
	} {
		f.mu.Lock()
		f.actors["worker"].Metadata = m
		f.mu.Unlock()
		_, err := b.resume(t.Context(), a, b.suspendCount())
		requireCode(t, err, codes.Aborted)
	}
}

func TestResumeChecksReturnedActor(t *testing.T) {
	for _, tc := range []struct {
		uid   string
		state ateapi.ActorState
		want  codes.Code
	}{
		{"replacement", ateapi.ActorState_ACTOR_STATE_RUNNING, codes.NotFound},
		{"u1", ateapi.ActorState_ACTOR_STATE_SUSPENDED, codes.Unavailable},
	} {
		b, f := setup(t, ateapi.ActorState_ACTOR_STATE_SUSPENDED)
		f.mu.Lock()
		f.resumeResult = &ateapi.Actor{
			Metadata: &ateapi.ResourceMetadata{Atespace: "dev", Name: "worker", Uid: tc.uid, Version: 8},
			Status:   &ateapi.ActorStatus{State: tc.state},
		}
		f.mu.Unlock()
		_, err := b.Wake(t.Context(), &meshv1.WakeRequest{TenantId: "homelab", ActorUid: "u1", ActivationId: "v7"})
		requireCode(t, err, tc.want)
	}
}

func TestAssignmentActivation(t *testing.T) {
	b, f := setup(t, ateapi.ActorState_ACTOR_STATE_RUNNING)
	for _, tc := range []struct {
		state           ateapi.ActorState
		pod, activation string
		epoch           int64
		want            string
	}{
		{ateapi.ActorState_ACTOR_STATE_RUNNING, "pod", "activation", 3, "activation"},
		{ateapi.ActorState_ACTOR_STATE_RUNNING, "pod", "", 3, "w:pod:3"},
		{ateapi.ActorState_ACTOR_STATE_RESUMING, "pod", "", 4, "w:pod:4"},
		{ateapi.ActorState_ACTOR_STATE_SUSPENDED, "pod", "", 4, "v7"},
		{ateapi.ActorState_ACTOR_STATE_RUNNING, "", "", 4, "v7"},
	} {
		f.mu.Lock()
		f.actors["worker"].Status = &ateapi.ActorStatus{
			State:            tc.state,
			WorkerAssignment: &ateapi.WorkerAssignment{WorkerPodUid: tc.pod, WorkerEpoch: tc.epoch, ActorActivationUid: tc.activation},
		}
		f.mu.Unlock()
		ep, err := b.ResolveEndpoint(t.Context(), &meshv1.ResolveEndpointRequest{TenantId: "homelab", ActorUid: "u1"})
		if err != nil || ep.GetRuntimeBinding().GetActivationId() != tc.want {
			t.Fatalf("assignment %+v: got %v, %v", tc, ep, err)
		}
	}
}

func TestRouterMode(t *testing.T) {
	base, _ := setup(t, ateapi.ActorState_ACTOR_STATE_RUNNING)
	for _, tc := range []struct{ mode, want string }{
		{"", "https://router.example/actors/u1"},
		{"path", "https://router.example/actors/u1"},
		{"header", "https://router.example"},
	} {
		cfg := base.cfg
		cfg.RouterMode = tc.mode
		b, err := newBridge(cfg, base.control, base.verifier)
		if err != nil {
			t.Fatalf("mode %q: %v", tc.mode, err)
		}
		ep, err := b.ResolveEndpoint(t.Context(), &meshv1.ResolveEndpointRequest{TenantId: "homelab", ActorUid: "u1"})
		if err != nil || ep.GetUpstreamUri() != tc.want || ep.GetRuntimeBinding().GetRuntimeRef() != "dev/worker" {
			t.Fatalf("mode %q: endpoint %v, %v", tc.mode, ep, err)
		}
		route, err := b.LookupRoute(t.Context(), &meshv1.LookupRouteRequest{TenantId: "homelab", RouteId: "u1"})
		if err != nil || route.GetEndpoint() != tc.want {
			t.Fatalf("mode %q: route %v, %v", tc.mode, route, err)
		}
	}
	cfg := base.cfg
	cfg.RouterMode = "unknown"
	if _, err := newBridge(cfg, base.control, base.verifier); err == nil {
		t.Fatal("accepted unknown router mode")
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
	if f.creates != 1 || f.resumes != 1 {
		t.Fatalf("got %d creates and %d resumes", f.creates, f.resumes)
	}
}

const testPolicyMap = `{"coder":{"rules":[{"http":{
	"hostnames":["roam-broker.roam-broker.svc"],"ports":{"numbers":[8081]},
	"effects":{"replaceHeaders":[{"header":"authorization","prefix":"Bearer ",
		"actorJwt":{"audiences":["roam-broker"],"expirationSeconds":900}}]}}}]}}`

func TestParseEgressPolicyMap(t *testing.T) {
	got, err := parseEgressPolicyMap(testPolicyMap)
	if err != nil {
		t.Fatal(err)
	}
	want := &ateapi.EgressPolicy{Rules: []*ateapi.EgressRule{{Http: &ateapi.HttpRule{
		Hostnames: []string{"roam-broker.roam-broker.svc"},
		Ports:     &ateapi.Ports{Numbers: []int32{8081}},
		Effects: &ateapi.HttpRuleEffects{ReplaceHeaders: []*ateapi.CredentialHeader{{
			Header: "authorization", Prefix: "Bearer ",
			ActorJwt: &ateapi.ActorJwtSource{Audiences: []string{"roam-broker"}, ExpirationSeconds: 900},
		}}},
	}}}}
	if len(got) != 1 || !proto.Equal(got["coder"], want) {
		t.Fatalf("parsed %v", got)
	}
	if got, err := parseEgressPolicyMap("{}"); err != nil || len(got) != 0 {
		t.Fatalf("empty map: %v, %v", got, err)
	}
	// An explicit empty list denies all egress.
	if got, err := parseEgressPolicyMap(`{"coder":{"rules":[]}}`); err != nil || got["coder"] == nil || len(got["coder"].Rules) != 0 {
		t.Fatalf("no rules: %v, %v", got, err)
	}
	for _, raw := range []string{"", "[]", `{"coder":null}`, `{"coder":[]}`, `{"coder":{"rulez":[]}}`, `{"coder":{}}`, `{"coder":{"rules":null}}`} {
		if _, err := parseEgressPolicyMap(raw); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}

func TestEgressPolicyMapNeedsATemplateAndAPolicy(t *testing.T) {
	base, _ := setup(t, ateapi.ActorState_ACTOR_STATE_RUNNING)
	policies, err := parseEgressPolicyMap(testPolicyMap)
	if err != nil {
		t.Fatal(err)
	}
	valid := policies["coder"]
	for name, tc := range map[string]struct {
		zones map[string]*ateapi.EgressPolicy
		ok    bool
	}{
		"template zone": {map[string]*ateapi.EgressPolicy{"coder": valid}, true},
		"unknown zone":  {map[string]*ateapi.EgressPolicy{"other": valid}, false},
		"no template":   {map[string]*ateapi.EgressPolicy{"reviewer": valid}, false},
		"empty zone":    {map[string]*ateapi.EgressPolicy{"": valid}, false},
		"no rules":      {map[string]*ateapi.EgressPolicy{"coder": {}}, true},
		"no policy":     {map[string]*ateapi.EgressPolicy{"coder": nil}, false},
	} {
		cfg := base.cfg
		cfg.ZoneMap = map[string]string{"dev": "coder", "review": "reviewer"}
		cfg.EgressPolicyMap = tc.zones
		if _, err := newBridge(cfg, base.control, base.verifier); (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestEnsureActorSetsTheEgressPolicyBeforeResume(t *testing.T) {
	b, f := setup(t, ateapi.ActorState_ACTOR_STATE_RUNNING)
	policies, err := parseEgressPolicyMap(testPolicyMap)
	if err != nil {
		t.Fatal(err)
	}
	b.cfg.EgressPolicyMap = policies
	ensure := func(id string, want ...string) {
		t.Helper()
		f.mu.Lock()
		f.calls = nil
		f.mu.Unlock()
		_, err := b.EnsureActor(t.Context(), &meshv1.EnsureActorRequest{TenantId: "homelab", ActorId: id})
		requireCode(t, err, codes.OK)
		f.mu.Lock()
		defer f.mu.Unlock()
		if !slices.Equal(f.calls, want) {
			t.Fatalf("ensure %s: calls %v, want %v", id, f.calls, want)
		}
	}
	ensure("coder/new", "create-policy", "resume")
	// The same rules need no write.
	ensure("coder/new")

	changed, err := parseEgressPolicyMap(strings.ReplaceAll(testPolicyMap, "8081", "8082"))
	if err != nil {
		t.Fatal(err)
	}
	b.cfg.EgressPolicyMap = changed
	f.mu.Lock()
	f.actors["new"].Status.State = ateapi.ActorState_ACTOR_STATE_SUSPENDED
	f.mu.Unlock()
	ensure("coder/new", "update-policy", "resume")
	f.mu.Lock()
	if got := f.policies["new"].Rules; !proto.Equal(got[0], changed["coder"].Rules[0]) {
		t.Errorf("stored rules: %v", got)
	}
	f.mu.Unlock()

	// An actor in the template atespace gets its policy on both qualified and
	// bare-UID EnsureActor. Another atespace in the same zone is left alone.
	ensure("coder/worker", "create-policy")
	f.mu.Lock()
	delete(f.policies, "worker")
	f.mu.Unlock()
	ensure("u1", "create-policy")

	b.cfg.ZoneMap["factory-r-homelab"] = "coder"
	f.mu.Lock()
	f.actors["factory-actor"] = &ateapi.Actor{
		Metadata: &ateapi.ResourceMetadata{Atespace: "factory-r-homelab", Name: "factory-actor", Uid: "u-factory", Version: 1},
		Status:   &ateapi.ActorStatus{State: ateapi.ActorState_ACTOR_STATE_SUSPENDED},
	}
	f.mu.Unlock()
	ensure("u-factory", "resume")
}

// A zone with "rules": [] gets a stored policy without rules, which also removes
// the rules of an earlier configuration.
func TestAnEmptyEgressPolicyIsStoredBeforeResume(t *testing.T) {
	base, f := setup(t, ateapi.ActorState_ACTOR_STATE_RUNNING)
	policies, err := parseEgressPolicyMap(`{"coder":{"rules":[]}}`)
	if err != nil {
		t.Fatal(err)
	}
	cfg := base.cfg
	cfg.EgressPolicyMap = policies
	b, err := newBridge(cfg, base.control, base.verifier)
	if err != nil {
		t.Fatal(err)
	}
	expect := func(when string, want ...string) {
		t.Helper()
		f.mu.Lock()
		defer f.mu.Unlock()
		if !slices.Equal(f.calls, want) {
			t.Fatalf("%s: calls %v, want %v", when, f.calls, want)
		}
		if stored := f.policies["new"]; stored == nil || len(stored.Rules) != 0 {
			t.Fatalf("%s: stored policy %v", when, stored)
		}
		f.calls = nil
	}
	ensure := &meshv1.EnsureActorRequest{TenantId: "homelab", ActorId: "coder/new"}
	if _, err := b.EnsureActor(t.Context(), ensure); err != nil {
		t.Fatal(err)
	}
	expect("create", "create-policy", "resume")
	// The stored policy is equal, so it needs no write.
	if _, err := b.EnsureActor(t.Context(), ensure); err != nil {
		t.Fatal(err)
	}
	expect("again")

	// A wake removes the rules that an earlier configuration gave the actor.
	wider, err := parseEgressPolicyMap(testPolicyMap)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.policies["new"].Rules = wider["coder"].Rules
	f.actors["new"].Status.State = ateapi.ActorState_ACTOR_STATE_SUSPENDED
	uid := f.actors["new"].Metadata.Uid
	activation := fmt.Sprintf("v%d", f.actors["new"].Metadata.Version)
	f.mu.Unlock()
	if _, err := b.Wake(t.Context(), &meshv1.WakeRequest{TenantId: "homelab", ActorUid: uid, ActivationId: activation}); err != nil {
		t.Fatal(err)
	}
	expect("wake", "update-policy", "resume")
}

func TestWakeReconcilesEgressPolicyBeforeResume(t *testing.T) {
	b, f := setup(t, ateapi.ActorState_ACTOR_STATE_RUNNING)
	policies, err := parseEgressPolicyMap(testPolicyMap)
	if err != nil {
		t.Fatal(err)
	}
	b.cfg.EgressPolicyMap = policies

	// A failed initial creation leaves a suspended actor without a policy.
	f.mu.Lock()
	f.policyErr = status.Error(codes.PermissionDenied, "denied")
	f.mu.Unlock()
	_, err = b.EnsureActor(t.Context(), &meshv1.EnsureActorRequest{TenantId: "homelab", ActorId: "coder/new"})
	requireCode(t, err, codes.PermissionDenied)

	// Wake must not resume while policy creation still fails.
	f.mu.Lock()
	uid := f.actors["new"].Metadata.Uid
	f.calls = nil
	f.mu.Unlock()
	wakeReq := &meshv1.WakeRequest{TenantId: "homelab", ActorUid: uid, ActivationId: "v1"}
	_, err = b.Wake(t.Context(), wakeReq)
	requireCode(t, err, codes.PermissionDenied)
	f.mu.Lock()
	if f.resumes != 0 {
		f.mu.Unlock()
		t.Fatal("Wake resumed an actor whose egress policy failed")
	}
	// Once policy creation succeeds, concurrent Wake calls deduplicate and
	// reconcile the policy before resuming once.
	f.policyErr = nil
	f.calls = nil
	f.mu.Unlock()

	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := b.Wake(t.Context(), wakeReq)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		requireCode(t, err, codes.OK)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.calls, []string{"create-policy", "resume"}) || f.resumes != 1 {
		t.Fatalf("calls %v resumes %d", f.calls, f.resumes)
	}
}

func TestEgressPolicyExpandsClusterDomain(t *testing.T) {
	base, _ := setup(t, ateapi.ActorState_ACTOR_STATE_RUNNING)
	policies, err := parseEgressPolicyMap(`{"coder":{"rules":[{"http":{"hostnames":["roam-broker.roam-broker.svc"],"ports":{"numbers":[8081]}}}]}}`)
	if err != nil {
		t.Fatal(err)
	}
	cfg := base.cfg
	cfg.ClusterDomain = "homelab.test"
	cfg.EgressPolicyMap = policies
	b, err := newBridge(cfg, base.control, base.verifier)
	if err != nil {
		t.Fatal(err)
	}
	got := b.cfg.EgressPolicyMap["coder"].GetRules()[0].GetHttp().GetHostnames()
	want := []string{"roam-broker.roam-broker.svc.homelab.test", "roam-broker.roam-broker.svc"}
	if !slices.Equal(got, want) {
		t.Fatalf("expanded hostnames = %v, want %v", got, want)
	}
}

func TestEnsureActorSetsTheEgressPolicyOfAnActorCreatedActive(t *testing.T) {
	b, f := setup(t, ateapi.ActorState_ACTOR_STATE_RUNNING)
	policies, err := parseEgressPolicyMap(testPolicyMap)
	if err != nil {
		t.Fatal(err)
	}
	b.cfg.EgressPolicyMap = policies
	f.mu.Lock()
	f.createState = ateapi.ActorState_ACTOR_STATE_RUNNING
	f.mu.Unlock()
	_, err = b.EnsureActor(t.Context(), &meshv1.EnsureActorRequest{TenantId: "homelab", ActorId: "coder/new"})
	requireCode(t, err, codes.OK)
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.calls, []string{"create-policy"}) {
		t.Fatalf("calls %v", f.calls)
	}
}

func TestEnsureActorDoesNotResumeWithoutItsEgressPolicy(t *testing.T) {
	b, f := setup(t, ateapi.ActorState_ACTOR_STATE_RUNNING)
	policies, err := parseEgressPolicyMap(testPolicyMap)
	if err != nil {
		t.Fatal(err)
	}
	b.cfg.EgressPolicyMap = policies
	f.mu.Lock()
	f.policyErr = status.Error(codes.PermissionDenied, "not an editor")
	f.mu.Unlock()
	_, err = b.EnsureActor(t.Context(), &meshv1.EnsureActorRequest{TenantId: "homelab", ActorId: "coder/new"})
	requireCode(t, err, codes.PermissionDenied)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.resumes != 0 {
		t.Fatal("resumed an actor without its egress policy")
	}
}

func TestLookupRouteMapsHexToTheActorUUID(t *testing.T) {
	const uid = "0f8fad5b-d9cb-469f-a165-70867728950e"
	const hex = "0f8fad5bd9cb469fa16570867728950e"
	b, f := setup(t, ateapi.ActorState_ACTOR_STATE_RUNNING)
	f.mu.Lock()
	f.actors["worker"].Metadata.Uid = uid
	f.mu.Unlock()
	for _, id := range []string{hex, uid} {
		route, err := b.LookupRoute(t.Context(), &meshv1.LookupRouteRequest{TenantId: "homelab", RouteId: id})
		if err != nil || route.GetActorUid() != uid {
			t.Fatalf("route %q: %v, %v", id, route, err)
		}
	}
	for _, id := range []string{"", "u1", uid, strings.ToUpper(hex), hex[1:], hex + "0", "g" + hex[1:], hex + "\n"} {
		if got := actorUIDFromRoute(id); got != id {
			t.Errorf("changed %q to %q", id, got)
		}
	}
}

func TestLookupContinuesPastAFailedAtespace(t *testing.T) {
	denied := status.Error(codes.PermissionDenied, "no access")
	missing := status.Error(codes.NotFound, "no atespace")
	down := status.Error(codes.Unavailable, "down")
	for name, tc := range map[string]struct {
		id   string
		errs map[string]error
		want codes.Code
	}{
		"denied and missing before a match": {"u1", map[string]error{"a": denied, "b": missing}, codes.OK},
		"unavailable before a match":        {"u1", map[string]error{"a": down}, codes.OK},
		"unavailable and no match":          {"u2", map[string]error{"b": down, "z": denied}, codes.Unavailable},
		"denied, missing and no match":      {"u2", map[string]error{"a": denied, "b": missing}, codes.NotFound},
		"all empty":                         {"u2", nil, codes.NotFound},
	} {
		t.Run(name, func(t *testing.T) {
			b, f := setup(t, ateapi.ActorState_ACTOR_STATE_RUNNING)
			b.cfg.ZoneMap = map[string]string{"a": "coder", "b": "coder", "dev": "coder", "z": "coder"}
			f.mu.Lock()
			f.listErrs = tc.errs
			f.mu.Unlock()
			_, err := b.LookupRoute(t.Context(), &meshv1.LookupRouteRequest{TenantId: "homelab", RouteId: tc.id})
			requireCode(t, err, tc.want)
		})
	}
}

func TestEnsureActorWithoutTemplate(t *testing.T) {
	b, _ := setup(t, ateapi.ActorState_ACTOR_STATE_SUSPENDED)
	b.cfg.TemplateMap = nil
	res, err := b.EnsureActor(t.Context(), &meshv1.EnsureActorRequest{TenantId: "homelab", ActorId: "u1"})
	if err != nil || res.RuntimeBinding.ActorUid != "u1" || res.RuntimeBinding.ActivationId != "v8" {
		t.Fatalf("resume by UID: %v, %v", res, err)
	}
	_, err = b.EnsureActor(t.Context(), &meshv1.EnsureActorRequest{TenantId: "homelab", ActorId: "new"})
	requireCode(t, err, codes.NotFound)
}

func TestSuspendFencesActivationAndKeepsRoute(t *testing.T) {
	b, f := setup(t, ateapi.ActorState_ACTOR_STATE_RUNNING)
	other, err := newBridge(b.cfg, b.control, testVerifier{})
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.actors["worker"].Status.WorkerAssignment = &ateapi.WorkerAssignment{WorkerPodUid: "pod", WorkerEpoch: 3}
	f.mu.Unlock()
	ctx := t.Context()
	resolve := &meshv1.ResolveEndpointRequest{TenantId: "homelab", ActorUid: "u1"}
	ep, err := other.ResolveEndpoint(ctx, resolve)
	if err != nil || ep.Parked || ep.RuntimeBinding.ActivationId != "w:pod:3" {
		t.Fatalf("initial endpoint: %v, %v", ep, err)
	}
	stop := &meshv1.SuspendRequest{TenantId: "homelab", ActorUid: "u1"}
	for _, stale := range []string{"", "v7", "w:pod:2"} {
		stop.ActivationId = stale
		_, err := b.Suspend(ctx, stop)
		requireCode(t, err, codes.NotFound)
	}
	stop.ActivationId = "w:pod:3"
	_, err = b.Suspend(ctx, stop)
	requireCode(t, err, codes.OK)
	ep, err = other.ResolveEndpoint(ctx, resolve)
	if err != nil || !ep.Parked || ep.UpstreamUri != "" || ep.RuntimeBinding.ActivationId != "v8" {
		t.Fatalf("parked endpoint on second bridge: %v, %v", ep, err)
	}
	_, err = other.Suspend(ctx, stop)
	requireCode(t, err, codes.NotFound)
	stop.ActivationId = "v8"
	_, err = other.Suspend(ctx, stop)
	requireCode(t, err, codes.OK)
	route := &meshv1.LookupRouteRequest{TenantId: "homelab", RouteId: "u1"}
	before, err := b.LookupRoute(ctx, route)
	requireCode(t, err, codes.OK)
	wake := &meshv1.WakeRequest{TenantId: "homelab", ActorUid: "u1", ActivationId: "v8"}
	res, err := other.Wake(ctx, wake)
	if err != nil || res.RuntimeBinding.ActivationId != "v9" || res.RuntimeBinding.ActorUid != "u1" {
		t.Fatalf("wake: %v, %v", res, err)
	}
	_, err = b.Suspend(ctx, stop)
	requireCode(t, err, codes.NotFound)
	_, err = b.Wake(ctx, wake)
	requireCode(t, err, codes.NotFound)
	ep, err = b.ResolveEndpoint(ctx, resolve)
	if err != nil || ep.Parked || ep.RuntimeBinding.ActivationId != "v9" {
		t.Fatalf("stale suspend changed live endpoint: %v, %v", ep, err)
	}
	after, err := b.LookupRoute(ctx, route)
	if err != nil || !proto.Equal(before, after) {
		t.Fatalf("route changed: %v -> %v, %v", before, after, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.suspends != 1 || f.resumes != 1 {
		t.Fatalf("got %d suspends and %d resumes", f.suspends, f.resumes)
	}
}

func TestSuspendRejectedByATE(t *testing.T) {
	b, f := setup(t, ateapi.ActorState_ACTOR_STATE_RUNNING)
	f.mu.Lock()
	f.suspendErr = status.Error(codes.Aborted, "actor changed during suspend")
	f.mu.Unlock()
	_, err := b.Suspend(t.Context(), &meshv1.SuspendRequest{TenantId: "homelab", ActorUid: "u1", ActivationId: "v7"})
	requireCode(t, err, codes.Aborted)
	ep, err := b.ResolveEndpoint(t.Context(), &meshv1.ResolveEndpointRequest{TenantId: "homelab", ActorUid: "u1"})
	if err != nil || ep.Parked {
		t.Fatalf("rejected suspend changed endpoint: %v, %v", ep, err)
	}
}

func TestNewRPCServerRequiresTLSAndAuth(t *testing.T) {
	if _, err := newRPCServer("", "", "", "secret"); err == nil {
		t.Fatal("accepted plaintext server without TLS")
	}

	dir := t.TempDir()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := newRPCServer(certFile, keyFile, "", ""); err == nil {
		t.Fatal("accepted TLS server without bearer token or client CA")
	}

	srv, err := newRPCServer(certFile, keyFile, "", "bridge-secret")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := setup(t, ateapi.ActorState_ACTOR_STATE_RUNNING)
	meshv1.RegisterRuntimeServiceServer(srv, b)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(certPEM)
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
		MinVersion: tls.VersionTLS13,
		RootCAs:    pool,
		ServerName: "localhost",
	})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client := meshv1.NewRuntimeServiceClient(conn)

	// Missing bearer token is rejected.
	_, err = client.LookupRoute(t.Context(), &meshv1.LookupRouteRequest{TenantId: "homelab", RouteId: "u1"})
	requireCode(t, err, codes.Unauthenticated)

	// Valid bearer token over TLS succeeds.
	ctx := metadata.AppendToOutgoingContext(t.Context(), "authorization", "Bearer bridge-secret")
	if _, err := client.LookupRoute(ctx, &meshv1.LookupRouteRequest{TenantId: "homelab", RouteId: "u1"}); err != nil {
		t.Fatalf("expected authenticated TLS call to succeed: %v", err)
	}
}

func makeTestCert(t *testing.T, serial int64, isCA bool, parent *x509.Certificate, parentKey *ecdsa.PrivateKey, usage x509.ExtKeyUsage) (*x509.Certificate, *ecdsa.PrivateKey, []byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(serial),
		Subject:               pkix.Name{CommonName: "localhost"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		BasicConstraintsValid: true,
		IsCA:                  isCA,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:              []string{"localhost"},
	}
	if isCA {
		tmpl.KeyUsage |= x509.KeyUsageCertSign
	} else {
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{usage}
	}
	signerCert := tmpl
	signerKey := key
	if parent != nil {
		signerCert = parent
		signerKey = parentKey
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, signerCert, &key.PublicKey, signerKey)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return parsed, key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

func TestNewRPCServerReloadsTLSOnRotation(t *testing.T) {
	dir := t.TempDir()
	ca1, ca1Key, ca1PEM, _ := makeTestCert(t, 10, true, nil, nil, 0)
	_, _, srv1PEM, srv1KeyPEM := makeTestCert(t, 11, false, ca1, ca1Key, x509.ExtKeyUsageServerAuth)
	_, _, cli1PEM, cli1KeyPEM := makeTestCert(t, 12, false, ca1, ca1Key, x509.ExtKeyUsageClientAuth)

	certFile := filepath.Join(dir, "tls.crt")
	keyFile := filepath.Join(dir, "tls.key")
	caFile := filepath.Join(dir, "ca.crt")
	for path, data := range map[string][]byte{certFile: srv1PEM, keyFile: srv1KeyPEM, caFile: ca1PEM} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	srv, err := newRPCServer(certFile, keyFile, caFile, "")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := setup(t, ateapi.ActorState_ACTOR_STATE_RUNNING)
	meshv1.RegisterRuntimeServiceServer(srv, b)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	dialAndCheck := func(rootPEM, cliCertPEM, cliKeyPEM []byte, wantSerial int64) error {
		cliCert, err := tls.X509KeyPair(cliCertPEM, cliKeyPEM)
		if err != nil {
			return err
		}
		roots := x509.NewCertPool()
		roots.AppendCertsFromPEM(rootPEM)
		var gotSerial int64
		cfg := &tls.Config{
			MinVersion:   tls.VersionTLS13,
			RootCAs:      roots,
			ServerName:   "localhost",
			Certificates: []tls.Certificate{cliCert},
			VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) > 0 {
					gotSerial = cs.PeerCertificates[0].SerialNumber.Int64()
				}
				return nil
			},
		}
		conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(cfg)))
		if err != nil {
			return err
		}
		defer conn.Close()
		client := meshv1.NewRuntimeServiceClient(conn)
		_, err = client.LookupRoute(t.Context(), &meshv1.LookupRouteRequest{TenantId: "homelab", RouteId: "u1"})
		if err != nil {
			return err
		}
		if gotSerial != wantSerial {
			return fmt.Errorf("got server cert serial %d, want %d", gotSerial, wantSerial)
		}
		return nil
	}

	// Initial mTLS handshake presents serial 11.
	if err := dialAndCheck(ca1PEM, cli1PEM, cli1KeyPEM, 11); err != nil {
		t.Fatalf("initial mTLS call failed: %v", err)
	}

	// Rotate both the CA and leaf certificates on disk without restarting srv.
	ca2, ca2Key, ca2PEM, _ := makeTestCert(t, 20, true, nil, nil, 0)
	_, _, srv2PEM, srv2KeyPEM := makeTestCert(t, 21, false, ca2, ca2Key, x509.ExtKeyUsageServerAuth)
	_, _, cli2PEM, cli2KeyPEM := makeTestCert(t, 22, false, ca2, ca2Key, x509.ExtKeyUsageClientAuth)
	for path, data := range map[string][]byte{certFile: srv2PEM, keyFile: srv2KeyPEM, caFile: ca2PEM} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// New handshake uses rotated CA and presents serial 21.
	if err := dialAndCheck(ca2PEM, cli2PEM, cli2KeyPEM, 21); err != nil {
		t.Fatalf("post-rotation mTLS call failed: %v", err)
	}
	// Old client certificate from CA 1 is now rejected.
	if err := dialAndCheck(ca2PEM, cli1PEM, cli1KeyPEM, 21); err == nil {
		t.Fatal("expected rotated server to reject client signed by retired CA")
	}

	// Simulate a transient partial rotation (mismatched cert/key) under
	// concurrent handshakes: the server must keep serving the latest valid CA 2
	// credentials (serial 21) and never revert to CA 1.
	if err := os.WriteFile(keyFile, srv1KeyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- dialAndCheck(ca2PEM, cli2PEM, cli2KeyPEM, 21)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("fallback mTLS call during partial rotation failed: %v", err)
		}
	}
	if err := dialAndCheck(ca2PEM, cli1PEM, cli1KeyPEM, 21); err == nil {
		t.Fatal("fallback during partial rotation must still reject retired CA")
	}
}

func TestWakeResumesSuspendedActorWithPreSuspendActivation(t *testing.T) {
	b, f := setup(t, ateapi.ActorState_ACTOR_STATE_RUNNING)
	f.mu.Lock()
	f.actors["worker"].Status.WorkerAssignment = &ateapi.WorkerAssignment{WorkerPodUid: "pod-1", WorkerEpoch: 3}
	f.mu.Unlock()
	ctx := t.Context()

	// Suspend with the running assignment activation ("w:pod-1:3"); ATE drops the
	// worker assignment and bumps the suspended version to "v8".
	if _, err := b.Suspend(ctx, &meshv1.SuspendRequest{TenantId: "homelab", ActorUid: "u1", ActivationId: "w:pod-1:3"}); err != nil {
		t.Fatalf("suspend: %v", err)
	}
	// Session-mesh still holds the pre-suspend activation ("w:pod-1:3") when waking.
	res, err := b.Wake(ctx, &meshv1.WakeRequest{TenantId: "homelab", ActorUid: "u1", ActivationId: "w:pod-1:3"})
	if err != nil {
		t.Fatalf("wake with pre-suspend activation failed: %v", err)
	}
	if res.RuntimeBinding.ActorUid != "u1" || res.RuntimeBinding.ActivationId != "v9" {
		t.Fatalf("unexpected wake binding: %v", res.RuntimeBinding)
	}
}
