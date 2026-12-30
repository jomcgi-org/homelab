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
| [`deploy/resources/`](deploy/resources/kustomization.yaml) | Certificates, Secrets and the Job that fills them, RBAC, `session-mesh-cgroup-collector`, network policy and the ReferenceGrant |
| [`deploy/onepassword/`](deploy/onepassword/Chart.yaml) | Image pull Secret from 1Password |
| [`homelab/ate-bridge`](homelab/ate-bridge/chart/values.yaml) | Helm chart deploying upstream `ate-mesh-substrate-adapter` (`RuntimeService`, `ProvisionerService`, wake demand, compute ingest) |
| [`homelab/broker-meter`](homelab/broker-meter/main.go) | `MeterService` for the `factory_v2` ledger and `InfraUsage` rollups |

## Operate

### Change the ate-mesh version

1. Release the change in `jomcgi-org/ate-mesh`. The release publishes the chart, the images and the Go module under one version.
2. Set `targetRevision` in `deploy/application.yaml`. If the chart gives a value a new name or type, change the value in the same commit.
3. If the `mesh.v1` contract changed, run `go get github.com/jomcgi-org/ate-mesh@v<version>` and `go mod tidy`.
4. After the merge, check that the `session-mesh` Application is `Healthy` and that three replicas are ready.

To roll back, lower `targetRevision` through a PR.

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
