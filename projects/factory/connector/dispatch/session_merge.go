package dispatch

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

// The session merge healer (HOME-1572, specs/session_merge.tla). A PR that a
// session delivers has no work item, so the delivery path never closes its
// issue. The healer reads merged PRs that no work item owns. It closes each
// issue that a `Closes <PROJECT>-N` line names: Done when no activation step
// remains, else a blocking "Activate" follow-up, then Done after the
// follow-up completes. A `Refs` line is a related-only reference and closes
// nothing, because one session issue often takes several PRs.
//
//	webhook fact (merged) ──wake──┐
//	start, every Interval ────────┴─▶ scan ─▶ session_merge row + outbox item
//	                                              │ (once per PR and issue)
//	                                              ▼
//	          guards ─skip─▶ skipped (no write)   deliverSessionMerge
//	                    activation none ─▶ comment, then Done
//	                    activation step ─▶ follow-up ─completed─▶ comment, then Done

// SessionMerges turns on the healer.
type SessionMerges struct {
	// Project is the only itsaplan project whose issues the healer closes.
	Project string
	// Interval spaces scans; a merged-PR webhook fact starts one sooner.
	Interval time.Duration
	// Lookback is the first scan's window.
	Lookback time.Duration
	// StuckAfter is how long a closing issue may wait before it counts
	// as stuck (factory_connector_session_merges_stuck).
	StuckAfter time.Duration
	// SessionUser is the session account's username. An issue assigned to
	// it is session work, not a person's.
	SessionUser string
	// OwnerUser is Joe's itsaplan username and OwnerLogin his GitHub login.
	// A `Closes` line on a PR that OwnerLogin authored is Joe's own
	// instruction, so it closes an issue assigned to OwnerUser with no
	// delegate (HOME-1706). Empty turns the rule off.
	OwnerUser  string
	OwnerLogin string
}

const (
	// sessionMergeOverlap lists merges again that the closed-PR listing
	// showed late, as pollMergedReviews does.
	sessionMergeOverlap = 24 * time.Hour
	// sessionMergeObserve spaces reads of an open Activate follow-up.
	sessionMergeObserve = 5 * time.Minute
	// sessionMergeRevisit bounds the reads of stuck rows per scan.
	sessionMergeRevisit = 50
	// sessionMergeReadTries is how many scans may fail to read a PR's
	// commits before its body and title alone decide.
	sessionMergeReadTries = 3
	// sessionMergeUnclosedWindow bounds how long a skip that left its issue
	// open counts as unclosed (HOME-1706).
	sessionMergeUnclosedWindow = 24 * time.Hour
)

// Skip reasons; each is a bounded metric label.
const (
	skipOtherProject    = "other_project"
	skipRelatedOnly     = "related_only"
	skipNotFound        = "not_found"
	skipArchived        = "archived"
	skipAlreadyDone     = "already_done"
	skipCanceled        = "canceled"
	skipHumanOwned      = "human_owned"
	skipFactoryActive   = "factory_active"
	skipActivationIssue = "activation_issue"
	skipFollowupGone    = "followup_canceled"
	skipClosedElsewhere = "closed_elsewhere"
)

// SessionMergeSkipReasons lists every skip reason, for metric seeding.
var SessionMergeSkipReasons = []string{
	skipOtherProject, skipRelatedOnly, skipNotFound, skipArchived, skipAlreadyDone,
	skipCanceled, skipHumanOwned, skipFactoryActive, skipActivationIssue, skipFollowupGone, skipClosedElsewhere,
}

var (
	// A `Closes` line may end with a `Refs` sentence: `Closes A-1. Refs B-2.`
	closesLine     = regexp.MustCompile(`^Closes:?\s+([A-Z][A-Z0-9]*-[1-9][0-9]*(?:\s*,\s*[A-Z][A-Z0-9]*-[1-9][0-9]*)*)\.?(?:\s+(Refs\b.*))?$`)
	refsLine       = regexp.MustCompile(`^Refs:?\s`)
	closingKey     = regexp.MustCompile(`\b[A-Z][A-Z0-9]*-[1-9][0-9]*\b`)
	activationLine = regexp.MustCompile(`^Activation:\s*(.*)$`)
)

// sessionLines yields the trimmed lines of texts outside fenced code blocks,
// so quoted examples close nothing.
func sessionLines(texts []string, fn func(string)) {
	for _, text := range texts {
		fenced := false
		for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
				fenced = !fenced
				continue
			}
			if !fenced {
				fn(line)
			}
		}
	}
}

// ClosingKeys returns the issue keys that a line of the form
// `Closes KEY[, KEY...]` names, and the keys that only `Refs` lines name. A
// `Refs` sentence after the closing keys, as in `Closes A-1. Refs B-2.`, is
// related only.
// Keys keep their first order and appear once.
func ClosingKeys(texts ...string) (closes, related []string) {
	seen := map[string]bool{}
	var refs []string
	sessionLines(texts, func(line string) {
		if m := closesLine.FindStringSubmatch(line); m != nil {
			for _, k := range closingKey.FindAllString(m[1], -1) {
				if !seen[k] {
					seen[k] = true
					closes = append(closes, k)
				}
			}
			refs = append(refs, closingKey.FindAllString(m[2], -1)...)
		} else if refsLine.MatchString(line) {
			refs = append(refs, closingKey.FindAllString(line, -1)...)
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

// SessionActivation reads `Activation:` lines. Any value other than `none`
// leaves a step pending; no line counts as none, since the `Closes` line
// already states that the work is complete.
func SessionActivation(texts ...string) bool {
	pending := false
	sessionLines(texts, func(line string) {
		if m := activationLine.FindStringSubmatch(line); m != nil {
			v := strings.TrimSpace(m[1])
			pending = pending || (v != "" && !strings.EqualFold(strings.TrimSuffix(v, "."), "none"))
		}
	})
	return pending
}

type sessionMergePayload struct {
	Binding  string `json:"binding"`
	Repo     string `json:"repo"`
	Project  string `json:"project"`
	Number   int    `json:"number"`
	PRURL    string `json:"prUrl"`
	MergeSHA string `json:"mergeSha"`
	HeadSHA  string `json:"headSha"`
	IssueKey string `json:"issueKey"`
	// Author is the PR author's GitHub login. Older payloads have none,
	// which the ownership guard reads as not Joe's.
	Author  string `json:"author,omitempty"`
	Pending bool   `json:"pending"`
	// Step is the reviewer's assessed step only, never commit text.
	Step       string `json:"reviewedStep,omitempty"`
	DoneColumn string `json:"doneColumn,omitempty"`
	Via        string `json:"via"`
}

func (p sessionMergePayload) marker() string {
	return fmt.Sprintf("<!-- factory-activation session-merge=%s#%d issue=%s -->", p.Repo, p.Number, p.IssueKey)
}

func (p sessionMergePayload) commitURL(sha string) string {
	return "https://github.com/" + p.Repo + "/commit/" + sha
}

func (p sessionMergePayload) evidence() string {
	merge := short(p.MergeSHA)
	if p.MergeSHA != "" {
		merge = mdLink(merge, p.commitURL(p.MergeSHA))
	}
	activation := "none"
	if p.Pending {
		activation = "a step is pending"
	}
	return fmt.Sprintf("- Pull request: %s\n- Merge: %s\n- Evidence: the PR names this issue in a `Closes %s` line; activation: %s.\n"+
		"- Actor: the factory connector's session merge healer (HOME-1572), started by %s.\n",
		mdLink("#"+strconv.Itoa(p.Number), p.PRURL), merge, p.IssueKey, activation, p.Via)
}

// pollSessionMerges is the healer's tick phase: it updates the stuck gauge,
// and scans at start, every Interval, and after a merged-PR webhook fact.
func (e *Engine) pollSessionMerges(ctx context.Context) error {
	c := e.cfg.SessionMerges
	if c == nil || e.gh == nil {
		return nil
	}
	now := e.cfg.Now()
	via := ""
	switch {
	case e.sessionMergeNext.IsZero():
		via = "start"
	case e.sessionMergeWake:
		via = "webhook"
	case !now.Before(e.sessionMergeNext):
		via = "periodic"
	}
	var errs []error
	if via != "" {
		e.sessionMergeWake = false
		e.sessionMergeNext = now.Add(c.Interval)
		e.m.SessionMergeScans.WithLabelValues(via).Inc()
		for i := range e.cfg.Bindings {
			b := &e.cfg.Bindings[i]
			if b.ItsaplanProject != c.Project {
				continue
			}
			if err := e.scanSessionMerges(ctx, b, now, via); err != nil {
				if fatal(err) {
					return err
				}
				// The next tick but one scans again.
				e.sessionMergeNext = now.Add(min(c.Interval, time.Minute))
				errs = append(errs, err)
			}
		}
		if err := e.revisitStuckSessionMerges(ctx, now); err != nil {
			if fatal(err) {
				return err
			}
			errs = append(errs, err)
		}
	}
	stuck, err := e.st.StuckSessionMerges(ctx, now.Add(-c.StuckAfter))
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	e.m.SessionMergesStuck.Set(float64(len(stuck)))
	unclosed, err := e.st.UnclosedSessionMerges(ctx, now.Add(-c.StuckAfter), now.Add(-sessionMergeUnclosedWindow))
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	e.m.SessionMergesUnclosed.Set(float64(len(unclosed)))
	return errors.Join(errs...)
}

// scanSessionMerges reads the binding's merged PRs since its checkpoint and
// queues one outbox item for each (PR, issue) pair that a PR closes.
func (e *Engine) scanSessionMerges(ctx context.Context, b *Binding, now time.Time, via string) error {
	c := e.cfg.SessionMerges
	since, err := e.st.SessionMergeSince(ctx, b.Name)
	if err != nil {
		return err
	}
	if since.IsZero() {
		since = now.Add(-c.Lookback)
	}
	until := now.UTC().Truncate(time.Second)
	prs, err := e.gh.MergedSince(ctx, b.repo(), b.BaseBranch, since.Add(-sessionMergeOverlap), func(page int) error {
		return e.BeginStatusRead(ctx, fmt.Sprintf("session-merges/list/%s/%s/%d", b.repo(), b.BaseBranch, page))
	})
	if err != nil {
		return err
	}
	var queued []string
	var errs []error
	for _, pr := range prs {
		key := fmt.Sprintf("%s#%d", b.repo(), pr.Number)
		keys, err := e.scanSessionPR(ctx, b, pr, now, via, e.sessionMergeFails[key] >= sessionMergeReadTries)
		if err != nil {
			if fatal(err) {
				return err
			}
			// One unreadable PR does not hold back the others. It stays in
			// the overlap window, and after sessionMergeReadTries scans its
			// body alone decides.
			if e.sessionMergeFails == nil {
				e.sessionMergeFails = map[string]int{}
			}
			e.sessionMergeFails[key]++
			e.log.WarnContext(ctx, "session merge scan could not read a PR", "pr", key, "tries", e.sessionMergeFails[key], "error", err)
			errs = append(errs, fmt.Errorf("%s: %w", key, err))
			continue
		}
		delete(e.sessionMergeFails, key)
		queued = append(queued, keys...)
	}
	if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
		return e.st.SetSessionMergeSince(ctx, tx, b.Name, until)
	}); err != nil {
		return err
	}
	e.log.InfoContext(ctx, "session merge scan", "binding", b.Name, "via", via, "merged_prs", len(prs), "queued", queued)
	return errors.Join(errs...)
}

var numericIssuePath = regexp.MustCompile(`(?i)/issues?/([0-9]+)`)

// scanSessionPR records one merged PR once and returns the "repo#N/KEY"
// pairs it queued.
func (e *Engine) scanSessionPR(ctx context.Context, b *Binding, pr github.PullRequest, now time.Time, via string, bodyOnly bool) ([]string, error) {
	c := e.cfg.SessionMerges
	if done, err := e.st.SessionMergeScanned(ctx, b.Name, pr.Number); err != nil || done {
		return nil, err
	}
	scanned := store.SessionMerge{
		Binding: b.Name, Number: pr.Number, PRURL: pr.URL, MergeSHA: pr.MergeSHA,
		Outcome: store.SessionMergeScanned, SeenAt: now, Activation: "none",
	}
	owned, err := e.st.FactoryOwnsPR(ctx, b.Name, pr.Number)
	if err != nil {
		return nil, err
	}
	texts := []string{pr.Title, pr.Body}
	if !bodyOnly {
		if err := e.BeginStatusRead(ctx, fmt.Sprintf("session-merges/commits/%s/%d", b.repo(), pr.Number)); err != nil {
			return nil, err
		}
		commits, err := e.gh.PullRequestCommits(ctx, b.repo(), pr.Number, pr.HeadSHA)
		switch {
		case errors.Is(err, github.ErrTooMany):
			// The body still decides delivery, but cannot establish every PR link.
			bodyOnly = true
		case err != nil:
			return nil, err
		}
		for _, cm := range commits {
			texts = append(texts, cm.Commit.Message)
		}
	}
	closes, related := ClosingKeys(texts...)
	if !bodyOnly {
		// PR links expose the title, body and commits, including prose and code blocks.
		text := strings.Join(texts, "\n")
		keys := closingKey.FindAllString(strings.ToUpper(text), -1)
		scanned.LinkedIssueIDs = []string{}
		for _, match := range numericIssuePath.FindAllStringSubmatch(text, -1) {
			scanned.LinkedIssueIDs = append(scanned.LinkedIssueIDs, match[1])
		}
		slices.Sort(keys)
		scanned.LinkedIssueKeys = append([]string{}, slices.Compact(keys)...)
	}
	if owned {
		scanned.Reason = "factory work item"
		return nil, e.w.Tx(ctx, func(tx *sql.Tx) error {
			_, err := e.st.RecordSessionMerge(ctx, tx, scanned)
			return err
		})
	}
	// Every text that can close an issue can also name its step.
	pending := SessionActivation(texts...)
	var own []string
	skipped := map[string]int{}
	for _, k := range closes {
		if strings.HasPrefix(k, c.Project+"-") {
			own = append(own, k)
		} else {
			skipped[skipOtherProject]++
		}
	}
	for _, k := range related {
		if strings.HasPrefix(k, c.Project+"-") {
			skipped[skipRelatedOnly]++
		}
	}
	step := ""
	if pending && len(own) > 0 && b.Review.ReviewerCheck != nil && b.Review.ReviewerCheck.AppID != 0 {
		if err := e.BeginStatusRead(ctx, fmt.Sprintf("session-merges/checks/%s/%d/%s", b.repo(), pr.Number, pr.HeadSHA)); err != nil {
			return nil, err
		}
		checks, err := e.gh.CheckRuns(ctx, b.repo(), pr.HeadSHA)
		if err != nil {
			return nil, err
		}
		step = reviewedActivation(&b.Review, &github.PullRequestDetail{PullRequest: pr}, checks)
	}
	activation := "none"
	if pending {
		activation = cmp.Or(step, activationPending)
	}
	var queued []string
	err = e.w.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := e.st.RecordSessionMerge(ctx, tx, scanned); err != nil {
			return err
		}
		scanned.LinkedIssueKeys = nil // Only the scan marker carries the PR-wide list.
		for _, k := range own {
			row := scanned
			row.IssueKey, row.Outcome, row.Reason, row.Activation = k, store.SessionMergePending, "", activation
			added, err := e.st.RecordSessionMerge(ctx, tx, row)
			if err != nil || !added {
				return err
			}
			payload := sessionMergePayload{
				Binding: b.Name, Repo: b.repo(), Project: c.Project, Number: pr.Number, PRURL: pr.URL,
				MergeSHA: pr.MergeSHA, HeadSHA: pr.HeadSHA, IssueKey: k, Author: pr.Author, Pending: pending, Step: step,
				DoneColumn: b.Review.DoneColumn, Via: via,
			}
			key := fmt.Sprintf("session-merge/%s/%d/%s", b.Name, pr.Number, k)
			if err := e.st.Enqueue(ctx, tx, store.OutboxSessionMerge, key, 0, "", payload); err != nil {
				return err
			}
			queued = append(queued, fmt.Sprintf("%s#%d/%s", b.repo(), pr.Number, k))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for reason, n := range skipped {
		e.m.SessionMerges.WithLabelValues(store.SessionMergeSkipped, reason).Add(float64(n))
	}
	return queued, nil
}

// revisitStuckSessionMerges reads the issues that the healer left open past
// StuckAfter again. A failed row whose issue a person has since completed
// or canceled settles as closed_elsewhere. A skipped row resolves once its
// issue closed or a person changed its status after the scan (HOME-1706).
// Both then leave the unclosed gauge.
func (e *Engine) revisitStuckSessionMerges(ctx context.Context, now time.Time) error {
	c := e.cfg.SessionMerges
	rows, err := e.st.UnclosedSessionMerges(ctx, now.Add(-c.StuckAfter), now.Add(-sessionMergeUnclosedWindow))
	if err != nil {
		return err
	}
	var cols []itsaplan.Column
	// Failed and skipped rows have separate read budgets, so old failed
	// rows never starve newer skips.
	read := map[string]int{}
	for _, m := range rows {
		if m.Outcome == store.SessionMergePending || read[m.Outcome] >= sessionMergeRevisit {
			continue
		}
		read[m.Outcome]++
		if cols == nil {
			if err := e.BeginStatusRead(ctx, "session-merges/revisit/columns"); err != nil {
				return err
			}
			if cols, err = e.its.ProjectColumns(ctx, c.Project); err != nil {
				return err
			}
		}
		n, err := keyNumber(m.IssueKey)
		if err != nil {
			continue
		}
		if err := e.BeginStatusRead(ctx, "session-merges/revisit/"+m.IssueKey); err != nil {
			return err
		}
		is, err := e.its.GetIssueByNumber(ctx, c.Project, n)
		if errors.Is(err, itsaplan.ErrNotFound) && m.Outcome == store.SessionMergeSkipped {
			is = nil // gone: nothing is left open
		} else if err != nil {
			continue // still open as far as the healer knows; the alert stays
		}
		closed := is == nil
		if is != nil {
			s := issueState(is, cols)
			closed = s == "completed" || s == "canceled"
		}
		switch {
		case m.Outcome == store.SessionMergeError && closed:
			if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
				return e.st.SettleSessionMerge(ctx, tx, m.Binding, m.Number, m.IssueKey, store.SessionMergeSkipped, skipClosedElsewhere, now)
			}); err != nil {
				return err
			}
			e.m.SessionMerges.WithLabelValues(store.SessionMergeSkipped, skipClosedElsewhere).Inc()
		case m.Outcome == store.SessionMergeSkipped && (closed || is.StatusSince.After(m.SeenAt)):
			if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
				return e.st.ResolveSessionMerge(ctx, tx, m.Binding, m.Number, m.IssueKey, now)
			}); err != nil {
				return err
			}
		case m.Outcome == store.SessionMergeSkipped:
			key := fmt.Sprintf("%s#%d/%s", m.Binding, m.Number, m.IssueKey)
			if !e.sessionMergeWarned[key] {
				if e.sessionMergeWarned == nil {
					e.sessionMergeWarned = map[string]bool{}
				}
				e.sessionMergeWarned[key] = true // once per row and process
				e.log.WarnContext(ctx, "a merged Closes line left its issue open", "issue", m.IssueKey, "pr", m.Number, "reason", m.Reason)
			}
		}
	}
	return nil
}

func keyNumber(key string) (int64, error) {
	i := strings.LastIndex(key, "-")
	if i < 0 {
		return 0, fmt.Errorf("issue key %q has no number", key)
	}
	return strconv.ParseInt(key[i+1:], 10, 64)
}

// sessionHumanOwned is triageHumanOwned, except that the session account's
// assignment marks session work, and Joe's assignment yields to a `Closes`
// line on a PR that Joe authored: the line is his own instruction
// (HOME-1706). A `human` or `needs-human` label and another person's
// assignment always protect the issue.
//
//	label human/needs-human ─────────────────────▶ protected
//	no assignee, an agent, joesessions or a delegate ▶ session work
//	assigned to Joe, PR by Joe ──────────────────▶ session work
//	any other person ────────────────────────────▶ protected
func sessionHumanOwned(is *itsaplan.Issue, project *itsaplan.Project, c *SessionMerges, author string) bool {
	human, agents := triageOwners(project)
	joe := c.OwnerUser != "" && c.OwnerLogin != "" && strings.EqualFold(author, c.OwnerLogin)
	for _, a := range project.Assignees {
		if (c.SessionUser != "" && a.Username == c.SessionUser) || (joe && a.Username == c.OwnerUser) {
			agents[a.UserID] = true
		}
	}
	return triageHumanOwned(*is, human, agents)
}

// sessionSkip is the guard: a non-empty reason leaves the issue unchanged.
func (e *Engine) sessionSkip(ctx context.Context, p sessionMergePayload, is *itsaplan.Issue, project *itsaplan.Project) (string, error) {
	switch state := issueState(is, project.Columns); {
	case !inProject(is, p.Project):
		return skipOtherProject, nil
	case state == "completed":
		return skipAlreadyDone, nil
	case state == "canceled":
		return skipCanceled, nil
	case is.ArchivedAt != nil:
		return skipArchived, nil
	case sessionHumanOwned(is, project, e.cfg.SessionMerges, p.Author):
		return skipHumanOwned, nil
	}
	w, err := e.st.WorkItemByIssue(ctx, is.ID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", nil
	case err != nil:
		return "", err
	case w.State != store.WorkDone && w.State != store.WorkStopped:
		// The connector's own delivery of the issue is running.
		return skipFactoryActive, nil
	}
	return "", nil
}

// invariant: HOME-1572-1

// deliverSessionMerge applies the merge rule to one (PR, issue) pair. It
// reads the issue again on every attempt, so a guard that a person changes
// before the move still holds.
func (e *Engine) deliverSessionMerge(ctx context.Context, it *store.OutboxItem) error {
	var p sessionMergePayload
	if err := json.Unmarshal(it.Payload, &p); err != nil {
		return e.st.OutboxAbandon(ctx, e.st.DB, it.ID, err.Error())
	}
	row, err := e.st.GetSessionMerge(ctx, p.Binding, p.Number, p.IssueKey)
	if err != nil {
		return err
	}
	if row.Outcome == store.SessionMergeDone || row.Outcome == store.SessionMergeSkipped {
		return e.st.OutboxDelivered(ctx, e.st.DB, it.ID)
	}
	n, err := keyNumber(p.IssueKey)
	if err != nil {
		return e.settleSession(ctx, it, p, store.SessionMergeSkipped, skipNotFound)
	}
	if err := e.guard(ctx); err != nil {
		return err
	}
	project, err := e.its.GetProject(ctx, p.Project)
	if err != nil {
		return err
	}
	is, err := e.its.GetIssueByNumber(ctx, p.Project, n)
	if errors.Is(err, itsaplan.ErrNotFound) {
		return e.settleSession(ctx, it, p, store.SessionMergeSkipped, skipNotFound)
	}
	if err != nil {
		return err
	}
	reason, err := e.sessionSkip(ctx, p, is, project)
	if err != nil {
		return err
	}
	if reason != "" {
		return e.settleSession(ctx, it, p, store.SessionMergeSkipped, reason)
	}
	if row.MoveStarted {
		// A Done move started and the issue is open: a person reopened it
		// after the move, or the move never completed (a crash). The
		// connector cannot tell, so it writes nothing more and the stuck
		// gauge pages a person until someone closes the issue.
		return e.settleSession(ctx, it, p, store.SessionMergeError, "a Done move started but the issue is open again")
	}
	// An open Activate follow-up blocks Done, whoever filed it: a factory
	// merge, or an earlier PR of the same issue.
	if !p.Pending && openActivationBlocker(is, project.Columns) == nil {
		body := fmt.Sprintf("Merged: %s is done.\n\n%s", p.IssueKey, p.evidence())
		return e.closeSessionIssue(ctx, it, p, is, project, "comment/session-merge/", body)
	}
	return e.activateSessionIssue(ctx, it, p, row, is, project)
}

// closeSessionIssue posts the comment, then moves the issue to Done.
func (e *Engine) closeSessionIssue(ctx context.Context, it *store.OutboxItem, p sessionMergePayload, is *itsaplan.Issue,
	project *itsaplan.Project, prefix, body string,
) error {
	key := fmt.Sprintf("%s%s/%d/%s", prefix, p.Binding, p.Number, p.IssueKey)
	if err := e.st.Enqueue(ctx, e.st.DB, store.OutboxComment, key, 0, "", commentPayload{IssueID: is.ID, Body: body, Once: true}); err != nil {
		return err
	}
	if ready, err := e.st.CommentSettled(ctx, key); err != nil || !ready {
		return err // the comment goes first; this item tries again
	}
	var done *itsaplan.Column
	for i := range project.Columns {
		c := &project.Columns[i]
		match := c.StateType == "completed"
		if p.DoneColumn != "" {
			match = strings.EqualFold(c.Name, p.DoneColumn)
		}
		if match && (done == nil || c.Position < done.Position) {
			done = c
		}
	}
	if done == nil {
		return fmt.Errorf("project %s has no done column", p.Project)
	}
	if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
		return e.st.SessionMoveStarted(ctx, tx, p.Binding, p.Number, p.IssueKey, e.cfg.Now(), false)
	}); err != nil {
		return err
	}
	if err := e.its.MoveIssue(ctx, is.ID, done.ID); err != nil {
		// A failed move did not complete as far as the connector knows: the
		// next attempt reads the issue again and may move it.
		if cerr := e.w.Tx(ctx, func(tx *sql.Tx) error {
			return e.st.SessionMoveStarted(ctx, tx, p.Binding, p.Number, p.IssueKey, time.Time{}, true)
		}); cerr != nil {
			return errors.Join(err, cerr)
		}
		return err
	}
	e.log.InfoContext(ctx, "session merge closed an issue", "issue", p.IssueKey, "pr", p.Number, "via", p.Via)
	return e.settleSession(ctx, it, p, store.SessionMergeDone, "")
}

// activateSessionIssue files or reuses the blocking Activate follow-up, then
// waits for it. The parent stays where it is until the follow-up completes.
func (e *Engine) activateSessionIssue(ctx context.Context, it *store.OutboxItem, p sessionMergePayload, row *store.SessionMerge,
	is *itsaplan.Issue, project *itsaplan.Project,
) error {
	cols := project.Columns
	if isActivationIssue(is) {
		// The tracker keeps one activation level: a note, and both stay open.
		key := fmt.Sprintf("comment/session-merge-activation-issue/%s/%d/%s", p.Binding, p.Number, p.IssueKey)
		if err := e.st.Enqueue(ctx, e.st.DB, store.OutboxComment, key, 0, "", commentPayload{
			IssueID: is.ID, Once: true,
			Body: activationTicketNote(p.IssueKey, cmp.Or(p.Step, activationPending)) + "\n\n" + p.evidence(),
		}); err != nil {
			return err
		}
		return e.settleSession(ctx, it, p, store.SessionMergeSkipped, skipActivationIssue)
	}
	var follow *itsaplan.Issue
	var err error
	switch {
	case row.FollowupID != 0:
		if err := e.guard(ctx); err != nil {
			return err
		}
		if follow, err = e.its.GetIssue(ctx, row.FollowupID); err != nil {
			return err
		}
	default:
		if follow, err = e.findSessionFollowup(ctx, it, p, is, cols); err != nil {
			return err
		}
		if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
			return e.st.RecordSessionFollowup(ctx, tx, p.Binding, p.Number, p.IssueKey, follow.ID, follow.Identifier)
		}); err != nil {
			return err
		}
	}
	state := issueState(follow, cols)
	if !inProject(follow, p.Project) || state == "canceled" || (follow.ArchivedAt != nil && state != "completed") {
		return e.settleSession(ctx, it, p, store.SessionMergeSkipped, skipFollowupGone)
	}
	if !blocks(follow, is.ID) {
		if err := e.guard(ctx); err != nil {
			return err
		}
		if err := e.its.BlockIssue(ctx, follow.ID, is.ID); err != nil {
			return err
		}
	}
	if row.Outcome == store.SessionMergePending {
		key := fmt.Sprintf("comment/session-merge-followup/%s/%d/%s", p.Binding, p.Number, p.IssueKey)
		body := fmt.Sprintf("Merged: %s still needs activation.\n\nOutstanding step: %s\n\n%s stays open, blocked by %s. "+
			"The connector moves it to Done after %s completes.\n\n%s",
			p.IssueKey, cmp.Or(p.Step, activationPending), p.IssueKey, follow.Identifier, follow.Identifier, p.evidence())
		if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
			if err := e.st.Enqueue(ctx, tx, store.OutboxComment, key, 0, "", commentPayload{IssueID: is.ID, Body: body, Once: true}); err != nil {
				return err
			}
			return e.st.SettleSessionMerge(ctx, tx, p.Binding, p.Number, p.IssueKey, store.SessionMergeFollowup, follow.Identifier, e.cfg.Now())
		}); err != nil {
			return err
		}
		e.m.SessionMerges.WithLabelValues(store.SessionMergeFollowup, "").Inc()
		e.log.InfoContext(ctx, "session merge filed an activation follow-up", "issue", p.IssueKey, "followup", follow.Identifier, "pr", p.Number)
	}
	if state != "completed" {
		return e.st.WaitActivation(ctx, it.ID, e.cfg.Now().Add(sessionMergeObserve))
	}
	body := fmt.Sprintf("Merged and activated: %s is done. Its activation follow-up %s is complete.\n\n%s",
		p.IssueKey, follow.Identifier, p.evidence())
	return e.closeSessionIssue(ctx, it, p, is, project, "comment/session-merge-activated/", body)
}

// findSessionFollowup reuses the parent's open Activate blocker or the
// issue with this pair's marker, and creates one only when neither exists.
// A create whose outcome is unknown is never repeated.
func (e *Engine) findSessionFollowup(ctx context.Context, it *store.OutboxItem, p sessionMergePayload, is *itsaplan.Issue, cols []itsaplan.Column) (*itsaplan.Issue, error) {
	if err := e.guard(ctx); err != nil {
		return nil, err
	}
	if open := openActivationBlocker(is, cols); open != nil {
		return e.its.GetIssue(ctx, open.ID)
	}
	hits, err := e.its.SearchIssues(ctx, p.Project, p.marker())
	if err != nil {
		return nil, err
	}
	for _, h := range hits {
		if strings.Contains(h.Description, p.marker()) && inProject(&h, p.Project) {
			return e.its.GetIssue(ctx, h.ID)
		}
	}
	if it.SendStarted {
		return nil, errors.New("session activation create outcome unknown; marker not found; refusing a second create")
	}
	todo := firstColumn(cols, "unstarted")
	if todo == nil {
		todo = firstColumn(cols, "backlog")
	}
	if todo == nil {
		return nil, errors.New("project has no unstarted or backlog column")
	}
	title := []rune(activationTitlePrefix + p.IssueKey + ": " + is.Title)
	if len(title) > 255 {
		title = title[:255]
	}
	issueURL := e.expand(e.cfg.Links.Issue, &store.WorkItem{IssueKey: p.IssueKey, IssueID: is.ID}, 0, "")
	create := itsaplan.NewIssue{
		Title: string(title), ColumnID: todo.ID,
		// The follow-up's own key is unknown until it exists; the step and
		// marker are enough to find and finish it.
		Description: fmt.Sprintf("%s\n\nOriginal issue: %s\nMerged PR: %s\nDelivered head: %s\n\n%s\n",
			cmp.Or(p.Step, activationPending), mdLink(p.IssueKey, issueURL), p.PRURL, p.commitURL(p.HeadSHA), p.marker()),
	}
	if is.Priority != nil {
		create.Priority = *is.Priority
	}
	if err := e.st.OutboxSendStarted(ctx, it.ID); err != nil {
		return nil, err
	}
	if err := e.guard(ctx); err != nil {
		return nil, err
	}
	follow, err := e.its.CreateIssue(ctx, p.Project, create)
	if err != nil {
		if notCreated(err) {
			if cerr := e.st.OutboxSendCleared(ctx, it.ID); cerr != nil {
				return nil, cerr
			}
		}
		return nil, err
	}
	if follow.ID == 0 || !inProject(follow, p.Project) {
		return nil, errors.New("activation create returned an incomplete issue identity")
	}
	return follow, nil
}

// settleSession records the outcome, counts it, and ends the outbox item.
func (e *Engine) settleSession(ctx context.Context, it *store.OutboxItem, p sessionMergePayload, outcome, reason string) error {
	if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
		if err := e.st.SettleSessionMerge(ctx, tx, p.Binding, p.Number, p.IssueKey, outcome, reason, e.cfg.Now()); err != nil {
			return err
		}
		if outcome == store.SessionMergeError {
			return e.st.OutboxAbandon(ctx, tx, it.ID, clip(reason, maxErrorText))
		}
		return e.st.OutboxDelivered(ctx, tx, it.ID)
	}); err != nil {
		return err
	}
	label := reason
	if outcome != store.SessionMergeSkipped {
		label = ""
	}
	e.m.SessionMerges.WithLabelValues(outcome, label).Inc()
	if outcome == store.SessionMergeSkipped {
		level := slog.LevelInfo
		if slices.Contains(store.UnclosedSkips, reason) {
			level = slog.LevelWarn // the issue stays open although the PR said Closes
		}
		e.log.Log(ctx, level, "session merge left an issue unchanged", "issue", p.IssueKey, "pr", p.Number, "reason", reason)
	}
	return nil
}

// abandonSessionMerge records a healer that cannot act: the stuck gauge
// then counts the row until a person closes the issue.
func (e *Engine) abandonSessionMerge(ctx context.Context, it *store.OutboxItem, err error) error {
	var p sessionMergePayload
	if json.Unmarshal(it.Payload, &p) != nil {
		return e.st.OutboxAbandon(ctx, e.st.DB, it.ID, clip(err.Error(), maxErrorText))
	}
	e.log.ErrorContext(ctx, "session merge healer gave up", "issue", p.IssueKey, "pr", p.Number, "error", err)
	return e.settleSession(ctx, it, p, store.SessionMergeError, err.Error())
}
