# `recovery-jobs` alerts

| Alert | Fires when |
| --- | --- |
| `RecoveryCronJobMissing` | A Home Assistant backup CronJob or the `factory-db-restore` drill does not exist for 15 minutes. |

`HomeAssistantBackupStale` and `FactoryDBRestoreDrillStale` cover a CronJob
that exists and does not succeed. If you add or remove such a CronJob, change
the list in [`recovery-jobs.yml`](home-cluster/recovery-jobs.yml) in the same PR.
