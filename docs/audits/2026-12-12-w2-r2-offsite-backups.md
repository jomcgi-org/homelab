# Recovering PostgreSQL and etcd after site loss

Garage keeps two copies across three local nodes. Each k3s server keeps its own etcd snapshots. A site loss can remove both recovery paths. This audit covers the configuration at `9fc68acec42b00466b6d09e577a2e3722aad9d8f`. R2 contents, account settings and achieved recovery times remain unverified. [Home cluster storage diagram](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/home-cluster/ARCHITECTURE.md#L65-L77)

## Where the archives end today

```mermaid
flowchart LR
  PG[PostgreSQL] -->|archives WAL through Barman| G[Garage]
  SB[ScheduledBackup] -->|starts a base backup through Barman| G
  G -->|supplies base backup and WAL| D[Scratch database]
  E[Embedded etcd] -->|saves snapshots every six hours| L[Local server disk]
```

The CloudNativePG Application installs the operator and retains its CRDs during pruning. The Barman Application installs the plugin in the operator namespace. A fresh installation needs CNPG 1.30 or later, a ready cert-manager webhook and Cilium. Each participating database supplies its own archive configuration and scoped permissions. Removing the plugin retains ObjectStore resources and can leave certificate Secrets. [Operator deployment](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/home-cluster/platform/cloudnative-pg/README.md#L3-L18) · [Plugin registration and permissions](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/home-cluster/platform/barman-cloud/README.md#L3-L13) · [Plugin removal](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/home-cluster/platform/barman-cloud/README.md#L31-L34)

For `factory-db`, `isWALArchiver` selects Barman and `serverName` identifies the archive as `factory-db-v1`. The daily `ScheduledBackup` invokes the same plugin. Recovery needs a completed base backup and continuous write-ahead log (WAL) segments through the target time. The ObjectStore selects Garage and gzip for both streams. [Cluster plugin](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/db/resources/cluster.yaml#L392-L400) · [Backup schedule](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/db/resources/cluster.yaml#L491-L505) · [ObjectStore configuration](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/db/resources/store.json#L8-L32)

## High priority: preserve a complete PostgreSQL recovery chain

Copy completed base backups, catalog metadata, timeline history and WAL into a separate R2 prefix per database. Preserve archive paths and server names. Start with asynchronous copies from Garage so a WAN outage leaves the local archiver available. Direct archiving would remove copy lag but put WAN availability on the archive path.

Track the latest recoverable timestamp per prefix. A recent upload alone can hide a missing segment. The local window is one day for kagent and three days for factory, Authentik and Grimoire. An interrupted copy must catch up before local pruning. Measure daily bytes and the oldest uncopied segment before choosing bandwidth and remote retention. [Per-database windows](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/home-cluster/ARCHITECTURE.md#L69-L77)

Define remote expiration around recoverable base backups. Keep the base preceding the window and every segment needed from that base. Independent age limits on base files and WAL can break the oldest restore. Test expiration in a disposable prefix. Restore at both ends of the proposed window after pruning. Withhold one required segment in a test copy and verify the target-time check fails.

## High priority: make etcd recovery independent of the cluster

The shared configuration enables Secret encryption and schedules a snapshot every six hours, retaining 20 per server. The architecture identifies the matching server token as a recovery prerequisite. The freshness alert watches the newest ready timestamp across servers. It can stay green while an off-site copier stalls. [k3s settings](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/home-cluster/nodes/k3s-config.yaml#L38-L47) · [Token dependency](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/home-cluster/ARCHITECTURE.md#L75-L77) · [EtcdSnapshotStale](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/home-cluster/platform/prometheus/resources/rules/home-cluster/etcd-snapshots.yml#L4-L17)

Copy one completed snapshot per interval to a dedicated R2 prefix. Record its source, timestamp, k3s version and checksum. A single source saves uplink capacity but needs failover if that server misses a snapshot. Download the encrypted copy with recovery credentials, decrypt it and verify the checksum. Alert on the age of the last verified snapshot. Pause the test copier for one interval to check detection independently of local snapshot health.

Restore a downloaded snapshot on an isolated server with the matching k3s version and escrowed token. Keep controllers disconnected from production endpoints. Check the API can read a known test Secret without logging its contents. Record snapshot age and elapsed time to that read. This drill costs a temporary server and exercises dependencies that a checksum cannot test.

## High priority: separate archive access from decryption

The factory ObjectStore references an S3 access key and selects gzip. Compression reduces bytes. The plugin certificates secure plugin communication. Neither setting establishes how a remote object can be decrypted after site loss. The etcd server token also serves a different purpose from an R2 access credential. [Archive credentials and compression](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/db/resources/store.json#L11-L32) · [Plugin certificates](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/home-cluster/platform/barman-cloud/README.md#L3-L11) · [Server token](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/home-cluster/ARCHITECTURE.md#L75-L77)

Use TLS for remote transfers. Compare provider-managed encryption with encrypting each object before upload. Provider-managed encryption keeps the Barman layout directly readable through an authorized client. Client encryption can keep plaintext outside the storage account but needs a decryption stage before Barman can read the archive. Test both paths on disposable data before selecting one.

For client encryption, give the copier a public recipient key. Escrow versioned private keys and the matching k3s tokens outside both the home cluster and the backup account. Separate upload, recovery-read and expiration privileges. Extra custody steps increase recovery time. Rotate the recipient in a test archive. From a fresh host, recover objects from both key generations with the escrow package. Verify the upload identity cannot delete retained objects and the recovery identity cannot write.

## Medium priority: test how far WAL replay gets

The weekly `factory-db-restore` job forbids overlap. Its scratch Cluster selects `factory-db-v1` through `externalClusters` and reads Garage with separate credentials. The script waits up to 45 minutes for readiness, checks that a user row exists and removes the scratch Cluster. An old backup can satisfy that query. [CronJob](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/db/drill/cronjob.yaml#L4-L12) · [Read-side ObjectStore](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/db/drill/store.yaml#L4-L23) · [Recovery source](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/db/drill/recovery.yaml#L25-L34) · [SQL check and cleanup](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/db/drill/drill.sh#L4-L22)

Keep the local drill for fast feedback. Add an isolated remote drill with Garage unreachable and read-only archive access. In a test database, commit distinct markers before and after a chosen recovery target, both after the base backup. Recover to that target. Require the first marker and reject the second. Record the last recoverable commit time and elapsed time through the SQL check. Remote drills consume transfer and scratch storage. Repeat for each archive identity before claiming coverage across databases.

## Low priority: size retention from measured recovery costs

Trial a longer remote window on one database before extending all four. Include base backups, WAL and retained key versions in the inventory. Longer retention covers older mistakes and increases storage and key custody costs. Compare measured bytes and restore duration with the proposed budget. Keep old prefixes and keys through their last recovery window when reverting a trial. Reverting this report alone changes no stored objects or deployment settings.
