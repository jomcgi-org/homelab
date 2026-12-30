package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/store"
)

const (
	ciPath          = "/internal/v1/ci-attestations"
	testAttester    = "system:serviceaccount:t3-ate:t3-ate-bridge" // bridge-tok
	testCIReader    = "system:serviceaccount:default:rogue"        // unknown-tok
	internalSPIFFE  = "spiffe://cluster.local/ns/factory/sa/author-runner"
	ciAttesterToken = "bridge-tok"
	ciReaderToken   = "unknown-tok"
	internalToken   = "runner-tok"
)

// newCIHarness is the standard harness with an attester and a CI reader.
func newCIHarness(t *testing.T) *testHarness {
	t.Helper()
	h := newHarness(t, ModeStandard, "", nil)
	srv, err := New(Config{
		Mode:                     ModeStandard,
		Store:                    &store.Store{DB: h.roleDB},
		Objects:                  h.objects,
		ActorVerifier:            h.verifier,
		TokenReviewer:            h.reviewer,
		AllowedInternalSubjects:  []string{"system:serviceaccount:factory:author-runner"},
		AllowedInternalSPIFFEIDs: []string{internalSPIFFE},
		CIAttesterSubjects:       []string{testAttester},
		CIReaderSubjects:         []string{testCIReader},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.srv = srv
	return h
}

func ciAttestation(change func(map[string]any)) []byte {
	now := time.Now().UTC()
	body := map[string]any{
		"schema":              "candidate_ci_v1",
		"repository":          "jomcgi-org/homelab",
		"merge_base":          strings.Repeat("a", 40),
		"head_sha":            strings.Repeat("b", 40),
		"tree_sha":            strings.Repeat("c", 40),
		"profile_digest":      strings.Repeat("d", 64),
		"runner_image_digest": "sha256:" + strings.Repeat("e", 64),
		"passed_at":           now.Add(-time.Minute),
		"expires_at":          now.Add(time.Hour),
	}
	if change != nil {
		change(body)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	return raw
}

func ciQuery(change func(url.Values)) string {
	q := url.Values{
		"repository":     {"jomcgi-org/homelab"},
		"merge_base":     {strings.Repeat("a", 40)},
		"head_sha":       {strings.Repeat("b", 40)},
		"tree_sha":       {strings.Repeat("c", 40)},
		"profile_digest": {strings.Repeat("d", 64)},
	}
	if change != nil {
		change(q)
	}
	return ciPath + "?" + q.Encode()
}

func (h *testHarness) wantCI(t *testing.T, name string, rec *httptest.ResponseRecorder, status int) store.CandidateCI {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("%s: status = %d body=%s, want %d", name, rec.Code, rec.Body, status)
	}
	var out store.CandidateCI
	if status < 300 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	return out
}

func TestCIAttestationWriteAndRead(t *testing.T) {
	h := newCIHarness(t)
	h.wantCI(t, "read before the write", h.do(t, http.MethodGet, ciQuery(nil), internalToken, nil, nil), http.StatusNotFound)

	body := ciAttestation(nil)
	first := h.wantCI(t, "write", h.do(t, http.MethodPost, ciPath, ciAttesterToken, body, nil), http.StatusCreated)
	if first.AttestationID == "" || first.Schema != store.CandidateCISchema || first.AttesterSubject != testAttester {
		t.Fatalf("write = %+v, want an ID, the schema and the reviewed subject", first)
	}
	if again := h.wantCI(t, "repeat", h.do(t, http.MethodPost, ciPath, ciAttesterToken, body, nil), http.StatusOK); again != first {
		t.Fatalf("repeat = %+v, want %+v", again, first)
	}
	other := ciAttestation(func(b map[string]any) { b["runner_image_digest"] = "sha256:" + strings.Repeat("f", 64) })
	h.wantCI(t, "other image", h.do(t, http.MethodPost, ciPath, ciAttesterToken, other, nil), http.StatusConflict)

	for _, token := range []string{internalToken, ciReaderToken} {
		if got := h.wantCI(t, "read by "+token, h.do(t, http.MethodGet, ciQuery(nil), token, nil, nil), http.StatusOK); got != first {
			t.Fatalf("read by %s = %+v, want %+v", token, got, first)
		}
	}
	h.wantCI(t, "read of another profile", h.do(t, http.MethodGet, ciQuery(func(q url.Values) {
		q.Set("profile_digest", strings.Repeat("0", 64))
	}), internalToken, nil, nil), http.StatusNotFound)
	h.wantCI(t, "read with no tree", h.do(t, http.MethodGet, ciQuery(func(q url.Values) {
		q.Del("tree_sha")
	}), internalToken, nil, nil), http.StatusBadRequest)

	if _, err := h.ownerDB.ExecContext(context.Background(), `
		UPDATE factory_v2.candidate_ci
		SET passed_at = now() - interval '2 hours', expires_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	h.wantCI(t, "read of an expired record", h.do(t, http.MethodGet, ciQuery(nil), internalToken, nil, nil), http.StatusNotFound)
}

func TestCIAttestationRefusesOtherCallers(t *testing.T) {
	h := newCIHarness(t)
	actor := h.actorToken(t, "ate-ci", "ci-runner-1", "uid-1")
	body := ciAttestation(nil)
	for name, tc := range map[string]struct {
		token   string
		headers map[string]string
		write   int
		read    int
	}{
		"no token":                      {"", nil, http.StatusUnauthorized, http.StatusUnauthorized},
		"actor JWT":                     {actor, nil, http.StatusForbidden, http.StatusForbidden},
		"actor JWT in X-Api-Key":        {"", map[string]string{"X-Api-Key": actor}, http.StatusForbidden, http.StatusForbidden},
		"actor JWT beside the attester": {ciAttesterToken, map[string]string{"X-Api-Key": actor}, http.StatusForbidden, http.StatusForbidden},
		"attester":                      {ciAttesterToken, nil, http.StatusCreated, http.StatusForbidden},
		"internal caller":               {internalToken, nil, http.StatusForbidden, http.StatusOK},
		"CI reader":                     {ciReaderToken, nil, http.StatusForbidden, http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := h.ownerDB.ExecContext(context.Background(), `DELETE FROM factory_v2.candidate_ci`); err != nil {
				t.Fatal(err)
			}
			h.wantCI(t, "write", h.do(t, http.MethodPost, ciPath, tc.token, body, tc.headers), tc.write)
			if tc.write != http.StatusCreated {
				h.wantCI(t, "seed", h.do(t, http.MethodPost, ciPath, ciAttesterToken, body, nil), http.StatusCreated)
			}
			h.wantCI(t, "read", h.do(t, http.MethodGet, ciQuery(nil), tc.token, nil, tc.headers), tc.read)
		})
	}

	// A CI reader gets no other internal route.
	h.wantCI(t, "grants for a CI reader", h.do(t, http.MethodGet, "/internal/v1/grants?workflow_id=w&atespace=a", ciReaderToken, nil, nil), http.StatusForbidden)

	// An internal mTLS caller can read, but cannot write.
	spiffe, err := url.Parse(internalSPIFFE)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{URIs: []*url.URL{spiffe}}
	mtls := func(method, path string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(string(body)))
		req.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}, VerifiedChains: [][]*x509.Certificate{{cert}}}
		rec := httptest.NewRecorder()
		h.srv.ServeHTTP(rec, req)
		return rec
	}
	if rec := mtls(http.MethodPost, ciPath, body); rec.Code != http.StatusForbidden && rec.Code != http.StatusUnauthorized {
		t.Fatalf("mTLS write = %d, want a refusal", rec.Code)
	}
	if rec := mtls(http.MethodGet, ciQuery(func(q url.Values) { q.Set("head_sha", strings.Repeat("0", 40)) }), nil); rec.Code != http.StatusNotFound {
		t.Fatalf("mTLS read = %d, want 404", rec.Code)
	}
}

func TestCIAttestationWithNoAttesterFailsClosed(t *testing.T) {
	h := newHarness(t, ModeStandard, "", nil) // CIAttesterSubjects is empty.
	for _, token := range []string{internalToken, ciAttesterToken, ciReaderToken, h.actorToken(t, "ate-ci", "ci-runner-1", "uid-1")} {
		h.wantCI(t, "write", h.do(t, http.MethodPost, ciPath, token, ciAttestation(nil), nil), http.StatusForbidden)
	}
}

func TestCIAttestationRefusesInvalidRequests(t *testing.T) {
	h := newCIHarness(t)
	now := time.Now().UTC()
	for name, change := range map[string]func(map[string]any){
		"schema":           func(b map[string]any) { b["schema"] = "candidate_ci_v2" },
		"short SHA":        func(b map[string]any) { b["head_sha"] = "abc" },
		"SHA with symbols": func(b map[string]any) { b["merge_base"] = strings.Repeat("g", 40) },
		"no tree":          func(b map[string]any) { delete(b, "tree_sha") },
		"profile digest":   func(b map[string]any) { b["profile_digest"] = "sha256:" + strings.Repeat("d", 64) },
		"image tag":        func(b map[string]any) { b["runner_image_digest"] = "runner:latest" },
		"expired":          func(b map[string]any) { b["expires_at"] = now.Add(-time.Second) },
		"future pass":      func(b map[string]any) { b["passed_at"] = now.Add(30 * time.Minute) },
		"too long":         func(b map[string]any) { b["expires_at"] = now.Add(25 * time.Hour) },
		"own attester":     func(b map[string]any) { b["attester_subject"] = testAttester },
	} {
		h.wantCI(t, name, h.do(t, http.MethodPost, ciPath, ciAttesterToken, ciAttestation(change), nil), http.StatusBadRequest)
	}
}

func TestIntsecModeHasNoCIAttestations(t *testing.T) {
	h := newHarness(t, ModeIntsec, "", nil)
	h.wantCI(t, "write", h.do(t, http.MethodPost, ciPath, internalToken, ciAttestation(nil), nil), http.StatusNotFound)
	h.wantCI(t, "read", h.do(t, http.MethodGet, ciQuery(nil), internalToken, nil, nil), http.StatusNotFound)

	for name, change := range map[string]func(*Config){
		"attester": func(c *Config) { c.CIAttesterSubjects = []string{testAttester} },
		"reader":   func(c *Config) { c.CIReaderSubjects = []string{testCIReader} },
	} {
		cfg := Config{
			Mode: ModeIntsec, Store: &store.Store{DB: h.roleDB}, Objects: h.objects,
			ActorVerifier: h.verifier, TokenReviewer: h.reviewer,
		}
		change(&cfg)
		if _, err := New(cfg); err == nil || !strings.Contains(err.Error(), "intsec") {
			t.Errorf("%s in intsec mode: %v, want an error", name, err)
		}
	}
}
