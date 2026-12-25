# Bosun architecture

Bosun runs as a standalone Helm release and Argo CD Application (`bosun`) on
five scale-to-zero Systrap direct Agent Substrate (`ate.dev`) worker pools.
Each turn is one `claude` call on a new actor. The bridge reads its result from
the event stream of `factory-artifacts`.

```mermaid
flowchart LR
  DC["Discord Gateway & REST"] <--> BR["discord-bridge (factory-discord)"]
  BR -- "Bearer SA JWT SSE" --> ART["factory-artifacts (factory:8080)"]
  BR -- "gRPC actor control" --> ATE["ate-api-server (ate-system:443)"]
  BR -- "TCP 8080" --> RND["factory-discord-render (egressDeny all)"]
  APP["author-apply (factory)"] -- "Bearer SA JWT POST /notify" --> BR
  ATE -- "Systrap scale-to-zero" --> POOLS["5 Bosun WorkerPools (HPAs 600s / 900s)"]
```

| Component | Role | Code | Pin | Untrusted input | Credentials held |
| --- | --- | --- | --- | --- | --- |
| `stream` | Consumes live SSE turn events from `factory-artifacts` (`/v1/turns/{turn_id}/stream`) with `Last-Event-ID` resume. | `projects/bosun/stream/` | Built from `main` | Incremental turn events from `factory-artifacts`. | Projected SA JWT (`aud: factory-artifacts`). |
| `hermes` | Snapshots Hermes `state.db` via SQLite `VACUUM INTO` and archives `state.db`, `MEMORY.md`, and `USER.md` with strict restore validation. | `projects/bosun/hermes/` | Built from `main` | Hermes SQLite state and memory files from sandbox runs. | None. |
| `notify` | Serves `POST /notify` with projected ServiceAccount JWT (`TokenReview`), fixed-field validation, mention suppression (`FACT-228`), and UTC-day channel-history deduplication (`HOME-228-1`). | `projects/bosun/notify/` | Built from `main` | Notification payloads from authorized factory callers (`author-apply`). | `TokenReview` RBAC (`aud: bosun-notify`); Discord bot token. |
| `chart` / `deploy` | Standalone Helm chart and Argo CD Application managing `discord-bridge`, `factory-discord-render` (`HOME-585-1`), and five Systrap scale-to-zero `WorkerPool`s with HPAs. The artifact service (`templates/pages.yaml`) is off. | `projects/bosun/chart/`, `projects/bosun/deploy/` | Chart `0.1.0` | Chart values. | 1Password items via `OnePasswordItem` (zero embedded secrets). |

## Trust boundaries and security controls

- **Zero `kagent` dependency:** Standalone Bosun declares zero `api.kagent.dev` resources and no `kagent` controller egress.
- **Scale-to-zero Systrap pools:** `factory-discord-agent`, `factory-discord-operator`, and `discord-1501965852042330302` scale to zero with `600s` scale-down stabilization; `discord-explorer` and `discord-unsafe` use `900s`.
- **Renderer isolation (`HOME-585-1`):** `factory-discord-render` sets `egressDeny: [{toEntities: [all]}]` and admits ingress only from `factory-discord-bridge` on TCP `8080`.
- **MCP servers per Discord server (`HOME-1936-1`):** A pool's `mcpServers` list names cluster MCP servers. The bridge adds an egress rule, with an actor JWT for that server's audience, only to turns of the Discord server that the atespace is named for (`discord-<guild ID>`). Default, operator, explorer and unsafe turns get no such rule. `pools.homelab` names `personal-mcp`; the policy routes no server to that pool yet. A place-bound MCP server (`bosun-artifacts`) serves each allowlisted server, so its rule goes to the turns of the default runner, and only to them ([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-2675#comment-38128)). No pool names it yet.
- **Place of a turn (`HOME-2675-1`):** The rule for a place-bound MCP server names two audiences: the server's own and the place of the turn, `bosun-place:<folder>/<channel ID>`. The artifact service takes the server and the channel of a call only from that signed place, so Discord text cannot send a page to another server or channel. The folder is the server ID only when each member of the server can read the channel at the start of the turn. For a channel whose permissions do not let every member read it, the folder is `private/<server ID>`. Each turn has its own actor and rule, so no turn gets the place of an earlier one.
- **No place (`HOME-2675-2`):** When the bridge does not know who can read the channel, the turn has no place: it answers, but gets no rule and no token for a place-bound MCP server. That holds without a gateway session, before the session sent the server or the channel, and for a queued turn that starts after the gateway ended.
- **Turns (`HOME-2535-1`):** A turn runs `claude --print` with the `model`, `effort` and `systemPrompt` of its pool, and without Claude Code's built-in tools and `@file` attachments, so Discord text cannot reach a shell, a file or the web. The turn's grant allows that model only, up to 2 US dollars, and ends with the turn. No session exists: each prompt holds the channel's last messages. A failed turn gets a reason code; no reply, log line or archive row holds the CLI's error text. Only `pools.agent` has a model, so the other pools run no turn yet.
- **Operator channel (`HOME-2526-1`, `HOME-2526-2`):** `bridge.policy.operator` names Joe's operator channel. Its messages, and those of its threads, reach neither Hindsight nor the message archive. `operator.session: true` turns on Joe's operator session in the threads (HOME-314); it is off.
- **History backfill (`HOME-836`):** With `bridge.backfill.enabled`, the bridge reads the Discord history of each server that has `history: true`, once after it connects and then every 6 hours. A pass adds the messages, edits and deletes that the live gateway missed to the message archive. It does not read voice channels, archived private threads, or channels and threads that were deleted. From 90 minutes after a day ends (UTC), a pass also makes the server's bank match Discord for that day: it retains a missing day, repairs a day that differs, and removes a day with no message left. It does not add a message that tags Bosun and has no answer, because the provider's filter can have refused it.
- **Memory viewer (`HOME-2580-1` to `HOME-2580-3`):** `bosun-hindsight-view` shows each server's memory read-only at `hindsight.jomcgi.dev`. A server's members open `/<server ID>/`, which shows only the channels that each member can read: `@everyone` may view the channel and its history, and no role or member is refused. The bridge gets these permissions from the gateway, and gives the list at `GET /places` while a gateway session sends it each change. Private threads, age-restricted channels, memories without a channel, and channels that the bridge does not know stay hidden. Entities do too, because Hindsight can take an entity's name from another channel. Without a list from the last 15 minutes, the page shows an error. Only admins open `/admin/<server ID>/`, which shows the whole bank. The network policy permits only the read routes of the servers' own banks.
- **Artifact libraries (`HOME-2608-1`):** After each sync, the PostSync Job `bosun-libs` uploads the files of `projects/factory/discord/libs/libs.bzl` to the bucket behind `https://artifact.jomcgi.dev/_lib/`. It runs the bridge image and reaches only Garage's S3 API. Only this Job holds the bucket's key (Secret `bosun-libs-s3`). Published pages load a library file by name and pin the hash of each script and style, so the Job compares the content of a stored file and never replaces it. `projects/factory/discord/libs/sri_test.py` holds the hash of each published file, so CI refuses a changed file under a published name first. If a stored file still differs, the Job uploads the other files and then fails, and the file needs a new name. A Job that fails keeps the sync of the `bosun` Application in its retry loop on one chart version, so no later chart version rolls out until an operator stops that operation ([runbook](../../docs/runbooks/argocd-outofsync.md#stuck-sync-operation)).
- **Artifact service (HOME-2641), off:** With `pages.enabled`, `templates/pages.yaml` runs the MCP server `bosun-artifacts` from the bridge image. It stores the pages that Bosun writes for `https://artifact.jomcgi.dev`. It admits only actors of the pools in `pages.pools`, by the atespace in the actor JWT. Only Substrate's egress gateway reaches it, and it reaches only Garage's S3 API and the actor JWT issuer. Only its pod holds the bucket's write key (Secret `bosun-artifacts-s3`). [How to turn it on](../factory/discord/server-agents.md#artifacts-home-909).
- **Notification boundary (`FACT-228`, `HOME-228-1`):** `POST /notify` requires a projected ServiceAccount JWT verified via Kubernetes `TokenReview` (`aud: bosun-notify`, restricted to allowlisted subjects such as `system:serviceaccount:factory:author-apply`), allowlisted channel IDs, fixed fields, empty `allowed_mentions.parse`, and same-day UTC channel-history deduplication.

## Direction

| Direction | Tracks | State |
| --- | --- | --- |
| Enroll `projects/bosun/deploy` in the home-cluster root after Track 5B deletes legacy `discord*.yaml` templates | Slice 5 cutover | `designed` |
| Qualify live Hermes `state.db` `VACUUM INTO` checkpoint restore across Systrap scale-to-zero cycles | Slice 5 exit gate | `designed` |
