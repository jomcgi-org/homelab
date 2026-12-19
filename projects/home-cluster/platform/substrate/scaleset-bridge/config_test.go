package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testPEMKey(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	}))
}

func TestConfigValidateAndNativeLinkEndpoint(t *testing.T) {
	cfg := DefaultConfig()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("DefaultConfig().Validate() unexpected error: %v", err)
	}
	wantHost := "nativelink.nativelink.svc." + cfg.ClusterDomain
	if got := cfg.NativeLinkHost(); got != wantHost {
		t.Fatalf("NativeLinkHost() = %q, want %q", got, wantHost)
	}
	wantEndpoint := "grpc://" + wantHost + ":50051"
	if got := cfg.NativeLinkEndpoint(); got != wantEndpoint {
		t.Fatalf("NativeLinkEndpoint() = %q, want %q", got, wantEndpoint)
	}
	labels := cfg.EffectiveLabels()
	if len(labels) != 1 || labels[0].Name != "homelab-bazel-fork" {
		t.Fatalf("EffectiveLabels() = %+v, want [homelab-bazel-fork]", labels)
	}

	bad := cfg
	bad.RegistrationURL = "http://github.com/jomcgi-org/homelab"
	if err := bad.Validate(); err == nil {
		t.Fatal("expected error for non-https RegistrationURL")
	}

	bad = cfg
	bad.MinRunners = 5
	bad.MaxRunners = 2
	if err := bad.Validate(); err == nil {
		t.Fatal("expected error when min > max")
	}
}

func TestLoadGitHubCredentialsAppAndAliases(t *testing.T) {
	dir := t.TempDir()
	pemKey := testPEMKey(t)

	if err := os.WriteFile(filepath.Join(dir, "client-id"), []byte("Iv23liExample\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "installation-id"), []byte("12345678\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "private-key"), []byte(pemKey), 0o600); err != nil {
		t.Fatal(err)
	}

	creds, err := LoadGitHubCredentials(dir)
	if err != nil {
		t.Fatalf("LoadGitHubCredentials() error: %v", err)
	}
	if creds.App == nil || creds.App.ClientID != "Iv23liExample" || creds.App.InstallationID != 12345678 {
		t.Fatalf("unexpected App creds: %+v", creds.App)
	}
	if _, err := NewScalesetClient(DefaultConfig(), creds); err != nil {
		t.Fatalf("NewScalesetClient(App) error: %v", err)
	}

	// app-id alias also works.
	dirAlias := t.TempDir()
	_ = os.WriteFile(filepath.Join(dirAlias, "app-id"), []byte("987654\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dirAlias, "installation-id"), []byte("42\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dirAlias, "private-key"), []byte(pemKey), 0o600)
	credsAlias, err := LoadGitHubCredentials(dirAlias)
	if err != nil || credsAlias.App == nil || credsAlias.App.ClientID != "987654" {
		t.Fatalf("app-id alias failed: creds=%+v err=%v", credsAlias, err)
	}
}

func TestLoadGitHubCredentialsPATAndErrors(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "token"), []byte("github_pat_example\n"), 0o600)
	creds, err := LoadGitHubCredentials(dir)
	if err != nil || creds.Token != "github_pat_example" || creds.App != nil {
		t.Fatalf("PAT load failed: creds=%+v err=%v", creds, err)
	}
	if _, err := NewScalesetClient(DefaultConfig(), creds); err != nil {
		t.Fatalf("NewScalesetClient(PAT) error: %v", err)
	}

	emptyDir := t.TempDir()
	if _, err := LoadGitHubCredentials(emptyDir); err == nil {
		t.Fatal("expected error for empty credential directory")
	}

	partialDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(partialDir, "client-id"), []byte("Iv23li"), 0o600)
	if _, err := LoadGitHubCredentials(partialDir); err == nil {
		t.Fatal("expected error for partial GitHub App credentials")
	}

	// Non-NotExist read errors (e.g. EISDIR or EACCES) must surface instead of
	// falling through to "no GitHub App or token credentials found".
	dirErrDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dirErrDir, "app-id"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadGitHubCredentials(dirErrDir); err == nil || !strings.Contains(err.Error(), "read ") {
		t.Fatalf("expected explicit read error, got %v", err)
	}
}
