# Live app

A Node 26 server for one page that admins change while it runs. It is made for an `ate` sandbox behind `session-mesh`. Start or open an app from `https://mesh-auth.jomcgi.dev/.mesh/launch`.
Design and reasons: [ARCHITECTURE.md](ARCHITECTURE.md).

## Quickstart

You need Node 26 and git. Run this from the repository root:

```bash
node projects/shared/design-system/kit/build.mjs /tmp/live-app-kit   # builds the kit
LIVE_APP_KIT_DIR=/tmp/live-app-kit LIVE_APP_DIR=/tmp/live-app/app \
  LIVE_APP_DATA_DIR=/tmp/live-app/state LIVE_APP_DEV_USER=dev \
  LIVE_APP_ALLOW_ALL_ADMIN=true node projects/live-app/server.mjs
```

Open `http://127.0.0.1:8080`. Edit `/tmp/live-app/app/public/index.html`, and the page loads again. The tests and OCI image (`//projects/live-app:image`, Wolfi `nodejs-26` + `git`, listening on port `80` for `atenet-router`) run on BuildBuddy:

```bash
ci test -- //projects/live-app/...
```

A new app opens on a blank canvas. As an admin, describe the page or choose an example, then press **Build page**. A timer shows how long the change takes. All open pages reload when it is ready. Use **Edit this page** for later changes.

## Inputs

Each input is a variable. An empty variable means the default.

| Variable | Default | Used for |
| --- | --- | --- |
| `LIVE_APP_PORT`, `PORT` | `8080` | The port |
| `LIVE_APP_HOST` | `0.0.0.0`, or `127.0.0.1` when the header check is off | The address |
| `LIVE_APP_DIR` | `live-app-data/app` | The page and its git repository |
| `LIVE_APP_DATA_DIR` | `live-app-data/state` | `state.db`, also the old one that moves to the state proxy. It must be outside `public/` |
| `LIVE_APP_KIT_DIR` | The runfiles of Bazel | The folder with `kit.css` and `kit.js` |
| `LIVE_APP_PUBLIC_HOST` | None | The only `Host` that the server answers |
| `LIVE_APP_REQUIRE_MESH_HEADERS` | `true` | `false` lets a request with no user in, as `anonymous` |
| `LIVE_APP_DEV_USER` | None | The user of a request with no mesh headers |
| `LIVE_APP_ADMIN_GROUPS` | `authentik Admins,human_operator` | The groups whose members are admins |
| `LIVE_APP_ALLOW_ALL_ADMIN` | `false` | `true` makes each caller an admin |
| `LIVE_APP_LLM_URL` | None | The full URL of a Messages API |
| `LIVE_APP_LLM_MODELS` | `anthropic/claude-sonnet-5.6,anthropic/claude-haiku-4.5` | The allowed models |
| `LIVE_APP_LLM_DEFAULT_MODEL` | The first allowed model | The model when a call names none |
| `LIVE_APP_LLM_TOKEN_FILE`, `LIVE_APP_LLM_TOKEN` | None | The token of the LLM broker. The server reads the file for each call |
| `LIVE_APP_LLM_AUTH_HEADER` | `authorization` | `x-api-key` sends the token in that header |
| `LIVE_APP_ALLOW_MEMBER_LLM` | `false` | `true` lets each signed-in user call the model |
| `LIVE_APP_MESH_URL` | None | The full URL of the `ate-mesh` MCP endpoint |
| `LIVE_APP_MESH_TOKEN_FILE`, `LIVE_APP_MESH_TOKEN` | None | The mesh credential of the sandbox |
| `LIVE_APP_STATE_URL` | None | The full URL of the [state proxy](ARCHITECTURE.md#state). Without it, the state is in `state.db` |
| `LIVE_APP_STATE_TOKEN_FILE`, `LIVE_APP_STATE_TOKEN` | None | The token of the state proxy. The server reads the file for each call |
| `LIVE_APP_EGRESS_AUTH_PLACEHOLDER` | `false` | `true` sends `Bearer actor-jwt` when no token is set, so Substrate `replace_headers` injects the actor JWT |

Do not set `LIVE_APP_DEV_USER` or `LIVE_APP_REQUIRE_MESH_HEADERS=false` in a sandbox.
The actor template [`live-app.yaml`](../home-cluster/platform/substrate/gvisor-fork/factory-v2-provision/live-app.yaml) sets the values for the sandbox.

## Routes

| Route | Who | What it does |
| --- | --- | --- |
| `GET /healthz`, `GET /readyz` | Each client | Health probes |
| `GET /` | Signed in | The files of `public/` |
| `GET /_events` | Signed in | Events: `hello`, `reload`, `state`, `presence` |
| `GET /_api/me` | Signed in | The caller |
| `GET`, `PATCH /_api/state` | Signed in | The shared state |
| `POST /_api/llm` | Admin | One model call |
| `POST /_api/mesh` | Admin | One mesh tool call: `{ tool, args }` |
| `POST /_api/mutate` | Admin | `{ prompt }` or `{ files, summary }` |
| `GET /_api/versions`, `POST /_api/rollback` | Admin | The last 30 versions, and a restore: `{ sha }` |
| `GET /_versions` | Admin | The page to restore a version |

A page calls these routes with `window.LiveApp`. It exists from the `DOMContentLoaded` event.

## Operate

### Deploy a new image

1. Put the new tag and digest in `live-app.yaml` and `live-app.json` of `factory-v2-provision`, and give the template the next name, such as `live-app-r3`.
2. Use the new name in `provision.py`, add the old name to `RETIRED_TEMPLATES`, and use the new name in `templateMap` of the [ate-bridge Application](../session-mesh/homelab/ate-bridge/deploy/application.yaml).
3. Give the Job in `job.yaml` the next number.

An actor keeps the template that it started with.

### Start an app

1. Open `https://mesh-auth.jomcgi.dev/.mesh/launch` and sign in as a member of `human_operator`.
2. Choose zone `coder` and enter a name (1 to 48 lowercase letters, digits and hyphens), such as `pulse`.
3. Press **Start app**. If `WorkerPool/live-apps` is scaled to 0, the status page refreshes every 2 seconds while the HPA boots a worker (typically 30 to 60 seconds), then redirects to `https://a-<32 hex digits>.jomcgi.app/.mesh/login`.

Repeating the same name opens the same durable actor and reconciles its egress policy. An operator can also call `ProvisionerService/EnsureActor` directly via `grpcurl` if the browser launcher is unavailable. Run the command beside a clone of [`jomcgi-org/ate-mesh`](https://github.com/jomcgi-org/ate-mesh) at the version in the [session-mesh Application](../session-mesh/deploy/application.yaml):

```bash
umask 077; certs=$(mktemp -d)
for f in ca.crt tls.crt tls.key; do
  kubectl -n session-mesh get secret session-mesh-runtime-client-tls \
    -o go-template="{{index .data \"$f\" | base64decode}}" > "$certs/$f"
done
kubectl -n session-mesh port-forward svc/ate-bridge 50051 & forward=$!
sleep 2
grpcurl -import-path ate-mesh/proto -proto mesh/v1/provisioner.proto \
  -cacert "$certs/ca.crt" -cert "$certs/tls.crt" -key "$certs/tls.key" \
  -authority ate-bridge.session-mesh.svc \
  -d '{"tenantId":"homelab","actorId":"coder/pulse","requestId":"start-pulse"}' \
  localhost:50051 mesh.v1.ProvisionerService/EnsureActor
kill "$forward"; rm -r "$certs"
```

An actor that `kubectl ate create actor` makes has no egress policy, so its model, mesh and state calls fail until the launcher or `EnsureActor` runs for it.

### Restore a page

1. Open `/_versions` as an admin.
2. Press **Restore** on a version. The shared state stays.

### Start again from the starter

1. Stop the server.
2. Delete `LIVE_APP_DIR`. This also deletes all versions.
3. Start the server.

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| Each page answers 401 | The request did not come through the ingress | Open the route of the ingress, or set `LIVE_APP_DEV_USER` on your machine |
| A write answers 403 `origin_not_allowed` | A proxy changed the `Host` | Make the proxy keep the `Host` |
| 503 `llm_token_unavailable` or `mesh_token_unavailable` | The token file is absent or empty | Check the mount of the file |
| A change of the state answers 503 `state_unavailable` | `live-app-state` or Garage does not answer. The change is not in the memory of the app | Read the logs of `statefulset/live-app-state` in `live-apps`, then send the change again |
| A change of the state answers 409 `state_conflict` | The stored state was newer. Each page reads it again | Send the change again |
| The app does not start, and logs `state GET failed` | The app does not start without its stored state | Repair `live-app-state`, then open the app again |
| `live-app-state-0` waits in `CreateContainerConfigError` | `garage-init` did not fill `live-app-state-s3` yet. It runs every 10 minutes | Wait for its next run, then read its log |
| A chart revert does not replace an unready `live-app-state-0` | `OrderedReady` waits for the pod to become ready before rolling the template | Delete the broken pod: `kubectl -n live-apps delete pod live-app-state-0` |
| A mutation answers 502 `llm_error` with `upstream_unreachable` after 60 s | `roam-broker` waits 60 s for the first header of an answer | Ask for a smaller change |
| A model call answers 401 `unauthorized` from `roam-broker` | The actor has no egress policy, so the gateway wrote no token | Call `EnsureActor` for the actor |
| An actor does not wake | The pool reached `maxReplicas` or no agent node has room for a worker | Check `kubectl -n live-apps describe hpa live-apps` and worker pod events, or suspend an unused actor |
| Votes stay under an old user ID | `session-mesh` got a new pseudonym key, so each user has a new ID | Set one shared key in `session-mesh` |
