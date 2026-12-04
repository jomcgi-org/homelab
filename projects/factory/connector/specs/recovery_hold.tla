---------------------------- MODULE recovery_hold ----------------------------
(* Automatic fencing attestation of recovery holds (HOME-1557).

   The connector holds an attempt when it cannot tell whether an execution
   still runs: an accepted task is missing, a send outcome is unknown, or
   the session's lifecycle changed under a turn. Until 2026-12-04 only an
   operator released a hold, with `connector recovery confirm-fenced`, and
   eleven holds waited for a person that day. The operator read the same
   evidence each time. The connector now reads it itself (auto_attest.go):

     deleted  kagent answers NOT_FOUND or DELETED for the session. kagent
              refuses even a forced delete while a quiescence claim holds.
     idle     lifecycle holds only: the session is READY or SUSPENDED, every
              task reads terminal, and a fresh claim read shows no claim.

   A missing task can run unseen, so for a missing-task hold an idle-looking
   session proves nothing: only deletion does.

   Safety (NoUnfencedRelease): a released hold has no execution that runs,
   runs unseen or holds a claim. Liveness is bounded progress, as in
   session_slots.tla, so that everystate can check it: each connector pass
   on a fenced hold that releases nothing adds one to stall[h], and
   FencedResolves bounds it by Tries. Past Tries the connector gives up and
   FactoryRecoveryHoldUnattested pages a person (surfaced).

   Abstractions. One connector pass is one step. The dispatch window is one
   flag per hold: until it elapses, kagent may still start a sent message on
   an idle session. The hold fences sends, so after it nothing starts. *)
EXTENDS Naturals, FiniteSets, TLC

CONSTANTS
    Holds,       \* recovery holds
    NExec,       \* executions (attempt sessions) per hold
    Tries,       \* auto-attest checks per hold before it gives up
    Bug          \* "none" or one value of Bugs

Bugs == {"no_auto_attest", "attest_without_claim", "attest_missing_task"}

ASSUME NExec \in 1..2 /\ Tries \in 1..3 /\ Bug \in Bugs \cup {"none"}

Execs == Holds \X (1..NExec)
E(h) == {e \in Execs : e[1] = h}

\* Execution states.
\*   running  a visible task runs
\*   hidden   an accepted task runs but no listing shows it (missing task)
\*   claimed  the turn ended and a suspend holds the quiescence claim
\*   idle     no task runs and no claim holds
\*   deleted  kagent deleted the session
EStates == {"running", "hidden", "claimed", "idle", "deleted"}

VARIABLES
    kind,      \* per hold: "lifecycle" or "missing"
    es,        \* per execution: its state
    elapsed,   \* per hold: the dispatch window has passed
    state,     \* per hold: pending, released, surfaced
    tries,     \* per hold: unproven checks so far
    stall,     \* per hold: passes on a fenced hold that released nothing (capped)
    released   \* history: some hold was released

vars == <<kind, es, elapsed, state, tries, stall, released>>

Init ==
    /\ kind \in [Holds -> {"lifecycle", "missing"}]
    \* A missing-task hold's own task may run unseen; others start visible.
    /\ es \in [Execs -> EStates]
    /\ \A e \in Execs : es[e] = "hidden" => kind[e[1]] = "missing"
    /\ elapsed = [h \in Holds |-> FALSE]
    /\ state = [h \in Holds |-> "pending"]
    /\ tries = [h \in Holds |-> 0]
    /\ stall = [h \in Holds |-> 0]
    /\ released = FALSE

\* Every execution of the hold has stopped and cannot start again.
Fenced(h) == elapsed[h] /\ \A e \in E(h) : es[e] \in {"idle", "deleted"}

-----------------------------------------------------------------------------
(* kagent (environment) *)

\* A turn ends. Its suspend may hold the quiescence claim for a while.
Finish(e) ==
    /\ es[e] \in {"running", "hidden"}
    /\ \E next \in {"idle", "claimed"} : es' = [es EXCEPT ![e] = next]
    /\ UNCHANGED <<kind, elapsed, state, tries, stall, released>>

\* The suspend settles, or the runbook healer reverts a crashed one.
Settle(e) ==
    /\ es[e] = "claimed"
    /\ es' = [es EXCEPT ![e] = "idle"]
    /\ UNCHANGED <<kind, elapsed, state, tries, stall, released>>

\* The sweep, idle expiry or an operator deletes an idle session.
Delete(e) ==
    /\ es[e] = "idle"
    /\ es' = [es EXCEPT ![e] = "deleted"]
    /\ UNCHANGED <<kind, elapsed, state, tries, stall, released>>

\* Within the dispatch window kagent may still start a sent message.
LateStart(e) ==
    /\ ~elapsed[e[1]] /\ es[e] = "idle"
    /\ es' = [es EXCEPT ![e] = "running"]
    /\ UNCHANGED <<kind, elapsed, state, tries, stall, released>>

Elapse(h) ==
    /\ ~elapsed[h]
    /\ elapsed' = [elapsed EXCEPT ![h] = TRUE]
    /\ UNCHANGED <<kind, es, state, tries, stall, released>>

-----------------------------------------------------------------------------
(* Connector *)

\* What one check proves about one execution. A claim read can be stale;
\* then an idle session proves nothing. Broken protocol
\* attest_without_claim skips the claim read; attest_missing_task accepts
\* an idle-looking session for a missing-task hold.
Proves(e, fresh) ==
    LET h == e[1] IN
    \/ es[e] = "deleted"
    \/ /\ kind[h] = "lifecycle" \/ Bug = "attest_missing_task"
       /\ fresh \/ Bug = "attest_without_claim"
       /\ \/ es[e] = "idle"
          \/ es[e] = "hidden"  /\ Bug = "attest_missing_task"
          \/ es[e] = "claimed" /\ Bug = "attest_without_claim"

\* A pass on a fenced hold that released nothing.
Stalled(h) == stall' = [stall EXCEPT ![h] = IF Fenced(h) /\ @ <= Tries THEN @ + 1 ELSE @]

\* One auto-attest pass over a pending hold after its dispatch window
\* (Engine.autoAttest). Broken protocol no_auto_attest is the connector
\* before HOME-1557: only an operator releases a hold.
AutoAttest(h) ==
    /\ state[h] = "pending" /\ elapsed[h]
    /\ IF Bug = "no_auto_attest"
       THEN /\ Stalled(h)
            /\ UNCHANGED <<state, tries, released>>
       ELSE \E fresh \in BOOLEAN :
            IF \A e \in E(h) : Proves(e, fresh)
            THEN /\ state' = [state EXCEPT ![h] = "released"]
                 /\ stall' = [stall EXCEPT ![h] = 0]
                 /\ released' = TRUE
                 /\ UNCHANGED tries
            ELSE /\ Stalled(h)
                 /\ tries' = [tries EXCEPT ![h] = @ + 1]
                 /\ state' = [state EXCEPT ![h] = IF tries[h] + 1 >= Tries THEN "surfaced" ELSE @]
                 /\ UNCHANGED released
    /\ UNCHANGED <<kind, es, elapsed>>

\* FactoryRecoveryHoldUnattested pages a person, who fences every session
\* (deletes it, or reverts a crashed one) and attests by hand with
\* `connector recovery confirm-fenced`.
OperatorAttest(h) ==
    /\ state[h] = "surfaced" /\ Fenced(h)
    /\ state' = [state EXCEPT ![h] = "released"]
    /\ UNCHANGED <<kind, es, elapsed, tries, stall, released>>

Next ==
    \/ \E e \in Execs : Finish(e) \/ Settle(e) \/ Delete(e) \/ LateStart(e)
    \/ \E h \in Holds : Elapse(h) \/ AutoAttest(h) \/ OperatorAttest(h)

Spec == Init /\ [][Next]_vars

-----------------------------------------------------------------------------
(* Properties *)

TypeOK ==
    /\ kind \in [Holds -> {"lifecycle", "missing"}]
    /\ es \in [Execs -> EStates]
    /\ elapsed \in [Holds -> BOOLEAN]
    /\ state \in [Holds -> {"pending", "released", "surfaced"}]
    /\ tries \in [Holds -> 0..Tries]
    /\ stall \in [Holds -> 0..(Tries + 1)]

\* Safety: a released hold has no execution that runs, runs unseen, holds
\* a claim or can still start.
NoUnfencedRelease == \A h \in Holds : state[h] = "released" => Fenced(h)

\* Bounded liveness: within Tries passes a fenced hold is released or
\* surfaced to a person. The connector's pass runs every tick (weak
\* fairness), so a bound on passes is a bound on time. A hold that only an
\* operator can release needs an unbounded count.
FencedResolves == \A h \in Holds : stall[h] <= Tries

\* Non-vacuity witness: the connector itself releases some hold.
NoAutoRelease == ~released

Symmetry == Permutations(Holds)
=============================================================================
