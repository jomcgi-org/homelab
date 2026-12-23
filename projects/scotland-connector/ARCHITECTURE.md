# Scotland connector architecture

## Hosting decision (HOME-259)

The public endpoint is `https://scotland-mcp.jomcgi.dev`. The shorter
`mcp.jomcgi.dev/mcp` already serves authenticated Context Forge clients.
Use the factory cluster with the existing stateless Go binary and R2 reader.

A Worker could serve cached REST responses near the caller, but a cold isolate
would need to fetch and decode forecast and climatology data before ranking
sites and walks for a new plan or check. The grid fixture below has a 29 MB
capped sites object. Replacing it with readers active peaked at 175 MiB RSS in
Go. A Worker port needs a smaller indexed representation or regional shards
to avoid repeating this load across isolates. Light computes bounded solar and
lunar crossings per request and optionally joins nearby forecast samples.
Aurora combines geometry with a separate snapshot capped at 16 MiB. Neither
tool can be implemented by returning a single cached R2 object.

Factory adds a tunnel round trip on cache misses. Its pods load snapshots
before readiness and conditionally refresh in the background. The representative
warm plans below took 0.9–5 ms and a ten-item check took 2 ms, excluding network
latency. No end-to-end Worker latency has been measured. At low traffic there
is no query that warrants moving these datasets into Postgres.

The factory route is public, with no sign-in, as Joe decided
([HOME-259 #comment-3908](https://factory-plan.jomcgi.dev/factory/issue/HOME-259#comment-3908)).
Its route-level SecurityPolicy replaces the gateway OIDC policy with the hub's
origin rules, and native Envoy rate limits match the hub's. The factory tunnel
publishes scotland-mcp.jomcgi.dev. The plugin, the site's Scotland page and its
catalog point at this hostname. The jomcgi-site Worker redirects the legacy
`jomcgi.dev/scotland/mcp` and `/scotland/v1/*` paths to `/mcp` and `/v1/*`
on scotland-mcp.jomcgi.dev with HTTP 308.

The factory Argo CD Application `scotland-connector` deploys to the in-cluster
`scotland-connector` namespace. Helm reads [deploy/values.yaml](deploy/values.yaml)
first, then applies [factory/values.yaml](factory/values.yaml) as overrides.
The base replica and autoscaler settings describe the retired hub deployment.
See the [Application manifest](deploy/application.yaml).

**Cutover record (HOME-540 criterion 1).** Prod synced jomcgi-site chart 0.51.1
(#8375) at 2026-11-20 07:58:01Z, with the last sync Succeeded. The probes below
ran from node-1 before this change:

```text
# 2026-11-20T07:58:16Z
$ curl -sS -o /dev/null -w '%{http_code} %{redirect_url}' https://jomcgi.dev/scotland/mcp?c=1795161491
308 https://scotland-mcp.jomcgi.dev/mcp?c=1795161491
$ curl -sS -o /dev/null -w '%{http_code} %{redirect_url}' https://jomcgi.dev/scotland/v1/check?c=1795161491
308 https://scotland-mcp.jomcgi.dev/v1/check?c=1795161491
# 2026-11-20T07:59Z, Cloudflare API: zone jomcgi.dev Workers routes
routes total 33, script jomcgi-site 33, including jomcgi.dev/scotland/mcp* and jomcgi.dev/scotland/v1*
# 2026-11-20T08:24:58Z
$ curl -sS -X POST https://scotland-mcp.jomcgi.dev/mcp \
    -H 'content-type: application/json' \
    -H 'accept: application/json, text/event-stream' \
    -d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"rollout-check","version":"1"}}}'
HTTP/2 200
content-type: application/json
{"jsonrpc": "2.0", "id": 1, "result": {"protocolVersion": "2025-06-18",
 "serverInfo": {"name": "scotland-connector", "title": "Scotland outdoors", "version": "0.60.51"},
 "capabilities": {"tools": {}}, "instructions": "Read-only answers to Scottish outdoor trip questions from fo…"}}
```

## Shape

```mermaid
graph LR
    J["factory Stars writer and mirror"] --> R2["R2: factory-public<br/>stars-forecast/latest.json"]
    R2 -->|"conditional GET<br/>every 60s"| P["connector pods<br/>(in-memory index)"]
    H["factory Hikes writer and mirror"] --> HR["R2: factory-public<br/>hikes/latest.json"]
    HR -->|"conditional GET<br/>every 60s"| P
    W["Aurora snapshot"] -->|"conditional GET<br/>every 60s"| P
    C["Caller or assistant"] --> CF["Cloudflare edge<br/>(cache)"] --> E["Envoy Gateway<br/>(per-client limits)"] --> P
```

One Go binary, `cmd/connector`, in its own `scotland-connector` namespace.
It serves two surfaces on port 8080 and nothing else:

- `GET /v1/plan`, `POST /v1/check`, `GET /v1/light`, `GET /v1/aurora`,
  `GET /v1/outlook`, `/v1/openapi.json` (the published contract) and `/v1/method`.
- `POST /mcp`: tools `plan`, `check`, `light`, `aurora` and `outlook`; prompts
  `plan-trip`, `check-walk` and `photo-light`; resources `scotland://reference/method` and `scotland://reference/openapi`.

Health (`/healthz`), readiness (`/readyz`) and Prometheus metrics
(`/metrics`) are on an admin listener, port 9090, that no Service or route
exposes.

Both surfaces call the same `internal/connector` functions, which validate
parameters, apply the caps, query the dataset and wrap the answer in the
provenance envelope. `internal/httpapi` and `internal/mcp` only translate
transport.

## Light

`light` and `GET /v1/light` answer the astronomical part without a snapshot.
Inputs are `lat`, `lon`, `radius_km`, `from` and `to`. Coordinates use the
existing 0.01-degree rounding. Dates own Europe/London civil days, from local
midnight inclusive to the next midnight exclusive, including 23-hour and
25-hour DST days. The default is today through two days later. The range is
at most seven dates and ends no later than 13 days ahead, matching plan's
daytime caps. Times are UTC RFC3339 seconds. A null event means no crossing
on that date; a window array omits absent intervals. Each window carries the
existing `NightDay`/`NightName` label at its midpoint. Windows spanning
midnight are clipped and returned on both dates under the same night label.

Sunrise and sunset use `SunTimes` seeds refined against `SunElevation` at
centre altitude -0.833 degrees. Civil, nautical and astronomical dawn/dusk
cross -6, -12 and -18 degrees. Their windows are the bands between those
thresholds, with civil ending at -0.833. Golden light is -4 to +6 degrees;
blue light is -6 to -4. Moonrise/set use topocentric `MoonAltitude` at
-0.833 degrees, an approximate refraction plus disc-radius allowance.
Phase and `MoonIllumination` are sampled at local noon, recorded in
`reference_at`. Phase is a signed cycle fraction: new 0, first quarter .25,
full .5 and last quarter .75. Direction distinguishes waxing and waning
using the unrounded phase. These truncated series do not model local terrain.

Milky Way windows intersect fixed galactic-centre RA 17h45m and declination
-29 degrees above the geometric horizon with sun below -12 degrees, the
stars model's nautical darkness. The existing linear sidereal-time path is
reused. Astronomical twilight can persist throughout Scottish July nights;
these windows establish geometry only. Twilight, extinction, bright moonlight,
terrain and cloud can prevent useful views. Astronomical darkness below -18
degrees is returned separately. No new data source or per-request fetch exists.

Hourly altitude samples bracket crossings, with local quadratic extremum
fits to retain short grazing intervals. Safeguarded secant refinement is
bounded and resolves events to about a second numerically. This is solver
resolution, with no corresponding claim about ephemeris accuracy. Tests compare
against an independent one-minute scan and bisection oracle across Scottish
latitudes and months, plus synthetic narrow crossings and all-day intervals.

The nearest snapshot site is selected within `min(radius_km,30)` km, using
the existing check reach cap, with site ID breaking exact distance ties.
`site` records coordinates, distance, entity fetch, effective hourly horizon
and truncation. The producer in `stars/router.py` filters every retained row
to cloud below 10% and sun below -10 degrees. It supplies no daylight or
cloudy-hour measurements. A window's `cloud` therefore measures positive
hourly sample support at that nearby site. Each retained row supports its
one-hour bucket, clipped to the window and to requested-point sun below -10.
`supported_seconds` is their union; `samples` counts matching rows.
`clear` requires support over the whole window; otherwise the verdict is
`unknown`, with `full`, `partial` or `none` coverage. This is sampled forecast
support, with no claim of continuous clear conditions at the requested point.
Golden and blue cloud remain unknown. Missing rows never prove cloud.

Hours before the as-of hour or before the site's fetch hour are excluded.
Complete hourly buckets must end by the earlier of site fetch plus 48 hours
and the dataset horizon. Missing, future-dated or expired fetches supply no
support. Truncation never turns an omitted row into a cloudy hour.
`AssessNight` supplies a separate suitability verdict for each represented
night, including moonlight, coverage and truncation. Its optional omission of
moon advice avoids recomputing lunar geometry already returned by light;
plan/check use the unchanged default explanation. A night verdict is never
copied into a window's cloud field. `meta.sources` attributes geometry and,
when a nearby site is used, the existing weather/grid/climatology sources.

**Why.** The existing snapshots can support clear dark-hour observations and
night suitability. Photography windows also need useful times when weather
is unavailable. Separating numerical geometry, hourly sample support and night
suitability preserves that distinction without extending producers or fetching
another forecast.

**Why.** With warning screening off, light reuses plan's browser and Cloudflare cache headers, with a
snapshot-version, as-of-hour, freshness-state and canonical-query ETag.
Night explanations use the as-of hour; exact site expiry is included in the
ETag even when it falls inside that hour. Forecast-backed support can change
while astronomical geometry stays the same. The chart's existing
`/scotland/v1` PathPrefix route rewrites every versioned endpoint to `/v1`,
so light reaches the same backend as plan. The repository has no path-specific
Cloudflare Cache Rule to extend. The documented apex rule and query-key
behavior require live observation after a separately authorized release.
No Cloudflare account configuration is changed here.

### Reference evidence and benchmark

`TestLightPublishedEdinburghSun` records US Naval Observatory API v4.0.1
one-day tables fetched on 2026-10-28, at WGS84 55.9533,-3.1868, `tz=0`,
`isdst=false`. For 2026-03-20, 2026-06-21 and 2026-12-21 the UTC rise/set
clocks are 06:15/18:26, 03:26/21:03 and 08:42/15:40. Each assertion allows
35 seconds, because these clocks are rounded to the minute. The independently published full moon is 2026-07-29 14:36 UTC.
Sources are the USNO [one-day API](https://aa.usno.navy.mil/api/rstt/oneday?date=2026-03-20&coords=55.9533,-3.1868&tz=0)
and [phase API](https://aa.usno.navy.mil/api/moon/phases/date?date=2026-07-01&nump=4).
The USNO table at 55.95,-3.19 with `tz=1` records no moonrise on
2026-07-07; that absence is tested independently of the solver.

The July date was chosen against independent PyEphem 4.2 (libastro),
downloaded only for offline reference generation, with no runtime dependency.
At WGS84 Galloway 54.95,-4.45 on 2026-07-31 23:00 UTC, pressure zero,
PyEphem gives sun altitude -14:48:37.3 and the J2000 fixed core +3:39:10.6.
It establishes nautical darkness with persistent astronomical twilight. The
test also checks December's absence and every returned core-window interior.
The reference can be reproduced with:

```python
import ephem
o = ephem.Observer()
o.lat, o.lon, o.pressure = "54.95", "-4.45", 0
o.date = "2026/7/31 23:00"
core = ephem.FixedBody()
core._ra, core._dec, core._epoch = "17:45", "-29", ephem.J2000
core.compute(o)
print(ephem.Sun(o).alt, core.alt)
```

Linux amd64, Intel Xeon @ 2.80 GHz, Go 1.26.9, `GOMAXPROCS=1`:
`go test ./projects/scotland-connector/internal/connector -run '^$' -bench
'^BenchmarkLight$' -benchtime=2s -count=3 -benchmem` measured 972941,
963344 and 974873 ns/op, 96168 to 96170 B/op and 942 allocations/op.
Every iteration computes a complete seven-day answer against the dense fixture
(35340 sites, 3000 walks); fixture setup is outside timing. No response cache
is on this service path.

`light` is deployed: `GET /scotland/v1/light` and the MCP tool answered on
2026-11-01. #7367 stays open for acceptance of the published REST/MCP/spec
behavior, actual Cloudflare cache/query isolation and honest published cloud
coverage.

## Tools: plan and check

The two tools are the two questions a person brings to a trip. `plan` is
"what should I do near here": for each day from `from` to `to` (at most a
week, starting no later than 13 days out), sunrise, sunset and the moon at
the point, the walks within the radius that fit the weather and the night's
best dark-sky sites, at most `limit` of each. `check` is "is my plan on": for
up to ten items, each a walk (by `walk_name` or `walk_id`) on a date or
stargazing at a point on a night, the verdict with its timing, the other
forecast days that suit it, and up to two better options nearby the same
day. An item that cannot be resolved carries an item `error` and the rest
still answer.

Every walk and night leads with a verdict from `internal/verdict`: `go`,
`marginal`, `no`, or `unknown` when the hourly forecast does not reach far
enough to say, and a one-line `why`. The rules are in `internal/walks`
(`Assess`) and `internal/stars` (`AssessNight`), and `/v1/method` states
them. A plan keeps only go and marginal options and says why when a day has
none.

**Why.** The first two tools (`dark_sky_windows`, `walk_windows`) mirrored
the engines: ranked sites and walks with counts of good hours, which left
the assistant to work out whether a day was any good and to stitch walks and
nights together. Real questions are a plan ("what can we do around Skye this
weekend") or a check ("is Ben Nevis on Saturday, and if not, when"), and the
answer a person wants is a verdict with a reason and a time. Deciding the
verdict here, with one rule set, keeps every assistant's answer the same and
the answers short. The connector had no users when this changed, so the old
tools were removed rather than kept beside the new ones.

**Why.** Agents get the context to judge the weather themselves. Each slot
carries its wettest hour and its wet hours, and a check returns it hour by
hour. `max_rain_mm_h`, `max_wind_kmh` and `min_temp_c` let an agent apply
what the person will put up with ("no rain at all", "nothing too breezy", "a
bit of rain is fine") before the verdict is reached, rather than
second-guessing a `go`. There is no gust or rain-chance limit: MET Norway's
`complete` forecast gives those only within its Nordic model, which in
Scotland covers Shetland alone, and a limit that silently passed every
mainland walk would mislead.
The default good-hour test stays the hikes app's, so the two never disagree
without being asked to. Plans leave the hours out to stay compact: a plan is
the wide question, and a check is the close look.

**Why.** `check` is a POST with a JSON body over REST because its input is a
list of items. Its answers are not cached (`no-store`); `plan`, the open
question an assistant asks first, is a GET and permits edge caching under the conditions below. A CORS
preflight answer lets browser callers POST.

**Why.** No live weather call: every answer comes from the in-memory
snapshots. Point weather from MET Norway per request would put the
connector's traffic, set by assistants, onto MET's API under this service's
identity, and add a failure mode the snapshots avoid. Weather between walk
starts and dark-sky sites is not answered.

**Why.** The connector originally used `/scotland` on the apex so it could share
the hub tunnel and cache rule without a DNS change. HOME-259 and HOME-540 moved
the live service to its own hostname, `https://scotland-mcp.jomcgi.dev`, while
`jomcgi.dev/scotland/mcp` and `jomcgi.dev/scotland/v1/*` answer 308 there.

**Why.** A separate service rather than more routes on `monolith-public`: the
connector takes unauthenticated traffic whose volume is set by assistants,
not by people browsing, so it needs to scale on its own and fail on its
own. Its own namespace holds nothing else, so a compromise reaches one
read-only R2 key. Go because every request is an in-memory lookup and the
binary is the whole runtime: no interpreter, small image, fast start for the
HPA.

## Data: R2 snapshots held in memory

Each factory pod checks the forecast manifest ETag every 60 seconds. It
resolves the sites and history map keys under the manifest prefix, checks
each SHA-256 against its key, and parses both into one immutable
`stars.Dataset` with a 0.25 degree spatial grid. One atomic pointer store
publishes the complete generation. A failed read or parse leaves the last
good generation in use. Clearing both forecast manifest values restores
the direct-key reader, which checks both configured objects' ETags before
swapping a complete pair. Aurora still uses its configured key.

Walks follow the same manifest rule. Each factory pod reads
`hikes/latest.json` in `factory-public`, resolves the `walks-<sha256>.json`
key it names under `hikes/`, and checks the SHA-256 against the key before
the swap. Clearing `config.hikesManifestBucket` and
`config.hikesManifestKey` restores the direct read of `config.walksKey`.

With `config.hillsEnabled`, the same manifest names a `hills-<sha256>.json`
index of the Database of British and Irish Hills. The store joins it to the
walks once for each generation, before the swap. A walk's `summit_names` decide
its hills. A walk without them takes the hills that its name holds and that its
length and ascent can reach (`internal/walks/hills.go`), and an answer that
uses such a match says so in `meta.notes`. The forecast does not wait for the
hills: when the index is absent or refused, the walks keep the last good one, and
the next refresh reads both again. `config.hillsKey` is only for a direct
`config.walksKey`.

**Why.** The name of a walk stands in for a missing summit list. Its position
cannot: a walk with 800 m of ascent or more has 15 hills in reach on average.
The name misses a route that names no hill, such as The Ring of Steall, and it
can hold a hill that the route only passes, so the note says both.

Readiness means a dataset has loaded. Failing readiness on staleness would
take every pod out at once during an R2 outage and turn stale answers into
no answers. Freshness is reported instead, in `meta.forecast_fetched_at` and
in the gauges `scotland_connector_forecast_age_seconds` and
`scotland_connector_walks_forecast_age_seconds`. Each uses the newest fetch
time that at least half of the sites or walks reach, so one fresh forecast does
not hide an outage. Prometheus reads both, and
[`ScotlandForecastStale`](../home-cluster/platform/prometheus/resources/rules/scotland-forecasts.md)
warns when one stays at 12 hours or more.

Night bucketing (Europe/London, noon to noon) is computed per hour at parse
time. "Tonight" is the night in progress until 09:00 local, after the last
possible Scottish twilight-dark hour, and the coming evening's after that,
so a morning query never leads with a night that has already ended. Until
09:00 that night carries yesterday's date, so plan and check accept it, and
a plan that covers stargazing starts on it. Queries keep a bounded top-k
rather than sorting every candidate.

The stars job keeps MET Norway's 6-hourly tail as well as the hourly steps,
so a listed hour says nothing about how far the hourly forecast reaches: the
stars dataset horizon is the newest fetch of a site plus 48 hours, never
extended by listed hours. Each site's coverage stops at its own
`forecast_fetched_at` plus 48 hours. The snapshot's `fetched_at` is only its age:
the newest time that at least half of the sites reach. It sets no horizon,
because about half of the sites are newer.
Distances use a mid-latitude equirectangular approximation with
precomputed cosines, which within the 100 km cap is well under 0.1 km from
haversine. Over a grid three times the real site density and 3000 walks
(`internal/connector/bench_test.go`), on one core, a default plan (30 km,
three days) takes about 0.9 ms, the widest (100 km, seven days, five options
each) about 5 ms and a ten-item check about 2 ms. A plan ranks walks on their
verdict alone and builds the full answer only for the ones it returns.

The walk-name fallback keeps the existing ten-item `BenchmarkCheck` workload
on the prefix-match path. Five alternating runs on the same i5-12500T host
(linux/amd64, Go 1.26.11, CGO disabled, GOMAXPROCS=2) gave these times:

| Revision | ns/op in run order | Median ns/op |
| --- | --- | ---: |
| Merge base `86cd2ac471c1` | 2132109, 2701573, 3897495, 2374543, 2504723 | 2504723 |
| Fallback `cb53adf059ba` | 2721069, 3387495, 2178555, 2337286, 2348874 | 2348874 |

The median fell by 6.2%. To reproduce, build the package test binary at
each revision with `CGO_ENABLED=0 go test -c ./projects/scotland-connector/internal/connector`.
Alternate running each binary five times with
`GOMAXPROCS=2 ./connector.test -test.run='^$' -test.bench='^BenchmarkCheck$' -test.benchtime=1s`.

**Why.** Reading Postgres would put a database credential and an egress path
to CNPG in the namespace that takes public traffic, and make the database's
load a function of the replica count. The existing snapshots change every three
hours and can be refreshed independently of the database. Their full-grid size
and refresh-memory cost need the capacity checks below. The public snapshot
caps each site's hour list at 25, so
later nights can be undercounted. A night past a capped site's last listed
hour is `unknown` unless it is already a go. The separate connector snapshot
below removes that display cap when explicitly enabled.

### Uncapped snapshot is staged off

The materializer accepts `STARS_CONNECTOR_SITES_S3_KEY`, empty or unset by
default. When enabled, the shared builder loads scalar site metadata and
upcoming forecast rows once, emits all clear-twilight hours to the separate
object, then trims the same hour lists to 25 before public serialization.
Counts, ordering, entity fetch timestamps and zero-hour sites are shared.
The public `sites.json`, `map.json` and `history-map.json` bytes and cache
contracts are unchanged. The materializer still returns the public body length.
Disabled runs build capped lists and write only the original three objects.
If the connector upload fails, the materializer logs the error, releases the
connector body and trims the tree, then writes all three public objects before
raising the upload error. Public freshness survives that failure while the run
still reports failure; the connector continues serving its last-good snapshot.
An enabled key matching a public, map, history, grid, climatology or walks key
is rejected before database or storage I/O.

**Why.** One upcoming scalar load avoids a second database scan and historical
ORM hydration. Serializing the connector body first and releasing it before
public serialization avoids retaining two site trees or two large bodies.
The connector retains its 64 MiB object bound, last-good snapshot pair and
legacy truncation guard. Uncapped hours do not extend the conservative 48-hour
hourly horizon or a site's own successful-fetch coverage. Sparse later rows
remain unknown in a seven-day plan/check request. This is the repository-only
2026-10-24 scope of #7246; production acceptance is outstanding.

Before activation, resolve the object-size and consumer-memory shortfall below
under #7246. Keep both settings at their defaults until that precondition has
evidence. After separate authorization, activation needs these two GitOps changes:

- Set `stars.connectorSitesKey: connector-sites.json` in the producer's
  values. The producer was the hub monolith, retired under HOME-262 (tag
  `hub-final` keeps its code). The shared S3 block in
  `chart/templates/cronworkflows.yaml` carries it as
  `STARS_CONNECTOR_SITES_S3_KEY` into the real `stars-refresh` container.
  `app/jobs_main.py::stars_refresh` refreshes forecasts and invokes
  `stars.materialize.materialize_handler` there. A web-pod-only environment
  change does not enable this job.
- Once normal scheduled publication is observed, set
  `config.sitesKey: connector-sites.json` in
  `projects/scotland-connector/deploy/values.yaml`. Existing deployment
  plumbing sets `STARS_SITES_KEY`; runtime and store select that object.
  The connector's chart/runtime default remains `sites.json`.

Operational checks remain on #7246: chart publication/write-back and deployed
revisions; normal scheduled publication with compatible public objects; real
plan/check truncation and per-entity coverage; actual object size, materializer
peak memory and connector pod memory after switching `config.sitesKey`, with
site/hour counts and the observation method. No manual job trigger is needed.

### Grid-scale capacity is a pre-activation condition

The offline fixture defaults to 14,000 sites, matching the documented grid in
`hub-final:projects/monolith/stars/jobs.py` at tag `hub-final` (`REFRESH_BATCH_SIZE` and `refresh_handler`).
Each site has 89 input rows (1,246,000 total), 88 upcoming rows (1,232,000 total),
and 55 qualifying clear-twilight hours. Public output retains 25 hours/site
(350,000 total); connector output retains 55 (770,000 total). The profile uses
72 hourly steps from 2026-10-19 08:00 UTC and a sparse six-hourly tail at offsets
78 through 168. Three 16-hour winter nights include twilight boundaries and one
cloudy hour; the tail adds eight qualifying rows. Uniform clear weather across
the grid stresses the output volume. This is a synthetic winter-clear-spell
scenario with daylight/cloudy exclusions. Longer nights, additional qualifying
rows and larger site metadata can increase it; it is not an upper bound.

Measurements on Linux amd64, CPython 3.12.15, from the correction to #7323:

| Run | sites.json B | map.json B | history-map.json B | connector-sites.json B | Python allocation peak B | Process max RSS MiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Baseline materialize.py at 925d9cd18, current router.py | 29,162,112 | 1,428,092 | 12 | absent | 362,842,546 | 416.69 |
| Staged path disabled | 29,162,112 | 1,428,092 | 12 | absent | 362,844,236 | 416.29 |
| Staged path enabled | 29,162,112 | 1,428,092 | 12 | 60,704,112 | 471,428,706 | 529.55 |

The original three objects have identical SHA-256 digests in all runs. Each
allocation peak comes from a fresh traced process; RSS comes from a separate
untraced process via Linux `getrusage().ru_maxrss`. Tracing raises RSS and must
be disabled for the deployment comparison. The producer's 529.55 MiB max RSS
is below the 1 GiB `stars-refresh` job limit, but excludes real database/storage
drivers, populated climatology and the preceding forecast-refresh work.

The consumer benchmark uses the actual `Store.Refresh`, an initial resident
snapshot, a fresh replacement body and a reader retaining the old dataset.
Its local-file getter uses the same bounded `io.ReadAll` as `r2.Client.Get`.
It samples `HeapInuse` and `Sys - HeapReleased` every millisecond; process RSS
comes from `/usr/bin/time -v` around the compiled test binary. Fresh processes,
Go 1.26.9, `GOMEMLIMIT=220MiB`, one replacement each:

| Selected object | Peak HeapInuse MiB | Peak Go-managed memory MiB | Process max RSS MiB |
| --- | ---: | ---: | ---: |
| Capped sites.json | 166.88 | 173.95 | 175.11 |
| Uncapped connector-sites.json | 224.20 | 231.22 | 232.45 |

**Activation is blocked on capacity evidence.** The 57.89 MiB connector object
uses 90.46% of the 64 MiB bound, leaving 6.11 MiB (roughly six more hours/site at
this encoding). A larger valid snapshot can be rejected, leaving last-good data
to become stale. The consumer exceeds the 220 MiB Go memory target and has only
23.55 MiB RSS margin below the 256 MiB container limit even without HTTP/TLS,
walks, populated history or query-serving load. These synthetic results do not
establish safe production headroom. Before enabling either setting, demonstrate
representative worst-case size and replacement-memory headroom, or deliver and
validate a separately scoped capacity/representation change. Keep the 64 MiB,
220 MiB and 256 MiB limits unchanged in this staged change. After authorized
activation, record production object size and both producer and connector pod
memory separately from these measurements.

For reproducible offline measurements, check out tag `hub-final` (the
producer was deleted under HOME-262). Run each command in a fresh Linux
Python process from the repository root, with the monolith dependencies:

```sh
git rev-parse HEAD
PYTHONPATH=projects/monolith python -m stars.tests.snapshot_fixture --baseline-revision 925d9cd18
PYTHONPATH=projects/monolith python -m stars.tests.snapshot_fixture
PYTHONPATH=projects/monolith python -m stars.tests.snapshot_fixture --enabled
# Repeat each with --no-tracemalloc for process RSS. Save local consumer input:
PYTHONPATH=projects/monolith python -m stars.tests.snapshot_fixture --enabled --no-tracemalloc --output-dir /tmp/stars-grid-fixture
go test -c -o /tmp/stars-store.test ./projects/scotland-connector/internal/store
GOMEMLIMIT=220MiB STARS_BENCH_SNAPSHOT=/tmp/stars-grid-fixture/sites.json /usr/bin/time -v /tmp/stars-store.test -test.run='^$' -test.bench='^BenchmarkSnapshotRefresh$' -test.benchtime=1x
GOMEMLIMIT=220MiB STARS_BENCH_SNAPSHOT=/tmp/stars-grid-fixture/connector-sites.json /usr/bin/time -v /tmp/stars-store.test -test.run='^$' -test.bench='^BenchmarkSnapshotRefresh$' -test.benchtime=1x
```

The helper exercises materialization and JSON serialization with mocked scalar
selects and object writes, tracing from before the load until after serialization.
The sink retains only lengths/digests; `--output-dir` also writes local files.
Climatology is empty. The baseline loads only the old `materialize.py`, with
the current `router.py` and its unchanged default hour limit. Record the exact
tested head in the PR. No weather requests or live storage calls are made.
The small checked-in consumer fixture is regenerated by
`python -m stars.tests.snapshot_fixture --fixture` with the same `PYTHONPATH`.
`stars/router_test.py` checks it against actual producer bytes.

## Walks

Walk answers read the walk snapshot that the factory Hikes writer
publishes every two hours (`projects/hikes`). The snapshot keeps the format
of the hub's `walks.json` (`hub-final:projects/monolith/hikes/materialize.py` at tag
`hub-final`). Each walk carries its Walkhighlands URL, start point, length, ascent,
estimated time and its daylight forecast hours. Schema version 1 holds only
the hours that pass the hikes app's test (at most 2 mm of rain, wind at most
80 km/h); version 2 holds every daylight hour with fog and low cloud, as
`[unix, temp_c, precip_mm, wind_kmh, cloud_pct, fog_pct, low_cloud_pct]`,
so limits can loosen as well as tighten and a bad hour's weather is known.
The connector reads both, and a looser limit on version 1 data is refused as
not available yet. A row of any other width rejects the snapshot, and the
store keeps serving the last one that parsed. That is in memory only, so a
connector from before this layout cannot be rolled back to while
the hikes job writes version 2: its new pods would start with no walks.
Rolling back below it needs the hikes job back on `SCHEMA_VERSION = 1` first.
The hikes producer and connector count only complete hours from sunrise through
sunset, excluding the final fractional hour. The connector applies the same gate
when loading older snapshots. **Why.** The integer-hour slot format otherwise
credits time after sunset (#7277). Today's cutoff also cannot push a normal
walk's finish beyond sunset; the existing explicit dark-shoulder allowance
remains separate.
Only a tightening limit makes a day "limited" for the dark-credit rule:
loosening rules no daylight out.
A walk the 80% rule fits is still `marginal`, "Fits only by starting or
finishing in the dark", when the time it needs beyond its slot is longer than
the daylight left before and after the slot. When that daylight is enough but
the slot ends too early, the walk starts at sunrise rather than before it.
**Why.** The 80% rule tolerates hours of poor weather. In November an 8 h
slot can fill the day, so the tolerance was spent on darkness: on 2026-11-02
An Teallach (10 h) and Ben Nevis (9 h) were `go` with starts before sunrise
and nothing in the why to say so. The doable-day rule itself is unchanged, so the
hikes app and the connector still agree on which days are doable.
`internal/walks` buckets those hours into UK days at load time and applies
the hikes app's doable-day rule (`hub-final:projects/monolith/hikes/router.py` at tag `hub-final`); its
tests replay the hikes router's cases. A separate `WalkStore` loads the
object, so a missing or broken `walks.json` takes out walk answers alone:
readiness still depends only on the stars snapshot. A plan then answers its
stargazing with a `walk_note`, and a check gives its walk items an item
error; only a walks-only question is a 503. A row missing a name,
URL or positive duration is skipped, never fatal: the scrape has stored a
0 h walk. `scotland_connector_walks_forecast_age_seconds` reports the
snapshot's age.

**Why.** The walks come from Walkhighlands (decided on #7252). Answers carry
facts and a link to each walk's page, never the route description, maps or
GPX, so the route itself stays on Walkhighlands. The snapshot leaves out the
scraped `summary` prose for the same reason.

**Why.** Forecasts are at each walk's start, because that is what the hikes
job fetches. Every answer says so in `meta.notes`, since summit conditions
are colder and windier than the car park.

**Why.** Days past the hourly forecast are `unknown`, never `no`. The hikes
job keeps MET Norway's hourly steps only, which reach about two and a half
days, so a later day has no hours at all. Reporting it as not doable would
tell an assistant the weather is bad when there is no forecast. The dataset
horizon is the later of the newest fetch plus 48 hours and the last hour in
the snapshot. Each walk's coverage stops at the earlier of that horizon and
its own `forecast_fetched_at` plus 48 hours. Missing entity metadata means
unknown. Late observed hours cannot extend an entity's coverage.

**Why.** Successful forecasts can contain zero retained hours. Walks and sites
store their nullable last-success time independently of hour rows, in the same
transaction that replaces a successful forecast. Failed fetches leave both
untouched. Scraping, grid metadata refresh and hour pruning preserve that time.
Snapshots include zero-hour entities and derive dataset freshness from the
entity times, including an all-empty successful refresh. Legacy rows remain
unknown until a successful fetch; there is no inferred backfill (#7274).

Today counts only hours that have not begun, so a slot under way is shorter
by the hour in progress and the start window never lies in the past. The
slot rule follows the hikes app's `_longest_good_run`, including its
restart at a second gap (#7275).

When that longest run is only `marginal`, for its bad hour or for wind over
50 km/h, the slot is the longest run of good hours that holds the whole walk
with less wind, if the day has one, and the drier of two equal ones. The slot
stays unless the buses miss it or a warning limits it. Then the runs of the day
and those between the buses are ranked by verdict after the warnings, then
before them, then by start window, length and rain. The `why` names each warning
that limited the first slot, and the bad hours that a walk longer than its slot
meets outside it.
**Why.** The answer offered a start with a wet or windy hour while a later one
had none: on 2026-12-23 that was so for 245 of 3,324 walk-days. A slot chosen
before the warnings and the buses could also rule out a day that had another
one. The 80% rule makes a walk `go` when its slot leaves out a fifth of it, and
35 of 109 such answers that day said nothing of a wet hour, up to 4.7 mm.

## Moon

`internal/astro` computes the moon's altitude and lit fraction from
truncated lunar and solar series after Meeus, counted from the equinox of the
date. Its tests compare sixty random instants with JPL Horizons: the largest
error is 0.31 degrees in the moon's altitude, 0.02 in the sun's and 0.0015 in
the lit fraction. The moon's sky position is computed once per hour
and shared across sites. Each night reports the lit fraction and
moonless clear-dark hours. A night's dark score weighs each clear-dark hour
by the moon: a moonless hour counts 1 and a moonlit one 1 minus the lit
fraction, so a long night under a thin crescent still beats one moonless
hour. A score of 3 is a go. The parser marks the moonless hours, and a search
ranks each site in range by its verdict, warnings included, then by its dark
score, before it keeps the best 50. `internal/astro` also gives sunrise and
sunset, the times at which that sun is 0.833 degrees below the horizon, for
every plan day and check item. A test holds them to the published times of the
US Naval Observatory.

**Why.** Moonlight decides a stargazing night as much as cloud, and a
computed moon needs no data source or licence.

## Contract

Every response is `{data, meta}`. `meta` carries `api_version`,
`generated_at`, `as_of` (the top of the hour the answer is computed for),
`forecast_fetched_at` (the older fetch when an answer draws on both
snapshots), `data_version` (the R2 ETags behind the answer), `method_url`,
and `sources` with attribution and licence for MET Norway, Walkhighlands,
Copernicus CERRA, OpenStreetMap and Natural Earth, as the answer uses them. Stargazing answers also credit the render sampled from
[Falchi et al. (2016)](https://doi.org/10.5880/GFZ.1.4.2016.001) under CC BY-NC 4.0.

Caps live in `internal/connector` and are mirrored in `openapi.json` and the
MCP input schemas; tests fail if any copy drifts. A plan covers at most 7
days with at most 5 options of each activity a day, within at most 100 km;
a check takes at most 10 items; dates reach at most 13 days ahead; and
coordinates must be inside Scotland. There is no listing endpoint.
Coordinates are rounded to 0.01 degrees and walk names normalized so equal
questions share an ETag.

These narrow, capped connector answers bound answer size and scope. They
provide no protection for data published by the web app. The
web publication contract (hub monolith `ARCHITECTURE.md` section 8, tag `hub-final`) retains
whole-corpus CDN snapshots for fast delivery and accepts that published sites,
walks and historical map snapshots can be copied (#7254). Published history
is not confidential; continued refresh and unpublished accumulated data
remain separate. Technical copyability grants no permission to redistribute
and no new licence. The response contract, source-specific permissions,
independent licensing obligations and attribution requirements remain unchanged.

**Why.** Queries take coordinates, with no place-name lookup. The calling
assistant already knows where Glencoe or Skye is, to well within the search
radius, and can search for anything obscure. A gazetteer here would be a
dataset to license and maintain, and the 50-place seed it replaced answered
"Skye" with nothing, which reads to a model as "not covered".

With warning screening on, successful plan and light answers send `no-store` in both
cache headers and skip ETag validation. Walk plans do the same whenever the
roadworks feed is enabled. Other successful plan and light answers carry `Cache-Control: public, max-age=60, s-maxage=600,
stale-while-revalidate=3600, stale-if-error=86400` plus
`Cloudflare-CDN-Cache-Control: public, max-age=600, stale-while-revalidate=3600,
stale-if-error=86400`, and a strong ETag over the dataset version, the as-of
hour and the canonical parameters. The second header follows the public-tier
cache contract ([public-tier checklist](https://github.com/jomcgi-org/homelab/blob/hub-final/docs/runbooks/public-tier-checklist.md), tag `hub-final`): Cloudflare treats
`s-maxage` as `proxy-revalidate`, which would switch off serving stale through
an origin outage, so the edge lifetime reaches it as `max-age`. check
answers are `no-store`.

## MCP: dual-era and stateless

`internal/mcp` implements Streamable HTTP by hand, with every response a
single JSON object:

- **2026-07-28** requests carry `io.modelcontextprotocol/protocolVersion`
  and `clientCapabilities` in `params._meta`. The `MCP-Protocol-Version`,
  `Mcp-Method` and `Mcp-Name` headers must match the body (`-32020`
  otherwise), an unknown version gets `-32022` with the supported list, and
  `server/discover` is served.
- **2025-03-26 to 2025-11-25** clients open with `initialize` and are then
  served statelessly. No `Mcp-Session-Id` is ever minted, which those
  revisions allow.
- GET and DELETE return 405; batches are refused; a present `Origin` must be
  on `MCP_ALLOWED_ORIGINS`.

Tool argument errors come back as `isError` results so the model can
correct itself; unknown argument names are rejected rather than ignored.
Every tool has a title and `readOnlyHint: true`. Both protocol eras advertise
`aurora` even when its snapshot is missing or stale.

**Why.** The tool surface is a few read-only functions. An SDK would add a
dependency, version churn and session machinery to a server whose whole
point is to need none, and the stateless revision is what lets any replica
answer any request.

## Isolation and scaling

- Namespace with Pod Security `restricted` enforced; pod runs as 65532 with
  a read-only root, no capabilities and no service account token.
- Ingress NetworkPolicy admits only the Envoy Gateway data plane on 8080; chart
  defaults target `envoy-gateway-system` (`cloudflare-ingress`), and `factory/values.yaml`
  overrides this to namespace `edge` (`owning-gateway-name: edge`,
  `owning-gateway-namespace: edge`). Egress allow-list (DNS, then 443 to public
  addresses) is rendered but staged off until the resolver address is validated (#7248).
- HPA 2 to 10 on container CPU at 60%, scaling up by up to 100% every 30
  seconds and down by one pod a minute; PDB `maxUnavailable: 1`; replicas
  spread across nodes. A new pod is ready after two R2 GETs. The hub copy
  ran zero pods from HOME-540 until the hub retired (HOME-262).
- The hub route, off since HOME-540, shared the `jomcgi.dev` apex with
  `monolith-public` under `route.pathPrefix` `/scotland`. It matches only
  `/scotland/v1` and `/scotland/mcp`, rewrites each back to `/v1` and `/mcp`,
  and wins over the apex catch-all `/` by Gateway API longest-path precedence. It carries
  per-client limits keyed on `CF-Connecting-IP` in the shape
  the retired `monolith-public` chart proved (tag `hub-final`; a fail-safe bucket for missing or
  malformed identities, a Distinct bucket per valid address), and Cloudflare
  Worker subrequests denied. An EnvoyPatchPolicy
  (`factory/resources/rate-limit-patch.yaml`) raises the route's
  `max_dynamic_descriptors` from Envoy's default of 20 to 10,000, so
  ordinary client cardinality does not evict an exhausted bucket. It also
  adds the `single_cf_identity` descriptor: only a request with exactly one
  CF-Connecting-IP gets a per-client bucket. edge-admission admits only adds
  inside the local_ratelimit config. `chart/rate_limit_acceptance_test.py`
  proves both against the pinned Envoy.
- Assistant egress gets one shared bucket (`route.assistantBucket`, 12,000
  a minute). Envoy Gateway keeps separate buckets per route rule
  (`/scotland/v1` and `/scotland/mcp` each) and per Envoy replica (two on
  the hub), so MCP calls alone can reach 24,000 a minute, about 400 a second
  on average; the per-IP and fail-safe buckets split the same way. Buckets
  refill once a minute, so a full budget can arrive as a burst. All rules
  must share one unit: Envoy Gateway 1.8.3 silently drops the route's whole
  local rate limit when they mix units, which the acceptance test caught and
  the template now refuses to render. Connector calls come
  from the assistant's servers, so a per-IP limit would make every user of
  Claude share a 120-a-minute budget per Anthropic address. Addresses in
  Anthropic's published ranges (160.79.104.0/23, 2607:6bc0::/48) match the
  shared bucket and are excluded from the per-IP rule with an inverted
  match, so they never spend both. `rate_limit_acceptance_test.py` proves all
  four buckets (per-IP, shared assistant, fail-safe, Worker deny) against the
  pinned Envoy Gateway translator and Envoy, and keeps the pattern equal to
  `internal/meter`'s list. OpenAI publishes no comparable list yet; its
  traffic is per-IP.

**Why.** A worst-case query costs about 0.8 ms of one core and the default
one about 0.2 ms (measured through the HTTP handler on a production-sized
grid before the moon added about 13%), so the full assistant MCP budget across both Envoy replicas, about
400 requests a second on average, is a fraction of one core; a burst of the
whole minute's budget queues briefly rather than failing. The ceiling is the shared
hub (one core node, two Envoy replicas, the tunnel). The
[Scotland cache rule](../jomcgi-site/edge/cache-rules.json) (`scotland_api_cache`,
staged off with `scotlandRollbackDigest: null`) caches eligible GETs on
`scotland-mcp.jomcgi.dev` using origin edge and browser lifetimes: outlook,
OpenAPI, method and public errors. With warnings enabled, plan, light, check
and aurora return `no-store`, and POSTs (including MCP) always reach origin.

**Why.** The pods hold no state and start in seconds, so the cheapest
protection against a burst is more pods, and the cheapest protection
against a node loss is two of them. Scale-down is slow because a pod costs
little and flapping costs cache warmth at the edge.

## Meter

`internal/meter` counts every call by tool, surface (`api`, `mcp`), client
class and outcome. Client class comes from `CF-Connecting-IP` against
Anthropic's published MCP egress ranges, then User-Agent for OpenAI, else
`direct`; a malformed identity is `unknown`. The class is a label, never an
authorization input. Edge cache hits never reach the origin, so the hit
ratio is Cloudflare's to report. The counters are exposed on the admin port
only and nothing collects them yet: export to Honeycomb and the zero-priced
unit table are #7245.

## Listings

`plugin/` is the Claude Code and OpenAI plugin: the MCP URL for each
client, one shared skill on when to use `plan` and `check`, light and dark
icons, and the directory listing links to `jomcgi.dev/scotland/privacy`,
`/terms` and `/support`. It stays in this repository. Anthropic's directory
takes it by path (`projects/scotland-connector/plugin` on `main`), OpenAI's
by a ZIP of the folder, and Claude Code users add the marketplace served at
`jomcgi.dev/scotland/marketplace.json`, whose `git-subdir` entry checks out
only this folder. `plugin_test.py` keeps the two manifests and both MCP
configs in step. The privacy page describes what this service and the
gateway log, so a change to either updates it.

The [repository readiness audit](READINESS.md) records #7687's client and
marketplace validation, source evidence and proposed wording corrections.
It stays outside the distributed `plugin/` package. The operational child
#7688, split from closed #7255, retains publication and live acceptance under
its explicit publisher-authorization hold. Joe owns final public wording.

**Why.** The plugin carries no tools of its own, only the URL, so tool
changes ship by deploying the connector; a plugin release is needed only
when the skill or the listing text changes. Serving the marketplace as a
file keeps it in the monorepo without users cloning the monorepo to add it.

## Aurora: staged repository delivery (#7256)

`internal/aurora` is a bounded near-term heuristic shared by MCP `aurora`
and REST `GET /v1/aurora`. The independent `AuroraStore` reads the existing
stars bucket's `aurora.json`. Failed parsing or replacement retains the last good object
without changing its source clocks. Aurora never gates readiness or reads
upstream providers during a caller request. No new destination or account is
introduced. Collection, publication and activation remain staged.

**Why.** The existing stars `sites.json` drops brighter hours and caps returned
hours. Those omissions cannot establish weather or darkness for an aurora
request, and site altitude cannot establish a northern horizon. An additive
version-1 snapshot carries unfiltered MET instant rows, actual NOAA timing
and precomputed terrain profiles. Existing stars consumers and snapshots stay
unchanged. Shared `internal/astro` solar coordinates provide darkness at the
requested instant using the stars -10/-12 degree policy.

NOAA's provider JSON fields are `Observation Time`, `Forecast Time`,
`Data Format` and `coordinates` in longitude, latitude, intensity order.
The product documents a usual 30 to 90 minute lead and no lead under current-Kp
fallback. It supplies no universal valid-until time. Version 1 supports only
the exact published forecast instant. The response states that support and
separates observation, forecast, collection and application expiry. Retention
and HTTP revalidation cannot turn an expired observation into fresh evidence.
MET issue time is `properties.meta.updated_at`, distinct from collection and
the timestamps of the instant cloud rows. Missing numeric fields stay unknown.

**Why.** An interval inferred from a typical forecast lead would outlive some
inputs and falsely support future requests during fallback. Point-only
support is narrow and explicit. Application freshness is less than 20 minutes
since NOAA collection, two hours since its observation, four hours since MET
collection and six hours since MET issue. Exactly at a limit is unknown.
Future input clocks are unknown. These constants are reversible policy,
separate from NOAA's published timestamps. Operational polling and fallback
acceptance remain on #7256.

The public [method](internal/httpapi/method.md#near-term-aurora-staged) gives
the heuristic thresholds, spatial matching and coverage limits. Every input
must be supported for a go, marginal or no assertion. No calibrated local
sighting probability is returned. Aurora answers are `no-store` on both
browser and shared caches. Its `as_of` is the request clock rather than the
plan/check hour, and `data_version` is the snapshot byte digest. The existing
meter records tool `aurora` on each transport. This adds no exporter or alert.

### Reproducible local producer and terrain preprocessing

`cmd/stars-aurora` adds a separate producer contract; it does not change the
existing filtered stars materializer. Its default mode reads local JSON
provider bytes. `--collect --sites sites.json` explicitly enables bounded
collection with fixed NOAA/MET endpoints, identified requests, no redirects,
15-second request deadlines and a three-minute overall deadline. MET requests
are sequential, at most one per second, for at most 128 sites. No schedule or
upload command is installed. Do not run collection or publication as part of
this repository delivery. A separately authorized publisher can use the
existing stars storage integration for one atomic `aurora.json` replacement.

The snapshot is at most 16 MiB, 128 sites, 65,160 NOAA cells and 96 weather
rows per site. The unfiltered input retains daylight and cloudy rows, with
null cloud where absent. Provider bodies are bounded before decoding. The
collector records NOAA completion separately from each site's MET completion.
Malformed or out-of-order timestamps fail materialization. The consumer also
rejects regressive NOAA observation/collection or snapshot replacement times.

Terrain input is USGS GMTED2010 mean elevation at 7.5 arc-seconds, about
232 m north-south and 116 to 135 m east-west in Scotland. The geographic
reference is WGS84 and heights are metres in a source-dependent vertical
datum, as the USGS metadata states. Retain each tile's source metadata and
verify vertical consistency before operational use; do not assume EGM96
across every input or source boundary. The USGS
[metadata](https://topotools.cr.usgs.gov/gmted_viewer/gmted2010_fgdc_metadata.html)
states unrestricted public availability and the USGS disclaimer. Credit
USGS, Danielson and Gesch (2011), [report 2011-1073](https://doi.org/10.3133/ofr20111073).
The [public download index](https://topotools.cr.usgs.gov/gmted_viewer/gmted2010_global_grids.php)
links the mean 7.5-arc-second grid without an account. Do not acquire the bulk
global archive in this attempt. Its nominal land coverage includes Scotland;
metadata warns of poorer source coverage above 60 degrees north. Representative
island and Shetland validation is still required. No Scottish profiles ship
with this change.

After separately acquiring the source, retain the archive URL, checksum,
metadata, GDAL version and exact extraction command. Extract a site-local
window padded at least 25 km north, east and west; do not resample. For a
WGS84 source grid the local conversion is, for example:

```sh
gdal_translate -of AAIGrid -projwin -4.4 58.6 -3.6 57.8 source/mn75 terrain.asc
go run ./projects/scotland-connector/cmd/stars-aurora --grid terrain.asc --sites sites.json
go run ./projects/scotland-connector/cmd/stars-aurora --input provider-input.json
```

`sites.json` is an array of objects with required `id`, `lat` and `lon` from
the supported stars site inventory. The grid mode adds `terrain` to each
object. It accepts only square WGS84 ASCII corner grids at no coarser than
7.5 arc-seconds, at most four million cells and 128 MiB. Preserve the source's
nodata sentinel. It computes each site's observer elevation from that raster,
then 19 great-circle rays from -45 to +45 degrees at five-degree spacing,
sampled every 100 m through 20 km. Each ray takes the maximum elevation angle
with earth curvature subtracted and no atmospheric refraction. An outside or
nodata cell makes the whole ray null. Profiles include the raster's SHA-256
and algorithm version. Terrain excludes trees, buildings and access, and coarse
samples can miss narrow ridges.

For offline materialization, `provider-input.json` contains `collected_at`
(materialization time), `noaa_collected_at`, the raw `noaa` object, and a
`weather` array with `id`, `lat`, `lon`, `collected_at`, raw `met` and the
computed `terrain`. The output is one versioned snapshot on stdout. Local
fixtures exercise collection, preprocessing, materialization, store replacement,
both transports, provenance and metering. Synthetic flat/ridge fixtures are
labelled synthetic and establish no real terrain coverage.

Operational acceptance remains on #7256: actual NOAA timing/polling/fallback;
representative terrain and nodata coverage; separately authorized producer and
existing-storage publication with refresh/replacement/expiry checks; separately
authorized rollout and public MCP/REST smoke tests, plan/check and accounting.

## UKV support (#7525)

`config.ukvEnabled=false` in chart defaults and the hub deployment values
renders `UKV_CONSUMER_ENABLED=false`. The factory copy sets it true
(HOME-1118) and reads `ukv-summits/latest.json` from R2 `factory-public`,
which the Hikes `hikes-ukv` job publishes through the factory-public mirror. The independent
`SummitStore` fetches `UKV_SUMMITS_KEY=summits.json` from `UKV_SUMMITS_BUCKET`
(default `STARS_BUCKET`) only when explicitly enabled. Direct refresh and current-data calls also check
enablement. UKV never gates readiness or fetches a provider during a request.
The existing stars/walk objects and their reuse metadata are unchanged.

The reader accepts the version-1 UKV snapshot contract.
Snapshots are at most 16 MiB, 8,192 points, eight points per walk and 121
whole UTC hourly rows per point, within run time through T+120. There is no
interpolation across three-hour provider steps. Point identity includes a
stable sample ID, walk ID, `kind`, requested and sampled WGS84 coordinates,
`nearest_grid_point` sampling, nullable point elevation and separate model
orography. Coordinates must lie within 54 to 61 N and -9 to 0 E; sample
offset is at most 0.05 degrees per axis. This is a bounded sampling tolerance,
not a calibrated measure of mountain forecast accuracy.

Wind/gust use km/h (0 to 500); cloud base uses metres (0 to 20,000) and an
explicit `mean_sea_level`, `above_ground` or `unknown` reference. Freezing
level uses metres above mean sea level (-1,000 to 20,000). Point/model surface
elevations are -500 to 2,000 metres above mean sea level. Invalid values reject
the replacement; missing values remain null. An optional `omissions` list
names each field that the producer left null for the whole run, with the
reason (HOME-1194). The reader accepts at most four entries, each with a
known field name and a reason of 1 to 300 bytes; `walk.ukv` does not show
them. Above-ground cloud requires
model orography for comparison. Route ascent never supplies elevation. Valid
provenance records the UKV source prefix, CC BY-SA URI and adaptation text.
Each returned weather field has its own `meta.sources` entry; paid access
cannot restrict reuse of those fields. Other providers retain their terms.

Model run and materialization clocks are independent. Future or over-12-hour
support is stale for a check, even after an R2 304. Regressive replacements
are refused, and bad/missing objects retain the previous clocks. The optional
`walk.ukv` output states unavailable/stale support. Only hours inside the
checked slot are shown. Supported explicit summit cloud/freezing evidence can
downgrade `go` to `marginal`; no other verdict or reason is upgraded. Other
days, nearby alternatives and `plan` retain their existing weather policy.

Real inputs remain walk starts. Summit-kind inputs require an explicit
synthetic fixture flag, with visible fixture limitations in output. No actual
summit coverage is claimed. Rollback disables the reader and leaves the snapshot object in storage.

## Direction

Decided and not yet built, each with the issue that tracks it. A row leaves
this table when the work ships or the issue closes without it.

| Direction                                         | Tracks | State       |
| ------------------------------------------------- | ------ | ----------- |
| Planned SRWR road notes near walk starts | #7529 | on (HOME-1123), live acceptance pending |
| Meter export to Honeycomb, unit price table       | #7245  | not started |
| Uncapped connector snapshot from the materializer | #7246  | staged off, live acceptance pending |
| Egress NetworkPolicy enabled                      | #7248  | staged off  |
| Per-walk and per-site forecast fetch times        | #7274  | staged, live acceptance pending |
| Slot rule slides past a second gap                | #7275  | not started |
| Directory listings                                | #7688  | staged, publisher authorization and live acceptance pending |
| Near-term aurora, independent snapshot and terrain preprocessing | #7256 | consumer always on, live acceptance pending |
| Light windows and scoped cloud sample support | #7367 | deployed, live acceptance pending |

## Stargazing outlook

Use `outlook` (GET `/v1/outlook`) for seasonal planning. Compare historical CERRA totals for calendar months in an inclusive Europe/London date range of up to one year (default one year from today). Rate ranks clear-dark share among months with at least 300 dark hours. Absolute ranks total clear-dark hours. Missing climatology and weather are unknown. For spans up to seven days, local astronomy gives daily UTC intervals with sun below -12 degrees and moon below -0.833 degrees.

## Planned roadworks

Refs #7529. The optional independent `RoadworksStore` conditionally reads
`ROADWORKS_KEY` from `ROADWORKS_BUCKET` (default `stars/roadworks.json`),
schema version 1, without gating readiness. Factory writers publish to R2
`factory-public` under their own prefix, so the reader can select that bucket. Both REST
and MCP use the same post-selection annotation of plan walks, checked walks,
nearby alternatives and other dates. A/trunk-road closures, including motorways,
and explicit convoys match within 5 km of each walk start, using provider plotted
coordinates and
inclusive expected-window Europe/London civil dates. No route graph is used.
Weather verdicts, ranking and eligibility are unchanged. The public method
records source lag, overnight free text, exclusions and OGL v3 attribution.
Both producer and consumer identify roads by an initial A or M number with an
optional `t` suffix, or the words `trunk road` in the provider's street name.

The consumer accepts at most 4 MiB and 5,000 activities, validates replacements
before atomic publication, and preserves last-good data and clocks across
failed polls and 304s. Future clocks suppress notes; source age at 36 hours
suppresses notes. Plan validators include the content digest and exact freshness
transitions. Notes carry at most three activities in stable identity order,
with a truncation flag. Absence never means roads are open.

**Why.** Nightly data needs enough tolerance for one late refresh without
allowing a repeatedly failing poll to renew old claims. A 36-hour source-clock
limit provides that bound. Straight-line proximity is useful with the walk
start points already available; routing needs a separate graph and acceptance.

`ROADWORKS_ENABLED` defaults false. Deployed values set it true (HOME-1123).
The factory copy reads `roadworks/latest.json` from R2 `factory-public`,
which the Hikes `hikes-roadworks` job publishes through the factory-public
mirror.

### Winter avalanche forecasts

From 1 December through 30 April inclusive, plan and check include
`winter_note` when the walk starts inside one of six approximate area
boxes. The boxes in `internal/connector/trip.go` include a margin for
approach routes around Lochaber, Glencoe, Creag Meagaidh, the Northern
and Southern Cairngorms, and Torridon. The note gives the area name and
a link to its SAIS avalanche forecast. The connector makes no avalanche
assessment, and the link has no effect on the walk verdict.

### Why camping advice uses snapshot membership

The writers classify walk starts and dark-sky sites once per snapshot. Using
that classification with the requested day keeps plan and check consistent
across the LLTNP season boundary. An explicit null zone means the point was
checked and falls outside the zones. Older snapshots omit the fields, so the
connector omits the note when the location has not been classified.

The Hikes and Stars Applications set `campingMembership.enabled`, so each
published walk and site has a classification. To withdraw the notes, remove
the value from both Applications. The next walk and site snapshots then omit
the fields, and the connector omits the notes when it loads them.
