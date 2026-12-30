# ate-mesh architecture

Portable Elixir/OTP control plane, out-of-process Go gRPC adapters, and optional Envoy ingress data plane. Core identity, policy, session ownership, and audit run independently of optional wedges (agent coordination, sandbox ingress) and extensions (metering, Rust Envoy module, service pools, rate leases, ACP/Room frontends). All runtime code, proto schemas, Helm charts, and TLA+ specs have zero cluster-specific coupling so they can extract standalone to `jomcgi-org/ate-mesh`.

```mermaid
flowchart LR
  Agent["Coding Agents (untrusted)"] -- "Wedge: POST /mcp" --> Core["Core: Control Plane (OTP :4000)"]
  Caller["Browsers / Callers (untrusted)"] -- "Wedge: HTTP / WS / gRPC" --> Envoy["Envoy 1.40.2 (optional sidecar)"]
  subgraph Control ["trusted: holds signing keys & SPIFFE mTLS cert"]
    Core -- "gRPC mesh.v1" --> Runtime["Runtime / Provisioner Adapters (Go)"]
    Envoy -- "ext_authz (fail-closed)" --> Core
    Envoy -- "single-use grant" --> Proxy["Mesh.StreamProxy"]
    Core <-. "extension: lease, keys, routes, policy, cuts (Unix socket)" .-> Module["libmesh_envoy.so (replaces StreamProxy)"]
    Core -. "extension: Reserve / Settle" .-> Meter["Meter Adapter (Go)"]
    Meter -. "SQL tx" .-> PG[("PostgreSQL (optional)")]
  end
```

| Layer | Component | Role | Code | Pin | Untrusted input | Credentials held |
| --- | --- | --- | --- | --- | --- | --- |
| Core + Wedges | `control` | Elixir/OTP core (`Policy`, `Session`, `Audit`, `Cluster`) plus opt-in wedge and extension supervisors (`OptInSup`) | `projects/session-mesh/control` | Elixir 1.18.4 / OTP 27.3.4.16 | HTTP `/mcp`, `/.mesh/*`, sandbox proxy traffic | Ed25519 signing keys, AEAD reply key, SPIFFE dist TLS, optional upstream client certificate |
| Core | `proto` | Versioned `mesh.v1` gRPC contracts (`Runtime`, `Provisioner`, `Meter`) | `projects/session-mesh/proto` | protoc 35.1 | None (schema only) | None |
| Core + Ext | `adapters` | Out-of-process Go gRPC servers (`substrate`, `kubernetes`, `meter`) | `projects/session-mesh/adapters` | Go 1.27.5 / gRPC 1.86.0 | Caller credentials forwarded for verification | Runtime/K8s API token (env), Postgres DSN (optional) |
| Extension | `envoy-module` | Opt-in Rust Envoy dynamic module (`wedges.ingress.envoySidecar.dynamicModule`: off in chart defaults, enabled in homelab `deploy/application.yaml`) replacing `Mesh.StreamProxy` and handling warm requests inside Envoy | [`projects/session-mesh/envoy-module`](envoy-module/README.md) | Envoy 1.40.2 | Sandbox proxy traffic, session cookies, and bearer tokens | Grant, pseudonym, and caller-HMAC keys in memory; Envoy reads optional upstream client certificate |
| Packaging | `image` | Wolfi/apko OTP release image, Go adapter image manifests, and Envoy bundled with `libmesh_envoy.so` (`image/envoy`) | `projects/session-mesh/image` | `erlang-27=27.3.4.16-r0` | None (build image) | None |
| Packaging | `chart` | Helm chart for single-replica or regional StatefulSet deployments | `projects/session-mesh/chart` | [Chart version](chart/Chart.yaml) | None (manifests) | Optional generated cookie; references to TLS, signing, and adapter Secrets |
| Tooling | `benchmarks` | Model-visible latency driver, 2,000-stream Envoy load harnesses, and 3-node cluster benchmark/soak runner | [`projects/session-mesh/benchmarks`](benchmarks/README.md) | Envoy 1.40.2 / [Benchmark chart](deploy/bench/chart/Chart.yaml) | Fixture HTTP, WebSocket, and gRPC traffic | Fixture TLS key on the mock server only |
| Tooling | `observability` | Prometheus alert rules and Grafana dashboard for the control plane | `projects/session-mesh/observability` | promtool 3.15.1 / Grafana schema 39 | Metrics from `/metrics` | None |
| Tooling | `specs` | Formal TLA+ specs (`session_lifecycle`, `spend_conservation`, `stream_cut`) | `projects/session-mesh/specs` | TLC | None (models) | None |
| Tooling | `examples` | Local Docker Compose stack and declarative YAML configs (`coordination.yaml`, `ingress.yaml`) | `projects/session-mesh/examples` | Envoy 1.40.2 | Local dev fixtures only | Dev-only fixture tokens |
| Homelab | `homelab` | `ate-bridge` maps Substrate actors to mesh principals; `broker-meter` connects spend reservations and settlements to `factory-broker` | `projects/session-mesh/homelab` | `mesh.v1` | Actor credentials and charge tokens | Substrate and broker credentials at activation |
| Homelab | `deploy` | Homelab zone policy and ArgoCD Applications (Stages 1–3 live: 3-replica MCP + `ate-bridge` mTLS, `factory-broker` metering via `broker-meter`, Postgres durable route and mailbox stores, word IDs and `coder` aliases, and `*.jomcgi.app` Envoy ingress over `atenet-router` mTLS) | `projects/session-mesh/deploy` | [Deployment pin](deploy/application.yaml) | None (GitOps overlay) | SPIFFE dist TLS, bridge mTLS, reply/charge keys, dist cookie, route/mailbox DB DSNs, Authentik OIDC secret, router podCertificate |

## Core control plane (always started)

`Mesh.Supervisor` (`control/lib/mesh/supervisor.ex`) boots the shared foundation under `rest_for_one` so the policy ETS table survives downstream reloads, and `Mesh.AuditSup` and `Mesh.OptInSup` restart downstream of `Mesh.SessionSup` (`MESH-12`). Most optional workers live inside `Mesh.OptInSup`, where each enabled feature gets its own isolated child supervisor and disabled features start zero processes; the three exceptions started directly by `Mesh.Supervisor` are `Mesh.WakeTasks` and `Mesh.Runtime.Wakes` (when `wedges.coordination` is enabled) and the `Mesh.StreamProxy` listener (when `wedges.ingress` is enabled without `envoy_module`).

- **Policy, keys, and audit (`live`):** `Mesh.PolicyStore` and `Mesh.Policy` evaluate default-deny directed tenant graphs. `Mesh.Keys` holds reply, session JWT, and charge signing key rings. `Mesh.AuditSup` enforces fail-closed audit writes for configured actions (`MESH-12`).
- **Regional peering (`live`):** Single replicas run without Erlang distribution by default. Multi-replica regional peers use mutual TLS and verify the SPIFFE URI SAN against `data_region` (`MESH-1`, `MESH-11`).
- **Runtime adapter pooling (`live`):** `Mesh.Adapter.GRPC.Pool` maintains eight HTTP/2 channels to `RuntimeService` and recycles each after at most 15 minutes so rotated TLS files take effect. `Mesh.Adapter.GRPC.Unary` writes each request in one frame and wakes the caller once under one absolute deadline, dropping work past deadline or from dead callers.
- **Control HTTP listener (`live`):** `Bandit` on port `4000` serves `/healthz`, `/readyz`, `/metrics`, and `/explain`, plus enabled wedge/extension endpoints.

## Wedge: Agent coordination (`wedges.coordination`)

Runs completely standalone with `wedges.ingress.enabled=false`: no Envoy sidecar, no `RouteSync`, no OIDC, and no PostgreSQL required.

- **Remote MCP and sessions (`live`):** `Mesh.MCP` serves stateless JSON-RPC on `POST /mcp` (`attach`, `park`, `detach`, `peers`, `set_topics`, `notify`, `ask`, `reply`, `mesh_inbox`, `ack`, `expose`, `unexpose`). `Mesh.Session` enforces epoch-ordered ownership handoff across replicas and binds `Mesh.ReplyToken` (`MESH-9`) to both durable actor UIDs so lower-trust workers answer an `ask` without seeing the sender's identity.
- **Wakeable agents (`live`):** When `wedges.coordination` is enabled, `Mesh.Supervisor` adds `Mesh.WakeTasks` (bounded by `limits.wake_bulkhead_max`) and `Mesh.Runtime.Wakes` to wake parked actors on incoming messages.
- **Optional durable mailboxes (`live` in homelab; chart default `memory`):** Setting `adapters.mailboxStore.backend=postgres` persists session inboxes and pending asks across replica restarts and starts `Mesh.ParkedLoader` under `Mesh.OptInSup` to reload wakeable actors.

## Wedge: Scoped sandbox ingress (`wedges.ingress`)

Runs independently of `wedges.coordination`. `Mesh.Ingress.EnvoyBootstrap` renders static Envoy routes with fail-closed `ext_authz` (`live`), and `Mesh.OptInSup` starts `Mesh.RouteSync` before ingress workers (`Login`, `WakeGate`, `UpstreamPool`, `StreamProxy`, and optional `Launcher`, `CallerCache`, and `EnvoyControl`).

```mermaid
sequenceDiagram
  participant Proxy as StreamProxy / libmesh_envoy
  participant Table as Stream Registry + Lease Epoch
  participant Control as RouteSync / EnvoyControl
  Proxy->>Table: Read lease epoch and register stream
  Control->>Table: Publish tombstone or policy change
  Proxy->>Table: Re-read epoch, grant, tombstones, and policy
  Control->>Table: Scan registry and cut matching streams
```

- **Auth before lookup (`MESH-7`, live):** `Mesh.Ingress.ExtAuthz` calls `ResolveEndpoint` only after `VerifyCaller` and policy evaluation succeed, so unauthenticated callers cannot trigger lookups or infer route existence from timing.
- **Race-free stream cuts (`MESH-4..8`, live):** `Mesh.StreamProxy` owns one process per stream and upstream socket, so killing the process closes both. Admission registers the stream in ETS before re-checking the lease epoch, single-use grant, tombstones, and policy; revocation writes first and scans second, guaranteeing at least one side sees the other. Lease expiry or restart allocates a fresh epoch reference so stale grants cannot redeem against a successor table.
- **Upstream connection pooling (`live`):** `Mesh.UpstreamPool` pools idle cleartext HTTP/1.1 connections for `GET`/`HEAD`, keyed by verified caller, target activation, and address. Routes without an activation never pool. Ownership changes are recorded before handoff, and retries happen only when a reused socket closes before any response bytes arrive.
- **Opt-in ingress caching (chart default off; configured on in homelab `deploy/application.yaml`):** `caller_cache_ttl_ms` and `endpoint_stale_while_revalidate_ms` (chart defaults `0`; homelab sets `5000` and `23000`) store HMAC-hashed verified callers and refresh endpoints strictly below `revocation_bound_ms`, still checking `RouteSync.revoked?` and policy on every request and failing closed on refresh errors. Replicas share refresh ages with peers only for the same live grant, after the peer's own first check, without re-broadcasting.
- **Route naming, durability, and failover (`live`):** `Mesh.Ingress.Hostname` accepts hex IDs unless `route_id_format=words` or `named_routes` is enabled. Multi-replica deployments require `postgres` `routeStore` so table locks serialize alias bindings and rebinds (bumping rebind generation, epoch, and revocation version atomically). `Mesh.Ingress.Login` embeds alias owner and generation in the OIDC handoff code and `__Host-` cookie, verified on every request. Under `postgres`, `Mesh.RouteSync.recover_routes/3` adopts orphaned grants from peers absent longer than `lease_ttl_ms` under the next epoch without breaking browser sessions; `Mesh.RouteSync` also supports incremental peer sync.
- **Launcher and bare root (`live`):** `Mesh.Ingress.Launcher` picks alias, then word ID, then hex ID without overwriting another actor's alias. `GET`/`HEAD /` on the bare sandbox domain redirects statelessly to the launcher without setting cookies.

## Opt-in extensions (`Mesh.OptInSup`)

Each extension below is off by default in `chart/values.yaml` and starts no workers unless enabled.

- **Rust Envoy dynamic module (`envoySidecar.dynamicModule`; configured on in homelab `deploy/application.yaml`):** `Mesh.Ingress.EnvoyControl` replaces `Mesh.StreamProxy` and Envoy terminates streams directly, receiving HMAC-signed grants, leases, and cut commands over a Unix socket. With `fast_path` (default when enabled), control syncs routes, policy, tombstones, public session JWKS, and verified bearer HMACs so warm decisions match `ExtAuthz` across [107 shared conformance fixtures](control/test/support/fast_path_conformance.json). Policy reloads cut only newly denied streams (or all streams without `fast_path`). Warm requests use one shared Envoy token bucket instead of per-IP limits; oversized facts fall back to `ext_authz`. Lease expiry or socket drop cuts all streams; `/readyz` returns `503` without a lease while `/healthz` stays independent. See [envoy-module/README.md](envoy-module/README.md).
- **Programmatic app routes (`wedges.ingress.appRoutes`; configured on in homelab for `bosun_bridge` managing `bosun_app`):** `Mesh.Ingress.AppRoutes` (`POST`/`DELETE /routes/apps` on the internal control Service) lets caller zones in `managed_zones` (`human_operator` disallowed) provision actors with a word route and mandatory `allow_groups`. Updating `allow_groups` bumps the epoch and cuts open streams. `Mesh.RouteSync` hides un-audienced hex routes for managed zones across peers and storage, blocks aliases in managed zones, and requires audit writes (`MESH-12`).
- **Spend metering (`extensions.meter`, live in homelab):** Replay-safe `Reserve` and `Settle` (`MESH-10`) backed by per-broker disk journals (`Outbox` + `Broker`). Overages above an estimate submit a second `Reserve` with `incurred: true` so `broker-meter` records completed work without checking admission-only slot or turn limits. External services (such as `factory-broker`) admit and settle over `/.mesh/meter/*`; settlements landing on any peer forward to the admitting replica.
- **Specialist pools and rate leases (`extensions.servicePool`, `extensions.rateLease`; staged off):** `ServicePool` adds the `service_call` MCP tool for routing asks to specialist worker pools; `RateLease` enforces renewable cluster-wide request and wake rate ceilings in `Mesh.Ingress.WakeGate` separately from finite spend.
- **Application frontends (`extensions.acp`, `extensions.room`; staged off):** The [frontend layer](control/lib/mesh_frontends/) shares the Mix release (`Mesh.Frontend.ACP` for user threads and queued prompts; `Mesh.Frontend.Room` for rooms and viewer membership). Both subscribe to `RouteSync` revocations even when ingress is off, keep state in node-local ETS (discarded on restart with no cross-replica sync), and require `allowNonHaMultiReplica` above one replica.

**Why.** Keeping core identity, policy, and sessions decoupled from `OptInSup` lets coordination-only deployments run without Envoy or a database. Separating renewable rate leases from finite spend and terminating streams in a lease-checked proxy keeps multi-hop billing conservative and revocation bounded without runtime abort RPCs ([RFC 1](../../docs/rfc-001-live-session-mesh.md), [RFC 1.1](../../docs/rfc-001.1-elixir-envoy-implementation.md)).

## Homelab deployment overlay (`deploy/` and `homelab/`)

The home cluster runs three MCP replicas serving `factory-r-homelab`, `factory-r-homelab-review`, `factory-r-homelab-planner`, and Bosun/Discord. `factory-intsec` has one-way `discover`, `ask`, and `notify` access through alias `security-audit`. Browser login uses Authentik OIDC with PKCE behind `edge-proxy`, and sandbox previews route over `atenet-router` mTLS.

## Direction

Decided work not yet shipped.

| Direction | Tracks | State |
| --- | --- | --- |
| Remove duplicate in-repo `session-mesh` source directories after verifying live `oci://ghcr.io/jomcgi-org/charts/ate-mesh:0.1.0` rollout | [RFC 1](../../docs/rfc-001-live-session-mesh.md) | `designed` |

## Decision history

| Decision | Date | Record |
| --- | --- | --- |
| Split RFC 1 (protocol/invariants) and RFC 1.1 (Elixir/Envoy) with fail-closed `ext_authz` default | 2026-12-23 | [RFC 1](../../docs/rfc-001-live-session-mesh.md), [RFC 1.1](../../docs/rfc-001.1-elixir-envoy-implementation.md) |
| Stage 3 ingress on `mesh-auth.jomcgi.dev` and `*.jomcgi.dev` with scoped `PLAT-2`/`PLAT-3` delegation to `session-mesh` Envoy `ext_authz` | 2026-12-24 | [INVARIANTS.yaml](../home-cluster/platform/INVARIANTS.yaml) |
| Enable live `factory-broker` spend metering through `broker-meter` and operator-only `human_operator` to `coder` `route` previews on `*.jomcgi.dev` over `atenet-router` mTLS | 2026-12-25 | [REVIEW.md](REVIEW.md) |
| Move sandbox ingress to separate registrable domain `*.jomcgi.app` (keeping `mesh-auth.jomcgi.dev`), enable Postgres `routeStore` (`session_mesh_routes`), `words` route IDs, and `coder` named aliases | 2026-12-27 | [REVIEW.md](REVIEW.md) |
| Keep session mailboxes in Postgres (`session_mesh_mailboxes`), and let coders discover, ask, and notify each other | 2026-12-28 | [RFC 2](../../docs/rfc-002-wakeable-agents.md), [HOME-2781](https://factory-plan.jomcgi.dev/factory/issue/HOME-2781#comment-39264) |
| Add the opt-in Envoy dynamic module in Rust, off by default (`wedges.ingress.envoySidecar.dynamicModule`) | 2026-12-29 | [HOME-2804](https://factory-plan.jomcgi.dev/factory/issue/HOME-2804#comment-40583) |
| Let a service start apps for members of a Discord server through opt-in app routes, off by default (`wedges.ingress.appRoutes`) | 2026-12-29 | [HOME-2798](https://factory-plan.jomcgi.dev/factory/issue/HOME-2798) |
| Extract portable runtime, adapters, Envoy module, and Helm chart to public `jomcgi-org/ate-mesh` (`v0.1.0`) and switch homelab `deploy/application.yaml` to `oci://ghcr.io/jomcgi-org/charts/ate-mesh` | 2026-12-30 | [jomcgi-org/ate-mesh v0.1.0](https://github.com/jomcgi-org/ate-mesh/releases/tag/v0.1.0) |
