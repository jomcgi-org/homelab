// invariant: HOME-1513-1
// invariant: HOME-1741-1

package author

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

const activationTitlePrefix = "Activate "

var (
	issueKeyPattern   = regexp.MustCompile(`\b([A-Z][A-Z0-9]+-[0-9]+)\b`)
	closingRefPattern = regexp.MustCompile(`(?i)\b(?:closes?|fixes?|resolves?|refs?)\s+([A-Z][A-Z0-9]+-[0-9]+)\b`)
)

// DefaultAllowedOperators are the authenticated operator identities authorized
// to invoke WorkItemWorkflow /decide and /steer updates.
var DefaultAllowedOperators = []string{"joe", "joesessions"}

// EvaluateBlockerAdmission evaluates HOME-1741-1 ("Start on merge") without
// mutating any blocker issue.
//
// A held work item may start when every blocker is either:
//  1. completed (Done) and not archived, OR
//  2. started (In Progress), not archived, carries neither "human" nor
//     "needs-human" labels, has no open PR naming it (in Closes/Refs lines,
//     factory PR body prefix, or title prefix), and its only open sub-blockers
//     are verified Activate follow-ups backed by a merged delivery.
//
// Any blocker that is canceled, backlog/unstarted, archived, human-labeled,
// named by an open PR, or missing a merged Activate follow-up keeps the hold.
func EvaluateBlockerAdmission(blockers []BlockerInfo, openPulls []OpenPullSummary) BlockerAdmissionDecision {
	decision := BlockerAdmissionDecision{
		Admitted:          true,
		MutatedAnyBlocker: false,
	}
	for _, b := range blockers {
		state := strings.ToLower(strings.TrimSpace(b.StateType))
		if state == "completed" && !b.Archived {
			continue
		}
		if rel, ok := evaluateStartOnMergeBlocker(b, openPulls); ok {
			decision.ReleasedBlockers = append(decision.ReleasedBlockers, rel)
			continue
		}
		decision.Admitted = false
		decision.BlockingKeys = append(decision.BlockingKeys, b.Identifier)
	}
	sort.Strings(decision.BlockingKeys)
	if !decision.Admitted {
		decision.HoldReason = fmt.Sprintf("waiting on blockers: %s", strings.Join(decision.BlockingKeys, ", "))
	}
	return decision
}

func evaluateStartOnMergeBlocker(b BlockerInfo, openPulls []OpenPullSummary) (ActivationRelease, bool) {
	if strings.ToLower(strings.TrimSpace(b.StateType)) != "started" || b.Archived {
		return ActivationRelease{}, false
	}
	for _, lbl := range b.Labels {
		norm := strings.ToLower(strings.TrimSpace(lbl))
		if norm == "human" || norm == "needs-human" {
			return ActivationRelease{}, false
		}
	}
	prefix := activationTitlePrefix + b.Identifier + ":"
	var followKeys []string
	for _, sub := range b.SubIssues {
		s := strings.ToLower(strings.TrimSpace(sub.StateType))
		if s == "completed" {
			continue
		}
		if s == "" || s == "canceled" || sub.Archived || !strings.HasPrefix(sub.Title, prefix) {
			return ActivationRelease{}, false
		}
		if !sub.MergedAwaitingActivation {
			return ActivationRelease{}, false
		}
		followKeys = append(followKeys, sub.Identifier)
	}
	if len(followKeys) == 0 {
		return ActivationRelease{}, false
	}
	for _, pr := range openPulls {
		if openPullNamesIssue(pr, b.Identifier) {
			return ActivationRelease{}, false
		}
	}
	sort.Strings(followKeys)
	return ActivationRelease{
		BlockerID:     b.ID,
		BlockerKey:    b.Identifier,
		ActivationKey: strings.Join(followKeys, ","),
	}, true
}

func openPullNamesIssue(pr OpenPullSummary, key string) bool {
	if strings.HasPrefix(strings.TrimSpace(pr.Body), "Factory delivery for "+key+".") {
		return true
	}
	for _, m := range closingRefPattern.FindAllStringSubmatch(pr.Title+"\n"+pr.Body, -1) {
		if len(m) >= 2 && m[1] == key {
			return true
		}
	}
	title := strings.TrimSpace(pr.Title)
	if idx := strings.Index(title, ": "); idx > 0 {
		title = title[:idx]
	}
	for _, m := range issueKeyPattern.FindAllStringSubmatch(title, -1) {
		if len(m) >= 2 && m[1] == key {
			return true
		}
	}
	return false
}

// MergeQueueRemovalInput captures the facts of a PR removed from the merge queue
// for HOME-1513-1 recovery evaluation.
type MergeQueueRemovalInput struct {
	Reason              string
	CIFailedInGroup     bool
	RequiredChecksGreen bool
	RequeueCount        int
	Merged              bool
	Stopped             bool
	RemovedAt           time.Time
	Now                 time.Time
	BaseBranch          string
	Branch              string
	HeadSHA             string
}

// MergeQueueRecoveryDecision is the deterministic HOME-1513-1 outcome.
type MergeQueueRecoveryDecision struct {
	Class           string
	Action          string
	WaitBackoff     time.Duration
	NeedsRebase     bool
	FeedbackSummary string
	AlertMessage    string
}

// ClassifyMergeQueueRemoval maps GitHub's RemovedFromMergeQueueEvent.reason and
// merge-group CI status to a HOME-1513-1 removal class.
func ClassifyMergeQueueRemoval(reason string, ciFailedInGroup bool) string {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "", "manual", "merged":
		return RemovalClassUnknown
	case "merge_conflict":
		return RemovalClassConflict
	case "invalid_merge_commit":
		return RemovalClassInvalid
	case "failed_checks":
		if ciFailedInGroup {
			return RemovalClassCI
		}
		return RemovalClassInfra
	default:
		return RemovalClassInfra
	}
}

// EvaluateMergeQueueRemoval implements HOME-1513-1:
//   - A stopped delivery never re-queues.
//   - An already-merged PR terminates cleanly.
//   - An infra removal on a green head re-queues at most MaxMergeQueueRequeues (2)
//     times with exponential backoff (5m, 10m), then surfaces an alert (never
//     parks silently).
//   - merge_conflict and invalid_merge_commit schedule a single-commit rebase round.
//   - CI failure or unknown/manual removal schedules a review round.
func EvaluateMergeQueueRemoval(in MergeQueueRemovalInput) MergeQueueRecoveryDecision {
	if in.Stopped {
		return MergeQueueRecoveryDecision{
			Class:  ClassifyMergeQueueRemoval(in.Reason, in.CIFailedInGroup),
			Action: QueueActionStopped,
		}
	}
	if in.Merged {
		return MergeQueueRecoveryDecision{
			Class:  RemovalClassUnknown,
			Action: QueueActionMerged,
		}
	}

	class := ClassifyMergeQueueRemoval(in.Reason, in.CIFailedInGroup)
	switch class {
	case RemovalClassConflict, RemovalClassInvalid:
		base := in.BaseBranch
		if base == "" {
			base = "main"
		}
		return MergeQueueRecoveryDecision{
			Class:       class,
			Action:      QueueActionRebaseRound,
			NeedsRebase: true,
			FeedbackSummary: fmt.Sprintf(
				"Merge queue removed head %s (%s). Rebuild as linear commit(s) on %s without merge commits.",
				shortSHA(in.HeadSHA), in.Reason, base,
			),
		}
	case RemovalClassCI, RemovalClassUnknown:
		return MergeQueueRecoveryDecision{
			Class:  class,
			Action: QueueActionReviewRound,
			// CI failed on the merge of the head and main, so only a turn that
			// starts from the current main can see why.
			NeedsRebase: class == RemovalClassCI,
			FeedbackSummary: fmt.Sprintf(
				"Merge queue removed head %s (%s); address failing checks or feedback.",
				shortSHA(in.HeadSHA), in.Reason,
			),
		}
	default: // RemovalClassInfra
		if !in.RequiredChecksGreen {
			return MergeQueueRecoveryDecision{
				Class:  class,
				Action: QueueActionReviewRound,
				FeedbackSummary: fmt.Sprintf(
					"Merge queue removed head %s (%s) and required checks are no longer green.",
					shortSHA(in.HeadSHA), in.Reason,
				),
			}
		}
		if in.RequeueCount >= MaxMergeQueueRequeues {
			return MergeQueueRecoveryDecision{
				Class:  class,
				Action: QueueActionAlertCapped,
				AlertMessage: fmt.Sprintf(
					"Merge queue removed green head %s (%s) after %d/%d re-queues; human attention required.",
					shortSHA(in.HeadSHA), in.Reason, in.RequeueCount, MaxMergeQueueRequeues,
				),
			}
		}
		backoff := BaseMergeQueueRequeueBackoff << in.RequeueCount
		var wait time.Duration
		if !in.RemovedAt.IsZero() && !in.Now.IsZero() {
			if rem := in.RemovedAt.Add(backoff).Sub(in.Now); rem > 0 {
				wait = rem
			}
		} else {
			wait = backoff
		}
		return MergeQueueRecoveryDecision{
			Class:       class,
			Action:      QueueActionRequeue,
			WaitBackoff: wait,
		}
	}
}

// --- Structured Review Cap State (replaces HOME-756-1..3 PR-body markers) ---

// RecordReviewRound increments the structured review round count and flags when
// the configured cap has been reached.
func (s *ReviewCapState) RecordReviewRound(headSHA string) {
	s.ReviewRounds++
	if s.MaxReviewRounds > 0 && s.ReviewRounds >= s.MaxReviewRounds {
		s.CapReached = true
		s.CappedHeadSHA = headSHA
	}
}

// DeferMediumAtCap records deferred medium finding IDs in structured workflow
// state (never via PR-body HTML comment markers) when at the review cap.
func (s *ReviewCapState) DeferMediumAtCap(headSHA string, mediumIDs []string) bool {
	if !s.CapReached || strings.TrimSpace(headSHA) == "" || s.CappedHeadSHA != headSHA {
		return false
	}
	for _, id := range mediumIDs {
		id = strings.TrimSpace(id)
		if id == "" || slices.Contains(s.DeferredMediumIDs, id) {
			continue
		}
		s.DeferredMediumIDs = append(s.DeferredMediumIDs, id)
	}
	sort.Strings(s.DeferredMediumIDs)
	return true
}

// RecordRecut records that a capped PR was closed before opening a replacement PR.
func (s *ReviewCapState) RecordRecut(closedPRNumber int) {
	if closedPRNumber > 0 && !slices.Contains(s.ClosedPRNumbers, closedPRNumber) {
		s.ClosedPRNumbers = append(s.ClosedPRNumbers, closedPRNumber)
	}
	s.RecutCount++
	s.CapReached = false
	s.CappedHeadSHA = ""
}

// --- Operator Update Validation (/decide, /steer) ---------------------------

// OperatorUpdateValidationInput carries the parameters validated before a
// WorkItemWorkflow UpdateWorkflow handler writes history.
type OperatorUpdateValidationInput struct {
	Operator         string
	AllowedOperators []string
	ExpectedHeadSHA  string
	CurrentHeadSHA   string
	ExpectedRevision int
	CurrentRevision  int
	IdempotencyKey   string
	RequireDecision  bool
	Decision         string
}

// ValidateOperatorUpdate verifies authenticated operator identity, exact head
// SHA fencing, exact revision fencing, and non-empty idempotency key.
func ValidateOperatorUpdate(in OperatorUpdateValidationInput) error {
	actor := strings.ToLower(strings.TrimSpace(in.Operator))
	if actor == "" {
		return errors.New("operator identity is required")
	}
	allowed := in.AllowedOperators
	if len(allowed) == 0 {
		allowed = DefaultAllowedOperators
	}
	authorized := false
	for _, a := range allowed {
		if strings.ToLower(strings.TrimSpace(a)) == actor {
			authorized = true
			break
		}
	}
	if !authorized {
		return fmt.Errorf("operator %q is not authorized for work-item updates", in.Operator)
	}
	if strings.TrimSpace(in.IdempotencyKey) == "" {
		return errors.New("idempotency_key is required")
	}
	if in.RequireDecision && strings.TrimSpace(in.Decision) == "" {
		return errors.New("decision is required")
	}
	if in.ExpectedRevision != in.CurrentRevision {
		return fmt.Errorf("revision mismatch: expected %d, current %d", in.ExpectedRevision, in.CurrentRevision)
	}
	expHead := strings.ToLower(strings.TrimSpace(in.ExpectedHeadSHA))
	curHead := strings.ToLower(strings.TrimSpace(in.CurrentHeadSHA))
	if curHead != "" && expHead != curHead {
		return fmt.Errorf("head_sha mismatch: expected %q, current %q", in.ExpectedHeadSHA, in.CurrentHeadSHA)
	}
	if curHead == "" && expHead != "" {
		return fmt.Errorf("head_sha mismatch: expected %q, current empty", in.ExpectedHeadSHA)
	}
	return nil
}

func shortSHA(sha string) string {
	sha = strings.TrimSpace(sha)
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
