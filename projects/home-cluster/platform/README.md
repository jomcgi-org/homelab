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
| [kargo](kargo/) | Promotion CRDs only (`workloads.install: false`). No controller pods or pipelines run yet (HOME-116). |
| [renovate](renovate/) | Daily dependency updates and weekly apko lock maintenance as CronJobs. |
| [authentik](authentik/) | Identity provider at `factory-auth.jomcgi.dev`. Providers and applications are blueprints in `chart/factory-blueprints/`. |
| [kube-access](kube-access/) | RBAC for kubectl through Authentik at `factory-kube.jomcgi.dev`. |
| [onepassword](onepassword/) | 1Password Connect and operator. Every `OnePasswordItem` reconciles through it. |
| [external-secrets](external-secrets/) | Short-lived credential operator and the isolated `factory-credentials` namespace. |
| [barman-cloud](barman-cloud/) | CloudNativePG backup plugin and its operator network policy. |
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
| [t3-ate](t3-ate/) | Translates local T3 Code ACP sessions on the operator node to allowlisted `kagent` Agents and `ate.dev` actors over a host-proxied Unix socket. See [architecture](t3-ate/ARCHITECTURE.md). |

## Runtime and storage

| Component | Purpose |
| --- | --- |
| [substrate](substrate/) | Agent Substrate control plane. `bootstrap-substrate.sh` creates its key material. |
| [runtimeclasses](runtimeclasses/) | gVisor RuntimeClass for the runsc handler that `install-node.sh` installs. |
| [kube-system-defaults](kube-system-defaults/) | Default requests for kube-system pods that set none. |
| [priority](priority/) | The factory-platform PriorityClass. |
| [pod-host-access](pod-host-access/) | Warns and audits when a pod requests host access or privilege, or names an image without a digest. |
| [cloudnative-pg](cloudnative-pg/) | Postgres operator. Every database is a CNPG `Cluster`. |
| [garage](garage/) | S3 object store with two copies per object for workload buckets and WAL archives, plus a separate one-copy (`replication_factor = 1`) snapshot Garage in `garage-snapshots` on agent nodes. |
| [backup-mirror](backup-mirror/) | Daily copy-only mirror of the four platform Garage backup buckets into a private Cloudflare R2 bucket. |
| [nativelink](nativelink/) | NativeLink v1.10.3 Bazel RBE CAS (16 GiB LZ4 LRU cap), Action Cache (1 GiB cap) and Ubuntu 22.04 workers on agent nodes (HOME-2495). |

## Observability

| Component | Purpose |
| --- | --- |
| [otel-collector](otel-collector/) | Node, Cilium and API server metrics, warning logs and events to Honeycomb. |
| [prometheus](prometheus/) | Prometheus and kube-state-metrics. |
| [prometheus-adapter](prometheus-adapter/) | External Metrics API for worker pool autoscaling. See [Worker pool autoscaling](../../factory/ARCHITECTURE.md#worker-pool-autoscaling). |
| [grafana](grafana/) | Grafana at `factory-grafana.jomcgi.dev`. |
| [image-audit](image-audit/) | Checks rendered platform workloads for digest-pinned images. |

### Verify restricted Pod Security after reconciliation

After the platform and affected Applications sync the merged revision, run the
following for each of capacity-forecast, factory-landing, factory-public,
grimoire, hikes, jomcgi-site-dev, jomcgi-site-prod and stars-forecast. Include
any additional namespace newly labeled by the merge. Set `ns` to the namespace.

```bash
kubectl get namespace "$ns" -o json | jq -e '.metadata.labels |
  .["pod-security.kubernetes.io/enforce"] == "restricted" and
  .["pod-security.kubernetes.io/enforce-version"] == "latest"'
date -u +%FT%TZ
kubectl -n "$ns" get cronjobs -o json | jq -r '.items[] |
  select(.spec.suspend != true) | [.metadata.name, .metadata.uid, .spec.schedule] | @tsv'
```

Record the label observation time. List namespaces with an empty CronJob result
separately. For each active schedule, watch Jobs and Pods before its next tick
so short-lived Pods are captured.

```bash
kubectl -n "$ns" get jobs -w -o custom-columns='JOB:.metadata.name,UID:.metadata.uid,OWNER:.metadata.ownerReferences[*].uid,SCHEDULED:.metadata.annotations.batch\.kubernetes\.io/cronjob-scheduled-timestamp'
# In a second terminal:
kubectl -n "$ns" get pods -w -o custom-columns='POD:.metadata.name,OWNER:.metadata.ownerReferences[*].uid,PHASE:.status.phase'
```

Match the next scheduled timestamp after label verification and the CronJob UID
to the Job, then match that Job UID to a Running or Succeeded Pod. Record the
namespace, CronJob, Job, Pod and UTC observation time. Keep missing starts
pending and inspect Job events for admission failures.

### Roll back capacity-forecast namespace labels

Before rollout, save the four current label values (an empty object means all
four are absent). If the namespace has yet to be created, save `{}` instead.

```bash
kubectl get namespace capacity-forecast -o json | jq '.metadata.labels // {} |
  with_entries(select(.key | test("^pod-security\\.kubernetes\\.io/(enforce|enforce-version|warn|audit)$")))' > capacity-forecast-labels.json
```

After the parent Application syncs the revert, confirm the capacity-forecast
Application no longer declares `managedNamespaceMetadata`. The namespace
persists and Argo CD leaves its existing labels in place. Restore the saved
values, removing any of the four keys absent before rollout.

```bash
patch=$(jq -ce '{metadata:{labels:({"pod-security.kubernetes.io/enforce":null,
  "pod-security.kubernetes.io/enforce-version":null,"pod-security.kubernetes.io/warn":null,
  "pod-security.kubernetes.io/audit":null} + .)}}' capacity-forecast-labels.json) &&
  kubectl patch namespace capacity-forecast --type=merge -p "$patch"
kubectl get namespace capacity-forecast --show-labels
```
