---------------------------- MODULE session_slots ----------------------------
(* Coder slots and kagent session lifecycle (HOME-1516).

   A run holds a coder slot from dispatch until it closes. The model asks
   whether a run can hold its slot without bound while its session refuses
   every send or cannot be deleted. On 2026-12-04 six runs did: their
   sessions had crashed with no resume snapshot, and each engineering retry
   was sent to the same session. A stuck turn also kept its slot because
   kagent answered its force delete with Unavailable: the actor's node had no
   atelet after the agent node pool change.

   Liveness is checked as bounded progress, so that both TLC and the
   everystate cross-check (bazel/tla/everystate.sh), which reports only
   invariant violations, can check it. Each connector step on a busy run
   that makes no progress adds one to stall[r]. Progress is an accepted
   send, a fresh session or a closed run. Under weak fairness of the
   connector's retry and timeout steps, a bound on stall[r] means the slot
   is freed or the run moves on: SlotProgresses.

   Abstractions. One connector tick is one step. kagent's answers are
   immediate. A send to a READY session is accepted and the turn either
   completes (the run closes) or hangs (Hang). Durations (DispatchWindow,
   ForceDelete) are steps. *)
EXTENDS Naturals, FiniteSets, TLC

CONSTANTS
    Runs,        \* runs that compete for coder slots
    Cap,         \* coder slots
    Budget,      \* refused sends per attempt before RevertSession, and again after it
    MaxRetries,  \* engineering retries per run
    StallBound,  \* connector steps a busy run may spend without progress
    HealTries,   \* automatic RevertSession tries per wedged session (HOME-1536)
    MaxWedges,   \* crashed suspends per behaviour, a bound for TLC
    Bug          \* "none" or one value of Bugs

Bugs == {"same_session_retry", "pool_only_atelet", "send_after_fence", "no_healer", "connector_replacement_no_branch"}

ASSUME Cap \in 1..Cardinality(Runs) /\ Budget \in 1..3 /\ MaxRetries \in 0..3
ASSUME StallBound \in Nat /\ HealTries \in 1..3 /\ MaxWedges \in 1..4 /\ Bug \in Bugs \cup {"none"}

\* A run's sessions: generation 0 is its first; each fresh session adds one.
MaxGen == MaxRetries + 1
Sessions == Runs \X (0..MaxGen)

\* kagent session states, with the Substrate actor folded in.
\*   ready    accepts a send
\*   crashed  refuses every send; RevertSession restores it
\*   lost     refuses every send; its resume snapshot is gone, so a revert
\*            returns it to SUSPENDED and the next resume crashes again
\*   deleting kagent accepted the delete; the actor is not gone yet
\*   deleted  gone
KStates == {"unused", "ready", "crashed", "lost", "deleting", "deleted"}

VARIABLES
    rs,       \* run state: waiting, busy (holds a slot), closed
    sess,     \* the work item's session
    gen,      \* generation of sess
    refused,  \* refused sends in the current attempt
    reverted, \* the attempt sent its one RevertSession
    retries,  \* engineering retries taken
    turn,     \* none, running or stuck (a turn that shows no progress)
    held,     \* the run waits on an operator lifecycle hold
    stall,    \* connector steps on a busy run without progress (capped)
    ks,       \* kagent state of each session
    claim,    \* a quiescence claim: a crashed idle suspend still holds it
    atelet,   \* an atelet runs on the session's node, so Substrate can delete it
    fenced,   \* sessions an operator attested fenced
    toFenced, \* history: a send went to a fenced session
    passes,   \* healer passes that saw the session wedged (HOME-1536, capped)
    surfaced, \* wedged sessions the healer gave up on: a person is paged
    healed,   \* history: the healer reverted some wedged session
    wedges    \* crashed suspends so far (bounded by MaxWedges)

healVars == <<passes, surfaced, healed, wedges>>
vars == <<rs, sess, gen, refused, reverted, retries, turn, held, stall, ks, claim, atelet, fenced, toFenced, passes, surfaced, healed, wedges>>

S(r, g) == <<r, g>>
Busy == {r \in Runs : rs[r] = "busy"}
Cur(r) == S(r, gen[r])
Usable(s) == ks[s] = "ready"
Refusing(s) == ks[s] \in {"crashed", "lost"}
Gone(s) == ks[s] \in {"deleting", "deleted"}

Init ==
    /\ rs = [r \in Runs |-> "waiting"]
    /\ gen = [r \in Runs |-> 0]
    /\ sess = [r \in Runs |-> S(r, 0)]
    /\ refused = [r \in Runs |-> 0]
    /\ reverted = [r \in Runs |-> FALSE]
    /\ retries = [r \in Runs |-> 0]
    /\ turn = [r \in Runs |-> "none"]
    /\ held = [r \in Runs |-> FALSE]
    /\ stall = [r \in Runs |-> 0]
    /\ ks = [s \in Sessions |-> IF s[2] = 0 THEN "ready" ELSE "unused"]
    /\ claim = [s \in Sessions |-> FALSE]
    /\ atelet = [s \in Sessions |-> TRUE]
    /\ fenced = {}
    /\ toFenced = FALSE
    /\ passes = [s \in Sessions |-> 0]
    /\ surfaced = {}
    /\ healed = FALSE
    /\ wedges = 0

Stalled(r) == stall' = [stall EXCEPT ![r] = IF @ > StallBound THEN @ ELSE @ + 1]
Progressed(r) == stall' = [stall EXCEPT ![r] = 0]

-----------------------------------------------------------------------------
(* kagent and Substrate (environment) *)

\* A suspend after a turn crashes (ate disk full, failed upload). The claim
\* stays until RevertSession. With its snapshot gone the session is lost.
\* A new wedge starts a new heal schedule.
Crash(s) ==
    /\ ks[s] = "ready" /\ wedges < MaxWedges
    /\ wedges' = wedges + 1
    /\ \E lostSnapshot \in BOOLEAN :
        ks' = [ks EXCEPT ![s] = IF lostSnapshot THEN "lost" ELSE "crashed"]
    /\ claim' = [claim EXCEPT ![s] = TRUE]
    /\ passes' = [passes EXCEPT ![s] = 0]
    /\ surfaced' = surfaced \ {s}
    /\ UNCHANGED <<rs, sess, gen, refused, reverted, retries, turn, held, stall, atelet, fenced, toFenced, healed>>

\* A worker-pool scale-down removes the worker while the actor suspends
\* (2026-12-04 07:40Z): the actor is CRASHED with its snapshot intact and the
\* claim stays. Prevention (HOME-1537) makes this rarer, not impossible, so
\* the model keeps it enabled and relies on the healer.
ScaleDownMidSuspend(s) ==
    /\ ks[s] = "ready" /\ wedges < MaxWedges
    /\ wedges' = wedges + 1
    /\ ks' = [ks EXCEPT ![s] = "crashed"]
    /\ claim' = [claim EXCEPT ![s] = TRUE]
    /\ passes' = [passes EXCEPT ![s] = 0]
    /\ surfaced' = surfaced \ {s}
    /\ UNCHANGED <<rs, sess, gen, refused, reverted, retries, turn, held, stall, atelet, fenced, toFenced, healed>>

\* One pass of the creator's healer (cmd/connector/heal.go) over a wedged
\* session: RevertSession, which may fail, up to HealTries passes; then it
\* gives up and a person is paged (KagentSessionsWedged). A revert clears
\* the claim; a lost session stays lost and its run retries in a fresh one.
\* It never deletes. Broken protocol no_healer lets passes go by with no
\* revert and no page, as before HOME-1536.
HealPass(s) ==
    /\ claim[s] /\ s \notin surfaced
    /\ ks[s] \in {"crashed", "lost"}
    /\ IF Bug = "no_healer"
       THEN /\ passes' = [passes EXCEPT ![s] = IF @ > HealTries THEN @ ELSE @ + 1]
            /\ UNCHANGED <<ks, claim, surfaced, healed>>
       ELSE IF passes[s] < HealTries
       THEN \E ok \in BOOLEAN :
            /\ passes' = [passes EXCEPT ![s] = IF ok THEN 0 ELSE @ + 1]
            /\ claim' = [claim EXCEPT ![s] = ~ok]
            /\ ks' = [ks EXCEPT ![s] = IF ok /\ @ = "crashed" THEN "ready" ELSE @]
            /\ healed' = (healed \/ ok)
            /\ UNCHANGED surfaced
       ELSE /\ surfaced' = surfaced \cup {s}
            /\ UNCHANGED <<passes, ks, claim, healed>>
    /\ UNCHANGED <<rs, sess, gen, refused, reverted, retries, turn, held, stall, atelet, fenced, toFenced, wedges>>

\* Substrate finishes a delete only through an atelet on the actor's node.
FinishDelete(s) ==
    /\ ks[s] = "deleting"
    /\ atelet[s]
    /\ ks' = [ks EXCEPT ![s] = "deleted"]
    /\ claim' = [claim EXCEPT ![s] = FALSE]
    /\ UNCHANGED <<rs, sess, gen, refused, reverted, retries, turn, held, stall, atelet, fenced, toFenced>>

\* The node that hosts a session leaves the agent pool. Broken protocol
\* pool_only_atelet runs the atelet only on agent nodes, as after #9375, so
\* the node keeps no atelet. With the atelet on every node (HOME-1516) the
\* step changes nothing that the model reads.
LeavePool(s) ==
    /\ Bug = "pool_only_atelet"
    /\ ks[s] \in {"ready", "crashed", "lost"} /\ atelet[s]
    /\ atelet' = [atelet EXCEPT ![s] = FALSE]
    /\ UNCHANGED <<rs, sess, gen, refused, reverted, retries, turn, held, stall, ks, claim, fenced, toFenced>>

\* A running turn stops showing progress: its runtime died mid-tool call.
Hang(r) ==
    /\ rs[r] = "busy" /\ turn[r] = "running"
    /\ turn' = [turn EXCEPT ![r] = "stuck"]
    /\ UNCHANGED <<rs, sess, gen, refused, reverted, retries, held, stall, ks, claim, atelet, fenced, toFenced>>

\* The turn ends: the run closes and frees its slot.
Complete(r) ==
    /\ rs[r] = "busy" /\ turn[r] = "running"
    /\ rs' = [rs EXCEPT ![r] = "closed"]
    /\ turn' = [turn EXCEPT ![r] = "none"]
    /\ Progressed(r)
    /\ UNCHANGED <<sess, gen, refused, reverted, retries, held, ks, claim, atelet, fenced, toFenced>>

\* An operator deletes a session (the 2026-12-04 recovery did, for sessions
\* with no resume snapshot).
OperatorDelete(s) ==
    /\ Refusing(s) /\ ~claim[s]
    /\ ks' = [ks EXCEPT ![s] = "deleting"]
    /\ UNCHANGED <<rs, sess, gen, refused, reverted, retries, turn, held, stall, claim, atelet, fenced, toFenced>>

-----------------------------------------------------------------------------
(* Connector *)

Dispatch(r) ==
    /\ rs[r] = "waiting"
    /\ Cardinality(Busy) < Cap
    /\ rs' = [rs EXCEPT ![r] = "busy"]
    /\ UNCHANGED <<sess, gen, refused, reverted, retries, turn, held, stall, ks, claim, atelet, fenced, toFenced>>

\* Moving to a fresh session: the work item drops the old one, and the
\* finished-session sweep deletes it (Store.DropSession, HOME-1516).
FreshSession(r) ==
    /\ gen' = [gen EXCEPT ![r] = @ + 1]
    /\ sess' = [sess EXCEPT ![r] = S(r, gen[r] + 1)]
    /\ ks' = [ks EXCEPT ![S(r, gen[r] + 1)] = "ready",
                        ![S(r, gen[r])] = IF @ \in {"crashed", "lost", "ready"} THEN "deleting" ELSE @]

\* Engine.issue: one send of the attempt's message to the work item's session.
\* Broken protocol connector_replacement_no_branch aborts prepareProvenance on
\* 404 before MarkIssued when a connector-origin replacement (gen > 0) has no
\* pushed work branch: no send budget is consumed and the run retries forever.
Send(r) ==
    /\ rs[r] = "busy" /\ turn[r] = "none" /\ ~held[r]
    /\ refused[r] < Budget
    /\ IF Bug = "connector_replacement_no_branch" /\ gen[r] > 0
       THEN /\ Stalled(r)
            /\ UNCHANGED <<turn, refused, held, toFenced>>
       ELSE /\ toFenced' = (toFenced \/ sess[r] \in fenced)
            /\ \/ /\ Usable(sess[r])
                  /\ turn' = [turn EXCEPT ![r] = "running"]
                  /\ Progressed(r)
                  /\ UNCHANGED <<refused, held>>
               \/ /\ Refusing(sess[r])
                  /\ refused' = [refused EXCEPT ![r] = @ + 1]
                  /\ Stalled(r)
                  /\ UNCHANGED <<turn, held>>
               \* prepareSession: a session kagent no longer has takes the
               \* lifecycle hold.
               \/ /\ Gone(sess[r]) \/ ks[sess[r]] = "unused"
                  /\ held' = [held EXCEPT ![r] = TRUE]
                  /\ Stalled(r)
                  /\ UNCHANGED <<turn, refused>>
    /\ UNCHANGED <<rs, sess, gen, reverted, retries, ks, claim, atelet, fenced>>

\* revertRefused: after Budget refusals, one RevertSession and Budget more.
RevertRefused(r) ==
    /\ rs[r] = "busy" /\ turn[r] = "none" /\ ~held[r]
    /\ refused[r] = Budget /\ ~reverted[r]
    /\ reverted' = [reverted EXCEPT ![r] = TRUE]
    /\ refused' = [refused EXCEPT ![r] = 0]
    /\ ks' = [ks EXCEPT ![sess[r]] = IF @ = "crashed" THEN "ready" ELSE @]
    /\ claim' = [claim EXCEPT ![sess[r]] = FALSE]
    /\ Stalled(r)
    /\ UNCHANGED <<rs, sess, gen, retries, turn, held, atelet, fenced, toFenced>>

\* engineeringFailure after the second budget, or after a deleted session.
\* The retry needs a fresh session: refusedFailure drops the old one first.
\* Broken protocol same_session_retry sends the retry to the same session,
\* as the connector did before HOME-1516.
Retry(r) ==
    /\ rs[r] = "busy" /\ turn[r] = "none" /\ ~held[r]
    /\ refused[r] = Budget /\ reverted[r]
    /\ refused' = [refused EXCEPT ![r] = 0]
    /\ reverted' = [reverted EXCEPT ![r] = FALSE]
    /\ IF retries[r] < MaxRetries
       THEN /\ retries' = [retries EXCEPT ![r] = @ + 1]
            /\ UNCHANGED rs
            /\ IF Bug = "same_session_retry"
               THEN /\ Stalled(r) /\ UNCHANGED <<sess, gen, ks>>
               ELSE /\ FreshSession(r) /\ Progressed(r)
       ELSE /\ rs' = [rs EXCEPT ![r] = "closed"]
            /\ Progressed(r)
            /\ UNCHANGED <<retries, sess, gen, ks>>
    /\ UNCHANGED <<turn, held, claim, atelet, fenced, toFenced>>

\* Liveness lease and forceDelete (liveness.go). kagent refuses a force
\* delete with a resource conflict while a quiescence claim holds; the
\* connector then sends RevertSession, which clears a crashed claim.
\* Otherwise kagent records the delete and calls Substrate DeleteActor in
\* the same request. Substrate terminates the actor through the atelet on
\* its node. With no atelet there the call fails: kagent answers
\* Unavailable, keeps the session DELETING, and answers a RevertSession
\* with Aborted (resource conflict). The run keeps its slot.
ForceDelete(r) ==
    /\ rs[r] = "busy" /\ turn[r] = "stuck"
    /\ IF claim[sess[r]]
       THEN /\ claim' = [claim EXCEPT ![sess[r]] = ks[sess[r]] \notin {"crashed", "lost"}]
            /\ Stalled(r)
            /\ UNCHANGED <<ks, turn, retries, sess, gen, rs>>
       ELSE IF atelet[sess[r]]
       THEN \* DELETED confirms the cancellation; the attempt is abandoned
            \* and the run takes an engineering retry in a fresh session.
            /\ turn' = [turn EXCEPT ![r] = "none"]
            /\ IF retries[r] < MaxRetries
               THEN /\ retries' = [retries EXCEPT ![r] = @ + 1]
                    /\ gen' = [gen EXCEPT ![r] = @ + 1]
                    /\ sess' = [sess EXCEPT ![r] = S(r, gen[r] + 1)]
                    /\ ks' = [ks EXCEPT ![S(r, gen[r])] = "deleted", ![S(r, gen[r] + 1)] = "ready"]
                    /\ UNCHANGED rs
               ELSE /\ rs' = [rs EXCEPT ![r] = "closed"]
                    /\ ks' = [ks EXCEPT ![sess[r]] = "deleted"]
                    /\ UNCHANGED <<retries, sess, gen>>
            /\ Progressed(r)
            /\ UNCHANGED claim
       ELSE /\ ks' = [ks EXCEPT ![sess[r]] = "deleting"]
            /\ Stalled(r)
            /\ UNCHANGED <<claim, turn, retries, sess, gen, rs>>
    /\ UNCHANGED <<refused, reverted, held, atelet, fenced, toFenced>>

\* An operator attests the hold with action retry (connector recovery
\* confirm-fenced). recoverHeld clears the work item's session and the retry
\* opens a fresh one. Broken protocol send_after_fence keeps the old
\* session as the target.
AttestRetry(r) ==
    /\ rs[r] = "busy" /\ held[r]
    /\ fenced' = fenced \cup {sess[r]}
    /\ held' = [held EXCEPT ![r] = FALSE]
    /\ refused' = [refused EXCEPT ![r] = 0]
    /\ reverted' = [reverted EXCEPT ![r] = FALSE]
    /\ IF retries[r] < MaxRetries
       THEN /\ retries' = [retries EXCEPT ![r] = @ + 1]
            /\ UNCHANGED rs
            /\ IF Bug = "send_after_fence"
               THEN /\ ks' = [ks EXCEPT ![sess[r]] = "ready"]
                    /\ UNCHANGED <<sess, gen>>
               ELSE FreshSession(r)
       ELSE /\ rs' = [rs EXCEPT ![r] = "closed"]
            /\ UNCHANGED <<retries, sess, gen, ks>>
    /\ Progressed(r)
    /\ UNCHANGED <<turn, claim, atelet, toFenced>>

Next ==
    \/ \E s \in Sessions : Crash(s) \/ ScaleDownMidSuspend(s) \/ HealPass(s)
    \/ /\ \/ \E s \in Sessions : FinishDelete(s) \/ OperatorDelete(s) \/ LeavePool(s)
          \/ \E r \in Runs :
              \/ Dispatch(r) \/ Hang(r) \/ Complete(r)
              \/ Send(r) \/ RevertRefused(r) \/ Retry(r) \/ ForceDelete(r) \/ AttestRetry(r)
       /\ UNCHANGED healVars

Spec == Init /\ [][Next]_vars

-----------------------------------------------------------------------------
(* Properties *)

TypeOK ==
    /\ rs \in [Runs -> {"waiting", "busy", "closed"}]
    /\ gen \in [Runs -> 0..MaxGen]
    /\ refused \in [Runs -> 0..Budget]
    /\ retries \in [Runs -> 0..MaxRetries]
    /\ turn \in [Runs -> {"none", "running", "stuck"}]
    /\ ks \in [Sessions -> KStates]
    /\ stall \in [Runs -> 0..(StallBound + 1)]
    /\ wedges \in 0..MaxWedges
    /\ fenced \subseteq Sessions
    /\ passes \in [Sessions -> 0..(HealTries + 1)]
    /\ surfaced \subseteq Sessions

\* The busy-slot count never exceeds the cap.
SlotsWithinCap == Cardinality(Busy) <= Cap

\* A fenced session never receives a send.
NoSendToFenced == ~toFenced

\* Bounded liveness: no busy run spends more than StallBound connector
\* steps without progress. A session that refuses every send or cannot be
\* deleted therefore cannot hold a slot forever.
SlotProgresses == \A r \in Runs : stall[r] <= StallBound

\* Bounded liveness for wedged sessions (HOME-1536): within HealTries healer
\* passes a wedged session is reverted or surfaced to a person. Each pass is
\* one step of the healer, which runs every minute (weak fairness), so a
\* bound on passes is a bound on time. A session nobody heals or pages
\* needs an unbounded count.
WedgeResolves == \A s \in Sessions : passes[s] <= HealTries

\* Non-vacuity witness: the healer reverts a wedged session.
NoHealedSession == ~healed

\* Non-vacuity witness: a run reaches a fresh session after a retry.
NoFreshSession == \A r \in Runs : gen[r] = 0

Symmetry == Permutations(Runs)
=============================================================================
