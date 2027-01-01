package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	authenticationv1 "k8s.io/api/authentication/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/broker/auth"
	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/pgtest"
	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/s3"
	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/store"
)

type testIdP struct {
	*httptest.Server
	kid string
	key *ecdsa.PrivateKey
}

func newTestIdP(t *testing.T) *testIdP {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	idp := &testIdP{kid: "k1", key: key}
	size := (key.Curve.Params().BitSize + 7) / 8
	jwk := map[string]string{
		"kty": "EC",
		"kid": idp.kid,
		"use": "sig",
		"alg": "ES384",
		"crv": "P-384",
		"x":   base64.RawURLEncoding.EncodeToString(key.X.FillBytes(make([]byte, size))),
		"y":   base64.RawURLEncoding.EncodeToString(key.Y.FillBytes(make([]byte, size))),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": idp.URL, "jwks_uri": idp.URL + "/openid/v1/jwks"})
	})
	mux.HandleFunc("GET /openid/v1/jwks", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{jwk}})
	})
	idp.Server = httptest.NewTLSServer(mux)
	t.Cleanup(idp.Close)
	return idp
}

func (idp *testIdP) signActor(t *testing.T, audience, atespace, actor, uid string) string {
	t.Helper()
	now := time.Now()
	hdr, _ := json.Marshal(map[string]string{"typ": "JWT", "alg": "ES384", "kid": idp.kid})
	claims, _ := json.Marshal(map[string]any{
		"iss": idp.URL,
		"sub": "actor/" + atespace + "/" + actor,
		"aud": []string{audience},
		"exp": now.Add(15 * time.Minute).Unix(),
		"nbf": now.Add(-5 * time.Minute).Unix(),
		"iat": now.Unix(),
		"actor.ate.dev": map[string]string{
			"atespace":  atespace,
			"actorName": actor,
			"actorUID":  uid,
		},
	})
	input := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(claims)
	digest := sha512.Sum384([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, idp.key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	size := (idp.key.Curve.Params().BitSize + 7) / 8
	sig := append(r.FillBytes(make([]byte, size)), s.FillBytes(make([]byte, size))...)
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestMain(m *testing.M) {
	os.Exit(pgtest.Main(m))
}

type memObjects struct {
	mu      sync.Mutex
	objects map[string][]byte
	puts    int
}

func newMemObjects() *memObjects {
	return &memObjects{objects: make(map[string][]byte)}
}

func (m *memObjects) List(_ context.Context, prefix string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var keys []string
	for key := range m.objects {
		if strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	return keys, nil
}

func (m *memObjects) Get(_ context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.objects[key]
	if !ok {
		return nil, s3.ErrNotFound
	}
	return append([]byte(nil), b...), nil
}

func (m *memObjects) Put(_ context.Context, key string, body []byte, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.puts++
	m.objects[key] = append([]byte(nil), body...)
	return nil
}

func shaHex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

type testHarness struct {
	ownerDB  *sql.DB
	roleDB   *sql.DB
	objects  *memObjects
	idp      *testIdP
	verifier *actorjwt.Verifier
	reviewer *auth.Reviewer
	srv      *Server
	reg      *prometheus.Registry
}

func newHarness(t *testing.T, mode string, otlpEndpoint string, ownedPools []store.PoolKey) *testHarness {
	t.Helper()
	ownerDB, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ownerDB.Close() })

	role := "factory_v2_artifacts"
	if mode == ModeIntsec {
		role = "factory_v2_intsec"
	}
	roleDB := pgtest.OpenAsRole(t, ownerDB, role)

	idp := newTestIdP(t)
	verifier, err := actorjwt.New(actorjwt.Options{
		Issuer:     idp.URL,
		Audience:   "factory-artifacts",
		HTTPClient: idp.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}

	k8sClient := fake.NewSimpleClientset()
	k8sClient.PrependReactor("create", "tokenreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		tr := action.(k8stesting.CreateAction).GetObject().(*authenticationv1.TokenReview)
		switch tr.Spec.Token {
		case "runner-tok":
			tr.Status = authenticationv1.TokenReviewStatus{
				Authenticated: true,
				Audiences:     []string{"factory-artifacts"},
				User:          authenticationv1.UserInfo{Username: "system:serviceaccount:factory:author-runner"},
			}
		case "storyboard-tok":
			tr.Status = authenticationv1.TokenReviewStatus{
				Authenticated: true, Audiences: []string{"factory-artifacts"},
				User: authenticationv1.UserInfo{Username: "system:serviceaccount:factory:factory-storyboard"},
			}
		case "bridge-tok":
			tr.Status = authenticationv1.TokenReviewStatus{
				Authenticated: true,
				Audiences:     []string{"factory-artifacts"},
				User:          authenticationv1.UserInfo{Username: "system:serviceaccount:t3-ate:t3-ate-bridge"},
			}
		case "unknown-tok":
			tr.Status = authenticationv1.TokenReviewStatus{
				Authenticated: true,
				Audiences:     []string{"factory-artifacts"},
				User:          authenticationv1.UserInfo{Username: "system:serviceaccount:default:rogue"},
			}
		default:
			tr.Status = authenticationv1.TokenReviewStatus{Authenticated: false}
		}
		return true, tr, nil
	})
	reviewer := &auth.Reviewer{Client: k8sClient, Audience: "factory-artifacts"}

	st := &store.Store{DB: roleDB}
	obj := newMemObjects()
	reg := prometheus.NewRegistry()
	m := NewMetrics()
	m.Register(reg, st, ownedPools, nil)

	srv, err := New(Config{
		Mode:                     mode,
		Store:                    st,
		Objects:                  obj,
		ActorVerifier:            verifier,
		TokenReviewer:            reviewer,
		StoryboardReaderSubjects: []string{"system:serviceaccount:factory:factory-storyboard"},
		AllowedInternalSubjects:  []string{"system:serviceaccount:factory:author-runner"},
		AllowedInternalSPIFFEIDs: []string{"spiffe://cluster.local/ns/factory/sa/author-runner"},
		AllowedStreamSubjects:    []string{"system:serviceaccount:t3-ate:t3-ate-bridge"},
		OTLPEndpoint:             otlpEndpoint,
		Metrics:                  m,
	})
	if err != nil {
		t.Fatalf("server.New(%s): %v", mode, err)
	}
	return &testHarness{
		ownerDB:  ownerDB,
		roleDB:   roleDB,
		objects:  obj,
		idp:      idp,
		verifier: verifier,
		reviewer: reviewer,
		srv:      srv,
		reg:      reg,
	}
}

func (h *testHarness) actorToken(t *testing.T, atespace, actor, uid string) string {
	t.Helper()
	return h.idp.signActor(t, "factory-artifacts", atespace, actor, uid)
}

func (h *testHarness) do(t *testing.T, method, path, token string, body []byte, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, path, r)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.srv.ServeHTTP(rec, req)
	return rec
}

func TestWriteOnceBlobsCommitAndAssignmentLifecycle(t *testing.T) {
	h := newHarness(t, ModeStandard, "", []store.PoolKey{{PoolNamespace: "factory-r-homelab", PoolName: "coder-v2"}})
	h.objects.objects["v2/base/homelab/prompt.md"] = []byte("fix the bug")

	reserveBody := []byte(`{
		"turn_id": "turn-100",
		"workflow_id": "wi/homelab/HOME/100",
		"turn_seq": 1,
		"atespace": "factory-r-homelab",
		"pool_namespace": "factory-r-homelab",
		"pool_name": "coder-v2",
		"actor_name": "coder-turn-100-g1",
		"generation": 1,
		"role": "coder",
		"model_allowlist": ["claude-sonnet-4-5"],
		"task_pin": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"input_keys": [{"name": "prompt.md", "s3_key": "v2/base/homelab/prompt.md", "sha256": "` + shaHex([]byte("fix the bug")) + `"}],
		"output_prefix": "v2/runs/wf100/0001-turn-100",
		"max_concurrency": 1,
		"max_spend_micros": 500000,
		"ttl_seconds": 3600
	}`)

	// Unauthorized internal caller rejected.
	if rec := h.do(t, http.MethodPost, "/internal/v1/grants/reserve", "unknown-tok", reserveBody, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("rogue internal caller status = %d, want 403", rec.Code)
	}

	// Reserve -> 201 Created.
	if rec := h.do(t, http.MethodPost, "/internal/v1/grants/reserve", "runner-tok", reserveBody, nil); rec.Code != http.StatusCreated {
		t.Fatalf("reserve status = %d body=%s, want 201", rec.Code, rec.Body.String())
	}
	// Idempotent reserve retry -> 200 OK.
	if rec := h.do(t, http.MethodPost, "/internal/v1/grants/reserve", "runner-tok", reserveBody, nil); rec.Code != http.StatusOK {
		t.Fatalf("idempotent reserve status = %d, want 200", rec.Code)
	}
	// Mismatched reserve -> 409 Conflict.
	conflictBody := bytes.ReplaceAll(reserveBody, []byte(`"coder"`), []byte(`"reviewer"`))
	if rec := h.do(t, http.MethodPost, "/internal/v1/grants/reserve", "runner-tok", conflictBody, nil); rec.Code != http.StatusConflict {
		t.Fatalf("conflicting reserve status = %d, want 409", rec.Code)
	}

	// Check pending demand metric while reserved == 1.
	mfs, err := h.reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var gotPending float64 = -1
	for _, mf := range mfs {
		if mf.GetName() == "factory_worker_pool_demand" {
			for _, m := range mf.GetMetric() {
				gotPending = m.GetGauge().GetValue()
			}
		}
	}
	if gotPending != 1 {
		t.Fatalf("pending demand metric = %v, want 1", gotPending)
	}

	// Activate rejects empty actor_uid.
	if rec := h.do(t, http.MethodPost, "/internal/v1/grants/turn-100/activate", "runner-tok", []byte(`{"actor_uid":""}`), nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty actor_uid activate status = %d, want 400", rec.Code)
	}
	// Activate succeeds with non-empty actor_uid.
	if rec := h.do(t, http.MethodPost, "/internal/v1/grants/turn-100/activate", "runner-tok", []byte(`{"actor_uid":"uid-100"}`), nil); rec.Code != http.StatusOK {
		t.Fatalf("activate status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}

	// After activate (before the actor is placed and sends its first progress),
	// pending demand stays 1 so scale-to-zero Systrap pools wake during ResumeActor.
	mfs, _ = h.reg.Gather()
	gotPending = -1
	for _, mf := range mfs {
		if mf.GetName() == "factory_worker_pool_demand" {
			for _, m := range mf.GetMetric() {
				gotPending = m.GetGauge().GetValue()
			}
		}
	}
	if gotPending != 1 {
		t.Fatalf("pending demand metric after activate = %v, want 1", gotPending)
	}

	actorTok := h.actorToken(t, "factory-r-homelab", "coder-turn-100-g1", "uid-100")

	// Empty ActorUID fails closed with 401!
	emptyUIDTok := h.actorToken(t, "factory-r-homelab", "coder-turn-100-g1", "")
	if rec := h.do(t, http.MethodGet, "/v1/assignment", emptyUIDTok, nil, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("empty ActorUID status = %d, want 401", rec.Code)
	}

	// GET /v1/assignment & GET /v1/inputs/prompt.md.
	if rec := h.do(t, http.MethodGet, "/v1/assignment", actorTok, nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("assignment status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	rec := h.do(t, http.MethodGet, "/v1/inputs/prompt.md", actorTok, nil, nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "fix the bug" {
		t.Fatalf("get allowed input: status=%d body=%q", rec.Code, rec.Body.String())
	}
	if rec := h.do(t, http.MethodGet, "/v1/inputs/secret.md", actorTok, nil, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("get disallowed input status = %d, want 403", rec.Code)
	}

	// POST /v1/progress clears pending demand to 0 (exported as zero series for owned pool).
	if rec := h.do(t, http.MethodPost, "/v1/progress", actorTok, []byte(`{"status":"running tests"}`), nil); rec.Code != http.StatusOK {
		t.Fatalf("progress status = %d, want 200", rec.Code)
	}
	mfs, _ = h.reg.Gather()
	gotPending = -1
	for _, mf := range mfs {
		if mf.GetName() == "factory_worker_pool_demand" {
			for _, m := range mf.GetMetric() {
				gotPending = m.GetGauge().GetValue()
			}
		}
	}
	if gotPending != 0 {
		t.Fatalf("pending demand metric after progress = %v, want 0", gotPending)
	}

	// PUT /v1/blobs/result.json: bad SHA -> 400.
	blobV1 := []byte(`{"summary":"done"}`)
	blobV1SHA := shaHex(blobV1)
	if rec := h.do(t, http.MethodPut, "/v1/blobs/result.json", actorTok, blobV1, map[string]string{"X-Content-SHA256": shaHex([]byte("wrong"))}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad sha put status = %d, want 400", rec.Code)
	}

	// Valid PUT -> 201 Created.
	if rec := h.do(t, http.MethodPut, "/v1/blobs/result.json", actorTok, blobV1, map[string]string{"X-Content-SHA256": blobV1SHA}); rec.Code != http.StatusCreated {
		t.Fatalf("first put status = %d body=%s, want 201", rec.Code, rec.Body.String())
	}
	putsAfterFirst := h.objects.puts

	// Identical retry -> 200 OK (and no redundant S3 write).
	if rec := h.do(t, http.MethodPut, "/v1/blobs/result.json", actorTok, blobV1, map[string]string{"X-Content-SHA256": blobV1SHA}); rec.Code != http.StatusOK {
		t.Fatalf("idempotent put status = %d, want 200", rec.Code)
	}
	if h.objects.puts != putsAfterFirst {
		t.Fatalf("idempotent put wrote to S3 again: %d vs %d", h.objects.puts, putsAfterFirst)
	}

	// Mismatched content for same name -> 409 Conflict, S3 untouched!
	blobV2 := []byte(`{"summary":"tampered"}`)
	if rec := h.do(t, http.MethodPut, "/v1/blobs/result.json", actorTok, blobV2, map[string]string{"X-Content-SHA256": shaHex(blobV2)}); rec.Code != http.StatusConflict {
		t.Fatalf("mismatch put status = %d, want 409", rec.Code)
	}

	// POST /v1/commit missing blob -> 400.
	missingManifest := []byte(`{"turn_id":"turn-100","blobs":[{"name":"patch.bundle","sha256":"` + shaHex([]byte("x")) + `"}]}`)
	if rec := h.do(t, http.MethodPost, "/v1/commit", actorTok, missingManifest, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("commit missing blob status = %d, want 400", rec.Code)
	}

	// POST /v1/commit valid manifest -> 200 OK.
	manifest := []byte(`{"turn_id":"turn-100","blobs":[{"name":"result.json","sha256":"` + blobV1SHA + `","size_bytes":18}]}`)
	if rec := h.do(t, http.MethodPost, "/v1/commit", actorTok, manifest, nil); rec.Code != http.StatusOK {
		t.Fatalf("commit status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	// Identical commit retry -> 200 OK.
	if rec := h.do(t, http.MethodPost, "/v1/commit", actorTok, manifest, nil); rec.Code != http.StatusOK {
		t.Fatalf("idempotent commit retry status = %d, want 200", rec.Code)
	}
	// Different commit manifest -> 409 Conflict.
	otherManifest := []byte(`{"turn_id":"turn-100","blobs":[]}`)
	if rec := h.do(t, http.MethodPost, "/v1/commit", actorTok, otherManifest, nil); rec.Code != http.StatusConflict {
		t.Fatalf("conflicting commit status = %d, want 409", rec.Code)
	}

	// A committed turn is no longer active, but the name of its actor still finds it.
	for query, want := range map[string]string{
		"":                               `{"grants":[]}`,
		"&actor_name=coder-turn-100-g1":  `{"grants":[{"turn_id":"turn-100","workflow_id":"wi/homelab/HOME/100","atespace":"factory-r-homelab","actor_name":"coder-turn-100-g1","actor_uid":"uid-100","generation":1,"state":"committed"}]}`,
		"&actor_name=coder-turn-100-g10": `{"grants":[]}`,
	} {
		rec := h.do(t, http.MethodGet, "/internal/v1/grants?atespace=factory-r-homelab"+query, "runner-tok", nil, nil)
		if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || got != want {
			t.Fatalf("list grants %q: status=%d body=%s, want %s", query, rec.Code, got, want)
		}
	}
	// Its staged inputs stay readable for internal callers, and only those that the grant lists.
	const inputs = "/internal/v1/grants/turn-100/inputs/"
	if rec := h.do(t, http.MethodGet, inputs+"prompt.md", "runner-tok", nil, nil); rec.Code != http.StatusOK || rec.Body.String() != "fix the bug" {
		t.Fatalf("internal get input: status=%d body=%q", rec.Code, rec.Body.String())
	}
	if rec := h.do(t, http.MethodGet, inputs+"secret.md", "runner-tok", nil, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("internal get unlisted input: status=%d, want 403", rec.Code)
	}
	if rec := h.do(t, http.MethodGet, inputs+"prompt.md", "unknown-tok", nil, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("rogue get input: status=%d, want 403", rec.Code)
	}
	if rec := h.do(t, http.MethodGet, "/internal/v1/grants/turn-404/inputs/prompt.md", "runner-tok", nil, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("get input of an unknown turn: status=%d, want 404", rec.Code)
	}
	if rec := h.do(t, http.MethodGet, "/internal/v1/grants?atespace="+IntsecAtespace+"&actor_name=coder-turn-100-g1", "runner-tok", nil, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("list grants of a forbidden atespace: status=%d, want 403", rec.Code)
	}

	// Internal Apply worker can read committed blob and manifest.json via proxy.
	blobRec := h.do(t, http.MethodGet, "/internal/v1/turns/turn-100/blobs/result.json", "runner-tok", nil, nil)
	if blobRec.Code != http.StatusOK || blobRec.Body.String() != string(blobV1) || blobRec.Header().Get("X-Content-SHA256") != blobV1SHA {
		t.Fatalf("internal get blob failed: status=%d body=%q sha=%q", blobRec.Code, blobRec.Body.String(), blobRec.Header().Get("X-Content-SHA256"))
	}
	manifestRec := h.do(t, http.MethodGet, "/internal/v1/turns/turn-100/blobs/manifest.json", "runner-tok", nil, nil)
	if manifestRec.Code != http.StatusOK || manifestRec.Body.String() != string(manifest) || manifestRec.Header().Get("X-Content-SHA256") != shaHex(manifest) {
		t.Fatalf("internal get manifest.json failed: status=%d body=%q sha=%q", manifestRec.Code, manifestRec.Body.String(), manifestRec.Header().Get("X-Content-SHA256"))
	}

	// Internal Apply worker can write post-commit control-plane blobs (e.g. frozen_pr_body.md)
	// write-once and read them back via GET /internal/v1/turns/{turn_id}/blobs/{name}.
	frozenBody := []byte("Factory delivery for HOME-100.\n\nRefs HOME-100\n")
	frozenHeaders := map[string]string{"Content-Type": "text/markdown", "X-Content-SHA256": shaHex(frozenBody)}
	if rec := h.do(t, http.MethodPut, "/internal/v1/turns/turn-100/blobs/frozen_pr_body.md", "runner-tok", frozenBody, frozenHeaders); rec.Code != http.StatusCreated {
		t.Fatalf("internal post-commit put blob status = %d body=%s, want 201", rec.Code, rec.Body.String())
	}
	if rec := h.do(t, http.MethodPut, "/internal/v1/turns/turn-100/blobs/frozen_pr_body.md", "runner-tok", frozenBody, frozenHeaders); rec.Code != http.StatusOK {
		t.Fatalf("internal post-commit idempotent put blob status = %d, want 200", rec.Code)
	}
	if rec := h.do(t, http.MethodPut, "/internal/v1/turns/turn-100/blobs/frozen_pr_body.md", "runner-tok", []byte("mutated"), nil); rec.Code != http.StatusConflict {
		t.Fatalf("internal post-commit conflicting put blob status = %d, want 409", rec.Code)
	}
	frozenRec := h.do(t, http.MethodGet, "/internal/v1/turns/turn-100/blobs/frozen_pr_body.md", "runner-tok", nil, nil)
	if frozenRec.Code != http.StatusOK || frozenRec.Body.String() != string(frozenBody) || frozenRec.Header().Get("X-Content-SHA256") != shaHex(frozenBody) {
		t.Fatalf("internal get frozen_pr_body.md failed: status=%d body=%q", frozenRec.Code, frozenRec.Body.String())
	}

	// Internal mTLS SPIFFE ID authentication works without Bearer token.
	spiffeURI, _ := url.Parse("spiffe://cluster.local/ns/factory/sa/author-runner")
	cert := &x509.Certificate{URIs: []*url.URL{spiffeURI}}
	req := httptest.NewRequest(http.MethodGet, "/internal/v1/grants/turn-100", nil)
	req.TLS = &tls.ConnectionState{
		PeerCertificates: []*x509.Certificate{cert},
		VerifiedChains:   [][]*x509.Certificate{{cert}},
	}
	mtlsRec := httptest.NewRecorder()
	h.srv.ServeHTTP(mtlsRec, req)
	if mtlsRec.Code != http.StatusOK {
		t.Fatalf("internal mTLS GET grant status = %d body=%s, want 200", mtlsRec.Code, mtlsRec.Body.String())
	}
}

func TestLiveSSEFanOut(t *testing.T) {
	h := newHarness(t, ModeStandard, "", nil)
	ts := httptest.NewServer(h.srv)
	defer ts.Close()

	reserveBody := []byte(`{
		"turn_id": "turn-sse-1",
		"workflow_id": "wi/homelab/HOME/200",
		"turn_seq": 1,
		"atespace": "factory-r-homelab",
		"pool_namespace": "factory-r-homelab",
		"pool_name": "coder-v2",
		"actor_name": "coder-sse-1",
		"role": "coder",
		"output_prefix": "v2/runs/sse/1",
		"ttl_seconds": 600
	}`)
	if rec := h.do(t, http.MethodPost, "/internal/v1/grants/reserve", "runner-tok", reserveBody, nil); rec.Code != http.StatusCreated {
		t.Fatalf("reserve: %d %s", rec.Code, rec.Body.String())
	}
	if rec := h.do(t, http.MethodPost, "/internal/v1/grants/turn-sse-1/activate", "runner-tok", []byte(`{"actor_uid":"uid-sse-1"}`), nil); rec.Code != http.StatusOK {
		t.Fatalf("activate: %d %s", rec.Code, rec.Body.String())
	}
	actorTok := h.actorToken(t, "factory-r-homelab", "coder-sse-1", "uid-sse-1")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/v1/turns/turn-sse-1/stream", nil)
	req.Header.Set("Authorization", "Bearer bridge-tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("unexpected SSE response: status=%d ct=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	// Publish events from the actor in a goroutine.
	go func() {
		post := func(body string) {
			r, _ := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL+"/v1/events", strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer "+actorTok)
			res, err := http.DefaultClient.Do(r)
			if err == nil {
				res.Body.Close()
			}
		}
		post(`{"type":"thought","seq":1,"payload":{"text":"checking"}}`)
		post(`{"type":"text","seq":2,"payload":{"text":"hello world"}}`)
		post(`{"type":"done","seq":3,"payload":{"exit":0}}`)
	}()

	var received []string
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "event: ") {
			received = append(received, strings.TrimPrefix(line, "event: "))
		}
	}
	if len(received) != 3 || received[0] != "thought" || received[1] != "text" || received[2] != "done" {
		t.Fatalf("received SSE events = %v, want [thought text done]", received)
	}
}

// A 401 tells an actor that its token is bad.
func TestActorWithoutAKeySetGets503(t *testing.T) {
	h := newHarness(t, ModeStandard, "", nil)
	token := h.actorToken(t, "factory-r-homelab", "coder-1", "uid-1")
	h.idp.Close()
	// The second request comes inside the verifier's refetch interval.
	for range 2 {
		rec := h.do(t, http.MethodGet, "/v1/assignment", token, nil, nil)
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "30" ||
			!strings.Contains(rec.Body.String(), "actor_keys_unavailable") {
			t.Errorf("status = %d, headers %v, body %s", rec.Code, rec.Header(), rec.Body)
		}
	}
	if rec := h.do(t, http.MethodGet, "/v1/assignment", "no-token", nil, nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("status of a bad token = %d, want 401", rec.Code)
	}
}

func TestIntsecModeRefusesOTLPAndIsolatesAtespace(t *testing.T) {
	ownerDB, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer ownerDB.Close()
	intsecDB := pgtest.OpenAsRole(t, ownerDB, "factory_v2_intsec")
	idp := newTestIdP(t)
	verifier, _ := actorjwt.New(actorjwt.Options{Issuer: idp.URL, Audience: "factory-artifacts", HTTPClient: idp.Client()})

	// 1. intsec mode MUST refuse to construct when OTLP endpoint is configured.
	if _, err := New(Config{
		Mode:          ModeIntsec,
		Store:         &store.Store{DB: intsecDB},
		Objects:       newMemObjects(),
		ActorVerifier: verifier,
		OTLPEndpoint:  "http://tempo.observability:4318",
	}); err == nil {
		t.Fatal("expected New(ModeIntsec) with OTLPEndpoint to fail")
	}

	// 2. intsec instance accepts factory-intsec, rejects standard atespace, and has no /v1/otel/traces route.
	h := newHarness(t, ModeIntsec, "", []store.PoolKey{{PoolNamespace: "factory-intsec", PoolName: "intsec"}})
	stdReserve := []byte(`{
		"turn_id": "turn-wrong-ns",
		"workflow_id": "wf",
		"turn_seq": 1,
		"atespace": "factory-r-homelab",
		"pool_namespace": "factory-r-homelab",
		"pool_name": "coder-v2",
		"actor_name": "coder-1",
		"role": "coder",
		"output_prefix": "v2/runs/x/1",
		"ttl_seconds": 600
	}`)
	if rec := h.do(t, http.MethodPost, "/internal/v1/grants/reserve", "runner-tok", stdReserve, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("intsec server allowed non-intsec reserve: status=%d, want 403", rec.Code)
	}

	intsecReserve := []byte(`{
		"turn_id": "turn-intsec-ok",
		"workflow_id": "pass/intsec/1",
		"turn_seq": 1,
		"atespace": "factory-intsec",
		"pool_namespace": "factory-intsec",
		"pool_name": "intsec",
		"actor_name": "intsec-1",
		"role": "intsec",
		"output_prefix": "v2/runs/intsec/1",
		"ttl_seconds": 600
	}`)
	if rec := h.do(t, http.MethodPost, "/internal/v1/grants/reserve", "runner-tok", intsecReserve, nil); rec.Code != http.StatusCreated {
		t.Fatalf("intsec reserve status=%d body=%s, want 201", rec.Code, rec.Body.String())
	}
	if rec := h.do(t, http.MethodPost, "/internal/v1/grants/turn-intsec-ok/activate", "runner-tok", []byte(`{"actor_uid":"uid-i1"}`), nil); rec.Code != http.StatusOK {
		t.Fatalf("intsec activate status=%d, want 200", rec.Code)
	}

	actorTok := h.actorToken(t, "factory-intsec", "intsec-1", "uid-i1")
	// /v1/otel/traces MUST NOT be registered in intsec mode (returns 404).
	if rec := h.do(t, http.MethodPost, "/v1/otel/traces", actorTok, []byte(`{"resourceSpans":[]}`), nil); rec.Code != http.StatusNotFound {
		t.Fatalf("intsec /v1/otel/traces status=%d, want 404", rec.Code)
	}

	// Standard mode relays scrubbed OTLP spans.
	var relayedBody string
	otlpCollector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		relayedBody = string(b)
		w.WriteHeader(http.StatusOK)
	}))
	defer otlpCollector.Close()

	stdH := newHarness(t, ModeStandard, otlpCollector.URL, nil)
	stdOK := []byte(`{
		"turn_id": "turn-std-otlp",
		"workflow_id": "wf-otlp",
		"turn_seq": 1,
		"atespace": "factory-r-homelab",
		"pool_namespace": "factory-r-homelab",
		"pool_name": "coder-v2",
		"actor_name": "coder-otlp",
		"role": "coder",
		"output_prefix": "v2/runs/otlp/1",
		"ttl_seconds": 600
	}`)
	if rec := stdH.do(t, http.MethodPost, "/internal/v1/grants/reserve", "runner-tok", stdOK, nil); rec.Code != http.StatusCreated {
		t.Fatalf("std reserve: %d", rec.Code)
	}
	if rec := stdH.do(t, http.MethodPost, "/internal/v1/grants/turn-std-otlp/activate", "runner-tok", []byte(`{"actor_uid":"uid-otlp"}`), nil); rec.Code != http.StatusOK {
		t.Fatalf("std activate: %d", rec.Code)
	}
	stdTok := stdH.actorToken(t, "factory-r-homelab", "coder-otlp", "uid-otlp")
	payload := `{"resourceSpans":[{"scopeSpans":[{"spans":[{"name":"step","attributes":[{"key":"gen_ai.request.model","value":{"stringValue":"claude-sonnet-4-5"}},{"key":"prompt","value":{"stringValue":"DROP_ME"}}]}]}]}]}`
	if rec := stdH.do(t, http.MethodPost, "/v1/otel/traces", stdTok, []byte(payload), nil); rec.Code != http.StatusOK {
		t.Fatalf("std OTLP relay status=%d body=%s, want 200", rec.Code, rec.Body.String())
	}
	if strings.Contains(relayedBody, "DROP_ME") || !strings.Contains(relayedBody, "turn-std-otlp") {
		t.Fatalf("unexpected relayed OTLP body: %s", relayedBody)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(relayedBody), &parsed); err != nil {
		t.Fatalf("relayed body not valid JSON: %v", err)
	}
}

func TestActorReadsOnlyBlobsOfItsOwnTurn(t *testing.T) {
	h := newHarness(t, ModeStandard, "", nil)
	token := map[string]string{}
	for _, id := range []string{"turn-a", "turn-b"} {
		reserve := []byte(`{"turn_id":"` + id + `","workflow_id":"wi/homelab/HOME/` + id + `","turn_seq":1,
			"atespace":"factory-r-homelab","pool_namespace":"factory-r-homelab","pool_name":"coder-v2",
			"actor_name":"coder-` + id + `","generation":1,"role":"coder","output_prefix":"v2/runs/` + id + `",
			"max_concurrency":1,"ttl_seconds":3600}`)
		if rec := h.do(t, http.MethodPost, "/internal/v1/grants/reserve", "runner-tok", reserve, nil); rec.Code != http.StatusCreated {
			t.Fatalf("reserve %s = %d %s", id, rec.Code, rec.Body.String())
		}
		if rec := h.do(t, http.MethodPost, "/internal/v1/grants/"+id+"/activate", "runner-tok", []byte(`{"actor_uid":"uid-`+id+`"}`), nil); rec.Code != http.StatusOK {
			t.Fatalf("activate %s = %d %s", id, rec.Code, rec.Body.String())
		}
		token[id] = h.actorToken(t, "factory-r-homelab", "coder-"+id, "uid-"+id)
		blob := []byte("blob of " + id)
		if rec := h.do(t, http.MethodPut, "/v1/blobs/session/cli_state.jsonl.gz", token[id], blob, map[string]string{"X-Content-SHA256": shaHex(blob)}); rec.Code != http.StatusCreated {
			t.Fatalf("put %s = %d %s", id, rec.Code, rec.Body.String())
		}
	}
	get := func(turn, name, tok string, want int) *httptest.ResponseRecorder {
		t.Helper()
		rec := h.do(t, http.MethodGet, "/v1/turns/"+turn+"/blobs/"+name, tok, nil, nil)
		if rec.Code != want {
			t.Fatalf("GET %s of %s = %d %s, want %d", name, turn, rec.Code, rec.Body.String(), want)
		}
		return rec
	}
	const name = "session/cli_state.jsonl.gz"
	own := func() {
		t.Helper()
		rec := get("turn-a", name, token["turn-a"], http.StatusOK)
		if rec.Body.String() != "blob of turn-a" || rec.Header().Get("X-Content-SHA256") != shaHex([]byte("blob of turn-a")) {
			t.Fatalf("own blob = %q, headers %v", rec.Body.String(), rec.Header())
		}
	}
	own()
	get("turn-a", "missing.json", token["turn-a"], http.StatusNotFound)

	// Another turn is forbidden, and the answer does not tell if it exists.
	other := get("turn-b", name, token["turn-a"], http.StatusForbidden)
	absent := get("turn-none", name, token["turn-a"], http.StatusForbidden)
	if other.Body.String() != absent.Body.String() {
		t.Fatalf("answers differ: %q and %q", other.Body.String(), absent.Body.String())
	}
	get("turn-a", name, "", http.StatusUnauthorized)
	get("turn-a", name, "runner-tok", http.StatusUnauthorized)

	// The actor can read its blobs after its commit, but not after a revoke.
	manifest := []byte(`{"turn_id":"turn-a","blobs":[{"name":"` + name + `","sha256":"` + shaHex([]byte("blob of turn-a")) + `","size_bytes":14}]}`)
	if rec := h.do(t, http.MethodPost, "/v1/commit", token["turn-a"], manifest, nil); rec.Code != http.StatusOK {
		t.Fatalf("commit = %d %s", rec.Code, rec.Body.String())
	}
	own()
	if rec := get("turn-a", "manifest.json", token["turn-a"], http.StatusOK); !bytes.Equal(rec.Body.Bytes(), manifest) {
		t.Fatalf("manifest = %q", rec.Body.String())
	}
	if rec := h.do(t, http.MethodPost, "/internal/v1/grants/turn-b/revoke", "runner-tok", []byte(`{"reason":"test"}`), nil); rec.Code != http.StatusOK {
		t.Fatalf("revoke = %d %s", rec.Code, rec.Body.String())
	}
	get("turn-b", name, token["turn-b"], http.StatusForbidden)
}

// The control plane raises the abort generation, and only the actor of that
// grant reads it, in its assignment and with each heartbeat.
func TestAbortGenerationReachesOnlyTheActorOfTheGrant(t *testing.T) {
	h := newHarness(t, ModeStandard, "", nil)
	for _, name := range []string{"a", "b"} {
		body := `{"turn_id":"turn-` + name + `","workflow_id":"wf-` + name + `","turn_seq":1,"atespace":"factory-r-homelab",
			"pool_namespace":"factory-r-homelab","pool_name":"coder-v2","actor_name":"actor-` + name + `","role":"coder",
			"output_prefix":"v2/runs/` + name + `","ttl_seconds":600}`
		if rec := h.do(t, http.MethodPost, "/internal/v1/grants/reserve", "runner-tok", []byte(body), nil); rec.Code != http.StatusCreated {
			t.Fatalf("reserve = %d %s", rec.Code, rec.Body)
		}
	}
	const path = "/internal/v1/grants/turn-a/abort"
	post := func(path, token, body string, want int) {
		t.Helper()
		if rec := h.do(t, http.MethodPost, path, token, []byte(body), nil); rec.Code != want {
			t.Fatalf("POST %s %s = %d %s, want %d", path, body, rec.Code, rec.Body, want)
		}
	}
	post(path, "runner-tok", `{"abort_generation":1}`, http.StatusConflict) // not active yet
	for _, name := range []string{"a", "b"} {
		post("/internal/v1/grants/turn-"+name+"/activate", "runner-tok", `{"actor_uid":"uid-`+name+`"}`, http.StatusOK)
	}
	actorA := h.actorToken(t, "factory-r-homelab", "actor-a", "uid-a")
	actorB := h.actorToken(t, "factory-r-homelab", "actor-b", "uid-b")

	post(path, "unknown-tok", `{"abort_generation":1}`, http.StatusForbidden)
	if rec := h.do(t, http.MethodPost, path, actorA, []byte(`{"abort_generation":1}`), nil); rec.Code < 400 {
		t.Fatalf("an actor aborted a turn: %d", rec.Code)
	}
	post(path, "runner-tok", `{}`, http.StatusBadRequest)
	post(path, "runner-tok", `{"abort_generation":1,"actor":"x"}`, http.StatusBadRequest)
	post(path, "runner-tok", `{"abort_generation":5}`, http.StatusConflict)
	post("/internal/v1/grants/turn-x/abort", "runner-tok", `{"abort_generation":1}`, http.StatusNotFound)
	post(path, "runner-tok", `{"abort_generation":1}`, http.StatusOK)
	post(path, "runner-tok", `{"abort_generation":1}`, http.StatusOK)

	for token, want := range map[string]int64{actorA: 1, actorB: 0} {
		// A mesh header names no grant and changes nothing.
		headers := map[string]string{"X-Ate-Mesh-Abort-Generation": "9"}
		for _, rec := range []*httptest.ResponseRecorder{
			h.do(t, http.MethodPost, "/v1/progress", token, []byte(`{"phase":"running"}`), headers),
			h.do(t, http.MethodGet, "/v1/assignment", token, nil, headers),
		} {
			var got struct {
				AbortGeneration int64 `json:"abort_generation"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK || got.AbortGeneration != want {
				t.Fatalf("abort generation = %d (%d %s), want %d", got.AbortGeneration, rec.Code, rec.Body, want)
			}
		}
	}
	rec := h.do(t, http.MethodGet, "/internal/v1/grants?atespace=factory-r-homelab&workflow_id=wf-b", "runner-tok", nil, nil)
	if !strings.Contains(rec.Body.String(), "turn-b") || strings.Contains(rec.Body.String(), "turn-a") {
		t.Fatalf("grants of wf-b = %s", rec.Body)
	}
}
