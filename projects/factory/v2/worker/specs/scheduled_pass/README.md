# Scheduled pass model

A TLA+ model of one scheduled pass of Factory v2 with a model turn, from the
firing of its schedule to the effects of its bundle
([scheduled_pass.go](../../workflows/scheduled_pass.go),
[reconcile.go](../../schedules/reconcile.go),
[orphan_sweep.go](../../schedules/orphan_sweep.go),
[apply.go](../../intsec/apply.go)). TLC and everystate check it in CI.

**A clean model check proves the model, not the Go code.** The Go replay test
([scheduled_pass_replay_test.go](../../workflows/scheduled_pass_replay_test.go))
runs the same traces against the real workflow, its real activities, the real
sweep and the real reconcile of the schedule. It also runs 600 seeds of random
faults and events. A change to this protocol updates the model and the replay
traces in the same PR.

## What is modelled

```
 schedule ─▶ sweep ─▶ prepare ─▶ grant ─▶ actor ─▶ worker ─▶ model ─▶ cleanup ─▶ apply ─▶ end
               ▲         │                                               │         │
               │         └─▶ end: no work, no quota                      │         │
               │                      end: no bundle, a cancel ◀─────────┘         │
               └───────────────────── next turn of the firing ─────────────────────┘
```

- **Step.** One action is the end of what the run waits for, with the workflow
  code up to its next wait. Temporal runs that code as one workflow task.
  `Created` also stages the input, `Activated` also writes the egress policy, and
  `CleanupDone` stands for the revoke and the delete.
- **Schedule.** It fires when no run of the pass is open and nobody paused it.
  Each worker that starts writes the schedules of the chart again.
- **Pool.** The model has one worker, which other passes also use. An actor
  holds its worker until Agent Substrate deletes the actor.
- **Sweep.** It deletes each actor that no live grant owns, and that is older
  than 90 seconds. The `orphan-sweep` pass does this every 2 minutes for the
  passes of the factory. Only a run of a private pass can do it for the private
  passes, so it is their first step.
- **Finding.** A private pass gives a finding one ticket and one record. The
  reference of the ticket names the finding and the verdict of the model.
- **Fault.** A step can fail before or after its effect, a window can end, and
  the start of an actor can crash it. The model can give no bundle, or one that
  is not complete. A worker version that cannot replay a run blocks it at any
  step. The limit of the schedule ends that run, and its bundle is lost.

## Properties

| Property | Plain English |
|---|---|
| `PauseHolds` | A schedule that a person paused stays paused after a rollout. |
| `CancelStops` | A cancelled run starts no model. It frees its worker, and applies only a bundle that it already has. |
| `RunKept` | A run fails only for an outage that is longer than its window, or for a turn without a good bundle. Each run says why it ended. |
| `PaidIsApplied` | A run applies each good bundle that it paid for. |
| `OneTicket` | A finding gets one ticket, and then its record. No later turn works on it. |
| `TurnKept` | A turn keeps its grant and its actor until its model ends. |
| `WorkerFreed` | A run tries to free its worker before it waits for the services of the apply, and before it ends. |
| `OrphanSwept` | A private run tries to delete the orphan that it finds. |
| `EachRunEnds` | Liveness: each run ends, so the schedule can fire again. |
| `WorkGoesOn` | Liveness: a finding gets its record when the trouble ends. |

`NoLeakyFiring` is the non-vacuity witness: TLC must end a firing of two turns
after a cleanup that failed.

The model has no clock. `RunKept` says which faults can end a run, and the
replay checks each window. The replay also has two properties of its own.
`TurnsBounded` says that a firing keeps to its number of turns and to their time,
and does not wait for a turn that is over. `RejectHasNoEffect` says that a bundle
that is not complete changes nothing.

## Broken protocols

The first twelve are defects that the model, the replay or the reading for them
found in the code. The PR that added this model fixed them. The code had the
last three rules before.

| `Bug` | Breakage | Caught by |
|---|---|---|
| `unpauses` | A worker that starts resumes a schedule that a person paused | `PauseHolds` |
| `deaf_to_cancel` | The run reads the cancel only after its turn | `CancelStops` |
| `fails_outage` | Three failed attempts of a step end the run | `RunKept` |
| `short_placement` | A run waits 90 seconds for a worker that another pass can hold for 40 minutes | `RunKept` |
| `misreads_exit` | An outage when the actor ends looks like a turn without a bundle | `RunKept` |
| `drops_paid_turn` | An outage at the apply drops the bundle, and a later turn does the work again | `PaidIsApplied` |
| `rewrites_record` | A second attempt of the apply gives the record another text, which the tracker refuses | `RunKept` |
| `files_by_verdict` | A turn looks only for the ticket of its own verdict | `OneTicket` |
| `blind_to_record` | The run does not see the record of a finding that has its ticket | `OneTicket` |
| `short_grant` | The grant expires before the turn ends | `TurnKept` |
| `applies_first` | The turn keeps its worker while the run waits for the apply | `WorkerFreed` |
| `unswept` | Nothing deletes the orphans of the private passes | `OrphanSwept` |
| `cancel_drops_paid` | A cancel after the commit drops the bundle | `PaidIsApplied` |
| `files_blind` | The apply files a ticket and does not look for an earlier one | `OneTicket` |
| `stale_sweep` | The sweep trusts a list of grants that is older than its list of actors | `TurnKept` |

`EachRunEnds` and `WorkGoesOn` have no broken protocol, because everystate
accepts only a failed invariant. The replay has a trace for a schedule without a
limit. The defect of `blind_to_record` was in the client of the tracker, which
[live_wiring_test.go](../../live_wiring_test.go) covers.

## Assumptions

| ID | Assumption |
|---|---|
| A1 | All steps from the grant to the start of the model take one hour at most (`passSetupWindow`). In that time each service comes back, and the run gets a free worker of its pool. After a longer wait the run fails, and the next firing starts from the top. |
| A2 | An outage of the tracker or of factory-artifacts at the apply is shorter than 24 hours (`workItemOutageWindow`). After a longer one the bundle is lost, and a later turn does the work again. |
| A3 | A run that works ends before the limit of the schedule (`turnRunTimeout`, 72 hours). Its waits take 51 hours at most. |
| A4 | A search in the tracker finds a ticket as soon as it exists. When it is late, the key of the request still stops a second ticket with the same reference. |
| A5 | The turn agent tries the upload of its bundle again until factory-artifacts takes it. The run waits for it for 10 minutes after the time of the turn (`passGrantMargin`). An agent that gives up loses the turn. |
| A6 | A later turn gives a good bundle when one turn does not. No rule limits the number of these turns. |

## Not modelled

- The passes without a model turn. Their next firing does the work again.
- A cancel or a terminate of the run in Temporal. A cancel there frees the
  worker, but it also stops the apply. The replay covers it.
- The size of the pool, and the time that an actor holds it after a cleanup that
  failed. Its grant expires 2 hours and 10 minutes after the reservation at most.
  The next sweep deletes the actor then, and the next private run sweeps for the
  private passes.
- A start of an actor that goes on in Agent Substrate when the run ends its wait.
- A second actor for a turn. When the first one crashes, the firing fails, and
  the next one starts another turn.
- What the backend of the factory passes and of the audit does with a bundle.
- A verdict that files no ticket, and one that the apply does not accept.
- A write that the tracker always refuses. The other findings of the turn get
  their ticket and their record, and the run fails at once.
- A pause that comes between the read and the write of a rollout.
- A run that an older worker started. It keeps the steps that its history has
  (`scheduled_pass_open_run.json` and `scheduled_pass_temporal_cancel.json` in
  [replay_test.go](../../workflows/replay_test.go)).

## Results

| Config | Bounds | Distinct states | Time |
|---|---|---|---|
| `scheduled_pass.cfg` | 2 turns | 29,916 (depth 31) | 4 s |
| `scheduled_pass_live.cfg` | 2 turns | 29,916 (depth 31) | 56 s |
| Witness and broken protocols | 1 or 2 turns | TLC stops at the violation | 1 s each |
