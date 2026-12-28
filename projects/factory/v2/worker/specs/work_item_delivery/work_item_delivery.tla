------------------------- MODULE work_item_delivery -------------------------
(***************************************************************************)
(* The delivery of one v2 work item, from its first author turn to a       *)
(* merged PR or a person (../../workflows/work_item.go,                    *)
(* ../../author/activities.go, ../../author/policy.go).                    *)
(*                                                                         *)
(* WorkItemWorkflow lets a reviewer read a patch, publishes it, reads the  *)
(* PR and puts it in the merge queue. Meanwhile CI, the queue, main, the   *)
(* formatter and people change the PR. The run answers each of these facts *)
(* once: it waits, queues the head, starts an author round, or gives the   *)
(* PR to a person.                                                         *)
(*                                                                         *)
(* One action is the end of the activity or timer that the run waits for,  *)
(* with the workflow code up to its next wait. Temporal runs that code as  *)
(* one workflow task. README.md lists the assumptions. The operator stop   *)
(* has its own model (../work_item_stop).                                  *)
(***************************************************************************)
EXTENDS Naturals

CONSTANTS
    MaxRounds,    \* author rounds after the first publish (author.ReviewCapState)
    MaxFixes,     \* author turns that fix a finding before one publish, one
                  \* less than author.MaxPrePushReviewRounds
    MaxRequeues,  \* re-queues of one head (author.MaxMergeQueueRequeues)
    MaxActs,      \* commits of the formatter, and commits and holds of people
    MaxMoves,     \* commits on main that conflict with the PR
    MaxFaults,    \* activities and turns that fail, or lose their answer
    Bug           \* "none" or a broken protocol in DeliveryBugs

DeliveryBugs == {
    "restarts", "rereads_removal", "landing_round", "pinned_base",
    "requeues_red", "uncapped_queue", "ignores_red", "ignores_conflict",
    "keeps_head", "blind_create", "aborts_push", "fails_poll", "fails_turn",
    "silent_park", "silent_report", "no_lease", "blind_enqueue",
    "fails_review", "blames_author", "drops_patch"}

ASSUME Bug \in {"none"} \cup DeliveryBugs
ASSUME /\ MaxRounds \in Nat /\ MaxFixes \in Nat /\ MaxRequeues \in Nat
       /\ MaxActs \in Nat /\ MaxMoves \in Nat /\ MaxFaults \in Nat

VARIABLES
    \* GitHub.
    open,      \* the item has a PR
    checks,    \* the required checks on the PR's head
    main,      \* commits on main that conflict with an older base
    onto,      \* the part of main that the head has
    person,    \* the branch has a commit of a person
    hold,      \* "asked": a writer asked for changes on this head
               \* "person": only a person can move the PR
    queue,     \* "in": the PR has an entry
               \* "landing": the entry is gone, and the merge does not show yet
    removal,   \* why the queue removed this head, until the run answers it
    \* The run.
    pc,        \* what the run waits for
    flawed,    \* a review of the patch before the push has a finding
    fixes,     \* author turns that answered such a finding, for one publish
    known,     \* the run has the PR's head in its state
    numbered,  \* the run has the PR's number in its state
    landed,    \* the head is the commit of a publish whose answer was lost
    base,      \* WorkItemInput.BaseSHA: the part of main that a turn starts from
    rounds,
    requeues,
    outcome,   \* how the run ended, or "none"
    \* Budgets of the environment.
    acts,
    faults,
    \* History (Record).
    wasted,    \* a round started and the head had nothing for it to answer
    futile,    \* a head that failed CI in the queue went back to the queue
    idle,      \* the run waited for a PR that only the run could move
    lost,      \* a push removed a commit of a person
    dropped    \* the run had a patch, and ended before its publish

ghVars == <<open, checks, main, onto, person, hold, queue, removal>>
patchVars == <<flawed, fixes>>
runVars == <<patchVars, pc, known, numbered, landed, base, rounds, requeues, outcome>>
vars == <<ghVars, runVars, acts, faults, wasted, futile, idle, lost, dropped>>

Waits == {"author", "review", "publish", "check", "enqueue", "backoff", "wait", "report", "done"}
Outcomes == {"none", "merged", "surfaced", "parked", "retry", "failed"}

TypeOK ==
    /\ open \in BOOLEAN /\ person \in BOOLEAN
    /\ checks \in {"pending", "green", "red"}
    /\ main \in 0 .. MaxMoves /\ onto \in 0 .. main /\ base \in 0 .. main
    /\ hold \in {"none", "asked", "person"}
    /\ queue \in {"out", "in", "landing", "merged"}
    /\ removal \in {"none", "infra", "ci", "conflict", "manual"}
    /\ pc \in Waits /\ outcome \in Outcomes
    /\ known \in BOOLEAN /\ numbered \in BOOLEAN /\ landed \in BOOLEAN
    /\ flawed \in BOOLEAN /\ fixes \in 0 .. MaxFixes
    /\ rounds \in 0 .. MaxRounds /\ requeues \in 0 .. MaxRequeues
    /\ acts \in 0 .. MaxActs /\ faults \in 0 .. MaxFaults
    /\ wasted \in BOOLEAN /\ futile \in BOOLEAN /\ idle \in BOOLEAN /\ lost \in BOOLEAN
    /\ dropped \in BOOLEAN

Init ==
    /\ open = FALSE /\ checks = "pending" /\ main = 0 /\ onto = 0
    /\ person = FALSE /\ hold = "none" /\ queue = "out" /\ removal = "none"
    /\ pc = "author" /\ known = FALSE /\ numbered = FALSE /\ landed = FALSE
    /\ flawed = FALSE /\ fixes = 0
    /\ base = 0 /\ rounds = 0 /\ requeues = 0 /\ outcome = "none"
    /\ acts = 0 /\ faults = 0
    /\ wasted = FALSE /\ futile = FALSE /\ idle = FALSE /\ lost = FALSE /\ dropped = FALSE

Conflict == onto < main

\* The checks of a new head start again. The writer of a request for changes
\* made it on an older head, and must look again.
NewHead ==
    /\ checks' = "pending"
    /\ hold' = IF hold = "asked" THEN "person" ELSE hold

-----------------------------------------------------------------------------
(* GitHub, CI and people.                                                  *)

ChecksEnd ==
    /\ open /\ checks = "pending"
    /\ checks' \in {"green", "red"}
    /\ UNCHANGED <<open, main, onto, person, hold, queue, removal, runVars, acts, faults>>

MainMoves ==
    /\ main < MaxMoves /\ queue \in {"out", "in"}
    /\ main' = main + 1
    /\ UNCHANGED <<open, checks, onto, person, hold, queue, removal, runVars, acts, faults>>

\* The entry goes with the removal reason "merged". The merge shows later.
QueueMerges ==
    /\ queue = "in" /\ ~Conflict
    /\ queue' = "landing"
    /\ UNCHANGED <<open, checks, main, onto, person, hold, removal, runVars, acts, faults>>

MergeShows ==
    /\ queue = "landing"
    /\ queue' = "merged"
    /\ UNCHANGED <<open, checks, main, onto, person, hold, removal, runVars, acts, faults>>

\* "ci": pr-checks failed on the merge of the head and main. "infra": the
\* removal says nothing about the head. "manual": a person removed the PR.
QueueRemoves ==
    /\ queue = "in"
    /\ queue' = "out"
    /\ removal' \in IF Conflict THEN {"conflict"} ELSE {"infra", "ci", "manual"}
    /\ UNCHANGED <<open, checks, main, onto, person, hold, runVars, acts, faults>>

\* The formatter or a person pushes a commit. GitHub drops the queue entry,
\* and that removal is about the older head. A person can also bring the
\* branch up to date.
OthersPush ==
    /\ open /\ queue \in {"out", "in"}
    /\ acts < MaxActs /\ acts' = acts + 1
    /\ NewHead
    /\ \/ UNCHANGED <<person, onto>>
       \/ person' = TRUE /\ onto' \in {onto, main}
    /\ queue' = "out" /\ removal' = "none"
    /\ known' = FALSE /\ landed' = FALSE
    /\ UNCHANGED <<open, main, patchVars, pc, numbered, base, rounds, requeues, outcome, faults>>

\* A request on this head needs an answer. A draft, a human gate, a missing
\* report or a request on an older head keeps the PR out of the queue.
PersonHolds ==
    /\ open /\ queue = "out" /\ hold = "none"
    /\ acts < MaxActs /\ acts' = acts + 1
    /\ hold' \in {"asked", "person"}
    /\ UNCHANGED <<open, checks, main, onto, person, queue, removal, runVars, faults>>

PersonReleases ==
    /\ hold # "none"
    /\ hold' = "none"
    /\ UNCHANGED <<open, checks, main, onto, person, queue, removal, runVars, acts, faults>>

-----------------------------------------------------------------------------
(* The author turn, and the review of its patch before the push. The       *)
(* review after the push is the gate (../../workflows/pr_review.go), so    *)
(* the run publishes a patch when it has no finding to fix.                *)

End(o) == pc' = "done" /\ outcome' = o

Publishes == pc' = "publish" /\ flawed' = FALSE /\ fixes' = 0 /\ UNCHANGED outcome

\* The run has the patch of an earlier turn, which a turn had to make better.
HasPatch == fixes > 0 /\ Bug # "drops_patch"

\* The turn made a patch, or it did not. A later round without a patch leaves
\* the PR as it was, so a person must look at it.
AuthorDone ==
    /\ pc = "author"
    /\ \/ pc' = "review" /\ flawed' \in BOOLEAN /\ UNCHANGED <<fixes, outcome>>
       \/ IF HasPatch THEN Publishes
          ELSE /\ IF numbered /\ Bug # "silent_park"
                    THEN pc' = "report" /\ UNCHANGED outcome
                    ELSE End("parked")
               /\ UNCHANGED patchVars
    /\ UNCHANGED <<ghVars, known, numbered, landed, base, rounds, requeues, acts, faults>>

\* The author answers a finding, until no turn is left for this publish.
ReviewDone ==
    /\ pc = "review"
    /\ IF flawed /\ fixes < MaxFixes
         THEN pc' = "author" /\ flawed' = FALSE /\ fixes' = fixes + 1 /\ UNCHANGED outcome
         ELSE Publishes
    /\ UNCHANGED <<ghVars, known, numbered, landed, base, rounds, requeues, acts, faults>>

\* The review got no worker, its turn failed, or it left no complete report.
ReviewFault ==
    /\ pc = "review" /\ faults < MaxFaults /\ faults' = faults + 1
    /\ CASE Bug = "fails_review" ->
              End("failed") /\ UNCHANGED patchVars
         [] Bug = "blames_author" /\ fixes < MaxFixes ->
              pc' = "author" /\ fixes' = fixes + 1 /\ UNCHANGED <<flawed, outcome>>
         [] OTHER ->
              Publishes
    /\ UNCHANGED <<ghVars, known, numbered, landed, base, rounds, requeues, acts>>

\* A turn, or the publish of its patch, that can fail the run in a later round.
OrFails(p) == IF Bug = "fails_turn" /\ numbered THEN End("failed") ELSE pc' = p /\ UNCHANGED outcome

\* The turn failed. Before the first patch the dispatcher starts the item
\* again. Later the run waits and reads its PR again, and the same fact starts
\* the next round.
AuthorFault ==
    /\ pc = "author" /\ faults < MaxFaults /\ faults' = faults + 1
    /\ IF HasPatch THEN Publishes
       ELSE /\ IF numbered THEN OrFails("wait") ELSE End("retry")
            /\ UNCHANGED patchVars
    /\ UNCHANGED <<ghVars, known, numbered, landed, base, rounds, requeues, acts>>

-----------------------------------------------------------------------------
(* The publish: a push with a lease on the head that the run knows, then   *)
(* the PR. An attempt can run again after a lost answer.                   *)

\* Another writer pushed after the run read the head, so the lease fails.
Beaten == numbered /\ ~known /\ ~landed /\ Bug # "no_lease"

\* The run does not know the PR, because the answer of its create was lost.
\* The activity finds the PR on the branch. It does not push over a person.
Held == open /\ ~numbered /\ person

Push ==
    IF landed
      THEN UNCHANGED <<checks, hold, onto, person, queue, removal>>
      ELSE NewHead /\ onto' = base /\ person' = FALSE /\ queue' = "out" /\ removal' = "none"

PublishDone ==
    /\ pc = "publish"
    /\ CASE Beaten ->
              /\ pc' = "check"
              /\ UNCHANGED <<ghVars, known, numbered, landed, requeues, outcome>>
         [] Held ->
              /\ pc' = "report" /\ numbered' = TRUE
              /\ UNCHANGED <<ghVars, known, landed, requeues, outcome>>
         [] open /\ ~numbered /\ Bug = "blind_create" ->
              /\ End("failed")
              /\ UNCHANGED <<ghVars, known, numbered, landed, requeues>>
         [] OTHER ->
              /\ Push /\ open' = TRUE
              /\ numbered' = TRUE /\ known' = TRUE /\ landed' = FALSE /\ requeues' = 0
              /\ pc' = "check"
              /\ UNCHANGED <<main, outcome>>
    /\ UNCHANGED <<patchVars, base, rounds, acts, faults>>

\* The push guard refuses the patch and gives no reason, so a person must look.
PublishRefused ==
    /\ pc = "publish" /\ ~landed /\ ~Beaten /\ (numbered \/ ~open)
    /\ OrFails("report")
    /\ UNCHANGED <<ghVars, patchVars, known, numbered, landed, base, rounds, requeues, acts, faults>>

\* An attempt fails before the push, after the push, or after the create. The
\* run tries again until the outage window ends.
PublishFault ==
    /\ pc = "publish" /\ faults < MaxFaults /\ faults' = faults + 1
    /\ \/ UNCHANGED <<ghVars, landed, pc, outcome>>
       \/ /\ ~Beaten /\ ~Held
          /\ Push /\ landed' = TRUE /\ open' \in {open, TRUE}
          /\ IF Bug = "aborts_push" THEN End("failed") ELSE UNCHANGED <<pc, outcome>>
          /\ UNCHANGED main
    /\ UNCHANGED <<patchVars, known, numbered, base, rounds, requeues, acts>>

-----------------------------------------------------------------------------
(* The delivery loop.                                                      *)

Go(p) == pc' = p /\ UNCHANGED <<base, rounds, outcome>>

\* Another author round, which starts from main as part b of it. A person
\* decides at the cap, and when the round would push over a commit of a person.
Round(b, capped) ==
    IF person \/ (rounds >= MaxRounds /\ capped)
      THEN Go("report")
      ELSE pc' = "author" /\ rounds' = rounds + 1 /\ base' = b /\ UNCHANGED outcome

\* CheckDeliveryStatus reads the PR, and the run answers what it read. The
\* order is the order of the cases in the activity.
CheckDone ==
    /\ pc = "check"
    /\ known' = (known \/ Bug # "keeps_head") /\ landed' = FALSE
    /\ CASE queue = "merged" ->
              Go("report")
         [] queue = "landing" /\ Bug = "landing_round" ->
              Round(base, TRUE)
         [] queue \in {"in", "landing"} ->
              Go("wait")
         [] Conflict /\ Bug = "ignores_conflict" ->
              Go("wait")
         [] Conflict ->
              Round(IF Bug = "pinned_base" THEN base ELSE main, TRUE)
         [] checks = "red" ->
              IF Bug = "ignores_red" THEN Go("wait") ELSE Round(base, TRUE)
         [] hold = "asked" ->
              Round(base, TRUE)
         [] hold = "person" \/ checks = "pending" ->
              Go("wait")
         \* From here the head is green, and nothing holds it.
         [] removal = "infra" \/ (removal = "ci" /\ Bug = "requeues_red") ->
              Go(IF requeues < MaxRequeues THEN "backoff" ELSE "report")
         [] removal = "ci" ->
              Round(IF Bug = "pinned_base" THEN base ELSE main, Bug # "uncapped_queue")
         [] removal = "manual" ->
              Round(base, Bug # "uncapped_queue")
         [] OTHER ->
              Go("enqueue")
    /\ IF pc' = "backoff"
         THEN requeues' = requeues + 1 /\ removal' = "none"
         ELSE requeues' = (IF known THEN requeues ELSE 0) /\ UNCHANGED removal
    /\ UNCHANGED <<open, checks, main, onto, person, hold, queue, patchVars, numbered, acts, faults>>

\* GitHub shows the last removal of a PR for ever. A run that does not keep
\* the time of its last answer reads the removal of an older head again.
RereadsRemoval ==
    /\ Bug = "rereads_removal"
    /\ pc = "check" /\ queue = "out" /\ rounds > 0 /\ rounds < MaxRounds
    /\ pc' = "author" /\ rounds' = rounds + 1
    /\ UNCHANGED <<ghVars, patchVars, known, numbered, landed, base, requeues, outcome, acts, faults>>

\* The read failed, or GitHub did not compute the merge state yet. The run
\* waits and reads again.
CheckFault ==
    /\ pc = "check" /\ faults < MaxFaults /\ faults' = faults + 1
    /\ IF Bug = "fails_poll" THEN End("failed") ELSE UNCHANGED <<pc, outcome>>
    /\ UNCHANGED <<ghVars, patchVars, known, numbered, landed, base, rounds, requeues, acts>>

BackoffDone ==
    /\ pc = "backoff"
    /\ Go("enqueue")
    /\ UNCHANGED <<ghVars, patchVars, known, numbered, landed, requeues, acts, faults>>

\* The activity reads the PR again and names the head. It queues only a head
\* that is still ready.
Ready == known /\ checks = "green" /\ hold = "none" /\ removal = "none"
Accepted == queue = "out" /\ ~Conflict /\ (Ready \/ Bug = "blind_enqueue")

EnqueueDone ==
    /\ pc = "enqueue"
    /\ queue' = IF Accepted THEN "in" ELSE queue
    /\ IF Bug = "keeps_head" /\ ~known THEN End("failed") ELSE pc' = "wait" /\ UNCHANGED outcome
    /\ UNCHANGED <<open, checks, main, onto, person, hold, removal, patchVars,
                   known, numbered, landed, base, rounds, requeues, acts, faults>>

\* The next attempt reads the PR again, so it sees an entry whose answer was
\* lost, and the removal of that entry.
EnqueueFault ==
    /\ pc = "enqueue" /\ faults < MaxFaults /\ faults' = faults + 1
    /\ queue' \in {queue, IF Accepted THEN "in" ELSE queue}
    /\ UNCHANGED <<open, checks, main, onto, person, hold, removal, runVars, acts>>

\* The next poll. The run can continue as new here, and the new run starts
\* with the same state.
PollDone ==
    /\ pc = "wait"
    /\ \/ Go("check")
       \/ Bug = "restarts" /\ Go("author")
    /\ UNCHANGED <<ghVars, patchVars, known, numbered, landed, requeues, acts, faults>>

\* The tracker has the end of the item, and the run ends: Done for a merged PR,
\* or a human gate.
ReportDone ==
    /\ pc = "report"
    /\ End(IF queue = "merged" THEN "merged" ELSE "surfaced")
    /\ UNCHANGED <<ghVars, patchVars, known, numbered, landed, base, rounds, requeues, acts, faults>>

ReportFault ==
    /\ pc = "report" /\ faults < MaxFaults /\ faults' = faults + 1
    /\ IF Bug = "silent_report" THEN End("parked") ELSE UNCHANGED <<pc, outcome>>
    /\ UNCHANGED <<ghVars, patchVars, known, numbered, landed, base, rounds, requeues, acts>>

-----------------------------------------------------------------------------
(* History. It comes from GitHub's state and the step, and never from the  *)
(* case that the run took.                                                 *)

\* A fact about the patch, or about the PR's head, that only a new commit can
\* answer. The answer to a conflict, and to a merge with main that failed CI,
\* starts from the current main.
Cause ==
    CASE pc = "review" -> flawed
      [] pc # "review" /\ Conflict -> base' = main
      [] OTHER -> \/ checks = "red" \/ hold = "asked" \/ removal = "manual"
                  \/ removal = "ci" /\ base' = main

\* CI, the queue, GitHub or a person has the PR.
Owned == queue # "out" \/ checks = "pending" \/ hold = "person"

Record ==
    /\ wasted' = (wasted \/ (pc # "author" /\ pc' = "author" /\ ~Cause))
    /\ futile' = (futile \/ (removal = "ci" /\
         \/ pc = "check" /\ pc' \in {"backoff", "enqueue"}
         \/ queue = "out" /\ queue' = "in"))
    /\ idle' = (idle \/ (pc = "check" /\ pc' = "wait" /\ faults' = faults /\ ~Owned))
    /\ lost' = (lost \/ (person /\ ~person'))
    /\ dropped' = (dropped \/ (pc' = "done" /\
         (pc \in {"review", "publish"} \/ (pc = "author" /\ fixes > 0))))

-----------------------------------------------------------------------------

QueueActs == QueueMerges \/ QueueRemoves
RunStep ==
    \/ AuthorDone \/ ReviewDone \/ PublishDone \/ CheckDone \/ BackoffDone
    \/ EnqueueDone \/ PollDone \/ ReportDone

Next ==
    /\ \/ ChecksEnd \/ MainMoves \/ QueueActs \/ MergeShows \/ OthersPush
       \/ PersonHolds \/ PersonReleases
       \/ RunStep \/ RereadsRemoval \/ PublishRefused
       \/ AuthorFault \/ ReviewFault \/ PublishFault \/ CheckFault
       \/ EnqueueFault \/ ReportFault
    /\ Record

\* The run, CI and the queue go on, and a person releases a hold in the end.
\* Faults, commits, new holds and main need not act.
Spec ==
    /\ Init /\ [][Next]_vars
    /\ WF_vars(RunStep /\ Record) /\ WF_vars(ChecksEnd /\ Record)
    /\ WF_vars(QueueActs /\ Record) /\ WF_vars(MergeShows /\ Record)
    /\ WF_vars(PersonReleases /\ Record)

-----------------------------------------------------------------------------
(* Properties.                                                             *)

\* Each author turn answers a finding of the review before the push, or a fact
\* about the PR's head that no round has answered.
RoundHasCause == ~wasted

\* A head that failed CI in the queue does not go back to the queue.
NoFutileRequeue == ~futile

\* A read of the PR ends in a wait only while CI, the queue, GitHub or a
\* person has the PR.
WaitHasOwner == ~idle

\* A person gets the PR instead of one more round.
RoundsBounded == rounds <= MaxRounds

\* The tracker has a human gate for an open PR that the run leaves, and Done for
\* a merged one.
EndIsKnown == pc = "done" /\ open => outcome = IF queue = "merged" THEN "merged" ELSE "surfaced"

\* An outage, a lost answer, a failed later round or a moved head does not end
\* the run, and the run publishes each patch that it has.
RunSurvives == outcome # "failed" /\ ~dropped

\* No push removes a commit of a person.
NoLostCommit == ~lost

\* The queue has only a head that the run read as ready.
QueuedIsReady == queue = "in" => checks = "green" /\ hold = "none" /\ removal = "none"

\* Liveness: each run ends.
RunEnds == <>(pc = "done")

\* Witness: a PR merges after an author round and a re-queue.
NoRepairedMerge == ~(outcome = "merged" /\ rounds > 0 /\ requeues > 0)

=============================================================================
