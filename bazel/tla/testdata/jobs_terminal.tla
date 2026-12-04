----------------------------- MODULE jobs_terminal -----------------------------
(***************************************************************************)
(* Lint fixture, must FAIL with TLA102: the bug toggle changes only the    *)
(* verdict that Finish records. No other action reads the verdict.         *)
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
    /\ verdict' = IF Bug = "double_claim" THEN "two_owners" ELSE "done"
    /\ UNCHANGED <<owner, runs>>

Next == (\E w \in Workers : Claim(w) \/ Run(w)) \/ Finish

Spec == Init /\ [][Next]_vars

OneOwner == verdict # "two_owners"

NeverDone == verdict # "done"
=============================================================================
