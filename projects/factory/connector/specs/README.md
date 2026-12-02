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
  Every connector action commits in a transaction fenced on its process's
  epoch (`Writer.Tx`). The network send after `MarkIssued` is not fenced: a
  process that lost the lock can still be inside the call (`Wire`).
- **Runs and reassignment.** A claim while another run is busy advances the
  work item epoch, marks the busy run `canceling` and makes the new run wait.
  `MarkIssued` refuses a send while any cancellation is pending.
- **Attempts.** Each attempt records its message ID, session and bytes
  before its first send. A definitive refusal returns it to `sending`; a
  retransmission uses the recorded bytes.
- **kagent.** A message in flight can be saved later, refused (busy session
  or no capacity) or never saved. A message ID that kagent holds returns the
  same task. A session runs one non-quiescent task. Replies can be lost.
- **Time.** `LeaseElapse` is the one timing step (assumption T1).

### Invariants

| Invariant | Plain English |
|---|---|
| `OneActiveWriter` | At most one kagent task for the work item is non-quiescent, across sessions, runs and writer epochs. |
| `SendJournaled` | Every message on the wire has a durable attempt row, committed before the call. |
| `RetransmitSameBytes` | Every send of a message ID carries the bytes recorded for it, also after the issue changes. |
| `ClosedMeansStopped` | A closed attempt has no running task, no copy in flight and no queued send. A timed-out reply or an expired reservation alone does not close an attempt. |
| `TypeOK` | Variables stay in their domains. |

`NoReassignedTurnAfterTakeover` is a non-vacuity witness: TLC must find a
state where, after a takeover, a reassigned run's turn ran after the
superseded run closed.

### Broken protocols

`Bug` selects a broken protocol. Each must fail the invariant it targets.

| `Bug` | Breakage | Caught by |
|---|---|---|
| `close_on_timeout` | A lost or timed-out reply closes the attempt and permits a replacement | `ClosedMeansStopped` |
| `expiry_without_scan` | The lease closes an ambiguous attempt without the task scan | `ClosedMeansStopped` |
| `no_cancel_fence` | A reassigned run dispatches and sends while the cancellation is pending | `OneActiveWriter` |
| `rerender_retry` | A retransmission after a refusal renders the current issue text | `RetransmitSameBytes` |

### Assumptions

The model is correct only if these hold. A failure of one is a model defect,
not a pass.

| ID | Assumption | Where the code relies on it |
|---|---|---|
| T1 | `TaskLease` (5 min) exceeds the send timeout (90 s) plus kagent's dispatch reservation (2 min). When it elapses after an issue, every copy is a saved task or is never saved. | `notStartedWithin`, `stepCancellation` |
| K1 | kagent saves at most one task per message ID and one non-quiescent task per session. | `kagent.Send` contract |
| K2 | A terminal task, or a session that kagent reports deleted, has stopped executing. Substrate's NodeGone path does not fully prove this ([ARCHITECTURE.md](../ARCHITECTURE.md#task-reconciliation)). | `confirmCancel`, `forceDelete` |
| D1 | `Writer.Tx` checks the epoch and commits the write atomically on the lock's connection. | `store.Writer` |

### Not modelled

Quota stalls, liveness leases on progress, RevertSession, caller identity
pinning, idle expiry of kagent creation receipts after a day, outbox
delivery, itsaplan redelivery of a known run (it reuses the latest attempt)
and liveness. The next scheduled-agent slices add these where a risk needs
them.

### Results

TLC 2.19 (`tla2tools.jar` 1.7.4), Temurin 21, symmetry over runs and
sessions, a shared 4-core host, 2026-12-02. Every config has two epochs, two runs, two
sessions and two attempts a run.

| Config | Bound | Expect | Distinct states | Wall time |
|---|---|---|---|---|
| `work_item_writer.cfg` (CI) | 3 attempts, no edits | pass | 524,202, depth 43 | 15 s |
| `work_item_writer_edits.cfg` (CI) | 2 attempts, 1 edit | pass | 196,612, depth 33 | 13 s |
| `work_item_writer_witness.cfg` (CI) | 3 attempts | witness reached | 870 | 4 s |
| `work_item_writer_bug_*.cfg` (CI) | 2 or 3 attempts | named violation | 130 to 5,383 | 2 to 4 s each |
| `work_item_writer_large.cfg` (scheduled) | 4 attempts, 1 edit | pass | 26,554,692, depth 56 | 20 min, 1.7 GB RSS |

The large bound used 4 workers on shared cores and finished just inside its
20-minute limit. The scheduled runner needs more workers or a smaller bound.
If it stops early, the driver reports INCOMPLETE.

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

## Replaying a counterexample in Go

1. Read the TLC trace. Each state names its action.
2. Map each action to a step in `writer_replay_test.go`. One `Tick` covers
   all enabled connector actions. Environment actions (`Deliver`,
   `LoseReply`, `Finish`, `Takeover`, `EditIssue`) have their own steps.
3. Add the trace to `TestWriterModelReplay` with the executions and sends it
   must end with. The harness checks the model's invariants after each step.

| Model action | Code |
|---|---|
| `Claim` | `Engine.HandleClaim` |
| `RecordNext` | `Engine.recordNext` |
| `Issue` | `store.MarkIssued` |
| `Wire` | `Tasks.Send` in `Engine.issue` |
| `HandleReply` | `Engine.attach`, `store.MarkNotAccepted` |
| `Reconcile` | `Engine.unresolved` |
| `CloseAttempt` | `Engine.complete`, `Engine.engineeringFailure`, lease abandonment |
| `ConfirmCancel` | `Engine.stepCancellation`, `Engine.confirmCancelTx` |
| `Resume` | `Engine.resumeWaiting` |
| `Takeover`, `Crash` | `Engine.Acquire`, `Engine.Release` |
| `LeaseElapse` | `Engine.checkLeases`, `notStartedWithin` |
