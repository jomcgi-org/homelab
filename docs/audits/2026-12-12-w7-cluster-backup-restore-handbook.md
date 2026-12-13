# Recovering PostgreSQL and Garage after cluster loss

Use this sequence to decide what can be recovered before reconnecting writers. The evidence describes desired state at `5757f18e79cd3ac2f9bf078a15c660136f42aeb1`. Availability of bootstrap materials, independent copies, achieved recovery point and elapsed restore time are unverified. Treat the gates below as proposed drill criteria. [boot] [drill] [storage]

## Two independent roots must survive a site loss

Connect restores access to vault-backed configuration. Garage separately generates its administrative identity and provisions bucket keys. Rebuilding either control plane can produce healthy services with empty storage. The dashed edge is the proposed site-loss path. [boot] [seeds] [layout] [site]

```mermaid
flowchart TD
    V["1Password admin"] -->|supplies bootstrap inputs| C["1Password Connect"]
    C -->|serves vault items| O["1Password operator"]
    O -->|reconciles Secrets| W["Application workloads"]
    I["garage-init"] -->|assigns layout and grants| G["Garage"]
    D["CNPG instances"] -->|archive base and WAL| G
    G -->|serves source incarnation| S["Scratch CNPG cluster"]
    A["Independent archive"] -.->|replay offline drill| S
```

## First hour and recovery order

1. **Choose the incident boundary.** For a bad transaction, fence application writers, record the last known good UTC time and preserve the current archive incarnation. For partial node loss, first inspect partition health. A second drain can remove the only readable replica. For total loss, quarantine surviving disks and mirror jobs until operators identify an independent, dated copy. Record the incident time and selected source in a private drill record. [storage] [mirror] [targets]
2. **Recover the bootstrap identity.** From a trusted workstation verify the replacement kubecontext and node identities before the bootstrap script's force-conflict apply. Obtain the Connect server credentials file and matching vault-read token through the external custodian. Use the script's encoding and key names, with shell tracing disabled. Its gates run Cilium, wait for nodes, seed the two Secrets, install Connect and the CRD, then install Argo and the root Application. On an isolated rehearsal use a recovery root with production writers suspended. Confirm a benign OnePasswordItem reconciles and its consumer starts without displaying Secret values. If vault access is unavailable, stop here and recover the inputs externally. [boot] [root] [connect]
3. **Identify the Garage instance.** Primary Garage has three nodes and two copies, with both copies required for a write. The snapshots instance stores one copy of each object across two nodes. Its daily metadata snapshot does not supply missing object bytes. For surviving nodes preserve their data, metadata, identities and RPC secret. Compare peer IDs and hostnames with the intended layout before accepting replacements. Bootstrap can accept extra peers on first layout and can finish with degraded partitions. Require full partition health and an authenticated disposable write/read/checksum before admitting writers. [storage] [snapshot] [layout] [seeds]
4. **Recreate buckets and grants separately from content.** For the two website buckets, compare restored bytes and object counts with both quota limits and leave room for the next upload. [website quotas] Inventory each bucket against its owner map, expected reader, retention and site-loss source. For a new target use the secret initializer and named Secret shells. Check both directions of network policy and the key's rights. Only the initializer needs administrative access. A missing shell can leave a consumer unable to read after a successful reconciliation. Removing a claim can leave an old grant. Check an allowed read and a denied cross-bucket read for each recovery identity. [owners] [seeds] [policy] [grants]
5. **Restore objects into an empty destination.** Use a source identity limited to reading the selected copy. Preserve keys, content and application-relevant metadata. Compare a dated source inventory with destination counts, sizes and independent content hashes, then fetch representative keys through the consumer. Keep website routes closed until the edge checks below pass. For a manifest-backed bucket verify every referenced payload before exposing the manifest. The public mirror can propagate deletions. Keep synchronization suspended until the source of truth and direction have been checked. For objects referenced from Postgres verify those keys against the restored database at the chosen time. Record missing objects explicitly. [mirror] [owners] [site]
6. **Rebuild the database control plane.** Bring up Cilium, cert-manager and compatible CNPG before plugin discovery. Require both certificates Ready, the plugin Deployment available and operator discovery successful. Preserve the overlay's scoped Secret and RBAC grants. Check the restore namespace, workload selectors, S3 endpoint, reader identity, bucket and server name independently of plugin health. A writer and a reader can resolve different buckets. [plugin] [render] [policy] [dest]
7. **Replay and validate in isolation.** Select a base preceding the UTC target, its timeline history and continuous WAL through the target. Use a new cluster and volume with read-only archive credentials. Stop on a missing segment or wrong incarnation. In rehearsal write marker A after the base, record the target, commit B, confirm archival, then require A present and B absent after recovery. Verify an application query and the matching bucket references. Record the latest recovered commit and time until a client succeeds. The existing weekly row check can pass on stale data. [targets] [drill] [site]
8. **Cut over once.** Keep the old writer fenced, switch one test client, then check application authentication, object reads and writes and fresh archival to a distinct destination before releasing traffic. Before accepting new writes, rollback can return routing to the preserved source if it is valid. After new writes, stop and reconcile divergent data before reversing routing. Preserve old prefixes until the owner accepts the result. On plugin rollback restore release and overlay together and inventory retained ObjectStores and certificate Secrets. [incarnation] [plugin] [targets]

## Check the authorization boundary after bootstrap

Two Connect replicas tolerate some disruptions, but placement is preferred and one operator reconciles items. Check operator progress with a permitted test item after a node drain. Verify namespace-specific item admission with the existing server-side dry-run suite before restoring tenant workloads. Keep vault contents out of the drill evidence. [connect] [item-policy] [item-test]

Garage separates peer RPC, admin reconciliation and authenticated S3 traffic. Restore the claim admission policy before allowing consumers to reconcile. It reserves claim writes for the GitOps controller with a narrowly scoped garbage-collector finalizer exception. Preserve the owner ceiling and the drill reader’s read-only grant during replacement. [policy] [claim-policy] [owners] [grant-test]

Garage also serves bucket content through its website endpoint on port 3902. Confirm only the edge gateway can reach that port. The initializer enables websites for `bosun-artifacts` (2 GiB, 20,000 objects) and `bosun-libs` (64 MiB, 200 objects) and disables website access on other managed buckets. Check the reconciled settings before publishing restored content. [website quotas] [website reconciliation] [bucket initialization] [edge ingress]

At the edge, verify an authorized Authentik group member can read a restored artifact, an unauthorized reader is denied, and the response carries the CSP sandbox. Verify anonymous GET under `/_lib/` serves the intended library objects (the `artifact-lib` HTTPRoute matches GET only). Test a valid and an expired share link under `/s/`, which uses Garage’s signed S3 endpoint on port 3900. [artifact routes] [edge ingress]

## Select the archive by workload

| Database | Declared contract | Recovery check |
| --- | --- | --- |
| Factory | Plugin WAL and daily 02:45 base, three-day window. | Compare provisioned writer and drill reader destinations and use the same source incarnation. [factory] [dest] |
| Kagent | In-tree archiver, daily 02:30 base, one-day window. | Prove a target within that short window and a restore across any plugin migration before upgrading the operator. [kagent] [kagent schedule] [site] |
| Authentik | The factory override requests three days. The chart default is fourteen. | Recover the original application secret and OIDC client credentials. Their vault copies are unverified. Exercise sign-in. [auth] [incarnation] |
| Grimoire | Local storage, daily 03:15 physical base and three-day retention. | Verify extension image availability and run a vector query. A logical dump drill exercises a separate path. [grimoire] [grimoire storage] [logical] |

## Ranked remediation and verification

| Rank and phase | Proposed work and responsible role | Evidence required to close the phase |
| --- | --- | --- |
| 1 · Before disaster | Platform and vault custodians rehearse rebuilding an isolated site from externally held inputs. Assign an independent recovery source or explicitly accept loss for every bucket and database. | With original Garage inaccessible, bootstrap a benign item and recover bytes from each assigned source. Record credential custodian, copy timestamp, sample digest and unavailable datasets privately. [boot] [owners] [site] |
| 2 · Data integrity | Database and application owners run the paired-marker test for every archive method, at the oldest promised target and across a timeline change. | Collect elapsed time through the first application transaction and measured data loss against owner-agreed budgets. Inject a missing WAL segment and require cutover to remain blocked. [targets] [drill] |
| 3 · Storage maintenance | Storage operator gates maintenance on exact peer identity, full partitions and a consumer read. Separate time-limited snapshots from durable content in restore inventories. | Exercise one missing peer, an extra peer, a missing grant shell and a removed claim. Check existing grants survive incomplete inventory and the retired identity loses access after complete inventory. [layout] [snapshot] [grants] |
| 4 · Continuous verification | Platform operator adds missing-series, short-history and slow WAL archive cases to alert fixtures and runs the drill within each advertised recovery window. | Simulate absent exporters and a low-volume backlog. Require warnings, recovery notifications and a scratch restore. Measure disk headroom against WAL generation during a simulated Garage outage. [alerts] [capacity] |
| 5 · Upgrade and rollback | Release owner preserves render, permission and archive discovery checks during migration. | Render pinned manifests, exercise backup and replay, revoke the drill reader in isolation and verify visible failure, restore its scoped access and repeat. Inventory scratch volumes, temporary grants and retained objects after cleanup. [render] [plugin] [dest] |

The handbook itself requires only the checkout. Reverting this document removes its instructions. A future rehearsal leaves operator-created data and credentials subject to the cleanup checks above. [seeds] [plugin] [drill]

[boot]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/home-cluster/bootstrap-gitops.sh#L11-L50

[root]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/home-cluster/bootstrap-gitops.sh#L47-L62

[connect]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/home-cluster/platform/onepassword/chart/values.yaml#L7-L65

[seeds]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/home-cluster/platform/garage/resources/bootstrap.yaml#L1-L50

[storage]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/home-cluster/platform/garage/resources/garage.toml#L13-L23

[layout]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/docs/audits/2026-12-12-garage-storage-audit.md#L7-L21

[snapshot]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/home-cluster/platform/garage/resources/garage-snapshots.toml#L1-L20

[owners]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/home-cluster/platform/garage/resources/bucket-owners.json#L1-L31

[policy]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/home-cluster/platform/garage/resources/network-policy.yaml#L17-L85

[grants]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/docs/audits/2026-12-12-garage-storage-audit.md#L31-L45

[mirror]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/shared/helm/factory-library/chart/templates/_mirror.tpl#L129-L162

[site]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/docs/audits/2026-12-12-postgres-wal-backups.md#L13-L17

[targets]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/docs/audits/2026-12-12-w5-barman-cloud-restore-drills.md#L34-L39

[drill]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/factory/db/drill/drill.sh#L4-L22

[incarnation]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/home-cluster/README.md#L915-L948

[plugin]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/home-cluster/platform/barman-cloud/README.md#L3-L34

[render]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/home-cluster/platform/barman-cloud/render_test.py#L12-L49

[dest]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/factory/db/resources/secret_init.py#L277-L302

[factory]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/docs/audits/2026-12-12-w5-barman-cloud-restore-drills.md#L11-L18

[kagent]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/factory/kagent-postgres/resources/cluster.yaml#L70-L113

[auth]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/docs/audits/2026-12-12-w5-barman-cloud-restore-drills.md#L14-L16

[grimoire]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/grimoire/data/resources/database.yaml#L93-L130

[logical]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/grimoire/deploy/restore.sh#L54-L85

[alerts]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml#L17-L88

[capacity]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/docs/audits/2026-12-12-postgres-wal-backups.md#L21-L25

[item-policy]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/home-cluster/platform/onepassword/admission.yaml#L3-L24

[item-test]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/home-cluster/platform/onepassword/test-admission.sh#L1-L24

[claim-policy]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/home-cluster/platform/garage/resources/claim-admission.yaml#L17-L62

[grant-test]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/home-cluster/platform/garage/resources/garage_init_test.py#L1187-L1192

[website quotas]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/home-cluster/platform/garage/resources/garage_init.py#L97-L107

[website reconciliation]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/home-cluster/platform/garage/resources/garage_init.py#L725-L756

[bucket initialization]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/home-cluster/platform/garage/resources/garage_init.py#L941-L945

[edge ingress]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/home-cluster/platform/garage/resources/network-policy.yaml#L122-L135

[artifact routes]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/home-cluster/platform/edge/chart/templates/artifact-route.yaml#L1-L252

[kagent schedule]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/factory/kagent-postgres/resources/cluster.yaml#L134-L146

[grimoire storage]: https://github.com/jomcgi-org/homelab/blob/5757f18e79cd3ac2f9bf078a15c660136f42aeb1/projects/grimoire/data/resources/database.yaml#L32-L43
