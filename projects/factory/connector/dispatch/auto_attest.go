package dispatch

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

// Automatic fencing attestation (HOME-1557). An operator attests a recovery
// hold with `connector recovery confirm-fenced` after reading the fencing
// evidence. The connector reads it itself and attests `retry` only when
// kagent reports every session of the hold deleted (NOT_FOUND or DELETED):
// kagent refuses even a forced delete while a quiescence claim holds, and
// Substrate deletes an actor only through its node's atelet. READY with
// terminal tasks is not proof: a crashed actor that a revert or a synthetic
// status hides may still run. For a lifecycle hold whose session reads idle
// (terminal tasks, no fresh claim), the connector asks kagent for a normal
// delete instead, so the next check can see deletion. The retry opens a
// fresh session, so the old one has no further use
// (specs/recovery_hold.tla):
//
//	pending ─▶ not_before passed ─▶ every session deleted? ─yes─▶ AttestRecovery(retry)
//	   ▲                                  │ no: idle lifecycle session ─▶ DeleteSession
//	   └──────── next check after Interval ◀┘ up to Tries, then gave_up and every 6 Intervals
//
// A hold it cannot prove stays held. FactoryRecoveryHoldUnattested then
// pages on the hold's age. The schedule lives in memory, like the runbook
// healer's: a restart gives each hold a new one, and the alert still pages
// on age. Deletion after NodeGone cleanup can lack a physical kill
// acknowledgment; the liveness lease accepts the same gap (HOME-141).
const (
	autoAttestBy = "connector:auto-attest"

	attestAttested = "attested"
	attestUnproven = "unproven"
	attestDeleting = "delete_requested"
	attestGaveUp   = "gave_up"
	attestError    = "error"
)

// AutoAttest turns on automatic attestation. Claims reads kagent's
// quiescence claims; nil turns off the delete request for idle sessions.
type AutoAttest struct {
	Claims   ClaimReader
	Tries    int
	Interval time.Duration
}

// ClaimReader lists the sessions that hold a quiescence claim. It returns an
// error when it cannot read a fresh sample, never an empty set.
type ClaimReader interface {
	Claims(ctx context.Context) (map[string]bool, error)
}

type attestState struct {
	tries   int
	next    time.Time
	gaveUp  bool
	deletes int
	seen    time.Time
}

type attestSchedule struct {
	mu    sync.Mutex
	holds map[int64]*attestState
}

// autoAttestReasons are the hold reasons whose only open question is
// whether an execution still runs. "caller ownership unproven" also adopts
// the caller identity, so a person must attest it.
var autoAttestReasons = map[string]bool{
	recoveryLifecycle:       true,
	"accepted task missing": true,
	"send outcome unknown":  true,
}

// autoAttest attests a pending hold when the fencing evidence is
// conclusive. It returns true when the hold is now attested.
func (e *Engine) autoAttest(ctx context.Context, hold *store.Recovery) (bool, error) {
	cfg := e.cfg.AutoAttest
	if cfg == nil || hold.State != "pending" || !autoAttestReasons[hold.Reason] ||
		hold.Snapshot.CallerIdentity == "" || e.cfg.Caller == nil {
		return false, nil
	}
	now := e.cfg.Now()
	if now.Before(hold.NotBefore) {
		return false, nil
	}
	s := e.attests.state(hold.ID, now)
	e.attests.mu.Lock()
	skip := now.Before(s.next)
	e.attests.mu.Unlock()
	if skip {
		return false, nil
	}
	evidence, err := e.fencingEvidence(ctx, hold)
	e.attests.mu.Lock()
	defer e.attests.mu.Unlock()
	if err == nil {
		if err := e.st.AttestRecovery(ctx, hold.ID, hold.Fingerprint, "retry", autoAttestBy, evidence); err != nil {
			e.m.AutoAttest.WithLabelValues(attestError).Inc()
			return false, err
		}
		delete(e.attests.holds, hold.ID)
		e.m.AutoAttest.WithLabelValues(attestAttested).Inc()
		e.log.Info("auto-attested a recovery hold", "hold", hold.ID, "evidence", evidence)
		hold.State, hold.Action, hold.By, hold.Evidence = "attested", "retry", autoAttestBy, evidence
		return true, nil
	}
	if !errors.Is(err, errUnproven) {
		// Leadership loss or cancellation: not a check, so no try.
		return false, err
	}
	s.next = now.Add(cfg.Interval)
	if errors.Is(err, errDeleteRequested) {
		e.m.AutoAttest.WithLabelValues(attestDeleting).Inc()
		e.log.Info("auto-attest requested deletion of an idle held session", "hold", hold.ID, "detail", err)
		// A first request is progress; a repeated one means the delete
		// did not finish, so it spends a try.
		s.deletes++
		if s.deletes == 1 {
			return false, nil
		}
	} else {
		e.m.AutoAttest.WithLabelValues(attestUnproven).Inc()
	}
	if s.gaveUp {
		// Keep checking slowly: a later sweep or lease may delete the session.
		s.next = now.Add(6 * cfg.Interval)
		return false, nil
	}
	s.tries++
	if s.tries >= cfg.Tries {
		s.gaveUp = true
		s.next = now.Add(6 * cfg.Interval)
		e.m.AutoAttest.WithLabelValues(attestGaveUp).Inc()
		e.log.Warn("auto-attest gave up; the hold needs an operator", "hold", hold.ID, "tries", s.tries, "error", err)
	}
	return false, nil
}

// state returns a hold's schedule and drops schedules not seen for a day:
// their holds were attested by hand, invalidated or consumed.
func (a *attestSchedule) state(id int64, now time.Time) *attestState {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.holds == nil {
		a.holds = map[int64]*attestState{}
	}
	for other, st := range a.holds {
		if now.Sub(st.seen) > 24*time.Hour {
			delete(a.holds, other)
		}
	}
	s := a.holds[id]
	if s == nil {
		s = &attestState{}
		a.holds[id] = s
	}
	s.seen = now
	return s
}

// errUnproven is evidence that does not prove every execution stopped.
var errUnproven = errors.New("fencing unproven")

// errDeleteRequested is unproven evidence after the check asked kagent to
// delete an idle session.
var errDeleteRequested = fmt.Errorf("%w: deletion requested", errUnproven)

func unproven(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{errUnproven}, args...)...)
}

// fencingEvidence proves, as the hold's pinned caller, that no attempt in
// the hold's snapshot can still execute, and returns the evidence text. Only
// deletion proves it. For a lifecycle hold whose session is idle (READY or
// SUSPENDED with no failure or operation, every attempt task terminal, a
// complete scan with no running task, no fresh quiescence claim, and an
// unchanged second read), it requests a normal delete and returns
// errDeleteRequested. A missing task, or a send whose outcome is unknown, is
// never deleted this way: the liveness lease owns that session. A send kagent
// refused (attempt state sending) is no execution, so a continuation held
// before or after a refused send can be fenced like any idle session.
func (e *Engine) fencingEvidence(ctx context.Context, hold *store.Recovery) (string, error) {
	pinned, identity, err := e.cfg.Caller.Pin(ctx)
	if err != nil || !identity.Valid() {
		return "", unproven("caller identity unreadable")
	}
	if identity.Key() != hold.Snapshot.CallerIdentity {
		return "", unproven("pinned caller differs from the hold's caller")
	}
	if e.sessions == nil {
		return "", unproven("no session client")
	}
	type target struct {
		ref    kagent.AgentRef
		tasks  []string
		unsent bool
	}
	targets := map[string]*target{}
	for _, a := range hold.Snapshot.Attempts {
		if a.ContextID == "" {
			return "", unproven("attempt %d has no session", a.ID)
		}
		ref := kagent.AgentRef{Namespace: a.KagentNamespace, Name: a.KagentAgent}
		t := targets[a.ContextID]
		if t == nil {
			t = &target{ref: ref}
			targets[a.ContextID] = t
		} else if t.ref != ref {
			return "", unproven("session %s has two agents", a.ContextID)
		}
		if a.TaskID == "" {
			// A send attempt in state sending never reached a task: every
			// call kagent answered was a definitive refusal. Only an attempt
			// whose send may still be accepted (ambiguous) is a possible
			// hidden execution that the liveness lease owns.
			if a.State != store.AttemptSending {
				t.unsent = true
			}
		} else {
			t.tasks = append(t.tasks, a.TaskID)
		}
	}
	if len(targets) == 0 {
		return "", unproven("no attempts")
	}
	ids := make([]string, 0, len(targets))
	for id := range targets {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var claims map[string]bool
	var parts, idle []string
	for _, id := range ids {
		t := targets[id]
		if err := e.guard(ctx); err != nil {
			return "", err
		}
		s, err := e.sessions.GetSession(pinned, id)
		if errors.Is(err, kagent.ErrSessionNotFound) {
			parts = append(parts, "session "+id+" not found (deleted)")
			continue
		}
		if err != nil {
			return "", unproven("read session %s: %v", id, err)
		}
		if s == nil || s.ID != id || s.ContextID != id || s.AgentNamespace != t.ref.Namespace || s.AgentName != t.ref.Name {
			return "", unproven("session %s identity differs", id)
		}
		if s.State == kagent.RuntimeDeleted {
			parts = append(parts, "session "+id+" DELETED")
			continue
		}
		if hold.Reason != recoveryLifecycle || t.unsent || !idleSession(s) {
			return "", unproven("session %s state %d operation %d failure %q", id, s.State, s.Operation, s.FailureReason)
		}
		if err := e.tasksSettled(pinned, t.ref, id, t.tasks); err != nil {
			return "", unproven("session %s: %v", id, err)
		}
		if claims == nil {
			if e.cfg.AutoAttest.Claims == nil {
				return "", unproven("no claim reader")
			}
			if claims, err = e.cfg.AutoAttest.Claims.Claims(ctx); err != nil {
				return "", unproven("read claims: %v", err)
			}
		}
		if claims[id] {
			return "", unproven("session %s holds a quiescence claim", id)
		}
		again, err := e.sessions.GetSession(pinned, id)
		if err != nil || again == nil || again.State != s.State || again.Operation != s.Operation || again.FailureReason != "" {
			return "", unproven("session %s changed during the check", id)
		}
		idle = append(idle, id)
	}
	if len(idle) > 0 {
		var errs []error
		for _, id := range idle {
			if err := e.guard(ctx); err != nil {
				return "", err
			}
			if _, err := e.sessions.DeleteSession(pinned, id); err != nil && !errors.Is(err, kagent.ErrSessionNotFound) {
				errs = append(errs, fmt.Errorf("delete %s: %v", id, err))
			}
		}
		if len(errs) > 0 {
			return "", unproven("%v", errors.Join(errs...))
		}
		return "", errDeleteRequested
	}
	return fmt.Sprintf("%s at %s: %s", autoAttestBy, e.cfg.Now().UTC().Format(time.RFC3339), strings.Join(parts, "; ")), nil
}

// idleSession is a session whose runtime takes no turn and runs no
// lifecycle operation.
func idleSession(s *kagent.Session) bool {
	return (s.State == kagent.RuntimeReady || s.State == kagent.RuntimeSuspended) && !s.Crashed() &&
		s.FailureReason == "" && (s.Operation == 0 || s.Operation == kagent.OperationNone)
}

// tasksSettled reads each named task and scans every task of the session.
// Every task must be terminal, and the scan must be complete.
func (e *Engine) tasksSettled(ctx context.Context, ref kagent.AgentRef, contextID string, named []string) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for _, id := range named {
		t, err := e.tasks.GetTask(ctx, ref, id)
		if err != nil {
			return fmt.Errorf("read task %s: %w", id, err)
		}
		if t == nil || t.ID != id || t.ContextID != contextID || !kagent.Terminal(t.Status.State) {
			return fmt.Errorf("task %s is not terminal", id)
		}
	}
	var coverage taskListCoverage
	seen := map[string]bool{}
	token := ""
	for {
		page, err := e.tasks.ListTasks(ctx, ref, contextID, "", token)
		if err != nil {
			return fmt.Errorf("list tasks: %w", err)
		}
		if err := coverage.observe(page); err != nil {
			return err
		}
		for _, t := range page.Tasks {
			if t.ContextID != contextID || !kagent.Terminal(t.Status.State) {
				return fmt.Errorf("task %s is %s", t.ID, t.Status.State)
			}
		}
		if page.NextPageToken == "" {
			return coverage.complete()
		}
		if len(page.Tasks) == 0 || seen[page.NextPageToken] {
			return errors.New("task scan: repeated or empty page")
		}
		seen[page.NextPageToken] = true
		token = page.NextPageToken
	}
}
