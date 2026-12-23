# RFC 1: Live Session Mesh for Isolated Agent Runtimes

Status: Draft v1.1 (project specification)
Implementation reference: [RFC 1.1: Elixir/OTP and Envoy Implementation](rfc-001.1-elixir-envoy-implementation.md)

## 1. Problem and wedges

Isolated agent runtimes manage sandbox execution and secret injection.
Durable workflow engines manage multi-day delivery state.
Neither layer gives teams portable, revocable access to live sandbox sessions across runtime providers, trustworthy spend attribution across agent hops, or policy-aware coordination across asymmetric trust boundaries.

To allow incremental adoption without replacing existing infrastructure, this project defines **two independently adoptable wedges** on one shared identity and policy model:

| Wedge | Adopt standalone when you want | Works alongside |
| --- | --- | --- |
| **1. Scoped Sandbox Ingress and Attribution** | Identity-scoped HTTPS and gRPC endpoints for ephemeral sandboxes, browser origin isolation, and trustworthy multi-hop spend attribution | Existing messaging (NATS, Redis) and durable workflows (Temporal) |
| **2. Policy-Aware Agent Coordination** | Live attested discovery, asymmetric trust boundaries, one-way `ask`, and MCP-first messaging for ephemeral agents | Existing ingress, queues, and billing ledgers |

Higher-level interfaces (**ACP user threads**, **multiplayer browser rooms**, and **pooled specialist agents behind MCP**) are **opt-in extensions**.

### Non-goals

- Durable multi-day workflow orchestration (retries, merge queues, scheduled sweeps).
- Sandbox compute isolation or outbound secret injection (owned by the runtime substrate).
- Replacing an organization's financial ledger or IdP.
- HIPAA or PHI workloads in v1.

## 2. Core primitives

All primitives are language-agnostic and carry zero domain or runtime assumptions.

### 2.1 Principal, tenant, zone, and groups

Every caller authenticates once through a runtime adapter, producing an immutable `Principal`:

| Field | Type | Meaning |
| --- | --- | --- |
| `tenant_id` | string | Hard multi-tenant boundary; mapped to an immutable `data_region` |
| `actor_id` | string | Stable unique caller identity within `tenant_id` (opaque random ID) |
| `zone` | string | Verified trust role within `tenant_id` (for example, `worker`, `reviewer`, `admin`) |
| `groups` | `string[]` | Verified group memberships |
| `expires_at` | timestamp | Credential expiry |
| `attested_topics` | `topic[]` | Reserved topics derived strictly from verified claims (never self-asserted) |
| `runtime_binding` | optional `{incarnation, runtime_ref}` | Sandbox locator and immutable incarnation ID (`null` for humans and CI clients) |

**Tenant isolation rule:** Cross-tenant discovery, messaging, and routing are denied in v1 (federation is deferred). For external multi-tenant deployments, a dedicated control-plane cell and per-cell router identity form the hard confidentiality boundary.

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

Policy snapshots carry a monotonic `policy_version`. Nodes reject stale reloads, keep the last valid policy and alarm on an invalid reload (denying all only when no valid policy has ever loaded), and warn at load time on transitive paths that contradict a direct deny.

> [!NOTE]
> Allowing `notify` or `ask` from a higher-confidentiality zone to a lower-confidentiality zone creates a write-down channel. Deployments choose per edge to deny it, attach an edge filter, or explicitly accept the risk.

## 3. Scoped sandbox ingress invariants (Wedge 1)

```mermaid
flowchart LR
  C["Callers (Agents, Users, Browsers)"] -->|"x-mesh-authorization or __Host- cookie"| G["Gateway (TLS + RBAC + Exact Origin)"]
  G -->|"Direct HTTPS / gRPC (incarnation-checked)"| R["Runtime Router / Sandbox"]
  G -. "Policy, route lookup, and stream abort" .-> M["Mesh Control Plane"]
```

### 3.1 Immutable hostnames, browser security, and domain abuse

- **Permanent single-label hostnames:** Exposed endpoints use `<shard>-<route_id>.<sandbox-domain>` (one DNS label under `*.<sandbox-domain>`, with at least 128 bits of randomness in `route_id`, never reused after `unexpose`). Scaling migrations never add a second subdomain label, keeping URLs, OAuth callbacks, browser storage, and single-label wildcard certificates stable.
- **Tenant and abuse domains:** External deployments MUST isolate external tenants or trust tiers on dedicated registrable domains separate from control, auth, and email domains (do not rely on Public Suffix List inclusion as the sole boundary). Set `X-Robots-Tag: noindex`, show a gateway-owned untrusted-content interstitial on first browser visit, provide per-route and per-tenant instant kill switches, and permit URL rotation on abuse takedowns.
- **Browser login handoff and cookie defense:**
  - Use one exact OAuth redirect URI on the control-domain auth host (PKCE, `state`, and `nonce`). Hand off to `<shard>-<route_id>.<sandbox-domain>` with a `<= 30 s` one-time code redeemed on a gateway-reserved `/.mesh/` path that is never forwarded upstream.
  - Set route-scoped `aud` on the browser session cookie (rejected by MCP and control APIs), using `__Host-mesh-session` (`Path=/`, `Secure`, `HttpOnly`, `SameSite=Lax`, no `Domain`). Cross-site iframe embeds require explicit opt-in (`SameSite=None; Partitioned`, distinct cookie name, popup login handoff, and gateway-owned `CSP frame-ancestors`).
  - Strip upstream `Set-Cookie` headers matching the reserved prefix (plus any `Domain=` attribute) and reject requests carrying duplicate mesh cookies so a sandbox cannot fixate its own host's cookie.
  - **Exact Origin check (blocks Cross-Site WebSocket Hijacking):** For every cookie-authenticated unsafe HTTP method and WebSocket upgrade (`GET` or HTTP/2 `CONNECT`), require `Origin` to match the request `Host` exactly (never suffix matching; reject missing or `null` `Origin`).

### 3.2 Selective credential stripping and trace continuity

- Carry mesh bearer auth in a dedicated `x-mesh-authorization` header (never query strings) and reject any `Authorization` JWT carrying the mesh issuer.
- Strip **all** inbound `x-mesh-*` headers (and underscore variants), `__Host-mesh-*` cookies, `x-envoy-*`, `Forwarded`, `X-Forwarded-*`, `x-forwarded-client-cert`, and caller-supplied runtime selectors before forwarding upstream.
- Preserve non-mesh application cookies and application `Authorization` headers so ordinary sandboxed apps keep working.
- Inject only verified target selectors, a per-route pseudonymous user ID (`x-mesh-user`), only the groups that matched the route rule (`x-mesh-groups`), an opaque charge handle, and a gateway-generated linked trace span.

### 3.3 Ordering, wake semantics, and active stream revocation

- **Strict request order:** Always evaluate **rate limit, authenticate, authorize, then wake**. Return an identical pre-auth response for real and nonexistent hostnames (no route oracle), require a user click before waking when `Sec-Fetch-Site` is `cross-site`, and cap parked requests and bytes per principal and route.
- **Audience narrowing:** `expose` accepts optional tenant-scoped `allow_principals` and `allow_groups` (strictly narrowing within zone policy; `404` when `discover` is denied).
- **Protocol-specific wake behavior (for parked sandboxes):**

| Request type | Behavior while waking | On wake timeout |
| --- | --- | --- |
| Browser navigation (`GET`, `Accept: text/html`, no `Upgrade` header) | Serve gateway HTML wake splash page and reload on ready | Return gateway timeout HTML |
| API `GET` / `POST` | Park up to wake budget; never replay non-idempotent requests after upstream handoff | Return HTTP `503` with `Retry-After` |
| Native gRPC | Park up to wake budget | Return gRPC `UNAVAILABLE` with retry metadata |
| WebSocket upgrade (`GET` + `Upgrade: websocket`) | Park handshake up to wake budget | Reject upgrade with `503` |

- **Active stream revocation (`<= 30 s` from mesh receipt):** Neither Envoy RDS nor `ext_authz` terminates already-open SSE, WebSocket, or gRPC streams. Deployments claiming a `<= 30 s` revocation bound (propagation plus cut time `<= 30 s`) MUST route long streams through a revocation-aware component (stream-terminating proxy or runtime router abort RPC; avoid `max_stream_duration <= 30 s`, which breaks long streams). Any node receiving a deny tombstone calls the idempotent abort RPC `(route_id, incarnation, seq)` with retry until ACK, propagates deny tombstones even while unsynced, orders revoke vs re-grant by one monotonic version (`deny` wins ties), and closes gateway xDS streams if isolated from peer quorum beyond `(revocation_bound - margin)`. Report IdP propagation lag separately.

## 4. Policy-aware agent coordination (Wedge 2)

```mermaid
sequenceDiagram
  participant A as "Requester A"
  participant M as "Mesh Control Plane"
  participant B as "Responder B"

  A->>M: ask(B, payload, timeout)
  M->>M: verify allow(A.zone, B.zone, ask), mint AEAD reply_token
  M->>B: deliver envelope(from=alias_or_id, reply_to=reply_token, payload)
  B->>M: reply(reply_token, answer)
  M->>M: verify tenant, caller == B.actor_id + incarnation, now <= expiry
  M->>A: deliver answer (consume once)
```

- **Sealed reply tokens:** `reply_token` is AEAD-encrypted (separate key from mesh JWTs, with `kid` rotation and `tenant_id` plus purpose as associated data) binding `{tenant_id, origin_id, origin_incarnation_opt, ask_id, replier_actor_id, replier_incarnation_opt, expiry}`. Wrong caller, wrong incarnation, expired, or replayed tokens return `404` (with a short idempotent `ok` retry window only while the caller remains authorized).
- **Untrusted envelope:** Peer messages arrive in a fixed envelope (`tenant_id`, `msg_id`, `from` or alias, `from_zone`, `topic`, `reply_to`, `payload`). Payloads are untrusted model input; zone policy controls delivery, never model execution.
- **MCP-first operations:** Remote MCP (Streamable HTTP/SSE outbound through egress) exposes `attach`, `detach`, `mesh_inbox`, `ack`, `set_topics`, `peers`, `notify`, `ask`, `reply`, `expose`, and `unexpose`. Delivery is at-least-once within one live attachment (`msg_id` + `ack`) and best-effort across node failure unless an optional durable mailbox adapter is configured.

## 5. Trustworthy hierarchical spend attribution

Spend is metered from raw measured units attributed to an ordered `{kind, id}` hierarchy (`subjects`), using **opaque random IDs** (identity mapping stays in one erasable store for GDPR erasure; raw PII never enters immutable audit, OTel, or billing sinks):

- B2B example: `[{"tenant", "t_01"}, {"customer", "c_88"}, {"deployment", "d_eu1"}]`
- App example: `[{"app", "a_04"}, {"group", "g_123"}, {"user", "u_9a"}, {"session", "s_9f2a"}]`
- Task example: `[{"org", "o_01"}, {"repo", "r_07"}, {"task", "k_1728"}, {"run", "n_42"}]`

### Mandatory conservation and payer-binding invariants

1. **Separate throughput from money:** Co-operative capacity leases apply strictly to **renewable rate and wake quotas** (`req/s`, `wakes/min`). **Finite non-renewable resources** (`microdollars`, `credits`, `tokens`, or `cpu_ms`) use pessimistically conserved, replay-safe reservations via `MeterService`:
   - `Reserve(request_id, subjects, holder_id, unit_kind, requested_units, min_units, ttl)` is idempotent on `request_id`, durably deducts at least `min_units` (or grants `0` to prevent partial-grant starvation), and returns `{reservation_id, fencing_epoch, granted_units, expires_at}`.
   - `Settle(reservation_id, fencing_epoch, settle_seq, spent_units, authorized_through_units, usage_events[], final)` uses **cumulative** `spent_units`, ignores stale `settle_seq` or fenced epochs (except already-issued usage events), renews `expires_at` on `final: false`, and treats `final: true` as terminal and idempotent (sent only when in-flight calls reach zero, and on graceful `SIGTERM`).
2. **Pre-reserved pod buckets from day one (unified Tiers A, B, and C):** With one replay-safe 2-RPC contract, the external ledger chooses the conservation strategy per account with zero mesh changes:
   - **Pre-reserved pod buckets (default for active/shared accounts):** Keyed by `(subjects, stable_holder_id)` using pod identity so a restarted pod recovers its open reservation. Balance-aware sizing grants `min(target_bucket, 10% of remaining_balance)` (capped by a per-account max outstanding reserved limit), falling back to exact 1-call reserves on low balances. Brokers stop admitting new calls at `expires_at - max_call_duration`, rely on sticky routing by `session_id` as an optimization, and enforce single-owner `jti` conservation via mandatory atomic ledger claims (never sticky routing alone).
   - **Exact 1-call reserve:** Special case where `granted_units` covers one call (`final: true` on settle).
   - **Postpaid / soft cap (internal or trusted accounts):** Ledger grants a soft cap and settles asynchronously.
3. **Bounded crash hold via write-ahead watermarks:** Default financial outage fallback is `$0` (or pre-reserved headroom for a fixed pod cap). Before spending past its last committed watermark, a broker advances `authorized_through_units` via `Settle(final: false)`. On reservation expiry without settlement, the ledger holds **only** `authorized_through_units` (accepting late `Settle` until reconciliation closes it) and releases the remainder immediately, preventing crash-loop balance lockouts.
4. **Honest payer attribution boundary:** `x-mesh-charge-token` (`typ=mesh-charge+jwt`, `aud=llm-broker`, separate signing key) binds `{jti, tenant_id, subjects, session_id, workload_incarnation, request_id, trace_id, max_microdollars, exp}` (with `cnf` mTLS binding where supported; reserve `tenant`, `customer`, `user`, `group` kinds so callers cannot append spoofed parent tags). Strict billing isolation requires **one principal per incarnation**; on shared multi-user sandboxes, mark usage `workload_asserted` and invalidate each token when its originating request ends.
5. **Three authoritative raw-unit emitters (zero sandbox self-reporting):**

| `kind` | Authoritative emitter | Raw units | Join key |
| --- | --- | --- | --- |
| `turn` | Mesh control plane | `turns`, `actions`, `peer_msgs`, `wakes`, `duration_ms` | `(subjects, session_id, trace_id)` |
| `tokens` | External LLM broker | `model`, `input_tokens`, `cached_tokens`, `output_tokens`, `reasoning_tokens`, broker-minted `usage_event_id` | Verified `x-mesh-charge-token` (`jti`, `session_id`, `trace_id`) + runtime credential |
| `infra` | Runtime adapter / host | `wall_sec`, `cpu_ms`, `memory_mib_sec`, `snapshot_mib`, `egress_bytes`, `pool_class` | `(actor_id, incarnation, session_id)` rolled up to `subjects` |

The broker mints a unique `usage_event_id` per upstream provider call (caller `idempotency_key` may only return a cached response for an identical request hash). Downstream billing applies a versioned price book and reconciles against provider invoices.

## 6. Normative adapter contracts, local DX, and auditability

### Out-of-process wire contracts

All three boundaries are defined as **versioned protobuf gRPC services** (with HTTP JSON mappings, explicit error codes, deadlines, and required vs optional methods) verified by one black-box conformance suite:

- **`RuntimeService`:** `VerifyCaller`, `ResolveEndpoint`, optional `Wake` (idempotent on `(actor_id, incarnation)` with explicit deadline, adapter-level bulkhead, circuit breaker, and wake failure budget), and durable route/incarnation lookup. Portability requires at least **two independently implemented out-of-process adapters** (for example, Agent Substrate and Docker or Kubernetes) passing the same suite.
- **`ProvisionerService` (optional):** `EnsureActor`, `Suspend`, cancellation, and idempotency semantics.
- **`MeterService` (optional):** `Reserve` (unit-agnostic pessimistic bucket or single-call reservation), `Settle` (`final: false` checkpoint or `final: true` close), and `EmitUsage` with replay-safe acknowledgements.

### Five-minute local quickstart

Provide two zero-infrastructure laptop commands (using `*.localhost`, explicitly flagged local-dev-only so production TLS, PSL, and mTLS checks are never silently relaxed):

- `mesh dev ingress`: boots a loopback gateway, local issuer, sample app, and local meter; proves allow, `404` deny, active SSE revocation, and `mesh explain`.
- `mesh dev coordination`: boots two agents in separate zones; proves attested discovery, one-way `ask` + `reply`, denied reverse `notify`, and `mesh_inbox` + `ack`.

### Auditability and diagnostics

- **Durable decision audit stream:** Emit immutable records (`timestamp`, `tenant_id`, `principal`, `policy_version`, `target_incarnation`, `capability`, `outcome`, `trace_id`) to an external sink with defined retention and a bounded local spool (never logging credentials, tokens, or payloads). Fail closed on audit outage **only** for a named administrative list (`policy_reload`, `mesh explain`, admin writes), never halting live data-plane traffic.
- **Diagnostics:** `mesh explain --tenant <id> <principal> <target_or_route>` (scoped to tenant admins and audited) plus per-gateway route and policy version views.

## 7. Opt-in future extensions

- **ACP User Threads:** 1:1 IDE/chat thread bound to a sandbox via `ProvisionerService`.
- **Multiplayer Browser Rooms:** Control-plane terminated SSE/WebSocket rooms decoupling viewers from sleeping sandboxes.
- **Specialist Agents behind MCP (`ServicePool`):** Pooled `{"service", name}` dispatch with least-loaded selection, sticky `conversation_id`, MCP progress/cancellation, and attenuated sub-budget reservations.

## 8. Benchmarks runnable on a 3-node cluster

Run each wedge against its simplest credible incumbent (**Wedge 1:** static Envoy wildcard + `ext_authz`; **Wedge 2:** NATS with `allow_responses`; **Spend:** direct Postgres reservation), publishing hardware, configs, and p50/p95/p99:

| Benchmark | 3-node cluster workload | Pass bar |
| --- | --- | --- |
| **Model-visible latency** | Real Claude Code and Codex clients (idle and mid-turn) | Publish wall time until the **model acts** on peer input and % unseen per client |
| **Ingress bake-off** | 100, 1k, and 3k routes; 10 to 50 changes/s; 2k active HTTP/gRPC/WS streams across 3 control nodes and 2 to 3 gateways | Publish-to-all-gateways ACK p99 < 2 s; warm p99 delta < 5 ms vs static Envoy; zero stream resets |
| **Chaos + revocation** | 60 s partition + `kill -9` 1 of 3 nodes + group revocation + 20 recycled sandbox names/IPs | **Zero** cross-tenant or stale-incarnation deliveries; active streams revoked `<= 30 s` from receipt; zero route wipes on rejoin |
| **Budget race & replay** | 100 parallel calls with **one `jti` across 3 broker pods**, nested sub-budgets, simulated ledger outage, 10k mock-provider calls | Zero wrong-payer or double-spent `jti` charges; `$0` overspend on outage (unless pre-reserved); 100% reconciliation match |
| **Wake storm & overload** | 50 concurrent mixed GET/POST/gRPC/WS hits to a parked sandbox; 1 abusive actor flooding 1,100 streams beside 10 healthy rooms | 1 provision per incarnation; zero duplicate non-idempotent executions; healthy p99 < 150 ms; flat memory |
| **24-hour soak & upgrade** | 24 h run at peak cluster load with rolling mixed-version restarts | Zero memory, process, or route leaks; no manual repair |
