package review

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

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
