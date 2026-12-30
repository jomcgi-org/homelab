// invariant: FACT-406
// invariant: HOME-1728-1

package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/wake"
)

const (
	ReviewKindPostPush = "post_push"
	ReviewKindPrePush  = "pre_push"

	ReviewStateQueued    = "queued"
	ReviewStateAdmitted  = "admitted"
	ReviewStateReleased  = "released"
	ReviewStateCancelled = "cancelled"

	DefaultReviewStarveAfterSeconds = 900
	DefaultReviewLeaseSeconds       = 600
	DefaultReviewMaxConcurrency     = 1
	reviewWaitSeconds               = 300
	DefaultShadowDiffLimit          = 50
	MaxShadowDiffLimit              = 500
)

// ReviewAdmission mirrors factory_v2.review_admission with the caller's
// 1-based queue position when still waiting (0 once admitted).
type ReviewAdmission struct {
	AdmissionID        string     `json:"admission_id"`
	PoolKey            string     `json:"pool_key"`
	RepoKey            string     `json:"repo_key"`
	PRNumber           int        `json:"pr_number"`
	HeadSHA            string     `json:"head_sha"`
	Kind               string     `json:"kind"`
	PriorityTier       int        `json:"priority_tier"`
	StarveAfterSeconds int        `json:"starve_after_seconds"`
	State              string     `json:"state"`
	WorkflowID         string     `json:"workflow_id"`
	EnqueuedAt         time.Time  `json:"enqueued_at"`
	AdmittedAt         *time.Time `json:"admitted_at,omitempty"`
	LeaseExpiresAt     *time.Time `json:"lease_expires_at,omitempty"`
	ReleasedAt         *time.Time `json:"released_at,omitempty"`
	QueuePosition      int        `json:"queue_position"`
}

// AcquireReviewSlotParams describes a review admission request or lease renewal.
type AcquireReviewSlotParams struct {
	AdmissionID        string
	PoolKey            string
	RepoKey            string
	PRNumber           int
	HeadSHA            string
	Kind               string
	PriorityTier       int
	StarveAfterSeconds int
	WorkflowID         string
	MaxConcurrency     int
	LeaseSeconds       int
}

// ReviewCandidate mirrors factory_v2.review_candidate (candidate_review_v1).
type ReviewCandidate struct {
	BasisHash        string    `json:"basis_hash"`
	RepoKey          string    `json:"repo_key"`
	AuthorApp        string    `json:"author_app"`
	Branch           string    `json:"branch"`
	CommitSHA        string    `json:"commit_sha"`
	TreeSHA          string    `json:"tree_sha"`
	MergeBase        string    `json:"merge_base"`
	RulesDigest      string    `json:"rules_digest"`
	TurnID           string    `json:"turn_id"`
	FindingsBlobKey  string    `json:"findings_blob_key"`
	FindingsSHA256   string    `json:"findings_sha256"`
	CoverageComplete bool      `json:"coverage_complete"`
	UnresolvedHold   bool      `json:"unresolved_hold"`
	CreatedAt        time.Time `json:"created_at"`
	ExpiresAt        time.Time `json:"expires_at"`
}

// ReviewShadowDiff mirrors factory_v2.review_shadow_diff.
type ReviewShadowDiff struct {
	DiffID          int64           `json:"diff_id"`
	RepoKey         string          `json:"repo_key"`
	PRNumber        int             `json:"pr_number"`
	HeadSHA         string          `json:"head_sha"`
	V2Verdict       string          `json:"v2_verdict"`
	V2RoundClass    string          `json:"v2_round_class"`
	V2FindingsCount int             `json:"v2_findings_count"`
	V2BlockingCount int             `json:"v2_blocking_count"`
	V2GatesJSON     json.RawMessage `json:"v2_gates_json"`
	V2MergeGroup    bool            `json:"v2_merge_group"`
	V1Verdict       string          `json:"v1_verdict"`
	V1FindingsCount int             `json:"v1_findings_count"`
	V1GatesJSON     json.RawMessage `json:"v1_gates_json"`
	ParityOK        bool            `json:"parity_ok"`
	DiffSummary     string          `json:"diff_summary"`
	CreatedAt       time.Time       `json:"created_at"`
}

const reviewAdmissionColumns = `
	admission_id, pool_key, repo_key, pr_number, head_sha, kind,
	priority_tier, starve_after_seconds, state, workflow_id,
	enqueued_at, admitted_at, lease_expires_at, released_at`

const reviewCandidateColumns = `
	basis_hash, repo_key, author_app, branch, commit_sha, tree_sha,
	merge_base, rules_digest, turn_id, findings_blob_key, findings_sha256,
	coverage_complete, unresolved_hold, created_at, expires_at`

const reviewShadowDiffColumns = `
	diff_id, repo_key, pr_number, head_sha,
	v2_verdict, v2_round_class, v2_findings_count, v2_blocking_count, v2_gates_json, v2_merge_group,
	v1_verdict, v1_findings_count, v1_gates_json,
	parity_ok, diff_summary, created_at`

func scanReviewAdmission(r rowScanner) (ReviewAdmission, error) {
	var a ReviewAdmission
	var admittedAt, leaseExpiresAt, releasedAt sql.NullTime
	err := r.Scan(
		&a.AdmissionID, &a.PoolKey, &a.RepoKey, &a.PRNumber, &a.HeadSHA, &a.Kind,
		&a.PriorityTier, &a.StarveAfterSeconds, &a.State, &a.WorkflowID,
		&a.EnqueuedAt, &admittedAt, &leaseExpiresAt, &releasedAt,
	)
	if err != nil {
		return ReviewAdmission{}, err
	}
	if admittedAt.Valid {
		t := admittedAt.Time
		a.AdmittedAt = &t
	}
	if leaseExpiresAt.Valid {
		t := leaseExpiresAt.Time
		a.LeaseExpiresAt = &t
	}
	if releasedAt.Valid {
		t := releasedAt.Time
		a.ReleasedAt = &t
	}
	return a, nil
}

func scanReviewCandidate(r rowScanner) (ReviewCandidate, error) {
	var c ReviewCandidate
	err := r.Scan(
		&c.BasisHash, &c.RepoKey, &c.AuthorApp, &c.Branch, &c.CommitSHA, &c.TreeSHA,
		&c.MergeBase, &c.RulesDigest, &c.TurnID, &c.FindingsBlobKey, &c.FindingsSHA256,
		&c.CoverageComplete, &c.UnresolvedHold, &c.CreatedAt, &c.ExpiresAt,
	)
	if err != nil {
		return ReviewCandidate{}, err
	}
	return c, nil
}

func scanReviewShadowDiff(r rowScanner) (ReviewShadowDiff, error) {
	var d ReviewShadowDiff
	var v2Gates, v1Gates []byte
	err := r.Scan(
		&d.DiffID, &d.RepoKey, &d.PRNumber, &d.HeadSHA,
		&d.V2Verdict, &d.V2RoundClass, &d.V2FindingsCount, &d.V2BlockingCount, &v2Gates, &d.V2MergeGroup,
		&d.V1Verdict, &d.V1FindingsCount, &v1Gates,
		&d.ParityOK, &d.DiffSummary, &d.CreatedAt,
	)
	if err != nil {
		return ReviewShadowDiff{}, err
	}
	d.V2GatesJSON = normalizeJSONArrayBytes(v2Gates)
	d.V1GatesJSON = normalizeJSONArrayBytes(v1Gates)
	return d, nil
}

func normalizeJSONArrayBytes(raw []byte) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.RawMessage(`[]`)
	}
	return append(json.RawMessage(nil), trimmed...)
}

// AcquireReviewSlot atomically enqueues or renews admissionID under a
// pool-scoped Postgres advisory lock, reaps expired leases, and enforces the
// concurrency cap, the FACT-406 order and HOME-1728-1 starvation preemption. A
// caller that stops asking for reviewWaitSeconds loses its place until it asks
// again.
func (s *Store) AcquireReviewSlot(ctx context.Context, p AcquireReviewSlotParams) (ReviewAdmission, bool, error) {
	if strings.TrimSpace(p.AdmissionID) == "" ||
		strings.TrimSpace(p.PoolKey) == "" ||
		strings.TrimSpace(p.RepoKey) == "" ||
		strings.TrimSpace(p.HeadSHA) == "" ||
		strings.TrimSpace(p.WorkflowID) == "" ||
		p.PRNumber < 0 ||
		p.StarveAfterSeconds < 0 ||
		p.MaxConcurrency < 0 ||
		p.LeaseSeconds < 0 {
		return ReviewAdmission{}, false, ErrInvalidInput
	}
	if p.Kind != ReviewKindPostPush && p.Kind != ReviewKindPrePush {
		return ReviewAdmission{}, false, ErrInvalidInput
	}
	if p.StarveAfterSeconds == 0 {
		p.StarveAfterSeconds = DefaultReviewStarveAfterSeconds
	}
	if p.MaxConcurrency == 0 {
		p.MaxConcurrency = DefaultReviewMaxConcurrency
	}
	if p.LeaseSeconds == 0 {
		p.LeaseSeconds = DefaultReviewLeaseSeconds
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return ReviewAdmission{}, false, err
	}
	defer tx.Rollback() //nolint:errcheck

	if _, err := tx.ExecContext(ctx,
		`SELECT pg_advisory_xact_lock(hashtext('review_admission:' || $1))`, p.PoolKey,
	); err != nil {
		return ReviewAdmission{}, false, fmt.Errorf("lock review pool: %w", err)
	}

	// Reap expired leases before evaluating admission or checking caller state.
	if _, err := tx.ExecContext(ctx, `
		UPDATE factory_v2.review_admission
		SET state = 'released',
		    released_at = now()
		WHERE pool_key = $1
		  AND state = 'admitted'
		  AND lease_expires_at <= now()`, p.PoolKey,
	); err != nil {
		return ReviewAdmission{}, false, fmt.Errorf("reap expired review leases: %w", err)
	}

	var cur ReviewAdmission
	existing, err := scanReviewAdmission(tx.QueryRowContext(ctx,
		`SELECT `+reviewAdmissionColumns+` FROM factory_v2.review_admission WHERE admission_id = $1 FOR UPDATE`,
		p.AdmissionID,
	))
	switch {
	case err == nil:
		if existing.PoolKey != p.PoolKey ||
			existing.RepoKey != p.RepoKey ||
			existing.PRNumber != p.PRNumber ||
			existing.HeadSHA != p.HeadSHA ||
			existing.Kind != p.Kind ||
			existing.WorkflowID != p.WorkflowID {
			return ReviewAdmission{}, false, ErrConflict
		}
		if existing.State == ReviewStateReleased || existing.State == ReviewStateCancelled {
			return ReviewAdmission{}, false, ErrConflict
		}
		if existing.State == ReviewStateAdmitted {
			renewed, err := scanReviewAdmission(tx.QueryRowContext(ctx, `
				UPDATE factory_v2.review_admission
				SET lease_expires_at = now() + make_interval(secs => $2)
				WHERE admission_id = $1
				RETURNING `+reviewAdmissionColumns,
				p.AdmissionID, p.LeaseSeconds,
			))
			if err != nil {
				return ReviewAdmission{}, false, err
			}
			if err := tx.Commit(); err != nil {
				return ReviewAdmission{}, false, err
			}
			renewed.QueuePosition = 0
			return renewed, true, nil
		}
		cur = existing
	case errors.Is(err, sql.ErrNoRows):
		cur, err = scanReviewAdmission(tx.QueryRowContext(ctx, `
			INSERT INTO factory_v2.review_admission (
				admission_id, pool_key, repo_key, pr_number, head_sha, kind,
				priority_tier, starve_after_seconds, state, workflow_id
			) VALUES (
				$1, $2, $3, $4, $5, $6,
				$7, $8, 'queued', $9
			) RETURNING `+reviewAdmissionColumns,
			p.AdmissionID, p.PoolKey, p.RepoKey, p.PRNumber, p.HeadSHA, p.Kind,
			p.PriorityTier, p.StarveAfterSeconds, p.WorkflowID,
		))
		if err != nil {
			return ReviewAdmission{}, false, err
		}
	default:
		return ReviewAdmission{}, false, err
	}

	// A place in the queue counts only while its caller asks for it. Otherwise a
	// review that died would stand before each later one. The caller asks again
	// after each wait of some seconds, so only some of the requests write the row.
	if _, err := tx.ExecContext(ctx, `
		UPDATE factory_v2.review_admission
		SET lease_expires_at = now() + make_interval(secs => $2)
		WHERE admission_id = $1
		  AND COALESCE(lease_expires_at, '-infinity') < now() + make_interval(secs => $2) / 2`,
		p.AdmissionID, reviewWaitSeconds,
	); err != nil {
		return ReviewAdmission{}, false, fmt.Errorf("keep place in review queue: %w", err)
	}

	var admittedCount int
	if err := tx.QueryRowContext(ctx, `
		SELECT count(*)
		FROM factory_v2.review_admission
		WHERE pool_key = $1 AND state = 'admitted'`, p.PoolKey,
	).Scan(&admittedCount); err != nil {
		return ReviewAdmission{}, false, err
	}

	// Rank queued entries by HOME-1728-1 starvation preemption (oldest starved
	// post_push first regardless of priority_tier), then priority_tier ASC,
	// then longest wait (FACT-406: enqueued_at ASC, admission_id ASC).
	var pos int
	if err := tx.QueryRowContext(ctx, `
		WITH ranked AS (
			SELECT
				admission_id,
				ROW_NUMBER() OVER (
					ORDER BY
						(kind = 'post_push' AND enqueued_at + make_interval(secs => starve_after_seconds) <= now()) DESC,
						CASE
							WHEN (kind = 'post_push' AND enqueued_at + make_interval(secs => starve_after_seconds) <= now()) THEN NULL
							ELSE priority_tier
						END ASC NULLS FIRST,
						enqueued_at ASC,
						admission_id ASC
				) AS pos
			FROM factory_v2.review_admission
			WHERE pool_key = $1 AND state = 'queued' AND lease_expires_at > now()
		)
		SELECT pos FROM ranked WHERE admission_id = $2`,
		p.PoolKey, p.AdmissionID,
	).Scan(&pos); err != nil {
		return ReviewAdmission{}, false, err
	}

	available := p.MaxConcurrency - admittedCount
	if available > 0 && pos <= available {
		admitted, err := scanReviewAdmission(tx.QueryRowContext(ctx, `
			UPDATE factory_v2.review_admission
			SET state = 'admitted',
			    admitted_at = now(),
			    lease_expires_at = now() + make_interval(secs => $2)
			WHERE admission_id = $1
			RETURNING `+reviewAdmissionColumns,
			p.AdmissionID, p.LeaseSeconds,
		))
		if err != nil {
			return ReviewAdmission{}, false, err
		}
		if err := tx.Commit(); err != nil {
			return ReviewAdmission{}, false, err
		}
		admitted.QueuePosition = 0
		return admitted, true, nil
	}

	if err := tx.Commit(); err != nil {
		return ReviewAdmission{}, false, err
	}
	cur.QueuePosition = pos
	return cur, false, nil
}

// ReleaseReviewSlot marks an active or queued review admission as released.
// Releasing an already terminal or absent admission is an idempotent no-op.
func (s *Store) ReleaseReviewSlot(ctx context.Context, admissionID string) error {
	return s.transitionReviewSlot(ctx, admissionID, ReviewStateReleased)
}

// CancelReviewSlot marks an active or queued review admission as cancelled.
// Cancelling an already terminal or absent admission is an idempotent no-op.
func (s *Store) CancelReviewSlot(ctx context.Context, admissionID string) error {
	return s.transitionReviewSlot(ctx, admissionID, ReviewStateCancelled)
}

func (s *Store) transitionReviewSlot(ctx context.Context, admissionID, targetState string) error {
	if strings.TrimSpace(admissionID) == "" {
		return ErrInvalidInput
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck

	var poolKey string
	err = tx.QueryRowContext(ctx,
		`SELECT pool_key FROM factory_v2.review_admission WHERE admission_id = $1`, admissionID,
	).Scan(&poolKey)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx,
		`SELECT pg_advisory_xact_lock(hashtext('review_admission:' || $1))`, poolKey,
	); err != nil {
		return fmt.Errorf("lock review pool: %w", err)
	}

	ended, err := tx.ExecContext(ctx, `
		UPDATE factory_v2.review_admission
		SET state = $2,
		    released_at = COALESCE(released_at, now())
		WHERE admission_id = $1
		  AND state IN ('queued', 'admitted')`,
		admissionID, targetState,
	)
	if err != nil {
		return err
	}
	n, err := ended.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return tx.Commit()
	}
	if err := notifyReviewPool(ctx, tx, poolKey); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.Wakes.Publish(wake.ReviewTopic(poolKey))
	return nil
}

// GetReviewAdmission returns one review_admission row by admissionID.
func (s *Store) GetReviewAdmission(ctx context.Context, admissionID string) (ReviewAdmission, error) {
	if strings.TrimSpace(admissionID) == "" {
		return ReviewAdmission{}, ErrInvalidInput
	}
	row, err := scanReviewAdmission(s.DB.QueryRowContext(ctx,
		`SELECT `+reviewAdmissionColumns+` FROM factory_v2.review_admission WHERE admission_id = $1`,
		admissionID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return ReviewAdmission{}, ErrNotFound
	}
	return row, err
}

// PutReviewCandidate idempotently upserts a candidate_review_v1 record keyed by basis_hash.
func (s *Store) PutReviewCandidate(ctx context.Context, c ReviewCandidate) (ReviewCandidate, error) {
	if strings.TrimSpace(c.BasisHash) == "" ||
		strings.TrimSpace(c.RepoKey) == "" ||
		strings.TrimSpace(c.AuthorApp) == "" ||
		strings.TrimSpace(c.Branch) == "" ||
		strings.TrimSpace(c.CommitSHA) == "" ||
		strings.TrimSpace(c.TreeSHA) == "" ||
		strings.TrimSpace(c.MergeBase) == "" ||
		strings.TrimSpace(c.RulesDigest) == "" ||
		strings.TrimSpace(c.TurnID) == "" ||
		strings.TrimSpace(c.FindingsBlobKey) == "" ||
		strings.TrimSpace(c.FindingsSHA256) == "" ||
		c.ExpiresAt.IsZero() {
		return ReviewCandidate{}, ErrInvalidInput
	}
	return scanReviewCandidate(s.DB.QueryRowContext(ctx, `
		INSERT INTO factory_v2.review_candidate (
			basis_hash, repo_key, author_app, branch, commit_sha, tree_sha,
			merge_base, rules_digest, turn_id, findings_blob_key, findings_sha256,
			coverage_complete, unresolved_hold, expires_at
		) VALUES (
			$1, $2, $3, $4, $5, $6,
			$7, $8, $9, $10, $11,
			$12, $13, $14
		)
		ON CONFLICT (basis_hash) DO UPDATE SET
			repo_key = EXCLUDED.repo_key,
			author_app = EXCLUDED.author_app,
			branch = EXCLUDED.branch,
			commit_sha = EXCLUDED.commit_sha,
			tree_sha = EXCLUDED.tree_sha,
			merge_base = EXCLUDED.merge_base,
			rules_digest = EXCLUDED.rules_digest,
			turn_id = EXCLUDED.turn_id,
			findings_blob_key = EXCLUDED.findings_blob_key,
			findings_sha256 = EXCLUDED.findings_sha256,
			coverage_complete = EXCLUDED.coverage_complete,
			unresolved_hold = EXCLUDED.unresolved_hold,
			expires_at = EXCLUDED.expires_at
		RETURNING `+reviewCandidateColumns,
		c.BasisHash, c.RepoKey, c.AuthorApp, c.Branch, c.CommitSHA, c.TreeSHA,
		c.MergeBase, c.RulesDigest, c.TurnID, c.FindingsBlobKey, c.FindingsSHA256,
		c.CoverageComplete, c.UnresolvedHold, c.ExpiresAt.UTC(),
	))
}

// GetReviewCandidate returns an unexpired candidate_review_v1 record or ErrNotFound.
func (s *Store) GetReviewCandidate(ctx context.Context, basisHash string) (ReviewCandidate, error) {
	if strings.TrimSpace(basisHash) == "" {
		return ReviewCandidate{}, ErrInvalidInput
	}
	c, err := scanReviewCandidate(s.DB.QueryRowContext(ctx, `
		SELECT `+reviewCandidateColumns+`
		FROM factory_v2.review_candidate
		WHERE basis_hash = $1
		  AND expires_at > now()`, basisHash,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return ReviewCandidate{}, ErrNotFound
	}
	return c, err
}

// RecordReviewShadowDiff persists one v1/v2 shadow review comparison record.
func (s *Store) RecordReviewShadowDiff(ctx context.Context, d ReviewShadowDiff) (ReviewShadowDiff, error) {
	if strings.TrimSpace(d.RepoKey) == "" ||
		d.PRNumber < 0 ||
		strings.TrimSpace(d.HeadSHA) == "" ||
		strings.TrimSpace(d.V2Verdict) == "" ||
		strings.TrimSpace(d.V2RoundClass) == "" ||
		d.V2FindingsCount < 0 ||
		d.V2BlockingCount < 0 ||
		d.V1FindingsCount < 0 {
		return ReviewShadowDiff{}, ErrInvalidInput
	}
	v2Gates := normalizeJSONArrayBytes(d.V2GatesJSON)
	if !json.Valid(v2Gates) {
		return ReviewShadowDiff{}, ErrInvalidInput
	}
	v1Gates := normalizeJSONArrayBytes(d.V1GatesJSON)
	if !json.Valid(v1Gates) {
		return ReviewShadowDiff{}, ErrInvalidInput
	}
	return scanReviewShadowDiff(s.DB.QueryRowContext(ctx, `
		INSERT INTO factory_v2.review_shadow_diff (
			repo_key, pr_number, head_sha,
			v2_verdict, v2_round_class, v2_findings_count, v2_blocking_count, v2_gates_json, v2_merge_group,
			v1_verdict, v1_findings_count, v1_gates_json,
			parity_ok, diff_summary
		) VALUES (
			$1, $2, $3,
			$4, $5, $6, $7, $8::jsonb, $9,
			$10, $11, $12::jsonb,
			$13, $14
		) RETURNING `+reviewShadowDiffColumns,
		d.RepoKey, d.PRNumber, d.HeadSHA,
		d.V2Verdict, d.V2RoundClass, d.V2FindingsCount, d.V2BlockingCount, string(v2Gates), d.V2MergeGroup,
		d.V1Verdict, d.V1FindingsCount, string(v1Gates),
		d.ParityOK, d.DiffSummary,
	))
}

// ListReviewShadowDiffs returns recent shadow diffs ordered newest-first,
// optionally filtered to one repoKey.
func (s *Store) ListReviewShadowDiffs(ctx context.Context, repoKey string, limit int) ([]ReviewShadowDiff, error) {
	if limit <= 0 {
		limit = DefaultShadowDiffLimit
	}
	if limit > MaxShadowDiffLimit {
		limit = MaxShadowDiffLimit
	}
	var (
		rows *sql.Rows
		err  error
	)
	if strings.TrimSpace(repoKey) != "" {
		rows, err = s.DB.QueryContext(ctx, `
			SELECT `+reviewShadowDiffColumns+`
			FROM factory_v2.review_shadow_diff
			WHERE repo_key = $1
			ORDER BY created_at DESC, diff_id DESC
			LIMIT $2`, repoKey, limit,
		)
	} else {
		rows, err = s.DB.QueryContext(ctx, `
			SELECT `+reviewShadowDiffColumns+`
			FROM factory_v2.review_shadow_diff
			ORDER BY created_at DESC, diff_id DESC
			LIMIT $1`, limit,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	diffs := []ReviewShadowDiff{}
	for rows.Next() {
		d, err := scanReviewShadowDiff(rows)
		if err != nil {
			return nil, err
		}
		diffs = append(diffs, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return diffs, nil
}
