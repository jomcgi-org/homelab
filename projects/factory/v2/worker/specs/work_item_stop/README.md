# Work item stop model

A TLA+ model of an operator stop of one v2 work item (HOME-138-1), from the
moment that the run accepts it to a closed PR
([work_item.go](../../workflows/work_item.go),
[activities.go](../../author/activities.go),
[compensation.go](../../author/compensation.go)). TLC and everystate check it
in CI.

**A clean model check proves the model, not the Go code.** The Go replay test
([work_item_stop_replay_test.go](../../workflows/work_item_stop_replay_test.go))
runs the same traces against the real workflow and the real author-apply
activities. It also runs 600 seeds of random faults and events. A change to
this protocol updates the model and the replay traces in the same PR.

## What is modelled

```
   admit ─▶ author ─▶ publish ─▶ check ─▶ enqueue ─▶ wait
              ▲                   │  ▲      ▲          │
              └─── new round ─────┤  └──────│── poll ──┘
                                  └▶ backoff┘

   an accepted stop, from each state above
       └─▶ fence: stop_generation + 1 ─▶ settle: leave the queue, close the PR ─▶ stopped
```

- **Step.** One action is the end of the activity, timer or select that the
  run waits for, with the workflow code up to its next wait. Temporal runs that
  code as one workflow task, so no other step comes in between.
- **Stop.** A stop signal waits in its channel until the run reads it. An
  update (`/steer` with `stop`, `/decide` with `stop` or `cancel`) sets a flag
  at once.
- **Fence.** Each write carries the generation that the run knows.
  factory-artifacts refuses it when the item has a newer generation, also a
  write of a later run.
- **Environment.** The queue merges or removes the PR, and a person closes it,
  at any time. An activity can lose its answer or use all its attempts. The
  dispatcher can start the item again.

## Properties

| Property | Plain English |
|---|---|
| `NoWriteAfterStop` | No push, PR or enqueue starts after the run accepted a stop, and none passes a fence that is newer than the run. |
| `StopSettled` | After an accepted stop, no run of the item ends before the fence is up, and none leaves an open or a queued PR. |
| `StopReported` | The run that accepted the stop ends as `stopped`, so the dispatcher does not start the item again. |
| `StopEnds` | Liveness: an accepted stop ends the run. |

`NoUnknownPRClosed` is the non-vacuity witness: TLC must reach a stop that
closes a PR whose number the run never got.

## Broken protocols

The first five are defects that the model and the replay found in the
workflow. The PR that added this model fixed them.

| `Bug` | Breakage | Caught by |
|---|---|---|
| `deaf_backoff` | The wait before a re-queue reads only signals, so the run enqueues the PR after an update stopped it | `NoWriteAfterStop` |
| `unread_stop` | The run reads no stop between a green status and the enqueue | `NoWriteAfterStop` |
| `dropped_stop` | A run that ends for another reason forgets the stop. After a failure the dispatcher starts the item again | `StopSettled` |
| `gives_up` | The fence and the compensation have three attempts, so an outage of seconds fails the run and leaves the PR open | `StopSettled` |
| `blind_settle` | The compensation goes on when it cannot read the intents or the branch, and misses the PR | `StopSettled` |
| `undrained_continue` | The run continues as new and does not read its channel | `StopSettled` |
| `no_fence` | The activities do not compare the generation | `NoWriteAfterStop` |

## Assumptions

| ID | Assumption |
|---|---|
| A1 | An activity attempt makes no GitHub write after its `StartToClose` deadline. |
| A2 | An outage of factory-artifacts or GitHub is shorter than 24 hours (`workItemOutageWindow`). After a longer one the run fails with the stop open. |
| A3 | Temporal refuses to close a run that has an unread signal. The run also waits for its update handlers before it ends or continues as new. |
| A4 | The dispatcher retries a failed item while Temporal retains fewer than three failures. After three it hands the item to Joe. Temporal deletes old runs after 7 days. |

## Not modelled

- The turn's grant, actor and review slot. A stop cancels the turn, and the
  turn's own cleanup releases them.
- A cancel or a terminate of the workflow in Temporal. Neither is a stop: the
  run raises no fence and closes no PR.
- A `/decide` stop whose tracker write is in progress. It counts as a stop when
  its handler ends.
- A person who opens the PR again after the stop.
- The cost of a stopped item that starts again after 7 days: one author turn,
  which the fence then refuses.

## Results

| Config | Bounds | Distinct states | Time |
|---|---|---|---|
| `work_item_stop.cfg` | 3 runs, 4 faults | 3,509 (depth 24) | 1 s |
| Witness and broken protocols | 2 runs, 2 faults | TLC stops at the violation | 1 s each |
