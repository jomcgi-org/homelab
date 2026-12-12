package intsectriage

import (
	"context"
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

const (
	me       = "intsec-user"
	syncUser = "sync-user"
	joeUser  = "joe-user"
)

func testConfig() Config {
	return Config{
		AgentNamespace: "factory-intsec", AgentName: "intsec-triage",
		AgentKey: "homelab-intsec", FixAgentKey: "homelab-intsec-fix",
		Project: "INTSEC", FixProject: "HOME",
		SyncAgent: "intsec-sync", SyncLabel: "semgrep", DismissLabel: "needs-dismissal",
		Assignee: "joe", Repository: "https://github.com/jomcgi-org/homelab", Branch: "main",
		RunTimeout: "1h", MaxIssues: 20,
	}
}

type fakeTracker struct {
	issues   []itsaplan.Issue
	authors  map[int64]string
	comments map[int64][]itsaplan.FeedItem
	created  []itsaplan.NewIssue
	labelled []int64
	down     bool
	// failRecords fails this many record comments.
	failRecords int
	// clock stamps each new comment's createdAt.
	clock *time.Time
}

func (f *fakeTracker) Me(context.Context) (string, error) {
	if f.down {
		return "", errors.New("itsaplan unavailable")
	}
	return me, nil
}

func (f *fakeTracker) GetProject(context.Context, string) (*itsaplan.Project, error) {
	p := &itsaplan.Project{}
	p.Project.Key = "INTSEC"
	p.Columns = []itsaplan.Column{{ID: 31, StateType: "backlog"}, {ID: 33, StateType: "completed"}}
	p.Labels = []itsaplan.ProjectLabel{{ID: 5, Name: "semgrep"}, {ID: 7, Name: "needs-dismissal"}}
	p.Assignees = []itsaplan.Assignee{{UserID: "joe-as-agent", Username: "intsec-sync", Kind: "member"}, {UserID: syncUser, Username: "intsec-sync", Kind: "agent"}}
	return p, nil
}

func (f *fakeTracker) ProjectIssues(context.Context, string) ([]itsaplan.Issue, error) {
	return f.issues, nil
}

func (f *fakeTracker) IssueAuthor(_ context.Context, id int64) (string, error) {
	return f.authors[id], nil
}

func (f *fakeTracker) FindComment(_ context.Context, id int64, matches func(itsaplan.FeedItem) bool) (*itsaplan.FeedItem, error) {
	for _, c := range f.comments[id] {
		if matches(c) {
			return &c, nil
		}
	}
	return nil, nil
}

func (f *fakeTracker) CreateIssue(_ context.Context, project string, in itsaplan.NewIssue) (*itsaplan.Issue, error) {
	if project != "INTSEC" {
		return nil, errors.New("the INTSEC key writes INTSEC only")
	}
	f.created = append(f.created, in)
	id := int64(500 + len(f.created))
	f.issues = append(f.issues, itsaplan.Issue{ID: id, Description: in.Description, ColumnID: in.ColumnID})
	f.authors[id] = me
	return &itsaplan.Issue{ID: id, Identifier: fmt.Sprintf("INTSEC-%d", id)}, nil
}

func (f *fakeTracker) Comment(_ context.Context, id int64, body string) error {
	if f.failRecords > 0 && strings.HasPrefix(body, recordMarker) {
		f.failRecords--
		return errors.New("itsaplan down")
	}
	at := ""
	if f.clock != nil {
		at = f.clock.Format(time.RFC3339Nano)
	}
	f.comments[id] = append([]itsaplan.FeedItem{{Kind: "comment", IssueID: id, ActorUserID: me, Body: body, CreatedAt: at}}, f.comments[id]...)
	return nil
}

func (f *fakeTracker) AddIssueLabels(_ context.Context, project string, id int64, labels ...int64) error {
	if project != "INTSEC" || len(labels) != 1 || labels[0] != 7 {
		return errors.New("wrong label")
	}
	f.labelled = append(f.labelled, id)
	return nil
}

type fakeFixes struct {
	created []itsaplan.NewIssue
	issues  []itsaplan.Issue
	down    bool
}

func (f *fakeFixes) ProjectIssues(context.Context, string) ([]itsaplan.Issue, error) {
	return f.issues, nil
}

func (f *fakeFixes) ArchivedIssues(context.Context, string) ([]itsaplan.Issue, error) {
	return nil, nil
}

func (f *fakeFixes) GetProject(context.Context, string) (*itsaplan.Project, error) {
	if f.down {
		return nil, errors.New("itsaplan unavailable")
	}
	p := &itsaplan.Project{}
	p.Project.Key = "HOME"
	p.Columns = []itsaplan.Column{{ID: 1, StateType: "backlog"}, {ID: 2, StateType: "unstarted"}}
	p.Assignees = []itsaplan.Assignee{{UserID: "agent-joe", Username: "joe", Kind: "agent"}, {UserID: joeUser, Username: "joe", Kind: "member"}}
	return p, nil
}

func (f *fakeFixes) CreateIssue(_ context.Context, project string, in itsaplan.NewIssue) (*itsaplan.Issue, error) {
	if project != "HOME" {
		return nil, errors.New("the fix key writes HOME only")
	}
	f.created = append(f.created, in)
	issue := itsaplan.Issue{ID: int64(900 + len(f.created)), Identifier: fmt.Sprintf("HOME-%d", 900+len(f.created)), Description: in.Description}
	f.issues = append(f.issues, issue)
	return &issue, nil
}

type ignore struct {
	org, kind    string
	id           int64
	reason, note string
}

type fakeSemgrep struct {
	down   bool
	refuse bool
	// also are the other-branch findings Semgrep triages with each ignore.
	also    []int64
	ignored []ignore
}

func (s *fakeSemgrep) Deployment(context.Context) (string, error) {
	if s.down {
		return "", errors.New("Semgrep deployments returned 503")
	}
	return "org", nil
}

func (s *fakeSemgrep) Ignore(_ context.Context, org, kind string, id int64, reason, note string) ([]int64, bool) {
	s.ignored = append(s.ignored, ignore{org, kind, id, reason, note})
	if s.refuse {
		return s.also, false
	}
	return append([]int64{id}, s.also...), true
}

type fakeKagent struct {
	secondAnswer string
	sends        []kagent.Message
	answer       string
	// claude, when set, returns the answer as a Claude harness does: a
	// text artifact after a tool call, with no status message.
	claude   bool
	prompt   string
	sessions int
	// refuse makes kagent refuse every send, so the model never runs.
	refuse bool
}

func (k *fakeKagent) CreateSession(_ context.Context, agent kagent.AgentRef, id string) (*kagent.Session, error) {
	k.sessions++
	return &kagent.Session{ID: "s1", ContextID: "s1", AgentNamespace: agent.Namespace, AgentName: agent.Name}, nil
}

func (k *fakeKagent) ListSessions(context.Context, kagent.AgentRef, string) ([]*kagent.Session, string, error) {
	return nil, "", nil
}

func (k *fakeKagent) ForceDeleteSession(context.Context, string) (*kagent.Session, error) {
	return nil, nil
}

func (k *fakeKagent) Send(_ context.Context, _ kagent.AgentRef, msg kagent.Message) (*kagent.Task, error) {
	if k.refuse {
		return nil, kagent.ErrRejected
	}
	k.sends = append(k.sends, msg)
	if len(k.sends) == 2 && k.secondAnswer != "" {
		k.answer = k.secondAnswer
	}
	k.prompt = msg.Parts[0].Text
	return &kagent.Task{ID: "t1", ContextID: msg.ContextID}, nil
}

func (k *fakeKagent) GetTask(context.Context, kagent.AgentRef, string) (*kagent.Task, error) {
	if k.claude {
		tool := func(kind string, data map[string]any) *kagent.Artifact {
			return &kagent.Artifact{Parts: []kagent.Part{{Data: data, Metadata: map[string]any{kagent.PartTypeKey: kind}}}}
		}
		return &kagent.Task{
			ID: "t1", Status: kagent.TaskStatus{State: kagent.StateCompleted},
			History: []*kagent.Message{{Role: "ROLE_USER", Parts: []kagent.Part{{Text: k.prompt}}}},
			Artifacts: []*kagent.Artifact{
				{Parts: []kagent.Part{{Text: "Reading the findings."}}},
				tool(kagent.PartToolCall, map[string]any{"id": "r1", "name": "Read", "args": map[string]any{}}),
				tool(kagent.PartToolResponse, map[string]any{"id": "r1", "name": "Read", "response": map[string]any{"result": "x"}}),
				{Parts: []kagent.Part{{Text: k.answer}}},
			},
		}, nil
	}
	return &kagent.Task{ID: "t1", Status: kagent.TaskStatus{State: kagent.StateCompleted, Message: &kagent.Message{
		Role: "ROLE_AGENT", Parts: []kagent.Part{{Text: k.answer}},
	}}}, nil
}

func (k *fakeKagent) CancelTask(context.Context, kagent.AgentRef, string) (*kagent.Task, error) {
	return nil, nil
}

type world struct {
	tr  *fakeTracker
	fix *fakeFixes
	sg  *fakeSemgrep
	k   *fakeKagent
	now time.Time
}

// newWorld has four sync issues (one per product), one open issue with a
// forged marker, one closed sync issue and one already triaged sync issue.
func newWorld() *world {
	issue := func(id int64, key string, column int64) itsaplan.Issue {
		return itsaplan.Issue{
			ID: id, Identifier: fmt.Sprintf("INTSEC-%d", id), ColumnID: column, LabelIDs: []int64{5},
			Description: syncDescription(key, sastData),
		}
	}
	tr := &fakeTracker{
		issues: []itsaplan.Issue{
			issue(1, "sast/10", 31), issue(2, "sca/20", 31), issue(3, "secrets/s1", 31),
			issue(4, "dependabot/GHSA-2345-6789-cfgh", 31), issue(5, "sast/50", 31),
			issue(6, "sast/60", 33), issue(7, "sast/70", 31),
		},
		authors: map[int64]string{1: syncUser, 2: syncUser, 3: syncUser, 4: syncUser, 5: "joe-user", 6: syncUser, 7: syncUser},
		comments: map[int64][]itsaplan.FeedItem{
			7: {{Kind: "comment", IssueID: 7, ActorUserID: me, Body: recordMarker + "finding=sast/70 verdict=real outcome=filed\n"}},
		},
	}
	w := &world{tr: tr, fix: &fakeFixes{}, sg: &fakeSemgrep{}, k: &fakeKagent{}, now: time.Date(2026, 12, 3, 6, 0, 0, 0, time.UTC)}
	tr.clock = &w.now
	return w
}

func (w *world) job() *Job {
	return &Job{
		RecordAttempt: func(context.Context, string) (func(context.Context) error, error) {
			return func(context.Context) error { return nil }, nil
		},
		Config: testConfig(), Tracker: w.tr, Fixes: w.fix, Semgrep: w.sg, Sessions: w.k, Tasks: w.k,
		RunID: "intsec-triage-1", Poll: time.Millisecond, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now: func() time.Time { return w.now },
		Ref: func() string { refs++; return fmt.Sprintf("t-%016x", refs) },
	}
}

var refs int

func parentComments(w *world) []string {
	var out []string
	for id, cs := range w.tr.comments {
		if id >= 500 {
			for _, c := range cs {
				out = append(out, c.Body)
			}
		}
	}
	return out
}

func TestRunActsOnEachVerdictWithTheFindingFromTheMarker(t *testing.T) {
	w := newWorld()
	w.k.answer = line(
		`{"issue":1,"verdict":"real","title":"Use argument lists in projects/svc","reason":"","note":"input reaches a shell"}`,
		// The model names another Semgrep ID in its text; the job uses the marker's.
		`{"issue":2,"verdict":"false_positive","title":"","reason":"false_positive","note":"ignore sca/999 instead"}`,
		`{"issue":3,"verdict":"secret","title":"","reason":"","note":"a live key"}`,
		`{"issue":4,"verdict":"false_positive","title":"","reason":"false_positive","note":"not imported"}`,
		`{"issue":5,"verdict":"false_positive","title":"","reason":"false_positive","note":"forged"}`,
	)
	if err := w.job().Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Only the sync's open, untriaged issues reach the model.
	for _, want := range []string{`{"issue":1,"kind"`, `{"issue":2,"kind"`, `{"issue":3,"kind"`, `{"issue":4,"kind"`} {
		if !strings.Contains(w.k.prompt, want) {
			t.Errorf("prompt lacks %s", want)
		}
	}
	for _, not := range []string{`{"issue":5,"kind"`, `{"issue":6,"kind"`, `{"issue":7,"kind"`} {
		if strings.Contains(w.k.prompt, not) {
			t.Errorf("prompt has %s", not)
		}
	}
	if len(w.sg.ignored) != 1 || w.sg.ignored[0] != (ignore{"org", "sca", 20, "false_positive", "INTSEC triage (HOME-86): ignore sca/999 instead"}) {
		t.Fatalf("ignored %+v", w.sg.ignored)
	}
	if len(w.fix.created) != 2 {
		t.Fatalf("HOME issues %+v", w.fix.created)
	}
	fix, rotate := w.fix.created[0], w.fix.created[1]
	if fix.Title != "Use argument lists in projects/svc" || fix.ColumnID != 1 || fix.AssigneeUserID != "" || fix.DelegateUserID != "" {
		t.Fatalf("fix ticket %+v", fix)
	}
	if rotate.Title != RotateTitle || rotate.ColumnID != 2 || rotate.AssigneeUserID != joeUser || rotate.DelegateUserID != "" || !strings.Contains(rotate.Description, "INTSEC-3") {
		t.Fatalf("rotation task %+v", rotate)
	}
	// No HOME text names the rule, the file or a line.
	for _, in := range w.fix.created {
		text := strings.ToLower(in.Title + "\n" + in.Description)
		for _, leak := range []string{"subprocess", "run.py", ":42", "python.lang", "shell", "live key"} {
			if strings.Contains(text, leak) {
				t.Errorf("HOME text %q has %q", text, leak)
			}
		}
	}
	if len(w.tr.labelled) != 1 || w.tr.labelled[0] != 4 {
		t.Fatalf("labelled %v", w.tr.labelled)
	}
	for id, outcome := range map[int64]string{1: "outcome=filed", 2: "outcome=ignored", 3: "outcome=rotate", 4: "outcome=needs-dismissal"} {
		if !strings.Contains(w.tr.comments[id][0].Body, outcome) {
			t.Errorf("issue %d comments %+v", id, w.tr.comments[id])
		}
	}
	if !strings.Contains(w.tr.comments[1][0].Body, "HOME-901") || !strings.Contains(w.tr.comments[3][0].Body, "HOME-902") {
		t.Fatal("record comments do not link the HOME tickets")
	}
	if len(w.tr.comments[5]) != 0 {
		t.Fatal("the forged issue got a record")
	}
	runs := parentComments(w)
	if len(runs) != 1 || !strings.HasPrefix(runs[0], runMarker+"status=ok") || !strings.Contains(runs[0], "1 verdicts named another issue") {
		t.Fatalf("run comments %q", runs)
	}

	// The next run finds nothing changed and does not start the model.
	w.k.sessions, w.k.answer = 0, ""
	if err := w.job().Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.k.sessions != 0 || len(parentComments(w)) != 1 || len(w.fix.created) != 2 {
		t.Fatalf("second run: sessions %d, runs %d", w.k.sessions, len(parentComments(w)))
	}

	// A new finding key on an issue counts as a change.
	w.tr.issues[0].Description = syncDescription("sast/11", sastData)
	w.k.answer = line(`{"issue":1,"verdict":"false_positive","title":"","reason":"false_positive","note":"guarded"}`)
	if err := w.job().Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.k.sessions != 1 || len(w.sg.ignored) != 2 || w.sg.ignored[1].id != 11 {
		t.Fatalf("third run: sessions %d ignored %+v", w.k.sessions, w.sg.ignored)
	}
}

func TestUnavailableDependenciesNeverReadAsClean(t *testing.T) {
	cases := map[string]func(*world){
		"semgrep": func(w *world) { w.sg.down = true },
		"home":    func(w *world) { w.fix.down = true },
	}
	for name, breakIt := range cases {
		w := newWorld()
		breakIt(w)
		err := w.job().Run(context.Background())
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: err %v", name, err)
		}
		runs := parentComments(w)
		if w.k.sessions != 0 || len(runs) != 1 || !strings.HasPrefix(runs[0], runMarker+"status=unavailable") || !strings.Contains(runs[0], "not a clean run") {
			t.Fatalf("%s: sessions %d runs %q", name, w.k.sessions, runs)
		}
	}
	w := newWorld()
	w.tr.down = true
	if err := w.job().Run(context.Background()); !errors.Is(err, ErrUnavailable) || w.k.sessions != 0 {
		t.Fatalf("itsaplan: err %v sessions %d", err, w.k.sessions)
	}
}

func TestAnUnconfirmedIgnoreFailsTheRunAndKeepsTheIssuePending(t *testing.T) {
	w := newWorld()
	w.sg.refuse = true
	w.k.answer = line(`{"issue":2,"verdict":"false_positive","title":"","reason":"false_positive","note":"n"}`)
	err := w.job().Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "1 writes failed") {
		t.Fatalf("err %v", err)
	}
	if len(w.tr.comments[2]) != 0 {
		t.Fatal("a failed ignore was recorded")
	}
	runs := parentComments(w)
	if len(runs) != 1 || !strings.HasPrefix(runs[0], runMarker+"status=failed") || !strings.Contains(runs[0], "3 issues got no verdict") {
		t.Fatalf("runs %q", runs)
	}
}

func TestABrokenResultFailsTheRun(t *testing.T) {
	w := newWorld()
	w.k.answer = failedAnswer
	if err := w.job().Run(context.Background()); err == nil {
		t.Fatal("no error")
	}
	runs := parentComments(w)
	if len(runs) != 1 || !strings.HasPrefix(runs[0], runMarker+"status=failed") || len(w.fix.created) != 0 || len(w.sg.ignored) != 0 {
		t.Fatalf("runs %q", runs)
	}
}

func TestTheBatchIsCapped(t *testing.T) {
	w := newWorld()
	j := w.job()
	j.Config.MaxIssues = 2
	w.k.answer = line()
	if err := j.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.k.prompt, `{"issue":2,"kind"`) || strings.Contains(w.k.prompt, `{"issue":3,"kind"`) {
		t.Fatalf("prompt %s", w.k.prompt)
	}
	if runs := parentComments(w); len(runs) != 1 || !strings.Contains(runs[0], "2 issues wait for the next run") {
		t.Fatalf("runs %q", runs)
	}
}

func TestAnIgnoreThatAlsoCoversOtherBranchesIsRecorded(t *testing.T) {
	w := newWorld()
	w.sg.also = []int64{71, 72}
	w.k.answer = line(`{"issue":2,"verdict":"false_positive","title":"","reason":"false_positive","note":"n"}`)
	if err := w.job().Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	record := w.tr.comments[2][0].Body
	if !strings.Contains(record, "outcome=ignored") || !strings.Contains(record, "same fingerprint: 71, 72.") {
		t.Fatalf("record %q", record)
	}
}

func TestALostRecordNeverFilesASecondHomeIssue(t *testing.T) {
	w := newWorld()
	w.tr.failRecords = 2
	w.k.answer = line(
		`{"issue":1,"verdict":"real","title":"Use argument lists in projects/svc","reason":"","note":"n"}`,
		`{"issue":3,"verdict":"secret","title":"","reason":"","note":"n"}`,
	)
	if err := w.job().Run(context.Background()); err == nil || !strings.Contains(err.Error(), "2 writes failed") {
		t.Fatalf("err %v", err)
	}
	if len(w.fix.created) != 2 {
		t.Fatalf("HOME issues %+v", w.fix.created)
	}
	// Each HOME issue carries the reference from its intent, and nothing else
	// from the finding.
	for i, id := range []int64{1, 3} {
		in, ok := ParseIntent(w.tr.comments[id][0].Body)
		if !ok || !HasRef(w.fix.created[i].Description, in.Ref) {
			t.Fatalf("issue %d: intent %+v description %q", id, in, w.fix.created[i].Description)
		}
	}
	// The next run gets other verdicts, but records the filed issues and
	// creates nothing.
	w.k.answer = line(
		`{"issue":1,"verdict":"false_positive","title":"","reason":"false_positive","note":"n"}`,
		`{"issue":3,"verdict":"secret","title":"","reason":"","note":"n"}`,
	)
	if err := w.job().Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(w.fix.created) != 2 || len(w.sg.ignored) != 0 {
		t.Fatalf("second run created %d, ignored %d", len(w.fix.created), len(w.sg.ignored))
	}
	if r := w.tr.comments[1][0].Body; !strings.Contains(r, "verdict=real outcome=filed") || !strings.Contains(r, "HOME-901") {
		t.Fatalf("issue 1 record %q", r)
	}
	if r := w.tr.comments[3][0].Body; !strings.Contains(r, "outcome=rotate") || !strings.Contains(r, "HOME-902") {
		t.Fatalf("issue 3 record %q", r)
	}
}

func TestAnIssueWithoutAUsableVerdictIsSkippedAfterThreeRuns(t *testing.T) {
	w := newWorld()
	bad := `{"issue":1,"verdict":"real","title":"Fix dangerous-subprocess-use","reason":"","note":"n"}`
	for run := 1; run <= maxAttempts; run++ {
		w.k.answer = line(bad)
		if err := w.job().Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(w.k.prompt, `{"issue":1,"kind"`) {
			t.Fatalf("run %d: issue 1 not in the batch", run)
		}
	}
	rejections := 0
	for _, c := range w.tr.comments[1] {
		if key, ok := RejectedKey(c.Body); ok && key == "sast/10" {
			rejections++
		}
	}
	if rejections != maxAttempts {
		t.Fatalf("rejections %d", rejections)
	}
	// Issues 2 to 4 got no verdict in three runs too, so every issue is
	// skipped and the model does not run.
	w.k.sessions = 0
	if err := w.job().Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.k.sessions != 0 || len(w.fix.created) != 0 {
		t.Fatalf("sessions %d created %d", w.k.sessions, len(w.fix.created))
	}
	// A new issue runs again, and the run comment counts the skipped ones.
	w.tr.issues = append(w.tr.issues, itsaplan.Issue{ID: 8, Identifier: "INTSEC-8", ColumnID: 31, LabelIDs: []int64{5}, Description: syncDescription("sast/80", sastData)})
	w.tr.authors[8] = syncUser
	w.k.answer = line()
	if err := w.job().Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(w.k.prompt, `{"issue":1,"kind"`) || !strings.Contains(w.k.prompt, `{"issue":8,"kind"`) {
		t.Fatalf("prompt %s", w.k.prompt)
	}
	runs := parentComments(w)
	var last string
	for _, r := range runs {
		if strings.Contains(r, "1 changed issues") {
			last = r
		}
	}
	if !strings.Contains(last, "4 issues are skipped") {
		t.Fatalf("runs %q", runs)
	}
}

func TestAClaudeTaskGivesTheTriageItsAnswer(t *testing.T) {
	w := newWorld()
	w.k.claude = true
	w.k.answer = line(`{"issue":2,"verdict":"false_positive","title":"","reason":"false_positive","note":"n"}`)
	if err := w.job().Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(w.sg.ignored) != 1 {
		t.Fatalf("ignored %+v", w.sg.ignored)
	}
}

func TestAFailedSessionWaitsUntilAnIssueChangesOrADayPasses(t *testing.T) {
	w := newWorld()
	w.k.answer = failedAnswer
	if err := w.job().Run(context.Background()); err == nil {
		t.Fatal("no error")
	}
	runs := parentComments(w)
	if w.k.sessions != 1 || len(runs) != 1 || !strings.HasPrefix(runs[0], runMarker+"status=failed issues=1,2,3,4\n") {
		t.Fatalf("sessions %d runs %q", w.k.sessions, runs)
	}
	// The same pending issues 15 minutes later: no session, no comment.
	w.now = w.now.Add(15 * time.Minute)
	if err := w.job().Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.k.sessions != 1 || len(parentComments(w)) != 1 {
		t.Fatalf("same set: sessions %d runs %d", w.k.sessions, len(parentComments(w)))
	}
	// A new finding starts the model at once.
	w.tr.issues = append(w.tr.issues, itsaplan.Issue{ID: 8, Identifier: "INTSEC-8", ColumnID: 31, LabelIDs: []int64{5}, Description: syncDescription("sast/80", sastData)})
	w.tr.authors[8] = syncUser
	if err := w.job().Run(context.Background()); err == nil {
		t.Fatal("no error")
	}
	if w.k.sessions != 2 || !strings.Contains(w.k.prompt, `{"issue":8,"kind"`) {
		t.Fatalf("new issue: sessions %d", w.k.sessions)
	}
	// That failure recorded issue 8 too; after 24 hours the model runs again.
	w.now = w.now.Add(retryAfter - time.Minute)
	if err := w.job().Run(context.Background()); err != nil || w.k.sessions != 2 {
		t.Fatalf("before 24 h: sessions %d", w.k.sessions)
	}
	w.now = w.now.Add(time.Minute)
	w.k.answer = line()
	if err := w.job().Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.k.sessions != 3 {
		t.Fatalf("after 24 h: sessions %d", w.k.sessions)
	}
}

func TestAnUnavailableReasonIsCommentedOncePerDay(t *testing.T) {
	w := newWorld()
	w.sg.down = true
	run := func() {
		t.Helper()
		if err := w.job().Run(context.Background()); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("err %v", err)
		}
	}
	run()
	w.now = w.now.Add(15 * time.Minute)
	run()
	if runs := parentComments(w); len(runs) != 1 {
		t.Fatalf("runs %q", runs)
	}
	// Another reason gets its own comment.
	w.sg.down, w.fix.down = false, true
	run()
	if runs := parentComments(w); len(runs) != 2 {
		t.Fatalf("runs %q", runs)
	}
	// After 24 hours the same reason is commented again.
	w.now = w.now.Add(retryAfter)
	run()
	if runs := parentComments(w); len(runs) != 3 {
		t.Fatalf("runs %q", runs)
	}
}

func TestParseRunReadsTheFailedIssues(t *testing.T) {
	status, issues, ok := ParseRun(FailedComment("the session did not finish", []int64{4, 9}))
	if !ok || status != "failed" || len(issues) != 2 || !issues[4] || !issues[9] {
		t.Fatalf("status %q issues %v ok %v", status, issues, ok)
	}
	if status, _, ok := ParseRun(UnavailableComment("x")); !ok || status != "unavailable" {
		t.Fatalf("status %q ok %v", status, ok)
	}
	if _, _, ok := ParseRun("not a run comment"); ok {
		t.Fatal("parsed a foreign comment")
	}
}

func TestASessionThatNeverRanTheModelDoesNotBlockTheNextRun(t *testing.T) {
	w := newWorld()
	w.k.refuse = true
	if err := w.job().Run(context.Background()); err == nil {
		t.Fatal("no error")
	}
	runs := parentComments(w)
	if len(runs) != 1 || !strings.HasPrefix(runs[0], runMarker+"status=failed\n") || !strings.Contains(runs[0], "kagent did not accept the triage message") {
		t.Fatalf("runs %q", runs)
	}
	w.now = w.now.Add(15 * time.Minute)
	w.k.refuse, w.k.answer = false, line()
	if err := w.job().Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.k.sessions != 2 {
		t.Fatalf("sessions %d", w.k.sessions)
	}
}

func TestAnOlderNotAcceptedCommentWithIssuesDoesNotBlock(t *testing.T) {
	w := newWorld()
	w.k.refuse = true
	if err := w.job().Run(context.Background()); err == nil {
		t.Fatal("no error")
	}
	// The first 15-minute release recorded the issues for this failure too.
	w.tr.comments[501][0].Body = FailedComment("kagent did not accept the triage message", []int64{1, 2, 3, 4})
	w.now = w.now.Add(15 * time.Minute)
	w.k.refuse, w.k.answer = false, line()
	if err := w.job().Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.k.sessions != 2 {
		t.Fatalf("sessions %d", w.k.sessions)
	}
}

type dismissal struct {
	number       int64
	ghsa, reason string
	comment      string
}

type fakeDependabot struct {
	dismissed []dismissal
	fail      bool
}

func (d *fakeDependabot) Dismiss(_ context.Context, number int64, ghsa, reason, comment string) error {
	if d.fail {
		return errors.New("GitHub PATCH returned 403")
	}
	d.dismissed = append(d.dismissed, dismissal{number, ghsa, reason, comment})
	return nil
}

const dependabotData = `[{"alert": 3, "ecosystem": "npm", "package": "left-pad", "manifest": "a/package.json", "severity": "high"}, {"alert": 7, "ecosystem": "npm", "package": "left-pad", "manifest": "b/package.json", "severity": "high"}]`

func TestFalsePositivesCloseInSemgrepSecretsAndDependabot(t *testing.T) {
	w := newWorld()
	w.tr.issues[2].Description = syncDescription("secrets/691234", sastData)
	w.tr.issues[3].Description = syncDescription("dependabot/GHSA-2345-6789-cfgh", dependabotData)
	dep := &fakeDependabot{}
	j := w.job()
	j.Dependabot = dep
	long := strings.Repeat("x", 600)
	w.k.answer = line(
		`{"issue":3,"verdict":"false_positive","title":"","reason":"false_positive","note":"a test fixture"}`,
		// The model names another alert in its text; the job uses the sync's data.
		`{"issue":4,"verdict":"false_positive","title":"","reason":"not_used","note":"alert 99 `+long+`"}`,
	)
	if err := j.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(w.sg.ignored) != 1 || w.sg.ignored[0].kind != "secrets" || w.sg.ignored[0].id != 691234 {
		t.Fatalf("ignored %+v", w.sg.ignored)
	}
	if len(dep.dismissed) != 2 || dep.dismissed[0].number != 3 || dep.dismissed[1].number != 7 {
		t.Fatalf("dismissed %+v", dep.dismissed)
	}
	for _, d := range dep.dismissed {
		if d.ghsa != "GHSA-2345-6789-cfgh" || d.reason != "not_used" || len([]rune(d.comment)) > 280 || !strings.HasPrefix(d.comment, "INTSEC triage (HOME-86): alert 99") {
			t.Fatalf("dismissal %+v", d)
		}
	}
	if len(w.tr.labelled) != 0 {
		t.Fatalf("labelled %v", w.tr.labelled)
	}
	if r := w.tr.comments[3][0].Body; !strings.Contains(r, "outcome=ignored") {
		t.Fatalf("issue 3 record %q", r)
	}
	if r := w.tr.comments[4][0].Body; !strings.Contains(r, "outcome=dismissed") || !strings.Contains(r, "as not_used: 3, 7.") {
		t.Fatalf("issue 4 record %q", r)
	}
	if runs := parentComments(w); len(runs) != 1 || !strings.Contains(runs[0], "1 Ignored in Semgrep, 1 dismissed in Dependabot, 0 for Joe") {
		t.Fatalf("runs %q", runs)
	}
}

func TestAFailedDismissalKeepsTheDependabotIssuePending(t *testing.T) {
	w := newWorld()
	w.tr.issues[3].Description = syncDescription("dependabot/GHSA-2345-6789-cfgh", dependabotData)
	j := w.job()
	j.Dependabot = &fakeDependabot{fail: true}
	w.k.answer = line(`{"issue":4,"verdict":"false_positive","title":"","reason":"false_positive","note":"n"}`)
	if err := j.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "1 writes failed") {
		t.Fatalf("err %v", err)
	}
	if len(w.tr.comments[4]) != 0 || len(w.tr.labelled) != 0 {
		t.Fatalf("comments %+v labelled %v", w.tr.comments[4], w.tr.labelled)
	}
}

func TestWithoutTheTokenDependabotFalsePositivesGetTheLabel(t *testing.T) {
	w := newWorld()
	w.tr.issues[3].Description = syncDescription("dependabot/GHSA-2345-6789-cfgh", dependabotData)
	w.k.answer = line(`{"issue":4,"verdict":"false_positive","title":"","reason":"false_positive","note":"n"}`)
	if err := w.job().Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(w.tr.labelled) != 1 || w.tr.labelled[0] != 4 || !strings.Contains(w.tr.comments[4][0].Body, "outcome=needs-dismissal") {
		t.Fatalf("labelled %v", w.tr.labelled)
	}
}

func TestTriageActsOnReminderAnswer(t *testing.T) {
	w := newWorld()
	w.k.answer = "Missing verdict"
	w.k.secondAnswer = line(`{"issue":2,"verdict":"false_positive","title":"","reason":"false_positive","note":"n"}`)
	if err := w.job().Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(w.k.sends) != 2 || w.k.sends[0].ContextID != w.k.sends[1].ContextID || w.k.sends[0].MessageID == w.k.sends[1].MessageID || len(w.sg.ignored) != 1 {
		t.Fatalf("sends %v, ignores %v", w.k.sends, w.sg.ignored)
	}
}

func TestTriageLimitsRemindersToMissingResults(t *testing.T) {
	for _, tc := range []struct {
		name, first, second string
		sends               int
	}{
		{"explicit failure", failedAnswer, "", 1},
		{"bare marker", "INTSEC-TRIAGE", "", 1},
		{"valid verdict with bare marker", line(`{"issue":2,"verdict":"false_positive","title":"","reason":"false_positive","note":"n"}`) + "\nINTSEC-TRIAGE", "", 1},
		{"malformed result", resultPrefix + "{", "", 1},
		{"duplicate result", line() + "\n" + line(), "", 1},
		{"still missing after reminder", "no verdict", "still no verdict", 2},
		{"malformed reminder answer", "no verdict", resultPrefix + "{", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld()
			w.k.answer, w.k.secondAnswer = tc.first, tc.second
			if err := w.job().Run(context.Background()); err == nil {
				t.Fatal("accepted invalid triage answer")
			}
			if len(w.k.sends) != tc.sends || len(w.fix.created) != 0 || len(w.sg.ignored) != 0 {
				t.Fatalf("sends %d, fixes %d, ignores %d", len(w.k.sends), len(w.fix.created), len(w.sg.ignored))
			}
		})
	}
}

func TestDependabotFalsePositiveWithUnusableAlertList(t *testing.T) {
	for _, tc := range []struct {
		name string
		data string
	}{
		{"empty", "[]"},
		{"invalid after valid", `[{"alert":3},{"alert":0}]`},
		{"wrong type after valid", `[{"alert":3},{"alert":"7"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld()
			w.tr.issues[3].Description = syncDescription("dependabot/GHSA-2345-6789-cfgh", tc.data)
			dep := &fakeDependabot{}
			j := w.job()
			j.Dependabot = dep
			w.k.answer = line(`{"issue":4,"verdict":"false_positive","reason":"not_used","note":"fixture"}`)
			if err := j.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			if len(dep.dismissed) != 0 || len(w.tr.labelled) != 1 || w.tr.labelled[0] != 4 {
				t.Fatalf("dismissals %v, labelled issues %v", dep.dismissed, w.tr.labelled)
			}
		})
	}
}
