package discord

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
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

	"github.com/jomcgi/homelab/projects/bosun/stream"
	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
)

type fakeATEControl struct {
	ateapi.ControlClient

	mu                 sync.Mutex
	createdActors      []*ateapi.CreateActorRequest
	createdPolicies    []*ateapi.CreateActorEgressPolicyRequest
	resumedActors      []*ateapi.ResumeActorRequest
	deletedActors      []*ateapi.DeleteActorRequest
	sawPreviewHeader   bool
	actorUID           string
	getActorState      ateapi.ActorState
	egressAlreadyExist bool
	resumeErrors       []error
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
	if f.egressAlreadyExist {
		return nil, status.Error(codes.AlreadyExists, "already exists")
	}
	return in.GetEgressPolicy(), nil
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
	st := f.getActorState
	if st == ateapi.ActorState_ACTOR_STATE_UNSPECIFIED {
		st = ateapi.ActorState_ACTOR_STATE_RUNNING
	}
	return &ateapi.Actor{
		Metadata: &ateapi.ResourceMetadata{
			Atespace: in.GetActor().GetAtespace(),
			Name:     in.GetActor().GetName(),
			Uid:      f.actorUID,
		},
		Status: &ateapi.ActorStatus{State: st},
	}, nil
}

func (f *fakeATEControl) DeleteActor(ctx context.Context, in *ateapi.DeleteActorRequest, _ ...grpc.CallOption) (*ateapi.Actor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordMeta(ctx)
	f.deletedActors = append(f.deletedActors, in)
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

func TestDirectATERunnerStreamsAndCleansUp(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	var reserved directATEReserveRequest
	var stagedImage []byte

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer art-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()

		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/grants/reserve":
			if err := json.NewDecoder(r.Body).Decode(&reserved); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"turn_id":"` + reserved.TurnID + `"}`))
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/inputs/image-0"):
			stagedImage, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"name":"image-0"}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/activate"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/stream"):
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			_, _ = fmt.Fprint(w, "id: 1\nevent: text\ndata: {\"id\":1,\"type\":\"text\",\"text\":\"Hello \"}\n\n")
			flusher.Flush()
			_, _ = fmt.Fprint(w, "id: 2\nevent: text\ndata: {\"id\":2,\"type\":\"text\",\"text\":\"Bosun!\"}\n\n")
			flusher.Flush()
			_, _ = fmt.Fprint(w, "id: 3\nevent: usage\ndata: {\"id\":3,\"type\":\"usage\",\"payload\":{\"input_tokens\":42,\"output_tokens\":17}}\n\n")
			flusher.Flush()
			_, _ = fmt.Fprint(w, "id: 4\nevent: done\ndata: {\"id\":4,\"type\":\"done\"}\n\n")
			flusher.Flush()
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	tokFile := writeTestToken(t, "art-token")
	sc, err := stream.NewClient(srv.URL, tokFile)
	if err != nil {
		t.Fatal(err)
	}
	fakeATE := &fakeATEControl{actorUID: "uid-bosun-1"}
	runner := &DirectATERunner{
		Pool: DirectAtePool{
			Atespace:         "discord-1501965852042330302",
			Pool:             "homelab",
			Class:            "interactive",
			HermesCheckpoint: true,
		},
		ATEClient: fakeATE,
		Stream:    sc,
		Log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	var previews []string
	rec := &turnRecord{}
	ctx := context.WithValue(context.Background(), turnRecordKey{}, rec)
	ctx = withProgress(ctx, func(s string) { previews = append(previews, s) })

	ans, err := runner.Turn(ctx, "chan-1", "msg-99", "hello?", TurnImage{Data: []byte("pngdata"), MediaType: "image/png", Filename: "a.png"})
	if err != nil {
		t.Fatalf("Turn() error = %v", err)
	}
	if ans != "Hello Bosun!" {
		t.Fatalf("Turn() = %q, want %q", ans, "Hello Bosun!")
	}
	if len(previews) != 2 || previews[0] != "Hello " || previews[1] != "Hello Bosun!" {
		t.Errorf("previews = %v", previews)
	}
	if rec.stream != "live" || len(rec.tokens) != 2 {
		t.Errorf("turnRecord = %+v", rec)
	}
	if string(stagedImage) != "pngdata" {
		t.Errorf("stagedImage = %q", stagedImage)
	}
	if reserved.Atespace != "discord-1501965852042330302" || reserved.PoolName != "homelab" || reserved.Assignment.Env["BOSUN_HERMES_CHECKPOINT"] != "true" {
		t.Errorf("reserved = %+v", reserved)
	}
	if !fakeATE.sawPreviewHeader {
		t.Error("expected ate-preview-allowed header on gRPC calls")
	}
	if len(fakeATE.createdActors) != 1 || len(fakeATE.createdPolicies) != 1 || len(fakeATE.resumedActors) != 1 || len(fakeATE.deletedActors) != 1 {
		t.Fatalf("ATE calls: create=%d policy=%d resume=%d delete=%d",
			len(fakeATE.createdActors), len(fakeATE.createdPolicies), len(fakeATE.resumedActors), len(fakeATE.deletedActors))
	}
	if fakeATE.deletedActors[0].GetOptions().GetUid() != "uid-bosun-1" {
		t.Errorf("delete UID = %q, want uid-bosun-1", fakeATE.deletedActors[0].GetOptions().GetUid())
	}
}

func TestDirectATERunnerResumesSSEOnDrop(t *testing.T) {
	var mu sync.Mutex
	var lastIDs []string
	attempt := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/stream"):
			mu.Lock()
			attempt++
			cur := attempt
			lastIDs = append(lastIDs, r.Header.Get("Last-Event-ID"))
			mu.Unlock()

			w.Header().Set("Content-Type", "text/event-stream")
			if cur == 1 {
				_, _ = fmt.Fprint(w, "id: 1\nevent: text\ndata: {\"id\":1,\"type\":\"text\",\"text\":\"part1 \"}\n\n")
				return // drop before done
			}
			_, _ = fmt.Fprint(w, "id: 2\nevent: text\ndata: {\"id\":2,\"type\":\"text\",\"text\":\"part2\"}\n\n")
			_, _ = fmt.Fprint(w, "id: 3\nevent: done\ndata: {\"id\":3,\"type\":\"done\"}\n\n")
		}
	}))
	defer srv.Close()

	tokFile := writeTestToken(t, "tok")
	sc, err := stream.NewClient(srv.URL, tokFile)
	if err != nil {
		t.Fatal(err)
	}
	runner := &DirectATERunner{
		Pool:         DirectAtePool{Atespace: "factory-discord-agent", Pool: "bosun"},
		ATEClient:    &fakeATEControl{actorUID: "uid-2", egressAlreadyExist: true},
		Stream:       sc,
		RetryBackoff: 5 * time.Millisecond,
	}

	ans, err := runner.Stateless().Turn(context.Background(), "m2", "hi")
	if err != nil {
		t.Fatalf("Stateless Turn() error = %v", err)
	}
	if ans != "part1 part2" {
		t.Fatalf("ans = %q, want %q", ans, "part1 part2")
	}
	if len(lastIDs) != 2 || lastIDs[0] != "" || lastIDs[1] != "1" {
		t.Errorf("Last-Event-ID headers = %v, want [\"\" \"1\"]", lastIDs)
	}
}

func TestDirectATERunnerContentPolicyBlockAdvancesSession(t *testing.T) {
	var revoked bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/revoke"):
			revoked = true
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/stream"):
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "id: 1\nevent: error\ndata: {\"id\":1,\"type\":\"error\",\"text\":%q}\n\n", ReasonContentPolicy)
			_, _ = fmt.Fprint(w, "id: 2\nevent: done\ndata: {\"id\":2,\"type\":\"done\"}\n\n")
		}
	}))
	defer srv.Close()

	tokFile := writeTestToken(t, "tok")
	sc, _ := stream.NewClient(srv.URL, tokFile)
	runner := &DirectATERunner{
		Pool:          DirectAtePool{Atespace: "discord-1", Pool: "homelab"},
		ATEClient:     &fakeATEControl{actorUID: "uid-3"},
		Stream:        sc,
		SessionPrefix: "channel",
	}

	s1, err := runner.Session(context.Background(), "c1")
	if err != nil || !s1.Fresh || s1.ContextID != "bosun-channel-c1" {
		t.Fatalf("s1 = %+v, err=%v", s1, err)
	}

	_, err = runner.Turn(context.Background(), "c1", "m3", "blocked")
	if !ContentBlocked(err) {
		t.Fatalf("expected ContentBlocked(err), got %v", err)
	}
	if !revoked {
		t.Error("expected incomplete grant to be revoked")
	}

	s2, err := runner.Session(context.Background(), "c1")
	if err != nil || !s2.Fresh || s2.ContextID != "bosun-channel-c1-g1" {
		t.Fatalf("s2 = %+v, err=%v (expected generation bump)", s2, err)
	}
}

func TestDirectATERunnerActorCrashFailsFast(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
	}))
	defer srv.Close()

	tokFile := writeTestToken(t, "tok")
	sc, _ := stream.NewClient(srv.URL, tokFile)
	runner := &DirectATERunner{
		Pool:      DirectAtePool{Atespace: "factory-discord-agent", Pool: "bosun"},
		ATEClient: &fakeATEControl{actorUID: "uid-4", getActorState: ateapi.ActorState_ACTOR_STATE_CRASHED},
		Stream:    sc,
	}

	_, err := runner.Stateless().Turn(context.Background(), "m4", "crash")
	if err == nil || !strings.Contains(err.Error(), "actor crashed") {
		t.Fatalf("got err = %v, want actor crashed", err)
	}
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
				"agent": {"atespace": "factory-discord-agent", "pool": "bosun", "class": "interactive"},
				"homelab": {"atespace": "discord-1501965852042330302", "pool": "homelab", "class": "interactive", "hermesCheckpoint": true}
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
	if cfg.DirectAte == nil || len(cfg.DirectAte.Pools) != 2 || !cfg.DirectAte.Pools["homelab"].HermesCheckpoint {
		t.Fatalf("DirectAte = %+v", cfg.DirectAte)
	}
	bad := `{
		"directAte": {"pools": {"broken": {"atespace": "ns"}}},
		"userLimit": {"count": 1, "window": "1s"},
		"guildLimit": {"count": 1, "window": "1s"},
		"globalLimit": {"count": 1, "window": "1s"}
	}`
	if _, err := ParsePolicy([]byte(bad)); err == nil || !strings.Contains(err.Error(), "directAte:") {
		t.Fatalf("expected directAte error, got %v", err)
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
