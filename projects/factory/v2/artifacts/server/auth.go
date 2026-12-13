package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/broker/auth"
)

// TokenReviewer validates Kubernetes ServiceAccount bearer tokens via TokenReview.
type TokenReviewer interface {
	Review(ctx context.Context, token string) (string, error)
}

// ActorVerifier verifies Substrate actor JWTs.
type ActorVerifier interface {
	Verify(ctx context.Context, raw string) (actorjwt.Identity, error)
}

// InternalAuth authenticates internal control-plane and stream callers using
// either a verified client mTLS SPIFFE URI SAN or a Kubernetes TokenReview
// projected ServiceAccount Bearer JWT.
type InternalAuth struct {
	Reviewer TokenReviewer
	Logger   *slog.Logger
}

// Require wraps next so only callers whose mTLS SPIFFE ID is in allowedSPIFFE
// or whose TokenReview username is in allowedSubjects may proceed.
func (ia *InternalAuth) Require(allowedSubjects, allowedSPIFFE []string, next http.Handler) http.Handler {
	subjects := make(map[string]bool, len(allowedSubjects))
	for _, s := range allowedSubjects {
		if s != "" {
			subjects[s] = true
		}
	}
	spiffes := make(map[string]bool, len(allowedSPIFFE))
	for _, s := range allowedSPIFFE {
		if s != "" {
			spiffes[s] = true
		}
	}
	logger := ia.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 1. Check verified client mTLS SPIFFE URI SAN first if present.
		if spiffeID, ok := clientSPIFFEID(r); ok {
			if !spiffes[spiffeID] {
				logger.Warn("internal mTLS caller not authorized", "spiffe_id", spiffeID, "path", r.URL.Path)
				writeJSONError(w, http.StatusForbidden, "forbidden")
				return
			}
			next.ServeHTTP(w, r.WithContext(auth.WithUser(r.Context(), spiffeID)))
			return
		}

		// 2. Otherwise require Bearer JWT verified via Kubernetes TokenReview.
		token, ok := auth.BearerToken(r)
		if !ok {
			writeJSONError(w, http.StatusUnauthorized, "unauthenticated")
			return
		}
		if ia.Reviewer == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "token_review_unavailable")
			return
		}
		user, err := ia.Reviewer.Review(r.Context(), token)
		switch {
		case errors.Is(err, auth.ErrUnauthenticated):
			writeJSONError(w, http.StatusUnauthorized, "unauthenticated")
			return
		case err != nil:
			logger.Error("token review failed", "err", err)
			writeJSONError(w, http.StatusServiceUnavailable, "token_review_unavailable")
			return
		case !subjects[user]:
			logger.Warn("internal caller not authorized", "user", user, "path", r.URL.Path)
			writeJSONError(w, http.StatusForbidden, "forbidden")
			return
		}
		next.ServeHTTP(w, r.WithContext(auth.WithUser(r.Context(), user)))
	})
}

func clientSPIFFEID(r *http.Request) (string, bool) {
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.PeerCertificates) == 0 {
		return "", false
	}
	leaf := r.TLS.PeerCertificates[0]
	for _, u := range leaf.URIs {
		if u.Scheme == "spiffe" && strings.HasPrefix(u.String(), "spiffe://") {
			return u.String(), true
		}
	}
	return "", false
}
