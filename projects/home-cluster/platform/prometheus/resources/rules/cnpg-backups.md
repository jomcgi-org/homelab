# `cnpg-backups` alerts

| Alert | Fires when |
| --- | --- |
| `CNPGPrimaryMissing` | No primary of authentik-pg, factory-db, grimoire or temporal-db has reported for 15 minutes (critical). It also fires when the Cluster no longer exists. |
| `CNPGBackupRetentionExceeded` | Oldest recoverable point exceeds 5 days for factory-db, temporal-db, authentik-pg or grimoire for 1 hour |
| `CNPGRecoveryWindowShort` | The oldest recoverable point of a cluster older than 4 days is less than 2.9 days old for 1 hour. The retention is 3 days, so backups are gone or the archive moved. |
| `CNPGBackupFailed` | The latest failed backup is newer than the latest successful backup for 1 hour. Inspect the failed Backup and its object store upload logs. |
| `CNPGBackupStale` | More than 30 hours have passed since the last successful backup for 15 minutes. If no exporter gives the time of a backup, the alert counts from cluster creation. Check the daily ScheduledBackup and the most recent Backup status. |
| `CNPGWALArchiveStuck` | At least one WAL file has been ready to archive on the primary for 30 minutes. Check the instance archiver logs and verify the Garage credential is present. |
| `CNPGReplicaMissing` | The primary of a configured two-instance cluster has no streaming replica for 30 minutes. Check the replica pod and its replication connection to the primary. |

To add a database, add its namespace to the `cnpg` scrape job and its cluster to
`CNPGPrimaryMissing`. `rollout_test` compares the two lists.

After the Grimoire database and Prometheus applications sync the deployed revision,
run `up{job="cnpg",namespace="grimoire"}` in Prometheus. Verify that the result
includes the target labeled `cluster="grimoire"` with value `1` and record the result.
