package codexchatgpt

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/provider"
)

const ClientID = "app_EMoamEEZ73f0CkXaXp7hrann"

type Adapter struct {
	HTTPClient *http.Client
	Issuer     string
}

func (c *Adapter) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return http.DefaultClient
}

func (c *Adapter) issuer() string {
	if c.Issuer != "" {
		return strings.TrimRight(c.Issuer, "/")
	}
	return "https://auth.openai.com"
}

func (c *Adapter) StartDeviceFlow(ctx context.Context) (provider.DeviceCodeResponse, error) {
	var out provider.DeviceCodeResponse
	if err := c.postJSON(ctx, "/api/accounts/deviceauth/usercode", map[string]string{"client_id": ClientID}, &out); err != nil {
		return out, err
	}
	if out.VerificationURL == "" {
		out.VerificationURL = c.issuer() + "/codex/device"
	}
	if out.Interval <= 0 {
		out.Interval = 5
	}
	return out, nil
}

func (c *Adapter) PollForAuthorization(ctx context.Context, code provider.DeviceCodeResponse) (provider.AuthorizationCodeResponse, error) {
	var out provider.AuthorizationCodeResponse
	deadline := time.Now().Add(15 * time.Minute)
	interval := time.Duration(code.Interval) * time.Second
	if interval <= 0 {
		interval = 5 * time.Second
	}
	for {
		if time.Now().After(deadline) {
			return out, fmt.Errorf("device authorization timed out")
		}
		resp, err := c.post(ctx, "/api/accounts/deviceauth/token", map[string]string{"device_auth_id": code.DeviceAuthID, "user_code": code.UserCode})
		if err != nil {
			return out, err
		}
		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			return out, readErr
		}
		if resp.StatusCode == http.StatusOK {
			if err := json.Unmarshal(body, &out); err != nil {
				return out, err
			}
			return out, nil
		}
		if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusNotFound {
			return out, fmt.Errorf("device token polling returned %s: %s", resp.Status, strings.TrimSpace(string(body)))
		}
		t := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			t.Stop()
			return out, ctx.Err()
		case <-t.C:
		}
	}
}

func (c *Adapter) ExchangeCode(ctx context.Context, code provider.AuthorizationCodeResponse) (provider.TokenResponse, error) {
	// Keep this order and field set aligned with Codex login/src/server.rs:
	// grant_type, code, redirect_uri, client_id, code_verifier. Device auth does
	// not send code_challenge_method on the token exchange.
	body := "grant_type=authorization_code&code=" + url.QueryEscape(code.AuthorizationCode) +
		"&redirect_uri=" + url.QueryEscape(c.issuer()+"/deviceauth/callback") +
		"&client_id=" + url.QueryEscape(ClientID) +
		"&code_verifier=" + url.QueryEscape(code.CodeVerifier)
	return c.tokenRequestBody(ctx, body)
}

func (c *Adapter) RefreshToken(ctx context.Context, refreshToken string) (provider.TokenResponse, error) {
	return c.tokenRequest(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refreshToken}, "client_id": {ClientID}})
}

func (c *Adapter) tokenRequest(ctx context.Context, values url.Values) (provider.TokenResponse, error) {
	return c.tokenRequestBody(ctx, values.Encode())
}

// tokenRequestBody posts one OAuth form. A 200 can hold the only copy of a
// rotated refresh token, so nothing else in the response can make it fail. The
// error for a refused request quotes only an OAuth code, because an issuer can
// repeat the credential in its text.
func (c *Adapter) tokenRequestBody(ctx context.Context, body string) (provider.TokenResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.issuer()+"/oauth/token", strings.NewReader(body))
	if err != nil {
		return provider.TokenResponse{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return provider.TokenResponse{}, err
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxTokenResponse))
	var wire struct {
		IDToken      string          `json:"id_token"`
		AccessToken  string          `json:"access_token"`
		RefreshToken string          `json:"refresh_token"`
		ExpiresIn    json.RawMessage `json:"expires_in"`
		Error        json.RawMessage `json:"error"`
		Code         json.RawMessage `json:"code"`
	}
	// A field of the wrong type stays empty and the others still decode. A
	// response that is cut or not JSON has no token and no code.
	_ = json.Unmarshal(raw, &wire)
	if resp.StatusCode != http.StatusOK {
		return provider.TokenResponse{}, tokenError(resp.StatusCode, oauthCode(wire.Error, wire.Code))
	}
	if wire.AccessToken == "" && wire.RefreshToken == "" {
		if readErr != nil {
			return provider.TokenResponse{}, readErr
		}
		return provider.TokenResponse{}, errors.New("oauth token response holds no token")
	}
	out := provider.TokenResponse{IDToken: wire.IDToken, AccessToken: wire.AccessToken, RefreshToken: wire.RefreshToken}
	if out.AccessToken != "" {
		out.ExpiresAt = tokenExpiry(wire.ExpiresIn, out.AccessToken, time.Now())
	}
	return out, nil
}

const (
	// maxTokenResponse is far above a real response of a few KiB.
	maxTokenResponse = 1 << 20
	// unknownTokenLife applies when the response tells no usable expiry. Codex
	// refreshes a token at the same age.
	unknownTokenLife = 8 * 24 * time.Hour
	// maxTokenLife rejects an expiry in the wrong unit. The grant Secret cannot
	// give back a year above 9999.
	maxTokenLife = 365 * 24 * time.Hour
)

// tokenError reports ErrInvalidGrant only for a refusal that Codex calls
// permanent too, because the broker then waits for a new device login.
func tokenError(status int, code string) error {
	refused := status == http.StatusBadRequest || status == http.StatusUnauthorized
	switch {
	case code == "":
		return fmt.Errorf("oauth token request returned HTTP %d", status)
	case code == "refresh_token_reused":
		return fmt.Errorf("oauth token request: %w", provider.ErrRefreshTokenReused)
	case code == "refresh_token_expired", code == "refresh_token_invalidated",
		refused && (code == "invalid_grant" || code == "expired_token"):
		return fmt.Errorf("oauth token request: %s: %w", code, provider.ErrInvalidGrant)
	}
	return fmt.Errorf("oauth token request returned HTTP %d: %s", status, code)
}

// codeShape matches an OAuth error code and no credential.
var codeShape = regexp.MustCompile(`^[a-z_]{1,64}$`)

// oauthCode reads {"error":"<code>"}, {"error":{"code":"<code>"}} and
// {"code":"<code>"}, in the order that Codex reads them. auth.openai.com
// answers a refused refresh with the object.
func oauthCode(errorField, codeField json.RawMessage) string {
	var plain, topLevel string
	var object struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(errorField, &plain)
	_ = json.Unmarshal(errorField, &object)
	_ = json.Unmarshal(codeField, &topLevel)
	for _, candidate := range []string{plain, object.Code, topLevel} {
		if code := strings.ToLower(strings.TrimSpace(candidate)); codeShape.MatchString(code) {
			return code
		}
	}
	return ""
}

// tokenExpiry prefers expires_in, a number or a string, over the JWT's exp.
func tokenExpiry(expiresIn json.RawMessage, access string, now time.Time) time.Time {
	seconds, err := strconv.ParseFloat(strings.Trim(string(expiresIn), `"`), 64)
	if err == nil && seconds > 0 && seconds <= maxTokenLife.Seconds() {
		return now.Add(time.Duration(seconds * float64(time.Second)))
	}
	if expiry, ok := jwtExpiry(access); ok && !expiry.After(now.Add(maxTokenLife)) {
		return expiry
	}
	return now.Add(unknownTokenLife)
}

func jwtExpiry(token string) (time.Time, bool) {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return time.Time{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return time.Time{}, false
	}
	var claims struct {
		Exp float64 `json:"exp"`
	}
	// 1e11 seconds is the year 5138, so a larger exp is in milliseconds.
	if json.Unmarshal(raw, &claims) != nil || claims.Exp <= 0 || claims.Exp > 1e11 {
		return time.Time{}, false
	}
	return time.Unix(int64(claims.Exp), 0), true
}

func (c *Adapter) postJSON(ctx context.Context, path string, payload any, out any) error {
	resp, err := c.post(ctx, path, payload)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("oauth request returned %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return json.Unmarshal(body, out)
}

func (c *Adapter) post(ctx context.Context, path string, payload any) (*http.Response, error) {
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.issuer()+path, strings.NewReader(string(b)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.httpClient().Do(req)
}
