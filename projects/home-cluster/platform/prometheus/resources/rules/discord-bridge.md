# discord-bridge alerts

| Alert | Fires when |
| --- | --- |
| `BosunTurnsFailing` | 2 or more Bosun turns failed in the last hour (warning). A message that the model's filter refused does not count |
| `BosunArchiveWritesLost` | The message archive lost a live write in the last hour (warning): the queue was full, or a write failed 4 times |

The bridge answers each failed turn with a short reason. Its log line `turn failed`
has the error:

| Error | Look at |
| --- | --- |
| `factory-artifacts` with a status | Deployment `factory-artifacts` in `factory`: it reserves the grant of a turn |
| `create actor`, `resume actor` | The WorkerPool of the atespace in the error. It has 0 workers between turns, and starts one for a turn |
| `actor crashed`, `actor exited` | The log of the worker pod |
| `context deadline exceeded` | The turn passed its time limit |
| `HTTP` with a status, `no response from OpenRouter` | OpenRouter: 402 is an empty balance, 401 a bad key, 404 no provider for the model, 429 and 5xx the provider |
| `finish_reason length` | `bridge.policy.openrouter.maxTokens`: the reasoning used all of it before an answer |
| `model key not readable` | Secret `discord-openrouter` in `factory-discord` |

With cost limits (`userCostLimit`, `globalCostLimit`), each message gets the limit
reply until the bridge has read the earlier spend. The log line `turn usage store
unavailable` with `refuses_limited_turns` true shows this state: look at the
connection to `factory-db`.

A live write is a batch of new messages, an edit or a delete. On a server with
`history: true`, the next pass of the history backfill repairs a lost one. The
bridge runs a pass when it starts, and 6 hours after the last pass ended. Until
then:

| Log line | Missing in the archive |
| --- | --- |
| `archive queue full; event dropped` | One event. `event` has its type |
| `archive queue full; refused message not cleared` | The removal of one message that the model refused. `message` has its ID |
| `archive write failed; dropped` | One write. `op` has its kind |
