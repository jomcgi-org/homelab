# `argocd` alerts

| Alert | Fires when |
| --- | --- |
| `ArgoCDAppStuck` | For 1 h, an Argo CD Application's sync is Running or Terminating, or it Failed and the app is not `Synced`, or its health is `Degraded` or `Missing`, or its sync status is `Unknown` because Argo CD cannot compare it with Git (warning). Scrapes that fail for up to 9 min do not start the hour again. OutOfSync after a Succeeded sync is drift and does not fire. The message names the sync and health status and the last operation phase |
| `ArgoCDAppMetricsMissing` | Prometheus has no Argo CD Application status series from kube-state-metrics for 15 min (warning), so `ArgoCDAppStuck` cannot fire |
| `ArgoCDHealerCovering` | The healer polled in the last 5 min and has attempts left for the app (severity none, no message). It holds back that app's `ArgoCDAppStuck` for at most 1 h. When `ArgoCDAppStuck` fired without it, it comes back after that alert was absent for 2 h |
| `ArgoCDHealFailed` | The healer used its 3 attempts for the app's revision, or could not read the revision (warning). Alertmanager releases the `ArgoCDAppStuck` page for that app |
