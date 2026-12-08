package main

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	personalmcp "github.com/jomcgi/homelab/projects/personal-mcp"
)

func TestLoadConfigValidation(t *testing.T) {
	setValid := func(t *testing.T) {
		t.Helper()
		t.Setenv("HOME_ASSISTANT_URL", "http://127.0.0.1:8123")
		t.Setenv("HOME_ASSISTANT_TOKEN", "test-token")
		t.Setenv("ACTOR_JWT_ISSUER", "https://idp.example")
		t.Setenv("ACTOR_JWT_AUDIENCE", "personal-mcp")
		t.Setenv("ACTOR_JWT_ATESPACES", "factory-discord-agent")
	}

	t.Run("valid defaults", func(t *testing.T) {
		setValid(t)
		cfg, err := loadConfig()
		if err != nil {
			t.Fatalf("loadConfig() err = %v", err)
		}
		if cfg.Addr != ":8080" || cfg.AdminAddr != ":9090" {
			t.Errorf("addrs = %q / %q, want :8080 / :9090", cfg.Addr, cfg.AdminAddr)
		}
	})

	for _, missing := range []string{"HOME_ASSISTANT_URL", "HOME_ASSISTANT_TOKEN", "ACTOR_JWT_ATESPACES", "ACTOR_JWT_ISSUER", "ACTOR_JWT_AUDIENCE"} {
		t.Run("missing "+missing, func(t *testing.T) {
			setValid(t)
			t.Setenv(missing, "")
			if _, err := loadConfig(); err == nil {
				t.Fatalf("expected error when %s is empty", missing)
			}
		})
	}

	t.Run("invalid HOME_ASSISTANT_URL scheme", func(t *testing.T) {
		setValid(t)
		t.Setenv("HOME_ASSISTANT_URL", "ftp://example.com")
		if _, err := loadConfig(); err == nil {
			t.Fatalf("expected error for non-http scheme")
		}
	})
}

func TestAdminEndpointsAndSeparation(t *testing.T) {
	var ready atomic.Bool
	admin := newAdminMux(&ready)

	rec := httptest.NewRecorder()
	admin.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("/healthz = %d, want 204", rec.Code)
	}

	rec = httptest.NewRecorder()
	admin.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("/readyz when not ready = %d, want 503", rec.Code)
	}

	ready.Store(true)
	rec = httptest.NewRecorder()
	admin.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("/readyz when ready = %d, want 204", rec.Code)
	}

	// MCP mux must not serve /healthz or /readyz.
	mcpMux := newMCPMux(&personalmcp.Reader{}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	for _, path := range []string{"/healthz", "/readyz"} {
		rec = httptest.NewRecorder()
		mcpMux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("mcp mux %s = %d, want 404", path, rec.Code)
		}
	}
}

func TestActorJWTIntegration(t *testing.T) {
	const allowedAtespace = "factory-discord-agent"
	const audience = "personal-mcp"

	key, err := rsa.GenerateKey(rand.Reader, 3072)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	var issuer string
	discovery := http.NewServeMux()
	discovery.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": issuer, "jwks_uri": issuer + "/keys"})
	})
	discovery.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{{
				"kid": "k1", "alg": "RS256", "kty": "RSA",
				"n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes()),
			}},
		})
	})
	idp := httptest.NewTLSServer(discovery)
	defer idp.Close()
	issuer = idp.URL

	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: idp.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	verifier, err := actorjwt.New(actorjwt.Options{
		Issuer:           issuer,
		Audience:         audience,
		CAFile:           caFile,
		AllowedAtespaces: []string{allowedAtespace},
		Logger:           log,
	})
	if err != nil {
		t.Fatal(err)
	}

	mcpMux := newMCPMux(&personalmcp.Reader{}, verifier, log)

	signToken := func(atespace, aud string) string {
		claims, err := json.Marshal(map[string]any{
			"iss": issuer,
			"aud": aud,
			"exp": time.Now().Add(time.Hour).Unix(),
			"sub": "actor/" + atespace + "/session-1",
			"actor.ate.dev": map[string]string{
				"atespace":  atespace,
				"actorName": "session-1",
				"actorUID":  "uid-1",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		signed := b64([]byte(`{"alg":"RS256","kid":"k1"}`)) + "." + b64(claims)
		digest := sha256.Sum256([]byte(signed))
		sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
		if err != nil {
			t.Fatal(err)
		}
		return signed + "." + b64(sig)
	}

	for _, tc := range []struct {
		name     string
		atespace string
		aud      string
		wantCode int
	}{
		{"allowed caller", allowedAtespace, audience, http.StatusOK},
		{"wrong audience", allowedAtespace, "factory-observe", http.StatusUnauthorized},
		{"disallowed atespace", "other-atespace", audience, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			req.Header.Set("Authorization", "Bearer "+signToken(tc.atespace, tc.aud))
			rec := httptest.NewRecorder()
			mcpMux.ServeHTTP(rec, req)
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d; body = %s", rec.Code, tc.wantCode, rec.Body.String())
			}
			if tc.wantCode == http.StatusOK && !strings.Contains(rec.Body.String(), `"name":"heating_status"`) {
				t.Errorf("tools/list missing heating_status: %s", rec.Body.String())
			}
		})
	}
}
