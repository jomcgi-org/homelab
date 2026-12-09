------------------------------- MODULE planner -------------------------------
(* Planner scheduling, multi-artifact answer extraction, proposal validation
   and the consecutive-failure circuit breaker (dispatch/planner_runs.go,
   dispatch/transcript.go, dispatch/planner.go, planner/proposals.go).

   One planner schedule admits at most one active run at a time through
   admitPendingPlanner and admit_planner_run_with_decay. Admission stops
   once the low-yield streak reaches BreakerThreshold (planner_breaker_open).

   kagent's Codex and Claude harnesses keep multi-step model text in separate
   artifacts between tool calls, with no status message or agent history
   entry. When readPlanner calls taskAnswer, it walks artifacts backwards and
   takes the last non-empty text artifact that holds no tool activity and
   skips thought parts. Before this fix, taskAnswer concatenated every
   artifact, prepending intermediate narration to the final JSON array.
   preparePlannerResult then failed JSON parsing in ParseDetailed, counted a
   dropped entry, failed PLANNER-1, and finishPlannerRuns incremented the
   low-yield streak until healthy multi-step runs tripped the circuit breaker.

       idle ──AdmitRun──▶ running ──ReadPlanner──▶ awaiting_process
        ▲                                                 │
        │                                           ProcessResult
        │                                                 ▼
        └──────────────────FinishRun─────────────── ready_to_finish

   Assumptions (README.md):
     B1  observePlannerBreakers and admit_planner_run_with_decay read the
         same breaker threshold (low_yield >= BreakerThreshold).
     S1  SyncPlannerSchedules keeps schedule definitions durable across
         runs without resetting low_yield. *)
EXTENDS Naturals, TLC

CONSTANTS
    MaxRuns,           \* maximum runs admitted in one behaviour
    BreakerThreshold,  \* consecutive low-yield runs that open the breaker
    Bug                \* "none" or one value of Bugs

Bugs == {"concat_artifacts", "ignore_breaker", "skip_single_slot", "report_before_assessment"}

ASSUME
    /\ MaxRuns \in Nat /\ MaxRuns >= 1
    /\ BreakerThreshold \in Nat /\ BreakerThreshold >= 1
    /\ Bug \in Bugs \cup {"none"}

VARIABLES
    phase,                 \* "idle", "running", "awaiting_process", "ready_to_finish"
    activeRuns,            \* currently active runs in the single planner slot (0..2)
    runCount,              \* total admitted runs so far (0..MaxRuns)
    lowYield,              \* consecutive low-yield or rejected runs (0..BreakerThreshold)
    hasNarration,          \* current turn emitted intermediate narration artifacts
    finalValid,            \* current turn's final non-tool text artifact is valid JSON
    runYields,             \* current turn produces useful work when accepted
    extractedValid,        \* answer returned by taskAnswer parses as valid JSON
    dropped,               \* rejected result entries for the current run
    reported,              \* the current result was sent to itsaplan
    reportStatus,          \* "none", "success", or "failed"
    unhealthyRuns,         \* count of completed turns that were not valid and yielding
    spuriousReject,        \* history: a valid final artifact was rejected by extraction
    admittedWhileOpen,     \* history: a run was admitted while BreakerOpen held
    multiStepHealthyDone,  \* witness: a multi-step narration turn succeeded cleanly
    breakerTripped         \* witness: the circuit breaker opened

vars == <<
    phase, activeRuns, runCount, lowYield,
    hasNarration, finalValid, runYields, extractedValid,
    dropped, reported, reportStatus, unhealthyRuns,
    spuriousReject, admittedWhileOpen,
    multiStepHealthyDone, breakerTripped
>>

BreakerOpen == lowYield >= BreakerThreshold

Init ==
    /\ phase = "idle"
    /\ activeRuns = 0
    /\ runCount = 0
    /\ lowYield = 0
    /\ hasNarration = FALSE
    /\ finalValid = FALSE
    /\ runYields = FALSE
    /\ extractedValid = FALSE
    /\ dropped = 0
    /\ reported = FALSE
    /\ reportStatus = "none"
    /\ unhealthyRuns = 0
    /\ spuriousReject = FALSE
    /\ admittedWhileOpen = FALSE
    /\ multiStepHealthyDone = FALSE
    /\ breakerTripped = FALSE

\* Admit the next pending run when the single planner slot is free and the
\* schedule's circuit breaker is closed.
AdmitRun ==
    /\ runCount < MaxRuns
    /\ IF Bug = "skip_single_slot"
         THEN activeRuns < 2
         ELSE phase = "idle" /\ activeRuns = 0
    /\ (~BreakerOpen \/ Bug = "ignore_breaker")
    /\ runCount' = runCount + 1
    /\ activeRuns' = activeRuns + 1
    /\ phase' = "running"
    /\ admittedWhileOpen' = (admittedWhileOpen \/ BreakerOpen)
    /\ hasNarration' = FALSE
    /\ finalValid' = FALSE
    /\ runYields' = FALSE
    /\ extractedValid' = FALSE
    /\ dropped' = 0
    /\ reported' = FALSE
    /\ reportStatus' = "none"
    /\ UNCHANGED <<lowYield, unhealthyRuns, spuriousReject, multiStepHealthyDone, breakerTripped>>

\* kagent completes the planner turn and readPlanner extracts the final
\* answer through taskAnswer. Under concat_artifacts, intermediate narration
\* artifacts are concatenated ahead of the final JSON artifact, corrupting it.
ReadPlanner(narration, validFinal, yields) ==
    /\ phase = "running"
    /\ activeRuns >= 1
    /\ hasNarration' = narration
    /\ finalValid' = validFinal
    /\ runYields' = yields
    /\ extractedValid' = IF Bug = "concat_artifacts"
                           THEN validFinal /\ ~narration
                           ELSE validFinal
    /\ unhealthyRuns' = IF validFinal /\ yields
                          THEN unhealthyRuns
                          ELSE IF unhealthyRuns < MaxRuns
                                 THEN unhealthyRuns + 1
                                 ELSE unhealthyRuns
    /\ reportStatus' = IF Bug = "report_before_assessment" THEN "success" ELSE "none"
    /\ phase' = "awaiting_process"
    /\ UNCHANGED <<
         activeRuns, runCount, lowYield, dropped, reported,
         spuriousReject, admittedWhileOpen, multiStepHealthyDone, breakerTripped
       >>

\* preparePlannerResult validates the extracted answer with ParseDetailed and
\* evaluates PLANNER-1. Any rejected entry fails the run.
ProcessResult ==
    /\ phase = "awaiting_process"
    /\ IF extractedValid
         THEN /\ dropped' = 0
              /\ reportStatus' = "success"
              /\ UNCHANGED spuriousReject
         ELSE /\ dropped' = 1
              /\ reportStatus' = "failed"
              /\ spuriousReject' = (spuriousReject \/ finalValid)
    /\ phase' = "ready_to_finish"
    /\ UNCHANGED <<
         activeRuns, runCount, lowYield, hasNarration, finalValid,
         runYields, extractedValid, reported, unhealthyRuns, admittedWhileOpen,
         multiStepHealthyDone, breakerTripped
       >>

\* A completed task with a final message is eligible to report only after
\* ProcessResult has committed its assessment. Reporting and slot release
\* can occur in either order for this run.
ReportResult ==
    /\ ~reported
    /\ reportStatus # "none"
    /\ reported' = TRUE
    /\ UNCHANGED <<phase, activeRuns, runCount, lowYield, hasNarration,
                   finalValid, runYields, extractedValid, dropped, reportStatus,
                   unhealthyRuns, spuriousReject, admittedWhileOpen,
                   multiStepHealthyDone, breakerTripped>>

\* finishPlannerRuns closes the processed run and updates the schedule's
\* low-yield streak in Postgres (finish_planner_run).
FinishRun ==
    /\ phase = "ready_to_finish"
    /\ activeRuns >= 1
    /\ LET nextLow ==
             IF reportStatus = "success" /\ dropped = 0 /\ runYields
               THEN 0
               ELSE IF lowYield < BreakerThreshold
                      THEN lowYield + 1
                      ELSE BreakerThreshold
       IN /\ lowYield' = nextLow
          /\ breakerTripped' = (breakerTripped \/ nextLow >= BreakerThreshold)
    /\ multiStepHealthyDone' =
         (multiStepHealthyDone \/ (hasNarration /\ finalValid /\ dropped = 0 /\ reportStatus = "success"))
    /\ activeRuns' = activeRuns - 1
    /\ phase' = IF activeRuns = 1 THEN "idle" ELSE "running"
    /\ UNCHANGED <<
         runCount, hasNarration, finalValid, runYields, extractedValid,
         dropped, reported, reportStatus, unhealthyRuns, spuriousReject, admittedWhileOpen
       >>

Next ==
    \/ AdmitRun
    \/ \E n \in BOOLEAN, v \in BOOLEAN, y \in BOOLEAN : ReadPlanner(n, v, y)
    \/ ReportResult
    \/ ProcessResult
    \/ FinishRun

Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ phase \in {"idle", "running", "awaiting_process", "ready_to_finish"}
    /\ activeRuns \in 0..2
    /\ runCount \in 0..MaxRuns
    /\ lowYield \in 0..BreakerThreshold
    /\ hasNarration \in BOOLEAN
    /\ finalValid \in BOOLEAN
    /\ runYields \in BOOLEAN
    /\ extractedValid \in BOOLEAN
    /\ reported \in BOOLEAN
    /\ dropped \in 0..1
    /\ reportStatus \in {"none", "success", "failed"}
    /\ unhealthyRuns \in 0..MaxRuns
    /\ spuriousReject \in BOOLEAN
    /\ admittedWhileOpen \in BOOLEAN
    /\ multiStepHealthyDone \in BOOLEAN
    /\ breakerTripped \in BOOLEAN

AssessmentBeforeReport == reported => phase \in {"ready_to_finish", "idle"}

\* Safety: at most one planner run holds the slot at a time.
SingleActiveRun == activeRuns <= 1

\* Safety: admission never starts a run while the circuit breaker is open.
NoAdmitWhenBreakerOpen == ~admittedWhileOpen

\* Safety: a valid final text artifact is never rejected due to earlier
\* intermediate narration artifacts.
NoSpuriousRejection == ~spuriousReject

\* Safety: consecutive healthy runs (valid final artifact and useful yield)
\* never trip the schedule's circuit breaker.
HealthyRunsNeverTripBreaker == unhealthyRuns = 0 => ~BreakerOpen

\* Non-vacuity witness: under the fixed protocol, TLC must reach both a
\* healthy multi-step narration turn accepted cleanly and a genuine breaker
\* trip from unhealthy runs.
NoMultiStepThenBreaker == ~(multiStepHealthyDone /\ breakerTripped)
=============================================================================
