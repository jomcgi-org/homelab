# Factory home cluster architecture

Three k3s servers and three dedicated k3s agents (`worker-1`, `worker-2` and `storage-1`) host the software factory, its operator tools and Joe's apps, such as Grimoire and Home Assistant. ArgoCD reconciles the platform from Git. For a request to `https://factory.jomcgi.dev/`, Cloudflare terminates TLS and sends the request down the factory tunnel. Envoy Gateway enforces Authentik sign-in before it sends the request to a landing page pod.

```mermaid
flowchart LR
  Browser["Operator browser (untrusted)"] -->|HTTPS| CF["Cloudflare TLS termination"]
  subgraph Cluster["Factory home cluster"]
    Tunnel["cloudflared (tunnel credential)"]
    Origin["edge/edge-proxy Service :80"]
    Proxy["Envoy Gateway data plane (OIDC client secrets)"]
    Auth["Authentik"]
    Service["factory-landing Service"]
    Pod["factory-landing pod"]
  end
  CF -->|factory tunnel| Tunnel
  Tunnel -->|"edge/tunnel HTTPRoute"| Origin
  Origin -->|selects| Proxy
  Proxy -->|"gets sign-in pages, exchanges the code"| Auth
  Proxy -->|"factory-landing HTTPRoute on edge/edge"| Service
  Service -->|HTTP 8080| Pod
```

Two [tunnel routes](platform/edge-tunnel/resources/route.yaml) send every published host to the proxy Service. The [landing page route](../factory-landing/chart/templates/httproute.yaml) attaches to the edge Gateway and selects the application Service. The browser also gets the sign-in pages at `factory-auth.jomcgi.dev` through this path.

| Component | Role | Code | Pin | Untrusted input | Credentials held |
| --- | --- | --- | --- | --- | --- |
| k3s | API and embedded etcd | `nodes/` | v1.37.2+k3s1 | API requests | Server token and cluster CA |
| ArgoCD | Applies the state in Git to the cluster | [argocd](platform/argocd/) | [v3.6.7, chart 10.20.12](platform/argocd/chart/Chart.yaml) | Manifests, charts and API requests | Write access to the whole cluster, a pull credential for charts and an OIDC client secret |
| 1Password Connect | Writes vault items into Secrets | [onepassword](platform/onepassword/) | [Connect 1.8.5, operator 1.12.1](platform/onepassword/chart/values-factory.yaml) | `OnePasswordItem` objects | Credentials file of Connect, access token of the vault `k8s-homelab`, and access to all Secrets |
| External Secrets | Mints short-lived GitHub App tokens in `factory-credentials` | [external-secrets](platform/external-secrets/) | [v2.15.0](platform/external-secrets/values.yaml) | Generator objects | Private key of the Dependabot App, and access to all Secrets |
| Cloudflare Tunnel | Publishes edge hostnames through an outbound connection | [factory-edge](platform/factory-edge/), [cfgate](platform/cfgate/) | cloudflared 2026.12.1, [cfgate 0.2.0-alpha.11](platform/cfgate/resources/kustomization.yaml) | Internet traffic | Tunnel token. cfgate also holds a Cloudflare API token for the tunnel and the DNS records of `jomcgi.dev` |
| Envoy | Applies route authentication and forwards requests | [edge](platform/edge/) | Envoy Gateway 1.10.1 | HTTP requests and tokens | Two OIDC client secrets, the OIDC HMAC key and the TLS key of `factory-auth.jomcgi.dev`. The controller can read all Secrets |
| cert-manager | Issues certificates from self-signed Issuers in the cluster | [cert-manager](platform/cert-manager/) | [v1.21.3](platform/cert-manager/chart/Chart.yaml) | `Certificate` objects | CA and TLS keys of its Issuers, and access to all Secrets |
| Cilium | Supplies the pod network, WireGuard and the network policies | [cilium](platform/cilium/) | [1.20.5](platform/cilium/application.yaml) | Pod traffic and policy objects | WireGuard key of each node. The operator can read all Secrets |
| Authentik | Issues tokens and enforces group membership | [authentik](platform/authentik/) | [Chart 2026.11.0](platform/authentik/chart/Chart.yaml), [server 2026.11.1 (digest-pinned)](platform/authentik/chart/values-factory.yaml) | Login requests | Signing keys and client secrets |
| Garage | Replicates workload objects and database archives. A second, one-copy Garage holds Substrate's snapshots | [garage](platform/garage/) | 2.5.0 | S3 requests | RPC secret and admin token of each Garage |
| CloudNativePG | Manages application database clusters | [cloudnative-pg](platform/cloudnative-pg/) | Operator chart 0.30.0 | Cluster specifications | Access to all Secrets. Each database has an archive key of its own |
| Agent Substrate | Runs the sandboxes of agents and Bazel runners | [substrate](platform/substrate/) | 1.1.0. [Fork images](../../docs/forks.md#fork-inventory) replace `ateapi`, `atecontroller`, `atelet` and the workers of some pools | Code and network traffic of each sandbox | CA and signing keys of the egress gateway, pod certificates, actor identities and tokens. Keys of the snapshot bucket, of GHCR and of the GitHub App for the Bazel runners. Read access to the injectable Secrets of each granted atespace |

## Ingress and identity

Both tunnel routes are in the labelled `edge` namespace. Envoy applies a gateway-wide Authentik policy to each route that has no policy of its own. T3, Home Assistant, Grimoire and the broker admin route have their own OIDC policy. Bosun artifacts and Hindsight keep the gateway sign-in and set their own groups. The table below gives the control of each other route. Edge admission policies restrict which namespaces and routes can configure the proxy. Cilium policies grant the proxy egress to each backend.

The gateway-wide policy admits `factory-operators` and `authentik Admins` to the landing page, the runbooks, ArgoCD, Grafana and itsaplan. ArgoCD, Grafana, itsaplan and Home Assistant also have application sign-in. [Identity blueprints](platform/authentik/chart/factory-blueprints/) · [Published hosts](platform/edge-tunnel/resources/route.yaml)

| Route control | State | Scope |
| --- | --- | --- |
| Authentik login | On | Public flow and enrollment paths allow the browser to complete MFA. |
| Gateway OIDC on the Authentik hostname | Off | The gateway redirects browsers here for sign-in. Applying the same redirect on this route would loop. |
| Public Authentik path restrictions | On | Envoy returns 403 for the admin and user interfaces, the initial-setup flow and its executor, the stock user settings flow and its executor, and API v3 outside the permitted prefixes. Operators use a port-forward for setup and administration. [Route and filters](platform/edge/chart/templates/authentik-route.yaml) |
| Authentik client address and scheme headers | On | Envoy replaces the incoming forwarded address with Cloudflare’s client address and sets the scheme to HTTPS after TLS termination. [Header rules](platform/edge/chart/templates/authentik-route.yaml) |
| Kubernetes API JWT and backend TLS | On | On `factory-kube.jomcgi.dev`, Envoy checks the kubectl audience and allowed groups. The API server authenticates the request and applies [RBAC](platform/kube-access/). |
| Scotland connector sign-in | Off | The tunnel publishes the public forecast and MCP route. [Published hosts](platform/edge-tunnel/resources/route.yaml) |
| Scotland connector Worker-subrequest denial | On | The route denies requests matching its same-zone Worker header or cross-zone Worker address rules. These route-specific checks are separate from the client IP detection of the `http` listener. [Factory route policy](../scotland-connector/factory/resources/route.yaml) |
| Scotland connector local rate limits | On | Each Envoy replica maintains separate buckets for the `/v1` path-prefix rule and the exact `/mcp` rule. Within each rule, Envoy matches the text of `CF-Connecting-IP`. Values matching the assistant pattern share 12,000 requests/minute because many users share assistant servers. The distinct-header rule gives 120 requests/minute per value matching the address pattern and explicitly excludes assistant matches. A missing header or a value matching neither selector draws from the shared 120-request/minute fallback. [Factory rate-limit rules](../scotland-connector/factory/resources/route.yaml) |
| GitHub webhook sign-in | Off | Joe's decision (HOME-1096, 2026-12-03). `edge/github-hooks` on `github-hooks.jomcgi.dev` matches only `POST /webhooks/github`; other requests get 404. Its policy denies Worker subrequests, admits only GitHub's `hooks` ranges by `CF-Connecting-IP` and denies everything else. The receiver rejects a delivery without a valid HMAC signature. [Route and policy](platform/edge/chart/templates/github-hooks-route.yaml) · [Review rule](platform/REVIEW.md) |
| T3 access | On | The edge chart configures OIDC and JWT authorization for `authentik Admins` on `edge/t3`. Its backend is `t3/t3-relay`, which reaches the operator node's loopback server through a Unix socket. T3 also requires pairing. `/pair-me` on this route mints the pairing token for the signed-in admin, so the Authentik sign-in alone gives access ([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-2810#comment-41030)). The tunnel publishes `t3.jomcgi.dev`. [T3 route](platform/edge/chart/templates/t3-route.yaml) · [Tunnel host list](platform/edge-tunnel/resources/route.yaml) |
| Bosun artifacts | On | `edge/artifact` admits `authentik Admins` and per-server `discord-<server-id>` groups on `/<server-id>/` at `artifact.jomcgi.dev` (other paths stay admin-only). Its backend is Garage's website endpoint, `garage/garage-web` on 3902, for bucket `bosun-artifacts` only. Every response gets a CSP sandbox without `allow-same-origin`, fetch directives allowing inline content, `'unsafe-eval'`, `https://artifact.jomcgi.dev/_lib/`, `data:` and `blob:`, plus `nosniff`, `no-referrer` and CORP `same-origin`, because agents write the files. Sibling routes `edge/artifact-lib` (`/_lib/` from `bosun-libs`, anonymous, CORP `cross-origin`) and `edge/artifact-share` (`/s/`, anonymous presigned Garage S3 links) are live. [Artifact route](platform/edge/chart/templates/artifact-route.yaml) · [Design](../factory/discord/server-agents.md) |
| Hindsight memory viewer | On | `edge/hindsight` admits `authentik Admins` and per-server `discord-<server-id>` groups on `/<server-id>/` at `hindsight.jomcgi.dev` (other paths stay admin-only). `Exact /` and `/_static/app.css` admit `authentik Admins` and allowlisted `discord-<server-id>` members, with Envoy forwarding the verified scalar `edge_groups` claim in `X-Hindsight-Groups` so `/` lists only servers the caller may access. Its backend is `factory-discord/bosun-hindsight-view:8080`, a read-only viewer backed by `hindsight-discord`. The edge strips `Cookie` and `Authorization` and sets strict CSP (`default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; font-src 'self'; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'`), `nosniff`, `no-referrer`, `X-Frame-Options: DENY` and CORP `same-origin`. [Hindsight route](platform/edge/chart/templates/hindsight-route.yaml) · [Viewer](../factory/discord/hindsightview/) |
| Home Assistant | On | `edge/home-assistant` admits `authentik Admins` and `household` on `home.jomcgi.dev` to `home-assistant/home-assistant:8123`. [Home Assistant route](platform/edge/chart/templates/home-assistant-route.yaml) |
| Grimoire friends lane | On | `edge/grimoire-campaign` on `grimoire.jomcgi.dev` signs in through the Authentik client `grimoire-friends` and routes the browser API prefixes and the app at `/` to `grimoire/grimoire-campaign:8080`. After sign-in, every other `/api` and `/internal` path gets 404 at the edge. `edge/grimoire-campaign-invitation` allows exactly `/join` without sign-in, rate limited. The API checks campaign roles. [Route and policies](platform/edge/chart/templates/grimoire-route.yaml) · [HOME-1841](https://factory-plan.jomcgi.dev/factory/issue/HOME-1841) |
| Broker admin OIDC | On | `edge/codex-admin` sends `factory.jomcgi.dev/admin/codex` to the admin port of `factory/factory-broker`. Its policy admits only `authentik Admins` and forwards the access token, and the broker checks the group again. The deploy value `edge.codexAdminRouteEnabled` turns on the route and the policy together (HOME-828). [Route and policy](../factory/chart/templates/codex-admin-route.yaml) |
| itsaplan agent endpoint block | On | After sign-in, Envoy answers 404 for MCP and for the runner feeds `claim`, `heartbeat`, `events` and `result`. Callers in the cluster use the Service. [Route](../factory/chart/templates/itsaplan-route.yaml) |

**Why.** Publishing one proxy keeps route owners from choosing an unauthenticated origin. Browser redirects work for operator tools, while kubectl needs bearer authentication. Scotland serves public data and the GitHub webhook route accepts signed GitHub deliveries, each by explicit decision. [Tunnel route](platform/edge-tunnel/resources/route.yaml) · [kubectl decision](https://github.com/jomcgi-org/homelab/pull/8237#issuecomment-6975000416) · [Scotland decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-259#comment-3908)

The permanent sentinel route keeps the OAuth2 filter on the listener during application rollouts. The edge chart creates a placeholder OIDC Secret before applying the policy. Authentik’s initializer supplies the client secret.

## State and recovery

```mermaid
flowchart TD
  API[Kubernetes API] -->|stores state| E[Embedded etcd on three servers]
  E -->|every six hours| S[Local etcd snapshots on each server]
  Apps[Factory, Temporal, Authentik and Grimoire] -->|SQL| PG[CloudNativePG instances on node-local volumes]
  PG -->|continuous WAL and daily base backups| Garage[Garage RF=1 on storage-1]
  Objects[Workload objects] -->|S3| Garage
  Snapshots[Substrate actor snapshots] -->|S3| SnapGarage[Snapshot Garage RF=1 on storage-1]
  Substrate[Substrate control plane] -->|SQL| Local[PostgreSQL on one node-local volume]
```

Each server retains 20 etcd snapshots. Recovery of encrypted cluster state also requires the server token.

- **Objects.** Garage runs centralized on `storage-1` (`factory.jomcgi.dev/storage=true`) at `replication_factor = 1` in `consistent` mode with `metadata_fsync = true` and `data_fsync = true` (HOME-2588). While `storage-1` is down, S3 reads and writes (including database WAL archiving) wait until it returns.
- **Databases.** CloudNativePG runs `factory-db`, `temporal-db` and `authentik-pg` with two instances, and [`grimoire`](../grimoire/data/resources/database.yaml) with one. Each database has its own Garage bucket, which keeps the archives of three days.
- **Backup copy.** Losing the whole cluster can take both the databases and these archives. The daily copy to Cloudflare R2 is `staged off`, and it leaves out `grimoire` ([backup mirror](platform/backup-mirror/)).
- **Substrate.** Its database has one volume on one node and no archive. If that volume is lost, its actors, templates and atespaces are lost too.

Substrate's actor snapshots go to a second RF=1 Garage in the `garage-snapshots` namespace on `storage-1`, keeping heavy snapshot writes isolated from durable buckets and off the etcd server disks (HOME-136, HOME-2588). The Bazel runner pool writes almost all snapshots, and its tag refresh Job keeps the last two tags. The one-day lifecycle rule of factory v1 stays on two actor prefixes that no program writes now. The bucket also holds the gVisor fork build that some pools run. [Snapshot store](README.md#snapshot-store) · [Decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-136)

**Why.** On 2026-12-03, Garage's second copy of snapshot writes (about 21 MB/s) and a PostgreSQL replica catch-up saturated one node's NVMe and stalled its kubelet. A second copy protects only against node loss, and a lost object is cheap. The Bazel runner pool can make a new snapshot from its seed image. An ArgoCD sync of Substrate stages the fork build again. A factory turn needs no snapshot, because `factory-artifacts` keeps its CLI session in the main Garage ([session resume](../factory/v2-architecture.md#session-resume)).

**Why.** Three etcd members preserve quorum during one server failure. Database and object replicas protect node-local data, and short archives bound disk usage. [Server configuration](nodes/k3s-config.yaml) · [Three-day archives](https://github.com/jomcgi-org/homelab/commit/76cdec20d6ab2e543604d7a346431b6f43867794)

## Reconciliation and workloads

The [root](root/) delegates to the [platform Application list](platform/kustomization.yaml). Cilium supplies pod networking, WireGuard and default-deny policies. Connect supplies secrets from 1Password. Agent Substrate runs each actor in a gVisor sandbox. One test pool uses microVMs. For Kargo, ArgoCD installs the CRDs, namespaces, roles and network policies, but no workload (`workloads.install: false`). No promotion pipeline exists. [Kargo Application](platform/kargo/application.yaml) · [Factory values](platform/kargo/chart/values-factory.yaml)

Prometheus stores local metrics for Grafana, Alertmanager sends alerts to Discord, and the OpenTelemetry collectors export selected telemetry to Honeycomb.

**Why.** Cilium must supply pod networking before the in-cluster reconciler can run. Bootstrap hands ownership to ArgoCD so Git supplies the desired state after installation. Self-healing is on at both Application levels. Pruning is off at the outer root and deletion protection is on for the child Application, because cascading a root deletion could remove every platform Application. [Root sync policy](factory-root-application.yaml) · [Child protection](root/root-application.yaml) · [Bootstrap](bootstrap-gitops.sh) · [Applications](platform/kustomization.yaml)

## Capacity and priority

Two layers keep the cluster inside its capacity. Layer 1 acts in seconds to minutes and needs no person. Layer 2 (ClusterOperator) finds the cause and asks for a change in Git. Code makes each decision, and no model reads the metrics.

```mermaid
flowchart TD
  subgraph L1["Layer 1: shed load"]
    Prio["Five PriorityClasses"]
    Signal["cluster_pressure_level"]
    Treasury["TreasuryWorkflow"]
    Orch["Orchestrators"]
  end
  subgraph L2["Layer 2: ClusterOperator"]
    Review["Capacity review in review-apply"]
    Incident["cluster-operator-incident pass"]
  end
  Signal -->|limits the budget| Treasury
  Signal -->|defers new work| Orch
  Signal -->|reports pressure| Review
  Signal -->|reports repeated shedding| Incident
  Prio -->|names what gives way| Review
  Review -->|publishes a check and choices| PR["Pull request"]
  Incident -->|files a repair| Coder["Coding agent"]
  Incident -->|files choices| Joe["Joe"]
  Alert["ClusterOperatorBlind alert"] -->|watches| Incident
  Alert -->|notifies| Joe
  Coder -->|opens| PR
```

The scheduler evicts the lowest tier first. [Classes](platform/priority/priority-class.yaml)

| Tier | PriorityClass | Value | Gives way |
| --- | --- | --- | --- |
| 1 | `factory-platform` | 100000 | Never by choice |
| 2 | `factory-control` | 50000 | Never by choice |
| 3 | `workload-standard` | 20000 | Third |
| 4 | `factory-delivery` | 10000 | Second, at level 2 |
| 5 | `factory-elastic` | 1000 | First, at level 1. It evicts no other pod |

Level 1 starts above 85% RAM on one node or above 80% of a bucket quota. Level 2 starts above 92% RAM on one node, above 85% on two nodes, above 90% of a bucket quota, or at DiskPressure. [Runbook](platform/prometheus/resources/rules/cluster-pressure.md)

**Capacity review.** `review-apply` checks each pull request before it publishes the code review. The diff only tells it which files it can skip. It reads the other manifests whole, at the merge base and at the head, and compares the workloads. These changes start the review:

- CPU or memory requests and limits, replicas or an autoscaler, with its bounds and targets
- A priority class, a volume claim, its class or a Garage quota
- A new workload
- A manifest that GitHub cannot show, or a changed capacity line that the review cannot explain

Other pull requests cost no query. The demand uses the full replica count, the maximum of the autoscaler and the Kubernetes default of a request from its limit. Demand that the files do not show is **unknown**, for example a value without its template. An unknown answer never says that the cluster has room.

The review adds the new pods and volumes to the headroom at p95 of the last 24 hours. It reports a pull request that grows while one of these is true:

- A node would use more than 85% of its memory
- No node has free requests for a new pod
- A disk would be above 80%, without the 5% that only root can use, or reports DiskPressure
- A bucket is above 80% of its quota. A pull request that only raises this quota is relief, and passes
- The pressure level is 1 or higher

The report has two to four choices that free the resource that is full. For memory and CPU, they name workloads of Tier 5, 4 and 3 on the same node. For a disk, they name old data and the largest claim of the node. For a bucket, they name old objects. The report says so when the metrics show no candidate. It names no node, because the pull request is public.

| Mode | `v2.review.clusterOperatorEnforce` | Effect |
| --- | --- | --- |
| Observe | `false`, chart default | The `cluster capacity` check is neutral, and a comment has the choices. Errors and missing data block nothing |
| Enforce | `true`, factory deployment | `factory review` waits until the cluster has room, the pull request is smaller, a human approver approves the head, or the maintainer authorship waiver applies |

Enforce fails closed. The worker does not start without Prometheus or the record of the write intents. A failed call is an error that Temporal retries, and no review is published. Unknown demand and missing data of a node, disk or bucket block. A node without complete data never counts as room.

The answer goes to the verdict inside the process, so a check or status of another App with the same name changes nothing. Each check and comment has a write intent in factory-artifacts first, so a retry does not write it twice. A later head without a trigger marks the old comment as superseded.

On 2027-01-01 Joe chose to [enforce both ClusterOperator and Evaluation Integrity](../../docs/agents/evolution.md#learn-without-growing-the-instructions). The counter `factory_v2_capacity_review_prs_total` resets when the pod restarts. GitHub retains the `cluster capacity` checks.

**Incident responder.** The pass runs every 5 minutes. It files one issue for each incident in any 24 hours, and none while that issue is open. The write intent has the time of the last issue, so a restart or midnight does not start the 24 hours again.

| Incident | Trigger | Issue goes to |
| --- | --- | --- |
| `pipeline-stall` | Open work and no finished stage for 15 minutes, or 60 minutes while a coder or reviewer turn runs. Also a task queue that does not move for 15 minutes | Joe, with two to four choices |
| `disk-pressure` | A node reports DiskPressure for 5 minutes | Joe, with two to four choices |
| `repeated-shedding` | Level 2 for 15 minutes, or three steps to level 2 in one hour | Joe, with two to four choices |
| `stuck-pvc` | A claim that a pod uses is Pending for 10 minutes | Coding agent |
| `oom-kill` | A container was OOMKilled in the last hour | Coding agent, or Joe at level 1 or higher |

A stalled pipeline and level 2 both stop coding agents, so a repair issue would wait for the fault that it must repair. These incidents go to Joe.

- **Progress** is a finished stage: a grant, a turn, a review before the push, a published bundle, a CI run, a queue entry or an outcome. Polls such as `CheckDeliveryStatus` do not count. Missing metrics are an error, and not progress.
- **Open work** includes reviews, features and items before their admission. Work that waits for CI or the merge queue counts after 75 minutes. Work that waits for a person does not count, and neither does a time when all providers have no quota.
- **Duration** needs a sample at both ends, so a new series or a gap in the data is no incident.
- **Shedding** counts steps to level 2. Level 1 stops only Tier 5, which is there to give way. No metric counts the pods of Tier 3 or 4 that the scheduler evicts, so the responder does not see a single eviction.

The responder needs the workers that it watches. The `ClusterOperatorBlind` alert comes from Prometheus and needs neither. It fires when no pass succeeds for 30 minutes, when the metrics of the responder disappear, or when an author queue does not move. [Runbook](platform/prometheus/resources/rules/cluster-pressure.md)

**Why.** Layer 1 protects the control plane but hides a cluster that is too small. Layer 2 makes that visible before a merge and after an incident. The review keeps its result outside the findings of the code review, because a stored review must not depend on the load of the cluster.

## Nodes and sandboxing

The [host firewall](nodes/factory-firewall.nft) uses a separate nftables table, `inet factory_fw`, with a default-drop input policy. On the wired interfaces, cluster peers can reach WireGuard and the listed node services. Pods and decrypted WireGuard traffic arrive on Cilium interfaces. Operators reach node-1 over Tailscale. Node bootstrap disables rpcbind.

Three servers run k3s with embedded etcd (quorum tolerates one unavailable server). Two dedicated worker agents (`worker-1`, `worker-2`) join with `factory.jomcgi.dev/agents=true`, and one dedicated storage agent (`storage-1`) joins with `factory.jomcgi.dev/storage=true` and taint `factory.jomcgi.dev/storage=true:PreferNoSchedule` without the agent-pool label. The first server, the operator workstation, has the taint `factory.jomcgi.dev/workstation=true:PreferNoSchedule`. Node bootstrap pins k3s and runsc, configures zram for memory pressure and enables the certificates API used by Substrate. Cilium attaches to the wired interfaces and replaces kube-proxy. The local-path provisioner places volumes on individual nodes. Garage (`garage` and `garage-snapshots`) is centralized on `storage-1` at RF=1 (`HOME-2588`), while CloudNativePG streams to the second instance of each HA database.

The Substrate control plane and atelet run in `ate-system`. Each worker pool runs in a namespace of its own, such as `substrate-coder-v2`, with the label `factory.jomcgi.dev/substrate-workers`. The credential provider restricts each configured atespace to injectable Secrets in its allowed namespace. The rendered manifests and grant list are in [Substrate](platform/substrate/). Substrate keeps actor metadata in its own PostgreSQL and snapshots in the snapshot Garage (bucket `ate-snapshots`, one copy, namespace `garage-snapshots`). garage-init writes the bucket key into `ate-snapshots-rf1-s3`. The two-copy bucket stays for [rollback](README.md#snapshot-store). [Substrate settings](platform/substrate/resources/kustomization.yaml) · [Snapshot bucket](platform/substrate/resources/garage-snapshots.yaml)

**Why.** Workers execute agent-supplied code. gVisor limits their contact with the host kernel. atelet downloads the gVisor release that the SandboxConfig of a pool names, so a pool can change its release without a node change. Only the egress scanner uses the [runsc handler](platform/runtimeclasses/) of the nodes. A grant for each atespace lets the egress gateway inject credentials only for the actors of that atespace. Private GHCR images bypass the shared mirror because peers can serve cached layers without the original pull secret. [Default release](platform/substrate/resources/upstream/sandboxconfig-gvisor.yaml) · [Fork release](platform/substrate/gvisor-fork/sandboxconfig-gvisor-fork.yaml) · [Grant configuration](platform/substrate/resources/credential-provider-policy.yaml) · [Mirror selection](nodes/registries.yaml)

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
| SandboxConfig asset admission | On | The Substrate Application includes `sandboxconfig-assets` with `failurePolicy: Fail` and a `Deny` binding. On create or update of a gVisor or microvm SandboxConfig, every version must supply assets for each advertised architecture so workers have the binaries their runtime needs. The gVisor class requires the `gvisor` tarball. The microvm class requires `cloud-hypervisor`, `virtiofsd`, `kata-kernel` and `kata-image`. [Resource list](platform/substrate/resources/kustomization.yaml) · [Policy and binding](platform/substrate/resources/upstream/sandboxconfig-validation.yaml) |
| Worker isolation and credential grants | On | gVisor isolates actor code. The gateway attests actors, and provider grants select injectable Secrets by namespace and label. [Substrate policies](platform/substrate/resources/) · [Provider grants](platform/substrate/resources/credential-provider-policy.yaml) |
| Worker egress | On | Two cluster-wide Cilium policies let a worker pod reach only the Substrate egress gateway and DNS. [Policy](platform/substrate/resources/network-policy.yaml) |
| Egress scan for secrets | On | On the routes that its policies name, the egress gateway sends each request body to `egress-scan`. The scanner denies a body with a secret, and the gateway denies the request if the scanner fails. [Scanner](platform/substrate/egress-scan/ARCHITECTURE.md) |
| Broker identity and Secret admission | On | The author broker can write only its own grant Secret. The review broker cannot write Secrets. No pod can run as the operator account of the broker. [Admission policies](../factory/chart/templates/broker-admission.yaml) |
| Substrate PostgreSQL client-certificate authentication | On | Bootstrap provisions the PostgreSQL signing CA. The factory overlay enables pod certificates for the owner and read/write clients, whose connection strings require full server verification. For TCP connections the database rejects the postgres superuser and requires a matching client certificate for the two Substrate roles on `atepg`. On startup, PostgreSQL disables the old `factory_reaper` login and drops the role if nothing else needs it. Local socket connections use trust. [CA bootstrap](bootstrap-substrate.sh) · [API server settings](platform/substrate/resources/patches/ate-api-server.yaml) · [Connection strings and access rules](platform/substrate/resources/kustomization.yaml) |
| Garage bucket claim admission | On | Namespace and writer checks constrain who obtains bucket access. [Claim policy](platform/garage/resources/claim-admission.yaml) |
| Pod exclusion from the credential namespace | On | The API server denies Pod creation and updates in `factory-credentials` to keep workload code away from credential roots. The External Secrets Application installs the six admission policies and their Deny bindings. [Application](platform/external-secrets/application.yaml) · [Admission policies](platform/external-secrets/chart/templates/policies.yaml) |
| Generator placement and GitHub token scope | On | GitHub access-token and Webhook generators are confined to `factory-credentials`. GitHub generators may name only the `homelab` repository, with `contents` or `vulnerability_alerts`, and no custom GitHub URL. No SecretStore may use the GitHub provider. |
| Cluster and push Secret admission | On | Admission denies creation and updates of ClusterGenerator, ClusterSecretStore, ClusterExternalSecret, PushSecret and ClusterPushSecret across namespaces to keep credential distribution within the namespaced pull model. |
| Named Secret reads | On | In `factory-credentials`, a Role granting Secret access must specify resource names and grant only `get`, so each consumer can read its assigned Secret. [Credential design](platform/external-secrets/README.md) |
| Chart content checks | On | For deploy targets with `content_rules = True`, the Helm template test checks the render for digest pins, namespace scope (with named exceptions), host access and node-address Services. The coverage test checks application opt-ins against the factory kustomization. These are build-time checks. [Helm macro](../../bazel/helm/app.bzl) · [Coverage target](../../bazel/helm/content_rules/BUILD) |
| Pod Security | On | A namespace without a label gets the baseline profile, unless the defaults exempt it. `factory` and `factory-discord` use that profile. A build-time check requires the restricted profile for each application on its list that has a namespace of its own. A namespace that needs more privilege has a label and its reason in Git. Worker namespaces do, because a gVisor worker needs `SYS_ADMIN` and `NET_ADMIN`. [Defaults](nodes/pod-security.yaml) · [Build-time check](../../bazel/helm/content_rules/coverage_test.py) |

## Direction

| Direction | Tracks | State |
| --- | --- | --- |
| Introduce factory promotion pipelines with their first Warehouse | [HOME-116](https://factory-plan.jomcgi.dev/factory/issue/HOME-116) | Designed |
| Escrow Authentik secrets and drill an isolated restore | [HOME-87](https://factory-plan.jomcgi.dev/factory/issue/HOME-87) | Designed |
| Keep a copy of the backups and of the server token outside the cluster | [HOME-129](https://factory-plan.jomcgi.dev/factory/issue/HOME-129), [HOME-2103](https://factory-plan.jomcgi.dev/factory/issue/HOME-2103) and CLUS-5 in the [cluster inventory](INVARIANTS.yaml) | [Mirror](platform/backup-mirror/chart/values.yaml) staged off. The token copy is designed |
| Fork scanner actors from a per-worker gVisor seed, as the coder, reviewer and code runner pools do. Joe deferred this step on 2026-11-24 | [Decision 9](platform/substrate/egress-scan/ARCHITECTURE.md#decided) | Designed |

## Decision history

| Decision | Date | Record |
| --- | --- | --- |
| Use the rebuilt home nodes for the factory with Authentik sign-in and replicated Garage storage | November 2026 | [Factory cluster checklist #7817](https://github.com/jomcgi-org/homelab/issues/7817) |
| Use short-lived service account tokens for local node-1 operator sessions with the existing session RBAC | 2026-11-21 | [HOME-710](https://factory-plan.jomcgi.dev/factory/issue/HOME-710#comment-9315) |
| Keep Substrate snapshots in a one-copy Garage with a one-day expiry. Other buckets keep two copies | 2026-12-03 | [HOME-136](https://factory-plan.jomcgi.dev/factory/issue/HOME-136) |
| Run agent workloads (workers, snapshot Garage) only on labelled agent nodes, off the operator workstation node. `atelet` later returned to all nodes (HOME-1516) so `DeleteActor` can terminate actors on any node. The reviewer pool of factory v1 only preferred these nodes (HOME-1659). Each pool of factory v2 requires them | 2026-12-03 | Joe's request in a session, no comment link; [Agent nodes](README.md#agent-nodes) |
| Use five priority tiers and a pressure signal. Add a capacity review that only observes for its first 10 pull requests, and an incident responder | 2026-12-31 | [HOME-2903](https://factory-plan.jomcgi.dev/factory/issue/HOME-2903) |

See [Platform architecture §1, Cluster](platform/ARCHITECTURE.md#1-cluster) for how the factory cluster reconciles workloads, and the [agent reference](../../docs/agents/reference.md) for the operator documentation index.
