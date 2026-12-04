package main

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestSequence(t *testing.T) {
	var calls []string
	client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.Method+" "+r.URL.RequestURI())
		body := `{"items":[{"metadata":{"resourceVersion":"43"},"spec":{"source":{"targetRevision":"HEAD"},"syncPolicy":{"automated":{}}},"status":{"sync":{"revision":"abc"}}}]}`
		if strings.HasSuffix(r.URL.Path, "/manifests") {
			body = `{"manifests":["{\"kind\":\"ConfigMap\"}"]}`
		}
		if r.Method == "POST" {
			var payload struct {
				Revision string
				Infos    []struct{ Name, Value string }
			}
			if json.NewDecoder(r.Body).Decode(&payload) != nil || payload.Revision != "" || len(payload.Infos) != 1 || payload.Infos[0].Value != "43" {
				t.Fatal("unbound sync request")
			}
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	defer func() { client.Transport = nil }()
	path := api + "app"
	a := application{}
	a.Metadata.ResourceVersion = "42"
	if err := heal(path, "abc", a, 1); err != nil {
		t.Fatal(err)
	}
	a.Status.Sync.Revision = "abc"
	a.Spec.Source.TargetRevision = "HEAD"
	a.Spec.SyncPolicy.Automated = &struct{ Enabled *bool }{}
	a.Operation = new(json.RawMessage)
	if err := heal(path, "abc", a, 2); err != nil {
		t.Fatal(err)
	}
	want := []string{"GET /api/v1/applications/app?refresh=hard", "GET /api/v1/applications/app/manifests?revision=abc", "DELETE /api/v1/applications/app/operation", "GET /api/v1/applications?appNamespace=argocd&name=app", "GET /api/v1/applications/app/manifests?revision=abc", "POST /api/v1/applications/app/sync"}
	if !reflect.DeepEqual(calls, want) {
		t.Fatal(calls)
	}
}

func TestRevisionBudget(t *testing.T) {
	h := history{Budgets: map[string]budget{}}
	now := time.Now()
	for i := 1; i <= 3; i++ {
		b, ok := reserve(h.Budgets["a"], now)
		if !ok || b.Tries != i {
			t.Fatal(b)
		}
		h.Budgets["a"] = b
		if _, ok := reserve(b, now); ok {
			t.Fatal("no backoff")
		}
		now = b.Next
	}
	if _, ok := reserve(h.Budgets["a"], now); ok {
		t.Fatal("fourth attempt")
	}
	if b, ok := reserve(h.Budgets["b"], now); !ok || b.Tries != 1 {
		t.Fatal(b)
	}
}

func TestUnsafeManifest(t *testing.T) {
	a := application{}
	a.Metadata.ResourceVersion = "42"
	a.Status.Sync.Revision = "abc"
	client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if !strings.HasSuffix(r.URL.Path, "/manifests") {
			t.Fatal(r.URL)
		}
		data, _ := json.Marshal(map[string][]string{"manifests": {`{"kind":"Job","metadata":{"annotations":{"argocd.argoproj.io/sync-options":"Replace=true,Force=true"}}}`}})
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})
	defer func() { client.Transport = nil }()
	if err := heal(api+"app", "abc", a, 2); err == nil {
		t.Fatal("unsafe Job accepted")
	}
}

func TestMultiSourcePreflight(t *testing.T) {
	a := application{}
	a.Metadata.ResourceVersion = "42"
	a.Spec.Sources = make([]source, 2)
	a.Status.Sync.Revisions = []string{"abc", "def"}
	client.Transport = transport(func(*http.Request) (*http.Response, error) {
		t.Fatal("multi-source request reached server")
		return nil, nil
	})
	defer func() { client.Transport = nil }()
	if err := heal(api+"app", a.revision(), a, 2); err == nil {
		t.Fatal("multi-source render accepted")
	}
}

func TestTerminationRechecksChangedOptions(t *testing.T) {
	a := application{}
	a.Metadata.ResourceVersion = "1"
	a.Status.Sync.Revision = "abc"
	a.Operation = new(json.RawMessage)
	client.Transport = transport(func(req *http.Request) (*http.Response, error) {
		body := ""
		switch {
		case strings.HasSuffix(req.URL.Path, "/manifests"):
			body = `{"manifests":["{\"kind\":\"Job\"}"]}`
		case req.Method == "DELETE":
		case req.Method == "GET":
			body = `{"items":[{"metadata":{"resourceVersion":"2"},"status":{"sync":{"revision":"abc"}},"spec":{"syncPolicy":{"syncOptions":["Force=true"]}}}]}`
		default:
			t.Fatal("sync after config changed")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	defer func() { client.Transport = nil }()
	if err := heal(api+"app", "abc", a, 2); err == nil {
		t.Fatal("expected preflight refusal")
	}
}
