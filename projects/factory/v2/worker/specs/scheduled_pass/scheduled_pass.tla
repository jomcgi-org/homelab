--------------------------- MODULE scheduled_pass ---------------------------
(***************************************************************************)
(* One scheduled pass of Factory v2 with a model turn, from the firing of  *)
(* its schedule to the effects of its bundle                               *)
(* (../../workflows/scheduled_pass.go, ../../schedules/, ../../intsec/).   *)
(*                                                                         *)
(* A Temporal schedule starts ScheduledPassWorkflow. The run gets a grant  *)
(* and an actor, waits for a worker of a small shared pool, lets the model *)
(* work, and applies the bundle that the model committed. A sweep deletes  *)
(* the actors that no grant owns.                                          *)
(*                                                                         *)
(* One action is the end of what the run waits for, with the workflow code *)
(* up to its next wait. Temporal runs that code as one workflow task.      *)
(* README.md lists the assumptions.                                        *)
(***************************************************************************)
EXTENDS Naturals

CONSTANTS
    MaxTurns,   \* model turns of one firing (PassSpec.MaxTurns)
    Bug         \* "none" or a broken protocol in PassBugs

PassBugs == {
    "unpauses", "fails_outage", "short_placement", "misreads_exit",
    "deaf_to_cancel", "cancel_drops_paid", "drops_paid_turn", "rewrites_record",
    "files_blind", "files_by_verdict", "blind_to_record", "short_grant",
    "stale_sweep", "applies_first", "unswept"}

ASSUME Bug \in {"none"} \cup PassBugs
ASSUME MaxTurns \in Nat \ {0}

VARIABLES
    private,   \* the pass is in the private trust domain. Only its runs sweep there
    \* The schedule.
    paused,    \* "no", or who paused it: the "chart" or a "person"
    wish,      \* a person paused the schedule, and no person resumed it
    \* The run.
    pc,        \* what the run waits for. "none": no run. "stuck": no worker can run it
    turn,      \* the model turns of this firing
    cancel,    \* the cancel signal
    end,       \* why the run ends, or why the last run ended
    \* The turn.
    grant,     \* the turn's row in factory-artifacts
    actor,     \* the turn has an actor in Agent Substrate
    bundle,    \* what the model gave
    verdict,   \* what the bundle says about the finding
    \* The pool and its sweep.
    room,      \* no other pass holds the worker
    left,      \* the actor of an ended turn holds the worker. "owned": its grant lives
    seen,      \* what the first of the sweep's two reads of the grants says about the turn
    \* The finding that the pass works on.
    ticket,    \* its ticket: the verdict that filed it, or "two" tickets
    done,      \* it has its record, so no later turn looks at it
    \* History.
    late,      \* a model started after the cancel
    due        \* the run found an orphan at its start, and did not try to delete it

schedVars == <<private, paused, wish>>
runVars == <<pc, turn, cancel, end>>
turnVars == <<grant, actor, bundle, verdict>>
poolVars == <<room, left, seen>>
findingVars == <<ticket, done>>
ghosts == <<late, due>>
vars == <<schedVars, runVars, turnVars, poolVars, findingVars, ghosts>>

Verdicts == {"real", "secret"}
Setup == {"reserve", "create", "activate", "resume"}

TypeOK ==
    /\ private \in BOOLEAN /\ paused \in {"no", "chart", "person"} /\ wish \in BOOLEAN
    /\ pc \in {"none", "sweep", "prepare", "model", "cleanup", "apply", "stuck"} \cup Setup
    /\ turn \in 0 .. MaxTurns
    /\ cancel \in {"no", "sent", "heard"}
    /\ end \in {"none", "done", "skipped", "cancelled", "no_bundle", "outage", "early"}
    /\ grant \in {"none", "reserved", "active", "expired", "committed"} /\ actor \in BOOLEAN
    /\ bundle \in {"none", "good", "bad"} /\ verdict \in {"none"} \cup Verdicts
    /\ room \in BOOLEAN /\ left \in {"none", "owned", "orphan"} /\ seen \in {"none", "owned", "free"}
    /\ ticket \in {"none", "two"} \cup Verdicts /\ done \in BOOLEAN
    /\ late \in BOOLEAN /\ due \in BOOLEAN

Init ==
    /\ private \in BOOLEAN /\ paused = "no" /\ wish = FALSE
    /\ pc = "none" /\ turn = 0 /\ cancel = "no" /\ end = "none"
    /\ grant = "none" /\ actor = FALSE /\ bundle = "none" /\ verdict = "none"
    /\ room = TRUE /\ left = "none" /\ seen = "none"
    /\ ticket = "none" /\ done = FALSE
    /\ late = FALSE /\ due = FALSE

-----------------------------------------------------------------------------
(* People, the chart and the other passes.                                 *)

\* A person pauses or resumes the schedule in Temporal.
Pause ==
    /\ ~wish
    /\ paused' = "person" /\ wish' = TRUE
    /\ UNCHANGED <<private, runVars, turnVars, poolVars, findingVars, ghosts>>

Resume ==
    /\ wish
    /\ paused' = "no" /\ wish' = FALSE
    /\ UNCHANGED <<private, runVars, turnVars, poolVars, findingVars, ghosts>>

\* Each worker that starts writes the schedules of the chart again.
Rollout ==
    /\ paused' \in IF paused = "person" /\ Bug # "unpauses" THEN {"person"} ELSE {"no", "chart"}
    /\ UNCHANGED <<private, wish, runVars, turnVars, poolVars, findingVars, ghosts>>

Cancel ==
    /\ pc \notin {"none", "stuck"} /\ cancel = "no"
    /\ cancel' = "sent"
    /\ UNCHANGED <<schedVars, pc, turn, end, turnVars, poolVars, findingVars, ghosts>>

\* The turn of another pass takes the worker, or frees it.
Room ==
    /\ room' = ~room
    /\ UNCHANGED <<schedVars, runVars, turnVars, left, seen, findingVars, ghosts>>

\* The model has one finding at a time. The apply ends its work on it first.
NewFinding ==
    /\ done /\ pc # "apply"
    /\ done' = FALSE /\ ticket' = "none"
    /\ UNCHANGED <<schedVars, runVars, turnVars, poolVars, ghosts>>

-----------------------------------------------------------------------------
(* Grants and the sweep.                                                   *)

Lives(g) == g \in {"reserved", "active"}

\* The grant of an ended turn expires. The grant of a turn covers the wait for
\* a worker and the turn.
Expire ==
    \/ /\ left = "owned"
       /\ left' = "orphan"
       /\ UNCHANGED <<schedVars, runVars, turnVars, room, seen, findingVars, ghosts>>
    \/ /\ pc = "model" /\ grant = "active" /\ Bug = "short_grant"
       /\ grant' = "expired"
       /\ UNCHANGED <<schedVars, runVars, actor, bundle, verdict, poolVars, findingVars, ghosts>>

\* The sweep reads the live grants, then the actors. It reads the grants again
\* before it deletes an actor. The orphan-sweep pass does this, or a run of the
\* other private pass.
SweepReads ==
    /\ seen = "none"
    /\ seen' = IF Lives(grant) THEN "owned" ELSE "free"
    /\ UNCHANGED <<schedVars, runVars, turnVars, room, left, findingVars, ghosts>>

SweepDeletes ==
    /\ seen # "none"
    /\ seen' = "none"
    /\ left' = IF left = "orphan" THEN "none" ELSE left
    /\ actor' = (actor /\ (seen = "owned" \/ (Lives(grant) /\ Bug # "stale_sweep")))
    /\ due' = FALSE
    /\ UNCHANGED <<schedVars, runVars, grant, bundle, verdict, room, findingVars, late>>

-----------------------------------------------------------------------------
(* The run.                                                                *)

Hears == cancel # "no" /\ Bug # "deaf_to_cancel"

\* The next step of the turn, unless the run heard a cancel.
Step(next, otherwise) ==
    IF Hears
      THEN pc' = otherwise /\ end' = "cancelled" /\ cancel' = "heard"
      ELSE pc' = next /\ UNCHANGED <<end, cancel>>

\* A private run sweeps first.
Starts ==
    /\ pc' = IF private /\ Bug # "unswept" THEN "sweep" ELSE "prepare"
    /\ due' = (private /\ left = "orphan")

\* A firing during a run does nothing (SCHEDULE_OVERLAP_POLICY_SKIP).
Fire ==
    /\ pc = "none" /\ paused = "no"
    /\ Starts
    /\ turn' = 0 /\ cancel' = "no" /\ end' = "none"
    /\ bundle' = "none" /\ verdict' = "none"
    /\ UNCHANGED <<schedVars, grant, actor, poolVars, findingVars, late>>

\* A sweep that fails does not stop the pass.
SweepDone ==
    /\ pc = "sweep"
    /\ left' \in {left, IF left = "orphan" THEN "none" ELSE left}
    /\ due' = FALSE
    /\ Step("prepare", "none")
    /\ UNCHANGED <<schedVars, turn, turnVars, room, seen, findingVars, late>>

\* PrepareIntsecPass finds no work, or PrepareAgentPass finds no quota.
PrepareSkips ==
    /\ pc = "prepare"
    /\ pc' = "none" /\ end' = IF Hears THEN "cancelled" ELSE "skipped"
    /\ UNCHANGED <<schedVars, turn, cancel, turnVars, poolVars, findingVars, ghosts>>

PrepareDone ==
    /\ pc = "prepare" /\ (~done \/ Bug = "blind_to_record")
    /\ Step("reserve", "none")
    /\ turn' = turn + 1
    /\ UNCHANGED <<schedVars, turnVars, poolVars, findingVars, ghosts>>

Reserved ==
    /\ pc = "reserve"
    /\ grant' = "reserved"
    /\ Step("create", "cleanup")
    /\ UNCHANGED <<schedVars, turn, actor, bundle, verdict, poolVars, findingVars, ghosts>>

\* The turn has its input and its actor.
Created ==
    /\ pc = "create"
    /\ actor' = TRUE
    /\ Step("activate", "cleanup")
    /\ UNCHANGED <<schedVars, turn, grant, bundle, verdict, poolVars, findingVars, ghosts>>

\* The grant names the actor.
Activated ==
    /\ pc = "activate"
    /\ grant' = "active"
    /\ Step("resume", "cleanup")
    /\ UNCHANGED <<schedVars, turn, actor, bundle, verdict, poolVars, findingVars, ghosts>>

\* The actor gets a worker of the pool, and the model starts.
Placed ==
    /\ pc = "resume" /\ room /\ left = "none"
    /\ Step("model", "cleanup")
    /\ late' = (late \/ (pc' = "model" /\ cancel # "no"))
    /\ UNCHANGED <<schedVars, turn, turnVars, poolVars, findingVars, due>>

\* The model commits a bundle, and the run reads it. A bad bundle has no complete
\* report. A commit that the run reads with the cancel counts.
Committed ==
    /\ pc = "model" /\ actor /\ grant = "active"
    /\ bundle' \in {"good", "bad"} /\ grant' = "committed"
    /\ verdict' \in IF bundle' = "good" THEN Verdicts ELSE {"none"}
    /\ pc' = IF Bug = "applies_first" THEN "apply" ELSE "cleanup"
    /\ UNCHANGED <<schedVars, turn, cancel, end, actor, poolVars, findingVars, ghosts>>

\* The model ends without a bundle, or the start of its actor crashes it.
TurnFails ==
    /\ pc \in {"resume", "model"}
    /\ pc' = "cleanup" /\ end' = "no_bundle"
    /\ UNCHANGED <<schedVars, turn, cancel, turnVars, poolVars, findingVars, ghosts>>

\* A step can have its effect when the run does not get the answer.
Effects ==
    /\ grant' \in CASE pc = "reserve" -> {"none", "reserved"}
                    [] pc = "activate" -> {"reserved", "active"}
                    [] OTHER -> {grant}
    /\ actor' \in IF pc = "create" THEN BOOLEAN ELSE {actor}
    /\ pc' = IF pc \in {"prepare", "apply"} THEN "none" ELSE "cleanup"

\* An outage, or a full pool, lasts longer than the window of the turn.
WindowEnds ==
    /\ pc \in {"prepare"} \cup Setup
    /\ Effects /\ end' = "outage"
    /\ UNCHANGED <<schedVars, turn, cancel, bundle, verdict, poolVars, findingVars, ghosts>>

GivesUp ==
    /\ \/ Bug = "fails_outage" /\ pc \in {"prepare", "reserve", "create", "activate"}
       \/ Bug = "short_placement" /\ pc = "resume" /\ ~(room /\ left = "none")
       \/ Bug = "misreads_exit" /\ pc = "model"
       \/ Bug = "rewrites_record" /\ pc = "apply" /\ bundle = "good" /\ done
    /\ Effects /\ end' = "early"
    /\ UNCHANGED <<schedVars, turn, cancel, bundle, verdict, poolVars, findingVars, ghosts>>

\* The signal wakes the run. Before the commit it stops the turn. After the
\* commit the run applies what it paid for, and starts no other turn.
CancelHeard ==
    /\ cancel = "sent" /\ Bug # "deaf_to_cancel"
    /\ pc \notin {"none", "stuck"}
    /\ cancel' = "heard"
    /\ CASE pc \in {"sweep", "prepare"} ->
              pc' = "none" /\ end' = "cancelled" /\ UNCHANGED turnVars
         [] pc \in Setup ->
              Effects /\ end' = "cancelled" /\ UNCHANGED <<bundle, verdict>>
         [] pc = "model" ->
              pc' = "cleanup" /\ end' = "cancelled" /\ UNCHANGED turnVars
         [] pc = "apply" /\ Bug = "cancel_drops_paid" ->
              pc' = "none" /\ end' = "cancelled" /\ UNCHANGED turnVars
         [] OTHER -> UNCHANGED <<pc, end, turnVars>>
    /\ due' = FALSE
    /\ UNCHANGED <<schedVars, turn, poolVars, findingVars, late>>

\* The next turn of the firing starts from the top, as a new run.
Ends(why) ==
    \/ pc' = "none" /\ end' = why /\ UNCHANGED due
    \/ why = "done" /\ turn < MaxTurns /\ cancel = "no" /\ Starts /\ UNCHANGED end

\* The next turn has another actor. A sweep that runs now read no grant of it.
TurnGone ==
    /\ grant' = "none" /\ actor' = FALSE
    /\ seen' = IF seen = "owned" THEN "free" ELSE seen

\* Each of the two calls can fail in all attempts. An actor that stays has an
\* owner while its grant lives.
CleanupDone ==
    /\ pc = "cleanup"
    /\ \E revoked, deleted \in BOOLEAN :
         left' = IF ~actor \/ deleted THEN left
                 ELSE IF left = "owned" \/ (Lives(grant) /\ ~revoked) THEN "owned" ELSE "orphan"
    /\ TurnGone
    /\ IF Bug = "applies_first"
         THEN pc' = "none" /\ end' = IF end = "none" THEN "done" ELSE end
         ELSE /\ pc' = IF bundle = "none" THEN "none" ELSE "apply"
              /\ UNCHANGED end
    /\ UNCHANGED <<schedVars, turn, cancel, bundle, verdict, room, findingVars, ghosts>>

\* The apply first looks for the ticket that an earlier attempt or turn filed. Its
\* reference names the finding and the verdict, and two turns can differ in that.
Filed ==
    CASE ticket = "none" -> verdict
      [] ticket = verdict /\ Bug # "files_blind" -> ticket
      [] ticket # verdict /\ Bug \notin {"files_blind", "files_by_verdict"} -> ticket
      [] OTHER -> "two"

ApplyDone ==
    /\ pc = "apply"
    /\ bundle' = "none" /\ verdict' = "none"
    /\ IF bundle = "bad"
         THEN end' = "no_bundle" /\ UNCHANGED <<ticket, done>>
         ELSE ticket' = Filed /\ done' = TRUE /\ (Bug = "applies_first" => UNCHANGED end)
    /\ IF Bug = "applies_first" THEN pc' = "cleanup" /\ UNCHANGED due
       ELSE Ends(IF bundle = "bad" THEN "no_bundle" ELSE "done")
    /\ UNCHANGED <<schedVars, turn, cancel, grant, actor, poolVars, late>>

\* An attempt fails before or after it filed the ticket or wrote the record. The
\* next attempt starts from the top.
ApplyFault ==
    /\ pc = "apply" /\ bundle = "good"
    /\ ticket' \in {ticket, Filed} /\ done' \in {done, ticket' # "none"}
    /\ IF Bug = "drops_paid_turn"
         THEN pc' = "none" /\ end' = "early"
         ELSE UNCHANGED <<pc, end>>
    /\ UNCHANGED <<schedVars, turn, cancel, turnVars, poolVars, ghosts>>

\* A worker version that cannot replay the run blocks it. The schedule's limit
\* on the run ends it, and its bundle is lost.
Stuck ==
    /\ pc \notin {"none", "stuck"}
    /\ pc' = "stuck" /\ bundle' = "none" /\ due' = FALSE
    /\ left' = IF actor THEN (IF Lives(grant) THEN "owned" ELSE "orphan") ELSE left
    /\ TurnGone
    /\ UNCHANGED <<schedVars, turn, cancel, end, verdict, room, findingVars, late>>

RunLimit ==
    /\ pc = "stuck"
    /\ pc' = "none" /\ end' = "outage"
    /\ UNCHANGED <<schedVars, turn, cancel, turnVars, poolVars, findingVars, ghosts>>

-----------------------------------------------------------------------------

Person == Pause \/ Resume \/ Cancel

Next ==
    \/ Person \/ Rollout \/ Room \/ NewFinding
    \/ Expire \/ SweepReads \/ SweepDeletes
    \/ Fire \/ SweepDone \/ PrepareSkips \/ PrepareDone
    \/ Reserved \/ Created \/ Activated \/ Placed
    \/ Committed \/ TurnFails \/ WindowEnds \/ GivesUp \/ CancelHeard
    \/ CleanupDone \/ ApplyDone \/ ApplyFault \/ Stuck \/ RunLimit

\* Each wait of the run ends: with its answer, or at its limit.
RunStep ==
    \/ SweepDone \/ PrepareSkips \/ PrepareDone
    \/ Reserved \/ Created \/ Activated \/ Placed
    \/ Committed \/ TurnFails \/ WindowEnds \/ CancelHeard
    \/ CleanupDone \/ ApplyDone \/ RunLimit

\* The schedule, the run, the grants and the sweep go on. A step that can work
\* works in the end, a run gets the worker that it waits for, and a model gives a
\* good bundle.
Spec ==
    /\ Init /\ [][Next]_vars
    /\ WF_vars(Fire) /\ WF_vars(RunStep) /\ WF_vars(Expire)
    /\ WF_vars(SweepReads /\ ~private) /\ WF_vars(SweepDeletes /\ ~private)
    /\ SF_vars(SweepDone /\ left' = "none") /\ SF_vars(PrepareDone)
    /\ SF_vars(Reserved) /\ SF_vars(Created) /\ SF_vars(Activated)
    /\ SF_vars(Room /\ room' /\ pc = "resume") /\ SF_vars(Placed)
    /\ SF_vars(Committed /\ bundle' = "good")

-----------------------------------------------------------------------------
(* Properties.                                                             *)

\* A rollout does not resume a schedule that a person paused.
PauseHolds == wish => paused = "person"

\* A cancelled pass starts no model, and no other step before its cleanup.
CancelStops ==
    /\ ~late
    /\ cancel = "heard" => pc \in {"none", "cleanup", "apply", "stuck"}

\* A run fails only for an outage that is longer than its window, or for a turn
\* without a good bundle. Each run says why it ended.
RunKept ==
    /\ end # "early"
    /\ pc = "none" /\ turn > 0 => end # "none"

\* A run that ends applied each good bundle that it paid for.
PaidIsApplied == pc = "none" => bundle # "good"

\* A finding gets one ticket and then its record. No later turn works on it.
OneTicket ==
    /\ ticket # "two"
    /\ done => ticket # "none" /\ pc \notin Setup \cup {"model"}

\* A turn keeps its grant and its actor until its model ends.
TurnKept ==
    /\ pc \in {"create", "activate"} => grant = "reserved"
    /\ pc \in {"resume", "model"} => grant = "active"
    /\ pc \in {"activate", "resume", "model"} => actor

\* A run tries to free its worker before it waits for the services of the apply,
\* and before it ends.
WorkerFreed == pc \in {"none", "apply"} => ~actor /\ grant = "none"

\* A private run tries to delete the orphan that it finds.
OrphanSwept == due => pc = "sweep"

\* Liveness: each run ends, so the schedule can fire again.
EachRunEnds == []<>(pc = "none")

\* Liveness: the finding gets its record. People who act, a schedule that is
\* paused, runs that are blocked and actors that leak stop this, if it happens
\* again and again.
Leaks == CleanupDone /\ left' # left
WorkGoesOn ==
    \/ []<>done \/ []<>(paused # "no")
    \/ []<><<Person>>_vars \/ []<><<Stuck>>_vars \/ []<><<Leaks>>_vars

\* Witness: a firing of all its turns ends after a cleanup that failed.
NoLeakyFiring == ~(pc = "none" /\ end = "done" /\ turn = MaxTurns /\ left = "orphan")

=============================================================================
