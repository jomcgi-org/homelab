package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"go.temporal.io/sdk/activity"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
)

const (
	// CandidateCISchema names the record of a pr-checks pass that the trusted CI
	// runner writes (RFC 5, REV-1).
	CandidateCISchema = "candidate_ci_v1"
	// candidateCICheck is the only required check that a record is about.
	candidateCICheck = "pr-checks"

	ciProfileList     = "bazel/tools/ci/ci_profile_files.txt"
	maxCIProfileFiles = 64
	maxCIProfiles     = 64
)

// CandidateCIKey names the exact commit and the pr-checks profile of a record.
type CandidateCIKey struct {
	Repository    string `json:"repository"`
	MergeBase     string `json:"merge_base"`
	HeadSHA       string `json:"head_sha"`
	TreeSHA       string `json:"tree_sha"`
	ProfileDigest string `json:"profile_digest"`
}

// CandidateCI is a candidate_ci_v1 record.
type CandidateCI struct {
	AttestationID string `json:"attestation_id"`
	Schema        string `json:"schema"`
	CandidateCIKey
	ExpiresAt time.Time `json:"expires_at"`
}

// valid says if the record is about key, and did not expire.
func (c *CandidateCI) valid(key CandidateCIKey, now time.Time) bool {
	return c != nil && c.AttestationID != "" && c.Schema == CandidateCISchema &&
		c.CandidateCIKey == key && c.ExpiresAt.After(now)
}

// FetchCandidateCI reads the candidate_ci_v1 record of key from
// GET /internal/v1/ci-attestations.
func (s *HTTPArtifactsStore) FetchCandidateCI(ctx context.Context, key CandidateCIKey) (*CandidateCI, bool, error) {
	base := strings.TrimRight(strings.TrimSpace(s.BaseURL), "/")
	if base == "" {
		return nil, false, errors.New("factory-artifacts URL not configured")
	}
	query := url.Values{
		"repository":     {key.Repository},
		"merge_base":     {key.MergeBase},
		"head_sha":       {key.HeadSHA},
		"tree_sha":       {key.TreeSHA},
		"profile_digest": {key.ProfileDigest},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/internal/v1/ci-attestations?"+query.Encode(), nil)
	if err != nil {
		return nil, false, err
	}
	if err := s.attachBearer(req); err != nil {
		return nil, false, err
	}
	resp, err := s.client().Do(req)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, false, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
	if err != nil {
		return nil, false, err
	}
	if statusErr := conflict.WrapHTTPStatus(resp.StatusCode, "factory-artifacts", strings.TrimSpace(string(body))); statusErr != nil {
		return nil, false, statusErr
	}
	var out CandidateCI
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, false, fmt.Errorf("decode the CI attestation: %w", err)
	}
	return &out, true, nil
}

// CIProfileDigest hashes the pr-checks profile of commit ref, as
// bazel/tools/ci/ci_profile_digest.py does in a checkout.
func CIProfileDigest(ctx context.Context, gh FileReader, owner, repo, ref string) (string, error) {
	list, err := gh.GetFileContent(ctx, owner, repo, ciProfileList, ref)
	if err != nil {
		return "", fmt.Errorf("fetch %s at %s: %w", ciProfileList, ref, err)
	}
	var names []string
	for line := range strings.Lines(string(list)) {
		name := strings.TrimSpace(line)
		if name == "" || strings.HasPrefix(name, "#") {
			continue
		}
		if !isRepoPath(name) || slices.Contains(names, name) || len(names) == maxCIProfileFiles {
			return "", fmt.Errorf("%s at %s: line %q is not valid", ciProfileList, ref, name)
		}
		names = append(names, name)
	}
	self := slices.Index(names, ciProfileList)
	if self < 0 {
		return "", fmt.Errorf("%s at %s does not name itself", ciProfileList, ref)
	}
	names = slices.Delete(names, self, self+1)
	files, err := readFiles(ctx, gh, owner, repo, ref, names)
	if err != nil {
		return "", err
	}
	files[ciProfileList] = list
	for _, name := range names {
		if _, ok := files[name]; !ok {
			return "", fmt.Errorf("%s at %s names %s, which is not there", ciProfileList, ref, name)
		}
	}
	return ComputeDigest(files), nil
}

// ciProfiles keeps the digest of each commit: a commit never changes, and most
// reads of a PR have the same merge base.
type ciProfiles struct {
	mu      sync.Mutex
	digests map[string]string
}

func (p *ciProfiles) digest(ctx context.Context, gh FileReader, owner, repo, ref string) (string, error) {
	key := owner + "/" + repo + "@" + ref
	p.mu.Lock()
	digest, ok := p.digests[key]
	p.mu.Unlock()
	if ok {
		return digest, nil
	}
	digest, err := CIProfileDigest(ctx, gh, owner, repo, ref)
	if err != nil {
		return "", err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.digests == nil || len(p.digests) >= maxCIProfiles {
		p.digests = map[string]string{}
	}
	p.digests[key] = digest
	return digest, nil
}

// attestedCI returns the record that lets the turn start before GitHub has the
// result of pr-checks (REV-2). It only starts the turn: VerifyAndPublishReview
// still reads the required checks from GitHub. A lookup that fails is a miss, and
// the turn then waits for the checks.
//
// The profile is that of the merge base: a record counts only for the checks that
// the base branch defines. A result that GitHub already has comes before a record.
func (a *ReviewApplyActivities) attestedCI(ctx context.Context, owner, repo string, key CandidateCIKey, checks []CheckRun) *CandidateCI {
	if !a.CandidateCIEnabled || a.Artifacts == nil {
		return nil
	}
	if slices.ContainsFunc(checks, func(c CheckRun) bool {
		return c.Name == candidateCICheck && c.HeadSHA == key.HeadSHA && c.Status == "completed"
	}) {
		return nil
	}
	warn := func(err error) *CandidateCI {
		if activity.IsActivity(ctx) {
			activity.GetLogger(ctx).Warn("the CI attestation lookup failed, so the turn waits for the checks", "head", key.HeadSHA, "error", err)
		}
		return nil
	}
	digest, err := a.profiles.digest(ctx, a.GitHubReader, owner, repo, key.MergeBase)
	if err != nil {
		return warn(err)
	}
	key.ProfileDigest = digest
	found, ok, err := a.Artifacts.FetchCandidateCI(ctx, key)
	switch {
	case err != nil:
		return warn(err)
	case !ok:
		return nil
	case !found.valid(key, a.now()):
		return warn(errors.New("the record is about another commit or profile, or it expired"))
	}
	return found
}
