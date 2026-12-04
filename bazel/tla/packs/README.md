# TLA+ packs

Each pack is a TLA+ module for one hazard that repeats in the homelab code.
A spec extends a pack and gets its variables, actions and invariants. The
spec does not model the hazard again.

**A clean model check proves the model, not the code.** A pack is correct
only if its assumptions hold for the code. Read the assumptions before you
use a pack.

| Pack | Hazard |
| --- | --- |
| [`GoSqlAdvisoryLock.tla`](GoSqlAdvisoryLock.tla) | A pooled Go connection returns to the pool with a PostgreSQL session lock |
| [`PostgresTx.tla`](PostgresTx.tla) | A crash between a commit and an RPC |
| [`GitHubPR.tla`](GitHubPR.tla) | A check or an approval counts for a head it did not read |
| [`SubstratePool.tla`](SubstratePool.tla) | A stale List prunes a child from a local map |
| [`K8sController.tla`](K8sController.tla) | Stale caches, reused names and split status writes |

## Use a pack

```starlark
load("//bazel/tla:lint.bzl", "tla_spec_tests")

tla_spec_tests(
    name = "lease_lint_test",
    spec = "lease.tla",
    modules = ["//bazel/tla/packs:GoSqlAdvisoryLock.tla"],
    tests = [...],
)
```

```tla
EXTENDS GoSqlAdvisoryLock

Init == LockInit /\ myState = ...
Next == \/ LockNext /\ UNCHANGED myVars
        \/ MyAction /\ UNCHANGED lockVars
```

- Each pack prefixes its operators (`Lock`, `Tx`, `Pr`, `Pool`, `Ctl`). The
  invariant names have no prefix.
- Each pack declares the constant `Bug`. The spec's configs set it to
  `"none"` or to one broken protocol of the pack. A spec can add its own
  values.
- A spec that needs two packs uses `INSTANCE` for the second one, with
  `WITH Bug <- ...`. Two packs in one `EXTENDS` declare `Bug` twice.
- [`selftest/`](selftest/) checks each pack alone: a clean config, a
  non-vacuity witness and one config for each broken protocol. TLC and
  everystate run each config in about one second.

## GoSqlAdvisoryLock

Use it when Go code calls `pg_try_advisory_lock` or `pg_advisory_lock` on a
`*sql.Conn` from `db.Conn(ctx)`, and holds the lock across statements as a
lease.

Assumptions:

- A `*sql.Conn` is one PostgreSQL session until it is closed.
- `conn.Close()` returns the session to the idle pool. The session keeps its
  advisory locks.
- A session ends, and PostgreSQL releases its locks, only when the pool
  drops it. The code does that with `conn.Raw` returning
  `driver.ErrBadConn`.
- The lock stacks: a second `pg_try_advisory_lock` on the session that holds
  it succeeds, and each call needs one unlock.
- An owner holds one connection at a time.
- Not modelled: a session that the server or the network ends while an
  owner acts as lease holder. A spec that needs it adds a fencing token.

| Invariant | Meaning |
| --- | --- |
| `IdleConnHoldsNoLock` | An idle session holds no lock. |
| `LockHeldByLeaseHolder` | The session with the lock is checked out by the lease holder. |
| `LeaseAcquirableWhenUnowned` | When no owner holds the lease, no session holds the lock. |
| `LockDepthAtMostOne` | No session stacks the lock. |
| `OneLeaseHolder` | At most one owner holds the lease. |

`LeaseAcquirableWhenUnowned` is the safety form of "the lease is eventually
acquirable". In a violating state each try-lock from another session fails,
and no owner is going to unlock. The lease returns only when the pool hands
that session out again, or drops it.

`Bug = "bare_close"`: the release path calls `conn.Close()` while the lock
is held, for example after an unlock that failed on a cancelled context.

## PostgresTx

Use it when code commits a row and also calls another service for the same
unit of work: `tx.Commit()` near an RPC, an outbox or journal table, or a
retry loop around a call that changes state elsewhere.

Assumptions:

- One SQL transaction commits all of its writes or none.
- A process can crash between any two steps. It loses its memory and keeps
  its committed rows.
- The network loses, delays and repeats messages. It does not corrupt them.
- The receiver stores each idempotency key that it applied, with no expiry.
- The relay sends a queued journal row again until it reads an
  acknowledgement.

| Invariant | Meaning |
| --- | --- |
| `EffectAtMostOnce` | The receiver applies each op at most once. |
| `EffectImpliesCommitted` | No effect exists without its committed state change. |
| `CommittedHasJournal` | A committed op has a journal row, or a live process still plans to write it. |
| `DeliveredMeansApplied` | A delivered journal row names an applied effect. |

`CommittedHasJournal` is the safety form of "a committed op is eventually
delivered". In a violating state no process knows that the effect is owed.

| `Bug` | Broken protocol | Violates |
| --- | --- | --- |
| `split_commit` | The state change and the journal row commit in two transactions | `CommittedHasJournal` |
| `rpc_before_commit` | The RPC leaves before the commit | `EffectImpliesCommitted` |
| `fresh_key_retry` | Each retry carries a new idempotency key | `EffectAtMostOnce` |

## GitHubPR

Use it when code decides that a pull request can merge: it reads check
runs, reviews, labels or the merge queue, or it stores a verdict for a PR.
The pack models rule `FACT-11` in
[`projects/factory/INVARIANTS.yaml`](../../../projects/factory/INVARIANTS.yaml):
a pass and an approval count only for the head commit they name.

Assumptions:

- A check run and a review each read one head SHA and report later.
- A push can move the head to any other SHA at any time, also to an older
  one (force-push). A result recorded for a SHA counts again when that SHA
  is the head again.
- GitHub removes a PR from the merge queue when its head changes.
- The merge queue merges the branch head.
- A hold is a human decision. Only a human lifts it.

| Invariant | Meaning |
| --- | --- |
| `PassNamesItsHead` | A recorded pass names a SHA that a check run passed on. |
| `ApprovalNamesItsHead` | A recorded approval names a SHA that a reviewer read. |
| `MergedHeadGated` | The merged SHA passed its check and has its approval. |
| `HoldBlocksMerge` | A PR never merges while a human wants a hold. |

| `Bug` | Broken protocol | Violates |
| --- | --- | --- |
| `check_binds_latest` | A check result lands on the head at report time | `PassNamesItsHead` |
| `approval_binds_latest` | An approval lands on the head at submit time | `ApprovalNamesItsHead` |
| `stale_queue_entry` | A push leaves the PR in the merge queue | `MergedHeadGated` |
| `push_clears_hold` | A push rebuilds the gate state without the hold | `HoldBlocksMerge` |

## SubstratePool

Use it when a controller keeps a local map of the children it created (a
Go `map` or a `sync.Map` field next to `Create` calls) and removes entries
from the result of a `List` call.

Assumptions:

- Only this controller creates children. It never reuses a child name.
- `Create` and the map insert are one step for the controller.
- A `List` response names the children that the API held at one moment. The
  controller can use it after later creates.
- G1: the grace window is longer than the age of any `List` response in
  use. The pack keeps a child young while a response that does not name it
  is in hand.
- The controller decides how many children to create from its map.

| Invariant | Meaning |
| --- | --- |
| `NoLostChild` | The map holds each child that the API holds. |
| `CapacityRespected` | The API holds at most `Size` children. |

| `Bug` | Broken protocol | Violates |
| --- | --- | --- |
| `prune_without_grace` | A prune drops each child that the response does not name | `NoLostChild`, then `CapacityRespected` |
| `short_grace` | The grace window ends while the stale response is in hand | `NoLostChild` |

## K8sController

Use it when a controller creates child objects with fixed names, reads
them from an informer cache or a `List`, deletes old ones and writes status
conditions.

Assumptions:

- The cache shows a past state of the API for each name. It catches up at
  any time.
- The API gives each object a new UID. A name can hold a new object after a
  delete.
- A delete with a UID precondition fails when the name holds another UID.
- A reconcile can run again from the same stale cache.
- A parent rollout continues only when the status is Ready and not
  Degraded.

| Invariant | Meaning |
| --- | --- |
| `AdoptedIsCurrent` | The child the controller treats as current is the API object of that name, built for the current generation. |
| `StatusConsistent` | Ready and Degraded never hold together. |

| `Bug` | Broken protocol | Violates |
| --- | --- | --- |
| `alias_already_exists` | `AlreadyExists` on create counts as success | `AdoptedIsCurrent` |
| `delete_without_uid` | A delete by name, from a stale cache, removes the new object | `AdoptedIsCurrent` |
| `partial_status` | One code path writes Ready, another sets Degraded, and no path clears it | `StatusConsistent` |

## Add a pack

1. Write `Name.tla` with constants, prefixed operators and a `NameBugs` set.
   In its first 40 lines, put one comment line
   `\* preflight-markers: <lowercase words, comma-separated>` with the code
   words that call for the pack.
2. Write `selftest/NameSelfTest.tla`, a clean config, a witness config and
   one config for each broken protocol.
3. Add the pack to `_PACKS` in [`selftest/BUILD`](selftest/BUILD).
4. Add a section here: the code pattern, the assumptions, the invariants.
5. Run `ci test -- //bazel/tla/...`.

The lint test of each pack ([`lint_spec.py`](../lint_spec.py)) fails when a
`Bug` value changes no action, or when the witness or the broken configs are
missing.
