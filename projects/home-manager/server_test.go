package homemanager

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

type harness struct {
	t       *testing.T
	service *Service
	chat    *Chat
	handler http.Handler
}

func newHarness(t *testing.T, brokerURL string) *harness {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"index.html": "<!doctype html><title>Home</title>", "assets/app-1a2b.js": "1"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := Config{WebDir: dir, PublicBaseURL: "https://home.example", HomeAssistantURL: "https://ha.example", Model: DefaultModel}
	service := newTestService(newMemStore())
	chat := NewChat(service, brokerURL, cfg.Model)
	if chat.model != nil {
		chat.model.retryAfter = time.Millisecond
	}
	return &harness{t, service, chat, NewServer(cfg, service, chat).Handler()}
}

func signedIn(r *http.Request) {
	r.Header.Set("X-Home-User", "sub-joe")
	r.Header.Set("X-Home-Name", "Joe")
	r.Header.Set("X-Home-Groups", `["household"]`)
}

func (h *harness) do(method, target, body string, edit ...func(*http.Request)) *httptest.ResponseRecorder {
	h.t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, "https://home.example"+target, reader)
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for _, e := range edit {
		e(r)
	}
	w := httptest.NewRecorder()
	h.handler.ServeHTTP(w, r)
	return w
}

// call sends a signed-in request and decodes the answer.
func call[T any](h *harness, method, target, body string, status int) T {
	h.t.Helper()
	w := h.do(method, target, body, signedIn)
	if w.Code != status {
		h.t.Fatalf("%s %s = %d %s, want %d", method, target, w.Code, w.Body, status)
	}
	var out T
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		h.t.Fatal(err)
	}
	return out
}

func TestIdentityIsRequired(t *testing.T) {
	h := newHarness(t, "")
	for _, target := range []string{"/api/me", "/api/tasks", "/api/calendar.ics", "/api/nothing"} {
		if w := h.do("GET", target, ""); w.Code != 401 {
			t.Errorf("GET %s without an identity = %d", target, w.Code)
		}
	}
	for name, edit := range map[string]func(*http.Request){
		"blank":    func(r *http.Request) { r.Header.Set("X-Home-User", " ") },
		"two":      func(r *http.Request) { r.Header["X-Home-User"] = []string{"a", "b"} },
		"no sub":   func(r *http.Request) { r.Header.Set("X-Home-Name", "Joe") },
		"a delete": func(r *http.Request) { r.Method = "DELETE" },
	} {
		if w := h.do("GET", "/api/me", "", edit); w.Code != 401 {
			t.Errorf("%s: status = %d", name, w.Code)
		}
	}
	w := h.do("GET", "/api/me", "", signedIn)
	want := `{"ai":{"enabled":false,"model":"anthropic/claude-sonnet-5.6"},"links":{"homeAssistantUrl":"https://ha.example","publicBaseUrl":"https://home.example"},"user":{"sub":"sub-joe","name":"Joe","email":"","groups":["household"]}}`
	if w.Code != 200 || w.Body.String() != want || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Errorf("me = %d %s", w.Code, w.Body)
	}
	if w := h.do("GET", "/api/nothing", "", signedIn); w.Code != 404 {
		t.Errorf("unknown address = %d", w.Code)
	}
}

func TestCrossSiteWritesAreRefused(t *testing.T) {
	h := newHarness(t, "")
	for _, c := range []struct {
		name, origin, site string
		status             int
	}{
		{"own page", "https://home.example", "same-origin", 201},
		{"no browser headers", "", "", 201},
		{"another origin", "https://evil.example", "", 403},
		{"opaque origin", "null", "", 403},
		{"plain http", "http://home.example.evil", "", 403},
		{"cross site, no origin", "", "cross-site", 403},
		{"sibling host", "https://artifact.example", "same-site", 403},
	} {
		w := h.do("POST", "/api/tasks", `{"title":"x"}`, signedIn, func(r *http.Request) {
			if c.origin != "" {
				r.Header.Set("Origin", c.origin)
			}
			if c.site != "" {
				r.Header.Set("Sec-Fetch-Site", c.site)
			}
		})
		if w.Code != c.status {
			t.Errorf("%s: status = %d, want %d", c.name, w.Code, c.status)
		}
	}
	plain := func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }
	if w := h.do("POST", "/api/tasks", `{"title":"x"}`, signedIn, plain); w.Code != 415 {
		t.Errorf("text/plain = %d", w.Code)
	}
	for _, bad := range []string{`{`, `{"title":"x"} {}`, `{"title":"x","colour":"red"}`, `[]`} {
		if w := h.do("POST", "/api/tasks", bad, signedIn); w.Code != 400 {
			t.Errorf("%s = %d", bad, w.Code)
		}
	}
	if w := h.do("POST", "/api/tasks", `{"title":"`+strings.Repeat("x", maxBody)+`"}`, signedIn); w.Code != 413 {
		t.Errorf("large body = %d", w.Code)
	}
}

func TestPageAndHeaders(t *testing.T) {
	h := newHarness(t, "")
	for _, c := range []struct {
		target, cache string
		status        int
	}{
		{"/", "no-cache", 200},
		{"/tasks", "no-cache", 200},
		{"/assets/app-1a2b.js", "public, max-age=31536000, immutable", 200},
		{"/assets/old.js", "", 404},
		{"/missing.png", "", 404},
		{"/../../etc/passwd", "no-cache", 200}, // the mux cleans the path, and the app answers
	} {
		w := h.do("GET", c.target, "")
		if w.Code == 307 || w.Code == 301 {
			continue
		}
		if w.Code != c.status || w.Header().Get("Cache-Control") != c.cache {
			t.Errorf("%s = %d, cache %q", c.target, w.Code, w.Header().Get("Cache-Control"))
		}
		for key, want := range map[string]string{
			"Content-Security-Policy": contentSecurityPolicy, "X-Content-Type-Options": "nosniff",
			"Referrer-Policy": "no-referrer", "X-Frame-Options": "DENY",
		} {
			if got := w.Header().Get(key); got != want {
				t.Errorf("%s: %s = %q", c.target, key, got)
			}
		}
	}
	if w := h.do("POST", "/", ""); w.Code != 405 {
		t.Errorf("POST / = %d", w.Code)
	}
}

func TestProbes(t *testing.T) {
	store := newMemStore()
	probes := ProbeHandler(store.Ping)
	get := func(target string) int {
		w := httptest.NewRecorder()
		probes.ServeHTTP(w, httptest.NewRequest("GET", target, nil))
		return w.Code
	}
	if get("/healthz") != 200 || get("/readyz") != 200 {
		t.Fatal("the probes must pass")
	}
	store.down = true
	if get("/healthz") != 200 || get("/readyz") != 503 {
		t.Fatal("a lost database makes the pod unready and keeps it alive")
	}
}

func TestTaskLifecycle(t *testing.T) {
	h := newHarness(t, "")
	type reply struct {
		Task       Task
		Completed  Task
		NextTask   *Task
		ActivityID string
	}
	made := call[reply](h, "POST", "/api/tasks", `{"title":"Bins","recurrenceDays":7,"dueDate":"2027-01-02"}`, 201)
	at := "/api/tasks/" + made.Task.ID
	if got := call[reply](h, "PATCH", at, `{"urgency":3}`, 200); got.Task.Urgency != 3 {
		t.Fatalf("patched %+v", got.Task)
	}
	snoozed := call[reply](h, "POST", "/api/reminders/"+made.Task.ID+"/snooze", `{"days":3}`, 200)
	if got := snoozed.Task.RemindAt.Format(time.RFC3339); got != "2027-01-04T09:00:00Z" {
		t.Fatalf("snoozed to %s", got)
	}
	for _, bad := range []string{`{}`, `{"days":0}`, `{"until":"2026-01-01"}`, `{"days":1,"until":"2027-02-01"}`} {
		call[object](h, "POST", "/api/reminders/"+made.Task.ID+"/snooze", bad, 400)
	}
	done := call[reply](h, "POST", at+"/complete", "", 200)
	if done.Completed.Status != "done" || done.NextTask == nil || *done.NextTask.DueDate != "2027-01-09" {
		t.Fatalf("completed %+v", done)
	}
	call[object](h, "POST", "/api/activity/"+done.ActivityID+"/undo", "", 200)
	call[object](h, "POST", "/api/activity/"+done.ActivityID+"/undo", "", 409)
	if got := call[struct{ Tasks []TaskView }](h, "GET", "/api/tasks", "", 200); len(got.Tasks) != 1 || got.Tasks[0].Status != "todo" {
		t.Fatalf("tasks = %+v", got)
	}
	call[object](h, "DELETE", at, "", 200)
	call[object](h, "GET", at, "", 404)
	call[object](h, "GET", "/api/tasks/not-an-id", "", 404)
	log := call[struct{ Activity []map[string]any }](h, "GET", "/api/activity?limit=2", "", 200)
	if len(log.Activity) != 2 || log.Activity[0]["canUndo"] != true || log.Activity[1]["canUndo"] != false {
		t.Fatalf("log = %+v", log)
	}
}

func TestCompleteAndReopen(t *testing.T) {
	h := newHarness(t, "")
	type reply struct {
		Task, Completed Task
		NextTask        *Task
	}
	list := func() []TaskView {
		return call[struct{ Tasks []TaskView }](h, "GET", "/api/tasks", "", 200).Tasks
	}
	at := "/api/tasks/" + call[reply](h, "POST", "/api/tasks", `{"title":"Bins","recurrenceDays":7}`, 201).Task.ID
	call[object](h, "POST", at+"/complete", `{"title":""}`, 400)
	call[object](h, "POST", at+"/complete", `{"status":"waiting"}`, 400)
	call[object](h, "POST", at+"/complete", `{"colour":"red"}`, 400)
	done := call[reply](h, "POST", at+"/complete", `{"title":"Bins and glass","costMaxPence":300}`, 200)
	if done.Completed.Title != "Bins and glass" || *done.Completed.CostMaxPence != 300 || done.Completed.Status != "done" ||
		done.NextTask == nil || done.NextTask.Title != "Bins and glass" {
		t.Fatalf("completed %+v", done)
	}
	// Both ways to complete a task add one next occurrence, and a reopening
	// takes it back.
	for _, complete := range [][2]string{{"PATCH", at}, {"POST", at + "/complete"}} {
		call[reply](h, "PATCH", at, `{"status":"todo"}`, 200)
		if got := list(); len(got) != 1 {
			t.Fatalf("%d tasks after a reopening", len(got))
		}
		if again := call[reply](h, complete[0], complete[1], `{"status":"done"}`, 200); again.NextTask == nil || len(list()) != 2 {
			t.Fatalf("%s: next = %+v, %d tasks", complete[0], again.NextTask, len(list()))
		}
	}
	for _, v := range list() {
		if v.Status == "todo" {
			call[object](h, "POST", "/api/tasks", fmt.Sprintf(`{"title":"Wash","blockedById":%q}`, v.ID), 201)
		}
	}
	if got := call[object](h, "PATCH", at, `{"status":"todo"}`, 409); !strings.Contains(got["error"].(string), "waits for the next") {
		t.Fatalf("error = %v", got["error"])
	}
}

func TestCalendarFeed(t *testing.T) {
	h := newHarness(t, "")
	title := `Fix tap; wash, rinse \ ` + strings.Repeat("é", 60)
	body, _ := json.Marshal(object{
		"title": title, "description": "PRIVATE the key is under the pot", "dueDate": "2027-01-31", "targetDate": "2027-01-20",
		"remindAt": "2027-07-01T09:30:00+01:00", "effortMinutes": 90, "costMinPence": 1000, "costMaxPence": 2550, "owner": "anna",
	})
	task := call[struct{ Task Task }](h, "POST", "/api/tasks", string(body), 201).Task
	call[object](h, "POST", "/api/tasks", `{"title":"No dates"}`, 201)
	call[object](h, "POST", "/api/tasks", `{"title":"Finished","status":"done","dueDate":"2027-01-31"}`, 201)
	link := call[struct {
		URL   string
		Token CalendarToken
	}](h, "POST", "/api/calendar/tokens", `{"label":"Phone"}`, 201)
	feed, ok := strings.CutPrefix(link.URL, "https://home.example")
	if !ok {
		t.Fatalf("url = %s", link.URL)
	}

	w := h.do("GET", feed, "")
	if w.Code != 200 {
		t.Fatalf("feed = %d", w.Code)
	}
	for key, want := range map[string]string{
		"Content-Type": "text/calendar; charset=utf-8", "Cache-Control": "private, no-store", "X-Robots-Tag": "noindex, nofollow",
	} {
		if got := w.Header().Get(key); got != want {
			t.Errorf("%s = %q", key, got)
		}
	}
	raw := w.Body.String()
	for i, line := range strings.Split(strings.TrimSuffix(raw, "\r\n"), "\r\n") {
		if len(line) > 75 || !utf8.ValidString(line) || strings.ContainsAny(line, "\r\n") {
			t.Errorf("line %d is not valid: %q", i, line)
		}
	}
	text := strings.ReplaceAll(raw, "\r\n ", "")
	for _, want := range []string{
		"UID:" + task.ID + "-due@home-manager\r\n",
		`SUMMARY:Fix tap\; wash\, rinse \\ ` + strings.Repeat("é", 60) + "\r\n",
		"DTSTART;VALUE=DATE:20270131\r\nDTEND;VALUE=DATE:20270201\r\n",
		"DTSTART;VALUE=DATE:20270120\r\nDTEND;VALUE=DATE:20270121\r\n",
		"DTSTART:20270701T083000Z\r\nDTEND:20270701T084500Z\r\n",
		`DESCRIPTION:Owner: Anna\nEffort: 1h 30m\nCost: £10 to £25.50` + "\r\n",
		"BEGIN:VALARM\r\nACTION:DISPLAY\r\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the feed has no %q in\n%s", want, text)
		}
	}
	if n := strings.Count(text, "BEGIN:VEVENT"); n != 3 {
		t.Errorf("%d events, want 3", n)
	}
	for _, secret := range []string{"PRIVATE", "No dates", "Finished"} {
		if strings.Contains(text, secret) {
			t.Errorf("the feed has %q", secret)
		}
	}
	if w := h.do("HEAD", feed, ""); w.Code != 200 {
		t.Errorf("HEAD = %d", w.Code)
	}
	if w := h.do("GET", "/api/calendar.ics", "", signedIn); w.Code != 200 || w.Body.String() != raw {
		t.Errorf("download = %d", w.Code)
	}
	if list := h.do("GET", "/api/calendar/tokens", "", signedIn).Body.String(); strings.Contains(list, hashToken(feed[5:48])) || strings.Contains(list, feed[5:48]) {
		t.Error("the list must not have the secret or its hash")
	}

	call[object](h, "DELETE", "/api/calendar/tokens/"+link.Token.ID, "", 200)
	revoked := h.do("GET", feed, "")
	for _, target := range []string{"/cal/" + strings.Repeat("A", 43) + ".ics", "/cal/short.ics", "/cal/", "/cal/a/b", feed[:len(feed)-4]} {
		w := h.do("GET", target, "")
		if w.Code != 404 || w.Body.String() != revoked.Body.String() || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Errorf("%s = %d %q", target, w.Code, w.Body)
		}
	}
	if revoked.Code != 404 {
		t.Errorf("a revoked link = %d", revoked.Code)
	}
	if w := h.do("POST", feed, ""); w.Code != 404 {
		t.Errorf("POST = %d", w.Code)
	}
}

func TestConfig(t *testing.T) {
	env := map[string]string{"DATABASE_URL": "postgres://x", "LLM_BROKER_URL": "http://broker:8082/api/v1/"}
	cfg, err := LoadConfig(func(k string) string { return env[k] })
	if err != nil || cfg.ListenAddr != ":8080" || cfg.ProbeAddr != ":9090" || cfg.WebDir != "/app/web" ||
		cfg.BrokerURL != "http://broker:8082/api/v1" || cfg.Model != "anthropic/claude-sonnet-5.6" {
		t.Fatalf("config = %+v, %v", cfg, err)
	}
	env["HOME_ASSISTANT_URL"] = "javascript:alert(1)"
	if _, err := LoadConfig(func(k string) string { return env[k] }); err == nil {
		t.Fatal("a link must be http or https")
	}
	if _, err := LoadConfig(func(string) string { return "" }); err == nil {
		t.Fatal("DATABASE_URL is required")
	}
}

func TestGroups(t *testing.T) {
	for raw, want := range map[string]string{`["a","b c"]`: "[a b c]", "a, b": "[a b]", "": "[]", "null": "[]"} {
		if got := groupsOf(raw); fmt.Sprint(got) != want && raw != "null" {
			t.Errorf("%q = %v", raw, got)
		}
	}
}
