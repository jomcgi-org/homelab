------------------------- MODULE GoSqlAdvisoryLock -------------------------
(***************************************************************************)
(* Pack: a PostgreSQL session advisory lock taken through a Go *sql.DB     *)
(* pool.                                                                   *)
(*                                                                         *)
(* A pooled connection is a PostgreSQL session. A session advisory lock    *)
(* belongs to the session, not to the Go caller. Close on a *sql.Conn      *)
(* returns the session to the idle pool and keeps the lock, unless the     *)
(* caller unlocked it first or discarded the session (driver.ErrBadConn    *)
(* from conn.Raw). pg_try_advisory_lock stacks: a second call on the       *)
(* session that holds the lock succeeds, and each call needs its own       *)
(* unlock.                                                                 *)
(*                                                                         *)
(* README.md lists the assumptions and the code patterns that call for     *)
(* this pack. selftest/GoSqlAdvisoryLockSelfTest.tla model-checks it.      *)
(***************************************************************************)
\* preflight-markers: sql.conn, advisory_lock, lease
EXTENDS Naturals, FiniteSets

CONSTANTS
    Sessions,   \* PostgreSQL sessions the pool can hold (model values)
    Owners,     \* goroutines or processes that want the lease
    NoOwner,    \* model value: the session is not checked out
    MaxDepth,   \* bound on stacked acquisitions of the lock on one session
    Bug         \* "none" or one value of LockBugs

LockBugs == {"none", "skip_checkout", "skip_release", "bare_close"}

VARIABLES
    connState,  \* connState[s]: "closed" (no session), "idle" (in the pool) or "out"
    connOwner,  \* connOwner[s]: the owner that checked s out, or NoOwner
    lockDepth,  \* lockDepth[s]: times session s holds the advisory lock
    holdsLease  \* holdsLease[o]: owner o acts as the lease holder

lockVars == <<connState, connOwner, lockDepth, holdsLease>>

LockTypeOK ==
    /\ connState \in [Sessions -> {"closed", "idle", "out"}]
    /\ connOwner \in [Sessions -> Owners \cup {NoOwner}]
    /\ lockDepth \in [Sessions -> 0 .. MaxDepth]
    /\ holdsLease \in [Owners -> BOOLEAN]

LockInit ==
    /\ connState = [s \in Sessions |-> "closed"]
    /\ connOwner = [s \in Sessions |-> NoOwner]
    /\ lockDepth = [s \in Sessions |-> 0]
    /\ holdsLease = [o \in Owners |-> FALSE]

\* db.Conn(ctx): the pool hands out an idle session, or dials a new one.
\* An owner holds one connection at a time.
LockCheckout(o, s) ==
    /\ Bug # "skip_checkout" \/ connState[s] = "closed"
    /\ \A t \in Sessions : connOwner[t] # o
    /\ connState[s] \in {"closed", "idle"}
    /\ connState' = [connState EXCEPT ![s] = "out"]
    /\ connOwner' = [connOwner EXCEPT ![s] = o]
    /\ UNCHANGED <<lockDepth, holdsLease>>

\* pg_try_advisory_lock returns true: no other session holds the lock. The
\* call also succeeds on the session that holds it already, and stacks.
LockTry(o, s) ==
    /\ connOwner[s] = o
    /\ ~holdsLease[o]
    /\ \A t \in Sessions : t # s => lockDepth[t] = 0
    /\ lockDepth[s] < MaxDepth
    /\ lockDepth' = [lockDepth EXCEPT ![s] = @ + 1]
    /\ holdsLease' = [holdsLease EXCEPT ![o] = TRUE]
    /\ UNCHANGED <<connState, connOwner>>

\* pg_advisory_unlock returns true: one acquisition ends.
LockUnlock(o, s) ==
    /\ Bug # "skip_release"
    /\ connOwner[s] = o
    /\ holdsLease[o]
    /\ lockDepth' = [lockDepth EXCEPT ![s] = @ - 1]
    /\ holdsLease' = [holdsLease EXCEPT ![o] = FALSE]
    /\ UNCHANGED <<connState, connOwner>>

\* conn.Close(): the session returns to the idle pool with its locks. The
\* correct protocol closes only a session that holds no lock. Bug
\* bare_close closes on every path, also after a failed or skipped unlock.
LockClose(o, s) ==
    /\ Bug # "skip_release"
    /\ connOwner[s] = o
    /\ Bug = "bare_close" \/ lockDepth[s] = 0
    /\ connState' = [connState EXCEPT ![s] = "idle"]
    /\ connOwner' = [connOwner EXCEPT ![s] = NoOwner]
    /\ holdsLease' = [holdsLease EXCEPT ![o] = FALSE]
    /\ UNCHANGED lockDepth

\* conn.Raw returns driver.ErrBadConn, then Close: the pool drops the
\* session, PostgreSQL ends it and releases every lock it holds.
LockDiscard(o, s) ==
    /\ Bug # "skip_release"
    /\ connOwner[s] = o
    /\ connState' = [connState EXCEPT ![s] = "closed"]
    /\ connOwner' = [connOwner EXCEPT ![s] = NoOwner]
    /\ lockDepth' = [lockDepth EXCEPT ![s] = 0]
    /\ holdsLease' = [holdsLease EXCEPT ![o] = FALSE]

LockNext ==
    \E o \in Owners, s \in Sessions :
        \/ LockCheckout(o, s)
        \/ LockTry(o, s)
        \/ LockUnlock(o, s)
        \/ LockClose(o, s)
        \/ LockDiscard(o, s)

-----------------------------------------------------------------------------
(* Invariants *)

\* A session in the idle pool holds no advisory lock.
IdleConnHoldsNoLock ==
    \A s \in Sessions : connState[s] = "idle" => lockDepth[s] = 0

\* The session that holds the lock is checked out by the lease holder.
LockHeldByLeaseHolder ==
    \A s \in Sessions : lockDepth[s] > 0 =>
        /\ connOwner[s] # NoOwner
        /\ holdsLease[connOwner[s]]

\* Safety form of "the lease is eventually acquirable": when no owner acts
\* as the lease holder, no session holds the lock, so the next try-lock on
\* any session succeeds. In a violating state every try-lock from another
\* session fails, and no owner is going to unlock.
LeaseAcquirableWhenUnowned ==
    (\A o \in Owners : ~holdsLease[o]) => \A s \in Sessions : lockDepth[s] = 0

\* One unlock releases the lease: no session stacks the lock.
LockDepthAtMostOne == \A s \in Sessions : lockDepth[s] <= 1

\* PostgreSQL grants the lock to one session, so one owner holds the lease.
OneLeaseHolder == Cardinality({o \in Owners : holdsLease[o]}) <= 1

\* No human gate is modeled. A free session can serve an unconnected owner.
LockCanCheckout ==
    \A o \in Owners, s \in Sessions :
        ((\A t \in Sessions : connOwner[t] # o) /\ connState[s] \in {"closed", "idle"}) =>
            ENABLED LockCheckout(o, s)

LockCanRelease ==
    \A o \in Owners, s \in Sessions : connOwner[s] = o =>
        ENABLED (LockClose(o, s) \/ LockUnlock(o, s) \/ LockDiscard(o, s))

=============================================================================
