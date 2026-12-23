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
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
)

// homelabAtespace is the one caller that deploy/application.yaml admits.
const homelabAtespace = "discord-1501965852042330302"

func setValidConfig(t *testing.T) {
	t.Helper()
	t.Setenv("ADDR", "")
	t.Setenv("ADMIN_ADDR", "")
	t.Setenv("ACTOR_JWT_CA_FILE", "")
	t.Setenv("HOME_ASSISTANT_URL", "http://127.0.0.1:8123")
	t.Setenv("HOME_ASSISTANT_TOKEN", "test-token")
	t.Setenv("ACTOR_JWT_ISSUER", "https://idp.example")
	t.Setenv("ACTOR_JWT_AUDIENCE", "personal-mcp")
	t.Setenv("ACTOR_JWT_ATESPACES", homelabAtespace)
	t.Setenv("GRIMOIRE_DATABASE_URL", "")
}

func TestLoadConfigValidation(t *testing.T) {
	t.Run("valid defaults", func(t *testing.T) {
		setValidConfig(t)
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
			setValidConfig(t)
			t.Setenv(missing, "")
			if _, err := loadConfig(); err == nil {
				t.Fatalf("expected error when %s is empty", missing)
			}
		})
	}

	t.Run("invalid HOME_ASSISTANT_URL scheme", func(t *testing.T) {
		setValidConfig(t)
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
	mcpMux, err := newMCPMux(config{}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/healthz", "/readyz"} {
		rec = httptest.NewRecorder()
		mcpMux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("mcp mux %s = %d, want 404", path, rec.Code)
		}
	}
}

// invariant: HOME-1936-1
func TestActorJWTIntegration(t *testing.T) {
	setValidConfig(t)
	t.Setenv("GRIMOIRE_DATABASE_URL", "postgres://campaign_reader@db.example/grimoire")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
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
		AllowedAtespaces: cfg.Atespaces,
		Logger:           log,
	})
	if err != nil {
		t.Fatal(err)
	}

	mcpMux, err := newMCPMux(cfg, verifier, log)
	if err != nil {
		t.Fatal(err)
	}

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
		{"homelab server", homelabAtespace, audience, http.StatusOK},
		{"wrong audience", homelabAtespace, "factory-observe", http.StatusUnauthorized},
		// Every other Bosun pool, with a valid token for this audience.
		{"shared agent pool", "factory-discord-agent", audience, http.StatusUnauthorized},
		{"operator pool", "factory-discord-operator", audience, http.StatusUnauthorized},
		{"explorer pool", "discord-explorer", audience, http.StatusUnauthorized},
		{"unsafe pool", "discord-unsafe", audience, http.StatusUnauthorized},
		// The atespace that each other Discord server would get.
		{"server 185442367703220224", "discord-185442367703220224", audience, http.StatusUnauthorized},
		{"server 1290668195249917964", "discord-1290668195249917964", audience, http.StatusUnauthorized},
		{"server 1512814732392927463", "discord-1512814732392927463", audience, http.StatusUnauthorized},
		{"server 1579434484175208529", "discord-1579434484175208529", audience, http.StatusUnauthorized},
		{"longer server ID", homelabAtespace + "0", audience, http.StatusUnauthorized},
		{"factory coder", "factory-r-homelab", audience, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			req.Header.Set("Authorization", "Bearer "+signToken(tc.atespace, tc.aud))
			rec := httptest.NewRecorder()
			mcpMux.ServeHTTP(rec, req)
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d; body = %s", rec.Code, tc.wantCode, rec.Body.String())
			}
			for _, tool := range []string{"heating_status", "campaign_sessions"} {
				if listed := strings.Contains(rec.Body.String(), `"name":"`+tool+`"`); listed != (tc.wantCode == http.StatusOK) {
					t.Errorf("tools/list names %s: %v; body = %s", tool, listed, rec.Body.String())
				}
			}
		})
	}
}

func TestLoadConfigBoundaries(t *testing.T) {
	setValidConfig(t)
	for _, tc := range []struct{ name, key, value, want string }{
		{"malformed escape", "HOME_ASSISTANT_URL", "https://example.invalid/%zz", "HOME_ASSISTANT_URL must be an http or https URL"},
		{"missing host", "HOME_ASSISTANT_URL", "http:///api", "HOME_ASSISTANT_URL must be an http or https URL"},
		{"blank token", "HOME_ASSISTANT_TOKEN", " \t ", "HOME_ASSISTANT_TOKEN is required"},
		{"empty allowlist entries", "ACTOR_JWT_ATESPACES", " ,\t,, ", "ACTOR_JWT_ATESPACES is required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)
			if _, err := loadConfig(); err == nil || err.Error() != tc.want {
				t.Fatalf("loadConfig() error = %v, want %q", err, tc.want)
			}
		})
	}

	t.Run("spaced overrides", func(t *testing.T) {
		t.Setenv("ADDR", " :8001 ")
		t.Setenv("ADMIN_ADDR", "\t:9001 ")
		t.Setenv("ACTOR_JWT_ATESPACES", ", first, , second ,")
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Addr != ":8001" || cfg.AdminAddr != ":9001" || !slices.Equal(cfg.Atespaces, []string{"first", "second"}) {
			t.Errorf("unexpected addresses or allowlist: %q, %q, %q", cfg.Addr, cfg.AdminAddr, cfg.Atespaces)
		}
	})
}

func TestRunHidesAnInvalidDatabaseURL(t *testing.T) {
	setValidConfig(t)
	// Invalid listen addresses also keep a regression from starting a server.
	t.Setenv("ADDR", "invalid")
	t.Setenv("ADMIN_ADDR", "invalid")
	t.Setenv("GRIMOIRE_DATABASE_URL", " postgres://campaign_reader:hunter2@db.example:port/grimoire ")
	if err := run(slog.New(slog.NewTextHandler(io.Discard, nil))); err == nil || err.Error() != "GRIMOIRE_DATABASE_URL: not a valid PostgreSQL URL" {
		t.Fatalf("run() error = %v, want one that hides the URL", err)
	}
}

func TestRunRejectsInvalidCA(t *testing.T) {
	setValidConfig(t)
	// Invalid listen addresses also keep a regression from starting a server.
	t.Setenv("ADDR", "invalid")
	t.Setenv("ADMIN_ADDR", "invalid")
	t.Setenv("ACTOR_JWT_ISSUER", "://invalid")
	ca := filepath.Join(t.TempDir(), "ca.pem")
	t.Setenv("ACTOR_JWT_CA_FILE", " "+ca+" ")
	if err := os.WriteFile(ca, []byte("invalid PEM"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(slog.New(slog.NewTextHandler(io.Discard, nil))); err == nil || err.Error() != "actor JWT CA file holds no certificates" {
		t.Fatalf("run() error = %v, want invalid CA contents", err)
	}
}
