# Merge queue delivery model

A TLA+ model of the connector's merge queue cycle for one factory PR
(HOME-1513). TLC and everystate check it in CI.

**A clean model check proves the model, not the Go code.** The Go replay
test ([queue_replay_test.go](../../dispatch/queue_replay_test.go)) runs the
same traces against the real engine, store and fake GitHub. A change to this
protocol updates the model and the replay traces in the same PR.

## What is modelled

```
             Enqueue (both checks green, not barred, no conflict)
   review ─────────────────────────────────────────────▶ queued ──QueueMerge──▶ merged
     ▲  ▲                                                   │
     │  │ Requeue (infra, < 2 times, still green)           │ QueueRemove(reason)
     │  └───────────────────────────────────────────────────┤
     │                                                       ▼
     │   CoderPush (new head)                     Eject: bar the head, then
     └──────────────────────── round ◀─────────── review round (ci, infra at cap)
                                 │                rebase round (conflict, invalid)
                       CoderIdle │                or a cap: surfaced
                                 ▼
                     barred or conflicting head: surfaced (alert)
```

- **Removal reasons.** The connector classes GitHub's reason
  (`queueRemovalClass`). `infra` is `failed_checks` with no failed required
  CI check in the merge group (on 2026-12-03 only the reviewer's group check
  failed, under its rate limit), a timeout or another queue-side reason.
  `ci` is `failed_checks` with a failed required CI check. `conflict` is
  `merge_conflict`. `invalid` is `invalid_merge_commit`: the branch holds a
  merge commit, which the REBASE merge method cannot apply, as on #9276.
  The connector's response:

  | Reason | Response |
  | --- | --- |
  | `failed_checks` with no failed required CI check in the group, a timeout or another queue-side reason | Re-queue the same head after 5 min, then 10 min, at most 2 times, while both required checks stay green. The third removal bars the head, raises `FactoryMergeQueueNeedsPerson` and starts a review round. |
  | `failed_checks` with a failed required CI check in the group | Review round with the CI evidence. |
  | `merge_conflict`, `invalid_merge_commit` | Rebase round that rebuilds the PR as one commit on the base (`git merge --squash`, `--force-with-lease`). No rebase round left: the alert. |
  | `manual`, or no reason read | Review round, as before HOME-1513. |

- **Defects.** A head can conflict (GitHub reports CONFLICTING, and the gate
  stays closed) or hold a merge commit (GitHub reports it as mergeable, so
  only the queue finds it). A rebase round push has neither. A review round
  push or a person's push can bring a merge commit.
- **Environment.** CI and the reviewer finish with any verdict, also on a
  new head. main can move, also while the head conflicts
  (`BaseMovesPastConflict`): the conflict event is keyed on the head and
  base pair, so the new pair can start one more rebase round within the
  rebase cap (HOME-1817). A person can push or stop delivery at any time.
- **Fairness.** The connector, CI, the reviewer, the queue and a running
  round make progress. People, pushes and base moves need not happen.

## Properties

| Property | Plain English |
|---|---|
| `RequeueBounded` | The re-queues of one head stay at or below the cap (2). |
| `StoppedNeverEnqueued` | No enqueue or re-queue happens while delivery is stopped. |
| `QueuedHeadGreen` | A head is in the queue only while both required checks are green on it. |
| `NoSilentPark` | A live PR is never out of the queue at a barred head, with no round and no removal to handle, unless a person was told. |
| `GreenHeadProgress` | Liveness: a green head out of the queue is eventually queued, merged, replaced, stopped or surfaced. A round that pushes nothing is no progress. |
| `TypeOK` | Variables stay in their domains. |

`NoMergeAfterRequeue` is the non-vacuity witness. TLC must merge a head
that the connector re-queued.

## Broken protocol

| `Bug` | Breakage | Caught by |
|---|---|---|
| `conflict_only` | A stale head fails CI, gets a repair round and parks if the round pushes nothing. | `NoStuckStalePR` |
| `bar_head` | The protocol before HOME-1513. Every removal bars the head and starts a review round, also for `invalid_merge_commit`. A round that pushes nothing parks the PR with only an issue comment. | `NoSilentPark` and `GreenHeadProgress` |

TLC's shortest counterexample for `bar_head`: the head turns green and
enters the queue, the queue removes it with a CI failure, the review round
pushes nothing, and the PR parks at the barred head. The replay test runs
this trace as `bar_head_counterexample`.

`everystate.sh` accepts only a safety violation for an expected failure, so
CI checks `bar_head` against `NoSilentPark`. TLC and everystate also find
the liveness violation; see Results.

## Assumptions

| ID | Assumption | Where the code relies on it |
|---|---|---|
| R1 | The latest `RemovedFromMergeQueueEvent` on the PR is the removal of the head the connector enqueued last. A lagging timeline can show an older removal; the cap bounds the cost. | anchor `R1` in [`tla-manifest.toml`](tla-manifest.toml) |
| R2 | The outbox key of a re-queue commits before the enqueue call and is never deleted, so the count survives restarts. | anchor `R2` |
| R3 | The checks of one head do not change while it waits. A re-run that turns a check red closes the gate before a re-queue. | `requeueAfterRemoval` reads the checks again |

## Not modelled

The backoff times (5 and 10 minutes), the review-cap deferral of HOME-756,
human holds, the idle-round retry, the activation trailer and other PRs in
the same merge group.

## Results

TLC 2.19 (`tla2tools.jar` 1.7.4), Temurin 21 and everystate 0.4.6, 2 workers,
2026-12-04, before `BaseMovesPastConflict` (HOME-1817). CI checks the
current model; the state counts below are from that run. Bounds: 4 heads, re-queue cap 2, review cap 3, rebase cap 2.

| Config | Expect | Result |
|---|---|---|
| `merge_queue.cfg` (CI) | pass, with `GreenHeadProgress` | 7,786 distinct states, depth 22 (TLC) |
| `merge_queue_conflict_only.cfg` (CI) | `NoStuckStalePR` violated | depth 5 (TLC) |
| `merge_queue_witness.cfg` (CI) | `NoMergeAfterRequeue` violated | depth 7 |
| `merge_queue_bug_bar_head.cfg` (CI) | `NoSilentPark` violated | depth 7 |
| `bar_head` with only `GreenHeadProgress` (manual) | temporal property violated | 3,401 distinct states; everystate exit 13 |

## Running

```
ci test -- //projects/factory/connector/specs/merge_queue/...
```

The [connector specs README](../README.md) describes `tlc_test`, the
everystate sibling, the lint test and the drift lock.
