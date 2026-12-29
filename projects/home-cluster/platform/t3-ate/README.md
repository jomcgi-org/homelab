# T3-to-ATE Bridge (`t3-ate`)

Connects local [T3 Code](https://t3.codes) sessions on the operator workstation node to in-cluster `kagent` Agents and [Agent Substrate (`ate.dev`)](https://ate.dev) gVisor actors without exposing any cluster ingress or kubeconfig credentials to T3. Trust boundaries and protocol design live in [ARCHITECTURE.md](ARCHITECTURE.md).

```mermaid
flowchart LR
  T3["T3 Code (operator node, user jomcgi)"]
  ACP["t3-ate-acp (stdio ACP)"]
  CSOCK["/run/t3-ate-client/bridge.sock\n(0600 jomcgi:jomcgi)"]
  PROXY["t3-ate-bridge.service\n(systemd-socket-proxyd, grp t3-relay)"]
  BSOCK["/run/t3-ate-bridge/bridge.sock\n(0660 65532:65532)"]
  BRIDGE["t3-ate-bridge pod\n(ns: t3-ate, zero ingress)"]
  KAGENT["kagent-controller\n(kagent:8083)"]
  ATE["ate-api-server\n(ate-system:443)"]
  ACTOR["gVisor Actor\n(ate worker pool)"]

  T3 <-->|"ACP JSON-RPC (stdio)"| ACP
  ACP <-->|"HTTP / SSE (AF_UNIX)"| CSOCK
  CSOCK <--> PROXY
  PROXY <--> BSOCK
  BSOCK <--> BRIDGE
  BRIDGE -->|"A2A + SessionService\n(aud: kagent-invocation)"| KAGENT
  BRIDGE -->|"Actor + EgressPolicy gRPC\n(aud: api.ate-system.svc)"| ATE
  KAGENT --> ACTOR
  ATE --> ACTOR
```

## Setup

### 1. Install the Operator-Node Unix Socket Proxy

Run as `root` on the operator workstation node:

```bash
sudo projects/home-cluster/nodes/install-t3-ate-socket.sh --activate
```

This ensures the dedicated `t3-relay` group (GID `65532`, no host members) exists, installs `/etc/tmpfiles.d/t3-ate-bridge.conf` to create `/run/t3-ate-bridge` (`0770 root:t3-relay`) across reboots, and enables `t3-ate-bridge.socket` listening on `/run/t3-ate-client/bridge.sock` (`0600 jomcgi:jomcgi`).

If `pod-security.yaml` has not yet been rolled out to the control plane with the `t3-ate` exemption, sync `projects/home-cluster/nodes/pod-security.yaml` and restart k3s before scheduling the pod.

### 2. Deploy Cluster Manifests

Argo CD deploys `t3-ate` from `projects/home-cluster/platform/t3-ate/deploy/application.yaml` (enrolled in `projects/home-cluster/platform/kustomization.yaml`) once the OCI chart and container image are published.

The cluster policies that must be in sync alongside `t3-ate`:
- `projects/factory/deploy/values.yaml` (`networkPolicy.t3AteBridge.enabled: true`) — admits `t3-ate/t3-ate-bridge` to `kagent-controller:8083`.
- `projects/home-cluster/platform/edge-admission/resources/policies.yaml` — reserves `/run/t3-ate-bridge` for `t3-ate/t3-ate-bridge` and blocks routes in `t3-ate`.
- `projects/home-cluster/platform/pod-host-access/resources/policies.yaml`: lists the hostPath `/run/t3-ate-bridge` for `t3-ate`, so the bridge gives no audit warning.
- `projects/home-cluster/platform/onepassword/admission.yaml` — allows `t3-ate` to mirror `ghcr-imagepull-secret`.

### 3. Grant Agent Substrate Atespace Access

The `t3-ate-bridge` pod authenticates to `ate-api-server` with its projected ServiceAccount token (`system:serviceaccount:t3-ate:t3-ate-bridge`, audience `api.ate-system.svc`). Bind it in each allowlisted (and optional `monitorAtespaces`) atespace so `/ate-status`, `/ate-egress`, `/ate-suspend`, `/ate-revert`, and `/ate-factory` can query and control actors:

```bash
# Editor role (enables /ate-status, /ate-egress, /ate-suspend, /ate-revert, and /ate-factory):
for atespace in \
  discord-explorer \
  factory-discord-operator \
  factory-r-homelab-planner \
  factory-r-homelab-review \
  factory-r-homelab; do
  kubectl ate create access-policy "t3-ate-bridge-editor" \
    --atespace "$atespace" \
    --role editor \
    --subject "system:serviceaccount:t3-ate:t3-ate-bridge"
done
```

For read-only inspection without suspend/revert, bind `--role viewer` instead. Without an atespace binding, `t3-ate-bridge` still runs kagent turns normally and reports Substrate actor metadata as unavailable.

### 4. Build and Register `t3-ate-acp` in T3 Code

Build the node-local ACP binary on the operator workstation node:

```bash
bazel build //projects/home-cluster/platform/t3-ate/cmd/t3-ate-acp
sudo install -m 0755 bazel-bin/projects/home-cluster/platform/t3-ate/cmd/t3-ate-acp/t3-ate-acp_/t3-ate-acp /usr/local/bin/t3-ate-acp
```

In T3 Code, add a **Local ACP command**:
- **Command:** `/usr/local/bin/t3-ate-acp`
- **Optional args:** `--agent discord-explorer/explorer` (overrides the bridge default agent and repo auto-matching)
- **Optional flags / env:**
  - `--socket` / `T3_ATE_SOCKET` (default: `/run/t3-ate-client/bridge.sock`)
  - `--bridge-url` / `T3_ATE_BRIDGE_URL` (optional HTTP(S) endpoint for remote or local testing)
  - `--agent` / `T3_ATE_AGENT` (default agent override)
  - `--token-file` / `T3_ATE_TOKEN_FILE` (bearer token file when using `--bridge-url`)
  - `--token-cmd` / `T3_ATE_TOKEN_CMD` (shell command printing a short-lived bearer token to stdout, cached 60s)
  - `--no-git-context` / `T3_ATE_NO_GIT_CONTEXT` (disable automatic local git repo/branch/HEAD propagation on the first turn)

One process serves many threads. A slow bridge call holds back only its own thread. The process stops its turns and exits within 3 s after stdin closes, and within 1 s after SIGTERM. A turn stops when the bridge sends nothing for 45 s. [`acp/specs/`](acp/specs/README.md) models this.

### Use the local bridge from MCP or the CLI

The socket owner can use the bridge without a kubeconfig or cluster ingress.
Use `t3-ate-acp` for ACP threads, `t3-ate-mcp` for MCP tools, or curl for HTTP.

```bash
curl --unix-socket /run/t3-ate-client/bridge.sock http://localhost/v1/actors
go build -o "$HOME/.local/bin/t3-ate-mcp" ./projects/home-cluster/platform/t3-ate/cmd/t3-ate-mcp
realpath "$HOME/.local/bin/t3-ate-mcp"
```

In T3 Code, add an MCP server named `t3-ate-mcp` to the local environment.
Select stdio and use the absolute path from `realpath` as the command.
Leave the arguments empty. Ask an agent to call `ate_list_actors` to check
the connection. Set `include_seeds` to true to show seed actors.

The server can inspect actors, read transcripts, send mesh messages, suspend
or revert actors, and inspect or steer Factory v2 workflows. To select a
specific Temporal run, use `run_id` with a bridge that supports `runId`.
The MCP command accepts the same socket, bridge URL and token file options
as the ACP command above.

## Workspace Git Context Propagation

When a T3 thread starts inside a local git repository (unless `--no-git-context` is set):
1. `t3-ate-acp` inspects `cwd` using read-only `git` commands (`remote.origin.url` with any credentials stripped, current branch, short `HEAD` SHA, and clean/dirty status).
2. If an allowlisted agent defines `repoPatterns` matching the normalized repo slug (for example `github.com/jomcgi-org/homelab`), `t3-ate-acp` pre-selects that agent for the new thread (unless `--agent` was explicitly passed).
3. On the first turn of a newly materialized thread, `t3-ate-acp` prepends a compact `<t3_workspace_git_context>` preamble so the remote sandbox knows which repo/branch/commit you are working from and that local uncommitted edits are not synced to the gVisor filesystem.

## Slash Commands

Inside any T3 thread backed by `t3-ate-acp`, use these slash commands to inspect and control the backing kagent session and cluster Substrate actors:

| Command | Arguments | Action |
| --- | --- | --- |
| `/ate-status` | — | Show kagent session state, active task, Substrate actor state, assigned node/worker, snapshot count, local git context, and egress summary |
| `/ate-history` | `[N\|all]` | Show conversation transcript from kagent (default last 20 messages) |
| `/ate-watch` | — | Attach read-only to the live running task on this session (cancelling watch disconnects locally without stopping the agent) |
| `/ate-steer` | `<guidance>` | Interrupt an active task (if running) and interject with additional guidance mid-session |
| `/ate-restart` | `[prompt]` | Recover/restart a crashed or suspended session from its durable snapshot and optionally send a new prompt |
| `/ate-egress` | — | Show the full Substrate `EgressPolicy` allowlist (protocols, hostnames, ports, credential injection) |
| `/ate-suspend` | `[async\|sync]` | Suspend the Substrate actor now (default `async`) to release worker compute while keeping snapshots. `sync` waits up to 3 min for the snapshot |
| `/ate-revert` | — | Recover a crashed kagent session and Substrate actor from its last durable snapshot. Without a crash it changes nothing, because a revert drops all work since that snapshot |
| `/ate-delete` | `[force]` | Delete the kagent session and Substrate actor; the next message starts fresh (and unlocks agent switching) |
| `/ate-agents` | — | List all allowlisted kagent Agents, harnesses, atespaces, repo patterns, and egress summaries |
| `/ate-factory` (`/ate-actors`) | `[atespace \| inspect\|suspend\|revert <atespace>/<actor>]` | View live factory and T3 Substrate actors across allowlisted & monitored atespaces, inspect one actor's egress/placement, suspend it, or revert it after a crash |
| `/ate-workflow` | `<workflowId>` | Show the state of a Factory v2 Temporal workflow |
| `/steer` | `<workflowId> [rev=<n>] [head=<sha>] <message>` | Give a Factory v2 workflow guidance for its next run |
| `/decide` | `<workflowId> [rev=<n>] [head=<sha>] <decision> [reason]` | Send a decision to a Factory v2 workflow. Only `stop` and `cancel` change its run |

A slash command is the first word of a message that has no image. A workflow refuses `/steer` and `/decide` unless `rev` is its current revision (0 before the first update) and `head` is the full SHA of its pushed branch, if it has one. The reply shows the `rev` of the next update.

The agent reads only text. The bridge does not pass an image on yet, and T3 Code sends any other file as a path on the workstation, which the agent cannot open.

A stop names the turn that its own prompt started, and waits up to 8 s until the bridge confirms it. The bridge keeps sessions in memory. After a bridge restart, the first message on an older thread fails with a notice, and the next one starts a new session without the old history.

## Factory Project & Live Thread Sync (`t3-ate-sync`)

`t3-ate-acp` exposes the threads of the bridge, and the cluster/factory Substrate actors that the bridge does not own (`actor:<atespace>/<name>`), through ACP `session/list`, `session/load`, and `session/resume`:

- **Cluster-wide discovery & scoped delegated factory session access:** When `discoverAllAgents: true` is enabled on `t3-ate-bridge`, the bridge holds a read-only `ClusterRole` (`get`, `list` on `api.kagent.dev/agents` only) to dynamically discover every cluster `kagent` `Agent` and its native metadata, merging any rich overrides defined in `agents`. When `delegatedIdentities` is configured, the bridge uses namespaced, `resourceNames`-scoped Kubernetes `TokenRequest` RBAC (`create` on `serviceaccounts/token` for specific factory caller ServiceAccounts, keeping `automountServiceAccountToken: false`) to mint short-lived `kagent-invocation` tokens (with `agentIds: ["*"]` covering every discovered agent).
- **Factory v2 turns:** the bridge finds the turn of an actor on `factory-artifacts`. The thread shows the overview, the prompt and what the agent wrote, also after Factory v2 deleted the actor. `watch` follows the turn until it ends. A turn without `interactive` in its assignment sends no live events, so `watch` shows its transcript at the end. Use `/steer` with the workflow ID for workflow updates.
- **Operator chat:** Plain text in a live or parked Factory v2 thread sends a mesh `ask` to the actor UID. T3 shows live turn events and the matching reply. The bridge also accepts `notify` on `POST /v1/actors/{atespace}/{name}/message`. The mesh controls wake-up and assigns the caller zone.
- **Feature folders:** In the Factory project, the Factory Orchestrator stays at the top level. A `feature:HOME-N` topic groups its orchestrator, coders and reviewers together. Other threads use `--group-route` and `--default-group`. Set `--feature-grouping=false` for static routes only.

The homelab enables `sessionMesh.serviceCaller` for chat and discovery.
The bridge reads a projected ServiceAccount token on each MCP request.
Session-mesh verifies the `session-mesh-service` audience and assigns the
`t3_operator` zone. Actor egress uses a separate actor JWT.

For an HTTPS listener, set `sessionMesh.operatorHost` and `operatorPort`.
Set `sessionMesh.operatorSecret` to a Secret with `token` and `ca.crt`.
This Secret takes precedence over the projected token. Without operator
access, actor listings, workflow commands and transcript playback still work.

- **Fork seeds:** a `seed-*` actor runs no turn, so `session/list` and `t3-ate-sync` leave it out. `/ate-factory` still shows it.
- Opening an interactive factory actor thread replays its live actor overview **and** its `kagent` conversation transcript.
- Inside an interactive actor thread, type guidance directly to continue or steer mid-run (cancelling an active task cleanly before dispatching your message, or auto-reverting if crashed). `status`, `history [N|all]`, `watch` (read-only live tail), `restart`, `suspend [async|sync]` and `revert` are commands only as the whole message. The slash commands above also work. Actors without a configured delegated identity automatically fall back to monitor/control mode.

To automatically populate a dedicated non-git T3 project (for example `Factory`) with active, crashed, and recent suspended factory actors as sidebar threads, build and run `t3-ate-sync`:

```bash
bazel build //projects/home-cluster/platform/t3-ate/cmd/t3-ate-sync
install -m 0755 bazel-bin/projects/home-cluster/platform/t3-ate/cmd/t3-ate-sync/t3-ate-sync_/t3-ate-sync ~/.local/bin/t3-ate-sync

# One-shot sync into a T3 project:
t3-ate-sync --once --project-id <t3-project-id>

# Or run continuously (e.g., via systemd --user):
t3-ate-sync --project-id <t3-project-id> --interval 15s
```

`t3-ate-sync` polls `/v1/actors` and `/v1/threads` over the local bridge socket. Each pass first updates the threads that T3 has and then imports the missing ones over T3 Code's WebSocket RPCs:

- **Import:** each bridge session, each running or crashed factory actor and the newest `--include-suspended` suspended actors get one thread. The actor of a bridge session (`t3-ate-<uuid>`, then the number of the turn) gets no second one. A thread that the user deleted does not come back.
- **Transcripts** (`--live-history-sync`, default `true`): a thread without a message of its own gets the new messages of its actor. When Factory v2 deleted the actor, the thread gets the committed transcript, and a failed try is repeated.
- **Titles** (`--sync-titles`, default `true`): a managed title shows the actor's state (🟢 running, ⏸ suspended, 🔴 crashed, ⚫ deleted) and its session name. A manual rename stays.
- **Active and Settled** (`--sync-settled`, default `true`): a thread is active while its actor runs and after a crash. It is settled when the actor is `SUSPENDED`, `DELETING` or `DELETED`. A manual settle or unsettle stays until the actor starts to run, crashes or enters one of the settled states.
- **Missing actors:** a thread becomes `DELETED` only when the bridge answers `not_found` for its actor. While an atespace does not answer, its threads stay as they are.
- **Failures:** the log gets one line when a call starts to fail and one when it did not fail for 5 minutes. A failed import waits 30 seconds, then twice as long after each failure, up to 5 minutes.

If each import fails with `session_resume_unsupported`, enable the provider instance (`acpRegistry_ate`) in the T3 Code settings. T3 Code does not start a disabled instance, so it does not learn that `t3-ate-acp` can load and resume sessions.

The daemon keeps the last applied state of each thread in `~/.local/state/t3-ate-sync/<instance-id>/<project-id>.json` (`$XDG_STATE_HOME` replaces `~/.local/state`). Only one process can use the file, so stop the daemon before a one-shot run for the same project. To import the deleted threads again, stop the daemon, delete the file and start the daemon. A damaged file moves to `<project-id>.json.damaged`, with the same effect. The protocol and its model are in [`syncer/specs`](syncer/specs/README.md).

## Configuration & Pluggable Auth

`projects/home-cluster/platform/t3-ate/deploy/values.yaml` holds the bridge config:

- `agents` is the complete registry. The bridge starts turns only for these agents. Each one names its `model`, and its `poolNamespace` when the worker pool is not in the agent's atespace. `repoPatterns` selects an agent by the local repository.
- `defaultAgentId` names the agent of a thread that selects none.
- `monitorAtespaces` adds atespaces without an agent. The bridge shows, suspends and reverts their actors.

A change restarts the bridge: the `checksum/config` pod annotation covers the config.

`--auth-mode` selects the authentication of the HTTP API: `none` for the Unix socket, `bearer` with `--auth-token-file`, or `header` behind a trusted reverse proxy with `--auth-user-header` and `--auth-groups-header`. In `header` mode, the signed-in user is the operator of each `/steer` and `/decide`. In the other modes the caller has no name, and the operator is `jomcgi` unless the request names another one. The workflow must list the operator. `t3-ate-acp` sends its token from `--token-file` or `--token-cmd`.
