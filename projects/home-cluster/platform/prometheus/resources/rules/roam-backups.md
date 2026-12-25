# `roam-backups` alerts

| Alert | Fires when |
| --- | --- |
| `RoamBackupStale` | The daily `roam-backup` CronJob has gone 48 hours (two periods) without a success, measured from creation until its first success. |

The alert also fires when someone suspends `roam-backup` for 48 hours.

A failed `roam-restore-drill` fires `CronJobNotSucceeding` ([jobs](jobs.md)).
