# Garage bucket provisioning, keys and recovery

_The file links of this audit point to the code of its date. To follow them, open the audit [at commit `5df86f1f1f`](https://github.com/jomcgi-org/homelab/blob/5df86f1f1f714ddca46d3d18a16f3e0102df0f7e/docs/audits/2026-12-12-w8-garage-buckets-and-keys-audit.md)._

## Provisioned inventory

Each primary row is a static grant. An omitted access argument expands to read/write during bootstrap. [garage_init.py L945-L957](../../projects/home-cluster/platform/garage/resources/garage_init.py#L945-L957)

| Bucket | Consumer Secret | Access | Declaration |
| --- | --- | --- | --- |
| factory-itsaplan | factory/factory-itsaplan-s3 | readwrite | [garage_init.py L71](../../projects/home-cluster/platform/garage/resources/garage_init.py#L71) |
| factory-evidence | factory/factory-evidence-s3 | readwrite | [garage_init.py L72](../../projects/home-cluster/platform/garage/resources/garage_init.py#L72) |
| kagent-pg-backups | kagent-pg/kagent-pg-s3 | readwrite | [garage_init.py L73](../../projects/home-cluster/platform/garage/resources/garage_init.py#L73) |
| factory-db-backups | factory-db/factory-db-s3 | readwrite | [garage_init.py L74](../../projects/home-cluster/platform/garage/resources/garage_init.py#L74) |
| factory-db-backups | factory-db-drill/factory-db-recovery-s3 | read | [garage_init.py L75](../../projects/home-cluster/platform/garage/resources/garage_init.py#L75) |
| authentik-pg-backups | authentik/authentik-pg-s3 | readwrite | [garage_init.py L76](../../projects/home-cluster/platform/garage/resources/garage_init.py#L76) |
| ate-snapshots | ate-system/ate-snapshots-s3 | readwrite | [garage_init.py L77](../../projects/home-cluster/platform/garage/resources/garage_init.py#L77) |
| bosun-artifacts | factory-discord/bosun-artifacts-s3 | readwrite | [garage_init.py L80](../../projects/home-cluster/platform/garage/resources/garage_init.py#L80) |
| bosun-artifacts | factory-discord/bosun-artifacts-share-s3 | read | [garage_init.py L84](../../projects/home-cluster/platform/garage/resources/garage_init.py#L84) |
| bosun-libs | factory-discord/bosun-libs-s3 | readwrite | [garage_init.py L87](../../projects/home-cluster/platform/garage/resources/garage_init.py#L87) |
| bosun-notes | factory-discord/bosun-notes-s3 | readwrite | [garage_init.py L90](../../projects/home-cluster/platform/garage/resources/garage_init.py#L90) |
| bosun-notes | factory-discord/bosun-notes-viewer-s3 | read | [garage_init.py L93](../../projects/home-cluster/platform/garage/resources/garage_init.py#L93) |
| home-assistant-backups | home-assistant/home-assistant-backups-s3 | readwrite | [garage_init.py L95](../../projects/home-cluster/platform/garage/resources/garage_init.py#L95) |

- The separate snapshot profile grants ate-system/ate-snapshots-rf1-s3 access to its own ate-snapshots bucket. It disables claim discovery and receipt sweeps and expires only the two configured actor prefixes. [garage_init.py L214-L255](../../projects/home-cluster/platform/garage/resources/garage_init.py#L214-L255) · [garage_init_test.py L814-L880](../../projects/home-cluster/platform/garage/resources/garage_init_test.py#L814-L880)

### Claim inventory

Each entry is the maximum requested permission the owner policy accepts. Empty entries reserve static buckets. A matching protected declaration and destination Secret are still required to deliver credentials. [garage_init.py L881-L924](../../projects/home-cluster/platform/garage/resources/garage_init.py#L881-L924) · [garage_init.py L759-L768](../../projects/home-cluster/platform/garage/resources/garage_init.py#L759-L768)

| Bucket | Namespace and ceiling | Policy |
| --- | --- | --- |
| ate-snapshots | No claim grants | [bucket-owners.json L2](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L2) |
| authentik-pg-backups | No claim grants | [bucket-owners.json L3](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L3) |
| bosun-artifacts | No claim grants | [bucket-owners.json L4](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L4) |
| bosun-libs | No claim grants | [bucket-owners.json L5](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L5) |
| bosun-notes | No claim grants | [bucket-owners.json L6](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L6) |
| discord-media | hindsight-discord readwrite | [bucket-owners.json L7](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L7) |
| factory-db-backups | No claim grants | [bucket-owners.json L8](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L8) |
| factory-evidence | No claim grants | [bucket-owners.json L9](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L9) |
| factory-health | factory-public readwrite | [bucket-owners.json L10](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L10) |
| factory-itsaplan | No claim grants | [bucket-owners.json L11](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L11) |
| factory-public | factory-public read, factory readwrite | [bucket-owners.json L12](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L12) |
| factory-reviewer-goal-audit | factory readwrite | [bucket-owners.json L13](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L13) |
| grimoire-backups | grimoire readwrite | [bucket-owners.json L14](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L14) |
| grimoire-derivatives | grimoire readwrite | [bucket-owners.json L15](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L15) |
| grimoire-private | grimoire readwrite | [bucket-owners.json L16](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L16) |
| hikes | factory-public read, hikes readwrite | [bucket-owners.json L17](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L17) |
| hikes-state | hikes readwrite | [bucket-owners.json L18](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L18) |
| home-assistant-backups | No claim grants | [bucket-owners.json L19](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L19) |
| kagent-pg-backups | No claim grants | [bucket-owners.json L20](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L20) |
| roadworks | factory-public read, hikes readwrite | [bucket-owners.json L21](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L21) |
| sepa | hikes readwrite | [bucket-owners.json L22](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L22) |
| stars-forecast | factory-public read, stars-forecast readwrite | [bucket-owners.json L23](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L23) |
| stars-state | stars-forecast readwrite | [bucket-owners.json L24](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L24) |
| trips-public | trips readwrite | [bucket-owners.json L25](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L25) |
| ukv-summits | factory-public read, hikes readwrite | [bucket-owners.json L26](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L26) |
| weather-warnings | factory-public read, scotland-connector write | [bucket-owners.json L27-L30](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L27-L30) |

## Reconciliation and test coverage

- Initial primary layout requires three nodes. Later runs need two. Node capacity is a balancing input. Bootstrap reuses a global alias or creates it on a lookup miss. [garage_init.py L47-L55](../../projects/home-cluster/platform/garage/resources/garage_init.py#L47-L55) · [garage_init.py L542-L574](../../projects/home-cluster/platform/garage/resources/garage_init.py#L542-L574) · [garage_init.py L680-L724](../../projects/home-cluster/platform/garage/resources/garage_init.py#L680-L724) · [garage_init_test.py L702-L733](../../projects/home-cluster/platform/garage/resources/garage_init_test.py#L702-L733)

- Admission protects the reserved name and old/new labels on create, update and delete. Argo CD may write claims. The garbage collector exception checks a deleting claim and the specific finalizer delta. Discovery paginates in garage, validates the destination-derived name and rejects an excessive namespace grant. [claim-admission.yaml L21-L74](../../projects/home-cluster/platform/garage/resources/claim-admission.yaml#L21-L74) · [garage_init.py L853-L924](../../projects/home-cluster/platform/garage/resources/garage_init.py#L853-L924) · [garage_init_test.py L33-L112](../../projects/home-cluster/platform/garage/resources/garage_init_test.py#L33-L112) · [garage_init_test.py L1286-L1318](../../projects/home-cluster/platform/garage/resources/garage_init_test.py#L1286-L1318)

- Missing Secret skips delivery. A half pair or mismatched Garage secret stops reconciliation for that grant. A new pair is persisted before import. A moved key loses its prior bucket and narrowing explicitly denies excess bits before allowing access. [garage_init.py L759-L852](../../projects/home-cluster/platform/garage/resources/garage_init.py#L759-L852) · [garage_init_test.py L113-L222](../../projects/home-cluster/platform/garage/resources/garage_init_test.py#L113-L222)

- Only bosun-artifacts (2 GiB, 20,000 objects) and bosun-libs (64 MiB, 200 objects) declare limits. Reconciliation compares both dimensions and the website index. Other static buckets receive website-disable reconciliation without a quota update. [garage_init.py L97-L107](../../projects/home-cluster/platform/garage/resources/garage_init.py#L97-L107) · [garage_init.py L725-L758](../../projects/home-cluster/platform/garage/resources/garage_init.py#L725-L758) · [garage_init_test.py L292-L339](../../projects/home-cluster/platform/garage/resources/garage_init_test.py#L292-L339)

- Audit records have a 14-day prefix rule plus a bounded first-receipt sweep. Bootstrap gates new grants on rule installation. Sweep failure leaves the grant in place. Temporary credentials and retry limits have separate tests. [garage_init.py L200-L214](../../projects/home-cluster/platform/garage/resources/garage_init.py#L200-L214) · [garage_init.py L435-L541](../../projects/home-cluster/platform/garage/resources/garage_init.py#L435-L541) · [garage_init.py L957-L1004](../../projects/home-cluster/platform/garage/resources/garage_init.py#L957-L1004) · [garage_init_test.py L394-L467](../../projects/home-cluster/platform/garage/resources/garage_init_test.py#L394-L467) · [garage_init_test.py L541-L701](../../projects/home-cluster/platform/garage/resources/garage_init_test.py#L541-L701) · [garage_init_test.py L1134-L1186](../../projects/home-cluster/platform/garage/resources/garage_init_test.py#L1134-L1186)

- Primary retired actor prefixes have a six-hour sweep. The snapshot profile keeps one copy across two nodes. Database restart and orphan block-reference repair have guarded paths and injected-failure tests. [garage_init.py L217-L268](../../projects/home-cluster/platform/garage/resources/garage_init.py#L217-L268) · [garage_init.py L574-L679](../../projects/home-cluster/platform/garage/resources/garage_init.py#L574-L679) · [garage_init_test.py L881-L1002](../../projects/home-cluster/platform/garage/resources/garage_init_test.py#L881-L1002) · [garage_init_test.py L1042-L1133](../../projects/home-cluster/platform/garage/resources/garage_init_test.py#L1042-L1133) · [garage_init_test.py L1193-L1284](../../projects/home-cluster/platform/garage/resources/garage_init_test.py#L1193-L1284)

## Backup coverage

- Factory database archives have a distinct read-only recovery key. The scratch drill waits for database readiness and queries the recovered user table. Its result covers database rows, not the attachment and evidence objects held in separate buckets. [garage_init.py L70-L76](../../projects/home-cluster/platform/garage/resources/garage_init.py#L70-L76) · [drill.sh L12-L22](../../projects/factory/db/drill/drill.sh#L12-L22)

- Authentik and kagent have separate archive destinations and scheduled backup definitions. Configuration establishes a writer and schedule. A successful recovery from either archive was not verified. [garage_init.py L73-L76](../../projects/home-cluster/platform/garage/resources/garage_init.py#L73-L76) · [cluster.yaml L135-L140](../../projects/factory/kagent-postgres/resources/cluster.yaml#L135-L140) · [cnpg-scheduledbackup.yaml L1-L8](../../projects/home-cluster/platform/authentik/chart/templates/cnpg-scheduledbackup.yaml#L1-L8)

- Home Assistant and Zigbee volume backups share a dedicated key. Tests exercise upload-before-prune, failed uploads, archive validation and restore listing failures. [garage_init.py L94-L95](../../projects/home-cluster/platform/garage/resources/garage_init.py#L94-L95) · [backup_test.py L169-L190](../../projects/home-assistant/resources/backup_test.py#L169-L190) · [backup_test.py L265-L325](../../projects/home-assistant/resources/backup_test.py#L265-L325)

- Grimoire declares a database archive destination and a recovery reader. Database recovery does not establish independent copies of the private or derivatives object buckets. [database.yaml L96](../../projects/grimoire/data/resources/database.yaml#L96) · [recovery.yaml L36](../../projects/grimoire/deploy/recovery.yaml#L36) · [bucket-owners.json L14-L16](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L14-L16)

## Prioritized follow-ups

- P1 — Reconcile withdrawn claims. Denial revokes an extant rejected declaration, but deleting the declaration removes it from the list used by the revocation loop. Verify grant → remove claim → reconcile twice leaves zero permissions on the old key and preserves static grants. [garage_init.py L859-L924](../../projects/home-cluster/platform/garage/resources/garage_init.py#L859-L924) · [garage_init_test.py L1286-L1318](../../projects/home-cluster/platform/garage/resources/garage_init_test.py#L1286-L1318)

- P1 — Establish recovery coverage per bucket. Record each independent copy or explicitly accepted loss, including keys and metadata. Verify a disposable restore with primary volumes unavailable, compare object hashes and exercise a recovered consumer credential. The primary uses local volumes and the RF1 profile deliberately permits loss. The database drill checks only its own recovery target. [garage.yaml L225-L252](../../projects/home-cluster/platform/garage/resources/garage.yaml#L225-L252) · [garage_init.py L214-L235](../../projects/home-cluster/platform/garage/resources/garage_init.py#L214-L235) · [drill.sh L12-L22](../../projects/factory/db/drill/drill.sh#L12-L22)

- P2 — Apply website policy to claim-created buckets. The website pass precedes discovery and iterates static IDs. Verify a claim-only bucket with stale website access is disabled on the next reconciliation. [garage_init.py L939-L958](../../projects/home-cluster/platform/garage/resources/garage_init.py#L939-L958) · [garage_init.py L980-L995](../../projects/home-cluster/platform/garage/resources/garage_init.py#L980-L995) · [garage_init_test.py L326-L339](../../projects/home-cluster/platform/garage/resources/garage_init_test.py#L326-L339)

- P2 — Specify size and object limits or a capacity exception for each non-website bucket. Test creation, drift correction and idempotence on both static and claim-created buckets. Current website tests cover only the configured quota path. [garage_init.py L51-L55](../../projects/home-cluster/platform/garage/resources/garage_init.py#L51-L55) · [garage_init.py L725-L758](../../projects/home-cluster/platform/garage/resources/garage_init.py#L725-L758) · [garage_init_test.py L292-L339](../../projects/home-cluster/platform/garage/resources/garage_init_test.py#L292-L339)

## Deployment and source inventory

- Fresh install needs GarageNode discovery, schedulable nodes, persistent storage and destination namespaces/Secrets. Factory Argo retries namespace ordering and ignores generated Secret data. Removing a declaration can leave credentials and objects behind. Reverting this document alone has no storage effect. [crd.yaml L1-L35](../../projects/home-cluster/platform/garage/resources/crd.yaml#L1-L35) · [garage.yaml L121-L155](../../projects/home-cluster/platform/garage/resources/garage.yaml#L121-L155) · [application.yaml L1-L42](../../projects/factory/buckets/application.yaml#L1-L42) · [keys.yaml L7-L33](../../projects/factory/buckets/resources/keys.yaml#L7-L33) · [garage_init.py L717-L724](../../projects/home-cluster/platform/garage/resources/garage_init.py#L717-L724) · [garage_init.py L859-L891](../../projects/home-cluster/platform/garage/resources/garage_init.py#L859-L891)

- Argo source, destination, retry and retention [application.yaml L1-L41](../../projects/home-cluster/platform/garage/application.yaml#L1-L41)

- Deployment resource membership [kustomization.yaml L1-L5](../../projects/home-cluster/platform/garage/kustomization.yaml#L1-L5)

- Build and test inputs [BUILD L1-L85](../../projects/home-cluster/platform/garage/resources/BUILD#L1-L85)

- Bootstrap identity, RBAC, secret initialization and periodic reconcile [bootstrap.yaml L1-L172](../../projects/home-cluster/platform/garage/resources/bootstrap.yaml#L1-L172)

- Namespace permission ceilings [bucket-owners.json L1-L31](../../projects/home-cluster/platform/garage/resources/bucket-owners.json#L1-L31)

- Fail-closed policy and binding [claim-admission.yaml L1-L74](../../projects/home-cluster/platform/garage/resources/claim-admission.yaml#L1-L74)

- Namespaced discovery object schema [crd.yaml L1-L35](../../projects/home-cluster/platform/garage/resources/crd.yaml#L1-L35)

- Snapshot service network isolation [garage-snapshots-network-policy.yaml L1-L97](../../projects/home-cluster/platform/garage/resources/garage-snapshots-network-policy.yaml#L1-L97)

- Single-copy engine configuration [garage-snapshots.toml L1-L35](../../projects/home-cluster/platform/garage/resources/garage-snapshots.toml#L1-L35)

- Snapshot Jobs, services, workload and storage [garage-snapshots.yaml L1-L475](../../projects/home-cluster/platform/garage/resources/garage-snapshots.yaml#L1-L475)

- Primary replication, discovery and listeners [garage.toml L1-L49](../../projects/home-cluster/platform/garage/resources/garage.toml#L1-L49)

- Primary discovery permissions, services, workload and storage [garage.yaml L1-L252](../../projects/home-cluster/platform/garage/resources/garage.yaml#L1-L252)

- Provisioning and repair implementation [garage_init.py L1-L1026](../../projects/home-cluster/platform/garage/resources/garage_init.py#L1-L1026)

- Authorization, lifecycle, recovery and manifest regression cases [garage_init_test.py L1-L1333](../../projects/home-cluster/platform/garage/resources/garage_init_test.py#L1-L1333)

- Deployment resource membership [kustomization.yaml L1-L41](../../projects/home-cluster/platform/garage/resources/kustomization.yaml#L1-L41)

- Primary client and administrative traffic rules [network-policy.yaml L1-L177](../../projects/home-cluster/platform/garage/resources/network-policy.yaml#L1-L177)

- Edge HTTPRoute references to website and S3 Services [reference-grant.yaml L1-L20](../../projects/home-cluster/platform/garage/resources/reference-grant.yaml#L1-L20)

- Argo source, destination, retry and retention [application.yaml L1-L42](../../projects/factory/buckets/application.yaml#L1-L42)

- Deployment resource membership [kustomization.yaml L1-L5](../../projects/factory/buckets/kustomization.yaml#L1-L5)

- Build and test inputs [BUILD L1-L8](../../projects/factory/buckets/resources/BUILD#L1-L8)

- Archive Secret and named Role binding [authentik.yaml L1-L35](../../projects/factory/buckets/resources/authentik.yaml#L1-L35)

- Five Discord credentials and restricted updater [discord.yaml L1-L88](../../projects/factory/buckets/resources/discord.yaml#L1-L88)

- Attachment and evidence credentials and updater [keys.yaml L1-L48](../../projects/factory/buckets/resources/keys.yaml#L1-L48)

- Deployment resource membership [kustomization.yaml L1-L8](../../projects/factory/buckets/resources/kustomization.yaml#L1-L8)

- Separate OIDC credential and Authentik updater [oidc.yaml L1-L38](../../projects/factory/buckets/resources/oidc.yaml#L1-L38)
