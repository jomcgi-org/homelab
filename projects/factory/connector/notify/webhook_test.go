package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// rewrite sends every request to the test server, so the client sees a
// Discord URL and the server sees the request.
type rewrite struct{ to *url.URL }

func (r rewrite) RoundTrip(req *http.Request) (*http.Response, error) {
	req.URL.Scheme, req.URL.Host = r.to.Scheme, r.to.Host
	return http.DefaultTransport.RoundTrip(req)
}

func TestWebhookPostsWithoutMentions(t *testing.T) {
	var got map[string]any
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	to, _ := url.Parse(srv.URL)
	file := filepath.Join(t.TempDir(), "webhook-url")
	if err := os.WriteFile(file, []byte("https://discord.com/api/webhooks/1/secret-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := Webhook{File: file, HTTP: &http.Client{Transport: rewrite{to}}}
	if err := w.Post(context.Background(), "hello @everyone"); err != nil {
		t.Fatal(err)
	}
	if path != "/api/webhooks/1/secret-token" || got["content"] != "hello @everyone" || got["flags"] != float64(4) {
		t.Fatalf("path %q body %v", path, got)
	}
	if m, _ := got["allowed_mentions"].(map[string]any); m == nil || len(m["parse"].([]any)) != 0 {
		t.Fatalf("mentions not disabled: %v", got)
	}
}

func TestWebhookRefusesOtherHostsAndHidesURL(t *testing.T) {
	dir := t.TempDir()
	for name, u := range map[string]string{
		"host":   "https://example.com/api/webhooks/1/secret-token",
		"scheme": "http://discord.com/api/webhooks/1/secret-token",
		"path":   "https://discord.com/other/secret-token",
	} {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte(u), 0o600); err != nil {
			t.Fatal(err)
		}
		err := Webhook{File: file}.Post(context.Background(), "x")
		if err == nil || strings.Contains(err.Error(), "secret-token") {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	if err := (Webhook{File: filepath.Join(dir, "missing")}).Post(context.Background(), "x"); err == nil {
		t.Fatal("missing file posted")
	}
	if err := (Webhook{File: filepath.Join(dir, "host")}).Post(context.Background(), strings.Repeat("x", MaxWebhookText+1)); err == nil {
		t.Fatal("over-long content posted")
	}
}

func TestWebhookReportsStatusWithoutURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	to, _ := url.Parse(srv.URL)
	file := filepath.Join(t.TempDir(), "webhook-url")
	if err := os.WriteFile(file, []byte("https://discord.com/api/webhooks/1/secret-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := Webhook{File: file, HTTP: &http.Client{Transport: rewrite{to}}}.Post(context.Background(), "x")
	if err == nil || strings.Contains(err.Error(), "secret-token") || !strings.Contains(err.Error(), "429") {
		t.Fatalf("err = %v", err)
	}
}
