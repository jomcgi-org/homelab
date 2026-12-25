# `recovery-jobs` alerts

| Alert | Fires when |
| --- | --- |
| `RecoveryCronJobMissing` | A backup CronJob of Home Assistant or Roam (`roam-backup`), or a restore drill (`factory-db-restore`, `temporal-db-restore`, `roam-restore-drill`), does not exist for 15 minutes. |

`HomeAssistantBackupStale`, `RoamBackupStale`, `FactoryDBRestoreDrillStale` and,
for `temporal-db-restore` and `roam-restore-drill`, `CronJobNotSucceeding` cover
a CronJob that exists and does not succeed. If you add or remove such a CronJob,
change the list in [`recovery-jobs.yml`](home-cluster/recovery-jobs.yml) in the
same PR.
