# Factory home cluster architecture

Three k3s servers host the software factory and its operator tools. ArgoCD reconciles the platform from Git. For a request to `https://factory.jomcgi.dev/`, Cloudflare terminates TLS and sends the request down the factory tunnel. Envoy Gateway enforces Authentik sign-in before routing the request to a landing-page pod.

```mermaid
flowchart LR
  Browser["Operator browser (untrusted)"] -->|HTTPS| CF["Cloudflare TLS termination"]
  subgraph Cluster["Factory home cluster"]
    Tunnel["cloudflared (tunnel credential)"]
    Origin["edge/edge-proxy Service :80"]
    Proxy["Envoy Gateway data plane (OIDC client secret)"]
    Auth["Authentik"]
    Service["factory-landing Service"]
    Pod["factory-landing pod"]
  end
  CF -->|factory tunnel| Tunnel
  Tunnel -->|"edge/tunnel HTTPRoute"| Origin
  Origin --> Proxy
  Browser -.->|sign in when redirected| Auth
  Proxy -.->|exchange authorization code| Auth
  Proxy -->|"factory-landing HTTPRoute on edge/edge"| Service
  Service -->|HTTP 8080| Pod
```

The [tunnel route](platform/edge-tunnel/resources/route.yaml) selects the proxy Service. The [landing page route](../factory-landing/chart/templates/httproute.yaml) attaches to the edge Gateway and selects the application Service.

| Component | Role | Code | Pin | Untrusted input | Credentials held |
| --- | --- | --- | --- | --- | --- |
| k3s | API and embedded etcd | `nodes/` | v1.37.2+k3s1 | API requests | Server token and cluster CA |
| Cloudflare Tunnel | Publishes edge hostnames through an outbound connection | [factory-edge](platform/factory-edge/) | cloudflared 2026.12.1 | Internet traffic | Tunnel credentials |
| Envoy | Applies route authentication and forwards requests | [edge](platform/edge/) | Envoy Gateway 1.10.1 | HTTP requests and tokens | OIDC client secret |
| Authentik | Issues tokens and enforces group membership | [authentik](platform/authentik/) | [Chart 2026.11.0](platform/authentik/chart/Chart.yaml), [server 2026.11.1 (digest-pinned)](platform/authentik/chart/values-factory.yaml) | Login requests | Signing keys and client secrets |
| Garage | Replicates workload objects and database archives. A second, one-copy Garage holds Substrate's snapshots | [garage](platform/garage/) | 2.5.0 | S3 requests | RPC secret and admin token of each Garage |
| CloudNativePG | Manages application database clusters | [cloudnative-pg](platform/cloudnative-pg/) | Operator chart 0.30.0 | Cluster specifications | Scoped database and archive credentials |

## Ingress and identity

The tunnel publishes the route to Envoy from the labelled `edge` namespace. Envoy applies a gateway-wide Authentik policy to browser applications. Authentik's own route serves the login flow, and the Kubernetes API route validates a bearer ID token. The API server checks the token again and applies RBAC. Edge admission policies restrict which namespaces and routes can configure the proxy. Cilium policies grant the proxy egress to each backend.

Gateway OIDC admits `factory-operators` and `authentik Admins` to the landing page, runbooks and operator applications. ArgoCD, Grafana and itsaplan also have application sign-in. The kagent route forwards the access token. [Identity blueprints](platform/authentik/chart/factory-blueprints/) · [Published hosts](platform/edge-tunnel/resources/route.yaml)

| Route control | State | Scope |
| --- | --- | --- |
| Authentik login | On | Public flow and enrollment paths allow the browser to complete MFA. |
| Gateway OIDC on the Authentik hostname | Off | The gateway redirects browsers here for sign-in. Applying the same redirect on this route would loop. |
| Public Authentik path restrictions | On | Envoy returns 403 for the admin and user interfaces, the initial-setup flow and its executor, the stock user settings flow and its executor, and API v3 outside the permitted prefixes. Operators use a port-forward for setup and administration. [Route and filters](platform/edge/chart/templates/authentik-route.yaml) |
| Authentik client address and scheme headers | On | Envoy replaces the incoming forwarded address with Cloudflare’s client address and sets the scheme to HTTPS after TLS termination. [Header rules](platform/edge/chart/templates/authentik-route.yaml) |
| Kubernetes API JWT and backend TLS | On | Envoy checks the kubectl audience and allowed groups. The API server authenticates the request and applies RBAC. |
| Scotland connector sign-in | Off | The tunnel publishes the public forecast and MCP route. [Published hosts](platform/edge-tunnel/resources/route.yaml) |
| Scotland connector Worker-subrequest denial | On | The route denies requests matching its same-zone Worker header or cross-zone Worker address rules. These route-specific checks are separate from gateway-wide client IP detection. [Factory route policy](../scotland-connector/factory/resources/route.yaml) |
| Scotland connector local rate limits | On | Each Envoy replica maintains separate buckets for the `/v1` path-prefix rule and the exact `/mcp` rule. Within each rule, Envoy matches the text of `CF-Connecting-IP`. Values matching the assistant pattern share 12,000 requests/minute because many users share assistant servers. The distinct-header rule gives 120 requests/minute per value matching the address pattern and explicitly excludes assistant matches. A missing header or a value matching neither selector draws from the shared 120-request/minute fallback. [Factory rate-limit rules](../scotland-connector/factory/resources/route.yaml) |
| GitHub webhook sign-in | Off | Joe's decision (HOME-1096, 2026-12-03). `edge/github-hooks` on `github-hooks.jomcgi.dev` matches only `POST /webhooks/github`; other requests get 404. Its policy denies Worker subrequests, admits only GitHub's `hooks` ranges by `CF-Connecting-IP` and denies everything else. The receiver rejects a delivery without a valid HMAC signature. [Route and policy](platform/edge/chart/templates/github-hooks-route.yaml) |
| T3 access | On | The edge chart configures OIDC and JWT authorization for `authentik Admins` on `edge/t3`. Its backend is `t3/t3-relay`, which reaches the operator node's loopback server through a Unix socket. T3 also requires pairing. The tunnel publishes `t3.jomcgi.dev`. [T3 route](platform/edge/chart/templates/t3-route.yaml) · [Tunnel host list](platform/edge-tunnel/resources/route.yaml) |
| Bosun artifacts | On | `edge/artifact` admits `authentik Admins` and per-server `discord-<server-id>` groups on `/<server-id>/` at `artifact.jomcgi.dev` (other paths stay admin-only). Its backend is Garage's website endpoint, `garage/garage-web` on 3902, for bucket `bosun-artifacts` only. Every response gets a CSP sandbox without `allow-same-origin`, fetch directives allowing inline content, `'unsafe-eval'`, `https://artifact.jomcgi.dev/_lib/`, `data:` and `blob:`, plus `nosniff`, `no-referrer` and CORP `same-origin`, because agents write the files. Sibling routes `edge/artifact-lib` (`/_lib/` from `bosun-libs`, anonymous, CORP `cross-origin`) and `edge/artifact-share` (`/s/`, anonymous presigned Garage S3 links) are live. [Artifact route](platform/edge/chart/templates/artifact-route.yaml) · [Design](../factory/discord/server-agents.md) |
| Hindsight memory viewer | On | `edge/hindsight` admits `authentik Admins` and per-server `discord-<server-id>` groups on `/<server-id>/` at `hindsight.jomcgi.dev` (other paths stay admin-only). `Exact /` and `/_static/app.css` admit `authentik Admins` and allowlisted `discord-<server-id>` members, with Envoy forwarding the verified scalar `edge_groups` claim in `X-Hindsight-Groups` so `/` lists only servers the caller may access. Its backend is `factory-discord/bosun-hindsight-view:8080`, a read-only viewer backed by `hindsight-discord`. The edge strips `Cookie` and `Authorization` and sets strict CSP (`default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; font-src 'self'; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'`), `nosniff`, `no-referrer`, `X-Frame-Options: DENY` and CORP `same-origin`. [Hindsight route](platform/edge/chart/templates/hindsight-route.yaml) · [Viewer](../factory/discord/hindsightview/) |
| Home Assistant | On | `edge/home-assistant` admits `authentik Admins` and `household` on `home.jomcgi.dev` to `home-assistant/home-assistant:8123`. [Home Assistant route](platform/edge/chart/templates/home-assistant-route.yaml) |
| Grimoire friends lane | On | `edge/grimoire-campaign` on `grimoire.jomcgi.dev` signs in through the Authentik client `grimoire-friends` and routes the browser API prefixes and the app at `/` to `grimoire/grimoire-campaign:8080`; every other `/api` and `/internal` path gets 404 at the edge. `edge/grimoire-campaign-invitation` allows exactly `/join` without sign-in, rate limited. The API checks campaign roles. [Route and policies](platform/edge/chart/templates/grimoire-route.yaml) · [HOME-1841](https://factory-plan.jomcgi.dev/factory/issue/HOME-1841) |
| Broker admin OIDC | On | Enabled via `edge.codexAdminRouteEnabled: true` (HOME-828); the factory chart gates the route and token-forwarding policy together. |

**Why.** Publishing one proxy keeps route owners from choosing an unauthenticated origin. Browser redirects work for operator tools, while kubectl needs bearer authentication. Scotland serves public data and the GitHub webhook route accepts signed GitHub deliveries, each by explicit decision. [Tunnel route](platform/edge-tunnel/resources/route.yaml) · [kubectl decision](https://github.com/jomcgi-org/homelab/pull/8237#issuecomment-6975000416) · [Scotland decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-259#comment-3908)

The permanent sentinel route keeps the OAuth2 filter on the listener during application rollouts. The edge chart creates a placeholder OIDC Secret before applying the policy. Authentik’s initializer supplies the client secret.

## State and recovery

```mermaid
flowchart TD
  API[Kubernetes API] --> E[Embedded etcd on three servers]
  E -->|every six hours| S[Local etcd snapshots on each server]
  Apps[Factory workloads and Authentik] --> PG[CloudNativePG instances on node-local volumes]
  PG -->|continuous WAL and daily base backups| Garage[Garage on three node-local disks]
  Objects[Workload S3 objects] --> Garage
  Snapshots[Substrate actor snapshots] --> SnapGarage[Snapshot Garage: one copy on the agent nodes' local disks]
  Substrate[Substrate database] --> Local[Single-node local-path volumes]
```

Each server retains 20 etcd snapshots. Recovery of encrypted cluster state also requires the server token. Garage keeps two copies of each object across the three nodes in `consistent` mode with `metadata_fsync = true` ([replication decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1172#comment-18606)). The [Grimoire cluster](../grimoire/data/resources/database.yaml) archives to its own Garage bucket for 3 days. CloudNativePG also uses separate buckets for `kagent-pg`, `factory-db` and `authentik-pg`, with 3 days of archives for `factory-db` and `authentik-pg` and 1 day for `kagent-pg`, whose WAL volume would otherwise fill the nodes ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-450#comment-4597)). Losing the whole cluster can take both the databases and these archives. Substrate's own database depends on its node.

Substrate's actor snapshots go to a second Garage in the `garage-snapshots` namespace, with one copy of each object (`replication_factor = 1`). Its layout spreads the objects over the agent nodes. Garage's replication factor applies to a whole cluster, so the two-copy Garage keeps every other bucket. In the snapshot Garage, a lifecycle rule expires coder and reviewer actor snapshots 24 to 48 hours after upload. It never expires golden tags or staged assets. [Snapshot store](README.md#snapshot-store) · [Decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-136)

**Why.** On 2026-12-03, Garage's second copy of snapshot writes (about 21 MB/s) and a PostgreSQL replica catch-up saturated one node's NVMe and stalled its kubelet. Snapshots let an autoscaled worker restore a session on any node. A second copy protects only against node loss, and a lost session is cheap: the connector or the reviewer opens a new one. The connector and the reviewer delete idle sessions after one hour, so a live worker session rarely has a snapshot older than a day.

**Why.** Three etcd members preserve quorum during one server failure. Database and object replicas protect node-local data, while shorter kagent retention bounds disk usage. [Server configuration](nodes/k3s-config.yaml) · [Archive decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-450#comment-4597)

## Reconciliation and workloads

The [root](root/) delegates to the [platform Application list](platform/kustomization.yaml). Cilium supplies pod networking, WireGuard and default-deny policies. Connect supplies secrets from 1Password. Agent Substrate runs sandboxed actors using gVisor. ArgoCD installs Kargo CRDs only (`workloads.install: false`); no Kargo controller runs yet, and no promotion pipelines exist. [Kargo Application](platform/kargo/application.yaml) · [Factory values](platform/kargo/chart/values-factory.yaml)

Prometheus stores local metrics for Grafana, Alertmanager sends alerts to Discord, and the OpenTelemetry collectors export selected telemetry to Honeycomb.

**Why.** Cilium must supply pod networking before the in-cluster reconciler can run. Bootstrap hands ownership to ArgoCD so Git supplies the desired state after installation. Self-healing is on at both Application levels. Pruning is off at the outer root and deletion protection is on for the child Application, because cascading a root deletion could remove every platform Application. [Root sync policy](factory-root-application.yaml) · [Child protection](root/root-application.yaml) · [Bootstrap](bootstrap-gitops.sh) · [Applications](platform/kustomization.yaml)

## Nodes and sandboxing

The [host firewall](nodes/factory-firewall.nft) uses a separate nftables table, `inet factory_fw`, with a default-drop input policy. On the wired interfaces, cluster peers can reach WireGuard and the listed node services. Pods and decrypted WireGuard traffic arrive on Cilium interfaces. Operators reach node-1 over Tailscale. Node bootstrap disables rpcbind.

Each node runs a k3s server with embedded etcd. The quorum tolerates one unavailable server. Node bootstrap pins k3s and runsc, configures zram for memory pressure and enables the certificates API used by Substrate. Cilium attaches to the wired interfaces and replaces kube-proxy. The local-path provisioner places volumes on individual nodes. Garage and the CNPG instances implement replication at the application level.

The Substrate control plane and atelet run in `ate-system`. Workers run in labelled binding namespaces. The credential provider restricts each configured atespace to injectable Secrets in its allowed namespace. The rendered manifests and grant list are in [Substrate](platform/substrate/). Substrate keeps actor metadata in its own PostgreSQL and snapshots in the snapshot Garage (bucket `ate-snapshots`, one copy, namespace `garage-snapshots`). garage-init writes the bucket key into `ate-snapshots-rf1-s3`. The two-copy bucket stays for rollback until step 3 of the [runbook](README.md#snapshot-store). The old rustfs stays for rollback until it is removed. [Substrate values](platform/substrate/values/substrate.yaml) · [Snapshot bucket](platform/substrate/resources/garage-snapshots.yaml)

**Why.** Workers execute agent-supplied code. A separate runsc handler limits their contact with the host kernel, and per-atespace grants let the egress gateway inject credentials only for the selected worker identity. Private GHCR images bypass the shared mirror because peers can serve cached layers without the original pull secret. [Runtime class](platform/runtimeclasses/) · [Grant configuration](platform/substrate/values/substrate.yaml) · [Mirror selection](nodes/registries.yaml)

## Security controls

This table lists live controls only. **On** describes the checked-in configuration. **Staged off** means a switch disables an implemented control. Deployment evidence is recorded separately in the [cluster](INVARIANTS.yaml) and [platform](platform/INVARIANTS.yaml) inventories.

| Control | State | Scope and rationale |
| --- | --- | --- |
| Secret encryption and API audit | On | k3s encrypts Secrets and rotates metadata-only audit logs to keep request bodies out of the log. [Server arguments](nodes/k3s-config.yaml) · [Audit policy](nodes/audit-policy.yaml) |
| Host firewall and WireGuard | On | nftables restricts wired ingress while permitting cluster peers and Cilium traffic. [Firewall](nodes/factory-firewall.nft) · [Cilium](platform/cilium/) |
| Namespaced private image credentials | On | GHCR pull secrets belong to workloads. Spegel shares public registry pulls across the LAN to conserve uplink bandwidth. [Registry configuration](nodes/registries.yaml) |
| Default-deny pod networking | On | Peer-specific policies allow backend traffic and restrict access to Connect, ArgoCD Redis and the repo-server. [Network policies](platform/network-policy/resources/) |
| Edge listener access and client IP detection | On | Cilium allows TCP 10080 (Service port 80) from cfgate-managed cloudflared pods in `cfgate-system` and TCP 10443 (Service port 443, `auth-internal` HTTPS listener for `factory-auth.jomcgi.dev`) from allowlisted in-cluster OIDC clients and cluster nodes. `ClientTrafficPolicy` is scoped to the `http` listener so only tunnel traffic takes client IP from `CF-Connecting-IP`. [Proxy ingress](platform/edge/chart/templates/network-policy.yaml) · [Client traffic policy](platform/edge/chart/templates/gateway.yaml) |
| Envoy proxy container hardening | On | The proxy runs as non-root UID and GID 65532 with a read-only root filesystem, all Linux capabilities dropped, privilege escalation disabled and the runtime-default seccomp profile. These settings constrain the process handling incoming requests. [EnvoyProxy configuration](platform/edge/chart/templates/gateway.yaml) |
| Gateway OIDC and route admission | On | Namespace and hostname checks protect route ownership. A permanent route keeps sign-in available during rollouts. [Admission](platform/edge-admission/resources/policies.yaml) · [Edge chart](platform/edge/chart/) |
| Backend extension API disabled and EnvoyPatchPolicy scoped | On | `enableEnvoyPatchPolicy` is `true` and strictly scoped to the Scotland connector's rate-limit patch by the `factory-edge-patch-scope` admission policy; the `Backend` extension API stays off so neither can bypass gateway authentication. [Edge values](platform/edge/chart/values.yaml) · [Admission](platform/edge-admission/resources/policies.yaml) |
| SandboxConfig asset admission | On | The Substrate Application includes `sandboxconfig-assets` with `failurePolicy: Fail` and a `Deny` binding. On create or update of a gVisor or microvm SandboxConfig, every version must supply assets for each advertised architecture so workers have the binaries their runtime needs. The gVisor class requires the `gvisor` tarball. The microvm class requires `cloud-hypervisor`, `virtiofsd`, `kata-kernel` and `kata-image`. [Resource list](platform/substrate/resources/kustomization.yaml) · [Policy and binding](platform/substrate/resources/upstream/substrate/sandboxconfig-validation.yaml) |
| Worker isolation, controller identity and credential grants | On | gVisor isolates actor code. The gateway attests actors, admission protects the controller identity, and provider grants select injectable Secrets by namespace and label. [Substrate policies](platform/substrate/resources/) · [Provider grants](platform/substrate/values/substrate.yaml) |
| Substrate PostgreSQL client-certificate authentication | On | Bootstrap provisions the PostgreSQL signing CA. The factory overlay enables pod certificates for the owner and read/write clients, whose connection strings require full server verification. For TCP connections the database rejects the postgres superuser and requires a matching client certificate for the two Substrate roles and `factory_reaper` on `atepg`. Local socket connections use trust. [CA bootstrap](bootstrap-substrate.sh) · [Chart setting](platform/substrate/values/substrate.yaml) · [Connection strings and access rules](platform/substrate/resources/kustomization.yaml) |
| Garage bucket claim admission | On | Namespace and writer checks constrain who obtains bucket access. [Claim policy](platform/garage/resources/claim-admission.yaml) |
| Pod exclusion from the credential namespace | On | The API server denies Pod creation and updates in `factory-credentials` to keep workload code away from credential roots. The External Secrets Application installs the six admission policies and their Deny bindings. [Application](platform/external-secrets/application.yaml) · [Admission policies](platform/external-secrets/chart/templates/policies.yaml) |
| Generator placement and GitHub token scope | On | GitHub access-token and Webhook generators are confined to `factory-credentials`. GitHub generators may name only the `homelab` repository, with `contents` or `vulnerability_alerts`, and no custom GitHub URL. No SecretStore may use the GitHub provider. |
| Cluster and push Secret admission | On | Admission denies creation and updates of ClusterGenerator, ClusterSecretStore, ClusterExternalSecret, PushSecret and ClusterPushSecret across namespaces to keep credential distribution within the namespaced pull model. |
| Named Secret reads | On | In `factory-credentials`, a Role granting Secret access must specify resource names and grant only `get`, so each consumer can read its assigned Secret. [Credential design](platform/external-secrets/README.md) |
| Chart content checks | On | For deploy targets with `content_rules = True`, the Helm template test checks the render for digest pins, namespace scope (with named exceptions), host access and node-address Services. The coverage test checks application opt-ins against the factory kustomization. These are build-time checks. [Helm macro](../../bazel/helm/app.bzl) · [Coverage target](../../bazel/helm/content_rules/BUILD) |
| Restricted Pod Security in the Scotland connector namespace | On | ArgoCD creates the namespace with the restricted profile in enforce, warn and audit modes. Enforcement tracks the latest standard, so admission rejects pods that violate it. [Factory Application list](platform/kustomization.yaml) · [Managed namespace labels](../scotland-connector/deploy/application.yaml) |

## Direction

| Direction | Tracks | State |
| --- | --- | --- |
| Introduce factory promotion pipelines with their first Warehouse | [HOME-116](https://factory-plan.jomcgi.dev/factory/issue/HOME-116) | Designed |
| Escrow Authentik secrets and drill an isolated restore | [#7952](https://github.com/jomcgi-org/homelab/issues/7952) | Designed |
| Fork scanner actors from a per-worker gVisor seed on a KVM pool (see the factory-cluster README, "gVisor sandbox fork") | none | `gate on, no fork template` |

## Decision history

| Decision | Date | Record |
| --- | --- | --- |
| Use the rebuilt home nodes for the factory with Authentik sign-in and replicated Garage storage | November 2026 | [Factory cluster checklist #7817](https://github.com/jomcgi-org/homelab/issues/7817) |
| Use short-lived service account tokens for local node-1 operator sessions with the existing session RBAC | 2026-11-21 | [HOME-710](https://factory-plan.jomcgi.dev/factory/issue/HOME-710#comment-9315) |
| Keep Substrate snapshots in a one-copy Garage with a one-day expiry. Other buckets keep two copies | 2026-12-03 | [HOME-136](https://factory-plan.jomcgi.dev/factory/issue/HOME-136) |
| Run agent workloads (workers, snapshot Garage) only on labelled agent nodes, off the operator workstation node. `atelet` later returned to all nodes (HOME-1516) so `DeleteActor` can terminate actors on any node, and `homelab-reviewer` placement relaxed to preferred (HOME-1659) | 2026-12-03 | Joe's request in a session, no comment link; [Agent nodes](README.md#agent-nodes) |

See [Platform architecture §1, Cluster](platform/ARCHITECTURE.md#1-cluster) for how the factory cluster reconciles workloads, and the [agent reference](../../docs/agents/reference.md) for the operator documentation index.
