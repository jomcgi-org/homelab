// invariant: HOME-2813-1
// invariant: FACT-9
// invariant: FACT-10
// invariant: FACT-11
// invariant: HOME-121-1
// invariant: HOME-193-1
// invariant: HOME-294-1
// invariant: HOME-1519-1
// invariant: HOME-1519-2
package review

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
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

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
)

const (
	reviewCommentMarker = "<!-- factory-review-v2 -->"

	// patchPath is the combined diff in the workspace of the reviewer.
	patchPath = ".factory-review/pr.patch"

	// helmDiffMarker starts the comment that CI posts from a person's account.
	helmDiffMarker = "<!-- helm-manifest-diff -->"

	// maxTargetFilesBytes leaves room in a 16 KiB payload for its other fields.
	maxTargetFilesBytes = 8 * 1024
)

// ErrorTypeChangedPath is the type of the error for a PR with a path that names no
// file of a repository. Only a new commit can change that.
const ErrorTypeChangedPath = "InvalidChangedPath"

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

// mustViolate says if config has a broken protocol or a witness, which each run
// must catch. pr-checks knows which invariant the run must name.
func mustViolate(config string) bool {
	return strings.Contains(config, "_bug_") || strings.HasSuffix(config, "_witness.cfg")
}

// ReviewApplyActivities implements the privileged review-apply Temporal
// activities that read, stage and publish reviews.
//
// In shadow mode (DefaultShadowMode == true OR input.ShadowMode == true),
// ReviewApplyActivities strictly guarantees ZERO writes to GitHub or trackers.
type ReviewApplyActivities struct {
	GoalTracker       GoalTracker
	GitHubReader      GitHubReader
	GitHubWriter      GitHubWriter
	Artifacts         ArtifactsStore
	ModelVerifier     ModelVerifier
	ClaudeQuota       ClaudeQuota
	Policy            GatePolicy
	CheckName         string
	DefaultShadowMode bool
	ReviewerAtespace  string
	ReviewerTemplate  string
	ReviewerPool      string
	ReviewerModel     string
	ReviewerCLI       string
	// CodeReviewerModel replaces ReviewerModel for a Claude review of a PR that
	// Renovate did not write. Empty: ReviewerModel reviews each PR.
	CodeReviewerModel string
	// CodexFallback reviews while Claude has no quota. Nil: the review waits.
	CodexFallback *CodexFallback
	RulesFiles    []string
	SystemPrompt  string
	// FullCheckout gives the reviewer the whole repository, from BaseRepoDir (a
	// local mirror) or with Tokens (GitHub). Else it gets the changed files only.
	FullCheckout bool
	BaseRepoDir  string
	Tokens       TokenSource
	// Resident keeps a Claude reviewer between the heads of one PR. Nil: each turn
	// has its own actor.
	Resident *ResidentReviewer
	// CandidateCIEnabled starts a turn on a candidate_ci_v1 record of the head,
	// before GitHub has the result of pr-checks.
	CandidateCIEnabled bool
	Now                func() time.Time

	profiles ciProfiles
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

// defaultRulesFiles are the root files that apply to every change.
var defaultRulesFiles = []string{"AGENTS.md", rulesFile}

func (a *ReviewApplyActivities) rulesFilePaths() []string {
	if len(a.RulesFiles) > 0 {
		return a.RulesFiles
	}
	return defaultRulesFiles
}

// basisHash names the input of a review. PrepareReview, StageReviewInputs and
// VerifyAndPublishReview give the same hash for the same PR.
func (a *ReviewApplyActivities) basisHash(in BasisInput, pr *PullRequest, files []PullRequestFile, trusted []BasisComment) string {
	in.ReviewerRole = firstNonEmpty(in.ReviewerRole, "reviewer")
	in.Model = firstNonEmpty(in.Model, a.ReviewerModel, "default")
	in.ReviewerCLI = firstNonEmpty(in.ReviewerCLI, a.ReviewerCLI)
	in.SystemPrompt, in.PromptRevision, in.ModelCheckConfig = a.SystemPrompt, ReviewPromptVersion, BasisModelCheckConfig
	in.Title, in.Body, in.TrustedComments = pr.Title, pr.Body, trusted
	for _, f := range files {
		in.ReviewScope = append(in.ReviewScope, BasisScopeFile{
			Path:         f.Path,
			PreviousPath: f.PreviousPath,
			Status:       f.Status,
			SHA:          f.SHA,
		})
	}
	return ComputeBasisHash(in)
}

// The wait for Claude quota. Another caller can clear a warning before the time
// that the broker names, so a run asks again after maxQuotaWait.
const minQuotaWait, maxQuotaWait = time.Minute, 30 * time.Minute

// quotaRetryAt is when a turn of cli can start. It is zero when that is now.
func (a *ReviewApplyActivities) quotaRetryAt(ctx context.Context, cli, atespace string) time.Time {
	if a.ClaudeQuota == nil || !strings.EqualFold(cli, "claude") {
		return time.Time{}
	}
	now := a.now()
	until := a.ClaudeQuota.ClaudeShedUntil(ctx, atespace)
	if !until.After(now) {
		return time.Time{}
	}
	return now.Add(min(max(until.Sub(now), minQuotaWait), maxQuotaWait))
}

// sharedHead says if another open PR has the head of pr (FACT-11).
func (a *ReviewApplyActivities) sharedHead(ctx context.Context, owner, repo string, pr *PullRequest) (bool, error) {
	open, err := a.GitHubReader.ListOpenPRsForHead(ctx, owner, repo, pr.HeadSHA)
	if err != nil {
		return false, fmt.Errorf("list open PRs of the head: %w", err)
	}
	return slices.ContainsFunc(open, func(number int) bool { return number != pr.Number }), nil
}

// CheckAuthorshipWaiver checks the current head even when the policy requires
// a model review of a maintainer's pull request. It is a package function so
// Temporal does not register it as an activity on ReviewApplyActivities.
func CheckAuthorshipWaiver(ctx context.Context, a *ReviewApplyActivities, owner, repo string, pr *PullRequest) (bool, error) {
	if !containsFold(a.Policy.HumanApprovers, pr.Author) {
		return false, nil
	}
	shared, err := a.sharedHead(ctx, owner, repo, pr)
	if err != nil {
		return false, err
	}
	waived, _, err := a.evalAuthorshipWaiver(ctx, owner, repo, pr, shared)
	return waived, err
}

// evalAuthorshipWaiver reads the evidence of the authorship of pr from GitHub and
// evaluates it for the head of pr (FACT-11). It returns the reason of a waiver.
// It reads nothing for a PR that the facts of pr already exclude, such as a PR of
// a bot, a fork, a Renovate branch or a held PR.
func (a *ReviewApplyActivities) evalAuthorshipWaiver(ctx context.Context, owner, repo string, pr *PullRequest, sharedHead bool) (bool, string, error) {
	if pr.Draft || pr.Closed() || sharedHead ||
		len(matchingGateLabels(a.Policy.HumanGateLabels, pr.Labels)) > 0 ||
		!containsFold(a.Policy.HumanApprovers, pr.Author) ||
		!strings.EqualFold(pr.HeadRepo, owner+"/"+repo) ||
		pr.HeadRef == "" || pr.HeadSHA == "" || strings.HasPrefix(strings.ToLower(pr.HeadRef), "renovate/") {
		return false, "", nil
	}
	commits, commitsErr := a.GitHubReader.ListPullRequestCommits(ctx, owner, repo, pr.Number, pr.HeadSHA)
	refActivity, activityErr := a.GitHubReader.ListHeadRefActivity(ctx, owner, repo, pr.HeadRef)
	renovateCfg, configErr := a.GitHubReader.GetFileContent(ctx, owner, repo, "renovate.json", pr.BaseRef)
	if isNotFoundErr(configErr) {
		configErr = nil
	}
	// A read that GitHub refuses gives no evidence. Any other error is an outage,
	// also when GitHub refuses another read.
	refused := false
	for _, err := range []error{commitsErr, activityErr, configErr} {
		if err != nil && !errors.Is(err, conflict.ErrRefused) {
			return false, "", fmt.Errorf("read the evidence of the authorship: %w", err)
		}
		refused = refused || err != nil
	}
	if refused {
		return false, "", nil
	}
	ok, reason := EvaluateAuthorshipWaiver(a.Policy, AuthorApprovedInput{
		Repository:     owner + "/" + repo,
		PR:             *pr,
		RenovateConfig: renovateCfg,
		Commits:        commits,
		RefActivity:    refActivity,
		SharedHead:     sharedHead,
		HasGateLabel:   len(matchingGateLabels(a.Policy.HumanGateLabels, pr.Labels)) > 0,
	})
	return ok, reason, nil
}

// verifiedAuthor names the maintainer of pr for the prompt and the basis hash when
// the authorship holds.
func verifiedAuthor(pr *PullRequest, authorWaiver bool) string {
	if !authorWaiver {
		return ""
	}
	return pr.Author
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
	resolvedPool := firstNonEmpty(in.PoolKey, a.ReviewerPool)

	repoKey := in.Owner + "/" + in.Repo
	pr, err := a.GitHubReader.GetPullRequest(ctx, in.Owner, in.Repo, in.PRNumber)
	if err != nil {
		return PrepareReviewResult{}, fmt.Errorf("reread PR %s#%d: %w", repoKey, in.PRNumber, err)
	}

	primary := a.configuredReviewer(in, pr.Author)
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
		UpdatedAt:        pr.UpdatedAt,
		ReviewerAtespace: resolvedAtespace,
		ReviewerPool:     resolvedPool,
	}
	use := func(r reviewer, basis string) {
		res.ReviewerTemplate, res.ReviewerModel, res.ReviewerCLI, res.BasisHash = r.template, r.model, r.cli, basis
	}
	use(primary, "")

	if pr.Closed() {
		res.Action = ActionSkipClosed
		return res, nil
	}
	if pr.Draft {
		res.Action = ActionSkipDraft
		return res, nil
	}
	if !a.Policy.InScope(repoKey, pr) {
		res.Action = ActionSkipScope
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
	if a.Policy.splitReason(files) != "" {
		res.Action = ActionSplit
		return res, nil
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
	mergeBase, err := a.reviewMergeBase(ctx, in.Owner, in.Repo, pr)
	if err != nil {
		return PrepareReviewResult{}, err
	}
	res.MergeBase = mergeBase

	treeSHA, err := a.GitHubReader.GetCommitTree(ctx, in.Owner, in.Repo, pr.HeadSHA)
	if err != nil {
		return PrepareReviewResult{}, fmt.Errorf("get commit tree: %w", err)
	}
	res.TreeSHA = treeSHA

	res.SharedHead, err = a.sharedHead(ctx, in.Owner, in.Repo, pr)
	if err != nil {
		return PrepareReviewResult{}, err
	}

	// Read authoritative base-branch rules & merge-base invariant files (FACT-9).
	rulesMap, _, err := a.readBaseRules(ctx, in.Owner, in.Repo, pr.BaseRef, files)
	if err != nil {
		return PrepareReviewResult{}, baseRulesError(err)
	}
	res.RulesDigest = ComputeDigest(rulesMap)

	invBaseMap, weakened, err := a.evaluateInvariants(ctx, in.Owner, in.Repo, mergeBase, pr.HeadSHA, files)
	if err != nil {
		return PrepareReviewResult{}, err
	}
	res.InvariantBaseDigest = ComputeDigest(invBaseMap)

	// Evaluate Semgrep evidence (HOME-121-1).
	semgrepSt := EvaluateSemgrep(a.Policy.Semgrep, pr.HeadSHA, checks, comments)
	res.SemgrepVerified = semgrepSt.Verified
	res.SemgrepDigest = semgrepSt.Digest
	res.SemgrepUnavailableReason = semgrepSt.UnavailableReason

	// Evaluate required checks & merge group.
	ciChecks := appChecks(checks, a.Policy.RequiredCheckAppID)
	reqGreen, pendingChecks := EvaluateRequiredChecks(a.Policy.RequiredChecks, pr.HeadSHA, ciChecks)
	res.RequiredChecksGreen = reqGreen
	res.PendingRequiredChecks = pendingChecks
	if strings.TrimSpace(in.MergeGroupHead) != "" {
		res.MergeGroupActive = true
		res.MergeGroupHeadSHA = strings.TrimSpace(in.MergeGroupHead)
	}

	// The authorship can clear a gate, and it decides which rules the review
	// follows (HOME-3488).
	authorWaiver, authorWaiverReason, err := a.evalAuthorshipWaiver(ctx, in.Owner, in.Repo, pr, res.SharedHead)
	if err != nil {
		return PrepareReviewResult{}, err
	}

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

	// The authorship skips the model review only when the policy enables that, no
	// hold needs an APPROVED review, and Semgrep is off or verified.
	if a.Policy.AuthorApprovedEnabled && authorWaiver && !gateRes.ReviewRequired && (a.Policy.Semgrep == nil || semgrepSt.Verified) {
		res.AuthorApproved = true
		res.AuthorApprovedReason = authorWaiverReason
	}
	res.HumanGateNeeded = gateRes.Needed
	res.HumanGatePaths = gateRes.Paths
	res.HumanGateLabels = gateRes.Labels
	res.HumanGateCleared = gateRes.Needed && gateRes.Cleared
	res.JoeExactHeadApproved = gateRes.JoeExactHeadApproved
	res.JoeApprover = gateRes.Approver

	if in.LastReviewedHeadSHA == "" {
		res.RoundPhase = "first"
	} else {
		res.RoundPhase = "later"
	}

	// Filter trusted comments in ID order for basis_hash and prompt.
	talk := NewDiscussion(a.Policy, comments, pr.HeadSHA)
	trusted, prior := talk.Trusted, talk.prior

	// Build canonical candidate_review_v1 basis_hash. Each reviewer has its own.
	basis := func(r reviewer) string {
		return a.basisHash(BasisInput{
			Binding:                  in.Binding,
			Repository:               repoKey,
			ReviewerRole:             in.ReviewerRole,
			Model:                    r.model,
			ReviewerCLI:              r.cli,
			RulesDigest:              res.RulesDigest,
			MergeBaseInvariantDigest: res.InvariantBaseDigest,
			PriorFindings:            basisPriorFindings(prior.Open),
			VerifiedAuthor:           verifiedAuthor(pr, authorWaiver),
		}, pr, files, trusted)
	}
	primaryBasis := basis(primary)
	use(primary, primaryBasis)

	res.TargetFiles = payloadFiles(compactTargetFiles(files))

	if res.AuthorApproved {
		res.Action = ActionAuthorApproved
		return res, nil
	}

	goal, err := a.readGoal(ctx, in.Owner, in.Repo, pr, files)
	if err != nil {
		return PrepareReviewResult{}, err
	}
	res.GoalDigest = goal.digest

	// Check candidate_review_v1 cache and independently validate all reuse preconditions.
	reuse := func(basisHash string) (bool, error) {
		if a.Artifacts == nil || basisHash == "" {
			return false, nil
		}
		cand, found, err := a.Artifacts.FetchCandidate(ctx, basisHash)
		if err != nil {
			return false, fmt.Errorf("fetch candidate: %w", err)
		}
		if !found || cand.id() == in.RejectedReviewID {
			return false, nil
		}
		authorApp := pr.AuthorApp
		if authorApp == "" {
			authorApp = pr.Author
		}
		ok, rejectReason := ValidateCandidateReuse(cand, ReuseExpectation{
			BasisHash:       basisHash,
			Repository:      repoKey,
			AuthorApp:       authorApp,
			Branch:          pr.HeadRef,
			CommitSHA:       pr.HeadSHA,
			TreeSHA:         treeSHA,
			MergeBase:       mergeBase,
			RulesDigest:     res.RulesDigest,
			InvariantDigest: res.InvariantBaseDigest,
		})
		if !ok {
			res.CandidateRejectReason = rejectReason
			return false, nil
		}
		res.CandidateReused, res.ReusedCandidateID, res.Action = true, cand.id(), ActionReuse
		return true, nil
	}
	reused, err := reuse(primaryBasis)
	if err != nil {
		return PrepareReviewResult{}, err
	}
	// A head that the fallback reviewed needs no second review when Claude has
	// quota again.
	fallback, hasFallback := a.fallbackReviewer(in, primary, files)
	fallbackBasis := ""
	if !reused && hasFallback {
		fallbackBasis = basis(fallback)
		reused, err = reuse(fallbackBasis)
		if err != nil {
			return PrepareReviewResult{}, err
		}
		if reused {
			use(fallback, fallbackBasis)
		}
	}
	if reused && res.GoalDigest == "" {
		return res, nil
	}
	if slices.Contains(res.PendingRequiredChecks, candidateCICheck) {
		if ci := a.attestedCI(ctx, in.Owner, in.Repo, CandidateCIKey{
			Repository: repoKey, MergeBase: mergeBase, HeadSHA: pr.HeadSHA, TreeSHA: treeSHA,
		}, ciChecks); ci != nil {
			res.CandidateCIAttestationID = ci.AttestationID
			res.PendingRequiredChecks = slices.DeleteFunc(res.PendingRequiredChecks, func(name string) bool { return name == candidateCICheck })
		}
	}
	// A stored code review can still need a goal turn. Check the quota and
	// holds for the reviewer whose turn would run.
	res.QuotaRetryAt = a.quotaRetryAt(ctx, res.ReviewerCLI, resolvedAtespace)
	if !reused {
		res.Action = ActionReview
		if hasFallback && a.codexTakesOver(ctx, in.TurnBasisHash, primaryBasis, fallbackBasis, res.QuotaRetryAt) {
			use(fallback, fallbackBasis)
			res.QuotaRetryAt = time.Time{}
		}
	}
	used := reviewer{template: res.ReviewerTemplate, model: res.ReviewerModel, cli: res.ReviewerCLI}
	if res.Resident = a.residentTurn(in, used, pr, files); res.Resident != nil {
		plan, err := a.planDelta(ctx, in.Coverage, deltaScope{
			owner: in.Owner, repo: in.Repo, pr: pr, files: files,
			mergeBase: mergeBase, rules: res.RulesDigest, invariants: res.InvariantBaseDigest,
			prior: prior, model: used.model, cli: used.cli,
		})
		if err != nil {
			return PrepareReviewResult{}, err
		}
		if plan != nil {
			// A lost actor needs the archive of its session.
			_, found, err := plan.readSession(ctx, a.Artifacts, *in.Coverage)
			if err != nil {
				return PrepareReviewResult{}, err
			}
			if found {
				res.Resident.SessionID, res.TargetFiles = plan.record.SessionID, payloadFiles(plan.required)
			}
		}
	}
	if !in.ShadowMode && !a.DefaultShadowMode {
		res.Passes = a.passes(checks, pr.HeadSHA)
		for _, group := range mergeGroups(in.MergeGroupHead, in.EarlierGroups) {
			if res.Passes {
				break
			}
			groupChecks, err := a.GitHubReader.ListCheckRuns(ctx, in.Owner, in.Repo, group)
			if err != nil && !errors.Is(err, conflict.ErrRefused) {
				return PrepareReviewResult{}, fmt.Errorf("list merge-group check runs: %w", err)
			}
			res.Passes = a.passes(groupChecks, group)
		}
	}
	return res, nil
}

// payloadFiles leaves out a list that does not fit into a payload.
func payloadFiles(files []string) []string {
	if len(strings.Join(files, `","`)) > maxTargetFilesBytes {
		return nil
	}
	return files
}

// mergeGroups are the commits of all merge groups that get the check of the PR.
func mergeGroups(last string, earlier []string) []string {
	if last = strings.TrimSpace(last); last == "" {
		return nil
	}
	return append([]string{last}, earlier...)
}

// latestCheck is the last completed review check of a commit.
func (a *ReviewApplyActivities) latestCheck(checks []CheckRun, sha string) *CheckRun {
	var latest *CheckRun
	for i := range checks {
		c := &checks[i]
		if a.Policy.ReviewAppID != 0 && (c.IsStatus || c.AppID != a.Policy.ReviewAppID) {
			continue
		}
		if c.Name == a.checkName() && c.HeadSHA == sha && c.Status == "completed" && (latest == nil || c.ID > latest.ID) {
			latest = c
		}
	}
	return latest
}

func (a *ReviewApplyActivities) passes(checks []CheckRun, sha string) bool {
	c := a.latestCheck(checks, sha)
	return c != nil && c.Conclusion == ConclusionSuccess
}

// groupIsGone says that GitHub refused the commit of a merge group, because the
// group ended. GitHub can show the commit of a new group late, so only the last
// attempt of the activity believes it.
func groupIsGone(ctx context.Context, sha string, err error) bool {
	if !errors.Is(err, conflict.ErrRefused) {
		return false
	}
	if activity.IsActivity(ctx) {
		if activity.GetInfo(ctx).Attempt < PublishAttempts {
			return false
		}
		activity.GetLogger(ctx).Warn("GitHub does not have the merge group commit, so it gets no review check", "merge_group_head", sha, "error", err)
	}
	return true
}

// StageReviewInputs rereads authoritative PR metadata, base-branch rules, and
// trusted comments, renders the PR-independent prompt.md (omitting PR number,
// URL, and pull ref), and stages it into factory-artifacts for an already-reserved
// turn grant.
func (a *ReviewApplyActivities) StageReviewInputs(ctx context.Context, in StageReviewInputsInput) (StageReviewInputsResult, error) {
	return a.stageInputs(ctx, in, false)
}

// StageGoalInputs stages the private prompt on the goal turn's own grant.
func (a *ReviewApplyActivities) StageGoalInputs(ctx context.Context, in StageReviewInputsInput) (StageReviewInputsResult, error) {
	return a.stageInputs(ctx, in, true)
}

func (a *ReviewApplyActivities) stageInputs(ctx context.Context, in StageReviewInputsInput, goalTurn bool) (StageReviewInputsResult, error) {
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
	if !a.Policy.InScope(repoKey, pr) {
		return StageReviewInputsResult{HeadSHA: pr.HeadSHA, Superseded: true}, nil
	}
	if expected := strings.TrimSpace(in.ExpectedHeadSHA); expected != "" && pr.HeadSHA != expected {
		return StageReviewInputsResult{HeadSHA: pr.HeadSHA, Superseded: true}, nil
	}

	files, err := a.GitHubReader.ListPullRequestFiles(ctx, in.Owner, in.Repo, in.PRNumber)
	if err != nil {
		return StageReviewInputsResult{}, fmt.Errorf("list PR files: %w", err)
	}
	if a.Policy.splitReason(files) != "" {
		return StageReviewInputsResult{HeadSHA: pr.HeadSHA, Superseded: true}, nil
	}
	mergeBase, err := a.reviewMergeBase(ctx, in.Owner, in.Repo, pr)
	if err != nil {
		return StageReviewInputsResult{}, err
	}

	cli := firstNonEmpty(in.ReviewerCLI, a.ReviewerCLI)
	if goalTurn {
		goal, err := a.readGoal(ctx, in.Owner, in.Repo, pr, files)
		if err != nil {
			return StageReviewInputsResult{}, err
		}
		if goal.issue == nil || goal.digest != in.GoalDigest {
			return StageReviewInputsResult{HeadSHA: pr.HeadSHA, Superseded: true}, nil
		}
		goal.prompt.ReviewerCLI = cli
		if _, err := a.stageWorkspace(ctx, in.TurnID, "", cli, in.Owner, in.Repo, pr, mergeBase, files); err != nil {
			return StageReviewInputsResult{}, err
		}
		prompt := BuildGoalPrompt(*goal.issue, goal.prompt)
		if _, err := a.Artifacts.PutInput(ctx, in.TurnID, "prompt.md", []byte(prompt), "text/markdown; charset=utf-8"); err != nil {
			return StageReviewInputsResult{}, errors.New("cannot stage the private goal prompt")
		}
		return StageReviewInputsResult{
			HeadSHA:      pr.HeadSHA,
			QuotaRetryAt: a.quotaRetryAt(ctx, cli, firstNonEmpty(in.ReviewerAtespace, a.ReviewerAtespace)),
		}, nil
	}

	comments, err := a.GitHubReader.ListPullRequestComments(ctx, in.Owner, in.Repo, in.PRNumber)
	if err != nil {
		return StageReviewInputsResult{}, fmt.Errorf("list PR comments: %w", err)
	}
	rulesMap, rulesExcerpts, err := a.readBaseRules(ctx, in.Owner, in.Repo, pr.BaseRef, files)
	if err != nil {
		return StageReviewInputsResult{}, baseRulesError(err)
	}
	rulesDigest := ComputeDigest(rulesMap)
	talk := NewDiscussion(a.Policy, comments, pr.HeadSHA)
	trusted, prior := talk.Trusted, talk.prior

	authorWaiver, err := CheckAuthorshipWaiver(ctx, a, in.Owner, in.Repo, pr)
	if err != nil {
		return StageReviewInputsResult{}, err
	}
	author := verifiedAuthor(pr, authorWaiver)

	quotaRetryAt := a.quotaRetryAt(ctx, cli, firstNonEmpty(in.ReviewerAtespace, a.ReviewerAtespace))
	if in.Request > 1 && !quotaRetryAt.IsZero() {
		// The prompt wakes the actor, and then the model starts.
		return StageReviewInputsResult{HeadSHA: pr.HeadSHA, QuotaRetryAt: quotaRetryAt}, nil
	}
	plan, err := a.planDelta(ctx, in.Coverage, deltaScope{
		owner: in.Owner, repo: in.Repo, pr: pr, files: files,
		mergeBase: mergeBase, rules: rulesDigest, invariants: in.InvariantBaseDigest,
		prior: prior, model: firstNonEmpty(in.ReviewerModel, a.ReviewerModel), cli: cli,
	})
	if err != nil {
		return StageReviewInputsResult{}, err
	}
	if in.Request <= 1 && in.Coverage != nil && plan == nil {
		// The assignment of the first turn names a session and its files, and they no
		// longer hold. The next PrepareReview makes a new assignment.
		return StageReviewInputsResult{HeadSHA: pr.HeadSHA, Superseded: true}, nil
	}
	// The reviewer of the first turn gets its files from the assignment.
	dir, targets := activities.RequestDir(in.Request), compactTargetFiles(files)
	var delta *PromptDelta
	if plan != nil {
		delta, targets = &PromptDelta{Since: plan.record.HeadSHA, Diff: plan.diff, Required: plan.required}, plan.required
	}

	promptText := BuildReviewPrompt(PromptInput{
		ReviewerCLI:     cli,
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
		PriorFindings:   prior.Open,
		VerifiedAuthor:  author,
		Resident:        in.Resident,
		Delta:           delta,
	})
	stagedInputs, err := a.stageWorkspace(ctx, in.TurnID, dir, cli, in.Owner, in.Repo, pr, mergeBase, files)
	if err != nil {
		return StageReviewInputsResult{}, err
	}
	put := func(name string, data []byte, contentType string) error {
		ref, err := a.Artifacts.PutInput(ctx, in.TurnID, name, data, contentType)
		if err != nil {
			return fmt.Errorf("stage %s: %w", name, err)
		}
		stagedInputs = append(stagedInputs, ref)
		return nil
	}
	if dir != "" {
		raw, err := json.Marshal(targets)
		if err != nil {
			return StageReviewInputsResult{}, err
		}
		if err := put(dir+"target_files.json", raw, "application/json"); err != nil {
			return StageReviewInputsResult{}, err
		}
	} else if plan != nil {
		session, found, err := plan.readSession(ctx, a.Artifacts, *in.Coverage)
		if err != nil {
			return StageReviewInputsResult{}, err
		}
		if !found {
			return StageReviewInputsResult{}, errors.New("stage review inputs: the archived session is gone")
		}
		if err := put(sessionBlob, session, "application/gzip"); err != nil {
			return StageReviewInputsResult{}, err
		}
	}
	// The prompt is last: a comment or the rules can change before a retry, and
	// factory-artifacts refuses another prompt for the same turn. It also starts the
	// turn of a parked actor.
	if err := put(dir+"prompt.md", []byte(promptText), "text/markdown; charset=utf-8"); err != nil {
		return StageReviewInputsResult{}, err
	}
	coverage := in.Coverage
	if plan == nil {
		coverage = nil
	}

	return StageReviewInputsResult{
		HeadSHA: pr.HeadSHA,
		BasisHash: a.basisHash(BasisInput{
			Binding:                  in.Binding,
			Repository:               repoKey,
			ReviewerRole:             in.ReviewerRole,
			Model:                    in.ReviewerModel,
			ReviewerCLI:              cli,
			RulesDigest:              rulesDigest,
			MergeBaseInvariantDigest: in.InvariantBaseDigest,
			PriorFindings:            basisPriorFindings(prior.Open),
			VerifiedAuthor:           author,
		}, pr, files, trusted),
		RulesDigest:     rulesDigest,
		QuotaRetryAt:    quotaRetryAt,
		StagedInputs:    stagedInputs,
		PromptInputName: dir + "prompt.md",
		Coverage:        coverage,
	}, nil
}

// combinedPatch joins the diffs of the files, in the order of their paths.
func combinedPatch(files []PullRequestFile) string {
	sorted := slices.Clone(files)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
	var b strings.Builder
	for _, f := range sorted {
		if p := strings.TrimSpace(normalizeLineEndings(f.Patch)); p != "" {
			fmt.Fprintf(&b, "diff --git a/%s b/%s\n%s\n\n", f.Path, f.Path, p)
		}
	}
	return b.String()
}

// ownsReviewDir says if a change has its own .factory-review. The workspace then
// has the files of the change there, and a symbolic link can be one of them. So
// the generated pr.patch must not go into that workspace.
func ownsReviewDir(files []PullRequestFile) bool {
	return slices.ContainsFunc(files, func(f PullRequestFile) bool {
		return f.Path == ".factory-review" || strings.HasPrefix(f.Path, ".factory-review/")
	})
}

// PatchArchive is an untracked.tar.gz with .factory-review/pr.patch alone, for a
// reviewer with a checkout. It is empty for a change without a diff or one that
// touches .factory-review.
func PatchArchive(files []PullRequestFile) ([]byte, error) {
	if ownsReviewDir(files) {
		return nil, nil
	}
	// turn-agent takes an archive of 8 MiB.
	const maxPatchBytes = 6 * 1024 * 1024
	patch := combinedPatch(files)
	if patch == "" {
		return nil, nil
	}
	if len(patch) > maxPatchBytes {
		patch = strings.ToValidUTF8(patch[:maxPatchBytes], "") + "\n... (cut; read the files in /workspace)\n"
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	hdr := &tar.Header{Name: patchPath, Mode: 0o644, Size: int64(len(patch)), ModTime: time.Unix(0, 0).UTC()}
	if err := tw.WriteHeader(hdr); err != nil {
		return nil, err
	}
	if _, err := tw.Write([]byte(patch)); err != nil {
		return nil, err
	}
	if err := errors.Join(tw.Close(), gz.Close()); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// buildReviewWorkspaceArchive packs the changed files and their diffs, for a
// reviewer without the repository.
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
		if f.Status == "removed" {
			continue
		}
		clean := cleanRepoPath(f.Path)
		if clean == "" {
			continue
		}
		data, err := a.GitHubReader.GetFileContent(ctx, owner, repo, clean, headSHA)
		if isNotFoundErr(err) {
			continue
		}
		if err == nil {
			err = addEntry(clean, data)
		}
		if err != nil {
			_ = tw.Close()
			_ = gz.Close()
			return nil, err
		}
	}

	if patch := combinedPatch(files); patch != "" && !ownsReviewDir(files) {
		if err := addEntry(patchPath, []byte(patch)); err != nil {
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
	superseded := VerifyAndPublishResult{
		HeadSHA:        in.ExpectedHeadSHA,
		Verdict:        VerdictSuperseded,
		Conclusion:     ConclusionCancelled,
		Superseded:     true,
		CurrentHeadSHA: pr.HeadSHA,
		ShadowMode:     shadowMode,
	}
	if !a.Policy.InScope(repoKey, pr) || pr.HeadSHA != in.ExpectedHeadSHA {
		return superseded, nil
	}

	files, err := a.GitHubReader.ListPullRequestFiles(ctx, in.Owner, in.Repo, in.PRNumber)
	if err != nil {
		return VerifyAndPublishResult{}, fmt.Errorf("list PR files: %w", err)
	}
	comments, err := a.GitHubReader.ListPullRequestComments(ctx, in.Owner, in.Repo, in.PRNumber)
	if err != nil {
		return VerifyAndPublishResult{}, fmt.Errorf("list PR comments: %w", err)
	}
	checks, err := a.GitHubReader.ListCheckRuns(ctx, in.Owner, in.Repo, pr.HeadSHA)
	if err != nil {
		return VerifyAndPublishResult{}, fmt.Errorf("list check runs: %w", err)
	}
	pub := publication{pr: pr, files: files, comments: comments, checks: checks, state: readReviewState(comments)}
	// A policy change or a new base can change the budget on the same head.
	// A split never consumes a report or replaces the last complete review.
	if reason := a.Policy.splitReason(files); reason != "" {
		verdict := VerdictResult{Verdict: VerdictChangesRequested, Conclusion: ConclusionFailure, Title: "Split this PR", Summary: reason}
		return a.publish(ctx, in, pub, verdict, VerifyAndPublishResult{
			HeadSHA: pr.HeadSHA, UpdatedAt: pr.UpdatedAt, ShadowMode: shadowMode,
			Split: true, Verdict: verdict.Verdict, Conclusion: verdict.Conclusion,
		})
	}
	if in.Split || (in.AuthorApproved && !a.Policy.AuthorApprovedEnabled) {
		return superseded, nil
	}
	reviews, err := a.GitHubReader.ListPullRequestReviews(ctx, in.Owner, in.Repo, in.PRNumber)
	if err != nil {
		return VerifyAndPublishResult{}, fmt.Errorf("list PR reviews: %w", err)
	}
	mergeBase, err := a.reviewMergeBase(ctx, in.Owner, in.Repo, pr)
	if err != nil {
		return VerifyAndPublishResult{}, err
	}
	treeSHA, err := a.GitHubReader.GetCommitTree(ctx, in.Owner, in.Repo, pr.HeadSHA)
	if err != nil {
		return VerifyAndPublishResult{}, fmt.Errorf("get commit tree: %w", err)
	}
	sharedHead, err := a.sharedHead(ctx, in.Owner, in.Repo, pr)
	if err != nil {
		return VerifyAndPublishResult{}, err
	}

	// The turn can take hours, so read the authorship of the head again. A push of
	// another account or a hold since then gives another basis hash.
	authorWaiver, authorWaiverReason := in.AuthorApproved, in.AuthorApprovedReason
	if !in.AuthorApproved {
		authorWaiver, authorWaiverReason, err = a.evalAuthorshipWaiver(ctx, in.Owner, in.Repo, pr, sharedHead)
		if err != nil {
			return VerifyAndPublishResult{}, err
		}
	}

	invariants, weakened, err := a.evaluateInvariants(ctx, in.Owner, in.Repo, mergeBase, pr.HeadSHA, files)
	if err != nil {
		return VerifyAndPublishResult{}, err
	}

	// The PR, and its rules on the base branch (FACT-9), can change after the
	// reviewer read them. The check speaks about both as they are now, so this
	// reads them again and does not use the digests of the input.
	prior := pub.state.prior(pr.HeadSHA)
	var rulesDigest, invariantDigest string
	if in.BasisHash != "" && !in.AuthorApproved {
		rules, _, err := a.readBaseRules(ctx, in.Owner, in.Repo, pr.BaseRef, files)
		if err != nil {
			return VerifyAndPublishResult{}, baseRulesError(err)
		}
		rulesDigest, invariantDigest = ComputeDigest(rules), ComputeDigest(invariants)
		if in.BasisHash != a.basisHash(BasisInput{
			Binding:                  in.Binding,
			Repository:               repoKey,
			ReviewerRole:             in.ReviewerRole,
			Model:                    in.ReviewerModel,
			ReviewerCLI:              in.ReviewerCLI,
			RulesDigest:              rulesDigest,
			MergeBaseInvariantDigest: invariantDigest,
			PriorFindings:            basisPriorFindings(prior.Open),
			VerifiedAuthor:           verifiedAuthor(pr, authorWaiver),
		}, pr, files, filterTrustedComments(a.Policy, comments)) {
			return superseded, nil
		}
	}

	complete := in.NoReport == "" && !in.AuthorApproved && !in.GateOnly
	var goal goalInput
	if complete {
		goal, err = a.readGoal(ctx, in.Owner, in.Repo, pr, files)
		if err != nil {
			return VerifyAndPublishResult{}, err
		}
		if goal.digest != in.GoalDigest {
			return superseded, nil
		}
	}

	// Obtain findings either from authorApproved skip, validated candidate reuse,
	// or FACT-10 verified turn bundle.
	var findings []Finding
	var previous []PreviousAccount
	var modelRuns []ModelRun
	var candidateSaved bool
	reviewTurn, reviewDir := in.TurnID, wakeDir(in.ManifestKey)
	var findingsBlobKey string
	var findingsSHA256 string
	var noReport string
	var coverage *CoverageRef

	switch {
	case in.NoReport != "":
		noReport = fmt.Sprintf("The last reviews gave no complete report: %s\n\nThe next review starts after %s. A new commit, or a new title or description, starts one at once.",
			in.NoReport, in.NextTurnAt.UTC().Format("2006-01-02 15:04 UTC"))
	case in.AuthorApproved, in.GateOnly:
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
		ok, _ := ValidateCandidateReuse(cand, ReuseExpectation{
			BasisHash:       in.BasisHash,
			Repository:      repoKey,
			AuthorApp:       authorApp,
			Branch:          pr.HeadRef,
			CommitSHA:       pr.HeadSHA,
			TreeSHA:         treeSHA,
			MergeBase:       mergeBase,
			RulesDigest:     rulesDigest,
			InvariantDigest: invariantDigest,
		})
		if !found || !ok {
			return superseded, nil // the stored review expired
		}
		// Reuse has no new turn grant. Write beside the original result,
		// including its wake directory for a resident reviewer.
		reviewTurn, reviewDir = cand.CandidateID, path.Dir(cand.FindingsBlobKey)
		findings = slices.DeleteFunc(slices.Clone(cand.Findings), goalFinding)
		previous, modelRuns = cand.Previous, cand.ModelRuns
	default:
		scope := deltaScope{
			owner: in.Owner, repo: in.Repo, pr: pr, files: files,
			mergeBase: mergeBase, rules: rulesDigest, invariants: invariantDigest,
			prior: prior, model: firstNonEmpty(in.ReviewerModel, a.ReviewerModel), cli: firstNonEmpty(in.ReviewerCLI, a.ReviewerCLI),
		}
		plan, err := a.planDelta(ctx, in.Coverage, scope)
		if err != nil {
			return VerifyAndPublishResult{}, err
		}
		dir := reviewDir
		bundle, err := verifyTurnBundle(ctx, a.Artifacts, in.TurnID, dir, in.ManifestSHA256, func(m TurnManifest) []string {
			if !plan.resumedBy(m) {
				plan = nil // another session did not read the files of the last head
				return compactTargetFiles(files)
			}
			return plan.required
		})
		if err == nil {
			err = bundle.CheckCommit(pr.HeadSHA, treeSHA)
		}
		var covered []string
		if err == nil {
			covered, err = plan.covered(files, bundle.Coverage.InspectedFiles)
		}
		if err != nil {
			return VerifyAndPublishResult{}, rejects(fmt.Errorf("FACT-10 turn verification failed: %w", err))
		}
		if in.Resident {
			if coverage, err = a.saveCoverage(ctx, in.TurnID, dir, bundle.Manifest, scope, covered); err != nil {
				return VerifyAndPublishResult{}, err
			}
		}
		findings, previous, modelRuns = bundle.Report.Findings, bundle.Report.Previous, bundle.Report.ModelRuns
		for _, entry := range bundle.Manifest.Artifacts {
			if strings.TrimSpace(entry.Name) == dir+"result.json" {
				findingsBlobKey = dir + "result.json"
				findingsSHA256 = strings.TrimSpace(entry.SHA256)
				break
			}
		}
	}

	// A stored review keeps the findings of its report. Each publish applies the
	// rules for a later head to them.
	changedPaths := extractChangedPaths(files)
	reported := findings
	if complete {
		round := laterRound{prior: prior.Open, cleared: in.ClearedFindingIDs, account: previous, decided: decidedBy(a.Policy, comments)}
		if prior.Head != "" && slices.ContainsFunc(findings, round.lowers) {
			if round.since, err = a.changedSince(ctx, in.Owner, in.Repo, prior.Head, pr, files); err != nil {
				return VerifyAndPublishResult{}, err
			}
		}
		findings = round.settle(findings)
		pub.state = pub.state.after(pr.HeadSHA, findings, a.Policy.ObserveModeLenses, changedPaths)

		// The goal is fresh evidence for this publish only. A retry can use
		// the same code review even if the issue or its verdict changed.
		if goal.issue != nil {
			answer, err := VerifyGoalTurnBundle(ctx, a.Artifacts, in.GoalTurnID, in.GoalManifestSHA256, treeSHA, *goal.issue, goal.prompt)
			if err != nil {
				return VerifyAndPublishResult{}, rejectGoal(err)
			}
			goal.findings, err = GoalFindings(ctx, a.GoalTracker, *goal.issue, goal.prompt, answer)
			if err != nil {
				return VerifyAndPublishResult{}, fmt.Errorf("%w: cannot verify the goal follow-up", errOutage)
			}
		}
		findings = append(findings, goal.findings...)
	}

	// Run model-verifier sidecar checks when configured and model runs exist.
	var modelViolations []ModelVerifyReceipt
	if a.ModelVerifier != nil && len(modelRuns) > 0 {
		verifyCtx, cancel := context.WithTimeout(ctx, defaultModelVerifyTimeout)
		defer cancel()
		blobCache := map[string][]byte{}
		for _, mr := range modelRuns {
			if mr.Head != "" && mr.Head != pr.HeadSHA {
				return VerifyAndPublishResult{}, rejects(errors.New("model run head does not match reviewed head_sha"))
			}
			blobs, err := a.fetchModelBlobs(ctx, in.Owner, in.Repo, pr.HeadSHA, mr, blobCache)
			if err != nil {
				return VerifyAndPublishResult{}, rejects(err)
			}
			receipt, err := a.ModelVerifier.Verify(verifyCtx, ModelVerifyRequest{
				Head:   pr.HeadSHA,
				Mode:   mr.Mode,
				Config: mr.Config,
				Input:  mr.Input,
				Blobs:  blobs,
			})
			if err != nil {
				return VerifyAndPublishResult{}, rejects(err)
			}
			if receipt.Status == "violation" && !mustViolate(mr.Config) {
				modelViolations = append(modelViolations, *receipt)
			}
		}
	}

	// Fresh evaluation of human gates, Joe exact-head approval, Semgrep, required
	// CI, and merge-group on the exact pushed head_sha.
	semgrepSt := EvaluateSemgrep(a.Policy.Semgrep, pr.HeadSHA, checks, comments)
	ciChecks := appChecks(checks, a.Policy.RequiredCheckAppID)
	reqGreen, pendingChecks := EvaluateRequiredChecks(a.Policy.RequiredChecks, pr.HeadSHA, ciChecks)
	if len(in.PendingGates) > 0 {
		reqGreen, pendingChecks = false, append(pendingChecks, in.PendingGates...)
	}

	gateRes := EvaluateHumanGates(a.Policy, GateEvalInput{
		Repository:      repoKey,
		HeadSHA:         pr.HeadSHA,
		ChangedPaths:    changedPaths,
		Labels:          pr.Labels,
		WeakenedFiles:   weakened,
		SharedHead:      sharedHead,
		GateFindings:    extractGateFindings(findings),
		Reviews:         reviews,
		AuthorWaiver:    authorWaiver,
		AuthorWaiverWho: authorWaiverReason,
	})

	mergeGroupHead := strings.TrimSpace(in.MergeGroupHead)
	mergeGroupActive := mergeGroupHead != ""
	mergeGroupHeadMatch := !mergeGroupActive || strings.TrimSpace(in.ExpectedHeadSHA) == "" || pr.HeadSHA == strings.TrimSpace(in.ExpectedHeadSHA)

	verdict := ComputeVerdict(VerdictInput{
		ChangedPaths:          changedPaths,
		NoReport:              noReport,
		Findings:              findings,
		ObserveModeLenses:     a.Policy.ObserveModeLenses,
		Gate:                  gateRes,
		Semgrep:               semgrepSt,
		ModelViolations:       modelViolations,
		RequiredChecksGreen:   reqGreen,
		PendingRequiredChecks: pendingChecks,
		MergeGroupActive:      mergeGroupActive,
		MergeGroupHeadMatch:   mergeGroupHeadMatch,
		AuthorApproved:        in.AuthorApproved && reqGreen,
		AuthorApprovedReason:  in.AuthorApprovedReason,
		VerifiedMaintainer:    authorWaiver && !gateRes.ReviewRequired,
	})
	if in.GateOnly {
		if verdict.Verdict != VerdictWaitingHumanGate || shadowMode {
			return VerifyAndPublishResult{HeadSHA: pr.HeadSHA, ShadowMode: shadowMode}, nil
		}
		verdict.Summary += "\n\nA new review of this head is not complete yet."
	}

	// Only code blockers belong to the history of the next code review.
	codeBlockers := slices.DeleteFunc(slices.Clone(verdict.BlockingFindings), goalFinding)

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
			ClearedComplete: len(in.ClearedFindingIDs) < maxRoundEntries,
			Rebase:          sincePrior != nil && sincePrior.Rebased,
			SincePrior:      sincePrior,
			SinceFirst:      sinceFirst,
		}
		rec := BuildRoundRecord(pr.HeadSHA, in.LastReviewedHeadSHA, firstHead, facts, codeBlockers, nil)
		if rec != nil {
			roundBlockers = rec.Blockers
		}
	}

	// Save verified code-review candidate_review_v1 findings for future reuse
	// (never verdicts, approvals or holds: each publish evaluates them again).
	if a.Artifacts != nil && complete && !in.CandidateReused && strings.TrimSpace(in.BasisHash) != "" {
		authorApp := pr.AuthorApp
		if authorApp == "" {
			authorApp = pr.Author
		}
		err := a.Artifacts.SaveCandidate(ctx, CandidateReview{
			CandidateID:      in.TurnID,
			BasisHash:        in.BasisHash,
			Repository:       repoKey,
			AuthorApp:        authorApp,
			Branch:           pr.HeadRef,
			CommitSHA:        pr.HeadSHA,
			TreeSHA:          treeSHA,
			MergeBase:        mergeBase,
			RulesDigest:      rulesDigest,
			InvariantDigest:  invariantDigest,
			CoverageStatus:   "complete",
			CoverageComplete: true,
			FindingsBlobKey:  findingsBlobKey,
			FindingsSHA256:   findingsSHA256,
			Findings:         reported,
			Previous:         previous,
			ModelRuns:        modelRuns,
			CreatedAt:        a.now(),
		})
		if err != nil && !errors.Is(err, conflict.ErrRefused) && !conflict.IsConflict(err) {
			return VerifyAndPublishResult{}, fmt.Errorf("save candidate: %w", err)
		}
		candidateSaved = err == nil
	}

	blockingIDs := make([]string, 0, len(verdict.BlockingFindings))
	for _, f := range codeBlockers {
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
		UpdatedAt:           pr.UpdatedAt,
		ShadowMode:          shadowMode,
		BlockingCount:       len(verdict.BlockingFindings),
		BlockingIDs:         BoundIDs(blockingIDs),
		HumanGatePending:    verdict.HumanGatePending,
		RequiredChecksGreen: reqGreen,
		SemgrepVerified:     semgrepSt.Verified,
		ModelVerifierPassed: len(modelViolations) == 0,
		RoundBlockers:       roundBlockers,
		CandidateSaved:      candidateSaved,
		Coverage:            coverage,
	}

	out.ObservedWouldBlockCount = len(verdict.ObservedFindings)
	// Keep the extra receipt data within 1 KiB, including JSON escapes.
	room := 1024
	for _, f := range verdict.ObservedFindings {
		if room -= jsonLen(f.ID) + 3; room < 0 {
			break
		}
		out.ObservedWouldBlockIDs = append(out.ObservedWouldBlockIDs, f.ID)
	}
	out.ObservedWouldBlockIDs = BoundIDs(out.ObservedWouldBlockIDs)

	pub.sharedHead = sharedHead
	if complete {
		pub.text = &reviewText{verdict: verdict, findings: findings, closed: closedFindings(prior.Open, previous, findings), since: prior.Head}
		// settle appends findings from an earlier head. They get no line comment.
		pub.inline = findings[:len(reported)]
	}
	out, err = a.publish(ctx, in, pub, verdict, out)
	if err == nil && complete && !out.Superseded && !shadowMode {
		if err := a.recordObservation(ctx, reviewTurn, reviewDir, repoKey, in.PRNumber, changedPaths, out); err != nil {
			return VerifyAndPublishResult{}, fmt.Errorf("record review observation: %w", err)
		}
	}
	return out, err
}

// publication holds the GitHub facts and review text for one verdict. A
// refusal to review uses the same final head check and merge group writes.
type publication struct {
	pr         *PullRequest
	files      []PullRequestFile
	comments   []Comment
	checks     []CheckRun
	state      reviewState
	sharedHead bool
	text       *reviewText
	inline     []Finding
}

func (a *ReviewApplyActivities) publish(ctx context.Context, in VerifyAndPublishInput, pub publication, verdict VerdictResult, out VerifyAndPublishResult) (VerifyAndPublishResult, error) {
	pr := pub.pr
	repoKey := in.Owner + "/" + in.Repo
	mergeGroupHead := strings.TrimSpace(in.MergeGroupHead)
	// STRICT SHADOW MODE BOUNDARY: zero GitHub writes and zero tracker writes!
	if out.ShadowMode {
		diffRec := ComputeShadowDiff(ShadowComparisonInput{
			Repository:       repoKey,
			PRNumber:         in.PRNumber,
			HeadSHA:          pr.HeadSHA,
			BasisHash:        in.BasisHash,
			CheckName:        a.checkName(),
			V2Verdict:        verdict,
			SharedHead:       pub.sharedHead,
			MergeGroupActive: mergeGroupHead != "",
			RoundBlockers:    out.RoundBlockers,
			V1CheckRuns:      appChecks(pub.checks, a.Policy.ReviewAppID),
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
	superseded := VerifyAndPublishResult{
		HeadSHA: in.ExpectedHeadSHA, Verdict: VerdictSuperseded, Conclusion: ConclusionCancelled, Superseded: true,
	}
	if !a.Policy.InScope(repoKey, finalPR) || finalPR.HeadSHA != in.ExpectedHeadSHA ||
		finalPR.BaseRef != pr.BaseRef || finalPR.BaseSHA != pr.BaseSHA {
		superseded.CurrentHeadSHA = finalPR.HeadSHA
		return superseded, nil
	}

	if a.GitHubWriter == nil {
		return VerifyAndPublishResult{}, errors.New("verify and publish review: GitHubWriter not configured for active publisher mode")
	}

	posted, err := a.publishLineComments(ctx, in, pr.HeadSHA, pub.inline, verdict.ObservedFindings, pub.files)
	if errors.Is(err, ErrHeadChanged) {
		// The run goes to the new head. If GitHub does not show it yet, a retry does.
		moved, readErr := a.GitHubReader.GetPullRequest(ctx, in.Owner, in.Repo, in.PRNumber)
		if readErr == nil && (moved.Closed() || moved.HeadSHA != in.ExpectedHeadSHA) {
			superseded.CurrentHeadSHA = moved.HeadSHA
			return superseded, nil
		}
	}
	if err != nil {
		return VerifyAndPublishResult{}, fmt.Errorf("publish line comments: %w", err)
	}

	checkName := a.checkName()
	latestExistingRun := a.latestCheck(pub.checks, pr.HeadSHA)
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

	if pub.text != nil {
		pub.text.posted = posted
	}
	commentBody := reviewComment(verdict, pr.HeadSHA, pub.state, pub.text)
	var existingCommentID int64
	for _, c := range pub.comments {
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

	for _, group := range mergeGroups(mergeGroupHead, in.EarlierGroups) {
		if group == pr.HeadSHA {
			continue
		}
		id, err := a.publishGroupCheck(ctx, in, group, pr.HeadSHA, verdict.Conclusion)
		if err != nil && !groupIsGone(ctx, group, err) {
			return VerifyAndPublishResult{}, err
		}
		if group == mergeGroupHead {
			out.PublishedMergeGroupCheckRunID = id
		}
	}
	return out, nil
}

type lensObservation struct {
	Lens            string    `json:"lens"`
	Repository      string    `json:"repository"`
	PRNumber        int       `json:"pr_number"`
	HeadSHA         string    `json:"head_sha"`
	Verdict         string    `json:"verdict"`
	MatchedPaths    []string  `json:"matched_paths"`
	WouldBlockCount int       `json:"would_block_count"`
	WouldBlockIDs   []string  `json:"would_block_ids"`
	RecordedAt      time.Time `json:"recorded_at"`
}

// Keep the first published observation for this report. The store is write-once
// and a retry or candidate reuse can see a different clock or CI verdict.
func (a *ReviewApplyActivities) recordObservation(ctx context.Context, turn, dir, repo string, pr int, paths []string, out VerifyAndPublishResult) error {
	if !slices.Contains(observeLenses(a.Policy.ObserveModeLenses), evaluationLens) {
		return nil
	}
	var matched []string
	room := 4096
	for _, p := range paths {
		p = cleanRepoPath(p)
		if !evaluationPath(p) {
			continue
		}
		if room -= jsonLen(p) + 3; room < 0 {
			if len(matched) == 0 {
				matched = append(matched, BoundNote(p, 4096))
			}
			break
		}
		matched = append(matched, p)
	}
	if len(matched) == 0 {
		return nil
	}
	obs := lensObservation{
		Lens: evaluationLens, Repository: repo, PRNumber: pr, HeadSHA: out.HeadSHA, Verdict: out.Verdict,
		MatchedPaths: matched, WouldBlockCount: out.ObservedWouldBlockCount,
		WouldBlockIDs: append([]string{}, out.ObservedWouldBlockIDs...), RecordedAt: a.now(),
	}
	raw, err := json.Marshal(obs)
	if err != nil {
		return err
	}
	name := path.Join(dir, fmt.Sprintf("observe-lens-pr-%d.json", pr))
	_, err = a.Artifacts.PutBlob(ctx, turn, name, raw, "application/json")
	if !conflict.IsConflict(err) {
		return err
	}
	data, readErr := a.Artifacts.GetBlob(ctx, turn, name)
	if readErr != nil {
		return readErr
	}
	var first lensObservation
	if json.Unmarshal(data, &first) == nil && first.Lens == obs.Lens && first.Repository == repo && first.PRNumber == pr && first.HeadSHA == obs.HeadSHA && !first.RecordedAt.IsZero() {
		return nil
	}
	if activity.IsActivity(ctx) {
		activity.GetLogger(ctx).Warn("review lens observation conflict ignored after publish",
			"turn", turn, "blob", name, "repo", repo, "pr", pr, "head_sha", obs.HeadSHA)
	}
	return nil
}

// publishGroupCheck gives the commit of a merge group the check of the PR's head,
// and returns the ID of that check.
func (a *ReviewApplyActivities) publishGroupCheck(ctx context.Context, in VerifyAndPublishInput, group, headSHA, headConclusion string) (int64, error) {
	checks, err := a.GitHubReader.ListCheckRuns(ctx, in.Owner, in.Repo, group)
	if err != nil {
		return 0, fmt.Errorf("list merge-group check runs: %w", err)
	}
	latest := a.latestCheck(checks, group)

	conclusion := ConclusionFailure
	title := "Queued PR not reviewed"
	summary := fmt.Sprintf("PR #%d's head %s has no passing `%s`, so this merge group cannot merge.", in.PRNumber, shortSHA(headSHA), a.checkName())
	if headConclusion == ConclusionSuccess {
		conclusion = ConclusionSuccess
		title = "Reviewed in the queued PR"
		summary = fmt.Sprintf("This merge group commit adds PR #%d, whose head %s passed `%s`.", in.PRNumber, shortSHA(headSHA), a.checkName())
	} else if latest != nil && (latest.Conclusion == ConclusionSuccess || latest.Title == "Queued PR no longer passes") {
		title = "Queued PR no longer passes"
		summary = fmt.Sprintf("PR #%d's head %s no longer passes `%s` (a hold or a newer review), so this merge group cannot merge.", in.PRNumber, shortSHA(headSHA), a.checkName())
	}
	if latest != nil && latest.Conclusion == conclusion && latest.Title == title && latest.Summary == summary {
		return latest.ID, nil
	}

	now := a.now()
	run, err := a.GitHubWriter.CreateCheckRun(ctx, in.Owner, in.Repo, CheckRunWrite{
		Name:        a.checkName(),
		HeadSHA:     group,
		ExternalID:  fmt.Sprintf("%s/%s#%d@merge-group:%s", in.Owner, in.Repo, in.PRNumber, group),
		Status:      "completed",
		Conclusion:  conclusion,
		StartedAt:   &now,
		CompletedAt: &now,
		Title:       title,
		Summary:     summary,
	})
	if err != nil {
		return 0, fmt.Errorf("publish GitHub merge-group check run: %w", err)
	}
	if run == nil {
		return 0, nil
	}
	return run.ID, nil
}

func isNotFoundErr(err error) bool {
	return errors.Is(err, conflict.ErrNotFound) || errors.Is(err, os.ErrNotExist) || errors.Is(err, http.ErrMissingFile)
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
			if isNotFoundErr(err) {
				return nil, fmt.Errorf("read model input %s at %s: %w", repoPath, headSHA, err)
			} else if err != nil {
				return nil, fmt.Errorf("read model input %s at %s: %w: %w", repoPath, headSHA, errOutage, err)
			}
			cache[repoPath] = data
		}
		blobs[name] = data
	}
	return blobs, nil
}

// The base branch can advance after the PR branches off. Its tip cannot
// replace the merge base when GitHub omits it from the comparison.
func (a *ReviewApplyActivities) reviewMergeBase(ctx context.Context, owner, repo string, pr *PullRequest) (string, error) {
	cmp, err := a.GitHubReader.CompareCommits(ctx, owner, repo, pr.BaseRef, pr.HeadSHA)
	if err != nil {
		return "", fmt.Errorf("compare base..head: %w", err)
	}
	if cmp == nil || strings.TrimSpace(cmp.MergeBase) == "" {
		return "", errors.New("compare base..head: missing merge base")
	}
	return cmp.MergeBase, nil
}

func (a *ReviewApplyActivities) readBaseRules(ctx context.Context, owner, repo, baseRef string, files []PullRequestFile) (map[string][]byte, []RuleExcerpt, error) {
	return loadRules(ctx, a.GitHubReader, owner, repo, baseRef, a.rulesFilePaths(), extractChangedPaths(files))
}

// baseRulesError is the error of readBaseRules. A retry reads the same invalid path
// again, so that error ends the activity. Temporal looks for the mark only on the
// outermost error, so do not wrap this one.
func baseRulesError(err error) error {
	err = fmt.Errorf("read base rules: %w", err)
	if errors.Is(err, ErrChangedPath) {
		return temporal.NewNonRetryableApplicationError(err.Error(), ErrorTypeChangedPath, err)
	}
	return err
}

// evaluateInvariants reads the invariant files of the merge base, and names
// those that the head removes or weakens.
func (a *ReviewApplyActivities) evaluateInvariants(ctx context.Context, owner, repo, mergeBase, headSHA string, files []PullRequestFile) (map[string][]byte, []string, error) {
	invMap, err := loadInvariants(ctx, a.GitHubReader, owner, repo, mergeBase, files)
	if err != nil {
		return nil, nil, err
	}
	var weakened []string
	renamed := map[string]string{}
	for _, f := range files {
		if f.Status == "renamed" && f.PreviousPath != "" {
			renamed[cleanRepoPath(f.PreviousPath)] = cleanRepoPath(f.Path)
		}
	}
	seen := map[string]bool{}
	for _, f := range files {
		for _, name := range []string{f.Path, f.PreviousPath} {
			if path.Base(name) != invariantsFile || seen[name] {
				continue
			}
			seen[name] = true
			var newData []byte
			present := name == f.Path && f.Status != "removed"
			if present {
				newData, err = a.GitHubReader.GetFileContent(ctx, owner, repo, name, headSHA)
				if err != nil && !isNotFoundErr(err) {
					return nil, nil, fmt.Errorf("fetch %s at %s: %w", name, headSHA, err)
				}
			}
			if WeakensInvariants(name, invMap[name], newData, present, renamed) || (present && (f.Status == "renamed" || f.Status == "copied")) {
				weakened = append(weakened, name)
			}
		}
	}
	return invMap, weakened, nil
}

func filterTrustedComments(policy GatePolicy, comments []Comment) []BasisComment {
	var out []BasisComment
	for _, c := range comments {
		if c.Editor != "" && !strings.EqualFold(c.Editor, c.Author) {
			continue
		}
		if !containsFold(policy.TrustedCommenters, c.Author) && !containsFold(policy.HumanApprovers, c.Author) {
			continue
		}
		// The reviewer comment has its own state and can show goal findings.
		// It is never a trusted instruction, even with an empty allowlist.
		if strings.EqualFold(c.Author, reviewerLogin) && strings.HasPrefix(strings.TrimSpace(c.Body), reviewCommentMarker) {
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(c.Body), helmDiffMarker) {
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

// compactTargetFiles lists the files that the reviewer must open. It leaves out
// no file for a missing diff: GitHub reports +0/-0 without a diff also for a
// text file of a large PR.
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

// IsHumanGateFinding reports a finding that clears only through the human gate:
// any ':'-separated rule segment after the path (or the whole ID when it has no
// ':') starting with "human-gate", matching v1 report.go isGate semantics. The
// severity does not matter, so a low severity cannot turn the gate off.
func IsHumanGateFinding(f Finding) bool {
	parts := strings.Split(strings.ToLower(f.ID), ":")
	if len(parts) > 1 {
		parts = parts[1:]
	}
	for _, p := range parts {
		if strings.HasPrefix(strings.TrimSpace(p), HumanGateFindingID) {
			return true
		}
	}
	return false
}

func extractGateFindings(findings []Finding) []Finding {
	var out []Finding
	for _, f := range findings {
		if IsHumanGateFinding(f) {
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
