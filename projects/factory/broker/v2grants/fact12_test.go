// invariant: FACT-12
package v2grants

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/broker/grant"
	"github.com/jomcgi/homelab/projects/factory/broker/internal/fakes"
	"github.com/jomcgi/homelab/projects/factory/broker/metrics"
	"github.com/jomcgi/homelab/projects/factory/broker/relay"
	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/pgtest"
	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/store"
)

func TestMain(m *testing.M) {
	os.Exit(pgtest.Main(m))
}

type staticTokenSource struct{}

func (staticTokenSource) Grant() string { return "codex-primary" }
func (staticTokenSource) AccessToken(context.Context) (grant.Token, error) {
	return grant.Token{AccessToken: "codex-access", AccountID: "acct-1"}, nil
}

func (staticTokenSource) RefreshRejected(context.Context, string) (grant.Token, error) {
	return grant.Token{AccessToken: "codex-access-2", AccountID: "acct-1"}, nil
}

func newV2RelayFixture(t *testing.T, db *sql.DB, upstream string, defaultEstimate int64) (*relay.Relay, *relay.Claude, http.Handler, *fakes.IdP, fakes.Signer) {
	t.Helper()
	idp := fakes.NewIdP(t)
	signer := fakes.NewECSigner(t, "k-fact12")
	idp.Publish(signer)
	verifier, err := actorjwt.New(actorjwt.Options{
		Issuer:     idp.URL,
		Audience:   "factory-broker",
		HTTPClient: idp.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}

	tokenFile := filepath.Join(t.TempDir(), "claude-token")
	if err := os.WriteFile(tokenFile, []byte("sk-ant-test-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	v2Store := &Store{DB: db, DefaultEstimateMicros: defaultEstimate}
	m := metrics.New()
	codexRelay := &relay.Relay{
		Verifier: verifier,
		Tokens:   staticTokenSource{},
		V2Grants: v2Store,
		Upstream: upstream,
		Client:   http.DefaultClient,
		Metrics:  m,
		Logger:   slog.Default(),
	}
	claudeRelay := &relay.Claude{
		Verifier:   verifier,
		V2Grants:   v2Store,
		APIKeyMode: true,
		TokenFile:  tokenFile,
		Upstream:   upstream,
		Client:     http.DefaultClient,
		Metrics:    m,
		Logger:     slog.Default(),
		// Legacy static allowlist kept for legacy session-* actors only.
		ModelAllowlist: map[string][]string{
			"actor/factory-r-homelab/session-*": {"claude-sonnet-4-5"},
		},
	}
	pinHandler := TaskPinHandler(verifier, v2Store, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"main_sha":"9999999999999999999999999999999999999999"}`))
	}))
	return codexRelay, claudeRelay, pinHandler, idp, signer
}

func signActor(t *testing.T, idp *fakes.IdP, signer fakes.Signer, atespace, actor, uid string) string {
	t.Helper()
	claims := fakes.ActorClaims(idp.URL, "factory-broker", atespace, actor, time.Now())
	claims["actor.ate.dev"] = map[string]string{
		"atespace":  atespace,
		"actorName": actor,
		"actorUID":  uid,
	}
	return signer.Sign(t, claims)
}

// TestFACT12ConcurrentStreamsEnforceMaxConcurrencyAtomically proves that when
// max_concurrency = 1 on a durable v2 grant, a second concurrent stream is
// rejected atomically with HTTP 429 before dialing upstream.
func TestFACT12ConcurrentStreamsEnforceMaxConcurrencyAtomically(t *testing.T) {
	ctx := context.Background()
	ownerDB, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer ownerDB.Close()

	artifactsDB := pgtest.OpenAsRole(t, ownerDB, "factory_v2_artifacts")
	brokerDB := pgtest.OpenAsRole(t, ownerDB, "factory_broker_accounting")
	artStore := &store.Store{DB: artifactsDB}

	if _, _, err := artStore.ReserveGrant(ctx, store.ReserveGrantParams{
		TurnID:         "turn-conc-1",
		WorkflowID:     "wi/homelab/HOME/500",
		TurnSeq:        1,
		Atespace:       "factory-r-homelab",
		PoolNamespace:  "factory-r-homelab",
		PoolName:       "coder-v2",
		ActorName:      "coder-conc-1",
		Role:           "coder",
		ModelAllowlist: []string{"claude-sonnet-4-5"},
		TaskPin:        "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		OutputPrefix:   "v2/runs/500/1",
		MaxConcurrency: 1,
		MaxSpendMicros: 500_000,
		ExpiresAt:      time.Now().UTC().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := artStore.ActivateGrant(ctx, "turn-conc-1", "uid-conc-1"); err != nil {
		t.Fatal(err)
	}

	firstInFlight := make(chan struct{})
	releaseFirst := make(chan struct{})
	var upstreamHits atomic.Int32

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		rc := http.NewResponseController(w)
		_, _ = w.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"claude-sonnet-4-5\",\"usage\":{\"input_tokens\":100,\"cache_read_input_tokens\":0,\"cache_creation_input_tokens\":0}}}\n\n"))
		_ = rc.Flush()
		select {
		case firstInFlight <- struct{}{}:
		default:
		}
		<-releaseFirst
		_, _ = w.Write([]byte("event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":20}}\n\n"))
		_, _ = w.Write([]byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
		_ = rc.Flush()
	}))
	defer upstream.Close()

	_, claudeRelay, _, idp, signer := newV2RelayFixture(t, brokerDB, upstream.URL, 100_000)
	tok := signActor(t, idp, signer, "factory-r-homelab", "coder-conc-1", "uid-conc-1")

	makeClaudeReq := func() *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/anthropic/v1/messages", strings.NewReader(`{"model":"claude-sonnet-4-5","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("User-Agent", "claude-cli/2.1.329")
		req.Header.Set("X-App", "cli")
		return req
	}

	var wg sync.WaitGroup
	wg.Add(1)
	rec1 := httptest.NewRecorder()
	go func() {
		defer wg.Done()
		claudeRelay.ServeHTTP(rec1, makeClaudeReq())
	}()

	// Wait until call 1 is actively streaming from upstream.
	<-firstInFlight

	// Concurrent call 2 MUST fail with 429 BEFORE hitting upstream.
	rec2 := httptest.NewRecorder()
	claudeRelay.ServeHTTP(rec2, makeClaudeReq())
	if rec2.Code != http.StatusTooManyRequests {
		t.Fatalf("second concurrent call status = %d body=%s, want 429", rec2.Code, rec2.Body.String())
	}
	if upstreamHits.Load() != 1 {
		t.Fatalf("upstream hit count = %d, want 1 (second call must be rejected before dial)", upstreamHits.Load())
	}

	// Complete call 1; concurrency slot releases and call 3 succeeds.
	close(releaseFirst)
	wg.Wait()
	if rec1.Code != http.StatusOK {
		t.Fatalf("first call status = %d body=%s, want 200", rec1.Code, rec1.Body.String())
	}

	rec3 := httptest.NewRecorder()
	claudeRelay.ServeHTTP(rec3, makeClaudeReq())
	if rec3.Code != http.StatusOK {
		t.Fatalf("third call after completion status = %d body=%s, want 200", rec3.Code, rec3.Body.String())
	}
}

// TestFACT12BrokerRestartSurvivalAndRevocation proves:
//  1. Spend reserved by an uncertain/interrupted call before a broker restart
//     survives in Postgres and causes a fresh broker instance to reject calls
//     exceeding remaining budget with HTTP 429.
//  2. Revoking the grant immediately causes the broker to fail closed with HTTP 403.
//  3. Task pins and INTSEC grants resolve through factory_v2.broker_lookup_grant.
func TestFACT12BrokerRestartSurvivalAndRevocation(t *testing.T) {
	ctx := context.Background()
	ownerDB, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer ownerDB.Close()

	artifactsDB := pgtest.OpenAsRole(t, ownerDB, "factory_v2_artifacts")
	artStore := &store.Store{DB: artifactsDB}
	const wantSHA = "abcdef0123456789abcdef0123456789abcdef01"

	if _, _, err := artStore.ReserveGrant(ctx, store.ReserveGrantParams{
		TurnID:         "turn-restart-1",
		WorkflowID:     "wi/homelab/HOME/600",
		TurnSeq:        1,
		Atespace:       "factory-r-homelab",
		PoolNamespace:  "factory-r-homelab",
		PoolName:       "coder-v2",
		ActorName:      "coder-restart-1",
		Role:           "coder",
		ModelAllowlist: []string{"gpt-5-codex"},
		TaskPin:        wantSHA,
		OutputPrefix:   "v2/runs/600/1",
		MaxConcurrency: 2,
		MaxSpendMicros: 150_000, // Only enough for one 100_000 reservation!
		ExpiresAt:      time.Now().UTC().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := artStore.ActivateGrant(ctx, "turn-restart-1", "uid-restart-1"); err != nil {
		t.Fatal(err)
	}

	// Broker Instance 1 hits an upstream that drops the connection abruptly
	// (uncertain outcome -> 100_000 stays conservatively reserved in Postgres!).
	flakyUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		conn, _, err := hj.Hijack()
		if err == nil {
			conn.Close()
		}
	}))
	defer flakyUpstream.Close()

	brokerDB1 := pgtest.OpenAsRole(t, ownerDB, "factory_broker_accounting")
	codex1, _, pin1, idp1, signer1 := newV2RelayFixture(t, brokerDB1, flakyUpstream.URL, 100_000)
	tok1 := signActor(t, idp1, signer1, "factory-r-homelab", "coder-restart-1", "uid-restart-1")

	// Verify v2 task pin resolves via broker_lookup_grant while legacy session-* still delegates.
	pinReq := httptest.NewRequest(http.MethodGet, "/v1/task-analysis-pin", nil)
	pinReq.Header.Set("Authorization", "Bearer "+tok1)
	pinRec := httptest.NewRecorder()
	pin1.ServeHTTP(pinRec, pinReq)
	if pinRec.Code != http.StatusOK {
		t.Fatalf("v2 task-pin status = %d body=%s, want 200", pinRec.Code, pinRec.Body.String())
	}
	var pinResp struct {
		MainSHA string `json:"main_sha"`
	}
	if err := json.Unmarshal(pinRec.Body.Bytes(), &pinResp); err != nil || pinResp.MainSHA != wantSHA {
		t.Fatalf("v2 task-pin response = %q, want %s", pinRec.Body.String(), wantSHA)
	}

	// Call on Broker 1 fails with upstream unreachable -> reservation settled as UNCERTAIN!
	req1 := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader([]byte(`{"model":"gpt-5-codex","input":"hi"}`)))
	req1.Header.Set("Authorization", "Bearer "+tok1)
	rec1 := httptest.NewRecorder()
	codex1.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusBadGateway {
		t.Fatalf("broker1 flaky call status = %d, want 502", rec1.Code)
	}

	// Simulate full broker restart: close brokerDB1 and construct brand-new Broker Instance 2
	// pointing at a healthy upstream and fresh DB connection pool.
	brokerDB1.Close()

	var healthyHits atomic.Int32
	healthyUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		healthyHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_ok","model":"gpt-5-codex","usage":{"input_tokens":10,"output_tokens":5}}`))
	}))
	defer healthyUpstream.Close()

	brokerDB2 := pgtest.OpenAsRole(t, ownerDB, "factory_broker_accounting")
	codex2, _, _, idp2, signer2 := newV2RelayFixture(t, brokerDB2, healthyUpstream.URL, 100_000)
	tok2 := signActor(t, idp2, signer2, "factory-r-homelab", "coder-restart-1", "uid-restart-1")

	// Broker 2 sees 100_000 conservatively reserved from before restart -> requesting another
	// 100_000 exceeds 150_000 budget -> MUST reject with HTTP 429 before dialing upstream!
	req2 := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader([]byte(`{"model":"gpt-5-codex","input":"hi again"}`)))
	req2.Header.Set("Authorization", "Bearer "+tok2)
	rec2 := httptest.NewRecorder()
	codex2.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusTooManyRequests {
		t.Fatalf("broker2 post-restart over-budget status = %d body=%s, want 429", rec2.Code, rec2.Body.String())
	}
	if healthyHits.Load() != 0 {
		t.Fatalf("broker2 dialed upstream despite exhausted budget: hits=%d", healthyHits.Load())
	}

	// Now create Broker 3 with a smaller 40_000 estimate (fits in remaining 50_000),
	// verify it succeeds, then REVOKE the grant and verify immediate 403 fail-closed!
	codex3, _, _, idp3, signer3 := newV2RelayFixture(t, brokerDB2, healthyUpstream.URL, 40_000)
	tok3 := signActor(t, idp3, signer3, "factory-r-homelab", "coder-restart-1", "uid-restart-1")

	req3 := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader([]byte(`{"model":"gpt-5-codex","input":"small"}`)))
	req3.Header.Set("Authorization", "Bearer "+tok3)
	rec3 := httptest.NewRecorder()
	codex3.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("broker3 within remaining budget status = %d body=%s, want 200", rec3.Code, rec3.Body.String())
	}

	// Revoke the grant immediately.
	if _, err := artStore.RevokeGrant(ctx, "turn-restart-1"); err != nil {
		t.Fatal(err)
	}

	req4 := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader([]byte(`{"model":"gpt-5-codex","input":"after revoke"}`)))
	req4.Header.Set("Authorization", "Bearer "+tok3)
	rec4 := httptest.NewRecorder()
	codex3.ServeHTTP(rec4, req4)
	if rec4.Code != http.StatusForbidden {
		t.Fatalf("revoked grant status = %d body=%s, want 403", rec4.Code, rec4.Body.String())
	}
	if healthyHits.Load() != 1 {
		t.Fatalf("revoked call dialed upstream: hits=%d, want 1", healthyHits.Load())
	}
}

// TestFACT12IntsecAndLegacySessionCoexistence proves factory_broker_accounting
// enforces factory-intsec grants while legacy session-* actors keep using
// static allowlists and legacy task-pin routing during migration.
func TestFACT12IntsecAndLegacySessionCoexistence(t *testing.T) {
	ctx := context.Background()
	ownerDB, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer ownerDB.Close()

	intsecDB := pgtest.OpenAsRole(t, ownerDB, "factory_v2_intsec")
	brokerDB := pgtest.OpenAsRole(t, ownerDB, "factory_broker_accounting")
	intsecStore := &store.Store{DB: intsecDB}

	if _, _, err := intsecStore.ReserveGrant(ctx, store.ReserveGrantParams{
		TurnID:         "turn-intsec-broker-1",
		WorkflowID:     "pass/intsec/1",
		TurnSeq:        1,
		Atespace:       "factory-intsec",
		PoolNamespace:  "factory-intsec",
		PoolName:       "intsec",
		ActorName:      "intsec-turn-1",
		Role:           "intsec",
		ModelAllowlist: []string{"claude-opus-4-5"},
		TaskPin:        "1234567890abcdef1234567890abcdef12345678",
		OutputPrefix:   "v2/runs/intsec/1",
		MaxConcurrency: 1,
		MaxSpendMicros: 500_000,
		ExpiresAt:      time.Now().UTC().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := intsecStore.ActivateGrant(ctx, "turn-intsec-broker-1", "uid-intsec-b1"); err != nil {
		t.Fatal(err)
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_ok","model":"claude-opus-4-5","usage":{"input_tokens":50,"output_tokens":10}}`))
	}))
	defer upstream.Close()

	_, claudeRelay, pinHandler, idp, signer := newV2RelayFixture(t, brokerDB, upstream.URL, 50_000)

	// 1. factory-intsec actor allowed on claude-opus-4-5, rejected on claude-sonnet-4-5.
	intsecTok := signActor(t, idp, signer, "factory-intsec", "intsec-turn-1", "uid-intsec-b1")
	reqDenied := httptest.NewRequest(http.MethodPost, "/anthropic/v1/messages", strings.NewReader(`{"model":"claude-sonnet-4-5","max_tokens":32,"messages":[]}`))
	reqDenied.Header.Set("Authorization", "Bearer "+intsecTok)
	reqDenied.Header.Set("User-Agent", "claude-cli/2.1.329")
	reqDenied.Header.Set("X-App", "cli")
	recDenied := httptest.NewRecorder()
	claudeRelay.ServeHTTP(recDenied, reqDenied)
	if recDenied.Code != http.StatusForbidden {
		t.Fatalf("intsec disallowed model status = %d body=%s, want 403", recDenied.Code, recDenied.Body.String())
	}

	reqAllowed := httptest.NewRequest(http.MethodPost, "/anthropic/v1/messages", strings.NewReader(`{"model":"claude-opus-4-5","max_tokens":32,"messages":[]}`))
	reqAllowed.Header.Set("Authorization", "Bearer "+intsecTok)
	reqAllowed.Header.Set("User-Agent", "claude-cli/2.1.329")
	reqAllowed.Header.Set("X-App", "cli")
	recAllowed := httptest.NewRecorder()
	claudeRelay.ServeHTTP(recAllowed, reqAllowed)
	if recAllowed.Code != http.StatusOK {
		t.Fatalf("intsec allowed model status = %d body=%s, want 200", recAllowed.Code, recAllowed.Body.String())
	}

	// 2. Legacy session-* actor still delegates to static allowlist and legacy task pin.
	legacyTok := signActor(t, idp, signer, "factory-r-homelab", "session-abc123", "uid-legacy-1")
	reqLegacy := httptest.NewRequest(http.MethodPost, "/anthropic/v1/messages", strings.NewReader(`{"model":"claude-sonnet-4-5","max_tokens":32,"messages":[]}`))
	reqLegacy.Header.Set("Authorization", "Bearer "+legacyTok)
	reqLegacy.Header.Set("User-Agent", "claude-cli/2.1.329")
	reqLegacy.Header.Set("X-App", "cli")
	recLegacy := httptest.NewRecorder()
	claudeRelay.ServeHTTP(recLegacy, reqLegacy)
	if recLegacy.Code != http.StatusOK {
		t.Fatalf("legacy session-* Claude call status = %d body=%s, want 200", recLegacy.Code, recLegacy.Body.String())
	}

	pinReq := httptest.NewRequest(http.MethodGet, "/v1/task-analysis-pin", nil)
	pinReq.Header.Set("Authorization", "Bearer "+legacyTok)
	pinRec := httptest.NewRecorder()
	pinHandler.ServeHTTP(pinRec, pinReq)
	if pinRec.Code != http.StatusOK || !strings.Contains(pinRec.Body.String(), "9999999999999999999999999999999999999999") {
		t.Fatalf("legacy task-pin delegation failed: status=%d body=%s", pinRec.Code, pinRec.Body.String())
	}
}
