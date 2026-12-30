package activities_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/payloadguard"
)

func TestReviewAdmissionPollingAndReleaseCancel(t *testing.T) {
	var acquireCalls atomic.Int32
	var releasedID, cancelledID string
	var lastReq map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/review/admission/acquire":
			_ = json.NewDecoder(r.Body).Decode(&lastReq)
			n := acquireCalls.Add(1)
			if n < 2 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"admitted":     false,
					"admission_id": lastReq["admission_id"],
					"state":        "queued",
					"position":     2,
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"admitted":         true,
				"admission_id":     lastReq["admission_id"],
				"state":            "admitted",
				"lease_expires_at": "2026-12-14T05:00:00Z",
				"starved":          true,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/review/admission/adm-1/release":
			releasedID = "adm-1"
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/review/admission/adm-2/cancel":
			cancelledID = "adm-2"
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	acts := &activities.RunnerActivities{
		ArtifactsURL: srv.URL,
		HTTPClient:   srv.Client(),
	}

	in := activities.AcquireReviewSlotInput{
		AdmissionID:        "adm-1",
		PoolKey:            "reviewer-v2-systrap",
		RepoKey:            "jomcgi-org/homelab",
		PRNumber:           9001,
		HeadSHA:            "sha-111",
		Kind:               "post_push",
		PriorityTier:       1,
		StarveAfterSeconds: 600,
		MaxConcurrency:     2,
		LeaseSeconds:       900,
		WorkflowID:         "pr-review/jomcgi-org/homelab/9001",
		PollInterval:       5 * time.Millisecond,
	}
	if err := payloadguard.ValidateValues(nil, in); err != nil {
		t.Fatalf("AcquireReviewSlotInput failed payloadguard: %v", err)
	}

	res, err := acts.AcquireReviewSlot(context.Background(), in)
	if err != nil {
		t.Fatalf("AcquireReviewSlot: %v", err)
	}
	if !res.Admitted || res.State != "admitted" || !res.Starved {
		t.Fatalf("unexpected AcquireReviewSlotResult: %+v", res)
	}
	if acquireCalls.Load() != 2 {
		t.Fatalf("expected 2 acquire polls, got %d", acquireCalls.Load())
	}
	if err := payloadguard.ValidateValues(nil, res); err != nil {
		t.Fatalf("AcquireReviewSlotResult failed payloadguard: %v", err)
	}

	if err := acts.ReleaseReviewSlot(context.Background(), activities.ReleaseReviewSlotInput{
		AdmissionID: "adm-1",
		Reason:      "completed",
	}); err != nil {
		t.Fatalf("ReleaseReviewSlot: %v", err)
	}
	if releasedID != "adm-1" {
		t.Fatalf("expected release for adm-1, got %q", releasedID)
	}

	if err := acts.CancelReviewSlot(context.Background(), activities.CancelReviewSlotInput{
		AdmissionID: "adm-2",
		Reason:      "superseded",
	}); err != nil {
		t.Fatalf("CancelReviewSlot: %v", err)
	}
	if cancelledID != "adm-2" {
		t.Fatalf("expected cancel for adm-2, got %q", cancelledID)
	}
}

func TestAcquireReviewSlotStopsImmediatelyOnCancel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"admitted":     false,
			"admission_id": "adm-cancel",
			"state":        "queued",
			"position":     5,
		})
	}))
	defer srv.Close()

	acts := &activities.RunnerActivities{
		ArtifactsURL: srv.URL,
		HTTPClient:   srv.Client(),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	_, err := acts.AcquireReviewSlot(ctx, activities.AcquireReviewSlotInput{
		AdmissionID:  "adm-cancel",
		PoolKey:      "reviewer-v2-systrap",
		RepoKey:      "jomcgi-org/homelab",
		PRNumber:     42,
		HeadSHA:      "sha-old",
		PollInterval: 500 * time.Millisecond,
	})
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation error, got %v", err)
	}
}

func TestCandidateAndShadowDiffActivities(t *testing.T) {
	var savedCand activities.SaveReviewCandidateInput
	var gotShadow activities.RecordShadowDiffInput

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/internal/v1/review/candidates/missing-hash":
			http.NotFound(w, r)
		case r.Method == http.MethodPut && r.URL.Path == "/internal/v1/review/candidates/hash-abc":
			_ = json.NewDecoder(r.Body).Decode(&savedCand)
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/internal/v1/review/candidates/hash-abc":
			_ = json.NewEncoder(w).Encode(activities.ReviewCandidateSummary{
				BasisHash:        "hash-abc",
				CandidateID:      "cand-1",
				Repository:       "jomcgi-org/homelab",
				CommitSHA:        "sha-123",
				TreeSHA:          "tree-123",
				CoverageComplete: true,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/review/shadow-diffs":
			_ = json.NewDecoder(r.Body).Decode(&gotShadow)
			_ = json.NewEncoder(w).Encode(activities.RecordShadowDiffResult{DiffID: "sdiff-99"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	acts := &activities.RunnerActivities{
		ArtifactsURL: srv.URL,
		HTTPClient:   srv.Client(),
	}
	ctx := context.Background()

	miss, err := acts.FetchReviewCandidate(ctx, activities.FetchReviewCandidateInput{BasisHash: "missing-hash"})
	if err != nil || miss.Found {
		t.Fatalf("FetchReviewCandidate miss = (%+v, %v)", miss, err)
	}

	saveIn := activities.SaveReviewCandidateInput{
		BasisHash:        "hash-abc",
		CandidateID:      "cand-1",
		Repository:       "jomcgi-org/homelab",
		AuthorApp:        "jomcgi-factory[bot]",
		Branch:           "feat/x",
		CommitSHA:        "sha-123",
		TreeSHA:          "tree-123",
		MergeBase:        "base-123",
		RulesDigest:      "rules-1",
		InvariantDigest:  "inv-1",
		CoverageComplete: true,
	}
	if err := payloadguard.ValidateValues(nil, saveIn); err != nil {
		t.Fatalf("SaveReviewCandidateInput failed payloadguard: %v", err)
	}
	if err := acts.SaveReviewCandidate(ctx, saveIn); err != nil {
		t.Fatalf("SaveReviewCandidate: %v", err)
	}
	if savedCand.CandidateID != "cand-1" {
		t.Fatalf("saved candidate = %+v", savedCand)
	}

	hit, err := acts.FetchReviewCandidate(ctx, activities.FetchReviewCandidateInput{BasisHash: "hash-abc"})
	if err != nil || !hit.Found || hit.CandidateID != "cand-1" || !hit.CoverageComplete {
		t.Fatalf("FetchReviewCandidate hit = (%+v, %v)", hit, err)
	}

	shadowIn := activities.RecordShadowDiffInput{
		Repository:   "jomcgi-org/homelab",
		PRNumber:     9001,
		HeadSHA:      "sha-123",
		V1Verdict:    "approved",
		V2Verdict:    "approved",
		V1Conclusion: "success",
		V2Conclusion: "success",
		ParityMatch:  true,
	}
	if err := payloadguard.ValidateValues(nil, shadowIn); err != nil {
		t.Fatalf("RecordShadowDiffInput failed payloadguard: %v", err)
	}
	shadowRes, err := acts.RecordShadowDiff(ctx, shadowIn)
	if err != nil || shadowRes.DiffID != "sdiff-99" {
		t.Fatalf("RecordShadowDiff = (%+v, %v)", shadowRes, err)
	}
	if gotShadow.PRNumber != 9001 || !gotShadow.ParityMatch {
		t.Fatalf("unexpected shadow payload: %+v", gotShadow)
	}
}
