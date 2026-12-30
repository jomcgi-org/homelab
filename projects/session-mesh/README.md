# Session mesh

This directory deploys [`jomcgi-org/ate-mesh`](https://github.com/jomcgi-org/ate-mesh) on the homelab cluster and connects it to Agent Substrate and the spend ledger.
The control plane, the `mesh.v1` contracts, the Envoy module, the Helm chart, the benchmarks and the TLA+ models live in that repository.

```mermaid
flowchart LR
  Agent["Agents"] -- "Remote MCP" --> Mesh["ate-mesh (3 replicas)"]
  Browser["Browsers"] -- "edge" --> Mesh
  Broker["factory-broker"] -- "admit / settle" --> Mesh
  Collector["cgroup-collector (ate-system)"] -- "HTTPS :8443" --> Bridge
  Mesh -- "mesh.v1, mTLS" --> Bridge["ate-bridge"]
  Mesh -- "mesh.v1, TLS" --> Meter["broker-meter"]
  Bridge -- "InfraUsage, TLS" --> Meter
  Bridge --> Substrate["Agent Substrate"]
  Meter --> DB[("factory_v2 ledger")]
```

[ARCHITECTURE.md](ARCHITECTURE.md) holds the components, the trust boundaries and the decision history.

## Layout

| Path | Contents |
| --- | --- |
| [`deploy/application.yaml`](deploy/application.yaml) | Argo CD Application: the version of the `ate-mesh` chart, its values and the zone policy |
| [`deploy/resources/`](deploy/resources/kustomization.yaml) | Certificates, Secrets and the Job that fills them, RBAC, network policies and the ReferenceGrant |
| [`deploy/onepassword/`](deploy/onepassword/Chart.yaml) | Image pull Secret from 1Password |
| [`homelab/ate-bridge`](homelab/ate-bridge/deploy/application.yaml) | Argo CD Application: the version and values of the upstream `ate-mesh-substrate-adapter` chart (`RuntimeService`, `ProvisionerService`, wake demand, compute ingest and `session-mesh-cgroup-collector`) |
| [`homelab/broker-meter`](homelab/broker-meter/main.go) | `MeterService` for the `factory_v2` ledger and `InfraUsage` rollups |

## Operate

### Change the ate-mesh version

1. Release the change in `jomcgi-org/ate-mesh`. The release publishes the charts, the images and the Go module under one version.
2. Set `targetRevision` in `deploy/application.yaml` and in `homelab/ate-bridge/deploy/application.yaml`. If a chart gives a value a new name or type, change the value in the same commit.
3. If the `mesh.v1` contract changed, run `go get github.com/jomcgi-org/ate-mesh@v<version>` and `go mod tidy`.
4. After the merge, check that the `session-mesh` and `session-mesh-ate-bridge` Applications are `Healthy`, that three replicas of the mesh are ready, and that each agent node has a ready `session-mesh-cgroup-collector` pod.

To roll back, lower each `targetRevision` through a PR. The `ate-mesh-substrate-adapter` chart starts at `0.4.0`.

### Change the policy

Edit `policy.tenants.homelab` in `deploy/application.yaml`. Read [REVIEW.md](REVIEW.md) first, because it lists the edges that must not exist.
The [`ate-mesh` deployment guide](https://github.com/jomcgi-org/ate-mesh/blob/main/docs/deploy.md) explains `mesh explain`, key rotation and each chart value.

### Test

```bash
ci test -- //projects/session-mesh/deploy:deploy_test //projects/session-mesh/homelab/...
```

Or run locally with `python3 -m pytest projects/session-mesh/deploy/deploy_test.py` and `go test ./projects/session-mesh/homelab/...`.

## Alerts

[`session-mesh.md`](../home-cluster/platform/prometheus/resources/rules/session-mesh.md) describes the alerts. Each alert has a runbook in Grafana.
