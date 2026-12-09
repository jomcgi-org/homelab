# t3-ate thread lifecycle specs

`thread_lifecycle.tla` models the thread, session binding, turn execution, crash
auto-revert, SSE completion, tool settlement, and `/ate-delete` re-materialization
state machine across [`acp/server.go`](../acp/server.go),
[`acp/commands.go`](../acp/commands.go), and
[`bridge/service.go`](../bridge/service.go).

**A clean model check proves the model, not the Go code.**
[`thread_lifecycle_replay_test.go`](../thread_lifecycle_replay_test.go) replays
model traces against the real `acp.Server`, `acp.HTTPClient`, `bridge.Handler`,
and `bridge.Service` over a Unix socket with controllable fake kagent and ate
backends. Any change to the lifecycle protocol updates the model and the replay
test in the same PR.

## What is modelled

One ACP thread from `session/new` through lazy materialization, turns, crashes,
cancels, `/ate-delete`, and re-materialization:

```mermaid
stateDiagram-v2
    [*] --> unbound: Init (session/new)
    unbound --> unbound: SetAgent
    unbound --> creating: StartCreate
    creating --> streaming: FinishCreate
    creating --> bound_idle: CancelDuringCreate
    bound_idle --> streaming: StartTurn (auto-revert if crashed)
    streaming --> streaming: EmitToolCall / EmitToolResult / ReceiveDone
    streaming --> bound_idle: FinishTurn / StreamTruncated / CancelStreamingTurn
    bound_idle --> bound_idle: SuspendActor / CrashActor / ManualRevert
    bound_idle --> unbound: DeleteSession (rotate createGen)
```

- `SetAgent` updates the selected kagent Agent only while idle and unbound.
- `StartCreate` and `FinishCreate` lazily materialize the backing kagent session
  using `createGen` as the idempotency key (`createRequestID`).
- `DeleteSession` deletes the backing kagent session, unbinds the ACP thread,
  and rotates `createGen` so the next materialization never reuses a consumed
  idempotency key.
- `StartTurn` wakes a suspended actor and auto-reverts a crashed session before
  streaming.
- `FinishTurn`, `StreamTruncated`, and `CancelStreamingTurn` settle every still-open
  tool call before returning to idle, and `StreamTruncated` never reports `end_turn`
  when `EventDone` did not arrive.

## Invariants

| Invariant | Plain English |
| --- | --- |
| `TypeOK` | Variables stay within their domains. |
| `AgentMatchesBoundSession` | While bound to a kagent session, the ACP thread's selected agent never diverges from the backing session's agent. |
| `NoSendToDeletedSession` | No turn streams against a deleted kagent session (e.g. from reusing an old `createRequestID` after `/ate-delete`). |
| `NoStreamingOnCrashedSession` | No turn streams against a crashed session without reverting it first. |
| `NoOrphanedToolCalls` | Every opened tool call transitions to a terminal status before a turn returns to idle. |
| `NoSilentTruncatedTurn` | A turn never reports `end_turn` unless SSE delivered a terminal `EventDone` frame. |

`NoReboundAfterDelete` is the non-vacuity witness: under `Bug = "none"`, TLC
must reach a full bind -> `/ate-delete` -> rotate key -> re-bind -> `end_turn`
lifecycle.

| Config | `Bug` | Expect |
| --- | --- | --- |
| `thread_lifecycle.cfg` | `none` | pass |
| `thread_lifecycle_witness.cfg` | `none` | `NoReboundAfterDelete` violated |
| `thread_lifecycle_bug_switch_agent_while_bound.cfg` | `switch_agent_while_bound` | `AgentMatchesBoundSession` violated |
| `thread_lifecycle_bug_reuse_create_key_after_delete.cfg` | `reuse_create_key_after_delete` | `NoSendToDeletedSession` violated |
| `thread_lifecycle_bug_silent_truncated_stream.cfg` | `silent_truncated_stream` | `NoSilentTruncatedTurn` violated |
| `thread_lifecycle_bug_skip_tool_settlement.cfg` | `skip_tool_settlement` | `NoOrphanedToolCalls` violated |
| `thread_lifecycle_bug_skip_revert_on_crash.cfg` | `skip_revert_on_crash` | `NoStreamingOnCrashedSession` violated |

## Assumptions

The model holds only if these implementation properties remain true.
[`tla-manifest.toml`](tla-manifest.toml) anchors each ID and action to its Go
symbol, and `thread_lifecycle_lint_test` verifies that every anchored symbol
exists.

| ID | Assumption | Code |
| --- | --- | --- |
| A1 | `session/new` creates an unbound session with a fresh `createRequestID` and never calls `CreateThread` eagerly. | `Server.handleSessionNew` |
| A2 | Resolving a session by kagent ID or `[t3:<id>]` alias reuses the shared `sessionState` pointer rather than creating a second independent turn lock. | `Server.resolveSession` |
| A3 | Every bridge operation validates `sessionID` and confirms the backing session's agent is in the configured allowlist before acting. | `Service.getAllowedSession` |

## Code anchors

[`tla-manifest.lock.json`](tla-manifest.lock.json) stores normalized hashes of
each anchored Go symbol and its 1-hop callees, checked by
`thread_lifecycle_drift_test`.

## Not modelled

- Multi-thread concurrent interleaving across distinct ACP sessions (each session
  has an independent `sessionState` and kagent session).
- Incremental text/thought UTF-8 delta encoding inside `turnTracker` (covered by
  unit tests in [`bridge/service_test.go`](../bridge/service_test.go)).
- Liveness / eventual completion of kagent tasks under unbounded network stalls.

## Run

```
ci test -- //projects/home-cluster/platform/t3-ate/specs:all
ci test -- //projects/home-cluster/platform/t3-ate:t3-ate_test
```

## Replay a counterexample in Go

| Model action | Replay step | Code |
| --- | --- | --- |
| `SetAgent` | `session/set_model` | `Server.setSessionAgent` |
| `StartCreate` + `FinishCreate` | first `session/prompt` on unbound thread | `Server.runPrompt`, `Service.CreateThread` |
| `CancelDuringCreate` | `session/cancel` while `CreateThread` blocks | `Server.handleSessionCancel`, `Server.runPrompt` |
| `StartTurn` | `session/prompt` on bound thread (ready, suspended, or crashed) | `Service.prepareTurn`, `Service.executeTurn` |
| `EmitToolCall` / `EmitToolResult` | A2A artifact tool parts over SSE | `Server.runPrompt` |
| `StreamTruncated` | SSE drops EOF before `EventDone` | `Server.runPrompt` |
| `CancelStreamingTurn` | `session/cancel` while streaming | `Server.handleSessionCancel`, `Service.CancelTurn` |
| `SuspendActor` | `/ate-suspend` | `Server.cmdSuspend`, `Service.SuspendThread` |
| `CrashActor` | fake `SessionStore` transitions session to crashed | test harness |
| `ManualRevert` | `/ate-revert` | `Server.cmdRevert`, `Service.RevertThread` |
| `DeleteSession` | `/ate-delete` | `Server.cmdDelete`, `Server.unbindSession`, `Service.DeleteThread` |
