# Connector protocol specs

TLA+ models of the connector protocols that decide who may write. TLC checks
them in CI. The first model covers the work item, run and attempt writer
protocol from
[scheduled-agents.md](../../../../docs/agents/scheduled-agents.md#4-check-state-machines-and-hostile-parsers)
(HOME-1357).

**A clean model check proves the model, not the Go code.** The model
abstracts the engine, and its assumptions below can be wrong. The Go replay
test ([writer_replay_test.go](../dispatch/writer_replay_test.go)) runs the
same event sequences against the real engine, store and fake kagent. A change
to this protocol updates the model and the replay traces in the same PR.

## work_item_writer.tla

### What is modelled

```
                 RecordNext            Issue (MarkIssued, fenced)
   (none) ───────────────▶ sending ─────────────────────────▶ ambiguous
                             ▲                                  │   │
                             │ HandleReply(refused)             │   │ HandleReply(ok)
                             └──────────────────────────────────┘   │ or Reconcile
                                                                    ▼
   closed ◀── CloseAttempt / ConfirmCancel, only on Stopped(a) ── accepted
```

- **Writer epochs.** Each takeover of the advisory lock increments `epoch`.
  The actions that decide (`Claim`, `RecordNext`, `Issue`, `Reconcile`,
  `CloseAttempt`, `ConfirmCancel`, `Resume` and an accepted reply) commit in
  a transaction fenced on the process's epoch (`Writer.Tx`). Three writes
  are not fenced. `MarkNotAccepted` and `MarkPlacementWait` record kagent's
  refusal of the process's own message; the model lets a process that lost
  the lock apply a refusal (`HandleReply`). `CountCancelRequest` only counts
  a `CancelTask` call and is not modelled. The network send after
  `MarkIssued` is not fenced either: a process that lost the lock can still
  be inside the call (`Wire`).
- **Runs and reassignment.** A claim while another run is busy advances the
  work item epoch, marks the busy run `canceling` and makes the new run wait.
  `MarkIssued` refuses a send while any cancellation is pending.
- **Attempts.** Each attempt records its message ID, session and bytes
  before its first send. A definitive refusal returns it to `sending`; a
  retransmission uses the recorded bytes.
- **kagent.** A message in flight can be saved later, refused (busy session
  or no capacity) or never saved. A message ID that kagent holds returns the
  same task. A session runs one non-quiescent task. Replies can be lost.
- **Time.** Two timing steps count from an attempt's `sent_at`
  (assumption T1). `SendDeadline` drops every call for the attempt that
  has not left its process, in every process. `WindowElapse` ends kagent's
  reservation of every copy that reached it, and the not_started proof
  depends on it. A call can stall for any time between `Issue` and `Wire`.

### Invariants

| Invariant | Plain English |
|---|---|
| `OneActiveWriter` | At most one kagent task for the work item is non-quiescent, across sessions, runs and writer epochs. |
| `SendJournaled` | Every message on the wire has a durable attempt row, committed before the call. |
| `RetransmitSameBytes` | Every send of a message ID carries the bytes recorded for it, also after the issue changes. |
| `ClosedMeansStopped` | A closed attempt has no running task, no copy in flight and no queued send. A timed-out reply or an expired reservation alone does not close an attempt. |
| `TypeOK` | Variables stay in their domains. |

`NoReassignedTurnAfterTakeover` is a non-vacuity witness. TLC must find a
replacement run's send that started a task, where:

- the process of the last epoch sent it, so the send follows the takeover;
- the superseded run had a turn and closed before the send.

The history variable `turnLog` records, for each task, the epoch of the
sender and the `afterClose` flag of its message. A send before the takeover
or before the close does not satisfy the witness. The safety configs use
`VIEW SafetyView`, which leaves out these witness-only fields, so they add no
states.

### Broken protocols

`Bug` selects a broken protocol. Each must fail the invariant it targets.

| `Bug` | Breakage | Caught by |
|---|---|---|
| `close_on_timeout` | A lost or timed-out reply closes the attempt and permits a replacement | `ClosedMeansStopped` |
| `expiry_without_scan` | The dispatch window closes an ambiguous attempt without the task scan | `ClosedMeansStopped` |
| `no_cancel_fence` | A reassigned run dispatches and sends while the cancellation is pending | `OneActiveWriter` |
| `rerender_retry` | A retransmission after a refusal renders the current issue text | `RetransmitSameBytes` |
| `late_send` | A call that stalls after `MarkIssued` has no send deadline. It reaches kagent after `WindowElapse`, the attempt closes as not_started, and the late copy starts a second task. | `OneActiveWriter` |

The `late_send` config leaves out `ClosedMeansStopped`. That invariant
fails first, at the close, on a shorter trace.

### Assumptions

The model is correct only if these hold. A failure of one is a model defect,
not a pass.

| ID | Assumption | Where the code relies on it |
|---|---|---|
| T1 | `sent_at` is the clock just before the `MarkIssued` commit. No copy of a send reaches kagent later than `sent_at` + `kagent.CoderSendTimeout` (90 s): the send's context has that deadline. `DispatchWindow` (at least 90 s + 2 min reservation + 30 s skew = 240 s) after `sent_at`, every copy is a saved task or is never saved. | anchor `T1` in [`tla-manifest.toml`](tla-manifest.toml) |
| T2 | `TaskLease` is at least `DispatchWindow`, so a `lease_expired` cancellation never decides inside the window. `config.Parse` rejects other values. `stepCancellation` also waits for `DispatchWindow` itself. | anchor `T2` in the manifest |
| K3 | kagent starts its two-minute dispatch reservation no later than the connector's send deadline. A request that the router parks starts its reservation before the client stops waiting. This repo cannot check it: the reservation start is inside kagent and its router. [HOME-1393](https://factory-plan.jomcgi.dev/factory/issue/HOME-1393) proposes a server-side not-after time in the message metadata. | T1 |
| K1 | kagent saves at most one task per message ID and one non-quiescent task per session. | `kagent.Send` contract |
| K2 | A terminal task, or a session that kagent reports deleted, has stopped executing. Substrate's NodeGone path does not fully prove this ([ARCHITECTURE.md](../ARCHITECTURE.md#task-reconciliation)). | `confirmCancel`, `forceDelete` |
| D1 | `Writer.Tx` checks the epoch and commits the write atomically on the lock's connection. | anchor `D1` in the manifest |

### Not modelled

Quota stalls, liveness leases on progress, RevertSession, caller identity
pinning, idle expiry of kagent creation receipts after a day, outbox
delivery, itsaplan redelivery of a known run (it reuses the latest attempt)
and liveness. The next scheduled-agent slices add these where a risk needs
them.

### Results

TLC 2.19 (`tla2tools.jar` 1.7.4), Temurin 21, symmetry over runs and
sessions, 4 workers on a shared host, 2026-12-03. Every config has two
epochs, two runs, two sessions and two attempts a run.

| Config | Bound | Expect | Distinct states | Wall time |
|---|---|---|---|---|
| `work_item_writer.cfg` (CI) | 3 attempts, no edits | pass | 526,876, depth 43 | 7 s, 0.97 GB RSS |
| `work_item_writer_edits.cfg` (CI) | 2 attempts, 1 edit | pass | 197,398, depth 33 | 4 s |
| `work_item_writer_witness.cfg` (CI) | 3 attempts | witness reached | 9,640, depth 16 | 1 s |
| `work_item_writer_bug_*.cfg` (CI) | 2 or 3 attempts | named violation | 55 to 3,052 | 1 s each |
| `work_item_writer_large.cfg` (scheduled) | 4 attempts, 1 edit | pass | 26,554,692, depth 56 | 20 min, 1.7 GB RSS |

The large bound row is from the model before the send deadline (HOME-1392).
The deadline change added 0.5% states to the CI bounds. The large bound used
4 workers on shared cores and finished just inside its 20-minute limit. The
scheduled runner needs more workers or a smaller bound. If it stops early,
the driver reports INCOMPLETE.

Guarded rollout probes create sessions outside the work item's recorded
session and attempt set. Their cleanup queue is scoped to the pinned caller.
The writer claims a due row under its epoch and checks the epoch before
requesting deletion. The queue transition is covered by
`TestGuardSessionSweepRetriesUntilConfirmed` in `dispatch/sessions_test.go`;
the model excludes probe sessions and the one delete-budget slot a due probe consumes per sweep. A pending ref keeps the session in the cleanup queue until the leased cleanup completes and GitHub confirms absence.

## session_slots.tla

A model of coder slots and the kagent session lifecycle (HOME-1516). On
2026-12-04 runs held slots for hours in two ways:

- A session crashed in its idle suspend, and its resume snapshot was gone.
  It refused every send, also after `RevertSession`. The engineering retry
  went to the same session, so it was refused again.
- A stuck turn's force delete failed with `Unavailable`. kagent calls
  Substrate `DeleteActor` inside the request, and Substrate terminates the
  actor through the atelet on its node. The node had left the agent pool
  and had no atelet. `RevertSession` then answered `Aborted` (resource
  conflict), because the delete was pending.

```
             Dispatch (busy < Cap)
   waiting ─────────────────────▶ busy ──── Complete ────▶ closed
                                   │ ▲
     Send refused (Budget) ──────▶ │ │ ◀── RevertSession, Budget more
     Retry: fresh session ───────▶ │ │ ◀── force delete: DELETED, or claim
     hold (session gone) ────────▶ │ │     conflict then RevertSession
     AttestRetry: fresh session ─▶ └─┘
```

### Properties

| Property | Plain English |
|---|---|
| `SlotsWithinCap` | The busy-slot count never exceeds `Cap`. |
| `NoSendToFenced` | A session that an operator attested fenced never receives a send. |
| `SlotProgresses` | A busy run spends at most `StallBound` connector steps without progress: an accepted send, a fresh session or a closed run. |
| `WedgeResolves` | A wedged session (a crashed suspend's quiescence claim) is reverted, or surfaced to a person, within `HealTries` passes of the runbook owner's healer (HOME-1536). Each pass is one healer step, which runs every minute, so the bound is a bound on time under weak fairness. |

`SlotProgresses` is bounded liveness. A slot held forever by a run whose
session refuses all sends or cannot be deleted needs an unbounded stall, so
the bound excludes it. The everystate cross-check reports only invariant
violations, so a temporal property would leave it blind. The fixed protocol
needs `StallBound = 2 * Budget + 1`: TLC finds a violation at 2.

### Broken protocols

| Config | Protocol | Fails |
|---|---|---|
| `session_slots_bug_same_session_retry.cfg` | The retry after a refused budget goes to the same session, as before HOME-1516. | `SlotProgresses` |
| `session_slots_bug_pool_only_atelet.cfg` | A node leaves the agent pool and keeps no atelet, as after #9375. The force delete of a stuck turn there never finishes. | `SlotProgresses` |
| `session_slots_bug_send_after_fence.cfg` | After an attested hold, the retry goes to the fenced session. | `NoSendToFenced` |
| `session_slots_bug_no_healer.cfg` | No healer: a scale-down during a suspend (`ScaleDownMidSuspend`, 2026-12-04 07:40Z) or another crashed suspend wedges a session that nobody reverts or pages, as before HOME-1536. | `WedgeResolves` |
| `session_slots_bug_connector_replacement_no_branch.cfg` | A connector-origin run with no pushed branch drops its session on retry (`gen > 0`). `prepareProvenance` skips the base-branch fallback for connector runs, aborts on 404 before `MarkIssued`, consumes no budget, and loops every tick while holding its coder slot. | `SlotProgresses` |

### Not modelled

- Durations. One connector tick is one step, and kagent answers at once.
- Unbounded crashes. `MaxWedges` bounds crashed suspends per behaviour: 2 in
  CI (207,536 distinct states, 6 s), 3 checked by hand on 2026-12-04
  (4,110,000 states, 45 s on four workers, no error). Each broken trace
  needs at most two.
- What `WedgeResolves` leaves out. In the fixed protocol it holds largely by
  construction: `HealPass` stops at `HealTries` and surfaces the session.
  The `healed` witness shows that reverts happen. The model does not cover
  an Actor that stays SUSPENDING (the healer skips it, the reaper and the
  alert cover it) or a crash and heal that repeat on one session beyond
  `MaxWedges`.
- The healer's in-memory try count. A restart of the runbook owner restarts
  the schedule; `KagentSessionsWedged` still pages on the claim's age.
- The attempt guard (`Store.attemptTx`). It refuses other writes for a run
  whose cancellation is pending, so on 2026-12-04 run -11908 also logged
  "attempt or work generation changed". The model lets only the
  cancellation move a stuck turn, which is the same effect.
- Writer epochs and reassignment: `work_item_writer.tla` covers them.

### Results

On 2026-12-04, TLC 1.7.4 and everystate 0.4.6 agree on all five configs.
The CI bound (two runs, one slot, budget 1, two retries) explores 467,142
distinct states in 14 s on two workers. Each broken config fails in under
2 s with a trace of 7 to 9 states.

The Go test `TestRefusedContinuationAfterRevertFails`
([delivery_test.go](../dispatch/delivery_test.go)) replays the
`same_session_retry` trace on the real engine and store. It fails without
`Engine.refusedFailure`.

## recovery_hold.tla

Automatic fencing attestation of recovery holds (HOME-1557). On 2026-12-04
operators attested 11 holds by hand with `connector recovery
confirm-fenced`. The connector now checks the evidence itself
([auto_attest.go](../dispatch/auto_attest.go)).

```
            window elapses        every session deleted?
  pending ─────────────────▶ check ──────────yes─────────▶ released
     ▲                         │ lifecycle hold, sessions look idle, no claim
     │                         ├──▶ DeleteSession ─▶ next check
     └─────────────────────────┘ otherwise: tries + 1
                               │ tries = Tries
                               ▼
                           surfaced ── person fences, OperatorAttest ─▶ released
```

Only deletion proves a hold fenced: kagent refuses even a forced delete
while a quiescence claim holds, and Substrate deletes an actor through its
node's atelet. A session that reads idle is not proof, because a crashed
actor that a revert or a synthetic status hides may still run (`ghost`).
For a lifecycle hold whose sessions look idle with no fresh claim, the
connector asks kagent for a normal delete. A missing task can run unseen
(`hidden`), so the connector never deletes a missing-task hold's session;
the liveness lease owns it. A continuation that kagent refused or never
received (attempt state `sending`) is no execution, so its idle session is
deleted like any other; a send whose outcome is unknown (`ambiguous`) keeps
the hold. A caller-ownership hold always needs a person,
because its attestation also adopts the caller identity. Each hold gets
`recoveryAutoAttest.tries` checks, `interval` apart, after its dispatch
window, then a check every 6 intervals. The attestation records
`connector:auto-attest` and the evidence. Deletion after NodeGone cleanup
can lack a kill acknowledgment; the liveness lease accepts the same gap
(HOME-141).

### Properties

| Property | Plain English |
|---|---|
| `NoUnfencedRelease` | A released hold has no execution that runs, runs unseen, holds a quiescence claim, is still being deleted or can still start in its dispatch window. |
| `FencedResolves` | Within `Tries` connector passes, a fenced hold is released, gets a delete request or is surfaced to a person. Each pass runs every tick (weak fairness), so the bound is a bound on time. |

### Broken protocols

| Config | Protocol | Fails |
|---|---|---|
| `recovery_hold_bug_no_auto_attest.cfg` | Only an operator releases a hold, as before HOME-1557. | `FencedResolves` |
| `recovery_hold_bug_attest_idle.cfg` | An idle-looking lifecycle session releases the hold, as the first draft of HOME-1557 did. | `NoUnfencedRelease` |
| `recovery_hold_bug_attest_deleting.cfg` | kagent's DELETING answer to the delete request counts as proof. | `NoUnfencedRelease` |

### Results

On 2026-12-04, TLC 1.7.4 checked the CI bound (two holds, two executions
each, two tries) in 1 s: 48,516 distinct states, no error. Each broken
config and the witness fail in under 1 s.

The Go tests in [auto_attest_test.go](../dispatch/auto_attest_test.go) run
the same cases on the real engine and store. An idle session is deleted
before the hold is released (`TestAutoAttestDeletesAnIdleSessionThenRetries`).
A held claim, a running task, a crash, a session still deleting or a refused
delete never releases (`TestAutoAttestNeverReleasesUnprovenHolds`). A
missing-task hold waits for deletion by another path
(`TestAutoAttestNeedsDeletionForAMissingTask`). Without the config, a
deleted session waits for an operator (`TestNoAutoAttestLeavesHoldsToOperators`).

## Running

```
ci test -- //projects/factory/connector/specs/...      # CI bounds
ci test -- //projects/factory/connector/specs:work_item_writer_large_test
```

`tlc_test` ([defs.bzl](../../../../bazel/tla/defs.bzl)) runs
[tlc.sh](../../../../bazel/tla/tlc.sh). Each test has a wall-time bound
(`stop_after`) and a 1.5 GiB heap. A run that stops early or exhausts memory
or disk is INCOMPLETE and fails. TLC output is in the test's
`test.outputs/outputs.zip`.

Each config also has a sibling test with the suffix `_everystate`.
Both checkers must reproduce the same expected verdict during the 14-day
cross-check. Everystate uses four workers, the same model bounds, and a
240-second CI timeout (1200 seconds for the manual large config). Its JSON
result, including the state trace for a violation, is in the sibling test's
`test.outputs/outputs.zip`.

`work_item_writer_lint_test`
([lint_spec.py](../../../../bazel/tla/lint_spec.py)) reads the spec and the
configs without a model checker. It fails when a `Bug` value changes no
action, or when the witness or the broken configs are missing.

## Code anchors

[`tla-manifest.toml`](tla-manifest.toml) names the Go symbol for each model
action, and for the assumptions T1, T2 and D1.
`work_item_writer_lint_test` fails when an anchored symbol does not exist.

`tla-manifest.lock.json` holds two hashes for each anchor: the symbol's
body, and the bodies of the functions it calls in its own package.
[`drift.py`](../../../../bazel/tla/drift.py) documents the hash rules.
Comments and white space do not change a hash.

```mermaid
flowchart LR
  M[tla-manifest.toml] -->|drift.py lock| L[tla-manifest.lock.json]
  G[anchored Go code] -->|drift.py lock| L
  L -->|drift.py check| T[work_item_writer_drift_test]
  G -->|drift.py check| T
```

`work_item_writer_drift_test` compares the lock with the code and prints
each anchor that changed. It is in observe mode and passes. When it prints
a drift:

1. Read the changed Go code against the model. Change the model and the
   replay traces if the protocol changed.
2. Write the lock again and commit it:

   ```sh
   bazel run //bazel/tla:drift -- lock
   # or, with Python 3.11 or later and no Bazel:
   python3 bazel/tla/drift.py lock
   ```

`drift.py pr-drift --base <sha> --head <sha>` prints the changed anchors
between two commits as JSON. Each anchor has a `change`: `body`, `callee`,
`missing`, `anchor-removed` or `manifest-removed`. The file doc of
`drift.py` defines them.

The hash follows a call into the same Go package only. A store method that
the engine calls, and each constant the model depends on, needs its own
anchor.

To anchor a new spec, write a `tla-manifest.toml` beside it
([schema](../../../../bazel/tla/manifest.py)), run the `lock` command, and add
`manifest`, `anchored_srcs` and a `tla_drift_test`
([drift.bzl](../../../../bazel/tla/drift.bzl)) to its BUILD file, as
[BUILD](BUILD) does here.

The shared Linux x64 binary is everystate 0.4.6, pinned by SHA-256 in
[repositories.bzl](../../../../bazel/tla/repositories.bzl). To replay a
simulation from the repository root, repeat the command with the same seed,
config, depth and behavior count:

```sh
bazel build @everystate_linux_amd64//:everystate
checker=$(bazel info execution_root)/$(bazel cquery --output=files @everystate_linux_amd64//:everystate)
"$checker" -simulate num=100 -seed 42 -depth 100 -json \
  -config projects/factory/connector/specs/work_item_writer.cfg \
  projects/factory/connector/specs/work_item_writer.tla
```

## Replaying a counterexample in Go

1. Read the TLC trace. Each state names its action.
2. Map each action to a step in `writer_replay_test.go`. One `Tick` covers
   all enabled connector actions. Environment actions (`Deliver`,
   `LoseReply`, `Finish`, `Takeover`, `EditIssue`) have their own steps.
   `Stall` advances the fake clock between `MarkIssued` and the wire, as a
   live process that stalls inside `Wire`. `Takeover` stops the old
   process, so it never sends again. `ListUnavailable` and `ListRestored`
   make kagent's task listing and reads fail, so an attempt stays ambiguous
   until the clock crosses `TaskLease` and the lease cancellation decides.
3. Add the trace to `TestWriterModelReplay` with the executions and sends it
   must end with. The harness checks the model's invariants after each step.

[`tla-manifest.toml`](tla-manifest.toml) maps each model action to its Go
symbol.

## Review rounds

The review-round model follows one eligible review on one blocked PR. It assumes a
configured idle retry, a coder that pushes once the guard recovers, and no new
feedback during the outage. A hold is fixed for the episode. The retry spends one review round. A successful push advances the head.
A second idle turn enables the cap outcome.
After a push, the model classifies a repeated required CI failure. On an unchanged
tree, an unreadable status log keeps the scan pending. An ordinary repeated failure
spends no round. A current-tip message finding or a changed tree can use the remaining budget.

Run the five `review_round*_test` targets. The witness reaches a new head
after one retry. The two-turn outage reaches the cap. Disabling retries,
or disabling cap handling while the outage continues after the retry, exposes a parked head.
`TestRoundWithoutANewCommitIsReportedOnceChecksFinish` and
`TestReviewRoundModelRetryPush` exercise both outcomes in dispatch.

Changes to `dispatch/delivery.go` also select the writer model for independent
review. Its evidence includes a check and a simulation of `work_item_writer.cfg`
at the PR head, plus the CI replay target
`//projects/factory/connector/dispatch:dispatch_test`.

The merge-queue and review-round models describe the actions enabled when
delivery observes a PR. They abstract elapsed time and the source of the
wake. In the connector, a GitHub notification and a scheduled tick both
call `deliverDue`. In `dispatch/delivery_test.go`, `TestGitHubWakeAndRestart`
exercises delivery between ticks, `TestGitHubWakeMissedDelivery` advances
the clock to reconciliation, and `TestGitHubWakeQueuedCancellation` checks
that a queued PR still observes issue cancellation on the review interval.
