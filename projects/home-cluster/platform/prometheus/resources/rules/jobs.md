# `jobs` alerts

| Alert | Fires when |
| --- | --- |
| `CronJobNotSucceeding` | No run of an active CronJob has succeeded since the newest run that was due 2 hours ago (warning). |

The alert covers a run that fails, a run that hangs and a run that never
starts. A job that runs every few minutes alerts after 2 hours without a
success. The newest due run is the next run, if it is more than 2 hours late,
or else the latest run that had started 2 hours ago.

- A suspended CronJob does not alert. In the first 7 days after a suspension, a
  run that fails alerts and a run that never starts does not, because the due
  time can lie in the suspension.
- These CronJobs have an alert of their own: `backup-home-assistant` and
  `backup-zigbee2mqtt` ([home-assistant-backups](home-assistant-backups.md)),
  `factory-db-restore` ([factory-db-drill](factory-db-drill.md)) and
  `roam-backup` ([roam-backups](roam-backups.md)).
- A run that needs more than 2 hours alerts while it works. Give such a job an
  alert of its own.

Read the log of the newest Job. If no Job exists for the due time, the events
of the CronJob say why.

```bash
kubectl -n <namespace> get jobs --sort-by=.metadata.creationTimestamp
kubectl -n <namespace> logs job/<newest Job of the CronJob>
kubectl -n <namespace> describe cronjob <cronjob>
```

The next success clears the alert. A run that a person starts counts too:

```bash
kubectl -n <namespace> create job --from=cronjob/<cronjob> <cronjob>-manual
```
