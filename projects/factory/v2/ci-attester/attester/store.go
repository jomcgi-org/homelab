package attester

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

const attestationSchema = "candidate_ci_v1"

var (
	attestationIDRE = regexp.MustCompile(`^cci-[0-9a-f]{32}$`)
	imageDigestRE   = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

type attestationKey struct {
	Commit
	ProfileDigest string `json:"profile_digest"`
}

// Attestation is a candidate_ci_v1 record of factory-artifacts.
type Attestation struct {
	AttestationID string `json:"attestation_id,omitempty"`
	Schema        string `json:"schema"`
	attestationKey
	RunnerImageDigest string    `json:"runner_image_digest"`
	PassedAt          time.Time `json:"passed_at"`
	ExpiresAt         time.Time `json:"expires_at"`
}

// Store reads and writes candidate_ci_v1 records. TokenFile is the ServiceAccount
// token of the attester, and only factory-artifacts gets it.
type Store struct {
	URL       string
	TokenFile string
	Client    *http.Client
}

// Find returns the record of key, or nil.
func (s *Store) Find(ctx context.Context, key attestationKey) (*Attestation, error) {
	query := url.Values{
		"repository":     {key.Repository},
		"merge_base":     {key.MergeBase},
		"head_sha":       {key.HeadSHA},
		"tree_sha":       {key.TreeSHA},
		"profile_digest": {key.ProfileDigest},
	}
	return s.do(ctx, http.MethodGet, "?"+query.Encode(), key, nil)
}

// Put stores the record of a passed run.
func (s *Store) Put(ctx context.Context, record Attestation) (*Attestation, error) {
	body, err := json.Marshal(record)
	if err != nil {
		return nil, err
	}
	saved, err := s.do(ctx, http.MethodPost, "", record.attestationKey, body)
	if err == nil && saved == nil {
		err = fmt.Errorf("factory-artifacts has no route for CI attestations")
	}
	return saved, err
}

func (s *Store) do(ctx context.Context, method, query string, key attestationKey, body []byte) (*Attestation, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(s.URL, "/")+"/internal/v1/ci-attestations"+query, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	token, err := os.ReadFile(s.TokenFile)
	if err != nil {
		return nil, fmt.Errorf("read the factory-artifacts token: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	resp, err := s.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated:
	case http.StatusNotFound:
		return nil, nil
	default:
		return nil, fmt.Errorf("factory-artifacts: HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(raw))
	}
	var record Attestation
	if err := json.Unmarshal(raw, &record); err != nil {
		return nil, fmt.Errorf("decode the attestation: %w", err)
	}
	if record.Schema != attestationSchema || record.attestationKey != key || !attestationIDRE.MatchString(record.AttestationID) {
		return nil, fmt.Errorf("factory-artifacts gave a record about another commit")
	}
	return &record, nil
}

// SeedImage reads the digest of the public image of the bazel-rbe sandboxes.
type SeedImage struct {
	Registry   string // https://ghcr.io
	Repository string
	Tag        string
	Client     *http.Client
}

// Digest returns sha256:<64 hex>. The registry gives the token to everybody.
func (s *SeedImage) Digest(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	host := strings.TrimPrefix(strings.TrimPrefix(s.Registry, "https://"), "http://")
	query := url.Values{"scope": {"repository:" + s.Repository + ":pull"}, "service": {host}}
	resp, err := s.get(ctx, http.MethodGet, "/token?"+query.Encode(), "")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var grant struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&grant); err != nil {
		return "", fmt.Errorf("decode the registry token: %w", err)
	}
	head, err := s.get(ctx, http.MethodHead, "/v2/"+s.Repository+"/manifests/"+s.Tag, grant.Token)
	if err != nil {
		return "", err
	}
	defer head.Body.Close()
	digest := head.Header.Get("Docker-Content-Digest")
	if !imageDigestRE.MatchString(digest) {
		return "", fmt.Errorf("the registry gave the digest %q", digest)
	}
	return digest, nil
}

func (s *SeedImage) get(ctx context.Context, method, path, token string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, s.Registry+path, nil)
	if err != nil {
		return nil, err
	}
	for _, kind := range []string{
		"application/vnd.oci.image.index.v1+json", "application/vnd.oci.image.manifest.v1+json",
		"application/vnd.docker.distribution.manifest.list.v2+json", "application/vnd.docker.distribution.manifest.v2+json",
	} {
		req.Header.Add("Accept", kind)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := s.Client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("registry: HTTP %d", resp.StatusCode)
	}
	return resp, nil
}
