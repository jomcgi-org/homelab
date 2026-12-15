package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/store"
)

const (
	MaxWorkItemPayloadBytes int64 = 64 << 10
	maxWorkItemKeyLen             = 256
)

type reserveWriteIntentRequest struct {
	IntentID               string `json:"intent_id"`
	ExpectedStopGeneration int64  `json:"expected_stop_generation"`
	ActionKind             string `json:"action_kind"`
	PayloadDigest          string `json:"payload_digest"`
}

type settleWriteIntentRequest struct {
	Status     string `json:"status"`
	ExternalID string `json:"external_id,omitempty"`
}

func (s *Server) handleStopWorkItem(w http.ResponseWriter, r *http.Request) {
	if s.mode != ModeStandard {
		writeJSONError(w, http.StatusNotFound, "not_found")
		return
	}
	key := r.PathValue("key")
	if !isValidWorkItemKey(key) {
		writeJSONError(w, http.StatusBadRequest, "invalid_work_item_key")
		return
	}
	gen, err := s.store.StopWorkItem(r.Context(), key)
	switch {
	case errors.Is(err, store.ErrInvalidInput):
		writeJSONError(w, http.StatusBadRequest, "invalid_work_item_key")
		return
	case err != nil:
		s.logger.Error("stop work item failed", "work_item_key", key, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	writeJSON(w, http.StatusOK, gen)
}

func (s *Server) handleReserveWriteIntent(w http.ResponseWriter, r *http.Request) {
	if s.mode != ModeStandard {
		writeJSONError(w, http.StatusNotFound, "not_found")
		return
	}
	key := r.PathValue("key")
	if !isValidWorkItemKey(key) {
		writeJSONError(w, http.StatusBadRequest, "invalid_work_item_key")
		return
	}
	var req reserveWriteIntentRequest
	if err := decodeStrictJSON(w, r, MaxWorkItemPayloadBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	if !isValidWorkItemKey(req.IntentID) {
		writeJSONError(w, http.StatusBadRequest, "invalid_intent_id")
		return
	}
	intent, created, err := s.store.ReserveWriteIntent(r.Context(), store.ReserveWriteIntentParams{
		IntentID:               req.IntentID,
		WorkItemKey:            key,
		ExpectedStopGeneration: req.ExpectedStopGeneration,
		ActionKind:             req.ActionKind,
		PayloadDigest:          req.PayloadDigest,
	})
	switch {
	case errors.Is(err, store.ErrInvalidInput):
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	case errors.Is(err, store.ErrStaleGeneration):
		writeJSONError(w, http.StatusConflict, "stale_generation")
		return
	case errors.Is(err, store.ErrConflict):
		writeJSONError(w, http.StatusConflict, "intent_conflict")
		return
	case err != nil:
		s.logger.Error("reserve write intent failed", "work_item_key", key, "intent_id", req.IntentID, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, intent)
}

func (s *Server) handleSettleWriteIntent(w http.ResponseWriter, r *http.Request) {
	if s.mode != ModeStandard {
		writeJSONError(w, http.StatusNotFound, "not_found")
		return
	}
	key := r.PathValue("key")
	intentID := r.PathValue("intent_id")
	if !isValidWorkItemKey(key) || !isValidWorkItemKey(intentID) {
		writeJSONError(w, http.StatusBadRequest, "invalid_key")
		return
	}
	var req settleWriteIntentRequest
	if err := decodeStrictJSON(w, r, MaxWorkItemPayloadBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	settled, err := s.store.SettleWriteIntent(r.Context(), store.SettleWriteIntentParams{
		IntentID:    intentID,
		WorkItemKey: key,
		Status:      req.Status,
		ExternalID:  req.ExternalID,
	})
	switch {
	case errors.Is(err, store.ErrInvalidInput):
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	case errors.Is(err, store.ErrNotFound):
		writeJSONError(w, http.StatusNotFound, "intent_not_found")
		return
	case errors.Is(err, store.ErrConflict):
		writeJSONError(w, http.StatusConflict, "intent_conflict")
		return
	case err != nil:
		s.logger.Error("settle write intent failed", "work_item_key", key, "intent_id", intentID, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	writeJSON(w, http.StatusOK, settled)
}

func (s *Server) handleGetWorkItemState(w http.ResponseWriter, r *http.Request) {
	if s.mode != ModeStandard {
		writeJSONError(w, http.StatusNotFound, "not_found")
		return
	}
	key := r.PathValue("key")
	if !isValidWorkItemKey(key) {
		writeJSONError(w, http.StatusBadRequest, "invalid_work_item_key")
		return
	}
	state, err := s.store.GetWorkItemState(r.Context(), key)
	switch {
	case errors.Is(err, store.ErrInvalidInput):
		writeJSONError(w, http.StatusBadRequest, "invalid_work_item_key")
		return
	case errors.Is(err, store.ErrNotFound):
		writeJSONError(w, http.StatusNotFound, "work_item_not_found")
		return
	case err != nil:
		s.logger.Error("get work item state failed", "work_item_key", key, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	writeJSON(w, http.StatusOK, state)
}

func isValidWorkItemKey(k string) bool {
	if strings.TrimSpace(k) == "" || len(k) > maxWorkItemKeyLen {
		return false
	}
	if strings.Contains(k, "..") {
		return false
	}
	return !strings.ContainsAny(k, "\\\x00\r\n")
}
