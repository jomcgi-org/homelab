package stateproxy

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var b64 = base64.RawURLEncoding.EncodeToString

// issuer is a small Substrate identity provider with one ES384 key.
type issuer struct {
	url    string
	caFile string
	key    *ecdsa.PrivateKey
	down   atomic.Bool
}

func newIssuer(t *testing.T) *issuer {
	t.Helper()
	idp := &issuer{key: newKey(t)}
	point, err := idp.key.PublicKey.Bytes() // 0x04, X, Y
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case idp.down.Load():
			w.WriteHeader(http.StatusServiceUnavailable)
		case r.URL.Path == "/keys":
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
				"kid": "k1", "kty": "EC", "crv": "P-384", "alg": "ES384", "use": "sig",
				"x": b64(point[1:49]), "y": b64(point[49:]),
			}}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]string{"issuer": idp.url, "jwks_uri": idp.url + "/keys"})
		}
	}))
	t.Cleanup(server.Close)
	idp.url = server.URL
	idp.caFile = filepath.Join(t.TempDir(), "ca.pem")
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(idp.caFile, ca, 0o600); err != nil {
		t.Fatal(err)
	}
	return idp
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// sign makes the token of an actor, with the given changes to its claims.
func (i *issuer) sign(t *testing.T, key *ecdsa.PrivateKey, atespace, name string, changes map[string]any) string {
	t.Helper()
	claims := map[string]any{
		"iss": i.url, "sub": "actor/" + atespace + "/" + name, "aud": []string{"live-app-state"},
		"exp":           time.Now().Add(time.Minute).Unix(),
		"actor.ate.dev": map[string]string{"atespace": atespace, "actorName": name, "actorUID": "uid-1"},
	}
	maps.Copy(claims, changes)
	body, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	signed := b64([]byte(`{"alg":"ES384","kid":"k1","typ":"JWT"}`)) + "." + b64(body)
	digest := sha512.Sum384([]byte(signed))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	sig := make([]byte, 96)
	r.FillBytes(sig[:48])
	s.FillBytes(sig[48:])
	return signed + "." + b64(sig)
}

func (i *issuer) token(t *testing.T, atespace, name string) string {
	t.Helper()
	return i.sign(t, i.key, atespace, name, nil)
}

// bucket is an S3 server for one bucket. A value above 0 in failGet or failPut
// is the status of each such call.
type bucket struct {
	mu                         sync.Mutex
	objects                    map[string]string
	gets, puts                 int
	failGet, failPut, failHead int
	putThenFail                bool
	missing                    string
}

func (b *bucket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	b.mu.Lock()
	defer b.mu.Unlock()
	if r.URL.RawQuery != "" || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=GKtest/") {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.Method == http.MethodHead && r.URL.Path == "/live-app-state" {
		if b.failHead != 0 {
			w.WriteHeader(b.failHead)
		}
		return
	}
	key, ok := strings.CutPrefix(r.URL.Path, "/live-app-state/")
	if !ok {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	switch r.Method {
	case http.MethodGet:
		b.gets++
		object, found := b.objects[key]
		switch {
		case b.failGet != 0:
			w.WriteHeader(b.failGet)
		case !found:
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprintf(w, "<Error><Code>%s</Code></Error>", b.missing)
		default:
			_, _ = io.WriteString(w, object)
		}
	case http.MethodPut:
		b.puts++
		if b.failPut == 0 || b.putThenFail {
			b.objects[key] = string(body)
		}
		if b.failPut != 0 {
			w.WriteHeader(b.failPut)
		}
	}
}

func (b *bucket) set(change func(*bucket)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	change(b)
}

func (b *bucket) object(key string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.objects[key]
}

type fixture struct {
	idp    *issuer
	bucket *bucket
	store  *S3
	logs   *lockedBuffer
	server *Server
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{
		idp: newIssuer(t), logs: &lockedBuffer{},
		bucket: &bucket{objects: map[string]string{}, missing: "NoSuchKey"},
	}
	s3 := httptest.NewServer(f.bucket)
	t.Cleanup(s3.Close)
	store, err := NewS3(s3.URL, "garage", "live-app-state", "GKtest", "s3-secret")
	if err != nil {
		t.Fatal(err)
	}
	f.store = store
	f.restart(t)
	return f
}

// restart replaces the proxy with a new one, which knows no revision.
func (f *fixture) restart(t *testing.T) {
	t.Helper()
	server, err := New(Config{
		Issuer: f.idp.url, Audience: "live-app-state", CAFile: f.idp.caFile,
		Atespaces: []string{"live-apps", "bosun-apps"}, Store: f.store,
		Logger: slog.New(slog.NewJSONHandler(f.logs, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	f.server = server
}

func (f *fixture) call(method, token, body string, headers ...string) (int, string) {
	r := httptest.NewRequest(method, "/v1/state", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	f.server.Handler().ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func change(expected, rev int, state string) string {
	return fmt.Sprintf(`{"expectedRev":%d,"rev":%d,"state":%s}`, expected, rev, state)
}

func want(t *testing.T, label string, status int, body string, wantStatus int, wantBody string) {
	t.Helper()
	if status != wantStatus || body != wantBody {
		t.Errorf("%s: got %d %s, want %d %s", label, status, body, wantStatus, wantBody)
	}
}

const notFound = `{"ok":false,"error":"not_found"}`

func TestStateRoundTripAndConflict(t *testing.T) {
	f := newFixture(t)
	demo := f.idp.token(t, "live-apps", "demo")

	status, body := f.call("GET", demo, "")
	want(t, "absent", status, body, 404, notFound)

	// The space goes away, and the characters of HTML stay as they are.
	status, body = f.call("PUT", demo, change(0, 1, `{ "a": "<b>&é", "__proto__": {"x": 1} }`))
	want(t, "first write", status, body, 200, `{"ok":true,"rev":1}`)
	stored := `{"rev":1,"state":{"a":"<b>&é","__proto__":{"x":1}}}`
	if got := f.bucket.object("live-apps/demo/state.json"); got != stored {
		t.Errorf("stored %s", got)
	}
	status, body = f.call("GET", demo, "")
	want(t, "read", status, body, 200, stored)

	status, body = f.call("PUT", demo, change(1, 2, `{}`))
	want(t, "second write", status, body, 200, `{"ok":true,"rev":2}`)
	status, body = f.call("PUT", demo, change(1, 2, `{"late":1}`))
	want(t, "stale write", status, body, 409, `{"ok":false,"error":"conflict","currentRev":2}`)
	status, body = f.call("PUT", demo, change(0, 9, `{"late":1}`))
	want(t, "second seed", status, body, 409, `{"ok":false,"error":"conflict","currentRev":2}`)
	status, body = f.call("GET", demo, "")
	want(t, "after conflicts", status, body, 200, `{"rev":2,"state":{}}`)
}

func TestARestartReadsTheRevisionFromTheBucket(t *testing.T) {
	f := newFixture(t)
	demo := f.idp.token(t, "live-apps", "demo")
	f.call("PUT", demo, change(0, 1, `{}`))
	f.restart(t)
	f.bucket.set(func(b *bucket) { b.gets = 0 })

	status, body := f.call("PUT", demo, change(0, 1, `{"lost":1}`))
	want(t, "seed over an object", status, body, 409, `{"ok":false,"error":"conflict","currentRev":1}`)
	status, body = f.call("PUT", demo, change(1, 2, `{}`))
	want(t, "next write", status, body, 200, `{"ok":true,"rev":2}`)
	f.call("PUT", demo, change(2, 3, `{}`))
	if f.bucket.gets != 1 {
		t.Errorf("the proxy read the bucket %d times, want 1", f.bucket.gets)
	}
}

func TestAMigrationStartsAtTheRevisionOfTheApp(t *testing.T) {
	f := newFixture(t)
	demo := f.idp.token(t, "live-apps", "demo")
	status, body := f.call("PUT", demo, change(0, 5, `{"old":true}`))
	want(t, "seed", status, body, 200, `{"ok":true,"rev":5}`)
	status, body = f.call("PUT", demo, change(5, 6, `{}`))
	want(t, "next", status, body, 200, `{"ok":true,"rev":6}`)
}

func TestEachActorHasItsOwnObject(t *testing.T) {
	f := newFixture(t)
	for i, actor := range [][2]string{{"live-apps", "demo"}, {"live-apps", "demo2"}, {"bosun-apps", "demo"}} {
		token := f.idp.token(t, actor[0], actor[1])
		status, body := f.call("GET", token, "")
		want(t, "a new actor", status, body, 404, notFound)
		status, body = f.call("PUT", token, change(0, i+1, fmt.Sprintf(`{"n":%d}`, i)))
		want(t, "its write", status, body, 200, fmt.Sprintf(`{"ok":true,"rev":%d}`, i+1))
	}
	got := f.bucket.object("live-apps/demo/state.json") + f.bucket.object("live-apps/demo2/state.json") +
		f.bucket.object("bosun-apps/demo/state.json")
	if got != `{"rev":1,"state":{"n":0}}{"rev":2,"state":{"n":1}}{"rev":3,"state":{"n":2}}` {
		t.Errorf("stored %s", got)
	}

	// A client cannot name another object.
	r := httptest.NewRequest("GET", "/v1/state?key=bosun-apps/demo/state.json", nil)
	r.Header.Set("Authorization", "Bearer "+f.idp.token(t, "live-apps", "demo"))
	w := httptest.NewRecorder()
	f.server.Handler().ServeHTTP(w, r)
	want(t, "query", w.Code, w.Body.String(), 200, `{"rev":1,"state":{"n":0}}`)
	r = httptest.NewRequest("GET", "/v1/state/bosun-apps/demo", nil)
	w = httptest.NewRecorder()
	f.server.Handler().ServeHTTP(w, r)
	if w.Code != 404 {
		t.Errorf("path: got %d, want 404", w.Code)
	}
}

func TestOnlyActorsOfTheAllowedAtespacesPass(t *testing.T) {
	f := newFixture(t)
	actor := func(atespace, name, uid string) map[string]any {
		return map[string]any{
			"sub":           "actor/" + atespace + "/" + name,
			"actor.ate.dev": map[string]string{"atespace": atespace, "actorName": name, "actorUID": uid},
		}
	}
	sign := func(changes map[string]any) string {
		return f.idp.sign(t, f.idp.key, "live-apps", "demo", changes)
	}
	unauthorized := `{"ok":false,"error":"unauthorized"}`
	invalid := `{"ok":false,"error":"invalid_actor_name"}`
	for _, tc := range []struct {
		label, token string
		status       int
		body         string
	}{
		{"no JWT", "actor-jwt", 401, unauthorized},
		{"empty", "", 401, unauthorized},
		{"forged", f.idp.sign(t, newKey(t), "live-apps", "demo", nil), 401, unauthorized},
		{"other audience", sign(map[string]any{"aud": []string{"roam-broker"}}), 401, unauthorized},
		{"other issuer", sign(map[string]any{"iss": "https://idp.example"}), 401, unauthorized},
		{"expired", sign(map[string]any{"exp": time.Now().Add(-time.Hour).Unix()}), 401, unauthorized},
		{"no actor", sign(map[string]any{"actor.ate.dev": nil}), 401, unauthorized},
		{"no UID", sign(actor("live-apps", "demo", "")), 401, unauthorized},
		{"other subject", sign(map[string]any{"sub": "actor/live-apps/other"}), 401, unauthorized},
		{"other atespace", sign(actor("factory-intsec", "demo", "u")), 403, `{"ok":false,"error":"atespace_forbidden"}`},
		{"traversal", sign(actor("live-apps", "a..b", "u")), 403, invalid},
		{"slash", sign(actor("live-apps", "a/b", "u")), 403, invalid},
		{"upper case", sign(actor("live-apps", "Demo", "u")), 403, invalid},
		{"long", sign(actor("live-apps", strings.Repeat("a", 129), "u")), 403, invalid},
	} {
		for _, method := range []string{"GET", "PUT"} {
			status, body := f.call(method, tc.token, change(0, 1, `{}`))
			want(t, method+" "+tc.label, status, body, tc.status, tc.body)
		}
	}
	status, _ := f.call("GET", "", "", "Authorization", "Basic "+f.idp.token(t, "live-apps", "demo"))
	if status != 401 {
		t.Errorf("Basic: got %d, want 401", status)
	}
	if f.bucket.gets+f.bucket.puts != 0 {
		t.Error("a refused call reached the bucket")
	}
}

func TestAPutRefusesABadBody(t *testing.T) {
	f := newFixture(t)
	demo := f.idp.token(t, "live-apps", "demo")
	text := func(n int) string { return `{"a":"` + strings.Repeat("x", n) + `"}` }
	for _, tc := range []struct {
		label, body string
		status      int
		code        string
	}{
		{"no JSON", `{`, 400, "invalid_json"},
		{"empty", ``, 400, "invalid_json"},
		{"two values", change(0, 1, `{}`) + `{}`, 400, "invalid_json"},
		{"trailing bracket", change(0, 1, `{}`) + `]`, 400, "invalid_json"},
		{"unknown field", `{"expectedRev":0,"rev":1,"state":{},"key":"x"}`, 400, "invalid_json"},
		{"text for a revision", `{"expectedRev":"0","rev":1,"state":{}}`, 400, "invalid_json"},
		{"fraction", `{"expectedRev":0,"rev":1.5,"state":{}}`, 400, "invalid_json"},
		{"invalid UTF-8", change(0, 1, "{\"a\":\"\xff\"}"), 400, "invalid_json"},
		{"no expectedRev", `{"rev":1,"state":{}}`, 400, "invalid_rev"},
		{"no rev", `{"expectedRev":0,"state":{}}`, 400, "invalid_rev"},
		{"negative", change(-1, 0, `{}`), 400, "invalid_rev"},
		{"revision 0", change(0, 0, `{}`), 400, "invalid_rev"},
		{"a gap", change(1, 3, `{}`), 400, "invalid_rev"},
		{"over 2^53", change(0, 1<<53, `{}`), 400, "invalid_rev"},
		{"no state", `{"expectedRev":0,"rev":1}`, 400, "invalid_state"},
		{"null", change(0, 1, `null`), 400, "invalid_state"},
		{"array", change(0, 1, `[]`), 400, "invalid_state"},
		{"text", change(0, 1, `"{}"`), 400, "invalid_state"},
		{"large state", change(0, 1, text(maxState)), 413, "state_too_large"},
		{"large body", change(0, 1, text(maxBody)), 413, "body_too_large"},
		{"large tail", change(0, 1, `{}`) + strings.Repeat(" ", maxBody), 413, "body_too_large"},
	} {
		status, body := f.call("PUT", demo, tc.body)
		want(t, tc.label, status, body, tc.status, fmt.Sprintf(`{"ok":false,"error":%q}`, tc.code))
	}
	status, _ := f.call("PUT", demo, change(0, 1, `{}`), "Content-Type", "text/plain")
	if status != 415 {
		t.Errorf("text/plain: got %d, want 415", status)
	}
	if f.bucket.puts != 0 {
		t.Error("a refused body reached the bucket")
	}

	// The largest state comes back whole.
	largest := text(maxState - len(text(0)))
	if status, body := f.call("PUT", demo, change(0, 1, largest)); status != 200 {
		t.Fatalf("largest state: %d %s", status, body)
	}
	f.restart(t)
	if status, body := f.call("GET", demo, ""); status != 200 || body != `{"rev":1,"state":`+largest+`}` {
		t.Errorf("largest state: got %d and %d bytes", status, len(body))
	}
}

func TestAStorageErrorReachesTheApp(t *testing.T) {
	f := newFixture(t)
	demo := f.idp.token(t, "live-apps", "demo")
	storage := `{"ok":false,"error":"storage_error"}`

	f.bucket.set(func(b *bucket) { b.failGet = 503 })
	status, body := f.call("GET", demo, "")
	want(t, "GET", status, body, 502, storage)
	status, body = f.call("PUT", demo, change(0, 1, `{}`))
	want(t, "PUT with an unknown revision", status, body, 502, storage)
	if f.bucket.puts != 0 {
		t.Error("a write without a known revision reached the bucket")
	}

	// An absent bucket is no empty state.
	f.bucket.set(func(b *bucket) { b.failGet, b.missing = 0, "NoSuchBucket" })
	status, body = f.call("GET", demo, "")
	want(t, "no bucket", status, body, 502, storage)
	f.bucket.set(func(b *bucket) { b.missing = "NoSuchKey" })

	// A write that fails can still be in the bucket, so the proxy reads it again.
	f.bucket.set(func(b *bucket) { b.failPut, b.putThenFail = 500, true })
	status, body = f.call("PUT", demo, change(0, 1, `{"a":1}`))
	want(t, "PUT", status, body, 502, storage)
	f.bucket.set(func(b *bucket) { b.failPut = 0 })
	status, body = f.call("PUT", demo, change(0, 1, `{"b":1}`))
	want(t, "PUT after a lost answer", status, body, 409, `{"ok":false,"error":"conflict","currentRev":1}`)
	f.bucket.set(func(b *bucket) { b.failPut, b.putThenFail = 500, false })
	f.call("PUT", demo, change(1, 2, `{}`))
	f.bucket.set(func(b *bucket) { b.failPut = 0 })
	status, body = f.call("PUT", demo, change(1, 2, `{}`))
	want(t, "PUT after a failed one", status, body, 200, `{"ok":true,"rev":2}`)

	for _, object := range []string{`{`, `[]`, `{"rev":0,"state":{}}`, `{"rev":1,"state":[]}`, `{"rev":1}`} {
		f.bucket.set(func(b *bucket) { b.objects["live-apps/demo/state.json"] = object })
		status, body = f.call("GET", demo, "")
		want(t, object, status, body, 502, storage)
	}

	// A failed GET clears the cached revision so a later PUT must re-read.
	f.bucket.set(func(b *bucket) { b.objects["live-apps/demo/state.json"] = `{"rev":2,"state":{"ok":true}}` })
	status, body = f.call("GET", demo, "")
	want(t, "good GET caches rev 2", status, body, 200, `{"rev":2,"state":{"ok":true}}`)
	f.bucket.set(func(b *bucket) { b.failGet = 503 })
	status, body = f.call("GET", demo, "")
	want(t, "failed GET invalidates cache", status, body, 502, storage)
	putsBefore := f.bucket.puts
	status, body = f.call("PUT", demo, change(2, 3, `{"stale":true}`))
	want(t, "PUT after failed GET re-reads", status, body, 502, storage)
	if f.bucket.puts != putsBefore {
		t.Error("PUT wrote using stale revision after a failed GET")
	}
	f.bucket.set(func(b *bucket) {
		b.failGet = 0
		b.objects["live-apps/demo/state.json"] = `{"rev":3,"state":{"newer":true}}`
	})
	status, body = f.call("PUT", demo, change(2, 3, `{"stale":true}`))
	want(t, "PUT sees newer rev after recovery", status, body, 409, `{"ok":false,"error":"conflict","currentRev":3}`)
}

func TestConcurrentWritesHaveOneWinner(t *testing.T) {
	f := newFixture(t)
	demo := f.idp.token(t, "live-apps", "demo")
	for expected := range 5 {
		var won, lost atomic.Int32
		var wait sync.WaitGroup
		for n := range 16 {
			wait.Go(func() {
				status, _ := f.call("PUT", demo, change(expected, expected+1, fmt.Sprintf(`{"n":%d}`, n)))
				switch status {
				case 200:
					won.Add(1)
				case 409:
					lost.Add(1)
				}
			})
		}
		wait.Wait()
		if won.Load() != 1 || lost.Load() != 15 {
			t.Fatalf("revision %d: %d won and %d lost", expected+1, won.Load(), lost.Load())
		}
	}
	if f.bucket.puts != 5 {
		t.Errorf("%d writes reached the bucket, want 5", f.bucket.puts)
	}
}

func TestTheLogHasNoStateAndNoToken(t *testing.T) {
	f := newFixture(t)
	demo := f.idp.token(t, "live-apps", "demo")
	f.call("PUT", demo, change(0, 1, `{"marker-key":"marker-value"}`))
	f.call("PUT", demo, `{"marker-field":"marker-value"}`)
	f.call("PUT", demo, `{"expectedRev":"marker-value"}`)
	f.call("GET", demo, "")
	f.call("GET", demo+"x", "")
	f.bucket.set(func(b *bucket) { b.objects["live-apps/demo/state.json"] = `{"rev":"marker-value"}` })
	f.call("GET", demo, "")
	logs := f.logs.String()
	if strings.Count(logs, "state call") != 6 || !strings.Contains(logs, "live-apps/demo/state.json") {
		t.Errorf("logs: %s", logs)
	}
	for _, secret := range []string{"marker", strings.Split(demo, ".")[2], "s3-secret", "GKtest"} {
		if strings.Contains(logs, secret) {
			t.Errorf("the log holds %q: %s", secret, logs)
		}
	}
}

func TestReadinessWaitsForKeysAndBucket(t *testing.T) {
	f := newFixture(t)
	probe := func(path string) (int, string) {
		w := httptest.NewRecorder()
		f.server.Handler().ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w.Code, w.Body.String()
	}
	f.idp.down.Store(true)
	f.bucket.set(func(b *bucket) { b.failHead = http.StatusForbidden })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.server.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(f.logs.String(), "key set fetch failed") || !strings.Contains(f.logs.String(), "bucket check failed"); {
		if time.Now().After(deadline) {
			t.Fatal("missing initial readiness failure logs")
		}
		time.Sleep(5 * time.Millisecond)
	}
	status, body := probe("/healthz")
	want(t, "health", status, body, 200, "ok\n")
	if status, _ = probe("/readyz"); status != 503 {
		t.Errorf("ready without keys or bucket: got %d, want 503", status)
	}
	status, body = f.call("GET", f.idp.token(t, "live-apps", "demo"), "")
	want(t, "a call without keys", status, body, 503, `{"ok":false,"error":"actor_keys_unavailable"}`)

	// Keys become available, but bucket key is not yet imported into Garage.
	f.idp.down.Store(false)
	time.Sleep(50 * time.Millisecond)
	if status, _ = probe("/readyz"); status != 503 {
		t.Errorf("ready without bucket access: got %d, want 503", status)
	}

	f.bucket.set(func(b *bucket) { b.failHead = 0 })
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if status, body = probe("/readyz"); status == 200 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the proxy does not get ready")
		}
	}
	want(t, "ready", status, body, 200, "ready\n")
}

func TestNewRefusesAnIncompleteConfiguration(t *testing.T) {
	f := newFixture(t)
	good := Config{Issuer: f.idp.url, Audience: "live-app-state", CAFile: f.idp.caFile, Atespaces: []string{"live-apps"}, Store: f.store}
	if _, err := New(good); err != nil {
		t.Fatal(err)
	}
	for label, edit := range map[string]func(*Config){
		"http issuer":     func(c *Config) { c.Issuer = "http://idp" },
		"no audience":     func(c *Config) { c.Audience = "" },
		"no atespace":     func(c *Config) { c.Atespaces = nil },
		"empty atespace":  func(c *Config) { c.Atespaces = []string{""} },
		"no store":        func(c *Config) { c.Store = nil },
		"no file for CAs": func(c *Config) { c.CAFile = filepath.Join(t.TempDir(), "none") },
	} {
		cfg := good
		edit(&cfg)
		if _, err := New(cfg); err == nil {
			t.Errorf("%s: no error", label)
		}
	}
	for _, endpoint := range []string{"", "garage:3900", "http://garage/path"} {
		if _, err := NewS3(endpoint, "garage", "b", "k", "s"); err == nil {
			t.Errorf("endpoint %q: no error", endpoint)
		}
	}
	if _, err := NewS3("http://garage", "garage", "b", "", "s"); err == nil {
		t.Error("no key ID: no error")
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestSignature pins the Authorization header for a fixed clock and key. The
// PUT and GET signatures were computed apart from this code with Python's hmac.
func TestSignature(t *testing.T) {
	c, err := NewS3("http://garage.garage.svc:3900", "garage", "live-app-state", "GKtest", "secret")
	if err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC) }
	var got []string
	c.http.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		_, signature, _ := strings.Cut(r.Header.Get("Authorization"), "Signature=")
		got = append(got, r.Method+" "+r.URL.String()+" "+signature)
		return nil, errors.New("stop")
	})
	_ = c.Put(context.Background(), "live-apps/demo/state.json", []byte(`{"rev":1,"state":{}}`))
	_, _ = c.Get(context.Background(), "live-apps/demo/state.json")
	url := " http://garage.garage.svc:3900/live-app-state/live-apps/demo/state.json "
	want := []string{"PUT" + url + "317a92d1031d014bdc68569ea2b2c03c9e6ab1b7f6abdc080f17b18daf708295", "GET" + url + "bc4e71c5cc0f8a5d76f18121be74c0c749bd369e41c4acc698e6c3860e0f0319"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got %q", got)
	}
}
