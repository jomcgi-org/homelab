# Planner scheduling and circuit breaker

TLA+ model of planner run admission, multi-artifact answer extraction, proposal
validation and the consecutive-failure circuit breaker
([`planner_runs.go`](../../dispatch/planner_runs.go),
[`transcript.go`](../../dispatch/transcript.go),
[`planner.go`](../../dispatch/planner.go),
[`proposals.go`](../../planner/proposals.go)).

## What is modelled

```mermaid
flowchart LR
  idle -->|AdmitRun| running
  running -->|ReadPlanner| awaiting_process
  awaiting_process -->|ProcessResult| ready_to_finish
  ready_to_finish -->|FinishRun| idle
```

- **Single planner slot and circuit breaker.** `AdmitRun` admits a run only
  when no run holds the planner slot and `lowYield < BreakerThreshold`.
- **Multi-artifact extraction.** Multi-step Codex and Claude turns store
  intermediate narration, tool activity and the final JSON payload in separate
  artifacts. `ReadPlanner` extracts the last non-empty text artifact without
  tool activity or thought parts (`taskAnswer`).
- **Proposal validation and rejection accounting.** `ProcessResult` validates
  the extracted payload (`ParseDetailed`). An invalid payload increments
  `dropped` and fails `PLANNER-1`.
- **Circuit breaker accounting.** `FinishRun` resets `lowYield` to `0` on a
  healthy yielding run (`reportStatus = "success"` and `dropped = 0`), and
  otherwise increments `lowYield` up to `BreakerThreshold`.

For runs with a final message, `ProcessResult` commits the assessment. The
`ReportResult` action can then publish the outcome independently of slot
release. The model tracks reporting for the current run until the next admission.

## Properties

| Property | Plain English |
|---|---|
| `AssessmentBeforeReport` | A finished task with a final message can report only after assessment. |
| `SingleActiveRun` | At most one planner run holds the active slot at a time. |
| `NoAdmitWhenBreakerOpen` | No run is admitted while `lowYield >= BreakerThreshold`. |
| `NoSpuriousRejection` | A valid final text artifact is never rejected because earlier narration artifacts existed. |
| `HealthyRunsNeverTripBreaker` | Consecutive healthy runs never open the circuit breaker. |

`NoMultiStepThenBreaker` is a non-vacuity witness: under `Bug = "none"`, TLC
must reach a state where a multi-step narration turn succeeded cleanly and a
genuine sequence of unhealthy runs tripped the breaker.

## Broken protocols

| Config | Breakage | Fails |
|---|---|---|
| `planner_bug_concat_artifacts.cfg` | `taskAnswer` concatenates all artifacts, prepending intermediate narration to the final JSON array so healthy multi-step runs fail `PLANNER-1` and trip the breaker. | `HealthyRunsNeverTripBreaker` |
| `planner_bug_report_before_assessment.cfg` | Reporting accepts a final message awaiting processing. | `AssessmentBeforeReport` |
| `planner_bug_ignore_breaker.cfg` | Admission ignores `planner_breaker_open` after the streak reaches `BreakerThreshold`. | `NoAdmitWhenBreakerOpen` |
| `planner_bug_skip_single_slot.cfg` | Admission skips the single-slot active run check. | `SingleActiveRun` |

## Assumptions

| ID | Assumption | Code anchor |
|---|---|---|
| B1 | `observePlannerBreakers` and `admit_planner_run_with_decay` share the same `low_yield >= 4` threshold. | `Engine.observePlannerBreakers` |
| S1 | `SyncPlannerSchedules` updates schedule definitions without resetting `low_yield`. | `Writer.SyncPlannerSchedules` |

## Running

```sh
ci test -- //projects/factory/connector/specs/planner/...
```

The Go regression tests in
[`transcript_test.go`](../../dispatch/transcript_test.go),
[`proposals_test.go`](../../planner/proposals_test.go) and
[`planner_runs_test.go`](../../dispatch/planner_runs_test.go)
(`TestPlannerRunExtractsLastTextArtifactAcrossMultiStepTurn`) exercise the
multi-artifact extraction and fenced JSON parsing against the real engine and
PostgreSQL store.
