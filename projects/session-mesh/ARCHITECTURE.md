# session-mesh architecture

Portable Elixir/OTP control plane, Envoy ingress data plane, and out-of-process Go gRPC adapters for live agent coordination, scoped sandbox ingress, and replay-safe spend attribution. All services are designed for standalone extraction (`jomcgi-org/ate-mesh`) with zero cluster-specific coupling inside code or charts.

```mermaid
flowchart LR
  Caller["Caller / Browser (untrusted)"] -- "x-mesh-authorization / __Host- cookie" --> Envoy["Envoy 1.40.2 (ext_authz)"]
  subgraph Control ["trusted: holds signing keys & SPIFFE mTLS cert"]
    Envoy -- "/.mesh/ext_authz (fail-closed)" --> Core["control (Elixir/OTP)"]
    Envoy -- "approved + single-use grant" --> Proxy["Mesh.StreamProxy"]
    Core <-. "opt-in: lease, keys, routes, policy, cuts (Unix socket)" .-> Module["libmesh_envoy.so in Envoy, replaces Mesh.StreamProxy"]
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
| `image` | Wolfi/apko OTP release image, homelab image manifests for the Kubernetes, Substrate and meter adapters, and Envoy with `libmesh_envoy.so` (`image/envoy`) | `projects/session-mesh/image` | `erlang-27=27.3.4.16-r0` | None (build image) | None |
| `chart` | Helm chart for one replica or a regional StatefulSet | `projects/session-mesh/chart` | [Chart version](chart/Chart.yaml) | None (manifests) | Optional generated cookie and references to TLS, signing and adapter Secrets |
| `benchmarks` | Drives mixed ingress, route churn and mock spend in the isolated benchmark namespace. | [Run instructions](benchmarks/README.md) | [Benchmark chart](deploy/bench/chart/Chart.yaml) | Fixture HTTP, WebSocket and gRPC traffic | Fixture TLS key on the mock server only |
| `observability` | Prometheus alerts and a Grafana dashboard for the control plane | `projects/session-mesh/observability` | promtool 3.15.1 / Grafana schema 39 | Metrics from `/metrics` | None |
| `deploy` | Homelab zone policy and ArgoCD Applications (Stages 1–3 live: 3-replica MCP control plane + `ate-bridge` mTLS, live `factory-broker` → `session-mesh` → `broker-meter` FACT-12 Postgres metering, Postgres durable route store with word route IDs and `coder` named aliases, Postgres durable mailbox store, `coder` to `coder` messages, and Envoy ingress wedge via `mesh-auth.jomcgi.dev` / `*.jomcgi.app` with `human_operator → coder` previews over `atenet-router` mTLS). | `projects/session-mesh/deploy` | [Deployment pin](deploy/application.yaml) | None (GitOps overlay) | SPIFFE dist TLS, bridge mTLS, reply/charge keys, dist cookie, route-store and mailbox-store DB DSNs, Authentik OIDC client secret, router podCertificate |
| `specs` | Formal TLA+ specs (`session_lifecycle`, `spend_conservation`, `stream_cut`) | `projects/session-mesh/specs` | TLC | None (models) | None |
| `examples` | Local Docker Compose stack and declarative YAML configs | `projects/session-mesh/examples` | Envoy 1.40.2 | Local dev fixtures only | Dev-only fixture tokens |
| `benchmarks` | Model-visible latency and 2,000-stream Envoy load harnesses | `projects/session-mesh/benchmarks` | Envoy 1.40.2 | None (test harness) | None |
| `envoy-module` | Rust dynamic module that decides warm requests and carries the sandbox streams inside Envoy instead of `Mesh.StreamProxy`. Opt-in (`wedges.ingress.envoySidecar.dynamicModule`), off by default, not deployed. | [`projects/session-mesh/envoy-module`](envoy-module/README.md) | Envoy 1.40.2 | Sandbox proxy traffic, session cookies and bearer tokens | Grant, pseudonym and caller-HMAC keys in memory. Its Envoy reads the optional upstream client certificate. |

## Control plane and trust boundaries

`Mesh.Supervisor` uses `rest_for_one` so the policy ETS table survives reloads.
`Mesh.AuditSup` and `Mesh.OptInSup` restart downstream of `Mesh.SessionSup` (`MESH-12`).
A single replica runs without distribution by default.
Regional peers use mutual TLS and verify the SPIFFE URI SAN against `data_region` (`MESH-1`, `MESH-11`).

`Mesh.Ingress.EnvoyBootstrap` renders static routes. Envoy fails closed if `ext_authz` cannot authorize a request.
`Mesh.OptInSup` starts `Mesh.RouteSync` before the ingress workers.
`Mesh.Adapter.GRPC.Pool` holds eight HTTP/2 channels to the runtime adapter and ends each after 15 minutes at most, so a new TLS file takes effect. A call without a live channel opens its own connection. `Mesh.Adapter.GRPC.Unary` sends each request in one write and wakes the caller once. A call has one absolute deadline. The connection sends nothing for a call that is past its deadline or whose caller has ended.
`Mesh.Ingress.ExtAuthz` calls `ResolveEndpoint` only after `VerifyCaller` and the authorization (`MESH-7`). Thus an unknown caller cannot cause a lookup or learn from its duration. Opt-in ingress caching (`caller_cache_ttl_ms` and `endpoint_stale_while_revalidate_ms`, both `0` by default) keeps HMAC-hashed verified callers and background endpoint refreshes strictly below `revocation_bound_ms`, checks `RouteSync.revoked?` and policy on every request, and invalidates routes fail-closed when a refresh fails. A replica that checks an endpoint again sends the age of that check to its peers. A peer uses it only for the same live grant, after its own first check, and never sends it on.
`Mesh.StreamProxy` cuts active streams on deny tombstones or lease expiry (`MESH-4..8`). One process owns each stream and its upstream socket, so a kill closes both. A request reads the lease epoch, registers its stream in ETS, and then reads the epoch again, the grant, the denials and the policy. Another epoch or an ended table refuses it. A change writes first and then scans the streams, so one of the two always sees the other.
Single-use grants are in ETS with the lease epoch, a unique reference. An expiry or a restart makes a new epoch, so no older grant is valid after it. A request writes to the table of the proxy whose lease it read, never to the table of a successor.
With `envoy_module`, `Mesh.Ingress.EnvoyControl` replaces the proxy listener and Envoy carries the streams. It signs each grant for one request, gives the module a lease from the `RouteSync` authority, and sends a cut for each tombstone and changed route. With `fast_path`, the default, it also sends the routes, the policy, the tombstones, the public session keys and the HMAC of each verified bearer token. The module then answers a warm request itself, with the decision that `Mesh.Ingress.ExtAuthz` would give, and asks `/.mesh/ext_authz` about each other request. The [shared requests](control/test/support/fast_path_conformance.json) test both sides. A new policy version cuts only the streams that it refuses. Without `fast_path` it cuts every stream. A warm request does not count against the rate limit of its address. One Envoy token bucket for all clients limits it instead. The module ends its lease and cuts every stream when the lease lapses or the socket closes (`MESH-4..8`). `/readyz` is 503 without that lease, and `/healthz` does not depend on it. The module reports its open streams, warm requests and cut times for `/metrics`. A fact that is too long for the socket leaves its requests on the cold path. Its [README](envoy-module/README.md) has the protocol, the limits and the measured latency.
`Mesh.UpstreamPool` keeps idle cleartext HTTP/1.1 connections for GET and HEAD, keyed by verified caller, target activation and address. A route without an activation gets no idle connection. The pool records each change of owner before it occurs and closes the socket if the request process does not finish it. The proxy sends a request again only if a reused connection closed before any response.
`Mesh.Ingress.Hostname` accepts hex route IDs only, unless `route_id_format` or `named_routes` opts in to words or aliases. `Mesh.RouteSync` owns the binding of an alias. A rebind raises the rebind generation, the epoch and the revocation version together. Peers and the route store accept a new owner of an alias only with all three. With peers, `Mesh.RouteSync` accepts new word IDs and aliases only on the shared `postgres` store, because its table lock decides between two concurrent writers.
A route grant has no deadline, but a replica drops the grants of a writer that is gone for `lease_ttl_ms`. With the shared store, `Mesh.RouteSync.recover_routes/3` then moves such a grant to the replica that needs it, under the next epoch. The store lock refuses a retired route, a killed tenant and a second writer. The owner, the audience and the rebind generation stay, so a browser session stays valid.
`Mesh.Ingress.Launcher` opens an app on its alias, then a word ID, then the hex ID. A short route copies the zone, the audience and the endpoint of the hex route, and a launch never changes a live alias of another actor. `Mesh.Ingress.ExtAuthz` answers `GET` and `HEAD` of `/` on the bare sandbox domain with a redirect to the launcher. That answer needs no state and sets no cookie.
`Mesh.Ingress.AppRoutes` is an opt-in API (`app_routes`, off by default) for a service that starts apps for other people. `managed_zones` lists the zones that each caller zone may manage, and `Mesh.Config` refuses `human_operator` there. `POST /routes/apps` starts the actor through `Mesh.Provisioner` and gives it one word route with a mandatory group list. A later call with another list raises the epoch, which cuts the open streams. The runtime knows no audience for such an actor, so `Mesh.RouteSync` hides each route of a managed zone without an audience, also one from a peer or the store. No alias can name such an actor. The API is on the control Service only, because Envoy sends each path outside `/.mesh/` to the application. Each change needs an audit record (`MESH-12`).
`Mesh.Store.Route` checks each retirement under the same lock. It refuses another kind, another tenant, a lower generation, and an owner or generation that the caller did not expect. `Mesh.Ingress.Login` puts the owner and the generation of an alias in the handoff code and the cookie, and `Mesh.Ingress.ExtAuthz` compares them with the live grant on each request.
A `Mesh.RouteSync` pull sends only later grants and retirements to a member that already got a full answer. A peer that does not name the owner's sequence gets everything. So does a peer whose pull lacks the incremental marker, because an earlier release does not track the grants that it missed.
Spend uses replay-safe `Reserve` and `Settle` with disk-backed pre-dispatch attempts (`MESH-10`).
A cost above its estimate becomes a second `Reserve` with `incurred` set. The provider has done that work, so a refusal saves nothing and only hides the cost. `broker-meter` therefore debits the budgets without a slot or an open turn grant.
A service that calls the provider itself, such as `factory-broker`, admits and settles over HTTP. The replica that admits an attempt owns it in its journal, and the other replicas forward the settlement to it.

The home cluster runs three MCP replicas for `factory-r-homelab`, `factory-r-homelab-review`, `factory-r-homelab-planner` and Bosun/Discord.
`factory-intsec` has one-way access through `security-audit`. Authentik uses OIDC with PKCE for browser sign-in behind `edge-proxy`.

**Why.** Separating renewable rate leases from finite spend and terminating streams in a lease-checked proxy keeps multi-hop billing conservative and revocation bounded without runtime abort RPCs ([RFC 1](../../docs/rfc-001-live-session-mesh.md), [RFC 1.1](../../docs/rfc-001.1-elixir-envoy-implementation.md)).

## Optional application frontends

The [frontend layer](control/lib/mesh_frontends/) shares the Mix release with the L7 control plane.
`Mesh.OptInSup` starts each enabled application under its own supervisor.
Both subscribe to `RouteSync` revocations even when ingress is off. Core request handlers use neither application.

| Frontend | Single-node ETS state |
| --- | --- |
| `Mesh.Frontend.ACP` | User threads and queued prompts |
| `Mesh.Frontend.Room` | Rooms and viewer membership |

A worker restart discards its table. Replicas do not share or recover this state.
Helm requires an explicit non-HA acknowledgement per frontend above one replica.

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
| Move sandbox ingress to separate registrable domain `*.jomcgi.app` (keeping `mesh-auth.jomcgi.dev`), enable Postgres `routeStore` (`session_mesh_routes`), `words` route IDs, and `coder` named aliases | 2026-12-27 | [REVIEW.md](REVIEW.md) |
| Keep session mailboxes in Postgres (`session_mesh_mailboxes`), and let coders discover, ask and notify each other | 2026-12-28 | [RFC 2](../../docs/rfc-002-wakeable-agents.md), [HOME-2781](https://factory-plan.jomcgi.dev/factory/issue/HOME-2781#comment-39264) |
| Add the opt-in Envoy dynamic module in Rust, off by default (`wedges.ingress.envoySidecar.dynamicModule`) | 2026-12-29 | [HOME-2804](https://factory-plan.jomcgi.dev/factory/issue/HOME-2804#comment-40583) |
| Let a service start apps for the members of a Discord server through opt-in app routes, off by default (`wedges.ingress.appRoutes`) | 2026-12-29 | [HOME-2798](https://factory-plan.jomcgi.dev/factory/issue/HOME-2798) |
