package server

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/auth"
	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/store"
)

const (
	maxCIAttestationBytes int64 = 16 << 10
	// maxCIAttestationTTL is the longest time between passed_at and expires_at.
	maxCIAttestationTTL = 24 * time.Hour
	maxCIClockSkew      = 5 * time.Minute
)

// refuseActors answers 403 to an actor JWT, whatever the allowlists say (REV-1).
// Substrate adds such a token to each call from a sandbox. The claims are not
// verified: they can only refuse a call.
func (s *Server) refuseActors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The gateway can use either header, so each value counts.
		tokens := slices.Clone(r.Header.Values("X-Api-Key"))
		for _, value := range r.Header.Values("Authorization") {
			_, token, _ := strings.Cut(value, " ")
			tokens = append(tokens, token)
		}
		if slices.ContainsFunc(tokens, namesActor) {
			s.logger.Warn("actor JWT refused", "path", r.URL.Path)
			writeJSONError(w, http.StatusForbidden, "forbidden")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func namesActor(token string) bool {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return false
	}
	var claims struct {
		Subject string          `json:"sub"`
		Actor   json.RawMessage `json:"actor.ate.dev"`
	}
	return json.Unmarshal(raw, &claims) == nil && (claims.Actor != nil || strings.HasPrefix(claims.Subject, "actor/"))
}

type putCIAttestationRequest struct {
	Schema string `json:"schema"`
	store.CandidateCIKey
	RunnerImageDigest string    `json:"runner_image_digest"`
	PassedAt          time.Time `json:"passed_at"`
	ExpiresAt         time.Time `json:"expires_at"`
}

// handlePutCIAttestation stores a candidate_ci_v1 record. The attester is the
// caller that TokenReview names, never a field of the request.
func (s *Server) handlePutCIAttestation(w http.ResponseWriter, r *http.Request) {
	var req putCIAttestationRequest
	if err := decodeStrictJSON(w, r, maxCIAttestationBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	now := time.Now()
	if req.Schema != store.CandidateCISchema || !req.ExpiresAt.After(now) ||
		req.PassedAt.After(now.Add(maxCIClockSkew)) || req.ExpiresAt.Sub(req.PassedAt) > maxCIAttestationTTL {
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	saved, created, err := s.store.PutCandidateCI(r.Context(), store.CandidateCI{
		CandidateCIKey:    req.CandidateCIKey,
		RunnerImageDigest: req.RunnerImageDigest,
		AttesterSubject:   auth.User(r.Context()),
		PassedAt:          req.PassedAt,
		ExpiresAt:         req.ExpiresAt,
	})
	switch {
	case errors.Is(err, store.ErrInvalidInput):
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
	case errors.Is(err, store.ErrConflict):
		writeJSONError(w, http.StatusConflict, "attestation_conflict")
	case err != nil:
		s.logger.Error("put CI attestation failed", "head_sha", req.HeadSHA, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
	case created:
		writeJSON(w, http.StatusCreated, saved)
	default:
		writeJSON(w, http.StatusOK, saved)
	}
}

func (s *Server) handleGetCIAttestation(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	found, err := s.store.GetCandidateCI(r.Context(), store.CandidateCIKey{
		Repository:    q.Get("repository"),
		MergeBase:     q.Get("merge_base"),
		HeadSHA:       q.Get("head_sha"),
		TreeSHA:       q.Get("tree_sha"),
		ProfileDigest: q.Get("profile_digest"),
	})
	switch {
	case errors.Is(err, store.ErrInvalidInput):
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
	case errors.Is(err, store.ErrNotFound):
		writeJSONError(w, http.StatusNotFound, "attestation_not_found")
	case err != nil:
		s.logger.Error("get CI attestation failed", "head_sha", q.Get("head_sha"), "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
	default:
		writeJSON(w, http.StatusOK, found)
	}
}
