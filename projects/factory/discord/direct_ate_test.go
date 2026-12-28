package discord

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
)

type fakeATEControl struct {
	ateapi.ControlClient

	mu               sync.Mutex
	createdActors    []*ateapi.CreateActorRequest
	createdPolicies  []*ateapi.CreateActorEgressPolicyRequest
	resumedActors    []*ateapi.ResumeActorRequest
	deletedActors    []*ateapi.DeleteActorRequest
	sawPreviewHeader bool
	actorUID         string
	actorStatus      *ateapi.ActorStatus // What GetActor finds; nil runs.
	getError         error
	createError      error
	policyError      error
	resumeErrors     []error
	onGet            func()
	onDelete         func()
}

func (f *fakeATEControl) recordMeta(ctx context.Context) {
	md, ok := metadata.FromOutgoingContext(ctx)
	if ok && len(md.Get(atePreviewHeader)) > 0 && md.Get(atePreviewHeader)[0] == "true" {
		f.sawPreviewHeader = true
	}
}

func (f *fakeATEControl) CreateActor(ctx context.Context, in *ateapi.CreateActorRequest, _ ...grpc.CallOption) (*ateapi.Actor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordMeta(ctx)
	f.createdActors = append(f.createdActors, in)
	if f.createError != nil {
		return nil, f.createError
	}
	uid := f.actorUID
	if uid == "" {
		uid = "uid-123"
	}
	return &ateapi.Actor{
		Metadata: &ateapi.ResourceMetadata{
			Atespace: in.GetActor().GetMetadata().GetAtespace(),
			Name:     in.GetActor().GetMetadata().GetName(),
			Uid:      uid,
		},
	}, nil
}

func (f *fakeATEControl) CreateActorEgressPolicy(ctx context.Context, in *ateapi.CreateActorEgressPolicyRequest, _ ...grpc.CallOption) (*ateapi.EgressPolicy, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordMeta(ctx)
	f.createdPolicies = append(f.createdPolicies, in)
	return in.GetEgressPolicy(), f.policyError
}

func (f *fakeATEControl) ResumeActor(ctx context.Context, in *ateapi.ResumeActorRequest, _ ...grpc.CallOption) (*ateapi.ResumeActorResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordMeta(ctx)
	f.resumedActors = append(f.resumedActors, in)
	if len(f.resumeErrors) > 0 {
		err := f.resumeErrors[0]
		f.resumeErrors = f.resumeErrors[1:]
		if err != nil {
			return nil, err
		}
	}
	return &ateapi.ResumeActorResponse{
		Resumed: true,
		Actor: &ateapi.Actor{
			Status: &ateapi.ActorStatus{State: ateapi.ActorState_ACTOR_STATE_RUNNING},
		},
	}, nil
}

func (f *fakeATEControl) GetActor(_ context.Context, in *ateapi.GetActorRequest, _ ...grpc.CallOption) (*ateapi.Actor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.onGet != nil {
		f.onGet()
	}
	if f.getError != nil {
		return nil, f.getError
	}
	st := f.actorStatus
	if st == nil {
		st = &ateapi.ActorStatus{State: ateapi.ActorState_ACTOR_STATE_RUNNING}
	}
	return &ateapi.Actor{
		Metadata: &ateapi.ResourceMetadata{
			Atespace: in.GetActor().GetAtespace(),
			Name:     in.GetActor().GetName(),
			Uid:      f.actorUID,
		},
		Status: st,
	}, nil
}

func (f *fakeATEControl) DeleteActor(ctx context.Context, in *ateapi.DeleteActorRequest, _ ...grpc.CallOption) (*ateapi.Actor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordMeta(ctx)
	f.deletedActors = append(f.deletedActors, in)
	if f.onDelete != nil {
		f.onDelete()
	}
	return &ateapi.Actor{}, nil
}

func (f *fakeATEControl) ListActors(_ context.Context, in *ateapi.ListActorsRequest, _ ...grpc.CallOption) (*ateapi.ListActorsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &ateapi.ListActorsResponse{
		Actors: []*ateapi.Actor{
			{Metadata: &ateapi.ResourceMetadata{Atespace: in.GetAtespace(), Name: "12345678901234567"}},
		},
	}, nil
}

func writeTestToken(t *testing.T, tok string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(p, []byte(tok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDialATEValidationAndLazyCA(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  ATEConfig
		want string
	}{
		{"missing endpoint", ATEConfig{ServerName: "a", CAFile: "b", TokenFile: "c"}, "ATE_ENDPOINT"},
		{"missing serverName", ATEConfig{Endpoint: "a", CAFile: "b", TokenFile: "c"}, "ATE_SERVER_NAME"},
		{"missing caFile", ATEConfig{Endpoint: "a", ServerName: "b", TokenFile: "c"}, "ATE_CA_FILE"},
		{"missing tokenFile", ATEConfig{Endpoint: "a", ServerName: "b", CAFile: "c"}, "ATE_TOKEN_FILE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DialATE(tc.cfg); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want error containing %q", err, tc.want)
			}
		})
	}

	// DialATE must succeed even before the optional ClusterTrustBundle file exists.
	conn, err := DialATE(ATEConfig{
		Endpoint:   "dns:///api.ate-system.svc:443",
		ServerName: "api.ate-system.svc",
		CAFile:     filepath.Join(t.TempDir(), "not-yet-projected.pem"),
		TokenFile:  filepath.Join(t.TempDir(), "token"),
	})
	if err != nil {
		t.Fatalf("DialATE() with deferred CA failed: %v", err)
	}
	_ = conn.Close()

	// Verify rotatingCA validates a freshly written certificate.
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "api.ate-system.svc"},
		DNSNames:              []string{"api.ate-system.svc"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	caPath := filepath.Join(t.TempDir(), "trust-bundle.pem")
	ca := &rotatingCA{path: caPath}
	tlsCfg := ca.tlsConfig("api.ate-system.svc")
	if err := tlsCfg.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}}); err == nil {
		t.Fatal("expected VerifyConnection to fail before CA file exists")
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(caPath, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := tlsCfg.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}}); err != nil {
		t.Fatalf("VerifyConnection failed with valid CA: %v", err)
	}
}

func TestParsePolicyDirectAte(t *testing.T) {
	raw := `{
		"directAte": {
			"artifactsUrl": "http://factory-artifacts.factory.svc:8080",
			"streamPathTemplate": "/v1/turns/{turn_id}/stream",
			"pools": {
				"agent": {"atespace": "factory-discord-agent", "pool": "bosun", "class": "interactive",
					"actorTemplate": "bosun-r3", "model": "claude-opus-5-5", "effort": "low", "systemPrompt": "You are Bosun."},
				"homelab": {"atespace": "discord-1501965852042330302", "pool": "homelab", "class": "interactive"}
			}
		},
		"guilds": {"1501965852042330302": {"ingest": true}},
		"userLimit": {"count": 60, "window": "1h"},
		"guildLimit": {"count": 60, "window": "1h"},
		"globalLimit": {"count": 300, "window": "24h"},
		"users": "operator"
	}`
	cfg, err := ParsePolicy([]byte(raw))
	if err != nil {
		t.Fatalf("ParsePolicy error = %v", err)
	}
	if cfg.DirectAte == nil || len(cfg.DirectAte.Pools) != 2 {
		t.Fatalf("DirectAte = %+v", cfg.DirectAte)
	}
	if p := cfg.DirectAte.Pools["agent"]; p.Model != "claude-opus-5-5" || p.Effort != "low" || p.SystemPrompt != "You are Bosun." {
		t.Errorf("agent pool = %+v", p)
	}
	for name, want := range map[string]string{"agent": "bosun-r3", "homelab": "homelab"} {
		if got := (&DirectATERunner{Pool: cfg.DirectAte.Pools[name]}).templateName(); got != want {
			t.Errorf("template of pool %s = %q, want %q", name, got, want)
		}
	}
	for _, pool := range []string{
		`{"atespace": "ns"}`,
		`{"atespace": "ns", "pool": "p", "model": "m"}`,
		`{"atespace": "ns", "pool": "p", "model": "m", "effort": "low"}`,
		`{"atespace": "ns", "pool": "p", "model": "m", "effort": "low", "systemPrompt": " "}`,
		`{"atespace": "ns", "pool": "p", "model": "m", "systemPrompt": "You are Bosun."}`,
		`{"atespace": "ns", "pool": "p", "effort": "low", "systemPrompt": "You are Bosun."}`,
	} {
		bad := `{
			"directAte": {"pools": {"broken": ` + pool + `}},
			"userLimit": {"count": 1, "window": "1s"},
			"guildLimit": {"count": 1, "window": "1s"},
			"globalLimit": {"count": 1, "window": "1s"}
		}`
		if _, err := ParsePolicy([]byte(bad)); err == nil || !strings.Contains(err.Error(), `directAte: pool "broken"`) {
			t.Errorf("pool %s: error = %v, want a directAte error", pool, err)
		}
	}
}

func TestDirectATERunnerEgressPolicyIncludesFQDNAndBrokerAndRetriesColdStart(t *testing.T) {
	ate := &fakeATEControl{
		actorUID: "uid-cold-start",
		resumeErrors: []error{
			status.Error(codes.ResourceExhausted, "no workers yet"),
			status.Error(codes.Unavailable, "worker warming"),
		},
	}
	runner := &DirectATERunner{
		Pool:               DirectAtePool{Atespace: "factory-discord-agent", Pool: "bosun"},
		ATEClient:          ate,
		ArtifactsActorHost: "factory-artifacts.factory.svc",
		ClusterDomain:      "cluster.test",
		ResumeTimeout:      2 * time.Second,
		ResumeRetryBackoff: 5 * time.Millisecond,
	}

	ateCtx := metadata.AppendToOutgoingContext(context.Background(), atePreviewHeader, "true")
	if err := runner.ensureActorEgressPolicy(ateCtx, "factory-discord-agent", "bosun-abc"); err != nil {
		t.Fatalf("ensureActorEgressPolicy error = %v", err)
	}
	if len(ate.createdPolicies) != 1 {
		t.Fatalf("createdPolicies = %d, want 1", len(ate.createdPolicies))
	}
	rules := ate.createdPolicies[0].GetEgressPolicy().GetRules()
	if len(rules) != 2 {
		t.Fatalf("egress rules = %d, want 2 (artifacts + broker)", len(rules))
	}
	artHosts := rules[0].GetHttp().GetHostnames()
	if len(artHosts) != 2 || artHosts[0] != "factory-artifacts.factory.svc.cluster.test" || artHosts[1] != "factory-artifacts.factory.svc" {
		t.Fatalf("artifacts hosts = %v", artHosts)
	}
	brokerRule := rules[1].GetHttp()
	brokerHosts := brokerRule.GetHostnames()
	if len(brokerHosts) != 2 || brokerHosts[0] != "factory-broker.factory.svc.cluster.test" || brokerHosts[1] != "factory-broker.factory.svc" {
		t.Fatalf("broker hosts = %v", brokerHosts)
	}
	if ports := brokerRule.GetPorts().GetNumbers(); len(ports) != 2 || ports[0] != 80 || ports[1] != 8080 {
		t.Fatalf("broker ports = %v", ports)
	}
	headers := brokerRule.GetEffects().GetReplaceHeaders()
	if len(headers) != 2 || headers[0].GetHeader() != "Authorization" || headers[1].GetHeader() != "x-api-key" {
		t.Fatalf("broker headers = %+v", headers)
	}
	if aud := headers[1].GetActorJwt().GetAudiences(); len(aud) != 1 || aud[0] != defaultBrokerAud {
		t.Fatalf("broker x-api-key audience = %v", aud)
	}

	if err := runner.resumeActorWithRetry(ateCtx, "factory-discord-agent", "bosun-abc"); err != nil {
		t.Fatalf("resumeActorWithRetry error = %v", err)
	}
	if len(ate.resumedActors) != 3 {
		t.Fatalf("resumedActors = %d, want 3 (2 retries + success)", len(ate.resumedActors))
	}
}

func TestDirectATERunnerSessionMeshAllowlistAndUnsafeIsolation(t *testing.T) {
	ate := &fakeATEControl{}
	runner := &DirectATERunner{
		ATEClient:            ate,
		ArtifactsURL:         "http://factory-artifacts.factory.svc:8080",
		SessionMeshActorHost: "session-mesh-session-mesh.session-mesh.svc",
		SessionMeshAtespaces: []string{"factory-discord-agent", "factory-discord-operator", "discord-explorer", "discord-unsafe", "factory-intsec"},
		ClusterDomain:        "cluster.test",
	}
	ateCtx := metadata.AppendToOutgoingContext(context.Background(), atePreviewHeader, "true")

	// Allowlisted Bosun atespace gets port 4000 x-mesh-authorization rule (never Authorization).
	if err := runner.ensureActorEgressPolicy(ateCtx, "factory-discord-agent", "bosun-1"); err != nil {
		t.Fatalf("ensureActorEgressPolicy allowlisted: %v", err)
	}
	rules := ate.createdPolicies[0].GetEgressPolicy().GetRules()
	if len(rules) != 3 {
		t.Fatalf("allowlisted rules = %d, want 3 (artifacts + broker + session-mesh)", len(rules))
	}
	mesh := rules[2].GetHttp()
	if got := mesh.GetHostnames(); len(got) != 2 || got[0] != "session-mesh-session-mesh.session-mesh.svc.cluster.test" || got[1] != "session-mesh-session-mesh.session-mesh.svc" {
		t.Fatalf("mesh hostnames = %v", got)
	}
	if ports := mesh.GetPorts().GetNumbers(); len(ports) != 1 || ports[0] != 4000 {
		t.Fatalf("mesh ports = %v, want [4000]", ports)
	}
	hdrs := mesh.GetEffects().GetReplaceHeaders()
	if len(hdrs) != 1 || hdrs[0].GetHeader() != "x-mesh-authorization" || hdrs[0].GetPrefix() != "Bearer " ||
		len(hdrs[0].GetActorJwt().GetAudiences()) != 1 || hdrs[0].GetActorJwt().GetAudiences()[0] != "session-mesh" {
		t.Fatalf("mesh replace_headers = %+v", hdrs)
	}

	// discord-unsafe and factory-intsec are ALWAYS excluded even if listed.
	for _, denied := range []string{"discord-unsafe", "factory-intsec", "discord-1501965852042330302"} {
		idx := len(ate.createdPolicies)
		if err := runner.ensureActorEgressPolicy(ateCtx, denied, "bosun-deny"); err != nil {
			t.Fatalf("ensureActorEgressPolicy %s: %v", denied, err)
		}
		if got := len(ate.createdPolicies[idx].GetEgressPolicy().GetRules()); got != 2 {
			t.Fatalf("%s rules = %d, want 2 without session-mesh", denied, got)
		}
	}
}
