package codexchatgpt

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/provider"
)

func TestDeviceFlowAndExchange(t *testing.T) {
	polls := 0
	// Forward-declared so the handler closure can reference the server's own
	// URL (the exchange body embeds it as the redirect_uri).
	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/accounts/deviceauth/usercode":
			json.NewEncoder(w).Encode(map[string]any{"device_auth_id": "id", "user_code": "code", "interval": "1", "expires_in": "900"})
		case "/api/accounts/deviceauth/token":
			polls++
			if polls < 2 {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			json.NewEncoder(w).Encode(map[string]string{"authorization_code": "auth", "code_verifier": "verifier"})
		case "/oauth/token":
			body, _ := io.ReadAll(r.Body)
			want := "grant_type=authorization_code&code=auth&redirect_uri=" + url.QueryEscape(ts.URL+"/deviceauth/callback") + "&client_id=" + ClientID + "&code_verifier=verifier"
			if string(body) != want {
				t.Fatalf("exchange body = %q, want %q", body, want)
			}
			form, err := url.ParseQuery(string(body))
			if err != nil {
				t.Fatal(err)
			}
			if form.Get("grant_type") != "authorization_code" || form.Get("code_verifier") != "verifier" {
				t.Fatalf("bad exchange form: %v", form)
			}
			if form.Get("redirect_uri") != ts.URL+"/deviceauth/callback" || form.Get("code_challenge_method") != "" {
				t.Fatalf("bad device exchange form: %v", form)
			}
			json.NewEncoder(w).Encode(map[string]string{"id_token": "id-token", "access_token": "e.eyJleHAiOjQxMDI0NDQ4MDAwfQ.s", "refresh_token": "refresh"})
		}
	}))
	defer ts.Close()
	c := &Adapter{Issuer: ts.URL, HTTPClient: ts.Client()}
	device, err := c.StartDeviceFlow(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	auth, err := c.PollForAuthorization(context.Background(), device)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := c.ExchangeCode(context.Background(), auth)
	if err != nil || tok.RefreshToken != "refresh" {
		t.Fatalf("exchange = %+v, %v", tok, err)
	}
}

func TestRefreshTokenReused(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "refresh_token_reused"})
	}))
	defer ts.Close()
	c := &Adapter{Issuer: ts.URL, HTTPClient: ts.Client()}
	_, err := c.RefreshToken(context.Background(), "old")
	if err == nil || !strings.Contains(err.Error(), "refresh_token_reused") {
		t.Fatalf("error = %v", err)
	}
}

func TestInvalidGrantErrorsRequireLogin(t *testing.T) {
	for _, responseError := range []string{"invalid_grant", "expired_token"} {
		t.Run(responseError, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": responseError})
			}))
			defer ts.Close()
			c := &Adapter{Issuer: ts.URL, HTTPClient: ts.Client()}
			_, err := c.RefreshToken(context.Background(), "dead")
			if !errors.Is(err, provider.ErrInvalidGrant) {
				t.Fatalf("error = %v, want ErrInvalidGrant", err)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// answering returns an adapter whose token endpoint gives one fixed response.
func answering(status int, body io.Reader) *Adapter {
	return &Adapter{HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(body), Request: r}, nil
	})}}
}

func TestRefusedRefreshIsClassified(t *testing.T) {
	// auth.openai.com sends this object: https://github.com/openai/codex/issues/19803.
	object := func(code string) string {
		return `{"error":{"message":"Please try signing in again.","type":"invalid_request_error","param":null,"code":"` + code + `"}}`
	}
	for _, tc := range []struct {
		name, body string
		want       error
	}{
		{"object reused", object("refresh_token_reused"), provider.ErrRefreshTokenReused},
		{"object expired", object("refresh_token_expired"), provider.ErrInvalidGrant},
		{"object invalidated", object("refresh_token_invalidated"), provider.ErrInvalidGrant},
		{"object invalid grant", object("invalid_grant"), provider.ErrInvalidGrant},
		{"object in upper case", object("REFRESH_TOKEN_REUSED"), provider.ErrRefreshTokenReused},
		{"string reused", `{"error":"refresh_token_reused"}`, provider.ErrRefreshTokenReused},
		{"string expired", `{"error":"refresh_token_expired"}`, provider.ErrInvalidGrant},
		{"string invalidated", `{"error":"refresh_token_invalidated"}`, provider.ErrInvalidGrant},
		{"code beside the error", `{"code":"refresh_token_reused","message":"m"}`, provider.ErrRefreshTokenReused},
		{"code after an error text", `{"error":"Token already used.","code":"refresh_token_reused"}`, provider.ErrRefreshTokenReused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := answering(http.StatusUnauthorized, strings.NewReader(tc.body)).RefreshToken(t.Context(), "old")
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestOtherTokenFailureStaysTransient(t *testing.T) {
	for _, tc := range []struct {
		status     int
		body, want string
	}{
		{http.StatusServiceUnavailable, `{"error":{"code":"server_error"}}`, "oauth token request returned HTTP 503: server_error"},
		{http.StatusServiceUnavailable, `{"error":{"code":"invalid_grant"}}`, "oauth token request returned HTTP 503: invalid_grant"},
		{http.StatusBadRequest, `{"error":"invalid_request"}`, "oauth token request returned HTTP 400: invalid_request"},
		{http.StatusBadGateway, `<html>`, "oauth token request returned HTTP 502"},
		{http.StatusUnauthorized, `{"error":{"type":"invalid_grant","code":null}}`, "oauth token request returned HTTP 401"},
		{http.StatusBadRequest, `{"error":"unknown refresh_token live-refresh-token"}`, "oauth token request returned HTTP 400"},
		{http.StatusOK, `{}`, "oauth token response holds no token"},
		{http.StatusOK, `null`, "oauth token response holds no token"},
		{http.StatusOK, `{"error":"server_error"}`, "oauth token response holds no token"},
		{http.StatusOK, `{"id_token":"I","expires_in":864000}`, "oauth token response holds no token"},
		{http.StatusOK, `<html>`, "oauth token response holds no token"},
	} {
		t.Run(fmt.Sprint(tc.status, tc.body), func(t *testing.T) {
			got, err := answering(tc.status, strings.NewReader(tc.body)).RefreshToken(t.Context(), "live-refresh-token")
			if err == nil || err.Error() != tc.want || got != (provider.TokenResponse{}) {
				t.Fatalf("response = %+v, error = %v, want %q", got, err, tc.want)
			}
			if errors.Is(err, provider.ErrInvalidGrant) || errors.Is(err, provider.ErrRefreshTokenReused) {
				t.Fatalf("error %v blocks a grant that can still refresh", err)
			}
		})
	}
}

// The provider already consumed the old refresh token when it sends a 200.
func TestRotatedTokenSurvivesAnUnreadableField(t *testing.T) {
	jwt := func(claims string) string { return "e." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".s" }
	soon := time.Now().Add(time.Hour).Truncate(time.Second)
	for _, tc := range []struct {
		name, access, fields string
		life                 time.Duration
	}{
		{"opaque token", "opaque", ``, unknownTokenLife},
		{"null expires_in", "opaque", `,"expires_in":null`, unknownTokenLife},
		{"empty expires_in", "opaque", `,"expires_in":""`, unknownTokenLife},
		{"zero expires_in", "opaque", `,"expires_in":0`, unknownTokenLife},
		{"negative expires_in", "opaque", `,"expires_in":-1`, unknownTokenLife},
		{"expires_in in milliseconds", "opaque", `,"expires_in":864000000`, unknownTokenLife},
		{"overflowing expires_in", "opaque", `,"expires_in":1e400`, unknownTokenLife},
		{"object expires_in", "opaque", `,"expires_in":{}`, unknownTokenLife},
		{"text expires_in", "opaque", `,"expires_in":"3600"`, time.Hour},
		{"fractional expires_in", "opaque", `,"expires_in":3600.5`, time.Hour},
		{"id_token of the wrong type", "opaque", `,"expires_in":3600,"id_token":{}`, time.Hour},
		{"error beside the tokens", "opaque", `,"expires_in":3600,"error":{"code":1}`, time.Hour},
		{"fractional exp", jwt(fmt.Sprintf(`{"exp":%d.5}`, soon.Unix())), ``, time.Hour},
		{"padded JWT", strings.TrimSuffix(jwt(fmt.Sprintf(`{"exp":%d}`, soon.Unix())), ".s") + "==.s", ``, time.Hour},
		{"JWT with a damaged payload", "e.!.s", ``, unknownTokenLife},
		{"JWT without exp", jwt(`{"sub":"x"}`), ``, unknownTokenLife},
		{"exp in milliseconds", jwt(fmt.Sprintf(`{"exp":%d}`, soon.UnixMilli())), ``, unknownTokenLife},
		{"exp in the far future", jwt(`{"exp":99999999999}`), ``, unknownTokenLife},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"id_token":"identity","access_token":%q,"refresh_token":"next"%s}`, tc.access, tc.fields)
			got, err := answering(http.StatusOK, strings.NewReader(body)).RefreshToken(t.Context(), "old")
			if err != nil || got.RefreshToken != "next" || got.AccessToken != tc.access || got.IDToken != "identity" {
				t.Fatalf("response = %+v, error = %v", got, err)
			}
			if drift := time.Until(got.ExpiresAt) - tc.life; drift < -time.Minute || drift > time.Minute {
				t.Fatalf("token expires in %s, want about %s", time.Until(got.ExpiresAt), tc.life)
			}
		})
	}
}

func TestBrokenConnectionLosesOnlyAnUnfinishedResponse(t *testing.T) {
	reset := errors.New("connection reset")
	cut := func(body string) io.Reader { return io.MultiReader(strings.NewReader(body), iotest.ErrReader(reset)) }
	if got, err := answering(http.StatusOK, cut(`{"refresh_token":"next"}`)).RefreshToken(t.Context(), "old"); err != nil || got.RefreshToken != "next" {
		t.Errorf("response = %+v, error = %v, want the rotated token", got, err)
	}
	if _, err := answering(http.StatusOK, cut(`{"refresh_token":"ne`)).RefreshToken(t.Context(), "old"); !errors.Is(err, reset) {
		t.Errorf("error = %v, want %v", err, reset)
	}
	offline := &Adapter{HTTPClient: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, reset })}}
	if _, err := offline.RefreshToken(t.Context(), "old"); !errors.Is(err, reset) {
		t.Errorf("error = %v, want %v", err, reset)
	}
}

func TestTokenResponseSizeIsBounded(t *testing.T) {
	body := &spaces{left: 8 << 20}
	if _, err := answering(http.StatusBadGateway, body).RefreshToken(t.Context(), "old"); err == nil {
		t.Fatal("a 502 returned tokens")
	}
	if read := 8<<20 - body.left; read > 2<<20 {
		t.Fatalf("read %d MiB of one response", read>>20)
	}
}

// spaces yields left spaces, then ends.
type spaces struct{ left int }

func (s *spaces) Read(p []byte) (int, error) {
	if s.left == 0 {
		return 0, io.EOF
	}
	n := copy(p, strings.Repeat(" ", min(len(p), s.left)))
	s.left -= n
	return n, nil
}
