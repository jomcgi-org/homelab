# Live app architecture

A live app is one page that its readers change while it runs. One Node 26 process serves the page, its shared state and its versions. It has no packages, and it is made for one `ate` sandbox behind `session-mesh`. An admin or an agent changes the page, and each open browser loads it again after about 100 ms. The first app is Homelab / Factory Pulse. No sandbox runs it yet.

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
| Run the app in an `ate` sandbox behind a `session-mesh` route | Deploy manifest and `ate` actor template | `designed` |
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
