package review

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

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

// finish completes the check run, then shows the outcome in the PR comment.
func (e *Engine) finish(ctx context.Context, b *Binding, pr github.PullRequest, run *github.CheckRun, o Outcome, l *slog.Logger) bool {
	o.Output.Text = recordComment(o.Output.Text, run.Text, pr.HeadSHA, o.Comment)
	if !e.complete(ctx, b, run, o, l) {
		return false
	}
	e.queueCompletedComment(ctx, b, pr, run, o.Output.Text, o.Comment)
	return true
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
