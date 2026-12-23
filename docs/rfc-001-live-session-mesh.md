# RFC 1: Live Session Mesh for Isolated Agent Runtimes

Status: Draft v1.0 (project specification)
Implementation reference: [RFC 1.1: Elixir/OTP and Envoy Implementation](rfc-001.1-elixir-envoy-implementation.md)

## 1. Problem and wedges

Isolated agent runtimes manage sandbox execution and secret injection.
Durable workflow engines manage multi-day delivery state.
Neither layer gives teams a standard way to expose identity-scoped ephemeral sandbox endpoints, attribute nested agent spend cleanly, or coordinate live agents across asymmetric trust boundaries.

To allow incremental adoption without replacing existing infrastructure, this project defines **two independently adoptable wedges** built on one shared identity and policy model:

| Wedge | Adopt standalone when you want | Works alongside |
| --- | --- | --- |
| **1. Scoped Sandbox Ingress and Attribution** | Identity-scoped HTTPS/gRPC endpoints for ephemeral sandboxes, browser origin isolation, and trustworthy multi-hop spend attribution | Existing messaging (NATS, Redis) and durable workflows (Temporal) |
| **2. Policy-Aware Agent Coordination** | Live topic discovery, asymmetric trust boundaries, one-way `ask`, and MCP-first messaging for ephemeral agents | Existing ingress, queues, and billing ledgers |

Higher-level interfaces (**ACP user threads**, **multiplayer browser rooms**, and **pooled specialist agents behind MCP**) are **opt-in extensions**, not prerequisites for either wedge.

### Non-goals

- Durable multi-day workflow orchestration (retries, merge queues, scheduled sweeps).
- Sandbox compute isolation or outbound secret injection (owned by the runtime substrate).
- Replacing an organization's existing financial ledger or IdP.

## 2. Core primitives

All primitives are language-agnostic and carry zero domain assumptions.

### 2.1 Principal, tenant, zone, and groups

Every caller authenticates once through a runtime adapter, producing an immutable `Principal`:

| Field | Type | Meaning |
| --- | --- | --- |
| `tenant_id` | string | Hard multi-tenant ownership boundary (for example, customer or org ID) |
| `actor_id` | string | Stable unique caller identity within `tenant_id` (sandbox UID or user ID) |
| `zone` | string | Verified trust role within `tenant_id` (for example, `worker`, `reviewer`, `admin`) |
| `groups` | `string[]` | Verified group memberships (for example, OIDC groups or community IDs) |
| `expires_at` | timestamp | Credential expiry |
| `attested_topics` | `topic[]` | Reserved topics derived strictly from verified claims (never self-asserted) |
| `runtime_binding` | optional `{incarnation, runtime_ref}` | Sandbox locator and immutable incarnation ID (`null` for humans and CI clients) |

**Tenant isolation rule:** Cross-tenant discovery, messaging, and routing are **unconditionally denied** unless an explicit cross-tenant federation rule permits them. Two customers holding identical `zone` names can never see or reach each other.

### 2.2 Attested and claimed topics

A topic is an opaque `{kind, key}` string pair scoped to `tenant_id` (for example, `{"repo", "org/app"}` or `{"path", "src/auth"}`).

- **Attested topics** (such as `{"role", "reviewer"}` or `{"service", "analyst"}`) derive exclusively from verified credentials.
- **Claimed topics** are advisory work hints governed by a per-zone `join` policy (default deny for reserved kinds).
- Discovery output marks every topic `attested` or `claimed`.

### 2.3 Directed zone policy

Within a tenant, policy is **default-deny** over directed pairs `(from_zone, to_zone)`.
Granting a capability on `(A, B)` grants zero capabilities on `(B, A)`.

| Capability | Effect for `(from_zone, to_zone)` | Security note |
| --- | --- | --- |
| `discover` | See `to_zone` sessions in peer queries and events | Controls whether `to_zone` sees `from_zone`'s real identity |
| `notify` | Send async messages to `to_zone` | Uses edge `hidden_sender_alias` when `discover(to, from)` is false |
| `ask` | Send request to `to_zone` and receive one reply | Uses single-use, recipient-bound `reply_token` and `hidden_sender_alias` |
| `route` | Initiate HTTPS or gRPC calls to `to_zone` endpoints | Opens a **bidirectional** L7 stream; coordination hooks do not inspect data-plane bytes |

Policy snapshots carry a monotonic `policy_version`. Nodes reject stale reloads, fail closed on invalid policy, and warn at load time on transitive paths that contradict a direct deny (for example, an automated agent zone bridging two mutually denied zones).

> [!NOTE]
> Allowing `notify` or `ask` from a higher-confidentiality zone to a lower-confidentiality zone creates a write-down channel. Deployments choose per edge to deny it, attach an edge filter, or explicitly accept the risk.

## 3. Scoped sandbox ingress invariants (Wedge 1)

```mermaid
flowchart LR
  C["Callers (Agents, Users, Browsers)"] -->|"Mesh JWT or __Host- cookie"| G["Gateway (TLS + RBAC + Selective Strip)"]
  G -->|"Direct HTTPS / gRPC (incarnation-checked)"| R["Runtime Router / Sandbox"]
  G -. "Policy, route lookup, and revocation" .-> M["Mesh Control Plane"]
```

### 3.1 Immutable single-label hostnames and browser isolation

- **Permanent URL shape:** Exposed endpoints use a single-label subdomain `<route_id>.<sandbox-domain>` on a registrable domain separate from the control API. Scaling migrations never add a second subdomain label (which would break saved URLs, OAuth callbacks, browser storage, and single-label `*.<sandbox-domain>` wildcard certificates). If a gateway requires shard extraction, encode the shard prefix inside the single label (`<shard>-<route_id>.<sandbox-domain>`) from day one.
- **Same-site protection:** Sibling subdomains are different origins but the **same site**. Deployments serving untrusted browser content MUST register `<sandbox-domain>` on the Public Suffix List (or isolate tenants on distinct registrable domains), issue **`__Host-`** mesh cookies (`Secure; HttpOnly`), and enforce `Origin` checks against CSRF. Cross-site iframe embeds require explicit opt-in (`SameSite=None; Partitioned`) and framing allowlists (`CSP frame-ancestors`).
- **Native gRPC:** Subdomain addressing preserves root paths (`/package.Service/Method`) with zero prefix rewriting.

### 3.2 Selective credential stripping and trace continuity

- **Strip mesh credentials only:** The gateway MUST strip mesh JWT headers, `__Host-mesh-*` cookies, `x-forwarded-client-cert`, and caller-supplied runtime routing selectors before forwarding upstream. This prevents a lower-trust sandbox from replaying a high-trust caller's mesh identity.
- **Preserve application auth:** Non-mesh application cookies and upstream app `Authorization` headers (when distinct from mesh auth) pass through so ordinary sandboxed apps keep working.
- **Linked tracing:** Strip untrusted incoming trace headers only when replacing them with a gateway-generated linked span so end-to-end tracing stays intact without trusting sandbox spans.

### 3.3 Audience narrowing, wake semantics, and revocation

- **Audience narrowing:** `expose` accepts optional `allow_principals` and `allow_groups` that strictly **narrow** access within the zone policy. Denied callers receive `404` when `discover` is false (identical to nonexistent routes).
- **Incarnation binding:** Routes bind to `(tenant_id, actor_id, incarnation, label)`. Runtime routers must validate incarnation on every request (or prohibit name and IP reuse within the lease plus drain window).
- **Non-GET wake contract:** An HTML wake splash page applies **only** to browser navigation (`GET` with `Accept: text/html`). `POST`, API `GET`, gRPC, and WebSocket requests to a parked sandbox park up to a bounded wake timeout and return `503 Service Unavailable` with `Retry-After` if readiness is not reached. Non-idempotent retries require caller idempotency keys.
- **Long streams and revocation bound:** Long-lived streams (SSE, WebSocket, gRPC) decouple from short JWT TTLs via periodic control-plane re-validation. Every deployment publishes a **maximum revocation bound** (target `<= 30 s`) covering both new requests and terminating established streams when a user, group, route, or policy is revoked.

## 4. Policy-aware agent coordination (Wedge 2)

### 4.1 One-way `ask` via recipient-bound sealed tokens

```mermaid
sequenceDiagram
  participant A as "Requester A"
  participant M as "Mesh Control Plane"
  participant B as "Responder B"

  A->>M: ask(B, payload, timeout)
  M->>M: verify allow(A.zone, B.zone, ask), mint AEAD reply_token bound to B.actor_id
  M->>B: deliver envelope(from=alias_or_id, reply_to=reply_token, payload)
  B->>M: reply(reply_token, answer)
  M->>M: verify caller == B.actor_id and now <= expiry, consume once
  M->>A: deliver answer
```

- `reply_token` is an AEAD-encrypted, single-use token bound to `{origin_id, origin_incarnation, ask_id, replier_actor_id, expiry}` with a short idempotent `ok` retry window. Wrong caller, expired, or replayed tokens return `404`.
- All peer messages arrive in a fixed untrusted envelope (`msg_id`, `from` or alias, `from_zone`, `topic`, `reply_to`, `payload`). Callers must treat peer payloads as untrusted model input (zone policy controls who may deliver input, not what a prompt-injected model attempts).

### 4.2 Agent-facing contract (MCP-first)

The primary agent interface is Remote MCP (Streamable HTTP/SSE) reached outbound through the runtime's egress proxy:

| Operation | Semantics |
| --- | --- |
| `attach` / `detach` | Open or close a session stream; `attach` supports `last_msg_id` resume and mints a short-lived mesh JWT |
| `mesh_inbox` / `ack` | Pull queued envelopes and send cumulative acks; unread headers piggyback on `mesh_*` responses for synchronous clients |
| `set_topics` / `peers` | Idempotent claimed-topic update (policy-checked) and `discover`-filtered peer lookup returning queried topics and `route`-allowed endpoints only |
| `notify` / `ask` / `reply` | Async `notify` (returns `accepted`, never hidden peer counts), non-blocking `ask`, and recipient-bound `reply` |
| `expose` / `unexpose` | Register or revoke a scoped `<route_id>.<sandbox-domain>` endpoint with renewable lease (`pending` or `ready`) |

**Delivery contract:** At-least-once within one live attachment (`msg_id` + `ack`). Cross-node failover is best-effort by default; deployments requiring durable mailboxes configure an optional durable store adapter rather than relying on volatile memory.

## 5. Trustworthy hierarchical spend attribution

Spend is metered in **normalized cost (microdollars or credits)** derived from raw measured units, attributed to an ordered `{kind, id}` hierarchy (`subjects`), for example:

- `[{"tenant", "acme"}, {"customer", "globex"}, {"deployment", "eu-west-1"}]`
- `[{"app", "bosun"}, {"group", "discord:guild:123"}, {"user", "joe"}, {"session", "s_9f2a"}]`
- `[{"org", "homelab"}, {"repo", "homelab"}, {"task", "HOME-1728"}, {"run", "r_42"}]`

### Mandatory conservation and anti-spoofing invariants

1. **Workload and request binding (fixes payer spoofing):** On a shared sandbox serving multiple users, `x-mesh-charge-token` is bound to `{jti, tenant_id, subjects, session_id, workload_incarnation, request_id, trace_id, max_microdollars, exp}`. The LLM broker verifies that the calling sandbox's `Actor JWT` matches `workload_incarnation` and enforces `jti` limits so a sandbox cannot bill Alice for Bob's work.
2. **Atomic budget conservation via co-operative infrastructure leases:** Trusted broker and mesh replicas obtain non-overlapping capacity and spend slices from the durable external ledger (Monzo `distrate` / Doorman lease pattern: `lease_ttl`, `refresh_interval`, bounded `safe_capacity`). Parallel calls and nested sub-budgets debit atomically against leased slices; maximum overspend during a ledger outage is strictly bounded by active leases plus `safe_capacity`. **Untrusted sandboxes never receive co-operative leases.**
3. **Append-only attenuation across hops:** Downstream calls (such as pooled specialist agents) may only append narrower child tags to `subjects` and lower `max_microdollars`, never rewrite inherited parent prefixes.
4. **Three authoritative raw-unit emitters (zero sandbox self-reporting):**

| `kind` | Authoritative emitter | Raw units | Join key |
| --- | --- | --- | --- |
| `:turn` | Mesh control plane | `turns`, `actions`, `peer_msgs`, `wakes`, `duration_ms` | `(subjects, session_id, trace_id)` |
| `:tokens` | External LLM broker | `model`, `input_tokens`, `cached_tokens`, `output_tokens`, `reasoning_tokens`, `idempotency_key` | Verified `x-mesh-charge-token` (`jti`, `session_id`, `trace_id`) + `Actor JWT` |
| `:infra` | Runtime adapter / k8s | `wall_sec`, `cpu_ms`, `memory_mib_sec`, `snapshot_mib`, `egress_bytes`, `pool_class` | `(actor_id, incarnation, session_id)` rolled up to `subjects` |

Downstream billing applies a versioned price book, idempotent deduplication, and late-event reconciliation against provider invoices.

## 6. Out-of-process adapter contracts and auditability

To let Go, Python, Rust, or TypeScript teams adopt the mesh without writing internal runtime code, all three extension boundaries expose **versioned gRPC/HTTP APIs** backed by a language-agnostic conformance test suite:

- **`RuntimeService`:** `VerifyCaller`, `ResolveEndpoint`, optional `Wake`. Production readiness requires at least two independent passing adapters (for example, Agent Substrate and Kubernetes Pods).
- **`ProvisionerService` (optional):** `EnsureActor`, `Suspend` (for on-demand user threads or specialist pools).
- **`MeterService` (optional):** `LeaseBudget`, `SettleUsage`, `EmitUsage`.

### Auditability and diagnostics

- **Durable decision audit stream:** Emit immutable records (`timestamp`, `tenant_id`, `principal`, `policy_version`, `target_incarnation`, `capability`, `outcome`, `trace_id`) to an external audit sink (never logging credentials, tokens, or raw payloads by default).
- **Operator diagnostics:** Ship `mesh explain <principal> <target_or_route>` (returns exact policy rule, version, and deny reason) and a per-gateway route and policy version status view.

## 7. Opt-in future extensions

These build cleanly on RFC 1 without expanding core blast radius:

- **ACP User Threads:** 1:1 IDE/chat thread bound to a sandbox via `ProvisionerService`.
- **Multiplayer Browser Rooms:** Control-plane terminated SSE/WebSocket rooms decoupling hundreds of viewers from sleeping sandboxes.
- **Specialist Agents behind MCP (`ServicePool`):** Pooled `{"service", name}` dispatch with least-loaded selection, sticky `conversation_id` follow-ups, MCP progress/cancellation, and attenuated sub-budget tokens.

## 8. Adoption benchmarks and verification gates

Every benchmark runs against a reproducible baseline of **NATS + Postgres + one static Envoy wildcard route with `ext_authz`**, publishing hardware, load generators, and p50/p95/p99/p99.9 distributions (3+ control nodes, 3+ gateways, 3+ zones):

| Benchmark | Workload and injected failures | Acceptance bar |
| --- | --- | --- |
| **Model-visible latency** | Real Claude Code, Codex, and Hermes clients (idle and mid-turn) | Publish wall time until the **model acts** on peer input and % unseen per client (compat matrix) |
| **Ingress bake-off** | 1k, 5k, 20k routes; 10 to 200 changes/s; 10k active HTTP/gRPC/WS streams | Publish-to-all-gateways ACK p99 < 2 s; warm p99 delta < 5 ms vs static Envoy; zero stream resets |
| **Chaos + revocation** | 60 s partition + `kill -9` 1/3 control nodes + group revocation + 50 recycled sandbox IPs/names | **Zero** cross-tenant or stale-incarnation deliveries; revocation <= 30 s including live streams; zero route wipes on rejoin |
| **Budget race & billing** | 500 parallel calls on one budget, nested sub-budgets, token replay, 10 m ledger outage, 1M calls | Zero wrong-payer charges; overspend strictly within lease + `safe_capacity`; >= 99.9% provider invoice match |
| **Wake storm & isolation** | 1k simultaneous mixed GET/POST/gRPC/WS hits to parked sandbox; 1 abusive actor flooding 1,100 streams beside 100 healthy rooms | 1 provision per incarnation; zero duplicate non-idempotent executions; healthy p99 < 150 ms; flat memory |
| **Soak & human ops** | 7-day soak at 2x peak with rolling mixed-version upgrades + non-maintainer engineer trial | Zero memory/route leaks; outside engineer installs in < 1 day and diagnoses 3 injected faults in < 30 min each |
