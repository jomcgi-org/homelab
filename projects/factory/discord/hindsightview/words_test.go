package hindsightview

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A member reads plain words, and no word of the store or of the sign-in.
func TestAMemberReadsPlainWords(t *testing.T) {
	srv, _ := newFakeServer(t, (&bank{}).ServeHTTP)
	h := NewHandler(newTestClient(srv.URL), quiet(), members)
	for _, path := range []string{"/", "/" + homelab + "/"} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set(GroupsHeader, "discord-"+homelab)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		body := strings.ToLower(w.Body.String())
		if w.Code != http.StatusOK || !strings.Contains(body, "what bosun remembers") {
			t.Fatalf("%s: HTTP %d, %s", path, w.Code, body)
		}
		for _, word := range []string{"bank", "entit", "ingested", "allowlisted", "authentik", "hindsight"} {
			if strings.Contains(body, word) {
				t.Errorf("%s has the word %q: %s", path, word, body)
			}
		}
	}
}

func TestTheRootPageShowsTheLastChange(t *testing.T) {
	srv, _ := newFakeServer(t, (&bank{}).ServeHTTP)
	opts := members
	opts.Now = func() time.Time { return time.Date(2026, 12, 24, 23, 30, 0, 0, time.FixedZone("", -3600)) }
	h := NewHandler(newTestClient(srv.URL), quiet(), opts)
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set(GroupsHeader, "discord-"+homelab)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	for _, words := range []string{"Last change 22 December<", "Read from the store on 25 December, 00:30 UTC."} {
		if !strings.Contains(w.Body.String(), words) {
			t.Errorf("no %q in %s", words, w.Body.String())
		}
	}
}

func TestDaysAndNumbers(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	for raw, want := range map[string]string{
		"2026-12-22T10:00:00Z":       "22 December",
		"2026-12-22T23:30:00-01:00":  "23 December",
		"2026-12-22T10:00:00.123456": "22 December",
		"2025-03-01T10:00:00Z":       "1 March 2025",
		"yesterday":                  "",
		"":                           "",
	} {
		if got := dayOf(raw, now); got != want {
			t.Errorf("dayOf(%q) = %q, want %q", raw, got, want)
		}
	}
	for n, want := range map[int]string{0: "0", 999: "999", 1000: "1,000", 2310: "2,310", 1234567: "1,234,567"} {
		if got := number(n); got != want {
			t.Errorf("number(%d) = %q, want %q", n, got, want)
		}
	}
}
