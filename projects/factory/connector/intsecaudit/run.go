package intsecaudit

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
)

// Tracker is the part of the itsaplan client the job uses, with the
// homelab-intsec key as its coordinator.
type Tracker interface {
	Me(ctx context.Context) (string, error)
	GetProject(ctx context.Context, key string) (*itsaplan.Project, error)
	ProjectIssues(ctx context.Context, key string) ([]itsaplan.Issue, error)
	ArchivedIssues(ctx context.Context, key string) ([]itsaplan.Issue, error)
	IssueAuthor(ctx context.Context, id int64) (string, error)
	FindComment(ctx context.Context, issueID int64, matches func(itsaplan.FeedItem) bool) (*itsaplan.FeedItem, error)
	CreateIssue(ctx context.Context, project string, in itsaplan.NewIssue) (*itsaplan.Issue, error)
	Comment(ctx context.Context, issueID int64, body string) error
}

// Sessions is the part of kagent's SessionService the job uses.
type Sessions interface {
	CreateSession(ctx context.Context, agent kagent.AgentRef, requestID string) (*kagent.Session, error)
	ListSessions(ctx context.Context, agent kagent.AgentRef, pageToken string) ([]*kagent.Session, string, error)
	ForceDeleteSession(ctx context.Context, id string) (*kagent.Session, error)
}

// Tasks is the part of kagent's A2A gateway the job uses.
type Tasks interface {
	Send(ctx context.Context, agent kagent.AgentRef, msg kagent.Message) (*kagent.Task, error)
	GetTask(ctx context.Context, agent kagent.AgentRef, taskID string) (*kagent.Task, error)
	CancelTask(ctx context.Context, agent kagent.AgentRef, taskID string) (*kagent.Task, error)
}

// ReserveReminder records a bounded send and returns its release operation.
type ReserveReminder func(context.Context, string) (func(context.Context) error, error)

// Job is one run.
type Job struct {
	RecordAttempt ReserveReminder
	Config        Config
	Tracker       Tracker
	Sessions      Sessions
	Tasks         Tasks
	// RunID names this run (the Kubernetes Job's name). The session's
	// request ID and the message ID derive from it.
	RunID string
	Poll  time.Duration
	Log   *slog.Logger
	Now   func() time.Time
}

// Run audits once. Nothing reaches INTSEC unless the whole run succeeds:
// then the job files the new findings and, last, the cursor comment.
func (j *Job) Run(ctx context.Context) error {
	timeout, err := j.Config.Validate()
	if err != nil {
		return fmt.Errorf("intsec-audit config: %w", err)
	}
	if j.Now == nil {
		j.Now = time.Now
	}
	if j.Poll <= 0 {
		j.Poll = time.Minute
	}
	deadline := j.Now().Add(timeout)
	me, err := j.Tracker.Me(ctx)
	if err != nil {
		return fmt.Errorf("itsaplan identity: %w", err)
	}
	project, err := j.Tracker.GetProject(ctx, j.Config.Project)
	if err != nil {
		return fmt.Errorf("read %s: %w", j.Config.Project, err)
	}
	if project.Project.Key != j.Config.Project {
		return fmt.Errorf("the key reads project %q, not %s", project.Project.Key, j.Config.Project)
	}
	column, label, err := j.target(project)
	if err != nil {
		return err
	}
	active, err := j.Tracker.ProjectIssues(ctx, j.Config.Project)
	if err != nil {
		return fmt.Errorf("read %s issues: %w", j.Config.Project, err)
	}
	archived, err := j.Tracker.ArchivedIssues(ctx, j.Config.Project)
	if err != nil {
		return fmt.Errorf("read archived %s issues: %w", j.Config.Project, err)
	}
	known := map[string]bool{}
	for _, issue := range append(active, archived...) {
		if fp, ok := FindingFingerprint(issue.Description); ok {
			known[fp] = true
		}
	}
	parent, err := j.parent(ctx, me, active, column)
	if err != nil {
		return err
	}
	cursor, err := j.cursor(ctx, me, parent)
	if err != nil {
		return err
	}
	subsystem := j.Config.Subsystem(cursor.Next)
	fps := make([]string, 0, len(known))
	for fp := range known {
		fps = append(fps, fp)
	}
	answer, failure, last := j.session(ctx, deadline, subsystem, cursor.Head, j.Config.Prompt(subsystem, cursor.Head, fps))
	var env *Envelope
	detail := ""
	if failure == "" {
		env, err = ParseResult(answer, subsystem, cursor.Head)
		if err != nil {
			j.Log.WarnContext(ctx, "intsec-audit result rejected", "error", err)
			failure = "the session's result did not pass the job's checks"
			// The transcript is out of the job's reach, so the comment
			// keeps the end of the answer for diagnosis.
			detail = AnswerDetail(answer)
		}
	}
	if failure != "" {
		// A fresh context: the run's may have ended, and this record matters.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		// The session's last events show how the turn ended: the job
		// cannot read the transcript itself.
		body := FailedComment(subsystem, failure) + detail + SessionDigest(last)
		if err := j.Tracker.Comment(cctx, parent, body); err != nil {
			j.Log.WarnContext(ctx, "intsec-audit failure comment", "error", err)
		}
		return errors.New("intsec-audit: " + failure)
	}
	var fresh []Record
	for _, r := range env.Records {
		if !known[r.Fingerprint] {
			known[r.Fingerprint] = true
			fresh = append(fresh, r)
		}
	}
	// Worst first, so a cut keeps the findings that matter most.
	rank := map[string]int{"critical": 0, "high": 1, "medium": 2, "low": 3}
	sort.SliceStable(fresh, func(a, b int) bool { return rank[fresh[a].Severity] < rank[fresh[b].Severity] })
	skipped := 0
	if len(fresh) > j.Config.MaxNewIssues {
		skipped = len(fresh) - j.Config.MaxNewIssues
		fresh = fresh[:j.Config.MaxNewIssues]
	}
	for _, r := range fresh {
		f := NewFinding(r)
		issue := itsaplan.NewIssue{
			Title: f.Title, Description: f.Description, Priority: f.Priority,
			ColumnID: column, ParentID: parent, LabelIDs: []int64{label},
		}
		if _, err := j.Tracker.CreateIssue(ctx, j.Config.Project, issue); err != nil {
			// The cursor stays: the next run audits the same range, and the
			// filed findings dedupe by fingerprint.
			return fmt.Errorf("file a finding: %w", err)
		}
	}
	next := Cursor{Head: env.Head, Next: (cursor.Next + 1) % len(j.Config.Rotation)}
	if err := j.Tracker.Comment(ctx, parent, CursorComment(next, subsystem, len(env.Records)+env.Dropped, len(fresh), skipped+env.Dropped, env.SkippedFiles, env.ToolchainProblems)); err != nil {
		return fmt.Errorf("record the cursor: %w", err)
	}
	if len(env.ToolchainProblems) > 0 {
		j.Log.WarnContext(ctx, "intsec-audit image is stale", "problems", env.ToolchainProblems)
	}
	j.Log.InfoContext(ctx, "intsec-audit run done", "subsystem", subsystem, "head", env.Head,
		"verified", len(env.Records)+env.Dropped, "filed", len(fresh), "skipped", skipped, "dropped", env.Dropped,
		"skippedFiles", env.SkippedFiles)
	return nil
}

// target is the project's first backlog column and the job's label.
func (j *Job) target(p *itsaplan.Project) (column, label int64, err error) {
	best := -1
	for _, c := range p.Columns {
		if c.StateType == "backlog" && (best < 0 || c.Position < best) {
			best, column = c.Position, c.ID
		}
	}
	for _, l := range p.Labels {
		if l.Name == j.Config.Label {
			label = l.ID
		}
	}
	switch {
	case column == 0:
		return 0, 0, fmt.Errorf("%s has no backlog column", j.Config.Project)
	case label == 0:
		return 0, 0, fmt.Errorf("%s has no %q label: run the itsaplan bootstrap", j.Config.Project, j.Config.Label)
	}
	return column, label, nil
}

// parent is the issue the job created to hold its runs, created on the
// first run. Another author's copy of the marker is ignored.
func (j *Job) parent(ctx context.Context, me string, issues []itsaplan.Issue, column int64) (int64, error) {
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
		if author == me {
			return id, nil
		}
	}
	created, err := j.Tracker.CreateIssue(ctx, j.Config.Project, itsaplan.NewIssue{
		Title: ParentTitle, Description: ParentDescription(), ColumnID: column,
	})
	if err != nil {
		return 0, fmt.Errorf("create the parent issue: %w", err)
	}
	return created.ID, nil
}

// cursor is the newest cursor comment the job itself wrote, or the zero
// cursor on the first run. The lookup pages through the comments and fails
// when they are too many to read, never falling back to the zero cursor.
func (j *Job) cursor(ctx context.Context, me string, parent int64) (Cursor, error) {
	var cur Cursor
	found, err := j.Tracker.FindComment(ctx, parent, func(c itsaplan.FeedItem) bool {
		if c.Kind != "comment" || c.IssueID != parent || c.ActorUserID != me {
			return false
		}
		parsed, ok := ParseCursor(c.Body)
		cur = parsed
		return ok
	})
	if err != nil {
		return Cursor{}, fmt.Errorf("read the cursor: %w", err)
	}
	if found == nil {
		return Cursor{}, nil
	}
	return cur, nil
}

// session runs the audit in a fresh kagent session and returns the final
// message or a fixed failure text, and the last task it read.
func (j *Job) session(ctx context.Context, deadline time.Time, subsystem, base, prompt string) (string, string, *kagent.Task) {
	return SessionRun{
		Sessions: j.Sessions, Tasks: j.Tasks, RecordAttempt: j.RecordAttempt,
		Agent:    kagent.AgentRef{Namespace: j.Config.AgentNamespace, Name: j.Config.AgentName},
		Followup: func(answer string) string { return auditFollowup(answer, subsystem, base) }, Kind: "audit", RunID: j.RunID, Deadline: deadline, Poll: j.Poll, Now: j.Now, Log: j.Log,
	}.RunTask(ctx, prompt)
}

// SessionRun sends a prompt and an optional format reminder to a fresh kagent session of one Agent, which
// the job deletes when the run ends. The daily INTSEC triage (HOME-86)
// uses it too.
type SessionRun struct {
	RecordAttempt ReserveReminder
	Sessions      Sessions
	Tasks         Tasks
	Agent         kagent.AgentRef
	// Kind names the job in IDs, logs and failure texts ("audit").
	Followup func(string) string // Returns a fixed format reminder or empty to finish.
	Kind     string
	RunID    string
	Deadline time.Time
	Poll     time.Duration
	Now      func() time.Time
	Log      *slog.Logger
}

// Run sends prompt and returns the final message, or a fixed failure text.
func (s SessionRun) Run(ctx context.Context, prompt string) (string, string) {
	answer, failure, _ := s.RunTask(ctx, prompt)
	return answer, failure
}

// sendWait caps how long RunTask resends a message that kagent did not
// accept, for example while a fresh session is not yet available.
const sendWait = 10 * time.Minute

// NotAccepted is true when failure is a RunTask failure text from before
// kagent accepted the message: the model never ran.
func NotAccepted(kind, failure string) bool {
	switch failure {
	case "kagent did not clear earlier sessions", "kagent did not create the session",
		"the session does not belong to the " + kind + " Agent",
		"kagent did not accept the " + kind + " message":
		return true
	}
	return false
}

// The CronJobs forbid overlap and use dedicated principals. ListSessions
// filters by caller and agent. Legacy sessions have UUIDs and no display name.
func (s SessionRun) clearEarlier(ctx context.Context, currentID string) error {
	token := ""
	for {
		page, next, err := s.Sessions.ListSessions(ctx, s.Agent, token)
		if err != nil {
			return err
		}
		for _, old := range page {
			if old == nil || old.ID == "" || old.ID == currentID || old.State == kagent.RuntimeDeleted || old.AgentNamespace != s.Agent.Namespace || old.AgentName != s.Agent.Name {
				continue
			}
			if err := s.forceDelete(ctx, old.ID); err != nil {
				return err
			}
		}
		if next == "" {
			return nil
		}
		token = next
	}
}

func (s SessionRun) forceDelete(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(ctx, kagent.DeleteSessionTimeout)
	defer cancel()
	for {
		_, err := s.Sessions.ForceDeleteSession(ctx, id)
		if err == nil || errors.Is(err, kagent.ErrSessionNotFound) {
			s.Log.InfoContext(ctx, "INTSEC session removed", "session", id)
			return nil
		}
		s.Log.WarnContext(ctx, "INTSEC force delete failed", "session", id, "error", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// RunTask is Run, and also returns the last task it read: nil when kagent
// gave none. A failure comment uses it to show the session's last events.
// A send that kagent did not accept (kagent.ErrNotAccepted) is sent again
// after Poll, for at most sendWait and never past Deadline.
func (s SessionRun) RunTask(ctx context.Context, prompt string) (string, string, *kagent.Task) {
	ref := s.Agent
	name := "intsec-" + s.Kind
	id := fmt.Sprintf("%s-%x", name, sha256.Sum256([]byte(s.RunID)))[:45]
	sess, err := s.Sessions.CreateSession(ctx, ref, id)
	if err != nil {
		s.Log.WarnContext(ctx, name+" create session", "error", err)
		// Creation can reserve a session before runtime provisioning fails.
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), kagent.DeleteSessionTimeout)
		defer cancel()
		if cleanupErr := s.clearEarlier(cleanupCtx, ""); cleanupErr != nil {
			s.Log.WarnContext(ctx, name+" cleanup after create failure", "error", cleanupErr)
		}
		return "", "kagent did not create the session", nil
	}
	if sess == nil || sess.ContextID == "" || sess.AgentNamespace != ref.Namespace || sess.AgentName != ref.Name {
		return "", "the session does not belong to the " + s.Kind + " Agent", nil
	}
	defer s.forceDelete(context.WithoutCancel(ctx), sess.ID)
	// Creation records the dispatch attempt even if clearing an old session fails.
	if err := s.clearEarlier(ctx, sess.ID); err != nil {
		s.Log.WarnContext(ctx, name+" cleanup", "error", err)
		return "", "kagent did not clear earlier sessions", nil
	}
	msg := kagent.Message{
		MessageID: id,
		ContextID: sess.ContextID,
		Parts:     []kagent.Part{{Text: prompt}},
		Metadata:  map[string]any{"factory.jomcgi.dev/" + name + "-run": s.RunID},
	}
	answer, failure, last := s.turn(ctx, msg, false)
	if failure != "" || s.Followup == nil {
		return answer, failure, last
	}
	reminder := s.Followup(answer)
	remaining := s.Deadline.Sub(s.Now())
	if reminder == "" || remaining <= s.Poll || ctx.Err() != nil {
		return answer, failure, last
	}
	retryCtx, cancel := context.WithTimeout(ctx, remaining)
	defer cancel()
	msg.MessageID += "-format"
	msg.Parts = []kagent.Part{{Text: reminder}}
	next, failure, task := s.turn(retryCtx, msg, true)
	if NotAccepted(s.Kind, failure) {
		// Diagnose the completed turn when the reminder could not be sent.
		return answer, "", last
	}
	return next, failure, task
}

func (s SessionRun) turn(ctx context.Context, msg kagent.Message, reminder bool) (string, string, *kagent.Task) {
	ref := s.Agent
	name := "intsec-" + s.Kind
	var err error
	sendBy := s.Now().Add(sendWait)
	if s.Deadline.Before(sendBy) {
		sendBy = s.Deadline
	}
	var task *kagent.Task
	for {
		if reminder {
			if s.RecordAttempt == nil {
				return "", "the reminder has no writer", nil
			}
			sendCtx, cancel := context.WithTimeout(ctx, kagent.CoderSendTimeout)
			release, claimErr := s.RecordAttempt(sendCtx, msg.MessageID)
			if claimErr != nil {
				cancel()
				s.Log.WarnContext(ctx, name+" record reminder attempt", "error", claimErr)
				return "", "the reminder attempt could not be recorded", nil
			}
			if sendCtx.Err() == nil {
				task, err = s.Tasks.Send(sendCtx, ref, msg)
			} else {
				err = sendCtx.Err()
			}
			cancel()
			if releaseErr := release(ctx); releaseErr != nil {
				s.Log.WarnContext(ctx, name+" release reminder attempt", "error", releaseErr)
				// Poll an accepted task even if its reservation remains held.
				if err == nil && task != nil && task.ID != "" {
					break
				}
				return "", "the reminder reservation could not be released", nil
			}
		} else {
			task, err = s.Tasks.Send(ctx, ref, msg)
		}
		if err == nil && task != nil && task.ID != "" {
			break
		}
		// kagent dispatched nothing, so the same message may be sent again.
		if !errors.Is(err, kagent.ErrNotAccepted) || !s.Now().Before(sendBy) {
			s.Log.WarnContext(ctx, name+" send", "error", err)
			return "", "kagent did not accept the " + s.Kind + " message", nil
		}
		s.Log.InfoContext(ctx, name+" send not accepted; retrying", "error", err)
		select {
		case <-ctx.Done():
			s.Log.WarnContext(ctx, name+" send", "error", ctx.Err())
			return "", "kagent did not accept the " + s.Kind + " message", nil
		case <-time.After(s.Poll):
		}
	}
	var last *kagent.Task
	for {
		if s.Now().After(s.Deadline) {
			if _, err := s.Tasks.CancelTask(ctx, ref, task.ID); err != nil {
				s.Log.WarnContext(ctx, name+" cancel", "error", err)
			}
			return "", "the run passed its timeout", last
		}
		select {
		case <-ctx.Done():
			return "", "the job stopped before the run ended", last
		case <-time.After(s.Poll):
		}
		t, err := s.Tasks.GetTask(ctx, ref, task.ID)
		if errors.Is(err, kagent.ErrTaskNotFound) {
			return "", "the " + s.Kind + " task is gone", last
		}
		if err != nil {
			s.Log.WarnContext(ctx, name+" read task", "error", err)
			continue
		}
		last = t
		switch state := t.Status.State; {
		case state == kagent.StateCompleted || state == kagent.StateInputRequired:
			// A finished turn, as the planner reads it (dispatch/planner_runs.go).
			return Answer(t), "", t
		case kagent.Quiescent(state):
			return "", "the " + s.Kind + " task ended as " + strings.ToLower(strings.TrimPrefix(state, "TASK_STATE_")), t
		}
	}
}

// Answer is the task's final message: the status message, else the last
// agent message, else the last text run of the artifacts. kagent's Claude
// harness ends a turn with no status message and keeps the model's text
// only in artifacts, one per run of text between tool calls, so its final
// message is the last text artifact (HOME-235).
func Answer(t *kagent.Task) string {
	text := func(m *kagent.Message) string {
		var parts []string
		for _, p := range m.Parts {
			if p.Text != "" {
				parts = append(parts, p.Text)
			}
		}
		return strings.Join(parts, "\n")
	}
	if t.Status.Message != nil {
		if s := text(t.Status.Message); s != "" {
			return s
		}
	}
	for i := len(t.History) - 1; i >= 0; i-- {
		if m := t.History[i]; m != nil && m.Role != "ROLE_USER" {
			if s := text(m); s != "" {
				return s
			}
		}
	}
	for i := len(t.Artifacts) - 1; i >= 0; i-- {
		if s := artifactText(t.Artifacts[i]); strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// artifactText is the text of an artifact that holds no tool activity: its
// text parts, less thought parts, are the deltas of one run of model text.
func artifactText(a *kagent.Artifact) string {
	if a == nil {
		return ""
	}
	var b strings.Builder
	for _, p := range a.Parts {
		if toolPart(p) != "" {
			return ""
		}
		// A thought part summarizes the model's reasoning, not its answer.
		if thought, _ := p.Metadata[thoughtKey].(bool); thought {
			continue
		}
		b.WriteString(p.Text)
	}
	return b.String()
}

// thoughtKey marks a text part that summarizes the model's reasoning
// (kagent go/api/a2a/metadata.go, ThoughtMetadataKey).
const thoughtKey = "kagent.dev/a2a/thought"

// toolPart is the part's tool activity kind, or "" for other parts.
func toolPart(p kagent.Part) string {
	switch kind, _ := p.Metadata[kagent.PartTypeKey].(string); kind {
	case kagent.PartToolCall, kagent.PartToolResponse:
		return kind
	}
	return ""
}
