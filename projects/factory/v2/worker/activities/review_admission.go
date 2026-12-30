package activities

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
)

const defaultAdmissionPollInterval = 2 * time.Second

// AcquireReviewSlotInput requests a shared transactional review admission slot
// from factory-artifacts (FACT-406, HOME-1728-1).
type AcquireReviewSlotInput struct {
	AdmissionID        string        `json:"admission_id"`
	PoolKey            string        `json:"pool_key"`
	RepoKey            string        `json:"repo_key"`
	PRNumber           int           `json:"pr_number"`
	HeadSHA            string        `json:"head_sha"`
	Kind               string        `json:"kind"`
	PriorityTier       int           `json:"priority_tier"`
	StarveAfterSeconds int           `json:"starve_after_seconds"`
	MaxConcurrency     int           `json:"max_concurrency"`
	LeaseSeconds       int           `json:"lease_seconds"`
	WorkflowID         string        `json:"workflow_id"`
	PollInterval       time.Duration `json:"poll_interval,omitempty"`
}

// AcquireReviewSlotResult is the compact admission receipt returned once the slot is granted.
type AcquireReviewSlotResult struct {
	Admitted       bool   `json:"admitted"`
	AdmissionID    string `json:"admission_id"`
	State          string `json:"state"`
	Position       int    `json:"position,omitempty"`
	LeaseExpiresAt string `json:"lease_expires_at,omitempty"`
	Starved        bool   `json:"starved,omitempty"`
}

// ReleaseReviewSlotInput releases a previously admitted review slot.
type ReleaseReviewSlotInput struct {
	AdmissionID string `json:"admission_id"`
	Reason      string `json:"reason,omitempty"`
}

// CancelReviewSlotInput cancels a queued or active review admission entry.
type CancelReviewSlotInput struct {
	AdmissionID string `json:"admission_id"`
	Reason      string `json:"reason,omitempty"`
}

// FetchReviewCandidateInput looks up a cached candidate_review_v1 record by basis_hash.
type FetchReviewCandidateInput struct {
	BasisHash string `json:"basis_hash"`
}

// ReviewCandidateSummary is the compact candidate_review_v1 metadata returned by factory-artifacts.
type ReviewCandidateSummary struct {
	Found            bool   `json:"found"`
	BasisHash        string `json:"basis_hash"`
	CandidateID      string `json:"candidate_id,omitempty"`
	Repository       string `json:"repository,omitempty"`
	AuthorApp        string `json:"author_app,omitempty"`
	Branch           string `json:"branch,omitempty"`
	CommitSHA        string `json:"commit_sha,omitempty"`
	TreeSHA          string `json:"tree_sha,omitempty"`
	MergeBase        string `json:"merge_base,omitempty"`
	RulesDigest      string `json:"rules_digest,omitempty"`
	InvariantDigest  string `json:"invariant_digest,omitempty"`
	CoverageComplete bool   `json:"coverage_complete,omitempty"`
	UnresolvedHold   bool   `json:"unresolved_hold,omitempty"`
	FindingsBlobKey  string `json:"findings_blob_key,omitempty"`
	FindingCount     int    `json:"finding_count,omitempty"`
	BlockingCount    int    `json:"blocking_count,omitempty"`
	CreatedAt        string `json:"created_at,omitempty"`
}

// SaveReviewCandidateInput persists a candidate_review_v1 record on factory-artifacts.
type SaveReviewCandidateInput struct {
	BasisHash        string `json:"basis_hash"`
	CandidateID      string `json:"candidate_id,omitempty"`
	Repository       string `json:"repository"`
	AuthorApp        string `json:"author_app"`
	Branch           string `json:"branch"`
	CommitSHA        string `json:"commit_sha"`
	TreeSHA          string `json:"tree_sha"`
	MergeBase        string `json:"merge_base"`
	RulesDigest      string `json:"rules_digest"`
	InvariantDigest  string `json:"invariant_digest"`
	CoverageComplete bool   `json:"coverage_complete"`
	UnresolvedHold   bool   `json:"unresolved_hold"`
	FindingsBlobKey  string `json:"findings_blob_key,omitempty"`
	FindingCount     int    `json:"finding_count,omitempty"`
	BlockingCount    int    `json:"blocking_count,omitempty"`
}

// RecordShadowDiffInput persists a compact shadow-mode comparison record on factory-artifacts.
// Field names avoid payloadguard forbidden keys (never "diff", "prompt", or "transcript").
type RecordShadowDiffInput struct {
	Repository      string         `json:"repository"`
	PRNumber        int            `json:"pr_number"`
	HeadSHA         string         `json:"head_sha"`
	BasisHash       string         `json:"basis_hash,omitempty"`
	V1Verdict       string         `json:"v1_verdict,omitempty"`
	V2Verdict       string         `json:"v2_verdict"`
	V1Conclusion    string         `json:"v1_conclusion,omitempty"`
	V2Conclusion    string         `json:"v2_conclusion"`
	ParityMatch     bool           `json:"parity_match"`
	MismatchFields  []string       `json:"mismatch_fields,omitempty"`
	V1BlockingCount int            `json:"v1_blocking_count,omitempty"`
	V2BlockingCount int            `json:"v2_blocking_count,omitempty"`
	Metadata        map[string]any `json:"metadata,omitempty"`
}

// RecordShadowDiffResult is the compact receipt returned by factory-artifacts.
type RecordShadowDiffResult struct {
	DiffID string `json:"diff_id"`
}

type acquireReviewSlotWireRequest struct {
	AdmissionID        string `json:"admission_id"`
	PoolKey            string `json:"pool_key"`
	RepoKey            string `json:"repo_key"`
	PRNumber           int    `json:"pr_number"`
	HeadSHA            string `json:"head_sha"`
	Kind               string `json:"kind"`
	PriorityTier       int    `json:"priority_tier"`
	StarveAfterSeconds int    `json:"starve_after_seconds"`
	MaxConcurrency     int    `json:"max_concurrency"`
	LeaseSeconds       int    `json:"lease_seconds"`
	WorkflowID         string `json:"workflow_id"`
}

// AcquireReviewSlot asks factory-artifacts for a slot, with Temporal heartbeats, until
// admitted or ctx is cancelled (e.g. head-race). POST /internal/v1/review/admission/wait
// answers at once when a slot is free for the caller, and eventWaiter paces the requests.
// Each request also ends the expired leases of the pool and keeps the place in its queue.
func (a *RunnerActivities) AcquireReviewSlot(ctx context.Context, in AcquireReviewSlotInput) (AcquireReviewSlotResult, error) {
	if strings.TrimSpace(in.AdmissionID) == "" || strings.TrimSpace(in.PoolKey) == "" || strings.TrimSpace(in.RepoKey) == "" || strings.TrimSpace(in.HeadSHA) == "" {
		return AcquireReviewSlotResult{}, errors.New("acquire review slot: admission_id, pool_key, repo_key, and head_sha are required")
	}
	kind := strings.TrimSpace(in.Kind)
	if kind == "" {
		kind = "post_push"
	}
	maxConc := in.MaxConcurrency
	if maxConc <= 0 {
		maxConc = 1
	}
	leaseSec := in.LeaseSeconds
	if leaseSec <= 0 {
		leaseSec = 900
	}
	wireReq := acquireReviewSlotWireRequest{
		AdmissionID:        in.AdmissionID,
		PoolKey:            in.PoolKey,
		RepoKey:            in.RepoKey,
		PRNumber:           in.PRNumber,
		HeadSHA:            in.HeadSHA,
		Kind:               kind,
		PriorityTier:       in.PriorityTier,
		StarveAfterSeconds: in.StarveAfterSeconds,
		MaxConcurrency:     maxConc,
		LeaseSeconds:       leaseSec,
		WorkflowID:         in.WorkflowID,
	}

	waiter := newEventWaiter(in.PollInterval, defaultAdmissionPollInterval)

	for {
		var resp AcquireReviewSlotResult
		err := waiter.next(ctx, func(ctx context.Context, wait bool) error {
			path := "/internal/v1/review/admission/acquire"
			if wait {
				path = "/internal/v1/review/admission/wait?timeout=" + eventWait.String()
			}
			return a.postArtifactsJSON(ctx, path, wireReq, &resp)
		})
		if err != nil {
			if ctx.Err() != nil {
				return AcquireReviewSlotResult{}, ctx.Err()
			}
			var appErr *temporal.ApplicationError
			if errors.As(err, &appErr) && appErr.NonRetryable() {
				return AcquireReviewSlotResult{}, err
			}
			if conflict.IsConflict(err) {
				return AcquireReviewSlotResult{}, err
			}
			return AcquireReviewSlotResult{}, err
		}
		if resp.AdmissionID == "" {
			resp.AdmissionID = in.AdmissionID
		}
		if resp.Admitted || strings.EqualFold(resp.State, "admitted") {
			resp.Admitted = true
			if resp.State == "" {
				resp.State = "admitted"
			}
			return resp, nil
		}
		if strings.EqualFold(resp.State, "cancelled") || strings.EqualFold(resp.State, "released") {
			return AcquireReviewSlotResult{}, temporal.NewNonRetryableApplicationError(
				fmt.Sprintf("review admission %s terminated in state %s", in.AdmissionID, resp.State),
				"AdmissionTerminated",
				nil,
			)
		}

		if activity.IsActivity(ctx) {
			activity.RecordHeartbeat(ctx, map[string]any{
				"admission_id": in.AdmissionID,
				"state":        resp.State,
				"position":     resp.Position,
			})
		}

		if err := waiter.pause(ctx); err != nil {
			return AcquireReviewSlotResult{}, err
		}
	}
}

// ReleaseReviewSlot calls POST /internal/v1/review/admission/{admission_id}/release.
func (a *RunnerActivities) ReleaseReviewSlot(ctx context.Context, in ReleaseReviewSlotInput) error {
	id := strings.TrimSpace(in.AdmissionID)
	if id == "" {
		return nil
	}
	path := "/internal/v1/review/admission/" + url.PathEscape(id) + "/release"
	return a.postArtifactsJSON(ctx, path, map[string]string{"reason": in.Reason}, nil)
}

// CancelReviewSlot calls POST /internal/v1/review/admission/{admission_id}/cancel.
func (a *RunnerActivities) CancelReviewSlot(ctx context.Context, in CancelReviewSlotInput) error {
	id := strings.TrimSpace(in.AdmissionID)
	if id == "" {
		return nil
	}
	path := "/internal/v1/review/admission/" + url.PathEscape(id) + "/cancel"
	return a.postArtifactsJSON(ctx, path, map[string]string{"reason": in.Reason}, nil)
}

// FetchReviewCandidate calls GET /internal/v1/review/candidates/{basis_hash} on factory-artifacts.
// HTTP 404 returns Found: false with nil error.
func (a *RunnerActivities) FetchReviewCandidate(ctx context.Context, in FetchReviewCandidateInput) (ReviewCandidateSummary, error) {
	hash := strings.TrimSpace(in.BasisHash)
	if hash == "" {
		return ReviewCandidateSummary{}, errors.New("fetch review candidate: basis_hash is required")
	}
	base := strings.TrimRight(strings.TrimSpace(a.ArtifactsURL), "/")
	if base == "" {
		return ReviewCandidateSummary{}, errors.New("factory-artifacts URL not configured")
	}
	path := "/internal/v1/review/candidates/" + url.PathEscape(hash)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return ReviewCandidateSummary{}, err
	}
	if err := a.attachBearer(req); err != nil {
		return ReviewCandidateSummary{}, err
	}
	resp, err := a.httpClient().Do(req)
	if err != nil {
		return ReviewCandidateSummary{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return ReviewCandidateSummary{Found: false, BasisHash: hash}, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ReviewCandidateSummary{}, conflict.WrapHTTPStatus(resp.StatusCode, "factory-artifacts", http.StatusText(resp.StatusCode))
	}
	var out ReviewCandidateSummary
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return ReviewCandidateSummary{}, fmt.Errorf("decode review candidate: %w", err)
	}
	out.Found = true
	if out.BasisHash == "" {
		out.BasisHash = hash
	}
	return out, nil
}

// SaveReviewCandidate calls PUT /internal/v1/review/candidates/{basis_hash} on factory-artifacts.
func (a *RunnerActivities) SaveReviewCandidate(ctx context.Context, in SaveReviewCandidateInput) error {
	hash := strings.TrimSpace(in.BasisHash)
	if hash == "" {
		return errors.New("save review candidate: basis_hash is required")
	}
	base := strings.TrimRight(strings.TrimSpace(a.ArtifactsURL), "/")
	if base == "" {
		return errors.New("factory-artifacts URL not configured")
	}
	encoded, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("marshal review candidate: %w", err)
	}
	path := "/internal/v1/review/candidates/" + url.PathEscape(hash)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, base+path, strings.NewReader(string(encoded)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := a.attachBearer(req); err != nil {
		return err
	}
	return a.doArtifactsJSON(req, nil)
}

// RecordShadowDiff calls POST /internal/v1/review/shadow-diffs on factory-artifacts.
func (a *RunnerActivities) RecordShadowDiff(ctx context.Context, in RecordShadowDiffInput) (RecordShadowDiffResult, error) {
	if strings.TrimSpace(in.Repository) == "" || in.PRNumber <= 0 || strings.TrimSpace(in.HeadSHA) == "" {
		return RecordShadowDiffResult{}, errors.New("record shadow diff: repository, pr_number, and head_sha are required")
	}
	var out RecordShadowDiffResult
	if err := a.postArtifactsJSON(ctx, "/internal/v1/review/shadow-diffs", in, &out); err != nil {
		return RecordShadowDiffResult{}, err
	}
	return out, nil
}
