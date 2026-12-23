# RFC: Distributed Elixir/OTP and Envoy Live Session Mesh

Status: Draft v1.1 (comprehensive E2E plan for review)
Scope: Generic live coordination, peer discovery, scoped routing, and pluggable spend attribution in front of isolated agent runtimes (such as Agent Substrate)

## 1. Problem and scope

Isolated agent runtimes manage sandbox isolation and secret injection.
Durable workflow engines manage multi-day delivery state.
Neither layer gives concurrent agents, user threads, and model-driven interactive pages a generic, horizontally scalable way to discover peers, exchange messages across asymmetric trust boundaries, share live browser origins safely, and attribute per-user spend without a stateful singleton or vendor lock-in.

This RFC defines a live session fabric built from two core components plus two pluggable boundaries:

- **Elixir/OTP cluster (core):** Owns live session presence, `:pg` topic discovery, mailboxes, multiplayer room fan-out, directed zone policy, and dynamic Envoy RDS route pushing.
- **Envoy gateway fleet (core):** Owns L7 ingress, mesh JWT validation, per-route RBAC (zone, user, and group), credential stripping, streaming timeouts, and direct data-plane forwarding.
- **`Mesh.Runtime` (pluggable):** Connects any sandbox runtime (Agent Substrate, Firecracker, Kubernetes pods, local stubs).
- **`Mesh.Meter` (pluggable):** Connects any spend ledger, LLM broker, or telemetry sink without coupling the mesh to one billing or database stack.

### Non-goals

- Durable multi-day workflow orchestration (retries, merge queues, scheduled sweeps).
- Sandbox isolation or outbound secret injection (owned by the runtime substrate).
- Storing durable financial ledgers inside BEAM RAM or requiring consensus on the session hot path.

### Modularity and blast-radius rule (core vs opt-in)

Keep the always-on core small (`Mesh.Principal`, `Mesh.Policy`, `:pg`, `Mesh.Session`, and Remote MCP).
Every additional capability runs as an **opt-in, feature-flagged OTP module** in its own isolated supervision subtree with fail-closed defaults:

| Module | Default | Enabled when you need | Blast radius if changed or disabled |
| --- | --- | --- | --- |
| Core (`Policy`, `:pg`, `Session`, `MCP`) | On | Peer discovery and directed agent messaging | Minimal core surface |
| `Mesh.RouteSync` + `Mesh.XDS` | Opt-in | Dynamic Envoy RDS subdomains (`expose`) | Zero effect on MCP messaging |
| `Mesh.Frontend.ACP` + `Provisioner` | Opt-in | User threads backed by on-demand sandboxes (T3) | Isolated to user-thread frontend |
| `Mesh.Frontend.Room` | Opt-in | BEAM-terminated multiplayer SSE/WS rooms (shared pages) | Isolated to room subscribers |
| `Mesh.ServicePool` | Opt-in | Pooled specialist agents behind MCP (`{:service, name}`) | Isolated to service-pool routing |
| `Mesh.Meter` | Opt-in | Per-user budget checks, charge tokens, and usage sinks | Isolated to budget/telemetry hooks |

## 2. End-to-end topology

```mermaid
flowchart LR
  U["Users (T3 ACP, Browser, Discord)"] -->|"OIDC / per-origin mesh JWT"| E["Envoy Fleet (RDS + RBAC)"]
  A["Peer Agents (MCP)"] -->|"Runtime credential / mesh JWT"| E
  E -->|"Control API, MCP, ACP, live rooms"| B["Elixir/OTP Cluster (:pg + Mesh.Session)"]
  B -. "Dynamic RDS + JWKS" .-> E
  E -->|"Direct data path (creds stripped, x-mesh-user + charge_token)"| R["Runtime Router / Sandboxes"]
  B -. "Optional wake / ensure_actor" .-> S["Runtime Control API"]
  R -. "LLM call + signed charge_token" .-> M["Pluggable LLM Broker / Ledger"]
  B -. "Usage events + OTel metrics" .-> M
```

Only Envoy gateways may reach the runtime router and BEAM control listeners.
BEAM stays off the data-plane byte path for warm sandboxes; while a sandbox is `parked`, BEAM temporarily serves a wake splash route and swaps Envoy RDS directly to the runtime router when the sandbox attaches.

## 3. Core primitives

### 3.1 Principal, groups, and optional runtime binding

Every caller authenticates once through `Mesh.Runtime.verify_caller/1`, producing an immutable `Mesh.Principal`:

| Field | Type | Meaning |
| --- | --- | --- |
| `actor_id` | `String.t()` | Stable unique identity (agent UID or user ID) |
| `zone` | `String.t()` | Verified trust zone label |
| `groups` | `[String.t()]` | Verified group memberships (for example, OIDC groups or Discord guild IDs) |
| `expires_at` | `integer()` | Expiry of the verified credential |
| `attested_topics` | `[topic()]` | Reserved topics derived strictly from verified claims (for example, roles) |
| `runtime_binding` | `nil \| Mesh.RuntimeBinding.t()` | Optional sandbox locator (`incarnation`, `runtime_ref`) |

Human users, T3 clients, and CI jobs attach with `runtime_binding: nil`. Callers never self-assert `actor_id`, `zone`, `groups`, or `attested_topics`.

### 3.2 Attested and claimed topics (`:pg`)

A topic is an opaque `{kind, key}` string tuple (for example, `{"repo", "org/app"}`, `{"path", "src/auth"}`, or `{"page", route_id}`).

- **Attested topics** (such as `{"role", "reviewer"}`) come exclusively from `verify_caller/1`.
- **Claimed topics** are advisory hints governed by a per-zone `join` policy (default deny for reserved kinds).
- `peers` marks every topic `attested` or `claimed`.
- Each topic maps to an OTP `:pg` group in scope `:mesh_pg`. `:pg` replicates `{group, [pid]}` across nodes and cleans up on `DOWN`.

### 3.3 Directed zone policy

Policy is **default-deny** over directed zone pairs `(from_zone, to_zone)`.
Granting a capability on `(A, B)` grants zero capabilities on `(B, A)`.

| Capability | Effect for `(from_zone, to_zone)` | Notes |
| --- | --- | --- |
| `discover` | See `to_zone` sessions in `peers` and topic events | Controls sender identity visibility on `notify` and `ask` |
| `notify` | Send one-way async messages to `to_zone` | Uses `hidden_sender_alias` if `discover(to, from)` is false |
| `ask` | Send request to `to_zone` and receive one reply | Uses burned single-use `reply_token` and `hidden_sender_alias` |
| `route` | Initiate HTTP or gRPC calls to `to_zone` endpoints | Grants a **bidirectional** L7 stream; BEAM hooks do not inspect data-plane bytes |

Policy snapshots carry a monotonic `policy_version`; nodes reject stale reloads and fail closed on invalid policy.
Load-time validation warns on transitive paths that contradict a direct deny (for example, `A` reaching `C` through an automated agent zone `B`).

> [!NOTE]
> Allowing `notify` or `ask` from a higher-confidentiality zone to a lower-confidentiality zone creates a write-down channel. Deployments choose per edge to deny it, attach an optional edge middleware, or accept the risk.

### 3.4 Session actor, ownership, and supervision

Each live actor, user thread, or shared interactive page runs as a `temporary` `:gen_statem` (`Mesh.Session`) under `Mesh.SessionSup`.

```mermaid
stateDiagram-v2
  [*] --> attached: attach (stream open)
  attached --> parked: stream closed within idle TTL
  parked --> attached: same-node reconnect
  parked --> parked: incoming msg or visit (enqueue + async wake)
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
  SUP --> RSYNC["Mesh.RouteSync (owner-versioned routes)"]
  SUP --> XDS["Mesh.XDS (Envoy RDS gRPC server)"]
  SUP --> SESS["Mesh.SessionSup (DynamicSupervisor, temporary)"]
  SESS --> S1["Mesh.Session (:gen_statem)"]
  SESS --> S2["Mesh.Session (:gen_statem)"]
```

- **Supervision:** `rest_for_one` starts `:mesh_pg` first so a `:pg` restart never leaves invisible orphan sessions.
- **Duplicate ownership:** Sessions join `{:actor, actor_id}` with `{incarnation, session_epoch, node}` (never wall clock). On duplicate attachments or healed netsplits, every node applies the same total order; the loser forwards buffered messages best-effort and exits as `superseded`.
- **Generation tagging:** Stream monitors, timers, and async `wake` replies carry attachment generation; stale events are ignored.
- **Delivery contract:** Monotonic `msg_id` plus cumulative `ack` gives **at-least-once delivery within one live attachment** and **best-effort across node failure**. Parked queues on a crashed node are lost; graceful drain wakes queued parked actors or hands off state before shutdown.
- **Unary forwarding:** Any BEAM node forwards unary calls for remote sessions via `{:actor, actor_id}` in `:pg` (`503 owner_unreachable` if absent).

### 3.5 Data plane: dynamic Envoy RDS, subdomains, and user/group RBAC

Exposed endpoints use **subdomain isolation**, `<route_id>.<sandbox-domain>`, on a separate registrable domain from the control API (zero parent-domain cookies). This isolates browser origins across generated pages and preserves root paths (`/package.Service/Method`) for native gRPC.

#### Unified authentication via short-lived mesh JWTs

1. Callers authenticate once through `Mesh.Runtime.verify_caller/1` (Agent JWT, SPIFFE mTLS, or OIDC).
2. BEAM mints a short-lived **mesh JWT** (`sub: actor_id`, `zone`, `groups`, `aud: mesh-data-plane`, short TTL) signed by rotating Ed25519 keys exposed to Envoy via JWKS.
3. For browser navigation to `<route_id>.<sandbox-domain>`, an unauthenticated hit redirects through a mesh auth endpoint that mints a short-lived `HttpOnly; SameSite=Lax` mesh JWT cookie scoped strictly to that single `<route_id>.<sandbox-domain>` origin.
4. Envoy validates the JWT (header or per-origin cookie) via `jwt_authn` and evaluates per-route RBAC against `zone`, `sub`, and `groups`, returning **`404`** when `discover` is denied.

#### Audience narrowing on `expose`

An actor calling `expose` may optionally pass `allow_principals` or `allow_groups` (for example, a single user or a Discord guild). Audience filters can **only narrow** within the zone policy, never widen past it.

#### Owner-versioned route replication and xDS invariants

1. `Mesh.RouteSync` replicates routes with `{owner_node, owner_incarnation, seq}` and explicit lease expiry (full sync on `nodeup` or sequence gap, ordered deltas thereafter).
2. **Readiness gate:** `Mesh.XDS` refuses to serve Envoy until initial peer sync finishes and never sends removals while unsynced. Resource versions are content hashes so every synced node emits the identical RDS snapshot.
3. **v0 RDS and SRDS upgrade path:** v0 pushes plain **RDS** with a route cap and batched updates. Above ~2,000 to 5,000 active routes or high churn, switch to **Delta SRDS** using an explicit shard label (`<route_id>.<shard>.<sandbox-domain>`).
4. **Make-before-break and parked wake swap:** `route_id` is stable per `(actor_id, incarnation, label)`. On drain, the new session claims the route before the old one exits. While a sandbox is `parked`, Envoy routes `<route_id>.<sandbox-domain>` to BEAM's wake splash handler and swaps RDS straight to the runtime router once attached.
5. **Credential stripping (mandatory):** Envoy strips mesh JWTs, `Authorization`, `Cookie`, `x-forwarded-client-cert`, `x-forwarded-for`, trace headers, and all caller runtime selectors before forwarding upstream, injecting only the verified target selector, safe caller identity headers (`x-mesh-user`, `x-mesh-groups`), and optional signed `x-mesh-charge-token`.
6. **Streaming, pools, and incarnation safety:** Routes set `route_timeout: 0`, explicit `idle_timeout`, `max_stream_duration` (bounded by JWT expiry), per-cluster/per-route/per-caller stream limits, path normalization, and escaped-slash rejection. Runtime routers must enforce incarnation binding or forbid name/IP reuse within the lease plus drain window.

## 4. One-way `ask` via sealed reply tokens

When `(A, B)` has `ask` permission and `(B, A)` has zero permissions, `A`'s `Mesh.Session` owns the pending ask and mints a recipient-bound, single-use AEAD token:

```mermaid
sequenceDiagram
  participant A as "Session A (Node 1)"
  participant B as "Session B (Node 2)"

  A->>A: check allow(A.zone, B.zone, ask), store pending ask + timer
  A->>A: AEAD-seal reply_token = {origin_id, origin_incarnation, ask_id, B.actor_id, expiry}
  A->>B: deliver envelope(from=alias_or_id, reply_to=reply_token, payload)
  B->>A: reply(reply_token, answer) via trusted origin table
  A->>A: decrypt, verify caller == B.actor_id and now <= expiry
  A->>A: consume ask_id (short idempotent ok window)
  Note over B,A: Wrong caller, expired, or reused token returns 404
```

- Tokens use rotating cluster keys and resolve `origin_id` via a bounded trusted node table (never `:erlang.binary_to_term/1` on untrusted bytes).
- Guarantee: **at-most-once redemption** with best-effort delivery (`503` if origin is unreachable).

## 5. Pluggable frontends, interfaces, and agent protocol

Core `Mesh.Session` primitives support four interface patterns through opt-in modules without duplicating policy, routing, or metering:

| Interface pattern | Addressing | Envoy / BEAM path | Sandbox scaling | Spend attribution |
| --- | --- | --- | --- | --- |
| **Peer agent mesh** (core) | `actor_id` or `:pg` topic (`path`, `issue`) | Remote MCP over BEAM | Existing live actors or `wake/1` | Per actor or task |
| **User threads** (opt-in `ACP`) | 1:1 `thread_id` | ACP frontend on BEAM | `Provisioner` + idle suspend | Per user |
| **Shared pages** (opt-in `Room`) | `<route_id>.<domain>` + `allow_groups` | Envoy RDS direct + BEAM `:pg` room | Wake splash swap + freeze idle pages | Signed `x-mesh-charge-token` per member |
| **Specialist agent as MCP** (opt-in `ServicePool`) | Pooled `{"service", name}` `:pg` group | MCP tool call on BEAM with progress SSE | Least-loaded warm pool or fork on demand | Sub-budget `x-mesh-charge-token` inherited from caller |

- **MCP frontend (core, default for agents):** Standard Remote MCP (Streamable HTTP/SSE) reached outbound through the runtime's egress proxy. Zero harness special-casing across Claude Code, Codex, Hermes, Pi, and T3:
  1. Push via MCP `notifications/message` where supported.
  2. Pull via `mesh_inbox` plus unread header piggybacking on every `mesh_*` tool response for synchronous harnesses.
  3. Optional turn-boundary drain for scale-to-zero orchestrators.
- **ACP frontend (opt-in):** Maps one IDE/T3 thread to one `Mesh.Session` using `Mesh.Runtime.Provisioner` (`ensure_actor/2`, `suspend/1`).
- **Multiplayer room stream (opt-in):** Browser SSE/WebSockets terminate on BEAM (`:pg` room per page), letting hundreds of members share presence and live model-driven UI diffs while avoiding runtime router stream timeouts and letting idle sandboxes sleep.
- **Specialist agent as MCP (`Mesh.ServicePool`, opt-in):** Exposes specialist agents (for example, a data-warehouse analyst or cluster observer) as standard MCP tools. Specialist sandboxes join an attested `{"service", name}` `:pg` group; BEAM dispatches tool calls to the least-loaded live session (or invokes `Provisioner.ensure_actor/2` on empty or saturated pools), routes optional `conversation_id` follow-ups back to the same warm session, and streams MCP `notifications/progress` and cancellation across multi-step queries.

All peer deliveries use a **fixed untrusted envelope** (`msg_id`, `from` or alias, `from_zone`, `topic`, `reply_to`, `payload`) granting zero execution authority.

| Operation | Input | Output | Policy and semantics |
| --- | --- | --- | --- |
| `attach` | `topics[]`, `last_msg_id` | `session_id`, `mesh_jwt`, stream | Opens stream; mints short-lived mesh JWT; subscribes to topic events |
| `detach` | `session_id` | `ok` | Explicit leave; drops topics and routes immediately |
| `mesh_inbox` | `after_msg_id`, `limit` | `[envelope()]` | Pulls queued messages and replies; pairs with `ack` |
| `ack` | `msg_id` | `ok` | Cumulative ack within one attachment |
| `set_topics` | `topics[]` | `ok` | Idempotent claimed-topic replacement; enforces `join` policy |
| `peers` | `topics[]` | `[{peer_id, zone, matched_topics, routes, state}]` | Filters by `discover`; returns queried topics and `route`-allowed endpoints |
| `notify` | `target \| topic`, `payload`, `ttl` | `accepted` | Async; never returns hidden peer counts; no wake on broadcast by default |
| `ask` | `target \| {:service, name}`, `payload`, `timeout`, `conversation_id` | `ask_id` or `reply` | Non-blocking; optional pooled dispatch and sticky follow-ups when `ServicePool` is enabled |
| `reply` | `reply_token`, `payload` | `ok`, `404`, or `503` | Verifies `caller.actor_id` before consuming token |
| `expose` | `port`, `protocol`, `label`, `ttl`, `allow_principals`, `allow_groups` | `route_id`, `url`, `status` | Requires `runtime_binding`; narrows within zone policy; `pending` or `ready` |
| `unexpose` | `route_id` | `ok` | Owning principal only |

### Quotas and backpressure

Admission control runs **before** enqueueing into `Mesh.Session`:

- Cap payload size (default 64 KiB), mailbox bytes/count, pending asks, topics, exposed routes, and outbound stream buffers (`429 overloaded`; disconnect slow readers).
- Coalesce `wake` calls asynchronously (at most one in flight per actor, exponential backoff, per-sender wake budget, no wake on broadcast).

## 6. Pluggable spend attribution and metering (zero lock-in)

Spend is metered in **normalized cost (microdollars or credits)**, not turn counts.
Rather than hardcoding users, teams, or tickets, metering attaches an ordered list of **attribution subjects** (`subjects: [{kind, id}]`, matching the `{kind, id}` shape of topics):

- Interactive user session: `[{"user", "joe"}, {"group", "discord:guild:123"}]`
- Autonomous work item: `[{"task", "HOME-1728"}, {"repo", "org/homelab"}]`
- Multi-tenant service call: `[{"tenant", "acme"}, {"service", "snowflake-agent"}, {"user", "alice"}]`

This lets an external ledger enforce hierarchical budgets (for example, per-user daily caps, per-task caps, and per-tenant monthly caps simultaneously) from the same token and event stream.

```mermaid
sequenceDiagram
  participant C as "Caller (User, Agent, or Task)"
  participant B as "Elixir/OTP Mesh"
  participant S as "Sandbox / Specialist Pool"
  participant G as "External LLM Broker / Ledger"

  C->>B: trigger action (verified principal + subjects)
  B->>B: optional Mesh.Meter.check_budget(subjects, action)
  B->>S: forward action + signed x-mesh-charge-token
  S->>G: model request + Actor JWT + x-mesh-charge-token
  G->>G: reserve + settle actual tokens against subject ledger(s)
  G-->>B: optional usage / budget_exhausted webhook or event
  B-->>C: stream live cost badge or pause model actions (read-only stays live)
```

- **Signed subject attribution (`x-mesh-charge-token`):** On requests into a shared sandbox or pooled specialist agent (`Mesh.ServicePool`), BEAM mints a short-lived signed token `{subjects, route_id, trace_id, max_microdollars, exp}` (attenuating `max_microdollars` as a capped sub-budget across transitive hops). Sandboxes pass it to the LLM gateway and cannot forge another subject's budget or widen permissions.
- **No durable ledger in BEAM RAM:** The authoritative spend ledger lives externally (for example, Postgres `FACT-12` broker, Stripe, or Redis). BEAM caches short budget leases and never resets budgets on restart.
- **Zero-lock-in observability:**
  - **Metrics (Prometheus / OTel):** Emit low-cardinality counters and histograms keyed by `{zone, subject_kind, route_kind}` (never unbounded `id` values as Prometheus labels).
  - **Usage event stream (`Mesh.Meter.emit_usage/1`):** Emit immutable raw-unit usage envelopes across three authoritative emitters so pricing stays outside the mesh and any dashboard (Grafana, Discord `/usage`, T3 status bar, task receipts) or billing ledger can join them by `(subjects, session_id, trace_id)`:

| `kind` | Authoritative emitter | Raw units recorded | Correlated by |
| --- | --- | --- | --- |
| `:turn` | Elixir `Mesh.Session` | `turns`, `actions`, `peer_msgs`, `wakes`, `duration_ms` | `subjects`, `session_id`, `route_id`, `trace_id` |
| `:tokens` | LLM broker / gateway | `model`, `input_tokens`, `cached_tokens`, `output_tokens`, `reasoning_tokens`, `cost_microdollars` | Verified `x-mesh-charge-token` + `Actor JWT` |
| `:infra` | `Mesh.Runtime` (Substrate / k8s) | `wall_sec`, `cpu_ms`, `memory_mib_sec`, `snapshot_mib`, `egress_bytes`, `pool_class` | `actor_id`, `incarnation`, `session_id` (rolled up to `subjects`) |

No sandbox self-reports usage. Downstream sinks apply operator rate cards to compute total spend across tokens and compute or efficiency metrics such as cost per turn or cost per task.

## 7. Pluggable Elixir behaviours

```elixir
defmodule Mesh.Runtime do
  @callback verify_caller(request_ctx :: map()) ::
              {:ok, Mesh.Principal.t()} | {:error, :unauthorized}

  @callback resolve_endpoint(binding :: Mesh.RuntimeBinding.t(), endpoint :: map()) ::
              {:ok,
               {:router, %{cluster: String.t(), headers_to_strip: [String.t()], headers_to_set: [{String.t(), String.t()}]}}
               | {:direct, %{ip: :inet.ip_address(), port: :inet.port_number(), tls_sni: String.t() | nil}}}
              | {:error, term()}

  @callback wake(binding :: Mesh.RuntimeBinding.t()) ::
              :ok | {:error, :gone | :retryable | term()}

  @optional_callbacks wake: 1
end

defmodule Mesh.Runtime.Provisioner do
  @callback ensure_actor(principal :: Mesh.Principal.t(), spec :: map()) ::
              {:ok, Mesh.RuntimeBinding.t()} | {:error, term()}

  @callback suspend(binding :: Mesh.RuntimeBinding.t()) :: :ok | {:error, term()}
end

defmodule Mesh.Meter do
  @type subject :: {kind :: String.t(), id :: String.t()}

  @callback check_budget(subjects :: [subject()], action :: map()) ::
              {:ok, max_microdollars :: non_neg_integer() | :unlimited} | {:error, :budget_exceeded}

  @callback emit_usage(event :: map()) :: :ok
end
```

## 8. Clustering, failure modes, and scaling breakpoints

- **Transport:** BEAM nodes require `-proto_dist inet_tls` with workload mTLS certs (SPIFFE URI SAN check and rotation). Keep `epmd` private; treat admitted BEAM nodes as full-trust.
- **Partitions:** Tune `net_ticktime`, add reconnect jitter, and test asymmetric link loss (`prevent_overlapping_partitions` is on by default).

### Failure modes

| Failure | Impact | Recovery |
| --- | --- | --- |
| BEAM node crashes | Streams disconnect; parked queues and pending asks on that node are lost | Surviving nodes drop `:pg` entries at net tick; live actors reconnect with jitter; established Envoy streams continue |
| Rolling BEAM deploy | Draining node wakes queued parked actors and emits `reconnect` hints | Clients move to healthy nodes; make-before-break keeps routes live |
| Envoy instance restarts | Streams on that Envoy drop | Clients reconnect; new Envoy gets full RDS snapshot from any synced `Mesh.XDS` |
| Network partition | Partial peer lists and brief duplicate sessions | Deterministic `(incarnation, epoch, node)` superseding reconciles on heal |
| Parked sandbox wakes | Inbound message or browser hit arrives while sleeping | Async coalesced `wake/1` resumes actor; Envoy swaps splash route to runtime router |

### Scaling breakpoints (10 to 100k users)

| Scale | Primary bottleneck | Mitigation built into design |
| --- | --- | --- |
| **10 to 100 users** | Cluster RAM from idle sandboxes | Idle suspend (30 to 120s); BEAM holds live viewer SSE/WS while sandboxes sleep |
| **1,000 to 10k users** | 1. Envoy plain RDS rebuilds (~2k to 5k routes)<br/>2. Cold-start / snapshot IOPS bursts<br/>3. Shared guild DB row locks on spend | 1. Upgrade to Delta SRDS (`<route_id>.<shard>.<domain>`)<br/>2. Pre-warmed fork pools + freeze completed read-only pages to static assets<br/>3. Local spend-slice leases from durable ledger |
| **100k+ users** | 1. Full-mesh BEAM ceiling (~30 to 50 nodes)<br/>2. Single k8s cluster (~5k pods) and router limits<br/>3. LLM provider RPM/TPM caps | 1. Independent 10 to 20 node BEAM + Envoy + Substrate **cells** routed by `<route_id>.<cell>.<domain>`<br/>2. Multi-cluster pools per cell<br/>3. Multi-provider routing + credit gate before wake |

## 9. Example deployment: homelab coding, review, security, and Discord

This section is one instantiation on Agent Substrate (`ate.dev`). None of these names exist in mesh code.

- **Adapter (`Mesh.Runtime.Substrate`):** Validates Substrate Actor JWTs (`atespace` maps to `zone`, `actor_uid` to `incarnation`), routes through `atenet-router`, wakes via `ateapi.ResumeActor`.
- **Metering (`Mesh.Meter.FactoryBroker`):** Delegates spend reserve/settle to `factory-broker` (`FACT-12`) using signed `x-mesh-charge-token` headers and streams usage events to OTel/Grafana without tying the mesh to `factory-db`.
- **Zones:** `coder`, `reviewer`, `agent_operator`, `human_operator`, `intsec`, and per-guild `discord_guild` zones. Human and agent operators stay separate to prevent transitive relays to `intsec`.
- **Policy:** `coder`, `reviewer`, and `agent_operator` communicate symmetrically and get `404` on `intsec`. `intsec` can `discover`, `notify`, `ask` (alias `"security"`, burned reply tokens), and `route` to any zone (deployment explicitly accepts `intsec` write-down risk). Discord guild sandboxes expose shared interactive pages with `allow_groups: ["discord:guild:<id>"]`, terminating member SSE/WebSockets on BEAM so 60-second `atenet-router` timeouts never cut live viewers.

## 10. End-to-end build plan and acceptance gates

### Stack

- **Elixir/OTP (`Mix`):** `:pg`, `:gen_statem`, `DynamicSupervisor`, `-proto_dist inet_tls`, `Bandit`/`Plug`, `JOSE`, and `grpcbox` (or `protobuf`/`grpc`) for Envoy v3 RDS/RBAC/JWT protos.

### Four reversible build slices

| Slice | Deliverables | Exit gates (must pass before next slice) |
| --- | --- | --- |
| **1. OTP core + MCP** | `Mesh.Policy`, `Mesh.Session` (`:gen_statem`), `:pg` discovery, quotas, AEAD `reply_token`, Remote MCP (`mesh_inbox`, `peers`, `notify`, `ask`, `reply`), stub runtime | Multi-node ExUnit tests pass: duplicate reconnect superseding, partition heal, `reply_token` actor-binding and replay (`404`), hidden-zone existence parity, `rest_for_one` restarts, 1,100-stream/flood `429` limits |
| **2. Dynamic Envoy RDS + Subdomains** | `Mesh.RouteSync` (versioned replication + readiness gate), `Mesh.XDS` (RDS + JWKS + per-route zone/user/group RBAC + credential stripping + wake splash swap) | Real pinned Envoy integration tests pass: unsynced BEAM never wipes live routes, low-zone sandbox receives zero caller creds/cookies, recycled name/IP blocked within lease bound, native gRPC + browser origin isolation verified |
| **3. Substrate + Interactive Frontends** | `Mesh.Runtime.Substrate`, optional `Provisioner` (`ensure_actor`, `suspend`), ACP thread frontend (T3), BEAM multiplayer room SSE/WS + per-origin browser cookie exchange | Live Agent Substrate tests pass: T3 thread suspend/resume, coder/reviewer peer discovery, Discord guild shared page with 50+ concurrent BEAM viewers and zero cross-guild access |
| **4. Pluggable Metering + Scale Soak** | `Mesh.Meter` behaviour, signed `x-mesh-charge-token`, OTel/Prometheus counters + structured usage event stream, example `factory-broker` adapter, RDS vs SRDS benchmark | Per-user budget enforcement verified (forged charge token rejected, read-only page survives budget exhaustion), RDS rebuild CPU and mass-reconnect benchmarks recorded to set SRDS/cell thresholds |
