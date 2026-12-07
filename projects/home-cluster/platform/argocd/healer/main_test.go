package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// stuckApp is an enrolled app whose operation has run for two hours.
const stuckApp = `{"metadata":{"resourceVersion":"43"},"spec":{"project":"default","source":{"targetRevision":"HEAD"},"syncPolicy":{"automated":{}}},"operation":{"sync":{"revision":"older"}},"status":{"sync":{"revision":"abc"},"operationState":{"phase":"Running","startedAt":"%s"}}}`

func stuck(started time.Time) (application, string) {
	raw := fmt.Sprintf(stuckApp, started.UTC().Format(time.RFC3339))
	var a application
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		panic(err)
	}
	return a, raw
}

func TestSequence(t *testing.T) {
	var calls []string
	a, raw := stuck(time.Now().Add(-2 * time.Hour))
	terminated := false
	client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.Method+" "+r.URL.RequestURI())
		body := `{"items":[` + raw + `]}`
		if r.URL.Path == "/api/v1/applications/app" {
			body = raw
		}
		if terminated {
			body = `{"items":[{"metadata":{"resourceVersion":"44"},"spec":{"project":"default","source":{"targetRevision":"HEAD"},"syncPolicy":{"automated":{}}},"status":{"sync":{"revision":"abc"}}}]}`
		}
		if strings.HasSuffix(r.URL.Path, "/manifests") {
			body = `{"manifests":["{\"kind\":\"ConfigMap\"}"]}`
		}
		switch r.Method {
		case "DELETE":
			terminated = true
		case "POST":
			var payload struct {
				Revision string
				Infos    []struct{ Name, Value string }
			}
			if json.NewDecoder(r.Body).Decode(&payload) != nil || payload.Revision != "" || len(payload.Infos) != 1 || payload.Infos[0].Value != "44" {
				t.Fatal("unbound sync request")
			}
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	defer func() { client.Transport = nil }()
	path := api + "app"
	if err := heal(path, "abc", a, 1); err != nil {
		t.Fatal(err)
	}
	if err := heal(path, "abc", a, 2); err != nil {
		t.Fatal(err)
	}
	want := []string{"GET /api/v1/applications/app?refresh=hard", "GET /api/v1/applications/app/manifests?revision=abc", "GET /api/v1/applications/app?appNamespace=argocd", "DELETE /api/v1/applications/app/operation", "GET /api/v1/applications?appNamespace=argocd&name=app", "GET /api/v1/applications/app/manifests?revision=abc", "POST /api/v1/applications/app/sync"}
	if !reflect.DeepEqual(calls, want) {
		t.Fatal(calls)
	}
}

// TestTerminationGuard covers each condition of Joe's accepted scope
// (https://factory-plan.jomcgi.dev/factory/issue/HOME-1595#comment-29387).
func TestTerminationGuard(t *testing.T) {
	now := time.Now()
	chosen, _ := stuck(now.Add(-2 * time.Hour))
	cases := map[string]func(*application){
		"revision":  func(a *application) { a.Status.Sync.Revision = "def" },
		"project":   func(a *application) { a.Spec.Project = "factory" },
		"operation": func(a *application) { op := json.RawMessage(`{"sync":{"revision":"def"}}`); a.Operation = &op },
		"none":      func(a *application) { a.Operation = nil },
		"restarted": func(a *application) { a.Status.OperationState.StartedAt = now.Add(-90 * time.Minute) },
		"phase":     func(a *application) { a.Status.OperationState.Phase = "Terminating" },
		"hook": func(a *application) {
			a.Status.OperationState.SyncResult.Resources = []struct{ HookType, HookPhase string }{{HookType: "PreSync", HookPhase: "Running"}}
		},
	}
	for name, change := range cases {
		fresh, _ := stuck(now.Add(-2 * time.Hour))
		change(&fresh)
		if terminable(chosen, fresh, now) == nil {
			t.Fatal(name + ": termination allowed")
		}
	}
	young, _ := stuck(now.Add(-59 * time.Minute))
	if terminable(young, young, now) == nil {
		t.Fatal("operation younger than 1 h terminated")
	}
	fresh, _ := stuck(now.Add(-2 * time.Hour))
	if err := terminable(chosen, fresh, now); err != nil {
		t.Fatal(err)
	}
}

// TestRetryRechecksProject shows that a later attempt reads the app again
// and sends no termination after the app leaves the enrolled project.
func TestRetryRechecksProject(t *testing.T) {
	a, raw := stuck(time.Now().Add(-2 * time.Hour))
	moved := strings.Replace(raw, `"project":"default"`, `"project":"factory"`, 1)
	client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" {
			t.Fatal("termination after project change: " + r.Method)
		}
		body := moved
		if strings.HasSuffix(r.URL.Path, "/manifests") {
			body = `{"manifests":["{\"kind\":\"ConfigMap\"}"]}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	defer func() { client.Transport = nil }()
	if err := heal(api+"app", "abc", a, 3); err == nil {
		t.Fatal("retry terminated an app outside the project")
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
	a, raw := stuck(time.Now().Add(-2 * time.Hour))
	terminated := false
	client.Transport = transport(func(req *http.Request) (*http.Response, error) {
		body := ""
		switch {
		case strings.HasSuffix(req.URL.Path, "/manifests"):
			body = `{"manifests":["{\"kind\":\"Job\"}"]}`
		case req.Method == "DELETE":
			terminated = true
		case req.Method == "GET" && !terminated:
			body = raw
		case req.Method == "GET":
			body = `{"items":[{"metadata":{"resourceVersion":"2"},"status":{"sync":{"revision":"abc"}},"spec":{"project":"default","syncPolicy":{"syncOptions":["Force=true"]}}}]}`
		default:
			t.Fatal("sync after config changed")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	defer func() { client.Transport = nil }()
	if err := heal(api+"app", "abc", a, 2); err == nil || !terminated {
		t.Fatal("expected preflight refusal after termination", err)
	}
}

func TestStuckAlertConsumesBudgetAndExportsFailure(t *testing.T) {
	healthy, accept := false, false
	db := database{}
	path := t.TempDir() + "/budget.json"
	client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		body := ""
		switch {
		case healthy && r.URL.Path == "/api/v1/query":
			body = `{"status":"success"}`
		case healthy:
			body = `{"items":[{"metadata":{"name":"grafana"},"status":{"sync":{"revision":"abc","status":"Synced"},"health":{"status":"Healthy"}}}]}`
		case accept && r.URL.Query().Get("refresh") == "hard":
			body = "{}"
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
		if i < 2 && !strings.Contains(output, `argocd_healer_covering{name="grafana"} 1`) {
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
	healthy = true
	if err := cycle(db, path); err != nil || db["grafana"].Recovered != 0 {
		t.Fatal("failed action credited", err)
	}
	db = database{}
	healthy, accept = false, true
	if err := cycle(db, path); err != nil {
		t.Fatal(err)
	}
	healthy = true
	for i := 0; i < 2; i++ {
		if err := cycle(db, path); err != nil || db["grafana"].Recovered != 1 {
			t.Fatal("accepted recovery count", err)
		}
	}
}

func TestRunningHookIsNotTerminated(t *testing.T) {
	a, raw := stuck(time.Now().Add(-2 * time.Hour))
	hooked := strings.Replace(raw, `"phase":"Running",`, `"phase":"Running","syncResult":{"resources":[{"hookType":"PreSync","hookPhase":"Succeeded"},{"hookType":"PreSync","hookPhase":"Running"}]},`, 1)
	client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" {
			t.Fatal("termination requested with a running hook: " + r.Method)
		}
		body := hooked
		if strings.HasSuffix(r.URL.Path, "/manifests") {
			body = `{"manifests":["{\"kind\":\"ConfigMap\"}"]}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	defer func() { client.Transport = nil }()
	if err := heal(api+"app", "abc", a, 2); err == nil {
		t.Fatal("running hook terminated")
	}
	// The same operation with only finished hooks is terminated.
	var fresh application
	if err := json.Unmarshal([]byte(strings.Replace(hooked, `"hookPhase":"Running"`, `"hookPhase":"Failed"`, 1)), &fresh); err != nil {
		t.Fatal(err)
	}
	if fresh.activeHook() || terminable(a, fresh, time.Now()) != nil {
		t.Fatal("finished hooks reported as running")
	}
}
