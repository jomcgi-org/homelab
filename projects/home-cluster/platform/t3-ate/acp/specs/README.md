# t3-ate-acp transport specs

`stdio_transport.tla` models how `t3-ate-acp` reads stdin, runs the calls of a
session, writes stdout and exits ([`transport.go`](../transport.go),
[`server.go`](../server.go), [`turn.go`](../turn.go),
[`mcp_relay.go`](../mcp_relay.go)). The process serves all
T3 threads of one provider session, so one wait in the wrong place stops the
cancels of every thread.

**A clean model check proves the model, not the Go code.**
[`transport_replay_test.go`](../transport_replay_test.go) runs each
counterexample and 300 random schedules against the real server. A change to
the transport updates the model and the replay test in the same PR.

## What is modelled

One session gets a `load`, a `prompt`, a `cancel`, a request that needs no
bridge (`init`) and a call without an ID (`note`), in each order. The prompt
can ask the client once (`ask`), and the client can send an `answer`:

```mermaid
flowchart LR
    C[client] -->|stdin| R[reader]
    R -->|load, prompt| Q[calls of the session]
    R -.->|cancel or EOF stops the prompt| Q
    Q -->|one at a time| B[bridge]
    R -->|reply| O[(outbox)]
    B -->|update, if there is room| O
    B -->|ask, always| O
    R -.->|answer| B
    B -->|reply, always| O
    O --> W[writer] -->|stdout| C
```

- The reader takes a frame and never waits (`ReadLocal`, `ReadNotification`,
  `ReadCall`, `ReadCancel`, `ReadAnswer`).
- A call starts when the `load` before it ended (`StartCall`). A running
  prompt does not hold the calls behind it.
- `StreamUpdate` needs room in the outbox. A reply does not, and neither do
  the updates that close the open tools of a stopped prompt.
- A running prompt asks the client for an MCP tool of T3 Code (`AskClient`).
  The stream goes on, and the end of the turn does not wait for the answer.
- A cancel or EOF stops the prompt. The server answers a waiting prompt
  itself, and a running prompt loses its context (`EndStoppedPrompt`).
- After EOF, other calls get a grace period (`EndGrace`). Then the server
  context ends (`AbortCall`). SIGTERM ends it at once (`SeeTerm`).
- `Exit` needs an empty outbox, or a client that does not read.

The model has no fairness. "Never stuck" is an invariant: while something
waits, a step is enabled that needs neither the bridge nor the client.

## Invariants

| Invariant | Plain English |
| --- | --- |
| `ReaderNeverWaits` | The reader can take each sent frame, whatever the bridge and the client do. |
| `StopEndsPrompt` | After a cancel or EOF, the prompt can end in each of its states. |
| `ExitNeverWaits` | After EOF or SIGTERM, a step toward the exit is enabled in each state. |
| `OneReply` | Each request gets one reply, and a frame without an ID or an answer gets none. |
| `NoLateUpdate` | No update of a prompt reaches the client after the reply to the prompt. |
| `NothingLost` | A client that reads gets the reply to each request before the exit. |
| `TypeOK` | Variables stay in their domains. |

`NoExitUnderPressure` is the non-vacuity witness. TLC must reach an exit after
a stop, with a full outbox that nobody reads.

| Config | `Bug` | Expect |
| --- | --- | --- |
| `stdio_transport.cfg` | `none` | pass, 469,700 distinct states |
| `stdio_transport_witness.cfg` | `none` | `NoExitUnderPressure` violated |
| `stdio_transport_bug_bridge_call_on_reader.cfg` | `bridge_call_on_reader` | `ReaderNeverWaits` violated in 3 steps |
| `stdio_transport_bug_reader_writes.cfg` | `reader_writes` | `ReaderNeverWaits` violated in 4 steps |
| `stdio_transport_bug_cancel_misses_waiting_prompt.cfg` | `cancel_misses_waiting_prompt` | `StopEndsPrompt` violated in 4 steps |
| `stdio_transport_bug_eof_waits_for_turn.cfg` | `eof_waits_for_turn` | `ExitNeverWaits` violated in 5 steps |
| `stdio_transport_bug_exit_waits_for_stdout.cfg` | `exit_waits_for_stdout` | `ExitNeverWaits` violated in 5 steps |
| `stdio_transport_bug_reply_to_notification.cfg` | `reply_to_notification` | `OneReply` violated in 2 steps |
| `stdio_transport_bug_reply_to_answer.cfg` | `reply_to_answer` | `OneReply` violated in 7 steps |
| `stdio_transport_bug_prompt_waits_for_client.cfg` | `prompt_waits_for_client` | `StopEndsPrompt` violated in 6 steps |
| `stdio_transport_bug_replies_overtake_updates.cfg` | `replies_overtake_updates` | `NoLateUpdate` violated in 7 steps |

## Assumptions

The model is correct only if these hold.
[`tla-manifest.toml`](tla-manifest.toml) maps each ID and each action to its
Go symbol, and `stdio_transport_lint_test` checks that the symbols exist.

| ID | Assumption | Code |
| --- | --- | --- |
| A1 | A bridge call ends when its context ends. | `HTTPClient.stream`, `HTTPClient.doJSONWith` |
| A2 | A stopped prompt waits at most 8 s for the bridge to confirm the cancel. | `activeTurnState.end` |
| A3 | A reply never waits for the client. A client that leaves 4096 frames unread loses the connection. | `outbox.put` |
| A4 | A frame has at most 128 MiB. A longer one ends the connection, because its ID is not known. | `readFrame` |
| A5 | A client that reads takes the last frames in 1 s. After that the process exits without them. | `Server.Serve` |

## Code anchors

[`tla-manifest.lock.json`](tla-manifest.lock.json) holds the hashes of the
symbols that [`tla-manifest.toml`](tla-manifest.toml) anchors, and
`stdio_transport_drift_test` prints each anchor that changed
([procedure](../../../../../factory/connector/specs/README.md#code-anchors)).

## Not modelled

- A second session. Each session has its own queue, and `session/new` and
  `session/list` run on their own (`TestSlowCallHoldsOnlyItsSession`).
- A second ID of one thread. It has its own queue, so a cancel ends only the
  prompts that wait under the same ID. T3 Code uses one ID for each thread.
- A second prompt, and what the bridge does with a turn. See the
  [thread lifecycle](../../specs/README.md).
- A second request to the client. The replay test sends the MCP handshake.
- The limits: 2 s for the grace period and 1 s for the flush (`TestServeEnds`).
- A stdout that fails. `Serve` then ends as after SIGTERM.
- What a call to a T3 Code tool does, its policy and its limits
  (`../mcp_relay_test.go`).
- Liveness. The invariants prove that a step is enabled, not that it runs.

## Run

```
ci test -- //projects/home-cluster/platform/t3-ate/acp/specs/...
ci test -- //projects/home-cluster/platform/t3-ate/acp:acp_test
```

Each config has a `tlc_test` and an `_everystate` sibling.

## Replay a counterexample in Go

| Model action | Replay step |
| --- | --- |
| `Send(f)` and the `Read...` action that takes it | the client writes the frame |
| `CloseStdin`, `ReadEOF` | the client closes stdin |
| `Terminate`, `SeeTerm` | the server context ends |
| `BlockStdout` | the client reads no more frames |
| `WriteFrame` | the client reads one frame |
| `StreamUpdate` | the fake bridge opens a tool and sends 127 texts, half of the room in the outbox |
| `AskClient` | the fake bridge sends an `mcp_request` event |
| `Send(answer)`, `ReadAnswer` | the client answers the `mcp/connect` that it read |
| `BridgeAnswers` | the fake bridge answers the load or ends the turn |
| `StartCall`, `EndStoppedPrompt`, `AbortCall`, `EndGrace`, `Exit` | the server does these itself |

The harness checks the invariants after each step.
