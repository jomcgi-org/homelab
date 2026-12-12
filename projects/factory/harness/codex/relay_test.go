package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGitHubPolicy(t *testing.T) {
	for _, tc := range []struct {
		method, host string
		status       int
	}{
		{"GET", "github.com", 200},
		{"HEAD", "api.github.com", 200},
		{"GET", "raw.githubusercontent.com", 200},
		{"POST", "github.com", 403},
		{"GET", "example.org", 403},
	} {
		t.Run(tc.method+"-"+tc.host, func(t *testing.T) {
			handler := hostHandler(&url.URL{}, "reads.test:8080", transportFunc(func(r *http.Request) (*http.Response, error) {
				if tc.status != 200 || r.Method != tc.method || r.URL.String() != "http://reads.test:8080/"+tc.host+"/resource" {
					t.Fatalf("unexpected upstream request %s %s", r.Method, r.URL)
				}
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("ok"))}, nil
			}))
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(tc.method, "/"+tc.host+"/resource", nil))
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d", w.Code, tc.status)
			}
		})
	}
}
