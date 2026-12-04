package intsectriage

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGitHubAlertsDismissesOnlyAnOpenAlertOfTheAdvisory(t *testing.T) {
	cases := map[string]struct {
		state, ghsa string
		patch, ok   bool
	}{
		"open":      {"open", "GHSA-2345-6789-cfgh", true, true},
		"dismissed": {"dismissed", "GHSA-2345-6789-cfgh", false, true},
		"other":     {"open", "GHSA-aaaa-bbbb-cccc", false, false},
	}
	for name, c := range cases {
		var patched map[string]string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/repos/jomcgi-org/homelab/dependabot/alerts/3" || r.Header.Get("Authorization") != "Bearer tok" {
				t.Errorf("%s: %s %s", name, r.Method, r.URL)
				w.WriteHeader(404)
				return
			}
			switch r.Method {
			case http.MethodGet:
				_ = json.NewEncoder(w).Encode(map[string]any{"state": c.state, "security_advisory": map[string]string{"ghsa_id": c.ghsa}})
			case http.MethodPatch:
				_ = json.NewDecoder(r.Body).Decode(&patched)
				_, _ = w.Write([]byte(`{}`))
			}
		}))
		g := &GitHubAlerts{BaseURL: srv.URL, Repo: "jomcgi-org/homelab", Token: func() (string, error) { return "tok", nil }, Client: srv.Client()}
		err := g.Dismiss(context.Background(), 3, "GHSA-2345-6789-cfgh", "inaccurate", "INTSEC triage (HOME-86): n")
		srv.Close()
		if (err == nil) != c.ok || (patched != nil) != c.patch {
			t.Fatalf("%s: err %v patched %v", name, err, patched)
		}
		if c.patch && (patched["state"] != "dismissed" || patched["dismissed_reason"] != "inaccurate" || patched["dismissed_comment"] != "INTSEC triage (HOME-86): n") {
			t.Fatalf("%s: body %v", name, patched)
		}
	}
}

func TestGitHubAlertsNeedsAToken(t *testing.T) {
	g := &GitHubAlerts{BaseURL: "http://invalid.example", Repo: "o/r", Token: func() (string, error) { return "", nil }, Client: http.DefaultClient}
	if err := g.Dismiss(context.Background(), 3, "GHSA-2345-6789-cfgh", "inaccurate", "c"); err == nil {
		t.Fatal("no error")
	}
}
