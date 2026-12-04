package dispatch_test

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// fakeQuota is the broker's quota reading.
type fakeQuota struct {
	mu      sync.Mutex
	reading github.QuotaReading
	reads   int
	// onRead runs at the start of each read, before the reading returns.
	onRead func()
}

func (f *fakeQuota) Quota(context.Context) (github.QuotaReading, error) {
	if f.onRead != nil {
		f.onRead()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return f.reading, nil
}

func (f *fakeQuota) set(r github.QuotaReading) {
	f.mu.Lock()
	f.reading = r
	f.mu.Unlock()
}

func (f *fakeQuota) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

// fakeItsaplan models the v1.10.0 runner semantics the connector relies on:
// leases, attempts, 404 for a reclaimed or finished attempt, offset-checked
// events and terminal results.
type fakeItsaplan struct {
	// archived is the project's archive; archivedReads counts its reads.
	archived       []itsaplan.Issue
	archivedReads  int
	archivedErr    error
	criteriaEditor string
	historyEdit    itsaplan.FeedItem
	boardDone      map[string]bool
	boardRequests  []itsaplan.TriageRequest
	reviewReceipts map[string]bool
	// requestKeys maps FileRequest keys to issues; requestErr fails them.
	requestKeys map[string]int64
	requestErr  error
	mu          sync.Mutex
	now         func() time.Time
	lease       time.Duration
	maxTries    int
	runs        []*fakeRun
	comments    []fakeComment
	calls       int
	// commentErr fails every comment while set.
	commentErr  error
	loseComment bool
	// resultGone fails the run in itsaplan as its result arrives, as
	// expireExhaustedRuns can.
	resultGone      bool
	deferredProject *itsaplan.Project
	deferredWrites  []string
	deferredFail    string
	deferredErr     error
	deferredReceipt *itsaplan.DeferredReceipt
	deferredReply   *itsaplan.DeferredReceipt
	columns         []itsaplan.Column
	moves           []fakeMove
	issues          map[int64]*itsaplan.Issue
	attachments     map[int64][]itsaplan.Attachment
	attachmentErr   error
	attachmentCalls int
	// moveErr fails the next MoveIssue calls.
	moveErr []error
	// resultErr fails the next Result calls.
	resultErr []error
	// keyFor, when set, is the connector's key lookup, asked on every
	// agent call as itsaplan.Client.KeyFunc is; validKeys is what itsaplan
	// accepts. A mismatch answers 401.
	keyFor    func(agent string) (string, error)
	validKeys map[string]string
	// beforeResult runs, with f.mu held, as a Result call arrives.
	beforeResult func(f *fakeItsaplan)
	// issueErr and runErr fail every GetIssue and GetRun while set.
	issueErr   error
	issueCalls int
	// priorityWrites counts UpdateIssue calls that set a priority.
	priorityWrites int
	runErr         error
	// columnsErr fails every ProjectColumns while set.
	columnsErr error
	// Event failures exercise journal replay before and after server acceptance.
	eventErr          error
	loseEventAck      bool
	beforeIssueRead   func(int64)
	beforeColumnsRead func()
	waitIssueRead     func(context.Context, int64) error

	gateCreates     []itsaplan.GateIssueWrite
	gateUpdates     []itsaplan.GateIssueWrite
	gateSearchErr   error
	gateCreateErr   error
	gateUpdateErr   error
	loseGateCreate  bool
	beforeGateWrite func()
	beforeMove      func(issueID int64)
	beforeGateRead  func(operation, resource string)

	activationMissingPermissions bool
	activationCreates            int
	activationDelegations        []itsaplan.Issue
	loseActivationCreate         bool
	loseActivationDelegate       bool
	activationCreateErr          error
	activationDelegateErr        error
	activationDescriptionErr     error
	activationAutoAssignee       string
	activationEnqueueErr         error
	skipActivationRun            bool
	activationRunErr             error
	activationRunPages           map[int64]*itsaplan.IssueRunPage
	onActivationLink             func()

	// projectLabels and extraAssignees extend GetProject's answer.
	projectLabels  []itsaplan.ProjectLabel
	extraAssignees []itsaplan.Assignee
	// fieldWrites and labelAdds record issue tag writes; tagErr fails them.
	fieldWrites []fakeFieldWrite
	labelAdds   []fakeLabelAdd
	tagErr      error
}

// authorize checks the key the connector would send for agent. The caller
// holds f.mu.
func (f *fakeItsaplan) authorize(agent string) error {
	if f.keyFor == nil {
		return nil
	}
	k, err := f.keyFor(agent)
	if err != nil {
		return err
	}
	if k != f.validKeys[agent] {
		return &itsaplan.HTTPError{Status: 401, Body: `{"error":"invalid api key"}`}
	}
	return nil
}

// rotate makes itsaplan accept only key for agent, as the bootstrap's
// rotation does.
func (f *fakeItsaplan) rotate(agent, key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.validKeys == nil {
		f.validKeys = map[string]string{}
	}
	f.validKeys[agent] = key
}

type fakeMove struct {
	issueID, columnID int64
}

type fakeRun struct {
	run      itsaplan.Run
	agent    string
	status   string
	attempts int
	until    time.Time
	hidden   bool
	offsets  map[int]int
	events   map[int][]itsaplan.Event
	results  []itsaplan.Result
	beats    int
}

type fakeComment struct {
	issueID int64
	body    string
}

func newFakeItsaplan(now func() time.Time) *fakeItsaplan {
	return &fakeItsaplan{issues: make(map[int64]*itsaplan.Issue), now: now, lease: 300 * time.Second, maxTries: 3, columns: []itsaplan.Column{
		{ID: 1, Name: "Todo", StateType: "unstarted"},
		{ID: 2, Name: "In progress", StateType: "started", Position: 1},
		{ID: 3, Name: "Done", StateType: "completed", Position: 2},
		{ID: 4, Name: "Canceled", StateType: "canceled", Position: 3},
	}}
}

func (f *fakeItsaplan) add(id int64, agent string, issueID int64, key, prompt string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	iid := issueID
	if f.issues[issueID] == nil {
		f.issues[issueID] = &itsaplan.Issue{
			ID: issueID, Identifier: key, ColumnID: 2,
			Links: []itsaplan.IssueLink{},
			Title: fmt.Sprintf("Issue %d title", issueID), Description: fmt.Sprintf("Issue %d description.", issueID),
		}
	}
	f.runs = append(f.runs, &fakeRun{
		run: itsaplan.Run{
			ID: id, Trigger: "mention", Prompt: prompt, SystemPrompt: "You are a coding agent.",
			TraceEvents: true, IssueID: &iid, IssueIdentifier: key,
		},
		agent: agent, status: "pending", offsets: map[int]int{}, events: map[int][]itsaplan.Event{},
	})
}

func (f *fakeItsaplan) get(id int64) *fakeRun {
	for _, r := range f.runs {
		if r.run.ID == id {
			return r
		}
	}
	return nil
}

func (f *fakeItsaplan) Run(id int64) fakeRun {
	f.mu.Lock()
	defer f.mu.Unlock()
	return *f.get(id)
}

func (f *fakeItsaplan) Calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// cancel moves the run's issue to another project: itsaplan cancels the run
// and the queue hides it.
func (f *fakeItsaplan) cancel(id int64, hide bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.get(id)
	r.status = "canceled"
	r.hidden = hide
}

// reclaimElsewhere hands the run's next attempt to another runner.
func (f *fakeItsaplan) reclaimElsewhere(id int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.get(id)
	r.attempts++
	r.until = f.now().Add(f.lease)
}

// holdElsewhere is reclaimElsewhere with a lease that outlasts the test, so
// the run is not redelivered here.
func (f *fakeItsaplan) holdElsewhere(id int64) {
	f.reclaimElsewhere(id)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.get(id).until = f.now().Add(24 * time.Hour)
}

func (f *fakeItsaplan) Claim(_ context.Context, agent string) (*itsaplan.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if err := f.authorize(agent); err != nil {
		return nil, err
	}
	now := f.now()
	for _, r := range f.runs {
		if r.agent != agent || r.status != "pending" || now.Before(r.until) {
			continue
		}
		if r.attempts >= f.maxTries {
			r.status = "failed"
			continue
		}
		r.attempts++
		r.until = now.Add(f.lease)
		out := r.run
		out.Attempts = r.attempts
		return &out, nil
	}
	return nil, nil
}

func (f *fakeItsaplan) Heartbeat(_ context.Context, agent string, id int64, attempt int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if err := f.authorize(agent); err != nil {
		return err
	}
	r := f.get(id)
	if r == nil || r.agent != agent || r.status != "pending" || r.attempts != attempt {
		return itsaplan.ErrNotFound
	}
	r.beats++
	r.until = f.now().Add(f.lease)
	return nil
}

func (f *fakeItsaplan) Events(_ context.Context, agent string, id int64, attempt, offset int, events []itsaplan.Event) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if err := f.authorize(agent); err != nil {
		return 0, err
	}
	if f.eventErr != nil {
		return 0, f.eventErr
	}
	r := f.get(id)
	if r == nil || r.agent != agent || r.status != "pending" || r.attempts != attempt || !f.now().Before(r.until) {
		return 0, itsaplan.ErrNotFound
	}
	next := r.offsets[attempt]
	if offset < next && offset+len(events) <= next {
		return next, nil
	}
	if offset != next {
		return 0, fmt.Errorf("%w: unexpected trace offset", itsaplan.ErrConflict)
	}
	r.events[attempt] = append(r.events[attempt], events...)
	r.offsets[attempt] = offset + len(events)
	if f.loseEventAck {
		f.loseEventAck = false
		return 0, errors.New("lost event acknowledgement")
	}
	return r.offsets[attempt], nil
}

func (f *fakeItsaplan) Result(_ context.Context, agent string, id int64, res itsaplan.Result) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.beforeResult != nil {
		f.beforeResult(f)
	}
	if len(f.resultErr) > 0 {
		err := f.resultErr[0]
		f.resultErr = f.resultErr[1:]
		return err
	}
	if err := f.authorize(agent); err != nil {
		return err
	}
	r := f.get(id)
	if f.resultGone {
		r.status = "failed"
	}
	if r == nil || r.agent != agent || r.status != "pending" || (res.Attempt != 0 && r.attempts != res.Attempt) {
		return itsaplan.ErrNotFound
	}
	r.status = res.Status
	r.results = append(r.results, res)
	return nil
}

func (f *fakeItsaplan) GetRun(_ context.Context, id int64) (*itsaplan.RunStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.runErr != nil {
		return nil, f.runErr
	}
	r := f.get(id)
	if r == nil || r.hidden {
		return nil, itsaplan.ErrNotFound
	}
	return &itsaplan.RunStatus{ID: id, Status: r.status, Attempts: r.attempts}, nil
}

func (f *fakeItsaplan) Comment(_ context.Context, issueID int64, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.commentErr != nil {
		return f.commentErr
	}
	f.comments = append(f.comments, fakeComment{issueID, body})
	if f.loseComment {
		f.loseComment = false
		return errors.New("lost comment response")
	}
	return nil
}

func (f *fakeItsaplan) HistorySince(_ context.Context, _ int64, after int64, match func(itsaplan.FeedItem) bool) (int64, bool, error) {
	return f.historyEdit.ID, match != nil && f.historyEdit.ID > after && match(f.historyEdit), nil
}

func (f *fakeItsaplan) GetIssue(ctx context.Context, issueID int64) (*itsaplan.Issue, error) {
	f.mu.Lock()
	wait := f.waitIssueRead
	f.mu.Unlock()
	if wait != nil {
		if err := wait(ctx, issueID); err != nil {
			return nil, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.beforeGateRead != nil && issueID >= 200 {
		f.beforeGateRead("issue", fmt.Sprint(issueID))
	}
	f.calls++
	f.issueCalls++
	if f.beforeIssueRead != nil {
		f.beforeIssueRead(issueID)
	}
	if f.issueErr != nil {
		return nil, f.issueErr
	}
	is := f.issues[issueID]
	if is == nil {
		return nil, itsaplan.ErrNotFound
	}
	c := *is
	if is.Links != nil {
		// listIssueLinks joins all related issues in one SQL statement. Each
		// response carries a fresh snapshot, including archived blockers.
		c.Links = make([]itsaplan.IssueLink, len(is.Links))
		copy(c.Links, is.Links)
		for i := range c.Links {
			if other := f.issues[c.Links[i].Issue.ID]; other != nil {
				c.Links[i].Issue.Identifier = other.Identifier
				c.Links[i].Issue.ColumnID = other.ColumnID
			}
		}
	}
	return &c, nil
}

func (f *fakeItsaplan) GetAttachments(_ context.Context, issueID int64) ([]itsaplan.Attachment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.attachmentCalls++
	return f.attachments[issueID], f.attachmentErr
}

// moveTo puts an issue in a column, or in another project's.
func (f *fakeItsaplan) moveTo(issueID, columnID int64, identifier string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	is := f.issues[issueID]
	is.ColumnID = columnID
	if identifier != "" {
		is.Identifier = identifier
	}
}

func (f *fakeItsaplan) ProjectColumns(_ context.Context, _ string) ([]itsaplan.Column, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.beforeColumnsRead != nil {
		f.beforeColumnsRead()
	}
	if f.columnsErr != nil {
		return nil, f.columnsErr
	}
	return append([]itsaplan.Column(nil), f.columns...), nil
}

func (f *fakeItsaplan) MoveIssue(_ context.Context, issueID, columnID int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.beforeMove != nil {
		f.beforeMove(issueID)
	}
	if len(f.moveErr) > 0 {
		err := f.moveErr[0]
		f.moveErr = f.moveErr[1:]
		return err
	}
	f.moves = append(f.moves, fakeMove{issueID, columnID})
	if is := f.issues[issueID]; is != nil {
		is.ColumnID = columnID
	}
	return nil
}

func (f *fakeItsaplan) Moves() []fakeMove {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeMove(nil), f.moves...)
}

func (f *fakeItsaplan) Results(id int64) []itsaplan.Result {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]itsaplan.Result(nil), f.get(id).results...)
}

func (f *fakeItsaplan) Comments() []fakeComment {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeComment(nil), f.comments...)
}

// fakeKagent models the v1.0.1 gateway: initial sends deduplicate on the
// message ID, a session belongs to the Agent that created it and runs one
// non-quiescent task at a time, and cancellation completes asynchronously.
type fakeKagent struct {
	t               *testing.T
	onSessionRead   func(string)
	onPromptRead    func()
	createdRevision string
	onPromptCreate  func(string)
	servedPrompt    string
	identity        kagent.CallerIdentity
	identityErr     error
	listPageSize    int
	listErr         error
	taskReadErr     error
	repeatPageToken bool
	vanishCursor    bool
	listedStates    []string
	mu              sync.Mutex
	tasks           map[string]*fakeTask
	order           []string
	contexts        map[string]kagent.AgentRef
	initial         map[string]string // message ID -> task ID
	sends           []fakeSend
	executions      int
	calls           int
	// getTaskHooks run in order, one at the start of each GetTask; a nil
	// entry skips that call.
	getTaskHooks  []func()
	metadataHooks []func()
	// loseResponse accepts the next send but loses its response.
	loseResponse bool
	// dropSend loses the next send before kagent accepts it.
	dropSend bool
	// dropFor loses every send of these message IDs before acceptance;
	// loseFor accepts them but loses every response.
	dropFor map[string]bool
	loseFor map[string]bool
	// notAccepted rejects the next sends with KAGENT_SEND_NOT_ACCEPTED.
	notAccepted    int
	placementWaits int
	// lateAccept takes the next send's dispatch reservation but loses the
	// response; the message persists only when acceptPending runs within
	// the reservation. Until then other sends to that session are not
	// accepted. lateAcceptAll does the same for every send that reserves.
	lateAccept    bool
	lateAcceptAll bool
	pending       *fakeSend
	pendingAt     time.Time
	now           func() time.Time
	// sendErr fails the next sends before anything is dispatched.
	sendErr []error
	// sessionErr fails the next GetSession calls.
	sessionErr []error
	sessions   map[string]*kagent.Session
	reverts    int
	// quiescing marks sessions whose suspend crashed holding the quiescence
	// claim: they read READY and refuse every send until RevertSession.
	quiescing map[string]bool
	// revertErr fails the next RevertSession calls.
	revertErr []error
	nctx      int
	// deleteErr fails the next DeleteSession calls; deleted lists the
	// sessions deleted.
	deleteErr []error
	deleted   []string
	// hung makes the calls a hung runtime never answers time out: Send,
	// CancelTask and DeleteSession without force (HOME-141). GetTask, the
	// session reads and ForceDeleteSession still answer; listErr fails
	// ListTasks.
	hung bool
	// forceErr fails every ForceDeleteSession while set; forced lists the
	// sessions it deleted.
	forceErr error
	forced   []string
}

// errHung is a call to a hung kagent runtime that timed out.
var errHung = fmt.Errorf("kagent: %w", context.DeadlineExceeded)

type fakeTask struct {
	task            kagent.Task
	agent           kagent.AgentRef
	cancelRequested bool
	// gone hides a task of a force-deleted session.
	gone bool
}

// settle completes a requested cancellation on the next read.
func (t *fakeTask) settle() {
	if t.cancelRequested && !kagent.Terminal(t.task.Status.State) {
		t.task.Status = kagent.TaskStatus{State: kagent.StateCanceled}
	}
}

type fakeSend struct {
	agent kagent.AgentRef
	msg   kagent.Message
}

// reservation is how long kagent holds a dispatch before rejecting its
// late first save.
const reservation = 2 * time.Minute

func newFakeKagent(t *testing.T, now func() time.Time) *fakeKagent {
	return &fakeKagent{
		t:        t,
		identity: kagent.CallerIdentity{Issuer: "https://cluster.example", ServiceAccountUID: "connector-uid", Authority: "test-cluster", A2AEndpoint: "http://controller.example", GRPCTarget: "controller.example:80"},
		now:      now,
		tasks:    map[string]*fakeTask{}, contexts: map[string]kagent.AgentRef{},
		initial: map[string]string{}, sessions: map[string]*kagent.Session{},
	}
}

func (k *fakeKagent) Pin(ctx context.Context) (context.Context, kagent.CallerIdentity, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return ctx, k.identity, k.identityErr
}

func copyTask(t *kagent.Task) *kagent.Task {
	c := *t
	c.History = append([]*kagent.Message(nil), t.History...)
	c.Artifacts = append([]*kagent.Artifact(nil), t.Artifacts...)
	return &c
}

func (k *fakeKagent) Send(_ context.Context, agent kagent.AgentRef, msg kagent.Message) (*kagent.Task, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.calls++
	k.sends = append(k.sends, fakeSend{agent, msg})
	if k.hung {
		return nil, errHung
	}
	if k.dropFor[msg.MessageID] {
		return nil, fmt.Errorf("%w: connection reset", kagent.ErrAmbiguous)
	}
	if k.loseFor[msg.MessageID] {
		if _, err := k.accept(agent, msg); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%w: response lost", kagent.ErrAmbiguous)
	}
	if len(k.sendErr) > 0 {
		err := k.sendErr[0]
		k.sendErr = k.sendErr[1:]
		return nil, err
	}
	if k.pending != nil && k.now().Sub(k.pendingAt) >= reservation {
		k.pending = nil // the reservation expired; its late save is rejected
	}
	if k.pending != nil {
		// A reservation in flight blocks other dispatches to its session. A
		// first send with another message ID opens a different session.
		same := k.pending.msg.MessageID == msg.MessageID ||
			(msg.ContextID != "" && k.pending.msg.ContextID == msg.ContextID)
		if same {
			return nil, fmt.Errorf("%w: dispatch busy", kagent.ErrNotAccepted)
		}
	}
	if msg.ContextID == "" {
		if id, ok := k.initial[msg.MessageID]; ok {
			return copyTask(&k.tasks[id].task), nil
		}
	}
	if k.lateAccept || k.lateAcceptAll {
		k.lateAccept = false
		p := fakeSend{agent, msg}
		k.pending, k.pendingAt = &p, k.now()
		return nil, fmt.Errorf("%w: response lost", kagent.ErrAmbiguous)
	}
	return k.accept(agent, msg)
}

// acceptPending persists the in-flight message, as a slow runtime's first
// save would.
func (k *fakeKagent) acceptPending() {
	k.mu.Lock()
	defer k.mu.Unlock()
	p := k.pending
	k.pending = nil
	if p == nil || k.now().Sub(k.pendingAt) >= reservation {
		return // kagent rejects a first save after its reservation
	}
	if _, err := k.accept(p.agent, p.msg); err != nil {
		panic(err)
	}
}

// expirePending drops the in-flight message, as kagent rejects a first save
// after its reservation expires.
func (k *fakeKagent) expirePending() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.pending = nil
}

func (k *fakeKagent) accept(agent kagent.AgentRef, msg kagent.Message) (*kagent.Task, error) {
	if k.dropSend {
		k.dropSend = false
		return nil, fmt.Errorf("%w: connection reset", kagent.ErrAmbiguous)
	}
	if k.placementWaits > 0 {
		k.placementWaits--
		return nil, kagent.ErrPlacementWait
	}
	if k.notAccepted > 0 {
		k.notAccepted--
		return nil, fmt.Errorf("%w: busy", kagent.ErrNotAccepted)
	}
	var ctxID string
	if msg.ContextID == "" {
		if id, ok := k.initial[msg.MessageID]; ok {
			return copyTask(&k.tasks[id].task), nil
		}
		k.nctx++
		ctxID = fmt.Sprintf("ctx-%d", k.nctx)
		k.contexts[ctxID] = agent
		k.sessions[ctxID] = &kagent.Session{ID: ctxID, ContextID: ctxID, AgentNamespace: agent.Namespace, AgentName: agent.Name, Creator: k.identity.PrincipalID(), State: kagent.RuntimeReady}
	} else {
		owner, ok := k.contexts[msg.ContextID]
		if !ok || owner != agent {
			return nil, fmt.Errorf("%w: context", kagent.ErrTaskNotFound)
		}
		// A task-opening message is accepted once per session.
		for _, id := range k.order {
			t := k.tasks[id]
			if t.task.ContextID == msg.ContextID && t.task.History[0].MessageID == msg.MessageID {
				return copyTask(&t.task), nil
			}
		}
		for _, t := range k.tasks {
			if t.task.ContextID == msg.ContextID && !kagent.Quiescent(t.task.Status.State) {
				return nil, fmt.Errorf("%w: session has a running task", kagent.ErrNotAccepted)
			}
		}
		if k.quiescing[msg.ContextID] {
			return nil, fmt.Errorf("%w: KAGENT_SEND_NOT_ACCEPTED", kagent.ErrNotAccepted)
		}
		ctxID = msg.ContextID
	}
	id := fmt.Sprintf("task-%d", len(k.order)+1)
	m := msg
	m.Role = "ROLE_USER" // as kagent.A2A.Send sets it
	m.ContextID = ctxID
	m.TaskID = id
	k.tasks[id] = &fakeTask{agent: agent, task: kagent.Task{
		ID: id, ContextID: ctxID, Status: kagent.TaskStatus{State: kagent.StateWorking},
		History: []*kagent.Message{&m},
	}}
	k.order = append(k.order, id)
	if msg.ContextID == "" {
		k.initial[msg.MessageID] = id
	}
	k.executions++
	if k.loseResponse {
		k.loseResponse = false
		return nil, fmt.Errorf("%w: response lost", kagent.ErrAmbiguous)
	}
	return copyTask(&k.tasks[id].task), nil
}

func (k *fakeKagent) GetTask(_ context.Context, agent kagent.AgentRef, id string) (*kagent.Task, error) {
	return k.readTask(agent, id, false)
}

func (k *fakeKagent) readTask(agent kagent.AgentRef, id string, metadata bool) (*kagent.Task, error) {
	k.mu.Lock()
	var hook func()
	if metadata && len(k.metadataHooks) > 0 {
		hook, k.metadataHooks = k.metadataHooks[0], k.metadataHooks[1:]
	} else if !metadata && len(k.getTaskHooks) > 0 {
		hook, k.getTaskHooks = k.getTaskHooks[0], k.getTaskHooks[1:]
	}
	k.mu.Unlock()
	if hook != nil {
		hook()
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.calls++
	if k.taskReadErr != nil {
		return nil, k.taskReadErr
	}
	t, ok := k.tasks[id]
	if !ok || t.agent != agent || t.gone {
		return nil, fmt.Errorf("%w: task", kagent.ErrTaskNotFound)
	}
	t.settle()
	return copyTask(&t.task), nil
}

func (k *fakeKagent) GetTaskMetadata(_ context.Context, agent kagent.AgentRef, id string) (*kagent.Task, error) {
	t, err := k.readTask(agent, id, true)
	if err != nil {
		return nil, err
	}
	return &kagent.Task{ID: t.ID, ContextID: t.ContextID, Status: t.Status}, nil
}

func (k *fakeKagent) ListTasks(_ context.Context, agent kagent.AgentRef, contextID, state, pageToken string) (*kagent.TaskPage, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.calls++
	k.listedStates = append(k.listedStates, state)
	if k.listErr != nil {
		return nil, k.listErr
	}
	if k.vanishCursor && pageToken != "" {
		delete(k.tasks, k.order[0])
		return &kagent.TaskPage{PageSize: 100}, nil // the upstream cursor subquery no longer finds a position
	}
	if contextID != "" {
		if owner, ok := k.contexts[contextID]; !ok || owner != agent {
			return nil, fmt.Errorf("%w: context", kagent.ErrTaskNotFound)
		}
	}
	var out []*kagent.Task
	for _, id := range k.order {
		t := k.tasks[id]
		if t == nil || t.gone {
			continue
		}
		t.settle()
		if t.agent == agent && (contextID == "" || t.task.ContextID == contextID) && (state == "" || t.task.Status.State == state) {
			c := copyTask(&t.task)
			c.History = nil
			c.Artifacts = nil
			out = append(out, c)
		}
	}
	if k.listPageSize > 0 {
		start, _ := strconv.Atoi(pageToken)
		end := min(start+k.listPageSize, len(out))
		next := ""
		if end < len(out) {
			next = strconv.Itoa(end)
		}
		if k.repeatPageToken {
			next = "0"
		}
		return &kagent.TaskPage{Tasks: out[start:end], TotalSize: len(out), PageSize: k.listPageSize, NextPageToken: next}, nil
	}
	return &kagent.TaskPage{Tasks: out, TotalSize: len(out), PageSize: 100}, nil
}

func (k *fakeKagent) CancelTask(_ context.Context, agent kagent.AgentRef, id string) (*kagent.Task, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.calls++
	if k.hung {
		return nil, errHung
	}
	t, ok := k.tasks[id]
	if !ok || t.agent != agent {
		return nil, fmt.Errorf("%w: task", kagent.ErrTaskNotFound)
	}
	if kagent.Terminal(t.task.Status.State) {
		return nil, errors.New("task not cancelable")
	}
	// Cancellation is asynchronous: the task still reports working now.
	t.cancelRequested = true
	return copyTask(&t.task), nil
}

func (k *fakeKagent) GetSession(_ context.Context, id string) (*kagent.Session, error) {
	if k.onSessionRead != nil {
		k.onSessionRead(id)
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.calls++
	if len(k.sessionErr) > 0 {
		err := k.sessionErr[0]
		k.sessionErr = k.sessionErr[1:]
		return nil, err
	}
	s, ok := k.sessions[id]
	if !ok {
		return nil, kagent.ErrSessionNotFound
	}
	c := *s
	return &c, nil
}

func (k *fakeKagent) RevertSession(_ context.Context, id string) (*kagent.Session, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.calls++
	k.reverts++
	if len(k.revertErr) > 0 {
		err := k.revertErr[0]
		k.revertErr = k.revertErr[1:]
		return nil, err
	}
	s, ok := k.sessions[id]
	if !ok {
		return nil, kagent.ErrSessionNotFound
	}
	delete(k.quiescing, id)
	if s.Crashed() {
		// Reverting fails the interrupted turn instead of replaying it.
		for _, t := range k.tasks {
			if t.task.ContextID == id && !kagent.Quiescent(t.task.Status.State) {
				t.task.Status = kagent.TaskStatus{State: kagent.StateFailed}
			}
		}
	}
	s.State, s.Operation, s.FailureReason = kagent.RuntimeReady, 5, ""
	c := *s
	return &c, nil
}

// ListSessions lists the sessions of agent two per page, in ID order.
func (k *fakeKagent) ListSessions(_ context.Context, agent kagent.AgentRef, pageToken string) ([]*kagent.Session, string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.calls++
	var ids []string
	for id := range k.sessions {
		if k.contexts[id] == agent {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	start := 0
	if pageToken != "" {
		start, _ = strconv.Atoi(pageToken)
	}
	var out []*kagent.Session
	for _, id := range ids[min(start, len(ids)):min(start+2, len(ids))] {
		c := *k.sessions[id]
		out = append(out, &c)
	}
	next := ""
	if start+2 < len(ids) {
		next = strconv.Itoa(start + 2)
	}
	return out, next, nil
}

// DeleteSession deletes a session without force: kagent refuses during a
// turn.
func (k *fakeKagent) DeleteSession(_ context.Context, id string) (*kagent.Session, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.calls++
	if k.hung {
		return nil, errHung
	}
	if len(k.deleteErr) > 0 {
		err := k.deleteErr[0]
		k.deleteErr = k.deleteErr[1:]
		return nil, err
	}
	s, ok := k.sessions[id]
	if !ok {
		return nil, kagent.ErrSessionNotFound
	}
	for _, t := range k.tasks {
		if t.task.ContextID == id && !kagent.Quiescent(t.task.Status.State) {
			return nil, errors.New("rpc error: code = FailedPrecondition desc = session has an active turn")
		}
	}
	delete(k.sessions, id)
	delete(k.contexts, id)
	k.deleted = append(k.deleted, id)
	c := *s
	c.State = kagent.RuntimeDeleting
	return &c, nil
}

// ForceDeleteSession deletes a session with force, as kagent v1.0.1 does:
// its active tasks end CANCELED and, with the session, can no longer be
// read. A deleted session answers NOT_FOUND.
func (k *fakeKagent) ForceDeleteSession(_ context.Context, id string) (*kagent.Session, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.calls++
	if k.forceErr != nil {
		return nil, k.forceErr
	}
	s, ok := k.sessions[id]
	if !ok {
		return nil, kagent.ErrSessionNotFound
	}
	for _, t := range k.tasks {
		if t.task.ContextID == id {
			if !kagent.Quiescent(t.task.Status.State) {
				t.task.Status = kagent.TaskStatus{State: kagent.StateCanceled}
			}
			t.gone = true
		}
	}
	delete(k.sessions, id)
	delete(k.contexts, id)
	k.forced = append(k.forced, id)
	c := *s
	c.State = kagent.RuntimeDeleted
	return &c, nil
}

// Forced lists the sessions ForceDeleteSession deleted.
func (k *fakeKagent) Forced() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]string(nil), k.forced...)
}

// Deleted lists the sessions DeleteSession deleted.
func (k *fakeKagent) Deleted() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]string(nil), k.deleted...)
}

// crash marks a session's runtime crashed; its running task keeps reporting
// working until a revert.
func (k *fakeKagent) crash(id string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	s := k.sessions[id]
	s.State, s.Operation, s.FailureReason = kagent.RuntimeFailed, kagent.OperationRevert, kagent.ReasonRuntimeCrashed
}

// expire deletes a session, as kagent's idle expiration does.
func (k *fakeKagent) expire(id string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.sessions, id)
	delete(k.contexts, id)
}

// finish ends a task with an agent reply, as the runtime would.
func (k *fakeKagent) finish(id, state, text string, usage map[string]any) {
	k.mu.Lock()
	defer k.mu.Unlock()
	t := k.tasks[id]
	reply := &kagent.Message{
		MessageID: id + "-reply", ContextID: t.task.ContextID, TaskID: id, Role: "ROLE_AGENT",
		Parts: []kagent.Part{{Text: text}},
	}
	if usage != nil {
		reply.Metadata = map[string]any{kagent.UsageMetadataKey: usage}
	}
	t.task.History = append(t.task.History, reply)
	t.task.Status = kagent.TaskStatus{State: state, Message: reply}
}

// tool adds a tool call or result as kagent's Codex harness records it:
// an artifact with one data part marked with its part type.
func (k *fakeKagent) tool(id, callID, partType string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	t := k.tasks[id]
	t.task.Artifacts = append(t.task.Artifacts, &kagent.Artifact{
		ArtifactID: fmt.Sprintf("%s-a%d", id, len(t.task.Artifacts)),
		Parts: []kagent.Part{{
			Data:     map[string]any{"id": callID, "name": "command_execution"},
			Metadata: map[string]any{kagent.PartTypeKey: partType},
		}},
	})
}

func (k *fakeKagent) say(id, text string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	t := k.tasks[id]
	t.task.History = append(t.task.History, &kagent.Message{
		MessageID: fmt.Sprintf("%s-m%d", id, len(t.task.History)), Role: "ROLE_AGENT",
		Parts: []kagent.Part{{Text: text}},
	})
}

func (k *fakeKagent) Sends() []fakeSend {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]fakeSend(nil), k.sends...)
}

func (k *fakeKagent) Executions() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.executions
}

func (k *fakeKagent) Calls() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.calls
}

func (k *fakeKagent) lastTask() string {
	k.t.Helper()
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.order) == 0 {
		k.t.Fatal("lastTask called before any task was accepted")
	}
	return k.order[len(k.order)-1]
}

func (k *fakeKagent) state(id string) string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.tasks[id].task.Status.State
}

func (f *fakeItsaplan) ApplyTriage(_ context.Context, id int64, r itsaplan.TriageRequest) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.boardRequests = append(f.boardRequests, r)
	if f.issueErr != nil {
		return "", f.issueErr
	}
	if f.boardDone[r.ActionID] {
		return "done", nil
	}
	if r.ReceiptOnly {
		return "observed", nil
	}
	is := f.issues[id]
	if is == nil || is.Identifier != r.Target {
		return "refused/target", nil
	}
	if is.UpdatedAt != r.UpdatedAt {
		return "stale", nil
	}
	if r.LocalRefusal != "" {
		return "refused/" + r.LocalRefusal, nil
	}
	if is.ColumnID == 3 {
		return "refused/open", nil
	}
	if is.AssigneeUserID != "" && is.DelegateUserID == nil {
		return "refused/human_owned", nil
	}
	switch r.Op {
	case "set_priority":
		if is.Priority != nil && *is.Priority == "urgent" {
			return "refused/urgent", nil
		}
		if r.Priority != "high" && r.Priority != "medium" && r.Priority != "low" {
			return "refused/priority_value", nil
		}
		if (is.Priority == nil && r.BeforePriority != "") || (is.Priority != nil && *is.Priority != r.BeforePriority) {
			return "refused/priority_snapshot", nil
		}
		if is.Priority != nil && *is.Priority == r.Priority {
			return "refused/priority_unchanged", nil
		}
		is.Priority = &r.Priority
		f.priorityWrites++
	case "move":
		if is.ColumnID != r.Column {
			return "refused/same_column", nil
		}
		is.Position = r.Position
	}
	if f.boardDone == nil {
		f.boardDone = map[string]bool{}
	}
	f.boardDone[r.ActionID] = true
	return "done", nil
}
