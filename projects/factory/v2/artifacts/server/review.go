package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/store"
)

const (
	MaxReviewPayloadBytes         int64 = 256 << 10
	DefaultReviewCandidateTTLSecs int64 = 24 * 3600
	MaxReviewCandidateTTLSecs     int64 = 7 * 24 * 3600
	maxReviewKeyLen                     = 256
)

type acquireReviewSlotRequest struct {
	AdmissionID        string `json:"admission_id"`
	PoolKey            string `json:"pool_key"`
	RepoKey            string `json:"repo_key"`
	PRNumber           int    `json:"pr_number"`
	HeadSHA            string `json:"head_sha"`
	Kind               string `json:"kind"`
	PriorityTier       int    `json:"priority_tier"`
	StarveAfterSeconds int    `json:"starve_after_seconds"`
	WorkflowID         string `json:"workflow_id"`
	MaxConcurrency     int    `json:"max_concurrency"`
	LeaseSeconds       int    `json:"lease_seconds"`
}

type acquireReviewSlotResponse struct {
	Admitted      bool                  `json:"admitted"`
	QueuePosition int                   `json:"queue_position"`
	Admission     store.ReviewAdmission `json:"admission"`
}

func (s *Server) handleReviewAdmissionAcquire(w http.ResponseWriter, r *http.Request) {
	req, ok := s.readAcquireRequest(w, r)
	if !ok {
		return
	}
	if resp, ok := s.acquireReviewSlot(w, r, req); ok {
		writeJSON(w, http.StatusOK, resp)
	}
}

func (s *Server) readAcquireRequest(w http.ResponseWriter, r *http.Request) (acquireReviewSlotRequest, bool) {
	var req acquireReviewSlotRequest
	if s.mode != ModeStandard {
		writeJSONError(w, http.StatusNotFound, "not_found")
		return req, false
	}
	if err := decodeStrictJSON(w, r, MaxReviewPayloadBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
		return req, false
	}
	return req, true
}

// acquireReviewSlot asks for the slot once. On an error it writes the response
// and returns false.
func (s *Server) acquireReviewSlot(w http.ResponseWriter, r *http.Request, req acquireReviewSlotRequest) (acquireReviewSlotResponse, bool) {
	admission, admitted, err := s.store.AcquireReviewSlot(r.Context(), store.AcquireReviewSlotParams{
		AdmissionID:        req.AdmissionID,
		PoolKey:            req.PoolKey,
		RepoKey:            req.RepoKey,
		PRNumber:           req.PRNumber,
		HeadSHA:            req.HeadSHA,
		Kind:               req.Kind,
		PriorityTier:       req.PriorityTier,
		StarveAfterSeconds: req.StarveAfterSeconds,
		WorkflowID:         req.WorkflowID,
		MaxConcurrency:     req.MaxConcurrency,
		LeaseSeconds:       req.LeaseSeconds,
	})
	switch {
	case errors.Is(err, store.ErrInvalidInput):
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
		return acquireReviewSlotResponse{}, false
	case errors.Is(err, store.ErrConflict):
		writeJSONError(w, http.StatusConflict, "admission_conflict")
		return acquireReviewSlotResponse{}, false
	case err != nil:
		s.logger.Error("acquire review slot failed", "admission_id", req.AdmissionID, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return acquireReviewSlotResponse{}, false
	}
	return acquireReviewSlotResponse{
		Admitted:      admitted,
		QueuePosition: admission.QueuePosition,
		Admission:     admission,
	}, true
}

func (s *Server) handleReviewAdmissionRelease(w http.ResponseWriter, r *http.Request) {
	if s.mode != ModeStandard {
		writeJSONError(w, http.StatusNotFound, "not_found")
		return
	}
	admissionID := r.PathValue("admission_id")
	if !isValidReviewKey(admissionID) {
		writeJSONError(w, http.StatusBadRequest, "invalid_admission_id")
		return
	}
	if err := s.store.ReleaseReviewSlot(r.Context(), admissionID); err != nil {
		if errors.Is(err, store.ErrInvalidInput) {
			writeJSONError(w, http.StatusBadRequest, "invalid_admission_id")
			return
		}
		s.logger.Error("release review slot failed", "admission_id", admissionID, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"admission_id": admissionID,
		"state":        store.ReviewStateReleased,
	})
}

func (s *Server) handleReviewAdmissionCancel(w http.ResponseWriter, r *http.Request) {
	if s.mode != ModeStandard {
		writeJSONError(w, http.StatusNotFound, "not_found")
		return
	}
	admissionID := r.PathValue("admission_id")
	if !isValidReviewKey(admissionID) {
		writeJSONError(w, http.StatusBadRequest, "invalid_admission_id")
		return
	}
	if err := s.store.CancelReviewSlot(r.Context(), admissionID); err != nil {
		if errors.Is(err, store.ErrInvalidInput) {
			writeJSONError(w, http.StatusBadRequest, "invalid_admission_id")
			return
		}
		s.logger.Error("cancel review slot failed", "admission_id", admissionID, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"admission_id": admissionID,
		"state":        store.ReviewStateCancelled,
	})
}

type putReviewCandidateRequest struct {
	BasisHash        string     `json:"basis_hash,omitempty"`
	RepoKey          string     `json:"repo_key"`
	AuthorApp        string     `json:"author_app"`
	Branch           string     `json:"branch"`
	CommitSHA        string     `json:"commit_sha"`
	TreeSHA          string     `json:"tree_sha"`
	MergeBase        string     `json:"merge_base"`
	RulesDigest      string     `json:"rules_digest"`
	TurnID           string     `json:"turn_id"`
	FindingsBlobKey  string     `json:"findings_blob_key"`
	FindingsSHA256   string     `json:"findings_sha256"`
	CoverageComplete bool       `json:"coverage_complete"`
	UnresolvedHold   bool       `json:"unresolved_hold"`
	ExpiresAt        *time.Time `json:"expires_at,omitempty"`
	TTLSeconds       int64      `json:"ttl_seconds,omitempty"`
}

func (s *Server) handlePutReviewCandidate(w http.ResponseWriter, r *http.Request) {
	if s.mode != ModeStandard {
		writeJSONError(w, http.StatusNotFound, "not_found")
		return
	}
	basisHash := r.PathValue("basis_hash")
	if !isValidReviewKey(basisHash) {
		writeJSONError(w, http.StatusBadRequest, "invalid_basis_hash")
		return
	}
	var req putReviewCandidateRequest
	if err := decodeStrictJSON(w, r, MaxReviewPayloadBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	if req.BasisHash != "" && req.BasisHash != basisHash {
		writeJSONError(w, http.StatusBadRequest, "basis_hash_mismatch")
		return
	}
	var expiresAt time.Time
	switch {
	case req.ExpiresAt != nil:
		expiresAt = req.ExpiresAt.UTC()
	case req.TTLSeconds < 0 || req.TTLSeconds > MaxReviewCandidateTTLSecs:
		writeJSONError(w, http.StatusBadRequest, "invalid_ttl")
		return
	case req.TTLSeconds > 0:
		expiresAt = time.Now().UTC().Add(time.Duration(req.TTLSeconds) * time.Second)
	default:
		expiresAt = time.Now().UTC().Add(time.Duration(DefaultReviewCandidateTTLSecs) * time.Second)
	}

	saved, err := s.store.PutReviewCandidate(r.Context(), store.ReviewCandidate{
		BasisHash:        basisHash,
		RepoKey:          req.RepoKey,
		AuthorApp:        req.AuthorApp,
		Branch:           req.Branch,
		CommitSHA:        req.CommitSHA,
		TreeSHA:          req.TreeSHA,
		MergeBase:        req.MergeBase,
		RulesDigest:      req.RulesDigest,
		TurnID:           req.TurnID,
		FindingsBlobKey:  req.FindingsBlobKey,
		FindingsSHA256:   req.FindingsSHA256,
		CoverageComplete: req.CoverageComplete,
		UnresolvedHold:   req.UnresolvedHold,
		ExpiresAt:        expiresAt,
	})
	switch {
	case errors.Is(err, store.ErrInvalidInput):
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	case err != nil:
		s.logger.Error("put review candidate failed", "basis_hash", basisHash, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleGetReviewCandidate(w http.ResponseWriter, r *http.Request) {
	if s.mode != ModeStandard {
		writeJSONError(w, http.StatusNotFound, "not_found")
		return
	}
	basisHash := r.PathValue("basis_hash")
	if !isValidReviewKey(basisHash) {
		writeJSONError(w, http.StatusBadRequest, "invalid_basis_hash")
		return
	}
	cand, err := s.store.GetReviewCandidate(r.Context(), basisHash)
	switch {
	case errors.Is(err, store.ErrInvalidInput):
		writeJSONError(w, http.StatusBadRequest, "invalid_basis_hash")
		return
	case errors.Is(err, store.ErrNotFound):
		writeJSONError(w, http.StatusNotFound, "candidate_not_found")
		return
	case err != nil:
		s.logger.Error("get review candidate failed", "basis_hash", basisHash, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	writeJSON(w, http.StatusOK, cand)
}

type recordReviewShadowDiffRequest struct {
	RepoKey         string          `json:"repo_key"`
	PRNumber        int             `json:"pr_number"`
	HeadSHA         string          `json:"head_sha"`
	V2Verdict       string          `json:"v2_verdict"`
	V2RoundClass    string          `json:"v2_round_class"`
	V2FindingsCount int             `json:"v2_findings_count"`
	V2BlockingCount int             `json:"v2_blocking_count"`
	V2GatesJSON     json.RawMessage `json:"v2_gates_json,omitempty"`
	V2MergeGroup    bool            `json:"v2_merge_group"`
	V1Verdict       string          `json:"v1_verdict,omitempty"`
	V1FindingsCount int             `json:"v1_findings_count,omitempty"`
	V1GatesJSON     json.RawMessage `json:"v1_gates_json,omitempty"`
	ParityOK        bool            `json:"parity_ok"`
	DiffSummary     string          `json:"diff_summary,omitempty"`
}

func (s *Server) handleRecordReviewShadowDiff(w http.ResponseWriter, r *http.Request) {
	if s.mode != ModeStandard {
		writeJSONError(w, http.StatusNotFound, "not_found")
		return
	}
	var req recordReviewShadowDiffRequest
	if err := decodeStrictJSON(w, r, MaxReviewPayloadBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	saved, err := s.store.RecordReviewShadowDiff(r.Context(), store.ReviewShadowDiff{
		RepoKey:         req.RepoKey,
		PRNumber:        req.PRNumber,
		HeadSHA:         req.HeadSHA,
		V2Verdict:       req.V2Verdict,
		V2RoundClass:    req.V2RoundClass,
		V2FindingsCount: req.V2FindingsCount,
		V2BlockingCount: req.V2BlockingCount,
		V2GatesJSON:     req.V2GatesJSON,
		V2MergeGroup:    req.V2MergeGroup,
		V1Verdict:       req.V1Verdict,
		V1FindingsCount: req.V1FindingsCount,
		V1GatesJSON:     req.V1GatesJSON,
		ParityOK:        req.ParityOK,
		DiffSummary:     req.DiffSummary,
	})
	switch {
	case errors.Is(err, store.ErrInvalidInput):
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	case err != nil:
		s.logger.Error("record review shadow diff failed", "repo_key", req.RepoKey, "pr_number", req.PRNumber, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}

	parityLabel := "mismatch"
	if saved.ParityOK {
		parityLabel = "match"
	}
	if s.metrics != nil && s.metrics.ReviewShadowDiffs != nil {
		s.metrics.ReviewShadowDiffs.WithLabelValues(parityLabel).Inc()
	}
	writeJSON(w, http.StatusCreated, saved)
}

type listReviewShadowDiffsResponse struct {
	Diffs []store.ReviewShadowDiff `json:"diffs"`
}

func (s *Server) handleListReviewShadowDiffs(w http.ResponseWriter, r *http.Request) {
	if s.mode != ModeStandard {
		writeJSONError(w, http.StatusNotFound, "not_found")
		return
	}
	repoKey := strings.TrimSpace(r.URL.Query().Get("repo_key"))
	limit := store.DefaultShadowDiffLimit
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil || parsed <= 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid_limit")
			return
		}
		limit = parsed
	}
	diffs, err := s.store.ListReviewShadowDiffs(r.Context(), repoKey, limit)
	if err != nil {
		s.logger.Error("list review shadow diffs failed", "repo_key", repoKey, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	writeJSON(w, http.StatusOK, listReviewShadowDiffsResponse{Diffs: diffs})
}

func isValidReviewKey(k string) bool {
	if strings.TrimSpace(k) == "" || len(k) > maxReviewKeyLen {
		return false
	}
	return !strings.ContainsAny(k, "/\\\x00")
}
