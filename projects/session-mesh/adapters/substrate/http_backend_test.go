package main

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

func liveBackend(t *testing.T, handler http.HandlerFunc) *httpBackend {
	t.Helper()
	t.Setenv("TEST_TOKEN", "api-secret")
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer api-secret" {
			t.Error("missing API bearer")
		}
		handler(w, r)
	}))
	t.Cleanup(s.Close)
	b, err := newHTTPBackend(s.URL+"/", s.URL+"/router/", "team", "TEST_TOKEN", "")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestHTTPRuntime(t *testing.T) {
	var suspended atomic.Int32
	b := liveBackend(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/auth/verify":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			switch body["credential"] {
			case "ok":
				fmt.Fprintf(w, `{"tenant_id":"team","actor_id":"agent","atespace":"batch","groups":["ops"],"attested_topics":[{"kind":"role","key":"worker"}],"actor_uid":"u","actor_activation_uid":"run","runtime_ref":"ref","expires_at":%q,"session_epoch":4}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
			case "expired":
				fmt.Fprint(w, `{"tenant_id":"team","actor_uid":"u","atespace":"batch","expires_at":1}`)
			case "foreign":
				fmt.Fprintf(w, `{"tenant_id":"other","actor_uid":"u","atespace":"batch","expires_at":%d}`, time.Now().Unix()+3600)
			case "denied":
				w.WriteHeader(403)
			default:
				http.Error(w, "api-secret", 401)
			}
		case "GET /v1/actors/u":
			fmt.Fprint(w, `{"tenant_id":"team","actor_uid":"u","actor_activation_uid":"run","runtime_ref":"ref"}`)
		case "GET /v1/actors/foreign":
			fmt.Fprint(w, `{"tenant_id":"other","actor_uid":"foreign","actor_activation_uid":"run"}`)
		case "GET /v1/routes/r":
			fmt.Fprint(w, `{"tenant_id":"team","route_id":"r","actor_uid":"u","atespace":"batch","endpoint":"web","route_epoch":7,"allow_groups":["ops"],"allow_principals":["agent"]}`)
		case "GET /v1/routes/foreign":
			fmt.Fprint(w, `{"tenant_id":"other","actor_uid":"u"}`)
		case "POST /v1/actors/u/suspend":
			var body map[string]string
			if json.NewDecoder(r.Body).Decode(&body) != nil || body["actor_activation_uid"] != "run" || body["tenant_id"] != "team" {
				t.Error("missing suspension fence")
			}
			suspended.Add(1)
			w.WriteHeader(204)
		case "POST /v1/actors/u/resume":
			w.WriteHeader(409)
		case "POST /v1/actors/ensure":
			fmt.Fprint(w, `{"tenant_id":"team","actor_uid":"different","actor_activation_uid":"run"}`)
		case "GET /v1/routes/missing", "GET /v1/actors/missing":
			w.WriteHeader(404)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(500)
		}
	})
	ctx := t.Context()
	for _, c := range []string{"", "unknown", "denied", "expired", "foreign"} {
		_, err := b.VerifyCaller(ctx, &meshv1.VerifyCallerRequest{Credential: c})
		if status.Code(err) != codes.Unauthenticated || strings.Contains(err.Error(), "api-secret") {
			t.Errorf("credential %q: %v", c, err)
		}
	}
	v, err := b.VerifyCaller(ctx, &meshv1.VerifyCallerRequest{Credential: "ok"})
	if err != nil {
		t.Fatal(err)
	}
	p := v.Principal
	if p.TenantId != "team" || p.ActorId != "agent" || p.Zone != "batch" || p.RuntimeBinding.ActorUid != "u" || p.RuntimeBinding.ActivationId != "run" || p.RuntimeBinding.RuntimeRef != "ref" ||
		v.GetSessionEpoch() != 4 || !p.ExpiresAt.AsTime().After(time.Now()) || len(p.Groups) != 1 || p.Groups[0] != "ops" || len(p.AttestedTopics) != 1 || p.AttestedTopics[0].Source != meshv1.Topic_ATTESTED || p.AttestedTopics[0].Key != "worker" {
		t.Fatal(v)
	}
	route, err := b.LookupRoute(ctx, &meshv1.LookupRouteRequest{TenantId: "team", RouteId: "r"})
	if err != nil || route.ActorUid != "u" || route.Zone != "batch" || route.Endpoint != "web" || route.RouteEpoch != 7 || route.AllowGroups[0] != "ops" || route.AllowPrincipals[0] != "agent" {
		t.Fatal(route, err)
	}
	ep, err := b.ResolveEndpoint(ctx, &meshv1.ResolveEndpointRequest{TenantId: "team", ActorUid: "u", ActivationId: "run", Endpoint: route.Endpoint})
	if err != nil || ep.Parked || ep.UpstreamUri != b.router+"/actors/u/web" || ep.RuntimeBinding.ActivationId != "run" {
		t.Fatal(ep, err)
	}
	check := func(err error) {
		t.Helper()
		if status.Code(err) != codes.NotFound {
			t.Errorf("expected NotFound: %v", err)
		}
	}
	for _, q := range []struct{ tenant, id string }{{"other", "u"}, {"team", "foreign"}, {"team", "missing"}, {"team", ".."}} {
		_, err := b.ResolveEndpoint(ctx, &meshv1.ResolveEndpointRequest{TenantId: q.tenant, ActorUid: q.id})
		check(err)
		_, err = b.LookupRoute(ctx, &meshv1.LookupRouteRequest{TenantId: q.tenant, RouteId: q.id})
		check(err)
	}
	_, err = b.ResolveEndpoint(ctx, &meshv1.ResolveEndpointRequest{TenantId: "team", ActorUid: "u", ActivationId: "old"})
	check(err)
	for _, q := range []struct{ tenant, id string }{{"other", "run"}, {"team", "old"}, {"team", ""}} {
		_, err = b.Suspend(ctx, &meshv1.SuspendRequest{TenantId: q.tenant, ActorUid: "u", ActivationId: q.id})
		check(err)
		_, err = b.Wake(ctx, &meshv1.WakeRequest{TenantId: q.tenant, ActorUid: "u", ActivationId: q.id})
		check(err)
	}
	for _, tenant := range []string{"team", "other"} {
		_, err = b.EnsureActor(ctx, &meshv1.EnsureActorRequest{TenantId: tenant, ActorId: "u"})
		check(err)
	}
	_, err = b.Suspend(ctx, &meshv1.SuspendRequest{TenantId: "team", ActorUid: "u", ActivationId: "run"})
	if err != nil || suspended.Load() != 1 {
		t.Fatal(err, suspended.Load())
	}
}

// Hold the backend response until all RPCs are waiting on the shared result.
// A fixed sleep would let slow test machines issue a second request.
type joinedContext struct {
	context.Context
	once   sync.Once
	joined *sync.WaitGroup
}

func (c *joinedContext) Done() <-chan struct{} {
	c.once.Do(c.joined.Done)
	return c.Context.Done()
}

func TestHTTPActivationSingleFlight(t *testing.T) {
	for _, mode := range []string{"wake", "ensure"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			var joined, done sync.WaitGroup
			joined.Add(20)
			b := liveBackend(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var body map[string]string
				if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil || body["tenant_id"] != "team" || body["actor_uid"] != "u" {
					t.Error("invalid activation request")
				}
				if mode == "wake" && (r.URL.Path != "/v1/actors/u/resume" || body["actor_activation_uid"] != "old") {
					t.Error("missing resume fence")
				}
				if mode == "ensure" && (r.URL.Path != "/v1/actors/ensure" || body["request_id"] != "req") {
					t.Error("invalid ensure")
				}
				joined.Wait()
				fmt.Fprint(w, `{"tenant_id":"team","actor_uid":"u","actor_activation_uid":"new","runtime_ref":"ref"}`)
			})
			for range 20 {
				done.Go(func() {
					ctx := &joinedContext{Context: t.Context(), joined: &joined}
					var binding *meshv1.RuntimeBinding
					var err error
					if mode == "wake" {
						var w *meshv1.WakeResponse
						w, err = b.Wake(ctx, &meshv1.WakeRequest{TenantId: "team", ActorUid: "u", ActivationId: "old"})
						binding = w.GetRuntimeBinding()
					} else {
						var e *meshv1.EnsureActorResponse
						e, err = b.EnsureActor(ctx, &meshv1.EnsureActorRequest{TenantId: "team", ActorId: "u", RequestId: "req"})
						binding = e.GetRuntimeBinding()
					}
					if err != nil || binding.GetActorUid() != "u" || binding.GetActivationId() != "new" || binding.GetRuntimeRef() != "ref" {
						t.Error(binding, err)
					}
				})
			}
			done.Wait()
			if calls.Load() != 1 {
				t.Fatalf("got %d requests", calls.Load())
			}
		})
	}
}

type loopbackMeter struct {
	meshv1.UnimplementedMeterServiceServer
	batches chan *meshv1.EmitUsageRequest
}

func (m *loopbackMeter) EmitUsage(_ context.Context, req *meshv1.EmitUsageRequest) (*meshv1.EmitUsageResponse, error) {
	m.batches <- req
	return &meshv1.EmitUsageResponse{}, nil
}

func TestEmitComputeSamples(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	defer srv.Stop()
	m := &loopbackMeter{batches: make(chan *meshv1.EmitUsageRequest, 2)}
	meshv1.RegisterMeterServiceServer(srv, m)
	go srv.Serve(ln)
	conn, err := grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	client := meshv1.NewMeterServiceClient(conn)
	b := &httpBackend{tenant: "team"}
	s := ComputeSample{ActorUID: "a", ActivationID: "run", SessionID: "s", TraceID: "tr", Subjects: []*meshv1.Subject{{Kind: "tenant", Id: "team"}, {Kind: "user", Id: "opaque"}}, WallSec: 1, CPUMs: 2, MemoryMiBSec: 3, SnapshotMiB: 4, EgressBytes: 5, PoolClass: "small"}
	next := s
	next.CPUMs++
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, batch := range [][]ComputeSample{{s, next}, {next, s}} {
		if err := b.EmitComputeSamples(ctx, client, batch); err != nil {
			t.Fatal(err)
		}
	}
	first, second := (<-m.batches).UsageEvents, (<-m.batches).UsageEvents
	if len(first) != 2 || len(second) != 2 || first[0].UsageEventId == "" || first[0].UsageEventId == first[1].UsageEventId || first[0].UsageEventId != second[1].UsageEventId || first[1].UsageEventId != second[0].UsageEventId {
		t.Fatal(first, second)
	}
	e := first[0]
	u := e.GetInfra()
	if e.ActorUid != "a" || e.ActivationId != "run" || e.SessionId != "s" || e.TraceId != "tr" || len(e.Subjects) != 2 || e.Subjects[1].Id != "opaque" || u == nil || u.WallSec != 1 || u.CpuMs != 2 || u.MemoryMibSec != 3 || u.SnapshotMib != 4 || u.EgressBytes != 5 || u.PoolClass != "small" {
		t.Fatal(e)
	}
	input := strings.NewReader(`{"actor_uid":"a","activation_id":"run","session_id":"s","trace_id":"tr",
		"subjects":[{"kind":"tenant","id":"team"},{"kind":"user","id":"opaque"}],
		"wall_sec":1,"cpu_ms":2,"memory_mib_sec":3,"snapshot_mib":4,"egress_bytes":5,"pool_class":"small"}`)
	if err := b.streamComputeSamples(ctx, input, client); err != nil {
		t.Fatal(err)
	}
	if got := (<-m.batches).UsageEvents[0].UsageEventId; got != e.UsageEventId {
		t.Fatalf("stream replay changed sample ID to %q", got)
	}
	if err := b.streamComputeSamples(ctx, strings.NewReader("{"), client); status.Code(err) != codes.InvalidArgument {
		t.Fatal(err)
	}
	s.Subjects[0].Id = "foreign"
	if err := b.EmitComputeSamples(ctx, client, []ComputeSample{s}); status.Code(err) != codes.InvalidArgument {
		t.Fatal(err)
	}
}

func TestHTTPConfiguration(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("unexpected authorization header")
		}
		fmt.Fprintf(w, `{"tenant_id":"team","atespace":"jobs","actor_uid":"a","actor_activation_uid":"run","expires_at":%d}`, time.Now().Unix()+60)
	}))
	defer s.Close()
	t.Setenv("EMPTY_TOKEN", "")
	for _, c := range []struct{ api, router, tenant, env string }{
		{"", s.URL, "team", ""}, {s.URL, "", "team", ""}, {s.URL, s.URL, "", ""}, {s.URL, s.URL, "team", "EMPTY_TOKEN"},
	} {
		if _, err := newHTTPBackend(c.api, c.router, c.tenant, c.env, ""); err == nil {
			t.Error("accepted incomplete API configuration")
		}
	}
	b, err := newHTTPBackend(s.URL, s.URL, "team", "", "")
	if err != nil {
		t.Fatal(err)
	}
	v, err := b.VerifyCaller(t.Context(), &meshv1.VerifyCallerRequest{Credential: "valid"})
	if err != nil || v.Principal.ActorId != "a" || v.Principal.RuntimeBinding.RuntimeRef != "a" {
		t.Fatal(v, err)
	}
}

func TestHTTPAPICA(t *testing.T) {
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"tenant_id":"team","actor_uid":"u","actor_activation_uid":"run"}`)
	}))
	s.Config.ErrorLog = log.New(io.Discard, "", 0) // The rejected handshake is expected.
	s.StartTLS()
	defer s.Close()
	dir := t.TempDir()
	ca, invalid := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "invalid.pem")
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw})
	for path, data := range map[string][]byte{ca: cert, invalid: []byte("not a certificate")} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for path, want := range map[string]codes.Code{ca: codes.OK, "": codes.Unavailable} {
		b, err := newHTTPBackend(s.URL, s.URL, "team", "", path)
		if err != nil {
			t.Fatal(err)
		}
		_, err = b.ResolveEndpoint(t.Context(), &meshv1.ResolveEndpointRequest{TenantId: "team", ActorUid: "u"})
		if status.Code(err) != want {
			t.Errorf("CA %q: got %v, want %v", path, err, want)
		}
	}
	for _, path := range []string{invalid, filepath.Join(dir, "missing.pem")} {
		if _, err := newHTTPBackend(s.URL, s.URL, "team", "", path); err == nil {
			t.Errorf("accepted the CA file %s", filepath.Base(path))
		}
	}
}
