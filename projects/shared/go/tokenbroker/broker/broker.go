package broker

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/metrics"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/provider"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/store"
)

type (
	GrantConfig struct{ Name, ProviderName string }
	Store       interface {
		LoadGrant(string) (store.Grant, error)
		SaveGrantIfNewer(store.Grant) error
	}
)

// flight is the one operation that owns a grant: a refresh or the save of a
// login. Its result is set before done closes.
type flight struct {
	done  chan struct{}
	grant store.Grant
	// fresh reports a grant newer than the one that the flight found.
	fresh bool
	err   error
}

type grantState struct {
	mu     sync.Mutex
	flight *flight
	// unsaved is a rotation that storage did not confirm. Only its refresh
	// token still works, so nothing spends it before it is durable.
	unsaved *store.Grant
	// refused is the grant whose refresh token the provider refused with
	// refusal. The refusal ends when storage holds a newer grant.
	refused *store.Grant
	refusal error
	recheck chan struct{} // closes when the running read of storage ends
	// notBefore is the time of the next ordinary rotation at the earliest, for
	// a provider whose tokens live shorter than the refresh margin.
	notBefore    time.Time
	pendingLogin *store.Grant
}

// observe compares a read of storage with this process's memory and returns
// the newer grant. The caller holds s.mu.
func (s *grantState) observe(stored store.Grant) (grant store.Grant, unsaved bool) {
	if s.refused != nil && store.CompareGrantVersion(stored, *s.refused) > 0 &&
		stored.TokenBundle.RefreshToken != "" && stored.TokenBundle.RefreshToken != s.refused.TokenBundle.RefreshToken {
		s.refused, s.refusal = nil, nil
	}
	if s.unsaved != nil && store.CompareGrantVersion(*s.unsaved, stored) > 0 {
		return *s.unsaved, true
	}
	s.unsaved = nil
	return stored, false
}

// adopt forgets every failure, because storage holds this working grant.
func (s *grantState) adopt(grant store.Grant) (store.Grant, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.unsaved, s.refused, s.refusal = nil, nil, nil
	return grant, true, nil
}

// grantStatus reads storage again before it reports a refusal, because another
// broker or a login can replace the refused grant at any time. A spent token
// blocks refresh, but cannot prove a login is required: another broker may
// still be saving its rotation.
func (b *Broker) grantStatus(grantName string) (needsLogin, refreshBlocked bool) {
	s, err := b.state(grantName)
	if err != nil {
		return false, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refused != nil {
		if s.recheck == nil {
			s.recheck = make(chan struct{})
			go b.recheckRefusal(s, grantName, s.recheck)
		}
		done := s.recheck
		s.mu.Unlock()
		select {
		case <-done:
		case <-time.After(statusWait):
		}
		s.mu.Lock()
	}
	return errors.Is(s.refusal, provider.ErrInvalidGrant), errors.Is(s.refusal, provider.ErrRefreshTokenReused)
}

func (b *Broker) recheckRefusal(s *grantState, grantName string, done chan struct{}) {
	stored, err := b.loadGrant(context.Background(), grantName)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		s.observe(stored)
	}
	s.recheck = nil
	close(done)
}

// NeedsLogin reports a refresh token that the provider called invalid.
func (b *Broker) NeedsLogin(grantName string) bool {
	needsLogin, _ := b.grantStatus(grantName)
	return needsLogin
}

// RefreshBlocked reports a consumed refresh token awaiting a durable
// replacement or a new device login. It does not expire into NeedsLogin:
// elapsed time cannot rule out a successful rotation still awaiting storage.
func (b *Broker) RefreshBlocked(grantName string) bool {
	_, blocked := b.grantStatus(grantName)
	return blocked
}

type Broker struct {
	// Two typed registries rather than one map of any: a provider advertises
	// the capability it has, and registering the wrong kind is a compile
	// error rather than a runtime "does not support" in a component whose job
	// is minting credentials. Adapter is the interactive device flow, Minter
	// is direct client_credentials minting.
	adapters       map[string]provider.Adapter
	minters        map[string]provider.Minter
	store          Store
	grants         map[string]*grantState
	grantProviders map[string]string
	logger         *slog.Logger
	metrics        *metrics.Metrics
	refreshBefore  time.Duration
	maxGrantAge    time.Duration
}

// Default refresh policy. Codex access tokens are valid for roughly eight
// days. Refresh at seven days so a broker outage does not run into the
// provider's staleness boundary.
const (
	DefaultRefreshBeforeExpiry = 5 * time.Minute
	DefaultMaxGrantAge         = 7 * 24 * time.Hour
)

const (
	refreshTimeout = time.Minute
	// refreshWait bounds how long a request shares the refresh of another while
	// the stored token still works.
	refreshWait = 10 * time.Second
	// statusWait bounds how long a status waits for its read of storage.
	statusWait    = time.Second
	writeInterval = 30 * time.Second
)

// SetRefreshPolicy makes GetAccessToken refresh a grant once it is within
// beforeExpiry of expiry or older than maxAge. Zero keeps the default. Call
// it before the broker serves requests.
func (b *Broker) SetRefreshPolicy(beforeExpiry, maxAge time.Duration) {
	if beforeExpiry > 0 {
		b.refreshBefore = beforeExpiry
	}
	if maxAge > 0 {
		b.maxGrantAge = maxAge
	}
}

func New(s Store, adapters map[string]provider.Adapter, minters map[string]provider.Minter, configs []GrantConfig, logger *slog.Logger, m *metrics.Metrics) *Broker {
	if logger == nil {
		logger = slog.Default()
	}
	if m == nil {
		m = metrics.New()
	}
	if adapters == nil {
		adapters = map[string]provider.Adapter{}
	}
	if minters == nil {
		minters = map[string]provider.Minter{}
	}
	b := &Broker{adapters: adapters, minters: minters, store: s, grants: make(map[string]*grantState), grantProviders: make(map[string]string), logger: logger, metrics: m, refreshBefore: DefaultRefreshBeforeExpiry, maxGrantAge: DefaultMaxGrantAge}
	for _, config := range configs {
		b.grants[config.Name] = &grantState{}
		b.grantProviders[config.Name] = config.ProviderName
	}
	return b
}

func (b *Broker) state(name string) (*grantState, error) {
	s, ok := b.grants[name]
	if !ok {
		return nil, ErrNoGrant
	}
	return s, nil
}

type (
	refreshDiagnosticsKey struct{}
	refreshDiagnostics    struct {
		logger  *slog.Logger
		onReuse func()
	}
)

// WithRefreshDiagnostics routes the logs and token reuse notifications of a refresh to the caller that started it.
func WithRefreshDiagnostics(ctx context.Context, logger *slog.Logger, onReuse func()) context.Context {
	return context.WithValue(ctx, refreshDiagnosticsKey{}, refreshDiagnostics{logger, onReuse})
}

// fly makes op the grant's flight. The caller holds s.mu and saw no flight.
func (b *Broker) fly(s *grantState, grantName string, op func() (store.Grant, bool, error)) *flight {
	f := &flight{done: make(chan struct{})}
	s.flight = f
	go func() {
		defer func() {
			if r := recover(); r != nil {
				f.err = errors.New("grant operation panicked")
				b.metrics.RefreshFailures.Inc()
				b.logger.Error("tokenbroker grant operation panicked", "grant", grantName, "type", fmt.Sprintf("%T", r), "stack", string(debug.Stack()))
			}
			s.mu.Lock()
			s.flight = nil
			s.mu.Unlock()
			close(f.done)
		}()
		f.grant, f.fresh, f.err = op()
	}()
	return f
}

// RefreshAccessToken returns a token newer than the stored one. It rotates the
// grant, or shares a rotation that already runs. It stays until that ends, also
// when ctx ends, so that its caller can hold others back until then.
func (b *Broker) RefreshAccessToken(grantName string, ctx context.Context) (string, time.Time, error) {
	return b.awaitRefresh(ctx, grantName, true)
}

// awaitRefresh shares the grant's flight or starts one. An ordinary request
// leaves the flight of another when ctx ends. The request that starts a flight
// stays: it reports the result, and a shutdown that waits for requests then
// loses no rotation.
func (b *Broker) awaitRefresh(ctx context.Context, grantName string, force bool) (string, time.Time, error) {
	s, err := b.state(grantName)
	if err != nil {
		return "", time.Time{}, err
	}
	leave := ctx.Done()
	if force {
		leave = nil
	}
	for {
		s.mu.Lock()
		f := s.flight
		if f == nil {
			// Never rotate the previous grant while an exchanged login awaits storage.
			if s.pendingLogin != nil {
				s.mu.Unlock()
				return "", time.Time{}, ErrGrantPersistencePending
			}
			f = b.fly(s, grantName, func() (store.Grant, bool, error) { return b.refresh(ctx, s, grantName, force) })
			leave = nil
		}
		s.mu.Unlock()
		select {
		case <-f.done:
		case <-leave:
			return "", time.Time{}, errLeft
		}
		switch {
		case f.err != nil:
			return "", time.Time{}, f.err
		case force && !f.fresh:
			// The flight of an ordinary request found nothing to refresh.
		case f.grant.TokenBundle.AccessToken == "":
			return "", time.Time{}, ErrNoGrant
		default:
			return f.grant.TokenBundle.AccessToken, f.grant.TokenBundle.ExpiresAt, nil
		}
	}
}

// refresh runs in the grant's flight. An ordinary refresh rotates only a grant
// that is due now, because its caller can hold a copy from before the last
// flight.
func (b *Broker) refresh(ctx context.Context, s *grantState, grantName string, force bool) (_ store.Grant, _ bool, err error) {
	d, _ := ctx.Value(refreshDiagnosticsKey{}).(refreshDiagnostics)
	logger := d.logger
	if logger == nil {
		logger = b.logger
	}
	// The provider rotates the refresh token once, so the refresh does not end
	// with its caller.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshTimeout)
	defer cancel()

	b.metrics.Refreshes.Inc()
	defer func() {
		if err != nil {
			b.metrics.RefreshFailures.Inc()
			logger.Error("tokenbroker refresh failed", "grant", grantName, "err", err)
		}
	}()
	stored, err := b.loadGrant(ctx, grantName)
	if err != nil {
		return store.Grant{}, false, err
	}
	s.mu.Lock()
	grant, unsaved := s.observe(stored)
	refusal, notBefore := s.refusal, s.notBefore
	s.mu.Unlock()
	if unsaved {
		if grant, err = b.saveOrLoadNewer(ctx, grant); err != nil {
			return store.Grant{}, false, err
		}
		if b.canServeCachedGrant(grant, time.Now()) {
			return s.adopt(grant)
		}
	}
	if !force {
		now := time.Now()
		if b.canServeCachedGrant(grant, now) || (now.Before(notBefore) && usable(grant, now)) {
			return grant, false, nil
		}
		if now.Before(notBefore) {
			return store.Grant{}, false, errors.New("the last refresh returned a token that is not usable")
		}
	}
	if errors.Is(refusal, provider.ErrRefreshTokenReused) {
		// A successful rotation can await persistence indefinitely. Keep the
		// provider call blocked and let callers expose operator recovery state
		// without converting this uncertainty into a permanent login failure.
		return store.Grant{}, false, provider.ErrRefreshTokenReused
	}

	result, err := b.exchange(ctx, grant)
	if errors.Is(err, provider.ErrRefreshTokenReused) {
		b.metrics.ReusedRetries.Inc()
		if d.onReuse != nil {
			d.onReuse()
		} else {
			logger.Warn("tokenbroker refresh_token_reused, rereading durable grant and retrying once")
		}
		// Another broker spent the token. Its rotation wins when it is fresh, and
		// a rotation of that one would only waste it. An unchanged grant gets one
		// more call to confirm the refusal.
		stored, loadErr := b.loadGrant(ctx, grantName)
		if loadErr != nil {
			return store.Grant{}, false, loadErr
		}
		if store.CompareGrantVersion(stored, grant) > 0 && b.canServeCachedGrant(stored, time.Now()) {
			return s.adopt(stored)
		}
		// err is clear before the call, so a panic there counts one failure.
		grant, err = stored, nil
		result, err = b.exchange(ctx, grant)
	}
	if errors.Is(err, provider.ErrInvalidGrant) {
		// A login that replaced this one also ends it, so the answer says nothing
		// about the newer grant.
		stored, loadErr := b.loadGrant(ctx, grantName)
		if loadErr == nil && store.CompareGrantVersion(stored, grant) > 0 && stored.TokenBundle.AccessToken != "" {
			return s.adopt(stored)
		}
	}
	if err != nil {
		if errors.Is(err, provider.ErrInvalidGrant) || errors.Is(err, provider.ErrRefreshTokenReused) {
			s.mu.Lock()
			s.refused, s.refusal = &grant, err
			s.mu.Unlock()
		}
		return store.Grant{}, false, err
	}
	if result.IDToken != "" {
		grant.TokenBundle.IDToken = result.IDToken
	}
	if result.AccessToken != "" {
		grant.TokenBundle.AccessToken, grant.TokenBundle.ExpiresAt = result.AccessToken, result.ExpiresAt
	}
	if result.RefreshToken != "" {
		grant.TokenBundle.RefreshToken = result.RefreshToken
	}
	stamp := time.Now().UTC()
	s.mu.Lock()
	s.notBefore = stamp.Add(min(max(grant.TokenBundle.ExpiresAt.Sub(stamp)/2, time.Minute), time.Hour))
	s.mu.Unlock()
	if !stamp.After(grant.LastRefresh) {
		stamp = grant.LastRefresh.Add(time.Nanosecond)
	}
	grant.LastRefresh, grant.TokenBundle.LastRefresh = stamp, stamp
	if grant, err = b.saveRotation(ctx, s, grant); err != nil {
		return store.Grant{}, false, err
	}
	if result.AccessToken == "" {
		// The stored access token is the one that this refresh had to replace.
		return store.Grant{}, false, errors.New("refresh response holds no access token")
	}
	return s.adopt(grant)
}

// exchange spends the grant's refresh token at its provider. A
// client_credentials grant never has a refresh token: it re-mints.
func (b *Broker) exchange(ctx context.Context, grant store.Grant) (provider.TokenResponse, error) {
	refresher, hasRefresher := b.adapters[grant.ProviderName]
	minter, hasMinter := b.minters[grant.ProviderName]
	switch {
	case !hasRefresher && !hasMinter:
		return provider.TokenResponse{}, fmt.Errorf("provider %q is not configured", grant.ProviderName)
	case grant.TokenBundle.RefreshToken == "" && hasMinter:
		return minter.Mint(ctx)
	case grant.TokenBundle.RefreshToken == "":
		return provider.TokenResponse{}, errors.New("no refresh token")
	case !hasRefresher:
		return provider.TokenResponse{}, fmt.Errorf("provider %q does not support token refresh", grant.ProviderName)
	}
	return refresher.RefreshToken(ctx, grant.TokenBundle.RefreshToken)
}

// saveOrLoadNewer returns the grant that storage holds afterwards: this one,
// or the login or rotation that replaced it.
func (b *Broker) saveOrLoadNewer(ctx context.Context, grant store.Grant) (store.Grant, error) {
	err := b.saveGrant(ctx, grant)
	if errors.Is(err, store.ErrGrantNotNewer) {
		return b.loadGrant(ctx, grant.Name)
	}
	return grant, err
}

func (b *Broker) saveRotation(ctx context.Context, s *grantState, grant store.Grant) (store.Grant, error) {
	// Before the first write, so that a panic there cannot lose the rotation.
	s.mu.Lock()
	s.unsaved = &grant
	s.mu.Unlock()
	var err error
	for attempt := range 5 {
		if attempt > 0 {
			select {
			case <-time.After(time.Second << attempt):
			case <-ctx.Done():
			}
		}
		var saved store.Grant
		if saved, err = b.saveOrLoadNewer(ctx, grant); err == nil {
			return saved, nil
		}
	}
	b.writeRotation(grant)
	return store.Grant{}, err
}

// writeRotation saves a rotation in the background until storage holds it or a
// newer grant.
func (b *Broker) writeRotation(grant store.Grant) {
	time.AfterFunc(writeInterval, func() {
		err := b.saveGrant(context.Background(), grant)
		if err == nil || errors.Is(err, store.ErrGrantNotNewer) {
			return
		}
		b.logger.Error("tokenbroker rotated grant persistence retry failed", "grant", grant.Name, "err", err)
		b.writeRotation(grant)
	})
}

// CachedAccessToken is the read-only token path for usage observation. It never
// mints or rotates credentials; ordinary token serving owns OAuth refresh.
func (b *Broker) CachedAccessToken(grantName string, ctx context.Context) (string, time.Time, error) {
	if err := ctx.Err(); err != nil {
		return "", time.Time{}, err
	}
	if _, err := b.state(grantName); err != nil {
		return "", time.Time{}, err
	}
	grant, err := b.loadGrant(ctx, grantName)
	if err != nil {
		return "", time.Time{}, err
	}
	if !usable(grant, time.Now()) {
		return "", time.Time{}, ErrNoGrant
	}
	return grant.TokenBundle.AccessToken, grant.TokenBundle.ExpiresAt, nil
}

func usable(grant store.Grant, now time.Time) bool {
	return grant.TokenBundle.AccessToken != "" && grant.TokenBundle.ExpiresAt.Sub(now) > time.Minute
}

// CanServeCachedAccessToken reports whether ordinary token serving can use the
// durable access token without refreshing it. Unlike quota observation, this
// respects both refresh policy thresholds. It never clears a refresh block,
// rotates credentials, or returns token material to a login-status caller.
func (b *Broker) CanServeCachedAccessToken(grantName string) bool {
	if _, err := b.state(grantName); err != nil {
		return false
	}
	grant, err := b.loadGrant(context.Background(), grantName)
	return err == nil && b.canServeCachedGrant(grant, time.Now())
}

func (b *Broker) canServeCachedGrant(grant store.Grant, now time.Time) bool {
	return grant.TokenBundle.AccessToken != "" && !grant.TokenBundle.ExpiresAt.IsZero() &&
		grant.TokenBundle.ExpiresAt.Sub(now) > b.refreshBefore && now.Sub(grant.LastRefresh) <= b.maxGrantAge
}

// GetAccessToken returns the stored token, or a refreshed one when the stored
// grant is due. It returns ErrRefreshFailed when the refresh fails. A request
// that shares the refresh of another for refreshWait gets the stored token, if
// that still works.
func (b *Broker) GetAccessToken(grantName string, ctx context.Context) (string, time.Time, error) {
	if _, err := b.state(grantName); err != nil {
		return "", time.Time{}, err
	}
	grant, err := b.loadGrant(ctx, grantName)
	if err != nil {
		return "", time.Time{}, err
	}
	if b.canServeCachedGrant(grant, time.Now()) {
		return grant.TokenBundle.AccessToken, grant.TokenBundle.ExpiresAt, nil
	}
	_, canMint := b.minters[grant.ProviderName]
	if grant.TokenBundle.RefreshToken == "" && !canMint && (grant.TokenBundle.AccessToken == "" || grant.TokenBundle.ExpiresAt.IsZero()) {
		return "", time.Time{}, ErrNoGrant
	}
	wait := ctx
	if usable(grant, time.Now()) {
		var cancel context.CancelFunc
		wait, cancel = context.WithTimeout(ctx, refreshWait)
		defer cancel()
	}
	access, expiry, err := b.awaitRefresh(wait, grantName, false)
	switch {
	case err == nil:
		return access, expiry, nil
	case !errors.Is(err, errLeft):
		return "", time.Time{}, ErrRefreshFailed
	case ctx.Err() != nil:
		return "", time.Time{}, ctx.Err()
	}
	return grant.TokenBundle.AccessToken, grant.TokenBundle.ExpiresAt, nil
}

// SaveGrant installs an exchanged login after any active refresh. Once called,
// persistence is independent of the device flow's context: its code is one-use.
// A failed write keeps the bundle, and a background retry saves it without
// another exchange. The caller must serialize device flows, because SaveGrant
// refuses to replace a pending bundle.
func (b *Broker) SaveGrant(grant store.Grant) error {
	s, err := b.state(grant.Name)
	if err != nil {
		return err
	}
	// Refresh preserves this identity, including across broker replicas. The
	// flight that saves the login assigns the generation; LoginAt never orders
	// credentials.
	grant.LoginID, grant.LoginAt = rand.Text(), time.Now().UTC()
	grant.LoginGeneration = 0
	s.mu.Lock()
	if s.pendingLogin != nil {
		s.mu.Unlock()
		return ErrGrantPersistencePending
	}
	s.pendingLogin = &grant
	s.mu.Unlock()
	if err = b.RetryPendingGrant(grant.Name); err != nil {
		b.retryLogin(grant.Name)
	}
	return err
}

// retryLogin saves a pending login in the background until storage holds it or
// the login that replaced it.
func (b *Broker) retryLogin(name string) {
	time.AfterFunc(writeInterval, func() {
		if err := b.RetryPendingGrant(name); err != nil {
			b.logger.Error("tokenbroker login persistence retry failed", "grant", name, "err", err)
			b.retryLogin(name)
		}
	})
}

// RetryPendingGrant saves the pending login now, after the flight that runs.
// It returns nil when no login is pending.
func (b *Broker) RetryPendingGrant(name string) error {
	s, err := b.state(name)
	if err != nil {
		return err
	}
	for {
		s.mu.Lock()
		if s.pendingLogin == nil {
			s.mu.Unlock()
			return nil
		}
		f := s.flight
		own := f == nil
		if own {
			f = b.fly(s, name, func() (store.Grant, bool, error) { return b.installLogin(s) })
		}
		s.mu.Unlock()
		<-f.done
		if own {
			return f.err
		}
	}
}

// installLogin runs in the grant's flight, which alone changes or clears a
// pending login.
func (b *Broker) installLogin(s *grantState) (store.Grant, bool, error) {
	var grant store.Grant
	var err error
	for attempt := range 5 {
		if attempt > 0 {
			time.Sleep(250 * time.Millisecond << (attempt - 1))
		}
		if grant, err = b.saveLogin(s); err == nil {
			break
		}
	}
	if err != nil {
		// The login stays pending, whatever storage said.
		return store.Grant{}, false, ErrGrantPersistencePending
	}
	s.mu.Lock()
	s.pendingLogin, s.notBefore = nil, time.Time{}
	s.mu.Unlock()
	return s.adopt(grant)
}

func (b *Broker) saveLogin(s *grantState) (store.Grant, error) {
	// Secret writes have their own deadline, independent of login cancellation.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s.mu.Lock()
	login := *s.pendingLogin
	s.mu.Unlock()
	if login.LoginGeneration == 0 {
		stored, err := b.loadGrant(ctx, login.Name)
		if err != nil {
			return store.Grant{}, err
		}
		// Propose the next durable authorization generation once. Secret
		// resourceVersion CAS serializes competing installs. Retaining this
		// proposal across ambiguous writes prevents a retry from superseding
		// a login installed after it or replaying an already-rotated bundle.
		if stored.LoginGeneration == ^uint64(0) {
			return store.Grant{}, errors.New("login generation exhausted")
		}
		login.LoginGeneration = stored.LoginGeneration + 1
		login.LastRefresh = time.Now().UTC()
		login.TokenBundle.LastRefresh = login.LastRefresh
		s.mu.Lock()
		s.pendingLogin = &login
		s.mu.Unlock()
	}
	// A newer stored grant is this login after a lost write response, a
	// rotation of it by another replica, or another device login that won this
	// or a later generation. A prior login's refresh keeps its generation and
	// cannot win, regardless of either replica's clock.
	return b.saveOrLoadNewer(ctx, login)
}

func (b *Broker) loadGrant(ctx context.Context, name string) (store.Grant, error) {
	ctx, cancel := context.WithTimeout(ctx, store.RequestTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return store.Grant{}, err
	}
	var grant store.Grant
	var err error
	if st, ok := b.store.(interface {
		LoadGrantContext(context.Context, string) (store.Grant, error)
	}); ok {
		grant, err = st.LoadGrantContext(ctx, name)
	} else {
		grant, err = b.store.LoadGrant(name)
	}
	grant.Name = name
	if grant.ProviderName == "" {
		grant.ProviderName = b.grantProviders[name]
	}
	return grant, err
}

func (b *Broker) saveGrant(ctx context.Context, grant store.Grant) error {
	ctx, cancel := context.WithTimeout(ctx, store.RequestTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	if st, ok := b.store.(interface {
		SaveGrantIfNewerContext(context.Context, store.Grant) error
	}); ok {
		return st.SaveGrantIfNewerContext(ctx, grant)
	}
	return b.store.SaveGrantIfNewer(grant)
}

var (
	ErrNoGrant                 = errors.New("no_grant")
	ErrRefreshFailed           = errors.New("refresh_failed")
	ErrGrantPersistencePending = errors.New("grant_persistence_pending")
	errLeft                    = errors.New("left the refresh of another request")
)
