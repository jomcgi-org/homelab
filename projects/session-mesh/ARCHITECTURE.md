# Session mesh architecture

This project is the homelab overlay for [`jomcgi-org/ate-mesh`](https://github.com/jomcgi-org/ate-mesh).
It holds the deployment, the zone policy and two bridges that implement `mesh.v1` for this cluster.
The [`ate-mesh` architecture](https://github.com/jomcgi-org/ate-mesh/blob/main/ARCHITECTURE.md) describes the control plane, its optional parts and the Envoy module.

```mermaid
flowchart LR
  Agent["Agent sandboxes (untrusted)"] -- "POST /mcp" --> Mesh
  Browser["Browsers (untrusted)"] -- "edge-proxy" --> Envoy
  Broker["factory-broker"] -- "admit / settle" --> Mesh
  Collector["cgroup-collector (ate-system, RO /sys/fs/cgroup)"] -- "HTTPS :8443 + node-bound SA token" --> Bridge
  subgraph NS ["Namespace session-mesh"]
    Envoy["Envoy + libmesh_envoy.so"] --- Mesh["ate-mesh control plane"]
    Mesh -- "mTLS: Runtime, Provisioner" --> Bridge["ate-bridge (upstream substrate-adapter)"]
    Mesh -- "TLS + SA token: Meter" --> Meter["broker-meter"]
    Bridge -- "TLS + SA token (infra role): EmitUsage" --> Meter
  end
  Envoy -- "mTLS" --> Router["atenet-router"] --> Sandbox["Sandbox previews (untrusted)"]
  Bridge -- "ServiceAccount token" --> ATE["Agent Substrate API"]
  Meter -- "SQL" --> DB[("factory_v2 ledger")]
```

| Component | Role | Code | Untrusted input | Credentials held |
| --- | --- | --- | --- | --- |
| `ate-mesh` | Policy, sessions, Remote MCP, sandbox ingress and spend admission | Chart and images of [`jomcgi-org/ate-mesh`](https://github.com/jomcgi-org/ate-mesh), at the version in [`application.yaml`](deploy/application.yaml) | MCP calls, browser requests, sandbox responses | Keys for replies and charges, distribution certificate and cookie, client certificate for the bridges, two database DSNs, OIDC client secret, router client certificate |
| `homelab/ate-bridge` | Maps Substrate actors to mesh principals, resolves/wakes/suspends/provisions actors, and ingests node compute samples | Upstream [`adapters/substrate`](https://github.com/jomcgi-org/ate-mesh/tree/main/adapters/substrate) chart and image, at the version in [`application.yaml`](homelab/ate-bridge/deploy/application.yaml) | Actor and service tokens forwarded by the mesh; raw cgroup samples from collectors | Server certificate, projected ServiceAccount tokens for the Substrate API, Kubernetes TokenReview, and `broker-meter` (`session-mesh-meter`) |
| `session-mesh-cgroup-collector` | DaemonSet on `factory.jomcgi.dev/agents=true` nodes (`ate-system`) reading gVisor `<actor>-_sandbox` CPU and working-set memory counters | Upstream [`adapters/substrate`](https://github.com/jomcgi-org/ate-mesh/tree/main/adapters/substrate) (`--mode=cgroup-collector`), deployed by the chart in [`application.yaml`](homelab/ate-bridge/deploy/application.yaml), with its network policy in [`cgroup-collector.yaml`](deploy/resources/cgroup-collector.yaml) | Sandbox cgroup files on agent nodes | Projected ServiceAccount token (`session-mesh-compute-ingest`) and `ClusterTrustBundle/session-mesh-bridge-ca`; zero Kubernetes RBAC |
| `homelab/broker-meter` | Reserves and settles spend for `factory-broker` and other metered callers, and records raw `InfraUsage` rollups | `projects/session-mesh/homelab/broker-meter` | Charge tokens and usage events | Server certificate, DSN of the ledger, public charge keys, ServiceAccount token for TokenReview |
| `deploy` | Argo CD Applications, zone policy, certificates, Secrets and network policies | `projects/session-mesh/deploy` | None | None. The Job `session-mesh-secret-init` generates the keys and the cookie once |

## Deployment (`deploy/`)

Argo CD joins three sources in one Application: the `ate-mesh` chart from GHCR, `deploy/resources` (including the network policy of `session-mesh-cgroup-collector` in `ate-system`) and `deploy/onepassword`.
`ate-bridge` and `broker-meter` each have their own Application.
The `ate-bridge` Application deploys `ate-bridge` and `session-mesh-cgroup-collector` from the signed upstream chart `oci://ghcr.io/jomcgi-org/charts/ate-mesh-substrate-adapter:0.4.0`, which pins the digest of its image. `nameOverride`, `fullnameOverride` and `cgroupCollector.name` keep the names and selectors that the workloads had before.
Its sync wave is after that of the `session-mesh` Application, which has the network policies and `session-mesh-bridge-trust-sync`. That Job writes the trust bundle of the collector.
CI of this repository builds the chart and image of `broker-meter`.

Three replicas serve `factory-r-homelab`, `factory-r-homelab-review`, `factory-r-homelab-planner` and Bosun.
Session mailboxes and routes are in PostgreSQL, so a restart of a replica does not lose them.
`nameOverride` and `fullnameOverride` keep the names that the StatefulSet had before the chart moved. A new name makes new volumes for the spend journals.

`factory-intsec` has one-way `discover`, `ask` and `notify` access through the alias `security-audit`.
People sign in through Authentik at `mesh-auth.jomcgi.dev`. Sandbox previews use `*.jomcgi.app`, a separate registrable domain, so a preview cannot read the cookies of `jomcgi.dev`.

## ate-bridge (`homelab/ate-bridge`)

`ate-bridge` deploys upstream `ate-mesh-substrate-adapter` to implement `RuntimeService`, `ProvisionerService`, wake-demand metrics, and compute sample ingest.

- It verifies the JWT of an actor, and then reads the live actor before it returns a principal. The actor name is only a hint for the lookup. The UID decides.
- It never forwards the token of the caller to Substrate. It uses its own projected ServiceAccount token.
- Callers for the same actor share one resume. A suspend makes each earlier wake of that actor stale, so a late resume cannot undo it.
- It gives each app actor one egress policy, from `egressPolicyMap` in its Application. An unknown field in that map stops the process.
- Its HTTPS compute-ingest listener (`:8443`) authenticates `ate-system/session-mesh-cgroup-collector` via Kubernetes TokenReview requiring a valid `authentication.kubernetes.io/node-name` claim, binds each `(pod_uid, leaf_inode, actor_uid)` immutably against live ATE actor state (`RUNNING`, `worker_pod_uid`, `node_name`), integrates working-set `memory_mib_sec`, and forwards `InfraUsage` events to `broker-meter` with a projected `session-mesh-meter` token.

## broker-meter (`homelab/broker-meter`)

`broker-meter` implements `MeterService` on the `factory_v2` schema.

- `Reserve` holds the units on each account in the subject path in one transaction. A path without a funded account fails closed (`FACT-12`).
- `Settle` releases the hold and debits the real use. A repeated request ID has no second effect.
- A TokenReview names the ServiceAccount of each caller and assigns one disjoint role: `broker`, `budget`, or `infra`. A broker cannot move budget, and an `infra` caller (`session-mesh/ate-bridge`) can only emit `InfraUsage` events.
- `InfraUsage` rollups persist per tenant, actor, and activation in `mesh_meter_records` for 30 days and export low-cardinality `broker_meter_infra_*` Prometheus counters labeled only by allowlisted `pool_class` (`MESH-11`).
- It reads the public charge keys and its certificate from disk again after a rotation, without a restart.

## Direction

There is no decided work for the overlay that is not live.
Work on the control plane and upstream adapters is tracked in [`jomcgi-org/ate-mesh`](https://github.com/jomcgi-org/ate-mesh/issues).

## Decision history

| Decision | Date | Record |
| --- | --- | --- |
| Split RFC 1 (protocol and invariants) and RFC 1.1 (Elixir and Envoy), with fail-closed `ext_authz` as the default | 2026-12-23 | [RFC 1](../../docs/rfc-001-live-session-mesh.md), [RFC 1.1](../../docs/rfc-001.1-elixir-envoy-implementation.md) |
| Serve ingress on `mesh-auth.jomcgi.dev` and `*.jomcgi.dev`, with scoped `PLAT-2` and `PLAT-3` delegation to the `session-mesh` Envoy | 2026-12-24 | [INVARIANTS.yaml](../home-cluster/platform/INVARIANTS.yaml) |
| Meter `factory-broker` through `broker-meter`, and give only `human_operator` the `route` capability to `coder` previews | 2026-12-25 | [REVIEW.md](REVIEW.md) |
| Move sandbox ingress to the separate domain `*.jomcgi.app`, with routes in PostgreSQL, word route IDs and named aliases for `coder` | 2026-12-27 | [REVIEW.md](REVIEW.md) |
| Keep session mailboxes in PostgreSQL, and let coders discover, ask and notify each other | 2026-12-28 | [RFC 2](../../docs/rfc-002-wakeable-agents.md), [HOME-2781](https://factory-plan.jomcgi.dev/factory/issue/HOME-2781#comment-39264) |
| Add the Envoy dynamic module in Rust, off by default in the chart | 2026-12-29 | [HOME-2804](https://factory-plan.jomcgi.dev/factory/issue/HOME-2804#comment-40583) |
| Let a service start apps for members of a Discord server through app routes, off by default in the chart | 2026-12-29 | [HOME-2798](https://factory-plan.jomcgi.dev/factory/issue/HOME-2798) |
| Extract the control plane, adapters, Envoy module and chart to the public repository `jomcgi-org/ate-mesh`, and deploy its chart from GHCR | 2026-12-30 | [v0.1.0](https://github.com/jomcgi-org/ate-mesh/releases/tag/v0.1.0) |
| Remove the extracted sources from this repository, and use the Go module for `mesh.v1` | 2026-12-30 | [v0.1.2](https://github.com/jomcgi-org/ate-mesh/releases/tag/v0.1.2) |
| Switch `ate-bridge` to signed upstream `ate-mesh-substrate-adapter`, retire duplicate local Go source, and deploy read-only cgroup v2 compute metering (`InfraUsage`) | 2026-12-30 | [v0.3.1](https://github.com/jomcgi-org/ate-mesh/releases/tag/v0.3.1), [#11312](https://github.com/jomcgi-org/homelab/pull/11312) |
| Deploy `ate-bridge` and `session-mesh-cgroup-collector` from the upstream chart `oci://ghcr.io/jomcgi-org/charts/ate-mesh-substrate-adapter:0.4.0`, and retire the local `ate-bridge` chart | 2026-12-30 | [v0.4.0](https://github.com/jomcgi-org/ate-mesh/releases/tag/v0.4.0) |
