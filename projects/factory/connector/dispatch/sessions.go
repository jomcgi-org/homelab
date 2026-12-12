package dispatch

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

const (
	// sessionSweepEvery spaces the sweeps of finished sessions.
	sessionSweepEvery = 10 * time.Minute
	// sessionQuiet keeps a session whose last attempt finished recently.
	sessionQuiet = 15 * time.Minute
	// stoppedSessionKeep is how long a stopped work item keeps its session
	// for a run that resumes it soon after the stop. A later run opens a new
	// session with the issue brief, the work branch and the PR.
	stoppedSessionKeep = time.Hour
	// reviewSessionKeep is how long a work item in review keeps its session.
	// A revision within it continues the session; a later one opens a new
	// session with the issue brief, the work branch and the PR. Joe chose
	// one hour on 2026-12-02, when review sessions filled the nodes' disks.
	reviewSessionKeep = time.Hour
	// maxSessionPages bounds one sweep's listing of an agent's sessions.
	maxSessionPages = 50
	// maxSessionDeletes bounds the deletes of one sweep, so a slow kagent
	// cannot hold the tick for long. Each delete runs inline in kagent.
	maxSessionDeletes = 10
)

// sweepSessions deletes the coder sessions no run will send to again
// (store.FinishedSessions). Each keeps a Substrate snapshot, about 340 MB,
// until it is deleted, and kagent expires an idle session only after its idle
// TTL (HOME-136). It deletes only sessions kagent lists for the pinned
// caller, so only the connector's own, and never with force: kagent refuses
// to delete a session during a turn. Each delete is recorded before it is
// sent and confirmed once kagent no longer has the session, so a lost
// response or a session left DELETING is deleted again. Before the coder
// sessions, it deletes the ended Arbiter sessions with force
// (sweepArbiterSessions).
func (e *Engine) sweepSessions(ctx context.Context) (result error) {
	if e.sessions == nil || e.cfg.Caller == nil {
		return nil
	}
	now := e.cfg.Now()
	if !e.swept.IsZero() && now.Sub(e.swept) < sessionSweepEvery {
		return nil
	}
	e.swept = now
	defer func() {
		count, err := e.st.LongRefusedSessionDeletes(ctx)
		if err != nil {
			result = errors.Join(result, err)
			return
		}
		e.m.SessionDeletesRefused.Set(float64(count))
	}()
	ctx, identity, err := e.cfg.Caller.Pin(ctx)
	if err != nil || !identity.Valid() {
		return callerUncertain(err)
	}
	budget := maxSessionDeletes
	var errs []error
	if err := e.retryGuardSessionCleanup(ctx, identity.Key(), &budget); err != nil {
		if fatal(err) {
			return err
		}
		errs = append(errs, err)
	}
	if err := e.sweepArbiterSessions(ctx, identity, &budget); err != nil {
		if fatal(err) {
			return err
		}
		errs = append(errs, err)
	}
	for _, b := range e.cfg.Bindings {
		finished, err := e.st.FinishedSessions(ctx, b.Name, stoppedSessionKeep, reviewSessionKeep, sessionQuiet)
		if err != nil {
			return err
		}
		var agents []kagent.AgentRef
		byAgent := map[kagent.AgentRef][]store.FinishedSession{}
		for _, f := range finished {
			ref := kagent.AgentRef{Namespace: f.KagentNamespace, Name: f.KagentAgent}
			if byAgent[ref] == nil {
				agents = append(agents, ref)
			}
			byAgent[ref] = append(byAgent[ref], f)
		}
		for _, ref := range agents {
			listed, complete, err := e.callerSessions(ctx, ref, identity)
			if err != nil {
				if fatal(err) {
					return err
				}
				errs = append(errs, fmt.Errorf("list sessions of %s/%s: %w", ref.Namespace, ref.Name, err))
				continue
			}
			for _, f := range byAgent[ref] {
				if s := listed[f.ContextID]; s == nil || s.State == kagent.RuntimeDeleted {
					// A recorded delete has taken effect when a complete
					// listing by the same caller no longer shows its session.
					// kagent scopes a listing to the caller, so another
					// caller's listing proves nothing.
					if complete && f.RequestedBy != "" && f.RequestedBy == identity.Key() {
						if err := e.confirmDeletion(ctx, f.ContextID); err != nil {
							return err
						}
					}
					continue
				}
				if f.CoolingDown {
					continue
				}
				if budget == 0 {
					return errors.Join(errs...)
				}
				budget--
				if err := e.deleteFinished(ctx, f, identity.Key()); err != nil {
					if fatal(err) {
						return err
					}
					errs = append(errs, err)
				}
			}
		}
	}
	return errors.Join(errs...)
}

// sweepArbiterSessions deletes with force the connector's Arbiter sessions
// (HoldArbiter) that no pending hold ruling records and that are older than
// the ruling timeout. The Arbiter pool has few workers, and each open
// session holds one. Such a session belongs to a ruling that is decided or
// abandoned, or to an ambiguous send whose ruling timed out, and no poll
// reads it again. The delete at the ruling's end goes without force, so
// kagent refuses it while the cancelled turn still runs; this sweep also
// retries a delete that failed. kagent lists only the caller's sessions, so
// the reviewer's Arbiter sessions never show here. It spends the sweep's
// delete budget.
func (e *Engine) sweepArbiterSessions(ctx context.Context, identity kagent.CallerIdentity, budget *int) error {
	a := e.cfg.HoldArbiter
	if a == nil || *budget == 0 {
		return nil
	}
	listed, _, err := e.callerSessions(ctx, a.Agent, identity)
	if err != nil || len(listed) == 0 {
		return err
	}
	pending := map[string]bool{}
	rows, err := e.st.DB.QueryContext(ctx, `SELECT session_id FROM hold_ruling WHERE decided_at IS NULL AND session_id IS NOT NULL`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		pending[id] = true
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	now := e.cfg.Now()
	var errs []error
	for _, id := range slices.Sorted(maps.Keys(listed)) {
		s := listed[id]
		if s.State == kagent.RuntimeDeleted || pending[id] || s.CreatedAt.IsZero() || now.Sub(s.CreatedAt) < a.Timeout {
			continue
		}
		if *budget == 0 {
			break
		}
		*budget--
		if err := e.guard(ctx); err != nil {
			return err
		}
		if _, err := e.sessions.ForceDeleteSession(ctx, id); err != nil && !errors.Is(err, kagent.ErrSessionNotFound) {
			errs = append(errs, fmt.Errorf("delete arbiter session %s: %w", id, err))
			continue
		}
		e.m.SessionsDeleted.WithLabelValues("arbiter").Inc()
		e.log.InfoContext(ctx, "deleted an ended arbiter session", "context_id", id, "created", s.CreatedAt)
	}
	return errors.Join(errs...)
}

// callerSessions lists the caller's sessions of agent by ID. kagent lists
// only the caller's own; a session that names another creator is skipped as
// well. complete is false for a listing cut short by maxSessionPages or a
// repeated page token: an unlisted session may then still exist. Each page
// request is journaled before it is sent (BeginStatusRead), under a message
// ID that a retry of the same request shares.
func (e *Engine) callerSessions(ctx context.Context, agent kagent.AgentRef, identity kagent.CallerIdentity) (map[string]*kagent.Session, bool, error) {
	out := map[string]*kagent.Session{}
	token := ""
	for page := 0; page < maxSessionPages; page++ {
		if err := e.BeginStatusRead(ctx, listSessionsID(agent, token)); err != nil {
			return nil, false, err
		}
		ss, next, err := e.sessions.ListSessions(ctx, agent, token)
		if err != nil {
			return nil, false, err
		}
		for _, s := range ss {
			if s != nil && s.ID != "" && (s.Creator == "" || s.Creator == identity.PrincipalID()) {
				out[s.ID] = s
			}
		}
		if next == "" {
			return out, true, nil
		}
		if next == token {
			break
		}
		token = next
	}
	return out, false, nil
}

// listSessionsID is the read journal's message ID of one ListSessions page
// request: the agent and a digest of the opaque page token.
func listSessionsID(agent kagent.AgentRef, token string) string {
	sum := sha256.Sum256([]byte(token))
	return "kagent/ListSessions/" + agent.Namespace + "/" + agent.Name + "/" + hex.EncodeToString(sum[:8])
}

// deleteFinished records the delete, releasing a session its work item
// still records in the same transaction, then sends it. A failed delete
// leaves a recorded session the work item no longer records, which the next
// sweep deletes again.
func (e *Engine) deleteFinished(ctx context.Context, f store.FinishedSession, caller string) error {
	released := !f.Current
	err := e.w.Tx(ctx, func(tx *sql.Tx) error {
		if f.Current {
			var err error
			if released, err = e.st.ReleaseSession(ctx, tx, f.WorkItemID, f.ContextID); err != nil || !released {
				return err
			}
		}
		return e.st.RecordSessionDeletion(ctx, tx, f, e.w.Epoch, caller)
	})
	if err != nil || !released {
		return err
	}
	if err := e.guard(ctx); err != nil {
		return err
	}
	_, err = e.sessions.DeleteSession(ctx, f.ContextID)
	switch {
	case errors.Is(err, kagent.ErrSessionNotFound):
		if err := e.confirmDeletion(ctx, f.ContextID); err != nil {
			return err
		}
	case errors.Is(err, kagent.ErrSessionUnrecoverable):
		return e.w.Tx(ctx, func(tx *sql.Tx) error { return e.st.RefuseSessionDeletion(ctx, tx, f.ContextID) })
	case err == nil:
		if err := e.w.Tx(ctx, func(tx *sql.Tx) error { return e.st.ClearSessionRefusal(ctx, tx, f.ContextID) }); err != nil {
			return err
		}
	default:
		return fmt.Errorf("delete session %s of %s: %w", f.ContextID, f.IssueKey, err)
	}
	e.m.SessionsDeleted.WithLabelValues(f.Reason).Inc()
	e.log.InfoContext(ctx, "deleted a finished session", "context_id", f.ContextID, "work_item", f.WorkItemID,
		"issue", f.IssueKey, "reason", f.Reason)
	return nil
}

// confirmDeletion records that kagent no longer has the session.
func (e *Engine) confirmDeletion(ctx context.Context, id string) error {
	return e.w.Tx(ctx, func(tx *sql.Tx) error {
		return e.st.ConfirmSessionDeletion(ctx, tx, id)
	})
}

// TrackGuardSession records cleanup before sending any work to a probe session.
// The deadline leaves the ten-minute probe and its inline deletion time to finish.
func (e *Engine) TrackGuardSession(ctx context.Context, request string, agent kagent.AgentRef, id string, pending bool) error {
	ctx, identity, err := e.cfg.Caller.Pin(ctx)
	if err != nil || !identity.Valid() {
		return callerUncertain(err)
	}
	return e.w.Tx(ctx, func(tx *sql.Tx) error {
		var err error
		if pending {
			_, err = tx.ExecContext(ctx, `INSERT INTO factory_private.guard_probe_cleanup(request_id,caller,namespace,agent,session_id,retry_at)
 VALUES ($1,$2,$3,$4,$5,now()+interval '13 minutes')
 ON CONFLICT(request_id) DO UPDATE SET retirement_evidence=NULL,session_id=EXCLUDED.session_id WHERE guard_probe_cleanup.caller=EXCLUDED.caller`, request, identity.Key(), agent.Namespace, agent.Name, id)
		} else {
			_, err = tx.ExecContext(ctx, "DELETE FROM factory_private.guard_probe_cleanup WHERE request_id=$1 AND caller=$2", request, identity.Key())
		}
		return err
	})
}

// SetGuardRef records the leased cleanup obligation before publish. Clearing
// it authorizes session deletion after GitHub confirms the ref is absent.
func (e *Engine) SetGuardRef(ctx context.Context, request, revision, expected string) error {
	ctx, identity, err := e.cfg.Caller.Pin(ctx)
	if err != nil || !identity.Valid() {
		return callerUncertain(err)
	}
	return e.w.Tx(ctx, func(tx *sql.Tx) error {
		var key string
		return tx.QueryRowContext(ctx, "UPDATE factory_private.guard_probe_cleanup SET retirement_evidence=NULL,revision=COALESCE(NULLIF($3,''),revision),expected_tip=$4 WHERE request_id=$1 AND caller=$2 RETURNING request_id", request, identity.Key(), revision, expected).Scan(&key)
	})
}

type GuardCleanup struct {
	Agent                                        kagent.AgentRef
	Session, Request, Revision, Expected, TaskID string
	Attempt                                      int
}
type GuardProgress struct {
	TaskID      string
	Retry, Done bool
}

var ErrGuardCleanupPending = errors.New("prior guarded push cleanup is pending")

// A caller must drain its own rows.
// A retired caller can also be reconciled by an operator with independent
// evidence of ref and session absence (push-guard/README.md).
func (e *Engine) CheckGuardCleanup(ctx context.Context) error {
	ctx, identity, err := e.cfg.Caller.Pin(ctx)
	if err != nil || !identity.Valid() {
		return callerUncertain(err)
	}
	return e.w.Tx(ctx, func(tx *sql.Tx) error {
		var pending bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM factory_private.guard_probe_cleanup WHERE retirement_evidence IS NULL OR caller=$1)", identity.Key()).Scan(&pending); err != nil {
			return err
		}
		if pending {
			return ErrGuardCleanupPending
		}
		return nil
	})
}

func (e *Engine) retryGuardSessionCleanup(ctx context.Context, caller string, budget *int) error {
	var request, id, revision, expected, taskID string
	var attempt int
	var agent kagent.AgentRef
	err := e.w.Tx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `UPDATE factory_private.guard_probe_cleanup SET retirement_evidence=NULL,retry_at=now()+interval '3 minutes' WHERE request_id=(SELECT request_id FROM factory_private.guard_probe_cleanup WHERE caller=$1 AND retry_at<=now() ORDER BY retry_at LIMIT 1) RETURNING request_id,namespace,agent,session_id,revision,expected_tip,cleanup_attempt,task_id`, caller).Scan(&request, &agent.Namespace, &agent.Name, &id, &revision, &expected, &attempt, &taskID)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	*budget = *budget - 1
	if id == "" {
		if err := e.BeginStatusRead(ctx, "guard-recovery/"+request+"/create"); err != nil {
			return err
		}
		session, err := e.sessions.CreateSession(ctx, agent, request)
		if err != nil {
			return err
		}
		if session == nil || session.ID == "" || session.ID != session.ContextID || session.AgentNamespace != agent.Namespace || session.AgentName != agent.Name {
			return errors.New("unexpected recovered probe session")
		}
		id = session.ID
		if err := e.TrackGuardSession(ctx, request, agent, id, true); err != nil {
			return err
		}
	}
	if expected != "" {
		if e.RecoverGuardRef == nil {
			return errors.New("guard ref cleanup unavailable")
		}
		progress, err := e.RecoverGuardRef(ctx, GuardCleanup{Agent: agent, Session: id, Request: request, Revision: revision, Expected: expected, Attempt: attempt, TaskID: taskID})
		if err != nil {
			return err
		}
		if !progress.Done {
			return e.w.Tx(ctx, func(tx *sql.Tx) error {
				if progress.Retry {
					attempt++
				}
				_, err := tx.ExecContext(ctx, "UPDATE factory_private.guard_probe_cleanup SET task_id=$3,cleanup_attempt=$4 WHERE request_id=$1 AND caller=$2", request, caller, progress.TaskID, attempt)
				return err
			})
		}
		if err := e.SetGuardRef(ctx, request, "", ""); err != nil {
			return err
		}
	}
	if err := e.BeginStatusRead(ctx, "guard-recovery/"+request+"/delete"); err != nil {
		return err
	}
	deleted, err := e.sessions.DeleteSession(ctx, id)
	if err != nil && !errors.Is(err, kagent.ErrSessionNotFound) {
		return err
	}
	if err == nil && (deleted == nil || deleted.State != kagent.RuntimeDeleted) {
		return nil
	}
	return e.TrackGuardSession(ctx, request, agent, id, false)
}
