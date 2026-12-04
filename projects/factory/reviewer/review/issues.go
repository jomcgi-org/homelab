package review

import (
	"cmp"
	"context"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/provenance"
)

// Itsaplan deliberately exposes reads only. The service holds this client's
// project-scoped key; neither the review agent nor its sandbox receives it.
type Itsaplan interface {
	GetProject(context.Context, string) (*itsaplan.Project, error)
	GetIssueByNumber(context.Context, string, int64) (*itsaplan.Issue, error)
	FindIssue(context.Context, string) (*itsaplan.Issue, error)
	IssueAuthor(context.Context, int64) (string, error)
	IssueTextAuthors(context.Context, *itsaplan.Issue, func(int) error) ([]string, error)
	LinkedComment(context.Context, int64, int64) (*itsaplan.FeedItem, error)
	RecentComments(context.Context, int64) ([]itsaplan.FeedItem, error)
}

const (
	maxIssueText     = 16000
	maxDecisionText  = 4000
	maxDecisionLinks = 10
	issueReadTimeout = 30 * time.Second
)

type IssueEvidence struct {
	Key, Title, Description, Status, Author string
	Trusted, Clipped                        bool
}

type DecisionEvidence struct {
	URL, Author, Text, Reason string
	Exists, Trusted, Clipped  bool
}

type IssueContext struct {
	Issue         *IssueEvidence
	Decisions     []DecisionEvidence
	FollowUps     map[string]string `json:",omitempty"`
	GoalReply     string            `json:",omitempty"`
	ReplyRevision int64             `json:",omitempty"`
	// Rulings are the trusted Arbiter relax rulings on the issue
	// (hold_ruling.go), read only with Config.HoldRulings.
	Rulings []RulingEvidence `json:",omitempty"`
	// Findings are evidence failures that another read cannot fix, such as
	// text over its bound or a reference to no issue. The review goes ahead
	// and reports each one, so the author sees what to change.
	Findings []Finding
	// Pending are failed reads. The head waits and every poll reads again.
	Pending []Finding

	taskClass string // Label snapshot for private run provenance.
	digest    string // The evidence MAC (sealIssues); never marshaled.
}

// issueDigest is the evidence MAC, or "" for a PR that gets no evidence.
func issueDigest(in *IssueContext) string {
	if in == nil {
		return ""
	}
	return in.digest
}

// evidenceKey derives the MAC key from MACSecret. Rotating the secret changes
// every digest, so each bound pass gets one fresh review.
func (e *Engine) evidenceKey() ([]byte, error) {
	if e.cfg.MACSecret == nil {
		return nil, errors.New("review: no evidence secret")
	}
	secret, err := e.cfg.MACSecret()
	if err != nil || len(secret) < 16 {
		return nil, errors.New("review: no usable evidence secret")
	}
	return hkdf.Key(sha256.New, []byte(secret), nil, "factory-reviewer issue evidence v1", sha256.Size)
}

// sealIssues binds a report to the evidence it reviewed. The check publishes
// the digest and the evidence holds private issue and decision text, so the
// digest is an HMAC: an unkeyed hash would confirm a guess at that text. A
// key that cannot be read is a failed read, and the head waits.
func (e *Engine) sealIssues(in *IssueContext) {
	key, err := e.evidenceKey()
	if err != nil {
		in.Issue, in.Decisions, in.GoalReply, in.ReplyRevision, in.Rulings = nil, nil, "", 0, nil
		in.unread("key", "The evidence key could not be read. The service will retry; no issue evidence was supplied.")
		return
	}
	data, _ := json.Marshal(in) // Only strings, booleans and slices.
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	in.digest = hex.EncodeToString(mac.Sum(nil))
}

// Include the truncation marker in the byte budget (clip alone adds it).
func boundedIssueText(s string, n int) string {
	if len(s) > n {
		return clip(s, n-len("…"))
	}
	return s
}

// issueNumber accepts only a canonical key, never a path or a partial number.
func issueNumber(key, project string) int64 {
	suffix, ok := strings.CutPrefix(key, project+"-")
	if !ok || suffix == "" || suffix[0] == '0' {
		return 0
	}
	n, err := strconv.ParseInt(suffix, 10, 64)
	if err != nil || n <= 0 || strconv.FormatInt(n, 10) != suffix {
		return 0
	}
	return n
}

func firstRef(text, project string) string {
	re := regexp.MustCompile(`\bRefs[ \t]+(` + regexp.QuoteMeta(project) + `-[1-9][0-9]*)\b`)
	match := re.FindStringSubmatch(text)
	if len(match) == 2 && issueNumber(match[1], project) > 0 {
		return match[1]
	}
	return ""
}

// factoryAuthor is the factory App's login; its branch names the issue.
const factoryAuthor = "jomcgi-factory[bot]"

// issueReader reports whether the service may read private issue evidence
// for the PR. The review check is public, so only the factory App's and
// humanApprovers' PRs qualify (Joe's decision on #8116).
func issueReader(b *Binding, pr github.PullRequest) bool {
	return pr.Author == factoryAuthor || containsFold(b.HumanApprovers, pr.Author)
}

// errBadReference is a PR reference no read can resolve.
var errBadReference = errors.New("review: unresolvable issue reference")

func (e *Engine) resolveIssue(ctx context.Context, b *Binding, pr github.PullRequest) (string, error) {
	prefix := b.BranchPrefix
	if prefix == "" {
		prefix = "factory/"
	}
	if pr.Author == factoryAuthor && strings.HasPrefix(pr.HeadRef, prefix) {
		key := strings.TrimPrefix(pr.HeadRef, prefix)
		if issueNumber(key, b.ItsaplanProject) == 0 {
			return "", errBadReference
		}
		return key, nil // PR text cannot override the connector's branch.
	}
	if key := firstRef(pr.Body, b.ItsaplanProject); key != "" {
		return key, nil
	}
	return e.commitIssue(ctx, b, pr)
}

// reviewPriorities reads the native issue order for eligible new heads.
// An outage leaves unknown priorities at the scheduler fallback and makes the
// observation partial. Reattachments keep precedence over all new starts.
func (e *Engine) reviewPriorities(ctx context.Context, b *Binding, candidates []candidate) (map[int]string, bool) {
	byPR := make(map[int]string)
	if e.cfg.Itsaplan == nil || b.ItsaplanProject == "" {
		return byPR, true
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	loaded := false
	var projectID int64
	byIssue := make(map[string]string)
	complete := true
	for _, c := range candidates {
		if !issueReader(b, c.pr) {
			continue
		}
		key, err := e.resolveIssue(ctx, b, c.pr)
		if err != nil {
			complete = false
			continue
		}
		if key == "" {
			continue
		}
		if !loaded {
			project, err := e.cfg.Itsaplan.GetProject(ctx, b.ItsaplanProject)
			if err != nil || project == nil || project.Project.ID <= 0 || project.Project.Key != b.ItsaplanProject {
				return byPR, false
			}
			projectID, loaded = project.Project.ID, true
		}
		if priority, ok := byIssue[key]; ok {
			byPR[c.pr.Number] = priority
			continue
		}
		issue, err := e.cfg.Itsaplan.GetIssueByNumber(ctx, b.ItsaplanProject, issueNumber(key, b.ItsaplanProject))
		if errors.Is(err, itsaplan.ErrNotFound) {
			byIssue[key] = ""
			continue
		}
		if err != nil || issue == nil || issue.Identifier != key || issue.ProjectID != projectID {
			complete = false
			continue
		}
		if issue.ArchivedAt == nil && issue.Priority != nil && priorityRank(*issue.Priority) > 0 {
			byPR[c.pr.Number] = *issue.Priority
		}
		byIssue[key] = byPR[c.pr.Number]
	}
	return byPR, complete
}

func priorityRank(priority string) int {
	switch priority {
	case "urgent":
		return 4
	case "high":
		return 3
	case "medium":
		return 2
	case "low":
		return 1
	default:
		return 0
	}
}

// commitIssue returns the first issue key in the PR's commit messages. A
// head's commits do not change, so each poll reuses the head's answer
// instead of reading the list again.
func (e *Engine) commitIssue(ctx context.Context, b *Binding, pr github.PullRequest) (string, error) {
	head := fmt.Sprintf("%s#%d@%s", b.repo(), pr.Number, pr.HeadSHA)
	e.mu.Lock()
	key, ok := e.commitRefs[head]
	e.mu.Unlock()
	if ok {
		return key, nil
	}
	commits, err := e.gh.PullRequestCommits(ctx, b.repo(), pr.Number, pr.HeadSHA)
	if errors.Is(err, github.ErrTooMany) {
		return "", errBadReference // GitHub lists at most 250 commits.
	}
	if err != nil {
		return "", err
	}
	for _, c := range commits {
		if key = firstRef(c.Commit.Message, b.ItsaplanProject); key != "" {
			break
		}
	}
	e.mu.Lock()
	if e.commitRefs == nil || len(e.commitRefs) > maxGroups {
		e.commitRefs = map[string]string{}
	}
	e.commitRefs[head] = key
	e.mu.Unlock()
	return key, nil
}

// Only API account metadata can grant authority. In particular an agent with
// a trusted-looking name, or a body claiming to speak for Joe, grants none.
func issueAccount(p *itsaplan.Project, userID string, trusted []string) (string, bool) {
	for _, account := range p.Assignees {
		if userID != "" && account.UserID == userID {
			return account.Username, account.Kind == "member" && !strings.EqualFold(account.Username, "factoryadmin") && containsFold(trusted, account.Username)
		}
	}
	return "", false
}

var (
	decisionURL  = regexp.MustCompile("https://factory-plan\\.jomcgi\\.dev/factory/issue/HOME-[^\\s<>\\[\\]()\"'`]+")
	decisionLink = regexp.MustCompile(`^https://factory-plan\.jomcgi\.dev/factory/issue/(HOME-[1-9][0-9]*)(?:#comment-([1-9][0-9]*))?$`)
)

type decisionRef struct {
	url, key string
	comment  int64
}

// decisionRefs scans both sides of the diff, including removed links. Missing or
// truncated GitHub patches cannot certify that all decision links were read.
func decisionRefs(b *Binding, files []github.PullRequestFile) ([]decisionRef, bool) {
	var refs []decisionRef
	seen := map[string]bool{}
	incomplete := false
	for _, file := range files {
		added, deleted := 0, 0
		for _, line := range strings.Split(file.Patch, "\n") {
			if strings.HasPrefix(line, "-") {
				deleted++
			}
			if strings.HasPrefix(line, "+") {
				added++
			}
			if !strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "-") && !strings.HasPrefix(line, " ") {
				continue
			}
			for _, raw := range decisionURL.FindAllString(line[1:], -1) {
				raw = strings.TrimRight(raw, ".,;:")
				if seen[raw] {
					continue
				}
				seen[raw] = true
				if len(refs) >= maxDecisionLinks {
					incomplete = true
					continue
				}
				match := decisionLink.FindStringSubmatch(raw)
				if len(match) == 0 || issueNumber(match[1], b.ItsaplanProject) == 0 {
					incomplete = true
					continue
				}
				id, _ := strconv.ParseInt(match[2], 10, 64)
				if match[2] != "" && id <= 0 {
					incomplete = true
					continue
				}
				refs = append(refs, decisionRef{match[0], match[1], id})
			}
		}
		// Generated files are read against their sources under REVIEW.md.
		if !matchAny(b.GeneratedPaths, file.Path) && (added != file.Additions || deleted != file.Deletions) {
			incomplete = true
		}
	}
	return refs, incomplete
}

func issueFinding(id, detail string) Finding {
	return Finding{
		ID: "itsaplan:unverified:" + id, Severity: SeverityMedium,
		Title: "Issue evidence is unverified", Detail: detail,
	}
}

// unverified records a failure the author or the issue must fix.
func (in *IssueContext) unverified(id, detail string) {
	f := issueFinding(id, detail)
	f.Kind = KindEvidence
	in.Findings = append(in.Findings, f)
}

// unread records a failed read, which the service retries: a hold.
func (in *IssueContext) unread(id, detail string) {
	f := issueFinding(id, detail)
	f.Kind = KindHold
	in.Pending = append(in.Pending, f)
}

// Current service failures cannot be waived by a model's claimed fix or
// justification, including on a resumed task or a later head.
func applyIssueFindings(report *Report, in *IssueContext) {
	if in == nil {
		return
	}
	for _, finding := range slices.Concat(in.Findings, in.Pending) {
		report.Findings = slices.DeleteFunc(report.Findings, func(f Finding) bool { return f.ID == finding.ID })
		report.Previous = slices.DeleteFunc(report.Previous, func(p Previous) bool { return p.ID == finding.ID })
		report.Findings = append(report.Findings, finding)
	}
}

// readFollowUps snapshots the linked open issues for the private goal check.
func (e *Engine) readFollowUps(ctx context.Context, project string, p *itsaplan.Project, goal *itsaplan.Issue, in *IssueContext) {
	if len(goal.Links) > maxDecisionLinks {
		return
	}
	for _, link := range goal.Links {
		key := link.Issue.Identifier
		n := issueNumber(key, project)
		if n == 0 || key == goal.Identifier || link.Issue.Archived {
			continue
		}
		i, err := e.cfg.Itsaplan.GetIssueByNumber(ctx, project, n)
		if err != nil || i == nil || i.Identifier != key || i.ID != link.Issue.ID || i.ProjectID != p.Project.ID || i.ArchivedAt != nil || len(i.Description) > maxDecisionText {
			continue
		}
		for _, col := range p.Columns {
			if col.ID == i.ColumnID && (col.StateType == "started" || col.StateType == "unstarted" || col.StateType == "backlog") {
				if in.FollowUps == nil {
					in.FollowUps = map[string]string{}
				}
				in.FollowUps[key] = i.Description
				break
			}
		}
	}
}

// issueContext gathers one goal issue and at most ten references per snapshot.
// Failures carry only fixed reason strings, never response bodies.
// Even a model reporting no findings cannot turn missing evidence into a pass.
func (e *Engine) issueContext(ctx context.Context, b *Binding, pr github.PullRequest, files []github.PullRequestFile) *IssueContext {
	in := &IssueContext{}
	if b.ItsaplanProject == "" || !issueReader(b, pr) {
		return in // Any other author's PR gets no issue or decision text.
	}
	defer e.sealIssues(in) // Runs after every return below.
	ctx, cancel := context.WithTimeout(ctx, issueReadTimeout)
	defer cancel()
	key, err := e.resolveIssue(ctx, b, pr)
	if errors.Is(err, errBadReference) {
		in.unverified("issue", "The PR's issue reference cannot be resolved: its branch names no valid issue, or it has more commits than GitHub lists. Put `Refs "+b.ItsaplanProject+"-N` in the PR description; no issue evidence was supplied.")
		return in
	}
	if err != nil {
		in.unread("issue", "The PR's commits could not be read to find its issue reference. The service will retry; no issue evidence was supplied.")
		return in
	}
	refs, incomplete := decisionRefs(b, files)
	if incomplete {
		in.unverified("bounds", "The diff's decision links could not all be checked within the patch or ten-link bound. Supply a complete smaller diff; unchecked links grant no authority.")
	}
	if key == "" && len(refs) == 0 {
		return in
	}
	if e.cfg.Itsaplan == nil {
		in.unread("read", "The itsaplan reader is unavailable. Restore it and review this head again; no issue evidence was supplied.")
		return in
	}
	p, err := e.cfg.Itsaplan.GetProject(ctx, b.ItsaplanProject)
	if err != nil || p == nil || p.Project.ID <= 0 || p.Project.Key != b.ItsaplanProject {
		in.unread("read", "The itsaplan project could not be read. Restore access and review this head again; no issue evidence was supplied.")
		return in
	}
	var goal *itsaplan.Issue
	if key != "" {
		goal, err = e.cfg.Itsaplan.GetIssueByNumber(ctx, b.ItsaplanProject, issueNumber(key, b.ItsaplanProject))
		switch {
		case err != nil && !errors.Is(err, itsaplan.ErrNotFound):
			in.unread("issue", "The referenced issue could not be read. The service will retry; no issue evidence was supplied.")
			goal = nil
		case err != nil || goal == nil || goal.ProjectID != p.Project.ID || goal.Identifier != key:
			in.unverified("issue", "The referenced issue "+key+" does not exist in project "+b.ItsaplanProject+". Correct the PR's issue reference; no issue evidence was supplied.")
			goal = nil
		default:
			uid, authorErr := e.cfg.Itsaplan.IssueAuthor(ctx, goal.ID)
			if authorErr != nil {
				in.unread("author", "The issue's creation event could not be read. Its author and authority remain unverified; no issue text was supplied.")
				break
			}
			author, trusted := issueAccount(p, uid, b.TrustedItsaplanAuthors)
			authors, textErr := e.cfg.Itsaplan.IssueTextAuthors(ctx, goal, nil)
			if textErr != nil {
				in.unread("author", "The issue's text history could not be read; no issue text was supplied. The service will retry.")
				break
			}
			trusted = trusted && len(authors) == 2
			for _, editor := range authors {
				_, allowed := issueAccount(p, editor, b.TrustedItsaplanAuthors)
				trusted = trusted && allowed
			}
			status := ""
			for _, column := range p.Columns {
				if column.ID == goal.ColumnID {
					status = column.Name
					break
				}
			}
			if status == "" {
				in.unread("status", "The issue's workflow status could not be resolved. Restore the project read; no issue text was supplied.")
				break
			}
			class, err := provenance.TaskClass(goal, p)
			if err != nil {
				in.unread("labels", "Issue labels could not be resolved.")
				break
			}
			in.taskClass = class
			in.GoalReply, in.ReplyRevision, err = e.ticketGoalReply(ctx, b, pr, p, goal.ID)
			if err != nil {
				in.unread("goal-reply", "The ticket replies could not be read. The service will retry.")
			}
			if e.cfg.HoldRulings && !rulingBlocked(b, files) {
				if in.Rulings, err = e.holdRulings(ctx, p, goal); err != nil {
					in.unread("hold-ruling", "The issue's Arbiter rulings could not be read. The service will retry.")
				}
			}
			e.readFollowUps(ctx, b.ItsaplanProject, p, goal, in)
			in.Issue = &IssueEvidence{
				Key: key, Title: boundedIssueText(goal.Title, maxPromptTitle),
				Description: boundedIssueText(goal.Description, maxIssueText),
				Status:      boundedIssueText(status, 100), Author: boundedIssueText(author, 100),
				Trusted: trusted, Clipped: len(goal.Description) > maxIssueText || len(goal.Title) > maxPromptTitle,
			}
			if in.Issue.Clipped {
				in.unverified("size", "The issue exceeds the fixed text bound. Shorten its stated goal and criteria before review; the omitted text supplies no evidence.")
			}
		}
	}
	for _, ref := range refs {
		d := DecisionEvidence{URL: ref.url, Reason: "unreadable or missing"}
		linked := goal
		if linked == nil || linked.Identifier != ref.key {
			linked, err = e.cfg.Itsaplan.FindIssue(ctx, ref.key)
		} else {
			err = nil
		}
		if err == nil && linked != nil && linked.ProjectID == p.Project.ID {
			var uid string
			if ref.comment > 0 {
				var comment *itsaplan.FeedItem
				comment, err = e.cfg.Itsaplan.LinkedComment(ctx, linked.ID, ref.comment)
				if err == nil && comment != nil && comment.IssueID == linked.ID && comment.ID == ref.comment && comment.Kind == "comment" {
					d.Exists, uid = true, comment.ActorUserID
					d.Text, d.Clipped = boundedIssueText(comment.Body, maxDecisionText), len(comment.Body) > maxDecisionText
					if !comment.OriginalComment() {
						uid = "" // The original author does not authenticate an edit.
					}
				}
			} else {
				d.Exists = true
				// A mutable title is not authenticated by a creation event. Only
				// the goal's separately verified text can carry issue authority.
				d.Text = boundedIssueText(linked.Title, maxPromptTitle)
				if in.Issue != nil && in.Issue.Key == ref.key && in.Issue.Trusted {
					uid, err = e.cfg.Itsaplan.IssueAuthor(ctx, linked.ID)
				}
			}
			if d.Exists && err == nil {
				d.Author, d.Trusted = issueAccount(p, uid, b.TrustedItsaplanAuthors)
				d.Author = boundedIssueText(d.Author, 100)
				d.Reason = "untrusted author"
				if d.Trusted {
					d.Reason = "verified authorship"
				}
				if d.Clipped {
					d.Reason = "text exceeds bound"
				}
			}
		}
		if err != nil {
			d.Text, d.Author, d.Trusted = "", "", false
		}
		if err != nil && !errors.Is(err, itsaplan.ErrNotFound) {
			in.unread(ref.key+"-"+strconv.FormatInt(ref.comment, 10), "A linked work item could not be read. No evidence was supplied for it; the service will retry.")
		}
		in.Decisions = append(in.Decisions, d)
	}
	return in
}

// unauditedGoal reports a goal verdict that names no audit record, as a
// check published before GoalCheck.AuditID has. The goal reasons API cannot
// tie it to a reply, so the check holds and its head gets a fresh goal call.
func unauditedGoal(st State) bool {
	return st.Goal != nil && st.Goal.AuditID == ""
}

func issuesPending(run *github.CheckRun) bool {
	if run == nil {
		return false
	}
	st, _ := LoadState(run.Text)
	return st.IssuesPending
}

// holdIssues revokes obsolete evidence before scheduling another review. Keep
// findings and human holds; neither an evidence edit nor recovery clears them.
// pending lists the failed reads, if any. The summary carries the review-retry
// marker: no revision round can clear the wait, so the connector starts none,
// and no person needs to act, so it is not a human gate.
func (e *Engine) holdIssues(ctx context.Context, b *Binding, pr github.PullRequest, run *github.CheckRun, st State, pending []Finding) *github.CheckRun {
	st.IssuesPending = true
	// The hold replaces the summary that holds a legacy report's task
	// reference. Keep the reference in the state, so recovery can replay it.
	st.TaskID = e.sourceTask(b, run, st)
	why := "The issue evidence or coder acceptance policy changed after the review read it."
	if cmp.Or(st.GoalMode, "enforce") != cmp.Or(e.cfg.GoalCheckMode, "enforce") {
		why = "The configured goal gate mode changed since the review."
	}
	if unauditedGoal(st) {
		why = "The goal check's verdict names no audit record, so its reasons cannot reach the next revision round."
	}
	if len(pending) == 1 && pending[0].ID == goalRetryFinding("").ID {
		why = "The goal check gave no valid answer. The service reviews this head again, up to " +
			strconv.Itoa(maxGoalRetries) + " times, before it reports the goal check as unavailable."
	} else if len(pending) > 0 {
		why = "Issue evidence could not be read:"
		for _, f := range pending {
			why += "\n- `" + f.ID + "`: " + f.Detail
		}
	}
	title := "Waiting for current issue evidence"
	if len(pending) == 1 && pending[0].ID == goalRetryFinding("").ID {
		title = "Waiting for the goal check"
	}
	o := Outcome{Conclusion: ConclusionFailure, Output: github.CheckRunOutput{
		Title:   title,
		Summary: why + "\n\nThis head cannot pass on its earlier evidence. The service reads the evidence again on every poll and runs a fresh review on the same head when it can; no push is required.\n\n" + reviewRetryMarker,
		Text:    encodeState(st),
	}, Comment: &CommentUpdate{
		Verdict: VerdictHold, Headline: title, Gate: st.Gate,
		Note: "Issue evidence changed or could not be verified. The service will retry this head; no push is required.",
	}}
	if e.finish(ctx, b, pr, run, o, e.prLog(b, pr)) {
		cur := *run
		cur.Status, cur.Conclusion = "completed", o.Conclusion
		cur.Title, cur.Summary, cur.Text = o.Output.Title, o.Output.Summary, o.Output.Text
		return &cur
	}
	// A refused update must not leave the only durable check as a pass when
	// GitHub still accepts a new failing check on the same head.
	now := e.cfg.Now().UTC()
	cur, err := e.createReviewVerdict(ctx, b, github.CheckRunWrite{
		Name: e.cfg.CheckName, HeadSHA: pr.HeadSHA, ExternalID: MessageID(b.repo(), pr.Number, pr.HeadSHA),
		Status: "completed", Conclusion: ConclusionFailure, StartedAt: &now, CompletedAt: &now, Output: &o.Output,
	})
	if err != nil {
		e.ghError(ctx, e.prLog(b, pr), b, "create_check", err)
		return nil // Unknown approval never authorizes enqueue or a merge group.
	}
	e.mirror(ctx, b, pr, cur, o.Comment)
	return cur
}

// reconcileIssues runs before completed-check reconciliation and queue
// authorization on every poll, including after a process restart. Pending reads
// release review slots and recover on this head without retrying model work.
// mergeGroups reads the result in the same poll, so an evidence change fails
// a queued group's check on the first poll after it. GitHub can merge the
// group before that poll, as it can before a new hold label is seen.
func (e *Engine) reconcileIssues(ctx context.Context, b *Binding, pr github.PullRequest, run *github.CheckRun) (current *github.CheckRun, pending, ready bool) {
	if b.ItsaplanProject == "" || !issueReader(b, pr) {
		return run, false, false
	}
	st, ok := LoadState(run.Text)
	if ok && st.IssueDigest == authorApprovedDigest && !st.IssuesPending && run.Conclusion == ConclusionSuccess {
		return run, false, false // A skipped review has no issue evidence to refresh.
	}
	if (!ok || (run.Title == "No review report" && st.Semgrep == nil)) && run.Conclusion != ConclusionSuccess {
		// A failed task with no report keeps the existing model-attempt bound.
		// Evidence read failures use the durable pending state instead.
		return run, false, false
	}
	files, err := e.gh.PullRequestFiles(ctx, b.repo(), pr.Number)
	var fresh *IssueContext
	if err == nil {
		fresh = e.issueContext(ctx, b, pr, files)
	}
	unread := []Finding{issueFinding("files", "The PR's changed files could not be read. The service will retry.")}
	if fresh != nil {
		unread = fresh.Pending
	}
	ready = len(unread) == 0
	priorMode := cmp.Or(st.GoalMode, "enforce")
	currentMode := cmp.Or(e.cfg.GoalCheckMode, "enforce")
	modeCompatible := priorMode == currentMode || (priorMode == "enforce" && currentMode == "observe" && reviewPassed(run))
	if ready && !st.IssuesPending && st.IssueDigest == issueDigest(fresh) && !unauditedGoal(st) && (st.Goal == nil || e.rolePolicyCurrent(st.Goal)) && modeCompatible {
		return run, false, false
	}
	if st.IssuesPending && run.Conclusion == ConclusionFailure {
		return run, true, ready
	}
	return e.holdIssues(ctx, b, pr, run, st, unread), true, ready
}

// ticketGoalReply selects one original coordinator comment matching this
// issue and head. It is a source of evidence claims, never a decision.
func (e *Engine) ticketGoalReply(ctx context.Context, b *Binding, pr github.PullRequest, p *itsaplan.Project, id int64) (string, int64, error) {
	var coordinator string
	for _, account := range p.Assignees {
		if account.Kind == "agent" && account.Username == "factory-coordinator" {
			coordinator = account.UserID
			break
		}
	}
	if coordinator == "" {
		return "", 0, nil
	}
	items, err := e.cfg.Itsaplan.RecentComments(ctx, id)
	if err != nil {
		return "", 0, err
	}
	marker := itsaplan.GoalReplyMarker(b.repo(), pr.Number, pr.HeadSHA)
	var best int64
	var evidence string
	for _, item := range items {
		if item.IssueID != id || item.Kind != "comment" || item.ActorUserID != coordinator || !item.OriginalComment() {
			continue
		}
		if remainder, ok := strings.CutPrefix(item.Body, marker); ok {
			raw, text, ok := strings.Cut(remainder, " -->\n")
			revision, err := strconv.ParseInt(raw, 10, 64)
			if ok && err == nil && revision > best && strconv.FormatInt(revision, 10) == raw && strings.TrimSpace(text) != "" {
				evidence, best = boundedIssueText(text, maxDecisionText), revision
			}
		}
	}
	return evidence, best, nil
}
