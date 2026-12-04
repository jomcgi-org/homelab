--------------------- MODULE GoSqlAdvisoryLockSelfTest ---------------------
(***************************************************************************)
(* Model-checks the GoSqlAdvisoryLock pack on its own.                     *)
(***************************************************************************)
EXTENDS GoSqlAdvisoryLock

ASSUME Bug \in LockBugs

Spec == LockInit /\ [][LockNext]_lockVars

\* Non-vacuity witness, expected to be VIOLATED: one owner holds the lease
\* while another session sits idle after a full checkout and close.
NoLeaseBesideIdleSession ==
    ~ \E o \in Owners, s \in Sessions, t \in Sessions :
        /\ holdsLease[o]
        /\ connOwner[s] = o
        /\ lockDepth[s] = 1
        /\ t # s
        /\ connState[t] = "idle"
=============================================================================
