package main

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/observe"
)

func TestRepositoryAdmission(t *testing.T) {
	const actor = "factory-r-homelab"
	const audience = "factory-observe-repository"
	key, err := rsa.GenerateKey(rand.Reader, 3072)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	var issuer string
	discovery := http.NewServeMux()
	discovery.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"issuer": issuer, "jwks_uri": issuer + "/keys"})
	})
	discovery.HandleFunc("/keys", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{"kid": "test", "alg": "RS256", "kty": "RSA", "n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes())}}})
	})
	idp := httptest.NewTLSServer(discovery)
	defer idp.Close()
	issuer = idp.URL
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: idp.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ACTOR_JWT_CA_FILE", ca)
	t.Setenv("ACTOR_JWT_ISSUER", issuer)
	t.Setenv("REPOSITORY_CI_LOG_ATESPACES", "")
	for _, tc := range []struct {
		configured, space, aud string
		status, guidanceStatus int
	}{
		{"", actor, audience, 404, 404}, {actor, actor, audience, 200, 403}, {actor, actor, "factory-observe", 401, 401}, {actor, "other", audience, 401, 401},
	} {
		t.Run(tc.configured+"/"+tc.space+"/"+tc.aud, func(t *testing.T) {
			t.Setenv("OBSERVE_READ_ATESPACES", tc.configured)
			mux := http.NewServeMux()
			if err := registerRepository(t.Context(), mux, &observe.Reader{}, slog.Default(), nil, nil); err != nil {
				t.Fatal(err)
			}
			claims, err := json.Marshal(map[string]any{"iss": issuer, "aud": tc.aud, "exp": time.Now().Add(time.Hour).Unix(), "sub": "actor/" + tc.space + "/session", "actor.ate.dev": map[string]string{"atespace": tc.space, "actorName": "session", "actorUID": "uid-session"}})
			if err != nil {
				t.Fatal(err)
			}
			signed := b64([]byte(`{"alg":"RS256","kid":"test"}`)) + "." + b64(claims)
			digest := sha256.Sum256([]byte(signed))
			sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", "/repository/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			req.Header.Set("Authorization", "Bearer "+signed+"."+b64(sig))
			res := httptest.NewRecorder()
			mux.ServeHTTP(res, req)
			if res.Code != tc.status || (res.Code == 200 && !strings.Contains(res.Body.String(), `"name":"metrics"`)) {
				t.Fatalf("status %d body %s", res.Code, res.Body.String())
			}
			guidance := httptest.NewRequest("POST", "/tool-guidance/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			guidance.Header.Set("Authorization", req.Header.Get("Authorization"))
			res = httptest.NewRecorder()
			mux.ServeHTTP(res, guidance)
			if res.Code != tc.guidanceStatus {
				t.Errorf("guidance status = %d, want %d", res.Code, tc.guidanceStatus)
			}
		})
	}
}
