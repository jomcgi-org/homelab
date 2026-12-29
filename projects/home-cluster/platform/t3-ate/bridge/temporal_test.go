package bridge

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.temporal.io/api/serviceerror"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/client"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

func TestBuildTemporalTLSLoadsPodIdentityAndCA(t *testing.T) {
	dir := t.TempDir()
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "t3-ate-bridge"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	bundlePath := filepath.Join(dir, "credential-bundle.pem")
	caPath := filepath.Join(dir, "trust-bundle.pem")
	if err := os.WriteFile(bundlePath, append(certPEM, keyPEM...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(caPath, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	tlsCfg, err := BuildTemporalTLS(TemporalConfig{
		ServerName:  "temporal-server",
		TLSCertFile: bundlePath,
		TLSCAFile:   caPath,
	})
	if err != nil {
		t.Fatalf("BuildTemporalTLS failed: %v", err)
	}
	if tlsCfg.MinVersion != tls.VersionTLS13 {
		t.Errorf("MinVersion = %v, want TLS 1.3", tlsCfg.MinVersion)
	}
	if tlsCfg.GetClientCertificate == nil {
		t.Fatalf("expected live-reloading GetClientCertificate")
	}
	cert, err := tlsCfg.GetClientCertificate(nil)
	if err != nil || cert == nil || len(cert.Certificate) == 0 {
		t.Fatalf("GetClientCertificate failed: cert=%v err=%v", cert, err)
	}
}

// temporalServer accepts TLS connections as temporal.test and reports the first
// handshake.
func temporalServer(t *testing.T) (addr string, ca []byte, handshake <-chan error) {
	t.Helper()
	cert, ca := selfSigned(t, "temporal.test")
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	result := make(chan error, 1)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			select {
			case result <- conn.(*tls.Conn).Handshake():
			default:
			}
			conn.Close()
		}
	}()
	return ln.Addr().String(), ca, result
}

func TestTemporalTLSFollowsACARotation(t *testing.T) {
	oldServer, oldCA, _ := temporalServer(t)
	newServer, newCA, _ := temporalServer(t)
	bundle := filepath.Join(t.TempDir(), "trust-bundle.pem")
	installed := time.Now()
	install := func(ca []byte) { // as the kubelet does
		t.Helper()
		installed = installed.Add(time.Second)
		if err := errors.Join(os.WriteFile(bundle, ca, 0o600), os.Chtimes(bundle, installed, installed)); err != nil {
			t.Fatal(err)
		}
	}
	install(oldCA)
	// Without a server name, the address names the server.
	cfg, err := BuildTemporalTLS(TemporalConfig{Address: "temporal.test:7233", TLSCAFile: bundle})
	if err != nil {
		t.Fatal(err)
	}
	dial := func(addr string) error {
		conn, err := tls.Dial("tcp", addr, cfg)
		if err == nil {
			conn.Close()
		}
		return err
	}
	if err := dial(oldServer); err != nil {
		t.Fatalf("before the rotation: %v", err)
	}
	install(newCA)
	if err := dial(newServer); err != nil {
		t.Errorf("after the rotation: %v", err)
	}
	var unknown x509.UnknownAuthorityError
	if err := dial(oldServer); !errors.As(err, &unknown) {
		t.Errorf("server of the old CA: error = %v, want an unknown authority", err)
	}
}

func TestTemporalTLSFollowsAClientCertificateRotation(t *testing.T) {
	bundle := filepath.Join(t.TempDir(), "credential-bundle.pem")
	install := func() []byte {
		t.Helper()
		cert, chain := selfSigned(t, "bridge.test")
		key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bundle, append(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), chain...), 0o600); err != nil {
			t.Fatal(err)
		}
		return cert.Certificate[0]
	}
	install()
	cfg, err := BuildTemporalTLS(TemporalConfig{Address: "temporal.test:7233", TLSCertFile: bundle})
	if err != nil {
		t.Fatal(err)
	}
	want := install()
	if got, err := cfg.GetClientCertificate(nil); err != nil || !bytes.Equal(got.Certificate[0], want) {
		t.Errorf("after the rotation the bridge does not send the new certificate (error %v)", err)
	}
	if err := os.Remove(bundle); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.GetClientCertificate(nil); err == nil {
		t.Error("without a readable certificate the bridge calls Temporal without one")
	}
}

func TestTemporalClientFollowsItsConfig(t *testing.T) {
	server, ca, handshake := temporalServer(t)
	bundle := filepath.Join(t.TempDir(), "trust-bundle.pem")
	if err := os.WriteFile(bundle, ca, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := DialTemporal(TemporalConfig{Address: server, Namespace: "other", ServerName: "temporal.test", TLSCAFile: bundle})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.namespace != "other" {
		t.Errorf("namespace %q, want other", c.namespace)
	}
	ctx, cancel := context.WithCancel(t.Context())
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		_, _ = c.DescribeWorkflow(ctx, "wi/a", "")
	}()
	if err := <-handshake; err != nil {
		t.Errorf("the client does not use TLS: %v", err)
	}
	cancel()
	<-answered

	for name, cfg := range map[string]TemporalConfig{
		"address":            {},
		"CA bundle":          {Address: server, TLSCAFile: bundle + ".missing"},
		"client certificate": {Address: server, TLSCertFile: bundle + ".missing"},
		"server name":        {Address: "dns:///temporal.test:7233", TLSCAFile: bundle},
	} {
		if _, err := DialTemporal(cfg); err == nil {
			t.Errorf("the bridge starts without its Temporal %s", name)
		}
	}
}

func selfSigned(t *testing.T, name string) (cert tls.Certificate, ca []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestTemporalOutageDoesNotStopTheBridge(t *testing.T) {
	c, err := DialTemporal(TemporalConfig{Address: "127.0.0.1:1"})
	if err != nil {
		t.Fatalf("the bridge cannot start without Temporal: %v", err)
	}
	defer c.Close()
	if c.namespace != defaultTemporalNamespace {
		t.Errorf("namespace %q, want %q", c.namespace, defaultTemporalNamespace)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := c.DescribeWorkflow(ctx, "wi/a", ""); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("DescribeWorkflow() = %v, want ErrUnavailable", err)
	}
}

type emptyTemporal struct{ client.Client }

func (emptyTemporal) DescribeWorkflowExecution(context.Context, string, string) (*workflowservice.DescribeWorkflowExecutionResponse, error) {
	return nil, serviceerror.NewNotFound("workflow not found")
}

func (emptyTemporal) UpdateWorkflow(context.Context, client.UpdateWorkflowOptions) (client.WorkflowUpdateHandle, error) {
	return nil, serviceerror.NewNotFound("workflow not found")
}

func TestWorkflowFailuresReachTheCaller(t *testing.T) {
	for _, tc := range []struct {
		name     string
		temporal TemporalController
		want     int
	}{
		{"unknown workflow", &SDKTemporalClient{namespace: "factory", sdk: emptyTemporal{}}, http.StatusNotFound},
		{"no Temporal", nil, http.StatusServiceUnavailable},
	} {
		svc, err := NewService(testConfig(), nil, &DirectATETurnRunner{}, nil, tc.temporal, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, req := range []*http.Request{
			httptest.NewRequest(http.MethodGet, "/v1/workflows/status?id=wi/typo", nil),
			httptest.NewRequest(http.MethodPost, "/v1/workflows/steer", strings.NewReader(`{"workflowId":"wi/typo","operator":"joe","idempotencyKey":"k","action":"stop"}`)),
			httptest.NewRequest(http.MethodPost, "/v1/workflows/decide", strings.NewReader(`{"workflowId":"wi/typo","operator":"joe","idempotencyKey":"k","decision":"approve"}`)),
		} {
			rec := httptest.NewRecorder()
			Handler(svc).ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Errorf("%s: %s: HTTP %d %s, want %d", tc.name, req.URL.Path, rec.Code, rec.Body, tc.want)
			}
		}
	}
}

func TestTemporalUpdateValidation(t *testing.T) {
	if _, _, err := validateSteerRequest(protocol.WorkflowSteerRequest{
		WorkflowID: "wi/homelab/HOME/HOME-1728",
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for missing steer fields, got %v", err)
	}

	if _, _, err := validateSteerRequest(protocol.WorkflowSteerRequest{
		WorkflowID:     "wi/homelab/HOME/HOME-1728",
		Operator:       "joe",
		IdempotencyKey: "k1",
		Action:         "steer",
		Message:        strings.Repeat("x", maxTemporalUpdateBytes+1),
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for oversized steer payload, got %v", err)
	}

	steerID, steerPayload, err := validateSteerRequest(protocol.WorkflowSteerRequest{
		WorkflowID:       "wi/homelab/HOME/HOME-1728",
		Operator:         "joe",
		ExpectedHeadSHA:  "abc123",
		ExpectedRevision: 2,
		IdempotencyKey:   "steer-1",
		Action:           "steer",
		Message:          "focus on tests",
	})
	if err != nil {
		t.Fatalf("validateSteerRequest failed: %v", err)
	}
	steerJSON, err := json.Marshal(steerPayload)
	if err != nil {
		t.Fatal(err)
	}
	if steerID != "wi/homelab/HOME/HOME-1728" || !strings.Contains(string(steerJSON), `"instructions":"focus on tests"`) || strings.Contains(string(steerJSON), `"message"`) {
		t.Fatalf("unexpected steer wire JSON: %s", steerJSON)
	}

	id, payload, err := validateDecideRequest(protocol.WorkflowDecideRequest{
		WorkflowID:       "wi/homelab/HOME/HOME-1728",
		Operator:         "joe",
		ExpectedHeadSHA:  "abc123",
		ExpectedRevision: 4,
		IdempotencyKey:   "dec-1",
		ProposalKey:      "prop-1",
		Decision:         "approve",
		Choice:           "option-a",
		Reason:           "looks good",
	})
	if err != nil {
		t.Fatalf("validateDecideRequest failed: %v", err)
	}
	decideJSON, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if id != "wi/homelab/HOME/HOME-1728" || payload.Decision != "approve" || payload.ExpectedRevision != 4 {
		t.Fatalf("unexpected decide payload: id=%q payload=%+v", id, payload)
	}
	for _, want := range []string{`"proposal_key":"prop-1"`, `"choice":"option-a"`, `"comment":"looks good"`} {
		if !strings.Contains(string(decideJSON), want) {
			t.Fatalf("decide wire JSON missing %s: %s", want, decideJSON)
		}
	}
	if strings.Contains(string(decideJSON), `"reason"`) {
		t.Fatalf("decide wire JSON must use comment not reason: %s", decideJSON)
	}

	var ack temporalUpdateAck
	if err := json.Unmarshal([]byte(`{"accepted":true,"idempotency_key":"dec-1","decision":"approve","choice":"option-a","revision":5,"replayed":true}`), &ack); err != nil {
		t.Fatal(err)
	}
	if !ack.Accepted || ack.Revision != 5 || !ack.Replayed || ack.Decision != "approve" || ack.Choice != "option-a" {
		t.Fatalf("unexpected decoded ack: %+v", ack)
	}
}

type fakeUpdateHandle struct {
	ack temporalUpdateAck
}

func (h fakeUpdateHandle) WorkflowID() string { return "" }
func (h fakeUpdateHandle) RunID() string      { return "" }
func (h fakeUpdateHandle) UpdateID() string   { return h.ack.IdempotencyKey }
func (h fakeUpdateHandle) Get(_ context.Context, valuePtr interface{}) error {
	if ptr, ok := valuePtr.(*temporalUpdateAck); ok {
		*ptr = h.ack
	}
	return nil
}

type recordingTemporal struct {
	client.Client
	lastOpts client.UpdateWorkflowOptions
}

func (r *recordingTemporal) UpdateWorkflow(_ context.Context, opts client.UpdateWorkflowOptions) (client.WorkflowUpdateHandle, error) {
	r.lastOpts = opts
	return fakeUpdateHandle{ack: temporalUpdateAck{Accepted: true, IdempotencyKey: opts.UpdateID, Revision: 1}}, nil
}

func TestTemporalUpdateRoutingByWorkflowPrefix(t *testing.T) {
	rec := &recordingTemporal{}
	c := &SDKTemporalClient{namespace: "factory", sdk: rec}

	for _, tc := range []struct {
		workflowID string
		action     string
		wantUpdate string
		wantAction string
	}{
		{"wi/homelab/HOME/HOME-1728", "steer", UpdateWorkItemSteer, "steer"},
		{"feature/homelab/HOME/HOME-2793", "steer", UpdateFeatureSteer, ""},
		{"feature/homelab/HOME/HOME-2793", "stop", UpdateFeatureSteer, "stop"},
		{"factory-orchestrator/homelab", "steer", UpdateFactoryOrchestratorSteer, "wake"},
		{"factory-orchestrator/homelab", "stop", UpdateFactoryOrchestratorSteer, "stop"},
	} {
		t.Run("steer/"+tc.workflowID+"/"+tc.action, func(t *testing.T) {
			if _, err := c.SteerWorkflow(t.Context(), protocol.WorkflowSteerRequest{
				WorkflowID:     tc.workflowID,
				Operator:       "jomcgi",
				IdempotencyKey: "k-1",
				Action:         tc.action,
				Instructions:   "wake up",
			}); err != nil {
				t.Fatalf("SteerWorkflow(%s) error: %v", tc.workflowID, err)
			}
			if rec.lastOpts.UpdateName != tc.wantUpdate {
				t.Errorf("UpdateName = %q, want %q", rec.lastOpts.UpdateName, tc.wantUpdate)
			}
			if len(rec.lastOpts.Args) != 1 {
				t.Fatalf("Args len = %d, want 1", len(rec.lastOpts.Args))
			}
			gotPayload, ok := rec.lastOpts.Args[0].(temporalSteerPayload)
			if !ok {
				t.Fatalf("Args[0] type = %T, want temporalSteerPayload", rec.lastOpts.Args[0])
			}
			if gotPayload.Action != tc.wantAction {
				t.Errorf("wire Action = %q, want %q", gotPayload.Action, tc.wantAction)
			}
		})
	}

	for _, tc := range []struct {
		workflowID string
		wantUpdate string
	}{
		{"wi/homelab/HOME/HOME-1728", UpdateWorkItemDecide},
		{"feature/homelab/HOME/HOME-2793", UpdateFeatureDecide},
	} {
		t.Run("decide/"+tc.workflowID, func(t *testing.T) {
			if _, err := c.DecideWorkflow(t.Context(), protocol.WorkflowDecideRequest{
				WorkflowID:     tc.workflowID,
				Operator:       "jomcgi",
				IdempotencyKey: "k-2",
				Decision:       "approve",
			}); err != nil {
				t.Fatalf("DecideWorkflow(%s) error: %v", tc.workflowID, err)
			}
			if rec.lastOpts.UpdateName != tc.wantUpdate {
				t.Errorf("UpdateName = %q, want %q", rec.lastOpts.UpdateName, tc.wantUpdate)
			}
		})
	}
}
