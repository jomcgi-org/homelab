# Platform

Shared components of the home cluster. Each directory holds one component's
Argo CD Application (`application.yaml`, `kustomization.yaml`), its cluster
resources (`resources/`) and, for a first-party chart, the chart (`chart/`).
[kustomization.yaml](kustomization.yaml) lists every Application the root
syncs, including the services outside this directory. Current state and
decisions are in [ARCHITECTURE.md](ARCHITECTURE.md). The CI and supply chain
security model is [STPA.md](STPA.md) (stale; regenerate before use).

## GitOps and identity

| Component | Purpose |
| --- | --- |
| [argocd](argocd/) | Reconciles the cluster from Git. Its root is `projects/home-cluster/root/`, which syncs `projects/home-cluster/`. |
| [kargo](kargo/) | Promotion controller. No pipelines yet (HOME-116). |
| [renovate](renovate/) | Daily dependency updates and weekly apko lock maintenance as CronJobs. |
| [authentik](authentik/) | Identity provider at `factory-auth.jomcgi.dev`. Providers and applications are blueprints in `chart/factory-blueprints/`. |
| [kube-access](kube-access/) | RBAC for kubectl through Authentik at `factory-kube.jomcgi.dev`. |
| [onepassword](onepassword/) | 1Password Connect and operator. Every `OnePasswordItem` reconciles through it. |
| [external-secrets](external-secrets/) | Short-lived credential operator and the isolated `factory-credentials` namespace. |
| [cert-manager](cert-manager/) | Certificates from self-signed Issuers, such as Kargo's webhook certificate. |

## Network and edge

| Component | Purpose |
| --- | --- |
| [cilium](cilium/) | CNI, kube-proxy replacement and policy engine. `bootstrap-gitops.sh` installs it first. |
| [network-policy](network-policy/) | Cluster-wide default-deny baseline and per-namespace allowlists. |
| [cfgate](cfgate/) | Cloudflare tunnel and DNS lifecycle from Gateway API resources. |
| [factory-edge](factory-edge/) | The cluster's Cloudflare Tunnel, its Gateway and DNS. |
| [edge](edge/) | Envoy Gateway. Every published route signs in through Authentik. |
| [edge-admission](edge-admission/) | Admission policies that guard the edge in every namespace. |
| [edge-tunnel](edge-tunnel/) | Publishes the edge hostnames. Deployed last, removed first. |
| [t3](t3/) | Relays authenticated admin browser traffic to the T3 socket on the operator node. See [T3 browser access](../README.md#t3-browser-access). |

## Runtime and storage

| Component | Purpose |
| --- | --- |
| [substrate](substrate/) | Agent Substrate control plane. `bootstrap-substrate.sh` creates its key material. |
| [runtimeclasses](runtimeclasses/) | gVisor RuntimeClass for the runsc handler that `install-node.sh` installs. |
| [kube-system-defaults](kube-system-defaults/) | Default requests for kube-system pods that set none. |
| [priority](priority/) | The factory-platform PriorityClass. |
| [pod-host-access](pod-host-access/) | Warns and audits when application pods request host access or privilege. |
| [cloudnative-pg](cloudnative-pg/) | Postgres operator. Every database is a CNPG `Cluster`. |
| [garage](garage/) | S3 object store with two copies per object. Workload buckets and WAL archives. |

## Observability

| Component | Purpose |
| --- | --- |
| [otel-collector](otel-collector/) | Node, Cilium and API server metrics, warning logs and events to Honeycomb. |
| [prometheus](prometheus/) | Prometheus and kube-state-metrics. |
| [prometheus-adapter](prometheus-adapter/) | External Metrics API for worker pool autoscaling. See [Worker pool autoscaling](../../factory/ARCHITECTURE.md#worker-pool-autoscaling). |
| [grafana](grafana/) | Grafana at `factory-grafana.jomcgi.dev`. |
| [image-audit](image-audit/) | Checks rendered platform workloads for digest-pinned images. |
