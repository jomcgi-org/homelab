package server

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/store"
)

func TestWorkItemGenerationAndIntentHTTPFlow(t *testing.T) {
	h := newHarness(t, ModeStandard, "", nil)

	const key = "wi-homelab-HOME-2200"

	// Unauthenticated and unauthorized requests are rejected.
	if rec := h.do(t, http.MethodPost, "/internal/v1/work-items/"+key+"/stop", "", nil, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated stop = %d, want 401", rec.Code)
	}
	if rec := h.do(t, http.MethodPost, "/internal/v1/work-items/"+key+"/stop", "unknown-tok", nil, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("unauthorized stop = %d, want 403", rec.Code)
	}

	// Unknown work item returns 404.
	if rec := h.do(t, http.MethodGet, "/internal/v1/work-items/"+key, "runner-tok", nil, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("get unknown work item = %d, want 404", rec.Code)
	}

	// Reserve intent at stop_generation 0 -> 201 Created.
	reserveBody := []byte(`{
		"intent_id": "intent-push-2200",
		"expected_stop_generation": 0,
		"action_kind": "guarded_push",
		"payload_digest": "sha256:111222"
	}`)
	rec := h.do(t, http.MethodPost, "/internal/v1/work-items/"+key+"/intents/reserve", "runner-tok", reserveBody, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("reserve intent = %d body=%s, want 201", rec.Code, rec.Body.String())
	}
	var reserved store.ExternalWriteIntent
	if err := json.Unmarshal(rec.Body.Bytes(), &reserved); err != nil {
		t.Fatal(err)
	}
	if reserved.IntentID != "intent-push-2200" || reserved.Status != store.IntentStatusReserved || reserved.StopGeneration != 0 {
		t.Fatalf("unexpected reserved intent: %+v", reserved)
	}

	// Idempotent retry returns 200 OK.
	rec = h.do(t, http.MethodPost, "/internal/v1/work-items/"+key+"/intents/reserve", "runner-tok", reserveBody, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("idempotent reserve = %d body=%s, want 200", rec.Code, rec.Body.String())
	}

	// Settle intent to settled -> 200 OK.
	settleBody := []byte(`{"status":"settled","external_id":"pr#444"}`)
	rec = h.do(t, http.MethodPost, "/internal/v1/work-items/"+key+"/intents/intent-push-2200/settle", "runner-tok", settleBody, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("settle intent = %d body=%s, want 200", rec.Code, rec.Body.String())
	}

	// Stop work item -> increments stop_generation to 1.
	rec = h.do(t, http.MethodPost, "/internal/v1/work-items/"+key+"/stop", "runner-tok", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("stop work item = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	var gen store.WorkItemGeneration
	if err := json.Unmarshal(rec.Body.Bytes(), &gen); err != nil {
		t.Fatal(err)
	}
	if gen.StopGeneration != 1 || gen.State != store.WorkItemStateStopped {
		t.Fatalf("unexpected stop generation: %+v", gen)
	}

	// Reserving another intent under stale generation 0 returns 409 stale_generation.
	staleBody := []byte(`{
		"intent_id": "intent-pr-stale",
		"expected_stop_generation": 0,
		"action_kind": "create_pr",
		"payload_digest": "sha256:333444"
	}`)
	rec = h.do(t, http.MethodPost, "/internal/v1/work-items/"+key+"/intents/reserve", "runner-tok", staleBody, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale reserve = %d body=%s, want 409", rec.Code, rec.Body.String())
	}
	var errResp map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
		t.Fatal(err)
	}
	if errResp["factory_error"] != "stale_generation" {
		t.Fatalf("stale reserve error = %q, want stale_generation", errResp["factory_error"])
	}

	// Compensate settled intent -> 200 OK.
	compBody := []byte(`{"status":"compensated","external_id":"pr#444"}`)
	rec = h.do(t, http.MethodPost, "/internal/v1/work-items/"+key+"/intents/intent-push-2200/settle", "runner-tok", compBody, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("compensate intent = %d body=%s, want 200", rec.Code, rec.Body.String())
	}

	// GET returns generation and intents.
	rec = h.do(t, http.MethodGet, "/internal/v1/work-items/"+key, "runner-tok", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get work item = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	var state store.WorkItemState
	if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	if state.Generation.StopGeneration != 1 || len(state.Intents) != 1 || state.Intents[0].Status != store.IntentStatusCompensated {
		t.Fatalf("unexpected GET state: %+v", state)
	}
}

func TestWorkItemEndpointsDisabledInIntsecMode(t *testing.T) {
	h := newHarness(t, ModeIntsec, "", nil)
	const key = "wi-homelab-HOME-2201"
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/internal/v1/work-items/" + key + "/stop"},
		{http.MethodPost, "/internal/v1/work-items/" + key + "/intents/reserve"},
		{http.MethodPost, "/internal/v1/work-items/" + key + "/intents/i1/settle"},
		{http.MethodGet, "/internal/v1/work-items/" + key},
	} {
		rec := h.do(t, tc.method, tc.path, "runner-tok", nil, nil)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s %s in intsec mode = %d, want 404", tc.method, tc.path, rec.Code)
		}
	}
}
