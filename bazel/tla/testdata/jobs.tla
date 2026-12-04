-------------------------------- MODULE jobs --------------------------------
(***************************************************************************)
(* Lint fixture: workers claim one job, run it twice and finish it. The    *)
(* bug toggle changes the Claim action, so the linter accepts it.          *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS Workers, Bug

Bugs == {"none", "double_claim"}

VARIABLES owner, runs, verdict

vars == <<owner, runs, verdict>>

Init == owner = {} /\ runs = 0 /\ verdict = "open"

\* claimJob() takes the job when no worker owns it (T1: `wait_for`).
Claim(w) ==
    /\ Bug = "double_claim" \/ owner = {}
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

OneOwner == Cardinality(owner) <= 1

\* Non-vacuity witness, expected to be VIOLATED.
NeverDone == verdict # "done"
=============================================================================
