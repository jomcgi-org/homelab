----------------------------- MODULE review_session -----------------------------
EXTENDS Naturals, Sequences

CONSTANT Bug
Owners == {"primary", "interdiff"}
VARIABLES tasks, recorded, lookup, swept
vars == <<tasks, recorded, lookup, swept>>

Init ==
    /\ tasks = <<>>
    /\ recorded = <<>>
    /\ lookup = [attempt |-> 0, agent |-> "none"]
    /\ swept = {}

\* Index is the identity of an attempt and its fresh session. The first
\* dispatch abstracts the scope decision. A second dispatch represents retry.
Dispatch ==
    /\ Len(tasks) < 2
    /\ \E a \in (IF Len(tasks) = 0 THEN Owners ELSE {"primary"}) :
        /\ tasks' = Append(tasks, a)
        /\ recorded' = Append(recorded, a)
    /\ lookup' = [attempt |-> 0, agent |-> "none"]
    /\ UNCHANGED swept

\* Replay reads the owner marker on the selected historical task.
Replay(i) ==
    /\ lookup' = [attempt |-> i, agent |->
        IF Bug = "replay_latest" THEN recorded[Len(tasks)] ELSE recorded[i]]
    /\ UNCHANGED <<tasks, recorded, swept>>

\* resumable inspects the prior session on its recorded Agent even when
\* the next dispatch requests a different one. This models that lookup,
\* before the revision and other reuse guards.
Inspect(i, requested) ==
    /\ lookup' = [attempt |-> i, agent |->
        IF Bug = "inspect_requested" THEN requested ELSE recorded[i]]
    /\ UNCHANGED <<tasks, recorded, swept>>

\* One complete sweep, abstracting time and deletion eligibility. Each
\* Agent lists its own sessions. swept records those visited by this pass.
Sweep ==
    /\ LET agents == IF Bug = "primary_only" THEN {"primary"} ELSE Owners
       IN swept' = {i \in DOMAIN tasks : tasks[i] \in agents}
    /\ lookup' = [attempt |-> Len(tasks), agent |-> "sweep"]
    /\ UNCHANGED <<tasks, recorded>>

\* A lookup can return a report only on the owning Agent. A sweep of a
\* closed PR can delete the eligible sessions it discovered.
Recover ==
    /\ lookup.attempt \in DOMAIN tasks
    /\ lookup.agent = tasks[lookup.attempt]
    /\ lookup' = [attempt |-> lookup.attempt, agent |-> "recovered"]
    /\ UNCHANGED <<tasks, recorded, swept>>

DeleteClosed ==
    /\ lookup.agent = "sweep"
    /\ swept # {}
    /\ \E i \in swept : swept' = swept \ {i}
    /\ lookup' = [attempt |-> 0, agent |-> "none"]
    /\ UNCHANGED <<tasks, recorded>>

Next == Recover \/ DeleteClosed \/ Dispatch \/ Sweep \/ \E i \in DOMAIN tasks :
    Replay(i) \/ \E a \in Owners : Inspect(i, a)
Spec == Init /\ [][Next]_vars

LookupOwner == lookup.agent \in {"none", "sweep", "recovered"} \/ lookup.agent = tasks[lookup.attempt]
SweepCoverage == lookup.agent # "sweep" \/ (1..lookup.attempt) \subseteq swept
NoMixedLookup == ~(tasks = <<"interdiff", "primary">> /\ lookup.attempt = 1 /\ lookup.agent = "interdiff")
=============================================================================
