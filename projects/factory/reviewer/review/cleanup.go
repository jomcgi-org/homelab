package review

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
)

// SessionCleaner is the part of kagent's SessionService the reviewer uses to
// name the sessions its reviews run in and to delete the ones no review will
// resume. Each session keeps a Substrate snapshot (about 340 MB) until it is
// deleted, and kagent expires idle sessions only after its idle TTL (HOME-136).
type SessionCleaner interface {
	ListSessions(ctx context.Context, agent kagent.AgentRef, pageToken string) ([]*kagent.Session, string, error)
	DeleteSession(ctx context.Context, id string) (*kagent.Session, error)
	// ForceDeleteSession also ends the session's active tasks. The sweep
	// uses it only for a session whose open task is stuck (stuckAfter).
	ForceDeleteSession(ctx context.Context, id string) (*kagent.Session, error)
	NameSession(ctx context.Context, id, name string) (*kagent.Session, error)
}

const (
	// cleanupEvery spaces the session sweeps of one binding.
	cleanupEvery = 10 * time.Minute
	// cleanupGrace protects a new session: its first turn may still be
	// starting, or its name not yet written.
	cleanupGrace = 15 * time.Minute
	// unnamedIdle is how long a session with no name (opened before the
	// reviewer named its sessions, or whose name write failed) must go
	// without a task change before it is deleted.
	unnamedIdle = 12 * time.Hour
	// reviewIdle is how long the newest session of an open PR is kept
	// without a task change. A later head then reviews in a new session.
	// Joe chose one hour on 2026-12-02, when review sessions held 14 GiB of
	// each node's Garage copy (HOME-1172; coder sessions: #9034).
	reviewIdle = time.Hour
	// maxSessionPages bounds one sweep's listing. A sweep that cannot list
	// every session deletes none, since an unlisted session may be the
	// newest of its PR.
	maxSessionPages = 50
)

// Why the sweep deleted a session. The values bound the metric's reason
// label.
const (
	cleanupClosed     = "closed"     // its PR is no longer open into the base branch
	cleanupSuperseded = "superseded" // a newer session of the same PR exists
	cleanupIdle       = "idle"       // unnamed, and idle for unnamedIdle
	cleanupStale      = "stale"      // the newest of an open PR, idle for reviewIdle
	cleanupRetry      = "retry"      // an admitted delete left it DELETING
	cleanupStuck      = "stuck"      // deleted with force: its open task is stuck
)

// SessionName is the display name of the sessions that review PR number of
// repo ("owner/name").
func SessionName(repo string, number int) string {
	return "factory-review/" + repo + "/" + strconv.Itoa(number)
}

// sessionPR is the PR a session name of repo refers to.
func sessionPR(name, repo string) (int, bool) {
	rest, ok := strings.CutPrefix(name, "factory-review/"+repo+"/")
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(rest)
	return n, err == nil && n > 0 && strconv.Itoa(n) == rest
}

// nameSession names the session a review task runs in after its PR, so the
// sweep knows which PR it belongs to. A failed write leaves the session
// unnamed, and the sweep then deletes it only after unnamedIdle.
func (e *Engine) nameSession(ctx context.Context, b *Binding, pr github.PullRequest, contextID string, l *slog.Logger) {
	if e.cfg.Cleaner == nil || !contextIDPattern.MatchString(contextID) {
		return
	}
	if _, err := e.cfg.Cleaner.NameSession(ctx, contextID, SessionName(b.repo(), pr.Number)); err != nil {
		e.kagentError(ctx, l, b, "name_session", err)
	}
}

// sweepSessions starts a sweep of the binding's review sessions when
// cleanupEvery has passed since the last one and none still runs. It needs
// the complete listing of the binding's open PRs. Deletes run inline in
// kagent and take seconds each, so the sweep runs beside the poll loop.
func (e *Engine) sweepSessions(ctx context.Context, b *Binding, prs []github.PullRequest, complete bool, l *slog.Logger) {
	if e.cfg.Cleaner == nil || !complete {
		return
	}
	now := e.cfg.Now()
	e.mu.Lock()
	if e.sweeping[b.Name] || now.Sub(e.swept[b.Name]) < cleanupEvery {
		e.mu.Unlock()
		return
	}
	e.sweeping[b.Name], e.swept[b.Name] = true, now
	e.mu.Unlock()
	open := map[int]bool{}
	for _, pr := range prs {
		open[pr.Number] = true
	}
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer func() {
			e.mu.Lock()
			e.sweeping[b.Name] = false
			e.mu.Unlock()
		}()
		e.sweep(ctx, b, open, l)
		if alternate := b.interdiffBinding(); alternate != b {
			e.sweep(ctx, alternate, open, l)
		}
	}()
}

// sweep deletes the binding's sessions that no review will resume:
//   - every session of a PR that is no longer open (closed);
//   - every session of an open PR but its newest (superseded), since a
//     later head resumes only the session the last review recorded, and
//     that is the PR's newest unless every later attempt failed;
//   - an unnamed session idle for unnamedIdle (idle);
//   - the newest session of an open PR idle for reviewIdle (stale). The
//     next review of the PR then finds it missing and starts fresh;
//   - a session left DELETING by a delete kagent admitted but did not
//     finish (retry). kagent keeps such a delete retryable without force.
//
// A session of the first four kinds whose open tasks are all stuck is
// deleted with force (stuck). An open task is stuck when its state has not
// changed for stuckAfter, twice the attempt timeout: the review that sent it
// gave up and cancelled it after the timeout, and kagent did not confirm the
// cancellation, as when the turn's runtime died. kagent refuses a delete
// without force while any task of the session is open, so without force such
// a session stays until kagent's idle TTL (HOME-1172).
//
// It never deletes a session younger than cleanupGrace, one named for
// another repository, or one with an open task that changed within
// stuckAfter. kagent refuses a delete without force during a turn; the
// force delete of a stuck session skips that check.
func (e *Engine) sweep(ctx context.Context, b *Binding, open map[int]bool, l *slog.Logger) {
	now := e.cfg.Now()
	var all []*kagent.Session
	token := ""
	for page := 0; ; page++ {
		if page == maxSessionPages {
			l.WarnContext(ctx, "too many review sessions to list; deleting none this sweep", "listed", len(all))
			return
		}
		ss, next, err := e.cfg.Cleaner.ListSessions(ctx, b.Agent, token)
		if err != nil {
			e.kagentError(ctx, l, b, "list_sessions", err)
			return
		}
		all = append(all, ss...)
		if next == "" {
			break
		}
		token = next
	}
	type entry struct {
		s  *kagent.Session
		pr int
	}
	var live []entry
	newest := map[int]*kagent.Session{}
	for _, s := range all {
		if s == nil || s.State == kagent.RuntimeDeleted || !contextIDPattern.MatchString(s.ID) ||
			(s.AgentNamespace != "" && (s.AgentNamespace != b.Agent.Namespace || s.AgentName != b.Agent.Name)) {
			continue
		}
		pr := 0
		if s.Name != "" {
			n, ok := sessionPR(s.Name, b.repo())
			if !ok {
				continue // Named by someone else, or for another binding's repository.
			}
			pr = n
		}
		if pr != 0 && s.State != kagent.RuntimeDeleting {
			if cur := newest[pr]; cur == nil || s.CreatedAt.After(cur.CreatedAt) ||
				(s.CreatedAt.Equal(cur.CreatedAt) && s.ID > cur.ID) {
				newest[pr] = s
			}
		}
		live = append(live, entry{s, pr})
	}
	deleted := map[string]int{}
	busy, failed := 0, 0
	for _, en := range live {
		if ctx.Err() != nil {
			return
		}
		s := en.s
		if s.CreatedAt.IsZero() || now.Sub(s.CreatedAt) < cleanupGrace {
			continue
		}
		var reason string
		switch {
		case s.State == kagent.RuntimeDeleting:
			// No turn runs in a deleting session, so its tasks are not read.
			if e.deleteSession(ctx, b, s, cleanupRetry, en.pr, l) {
				deleted[cleanupRetry]++
			} else {
				failed++
			}
			continue
		case en.pr == 0:
			reason = cleanupIdle
		case !open[en.pr]:
			reason = cleanupClosed
		case newest[en.pr] != s:
			reason = cleanupSuperseded
		case now.Sub(s.CreatedAt) < reviewIdle:
			continue
		default:
			reason = cleanupStale
		}
		last, running, stuck, ok := e.sessionActivity(ctx, b, s, l)
		switch {
		case !ok:
			failed++
			continue
		case running:
			busy++
			continue
		case reason == cleanupIdle && now.Sub(last) < unnamedIdle:
			continue
		case reason == cleanupStale && now.Sub(last) < reviewIdle:
			continue
		}
		if stuck {
			l.InfoContext(ctx, "a review session's open task is stuck; deleting it with force",
				"context_id", s.ID, "pr", en.pr, "reason", reason, "last_change", last)
			reason = cleanupStuck
		}
		if !e.deleteSession(ctx, b, s, reason, en.pr, l) {
			failed++
			continue
		}
		deleted[reason]++
	}
	l.InfoContext(ctx, "review sessions swept", "listed", len(all), "closed", deleted[cleanupClosed],
		"superseded", deleted[cleanupSuperseded], "idle", deleted[cleanupIdle], "stale", deleted[cleanupStale], "stuck", deleted[cleanupStuck], "retried", deleted[cleanupRetry],
		"busy", busy, "failed", failed)
}

// deleteSession deletes one session, with force only for reason stuck, and
// reports whether it is gone or going.
func (e *Engine) deleteSession(ctx context.Context, b *Binding, s *kagent.Session, reason string, pr int, l *slog.Logger) bool {
	del := e.cfg.Cleaner.DeleteSession
	if reason == cleanupStuck {
		del = e.cfg.Cleaner.ForceDeleteSession
	}
	if _, err := del(ctx, s.ID); err != nil && !errors.Is(err, kagent.ErrSessionNotFound) {
		e.kagentError(ctx, l, b, "delete_session", err)
		return false
	}
	e.m.SessionsDeleted.WithLabelValues(b.Name, reason).Inc()
	l.InfoContext(ctx, "deleted a review session", "context_id", s.ID, "reason", reason, "pr", pr)
	return true
}

// stuckAfter is how long an open task may go without a state change before
// the sweep treats it as stuck: twice the attempt timeout, after which the
// review that sent it has cancelled it.
func (e *Engine) stuckAfter() time.Duration { return 2 * e.cfg.Timeout }

// sessionActivity reads a session's tasks: when one last changed (the
// session's creation when none reports a time), whether an open task
// changed within stuckAfter (running), and whether the session has open
// tasks and all of them are older (stuck). ok is false when the listing
// failed or was incomplete.
func (e *Engine) sessionActivity(ctx context.Context, b *Binding, s *kagent.Session, l *slog.Logger) (last time.Time, running, stuck, ok bool) {
	page, err := e.tasks.ListTasks(ctx, b.Agent, s.ID, "", "")
	if err != nil {
		if errors.Is(err, kagent.ErrTaskNotFound) {
			return s.CreatedAt, false, false, true
		}
		e.kagentError(ctx, l, b, "list_tasks", err)
		return time.Time{}, false, false, false
	}
	if page == nil || page.NextPageToken != "" || page.TotalSize != len(page.Tasks) {
		return time.Time{}, false, false, false
	}
	now := e.cfg.Now()
	last = s.CreatedAt
	open := false
	for _, t := range page.Tasks {
		if t == nil {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, t.Status.Timestamp)
		if err != nil {
			at = taskCreated(t.ID, now)
		}
		if at.After(last) {
			last = at
		}
		if !kagent.Quiescent(t.Status.State) {
			open = true
			if now.Sub(at) < e.stuckAfter() {
				running = true
			}
		}
	}
	return last, running, open && !running, true
}

// taskCreated is the creation time in a UUIDv7 task ID, or now. kagent
// leaves the status time empty on some open tasks: on 2026-12-02, 27 review
// sessions held a WORKING task with no time, created 1 to 15 days earlier
// (HOME-1172). A task changes no earlier than it is created, so its
// creation time bounds its last change from below. Any other ID counts as
// now, so an idle check keeps the session and an open task counts as
// running.
func taskCreated(id string, now time.Time) time.Time {
	if len(id) != 36 || id[8] != '-' || id[13] != '-' || id[18] != '-' || id[23] != '-' {
		return now
	}
	hex := strings.ReplaceAll(id, "-", "")
	// Version 7, RFC 9562 variant (10xx).
	if len(hex) != 32 || hex[12] != '7' || !strings.ContainsRune("89abAB", rune(hex[16])) {
		return now
	}
	for _, c := range hex {
		if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
			return now
		}
	}
	ms, err := strconv.ParseUint(hex[:12], 16, 64)
	if err != nil {
		return now
	}
	at := time.UnixMilli(int64(ms))
	if at.After(now) {
		return now
	}
	return at
}
