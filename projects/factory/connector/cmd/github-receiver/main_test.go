package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
	"github.com/lib/pq"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }
func TestAuthenticationBeforeWrite(t *testing.T) {
	const body = "{\n\"repository\":{\"id\":9},\"state\":\"success\",\"context\":\"ci\",\"id\":6,\"sender\":{\"login\":\"checks\"},\"sha\":\"abcdefabcdefabcdefabcdefabcdefabcdefabcd\"}"
	secret := []byte("test")
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(body))
	signed := fmt.Sprintf("sha256=%x", mac.Sum(nil))
	for _, test := range []struct {
		name, signature, body string
		status                int
	}{
		{"missing", "", body, 401}, {"incorrect", "sha256=" + strings.Repeat("0", 64), body, 401}, {"modified", signed, body + " ", 401}, {"chunked oversize", signed, strings.Repeat("x", limit+1), 413}, {"valid", signed, body, 204},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			h := receiver(secret, map[int64]bool{9: true}, func(context.Context, int64, string, int64, string, fact) error { calls++; return nil })
			req := httptest.NewRequest("POST", "/webhooks/github", strings.NewReader(test.body))
			req.ContentLength = -1
			req.Header.Set("X-Hub-Signature-256", test.signature)
			req.Header.Set("X-GitHub-Delivery", "00000000-0000-0000-0000-000000000001")
			req.Header.Set("X-GitHub-Event", "status")
			w := httptest.NewRecorder()
			h(w, req)
			if w.Code != test.status || w.Body.Len() != 0 || calls != map[bool]int{true: 1}[test.status == 204] {
				t.Fatalf("status %d, bytes %d, writes %d", w.Code, w.Body.Len(), calls)
			}
		})
	}
}

func TestUnusedEventsStoreNothing(t *testing.T) {
	const body = `{"zen":"z","hook_id":1,"action":"opened","repository":{"id":9}}`
	secret := []byte("test")
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(body))
	signed := fmt.Sprintf("sha256=%x", mac.Sum(nil))
	for _, test := range []struct {
		kind, signature string
		status          int
	}{
		{"ping", signed, 204}, {"issues", signed, 204}, {"workflow_job", signed, 204}, {"issues", "", 401},
	} {
		t.Run(test.kind+test.signature, func(t *testing.T) {
			calls := 0
			h := receiver(secret, map[int64]bool{9: true}, func(context.Context, int64, string, int64, string, fact) error { calls++; return nil })
			req := httptest.NewRequest("POST", "/webhooks/github", strings.NewReader(body))
			req.Header.Set("X-Hub-Signature-256", test.signature)
			req.Header.Set("X-GitHub-Delivery", "00000000-0000-0000-0000-000000000002")
			req.Header.Set("X-GitHub-Event", test.kind)
			w := httptest.NewRecorder()
			h(w, req)
			if w.Code != test.status || calls != 0 {
				t.Fatalf("status %d, writes %d", w.Code, calls)
			}
		})
	}
}

func TestCommittedState(t *testing.T) {
	dsn := pgtest.NewDB(t)
	owner, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	writer := pgtest.AsRole(t, owner, "factory_webhook")
	save := store(writer)
	listeners := make([]*pq.Listener, 0, 2)
	for _, role := range []string{"factory_reviewer", "factory_connector"} {
		consumerDSN := strings.Replace(dsn, "user=factory_connector", "user="+role, 1)
		l := pq.NewListener(consumerDSN, time.Second, time.Second, nil)
		defer l.Close()
		if err := l.Listen("github_state"); err != nil {
			t.Fatal(err)
		}
		listeners = append(listeners, l)
	}
	delivery := func(id int, f fact) error {
		return save(context.Background(), 2, fmt.Sprintf("00000000-0000-0000-0000-%012d", id), 5, "status", f)
	}
	f := fact{key: []any{"head", "ci", "app"}, data: map[string]any{"state": "success"}, version: 2}
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := delivery(1, f); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	for _, l := range listeners {
		select {
		case <-l.Notify:
		case <-time.After(3 * time.Second):
			t.Fatal("missing commit notification")
		}
	}
	read := func() (version int64, state string, receipts int) {
		t.Helper()
		err := owner.QueryRow("SELECT change_version,fact->>'state',(SELECT count(*) FROM github_receipt) FROM github_fact").Scan(&version, &state, &receipts)
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	first, _, count := read()
	if count != 1 {
		t.Fatal(count)
	}
	if err := delivery(2, f); err != nil {
		t.Fatal(err)
	}
	f.version = 1
	f.data["state"] = "failure"
	if err := delivery(3, f); err != nil {
		t.Fatal(err)
	}
	if v, s, n := read(); v != first || s != "success" || n != 3 {
		t.Fatal(v, s, n)
	}
	if _, err := owner.Exec("REVOKE UPDATE ON github_fact FROM factory_webhook"); err != nil {
		t.Fatal(err)
	}
	f.version = 3
	if err := delivery(4, f); err == nil {
		t.Fatal("write succeeded without grant")
	}
	if _, _, n := read(); n != 3 {
		t.Fatal("receipt survived failed update")
	}
	if _, err := owner.Exec("GRANT UPDATE ON github_fact TO factory_webhook"); err != nil {
		t.Fatal(err)
	}
	if err := delivery(4, f); err != nil {
		t.Fatal(err)
	}
	if v, s, n := read(); v <= first || s != "failure" || n != 4 {
		t.Fatal(v, s, n)
	}
}

func TestEventKeys(t *testing.T) {
	const head = "abcdefabcdefabcdefabcdefabcdefabcdefabcd"
	for _, tc := range []struct{ kind, body, key string }{
		{"pull_request", `{"pull_request":{"number":3,"state":"open","head":{"sha":"HEAD"},"base":{"ref":"main"},"updated_at":"2026-11-01T12:30:00Z"}}`, `[3]`},
		{"pull_request_review", `{"pull_request":{"number":3},"review":{"id":4,"commit_id":"HEAD","state":"approved","user":{"login":"reviewer"},"submitted_at":"2026-11-01T12:30:00Z"}}`, `[3,"HEAD",4]`},
		{"check_run", `{"check_run":{"id":4,"head_sha":"HEAD","status":"completed","app":{"id":99}}}`, `["HEAD",4]`},
		{"check_suite", `{"check_suite":{"id":8,"head_sha":"HEAD","status":"queued","app":{"id":99}}}`, `["HEAD",8]`},
		{"status", `{"sha":"HEAD","id":5,"context":"ci","sender":{"login":"builder"},"state":"pending"}`, `["HEAD","ci","builder"]`},
		{"merge_group", `{"action":"destroyed","merge_group":{"base_ref":"refs/heads/main","head_sha":"HEAD"}}`, `["HEAD"]`},
		{"push", `{"ref":"refs/heads/main","before":"HEAD","after":"HEAD"}`, `["refs/heads/main"]`},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			var p payload
			if err := json.Unmarshal([]byte(strings.ReplaceAll(tc.body, "HEAD", head)), &p); err != nil {
				t.Fatal(err)
			}
			f, ok := project(tc.kind, p)
			key, err := json.Marshal(f.key)
			if !ok || err != nil || string(key) != strings.ReplaceAll(tc.key, "HEAD", head) {
				t.Fatalf("invalid %s projection: %s", tc.kind, key)
			}
		})
	}
}

func TestPushContinuity(t *testing.T) {
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	write := store(pgtest.AsRole(t, db, "factory_webhook"))
	push := func(i int, before, after string) {
		t.Helper()
		err := write(context.Background(), 2, fmt.Sprintf("00000000-0000-0000-0000-%012d", i), 9, "push", fact{key: []any{"refs/heads/main"}, data: map[string]any{"head": after}, before: before})
		if err != nil {
			t.Fatal(err)
		}
	}
	check := func(head string, refresh bool) {
		t.Helper()
		var got string
		var dirty bool
		if err := db.QueryRow("SELECT fact->>'head', refresh FROM github_fact").Scan(&got, &dirty); err != nil || got != head || dirty != refresh {
			t.Fatalf("head %s refresh %v: %v", got, dirty, err)
		}
	}
	push(1, "a", "b")
	check("b", true)
	// A consumer has reconciled the starting ref against GitHub.
	if _, err := db.Exec("UPDATE github_fact SET refresh=false"); err != nil {
		t.Fatal(err)
	}
	push(2, "b", "c")
	check("c", false)
	push(3, "a", "b")
	check("c", true)
}

// A CI run sends a burst of check and status events at once. GitHub does not
// retry a failed delivery, so a burst that stays under the memory budget
// must be stored in full.
func TestBurstIsStored(t *testing.T) {
	const body = "{\"repository\":{\"id\":9},\"state\":\"success\",\"context\":\"ci\",\"id\":6,\"sender\":{\"login\":\"checks\"},\"sha\":\"abcdefabcdefabcdefabcdefabcdefabcdefabcd\"}"
	secret := []byte("test")
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(body))
	signed := fmt.Sprintf("sha256=%x", mac.Sum(nil))
	var mu sync.Mutex
	stored, inside, peak := 0, 0, 0
	h := receiver(secret, map[int64]bool{9: true}, func(context.Context, int64, string, int64, string, fact) error {
		mu.Lock()
		inside++
		peak = max(peak, inside)
		mu.Unlock()
		time.Sleep(50 * time.Millisecond)
		mu.Lock()
		inside--
		stored++
		mu.Unlock()
		return nil
	})
	const burst = 64
	codes := make([]int, burst)
	var wg sync.WaitGroup
	for i := range burst {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest("POST", "/webhooks/github", strings.NewReader(body))
			req.Header.Set("X-Hub-Signature-256", signed)
			req.Header.Set("X-GitHub-Delivery", fmt.Sprintf("00000000-0000-0000-0000-%012d", i))
			req.Header.Set("X-GitHub-Event", "status")
			w := httptest.NewRecorder()
			h(w, req)
			codes[i] = w.Code
		}()
	}
	wg.Wait()
	for i, code := range codes {
		if code != 204 {
			t.Fatalf("delivery %d: status %d", i, code)
		}
	}
	if stored != burst || peak < 4 {
		t.Fatalf("stored %d of %d, peak concurrency %d", stored, burst, peak)
	}
}
