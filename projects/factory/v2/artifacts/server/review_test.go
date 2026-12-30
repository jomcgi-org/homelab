package server

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/store"
)

func TestReviewAdmissionHTTPFlowAndStarvation(t *testing.T) {
	h := newHarness(t, ModeStandard, "", nil)

	// Unauthenticated and unauthorized callers are rejected.
	acqBody := []byte(`{
		"admission_id": "adm-http-1",
		"pool_key": "homelab",
		"repo_key": "jomcgi-org/homelab",
		"pr_number": 10,
		"head_sha": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"kind": "post_push",
		"priority_tier": 0,
		"starve_after_seconds": 900,
		"workflow_id": "pr-review/jomcgi-org/homelab/10",
		"max_concurrency": 1,
		"lease_seconds": 300
	}`)
	if rec := h.do(t, http.MethodPost, "/internal/v1/review/admission/acquire", "", acqBody, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated acquire = %d, want 401", rec.Code)
	}
	if rec := h.do(t, http.MethodPost, "/internal/v1/review/admission/acquire", "unknown-tok", acqBody, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("unauthorized acquire = %d, want 403", rec.Code)
	}

	// 1. Acquire slot 1 (admitted).
	rec := h.do(t, http.MethodPost, "/internal/v1/review/admission/acquire", "runner-tok", acqBody, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("acquire 1 status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	var resp1 acquireReviewSlotResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp1); err != nil {
		t.Fatal(err)
	}
	if !resp1.Admitted || resp1.QueuePosition != 0 || resp1.Admission.State != store.ReviewStateAdmitted {
		t.Fatalf("acquire 1 resp = %+v, want admitted", resp1)
	}

	// 2. Enqueue a pre-push (tier 0) and a lower-priority post-push (tier 2) while slot 1 is busy.
	preBody := []byte(`{
		"admission_id": "adm-http-pre",
		"pool_key": "homelab",
		"repo_key": "jomcgi-org/homelab",
		"pr_number": 0,
		"head_sha": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		"kind": "pre_push",
		"priority_tier": 0,
		"starve_after_seconds": 900,
		"workflow_id": "wi/homelab/HOME/1",
		"max_concurrency": 1,
		"lease_seconds": 300
	}`)
	postBody := []byte(`{
		"admission_id": "adm-http-post",
		"pool_key": "homelab",
		"repo_key": "jomcgi-org/homelab",
		"pr_number": 11,
		"head_sha": "cccccccccccccccccccccccccccccccccccccccc",
		"kind": "post_push",
		"priority_tier": 2,
		"starve_after_seconds": 900,
		"workflow_id": "pr-review/jomcgi-org/homelab/11",
		"max_concurrency": 1,
		"lease_seconds": 300
	}`)
	rec = h.do(t, http.MethodPost, "/internal/v1/review/admission/acquire", "runner-tok", preBody, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("enqueue pre status = %d body=%s", rec.Code, rec.Body.String())
	}
	var preResp acquireReviewSlotResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &preResp)
	if preResp.Admitted || preResp.QueuePosition != 1 {
		t.Fatalf("pre enqueue = %+v, want queued at pos 1", preResp)
	}

	rec = h.do(t, http.MethodPost, "/internal/v1/review/admission/acquire", "runner-tok", postBody, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("enqueue post status = %d body=%s", rec.Code, rec.Body.String())
	}
	var postResp acquireReviewSlotResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &postResp)
	if postResp.Admitted || postResp.QueuePosition != 2 {
		t.Fatalf("post enqueue = %+v, want queued at pos 2", postResp)
	}

	// Age both entries past starve_after_seconds and release slot 1.
	if _, err := h.roleDB.ExecContext(context.Background(), `
		UPDATE factory_v2.review_admission
		SET enqueued_at = now() - interval '20 minutes'
		WHERE admission_id IN ('adm-http-pre', 'adm-http-post')
	`); err != nil {
		t.Fatal(err)
	}
	if rec := h.do(t, http.MethodPost, "/internal/v1/review/admission/adm-http-1/release", "runner-tok", nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("release 1 status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	// Re-acquiring released admission returns 409 Conflict.
	if rec := h.do(t, http.MethodPost, "/internal/v1/review/admission/acquire", "runner-tok", acqBody, nil); rec.Code != http.StatusConflict {
		t.Fatalf("re-acquire released status = %d, want 409", rec.Code)
	}

	// Starved post_push strictly preempts pre_push even when pre_push polls first.
	rec = h.do(t, http.MethodPost, "/internal/v1/review/admission/acquire", "runner-tok", preBody, nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &preResp)
	if preResp.Admitted || preResp.QueuePosition != 2 {
		t.Fatalf("pre-push after starvation = %+v, want not admitted at pos 2", preResp)
	}
	rec = h.do(t, http.MethodPost, "/internal/v1/review/admission/acquire", "runner-tok", postBody, nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &postResp)
	if !postResp.Admitted || postResp.QueuePosition != 0 {
		t.Fatalf("starved post-push = %+v, want admitted", postResp)
	}

	// Cancel the waiting pre-push slot (idempotent).
	if rec := h.do(t, http.MethodPost, "/internal/v1/review/admission/adm-http-pre/cancel", "runner-tok", nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("cancel pre status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	if rec := h.do(t, http.MethodPost, "/internal/v1/review/admission/acquire", "runner-tok", preBody, nil); rec.Code != http.StatusConflict {
		t.Fatalf("re-acquire cancelled status = %d, want 409", rec.Code)
	}
}

func TestReviewCandidateAndShadowDiffsHTTPAndMetrics(t *testing.T) {
	h := newHarness(t, ModeStandard, "", nil)

	// 1. candidate_review_v1 PUT and GET round-trip.
	candBody := []byte(`{
		"repo_key": "jomcgi-org/homelab",
		"author_app": "jomcgi-factory[bot]",
		"branch": "feat/review-v2",
		"commit_sha": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"tree_sha": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		"merge_base": "cccccccccccccccccccccccccccccccccccccccc",
		"rules_digest": "rules-sha-1",
		"turn_id": "turn-cand-1",
		"findings_blob_key": "turns/turn-cand-1/findings.json",
		"findings_sha256": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"coverage_complete": true,
		"unresolved_hold": false,
		"ttl_seconds": 3600
	}`)
	rec := h.do(t, http.MethodPut, "/internal/v1/review/candidates/basis-abc-123", "runner-tok", candBody, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("put candidate status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	rec = h.do(t, http.MethodGet, "/internal/v1/review/candidates/basis-abc-123", "runner-tok", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get candidate status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	var cand store.ReviewCandidate
	if err := json.Unmarshal(rec.Body.Bytes(), &cand); err != nil {
		t.Fatal(err)
	}
	if cand.BasisHash != "basis-abc-123" || !cand.CoverageComplete || cand.TurnID != "turn-cand-1" {
		t.Fatalf("unexpected candidate = %+v", cand)
	}

	// Expired candidate returns 404.
	expiredBody, _ := json.Marshal(map[string]any{
		"repo_key":          "jomcgi-org/homelab",
		"author_app":        "jomcgi-factory[bot]",
		"branch":            "feat/expired",
		"commit_sha":        "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"tree_sha":          "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		"merge_base":        "cccccccccccccccccccccccccccccccccccccccc",
		"rules_digest":      "rules-sha-1",
		"turn_id":           "turn-cand-2",
		"findings_blob_key": "turns/turn-cand-2/findings.json",
		"findings_sha256":   "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"expires_at":        time.Now().UTC().Add(-time.Minute),
	})
	if rec := h.do(t, http.MethodPut, "/internal/v1/review/candidates/basis-expired", "runner-tok", expiredBody, nil); rec.Code != http.StatusOK {
		t.Fatalf("put expired candidate status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := h.do(t, http.MethodGet, "/internal/v1/review/candidates/basis-expired", "runner-tok", nil, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("get expired candidate status = %d, want 404", rec.Code)
	}

	// 2. Shadow diffs persistence, listing, and Prometheus counter increments.
	diffMatch := []byte(`{
		"repo_key": "jomcgi-org/homelab",
		"pr_number": 500,
		"head_sha": "1111111111111111111111111111111111111111",
		"v2_verdict": "pass",
		"v2_round_class": "initial",
		"v2_findings_count": 0,
		"v2_blocking_count": 0,
		"v2_gates_json": ["ci"],
		"v1_verdict": "pass",
		"v1_findings_count": 0,
		"v1_gates_json": ["ci"],
		"parity_ok": true,
		"diff_summary": "match"
	}`)
	diffMismatch := []byte(`{
		"repo_key": "jomcgi-org/homelab",
		"pr_number": 501,
		"head_sha": "2222222222222222222222222222222222222222",
		"v2_verdict": "changes_requested",
		"v2_round_class": "re_review",
		"v2_findings_count": 1,
		"v2_blocking_count": 1,
		"v2_gates_json": ["ci"],
		"v2_merge_group": true,
		"v1_verdict": "pass",
		"v1_findings_count": 0,
		"v1_gates_json": ["ci"],
		"parity_ok": false,
		"diff_summary": "verdict diverged"
	}`)
	if rec := h.do(t, http.MethodPost, "/internal/v1/review/shadow-diffs", "runner-tok", diffMatch, nil); rec.Code != http.StatusCreated {
		t.Fatalf("record match diff status = %d body=%s, want 201", rec.Code, rec.Body.String())
	}
	if rec := h.do(t, http.MethodPost, "/internal/v1/review/shadow-diffs", "runner-tok", diffMismatch, nil); rec.Code != http.StatusCreated {
		t.Fatalf("record mismatch diff status = %d body=%s, want 201", rec.Code, rec.Body.String())
	}

	rec = h.do(t, http.MethodGet, "/internal/v1/review/shadow-diffs?repo_key=jomcgi-org/homelab&limit=10", "runner-tok", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list shadow diffs status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	var listed listReviewShadowDiffsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Diffs) != 2 || listed.Diffs[0].PRNumber != 501 || listed.Diffs[1].PRNumber != 500 {
		t.Fatalf("listed diffs = %+v, want [501, 500]", listed.Diffs)
	}

	// Verify factory_v2_review_shadow_diffs_total{parity="match|mismatch"} counters.
	mfs, err := h.reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]float64{}
	for _, mf := range mfs {
		if mf.GetName() == "factory_v2_review_shadow_diffs_total" {
			for _, m := range mf.GetMetric() {
				for _, lp := range m.GetLabel() {
					if lp.GetName() == "parity" {
						counts[lp.GetValue()] = m.GetCounter().GetValue()
					}
				}
			}
		}
	}
	if counts["match"] != 1 || counts["mismatch"] != 1 {
		t.Fatalf("factory_v2_review_shadow_diffs_total = %v, want match=1 mismatch=1", counts)
	}
}

func TestIntsecModeRejectsAllReviewEndpoints(t *testing.T) {
	h := newHarness(t, ModeIntsec, "", nil)

	cases := []struct {
		method string
		path   string
		body   []byte
	}{
		{http.MethodPost, "/internal/v1/review/admission/acquire", []byte(`{}`)},
		{http.MethodPost, "/internal/v1/review/admission/wait", []byte(`{}`)},
		{http.MethodPost, "/internal/v1/review/admission/adm-1/release", nil},
		{http.MethodPost, "/internal/v1/review/admission/adm-1/cancel", nil},
		{http.MethodPut, "/internal/v1/review/candidates/basis-1", []byte(`{}`)},
		{http.MethodGet, "/internal/v1/review/candidates/basis-1", nil},
		{http.MethodPost, "/internal/v1/review/shadow-diffs", []byte(`{}`)},
		{http.MethodGet, "/internal/v1/review/shadow-diffs", nil},
	}
	for _, tc := range cases {
		rec := h.do(t, tc.method, tc.path, "runner-tok", tc.body, nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("intsec %s %s status = %d body=%s, want 404", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}
