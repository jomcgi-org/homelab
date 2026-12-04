package store

import (
	"context"
	"time"
)

// Why a session is finished. The values bound the connector's metric label.
const (
	SessionDone     = "done"     // its work item merged
	SessionStopped  = "stopped"  // its work item stopped and no run resumed it
	SessionReview   = "review"   // its work item waited in review and no run resumed it
	SessionReplaced = "replaced" // its work item no longer records it
	SessionStuck    = "stuck"    // kagent did not confirm a cancellation in it (HOME-141)
)

// FinishedSession is a kagent session of a work item that no open attempt,
// pending cancellation or recovery hold uses. Current is true when the work
// item still records it: ReleaseSession must clear that before the session
// is deleted. RequestedBy is the caller boundary that recorded a delete not
// yet confirmed, empty when none was recorded.
type FinishedSession struct {
	ContextID       string
	WorkItemID      int64
	IssueKey        string
	KagentNamespace string
	KagentAgent     string
	Reason          string
	Current         bool
	RequestedBy     string
	CoolingDown     bool
}

// FinishedSessions lists the binding's finished sessions:
//   - the session of a done work item;
//   - the session of a work item stopped for stoppedKeep, the time a run
//     that resumes it may still use it;
//   - the session of a work item in review for reviewKeep. Each session
//     holds a Substrate snapshot with three Garage copies, and many items
//     wait in review for hours. A later revision opens a new session.
//   - every session a work item no longer records.
//
// A session whose last attempt finished within quiet, or whose work item
// has an open run (only for a session the work item still records), is not
// listed, nor is a session whose deletion is confirmed. Times are the
// database's.
func (s *Store) FinishedSessions(ctx context.Context, binding string, stoppedKeep, reviewKeep, quiet time.Duration) ([]FinishedSession, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT DISTINCT ON (a.context_id) a.context_id, w.id, w.issue_key, a.kagent_namespace, a.kagent_agent,
			CASE WHEN a.context_id = w.session_id OR (w.session_id IS NULL AND w.state IN ('done', 'stopped', 'review'))
				THEN w.state ELSE 'replaced' END,
			(a.context_id = w.session_id) IS TRUE,
			coalesce(d.caller_identity, ''), coalesce(d.retry_at > now(), false)
		FROM delivery_attempt a
		LEFT JOIN session_deletion d ON d.context_id = a.context_id
		JOIN run r ON r.id = a.run_id
		JOIN work_item w ON w.id = r.work_item_id
		WHERE w.binding_name = $1 AND a.context_id IS NOT NULL
			AND (a.context_id IS DISTINCT FROM w.session_id OR w.state = 'done'
				OR (w.state = 'stopped' AND w.updated_at < now() - $2::float8 * interval '1 second')
				OR (w.state = 'review' AND w.updated_at < now() - $4::float8 * interval '1 second'))
			AND NOT EXISTS (SELECT 1 FROM delivery_attempt o WHERE o.context_id = a.context_id
				AND (o.state IN ('sending', 'ambiguous', 'accepted')
					OR o.finished_at > now() - $3::float8 * interval '1 second'))
			AND NOT EXISTS (SELECT 1 FROM cancellation c JOIN delivery_attempt o ON o.id = c.delivery_attempt_id
				WHERE o.context_id = a.context_id AND c.state = 'pending')
			AND NOT EXISTS (SELECT 1 FROM recovery_hold h
				WHERE h.work_item_id = w.id AND h.state IN ('pending', 'attested'))
			AND NOT EXISTS (SELECT 1 FROM session_deletion d
				WHERE d.context_id = a.context_id AND d.confirmed_at IS NOT NULL)
			AND (a.context_id IS DISTINCT FROM w.session_id OR NOT EXISTS (SELECT 1 FROM run o
				WHERE o.state <> 'closed' AND (o.work_item_id = w.id OR o.issue_id = w.issue_id)))
		ORDER BY a.context_id`, binding, stoppedKeep.Seconds(), quiet.Seconds(), reviewKeep.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FinishedSession
	for rows.Next() {
		var f FinishedSession
		if err := rows.Scan(&f.ContextID, &f.WorkItemID, &f.IssueKey, &f.KagentNamespace, &f.KagentAgent, &f.Reason, &f.Current, &f.RequestedBy, &f.CoolingDown); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// ReleaseSession clears a done, stopped or review work item's session, so a run
// that resumes the work item opens a new one with the issue brief, as after
// a replaced session. It does nothing (false) when the work item no longer
// records contextID or a run, attempt or recovery hold may still use it.
// The caller deletes the session afterwards; a failed delete is retried as a
// session the work item no longer records.
func (s *Store) ReleaseSession(ctx context.Context, q Querier, workID int64, contextID string) (bool, error) {
	res, err := q.ExecContext(ctx, `
		UPDATE work_item w SET session_id = NULL, updated_at = now()
		WHERE w.id = $1 AND w.session_id = $2 AND w.state IN ('done', 'stopped', 'review')
			AND NOT EXISTS (SELECT 1 FROM run o
				WHERE o.state <> 'closed' AND (o.work_item_id = w.id OR o.issue_id = w.issue_id))
			AND NOT EXISTS (SELECT 1 FROM delivery_attempt a
				WHERE a.context_id = $2 AND a.state IN ('sending', 'ambiguous', 'accepted'))
			AND NOT EXISTS (SELECT 1 FROM recovery_hold h
				WHERE h.work_item_id = w.id AND h.state IN ('pending', 'attested'))`, workID, contextID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// RecordSessionDeletion records a DeleteSession call before it is sent, in
// q's transaction, which Writer.Tx fences on the epoch. The session ID keys
// the record; a retry counts another request. caller is the pinned caller
// boundary (kagent.CallerIdentity.Key) whose listing showed the session.
func (s *Store) RecordSessionDeletion(ctx context.Context, q Querier, f FinishedSession, epoch int64, caller string) error {
	_, err := q.ExecContext(ctx, `
		INSERT INTO session_deletion (context_id, work_item_id, reason, writer_epoch, caller_identity)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (context_id) DO UPDATE SET writer_epoch = EXCLUDED.writer_epoch,
			caller_identity = EXCLUDED.caller_identity,
			requests = session_deletion.requests + 1, last_requested_at = now()`,
		f.ContextID, f.WorkItemID, f.Reason, epoch, caller)
	return err
}

// ConfirmSessionDeletion records that kagent no longer has the session: it
// answered NOT_FOUND, or a complete listing by the recording caller no
// longer shows it.
func (s *Store) ConfirmSessionDeletion(ctx context.Context, q Querier, contextID string) error {
	_, err := q.ExecContext(ctx, `
		UPDATE session_deletion SET confirmed_at = now(), refused_since = NULL, retry_at = NULL, retry_delay = NULL WHERE context_id = $1 AND confirmed_at IS NULL`, contextID)
	return err
}

// RecordForceDelete records a DeleteSession call with force before it is
// sent, in q's transaction, which Writer.Tx fences on the epoch: the
// attempt's session holds a turn kagent has not confirmed canceled. It
// clears the session from the work item, so no send goes there again and a
// retry opens a new session. caller is the pinned caller boundary.
func (s *Store) RecordForceDelete(ctx context.Context, q Querier, contextID string, workID, epoch int64, caller string) error {
	if _, err := q.ExecContext(ctx, `
		UPDATE work_item SET session_id = NULL, updated_at = now() WHERE id = $1 AND session_id = $2`,
		workID, contextID); err != nil {
		return err
	}
	_, err := q.ExecContext(ctx, `
		INSERT INTO session_deletion (context_id, work_item_id, reason, writer_epoch, caller_identity, force)
		VALUES ($1, $2, 'stuck', $3, $4, true)
		ON CONFLICT (context_id) DO UPDATE SET writer_epoch = EXCLUDED.writer_epoch,
			caller_identity = EXCLUDED.caller_identity, force = true,
			requests = session_deletion.requests + 1, last_requested_at = now()`,
		contextID, workID, epoch, caller)
	return err
}

// DropSession clears contextID from the work item when it still records
// it, in q's transaction, so the next send opens a new session. The
// finished-session sweep then deletes contextID as replaced once no open
// attempt uses it (HOME-1516).
// It reports whether the work item still recorded contextID.
func (s *Store) DropSession(ctx context.Context, q Querier, workID int64, contextID string) (bool, error) {
	res, err := q.ExecContext(ctx, `
		UPDATE work_item SET session_id = NULL, updated_at = now() WHERE id = $1 AND session_id = $2`,
		workID, contextID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// RecordRevert records a RevertSession call before it is sent, on a session
// whose force delete kagent refused, under the writer epoch in q's
// transaction.
func (s *Store) RecordRevert(ctx context.Context, q Querier, contextID string, epoch int64) error {
	_, err := q.ExecContext(ctx, `
		UPDATE session_deletion SET reverts = reverts + 1, writer_epoch = $2 WHERE context_id = $1 AND force`,
		contextID, epoch)
	return err
}

// ForceDeleting reports whether the connector sent DeleteSession with force
// for the session and kagent has not yet confirmed it gone.
func (s *Store) ForceDeleting(ctx context.Context, contextID string) (bool, error) {
	var ok bool
	err := s.DB.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM session_deletion WHERE context_id = $1 AND force AND confirmed_at IS NULL)`,
		contextID).Scan(&ok)
	return ok, err
}

func (s *Store) RefuseSessionDeletion(ctx context.Context, q Querier, id string) error {
	_, err := q.ExecContext(ctx, `
		UPDATE session_deletion SET refused_since = coalesce(refused_since, now()),
			retry_delay = least(coalesce(2 * retry_delay, interval '10 minutes'), interval '6 hours'),
			retry_at = now() + least(coalesce(2 * retry_delay, interval '10 minutes'), interval '6 hours')
		WHERE context_id = $1`, id)
	return err
}

func (s *Store) ClearSessionRefusal(ctx context.Context, q Querier, id string) error {
	_, err := q.ExecContext(ctx, `UPDATE session_deletion SET refused_since = NULL, retry_at = NULL, retry_delay = NULL
		WHERE context_id = $1 AND refused_since IS NOT NULL`, id)
	return err
}

func (s *Store) LongRefusedSessionDeletes(ctx context.Context) (int, error) {
	var count int
	err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM session_deletion WHERE refused_since < now() - interval '1 hour'`).Scan(&count)
	return count, err
}
