package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
	"github.com/lib/pq"
)

func TestMain(m *testing.M) {
	if os.Getenv("RUN_AS_RECEIVER") != "" { // TestMigrateFlag
		main()
		return
	}
	os.Exit(pgtest.Main(m))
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
		{"ping", signed, 204}, {"issues", signed, 204}, {"workflow_job", signed, 204}, {"issues", "", 401}, {"issue_comment", signed, 204},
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
	// Consumers measure event-to-action time from the last change.
	var fresh bool
	if err := owner.QueryRow("SELECT received_at > now() - interval '1 minute' FROM github_fact").Scan(&fresh); err != nil || !fresh {
		t.Fatal("received_at not set", err)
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
		{"issue_comment", `{"action":"created","issue":{"number":3,"pull_request":{}},"comment":{"id":4,"user":{"login":"jomcgi"},"updated_at":"2026-11-01T12:30:00Z"}}`, `[3,4]`},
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

// Consumers act on the fields that gate a review, so a change to any of them
// must change the stored fact.
func TestGatingFields(t *testing.T) {
	const head = "abcdefabcdefabcdefabcdefabcdefabcdefabcd"
	read := func(kind, body string) map[string]any {
		t.Helper()
		var p payload
		if err := json.Unmarshal([]byte(strings.ReplaceAll(body, "HEAD", head)), &p); err != nil {
			t.Fatal(err)
		}
		f, ok := project(kind, p)
		if !ok {
			t.Fatalf("%s not projected", kind)
		}
		b, _ := json.Marshal(f.data)
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		return out
	}
	pr := read("pull_request", `{"pull_request":{"number":3,"state":"open","draft":true,"labels":[{"name":"needs-human"},{"name":"bug"}],"head":{"sha":"HEAD"},"base":{"ref":"main"},"updated_at":"2026-11-01T12:30:00Z"}}`)
	if fmt.Sprint(pr["labels"]) != "[bug needs-human]" || pr["draft"] != true {
		t.Fatalf("pull_request fact = %v", pr)
	}
	group := read("merge_group", `{"action":"checks_requested","merge_group":{"base_ref":"refs/heads/main","head_sha":"HEAD","head_ref":"refs/heads/gh-readonly-queue/main/pr-9316-HEAD"}}`)
	if group["pr"] != float64(9316) {
		t.Fatalf("merge_group fact = %v", group)
	}
	gone := read("issue_comment", `{"action":"deleted","issue":{"number":3,"pull_request":{}},"comment":{"id":4,"user":{"login":"jomcgi"},"updated_at":"2026-11-01T12:30:00Z"}}`)
	if gone["deleted"] != true || gone["author"] != "jomcgi" {
		t.Fatalf("issue_comment fact = %v", gone)
	}
}

// CI ends with a commit status, which names no PR. The review must not wait
// for the next reconcile pass, so the receiver finds the PR of the commit.
func TestFinishedStatusSignalsItsPR(t *testing.T) {
	const (
		first  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		second = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	owner, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	db := pgtest.AsRole(t, owner, "factory_webhook")
	secret := []byte("test")
	delivery := 0
	// send returns the workflows that one delivery signals.
	send := func(kind, body string) string {
		t.Helper()
		delivery++
		req := httptest.NewRequest("POST", "/webhooks/github", strings.NewReader(body))
		req.Header.Set("X-Hub-Signature-256", signWebhook(secret, body))
		req.Header.Set("X-GitHub-Delivery", fmt.Sprintf("00000000-0000-0000-0000-%012d", delivery))
		req.Header.Set("X-GitHub-Event", kind)
		w := httptest.NewRecorder()
		fake := &fakeSignalStarter{}
		bridge := newBridge(fake, "", openPRs(db))
		receiverWithBridge(secret, map[int64]bool{8: true, 9: true}, store(db), bridge)(w, req)
		bridge.Close()
		if w.Code != 204 {
			t.Fatalf("%s: status %d", kind, w.Code)
		}
		var ids []string
		for _, call := range fake.calls {
			ids = append(ids, strings.TrimPrefix(call.WorkflowID, "pr-review/jomcgi-org/"))
		}
		slices.Sort(ids)
		return strings.Join(ids, " ")
	}
	pull := func(repo, number int, state, head string) {
		t.Helper()
		name := map[int]string{8: "other", 9: "homelab"}[repo]
		send("pull_request", fmt.Sprintf(`{"action":"synchronize","repository":{"id":%d,"full_name":"jomcgi-org/%s"},
			"pull_request":{"number":%d,"state":%q,"head":{"sha":%q},"base":{"ref":"main"},"updated_at":"2026-12-23T02:00:%02dZ"}}`,
			repo, name, number, state, head, delivery))
	}
	expect := func(head, state, want string) {
		t.Helper()
		if got := send("status", statusBody(head, state)); got != want {
			t.Fatalf("status %s of %.4s signals %q, want %q", state, head, got, want)
		}
	}
	expect(first, "success", "")
	pull(9, 12, "open", first)
	expect(first, "pending", "")
	expect(first, "success", "homelab/12")
	expect(first, "failure", "homelab/12")
	expect(first, "error", "homelab/12")
	// Two PRs can share a head. A closed PR and another repository do not count.
	pull(9, 7, "open", first)
	pull(9, 13, "closed", first)
	pull(8, 14, "open", first)
	expect(first, "success", "homelab/12 homelab/7")
	pull(9, 12, "open", second)
	expect(first, "success", "homelab/7")
	expect(second, "success", "homelab/12")

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := openPRs(db)(ctx, 9, first); err == nil {
		t.Fatal("a failed lookup looks like a commit without a PR")
	}
}

func TestStatusLookupFailureIsLogged(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	fake := &fakeSignalStarter{}
	secret, body := []byte("test"), statusBody("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "success")
	bridge := newBridge(fake, "", func(context.Context, int64, string) ([]prRef, error) { return nil, errRefused })
	h := receiverWithBridge(secret, map[int64]bool{9: true}, func(context.Context, int64, string, int64, string, fact) error { return nil }, bridge)
	req := httptest.NewRequest("POST", "/webhooks/github", strings.NewReader(body))
	req.Header.Set("X-Hub-Signature-256", signWebhook(secret, body))
	req.Header.Set("X-GitHub-Delivery", "00000000-0000-0000-0000-000000000003")
	req.Header.Set("X-GitHub-Event", "status")
	w := httptest.NewRecorder()
	h(w, req)
	bridge.Close()
	if w.Code != 204 || len(fake.calls) != 0 {
		t.Fatalf("status %d, %d signals", w.Code, len(fake.calls))
	}
	if !strings.Contains(logged.String(), "connection refused") || !strings.Contains(logged.String(), "00000000-0000-0000-0000-000000000003") {
		t.Fatalf("log does not name the delivery and the error: %q", logged.String())
	}
}

// A merge group names the number of its PR, and the stored event of that PR has
// its work item.
func TestAMergeGroupWakesTheWorkItemOfItsPR(t *testing.T) {
	owner, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	db := pgtest.AsRole(t, owner, "factory_webhook")
	const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for i, pr := range []struct {
		number, from int
		branch       string
	}{{12, 9, "factory/home-100"}, {13, 9, "t3/work"}, {14, 8, "factory/home-200"}} {
		var p payload
		if err := json.Unmarshal([]byte(fmt.Sprintf(`{"repository":{"id":9},"pull_request":{"number":%d,"state":"open",
			"head":{"sha":%q,"ref":%q,"repo":{"id":%d}},"base":{"ref":"main"},"updated_at":"2026-12-23T02:00:00Z"}}`, pr.number, head, pr.branch, pr.from)), &p); err != nil {
			t.Fatal(err)
		}
		f, ok := project("pull_request", p)
		if !ok {
			t.Fatal("the event is refused")
		}
		if err := store(db)(t.Context(), source, fmt.Sprintf("00000000-0000-0000-0000-%012d", i), 9, "pull_request", f); err != nil {
			t.Fatal(err)
		}
	}
	for number, want := range map[int]string{12: "wi/homelab/HOME/HOME-100", 13: "", 14: "", 15: ""} {
		fake := &fakeSignalStarter{}
		bridge := newBridge(fake, "", nil)
		bridge.workItem = workItemOfPR(db)
		var p payload
		p.Repository.ID, p.Action, p.Group.Head = 9, "destroyed", head
		p.Group.HeadRef = fmt.Sprintf("refs/heads/gh-readonly-queue/main/pr-%d-%s", number, head)
		bridge.notify(t.Context(), "merge_group", "delivery", p)
		bridge.Close()
		got := ""
		if len(fake.items) > 0 {
			got = fake.items[0].WorkflowID
		}
		if got != want || len(fake.items) > 1 {
			t.Errorf("the group of PR %d signals %+v, want %q", number, fake.items, want)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := workItemOfPR(db)(ctx, 9, 12); err == nil {
		t.Error("a failed lookup looks like a PR without a work item")
	}
}
