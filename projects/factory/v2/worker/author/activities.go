package author

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

// AuthorApplyActivities implements the privileged Temporal activities polled on
// the dedicated "author-apply" task queue.
type AuthorApplyActivities struct {
	Artifacts   AuthorArtifactsStore
	Fencing     WorkItemFencingClient
	GitHub      AuthorGitHubClient
	PushGuard   GuardedPusher
	Tracker     KeyedTrackerClient
	BaseRepoDir string
	RulesLoader func(ctx context.Context, repository, baseRef string) (rulesDigest, invariantDigest string, excerpts []review.RuleExcerpt, err error)
	Now         func() time.Time
}

func (a *AuthorApplyActivities) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now().UTC()
}

// CheckBlockerAdmission evaluates HOME-1741-1 admission without mutating blockers.
func (a *AuthorApplyActivities) CheckBlockerAdmission(_ context.Context, in CheckBlockerAdmissionInput) (BlockerAdmissionDecision, error) {
	return EvaluateBlockerAdmission(in.Blockers, in.OpenPulls), nil
}

// StageAuthorInputs writes the implementation turn instructions (and copies any
// archived native CLI session .jsonl.gz) into factory-artifacts for the turn.
func (a *AuthorApplyActivities) StageAuthorInputs(ctx context.Context, in StageAuthorInputsInput) (StageAuthorInputsResult, error) {
	if a.Artifacts == nil {
		return StageAuthorInputsResult{}, errors.New("author-apply: artifacts store not configured")
	}
	if strings.TrimSpace(in.TurnID) == "" {
		return StageAuthorInputsResult{}, errors.New("author-apply: turn_id is required")
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# Work Item Assignment: %s\n\n", strings.TrimSpace(in.IssueKey))
	fmt.Fprintf(&b, "Repository: %s\nBase ref: %s (%s)\nTarget branch: %s\n\n",
		in.Repository, in.BaseRef, in.BaseSHA, in.Branch)
	if in.RebaseRequired {
		b.WriteString("## Rebase Requirement\n\nRebuild as linear commit(s) on base with zero merge commits.\n\n")
	}
	if strings.TrimSpace(in.SteerInstructions) != "" {
		b.WriteString("## Operator Steering\n\n")
		b.WriteString(strings.TrimSpace(in.SteerInstructions))
		b.WriteString("\n\n")
	}
	if strings.TrimSpace(in.FeedbackSummary) != "" {
		b.WriteString("## Delivery Feedback\n\n")
		b.WriteString(strings.TrimSpace(in.FeedbackSummary))
		b.WriteString("\n\n")
	}
	if len(in.BlockingFindingNotes) > 0 {
		b.WriteString("## Pre-Push Blocking Findings To Fix\n\n")
		for _, note := range in.BlockingFindingNotes {
			fmt.Fprintf(&b, "- %s\n", strings.TrimSpace(note))
		}
		b.WriteString("\n")
	}

	ref, err := a.Artifacts.PutInput(ctx, in.TurnID, "prompt.md", []byte(b.String()), "text/markdown")
	if err != nil {
		return StageAuthorInputsResult{}, fmt.Errorf("stage author prompt: %w", err)
	}
	res := StageAuthorInputsResult{
		StagedInputs: []activities.InputRef{ref},
	}

	if strings.TrimSpace(in.PriorSessionTurnID) != "" {
		blobName := strings.TrimSpace(in.PriorSessionBlobKey)
		if blobName == "" {
			blobName = "session/cli_state.jsonl.gz"
		}
		sessionData, _, err := a.Artifacts.GetBlob(ctx, in.PriorSessionTurnID, blobName)
		if err == nil && len(sessionData) > 0 {
			sRef, putErr := a.Artifacts.PutInput(ctx, in.TurnID, "session/cli_state.jsonl.gz", sessionData, "application/gzip")
			if putErr != nil {
				return StageAuthorInputsResult{}, fmt.Errorf("stage resumed cli_state.jsonl.gz: %w", putErr)
			}
			res.StagedInputs = append(res.StagedInputs, sRef)
			res.SessionResumed = true
		}
	}
	return res, nil
}

// InspectAuthorTurn verifies the author turn's manifest.json and patch.bundle
// inside a fresh bare repository (core.hooksPath=/dev/null), explicitly
// classifies empty-patch / failed-manifest outcomes (replacing HOME-1524-1 idle
// retries), and freezes the candidate PR title, verbatim PR body, and
// candidate_review_v1 basis_hash for hot pre-push review.
func (a *AuthorApplyActivities) InspectAuthorTurn(ctx context.Context, in InspectAuthorTurnInput) (InspectAuthorTurnResult, error) {
	if a.Artifacts == nil {
		return InspectAuthorTurnResult{}, errors.New("author-apply: artifacts store not configured")
	}
	manifestBytes, _, err := a.Artifacts.GetBlob(ctx, in.TurnID, "manifest.json")
	if err != nil {
		return InspectAuthorTurnResult{
			ArtifactOutcome: TurnOutcomeFailedManifest,
			FailureReason:   fmt.Sprintf("fetch manifest.json: %v", err),
			BaseSHA:         in.BaseSHA,
			Branch:          in.Branch,
		}, nil
	}
	var manifest review.TurnManifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		return InspectAuthorTurnResult{
			ArtifactOutcome: TurnOutcomeFailedManifest,
			FailureReason:   fmt.Sprintf("parse manifest.json: %v", err),
			BaseSHA:         in.BaseSHA,
			Branch:          in.Branch,
		}, nil
	}

	patchBytes, _, patchErr := a.Artifacts.GetBlob(ctx, in.TurnID, "patch.bundle")
	hasPatch := patchErr == nil && len(patchBytes) > 0
	outcome, reason := ClassifyTurnArtifactOutcome(manifest, hasPatch)
	res := InspectAuthorTurnResult{
		ArtifactOutcome: outcome,
		FailureReason:   reason,
		BaseSHA:         in.BaseSHA,
		HeadSHA:         strings.TrimSpace(manifest.HeadSHA),
		TreeSHA:         strings.TrimSpace(manifest.TreeSHA),
		Branch:          in.Branch,
		SessionArchived: manifest.SessionArchived,
	}
	if manifest.SessionArchived {
		res.SessionBlobKey = "session/cli_state.jsonl.gz"
	}
	if outcome != TurnOutcomeChanges {
		return res, nil
	}

	verified, err := VerifyBundle(ctx, BundleVerifyRequest{
		BaseRepoDir:       a.BaseRepoDir,
		PatchBundle:       patchBytes,
		Manifest:          manifest,
		ExpectedBaseSHA:   in.BaseSHA,
		ExpectedRef:       "refs/heads/" + strings.TrimPrefix(in.Branch, "refs/heads/"),
		AllowMergeCommits: in.AllowMerge,
	})
	if err != nil {
		res.ArtifactOutcome = TurnOutcomeFailedManifest
		res.FailureReason = err.Error()
		return res, nil
	}
	if verified.EmptyPatch {
		res.ArtifactOutcome = TurnOutcomeEmptyPatch
		res.FailureReason = "verified patch.bundle has identical tree to base_sha"
		return res, nil
	}

	// Freeze verbatim PR title and normalized body before pre-push review
	// (candidate_review_v1 rule 1).
	frozenTitle := strings.TrimSpace(in.ExpectedTitle)
	if frozenTitle == "" {
		frozenTitle = fmt.Sprintf("feat(factory): implement %s", in.IssueKey)
	}
	frozenBody := normalizeLineEndings(fmt.Sprintf(
		"Factory delivery for %s.\n\nRefs %s\n",
		strings.TrimSpace(in.IssueKey), strings.TrimSpace(in.IssueKey),
	))
	bodySum := sha256.Sum256([]byte(frozenBody))
	bodySHA := hex.EncodeToString(bodySum[:])
	bodyKey := "frozen_pr_body.md"
	if _, err := a.Artifacts.PutInput(ctx, in.TurnID, bodyKey, []byte(frozenBody), "text/markdown"); err != nil {
		return InspectAuthorTurnResult{}, fmt.Errorf("persist frozen PR body: %w", err)
	}

	rulesDigest := "default-rules"
	invDigest := "default-invariants"
	if a.RulesLoader != nil {
		rd, id, _, err := a.RulesLoader(ctx, in.Repository, in.BaseRef)
		if err != nil {
			return InspectAuthorTurnResult{}, fmt.Errorf("load base rules for basis_hash: %w", err)
		}
		if strings.TrimSpace(rd) != "" {
			rulesDigest = rd
		}
		if strings.TrimSpace(id) != "" {
			invDigest = id
		}
	}

	scope := make([]review.BasisScopeFile, 0, len(verified.ChangedFiles))
	for _, f := range verified.ChangedFiles {
		scope = append(scope, review.BasisScopeFile{
			Path:         f.Path,
			PreviousPath: f.PreviousPath,
			Status:       f.Status,
			SHA:          f.SHA,
		})
	}
	reviewerRole := in.ReviewerRole
	if reviewerRole == "" {
		reviewerRole = "reviewer"
	}
	reviewerModel := in.ReviewerModel
	if reviewerModel == "" {
		reviewerModel = "gpt-5.4"
	}
	promptRev := in.PromptRevision
	if promptRev == "" {
		promptRev = review.ReviewPromptVersion
	}

	basisHash := review.ComputeBasisHash(review.BasisInput{
		Binding:                  in.Binding,
		Repository:               in.Repository,
		ReviewerRole:             reviewerRole,
		Model:                    reviewerModel,
		Effort:                   in.ReviewerEffort,
		ImageDigest:              in.ImageDigest,
		PromptRevision:           promptRev,
		Title:                    frozenTitle,
		Body:                     frozenBody,
		TrustedComments:          nil, // Empty for a new PR per candidate_review_v1.
		RulesDigest:              rulesDigest,
		MergeBaseInvariantDigest: invDigest,
		ReviewScope:              scope,
	})

	res.HeadSHA = verified.HeadSHA
	res.TreeSHA = verified.TreeSHA
	res.PatchBundleKey = "patch.bundle"
	res.FrozenTitle = frozenTitle
	res.FrozenBodyKey = bodyKey
	res.FrozenBodySHA256 = bodySHA
	res.BasisHash = basisHash
	res.RulesDigest = rulesDigest
	res.InvariantBaseDigest = invDigest
	res.TargetFiles = verified.ChangedFilePaths
	res.ChangedFileCount = len(verified.ChangedFiles)
	return res, nil
}

// StagePrePushReviewInputs builds the PR-independent code-review prompt (using
// review.BuildReviewPrompt so pre-push and post-push reviews share the exact
// same prompt and candidate_review_v1 basis) and stages it onto the reviewer turn.
func (a *AuthorApplyActivities) StagePrePushReviewInputs(ctx context.Context, in StagePrePushReviewInputsInput) (StagePrePushReviewInputsResult, error) {
	if a.Artifacts == nil {
		return StagePrePushReviewInputsResult{}, errors.New("author-apply: artifacts store not configured")
	}
	bodyBytes, _, err := a.Artifacts.GetBlob(ctx, in.AuthorTurnID, in.FrozenBodyKey)
	if err != nil {
		return StagePrePushReviewInputsResult{}, fmt.Errorf("fetch frozen PR body: %w", err)
	}
	patchBytes, _, err := a.Artifacts.GetBlob(ctx, in.AuthorTurnID, "patch.bundle")
	if err != nil {
		return StagePrePushReviewInputsResult{}, fmt.Errorf("fetch author patch.bundle: %w", err)
	}

	var excerpts []review.RuleExcerpt
	if a.RulesLoader != nil {
		_, _, ex, err := a.RulesLoader(ctx, in.Repository, in.BaseRef)
		if err != nil {
			return StagePrePushReviewInputsResult{}, fmt.Errorf("load base rules for pre-push review: %w", err)
		}
		excerpts = ex
	}

	// Build PR-independent prompt: strictly omits PR number, PR URL, and pull ref.
	promptText := review.BuildReviewPrompt(review.PromptInput{
		Repository:    in.Repository,
		BaseRef:       in.BaseRef,
		HeadSHA:       in.HeadSHA,
		MergeBase:     in.BaseSHA,
		Title:         in.FrozenTitle,
		Body:          string(bodyBytes),
		RulesDigest:   in.RulesDigest,
		RulesExcerpts: excerpts,
	})

	pRef, err := a.Artifacts.PutInput(ctx, in.ReviewTurnID, "prompt.md", []byte(promptText), "text/markdown")
	if err != nil {
		return StagePrePushReviewInputsResult{}, fmt.Errorf("stage pre-push review prompt: %w", err)
	}
	bRef, err := a.Artifacts.PutInput(ctx, in.ReviewTurnID, "patch.bundle", patchBytes, "application/octet-stream")
	if err != nil {
		return StagePrePushReviewInputsResult{}, fmt.Errorf("stage pre-push patch.bundle: %w", err)
	}
	return StagePrePushReviewInputsResult{
		StagedInputs:    []activities.InputRef{pRef, bRef},
		PromptInputName: "prompt.md",
	}, nil
}

// EvaluatePrePushReview verifies FACT-10 coverage and parses blocking findings
// from the pre-push reviewer turn. When coverage is complete and no unresolved
// non-defect hold exists, it persists reusable candidate_review_v1 findings
// (NEVER verdicts or approvals) keyed by basis_hash.
func (a *AuthorApplyActivities) EvaluatePrePushReview(ctx context.Context, in EvaluatePrePushReviewInput) (EvaluatePrePushReviewResult, error) {
	if a.Artifacts == nil {
		return EvaluatePrePushReviewResult{}, errors.New("author-apply: artifacts store not configured")
	}

	covBytes, _, err := a.Artifacts.GetBlob(ctx, in.ReviewTurnID, "coverage.json")
	if err != nil {
		return EvaluatePrePushReviewResult{
			Passed:           false,
			CoverageComplete: false,
			Summary:          fmt.Sprintf("pre-push review missing coverage.json: %v", err),
		}, nil
	}
	var cov review.CoverageReport
	if err := json.Unmarshal(covBytes, &cov); err != nil {
		return EvaluatePrePushReviewResult{
			Passed:           false,
			CoverageComplete: false,
			Summary:          fmt.Sprintf("invalid coverage.json: %v", err),
		}, nil
	}

	// FACT-10: ignore child-declared closure_eligible; verify status and skipped files independently.
	coverageComplete := strings.EqualFold(strings.TrimSpace(cov.Status), "complete") && len(cov.SkippedFiles) == 0
	if coverageComplete && len(in.TargetFiles) > 0 {
		inspected := make(map[string]bool, len(cov.InspectedFiles))
		for _, f := range cov.InspectedFiles {
			inspected[strings.TrimPrefix(strings.TrimSpace(f), "/workspace/")] = true
		}
		for _, target := range in.TargetFiles {
			if !inspected[strings.TrimPrefix(strings.TrimSpace(target), "/workspace/")] {
				coverageComplete = false
				break
			}
		}
	}

	resBytes, findingsSHA, err := a.Artifacts.GetBlob(ctx, in.ReviewTurnID, "result.json")
	if err != nil {
		return EvaluatePrePushReviewResult{
			Passed:           false,
			CoverageComplete: coverageComplete,
			Summary:          fmt.Sprintf("pre-push review missing result.json: %v", err),
		}, nil
	}
	var report review.ReviewReport
	if err := json.Unmarshal(resBytes, &report); err != nil {
		return EvaluatePrePushReviewResult{
			Passed:           false,
			CoverageComplete: coverageComplete,
			Summary:          fmt.Sprintf("invalid pre-push result.json: %v", err),
		}, nil
	}

	var blockingNotes []string
	unresolvedHold := false
	for _, f := range report.Findings {
		if f.Kind == review.KindHold || f.Kind == review.KindEvidence || f.ID == "activation:goal" {
			unresolvedHold = true
		}
		if f.IsBlocking() {
			blockingNotes = append(blockingNotes, fmt.Sprintf("[%s] %s (%s:%d): %s", f.Severity, f.ID, f.Path, f.Line, f.Title))
		}
	}

	out := EvaluatePrePushReviewResult{
		Passed:               coverageComplete && !unresolvedHold && len(blockingNotes) == 0,
		CoverageComplete:     coverageComplete,
		UnresolvedHold:       unresolvedHold,
		BlockingCount:        len(blockingNotes),
		BlockingFindingNotes: blockingNotes,
		Summary:              report.Summary,
	}

	// Persist candidate_review_v1 findings ONLY when coverage is complete and no
	// non-reusable hold exists (reuses findings, never verdicts or approvals).
	if coverageComplete && !unresolvedHold && strings.TrimSpace(in.BasisHash) != "" {
		if findingsSHA == "" {
			sum := sha256.Sum256(resBytes)
			findingsSHA = hex.EncodeToString(sum[:])
		}
		err := a.Artifacts.SaveReviewCandidate(ctx, review.CandidateReview{
			CandidateID:      in.ReviewTurnID,
			BasisHash:        in.BasisHash,
			Repository:       in.Repository,
			AuthorApp:        in.AuthorApp,
			Branch:           in.Branch,
			CommitSHA:        in.HeadSHA,
			TreeSHA:          in.TreeSHA,
			MergeBase:        in.BaseSHA,
			RulesDigest:      in.RulesDigest,
			InvariantDigest:  in.InvariantBaseDigest,
			CoverageStatus:   cov.Status,
			CoverageComplete: true,
			UnresolvedHold:   false,
			FindingsBlobKey:  "turns/" + in.ReviewTurnID + "/result.json",
			FindingsSHA256:   findingsSHA,
			Findings:         report.Findings,
			CreatedAt:        a.now(),
		})
		if err != nil {
			return out, fmt.Errorf("save candidate_review_v1: %w", err)
		}
		out.CandidateSaved = true
	}
	return out, nil
}

// PublishVerifiedBundle fences the push and PR creation under monotonic
// stop_generation, re-verifies patch.bundle inside a fresh bare repo with hooks
// disabled, forbids rebasing between pre-push review and push, pushes strictly
// through factory-push-guard, and creates/updates the PR with verbatim frozen
// title and body.
func (a *AuthorApplyActivities) PublishVerifiedBundle(ctx context.Context, in PublishVerifiedBundleInput) (PublishVerifiedBundleResult, error) {
	if a.Artifacts == nil || a.PushGuard == nil || a.GitHub == nil {
		return PublishVerifiedBundleResult{}, errors.New("author-apply: artifacts, push-guard, and github clients are required")
	}
	if in.NoRebaseAfterReview && strings.TrimSpace(in.PrePushReviewedHeadSHA) != "" &&
		!strings.EqualFold(strings.TrimSpace(in.PrePushReviewedHeadSHA), strings.TrimSpace(in.HeadSHA)) {
		return PublishVerifiedBundleResult{}, fmt.Errorf("%w: reviewed %s vs push %s", ErrRebaseAfterPrePushReview, in.PrePushReviewedHeadSHA, in.HeadSHA)
	}

	owner, repo, err := splitRepository(in.Repository)
	if err != nil {
		return PublishVerifiedBundleResult{}, err
	}

	manifestBytes, _, err := a.Artifacts.GetBlob(ctx, in.AuthorTurnID, "manifest.json")
	if err != nil {
		return PublishVerifiedBundleResult{}, fmt.Errorf("publish fetch manifest.json: %w", err)
	}
	var manifest review.TurnManifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		return PublishVerifiedBundleResult{}, fmt.Errorf("publish parse manifest.json: %w", err)
	}
	patchBytes, _, err := a.Artifacts.GetBlob(ctx, in.AuthorTurnID, "patch.bundle")
	if err != nil {
		return PublishVerifiedBundleResult{}, fmt.Errorf("publish fetch patch.bundle: %w", err)
	}
	bodyBytes, _, err := a.Artifacts.GetBlob(ctx, in.AuthorTurnID, in.FrozenBodyKey)
	if err != nil {
		return PublishVerifiedBundleResult{}, fmt.Errorf("publish fetch frozen PR body: %w", err)
	}

	targetRef := "refs/heads/" + strings.TrimPrefix(strings.TrimSpace(in.Branch), "refs/heads/")
	verified, err := VerifyBundle(ctx, BundleVerifyRequest{
		BaseRepoDir:            a.BaseRepoDir,
		PatchBundle:            patchBytes,
		Manifest:               manifest,
		ExpectedBaseSHA:        in.BaseSHA,
		ExpectedRef:            targetRef,
		ExpectedParentSHA:      in.ExpectedRemoteTipSHA,
		PrePushReviewedHeadSHA: in.PrePushReviewedHeadSHA,
		AllowForce:             in.AllowForceWithLease,
		KeepBareRepo:           true,
	})
	if err != nil {
		return PublishVerifiedBundleResult{}, err
	}
	defer os.RemoveAll(verified.BareRepoDir)

	// 1. Reserve guarded_push intent under current stop_generation.
	pushIntentID := fmt.Sprintf("push:%s:%s:%s", in.WorkItemKey, in.AuthorTurnID, verified.HeadSHA)
	if a.Fencing != nil {
		if _, _, err := a.Fencing.ReserveWriteIntent(ctx, in.WorkItemKey, ReserveIntentRequest{
			IntentID:               pushIntentID,
			ExpectedStopGeneration: in.ExpectedStopGeneration,
			ActionKind:             IntentActionGuardedPush,
			PayloadDigest:          digestStrings(in.Repository, targetRef, verified.HeadSHA, verified.TreeSHA),
		}); err != nil {
			if IsStaleGeneration(err) {
				return PublishVerifiedBundleResult{StaleGeneration: true}, nil
			}
			return PublishVerifiedBundleResult{}, fmt.Errorf("reserve guarded_push intent: %w", err)
		}
		// Revalidate generation immediately before dispatch.
		if st, err := a.Fencing.GetWorkItemState(ctx, in.WorkItemKey); err == nil && st.Generation.StopGeneration != in.ExpectedStopGeneration {
			_, _ = a.Fencing.SettleWriteIntent(ctx, in.WorkItemKey, pushIntentID, SettleIntentRequest{Status: IntentStatusAborted})
			return PublishVerifiedBundleResult{StaleGeneration: true}, nil
		}
	}

	if err := a.PushGuard.PushBareRepo(ctx, GuardedPushRequest{
		Repository:     in.Repository,
		BareRepoDir:    verified.BareRepoDir,
		TargetRef:      targetRef,
		HeadSHA:        verified.HeadSHA,
		ExpectedOldSHA: in.ExpectedRemoteTipSHA,
	}); err != nil {
		if a.Fencing != nil {
			_, _ = a.Fencing.SettleWriteIntent(ctx, in.WorkItemKey, pushIntentID, SettleIntentRequest{Status: IntentStatusAborted})
		}
		return PublishVerifiedBundleResult{}, fmt.Errorf("guarded push failed: %w", err)
	}

	if a.Fencing != nil {
		if _, err := a.Fencing.SettleWriteIntent(ctx, in.WorkItemKey, pushIntentID, SettleIntentRequest{
			Status:     IntentStatusSettled,
			ExternalID: targetRef + "@" + verified.HeadSHA,
		}); err != nil {
			return PublishVerifiedBundleResult{}, fmt.Errorf("settle guarded_push intent: %w", err)
		}
	}

	// 2. Reserve create_pr / update_pr intent under current stop_generation.
	prAction := IntentActionCreatePR
	if in.ExistingPRNumber > 0 {
		prAction = IntentActionUpdatePR
	}
	prIntentID := fmt.Sprintf("pr:%s:%s:%s", in.WorkItemKey, in.AuthorTurnID, verified.HeadSHA)
	if a.Fencing != nil {
		if _, _, err := a.Fencing.ReserveWriteIntent(ctx, in.WorkItemKey, ReserveIntentRequest{
			IntentID:               prIntentID,
			ExpectedStopGeneration: in.ExpectedStopGeneration,
			ActionKind:             prAction,
			PayloadDigest:          digestStrings(in.Repository, in.Branch, in.FrozenTitle, string(bodyBytes)),
		}); err != nil {
			if IsStaleGeneration(err) {
				return PublishVerifiedBundleResult{
					Pushed:          true,
					HeadSHA:         verified.HeadSHA,
					TreeSHA:         verified.TreeSHA,
					Branch:          in.Branch,
					PushIntentID:    pushIntentID,
					StaleGeneration: true,
				}, nil
			}
			return PublishVerifiedBundleResult{}, fmt.Errorf("reserve PR intent: %w", err)
		}
	}

	var pr *PullRequestRecord
	if in.ExistingPRNumber > 0 {
		pr, err = a.GitHub.UpdatePullRequest(ctx, owner, repo, in.ExistingPRNumber, in.FrozenTitle, string(bodyBytes))
	} else {
		pr, err = a.GitHub.CreatePullRequest(ctx, owner, repo, in.FrozenTitle, string(bodyBytes), strings.TrimPrefix(in.Branch, "refs/heads/"), in.BaseRef)
	}
	if err != nil {
		return PublishVerifiedBundleResult{}, fmt.Errorf("github %s: %w", prAction, err)
	}

	if a.Fencing != nil {
		if _, err := a.Fencing.SettleWriteIntent(ctx, in.WorkItemKey, prIntentID, SettleIntentRequest{
			Status:     IntentStatusSettled,
			ExternalID: formatExternalPRRef(pr.Number, pr.NodeID),
		}); err != nil {
			return PublishVerifiedBundleResult{}, fmt.Errorf("settle PR intent: %w", err)
		}
	}

	return PublishVerifiedBundleResult{
		Pushed:       true,
		HeadSHA:      verified.HeadSHA,
		TreeSHA:      verified.TreeSHA,
		Branch:       in.Branch,
		PRNumber:     pr.Number,
		PRNodeID:     pr.NodeID,
		PRURL:        pr.URL,
		PushIntentID: pushIntentID,
		PRIntentID:   prIntentID,
	}, nil
}

// EnqueuePullRequest fences a merge-queue enqueue with expectedHeadOid and
// stop_generation verification.
func (a *AuthorApplyActivities) EnqueuePullRequest(ctx context.Context, in EnqueuePullRequestInput) (EnqueuePullRequestResult, error) {
	if a.GitHub == nil {
		return EnqueuePullRequestResult{}, errors.New("author-apply: github client not configured")
	}
	owner, repo, err := splitRepository(in.Repository)
	if err != nil {
		return EnqueuePullRequestResult{}, err
	}

	intentID := fmt.Sprintf("enqueue:%s:pr%d:%s:a%d", in.WorkItemKey, in.PRNumber, in.ExpectedHeadSHA, in.RequeueAttempt)
	if a.Fencing != nil {
		if _, _, err := a.Fencing.ReserveWriteIntent(ctx, in.WorkItemKey, ReserveIntentRequest{
			IntentID:               intentID,
			ExpectedStopGeneration: in.ExpectedStopGeneration,
			ActionKind:             IntentActionEnqueuePR,
			PayloadDigest:          digestStrings(in.Repository, fmt.Sprint(in.PRNumber), in.ExpectedHeadSHA, in.BaseBranch),
		}); err != nil {
			if IsStaleGeneration(err) {
				return EnqueuePullRequestResult{StaleGeneration: true}, nil
			}
			return EnqueuePullRequestResult{}, fmt.Errorf("reserve enqueue intent: %w", err)
		}
	}

	// Re-check current PR head and base branch before enqueueing (FACT-11).
	pr, err := a.GitHub.GetPullRequest(ctx, owner, repo, in.PRNumber)
	if err != nil {
		return EnqueuePullRequestResult{}, fmt.Errorf("read PR before enqueue: %w", err)
	}
	if !strings.EqualFold(pr.HeadSHA, in.ExpectedHeadSHA) {
		if a.Fencing != nil {
			_, _ = a.Fencing.SettleWriteIntent(ctx, in.WorkItemKey, intentID, SettleIntentRequest{Status: IntentStatusAborted})
		}
		return EnqueuePullRequestResult{}, fmt.Errorf("PR #%d head moved from %s to %s before enqueue", in.PRNumber, in.ExpectedHeadSHA, pr.HeadSHA)
	}
	if in.BaseBranch != "" && pr.BaseRef != "" && pr.BaseRef != in.BaseBranch {
		if a.Fencing != nil {
			_, _ = a.Fencing.SettleWriteIntent(ctx, in.WorkItemKey, intentID, SettleIntentRequest{Status: IntentStatusAborted})
		}
		return EnqueuePullRequestResult{}, fmt.Errorf("PR #%d base branch %q does not match expected %q", in.PRNumber, pr.BaseRef, in.BaseBranch)
	}
	nodeID := in.PRNodeID
	if nodeID == "" {
		nodeID = pr.NodeID
	}

	qState, err := a.GitHub.EnqueuePullRequest(ctx, owner, repo, nodeID, in.ExpectedHeadSHA, in.BaseBranch)
	if err != nil {
		return EnqueuePullRequestResult{}, fmt.Errorf("enqueue PR #%d: %w", in.PRNumber, err)
	}
	if a.Fencing != nil {
		if _, err := a.Fencing.SettleWriteIntent(ctx, in.WorkItemKey, intentID, SettleIntentRequest{
			Status:     IntentStatusSettled,
			ExternalID: formatExternalPRRef(in.PRNumber, nodeID),
		}); err != nil {
			return EnqueuePullRequestResult{}, fmt.Errorf("settle enqueue intent: %w", err)
		}
	}
	return EnqueuePullRequestResult{
		Enqueued:   true,
		IntentID:   intentID,
		QueueState: qState,
	}, nil
}

// CheckDeliveryStatus reads authoritative PR state and applies HOME-1513-1
// merge-queue removal classification.
func (a *AuthorApplyActivities) CheckDeliveryStatus(ctx context.Context, in CheckDeliveryStatusInput) (CheckDeliveryStatusResult, error) {
	if a.GitHub == nil {
		return CheckDeliveryStatusResult{}, errors.New("author-apply: github client not configured")
	}
	owner, repo, err := splitRepository(in.Repository)
	if err != nil {
		return CheckDeliveryStatusResult{}, err
	}
	pr, err := a.GitHub.GetPullRequest(ctx, owner, repo, in.PRNumber)
	if err != nil {
		return CheckDeliveryStatusResult{}, fmt.Errorf("check delivery status PR #%d: %w", in.PRNumber, err)
	}
	out := CheckDeliveryStatusResult{
		HeadSHA:             pr.HeadSHA,
		Merged:              pr.Merged,
		Closed:              strings.EqualFold(pr.State, "closed") && !pr.Merged,
		InMergeQueue:        pr.InMergeQueue,
		RequiredChecksGreen: pr.RequiredChecksGreen,
		PRNodeID:            pr.NodeID,
		ObservedAt:          a.now(),
	}
	switch {
	case pr.Merged:
		out.State = "merged"
		return out, nil
	case out.Closed:
		out.State = "closed"
		return out, nil
	case pr.InMergeQueue:
		out.State = "merging"
		return out, nil
	case pr.RemovalReason != "":
		dec := EvaluateMergeQueueRemoval(MergeQueueRemovalInput{
			Reason:              pr.RemovalReason,
			CIFailedInGroup:     pr.RemovalCIFailure,
			RequiredChecksGreen: pr.RequiredChecksGreen,
			RequeueCount:        in.RequeueCount,
			Merged:              pr.Merged,
			Stopped:             in.Stopped,
			RemovedAt:           pr.RemovalAt,
			Now:                 a.now(),
			BaseBranch:          in.BaseBranch,
			Branch:              pr.HeadRef,
			HeadSHA:             pr.HeadSHA,
		})
		out.State = "removed_from_merge_queue"
		out.RemovalReason = pr.RemovalReason
		out.RemovalClass = dec.Class
		out.QueueAction = dec.Action
		out.BackoffSeconds = int(dec.WaitBackoff.Seconds())
		out.WaitDuration = dec.WaitBackoff
		out.NeedsRebase = dec.NeedsRebase
		out.FeedbackSummary = dec.FeedbackSummary
		out.AlertMessage = dec.AlertMessage
		return out, nil
	case pr.ReviewApproved && pr.RequiredChecksGreen:
		out.State = "ready_to_enqueue"
		out.ReadyToEnqueue = true
		return out, nil
	case strings.TrimSpace(pr.FeedbackSummary) != "":
		out.State = "changes_requested"
		out.FeedbackSummary = pr.FeedbackSummary
		return out, nil
	default:
		out.State = "waiting"
		out.NextPollSeconds = 30
		return out, nil
	}
}

// RecordStopGeneration atomically increments stop_generation in Postgres before
// any compensation or cancellation completes.
func (a *AuthorApplyActivities) RecordStopGeneration(ctx context.Context, in RecordStopGenerationInput) (RecordStopGenerationResult, error) {
	if a.Fencing == nil {
		return RecordStopGenerationResult{}, errors.New("author-apply: work-item fencing client not configured")
	}
	gen, err := a.Fencing.StopWorkItem(ctx, in.WorkItemKey)
	if err != nil {
		return RecordStopGenerationResult{}, err
	}
	return RecordStopGenerationResult{
		WorkItemKey:    gen.WorkItemKey,
		StopGeneration: gen.StopGeneration,
		State:          gen.State,
	}, nil
}

// CompensateStop runs HOME-138-1 compensation for a stopped work item.
func (a *AuthorApplyActivities) CompensateStop(ctx context.Context, in StopCompensationInput) (StopCompensationResult, error) {
	return CompensateStoppedWorkItem(ctx, a.Fencing, a.GitHub, a.Tracker, in)
}

// RecordTrackerReceipt dispatches a keyed itsaplan upsert or proposal decision
// (409 Conflict is non-retryable via conflict.WrapHTTPStatus).
func (a *AuthorApplyActivities) RecordTrackerReceipt(ctx context.Context, in RecordTrackerReceiptInput) (RecordTrackerReceiptResult, error) {
	if a.Tracker == nil {
		return RecordTrackerReceiptResult{}, errors.New("author-apply: tracker client not configured")
	}
	switch strings.TrimSpace(in.Kind) {
	case "human_gate":
		r, err := a.Tracker.PutHumanGate(ctx, in.ProjectKey, in.LogicalKey, HumanGateRequest{
			Title:            in.Title,
			Description:      in.Body,
			AdoptIssueID:     in.AdoptIssueID,
			ExpectedRevision: in.ExpectedRevision,
		})
		if err != nil {
			return RecordTrackerReceiptResult{}, err
		}
		return RecordTrackerReceiptResult{ID: r.ID, Revision: r.Revision, Created: r.Created}, nil
	case "run_receipt":
		r, err := a.Tracker.PutRunReceipt(ctx, in.IssueID, in.LogicalKey, RunReceiptRequest{
			Body:             in.Body,
			RunID:            in.RunID,
			TurnID:           in.TurnID,
			Status:           in.Status,
			Summary:          in.Summary,
			Metadata:         in.Metadata,
			ExpectedRevision: in.ExpectedRevision,
		})
		if err != nil {
			return RecordTrackerReceiptResult{}, err
		}
		return RecordTrackerReceiptResult{ID: r.ID, Revision: r.Revision, Created: r.Created}, nil
	case "proposal":
		r, err := a.Tracker.PutProposal(ctx, in.ProjectKey, in.LogicalKey, ProposalRequest{
			Title:            in.Title,
			Description:      in.Body,
			Choices:          in.Choices,
			ExpectedRevision: in.ExpectedRevision,
		})
		if err != nil {
			return RecordTrackerReceiptResult{}, err
		}
		return RecordTrackerReceiptResult{ID: r.ID, Revision: r.Revision, Created: r.Created, Decided: r.Decided, Decision: r.Decision}, nil
	case "decide":
		r, err := a.Tracker.DecideProposal(ctx, in.ProjectKey, in.LogicalKey, DecideProposalRequest{
			Decision:         in.Decision,
			Choice:           in.Choice,
			Comment:          in.Body,
			ExpectedRevision: in.ExpectedRevision,
			IdempotencyKey:   in.IdempotencyKey,
		})
		if err != nil {
			return RecordTrackerReceiptResult{}, err
		}
		return RecordTrackerReceiptResult{ID: r.ID, CommentID: r.CommentID, Revision: r.Revision, Created: r.Created, Decided: r.Decided, Decision: r.Decision}, nil
	case "comment":
		r, err := a.Tracker.PutComment(ctx, in.IssueID, in.LogicalKey, CommentRequest{
			Body:             in.Body,
			ExpectedRevision: in.ExpectedRevision,
		})
		if err != nil {
			return RecordTrackerReceiptResult{}, err
		}
		return RecordTrackerReceiptResult{ID: r.ID, Revision: r.Revision, Created: r.Created}, nil
	default:
		return RecordTrackerReceiptResult{}, fmt.Errorf("unknown tracker receipt kind %q", in.Kind)
	}
}

// RunGuardedPushProbe executes the synthetic author-apply guarded-push canary probe.
func (a *AuthorApplyActivities) RunGuardedPushProbe(ctx context.Context, in CanaryProbeInput) (CanaryProbeResult, error) {
	return RunGuardedPushCanaryProbe(ctx, a.PushGuard, a.GitHub, a.BaseRepoDir, in)
}

func digestStrings(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

func normalizeLineEndings(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}
