--------------------------- MODULE work_item_stop ---------------------------
(***************************************************************************)
(* An operator stop of one v2 work item (HOME-138-1), from the moment that *)
(* the run accepts it to a closed PR (../../workflows/work_item.go,        *)
(* ../../author/activities.go, ../../author/compensation.go).              *)
(*                                                                         *)
(* WorkItemWorkflow writes code, opens a PR and takes it through the merge *)
(* queue. An operator stops it with a signal, or with a /steer or /decide  *)
(* update. The run then raises the fence (work_item_generation) and closes *)
(* what the item opened on GitHub. The fence refuses each write that       *)
(* carries an older generation, also a write of a later run.               *)
(*                                                                         *)
(* One action is the end of the activity, timer or select that the run     *)
(* waits for, with the workflow code up to its next wait. Temporal runs    *)
(* that code as one workflow task, so no other step comes in between.      *)
(* README.md lists the assumptions.                                        *)
(***************************************************************************)
EXTENDS Naturals

CONSTANTS
    MaxRuns,    \* runs of the item that the dispatcher starts
    MaxFaults,  \* activities that lose an answer or meet an outage
    Bug         \* "none" or a broken protocol in StopBugs

StopBugs == {"deaf_backoff", "unread_stop", "dropped_stop", "gives_up",
             "blind_settle", "undrained_continue", "no_fence"}

ASSUME Bug \in {"none"} \cup StopBugs
ASSUME MaxRuns \in Nat \ {0} /\ MaxFaults \in Nat

VARIABLES
    \* GitHub.
    pr,         \* the item's PR: "none", "open", "merged" or "closed"
    queued,     \* the PR has a merge queue entry
    \* factory-artifacts.
    gen,        \* work_item_generation.stop_generation
    \* The current run.
    pc,         \* what the run waits for
    fence,      \* WorkItemInput.StopGeneration: each write carries it
    knows,      \* WorkItemInput.PRNumber is set
    stop,       \* an accepted stop: "signal" waits in the channel, "flag" is `stopped`
    outcome,    \* how the run ended, or "none"
    runs,
    faults,
    \* History.
    accepted,   \* an operator stop of the item was accepted, in any run
    late        \* a write started after a stop, or passed a newer fence

ghVars == <<pr, queued>>
vars == <<pr, queued, gen, pc, fence, knows, stop, outcome, runs, faults, accepted, late>>

Waits == {"admit", "author", "publish", "check", "enqueue", "backoff", "wait",
          "receipt", "fence", "settle", "done"}
Outcomes == {"none", "merged", "closed", "parked", "failed", "stopped"}

TypeOK ==
    /\ pr \in {"none", "open", "merged", "closed"} /\ queued \in BOOLEAN
    /\ gen \in 0 .. MaxRuns + MaxFaults
    /\ pc \in Waits /\ outcome \in Outcomes
    /\ fence \in 0 .. MaxRuns + MaxFaults /\ knows \in BOOLEAN
    /\ stop \in {"none", "signal", "flag"}
    /\ runs \in 1 .. MaxRuns /\ faults \in 0 .. MaxFaults
    /\ accepted \in BOOLEAN /\ late \in BOOLEAN

Init ==
    /\ pr = "none" /\ queued = FALSE /\ gen = 0
    /\ pc = "admit" /\ fence = 0 /\ knows = FALSE
    /\ stop = "none" /\ outcome = "none"
    /\ runs = 1 /\ faults = 0
    /\ accepted = FALSE /\ late = FALSE

Stopping == stop # "none"

\* The run goes on to wait for p. It first reads its channel and its flag,
\* and a stop sends it to the fence.
Go(p) ==
    /\ pc' = IF Stopping THEN "fence" ELSE p
    /\ UNCHANGED outcome

\* The run ends with outcome o. An accepted stop outlives each other end.
\* The server refuses to close a run that has an unread signal, so the last
\* read and the end are one step.
End(o) ==
    IF Stopping /\ Bug # "dropped_stop"
        THEN pc' = "fence" /\ UNCHANGED outcome
        ELSE pc' = "done" /\ outcome' = o

\* The activity compares the generation that the run sent with the fence.
Refused == gen # fence /\ Bug # "no_fence"
Refuse == stop' = "flag" /\ pc' = "fence" /\ UNCHANGED outcome

-----------------------------------------------------------------------------
(* GitHub, people and the operator.                                        *)

QueueMerges ==
    /\ queued
    /\ pr' = "merged" /\ queued' = FALSE
    /\ UNCHANGED <<gen, pc, fence, knows, stop, outcome, runs, faults, accepted, late>>

QueueRemoves ==
    /\ queued
    /\ queued' = FALSE
    /\ UNCHANGED <<pr, gen, pc, fence, knows, stop, outcome, runs, faults, accepted, late>>

PersonCloses ==
    /\ pr = "open"
    /\ pr' = "closed" /\ queued' = FALSE
    /\ UNCHANGED <<gen, pc, fence, knows, stop, outcome, runs, faults, accepted, late>>

\* The server accepts the signal, or the update handler sets the flag. A
\* closed run accepts neither, and the caller gets an error.
OperatorStops ==
    /\ pc # "done" /\ ~Stopping
    /\ stop' \in {"signal", "flag"}
    /\ accepted' = TRUE
    /\ UNCHANGED <<ghVars, gen, pc, fence, knows, outcome, runs, faults, late>>

-----------------------------------------------------------------------------
(* The run, up to its delivery loop.                                       *)

\* The run waits in a select that also reads the stop channel and the wake
\* channel of the update handlers. In "author" it cancels the turn, and the
\* turn's cleanup ends first.
StopWakes ==
    /\ pc \in {"admit", "author", "wait", "backoff"} /\ Stopping
    /\ (pc = "backoff" /\ Bug = "deaf_backoff") => stop = "signal"
    /\ pc' = "fence"
    /\ UNCHANGED <<ghVars, gen, fence, knows, stop, outcome, runs, faults, accepted, late>>

\* The blockers released the item, or they did not and the run polls again.
AdmitDone ==
    /\ pc = "admit"
    /\ \E p \in {"author", "admit"} : Go(p)
    /\ UNCHANGED <<ghVars, gen, fence, knows, stop, runs, faults, accepted, late>>

\* The author turn and its pre-push reviews ended, with a patch or without.
AuthorDone ==
    /\ pc = "author"
    /\ \E p \in {"publish", "receipt"} : Go(p)
    /\ UNCHANGED <<ghVars, gen, fence, knows, stop, runs, faults, accepted, late>>

\* The push and the PR. A run that does not have the PR number creates a PR
\* when no PR is open.
Published ==
    /\ pr' = IF pr = "none" \/ (pr # "open" /\ ~knows) THEN "open" ELSE pr
    /\ queued' = FALSE
    /\ late' = (late \/ gen # fence)

PublishDone ==
    /\ pc = "publish"
    /\ IF Refused
         THEN Refuse /\ UNCHANGED <<ghVars, knows, late>>
         ELSE Published /\ knows' = TRUE /\ Go("check") /\ UNCHANGED stop
    /\ UNCHANGED <<gen, fence, runs, faults, accepted>>

-----------------------------------------------------------------------------
(* The delivery loop. A stop can meet each branch, so the model leaves out *)
(* the reason for the branch.                                              *)

CheckDone ==
    /\ pc = "check"
    /\ \/ pr = "merged" /\ End("merged") /\ UNCHANGED late
       \/ pr = "closed" /\ End("closed") /\ UNCHANGED late
       \/ pr = "open" /\ (\E p \in {"wait", "backoff", "author", "receipt"} : Go(p))
                      /\ UNCHANGED late
       \/ /\ pr = "open" /\ ~queued
          /\ IF Bug = "unread_stop"
               THEN pc' = "enqueue" /\ UNCHANGED outcome /\ late' = (late \/ Stopping)
               ELSE Go("enqueue") /\ UNCHANGED late
    /\ UNCHANGED <<ghVars, gen, fence, knows, stop, runs, faults, accepted>>

\* The wait before a re-queue ends (waitOrStop).
BackoffDone ==
    /\ pc = "backoff"
    /\ IF Bug = "deaf_backoff" /\ stop = "flag"
         THEN pc' = "enqueue" /\ UNCHANGED outcome /\ late' = TRUE
         ELSE Go("enqueue") /\ UNCHANGED late
    /\ UNCHANGED <<ghVars, gen, fence, knows, stop, runs, faults, accepted>>

EnqueueDone ==
    /\ pc = "enqueue"
    /\ IF Refused
         THEN Refuse /\ UNCHANGED <<queued, late>>
         ELSE /\ queued' = (pr = "open")
              /\ late' = (late \/ gen # fence)
              /\ Go("wait") /\ UNCHANGED stop
    /\ UNCHANGED <<pr, gen, fence, knows, runs, faults, accepted>>

\* The next poll. The run can continue as new here. It first waits for its
\* update handlers and reads its channel, so the new run starts with the
\* same state and no stop is left behind.
PollDone ==
    /\ pc = "wait"
    /\ \/ Go("check") /\ UNCHANGED stop
       \/ /\ Bug = "undrained_continue"
          /\ pc' = "check" /\ stop' = "none" /\ UNCHANGED outcome
    /\ UNCHANGED <<ghVars, gen, fence, knows, runs, faults, accepted, late>>

\* The tracker has the receipt or the human gate, and the run hands over.
ReceiptDone ==
    /\ pc = "receipt"
    /\ End("parked")
    /\ UNCHANGED <<ghVars, gen, fence, knows, stop, runs, faults, accepted, late>>

\* An activity used all its attempts and the run fails. A write can have
\* reached GitHub before its answer was lost, so the run does not know it.
Outage ==
    /\ pc \in {"admit", "author", "publish", "check", "enqueue"}
    /\ faults < MaxFaults /\ faults' = faults + 1
    /\ \/ UNCHANGED <<ghVars, late>>
       \/ pc = "publish" /\ ~Refused /\ Published
       \/ pc = "enqueue" /\ ~Refused /\ queued' = (pr = "open")
                         /\ late' = (late \/ gen # fence) /\ UNCHANGED pr
    /\ End("failed")
    /\ UNCHANGED <<gen, fence, knows, stop, runs, accepted>>

-----------------------------------------------------------------------------
(* The stop.                                                               *)

\* RecordStopGeneration raises the fence before the run touches GitHub.
FenceDone ==
    /\ pc = "fence"
    /\ gen' = gen + 1 /\ fence' = gen + 1
    /\ pc' = "settle"
    /\ UNCHANGED <<ghVars, knows, stop, outcome, runs, faults, accepted, late>>

\* The answer is lost, or factory-artifacts is down. The run tries again,
\* and a second increment does no harm.
FenceFault ==
    /\ pc = "fence" /\ faults < MaxFaults /\ faults' = faults + 1
    /\ gen' \in {gen, gen + 1}
    /\ IF Bug = "gives_up"
         THEN pc' = "done" /\ outcome' = "failed"
         ELSE UNCHANGED <<pc, outcome>>
    /\ UNCHANGED <<ghVars, fence, knows, stop, runs, accepted, late>>

\* CompensateStop finds the PR by its number, by the recorded intents and by
\* the branch. It removes the queue entry and closes an open PR.
SettleDone ==
    /\ pc = "settle"
    /\ pr' = IF pr = "open" THEN "closed" ELSE pr
    /\ queued' = FALSE
    /\ pc' = "done" /\ outcome' = "stopped"
    /\ UNCHANGED <<gen, fence, knows, stop, runs, faults, accepted, late>>

\* A read or a write of the compensation fails, and the run tries again.
SettleFault ==
    /\ pc = "settle" /\ faults < MaxFaults /\ faults' = faults + 1
    /\ CASE Bug = "gives_up" ->
                pc' = "done" /\ outcome' = "failed" /\ UNCHANGED ghVars
         [] Bug = "blind_settle" ->
                \* The reads failed. The run closes only the PR it knows.
                /\ pr' = IF pr = "open" /\ knows THEN "closed" ELSE pr
                /\ queued' = (queued /\ ~knows)
                /\ pc' = "done" /\ outcome' = "stopped"
         [] OTHER -> UNCHANGED <<ghVars, pc, outcome>>
    /\ UNCHANGED <<gen, fence, knows, stop, runs, accepted, late>>

-----------------------------------------------------------------------------
(* The dispatcher. ALLOW_DUPLICATE_FAILED_ONLY lets it start a failed item *)
(* again. It can start a stopped item again when Temporal has deleted the  *)
(* old run (7 days). The new run starts at generation 0.                   *)

Redispatch ==
    /\ pc = "done" /\ outcome \in {"failed", "stopped"}
    /\ runs < MaxRuns /\ runs' = runs + 1
    /\ pc' = "admit" /\ fence' = 0 /\ knows' = FALSE
    /\ stop' = "none" /\ outcome' = "none"
    /\ UNCHANGED <<ghVars, gen, faults, accepted, late>>

-----------------------------------------------------------------------------

RunStep ==
    \/ StopWakes \/ AdmitDone \/ AuthorDone \/ PublishDone \/ CheckDone \/ BackoffDone
    \/ EnqueueDone \/ PollDone \/ ReceiptDone \/ FenceDone \/ SettleDone

Next ==
    \/ QueueMerges \/ QueueRemoves \/ PersonCloses \/ OperatorStops
    \/ RunStep \/ Outage \/ FenceFault \/ SettleFault \/ Redispatch

\* Activities, timers and selects end. Faults, people, the queue and the
\* dispatcher need not act.
Spec == Init /\ [][Next]_vars /\ WF_vars(RunStep)

-----------------------------------------------------------------------------
(* Properties.                                                             *)

\* No GitHub write starts after the run accepted a stop, and none passes a
\* fence that is newer than the run.
NoWriteAfterStop == ~late

\* After an accepted stop, no run of the item ends before the fence is up,
\* and none leaves an open or a queued PR.
StopSettled ==
    pc = "done" /\ accepted => gen > 0 /\ pr # "open" /\ ~queued

\* The run that accepted the stop ends as stopped, so the dispatcher does not
\* start the item again.
StopReported == pc = "done" /\ Stopping => outcome = "stopped"

\* Liveness: an accepted stop ends the run.
StopEnds == Stopping ~> pc = "done"

\* Witness: a stop closes a PR whose number the run never got (HOME-138-1).
NoUnknownPRClosed ==
    ~(outcome = "stopped" /\ pr = "closed" /\ ~knows /\ runs = 1)

=============================================================================
