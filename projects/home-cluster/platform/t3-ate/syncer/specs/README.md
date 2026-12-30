# T3 thread syncer specs

`thread_sync.tla` models what one pass of `t3-ate-sync` may conclude from the
bridge and from T3, and what it must keep in its state file
([`syncer.go`](../syncer.go), [`state.go`](../state.go)).

**A clean model check proves the model, not the Go code.**
[`thread_sync_replay_test.go`](../thread_sync_replay_test.go) runs the
counterexample of each broken protocol against the real `Syncer` and its state
file. A change to the pass updates the model and the replay in the same PR.

## What is modelled

One conversation, its actor, and its thread in T3:

```mermaid
stateDiagram-v2
    [*] --> actors: ListSessions
    actors --> threads: ListActors
    threads --> find: ListThreads
    threads --> [*]: the list fails
    find --> apply: FindActor
    find --> import: the read fails
    apply --> call: Apply, the thread must move
    apply --> rename: Apply, the thread stays
    call --> rename: T3Moves or T3Fails
    rename --> import: RenameThread
    import --> apply: ImportActor
    import --> [*]: FinishPass
```

- `ActorMoves` and `BridgeRestarts` can come between two calls of a pass. A row
  of a live actor can be missing from the list.
- The user settles, unsettles, writes to, renames or deletes the thread between
  two passes, or while a pass imports.
- `T3Fails` covers a refusal, an answer that is lost before T3 moved the
  thread, and one that is lost after it.
- `Restart` can come at any point. The daemon starts again from its state file.
- `Apply` saves an open record before the thread moves, and `T3Moves` saves the
  new state. After a crash in between or a failed call the next pass decides
  again, and it can undo what the user did since then.

## Invariants

| Invariant | Plain English |
| --- | --- |
| `DeletedMeansGone` | A pass and a record call an actor deleted only after it is gone. |
| `OverrideExplained` | The thread is where the user put it, or where the last state that a pass applied puts it, whichever is newer. |
| `OneThread` | A conversation has one thread. |
| `DeletedStaysDeleted` | A thread that the user deleted does not come back. |
| `NeverStuck` | A pass always has a next step. A thread that a failed call left in the wrong section moves in the next pass. |
| `TypeOK` | Variables stay in their domains. |

`NoKeptThread` is the non-vacuity witness. TLC must reach a thread that stays in
Active after its actor is gone, because the user put it there.

| Config | `Bug` | Expect |
| --- | --- | --- |
| `thread_sync.cfg` | `none` | pass, 58,460 distinct states |
| `thread_sync_witness.cfg` | `none` | `NoKeptThread` violated |
| `thread_sync_bug_absent_is_deleted.cfg` | `absent_is_deleted` | `DeletedMeansGone` violated |
| `thread_sync_bug_title_is_proof.cfg` | `title_is_proof` | `DeletedMeansGone` violated |
| `thread_sync_bug_state_is_section.cfg` | `state_is_section` | `OverrideExplained` violated |
| `thread_sync_bug_title_is_record.cfg` | `title_is_record` | `OverrideExplained` violated |
| `thread_sync_bug_no_write_ahead.cfg` | `no_write_ahead` | `OverrideExplained` violated |
| `thread_sync_bug_late_save.cfg` | `late_save` | `OverrideExplained` violated |
| `thread_sync_bug_failure_is_applied.cfg` | `failure_is_applied` | `NeverStuck` violated |
| `thread_sync_bug_memory_only.cfg` | `memory_only` | `OverrideExplained` violated |
| `thread_sync_bug_memory_only_deleted.cfg` | `memory_only` | `DeletedStaysDeleted` violated |
| `thread_sync_bug_import_owned_actor.cfg` | `import_owned_actor` | `OneThread` violated |
| `thread_sync_bug_import_without_list.cfg` | `import_without_list` | `OverrideExplained` violated |

## Assumptions

The model is correct only if these hold.
[`tla-manifest.toml`](tla-manifest.toml) maps each ID and each action to its Go
symbol, and `thread_sync_lint_test` checks that the symbols exist.

| ID | Assumption | Code |
| --- | --- | --- |
| A1 | One process at a time uses the state file. A second one stops at the lock. | `lockState` |
| A2 | The user does not act on a thread between T3's list and the last call for that thread in the same pass. T3 has no conditional settle. | `Syncer.reconcileExistingThreads` |
| A3 | T3 has one thread for each native session. | `importedSessionID` |
| A4 | The state file survives a crash of the daemon. A power failure can lose the last save. | `stateFile.save` |
| A5 | `not_found` or the state `DELETED` from the bridge proves that the actor is gone. | `Syncer.findActor` |
| A6 | The bridge names its sessions `ate-<uuid>`, so the name of an actor tells that it runs one. | `Syncer.collectCandidates` |

## Code anchors

[`tla-manifest.lock.json`](tla-manifest.lock.json) holds the hashes of the
symbols that [`tla-manifest.toml`](tla-manifest.toml) anchors, and
`thread_sync_drift_test` prints each anchor that changed
([procedure](../../../../../factory/connector/specs/README.md#code-anchors)).

## Not modelled

- A parked orchestrator. `threadState` records it as `ORCHESTRATOR_PARKED`, a
  second state in the section `active`, as `suspending` is in the model. An
  orchestrator that parks or wakes thus changes no section.
- States without a section, such as `REVERTING`. The thread keeps its section
  and its record.
- A new actor with the name of one that is gone. Its row moves the thread like
  any other row.
- Archived threads, and a state file that cannot be saved.
- A chat that starts in T3. T3 knows it as `t3-<uuid>`, and its bridge session
  `ate-<uuid>` gets a second thread.
- Labels, groups, models, links and the history of a thread.
- More than one conversation, and the limits that leave out or delay an import.
- Liveness: the model does not prove that a failed call succeeds in the end.

## Run

```
ci test -- //projects/home-cluster/platform/t3-ate/syncer/specs/...
ci test -- //projects/home-cluster/platform/t3-ate/syncer:syncer_test
```

Each config has a `tlc_test` and an `_everystate` sibling. `syncer_test` holds
`TestThreadSyncModelReplay`, which uses in-memory fakes and a temporary file.

## Replay a counterexample in Go

| Model action | Replay |
| --- | --- |
| `ActorMoves`, `BridgeRestarts` between two calls, or a user's step at an import | `after(step)` on that call of the pass |
| A row that is missing | `ListActors: is(cut)`, or `is(fails)` when the atespace fails |
| A failed read in `FindActor` | `FindActor: is(fails)` |
| `T3Fails` | `T3Moves: is(fails)`, or `is(lost)` when T3 moved the thread |
| `Restart` inside a pass | `is(dies)` on the call that the daemon does not reach, or `then(step, dies)` after a user's step |
| A user's step or `Restart` between two passes | a step of the trace |

The harness mirrors `basis`, `choice`, `met` and `deleted`, and checks the
invariants before each call and after each step.
