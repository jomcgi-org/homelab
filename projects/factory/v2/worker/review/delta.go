// invariant: FACT-10
package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"go.temporal.io/sdk/activity"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
)

// sessionBlob is the archived CLI session of a turn, and the input that a new actor
// resumes it from.
const sessionBlob = "session/cli_state.jsonl.gz"

// A later head needs fewer reads when the reviewer resumes the session that covered
// the last head (RFC 5, REV-3):
//
//	verified turn on H1 -> CoverageRecord -> H2 -> planDelta --- all hold ---> read required
//	                                                  |
//	                                                  +-- one fails --> read each file of the PR
//
// PrepareReview, StageReviewInputs and VerifyAndPublishReview each make the plan
// from GitHub and from the record. Only the last one accepts a review, and it takes
// no part of the plan from the workflow or from the reviewer.

// CoverageRecord is the proof that a verified turn covered one head. It has no
// time, so a retry writes the same bytes.
type CoverageRecord struct {
	Repository          string `json:"repository"`
	PRNumber            int    `json:"pr_number"`
	HeadSHA             string `json:"head_sha"`
	MergeBase           string `json:"merge_base"`
	RulesDigest         string `json:"rules_digest"`
	InvariantBaseDigest string `json:"invariant_base_digest"`
	Model               string `json:"model"`
	// The session that read the files, and the blob that archives it.
	SessionID     string `json:"session_id"`
	SessionBlob   string `json:"session_blob"`
	SessionSHA256 string `json:"session_sha256"`
	// PRFiles are the files of the PR at the head, without the removed ones.
	PRFiles      []string `json:"pr_files"`
	CoveredFiles []string `json:"covered_files"`
}

// deltaScope is the head that a turn reviews.
type deltaScope struct {
	owner, repo string
	pr          *PullRequest
	files       []PullRequestFile
	mergeBase   string
	rules       string // the digest of the base-branch rules
	invariants  string // the digest of the invariants at the merge base
	prior       headReview
	model, cli  string
}

// deltaPlan is what a resumed session must read for a later head.
type deltaPlan struct {
	record   CoverageRecord
	changed  map[string]bool // each path that differs, also the old name of a file
	diff     []PullRequestFile
	required []string
}

// fullCheckout says if the reviewer gets the whole repository.
func (a *ReviewApplyActivities) fullCheckout(cli string) bool {
	return a.FullCheckout && !isCodex(cli) && (strings.TrimSpace(a.BaseRepoDir) != "" || a.Tokens != nil)
}

// planDelta gives the reads that s needs besides those of the record of ref. It is
// nil when the reviewer must read each file of the PR. An error is an outage.
func (a *ReviewApplyActivities) planDelta(ctx context.Context, ref *CoverageRef, s deltaScope) (*deltaPlan, error) {
	if ref == nil || a.Artifacts == nil {
		return nil, nil
	}
	plan, reason, err := a.tryDelta(ctx, *ref, s)
	if err != nil {
		return nil, fmt.Errorf("plan the reads since %s: %w", ref.HeadSHA, err)
	}
	if plan == nil && activity.IsActivity(ctx) {
		activity.GetLogger(ctx).Info("the review reads each file of the PR", "head", s.pr.HeadSHA, "since", ref.HeadSHA, "reason", reason)
	}
	return plan, nil
}

func (a *ReviewApplyActivities) tryDelta(ctx context.Context, ref CoverageRef, s deltaScope) (*deltaPlan, string, error) {
	if !strings.EqualFold(s.cli, cliClaude) || !a.fullCheckout(s.cli) {
		return nil, "the reviewer has no checkout or no Read calls", nil
	}
	// The open findings are those of prior.Head.
	if s.prior.Head == "" || s.prior.Head != ref.HeadSHA {
		return nil, "the last review is of another head", nil
	}
	raw, err := a.Artifacts.GetBlob(ctx, ref.TurnID, ref.Name)
	if isNotFoundErr(err) || errors.Is(err, conflict.ErrRefused) {
		return nil, "the coverage record is gone", nil
	} else if err != nil {
		return nil, "", err
	}
	p := &deltaPlan{changed: map[string]bool{}}
	r := &p.record
	if sha256Hex(raw) != ref.SHA256 || json.Unmarshal(raw, r) != nil {
		return nil, "the coverage record has other bytes", nil
	}
	switch {
	case r.Repository != s.owner+"/"+s.repo || r.PRNumber != s.pr.Number || r.HeadSHA != ref.HeadSHA:
		return nil, "the coverage record is of another PR or head", nil
	case r.RulesDigest == "" || r.RulesDigest != s.rules:
		return nil, "the base rules moved", nil
	case r.InvariantBaseDigest == "" || r.InvariantBaseDigest != s.invariants:
		return nil, "the invariants of the base moved", nil
	case r.MergeBase == "" || r.MergeBase != s.mergeBase:
		return nil, "the merge base moved", nil
	case r.Model != s.model:
		return nil, "another model reviews", nil
	case r.SessionID == "" || r.SessionBlob == "" || r.SessionSHA256 == "":
		return nil, "the session has no archive", nil
	}

	cmp, err := a.GitHubReader.CompareCommits(ctx, s.owner, s.repo, r.HeadSHA, s.pr.HeadSHA)
	if errors.Is(err, conflict.ErrRefused) || isNotFoundErr(err) {
		return nil, "GitHub does not compare the two heads", nil
	} else if err != nil {
		return nil, "", err
	}
	if cmp.Status != "ahead" || cmp.Merged || len(cmp.Files) == 0 || len(cmp.Files) >= maxCompareFiles {
		return nil, "the new head is no small step from the last one", nil
	}

	p.diff = cmp.Files
	required, removed := map[string]bool{}, map[string]bool{}
	for _, f := range cmp.Files {
		name := cleanRepoPath(f.Path)
		if name == "" {
			return nil, "a changed path names no file", nil
		}
		p.changed[name] = true
		if f.Status == "removed" {
			removed[name] = true
		} else {
			required[name] = true
		}
		if old := cleanRepoPath(f.PreviousPath); old != "" && old != name && f.Status == "renamed" {
			p.changed[old], removed[old] = true, true
		}
	}
	// PRFiles(H2) \ PRFiles(H1), and what the last review did not cover.
	current := compactTargetFiles(s.files)
	still := p.stillCovered()
	for _, name := range current {
		if !still[name] || !slices.Contains(r.PRFiles, name) {
			required[name] = true
		}
	}
	for _, f := range s.prior.Open {
		name := findingFile(f)
		if name == "" || required[name] || removed[name] && !slices.Contains(current, name) {
			continue
		}
		if !slices.Contains(current, name) {
			_, err := a.GitHubReader.GetFileContent(ctx, s.owner, s.repo, name, s.pr.HeadSHA)
			if isNotFoundErr(err) {
				continue // the ID of a finding can name no file
			} else if errors.Is(err, conflict.ErrRefused) {
				return nil, "GitHub does not show the file of a finding", nil
			} else if err != nil {
				return nil, "", err
			}
		}
		required[name] = true
	}
	if len(required) == 0 {
		return nil, "no file is left to read", nil // a turn that reads nothing proves nothing
	}
	p.required = slices.Sorted(maps.Keys(required))
	return p, "", nil
}

// findingFile is the file that a finding names, by its path or else by its ID.
func findingFile(f Finding) string {
	if name := cleanRepoPath(f.Path); name != "" {
		return name
	}
	name, _, _ := strings.Cut(f.ID, ":")
	return cleanRepoPath(name)
}

// stillCovered is Covered(H1) \ Changed(H1..H2).
func (p *deltaPlan) stillCovered() map[string]bool {
	out := make(map[string]bool, len(p.record.CoveredFiles))
	for _, name := range p.record.CoveredFiles {
		if !p.changed[name] {
			out[name] = true
		}
	}
	return out
}

// resumedBy says if the turn of m went on with the session that covered H1.
func (p *deltaPlan) resumedBy(m TurnManifest) bool {
	return p != nil && strings.TrimSpace(m.SessionID) == p.record.SessionID
}

// covered is Covered(H2): what is still covered, and what this turn read. Each file
// of the PR must be in it. Without a plan the turn itself read each of them.
func (p *deltaPlan) covered(files []PullRequestFile, read []string) ([]string, error) {
	covered := map[string]bool{}
	if p != nil {
		covered = p.stillCovered()
	}
	for _, name := range read {
		if name = cleanRepoPath(name); name != "" {
			covered[name] = true
		}
	}
	for _, name := range compactTargetFiles(files) {
		if !covered[name] {
			return nil, fmt.Errorf("no turn covers the file %q", name)
		}
	}
	return slices.Sorted(maps.Keys(covered)), nil
}

// saveCoverage stores the coverage of a verified turn for the next head. It gives no
// reference when the session cannot resume, or when the blob has other bytes: the
// actor can write blobs on its own turn. The next head then gets a full review.
func (a *ReviewApplyActivities) saveCoverage(ctx context.Context, turnID, wake string, m TurnManifest, s deltaScope, covered []string) (*CoverageRef, error) {
	i := slices.IndexFunc(m.Artifacts, func(e ArtifactEntry) bool { return strings.TrimSpace(e.Name) == wake+sessionBlob })
	if i < 0 || !m.SessionArchived || strings.TrimSpace(m.SessionID) == "" || !strings.EqualFold(s.cli, cliClaude) || s.rules == "" {
		return nil, nil
	}
	raw, err := json.Marshal(CoverageRecord{
		Repository:          s.owner + "/" + s.repo,
		PRNumber:            s.pr.Number,
		HeadSHA:             s.pr.HeadSHA,
		MergeBase:           s.mergeBase,
		RulesDigest:         s.rules,
		InvariantBaseDigest: s.invariants,
		Model:               s.model,
		SessionID:           strings.TrimSpace(m.SessionID),
		SessionBlob:         wake + sessionBlob,
		SessionSHA256:       strings.TrimSpace(m.Artifacts[i].SHA256),
		PRFiles:             compactTargetFiles(s.files),
		CoveredFiles:        covered,
	})
	if err != nil {
		return nil, err
	}
	// Each wake has its own record, and each content too: a new publish of the same
	// turn can see a file list that changed.
	digest := sha256Hex(raw)
	ref := &CoverageRef{TurnID: turnID, Name: "verified/" + wake + "coverage-" + digest[:12] + ".json", SHA256: digest, HeadSHA: s.pr.HeadSHA}
	if _, err := a.Artifacts.PutBlob(ctx, turnID, ref.Name, raw, "application/json"); errors.Is(err, conflict.ErrRefused) || conflict.IsConflict(err) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("store the coverage of %s: %w", s.pr.HeadSHA, err)
	}
	return ref, nil
}

// readSession reads the archived session of the record. found is false when it is
// gone or has other bytes.
func (p *deltaPlan) readSession(ctx context.Context, store BlobReader, ref CoverageRef) (gz []byte, found bool, err error) {
	gz, err = store.GetBlob(ctx, ref.TurnID, p.record.SessionBlob)
	if isNotFoundErr(err) || errors.Is(err, conflict.ErrRefused) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, fmt.Errorf("read the archived session: %w", err)
	}
	return gz, strings.EqualFold(sha256Hex(gz), p.record.SessionSHA256), nil
}

// ResidentReviewer is the pool and the actor template of a reviewer that stays
// between the heads of one PR.
type ResidentReviewer struct {
	Pool     string
	Template string
}

// residentTurn says how r reviews in a resident actor. It is nil for a one-turn
// actor: resident mode is off, r is no Claude reviewer, or the run names its own
// actor. An actor never changes its CLI.
func (a *ReviewApplyActivities) residentTurn(in PrepareReviewInput, r reviewer, pr *PullRequest, files []PullRequestFile) *ResidentTurn {
	if a.Resident == nil || a.Resident.Pool == "" || a.Resident.Template == "" ||
		!strings.EqualFold(r.cli, cliClaude) || in.PoolKey != "" || in.ReviewerTemplate != "" {
		return nil
	}
	topics := residentTopics(in.Owner, in.Repo, pr, files)
	return &ResidentTurn{Pool: a.Resident.Pool, Template: a.Resident.Template, Topics: MeshTopicsJSON(topics...)}
}

// residentTopics are the topics that hold for each head of the PR, so they have no
// commit. The harness claims them for the whole life of the actor.
func residentTopics(owner, repo string, pr *PullRequest, files []PullRequestFile) []MeshTopic {
	topics := []MeshTopic{{Kind: "pr", Key: fmt.Sprintf("%s/%s#%d", owner, repo, pr.Number)}}
	return append(topics, reviewMeshTopics(PromptInput{Title: pr.Title, Body: pr.Body, ChangedFiles: files})...)
}

// wakeDir is the directory of the blobs of a resident turn, such as wakes/0002/. It
// is empty for a turn that ended its grant.
func wakeDir(manifestKey string) string {
	if i := strings.LastIndex(manifestKey, "wakes/"); i >= 0 {
		dir, _ := activities.WakePrefix(manifestKey[i:])
		return dir
	}
	return ""
}
