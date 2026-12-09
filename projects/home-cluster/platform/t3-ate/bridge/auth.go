package bridge

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
)

// AuthMode constants for bridge HTTP authentication.
const (
	AuthModeNone   = "none"
	AuthModeBearer = "bearer"
	AuthModeHeader = "header"
)

// Principal identifies an authenticated caller reaching t3-ate-bridge.
type Principal struct {
	Subject string
	Groups  []string
}

type principalContextKey struct{}

// WithPrincipal attaches p to ctx.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalContextKey{}, p)
}

// PrincipalFromContext retrieves the authenticated Principal, if present.
func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalContextKey{}).(Principal)
	return p, ok
}

// Authenticator validates an incoming HTTP request and returns the caller's
// Principal or an error if unauthenticated.
type Authenticator interface {
	Authenticate(r *http.Request) (Principal, error)
}

// AuthConfig configures the bridge HTTP authenticator.
type AuthConfig struct {
	Mode         string
	TokenFile    string
	UserHeader   string
	GroupsHeader string
}

// NewAuthenticator builds an Authenticator from cfg.
func NewAuthenticator(cfg AuthConfig) (Authenticator, error) {
	mode := strings.ToLower(strings.TrimSpace(cfg.Mode))
	switch mode {
	case "", AuthModeNone:
		return NoopAuthenticator{}, nil
	case AuthModeBearer:
		path := strings.TrimSpace(cfg.TokenFile)
		if path == "" {
			return nil, errors.New("bridge auth: bearer mode requires token file")
		}
		return &BearerFileAuthenticator{Path: path}, nil
	case AuthModeHeader:
		hdr := strings.TrimSpace(cfg.UserHeader)
		if hdr == "" {
			return nil, errors.New("bridge auth: header mode requires user header name")
		}
		return &TrustedHeaderAuthenticator{
			UserHeader:   hdr,
			GroupsHeader: strings.TrimSpace(cfg.GroupsHeader),
		}, nil
	default:
		return nil, fmt.Errorf("bridge auth: unsupported mode %q", cfg.Mode)
	}
}

// NoopAuthenticator permits all requests (for local Unix-socket deployments
// where OS file permissions enforce caller authentication).
type NoopAuthenticator struct{}

// Authenticate returns a local operator principal.
func (NoopAuthenticator) Authenticate(_ *http.Request) (Principal, error) {
	return Principal{Subject: "local"}, nil
}

// BearerFileAuthenticator validates Authorization: Bearer <token> against a
// token file re-read per request so secret rotations apply without restarts.
type BearerFileAuthenticator struct {
	Path string
}

// Authenticate verifies the bearer token in constant time.
func (a *BearerFileAuthenticator) Authenticate(r *http.Request) (Principal, error) {
	expectedRaw, err := os.ReadFile(a.Path)
	if err != nil {
		return Principal{}, fmt.Errorf("read auth token file: %w", err)
	}
	expected := strings.TrimSpace(string(expectedRaw))
	if expected == "" {
		return Principal{}, errors.New("configured auth token is empty")
	}

	got, ok := parseBearerToken(r.Header.Get("Authorization"))
	if !ok || subtle.ConstantTimeCompare([]byte(got), []byte(expected)) != 1 {
		return Principal{}, errors.New("invalid or missing bearer token")
	}
	return Principal{Subject: "bearer"}, nil
}

// TrustedHeaderAuthenticator extracts caller identity from headers injected by
// a trusted authenticating proxy (such as Envoy Gateway, oauth2-proxy,
// Tailscale Serve, or Cloudflare Access).
type TrustedHeaderAuthenticator struct {
	UserHeader   string
	GroupsHeader string
}

// Authenticate reads the configured identity headers.
func (a *TrustedHeaderAuthenticator) Authenticate(r *http.Request) (Principal, error) {
	user := strings.TrimSpace(r.Header.Get(a.UserHeader))
	if user == "" {
		return Principal{}, fmt.Errorf("missing identity header %q", a.UserHeader)
	}
	var groups []string
	if a.GroupsHeader != "" {
		for _, g := range strings.Split(r.Header.Get(a.GroupsHeader), ",") {
			if g = strings.TrimSpace(g); g != "" {
				groups = append(groups, g)
			}
		}
	}
	return Principal{Subject: user, Groups: groups}, nil
}

func parseBearerToken(header string) (string, bool) {
	scheme, token, ok := strings.Cut(strings.TrimSpace(header), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return "", false
	}
	return token, true
}

// AuthMiddleware wraps next so all non-health endpoints require authentication
// via auth. Health endpoints (/healthz, /readyz) remain unauthenticated for
// Kubernetes probes.
func AuthMiddleware(auth Authenticator, logger *slog.Logger, next http.Handler) http.Handler {
	if auth == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
			next.ServeHTTP(w, r)
			return
		}
		principal, err := auth.Authenticate(r)
		if err != nil {
			if logger != nil {
				logger.Warn("bridge request unauthorized", "path", r.URL.Path, "error", err)
			}
			writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
			return
		}
		next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), principal)))
	})
}
