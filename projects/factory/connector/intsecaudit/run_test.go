package intsecaudit

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
)

const me = "intsec-user"

type fakeTracker struct {
	issues   []itsaplan.Issue
	archived []itsaplan.Issue
	authors  map[int64]string
	comments map[int64][]itsaplan.FeedItem
	created  []itsaplan.NewIssue
	posted   []string
	failOn   int
	tooMany  bool
}

func (f *fakeTracker) Me(context.Context) (string, error) { return me, nil }

func (f *fakeTracker) GetProject(context.Context, string) (*itsaplan.Project, error) {
	p := &itsaplan.Project{}
	p.Project.Key = "INTSEC"
	p.Columns = []itsaplan.Column{{ID: 32, StateType: "unstarted", Position: 1}, {ID: 31, StateType: "backlog"}}
	p.Labels = []itsaplan.ProjectLabel{{ID: 5, Name: "semgrep"}, {ID: 6, Name: "intsec"}}
	return p, nil
}

func (f *fakeTracker) ProjectIssues(context.Context, string) ([]itsaplan.Issue, error) {
	return f.issues, nil
}

func (f *fakeTracker) ArchivedIssues(context.Context, string) ([]itsaplan.Issue, error) {
	return f.archived, nil
}

func (f *fakeTracker) IssueAuthor(_ context.Context, id int64) (string, error) {
	return f.authors[id], nil
}

func (f *fakeTracker) FindComment(_ context.Context, id int64, matches func(itsaplan.FeedItem) bool) (*itsaplan.FeedItem, error) {
	if f.tooMany {
		return nil, errors.New("itsaplan: comment lookup exceeded feed bound")
	}
	for _, c := range f.comments[id] {
		if matches(c) {
			return &c, nil
		}
	}
	return nil, nil
}

func (f *fakeTracker) CreateIssue(_ context.Context, project string, in itsaplan.NewIssue) (*itsaplan.Issue, error) {
	if project != "INTSEC" {
		return nil, errors.New("wrong project " + project)
	}
	if f.failOn > 0 && len(f.created)+1 == f.failOn {
		return nil, errors.New("itsaplan down")
	}
	f.created = append(f.created, in)
	id := int64(100 + len(f.created))
	f.issues = append(f.issues, itsaplan.Issue{ID: id, Description: in.Description})
	f.authors[id] = me
	return &itsaplan.Issue{ID: id, Identifier: "INTSEC-1"}, nil
}

func (f *fakeTracker) Comment(_ context.Context, id int64, body string) error {
	f.posted = append(f.posted, body)
	f.comments[id] = append([]itsaplan.FeedItem{{Kind: "comment", IssueID: id, ActorUserID: me, Body: body}}, f.comments[id]...)
	return nil
}

type fakeKagent struct {
	refuseReminder int
	secondAnswer   string
	answer         string
	// artifacts, when set, replace the status message: the shape of a
	// Claude harness task.
	artifacts     []*kagent.Artifact
	state         string
	prompt        string
	sessions      []string
	deleted       []string
	listErr       error
	earlier       []*kagent.Session
	deletedAtSend []string
	// refuse is how many sends kagent does not accept; -1 is every send.
	refuse int
	// sendErr, when set, replaces kagent.ErrPlacementWait for a refusal.
	sendErr error
	sends   []kagent.Message
}

func (k *fakeKagent) CreateSession(_ context.Context, agent kagent.AgentRef, id string) (*kagent.Session, error) {
	k.sessions = append(k.sessions, id)
	return &kagent.Session{ID: "s1", ContextID: "s1", AgentNamespace: agent.Namespace, AgentName: agent.Name}, nil
}

func (k *fakeKagent) ListSessions(context.Context, kagent.AgentRef, string) ([]*kagent.Session, string, error) {
	return append(k.earlier, &kagent.Session{ID: "s1", AgentName: "intsec-triage", AgentNamespace: "factory-intsec"}), "", k.listErr
}

func (k *fakeKagent) ForceDeleteSession(_ context.Context, id string) (*kagent.Session, error) {
	k.deleted = append(k.deleted, id)
	return nil, nil
}

func (k *fakeKagent) Send(_ context.Context, _ kagent.AgentRef, msg kagent.Message) (*kagent.Task, error) {
	k.deletedAtSend = append([]string(nil), k.deleted...)
	k.sends = append(k.sends, msg)
	if len(k.sends) == 2 && k.refuseReminder != 0 {
		k.refuse = k.refuseReminder
	}
	if k.refuse != 0 {
		if k.refuse > 0 {
			k.refuse--
		}
		if k.sendErr != nil {
			return nil, k.sendErr
		}
		return nil, fmt.Errorf("%w: retry after the session becomes available", kagent.ErrPlacementWait)
	}
	if len(k.sends) >= 2 && k.secondAnswer != "" {
		k.answer = k.secondAnswer
	}
	k.prompt = msg.Parts[0].Text
	return &kagent.Task{ID: "t1", ContextID: msg.ContextID}, nil
}

func (k *fakeKagent) GetTask(context.Context, kagent.AgentRef, string) (*kagent.Task, error) {
	state := k.state
	if state == "" {
		state = kagent.StateCompleted
	}
	if k.artifacts != nil {
		return &kagent.Task{
			ID: "t1", Status: kagent.TaskStatus{State: state}, Artifacts: k.artifacts,
			History: []*kagent.Message{{Role: "ROLE_USER", Parts: []kagent.Part{{Text: k.prompt}}}},
		}, nil
	}
	return &kagent.Task{ID: "t1", Status: kagent.TaskStatus{State: state, Message: &kagent.Message{
		Role: "ROLE_AGENT", Parts: []kagent.Part{{Text: k.answer}},
	}}}, nil
}

func (k *fakeKagent) CancelTask(context.Context, kagent.AgentRef, string) (*kagent.Task, error) {
	return nil, nil
}

func job(t *testing.T, tr *fakeTracker, k *fakeKagent) *Job {
	t.Helper()
	return &Job{
		RecordAttempt: func(context.Context, string) (func(context.Context) error, error) {
			return func(context.Context) error { return nil }, nil
		},
		Config: testConfig(), Tracker: tr, Sessions: k, Tasks: k, RunID: "intsec-audit-1",
		Poll: time.Millisecond, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func TestFirstRunCreatesTheParentFilesNewFindingsAndRecordsTheCursor(t *testing.T) {
	tr := &fakeTracker{authors: map[int64]string{1: "joe"}, comments: map[int64][]itsaplan.FeedItem{}}
	// A copy of the parent marker by someone else is not the job's parent.
	tr.issues = []itsaplan.Issue{{ID: 1, Description: ParentMarker + "\nforged"}}
	// An archived finding still dedupes.
	tr.archived = []itsaplan.Issue{{ID: 2, Description: findingMarker + `"intsec:old.go:authz"` + "\n"}}
	k := &fakeKagent{}
	k.answer = resultLine(t,
		record("intsec:old.go:authz", "high"),
		record("intsec:low.go:authz", "low"),
		record("intsec:crit.go:authz", "critical"),
		record("intsec:high.go:authz", "high"),
	)
	if err := job(t, tr, k).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(k.prompt, "projects/factory/broker - ") || !strings.Contains(k.prompt, "intsec:old.go:authz\n") {
		t.Errorf("prompt:\n%s", k.prompt)
	}
	// The parent first, then the two worst new findings (maxNewIssues 2).
	if len(tr.created) != 3 || tr.created[0].Title != ParentTitle {
		t.Fatalf("created %+v", tr.created)
	}
	parent := int64(101)
	for i, want := range []string{"intsec:crit.go:authz", "intsec:high.go:authz"} {
		in := tr.created[i+1]
		if fp, _ := FindingFingerprint(in.Description); fp != want {
			t.Errorf("finding %d is %q, want %q", i, fp, want)
		}
		if in.ParentID != parent || in.ColumnID != 31 || len(in.LabelIDs) != 1 || in.LabelIDs[0] != 6 {
			t.Errorf("finding %d placed as %+v", i, in)
		}
	}
	cur, ok := ParseCursor(tr.posted[len(tr.posted)-1])
	if !ok || cur.Head != head || cur.Next != 1 {
		t.Fatalf("cursor %+v from %q", cur, tr.posted)
	}
	if !strings.Contains(tr.posted[0], "4 verified, 2 new, 1 not filed") {
		t.Errorf("run comment %q", tr.posted[0])
	}
	if len(k.deleted) != 1 {
		t.Errorf("session not deleted: %v", k.deleted)
	}
}

func TestNextRunStartsFromTheCursorAndRotates(t *testing.T) {
	tr := &fakeTracker{
		authors: map[int64]string{7: me},
		issues:  []itsaplan.Issue{{ID: 7, Description: ParentDescription()}},
		comments: map[int64][]itsaplan.FeedItem{7: {
			// Newest first. Another user's cursor is ignored.
			{Kind: "comment", IssueID: 7, ActorUserID: "joe", Body: CursorComment(Cursor{Head: head, Next: 0}, "x", 0, 0, 0, 0, nil)},
			{Kind: "comment", IssueID: 7, ActorUserID: me, Body: FailedComment("x", "y")},
			{Kind: "comment", IssueID: 7, ActorUserID: me, Body: CursorComment(Cursor{Head: base, Next: 1}, "x", 0, 0, 0, 0, nil)},
		}},
	}
	k := &fakeKagent{}
	k.answer = withCheck(fmt.Sprintf(`{"version":1,"base":%q,"head":%q,"dropped":0,"subsystem":"projects/factory/connector","toolchain_ok":true,"toolchain_problems":[],"records":[]}`, base, head))
	if err := job(t, tr, k).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(k.prompt, "projects/factory/connector "+base+" ") {
		t.Errorf("prompt:\n%s", k.prompt)
	}
	if len(tr.created) != 0 {
		t.Errorf("created %+v", tr.created)
	}
	cur, _ := ParseCursor(tr.posted[0])
	if cur.Head != head || cur.Next != 0 {
		t.Errorf("cursor %+v", cur)
	}
}

func TestAFailedRunFilesNothingAndKeepsTheCursor(t *testing.T) {
	for name, k := range map[string]*fakeKagent{
		"failed answer": {answer: "INTSEC-FAILED"},
		"garbled":       {answer: "INTSEC-RESULT {"},
		"task failed":   {state: kagent.StateFailed},
	} {
		tr := &fakeTracker{
			authors:  map[int64]string{7: me},
			issues:   []itsaplan.Issue{{ID: 7, Description: ParentDescription()}},
			comments: map[int64][]itsaplan.FeedItem{},
		}
		if err := job(t, tr, k).Run(context.Background()); err == nil {
			t.Errorf("%s: run succeeded", name)
		}
		if len(tr.created) != 0 || len(tr.posted) != 1 || !strings.HasPrefix(tr.posted[0], failedMarker) {
			t.Errorf("%s: created %+v, posted %q", name, tr.created, tr.posted)
		}
	}
}

func TestAFailedRunQuotesTheEndOfTheAnswer(t *testing.T) {
	tr := &fakeTracker{
		authors:  map[int64]string{7: me},
		issues:   []itsaplan.Issue{{ID: 7, Description: ParentDescription()}},
		comments: map[int64][]itsaplan.FeedItem{},
	}
	k := &fakeKagent{answer: "INTSEC-REASON audit.sh: the harness exited 1: find agent exited rc=1 ping @joe\nINTSEC-EXIT 1"}
	if err := job(t, tr, k).Run(context.Background()); err == nil {
		t.Fatal("run succeeded")
	}
	if len(tr.posted) != 1 {
		t.Fatalf("posted %q", tr.posted)
	}
	body := tr.posted[0]
	for _, want := range []string{
		failedMarker + "\n",
		"did not pass the job's checks",
		"exited with status 1.",
		"\n    INTSEC-REASON audit.sh: the harness exited 1: find agent exited rc=1 ping (at)joe\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("comment lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "@") {
		t.Errorf("comment holds a mention:\n%s", body)
	}
}

func TestAFailedCreateKeepsTheCursor(t *testing.T) {
	tr := &fakeTracker{
		authors:  map[int64]string{7: me},
		issues:   []itsaplan.Issue{{ID: 7, Description: ParentDescription()}},
		comments: map[int64][]itsaplan.FeedItem{},
		failOn:   2,
	}
	k := &fakeKagent{answer: resultLine(t, record("intsec:a.go:authz", "high"), record("intsec:b.go:authz", "high"))}
	if err := job(t, tr, k).Run(context.Background()); err == nil {
		t.Fatal("run succeeded")
	}
	if len(tr.created) != 1 || len(tr.posted) != 0 {
		t.Errorf("created %d, posted %q", len(tr.created), tr.posted)
	}
}

func TestACursorHiddenPastTheBoundFailsClosed(t *testing.T) {
	tr := &fakeTracker{
		authors:  map[int64]string{7: me},
		issues:   []itsaplan.Issue{{ID: 7, Description: ParentDescription()}},
		comments: map[int64][]itsaplan.FeedItem{},
		tooMany:  true,
	}
	k := &fakeKagent{}
	err := job(t, tr, k).Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "read the cursor") {
		t.Fatalf("run: %v", err)
	}
	if k.prompt != "" || len(tr.posted) != 0 {
		t.Errorf("the run started: prompt %q, posted %q", k.prompt, tr.posted)
	}
}

func TestTheFailureCommentOutlivesACancelledRun(t *testing.T) {
	tr := &fakeTracker{
		authors:  map[int64]string{7: me},
		issues:   []itsaplan.Issue{{ID: 7, Description: ParentDescription()}},
		comments: map[int64][]itsaplan.FeedItem{},
	}
	ctx, cancel := context.WithCancel(context.Background())
	k := &fakeKagent{answer: "INTSEC-FAILED"}
	j := job(t, tr, k)
	j.Tracker = cancelOnSend{tr, cancel}
	if err := j.Run(ctx); err == nil {
		t.Fatal("run succeeded")
	}
	if len(tr.posted) != 1 || !strings.HasPrefix(tr.posted[0], failedMarker) {
		t.Errorf("posted %q", tr.posted)
	}
}

// cancelOnSend cancels the run's context before the failure comment, as a
// stopped pod does, and refuses a comment on a cancelled context.
type cancelOnSend struct {
	*fakeTracker
	cancel context.CancelFunc
}

func (c cancelOnSend) FindComment(ctx context.Context, id int64, m func(itsaplan.FeedItem) bool) (*itsaplan.FeedItem, error) {
	defer c.cancel()
	return c.fakeTracker.FindComment(ctx, id, m)
}

func (c cancelOnSend) Comment(ctx context.Context, id int64, body string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.fakeTracker.Comment(ctx, id, body)
}

// claudeTask is a Claude harness task's artifacts: a text run, the Bash
// call and its result, then the final text run in two deltas.
func claudeTask(final, output string) []*kagent.Artifact {
	call := kagent.Part{
		Data:     map[string]any{"id": "b1", "name": "Bash", "args": map[string]any{"command": "set -uo pipefail\nbash audit.sh"}},
		Metadata: map[string]any{kagent.PartTypeKey: kagent.PartToolCall},
	}
	result := kagent.Part{
		Data:     map[string]any{"id": "b1", "name": "Bash", "response": map[string]any{"result": output}},
		Metadata: map[string]any{kagent.PartTypeKey: kagent.PartToolResponse},
	}
	half := len(final) / 2
	return []*kagent.Artifact{
		{ArtifactID: "a1", Parts: []kagent.Part{{Text: "I will run the command."}}},
		{ArtifactID: "a2", Parts: []kagent.Part{call}},
		{ArtifactID: "a3", Parts: []kagent.Part{result}},
		{ArtifactID: "a4", Parts: []kagent.Part{{Text: final[:half]}, {Text: final[half:]}}},
	}
}

func TestAClaudeTaskAnswersWithItsLastTextRun(t *testing.T) {
	tr := &fakeTracker{
		authors:  map[int64]string{7: me},
		issues:   []itsaplan.Issue{{ID: 7, Description: ParentDescription()}},
		comments: map[int64][]itsaplan.FeedItem{},
	}
	lines := resultLine(t, record("intsec:a.go:authz", "high"))
	k := &fakeKagent{artifacts: claudeTask(lines, lines)}
	if err := job(t, tr, k).Run(context.Background()); err != nil {
		t.Fatalf("run: %v (posted %q)", err, tr.posted)
	}
	if len(tr.created) != 1 || len(tr.posted) != 1 || !strings.HasPrefix(tr.posted[0], cursorMarker) {
		t.Errorf("created %+v, posted %q", tr.created, tr.posted)
	}
}

func TestAnswerSkipsToolArtifacts(t *testing.T) {
	task := &kagent.Task{Artifacts: claudeTask("INTSEC-EXIT 0", "out")}
	task.Artifacts = append(task.Artifacts, task.Artifacts[1], nil)
	if got := Answer(task); got != "INTSEC-EXIT 0" {
		t.Errorf("Answer = %q", got)
	}
	if got := Answer(&kagent.Task{}); got != "" {
		t.Errorf("empty task Answer = %q", got)
	}
}

func TestARejectedRunShowsTheSessionsLastEvents(t *testing.T) {
	tr := &fakeTracker{
		authors:  map[int64]string{7: me},
		issues:   []itsaplan.Issue{{ID: 7, Description: ParentDescription()}},
		comments: map[int64][]itsaplan.FeedItem{},
	}
	k := &fakeKagent{artifacts: claudeTask("The command timed out.", "Command timed out after 10m 0s")}
	if err := job(t, tr, k).Run(context.Background()); err == nil {
		t.Fatal("run succeeded")
	}
	if len(tr.posted) != 1 {
		t.Fatalf("posted %q", tr.posted)
	}
	body := tr.posted[0]
	if len(k.sends) != 2 || !strings.Contains(body, "the session's result did not pass the job's checks.") {
		t.Fatalf("sends %d: %s", len(k.sends), body)
	}
	for _, want := range []string{
		"\n    The command timed out.\n",
		"last 4 of 4 events",
		"    state: completed\n",
		"    2. tool call Bash: set -uo pipefail | bash audit.sh\n",
		"    3. tool result Bash: Command timed out after 10m 0s\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("comment lacks %q:\n%s", want, body)
		}
	}
}

func TestAFailedTaskShowsItsStatusMessage(t *testing.T) {
	tr := &fakeTracker{
		authors:  map[int64]string{7: me},
		issues:   []itsaplan.Issue{{ID: 7, Description: ParentDescription()}},
		comments: map[int64][]itsaplan.FeedItem{},
	}
	k := &fakeKagent{state: kagent.StateFailed, answer: "Claude execution failed"}
	if err := job(t, tr, k).Run(context.Background()); err == nil {
		t.Fatal("run succeeded")
	}
	if len(tr.posted) != 1 || !strings.Contains(tr.posted[0], "    status message: Claude execution failed\n") ||
		!strings.Contains(tr.posted[0], "    state: failed\n") {
		t.Errorf("posted %q", tr.posted)
	}
}

// stepClock advances one minute on each read.
func stepClock() func() time.Time {
	now := time.Date(2026, 12, 3, 22, 5, 0, 0, time.UTC)
	return func() time.Time {
		now = now.Add(time.Minute)
		return now
	}
}

func sessionRun(k *fakeKagent, now func() time.Time) SessionRun {
	return SessionRun{
		RecordAttempt: func(context.Context, string) (func(context.Context) error, error) {
			return func(context.Context) error { return nil }, nil
		},
		Sessions: k, Tasks: k, Agent: kagent.AgentRef{Namespace: "factory-intsec", Name: "intsec-triage"},
		Kind: "triage", RunID: "r1", Deadline: now().Add(2 * time.Hour), Poll: time.Millisecond, Now: now,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func TestANotAcceptedSendIsSentAgain(t *testing.T) {
	k := &fakeKagent{answer: "done", refuse: 3}
	answer, failure := sessionRun(k, stepClock()).Run(context.Background(), "p")
	if failure != "" || answer != "done" || len(k.sends) != 4 {
		t.Fatalf("answer %q failure %q sends %d", answer, failure, len(k.sends))
	}
	for _, m := range k.sends[1:] {
		if m.MessageID != k.sends[0].MessageID || m.ContextID != k.sends[0].ContextID {
			t.Fatalf("resend changed the message: %+v", m)
		}
	}
}

func TestASendThatIsNeverAcceptedGivesUp(t *testing.T) {
	k := &fakeKagent{refuse: -1}
	_, failure := sessionRun(k, stepClock()).Run(context.Background(), "p")
	if failure != "kagent did not accept the triage message" || !NotAccepted("triage", failure) {
		t.Fatalf("failure %q", failure)
	}
	// One minute per clock read: the retries stop at sendWait.
	if n := len(k.sends); n < 2 || n > int(sendWait/time.Minute) {
		t.Fatalf("sends %d", n)
	}
	if len(k.deleted) != 1 {
		t.Fatalf("deleted %v", k.deleted)
	}
}

func TestOtherSendErrorsAreNotRetried(t *testing.T) {
	k := &fakeKagent{refuse: -1, sendErr: kagent.ErrRejected}
	_, failure := sessionRun(k, stepClock()).Run(context.Background(), "p")
	if failure != "kagent did not accept the triage message" || len(k.sends) != 1 {
		t.Fatalf("failure %q sends %d", failure, len(k.sends))
	}
}

func TestNotAcceptedNamesOnlyFailuresBeforeTheModelRan(t *testing.T) {
	for failure, want := range map[string]bool{
		"kagent did not create the session":               true,
		"the session does not belong to the triage Agent": true,
		"kagent did not accept the triage message":        true,
		"kagent did not accept the audit message":         false,
		"the run passed its timeout":                      false,
		"the job stopped before the run ended":            false,
	} {
		if NotAccepted("triage", failure) != want {
			t.Errorf("%q: want %v", failure, want)
		}
	}
}

func TestFailedTurnCleansSessions(t *testing.T) {
	k := &fakeKagent{state: kagent.StateFailed, earlier: []*kagent.Session{{ID: "previous", AgentName: "intsec-triage", AgentNamespace: "factory-intsec"}}}
	_, failure := sessionRun(k, stepClock()).Run(context.Background(), "prompt")
	if failure != "the triage task ended as failed" || strings.Join(k.deletedAtSend, ",") != "previous" || strings.Join(k.deleted, ",") != "previous,s1" {
		t.Fatalf("failure %q, force deletes at send %v, final %v", failure, k.deletedAtSend, k.deleted)
	}
}

func TestCleanupFailureRecordsAttempt(t *testing.T) {
	k := &fakeKagent{listErr: fmt.Errorf("list unavailable")}
	_, failure := sessionRun(k, stepClock()).Run(context.Background(), "prompt")
	if failure != "kagent did not clear earlier sessions" || len(k.sessions) != 1 || len(k.sends) != 0 || strings.Join(k.deleted, ",") != "s1" {
		t.Fatalf("failure %q, sessions %v, sends %d, deletes %v", failure, k.sessions, len(k.sends), k.deleted)
	}
}

func TestFormatReminderRecordsSecondAnswer(t *testing.T) {
	valid := resultLine(t, record("intsec:a.go:authz", "high"))
	result, check, _ := strings.Cut(valid, "\n")
	for _, first := range []string{"missing both", check, result} {
		tr := &fakeTracker{authors: map[int64]string{7: me}, issues: []itsaplan.Issue{{ID: 7, Description: ParentDescription()}}, comments: map[int64][]itsaplan.FeedItem{}}
		k := &fakeKagent{answer: first, secondAnswer: valid}
		if err := job(t, tr, k).Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(k.sends) != 2 || k.sends[0].MessageID == k.sends[1].MessageID || k.sends[0].ContextID != k.sends[1].ContextID || k.prompt != auditFollowup("", "", "") || len(tr.created) != 1 || len(tr.posted) != 1 || !strings.HasPrefix(tr.posted[0], cursorMarker) {
			t.Fatalf("unexpected sends or result: %v %v", k.sends, tr.posted)
		}
	}
}

func TestFormatReminderDeadline(t *testing.T) {
	now := stepClock()
	k := &fakeKagent{answer: "missing"}
	run := sessionRun(k, now)
	run.Followup = func(answer string) string { return auditFollowup(answer, "", "") }
	run.Deadline = now().Add(3 * time.Minute)
	answer, failure := run.Run(context.Background(), "prompt")
	if len(k.sends) != 1 || answer != "missing" || failure != "" {
		t.Fatalf("sends %d, answer %q, failure %q", len(k.sends), answer, failure)
	}
}

func TestReminderDispatchRefusal(t *testing.T) {
	for _, refusals := range []int{1, -1} {
		k := &fakeKagent{answer: "first", secondAnswer: "second", refuseReminder: refusals}
		run := sessionRun(k, stepClock())
		run.Followup = func(answer string) string { return auditFollowup(answer, "", "") }
		answer, failure, last := run.RunTask(context.Background(), "prompt")
		want := "second"
		if refusals == -1 {
			want = "first"
		}
		if failure != "" || answer != want || last == nil || Answer(last) != want || len(k.sends) < 3 {
			t.Fatalf("refusals %d: answer %q failure %q task %v sends %d", refusals, answer, failure, last, len(k.sends))
		}
		for _, msg := range k.sends[2:] {
			if msg.MessageID != k.sends[1].MessageID || msg.ContextID != k.sends[1].ContextID {
				t.Fatal("reminder resend changed identity")
			}
		}
	}
}

func TestAuditSkipsReminderForTerminalOrDuplicateOutput(t *testing.T) {
	valid := resultLine(t, record("intsec:a.go:authz", "high"))
	result, _, _ := strings.Cut(valid, "\n")
	checked := func(suffix string) string {
		payload := strings.TrimPrefix(result, resultPrefix) + suffix
		return fmt.Sprintf("%s%s\n%ssha256=%x bytes=%d", resultPrefix, payload, checkPrefix, sha256.Sum256([]byte(payload)), len(payload))
	}
	for _, answer := range []string{
		failedAnswer,
		"INTSEC-EXIT 1",
		"INTSEC-RESULT {",
		"INTSEC-RESULT {}",
		checked("]"),
		checked("}"),
		result + "]",
		result + "}",
		valid + "\nINTSEC-CHECK",
		"INTSEC-RESULT\n" + valid,
		"INTSEC-CHECK incomplete",
		"INTSEC-CHECK",
		"INTSEC-RESULT",
		"INTSEC-RESULT a\nINTSEC-RESULT b",
		"INTSEC-CHECK a\nINTSEC-CHECK b",
		"INTSEC-RESULT a\nINTSEC-CHECK invalid",
	} {
		tr := &fakeTracker{authors: map[int64]string{7: me}, issues: []itsaplan.Issue{{ID: 7, Description: ParentDescription()}}, comments: map[int64][]itsaplan.FeedItem{}}
		k := &fakeKagent{answer: answer, secondAnswer: valid}
		if err := job(t, tr, k).Run(context.Background()); err == nil || len(k.sends) != 1 || len(tr.created) != 0 {
			t.Errorf("input %q: error %v, sends %d, issues %d", answer, err, len(k.sends), len(tr.created))
		}
	}
}

func TestReasonWithoutExitKeepsOriginalFailure(t *testing.T) {
	const reason = "INTSEC-REASON git clone failed"
	tr := &fakeTracker{authors: map[int64]string{7: me}, issues: []itsaplan.Issue{{ID: 7, Description: ParentDescription()}}, comments: map[int64][]itsaplan.FeedItem{}}
	k := &fakeKagent{answer: "command output\n" + reason, secondAnswer: resultLine(t, record("intsec:a.go:authz", "high"))}
	err := job(t, tr, k).Run(context.Background())
	if err == nil || len(k.sends) != 1 || len(tr.created) != 0 || len(tr.posted) != 1 || !strings.Contains(tr.posted[0], reason) {
		t.Fatalf("err %v, sends %d, issues %d, comments %v", err, len(k.sends), len(tr.created), tr.posted)
	}
}

func TestInvalidReminderKeepsFailureText(t *testing.T) {
	for _, marker := range []string{"INTSEC-RESULT", "INTSEC-CHECK"} {
		tr := &fakeTracker{authors: map[int64]string{7: me}, issues: []itsaplan.Issue{{ID: 7, Description: ParentDescription()}}, comments: map[int64][]itsaplan.FeedItem{}}
		k := &fakeKagent{answer: "missing output", secondAnswer: marker}
		err := job(t, tr, k).Run(context.Background())
		if err == nil || err.Error() != "intsec-audit: the session's result did not pass the job's checks" || len(k.sends) != 2 || len(tr.created) != 0 || len(tr.posted) != 1 || !strings.Contains(tr.posted[0], "the session's result did not pass the job's checks.") {
			t.Fatalf("marker %q: error %v, sends %d, issues %d, comments %q", marker, err, len(k.sends), len(tr.created), tr.posted)
		}
	}
}

func TestReminderRechecksWriterOnResend(t *testing.T) {
	k := &fakeKagent{answer: "missing", refuseReminder: 1}
	run := sessionRun(k, stepClock())
	run.Followup = func(string) string { return "reminder" }
	var ids []string
	run.RecordAttempt = func(_ context.Context, id string) (func(context.Context) error, error) {
		if len(k.sends) != len(ids)+1 {
			t.Fatal("attempt recorded out of order")
		}
		ids = append(ids, id)
		if len(ids) == 2 {
			return nil, errors.New("stale writer")
		}
		return func(context.Context) error { return nil }, nil
	}
	_, failure := run.Run(context.Background(), "prompt")
	if failure == "" || len(k.sends) != 2 || len(ids) != 2 || ids[0] != k.sends[1].MessageID || ids[0] != ids[1] {
		t.Fatalf("failure %q sends %d attempts %v", failure, len(k.sends), ids)
	}
}
