# Platform

Shared components of the home cluster. Most directories hold one component's
Argo CD Application (`application.yaml`, `kustomization.yaml`), its cluster
resources (`resources/`) and, for a first-party chart, the chart (`chart/`).
[kustomization.yaml](kustomization.yaml) lists every Application the root
syncs, including the services outside this directory. Current state and
decisions are in [ARCHITECTURE.md](ARCHITECTURE.md). The hub cleanup removed
the STPA model of CI and the supply chain, and [STPA.md](STPA.md) names the
procedure for a new one.

## GitOps and identity

| Component | Purpose |
| --- | --- |
| [argocd](argocd/) | Reconciles the cluster from Git. Its root is `projects/home-cluster/root/`, which syncs `projects/home-cluster/`. |
| [kargo](kargo/) | CRDs, roles and network policies of Kargo (`workloads.install: false`). No controller pod or pipeline exists (HOME-116). |
| [renovate](renovate/) | CronJobs that update dependencies each hour and the apko locks each week. |
| [authentik](authentik/) | Identity provider at `factory-auth.jomcgi.dev`. Providers and applications are blueprints in `chart/factory-blueprints/`. |
| [kube-access](kube-access/) | RBAC for kubectl through Authentik at `factory-kube.jomcgi.dev`. |
| [onepassword](onepassword/) | 1Password Connect and operator. Every `OnePasswordItem` reconciles through it. |
| [external-secrets](external-secrets/) | Short-lived credential operator and the isolated `factory-credentials` namespace. |
| [barman-cloud](barman-cloud/) | CloudNativePG backup plugin and its operator network policy. |
| [cert-manager](cert-manager/) | Certificates from self-signed Issuers, for the barman-cloud plugin and the internal listener of `factory-auth.jomcgi.dev`. |

## Network and edge

| Component | Purpose |
| --- | --- |
| [cilium](cilium/) | CNI, kube-proxy replacement and policy engine. `bootstrap-gitops.sh` installs it first. |
| [network-policy](network-policy/) | Cluster-wide default-deny baseline and per-namespace allowlists. |
| [cfgate](cfgate/) | Cloudflare tunnel and DNS lifecycle from Gateway API resources. |
| [factory-edge](factory-edge/) | The cluster's Cloudflare Tunnel, its Gateway and DNS. |
| [edge](edge/) | Envoy Gateway. A published route signs in through Authentik unless Joe names an exception ([route controls](../ARCHITECTURE.md#ingress-and-identity)). |
| [edge-admission](edge-admission/) | Admission policies that guard the edge in every namespace. |
| [edge-tunnel](edge-tunnel/) | Publishes the edge hostnames. Deployed last, removed first. |
| [t3](t3/) | Relays authenticated admin browser traffic to the T3 socket on the operator node. See [T3 browser access](../README.md#t3-browser-access). |
| [t3-ate](t3-ate/) | Connects T3 Code sessions on the operator node to Temporal workflows and `ate.dev` actors of the factory, through a Unix socket on the host. See [architecture](t3-ate/ARCHITECTURE.md). |

## Runtime and storage

| Component | Purpose |
| --- | --- |
| [substrate](substrate/) | Agent Substrate control plane. `bootstrap-substrate.sh` creates its key material. |
| [runtimeclasses](runtimeclasses/) | gVisor RuntimeClass for the runsc handler that `install-node.sh` installs. |
| [kube-system-defaults](kube-system-defaults/) | Default requests for kube-system pods that set none, and settings of CoreDNS. |
| [priority](priority/) | Five PriorityClasses for platform services, factory control, apps, delivery and elastic work. |
| [pod-host-access](pod-host-access/) | Warns and audits when a pod requests host access or privilege, or names an image without a digest. |
| [cloudnative-pg](cloudnative-pg/) | PostgreSQL operator. Every PostgreSQL database except that of Agent Substrate is a CNPG `Cluster`. |
| [garage](garage/) | Single-node RF=1 S3 object store on `storage-1` (`garage` for workload buckets and WAL archives, plus a separate `garage-snapshots` instance for Substrate snapshots; `HOME-2588`). |
| [backup-mirror](backup-mirror/) | Daily encrypted copy of four Garage backup buckets to a private Cloudflare R2 bucket. `staged off`: Joe creates the bucket and its key, and a reviewed PR then turns the mirror on. |
| [nativelink](nativelink/) | NativeLink v1.10.3 Bazel RBE CAS (16 GiB LZ4 LRU cap), Action Cache (1 GiB cap) and Ubuntu 22.04 workers on agent nodes (HOME-2495). |

## Observability

| Component | Purpose |
| --- | --- |
| [otel-collector](otel-collector/) | Sends metrics of the nodes, Cilium and the API server, warning logs, audit events, cluster events and the traces of three services to Honeycomb. |
| [prometheus](prometheus/) | Prometheus, Alertmanager, kube-state-metrics, the Pushgateway, the exporters and the alert relay. |
| [prometheus-adapter](prometheus-adapter/) | External Metrics API for worker pool autoscaling. See [Worker pool autoscaling](../../factory/ARCHITECTURE.md#worker-pool-autoscaling). |
| [grafana](grafana/) | Grafana at `factory-grafana.jomcgi.dev`. |
| [image-audit](image-audit/) | Checks rendered platform workloads for digest-pinned images. |
