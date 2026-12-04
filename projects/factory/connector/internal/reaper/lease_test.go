package reaper

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
)

// Replay of the reaper lease model (specs/reaper_lease.tla) against the real
// lease code and a real PostgreSQL (the pgtest seam).
//
// An owner of the model is one reaper process: one *sql.DB pool. Each step is
// one or more model actions. After every step the harness checks the model's
// invariants in PostgreSQL, from a connection that no owner uses:
//
//   - LeaseAcquirableWhenUnowned: when no owner holds a Lease, no session
//     holds the advisory lock.
//   - OneLeaseHolder: at most one owner holds a Lease.
//
// The first trace is the counterexample that TLC prints for
// reaper_lease_bug_bare_close_unacquirable.cfg. To replay a new
// counterexample, translate each TLC action into the step of the same name.
type leaseReplay struct {
	t      *testing.T
	owners map[string]*sql.DB
	leases map[string]*Lease
	admin  *sql.DB // superuser: reads pg_locks and breaks statements
}

type leaseStep struct {
	action string // TLA+ action names, for failure messages
	do     func(r *leaseReplay)
}

func newLeaseReplay(t *testing.T) *leaseReplay {
	t.Helper()
	dsn := pgtest.NewDB(t)
	open := func(dsn string) *sql.DB {
		db, err := sql.Open("postgres", dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	r := &leaseReplay{t: t, owners: map[string]*sql.DB{}, leases: map[string]*Lease{}}
	for _, o := range []string{"o1", "o2"} {
		r.owners[o] = open(dsn)
		// Two sessions: the pool can hand a second lease attempt a new one.
		r.owners[o].SetMaxOpenConns(2)
	}
	r.admin = open(strings.Replace(dsn, "user=factory_connector", "user=test", 1))
	return r
}

func (r *leaseReplay) exec(query string) {
	r.t.Helper()
	if _, err := r.admin.Exec(query); err != nil {
		r.t.Fatalf("%s: %v", query, err)
	}
}

// lockHolders counts the sessions that hold the lease's advisory lock.
func (r *leaseReplay) lockHolders() int {
	r.t.Helper()
	var n int
	if err := r.admin.QueryRow(`SELECT count(*) FROM pg_locks
		WHERE locktype = 'advisory' AND classid = 0 AND objid::bigint = $1 AND granted
			AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`, leaseKey).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

// acquire is Checkout, then Acquire: TryLease returns a Lease.
func acquire(o string) leaseStep {
	return leaseStep{"Checkout, Acquire(" + o + ")", func(r *leaseReplay) {
		r.t.Helper()
		lease, err := TryLease(context.Background(), r.owners[o])
		if err != nil || lease == nil {
			r.t.Fatalf("%s did not get the lease: lease=%v err=%v, %d session(s) hold the lock", o, lease, err, r.lockHolders())
		}
		r.leases[o] = lease
	}}
}

// standby is Checkout, then Close: another session holds the lock.
func standby(o string) leaseStep {
	return leaseStep{"Checkout, Close(" + o + ")", func(r *leaseReplay) {
		r.t.Helper()
		if lease, err := TryLease(context.Background(), r.owners[o]); err != nil || lease != nil {
			r.t.Fatalf("%s took a lease that another owner holds: lease=%v err=%v", o, lease, err)
		}
	}}
}

// acquireFails is Checkout, AcquireFails, then the release path: the lock is
// granted and the epoch write fails.
func acquireFails(o string) leaseStep {
	return leaseStep{"Checkout, AcquireFails, Unlock, Close(" + o + ")", func(r *leaseReplay) {
		r.t.Helper()
		r.exec(`ALTER TABLE reaper_writer RENAME TO reaper_writer_gone`)
		lease, err := TryLease(context.Background(), r.owners[o])
		r.exec(`ALTER TABLE reaper_writer_gone RENAME TO reaper_writer`)
		if err == nil || lease != nil {
			r.t.Fatalf("TryLease with no epoch table: lease=%v err=%v", lease, err)
		}
	}}
}

// closeLease is the release path of Lease.Close: Unlock then Close, or
// Discard when the unlock fails.
func closeLease(o string) leaseStep {
	return leaseStep{"Unlock, Close(" + o + ")", func(r *leaseReplay) {
		r.leases[o].Close()
		delete(r.leases, o)
	}}
}

// The next unlock fails: the role loses the right to call it.
var breakUnlock = leaseStep{"UnlockFails", func(r *leaseReplay) {
	r.exec(`REVOKE EXECUTE ON FUNCTION pg_advisory_unlock(bigint) FROM PUBLIC`)
}}

func (r *leaseReplay) check(step int, action string) {
	r.t.Helper()
	if len(r.leases) > 1 {
		r.t.Fatalf("step %d (%s): OneLeaseHolder: %d owners hold a Lease", step, action, len(r.leases))
	}
	if len(r.leases) != 0 {
		return
	}
	// PostgreSQL ends a discarded session a moment after the socket closes.
	deadline := time.Now().Add(5 * time.Second)
	for r.lockHolders() != 0 {
		if time.Now().After(deadline) {
			r.t.Fatalf("step %d (%s): LeaseAcquirableWhenUnowned: no owner holds a Lease and %d session(s) hold the advisory lock",
				step, action, r.lockHolders())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestReaperLeaseModelReplay(t *testing.T) {
	for name, trace := range map[string][]leaseStep{
		// TLC: Checkout(o1), Acquire(o1), Close(o1). Before HOME-1457 the
		// Close left the lock on an idle pooled session.
		"close releases the lock": {acquire("o1"), closeLease("o1"), acquire("o2"), standby("o1"), closeLease("o2"), acquire("o1")},
		// The same hazard on the error path of TryLease.
		"failed epoch write releases the lock": {acquireFails("o1"), acquire("o2"), closeLease("o2")},
		// Negative control for Discard: the unlock fails, so the session
		// must leave the pool.
		"failed unlock discards the session": {breakUnlock, acquire("o1"), closeLease("o1"), acquire("o2")},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLeaseReplay(t)
			for i, s := range trace {
				s.do(r)
				r.check(i+1, s.action)
			}
		})
	}
}

// One process, one pool of two sessions: a Close must let the next TryLease
// win on either session, and a held lease must refuse a second one. Before
// HOME-1457 the second TryLease stacked the lock on the pooled session.
func TestLeaseIsHeldOnceInOnePool(t *testing.T) {
	r := newLeaseReplay(t)
	db, ctx := r.owners["o1"], context.Background()
	first, err := TryLease(ctx, db)
	if err != nil || first == nil {
		t.Fatalf("first lease=%v err=%v", first, err)
	}
	first.Close()
	second, err := TryLease(ctx, db)
	if err != nil || second == nil {
		t.Fatalf("lease after Close: lease=%v err=%v", second, err)
	}
	if third, err := TryLease(ctx, db); err != nil || third != nil {
		t.Fatalf("a second lease in the same pool: lease=%v err=%v", third, err)
	}
	if second.Epoch != first.Epoch+1 {
		t.Fatalf("epochs %d then %d, want one step", first.Epoch, second.Epoch)
	}
	// One Close ends the lease: the lock was not stacked.
	second.Close()
	r.check(1, "Unlock, Close")
	if err := second.Close(); !errors.Is(err, sql.ErrConnDone) {
		t.Fatalf("second Close of one lease: %v", err)
	}
}

// The discard path, with no model: after an unlock that fails, and after a
// try-lock whose answer is lost, the pool holds no open session.
func TestLeaseDiscardsASessionInAnUnknownLockState(t *testing.T) {
	ctx := context.Background()
	t.Run("unlock fails", func(t *testing.T) {
		r := newLeaseReplay(t)
		db := r.owners["o1"]
		lease, err := TryLease(ctx, db)
		if err != nil || lease == nil {
			t.Fatalf("lease=%v err=%v", lease, err)
		}
		var pid int
		if err := lease.conn.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		breakUnlock.do(r)
		lease.Close()
		if n := db.Stats().OpenConnections; n != 0 {
			t.Fatalf("%d open connection(s) after a failed unlock, want 0: the session went back to the pool", n)
		}
		r.check(1, "Discard")
		var alive int
		if err := r.admin.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE pid = $1`, pid).Scan(&alive); err != nil || alive != 0 {
			t.Fatalf("backend %d still runs (count %d, err %v)", pid, alive, err)
		}
	})
	t.Run("try-lock answer is lost", func(t *testing.T) {
		r := newLeaseReplay(t)
		db := r.owners["o1"]
		r.exec(`REVOKE EXECUTE ON FUNCTION pg_try_advisory_lock(bigint) FROM PUBLIC`)
		if lease, err := TryLease(ctx, db); err == nil || lease != nil {
			t.Fatalf("lease=%v err=%v", lease, err)
		}
		if n := db.Stats().OpenConnections; n != 0 {
			t.Fatalf("%d open connection(s) after a failed try-lock, want 0", n)
		}
	})
}
