// invariant: FACT-9
// invariant: FACT-10
// invariant: FACT-11
// invariant: HOME-121-1
// invariant: HOME-294-1
// invariant: HOME-1519-1
// invariant: HOME-1519-2
// invariant: HOME-1519-3
package review

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
)

const (
	defaultPromptRevision = "v2-1"
	reviewCommentMarker   = "<!-- factory-review-v2 -->"
)

type reviewModelSpec struct {
	name   string
	dir    string
	module string
}

var (
	reviewModelConfigRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+\.cfg$`)
	reviewModelTraceRE  = regexp.MustCompile(`^[A-Za-z0-9_.-]+\.(json|ndjson|jsonl)$`)
	reviewModelCatalog  = []reviewModelSpec{
		{name: "work_item_writer", dir: "projects/factory/connector/specs/"},
		{name: "reaper_lease", dir: "projects/factory/connector/internal/reaper/specs/", module: "GoSqlAdvisoryLock.tla"},
		{name: "pool_sweep", dir: "projects/home-cluster/platform/substrate/egress-scan/gate/specs/", module: "SubstratePool.tla"},
	}
)

func lookupReviewModel(config string) (reviewModelSpec, bool) {
	if !reviewModelConfigRE.MatchString(config) {
		return reviewModelSpec{}, false
	}
	for _, m := range reviewModelCatalog {
		if config == m.name+".cfg" || strings.HasPrefix(config, m.name+"_") {
			return m, true
		}
	}
	return reviewModelSpec{}, false
}

// ReviewApplyActivities implements the privileged review-apply Temporal
// activities (PrepareReview, StageReviewInputs, and VerifyAndPublishReview).
//
// In shadow mode (DefaultShadowMode == true OR input.ShadowMode == true),
// ReviewApplyActivities strictly guarantees ZERO writes to GitHub or trackers.
type ReviewApplyActivities struct {
	GitHubReader      GitHubReader
	GitHubWriter      GitHubWriter
	Artifacts         ArtifactsStore
	ModelVerifier     ModelVerifier
	Policy            GatePolicy
	CheckName         string
	DefaultShadowMode bool
	ReviewerAtespace  string
	ReviewerTemplate  string
	ReviewerPool      string
	ReviewerModel     string
	ReviewerCLI       string
	RulesFiles        []string
	SystemPrompt      string
	Now               func() time.Time
}

func (a *ReviewApplyActivities) now() time.Time {
	if a.Now != nil {
		return a.Now().UTC()
	}
	return time.Now().UTC()
}

func (a *ReviewApplyActivities) checkName() string {
	if name := strings.TrimSpace(a.CheckName); name != "" {
		return name
	}
	return DefaultCheckName
}

func (a *ReviewApplyActivities) rulesFilePaths() []string {
	if len(a.RulesFiles) > 0 {
		return a.RulesFiles
	}
	return []string{"AGENTS.md", "REVIEW.md"}
}

// PrepareReview rereads authoritative GitHub PR state, computes FACT-9 base
// rules & invariant digests, evaluates FACT-11 gates & authorApproved waiver,
// resolves configured reviewer runtime defaults, and checks candidate_review_v1
// reuse preconditions. Prompt staging occurs separately in StageReviewInputs
// after ReserveGrant creates the turn grant row.
func (a *ReviewApplyActivities) PrepareReview(ctx context.Context, in PrepareReviewInput) (PrepareReviewResult, error) {
	if a.GitHubReader == nil {
		return PrepareReviewResult{}, errors.New("prepare review: GitHubReader not configured")
	}
	if strings.TrimSpace(in.Owner) == "" || strings.TrimSpace(in.Repo) == "" || in.PRNumber <= 0 {
		return PrepareReviewResult{}, errors.New("prepare review: owner, repo, and pr_number are required")
	}

	resolvedAtespace := firstNonEmpty(in.ReviewerAtespace, a.ReviewerAtespace)
	resolvedTemplate := firstNonEmpty(in.ReviewerTemplate, a.ReviewerTemplate)
	resolvedPool := firstNonEmpty(in.PoolKey, a.ReviewerPool)
	resolvedModel := firstNonEmpty(in.ReviewerModel, a.ReviewerModel)
	resolvedCLI := firstNonEmpty(in.ReviewerCLI, a.ReviewerCLI)

	repoKey := in.Owner + "/" + in.Repo
	pr, err := a.GitHubReader.GetPullRequest(ctx, in.Owner, in.Repo, in.PRNumber)
	if err != nil {
		return PrepareReviewResult{}, fmt.Errorf("reread PR %s#%d: %w", repoKey, in.PRNumber, err)
	}

	res := PrepareReviewResult{
		Owner:            in.Owner,
		Repo:             in.Repo,
		PRNumber:         in.PRNumber,
		HeadSHA:          pr.HeadSHA,
		BaseRef:          pr.BaseRef,
		BaseSHA:          pr.BaseSHA,
		HeadRef:          pr.HeadRef,
		HeadRepo:         pr.HeadRepo,
		Author:           pr.Author,
		AuthorApp:        pr.AuthorApp,
		Draft:            pr.Draft,
		Closed:           pr.Closed(),
		ReviewerAtespace: resolvedAtespace,
		ReviewerTemplate: resolvedTemplate,
		ReviewerPool:     resolvedPool,
		ReviewerModel:    resolvedModel,
		ReviewerCLI:      resolvedCLI,
	}

	if pr.Closed() {
		res.Action = ActionSkipClosed
		return res, nil
	}
	if pr.Draft {
		res.Action = ActionSkipDraft
		return res, nil
	}
	if expected := strings.TrimSpace(in.ExpectedHeadSHA); expected != "" && pr.HeadSHA != expected {
		res.Action = ActionSuperseded
		return res, nil
	}

	files, err := a.GitHubReader.ListPullRequestFiles(ctx, in.Owner, in.Repo, in.PRNumber)
	if err != nil {
		return PrepareReviewResult{}, fmt.Errorf("list PR files: %w", err)
	}
	comments, err := a.GitHubReader.ListPullRequestComments(ctx, in.Owner, in.Repo, in.PRNumber)
	if err != nil {
		return PrepareReviewResult{}, fmt.Errorf("list PR comments: %w", err)
	}
	reviews, err := a.GitHubReader.ListPullRequestReviews(ctx, in.Owner, in.Repo, in.PRNumber)
	if err != nil {
		return PrepareReviewResult{}, fmt.Errorf("list PR reviews: %w", err)
	}
	checks, err := a.GitHubReader.ListCheckRuns(ctx, in.Owner, in.Repo, pr.HeadSHA)
	if err != nil {
		return PrepareReviewResult{}, fmt.Errorf("list check runs: %w", err)
	}
	cmp, err := a.GitHubReader.CompareCommits(ctx, in.Owner, in.Repo, pr.BaseRef, pr.HeadSHA)
	if err != nil {
		return PrepareReviewResult{}, fmt.Errorf("compare base..head: %w", err)
	}
	mergeBase := cmp.MergeBase
	if mergeBase == "" {
		mergeBase = pr.BaseSHA
	}
	res.MergeBase = mergeBase

	treeSHA, err := a.GitHubReader.GetCommitTree(ctx, in.Owner, in.Repo, pr.HeadSHA)
	if err != nil {
		return PrepareReviewResult{}, fmt.Errorf("get commit tree: %w", err)
	}
	res.TreeSHA = treeSHA

	// Detect shared head across open ready PRs (FACT-11).
	openForHead, err := a.GitHubReader.ListOpenPRsForHead(ctx, in.Owner, in.Repo, pr.HeadSHA)
	if err == nil {
		for _, num := range openForHead {
			if num != pr.Number {
				res.SharedHead = true
				break
			}
		}
	}

	// Read authoritative base-branch rules & merge-base invariant files (FACT-9).
	rulesMap, _, err := a.readBaseRules(ctx, in.Owner, in.Repo, pr.BaseRef)
	if err != nil {
		return PrepareReviewResult{}, fmt.Errorf("read base rules: %w", err)
	}
	res.RulesDigest = ComputeDigest(rulesMap)

	invBaseMap, weakened := a.evaluateInvariants(ctx, in.Owner, in.Repo, mergeBase, pr.HeadSHA, files)
	res.InvariantBaseDigest = ComputeDigest(invBaseMap)

	// Evaluate Semgrep evidence (HOME-121-1).
	semgrepSt := EvaluateSemgrep(a.Policy.Semgrep, pr.HeadSHA, checks, comments)
	res.SemgrepVerified = semgrepSt.Verified
	res.SemgrepDigest = semgrepSt.Digest
	res.SemgrepUnavailableReason = semgrepSt.UnavailableReason

	// Evaluate required checks & merge group.
	reqGreen, pendingChecks := EvaluateRequiredChecks(a.Policy.RequiredChecks, pr.HeadSHA, checks)
	res.RequiredChecksGreen = reqGreen
	res.PendingRequiredChecks = pendingChecks
	if strings.TrimSpace(in.MergeGroupHead) != "" {
		res.MergeGroupActive = true
		res.MergeGroupHeadSHA = strings.TrimSpace(in.MergeGroupHead)
	}

	// Evaluate FACT-11 authorApproved waiver.
	var authorWaiver bool
	var authorWaiverReason string
	if a.Policy.AuthorApprovedEnabled {
		commits, cErr := a.GitHubReader.ListPullRequestCommits(ctx, in.Owner, in.Repo, in.PRNumber, pr.HeadSHA)
		refAct, rErr := a.GitHubReader.ListHeadRefActivity(ctx, in.Owner, in.Repo, pr.HeadRef)
		renovateCfg, _ := a.GitHubReader.GetFileContent(ctx, in.Owner, in.Repo, "renovate.json", pr.BaseRef)
		if cErr == nil && rErr == nil {
			hasGateLabel := len(matchingGateLabels(a.Policy.HumanGateLabels, pr.Labels)) > 0
			authorWaiver, authorWaiverReason = EvaluateAuthorApproved(a.Policy, AuthorApprovedInput{
				Repository:      repoKey,
				PR:              *pr,
				RenovateConfig:  renovateCfg,
				Commits:         commits,
				RefActivity:     refAct,
				SharedHead:      res.SharedHead,
				HasGateLabel:    hasGateLabel,
				SemgrepRequired: a.Policy.Semgrep != nil && !semgrepSt.Verified,
			})
		}
	}
	res.AuthorApproved = authorWaiver
	res.AuthorApprovedReason = authorWaiverReason

	// Evaluate FACT-11 human gates.
	gateRes := EvaluateHumanGates(a.Policy, GateEvalInput{
		Repository:      repoKey,
		HeadSHA:         pr.HeadSHA,
		ChangedPaths:    extractChangedPaths(files),
		Labels:          pr.Labels,
		WeakenedFiles:   weakened,
		SharedHead:      res.SharedHead,
		Reviews:         reviews,
		AuthorWaiver:    authorWaiver,
		AuthorWaiverWho: authorWaiverReason,
	})
	res.HumanGateNeeded = gateRes.Needed
	res.HumanGatePaths = gateRes.Paths
	res.HumanGateLabels = gateRes.Labels
	res.JoeExactHeadApproved = gateRes.JoeExactHeadApproved
	res.JoeApprover = gateRes.Approver

	if in.LastReviewedHeadSHA == "" {
		res.RoundPhase = "first"
	} else {
		res.RoundPhase = "later"
	}

	// Filter trusted comments in ID order for basis_hash and prompt.
	trusted := filterTrustedComments(a.Policy, comments)

	// Build canonical candidate_review_v1 basis_hash.
	promptRev := strings.TrimSpace(in.PromptRevision)
	if promptRev == "" {
		promptRev = defaultPromptRevision
	}
	model := resolvedModel
	if model == "" {
		model = "default"
	}
	role := strings.TrimSpace(in.ReviewerRole)
	if role == "" {
		role = "reviewer"
	}
	modelCfg := "disabled"
	if in.ModelChecksEnabled {
		modelCfg = "enabled"
	}
	scopeFiles := make([]BasisScopeFile, 0, len(files))
	for _, f := range files {
		scopeFiles = append(scopeFiles, BasisScopeFile{
			Path:         f.Path,
			PreviousPath: f.PreviousPath,
			Status:       f.Status,
			SHA:          f.SHA,
		})
	}
	res.BasisHash = ComputeBasisHash(BasisInput{
		Binding:                  in.Binding,
		Repository:               repoKey,
		ReviewerRole:             role,
		Model:                    model,
		Effort:                   in.ReviewerEffort,
		ImageDigest:              in.ImageDigest,
		SystemPrompt:             a.SystemPrompt,
		PromptRevision:           promptRev,
		ModelCheckConfig:         modelCfg,
		Title:                    pr.Title,
		Body:                     pr.Body,
		TrustedComments:          trusted,
		RulesDigest:              res.RulesDigest,
		MergeBaseInvariantDigest: res.InvariantBaseDigest,
		ReviewScope:              scopeFiles,
	})

	res.TargetFiles = compactTargetFiles(files)

	// Check authorApproved fast-skip path (when no reviewRequired hold and Semgrep is either disabled or already verified).
	if authorWaiver && !gateRes.ReviewRequired && (a.Policy.Semgrep == nil || semgrepSt.Verified) {
		res.Action = ActionAuthorApproved
		return res, nil
	}

	// Check candidate_review_v1 cache and independently validate all reuse preconditions.
	if a.Artifacts != nil && res.BasisHash != "" {
		cand, found, fetchErr := a.Artifacts.FetchCandidate(ctx, res.BasisHash)
		if fetchErr == nil && found {
			authorApp := pr.AuthorApp
			if authorApp == "" {
				authorApp = pr.Author
			}
			ok, rejectReason := ValidateCandidateReuse(cand, ReuseExpectation{
				BasisHash:       res.BasisHash,
				Repository:      repoKey,
				AuthorApp:       authorApp,
				Branch:          pr.HeadRef,
				CommitSHA:       pr.HeadSHA,
				TreeSHA:         treeSHA,
				MergeBase:       mergeBase,
				RulesDigest:     res.RulesDigest,
				InvariantDigest: res.InvariantBaseDigest,
			})
			if ok {
				res.CandidateReused = true
				res.ReusedCandidateID = cand.CandidateID
				res.Action = ActionReuse
				return res, nil
			}
			res.CandidateRejectReason = rejectReason
		}
	}

	res.Action = ActionReview
	return res, nil
}

// StageReviewInputs rereads authoritative PR metadata, base-branch rules, and
// trusted comments, renders the PR-independent prompt.md (omitting PR number,
// URL, and pull ref), and stages it into factory-artifacts for an already-reserved
// turn grant.
func (a *ReviewApplyActivities) StageReviewInputs(ctx context.Context, in StageReviewInputsInput) (StageReviewInputsResult, error) {
	if a.GitHubReader == nil {
		return StageReviewInputsResult{}, errors.New("stage review inputs: GitHubReader not configured")
	}
	if a.Artifacts == nil {
		return StageReviewInputsResult{}, errors.New("stage review inputs: Artifacts store not configured")
	}
	if strings.TrimSpace(in.Owner) == "" || strings.TrimSpace(in.Repo) == "" || in.PRNumber <= 0 || strings.TrimSpace(in.TurnID) == "" {
		return StageReviewInputsResult{}, errors.New("stage review inputs: owner, repo, pr_number, and turn_id are required")
	}

	repoKey := in.Owner + "/" + in.Repo
	pr, err := a.GitHubReader.GetPullRequest(ctx, in.Owner, in.Repo, in.PRNumber)
	if err != nil {
		return StageReviewInputsResult{}, fmt.Errorf("reread PR %s#%d: %w", repoKey, in.PRNumber, err)
	}
	if pr.Closed() || pr.Draft {
		return StageReviewInputsResult{HeadSHA: pr.HeadSHA, Superseded: true}, nil
	}
	if expected := strings.TrimSpace(in.ExpectedHeadSHA); expected != "" && pr.HeadSHA != expected {
		return StageReviewInputsResult{HeadSHA: pr.HeadSHA, Superseded: true}, nil
	}

	files, err := a.GitHubReader.ListPullRequestFiles(ctx, in.Owner, in.Repo, in.PRNumber)
	if err != nil {
		return StageReviewInputsResult{}, fmt.Errorf("list PR files: %w", err)
	}
	comments, err := a.GitHubReader.ListPullRequestComments(ctx, in.Owner, in.Repo, in.PRNumber)
	if err != nil {
		return StageReviewInputsResult{}, fmt.Errorf("list PR comments: %w", err)
	}
	cmp, err := a.GitHubReader.CompareCommits(ctx, in.Owner, in.Repo, pr.BaseRef, pr.HeadSHA)
	if err != nil {
		return StageReviewInputsResult{}, fmt.Errorf("compare base..head: %w", err)
	}
	mergeBase := cmp.MergeBase
	if mergeBase == "" {
		mergeBase = pr.BaseSHA
	}

	rulesMap, rulesExcerpts, err := a.readBaseRules(ctx, in.Owner, in.Repo, pr.BaseRef)
	if err != nil {
		return StageReviewInputsResult{}, fmt.Errorf("read base rules: %w", err)
	}
	rulesDigest := ComputeDigest(rulesMap)
	trusted := filterTrustedComments(a.Policy, comments)

	promptText := BuildReviewPrompt(PromptInput{
		Repository:      repoKey,
		BaseRef:         pr.BaseRef,
		HeadSHA:         pr.HeadSHA,
		MergeBase:       mergeBase,
		Title:           pr.Title,
		Body:            pr.Body,
		RulesDigest:     rulesDigest,
		RulesExcerpts:   rulesExcerpts,
		ChangedFiles:    files,
		TrustedComments: trusted,
	})
	ref, err := a.Artifacts.PutInput(ctx, in.TurnID, "prompt.md", []byte(promptText), "text/markdown; charset=utf-8")
	if err != nil {
		return StageReviewInputsResult{}, fmt.Errorf("stage prompt.md: %w", err)
	}
	stagedInputs := []activities.InputRef{ref}

	if wsArchive, err := a.buildReviewWorkspaceArchive(ctx, in.Owner, in.Repo, pr.HeadSHA, files); err == nil && len(wsArchive) > 0 {
		wsRef, err := a.Artifacts.PutInput(ctx, in.TurnID, "untracked.tar.gz", wsArchive, "application/gzip")
		if err != nil {
			return StageReviewInputsResult{}, fmt.Errorf("stage untracked.tar.gz: %w", err)
		}
		stagedInputs = append(stagedInputs, wsRef)
	}

	return StageReviewInputsResult{
		HeadSHA:         pr.HeadSHA,
		StagedInputs:    stagedInputs,
		PromptInputName: "prompt.md",
	}, nil
}

func (a *ReviewApplyActivities) buildReviewWorkspaceArchive(
	ctx context.Context,
	owner, repo, headSHA string,
	files []PullRequestFile,
) ([]byte, error) {
	const (
		maxFileBytes        = 512 * 1024
		maxArchiveRawBytes  = 6 * 1024 * 1024
		maxArchiveGzipBytes = 4 * 1024 * 1024
	)

	sortedFiles := append([]PullRequestFile(nil), files...)
	sort.Slice(sortedFiles, func(i, j int) bool { return sortedFiles[i].Path < sortedFiles[j].Path })

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	var totalRaw int
	written := 0
	var patchBuf strings.Builder

	addEntry := func(relPath string, data []byte) error {
		clean := cleanRepoPath(relPath)
		if clean == "" || strings.HasPrefix(clean, "..") || strings.Contains(clean, "/../") {
			return nil
		}
		if len(data) > maxFileBytes || totalRaw+len(data) > maxArchiveRawBytes {
			return nil
		}
		hdr := &tar.Header{
			Name:    clean,
			Mode:    0o644,
			Size:    int64(len(data)),
			ModTime: time.Unix(0, 0).UTC(),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if _, err := tw.Write(data); err != nil {
			return err
		}
		totalRaw += len(data)
		written++
		return nil
	}

	for _, f := range sortedFiles {
		if p := strings.TrimSpace(normalizeLineEndings(f.Patch)); p != "" {
			fmt.Fprintf(&patchBuf, "diff --git a/%s b/%s\n%s\n\n", f.Path, f.Path, p)
		}
		if f.Status == "removed" {
			continue
		}
		clean := cleanRepoPath(f.Path)
		if clean == "" {
			continue
		}
		data, err := a.GitHubReader.GetFileContent(ctx, owner, repo, clean, headSHA)
		if err != nil {
			continue
		}
		if err := addEntry(clean, data); err != nil {
			_ = tw.Close()
			_ = gz.Close()
			return nil, err
		}
	}

	if patchBuf.Len() > 0 {
		if err := addEntry(".factory-review/pr.patch", []byte(patchBuf.String())); err != nil {
			_ = tw.Close()
			_ = gz.Close()
			return nil, err
		}
	}

	if err := tw.Close(); err != nil {
		_ = gz.Close()
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	if written == 0 || buf.Len() > maxArchiveGzipBytes {
		return nil, nil
	}
	return buf.Bytes(), nil
}

// VerifyAndPublishReview rereads authoritative GitHub head_sha (FACT-11 exact-head
// proof), verifies turn manifest/blobs/coverage.json (FACT-10), runs model-verifier
// sidecar checks when configured, combines fresh required CI + human gates + Joe
// exact-head approval + Semgrep + merge-group checks, and either records a shadow
// diff (ShadowMode == true, ZERO GitHub writes!) or publishes check run + comment
// strictly against exact HeadSHA.
func (a *ReviewApplyActivities) VerifyAndPublishReview(ctx context.Context, in VerifyAndPublishInput) (VerifyAndPublishResult, error) {
	if a.GitHubReader == nil {
		return VerifyAndPublishResult{}, errors.New("verify and publish review: GitHubReader not configured")
	}
	if strings.TrimSpace(in.Owner) == "" || strings.TrimSpace(in.Repo) == "" || in.PRNumber <= 0 || strings.TrimSpace(in.ExpectedHeadSHA) == "" {
		return VerifyAndPublishResult{}, errors.New("verify and publish review: owner, repo, pr_number, and expected_head_sha are required")
	}

	shadowMode := in.ShadowMode || a.DefaultShadowMode
	repoKey := in.Owner + "/" + in.Repo

	// FACT-11 exact-head proof: reread authoritative PR head right before verification/publish.
	pr, err := a.GitHubReader.GetPullRequest(ctx, in.Owner, in.Repo, in.PRNumber)
	if err != nil {
		return VerifyAndPublishResult{}, fmt.Errorf("reread PR before publish: %w", err)
	}
	if pr.Closed() || pr.HeadSHA != in.ExpectedHeadSHA {
		return VerifyAndPublishResult{
			HeadSHA:        in.ExpectedHeadSHA,
			Verdict:        VerdictSuperseded,
			Conclusion:     ConclusionCancelled,
			Superseded:     true,
			CurrentHeadSHA: pr.HeadSHA,
			ShadowMode:     shadowMode,
		}, nil
	}

	files, err := a.GitHubReader.ListPullRequestFiles(ctx, in.Owner, in.Repo, in.PRNumber)
	if err != nil {
		return VerifyAndPublishResult{}, fmt.Errorf("list PR files: %w", err)
	}
	comments, err := a.GitHubReader.ListPullRequestComments(ctx, in.Owner, in.Repo, in.PRNumber)
	if err != nil {
		return VerifyAndPublishResult{}, fmt.Errorf("list PR comments: %w", err)
	}
	reviews, err := a.GitHubReader.ListPullRequestReviews(ctx, in.Owner, in.Repo, in.PRNumber)
	if err != nil {
		return VerifyAndPublishResult{}, fmt.Errorf("list PR reviews: %w", err)
	}
	checks, err := a.GitHubReader.ListCheckRuns(ctx, in.Owner, in.Repo, pr.HeadSHA)
	if err != nil {
		return VerifyAndPublishResult{}, fmt.Errorf("list check runs: %w", err)
	}
	cmp, err := a.GitHubReader.CompareCommits(ctx, in.Owner, in.Repo, pr.BaseRef, pr.HeadSHA)
	if err != nil {
		return VerifyAndPublishResult{}, fmt.Errorf("compare base..head: %w", err)
	}
	mergeBase := cmp.MergeBase
	if mergeBase == "" {
		mergeBase = pr.BaseSHA
	}
	treeSHA, _ := a.GitHubReader.GetCommitTree(ctx, in.Owner, in.Repo, pr.HeadSHA)

	var sharedHead bool
	if openForHead, err := a.GitHubReader.ListOpenPRsForHead(ctx, in.Owner, in.Repo, pr.HeadSHA); err == nil {
		for _, num := range openForHead {
			if num != pr.Number {
				sharedHead = true
				break
			}
		}
	}

	// Obtain findings either from authorApproved skip, validated candidate reuse,
	// or FACT-10 verified turn bundle.
	var findings []Finding
	var modelRuns []ModelRun
	var coverageComplete bool
	var candidateSaved bool
	var findingsBlobKey string
	var findingsSHA256 string

	switch {
	case in.AuthorApproved:
		coverageComplete = true
	case in.CandidateReused:
		if a.Artifacts == nil || strings.TrimSpace(in.BasisHash) == "" {
			return VerifyAndPublishResult{}, errors.New("candidate reuse requested without artifacts store or basis_hash")
		}
		cand, found, err := a.Artifacts.FetchCandidate(ctx, in.BasisHash)
		if err != nil {
			return VerifyAndPublishResult{}, fmt.Errorf("re-fetch reused candidate: %w", err)
		}
		authorApp := pr.AuthorApp
		if authorApp == "" {
			authorApp = pr.Author
		}
		ok, reason := ValidateCandidateReuse(cand, ReuseExpectation{
			BasisHash:       in.BasisHash,
			Repository:      repoKey,
			AuthorApp:       authorApp,
			Branch:          pr.HeadRef,
			CommitSHA:       pr.HeadSHA,
			TreeSHA:         treeSHA,
			MergeBase:       mergeBase,
			RulesDigest:     in.RulesDigest,
			InvariantDigest: in.InvariantBaseDigest,
		})
		if !found || !ok {
			return VerifyAndPublishResult{}, fmt.Errorf("reused candidate failed verification: %s", reason)
		}
		findings = append(findings, cand.Findings...)
		coverageComplete = cand.CoverageComplete
	default:
		targetFiles := in.TargetFiles
		if len(targetFiles) == 0 {
			targetFiles = compactTargetFiles(files)
		}
		bundle, err := VerifyTurnBundle(ctx, a.Artifacts, in.TurnID, in.ManifestSHA256, targetFiles)
		if err != nil {
			return VerifyAndPublishResult{}, fmt.Errorf("FACT-10 turn verification failed: %w", err)
		}
		findings = append(findings, bundle.Report.Findings...)
		modelRuns = bundle.Report.ModelRuns
		coverageComplete = true
		for _, entry := range bundle.Manifest.Artifacts {
			if strings.TrimSpace(entry.Name) == "result.json" {
				findingsBlobKey = "result.json"
				findingsSHA256 = strings.TrimSpace(entry.SHA256)
				break
			}
		}
	}

	// Run model-verifier sidecar checks when configured and model runs exist.
	modelVerifierPassed := true
	modelVerifierFailed := false
	modelVerifierReason := ""
	var modelViolations []ModelVerifyReceipt
	if a.ModelVerifier != nil && len(modelRuns) > 0 {
		blobCache := map[string][]byte{}
		for _, mr := range modelRuns {
			if mr.Head != "" && mr.Head != pr.HeadSHA {
				modelVerifierPassed = false
				modelVerifierFailed = true
				modelVerifierReason = "model run head does not match reviewed head_sha"
				break
			}
			blobs, bErr := a.fetchModelBlobs(ctx, in.Owner, in.Repo, pr.HeadSHA, mr, blobCache)
			if bErr != nil {
				modelVerifierPassed = false
				modelVerifierFailed = true
				modelVerifierReason = bErr.Error()
				break
			}
			receipt, vErr := a.ModelVerifier.Verify(ctx, ModelVerifyRequest{
				Head:   pr.HeadSHA,
				Mode:   mr.Mode,
				Config: mr.Config,
				Input:  mr.Input,
				Blobs:  blobs,
			})
			if vErr != nil {
				modelVerifierPassed = false
				modelVerifierFailed = true
				modelVerifierReason = vErr.Error()
				break
			}
			if receipt.Status == "violation" {
				modelVerifierPassed = false
				modelViolations = append(modelViolations, *receipt)
			}
		}
	}

	// Fresh evaluation of invariant policy, human gates, Joe exact-head approval,
	// Semgrep, required CI, and merge-group on the exact pushed head_sha.
	_, weakened := a.evaluateInvariants(ctx, in.Owner, in.Repo, mergeBase, pr.HeadSHA, files)
	semgrepSt := EvaluateSemgrep(a.Policy.Semgrep, pr.HeadSHA, checks, comments)
	reqGreen, pendingChecks := EvaluateRequiredChecks(a.Policy.RequiredChecks, pr.HeadSHA, checks)

	gateRes := EvaluateHumanGates(a.Policy, GateEvalInput{
		Repository:      repoKey,
		HeadSHA:         pr.HeadSHA,
		ChangedPaths:    extractChangedPaths(files),
		Labels:          pr.Labels,
		WeakenedFiles:   weakened,
		SharedHead:      sharedHead,
		GateFindings:    extractGateFindings(findings),
		Reviews:         reviews,
		AuthorWaiver:    in.AuthorApproved,
		AuthorWaiverWho: in.AuthorApprovedReason,
	})

	mergeGroupHead := strings.TrimSpace(in.MergeGroupHead)
	mergeGroupActive := mergeGroupHead != ""
	mergeGroupHeadMatch := !mergeGroupActive || strings.TrimSpace(in.ExpectedHeadSHA) == "" || pr.HeadSHA == strings.TrimSpace(in.ExpectedHeadSHA)

	verdict := ComputeVerdict(VerdictInput{
		Findings:              findings,
		Gate:                  gateRes,
		Semgrep:               semgrepSt,
		ModelVerifierFailed:   modelVerifierFailed,
		ModelVerifierReason:   modelVerifierReason,
		ModelViolations:       modelViolations,
		RequiredChecksGreen:   reqGreen,
		PendingRequiredChecks: pendingChecks,
		MergeGroupActive:      mergeGroupActive,
		MergeGroupHeadMatch:   mergeGroupHeadMatch,
		AuthorApproved:        in.AuthorApproved,
		AuthorApprovedReason:  in.AuthorApprovedReason,
	})

	// HOME-1519-1..3 round classification on later heads.
	var roundBlockers []RoundBlocker
	if in.LastReviewedHeadSHA != "" && in.LastReviewedHeadSHA != pr.HeadSHA {
		var sincePrior *DiffScope
		if priorCmp, err := a.GitHubReader.CompareCommits(ctx, in.Owner, in.Repo, in.LastReviewedHeadSHA, pr.HeadSHA); err == nil {
			sincePrior = NewDiffScope(priorCmp)
		}
		var sinceFirst *DiffScope
		firstHead := in.FirstReviewedHeadSHA
		if firstHead == "" {
			firstHead = in.LastReviewedHeadSHA
		}
		if firstHead == in.LastReviewedHeadSHA {
			sinceFirst = sincePrior
		} else if firstCmp, err := a.GitHubReader.CompareCommits(ctx, in.Owner, in.Repo, firstHead, pr.HeadSHA); err == nil {
			sinceFirst = NewDiffScope(firstCmp)
		}
		priorIDs := make(map[string]bool, len(in.PriorBlockingIDs))
		for _, id := range in.PriorBlockingIDs {
			if id != "" {
				priorIDs[id] = true
			}
		}
		clearedIDs := make(map[string]bool, len(in.ClearedFindingIDs))
		for _, id := range in.ClearedFindingIDs {
			if id != "" {
				clearedIDs[id] = true
			}
		}
		facts := RoundFacts{
			History:         true,
			PriorIDs:        priorIDs,
			ClearedIDs:      clearedIDs,
			ClearedComplete: true,
			Rebase:          sincePrior != nil && sincePrior.Rebased,
			SincePrior:      sincePrior,
			SinceFirst:      sinceFirst,
		}
		rec := BuildRoundRecord(pr.HeadSHA, in.LastReviewedHeadSHA, firstHead, facts, verdict.BlockingFindings, nil)
		if rec != nil {
			roundBlockers = rec.Blockers
		}
	}

	// Save verified code-review candidate_review_v1 findings for future reuse
	// (never verdicts or approvals, and only when coverage is complete and no hold).
	if a.Artifacts != nil && !in.CandidateReused && !in.AuthorApproved && coverageComplete && strings.TrimSpace(in.BasisHash) != "" {
		hasHold := false
		for _, f := range verdict.BlockingFindings {
			if f.Kind == KindHold {
				hasHold = true
				break
			}
		}
		authorApp := pr.AuthorApp
		if authorApp == "" {
			authorApp = pr.Author
		}
		saveErr := a.Artifacts.SaveCandidate(ctx, CandidateReview{
			CandidateID:      in.TurnID,
			BasisHash:        in.BasisHash,
			Repository:       repoKey,
			AuthorApp:        authorApp,
			Branch:           pr.HeadRef,
			CommitSHA:        pr.HeadSHA,
			TreeSHA:          treeSHA,
			MergeBase:        mergeBase,
			RulesDigest:      in.RulesDigest,
			InvariantDigest:  in.InvariantBaseDigest,
			CoverageStatus:   "complete",
			CoverageComplete: true,
			UnresolvedHold:   hasHold,
			FindingsBlobKey:  findingsBlobKey,
			FindingsSHA256:   findingsSHA256,
			Findings:         findings,
			CreatedAt:        a.now(),
		})
		if saveErr == nil {
			candidateSaved = true
		}
	}

	blockingIDs := make([]string, 0, len(verdict.BlockingFindings))
	for _, f := range verdict.BlockingFindings {
		if id := strings.TrimSpace(f.ID); id != "" {
			blockingIDs = append(blockingIDs, id)
		}
	}
	sort.Strings(blockingIDs)
	blockingIDs = slices.Compact(blockingIDs)

	out := VerifyAndPublishResult{
		HeadSHA:             pr.HeadSHA,
		Verdict:             verdict.Verdict,
		Conclusion:          verdict.Conclusion,
		ShadowMode:          shadowMode,
		BlockingCount:       len(verdict.BlockingFindings),
		BlockingIDs:         blockingIDs,
		HumanGatePending:    verdict.HumanGatePending,
		RequiredChecksGreen: reqGreen,
		SemgrepVerified:     semgrepSt.Verified,
		ModelVerifierPassed: modelVerifierPassed,
		RoundBlockers:       roundBlockers,
		CandidateSaved:      candidateSaved,
	}

	// STRICT SHADOW MODE BOUNDARY: zero GitHub writes and zero tracker writes!
	if shadowMode {
		diffRec := ComputeShadowDiff(ShadowComparisonInput{
			Repository:       repoKey,
			PRNumber:         in.PRNumber,
			HeadSHA:          pr.HeadSHA,
			BasisHash:        in.BasisHash,
			CheckName:        a.checkName(),
			V2Verdict:        verdict,
			SharedHead:       sharedHead,
			MergeGroupActive: mergeGroupActive,
			RoundBlockers:    roundBlockers,
			V1CheckRuns:      checks,
			Now:              a.now(),
		})
		out.ShadowParityMatch = diffRec.ParityMatch
		if a.Artifacts != nil {
			diffID, err := a.Artifacts.RecordShadowDiff(ctx, diffRec)
			if err != nil {
				return VerifyAndPublishResult{}, fmt.Errorf("record shadow diff: %w", err)
			}
			out.ShadowDiffID = diffID
		}
		return out, nil
	}

	// ACTIVE PUBLISHER MODE: final FACT-11 exact-head reread immediately before GitHub write!
	finalPR, err := a.GitHubReader.GetPullRequest(ctx, in.Owner, in.Repo, in.PRNumber)
	if err != nil {
		return VerifyAndPublishResult{}, fmt.Errorf("final exact-head reread before publish: %w", err)
	}
	if finalPR.Closed() || finalPR.HeadSHA != in.ExpectedHeadSHA {
		return VerifyAndPublishResult{
			HeadSHA:        in.ExpectedHeadSHA,
			Verdict:        VerdictSuperseded,
			Conclusion:     ConclusionCancelled,
			Superseded:     true,
			CurrentHeadSHA: finalPR.HeadSHA,
			ShadowMode:     false,
		}, nil
	}

	if a.GitHubWriter == nil {
		return VerifyAndPublishResult{}, errors.New("verify and publish review: GitHubWriter not configured for active publisher mode")
	}

	checkName := a.checkName()
	var latestExistingRun *CheckRun
	for i := range checks {
		c := &checks[i]
		if c.Name == checkName && c.HeadSHA == pr.HeadSHA && c.Status == "completed" {
			if latestExistingRun == nil || c.ID > latestExistingRun.ID {
				latestExistingRun = c
			}
		}
	}
	if latestExistingRun != nil &&
		latestExistingRun.Conclusion == verdict.Conclusion &&
		latestExistingRun.Title == verdict.Title &&
		latestExistingRun.Summary == verdict.Summary {
		out.PublishedCheckRunID = latestExistingRun.ID
	} else {
		now := a.now()
		createdRun, err := a.GitHubWriter.CreateCheckRun(ctx, in.Owner, in.Repo, CheckRunWrite{
			Name:        checkName,
			HeadSHA:     pr.HeadSHA,
			ExternalID:  fmt.Sprintf("%s#%d@%s", repoKey, in.PRNumber, pr.HeadSHA),
			Status:      "completed",
			Conclusion:  verdict.Conclusion,
			StartedAt:   &now,
			CompletedAt: &now,
			Title:       verdict.Title,
			Summary:     verdict.Summary,
		})
		if err != nil {
			return VerifyAndPublishResult{}, fmt.Errorf("publish GitHub check run: %w", err)
		}
		if createdRun != nil {
			out.PublishedCheckRunID = createdRun.ID
		}
	}

	commentBody := fmt.Sprintf("%s\n### %s (`%s`)\n\n%s", reviewCommentMarker, verdict.Title, shortSHA(pr.HeadSHA), verdict.Summary)
	var existingCommentID int64
	for _, c := range comments {
		if strings.Contains(c.Body, reviewCommentMarker) && strings.TrimSpace(c.Body) == strings.TrimSpace(commentBody) {
			existingCommentID = c.ID
			break
		}
	}
	if existingCommentID != 0 {
		out.PublishedCommentID = existingCommentID
	} else {
		commentID, err := a.GitHubWriter.UpsertReviewComment(ctx, in.Owner, in.Repo, in.PRNumber, CommentWrite{
			Marker: reviewCommentMarker,
			Body:   commentBody,
		})
		if err != nil {
			return VerifyAndPublishResult{}, fmt.Errorf("publish GitHub review comment: %w", err)
		}
		out.PublishedCommentID = commentID
	}

	if mergeGroupActive && mergeGroupHead != "" && mergeGroupHead != pr.HeadSHA {
		mgChecks, err := a.GitHubReader.ListCheckRuns(ctx, in.Owner, in.Repo, mergeGroupHead)
		if err != nil {
			return VerifyAndPublishResult{}, fmt.Errorf("list merge-group check runs: %w", err)
		}
		var latestMGRun *CheckRun
		for i := range mgChecks {
			c := &mgChecks[i]
			if c.Name == checkName && c.HeadSHA == mergeGroupHead && c.Status == "completed" {
				if latestMGRun == nil || c.ID > latestMGRun.ID {
					latestMGRun = c
				}
			}
		}

		mgConclusion := ConclusionFailure
		mgTitle := "Queued PR not reviewed"
		mgSummary := fmt.Sprintf("PR #%d's head %s has no passing `%s`, so this merge group cannot merge.", in.PRNumber, shortSHA(pr.HeadSHA), checkName)
		if verdict.Conclusion == ConclusionSuccess {
			mgConclusion = ConclusionSuccess
			mgTitle = "Reviewed in the queued PR"
			mgSummary = fmt.Sprintf("This merge group commit adds PR #%d, whose head %s passed `%s`.", in.PRNumber, shortSHA(pr.HeadSHA), checkName)
		} else if latestMGRun != nil && (latestMGRun.Conclusion == ConclusionSuccess || latestMGRun.Title == "Queued PR no longer passes") {
			mgTitle = "Queued PR no longer passes"
			mgSummary = fmt.Sprintf("PR #%d's head %s no longer passes `%s` (a hold or a newer review), so this merge group cannot merge.", in.PRNumber, shortSHA(pr.HeadSHA), checkName)
		}

		if latestMGRun != nil &&
			latestMGRun.Conclusion == mgConclusion &&
			latestMGRun.Title == mgTitle &&
			latestMGRun.Summary == mgSummary {
			out.PublishedMergeGroupCheckRunID = latestMGRun.ID
		} else {
			now := a.now()
			createdMGRun, err := a.GitHubWriter.CreateCheckRun(ctx, in.Owner, in.Repo, CheckRunWrite{
				Name:        checkName,
				HeadSHA:     mergeGroupHead,
				ExternalID:  fmt.Sprintf("%s#%d@merge-group:%s", repoKey, in.PRNumber, mergeGroupHead),
				Status:      "completed",
				Conclusion:  mgConclusion,
				StartedAt:   &now,
				CompletedAt: &now,
				Title:       mgTitle,
				Summary:     mgSummary,
			})
			if err != nil {
				return VerifyAndPublishResult{}, fmt.Errorf("publish GitHub merge-group check run: %w", err)
			}
			if createdMGRun != nil {
				out.PublishedMergeGroupCheckRunID = createdMGRun.ID
			}
		}
	}
	return out, nil
}

func isNotFoundErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, http.ErrMissingFile) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "HTTP 404") || strings.Contains(strings.ToLower(msg), "not found")
}

func (a *ReviewApplyActivities) fetchModelBlobs(ctx context.Context, owner, repo, headSHA string, mr ModelRun, cache map[string][]byte) (map[string][]byte, error) {
	m, ok := lookupReviewModel(mr.Config)
	if !ok {
		return nil, fmt.Errorf("unknown model config %q", mr.Config)
	}
	if mr.Input != "" && !reviewModelTraceRE.MatchString(mr.Input) {
		return nil, fmt.Errorf("invalid model trace input %q", mr.Input)
	}
	blobs := make(map[string][]byte, 4)
	for _, name := range []string{m.name + ".tla", mr.Config, mr.Input, m.module} {
		if name == "" {
			continue
		}
		repoPath := m.dir + name
		if name == m.module {
			repoPath = "bazel/tla/packs/" + name
		}
		data, hit := cache[repoPath]
		if !hit {
			var err error
			data, err = a.GitHubReader.GetFileContent(ctx, owner, repo, repoPath, headSHA)
			if err != nil {
				return nil, fmt.Errorf("read model input %s at %s: %w", repoPath, headSHA, err)
			}
			cache[repoPath] = data
		}
		blobs[name] = data
	}
	return blobs, nil
}

func (a *ReviewApplyActivities) readBaseRules(ctx context.Context, owner, repo, baseRef string) (map[string][]byte, []RuleExcerpt, error) {
	rulesMap := map[string][]byte{}
	var excerpts []RuleExcerpt
	for _, p := range a.rulesFilePaths() {
		data, err := a.GitHubReader.GetFileContent(ctx, owner, repo, p, baseRef)
		if err != nil {
			if isNotFoundErr(err) {
				continue
			}
			return nil, nil, fmt.Errorf("fetch %s at %s: %w", p, baseRef, err)
		}
		rulesMap[p] = data
		excerpts = append(excerpts, RuleExcerpt{Path: p, Content: string(data)})
	}
	return rulesMap, excerpts, nil
}

func (a *ReviewApplyActivities) evaluateInvariants(ctx context.Context, owner, repo, mergeBase, headSHA string, files []PullRequestFile) (map[string][]byte, []string) {
	invMap := map[string][]byte{}
	if rootInv, err := a.GitHubReader.GetFileContent(ctx, owner, repo, "INVARIANTS.yaml", mergeBase); err == nil {
		invMap["INVARIANTS.yaml"] = rootInv
	}
	var weakened []string
	renamed := map[string]string{}
	for _, f := range files {
		if f.Status == "renamed" && f.PreviousPath != "" {
			renamed[cleanRepoPath(f.PreviousPath)] = cleanRepoPath(f.Path)
		}
	}
	for _, f := range files {
		for _, name := range []string{f.Path, f.PreviousPath} {
			if name == "" || path.Base(name) != "INVARIANTS.yaml" {
				continue
			}
			if _, already := invMap[name]; already {
				continue
			}
			oldData, err := a.GitHubReader.GetFileContent(ctx, owner, repo, name, mergeBase)
			if err != nil {
				oldData = nil
			} else {
				invMap[name] = oldData
			}
			var newData []byte
			present := name == f.Path && f.Status != "removed"
			if present {
				if d, err := a.GitHubReader.GetFileContent(ctx, owner, repo, name, headSHA); err == nil {
					newData = d
				}
			}
			if WeakensInvariants(name, oldData, newData, present, renamed) || (present && (f.Status == "renamed" || f.Status == "copied")) {
				if !slices.Contains(weakened, name) {
					weakened = append(weakened, name)
				}
			}
		}
	}
	return invMap, weakened
}

func filterTrustedComments(policy GatePolicy, comments []Comment) []BasisComment {
	var out []BasisComment
	for _, c := range comments {
		if c.Editor != "" && !strings.EqualFold(c.Editor, c.Author) {
			continue
		}
		if len(policy.TrustedCommenters) > 0 && !containsFold(policy.TrustedCommenters, c.Author) && !containsFold(policy.HumanApprovers, c.Author) {
			continue
		}
		out = append(out, BasisComment{
			ID:     c.ID,
			Author: c.Author,
			Body:   c.Body,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func extractChangedPaths(files []PullRequestFile) []string {
	var out []string
	for _, f := range files {
		if f.Path != "" {
			out = append(out, f.Path)
		}
		if f.PreviousPath != "" && f.PreviousPath != f.Path {
			out = append(out, f.PreviousPath)
		}
	}
	return out
}

func compactTargetFiles(files []PullRequestFile) []string {
	var out []string
	for _, f := range files {
		if f.Status == "removed" {
			continue
		}
		if c := cleanRepoPath(f.Path); c != "" {
			out = append(out, c)
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

func matchingGateLabels(gateLabels, prLabels []string) []string {
	var out []string
	for _, l := range prLabels {
		for _, gl := range gateLabels {
			if strings.EqualFold(l, gl) {
				out = append(out, gl)
			}
		}
	}
	return out
}

func extractGateFindings(findings []Finding) []Finding {
	var out []Finding
	for _, f := range findings {
		if f.ID == HumanGateFindingID {
			out = append(out, f)
		}
	}
	return out
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
