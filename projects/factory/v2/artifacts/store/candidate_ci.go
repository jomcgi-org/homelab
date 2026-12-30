package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// CandidateCISchema names the record that the trusted CI runner writes (RFC 5).
const CandidateCISchema = "candidate_ci_v1"

var (
	repositoryRE  = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	gitSHARE      = regexp.MustCompile(`^[0-9a-f]{40}$`)
	sha256HexRE   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	imageDigestRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// CandidateCIKey names the exact commit and the pr-checks profile that a
// candidate_ci_v1 record is about.
type CandidateCIKey struct {
	Repository    string `json:"repository"`
	MergeBase     string `json:"merge_base"`
	HeadSHA       string `json:"head_sha"`
	TreeSHA       string `json:"tree_sha"`
	ProfileDigest string `json:"profile_digest"`
}

func (k CandidateCIKey) valid() bool {
	return repositoryRE.MatchString(k.Repository) &&
		gitSHARE.MatchString(k.MergeBase) &&
		gitSHARE.MatchString(k.HeadSHA) &&
		gitSHARE.MatchString(k.TreeSHA) &&
		sha256HexRE.MatchString(k.ProfileDigest)
}

// CandidateCI mirrors factory_v2.candidate_ci (candidate_ci_v1).
type CandidateCI struct {
	AttestationID string `json:"attestation_id"`
	Schema        string `json:"schema"`
	CandidateCIKey
	RunnerImageDigest string    `json:"runner_image_digest"`
	AttesterSubject   string    `json:"attester_subject"`
	PassedAt          time.Time `json:"passed_at"`
	ExpiresAt         time.Time `json:"expires_at"`
}

const candidateCIColumns = `
	attestation_id, schema, repository, merge_base, head_sha, tree_sha,
	profile_digest, runner_image_digest, attester_subject, passed_at, expires_at`

func scanCandidateCI(r rowScanner) (CandidateCI, error) {
	var c CandidateCI
	err := r.Scan(
		&c.AttestationID, &c.Schema, &c.Repository, &c.MergeBase, &c.HeadSHA, &c.TreeSHA,
		&c.ProfileDigest, &c.RunnerImageDigest, &c.AttesterSubject, &c.PassedAt, &c.ExpiresAt,
	)
	c.PassedAt, c.ExpiresAt = c.PassedAt.UTC(), c.ExpiresAt.UTC()
	return c, err
}

// PutCandidateCI stores a candidate_ci_v1 record, and says if it is new. A record
// that did not expire stays as it is: the same key and image give the stored
// record, and another image gives ErrConflict. A new record replaces an expired
// one. The store sets the schema and the attestation ID.
func (s *Store) PutCandidateCI(ctx context.Context, c CandidateCI) (CandidateCI, bool, error) {
	if !c.valid() || !imageDigestRE.MatchString(c.RunnerImageDigest) ||
		strings.TrimSpace(c.AttesterSubject) == "" ||
		c.PassedAt.IsZero() || !c.ExpiresAt.After(c.PassedAt) {
		return CandidateCI{}, false, ErrInvalidInput
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return CandidateCI{}, false, fmt.Errorf("make attestation ID: %w", err)
	}
	saved, err := scanCandidateCI(s.DB.QueryRowContext(ctx, `
		INSERT INTO factory_v2.candidate_ci (`+candidateCIColumns+`
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		ON CONFLICT (repository, merge_base, head_sha, tree_sha, profile_digest) DO UPDATE SET
			attestation_id = EXCLUDED.attestation_id,
			runner_image_digest = EXCLUDED.runner_image_digest,
			attester_subject = EXCLUDED.attester_subject,
			passed_at = EXCLUDED.passed_at,
			expires_at = EXCLUDED.expires_at,
			created_at = now()
		WHERE candidate_ci.expires_at <= now()
		RETURNING `+candidateCIColumns,
		"cci-"+hex.EncodeToString(id), CandidateCISchema, c.Repository, c.MergeBase, c.HeadSHA, c.TreeSHA,
		c.ProfileDigest, c.RunnerImageDigest, c.AttesterSubject, c.PassedAt.UTC(), c.ExpiresAt.UTC(),
	))
	if err == nil {
		return saved, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return CandidateCI{}, false, err
	}
	stored, err := s.GetCandidateCI(ctx, c.CandidateCIKey)
	if err != nil {
		return CandidateCI{}, false, fmt.Errorf("read the stored attestation: %w", err)
	}
	if stored.RunnerImageDigest != c.RunnerImageDigest {
		return CandidateCI{}, false, ErrConflict
	}
	return stored, false, nil
}

// GetCandidateCI returns the candidate_ci_v1 record of key. It gives ErrNotFound
// when there is none, or when it expired.
func (s *Store) GetCandidateCI(ctx context.Context, key CandidateCIKey) (CandidateCI, error) {
	if !key.valid() {
		return CandidateCI{}, ErrInvalidInput
	}
	c, err := scanCandidateCI(s.DB.QueryRowContext(ctx, `
		SELECT `+candidateCIColumns+`
		FROM factory_v2.candidate_ci
		WHERE repository = $1 AND merge_base = $2 AND head_sha = $3 AND tree_sha = $4
		  AND profile_digest = $5
		  AND expires_at > now()`,
		key.Repository, key.MergeBase, key.HeadSHA, key.TreeSHA, key.ProfileDigest,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return CandidateCI{}, ErrNotFound
	}
	return c, err
}
