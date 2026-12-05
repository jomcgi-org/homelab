----------------------------- MODULE merge_queue -----------------------------
(***************************************************************************)
(* The connector's merge-queue delivery cycle for one factory PR            *)
(* (../../dispatch/delivery.go, HOME-1513).                                 *)
(*                                                                         *)
(* The connector enqueues a green head. GitHub merges it, or removes it    *)
(* with a reason. The connector reads the reason (Engine.ejected) and      *)
(* re-queues the same head after an infrastructure removal, starts a       *)
(* rebase round after merge_conflict or invalid_merge_commit, and starts a *)
(* review round after a failed required check in the merge group. A head   *)
(* that the connector bars, and that no round changes, is surfaced: an     *)
(* alert names it.                                                         *)
(*                                                                         *)
(* Bug = "bar_head" is the protocol before HOME-1513: every removal bars   *)
(* the head and starts a review round, and a round that pushes nothing     *)
(* parks the PR with no alert. README.md lists the assumptions.            *)
(***************************************************************************)
EXTENDS Naturals

CONSTANTS
    MaxHeads,     \* bound on heads: pushes by the coder or a person
    RequeueCap,   \* re-queues of one head after infrastructure removals
    ReviewCap,    \* review rounds of the work item
    RebaseCap,    \* rebase rounds of the work item
    Bug           \* "none" or a broken protocol in MergeQueueBugs

MergeQueueBugs == {"bar_head", "conflict_only"}

ASSUME Bug \in {"none"} \cup MergeQueueBugs
ASSUME MaxHeads \in Nat \ {0} /\ RequeueCap \in Nat /\ ReviewCap \in Nat /\ RebaseCap \in Nat

Checks == {"pending", "green", "red"}
\* "conflict": GitHub reports the head as CONFLICTING. "mergecommit": the
\* branch holds a merge commit. GitHub reports it as mergeable, and the
\* REBASE merge method cannot apply it.
Defects == {"none", "conflict", "mergecommit", "stalePassingPreview", "staleWithoutPassingPreview"}
\* The connector's classes of RemovedFromMergeQueueEvent.reason
\* (queueRemovalClass). "infra": failed_checks with no failed required CI
\* check in the merge group, a timeout or another reason. "ci":
\* failed_checks with a failed required CI check in the group.
Reasons == {"infra", "ci", "conflict", "invalid"}

VARIABLES
    head,         \* the PR head, numbered
    ci,           \* the required CI check (pr-checks) on the head
    rv,           \* the factory review check on the head
    defect,       \* why the head cannot merge
    queue,        \* "in" while the head is in the merge queue
    removal,      \* the class of a removal the connector has not handled, or "none"
    barred,       \* pull_request.ejected_head_sha = head
    requeues,     \* re-queues of this head (comment/requeue outbox keys)
    round,        \* the coder round: "none", "review" or "rebase"
    reviewRounds, \* work_item.review_rounds
    rebaseRounds, \* work_item.rebase_rounds
    acted,        \* a review event on this head already started a round or hit a cap
    surfaced,     \* an alert or a cap comment hands the PR to a person
    stopped,      \* delivery stopped (issue stop, human label, closed PR)
    merged,
    enqStopped    \* history: an enqueue happened while delivery was stopped

VARIABLES grace, held

queueVars == <<head, ci, rv, defect, queue, removal, barred, requeues, round,
          reviewRounds, rebaseRounds, acted, surfaced, stopped, merged, enqStopped>>

vars == <<queueVars, grace, held>>

TypeOK ==
    /\ grace \in {"off", "waiting", "expired", "reserved", "closed"} /\ held \in BOOLEAN
    /\ head \in 1 .. MaxHeads
    /\ ci \in Checks /\ rv \in Checks
    /\ defect \in Defects
    /\ queue \in {"in", "out"}
    /\ removal \in {"none"} \cup Reasons
    /\ barred \in BOOLEAN
    /\ requeues \in 0 .. RequeueCap
    /\ round \in {"none", "review", "rebase"}
    /\ reviewRounds \in 0 .. ReviewCap
    /\ rebaseRounds \in 0 .. RebaseCap
    /\ acted \in BOOLEAN /\ surfaced \in BOOLEAN /\ stopped \in BOOLEAN
    /\ merged \in BOOLEAN /\ enqStopped \in BOOLEAN

Init ==
    /\ grace \in {"off", "waiting"} /\ held = FALSE
    /\ head = 1
    /\ ci = "pending" /\ rv = "pending"
    /\ defect = "none"
    /\ queue = "out"
    /\ removal = "none"
    /\ barred = FALSE
    /\ requeues = 0
    /\ round = "none"
    /\ reviewRounds = 0 /\ rebaseRounds = 0
    /\ acted = FALSE /\ surfaced = FALSE /\ stopped = FALSE
    /\ merged = FALSE /\ enqStopped = FALSE

Green == ci = "green" /\ rv = "green"
Live == ~stopped /\ ~merged

\* A new head: CI and review start again, and the queue drops an entry at the
\* old head (queueHeadChanged). d is the new head's defect.
NewHead(d) ==
    /\ head < MaxHeads
    /\ head' = head + 1
    /\ ci' = "pending" /\ rv' = "pending"
    /\ defect' = d
    /\ queue' = "out"
    /\ removal' = "none"
    /\ barred' = FALSE
    /\ requeues' = 0
    /\ acted' = FALSE

-----------------------------------------------------------------------------
(* Environment: CI, the reviewer, GitHub, people.                          *)

CIDone ==
    /\ ci = "pending"
    /\ ci' \in IF defect \in {"stalePassingPreview", "staleWithoutPassingPreview"} THEN {"red"} ELSE {"green", "red"}
    /\ UNCHANGED <<head, rv, defect, queue, removal, barred, requeues, round,
                   reviewRounds, rebaseRounds, acted, surfaced, stopped, merged, enqStopped>>

\* The reviewer can fail a new head, also after earlier heads passed.
ReviewDone ==
    /\ rv = "pending"
    /\ rv' \in IF defect \in {"stalePassingPreview", "staleWithoutPassingPreview"} THEN {"green"} ELSE {"green", "red"}
    /\ UNCHANGED <<head, ci, defect, queue, removal, barred, requeues, round,
                   reviewRounds, rebaseRounds, acted, surfaced, stopped, merged, enqStopped>>

\* main moves and the head now conflicts.
BaseMoves ==
    /\ ~merged /\ defect = "none"
    /\ defect' \in IF ci = "pending" /\ rv # "red" /\ ~acted /\ round = "none"
                     THEN {"conflict", "stalePassingPreview", "staleWithoutPassingPreview"} ELSE {"conflict"}
    /\ UNCHANGED <<head, ci, rv, queue, removal, barred, requeues, round,
                   reviewRounds, rebaseRounds, acted, surfaced, stopped, merged, enqStopped>>

\* main moves again while the head still conflicts. The conflict event is
\* keyed on the head and base pair (conflictEvent, HOME-1817), so the new
\* pair can start one more rebase round, within RebaseCap.
BaseMovesPastConflict ==
    /\ ~merged /\ defect = "conflict" /\ round = "none" /\ acted
    /\ acted' = FALSE
    /\ UNCHANGED <<head, ci, rv, defect, queue, removal, barred, requeues, round,
                   reviewRounds, rebaseRounds, surfaced, stopped, merged, enqStopped>>

QueueMerge ==
    /\ queue = "in" /\ defect = "none"
    /\ queue' = "out" /\ merged' = TRUE
    /\ UNCHANGED <<head, ci, rv, defect, removal, barred, requeues, round,
                   reviewRounds, rebaseRounds, acted, surfaced, stopped, enqStopped>>

\* GitHub removes the entry. A defect decides the reason; otherwise the
\* merge group failed: on a real CI failure, or on infrastructure (the
\* reviewer's rate limit on 2026-12-03, a timeout).
QueueRemove ==
    /\ queue = "in"
    /\ queue' = "out"
    /\ removal' \in CASE defect = "conflict" -> {"conflict"}
                      [] defect = "mergecommit" -> {"invalid"}
                      [] OTHER -> {"infra", "ci"}
    /\ UNCHANGED <<head, ci, rv, defect, barred, requeues, round,
                   reviewRounds, rebaseRounds, acted, surfaced, stopped, merged, enqStopped>>

\* A person pushes, which also moves a queued head out of the queue. The
\* push can bring a merge commit, as the 2026-12-04 coder pushes to #9276 did.
HumanPush ==
    /\ ~merged
    /\ \E d \in {"none", "mergecommit"} : NewHead(d)
    /\ UNCHANGED <<round, reviewRounds, rebaseRounds, surfaced, stopped, merged, enqStopped>>

\* An issue stop, a human label or a closed PR. A stop cancels the round.
Stop ==
    /\ Live
    /\ stopped' = TRUE
    /\ round' = "none"
    /\ UNCHANGED <<head, ci, rv, defect, queue, removal, barred, requeues,
                   reviewRounds, rebaseRounds, acted, surfaced, merged, enqStopped>>

-----------------------------------------------------------------------------
(* The coder's round.                                                       *)

\* A rebase round rebuilds the branch as one commit on main. A review round
\* push can still carry a merge commit.
CoderPush ==
    /\ round # "none" /\ Live
    /\ \E d \in IF round = "rebase" THEN {"none"} ELSE {"none", "mergecommit"} : NewHead(d)
    /\ round' = "none"
    /\ UNCHANGED <<reviewRounds, rebaseRounds, surfaced, stopped, merged, enqStopped>>

\* The round ends with no new commit (idleRound, after its one retry). A
\* barred or conflicting head can do nothing more on its own, so the park
\* is surfaced. Under "bar_head" the park only posts an issue comment.
CoderIdle ==
    /\ round # "none"
    /\ round' = "none"
    /\ surfaced' = (surfaced \/ (Bug # "bar_head" /\ (barred \/ defect = "conflict" \/ round = "rebase")))
    /\ UNCHANGED <<head, ci, rv, defect, queue, removal, barred, requeues,
                   reviewRounds, rebaseRounds, acted, stopped, merged, enqStopped>>

-----------------------------------------------------------------------------
(* The connector.                                                          *)

\* gateOpen: both checks green, no conflict, not barred, nothing to handle.
Enqueue ==
    /\ ~merged
    /\ ~stopped
    /\ queue = "out" /\ removal = "none" /\ round = "none"
    /\ Green /\ ~barred /\ defect # "conflict"
    /\ queue' = "in"
    /\ enqStopped' = (enqStopped \/ stopped)
    /\ UNCHANGED <<head, ci, rv, defect, removal, barred, requeues, round,
                   reviewRounds, rebaseRounds, acted, surfaced, stopped, merged>>

\* stoppedPR: a stop that arrives while the PR is queued dequeues it.
Dequeue ==
    /\ stopped /\ queue = "in"
    /\ queue' = "out"
    /\ UNCHANGED <<head, ci, rv, defect, removal, barred, requeues, round,
                   reviewRounds, rebaseRounds, acted, surfaced, stopped, merged, enqStopped>>

\* A stop wins over an unhandled removal (ejected → stopWork).
DropRemoval ==
    /\ stopped /\ removal # "none"
    /\ removal' = "none"
    /\ UNCHANGED <<head, ci, rv, defect, queue, barred, requeues, round,
                   reviewRounds, rebaseRounds, acted, surfaced, stopped, merged, enqStopped>>

\* A review round (kind "review") or a rebase round, or the cap comment
\* "waits for a person" when no round of that kind is left. alert: an alert
\* surfaces the PR as well.
StartRound(kind, alert) ==
    LET left == IF kind = "review" THEN reviewRounds < ReviewCap ELSE rebaseRounds < RebaseCap
    IN /\ round' = IF left THEN kind ELSE round
       /\ reviewRounds' = IF left /\ kind = "review" THEN reviewRounds + 1 ELSE reviewRounds
       /\ rebaseRounds' = IF left /\ kind = "rebase" THEN rebaseRounds + 1 ELSE rebaseRounds
       /\ surfaced' = (surfaced \/ ~left \/ alert)

\* requeueAfterRemoval: the same head goes back into the queue after the
\* backoff. The outbox key that counts the re-queue commits before the
\* enqueue call.
Requeue ==
    /\ Live /\ Bug # "bar_head"
    /\ removal = "infra" /\ requeues < RequeueCap /\ Green
    /\ queue' = "in"
    /\ removal' = "none"
    /\ requeues' = requeues + 1
    /\ enqStopped' = (enqStopped \/ stopped)
    /\ UNCHANGED <<head, ci, rv, defect, barred, round,
                   reviewRounds, rebaseRounds, acted, surfaced, stopped, merged>>

\* Engine.ejected for every other removal: bar the head, then a round. The
\* re-queue cap raises the alert before the round starts.
Eject ==
    /\ Live
    /\ removal # "none"
    /\ Bug = "bar_head" \/ removal # "infra" \/ requeues = RequeueCap \/ ~Green
    /\ removal' = "none"
    /\ barred' = TRUE
    /\ acted' = TRUE
    /\ StartRound(IF Bug = "bar_head" \/ removal \in {"infra", "ci"} THEN "review" ELSE "rebase",
                  Bug # "bar_head" /\ removal = "infra")
    /\ UNCHANGED <<head, ci, rv, defect, queue, requeues, stopped, merged, enqStopped>>

\* reviewEvents: a red check or a conflict on a head outside the queue
\* starts one round per head, and a conflict one per head and base.
HeadEvent ==
    /\ Live
    /\ queue = "out" /\ removal = "none" /\ round = "none" /\ ~acted
    /\ \/ defect = "conflict" /\ StartRound("rebase", FALSE)
       \/ defect # "conflict" /\ (ci = "red" \/ rv = "red") /\ StartRound(IF defect = "stalePassingPreview" /\ Bug # "conflict_only" THEN "rebase" ELSE "review", FALSE)
    /\ acted' = TRUE
    /\ UNCHANGED <<head, ci, rv, defect, queue, removal, barred, requeues, stopped, merged, enqStopped>>

-----------------------------------------------------------------------------

Connector == Enqueue \/ Dequeue \/ DropRemoval \/ Requeue \/ Eject \/ HeadEvent

QueueNext ==
    \/ CIDone \/ ReviewDone \/ BaseMoves \/ BaseMovesPastConflict \/ QueueMerge \/ QueueRemove
    \/ HumanPush \/ Stop \/ CoderPush \/ CoderIdle
    \/ Connector

\* A push restarts the timer. Reopen invalidates an outstanding reservation.
GraceEligible == stopped /\ ~merged /\ queue = "out" /\ ~held

Next ==
    \/ /\ QueueNext
       /\ UNCHANGED held
       /\ grace' = IF head' # head /\ grace \in {"expired", "reserved"}
                   THEN "waiting" ELSE grace
    \/ /\ stopped /\ ~merged /\ grace \in {"waiting", "expired", "reserved"}
       /\ held' = ~held /\ UNCHANGED <<queueVars, grace>>
    \/ /\ stopped /\ ~merged /\ grace = "waiting"
       /\ grace' = "expired" /\ UNCHANGED <<queueVars, held>>
    \/ /\ GraceEligible /\ grace = "expired"
       /\ grace' = "reserved" /\ UNCHANGED <<queueVars, held>>
    \/ /\ GraceEligible /\ grace = "reserved"
       /\ grace' = "closed" /\ UNCHANGED <<queueVars, held>>
    \/ /\ grace = "reserved"
       /\ grace' = "off" /\ UNCHANGED <<queueVars, held>>

\* The connector, CI, the reviewer, the queue and a running round all make
\* progress. People, pushes and base moves need not happen.
Fairness ==
    /\ WF_queueVars(Connector)
    /\ WF_queueVars(CIDone) /\ WF_queueVars(ReviewDone)
    /\ WF_queueVars(QueueMerge \/ QueueRemove)
    /\ WF_queueVars(CoderPush \/ CoderIdle)

Spec == Init /\ [][Next]_vars /\ Fairness

-----------------------------------------------------------------------------
(* Properties.                                                             *)

\* The re-queues of one head stay at or below the cap.
RequeueBounded == requeues <= RequeueCap

GraceCloseSafe == grace = "closed" => GraceEligible

\* No enqueue or re-queue happens while delivery is stopped.
StoppedNeverEnqueued == ~enqStopped

\* A head is in the queue only while both required checks are green on it.
QueuedHeadGreen == queue = "in" => Green

\* A silent park: a live PR is out of the queue with nothing left to act on
\* its barred head, no round runs, and nothing tells a person.
SilentPark ==
    /\ Live
    /\ queue = "out" /\ removal = "none" /\ round = "none"
    /\ barred
    /\ ~surfaced

NoSilentPark == ~SilentPark

NoStuckStalePR == ~(Live /\ defect = "stalePassingPreview" /\ ci = "red" /\ acted /\ round = "none" /\ ~surfaced)
NoRebaseWithoutPassingPreview == defect = "staleWithoutPassingPreview" => round # "rebase"

\* Liveness: a green head out of the queue is eventually queued, merged,
\* replaced, stopped or surfaced. A round that pushes nothing is no progress.
GreenHeadProgress ==
    \A h \in 1 .. MaxHeads :
        (head = h /\ Green /\ queue = "out" /\ Live)
            ~> (queue = "in" \/ merged \/ stopped \/ surfaced \/ head # h)

\* Witness: the correct protocol merges a head after re-queueing it.
NoMergeAfterRequeue == ~(merged /\ requeues > 0)

=============================================================================
