package review

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/dispatch"
	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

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
			if key := goalKey(in.issues); key != "" && in.goal == nil && res.a != nil && onlyGoalUnavailable(res.a, key) &&
				e.retryGoal(b, currentPR.HeadSHA) {
				// No code change answers a goal check that gave no answer, so
				// hold this head and review it again instead of failing it into
				// a revision round (HOME-1793).
				st, _ := LoadState(res.o.Output.Text)
				e.holdIssues(ctx, b, currentPR, run, st, []Finding{goalRetryFinding(key)})
				return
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
