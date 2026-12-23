package codexchatgpt

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// FuzzTokenResponse checks three properties for every status and body:
//   - A 200 with a refresh token always returns that token.
//   - An expiry always survives the round trip through the grant Secret.
//   - An error never contains the refresh token that the request presented.
func FuzzTokenResponse(f *testing.F) {
	for _, body := range []string{
		`{"id_token":"i","access_token":"a","refresh_token":"r","expires_in":864000}`,
		`{"access_token":"e.eyJleHAiOjQxMDI0NDQ4MDAwfQ.s","refresh_token":"r"}`,
		`{"access_token":"e.eyJleHAiOjE3OTgwMDAwMDAwMDB9.s","refresh_token":"r","expires_in":"x"}`,
		`{"refresh_token":"r","expires_in":1e400,"id_token":[]}`,
		`{"error":{"code":"refresh_token_reused","message":"rt_live1token"}}`,
		`{"error":"rt_live1token","code":"invalid_grant"}`,
		`{"code":"rt_live1token"}`,
		`null`, `[]`, `{`,
	} {
		f.Add(true, []byte(body))
		f.Add(false, []byte(body))
	}
	f.Fuzz(func(t *testing.T, ok bool, body []byte) {
		status := http.StatusUnauthorized
		if ok {
			status = http.StatusOK
		}
		got, err := answering(status, bytes.NewReader(body)).RefreshToken(t.Context(), "rt_live1token")
		if err != nil && strings.Contains(err.Error(), "rt_live1token") {
			t.Fatalf("error repeats the credential: %v", err)
		}
		if !ok {
			if err == nil {
				t.Fatal("a refused request returned tokens")
			}
			return
		}
		var sent struct {
			Refresh any `json:"refresh_token"`
		}
		_ = json.Unmarshal(body, &sent)
		if want, _ := sent.Refresh.(string); want != "" && (err != nil || got.RefreshToken != want) {
			t.Fatalf("lost the rotated token %q: got %q, %v", want, got.RefreshToken, err)
		}
		if err != nil {
			return
		}
		if (got.AccessToken == "") != got.ExpiresAt.IsZero() {
			t.Fatalf("access token %q has expiry %s", got.AccessToken, got.ExpiresAt)
		}
		stored := got.ExpiresAt.UTC().Format(time.RFC3339Nano)
		if read, err := time.Parse(time.RFC3339Nano, stored); err != nil || !read.Equal(got.ExpiresAt) {
			t.Fatalf("expiry %q reads back as %s, %v", stored, read, err)
		}
	})
}
