// invariant: HOME-1520-1
// invariant: HOME-1520-2
// invariant: HOME-1520-3
// invariant: HOME-1520-4
package schedules

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Escaped-defect 14-day scan (HOME-1520-1..4).
// For 14 days after a factory merge (with a 6-hour lag behind clock for merge
// queue settling), scans fix commits on main touching the merge's non-generated
// files whose deleted/changed lines blame to the original merge commit.

const (
	EscapeWindow            = 14 * 24 * time.Hour
	EscapeLag               = 6 * time.Hour
	EscapeBackfill          = 35 * 24 * time.Hour
	EscapeJudgeWindow       = 24 * time.Hour
	EscapeFingerprintPrefix = "homelab:metrics:escape:"
	MaxEscapeFiles          = 60
	MaxEscapeFixes          = 20
	MaxEscapeFailures       = 6

	EscapeRuleCandidate       = "candidate"
	EscapeRuleRevert          = "revert"
	EscapeRuleSameIssue       = "same_issue"
	EscapeRulePlannedFollowUp = "planned_follow_up"

	EscapeStateCandidate   = "candidate"
	EscapeStateConfirmed   = "confirmed"
	EscapeStateUnconfirmed = "unconfirmed"
	EscapeStateRejected    = "rejected"
)

var (
	fixSubjectRE     = regexp.MustCompile(`(?i)^(fix(\([^)]*\))?!?:|revert(\([^)]*\))?!?:|revert ")`)
	revertSubjectRE  = regexp.MustCompile(`(?i)^(revert(\([^)]*\))?!?:|revert ")`)
	escapeRefsLineRE = regexp.MustCompile(`(?m)^Refs:?[ \t]+([A-Z][A-Z0-9]*-[0-9]+(?:[ \t,]+[A-Z][A-Z0-9]*-[0-9]+)*)`)
	escapeKeyWordRE  = regexp.MustCompile(`[A-Z][A-Z0-9]*-[0-9]+`)
	hunkHeaderRE     = regexp.MustCompile(`^@@ -(\d+)`)

	generatedFilePatterns = []string{
		"*.sha256",
		"*.lock",
		"*lock.json",
		"*-lock.yaml",
		"go.sum",
	}
)

// IsGeneratedFile reports whether filePath matches a generated/lockfile pattern
// excluded from escaped-defect attribution.
func IsGeneratedFile(filePath string) bool {
	base := path.Base(filePath)
	for _, pat := range generatedFilePatterns {
		if ok, _ := path.Match(pat, base); ok {
			return true
		}
	}
	return false
}

// DeletedLines extracts old-side line numbers deleted or modified by a unified diff patch.
func DeletedLines(patch string) []int {
	var out []int
	old := 0
	for _, line := range strings.Split(patch, "\n") {
		switch {
		case strings.HasPrefix(line, "@@"):
			m := hunkHeaderRE.FindStringSubmatch(line)
			if m == nil {
				return out
			}
			old, _ = strconv.Atoi(m[1])
		case old == 0:
		case strings.HasPrefix(line, "-"):
			out = append(out, old)
			old++
		case strings.HasPrefix(line, " "):
			old++
		}
	}
	return out
}

// BlameRange represents one contiguous line range attributed to a commit SHA.
type BlameRange struct {
	Start  int
	End    int
	Commit string
}

// BlamedTo reports whether any deleted/changed line in lines blames to mergeSHA.
func BlamedTo(ranges []BlameRange, lines []int, mergeSHA string) bool {
	for _, r := range ranges {
		if !strings.EqualFold(r.Commit, mergeSHA) {
			continue
		}
		for _, n := range lines {
			if n >= r.Start && n <= r.End {
				return true
			}
		}
	}
	return false
}

// EscapeFinding is one attributed fix commit touching a prior factory merge.
type EscapeFinding struct {
	NodeID    string
	Behaviour string
	FixSHA    string
	FixedAt   time.Time
	Subject   string
	Paths     []string
	Rule      string
}

// ClassifyEscape applies HOME-1520-2 deterministic exclusion rules:
// reverts stay in change failure, same-issue fixes and planned follow-ups named
// in the original commit message are excluded, and remaining fixes become candidates.
func ClassifyEscape(nodeID, origIssue, origMessage, fixMessage, fixSHA string, fixedAt time.Time, paths []string) EscapeFinding {
	subject, _, _ := strings.Cut(fixMessage, "\n")
	var refs []string
	for _, m := range escapeRefsLineRE.FindAllStringSubmatch(fixMessage, -1) {
		refs = append(refs, escapeKeyWordRE.FindAllString(m[1], -1)...)
	}
	behaviour := strings.ToLower(shortSHA(fixSHA))
	if len(refs) > 0 {
		behaviour = strings.ToLower(refs[0])
	}
	esc := EscapeFinding{
		NodeID:    nodeID,
		Behaviour: behaviour,
		FixSHA:    fixSHA,
		FixedAt:   fixedAt,
		Subject:   subject,
		Paths:     paths,
		Rule:      EscapeRuleCandidate,
	}
	switch {
	case revertSubjectRE.MatchString(subject):
		esc.Rule = EscapeRuleRevert
	case containsFold(refs, origIssue):
		esc.Rule = EscapeRuleSameIssue
	case mentionsAnyKey(origMessage, refs):
		esc.Rule = EscapeRulePlannedFollowUp
	}
	return esc
}

// EscapeKey formats the canonical defect key "{pr}-{behaviour}".
func EscapeKey(prNumber int, behaviour string) string {
	return fmt.Sprintf("%d-%s", prNumber, behaviour)
}

// DeriveEscapeState derives a defect's state (HOME-1520-2):
// non-candidates are rejected; candidates confirm ONLY when a replay-case
// proposal has been filed; unconfirmed only 24h after first shown to planner.
func DeriveEscapeState(rule string, replayProposalFiled bool, shownAt, now time.Time) string {
	switch {
	case rule != EscapeRuleCandidate:
		return EscapeStateRejected
	case replayProposalFiled:
		return EscapeStateConfirmed
	case shownAt.IsZero() || now.Sub(shownAt) < EscapeJudgeWindow:
		return EscapeStateCandidate
	default:
		return EscapeStateUnconfirmed
	}
}

// EscapeWeekCounts holds confirmed/unconfirmed/rejected counts for a complete merge week.
type EscapeWeekCounts struct {
	Confirmed   int `json:"confirmed"`
	Unconfirmed int `json:"unconfirmed"`
	Rejected    int `json:"rejected"`
}

// EscapeWeekSummary reports one UTC Monday merge week (HOME-1520-3).
// EscapedDefects and EscapeRate MUST remain nil until every merge in the week
// has a complete (non-partial) 14-day scan and zero candidates await judgment.
type EscapeWeekSummary struct {
	Week           string            `json:"week"`
	Merged         int               `json:"merged"`
	Scanned        int               `json:"scanned"`
	Partial        int               `json:"partial"`
	Pending        int               `json:"pending"`
	Complete       bool              `json:"complete"`
	FoundSoFar     int               `json:"found_so_far"`
	EscapedDefects *EscapeWeekCounts `json:"escaped_defects"`
	EscapeRate     *float64          `json:"escape_rate"`
}

// WeeklyMergeScanRecord summarizes one merged PR's 14-day scan completion and defects.
type WeeklyMergeScanRecord struct {
	MergedAt     time.Time
	ScanComplete bool
	Partial      bool
	DefectStates []string
}

// ComputeWeeklyEscapeSummary computes HOME-1520-3 week metrics, enforcing nil
// counts and rate whenever any merge is unscanned, partial, or has pending candidates.
func ComputeWeeklyEscapeSummary(week string, merges []WeeklyMergeScanRecord) EscapeWeekSummary {
	s := EscapeWeekSummary{
		Week:   week,
		Merged: len(merges),
	}
	var counts EscapeWeekCounts
	for _, m := range merges {
		if m.Partial {
			s.Partial++
		} else if m.ScanComplete {
			s.Scanned++
		}
		for _, st := range m.DefectStates {
			s.FoundSoFar++
			switch st {
			case EscapeStateCandidate:
				s.Pending++
			case EscapeStateConfirmed:
				counts.Confirmed++
			case EscapeStateUnconfirmed:
				counts.Unconfirmed++
			case EscapeStateRejected:
				counts.Rejected++
			}
		}
	}
	s.Complete = s.Merged > 0 && s.Scanned == s.Merged && s.Partial == 0 && s.Pending == 0
	if s.Complete {
		c := counts
		rate := float64(c.Confirmed) / float64(s.Merged)
		s.EscapedDefects = &c
		s.EscapeRate = &rate
	}
	return s
}

// EvalEscapeCase represents a reviewer eval case linked to an escaped defect (HOME-1520-4).
type EvalEscapeCase struct {
	ID        string
	EscapeKey string
	Answer    string
}

// ValidateEvalEscapeCases enforces HOME-1520-4: refuses duplicate cases for the
// same escaped defect key and refuses any escape case missing an answer.
func ValidateEvalEscapeCases(cases []EvalEscapeCase) error {
	seen := make(map[string]string, len(cases))
	for _, c := range cases {
		key := strings.TrimSpace(c.EscapeKey)
		if key == "" {
			continue
		}
		if strings.TrimSpace(c.Answer) == "" {
			return fmt.Errorf("escape eval case %q (%s) is missing an answer", c.ID, key)
		}
		norm := strings.ToLower(key)
		if prev, dup := seen[norm]; dup {
			return fmt.Errorf("duplicate escape eval case for %s: %q and %q", key, prev, c.ID)
		}
		seen[norm] = c.ID
	}
	return nil
}

// EscapeCommitFile is one modified file in a commit diff.
type EscapeCommitFile struct {
	Path    string
	Patch   string
	Changes int
}

// EscapeCommitDetail is a full commit with parent SHA and changed files.
type EscapeCommitDetail struct {
	SHA       string
	ParentSHA string
	Message   string
	Truncated bool
	Files     []EscapeCommitFile
}

// EscapeCommitSummary is a commit summary returned by path history queries.
type EscapeCommitSummary struct {
	SHA     string
	Message string
	At      time.Time
}

// DueEscapeScan describes one factory merge due for a 14-day escape scan page.
type DueEscapeScan struct {
	NodeID   string
	Repo     string
	Branch   string
	MergeSHA string
	IssueKey string
	MergedAt time.Time
	Since    time.Time
	SinceSHA string
	Until    time.Time
	Failures int
}

// EscapeScanGitHub abstracts GitHub reads for the escaped-defect scan.
type EscapeScanGitHub interface {
	GetCommit(ctx context.Context, repo, sha string) (*EscapeCommitDetail, error)
	ListPathCommits(ctx context.Context, repo, branch, filePath string, since, until time.Time) ([]EscapeCommitSummary, error)
	GetBlame(ctx context.Context, repo, commitSHA, filePath string) ([]BlameRange, error)
}

// EscapeScanStore abstracts durable escape_scan cursors and idempotent findings.
type EscapeScanStore interface {
	NextDueScan(ctx context.Context, now time.Time) (*DueEscapeScan, error)
	PersistScanBound(ctx context.Context, nodeID string, since, until time.Time) error
	CommitEscapePage(ctx context.Context, nodeID string, found []EscapeFinding, next time.Time, nextSHA string, done, partial bool, at time.Time) error
	RecordScanFailure(ctx context.Context, nodeID string, retryAt time.Time) error
}

// EscapeScanResult is the compact (< 16 KiB) result of one escaped-defect pass.
type EscapeScanResult struct {
	PagesScanned     int  `json:"pages_scanned"`
	FindingsRecorded int  `json:"findings_recorded"`
	PartialScans     int  `json:"partial_scans"`
	HasMore          bool `json:"has_more"`
}

// EscapeDefectScanner executes bounded pages of the HOME-1520-1..4 scan.
type EscapeDefectScanner struct {
	Store    EscapeScanStore
	GitHub   EscapeScanGitHub
	MaxPages int
	Now      func() time.Time
}

func (s *EscapeDefectScanner) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Scan processes up to MaxPages due escape scan pages idempotently.
func (s *EscapeDefectScanner) Scan(ctx context.Context) (EscapeScanResult, error) {
	if s.Store == nil || s.GitHub == nil {
		return EscapeScanResult{}, errors.New("escaped defect scan: store and github are required")
	}
	maxPages := s.MaxPages
	if maxPages <= 0 {
		maxPages = 10
	}

	var res EscapeScanResult
	now := s.now()

	for page := 0; page < maxPages; page++ {
		due, err := s.Store.NextDueScan(ctx, now)
		if err != nil {
			return res, err
		}
		if due == nil {
			return res, nil
		}
		if err := s.Store.PersistScanBound(ctx, due.NodeID, due.Since, due.Until); err != nil {
			return res, err
		}

		found, nextTime, nextSHA, done, partial, err := s.scanOnePage(ctx, *due)
		if err != nil {
			if due.Failures+1 < MaxEscapeFailures {
				_ = s.Store.RecordScanFailure(ctx, due.NodeID, now.Add(time.Hour))
				return res, err
			}
			// After MaxEscapeFailures consecutive failures, skip to bound and mark partial.
			found, nextTime, nextSHA, done, partial = nil, due.Until, "", true, true
		}
		if err := s.Store.CommitEscapePage(ctx, due.NodeID, found, nextTime, nextSHA, done, partial, now); err != nil {
			return res, err
		}
		res.PagesScanned++
		res.FindingsRecorded += len(found)
		if partial {
			res.PartialScans++
		}
	}

	// Check if more work remains so ScheduledPassWorkflow can ContinueAsNew.
	more, err := s.Store.NextDueScan(ctx, now)
	if err == nil && more != nil {
		res.HasMore = true
	}
	return res, nil
}

func (s *EscapeDefectScanner) scanOnePage(ctx context.Context, due DueEscapeScan) ([]EscapeFinding, time.Time, string, bool, bool, error) {
	orig, err := s.GitHub.GetCommit(ctx, due.Repo, due.MergeSHA)
	if err != nil {
		return nil, time.Time{}, "", false, false, err
	}
	var nonGen []string
	for _, f := range orig.Files {
		if !IsGeneratedFile(f.Path) {
			nonGen = append(nonGen, f.Path)
		}
	}
	partial := orig.Truncated || len(nonGen) > MaxEscapeFiles
	inOrig := make(map[string]bool, min(len(nonGen), MaxEscapeFiles))
	for i, p := range nonGen {
		if i == MaxEscapeFiles {
			break
		}
		inOrig[p] = true
	}
	paths := make([]string, 0, len(inOrig))
	for p := range inOrig {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	fixes := make(map[string]EscapeCommitSummary)
	for _, p := range paths {
		list, err := s.GitHub.ListPathCommits(ctx, due.Repo, due.Branch, p, due.Since, due.Until)
		if err != nil {
			return nil, time.Time{}, "", false, false, err
		}
		for _, c := range list {
			subj, _, _ := strings.Cut(c.Message, "\n")
			if strings.EqualFold(c.SHA, due.MergeSHA) || !c.At.After(due.MergedAt) || !afterEscapeCursor(c, due.Since, due.SinceSHA) || !fixSubjectRE.MatchString(subj) {
				continue
			}
			fixes[c.SHA] = c
		}
	}

	ordered := make([]EscapeCommitSummary, 0, len(fixes))
	for _, c := range fixes {
		ordered = append(ordered, c)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if !ordered[i].At.Equal(ordered[j].At) {
			return ordered[i].At.Before(ordered[j].At)
		}
		return ordered[i].SHA < ordered[j].SHA
	})

	nextTime, nextSHA, done := due.Until, "", true
	if len(ordered) > MaxEscapeFixes {
		ordered = ordered[:MaxEscapeFixes]
		last := ordered[len(ordered)-1]
		nextTime, nextSHA, done = last.At, last.SHA, false
	}

	var found []EscapeFinding
	for _, c := range ordered {
		fix, err := s.GitHub.GetCommit(ctx, due.Repo, c.SHA)
		if err != nil {
			return nil, time.Time{}, "", false, false, err
		}
		if fix.ParentSHA == "" {
			continue
		}
		partial = partial || fix.Truncated
		var hit []string
		for _, ch := range fix.Files {
			if !inOrig[ch.Path] {
				continue
			}
			if ch.Patch == "" {
				partial = partial || ch.Changes > 0
				continue
			}
			lines := DeletedLines(ch.Patch)
			if len(lines) == 0 {
				continue
			}
			ranges, err := s.GitHub.GetBlame(ctx, due.Repo, fix.ParentSHA, ch.Path)
			if err != nil {
				return nil, time.Time{}, "", false, false, err
			}
			if BlamedTo(ranges, lines, due.MergeSHA) {
				hit = append(hit, ch.Path)
			}
		}
		if len(hit) > 0 {
			found = append(found, ClassifyEscape(due.NodeID, due.IssueKey, orig.Message, fix.Message, c.SHA, c.At, hit))
		}
	}
	return found, nextTime, nextSHA, done, partial, nil
}

func afterEscapeCursor(c EscapeCommitSummary, at time.Time, sha string) bool {
	return c.At.After(at) || (c.At.Equal(at) && c.SHA > sha)
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func containsFold(items []string, target string) bool {
	if target == "" {
		return false
	}
	for _, item := range items {
		if strings.EqualFold(item, target) {
			return true
		}
	}
	return false
}

func mentionsAnyKey(text string, keys []string) bool {
	if len(keys) == 0 {
		return false
	}
	for _, word := range escapeKeyWordRE.FindAllString(text, -1) {
		if containsFold(keys, word) {
			return true
		}
	}
	return false
}
