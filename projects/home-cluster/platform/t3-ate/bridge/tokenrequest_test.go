package bridge

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestTokenRequestMinterMintsCachesAndRefreshes(t *testing.T) {
	var calls atomic.Int32
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if r.URL.Path != "/api/v1/namespaces/factory/serviceaccounts/factory-connector/token" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer caller-kube-jwt" {
			t.Errorf("auth = %q, want Bearer caller-kube-jwt", r.Header.Get("Authorization"))
		}
		body, _ := io.ReadAll(r.Body)
		var req tokenRequestBody
		if err := json.Unmarshal(body, &req); err != nil {
			t.Fatalf("unmarshal req: %v", err)
		}
		if req.Kind != "TokenRequest" || req.APIVersion != "authentication.k8s.io/v1" {
			t.Errorf("unexpected GVK: %+v", req)
		}
		if len(req.Spec.Audiences) != 1 || req.Spec.Audiences[0] != "kagent-invocation" {
			t.Errorf("audiences = %+v", req.Spec.Audiences)
		}
		if req.Spec.ExpirationSeconds != 600 {
			t.Errorf("expirationSeconds = %d, want 600", req.Spec.ExpirationSeconds)
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": map[string]any{
				"token":               "minted-jwt-" + string(rune('0'+n)),
				"expirationTimestamp": now.Add(10 * time.Minute).Format(time.RFC3339),
			},
		})
	}))
	defer srv.Close()

	tokFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokFile, []byte("caller-kube-jwt\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	minter, err := NewTokenRequestMinter(TokenRequestConfig{
		APIServerURL:    srv.URL,
		CallerTokenFile: tokFile,
		HTTPClient:      srv.Client(),
		Now:             func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewTokenRequestMinter: %v", err)
	}

	src := minter.TokenSource("factory", "factory-connector")
	tok1, err := src.Token()
	if err != nil || tok1 != "minted-jwt-1" {
		t.Fatalf("tok1 = (%q, %v), want (minted-jwt-1, nil)", tok1, err)
	}
	// Still within cache window (5m elapsed < 8m refresh threshold).
	now = now.Add(5 * time.Minute)
	tok2, err := src.Token()
	if err != nil || tok2 != "minted-jwt-1" {
		t.Fatalf("tok2 = (%q, %v), want cached minted-jwt-1", tok2, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}

	// Past refresh threshold (8m elapsed) -> refreshes.
	now = now.Add(4 * time.Minute)
	tok3, err := src.Token()
	if err != nil || tok3 != "minted-jwt-2" {
		t.Fatalf("tok3 = (%q, %v), want minted-jwt-2", tok3, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
}

func TestTokenRequestMinterForbiddenError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"kind":"Status","reason":"Forbidden","message":"serviceaccounts \"other\" is forbidden"}`)
	}))
	defer srv.Close()

	tokFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokFile, []byte("caller-jwt"), 0o600); err != nil {
		t.Fatal(err)
	}

	minter, err := NewTokenRequestMinter(TokenRequestConfig{
		APIServerURL:    srv.URL,
		CallerTokenFile: tokFile,
		HTTPClient:      srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = minter.MintToken(context.Background(), "factory", "other")
	if err == nil || !strings.Contains(err.Error(), "Forbidden") || !strings.Contains(err.Error(), "403") {
		t.Fatalf("err = %v, want 403 Forbidden error", err)
	}
}
