package grant

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/internal/fakes"
	"github.com/jomcgi/homelab/projects/factory/broker/metrics"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/broker"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/provider"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/provider/codexchatgpt"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/quota"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/store"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

const (
	namespace = "factory"
	prefix    = "factory-broker-grant-"
	grantName = "codex-primary"
)

type harness struct {
	auth    *fakes.OpenAIAuth
	client  *fake.Clientset
	store   *store.SecretStore
	metrics *metrics.Metrics
	mgr     *Manager
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	auth := fakes.NewOpenAIAuth(t)
	client := fake.NewSimpleClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: prefix + grantName, Namespace: namespace}})
	m := metrics.New()
	mgr := New(Options{
		Grant: grantName, Client: client, Namespace: namespace, SecretPrefix: prefix,
		Adapter:             &codexchatgpt.Adapter{Issuer: auth.URL, HTTPClient: auth.Client()},
		RefreshBeforeExpiry: 24 * time.Hour, MaxGrantAge: 7 * 24 * time.Hour, Metrics: m,
	})
	return &harness{auth: auth, client: client, store: &store.SecretStore{Client: client, Namespace: namespace, NamePrefix: prefix}, metrics: m, mgr: mgr}
}

// seed stores a grant issued by the fake, last refreshed at lastRefresh and
// expiring at expiresAt.
func (h *harness) seed(t *testing.T, lastRefresh, expiresAt time.Time) (access, refresh string) {
	t.Helper()
	_, refresh = h.auth.Issue()
	access = fakes.AccessToken("acct-1", expiresAt, "seed")
	if err := h.store.SaveGrant(store.Grant{Name: grantName, LastRefresh: lastRefresh, TokenBundle: store.TokenBundle{
		AccessToken: access, RefreshToken: refresh, ExpiresAt: expiresAt, AccountID: "acct-1",
	}}); err != nil {
		t.Fatal(err)
	}
	return access, refresh
}

func (h *harness) stored(t *testing.T) store.Grant {
	t.Helper()
	g, err := h.store.LoadGrant(grantName)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func (h *harness) state(state string) float64 {
	return testutil.ToFloat64(h.metrics.GrantState.WithLabelValues(grantName, state))
}

func TestFreshGrantIsNotRefreshed(t *testing.T) {
	h := newHarness(t)
	now := time.Now().UTC()
	access, _ := h.seed(t, now.Add(-time.Hour), now.Add(5*24*time.Hour))
	tok, err := h.mgr.AccessToken(context.Background())
	if err != nil || tok.AccessToken != access || tok.AccountID != "acct-1" {
		t.Fatalf("AccessToken() = %+v, %v", tok, err)
	}
	if h.auth.RefreshCalls() != 0 {
		t.Fatalf("refresh calls = %d, want 0", h.auth.RefreshCalls())
	}
	if h.state("ready") != 1 {
		t.Fatal("grant state is not ready")
	}
}

func TestRefreshWhenNearExpiryOrOld(t *testing.T) {
	now := time.Now().UTC()
	for name, seed := range map[string][2]time.Time{
		"under 24h from expiry": {now.Add(-time.Hour), now.Add(20 * time.Hour)},
		"7 days old":            {now.Add(-8 * 24 * time.Hour), now.Add(3 * 24 * time.Hour)},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			access, refresh := h.seed(t, seed[0], seed[1])
			tok, err := h.mgr.AccessToken(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if tok.AccessToken == access {
				t.Fatal("served the old access token")
			}
			// Written before use: the Secret already holds what was served.
			g := h.stored(t)
			if g.TokenBundle.AccessToken != tok.AccessToken || g.TokenBundle.RefreshToken == refresh || g.TokenBundle.RefreshToken == "" {
				t.Fatalf("stored grant not rotated before use: %+v", g.TokenBundle)
			}
			if g.TokenBundle.AccountID != "acct-1" || time.Until(g.TokenBundle.ExpiresAt) < 9*24*time.Hour {
				t.Fatalf("stored grant = %+v", g.TokenBundle)
			}
			if h.auth.RefreshCalls() != 1 {
				t.Fatalf("refresh calls = %d", h.auth.RefreshCalls())
			}
		})
	}
}

func TestRefreshTokenReusedRereadsSecret(t *testing.T) {
	h := newHarness(t)
	now := time.Now().UTC()
	_, stale := h.seed(t, now.Add(-time.Hour), now.Add(time.Hour))
	// Another writer already rotated the stale token and saved the result.
	rotated := h.auth.Rotate()
	h.auth.BeforeReuse(func(token string) {
		if token != stale {
			return
		}
		g, err := h.store.LoadGrant(grantName)
		if err != nil {
			t.Error(err)
			return
		}
		g.TokenBundle.RefreshToken = rotated
		g.LastRefresh = time.Now().UTC().Add(-time.Minute)
		if err := h.store.SaveGrant(g); err != nil {
			t.Error(err)
		}
	})
	tok, err := h.mgr.AccessToken(context.Background())
	if err != nil {
		t.Fatalf("AccessToken after reuse: %v", err)
	}
	if g := h.stored(t); g.TokenBundle.AccessToken != tok.AccessToken || g.TokenBundle.RefreshToken == rotated {
		t.Fatalf("stored grant after reuse retry = %+v", g.TokenBundle)
	}
	if got := testutil.ToFloat64(h.metrics.Refresh.ReusedRetries); got != 1 {
		t.Fatalf("reused retries = %v", got)
	}
}

func TestInvalidGrant(t *testing.T) {
	now := time.Now().UTC()
	t.Run("expired access token", func(t *testing.T) {
		h := newHarness(t)
		h.seed(t, now.Add(-9*24*time.Hour), now.Add(-time.Minute))
		h.auth.Revoke()
		if _, err := h.mgr.AccessToken(context.Background()); !errors.Is(err, ErrLoginRequired) {
			t.Fatalf("AccessToken() error = %v, want ErrLoginRequired", err)
		}
		calls := h.auth.RefreshCalls()
		if _, err := h.mgr.AccessToken(context.Background()); !errors.Is(err, ErrLoginRequired) {
			t.Fatalf("second AccessToken() error = %v", err)
		}
		if h.auth.RefreshCalls() != calls {
			t.Fatal("a dead grant kept calling the token endpoint")
		}
		if h.state("login_required") != 1 || h.state("ready") != 0 {
			t.Fatal("grant state is not login_required")
		}
	})
	t.Run("access token still valid", func(t *testing.T) {
		h := newHarness(t)
		access, _ := h.seed(t, now.Add(-time.Hour), now.Add(20*time.Hour))
		h.auth.Revoke()
		tok, err := h.mgr.AccessToken(context.Background())
		if err != nil || tok.AccessToken != access {
			t.Fatalf("AccessToken() = %+v, %v; want the still-valid stored token", tok, err)
		}
		if h.state("login_required") != 1 {
			t.Fatal("grant state does not report the dead refresh token")
		}
	})
	t.Run("no grant", func(t *testing.T) {
		h := newHarness(t)
		if _, err := h.mgr.AccessToken(context.Background()); !errors.Is(err, ErrLoginRequired) {
			t.Fatalf("empty grant error = %v", err)
		}
	})
}

func TestLostRotationExposesRefreshBlockAndPreservesCachedAccess(t *testing.T) {
	for _, validAccess := range []bool{false, true} {
		name := "expired access"
		if validAccess {
			name = "valid access"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.mgr.opts.RetryAfter = time.Nanosecond
			now := time.Now().UTC()
			expiry := now.Add(-time.Minute)
			if validAccess {
				expiry = now.Add(time.Hour)
			}
			access, _ := h.seed(t, now.Add(-time.Hour), expiry)
			original := h.stored(t)
			h.auth.DropNextRefreshResponse()
			// The first failure is only a transport error, so it stays transient.
			tok, err := h.mgr.AccessToken(context.Background())
			if validAccess {
				if err != nil || tok.AccessToken != access {
					t.Fatal("lost response discarded the still-valid access token")
				}
			} else if !errors.Is(err, ErrUnavailable) {
				t.Fatalf("lost response error = %v, want ErrUnavailable", err)
			}
			if h.state("login_required") != 0 || h.state("refresh_blocked") != 0 || h.auth.RefreshCalls() != 1 {
				t.Fatal("transport failure was classified as a consumed token")
			}
			for i := 0; i < 3; i++ {
				tok, err = h.mgr.AccessToken(context.Background())
				if validAccess {
					if err != nil || tok.AccessToken != access {
						t.Fatal("consumed refresh token discarded the still-valid access token")
					}
				} else if !errors.Is(err, ErrUnavailable) {
					t.Fatalf("reconciliation error = %v, want ErrUnavailable", err)
				}
			}
			if h.auth.RefreshCalls() != 3 || h.state("login_required") != 0 || h.state("refresh_blocked") != 1 {
				t.Fatal("reconciliation retried the provider or prematurely required login")
			}
			h.mgr.Check(context.Background())
			if testutil.ToFloat64(h.metrics.RefreshOutcomes.WithLabelValues(grantName, "refresh_blocked")) != 1 {
				t.Fatal("periodic check did not report the refresh block")
			}
			if h.stored(t) != original {
				t.Fatal("failed recovery changed the stored grant")
			}
			if validAccess {
				original.TokenBundle.ExpiresAt = now.Add(-time.Minute)
				if err := h.store.SaveGrant(original); err != nil {
					t.Fatal(err)
				}
				if _, err := h.mgr.AccessToken(context.Background()); !errors.Is(err, ErrUnavailable) {
					t.Fatalf("expired cache error = %v, want ErrUnavailable during reconciliation", err)
				}
			}
			if err := h.mgr.ForceRefresh(context.Background()); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("forced refresh error = %v, want ErrUnavailable", err)
			}
			if _, err := h.mgr.RefreshRejected(context.Background(), access); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("rejected refresh error = %v, want ErrUnavailable", err)
			}
			rr := httptest.NewRecorder()
			h.mgr.AdminHandler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/admin/codex/login", nil))
			var status map[string]any
			if err := json.Unmarshal(rr.Body.Bytes(), &status); err != nil || status["grant_state"] != "refresh_blocked" || status["recovery"] == nil {
				t.Fatalf("admin status did not report the refresh block: %v", err)
			}
			rr = httptest.NewRecorder()
			h.mgr.AdminHandler().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/admin/codex/refresh", nil))
			var refresh map[string]string
			if err := json.Unmarshal(rr.Body.Bytes(), &refresh); err != nil || rr.Code != http.StatusServiceUnavailable || refresh["factory_error"] != ErrUnavailable.Error() || refresh["grant_state"] != "refresh_blocked" {
				t.Fatalf("admin refresh did not report a recoverable block: %v", err)
			}
			if h.auth.RefreshCalls() != 3 {
				t.Fatal("reconciling entry points retried the consumed token")
			}
			// A later durable replacement clears the operator state without
			// requiring a broker restart or a connector unblock.
			replacement, _ := h.seed(t, time.Now().UTC(), now.Add(5*24*time.Hour))
			tok, err = h.mgr.AccessToken(context.Background())
			if err != nil || tok.AccessToken != replacement || h.state("ready") != 1 || h.state("login_required") != 0 || h.state("refresh_blocked") != 0 {
				t.Fatalf("durable replacement did not recover: %v", err)
			}
		})
	}
}

func TestMissingGrantSecretIsNotLoginRequired(t *testing.T) {
	h := newHarness(t)
	if err := h.client.CoreV1().Secrets(namespace).Delete(context.Background(), prefix+grantName, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.mgr.AccessToken(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing Secret error = %v, want ErrUnavailable", err)
	}
	if h.state("missing") != 1 {
		t.Fatal("grant state is not missing")
	}
}

func TestRefreshRejected(t *testing.T) {
	now := time.Now().UTC()
	t.Run("transient failure is unavailable", func(t *testing.T) {
		h := newHarness(t)
		access, _ := h.seed(t, now, now.Add(5*24*time.Hour))
		h.auth.FailTransiently(true)
		if _, err := h.mgr.RefreshRejected(context.Background(), access); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("RefreshRejected error = %v, want ErrUnavailable", err)
		}
		if h.mgr.broker.NeedsLogin(grantName) {
			t.Fatal("a transient failure marked the grant for login")
		}
	})
	t.Run("concurrent callers share one refresh", func(t *testing.T) {
		h := newHarness(t)
		access, _ := h.seed(t, now, now.Add(5*24*time.Hour))
		h.auth.SetDelay(50 * time.Millisecond)
		var wg sync.WaitGroup
		tokens := make([]string, 10)
		for i := range tokens {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				tok, err := h.mgr.RefreshRejected(context.Background(), access)
				if err != nil {
					t.Errorf("caller %d: %v", i, err)
					return
				}
				tokens[i] = tok.AccessToken
			}(i)
		}
		wg.Wait()
		if h.auth.RefreshCalls() != 1 {
			t.Fatalf("refresh calls = %d, want 1", h.auth.RefreshCalls())
		}
		for i, tok := range tokens {
			if tok == access || tok != tokens[0] {
				t.Fatalf("caller %d token not the shared refreshed token", i)
			}
		}
		// The new token refused again inside the cooldown: unavailable,
		// not login required, and no second rotation.
		if _, err := h.mgr.RefreshRejected(context.Background(), tokens[0]); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("repeat refusal error = %v", err)
		}
		if h.auth.RefreshCalls() != 1 {
			t.Fatal("repeat refusal rotated again inside the cooldown")
		}
	})
}

func TestSingleFlightRefreshUnderConcurrency(t *testing.T) {
	h := newHarness(t)
	now := time.Now().UTC()
	h.seed(t, now.Add(-time.Hour), now.Add(time.Hour))
	h.auth.SetDelay(100 * time.Millisecond)
	var updates int
	var mu sync.Mutex
	h.client.PrependReactor("update", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		updates++
		mu.Unlock()
		return false, nil, nil
	})
	const callers = 25
	tokens := make([]string, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tok, err := h.mgr.AccessToken(context.Background())
			if err != nil {
				t.Errorf("caller %d: %v", i, err)
				return
			}
			tokens[i] = tok.AccessToken
		}(i)
	}
	wg.Wait()
	if got := h.auth.RefreshCalls(); got != 1 {
		t.Fatalf("refresh calls = %d, want 1", got)
	}
	for i, tok := range tokens {
		if tok != tokens[0] {
			t.Fatalf("caller %d got a different token", i)
		}
	}
	if updates != 1 {
		t.Fatalf("Secret updates = %d, want 1", updates)
	}
	if h.stored(t).TokenBundle.AccessToken != tokens[0] {
		t.Fatal("stored token differs from the served token")
	}
}

func TestDeviceLogin(t *testing.T) {
	h := newHarness(t)
	now := time.Now().UTC()
	h.seed(t, now.Add(-time.Hour), now.Add(-time.Minute))
	h.auth.Rotate()
	if _, err := h.mgr.AccessToken(context.Background()); !errors.Is(err, ErrUnavailable) || !h.mgr.broker.RefreshBlocked(grantName) {
		t.Fatalf("consumed token did not block refresh before device login: %v", err)
	}
	handler := h.mgr.AdminHandler()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/admin/codex/login", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("login start = %d %s", rec.Code, rec.Body)
	}
	var start map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &start)
	if start["user_code"] != "ABCD-1234" || start["verification_url"] == "" {
		t.Fatalf("login start body = %v", start)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/codex/login", nil))
		var status map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &status)
		if status["login"] == "granted" && status["grant_state"] == "present" {
			if status["account"] != h.auth.AccountID {
				t.Fatalf("unexpected login account %v", status["account"])
			}
			break
		}
		if status["login"] == "failed" || time.Now().After(deadline) {
			t.Fatalf("login status = %v", status)
		}
		time.Sleep(20 * time.Millisecond)
	}
	g := h.stored(t)
	if g.TokenBundle.RefreshToken == "" || g.TokenBundle.AccountID != "acct-1" || g.LastRefresh.IsZero() {
		t.Fatalf("stored grant after login = %+v", g)
	}
	tok, err := h.mgr.AccessToken(context.Background())
	if err != nil || tok.AccessToken != g.TokenBundle.AccessToken || h.mgr.broker.RefreshBlocked(grantName) || h.state("refresh_blocked") != 0 {
		t.Fatalf("AccessToken after login = %+v, %v", tok, err)
	}

	// A login after invalid_grant clears the login-required state.
	h.auth.Revoke()
	if err := h.mgr.ForceRefresh(context.Background()); !errors.Is(err, ErrLoginRequired) {
		t.Fatalf("ForceRefresh after revoke = %v", err)
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/admin/codex/refresh", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("refresh endpoint with a dead grant = %d", rec.Code)
	}
}

func TestDeviceLoginStartKeepsTheAnswerOutOfTheLog(t *testing.T) {
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "private-answer", http.StatusForbidden)
	}))
	defer refusing.Close()
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	for _, tc := range []struct{ name, issuer, want string }{
		{"refused", refusing.URL, `"http_status":403`},
		{"no connection", closed.URL, `"error_type":"*net.OpError","http_status":0`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			var log bytes.Buffer
			h.mgr.opts.Logger = slog.New(slog.NewJSONHandler(&log, nil))
			h.mgr.opts.Adapter = &codexchatgpt.Adapter{Issuer: tc.issuer}
			rec := httptest.NewRecorder()
			h.mgr.AdminHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/admin/codex/login", nil))
			if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"device_code_failed"`) {
				t.Fatalf("login start = %d %s", rec.Code, rec.Body)
			}
			if !strings.Contains(log.String(), `"codex device login start failed"`) || !strings.Contains(log.String(), tc.want) {
				t.Errorf("log lacks %s: %s", tc.want, &log)
			}
			if strings.Contains(log.String()+rec.Body.String(), "private-answer") {
				t.Errorf("the provider's answer was kept: %s", &log)
			}
		})
	}
}

type loginAdapter struct {
	starts, exchanges            int
	refreshCalls                 int
	refreshErr                   error
	tokens                       provider.TokenResponse
	exchanged                    chan struct{}
	afterExchange                func()
	refreshStarted, refreshAllow chan struct{}
}

func (a *loginAdapter) StartDeviceFlow(context.Context) (provider.DeviceCodeResponse, error) {
	a.starts++
	return provider.DeviceCodeResponse{UserCode: "LOGIN-CODE"}, nil
}

func (a *loginAdapter) PollForAuthorization(context.Context, provider.DeviceCodeResponse) (provider.AuthorizationCodeResponse, error) {
	return provider.AuthorizationCodeResponse{AuthorizationCode: "one-use-code"}, nil
}

func (a *loginAdapter) ExchangeCode(context.Context, provider.AuthorizationCodeResponse) (provider.TokenResponse, error) {
	a.exchanges++
	if a.afterExchange != nil {
		a.afterExchange()
	}
	if a.exchanged != nil {
		close(a.exchanged)
	}
	return a.tokens, nil
}

func (a *loginAdapter) RefreshToken(context.Context, string) (provider.TokenResponse, error) {
	a.refreshCalls++
	if a.refreshErr != nil {
		return provider.TokenResponse{}, a.refreshErr
	}
	if a.refreshStarted != nil {
		close(a.refreshStarted)
		<-a.refreshAllow
	}
	expiry := time.Now().Add(10 * 24 * time.Hour)
	return provider.TokenResponse{AccessToken: fakes.AccessToken("acct-1", expiry, "old-refresh"), RefreshToken: "old-refresh-result", ExpiresAt: expiry}, nil
}

func newLoginHarness(t *testing.T, a *loginAdapter) *harness {
	t.Helper()
	client := fake.NewSimpleClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: prefix + grantName, Namespace: namespace}})
	mgr := New(Options{Grant: grantName, Client: client, Namespace: namespace, SecretPrefix: prefix, Adapter: a})
	return &harness{client: client, store: mgr.store, metrics: mgr.opts.Metrics, mgr: mgr}
}

func newLoginAdapter() *loginAdapter {
	expiry := time.Now().Add(10 * 24 * time.Hour)
	return &loginAdapter{tokens: provider.TokenResponse{
		IDToken: "exchanged-id", AccessToken: fakes.AccessToken("new-account", expiry, "login"), RefreshToken: "exchanged-refresh", ExpiresAt: expiry,
	}}
}

func TestDeviceLoginSurvivesConcurrentRefresh(t *testing.T) {
	for _, mode := range []string{"proactive", "forced", "rejected"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a := newLoginAdapter()
				a.exchanged, a.refreshStarted, a.refreshAllow = make(chan struct{}), make(chan struct{}), make(chan struct{})
				h := newLoginHarness(t, a)
				if err := h.store.SaveGrant(store.Grant{Name: grantName, LastRefresh: time.Now().Add(-time.Hour), TokenBundle: store.TokenBundle{
					AccessToken: "old-access", RefreshToken: "old-refresh", AccountID: "acct-1", ExpiresAt: time.Now().Add(time.Minute),
				}}); err != nil {
					t.Fatal(err)
				}
				refreshed := make(chan struct{})
				go func() {
					defer close(refreshed)
					switch mode {
					case "proactive":
						h.mgr.Check(context.Background())
					case "forced":
						_ = h.mgr.ForceRefresh(context.Background())
					case "rejected":
						_, _ = h.mgr.RefreshRejected(context.Background(), "old-access")
					}
				}()
				<-a.refreshStarted
				response := httptest.NewRecorder()
				h.mgr.AdminHandler().ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/admin/codex/login", nil))
				if response.Code != http.StatusOK {
					t.Fatal("device login did not start")
				}
				<-a.exchanged
				synctest.Wait()
				time.Sleep(time.Second)
				close(a.refreshAllow)
				<-refreshed
				synctest.Wait()
				g := h.stored(t)
				if g.TokenBundle.AccessToken != a.tokens.AccessToken || g.TokenBundle.RefreshToken != a.tokens.RefreshToken || g.TokenBundle.AccountID != "new-account" {
					t.Fatal("concurrent refresh discarded or replaced the exchanged login")
				}
				if a.exchanges != 1 || h.mgr.login.state != "granted" {
					t.Fatal("login did not finish with exactly one code exchange")
				}
			})
		})
	}
}

func TestDeviceLoginPersistenceRetryAfterCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newLoginAdapter()
		h := newLoginHarness(t, a)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		h.mgr.opts.Context = ctx
		a.afterExchange = cancel
		var logs bytes.Buffer
		h.mgr.opts.Logger = slog.New(slog.NewTextHandler(&logs, nil))
		writes := 0
		h.client.PrependReactor("update", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
			writes++
			if writes <= 5 {
				return true, nil, errors.New("storage failure containing " + a.tokens.RefreshToken)
			}
			return false, nil, nil
		})
		handler := h.mgr.AdminHandler()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/admin/codex/login", nil))
		time.Sleep(4 * time.Second)
		synctest.Wait()
		status := httptest.NewRecorder()
		handler.ServeHTTP(status, httptest.NewRequest(http.MethodGet, "/admin/codex/login", nil))
		var body map[string]any
		if err := json.Unmarshal(status.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body["login"] != "persistence_pending" || writes != 5 {
			t.Fatal("failed writes did not expose a bounded, recoverable login state")
		}
		if strings.Contains(status.Body.String()+logs.String(), a.tokens.RefreshToken) {
			t.Fatal("login persistence exposed credential contents")
		}
		response = httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/admin/codex/login", nil))
		if response.Code != http.StatusAccepted {
			t.Fatal("login POST did not accept a persistence retry")
		}
		body = nil
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body["state"] != "pending" || body["persistence_retry"] != true {
			t.Fatal("persistence retry response cannot be recognized by login clients")
		}
		synctest.Wait()
		if a.starts != 1 || a.exchanges != 1 || writes != 6 || h.mgr.login.state != "granted" {
			t.Fatal("persistence recovery repeated the device flow or failed to complete")
		}
		g := h.stored(t)
		if g.TokenBundle.RefreshToken != a.tokens.RefreshToken || g.TokenBundle.IDToken != a.tokens.IDToken {
			t.Fatal("cancellation after exchange lost credentials")
		}
	})
}

func TestDeviceLoginRetriesDelayedSecretWrites(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newLoginAdapter()
		h := newLoginHarness(t, a)
		writes := 0
		h.client.PrependReactor("update", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
			writes++
			time.Sleep(time.Second)
			if writes < 3 {
				return true, nil, errors.New("temporarily unavailable")
			}
			return false, nil, nil
		})
		h.mgr.completeLogin(provider.DeviceCodeResponse{})
		if a.exchanges != 1 || writes != 3 || h.mgr.login.state != "granted" {
			t.Fatal("delayed Secret writes discarded the login or repeated the exchange")
		}
		if h.stored(t).TokenBundle.RefreshToken != a.tokens.RefreshToken {
			t.Fatal("delayed writes did not persist the exchanged credentials")
		}
	})
}

func TestDeviceLoginConfirmsSecretCommitAfterLostResponse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newLoginAdapter()
		h := newLoginHarness(t, a)
		writes := 0
		h.client.PrependReactor("update", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
			writes++
			secret := action.(k8stesting.UpdateAction).GetObject().(*corev1.Secret)
			if err := h.client.Tracker().Update(corev1.SchemeGroupVersion.WithResource("secrets"), secret, namespace); err != nil {
				return true, nil, err
			}
			return true, nil, errors.New("update committed but response lost")
		})
		h.mgr.completeLogin(provider.DeviceCodeResponse{})
		if a.exchanges != 1 || writes != 1 || h.mgr.login.state != "granted" {
			t.Fatal("lost update response prevented confirmation of the stored login")
		}
		if h.stored(t).TokenBundle.AccessToken != a.tokens.AccessToken {
			t.Fatal("confirmed login differs from the exchanged credentials")
		}
	})
}

func TestGrantPlan(t *testing.T) {
	h := newHarness(t)
	h.seed(t, time.Now(), time.Now().Add(48*time.Hour))
	reg := prometheus.NewRegistry()
	h.metrics.Register(reg)
	now := time.Now().UTC()
	h.mgr.opts.Quota = quota.NewStore()
	if err := h.mgr.opts.Quota.PutAccountGrant(grantName, "codex", "acct-1", quota.Observation{ObservedAt: now.Format(time.RFC3339), Status: "rejected", PlanType: "plus"}, now); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ plan, label string }{{"pro", "pro"}, {"future", "unknown"}, {"", "plus"}} {
		g := h.stored(t)
		g.TokenBundle.AccessToken = "header." + base64.RawURLEncoding.EncodeToString([]byte(`{"https://api.openai.com/auth":{"chatgpt_plan_type":"`+tc.plan+`"}}`)) + ".signature"
		if err := h.store.SaveGrant(g); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		h.mgr.AdminHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/codex/login", nil))
		var status map[string]any
		want := tc.plan
		if want == "" {
			want = "plus"
		}
		if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil || status["plan_type"] != want {
			t.Fatal("missing grant plan")
		}
		h.mgr.Check(context.Background())
		families, err := reg.Gather()
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, f := range families {
			if f.GetName() == metrics.Prefix+"_codex_grant_plan_info" {
				found = true
				if len(f.Metric) != 1 || f.Metric[0].Label[1].GetValue() != tc.label || f.Metric[0].Gauge.GetValue() != 1 {
					t.Fatal("unexpected plan gauge")
				}
			}
		}
		if !found {
			t.Fatal("missing plan gauge")
		}
	}
}

func TestConcurrentPlanPublication(t *testing.T) {
	m := metrics.New()
	r := prometheus.NewRegistry()
	m.Register(r)
	start := make(chan struct{})
	var writers sync.WaitGroup
	for _, plan := range []string{"pro", "plus", "team", "free"} {
		writers.Go(func() {
			<-start
			for range 100 {
				m.SetGrantPlan(grantName, plan)
			}
		})
	}
	close(start)
	writers.Wait()
	families, err := r.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() == metrics.Prefix+"_codex_grant_plan_info" {
			if len(family.Metric) != 1 {
				t.Fatalf("current plan series = %d, want 1", len(family.Metric))
			}
			return
		}
	}
	t.Fatal("missing current plan")
}

func saveEdgeGrant(t *testing.T, h *harness, refresh string) {
	t.Helper()
	if err := h.store.SaveGrant(store.Grant{Name: grantName, LastRefresh: time.Now(), TokenBundle: store.TokenBundle{
		AccessToken: "seed", RefreshToken: refresh, AccountID: "acct-1", ExpiresAt: time.Now().Add(5 * 24 * time.Hour),
	}}); err != nil {
		t.Fatal(err)
	}
}

func TestQueuedRejectionsShareRotationAndCooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		a := newLoginAdapter()
		a.refreshStarted, a.refreshAllow = make(chan struct{}), make(chan struct{})
		h := newLoginHarness(t, a)
		saveEdgeGrant(t, h, "initial")
		type result struct {
			tok Token
			err error
		}
		results := make(chan result, 2)
		reject := func() { tok, err := h.mgr.RefreshRejected(ctx, "seed"); results <- result{tok, err} }
		go reject()
		<-a.refreshStarted
		go reject()
		synctest.Wait()
		close(a.refreshAllow)
		for range 2 {
			r := <-results
			if r.err != nil || r.tok.AccessToken == "seed" || r.tok.AccessToken != h.stored(t).TokenBundle.AccessToken {
				t.Fatalf("queued rejection did not return the persisted rotation: %v", r.err)
			}
		}
		a.refreshStarted = nil
		time.Sleep(h.mgr.opts.ForceCooldown - time.Nanosecond)
		if err := h.mgr.ForceRefresh(ctx); err != nil || a.refreshCalls != 1 {
			t.Fatalf("before cooldown: calls=%d err=%v", a.refreshCalls, err)
		}
		time.Sleep(time.Nanosecond)
		if err := h.mgr.ForceRefresh(ctx); err != nil || a.refreshCalls != 2 {
			t.Fatalf("at cooldown: calls=%d err=%v", a.refreshCalls, err)
		}
	})
}

func TestBlockedGrantRequiresNewRefreshToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newLoginAdapter()
		h := newLoginHarness(t, a)
		saveEdgeGrant(t, h, "consumed")
		a.refreshErr = provider.ErrRefreshTokenReused
		ctx := context.Background()
		if err := h.mgr.ForceRefresh(ctx); !errors.Is(err, ErrUnavailable) || h.state("refresh_blocked") != 1 {
			t.Fatalf("consumed refresh: %v", err)
		}
		calls := a.refreshCalls
		time.Sleep(h.mgr.opts.ForceCooldown)
		saveEdgeGrant(t, h, "consumed")
		if err := h.mgr.ForceRefresh(ctx); !errors.Is(err, ErrUnavailable) || a.refreshCalls != calls {
			t.Fatalf("timestamp-only replacement: calls=%d err=%v", a.refreshCalls, err)
		}
		time.Sleep(time.Second)
		saveEdgeGrant(t, h, "replacement")
		a.refreshErr = nil
		if err := h.mgr.ForceRefresh(ctx); err != nil || a.refreshCalls != calls+1 || h.state("ready") != 1 || h.state("refresh_blocked") != 0 {
			t.Fatalf("replacement refresh: calls=%d err=%v", a.refreshCalls, err)
		}
	})
}

func TestMissingSecretRecreatedEmptyThenPopulated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		h := newLoginHarness(t, newLoginAdapter())
		secrets := h.client.CoreV1().Secrets(namespace)
		if err := secrets.Delete(ctx, prefix+grantName, metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.mgr.AccessToken(ctx); !errors.Is(err, ErrUnavailable) || h.state("missing") != 1 {
			t.Fatalf("missing Secret: %v", err)
		}
		if _, err := secrets.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: prefix + grantName, Namespace: namespace}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(h.mgr.opts.RetryAfter)
		if _, err := h.mgr.AccessToken(ctx); !errors.Is(err, ErrLoginRequired) || h.state("missing") != 0 || h.state("login_required") != 1 {
			t.Fatalf("empty Secret: %v", err)
		}
		saveEdgeGrant(t, h, "replacement")
		if tok, err := h.mgr.AccessToken(ctx); err != nil || tok.AccessToken != "seed" || h.state("ready") != 1 || h.state("login_required") != 0 {
			t.Fatalf("populated Secret: %v", err)
		}
	})
}

// saveDueGrant stores a grant that every token request refreshes first. Its
// access token still works.
func saveDueGrant(t *testing.T, h *harness) {
	t.Helper()
	if err := h.store.SaveGrant(store.Grant{Name: grantName, LastRefresh: time.Now().Add(-time.Hour), TokenBundle: store.TokenBundle{
		AccessToken: "old-access", RefreshToken: "old-refresh", AccountID: "acct-1", ExpiresAt: time.Now().Add(4 * time.Minute),
	}}); err != nil {
		t.Fatal(err)
	}
}

// Every token request waits RetryAfter behind a recorded failure, and the
// grant's alert reads its state.
func TestCallerThatLeavesRecordsNoGrantFailure(t *testing.T) {
	for _, during := range []string{"the read of the grant", "its refresh"} {
		t.Run(during, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a := newLoginAdapter()
				h := newLoginHarness(t, a)
				var logs bytes.Buffer
				h.mgr.opts.Logger = slog.New(slog.NewTextHandler(&logs, nil))
				saveDueGrant(t, h)
				ctx, leave := context.WithCancel(context.Background())
				defer leave()
				if during == "its refresh" {
					a.refreshStarted, a.refreshAllow = make(chan struct{}), make(chan struct{})
				} else {
					leave()
				}
				answer := make(chan error, 1)
				go func() { _, err := h.mgr.AccessToken(ctx); answer <- err }()
				if a.refreshStarted != nil {
					<-a.refreshStarted
					leave()
					synctest.Wait()
					close(a.refreshAllow)
				}
				// The caller that started the refresh may wait for its token.
				if err := <-answer; err != nil && !errors.Is(err, ErrUnavailable) {
					t.Fatalf("AccessToken() error = %v, want a token or ErrUnavailable", err)
				}
				if h.state("error") != 0 || logs.Len() != 0 {
					t.Errorf("state error = %v, log %q; want neither", h.state("error"), &logs)
				}
				tok, err := h.mgr.AccessToken(context.Background())
				if err != nil || tok.AccessToken == "old-access" || a.refreshCalls != 1 || h.state("ready") != 1 {
					t.Errorf("the next caller got %+v, %v after %d refreshes", tok, err, a.refreshCalls)
				}
			})
		})
	}
}

func TestCallerThatLeavesHidesNoOtherFailure(t *testing.T) {
	ctx, leave := context.WithCancel(context.Background())
	if callerLeft(ctx, context.Canceled) {
		t.Error("a caller that stays counts as one that left")
	}
	leave()
	if callerLeft(ctx, broker.ErrRefreshFailed) || !callerLeft(ctx, fmt.Errorf("read the grant: %w", context.Canceled)) {
		t.Error("only the end of the caller's context may count as leaving")
	}
}

// Callers that hold the same refused token share one refresh, also when the
// caller that started it leaves. The broker keeps that caller, and with it
// rejectSlot, until the refresh has ended.
func TestRejectedCallerThatLeavesKeepsTheRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newLoginAdapter()
		a.refreshStarted, a.refreshAllow = make(chan struct{}), make(chan struct{})
		h := newLoginHarness(t, a)
		saveEdgeGrant(t, h, "initial")
		ctx, leave := context.WithCancel(context.Background())
		first := make(chan struct{})
		go func() { defer close(first); _, _ = h.mgr.RefreshRejected(ctx, "seed") }()
		<-a.refreshStarted
		leave()
		synctest.Wait()
		type result struct {
			tok Token
			err error
		}
		second := make(chan result, 1)
		go func() {
			tok, err := h.mgr.RefreshRejected(context.Background(), "seed")
			second <- result{tok, err}
		}()
		synctest.Wait()
		close(a.refreshAllow)
		<-first
		if r := <-second; r.err != nil || r.tok.AccessToken != h.stored(t).TokenBundle.AccessToken || a.refreshCalls != 1 {
			t.Errorf("the second caller got %+v, %v after %d refreshes", r.tok, r.err, a.refreshCalls)
		}
		if h.state("error") != 0 {
			t.Error("the caller that left marked the grant as failed")
		}
	})
}

func TestQueuedCallerThatLeavesStartsNoRefresh(t *testing.T) {
	a := newLoginAdapter()
	h := newLoginHarness(t, a)
	saveEdgeGrant(t, h, "initial")
	ctx, leave := context.WithCancel(context.Background())
	leave()
	// The slot is free and the context has ended, so either can win.
	for range 50 {
		if _, err := h.mgr.RefreshRejected(ctx, "seed"); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("RefreshRejected() error = %v, want ErrUnavailable", err)
		}
	}
	if a.refreshCalls != 0 || h.state("error") != 0 {
		t.Errorf("%d refreshes, state error = %v; want neither", a.refreshCalls, h.state("error"))
	}
}

// Every caller can leave before the provider refuses the refresh token.
func TestRefusalWithoutACallerRequiresLogin(t *testing.T) {
	a := newLoginAdapter()
	a.refreshErr = provider.ErrInvalidGrant
	h := newLoginHarness(t, a)
	saveDueGrant(t, h)
	if _, _, err := h.mgr.broker.RefreshAccessToken(grantName, context.Background()); !errors.Is(err, provider.ErrInvalidGrant) {
		t.Fatalf("RefreshAccessToken() error = %v", err)
	}
	h.mgr.Check(context.Background())
	if h.state("login_required") != 1 {
		t.Error("the grant's state does not ask for a login")
	}
}

func TestCheckCountsNothingWhenTheProcessStops(t *testing.T) {
	h := newLoginHarness(t, newLoginAdapter())
	saveDueGrant(t, h)
	ctx, stop := context.WithCancel(context.Background())
	stop()
	h.mgr.Check(ctx)
	if n := testutil.CollectAndCount(h.metrics.RefreshOutcomes); n != 0 {
		t.Errorf("%d outcomes counted, want none", n)
	}
}
