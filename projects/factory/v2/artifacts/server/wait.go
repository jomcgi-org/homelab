package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/store"
	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/wake"
)

const (
	defaultWait = 15 * time.Second
	// maxWait is shorter than the 30 s that a worker gives a request, and than
	// the heartbeat timeout of the activity that waits.
	maxWait = 25 * time.Second
)

var errInvalidWait = errors.New("invalid wait")

// waitTime reads the timeout parameter of a wait, a Go duration such as 15s.
func waitTime(r *http.Request) (time.Duration, error) {
	raw := r.URL.Query().Get("timeout")
	if raw == "" {
		return defaultWait, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 0 {
		return 0, errInvalidWait
	}
	return min(d, maxWait), nil
}

// StopWaits ends each running and later wait with the state of that moment. Call
// it when the process stops.
func (s *Server) StopWaits() { s.stopWaits() }

// wait calls check until it reports an end, after each wake of topic. It holds no
// database connection between two checks. After timeout, or when the process
// stops, it calls check one last time: a wake can get lost. check reports whether
// the wait ends, and gets last = true when it must write its answer.
func (s *Server) wait(r *http.Request, topic string, timeout time.Duration, check func(last bool) (done bool)) {
	// Subscribe comes before the first check, so no change falls between them.
	woken, unsubscribe := s.store.Wakes.Subscribe(topic)
	defer unsubscribe()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	last := timeout == 0
	for !check(last) && !last {
		select {
		case <-woken:
		case <-timer.C:
			last = true
		case <-s.stopping:
			last = true
		case <-r.Context().Done():
			return
		}
	}
}

// settled reports whether a wait for request has its answer: a commit, the wake
// that carried the request, or a grant that can no longer get one.
func (g grantStatusResponse) settled(request int) bool {
	if g.Committed || g.Grant.State == "committed" || g.Grant.State == "revoked" || g.Grant.State == "expired" {
		return true
	}
	blobs := make([]wake.Blob, len(g.Blobs))
	for i, b := range g.Blobs {
		blobs[i] = wake.Blob{Name: b.Name, SHA256: b.SHA256}
	}
	_, _, ok := wake.Answer(blobs, residentGrant(g.Grant), request)
	return ok
}

// handleWaitGrant is GET /internal/v1/grants/{turn_id} that answers when the turn
// is settled, or after the timeout parameter with the state of that moment. The
// request parameter is the number of a request to a resident actor, from 1.
func (s *Server) handleWaitGrant(w http.ResponseWriter, r *http.Request) {
	timeout, err := waitTime(r)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_timeout")
		return
	}
	request := 0
	if raw := r.URL.Query().Get("request"); raw != "" {
		if request, err = strconv.Atoi(raw); err != nil || request < 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid_request_number")
			return
		}
	}
	s.wait(r, wake.TurnTopic(r.PathValue("turn_id")), timeout, func(last bool) bool {
		resp, ok := s.readGrantStatus(w, r)
		if !ok {
			return true
		}
		if last || resp.settled(request) {
			writeJSON(w, http.StatusOK, resp)
			return true
		}
		return false
	})
}

// requestWaitResponse is the number of the last complete request on a grant.
type requestWaitResponse struct {
	Request int `json:"request"`
}

// handleActorWaitRequest is GET /v1/requests/wait. A resident actor calls it in
// the grace window of its park. It answers when the grant has a request after the
// after parameter, or after the timeout parameter with the last request of that
// moment. It checks the actor again after each wake, so a revoke of the grant ends
// the wait with a refusal. The actor sees its own grant only.
func (s *Server) handleActorWaitRequest(w http.ResponseWriter, r *http.Request) {
	timeout, err := waitTime(r)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_timeout")
		return
	}
	after, err := strconv.Atoi(r.URL.Query().Get("after"))
	if err != nil || after < 1 {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_number")
		return
	}
	_, grant, ok := s.authenticateActor(w, r, false)
	if !ok {
		return
	}
	turnID := grant.TurnID
	s.wait(r, wake.TurnTopic(turnID), timeout, func(last bool) bool {
		_, grant, ok := s.authenticateActor(w, r, false)
		if !ok {
			return true
		}
		names := make([]string, len(grant.InputKeys))
		for i, in := range grant.InputKeys {
			names[i] = in.Name
		}
		if newest := wake.NewestRequest(names); last || newest > after || grant.TurnID != turnID {
			writeJSON(w, http.StatusOK, requestWaitResponse{Request: newest})
			return true
		}
		return false
	})
}

// handleReviewAdmissionWait is the acquire endpoint that answers when the caller
// has the slot, or after the timeout parameter with its place in the queue.
func (s *Server) handleReviewAdmissionWait(w http.ResponseWriter, r *http.Request) {
	req, ok := s.readAcquireRequest(w, r)
	if !ok {
		return
	}
	timeout, err := waitTime(r)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_timeout")
		return
	}
	s.wait(r, wake.ReviewTopic(req.PoolKey), timeout, func(last bool) bool {
		resp, ok := s.acquireReviewSlot(w, r, req)
		if !ok {
			return true
		}
		if last || resp.Admitted {
			writeJSON(w, http.StatusOK, resp)
			return true
		}
		return false
	})
}

// residentGrant reports whether the grant asks for a resident actor.
func residentGrant(g store.Grant) bool {
	var spec TurnAssignmentSpec
	return json.Unmarshal(g.Assignment, &spec) == nil && wake.Resident(spec.Env)
}
