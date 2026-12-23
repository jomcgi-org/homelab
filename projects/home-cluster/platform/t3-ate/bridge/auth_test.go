package bridge

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestOnlyCallersWithCredentialsPass(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	bearer := AuthConfig{Mode: AuthModeBearer, TokenFile: file}
	header := AuthConfig{Mode: AuthModeHeader, UserHeader: "X-User", GroupsHeader: "X-Groups"}
	for _, tc := range []struct {
		name  string
		cfg   AuthConfig
		token string // in the token file
		send  http.Header
		want  *Principal // nil: refused
	}{
		{"no authentication", AuthConfig{}, "", nil, &Principal{}},
		{"the token", bearer, "secret\n", http.Header{"Authorization": {"bearer  secret "}}, &Principal{}},
		{"another token", bearer, "secret", http.Header{"Authorization": {"Bearer secre"}}, nil},
		{"no token", bearer, "secret", nil, nil},
		{"another scheme", bearer, "secret", http.Header{"Authorization": {"Basic secret"}}, nil},
		{"no scheme", bearer, "secret", http.Header{"Authorization": {"secret"}}, nil},
		{"an empty token for an empty file", bearer, " \n", http.Header{"Authorization": {"Bearer "}}, nil},
		{"a user", header, "", http.Header{"X-User": {" joe "}, "X-Groups": {"a, ,b"}}, &Principal{Subject: "joe", Groups: []string{"a", "b"}}},
		{"groups that are not configured", AuthConfig{Mode: AuthModeHeader, UserHeader: "X-User"}, "", http.Header{"X-User": {"joe"}, "X-Groups": {"a"}}, &Principal{Subject: "joe"}},
		{"groups without a user", header, "", http.Header{"X-Groups": {"a"}}, nil},
		{"a user without a name", header, "", http.Header{"X-User": {" "}}, nil},
		{"a second user", header, "", http.Header{"X-User": {"joe", "mallory"}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(file, []byte(tc.token), 0o600); err != nil {
				t.Fatal(err)
			}
			auth, err := NewAuthenticator(tc.cfg)
			if err != nil {
				t.Fatal(err)
			}
			var got *Principal
			next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				if p, ok := PrincipalFromContext(r.Context()); ok {
					got = &p
				}
			})
			req := httptest.NewRequest(http.MethodGet, "/v1/agents", nil)
			if tc.send != nil {
				req.Header = tc.send
			}
			rec := httptest.NewRecorder()
			AuthMiddleware(auth, slog.New(slog.DiscardHandler), next).ServeHTTP(rec, req)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("the handler sees %+v, want %+v", got, tc.want)
			}
			if refused := rec.Code == http.StatusUnauthorized; refused != (tc.want == nil) {
				t.Errorf("HTTP %d %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestOnlyHealthRoutesNeedNoCredentials(t *testing.T) {
	svc, err := NewService(testConfig(), nil, &DirectATETurnRunner{}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler := HandlerWithAuth(svc, &TrustedHeaderAuthenticator{UserHeader: "X-User"})
	for path, want := range map[string]int{
		"/healthz":     http.StatusOK,
		"/readyz":      http.StatusOK,
		"/healthz/":    http.StatusUnauthorized,
		"/v1/agents":   http.StatusUnauthorized,
		"/v1/threads":  http.StatusUnauthorized,
		"/not-a-route": http.StatusUnauthorized,
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != want {
			t.Errorf("%s: HTTP %d, want %d", path, rec.Code, want)
		}
		field := `"status"`
		if want == http.StatusUnauthorized {
			field = `"unauthorized"`
		}
		if body := rec.Body.String(); !strings.Contains(body, field) || strings.Contains(body, "X-User") {
			t.Errorf("%s: a stranger gets %s", path, body)
		}
	}
}

func TestIncompleteAuthenticationIsRefused(t *testing.T) {
	for _, cfg := range []AuthConfig{
		{Mode: AuthModeBearer, TokenFile: " "},
		{Mode: AuthModeHeader, UserHeader: " "},
		{Mode: "oidc", TokenFile: "token", UserHeader: "X-User"},
	} {
		if auth, err := NewAuthenticator(cfg); err == nil {
			t.Errorf("%+v starts the bridge with %T", cfg, auth)
		}
	}
	missing := &BearerFileAuthenticator{Path: filepath.Join(t.TempDir(), "token")}
	req := httptest.NewRequest(http.MethodGet, "/v1/agents", nil)
	req.Header.Set("Authorization", "Bearer x")
	if _, err := missing.Authenticate(req); err == nil {
		t.Error("a bridge that cannot read its token accepts a caller")
	}
}
