// invariant: HOME-193-1

package review

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"
)

// BasisComment is one ordered trusted comment included in candidate_review_v1 basis_hash.
type BasisComment struct {
	ID     int64  `json:"id"`
	Author string `json:"author"`
	Body   string `json:"body"`
}

// BasisScopeFile is one file entry in the canonical review scope.
type BasisScopeFile struct {
	Path         string `json:"path"`
	PreviousPath string `json:"previous_path,omitempty"`
	Status       string `json:"status"`
	SHA          string `json:"sha,omitempty"`
}

// BasisPriorFinding is one canonical prior finding entry included in basis_hash.
type BasisPriorFinding struct {
	ID       string `json:"id"`
	Severity string `json:"severity"`
	Path     string `json:"path,omitempty"`
	Line     int    `json:"line,omitempty"`
	Kind     string `json:"kind,omitempty"`
}

// BasisInput holds every input required to compute the canonical
// candidate_review_v1 basis_hash (v2-architecture.md).
type BasisInput struct {
	Binding                  string
	Repository               string
	ReviewerRole             string
	Model                    string
	ReviewerCLI              string // empty is Claude Code
	Effort                   string
	ImageDigest              string
	SystemPrompt             string
	PromptRevision           string
	PromptFingerprint        string
	ModelCheckConfig         string
	Title                    string
	Body                     string
	TrustedComments          []BasisComment
	RulesDigest              string
	MergeBaseInvariantDigest string
	PriorFindings            []BasisPriorFinding
	ReviewScope              []BasisScopeFile
	RegressionEvidence       string
	// VerifiedAuthor is the maintainer whose authorship the service verified. A
	// review of a verified PR and one of an unverified PR never share a hash.
	VerifiedAuthor string
}

type canonicalBasisPayload struct {
	Schema                   string              `json:"schema"`
	Binding                  string              `json:"binding"`
	Repository               string              `json:"repository"`
	ReviewerRole             string              `json:"reviewer_role"`
	Model                    string              `json:"model"`
	ReviewerCLI              string              `json:"reviewer_cli,omitempty"`
	Effort                   string              `json:"effort"`
	ImageDigest              string              `json:"image_digest"`
	SystemPrompt             string              `json:"system_prompt"`
	PromptRevision           string              `json:"prompt_revision"`
	PromptFingerprint        string              `json:"prompt_fingerprint"`
	ModelCheckConfig         string              `json:"model_check_config"`
	Title                    string              `json:"title"`
	Body                     string              `json:"body"`
	TrustedComments          []BasisComment      `json:"trusted_comments"`
	RulesDigest              string              `json:"rules_digest"`
	MergeBaseInvariantDigest string              `json:"merge_base_invariant_digest"`
	PriorFindings            []BasisPriorFinding `json:"prior_findings"`
	ReviewScope              []BasisScopeFile    `json:"review_scope"`
	RegressionEvidence       string              `json:"regression_evidence"`
	VerifiedAuthor           string              `json:"verified_author,omitempty"`
}

// BasisModelCheckConfig is the model_check_config of each review. A stored review
// has no verdict about its models: VerifyAndPublishReview runs them again.
const BasisModelCheckConfig = "verified-at-publish"

// ComputeBasisHash computes the canonical SHA-256 hex basis_hash for candidate_review_v1.
// It fails closed (returns "") if required policy/runtime identity fields are absent
// so incomplete inputs can never match a cached candidate.
//
// The review before the push reads the change from Git, and the review after it
// from GitHub. So the hash leaves out what differs between the two: an empty
// binding is the name of the repository, a removed file has no SHA, and space
// around the title and the body does not count.
func ComputeBasisHash(in BasisInput) string {
	if strings.TrimSpace(in.Repository) == "" ||
		strings.TrimSpace(in.Model) == "" ||
		strings.TrimSpace(in.PromptRevision) == "" ||
		strings.TrimSpace(in.RulesDigest) == "" ||
		strings.TrimSpace(in.MergeBaseInvariantDigest) == "" {
		return ""
	}
	fp := strings.TrimSpace(in.PromptFingerprint)
	if fp == "" {
		fp = ReviewPromptVersion + "/" + PromptFingerprint()
	}

	comments := make([]BasisComment, 0, len(in.TrustedComments))
	for _, c := range in.TrustedComments {
		comments = append(comments, BasisComment{
			ID:     c.ID,
			Author: strings.ToLower(strings.TrimSpace(c.Author)),
			Body:   normalizeLineEndings(c.Body),
		})
	}

	prior := make([]BasisPriorFinding, 0, len(in.PriorFindings))
	for _, f := range in.PriorFindings {
		prior = append(prior, BasisPriorFinding{
			ID:       strings.TrimSpace(f.ID),
			Severity: strings.TrimSpace(f.Severity),
			Path:     cleanRepoPath(f.Path),
			Line:     f.Line,
			Kind:     strings.TrimSpace(f.Kind),
		})
	}
	sort.Slice(prior, func(i, j int) bool {
		if prior[i].ID != prior[j].ID {
			return prior[i].ID < prior[j].ID
		}
		if prior[i].Path != prior[j].Path {
			return prior[i].Path < prior[j].Path
		}
		return prior[i].Line < prior[j].Line
	})

	scope := make([]BasisScopeFile, 0, len(in.ReviewScope))
	for _, s := range in.ReviewScope {
		scope = append(scope, BasisScopeFile{
			Path:         cleanRepoPath(s.Path),
			PreviousPath: cleanRepoPath(s.PreviousPath),
			Status:       strings.TrimSpace(s.Status),
			SHA:          strings.TrimSpace(s.SHA),
		})
		if last := &scope[len(scope)-1]; last.Status == "removed" {
			last.SHA = ""
		}
	}
	sort.Slice(scope, func(i, j int) bool {
		if scope[i].Path != scope[j].Path {
			return scope[i].Path < scope[j].Path
		}
		return scope[i].Status < scope[j].Status
	})

	cli := strings.ToLower(strings.TrimSpace(in.ReviewerCLI))
	if cli == cliClaude {
		cli = ""
	}
	payload := canonicalBasisPayload{
		Schema:                   "candidate_review_v1",
		Binding:                  firstNonEmpty(in.Binding, path.Base(in.Repository)),
		Repository:               strings.ToLower(strings.TrimSpace(in.Repository)),
		ReviewerRole:             strings.TrimSpace(in.ReviewerRole),
		Model:                    strings.TrimSpace(in.Model),
		ReviewerCLI:              cli,
		Effort:                   strings.TrimSpace(in.Effort),
		ImageDigest:              strings.TrimSpace(in.ImageDigest),
		SystemPrompt:             normalizeLineEndings(in.SystemPrompt),
		PromptRevision:           strings.TrimSpace(in.PromptRevision),
		PromptFingerprint:        fp,
		ModelCheckConfig:         strings.TrimSpace(in.ModelCheckConfig),
		Title:                    strings.TrimSpace(normalizeLineEndings(in.Title)),
		Body:                     strings.TrimSpace(normalizeLineEndings(in.Body)),
		TrustedComments:          comments,
		RulesDigest:              strings.TrimSpace(in.RulesDigest),
		MergeBaseInvariantDigest: strings.TrimSpace(in.MergeBaseInvariantDigest),
		PriorFindings:            prior,
		ReviewScope:              scope,
		RegressionEvidence:       normalizeLineEndings(in.RegressionEvidence),
		VerifiedAuthor:           strings.ToLower(strings.TrimSpace(in.VerifiedAuthor)),
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ReuseExpectation holds the independently reread GitHub facts that a cached
// candidate_review_v1 record must match before review-apply may reuse its findings.
type ReuseExpectation struct {
	BasisHash       string
	Repository      string
	AuthorApp       string
	Branch          string
	CommitSHA       string
	TreeSHA         string
	MergeBase       string
	RulesDigest     string
	InvariantDigest string
}

// ValidateCandidateReuse independently checks every candidate_review_v1 reuse
// precondition. Any mismatch, incomplete coverage, or unresolved non-defect hold
// fails closed and returns (false, reason) so PRReviewWorkflow runs a full review.
func ValidateCandidateReuse(cand *CandidateReview, expect ReuseExpectation) (bool, string) {
	if cand == nil {
		return false, "no cached candidate found"
	}
	if strings.TrimSpace(expect.BasisHash) == "" || strings.TrimSpace(cand.BasisHash) == "" {
		return false, "basis hash is empty"
	}
	if cand.BasisHash != expect.BasisHash {
		return false, "basis hash mismatch"
	}
	if strings.TrimSpace(expect.Repository) == "" || !strings.EqualFold(cand.Repository, expect.Repository) {
		return false, "repository mismatch"
	}
	if strings.TrimSpace(expect.AuthorApp) == "" || !strings.EqualFold(cand.AuthorApp, expect.AuthorApp) {
		return false, "author app mismatch"
	}
	if strings.TrimSpace(expect.Branch) == "" || cand.Branch != expect.Branch {
		return false, "branch mismatch"
	}
	if strings.TrimSpace(expect.CommitSHA) == "" || cand.CommitSHA != expect.CommitSHA {
		return false, "commit sha mismatch"
	}
	if strings.TrimSpace(expect.TreeSHA) == "" || cand.TreeSHA != expect.TreeSHA {
		return false, "tree sha mismatch"
	}
	if strings.TrimSpace(expect.MergeBase) == "" || cand.MergeBase != expect.MergeBase {
		return false, "merge base mismatch"
	}
	if strings.TrimSpace(expect.RulesDigest) == "" || cand.RulesDigest != expect.RulesDigest {
		return false, "effective rules digest mismatch"
	}
	if strings.TrimSpace(expect.InvariantDigest) == "" || cand.InvariantDigest != expect.InvariantDigest {
		return false, "invariant policy digest mismatch"
	}
	if !cand.CoverageComplete || (cand.CoverageStatus != "" && cand.CoverageStatus != "complete") {
		return false, "candidate coverage is incomplete"
	}
	if cand.UnresolvedHold {
		return false, "candidate carries an unresolved hold"
	}
	for _, f := range cand.Findings {
		if f.Kind == KindHold || f.Kind == KindEvidence || f.ID == "activation:goal" {
			return false, fmt.Sprintf("candidate contains non-reusable finding %q (%s)", f.ID, f.Kind)
		}
	}
	return true, ""
}

// ComputeDigest hashes sorted (path, content) pairs deterministically (FACT-9).
func ComputeDigest(files map[string][]byte) string {
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		h.Write([]byte(k))
		h.Write([]byte{0})
		h.Write(files[k])
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func cleanRepoPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	p = path.Clean(p)
	p = strings.TrimPrefix(p, "/workspace/")
	p = strings.TrimPrefix(p, "./")
	p = strings.TrimPrefix(p, "/")
	if p == "." || p == "" {
		return ""
	}
	return path.Clean(p)
}
