# session-mesh architecture

Portable Elixir/OTP control plane, Envoy ingress data plane, and out-of-process Go gRPC adapters for live agent coordination, scoped sandbox ingress, and replay-safe spend attribution. All services are designed for standalone extraction (`jomcgi-org/ate-mesh`) with zero cluster-specific coupling inside code or charts.

```mermaid
flowchart LR
  Caller["Caller / Browser (untrusted)"] -- "x-mesh-authorization / __Host- cookie" --> Envoy["Envoy 1.40.2 (ext_authz / experimental RDS)"]
  subgraph Control ["trusted: holds signing keys & SPIFFE mTLS cert"]
    Envoy -- "/.mesh/ext_authz (fail-closed)" --> Core["control (Elixir/OTP)"]
    Envoy -- "approved + single-use grant" --> Proxy["Mesh.StreamProxy"]
    Core -- "gRPC mesh.v1" --> Adapters["adapters (Go: substrate, kubernetes, meter)"]
    Adapters -- "SQL tx" --> PG["PostgreSQL ledger (optional)"]
  end
```

| Component | Role | Code | Pin | Untrusted input | Credentials held |
| --- | --- | --- | --- | --- | --- |
| `control` | Elixir/OTP coordination, policy, session, ingress, and broker control plane | `projects/session-mesh/control` | Elixir 1.18.4 / OTP 27.3.4.16 | HTTP `/mcp`, `/.mesh/*`, sandbox proxy traffic | Ed25519 signing keys, AEAD reply key, SPIFFE dist TLS, optional upstream client certificate |
| `proto` | Versioned `mesh.v1` gRPC contracts (`Runtime`, `Provisioner`, `Meter`) | `projects/session-mesh/proto` | protoc 35.1 | None (schema only) | None |
| `adapters` | Out-of-process Go gRPC servers (`substrate`, `kubernetes`, `meter`) | `projects/session-mesh/adapters` | Go 1.27.5 / gRPC 1.86.0 | Caller credentials forwarded for verification | Runtime/K8s API token (env), Postgres DSN (optional) |
| `homelab` | `ate-bridge` maps Substrate actors to mesh principals. `broker-meter` connects spend reservations and settlements to `factory-broker`. | `projects/session-mesh/homelab` | `mesh.v1` | Actor credentials and charge tokens | Substrate and broker credentials at activation |
| `image` | Wolfi/apko OTP release image and homelab image manifests for the Kubernetes, Substrate and meter adapters | `projects/session-mesh/image` | `erlang-27=27.3.4.16-r0` | None (build image) | None |
| `chart` | Standalone Helm chart for 3-replica regional BEAM StatefulSet | `projects/session-mesh/chart` | Chart 0.1.0 | None (manifests) | References Secrets for distribution TLS, reply keys, adapter tokens and client TLS |
| `observability` | Prometheus alerts and a Grafana dashboard for the control plane | `projects/session-mesh/observability` | promtool 3.15.1 / Grafana schema 39 | Metrics from `/metrics` | None |
| `deploy` | Homelab zone policy and ArgoCD Applications (Stages 1–3 live: 3-replica MCP control plane + `ate-bridge` mTLS, live `factory-broker` → `session-mesh` → `broker-meter` FACT-12 Postgres metering, and Envoy ingress wedge via `mesh-auth.jomcgi.dev` / `*.jomcgi.dev` with operator-only `human_operator → coder` previews over `atenet-router` mTLS). | `projects/session-mesh/deploy` | Chart 0.37.0 | None (GitOps overlay) | SPIFFE dist TLS, bridge mTLS, reply/charge keys, dist cookie, Authentik OIDC client secret, router podCertificate |
| `specs` | Formal TLA+ specs (`session_lifecycle`, `spend_conservation`) | `projects/session-mesh/specs` | TLC | None (models) | None |
| `examples` | Local Docker Compose stack and declarative YAML configs | `projects/session-mesh/examples` | Envoy 1.40.2 | Local dev fixtures only | Dev-only fixture tokens |
| `benchmarks` | Model-visible latency and 2,000-stream Envoy load harnesses | `projects/session-mesh/benchmarks` | Envoy 1.40.2 | None (test harness) | None |

## Control plane and trust boundaries

`Mesh.Supervisor` runs `rest_for_one` so policy ETS ownership outlives reloads while `Mesh.AuditSup` and `Mesh.OptInSup` (`XdsSup`, `StreamProxy`, `Provisioner`, `ACP`, `Room`, `ServicePool`, `RateLease`, `Meter`) stay isolated downstream of `Mesh.SessionSup` (`MESH-12`). Cluster distribution enforces `-proto_dist inet_tls` with SPIFFE URI SAN verification and rejects cross-`data_region` peers (`MESH-1`, `MESH-11`). Ingress defaults to fail-closed `ext_authz` fronting a lease-checked `Mesh.StreamProxy` that cuts active streams on deny tombstones or lease expiry (`MESH-4..8`). Spend uses replay-safe `Reserve`/`Settle` with disk-backed pre-dispatch attempts (`MESH-10`). A service that calls the provider itself, such as `factory-broker`, admits and settles over HTTP. The replica that admits an attempt owns it in its journal, and the other replicas forward the settlement to it. Stages 1–3 are live on the home cluster: MCP coordination (`factory-r-homelab`, `factory-r-homelab-review`, `factory-r-homelab-planner`, Bosun/Discord, `factory-intsec` one-way `security-audit`), `broker-meter` FACT-12 Postgres spend metering, and the Envoy ingress wedge (`mesh-auth.jomcgi.dev` and `*.jomcgi.dev` behind `edge-proxy` with Authentik OIDC PKCE).

**Why.** Separating renewable rate leases from finite spend and terminating streams in a lease-checked proxy keeps multi-hop billing conservative and revocation bounded without runtime abort RPCs ([RFC 1](../../docs/rfc-001-live-session-mesh.md), [RFC 1.1](../../docs/rfc-001.1-elixir-envoy-implementation.md)).

## Direction

Deployment stages and extraction roadmap.

| Direction | Tracks | State |
| --- | --- | --- |
| Stage 1 cluster-internal MCP coordination (`ate-bridge`, Factory v2, Bosun, `intsec`, `t3-ate-bridge`) | [RFC 1.1](../../docs/rfc-001.1-elixir-envoy-implementation.md) | `live` |
| Stage 2/3 activation (`broker-meter` spend metering, Envoy ingress wedge) | [RFC 1.1](../../docs/rfc-001.1-elixir-envoy-implementation.md) | `live` |
| Standalone extraction to `jomcgi-org/ate-mesh` | [RFC 1](../../docs/rfc-001-live-session-mesh.md) | `designed` |

## Decision history

| Decision | Date | Record |
| --- | --- | --- |
| Split RFC 1 (protocol/invariants) and RFC 1.1 (Elixir/Envoy) with fail-closed `ext_authz` default | 2026-12-23 | [RFC 1](../../docs/rfc-001-live-session-mesh.md), [RFC 1.1](../../docs/rfc-001.1-elixir-envoy-implementation.md) |
| Stage 3 ingress on `mesh-auth.jomcgi.dev` and `*.jomcgi.dev` with scoped `PLAT-2`/`PLAT-3` delegation to `session-mesh` Envoy `ext_authz` | 2026-12-24 | [INVARIANTS.yaml](../home-cluster/platform/INVARIANTS.yaml) |
| Enable live `factory-broker` spend metering through `broker-meter` and operator-only `human_operator -> coder` `route` previews on `*.jomcgi.dev` over `atenet-router` mTLS | 2026-12-25 | [REVIEW.md](REVIEW.md) |
