---------------------------- MODULE reaper_lease ----------------------------
(***************************************************************************)
(* The worker reaper's lease (../lease.go).                                *)
(*                                                                         *)
(* A reaper takes a PostgreSQL session advisory lock on one pooled         *)
(* connection, then raises the epoch in reaper_writer. The lock belongs to *)
(* the session. A Close of the connection alone returns the session to the *)
(* idle pool with the lock: the process holds the lease on a connection    *)
(* that no code uses, and no reaper can take it.                           *)
(*                                                                         *)
(* The pack GoSqlAdvisoryLock models the pool, the sessions and the lock.  *)
(* This module adds the epoch and the paths of TryLease. README.md lists   *)
(* the assumptions.                                                        *)
(***************************************************************************)
EXTENDS GoSqlAdvisoryLock

CONSTANT MaxEpoch   \* bound on lease acquisitions

ASSUME Bug \in LockBugs

VARIABLES
    epoch,      \* the epoch row of reaper_writer
    leaseEpoch, \* leaseEpoch[o]: the epoch in owner o's Lease, 0 with no Lease
    tried       \* tried[o]: owner o ran its try-lock on the connection it holds

epochVars == <<epoch, leaseEpoch, tried>>
vars == <<lockVars, epochVars>>

TypeOK ==
    /\ LockTypeOK
    /\ epoch \in 0 .. MaxEpoch
    /\ leaseEpoch \in [Owners -> 0 .. MaxEpoch]
    /\ tried \in [Owners -> BOOLEAN]

Init ==
    /\ LockInit
    /\ epoch = 0
    /\ leaseEpoch = [o \in Owners |-> 0]
    /\ tried = [o \in Owners |-> FALSE]

\* TryLease runs one try-lock on each connection it takes.
TryOnce(o) ==
    /\ ~tried[o]
    /\ tried' = [tried EXCEPT ![o] = TRUE]

\* The owner has no Lease and no connection after this step.
Returned(o) ==
    /\ leaseEpoch' = [leaseEpoch EXCEPT ![o] = 0]
    /\ tried' = [tried EXCEPT ![o] = FALSE]

\* TryLease takes a connection from the pool.
Checkout(o, s) ==
    /\ LockCheckout(o, s)
    /\ UNCHANGED epochVars

\* TryLease: PostgreSQL grants the lock and the epoch write commits. The
\* owner gets a Lease with the new epoch.
Acquire(o, s) ==
    /\ epoch < MaxEpoch
    /\ TryOnce(o)
    /\ LockTry(o, s)
    /\ epoch' = epoch + 1
    /\ leaseEpoch' = [leaseEpoch EXCEPT ![o] = epoch + 1]

\* TryLease: PostgreSQL grants the lock and the epoch write fails. The
\* owner gets no Lease, and its session holds the lock until a release
\* step. The pack's holdsLease is true from the grant to the release.
AcquireFails(o, s) ==
    /\ TryOnce(o)
    /\ LockTry(o, s)
    /\ UNCHANGED <<epoch, leaseEpoch>>

\* The release path: pg_advisory_unlock confirms.
Unlock(o, s) ==
    /\ LockUnlock(o, s)
    /\ leaseEpoch' = [leaseEpoch EXCEPT ![o] = 0]
    /\ UNCHANGED <<epoch, tried>>

\* The connection returns to the pool. The correct protocol does this only
\* for a session with no lock: after Unlock, or when another session holds
\* the lock. Bug bare_close does it on every path.
Close(o, s) ==
    /\ LockClose(o, s)
    /\ Returned(o)
    /\ UNCHANGED epoch

\* The release path when the unlock does not confirm, or the answer of the
\* try-lock is lost: the pool drops the session.
Discard(o, s) ==
    /\ LockDiscard(o, s)
    /\ Returned(o)
    /\ UNCHANGED epoch

Next ==
    \E o \in Owners, s \in Sessions :
        \/ Checkout(o, s)
        \/ Acquire(o, s)
        \/ AcquireFails(o, s)
        \/ Unlock(o, s)
        \/ Close(o, s)
        \/ Discard(o, s)

Spec == Init /\ [][Next]_vars

-----------------------------------------------------------------------------
(* Invariants. The pack defines IdleConnHoldsNoLock, LockHeldByLeaseHolder, *)
(* LeaseAcquirableWhenUnowned, LockDepthAtMostOne and OneLeaseHolder.       *)

\* The owner whose Lease carries the current epoch holds the lock.
CurrentEpochHoldsLock ==
    \A o \in Owners :
        (leaseEpoch[o] # 0 /\ leaseEpoch[o] = epoch) =>
            \E s \in Sessions : connOwner[s] = o /\ lockDepth[s] > 0

\* Non-vacuity witness, expected to be VIOLATED: after a full release, a
\* second owner takes the lease on another session while the first session
\* sits in the idle pool.
NoLeaseAfterRelease ==
    ~ \E o \in Owners, s \in Sessions, t \in Sessions :
        /\ leaseEpoch[o] = 2
        /\ connOwner[s] = o
        /\ lockDepth[s] = 1
        /\ t # s
        /\ connState[t] = "idle"

\* No human gate is modeled. A free session can serve an unconnected owner.
ReaperCanCheckout ==
    \A o \in Owners, s \in Sessions :
        ((\A t \in Sessions : connOwner[t] # o) /\ connState[s] \in {"closed", "idle"}) =>
            ENABLED Checkout(o, s)

ReaperCanRelease ==
    \A o \in Owners, s \in Sessions : connOwner[s] = o =>
        ENABLED (Close(o, s) \/ Unlock(o, s) \/ Discard(o, s))

=============================================================================
