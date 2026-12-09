package bridge

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

const (
	defaultKubeAPIURL          = "https://kubernetes.default.svc:443"
	defaultKagentTokenAudience = "kagent-invocation"
	defaultTokenExpirationSecs = int64(600)
	defaultTokenRefreshMargin  = 120 * time.Second
	defaultTokenRequestTimeout = 10 * time.Second
)

// TokenRequestConfig configures a Kubernetes ServiceAccount TokenRequest minter
// used by t3-ate-bridge to impersonate explicitly allowlisted factory caller
// identities when inspecting or steering their kagent sessions.
type TokenRequestConfig struct {
	APIServerURL      string
	CallerTokenFile   string
	CAFile            string
	Audience          string
	ExpirationSeconds int64
	HTTPClient        *http.Client
	Now               func() time.Time
}

type cachedMintedToken struct {
	token     string
	refreshAt time.Time
}

// TokenRequestMinter mints and caches short-lived audience-bound ServiceAccount
// tokens via the Kubernetes authentication.k8s.io/v1 TokenRequest subresource.
type TokenRequestMinter struct {
	baseURL           string
	callerTokenFile   string
	audience          string
	expirationSeconds int64
	client            *http.Client
	now               func() time.Time

	mu    sync.Mutex
	cache map[string]cachedMintedToken
}

func normalizeKubeAPIURL(raw string) (string, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(raw), "/")
	if baseURL == "" {
		baseURL = defaultKubeAPIURL
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return "", fmt.Errorf("bridge: invalid kube api url %q", baseURL)
	}
	return baseURL, nil
}

func newKubeHTTPClient(caFile string, timeout time.Duration) (*http.Client, error) {
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if caPath := strings.TrimSpace(caFile); caPath != "" {
		caPEM, err := os.ReadFile(caPath)
		if err != nil {
			return nil, fmt.Errorf("bridge: read kube ca file %q: %w", caPath, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(caPEM) {
			return nil, fmt.Errorf("bridge: parse kube ca bundle %q: no valid certificates", caPath)
		}
		tlsCfg.RootCAs = pool
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			TLSClientConfig: tlsCfg,
			MaxIdleConns:    8,
			IdleConnTimeout: 60 * time.Second,
		},
	}, nil
}

func readKubeCallerToken(path string) (string, error) {
	rawCaller, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("bridge: read kube caller token: %w", err)
	}
	callerToken := strings.TrimSpace(string(rawCaller))
	if callerToken == "" {
		return "", fmt.Errorf("bridge: kube caller token file is empty")
	}
	return callerToken, nil
}

// NewTokenRequestMinter builds a validated TokenRequestMinter.
func NewTokenRequestMinter(cfg TokenRequestConfig) (*TokenRequestMinter, error) {
	baseURL, err := normalizeKubeAPIURL(cfg.APIServerURL)
	if err != nil {
		return nil, err
	}

	callerTokenFile := strings.TrimSpace(cfg.CallerTokenFile)
	if callerTokenFile == "" {
		return nil, fmt.Errorf("bridge: kube caller token file is required")
	}

	audience := strings.TrimSpace(cfg.Audience)
	if audience == "" {
		audience = defaultKagentTokenAudience
	}

	exp := cfg.ExpirationSeconds
	if exp <= 0 {
		exp = defaultTokenExpirationSecs
	}
	if exp < 600 {
		// Kubernetes API server enforces a minimum of 600s on TokenRequest.
		exp = 600
	}

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient, err = newKubeHTTPClient(cfg.CAFile, defaultTokenRequestTimeout)
		if err != nil {
			return nil, err
		}
	}

	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	return &TokenRequestMinter{
		baseURL:           baseURL,
		callerTokenFile:   callerTokenFile,
		audience:          audience,
		expirationSeconds: exp,
		client:            httpClient,
		now:               nowFn,
		cache:             make(map[string]cachedMintedToken),
	}, nil
}

// TokenSource returns a kagent.TokenSource that mints and caches tokens for
// the given ServiceAccount.
func (m *TokenRequestMinter) TokenSource(namespace, serviceAccount string) *kagent.TokenSource {
	ns := strings.TrimSpace(namespace)
	sa := strings.TrimSpace(serviceAccount)
	return &kagent.TokenSource{
		Fetch: func() (string, error) {
			ctx, cancel := context.WithTimeout(context.Background(), defaultTokenRequestTimeout)
			defer cancel()
			return m.MintToken(ctx, ns, sa)
		},
	}
}

type tokenRequestBody struct {
	APIVersion string           `json:"apiVersion"`
	Kind       string           `json:"kind"`
	Spec       tokenRequestSpec `json:"spec"`
}

type tokenRequestSpec struct {
	Audiences         []string `json:"audiences"`
	ExpirationSeconds int64    `json:"expirationSeconds"`
}

type tokenRequestResponse struct {
	Status struct {
		Token               string `json:"token"`
		ExpirationTimestamp string `json:"expirationTimestamp"`
	} `json:"status"`
}

// MintToken returns a cached or freshly minted ServiceAccount JWT bound to the
// configured audience.
func (m *TokenRequestMinter) MintToken(ctx context.Context, namespace, serviceAccount string) (string, error) {
	if err := protocol.ValidateSessionID(namespace); err != nil {
		return "", fmt.Errorf("bridge: tokenrequest invalid namespace %q: %w", namespace, err)
	}
	if err := protocol.ValidateSessionID(serviceAccount); err != nil {
		return "", fmt.Errorf("bridge: tokenrequest invalid serviceAccount %q: %w", serviceAccount, err)
	}

	key := namespace + "/" + serviceAccount
	now := m.now()

	m.mu.Lock()
	if cached, ok := m.cache[key]; ok && cached.token != "" && now.Before(cached.refreshAt) {
		tok := cached.token
		m.mu.Unlock()
		return tok, nil
	}
	m.mu.Unlock()

	callerToken, err := readKubeCallerToken(m.callerTokenFile)
	if err != nil {
		return "", err
	}

	payload, err := json.Marshal(tokenRequestBody{
		APIVersion: "authentication.k8s.io/v1",
		Kind:       "TokenRequest",
		Spec: tokenRequestSpec{
			Audiences:         []string{m.audience},
			ExpirationSeconds: m.expirationSeconds,
		},
	})
	if err != nil {
		return "", fmt.Errorf("bridge: marshal tokenrequest: %w", err)
	}

	endpoint := fmt.Sprintf("%s/api/v1/namespaces/%s/serviceaccounts/%s/token",
		m.baseURL, url.PathEscape(namespace), url.PathEscape(serviceAccount))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", fmt.Errorf("bridge: build tokenrequest for %s: %w", key, err)
	}
	req.Header.Set("Authorization", "Bearer "+callerToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := m.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("bridge: tokenrequest %s: %w", key, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("bridge: read tokenrequest response for %s: %w", key, err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var statusErr struct {
			Message string `json:"message"`
			Reason  string `json:"reason"`
		}
		if json.Unmarshal(body, &statusErr) == nil && statusErr.Message != "" {
			return "", fmt.Errorf("bridge: tokenrequest %s failed (%d %s): %s", key, resp.StatusCode, statusErr.Reason, statusErr.Message)
		}
		return "", fmt.Errorf("bridge: tokenrequest %s failed (%d %s)", key, resp.StatusCode, http.StatusText(resp.StatusCode))
	}

	var parsed tokenRequestResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("bridge: decode tokenrequest response for %s: %w", key, err)
	}
	minted := strings.TrimSpace(parsed.Status.Token)
	if minted == "" {
		return "", fmt.Errorf("bridge: tokenrequest %s returned empty token", key)
	}

	expTime := now.Add(time.Duration(m.expirationSeconds) * time.Second)
	if ts := strings.TrimSpace(parsed.Status.ExpirationTimestamp); ts != "" {
		if parsedTS, parseErr := time.Parse(time.RFC3339, ts); parseErr == nil {
			expTime = parsedTS
		}
	}

	ttl := expTime.Sub(now)
	margin := defaultTokenRefreshMargin
	if ttl > 0 && margin >= ttl/2 {
		margin = ttl / 2
	}
	refreshAt := expTime.Add(-margin)

	m.mu.Lock()
	m.cache[key] = cachedMintedToken{
		token:     minted,
		refreshAt: refreshAt,
	}
	m.mu.Unlock()

	return minted, nil
}
