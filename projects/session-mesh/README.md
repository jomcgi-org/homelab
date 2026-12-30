# ate-mesh

Access control, agent coordination, and spend enforcement for live AI agent sandboxes.
`ate-mesh` is an Elixir/OTP control plane with Go gRPC adapters (`mesh.v1`) and an optional Envoy sidecar. You turn on only the pieces your stack needs: run it purely for coding-agent messaging over Remote MCP, purely for browser-accessible sandbox web apps, or together with spend metering.

```mermaid
flowchart LR
  subgraph Core ["Core (always on)"]
    Control["Control Plane (OTP :4000): Policy, Sessions, Audit"] -- "VerifyCaller / Resolve" --> Runtime["Runtime Adapter (gRPC)"]
  end
  Agent["Coding Agents"] -- "Wedge: Remote MCP (/mcp)" --> Control
  Browser["Browsers / Edge"] -- "Wedge: Envoy (:8080)" --> Envoy["Envoy + StreamProxy / libmesh_envoy"]
  Envoy -- "ext_authz / lease / cuts" --> Control
  Envoy -- "scoped routes + charge handle" --> Sandbox["Isolated Sandboxes"]
  Broker["LLM Broker / Relay"] -- "Extension: admit / settle" --> Control
  Control -- "Extension: Reserve / Settle" --> Meter["Meter Adapter"]
  Meter -- "SQL tx" --> Ledger[("Spend Ledger")]
```

## Architecture at a glance: core, wedges, and extensions

Every disabled wedge or extension starts zero OTP workers and adds no runtime path (`Mesh.OptInSup`).

| Layer | Component | What it enables | Required dependencies |
| --- | --- | --- | --- |
| **Core** | Control plane (`control`) | Verified identity, default-deny directed zone policy, session ownership, SPIFFE regional peering, fail-closed audit (`MESH-12`), `/explain` | `RuntimeService` gRPC adapter (Agent Substrate or Kubernetes included) |
| **Wedge** | **Agent coordination** (`wedges.coordination`) | Remote MCP (`POST /mcp`), attested peer discovery, one-way `ask`/`reply`, wake-on-message | Core only (no Envoy, no OIDC, no Postgres required) |
| **Wedge** | **Scoped sandbox ingress** (`wedges.ingress`) | Per-sandbox HTTPS/WS/gRPC origins, OIDC login, wake-on-click, bounded stream cuts, header/cookie scrubbing | Core + Envoy sidecar (optional `ProvisionerService`) |
| **Extension** | **Spend metering** (`extensions.meter`) | Replay-safe `Reserve`/`Settle` caps, HTTP `admit`/`settle`, stream `x-mesh-charge-handle`, `charge_token` JWTs | `MeterService` adapter + per-broker outbox PVC |
| **Extension** | **Rust Envoy module** (`envoySidecar.dynamicModule`) | In-process warm auth decisions and stream cuts inside Envoy (`libmesh_envoy.so`) | Ingress wedge |
| **Extension** | **Durable stores** (`mailboxStore`, `routeStore`) | PostgreSQL persistence for session inboxes/asks, readable word routes, and named aliases across replicas | PostgreSQL (or single-replica PVC for `routeStore`) |
| **Extension** | **Specialist pools** (`extensions.servicePool`) | Pooled specialist `service_call` MCP tool behind tenant policy | Coordination wedge |
| **Extension** | **Ingress add-ons** (`appRoutes`, `namedRoutes`, `rateLease`) | Programmatic service-launched apps (`POST /routes/apps`), admin-bound aliases, and cluster-wide ingress wake/request rate quotas | Ingress wedge (durable `routeStore` for aliases/app routes) |
| **Extension** | **Frontends** (`extensions.acp`, `extensions.room`) | Single-replica ACP user threads and multiplayer room fan-out (local ETS state) | Single replica |

### Common deployment profiles

- **Coding agents only (no web apps):** Enable `wedges.coordination`, leave `wedges.ingress` off, start from [examples/coordination.yaml](examples/coordination.yaml). No Envoy sidecar, OIDC provider, or database is required. Add `adapters.mailboxStore.backend=postgres` if inboxes must survive restarts, and `extensions.meter` if you want budget caps.
- **Sandbox web previews & apps only:** Enable `wedges.ingress` with the Envoy sidecar, leave `wedges.coordination` off. Add `routeStore: postgres` for readable word URLs and named aliases, and `dynamicModule` for sub-millisecond warm requests.
- **Full stack:** Run both wedges on the same control plane, sharing one tenant policy graph, identity layer, and spend ledger.

## Capabilities

### Directed agent coordination (`wedges.coordination`)

Connect running coding agents across trust tiers over stateless Remote MCP (`POST /mcp`).

- **Default-deny directed policy:** Policies are one-way graphs per tenant (`from_zone`, `to_zone`, `capabilities`). Allowing `reviewer` to talk to `coder` grants `coder` zero visibility or access in reverse.
- **Attested and advisory topics:** Agents discover peers by runtime-attested topics (such as `role: reviewer` or `service: analyst`) derived from verified credentials, alongside self-declared advisory topics (such as repo or path).
- **Hidden-sender `ask` and `reply`:** A higher-trust agent can ask a lower-trust worker a question and receive one answer via a single-use, recipient-bound reply token. The worker cannot discover the sender, see its identity, or initiate follow-up traffic.
- **Wakeable parked sessions:** Agents can `park` when idle and wake automatically on incoming messages; optional PostgreSQL `mailboxStore` persists inboxes and pending asks across replica restarts.

### Scoped sandbox ingress (`wedges.ingress`)

Expose a sandbox web preview, dev server, terminal, or API without opening a VPN or putting untrusted workloads on a shared origin.

- **Per-sandbox origin isolation:** Each route binds to its own single-label hostname (`<shard>-<id>.<sandbox-domain>`, readable words like `a-brave-otter.<sandbox-domain>`, or an admin-controlled alias). Host-locked `__Host-` session cookies prevent code inside one sandbox from reading cookies belonging to sibling sandboxes or the control plane.
- **Auth before wake:** Idle sandboxes stay parked until an authorized user opens the link. Clicking a URL runs OIDC with PKCE, displays the `WakeGate` wake page, and wakes the sandbox on demand. Cross-site links and background fetches cannot trigger wakes. Separately, `interstitialEnabled` (on by default in the chart) shows an untrusted-content consent page even for already-awake sandboxes.
- **Bounded stream revocation:** Revoking access or changing policy terminates open WebSocket, SSE, and gRPC streams within `cluster.revocationBoundMs` (default `30s`) without suspending or killing the sandbox. With the optional Rust Envoy module (`delayed_close_timeout: 0.1s`), measured cut medians are `100.4`–`101.2 ms` on HTTP/1.1 (`116.5 ms` worst case) and `0.3`–`0.6 ms` on gRPC (`7.5 ms` worst case).
- **Credential scrubbing:** The gateway strips mesh auth headers, mesh cookies, and forwarding headers before traffic reaches the sandbox. On responses, it drops any upstream `Set-Cookie` header carrying a `Domain` attribute or a reserved mesh name; host-only application cookies and app `Authorization` headers pass through intact.
- **Programmatic app routes:** Trusted services (such as a chat bot) can launch sandboxes in managed zones and assign explicit group audiences through `POST /routes/apps`.

### Replay-safe spend attribution (`extensions.meter`)

Attribute LLM token spend, turns, and wakes across multi-hop agent sessions without trusting sandbox self-reporting.

- **Independent emitters:** The control plane records wakes and turns, the LLM broker records tokens, and the runtime host records compute. Sandboxes never report their own usage.
- **Replay-safe `Reserve` / `Settle`:** Brokers reserve budget against hierarchical subject paths before dialing an upstream provider, with a disk-backed pre-dispatch journal. Parallel calls sharing a charge token cannot double-spend. When the ledger is unreachable, `outageFallbackUnits` defaults to `0`, refusing new admissions until the ledger recovers.
- **Stream-bound charge handles:** When a sandbox triggers an LLM call on behalf of a browser user through a relay service, Envoy attaches an `x-mesh-charge-handle` bound to the live stream. The control plane derives the paying user and actor directly from the open stream so neither the app nor the relay can spoof attribution.

## Performance and verification

Measured on a 3-node Kubernetes cluster (Intel i5-12500T, Cilium, 2,000 concurrent SSE/WebSocket/gRPC streams under 50 route changes/s, 2026-12-29) and loopback Envoy benchmarks (2026-12-28/29).

| Property | Measured result | Source |
| --- | --- | --- |
| 3-node scale (3,000 routes, 2,000 live streams) | `0` stream resets; `+0.22 ms` warm GET p99 overhead over static Envoy | [`bench-2026-12-29`](benchmarks/results/bench-2026-12-29T114454.142820839Z-ca4bd7392371445328edfe7317e7771fbc725ec7.raw.json) |
| Route publish to all 3 Envoys (at 3,000 routes) | `13.8 ms` p50 / `36.1 ms` p99 | [`bench-2026-12-29`](benchmarks/results/bench-2026-12-29T114454.142820839Z-ca4bd7392371445328edfe7317e7771fbc725ec7.raw.json) |
| Rust Envoy module warm GET overhead (loopback) | `-0.02` to `+0.05 ms` p50 vs static Envoy (0 control-plane calls) | [`envoy-module/README.md`](envoy-module/README.md#results) |
| Active stream cut latency (`delayed_close_timeout: 0.1s`) | `100.4`–`101.2 ms` p50 HTTP/1.1; `0.3`–`0.6 ms` p50 gRPC | [`envoy-module/README.md`](envoy-module/README.md#results) |
| Formal verification | 3 TLC TLA+ models (`session_lifecycle`, `spend_conservation`, `stream_cut`) + Rust `loom` concurrency checks | [`specs/`](specs/stream_cut/README.md) |

## Quickstart

Run the full local stack (control plane, Envoy 1.40.2, mock runtime adapter, and PostgreSQL meter adapter) from `projects/session-mesh/`. Ports `4000` and `8080` must be free. For coordination-only config without Envoy, see [examples/coordination.yaml](examples/coordination.yaml).

```bash
# 1. Generate local dev secrets (save if reusing the Postgres volume later)
export MESH_DEV_PG_PASS="$(openssl rand -hex 32)"
dev_meter_auth="$(openssl rand -hex 32)"
export MESH_DEV_METER_TOKEN="$dev_meter_auth"

# 2. Build and start the local stack
docker compose -f examples/docker-compose.yml up --build -d --wait

# 3. Verify health
curl -fsS http://127.0.0.1:4000/healthz

# 4. Run the built-in coordination and ingress verification suites
docker compose -f examples/docker-compose.yml exec session-mesh ./mesh dev coordination
docker compose -f examples/docker-compose.yml exec session-mesh ./mesh dev ingress

# 5. Hit a sandbox route through Envoy
curl -fsS -H 'x-mesh-authorization: Bearer dev-coder' \
  http://dev-00000000000000000000000000000001.apps.localhost:8080/
```

`mesh dev coordination` exercises attested discovery, one-way `ask`/`reply`, reverse-edge denial, and inbox `ack`. `mesh dev ingress` verifies allowed routing, `404` hidden denies, live stream revocation, and `mesh explain`.

> **Note:** Fixture credentials (`dev-coder`, `dev-reviewer`) are strictly for loopback development. If your resolver does not handle wildcard `*.localhost`, pass `--resolve dev-00000000000000000000000000000001.apps.localhost:8080:127.0.0.1` to `curl`. For upgrading an older Compose PostgreSQL volume to SCRAM, see [docs/deploy.md](docs/deploy.md#migrate-an-existing-compose-volume).

## Documentation

| Document | Covers |
| --- | --- |
| [ARCHITECTURE.md](ARCHITECTURE.md) | Core vs wedges vs extensions boundary, OTP supervision tree, trust boundaries, component inventory, and decision history |
| [docs/deploy.md](docs/deploy.md) | Inputs, builds, Helm deployment, regional SPIFFE secrets, key rotation, gRPC adapters, `mesh explain`, and troubleshooting |
| [docs/ingress.md](docs/ingress.md) | Envoy sidecar setup, OIDC login, browser launcher, word/named routes, programmatic app routes, and upstream mTLS |
| [docs/metering.md](docs/metering.md) | HTTP `admit`/`settle` API, ingress `x-mesh-charge-handle` attribution, `charge_token` minting, and ledger persistence |
| [envoy-module/README.md](envoy-module/README.md) | Opt-in Rust Envoy dynamic module (`libmesh_envoy.so`), control socket protocol, grants, limits, and loopback benchmarks |
| [benchmarks/README.md](benchmarks/README.md) | Model-visible latency driver, Compose SSE load test, 3-node benchmark, and 24-hour rolling-upgrade soak |
| [TLA+ Specs](specs/stream_cut/README.md) | Formal models for [stream cuts](specs/stream_cut/README.md), [session handoff](specs/session_lifecycle/README.md), and [spend conservation](specs/spend_conservation/README.md) |
| [RFC 1](../../docs/rfc-001-live-session-mesh.md) & [RFC 1.1](../../docs/rfc-001.1-elixir-envoy-implementation.md) | Protocol invariants (`MESH-1` through `MESH-12`), wire contracts, and Elixir/Envoy design rationale |
