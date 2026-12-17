package ate

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// fakeControl implements the raw substrate.ateapi.v1.Control gRPC handlers.
type fakeControl struct {
	mu sync.Mutex

	createActor             func(ctx context.Context, req []byte) ([]byte, error)
	createActorEgressPolicy func(ctx context.Context, req []byte) ([]byte, error)
	resumeActor             func(ctx context.Context, req []byte) ([]byte, error)
	deleteActor             func(ctx context.Context, req []byte) ([]byte, error)
	getActor                func(ctx context.Context, req []byte) ([]byte, error)
	listActors              func(ctx context.Context, req []byte) ([]byte, error)
	suspendActor            func(ctx context.Context, req []byte) ([]byte, error)
	revertActor             func(ctx context.Context, req []byte) ([]byte, error)
	getActorEgressPolicy    func(ctx context.Context, req []byte) ([]byte, error)

	seenMD []metadata.MD
}

func (f *fakeControl) recordMD(ctx context.Context) {
	md, _ := metadata.FromIncomingContext(ctx)
	f.mu.Lock()
	f.seenMD = append(f.seenMD, md.Copy())
	f.mu.Unlock()
}

func (f *fakeControl) lastMD() metadata.MD {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.seenMD) == 0 {
		return nil
	}
	return f.seenMD[len(f.seenMD)-1]
}

func (f *fakeControl) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.seenMD)
}

type rawControlServer interface{}

func registerFakeControl(srv *grpc.Server, f *fakeControl) {
	wrap := func(fn func() func(context.Context, []byte) ([]byte, error)) grpc.MethodHandler {
		return func(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
			var req RawMessage
			if err := dec(&req); err != nil {
				return nil, err
			}
			f.recordMD(ctx)
			h := fn()
			if h == nil {
				return nil, status.Error(codes.Unimplemented, "handler not configured")
			}
			out, err := h(ctx, req)
			if err != nil {
				return nil, err
			}
			resp := RawMessage(out)
			return &resp, nil
		}
	}

	srv.RegisterService(&grpc.ServiceDesc{
		ServiceName: "substrate.ateapi.v1.Control",
		HandlerType: (*rawControlServer)(nil),
		Methods: []grpc.MethodDesc{
			{MethodName: "CreateActor", Handler: wrap(func() func(context.Context, []byte) ([]byte, error) { return f.createActor })},
			{MethodName: "CreateActorEgressPolicy", Handler: wrap(func() func(context.Context, []byte) ([]byte, error) { return f.createActorEgressPolicy })},
			{MethodName: "ResumeActor", Handler: wrap(func() func(context.Context, []byte) ([]byte, error) { return f.resumeActor })},
			{MethodName: "DeleteActor", Handler: wrap(func() func(context.Context, []byte) ([]byte, error) { return f.deleteActor })},
			{MethodName: "GetActor", Handler: wrap(func() func(context.Context, []byte) ([]byte, error) { return f.getActor })},
			{MethodName: "ListActors", Handler: wrap(func() func(context.Context, []byte) ([]byte, error) { return f.listActors })},
			{MethodName: "SuspendActor", Handler: wrap(func() func(context.Context, []byte) ([]byte, error) { return f.suspendActor })},
			{MethodName: "RevertActor", Handler: wrap(func() func(context.Context, []byte) ([]byte, error) { return f.revertActor })},
			{MethodName: "GetActorEgressPolicy", Handler: wrap(func() func(context.Context, []byte) ([]byte, error) { return f.getActorEgressPolicy })},
		},
	}, f)
}

func startPlaintextServer(t *testing.T, f *fakeControl) (*Client, func()) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(grpc.ForceServerCodecV2(RawCodec()))
	registerFakeControl(srv, f)
	go func() { _ = srv.Serve(lis) }()

	conn, err := grpc.NewClient(
		"passthrough:///"+lis.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		srv.Stop()
		t.Fatal(err)
	}
	client := NewClient(conn)
	cleanup := func() {
		_ = client.Close()
		_ = conn.Close()
		srv.Stop()
	}
	t.Cleanup(cleanup)
	return client, cleanup
}

// Wire builders for test fixtures.

func buildMetadata(atespace, name, uid string, version int64) []byte {
	var b []byte
	if atespace != "" {
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendString(b, atespace)
	}
	if name != "" {
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		b = protowire.AppendString(b, name)
	}
	if uid != "" {
		b = protowire.AppendTag(b, 3, protowire.BytesType)
		b = protowire.AppendString(b, uid)
	}
	if version != 0 {
		b = protowire.AppendTag(b, 4, protowire.VarintType)
		b = protowire.AppendVarint(b, uint64(version))
	}
	return b
}

type actorFixture struct {
	atespace        string
	name            string
	uid             string
	version         int64
	state           uint64
	workerNamespace string
	workerPool      string
	workerPod       string
	workerNode      string
	assignedNode    string
	crashMessage    string
	snapshots       int
}

func buildActor(af actorFixture) []byte {
	var b []byte
	meta := buildMetadata(af.atespace, af.name, af.uid, af.version)
	if len(meta) > 0 {
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendBytes(b, meta)
	}
	// actor_template = 2
	tpl := encodeObjectRef(af.atespace, "tpl-default")
	b = protowire.AppendTag(b, 2, protowire.BytesType)
	b = protowire.AppendBytes(b, tpl)

	var st []byte
	if af.state != 0 {
		st = protowire.AppendTag(st, 1, protowire.VarintType)
		st = protowire.AppendVarint(st, af.state)
	}
	if af.workerNamespace != "" || af.workerPool != "" || af.workerPod != "" || af.workerNode != "" {
		var wa []byte
		if af.workerNamespace != "" {
			wa = protowire.AppendTag(wa, 1, protowire.BytesType)
			wa = protowire.AppendString(wa, af.workerNamespace)
		}
		if af.workerPool != "" {
			wa = protowire.AppendTag(wa, 2, protowire.BytesType)
			wa = protowire.AppendString(wa, af.workerPool)
		}
		if af.workerPod != "" {
			wa = protowire.AppendTag(wa, 3, protowire.BytesType)
			wa = protowire.AppendString(wa, af.workerPod)
		}
		if af.workerNode != "" {
			wa = protowire.AppendTag(wa, 7, protowire.BytesType)
			wa = protowire.AppendString(wa, af.workerNode)
		}
		st = protowire.AppendTag(st, 2, protowire.BytesType)
		st = protowire.AppendBytes(st, wa)
	}
	if af.crashMessage != "" {
		var cr []byte
		cr = protowire.AppendTag(cr, 1, protowire.BytesType)
		cr = protowire.AppendString(cr, af.crashMessage)
		st = protowire.AppendTag(st, 4, protowire.BytesType)
		st = protowire.AppendBytes(st, cr)
	}
	if af.assignedNode != "" {
		st = protowire.AppendTag(st, 5, protowire.BytesType)
		st = protowire.AppendString(st, af.assignedNode)
	}
	for i := 0; i < af.snapshots; i++ {
		var snap []byte
		snap = protowire.AppendTag(snap, 1, protowire.BytesType)
		snap = protowire.AppendString(snap, "snap")
		st = protowire.AppendTag(st, 6, protowire.BytesType)
		st = protowire.AppendBytes(st, snap)
	}
	if len(st) > 0 {
		b = protowire.AppendTag(b, 5, protowire.BytesType)
		b = protowire.AppendBytes(b, st)
	}
	return b
}

func wrapActorResponse(actorBytes []byte) []byte {
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.BytesType)
	return protowire.AppendBytes(b, actorBytes)
}

func decodeTestObjectRef(t *testing.T, b []byte) (atespace, name string) {
	t.Helper()
	err := walk(b, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
		if typ != protowire.BytesType {
			return nil
		}
		switch num {
		case 1:
			atespace = string(v)
		case 2:
			name = string(v)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("decode ObjectRef: %v", err)
	}
	return atespace, name
}

func TestGetActor(t *testing.T) {
	var gotSpace, gotName string
	fake := &fakeControl{
		getActor: func(_ context.Context, req []byte) ([]byte, error) {
			refBytes, err := firstBytesField(req, 1)
			if err != nil {
				return nil, err
			}
			gotSpace, gotName = decodeTestObjectRef(t, refBytes)
			return buildActor(actorFixture{
				atespace:        "discord-explorer",
				name:            "session-abc",
				uid:             "uid-123",
				version:         7,
				state:           actorStateRunning,
				workerNamespace: "ate-workers",
				workerPool:      "explorer-pool",
				workerPod:       "explorer-pool-0",
				workerNode:      "node-worker",
				assignedNode:    "node-assigned",
				crashMessage:    "",
				snapshots:       3,
			}), nil
		},
	}
	client, _ := startPlaintextServer(t, fake)

	info, err := client.GetActor(context.Background(), "discord-explorer", "session-abc")
	if err != nil {
		t.Fatalf("GetActor failed: %v", err)
	}
	if gotSpace != "discord-explorer" || gotName != "session-abc" {
		t.Fatalf("server received ref (%q, %q)", gotSpace, gotName)
	}
	want := &protocol.ActorInfo{
		Atespace:      "discord-explorer",
		Name:          "session-abc",
		UID:           "uid-123",
		State:         "RUNNING",
		AssignedNode:  "node-assigned",
		WorkerPool:    "explorer-pool",
		WorkerPod:     "explorer-pool-0",
		SnapshotCount: 3,
		Available:     true,
	}
	if !reflect.DeepEqual(info, want) {
		t.Fatalf("ActorInfo mismatch:\ngot:  %+v\nwant: %+v", info, want)
	}
}

func TestGetActorStatesAndWorkerNodeFallback(t *testing.T) {
	states := []struct {
		wire uint64
		want string
	}{
		{0, "UNSPECIFIED"},
		{1, "RESUMING"},
		{2, "RUNNING"},
		{3, "SUSPENDING"},
		{4, "SUSPENDED"},
		{5, "CRASHED"},
		{6, "DELETING"},
		{7, "REVERTING"},
		{42, "UNKNOWN(42)"},
	}

	for _, tc := range states {
		t.Run(tc.want, func(t *testing.T) {
			fake := &fakeControl{
				getActor: func(_ context.Context, _ []byte) ([]byte, error) {
					return buildActor(actorFixture{
						state:        tc.wire,
						workerNode:   "node-from-worker-assignment",
						crashMessage: "oom killed",
					}), nil
				},
			}
			client, _ := startPlaintextServer(t, fake)
			info, err := client.GetActor(context.Background(), "ns-a", "session-1")
			if err != nil {
				t.Fatalf("GetActor: %v", err)
			}
			if info.State != tc.want {
				t.Fatalf("State = %q, want %q", info.State, tc.want)
			}
			if info.AssignedNode != "node-from-worker-assignment" {
				t.Fatalf("AssignedNode = %q, want node-from-worker-assignment", info.AssignedNode)
			}
			if info.CrashMessage != "oom killed" {
				t.Fatalf("CrashMessage = %q, want oom killed", info.CrashMessage)
			}
			// Identity filled from request when omitted in response metadata.
			if info.Atespace != "ns-a" || info.Name != "session-1" {
				t.Fatalf("identity = (%q, %q), want (ns-a, session-1)", info.Atespace, info.Name)
			}
		})
	}
}

func TestSuspendActorModes(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mode     string
		wantWire uint64
		wantErr  bool
	}{
		{name: "async", mode: protocol.SuspendAsync, wantWire: suspendModeAsynchronous},
		{name: "sync", mode: protocol.SuspendSync, wantWire: suspendModeSynchronous},
		{name: "default_empty_is_async", mode: "", wantWire: suspendModeAsynchronous},
		{name: "invalid", mode: "bogus", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotSpace, gotName string
			var gotMode uint64
			fake := &fakeControl{
				suspendActor: func(_ context.Context, req []byte) ([]byte, error) {
					err := walk(req, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
						if typ != protowire.BytesType {
							return nil
						}
						switch num {
						case 1:
							gotSpace, gotName = decodeTestObjectRef(t, v)
						case 2:
							return walk(v, func(fn protowire.Number, ft protowire.Type, _ []byte, n uint64) error {
								if fn == 1 && ft == protowire.VarintType {
									gotMode = n
								}
								return nil
							})
						}
						return nil
					})
					if err != nil {
						return nil, err
					}
					return wrapActorResponse(buildActor(actorFixture{
						atespace: "ns-s",
						name:     "session-s",
						state:    actorStateSuspended,
					})), nil
				},
			}
			client, _ := startPlaintextServer(t, fake)

			info, err := client.SuspendActor(context.Background(), "ns-s", "session-s", tc.mode)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("SuspendActor: %v", err)
			}
			if gotSpace != "ns-s" || gotName != "session-s" {
				t.Fatalf("ref = (%q, %q)", gotSpace, gotName)
			}
			if gotMode != tc.wantWire {
				t.Fatalf("wire mode = %d, want %d", gotMode, tc.wantWire)
			}
			if info.State != "SUSPENDED" || !info.Available {
				t.Fatalf("unexpected ActorInfo: %+v", info)
			}
		})
	}
}

func TestRevertActor(t *testing.T) {
	var gotSpace, gotName string
	fake := &fakeControl{
		revertActor: func(_ context.Context, req []byte) ([]byte, error) {
			refBytes, err := firstBytesField(req, 1)
			if err != nil {
				return nil, err
			}
			gotSpace, gotName = decodeTestObjectRef(t, refBytes)
			return wrapActorResponse(buildActor(actorFixture{
				atespace:     "ns-r",
				name:         "session-r",
				state:        actorStateReverting,
				assignedNode: "worker-b",
				snapshots:    2,
			})), nil
		},
	}
	client, _ := startPlaintextServer(t, fake)

	info, err := client.RevertActor(context.Background(), "ns-r", "session-r")
	if err != nil {
		t.Fatalf("RevertActor: %v", err)
	}
	if gotSpace != "ns-r" || gotName != "session-r" {
		t.Fatalf("ref = (%q, %q)", gotSpace, gotName)
	}
	if info.State != "REVERTING" || info.AssignedNode != "worker-b" || info.SnapshotCount != 2 || !info.Available {
		t.Fatalf("unexpected ActorInfo: %+v", info)
	}
}

func TestGetActorEgressPolicy(t *testing.T) {
	var gotSpace, gotName, gotPolicyName string

	buildRulePayload := func(hosts []string, packedPorts []int32, unpackedPorts []int32, allPorts bool, includeEffects bool, emptyEffects bool) []byte {
		var r []byte
		for _, h := range hosts {
			r = protowire.AppendTag(r, 1, protowire.BytesType)
			r = protowire.AppendString(r, h)
		}
		if len(packedPorts) > 0 || len(unpackedPorts) > 0 || allPorts {
			var p []byte
			if len(packedPorts) > 0 {
				var packed []byte
				for _, port := range packedPorts {
					packed = protowire.AppendVarint(packed, uint64(port))
				}
				p = protowire.AppendTag(p, 1, protowire.BytesType)
				p = protowire.AppendBytes(p, packed)
			}
			for _, port := range unpackedPorts {
				p = protowire.AppendTag(p, 1, protowire.VarintType)
				p = protowire.AppendVarint(p, uint64(port))
			}
			if allPorts {
				p = protowire.AppendTag(p, 2, protowire.VarintType)
				p = protowire.AppendVarint(p, 1)
			}
			r = protowire.AppendTag(r, 2, protowire.BytesType)
			r = protowire.AppendBytes(r, p)
		}
		if includeEffects {
			var eff []byte
			if !emptyEffects {
				eff = protowire.AppendTag(eff, 1, protowire.BytesType)
				eff = protowire.AppendString(eff, "inject-header")
			}
			r = protowire.AppendTag(r, 3, protowire.BytesType)
			r = protowire.AppendBytes(r, eff)
		}
		return r
	}

	wrapRule := func(fieldNum protowire.Number, payload []byte) []byte {
		var er []byte
		er = protowire.AppendTag(er, fieldNum, protowire.BytesType)
		return protowire.AppendBytes(er, payload)
	}

	fake := &fakeControl{
		getActorEgressPolicy: func(_ context.Context, req []byte) ([]byte, error) {
			err := walk(req, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
				if typ != protowire.BytesType {
					return nil
				}
				switch num {
				case 1:
					gotSpace, gotName = decodeTestObjectRef(t, v)
				case 2:
					gotPolicyName = string(v)
				}
				return nil
			})
			if err != nil {
				return nil, err
			}

			var pol []byte
			pol = protowire.AppendTag(pol, 1, protowire.BytesType)
			pol = protowire.AppendBytes(pol, buildMetadata("ns-e", "default", "pol-uid", 1))

			// Rule 1: http with packed ports and non-empty effects.
			r1 := wrapRule(1, buildRulePayload([]string{"api.example.com", "*.cdn.example.com"}, []int32{80, 8080}, nil, false, true, false))
			pol = protowire.AppendTag(pol, 2, protowire.BytesType)
			pol = protowire.AppendBytes(pol, r1)

			// Rule 2: https with unpacked ports and zero-byte effects message (still present!).
			r2 := wrapRule(2, buildRulePayload([]string{"github.com"}, nil, []int32{443, 8443}, false, true, true))
			pol = protowire.AppendTag(pol, 2, protowire.BytesType)
			pol = protowire.AppendBytes(pol, r2)

			// Rule 3: tls_passthrough with all=true and no effects.
			r3 := wrapRule(3, buildRulePayload([]string{"git.internal.example"}, nil, nil, true, false, false))
			pol = protowire.AppendTag(pol, 2, protowire.BytesType)
			pol = protowire.AppendBytes(pol, r3)

			return pol, nil
		},
	}
	client, _ := startPlaintextServer(t, fake)

	pol, err := client.GetActorEgressPolicy(context.Background(), "ns-e", "session-e")
	if err != nil {
		t.Fatalf("GetActorEgressPolicy: %v", err)
	}
	if gotSpace != "ns-e" || gotName != "session-e" || gotPolicyName != "default" {
		t.Fatalf("server got (%q, %q, policy=%q)", gotSpace, gotName, gotPolicyName)
	}
	want := &protocol.EgressPolicyInfo{
		Name:      "default",
		Available: true,
		Rules: []protocol.EgressRuleInfo{
			{
				Protocol:   "http",
				Hostnames:  []string{"api.example.com", "*.cdn.example.com"},
				Ports:      []int32{80, 8080},
				HasEffects: true,
			},
			{
				Protocol:   "https",
				Hostnames:  []string{"github.com"},
				Ports:      []int32{443, 8443},
				HasEffects: true,
			},
			{
				Protocol:   "tls_passthrough",
				Hostnames:  []string{"git.internal.example"},
				AllPorts:   true,
				HasEffects: false,
			},
		},
	}
	if !reflect.DeepEqual(pol, want) {
		t.Fatalf("EgressPolicyInfo mismatch:\ngot:  %+v\nwant: %+v", pol, want)
	}
}

func TestErrorMappingAndScrubbing(t *testing.T) {
	cases := []struct {
		name     string
		grpcErr  error
		wantIs   error
		wantCode string
	}{
		{
			name:    "not_found",
			grpcErr: status.Error(codes.NotFound, "secret-actor-uid 198.51.100.15:443"),
			wantIs:  ErrNotFound,
		},
		{
			name:    "permission_denied",
			grpcErr: status.Error(codes.PermissionDenied, "secret-rbac-rule for user X"),
			wantIs:  ErrPermissionDenied,
		},
		{
			name:     "unauthenticated",
			grpcErr:  status.Error(codes.Unauthenticated, "secret-token-issuer"),
			wantIs:   ErrPermissionDenied,
			wantCode: "Unauthenticated",
		},
		{
			name:     "unavailable",
			grpcErr:  status.Error(codes.Unavailable, "secret-backend 198.51.100.99:443"),
			wantIs:   ErrUnavailable,
			wantCode: "Unavailable",
		},
		{
			name:     "deadline_exceeded",
			grpcErr:  status.Error(codes.DeadlineExceeded, "secret-timeout-detail"),
			wantIs:   ErrUnavailable,
			wantCode: "DeadlineExceeded",
		},
		{
			name:     "resource_exhausted",
			grpcErr:  status.Error(codes.ResourceExhausted, "secret-quota-detail"),
			wantIs:   ErrUnavailable,
			wantCode: "ResourceExhausted",
		},
		{
			name:     "internal_scrubbed",
			grpcErr:  status.Error(codes.Internal, "secret-sql-error"),
			wantCode: "Internal",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeControl{
				getActor: func(_ context.Context, _ []byte) ([]byte, error) {
					return nil, tc.grpcErr
				},
			}
			client, _ := startPlaintextServer(t, fake)
			_, err := client.GetActor(context.Background(), "ns", "actor")
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
				t.Fatalf("err = %v, want errors.Is(_, %v)", err, tc.wantIs)
			}
			if tc.wantCode != "" && !strings.Contains(err.Error(), tc.wantCode) {
				t.Fatalf("err = %q, want code %q", err.Error(), tc.wantCode)
			}
			if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "198.51.100.") {
				t.Fatalf("err leaked internal gRPC detail: %q", err.Error())
			}
		})
	}
}

// TLS test helpers.

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
}

func newTestCA(t testing.TB, cn string) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &testCA{
		cert: cert,
		key:  key,
		pem:  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
	}
}

func (ca *testCA) issueServerCert(t testing.TB, dnsName string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: dnsName},
		DNSNames:     []string{dnsName},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	return pair
}

func startTLSServer(t *testing.T, cert tls.Certificate, fake *fakeControl) (addr string, stop func()) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(
		grpc.Creds(credentials.NewServerTLSFromCert(&cert)),
		grpc.ForceServerCodecV2(RawCodec()),
	)
	registerFakeControl(srv, fake)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return lis.Addr().String(), srv.Stop
}

func TestDialTLSHeadersTokenAndServerVerification(t *testing.T) {
	ca := newTestCA(t, "ate-ca")
	otherCA := newTestCA(t, "other-ca")
	const serverName = "api.ate-system.svc"

	t.Run("trusted_sends_bearer_and_preview_header_and_rotates_token", func(t *testing.T) {
		fake := &fakeControl{
			getActor: func(_ context.Context, _ []byte) ([]byte, error) {
				return buildActor(actorFixture{atespace: "ns", name: "a", state: actorStateRunning}), nil
			},
		}
		addr, _ := startTLSServer(t, ca.issueServerCert(t, serverName), fake)

		dir := t.TempDir()
		caFile := filepath.Join(dir, "trust-bundle.pem")
		tokFile := filepath.Join(dir, "token")
		if err := os.WriteFile(caFile, ca.pem, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(tokFile, []byte("token-v1\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		client, err := Dial(DialConfig{
			Endpoint:   "passthrough:///" + addr,
			ServerName: serverName,
			CAFile:     caFile,
			TokenFile:  tokFile,
		})
		if err != nil {
			t.Fatalf("Dial: %v", err)
		}
		defer client.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		info, err := client.GetActor(ctx, "ns", "a")
		if err != nil {
			t.Fatalf("first GetActor: %v", err)
		}
		if info.State != "RUNNING" {
			t.Fatalf("State = %q", info.State)
		}
		md1 := fake.lastMD()
		if got := md1.Get("authorization"); !reflect.DeepEqual(got, []string{"Bearer token-v1"}) {
			t.Fatalf("authorization = %v, want [Bearer token-v1]", got)
		}
		if got := md1.Get("ate-preview-allowed"); !reflect.DeepEqual(got, []string{"true"}) {
			t.Fatalf("ate-preview-allowed = %v, want [true]", got)
		}

		// Rotate token on disk; next call must send the new token immediately.
		if err := os.WriteFile(tokFile, []byte("token-v2\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := client.GetActor(ctx, "ns", "a"); err != nil {
			t.Fatalf("second GetActor: %v", err)
		}
		md2 := fake.lastMD()
		if got := md2.Get("authorization"); !reflect.DeepEqual(got, []string{"Bearer token-v2"}) {
			t.Fatalf("rotated authorization = %v, want [Bearer token-v2]", got)
		}
	})

	for _, tc := range []struct {
		name   string
		signer *testCA
		dns    string
	}{
		{name: "untrusted_ca", signer: otherCA, dns: serverName},
		{name: "wrong_server_name", signer: ca, dns: "other-api.ate-system.svc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeControl{
				getActor: func(_ context.Context, _ []byte) ([]byte, error) {
					return buildActor(actorFixture{state: actorStateRunning}), nil
				},
			}
			addr, _ := startTLSServer(t, tc.signer.issueServerCert(t, tc.dns), fake)

			dir := t.TempDir()
			caFile := filepath.Join(dir, "trust-bundle.pem")
			tokFile := filepath.Join(dir, "token")
			_ = os.WriteFile(caFile, ca.pem, 0o600)
			_ = os.WriteFile(tokFile, []byte("secret-sa-token\n"), 0o600)

			client, err := Dial(DialConfig{
				Endpoint:   "passthrough:///" + addr,
				ServerName: serverName,
				CAFile:     caFile,
				TokenFile:  tokFile,
			})
			if err != nil {
				t.Fatalf("Dial: %v", err)
			}
			defer client.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
			defer cancel()
			_, err = client.GetActor(ctx, "ns", "a")
			if err == nil {
				t.Fatal("expected TLS verification error, got nil")
			}
			if !errors.Is(err, ErrUnavailable) {
				t.Fatalf("err = %v, want ErrUnavailable", err)
			}
			if fake.callCount() != 0 {
				t.Fatalf("bearer token reached unverified server (%d calls)", fake.callCount())
			}
		})
	}
}

func TestTLSCARotation(t *testing.T) {
	ca1 := newTestCA(t, "ca-v1")
	ca2 := newTestCA(t, "ca-v2")
	const serverName = "api.ate-system.svc"

	dir := t.TempDir()
	caFile := filepath.Join(dir, "trust-bundle.pem")
	if err := os.WriteFile(caFile, ca1.pem, 0o600); err != nil {
		t.Fatal(err)
	}

	// Start two TLS listeners: one signed by ca1, one signed by ca2.
	startEcho := func(cert tls.Certificate) string {
		lis, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{cert},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = lis.Close() })
		go func() {
			for {
				conn, err := lis.Accept()
				if err != nil {
					return
				}
				go func(c net.Conn) {
					defer c.Close()
					_ = c.(*tls.Conn).Handshake()
				}(conn)
			}
		}()
		return lis.Addr().String()
	}

	addr1 := startEcho(ca1.issueServerCert(t, serverName))
	addr2 := startEcho(ca2.issueServerCert(t, serverName))

	// Reuse a single tlsSource + tlsConfig across CA rotations.
	src := newTLSSource(caFile)
	cfg := src.tlsConfig(serverName)

	dialOnce := func(addr string) error {
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 2 * time.Second}, "tcp", addr, cfg.Clone())
		if err != nil {
			return err
		}
		return conn.Close()
	}

	// Initially ca1 is trusted and ca2 is rejected.
	if err := dialOnce(addr1); err != nil {
		t.Fatalf("handshake with ca1 server failed: %v", err)
	}
	if err := dialOnce(addr2); err == nil {
		t.Fatal("handshake with ca2 server unexpectedly succeeded before rotation")
	}

	// Rotate the trust bundle in place to ca2 and advance mtime.
	if err := os.WriteFile(caFile, ca2.pem, 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(caFile, future, future); err != nil {
		t.Fatal(err)
	}

	// Now ca2 must succeed and ca1 must be rejected without rebuilding tlsConfig.
	if err := dialOnce(addr2); err != nil {
		t.Fatalf("handshake with ca2 server failed after rotation: %v", err)
	}
	if err := dialOnce(addr1); err == nil {
		t.Fatal("handshake with ca1 server unexpectedly succeeded after rotation away from ca1")
	}
}

func TestBearerFileValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	b := bearerFile{path: path}
	if !b.RequireTransportSecurity() {
		t.Fatal("RequireTransportSecurity must be true")
	}
	if _, err := b.GetRequestMetadata(context.Background()); err == nil {
		t.Fatal("expected error for missing token file")
	}
	if err := os.WriteFile(path, []byte("  \n\t "), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.GetRequestMetadata(context.Background()); err == nil {
		t.Fatal("expected error for empty token file")
	}
	if err := os.WriteFile(path, []byte("tok-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	md, err := b.GetRequestMetadata(context.Background())
	if err != nil || md["authorization"] != "Bearer tok-1" {
		t.Fatalf("got (%v, %v)", md, err)
	}
}

func TestDialConfigValidation(t *testing.T) {
	base := DialConfig{
		Endpoint:   "dns:///api.ate-system.svc:443",
		ServerName: "api.ate-system.svc",
		CAFile:     "/tmp/ca.pem",
		TokenFile:  "/tmp/token",
	}
	for _, tc := range []struct {
		name   string
		mutate func(*DialConfig)
	}{
		{"missing_endpoint", func(c *DialConfig) { c.Endpoint = "" }},
		{"missing_server_name", func(c *DialConfig) { c.ServerName = "" }},
		{"missing_ca_file", func(c *DialConfig) { c.CAFile = "" }},
		{"missing_token_file", func(c *DialConfig) { c.TokenFile = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base
			tc.mutate(&cfg)
			if _, err := Dial(cfg); err == nil {
				t.Fatalf("Dial(%+v) expected error, got nil", cfg)
			}
		})
	}
}

func TestListActorsPagination(t *testing.T) {
	var seenTokens []string
	f := &fakeControl{
		listActors: func(_ context.Context, req []byte) ([]byte, error) {
			// Parse ListActorsRequest: atespace=1, options=2 { page_size=1, page_token=2 }.
			var atespace, pageToken string
			var pageSize uint64
			for len(req) > 0 {
				num, typ, n := protowire.ConsumeTag(req)
				if n < 0 {
					t.Fatalf("bad tag in ListActorsRequest")
				}
				req = req[n:]
				switch {
				case num == 1 && typ == protowire.BytesType:
					v, m := protowire.ConsumeString(req)
					atespace, req = v, req[m:]
				case num == 2 && typ == protowire.BytesType:
					optBytes, m := protowire.ConsumeBytes(req)
					req = req[m:]
					for len(optBytes) > 0 {
						onum, otyp, on := protowire.ConsumeTag(optBytes)
						optBytes = optBytes[on:]
						switch {
						case onum == 1 && otyp == protowire.VarintType:
							v, om := protowire.ConsumeVarint(optBytes)
							pageSize, optBytes = v, optBytes[om:]
						case onum == 2 && otyp == protowire.BytesType:
							v, om := protowire.ConsumeString(optBytes)
							pageToken, optBytes = v, optBytes[om:]
						default:
							om := protowire.ConsumeFieldValue(onum, otyp, optBytes)
							optBytes = optBytes[om:]
						}
					}
				default:
					m := protowire.ConsumeFieldValue(num, typ, req)
					req = req[m:]
				}
			}
			if atespace != "factory-r-homelab" {
				t.Errorf("atespace = %q, want factory-r-homelab", atespace)
			}
			if pageSize == 0 {
				t.Errorf("expected positive page_size, got 0")
			}
			seenTokens = append(seenTokens, pageToken)

			var resp []byte
			if pageToken == "" {
				a1 := buildActor(actorFixture{atespace: "factory-r-homelab", name: "session-a1", state: 2, assignedNode: "w1", snapshots: 1})
				resp = protowire.AppendTag(resp, 1, protowire.BytesType)
				resp = protowire.AppendBytes(resp, a1)
				resp = protowire.AppendTag(resp, 2, protowire.BytesType)
				resp = protowire.AppendString(resp, "page-2")
			} else if pageToken == "page-2" {
				a2 := buildActor(actorFixture{atespace: "factory-r-homelab", name: "session-a2", state: 5, crashMessage: "oom", snapshots: 3})
				resp = protowire.AppendTag(resp, 1, protowire.BytesType)
				resp = protowire.AppendBytes(resp, a2)
			}
			return resp, nil
		},
	}

	client, _ := startPlaintextServer(t, f)
	actors, err := client.ListActors(context.Background(), "factory-r-homelab")
	if err != nil {
		t.Fatalf("ListActors: %v", err)
	}
	if !reflect.DeepEqual(seenTokens, []string{"", "page-2"}) {
		t.Fatalf("seen page tokens = %v, want [\"\" \"page-2\"]", seenTokens)
	}
	if len(actors) != 2 {
		t.Fatalf("len(actors) = %d, want 2", len(actors))
	}
	if actors[0].Name != "session-a1" || actors[0].State != "RUNNING" || actors[0].AssignedNode != "w1" {
		t.Errorf("actors[0] = %+v", actors[0])
	}
	if actors[1].Name != "session-a2" || actors[1].State != "CRASHED" || actors[1].CrashMessage != "oom" || actors[1].SnapshotCount != 3 {
		t.Errorf("actors[1] = %+v", actors[1])
	}
}

func TestListResponseRejectsMalformedTail(t *testing.T) {
	for _, tc := range []struct {
		name string
		tail []byte
	}{
		{"partial tag", []byte{0x80}},
		{"partial varint", []byte{0x18, 0x80}},
		{"short fixed32", []byte{0x1d, 1, 2, 3}},
		{"short page token", []byte{0x12, 2, 'x'}},
		{"malformed nested metadata", []byte{0x0a, 3, 0x0a, 1, 0x80}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frame := wrapActorResponse(buildActor(actorFixture{name: "first"}))
			frame = protowire.AppendString(protowire.AppendTag(frame, 2, protowire.BytesType), "next")
			actors, token, err := decodeListActorsResponse(append(frame, tc.tail...), "space")
			if err == nil || actors != nil || token != "" {
				t.Fatalf("malformed response returned actors=%v token=%q err=%v", actors, token, err)
			}
		})
	}
}

func TestCallerDeadlinePreserved(t *testing.T) {
	for _, offset := range []time.Duration{-time.Hour, time.Hour} {
		t.Run(offset.String(), func(t *testing.T) {
			deadline := time.Now().Add(offset)
			parent, cancel := context.WithDeadline(context.Background(), deadline)
			defer cancel()
			ctx, finish := withDefaultTimeout(parent, defaultCallTimeout)
			defer finish()
			if got, ok := ctx.Deadline(); !ok || !got.Equal(deadline) || ctx.Err() != parent.Err() {
				t.Fatalf("deadline=%v err=%v, want %v and %v", got, ctx.Err(), deadline, parent.Err())
			}
			finish()
			if offset > 0 && parent.Err() != nil {
				t.Fatalf("RPC cleanup canceled caller: %v", parent.Err())
			}
		})
	}
}

func TestReconnectAfterInvalidTrustBundle(t *testing.T) {
	const name = "server.test"
	ca := newTestCA(t, "root")
	cert := ca.issueServerCert(t, name)
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	state := tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}}
	path := filepath.Join(t.TempDir(), "bundle.pem")
	verify := newTLSSource(path).tlsConfig(name).VerifyConnection
	baseTime := time.Now().Truncate(time.Second)
	for i, step := range []struct {
		name    string
		bundle  []byte
		wantErr bool
	}{
		{"initial handshake", ca.pem, false},
		{"invalid projection", []byte("invalid"), true},
		{"missing projection", nil, true},
		{"restored projection", ca.pem, false},
	} {
		if step.bundle == nil {
			err = os.Remove(path)
		} else {
			err = os.WriteFile(path, step.bundle, 0o600)
			if err == nil {
				mtime := baseTime.Add(time.Duration(i+1) * time.Second)
				err = os.Chtimes(path, mtime, mtime)
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := verify(state); (err != nil) != step.wantErr {
			t.Fatalf("%s: verification error=%v, wantErr=%t", step.name, err, step.wantErr)
		}
	}
}

func TestActorLifecycleRPCs(t *testing.T) {
	var gotEgressReq []byte
	var gotDeleteReq []byte
	fc := &fakeControl{
		createActor: func(_ context.Context, req []byte) ([]byte, error) {
			if len(req) == 0 {
				return nil, status.Error(codes.InvalidArgument, "empty")
			}
			return buildActor(actorFixture{
				atespace: "t3-operator",
				name:     "session-1",
				uid:      "uid-abc",
				state:    actorStateSuspended,
			}), nil
		},
		createActorEgressPolicy: func(_ context.Context, req []byte) ([]byte, error) {
			gotEgressReq = append([]byte(nil), req...)
			return nil, nil
		},
		resumeActor: func(_ context.Context, _ []byte) ([]byte, error) {
			actor := buildActor(actorFixture{
				atespace: "t3-operator",
				name:     "session-1",
				uid:      "uid-abc",
				state:    actorStateRunning,
			})
			var wrapped []byte
			wrapped = protowire.AppendTag(wrapped, 1, protowire.BytesType)
			wrapped = protowire.AppendBytes(wrapped, actor)
			return wrapped, nil
		},
		deleteActor: func(_ context.Context, req []byte) ([]byte, error) {
			gotDeleteReq = append([]byte(nil), req...)
			return nil, status.Error(codes.NotFound, "gone")
		},
	}
	client, _ := startPlaintextServer(t, fc)

	created, err := client.CreateActor(context.Background(), "t3-operator", "session-1", "t3-operator", "t3-operator")
	if err != nil {
		t.Fatalf("CreateActor: %v", err)
	}
	if created.UID != "uid-abc" || created.State != "SUSPENDED" {
		t.Fatalf("unexpected created actor: %+v", created)
	}

	err = client.CreateActorEgressPolicy(context.Background(), "t3-operator", "session-1", []protocol.ActorEgressRuleSpec{
		{
			Hostnames: []string{"factory-artifacts.example.test"},
			Ports:     []int32{8080},
			ReplaceHeaders: []protocol.ActorJWTHeaderSpec{
				{Header: "Authorization", Prefix: "Bearer ", Audiences: []string{"factory-artifacts"}, ExpirationSeconds: 900},
			},
		},
	})
	if err != nil {
		t.Fatalf("CreateActorEgressPolicy: %v", err)
	}
	if len(gotEgressReq) == 0 {
		t.Fatal("expected non-empty egress policy wire payload")
	}

	resumed, err := client.ResumeActor(context.Background(), "t3-operator", "session-1")
	if err != nil {
		t.Fatalf("ResumeActor: %v", err)
	}
	if resumed.State != "RUNNING" || resumed.UID != "uid-abc" {
		t.Fatalf("unexpected resumed actor: %+v", resumed)
	}

	if err := client.DeleteActor(context.Background(), "t3-operator", "session-1", "uid-abc"); err != nil {
		t.Fatalf("DeleteActor should treat NotFound as idempotent success: %v", err)
	}
	if len(gotDeleteReq) == 0 {
		t.Fatal("expected non-empty delete request wire payload")
	}
}
