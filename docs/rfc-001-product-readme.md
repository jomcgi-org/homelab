# Live Session Mesh (`ate-mesh`): Product Overview

Product guide for [RFC 1: Live Session Mesh](rfc-001-live-session-mesh.md) and [RFC 1.1: Elixir/OTP and Envoy Implementation](rfc-001.1-elixir-envoy-implementation.md).

`ate-mesh` is the access, coordination, and spend-control layer for live AI agent sandboxes.
It sits between humans, running agents, sandbox runtimes, and LLM brokers.
It works with any sandbox runtime (Agent Substrate, Docker, Kubernetes) and any coding client (such as Claude Code or Codex) through out-of-process gRPC and Remote MCP.

## Why it exists

Teams running AI agents in isolated sandboxes already have compute isolation (containers, microVMs) and workflow engines (Temporal, CI pipelines).
Three day-two problems sit between those layers:

1. **Sharing live sandboxes is risky.** Exposing a sandbox web preview, API, or terminal on a wildcard domain leaks cookies across sandboxes, lets cross-site links wake sleeping containers, and leaves revoked users attached to open streams.
2. **Connecting live agents flattens trust.** Putting every agent on one pub-sub bus or shared network lets low-trust workers discover, spam, or query high-trust reviewers and security agents.
3. **Multi-agent billing breaks down.** When one user request hops through multiple agents and sleeping sandboxes, teams lose track of who spent which LLM tokens and compute seconds, and parallel tool calls blow past budgets.

`ate-mesh` solves these three problems with one verified identity and policy model.

```mermaid
flowchart LR
  U["Humans & Browsers"] -->|"HTTPS / WS (login + wake)"| M["ate-mesh Gateway & Control Plane"]
  A["Trusted Agents (Reviewer, Sec)"] -->|"Remote MCP (one-way ask)"| M
  M -->|"Scoped routes & 30s stream cut"| S["Isolated Agent Sandboxes"]
  M -->|"Signed charge tokens"| S
  S -->|"LLM calls + charge token"| B["LLM Broker"]
  B <-->|"Reserve / Settle caps"| L[("Spend Ledger")]
```

## What you can do with it

### 1. Give every agent sandbox a safe, wake-on-click URL

Give each sandbox a permanent single-label HTTPS or gRPC hostname (`<shard>-<route_id>.<sandbox-domain>`).
The `route_id` is random hex by default. An operator can choose readable words, such as `a-brave-otter.<sandbox-domain>`.
An operator can also allow named routes (`<alias>.<sandbox-domain>`). An alias stays with one actor until a tenant admin moves it. Both forms need a durable route store, and a shared one with two or more replicas.

- **Live previews and dashboards:** Share a web app, dev server, or agent UI with teammates or customers without opening a VPN or exposing the cluster.
- **Sleep until clicked:** Idle sandboxes stay parked to save compute. Clicking a link logs the user in, shows a wake splash, and starts the sandbox on demand. Cross-site links and background fetches cannot trigger a wake without an explicit click.
- **Browser isolation:** Each route gets its own origin and host-locked session cookie. Untrusted code running inside one sandbox cannot read cookies from sibling sandboxes or from your control plane.
- **Fast access revocation:** Remove a user from a group and `ate-mesh` cuts their open WebSocket, SSE, or gRPC streams within 30 seconds without suspending or killing the sandbox.
- **Zero leaked mesh credentials:** The gateway strips all mesh auth headers and cookies before forwarding traffic, while keeping the sandbox app's own cookies and `Authorization` headers intact.

### 2. Let live agents collaborate across trust boundaries

Connect live agents over Remote MCP so they find peers and exchange messages without sharing a flat network.

- **Verified peer discovery:** Agents query peers by attested topics (such as `role: reviewer` or `service: analyst`) that come from verified credentials, plus optional advisory topics (such as `repo: org/app` or `path: src/auth`).
- **One-way trust by default:** Allowing Zone A to talk to Zone B grants Zone B zero access to Zone A.
- **Safe question-and-answer (`ask` / `reply`):** A reviewer or internal security agent can ask a coder agent a question and receive one answer through a single-use, recipient-bound reply token. The coder cannot discover the reviewer, see its real identity, or start new conversations back.
- **Client-agnostic messaging:** Agents attach, read their inbox, acknowledge messages, and expose endpoints over standard Remote MCP through the runtime's egress proxy.

### 3. Track and cap spend across multi-agent hops

Attach a hierarchical attribution path to every session, such as `tenant / customer / deployment` or `org / repo / task / run`, using opaque IDs with zero PII in billing or audit logs.

- **Zero sandbox self-reporting:** The sandbox never reports its own usage. The mesh control plane records turns and wakes, the LLM broker records tokens, and the runtime host records CPU, memory, and wall time.
- **Hard budget enforcement:** Before dialing an LLM provider, the broker reserves funds through a replay-safe `Reserve` / `Settle` ledger contract. Parallel calls using the same token cannot double-spend, and ledger outages default to `$0` overspend.
- **Separate accounting dimensions:** Track `customer_credits`, `execution_budget` (including BYOK keys), and `provider_cash_exposure` independently under one contract.

## Adopt only what you need

`ate-mesh` splits into two independent wedges and four opt-in extensions. Turn on only the pieces your stack lacks; disabled features carry zero runtime overhead.

| Piece | What it adds | Works alongside |
| --- | --- | --- |
| **Wedge 1: Scoped Ingress & Attribution** | Per-sandbox URLs, browser login, wake-on-click, 30 s stream revocation, and multi-hop spend caps | Existing messaging (NATS, Redis) and workflows (Temporal) |
| **Wedge 2: Agent Coordination** | Verified peer discovery, directed zone policies, one-way `ask`/`reply`, and Remote MCP inbox | Existing ingress, queues, and billing systems |
| **Opt-in: ACP user threads** | Route user-facing Agent Client Protocol sessions through the same auth and policy layer | Either wedge |
| **Opt-in: Multiplayer browser rooms** | Fan out live agent views to multiple viewers while decoupling browsers from sleeping sandboxes | Wedge 1 |
| **Opt-in: Pooled specialist agents** | Expose a pool of specialist agents behind one MCP endpoint with policy and spend controls | Wedge 2 |
| **Opt-in: Spend metering** | Enforce `Reserve`/`Settle` budget buckets and emit raw turn, token, and compute usage | Either wedge |

Your team does not need to write Elixir to integrate with the reference implementation.
Plug in your sandbox runtime (`RuntimeService`), optional provisioner (`ProvisionerService`), or billing ledger (`MeterService`) over gRPC in Go, Python, or TypeScript.

## How it compares to tools you already have

| Existing tool | What it handles well | What `ate-mesh` adds |
| --- | --- | --- |
| **Sandbox runtime** (Agent Substrate, Docker, K8s) | Compute isolation, snapshots, outbound secret injection | Safe browser ingress, wake-on-click, 30 s stream cuts, and cross-runtime peer messaging |
| **Wildcard reverse proxy** (Envoy, Nginx, Caddy) | TLS termination and static routing | Per-sandbox origin isolation, auth-before-wake, active stream revocation, and charge tokens |
| **Message bus** (NATS, Redis) | Fast pub-sub between trusted services | Verified identity and attested topics, hidden-sender one-way `ask`, and Remote MCP tools |
| **Workflow engine** (Temporal, CI) | Durable multi-day retries, schedules, and merge queues | Live sub-second coordination between running sessions and browser-to-sandbox streaming |

## Non-goals

`ate-mesh` leaves adjacent jobs to dedicated systems:

- **No sandbox virtualization:** It relies on your runtime for compute isolation and outbound secret injection.
- **No multi-day workflow engine:** Use Temporal or CI for durable retries, scheduled sweeps, and merge queues.
- **No billing ledger or IdP:** It integrates with your existing identity provider and external spend ledger.
- **No HIPAA or PHI in v1:** Regulated healthcare workloads are out of scope for the first version.

## Try it locally in 5 minutes

RFC 1 defines two local quickstarts on `*.localhost` (strictly local-dev-only) plus a policy debugger:

- `mesh dev ingress`: Tests allowed browser access, `404` hidden denies, live SSE revocation, and `mesh explain`.
- `mesh dev coordination`: Tests attested peer discovery, one-way `ask`/`reply`, denied reverse `notify`, and `mesh_inbox`/`ack`.
- `mesh explain --tenant <id> <principal> <target_or_route>`: Shows why a caller can or cannot reach a peer or route.

## Where to read next

| Document | Audience | Covers |
| --- | --- | --- |
| **Product Overview** *(this file)* | Product, platform, and first-time readers | Use cases, standalone wedges, and system fit |
| [RFC 1: Live Session Mesh](rfc-001-live-session-mesh.md) | Protocol designers and implementing agents | Security invariants (`MESH-1` to `MESH-12`), wire contracts, `Reserve`/`Settle` math, config surface, and 3-node benchmarks |
| [RFC 1.1: Elixir/OTP and Envoy Implementation](rfc-001.1-elixir-envoy-implementation.md) | Systems engineers building or operating the mesh | OTP supervision tree, declarative YAML config, Envoy `ext_authz`/RDS data plane, homelab mapping, and 4 build slices |
