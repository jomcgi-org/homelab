# Grimoire private data

The [grimoire-data](../data/) Application runs
Grimoire's private database, object keys and runtime identities on the factory
cluster. Design and reasons: [ARCHITECTURE.md](../ARCHITECTURE.md).

## Quickstart

```bash
ci test -- //projects/grimoire/deploy:restore_test   # restore a synthetic dump and a hub-script dump
ci test -- //projects/grimoire/data:provisioning_test   # pin peers, keys and logins
```

## Identities and peers

```mermaid
flowchart LR
  api[grimoire-api] -->|5432| db[(grimoire)]
  worker[grimoire-worker] -->|5432| db
  api -->|3900, corpus read key, campaign readwrite key| private[grimoire-private]
  api -->|3900, readwrite key| derivatives[grimoire-derivatives]
  worker -->|3900, readwrite key| private
  api -->|8080| embed[inference embeddings]
  worker -->|8080| embed
  owner[grimoire-restore] -->|5432| db
  owner -->|5432| recovered[(grimoire-recovered)]
  owner -->|443, read key| r2[R2 grimoire/migration/]
  check[grimoire-migration-check] -->|443, read key| r2
  copy[grimoire-object-copy] -->|443, read key| r2
  copy -->|3900, readwrite key| private
  db -->|3900, WAL and base backups| backups[grimoire-backups]
  recovered -->|3900, read key| backups
```

The data chart's base policy gives `grimoire-api` and `grimoire-worker` the
database on 5432 and Garage on 3900. The cluster-wide baseline allows the lookup
of cluster names. A pod that needs another name has it in its own policy:
`factory-auth.jomcgi.dev` for the campaign API, `challenges.cloudflare.com` for
the corpus API, and the R2 host for the restore, the migration check and the
object copy. The deployed
`grimoire-campaign` chart adds `grimoire-campaign` egress to the edge Gateway's
internal HTTPS listener (`edge` on port 10443, for `factory-auth.jomcgi.dev`
JWKS via the `factory-auth-internal` ClusterTrustBundle) and to
`factory-itsaplan-api.factory.svc:3000` (`feedbackFiling.enabled: true`). The
restore and grants Jobs run as `grimoire-restore`. All Garage buckets are
private, and none has a public mirror. The R2 peer is the exact host
`7c56b458cd657d96b095c63d181c051f.r2.cloudflarestorage.com`. Only the
restore's `fetch` container, the migration check and the object copy hold the
R2 key. The object copy has its own Garage key and no database login. Workers can reach the embedding pods on TCP 8080.
The search API needs both the `grimoire-api` service account and the pod label
`app.kubernetes.io/name: grimoire-campaign` for the same access. The corpus reader
uses the shared account with its own `grimoire-corpus` pod label.

Garage must reconcile both image claims before the API serves images. Import
`grimoire-api-s3` into the API environment and import `grimoire-derivatives-s3`
with the `envFrom` prefix `DERIVATIVES_`. Removing the derivatives claim leaves
the protected Secret, Garage key, bucket and cached images in place.
The image route returns 503 while a setting of either Secret is absent.
The campaign API imports `grimoire-campaign-s3` in place of `grimoire-api-s3`.
That key reads and writes `grimoire-private`, because the API writes DM
handout uploads there.

## Inputs

| Input | Where it comes from | Used for |
| --- | --- | --- |
| `grimoire-app` | The operator, at initdb | The owner login `grimoire_restore` |
| `grimoire-api-login`, `grimoire-worker-login`, `grimoire-corpus-login` | `grimoire-db-init` generates each password once | The runtime logins; the operator sets each role's password |
| `grimoire-*-s3` | garage-init, from the claims in `storage.yaml` | One scoped Garage key for each user |
| `grimoire-migration-r2` | 1Password item `grimoire-migration-r2`: an R2 API token with Object Read only on bucket `grimoire`, fields `access-key-id` and `secret-access-key` | The restore's fetch, the migration check and the object copy |
| A run under `migration/` in R2 bucket `grimoire` | The hub CronWorkflow `grimoire-migration-dump` ([HOME-484](https://factory-plan.jomcgi.dev/factory/issue/HOME-484)) | The restore, the migration check and the object copy |

## The hub migration run

No factory identity can read the hub. The hub CronWorkflow
`grimoire-migration-dump` ([template at tag `hub-final`](https://github.com/jomcgi-org/homelab/blob/hub-final/projects/monolith/chart/templates/grimoire-migration-dump.yaml),
script copy [hub-dump.sh](hub-dump.sh)) wrote one run under `migration/<run id>/` of the private R2 bucket
`grimoire`. The run id is a UTC timestamp, such as `20261119T120000Z`.

| Object | Contents |
| --- | --- |
| `grimoire.dump` | `pg_dump -Fc` of schema `grimoire` |
| `vector.metadata` | The source's pgvector version and schema |
| `source.inventory` | [inventory.sql](inventory.sql) on the source, in the dump's snapshot |
| `objects/<key>` | A copy of each object in the bucket outside `migration/` |
| `missing-references.txt` | Each `s3://` location that a row in the dump's snapshot references and the copy lacks |
| `SHA256SUMS` | The SHA-256 of each object above, read back from R2. Each object matches its source, or the run stops |

The job writes `SHA256SUMS` last. A run without it is incomplete, and the
factory jobs ignore it. Each run holds copyrighted book text, so it stays in
the private bucket. No route serves `migration/`.

### Start a hub run

The hub is retired (HOME-262), so no new hub run can start. A new run needs
the hub restored first. The job log ended with `wrote
s3://grimoire/migration/<run id>/ with N objects (B bytes); M referenced
objects missing`.

### Check a run

The HOME-746 check ran once on 2026-11-21 and its result is recorded there.
For a later run, start the suspended CronJob's template on demand. It reads
every object of the newest complete run and compares it with `SHA256SUMS`:

```sh
job=grimoire-migration-check-$(date -u +%Y%m%d%H%M%S)
kubectl -n grimoire create job "$job" --from=cronjob/grimoire-migration-check
kubectl -n grimoire wait "job/$job" --for=condition=Complete --timeout=4h
kubectl -n grimoire logs "job/$job"
```

A good run logs `run migration/<run id>: N objects match SHA256SUMS` and
`M referenced objects missing`. Any other object or digest fails the Job.


## Operate

### Change a grant

The `grimoire-db-grants` PostSync Job runs
[schema.sql](../data/resources/schema.sql) first, then
[grants.sql](../data/resources/grants.sql) as
`grimoire_restore` after every sync. The runtime logins read and write rows
and call `nextval`. They cannot call `setval`, own nothing and cannot create
objects. The Job replaces a grant made by hand, so change a grant in
`grants.sql`.

`grimoire_corpus`, the login of the corpus routes, has SELECT on the tables
that `grants.sql` lists and nothing else. Row security hides the rows of a
campaign's own entities from it. Add a table to that list before a corpus route
reads it, or the route answers 500.

### Restore a dump

[restore.sh](restore.sh) refuses a database that has tables. It also refuses
a dump with a NOT VALID foreign key before it imports anything, so the target
stays empty for a retry. It restores the dump as `grimoire_restore` in one
transaction, then counts the valid foreign keys and pgvector indexes against
the dump. With `SOURCE_INVENTORY`, it then compares the target's inventory
with the source's. CI runs it on a synthetic dump and on the output of the hub
dump script.

The `grimoire` Application deploys the CronJob `grimoire-restore`
([restore-cronjob.yaml](restore-cronjob.yaml)) and the ConfigMap that
[kustomization.yaml](kustomization.yaml) generates from `restore.sh`,
`migration.sh` and `inventory.sql`. The CronJob is suspended, so a sync
starts nothing. Each run gets its own volume.

```mermaid
flowchart LR
  create[kubectl create job] --> fetch[fetch: newest complete run from R2]
  fetch -->|SHA-256 matches SHA256SUMS| restore[pg-restore: restore.sh]
  restore -->|inventory matches source.inventory| done[log lines, then the volume is deleted after 1 day]
```

1. Start a hub run and check it (above).
2. Start a restore and follow its log:

   ```sh
   job=grimoire-restore-$(date -u +%Y%m%d%H%M%S)
   kubectl -n grimoire create job "$job" --from=cronjob/grimoire-restore
   kubectl -n grimoire logs -f "job/$job" -c fetch
   kubectl -n grimoire logs -f "job/$job" -c pg-restore
   ```

3. Read the log lines `restored with N valid foreign keys and M valid
   pgvector indexes` and `the restored database matches the source
   inventory`.
4. Sync the `grimoire` Application. `grimoire-db-grants` then opens the
   restored tables to `grimoire_corpus`. Until then the corpus routes answer
   500.
5. Delete the run: `kubectl -n grimoire delete job "$job"`. This deletes the
   dump with the run's volume. Otherwise the Job and its volume go 1 day after
   the run ends.

restore.sh compares the inventories after the commit, so a mismatch leaves
the restored tables. The comparison leaves out the pgvector version line,
because the version check accepts a later patch.

### Copy the objects

The CronJob `grimoire-object-copy`
([object-copy-cronjob.yaml](object-copy-cronjob.yaml)) copies each
`objects/<key>` of the newest complete run to `<key>` in the Garage bucket
`grimoire-private`. The hub is retired, so the run in R2 and the
[backup mirror](../../home-cluster/platform/backup-mirror/README.md) hold the
only other copies. The CronJob is suspended, so a sync starts nothing.

```mermaid
flowchart LR
  create[kubectl create job] --> list[SHA256SUMS lists every object of the run]
  list --> copy[copy objects/ to grimoire-private]
  copy --> check[read each copy back and compare its SHA-256]
  check --> done[log line with the object count]
```

1. Start a copy and follow its log:

   ```sh
   job=grimoire-object-copy-$(date -u +%Y%m%d%H%M%S)
   kubectl -n grimoire create job "$job" --from=cronjob/grimoire-object-copy
   kubectl -n grimoire logs -f "job/$job"
   kubectl -n grimoire wait "job/$job" --for=condition=Complete --timeout=6h
   ```

2. Read the log lines `run migration/<run id>` and `run migration/<run id>:
   N objects in grimoire-private match SHA256SUMS`. N is the count of
   `objects/` lines in the run's `SHA256SUMS`.

A missing object or a wrong digest fails the Job, and the log names each key.
The log holds keys and counts only. A second run copies only an object that
is missing or differs, and it checks every object again. The copy deletes
nothing: an object that a worker wrote under another key stays. An object
that a worker changed under a hub key goes back to the hub's bytes.

### Restore a backup

The `grimoire` Cluster archives WAL to `s3://grimoire-backups/grimoire-v1`.
`grimoire-daily` takes a base backup at 03:15 UTC. The retention is 3 days.

1. Stop the Grimoire writers.
2. Wait for a completed Backup after the last write. Record its name.
3. In a one-shot change, add `recovery.yaml` to `resources` in
   [kustomization.yaml](kustomization.yaml). The `grimoire-data` resources
   include this directory, so the Application deploys
   [recovery.yaml](recovery.yaml).
4. Wait until Cluster `grimoire-recovered` is healthy. It reads backups with the read-only `grimoire-recovery-s3` key.
5. From a pod that runs as `grimoire-restore`, run `inventory.sql` on `grimoire` and on `grimoire-recovered`.
6. Compare the two outputs. They must match.
7. In the next change, remove `recovery.yaml` from that `resources` list.
   The Application prunes `grimoire-recovered`.

## Pre-session checklist

Run these read-only checks from the operator workstation with
`KUBECONFIG=~/.kube/factory-sessions.yaml` before a live game session:

1. **Friend sign-in and invitations.**
   - Friends in one of the five allowlisted Discord servers can sign in at
     `https://grimoire.jomcgi.dev` with Discord (enrolling MFA on first sign-in
     unless listed in `factory-mfa-exempt`).
   - While `GRIMOIRE_INVITATION_ENROLLMENT_ENABLED` is `false`, each player must
     sign in at `https://grimoire.jomcgi.dev` once before the DM creates their
     campaign invite or join link.
   - Friends outside the allowlisted Discord servers need a single-use
     `grimoire-enrollment` invitation created through the Authentik admin UI
     port-forward.
2. **Campaign API and Argo CD sync.**
   - Confirm `grimoire` and `grimoire-campaign` are `Synced` and `Healthy`, and
     that `deploy/grimoire-campaign` is `1/1` with no restart loop:
     `kubectl -n grimoire get deploy,pods`.
   - Confirm the anonymous join landing answers `200` and `/` redirects to
     Authentik: `curl -sI https://grimoire.jomcgi.dev/join`.
3. **Database health and backups.**
   - Confirm CNPG cluster `grimoire` is healthy and its last daily backup
     succeeded: `kubectl -n grimoire get cluster,scheduledbackup,backup`.
   - Note that `grimoire` runs one instance (`enablePDB: false`) and
     `grimoire-campaign` runs one replica (`connectionLimit: 16` per role caps
     multi-replica scaling until SQLAlchemy pool limits or role limits change).
     Avoid draining the database node or the API pod's node during play.
4. **Node disk headroom and alerts.**
   - Check Prometheus alerts for `NodeDiskFilling` on the API pod's node
     (warning at 72%) and clear caches with
     `projects/home-cluster/nodes/node-disk-gc.sh --apply` if needed.
5. **Storage and handouts.**
   - Confirm the latest `garage/garage-bootstrap` Job reconciled
     `grimoire-campaign-s3` (`grimoire-private`, readwrite) and
     `grimoire-derivatives-s3` (`grimoire-derivatives`, readwrite), and that
     `GRIMOIRE_S3_BUCKET` on `deploy/grimoire-campaign` is `grimoire-private`.

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| `grimoire-db-init` waits, then the sync fails | garage-init has not filled `grimoire-backup-s3` | Check CronJob `garage/garage-bootstrap`, then sync `grimoire` again |
| `grimoire-db-grants` fails: role does not exist | The operator has not created the managed roles yet | The Job retries. Read the role errors in the Cluster status |
| `restore only into an empty database` | The target has tables | Restore into a new database |
| `no complete run under R2:grimoire/migration/` | No hub run has written `SHA256SUMS` | Start a hub run and wait for it to succeed |
| `fetch` fails with `AccessDenied` or `CreateContainerConfigError` | Secret `grimoire-migration-r2` is missing or its token cannot read bucket `grimoire` | Check the `grimoire-migration-r2` OnePasswordItem status and the token's bucket scope |
| `sha256sum` reports `FAILED` in `fetch` | An input differs from the run's `SHA256SUMS` | Run the migration check, then start a new hub run |
| `the run holds F objects and SHA256SUMS lists L` | The run's `objects/` prefix and its `SHA256SUMS` differ | Run the migration check. Nothing was copied |
| The copy logs `AccessDenied` or `Forbidden` for `GARAGE` | garage-init has not filled `grimoire-object-copy-s3`, or its key cannot write `grimoire-private` | Check CronJob `garage/garage-bootstrap`, then start the copy again |
| After the copy, the log names a key with `file not in` or a hash error | Garage lacks that object, or its bytes differ from `SHA256SUMS` | Start the copy again. If the key fails again, run the migration check |
| `differs from the source inventory` | The restored rows, sequences, indexes or keys differ from the hub's | Read the listed lines. Sequence lines alone come from writes during the hub run |
| `NOT VALID foreign keys in the dump` | The source has a foreign key that was never validated | Fix the orphan rows, run `ALTER TABLE ... VALIDATE CONSTRAINT` on the source, then dump again |
| `pgvector ... differs from the source's` | The target's pgvector schema differs, or its version is older or on another minor version than the source | Change the operator's pgvector image to the source's minor version, at the same or a later patch |
