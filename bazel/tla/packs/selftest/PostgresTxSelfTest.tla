------------------------- MODULE PostgresTxSelfTest -------------------------
(***************************************************************************)
(* Model-checks the PostgresTx pack on its own.                            *)
(***************************************************************************)
EXTENDS PostgresTx

ASSUME Bug \in TxBugs

Spec == TxInit /\ [][TxNext]_txVars

\* Non-vacuity witness, expected to be VIOLATED: the relay sent an op
\* twice, the receiver applied it once and the journal row is delivered.
NoDeduplicatedRetry ==
    ~ \E op \in Ops :
        /\ sends[op] = 2
        /\ effects[op] = 1
        /\ journal[op] = "delivered"
        /\ \A m \in wire : m.op # op
=============================================================================
