package intsectriage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/intsecaudit"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
)

// Tracker is the itsaplan client with the INTSEC key (homelab-intsec).
type Tracker interface {
	Me(ctx context.Context) (string, error)
	GetProject(ctx context.Context, key string) (*itsaplan.Project, error)
	ProjectIssues(ctx context.Context, key string) ([]itsaplan.Issue, error)
	IssueAuthor(ctx context.Context, id int64) (string, error)
	FindComment(ctx context.Context, issueID int64, matches func(itsaplan.FeedItem) bool) (*itsaplan.FeedItem, error)
	CreateIssue(ctx context.Context, project string, in itsaplan.NewIssue) (*itsaplan.Issue, error)
	Comment(ctx context.Context, issueID int64, body string) error
	AddIssueLabels(ctx context.Context, project string, issueID int64, labelIDs ...int64) error
}

// Fixes is the itsaplan client with the HOME key (homelab-intsec-fix).
type Fixes interface {
	GetProject(ctx context.Context, key string) (*itsaplan.Project, error)
	ProjectIssues(ctx context.Context, key string) ([]itsaplan.Issue, error)
	ArchivedIssues(ctx context.Context, key string) ([]itsaplan.Issue, error)
	CreateIssue(ctx context.Context, project string, in itsaplan.NewIssue) (*itsaplan.Issue, error)
}

// Semgrep is the job's Semgrep API access. Only the job holds the key.
type Semgrep interface {
	// Deployment returns the deployment slug, or an error when the API is
	// unavailable.
	Deployment(ctx context.Context) (string, error)
	// Ignore marks one finding Ignored. It returns the IDs Semgrep triaged,
	// and true when they include the requested ID: Semgrep also triages the
	// same-fingerprint findings on other branches.
	Ignore(ctx context.Context, org, issueType string, id int64, reason, note string) ([]int64, bool)
}

// Dependabot dismisses Dependabot alerts with the job's own GitHub token
// (vulnerability_alerts write, homelab only).
type Dependabot interface {
	// Dismiss dismisses one alert of the advisory ghsa. It returns nil when
	// the alert is already not open, and an error when the alert belongs to
	// another advisory.
	Dismiss(ctx context.Context, number int64, ghsa, reason, comment string) error
}

// Job is one run.
type Job struct {
	RecordAttempt intsecaudit.ReserveReminder
	Config        Config
	Tracker       Tracker
	Fixes         Fixes
	Semgrep       Semgrep
	// Dependabot is nil while the chart's intsecTriage.dependabot flag is
	// off: Dependabot false positives then get the label for Joe.
	Dependabot Dependabot
	Sessions   intsecaudit.Sessions
	Tasks      intsecaudit.Tasks
	// RunID names this run (the Kubernetes Job's name).
	RunID string
	Poll  time.Duration
	Log   *slog.Logger
	Now   func() time.Time
	// Ref returns a fresh random intent reference (t- and 16 hex digits).
	Ref func() string
	// homeIssues caches the HOME issues for intent lookups in one run.
	homeIssues []itsaplan.Issue
	homeRead   bool
}

func randomRef() string {
	var b [8]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails
	return "t-" + hex.EncodeToString(b[:])
}

// ErrUnavailable marks a run that could not read itsaplan or Semgrep.
var ErrUnavailable = errors.New("intsec-triage: unavailable")

// targets are the IDs the job resolves before it acts.
type targets struct {
	me, sync         string
	parentColumn     int64
	syncLabel        int64
	dismissLabel     int64
	fixBacklog, todo int64
	assignee         string
	open             map[int64]bool
}

// Run triages once. It starts the model only when an issue changed and no
// session failed for the same issues in the last retryAfter. It reports an
// unavailable dependency in its exit status, and in a run comment at most
// once per reason in retryAfter.
func (j *Job) Run(ctx context.Context) error {
	timeout, err := j.Config.Validate()
	if err != nil {
		return fmt.Errorf("intsec-triage config: %w", err)
	}
	if j.Now == nil {
		j.Now = time.Now
	}
	if j.Poll <= 0 {
		j.Poll = 30 * time.Second
	}
	if j.Ref == nil {
		j.Ref = randomRef
	}
	deadline := j.Now().Add(timeout)
	// Without INTSEC the job has nowhere to write; the failed Job reports it.
	t, issues, err := j.intsec(ctx)
	if err != nil {
		return fmt.Errorf("%w: itsaplan INTSEC: %v", ErrUnavailable, err)
	}
	parent, err := j.parent(ctx, t, issues)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	last, lastErr := j.lastRun(ctx, parent, t.me)
	unavailable := func(reason string, cause error) error {
		j.Log.WarnContext(ctx, "intsec-triage unavailable", "reason", reason, "error", cause)
		// One comment per reason in retryAfter: the job runs every 15 minutes.
		if last != nil && last.recent(j.Now()) && last.body == UnavailableComment(reason) {
			return fmt.Errorf("%w: %s", ErrUnavailable, reason)
		}
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if err := j.Tracker.Comment(cctx, parent, UnavailableComment(reason)); err != nil {
			j.Log.WarnContext(ctx, "intsec-triage run comment", "error", err)
		}
		return fmt.Errorf("%w: %s", ErrUnavailable, reason)
	}
	if lastErr != nil {
		return unavailable("the run comments could not be read", lastErr)
	}
	org, err := j.Semgrep.Deployment(ctx)
	if err != nil {
		return unavailable("the Semgrep API did not answer", err)
	}
	if err := j.home(ctx, &t); err != nil {
		return unavailable("the "+j.Config.FixProject+" project could not be read", err)
	}
	pending, skipped, err := j.pending(ctx, t, issues)
	if err != nil {
		return unavailable("the INTSEC issues could not be read", err)
	}
	if len(pending) == 0 {
		j.Log.InfoContext(ctx, "intsec-triage: no INTSEC issue changed; the model did not run", "skipped", skipped)
		return nil
	}
	// A session that kagent never accepted did not run the model: no backoff.
	if last != nil && last.status == "failed" && last.recent(j.Now()) && last.covers(pending) &&
		!intsecaudit.NotAccepted("triage", FailedReason(last.body)) {
		j.Log.InfoContext(ctx, "intsec-triage: the last session failed for the same issues; the model did not run",
			"changed", len(pending), "retry_after", last.at.Add(retryAfter))
		return nil
	}
	counts := Counts{Changed: len(pending), Skipped: skipped}
	batch := pending
	if len(batch) > j.Config.MaxIssues {
		batch = batch[:j.Config.MaxIssues]
	}
	counts.Waiting = len(pending) - len(batch)
	byID := map[int64]Finding{}
	for _, f := range batch {
		byID[f.IssueID] = f
	}
	answer, failure := intsecaudit.SessionRun{
		Sessions: j.Sessions, Tasks: j.Tasks, RecordAttempt: j.RecordAttempt,
		Agent:    kagent.AgentRef{Namespace: j.Config.AgentNamespace, Name: j.Config.AgentName},
		Followup: triageFollowup, Kind: "triage", RunID: j.RunID, Deadline: deadline, Poll: j.Poll, Now: j.Now, Log: j.Log,
	}.Run(ctx, j.Config.Prompt(batch))
	var result *Result
	if failure == "" {
		result, err = ParseResult(answer, byID)
		if err != nil {
			j.Log.WarnContext(ctx, "intsec-triage result rejected", "error", err)
			failure = "the session's result did not pass the job's checks"
		}
	}
	if failure != "" {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		// Only a session that ran the model blocks the same issues.
		var ids []int64
		if !intsecaudit.NotAccepted("triage", failure) {
			for _, f := range pending {
				ids = append(ids, f.IssueID)
			}
		}
		if err := j.Tracker.Comment(cctx, parent, FailedComment(failure, ids)); err != nil {
			j.Log.WarnContext(ctx, "intsec-triage failure comment", "error", err)
		}
		return errors.New("intsec-triage: " + failure)
	}
	counts.Rejected = len(result.Rejected)
	counts.Stray = result.Stray
	counts.Missing = len(batch) - len(result.Verdicts) - len(result.Rejected)
	// Each issue without a usable verdict gets a fixed rejection comment;
	// the third one makes later runs skip it.
	judged := map[int64]bool{}
	for _, v := range result.Verdicts {
		judged[v.Issue] = true
	}
	for _, f := range batch {
		if judged[f.IssueID] {
			continue
		}
		reason, rejected := result.Rejected[f.IssueID]
		j.Log.InfoContext(ctx, "intsec-triage no usable verdict", "issue", f.IssueID, "reason", reason)
		if err := j.Tracker.Comment(ctx, f.IssueID, RejectedComment(f, !rejected)); err != nil {
			counts.Failed++
			j.Log.WarnContext(ctx, "intsec-triage rejection comment", "issue", f.IssueID, "error", err)
		}
	}
	for _, v := range result.Verdicts {
		outcome, err := j.apply(ctx, t, org, byID[v.Issue], v)
		if err != nil {
			counts.Failed++
			j.Log.WarnContext(ctx, "intsec-triage write failed", "issue", v.Issue, "verdict", v.Verdict, "error", err)
			continue
		}
		counts.Judged++
		switch outcome {
		case OutcomeFiled:
			counts.Filed++
		case OutcomeRotate:
			counts.Rotate++
		case OutcomeIgnored:
			counts.Ignored++
		case OutcomeDismissed:
			counts.Dismissed++
		case OutcomeDismissal:
			counts.Dismissal++
		}
	}
	if err := j.Tracker.Comment(ctx, parent, RunComment(counts)); err != nil {
		return fmt.Errorf("record the run: %w", err)
	}
	j.Log.InfoContext(ctx, "intsec-triage run done", "changed", counts.Changed, "judged", counts.Judged,
		"filed", counts.Filed, "rotate", counts.Rotate, "ignored", counts.Ignored, "dismissal", counts.Dismissal,
		"rejected", counts.Rejected, "missing", counts.Missing, "failed", counts.Failed, "waiting", counts.Waiting)
	if counts.Failed > 0 {
		return fmt.Errorf("intsec-triage: %d writes failed", counts.Failed)
	}
	return nil
}

// intsec reads the job's identity and the INTSEC project.
func (j *Job) intsec(ctx context.Context) (targets, []itsaplan.Issue, error) {
	var t targets
	me, err := j.Tracker.Me(ctx)
	if err != nil {
		return t, nil, err
	}
	t.me = me
	p, err := j.Tracker.GetProject(ctx, j.Config.Project)
	if err != nil {
		return t, nil, err
	}
	if p.Project.Key != j.Config.Project {
		return t, nil, fmt.Errorf("the key reads project %q, not %s", p.Project.Key, j.Config.Project)
	}
	t.open = map[int64]bool{}
	best := -1
	for _, c := range p.Columns {
		switch c.StateType {
		case "backlog":
			if best < 0 || c.Position < best {
				best, t.parentColumn = c.Position, c.ID
			}
			t.open[c.ID] = true
		case "unstarted", "started":
			t.open[c.ID] = true
		}
	}
	for _, l := range p.Labels {
		switch l.Name {
		case j.Config.SyncLabel:
			t.syncLabel = l.ID
		case j.Config.DismissLabel:
			t.dismissLabel = l.ID
		}
	}
	for _, a := range p.Assignees {
		// Never resolve a member with the sync agent's name.
		if a.Kind == "agent" && a.Username == j.Config.SyncAgent {
			t.sync = a.UserID
		}
	}
	switch {
	case t.parentColumn == 0:
		return t, nil, fmt.Errorf("%s has no backlog column", j.Config.Project)
	case t.syncLabel == 0 || t.dismissLabel == 0:
		return t, nil, fmt.Errorf("%s lacks the %q or %q label: run the itsaplan bootstrap", j.Config.Project, j.Config.SyncLabel, j.Config.DismissLabel)
	case t.sync == "" || t.sync == me:
		return t, nil, fmt.Errorf("%s has no %s agent", j.Config.Project, j.Config.SyncAgent)
	}
	issues, err := j.Tracker.ProjectIssues(ctx, j.Config.Project)
	return t, issues, err
}

// runRecord is the job's newest run comment on the parent issue.
type runRecord struct {
	body, status string
	issues       map[int64]bool
	// at is zero when the API time does not parse; such a record is never
	// recent.
	at time.Time
}

func (r *runRecord) recent(now time.Time) bool {
	return !r.at.IsZero() && now.Sub(r.at) < retryAfter
}

// covers is true when every pending issue was pending in the recorded run.
func (r *runRecord) covers(pending []Finding) bool {
	for _, f := range pending {
		if !r.issues[f.IssueID] {
			return false
		}
	}
	return true
}

// lastRun reads the job's newest run comment, or nil when it has none.
func (j *Job) lastRun(ctx context.Context, parent int64, me string) (*runRecord, error) {
	var rec *runRecord
	_, err := j.Tracker.FindComment(ctx, parent, func(c itsaplan.FeedItem) bool {
		if c.ActorUserID != me {
			return false
		}
		status, issues, ok := ParseRun(c.Body)
		if !ok {
			return false
		}
		rec = &runRecord{body: c.Body, status: status, issues: issues}
		if at, err := time.Parse(time.RFC3339Nano, c.CreatedAt); err == nil {
			rec.at = at
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	return rec, nil
}

// home resolves the HOME columns and the rotation assignee.
func (j *Job) home(ctx context.Context, t *targets) error {
	p, err := j.Fixes.GetProject(ctx, j.Config.FixProject)
	if err != nil {
		return err
	}
	if p.Project.Key != j.Config.FixProject {
		return fmt.Errorf("the fix key reads project %q, not %s", p.Project.Key, j.Config.FixProject)
	}
	backlog, todo := -1, -1
	for _, c := range p.Columns {
		if c.StateType == "backlog" && (backlog < 0 || c.Position < backlog) {
			backlog, t.fixBacklog = c.Position, c.ID
		}
		if c.StateType == "unstarted" && (todo < 0 || c.Position < todo) {
			todo, t.todo = c.Position, c.ID
		}
	}
	for _, a := range p.Assignees {
		// Never resolve an agent with the member's name.
		if a.Kind == "member" && a.Username == j.Config.Assignee {
			t.assignee = a.UserID
		}
	}
	switch {
	case t.fixBacklog == 0 || t.todo == 0:
		return fmt.Errorf("%s lacks a backlog or Todo column", j.Config.FixProject)
	case t.assignee == "":
		return fmt.Errorf("%s lacks member %s", j.Config.FixProject, j.Config.Assignee)
	}
	return nil
}

// parent is the issue the job created to hold its run comments, created on
// the first run. Another author's copy of the marker is ignored.
func (j *Job) parent(ctx context.Context, t targets, issues []itsaplan.Issue) (int64, error) {
	var ids []int64
	for _, issue := range issues {
		if issue.Parent == nil && strings.HasPrefix(issue.Description, ParentMarker+"\n") {
			ids = append(ids, issue.ID)
		}
	}
	sort.Slice(ids, func(a, b int) bool { return ids[a] < ids[b] })
	for _, id := range ids {
		author, err := j.Tracker.IssueAuthor(ctx, id)
		if err != nil {
			return 0, fmt.Errorf("read the author of issue %d: %w", id, err)
		}
		if author == t.me {
			return id, nil
		}
	}
	created, err := j.Tracker.CreateIssue(ctx, j.Config.Project, itsaplan.NewIssue{
		Title: ParentTitle, Description: ParentDescription(), ColumnID: t.parentColumn,
	})
	if err != nil {
		return 0, fmt.Errorf("create the parent issue: %w", err)
	}
	return created.ID, nil
}

// pending is every open issue that the sync created and the job has not
// recorded for its current finding key, oldest first, and the count of
// issues skipped after maxAttempts rejection comments. Each issue's author
// comes from its creation event: a marker in another author's issue never
// maps to a Semgrep finding.
func (j *Job) pending(ctx context.Context, t targets, issues []itsaplan.Issue) ([]Finding, int, error) {
	var out []Finding
	skipped := 0
	sort.Slice(issues, func(a, b int) bool { return issues[a].ID < issues[b].ID })
	for _, issue := range issues {
		if issue.ArchivedAt != nil || !t.open[issue.ColumnID] || !hasLabel(issue, t.syncLabel) {
			continue
		}
		f, ok := ParseFinding(issue)
		if !ok {
			continue
		}
		author, err := j.Tracker.IssueAuthor(ctx, issue.ID)
		if err != nil {
			return nil, 0, fmt.Errorf("read the author of issue %d: %w", issue.ID, err)
		}
		if author != t.sync {
			continue
		}
		// One pass over the comments: stop at a record, count rejections.
		attempts := 0
		done, err := j.Tracker.FindComment(ctx, issue.ID, func(c itsaplan.FeedItem) bool {
			if c.ActorUserID != t.me {
				return false
			}
			if key, ok := RejectedKey(c.Body); ok && key == f.Key {
				attempts++
				return false
			}
			key, ok := RecordKey(c.Body)
			return ok && key == f.Key
		})
		if err != nil {
			return nil, 0, fmt.Errorf("read the comments of issue %d: %w", issue.ID, err)
		}
		switch {
		case done != nil:
		case attempts >= maxAttempts:
			skipped++
		default:
			out = append(out, f)
		}
	}
	return out, skipped, nil
}

func hasLabel(issue itsaplan.Issue, id int64) bool {
	for _, l := range issue.LabelIDs {
		if l == id {
			return true
		}
	}
	return false
}

// apply acts on one checked verdict and records it on the INTSEC issue. The
// Semgrep finding ID comes from the sync's marker line (f), never from v.
func (j *Job) apply(ctx context.Context, t targets, org string, f Finding, v Verdict) (string, error) {
	// A HOME issue that an earlier run filed without its record: record it
	// now and create nothing.
	if in, ticket, err := j.unrecorded(ctx, t.me, f); err != nil {
		return "", err
	} else if ticket != "" {
		outcome := OutcomeFiled
		if in.Verdict == Secret {
			outcome = OutcomeRotate
		}
		v.Verdict = in.Verdict
		if err := j.Tracker.Comment(ctx, f.IssueID, RecordComment(f, v, outcome, ticket, nil)); err != nil {
			return "", fmt.Errorf("record the verdict: %w", err)
		}
		return outcome, nil
	}
	var outcome, ticket string
	var also []int64
	switch {
	case v.Verdict == Real || v.Verdict == Secret:
		ref := j.Ref()
		if err := j.Tracker.Comment(ctx, f.IssueID, IntentComment(f, v.Verdict, ref)); err != nil {
			return "", fmt.Errorf("record the intent: %w", err)
		}
		in := itsaplan.NewIssue{
			Title: intsecaudit.Plain(v.Title, maxTitleChars), Description: FixDescription(ref),
			Priority: "high", ColumnID: t.fixBacklog,
		}
		outcome = OutcomeFiled
		if v.Verdict == Secret {
			// Assigned to Joe with no delegate: his "Needs Joe" view.
			in = itsaplan.NewIssue{
				Title: RotateTitle, Description: RotateDescription(f, ref),
				Priority: "urgent", ColumnID: t.todo, AssigneeUserID: t.assignee,
			}
			outcome = OutcomeRotate
		}
		created, err := j.Fixes.CreateIssue(ctx, j.Config.FixProject, in)
		if err != nil {
			return "", fmt.Errorf("file the %s issue: %w", outcome, err)
		}
		ticket = created.Identifier
	case v.Verdict == FalsePositive && f.SemgrepID > 0:
		ids, ok := j.Semgrep.Ignore(ctx, org, f.Product, f.SemgrepID, v.Reason, "INTSEC triage (HOME-86): "+v.Note)
		if !ok {
			return "", errors.New("Semgrep did not confirm the ignore of this finding")
		}
		for _, id := range ids {
			if id != f.SemgrepID {
				also = append(also, id)
			}
		}
		outcome = OutcomeIgnored
	case v.Verdict == FalsePositive && f.Product == "dependabot" && j.Dependabot != nil && len(f.Alerts) > 0:
		// The alert numbers come from the sync's finding data, never from
		// v. A partial failure leaves the issue pending; the next run skips
		// the alerts that are no longer open.
		comment := intsecaudit.Plain("INTSEC triage (HOME-86): "+v.Note, maxDismissChars)
		for _, n := range f.Alerts {
			if err := j.Dependabot.Dismiss(ctx, n, f.GHSA, dependabotReasons[v.Reason], comment); err != nil {
				return "", fmt.Errorf("dismiss Dependabot alert %d: %w", n, err)
			}
		}
		also = f.Alerts
		outcome = OutcomeDismissed
	case v.Verdict == FalsePositive:
		if err := j.Tracker.AddIssueLabels(ctx, j.Config.Project, f.IssueID, t.dismissLabel); err != nil {
			return "", fmt.Errorf("label the issue: %w", err)
		}
		outcome = OutcomeDismissal
	default:
		return "", fmt.Errorf("unchecked verdict %q", v.Verdict)
	}
	if err := j.Tracker.Comment(ctx, f.IssueID, RecordComment(f, v, outcome, ticket, also)); err != nil {
		return "", fmt.Errorf("record the verdict: %w", err)
	}
	return outcome, nil
}

// unrecorded finds the job's newest intent for the finding and the HOME
// issue that carries its reference, if one exists. pending already showed
// that the finding has no record.
func (j *Job) unrecorded(ctx context.Context, me string, f Finding) (Intent, string, error) {
	var in Intent
	found, err := j.Tracker.FindComment(ctx, f.IssueID, func(c itsaplan.FeedItem) bool {
		parsed, ok := ParseIntent(c.Body)
		if !ok || c.ActorUserID != me || parsed.Key != f.Key {
			return false
		}
		in = parsed
		return true
	})
	if err != nil {
		return Intent{}, "", fmt.Errorf("read the intents: %w", err)
	}
	if found == nil {
		return Intent{}, "", nil
	}
	if !j.homeRead {
		active, err := j.Fixes.ProjectIssues(ctx, j.Config.FixProject)
		if err != nil {
			return Intent{}, "", fmt.Errorf("read %s: %w", j.Config.FixProject, err)
		}
		archived, err := j.Fixes.ArchivedIssues(ctx, j.Config.FixProject)
		if err != nil {
			return Intent{}, "", fmt.Errorf("read archived %s: %w", j.Config.FixProject, err)
		}
		j.homeIssues, j.homeRead = append(active, archived...), true
	}
	for _, issue := range j.homeIssues {
		if HasRef(issue.Description, in.Ref) {
			return in, issue.Identifier, nil
		}
	}
	return in, "", nil
}
