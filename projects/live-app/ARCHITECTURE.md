# Live app architecture

A live app is one page that its readers change while it runs. One Node 26 process serves the page, its shared state and its versions. It has no packages, and it is made for one `ate` sandbox behind `session-mesh`. An admin or an agent changes the page, and each open browser loads it again after about 100 ms. The first app is Homelab / Factory Pulse. The worker pool, the actor template and the mesh zone exist, but no actor runs yet ([Direction](#direction)).

```mermaid
flowchart LR
  B["browser (untrusted)"] -- "HTTPS, SSE" --> M["session-mesh ingress"]
  subgraph S ["sandbox: holds the LLM and mesh tokens"]
    A[server.mjs] -- "read, watch" --> P["public/"]
    A -- "commit, checkout" --> G[("git")]
    A -- "SQL" --> D[("state.db")]
  end
  M -- "HTTP, x-mesh-* headers" --> A
  A -- "Messages API, x-mesh-charge-handle" --> L["LLM broker"]
  A -- "tools/call, X-Mesh-Authorization" --> E["ate-mesh MCP"]
```

| Component | Role | Code | Untrusted input | Credentials held |
| --- | --- | --- | --- | --- |
| Server | Serves the page, the API, the events and the versions | `projects/live-app/server.mjs` | Requests from the ingress, files in `public/`, model answers, mesh answers | The LLM token and the mesh token, when configured |
| Browser runtime | Gives a page `window.LiveApp` and the reload | `browserRuntime` in `projects/live-app/server.mjs` | State, presence and answers from the server | None |
| Starter | Homelab / Factory Pulse, the first page of a new app | `projects/live-app/starter` | Board items, peers and model text | None |
| Worker pool | `WorkerPool` `live-apps/live-apps` on Systrap, 0 to 2 workers | `projects/live-app/chart`, `projects/live-app/deploy` | None | None |

The look comes from the [Survey kit](../shared/design-system/kit/README.md). The server sends the built kit at `/_kit/` and redirects its fonts to the artifact host.

## Trust boundaries

| Boundary | Control |
| --- | --- |
| Caller | The ingress removes each `x-mesh-*` header of the browser and sets its own ([headers.ex](../session-mesh/control/lib/mesh/ingress/headers.ex)). The server answers 401 without `x-mesh-user`. |
| Network | The server cannot check that a header came from the ingress. Only the ingress may reach its port. |
| Admin | A caller is an admin when one of their groups is in the admin list. `LIVE_APP_ALLOW_ALL_ADMIN` makes each caller an admin, for a route with one operator. |
| Path | A path with more than one spelling gets 400, as in [Roam](../roam/ARCHITECTURE.md). A file must have its real path in `public/`. |
| Other sites | A write with an `Origin` that differs from the `Host` gets 403. |
| Page | The content security policy stops a connection to another host. It allows inline scripts, so a page acts with the rights of its reader. Only an admin changes a page. |
| Service worker | The server refuses a service worker script. A worker could answer for `/_versions` in the browser. |
| Mesh | Only an admin calls the mesh, with six tools: `peers`, `ask`, `notify`, `mesh_inbox`, `ack` and `attach`. |

A process in the sandbox can read the tokens and write `public/`. Treat it as an admin.

## Sandbox

```mermaid
flowchart LR
  M[session-mesh] -- "zone coder" --> BR[ate-bridge]
  BR -- "create, wake, suspend" --> API["ate API"]
  T["template live-app-r1"] --> API
  API -- "assign" --> W["WorkerPool live-apps"]
  AR[author-runner] -- "live actors" --> H[HPA] -- "0 to 2 workers" --> W
```

- **Template.** [`live-app-r1`](../home-cluster/platform/substrate/gvisor-fork/factory-v2-provision/live-app.yaml) in atespace `live-apps` runs the published image with 1 CPU and 512 MiB. A new image needs a new template name, because `provision.py` refuses a change in place.
- **Access.** `ate-bridge` is the editor of the atespace. `author-runner` only reads it, for the census of the HPA.
- **Zone.** `live-apps` is in the mesh zone `coder`. Only `human_operator` has the `route` right to that zone ([review rule](../session-mesh/REVIEW.md)). For that reason the template sets `LIVE_APP_ALLOW_ALL_ADMIN`.
- **State.** The app and `state.db` are in `/data` of the actor. A new actor starts from the starter.

## Change a page

```mermaid
sequenceDiagram
  participant A as admin page
  participant S as server.mjs
  participant L as LLM broker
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

- **Pre-flight.** It compiles each inline script, checks the tags and refuses an external URL. It is a check for mistakes. The policy of the page is the security control.
- **Files.** `{files}` in place of `{prompt}` writes the files of the caller, with the same checks.
- **Disk edits.** The server watches `public/`, so an agent can also edit the files. An edit on the disk has no pre-flight. The server commits it before the next change or restore.
- **Lost edits.** If the page changes while the model works, the mutation gets 409.
- **Watcher.** The server watches each folder. The recursive mode of `fs.watch` on Linux follows a file, and an editor replaces that file.

## Restore a version

`public/` has its own git repository in the app folder. A restore copies `public/` from an old commit and adds a new commit, so no version goes away. `/_versions` has no file from `public/`, so it works when the page is broken.

**Why.** The state is in SQLite and outside git. A restore of the page must not remove what people wrote. A page must therefore read the state of older and newer versions.

## State

`kv` in `state.db` has one JSON value for each key. Each signed-in caller reads all keys, so a key holds no secret.

| Key | Who writes it |
| --- | --- |
| `user:<id>:...` | The user with that ID, or an admin |
| `admin:...` | An admin |
| Each other key | Each signed-in caller |

The server sends each change to all open pages with a revision number. A page that misses a number reads the full state again.

## Direction

Planned follow-ups (not yet deployed):

| Direction | Next work | State |
| --- | --- | --- |
| Enroll pool chart and `ate-bridge` zone after Job `-21` + chart `0.1.0` publish | Add `../../live-app/deploy` to `platform/kustomization.yaml` and `live-apps` to `ate-bridge` `zoneMap`/`templateMap` | `designed` |
| Restrict `live-apps/*` ingress to `session-mesh` before enabling admin mutations | Narrow `atenet-router` route policy or verify signed ingress identity (`LIVE_APP_ALLOW_ALL_ADMIN` stays `false`) | `designed` |
| Open an actor at `*.jomcgi.dev` | `ate-bridge` must map the 32 hex digits of the host name to the actor UID, which has hyphens | `designed` |
| Wake an actor when the pool has no worker | A wake must raise the demand of the pool. The HPA counts turn grants and live actors, and a suspended actor is neither | `designed` |
| Create an actor for a user | No caller creates one for a browser route. The mesh ACP frontend is the only caller of `EnsureActor`, and an operator must create the first actor | `designed` |
| Let the LLM broker accept the server | The Claude relay needs a `claude-cli/` user agent and a v2 turn grant. The server sends neither, so the broker refuses `{prompt}` | `designed` |
| Bill each model call to the user who made it | `x-mesh-charge-handle` exchange in `session-mesh` + broker | `designed` |

### Step 2: bill the user

The ingress makes one opaque `x-mesh-charge-handle` for each request. The server sends it to the LLM broker now, with `x-mesh-user`, `x-mesh-route-id` and `traceparent`. No broker reads it yet.

```mermaid
flowchart LR
  A[server.mjs] -- "charge handle (now)" --> L["LLM broker"]
  L -. "mint for the handle (step 2)" .-> C["session-mesh meter"]
  C -. "mesh-charge+jwt (step 2)" .-> L
  L -. "Reserve, Settle (step 2)" .-> BM["broker-meter"]
```

In step 2 the broker exchanges the handle for a `mesh-charge+jwt` and reserves the spend of that user in `broker-meter`. The app needs no change. The handle never goes to the page: `/_api/me` says only that there is one.
