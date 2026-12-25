// Package grant manages the broker's one Codex grant: its device login,
// refresh ahead of expiry, and the access token the relay uses. Refresh,
// single-flight and durable rotation come from the shared token broker.
package grant

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/auth"
	"github.com/jomcgi/homelab/projects/factory/broker/metrics"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/broker"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/provider"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/provider/codexchatgpt"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/quota"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/store"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// ProviderName is the shared broker's provider key for Codex.
const ProviderName = "codex-chatgpt"

var (
	// ErrLoginRequired means the grant is missing or its refresh token is
	// dead: only a new device login recovers it.
	ErrLoginRequired = errors.New("codex_login_required")
	// ErrUnavailable is a transient refresh or storage failure.
	ErrUnavailable = errors.New("codex_grant_unavailable")
	// errCallerLeft answers a caller whose context ended first. That says
	// nothing about the grant, so nothing is recorded.
	errCallerLeft = fmt.Errorf("%w: the caller left", ErrUnavailable)
)

// Token is a usable Codex access token and its ChatGPT account.
type Token struct {
	AccessToken string
	AccountID   string
	ExpiresAt   time.Time
}

type Options struct {
	Quota        *quota.Store
	Grant        string
	Client       kubernetes.Interface
	Namespace    string
	SecretPrefix string
	Adapter      provider.Adapter
	// RefreshBeforeExpiry and MaxGrantAge set when a grant is refreshed.
	RefreshBeforeExpiry time.Duration
	MaxGrantAge         time.Duration
	// CheckInterval is how often Run checks whether a refresh is due.
	CheckInterval time.Duration
	// RetryAfter is the least time between refresh attempts after a
	// transient failure, so relay traffic does not hammer the provider.
	RetryAfter time.Duration
	// ForceCooldown is the least time between forced refreshes.
	ForceCooldown time.Duration
	Metrics       *metrics.Metrics
	Logger        *slog.Logger
	// Context bounds background work such as a pending device login; it
	// is the process's shutdown context. Defaults to context.Background.
	Context context.Context
}

type Manager struct {
	opts   Options
	store  *store.SecretStore
	broker *broker.Broker

	mu          sync.Mutex
	lastFailure time.Time
	lastForced  time.Time
	// rejectSlot serializes RefreshRejected, so concurrent callers holding
	// the same refused token wait for the one in-flight refresh. A channel,
	// so a waiter can give up when its request ends.
	rejectSlot chan struct{}
	login      loginState
}

type loginState struct {
	state, detail string
	code          *provider.DeviceCodeResponse
}

func New(opts Options) *Manager {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Metrics == nil {
		opts.Metrics = metrics.New()
	}
	if opts.CheckInterval <= 0 {
		opts.CheckInterval = 10 * time.Minute
	}
	if opts.RetryAfter <= 0 {
		opts.RetryAfter = time.Minute
	}
	if opts.Context == nil {
		opts.Context = context.Background()
	}
	if opts.ForceCooldown <= 0 {
		opts.ForceCooldown = time.Minute
	}
	st := &store.SecretStore{Client: opts.Client, Namespace: opts.Namespace, NamePrefix: opts.SecretPrefix}
	b := broker.New(st, map[string]provider.Adapter{ProviderName: opts.Adapter}, nil,
		[]broker.GrantConfig{{Name: opts.Grant, ProviderName: ProviderName}}, opts.Logger, opts.Metrics.Refresh)
	b.SetRefreshPolicy(opts.RefreshBeforeExpiry, opts.MaxGrantAge)
	return &Manager{opts: opts, store: st, broker: b, login: loginState{state: "none"}, rejectSlot: make(chan struct{}, 1)}
}

// Grant is the managed grant's name.
func (m *Manager) Grant() string { return m.opts.Grant }

var discardRefreshLogs = slog.New(slog.DiscardHandler)

// invariant: HOME-649-1
//
// Grant diagnostics contain provider errors. Only a fixed event goes on the span.
func (m *Manager) diagnostics(ctx context.Context) (context.Context, *slog.Logger, func()) {
	span := trace.SpanFromContext(ctx)
	if !span.IsRecording() {
		return ctx, m.opts.Logger, func() {}
	}
	ctx = broker.WithRefreshDiagnostics(ctx, discardRefreshLogs, func() {
		span.AddEvent("grant.refresh_token_reused")
		span.SetStatus(codes.Error, "refresh token reused")
	})
	return ctx, discardRefreshLogs, func() {
		span.AddEvent("grant.failure")
		span.SetStatus(codes.Error, "grant failure")
	}
}

// AccessToken returns a token the relay can use now. A grant due for refresh
// is refreshed first, single-flight, and the rotated grant is written to its
// Secret before the token is returned. When a refresh fails while the stored
// access token is still valid, the stored token is served and the state
// metric reports the failure.
func (m *Manager) AccessToken(ctx context.Context) (result Token, resultErr error) {
	ctx, logger, report := m.diagnostics(ctx)
	var refreshFailed bool
	defer func() {
		if refreshFailed || resultErr != nil && !errors.Is(resultErr, errCallerLeft) {
			report()
		}
	}()

	grant := m.opts.Grant
	if m.broker.NeedsLogin(grant) {
		// The provider can refuse the grant after the last caller has left.
		m.opts.Metrics.SetGrantState(grant, "login_required")
		return m.cached(ctx, logger, ErrLoginRequired)
	}
	if m.refreshBlocked() {
		return m.cached(ctx, logger, ErrUnavailable)
	}
	m.mu.Lock()
	backoff := !m.lastFailure.IsZero() && time.Since(m.lastFailure) < m.opts.RetryAfter
	m.mu.Unlock()
	if backoff {
		return m.cached(ctx, logger, ErrUnavailable)
	}
	access, expiry, err := m.broker.GetAccessToken(grant, ctx)
	if err == nil {
		m.recordSuccess(expiry)
		return m.token(logger, access, expiry)
	}
	if callerLeft(ctx, err) {
		return Token{}, errCallerLeft
	}
	refreshFailed = true
	switch {
	case errors.Is(err, broker.ErrNoGrant):
		m.opts.Metrics.SetGrantState(grant, "login_required")
		return Token{}, ErrLoginRequired
	case m.broker.NeedsLogin(grant):
		m.opts.Metrics.SetGrantState(grant, "login_required")
		logger.Error("codex grant needs a new device login", "grant", grant)
		return m.cached(ctx, logger, ErrLoginRequired)
	case m.refreshBlocked():
		return m.cached(ctx, logger, ErrUnavailable)
	}
	m.mu.Lock()
	m.lastFailure = time.Now()
	m.mu.Unlock()
	// A missing grant Secret is a deployment fault, not a dead grant: the
	// chart creates it and a device login cannot (the store only updates
	// it), so it stays a transient failure with its own state.
	state := "error"
	if _, getErr := m.opts.Client.CoreV1().Secrets(m.opts.Namespace).Get(ctx, m.store.SecretName(grant), metav1.GetOptions{}); apierrors.IsNotFound(getErr) {
		state = "missing"
	}
	m.opts.Metrics.SetGrantState(grant, state)
	logger.Error("codex grant refresh failed", "grant", grant, "state", state, "err", err)
	return m.cached(ctx, logger, ErrUnavailable)
}

// callerLeft reports that err only says that ctx ended. A refresh goes on
// without its callers, so its own failure still counts.
func callerLeft(ctx context.Context, err error) bool {
	return ctx.Err() != nil && errors.Is(err, ctx.Err())
}

// refreshBlocked exposes a consumed token as an operator recovery condition.
// Relay failures stay transient because another broker may still save the
// replacement. Calling this also observes and clears a completed rotation.
func (m *Manager) refreshBlocked() bool {
	if !m.broker.RefreshBlocked(m.opts.Grant) {
		return false
	}
	m.opts.Metrics.SetGrantState(m.opts.Grant, "refresh_blocked")
	return true
}

// cached serves the stored access token while it is valid, else fallback.
func (m *Manager) cached(ctx context.Context, logger *slog.Logger, fallback error) (Token, error) {
	access, expiry, err := m.broker.CachedAccessToken(m.opts.Grant, ctx)
	if err != nil {
		return Token{}, fallback
	}
	return m.token(logger, access, expiry)
}

func (m *Manager) token(logger *slog.Logger, access string, expiry time.Time) (Token, error) {
	account, ok := codexchatgpt.AccountID(access)
	if !ok {
		grant, err := m.store.LoadGrant(m.opts.Grant)
		if err != nil || grant.TokenBundle.AccountID == "" {
			logger.Error("codex access token has no ChatGPT account", "grant", m.opts.Grant)
			return Token{}, ErrLoginRequired
		}
		account = grant.TokenBundle.AccountID
	}
	return Token{AccessToken: access, AccountID: account, ExpiresAt: expiry}, nil
}

func (m *Manager) recordSuccess(expiry time.Time) {
	m.mu.Lock()
	m.lastFailure = time.Time{}
	m.mu.Unlock()
	m.opts.Metrics.SetGrantState(m.opts.Grant, "ready")
	m.opts.Metrics.GrantExpiry.WithLabelValues(m.opts.Grant).Set(float64(expiry.Unix()))
}

// RefreshRejected replaces an access token the backend refused. Callers
// holding the same refused token share one refresh: later callers wait for
// it and then get the token it stored. It answers ErrLoginRequired only when
// the refresh token is confirmed dead; anything else is ErrUnavailable.
func (m *Manager) RefreshRejected(ctx context.Context, rejected string) (result Token, resultErr error) {
	ctx, logger, report := m.diagnostics(ctx)
	defer func() {
		if resultErr != nil && !errors.Is(resultErr, errCallerLeft) {
			report()
		}
	}()

	grant := m.opts.Grant
	if m.broker.NeedsLogin(grant) {
		return Token{}, ErrLoginRequired
	}
	if m.refreshBlocked() {
		return Token{}, ErrUnavailable
	}
	select {
	case m.rejectSlot <- struct{}{}:
		defer func() { <-m.rejectSlot }()
	case <-ctx.Done():
	}
	if ctx.Err() != nil {
		return Token{}, errCallerLeft
	}
	if access, expiry, err := m.broker.CachedAccessToken(grant, ctx); err == nil && access != rejected {
		return m.token(logger, access, expiry)
	}
	m.mu.Lock()
	recent := !m.lastForced.IsZero() && time.Since(m.lastForced) < m.opts.ForceCooldown
	if !recent {
		m.lastForced = time.Now()
	}
	m.mu.Unlock()
	if recent {
		// A refresh just ran and the backend still refuses: do not rotate
		// again in a loop, and do not claim the grant is dead.
		return Token{}, ErrUnavailable
	}
	access, expiry, err := m.broker.RefreshAccessToken(grant, ctx)
	if err != nil {
		if m.broker.NeedsLogin(grant) {
			m.opts.Metrics.SetGrantState(grant, "login_required")
			return Token{}, ErrLoginRequired
		}
		if !m.refreshBlocked() {
			m.opts.Metrics.SetGrantState(grant, "error")
		}
		logger.Error("codex grant refresh after backend 401 failed", "grant", grant, "err", err)
		return Token{}, ErrUnavailable
	}
	m.recordSuccess(expiry)
	return m.token(logger, access, expiry)
}

// ForceRefresh rotates the grant now, at most once per ForceCooldown, for
// the admin endpoint.
func (m *Manager) ForceRefresh(ctx context.Context) error {
	grant := m.opts.Grant
	if m.broker.NeedsLogin(grant) {
		return ErrLoginRequired
	}
	if m.refreshBlocked() {
		return ErrUnavailable
	}
	m.mu.Lock()
	if !m.lastForced.IsZero() && time.Since(m.lastForced) < m.opts.ForceCooldown {
		m.mu.Unlock()
		return nil
	}
	m.lastForced = time.Now()
	m.mu.Unlock()
	_, expiry, err := m.broker.RefreshAccessToken(grant, ctx)
	if err != nil {
		if m.broker.NeedsLogin(grant) {
			m.opts.Metrics.SetGrantState(grant, "login_required")
			return ErrLoginRequired
		}
		if !m.refreshBlocked() {
			m.opts.Metrics.SetGrantState(grant, "error")
		}
		return ErrUnavailable
	}
	m.recordSuccess(expiry)
	return nil
}

// Run checks the grant every CheckInterval so it is refreshed ahead of
// expiry even when no relay traffic arrives.
func (m *Manager) Run(ctx context.Context) {
	t := time.NewTicker(m.opts.CheckInterval)
	defer t.Stop()
	for {
		m.Check(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Check runs one refresh check and records its outcome.
func (m *Manager) Check(ctx context.Context) {
	outcome := "ok"
	_, err := m.AccessToken(ctx)
	if ctx.Err() != nil {
		return
	}
	switch {
	case errors.Is(err, ErrLoginRequired):
		outcome = "login_required"
	case m.broker.RefreshBlocked(m.opts.Grant):
		outcome = "refresh_blocked"
	case err != nil:
		outcome = "error"
	}
	var plan string
	if g, err := m.store.LoadGrant(m.opts.Grant); err == nil {
		plan = m.planType(g.TokenBundle)
	}
	m.opts.Metrics.SetGrantPlan(m.opts.Grant, plan)
	m.opts.Metrics.RefreshOutcomes.WithLabelValues(m.opts.Grant, outcome).Inc()
}

// AdminHandler serves the device login and forced refresh. Callers wrap it
// with operator authorization.
//
//	POST /admin/codex/login    start a device login (returns the user code)
//	GET  /admin/codex/login    login and grant state
//	POST /admin/codex/refresh  refresh now
func (m *Manager) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /admin/codex/{$}", loginPage)
	mux.HandleFunc("POST /admin/codex/login", m.startLogin)
	mux.HandleFunc("GET /admin/codex/login", m.loginStatus)
	mux.HandleFunc("POST /admin/codex/refresh", m.refreshNow)
	return mux
}

func (m *Manager) startLogin(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	if m.login.state == "persistence_pending" {
		m.login = loginState{state: "pending", detail: "saving exchanged credentials"}
		m.mu.Unlock()
		go func() { m.finishLogin(m.broker.RetryPendingGrant(m.opts.Grant)) }()
		writeJSON(w, http.StatusAccepted, map[string]any{"state": "pending", "persistence_retry": true})
		return
	}
	if m.login.state == "pending" {
		if m.login.detail == "saving exchanged credentials" {
			m.mu.Unlock()
			writeJSON(w, http.StatusAccepted, map[string]any{"state": "pending", "persistence_retry": true})
			return
		}
		resp := map[string]any{"state": "pending"}
		if c := m.login.code; c != nil {
			resp["verification_url"], resp["user_code"], resp["expires_in"] = c.VerificationURL, c.UserCode, c.ExpiresIn
		}
		m.mu.Unlock()
		writeJSON(w, http.StatusConflict, resp)
		return
	}
	m.login = loginState{state: "pending", detail: "starting"}
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	code, err := m.opts.Adapter.StartDeviceFlow(ctx)
	if err != nil {
		// The adapter's error ends with the provider's whole answer. Keep only
		// its status, or 0 without one.
		var status int
		_, _ = fmt.Sscanf(err.Error(), "oauth request returned %d", &status)
		m.opts.Logger.Error("codex device login start failed", "error_type", metrics.ErrorType(err), "http_status", status)
		m.setLogin(loginState{state: "failed", detail: "device code request failed"})
		writeJSON(w, http.StatusBadGateway, map[string]string{"state": "failed", "reason": "device_code_failed"})
		return
	}
	if code.ExpiresIn <= 0 || code.ExpiresIn > 900 {
		code.ExpiresIn = 900
	}
	m.setLogin(loginState{state: "pending", detail: "approval required", code: &code})
	m.opts.Logger.Info("codex device login started", "grant", m.opts.Grant, "by", auth.User(r.Context()))
	go m.completeLogin(code)
	writeJSON(w, http.StatusOK, map[string]any{"state": "pending", "verification_url": code.VerificationURL, "user_code": code.UserCode, "expires_in": code.ExpiresIn})
}

func (m *Manager) completeLogin(code provider.DeviceCodeResponse) {
	ctx, cancel := context.WithTimeout(m.opts.Context, 15*time.Minute)
	defer cancel()
	m.finishLogin(m.exchange(ctx, code))
}

func (m *Manager) finishLogin(err error) {
	if errors.Is(err, broker.ErrGrantPersistencePending) {
		m.setLogin(loginState{state: "persistence_pending", detail: "credentials retained in memory; POST login to retry saving"})
		m.opts.Logger.Warn("codex device login persistence pending", "grant", m.opts.Grant)
		return
	}
	if err != nil {
		m.opts.Logger.Error("codex device login failed", "grant", m.opts.Grant)
		m.setLogin(loginState{state: "failed", detail: "device login failed"})
		return
	}
	m.mu.Lock()
	m.lastFailure = time.Time{}
	m.mu.Unlock()
	m.setLogin(loginState{state: "granted", detail: "device authorization complete"})
	m.opts.Logger.Info("codex device login complete", "grant", m.opts.Grant)
	m.Check(m.opts.Context)
}

func (m *Manager) exchange(ctx context.Context, code provider.DeviceCodeResponse) error {
	auth, err := m.opts.Adapter.PollForAuthorization(ctx, code)
	if err != nil {
		return err
	}
	tok, err := m.opts.Adapter.ExchangeCode(ctx, auth)
	if err != nil {
		return err
	}
	if tok.AccessToken == "" || tok.RefreshToken == "" {
		return errors.New("token exchange returned no access or refresh token")
	}
	account, _ := codexchatgpt.AccountID(tok.AccessToken)
	now := time.Now().UTC()
	m.setLogin(loginState{state: "pending", detail: "saving exchanged credentials"})
	return m.broker.SaveGrant(store.Grant{
		Name: m.opts.Grant, ProviderName: ProviderName, LastRefresh: now,
		TokenBundle: store.TokenBundle{
			IDToken: tok.IDToken, AccessToken: tok.AccessToken, RefreshToken: tok.RefreshToken,
			AccountID: account, LastRefresh: now, ExpiresAt: tok.ExpiresAt,
		},
	})
}

func (m *Manager) setLogin(s loginState) {
	m.mu.Lock()
	m.login = s
	m.mu.Unlock()
}

func (m *Manager) planType(bundle store.TokenBundle) string {
	if plan, ok := codexchatgpt.PlanType(bundle.AccessToken); ok {
		return plan
	}
	if m.opts.Quota != nil {
		account, ok := codexchatgpt.AccountID(bundle.AccessToken)
		if !ok {
			account = bundle.AccountID
		}
		return m.opts.Quota.GrantPlan(m.opts.Grant, account)
	}
	return ""
}

func (m *Manager) loginStatus(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	login := m.login
	m.mu.Unlock()
	resp := map[string]any{"grant": m.opts.Grant, "login": login.state, "detail": login.detail, "grant_state": "missing"}
	g, err := m.store.LoadGrant(m.opts.Grant)
	if err == nil {
		if plan := m.planType(g.TokenBundle); plan != "" {
			resp["plan_type"] = plan
		}
	}
	switch {
	case err != nil:
		resp["grant_state"] = "error"
	case m.broker.NeedsLogin(m.opts.Grant):
		resp["grant_state"] = "login_required"
	case m.broker.RefreshBlocked(m.opts.Grant):
		resp["grant_state"] = "refresh_blocked"
		resp["recovery"] = "Await a stored replacement or complete a new device login."
	case g.TokenBundle.RefreshToken != "":
		resp["account"] = g.TokenBundle.AccountID
		parts := strings.Split(g.TokenBundle.IDToken, ".")
		if len(parts) == 3 {
			payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
			var identity struct{ Email string }
			if json.Unmarshal(payload, &identity) == nil && identity.Email != "" {
				resp["account"] = identity.Email
			}
		}
		resp["grant_state"] = "present"
		resp["expires_at"] = g.TokenBundle.ExpiresAt.UTC().Format(time.RFC3339)
		resp["last_refresh"] = g.LastRefresh.UTC().Format(time.RFC3339)
	}
	writeJSON(w, http.StatusOK, resp)
}

func (m *Manager) refreshNow(w http.ResponseWriter, r *http.Request) {
	switch err := m.ForceRefresh(r.Context()); {
	case errors.Is(err, ErrLoginRequired):
		writeJSON(w, http.StatusUnauthorized, map[string]string{"factory_error": ErrLoginRequired.Error()})
	case m.broker.RefreshBlocked(m.opts.Grant):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"factory_error": ErrUnavailable.Error(), "grant_state": "refresh_blocked"})
	case err != nil:
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"factory_error": ErrUnavailable.Error()})
	default:
		writeJSON(w, http.StatusOK, map[string]bool{"refreshed": true})
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// loginStyle is a marked block of the house kit, then the rules that only the
// login page needs: projects/shared/design-system/kit/README.md, "Blocks".
//
//go:embed login.css
var loginStyle string

func loginPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Frame-Options", "DENY")
	_, _ = w.Write([]byte(`<!doctype html><html lang="en"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Codex login</title>
<style>` + loginStyle + `</style>
<main class="page">
<header class="hero"><p class="kicker"><span class="kicker-name">Factory broker</span></p>
<h1>Codex login</h1><p id="state" class="lede" role="status"></p></header>
<dl class="spec">
<div hidden><dt>Account</dt><dd id="account"></dd></div>
<div hidden><dt>Grant</dt><dd><span id="grant"></span><p id="recovery"></p></dd></div>
<div hidden><dt>Token ends</dt><dd><time id="ends"></time></dd></div>
<div hidden><dt>Last refresh</dt><dd><time id="refreshed"></time></dd></div>
<div hidden><dt>Plan</dt><dd id="plan"></dd></div>
</dl>
<div class="actions"><button id="start" class="btn primary">Start login</button></div>
<section id="pending" aria-label="Link and code" hidden>
<p>Open the link, enter the code there, then come back to this page.</p>
<a id="verify" target="_blank" rel="noreferrer"></a>
<strong id="code"></strong>
</section>
</main>
<script>
// A state that is not in these lists shows as the server sent it.
const logins = new Map([
  ['none', 'No login is in progress.'],
  ['pending', 'Pending'],
  ['granted', 'Granted'],
  ['failed', 'Failed'],
]);
// The detail that the server sends with this state is for a client of the API.
// The page names the button. A later save in the background does not change
// this state, so the text is true before and after it.
const whole = new Map([
  ['persistence_pending', 'Not confirmed: the first save failed. Press Start login to save the credentials or to confirm that they are saved.'],
]);
const grants = new Map([
  ['present', 'Stored'],
  ['login_required', 'Login required'],
  ['refresh_blocked', 'Refresh blocked'],
  ['missing', 'None stored'],
  ['error', 'Could not read the grant'],
]);
// An equal text stays, so a poll does not drop a selection or say it again.
function say(node, text = '') {
  if (node.textContent !== text) node.textContent = text;
}
function fact(node, text) {
  say(node, text);
  node.closest('.spec > div').hidden = !text;
}
function moment(node, value) {
  const at = new Date(value);
  // The server sends the year 1 for a time that it does not have.
  const known = at > 0;
  node.dateTime = known ? value : '';
  fact(node, known ? at.toISOString().slice(0, 16).replace('T', ' ') + ' UTC' : '');
}
function facts(data) {
  fact(account, data.account);
  fact(grant, grants.get(data.grant_state) || data.grant_state);
  say(recovery, data.recovery);
  moment(ends, data.expires_at);
  moment(refreshed, data.last_refresh);
  fact(plan, data.plan_type);
}
async function update() {
  try {
    const data = await (await fetch('login')).json();
    if (!data.login) throw Error();
    say(state, whole.get(data.login) || [logins.get(data.login) || data.login, data.detail].filter(Boolean).join(': '));
    facts(data);
    if (data.login !== 'pending') { pending.hidden = true; verify.textContent = ''; code.textContent = ''; }
  } catch { say(state, 'Could not read login status.'); facts({}); }
}
start.onclick = async () => {
  start.disabled = true;
  try {
    const response = await fetch('login', {method:'POST',headers:{'X-Codex-Login':'start'}});
    const data = await response.json();
    if (!response.ok && response.status !== 409) throw Error();
    if (data.verification_url && new URL(data.verification_url).protocol === 'https:') {
      verify.href = data.verification_url; verify.textContent = data.verification_url;
      code.textContent = data.user_code; pending.hidden = !data.user_code;
    }
    await update();
  } catch { say(state, 'Could not start login.'); }
  finally { start.disabled = false; }
};
update(); setInterval(update, 5000);
</script>`))
}
