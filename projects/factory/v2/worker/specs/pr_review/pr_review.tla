----------------------------- MODULE pr_review -----------------------------
(***************************************************************************)
(* The review of one PR by Factory v2, from its first webhook to its close *)
(* (../../workflows/pr_review.go, ../../review/activities.go).             *)
(*                                                                         *)
(* PRReviewWorkflow reads the PR, buys a model turn when no stored review  *)
(* fits the PR's head and input, and publishes the factory review check.   *)
(* Meanwhile people and CI change the PR. Webhooks and a reconcile pass    *)
(* wake the run.                                                           *)
(*                                                                         *)
(* One action is the end of what the run waits for, with the workflow code *)
(* up to its next wait. Temporal runs that code as one workflow task. The  *)
(* model names no commit: each value is about the PR's present head and    *)
(* input, so it covers any number of pushes, edits, webhooks and faults.   *)
(* README.md lists the assumptions.                                        *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS
    MaxTries,   \* model turns for one input that give no report (maxReviewTries)
    MaxLate,    \* webhooks that are on the way at one time
    Bug         \* "none" or a broken protocol in ReviewBugs

ReviewBugs == {
    "fails_outage", "unbounded_turns", "silent_end", "drops_input",
    "stages_newer_input", "hold_rereviews", "misses_review", "forgets_turn",
    "forgets_model", "opens_gate", "late_hold", "blames_author", "stale_head",
    "sticky_close", "undrained_end", "polls_ci_only", "leaks_slot", "misses_group",
    "late_group", "skips_ci", "trusts_record", "skips_goal"}

ASSUME Bug \in {"none"} \cup ReviewBugs
ASSUME MaxTries \in Nat \ {0} /\ MaxLate \in Nat \ {0}

VARIABLES
    \* GitHub.
    pr,        \* "open", "draft" or "closed"
    hold,      \* the PR needs an approval of a person on this head
    green,     \* the required checks passed on this head
    attested,  \* factory-artifacts has a candidate_ci_v1 record of this head: the
               \* CI attester ran pr-checks for it before the push (RFC 5)
    check,     \* the factory review check on this head
               \* "old", "old_pass": it is about an earlier input
    group,     \* the PR's merge group: "waits" for its check, "passes" or "fails"
    \* What wakes the run.
    wire,      \* webhooks on the way
    tick,      \* the reconcile pass read the PR after its last change, and its
               \* signal is on the way
    \* factory-artifacts.
    saved,     \* the stored review of this head and input
    slot,      \* the turn has a row in the review admission
    \* The run.
    pc,        \* what the run waits for. "none": no run
    known,     \* the run has the PR's present head
    dirty,     \* the run must read the PR again
    behind,    \* the PR changed after the run's last read
    queued,    \* the run has the commit of the present merge group
    on,        \* the input of the turn, or of the review that the run has
    result,    \* the result of that turn or review
    tries,     \* turns without a report for this input
    \* History.
    truth,     \* the first accepted review of this head and input
    unheard,   \* what lost its webhook: a change of the "pr" after the run's last
               \* read, or a "group" that no tick named since. A read of the PR
               \* does not show its merge group
    again,     \* a turn started for an input that has a review
    cut,       \* a stale webhook cancelled the turn of the present head
    goal,      \* the goal turn of this head and digest, or "off" without a list
    goalTries, \* invalid answers for this goal input
    unearned   \* the verdicts that the run published without a cause

ghVars == <<pr, hold, green, attested, check, group>>
wakeVars == <<wire, tick>>
storeVars == <<saved, slot>>
runVars == <<pc, known, dirty, behind, queued, on, result, tries>>
ghosts == <<truth, unheard, again, cut, unearned>>
goalVars == <<goal, goalTries>>
vars == <<ghVars, wakeVars, storeVars, runVars, ghosts, goalVars>>

\* "defects": the reviewer found a defect, or one of its model runs shows a
\* violation. "partial": the bundle does not prove a complete review. "awaits":
\* no review, because the run waits for the required checks (LastVerdict).
Reviews == {"clean", "defects"}
Webhooks == {"head", "stale", "event", "close", "group", "old_group"}

\* The merge queue takes a PR with one of these checks.
Passing == {"pass", "old_pass"}

TypeOK ==
    /\ pr \in {"open", "draft", "closed"}
    /\ hold \in BOOLEAN /\ green \in BOOLEAN /\ attested \in BOOLEAN
    /\ check \in {"none", "old", "changes", "gate", "ci", "no_report"} \cup Passing
    /\ group \in {"none", "waits", "passes", "fails"}
    /\ wire \subseteq Webhooks /\ tick \in BOOLEAN
    /\ saved \in {"none", "held"} \cup Reviews /\ slot \in BOOLEAN
    /\ pc \in {"none", "loop", "prepare", "gate", "slot", "model", "goal_slot", "goal_model", "publish", "ends"}
    /\ known \in BOOLEAN /\ dirty \in BOOLEAN /\ behind \in BOOLEAN /\ queued \in BOOLEAN
    /\ on \in {"none", "present", "old", "unkeyed"}
    /\ result \in {"none", "partial", "no_report", "awaits"} \cup Reviews
    /\ goal \in {"off", "need", "stale", "partial", "met", "unmet", "no_report"}
    /\ goalTries \in 0 .. MaxTries
    /\ tries \in 0 .. MaxTries + 1
    /\ truth \in {"none"} \cup Reviews
    /\ unheard \subseteq {"pr", "group"} /\ again \in BOOLEAN /\ cut \in BOOLEAN
    /\ unearned \subseteq {"pass", "changes"}

BaseInit ==
    /\ pr = "open" /\ hold \in BOOLEAN /\ green = FALSE /\ attested \in BOOLEAN
    /\ check = "none" /\ group = "none"
    /\ wire = {"head"} /\ tick = FALSE
    /\ saved = "none" /\ slot = FALSE
    /\ pc = "none" /\ known = FALSE /\ dirty = FALSE /\ behind = FALSE /\ queued = FALSE
    /\ on = "none" /\ result = "none" /\ tries = 0
    /\ truth = "none" /\ unheard = {} /\ again = FALSE /\ cut = FALSE /\ unearned = {}

-----------------------------------------------------------------------------
Init == BaseInit /\ goal = "off" /\ goalTries = 0

(* GitHub, people and CI. A change of the PR sends a webhook, and the      *)
(* webhook can get lost, or come late.                                     *)

\* sent and lost are the earlier webhooks that still matter after the change.
Webhook(kind, sent, lost) ==
    \/ wire' = sent \cup {kind} /\ unheard' = lost
    \/ wire' = sent /\ unheard' = lost \cup {IF kind = "group" THEN "group" ELSE "pr"}

\* GitHub shows the time of the last change. A tick from before it is out of
\* date, and the model drops it.
Changed == tick' = FALSE /\ behind' = (pc # "none")

\* What the run and the store have is about an older input now. Outside a round
\* the run has no use for it.
NewInput ==
    /\ saved' = "none" /\ truth' = "none" /\ tries' = 0
    /\ IF pc \in {"gate", "slot", "model", "goal_slot", "goal_model", "publish"}
         THEN on' = "old" /\ UNCHANGED result
         ELSE on' = "none" /\ result' = "none"

\* The PR leaves the merge queue. The end of the group sends a webhook, and the
\* group's request can still come late.
LeavesQueue(w) == IF group = "none" THEN w ELSE (w \ {"group"}) \cup {"old_group"}

\* A record is about one commit, so the next head has its own record or none.
Push ==
    /\ pr # "closed"
    /\ green' = FALSE /\ attested' \in BOOLEAN /\ hold' \in BOOLEAN /\ check' = "none"
    /\ group' = "none" /\ queued' = FALSE
    /\ known' = FALSE /\ NewInput /\ Changed
    /\ Webhook("head", LeavesQueue(IF "head" \notin wire THEN wire
                         ELSE (wire \ {"head"}) \cup IF known THEN {"stale"} ELSE {}),
               unheard \ {"group"})
    /\ UNCHANGED <<pr, slot, pc, dirty, again, cut, unearned>>

\* A check stays on its head when the input of the review changes.
Aged(c) == IF c = "none" THEN "none" ELSE IF c \in Passing THEN "old_pass" ELSE "old"

\* A person changes the title or the body, or a trusted person comments.
Edit ==
    /\ pr # "closed"
    /\ check' = Aged(check)
    /\ NewInput /\ Changed /\ Webhook("event", wire, unheard)
    /\ UNCHANGED <<pr, hold, green, attested, group, slot, pc, known, dirty, queued, again, cut, unearned>>

\* A person approves the head, or withdraws the approval, or a label holds it.
Holds ==
    /\ pr # "closed"
    /\ hold' = ~hold
    /\ Changed /\ Webhook("event", wire, unheard)
    /\ UNCHANGED <<pr, green, attested, check, group, storeVars, pc, known, dirty, queued, on, result, tries,
                   truth, again, cut, unearned>>

\* A person makes the PR a draft or ready, closes it, or opens it again.
Moves ==
    /\ pr' \in {"open", "draft", "closed"} \ {pr} /\ (pr = "closed" => pr' = "open")
    /\ group' = "none" /\ queued' = FALSE
    /\ Changed
    /\ Webhook(IF pr' = "closed" THEN "close" ELSE IF pr = "closed" THEN "head" ELSE "event",
               LeavesQueue(wire), unheard \ {"group"})
    /\ UNCHANGED <<hold, green, attested, check, storeVars, pc, known, dirty, on, result, tries,
                   truth, again, cut, unearned>>

\* The end of the checks is no change of the PR, so the reconcile pass does not
\* show it. The run does not look for a record after that.
ChecksPass ==
    /\ pr # "closed" /\ ~green
    /\ green' = TRUE /\ attested' = FALSE
    /\ Webhook("event", wire, unheard)
    /\ UNCHANGED <<pr, hold, check, group, tick, storeVars, runVars, truth, again, cut, unearned>>

\* The merge queue tests the PR on top of main, and asks for its check there. A
\* tick from before that does not name the group. The queue ends a group at any
\* time.
GroupStarts ==
    /\ pr = "open" /\ check \in Passing /\ group = "none"
    /\ group' = "waits" /\ tick' = FALSE /\ Webhook("group", wire, unheard)
    /\ UNCHANGED <<pr, hold, green, attested, check, storeVars, runVars, truth, again, cut, unearned>>

GroupEnds ==
    /\ group # "none"
    /\ group' = "none" /\ queued' = FALSE /\ wire' = LeavesQueue(wire)
    /\ unheard' = unheard \ {"group"}
    /\ UNCHANGED <<pr, hold, green, attested, check, tick, storeVars, pc, known, dirty, behind, on, result, tries,
                   truth, again, cut, unearned>>

\* The reconcile pass reads each open PR and its merge group every 10 minutes.
Tick ==
    /\ pr # "closed" /\ ~tick
    /\ tick' = TRUE
    /\ UNCHANGED <<ghVars, wire, storeVars, runVars, ghosts>>

-----------------------------------------------------------------------------
(* The run hears its signals.                                              *)

End ==
    /\ pc' = "none" /\ known' = FALSE /\ dirty' = FALSE /\ behind' = FALSE /\ queued' = FALSE
    /\ on' = "none" /\ result' = "none"

\* The run keeps the result of a turn that ended, for each later round.
Keeps ==
    IF on = "present" /\ result \in Reviews \cup {"partial"} /\ Bug # "forgets_turn"
      THEN UNCHANGED <<on, result>>
      ELSE on' = "none" /\ result' = "none"

\* The next round starts from the top of the loop.
Again == pc' = "loop" /\ dirty' = TRUE /\ Keeps

\* The tick names a merge group that has no check.
TickNames(t) == t /\ group = "waits" /\ Bug # "misses_group"

\* The run answers each merge group that it heard of. The webhook of an old group
\* can come late, so it does not remove the present one.
HearsGroup(S, t) ==
    LET heard == "group" \in S \/ TickNames(t)
    IN queued' \in IF "old_group" \in S /\ Bug = "late_group" THEN {FALSE, heard} ELSE {queued \/ heard}

\* A tick wakes the run when it does not know the head, while the run waits for CI
\* on an open PR, and when the PR changed after the last read.
TickWakes ==
    \/ ~known
    \/ (check = "ci" \/ result = "awaits") /\ pr = "open"
    \/ behind /\ Bug # "polls_ci_only"

\* One drain takes all signals that arrived. The run asks GitHub what they
\* mean, so it needs no order between them. A new run knows only what
\* factory-artifacts has.
Loop ==
    /\ pc \in {"none", "loop"}
    /\ \E S \in SUBSET wire, t \in {FALSE, tick} :
         /\ S # {} \/ t \/ dirty
         /\ wire' = wire \ S /\ tick' = (tick /\ ~t)
         /\ unheard' = IF t THEN {} ELSE unheard
         /\ IF "close" \in S /\ Bug = "sticky_close"
              THEN End
              ELSE /\ pc' = IF dirty \/ pc = "none" \/ S # {} \/ TickNames(t) \/ (t /\ TickWakes)
                              THEN "prepare" ELSE "loop"
                   /\ dirty' = FALSE
                   /\ known' = (known \/ "head" \in S \/ t)
                   /\ HearsGroup(S, t)
                   /\ UNCHANGED <<behind, on, result>>
    /\ tries' = IF pc = "none" THEN 0 ELSE tries
    /\ truth' = IF pc = "none" /\ saved = "none" THEN "none" ELSE truth
    /\ UNCHANGED <<ghVars, storeVars, again, cut, unearned>>

\* The run releases the slot and the actor of its turn. The admission never
\* drops a row that waits, so the run tries until the row is gone.
FreesSlot == slot' \in IF Bug = "leaks_slot" THEN BOOLEAN ELSE {FALSE}

\* The PR, or the merge group that the run knows, has a check that passes.
RunPasses(knowsGroup) == check \in Passing \/ (knowsGroup /\ group = "passes")
MustClose(knowsGroup) == hold /\ pr # "closed" /\ RunPasses(knowsGroup)

\* A check that passes fails when the PR needs a person now.
ClosesGate(knowsGroup) ==
    IF MustClose(knowsGroup)
      THEN check' = "gate" /\ group' = IF knowsGroup THEN "fails" ELSE group
      ELSE UNCHANGED <<check, group>>

\* The activity fails, maybe between the check of the PR and that of its group.
FailsToClose(knowsGroup) ==
    /\ check' \in {check, IF MustClose(knowsGroup) THEN "gate" ELSE check}
    /\ UNCHANGED group

\* The run hears signals during its turn. A new head or a close cancels the
\* turn. Another signal can be about a hold, and the turn can take hours. The
\* publish reads the PR again, so nothing else needs an answer. An answer that
\* fails is like a webhook that gets lost: a tick makes up for it.
InTurn == pc \in {"slot", "model", "goal_slot", "goal_model"}

Listen ==
    /\ InTurn
    /\ \E S \in SUBSET wire, t \in {FALSE, tick} :
         /\ S # {} \/ t
         /\ wire' = wire \ S /\ tick' = (tick /\ ~t)
         /\ LET missed == IF t THEN unheard \ {"group"} ELSE unheard IN
            IF \/ "close" \in S
               \/ ~known /\ ("head" \in S \/ t)
               \/ "stale" \in S /\ Bug = "stale_head"
              THEN /\ FreesSlot
                   /\ cut' = (cut \/ (known /\ "close" \notin S))
                   /\ IF "close" \in S /\ Bug = "sticky_close"
                        THEN End
                        ELSE Again /\ HearsGroup(S, t) /\ UNCHANGED <<known, behind>>
                   /\ unheard' = missed /\ UNCHANGED <<check, group>>
              ELSE /\ HearsGroup(S, t)
                   /\ IF Bug = "late_hold"
                        THEN unheard' = missed /\ UNCHANGED <<check, group>>
                        ELSE \/ ClosesGate(queued') /\ unheard' = missed
                             \/ FailsToClose(queued') /\ unheard' = missed \cup {"pr"}
                   /\ UNCHANGED <<pc, known, dirty, behind, on, result, slot, cut>>
    /\ UNCHANGED <<pr, hold, green, attested, saved, tries, truth, again, unearned>>

\* After MaxTries turns without a report the check says so. The provider can be
\* down, so the run tries once more after each long wait.
Rests ==
    /\ pc = "loop" /\ ~dirty /\ tries = MaxTries
    /\ tries' = MaxTries - 1 /\ pc' = "prepare"
    /\ UNCHANGED <<ghVars, wakeVars, storeVars, known, dirty, behind, queued, on, result, ghosts>>

\* A run waits 24 hours for a signal. An open PR has a tick before that.
IdleOut ==
    /\ pc = "loop" /\ ~dirty /\ pr = "closed" /\ wire = {}
    /\ End
    /\ UNCHANGED <<ghVars, wakeVars, storeVars, tries, ghosts>>

-----------------------------------------------------------------------------
(* One round.                                                              *)

\* An activity failed in all attempts of its window.
GivesUp == IF Bug = "fails_outage" THEN End ELSE Again /\ UNCHANGED <<known, behind, queued>>

\* No review fits the input. The run starts a turn, which replaces the last one,
\* or says that the turns give no report.
NeedsTurn ==
    IF tries >= MaxTries /\ Bug # "unbounded_turns"
      THEN /\ IF Bug = "silent_end"
                THEN pc' = "loop" /\ UNCHANGED result
                ELSE pc' = "publish" /\ result' = "no_report"
           /\ UNCHANGED slot
      ELSE pc' = "slot" /\ slot' = TRUE /\ result' = "none"

\* A head that did not pass CI and has no record gets no turn, and no check of it
\* passes. The lookup of a record can fail, and the record can expire: then the
\* run waits for CI. A check that passes must first say if the PR needs a person
\* now.
NoReview ==
    \/ /\ ~green /\ Bug # "skips_ci"
       /\ pc' = "loop" /\ result' = "awaits" /\ UNCHANGED slot
    \/ /\ green \/ attested \/ Bug = "skips_ci"
       /\ IF RunPasses(queued) /\ Bug # "late_hold"
            THEN pc' = "gate" /\ UNCHANGED <<result, slot>>
            ELSE NeedsTurn

\* A fresh or stored code review needs the same goal step. A saved
\* candidate never supplies a goal. A run can keep its own committed turn.
AfterCode ==
    IF goal \in {"need", "stale"} /\ Bug # "skips_goal" THEN "goal_slot" ELSE "publish"

\* PrepareReview reads the PR and looks for a stored review of its input.
PrepareDone ==
    /\ pc = "prepare"
    /\ unheard' = unheard \ {"pr"}
    /\ CASE pr = "closed" ->
              /\ pc' = "ends" /\ known' = TRUE /\ behind' = FALSE
              /\ UNCHANGED <<dirty, queued, on, result, slot>>
         [] pr = "draft" ->
              /\ pc' = "loop" /\ known' = TRUE /\ behind' = FALSE
              /\ UNCHANGED <<dirty, queued, on, result, slot>>
         [] OTHER ->
              /\ known' = TRUE /\ behind' = FALSE /\ on' = "present"
              /\ CASE saved \in Reviews ->
                        /\ pc' = AfterCode
                        /\ result' = IF Bug = "forgets_model" THEN "clean" ELSE saved
                        /\ UNCHANGED slot
                   [] result \notin {"none", "awaits"} ->
                        pc' = AfterCode /\ UNCHANGED <<result, slot>>
                   [] OTHER -> NoReview
              /\ UNCHANGED <<dirty, queued>>
    /\ UNCHANGED <<ghVars, wakeVars, saved, tries, truth, again, cut, unearned>>

\* The PR was closed at the read. The run ends when no signal arrived since. A
\* later signal starts a new run.
Ends ==
    /\ pc = "ends"
    /\ \E S \in SUBSET wire :
         /\ wire' = wire \ S
         /\ IF S = {} \/ Bug = "undrained_end"
              THEN End
              ELSE Again /\ HearsGroup(S, FALSE) /\ UNCHANGED <<known, behind>>
    /\ UNCHANGED <<ghVars, tick, storeVars, tries, ghosts>>

PrepareFault ==
    /\ pc = "prepare"
    /\ IF Bug = "misses_review" /\ pr = "open"
         THEN /\ known' = TRUE /\ behind' = FALSE /\ on' = "present"
              /\ IF result \in {"none", "awaits"} THEN NoReview ELSE pc' = "publish" /\ UNCHANGED <<result, slot>>
              /\ UNCHANGED <<dirty, queued>>
         ELSE GivesUp /\ UNCHANGED slot
    /\ UNCHANGED <<ghVars, wakeVars, saved, tries, ghosts>>

\* The PR as it is now needs a person, or the check can stay.
GateDone ==
    /\ pc = "gate"
    /\ IF pr = "closed" \/ ~known
         THEN Again /\ UNCHANGED <<check, group, slot>>
         ELSE ClosesGate(queued) /\ NeedsTurn /\ UNCHANGED <<dirty, on>>
    /\ UNCHANGED <<pr, hold, green, attested, wakeVars, saved, known, behind, queued, tries, ghosts>>

GateFault ==
    /\ pc = "gate"
    /\ FailsToClose(queued) /\ GivesUp
    /\ UNCHANGED <<pr, hold, green, attested, wakeVars, storeVars, tries, ghosts>>

\* The turn has its slot and its actor. StageReviewInputs reads the PR again
\* and writes the prompt, and the model starts.
StageDone ==
    /\ pc = "slot"
    /\ IF pr # "open" \/ ~known
         THEN /\ Again /\ FreesSlot
              /\ UNCHANGED again
         ELSE /\ pc' = "model"
              /\ on' = IF on = "old" /\ Bug = "stages_newer_input" THEN "unkeyed" ELSE "present"
              /\ again' = (again \/ truth # "none")
              /\ UNCHANGED <<dirty, result, slot>>
    /\ UNCHANGED <<ghVars, wakeVars, saved, known, behind, queued, tries, truth, unheard, cut, unearned>>

\* The run gets no slot, no actor or no quota, or its turn ends because the
\* provider refused a call for quota. That is no turn without a report.
StageFault ==
    /\ pc \in {"slot", "model"}
    /\ GivesUp /\ FreesSlot
    /\ UNCHANGED <<ghVars, wakeVars, saved, tries, ghosts>>

\* A turn that fails is like a turn without a complete report.
TurnDone ==
    /\ pc = "model"
    /\ pc' = AfterCode /\ result' \in Reviews \cup {"partial"} /\ FreesSlot
    /\ UNCHANGED <<ghVars, wakeVars, saved, known, dirty, behind, queued, on, tries, ghosts>>

GoalBlocks == goal = "unmet"

Verdict(r, held, passed) ==
    CASE r = "no_report" \/ goal = "no_report" -> "no_report"
      [] r = "defects" \/ GoalBlocks -> "changes"
      [] held -> "gate"
      [] ~passed -> "ci"
      [] OTHER -> "pass"

\* VerifyAndPublishReview reads the PR again. It stores the review of a turn,
\* and then publishes it. factory-artifacts can refuse the review.
\* A record starts a turn only. The publish reads the required checks of GitHub.
Passed == green \/ (attested /\ Bug = "trusts_record")
Superseded == goal = "stale" \/ pr = "closed" \/ ~known \/ (on = "old" /\ Bug # "drops_input")
Accepted == result \in Reviews /\ on # "old" /\ goal # "no_report"

Stores ==
    /\ truth' = IF Accepted /\ truth = "none" THEN result ELSE truth
    /\ saved' \in {saved, CASE ~Accepted \/ on = "unkeyed" \/ saved \in Reviews -> saved
                             [] hold /\ Bug = "hold_rereviews" -> "held"
                             [] OTHER -> result}

Writes(v) ==
    /\ check' = IF on = "old" THEN Aged(v) ELSE v
    /\ group' = IF ~queued THEN group ELSE IF v = "pass" THEN "passes" ELSE "fails"
    /\ unearned' = unearned \cup
         IF \/ check' = "pass" /\ (hold \/ ~green \/ truth' # "clean" \/ goal \notin {"off", "met"})
            \/ check' = "changes" /\ truth' # "defects" /\ ~GoalBlocks
           THEN {check'} ELSE {}

PublishDone ==
    /\ pc = "publish"
    /\ CASE Superseded ->
              /\ Again
              /\ UNCHANGED <<check, group, unearned, saved, truth, unheard, known, behind, tries>>
         [] result = "partial" ->
              /\ tries' = tries + 1
              /\ pc' = "loop" /\ dirty' = TRUE /\ on' = "none" /\ result' = "none"
              /\ UNCHANGED <<check, group, unearned, saved, truth, unheard, known, behind>>
         [] OTHER ->
              /\ Stores
              /\ Writes(Verdict(result, hold, Passed))
              /\ pc' = "loop" /\ Keeps
              /\ behind' = FALSE /\ unheard' = unheard \ {"pr"}
              /\ UNCHANGED <<dirty, known, tries>>
    /\ UNCHANGED <<pr, hold, green, attested, wakeVars, slot, queued, again, cut>>

\* A read fails, or the activity fails before or after it stored the review.
PublishFault ==
    /\ pc = "publish" /\ ~Superseded
    /\ Stores
    /\ CASE Bug = "opens_gate" /\ result # "partial" ->
              /\ Writes(Verdict(result, FALSE, green))
              /\ pc' = "loop" /\ Keeps
              /\ UNCHANGED <<known, dirty, behind, queued>>
         [] Bug = "blames_author" /\ result # "partial" ->
              /\ Writes("changes")
              /\ pc' = "loop" /\ Keeps
              /\ UNCHANGED <<known, dirty, behind, queued>>
         [] OTHER ->
              /\ GivesUp \/ UNCHANGED <<pc, known, dirty, behind, queued, on, result>>
              /\ UNCHANGED <<check, group, unearned>>
    /\ UNCHANGED <<pr, hold, green, attested, wakeVars, slot, tries, unheard, again, cut>>

-----------------------------------------------------------------------------

Change ==
    /\ Push \/ Edit \/ Holds \/ Moves \/ ChecksPass \/ GroupStarts \/ GroupEnds
    /\ Cardinality(wire') <= MaxLate

ReviewNext ==
    \/ Change \/ Tick
    \/ Loop \/ Listen \/ Rests \/ IdleOut
    \/ PrepareDone \/ GateDone \/ StageDone \/ TurnDone \/ PublishDone \/ Ends
    \/ PrepareFault \/ GateFault \/ StageFault \/ PublishFault

Next == ReviewNext /\ UNCHANGED goalVars

\* The reconcile pass and the run go on. A tick, and a webhook that is not lost,
\* arrive in the end. An activity that fails now and then succeeds in the end.
\* Changes need not stop.
Spec ==
    /\ Init /\ [][Next]_vars
    /\ WF_vars(Tick /\ UNCHANGED goalVars)
    /\ WF_vars(IdleOut /\ UNCHANGED goalVars)
    /\ WF_vars(Ends /\ UNCHANGED goalVars)
    /\ SF_vars(Loop /\ wire' = {} /\ ~tick' /\ UNCHANGED goalVars)
    /\ SF_vars(PrepareDone /\ UNCHANGED goalVars)
    /\ SF_vars(GateDone /\ UNCHANGED goalVars)
    /\ SF_vars(StageDone /\ UNCHANGED goalVars)
    /\ SF_vars(TurnDone /\ UNCHANGED goalVars)
    /\ SF_vars(PublishDone /\ UNCHANGED goalVars)

-----------------------------------------------------------------------------
(* Second bound. A PR with a list, with the same code turn, store and      *)
(* publish actions. No group, hold or close in this projection. An issue   *)
(* edit invalidates the digest without sending a signal. A comment wakes   *)
(* the run and can leave the code input alone.                             *)

GoalInit == BaseInit /\ ~hold /\ goal = "need" /\ goalTries = 0

GoalEdit ==
    /\ goal' = "stale" /\ goalTries' = 0
    /\ UNCHANGED <<ghVars, wakeVars, storeVars, runVars, ghosts>>

Comment ==
    /\ wire' = wire \cup {"event"}
    /\ UNCHANGED <<ghVars, tick, storeVars, runVars, ghosts, goalVars>>

\* Preparation reads a fresh digest. A push or PR edit invalidates both
\* inputs. An issue edit leaves the code turn and candidate alone.
GoalPrepare ==
    /\ PrepareDone
    /\ goal' = IF goal = "stale" THEN "need" ELSE goal
    /\ UNCHANGED goalTries

\* Admission and staging read the digest again before the model starts.
GoalStageDone ==
    /\ pc = "goal_slot"
    /\ IF Superseded
         THEN Again /\ FreesSlot
         ELSE pc' = "goal_model" /\ slot' = TRUE /\ UNCHANGED <<dirty, on, result>>
    /\ UNCHANGED <<ghVars, wakeVars, saved, known, behind, queued, tries, ghosts, goalVars>>

GoalTurnDone ==
    /\ pc = "goal_model"
    /\ pc' = "publish" /\ FreesSlot
    /\ goal' \in IF Superseded THEN {goal} ELSE {"met", "unmet", "partial"}
    /\ UNCHANGED <<ghVars, wakeVars, saved, known, dirty, behind, queued, on, result, tries, ghosts, goalTries>>

\* Quota, staging and tracker failures neither consume a try nor publish.
GoalFault ==
    /\ pc \in {"goal_slot", "goal_model", "publish"}
    /\ GivesUp /\ FreesSlot
    /\ UNCHANGED <<ghVars, wakeVars, saved, tries, ghosts, goalVars>>

\* Invalid goal bundles keep the code turn. The third ends the short retries.
GoalReject ==
    /\ pc = "publish" /\ ~Superseded /\ result \in Reviews /\ goal = "partial"
    /\ goalTries' = goalTries + 1
    /\ goal' = IF goalTries' = MaxTries THEN "no_report" ELSE "need"
    /\ Again
    /\ UNCHANGED <<ghVars, wakeVars, storeVars, known, behind, queued, tries, ghosts>>

\* Like a failed code review, a goal without a report gets a rare retry.
GoalRetry ==
    /\ pc = "loop" /\ ~dirty /\ goal = "no_report"
    /\ goal' = "need" /\ goalTries' = MaxTries - 1 /\ pc' = "prepare"
    /\ UNCHANGED <<ghVars, wakeVars, storeVars, known, dirty, behind, queued, on, result, tries, ghosts>>

GoalNext ==
    \/ GoalEdit \/ Comment \/ GoalPrepare \/ GoalStageDone \/ GoalTurnDone \/ GoalFault \/ GoalReject \/ GoalRetry
    \/ /\ (Push \/ Edit) /\ ~hold'
       /\ goal' = "need" /\ goalTries' = 0
    \/ /\ (ChecksPass \/ Tick \/ Loop \/ Listen \/ Rests \/ PrepareFault
           \/ GateDone \/ GateFault \/ StageDone \/ StageFault \/ TurnDone
           \/ (PublishDone /\ (goal # "partial" \/ result \notin Reviews \/ Superseded)))
       /\ UNCHANGED goalVars

GoalStep == GoalNext /\ Cardinality(wire') <= MaxLate
GoalSpec == GoalInit /\ [][GoalStep]_vars

\* Each new turn needs a fresh input. The last failed attempt gives a
\* visible failure. An issue edit alone can leave the last check in place.
GoalOnce == pc = "goal_model" => goal \in {"need", "stale"}
GoalSettled ==
    pc = "loop" /\ ~dirty /\ wire = {} /\ unheard = {} /\ green /\ goal # "stale"
      => IF goal = "no_report" THEN check = "no_report"
         ELSE IF truth = "none" THEN check = "no_report" /\ tries = MaxTries
         ELSE goal \in {"met", "unmet"} /\ check = Verdict(truth, hold, green)

-----------------------------------------------------------------------------
(* Properties.                                                             *)

\* The check says what the review, the holds and CI say now. A head with a record
\* can wait for CI after a lookup that failed. Its check can then be of an earlier
\* input, or name the turns without a report, and it does not pass.
Shows ==
    CASE truth = "none" /\ ~green /\ ~attested -> check = "none"
      [] truth = "none" /\ attested -> check \notin Passing
      [] truth = "none" /\ green -> check = "no_report" /\ tries = MaxTries
      [] OTHER -> check = Verdict(truth, hold, green)

Settled ==
    /\ pr = "open" => Shows
    /\ pr = "closed" => pc = "none"
    /\ group # "none" => group = IF check = "pass" THEN "passes" ELSE "fails"

\* When the run waits, and it heard of each change, then its check is right.
\* A tick makes up for each webhook that got lost.
IdleIsCurrent ==
    (pc = "none" \/ (pc = "loop" /\ ~dirty)) /\ wire = {} /\ unheard = {} => Settled

\* A pass goes to a head that is green, that no person holds, and that has a
\* review without a finding.
PassIsEarned == "pass" \notin unearned

\* While a turn runs and the run heard of each change, a PR that needs a person
\* has no check that passes.
HoldShows ==
    InTurn /\ pr = "open" /\ hold /\ wire = {} /\ unheard = {}
      => check \notin Passing /\ group # "passes"

\* The check asks the author for changes only for a finding.
ChangesHaveDefect == "changes" \notin unearned

\* The factory pays for one review of an input.
ReviewedOnce == ~again

\* No turn starts for a head that did not pass CI, on GitHub or in the run of the
\* CI attester.
ChecksFirst == InTurn /\ on = "present" => green \/ attested

\* The factory stops to pay for turns that give no report.
TurnsBounded == tries <= MaxTries

\* A late webhook does not cancel the turn of the PR's head.
TurnKept == ~cut

\* A round that ended leaves no row in the admission.
SlotFreed == slot => InTurn

\* Liveness: when the PR stops to change, its check becomes right.
CheckCatchesUp == []<>Settled \/ []<><<Change>>_vars

\* Witness: a PR passes after a turn without a report, and so does its merge
\* group.
NoRepairedPass == ~(check = "pass" /\ tries > 0 /\ group = "passes")

=============================================================================
