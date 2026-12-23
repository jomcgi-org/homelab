# `factory-db-drill` alerts

| Alert | Fires when |
| --- | --- |
| `FactoryDBRestoreDrillStale` | The weekly `factory-db-restore` CronJob in `factory-db-drill` has had no successful run for 192 hours (8 days), measured from creation until its first success. |
| `FactoryDBRestoreDrillFailed` | The latest failed `factory-db-restore` Job in `factory-db-drill` is newer than the last successful run for 15 minutes. A Job that still retries has not failed. |
