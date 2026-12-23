package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// stuckApp is an enrolled app whose operation has run for two hours.
const stuckApp = `{"metadata":{"resourceVersion":"43"},"spec":{"project":"default","source":{"targetRevision":"HEAD"},"syncPolicy":{"automated":{}}},"operation":{"sync":{"revision":"old"}},"status":{"sync":{"revision":"abc"},"operationState":{"phase":"Running","startedAt":"%s","syncResult":{"revision":"old"}}}}`

func stuck(started time.Time) (application, string) {
	raw := fmt.Sprintf(stuckApp, started.UTC().Format(time.RFC3339))
	var a application
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		panic(err)
	}
	return a, raw
}

// rendered answers a manifests request. Each revision has its own manifest.
func rendered(r *http.Request) (*http.Response, error) {
	return answer(fmt.Sprintf(`{"manifests":["{\"kind\":\"ConfigMap\",\"data\":{\"rev\":\"%s\"}}"]}`, r.URL.Query().Get("revision")))
}

func TestPinnedRevisionSequence(t *testing.T) {
	var calls []string
	raw := `{"metadata":{"resourceVersion":"43"},"spec":{"project":"default","source":{"targetRevision":"0.211.18"},"syncPolicy":{"automated":{}}},"operation":{"sync":{"revision":"0.202.16"}},"status":{"sync":{"revision":"0.211.18"},"operationState":{"retryCount":60,"phase":"Running","startedAt":"2026-12-04T08:43:00Z","syncResult":{"revision":"0.202.16"}}}}`
	var a application
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		t.Fatal(err)
	}
	current := a
	current.Status.OperationState.SyncResult.Revision = "0.211.18"
	if eligible(current, "0.211.18") {
		t.Fatal("current revision eligible for termination")
	}
	client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.Method+" "+r.URL.RequestURI())
		body := raw
		if strings.HasSuffix(r.URL.Path, "/manifests") {
			return rendered(r)
		}
		switch r.Method {
		case "DELETE":
			raw = strings.Replace(raw, "43", "44", 1)
			raw = strings.Replace(strings.Replace(raw, `"operation":{"sync":{"revision":"0.202.16"}},`, "", 1), "Running", "Failed", 1)
		case "POST":
			var payload struct {
				Prune    *bool
				Revision string
				Infos    []struct{ Name, Value string }
			}
			if json.NewDecoder(r.Body).Decode(&payload) != nil || payload.Revision != "" || len(payload.Infos) != 1 || payload.Infos[0].Value != "44" {
				t.Fatal("unbound sync request")
			}
			if payload.Prune == nil || *payload.Prune {
				t.Fatal("sync request must explicitly disable pruning")
			}
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	defer func() { client.Transport = nil }()
	path := api + "app"
	if err := heal(path, "0.211.18", &a, 1); err != nil {
		t.Fatal(err)
	}
	if err := heal(path, "0.211.18", &a, 2); err != nil {
		t.Fatal(err)
	}
	want := []string{"GET /api/v1/applications/app?refresh=hard", "GET /api/v1/applications/app?refresh=normal", "GET /api/v1/applications/app/manifests?revision=0.211.18", "GET /api/v1/applications/app/manifests?revision=0.202.16", "GET /api/v1/applications/app/manifests?revision=0.211.18", "GET /api/v1/applications/app", "DELETE /api/v1/applications/app/operation", "GET /api/v1/applications/app", "GET /api/v1/applications/app/manifests?revision=0.211.18", "POST /api/v1/applications/app/sync"}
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
	if err := heal(api+"app", "abc", &a, 2); err == nil {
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
	if err := heal(api+"app", a.revision(), &a, 2); err == nil {
		t.Fatal("multi-source render accepted")
	}
}

func TestStuckAlertConsumesBudgetAndExportsFailure(t *testing.T) {
	healthy, accept := false, false
	syncAttempt := false
	db := database{}
	path := t.TempDir() + "/budget.json"
	client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		body := ""
		switch {
		case healthy && r.URL.Path == "/api/v1/query":
			body = `{"status":"success"}`
		case healthy && syncAttempt:
			body = `{"items":[{"metadata":{"name":"grafana"},"status":{"sync":{"revision":"abc","status":"Synced"},"health":{"status":"Healthy"},"operationState":{"phase":"Succeeded","operation":{"info":[{"name":"healer-resource-version","value":"42"}]}}}}]}`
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
			if syncAttempt {
				body = strings.Replace(body, "Running", "Failed", 1)
			}
		case syncAttempt && strings.HasSuffix(r.URL.Path, "/manifests"):
			body = `{"manifests":["{\"kind\":\"ConfigMap\"}"]}`
		case syncAttempt && r.Method == "POST":
			body = "{}"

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
		if i == 2 {
			// Restart before the next poll and expire backoff below. Only
			// the persisted revision budget can now prevent a fourth try.
			saved, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			db = database{}
			if err := json.Unmarshal(saved, &db); err != nil {
				t.Fatal(err)
			}
			if db["grafana"] == nil || db["grafana"].Budgets["abc"].Tries != 3 {
				t.Fatal("reserved attempts lost on restart")
			}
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
	if err := cycle(db, path); err != nil || db["grafana"].Recovered != 0 {
		t.Fatal("unrelated success credited", err)
	}
	healthy, syncAttempt = false, true
	db["grafana"].Budgets["abc"] = budget{Tries: 2}
	if err := cycle(db, path); err != nil || db["grafana"].GaveUp {
		t.Fatal("accepted final sync marked failed", err)
	}
	if !strings.Contains(metrics.Load().(string), `argocd_healer_covering{name="grafana"} 1`) {
		t.Fatal("accepted final sync lost coverage")
	}
	if err := cycle(db, path); err != nil || !strings.Contains(metrics.Load().(string), `argocd_healer_covering{name="grafana"} 1`) {
		t.Fatal("observation lost coverage", err)
	}
	db["grafana"].ObserveUntil = time.Now().Add(-time.Second)
	if err := cycle(db, path); err != nil || !db["grafana"].GaveUp || !strings.Contains(metrics.Load().(string), `argocd_healer_covering{name="grafana"} 0`) {
		t.Fatal("expired observation still covers", err)
	}
	healthy = true
	for i := 0; i < 2; i++ {
		if err := cycle(db, path); err != nil || db["grafana"].Recovered != 1 {
			t.Fatal("matching recovery count", err)
		}
	}
	if !strings.Contains(metrics.Load().(string), `argocd_healer_covering{name="grafana"} 0`) {
		t.Fatal("covers a revision with no attempts left")
	}
}

func TestRecoveryIdentity(t *testing.T) {
	h := history{PendingVersion: "42", PendingRevision: "abc"}
	var a application
	json.Unmarshal([]byte(`{"status":{"sync":{"revision":"abc"},"operationState":{"phase":"Succeeded","operation":{"info":[{"name":"healer-resource-version","value":"42"}]}}}}`), &a)
	if !h.matches(a) {
		t.Fatal("matching sync missed")
	}
	a.Status.Sync.Revision = "def"
	if h.matches(a) {
		t.Fatal("unrelated revision matched")
	}
}

func TestTerminationGuard(t *testing.T) {
	started := time.Now().Add(-2 * time.Hour)
	for _, tc := range []struct{ from, to string }{
		{started.UTC().Format(time.RFC3339), started.Add(time.Minute).UTC().Format(time.RFC3339)},
		{`"operation":{"sync":{"revision":"old"}}`, `"operation":{"sync":{"revision":"other"}}`},
		{`"operation":{"sync":{"revision":"old"}},`, ""},
		{"default", "other"},
		{"Running", "Terminating"},
		{`"syncResult":{"revision":"old"}`, `"syncResult":{"revision":"abc"}`},
		{`"syncResult":{"revision":"old"}`, `"syncResult":{"revision":"old","resources":[{"hookType":"PreSync","hookPhase":"Running"}]}`},
		{"43", "44"},
	} {
		a, raw := stuck(started)
		client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Query().Get("refresh") == "normal" {
				return answer(raw)
			}
			if strings.HasSuffix(r.URL.Path, "/manifests") {
				return rendered(r)
			}
			if r.Method != "GET" {
				t.Fatal("unsafe termination", tc)
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(strings.Replace(raw, tc.from, tc.to, 1)))}, nil
		})
		if err := heal(api+"app", "abc", &a, 2); err == nil {
			t.Fatal(tc)
		}
	}
	client.Transport = nil
	for minutes, want := range map[time.Duration]bool{59: false, 61: true} {
		if a, _ := stuck(time.Now().Add(-minutes * time.Minute)); eligible(a, "abc") != want {
			t.Fatalf("operation of %d minutes: eligible = %t", minutes, !want)
		}
	}
}

func TestUnsafeApplicationOptions(t *testing.T) {
	for _, option := range []string{"Force=true", "Replace=true"} {
		a, _ := stuck(time.Now())
		a.Spec.SyncPolicy.SyncOptions = []string{option}
		if _, err := checkedSync(api+"app", "abc", a); err == nil || err.Error() != "destructive sync option configured" {
			t.Fatal(option, err)
		}
	}
}

func TestRenderFailurePreservesRunningOperation(t *testing.T) {
	a, raw := stuck(time.Now().Add(-2 * time.Hour))
	client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("refresh") == "normal" {
			return answer(raw)
		}
		if r.Method != "GET" || !strings.HasSuffix(r.URL.Path, "/manifests") {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL)
		}
		return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
	})
	defer func() { client.Transport = nil }()
	if err := heal(api+"app", "abc", &a, 2); err == nil || err.Error() != "HTTP 503" {
		t.Fatal(err)
	}
}

// Most commits do not change the app. The running sync then applies the
// manifests of the target already. When one of the three renders fails, the
// healer cannot tell. It leaves the sync alone in each case.
func TestUnchangedManifestsKeepTheSync(t *testing.T) {
	defer func() { client.Transport = nil }()
	for failing, want := range []string{"the running sync applies the manifests of the target", "HTTP 500", "HTTP 500", "HTTP 500"} {
		a, raw := stuck(time.Now().Add(-2 * time.Hour))
		renders := 0
		client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			if r.Method != "GET" {
				t.Fatalf("%s although render %d failed or changed nothing", r.Method, failing)
			}
			if !strings.HasSuffix(r.URL.Path, "/manifests") {
				return answer(raw)
			}
			res, err := answer(`{"manifests":["{\"kind\":\"ConfigMap\"}"]}`)
			if renders++; renders == failing {
				res.StatusCode = 500
			}
			return res, err
		})
		if err := heal(api+"app", "abc", &a, 2); err == nil || err.Error() != want {
			t.Fatal(failing, err)
		}
	}
}

func TestRunningReplacementWithheld(t *testing.T) {
	for _, advanced := range []bool{true, false} {
		a, raw := stuck(time.Now().Add(-2 * time.Hour))
		terminated := false
		client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			body := raw
			switch {
			case strings.HasSuffix(r.URL.Path, "/manifests"):
				return rendered(r)
			case advanced && r.URL.Query().Get("refresh") == "normal":
				body = strings.Replace(raw, `"abc"`, `"def"`, 1)
			case r.Method == "DELETE":
				if advanced {
					t.Fatal("terminated after target advanced")
				}
				terminated = true
			case r.Method == "GET":
				if terminated {
					body = strings.Replace(raw, "Running", "Terminating", 1)
				}
			default:
				t.Fatal("replacement submitted", r.Method)
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		if err := heal(api+"app", "abc", &a, 2); err == nil || terminated == advanced {
			t.Fatal(advanced, terminated, err)
		}
	}
	client.Transport = nil
}

func TestYoungStaleOperationPreservesReplacementBudget(t *testing.T) {
	a, _ := stuck(time.Now().Add(-20 * time.Minute))
	a.Metadata.Name = "jomcgi-site-dev"
	a.Status.Health.Status = "Degraded"
	db := database{a.Metadata.Name: &history{Budgets: map[string]budget{"abc": {Tries: 1}}}}
	client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		body := `{"status":"success","data":{"result":[{"metric":{"name":"jomcgi-site-dev"}}]}}`
		switch r.URL.Path {
		case "/api/v1/query":
		case "/api/v1/applications":
			b, err := json.Marshal(map[string][]application{"items": {a}})
			if err != nil {
				t.Fatal(err)
			}
			body = string(b)
		default:
			t.Fatal("premature replacement", r.Method, r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	defer func() { client.Transport = nil }()
	if err := cycle(db, t.TempDir()+"/budget.json"); err != nil {
		t.Fatal(err)
	}
	if got := db[a.Metadata.Name].Budgets["abc"].Tries; got != 1 {
		t.Fatal("attempts charged", got)
	}
}

func TestReserveBoundaries(t *testing.T) {
	deadline := time.Unix(3600, 0).UTC()
	for _, tc := range []struct {
		name          string
		tries         int
		offset, delay time.Duration
	}{
		{"initial", 0, 0, 5 * time.Minute},
		{"just before deadline", 1, -time.Nanosecond, 0},
		{"at deadline", 1, 0, 10 * time.Minute},
		{"overdue final attempt", 2, time.Hour, 20 * time.Minute},
		{"at cap after deadline", 3, time.Hour, 0},
		{"above cap after deadline", 4, time.Hour, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := deadline.Add(tc.offset)
			before := budget{Tries: tc.tries, Next: deadline}
			want := before
			if tc.delay != 0 {
				want = budget{Tries: tc.tries + 1, Next: now.Add(tc.delay)}
			}
			got, ok := reserve(before, now)
			if got != want || ok != (tc.delay != 0) {
				t.Fatalf("reserve = (%v, %t), want (%v, %t)", got, ok, want, tc.delay != 0)
			}
		})
	}
}

func TestHealStopsAtInvalidRender(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"forbidden", http.StatusForbidden, `{"manifests":["{\"kind\":\"Pod\"}"]}`},
		{"empty manifest set", http.StatusOK, `{"manifests":[]}`},
		{"malformed second manifest", http.StatusOK, `{"manifests":["{\"kind\":\"Pod\"}","{"]}`},
		{"missing kind", http.StatusOK, `{"manifests":["{}"]}`},
		{"list kind", http.StatusOK, `{"manifests":["{\"kind\":\"PodList\"}"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var a application
			a.Status.Sync.Revision = "abc"
			a.Metadata.ResourceVersion = "42"
			old := client.Transport
			t.Cleanup(func() { client.Transport = old })
			calls := 0
			client.Transport = transport(func(r *http.Request) (*http.Response, error) {
				calls++
				if calls != 1 || r.Method != "GET" || r.URL.String() != api+"app/manifests?revision=abc" {
					t.Fatalf("unexpected request %d: %s %s", calls, r.Method, r.URL)
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			if err := heal(api+"app", "abc", &a, 2); err == nil || calls != 1 {
				t.Fatalf("heal returned %v after %d requests", err, calls)
			}
		})
	}
}

// fakeArgo answers the alert query and the list, and counts the requests that
// touch the Application itself.
type fakeArgo struct {
	alert string
	app   func() string
	calls int
}

func answer(body string) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (f *fakeArgo) RoundTrip(r *http.Request) (*http.Response, error) {
	switch r.URL.Path {
	case "/api/v1/query":
		return answer(fmt.Sprintf(`{"status":"success","data":{"result":[{"metric":{"name":%q}}]}}`, f.alert))
	case "/api/v1/applications":
		return answer(`{"items":[` + f.app() + `]}`)
	}
	f.calls++
	return answer("{}")
}

// The healer acts on each state that fires ArgoCDAppStuck, and on no other.
func TestStuckStates(t *testing.T) {
	for state, want := range map[string]bool{
		`"operationState":{"phase":"Running"}`:                                                               true,
		`"operationState":{"phase":"Terminating"}`:                                                           true,
		`"sync":{"status":"OutOfSync"},"operationState":{"phase":"Failed"}`:                                  true,
		`"sync":{"status":"OutOfSync"},"operationState":{"phase":"Error"}`:                                   true,
		`"sync":{"status":"Synced"},"operationState":{"phase":"Failed"}`:                                     false,
		`"sync":{"status":"Synced"},"operationState":{"phase":"Error"}`:                                      false,
		`"sync":{"status":"Unknown"},"operationState":{"phase":"Succeeded"}`:                                 true,
		`"sync":{"status":"OutOfSync"},"operationState":{"phase":"Succeeded"},"health":{"status":"Healthy"}`: false,
		`"health":{"status":"Degraded"}`:                                                                     true,
		`"health":{"status":"Missing"}`:                                                                      true,
		`"health":{"status":"Progressing"}`:                                                                  false,
	} {
		var a application
		if err := json.Unmarshal([]byte(`{"status":{`+state+`}}`), &a); err != nil {
			t.Fatal(err)
		}
		if a.stuck() != want {
			t.Errorf("%s: stuck = %t", state, !want)
		}
	}
}

// A retry with refresh resolves the target again, but the target that the
// operation started with. jomcgi-site-dev looped 12 hours on an old chart version.
func TestStaleRunningReadsTheRunningAttempt(t *testing.T) {
	for name, tc := range map[string]struct {
		state string
		want  bool
	}{
		"applies the old revision":    {`"syncResult":{"revision":"old"}`, true},
		"applies the newest revision": {`"syncResult":{"revision":"abc"}`, false},
		"waits for its next retry":    {`"finishedAt":"2026-12-04T08:43:00Z","operation":{"retry":{"refresh":true}},"syncResult":{"revision":"old","source":{"targetRevision":"HEAD"}}`, false},
		"waits without refresh":       {`"finishedAt":"2026-12-04T08:43:00Z","syncResult":{"revision":"old","source":{"targetRevision":"HEAD"}}`, true},
		"waits with an old target":    {`"finishedAt":"2026-12-04T08:43:00Z","operation":{"retry":{"refresh":true}},"syncResult":{"revision":"old","source":{"targetRevision":"0.202.16"}}`, true},
		"has not resolved a revision": {`"retryCount":4`, false},
	} {
		raw := fmt.Sprintf(`{"spec":{"project":"default","source":{"targetRevision":"HEAD"}},"operation":{"sync":{"revision":"old"}},"status":{"sync":{"revision":"abc"},"operationState":{"phase":"Running","startedAt":"2026-12-04T08:43:00Z",%s}}}`, tc.state)
		var a application
		if err := json.Unmarshal([]byte(raw), &a); err != nil {
			t.Fatal(err)
		}
		if got := eligible(a, "abc"); got != tc.want {
			t.Errorf("an attempt that %s: eligible = %t, want %t", name, got, tc.want)
		}
		// After a failed render, the revision is the text of the target.
		a.Status.Sync.Revision, a.Status.Sync.Status = "HEAD", "Unknown"
		if eligible(a, "HEAD") {
			t.Errorf("an attempt that %s: ended without a resolved target", name)
		}
	}
}

// The apply strategy runs no hooks, so a sync would skip a migration Job.
func TestManifestWithHookIsRefused(t *testing.T) {
	defer func() { client.Transport = nil }()
	for _, annotation := range []string{"argocd.argoproj.io/hook", "helm.sh/hook"} {
		client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			if r.Method != "GET" {
				t.Fatalf("%s sent with a %s manifest", r.Method, annotation)
			}
			job := fmt.Sprintf(`{"kind":"Job","metadata":{"annotations":{%q:"PreSync"}}}`, annotation)
			b, _ := json.Marshal(map[string]any{"manifests": []string{job}})
			return answer(string(b))
		})
		var a application
		a.Metadata.ResourceVersion, a.Status.Sync.Revision = "42", "abc"
		if err := heal(api+"app", "abc", &a, 2); err == nil {
			t.Errorf("synced with a %s manifest", annotation)
		}
	}
}

func TestRunningHookKeepsBudget(t *testing.T) {
	f := &fakeArgo{alert: "grafana", app: func() string {
		return `{"metadata":{"name":"grafana","resourceVersion":"43"},"spec":{"project":"default"},"operation":{"sync":{"revision":"old"}},"status":{"sync":{"revision":"abc"},"operationState":{"phase":"Running","startedAt":"2026-12-04T08:43:00Z","syncResult":{"revision":"old","resources":[{"hookType":"PreSync","hookPhase":"Running"}]}}}}`
	}}
	client.Transport = f
	defer func() { client.Transport = nil }()
	db := database{"grafana": &history{Budgets: map[string]budget{"abc": {Tries: 1}}}}
	if err := cycle(db, t.TempDir()+"/b.json"); err != nil {
		t.Fatal(err)
	}
	if tries := db["grafana"].Budgets["abc"].Tries; tries != 1 || f.calls != 0 {
		t.Fatalf("%d attempts and %d requests while a hook runs", tries, f.calls)
	}
}
