# RFC: Distributed OTP and Envoy Live Session Mesh

Status: Draft v1.0 (v0 decisions locked: Elixir/OTP, dynamic Envoy xDS, MCP-first delivery)
Scope: Generic live coordination, peer discovery, and scoped routing in front of isolated agent runtimes (such as Agent Substrate)

## 1. Problem and scope

Isolated agent runtimes manage sandbox lifecycle, compute isolation, and secret injection.
Durable workflow engines manage multi-day state machines and external side effects.
Live agents also need a low-latency way to discover peers on related tasks, exchange direct messages across asymmetric trust boundaries, and expose temporary endpoints without a stateful singleton or central database.

This RFC defines a horizontally scalable live mesh built from two components:

- A distributed **Elixir/OTP cluster** that owns live session presence, topic discovery, mailboxes, policy checks, and dynamic Envoy xDS route pushing.
- An **Envoy gateway fleet** that owns L7 ingress, JWT verification, per-route RBAC, credential sanitation, rate limits, streaming timeouts, and direct data-plane forwarding to sandboxes.

### Non-goals

- Durable multi-day workflow orchestration (retries, merge queues, scheduled sweeps).
- Sandbox isolation or outbound secret injection (owned by the runtime substrate).
- Shared persistent storage or strong consensus across BEAM nodes.

## 2. System topology

```mermaid
flowchart LR
  C["Clients and Peer Agents"] -->|"TLS + credential or mesh JWT"| E["Envoy Gateway Fleet (RDS + RBAC)"]
  E -->|"Control API and MCP/SSE"| B1["BEAM Node 1"]
  E -->|"Control API and MCP/SSE"| B2["BEAM Node 2"]
  B1 <-->|"TLS dist, pg, route sync"| B2
  B1 -. "xDS RDS + JWKS" .-> E
  B2 -. "xDS RDS + JWKS" .-> E
  E -->|"Direct data path (credentials stripped, target set)"| R["Runtime Router or Direct Workload"]
  R --> A["Isolated Agent Sandboxes"]
  B1 -. "Async wake RPC" .-> S["Runtime Control API"]
  B2 -. "Async wake RPC" .-> S
```

Only Envoy gateways may reach the runtime router and BEAM control listeners.
BEAM never sits on the data-plane byte path; once BEAM pushes a route to Envoy, HTTP and gRPC traffic flows straight from Envoy to the runtime router or workload.

## 3. Core primitives

Five composable primitives define the mesh. None assume a specific tracker, repository, or domain.

### 3.1 Principal and optional runtime binding

Every caller authenticates once at request entry through `Mesh.Runtime.verify_caller/1`.
Verification produces an immutable `Mesh.Principal` struct:

| Field | Type | Meaning |
| --- | --- | --- |
| `actor_id` | `String.t()` | Stable unique identity of the caller |
| `zone` | `String.t()` | Verified trust zone label |
| `expires_at` | `integer()` | Monotonic or UTC expiry of the verified credential |
| `attested_topics` | `[topic()]` | Reserved topics derived strictly from verified claims (for example, roles) |
| `runtime_binding` | `nil \| Mesh.RuntimeBinding.t()` | Optional sandbox locator (`incarnation`, `runtime_ref`) |

Human operators and CI clients attach with `runtime_binding: nil` so they can participate in discovery and messaging without synthetic sandboxes.
Callers never self-assert `actor_id`, `zone`, or `attested_topics`.

### 3.2 Attested and claimed topics (`:pg`)

A topic is an opaque `{kind, key}` string tuple (for example, `{"repo", "org/app"}` or `{"path", "src/auth"}`).

- **Attested topics** (such as `{"role", "reviewer"}`) come exclusively from `verify_caller/1` and cannot be self-claimed.
- **Claimed topics** (such as file paths or ticket IDs) are advisory hints governed by a per-zone `join` policy (default deny for reserved kinds).
- `peers` output marks each topic as `attested` or `claimed`.
- Each topic maps to an OTP `:pg` group in scope `:mesh_pg`. `:pg` replicates `{group, [pid]}` across BEAM nodes and removes dead processes on `DOWN`.

### 3.3 Directed zone policy

Policy is **default-deny** over directed zone pairs `(from_zone, to_zone)`.
Granting a capability on `(A, B)` grants zero capabilities on `(B, A)`.

| Capability | Effect for `(from_zone, to_zone)` | Notes |
| --- | --- | --- |
| `discover` | See `to_zone` sessions in `peers` and topic events | Controls visibility of sender identity on `notify` and `ask` |
| `notify` | Send one-way async messages to `to_zone` | Uses `hidden_sender_alias` if `discover(to, from)` is false |
| `ask` | Send request to `to_zone` and receive one reply | Uses burned single-use `reply_token` and `hidden_sender_alias` |
| `route` | Initiate HTTP or gRPC calls to `to_zone` endpoints | Grants a **bidirectional** L7 stream initiated by `from_zone`; BEAM hooks do not inspect data-plane bytes |

Policy also defines per-zone `join` rules for topic kinds and an optional `hidden_sender_alias` per edge (default `"anonymous"`).
Policy snapshots carry a monotonic `policy_version`; nodes reject stale reloads and fail closed on invalid policy.
A static policy check at load time warns on transitive paths that contradict a direct deny (for example, `A` reaching `C` through an automated agent zone `B`).

> [!NOTE]
> Allowing `notify` or `ask` from a higher-confidentiality zone to a lower-confidentiality zone creates a write-down channel. Deployments decide per edge whether to deny it, attach an optional edge middleware, or accept the risk.

### 3.4 Session actor, ownership, and supervision

Each attached actor runs as a `temporary` `:gen_statem` (`Mesh.Session`) on the BEAM node handling its connection.

```mermaid
stateDiagram-v2
  [*] --> attached: attach (stream open)
  attached --> parked: stream closed within idle TTL
  parked --> attached: same-node reconnect
  parked --> parked: incoming msg (enqueue and async wake)
  attached --> draining: node SIGTERM
  parked --> draining: node SIGTERM
  attached --> superseded: newer attachment wins
  parked --> superseded: newer attachment wins
  draining --> [*]: reconnect hint sent or deadline hit
  superseded --> [*]: queue forwarded if live
  attached --> [*]: detach or fatal error
  parked --> [*]: idle TTL expired or runtime gone
```

```mermaid
flowchart TD
  SUP["Mesh.Supervisor (rest_for_one)"]
  SUP --> PG[":pg scope (:mesh_pg)"]
  SUP --> POL["Mesh.Policy (versioned ETS)"]
  SUP --> RSYNC["Mesh.RouteSync (owner-versioned route table)"]
  SUP --> XDS["Mesh.XDS (Envoy RDS gRPC server)"]
  SUP --> SESS["Mesh.SessionSup (DynamicSupervisor, temporary)"]
  SESS --> S1["Mesh.Session (:gen_statem)"]
  SESS --> S2["Mesh.Session (:gen_statem)"]
```

Supervision uses `rest_for_one` with `:mesh_pg` started first, so a `:pg` restart never leaves invisible orphan sessions running.

#### Ownership, delivery, and parking contracts

- **Duplicate attachments:** Every session joins `{:actor, actor_id}` in `:pg` with `{incarnation, session_epoch, node}` (incremented per attach, never ordered by wall clock). If two sessions exist (half-open TCP, cross-node reconnect, or healed netsplit), every node applies the same total order; the loser forwards any buffered messages best-effort to the winner and transitions to `superseded`.
- **Generation tagging:** Stream monitors, timers, and async `wake` replies carry the current attachment generation. Stale `DOWN` or wake events are ignored.
- **Delivery guarantee:** Messages carry monotonic `msg_id`s with cumulative client `ack`. Delivery is **at-least-once within one live attachment** and **best-effort across node failure**.
- **Parked sessions on node loss:** Parked queues live in BEAM memory only. On graceful drain, the node wakes parked actors with non-empty queues (or transfers state to a peer) before shutdown. On hard node crash, parked queues and pending asks on that node are lost.
- **Unary request routing:** Any BEAM node can receive unary calls (`set_topics`, `mesh_inbox`, `ack`, `notify`, `ask`, `reply`, `expose`, `unexpose`). If the caller's session lives on another node, the receiver looks up `{:actor, actor_id}` in `:pg` and forwards the call, returning `503 owner_unreachable` if the owner disappears.

### 3.5 Data plane: dynamic Envoy xDS and subdomain isolation

Exposed sandbox endpoints are addressed by **subdomain**, `<route_id>.<sandbox-domain>`, on a separate registrable domain from the control API (with no parent-domain cookies).
Subdomain addressing isolates browser origins between sandboxes and preserves root paths (`/package.Service/Method`) for native gRPC.

#### Single-authority authentication via short-lived mesh JWTs

To keep Envoy runtime-agnostic without duplicating `verify_caller/1`:

1. Callers authenticate once at `attach` through `Mesh.Runtime.verify_caller/1` (whether using a runtime JWT, SPIFFE mTLS cert, or OIDC token).
2. BEAM mints a short-lived **mesh JWT** (`sub: actor_id`, `zone`, `aud: mesh-data-plane`, short TTL) signed by rotating Ed25519 cluster keys exposed to Envoy via JWKS.
3. Envoy validates the mesh JWT with `jwt_authn` and enforces per-route RBAC strictly on the verified `zone` claim, returning **`404`** on RBAC deny when `discover` is denied (matching nonexistent routes so hidden zones cannot be probed).

#### Owner-versioned route replication and xDS pushing

`:pg` replicates `{group, [pid]}` only, so route records live in `Mesh.RouteSync`:

1. Each BEAM node is authoritative for routes owned by its local sessions, tagged with `{owner_node, owner_incarnation, seq}` and an explicit lease expiry.
2. On `nodeup`, restart, or sequence gap, `Mesh.RouteSync` pulls full owner snapshots from peers and broadcasts ordered deltas thereafter.
3. **Readiness gate:** `Mesh.XDS` refuses to serve xDS snapshots until initial peer sync completes (or a bounded startup timeout elapses), and never sends removals while unsynced. Resource versions are content hashes so every synced BEAM node produces the identical RDS snapshot.
4. **v0 RDS and SRDS upgrade path:** v0 pushes standard **RDS** with a configured route cap and batched updates. If measured RDS rebuild CPU becomes a bottleneck under high churn, upgrade to **Delta SRDS** by adding an extractable shard label in the authority (`<route_id>.<shard>.<sandbox-domain>`) so Envoy's `ScopeKeyBuilder` selects a fixed hash scope cleanly.
5. **Make-before-break and revocation bounds:** `route_id` is stable per `(actor_id, incarnation, label)` (for example, a keyed hash). During drain or reconnect, the new session claims the route before the old session exits so the URL stays live. Each route carries a short lease TTL and Envoy resource TTL (where supported) so Envoy cannot fail open indefinitely if all xDS servers vanish. `expose` returns `pending` until xDS ACK or `ready` after convergence.

#### Mandatory Envoy data-plane invariants

- **Credential stripping:** Envoy strips all mesh JWTs, `Authorization`, `Cookie`, `x-forwarded-client-cert`, `x-forwarded-for`, trace headers, and all caller-supplied runtime selector headers before forwarding upstream, setting only the verified target selector and an optional policy-approved caller alias. This prevents a lower-zone sandbox from replaying a high-zone caller's credential.
- **Path hygiene:** Envoy normalizes paths, rejects escaped slashes, and rejects duplicate routing headers.
- **Timeouts:** Data-plane routes set `route_timeout: 0` with explicit `idle_timeout`, heartbeats, and `max_stream_duration` (bounded by mesh JWT expiry).
- **Pool isolation:** Configure explicit per-cluster, per-route, and per-caller stream caps so one sandbox cannot exhaust Envoy's default 1024-connection cluster limit.
- **Incarnation binding:** The runtime router must enforce incarnation binding on every request (or prohibit name and IP reuse within the lease plus drain window) so recycled sandboxes never inherit live routes even during an xDS outage.

## 4. One-way `ask` via sealed reply tokens

When `(A, B)` has `ask` permission and `(B, A)` has zero permissions, `ask` uses a recipient-bound, single-use sealed token owned by `A`'s `Mesh.Session`:

```mermaid
sequenceDiagram
  participant A as "Session A (Node 1)"
  participant B as "Session B (Node 2)"

  A->>A: check allow(A.zone, B.zone, ask), store pending ask + timer
  A->>A: AEAD-seal reply_token = {origin_id, origin_incarnation, ask_id, B.actor_id, expiry}
  A->>B: deliver envelope(from=alias_or_id, reply_to=reply_token, payload)
  B->>A: reply(reply_token, answer) via origin_id lookup
  A->>A: decrypt, verify caller == B.actor_id and now <= expiry
  A->>A: consume ask_id (idempotent ok window for retries)
  Note over B,A: Wrong caller, expired, or reused token returns 404
```

- Pending asks live in `A`'s `Mesh.Session` state (capped per session, timer per ask, cleaned up automatically when `A` exits).
- `reply_token` is AEAD-encrypted with rotating cluster keys. Nodes resolve `origin_id` through a bounded trusted node table and never call `:erlang.binary_to_term/1` on untrusted bytes.
- Guarantee: **at-most-once redemption** with best-effort delivery. If `origin_id` is unreachable, `reply` returns `503`.

## 5. Agent-facing protocol (MCP-first)

The primary agent transport is a **standard Remote MCP server** (Streamable HTTP/SSE) reached outbound through the runtime's normal egress proxy with the caller's runtime credential.
Using MCP avoids harness-specific patches across Claude Code, Codex, Hermes, Pi, T3, and custom SDKs.

Three layered delivery mechanisms work without special-casing any harness:

1. **Live push:** Harnesses supporting MCP server notifications receive incoming peer messages in real time via `notifications/message` (or resource updates).
2. **Pull plus piggybacking:** Harnesses limited to synchronous tool calls read messages with `mesh_inbox` and receive unread message headers piggybacked in the metadata of every `mesh_*` tool response.
3. **Optional turn-boundary drain:** Scale-to-zero or turn-based orchestrators can call `mesh_inbox` between turns as an additive layer.

All peer deliveries use a **fixed untrusted envelope** (`msg_id`, `from` or alias, `from_zone`, `topic`, `reply_to`, `payload`) that carries no execution authority.

| Operation | Input | Output | Policy and semantics |
| --- | --- | --- | --- |
| `attach` | `topics[]`, `last_msg_id` | `session_id`, `mesh_jwt`, event stream | Opens MCP/SSE stream; mints short-lived mesh JWT for Envoy data plane; subscribes to topic events |
| `detach` | `session_id` | `ok` | Explicit clean leave; drops topics and routes immediately |
| `mesh_inbox` | `after_msg_id`, `limit` | `[envelope()]` | Pulls queued peer messages and replies; pairs with `ack` |
| `ack` | `msg_id` | `ok` | Cumulative ack for at-least-once delivery within one attachment |
| `set_topics` | `topics[]` | `ok` | Idempotent replacement of claimed topics; enforces zone `join` policy |
| `peers` | `topics[]` | `[{peer_id, zone, matched_topics, routes, state}]` | Filters by `discover`; returns only queried topics and `route`-allowed endpoints |
| `notify` | `target \| topic`, `payload`, `ttl` | `accepted` | Async delivery; never returns counts for hidden zones; no wake on broadcast by default |
| `ask` | `target`, `payload`, `timeout` | `ask_id` (async) or `reply` | Non-blocking so callers can answer incoming requests while waiting |
| `reply` | `reply_token`, `payload` | `ok`, `404`, or `503` | Verifies `caller.actor_id` before consuming token |
| `expose` | `port`, `protocol`, `label`, `ttl` | `route_id`, `url`, `status` | Requires non-nil `runtime_binding`; renewable lease; `pending` or `ready` |
| `unexpose` | `route_id` | `ok` | Owning principal only |

### Quotas and backpressure

Admission control runs **before** enqueueing messages into a `Mesh.Session` mailbox:

- Cap payload size (default 64 KiB; pass larger artifacts by reference).
- Cap per-session mailbox bytes, message count, pending asks, topics, exposed routes, and outbound stream buffer (return `429 overloaded`; disconnect slow SSE readers).
- Coalesce `wake` calls asynchronously: at most one wake in flight per actor, exponential backoff, per-sender wake budget, and no wake on topic broadcast by default.
- Audit logs record metadata and a SHA-256 payload hash by default, never credentials, reply tokens, or raw payloads.

## 6. Runtime adapter behaviour

All runtime-specific integration lives behind one three-callback Elixir behaviour (`Mesh.Runtime`):

```elixir
defmodule Mesh.Runtime do
  @callback verify_caller(request_ctx :: map()) ::
              {:ok, Mesh.Principal.t()} | {:error, :unauthorized}

  @callback resolve_endpoint(binding :: Mesh.RuntimeBinding.t(), endpoint :: map()) ::
              {:ok,
               {:router,
                %{
                  cluster: String.t(),
                  headers_to_strip: [String.t()],
                  headers_to_set: [{String.t(), String.t()}]
                }}
               | {:direct,
                  %{
                    ip: :inet.ip_address(),
                    port: :inet.port_number(),
                    tls_sni: String.t() | nil
                  }}}
              | {:error, term()}

  @callback wake(binding :: Mesh.RuntimeBinding.t()) ::
              :ok | {:error, :gone | :retryable | term()}

  @optional_callbacks wake: 1
end
```

Adapters that run behind a shared L7 router must document whether the router supports long streams (no 60-second cutoff) and per-request incarnation checks.

## 7. Clustering and failure modes

- **Cluster transport:** BEAM nodes require `-proto_dist inet_tls` with workload mTLS certificates (for example, SPIFFE URI SAN verification and rotation). The Erlang cookie is still present and is not a security boundary; every admitted BEAM node has full control of the cluster. Keep `epmd` unexposed outside the cluster network.
- **Discovery and partitions:** Nodes discover peers via headless DNS. Tune `net_ticktime` for the target failure-detection bound, add client reconnect jitter, and test asymmetric link loss (OTP enables `prevent_overlapping_partitions` by default).
- **Scale boundary:** Benchmark target cluster size with mass-reconnect tests before setting limits; shard larger deployments into independent BEAM cells by tenant at the edge.

| Failure | Impact | Recovery |
| --- | --- | --- |
| BEAM node crashes | Attached streams disconnect; parked queues and pending asks on that node are lost | Surviving nodes drop `:pg` entries at net tick; live sandboxes reconnect with jitter and re-attach; established data-plane streams through Envoy continue |
| Rolling BEAM deploy | Draining node stops accepting new attaches, wakes queued parked actors, emits `reconnect` hints | Clients move to healthy nodes before pod exit |
| Envoy instance restarts | Active streams on that Envoy drop | Clients reconnect to healthy Envoys; new Envoy receives full current RDS snapshot from any synced BEAM `Mesh.XDS` server |
| Network partition | Sides see partial peer lists; duplicate attachments may exist briefly | Total-order `(incarnation, epoch, node)` superseding resolves duplicates on heal |
| Parked sandbox scales to zero | Inbound direct `notify` or `ask` buffers in `Mesh.Session` | Coalesced async `wake/1` resumes actor; actor drains mailbox on `attach` |

## 8. Example deployment: coding, review, and security mesh

This section shows one instantiation on Agent Substrate (`ate.dev`). None of these zone names or topics appear in mesh code.

### Adapter (`Mesh.Runtime.Substrate`)

- `verify_caller/1`: Validates the Substrate Actor JWT, maps `atespace` to `zone`, `{atespace, actor_uid}` to `actor_id`, `actor_uid` to `incarnation`, and derives attested `{"role", ...}` topics from `atespace`.
- `resolve_endpoint/2`: Returns `{:router, ...}` targeting `atenet-router`, stripping caller `ate-target-actor` and port headers and setting target actor and port headers. Note: `atenet-router`'s 60-second HTTP timeout caps direct streams unless raised or replaced, and `atenet-router` must validate `actor_uid` or forbid name reuse within the lease window.
- `wake/1`: Calls `ateapi.ResumeActor`.

### Example directed zone policy

Human operators (`human_operator`) and automated operator agents (`agent_operator`) stay in separate zones so transitive agent relays cannot bypass the `intsec` deny rule.

| From \ To | `coder` | `reviewer` | `agent_operator` | `human_operator` | `intsec` |
| --- | --- | --- | --- | --- | --- |
| `coder` | all | all | all | all | deny |
| `reviewer` | all | all | all | all | deny |
| `agent_operator` | all | all | all | all | deny |
| `human_operator` | all | all | all | all | all |
| `intsec` | all *(alias `"security"`)* | all *(alias `"security"`)* | all *(alias `"security"`)* | all | all |

*`all` = `[discover, notify, ask, route]`.*

- Coders and reviewers join claimed `{"repo", ...}`, `{"path", ...}`, `{"issue", ...}`, and `{"pr", ...}` topics; `{"role", "reviewer"}` is attested from `atespace` only.
- `intsec` discovers and messages any zone and receives single-use replies via burned tokens; non-`intsec` agents get `404` on any `intsec` target or route. This deployment explicitly accepts `intsec` write-down risk and keeps durable git pushes, CI checks, and merge queue outside the mesh.

## 9. Required acceptance tests before v0 release

| Test | Required outcome |
| --- | --- |
| Kill a BEAM node holding parked sessions and live routes | Active streams survive; new requests move or expire within lease bound; parked loss matches documented contract |
| Reconnect to Node 2 while Node 1 holds a live or parked session | Higher `(incarnation, epoch, node)` wins; loser forwards queue and exits |
| Partition cluster, register on both sides, then heal | Single winner per actor after heal; no orphaned routes |
| Replay a `reply_token` from a different actor, after expiry, or twice | Rejected with `404`; single valid redemption only; zero leaked memory |
| Probe hidden zones via `peers`, `notify`, `ask`, and Envoy routes | Identical responses (`accepted` / `404`) for hidden and nonexistent targets |
| High-zone caller calls a low-zone exposed endpoint | Target sandbox receives zero caller credentials, cookies, or identity headers |
| Recycle sandbox name or IP while an old route lease exists | Old route cannot reach the replacement incarnation |
| Hold 1,100 streams against one sandbox and flood topics or wakes | Other sandboxes stay healthy; quotas return `429`; wake calls stay coalesced |
| Restart `:mesh_pg`, `Mesh.Policy`, `Mesh.RouteSync`, and `Mesh.XDS` independently | Deterministic recovery; unsynced `Mesh.XDS` never wipes live Envoy routes |
| Kill xDS owner, retain Envoy, recycle sandbox name and IP | Old route expires within lease bound and cannot reach the replacement incarnation |

## 10. Locked v0 stack and implementation plan

### Stack

- **Language and OTP:** Elixir (`Mix`) running directly on `:pg`, `:gen_statem`, `DynamicSupervisor`, and `-proto_dist inet_tls`.
- **HTTP, MCP, and JWT:** `Bandit` + `Plug` for Streamable HTTP/SSE Remote MCP and JWKS, `JOSE` for rotating Ed25519 mesh JWTs.
- **Envoy xDS and runtime gRPC:** `grpcbox` (Erlang, called directly from Elixir) or `protobuf` + `grpc` compiling only the minimal Envoy v3 RDS/RBAC/JWT proto subset.

### v0 build slices

1. **Slice 1 (OTP core + MCP + stub runtime):** `Mesh.Policy`, `Mesh.Session` (`:gen_statem` with superseding, quotas, and AEAD `reply_token`s), `:pg` discovery, Remote MCP endpoint (`mesh_inbox`, `peers`, `notify`, `ask`, `reply`), and multi-node ExUnit tests for partitions, duplicates, and existence-leak parity.
2. **Slice 2 (Dynamic Envoy RDS + JWKS):** `Mesh.RouteSync` (owner-versioned replication + readiness gate), `Mesh.XDS` (Envoy RDS + per-route RBAC + credential stripping + subdomain isolation), and integration tests against a real pinned Envoy container.
3. **Slice 3 (Agent Substrate adapter):** `Mesh.Runtime.Substrate` (Actor JWT verification, `atenet-router` route bindings, `ateapi.ResumeActor`) and end-to-end tests with live sandboxes.
