package server

import (
	"errors"
	"net/http"
	"slices"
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

// requireCIReaderActor admits the actors of the listed atespaces. It guards one
// read: a CI runner has no ServiceAccount token, and no grant.
func (s *Server) requireCIReaderActor(atespaces []string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := s.verifyActor(w, r)
		if !ok {
			return
		}
		if !slices.Contains(atespaces, id.Atespace) {
			s.metrics.ActorRejections.WithLabelValues(s.mode, "atespace_forbidden").Inc()
			writeJSONError(w, http.StatusForbidden, "atespace_forbidden")
			return
		}
		next.ServeHTTP(w, r)
	})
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
