# Engine gate pool specs

`pool_sweep.tla` models the orphan sweep of the gate pool
([`pool.go`](../pool.go)). It found that a `List` response from before a
handout made the sweep delete a child that still served a request
(HOME-1457). The model extends the pack
[`SubstratePool.tla`](../../../../../../../bazel/tla/packs/SubstratePool.tla).

**A clean model check proves the model, not the Go code.**
[`pool_replay_test.go`](../pool_replay_test.go) runs the counterexample
against the real pool and the fake ate API. A change to the sweep updates the
model and the replay trace in the same PR.

## What is modelled

One child, from its handout to its delete:

```mermaid
stateDiagram-v2
    [*] --> fresh: Handout
    fresh --> old: GraceElapse
    old --> orphan: Sweep, first sighting
    orphan --> doomed: Sweep, second sighting
    doomed --> [*]: Delete
    fresh --> [*]: ChildExit
    old --> [*]: ChildExit
    fresh --> orphan: Bug prune_without_grace
```

- `Handout` puts the child in the API and in the `served` map, inside its
  grace window.
- `List` takes a snapshot of the API. `Sweep` uses it later, under the pool
  lock. A `Handout` can run between the two.
- `Sweep` marks a child that the snapshot names and that has no entry inside
  its grace window. The second mark queues a delete. Then it drops entries
  from `served`: the correct protocol drops an entry only when the snapshot
  does not name the child and the grace window is over.
- `Bug = "prune_without_grace"` is the gate before HOME-1457. `Sweep` drops
  each entry that the snapshot does not name. The child then has no entry, so
  the next two sweeps mark and delete it.

## Invariants

| Invariant | Plain English |
| --- | --- |
| `NoLostChild` | The gate tracks each child that the API holds. |
| `NoFreshChildDoomed` | The sweep queues no delete for a child inside `SweepGrace` of its handout. |
| `TypeOK` | Variables stay in their domains. |

`NoOldChildDoomed` is the non-vacuity witness. TLC must reach a delete of a
child that outlived its grace window.

| Config | `Bug` | Expect |
| --- | --- | --- |
| `pool_sweep.cfg` | `none` | pass, 530 distinct states |
| `pool_sweep_witness.cfg` | `none` | `NoOldChildDoomed` violated |
| `pool_sweep_bug_prune_without_grace.cfg` | `prune_without_grace` | `NoLostChild` violated in 3 steps |
| `pool_sweep_bug_prune_without_grace_swept.cfg` | `prune_without_grace` | `NoFreshChildDoomed` violated in 7 steps |
| `pool_sweep_bug_short_grace.cfg` | `short_grace` | `NoLostChild` violated: G1 is necessary |

## Assumptions

The model is correct only if these hold.
[`tla-manifest.toml`](tla-manifest.toml) maps each ID and each action to its
Go symbol, and `pool_sweep_lint_test` checks that the symbols exist.

| ID | Assumption | Code |
| --- | --- | --- |
| A1 | Only this pod creates children with its prefix, and it never uses a name again. | `pool.newName`, `config.prefix` |
| A2 | A child is in a tracked set before its `Create` call: `creating` on the pool path, `served` on path A. | `pool.replenish`, `pool.fallbackChild` |
| G1 | `SweepGrace` is longer than the age of a `List` response at its sweep, plus the time path A takes from its handout to its `Create`. The defaults give 60 s against 10 s (`--api-call-timeout`) plus 5 s (`--max-deadline`). `config.validate` does not check it. | `parseConfig`, `config.validate` |

## Code anchors

[`tla-manifest.lock.json`](tla-manifest.lock.json) holds the hashes of the
symbols that [`tla-manifest.toml`](tla-manifest.toml) anchors, and
`pool_sweep_drift_test` prints each anchor that changed
([procedure](../../../../../../../projects/factory/connector/specs/README.md#code-anchors)).

## Not modelled

- Waiting and creating children. The sweep never deletes them, so the model
  starts a child at its handout.
- `release`, the recycler and the startup cleanup.
- A failed or dropped delete. The next sweep queues it again.
- The pack's `CapacityRespected`. The gate does not size its pool from the
  `served` map, so the configs set `Size` to the count of names.
- Liveness: the model does not prove that a spent child is deleted in the end.

## Run

```
ci test -- //projects/home-cluster/platform/substrate/egress-scan/gate/specs/...
ci test -- //projects/home-cluster/platform/substrate/egress-scan/gate:gate_test
```

Each config has a `tlc_test` and an `_everystate` sibling. `gate_test` holds
`TestPoolSweepModelReplay`. It uses fakes only and needs no database.

## Replay a counterexample in Go

| Model action | Replay step | Code |
| --- | --- | --- |
| `List`, then `Sweep` | `sweep(nil)` | `pool.sweep` |
| `List`, `Handout`, `Sweep` | `sweep(handout)`: the fake API runs the handout after it read the list | `fakeAPI.afterList` |
| `Handout` | `fallback` or `replenishThenClaim` | `pool.fallbackChild`, `pool.claim` |
| `GraceElapse` | the fake clock moves past `SweepGrace` | `fakeClock.advance` |
| `ChildExit`, `Delete` | the fake API drops the child | `fakeAPI.exit` |

The harness checks `NoLostChild` and `NoFreshChildDoomed` after each step.
