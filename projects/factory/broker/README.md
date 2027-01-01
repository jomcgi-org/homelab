# Broker operations and factory identities

## Git credentials

Both brokers check the mounted App ID against the configured ID before minting.
The author broker serves `author-apply` through `/github/connector-token`.
The review broker serves `review-apply` through `/github/reviewer-token`.
Both mint tokens on demand. Neither writes a Git token to a Secret.
The [admission policy](../chart/templates/broker-admission.yaml) permits only
the author broker to update its Codex grant.

PR comment operations use `/github/reviewer-comments` so the comment
credential stays inside the review broker. The [deployment values](../deploy/values.yaml)
enable `commentContentsWrite` to resolve threads.

`POST /github/reviewer-review-comments` writes findings on lines of the diff.
It has the same caller check, repository bindings and comment token. The
request has `repository`, `number`, `commit_id` (the current head) and 1 to 25
`comments`. Each comment has `finding_id`, `path`, `line`, `side`, `body` and
an optional `start_line` and `start_side`.

| Answer | Meaning |
| --- | --- |
| 200 | One entry in `comments` for each finding, in order, with a `status` |
| 400 `bad_request` | A field or a bound is wrong, or two entries have the same finding and line. Nothing was written |
| 404 `repository_not_bound` | The broker has no binding for the repository |
| 409 `head_changed` | `commit_id` is not the head of the PR. Nothing was written |
| 422 `not_a_pull_request` | The number is not a PR |
| 502 `github_comment_failed` | GitHub failed, perhaps after some writes. Send the same request again |

| `status` | Meaning |
| --- | --- |
| `created`, `updated`, `unchanged` | The comment is on the PR, with its `id` and `url` |
| `rejected` | GitHub answered 422, as it does for a line outside the diff. Put the finding in the summary comment |

A second publish on the same head finds a comment by finding, path, line and
side, and edits it only when the body differs. The endpoint does not change
comments of earlier heads. `POST /github/reviewer-comments?inline=1` resolves
the thread of a fixed finding: its key is the SHA-256 of the `finding_id`.

When GitHub refuses a call, the log has the request, the HTTP status and
GitHub's error type, such as `FORBIDDEN`. It leaves out GitHub's message,
which can quote the comment.

## Model access and task pins

The author broker reuses the Codex
OAuth code in `projects/shared/go/tokenbroker`, with the grant Secret prefix
(`factory-broker-grant-`), metric prefix (`factory_broker_`) and refresh
window configured per consumer. No Lease: grant
writes are newer-only and a `refresh_token_reused` answer rereads the Secret
and retries once, using a newer durable grant when available. Repeated reuse
stops further provider calls for that token and exposes `refresh_blocked` in
the grant state metric and admin responses. Valid cached access tokens remain
usable. The operator can await a pending writer or complete a new device login
if the replacement was lost. Storage reads cannot distinguish a lost rotation
from a successful rotation whose writes keep failing, so elapsed time never
promotes this state to `login_required`. Relay failures remain recoverable 503s
without causing the connector to persist a credential block. A newer stored
grant with a different refresh token or a completed device login clears the
reuse state, even after a prolonged persistence failure.

The Codex and Claude relays authenticate the actor before using the provider
credential. For a task pin, the author broker instead forwards the actor token
to the dispatcher selected by namespace. The dispatcher verifies the token
again and looks up the main commit recorded for the actor's active task.
[Actor verification and owner lookup](../taskpin/http.go)

A v2 call reserves a call slot and its estimated cost in `factory_v2` before it
goes to the provider, and settles both when it ends. If Postgres does not answer
within a few seconds, the call ends with a 503. The broker settles in the
background what Postgres did not confirm, for up to one hour. After SIGTERM,
open calls get 18 seconds to finish. The broker then cuts them, so that they
settle before it stops. [Settlement](v2grants/settle.go)

### Quota pressure

`GET /quota/pressure` on the admin listener returns the stored quota state of
both providers in one answer. It admits the callers of `/codex/quota` and
`/claude/quota`, calls no provider and claims no probe.
[Handler](relay/pressure.go)

```json
{
  "codex": {
    "max_used_percent": 82,
    "windows": [
      {
        "name": "primary",
        "used_percent": 82,
        "window_minutes": 300,
        "resets_at": "2026-04-18T15:00:00Z",
        "expired": false
      }
    ],
    "warning": true,
    "exhausted": false,
    "resets_at": "2026-04-18T15:00:00Z",
    "received_at": "2026-04-18T12:00:00Z"
  },
  "claude": {
    "max_used_percent": null,
    "warning": false,
    "exhausted": true,
    "shed_until": "2026-04-18T12:30:00Z",
    "received_at": "2026-04-18T12:00:00Z"
  }
}
```

- `windows` lists the stored windows when available. Each entry gives the
  name, percentage used and expiry status. The duration in minutes and the
  reset time appear when the provider reports them.
- `max_used_percent` is null when the broker has no percentage. The broker
  records only a status for Claude, so its value is null until a rejection.
  Use `warning`, `exhausted` and `shed_until` for Claude.
- `shed_until` is when a refused call is next worth a try. With
  `?atespace=<name>` it includes the calls that a Claude warning sheds for that
  atespace.
- A provider without `received_at` has no reading yet.

### Budgets of the session mesh meter

`broker.meshMeter.enabled` (off by default) sends the reservations of v2 calls
to the session mesh. Its meter, `broker-meter`, adds a tenant and an atespace
budget to the limits of the grant, and uses the same `factory_v2` functions.
The session mesh owns the reservation, its journal and each retry at the meter.
[Client](meshmeter/meter.go)

```mermaid
sequenceDiagram
  participant B as factory-broker
  participant S as session-mesh
  participant M as broker-meter
  participant P as provider
  B->>S: POST /.mesh/meter/admit, with the estimate
  S->>M: Reserve, then register the attempt
  S-->>B: handle
  B->>P: model call
  B->>S: POST /.mesh/meter/settle: handle, and cost or uncertain
  S->>M: Settle, final
```

| Result | What happens |
| --- | --- |
| A budget, the grant or its concurrency has no room | 429 with reason `budget_exceeded` |
| The mesh does not answer in 5 seconds, or its meter is away | 503, and no provider call. The broker releases in the background what the mesh may hold |
| A settle gets no answer or a 5xx | The broker tries again in the background for up to one hour, and in the drain after SIGTERM |
| The cost is above the estimate | The session mesh charges the rest as a second reservation and keeps it in its journal until the meter confirms it. The meter takes it without a slot, also after the turn has ended. The budgets of the tenant and the atespace still apply. If the envelope of the item has too little left, its parent pays |
| The broker stops without a drain | The meter ends the lease after one hour and counts the estimate as spent |

Before you turn it on:

1. Fund `tenant=<tenant>` and `tenant=<tenant>/atespace=<atespace>` in
   `factory_v2.mesh_meter_accounts` with a new migration for each atespace that
   makes model calls. A missing row refuses the call. Set `daily_budget` too:
   `broker-meter` tops up the row to that amount once per UTC day, and a row
   with zero never refills.
2. Map the ServiceAccount of the broker to a mesh zone in `ate-bridge`, and list
   that zone in `extensions.meter.chargeTokenMintZones` of `session-mesh`.
3. Check that the live `session-mesh` serves `/.mesh/meter/admit`. An older
   version answers 404, and then each v2 call ends with a 503.
