# Factory public mirror

This chart owns the Garage bucket `factory-public` and its mirror to the
Cloudflare R2 bucket `factory-public`, which is public at
`https://factory-data.jomcgi.dev` (HOME-243). It is the first consumer of the
factory Helm library's `buckets:` field
([library README](../shared/helm/factory-library/README.md), HOME-137).
Argo CD deploys it in namespace `factory-public` through
`projects/home-cluster/platform/kustomization.yaml`.

```mermaid
flowchart LR
  publisher["Publisher (HOME-213)"] -- write --> garage[("Garage factory-public")]
  health["health CronJob (HOME-260)"] -- "write health.json" --> hgarage[("Garage factory-health")]
  garage -- "root mirror, daily at 05:40 UTC" --> r2[("R2 factory-public")]
  hgarage -- "copy-keys mirror, every minute, health.json only" --> r2
  warnings["scotland-connector warnings CronJob (HOME-1089)"] -- "write warnings.json" --> wgarage[("Garage weather-warnings")]
  wgarage -- "copy-keys mirror, every minute, warnings.json only" --> r2
  sources[("Garage stars-forecast, hikes, roadworks and ukv-summits")] -- "read-only, one mirror each, under its prefix" --> r2
  r2 --> cdn["factory-data.jomcgi.dev"]
```

## Values

The chart has three `buckets:` entries in `chart/values.yaml`: `factory-public`
with its mirror, `factory-health` for the health publisher, and
`weather-warnings`, which this release only reads. The mirror
also lists the Garage buckets `stars-forecast`, `hikes`, `roadworks` and
`ukv-summits` in
`public.sources`. They render:

- a Garage bucket claim and key Secret for each entry, which garage-init fills;
- the root mirror CronJob, the copy-keys mirror CronJob for `health.json` and
  `warnings.json`, and one CronJob for each source (stock
  `rclone/rclone`, pinned by digest), each under its own ServiceAccount with
  no token mounted;
- a read-only Garage claim on each source bucket, which writes nothing;
- one `OnePasswordItem` for each mirror, all for
  `vaults/k8s-homelab/items/factory-r2-public-mirror` (fields
  `access-key-id`, `secret-access-key` and `s3-api-endpoint`);
- a network policy that allows egress only to Garage on 3900, the R2 S3
  endpoint on 443, and DNS;
- an admission rule for each mirror that lets only its ServiceAccount mount
  its R2 Secret.

Each root run copies every object except `manifest.json`, `health.json`,
`warnings.json`, `stars-forecast/`, `hikes/`, `roadworks/` and `ukv-summits/` with
`Cache-Control: public, max-age=31536000, immutable`. Then it uploads the
`manifest.json` that it saved before the copy, with
`Cache-Control: public, max-age=60`. Only then does it delete the R2 objects
that Garage held at neither of its two listings
([library steps](../shared/helm/factory-library/README.md#buckets-and-public-mirrors)).
Each source mirror uses the same steps under its prefix.

The root mirror runs once a day at 05:40 UTC, after the storyboard publisher's
05:17 UTC run and its 15-minute deadline. Each run lists all of R2 `factory-public`, and the cost of a
listing grows with the number of objects (HOME-2563). The copy-keys mirror
(`public.copyKeysSchedule`) copies `health.json` and `warnings.json` every
minute and never lists R2. The admission guard refuses a root mirror Job that
a person starts. To publish before the next daily run, change `public.schedule`
in a PR.

The publisher gets write access through its own `buckets:` entry without
`public:`. Only this namespace holds the R2 token (HOME-492). Each source
mirror copies one writer's Garage bucket under its prefix of R2
`factory-public`, and the library adds that prefix to the root mirror's
excludes ([library rule](../shared/helm/factory-library/README.md#one-public-r2-bucket)):

| Source bucket | Writer chart | Public manifest | Activated by |
| --- | --- | --- | --- |
| `stars-forecast` | `projects/stars-forecast` | `https://factory-data.jomcgi.dev/stars-forecast/latest.json` | HOME-478 |
| `hikes` | `projects/hikes` | `https://factory-data.jomcgi.dev/hikes/latest.json` | HOME-477 |
| `roadworks` | `projects/hikes` | `https://factory-data.jomcgi.dev/roadworks/latest.json` | HOME-1123 |
| `ukv-summits` | `projects/hikes` | `https://factory-data.jomcgi.dev/ukv-summits/latest.json` | HOME-1118 |

To pause Stars or Hikes, remove its name from the Application's
`activeRetainedSources`. R2 keeps the last published generation. To add a writer, add a `public.sources`
entry here. The writer chart keeps a Garage bucket without `public:`.

## Factory health

The `health` CronJob publishes factory health as static data, so public
readers never call the cluster
([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-260#comment-3909)).
Every 2 minutes it checks two components:

| Component | Up when |
| --- | --- |
| `factory-cluster` | The Argo CD `argocd` Application is Healthy and reconciled within 15 minutes. It reads that one Application with a get-only Role in `argocd`. |
| `jomcgi-site-worker` | The jomcgi.dev Worker's latest Cloudflare deployment has a deployment ID and a creation time no later than the moment the Cloudflare response arrived. |

Then it writes `health.json` to the Garage bucket `factory-health` with its
own signed PUT. Each entry shows only the component name and its up or down
state: no versions, error text, internal hostnames or secrets
([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-260#comment-4485)).

```json
{"status": "healthy", "generatedAt": "2026-11-19T08:00:00Z",
 "components": [{"name": "factory-cluster", "state": "up"},
                {"name": "jomcgi-site-worker", "state": "up"}]}
```

A failed read or a missing input makes that component `down` and the
`status` `unhealthy`.

The publisher's Garage key has write access to `factory-health` only. It has
no access to `factory-public`. The copy-keys mirror reads `health.json` from
`factory-health` with its own read-only key (`public.copyKeys`). The root
mirror leaves the key out. The copy-keys mirror copies it to
`https://factory-data.jomcgi.dev/health.json` with
`Cache-Control: public, max-age=60`. The file is at most about 4 minutes old:
2 minutes between writes, 1 minute between mirror runs and 60 s of cache.
The mirrors stay the only writers to R2.

`warnings.json` follows the same path. The scotland-connector warnings job
writes Met Office regional warnings to Garage `weather-warnings` every minute
with a write-only key from its own claim. The copy-keys mirror copies the
object to `https://factory-data.jomcgi.dev/warnings.json`, and the Scotland
connector reads that R2 object. Joe approved public collection and publication
of the warning text and links, with attribution, on 2026-12-02 (HOME-1089).

The Worker check reads
`/accounts/<account>/workers/scripts/jomcgi-site/deployments` with a
read-only token from 1Password item `factory-health-cloudflare` (fields
`api-token` and `account-id`; permission Account, Workers Scripts, Read).
Until that item exists, `jomcgi-site-worker` is `down`.

The factory Prometheus alerts on the public file:
`FactoryHealthUnhealthy` and `FactoryHealthStale`
([runbook](../home-cluster/README.md#factoryhealthunhealthy-factoryhealthstale)).

### Alert check

The chart value `healthAlertTest: true` adds the component `alert-test`,
always `down`. The chart default is `false`. To check the alert path after a
rollout:

1. In a PR, add `valuesObject: {healthAlertTest: true}` under
   `spec.source.helm` in `deploy/application.yaml`.
2. After Argo CD syncs, wait for `"status":"unhealthy"` with `alert-test`
   in `curl -s https://factory-data.jomcgi.dev/health.json`. It takes about
   4 min.
3. About 5 min later, Discord gets one `FactoryHealthUnhealthy` message that
   names `alert-test`.
4. In a second PR, remove that `valuesObject` line.
5. When the file shows `healthy` again, Discord gets the resolved message.

## Credential check

The `cloudflare-exporter` Deployment checks the `factory-health-cloudflare`
token every minute, for the `CloudflareCredentialRefused` alert
([runbook](../home-cluster/README.md#factoryegressipchanged-cloudflarecredentialrefused)).
`templates/cloudflare-exporter.yaml` passes it `files/cloudflare_exporter.py`,
a copy of the Prometheus script that `public_test` checks byte for byte.
The check reads the Worker's deployments. The exporter writes nothing and
reads no egress IP. The pod takes the token only, has no Kubernetes API
token, and reaches only `api.cloudflare.com` on 443. It is a plain template:
the factory library adds Garage egress to every workload of a chart with
buckets.

The exporter does not test the R2 mirror key. That key can write and delete
all of bucket `factory-public`, so only the mirror CronJobs hold it.
`public_test` checks that no other workload takes its Secrets. A refused R2
key shows through `FactoryEgressIPChanged` and `FactoryHealthStale`.

## Before the mirror runs

The mirror runs (`public.suspend: false`) since these checks passed on
2026-11-18 (HOME-243). `rclone sync` deletes from R2 every object that Garage
does not have, so check them again before the mirror runs after a stop or a
change of bucket or token. Record the result without credential values:

1. The 1Password operator syncs the item into the Secret with the three fields.
2. The endpoint is
   `https://7c56b458cd657d96b095c63d181c051f.r2.cloudflarestorage.com`, and
   the token can read and write objects only in R2 bucket `factory-public`.
   The token accepts only IPv4 clients from the home network: a request over
   IPv6 gets `AccessDenied`, even on `factory-public`.
3. An authenticated listing shows that R2 bucket `factory-public` holds
   nothing that must be kept.
4. The mirrors of this chart are the only writers to R2 bucket
   `factory-public`. Every key has one writer: the root mirror, or the
   source mirror that owns the key's prefix. Another job that writes to the
   R2 bucket directly loses its objects at the next sync. The hub trips
   export wrote `trips/photos/` to R2 `factory-public` directly when
   `TRIPS_EXPORT_PUBLIC_ENABLED` was `true`. The hub is retired (HOME-262),
   so it no longer runs.

Then set `public.suspend: false` in a PR. To stop the mirror, set it to
`true`: R2 keeps what it has.

**End state.** Every public object reaches R2 through Garage: a job writes
to the Garage bucket `factory-public` through its own `buckets:` entry, and
this mirror copies it to R2. The trips export moves its public photos to
Garage that way (HOME-242, HOME-258). Then no job writes to the R2 bucket
directly.

## Activation record

On 2026-11-18, before the mirror was turned on, the checks above ran
read-only with the credentials in the synced Secret
`factory-public-factory-public-mirror-r2`, over IPv4. No credential was
printed, and no object was created or deleted.

| Check | Result |
| --- | --- |
| 1. Secret fields | `OnePasswordItem` Ready; the Secret has the three fields. |
| 2. Endpoint | `s3-api-endpoint` equals the account endpoint above. |
| 2. Token identity | Cloudflare `GET /accounts/<account>/tokens/verify` with the Secret's `token`: active, no expiry, and its id equals `access-key-id`. |
| 2. Bucket admin | ListBuckets: `AccessDenied`. R2 needs an admin token to list or create buckets. |
| 2. Write and delete in `factory-public` | A multipart upload started and was aborted (a write that stores no object): allowed. DeleteObject on a key that does not exist: 204 (allowed). |
| 2. Other buckets (`stars`, `monolith-trips`, `monolith-public`) | ListObjects, the multipart write and DeleteObject: all `AccessDenied`. |
| 3. Destination listing | ListObjects on `factory-public`: allowed, 0 objects. |
| 4. One writer | `hub-final:projects/monolith/chart/values.yaml` sets `TRIPS_EXPORT_PUBLIC_ENABLED: "false"`; R2 has no `trips/` objects. |

No credential the factory may use can read the token's permission policy.
Joe accepted the checks above as enough evidence of the write scope and
approved activation with this token
([decision](https://github.com/jomcgi-org/homelab/pull/8240#issuecomment-6981467603)).

## Live check

After the mirror runs:

1. Argo CD shows the Application Synced and Healthy, and the key and R2
   Secrets have data.
2. A test object put into Garage `factory-public` appears at
   `https://factory-data.jomcgi.dev/<key>` after the next root run, with the
   immutable `Cache-Control`.
3. A `manifest.json` written after it appears with `max-age=60`.
4. After you delete both from Garage, the next run removes them from R2.
   Check with an authenticated listing, because the CDN can keep a cached
   copy.

## Validation

```bash
ci test -- //projects/factory-public/...
```

`chart:public_test` renders the chart and checks the `buckets:` entries, the
source mirrors, the rendered resources and the Application. The admission
rules are tested in
`//projects/shared/helm/factory-library/admission:admission_test`.

### Enabling generation retention

1. Sync the writer Application overrides before CI advances the chart pins.
   Keep Hikes `suspendWriters: true` and Stars `refreshEnabled: false`.
   Wait for running manifest publishers to finish.
2. After CI publishes all three charts and both writer images, sync
   factory-public. Verify both source mirror templates exclude
   `retention.json` and wait for Jobs using older templates to finish.
3. Sync the writer charts with the overrides in place. Verify Garage granted
   each writer read/write access to its payload and private state buckets.
   Hikes uses `hikes` and `hikes-state`. Stars uses `stars-forecast` and
   `stars-state`.
4. Remove the writer overrides. After each writer and its mirror succeed,
   fetch every payload referenced by each public `latest.json` and confirm
   both public prefixes return 404 for `retention.json`.

### Rolling back the Hikes and Stars mirrors

Keep the Application's Helm values when lowering the factory-public chart pin.
They suspend both source CronJobs on the legacy chart. The root mirror still
excludes both prefixes, so R2 keeps the last public manifests and their
payloads. Only the retention-aware chart reads `activeRetainedSources` and
resumes these mirrors. To pause either upgraded mirror, remove its name from
that list. Allow active Jobs to finish before changing the pin. Resume with a
retention-aware chart so the first replacement also protects readers holding
the manifest served during the pause.
