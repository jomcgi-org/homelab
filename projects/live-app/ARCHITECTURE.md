# Live app architecture

A live app is one page that its readers change while it runs. One Node 26 process serves the page, its shared state and its versions. It has no packages, and it is made for one `ate` sandbox behind `session-mesh`. An admin or an agent changes the page, and each open browser loads it again after about 100 ms. A signed-in `human_operator` starts or opens any app from `https://mesh-auth.jomcgi.dev/.mesh/launch`.

```mermaid
flowchart LR
  B["browser (untrusted)"] -- "HTTPS, SSE" --> M["session-mesh ingress"]
  subgraph S ["sandbox: holds no token"]
    A["server.mjs, state in memory"] -- "read, watch" --> P["public/"]
    A -- "commit, checkout" --> G[("git")]
  end
  M -- "HTTP, x-mesh-* headers" --> A
  A -- "Messages API, tools/call, state" --> G2["egress gateway: writes the actor JWT"]
  G2 -- "aud roam-broker" --> L["roam-broker :8081"]
  G2 -- "aud session-mesh" --> E["ate-mesh MCP"]
  G2 -- "aud live-app-state" --> SP["live-app-state :8080"]
  SP -- "S3, one object for each actor" --> GA[("Garage live-app-state")]
```

`live-app-r5` and `bosun-app-r2` set `LIVE_APP_STATE_URL` so new actors flush state to `live-app-state` in Garage; actors started on older templates keep using local `state.db`.

| Component | Role | Code | Untrusted input | Credentials held |
| --- | --- | --- | --- | --- |
| Server | Serves the page, the API, the events and the versions | `projects/live-app/server.mjs` | Requests from the ingress, files in `public/`, model answers, mesh answers | None in the sandbox. A server outside it can hold an LLM token and a mesh token |
| Browser runtime | Gives a page `window.LiveApp` and the reload | `browserRuntime` in `projects/live-app/server.mjs` | State, presence and answers from the server | None |
| Starter | Blank canvas with an admin prompt and a waiting message for other viewers | `projects/live-app/starter` | Presence, prompts and error messages | None |
| `state-proxy` | Keeps the state of each actor in the Garage bucket `live-app-state` | `projects/live-app/state-proxy` | The state from the actors, the actor JWT | The key of the bucket |
| Worker pools | Scale-to-zero `WorkerPool` `live-apps/live-apps` and `bosun-apps/bosun-apps` on Systrap, 0 to 2 workers each | `projects/live-app/chart`, `projects/live-app/deploy` | None | None |

The look comes from the [Survey kit](../shared/design-system/kit/README.md). The server sends the built kit at `/_kit/` and redirects its fonts to the artifact host.

## Trust boundaries

| Boundary | Control |
| --- | --- |
| Caller | The ingress removes each `x-mesh-*` header of the browser and sets its own ([headers.ex](https://github.com/jomcgi-org/ate-mesh/blob/main/control/lib/mesh/ingress/headers.ex)). The server answers 401 without `x-mesh-user`. |
| Network | The server cannot check that a header came from the ingress. `atenet-router` answers 403 when a client other than `session-mesh` names an actor in `live-apps/*` or `bosun-apps/*` ([rule](../home-cluster/platform/substrate/resources/atenet-router.yaml)). Its pod template carries the SHA-256 of `config.yaml`, so ArgoCD rolls it out at wave 0 before wave 5 creates `live-app-r2`. On rollback, disable `LIVE_APP_ALLOW_ALL_ADMIN` and retire `live-app-r2` before relaxing the router rule. |
| Admin | A caller is an admin when one of their groups is in the admin list. The actor template sets `LIVE_APP_ALLOW_ALL_ADMIN=true`, which makes each caller an admin. This is safe only behind the network control and the zone rule: `session-mesh` lets only `human_operator` route to `coder`. A [Bosun app](#bosun-apps) has an admin list instead. |
| Model | `roam-broker` accepts an actor JWT with audience `roam-broker` and atespace `live-apps`, on `:8081` only. That listener has the Messages API and nothing else. It gives the OpenRouter key to no actor. |
| Path | A path with more than one spelling gets 400, as in [Roam](../roam/ARCHITECTURE.md). A file must have its real path in `public/`. |
| Other sites | A write with an `Origin` that differs from the `Host` gets 403. |
| State | `live-app-state` accepts an actor JWT with audience `live-app-state` and atespace `live-apps` or `bosun-apps`. The object is `<atespace>/<actor name>/state.json` from the verified claims, and the app sends no key. Only `atenet-egress` reaches the proxy. The proxy reaches only Garage and the issuer of the JWTs. |
| Page | The content security policy stops a connection to another host. It allows inline scripts, so a page acts with the rights of its reader. Only an admin changes a page. |
| Service worker | The server refuses a service worker script. A worker could answer for `/_versions` in the browser. |
| Mesh | Only an admin calls the mesh, with six tools: `peers`, `ask`, `notify`, `mesh_inbox`, `ack` and `attach`. |

A process in the sandbox can call the model and the mesh as the actor, and write `public/`. Treat it as an admin.

## Sandbox

```mermaid
flowchart LR
  M[session-mesh] -- "zone coder" --> BR[ate-bridge]
  BR -- "create, egress policy, wake, suspend" --> API["ate API"]
  T["template live-app-r2"] --> API
  API -- "assign" --> W["WorkerPool live-apps"]
  AR[author-runner] -- "live actors" --> H[HPA] -- "0 to 2 workers" --> W
  BR -- "pending wakes" --> H
```

- **Template.** [`live-app-r2`](../home-cluster/platform/substrate/gvisor-fork/factory-v2-provision/live-app.yaml) in atespace `live-apps` runs the published image with 1 CPU and 512 MiB. A new image needs a new template name, because `provision.py` refuses a change in place.
- **Egress.** `EnsureActor` and `Wake` reconcile each `live-apps` actor's `EgressPolicy` before resuming it, leaving other atespaces in zone `coder` untouched. The policy names three services: `session-mesh` on port 4000, `roam-broker` on port 8081 and `live-app-state` on port 8080. A Bosun app gets only the last one. The [ate-bridge Application](../session-mesh/homelab/ate-bridge/deploy/application.yaml) has the rules.
- **Host name.** `<shard>-<32 hex digits>.jomcgi.app` carries the actor UID without its hyphens. `ate-bridge` puts them back when it looks up the route.
- **Workers.** The pool scales from 0 to 2 workers ([Application](deploy/application.yaml)). `ate-bridge` exports `factory_worker_pool_demand{pool_namespace="live-apps",pool="live-apps",source="pending"}` on `:9090` when a wake or launch runs, retries `ResumeActor` for up to 90 seconds while the HPA boots a worker, and holds a 45-second handoff grace until `author-runner`'s census reports the live actor. `factory-artifacts` does not own `live-apps`, so a missing `ate-bridge` series stops the HPA from scaling down.
- **Access.** `ate-bridge` is the editor of the atespace. `author-runner` only reads it, for the census of the HPA.
- **Zone.** `live-apps` is in the mesh zone `coder`. Only `human_operator` has the `route` right to that zone ([review rule](../session-mesh/REVIEW.md)).
- **Files.** The app and its git repository are in `/data` of the actor. A new actor starts from the starter.

## Bosun apps

Bosun can make a live app for the members of a Discord server ([HOME-2798](https://factory-plan.jomcgi.dev/factory/issue/HOME-2798)). It is the same image in a sandbox with fewer rights. The [app tools](../bosun/ARCHITECTURE.md#trust-boundaries-and-security-controls) of `discord-bridge` start, change and delete it.

```mermaid
sequenceDiagram
  participant D as discord-bridge
  participant M as session-mesh
  participant B as ate-bridge
  participant A as Bosun app
  participant P as member (untrusted)
  D->>M: POST /routes/apps (zone bosun_app, name, groups)
  M->>B: EnsureActor bosun_app/name
  B->>A: egress policy with one rule, resume
  M-->>D: host name
  D->>A: POST /_api/mutate {files}
  P->>M: open the host
  M->>M: check that a group of the member is in the audience
  M->>A: request with the matched groups
```

| | Live app | Bosun app |
| --- | --- | --- |
| Template | `live-apps/live-app-r5` | [`bosun-apps/bosun-app-r2`](../home-cluster/platform/substrate/gvisor-fork/factory-v2-provision/bosun-app.yaml) |
| Pool | [`live-app`](deploy/application.yaml) | [`bosun-apps`](deploy/bosun-apps.yaml) |
| Mesh zone | `coder` | `bosun_app` |
| Who opens it | `human_operator` | The groups on its route, for example `discord-<server-id>` |
| Admin | Each caller | `authentik Admins`, and `discord-bridge` through the group `mesh-zone:bosun_bridge` |
| Egress | The model, the mesh and `live-app-state` | `live-app-state` only |

- **No model in the sandbox.** `discord-bridge` calls the model and writes the files. The app has no address for a model or for the mesh. Its egress policy admits only the store of its own state, and no internet host.
- **Matched groups.** The ingress sends only the groups that are on the route. Thus an admin group must be in the audience of the route to have an effect.
- **Members.** Authentik lets the members of four Discord servers sign in to `session-mesh`. They get the zone `discord_member`, and only `authentik Admins` and `factory-operators` get `human_operator` ([blueprint](../home-cluster/platform/authentik/chart/factory-blueprints/factory-session-mesh.yaml)).

## Change a page

```mermaid
sequenceDiagram
  participant A as admin page
  participant S as server.mjs
  participant L as roam-broker
  participant R as each open page
  A->>S: POST /_api/mutate {prompt}
  S->>L: page, prompt, charge handle
  L-->>S: new page
  S->>S: pre-flight
  alt pre-flight fails
    S-->>A: 422 and the errors
  else pre-flight passes
    S->>S: write files, git commit
    S-->>A: 200 and the version
    S->>R: SSE reload
  end
```

- **Editor.** The model instructions replace the welcome screen with the requested app and keep a compact admin editor with a timer and a link to versions.
- **Pre-flight.** It compiles each inline script, checks the tags and refuses an external URL. It is a check for mistakes. The policy of the page is the security control.
- **Files.** `{files}` in place of `{prompt}` writes the files of the caller, with the same checks.
- **Disk edits.** The server watches `public/`, so an agent can also edit the files. An edit on the disk has no pre-flight. The server commits it before the next change or restore.
- **Lost edits.** If the page changes while the model works, the mutation gets 409.
- **Watcher.** The server watches each folder. The recursive mode of `fs.watch` on Linux follows a file, and an editor replaces that file.

## Restore a version

`public/` has its own git repository in the app folder. A restore copies `public/` from an old commit and adds a new commit, so no version goes away. `/_versions` has no file from `public/`, so it works when the page is broken.

**Why.** The state is outside git. A restore of the page must not remove what people wrote. A page must therefore read the state of older and newer versions.

## State

The state has one JSON value for each key. Each signed-in caller reads all keys, so a key holds no secret.

| Key | Who writes it |
| --- | --- |
| `user:<id>:...` | The user with that ID, or an admin |
| `admin:...` | An admin |
| Each other key | Each signed-in caller |

The server sends each change to all open pages with a revision number. A page that misses a number reads the full state again.

With `LIVE_APP_STATE_URL`, the memory of the server answers each read, and `live-app-state` gets each change before the memory does. Without it, the server keeps the state in SQLite, in `state.db`.

```mermaid
sequenceDiagram
  participant P as page
  participant S as server.mjs
  participant X as live-app-state
  participant G as Garage
  S->>X: at the start: GET /v1/state
  X-->>S: {rev, state}, or 404
  P->>S: PATCH /_api/state
  S->>X: PUT {expectedRev, rev, state}
  alt expectedRev is the stored revision
    X->>G: PUT the full state
    X-->>S: 200
    S-->>P: 200, and SSE state to each page
  else another revision
    X-->>S: 409
    S->>X: GET /v1/state
    S-->>P: 409, and SSE hello: each page reads the state again
  else a storage error
    X-->>S: 5xx
    S-->>P: 503, and the memory stays
  end
```

- **First start.** On 404, the server sends the state of an old `state.db` to the proxy at its old revision. The local file stays on disk and is only read again if the stored object is later absent (404).
- **Start without the proxy.** The server retries within an overall 20-second startup budget (fitting inside the 30-second actor wakeup probe) and then stops. It never starts with an empty state in place of the stored one.
- **One writer.** Garage does not enforce S3 conditional writes (`If-Match` / `If-None-Match`), so the proxy orders an actor's calls with an in-memory lock inside a single-replica `StatefulSet` (`OrderedReady`, keeping at most one `-0` pod across upgrades, deletions and node failures). After a restart, it reads the revision from Garage.
- **Lost answer.** If a write fails, Garage can have either state. The proxy clears its cached revision and reads Garage again at the next call; if the earlier write committed, the next write from the app gets 409 and refreshes memory.
- **Limits.** The app caps state at 2000 keys and 8 MiB of raw key+value bytes. The proxy accepts up to 9 MiB of compacted state JSON (10 MiB body) so JSON escaping on valid SQLite migrations never trips 413.
- **Same name.** An actor with the name of a deleted actor in the same atespace gets its state. No program deletes an object.

## Direction

| Direction | Implementation | State |
| --- | --- | --- |
| Keep the state outside the sandbox | `live-app-state` on the cluster, and `LIVE_APP_STATE_URL` in `live-app-r5` and `bosun-app-r2` ([HOME-2835](https://factory-plan.jomcgi.dev/factory/issue/HOME-2835)) | `live` |
| Wake an actor when the pool has no free worker | `ate-bridge` exports `pending` demand on `:9090` and retries `ResumeActor` up to 90 s; `live-apps` scales from `minReplicas: 0` | `live` |
| Create an actor for a user | `https://mesh-auth.jomcgi.dev/.mesh/launch` calls `ProvisionerService/EnsureActor` for authorized `launch_zones` (`coder`) and redirects to `https://a-<32hex>.jomcgi.app/.mesh/login` | `live` |
| Bill each model call to the user who made it | `x-mesh-charge-handle` exchange in `session-mesh`, `broker-meter` and `roam-broker` | `live` |

### Step 2: bill the user

The ingress makes one opaque `x-mesh-charge-handle` for each request. The server sends it to `roam-broker`, with `x-mesh-user`, `x-mesh-route-id` and `traceparent`. All three switches below are active on the cluster.

```mermaid
sequenceDiagram
  participant A as server.mjs
  participant L as roam-broker
  participant C as session-mesh
  participant BM as broker-meter
  A->>L: Messages call with the charge handle
  L->>C: admit(handle, actor UID, estimate)
  C->>C: find the open stream of the handle
  C->>BM: Reserve for tenant, live-apps, user
  C-->>L: admitted, or 402
  L->>L: OpenRouter call
  L->>C: settle(cost)
  C->>BM: Settle
```

`session-mesh` finds the user, so neither the app nor `roam-broker` can name another one. `roam-broker` sends the actor UID of the verified actor JWT, and the stream must go to that actor. `broker-meter` makes the budget row of a user at the first call, from `default_user_daily_budget` of the atespace. The app needs no change. The handle never goes to the page: `/_api/me` says only that there is one.

| Order | Switch | Chart |
| --- | --- | --- |
| 1 | `accountOnlyAtespaces: [live-apps]` | `broker-meter` |
| 2 | `extensions.meter.chargeHandleAdmitZones`, with the zone of `roam-broker` | `session-mesh` |
| 3 | `actorAuth.meter.enabled: true` | `roam-broker` |

Turn them off in the opposite order. `roam-broker` refuses a call without a charge handle from switch 3 on, and `broker-meter` must keep a version with switch 1 until each open lease has ended.
