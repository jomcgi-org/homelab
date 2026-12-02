package intsecaudit

import (
	"context"
	"errors"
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

func (f *fakeTracker) RecentComments(_ context.Context, id int64) ([]itsaplan.FeedItem, error) {
	return f.comments[id], nil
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
	answer   string
	state    string
	prompt   string
	sessions []string
	deleted  []string
}

func (k *fakeKagent) CreateSession(_ context.Context, agent kagent.AgentRef, id string) (*kagent.Session, error) {
	k.sessions = append(k.sessions, id)
	return &kagent.Session{ID: "s1", ContextID: "s1", AgentNamespace: agent.Namespace, AgentName: agent.Name}, nil
}

func (k *fakeKagent) DeleteSession(_ context.Context, id string) (*kagent.Session, error) {
	k.deleted = append(k.deleted, id)
	return nil, nil
}

func (k *fakeKagent) Send(_ context.Context, _ kagent.AgentRef, msg kagent.Message) (*kagent.Task, error) {
	k.prompt = msg.Parts[0].Text
	return &kagent.Task{ID: "t1", ContextID: msg.ContextID}, nil
}

func (k *fakeKagent) GetTask(context.Context, kagent.AgentRef, string) (*kagent.Task, error) {
	state := k.state
	if state == "" {
		state = kagent.StateCompleted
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
			{Kind: "comment", IssueID: 7, ActorUserID: "joe", Body: CursorComment(Cursor{Head: head, Next: 0}, "x", 0, 0, 0)},
			{Kind: "comment", IssueID: 7, ActorUserID: me, Body: FailedComment("x", "y")},
			{Kind: "comment", IssueID: 7, ActorUserID: me, Body: CursorComment(Cursor{Head: base, Next: 1}, "x", 0, 0, 0)},
		}},
	}
	k := &fakeKagent{}
	line := resultLine(t)
	k.answer = strings.Replace(line, `"subsystem":"projects/factory/broker"`, `"subsystem":"projects/factory/connector"`, 1)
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
