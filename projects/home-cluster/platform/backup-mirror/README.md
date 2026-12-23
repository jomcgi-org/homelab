# Off-cluster R2 backup mirror

Each day at 04:00 UTC, a job copies nine Garage buckets to one private Cloudflare R2
bucket. The job encrypts each object before it leaves the cluster.

| Directory in R2 | Garage bucket | Holds | Key that can write to the bucket |
| --- | --- | --- | --- |
| `factory-db` | `factory-db-backups` | Database backups | `factory-db/factory-db-s3` |
| `temporal-db` | `temporal-db-backups` | Database backups | `temporal-db/temporal-db-s3` |
| `authentik-pg` | `authentik-pg-backups` | Database backups | `authentik/authentik-pg-s3` |
| `home-assistant` | `home-assistant-backups` | Volume archives | `home-assistant/home-assistant-backups-s3` |
| `grimoire` | `grimoire-backups` | Database backups | `grimoire/grimoire-backup-s3` |
| `grimoire-private` | `grimoire-private` | Books and handouts | `grimoire/grimoire-worker-s3` |
| `bosun-notes` | `bosun-notes` | Notes vault | `factory-discord/bosun-notes-s3` |
| `bosun-artifacts` | `bosun-artifacts` | Artifact pages | `factory-discord/bosun-artifacts-s3` |
| `factory-itsaplan` | `factory-itsaplan` | Attachments of the tracker | `factory/factory-itsaplan-s3` |

```mermaid
flowchart LR
    G["Garage<br/>nine buckets"] -->|new objects| C["rclone crypt<br/>password from 1Password"]
    C -->|encrypted content| R["R2 bucket<br/>locked for 13 days"]
    R -->|read back and decrypt| K{"Same bytes<br/>as Garage?"}
    K -->|no| F["The Job fails"]
    K -->|yes| D["Delete copies older than 14 days<br/>that Garage no longer holds"]
```

- **Cloudflare cannot read an object.** It can see the size of each one, and the names
  in the first six directories. 1Password holds the password. Without it, nobody can
  restore a copy.
- **A copy is final.** The job copies only new objects. Its token can also overwrite
  and delete, so a
  [bucket lock](https://developers.cloudflare.com/r2/buckets/bucket-locks/) refuses
  both for 13 days. The token cannot change the lock.
- **The last three directories get one zip file in each run.** It hides the names of the
  objects, because people choose them. The notes and the pages also change in place. The
  name of the file is the start time of the run, for example `20261224T040002.zip`. The
  job deletes it after 14 days. An empty bucket gets no file, and its old files stay. The
  job then fails, but not for `factory-itsaplan`, because a tracker can have no
  attachments.
- **Each run tests the copies.** It reads back the copy of each object that Garage
  holds, decrypts it and compares every byte. Only then does it delete old copies.
- **Each run tests the lock and the token.** It writes a small object to the directory
  `lock-test`, and tries to delete the oldest one of the last 12 days. It also tries to
  list another bucket, `factory-public`. The Job fails if R2 does not refuse both. It
  cannot test the client IP filter of the token.
- **Each Garage has its own directory in R2.** The name is the time when this Garage
  made the bucket `factory-db-backups`, for example `20261114T103321`. A rebuilt
  cluster makes new buckets. So its job cannot delete the copies of the lost cluster.
  A new `factory-db-backups` or another first source in
  [values.yaml](chart/values.yaml) starts a new directory too. Nothing prunes the old
  one.
- **A wrong delete in Garage can reach R2.** The job deletes a copy 14 days after its
  upload if Garage no longer holds the object, and it does not fail. It never deletes a
  copy in `grimoire-private`, because the books stay in Garage for years.
- **A restore can lose more than one day of data.** The job runs one time each day,
  and leaves out backups that are younger than 20 minutes.
- **No drill reads R2.** The weekly drills restore
  [`factory-db`](../../../factory/db/drill/recovery.yaml) and
  [`temporal-db`](../../../factory/temporal-db/drill/recovery.yaml) from Garage.

The job does not copy the other buckets in
[bucket-owners.json](../garage/resources/bucket-owners.json), the etcd snapshots or
the k3s server token.

## Activation

The Application ships staged off (`suspend: true`, `onepassword.enabled: false`).
An operator activates it:

1. Decide if the Discord archive may leave the cluster in encrypted form.
   `factory-db-backups` holds it.
   [server-agents.md](../../../factory/discord/server-agents.md) says that its rows
   stay in the cluster and that no job exports them. Change that text in the PR of
   step 6.
2. In Cloudflare R2, create the private bucket `factory-offsite-backups`, with no
   public domain and no r2.dev access. Add a bucket lock rule of 13 days for the
   whole bucket. Do not add a lifecycle rule that deletes objects: it would delete
   the last copies while the cluster is down.
3. Create an Object Read & Write token for this bucket only. Set its client IP
   filter to the home egress IPv4 address.
4. In the 1Password vault `k8s-homelab`, create the item
   `factory-r2-offsite-backups` with these fields:
   - `access-key-id` and `secret-access-key`
   - `s3-api-endpoint`:
     `https://7c56b458cd657d96b095c63d181c051f.r2.cloudflarestorage.com`
   - `crypt-password` and `crypt-salt`: 40 random letters and digits each. To change
     them later, use a new bucket.
5. Save the values of three Secrets of the namespace `factory` in 1Password:
   `factory-itsaplan`, `factory-itsaplan-admin` and `factory-itsaplan-joe-sessions`.
   The restored itsaplan needs them, and only the cluster holds them.
6. In `chart/values.yaml`, set `onepassword.enabled: true` and `suspend: false`
   through a reviewed PR.
7. Wait for the first Job. Kubernetes starts it at once, because the CronJob missed
   a run while it was suspended. The Job must end as Complete. It then also tested the
   lock and the token.
8. On a computer that is not in the cluster, copy one object and open it. This
   proves that the password in 1Password decrypts the copies:

   ```sh
   ./offsite.sh lsf --recursive OFFSITE:
   ./offsite.sh copy "OFFSITE:<object>" .
   ```

## Restore

[offsite.sh](offsite.sh) runs rclone on the decrypted copies. It needs a signed-in
1Password CLI and rclone (tested with 1.60.1 and 1.76.0), and nothing from the
cluster:

```sh
./offsite.sh lsf --recursive OFFSITE:
./offsite.sh copy "OFFSITE:<object>" .
```

The token in 1Password works only from the home address. In another place, first
create an Object Read only token for the bucket. Put its two values in
`RCLONE_CONFIG_R2_ACCESS_KEY_ID` and `RCLONE_CONFIG_R2_SECRET_ACCESS_KEY`.

### After the loss of the cluster

Argo CD builds what Git describes: empty databases. So change Git before the
[rebuild](../../README.md#bootstrap-and-rebuild).

If only Garage lost its data, skip steps 1, 2 and 4 to 6, but start the `port-forward`
of step 4. The databases and Home Assistant make new backups themselves.

1. Merge a PR that makes each database recover from the directory `from-r2` of its
   Garage bucket. Its new backups get a new `serverName`, because a database does not
   archive into a directory that holds other backups. Tests pin the old values, and
   `factory review` runs in the lost cluster. So an organization admin merges this PR
   past the checks, and a later PR corrects the tests.

   For `factory-db`, set these values in
   [cluster.yaml](../../../factory/db/resources/cluster.yaml). Use the new
   `serverName` in the [drill](../../../factory/db/drill/recovery.yaml) too:

   ```yaml
   spec:
     bootstrap:
       recovery: # replaces initdb and keeps its fields
         source: from-r2
         database: itsaplan
         owner: itsaplan
         secret:
           name: factory-db-itsaplan-login
     externalClusters:
       - name: from-r2
         plugin:
           name: barman-cloud.cloudnative-pg.io
           parameters:
             barmanObjectName: factory-db-backups
             serverName: from-r2
     plugins:
       - name: barman-cloud.cloudnative-pg.io
         enabled: true
         isWALArchiver: true
         parameters:
           barmanObjectName: factory-db-backups
           serverName: factory-db-v2
   ```

   For `temporal-db`, do the same in its
   [cluster.yaml](../../../factory/temporal-db/resources/cluster.yaml) and its
   [drill](../../../factory/temporal-db/drill/recovery.yaml). Keep the fields of its
   own `initdb`. Its store is `temporal-db-backups`, and its new `serverName` is
   `temporal-db-v2`.

   For `grimoire`, change its
   [database.yaml](../../../grimoire/data/resources/database.yaml):
   - In `bootstrap`, `recovery` replaces `initdb`. It has the source `from-r2`, the
     database `grimoire` and the owner `grimoire_restore`, and no SQL.
   - Copy `externalClusters` from
     [recovery.yaml](../../../grimoire/deploy/recovery.yaml). Set its name and its
     `serverName` to `from-r2`.
   - In `backup`, the new `serverName` is `grimoire-v2`. Use it in `recovery.yaml` too.

   For `authentik-pg`, merge these values into the `cnpg` block of
   [values-factory.yaml](../authentik/chart/values-factory.yaml). Copy the two empty
   ones from `cnpg.backup`:

   ```yaml
   cnpg:
     bootstrap:
       recovery:
         source: from-r2
         database: authentik
         owner: authentik
     externalClusters:
       - name: from-r2
         barmanObjectStore:
           destinationPath:
           endpointURL:
           serverName: from-r2
           s3Credentials:
             accessKeyId: { name: authentik-pg-s3, key: AWS_ACCESS_KEY_ID }
             secretAccessKey: { name: authentik-pg-s3, key: AWS_SECRET_ACCESS_KEY }
             region: { name: authentik-pg-s3, key: AWS_REGION }
     backup:
       serverName: authentik-pg-v2
   ```

2. Do the rebuild. Each database repeats its recovery until it finds a base backup.
   Until then, this status is normal:
   `Cluster is unrecoverable and needs manual intervention`.
3. Find the directory of the lost cluster, `<garage>` in the next steps. Its name is
   the newest one from before the rebuild. The names of its base backups show their
   dates, and the newest must be from the last days before the loss:

   ```sh
   ./offsite.sh lsf OFFSITE:
   ./offsite.sh lsf --recursive --files-only --include backup.info "OFFSITE:<garage>"
   ```

4. With an operator kubeconfig, copy the backups of each database to Garage. A
   recovery starts when it finds a `backup.info`, so these files go last:

   ```sh
   kubectl -n garage port-forward svc/garage 3900 &
   export GARAGE_KEY_FROM=factory-db/factory-db-s3
   from="OFFSITE:<garage>/factory-db/factory-db-v1"
   to=GARAGE:factory-db-backups/from-r2
   ./offsite.sh copy --exclude backup.info "$from" "$to" &&
     ./offsite.sh copy "$from" "$to" &&
     ./offsite.sh lsf "$to/base"
   ```

   The last command lists the base backups that arrived. After an error, run the
   three commands again. An empty list means that `from` has a wrong name: rclone
   copies nothing then, and reports no error. For the other databases, take the bucket
   and the key from the table at the top.

5. Put the values from 1Password back in the three itsaplan Secrets
   ([guide](../../README.md#itsaplan)). If itsaplan already runs, delete its pods,
   because they hold the new keys. Authentik needs no old Secret: its blueprints write
   the new client secrets to the restored database.
6. Copy the newest archive of Home Assistant, and then the newest of Zigbee2MQTT:

   ```sh
   export GARAGE_KEY_FROM=home-assistant/home-assistant-backups-s3
   ./offsite.sh lsf --recursive "OFFSITE:<garage>/home-assistant"
   archive="home-assistant/home-assistant-<time>.tar.gz"
   ./offsite.sh copyto "OFFSITE:<garage>/home-assistant/$archive" \
     "GARAGE:home-assistant-backups/$archive"
   ```

   Then [restore each one by its name](../../../home-assistant/README.md#backup-and-restore),
   because the new cluster makes newer archives of the empty volumes. Do it on the same
   day: the nightly backup deletes each archive that is older than 30 days.
7. Copy the books of Grimoire, and then the newest zip file of the notes vault:

   ```sh
   export GARAGE_KEY_FROM=grimoire/grimoire-worker-s3
   ./offsite.sh copy "OFFSITE:<garage>/grimoire-private" GARAGE:grimoire-private

   export GARAGE_KEY_FROM=factory-discord/bosun-notes-s3
   ./offsite.sh lsf "OFFSITE:<garage>/bosun-notes"
   ./offsite.sh copy ":archive:OFFSITE:<garage>/bosun-notes/<time>.zip" GARAGE:bosun-notes
   ```

   Do the last three commands for `bosun-artifacts` and `factory-itsaplan` too. An
   rclone before 1.72 cannot read a zip file in R2. Then copy the file to the computer,
   open it, and copy its directory to Garage. A zip file holds no content types, so a
   browser can download a restored Markdown page and not show it.
8. Look for your data in each database, and for the objects in each bucket of step 7. An
   empty database is healthy too, and rclone reports no error for a wrong name.
9. After 14 days of new backups in R2, and only if step 8 found everything, delete what
   nothing prunes. For `from-r2`, use the port and the key of step 4, and do it for each
   database:

   ```sh
   ./offsite.sh purge GARAGE:factory-db-backups/from-r2
   ./offsite.sh purge "OFFSITE:<garage>"
   ```

If a database was already created empty, or if it recovered the wrong data, repeat
its recovery after steps 1 and 4:

1. Stop Argo CD for the Application, as in step 1 of the
   [Home Assistant guide](../../../home-assistant/README.md#backup-and-restore).
2. Delete the `Cluster`, and wait until its pods are gone. They archive one last WAL
   file when they stop.
3. Purge the directory of the new `serverName` from the Garage bucket, as in step 9
   above. If `from` had a wrong name, purge `from-r2` too, and do step 4 above again.
4. Start Argo CD for the Application. It makes the `Cluster` again. For `authentik-pg`,
   then delete the Authentik pods, because they hold the old database password.

## If the Job fails

- `contents differ` or `sizes differ`: Garage changed an object after its copy.
- `failed to authenticate decrypted block`: the copy is damaged, or the password
  changed.
- `0 backups in 12 objects`: the bucket in Garage holds no base backup and no archive.
  With `0 objects`, the bucket is empty.
- `parameter not set`: the Secret of this source has no key yet.
  [garage_init.py](../garage/resources/garage_init.py) fills it in a run every 10
  minutes, and its log names each refused key.
- `cannot read when Garage made factory-db-backups`: Garage did not answer, or the key
  of the job has no access to this bucket. The job then copies and deletes nothing.
- `R2 did not refuse: deletefile`: the bucket has no lock rule, or the rule has a prefix
  or less than 13 days. The job tests this after the copies.
- `R2 did not refuse: lsf`: the token can use other buckets. Make a new token.
- `R2 did not answer`: the request failed for another reason, which the message names.
  For `lsf`, look if the bucket `factory-public` still exists.

After a changed object or a damaged copy, the job keeps the first copy. It fails each
day until Garage deletes the object. This takes about 4 days for a database and 30
days for Home Assistant. The next backup is a complete new copy. For
`grimoire-private`, or to end the failure sooner, delete the copy with
`./offsite.sh deletefile`. The next run then copies the object again. R2 refuses to delete
a copy in its first 13 days. Then remove the lock rule, delete the copy, and add the rule
again. The last three directories need no repair: the next run makes a new file.
