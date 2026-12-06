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

func TestStuckAlertConsumesBudgetAndExportsFailure(t *testing.T) {
	db := database{}
	path := t.TempDir() + "/budget.json"
	client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		body := ""
		switch {
		case r.URL.Path == "/api/v1/query":
			if r.URL.Query().Get("query") != `ALERTS{alertname="ArgoCDAppStuck",alertstate="firing"}` {
				t.Fatal(r.URL)
			}
			body = `{"status":"success","data":{"result":[{"metric":{"name":"grafana"}},{"metric":{"name":"other"}}]}}`
		case r.URL.Path == "/api/v1/applications":
			body = `{"items":[{"metadata":{"name":"grafana","resourceVersion":"42"},"status":{"sync":{"revision":"abc"},"operationState":{"phase":"Running"}}},{"metadata":{"name":"calm"},"status":{"sync":{"revision":"abc","status":"Synced"},"health":{"status":"Healthy"}}}]}`
		default:
			return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	defer func() { client.Transport = nil }()
	for i := 0; i < 4; i++ {
		if err := cycle(db, path); err != nil {
			t.Fatal(err)
		}
		output := metrics.Load().(string)
		if i < 3 && !strings.Contains(output, `argocd_healer_covering{name="grafana"} 1`) {
			t.Fatal("healer stopped covering with attempts left: " + output)
		}
		b := db["grafana"].Budgets["abc"]
		b.Next = time.Time{}
		db["grafana"].Budgets["abc"] = b
	}
	output := metrics.Load().(string)
	for _, want := range []string{
		`argocd_healer_attempts_total{name="grafana"} 3`,
		`argocd_healer_outcomes_total{name="grafana",outcome="failed"} 3`,
		`argocd_healer_gave_up{name="grafana"} 1`,
		`argocd_healer_covering{name="grafana"} 0`,
		`argocd_healer_covering{name="calm"} 1`,
	} {
		if !strings.Contains(output, want) {
			t.Fatal(output)
		}
	}
	// The account cannot read an Application outside the enrollment, so the
	// healer neither touches it nor reports it.
	if db["other"] != nil || strings.Contains(output, `name="other"`) {
		t.Fatal("unenrolled app handled: " + output)
	}
}

func TestRunningHookIsNotTerminated(t *testing.T) {
	a := application{}
	a.Metadata.ResourceVersion = "42"
	a.Status.Sync.Revision = "abc"
	a.Operation = new(json.RawMessage)
	a.Status.OperationState.Phase = "Running"
	a.Status.OperationState.SyncResult.Resources = []struct{ HookType, HookPhase string }{
		{HookType: "PreSync", HookPhase: "Succeeded"},
		{HookType: "PreSync", HookPhase: "Running"},
	}
	client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" {
			t.Fatal("termination requested with a running hook: " + r.Method)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"manifests":["{\"kind\":\"ConfigMap\"}"]}`))}, nil
	})
	defer func() { client.Transport = nil }()
	if err := heal(api+"app", "abc", a, 2); err == nil {
		t.Fatal("running hook terminated")
	}
	// The same operation with only finished hooks is terminated.
	a.Status.OperationState.SyncResult.Resources[1].HookPhase = "Failed"
	if a.activeHook() {
		t.Fatal("finished hooks reported as running")
	}
}
