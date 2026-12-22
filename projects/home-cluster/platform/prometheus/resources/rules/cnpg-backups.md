# `cnpg-backups` alerts

| Alert | Fires when |
| --- | --- |
| `CNPGBackupRetentionExceeded` | Oldest recoverable point exceeds 5 days for factory-db, temporal-db, authentik-pg or grimoire for 1 hour |
| `CNPGBackupFailed` | The latest failed backup is newer than the latest successful backup for 1 hour. Inspect the failed Backup and its object store upload logs. |
| `CNPGBackupStale` | More than 30 hours have passed since the last successful backup, or since cluster creation if there has been no successful backup. Check the daily ScheduledBackup and the most recent Backup status. |
| `CNPGWALArchiveStuck` | More than 10 WAL files have been ready to archive on the primary for 30 minutes. Check the instance archiver logs and verify the Garage credential is present. |
| `CNPGReplicaMissing` | The primary of a configured two-instance cluster has no streaming replica for 30 minutes. Check the replica pod and its replication connection to the primary. |

After the Grimoire database and Prometheus applications sync the deployed revision,
run `up{job="cnpg",namespace="grimoire"}` in Prometheus. Verify that the result
includes the target labeled `cluster="grimoire"` with value `1` and record the result.
