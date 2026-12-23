# Argo CD

The factory cluster's `argocd` Application
([application.yaml](../application.yaml)) consumes
`values.yaml` and `values-factory.yaml`. The UI is at
`factory-argocd.jomcgi.dev` behind Authentik OIDC. The hub overlay left with
the hub (HOME-262); the `hub-final` tag keeps it.

## Version

`Chart.yaml` pins the chart. `values-factory.yaml` pins the image that runs, and
overrides `values.yaml` and the chart's default. The CRDs come from the chart,
and server-side apply avoids the size limit of the client-side annotation.
Renovate proposes the next versions.

- **Status replay.** Argo CD 3.1.8 could copy an old `status` into a child
  Application when its parent synced. On 2026-10-29 a child finished at
  06:40:14 UTC, and three seconds later its parent set it back to `Running`.
  Upstream [fix #28201](https://github.com/argoproj/argo-cd/pull/28201) stops
  this. Use no version without that fix.
- **Server-side diff.** Since 3.6, Argo CD compares an Application that has
  `ServerSideApply=true` through a server-side dry run. A kept Job with a
  changed template then stops the Application
  ([runbook](../../../../../docs/runbooks/argocd-outofsync.md)).
- **Sync options.** Argo CD reads them from the operation, not from the
  Application. The admission policy `argocd-sync-options` refuses an operation
  that loses `ServerSideApply=true` or `RespectIgnoreDifferences=true` of its
  Application ([runbook](../../../../../docs/runbooks/argocd-outofsync.md#start-a-sync-by-hand)).
- **Network policies.** Chart 10 adds its own by default. `values.yaml` turns
  them off, because the Cilium policies in `platform/network-policy` cover
  these pods.
- **Redis memory.** At 96 MiB, Redis drops the entries that it used least
  recently. Argo CD builds them again. The container limit is twice as high,
  because fragmentation comes on top.
- **CronJob health.** A failed CronJob can make its Application Degraded.
  Repair the CronJob, and do not hide its health.
- **Redis.** `values-factory.yaml` pins the image. It stays on 7.2, the last line
  with the BSD license.
- **Not in use.** `values.yaml` turns off Dex and the notifications, and gives the
  ApplicationSet controller zero replicas. Sign-in goes to Authentik, and alerts
  come from Prometheus.

## Upgrade and rollback

Before an upgrade, read the upstream
[upgrade notes](https://argo-cd.readthedocs.io/en/stable/operator-manual/upgrading/overview/)
of each minor version in between. `upgrade_test` renders the factory overlay.
It checks the image of each Argo CD container, the CRDs and the ApplicationSet
lease rights. It also checks the route, OIDC, the admin groups and the limits of
the healer.

A merge that changes the render deploys at once, because the Application reads
the chart from Git. A changed pod template restarts that part of Argo CD.

To roll back the 3.6 upgrade, revert commit `54467d1d2e` through the merge queue. If
Git reports a conflict in this file, keep the current text. Do not change the versions
by hand: `values-factory.yaml` overrides the image in `values.yaml`, and
`upgrade_test` accepts only 3.6.

Before the rollback, make sure that no ApplicationSet exists, and that nothing uses the
spec fields that the 3.3 CRDs do not have:

- Application: `tagPrefix`, `directory.disableExtensionFilter` and
  `sourceHydrator.syncSource.repoURL`
- AppProject: `sourceIntegrity` and `syncOverrun`

If Argo CD cannot apply its own rollback, get
[break-glass access](../../../README.md#break-glass). Then apply the chart from
a checkout of `main` that has the revert:

```bash
export KUBECONFIG=~/.kube/factory.yaml
C=projects/home-cluster/platform/argocd/chart
# End a sync that hangs. If not, it goes on with the old commit.
argocd app terminate-op argocd --core
helm template argocd $C -n argocd --no-hooks -f $C/values.yaml -f $C/values-factory.yaml |
  kubectl apply --server-side --force-conflicts --field-manager=argocd-controller -f -
# Only if this pod cannot start, because a StatefulSet does not replace it.
kubectl -n argocd delete pod argocd-application-controller-0
```

- `--no-hooks` leaves out the Job `argocd-redis-secret-init`. A hanging sync keeps this
  Job, and Kubernetes refuses a new image for it. The Job only makes the Secret
  `argocd-redis`, which a running cluster already has.
- `argocd-controller` is the field manager of Argo CD. With another one, a field that Git
  drops later stays on the cluster, and Argo CD still reports `Synced`.
- [bootstrap-gitops.sh](../../../bootstrap-gitops.sh) is for a new cluster only. It stops
  when the cluster has an Application.
