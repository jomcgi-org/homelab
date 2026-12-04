# `argocd` alerts

| Alert | Fires when |
| --- | --- |
| `ArgoCDAppStuck` | For 1 h, an Argo CD Application's sync is Running or Terminating, or it Failed and the app is not `Synced`, or its health is `Degraded` or `Missing` (warning). OutOfSync after a Succeeded sync is drift and does not fire. The message names the sync and health status and the last operation phase |
| `ArgoCDAppMetricsMissing` | Prometheus has no Argo CD Application status series from kube-state-metrics for 15 min (warning), so `ArgoCDAppStuck` cannot fire |
| `ArgoCDHealerReady` | A successful scrape and recent poll suppress direct stuck-app notifications. Before activation or after rollback the normal route pages operators. |
| `ArgoCDHealFailed` | The healer exhausted a revision's attempts, could not read the app or revision, or could not safely perform the recovery |
