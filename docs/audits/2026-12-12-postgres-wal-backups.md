# Postgres recovery and capacity, 12 December 2026

Factory schedules recovery from Garage every Sunday. Its drill checks one table. Kagent still uses the backup interface scheduled for removal in CloudNativePG 1.31. The findings below describe the configuration at main commit `e9241b4dd23b78086727b710edad26fb042f83a2`. Recovery times, free space and connection counts require runtime measurements.

## High

### Migrate kagent before the operator upgrade

Kagent selects `barmanObjectStore` for both archiving and its immediate, daily 02:30 base backup. It requests a one-day recovery window and compresses WAL and data with gzip. Removing the in-tree interface before migration puts both backup paths at risk. Factory already uses the plugin for WAL and its immediate, daily 02:45 backup. Its ObjectStore requests three days of recovery history. Neither schedule proves a backup completed. [K1] [K2] [F1] [F2] [S]

Use a namespace-local ObjectStore and the existing kagent archive name. Migrate the archiver and ScheduledBackup together. Confirm the operator discovers the plugin after its certificates become ready. Verify a new archived segment, a completed plugin backup and a scratch restore spanning the migration. Keep the current operator available until these checks pass. [B] [R1]

### Exercise recovery after loss of Garage

Both clusters place Garage on the same nodes as Postgres. Losing those nodes can remove the primary, replica and local archive together. Kagent's manifest mentions off-site copies. The factory drill reads the Garage archive and checks for a row in the itsaplan user table. Its success establishes neither off-site recovery nor recovery of kagent. [F3] [K3] [K1] [R2] [D]

Document an independent recovery source for each database, its credential custodian and the last recoverable timestamp. If a source lacks base backups or WAL, copy both. In isolation, restore each source with Garage unavailable. Query an application marker written after the base backup and record its timestamp and elapsed recovery time.

## Medium

### Budget space for an archive outage

Both clusters share a 5 GiB local volume between relations and WAL. Kagent enables zstd WAL compression and 15-minute checkpoints. Its sizing comment describes an earlier workload. During a Garage outage, unarchived segments can fill the volume even when checkpoints run. Archive retention governs recovery history in Garage. It supplies no local disk limit. [F4] [K4] [S]

The archive alert waits for more than ten ready files for 30 minutes. The operator's streaming-sender query counts replicas. Neither measures the time left before the filesystem fills. Compare free bytes with peak WAL bytes per minute. Add an earlier disk alert if the available response time falls below the archive alert delay. Test with synthetic free-space and WAL-rate series for each cluster. [A] [Q]

### Budget connections across replicas of each client

The GitHub receiver caps its client pool at three connections. Factory budgets 18 for its webhook role across six pods. Several other factory roles have unlimited per-role connections. Kagent declares two login roles without explicit connection limits. Neither Cluster declares a Pooler in its database manifest. Simultaneous client restarts can consume the remaining database connections. [P] [F5] [W] [K5]

Inventory each client pool limit and maximum replica count, including rolling-update overlap. Compare the sum with available server slots after reserving administrative access. Bound the largest uncapped client first. Exercise a rolling restart under load and check peak sessions by role and refused connections.

### Measure vacuum progress on rewritten tables

Kagent identifies repeated writes to `session_task_event` and `session_task`. Its PostgreSQL parameters tune WAL and checkpoints. Factory configures host authentication without table-specific vacuum settings in its Cluster. Long transactions can delay tuple removal while dead rows compete with WAL for disk space. Check pg_stat_user_tables in each application database before changing vacuum settings. [K4] [F4] [F6]

Sample dead and live tuple estimates, relation sizes, oldest open transaction and last autovacuum across an update cycle. Start with the two kagent tables and rank factory tables by growth. If vacuum starts too late, lower the affected table's autovacuum scale factor. Repeat the workload and compare dead tuples and disk growth.

## Low

### Make the recovery target testable

The kagent procedure identifies the old archive prefix for recovery and a new prefix for an empty install. The factory drill waits for readiness and queries existing data. A stale recovery can pass that query. [R3] [D]

Add a point-in-time rehearsal with markers committed on either side of the target. Require the earlier marker and reject the later one. Use a disposable destination and read-only archive access. Record cleanup and keep the source prefix available for another recovery.



[K1]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/kagent-postgres/resources/cluster.yaml#L85-L113
[K2]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/kagent-postgres/resources/cluster.yaml#L134-L146
[K3]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/kagent-postgres/resources/cluster.yaml#L1-L9
[K4]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/kagent-postgres/resources/cluster.yaml#L60-L78
[K5]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/kagent-postgres/resources/cluster.yaml#L38-L55
[F1]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/db/resources/cluster.yaml#L392-L400
[F2]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/db/resources/cluster.yaml#L490-L507
[F3]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/db/resources/cluster.yaml#L1-L10
[F4]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/db/resources/cluster.yaml#L38-L47
[F5]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/db/resources/cluster.yaml#L73-L106
[F6]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/db/resources/cluster.yaml#L53-L61
[W]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/db/resources/cluster.yaml#L171-L183
[S]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/db/resources/store.json#L8-L32
[B]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/barman-cloud/README.md#L3-L13
[R1]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/README.md#L932-L944
[R2]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/README.md#L946-L946
[R3]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/README.md#L911-L918
[D]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/db/drill/drill.sh#L4-L22
[A]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/prometheus/resources/rules/cnpg-backups.md#L5-L9
[Q]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/cloudnative-pg/resources/monitoring-query.yaml#L9-L17
[P]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/connector/cmd/github-receiver/main.go#L350-L355
