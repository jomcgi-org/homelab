---------------------------- MODULE recovery_hold ----------------------------
(* Automatic fencing attestation of recovery holds (HOME-1557).

   The connector holds an attempt when it cannot tell whether an execution
   still runs: an accepted task is missing, a send outcome is unknown, or
   the session's lifecycle changed under a turn. Until 2026-12-04 only an
   operator released a hold, with `connector recovery confirm-fenced`, and
   eleven holds waited for a person that day. The connector now checks the
   evidence itself (auto_attest.go):

     deleted  kagent answers NOT_FOUND or DELETED for every session. kagent
              refuses even a forced delete while a quiescence claim holds,
              and Substrate deletes an actor through its node's atelet.
              This is the only proof.
     idle     a lifecycle hold's session reads READY or SUSPENDED with
              terminal tasks and no fresh claim. This is not proof: a
              crashed actor that a revert or a synthetic status hides may
              still run (ghost). The connector asks kagent to delete it.

   A missing task can run unseen (hidden), so the connector never deletes
   a missing-task hold's session; the liveness lease owns it.

   Safety (NoUnfencedRelease): a released hold has no execution that runs,
   runs unseen, holds a claim or is still being deleted. Liveness is bounded
   progress, as in session_slots.tla, so that everystate can check it: each
   connector pass on a fenced hold that releases nothing adds one to
   stall[h], and FencedResolves bounds it by Tries. Past Tries the connector
   gives up and FactoryRecoveryHoldUnattested pages a person (surfaced).

   Abstractions. One connector pass is one step, and its reads are atomic.
   The dispatch window is one flag per hold: until it elapses, kagent may
   still start a sent message on an idle session. The hold fences sends, so
   after it nothing starts. A finished delete means the actor stopped;
   NodeGone cleanup without a kill acknowledgment is the gap the liveness
   lease also accepts (HOME-141). *)
EXTENDS Naturals, FiniteSets, TLC

CONSTANTS
    Holds,       \* recovery holds
    NExec,       \* executions (attempt sessions) per hold
    Tries,       \* auto-attest checks per hold before it gives up
    Bug          \* "none" or one value of Bugs

Bugs == {"no_auto_attest", "attest_idle", "attest_deleting"}

ASSUME NExec \in 1..2 /\ Tries \in 1..3 /\ Bug \in Bugs \cup {"none"}

Execs == Holds \X (1..NExec)
E(h) == {e \in Execs : e[1] = h}

\* Execution states.
\*   running   a visible task runs
\*   hidden    an accepted task runs but no listing shows it (missing task)
\*   ghost     a crashed actor still runs, but its session reads idle
\*   claimed   the turn ended and a suspend holds the quiescence claim
\*   idle      no task runs and no claim holds
\*   deleting  kagent accepted a delete; the actor may still run
\*   deleted   kagent deleted the session and Substrate the actor
EStates == {"running", "hidden", "ghost", "claimed", "idle", "deleting", "deleted"}

VARIABLES
    kind,      \* per hold: "lifecycle" or "missing"
    es,        \* per execution: its state
    elapsed,   \* per hold: the dispatch window has passed
    state,     \* per hold: pending, released, surfaced
    tries,     \* per hold: unproven checks so far
    stall,     \* per hold: passes on a fenced hold that released nothing (capped)
    released   \* history: the connector released some hold

vars == <<kind, es, elapsed, state, tries, stall, released>>

\* What a check reads: a ghost looks idle.
LooksIdle(e) == es[e] \in {"idle", "ghost"}

Init ==
    /\ kind \in [Holds -> {"lifecycle", "missing"}]
    /\ es \in [Execs -> EStates \ {"deleting"}]
    \* Only a missing-task hold's own task can run unseen.
    /\ \A e \in Execs : es[e] = "hidden" => kind[e[1]] = "missing"
    /\ elapsed = [h \in Holds |-> FALSE]
    /\ state = [h \in Holds |-> "pending"]
    /\ tries = [h \in Holds |-> 0]
    /\ stall = [h \in Holds |-> 0]
    /\ released = FALSE

\* Every execution of the hold has stopped and cannot start again.
Fenced(h) == elapsed[h] /\ \A e \in E(h) : es[e] \in {"idle", "deleted"}

-----------------------------------------------------------------------------
(* kagent and Substrate (environment) *)

\* A turn ends. Its suspend may hold the quiescence claim for a while.
Finish(e) ==
    /\ es[e] \in {"running", "hidden"}
    /\ \E next \in {"idle", "claimed"} : es' = [es EXCEPT ![e] = next]
    /\ UNCHANGED <<kind, elapsed, state, tries, stall, released>>

\* The actor crashes mid-turn and a revert or a synthetic status makes the
\* session read idle while the old actor keeps running.
Hide(e) ==
    /\ es[e] = "running"
    /\ es' = [es EXCEPT ![e] = "ghost"]
    /\ UNCHANGED <<kind, elapsed, state, tries, stall, released>>

\* The hidden actor stops by itself.
GhostStops(e) ==
    /\ es[e] = "ghost"
    /\ es' = [es EXCEPT ![e] = "idle"]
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

\* Substrate terminates the actor through its node's atelet, so a finished
\* delete means it stopped. With no atelet it stays deleting.
FinishDelete(e) ==
    /\ es[e] = "deleting"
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

\* A pass on a fenced hold that released nothing.
Stalled(h) == stall' = [stall EXCEPT ![h] = IF Fenced(h) /\ @ <= Tries THEN @ + 1 ELSE @]

\* Release needs every session deleted. Broken protocol attest_idle also
\* accepts a lifecycle session that looks idle, as the first draft of
\* HOME-1557 did. Broken protocol attest_deleting takes kagent's DELETING
\* answer to the delete request as proof.
Proven(h, fresh) ==
    \A e \in E(h) :
        \/ es[e] = "deleted"
        \/ es[e] = "deleting" /\ Bug = "attest_deleting"
        \/ /\ Bug = "attest_idle" /\ kind[h] = "lifecycle" /\ fresh
           /\ LooksIdle(e)

\* The connector asks kagent to delete a lifecycle hold's sessions when
\* each is deleted or looks idle and a fresh claim read shows no claim.
MayDelete(h, fresh) ==
    /\ kind[h] = "lifecycle" /\ fresh
    /\ \A e \in E(h) : es[e] = "deleted" \/ LooksIdle(e)
    /\ \E e \in E(h) : LooksIdle(e)

\* kagent accepts the delete of a session it reads as idle.
Deleting(e) == IF LooksIdle(e) THEN "deleting" ELSE es[e]

\* One auto-attest pass over a pending hold after its dispatch window
\* (Engine.autoAttest). A claim read can be stale. Broken protocol
\* no_auto_attest is the connector before HOME-1557: only an operator
\* releases a hold.
AutoAttest(h) ==
    /\ state[h] = "pending" /\ elapsed[h]
    /\ IF Bug = "no_auto_attest"
       THEN /\ Stalled(h)
            /\ UNCHANGED <<state, tries, released, es>>
       ELSE \E fresh \in BOOLEAN :
            IF Proven(h, fresh)
            THEN /\ state' = [state EXCEPT ![h] = "released"]
                 /\ stall' = [stall EXCEPT ![h] = 0]
                 /\ released' = TRUE
                 /\ UNCHANGED <<tries, es>>
            ELSE IF MayDelete(h, fresh)
            THEN /\ es' = [e \in Execs |-> IF e \in E(h) THEN Deleting(e) ELSE es[e]]
                 /\ UNCHANGED <<state, tries, stall, released>>
            ELSE /\ Stalled(h)
                 /\ tries' = [tries EXCEPT ![h] = @ + 1]
                 /\ state' = [state EXCEPT ![h] = IF tries[h] + 1 >= Tries THEN "surfaced" ELSE @]
                 /\ UNCHANGED <<released, es>>
    /\ UNCHANGED <<kind, elapsed>>

\* FactoryRecoveryHoldUnattested pages a person, who fences every session
\* and attests by hand with `connector recovery confirm-fenced`.
OperatorAttest(h) ==
    /\ state[h] = "surfaced" /\ Fenced(h)
    /\ state' = [state EXCEPT ![h] = "released"]
    /\ UNCHANGED <<kind, es, elapsed, tries, stall, released>>

Next ==
    \/ \E e \in Execs :
        \/ Finish(e) \/ Hide(e) \/ GhostStops(e) \/ Settle(e)
        \/ Delete(e) \/ FinishDelete(e) \/ LateStart(e)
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
\* a claim, is still being deleted or can still start.
NoUnfencedRelease == \A h \in Holds : state[h] = "released" => Fenced(h)

\* Bounded liveness: within Tries passes a fenced hold is released, gets a
\* delete request or is surfaced to a person. The connector's pass runs
\* every tick (weak fairness), so a bound on passes is a bound on time. A
\* hold that only an operator can release needs an unbounded count.
FencedResolves == \A h \in Holds : stall[h] <= Tries

\* Non-vacuity witness: the connector itself releases some hold.
NoAutoRelease == ~released

Symmetry == Permutations(Holds)
=============================================================================
