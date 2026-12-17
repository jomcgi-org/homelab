package bridge

import (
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
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	if tlsCfg.RootCAs == nil || tlsCfg.GetClientCertificate == nil {
		t.Fatalf("expected RootCAs and live-reloading GetClientCertificate")
	}
	cert, err := tlsCfg.GetClientCertificate(nil)
	if err != nil || cert == nil || len(cert.Certificate) == 0 {
		t.Fatalf("GetClientCertificate failed: cert=%v err=%v", cert, err)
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
