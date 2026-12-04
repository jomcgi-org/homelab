--------------------------- MODULE jobs_tautological ---------------------------
(***************************************************************************)
(* Lint fixture, must FAIL with TLA101: only the invariant reads the bug   *)
(* toggle. The protocol is the same with and without the bug.              *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS Workers, Bug

Bugs == {"none", "double_claim"}

VARIABLES owner, runs, verdict

vars == <<owner, runs, verdict>>

Init == owner = {} /\ runs = 0 /\ verdict = "open"

Claim(w) ==
    /\ owner = {}
    /\ owner' = owner \cup {w}
    /\ UNCHANGED <<runs, verdict>>

Run(w) ==
    /\ w \in owner
    /\ runs < 2
    /\ runs' = runs + 1
    /\ UNCHANGED <<owner, verdict>>

Finish ==
    /\ runs = 2
    /\ verdict = "open"
    /\ verdict' = "done"
    /\ UNCHANGED <<owner, runs>>

Next == (\E w \in Workers : Claim(w) \/ Run(w)) \/ Finish

Spec == Init /\ [][Next]_vars

OneOwner == Bug # "double_claim" /\ Cardinality(owner) <= 1

NeverDone == verdict # "done"
=============================================================================
