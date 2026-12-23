# Factory Stars publication

The [architecture](ARCHITECTURE.md) describes the inputs, forecast state and publication order.

## Jobs

| Job | Runs | Does |
| --- | --- | --- |
| `inputs` | Argo CD Sync hook, wave 0, on every sync | Imports `grid.json` and `climatology.json` from R2 bucket `stars` into Garage `stars-state`. |
| `grid` | `0 */6 * * *` | Imports `grid.json` between syncs. |
| `refresh` | `50 */3 * * *`, wave 1 | Fetches met.no, prunes elapsed hours in each shard and publishes a generation. |
| `places` | `25 */6 * * *` | Imports the OS Open Names populated places in Scotland into Garage `stars-state` when OS publishes a new archive. |

The [factory refresh](chart/values.yaml) runs every three hours at minute 50. During the migration, this offset kept its met.no requests separate from the hub’s minute-0 refresh. [Hub retirement record](https://factory-plan.jomcgi.dev/factory/issue/HOME-522) A CERRA climatology backfill reaches Garage at the next sync of the Application.

## Activation (HOME-478)

`refreshEnabled: true` is the chart default that enables the refresh and the `inputs` hook. The wave 0 hook imports both inputs with the read-only token `r2-s3-public-read`. If an import fails, the sync fails and the refresh CronJob does not sync. In wave 1, Argo CD syncs the refresh CronJob, so its first run finds both inputs.

The `factory-public` release mirrors the Garage bucket `stars-forecast` to prefix `stars-forecast/` of R2 bucket `factory-public` (HOME-492). Its `stars-forecast` source runs since HOME-478. This chart holds no R2 write credential.

## Live check

After the first refresh:

1. Argo CD shows `stars-forecast` Synced and Healthy. No `inputs` Job stays, because Argo CD deletes a successful hook. The refresh log shows `fetched forecasts for N/M sites` with N close to M. The Honeycomb dataset `factory-k8s-logs`, namespace `stars-forecast`, has one ERROR line for a failed Job and a warning for a run that left sites out.
2. Check the public generation. Each key `k` in the manifest is at `stars-forecast/k`:

   ```bash
   base=https://factory-data.jomcgi.dev/stars-forecast
   curl -sSI "$base/latest.json" | grep -i '^cache-control'  # public, max-age=60
   for k in $(curl -sS "$base/latest.json" | jq -r '.files[]'); do
     curl -sSI "$base/$k" | grep -i '^HTTP\|^cache-control'   # 200, public, max-age=31536000, immutable
     echo "$k $(curl -sS "$base/$k" | sha256sum)"            # digest equals the one in $k
   done
   ```

   Only the factory writer writes Garage `stars-forecast`, and the hub writes no `stars/sites-<sha256>.json` key. A key under `stars-forecast/` is thus a factory generation. The sites dataset has a `fetched_at` later than the rollout.

## Nearby places (HOME-1109)

Each site in the sites dataset can carry `nearby_place`: the nearest OS Open
Names populated place within 5 km (HOME-1072). Joe accepted the Open
Government Licence v3.0 terms with the OS attribution
([HOME-1109](https://factory-plan.jomcgi.dev/factory/issue/HOME-1109)).

1. The `places` job reads the OS Downloads listing at `api.os.uk` and takes
   the GB CSV entry. If its MD5 equals the one in `open-names/source.json`,
   the job stops.
2. Otherwise it downloads the archive (about 100 MB, through a redirect to
   an Azure Blob host), checks its size and MD5, and keeps the rows with
   type `populatedPlace` and country `Scotland` (6,082 in the October 2026
   release).
3. It converts each British National Grid point to WGS84 (OSGB36 Helmert,
   the PROJ default for EPSG:27700) and writes `open-names/places.json`, then
   `open-names/source.json`.
4. With `openNames.enabled`, the refresh reads `open-names/places.json`. It
   publishes without labels while the object is missing. The sites dataset
   then has `nearby_place_source`, the OS attribution.

Live check after the first `places` run and the next refresh:

```bash
base=https://factory-data.jomcgi.dev/stars-forecast
key=$(curl -sS "$base/latest.json" | jq -r .files.sites)
curl -sS "$base/$key" | jq '{nearby_place_source, labelled: ([.sites[] | select(.nearby_place)] | length)}'
```

Expect the attribution and a nonzero count. Then a public `check` of
stargazing at a labelled site shows `nearby_place` with OS Open Names in
`meta.sources`. To stop the labels, set `openNames.enabled: false`. The next
refresh publishes without them.

## Warning regions (HOME-1081)

Every refresh sets `warning_region` on each site in `sites` to the Met Office
warning region (`os`, `he`, `gr`, `st`, `ta` or `dg`) of its council area. The
council polygons are simplified OS Boundary-Line data in
[`internal/warnregion`](../scotland-connector/internal/warnregion/prepare_councils.py),
under OGL v3. The sites dataset has `warning_region_source`, the OS
attribution. Live check after a refresh:

```bash
base=https://factory-data.jomcgi.dev/stars-forecast
key=$(curl -sS "$base/latest.json" | jq -r .files.sites)
curl -sS "$base/$key" | jq '{warning_region_source, missing: ([.sites[] | select(.warning_region == null)] | length)}'
```

Expect the attribution and 0 missing.

## Site readers

The site snapshot reads Stars from `factory-public/stars-forecast/latest.json`
and Hikes from `factory-public/hikes/latest.json`. For Stars, it resolves each
manifest key under `stars-forecast/` and checks its SHA-256. [Site sources](../jomcgi-site/data/sources.json)

## Historical hub comparison

On 2026-11-21, the hub and factory published sites, map and history datasets
with 14,234 sites each. All three factory payloads matched the SHA-256 in
their object keys. The forecast samples used different fetch times
(15:05 UTC on the hub, 16:06 UTC on the factory). The replay below compares the
same inputs.

## Generation retention

The writer keeps the payloads named by the current `latest.json`. Once it
observes a content-addressed payload outside both the current and incoming
manifest, it retains it for at least another 24 hours. Reusing the payload
resets that window. The prefix mirror publishes the replacement manifest
and retains its retiring references in R2 for at least 24 hours after the switch.

The writer stores its retirement timers in `stars-state/retention.json`.
It deletes old payloads after it publishes, so a cleanup failure cannot stop a
new generation. After a short outage, the next run continues the cleanup. If the
store refuses the cleanup, the Job fails after the publication.
The public mirror reads a separate bucket, including after a mirror rollback.
The writer resets its timers if an older writer published a manifest.

## Rollback

1. To stop the refresh, set `refreshEnabled: false`. Argo CD removes the refresh CronJob and the `inputs` hook.
2. To stop the mirror, remove `stars-forecast` from `activeRetainedSources` in `projects/factory-public/deploy/application.yaml`. R2 keeps what it has.

The site and the Scotland connector then keep the last generation in R2, and show it as stale. There is no other source to switch to: the hub that wrote the legacy one is retired (HOME-262).

## Same-input scoring measurement

On Linux amd64, a synthetic replay scored 2,500 copies of a 72-hour met.no series in batches of 500 at 56.25 N, 4.5 W. The series starts at 2026-02-01 00:00 UTC, with hourly cloud cover cycling from 0 to 19 percent. Python 3.12 with Astral 3.2 ran the hub's `score_location`. Go 1.24 ran `BenchmarkWinterBatch` for four measured batches plus the benchmark harness warmup batch. Each process retained each batch until it finished.

| Scoring process | User + system CPU seconds | Peak RSS (KiB) |
| --- | ---: | ---: |
| Python | 1.47 | 36,420 |
| Go | 0.09 | 22,996 |

These process measurements include startup. Full scheduled-job measurements must also include the provider, persistence and publication paths. The Go parity test checks the SHA-256 of the Python scorer's retained timestamps, rounded solar elevations and cloud readings.

A second replay ran both refresh and materialization paths for 256 sites with 72 forecast hours and 12 climatology rows per site. It used a local HTTP weather fixture, SQLite for the hub, and local object storage fixtures. Python consumed 3.60 CPU-seconds and peaked at 119,040 KiB RSS. Go consumed 1.52 CPU-seconds and peaked at 23,532 KiB RSS. The history payload matched exactly. The comparison exposed a timestamp formatting difference for a fetch at an exact second. The writer now omits the fractional part in that case, matching Python.

## Captured forecast parity

On 2026-11-21 at 21:31 UTC, a replay used 360 captured forecast entries for four Scottish sites and 48 monthly climatology rows from the published history map. It used the same UTC fetch time, SQLite for the hub materializer and local object storage fixtures. The hub and factory returned the same 230 scored hours, including their timestamps, cloud readings and rounded solar elevations. The forecast, map and history map JSON values matched, including site order, counts, viewing windows and fetch timestamps. [Replay evidence](https://factory-plan.jomcgi.dev/factory/issue/HOME-747#comment-10055) · [Forecast source: MET Norway](https://docs.api.met.no/doc/locationforecast/HowTO.html)
