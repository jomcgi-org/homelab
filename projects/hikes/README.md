# Hikes

The factory writer publishes WalkHighlands route facts and daylight hours from MET Norway. See the [architecture](ARCHITECTURE.md).

## Jobs

The schedules (UTC) follow the [met.no budget](../../docs/static-page-writers.md#metno-budget).

| Job | Runs | Does |
| --- | --- | --- |
| `hikes-bootstrap` | Argo CD Sync hook, wave 0, on every sync | If Garage has no `latest.json`, publishes the site's copy of the last generation again. If hills are on and `latest.json` names no hill index, adds the index. Otherwise it stops. |
| `hikes-catalogue` | `45 5 1 * *`, wave 1 | Merges WalkHighlands route metadata and summit names by route URL ([identity](ARCHITECTURE.md#route-identity)), and publishes the hill index. |
| `hikes-refresh` | `40 1-23/2 * * *`, wave 1 | Replaces each walk's daylight hours from met.no. |
| `hikes-prune` | `10 * * * *`, wave 1 | Removes elapsed hours. |
| `hikes-roadworks` | `15 3,15 * * *`, wave 1 | Publishes the nightly SRWR export to Garage `roadworks` (HOME-1123). |
| `hikes-ukv` | `50 * * * *`, wave 1 | Publishes UKV samples at each walk start to Garage `ukv-summits` (HOME-1118). |
| `hikes-transport` | `15 4 * * *`, wave 1 | Publishes the direct buses to each walk and back, from BODS Scotland, to `public-transport.json` in Garage `hikes`. |
| `hikes-sepa` | `17 3 * * *` (optional, off by default) | Collects daily SEPA river stage readings into Garage `sepa`. |

## Activation (HOME-477)

`suspendWriters: false` turned the jobs on. Argo CD syncs them in this order:

```mermaid
flowchart LR
  site[("jomcgi.dev/data/hikes, copy of the last generation")] -- "read once, HTTPS, no credential" --> boot["hikes-bootstrap, wave 0"]
  boot -- "one generation" --> garage[("Garage hikes")]
  garage --> cron["catalogue, refresh, prune, wave 1"]
  garage -- "factory-public hikes mirror" --> r2[("R2 factory-public/hikes/")]
```

1. In wave 0, the bootstrap hook runs with its network policy and the lock claim `hikes-writer-lock`.
2. If Garage has no `latest.json`, the hook reads the last public generation from the jomcgi.dev site. The site copies that object without change to `/data/hikes/v/walks-<sha12>.json`, and `https://jomcgi.dev/data/hikes/latest.json` names the file. The hook needs the first 12 hex digits of the file's SHA-256 to match its name. It also needs schema version 2 and one or more walks.
3. The hook publishes the seed as one generation, with its walk IDs and last forecasts. It does not read WalkHighlands: the monthly catalogue does. If the hill archive fails, the generation has no hill index, the log has the warning `no new hill index`, and the next sync tries again. A failure of the seed or of Garage stops the sync.
4. In wave 1, Argo CD syncs the six active CronJobs. The first refresh reads the bootstrap generation.

After the first generation, the hook finds `latest.json` and stops before it takes the lock. The `factory-public` release mirrors the Garage bucket `hikes` to prefix `hikes/` of R2 bucket `factory-public` (HOME-492). Its `hikes` source runs since HOME-477. This chart holds no R2 credential.

## Live check

After the rollout:

1. Argo CD shows `hikes` Synced and Healthy. No `hikes-bootstrap` Job stays, because Argo CD deletes a successful hook. The six active CronJobs have `suspend: false`.
2. Check the public generation:

   ```bash
   base=https://factory-data.jomcgi.dev/hikes
   curl -sSI "$base/latest.json" | grep -i '^cache-control'  # public, max-age=60
   key=$(curl -sS "$base/latest.json" | jq -r .walks)         # walks-<sha256>.json
   curl -sSI "$base/$key" | grep -i '^HTTP\|^cache-control'   # 200, public, max-age=31536000, immutable
   curl -sS "$base/$key" | sha256sum                           # equals the digest in $key
   curl -sS "$base/$key" | jq '{schema_version, generated_at, fetched_at, walks: (.walks | length)}'
   ```

   Only the factory writer writes Garage `hikes`, and the hub writes no `walks-<sha256>.json` key. A key under `hikes/` is thus a factory generation. After the first refresh, `fetched_at` is later than the rollout.
3. Look for faults in the Honeycomb dataset `factory-k8s-logs`, namespace `hikes`. A failed Job exports one ERROR line with the cause in `err`. A run that left something out exports a warning. The lines about one walk or one page stay in the log of the pod.
4. Check the monthly `hikes-catalogue` Job log for `catalogue summary: pages=N skipped=N name=N URL=N coordinates=N distance=N ascent=N time=N`. A route can lack several fields. A failed route fetch counts as one skip, and a failed index page as none. After either, the line is a warning, and `err` names the first failed page. The Job exits non-zero before publication when more than half the unique route pages are skipped. Exactly half is allowed. It also stops when WalkHighlands refuses five pages in a row with HTTP 403 or 429, with waits of five minutes in all between them. The last generation then stays, and the Job tries once more.
5. After a catalogue, count the routes that the snapshot has twice. Only a route that the crawl did not read can still be there twice:

   ```bash
   curl -sS "$base/$key" | jq '[.walks[].url] | length - (unique | length)'
   ```

## Warning regions (HOME-1081)

Every write sets `warning_region` on each walk to the Met Office warning
region (`os`, `he`, `gr`, `st`, `ta` or `dg`) of the council area at the walk
start. The council polygons are simplified OS Boundary-Line data in
[`internal/warnregion`](../scotland-connector/internal/warnregion/prepare_councils.py),
under OGL v3. The snapshot has `warning_region_source`, the OS attribution.
A walk more than 3 km from Scotland has no region. Live check after a write:

```bash
base=https://factory-data.jomcgi.dev/hikes
key=$(curl -sS "$base/latest.json" | jq -r .walks)
curl -sS "$base/$key" | jq '{warning_region_source, missing: ([.walks[] | select(.warning_region == null)] | length)}'
```

Expect the attribution and 0 missing.

## Hill index (HOME-1113)

The writer publishes the DoBIH v18.6 Scottish hill index for the Scotland
connector's `hill_class` and `hill_name` filters (HOME-1070). Joe accepted the
CC BY 4.0 terms with attribution
([HOME-1113](https://factory-plan.jomcgi.dev/factory/issue/HOME-1113)).

1. With `hills.enabled: true`, the catalogue and the bootstrap hook download
   `hills.url`, the public DoBIH CSV archive. Their network policies allow
   that host on 443.
2. The writer checks the archive's SHA-256 against `hills.sha256` and reads
   `DoBIH_v18_6.csv` from it.
3. It keeps the hills of Scottish classes Munro, Munro Top, Corbett, Graham
   and Donald, with those on the border with England. It writes them to
   `hills-<sha256>.json` (schema version 1, with the DoBIH name, attribution,
   source URL, license URL and modifications), and names that key as `hills`
   in `latest.json`.
4. The catalogue records each walk's `summit_names` from its WalkHighlands
   page. A walk without a summit list keeps the names it had.
5. Refresh and prune keep `hills` and `summit_names`. A failed download in a
   later catalogue keeps the last index.

If the generation has no index, the bootstrap hook adds it on the next sync.
A new DoBIH release changes the archive digest, so the check fails until a
reviewed change updates `hills.url`, `hills.sha256` and `hills.version`. The
writer and the connector accept only version 18.6 today. With another index, each
pod keeps the last one that it accepted until it restarts, and then its hill filters
answer `unavailable`. So release a connector that accepts the new version first, and
then the writer.

Live check after the rollout:

```bash
base=https://factory-data.jomcgi.dev/hikes
m=$(curl -sS "$base/latest.json")
curl -sS "$base/$(jq -r .hills <<<"$m")" | jq '{schema_version, source, hills: (.hills | length)}'
curl -sS "$base/$(jq -r .walks <<<"$m")" | jq '[.walks[] | select(.summit_names != null)] | length'
```

Expect schema version 1 and 1020 hills. An index from before 2026-12-23 has
1019, and it stays until a `hikes-catalogue` succeeds. That catalogue also
gives a nonzero count of walks with summit names. Run the second command again
after the next refresh: the `hills` key stays and the count does not drop.

The connector reads the index with `config.hillsEnabled`. It matches a walk
without `summit_names` by the hills in the walk's name, and its answer says that
such a match is inferred.

## Readers

The site and the Scotland connector read the factory generation (HOME-521). Both read the manifest, resolve its walk key under `hikes/` and check the snapshot's SHA-256 against the key.

| Reader | Setting | Value |
| --- | --- | --- |
| Site snapshot | `projects/jomcgi-site/data/sources.json`, section `hikes` | bucket `factory-public`, manifest `hikes/latest.json` |
| Scotland connector | `config.hikesManifestBucket` and `config.hikesManifestKey` in `projects/scotland-connector/factory/values.yaml` | `factory-public`, `hikes/latest.json` |

Each reader uses the R2 read credential that already reads `stars-forecast/` in `factory-public`.

After a rollout of either reader:

1. `curl -sS https://jomcgi.dev/data/hikes/latest.json | jq .sources.walks` shows bucket `factory-public` and a key `hikes/walks-<sha256>.json`. The key equals `hikes/` plus the `walks` value of `https://factory-data.jomcgi.dev/hikes/latest.json` at the snapshot time.
2. A connector pod logs `walk snapshot loaded` with a `fetched_at` from the last three hours.
3. Walk IDs, metadata and forecast windows on `next.jomcgi.dev/hikes` and from `https://scotland-mcp.jomcgi.dev` match the factory generation.

The hub is retired (HOME-262), so its Hikes schedules no longer run.

## Generation retention

The writer keeps the payloads named by the current `latest.json`. Once it
observes a content-addressed payload outside both the current and incoming
manifest, it retains it for at least another 24 hours. Reusing the payload
resets that window. The prefix mirror publishes the replacement manifest
and retains its retiring references in R2 for at least 24 hours after the switch.

The writer stores its retirement timers in `hikes-state/retention.json`.
It deletes old payloads after it publishes, so a cleanup failure cannot stop a
new generation. After a short outage, the next run continues the cleanup. If the
store refuses the cleanup, the Job fails after the publication.
The public mirror reads a separate bucket, including after a mirror rollback.
The writer resets its timers if an older writer published a manifest.

## Rollback

1. To stop the jobs, set `suspendWriters: true`. Argo CD suspends the CronJobs and removes the bootstrap hook.
2. To stop the mirror, remove `hikes` from `activeRetainedSources` in `projects/factory-public/deploy/application.yaml`. R2 keeps what it has.

The readers then keep the last generation in R2, and the hikes page shows it as stale. To put the connector back on a direct key, clear `config.hikesManifestBucket` and `config.hikesManifestKey`.

## Roadworks

The `hikes-roadworks` job reads the nightly SRWR disruptions export, credited
to the Scottish Road Works Commissioner under the [Open Government Licence
v3.0](https://www.nationalarchives.gov.uk/doc/open-government-licence/version/3/).
The export needs no credential. `downloads.srwr.scot` redirects to a signed
blob URL on `srwrexport.blob.core.windows.net`; the job logs neither URL.
The blob's `Last-Modified` time is the source clock and the job's start is the
collection clock. The job writes the schema-v1 snapshot as `latest.json` in
Garage bucket `roadworks`. It takes no writer lock: no other job writes that
bucket. The `factory-public` release mirrors it to
`https://factory-data.jomcgi.dev/roadworks/latest.json`.

SRWR publishes the export at about 01:20 UTC. The 15:15 run is a retry: the
connector drops road notes when the source clock is 36 hours old. To stop the
job, set `roadworks.enabled: false`. R2 keeps the last snapshot.

## UKV samples

The `hikes-ukv` job reads the Met Office UK deterministic 2 km (UKV) open data
on AWS, under [CC BY-SA 4.0](https://creativecommons.org/licenses/by-sa/4.0/).
The data needs no credential. The job uses the newest 3-hourly run of the
past 12 hours whose T+54 files are all present. It stops if it already
published that run, so it downloads about 270 MB once for each run.

```mermaid
flowchart LR
  hikes[("Garage hikes, latest generation")] -- "walk starts" --> job["hikes-ukv"]
  s3[("UKV NetCDF files, one per field and hour")] --> job
  job -- "latest.json, schema 1" --> garage[("Garage ukv-summits")]
  garage -- "factory-public source mirror" --> r2[("R2 factory-public/ukv-summits/")]
```

For each walk start, the job takes the nearest cell of the standard grid
(Lambert azimuthal equal-area). It samples each hour from the current hour to
T+54: wind and gust at 10 m (km/h), cloud base where cover is 2.5 oktas or
more (metres above ground) and freezing level. The provider gives the freezing
level above ground; the job adds the cell's model orography to give metres
above mean sea level. A missing file or a missing cell gives `null`.
The job checks the result with the connector's own parser before it writes
`latest.json`. Points are walk starts only: no summit coverage is claimed.

The job publishes a field only when the decoded grid is sound (HOME-1194).
It checks each file before it samples:

| Check | Fault |
| --- | --- |
| Fill values | A cell holds the netCDF default fill where the orography is valid. |
| Smooth rows | The mean step between neighbour cells along one axis is more than twice the mean step along the other. The check needs 1,000 neighbour pairs on each axis. |
| Gust and wind | Gust is below wind at more than half of the sampled points. The job then drops both fields. |

A field with a fault in one hour is `null` in every hour of that run. The
job logs the first fault and writes it to `omissions` in `latest.json`, as
`{"field": "wind_kmh", "reason": "..."}`. A faulty orography stops the run,
and the previous snapshot stays.

`go-native-netcdf` decodes the provider files. The pinned version loses the
chunk layout when the object header holds the Data Layout message before the
Datatype message. The wind speed and cloud base files have that header order.
`bazel/patches/go_native_netcdf_chunk_layout.patch` corrects the decode, and
`TestDecodeUKVProviderLayout` fails without it. A plain `go build` does not
apply the patch; the checks above then drop the two fields.

To stop the job, set `ukv.enabled: false`. R2 keeps the last snapshot, and the
connector marks it stale after 12 hours.
