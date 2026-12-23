package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func example(t *testing.T) *server {
	t.Helper()
	s, err := loadServer("")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestVerifyCaller(t *testing.T) {
	s := example(t)
	for _, token := range []string{"", "unknown", "expired", "revoked"} {
		if _, err := s.VerifyCaller(t.Context(), &meshv1.VerifyCallerRequest{Credential: token}); status.Code(err) != codes.Unauthenticated {
			t.Errorf("credential %q: %v", token, err)
		}
	}
	v, err := s.VerifyCaller(t.Context(), &meshv1.VerifyCallerRequest{Credential: "valid"})
	if err != nil {
		t.Fatal(err)
	}
	p := v.Principal
	if p.TenantId != "t1" || p.ActorId != "a1" || p.Zone != "coder" || len(p.Groups) != 1 || p.Groups[0] != "eng" ||
		len(p.AttestedTopics) != 1 || p.AttestedTopics[0].Source != meshv1.Topic_ATTESTED ||
		p.AttestedTopics[0].Kind != "role" || p.AttestedTopics[0].Key != "coder" ||
		!p.ExpiresAt.AsTime().After(time.Now()) || p.RuntimeBinding.RuntimeRef != "ref-a1" || v.GetSessionEpoch() != 1 {
		t.Fatalf("unexpected principal or epoch: %v", v)
	}
}

func TestCredentialFixture(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fixture.json")
	data := `{"tokens":{
        "human":{"tenant_id":"org","actor_id":"h","zone":"people","expires_in_seconds":30},
        "expired":{"tenant_id":"org","actor_id":"h","zone":"people","expires_in_seconds":30,"expires_at_unix":0},
        "new":{"tenant_id":"org","actor_id":"job","zone":"jobs","actor_uid":"job-uid","expires_in_seconds":60}
    }}`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := loadServer(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if _, err := s.VerifyCaller(ctx, &meshv1.VerifyCallerRequest{Credential: "expired"}); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("absolute expiry must override relative expiry: %v", err)
	}
	human, err := s.VerifyCaller(ctx, &meshv1.VerifyCallerRequest{Credential: "human"})
	if err != nil || human.Principal.RuntimeBinding != nil || human.SessionEpoch == nil || *human.SessionEpoch != 0 {
		t.Fatalf("unbound caller: %v, %v", human, err)
	}
	first, err := s.EnsureActor(ctx, &meshv1.EnsureActorRequest{TenantId: "org", ActorId: "job"})
	if err != nil || first.RuntimeBinding.ActorUid != "job-uid" || first.RuntimeBinding.ActivationId == "" || first.RuntimeBinding.RuntimeRef == "" {
		t.Fatalf("initial provision: %v, %v", first, err)
	}
}

func TestTenantAndActivationFences(t *testing.T) {
	s := example(t)
	ctx := t.Context()
	check := func(method string, err error) {
		t.Helper()
		if status.Code(err) != codes.NotFound {
			t.Errorf("%s: want NotFound, got %v", method, err)
		}
	}
	for _, q := range []struct{ tenant, uid, id string }{
		{"other", "uid-a1", "act-1"}, {"t1", "missing", "act-1"}, {"t1", "uid-a1", "stale"},
	} {
		_, err := s.ResolveEndpoint(ctx, &meshv1.ResolveEndpointRequest{TenantId: q.tenant, ActorUid: q.uid, ActivationId: q.id})
		check("ResolveEndpoint", err)
		_, err = s.Wake(ctx, &meshv1.WakeRequest{TenantId: q.tenant, ActorUid: q.uid, ActivationId: q.id})
		check("Wake", err)
		_, err = s.Suspend(ctx, &meshv1.SuspendRequest{TenantId: q.tenant, ActorUid: q.uid, ActivationId: q.id})
		check("Suspend", err)
	}
	for _, q := range []struct{ tenant, id string }{{"other", "r1"}, {"t1", "missing"}} {
		_, err := s.LookupRoute(ctx, &meshv1.LookupRouteRequest{TenantId: q.tenant, RouteId: q.id})
		check("LookupRoute", err)
	}
	_, err := s.EnsureActor(ctx, &meshv1.EnsureActorRequest{TenantId: "other", ActorId: "a1"})
	check("EnsureActor", err)
}

func TestResumeActor(t *testing.T) {
	s := example(t)
	ctx := t.Context()
	suspend := &meshv1.SuspendRequest{TenantId: "t1", ActorUid: "uid-a1", ActivationId: "act-1"}
	if _, err := s.Suspend(ctx, suspend); err != nil {
		t.Fatal(err)
	}
	resolve := &meshv1.ResolveEndpointRequest{TenantId: "t1", ActorUid: "uid-a1", ActivationId: "act-1"}
	if ep, err := s.ResolveEndpoint(ctx, resolve); err != nil || !ep.Parked || ep.UpstreamUri != "http://127.0.0.1:9001" {
		t.Fatalf("parked endpoint: %v, %v", ep, err)
	}
	route := &meshv1.LookupRouteRequest{TenantId: "t1", RouteId: "r1"}
	r, err := s.LookupRoute(ctx, route)
	if err != nil || r.ActorUid != "uid-a1" || r.Zone != "coder" || r.Endpoint != "http://127.0.0.1:9001" {
		t.Fatalf("parked route: %v, %v", r, err)
	}
	ensured, err := s.EnsureActor(ctx, &meshv1.EnsureActorRequest{TenantId: "t1", ActorId: "uid-a1"})
	if err != nil {
		t.Fatal(err)
	}
	b := ensured.RuntimeBinding
	if b.ActorUid != r.ActorUid || b.ActivationId == "" || b.ActivationId == suspend.ActivationId {
		t.Fatal(b)
	}
	if _, err := s.Suspend(ctx, suspend); status.Code(err) != codes.NotFound {
		t.Fatalf("stale suspend: %v", err)
	}
	if _, err := s.ResolveEndpoint(ctx, resolve); status.Code(err) != codes.NotFound {
		t.Fatalf("stale resolution: %v", err)
	}
	resolve.ActivationId = ""
	if ep, err := s.ResolveEndpoint(ctx, resolve); err != nil || ep.Parked || ep.RuntimeBinding.ActivationId != b.ActivationId {
		t.Fatalf("current endpoint: %v, %v", ep, err)
	}
	v, err := s.VerifyCaller(ctx, &meshv1.VerifyCallerRequest{Credential: "valid"})
	if err != nil || v.GetSessionEpoch() != 2 || v.Principal.RuntimeBinding.ActivationId != b.ActivationId {
		t.Fatalf("current caller: %v, %v", v, err)
	}
	if current, err := s.LookupRoute(ctx, route); err != nil || current.ActorUid != r.ActorUid || current.RouteEpoch != r.RouteEpoch {
		t.Fatalf("restored route: %v, %v", current, err)
	}
}

func TestSingleFlight(t *testing.T) {
	for _, mode := range []string{"wake", "ensure", "mixed"} {
		t.Run(mode, func(t *testing.T) {
			s := example(t)
			ctx := t.Context()
			if _, err := s.Suspend(ctx, &meshv1.SuspendRequest{TenantId: "t1", ActorUid: "uid-a1", ActivationId: "act-1"}); err != nil {
				t.Fatal(err)
			}
			start := make(chan struct{})
			var wg sync.WaitGroup
			var ids [50]string
			for i := range ids {
				wg.Go(func() {
					<-start
					if mode == "wake" || (mode == "mixed" && i%2 == 0) {
						w, err := s.Wake(ctx, &meshv1.WakeRequest{TenantId: "t1", ActorUid: "uid-a1", ActivationId: "act-1"})
						if err != nil {
							t.Error(err)
							return
						}
						ids[i] = w.RuntimeBinding.ActivationId
					} else {
						e, err := s.EnsureActor(ctx, &meshv1.EnsureActorRequest{TenantId: "t1", ActorId: "a1"})
						if err != nil {
							t.Error(err)
							return
						}
						ids[i] = e.RuntimeBinding.ActivationId
					}
				})
			}
			close(start)
			wg.Wait()
			for _, id := range ids {
				if id == "" || id == "act-1" || id != ids[0] {
					t.Fatalf("inconsistent activations: %v", ids)
				}
			}
			if n := s.byUID[key{"t1", "uid-a1"}].resumes; n != 1 {
				t.Fatalf("resumes: %d", n)
			}
		})
	}
}

func TestWakeRetryCannotResumeLaterSuspension(t *testing.T) {
	s := example(t)
	ctx := t.Context()
	stop := &meshv1.SuspendRequest{TenantId: "t1", ActorUid: "uid-a1", ActivationId: "act-1"}
	wake := &meshv1.WakeRequest{TenantId: stop.TenantId, ActorUid: stop.ActorUid, ActivationId: stop.ActivationId}
	if _, err := s.Suspend(ctx, stop); err != nil {
		t.Fatal(err)
	}
	w, err := s.Wake(ctx, wake)
	if err != nil {
		t.Fatal(err)
	}
	stop.ActivationId = w.RuntimeBinding.ActivationId
	if _, err := s.Suspend(ctx, stop); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Wake(ctx, wake); status.Code(err) != codes.NotFound {
		t.Fatalf("late wake should be fenced: %v", err)
	}
	if a := s.byUID[key{stop.TenantId, stop.ActorUid}]; !a.parked || a.resumes != 1 {
		t.Fatal("late retry resumed a different activation")
	}
}

func TestCallerAuth(t *testing.T) {
	public := &net.TCPAddr{IP: net.IPv6unspecified}
	if _, err := callerAuth(public, "", false, false); err == nil {
		t.Fatal("accepted unauthenticated wildcard listener")
	}
	for _, addr := range []*net.TCPAddr{{IP: net.IPv6loopback}, {IP: net.IPv4(127, 0, 0, 1)}, public} {
		for _, dev := range []bool{false, true} {
			if _, err := callerAuth(addr, "", true, dev); err == nil {
				t.Fatalf("unauthenticated live backend on %v (dev=%v)", addr, dev)
			}
		}
		if auth, err := callerAuth(addr, "", false, addr == public); err != nil || auth != nil {
			t.Fatalf("local fixture: %v", err)
		}
	}
	auth, err := callerAuth(public, "secret", true, false)
	if err != nil {
		t.Fatal(err)
	}
	next := func(context.Context, any) (any, error) { return "ok", nil }
	for _, values := range [][]string{nil, {"secret"}, {"Bearer wrong"}, {"Bearer secret", "Bearer secret"}} {
		ctx := metadata.NewIncomingContext(t.Context(), metadata.MD{"authorization": values})
		if _, err := auth(ctx, nil, nil, next); status.Code(err) != codes.Unauthenticated {
			t.Errorf("accepted invalid metadata: %v", err)
		}
	}
	ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("authorization", "Bearer secret"))
	if got, err := auth(ctx, nil, nil, next); err != nil || got != "ok" {
		t.Fatal(got, err)
	}
}

func TestDialMeterRequiresValidTLSCA(t *testing.T) {
	badCA := filepath.Join(t.TempDir(), "bad.pem")
	if err := os.WriteFile(badCA, []byte("not-a-cert"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := dialMeter("meter.example:4317", badCA, "meter.example"); err == nil {
		t.Fatal("accepted invalid CA bundle")
	}
	if _, err := dialMeter("meter.example:4317", filepath.Join(t.TempDir(), "missing.pem"), "meter.example"); err == nil {
		t.Fatal("accepted missing CA file")
	}
	conn, err := dialMeter("meter.example:4317", "", "meter.example")
	if err != nil {
		t.Fatalf("expected TLS client creation to succeed: %v", err)
	}
	_ = conn.Close()
}
