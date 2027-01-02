// invariant: FACT-9
// invariant: FACT-11
// invariant: HOME-121-1
// invariant: HOME-278-1
// invariant: HOME-1519-1
// invariant: HOME-1519-2
package review

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/mail"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	defaultRenovateEmail     = "renovate@whitesourcesoftware.com"
	maintenanceRenovateEmail = "renovate[bot]@users.noreply.github.com"
	authorshipPrefix         = "Joe's approval by authorship: "
	maxGatePaths             = 20
	maxRoundEntries          = 50
	maxSemgrepComments       = 50
	maxSemgrepCommentChars   = 4000
	defaultSemgrepAuthor     = "semgrep-code-jomcgi-org[bot]"
)

// GatePolicy configures human-gate paths, labels, approvers, and waivers (FACT-11).
type GatePolicy struct {
	ObserveModeLenses     []string // nil uses DefaultObserveModeLenses, empty enforces all lenses
	HumanApprovers        []string
	HumanGatePaths        []string
	HumanGateLabels       []string
	TrustedCommenters     []string
	ReviewBaseBranches    map[string]string
	ReviewAuthors         []string
	SkipLabels            []string
	GeneratedPaths        []string
	MaxDiffLines          int
	MaxDiffFiles          int
	RequiredCheckAppID    int64
	ReviewAppID           int64
	AuthorApprovedEnabled bool
	RequiredChecks        []string
	Semgrep               *SemgrepConfig
}

// InScope checks the binding against the PR that GitHub returned. A draft
// or a PR outside the binding gets neither a turn nor a check.
func (p GatePolicy) InScope(repository string, pr *PullRequest) bool {
	if pr.Closed() || pr.Draft {
		return false
	}
	if p.ReviewBaseBranches != nil {
		base, ok := p.ReviewBaseBranches[strings.ToLower(repository)]
		if !ok || base == "" || pr.BaseRef != base {
			return false
		}
	}
	if p.ReviewAuthors != nil && !containsFold(p.ReviewAuthors, pr.Author) {
		return false
	}
	return !slices.ContainsFunc(pr.Labels, func(label string) bool { return containsFold(p.SkipLabels, label) })
}

// splitReason follows the v1 diff budget. The exclusions affect only the
// count. The reviewer must still see the full list, including both names
// of a move. GitHub stops listing files at 3000, even with pagination.
func (p GatePolicy) splitReason(files []PullRequestFile) string {
	if len(files) >= 3000 {
		return "GitHub may have cut the file list at 3000 files. Split this PR so the reviewer can check every file."
	}
	var lines, count int
	for _, f := range files {
		if f.Status == "removed" || (f.Status == "renamed" && f.Additions == 0 && f.Deletions == 0) || matchAnyGlob(p.GeneratedPaths, f.Path) {
			continue
		}
		count++
		lines += f.Additions + f.Deletions
	}
	if (p.MaxDiffLines > 0 && lines > p.MaxDiffLines) || (p.MaxDiffFiles > 0 && count > p.MaxDiffFiles) {
		return fmt.Sprintf("This PR has %d changed lines in %d files. The limit is %d lines in %d files. "+
			"The count excludes generated files, deleted files and unchanged moves. Split this PR into smaller ones.",
			lines, count, p.MaxDiffLines, p.MaxDiffFiles)
	}
	return ""
}

// appChecks selects the producer before comparing IDs. Commit statuses
// belong to a different API and cannot prove a check run by an App.
func appChecks(checks []CheckRun, appID int64) []CheckRun {
	if appID == 0 {
		return checks
	}
	return slices.DeleteFunc(slices.Clone(checks), func(c CheckRun) bool {
		return c.IsStatus || c.AppID != appID
	})
}

// SemgrepConfig configures HOME-121-1 Semgrep check and comment verification.
type SemgrepConfig struct {
	AppID     int64
	CheckName string
	Author    string
}

// SemgrepStatus captures the verified/unverified Semgrep evidence for a head.
type SemgrepStatus struct {
	Configured        bool
	Verified          bool
	Digest            string
	UnavailableReason string
	CheckRunID        int64
	CheckConclusion   string
	CommentCount      int
}

// GateEvalInput provides authoritative PR facts for EvaluateHumanGates.
type GateEvalInput struct {
	Repository      string
	HeadSHA         string
	ChangedPaths    []string
	Labels          []string
	WeakenedFiles   []string
	SharedHead      bool
	GateFindings    []Finding
	Reviews         []PullRequestReview
	ApprovalAfter   time.Time
	AuthorWaiver    bool
	AuthorWaiverWho string
}

// GateEvalResult describes whether a human gate applies and whether it is cleared.
type GateEvalResult struct {
	Needed               bool
	Paths                []string
	Labels               []string
	SharedHead           bool
	ReviewRequired       bool
	JoeExactHeadApproved bool
	Approver             string
	ClearedByAuthorship  bool
	AuthorshipReason     string // the evidence behind ClearedByAuthorship
	Cleared              bool
	HoldReasons          []string
}

// AuthorApprovedInput supplies the authoritative GitHub evidence required to
// evaluate the REVIEW.md "Joe decides" authorship waiver (FACT-11). Only
// EvaluateAuthorApproved reads SemgrepRequired.
type AuthorApprovedInput struct {
	Repository       string
	PR               PullRequest
	RenovateConfig   []byte
	Commits          []Commit
	RefActivity      []RefActivity
	SharedHead       bool
	HasGateLabel     bool
	HasApprovalAfter bool
	SemgrepRequired  bool
}

// MatchGlob matches p against pattern using v1 gate.go semantics: path.Match
// per segment with "**" matching zero or more directory segments.
func MatchGlob(pattern, p string) bool {
	return matchSegs(strings.Split(pattern, "/"), strings.Split(p, "/"))
}

func matchSegs(pat, segs []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			for i := 0; i <= len(segs); i++ {
				if matchSegs(pat[1:], segs[i:]) {
					return true
				}
			}
			return false
		}
		if len(segs) == 0 {
			return false
		}
		if ok, _ := path.Match(pat[0], segs[0]); !ok {
			return false
		}
		pat, segs = pat[1:], segs[1:]
	}
	return len(segs) == 0
}

func matchAnyGlob(patterns []string, p string) bool {
	for _, g := range patterns {
		if MatchGlob(g, p) {
			return true
		}
	}
	return false
}

func validRepoLookupPath(p string) (string, bool) {
	if p == "" || strings.HasPrefix(p, "/") {
		return "", false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", false
		}
	}
	return path.Clean(p), true
}

// EvaluateHumanGates computes FACT-11 human-gate requirements and verifies
// whether an exact-head APPROVED review (or eligible authorship waiver) clears them.
func EvaluateHumanGates(policy GatePolicy, in GateEvalInput) GateEvalResult {
	var res GateEvalResult
	seen := map[string]bool{}
	for _, p := range in.ChangedPaths {
		clean, ok := validRepoLookupPath(p)
		if !ok {
			clean = p
		}
		if !seen[clean] && (!ok || slices.Contains(in.WeakenedFiles, clean) || matchAnyGlob(policy.HumanGatePaths, clean)) {
			seen[clean] = true
			res.Paths = append(res.Paths, clean)
		}
	}
	sort.Strings(res.Paths)
	if len(res.Paths) > maxGatePaths {
		res.Paths = res.Paths[:maxGatePaths]
	}

	for _, l := range in.Labels {
		for _, gl := range policy.HumanGateLabels {
			if strings.EqualFold(l, gl) {
				res.Labels = append(res.Labels, gl)
			}
		}
	}
	sort.Strings(res.Labels)
	res.Labels = slices.Compact(res.Labels)
	res.SharedHead = in.SharedHead

	res.Needed = res.SharedHead || len(res.Paths) > 0 || len(res.Labels) > 0 || len(in.GateFindings) > 0
	// Explicit holds (shared head, gate labels, nonzero ApprovalAfter) can NEVER
	// be cleared by authorship waiver; they require an exact-head APPROVED review.
	res.ReviewRequired = res.SharedHead || len(res.Labels) > 0 || !in.ApprovalAfter.IsZero()

	if res.SharedHead {
		res.HoldReasons = append(res.HoldReasons, "shared head with another open PR")
	}
	if len(res.Paths) > 0 {
		res.HoldReasons = append(res.HoldReasons, "touches gated paths: "+strings.Join(res.Paths, ", "))
	}
	if len(res.Labels) > 0 {
		res.HoldReasons = append(res.HoldReasons, "carries gate labels: "+strings.Join(res.Labels, ", "))
	}
	if len(in.GateFindings) > 0 {
		res.HoldReasons = append(res.HoldReasons, "has unresolved human-gate findings")
	}

	approver := LatestExactHeadApprover(policy.HumanApprovers, in.Reviews, in.HeadSHA, in.ApprovalAfter)
	if approver != "" {
		res.JoeExactHeadApproved = true
		res.Approver = approver
	}

	if !res.Needed {
		res.Cleared = true
		return res
	}
	if res.JoeExactHeadApproved {
		res.Cleared = true
		return res
	}
	if !res.ReviewRequired && in.AuthorWaiver && strings.TrimSpace(in.AuthorWaiverWho) != "" {
		res.ClearedByAuthorship = true
		res.AuthorshipReason = in.AuthorWaiverWho
		res.Cleared = true
		return res
	}
	return res
}

// LatestExactHeadApprover returns the configured human approver whose latest
// decision (APPROVED / CHANGES_REQUESTED / DISMISSED) is APPROVED on exact headSHA
// after approvalAfter (when non-zero), or "".
func LatestExactHeadApprover(approvers []string, reviews []PullRequestReview, headSHA string, approvalAfter time.Time) string {
	if strings.TrimSpace(headSHA) == "" || len(approvers) == 0 {
		return ""
	}
	latest := map[string]PullRequestReview{}
	for _, r := range reviews {
		switch r.State {
		case "APPROVED", "CHANGES_REQUESTED", "DISMISSED":
			latest[strings.ToLower(strings.TrimSpace(r.Author))] = r
		}
	}
	for _, a := range approvers {
		r, ok := latest[strings.ToLower(strings.TrimSpace(a))]
		if !ok {
			continue
		}
		if r.State != "APPROVED" || r.CommitSHA != headSHA {
			continue
		}
		if !approvalAfter.IsZero() && !r.SubmittedAt.After(approvalAfter) {
			continue
		}
		return a
	}
	return ""
}

// EvaluateAuthorApproved checks whether a PR can skip the model review: the
// binding enables AuthorApprovedEnabled, no Semgrep evidence is missing, and
// EvaluateAuthorshipWaiver holds.
func EvaluateAuthorApproved(policy GatePolicy, in AuthorApprovedInput) (bool, string) {
	if !policy.AuthorApprovedEnabled || in.SemgrepRequired {
		return false, ""
	}
	return EvaluateAuthorshipWaiver(policy, in)
}

// EvaluateAuthorshipWaiver checks whether a PR satisfies the REVIEW.md "Joe decides"
// authorship waiver (FACT-11, exact v1 authorapproved.go / gate.go parity). The
// waiver clears a human gate, also when AuthorApprovedEnabled is off. It says
// nothing about the review, Semgrep or CI, which ComputeVerdict checks:
//   - PR not draft/closed, no shared-head/label/cutoff hold
//   - Author is in HumanApprovers, HeadRepo == Repository (no fork), HeadRef not renovate/*
//   - Zero commits authored by Renovate (default, maintenance, or renovate.json gitAuthor)
//   - Unbroken HeadRefActivity chain from HeadSHA back to branch_creation, every push by HumanApprovers
func EvaluateAuthorshipWaiver(policy GatePolicy, in AuthorApprovedInput) (bool, string) {
	if in.PR.Draft || in.PR.Closed() {
		return false, ""
	}
	if in.SharedHead || in.HasGateLabel || in.HasApprovalAfter {
		return false, ""
	}
	pr := in.PR
	if pr.Author == "" || !containsFold(policy.HumanApprovers, pr.Author) {
		return false, ""
	}
	if pr.HeadRepo == "" || !strings.EqualFold(pr.HeadRepo, in.Repository) {
		return false, ""
	}
	if pr.HeadRef == "" || pr.HeadSHA == "" || strings.HasPrefix(strings.ToLower(pr.HeadRef), "renovate/") {
		return false, ""
	}

	renovateEmails := []string{defaultRenovateEmail, maintenanceRenovateEmail}
	if len(bytes.TrimSpace(in.RenovateConfig)) > 0 {
		var cfg struct {
			GitAuthor string `json:"gitAuthor"`
		}
		if err := json.Unmarshal(in.RenovateConfig, &cfg); err != nil {
			return false, ""
		}
		if strings.TrimSpace(cfg.GitAuthor) != "" {
			addr, err := mail.ParseAddress(cfg.GitAuthor)
			if err != nil {
				return false, ""
			}
			renovateEmails = append(renovateEmails, addr.Address)
		}
	}
	for _, cm := range in.Commits {
		if containsFold(renovateEmails, cm.AuthorEmail) {
			return false, ""
		}
	}

	reason := verifyPushChain(policy.HumanApprovers, pr, in.RefActivity)
	if reason == "" {
		return false, ""
	}
	return true, reason
}

func verifyPushChain(approvers []string, pr PullRequest, events []RefActivity) string {
	if len(events) == 0 {
		return ""
	}
	pushes := 0
	var actors []string
	expected := pr.HeadSHA
	wantRef := "refs/heads/" + pr.HeadRef
	for _, ev := range events {
		if ev.Ref != wantRef || ev.ActorLogin == "" || !containsFold(approvers, ev.ActorLogin) || ev.After == "" {
			return ""
		}
		switch ev.Type {
		case "push", "force_push", "pr_merge", "merge_queue_merge":
			if ev.After != expected || ev.Before == "" {
				return ""
			}
			expected = ev.Before
			pushes++
			if !containsFold(actors, ev.ActorLogin) {
				actors = append(actors, ev.ActorLogin)
			}
		case "branch_creation":
			if ev.After != expected {
				return ""
			}
			pushes++
			if !containsFold(actors, ev.ActorLogin) {
				actors = append(actors, ev.ActorLogin)
			}
			sort.Strings(actors)
			unit := "pushes"
			if pushes == 1 {
				unit = "push"
			}
			return fmt.Sprintf("%sauthor %s, %d %s, all by %s.", authorshipPrefix, pr.Author, pushes, unit, strings.Join(actors, ", "))
		default:
			return ""
		}
	}
	return ""
}

// WeakensInvariants reports whether head removes or weakens any invariant defined
// in base INVARIANTS.yaml (HOME-755, HOME-1769, FACT-11).
func WeakensInvariants(name string, base, head []byte, present bool, renamed map[string]string) bool {
	if !present {
		return base != nil
	}
	if !validInvariantYAML(head) {
		return true
	}
	if base == nil {
		return false
	}
	before, okBefore := parseInvariantsByID(base)
	after, okAfter := parseInvariantsByID(head)
	if !okBefore || !okAfter {
		return true
	}
	for id, old := range before {
		cur, ok := after[id]
		if !ok {
			return true
		}
		oldCopy := maps.Clone(old)
		if oldCopy["state"] == "unproven" && cur["state"] == "live" {
			oldCopy["state"] = "live"
			if t, ok := cur["test"]; ok {
				oldCopy["test"] = t
			}
		} else if s, ok := oldCopy["state"].(string); ok && s != "live" && jsonEqual(oldCopy["state"], cur["state"]) {
			if t, ok := cur["test"]; ok {
				oldCopy["test"] = t
			} else {
				delete(oldCopy, "test")
			}
		}
		if keepsMechanisms(oldCopy["mechanism"], cur["mechanism"], renamed) {
			if m, ok := cur["mechanism"]; ok {
				oldCopy["mechanism"] = m
			} else {
				delete(oldCopy, "mechanism")
			}
		}
		if !jsonEqual(oldCopy, cur) {
			return true
		}
	}
	return false
}

func validInvariantYAML(data []byte) bool {
	var doc struct {
		Invariants []struct {
			ID        string
			Mechanism []string
		}
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&doc); err != nil || doc.Invariants == nil {
		return false
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return false
	}
	ids := map[string]bool{}
	for _, inv := range doc.Invariants {
		if inv.ID != "" && ids[inv.ID] {
			return false
		}
		ids[inv.ID] = true
	}
	return true
}

func parseInvariantsByID(data []byte) (map[string]map[string]any, bool) {
	var doc struct {
		Invariants []map[string]any `yaml:"invariants"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, false
	}
	out := make(map[string]map[string]any, len(doc.Invariants))
	for _, inv := range doc.Invariants {
		id, ok := inv["id"].(string)
		if !ok || id == "" || out[id] != nil {
			return nil, false
		}
		out[id] = inv
	}
	return out, true
}

func keepsMechanisms(base, head any, renamed map[string]string) bool {
	before, ok := stringSlice(base)
	if !ok {
		return false
	}
	after, ok := stringSlice(head)
	if !ok {
		return false
	}
	kept := map[string]bool{}
	for _, p := range after {
		kept[path.Clean(strings.TrimSuffix(p, "/"))] = true
	}
	for _, p := range before {
		c := path.Clean(strings.TrimSuffix(p, "/"))
		if to, ok := renamed[c]; ok {
			c = path.Clean(strings.TrimSuffix(to, "/"))
		}
		if !kept[c] {
			return false
		}
	}
	return true
}

func stringSlice(v any) ([]string, bool) {
	if v == nil {
		return nil, true
	}
	raw, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(raw))
	for _, elem := range raw {
		s, ok := elem.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

func jsonEqual(a, b any) bool {
	x, errA := json.Marshal(a)
	y, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(x, y)
}

// --- HOME-1519-1..3 Round Classification ------------------------------------

// DiffScope captures the changed file paths between two reviewed heads.
type DiffScope struct {
	Rebased bool
	Paths   map[string]bool
}

// NewDiffScope constructs a DiffScope from a GitHub commit comparison.
func NewDiffScope(cmp *CommitComparison) *DiffScope {
	if cmp == nil {
		return nil
	}
	if cmp.Status == "diverged" || cmp.Merged {
		return &DiffScope{Rebased: true}
	}
	paths := make(map[string]bool, len(cmp.Files))
	for _, f := range cmp.Files {
		if c := cleanRepoPath(f.Path); c != "" {
			paths[c] = true
		}
		if c := cleanRepoPath(f.PreviousPath); c != "" {
			paths[c] = true
		}
	}
	return &DiffScope{Paths: paths}
}

// Touched reports whether p was changed in s.
func (s *DiffScope) Touched(p string) bool {
	if s == nil {
		return false
	}
	return s.Paths[cleanRepoPath(p)]
}

// Explains reports whether cause text references any changed path in s.
func (s *DiffScope) Explains(cause string) bool {
	if s == nil || strings.TrimSpace(cause) == "" {
		return false
	}
	for p := range s.Paths {
		if p != "" && strings.Contains(cause, p) {
			return true
		}
	}
	return false
}

// RoundFacts holds the history inputs for ClassifyRound (HOME-1519-1..2).
type RoundFacts struct {
	History         bool
	ClearedComplete bool
	PriorIDs        map[string]bool
	ClearedIDs      map[string]bool
	Rebase          bool
	SincePrior      *DiffScope
	IssueChanged    bool
	SinceFirst      *DiffScope
	FirstChanged    bool
}

// ClassifyRound implements the exact Guard from review_rounds.tla / v1 rounds.go
// (HOME-1519-1, HOME-1519-2).
func ClassifyRound(f RoundFacts, b Finding) string {
	switch {
	case !f.History:
		return RoundUnknown
	case f.PriorIDs[b.ID]:
		return RoundPersistent
	case f.ClearedIDs[b.ID]:
		return RoundReopened
	case !f.ClearedComplete:
		return RoundUnknown
	case f.Rebase:
		return RoundRebase
	case f.SincePrior == nil:
		return RoundUnknown
	case anchorTouched(f.SincePrior, b, f.IssueChanged):
		return RoundNew
	case !b.Earlier && f.SincePrior.Explains(b.Cause):
		return RoundNew
	}
	switch {
	case f.SinceFirst == nil:
		return RoundUnknown
	case !f.SinceFirst.Rebased && !anchorTouched(f.SinceFirst, b, f.FirstChanged):
		return RoundLate
	default:
		return RoundMissed
	}
}

func anchorTouched(s *DiffScope, b Finding, issueChanged bool) bool {
	switch {
	case b.Verdict != "":
		return issueChanged || len(s.Paths) > 0
	case cleanRepoPath(b.Path) == "":
		return len(s.Paths) > 0
	default:
		return s.Touched(b.Path)
	}
}

// BoundIDs cuts a list of finding IDs that does not fit into a payload.
func BoundIDs(ids []string) []string { return ids[:min(len(ids), maxRoundEntries)] }

// BuildRoundRecord builds the HOME-1519-3 RoundRecord for a head.
// Re-reviewing the same head preserves existing to avoid double-counting.
func BuildRoundRecord(head, priorHead, firstHead string, facts RoundFacts, blocking []Finding, existing *RoundRecord) *RoundRecord {
	if priorHead == head && existing != nil && existing.Head == head {
		return existing
	}
	rec := &RoundRecord{Head: head}
	if priorHead == "" {
		rec.FirstHead = head
		return rec
	}
	rec.Later = true
	rec.FirstHead = firstHead
	if rec.FirstHead == "" {
		rec.FirstHead = priorHead
	}
	rec.Rebase = facts.Rebase
	for _, b := range blocking {
		if IsHumanGateFinding(b) || b.Kind == KindHold {
			continue
		}
		if len(rec.Blockers) == maxRoundEntries {
			rec.Partial = true
			break
		}
		rec.Blockers = append(rec.Blockers, RoundBlocker{
			ID:    b.ID,
			Class: ClassifyRound(facts, b),
			Goal:  b.Verdict != "",
		})
	}
	return rec
}

// --- HOME-121-1 Semgrep Evidence Verification -------------------------------

// EvaluateSemgrep verifies exact-head Semgrep check completion and bounded
// comment evidence (HOME-121-1). Fails closed on missing, pending, cancelled,
// skipped, or unbounded Semgrep evidence.
func EvaluateSemgrep(cfg *SemgrepConfig, headSHA string, checks []CheckRun, comments []Comment) SemgrepStatus {
	if cfg == nil || strings.TrimSpace(cfg.CheckName) == "" {
		return SemgrepStatus{Configured: false, Verified: true}
	}
	st := SemgrepStatus{Configured: true}
	var latest *CheckRun
	for i := range checks {
		c := &checks[i]
		if !c.IsStatus && c.Name == cfg.CheckName && (cfg.AppID == 0 || c.AppID == cfg.AppID) && c.HeadSHA == headSHA {
			if latest == nil || c.ID > latest.ID {
				latest = c
			}
		}
	}
	if latest == nil {
		st.UnavailableReason = "the Semgrep check is missing on this head"
		return st
	}
	st.CheckRunID = latest.ID
	st.CheckConclusion = latest.Conclusion
	if latest.Status != "completed" {
		st.UnavailableReason = "the Semgrep check is still pending on this head"
		return st
	}
	switch latest.Conclusion {
	case "success", "failure":
		// Both success and failure prove a completed scan.
	case "cancelled":
		st.UnavailableReason = "the Semgrep check was cancelled on this head"
		return st
	case "skipped":
		st.UnavailableReason = "the Semgrep check was skipped on this head"
		return st
	default:
		st.UnavailableReason = "the Semgrep check errored or has an unsupported conclusion on this head"
		return st
	}

	author := strings.TrimSpace(cfg.Author)
	if author == "" {
		author = defaultSemgrepAuthor
	}
	var semgrepComments []Comment
	for _, c := range comments {
		if strings.EqualFold(c.Author, author) && (cfg.AppID == 0 || c.AuthorAppID == 0 || c.AuthorAppID == cfg.AppID) {
			semgrepComments = append(semgrepComments, c)
		}
	}
	st.CommentCount = len(semgrepComments)
	if len(semgrepComments) > maxSemgrepComments {
		st.UnavailableReason = "Semgrep comments exceed the 50-comment evidence bound"
		return st
	}
	for _, c := range semgrepComments {
		if len([]rune(c.Body)) > maxSemgrepCommentChars {
			st.UnavailableReason = "Semgrep comment bodies exceed the 4000-character evidence bound"
			return st
		}
	}

	h := sha256.New()
	fmt.Fprintf(h, "%d:%s:%s:%s", latest.ID, latest.HeadSHA, latest.Status, latest.Conclusion)
	for _, c := range semgrepComments {
		fmt.Fprintf(h, "|%d:%s", c.ID, c.Body)
	}
	st.Digest = hex.EncodeToString(h.Sum(nil))
	st.Verified = true
	return st
}

// EvaluateRequiredChecks checks whether every required check has a completed
// successful run on exact headSHA.
func EvaluateRequiredChecks(required []string, headSHA string, checks []CheckRun) (bool, []string) {
	if len(required) == 0 {
		return true, nil
	}
	latestByName := map[string]CheckRun{}
	for _, c := range checks {
		if c.HeadSHA != headSHA {
			continue
		}
		if prev, ok := latestByName[c.Name]; !ok || c.ID > prev.ID {
			latestByName[c.Name] = c
		}
	}
	var pending []string
	for _, name := range required {
		c, ok := latestByName[name]
		if !ok || c.Status != "completed" || c.Conclusion != ConclusionSuccess {
			pending = append(pending, name)
		}
	}
	sort.Strings(pending)
	return len(pending) == 0, pending
}

func containsFold(list []string, target string) bool {
	target = strings.TrimSpace(target)
	for _, item := range list {
		if strings.EqualFold(strings.TrimSpace(item), target) {
			return true
		}
	}
	return false
}
