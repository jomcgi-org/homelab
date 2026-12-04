package reaper

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"time"
)

// leaseKey serializes reapers across processes ("reap").
const leaseKey = 0x72656170

// ErrNotLeader means this process no longer holds the reaper lease.
var ErrNotLeader = errors.New("reaper: lease lost")

// Lease is the reaper's single-writer lock. It lives on one PostgreSQL
// session, so a lost connection loses the lease, and each acquisition
// raises the epoch that deletion journal rows carry.
type Lease struct {
	conn  *sql.Conn
	Epoch int64
}

// TryLease takes the reaper lease without waiting. It returns nil when
// another reaper holds it.
func TryLease(ctx context.Context, db *sql.DB) (*Lease, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	var ok bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, leaseKey).Scan(&ok); err != nil {
		// The answer is lost, so the session can hold the lock.
		discard(conn)
		return nil, err
	}
	if !ok {
		// Another session holds the lock. This one holds nothing.
		conn.Close()
		return nil, nil
	}
	var epoch int64
	if err := conn.QueryRowContext(ctx, `INSERT INTO reaper_writer (id, epoch) VALUES (1, 1)
		ON CONFLICT (id) DO UPDATE SET epoch = reaper_writer.epoch + 1, acquired_at = now()
		RETURNING epoch`).Scan(&epoch); err != nil {
		release(conn)
		return nil, err
	}
	return &Lease{conn: conn, Epoch: epoch}, nil
}

// check reads the epoch on the session that acquired the advisory lock.
func (l *Lease) check(ctx context.Context) error {
	if l == nil || l.conn == nil {
		return ErrNotLeader
	}
	var epoch int64
	if err := l.conn.QueryRowContext(ctx, `SELECT epoch FROM reaper_writer WHERE id = 1`).Scan(&epoch); err != nil {
		return fmt.Errorf("%w: %w", ErrNotLeader, err)
	}
	if epoch != l.Epoch {
		return ErrNotLeader
	}
	return nil
}

// Close releases the lease.
func (l *Lease) Close() error {
	if l == nil || l.conn == nil {
		return nil
	}
	return release(l.conn)
}

// releaseTimeout bounds the unlock statement.
const releaseTimeout = 5 * time.Second

// invariant: HOME-1457-2

// release unlocks the lease and returns the session to the pool. A session
// advisory lock belongs to the PostgreSQL session: conn.Close alone puts the
// session back in the idle pool with the lock, and no reaper can take the
// lease (specs/reaper_lease.tla). The unlock does not use the scan's context,
// because that context can be cancelled when the lease closes. If the unlock
// does not confirm, the pool drops the session.
func release(conn *sql.Conn) error {
	ctx, cancel := context.WithTimeout(context.Background(), releaseTimeout)
	defer cancel()
	var unlocked bool
	err := conn.QueryRowContext(ctx, `SELECT pg_advisory_unlock($1)`, leaseKey).Scan(&unlocked)
	if errors.Is(err, sql.ErrConnDone) {
		return err // closed before: the lease was released then
	}
	if err != nil || !unlocked {
		return discard(conn)
	}
	return conn.Close()
}

// discard makes the pool close the session, so PostgreSQL releases every
// lock that the session holds.
func discard(conn *sql.Conn) error {
	err := conn.Raw(func(any) error { return driver.ErrBadConn })
	conn.Close() //nolint:errcheck // the connection is done after Raw
	if errors.Is(err, driver.ErrBadConn) {
		return nil
	}
	return err
}

// begin journals a deletion under its stable operation ID while the lease's
// epoch is current. It reports false when the operation already ran or is
// running.
func (l *Lease) begin(ctx context.Context, op string, p placement, actorVersion int64) (bool, error) {
	if l == nil || l.conn == nil {
		return false, ErrNotLeader
	}
	tx, err := l.conn.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("%w: %v", ErrNotLeader, err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	var epoch int64
	if err := tx.QueryRowContext(ctx, `SELECT epoch FROM reaper_writer WHERE id = 1 FOR UPDATE`).Scan(&epoch); err != nil {
		return false, fmt.Errorf("%w: %v", ErrNotLeader, err)
	}
	if epoch != l.Epoch {
		return false, ErrNotLeader
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO worker_deletion
		(operation_id, writer_epoch, namespace, pod, uid, actor_version)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (operation_id) DO UPDATE SET writer_epoch = excluded.writer_epoch,
			attempted_at = now(), outcome = NULL, finished_at = NULL
		-- Retry a failed call, one a reaper that lost its lease left open, or
		-- one whose outcome was never saved (a scan deadline).
		WHERE worker_deletion.outcome LIKE 'error:%'
			OR (worker_deletion.finished_at IS NULL AND (worker_deletion.writer_epoch < excluded.writer_epoch
				OR worker_deletion.attempted_at < now() - interval '2 minutes'))`,
		op, l.Epoch, p.namespace, p.pod, p.uid, actorVersion)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, tx.Commit()
}

// finish records a journaled deletion's outcome. It does not use the scan's
// context, so a scan deadline after the call cannot strand the row.
func (l *Lease) finish(op, outcome string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := l.conn.ExecContext(ctx, `UPDATE worker_deletion SET outcome = $2, finished_at = now()
		WHERE operation_id = $1 AND finished_at IS NULL`, op, outcome)
	return err
}
