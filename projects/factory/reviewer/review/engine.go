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
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/jomcgi/homelab/projects/factory/connector/dispatch"
	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/connector/provenance"
	"github.com/jomcgi/homelab/projects/factory/reviewer/config"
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

// retainGate carries PR facts across cached heads without importing approval.
func (e *Engine) retainGate(b *Binding, pr github.PullRequest, g *Gate, fresh bool) (*Gate, bool) {
	if g == nil {
		g = &Gate{ObservedLabels: gateLabels(b, pr.Labels)}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	key := fmt.Sprintf("%s#%d", b.Name, pr.Number)
	m := e.contexts[key]
	if m == nil {
		m = &heldContext{head: pr.HeadSHA, token: g.ContextToken, labels: append([]string(nil), g.Labels...), shared: g.SharedHead, recovery: g.RecoveryEpoch != ""}
		e.contexts[key] = m
	}
	headChanged := m.head != pr.HeadSHA && (m.shared || m.recovery || len(m.labels) > 0)
	changed := fresh || headChanged
	for _, label := range g.Labels {
		if !slices.Contains(m.labels, label) {
			m.labels = append(m.labels, label)
			changed = true
		}
	}
	changed = changed || (g.SharedHead && !m.shared) || (g.RecoveryEpoch != "" && !m.recovery)
	m.shared, m.recovery, m.head = m.shared || g.SharedHead, m.recovery || g.RecoveryEpoch != "", pr.HeadSHA
	if changed && (m.shared || m.recovery || len(m.labels) > 0) {
		m.token = rand.Text()
	}
	if m.token == "" || g.ContextToken == m.token {
		return g, false
	}
	imported := (m.shared && !g.SharedHead) || (m.recovery && g.RecoveryEpoch == "") || slices.ContainsFunc(m.labels, func(l string) bool { return !slices.Contains(g.Labels, l) })
	g.Labels, g.SharedHead, g.ContextToken = append([]string(nil), m.labels...), m.shared, m.token
	if !fresh || headChanged || imported {
		g.RecoveryEpoch, g.RecoveryPR, m.recovery = e.epoch, pr.Number, true
		g.resetApproval(e.cfg.Now())
	}
	return g, true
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

// Focus names the PRs that a wakeup re-examines: PR numbers and head SHAs.
type Focus struct {
	PRs   map[int]bool
	Heads map[string]bool
}

func (f *Focus) covers(pr github.PullRequest) bool {
	return f == nil || f.PRs[pr.Number] || f.Heads[pr.HeadSHA]
}

// Empty reports a Focus that names nothing.
func (f Focus) Empty() bool { return len(f.PRs) == 0 && len(f.Heads) == 0 }

// Tick polls every binding once. Reviews it starts run in the background
// under ctx.
func (e *Engine) Tick(ctx context.Context) { e.tick(ctx, nil) }

// Reconcile is a Tick that reports whether it read every PR, so a caller
// can advance a checkpoint past the changes it covered.
func (e *Engine) Reconcile(ctx context.Context) bool { return e.tick(ctx, nil) }

// OpenPRs lists the open PR numbers of every binding, newest first, for a
// reconcile in chunks: after a restart the PRs most likely waiting on a
// review are reread first. ok is false when a listing failed or was
// incomplete.
func (e *Engine) OpenPRs(ctx context.Context) (numbers []int, ok bool) {
	ok = true
	for i := range e.cfg.Bindings {
		b := &e.cfg.Bindings[i]
		prs, complete, err := e.gh.ListPullRequests(ctx, b.repo(), b.BaseBranch)
		if err != nil || !complete {
			ok = false
			continue
		}
		for _, pr := range prs {
			numbers = append(numbers, pr.Number)
		}
	}
	slices.Sort(numbers)
	numbers = slices.Compact(numbers)
	slices.Reverse(numbers)
	return numbers, ok
}

// TickFocus is a Tick that re-examines only the focused PRs. It still lists
// the open PRs, so shared heads and closed PRs are seen, but it reads no
// other PR's review state. Merge groups of other PRs get no conclusion. It
// reports whether every focused PR was read.
func (e *Engine) TickFocus(ctx context.Context, f Focus) bool {
	if f.Empty() {
		return true
	}
	return e.tick(ctx, &f)
}

func (e *Engine) tick(ctx context.Context, focus *Focus) bool {
	e.keepRoot(ctx)
	e.pruneArbiter()
	now := e.cfg.Now()
	// A root that its check state records waits for that check instead
	// (endSuperseded).
	e.endParked(func(p *parkedRoot) bool { return now.Sub(p.since) > parkedLimit && !p.usage.persisted }, "abandoned")
	snapshot := QueueSnapshot{ObservedAt: now.UTC(), Complete: true, Waiting: []QueueEntry{}, QuotaHeld: []QueueEntry{}}
	observed := map[queuePR]bool{}
	unreadQueue := make(map[string]map[int]bool)
	for i := range e.cfg.Bindings {
		if ctx.Err() != nil {
			return false
		}
		e.tickBinding(ctx, &e.cfg.Bindings[i], &snapshot, focus, observed, unreadQueue)
	}
	e.startCleanupProbes(ctx)
	if focus != nil {
		// A partial pass replaces only its own PRs' queue entries, so a
		// reconcile in chunks builds the whole queue after a restart.
		e.mu.Lock()
		e.queueSnapshot = mergeSnapshot(e.queueSnapshot, snapshot, focus, observed, unreadQueue)
		e.mu.Unlock()
		return snapshot.Complete
	}
	e.mu.Lock()
	e.queueSnapshot = snapshot
	e.mu.Unlock()
	// The worker may discover a comment limit after a check was completed.
	// Refresh its notice only after every binding's merge groups reconcile.
	e.noteCommentLimits(ctx)
	return snapshot.Complete
}

type cleanupRequest struct {
	b        *Binding
	pr       github.PullRequest
	ref      *SessionRef
	attempt  int
	eligible bool // The check requested cleanup in this poll.
}

type cleanupCheck struct {
	binding string
	cancel  context.CancelFunc
	result  <-chan bool
}

type candidate struct {
	pr  github.PullRequest
	run *github.CheckRun
}

func (e *Engine) tickBinding(ctx context.Context, b *Binding, snapshot *QueueSnapshot, focus *Focus, observed map[queuePR]bool, unreadQueue map[string]map[int]bool) {
	repo := b.repo()
	bl := e.log.With("binding", b.Name, "repo", repo)
	if b.startupBefore == nil {
		boundary, err := e.gh.PullRequestCreationBoundary(ctx, repo)
		if err != nil {
			e.ghError(ctx, bl, b, "creation_boundary", err)
			snapshot.Complete = false
			e.mergeGroups(ctx, b, nil, nil, nil)
			return
		}
		b.startupBefore = &boundary
	}
	if focus == nil {
		// observeStarved reuses only the check reads of this full pass.
		e.mu.Lock()
		e.checksRead = map[headKey]bool{}
		e.mu.Unlock()
	}
	prs, complete, err := e.gh.ListPullRequests(ctx, repo, b.BaseBranch)
	if err != nil {
		e.ghError(ctx, bl, b, "list_pulls", err)
		snapshot.Complete = false
		e.mergeGroups(ctx, b, nil, nil, nil)
		return
	}
	if !complete {
		snapshot.Complete = false
		bl.WarnContext(ctx, "the open PR listing is longer than the client reads; PRs past it are not reviewed this poll", "listed", len(prs))
	}
	e.supersede(b, prs, complete)
	e.endSuperseded(ctx, b, prs, complete)
	e.recoverRoots(ctx, b, prs, complete)
	if !b.closedScanDone && !e.cfg.Now().Before(b.closedScanAfter) {
		b.closedScanDone = e.endClosedReviews(ctx, b)
	}
	e.noteHeads(b, prs, complete)
	e.sweepSessions(ctx, b, prs, complete, bl)
	e.noteWaiting(b, prs, complete)
	counts, labels := readyHeads(b, prs)
	scan := e.recoveryScan(b, prs)

	var attach, start []candidate
	reviews := map[int]*github.CheckRun{}
	// unknown lists PRs whose review state this poll could not read. Their
	// merge groups get no conclusion this poll (HOME-751).
	unknown := map[int]bool{}
	// A complete listing accounts for closed and ineligible PRs too. Mark
	// candidates unread until their queue disposition has been evaluated.
	unreadPRs := make(map[int]bool)
	if focus != nil && complete {
		unreadQueue[repo] = unreadPRs
		for _, pr := range prs {
			if focus.covers(pr) && pr.BaseRef == b.BaseBranch && pr.HeadSHA != "" && !pr.Draft {
				unreadPRs[pr.Number] = true
			}
		}
	}
	heldHeads := map[string]*github.CheckRun{}
	for _, pr := range prs {
		if focus != nil && focus.Heads[pr.HeadSHA] {
			observed[queuePR{repo, pr.Number}] = true
		}
		if pr.BaseRef != b.BaseBranch || pr.HeadSHA == "" || pr.Draft {
			continue
		}
		if !focus.covers(pr) {
			// This pass read nothing about the PR: its merge group waits.
			unknown[pr.Number] = true
			continue
		}
		if !complete || counts[pr.HeadSHA] > 1 || e.pendingHold(headKey{b.Name, pr.HeadSHA}) != nil {
			if w := e.waiting[prKey{b.Name, pr.Number}]; w != nil {
				w.held = true
			}
			e.retainGate(b, pr, &Gate{SharedHead: true, Labels: labels[pr.HeadSHA]}, false)
			cur, held := heldHeads[pr.HeadSHA]
			if !held {
				// Await the worker so it cannot overwrite the hold.
				if !e.stopSharedHead(ctx, b, pr.HeadSHA) {
					// Earlier candidates have not reached scheduling yet.
					for _, c := range append(attach, start...) {
						unreadPRs[c.pr.Number] = true
					}
					snapshot.Complete = false
					return
				}
				if run, err := e.reviewCheck(ctx, b, pr.HeadSHA); err == nil {
					cur = e.holdSharedHead(ctx, b, pr, run, labels[pr.HeadSHA])
				}
				heldHeads[pr.HeadSHA] = cur
			}
			delete(unreadPRs, pr.Number)
			reviews[pr.Number] = cur
			e.replayComment(ctx, b, pr, cur)
			continue
		}
		if w := e.waiting[prKey{b.Name, pr.Number}]; w != nil && w.held {
			w.observed = e.cfg.Now()
			w.since, w.readySince, w.held = w.observed, w.observed, false
		}
		if b.skipped(&pr) || e.isRunning(headKey{b.Name, pr.HeadSHA}) {
			delete(unreadPRs, pr.Number)
			delete(e.waiting, prKey{b.Name, pr.Number})
			continue
		}
		run, err := e.reviewCheck(ctx, b, pr.HeadSHA)
		if err != nil {
			snapshot.Complete = false
			reviews[pr.Number] = nil // Unknown approval must not authorize a queued group.
			unknown[pr.Number] = true
			continue
		}
		delete(unreadPRs, pr.Number)
		reviews[pr.Number] = run
		revoked, trigger, unread := e.decisionsChanged(ctx, b, pr, run)
		foreign := run != nil && run.ExternalID != MessageID(repo, pr.Number, pr.HeadSHA)
		recovered := e.recoverPR(ctx, b, pr, scan)
		switch {
		case !recovered && (sharedHeadHeld(run) || !foreign):
			unreadPRs[pr.Number] = true
			snapshot.Complete = false
			reviews[pr.Number] = nil // An unconfirmed context must not authorize a queued group.
			unknown[pr.Number] = true
		case sharedHeadHeld(run):
			// A resolved duplicate needs its remaining PR reviewed afresh.
			start = append(start, candidate{pr, run})
		case foreign:
			// A replacement PR cannot inherit an earlier PR's unknown holds.
			if run.Status != "completed" {
				e.cancelTask(ctx, b, RecordedTask(run.Summary).ID, e.prLog(b, pr))
			}
			reviews[pr.Number] = e.holdSharedHead(ctx, b, pr, run, labels[pr.HeadSHA])
			if reviews[pr.Number] != nil && recovered {
				start = append(start, candidate{pr, reviews[pr.Number]})
			}
		case run == nil || (run.Status == "completed" && run.Conclusion == ConclusionCancelled):
			// A cancelled review is no review: the head is current again.
			start = append(start, candidate{pr, nil})
		case run.Status != "completed":
			delete(e.waiting, prKey{b.Name, pr.Number})
			attach = append(attach, candidate{pr, run})
		case unread:
			unreadPRs[pr.Number] = true
			snapshot.Complete = false
			reviews[pr.Number] = nil // An unconfirmed decision must not let a pass enqueue.
			unknown[pr.Number] = true
		case revoked:
			// Joe edited or deleted a decision this review relied on: withdraw
			// the pass, and review the head again until a review runs. Its
			// State keeps the decisions, so every poll retries.
			if run.Conclusion == ConclusionSuccess {
				updated, err := e.updateReviewVerdict(ctx, b, run.ID, github.CheckRunWrite{
					Status: "completed", Conclusion: ConclusionFailure,
					Output: &github.CheckRunOutput{
						Title:   "Joe's decision changed",
						Summary: "A decision of Joe's that this review relied on was edited or deleted. A new review of this head is required before it can pass.",
						Text:    run.Text,
					},
				})
				if err != nil {
					e.ghError(ctx, e.prLog(b, pr), b, "update_check", err)
				} else {
					run = updated
				}
			}
			reviews[pr.Number] = nil
			start = append(start, candidate{pr, run})
		case trigger > 0:
			// invariant: HOME-193-1
			// Persist the consumed comment with the new check, so scheduling
			// retries remain possible until a slot and check actually exist.
			next := *run
			st, _ := LoadState(run.Text)
			st.DecisionComment = trigger
			next.Text = encodeState(st)
			start = append(start, candidate{pr, &next})
		case e.capRecheck(b, pr, run):
			// HOME-756: the connector marked the PR at its review cap after
			// this failed review; review the head again with the cap.
			reviews[pr.Number] = nil
			start = append(start, candidate{pr, run})
		case e.semgrepChanged(ctx, b, pr, run):
			// Withdraw a stale pass even when all review slots are occupied.
			if run.Conclusion == ConclusionSuccess {
				st, _ := LoadState(run.Text)
				st.Semgrep = nil                     // A new review stays required if the scan changes back.
				st.TaskID = e.sourceTask(b, run, st) // The new summary drops a legacy task reference.
				updated, err := e.updateReviewVerdict(ctx, b, run.ID, github.CheckRunWrite{
					Status: "completed", Conclusion: ConclusionFailure,
					Output: &github.CheckRunOutput{Title: "Semgrep evidence changed", Summary: "Semgrep evidence changed on this head. A new review is required before it can pass.", Text: encodeState(st)},
				})
				if err != nil {
					e.ghError(ctx, e.prLog(b, pr), b, "update_check", err)
				} else {
					run = updated
				}
			}
			reviews[pr.Number] = nil
			start = append(start, candidate{pr, run})
		default:
			cur, pending, ready := e.reconcileIssues(ctx, b, pr, run)
			reviews[pr.Number] = cur
			if pending {
				if ready && cur != nil {
					start = append(start, candidate{pr, cur})
				}
				continue
			}
			delete(e.waiting, prKey{b.Name, pr.Number})
			cur, held := e.reconcileGate(ctx, b, pr, cur)
			// A failed write returns nil; do not refetch the stale pass.
			reviews[pr.Number] = cur
			if !held && cur != nil && cur.Conclusion == ConclusionSuccess {
				var unread bool
				reviews[pr.Number], unread = e.maybeEnqueue(ctx, b, pr, cur)
				unknown[pr.Number] = unread
			}
			e.replayComment(ctx, b, pr, reviews[pr.Number])
		}
	}
	// Stop cleanup for checks that are no longer candidates on this binding.
	pending := make(map[int64]bool, len(attach))
	for _, c := range attach {
		pending[c.run.ID] = true
	}
	for id, req := range e.cleanupRequests {
		if req.b.Name == b.Name && !pending[id] && focus.covers(req.pr) {
			delete(e.cleanupRequests, id)
		}
	}
	for id, check := range e.cleanupChecks {
		if check.binding == b.Name && !pending[id] && focus == nil {
			check.cancel()
			select {
			case <-check.result:
				delete(e.cleanupChecks, id)
			default:
			}
		}
	}
	e.dateWaiting(ctx, b, start)
	priorities, verified := e.reviewPriorities(ctx, b, start)
	snapshot.Complete = snapshot.Complete && verified
	e.prioritize(b, start, priorities)
	// Reviews already in progress (after a restart) go before new heads.
	prioritizeResumed(b, attach)
	waiting := append(attach, start...)
	for k := range e.backlog {
		if k.binding == b.Name && (focus == nil || focus.Heads[k.sha]) {
			delete(e.backlog, k)
		}
	}
	if focus != nil {
		for _, c := range waiting {
			delete(e.backlog, headKey{b.Name, c.pr.HeadSHA})
		}
	}
	for i, c := range waiting {
		full, quotaHeld, incomplete := e.begin(ctx, b, c.pr, c.run)
		if incomplete {
			unreadPRs[c.pr.Number] = true
			snapshot.Complete = false
		}
		if !full {
			if quotaHeld {
				snapshot.QuotaHeld = append(snapshot.QuotaHeld, QueueEntry{
					Repository: repo, PullRequest: c.pr.Number, Head: c.pr.HeadSHA,
				})
			}
			continue
		}
		bl.DebugContext(ctx, "review slots full", "waiting", len(waiting)-i)
		for j, queued := range waiting[i:] {
			if e.isRunning(headKey{b.Name, queued.pr.HeadSHA}) {
				continue
			}
			e.backlog[headKey{b.Name, queued.pr.HeadSHA}] = true
			entry := QueueEntry{
				Repository: repo, PullRequest: queued.pr.Number, Head: queued.pr.HeadSHA,
				Resume: i+j < len(attach), Priority: priorities[queued.pr.Number],
			}
			if j > 0 && quotaRecorded(queued) {
				unreadPRs[queued.pr.Number] = true
				// Capacity stopped this pass before checking this head's quota.
				snapshot.Complete = false
				continue
			}
			entry.Position = len(snapshot.Waiting) + 1
			snapshot.Waiting = append(snapshot.Waiting, entry)
		}
		break
	}
	if focus == nil {
		e.observeStarved(ctx, b, start)
	} else {
		e.refreshStarved(b)
	}
	e.mergeGroups(ctx, b, prs, reviews, unknown)
}

// observeStarved sets the starvation gauges from a full poll's starts: heads
// with no running review that have waited StarveAfter or longer and, when
// the binding reviews after checks, have green required checks. The wait
// counts from the head's push or ready time, as the start order does.
// Ordering lets such a head take the next free slot, so the gauges stay at
// zero unless that cannot happen. A head that begin checked this poll is
// not read again. Focused passes between full passes only drop heads
// (refreshStarved).
func (e *Engine) observeStarved(ctx context.Context, b *Binding, start []candidate) {
	now := e.cfg.Now()
	starved := map[int]starvedHead{}
	e.mu.Lock()
	read := e.checksRead
	e.checksRead = map[headKey]bool{}
	e.mu.Unlock()
	for _, c := range start {
		key := headKey{b.Name, c.pr.HeadSHA}
		w := e.waiting[prKey{b.Name, c.pr.Number}]
		if w == nil || w.since.IsZero() || e.isRunning(key) {
			continue
		}
		wait := now.Sub(w.since)
		if wait < e.cfg.StarveAfter {
			continue
		}
		if b.ReviewAfterChecks {
			// Reuse this poll's read from begin; read only heads it did not reach.
			green, ok := read[key]
			if !ok {
				var err error
				green, err = e.requiredGreen(ctx, b, c.pr.HeadSHA, e.prLog(b, c.pr))
				if err != nil {
					continue
				}
			}
			if !green {
				continue
			}
		}
		starved[c.pr.Number] = starvedHead{sha: c.pr.HeadSHA, since: w.since}
	}
	e.starved[b.Name] = starved
	e.setStarved(b)
}

// starvedHead is a head that the last full pass counted as starved.
type starvedHead struct {
	sha   string
	since time.Time
}

// refreshStarved updates the gauges between full passes, which in webhook
// mode run about once an hour. It drops a counted head once its review runs
// or its PR moved to another head, stopped waiting or closed. A head that
// starves between full passes is counted at the next full pass.
func (e *Engine) refreshStarved(b *Binding) {
	for number, h := range e.starved[b.Name] {
		w := e.waiting[prKey{b.Name, number}]
		if w == nil || w.sha != h.sha || e.isRunning(headKey{b.Name, h.sha}) {
			delete(e.starved[b.Name], number)
		}
	}
	e.setStarved(b)
}

func (e *Engine) setStarved(b *Binding) {
	now := e.cfg.Now()
	oldest := time.Duration(0)
	for _, h := range e.starved[b.Name] {
		oldest = max(oldest, now.Sub(h.since))
	}
	e.m.StarvedHeads.WithLabelValues(b.Name).Set(float64(len(e.starved[b.Name])))
	e.m.OldestStarvedSeconds.WithLabelValues(b.Name).Set(oldest.Seconds())
}

// quotaRecorded reports the pause recorded on this head's current check.
func quotaRecorded(c candidate) bool {
	return c.run != nil && !RecordedTask(c.run.Summary).QuotaSince.IsZero()
}

// readyHeads includes skipped PRs, which must not borrow a shared head's pass.
func readyHeads(b *Binding, prs []github.PullRequest) (map[string]int, map[string][]string) {
	counts := map[string]int{}
	labels := map[string][]string{}
	for _, pr := range prs {
		if pr.BaseRef == b.BaseBranch && pr.HeadSHA != "" && !pr.Draft {
			counts[pr.HeadSHA]++
			labels[pr.HeadSHA] = append(labels[pr.HeadSHA], gateLabels(b, pr.Labels)...)
		}
	}
	for head, ls := range labels {
		sort.Strings(ls)
		labels[head] = slices.Compact(ls)
	}
	return counts, labels
}

func sharedHeadHeld(run *github.CheckRun) bool {
	return run != nil && run.Status == "completed" && run.Conclusion == ConclusionFailure && strings.Contains(run.Summary, duplicateHeadMarker)
}

func sharedHeadOutcome(prev *github.CheckRun, labels []string, now time.Time) Outcome {
	o := Outcome{Conclusion: ConclusionFailure, Output: github.CheckRunOutput{
		Title: "Unambiguous PR context required",
		Summary: "This commit has duplicate PRs, an incomplete PR listing, or a review belonging to another PR. Close, draft or move duplicates; the listing must be complete. " +
			"The remaining PR will receive a new review and require fresh human approval.\n\n" + duplicateHeadMarker + "\n\n" + gateOnlyMarker,
	}, Comment: &CommentUpdate{Verdict: VerdictHold, Headline: "Another ready PR shares this commit", Note: "Close, draft or move the duplicate."}}
	var st State
	if prev != nil {
		st, _ = LoadState(prev.Text) // Keep prior findings available to a later head.
	}
	if st.Gate == nil {
		st.Gate = &Gate{}
	}
	st.Gate.SharedHead = true
	for _, label := range labels {
		if !slices.Contains(st.Gate.Labels, label) {
			st.Gate.Labels = append(st.Gate.Labels, label)
			st.Gate.resetApproval(now)
		}
	}
	o.Output.Text = encodeState(st)
	o.Output.Summary = keepEnqueueHistory(o.Output.Summary, prev)
	return o
}

// stopSharedHead also waits for any check write already in progress.
func (e *Engine) stopSharedHead(ctx context.Context, b *Binding, sha string) bool {
	e.mu.Lock()
	r := e.inflight[headKey{b.Name, sha}]
	if r != nil {
		r.cancel(errDuplicateHead)
	}
	e.mu.Unlock()
	if r != nil {
		select {
		case <-r.done:
		case <-ctx.Done():
			return false
		}
	}
	return true
}

func (e *Engine) holdSharedHead(ctx context.Context, b *Binding, pr github.PullRequest, prev *github.CheckRun, labels []string) *github.CheckRun {
	key := headKey{b.Name, pr.HeadSHA}
	pending := e.pendingHold(key)
	if pending != nil {
		prev = pending
	}
	now := e.cfg.Now().UTC()
	o := sharedHeadOutcome(prev, labels, now)
	previous := ""
	if prev != nil {
		previous = prev.Text
	}
	o.Output.Text = recordComment(o.Output.Text, previous, pr.HeadSHA, o.Comment)
	if pending == nil && sharedHeadHeld(prev) && o.Output.Text == prev.Text {
		return prev
	}
	run, err := e.createReviewVerdict(ctx, b, github.CheckRunWrite{
		Name: e.cfg.CheckName, HeadSHA: pr.HeadSHA, ExternalID: MessageID(b.repo(), pr.Number, pr.HeadSHA),
		Status: "completed", Conclusion: o.Conclusion, StartedAt: &now, CompletedAt: &now, Output: &o.Output,
	})
	if err != nil {
		e.ghError(ctx, e.prLog(b, pr), b, "create_check", err)
		// Revoke an existing pass even if creating its replacement failed.
		if prev != nil && prev.ID > 0 {
			run, err = e.updateReviewVerdict(ctx, b, prev.ID, github.CheckRunWrite{
				Status: "completed", Conclusion: o.Conclusion, CompletedAt: &now, Output: &o.Output,
			})
		}
		if err != nil {
			e.rememberHold(key, prev, o)
			return nil
		}
	}
	e.mu.Lock()
	delete(e.pendingHolds, key)
	e.mu.Unlock()
	trace.SpanFromContext(ctx).SetAttributes(attribute.String("review.verdict", o.Conclusion))
	e.queueCompletedComment(ctx, b, pr, run, o.Output.Text, o.Comment)
	return run
}

func (e *Engine) pendingHold(key headKey) *github.CheckRun {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.pendingHolds[key]
}

// Pending intent fences this process; startup recovery fences after a restart.
func (e *Engine) rememberHold(key headKey, prev *github.CheckRun, o Outcome) {
	run := &github.CheckRun{HeadSHA: key.sha}
	if prev != nil {
		*run = *prev
	}
	run.Status, run.Conclusion = "completed", o.Conclusion
	run.Summary, run.Text = o.Output.Summary, o.Output.Text
	e.mu.Lock()
	e.pendingHolds[key] = run
	e.mu.Unlock()
}

// prioritizeResumed keeps the existing order of in-progress checks ahead of
// new starts. Running workers keep their slots without passing through it.
func prioritizeResumed(b *Binding, attach []candidate) {
	sort.SliceStable(attach, func(i, j int) bool {
		pi, pj := attach[i].pr, attach[j].pr
		ei, ej := containsFold(b.EnqueueAuthors, pi.Author), containsFold(b.EnqueueAuthors, pj.Author)
		if ei != ej {
			return ei
		}
		return pi.UpdatedAt.After(pj.UpdatedAt)
	})
}

// noteWaiting records every eligible head before check/recovery reads, even
// when all slots are full. Failed reads must not lose a head's place in line.
func (e *Engine) noteWaiting(b *Binding, prs []github.PullRequest, complete bool) {
	listed := make(map[int]github.PullRequest, len(prs))
	for _, pr := range prs {
		listed[pr.Number] = pr
	}
	for key, w := range e.waiting {
		if key.binding != b.Name {
			continue
		}
		pr, ok := listed[key.number]
		if !ok {
			// A page shift can omit an open PR from one complete listing.
			if complete {
				w.unlisted++
				if w.unlisted >= closedAfter {
					delete(e.waiting, key)
				}
			}
			continue
		}
		w.unlisted = 0
		if pr.HeadSHA != w.sha || pr.BaseRef != b.BaseBranch || pr.Draft || b.skipped(&pr) {
			delete(e.waiting, key)
		}
	}
	now := e.cfg.Now()
	for _, pr := range prs {
		if pr.BaseRef != b.BaseBranch || pr.HeadSHA == "" || pr.Draft || b.skipped(&pr) {
			continue
		}
		key := prKey{b.Name, pr.Number}
		if e.waiting[key] == nil {
			e.waiting[key] = &waitingHead{sha: pr.HeadSHA, since: now, observed: now}
		}
	}
}

// dateWaiting recovers eligible arrival across polls.
func (e *Engine) dateWaiting(ctx context.Context, b *Binding, start []candidate) {
	for _, c := range start {
		pr := c.pr
		w := e.waiting[prKey{b.Name, pr.Number}]
		// A completed review needing another pass joins at its new observation,
		// rather than inheriting the age of a head that already had a slot.
		if c.run != nil || pr.HeadRepo == "" || pr.HeadRef == "" {
			continue
		}
		if w.arrival.IsZero() {
			arrival, err := e.gh.HeadRefChangedAt(ctx, b.repo(), pr.HeadRepo, pr.HeadRef, pr.HeadSHA)
			if err != nil || arrival.IsZero() {
				continue
			}
			w.arrival = arrival
		}
		// The same SHA can return from draft between two ready listings.
		// Backdate only with a current readiness read.
		w.since = w.observed
		ready, err := e.readySince(ctx, b, pr)
		if err == nil && !ready.IsZero() {
			w.since = w.arrival
			if ready.After(w.readySince) {
				w.readySince = ready
			}
		}
		if w.readySince.After(w.since) {
			w.since = w.readySince
		}
	}
}

// Cache bounds for readySince. One GraphQL read costs points from a
// 5,000 points/h budget (HOME-751), so a steady poll must make none.
const (
	readyCacheMax = 512
	readyCacheTTL = time.Hour
)

type readyKey struct {
	repo, sha string
	number    int
}

// readyStamp is the polled PR data that moves with a label or draft change.
type readyStamp struct {
	updated time.Time
	draft   bool
	labels  string
}

type readyEntry struct {
	stamp readyStamp
	ready time.Time
	at    time.Time
}

// readySince returns PullRequestReadySince from the cache while the head and
// the polled UpdatedAt, draft state and labels match the cached read, up to
// readyCacheTTL. Only the polling goroutine calls it. Errors are not cached.
func (e *Engine) readySince(ctx context.Context, b *Binding, pr github.PullRequest) (time.Time, error) {
	key := readyKey{repo: b.repo(), sha: pr.HeadSHA, number: pr.Number}
	stamp := readyStamp{updated: pr.UpdatedAt, draft: pr.Draft, labels: strings.Join(slices.Sorted(slices.Values(pr.Labels)), "\x00")}
	now := e.cfg.Now()
	if c, ok := e.readyCache[key]; ok && c.stamp == stamp && now.Sub(c.at) < readyCacheTTL {
		return c.ready, nil
	}
	ready, err := e.gh.PullRequestReadySince(ctx, b.repo(), pr, b.SkipLabels)
	if err != nil {
		delete(e.readyCache, key)
		return ready, err
	}
	if e.readyCache == nil {
		e.readyCache = map[readyKey]readyEntry{}
	}
	for len(e.readyCache) >= readyCacheMax {
		// Drop expired entries first, then the oldest read.
		var oldest readyKey
		for k, c := range e.readyCache {
			if now.Sub(c.at) >= readyCacheTTL {
				delete(e.readyCache, k)
			} else if oldest == (readyKey{}) || c.at.Before(e.readyCache[oldest].at) {
				oldest = k
			}
		}
		if len(e.readyCache) >= readyCacheMax {
			delete(e.readyCache, oldest)
		}
	}
	e.readyCache[key] = readyEntry{stamp: stamp, ready: ready, at: now}
	return ready, nil
}

// DefaultStarveAfter is the wait after which a head goes ahead of priority
// order. On 2026-12-04 eight busy slots and a steady flow of high-priority
// heads left low and medium heads with green CI unreviewed for hours.
const DefaultStarveAfter = 45 * time.Minute

// invariant: FACT-406
// invariant: HOME-1728-1
// prioritize orders starts by native issue priority, author priority,
// eligible arrival, then PR number. A head that has waited StarveAfter goes
// first, oldest wait first, so no priority can hold it back for ever.
func (e *Engine) prioritize(b *Binding, start []candidate, priorities map[int]string) {
	now := e.cfg.Now()
	starved := func(w *waitingHead) bool {
		return w != nil && !w.since.IsZero() && now.Sub(w.since) >= e.cfg.StarveAfter
	}
	sort.SliceStable(start, func(i, j int) bool {
		pi, pj := start[i].pr, start[j].pr
		wi, wj := e.waiting[prKey{b.Name, pi.Number}], e.waiting[prKey{b.Name, pj.Number}]
		si, sj := starved(wi), starved(wj)
		if si != sj {
			return si
		}
		if si && !wi.since.Equal(wj.since) {
			return wi.since.Before(wj.since)
		}
		ri, rj := priorityRank(priorities[pi.Number]), priorityRank(priorities[pj.Number])
		if ri != rj {
			return ri > rj
		}
		ei, ej := containsFold(b.EnqueueAuthors, pi.Author), containsFold(b.EnqueueAuthors, pj.Author)
		if ei != ej {
			return ei
		}
		if !wi.since.Equal(wj.since) {
			return wi.since.Before(wj.since)
		}
		return pi.Number < pj.Number
	})
}

// supersede cancels running reviews of heads no open PR into the base
// still has. Another PR at the same commit keeps its review running. A PR
// listed at another head superseded its review at once; one left out of
// closedAfter complete listings in a row closed. An incomplete listing
// proves no PR closed.
func (e *Engine) supersede(b *Binding, prs []github.PullRequest, complete bool) {
	heads := map[string]bool{}
	open := map[int]bool{}
	for _, pr := range prs {
		if pr.BaseRef == b.BaseBranch {
			heads[pr.HeadSHA] = true
			open[pr.Number] = true
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for key, r := range e.inflight {
		switch {
		case key.binding != b.Name:
		case heads[key.sha]:
			r.unlisted = 0
		case open[r.number]:
			r.cancel(errSuperseded)
		case complete:
			if r.unlisted++; r.unlisted >= closedAfter {
				r.cancel(errClosed)
			}
		}
	}
}

func (e *Engine) isRunning(key headKey) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, ok := e.inflight[key]
	return ok
}

func (e *Engine) done(key headKey) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.inflight, key)
	e.m.InFlight.Set(float64(len(e.inflight)))
	e.freed[key.sha] = true
	select {
	case e.slotFree <- struct{}{}:
	default:
	}
}

// SlotFreed signals after a review ends. Its own check write is not a
// webhook wakeup, so the waker reads Freed to enqueue a pass or to start a
// head that waited for the slot.
func (e *Engine) SlotFreed() <-chan struct{} { return e.slotFree }

// Freed returns a Focus on the heads whose review ended since the last call
// and on every head that waits for a slot.
func (e *Engine) Freed() Focus {
	f := Focus{Heads: map[string]bool{}}
	e.mu.Lock()
	for sha := range e.freed {
		f.Heads[sha] = true
	}
	clear(e.freed)
	e.mu.Unlock()
	for k := range e.backlog {
		f.Heads[k.sha] = true
	}
	return f
}

func (e *Engine) prLog(b *Binding, pr github.PullRequest) *slog.Logger {
	return e.log.With("binding", b.Name, "repo", b.repo(), "pr", pr.Number, "sha", pr.HeadSHA)
}

// reviewCheck is the latest review check run from the reviewer App on a
// commit, or nil.
func (e *Engine) reviewCheck(ctx context.Context, b *Binding, sha string) (*github.CheckRun, error) {
	runs, err := e.gh.ListCheckRuns(ctx, b.repo(), sha, github.CheckRunFilter{Name: e.cfg.CheckName, AppID: e.cfg.AppID})
	if err != nil {
		e.ghError(ctx, e.log.With("binding", b.Name, "repo", b.repo(), "sha", sha), b, "check_runs", err)
		return nil, err
	}
	var latest *github.CheckRun
	for i := range runs {
		r := &runs[i]
		if r.Name != e.cfg.CheckName || r.AppID != e.cfg.AppID || r.HeadSHA != sha {
			continue
		}
		if latest == nil || r.ID > latest.ID {
			latest = r
		}
	}
	return latest, nil
}

// invariant: FACT-302
// Reasons serves the goal reasons API (HOME-302). It answers only from the
// reviewer's own completed check on this head: the check's goal verdicts
// must judge the head on the evidence digest it published, and a fresh read
// of the PR's issue evidence must still give that digest. It then reads the
// audit record the check names, so no later or unused reply answers. The
// reply is durable before the check publishes its AuditID.
func (e *Engine) Reasons(ctx context.Context, repo string, number int, head string) (GoalReasons, bool, error) {
	audit, ok := e.cfg.GoalAudit.(goalRecords)
	if !ok {
		return GoalReasons{}, false, errors.New("goal audit unavailable")
	}
	for i := range e.cfg.Bindings {
		b := &e.cfg.Bindings[i]
		if b.repo() != repo || b.ItsaplanProject == "" {
			continue
		}
		run, err := e.reviewCheck(ctx, b, head)
		if err != nil {
			return GoalReasons{}, false, err
		}
		if run == nil || run.Status != "completed" || run.ExternalID != MessageID(repo, number, head) ||
			(run.Conclusion != ConclusionFailure && run.Conclusion != ConclusionSuccess) {
			continue
		}
		st, ok := LoadState(run.Text)
		if !ok || st.IssuesPending || st.Goal == nil || st.Goal.Head != head || st.Goal.Digest != st.IssueDigest {
			continue
		}
		prs, complete, err := e.gh.ListPullRequests(ctx, repo, b.BaseBranch)
		if err != nil {
			return GoalReasons{}, false, err
		}
		if !complete {
			return GoalReasons{}, false, errors.New("incomplete pull request list")
		}
		for _, pr := range prs {
			if pr.Number != number || pr.HeadSHA != head {
				continue
			}
			files, err := e.gh.PullRequestFiles(ctx, repo, number)
			if err != nil {
				return GoalReasons{}, false, err
			}
			fresh := e.issueContext(ctx, b, pr, files)
			if len(fresh.Pending) > 0 {
				return GoalReasons{}, false, errors.New("goal evidence unreadable")
			}
			if goalKey(fresh) == "" || goalKey(fresh) != st.GoalKey || issueDigest(fresh) != st.IssueDigest {
				return GoalReasons{}, false, nil // The issue changed; the next check answers.
			}
			return selectedReasons(audit, repo, number, head, st.GoalKey, st.Goal)
		}
	}
	return GoalReasons{}, false, nil
}

// recovery is what this process established about a PR whose observations
// an earlier process may have held only in memory. A restart loses only the
// shared-head observations whose check writes all failed: labels have
// GitHub's label history, and every other hold is in a check run's state.
type recovery int

const (
	recoveryPending recovery = iota // not read yet
	recoveryClear                   // durable reads show nothing lost
	recoveryShared                  // another PR is or was at one of its heads
	recoveryUnknown                 // a read was bounded; its context stays unconfirmed
)

func (r recovery) String() string {
	return [...]string{"pending", "clear", "shared", "unknown"}[r]
}

// recoveryOf is the PR's recovery. A PR created after startup lost nothing.
func (e *Engine) recoveryOf(b *Binding, pr github.PullRequest) recovery {
	if b.startupBefore != nil && !pr.CreatedAt.IsZero() && pr.CreatedAt.After(*b.startupBefore) {
		return recoveryClear
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.recoveries[prKey{b.Name, pr.Number}]
}

// recoveryGate applies the PR's recovery to its gate. A gate an earlier
// process held only for recovery clears once this process confirms the PR's
// context; a recovery hold with any other reason stays as it is.
func (e *Engine) recoveryGate(b *Binding, pr github.PullRequest, gate *Gate) (*Gate, bool) {
	r := e.recoveryOf(b, pr)
	if gate == nil {
		if r == recoveryClear {
			return nil, false
		}
		gate = &Gate{ObservedLabels: gateLabels(b, pr.Labels)}
	}
	hold := func() bool {
		gate.RecoveryEpoch, gate.RecoveryPR = e.epoch, pr.Number
		gate.resetApproval(e.cfg.Now())
		return true
	}
	changed := false
	if gate.RecoveryEpoch != "" && gate.RecoveryPR != pr.Number {
		changed = hold() // Another PR's recovery baseline cannot approve this PR.
	}
	switch r {
	case recoveryClear:
		if gate.recoveryOnly() && gate.RecoveryEpoch != e.epoch {
			gate.RecoveryEpoch, gate.RecoveryPR = "", 0
			gate.ApprovalAfter, gate.ApprovalSnapshot, gate.ApprovalNonce, gate.Approver = time.Time{}, nil, "", ""
			changed = true
		}
	case recoveryShared:
		if !gate.SharedHead {
			gate.SharedHead = true
			gate.resetApproval(e.cfg.Now())
			changed = true
		}
	default:
		if gate.RecoveryEpoch == "" {
			changed = hold()
		}
	}
	return gate, changed
}

// recentPRs is what one poll's recoveries compare heads with: its open PR
// listing, and the PRs updated since the oldest PR it recovers, back to
// covered.
type recentPRs struct {
	open           []github.PullRequest
	since, covered time.Time
	// truncated marks a listing that hit its bound. It skipped the final
	// reread of its first page, so a PR updated during the read can be
	// missing anywhere, and unlisted PRs can share its oldest timestamp.
	truncated bool
	read      bool
	prs       []github.UpdatedPullRequest
	err       error
}

// covers reports whether the listing includes every PR updated at or after
// t. A truncated listing covers nothing.
func (s *recentPRs) covers(t time.Time) bool {
	return !s.truncated && !t.Before(s.covered)
}

// recoveryScan bounds the poll's listing of recently updated PRs by the
// oldest ready PR whose recovery is pending.
func (e *Engine) recoveryScan(b *Binding, prs []github.PullRequest) *recentPRs {
	scan := &recentPRs{open: prs}
	for _, pr := range prs {
		if pr.Draft || pr.HeadSHA == "" || pr.CreatedAt.IsZero() || b.skipped(&pr) {
			continue // Never recovered, so never compared.
		}
		if e.recoveryOf(b, pr) == recoveryPending && (scan.since.IsZero() || pr.CreatedAt.Before(scan.since)) {
			scan.since = pr.CreatedAt
		}
	}
	return scan
}

// recoverPR reads, once per process, whether a restart could have lost a
// hold on the PR. It reports false after a failed read: the PR then gets
// no review, pass or enqueue this poll, and the next poll reads again.
func (e *Engine) recoverPR(ctx context.Context, b *Binding, pr github.PullRequest, scan *recentPRs) bool {
	if e.recoveryOf(b, pr) != recoveryPending {
		return true
	}
	r, err := e.readRecovery(ctx, b, pr, scan)
	if err != nil {
		return false
	}
	e.mu.Lock()
	e.recoveries[prKey{b.Name, pr.Number}] = r
	e.mu.Unlock()
	e.prLog(b, pr).InfoContext(ctx, "review context recovered", "recovery", r.String())
	return true
}

// readRecovery looks for a lost shared-head observation. Every head the
// PR's timeline lists is matched against the heads of the open PRs into the
// base and of every PR updated since the PR opened, in any state and into
// any base; a PR that closed before this one opened never shared with it.
// The open PRs GitHub associates with the current head, into any base,
// show a duplicate that moved on from it or retargeted. A bounded or
// truncated read leaves the context unknown.
func (e *Engine) readRecovery(ctx context.Context, b *Binding, pr github.PullRequest, scan *recentPRs) (recovery, error) {
	l := e.prLog(b, pr)
	if pr.CreatedAt.IsZero() {
		return recoveryUnknown, nil
	}
	hist, err := e.gh.PullRequestHeads(ctx, b.repo(), pr.Number, github.CheckRunFilter{Name: e.cfg.CheckName, AppID: e.cfg.AppID})
	if err == nil && hist.HeadSHA != pr.HeadSHA {
		err = errors.New("PR head changed during history read")
	}
	if err != nil {
		e.ghError(ctx, l, b, "pull_request_heads", err)
		return recoveryPending, err
	}
	if hist.Truncated {
		return recoveryUnknown, nil
	}
	if _, _, unknown, err := e.previousStateFrom(ctx, b, pr, hist); err != nil {
		return recoveryPending, err
	} else if unknown != "" {
		return recoveryUnknown, nil // An earlier head's gate may not have carried forward.
	}
	if !scan.read {
		scan.read = true
		var complete bool
		scan.prs, complete, scan.err = e.gh.PullRequestsUpdatedSince(ctx, b.repo(), scan.since)
		switch n := len(scan.prs); {
		case scan.err != nil:
			e.ghError(ctx, l, b, "recent_pulls", scan.err)
		case complete:
			scan.covered = scan.since
		case n > 0:
			scan.covered, scan.truncated = scan.prs[n-1].UpdatedAt, true
		default:
			scan.covered, scan.truncated = time.Unix(1<<40, 0), true // Nothing is covered.
		}
	}
	if scan.err != nil {
		return recoveryPending, scan.err
	}
	if !scan.covers(pr.CreatedAt) {
		return recoveryUnknown, nil
	}
	heads := map[string]bool{pr.HeadSHA: true}
	for _, h := range hist.Heads {
		heads[h.SHA] = true
	}
	for _, q := range scan.prs {
		if q.Number != pr.Number && heads[q.HeadSHA] && (q.ClosedAt.IsZero() || !q.ClosedAt.Before(pr.CreatedAt)) {
			return recoveryShared, nil
		}
	}
	for _, q := range scan.open {
		if q.Number != pr.Number && heads[q.HeadSHA] {
			return recoveryShared, nil
		}
	}
	assoc, complete, err := e.gh.CommitPullRequests(ctx, b.repo(), pr.HeadSHA)
	if err != nil {
		e.ghError(ctx, l, b, "commit_pulls", err)
		return recoveryPending, err
	}
	if !complete {
		return recoveryUnknown, nil
	}
	// Any other open PR containing the head may have shared it, whatever its
	// base or current head: a duplicate can add commits and retarget.
	for _, q := range assoc {
		if q.Number != pr.Number {
			return recoveryShared, nil
		}
	}
	return recoveryClear, nil
}

// cleanupReady consumes a completed probe or requests a turn in the cleanup queue.
func (e *Engine) cleanupReady(b *Binding, pr github.PullRequest, id int64, ref *SessionRef, attempt int) bool {
	if check, ok := e.cleanupChecks[id]; ok {
		select {
		case ready := <-check.result:
			check.cancel()
			delete(e.cleanupChecks, id)
			if ready {
				return true
			}
		default:
			return false
		}
	}
	if _, queued := e.cleanupRequests[id]; !queued {
		e.cleanupQueue = append(e.cleanupQueue, id)
	}
	e.cleanupRequests[id] = cleanupRequest{b: b, pr: pr, ref: ref, attempt: attempt, eligible: true}
	return false
}

// Collect requests from all bindings before assigning slots. An unserved
// check keeps its position while a failed probe rejoins the tail.
func (e *Engine) startCleanupProbes(ctx context.Context) {
	waiting := e.cleanupQueue[:0]
	available := cap(e.cleanupSlots) - len(e.cleanupSlots)
	for _, id := range e.cleanupQueue {
		req, queued := e.cleanupRequests[id]
		if !queued {
			continue
		}
		if available == 0 || !req.eligible {
			req.eligible = false
			e.cleanupRequests[id] = req
			waiting = append(waiting, id)
			continue
		}
		available--
		e.cleanupSlots <- struct{}{}
		e.startCleanupProbe(ctx, id, req)
		delete(e.cleanupRequests, id)
	}
	e.cleanupQueue = waiting
}

func (e *Engine) startCleanupProbe(ctx context.Context, id int64, req cleanupRequest) {
	probeCtx, cancel := context.WithCancel(ctx)
	result := make(chan bool, 1)
	e.cleanupChecks[id] = cleanupCheck{binding: req.b.Name, cancel: cancel, result: result}
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer func() { <-e.cleanupSlots }()
		defer cancel()
		prior := &inputs{priorHead: req.ref.Head, prior: State{Session: req.ref}}
		_, reason := e.resumable(probeCtx, req.b, req.pr, prior, req.attempt, false, e.prLog(req.b, req.pr))
		result <- reason != reasonUnreadable && reason != reasonUnsettled && probeCtx.Err() == nil
	}()
}

// begin starts a review in the background, creating its check run first
// when the head has none. It reports true, starting nothing, when every
// slot is taken; a head already under review starts nothing either.
func (e *Engine) begin(ctx context.Context, b *Binding, pr github.PullRequest, run *github.CheckRun) (full, quotaHeld, incomplete bool) {
	if e.authorApproved(ctx, b, pr, run) {
		return false, false, false
	}
	if b.ReviewAfterChecks && (run == nil || (run.Status == "completed" && run.Conclusion == ConclusionCancelled)) {
		// A new model review waits for green checks. A failed check starts
		// the author's revision round without a review; a pending one only waits.
		green, err := e.requiredGreen(ctx, b, pr.HeadSHA, e.prLog(b, pr))
		if err == nil {
			e.mu.Lock()
			e.checksRead[headKey{b.Name, pr.HeadSHA}] = green
			e.mu.Unlock()
		}
		if err != nil || !green {
			e.prLog(b, pr).DebugContext(ctx, "review waits for required checks", "head", short(pr.HeadSHA))
			return false, false, false
		}
	}
	// Recheck the diff budget before a quota wait, without a review worker.
	// This also handles checks that an older process paused before sizing.
	if run != nil {
		rec := RecordedTask(run.Summary)
		if st, ok := LoadState(run.Text); ok && st.Cleanup != nil && run.Status == "in_progress" && rec.ID == "" {
			if !e.cleanupReady(b, pr, run.ID, st.Cleanup, rec.Attempt) {
				return false, false, false
			}
		}
		if !rec.QuotaSince.IsZero() {
			l := e.prLog(b, pr)
			digest := quotaDiffDigest(b, pr)
			if digest == "" || rec.QuotaDiff != digest {
				comparison, err := e.prComparison(ctx, b, pr)
				if err != nil {
					e.ghError(ctx, l, b, "files", err)
					return false, false, true
				}
				size, err := e.comparisonSize(ctx, b, pr, comparison)
				if err != nil {
					e.ghError(ctx, l, b, "files", err)
					return false, false, true
				}
				if e.requestSplit(ctx, b, pr, run, size, l) {
					return false, false, false
				}
				rec.QuotaDiff = digest
			}
			if e.waitForQuota(ctx, b, run, rec, l) {
				return false, true, false
			}
		}
	}
	key := headKey{b.Name, pr.HeadSHA}
	e.mu.Lock()
	if _, ok := e.inflight[key]; ok {
		e.mu.Unlock()
		return false, false, false
	}
	if len(e.inflight) >= e.cfg.Concurrency {
		e.mu.Unlock()
		return true, false, false
	}
	var root trace.Span
	if p, ok := e.parked[key]; ok {
		delete(e.parked, key)
		root = p.usage.span
		root.AddEvent("review resumed")
		ctx = context.WithValue(trace.ContextWithSpan(ctx, root), reviewUsageKey{}, p.usage)
	} else if ts, ok := resumedTrace(run); ok {
		// An earlier process stopped during this review without exporting
		// its root. Continue that root span with its recorded usage.
		ctx, root = restoreRoot(ctx, ts, pr)
	} else {
		ctx, root = otel.Tracer("factory-reviewer").Start(ctx, "review", trace.WithNewRoot(), reviewAttributes(pr, 1))
		// Zero counts until a report replaces them, so a review that ends
		// without a usable report (cancelled, stopped, no reply) still has them.
		recordFindings(root, nil)
		ctx = withUsage(ctx, root)
	}
	usage, _ := ctx.Value(reviewUsageKey{}).(*spanUsage)
	rctx, cancel := context.WithCancelCause(ctx)
	r := &running{number: pr.Number, cancel: cancel, done: make(chan struct{})}
	e.inflight[key] = r
	e.m.InFlight.Set(float64(len(e.inflight)))
	e.mu.Unlock()

	l := e.prLog(b, pr)
	kind := "reattach"
	if run == nil || run.Status == "completed" || issuesPending(run) {
		kind = "new"
		now := e.cfg.Now().UTC()
		st := State{Gate: &Gate{Labels: gateLabels(b, pr.Labels), ObservedLabels: gateLabels(b, pr.Labels)}}
		if run != nil {
			if prior, ok := LoadState(run.Text); ok {
				st = prior // Same-head findings and sticky holds survive duplicate recovery.
			}
			if st.Gate == nil {
				st.Gate = &Gate{}
			}
			if sharedHeadHeld(run) {
				st.Gate.SharedHead = true
				st.Gate.resetApproval(now) // Prior approval belonged to an ambiguous PR context.
			}
			st.Gate.observeLabels(gateLabels(b, pr.Labels), now)
			st.IssueDigest, st.IssuesPending = "", false
		}
		st.Gate, _ = e.recoveryGate(b, pr, st.Gate)
		st.Gate, _ = e.retainGate(b, pr, st.Gate, false)
		if usage != nil {
			st.Trace = newTraceState(root, pr.Number)
		}
		created, err := e.gh.CreateCheckRun(ctx, b.repo(), github.CheckRunWrite{
			Name: e.cfg.CheckName, HeadSHA: pr.HeadSHA, ExternalID: MessageID(b.repo(), pr.Number, pr.HeadSHA),
			Status: "in_progress", StartedAt: &now,
			Output: &github.CheckRunOutput{
				Title: "Review in progress", Summary: keepEnqueueHistory(progressSummary(b, nil, recorded{}, ""), run),
				Text: encodeState(st),
			},
		})
		if err != nil {
			e.ghError(ctx, l, b, "create_check", err)
			cancel(nil)
			e.release(ctx, key, usage)
			e.done(key)
			close(r.done)
			return false, false, true
		}
		if created.StartedAt.IsZero() {
			created.StartedAt = now
		}
		if usage != nil && st.Trace != nil {
			usage.persisted = true
		}
		run = created
		l.InfoContext(ctx, "review check created", "check_run", run.ID)
	} else {
		st, _ := LoadState(run.Text)
		gate, changed := e.recoveryGate(b, pr, st.Gate)
		gate, retained := e.retainGate(b, pr, gate, false)
		changed = changed || retained
		if usage != nil && !usage.persisted {
			st.Trace = newTraceState(root, pr.Number)
			changed = changed || st.Trace != nil
		}
		if changed {
			st.Gate = gate
			updated, err := e.gh.UpdateCheckRun(ctx, b.repo(), run.ID, github.CheckRunWrite{Output: &github.CheckRunOutput{
				Title: "Recovering review context", Summary: keepEnqueueHistory(progressSummary(b, gate, RecordedTask(run.Summary), ""), run), Text: encodeState(st),
			}})
			if err != nil {
				e.ghError(ctx, l, b, "update_check", err)
				cancel(nil)
				e.release(ctx, key, usage)
				e.done(key)
				close(r.done)
				return false, false, true
			}
			run = updated
			if usage != nil && st.Trace != nil {
				usage.persisted = true
			}
		}
		l.InfoContext(ctx, "re-attaching to an in-progress review", "check_run", run.ID)
	}
	e.observeReviewTransition(ctx, b, pr.Number, run, kind)
	e.m.ReviewsStarted.WithLabelValues(b.Name, kind).Inc()
	delete(e.waiting, prKey{b.Name, pr.Number})
	e.wg.Add(1)
	go func() {
		defer close(r.done)
		defer e.wg.Done()
		defer e.done(key)
		defer cancel(nil)
		defer e.release(ctx, key, usage)
		if kind == "new" {
			e.queueMirror(rctx, b, pr, run, &CommentUpdate{Verdict: VerdictReviewing})
		}
		e.review(rctx, b, pr, run, l.With("check_run", run.ID))
	}()
	return false, false, false
}

// recorded is the attempt an in-progress check run records, its task once
// sent and when it was sent.
type recorded struct {
	DecisionComment int64 // Highest approver comment ID in the dispatched prompt.
	Attempt         int
	ID              string
	Sent            time.Time
	Issues          string
	// QuotaRetry gives a resumed send a new identity without spending an
	// attempt. QuotaSince persists the wait across service restarts.
	QuotaDiff  string
	QuotaRetry int
	QuotaSince time.Time
	Semgrep    string
}

// The task marker is written only by the service; markerStart is stripped
// from every text the agent or the PR supplies, and the last marker counts.
var taskMarker = regexp.MustCompile(`<!-- factory-review:task attempt=([0-9]+) id=([^\s>]*) sent=([0-9]*)(?: issues=([a-f0-9]{64}))?(?: semgrep=([a-f0-9]{64}))?(?: decision_comment=([0-9]+))? -->`)

var quotaMarker = regexp.MustCompile(`<!-- factory-review:quota retry=([0-9]+) since=([0-9]+) -->(?:\n<!-- factory-review:sized ([a-f0-9]{64}) -->)?`)

// RecordedTask is the attempt and kagent task an in-progress review check
// run records.
func RecordedTask(summary string) recorded {
	all := taskMarker.FindAllStringSubmatch(summary, -1)
	if len(all) == 0 {
		return recorded{}
	}
	m := all[len(all)-1]
	n, _ := strconv.Atoi(m[1])
	rec := recorded{Attempt: max(n, 1), ID: m[2], Issues: m[4], Semgrep: m[5]}
	rec.DecisionComment, _ = strconv.ParseInt(m[6], 10, 64)
	if sec, err := strconv.ParseInt(m[3], 10, 64); err == nil && sec > 0 {
		rec.Sent = time.Unix(sec, 0)
	}
	if all := quotaMarker.FindAllStringSubmatch(summary, -1); len(all) > 0 {
		m := all[len(all)-1]
		rec.QuotaDiff = m[3]
		rec.QuotaRetry, _ = strconv.Atoi(m[1])
		if ns, err := strconv.ParseInt(m[2], 10, 64); err == nil && ns > 0 {
			rec.QuotaSince = time.Unix(0, ns)
		}
	}
	return rec
}

// progressSummary is an in-progress check's summary: what is running, why
// an earlier attempt ended, the head's human gate, and the attempt marker.
func progressSummary(b *Binding, gate *Gate, rec recorded, note string) string {
	s := fmt.Sprintf("The kagent agent `%s/%s` is reviewing this commit.", b.Agent.Namespace, b.Agent.Name)
	if !rec.QuotaSince.IsZero() {
		s = "Waiting for the shared Codex grant to reset. This review holds no worker and spends no attempt while waiting."
	}
	if note != "" {
		s += "\n\n" + note
	}
	if gate.held() {
		s += "\n\n" + gateFinding(b, gate).Detail
	}
	if rec.Attempt > 0 {
		s += fmt.Sprintf("\n\nAttempt %d of %d", rec.Attempt, MaxAttempts)
		if rec.ID != "" {
			s += fmt.Sprintf(": kagent task `%s`", rec.ID)
		}
		var sent int64
		if !rec.Sent.IsZero() {
			sent = rec.Sent.Unix()
		}
		s += fmt.Sprintf(".\n\n<!-- factory-review:task attempt=%d id=%s sent=%d", rec.Attempt, rec.ID, sent)
		if rec.Issues != "" {
			s += " issues=" + rec.Issues
		}
		if rec.Semgrep != "" {
			s += " semgrep=" + rec.Semgrep
		}
		if rec.DecisionComment > 0 {
			s += fmt.Sprintf(" decision_comment=%d", rec.DecisionComment)
		}
		s += " -->"
	}
	if rec.QuotaRetry > 0 || !rec.QuotaSince.IsZero() {
		var since int64
		if !rec.QuotaSince.IsZero() {
			since = rec.QuotaSince.UnixNano()
		}
		s += fmt.Sprintf("\n\n<!-- factory-review:quota retry=%d since=%d -->", rec.QuotaRetry, since)
		if !rec.QuotaSince.IsZero() && rec.QuotaDiff != "" {
			s += "\n<!-- factory-review:sized " + rec.QuotaDiff + " -->"
		}
	}
	return s
}

// quotaDiffDigest identifies the inputs to a successful size check across polls and restarts.
func quotaDiffDigest(b *Binding, pr github.PullRequest) string {
	if pr.HeadSHA == "" || pr.BaseSHA == "" {
		return ""
	}
	inputs := fmt.Sprintf("compare %d %q %q %q %d %d %q", pr.Number, pr.HeadSHA, pr.BaseRef, pr.BaseSHA, b.MaxDiffLines, b.MaxDiffFiles, b.GeneratedPaths)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(inputs)))
}

// requestSplit reports whether the diff is over budget. Its check can
// complete without a Codex task, even while the grant is exhausted.
func (e *Engine) requestSplit(ctx context.Context, b *Binding, pr github.PullRequest, run *github.CheckRun, size DiffSize, l *slog.Logger) bool {
	if !size.over(b) {
		return false
	}
	l.WarnContext(ctx, "the PR is over the review budget; asking for a split",
		"lines", size.Lines, "files", size.Files, "generated", size.Generated)
	e.m.SplitRequests.WithLabelValues(b.Name).Inc()
	o := SplitOutcome(b, size, e.footer(b, pr, ""))
	o.Output.Summary += "\n\n" + splitOnlyMarker
	e.finish(ctx, b, pr, run, o, l)
	return true
}

// waitForQuota leaves the check in progress and returns the worker to the
// pool. A failed read never dispatches work; after a quota refusal, only a
// newer usable reading can resume it, as in the connector.
func (e *Engine) waitForQuota(ctx context.Context, b *Binding, run *github.CheckRun, rec recorded, l *slog.Logger) bool {
	if e.cfg.Quota == nil && rec.QuotaSince.IsZero() {
		return false
	}
	note := "Waiting for a usable reading from the broker."
	if e.cfg.Quota != nil {
		q, err := e.cfg.Quota.Quota(ctx)
		if err == nil && !q.Exhausted && (rec.QuotaSince.IsZero() || q.ReceivedAt.After(rec.QuotaSince)) {
			return false
		}
		if err != nil {
			l.WarnContext(ctx, "could not read Codex quota", "error", err)
		} else if q.Exhausted && !q.ResetsAt.IsZero() {
			note = "The broker reports a reset at " + q.ResetsAt.UTC().Format(time.RFC3339) + "."
		}
	}
	rec.Attempt = max(rec.Attempt, 1)
	if rec.QuotaSince.IsZero() {
		rec.QuotaSince = e.cfg.Now()
	}
	e.recordProgress(ctx, b, run, nil, rec, note, l)
	return true
}

// inputs are what a review is judged with, read before its task is sent.
type inputs struct {
	quotaDiff       string
	invariantScopes map[string]*RuleFile
	invariantBase   string
	issues          *IssueContext
	goal            *GoalCheck // the head's goal check, or nil
	semgrep         *SemgrepEvidence
	files           []github.PullRequestFile
	size            DiffSize
	gate            *Gate
	prior           State
	priorHead       string
	// priorUnknown says why complete earlier review state could not be recovered.
	priorUnknown string
	// since is what changed since priorHead, once compared is set; nil
	// when GitHub no longer has priorHead.
	since    *github.CommitComparison
	compared bool
	// scope is the later-review scope (laterScope), once scoped is set.
	scope  *Scope
	scoped bool
	// plan is the session plan of the last message this process built.
	plan           sessionPlan
	promptVersions []DecisionStamp
	// decisionComment is the highest approver comment ID that message put
	// in the prompt.
	decisionComment int64
	// reuse is the earlier head's code review this head keeps, when it does
	// (reuse.go). basis digests what the review read besides the tree
	// (reviewBasis), set once the message is built or reuse is decided.
	reuse *reuse
	basis string
	// fidelity is the observe-mode record of weakened TLA+ model checks, or
	// nil for a head out of scope. No verdict reads it (fidelity_observe.go).
	fidelity *fidelity
	// weakened names the INVARIANTS.yaml files the head weakens, as the
	// human gate saw them. The arbiter's proposal reads it (arbiter.go).
	weakened []string
}

// review drives one head's review to a completed check run. It makes at
// most MaxAttempts attempts. Each builds its message once and sends those
// exact bytes until kagent answers with a task, which runs for at most
// Timeout: the first attempt on a later head in the session that reviewed
// the previous one when it can (session.go), else in a fresh session. A
// continuation kagent refuses is rebuilt for a fresh session. An attempt
// that ends without a report (a failed, rejected or timed-out task, an
// unusable reply, or reads that kept failing) is followed by the next one
// after RetryBackoff; the last one fails the check. A restart finds the task the check run records, else
// sends the recorded attempt's message again. A quota refusal instead leaves
// the check in progress, spends no attempt and releases the worker.
func (e *Engine) review(ctx context.Context, b *Binding, pr github.PullRequest, run *github.CheckRun, l *slog.Logger) {
	local := *run
	run = &local
	rec := RecordedTask(run.Summary)
	attempt := max(rec.Attempt, 1)
	parent, root := ctx, trace.SpanFromContext(ctx)
	round := 1
	startCode := func() (context.Context, trace.Span) {
		root.SetAttributes(attribute.Int("review.attempt", attempt))
		ctx, span := otel.Tracer("factory-reviewer").Start(parent, "code review", reviewAttributes(pr, round), trace.WithAttributes(attribute.Int("review.attempt", attempt)))
		return withUsage(ctx, span), span
	}
	ctx, code := startCode()
	// codeRecorded is set once the code span has its verdict and finding
	// counts. An exit that never assessed the attempt records codeExit as
	// its outcome, with no verdict from the model.
	codeRecorded, codeExit := false, "stopped"
	defer func() {
		if !codeRecorded {
			code.SetAttributes(attribute.String("review.verdict", "none"), attribute.String("review.outcome", codeExit))
			recordFindings(code, nil)
		}
		code.End()
	}()
	began := e.cfg.Now()
	if rec.ID != "" && rec.Sent.IsZero() {
		rec.Sent = run.StartedAt
		if rec.Sent.IsZero() {
			rec.Sent = began
		}
	}
	var (
		in         *inputs
		msg        *kagent.Message
		pinBound   string
		sends      int
		lastSend   time.Time
		refused    = rec.QuotaRetry > 0
		reuseTried bool
	)
	// endFinished records a finished task's report on the code span before
	// an exit that does not assess it, such as a failed PR read.
	endFinished := func(t *kagent.Task, outcome string) {
		var findings []Finding
		verdict := ConclusionFailure
		if t.Status.State == kagent.StateCompleted || t.Status.State == kagent.StateInputRequired {
			if r, err := ParseReport(ReplyText(t)); err == nil {
				findings, verdict = codeReviewResult(r, in.prior.Previous(), b.ItsaplanProject)
			}
		}
		recordFindings(code, findings)
		code.SetAttributes(attribute.String("review.verdict", verdict), attribute.String("review.outcome", outcome))
		codeRecorded = true
	}
	// next ends the attempt without a report. It reports true when that was
	// the last attempt and the check is complete.
	next := func(reason string) bool {
		traceFailure(root, "review attempt failed")
		traceFailure(code, "review attempt failed")
		code.SetAttributes(attribute.String("review.verdict", ConclusionFailure), attribute.String("review.outcome", "no_report"))
		recordFindings(code, nil)
		codeRecorded = true
		root.AddEvent("review attempt failed", trace.WithAttributes(attribute.Int("review.attempt", attempt)))
		l.WarnContext(ctx, "review attempt ended without a report", "attempt", attempt, "task", rec.ID, "reason", reason)
		if attempt >= MaxAttempts {
			o := NoReport(fmt.Sprintf("Attempt %d of %d ended without a report: %s", attempt, MaxAttempts, reason), e.footer(b, pr, rec.ID))
			st := State{Round: round}
			recordFindings(root, nil)
			if in != nil && in.semgrep != nil {
				st, _ = LoadState(run.Text)
				st.Round = round
				st.Semgrep = in.semgrep.stamp()
				st.Semgrep.NoReport = true
				if b.ItsaplanProject != "" {
					// Preserve the exhausted attempt bound while both evidence
					// snapshots stay unchanged. NoReport still forbids a pass.
					st.IssueDigest = issueDigest(in.issues)
				}
				if in.semgrep.Unavailable != "" {
					root.SetAttributes(attribute.Int("review.findings.medium", 1))
					o.Output.Summary += "\n\n**medium** `semgrep:unverified`: " + in.semgrep.Unavailable + "."
				}
			}
			o.Output.Text = encodeState(st)
			e.finish(parent, b, pr, run, o, l)
			return true
		}
		e.m.Retries.WithLabelValues(b.Name).Inc()
		var gate *Gate
		if in != nil {
			gate = in.gate
		}
		note := fmt.Sprintf("Attempt %d ended without a report: %s Attempt %d follows.", attempt, reason, attempt+1)
		code.End()
		attempt++
		ctx, code = startCode()
		codeRecorded = false
		rec, msg, sends = recorded{Attempt: attempt}, nil, 0
		if in != nil {
			in.reuse = nil // A retry reviews the head in full.
		}
		e.recordProgress(ctx, b, run, gate, rec, note, l)
		e.sleep(ctx, e.cfg.RetryBackoff)
		began = e.cfg.Now()
		return false
	}
	for {
		if ctx.Err() != nil {
			e.stop(ctx, b, pr, run, rec.ID, l)
			return
		}
		late := !e.cfg.Now().Before(began.Add(e.cfg.Timeout))
		if in == nil {
			got, err := e.gather(ctx, b, pr, l)
			switch {
			case err == nil:
				in = got
				sameSnapshot := false
				if st, ok := LoadState(run.Text); ok {
					in.promptVersions = st.PromptVersions
					if !unauditedGoal(st) {
						in.goal = st.Goal // goalCheck reuses it for the same evidence.
					}
					if st.Incomplete {
						// A complete replay restores the state; otherwise
						// it stays incomplete and keeps the check blocked.
						var replayResult replay
						st, replayResult = e.retrySameHeadHistory(ctx, b, pr, run, st)
						if replayResult == replayUnread {
							return // Keep the check intact until history can be read.
						}
					}
					if st.Incomplete || st.Blocking != nil || (st.Gate != nil && len(st.Gate.Findings) > 0) {
						// previousState skips the same head; retain its report too.
						in.prior, in.priorHead, in.priorUnknown = st, pr.HeadSHA, ""
						if st.Incomplete {
							in.priorUnknown = "the same head's complete review history could not be recovered"
						}
					}
					if st.Gate != nil {
						if in.gate == nil {
							in.gate = &Gate{}
						}
						in.gate.inherit(st.Gate)
						for _, p := range st.Gate.Paths {
							if len(in.gate.Paths) < maxGatePaths && !slices.Contains(in.gate.Paths, p) {
								in.gate.Paths = append(in.gate.Paths, p)
							}
						}
						in.gate.ObservedLabels = st.Gate.ObservedLabels
						if !st.Gate.ApprovalAfter.Before(in.gate.ApprovalAfter) {
							in.gate.ApprovalAfter, in.gate.ApprovalSnapshot, in.gate.ApprovalNonce = st.Gate.ApprovalAfter, st.Gate.ApprovalSnapshot, st.Gate.ApprovalNonce
						}
						in.gate.LabelHistory = st.Gate.LabelHistory
						sameSnapshot = true
					}
				}
				if !sameSnapshot && in.gate != nil && len(in.gate.Labels) > 0 {
					// An unknown label baseline needs fresh approval.
					in.gate.resetApproval(e.cfg.Now())
				}
				// Advance once per reviewed head. Older checkpoints omit Round.
				round = max(1, in.prior.Round)
				if (in.priorHead != "" || in.prior.Round > 0) && in.priorHead != pr.HeadSHA {
					round++
				}
				root.SetAttributes(attribute.Int("review.round", round))
				code.SetAttributes(attribute.Int("review.round", round))
				if u, ok := parent.Value(reviewUsageKey{}).(*spanUsage); ok {
					u.root().round = round // recordProgress saves it for a restored root.
				}
				// Rebind inherited prior-head recovery to this PR.
				in.gate, _ = e.recoveryGate(b, pr, in.gate)
				in.gate, _ = e.retainGate(b, pr, in.gate, false)
			case errors.Is(err, errPriorStateUnread):
				return // Leave the retry pending without spending a review attempt.
			case rec.ID == "" && e.waitForQuota(ctx, b, run, rec, l):
				// Unreadable PR data must not hold a worker or spend an
				// attempt while the grant is also blocked.
				codeExit = "quota_wait"
				return
			case late:
				if next("the reviewer could not read the PR from GitHub.") {
					return
				}
				continue
			default:
				e.sleep(ctx, e.cfg.Reissue)
				continue
			}
			if rec.ID == "" {
				if e.requestSplit(ctx, b, pr, run, in.size, l) {
					codeExit = "split_requested"
					return
				}
				rec.QuotaDiff = in.quotaDiff
			}
		}
		if b.ItsaplanProject != "" && len(in.issues.Pending) > 0 {
			if rec.ID != "" {
				e.cancelTask(ctx, b, rec.ID, l)
			}
			st := in.prior
			st.Gate = in.gate
			e.holdIssues(ctx, b, pr, run, st, in.issues.Pending)
			codeExit = "issues_pending"
			return // Release the slot; every poll retries without another push.
		}
		if rec.ID != "" && b.ItsaplanProject != "" && rec.Issues != issueDigest(in.issues) {
			// The task was sent for other evidence: it predates issue reads,
			// or the issue changed while the service was down. Its check
			// binds to the evidence the task was sent with, so start again.
			_, _ = e.tasks.CancelTask(ctx, b.Agent, rec.ID)
			if next("the recorded task did not review the current issue evidence.") {
				return
			}
			continue
		}
		if e.cfg.Semgrep != nil && in.semgrep == nil {
			start := run.StartedAt
			if start.IsZero() {
				start = began
			}
			in.semgrep = e.semgrepEvidence(ctx, b, pr, start.Add(e.cfg.Semgrep.Wait))
			if ctx.Err() != nil {
				continue
			}
			if rec.ID != "" && rec.Semgrep != in.semgrep.stamp().Digest {
				e.cancelTask(ctx, b, rec.ID, l)
				if next("Semgrep evidence changed or was not recorded before this task; review again.") {
					return
				}
				continue
			}
		}
		if rec.ID == "" && in.reuse == nil && !reuseTried {
			// Only a head's first attempt may keep the earlier code review.
			reuseTried = true
			if attempt == 1 && e.cfg.ReuseUnchangedTree && !(e.cfg.ModelChecks && modelPaths(in.files)) {
				if why := e.reusable(ctx, b, pr, in, l); why != "" {
					if why != notReusedNoPrior {
						l.InfoContext(ctx, "the earlier code review is not reused", "reason", why, "previous_head", in.priorHead)
					}
				} else {
					// The check binds to the evidence this head was assessed against.
					rec.DecisionComment = in.decisionComment
					if b.ItsaplanProject != "" {
						rec.Issues = issueDigest(in.issues)
					}
					if in.semgrep != nil {
						rec.Semgrep = in.semgrep.stamp().Digest
					}
					e.m.ReviewSessions.WithLabelValues(b.Name, PathReused, reasonUnchangedTree).Inc()
					code.SetAttributes(attribute.String("review.scope", ScopeReused))
					l.InfoContext(ctx, "reusing the earlier head's code review; no review task is sent", "previous_head", in.priorHead, "task", in.reuse.task.ID)
				}
			}
		}
		if rec.ID == "" && in.reuse == nil {
			if e.waitForQuota(ctx, b, run, rec, l) {
				codeExit = "quota_wait"
				return
			}
			rec.QuotaSince = time.Time{}
			if msg == nil {
				m, err := e.message(ctx, b, pr, run, in, attempt, rec.QuotaRetry, refused, l)
				switch {
				case err == nil:
					msg, sends = m, 0
				case errors.Is(err, errUnsettledTurn):
					// invariant: HOME-574-1
					st, _ := LoadState(run.Text)
					st.Cleanup = in.prior.Session
					run.Text = encodeState(st)
					e.recordProgress(ctx, b, run, in.gate, rec, "Waiting for the prior review session to settle.", l)
					codeExit = "session_cleanup_wait"
					return
				case late:
					if next("the reviewer could not read the rules or the PR from GitHub.") {
						return
					}
					continue
				default:
					e.sleep(ctx, e.cfg.Reissue)
					continue
				}
			}
			if sends > e.cfg.MaxSends {
				if next(fmt.Sprintf("kagent did not take the review task in %d sends.", sends)) {
					return
				}
				continue
			}
			if wait := e.cfg.DispatchWindow - e.cfg.Now().Sub(lastSend); sends == e.cfg.MaxSends && wait > 0 {
				// The final send waits until nothing sent earlier can still
				// start, so it finds any task kagent took meanwhile.
				e.sleep(ctx, wait)
				continue
			}
			// Rules and session reads can take time. Check again at dispatch.
			if e.waitForQuota(ctx, b, run, rec, l) {
				codeExit = "quota_wait"
				return
			}
			t, err := e.tasks.Send(ctx, b.Agent, *msg)
			sends++
			lastSend = e.cfg.Now()
			switch {
			case err == nil:
				rec = recorded{Attempt: attempt, ID: t.ID, Sent: lastSend, QuotaRetry: rec.QuotaRetry}
				traceSession(ctx, t)
				rec.DecisionComment = in.decisionComment
				if (msg.ContextID == "" || msg.ContextID == t.ContextID) && e.bindReviewTask(ctx, b, msg.MessageID, t, l) {
					pinBound = t.ID
				}
				if b.ItsaplanProject != "" {
					rec.Issues = issueDigest(in.issues)
				}
				if in.semgrep != nil {
					rec.Semgrep = in.semgrep.stamp().Digest
				}
				e.m.ReviewSessions.WithLabelValues(b.Name, in.plan.path(), in.plan.reason).Inc()
				l.InfoContext(ctx, "review task sent", "message_id", msg.MessageID, "task", t.ID, "attempt", attempt, "sends", sends,
					"path", in.plan.path(), "reason", in.plan.reason, "context_id", t.ContextID)
				st, _ := LoadState(run.Text)
				st.PromptVersions = in.promptVersions
				run.Text = encodeState(st)
				e.recordProgress(ctx, b, run, in.gate, rec, "", l)
				e.nameSession(ctx, b, pr, t.ContextID, l)
			case in.plan.resume != nil && (errors.Is(err, kagent.ErrRejected) || errors.Is(err, kagent.ErrTaskNotFound)):
				// The session went away or will not take the continuation.
				e.kagentError(ctx, l, b, "send", err)
				l.WarnContext(ctx, "kagent refused the review in its recorded session; starting a fresh one", "context_id", in.plan.resume.ContextID)
				refused, msg = true, nil
			case errors.Is(err, kagent.ErrRejected):
				e.kagentError(ctx, l, b, "send", err)
				if next("kagent rejected the review task.") {
					return
				}
			default:
				e.kagentError(ctx, l, b, "send", err)
				e.sleep(ctx, e.cfg.Reissue)
			}
			continue
		}
		var t *kagent.Task
		var err error
		if in.reuse != nil {
			t = in.reuse.task // The earlier head's review stands in for a task.
		} else {
			t, err = e.tasks.GetTask(ctx, b.Agent, rec.ID)
			if err == nil {
				traceSession(ctx, t)
			}
		}
		if err == nil && e.cfg.TaskPins != nil && t != nil && t.ID == rec.ID &&
			t.ID != pinBound && t.Status.State == kagent.StateWorking {
			if id := recordedReviewMessage(b, pr, run.ID, rec, t); id != "" && e.bindReviewTask(ctx, b, id, t, l) {
				pinBound = t.ID
			}
		}
		switch {
		case err == nil && t.Status.State == kagent.StateFailed &&
			dispatch.Classify(t.Status.State, dispatch.StatusText(t)) == dispatch.ClassQuota:
			// The provider refused this task. Keep the attempt and give its
			// eventual replacement a new message ID, persisted before sending.
			recordUsage(ctx, t)
			codeExit = "quota_paused"
			rec = recorded{Attempt: attempt, QuotaRetry: rec.QuotaRetry + 1, QuotaSince: e.cfg.Now()}
			e.recordProgress(ctx, b, run, in.gate, rec, "The review task reached the provider usage limit. It will resume after a newer usable broker reading.", l)
			return
		case err == nil && kagent.Quiescent(t.Status.State):
			// Record the usage kagent reported before revalidation, which
			// can return early. Each span counts each task once.
			recordUsage(ctx, t)
			current, err := e.gh.GetPullRequest(ctx, b.repo(), pr.Number)
			if err != nil {
				e.ghError(ctx, l, b, "pull_request", err)
				endFinished(t, "revalidation_failed")
				return // Keep the completed task attached; the next poll retries this read.
			}
			if current.State != "open" || current.Draft || current.BaseRef != b.BaseBranch || current.HeadSHA != pr.HeadSHA {
				endFinished(t, "pr_changed")
				e.complete(ctx, b, run, Outcome{Conclusion: ConclusionCancelled, Output: github.CheckRunOutput{
					Title: "PR changed during review", Summary: "The PR is no longer open and ready on this head and base branch.",
				}}, l)
				return
			}

			prs, complete, err := e.gh.ListPullRequests(ctx, b.repo(), b.BaseBranch)
			if err != nil {
				e.ghError(ctx, l, b, "list_pulls", err)
				endFinished(t, "revalidation_failed")
				return
			}
			counts, labels := readyHeads(b, prs)
			if !complete || counts[pr.HeadSHA] > 1 {
				for _, p := range prs {
					if p.HeadSHA == pr.HeadSHA {
						e.retainGate(b, p, &Gate{SharedHead: true, Labels: labels[pr.HeadSHA]}, false)
					}
				}
				endFinished(t, "shared_head")
				e.finish(parent, b, pr, run, sharedHeadOutcome(run, labels[pr.HeadSHA], e.cfg.Now()), l)
				return
			}
			listed := slices.IndexFunc(prs, func(p github.PullRequest) bool {
				return p.Number == pr.Number && p.HeadSHA == pr.HeadSHA && p.BaseRef == b.BaseBranch && !p.Draft
			})
			if listed < 0 {
				endFinished(t, "pr_changed")
				e.complete(ctx, b, run, Outcome{Conclusion: ConclusionCancelled, Output: github.CheckRunOutput{
					Title: "PR changed during review", Summary: "The PR is no longer open and ready on this head and base branch.",
				}}, l)
				return
			}
			currentPR := prs[listed] // Body/branch references can change on the same head.
			if in.gate == nil {
				in.gate = &Gate{ObservedLabels: []string{}}
			}
			before := in.gate.ApprovalNonce
			in.gate.observeLabels(gateLabels(b, currentPR.Labels), e.cfg.Now())
			events, err := e.gh.PullRequestLabelEvents(ctx, b.repo(), pr.Number)
			if err != nil {
				e.ghError(ctx, l, b, "label_events", err)
				in.gate, _ = e.retainGate(b, pr, in.gate, before != in.gate.ApprovalNonce)
				endFinished(t, "revalidation_failed")
				e.recordProgress(ctx, b, run, in.gate, rec, "Waiting for complete hold history.", l)
				return // Reattach the completed task once durable hold history is readable.
			}
			in.gate.observeLabelEvents(b, events)
			in.gate, _ = e.retainGate(b, pr, in.gate, before != in.gate.ApprovalNonce)
			built := in.compared // This process built the task's prompt.
			since, err := e.interdiff(ctx, b, currentPR, in, l)
			if err != nil {
				// The prompt already lowered late findings, so a review
				// assessed without the interdiff could pass on less than
				// a full review: wait for it instead.
				endFinished(t, "revalidation_failed")
				e.recordProgress(ctx, b, run, in.gate, rec, "Waiting for the changes since the previous review.", l)
				return // Reattach the completed task once the interdiff is readable.
			}
			if !built && since == nil && in.priorHead != "" && in.priorHead != currentPR.HeadSHA && !in.prior.Incomplete {
				// A task prompted in another process may have had an
				// interdiff GitHub no longer has; its reply may hold
				// lowered late findings, so review the whole change again.
				if next("GitHub no longer has the earlier reviewed head " + short(in.priorHead) + ", so the whole change is reviewed again.") {
					return
				}
				continue
			}
			res := e.outcome(parent, code, round, b, currentPR, t, in, rec.DecisionComment, l)
			// outcome records a parsed report on the code span; next records
			// an unusable one.
			codeRecorded = res.reason == ""
			if ctx.Err() != nil {
				continue // stop ends the review.
			}
			if res.reason != "" {
				if next(res.reason) {
					return
				}
				continue
			}
			if b.ItsaplanProject != "" {
				fresh := e.issueContext(ctx, b, currentPR, in.files)
				if len(fresh.Pending) > 0 || issueDigest(fresh) != rec.Issues {
					// The completed report only covers the old snapshot. Preserve
					// its findings and human holds, then review the same head anew.
					st, _ := LoadState(res.o.Output.Text)
					e.holdIssues(ctx, b, currentPR, run, st, fresh.Pending)
					return
				}
			}
			if e.finish(parent, b, currentPR, run, res.o, l) {
				e.recordFidelity(ctx, b, in.fidelity, l)
				// Observe only: the check and the comment are posted. The
				// arbiter runs after them, outside this review's slot.
				e.startArbiter(b, currentPR, in, l)
				if in.reuse != nil {
					// No task ran: its findings and usage were counted with the review that made them.
					if slices.ContainsFunc(res.a.Blocking, func(x Blocked) bool { return isGate(x.Finding) }) {
						e.notifyGate(ctx, b, l, "the review")
					}
				} else {
					e.observe(ctx, b, res.r, res.a, l)
					e.observeSession(ctx, b, t, res.session, l)
				}
			}
			return
		case errors.Is(err, kagent.ErrTaskNotFound):
			// Expired or never seen: the attempt's message finds or opens it.
			l.WarnContext(ctx, "review task not found; sending its message again", "task", rec.ID)
			e.m.KagentErrors.WithLabelValues(b.Name, "get_task").Inc()
			rec = recorded{Attempt: attempt, QuotaRetry: rec.QuotaRetry}
			e.sleep(ctx, e.cfg.TaskPoll)
			continue
		case err != nil:
			e.kagentError(ctx, l, b, "get_task", err)
		}
		// The task is read before its time runs out, so one that finished
		// in time is never timed out.
		if !e.cfg.Now().Before(rec.Sent.Add(e.cfg.Timeout)) {
			e.cancelTask(ctx, b, rec.ID, l)
			if next(fmt.Sprintf("its task did not finish within %s.", e.cfg.Timeout)) {
				return
			}
			continue
		}
		e.sleep(ctx, e.cfg.TaskPoll)
	}
}

func (e *Engine) sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// prComparison reads the diff between the two commits observed in the PR snapshot.
func (e *Engine) prComparison(ctx context.Context, b *Binding, pr github.PullRequest) (*github.CommitComparison, error) {
	if pr.BaseSHA == "" || pr.HeadSHA == "" {
		return nil, errors.New("missing pull request commit for invariant policy")
	}
	comparison, err := e.gh.CompareCommits(ctx, b.repo(), pr.BaseSHA, pr.HeadSHA)
	if err != nil {
		return nil, err
	}
	if comparison.MergeBase == "" {
		return nil, errors.New("comparison missing merge base for invariant policy")
	}
	return comparison, nil
}

func (e *Engine) comparisonSize(ctx context.Context, b *Binding, pr github.PullRequest, comparison *github.CommitComparison) (DiffSize, error) {
	files := comparison.Files
	if comparison.Truncated {
		full, err := e.gh.PullRequestSizeFiles(ctx, b.repo(), pr)
		if err != nil {
			return DiffSize{}, err
		}
		files = full
	}
	return measure(b, files), nil
}

// gather reads the PR's changed files and the previous round's state.
func (e *Engine) gather(ctx context.Context, b *Binding, pr github.PullRequest, l *slog.Logger) (*inputs, error) {
	files, err := e.gh.PullRequestFiles(ctx, b.repo(), pr.Number)
	if err != nil {
		e.ghError(ctx, l, b, "files", err)
		return nil, err
	}
	prior, head, unknown, err := e.previousState(ctx, b, pr)
	if err != nil {
		return nil, errors.Join(errPriorStateUnread, err)
	}
	if unknown != "" {
		l.WarnContext(ctx, "previous review state is incomplete; retaining the hold and asking for a full review", "reason", unknown)
	}
	comparison, err := e.prComparison(ctx, b, pr)
	if err != nil {
		return nil, err
	}
	base := comparison.MergeBase
	size, err := e.comparisonSize(ctx, b, pr, comparison)
	if err != nil {
		return nil, err
	}
	scopes := make(map[string]*RuleFile)
	for _, f := range files {
		if f.Status == "added" {
			for dir := path.Dir(f.Path); ; dir = path.Dir(dir) {
				scopes[path.Join(dir, invariantFile)] = nil
				if dir == "." || dir == "/" {
					break
				}
			}
		}
	}
	// One read of the base tree serves the policy and the fidelity record.
	gh := &treeMemo{GitHub: e.gh}
	policy, err := readInvariantPolicy(ctx, gh, b.repo(), base, scopes)
	if err != nil {
		e.ghError(ctx, l, b, "invariants", err)
		return nil, err
	}
	weakened, err := policy.weakened(ctx, gh, b.repo(), base, pr.HeadSHA, files)
	if err != nil {
		e.ghError(ctx, l, b, "invariants", err)
		return nil, err
	}
	gate := humanGate(b, changedPaths(files), pr.Labels, weakened)
	if prior.Gate.held() {
		if gate == nil {
			gate = &Gate{ObservedLabels: gateLabels(b, pr.Labels)}
		}
		gate.inherit(prior.Gate)
	}
	return &inputs{
		invariantScopes: scopes, invariantBase: base, issues: e.issueContext(ctx, b, pr, files),
		files: files, size: size, quotaDiff: quotaDiffDigest(b, pr), gate: gate,
		prior: prior, priorHead: head, priorUnknown: unknown,
		// Observe only: the record is made after the gate and feeds no verdict.
		fidelity: e.observeFidelity(ctx, gh, b, base, pr.HeadSHA, files, l),
		weakened: weakened,
	}, nil
}

// maxPreviousLookups bounds the earlier heads whose review check is read.
const maxPreviousLookups = 20

type historyKey struct {
	prKey
	head     string
	sameHead bool // Same-head replay and prior-state lookup can fail independently.
}

type historyRetry struct {
	delay time.Duration
	after time.Time
}

func (e *Engine) historyDeferred(key historyKey) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cfg.Now().Before(e.historyRetries[key].after)
}

func (e *Engine) recordHistoryRead(key historyKey, failed bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !failed {
		delete(e.historyRetries, key)
		return
	}
	if e.historyRetries == nil {
		e.historyRetries = make(map[historyKey]historyRetry)
	}
	retry, repeated := e.historyRetries[key]
	// Preserve the next-poll retry for an isolated failure.
	if repeated {
		retry.delay = min(max(time.Minute, 2*retry.delay), 8*time.Minute)
		retry.after = e.cfg.Now().Add(retry.delay)
	}
	e.historyRetries[key] = retry
}

// previousState reads the State kept by the review of the newest earlier
// head of the PR that has one, and that head. One GraphQL read lists the
// heads that carry a completed review check, or may carry one past what it
// lists; only those are read. A review
// that ended without a report keeps none and is skipped. When the search
// stops at a bound (an older timeline than was read, or more reviewed heads
// than maxPreviousLookups), unknown says so instead of starting fresh.
func (e *Engine) previousState(ctx context.Context, b *Binding, pr github.PullRequest) (st State, head, unknown string, err error) {
	key := historyKey{prKey{b.Name, pr.Number}, pr.HeadSHA, false}
	if e.historyDeferred(key) {
		return State{}, "", "", errPriorStateUnread
	}
	defer func() { e.recordHistoryRead(key, err != nil) }()

	hist, err := e.gh.PullRequestHeads(ctx, b.repo(), pr.Number, github.CheckRunFilter{Name: e.cfg.CheckName, AppID: e.cfg.AppID})
	if err == nil && hist.HeadSHA != pr.HeadSHA {
		err = errors.New("PR head changed during history read")
	}
	if err != nil {
		e.ghError(ctx, e.prLog(b, pr), b, "pull_request_heads", err)
		return State{}, "", "", err
	}
	return e.previousStateFrom(ctx, b, pr, hist)
}

type rootScan struct {
	head, before string
	revisit      bool
}

// invariant: HOME-650-1
// recoverRoots advances at most one page per open PR per poll. An empty
// cursor on a recorded head marks its history as fully examined.
func (e *Engine) recoverRoots(ctx context.Context, b *Binding, prs []github.PullRequest, complete bool) {
	if !complete {
		return
	}
	openHeads := map[string]bool{}
	for _, pr := range prs {
		openHeads[pr.HeadSHA] = true
	}
	listed := map[prKey]bool{}
	for _, pr := range prs {
		key := prKey{b.Name, pr.Number}
		listed[key] = true
		scan := e.rootScans[key]
		if scan.head != pr.HeadSHA || (scan.before == "" && scan.revisit) {
			scan = rootScan{head: pr.HeadSHA}
		} else if scan.before == "" {
			continue
		}
		page, err := e.gh.PullRequestHeadsBefore(ctx, b.repo(), pr.Number, github.CheckRunFilter{Name: e.cfg.CheckName, AppID: e.cfg.AppID}, scan.before)
		if err == nil && page.HeadSHA != pr.HeadSHA {
			err = errors.New("PR head changed during history read")
		}
		if err != nil {
			e.ghError(ctx, e.prLog(b, pr), b, "pull_request_heads", err)
			continue
		}
		if !e.endPreviousHead(ctx, b, pr, page, openHeads, &scan) {
			continue
		}
		scan.before = ""
		if page.Truncated {
			scan.before = page.StartCursor
		}
		e.rootScans[key] = scan
	}
	for key := range e.rootScans {
		if key.binding == b.Name && !listed[key] {
			delete(e.rootScans, key)
		}
	}
}

// closedScanBackoff spaces closed-PR scans after a refused read or write,
// so a head that keeps failing costs one pass per interval, not per poll.
const closedScanBackoff = 5 * time.Minute

// endClosedReviews reconciles recent closures once per process. Keep the
// window fixed across retries so a refused write cannot age out. Only heads
// with an in-progress check of the App need a REST read.
func (e *Engine) endClosedReviews(ctx context.Context, b *Binding) bool {
	prs, _, err := e.gh.PullRequestsUpdatedSince(ctx, b.repo(), b.closedScanSince)
	if err != nil {
		e.ghError(ctx, e.log, b, "recent_closed_pulls", err)
		b.closedScanAfter = e.cfg.Now().Add(closedScanBackoff)
		return false
	}
	done, failed := true, false
	seen := map[int]bool{}
	for _, pr := range slices.Backward(prs) {
		if b.closedFinished[pr.Number] || seen[pr.Number] {
			continue
		}
		seen[pr.Number] = true
		if pr.State != "closed" || pr.BaseRef != b.BaseBranch || pr.UpdatedAt.Before(b.closedScanSince) {
			continue
		}
		cursor := b.closedPages[pr.Number]
		hist, err := e.gh.PullRequestHeadsPage(ctx, b.repo(), pr.Number, github.CheckRunFilter{Name: e.cfg.CheckName, AppID: e.cfg.AppID}, cursor, maxPreviousLookups)
		if err == nil && hist.HeadSHA != pr.HeadSHA {
			err = errors.New("PR head changed during history read")
		}
		if err != nil {
			e.ghError(ctx, e.prLog(b, pr.PullRequest), b, "pull_request_heads", err)
			done, failed = false, true
			continue
		}
		seenHeads := map[string]bool{}
		// The final head is read unless the timeline reports its state.
		if cursor == "" && !slices.ContainsFunc(hist.Heads, func(h github.Head) bool { return h.SHA == pr.HeadSHA }) {
			hist.Heads = append(hist.Heads, github.Head{SHA: pr.HeadSHA, Active: true})
		}
		pageOK := true
		for _, head := range slices.Backward(hist.Heads) {
			if !head.Active || seenHeads[head.SHA] {
				continue
			}
			seenHeads[head.SHA] = true
			run, err := e.reviewCheck(ctx, b, head.SHA)
			if err != nil {
				pageOK = false
				continue
			}
			if _, ok := resumedTrace(run); !ok || run.Status != "in_progress" || run.ExternalID != MessageID(b.repo(), pr.Number, head.SHA) {
				continue
			}
			if !e.complete(ctx, b, run, Outcome{Conclusion: ConclusionCancelled, Output: github.CheckRunOutput{
				Title: "Review cancelled", Summary: "The pull request closed.",
			}}, e.prLog(b, pr.PullRequest)) {
				pageOK = false
			}
		}
		if pageOK && !hist.Truncated {
			b.closedFinished[pr.Number] = true
			continue
		}
		done = false
		if pageOK {
			b.closedPages[pr.Number] = hist.StartCursor
		} else {
			failed = true
		}
	}
	if failed {
		b.closedScanAfter = e.cfg.Now().Add(closedScanBackoff)
	}
	return done
}

// endPreviousHead completes the PR's in-progress checks on its earlier
// heads as cancelled when a check records a review root and no worker in
// this process holds it. This covers a process that stopped during a quota
// wait and pushes that replaced the head before the restart: complete ends
// each recorded root once. Only heads flagged by the filtered check query need a REST read.
// A refused read or completion leaves the page eligible for retry.
func (e *Engine) endPreviousHead(ctx context.Context, b *Binding, pr github.PullRequest, hist *github.HeadHistory, openHeads map[string]bool, scan *rootScan) bool {
	readAll := true
	seen := map[string]bool{pr.HeadSHA: true}
	for i := len(hist.Heads) - 1; i >= 0; i-- {
		prev := hist.Heads[i].SHA
		if !hist.Heads[i].Active || seen[prev] {
			continue
		}
		seen[prev] = true
		key := headKey{b.Name, prev}
		if e.isRunning(key) {
			scan.revisit = true
			continue
		}
		var current *github.CheckRun
		if openHeads[prev] {
			var err error
			current, err = e.reviewCheck(ctx, b, prev)
			if err != nil || current == nil {
				readAll = false
				continue
			}
		}
		l := e.log.With("binding", b.Name, "repo", b.repo(), "pr", pr.Number, "sha", prev)
		runs, err := e.gh.ListCheckRuns(ctx, b.repo(), prev, github.CheckRunFilter{Name: e.cfg.CheckName, AppID: e.cfg.AppID, All: true, Status: "in_progress"})
		if err != nil {
			e.ghError(ctx, l, b, "check_runs", err)
			readAll = false
			continue
		}
		for i := range runs {
			run := &runs[i]
			if run.HeadSHA != prev || run.AppID != e.cfg.AppID || run.Name != e.cfg.CheckName || run.ExternalID != MessageID(b.repo(), pr.Number, prev) {
				continue
			}
			if _, ok := resumedTrace(run); !ok {
				continue
			}
			// A shared SHA still uses the latest check. An older run hidden
			// beneath it can finish without changing the visible check.
			if current != nil && run.ID >= current.ID {
				scan.revisit = true
				continue
			}
			if !e.complete(ctx, b, run, Outcome{Conclusion: ConclusionCancelled, Output: github.CheckRunOutput{Title: "Review cancelled", Summary: "A newer head of the PR replaced this one."}}, l) {
				readAll = false
			}
		}
	}
	return readAll
}

func (e *Engine) previousStateFrom(ctx context.Context, b *Binding, pr github.PullRequest, hist *github.HeadHistory) (st State, head, unknown string, err error) {
	// This PR's own reviews decide. Only a PR that has none on any earlier
	// head (a replacement PR) inherits the reviews of its shared commits,
	// so another PR's checkpoint never stops the walk before this PR's own
	// older history.
	// NoReport advances the round without supplying findings or an interdiff base.
	var exhaustedRound int
	defer func() { st.Round = max(st.Round, exhaustedRound) }()
	truncated := func() (State, string, string, error) {
		return State{Incomplete: true}, "", "its timeline has more commit and push events than the reviewer reads", nil
	}
	for _, inherit := range []bool{false, true} {
		if inherit && hist.Truncated {
			// This PR's own review may lie beyond the visible timeline.
			return truncated()
		}
		st, head, unknown, found, err := e.previousStateWalk(ctx, b, pr, hist, inherit, &exhaustedRound)
		if err != nil || found {
			return st, head, unknown, err
		}
	}
	return State{}, "", "", nil
}

func (e *Engine) previousStateWalk(ctx context.Context, b *Binding, pr github.PullRequest, hist *github.HeadHistory, inherit bool, exhaustedRound *int) (st State, head, unknown string, found bool, err error) {
	var merged State
	seen := map[string]bool{pr.HeadSHA: true}
	looked := 0
	for i := len(hist.Heads) - 1; i >= 0; i-- {
		h := hist.Heads[i]
		if seen[h.SHA] || !h.Checked {
			continue
		}
		seen[h.SHA] = true
		if looked == maxPreviousLookups {
			return State{Incomplete: true}, "", fmt.Sprintf("more than %d earlier heads carry a review check", maxPreviousLookups), true, nil
		}
		looked++
		run, st, lost, err := e.statefulReview(ctx, b, pr.Number, h.SHA, inherit, exhaustedRound)
		if err != nil {
			return State{}, "", "", true, err
		}
		if run == nil {
			if lost {
				return State{Incomplete: true}, "", "a review check of an earlier head keeps no readable review state", true, nil
			}
			continue
		}
		if inherit {
			// Recovery replays this PR's own reports. Missing foreign history
			// stays incomplete alongside findings from other shared heads.
			if head == "" {
				head, merged = h.SHA, st
			} else {
				mergeInheritedState(&merged, st)
			}
			if st.Incomplete {
				unknown = "an inherited review state is incomplete"
			}
			continue
		}
		if st.Incomplete {
			recovered, rec := e.recoverState(ctx, b, pr, run, st)
			if rec == replayDone {
				return recovered, h.SHA, "", true, nil
			}
			if rec == replayUnread {
				return State{}, "", "", false, errPriorStateUnread
			}
			return recovered, h.SHA, "the earlier review state is incomplete; known findings still require accounting and missing history keeps the check blocked", true, nil
		}
		return st, h.SHA, "", true, nil
	}
	return merged, head, unknown, head != "", nil
}

func mergeInheritedState(merged *State, st State) {
	merged.Incomplete = merged.Incomplete || st.Incomplete
	merged.Overflow = merged.Overflow || st.Overflow
	merged.Blocking = mergeFindings(merged.Blocking, st.Blocking)
	merged.Capped = mergeFindings(merged.Capped, st.Capped)
	// A blocker on any shared head needs accounting at its highest severity.
	merged.Capped = slices.DeleteFunc(merged.Capped, func(f Finding) bool {
		i := slices.IndexFunc(merged.Blocking, func(b Finding) bool { return b.ID == f.ID })
		if i < 0 {
			return false
		}
		if rank(f.Severity) < rank(merged.Blocking[i].Severity) {
			merged.Blocking[i] = f
		}
		return true
	})
	if st.Gate != nil {
		if merged.Gate == nil {
			merged.Gate = &Gate{}
		}
		merged.Gate.Findings = mergeFindings(merged.Gate.Findings, st.Gate.Findings)
	}
}

// statefulReview is the newest completed review check on sha that keeps
// review state. A later run that keeps none (a review that ended without a
// report, a split request, a cancelled attempt) does not hide it. lost says
// a newer completed run that is none of these keeps no readable state.
func (e *Engine) statefulReview(ctx context.Context, b *Binding, pr int, sha string, inherit bool, exhaustedRound *int) (run *github.CheckRun, st State, lost bool, err error) {
	runs, err := e.gh.ListCheckRuns(ctx, b.repo(), sha, github.CheckRunFilter{Name: e.cfg.CheckName, AppID: e.cfg.AppID, All: true})
	if err != nil {
		e.ghError(ctx, e.log.With("binding", b.Name, "repo", b.repo(), "sha", sha), b, "check_runs", err)
		return nil, State{}, false, err
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].ID > runs[j].ID })
	// This PR's own newest review is its state for the commit. With inherit
	// (a PR with no review of its own), every other review of the shared
	// commit is merged fail-closed: a newer clean review must not hide an
	// older incomplete or blocking one.
	var inherited *github.CheckRun
	var merged State
	sources := map[string]bool{}
	for i := range runs {
		r := &runs[i]
		if r.Name != e.cfg.CheckName || r.AppID != e.cfg.AppID || r.HeadSHA != sha || r.Status != "completed" ||
			r.Title == "Split this PR" || r.Conclusion == ConclusionCancelled {
			continue
		}
		if r.Title == "No review report" {
			if r.ExternalID == MessageID(b.repo(), pr, sha) {
				if saved, ok := LoadState(r.Text); ok {
					*exhaustedRound = max(*exhaustedRound, saved.Round)
				}
			}
			continue
		}
		if r.ExternalID != MessageID(b.repo(), pr, sha) {
			if !inherit || sources[r.ExternalID] {
				continue // Only each source PR's newest review of the commit counts.
			}
			sources[r.ExternalID] = true
			st, ok := LoadState(r.Text)
			if !ok {
				// Keep the readable sources' findings; the gap keeps it incomplete.
				st = State{Incomplete: true}
			}
			if inherited == nil {
				inherited, merged = r, st
				merged.Blocking, merged.Capped = slices.Clone(st.Blocking), slices.Clone(st.Capped)
				if merged.Gate != nil {
					g := *merged.Gate
					g.Findings = slices.Clone(g.Findings)
					merged.Gate = &g
				}
				continue
			}
			mergeInheritedState(&merged, st)
			continue
		}
		if st, ok := LoadState(r.Text); ok {
			return r, st, false, nil
		}
		return nil, State{}, true, nil
	}
	if inherited != nil {
		return inherited, merged, false, nil
	}
	return nil, State{}, false, nil
}

// mergeFindings adds each finding of more to list, keeping the higher
// severity of a shared ID.
func mergeFindings(list, more []Finding) []Finding {
	for _, f := range more {
		if i := slices.IndexFunc(list, func(o Finding) bool { return o.ID == f.ID }); i < 0 {
			list = append(list, f)
		} else if rank(f.Severity) < rank(list[i].Severity) {
			list[i] = f
		}
	}
	return list
}

// decisionsChanged re-checks the decisions of Joe's that a completed run's
// review relied on (State.Decisions). unread is a failed read: the pass
// cannot be confirmed on this poll.
func (e *Engine) decisionsChanged(ctx context.Context, b *Binding, pr github.PullRequest, run *github.CheckRun) (changed bool, trigger int64, unread bool) {
	if run == nil || run.Status != "completed" {
		return false, 0, false
	}
	st, ok := LoadState(run.Text)
	failed := run.Conclusion == ConclusionFailure && len(st.Blocking) > 0 && run.Title != "No review report"
	if !ok || (!failed && len(st.Decisions) == 0) {
		return false, 0, false
	}
	comments, _, err := e.trustedComments(ctx, b, pr)
	if err != nil {
		e.ghError(ctx, e.prLog(b, pr), b, "comments", err)
		return false, 0, len(st.Decisions) > 0
	}
	d := joeDecisions(b, pr, comments)
	if failed {
		for _, c := range d.Comments {
			if c.ID <= st.DecisionComment {
				continue
			}
			for _, f := range st.Blocking {
				if namesID(c.Body, f.ID) {
					trigger = max(trigger, c.ID)
					break
				}
			}
		}
	}
	return !d.Hold(st.Decisions), trigger, false
}

func machineComment(body string) bool {
	body = strings.TrimSpace(body)
	for _, marker := range config.DefaultMachineCommentMarkers {
		if strings.HasPrefix(body, marker) {
			return true
		}
	}
	return false
}

func authorControlsComment(c github.Comment) bool {
	return !c.ViaApp && ((c.Editor == "" && c.LastEditedAt == nil) || (c.Editor != "" && c.LastEditedAt != nil && strings.EqualFold(c.Editor, c.Author)))
}

// joeDecisions are the trusted comments by a human approver: Joe's, not
// those of every login whose comments reach the prompt.
func joeDecisions(b *Binding, pr github.PullRequest, comments []github.Comment) Decisions {
	d := Decisions{Repo: b.repo(), Number: pr.Number}
	for _, c := range comments {
		if authorControlsComment(c) && containsFold(b.HumanApprovers, c.Author) && !machineComment(c.Body) {
			d.Comments = append(d.Comments, c)
		}
	}
	return d
}

// replay is the outcome of a replay of earlier review history.
type replay int

const (
	// replayUnread: a GitHub or kagent read failed. The evidence can
	// still exist, so the caller keeps the state incomplete and retries.
	replayUnread replay = iota
	// replayGap: the history cannot be replayed (gap). A retry cannot
	// recover it.
	replayGap
	replayDone
)

func (e *Engine) retrySameHeadHistory(ctx context.Context, b *Binding, pr github.PullRequest, run *github.CheckRun, saved State) (State, replay) {
	key := historyKey{prKey{b.Name, pr.Number}, pr.HeadSHA, true}
	if e.historyDeferred(key) {
		return saved, replayUnread
	}
	st, result := e.recoverState(ctx, b, pr, run, saved)
	e.recordHistoryRead(key, result == replayUnread)
	return st, result
}

// recoverState replays original reports back to a complete v2 checkpoint or
// the beginning of a complete PR timeline. It never infers resolution from a
// passing conclusion. Lossless legacy snapshots can reconstruct findings
// from expired tasks, but cannot prove their resolution. A failed read
// leaves the caller blocked until a later poll. Bounds, ambiguous
// identities, invalid reports and lost history (an expired task whose legacy
// record is lossy) are gaps: the state stays incomplete and blocked, and no
// approval clears it. A new PR is the way out.
func (e *Engine) recoverState(ctx context.Context, b *Binding, pr github.PullRequest, run *github.CheckRun, saved State) (State, replay) {
	var known []Finding        // Every readable earlier finding, for gap.
	overflow := saved.Overflow // Any earlier overflowed checkpoint on the walk.
	unread := func() (State, replay) { return saved, replayUnread }
	gap := func() (State, replay) { return carryKnown(saved, known, overflow), replayGap }
	hist, err := e.gh.PullRequestHeads(ctx, b.repo(), pr.Number, github.CheckRunFilter{Name: e.cfg.CheckName, AppID: e.cfg.AppID})
	if err == nil && hist.HeadSHA != pr.HeadSHA {
		err = errors.New("PR head changed during history read")
	}
	if err != nil {
		return unread()
	}
	type originalReport struct {
		id       int64
		head     string
		reply    string
		legacy   bool
		stored   State
		snapshot bool
	}
	var reports []originalReport
	seenHeads, seenTasks := map[string]bool{}, map[string]int{}
	prior := State{Blocking: []Finding{}}
	started, anchored := false, false
	lastHead := ""
	looked := 0
heads:
	for i := len(hist.Heads) - 1; i >= 0; i-- {
		h := hist.Heads[i]
		if h.SHA == run.HeadSHA {
			started = true
		}
		if !started || (!h.Checked && h.SHA != run.HeadSHA) {
			continue
		}
		if seenHeads[h.SHA] {
			if h.SHA != lastHead {
				return gap() // A return to an earlier head has ambiguous ancestry.
			}
			continue
		}
		lastHead = h.SHA
		seenHeads[h.SHA] = true
		looked++
		if looked > maxPreviousLookups {
			return gap()
		}
		runs, err := e.gh.ListCheckRuns(ctx, b.repo(), h.SHA, github.CheckRunFilter{Name: e.cfg.CheckName, AppID: e.cfg.AppID, All: true})
		if err != nil {
			return unread()
		}
		if len(runs) == 0 {
			return unread() // A checked timeline head cannot disappear: an inconsistent read.
		}
		sort.Slice(runs, func(i, j int) bool { return runs[i].ID > runs[j].ID })
		needsReport, foundReport := false, false
		var orphans []Finding
		firstReport := len(reports)
		for _, old := range runs {
			if old.Name != e.cfg.CheckName || old.AppID != e.cfg.AppID || old.HeadSHA != h.SHA || old.Status != "completed" {
				continue
			}
			if old.ExternalID != MessageID(b.repo(), pr.Number, h.SHA) {
				return gap()
			}
			if old.Title == "No review report" || old.Title == "Split this PR" {
				continue // These service outcomes contain no new model report.
			}
			if corruptState(old.Text) {
				return gap() // Its review state cannot be read.
			}
			st, ok := LoadState(old.Text)
			if !ok {
				return gap() // A completed review of ours that kept no state.
			}
			if !st.Incomplete && st.Blocking == nil {
				continue // No completed report, only attempt/gate bookkeeping.
			}
			if ok && !st.Incomplete && st.Blocking != nil {
				prior, anchored = st, true
				break heads
			}
			known = append(known, st.Previous()...)
			overflow = overflow || st.Overflow
			needsReport = needsReport || ok
			taskID := e.sourceTask(b, &old, st)
			if taskID == "" {
				if st.Overflow || !st.LegacyTask {
					return gap() // Its dropped findings have no report to replay.
				}
				// A legacy gate replacement can refer to an older report on
				// this head. That report must cover every finding it keeps.
				orphans = append(orphans, st.Previous()...)
				continue
			}
			foundReport = true
			if index, seen := seenTasks[taskID]; seen {
				// A gate replacement references its original report. Its later
				// check ID must not reorder that report after another head.
				if old.ID < reports[index].id {
					reports[index].id = old.ID
					reports[index].head = old.HeadSHA
					reports[index].stored = st
					_, reports[index].snapshot = legacySnapshot(old.Text)
				}
				reports[index].legacy = reports[index].legacy || st.LegacyTask
				continue
			}
			if len(taskID) > 200 || len(reports) >= maxPreviousLookups {
				return gap()
			}
			task, err := e.tasks.GetTask(ctx, b.Agent, taskID)
			if err != nil && !errors.Is(err, kagent.ErrTaskNotFound) {
				return unread() // Only a missing task is expired history.
			}
			reply := ""
			if err == nil && task != nil && task.ID == taskID && (task.Status.State == kagent.StateCompleted || task.Status.State == kagent.StateInputRequired) {
				reply = ReplyText(task)
			}
			_, snapshot := legacySnapshot(old.Text)
			seenTasks[taskID] = len(reports)
			reports = append(reports, originalReport{id: old.ID, head: old.HeadSHA, reply: reply, legacy: st.LegacyTask, stored: st, snapshot: snapshot})
		}
		if needsReport && !foundReport {
			return gap()
		}
		covered := map[string]bool{}
		for _, r := range reports[firstReport:] {
			for _, f := range r.stored.Previous() {
				covered[f.ID] = true
			}
		}
		for _, f := range orphans {
			if !covered[f.ID] {
				return gap() // No report on this head can account for it.
			}
		}
	}
	if !started || len(reports) == 0 || (!anchored && hist.Truncated) {
		return gap()
	}
	sort.Slice(reports, func(i, j int) bool { return reports[i].id < reports[j].id })
	var currentIssues *IssueContext
	readIssues := false
	var decisions Decisions
	readDecisions := false
	goalIDs := regexp.MustCompile(`^` + regexp.QuoteMeta(b.ItsaplanProject) + `-[1-9][0-9]*:goal(:|$)`)
	for _, r := range reports {
		var report *Report
		if r.reply == "" {
			if r.stored.ModelDigest != "" {
				return gap()
			}
			if !r.snapshot {
				// A task without a reply, or an expired task whose legacy
				// record is lossy, cannot be replayed.
				return gap()
			}
			// A snapshot can recover identities, but absence is not evidence
			// of a fix or acceptance. A later report must account for them.
			report = &Report{Findings: r.stored.Previous()}
		} else {
			var err error
			report, err = parseReport(r.reply, r.legacy)
			if err != nil {
				return gap()
			}
			if strings.HasPrefix(r.stored.ModelDigest, "v2:") {
				// The service derived and verified the runs; the reply's
				// receipts are not evidence. Restore the bound findings and
				// replace any agent finding with the same identity.
				if modelFindingsDigest(r.stored.ModelFindings) != r.stored.ModelDigest {
					return gap()
				}
				report.ModelRuns = nil
				report.Findings = slices.DeleteFunc(report.Findings, func(f Finding) bool {
					return slices.ContainsFunc(r.stored.ModelFindings, func(m Finding) bool { return m.ID == f.ID })
				})
				report.Findings = append(report.Findings, r.stored.ModelFindings...)
			} else if r.stored.ModelDigest != "" {
				// Earlier states bound the agent's own receipts.
				if modelDigest(report.ModelRuns) != r.stored.ModelDigest || report.applyModelRuns(r.head, nil) != nil {
					return gap()
				}
			} else if r.stored.Overflow && len(report.ModelRuns) > 0 {
				return gap()
			}
			// Task replies never contain the service's issue evidence. Keep
			// known service findings, including when the model claims a fix.
			issues := &IssueContext{}
			for _, f := range r.stored.Blocking {
				if strings.HasPrefix(f.ID, "itsaplan:unverified:") || strings.HasPrefix(f.ID, "projects/factory/connector/specs/work_item_writer.tla:") {
					issues.Findings = append(issues.Findings, f)
				}
			}
			applyIssueFindings(report, issues)
		}
		if b.ItsaplanProject != "" {
			key, goal := r.stored.GoalKey, r.stored.Goal
			if goal != nil && (goal.Head != r.head || goal.Digest != r.stored.IssueDigest) {
				return gap()
			}
			if key == "" && r.stored.IssueDigest != "" && !r.snapshot {
				// Legacy answers did not store their issue key. A lossless
				// snapshot can carry its known goals; a clipped one needs the
				// exact evidence digest to reconstruct any omitted identities.
				if !readIssues {
					files, err := e.gh.PullRequestFiles(ctx, b.repo(), pr.Number)
					if err != nil {
						return unread()
					}
					readIssues, currentIssues = true, e.issueContext(ctx, b, pr, files)
				}
				if currentIssues == nil || len(currentIssues.Pending) > 0 {
					return unread() // The issue evidence could not be read.
				}
				if issueDigest(currentIssues) != r.stored.IssueDigest {
					return gap()
				}
				key = goalKey(currentIssues)
			}
			if key != "" && issueNumber(key, b.ItsaplanProject) == 0 {
				return gap()
			}
			// The code review cannot clear goal findings, including during
			// replay. Only a bound goal answer can resolve them. Re-add known
			// service findings when an older snapshot has no bound answer.
			restoreExposures(report, prior)
			replayGoal(report, prior.Previous(), b.ItsaplanProject, key, goal)
			known := &IssueContext{}
			for _, f := range r.stored.Blocking {
				if goalIDs.MatchString(f.ID) {
					known.Findings = append(known.Findings, f)
				}
			}
			applyIssueFindings(report, known)
		}
		// Revalidate accepted highs during replay too. Expired-task snapshots
		// retain their decision stamps; original replies reconstruct them
		// under the full finding IDs, including formerly clipped v1 stamps.
		carried := slices.Clone(prior.Decisions)
		if r.reply == "" {
			for _, d := range r.stored.Decisions {
				if !slices.Contains(carried, d) {
					carried = append(carried, d)
				}
			}
		}
		needsDecisions := len(carried) > 0 || slices.ContainsFunc(report.Previous, func(p Previous) bool {
			return strings.HasPrefix(strings.ToLower(strings.TrimSpace(p.Note)), "decision:")
		})
		if needsDecisions && !readDecisions {
			comments, _, err := e.trustedComments(ctx, b, pr)
			if err != nil {
				return unread()
			}
			decisions, readDecisions = joeDecisions(b, pr, comments), true
		}
		decisions.Carried = carried
		// A historical account cannot accept the edited text of a comment.
		// Match the saved hash as well as the current author and link. v1
		// stamped a clipped ID; the original report supplies its full ID.
		for i, p := range report.Previous {
			if p.Status != StatusJustified || withdrawn(p.Note) {
				continue
			}
			stamp := decisions.decided(p.Note, p.ID, SeverityHigh)
			cited := decisions.citedIDs(p.Note)
			verified := false
			for _, old := range r.stored.Decisions {
				identity := old.Finding == p.ID || r.legacy && old.Finding == clip(p.ID, maxTitle)
				if !identity || !slices.Contains(cited, old.ID) {
					continue
				}
				if decisions.holds(old) {
					verified = verified || stamp != nil && stamp.ID == old.ID
				} else if r.reply != "" && old.UpdatedAt == "" {
					// Restore the cutoff even if the edited comment no longer
					// names this finding or has disappeared altogether.
					old.Finding = p.ID
					decisions.Carried = append(decisions.Carried, old)
				}
			}
			if stamp != nil && !verified {
				report.Previous[i].Status = StatusOpen
			}
		}
		a := AssessDecided(report, prior.Previous(), decisions)
		a.Earlier, a.EarlierPartial = decisions.Revalidate(prior.Cleared), true // Recovery cannot certify the complete cleared record.
		optionalIDs := optionalReviewIDs(prior.OptionalIDs, report, a)
		prior = stateOf(a, report, &Gate{Findings: a.Gated})
		prior.OptionalIDs = optionalIDs
	}
	// Keep the current gate's approval baseline and sticky service holds.
	// Its model findings come from the complete replay, never the lossy list.
	gate := &Gate{}
	if saved.Gate != nil {
		*gate = *saved.Gate
	}
	gate.Findings = nil
	if prior.Gate != nil {
		gate.Findings = prior.Gate.Findings
	}
	prior.Gate, prior.TaskID, prior.LegacyTask = gate, saved.TaskID, saved.LegacyTask
	prior.IssueDigest, prior.IssuesPending = saved.IssueDigest, saved.IssuesPending
	prior.PendingResolutions = saved.PendingResolutions
	prior.Round = saved.Round
	prior.Goal, prior.GoalKey = saved.Goal, saved.GoalKey
	prior.Semgrep = saved.Semgrep
	prior.ModelDigest, prior.ModelFindings = saved.ModelDigest, saved.ModelFindings
	if b.ItsaplanProject != "" && issueReader(b, pr) {
		// Replay cannot reconstruct service findings omitted by legacy caps
		// or overflow. Recheck current evidence in a fresh review before pass.
		prior.IssuesPending = true
	}
	return prior, replayDone
}

// carryKnown is the state of a head whose review history has a gap. It
// stays incomplete: no review can show that a blocker it never saw is
// resolved. It carries every readable earlier finding, from older legacy
// snapshots too, unless a later report on this head already had them as its
// prior (saved is no legacy report).
func carryKnown(saved State, known []Finding, overflow bool) State {
	st := saved
	st.Incomplete = true
	st.Overflow = st.Overflow || overflow
	if !saved.LegacyTask {
		return st
	}
	gate := &Gate{}
	if saved.Gate != nil {
		*gate = *saved.Gate
	}
	gate.Findings = slices.Clone(gate.Findings)
	st.Blocking = slices.Clone(st.Blocking)
	if st.Blocking == nil {
		st.Blocking = []Finding{}
	}
	for _, f := range known {
		list := &st.Blocking
		if isGate(f) {
			list = &gate.Findings
		}
		if i := slices.IndexFunc(*list, func(o Finding) bool { return o.ID == f.ID }); i < 0 {
			*list = append(*list, f)
		} else if rank(f.Severity) < rank((*list)[i].Severity) {
			(*list)[i] = f
		}
	}
	if gate.Needed() || saved.Gate != nil {
		st.Gate = gate
	}
	return st
}

// gateFindings counts a gate's human-gate findings.
func gateFindings(g *Gate) int {
	if g == nil {
		return 0
	}
	return len(g.Findings)
}

func (e *Engine) sourceTask(b *Binding, run *github.CheckRun, st State) string {
	if st.TaskID != "" {
		return st.TaskID
	}
	if original, ok := LoadState(run.Text); ok && original.TaskID != "" {
		return original.TaskID
	}
	if st.Incomplete && !st.LegacyTask {
		return "" // A v2 overflow without its task reference cannot be replayed.
	}
	// Legacy checks have no structured reference. Only the service footer
	// at the end (optionally followed by enqueue history) supplies one.
	prefix := fmt.Sprintf("Reviewed %s by the kagent agent `%s/%s` as task `", short(run.HeadSHA), b.Agent.Namespace, b.Agent.Name)
	if at := strings.LastIndex(run.Summary, prefix); at >= 0 {
		id, _, _ := strings.Cut(run.Summary[at+len(prefix):], "`")
		footer := e.footer(b, github.PullRequest{HeadSHA: run.HeadSHA}, id)
		if tail, ok := strings.CutPrefix(run.Summary[at:], footer); ok {
			tail = strings.TrimSpace(tail)
			if tail == "" || strings.HasPrefix(tail, enqueuedMarker) {
				return id
			}
		}
	}
	return ""
}

// trustedComments are the PR's review bodies and comments from trusted
// logins; dropped counts the others.
func (e *Engine) trustedComments(ctx context.Context, b *Binding, pr github.PullRequest) (out []github.Comment, dropped int, err error) {
	reviews, err := e.gh.PullRequestReviews(ctx, b.repo(), pr.Number)
	if err != nil {
		return nil, 0, err
	}
	comments, err := e.gh.PullRequestComments(ctx, b.repo(), pr.Number)
	if err != nil {
		return nil, 0, err
	}
	for _, r := range reviews {
		comments = append(comments, github.Comment{Author: r.Author, Body: r.Body})
	}
	for _, c := range comments {
		switch {
		case machineComment(c.Body):
			dropped++
		case strings.TrimSpace(c.Body) == "", e.ownComment(c), e.cfg.Semgrep != nil && strings.EqualFold(c.Author, semgrepAuthor):
		case authorControlsComment(c) && containsFold(b.TrustedCommenters, c.Author):
			out = append(out, c)
		default:
			dropped++
		}
	}
	if len(out) > maxComments {
		out = out[len(out)-maxComments:]
	}
	return out, dropped, nil
}

// decisionPrompt is the stamp of each of Joe's decision comments a review
// task shows, and the highest such comment ID.
func decisionPrompt(b *Binding, pr github.PullRequest, comments []github.Comment) (stamps []DecisionStamp, highest int64) {
	for _, c := range joeDecisions(b, pr, comments).Comments {
		highest = max(highest, c.ID)
		if c.ID > 0 && c.UpdatedAt != "" {
			stamps = append(stamps, DecisionStamp{ID: c.ID, Hash: bodyHash(c.Body), UpdatedAt: c.UpdatedAt})
		}
	}
	return stamps, highest
}

// message builds an attempt's review task, including its quota retry identity.
// It is built once per dispatch:
// kagent rejects a message ID sent again with other content. A message that
// resumes the previous head's session names it and adds "/resume" to its
// ID; any other names no session, so kagent opens a fresh one for it.
func (e *Engine) message(ctx context.Context, b *Binding, pr github.PullRequest, run *github.CheckRun, in *inputs, attempt, quotaRetry int, refused bool, l *slog.Logger) (*kagent.Message, error) {
	repo := b.repo()
	rules, err := LoadRules(ctx, e.gh, repo, b.BaseBranch, changedPaths(in.files), b.ContextDocs)
	if err != nil {
		e.ghError(ctx, l, b, "rules", err)
		return nil, err
	}
	comments, dropped, err := e.trustedComments(ctx, b, pr)
	if err != nil {
		e.ghError(ctx, l, b, "comments", err)
		return nil, err
	}
	in.promptVersions, in.decisionComment = decisionPrompt(b, pr, comments)
	in.basis = reviewBasis(b, pr, comments, rules, e.promptRevision(ctx, b, l), e.cfg.ModelChecks)
	cited := e.citedEvidence(ctx, b, pr, l)
	interdiff, err := e.interdiff(ctx, b, pr, in, l)
	if err != nil {
		return nil, err
	}
	scope, err := e.laterScope(ctx, b, pr, in, l)
	if err != nil {
		return nil, err
	}
	if !in.prior.ClearedComplete() {
		scope = nil // A fixed finding missing from the record could be lowered.
	}
	commits := e.commitMessages(ctx, b, pr, in.priorHead, l)
	plan := sessionPlan{rules: rulesDigest(rules)}
	plan.resume, plan.reason = e.resumable(ctx, b, pr, in, attempt, refused, l)
	if plan.reason == reasonUnsettled || plan.reason == reasonUnreadable {
		return nil, errUnsettledTurn
	}
	pin := PromptInput{
		ModelChecks: e.cfg.ModelChecks,
		Repo:        repo, Number: pr.Number, URL: pr.URL, Base: b.BaseBranch, SHA: pr.HeadSHA,
		Title: pr.Title, Body: pr.Body, Author: pr.Author, Files: in.files, Rules: rules,
		OptionalIDs: in.prior.OptionalIDs, Previous: in.prior.Previous(), Cleared: joeDecisions(b, pr, comments).Revalidate(in.prior.Cleared), PreviousHead: in.priorHead, Interdiff: interdiff, Scope: scope, PreviousUnknown: in.priorUnknown,
		Resumed: plan.resume != nil, RulesHeld: plan.resume != nil && plan.rules != "" && plan.resume.Rules == plan.rules,
		Comments: comments, DroppedComments: dropped, Cited: cited, Commits: &commits, Gate: in.gate, Attempt: attempt,
		InvariantScopes: in.invariantScopes, InvariantBase: in.invariantBase, CheckName: e.cfg.CheckName, Semgrep: in.semgrep,
	}
	text, scopeName := Prompt(pin), pin.ReviewScope()
	trace.SpanFromContext(ctx).SetAttributes(attribute.String("review.scope", scopeName))
	id, contextID := AttemptMessageID(repo, pr.Number, pr.HeadSHA, run.ID, attempt), ""
	if plan.resume != nil {
		id, contextID = id+"/resume", plan.resume.ContextID
	}
	// The immutable receipt must name the exact ID sent to kagent, including
	// replacement tasks after quota resets. Never mutate it after recording.
	if quotaRetry > 0 {
		id += fmt.Sprintf("/quota-%d", quotaRetry)
	}
	in.plan = plan
	msg := &kagent.Message{
		MessageID: id,
		ContextID: contextID,
		Parts:     []kagent.Part{{Text: text}},
		Metadata: map[string]any{
			"factory.jomcgi.dev/repository":   repo,
			"factory.jomcgi.dev/pull-request": pr.Number,
			"factory.jomcgi.dev/head":         pr.HeadSHA,
		},
	}
	if err := e.recordProvenance(ctx, b, in, msg, rules.Commit); err != nil {
		return nil, err
	}
	l.InfoContext(ctx, "review task built", "message_id", msg.MessageID, "attempt", attempt,
		"rules", rules.Paths(), "rules_commit", rules.Commit, "previous_head", in.priorHead, "previous_unknown", in.priorUnknown,
		"previous_findings", len(in.prior.Previous()), "trusted_comments", len(comments), "dropped_comments", dropped,
		"cited", len(cited), "commits", len(commits.List), "commits_since", commits.Since, "commits_unread", commits.Unread,
		"path", plan.path(), "reason", plan.reason, "scope", scopeName, "context_id", contextID, "prompt_bytes", len(text))
	return msg, nil
}

// interdiff is what changed since the previous reviewed head, read once per
// review: nil for a first review, a same-head review, or a head GitHub no
// longer has.
func (e *Engine) interdiff(ctx context.Context, b *Binding, pr github.PullRequest, in *inputs, l *slog.Logger) (*github.CommitComparison, error) {
	if in.prior.Incomplete {
		in.since, in.compared = nil, true
		return nil, nil
	}
	if in.compared || in.priorHead == "" || in.priorHead == pr.HeadSHA {
		return in.since, nil
	}
	d, err := e.gh.CompareCommits(ctx, b.repo(), in.priorHead, pr.HeadSHA)
	if err != nil && !errors.Is(err, github.ErrNotFound) {
		e.ghError(ctx, l, b, "compare", err)
		return nil, err
	}
	in.since, in.compared = d, true
	return d, nil
}

// laterScope is the scope a later head's new findings are held to, read
// once per review: the hunks changed since the previous reviewed head, or
// after a rebase the files whose own diff changed (RebasedScope). It is nil
// for a first review, a missing or truncated interdiff, or a rebase whose
// earlier diff the service cannot read; the whole change is then reviewed
// again at full severity.
func (e *Engine) laterScope(ctx context.Context, b *Binding, pr github.PullRequest, in *inputs, l *slog.Logger) (*Scope, error) {
	if in.scoped {
		return in.scope, nil
	}
	d, err := e.interdiff(ctx, b, pr, in, l)
	if err != nil {
		return nil, err
	}
	s := LaterScope(in.priorHead, d)
	if s == nil && d != nil && d.Status == "diverged" && in.priorHead != "" {
		before, err := e.gh.CompareCommits(ctx, b.repo(), b.BaseBranch, in.priorHead)
		switch {
		case err != nil && !errors.Is(err, github.ErrNotFound):
			e.ghError(ctx, l, b, "compare", err)
			return nil, err
		case err == nil && before != nil:
			s = RebasedScope(in.priorHead, before.Files, in.files, !before.Truncated && len(in.files) < github.MaxFilePages*100)
		}
	}
	in.scope, in.scoped = s, true
	return s, nil
}

// recordProgress writes the attempt, and its task once sent, on the
// in-progress check run, so a restart reads the task instead of sending a
// message whose PR text may have changed.
func (e *Engine) recordProgress(ctx context.Context, b *Binding, run *github.CheckRun, gate *Gate, rec recorded, note string, l *slog.Logger) {
	st, _ := LoadState(run.Text)
	if rec.ID != "" {
		st.Cleanup = nil
	}
	if gate == nil {
		gate = st.Gate
	}
	if gate != nil {
		observed := *gate
		if st.Gate != nil {
			observed.Findings = st.Gate.Findings
		}
		st.Gate = &observed
	}
	if s, ok := ctx.Value(reviewUsageKey{}).(*spanUsage); ok && st.Trace != nil {
		r := s.root()
		st.Trace.Usage, st.Trace.Tasks = r.total, slices.Sorted(maps.Keys(r.counted))
		if r.round > 0 {
			st.Trace.Round = r.round
		}
	}
	previousText := run.Text
	run.Text = encodeState(st)
	title := "Review in progress"
	if !rec.QuotaSince.IsZero() {
		title = "Waiting for Codex quota"
	}
	summary := keepEnqueueHistory(progressSummary(b, gate, rec, note), run)
	if !rec.QuotaSince.IsZero() && run.Title == title && run.Summary == summary && previousText == run.Text {
		return
	}
	_, err := e.gh.UpdateCheckRun(ctx, b.repo(), run.ID, github.CheckRunWrite{
		ExternalID: run.ExternalID,
		Output:     &github.CheckRunOutput{Title: title, Summary: summary, Text: run.Text},
	})
	if err != nil {
		e.ghError(ctx, l, b, "update_check", err)
	}
}

func (e *Engine) footer(b *Binding, pr github.PullRequest, taskID string) string {
	s := fmt.Sprintf("Reviewed %s by the kagent agent `%s/%s`", short(pr.HeadSHA), b.Agent.Namespace, b.Agent.Name)
	if taskID != "" {
		s += fmt.Sprintf(" as task `%s`", taskID)
	}
	return s + ". The reviewer service decides the conclusion from the findings' severities."
}

// result is how a quiescent task ends its review: an outcome with the
// report and assessment behind it, or the reason it gave no report.
type result struct {
	o       Outcome
	r       *Report
	a       *Assessment
	session *SessionRef
	reason  string
}

// outcome reads a quiescent task. Only a parsed report can pass, and a
// gated head passes only once its human approved it.
func (e *Engine) outcome(ctx context.Context, code trace.Span, round int, b *Binding, pr github.PullRequest, task *kagent.Task, in *inputs, decisionComment int64, l *slog.Logger) result {
	footer := e.footer(b, pr, task.ID)
	switch task.Status.State {
	case kagent.StateCompleted, kagent.StateInputRequired:
		var r *Report
		var err error
		if in.reuse != nil {
			r = in.reuse.report(in.prior)
		} else {
			reply := ReplyText(task)
			r, err = ParseReport(reply)
			if err != nil {
				l.WarnContext(ctx, "the review reply has no usable report", "task", task.ID, "error", err, "reply_bytes", len(reply))
				return result{reason: "the reviewer's reply had no usable findings report: " + oneLine(err.Error(), maxTitle) + "."}
			}
		}
		restoreExposures(r, in.prior)
		validateSuggestions(r, b, in)
		findings, verdict := codeReviewResult(r, in.prior.Previous(), b.ItsaplanProject)
		recordFindings(code, findings)
		code.SetAttributes(attribute.String("review.verdict", verdict), attribute.String("review.outcome", "assessed"))
		code.AddEvent("report parsed")
		code.End()
		// Only a usable code review starts the goal check, which costs a
		// second model call.
		commits := e.commitMessages(ctx, b, pr, "", l)
		key := goalKey(in.issues)
		if key == "" {
			in.goal = nil // The State keeps no answer for another issue.
		} else {
			in.goal = e.goalCheck(ctx, b, pr, round, in, r, headActivation(pr.HeadSHA, commits), l)
		}
		assessActivation(r, pr.HeadSHA, commits)
		prior := in.prior.Previous()
		if _, err := e.interdiff(ctx, b, pr, in, l); err != nil {
			// review reads the interdiff before outcome; never assess without it.
			return result{reason: "the reviewer could not read the changes since the previous review: " + oneLine(err.Error(), maxTitle) + "."}
		}
		scope, err := e.laterScope(ctx, b, pr, in, l)
		if err != nil {
			return result{reason: "the reviewer could not read the changes since the previous review: " + oneLine(err.Error(), maxTitle) + "."}
		}
		if in.prior.Incomplete || !in.prior.ClearedComplete() {
			scope = nil // A fixed finding missing from the record could be lowered.
		}
		r = scope.Lower(r, prior, in.prior.Cleared)
		// The service's own evidence findings are added after lowering, so
		// none of them is ever lowered.
		if e.cfg.ModelChecks && modelPaths(in.files) {
			// The service derives every required run from the diff and runs
			// it on its sidecar. An agent receipt for the same run is a
			// cross-check; the sidecar's own receipts replace the agent's
			// copies, so a published counterexample is always the verified one.
			verified, err := e.verifyModelRuns(ctx, b, pr.HeadSHA, serviceModelRuns(pr.HeadSHA, in.files, r.ModelRuns))
			if err != nil {
				return result{reason: "incomplete independent model verification: " + err.Error()}
			}
			// The pr-checks gate below covers the replay targets.
			r.ModelRuns, r.SimulationHead, r.modelFindings = verified, pr.HeadSHA, nil
			if err := r.applyModelRuns(pr.HeadSHA, in.files); err != nil {
				return result{reason: err.Error()}
			}
			if len(r.ModelRuns) > 0 && !slices.ContainsFunc(r.ModelRuns, func(run modelRun) bool {
				return run.Status == "violation" && !(run.Mode == "check" && run.Invariant != "" && expectedModelViolation[run.Config] == run.Invariant)
			}) {
				// Each model supplies data to its corresponding Go replay target.
				if !slices.ContainsFunc(b.RequiredChecks, func(c Check) bool { return c.Name == "pr-checks" }) {
					return result{reason: "the binding has no required PR simulation check"}
				}
				if green, err := e.requiredGreen(ctx, b, pr.HeadSHA, l); err != nil || !green {
					return result{reason: "the PR simulation check has no successful result for this head"}
				}
			}
		}
		applyIssueFindings(r, in.issues)
		if b.ItsaplanProject != "" {
			applyGoal(r, prior, b.ItsaplanProject, key, in.goal)
		}
		var decisions Decisions
		// Only conversation comments captured in the prompt can justify a
		// finding. Approval reviews are read separately by the human gate.
		if len(in.promptVersions) > 0 {
			comments, err := e.gh.PullRequestComments(ctx, b.repo(), pr.Number)
			if err != nil {
				e.ghError(ctx, l, b, "comments", err)
				return result{reason: "the reviewer could not verify the PR's trusted comments."}
			}
			decisions = joeDecisions(b, pr, comments)
			decisions.Comments = slices.DeleteFunc(decisions.Comments, func(c github.Comment) bool {
				return !containsFold(b.TrustedCommenters, c.Author) || !slices.Contains(in.promptVersions, DecisionStamp{ID: c.ID, Hash: bodyHash(c.Body), UpdatedAt: c.UpdatedAt})
			})
		}
		decisions.Carried = in.prior.Decisions
		recordFindings(trace.SpanFromContext(ctx), r.Findings)
		a := AssessDecided(r, prior, decisions)
		a.Earlier, a.EarlierPartial = decisions.Revalidate(in.prior.Cleared), !in.prior.ClearedComplete()
		a.Later = in.priorHead != "" && in.priorHead != pr.HeadSHA
		capped := e.reviewCap(ctx, b, pr, l)
		if capped == capApplied {
			a.AtCap()
		}
		for _, f := range a.Deferred {
			if f.Lowered != "" {
				l.InfoContext(ctx, "lowered a new finding outside the interdiff", "id", f.ID, "severity", f.Lowered)
			}
		}
		a.Incomplete, a.Overflow = in.prior.Incomplete, in.prior.Overflow
		a.TaskID = task.ID
		// Include the binding before Render decides whether the complete
		// state fits. The task's recorded digest was checked against this input.
		a.IssueDigest, a.Goal = issueDigest(in.issues), in.goal
		a.GoalKey = key
		gate := &Gate{ObservedLabels: []string{}}
		if in.gate != nil {
			*gate = *in.gate
		}
		gate.observeLabels(gateLabels(b, pr.Labels), e.cfg.Now())
		for _, f := range a.Gated {
			gate.Findings = append(gate.Findings, storable(f))
		}
		if !gate.Needed() {
			gate = nil
		} else {
			if gate.Approver, err = e.approval(ctx, b, pr, gate); err != nil {
				l.WarnContext(ctx, "could not verify the PR's approval; the human gate stays closed", "error", err)
			}
			if gate.approved() {
				a.Approved, a.Approver = gate.Findings, gate.Approver
				if gate.Authorship != "" {
					a.Approver = pr.Author
				}
			} else {
				if gate.held() {
					a.Blocking = append(a.Blocking, Blocked{Finding: gateFinding(b, gate)})
				}
				for _, f := range gate.Findings {
					a.Blocking = append(a.Blocking, Blocked{Finding: f})
				}
				sortBlocked(a.Blocking)
			}
		}
		st := stateOf(a, r, gate)
		if e.cfg.ModelChecks && modelPaths(in.files) {
			st.ModelFindings = r.modelFindings
			st.ModelDigest = modelFindingsDigest(st.ModelFindings)
		}
		st.OptionalIDs = optionalReviewIDs(in.prior.OptionalIDs, r, a)
		// Comments shown in this review already had their opportunity.
		if in.priorHead == pr.HeadSHA {
			st.DecisionComment = in.prior.DecisionComment
		}
		st.DecisionComment = max(st.DecisionComment, decisionComment)
		if in.semgrep != nil {
			// The goal check can run another model task after the code review.
			// Check scan freshness after both tasks, before saving the verdict.
			fresh := e.semgrepEvidence(ctx, b, pr, time.Time{})
			if *fresh.stamp() != *in.semgrep.stamp() {
				in.semgrep.Unavailable = "Semgrep evidence changed during the review; this head needs another review"
			}
			// Save the agent assessment before adding the service finding.
			// An agent finding with the same ID keeps its identity and severity.
			st.Semgrep = in.semgrep.stamp()
			enforceSemgrep(&a, in.semgrep)
		}
		a.Conclusion = ConclusionSuccess
		if len(a.Blocking) > 0 || a.Incomplete {
			a.Conclusion = ConclusionFailure
		}
		st.Round = round
		st.InvariantBase = in.invariantBase
		st.GatePathsDigest = gatePathsDigest(b.HumanGatePaths)
		st.Fidelity = in.fidelity.observation()
		st.Rounds = e.roundRecord(ctx, b, pr, in, &a, l) // Observe only (HOME-1519).
		st.PendingResolutions = in.prior.PendingResolutions
		if stored, _ := LoadState(encodeState(st)); !a.Incomplete && !stored.Incomplete {
			st.PendingResolutions = e.postInline(ctx, b, pr, &a, in, r)
		}
		st.ReviewCap = capped
		st.Basis = in.basis
		o := render(a, r, gate, footer, &st)
		session := sessionAfter(b, pr, in, task)
		if in.reuse != nil {
			session = reuseSession(in.prior.Session, pr)
		}
		o.Output.Text = withSession(o.Output.Text, session)
		if stored, _ := LoadState(o.Output.Text); stored.Incomplete {
			a.Incomplete = true
		}

		o.Comment = reviewComment(a, r, b, gate)
		if summary := acceptanceSummary(st.Goal); !a.Incomplete && summary != "" && st.Goal.Head == pr.HeadSHA {
			body := summary + "\n\n" + *o.Comment.Findings
			o.Comment.Findings = &body
		}
		if block := fidelityComment(in.fidelity.observation()); block != "" && len(*o.Comment.Findings)+len(block) < maxFindings {
			body := *o.Comment.Findings + "\n\n" + block
			o.Comment.Findings = &body
		}
		// A retained low finding can survive even when omitted from this report.
		// Its identity may be absent from the bounded check output.
		if !a.Incomplete && a.DroppedLow == 0 {
			e.triageSemgrep(ctx, b, pr, in.semgrep, r, &o, a.Optional, a.Deferred)
		}
		if in.reuse != nil {
			o.Output.Summary = clip(in.reuse.note(), maxPreface) + o.Output.Summary
		}
		if in.priorUnknown != "" {
			// Render left maxPreface for this note, so the summary's tail
			// (the human-hold marker and footer) survives.
			o.Output.Summary = clip(fmt.Sprintf("The complete review state of an earlier head could not be recovered (%s). This head was reviewed in full; known unresolved findings still carry forward.\n\n",
				clip(in.priorUnknown, maxPreface-200)), maxPreface) + o.Output.Summary
		}
		return result{o: o, r: r, a: &a, session: session}
	}
	state := strings.ToLower(strings.TrimPrefix(task.Status.State, "TASK_STATE_"))
	status := ""
	if task.Status.Message != nil {
		status = clip(ReplyText(&kagent.Task{Status: task.Status}), 2000)
	}
	// The status text can be provider output; it stays in the logs.
	l.WarnContext(ctx, "the review task ended without a report", "task", task.ID, "state", state, "status", status)
	return result{reason: fmt.Sprintf("its task ended %s without a report; the reviewer's logs hold its status.", oneLine(state, 40))}
}

// approval is the configured human whose APPROVED review of the PR's head
// clears its gate, or empty. It also refreshes the transient authorship waiver.
func (e *Engine) approval(ctx context.Context, b *Binding, pr github.PullRequest, gate *Gate) (string, error) {
	gate.Authorship = ""
	reviews, err := e.gh.PullRequestReviews(ctx, b.repo(), pr.Number)
	if err != nil {
		e.ghError(ctx, e.prLog(b, pr), b, "reviews", err)
		return "", err
	}
	// Capture once per hold, only after a complete review read.
	if (gate.RecoveryEpoch != "" || !gate.ApprovalAfter.IsZero()) && gate.ApprovalSnapshot == nil {
		gate.ApprovalSnapshot = snapshotReviews(reviews, gate.ApprovalAfter, gate.RecoveryEpoch != "")
	}
	acknowledged := map[int64]bool{}
	// Authenticate body, author and editor together, including third-party edits.
	latest := latestDecisions(reviews)
	for _, author := range b.HumanApprovers {
		r := latest[strings.ToLower(author)]
		if r.ID <= 0 || r.NodeID == "" || r.State != "APPROVED" || r.CommitSHA != pr.HeadSHA ||
			!containsFold(b.HumanApprovers, r.Author) || (gate.RecoveryEpoch == "" && !r.SubmittedAt.Equal(gate.ApprovalAfter.Truncate(time.Second))) ||
			!acknowledges(r.Body, gate.ApprovalNonce) || approvalAfter(r, gate.ApprovalAfter, gate.ApprovalSnapshot, false) {
			continue
		}
		proof, err := e.gh.PullRequestReviewAcknowledgement(ctx, b.repo(), pr.Number, r.NodeID)
		if err != nil {
			e.ghError(ctx, e.prLog(b, pr), b, "review_acknowledgement", err)
			continue
		}
		if proof.State == "APPROVED" && proof.CommitSHA == pr.HeadSHA && strings.EqualFold(proof.Author, r.Author) &&
			((proof.Editor == "" && proof.LastEditedAt == nil) || (proof.LastEditedAt != nil && strings.EqualFold(proof.Editor, r.Author))) &&
			acknowledges(proof.Body, gate.ApprovalNonce) {
			acknowledged[r.ID] = true
		}
	}
	approver := approvedBy(b, reviews, pr.HeadSHA, gate.ApprovalAfter, gate.ApprovalSnapshot, acknowledged)
	if approver == "" && !gate.reviewRequired() {
		gate.Authorship, err = e.authorshipApproval(ctx, b, pr)
		if err != nil {
			e.ghError(ctx, e.prLog(b, pr), b, "authorship_approval", err)
		}
	}
	return approver, err
}

// rule is a finding ID's rule when REVIEW.md or the configuration names it:
// the first rule segment that does, without its symbol suffix. Anything
// else is "other", which bounds the metric.
func (e *Engine) rule(id string) string {
	for _, seg := range ruleSegments(id) {
		if strings.HasPrefix(seg, HumanGateID) {
			return HumanGateID
		}
		if r := ruleName(seg); e.rules[r] {
			return r
		}
	}
	return "other"
}

// observe counts a completed review's findings and withdrawals by rule,
// logs each critical finding and each withdrawn high or critical one for
// the people who follow them, and announces a human gate once.
func (e *Engine) observe(ctx context.Context, b *Binding, r *Report, a *Assessment, l *slog.Logger) {
	if r == nil || a == nil {
		return
	}
	for _, f := range r.Findings {
		e.m.Findings.WithLabelValues(b.Name, f.Severity, e.rule(f.ID)).Inc()
		if f.Severity == SeverityCritical {
			l.ErrorContext(ctx, "critical finding", "id", f.ID, "path", f.Path, "line", f.Line, "title", oneLine(f.Title, maxTitle))
		}
	}
	for _, w := range a.Withdrawn {
		e.m.Withdrawals.WithLabelValues(b.Name, w.Severity, e.rule(w.ID)).Inc()
		if w.Severity == SeverityCritical || w.Severity == SeverityHigh {
			l.WarnContext(ctx, "severe finding withdrawn", "id", w.ID, "severity", w.Severity,
				"title", oneLine(w.Title, maxTitle), "note", oneLine(w.Note, maxMessage))
		}
	}
	for _, bl := range a.Blocking {
		if bl.ID == HumanGateID {
			e.m.Findings.WithLabelValues(b.Name, SeverityHigh, HumanGateID).Inc()
		}
	}
	if slices.ContainsFunc(a.Blocking, func(x Blocked) bool { return isGate(x.Finding) }) {
		e.notifyGate(ctx, b, l, "the review")
	}
}

// notifyGate announces a head held for a person, once per hold.
func (e *Engine) notifyGate(ctx context.Context, b *Binding, l *slog.Logger, by string) {
	e.m.HumanGates.WithLabelValues(b.Name).Inc()
	l.WarnContext(ctx, "human gate", "held_by", by, "approvers", b.HumanApprovers)
}

func gatePathsDigest(paths []string) string {
	data, _ := json.Marshal(paths) // A slice of strings always marshals.
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// reconcileGate revalidates completed human gates and persists changes.
// It returns the current check (nil on write failure) and whether to defer enqueue.
func (e *Engine) reconcileGate(ctx context.Context, b *Binding, pr github.PullRequest, run *github.CheckRun) (*github.CheckRun, bool) {
	if run.Title == "No review report" {
		return run, true
	}
	st, ok := LoadState(run.Text)
	if st.Semgrep != nil && (st.Semgrep.NoReport || !st.Semgrep.Verified) {
		return run, true
	}
	if !ok && run.Conclusion != ConclusionSuccess {
		return run, false
	}
	st.Incomplete = st.Incomplete || !ok
	if st.Incomplete && run.Conclusion == ConclusionSuccess {
		// Revoke the unsafe pass before potentially slow history/task reads.
		// Keep current labels even if recovery cannot finish this poll.
		if st.Gate == nil {
			st.Gate = &Gate{}
		}
		st.Gate.observeLabels(gateLabels(b, pr.Labels), e.cfg.Now())
		st.Gate.Approver = ""
		run = e.gateCheck(ctx, b, pr, run, st, ConclusionFailure,
			"Review state incomplete", incompleteStateMessage, nil, e.prLog(b, pr))
		if run == nil {
			return nil, true
		}
	}
	recovered, carried := false, false
	if st.Incomplete {
		before := st
		var rec replay
		st, rec = e.retrySameHeadHistory(ctx, b, pr, run, st)
		if rec == replayUnread {
			return run, true
		}
		recovered = rec == replayDone
		// A gap keeps it incomplete for good; persist the findings it carries.
		carried = rec == replayGap && (st.Overflow != before.Overflow || len(st.Blocking) != len(before.Blocking) ||
			gateFindings(st.Gate) != gateFindings(before.Gate))
	}
	if recovered && st.IssuesPending {
		return e.holdIssues(ctx, b, pr, run, st, nil), true
	}
	labels := gateLabels(b, pr.Labels)
	gate := &Gate{}
	if st.Gate != nil {
		*gate = *st.Gate
	}
	// Recompute the path decision against current base policy before trusting a saved pass.
	const policyWait = "Waiting for invariant policy"
	comparison, err := e.prComparison(ctx, b, pr)
	digest := gatePathsDigest(b.HumanGatePaths)
	refresh := err == nil && (st.InvariantBase != comparison.MergeBase || st.GatePathsDigest != digest)
	if refresh {
		base := comparison.MergeBase
		var policy invariantPolicy
		policy, err = loadInvariantPolicy(ctx, e.gh, b.repo(), base)
		var files []github.PullRequestFile
		if err == nil {
			files, err = e.gh.PullRequestFiles(ctx, b.repo(), pr.Number)
		}
		var weakened []string
		if err == nil {
			weakened, err = policy.weakened(ctx, e.gh, b.repo(), base, pr.HeadSHA, files)
		}
		if err == nil {
			if current := humanGate(b, changedPaths(files), nil, weakened); current != nil {
				for _, p := range current.Paths {
					if !slices.Contains(gate.Paths, p) {
						gate.Paths = append(gate.Paths, p)
					}
				}
			}
			st.InvariantBase = base
			st.GatePathsDigest = digest
		}
	}
	if err != nil {
		e.ghError(ctx, e.prLog(b, pr), b, "invariants", err)
		if run.Conclusion != ConclusionSuccess {
			return run, true
		}
		return e.gateCheck(ctx, b, pr, run, st, ConclusionFailure, policyWait, "The reviewer could not verify the base invariant policy.", &CommentUpdate{Verdict: VerdictHold, Headline: policyWait}, e.prLog(b, pr)), true
	}
	gate, recovery := e.recoveryGate(b, pr, gate)
	priorNonce := gate.ApprovalNonce
	changed := gate.observeLabels(labels, e.cfg.Now()) || recovery || recovered || carried || refresh
	events, err := e.gh.PullRequestLabelEvents(ctx, b.repo(), pr.Number)
	if err != nil {
		e.ghError(ctx, e.prLog(b, pr), b, "label_events", err)
		gate, retained := e.retainGate(b, pr, gate, priorNonce != gate.ApprovalNonce)
		changed = changed || retained
		if gate.Needed() {
			st.Gate = gate
		}
		if !changed && run.Conclusion == ConclusionFailure && strings.Contains(run.Summary, labelHistoryMarker) {
			return run, true
		}
		cur := e.gateCheck(ctx, b, pr, run, st, ConclusionFailure, "Waiting for hold history",
			"The reviewer could not read complete label history. It will retry before allowing this head to pass.\n\n"+labelHistoryMarker,
			&CommentUpdate{Verdict: VerdictHold, Headline: "Waiting for complete label history"}, e.prLog(b, pr))
		return cur, true
	}
	changed = gate.observeLabelEvents(b, events) || changed
	gate, retained := e.retainGate(b, pr, gate, priorNonce != gate.ApprovalNonce)
	changed = changed || retained
	if st.Incomplete {
		// No approval or review clears an incomplete state.
		gate.Approver, gate.Authorship = "", ""
		st.Gate = gate
		if changed || run.Conclusion != ConclusionFailure {
			return e.gateCheck(ctx, b, pr, run, st, ConclusionFailure,
				"Unresolved review findings", "The earlier review still blocks this head.",
				&CommentUpdate{Verdict: VerdictChanges, Headline: "Unresolved review findings", Gate: gate}, e.prLog(b, pr)), true
		}
		return run, true
	}
	if !gate.Needed() {
		// Complete label history ends a wait for it; a confirmed context
		// ends a hold an earlier process placed only for its restart.
		history := strings.Contains(run.Summary, labelHistoryMarker) || run.Title == policyWait
		if !recovered && !history && (!recovery || run.Conclusion == ConclusionSuccess) &&
			!(len(st.Blocking) > 0 && run.Conclusion != ConclusionFailure) {
			if refresh {
				return e.gateCheck(ctx, b, pr, run, st, run.Conclusion, run.Title, "The reviewer rechecked the gated paths.", nil, e.prLog(b, pr)), true
			}
			return run, len(st.Blocking) > 0
		}
		title, why := "Hold history checked", "The complete label history contains no human hold."
		if !history {
			title, why = "Review context recovered", "The reviewer confirmed this PR's context from GitHub after its restart, so no human hold remains."
		}
		st.Gate = gate
		if len(st.Blocking) > 0 {
			return e.gateCheck(ctx, b, pr, run, st, ConclusionFailure, "Blocking findings remain",
				why+" The review's other blocking findings still need to be resolved.",
				&CommentUpdate{Verdict: VerdictChanges, Headline: "Blocking findings remain"}, e.prLog(b, pr)), true
		}
		return e.gateCheck(ctx, b, pr, run, st, ConclusionSuccess, title, why,
			&CommentUpdate{Verdict: VerdictApproved, Headline: "No blocking findings"}, e.prLog(b, pr)), true
	}
	// Unreadable approval closes a pass, but creates no new sticky hold.
	before := gate.ApprovalSnapshot
	approver, _ := e.approval(ctx, b, pr, gate)
	changed = changed || before != gate.ApprovalSnapshot
	changed = changed || gate.Approver != approver
	gate.Approver = approver
	changed = changed || (gate.Authorship != "" && !strings.Contains(run.Summary, gate.Authorship))
	changed = changed || (gate.Authorship == "" && strings.Contains(run.Summary, authorshipPrefix))
	conclusion := ConclusionSuccess
	title, summary := "Human gate cleared by "+approver, fmt.Sprintf("%s approved this exact head, which clears its human gate.", approver)
	if gate.Authorship != "" {
		title, summary = "Human gate cleared by authorship", gate.Authorship
	}
	u := &CommentUpdate{Verdict: VerdictApproved, Headline: title, Note: gate.Authorship, Gate: gate}
	if !gate.approved() {
		conclusion = ConclusionFailure
		f := gateFinding(b, gate)
		title, summary = "Waiting for a human review", f.Title+". "+f.Detail+"\n\n"+gateOnlyMarker
		u = &CommentUpdate{Verdict: VerdictHuman, Headline: needsApproval(b), Gate: gate}
		if gate.ApprovalNonce != "" {
			u.Note = acknowledgeNote(gate)
		}
	}
	if len(st.Blocking) > 0 {
		conclusion, title = ConclusionFailure, "Blocking findings remain"
		summary = strings.ReplaceAll(summary, gateOnlyMarker, "") + "\n\nThe review's other blocking findings still need to be resolved."
		u.Verdict, u.Headline = VerdictChanges, title
	}
	if !changed && conclusion == run.Conclusion {
		return run, !gate.approved() || len(st.Blocking) > 0
	}
	l := e.prLog(b, pr)
	st.Gate = gate // Keep the cleared record, session and both evidence bindings.
	cur := e.gateCheck(ctx, b, pr, run, st, conclusion, title, summary, u, l)
	if cur != nil && conclusion == ConclusionFailure && run.Conclusion == ConclusionSuccess {
		e.notifyGate(ctx, b, l, "the current human gate")
	}
	return cur, true
}

// gateCheck posts a new review check run on the head that changes only its
// human gate; the earlier run keeps the review's findings.
func (e *Engine) gateCheck(ctx context.Context, b *Binding, pr github.PullRequest, prev *github.CheckRun, st State, conclusion, title, summary string, u *CommentUpdate, l *slog.Logger) *github.CheckRun {
	now := e.cfg.Now().UTC()
	st.TaskID = e.sourceTask(b, prev, st)
	text := encodeState(st)
	if saved, _ := LoadState(text); saved.Incomplete {
		conclusion, title, summary = ConclusionFailure, "Review state incomplete", incompleteStateMessage
		u = &CommentUpdate{Verdict: VerdictHold, Headline: title, Note: incompleteStateMessage, Gate: st.Gate}
		if st.Gate.held() {
			f := gateFinding(b, st.Gate)
			summary += "\n\n" + f.Title + ". " + f.Detail
		}
	}
	summary += fmt.Sprintf("\n\nThe review's findings are on the earlier `%s` check run", e.cfg.CheckName)
	if prev.URL != "" {
		summary += " (" + prev.URL + ")"
	}
	summary += "."
	summary += ownedSection(st)
	if !st.Incomplete && st.Goal != nil && st.Goal.Head == pr.HeadSHA && st.Goal.ReplyRevision > 0 {
		summary += "\n\n" + itsaplan.GoalReplyReviewed(st.Goal.ReplyRevision)
	}
	summary = keepEnqueueHistory(summary, prev)
	text = recordComment(text, prev.Text, pr.HeadSHA, u)
	run, err := e.createReviewVerdict(ctx, b, github.CheckRunWrite{
		Name: e.cfg.CheckName, HeadSHA: pr.HeadSHA, ExternalID: MessageID(b.repo(), pr.Number, pr.HeadSHA),
		Status: "completed", Conclusion: conclusion, StartedAt: &now, CompletedAt: &now,
		Output: &github.CheckRunOutput{Title: title, Summary: summary, Text: text},
	})
	if err != nil {
		e.ghError(ctx, l, b, "create_check", err)
		return nil
	}
	e.m.ReviewsCompleted.WithLabelValues(b.Name, conclusion).Inc()
	approver := ""
	if st.Gate != nil {
		approver = st.Gate.Approver
	}
	l.InfoContext(ctx, "human gate check posted", "conclusion", conclusion, "approver", approver)
	e.queueCompletedComment(ctx, b, pr, run, run.Text, u)
	return run
}

// complete finishes the check run. GitHub refusing the annotations (an
// unknown path, say) completes it without them. A failure leaves the check
// in progress; the next poll re-attaches and completes it again.
func (e *Engine) complete(ctx context.Context, b *Binding, run *github.CheckRun, o Outcome, l *slog.Logger) bool {
	now := e.cfg.Now().UTC()
	o.Output.Summary = keepEnqueueHistory(o.Output.Summary, run)
	if o.Conclusion == ConclusionCancelled && o.Output.Text == "" {
		o.Output.Text = run.Text // Cancellation must not erase findings needed after another hold.
	}
	w := github.CheckRunWrite{ExternalID: run.ExternalID, Status: "completed", Conclusion: o.Conclusion, CompletedAt: &now, Output: &o.Output}
	_, err := e.updateReviewVerdict(ctx, b, run.ID, w)
	var he *github.HTTPError
	if errors.As(err, &he) && he.Status == http.StatusUnprocessableEntity && len(o.Output.Annotations) > 0 {
		l.WarnContext(ctx, "GitHub refused the review's annotations; completing without them", "error", err)
		o.Output.Annotations = nil
		o.Output.Summary += "\n\nGitHub refused this review's line annotations; the findings above are complete."
		_, err = e.updateReviewVerdict(ctx, b, run.ID, w)
	}
	if err != nil {
		e.ghError(ctx, l, b, "update_check", err)
		l.ErrorContext(ctx, "completing the review check failed; the next poll re-attaches", "conclusion", o.Conclusion)
		if strings.Contains(o.Output.Summary, duplicateHeadMarker) {
			e.rememberHold(headKey{b.Name, run.HeadSHA}, run, o)
		}
		return false
	}
	// A cancellation can arrive while the code check is active. The verdict
	// belongs to the review that owns the GitHub check run.
	if work, ok := ctx.Value(reviewUsageKey{}).(*spanUsage); ok {
		work = work.root()
		work.span.SetAttributes(attribute.String("review.verdict", o.Conclusion))
		work.completed = true
	} else {
		// A check completed outside its review worker (for example a
		// superseded head) ends that review's parked root.
		key := headKey{b.Name, run.HeadSHA}
		ts, recorded := resumedTrace(run)
		ended := e.endParked(func(p *parkedRoot) bool {
			return p.key == key && (!recorded || formatParent(p.usage.span.SpanContext()) == ts.Parent)
		}, o.Conclusion)
		if !ended && recorded {
			// An earlier process stopped during this review.
			_, root := restoreRoot(ctx, ts, github.PullRequest{Number: ts.PR, HeadSHA: run.HeadSHA})
			root.SetAttributes(attribute.String("review.verdict", o.Conclusion))
			root.End()
		}
	}
	e.m.ReviewsCompleted.WithLabelValues(b.Name, o.Conclusion).Inc()
	l.InfoContext(ctx, "review check completed", "conclusion", o.Conclusion, "title", o.Output.Title)
	return true
}

// finish completes the check run, then shows the outcome in the PR comment.
func (e *Engine) finish(ctx context.Context, b *Binding, pr github.PullRequest, run *github.CheckRun, o Outcome, l *slog.Logger) bool {
	o.Output.Text = recordComment(o.Output.Text, run.Text, pr.HeadSHA, o.Comment)
	if !e.complete(ctx, b, run, o, l) {
		return false
	}
	e.queueCompletedComment(ctx, b, pr, run, o.Output.Text, o.Comment)
	return true
}

// Record verdicts only after GitHub accepts a PR check write. Merge-group
// checks and output-only updates do not represent PR review transitions.
func (e *Engine) createReviewVerdict(ctx context.Context, b *Binding, write github.CheckRunWrite) (*github.CheckRun, error) {
	run, err := e.gh.CreateCheckRun(ctx, b.repo(), write)
	if err == nil {
		e.observeReviewVerdict(ctx, b, run, write.Conclusion)
	}
	return run, err
}

func (e *Engine) updateReviewVerdict(ctx context.Context, b *Binding, id int64, write github.CheckRunWrite) (*github.CheckRun, error) {
	run, err := e.gh.UpdateCheckRun(ctx, b.repo(), id, write)
	if err == nil {
		e.observeReviewVerdict(ctx, b, run, write.Conclusion)
	}
	return run, err
}

func (e *Engine) observeReviewVerdict(ctx context.Context, b *Binding, run *github.CheckRun, conclusion string) {
	if run == nil || conclusion == "" {
		return
	}
	if name, ok := strings.CutSuffix(run.ExternalID, "/"+run.HeadSHA); ok {
		if number, ok := sessionPR(name, b.repo()); ok {
			e.observeReviewTransition(ctx, b, number, run, conclusion)
		}
	}
}

func (e *Engine) observeReviewTransition(ctx context.Context, b *Binding, number int, run *github.CheckRun, phase string) {
	_, span := otel.Tracer("factory-reviewer").Start(ctx, "factory.review_transition", trace.WithNewRoot(), trace.WithAttributes(
		attribute.String("factory.lifecycle", "review_transition"),
		attribute.String("repository", b.repo()),
		attribute.Int("pr.number", number),
		attribute.String("head.sha", run.HeadSHA),
		attribute.Int64("review.check_id", run.ID),
		attribute.String("review.transition", phase),
	))
	span.End()
}

// stop ends a review whose context ended. Shutdown leaves the check in
// progress for the next process; a superseded or closed head has its task
// cancelled and its check completed as cancelled.
func (e *Engine) stop(ctx context.Context, b *Binding, pr github.PullRequest, run *github.CheckRun, taskID string, l *slog.Logger) {
	cause := context.Cause(ctx)
	if !errors.Is(cause, errSuperseded) && !errors.Is(cause, errClosed) && !errors.Is(cause, errDuplicateHead) {
		l.Info("review interrupted; its check stays in progress for the next process", "task", taskID)
		return
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	l.InfoContext(cctx, "review cancelled", "task", taskID, "reason", cause.Error())
	e.cancelTask(cctx, b, taskID, l)
	e.complete(cctx, b, run, Outcome{Conclusion: ConclusionCancelled, Output: github.CheckRunOutput{
		Title:   "Review cancelled",
		Summary: "Cancelled: " + cause.Error() + ".\n\n" + e.footer(b, pr, taskID),
	}}, l)
}

func (e *Engine) cancelTask(ctx context.Context, b *Binding, taskID string, l *slog.Logger) {
	if taskID == "" {
		return
	}
	if _, err := e.tasks.CancelTask(ctx, b.Agent, taskID); err != nil {
		e.kagentError(ctx, l, b, "cancel", err)
	}
}

func enqueueKey(b *Binding, pr github.PullRequest) string {
	return fmt.Sprintf("%s#%d@%s", b.repo(), pr.Number, pr.HeadSHA)
}

// reviewPassed requires complete persisted evidence as well as a successful
// conclusion. Callers use only this poll's reconciled check: reconcileGate
// revalidates approval, including authorship evidence that is never persisted.
func reviewPassed(run *github.CheckRun) bool {
	if run == nil || run.Status != "completed" || run.Conclusion != ConclusionSuccess {
		return false
	}
	st, ok := LoadState(run.Text)
	return ok && !st.Incomplete && !st.IssuesPending && len(st.Blocking) == 0 &&
		(st.Semgrep == nil || st.Semgrep.Verified && !st.Semgrep.NoReport)
}

func keepEnqueueHistory(summary string, prev *github.CheckRun) string {
	if prev != nil && strings.Contains(prev.Summary, enqueuedMarker) && !strings.Contains(summary, enqueuedMarker) {
		summary += "\n\n" + enqueuedMarker + "This head was already in the merge queue."
	}
	return summary
}

// ownedSection repeats the review's owned criteria on a gate check. The
// connector reads the latest check, so it still delivers the follow-up key
// when a human approval clears the gate. The section names no key.
func ownedSection(st State) string {
	if st.Goal == nil || st.GoalKey == "" {
		return ""
	}
	var s strings.Builder
	for _, f := range goalFindings(st.GoalKey, st.Goal) {
		if f.Verdict == goalOwned {
			writeFinding(&s, f)
		}
	}
	if s.Len() == 0 {
		return ""
	}
	return "\n\n### Deferred\n\n" + strings.TrimSuffix(s.String(), "\n")
}

// maybeEnqueue adds a head whose review passed to the merge queue, once:
// only for an author in EnqueueAuthors, while the required checks are green
// on it, it is still the PR's head, the PR is open, ready and targets the
// base branch, and it is not queued. Other authors' PRs get the check only.
// The check run records the enqueue, so a head the queue sends back is not
// enqueued again; a new push starts over.
// unread reports that a failed read left the PR's state unknown.
func (e *Engine) maybeEnqueue(ctx context.Context, b *Binding, pr github.PullRequest, run *github.CheckRun) (current *github.CheckRun, unread bool) {
	current = run
	if !reviewPassed(run) || strings.Contains(run.Summary, enqueuedMarker) || !containsFold(b.EnqueueAuthors, pr.Author) {
		return
	}
	key := enqueueKey(b, pr)
	if next, ok := e.enqueueAfter[key]; ok && e.cfg.Now().Before(next) {
		return
	}
	l := e.prLog(b, pr)
	green, err := e.requiredGreen(ctx, b, pr.HeadSHA, l)
	if err != nil || !green {
		return
	}
	q, err := e.gh.PullRequestQueue(ctx, b.repo(), pr.Number)
	if err != nil {
		e.ghError(ctx, l, b, "pull_request", err)
		return nil, true
	}
	switch {
	case q.State != "open" || q.Draft || q.BaseRef != b.BaseBranch || q.HeadSHA != pr.HeadSHA:
		l.InfoContext(ctx, "not enqueuing: the PR changed since it was listed",
			"state", q.State, "draft", q.Draft, "base", q.BaseRef, "head", q.HeadSHA)
		return nil, false
	case !slices.Equal(gateLabels(b, pr.Labels), gateLabels(b, q.Labels)):
		pr.Labels = q.Labels
		current, _ = e.reconcileGate(ctx, b, pr, run)
		return // Persist the latest holds before enqueue or group authorization.
	case q.MergeQueueState != "":
		e.m.Enqueues.WithLabelValues(b.Name, "already_queued").Inc()
		l.InfoContext(ctx, "PR already in the merge queue", "queue_state", q.MergeQueueState)
		e.markEnqueued(ctx, b, run, "Already in the merge queue", l)
		return
	}
	state, err := e.gh.EnqueuePullRequest(ctx, b.repo(), q.NodeID, pr.HeadSHA)
	if err != nil {
		e.m.Enqueues.WithLabelValues(b.Name, "error").Inc()
		e.ghError(ctx, l, b, "enqueue", err)
		e.enqueueAfter[key] = e.cfg.Now().Add(e.cfg.EnqueueBackoff)
		return
	}
	delete(e.enqueueAfter, key)
	e.m.Enqueues.WithLabelValues(b.Name, "enqueued").Inc()
	l.InfoContext(ctx, "PR enqueued", "queue_state", state)
	e.markEnqueued(ctx, b, run, "Entered the merge queue", l)
	return
}

func (e *Engine) markEnqueued(ctx context.Context, b *Binding, run *github.CheckRun, what string, l *slog.Logger) {
	limit := maxSummary
	if strings.Contains(run.Summary, commentLimitNote) {
		limit += len(commentLimitNote) + 2
	}
	summary := clip(run.Summary, limit) + fmt.Sprintf("\n\n%s%s at %s.", enqueuedMarker, what, e.cfg.Now().UTC().Format(time.RFC3339))
	_, err := e.gh.UpdateCheckRun(ctx, b.repo(), run.ID, github.CheckRunWrite{
		Output: &github.CheckRunOutput{Title: run.Title, Summary: summary, Text: run.Text},
	})
	if err != nil {
		e.ghError(ctx, l, b, "update_check", err)
	}
}

// requiredGreen reports whether every required check succeeded on sha.
func (e *Engine) requiredGreen(ctx context.Context, b *Binding, sha string, l *slog.Logger) (bool, error) {
	var statuses []github.Status
	fetched := false
	for _, c := range b.RequiredChecks {
		if c.AppID != 0 {
			runs, err := e.gh.ListCheckRuns(ctx, b.repo(), sha, github.CheckRunFilter{Name: c.Name, AppID: c.AppID})
			if err != nil {
				e.ghError(ctx, l, b, "check_runs", err)
				return false, err
			}
			ok := false
			for _, r := range runs {
				ok = ok || (r.Name == c.Name && r.AppID == c.AppID && r.HeadSHA == sha && r.Status == "completed" && r.Conclusion == ConclusionSuccess)
			}
			if !ok {
				return false, nil
			}
			continue
		}
		if !fetched {
			var err error
			if statuses, err = e.gh.Statuses(ctx, b.repo(), sha); err != nil {
				e.ghError(ctx, l, b, "statuses", err)
				return false, err
			}
			fetched = true
		}
		ok := false
		for _, s := range statuses {
			ok = ok || (s.Context == c.Name && strings.EqualFold(s.Creator, c.StatusCreator) && s.SHA == sha && s.State == "success")
		}
		if !ok {
			return false, nil
		}
	}
	return true, nil
}

// maxGroups bounds the merge group commits remembered.
const maxGroups = 1000

type queuePollPR struct {
	head             string
	updated          time.Time
	passed, enqueued bool
}

// mergeGroups posts the review check on each merge group commit, whose
// required checks GitHub evaluates again: success when this poll read a
// pass on the queued PR's head, failure when it read a non-pass. A group
// posted as passing is checked on every readable poll: once its PR's head
// stops passing (a hold label or a newer review), the group gets a failing
// check, so the queue cannot merge it on the earlier pass. The group's
// other PRs are ahead of it in the queue and carry their own groups.
//
// A PR in unknown, or every PR when reviews is nil, has no readable review
// state this poll (for example a GitHub rate limit). Its group gets no new
// conclusion and the next poll tries again (HOME-751, Joe's 2026-12-03
// decision). A group with no posted check never passes on an unread state;
// if no poll reads it, the queue's own check timeout removes it. A group
// that already passed keeps its pass until the next readable poll.
func (e *Engine) mergeGroups(ctx context.Context, b *Binding, prs []github.PullRequest, reviews map[int]*github.CheckRun, unknown map[int]bool) {
	if reviews == nil {
		return // The PR listing failed: no review state was read.
	}
	stamp := make(map[int]queuePollPR, len(prs))
	for _, pr := range prs {
		run := reviews[pr.Number]
		if prev, ok := b.queuePRs[pr.Number]; ok && unknown[pr.Number] && prev.head == pr.HeadSHA && prev.updated.Equal(pr.UpdatedAt) {
			// An unread PR (say outside a focused tick) keeps its last stamp,
			// so it alone does not force a queue read. It gets no conclusion.
			stamp[pr.Number] = prev
			continue
		}
		stamp[pr.Number] = queuePollPR{
			head: pr.HeadSHA, updated: pr.UpdatedAt,
			passed:   reviewPassed(run),
			enqueued: run != nil && strings.Contains(run.Summary, enqueuedMarker),
		}
	}
	now := e.cfg.Now()
	repo := b.repo()
	heads, refErr := e.gh.MergeGroupHeads(ctx, repo, b.BaseBranch)
	entries := b.queueEntries
	if refErr != nil || !now.Before(b.queueRefreshAt) || !maps.Equal(stamp, b.queuePRs) || !maps.Equal(heads, b.queueHeads) {
		var err error
		entries, err = e.gh.MergeQueueEntries(ctx, repo, b.BaseBranch)
		b.queueRefreshAt = time.Time{}
		if err != nil {
			e.ghError(ctx, e.log.With("binding", b.Name, "repo", repo), b, "merge_queue", err)
			return
		}
		confirmed := map[string]bool{}
		for _, entry := range entries {
			if entry.HeadCommit != "" {
				confirmed[entry.HeadCommit] = true
			}
		}
		// A ref change can race the GraphQL read. Retry discovery next poll
		// unless both snapshots agree on the group commits.
		if refErr == nil && maps.Equal(confirmed, heads) {
			b.queueRefreshAt = now.Add(5 * time.Minute)
			b.queuePRs, b.queueHeads, b.queueEntries = stamp, heads, entries
		}
	}
	if len(e.groups) > maxGroups {
		clear(e.groups)
	}
	for _, en := range entries {
		key := repo + "@" + en.HeadCommit
		if en.HeadCommit == "" || e.groups[key] == ConclusionFailure {
			continue // a failed group cannot merge; GitHub removes it
		}
		l := e.log.With("binding", b.Name, "repo", repo, "pr", en.Number, "sha", en.PRHeadSHA, "merge_group", en.HeadCommit)
		posted := e.groups[key]
		if posted == "" {
			existing, err := e.reviewCheck(ctx, b, en.HeadCommit)
			if err != nil {
				continue
			}
			if existing != nil {
				posted = ConclusionFailure
				if existing.Status == "completed" && existing.Conclusion == ConclusionSuccess {
					posted = ConclusionSuccess
				}
				e.groups[key] = posted
				if posted == ConclusionFailure {
					continue
				}
			}
		}
		if unknown[en.Number] {
			l.DebugContext(ctx, "merge group check deferred: the queued PR's review state is unread this poll")
			continue
		}
		review := reviews[en.Number] // Only this poll can authorize the queued head.
		passed := reviewPassed(review) && review.HeadSHA == en.PRHeadSHA
		o := github.CheckRunOutput{
			Title:   "Reviewed in the queued PR",
			Summary: fmt.Sprintf("This merge group commit adds PR #%d, whose head %s passed `%s`.", en.Number, short(en.PRHeadSHA), e.cfg.CheckName),
		}
		conclusion := ConclusionSuccess
		switch {
		case posted == "" && !passed:
			conclusion = ConclusionFailure
			o.Title = "Queued PR not reviewed"
			o.Summary = fmt.Sprintf("PR #%d's head %s has no passing `%s`, so this merge group cannot merge.", en.Number, short(en.PRHeadSHA), e.cfg.CheckName)
		case posted == "":
		case !passed:
			// The queued head stopped passing after its group's check, say
			// for a hold label: the group must not merge on the earlier pass.
			conclusion = ConclusionFailure
			o.Title = "Queued PR no longer passes"
			o.Summary = fmt.Sprintf("PR #%d's head %s no longer passes `%s` (a hold or a newer review), so this merge group cannot merge.",
				en.Number, short(en.PRHeadSHA), e.cfg.CheckName)
		default:
			continue // posted and still passing
		}
		now := e.cfg.Now().UTC()
		_, err := e.gh.CreateCheckRun(ctx, repo, github.CheckRunWrite{
			Name: e.cfg.CheckName, HeadSHA: en.HeadCommit, Status: "completed", Conclusion: conclusion,
			StartedAt: &now, CompletedAt: &now, Output: &o,
		})
		if err != nil {
			e.ghError(ctx, l, b, "create_check", err)
			continue
		}
		e.groups[key] = conclusion
		e.m.MergeGroupChecks.WithLabelValues(b.Name, conclusion).Inc()
		l.InfoContext(ctx, "merge group check posted", "conclusion", conclusion)
	}
}

func (e *Engine) ghError(ctx context.Context, l *slog.Logger, b *Binding, call string, err error) {
	if ctx.Err() != nil {
		return // shutting down
	}
	traceFailure(trace.SpanFromContext(ctx), "GitHub "+call+" failed")
	e.m.GitHubErrors.WithLabelValues(b.Name, call).Inc()
	l.WarnContext(ctx, "GitHub call failed", "call", call, "error", err)
}

func (e *Engine) kagentError(ctx context.Context, l *slog.Logger, b *Binding, call string, err error) {
	if ctx.Err() != nil {
		return
	}
	traceFailure(trace.SpanFromContext(ctx), "Kagent "+call+" failed")
	e.m.KagentErrors.WithLabelValues(b.Name, call).Inc()
	l.WarnContext(ctx, "kagent call failed", "call", call, "error", err)
}

func short(sha string) string { return sha[:min(12, len(sha))] }

// Use fixed operation labels because transport errors may include response bodies.
func traceFailure(span trace.Span, operation string) {
	span.RecordError(errors.New(operation))
	span.SetStatus(codes.Error, operation)
}

type reviewUsageKey struct{}

// A review and its checks run sequentially. A goal check can consume two
// tasks when the first answer needs independent confirmation.
type spanUsage struct {
	parent *spanUsage
	span   trace.Span
	total  Usage
	// counted holds the tasks this span already counted. Each span keeps
	// its own set, so a task that a later span resumes still reaches it.
	counted map[string]bool
	// On the root only: whether the review's check run completed, whether
	// the check's state holds the root (State.Trace), and the review round.
	completed, persisted bool
	round                int
}

func (s *spanUsage) root() *spanUsage {
	for s.parent != nil {
		s = s.parent
	}
	return s
}

// parkedLimit ends a parked root whose check never resumed or completed,
// so an abandoned review still exports.
const parkedLimit = 24 * time.Hour

// parkedRoot is the open root span of a review whose worker returned with
// its check still in progress (a quota pause or a retry on the next poll).
// The next worker on that head continues it, so one review is one root.
type parkedRoot struct {
	key   headKey
	usage *spanUsage
	since time.Time
}

// release ends the review's root when its check completed or the process
// is stopping. Otherwise the check stays in progress, so it parks the root
// for the next worker on the same head.
func (e *Engine) release(ctx context.Context, key headKey, usage *spanUsage) {
	if usage == nil {
		return
	}
	if usage.completed {
		usage.span.End()
		return
	}
	if ctx.Err() != nil {
		if !usage.persisted {
			usage.span.SetAttributes(attribute.String("review.verdict", "interrupted"))
			usage.span.End()
		}
		return
	}
	usage.span.AddEvent("review paused")
	e.mu.Lock()
	defer e.mu.Unlock()
	e.parked[key] = &parkedRoot{key: key, usage: usage, since: e.cfg.Now()}
}

// endSuperseded completes the in-progress check of a parked review whose
// head no PR has any more, as cancelled. The completion ends the parked
// root once. A failed write keeps the root parked for the next poll.
func (e *Engine) endSuperseded(ctx context.Context, b *Binding, prs []github.PullRequest, complete bool) {
	if !complete {
		return
	}
	heads := map[string]bool{}
	for _, pr := range prs {
		heads[pr.HeadSHA] = true
	}
	var stale []headKey
	e.mu.Lock()
	for k, p := range e.parked {
		if k.binding == b.Name && p.usage.persisted && !heads[k.sha] {
			stale = append(stale, k)
		}
	}
	e.mu.Unlock()
	for _, k := range stale {
		l := e.log.With("binding", b.Name, "repo", b.repo(), "sha", k.sha)
		run, err := e.reviewCheck(ctx, b, k.sha)
		switch {
		case err != nil:
		case run == nil || run.Status == "completed":
			verdict := ConclusionCancelled
			if run != nil {
				verdict = run.Conclusion
			}
			e.endParked(func(p *parkedRoot) bool { return p.key == k }, verdict)
		default:
			e.complete(ctx, b, run, Outcome{Conclusion: ConclusionCancelled, Output: github.CheckRunOutput{
				Title: "Review cancelled", Summary: "No open PR has this head any more.",
			}}, l)
		}
	}
}

// endParked ends every parked root that match selects, with verdict. It
// reports whether it ended any.
func (e *Engine) endParked(match func(*parkedRoot) bool, verdict string) bool {
	e.mu.Lock()
	var ended []*parkedRoot
	for k, p := range e.parked {
		if match(p) {
			ended = append(ended, p)
			delete(e.parked, k)
		}
	}
	e.mu.Unlock()
	for _, p := range ended {
		p.usage.span.SetAttributes(attribute.String("review.verdict", verdict))
		p.usage.span.End()
	}
	return len(ended) > 0
}

func withUsage(ctx context.Context, span trace.Span) context.Context {
	parent, _ := ctx.Value(reviewUsageKey{}).(*spanUsage)
	return context.WithValue(ctx, reviewUsageKey{}, &spanUsage{span: span, parent: parent})
}

// add sums u into the span's tokens. A span with no reported tokens keeps
// no token attributes, so a missing report never reads as zero tokens.
func (s *spanUsage) add(u Usage) {
	s.total.Input += u.Input
	s.total.Cached += u.Cached
	s.total.Output += u.Output
	if s.total == (Usage{}) {
		return
	}
	s.span.SetAttributes(attribute.Int64("tokens.input", s.total.Input), attribute.Int64("tokens.cached", s.total.Cached), attribute.Int64("tokens.output", s.total.Output))
}

// traceSession records the kagent session of the span's task as
// factory.session.id, the attribute the broker's relay spans carry. kagent
// runs each session as actor session-<id>, and the broker records the
// lowercase id. An environment-wide Honeycomb query grouped by
// factory.session.id joins each review step to the tokens its model calls
// used. A later session of the same span replaces the earlier one.
func traceSession(ctx context.Context, t *kagent.Task) {
	if t == nil || !contextIDPattern.MatchString(t.ContextID) {
		return
	}
	trace.SpanFromContext(ctx).SetAttributes(attribute.String("factory.session.id", strings.ToLower(t.ContextID)))
}

func recordUsage(ctx context.Context, t *kagent.Task) {
	s, _ := ctx.Value(reviewUsageKey{}).(*spanUsage)
	if s == nil {
		return
	}
	u, ok := TaskUsage(t)
	if !ok {
		return
	}
	for ; s != nil; s = s.parent {
		if t.ID != "" {
			if s.counted[t.ID] {
				continue
			}
			if s.counted == nil {
				s.counted = map[string]bool{}
			}
			s.counted[t.ID] = true
		}
		s.add(u)
	}
}

// traceState records root in the check's state, so a later process can
// continue the same root span (restoreRoot).
func newTraceState(root trace.Span, pr int) *TraceState {
	sc := root.SpanContext()
	if !sc.IsValid() {
		return nil
	}
	return &TraceState{
		Parent: formatParent(sc),
		Start:  time.Now().UTC(), PR: pr,
	}
}

func formatParent(sc trace.SpanContext) string {
	return fmt.Sprintf("00-%s-%s-%s", sc.TraceID(), sc.SpanID(), sc.TraceFlags())
}

// resumedTrace reads the root of the review that an in-progress check run
// belongs to. A worker that reattaches to that check continues it.
func resumedTrace(run *github.CheckRun) (*TraceState, bool) {
	if run == nil || run.Status == "completed" || issuesPending(run) {
		return nil, false
	}
	st, _ := LoadState(run.Text)
	if st.Trace == nil {
		return nil, false
	}
	if _, ok := st.Trace.spanContext(); !ok {
		return nil, false
	}
	return st.Trace, true
}

func (t *TraceState) spanContext() (trace.SpanContext, bool) {
	parts := strings.Split(t.Parent, "-")
	if len(parts) != 4 || parts[0] != "00" {
		return trace.SpanContext{}, false
	}
	tid, err := trace.TraceIDFromHex(parts[1])
	if err != nil {
		return trace.SpanContext{}, false
	}
	sid, err := trace.SpanIDFromHex(parts[2])
	if err != nil {
		return trace.SpanContext{}, false
	}
	sc := trace.NewSpanContext(trace.SpanContextConfig{TraceID: tid, SpanID: sid, TraceFlags: trace.FlagsSampled})
	return sc, sc.IsValid()
}

// restoreRoot starts the review root span that ts records, with its trace
// and span IDs (IDGenerator), start time and counted usage.
func restoreRoot(ctx context.Context, ts *TraceState, pr github.PullRequest) (context.Context, trace.Span) {
	sc, _ := ts.spanContext()
	_, root := otel.Tracer("factory-reviewer").Start(context.WithValue(ctx, presetIDsKey{}, sc), "review",
		trace.WithNewRoot(), trace.WithTimestamp(ts.Start), reviewAttributes(pr, max(ts.Round, 1)))
	root.AddEvent("review resumed")
	recordFindings(root, nil)
	ctx = withUsage(trace.ContextWithSpan(ctx, root), root)
	u := ctx.Value(reviewUsageKey{}).(*spanUsage)
	u.persisted, u.round = true, ts.Round
	u.counted = map[string]bool{}
	for _, id := range ts.Tasks {
		u.counted[id] = true
	}
	u.add(ts.Usage)
	return ctx, root
}

type presetIDsKey struct{}

// IDGenerator gives spans random IDs, except a review root that
// restoreRoot starts again after a restart: that root keeps the trace and
// span IDs its check state records, so the review stays one root span.
type IDGenerator struct{}

func (IDGenerator) NewIDs(ctx context.Context) (trace.TraceID, trace.SpanID) {
	if sc, ok := ctx.Value(presetIDsKey{}).(trace.SpanContext); ok && sc.IsValid() {
		return sc.TraceID(), sc.SpanID()
	}
	var tid trace.TraceID
	for !tid.IsValid() {
		_, _ = rand.Read(tid[:])
	}
	return tid, randomSpanID()
}

func (IDGenerator) NewSpanID(context.Context, trace.TraceID) trace.SpanID {
	return randomSpanID()
}

func randomSpanID() trace.SpanID {
	var sid trace.SpanID
	for !sid.IsValid() {
		_, _ = rand.Read(sid[:])
	}
	return sid
}

func reviewAttributes(pr github.PullRequest, round int) trace.SpanStartOption {
	return trace.WithAttributes(attribute.Int("pr.number", pr.Number), attribute.String("pr.head_sha", pr.HeadSHA), attribute.Int("review.round", round))
}

func recordFindings(span trace.Span, findings []Finding) {
	counts := map[string]int{}
	for _, f := range findings {
		counts[f.Severity]++
	}
	for _, severity := range Severities {
		span.SetAttributes(attribute.Int("review.findings."+severity, counts[severity]))
	}
}

func modelDigest(runs []modelRun) string {
	data, _ := json.Marshal(runs)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// The service reads the immutable blobs itself. Only its loopback sidecar's
// execution can corroborate a run. It returns the sidecar's receipts. A run
// names (head, mode, config, input). An agent receipt also claims a status
// and invariant, which must match; a service-derived run claims none. The
// sidecar's trace is the evidence, so a damaged agent copy of a trace cannot
// hide a counterexample. A receipt with any other status (truncated, out of
// memory, timed out) fails applyModelRuns, so it is never a pass.
func (e *Engine) verifyModelRuns(ctx context.Context, b *Binding, head string, runs []modelRun) ([]modelRun, error) {
	seen := map[string]bool{}
	for _, run := range runs {
		key := run.Mode + "/" + run.Config + "/" + run.Input
		if !validModelRun(head, run) || seen[key] {
			return nil, errors.New("invalid, stale or duplicate model evidence")
		}
		seen[key] = true
	}
	if len(runs) == 0 {
		return nil, nil
	}
	if e.modelSlot != nil {
		select {
		case e.modelSlot <- struct{}{}:
			defer func() { <-e.modelSlot }()
		case <-ctx.Done():
			return nil, errors.New("checker queue: " + ctx.Err().Error())
		}
	}
	endpoint := e.cfg.modelVerifierURL
	if endpoint == "" {
		endpoint = "http://127.0.0.1:8097"
	}
	client := http.Client{Timeout: 1225 * time.Second}
	cache := map[string][]byte{}
	verified := make([]modelRun, 0, len(runs))
	for _, run := range runs {
		blobs := map[string][]byte{}
		m := modelForConfig(run.Config)
		for _, name := range []string{m.name + ".tla", run.Config, run.Input, m.module} {
			if name == "" {
				continue
			}
			path := m.dir + name
			if name == m.module {
				path = "bazel/tla/packs/" + name
			}
			if _, ok := cache[path]; !ok {
				data, err := e.gh.FileContent(ctx, b.repo(), path, head)
				if err != nil {
					return nil, errors.New("cannot read model input at the reviewed head")
				}
				cache[path] = data
			}
			blobs[name] = cache[path]
		}
		payload, err := json.Marshal(struct {
			Head, Mode, Config, Input string
			Blobs                     map[string][]byte
		}{head, run.Mode, run.Config, run.Input, blobs})
		if err != nil {
			return nil, err
		}
		resp, err := requestModelCheck(ctx, &client, endpoint, payload)
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 65537))
		resp.Body.Close()
		var actual modelRun
		if err != nil || len(data) > 65536 || resp.StatusCode != 200 || json.Unmarshal(data, &actual) != nil {
			return nil, errors.New("checker receipt missing or incomplete")
		}
		// A run the service derived has no claimed result and takes the
		// sidecar's verdict. An agent's claimed result must match it.
		if actual.Head != head || actual.Mode != run.Mode || actual.Config != run.Config || actual.Input != run.Input ||
			(run.Status != "" && (actual.Status != run.Status || actual.Invariant != run.Invariant)) || (actual.Status == "violation") != (actual.Trace != "") {
			return nil, errors.New("checker receipt inconsistent with the reported run")
		}
		verified = append(verified, actual)
	}
	return verified, nil
}

// Busy replies have no checker process. Retry admission for up to one large
// run, giving each admitted request its own full execution deadline.
func requestModelCheck(ctx context.Context, client *http.Client, endpoint string, payload []byte) (*http.Response, error) {
	until := time.Now().Add(1225 * time.Second)
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, errors.New("checker unavailable")
		}
		if resp.StatusCode != http.StatusServiceUnavailable {
			return resp, nil
		}
		resp.Body.Close()
		if time.Until(until) < time.Second {
			return nil, errors.New("checker admission timed out")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}
