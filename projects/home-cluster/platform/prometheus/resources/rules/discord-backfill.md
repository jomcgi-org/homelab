# `discord-backfill` alerts

| Alert | Fires when |
| --- | --- |
| `BosunHistoryPassMissing` | No pass of the history backfill succeeded in the last day, and the backfill was on for 23 of the last 24 hours (warning) |

A pass reads the history of each server with `history: true` in the policy of
the bridge. It adds the finished days to the memory. It also repairs the
message archive: lost writes, and messages that somebody deleted while the
bridge was down.

```mermaid
flowchart LR
  start[The bridge starts] --> pass[Pass over the servers]
  pass -->|every server succeeds| success
  pass -->|a server fails| failure
  success -->|6 h later| pass
  failure -->|6 h later| pass
  pass -->|the bridge restarts| start
```

A restart ends the pass, and the next one starts with the first server again.
So a bridge that restarts more often than a pass takes never completes one.
