package server

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/s3"
)

// experimentLogName is the only object of an experiment that can grow.
const experimentLogName = "log.jsonl"

// The worker escapes the complete object name as one URL segment. Only
// controller-owned trial files can name a directory inside the ledger.
var trialObject = regexp.MustCompile(`^trials/trial-[1-9][0-9]*/(patch\.diff|trace\.json)$`)

// experimentKey gives the S3 key of an object of an experiment, or "". These
// routes are internal: no actor can read or write the ledger (OPT-4).
func experimentKey(r *http.Request) string {
	id, name := r.PathValue("exp_id"), r.PathValue("name")
	key := "experiments/" + id + "/" + name
	if strings.Contains(id, "/") || (strings.Contains(name, "/") && !trialObject.MatchString(name)) || validateRelativePath(key) != nil {
		return ""
	}
	return key
}

// handleGetExperimentObject reads one object of an experiment.
func (s *Server) handleGetExperimentObject(w http.ResponseWriter, r *http.Request) {
	key := experimentKey(r)
	if key == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid_experiment_object")
		return
	}
	body, err := s.objects.Get(r.Context(), key)
	switch {
	case errors.Is(err, s3.ErrNotFound):
		writeJSONError(w, http.StatusNotFound, "object_not_found")
		return
	case err != nil:
		s.logger.Error("get experiment object failed", "key", key, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(body)
}

// handlePutExperimentObject writes one object of an experiment. An object never
// changes, and log.jsonl can only grow: a new body must start with the stored
// one. The same body is a replay.
func (s *Server) handlePutExperimentObject(w http.ResponseWriter, r *http.Request) {
	key := experimentKey(r)
	if key == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid_experiment_object")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, s.maxBlobBytes+1))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "read_body_failed")
		return
	}
	if int64(len(body)) > s.maxBlobBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "object_too_large")
		return
	}

	// One replica serves the API, so this lock makes the check and the write one step.
	s.experimentMu.Lock()
	defer s.experimentMu.Unlock()
	old, err := s.objects.Get(r.Context(), key)
	status := http.StatusOK
	switch {
	case errors.Is(err, s3.ErrNotFound):
		status = http.StatusCreated
	case err != nil:
		s.logger.Error("read experiment object failed", "key", key, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	case bytes.Equal(old, body):
		writeJSON(w, http.StatusOK, map[string]int{"size": len(body)})
		return
	case r.PathValue("name") != experimentLogName || !bytes.HasPrefix(body, old):
		writeJSONError(w, http.StatusConflict, "experiment_object_conflict")
		return
	}
	if err := s.objects.Put(r.Context(), key, body, "application/octet-stream"); err != nil {
		s.logger.Error("put experiment object failed", "key", key, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	writeJSON(w, status, map[string]int{"size": len(body)})
}

// The replay holdout and other private prefixes never name an experiment.
var storyboardExperimentID = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[1-9][0-9]*-[a-f0-9]+$`)

func (s *Server) handleListExperiments(w http.ResponseWriter, r *http.Request) {
	const prefix = "experiments/"
	keys, err := s.objects.List(r.Context(), prefix)
	if err != nil {
		s.logger.Error("list experiments failed", "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	ids := []string{}
	seen := map[string]bool{}
	for _, key := range keys {
		rest, valid := strings.CutPrefix(key, prefix)
		id, _, nested := strings.Cut(rest, "/")
		if valid && nested && !seen[id] && storyboardExperimentID.MatchString(id) {
			ids = append(ids, id)
			seen[id] = true
		}
	}
	slices.Sort(ids)
	writeJSON(w, http.StatusOK, map[string][]string{"experiments": ids})
}

func (s *Server) handleStoryboardExperiment(w http.ResponseWriter, r *http.Request) {
	if storyboardExperimentID.MatchString(r.PathValue("exp_id")) {
		switch r.PathValue("name") {
		case "contract.yaml", experimentLogName, "outcome.json":
			s.handleGetExperimentObject(w, r)
			return
		}
	}
	writeJSONError(w, http.StatusBadRequest, "invalid_experiment_object")
}
