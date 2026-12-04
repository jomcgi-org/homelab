----------------------- MODULE SubstratePoolSelfTest -----------------------
(***************************************************************************)
(* Model-checks the SubstratePool pack on its own.                         *)
(***************************************************************************)
EXTENDS SubstratePool

ASSUME Bug \in PoolBugs

Spec == PoolInit /\ [][PoolNext]_poolVars

\* Non-vacuity witness, expected to be VIOLATED: the controller pruned a
\* child that is gone and created its replacement.
NoGoneChildPruned ==
    ~ \E c \in used, d \in exists :
        /\ c \notin exists
        /\ c \notin tracked
        /\ d \in tracked
=============================================================================
