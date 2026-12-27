# RFC 1: Live Session Mesh for Isolated Agent Runtimes

Status: Draft v1.2 (agent-ready specification)
Product overview: [Live Session Mesh (`ate-mesh`): Product Overview](rfc-001-product-readme.md)
Implementation reference: [RFC 1.1: Elixir/OTP and Envoy Implementation](rfc-001.1-elixir-envoy-implementation.md)

## 1. Problem and standalone wedges

Isolated agent runtimes manage sandbox execution and secret injection.
Durable workflow engines manage multi-day delivery state.
Neither layer provides portable, revocable access to live sandboxes across runtimes, trustworthy spend attribution across agent hops, or asymmetric coordination between live agents.

This project splits into **two independently adoptable wedges** sharing one identity and policy model:

| Wedge | Standalone value | Works alongside |
| --- | --- | --- |
| **1. Scoped Sandbox Ingress & Attribution** | Identity-scoped HTTPS/gRPC endpoints, browser origin isolation, and conserved multi-hop spend attribution | Existing messaging (NATS, Redis) and workflows (Temporal) |
| **2. Policy-Aware Agent Coordination** | Attested topic discovery, directed trust boundaries, one-way `ask`, and MCP-first messaging | Existing ingress, queues, and billing ledgers |

Higher-level interfaces (**ACP user threads**, **multiplayer browser rooms**, and **pooled specialist agents behind MCP**) are **opt-in extensions**.

### Non-goals

- Durable multi-day workflow orchestration (retries, merge queues, scheduled sweeps).
- Sandbox compute isolation or outbound secret injection.
- Replacing an organization's financial ledger or identity provider.
- HIPAA or PHI workloads in v1.

## 2. Non-negotiable invariants

Every implementation and configuration must uphold these invariants. Operators cannot disable them.

| ID | Rule |
| --- | --- |
| `MESH-1` | **Tenant boundary:** Cross-tenant discovery, messaging, and routing are denied in v1. Dedicated tenants or high-isolation tiers use one control-plane cell and router identity per tenant; pooled SaaS uses logical `tenant_id` isolation with isolated sandboxes per tenant. |
| `MESH-2` | **No self-asserted identity:** `tenant_id`, `actor_id`, `zone`, `groups`, and `attested_topics` come only from verified credentials. |
| `MESH-3` | **Default-deny directed policy:** Allowing `(A, B)` grants zero capabilities on `(B, A)`. |
| `MESH-4` | **Permanent single-label hostnames:** Ephemeral routes use `<shard>-<route_id>.<sandbox-domain>`. A retired `route_id` is never reused. By default it is 128 random bits in hex. The opt-in `words` format mints a readable ID and checks it against active and retired IDs. It tries two words, then three words, then the 128-bit hex form. An opt-in named route binds `<alias>.<sandbox-domain>` to one `(tenant_id, actor_uid)`, and no claim can move it to another actor silently. A claim needs a tenant admin or a zone in `wedges.ingress.named_routes.claim_zones`. A move to another `actor_uid` stays in the tenant and needs an explicit admin action. That action fails closed without its audit record (`MESH-12`) and cuts active streams immediately (`MESH-8`). It also ends the browser sessions, handoff codes and confirmations of the previous binding. Two or more replicas may use word IDs or named routes only with one shared transactional route store. Without it, each replica refuses new ones. Rebind an alias only between versions of one application, because the browser scopes storage to the origin. Another trust boundary needs another alias. Scaling never adds a second subdomain label. |
| `MESH-5` | **Browser isolation and exact Origin:** Cookie-authenticated upgrades (WebSocket `GET`/HTTP2 `CONNECT`) and unsafe methods require `Origin` to match `(scheme, host, port)` of the request exactly (reject missing or `null`). Strip upstream `Set-Cookie` for reserved mesh prefixes. |
| `MESH-6` | **Selective credential stripping:** Carry mesh bearer auth in `x-mesh-authorization`. Strip all inbound `x-mesh-*`, `__Host-mesh-*` cookies, proxy forwarding headers, and caller runtime selectors before upstream forwarding. Preserve non-mesh app cookies and app `Authorization`. |
| `MESH-7` | **Auth before wake:** Always evaluate rate limit, authenticate, authorize, then wake. Return identical pre-auth responses for real and nonexistent routes. Require an explicit user click before waking for any `Sec-Fetch-Site` value other than `same-origin` or `none`. |
| `MESH-8` | **Active stream revocation:** Propagate deny tombstones even while unsynced. Terminate long-lived streams in a proxy owned by the mesh that fails closed when its control-plane lease expires, enforcing `revocation_bound` without relying on a runtime abort RPC. |
| `MESH-9` | **Retry-safe recipient-bound `reply_token`:** AEAD-encrypt with a dedicated key binding `{tenant_id, origin_id, origin_actor_uid, ask_id, replier_actor_id, replier_actor_uid, expiry}` (bound to durable `actor_uid`, not transient `activation_id`, so suspended requesters still receive replies). Record consumption at the owning session (or shared store); return original `200` on retry with identical `ask_id` and payload hash within a short window, and `404` on mismatch, expiry, or unauthorized caller. |
| `MESH-10` | **Throughput vs money:** Co-operative leases apply only to renewable rate and wake quotas. Finite spend uses replay-safe `Reserve` / `Settle` reservations across distinct accounting dimensions (`customer_credits`, `execution_budget`, `provider_cash_exposure`), with atomic `jti` + ancestor-prefix claims, durable attempt records, acknowledged watermarks before dispatch, per-call token ceilings, and broker-minted `usage_event_id`. |
| `MESH-11` | **Zero PII in immutable stores:** `subjects` and immutable audit, OTel, or billing sinks carry opaque random IDs only. Keep the identity map in one erasable store per `data_region`. |
| `MESH-12` | **Audit isolation:** Audit outages fail closed only on named admin actions (`policy_reload`, `mesh explain`, admin writes). Live data-plane traffic keeps serving. |

## 3. Core primitives

### 3.1 Principal

`RuntimeService.VerifyCaller` produces an immutable `Principal`:

| Field | Type | Meaning |
| --- | --- | --- |
| `tenant_id` | string | Multi-tenant boundary mapped to an immutable `data_region` |
| `actor_id` | string | Opaque unique caller ID within `tenant_id` |
| `zone` | string | Verified trust role within `tenant_id` |
| `groups` | `string[]` | Verified group memberships |
| `expires_at` | timestamp | Credential expiry |
| `attested_topics` | `topic[]` | Reserved topics derived from verified claims |
| `runtime_binding` | optional `{actor_uid, activation_id, runtime_ref}` | Durable sandbox ID (`actor_uid` for auth and route ownership) plus per-run/restore ID (`activation_id` for streams, wakes, and usage); `null` for humans and CI |

### 3.2 Topics

A topic is a `{kind, key}` pair scoped to `tenant_id` (for example, `{"repo", "org/app"}` or `{"path", "src/auth"}`).

- **Attested topics** (such as `{"role", "reviewer"}` or `{"service", "analyst"}`) come only from `VerifyCaller`.
- **Claimed topics** are advisory hints governed by per-zone `join` rules (default deny for reserved kinds).
- Peer lookups label each topic `attested` or `claimed`.

### 3.3 Directed zone policy

Within a tenant, rules bind `(from_zone, to_zone)` to capabilities:

| Capability | Effect | Notes |
| --- | --- | --- |
| `discover` | See `to_zone` sessions in peer queries and events | Controls sender identity visibility on `notify` and `ask` |
| `notify` | Send async messages to `to_zone` | Uses edge `hidden_sender_alias` if `discover(to, from)` is false |
| `ask` | Send request to `to_zone` and receive one reply | Uses single-use `reply_token` (`MESH-9`) |
| `route` | Initiate HTTPS or gRPC calls to `to_zone` endpoints | Opens a bidirectional L7 stream; coordination hooks do not inspect data-plane bytes |

Policy snapshots carry a monotonic `policy_version`.
Nodes reject stale reloads and keep the last valid policy on an invalid push (denying all only if zero valid policies have ever loaded).
Load-time checks warn on transitive paths that contradict a direct deny.

> [!NOTE]
> Allowing `notify` or `ask` from a higher-confidentiality zone to a lower-confidentiality zone creates a write-down channel. Each deployment chooses per edge to deny it, attach an edge filter, or accept the risk.

## 4. Scoped sandbox ingress (Wedge 1)

```mermaid
flowchart LR
  C["Callers (Agents, Users, Browsers)"] -->|"x-mesh-authorization or __Host- cookie"| G["Gateway (TLS + RBAC + Exact Origin)"]
  G -->|"Direct HTTPS / gRPC (incarnation-checked)"| R["Runtime Router / Sandbox"]
  G -. "Policy, route lookup, and stream abort" .-> M["Mesh Control Plane"]
```

### 4.1 Domains, browser login, and headers

- **Domains:** Isolate external tenants or trust tiers on dedicated registrable domains separate from control, auth, and email domains. Register `<sandbox-domain>` on the Public Suffix List whenever mutually untrusted routes share one domain so `SameSite=Lax` cookies never cross sibling subdomains on top-level `GET` requests. Add `X-Robots-Tag: noindex`, an optional first-visit untrusted-content interstitial, and instant per-route or per-tenant kill switches (permitting domain rotation on abuse takedowns).
- **OAuth handoff:** Use one exact redirect URI on the control-domain auth host (PKCE, `state`, `nonce`). Redirect to a gateway-only `/.mesh/` path with a `<= 30 s` one-time code to set a route-scoped `__Host-mesh-session` cookie (`Path=/`, `Secure`, `HttpOnly`, `SameSite=Lax`, no `Domain`). Reject duplicate mesh cookies.
- **Named routes:** Bind each handoff code, session cookie, interstitial confirmation and wake confirmation to `(tenant_id, owner_actor_uid, rebind_generation)` as well as to the route. After a rebind, a browser signs in again and an open tab of the previous application cannot confirm anything. The browser still gives cookies and `localStorage` of the application to each owner of the origin. Rebind an alias only between versions or incarnations of one application in one trust boundary. Use a new alias, and thus a new origin, for another trust boundary.
- **Cross-site embeds:** Opt-in only, using `SameSite=None; Partitioned`, a distinct cookie name, popup login handoff, and gateway-owned `CSP frame-ancestors`.
- **Header handling (`MESH-6`):** Reject any `Authorization` JWT carrying the mesh issuer. Inject only verified target selectors, a per-route pseudonymous `x-mesh-user`, matched `x-mesh-groups`, an opaque charge handle, and a gateway-generated linked trace span.
- **Audience narrowing:** `expose` accepts optional tenant-scoped `allow_principals` and `allow_groups` (strictly narrowing within zone policy; `404` when `discover` is denied).

### 4.2 Wake behavior and stream revocation

- **Wake order (`MESH-7`):** Require an explicit user click before waking for any `Sec-Fetch-Site` other than `same-origin` or `none` (blocking both `cross-site` and `same-site` sibling-subdomain navigations). Cap parked requests and bytes per principal and route.
- **Protocol table for parked sandboxes:**

| Request type | While waking | On wake timeout |
| --- | --- | --- |
| Browser navigation (`GET`, `Accept: text/html`, no `Upgrade`) | Serve gateway HTML wake splash and reload | Return timeout HTML |
| API `GET` / `POST` | Park up to wake budget; never replay non-idempotent requests after upstream handoff | HTTP `503` + `Retry-After` |
| Native gRPC | Park up to wake budget | gRPC `UNAVAILABLE` + retry metadata |
| WebSocket upgrade (`GET` + `Upgrade: websocket`) | Park handshake up to wake budget | Reject upgrade (`503`) |

- **Active revocation (`MESH-8`):** Terminate long-lived streams in a mesh-owned proxy (never relying on runtime-specific abort RPCs, which may only exist as whole-sandbox suspend). When the proxy's control-plane lease expires or a deny tombstone arrives, it cuts affected streams immediately. Order revoke vs re-grant by one monotonic version (`deny` wins ties), and report IdP propagation lag separately.

## 5. Agent coordination (Wedge 2)

```mermaid
sequenceDiagram
  participant A as Requester A
  participant M as Mesh Control Plane
  participant B as Responder B

  A->>M: ask(B, payload, timeout)
  M->>M: verify allow(A.zone, B.zone, ask), mint AEAD reply_token
  M->>B: deliver envelope(from=alias_or_id, reply_to=reply_token, payload)
  B->>M: reply(reply_token, answer)
  M->>M: verify tenant, caller == B.actor_uid, expiry, then record consumption
  M->>A: deliver answer (same ask_id + payload hash retry returns 200)
```

- **Untrusted envelope:** Every delivery carries `(tenant_id, msg_id, from_or_alias, from_zone, topic, reply_to, payload)`. Payloads are untrusted model input.
- **Remote MCP contract:** Reached outbound through the runtime's egress proxy. Operations: `attach`, `detach`, `mesh_inbox`, `ack`, `set_topics`, `peers`, `notify`, `ask`, `reply`, `expose`, `unexpose`.
- **Delivery:** At-least-once within one live attachment (`msg_id` + `ack`). Cross-node failover is best-effort unless an optional durable mailbox store is configured.

## 6. Hierarchical spend attribution

Attribution attaches an ordered `{kind, id}` path (`subjects`) using opaque random IDs (`MESH-11`), for example:

- B2B: `[{"tenant", "t_01"}, {"customer", "c_88"}, {"deployment", "d_eu1"}]`
- App: `[{"app", "a_04"}, {"group", "g_123"}, {"user", "u_9a"}, {"session", "s_9f2a"}]`
- Task: `[{"org", "o_01"}, {"repo", "r_07"}, {"task", "k_1728"}, {"run", "n_42"}]`

### 6.1 Replay-safe `Reserve` and `Settle` contract (`MESH-10`)

- `Reserve(request_id, subjects, holder_id, jti_opt, jti_cap_opt, request_hash_opt, unit_kind, cost_basis, requested_units, min_units, ttl)`
  - Idempotent on `request_id`; conflicting payload replays for an existing `request_id` or `jti` return `409 Conflict`.
  - Atomically claims `jti` (if provided) and debits **all ancestor prefixes** of `subjects` in one ledger transaction; if any ancestor lacks funds, the whole reservation fails.
  - `cost_basis` binds `{model, input_tokens_est, max_output_tokens, service_tier, price_version, credential_source}` so worst-case cost is deterministic.
  - Deducts at least `min_units` (falling back automatically to exact 1-call `min_units` when a percentage bucket is smaller than `min_units` but `remaining_balance >= min_units`, preventing starvation) and returns `{reservation_id, fencing_epoch, granted_units, expires_at}`.
- `Settle(reservation_id, fencing_epoch, settle_seq, spent_units, authorized_through_units, usage_events[], unresolved_attempt_ids[], final)`
  - Enforces monotonic bounds `0 <= spent_units <= authorized_through_units <= granted_units`; ledger rejects watermark regressions and ignores stale `settle_seq`.
  - Fenced epochs are rejected except for usage events backed by a **durable pre-dispatch attempt record** written before upstream execution; those still debit the account balance.
  - `final: false` renews `expires_at` and commits `authorized_through_units` (broker waits for durable ledger ACK before dispatching calls past the previous watermark).
  - `final: true` is terminal and idempotent; on `SIGTERM`, broker stops admission first, settles finished calls, and marks still-open calls in `unresolved_attempt_ids` (holding their reserved worst-case cost rather than releasing capacity early).

### 6.2 Unified conservation tiers

One 2-RPC contract lets the external ledger enforce distinct non-fungible `unit_kind` dimensions (`customer_credits`, `execution_budget` including BYOK, and `provider_cash_exposure`) per account:

| Strategy | Ledger behavior | Crash and outage bound |
| --- | --- | --- |
| **Pre-reserved pod buckets** *(default for active/shared accounts)* | Deducts `min(target_bucket, 10% of balance)` keyed by `(subjects, stable_holder_id)` up to an account outstanding cap, falling back to exact `min_units` when `10% < min_units <= balance` | On expiry, holds `authorized_through_units` plus unresolved attempts and releases the rest; `$0` default outage fallback |
| **Exact 1-call reserve** | Grants worst-case cost for one call; settles `final: true` immediately | `$0` overspend |
| **Postpaid / soft cap** | Grants soft cap; settles asynchronously | Bounded by in-flight calls plus lag |

Brokers enforce a hard per-call token ceiling matching `cost_basis`, persist a durable pre-dispatch attempt record before dialing upstream, and stop admitting calls at `expires_at - max_call_duration`.
Sticky routing by `session_id` is an optimization; single-owner `jti` conservation uses the atomic ledger claim in `Reserve`.

### 6.3 Charge tokens and raw-unit emitters

- **`x-mesh-charge-token`:** Signed (`typ=mesh-charge+jwt`, `aud=llm-broker`, dedicated key) binding `{jti, tenant_id, subjects, session_id, actor_uid, activation_id, request_id, trace_id, limits: [{unit_kind, max_units}], exp}` (reserve `tenant`, `customer`, `user`, `group` kinds).
- **Payer guarantee:** Strict billing requires **one principal per `actor_uid`**. Shared multi-user sandboxes mark usage `workload_asserted` and invalidate tokens when their request ends.
- **Authoritative emitters (zero sandbox self-reporting):**

| `kind` | Emitter | Raw units | Join key |
| --- | --- | --- | --- |
| `turn` | Mesh control plane | `turns`, `actions`, `peer_msgs`, `wakes`, `duration_ms` | `(subjects, session_id, trace_id)` |
| `tokens` | External LLM broker | `model`, `input_tokens`, `cached_tokens`, `output_tokens`, `reasoning_tokens`, broker-minted `usage_event_id` | Verified `x-mesh-charge-token` + runtime credential |
| `infra` | Runtime adapter / host | `wall_sec`, `cpu_ms` (sum max per `activation_id`), `memory_mib_sec`, `snapshot_mib`, `egress_bytes`, `pool_class` | `(actor_uid, activation_id, session_id)` rolled up to `subjects` |

Downstream billing applies a versioned price book and reconciles against provider invoices. Caller `idempotency_key` only returns cached responses for identical request hashes.

## 7. Configuration surface and adapters

Every operator-tunable setting is explicit and validated at startup. Non-listed rules in Section 2 are hardcoded.

| Config key | Scope | Default | Constraint / purpose |
| --- | --- | --- | --- |
| `wedges.ingress.enabled` | Deployment | `false` | Enables Wedge 1 (scoped sandbox endpoints) |
| `wedges.ingress.route_id_format` | Deployment | `hex` | `words` mints `<shard>-<word>-<word>` IDs. Needs a durable `adapters.route_store` |
| `wedges.ingress.named_routes.enabled` | Deployment | `false` | Allows aliases: `<alias>.<sandbox-domain>` (`MESH-4`). Needs a durable `adapters.route_store` |
| `wedges.ingress.named_routes.claim_zones` | Deployment | `[]` | Zones that may claim a free alias. When empty, only a tenant admin may claim one |
| `wedges.ingress.named_routes.reserved_aliases` | Deployment | `[]` | Labels that no caller may claim, in addition to the built-in list and the `auth_host` label |
| `adapters.route_store.backend` | Deployment | `runtime_derived` | `disk` keeps grants, retired IDs and alias owners for one replica. `postgres` keeps them for all replicas. Word IDs and named routes need `postgres` with two or more replicas |
| `wedges.coordination.enabled` | Deployment | `true` | Enables Wedge 2 (agent discovery and messaging) |
| `extensions.{acp,room,service_pool,meter}` | Deployment | `false` | Opt-in feature flags; zero overhead when off |
| `revocation_bound_ms` | Deployment | `30000` | Must exceed `lease_ttl_ms` and `net_ticktime_ms` |
| `limits.max_payload_bytes` | Tenant / Zone | `65536` | Enforced before enqueueing (`429 overloaded`) |
| `limits.mailbox_{bytes,msgs}` | Tenant / Zone | `1048576` / `256` | Per-session admission cap |
| `limits.wake_timeout_ms` | Route / Zone | `15000` | Max park time before `503` / `UNAVAILABLE` |
| `limits.wake_bulkhead_max` | Adapter | `64` | Max concurrent `Wake` calls across runtime adapter |
| `meter.bucket_pct` | Account | `10` | Balance-aware bucket sizing (`1` to `25`) |
| `meter.outage_fallback_units` | Account | `0` | Financial fallback during ledger outage (`0` default) |
| `ingress.interstitial_enabled` | Tenant | `true` | Gateway untrusted-content interstitial on first browser visit |
| `ingress.allow_iframe_embed` | Route | `false` | Opt-in for `SameSite=None; Partitioned` + `frame-ancestors` |
| `audit.fail_closed_actions` | Deployment | `[policy_reload, explain, admin]` | Actions halted during audit sink outage (`MESH-12`) |

### Route names

| Form | Host label | Lifetime |
| --- | --- | --- |
| Hex (default) | `<shard>-<32 hex digits>` | One route. A retired ID never returns |
| Words (opt-in) | `<shard>-<word>-<word>` or `<shard>-<word>-<word>-<word>` | One route. A retired ID never returns |
| Named (opt-in) | `<alias>` | One actor, until an admin rebinds the alias |

- A word ID is a name. It is easy to guess, so it protects nothing. Authentication and policy protect each route form (`MESH-7`).
- The `runtime_derived` route store keeps names in memory, so a restart forgets the owners and the retired IDs. Use it for word IDs and aliases only in local development.
- Two replicas can get requests for one name at the same time. Only a transaction in the shared `postgres` store decides which claim or rebind wins. A replica that has peers but no shared store refuses new word IDs and aliases with `shared_store_required`.
- The kind and the tenant of a name are permanent, also after its retirement. A retired word or hex ID never becomes an alias.
- A retirement names the owner and the generation that it ends. A late one gets an error and does not change the binding of the next owner.
- After its session ends, the owner may claim its alias again. Any other actor gets `409`.
- `unexpose` and an admin removal retire the alias. Only an admin rebind can use it again.
- `PUT /routes/named/<alias>` binds an alias, and rebinds it with `"rebind": true`. `DELETE /routes/named/<alias>?tenant=<id>` removes it. Both need a tenant admin and an audit record.
- The gateway takes the zone of the owner from the live session of that actor. Without one, it asks the runtime through `LookupRoute`. An unknown actor gets `422`. If the request has an `owner_zone`, it must match, or the answer is `403`.
- The browser keeps cookies and storage by origin. After a rebind, the new actor can read what the previous application stored there. Section 4.1 gives the rule.
- Enable `words` or named routes after every replica runs a release that knows them. An older release refuses the configuration keys and the stored alias records.

### Out-of-process gRPC contracts and local DX

- **Versioned protobuf services** (with HTTP JSON mappings, deadlines, and one black-box conformance suite):
  - `RuntimeService`: `VerifyCaller`, `ResolveEndpoint`, durable route lookup, optional idempotent `Wake(actor_uid, activation_id)`. Portability requires **two independent out-of-process adapters** passing the suite.
  - `ProvisionerService` (optional): `EnsureActor`, `Suspend`.
  - `MeterService` (optional): `Reserve`, `Settle`, `EmitUsage`.
- **5-minute laptop quickstarts** (`*.localhost`, explicitly flagged local-dev-only so prod checks are never relaxed):
  - `mesh dev ingress`: proves allow, `404` deny, active SSE revocation, and `mesh explain`.
  - `mesh dev coordination`: proves attested discovery, one-way `ask`/`reply`, denied reverse `notify`, and `mesh_inbox`/`ack`.
- **Diagnostics:** `mesh explain --tenant <id> <principal> <target_or_route>` (tenant-admin scoped and audited).

## 8. 3-node cluster benchmarks

Compare each wedge against its simplest incumbent (**Wedge 1:** static Envoy wildcard + `ext_authz`; **Wedge 2:** NATS `allow_responses`; **Spend:** direct Postgres reservation) and publish hardware, configs, and p50/p95/p99:

| Benchmark | 3-node workload | Pass bar |
| --- | --- | --- |
| **Model-visible latency** | Real Claude Code and Codex clients (idle and mid-turn) | Publish wall time until the **model acts** and % unseen per client |
| **Ingress bake-off** | 100, 1k, 3k routes; 10 to 50 changes/s; 2k live HTTP/gRPC/WS streams | Publish-to-ACK p99 < 2 s; warm p99 delta < 5 ms vs static Envoy; zero stream resets |
| **Chaos + revocation** | 60 s partition + `kill -9` 1 of 3 nodes + group revocation + 20 recycled IPs/names | Zero cross-tenant or stale-incarnation deliveries; active streams cut `<= 30 s`; zero route wipes |
| **Budget race & replay** | 100 parallel calls with **one `jti` across 3 broker pods**, nested sub-budgets, ledger outage, 10k mock calls | Zero wrong-payer or double-spent `jti` charges; `$0` outage overspend; 100% reconciliation |
| **Wake storm & overload** | 50 mixed GET/POST/gRPC/WS hits to parked sandbox; 1 actor flooding 1,100 streams beside 10 rooms | 1 provision per incarnation; zero duplicate non-idempotent runs; healthy p99 < 150 ms; flat memory |
| **24-hour soak & upgrade** | 24 h peak load with rolling mixed-version restarts | Zero memory, process, or route leaks; no manual repair |
