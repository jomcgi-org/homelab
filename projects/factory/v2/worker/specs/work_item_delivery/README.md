# Work item delivery model

A TLA+ model of the delivery of one v2 work item, from its first author turn to
a merged PR or a person ([work_item.go](../../workflows/work_item.go),
[activities.go](../../author/activities.go),
[delivery.go](../../author/delivery.go)). TLC and everystate check it in CI.

The [Go replay test](../../workflows/work_item_delivery_replay_test.go) runs
the model's traces against the real workflow and the real author-apply
activities. A change to this protocol updates the model and the replay traces
in the same PR.

The operator stop has its own model
([work_item_stop](../work_item_stop/README.md)).

## Replay a seed

[`TestWorkItemDeliverySimulation`](../../workflows/work_item_delivery_sim_test.go)
runs seeds 0 through 599. The first 512 seeds cover every subset of nine fault
classes. Each seed also selects whether the workflow can continue as new
(`continue`) and whether a person can start another run (`second`).

Set `SIM_SEED` to one signed 64-bit decimal integer. From the repository root,
run this command to see its trace.

```sh
SIM_SEED=511 go test ./projects/factory/v2/worker/workflows -run '^TestWorkItemDeliverySimulation$' -count=1 -v
```

`SIM_FAULTS` replaces the selected classes. Use `none` or a comma-separated
list without spaces or duplicates. Each enabled class can act when the
run reaches the relevant step.

| Class | Fault |
|---|---|
| `refuse` | A dependency refuses a call. |
| `lost` | A call takes effect and loses its answer. |
| `ci` | A required check fails on the head or during a queue removal. |
| `remove` | The queue removes the head independently of a push or a conflict. |
| `main` | A commit on main conflicts with the head. |
| `push` | The formatter or a person pushes. |
| `hold` | A person holds the PR or asks for changes. |
| `author` | A later author turn fails, times out or gives an empty or refused patch. |
| `review` | The review before the push finds a defect, fails or gives no usable report. |

The simulator checks each step and reports the first violation with its
trace and replay command. These overrides expose a defect in the workflow.
The push and removal share a timestamp on the mock clock. `newRemoval`
treats the removal as already handled, and the run queues the same head again.

| `SIM_SEED` | `SIM_FAULTS` | Removal | Violation |
|---|---|---|---|
| 376 | `lost,ci,remove,hold,review,continue` | Merge CI failed | `NoFutileRequeue` |
| 343 | `remove,push,author,continue,second` | Manual | `QueuedIsReady` |
| 580 | `lost,ci,remove,hold,review,continue` | Invalid merge commit | `QueuedIsReady` |

## What is modelled

```
     ┌─ a finding ─┐
     ▼             │
   author ─────▶ review ─▶ publish ─▶ check ◀──────────────── wait
     ▲                                  │                       ▲
     │                                  ├─ another has the PR ──┤
     │                                  ├─ green ─▶ enqueue ────┘
     │                                  ├─ removed, green ─▶ backoff ─▶ enqueue
     └─ a fact to answer ───────────────┤
                                        ├─ cap, or a commit of a person ─▶ report a human gate ─▶ done
                                        └─ merged ─▶ report Done ─▶ done
```

The run answers what it reads. The first row that fits is the answer:

| The PR at the read | Answer |
|---|---|
| merged | end |
| in the queue, or the entry merged and the merge does not show yet | wait |
| conflicts with main | author round from the current main |
| a required check failed | author round |
| a writer asked for changes on this head | author round |
| draft, human gate, missing review report, request for changes on an older head, or checks still running | wait |
| green, and the queue removed it for a fault of the infrastructure | queue it again, two times at most for one head |
| green, and CI failed on its merge with main | author round from the current main |
| green, and a person removed it from the queue | author round |
| green | enqueue |

- **Step.** One action is the end of the activity or timer that the run waits
  for, with the workflow code up to its next wait. Temporal runs that code as
  one workflow task, so no other step comes in between.
- **Review before the push.** This step includes `RunCandidateCI`, which runs
  `pr-checks` first. Failed checks are a finding, and no result of CI changes
  nothing. A finding goes back to the author, two times at most for one push.
  The review after the push is the gate. So a run that has a patch pushes it
  when a review gives no answer, or when the author does not fix the finding.
- **Environment.** CI ends, main moves, and the queue merges or removes the PR.
  The formatter or a person pushes. A writer asks for changes, and a person
  holds the PR. Each can come before each step of the run.
- **Lease.** A push names the head that the run read. After a push of another
  writer the run reads the PR again.
- **Fault.** An activity can fail, or lose its answer. The run tries it again.
  After a failed turn the run reads the PR again.

## Properties

| Property | Plain English |
|---|---|
| `RoundHasCause` | Each author turn answers a finding of the review before the push, or a fact about the PR's head that no round answered. |
| `NoFutileRequeue` | A head that failed CI in the queue does not go back to the queue. |
| `WaitHasOwner` | The run waits only while CI, the queue, GitHub or a person has the PR. |
| `RoundsBounded` | After two rounds a person gets the PR. |
| `EndIsKnown` | The tracker has a human gate for an open PR that the run leaves, and Done for a merged one. |
| `RunSurvives` | An outage, a lost answer, a failed later round or a moved head does not fail the run. The run pushes each patch that it has. |
| `NoLostCommit` | No push removes a commit of a person. |
| `QueuedIsReady` | The queue has only a head that is green, with no hold and no open removal. |
| `RunEnds` | Liveness: each run ends. |

`NoRepairedMerge` is the non-vacuity witness: TLC must merge a PR after an
author round and a re-queue.

## Broken protocols

Each one is a defect that the model, the replay or the reading for them found
in the workflow. The PR that added the protocol to this model fixed it.

| `Bug` | Breakage | Caught by |
|---|---|---|
| `restarts` | A run that continues as new starts with an author round | `RoundHasCause` |
| `rereads_removal` | GitHub shows the last removal for ever, and each read starts one more round | `RoundHasCause` |
| `landing_round` | The queue merged the PR, and the run reads the entry's end as a removal | `RoundHasCause` |
| `pinned_base` | A round for a conflict starts from the base of the first turn | `RoundHasCause` |
| `blames_author` | A review before the push gives no report, and the author gets another turn | `RoundHasCause` |
| `requeues_red` | A head that failed CI on its merge with main goes back to the queue | `NoFutileRequeue` |
| `uncapped_queue` | A round after a removal ignores the cap | `RoundsBounded` |
| `ignores_red` | The run waits for a check that failed | `WaitHasOwner` |
| `ignores_conflict` | The run waits for a PR that conflicts with main | `WaitHasOwner` |
| `keeps_head` | The run keeps the head of its own push after the formatter pushed | `RunSurvives` |
| `blind_create` | After a lost answer the run creates the PR a second time | `RunSurvives` |
| `aborts_push` | A failed push aborts its intent, and the next attempt cannot settle it | `RunSurvives` |
| `fails_poll` | One failed read of the PR fails the run | `RunSurvives` |
| `fails_turn` | One failed turn of a later round fails the run | `RunSurvives` |
| `fails_review` | A review before the push fails, and the run fails with its patch | `RunSurvives` |
| `drops_patch` | The turn that must fix a finding fails, and the run ends without the patch that it has | `RunSurvives` |
| `silent_park` | A later round without a patch ends the run and tells nobody | `EndIsKnown` |
| `silent_report` | The tracker is down, and the run ends without its human gate or Done | `EndIsKnown` |
| `no_lease` | A push does not name the head that it replaces | `NoLostCommit` |
| `blind_enqueue` | The enqueue does not read the checks and holds again | `QueuedIsReady` |

`RunEnds` has no broken protocol, because everystate accepts only a failed
invariant.

## Assumptions

| ID | Assumption |
|---|---|
| A1 | An outage of GitHub, factory-artifacts, the push guard or the tracker is shorter than 24 hours (`workItemOutageWindow`). After a longer one the run fails. |
| A2 | The turn agent and the formatter commit under their own git names (`factoryCommitters`). A commit with another name is of a person. |
| A3 | CI, the queue and GitHub end what they start, and a person releases a hold in the end. CI runs a cancelled check again. |
| A4 | GitHub drops the queue entry when the head moves, and shows that removal before the run reads the PR again. |
| A5 | Nobody holds the PR between the read and the mutation of one enqueue. GitHub's mutation names the head, and not the holds. |

## Not modelled

- The operator stop, `/steer` and `/decide`.
- The grant, the actor and the review slot of a turn. The replay checks that a
  review asks for the one place of its pool.
- A person who closes the PR or changes its base. The run ends as `closed`, or
  waits.
- A queue conflict with a PR ahead of this one. The run answers it as a
  conflict with main.
- A run that fails before its first patch. The dispatcher starts the item
  again.
- A second run, which a person starts when the PR of the first is still open.
  The replay has it (`TestWorkItemDeliveryStartsAgain` and the seeds).
- The rollout. A run of an older worker keeps the steps that its history has
  (`work_item_open_run.json` in [replay_test.go](../../workflows/replay_test.go)).

## Results

| Config | Bounds | Distinct states | Time |
|---|---|---|---|
| `work_item_delivery.cfg` | 2 rounds, 2 fixes before a push, 2 re-queues, 2 commits or holds of others, 2 conflicts, 2 faults | 180,641 (depth 36) | 22 s |
| Witness and broken protocols | 1 of each | TLC stops at the violation | 1 s each |
