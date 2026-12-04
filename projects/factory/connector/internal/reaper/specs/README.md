# Worker reaper lease specs

`reaper_lease.tla` models the worker reaper's lease
([`lease.go`](../lease.go)). It found that `Lease.Close` and two error paths
of `TryLease` returned a PostgreSQL session to the `*sql.DB` idle pool with
the session advisory lock still held (HOME-1457). The process then held the
lease on a connection that no code used. The model extends the pack
[`GoSqlAdvisoryLock.tla`](../../../../../../bazel/tla/packs/GoSqlAdvisoryLock.tla).

**A clean model check proves the model, not the Go code.**
[`lease_test.go`](../lease_test.go) runs the counterexample against the real
lease code and a real PostgreSQL. A change to the lease updates the model and
the replay traces in the same PR.

## What is modelled

One connection of one reaper process, from `TryLease` to its return:

```mermaid
stateDiagram-v2
    [*] --> out: Checkout
    out --> leader: Acquire (lock granted, epoch raised)
    out --> locked: AcquireFails (lock granted, epoch write failed)
    out --> idle: Close (another session holds the lock)
    leader --> unlocked: Unlock
    locked --> unlocked: Unlock
    unlocked --> idle: Close
    leader --> closed: Discard (unlock did not confirm)
    locked --> closed: Discard
    out --> closed: Discard (try-lock answer lost)
    leader --> idle: Bug bare_close
    locked --> idle: Bug bare_close
```

- `idle` is a session in the pool. `closed` is a session that PostgreSQL
  ended, so its locks are free.
- Two owners and two sessions. An owner is one reaper process.
- `epoch` is the row in `reaper_writer`. `Acquire` raises it and gives the
  owner a `Lease` with that value.
- `Bug = "bare_close"` is the reaper before HOME-1457: `Close` runs with the
  lock held.

## Invariants

| Invariant | Plain English |
| --- | --- |
| `IdleConnHoldsNoLock` | A session in the idle pool holds no advisory lock. |
| `LeaseAcquirableWhenUnowned` | When no owner holds the lease, no session holds the lock, so the next `TryLease` wins. |
| `LockDepthAtMostOne` | No session takes the lock twice. One unlock releases the lease. |
| `LockHeldByLeaseHolder` | The session with the lock is checked out by the owner that took it. |
| `OneLeaseHolder` | At most one owner holds the lease. |
| `CurrentEpochHoldsLock` | The owner whose `Lease` has the current epoch holds the lock. |
| `TypeOK` | Variables stay in their domains. |

`NoLeaseAfterRelease` is the non-vacuity witness. TLC must reach a second
lease on another session, after a full release left the first session idle.

| Config | `Bug` | Expect |
| --- | --- | --- |
| `reaper_lease.cfg` | `none` | pass, 224 distinct states |
| `reaper_lease_witness.cfg` | `none` | `NoLeaseAfterRelease` violated |
| `reaper_lease_bug_bare_close.cfg` | `bare_close` | `IdleConnHoldsNoLock` violated in 3 steps |
| `reaper_lease_bug_bare_close_unacquirable.cfg` | `bare_close` | `LeaseAcquirableWhenUnowned` violated in 3 steps |
| `reaper_lease_bug_bare_close_stacked.cfg` | `bare_close` | `LockDepthAtMostOne` violated in 5 steps |

## Assumptions

The model is correct only if these hold.
[`tla-manifest.toml`](tla-manifest.toml) maps each ID and each action to its
Go symbol, and `reaper_lease_lint_test` checks that the symbols exist.

| ID | Assumption | Code |
| --- | --- | --- |
| S1 | A `Lease` keeps one `*sql.Conn`, and that is one PostgreSQL session until the pool closes it. | `Lease` |
| S2 | The unlock runs on the lease's session, with its own 5-second context. A cancelled scan context does not stop it. | `release`, `releaseTimeout` |
| S3 | `conn.Raw` with `driver.ErrBadConn` makes the pool close the session, and PostgreSQL then frees its locks. | `discard` |
| E1 | A write under the lease checks the epoch in its transaction. This covers a session that the server ends while the owner still has its `Lease`. | `Lease.begin` |

## Code anchors

[`tla-manifest.lock.json`](tla-manifest.lock.json) holds the hashes of the
symbols that [`tla-manifest.toml`](tla-manifest.toml) anchors, and
`reaper_lease_drift_test` prints each anchor that changed
([procedure](../../../specs/README.md#code-anchors)).

## Not modelled

- A session that the server or the network ends. E1 covers it.
- The deletion journal and the scan.
- A process crash. PostgreSQL ends every session of the process.
- Liveness: the model does not prove that a reaper takes a free lease.

## Run

```
ci test -- //projects/factory/connector/internal/reaper/specs/...
ci test -- //projects/factory/connector/internal/reaper:reaper_test
```

Each config has a `tlc_test` and an `_everystate` sibling. `reaper_test`
needs the `pgtest` PostgreSQL seam (`@postgres_test`): the three lease tests
in `lease_test.go` use a real server, because the hazard is the server's
session state.

## Replay a counterexample in Go

`TestReaperLeaseModelReplay` gives each owner its own `*sql.DB`. After each
step it reads `pg_locks` from a third connection and checks
`LeaseAcquirableWhenUnowned` and `OneLeaseHolder`.

| Model actions | Replay step |
| --- | --- |
| `Checkout`, `Acquire` | `acquire`: `TryLease` returns a `Lease` |
| `Checkout`, `Close` with the lock held elsewhere | `standby`: `TryLease` returns nil |
| `Checkout`, `AcquireFails`, then the release path | `acquireFails`: the test renames `reaper_writer`, so the epoch write fails |
| `Unlock`, `Close` | `closeLease`: `Lease.Close` |
| `Discard` | `breakUnlock`, then `closeLease`: the role cannot run `pg_advisory_unlock` |

At the start of every scan, the holder reads the writer epoch on the session
that acquired the advisory lock. A failed read or epoch mismatch ends the
pass with `ErrNotLeader`, including when there are no expired suspensions,
configured pools or fresh census. The loop releases the lease before applying
the census. Deletion still checks the epoch when it journals the operation.
`Lease.finish` has no epoch check. It uses the same reserved session, which
holds the lock until release. If PostgreSQL ends that session, the update
fails and the next holder can retry the unfinished operation.
