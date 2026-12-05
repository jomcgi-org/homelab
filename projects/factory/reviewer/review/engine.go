// invariant: HOME-175-1
// invariant: FACT-9
// invariant: FACT-10
// invariant: FACT-20
// Package review is the factory reviewer's loop. It polls each binding's
// open PRs into the base branch, keeps a `factory review` check run on every
// head, sends each new head to the binding's kagent reviewer agent,
// completes the check from the agent's findings and enqueues heads that pass
// with required CI green. Check runs hold review state; a private volume
// keeps goal replies for audit
// (projects/factory/ARCHITECTURE.md, "Merge authority"). It holds the
// reviewer App's token; the agent never sees it.
package review

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/connector/provenance"
	"github.com/jomcgi/homelab/projects/factory/reviewer/metrics"
)

// GitHub is the part of the GitHub client the reviewer uses.
type GitHub interface {
	GetPullRequest(ctx context.Context, repo string, number int) (*github.PullRequest, error)
	PullRequestAppComments(ctx context.Context, repo string, number int, author string, appID int64, limit int) ([]github.AppComment, int, bool, error)
	ListPullRequests(ctx context.Context, repo, base string) ([]github.PullRequest, bool, error)
	ListCheckRuns(ctx context.Context, repo, sha string, f github.CheckRunFilter) ([]github.CheckRun, error)
	CreateCheckRun(ctx context.Context, repo string, w github.CheckRunWrite) (*github.CheckRun, error)
	UpdateCheckRun(ctx context.Context, repo string, id int64, w github.CheckRunWrite) (*github.CheckRun, error)
	PullRequestSizeFiles(ctx context.Context, repo string, pr github.PullRequest) ([]github.PullRequestFile, error)
	PullRequestFiles(ctx context.Context, repo string, number int) ([]github.PullRequestFile, error)
	PullRequestHeads(ctx context.Context, repo string, number int, f github.CheckRunFilter) (*github.HeadHistory, error)
	PullRequestHeadsBefore(ctx context.Context, repo string, number int, f github.CheckRunFilter, before string) (*github.HeadHistory, error)
	PullRequestHeadsPage(ctx context.Context, repo string, number int, f github.CheckRunFilter, before string, last int) (*github.HeadHistory, error)
	PullRequestReviews(ctx context.Context, repo string, number int) ([]github.PullRequestReview, error)
	HeadRefActivity(ctx context.Context, repo, branch string) ([]github.RefActivity, error)
	HeadRefChangedAt(ctx context.Context, bindingRepo, repo, branch, head string) (time.Time, error)
	PullRequestReadySince(ctx context.Context, repo string, pr github.PullRequest, skipLabels []string) (time.Time, error)
	PullRequestCommits(ctx context.Context, repo string, number int, head string) ([]github.PullRequestCommit, error)
	PullRequestLabelEvents(ctx context.Context, repo string, number int) ([]github.LabelEvent, error)
	PullRequestCreationBoundary(ctx context.Context, repo string) (time.Time, error)
	PullRequestsUpdatedSince(ctx context.Context, repo string, since time.Time) ([]github.UpdatedPullRequest, bool, error)
	CommitPullRequests(ctx context.Context, repo, sha string) ([]github.PullRequest, bool, error)
	PullRequestReviewAcknowledgement(ctx context.Context, repo string, number int, nodeID string) (*github.ReviewAcknowledgement, error)
	PullRequestBodyProof(ctx context.Context, repo string, number int) (*github.BodyProof, error)
	PullRequestComments(ctx context.Context, repo string, number int) ([]github.Comment, error)
	CompareCommits(ctx context.Context, repo, base, head string) (*github.CommitComparison, error)
	CommitTree(ctx context.Context, repo, sha string) (string, error)
	MergeBase(ctx context.Context, repo, base, head string) (string, error)
	Statuses(ctx context.Context, repo, sha string) ([]github.Status, error)
	PullRequestQueue(ctx context.Context, repo string, number int) (*github.PullRequestQueue, error)
	EnqueuePullRequest(ctx context.Context, repo, nodeID, headSHA string) (string, error)
	MergeGroupHeads(ctx context.Context, repo, branch string) (map[string]bool, error)
	MergeQueueEntries(ctx context.Context, repo, branch string) ([]github.MergeQueueEntry, error)
	CitedPullRequest(ctx context.Context, repo string, number int) (*github.CitedPullRequest, error)
	RulesReader
}

// Tasks is the part of the kagent A2A client the reviewer uses.
type Tasks interface {
	Send(ctx context.Context, agent kagent.AgentRef, msg kagent.Message) (*kagent.Task, error)
	GetTask(ctx context.Context, agent kagent.AgentRef, taskID string) (*kagent.Task, error)
	CancelTask(ctx context.Context, agent kagent.AgentRef, taskID string) (*kagent.Task, error)
	// ListTasks lists one session's tasks, without history, before the
	// session is resumed.
	ListTasks(ctx context.Context, agent kagent.AgentRef, contextID, state, pageToken string) (*kagent.TaskPage, error)
}

// Quota reads the shared Codex grant before the reviewer sends work.
type Quota interface {
	Quota(context.Context) (github.QuotaReading, error)
}

// Check must succeed on a head before it is enqueued: a check run named
// Name from the GitHub App AppID, or a commit status with context Name set
// by the login StatusCreator.
type Check struct {
	Name          string
	AppID         int64
	StatusCreator string
}

// Binding is one repository whose PRs into BaseBranch the kagent Agent
// reviews, with its gates (see config.Binding).
type Binding struct {
	Runtime                *provenance.Runtime
	startupBefore          *time.Time
	closedScanDone         bool
	closedScanSince        time.Time
	closedScanAfter        time.Time
	queueRefreshAt         time.Time
	queuePRs               map[int]queuePollPR
	queueHeads             map[string]bool
	queueEntries           []github.MergeQueueEntry
	closedPages            map[int]string
	closedFinished         map[int]bool
	Name                   string
	Owner                  string
	Repo                   string
	BaseBranch             string
	Agent                  kagent.AgentRef
	RequiredChecks         []Check
	SkipLabels             []string
	AuthorApproved         bool
	ReviewAuthors          []string
	ReviewAfterChecks      bool
	EnqueueAuthors         []string
	HumanGatePaths         []string
	HumanGateLabels        []string
	HumanApprovers         []string
	TrustedCommenters      []string
	ItsaplanProject        string
	BranchPrefix           string
	TrustedItsaplanAuthors []string
	ContextDocs            []string
	GeneratedPaths         []string
	MaxDiffLines           int
	MaxDiffFiles           int
	// DeferAtReviewCap defers a factory PR's medium findings once the
	// connector marks the PR at its review-round cap (HOME-756). It stays
	// off until merge-time filing of deferred findings is live.
	DeferAtReviewCap bool
}

// Review-cap readings saved in State.ReviewCap (HOME-756).
const (
	capApplied    = "applied"
	capUnverified = "unverified"
)

// capCandidate reports a factory PR whose listed body has the connector's
// review-cap marker, on a binding that defers at the cap.
func capCandidate(b *Binding, pr github.PullRequest) bool {
	return b.DeferAtReviewCap && pr.Author == factoryAuthor && github.HasReviewCapMarker(pr.Body)
}

// reviewCap reads the connector's review-cap marker of a factory PR. The
// connector writes the PR body with the factory App; a coder's token cannot
// write PR bodies. So the marker counts (capApplied) only in a body the App
// wrote last, read with its editor in one query, on the head under review.
// A body anyone else edited is capUnverified, and the review keeps the
// normal verdict. A failed read returns "", so the poll can try again.
//
// invariant: HOME-756-1
func (e *Engine) reviewCap(ctx context.Context, b *Binding, pr github.PullRequest, l *slog.Logger) string {
	if !capCandidate(b, pr) {
		return ""
	}
	proof, err := e.gh.PullRequestBodyProof(ctx, b.repo(), pr.Number)
	if err != nil {
		e.ghError(ctx, l, b, "body_proof", err)
		return ""
	}
	if proof.HeadSHA != pr.HeadSHA || !proof.WrittenBy(factoryAuthor) || !github.HasReviewCapMarker(proof.Body) {
		l.WarnContext(ctx, "the review-cap marker is not in a body the factory App wrote last; the normal verdict applies", "editor", proof.Editor)
		return capUnverified
	}
	return capApplied
}

// capRecheck reports a failed review of a capped factory PR that did not read
// the cap: the connector marked the PR after this review began. The head is
// reviewed once more per process, so a failed read cannot loop.
func (e *Engine) capRecheck(b *Binding, pr github.PullRequest, run *github.CheckRun) bool {
	if run.Conclusion != ConclusionFailure || !capCandidate(b, pr) {
		return false
	}
	if st, ok := LoadState(run.Text); !ok || st.ReviewCap != "" {
		return false
	}
	key := headKey{b.Name, pr.HeadSHA}
	if e.capRechecked[key] {
		return false
	}
	if len(e.capRechecked) > maxGroups {
		clear(e.capRechecked)
	}
	e.capRechecked[key] = true
	return true
}

func (b *Binding) repo() string { return b.Owner + "/" + b.Repo }

func (b *Binding) skipped(pr *github.PullRequest) bool {
	if len(b.ReviewAuthors) > 0 && !containsFold(b.ReviewAuthors, pr.Author) {
		return true
	}
	for _, l := range pr.Labels {
		if containsFold(b.SkipLabels, l) {
			return true
		}
	}
	return false
}

func containsFold(list []string, s string) bool {
	return slices.ContainsFunc(list, func(x string) bool { return strings.EqualFold(x, s) })
}

// Config holds the reviewer's settings.
type Config struct {
	modelVerifierURL string // Loopback override for fixture tests.
	Runs             RunRecorder
	TaskPins         ReviewerTaskPins
	Itsaplan         Itsaplan
	MACSecret        func() (string, error) // The evidence MAC key's input; never log or publish it.
	Semgrep          *Semgrep
	CheckName        string
	AppID            int64
	Concurrency      int
	// TaskPoll spaces reads of a running task; Reissue spaces resends of a
	// message kagent has not taken, and retries of failed reads.
	TaskPoll time.Duration
	Reissue  time.Duration
	// Timeout bounds one attempt: its task's run from the send, and the
	// reads and sends before it.
	Timeout time.Duration
	// RetryBackoff spaces the attempts of one review after one ends without
	// a report; a review makes at most MaxAttempts.
	RetryBackoff time.Duration
	// MaxSends bounds the sends of one attempt's message that kagent does
	// not answer with a task. One final send follows DispatchWindow after
	// the last, once nothing sent earlier can still start, before the
	// attempt ends without a report.
	MaxSends int
	// DispatchWindow also bounds read-only observation of an unconfirmed
	// goal dispatch in its isolated session.
	DispatchWindow time.Duration
	// EnqueueBackoff spaces enqueue attempts for one head after a failure.
	EnqueueBackoff time.Duration
	// StarveAfter bounds how long priority order can hold a head back. A
	// head that has waited this long for a review starts before any
	// fresher head, whatever their priorities (HOME-1728).
	StarveAfter time.Duration
	// RuleIDs are scoped rule names that, with ContractRules, bound the rule
	// label of the findings metrics.
	RuleIDs  []string
	Bindings []Binding
	Now      func() time.Time
	// Comments, with CommentAuthor (the reviewer App's bot login), keeps one
	// comment on each PR showing its review; either unset posts none.
	Comments      Comments
	CommentAuthor string
	ModelChecks   bool
	// ReuseUnchangedTree keeps the earlier reviewed head's code review for a
	// head with the same tree (reuse.go), instead of starting a new task.
	ReuseUnchangedTree bool
	// HoldRulings reads the connector's Arbiter relax rulings on the goal
	// issue as trusted decisions for the criteria they name (hold_ruling.go).
	HoldRulings bool
	// Sessions reads kagent sessions, so a later head's review can resume
	// the session that reviewed the previous head; nil starts every review
	// in a fresh session.
	Sessions Sessions
	// Cleaner names each review's session after its PR and deletes the
	// sessions no review will resume (see sweep); nil keeps every session
	// until kagent's idle TTL.
	Cleaner SessionCleaner
	// Quota pauses dispatch while the shared Codex grant is exhausted.
	Quota Quota
	// GoalAudit persists private goal replies before their sessions are deleted.
	// Without it a goal check is unavailable.
	GoalAudit GoalAudit
	// GoalTasks recovers only the goal's own dispatch across restarts.
	GoalTasks GoalTasks
	// GoalSessions prepares an isolated session before a goal can be sent.
	GoalSessions GoalSessionCreator
	// Arbiter asks an independent agent about a head that weakens an
	// invariant and records its answer; nil is off. Observe mode: no verdict
	// reads the answer (arbiter.go). ArbiterAudit keeps its private records.
	Arbiter      *Arbiter
	ArbiterAudit ArbiterAudit
}

// Engine runs the reviewer.
type Engine struct {
	cfg   Config
	gh    GitHub
	tasks Tasks
	m     *metrics.Metrics
	log   *slog.Logger
	rules map[string]bool
	epoch string

	// modelSlot queues independent model checks: the sidecar runs one at a
	// time, so concurrent reviews wait here instead of on its busy reply.
	modelSlot chan struct{}

	mu             sync.Mutex
	inflight       map[headKey]*running
	parked         map[headKey]*parkedRoot // under mu
	pendingHolds   map[headKey]*github.CheckRun
	contexts       map[string]*heldContext
	rootScans      map[prKey]rootScan
	recoveries     map[prKey]recovery
	historyRetries map[historyKey]historyRetry
	wg             sync.WaitGroup
	// arb is the arbiter's bookkeeping (arbiter.go). No verdict reads it.
	arb arbiterState

	// heads (under mu) is each listed PR's head. commentMu serializes
	// comment writes and guards comments, the reviewer's comment on each PR
	// as last read or written, including absent comments and reached limits.
	heads     map[prKey]string
	commentMu sync.Mutex
	comments  map[prKey]*commentState
	// commentLimits is under mu. Optional comment I/O has its own worker;
	// neither the poller nor review workers wait on commentMu or that worker.
	commentLimits  map[prKey]bool
	commentQueueMu sync.Mutex
	commentQueue   []func()
	commentReplays map[prKey]int64 // Last check queued; failed writes clear it for retry.
	resolveRetries map[prKey]*resolveRetry
	commentWorker  bool
	commentWG      sync.WaitGroup

	// commitRefs (under mu) is the issue key each PR head's commit messages
	// name, "" for none.
	commitRefs map[string]string
	// goalRetries (under mu) counts the holds retryGoal granted each head.
	// A restart forgets them, which allows at most maxGoalRetries more.
	goalRetries map[headKey]int

	// Only the polling goroutine uses these.
	groups       map[string]string    // merge group commit: the conclusion of its review check
	enqueueAfter map[string]time.Time // repo#pr@sha: next enqueue attempt after a failure
	waiting      map[prKey]*waitingHead
	// capRechecked are the heads capRecheck sent for another review.
	capRechecked    map[headKey]bool
	readyCache      map[readyKey]readyEntry
	cleanupChecks   map[int64]cleanupCheck // Running probes by GitHub check run ID.
	cleanupQueue    []int64                // Oldest unserved request first, across bindings.
	cleanupRequests map[int64]cleanupRequest

	// Background cleanup and review dispatch have independent slot budgets.
	cleanupSlots chan struct{}

	// Under mu: the scheduling candidates left after the last poll.
	queueSnapshot QueueSnapshot

	// backlog (polling goroutine only) holds the heads that found every
	// review slot taken. A focused tick re-examines them when a slot frees.
	backlog map[headKey]bool
	// checksRead (under mu) holds the required-check results begin read
	// since the last observeStarved, so that pass reads no head twice.
	checksRead map[headKey]bool
	// starved (polling goroutine only) holds, by binding and PR, the heads
	// the last full pass counted as starved (observeStarved).
	starved map[string]map[int]starvedHead
	// freed (under mu) holds the heads whose review ended since the last
	// Freed read; slotFree signals that it is not empty.
	freed    map[string]bool
	slotFree chan struct{}

	// Under mu: each binding's last session sweep, and whether one runs.
	swept    map[string]time.Time
	sweeping map[string]bool
}

// headKey identifies a commit; its check needs unambiguous PR context.
type headKey struct {
	binding string
	sha     string
}

// waitingHead tracks uninterrupted eligibility for a PR head.
type waitingHead struct {
	sha        string
	since      time.Time
	observed   time.Time
	arrival    time.Time
	readySince time.Time
	held       bool
	unlisted   int
}

type heldContext struct {
	head, token      string
	labels           []string
	shared, recovery bool
}

type running struct {
	number int
	cancel context.CancelCauseFunc
	done   chan struct{}
	// unlisted counts the complete listings in a row that left out both
	// the head and the PR.
	unlisted int
}

// closedAfter is how many complete listings in a row must leave out a PR
// before its review is cancelled as closed: a PR that closes between two
// page reads shifts the next one off both pages.
const closedAfter = 2

// invariant: HOME-423-1
var (
	errPriorStateUnread = errors.New("could not read prior review state")
	errSuperseded       = errors.New("a newer head of the PR superseded this one")
	errClosed           = errors.New("the PR closed or no longer targets the base branch")
	errDuplicateHead    = errors.New("multiple ready PRs share this head")
)

// New builds an engine, filling unset settings with defaults.
func New(cfg Config, gh GitHub, tasks Tasks, m *metrics.Metrics, log *slog.Logger) *Engine {
	if cfg.CheckName == "" {
		cfg.CheckName = "factory review"
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 2
	}
	if cfg.TaskPoll <= 0 {
		cfg.TaskPoll = 15 * time.Second
	}
	if cfg.Reissue <= 0 {
		cfg.Reissue = 15 * time.Second
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 45 * time.Minute
	}
	if cfg.RetryBackoff <= 0 {
		cfg.RetryBackoff = 5 * time.Minute
	}
	if cfg.MaxSends <= 0 {
		cfg.MaxSends = 20
	}
	if cfg.DispatchWindow <= 0 {
		// The send's timeout, kagent's two-minute dispatch reservation and
		// 30 s of clock skew, as the connector waits.
		cfg.DispatchWindow = kagent.DefaultTimeout + 2*time.Minute + 30*time.Second
	}
	if cfg.Arbiter != nil && cfg.Arbiter.Timeout <= 0 {
		cfg.Arbiter.Timeout = 15 * time.Minute
	}
	if cfg.EnqueueBackoff <= 0 {
		cfg.EnqueueBackoff = 5 * time.Minute
	}
	if cfg.StarveAfter <= 0 {
		cfg.StarveAfter = DefaultStarveAfter
	}
	if cfg.Semgrep != nil && cfg.Semgrep.Wait <= 0 {
		copy := *cfg.Semgrep
		copy.Wait = 10 * time.Minute
		cfg.Semgrep = &copy
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	cfg.Bindings = append([]Binding(nil), cfg.Bindings...)
	for i := range cfg.Bindings {
		b := &cfg.Bindings[i]
		b.startupBefore = nil
		b.closedScanDone = false
		b.closedScanAfter = time.Time{}
		b.closedPages = make(map[int]string)
		b.closedFinished = make(map[int]bool)
		b.closedScanSince = cfg.Now().Add(-24 * time.Hour)
		if b.MaxDiffLines <= 0 {
			b.MaxDiffLines = 2500
		}
		if b.MaxDiffFiles <= 0 {
			b.MaxDiffFiles = 150
		}
	}
	if m == nil {
		m = metrics.New(nil)
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	rules := map[string]bool{}
	for _, r := range append(append([]string(nil), ContractRules...), cfg.RuleIDs...) {
		rules[strings.ToLower(r)] = true
	}
	return &Engine{
		cfg: cfg, gh: gh, tasks: tasks, m: m, log: log, rules: rules, epoch: rand.Text(),
		cleanupRequests: make(map[int64]cleanupRequest), cleanupChecks: make(map[int64]cleanupCheck), cleanupSlots: make(chan struct{}, cfg.Concurrency),
		inflight: map[headKey]*running{}, parked: map[headKey]*parkedRoot{}, pendingHolds: map[headKey]*github.CheckRun{}, contexts: map[string]*heldContext{}, recoveries: map[prKey]recovery{}, rootScans: map[prKey]rootScan{},
		groups: map[string]string{}, enqueueAfter: map[string]time.Time{}, waiting: map[prKey]*waitingHead{}, capRechecked: map[headKey]bool{},
		heads: map[prKey]string{}, comments: map[prKey]*commentState{}, commentLimits: map[prKey]bool{}, commentReplays: map[prKey]int64{},
		swept: map[string]time.Time{}, sweeping: map[string]bool{},
		backlog: map[headKey]bool{}, freed: map[string]bool{}, slotFree: make(chan struct{}, 1), checksRead: map[headKey]bool{}, starved: map[string]map[int]starvedHead{},
		modelSlot: make(chan struct{}, 1),
	}
}

// Run polls every poll until ctx ends, then waits for running reviews to
// return. A review that shutdown interrupts leaves its check run in
// progress, and the next process re-attaches to it.
func (e *Engine) Run(ctx context.Context, poll time.Duration) error {
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		e.Tick(ctx)
		select {
		case <-ctx.Done():
			e.Wait()
			return ctx.Err()
		case <-t.C:
		}
	}
}

// Wait drains reviews and their optional comment writes after polling stops.
func (e *Engine) Wait() {
	e.wg.Wait()
	e.commentWG.Wait()
	// A root whose check state holds it is not exported here: the next
	// process continues the same root span (restoreRoot).
	e.endParked(func(p *parkedRoot) bool { return !p.usage.persisted }, "interrupted")
	e.mu.Lock()
	clear(e.parked)
	e.mu.Unlock()
}
