// invariant: HOME-1572-1
package schedules

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Session-merged PR Closes reconciliation scan (HOME-1572-1).
// A merged PR with no Factory work item moves each open issue named by a
// `Closes HOME-N` line to Done once, or files a blocking Activate follow-up
// first. It never changes a person's, closed, or Refs-only issue, never skips
// an open issue that no person owns (an issue assigned to Joe is his only when
// someone else authored the PR), and periodic scanning with a 24h overlap
// recovers missed webhooks.

const (
	SessionMergeOverlapWindow = 24 * time.Hour

	SessionOutcomeScanned  = "scanned"
	SessionOutcomePending  = "pending"
	SessionOutcomeDone     = "done"
	SessionOutcomeFollowup = "followup"
	SessionOutcomeSkipped  = "skipped"
	SessionOutcomeError    = "error"

	SkipOtherProject    = "other_project"
	SkipRelatedOnly     = "related_only"
	SkipNotFound        = "not_found"
	SkipArchived        = "archived"
	SkipAlreadyDone     = "already_done"
	SkipCanceled        = "canceled"
	SkipHumanOwned      = "human_owned"
	SkipFactoryActive   = "factory_active"
	SkipClosedElsewhere = "closed_elsewhere"
)

var (
	closesLineRE     = regexp.MustCompile(`^Closes:?\s+([A-Z][A-Z0-9]*-[1-9][0-9]*(?:\s*,\s*[A-Z][A-Z0-9]*-[1-9][0-9]*)*)\.?(?:\s+(Refs\b.*))?$`)
	refsLineRE       = regexp.MustCompile(`^Refs:?\s`)
	issueKeyRE       = regexp.MustCompile(`\b[A-Z][A-Z0-9]*-[1-9][0-9]*\b`)
	activationLineRE = regexp.MustCompile(`^Activation:\s*(.*)$`)
)

func scanNonFencedLines(texts []string, fn func(string)) {
	for _, text := range texts {
		fenced := false
		for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
				fenced = !fenced
				continue
			}
			if !fenced {
				fn(trimmed)
			}
		}
	}
}

// ClosingKeys extracts issue keys from `Closes KEY[, KEY...]` lines outside
// fenced code blocks and separates `Refs`-only keys into related.
func ClosingKeys(texts ...string) (closes, related []string) {
	seen := make(map[string]bool)
	var refs []string
	scanNonFencedLines(texts, func(line string) {
		if m := closesLineRE.FindStringSubmatch(line); m != nil {
			for _, k := range issueKeyRE.FindAllString(m[1], -1) {
				if !seen[k] {
					seen[k] = true
					closes = append(closes, k)
				}
			}
			refs = append(refs, issueKeyRE.FindAllString(m[2], -1)...)
		} else if refsLineRE.MatchString(line) {
			refs = append(refs, issueKeyRE.FindAllString(line, -1)...)
		}
	})
	for _, k := range refs {
		if !seen[k] {
			seen[k] = true
			related = append(related, k)
		}
	}
	return closes, related
}

// SessionActivation reports whether any `Activation:` line outside fenced code
// blocks indicates a pending activation step (any non-empty value other than "none").
func SessionActivation(texts ...string) bool {
	pending := false
	scanNonFencedLines(texts, func(line string) {
		if m := activationLineRE.FindStringSubmatch(line); m != nil {
			v := strings.TrimSpace(m[1])
			pending = pending || (v != "" && !strings.EqualFold(strings.TrimSuffix(v, "."), "none"))
		}
	})
	return pending
}

// SessionMergePR describes one merged pull request returned by GitHub.
type SessionMergePR struct {
	Number         int
	URL            string
	Title          string
	Body           string
	AuthorLogin    string
	MergeSHA       string
	HeadSHA        string
	MergedAt       time.Time
	CommitMessages []string
}

// SessionMergeIssue describes the authoritative tracker state of an issue named
// in a `Closes` line.
type SessionMergeIssue struct {
	ID                    int64
	Key                   string
	Project               string
	State                 string // "open", "completed", "canceled"
	Archived              bool
	Labels                []string
	AssigneeUsername      string
	AssigneeIsAgent       bool
	HasDelegate           bool
	HasOpenActivateFilter bool
	FactoryWorkItemActive bool
}

// SessionMergeOwnershipConfig identifies the session user and owner identities
// for HOME-1572-1 ownership checks.
type SessionMergeOwnershipConfig struct {
	Project     string
	SessionUser string // e.g. "joesessions"
	OwnerUser   string // e.g. "joe"
	OwnerLogin  string // e.g. "jomcgi"
}

// IsHumanOwnedForSessionMerge applies HOME-1572-1 ownership rules:
//   - `human` or `needs-human` label always protects the issue.
//   - unassigned, agent assignee, SessionUser, or delegated => not human owned.
//   - assigned to OwnerUser AND PR authored by OwnerLogin => Joe's own instruction (not human owned).
//   - assigned to OwnerUser when another author wrote the PR, or any other person => protected.
func IsHumanOwnedForSessionMerge(is SessionMergeIssue, cfg SessionMergeOwnershipConfig, prAuthorLogin string) bool {
	for _, lbl := range is.Labels {
		l := strings.ToLower(strings.TrimSpace(lbl))
		if l == "human" || l == "needs-human" {
			return true
		}
	}
	if is.HasDelegate {
		return false
	}
	assignee := strings.TrimSpace(is.AssigneeUsername)
	if assignee == "" || is.AssigneeIsAgent {
		return false
	}
	if cfg.SessionUser != "" && strings.EqualFold(assignee, cfg.SessionUser) {
		return false
	}
	if cfg.OwnerUser != "" && cfg.OwnerLogin != "" &&
		strings.EqualFold(assignee, cfg.OwnerUser) &&
		strings.EqualFold(strings.TrimSpace(prAuthorLogin), cfg.OwnerLogin) {
		return false
	}
	return true
}

// SessionMergeRecord tracks one (binding, pr_number, issue_key) reconciliation row.
type SessionMergeRecord struct {
	Binding     string
	PRNumber    int
	IssueKey    string
	Outcome     string
	Reason      string
	FollowupID  int64
	MoveStarted bool
}

// SessionMergeStore persists scan checkpoints and per-(PR, issue) idempotency rows.
type SessionMergeStore interface {
	GetCheckpoint(ctx context.Context, binding string) (time.Time, error)
	AdvanceCheckpoint(ctx context.Context, binding string, until time.Time) error
	IsPRScanned(ctx context.Context, binding string, prNumber int) (bool, error)
	IsFactoryOwnedPR(ctx context.Context, binding string, prNumber int) (bool, error)
	GetRecord(ctx context.Context, binding string, prNumber int, issueKey string) (*SessionMergeRecord, error)
	MarkPRScanned(ctx context.Context, binding string, prNumber int, mergeSHA string, at time.Time) error
	MarkMoveStarted(ctx context.Context, binding string, prNumber int, issueKey string, at time.Time) error
	RecordFollowup(ctx context.Context, binding string, prNumber int, issueKey string, followupID int64) error
	Settle(ctx context.Context, binding string, prNumber int, issueKey, outcome, reason string, at time.Time) error
}

// SessionMergeGitHub lists merged PRs since a checkpoint.
type SessionMergeGitHub interface {
	ListMergedPRs(ctx context.Context, repo, baseBranch string, since time.Time) ([]SessionMergePR, error)
}

// SessionMergeTracker reads and updates itsaplan issues idempotently.
type SessionMergeTracker interface {
	GetIssueByKey(ctx context.Context, project, key string) (*SessionMergeIssue, error)
	CreateActivateFollowup(ctx context.Context, project string, parentIssueID int64, idempotencyKey, title, body string) (int64, error)
	CloseIssueDone(ctx context.Context, issueID int64, commentKey, commentBody string) error
}

// SessionMergeScanResult is the compact (< 16 KiB) result of one scan pass.
type SessionMergeScanResult struct {
	PRsScanned     int `json:"prs_scanned"`
	FactorySkipped int `json:"factory_skipped"`
	IssuesClosed   int `json:"issues_closed"`
	FollowupsFiled int `json:"followups_filed"`
	IssuesSkipped  int `json:"issues_skipped"`
	IssuesErrored  int `json:"issues_errored"`
}

// SessionMergeScanner executes HOME-1572-1 session-merged PR Closes reconciliation.
type SessionMergeScanner struct {
	Store      SessionMergeStore
	GitHub     SessionMergeGitHub
	Tracker    SessionMergeTracker
	Binding    string
	Repo       string
	BaseBranch string
	Lookback   time.Duration
	Ownership  SessionMergeOwnershipConfig
	Now        func() time.Time
}

func (s *SessionMergeScanner) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Scan reads merged PRs since (checkpoint - 24h overlap), skips factory-owned
// PRs, reconciles `Closes <Project>-N` lines, and advances the checkpoint.
func (s *SessionMergeScanner) Scan(ctx context.Context) (SessionMergeScanResult, error) {
	if s.Store == nil || s.GitHub == nil || s.Tracker == nil {
		return SessionMergeScanResult{}, errors.New("session merge scan: store, github, and tracker are required")
	}
	project := s.Ownership.Project
	if project == "" {
		project = "HOME"
	}
	baseBranch := s.BaseBranch
	if baseBranch == "" {
		baseBranch = "main"
	}
	lookback := s.Lookback
	if lookback <= 0 {
		lookback = 7 * 24 * time.Hour
	}

	now := s.now()
	since, err := s.Store.GetCheckpoint(ctx, s.Binding)
	if err != nil {
		return SessionMergeScanResult{}, err
	}
	if since.IsZero() {
		since = now.Add(-lookback)
	}
	until := now.Truncate(time.Second)

	prs, err := s.GitHub.ListMergedPRs(ctx, s.Repo, baseBranch, since.Add(-SessionMergeOverlapWindow))
	if err != nil {
		return SessionMergeScanResult{}, err
	}

	var res SessionMergeScanResult
	var errs []error
	for _, pr := range prs {
		scanned, err := s.Store.IsPRScanned(ctx, s.Binding, pr.Number)
		if err != nil {
			errs = append(errs, fmt.Errorf("pr #%d scanned check: %w", pr.Number, err))
			continue
		}
		if scanned {
			continue
		}
		res.PRsScanned++

		owned, err := s.Store.IsFactoryOwnedPR(ctx, s.Binding, pr.Number)
		if err != nil {
			errs = append(errs, fmt.Errorf("pr #%d ownership check: %w", pr.Number, err))
			continue
		}
		if owned {
			res.FactorySkipped++
			if err := s.Store.MarkPRScanned(ctx, s.Binding, pr.Number, pr.MergeSHA, now); err != nil {
				errs = append(errs, fmt.Errorf("pr #%d mark scanned: %w", pr.Number, err))
			}
			continue
		}

		texts := append([]string{pr.Title, pr.Body}, pr.CommitMessages...)
		closes, related := ClosingKeys(texts...)
		pendingActivation := SessionActivation(texts...)

		// Count related-only keys in the target project as skipped (never closed).
		for _, k := range related {
			if strings.HasPrefix(k, project+"-") {
				res.IssuesSkipped++
			}
		}

		allOK := true
		for _, key := range closes {
			if !strings.HasPrefix(key, project+"-") {
				res.IssuesSkipped++
				continue
			}
			if err := s.reconcileIssue(ctx, project, pr, key, pendingActivation, now, &res); err != nil {
				allOK = false
				errs = append(errs, fmt.Errorf("pr #%d/%s: %w", pr.Number, key, err))
			}
		}
		if allOK {
			if err := s.Store.MarkPRScanned(ctx, s.Binding, pr.Number, pr.MergeSHA, now); err != nil {
				errs = append(errs, fmt.Errorf("pr #%d mark scanned: %w", pr.Number, err))
			}
		}
	}

	if err := s.Store.AdvanceCheckpoint(ctx, s.Binding, until); err != nil {
		errs = append(errs, err)
	}
	return res, errors.Join(errs...)
}

func (s *SessionMergeScanner) reconcileIssue(
	ctx context.Context,
	project string,
	pr SessionMergePR,
	key string,
	pendingActivation bool,
	now time.Time,
	res *SessionMergeScanResult,
) error {
	existing, err := s.Store.GetRecord(ctx, s.Binding, pr.Number, key)
	if err != nil {
		return err
	}
	if existing != nil && (existing.Outcome == SessionOutcomeDone || existing.Outcome == SessionOutcomeSkipped) {
		return nil
	}

	issue, err := s.Tracker.GetIssueByKey(ctx, project, key)
	if err != nil {
		return err
	}
	if issue == nil {
		res.IssuesSkipped++
		return s.Store.Settle(ctx, s.Binding, pr.Number, key, SessionOutcomeSkipped, SkipNotFound, now)
	}

	skipReason := classifySessionSkip(*issue, s.Ownership, pr.AuthorLogin)
	if skipReason != "" {
		res.IssuesSkipped++
		return s.Store.Settle(ctx, s.Binding, pr.Number, key, SessionOutcomeSkipped, skipReason, now)
	}

	// Never move an issue to Done a second time if a prior Done move may have
	// already reached the tracker and a person reopened it (HOME-1572-1).
	if existing != nil && existing.MoveStarted {
		res.IssuesErrored++
		return s.Store.Settle(ctx, s.Binding, pr.Number, key, SessionOutcomeError, "a Done move started but the issue is open again", now)
	}

	if pendingActivation || issue.HasOpenActivateFilter {
		if existing != nil && existing.FollowupID > 0 {
			return nil
		}
		idempKey := fmt.Sprintf("session-merge-activate/%s/%d/%s", s.Binding, pr.Number, key)
		title := fmt.Sprintf("Activate %s after PR #%d", key, pr.Number)
		body := fmt.Sprintf("Merged PR #%d (%s) names `Closes %s` with a pending activation step.\n\nComplete activation and close this follow-up so %s can move to Done.",
			pr.Number, pr.MergeSHA, key, key)
		fid, err := s.Tracker.CreateActivateFollowup(ctx, project, issue.ID, idempKey, title, body)
		if err != nil {
			return err
		}
		if err := s.Store.RecordFollowup(ctx, s.Binding, pr.Number, key, fid); err != nil {
			return err
		}
		res.FollowupsFiled++
		return s.Store.Settle(ctx, s.Binding, pr.Number, key, SessionOutcomeFollowup, "", now)
	}

	if err := s.Store.MarkMoveStarted(ctx, s.Binding, pr.Number, key, now); err != nil {
		return err
	}
	commentKey := fmt.Sprintf("session-merge-done/%s/%d/%s", s.Binding, pr.Number, key)
	commentBody := fmt.Sprintf("Merged: %s is done.\n\n- Pull request: #%d (%s)\n- Merge: `%s`\n- Evidence: PR names `Closes %s`; activation: none.\n",
		key, pr.Number, pr.URL, pr.MergeSHA, key)
	if err := s.Tracker.CloseIssueDone(ctx, issue.ID, commentKey, commentBody); err != nil {
		return err
	}
	res.IssuesClosed++
	return s.Store.Settle(ctx, s.Binding, pr.Number, key, SessionOutcomeDone, "", now)
}

func classifySessionSkip(is SessionMergeIssue, cfg SessionMergeOwnershipConfig, prAuthorLogin string) string {
	project := cfg.Project
	if project == "" {
		project = "HOME"
	}
	switch {
	case !strings.EqualFold(is.Project, project):
		return SkipOtherProject
	case is.Archived:
		return SkipArchived
	case is.State == "completed":
		return SkipAlreadyDone
	case is.State == "canceled":
		return SkipCanceled
	case IsHumanOwnedForSessionMerge(is, cfg, prAuthorLogin):
		return SkipHumanOwned
	case is.FactoryWorkItemActive:
		return SkipFactoryActive
	default:
		return ""
	}
}

// SortedUniqueKeys returns a sorted deduplicated copy of issue keys.
func SortedUniqueKeys(keys []string) []string {
	cp := slices.Clone(keys)
	slices.Sort(cp)
	return slices.Compact(cp)
}
