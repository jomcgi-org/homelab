# Platform architecture

The software factory runs on the three k3s servers of the factory home cluster. It includes Temporal, Agent Substrate and the itsaplan issue tracker. ArgoCD reconciles the platform and workloads from Git. The GKE hub is scaled to zero and retired (HOME-262). The [`hub-final`](https://github.com/jomcgi-org/homelab/tree/hub-final) tag keeps its configuration.

```mermaid
flowchart LR
  user["Internet caller (untrusted)"] -->|HTTPS| cf[Cloudflare]
  fr[factory-root] -->|reads| git["GitHub main"]
  subgraph home["Factory home cluster"]
    fr -->|"syncs root/"| factory[factory] -->|"syncs kustomization.yaml"| ft["Platform and service Applications"]
    cf -->|factory tunnel| fc["cloudflared (tunnel token)"] -->|HTTP| fe[Envoy Gateway] -->|HTTP| fw[Factory services]
    fe -->|OIDC| auth[Factory Authentik]
  end
```

| Component | Role | Code | Pin | Untrusted input | Credentials held |
| --- | --- | --- | --- | --- | --- |
| Factory ArgoCD | Reconciles factory Applications | [Parent](../factory-root-application.yaml) | [Component table](../ARCHITECTURE.md) of the cluster page | Manifests and charts | Write access to the whole cluster, a pull credential for charts and an OIDC client secret |
| Factory ingress | Publishes factory hostnames and routes requests | [factory-edge](factory-edge/), [cfgate](cfgate/), [edge](edge/) | [Component table](../ARCHITECTURE.md) of the cluster page | HTTP requests and identity tokens | Tunnel token and a Cloudflare API token. OIDC client secrets, HMAC key and internal TLS key of Envoy |

## 1. Cluster

The bootstrap parent watches a directory containing the root Application. A change to the root can therefore sync even if its previous configuration pointed at the wrong tree. The root reconciles the [list of Applications](kustomization.yaml). One of them, [software-factory](../../factory/deploy/application.yaml), deploys Temporal, the workers of factory v2, the credential brokers and itsaplan. The list also has the other services, such as Bosun, Hindsight, Grimoire and the operator landing page. Node bootstrap, ingress routes, pins and recovery procedures live with that cluster. [Factory root](../kustomization.yaml) · [Factory cluster guide](../README.md)

See the [factory cluster architecture](../ARCHITECTURE.md) for the Cloudflare-to-pod request path and the layout of etcd, Garage and database backups.

## 2. Ingress and traffic

cfgate reconciles the factory tunnel and DNS records. Envoy in the edge namespace signs browsers in through the factory's own Authentik, unless Joe names an exception. The Kubernetes API route checks a bearer token, and the API server applies RBAC. [Factory ingress and route inventory](../ARCHITECTURE.md#ingress-and-identity)

## 3. Network and CNI

The cluster bootstraps its own Cilium installation and reconciles a default-deny baseline and namespace allowlists from Git. [Factory network policies](network-policy/)

## 4. GitOps and delivery

CI writes the published OCI chart version to the [software-factory Application](../../factory/deploy/application.yaml), and ArgoCD syncs that revision. The Kargo Application installs no workload (`workloads.install: false`), so no controller pod runs. On a new cluster, [`bootstrap-gitops.sh`](../bootstrap-gitops.sh) installs Cilium, 1Password Connect and ArgoCD first, and ArgoCD then reconciles the rest of the tree. Agent Substrate starts after an operator runs [`bootstrap-substrate.sh`](../bootstrap-substrate.sh), which makes its keys. [Factory bootstrap](../README.md#bootstrap-and-rebuild) · [Factory Kargo](kargo/)

## 5. Storage

CloudNativePG manages the factory, Temporal, Authentik and [Grimoire](../../grimoire/data/resources/database.yaml) databases. The primary Garage stores workload objects and PostgreSQL archives with two copies on the home nodes, so those archives share the cluster's failure domain. A second, one-copy snapshot Garage (`garage-snapshots`) on agent nodes stores Substrate actor snapshots and gVisor builds. [NativeLink](nativelink/) runs a disk-bounded Bazel RBE CAS (16 GiB LZ4), Action Cache (1 GiB) and Ubuntu 22.04 worker pool on agent nodes under Cilium default-deny. [Factory storage and recovery](../ARCHITECTURE.md#state-and-recovery)

## 6. Scheduling and capacity

Services run on all three servers. The sandboxes of agents run in worker pools on the two [agent nodes](../README.md#agent-nodes) only. [Factory node inventory](../ARCHITECTURE.md#nodes-and-sandboxing)

## 7. Observability

The collector tags telemetry with the factory cluster name, and operators use Grafana to query Prometheus. [Factory monitoring](./)

## 8. Security and policy

The factory has its own Authentik and 1Password installations. Its admission policies restrict who can expose routes and where edge resources can be created. [Factory edge policies](edge-admission/) · [Factory identity and bootstrap secrets](../README.md)

## 9. Maintenance automation

The factory runs Renovate each hour and the apko lock job each week, both under the factory Renovate App. [Factory maintenance](renovate/)

## Direction

The [repository direction table](../../../README.md#today-and-direction) records the deployment and identity decisions for these HOME issues.

| Direction | Tracks | State |
| --- | --- | --- |
| Introduce Kargo promotion for factory applications and close the corresponding HOME issue on verified Freight. Bootstrap controllers stay on ArgoCD | [HOME-116](https://factory-plan.jomcgi.dev/factory/issue/HOME-116) | Designed |
| Give each factory workload a SPIFFE identity for pod-to-pod authentication. Temporal, the push guard and the Substrate router accept these identities already ([identities](../../factory/ARCHITECTURE.md#identities)) | [HOME-254](https://factory-plan.jomcgi.dev/factory/issue/HOME-254) | Designed |

## Decision history

Earlier platform decisions, including the choice of hub node pools and promotion model, are indexed in the [previous ADR table](https://github.com/jomcgi-org/homelab/blob/3e0f7bd85f4f6f7ce4af1a483c8d75d26ea6b1ff/projects/platform/ARCHITECTURE.md#decision-history).

| Decision | Date | Record |
| --- | --- | --- |
| Retire the former home Longhorn installation that provided replicated block storage | 2026-10-10 | [Former longhorn configuration](https://github.com/jomcgi-org/homelab/tree/b8582e5d2b9858c8b4e86d4fabdf8e4ddff894ae/projects/platform/longhorn) · [Retirement](https://github.com/jomcgi-org/homelab/issues/6914) |
| Retire KEDA on the former home cluster. It had no ScaledObjects or ScaledJobs | 2026-10-10 | [Former keda configuration](https://github.com/jomcgi-org/homelab/tree/b8582e5d2b9858c8b4e86d4fabdf8e4ddff894ae/projects/platform/keda) · [Retirement](https://github.com/jomcgi-org/homelab/issues/6914) |
| Retire the GPU operator that managed the driver on the former home's RTX 4090 node | 2026-10-10 | [Former nvidia-gpu-operator configuration](https://github.com/jomcgi-org/homelab/tree/b8582e5d2b9858c8b4e86d4fabdf8e4ddff894ae/projects/platform/nvidia-gpu-operator) · [Retirement](https://github.com/jomcgi-org/homelab/issues/6914) |
| Retire the former home's node-traffic-shaper. Cilium’s tcx attachment processed ingress before the CAKE filter could shape it | 2026-10-10 | [Former node-traffic-shaper configuration](https://github.com/jomcgi-org/homelab/tree/b8582e5d2b9858c8b4e86d4fabdf8e4ddff894ae/projects/platform/node-traffic-shaper) · [Retirement](https://github.com/jomcgi-org/homelab/issues/6914) |
| Retire the former home Cilium chart that replaced Linkerd and provided policy enforcement, WireGuard encryption and Hubble flow logs | 2026-10-10 | [Former cilium configuration](https://github.com/jomcgi-org/homelab/tree/b8582e5d2b9858c8b4e86d4fabdf8e4ddff894ae/projects/platform/cilium) · [Retirement](https://github.com/jomcgi-org/homelab/issues/6914) |
| Retire the generated GitOps root of the former home cluster, then at `projects/home-cluster/`. No live cluster ran that configuration after #4964 and #5485 closed. The current tree took the path on 2026-11-30 | 2026-10-10 | [Former home root](https://github.com/jomcgi-org/homelab/tree/b8582e5d2b9858c8b4e86d4fabdf8e4ddff894ae/projects/home-cluster) · [Retirement](https://github.com/jomcgi-org/homelab/issues/6914) |
| Retire the former home OpenTelemetry Operator chart. It is deployed nowhere, and Kyverno's OTel environment-variable injection is off | 2026-10-10 | [Former opentelemetry-operator configuration](https://github.com/jomcgi-org/homelab/tree/b8582e5d2b9858c8b4e86d4fabdf8e4ddff894ae/projects/platform/opentelemetry-operator) · [Retirement](https://github.com/jomcgi-org/homelab/issues/6914) |
| Retire the former home's nightly dev-database refresh. The hub has no dev lane | 2026-10-10 | [Former dev refresh workflow](https://github.com/jomcgi-org/homelab/blob/b8582e5d2b9858c8b4e86d4fabdf8e4ddff894ae/projects/monolith/chart/templates/cnpg-dev-refresh-cronworkflow.yaml) · [Retirement](https://github.com/jomcgi-org/homelab/issues/6914) |
| Bootstrap the factory on the rebuilt home nodes with its own GitOps root | 2026-11-13 | [Factory cluster decision](https://github.com/jomcgi-org/homelab/issues/7817) |
| Describe both clusters as they run today. The template fit and the hub-claim check are accepted as reviewed, with no further audit | 2026-11-18 | [Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-268#comment-3938) |
| Retire the GKE hub. Tag `hub-final` keeps its configuration, and its data stays in snapshots | 2026-11-25 | [HOME-262](https://factory-plan.jomcgi.dev/factory/issue/HOME-262) |
| Deploy NativeLink v1.10.3 RBE with a 16 GiB CAS / 1 GiB AC LRU cap and opt-in `--config=nativelink` Bazel profile on agent nodes | 2026-12-19 | [HOME-2495](https://factory-plan.jomcgi.dev/factory/issue/HOME-2495#comment-35641) |
