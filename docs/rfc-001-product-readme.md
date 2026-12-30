# Live Session Mesh (`ate-mesh`): Product Overview

The live product documentation, quickstart, and operational guides live in [`jomcgi-org/ate-mesh`](https://github.com/jomcgi-org/ate-mesh). The homelab deployment is in [`projects/session-mesh`](../projects/session-mesh/README.md).

This summary maps [RFC 1: Live Session Mesh](rfc-001-live-session-mesh.md) and [RFC 1.1: Elixir/OTP and Envoy Implementation](rfc-001.1-elixir-envoy-implementation.md) to the standalone product surface.

## System fit

`ate-mesh` sits between existing compute isolation (Agent Substrate, Docker, Kubernetes), workflow engines (Temporal, CI), and LLM brokers to handle three gaps:

| Existing layer | What it owns | What `ate-mesh` adds |
| --- | --- | --- |
| **Sandbox runtime** (Agent Substrate, Docker, K8s) | Compute isolation, snapshots, outbound secret injection | Per-sandbox origin isolation, auth-before-wake, bounded stream cuts, and cross-runtime peer messaging |
| **Wildcard reverse proxy** (Envoy, Nginx, Caddy) | TLS termination and static routing | Host-locked browser cookies, wake-on-click without CSRF wakes, active stream revocation, and charge handles |
| **Message bus** (NATS, Redis) | Fast pub-sub among trusted services | Verified identity, attested topics, default-deny directed policy, hidden-sender `ask`/`reply`, and Remote MCP |
| **Workflow engine** (Temporal, CI) | Durable retries, schedules, merge queues | Sub-second live session coordination and browser-to-sandbox streaming |

## Non-goals

- **Sandbox virtualization:** Delegated to your container or microVM runtime.
- **Durable multi-day workflows:** Delegated to Temporal or CI pipelines.
- **Identity provider or billing ledger:** Integrates with your existing OIDC IdP and external ledger over `mesh.v1` gRPC.
- **Regulated healthcare (HIPAA/PHI):** Out of scope for v1.

## Where to read next

| Document | Audience | Covers |
| --- | --- | --- |
| [`ate-mesh` README](https://github.com/jomcgi-org/ate-mesh/blob/main/README.md) | Operator and platform engineers | Capabilities, measured performance, local quickstart, and full doc map |
| [`ate-mesh` ARCHITECTURE](https://github.com/jomcgi-org/ate-mesh/blob/main/ARCHITECTURE.md) | Systems engineers and maintainers | Component inventory, trust boundaries, and durability |
| [`projects/session-mesh/ARCHITECTURE.md`](../projects/session-mesh/ARCHITECTURE.md) | Homelab operators | Homelab deployment, bridges, and decision history |
| [RFC 1: Live Session Mesh](rfc-001-live-session-mesh.md) | Protocol designers | Security invariants (`MESH-1` to `MESH-12`), wire contracts, `Reserve`/`Settle` math, and benchmark gates |
| [RFC 1.1: Elixir/OTP and Envoy Implementation](rfc-001.1-elixir-envoy-implementation.md) | Implementing engineers | OTP supervision tree, declarative YAML layout, Envoy data plane, and homelab mapping |
