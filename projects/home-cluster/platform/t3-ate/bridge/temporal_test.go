package bridge

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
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

	id, payload, err := validateDecideRequest(protocol.WorkflowDecideRequest{
		WorkflowID:       "wi/homelab/HOME/HOME-1728",
		Operator:         "joe",
		ExpectedHeadSHA:  "abc123",
		ExpectedRevision: 4,
		IdempotencyKey:   "dec-1",
		Decision:         "approve",
		Reason:           "looks good",
	})
	if err != nil {
		t.Fatalf("validateDecideRequest failed: %v", err)
	}
	if id != "wi/homelab/HOME/HOME-1728" || payload.Decision != "approve" || payload.ExpectedRevision != 4 {
		t.Fatalf("unexpected decide payload: id=%q payload=%+v", id, payload)
	}
}
