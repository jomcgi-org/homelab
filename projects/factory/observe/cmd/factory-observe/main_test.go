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
	t.Run("invalid authorization", func(t *testing.T) {
		t.Setenv("OBSERVE_READ_ATESPACES", actor)
		mux := http.NewServeMux()
		if err := registerRepository(t.Context(), mux, &observe.Reader{}, slog.Default(), nil, nil); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"/repository/mcp", "/tool-guidance/mcp"} {
			for _, header := range []string{"", "Basic abc", "Bearer invalid"} {
				req := httptest.NewRequest("POST", path, nil)
				req.Header.Set("Authorization", header)
				res := httptest.NewRecorder()
				mux.ServeHTTP(res, req)
				if res.Code != http.StatusUnauthorized {
					t.Errorf("%s authorization %q: status %d, want 401", path, header, res.Code)
				}
			}
		}
	})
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

func TestStartupValidation(t *testing.T) {
	for _, key := range []string{"ACTOR_JWT_ATESPACES", "FACTORY_AGENT_ATESPACES", "CI_LOG_ATESPACES", "OBSERVE_READ_ATESPACES", "OBSERVE_NAMESPACES", "PROMETHEUS_URL", "KUBERNETES_SERVICE_HOST"} {
		t.Setenv(key, "")
	}
	for _, tc := range []struct{ name, actors, factory, repository, namespaces, want string }{
		{"empty audience", " , ", "", "", "pods", "ACTOR_JWT_ATESPACES is required"},
		{"overlapping audiences", "one, two", " two ", "", "pods", "FACTORY_AGENT_ATESPACES must not repeat an ACTOR_JWT_ATESPACES entry"},
		{"repository only", "", "", "repo", " , ", "OBSERVE_NAMESPACES is required"},
		{"missing prometheus", "", "factory", "", " , pods ", "PROMETHEUS_URL is required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ACTOR_JWT_ATESPACES", tc.actors)
			t.Setenv("FACTORY_AGENT_ATESPACES", tc.factory)
			t.Setenv("OBSERVE_READ_ATESPACES", tc.repository)
			t.Setenv("OBSERVE_NAMESPACES", tc.namespaces)
			if err := run(slog.Default()); err == nil || err.Error() != tc.want {
				t.Fatalf("run() = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestSQLRowBounds(t *testing.T) {
	login := &observe.FactoryDB{BaseURL: "postgres://localhost"}
	defer login.Close()
	sql := &observe.FactorySQL{Normal: login, Databases: []string{"sample"}}
	for _, tc := range []struct {
		limit int
		param string
	}{
		{-1, "limit"}, {0, "query"}, {1, "query"}, {observe.MaxSQLRows, "query"}, {observe.MaxSQLRows + 1, "limit"},
	} {
		// An empty query lets valid limits reach query validation without dialing Postgres.
		_, err := sql.SQL(t.Context(), "", observe.SQLArgs{Database: "sample", Limit: tc.limit})
		if p, ok := err.(*observe.ParamError); !ok || p.Param != tc.param {
			t.Errorf("limit %d: got %v, want parameter %q", tc.limit, err, tc.param)
		}
	}
}

func TestLogTailBounds(t *testing.T) {
	reader := &observe.Reader{Namespaces: observe.NewNamespaces([]string{"sample"})}
	for _, tc := range []struct {
		tail  int
		param string
	}{
		{-1, "tail"}, {0, "since"}, {1, "since"}, {observe.MaxLogLines, "since"}, {observe.MaxLogLines + 1, "tail"},
	} {
		_, err := reader.Logs(t.Context(), observe.LogsArgs{Namespace: "sample", Pod: "worker", Tail: tc.tail, Since: "24h1ns"})
		if p, ok := err.(*observe.ParamError); !ok || p.Param != tc.param {
			t.Errorf("tail %d: got %v, want parameter %q", tc.tail, err, tc.param)
		}
	}
}
