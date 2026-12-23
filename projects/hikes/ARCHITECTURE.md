# Walk snapshot publication

The factory chart deploys a bootstrap hook and six active CronJobs (`hikes-catalogue`, `hikes-refresh`, `hikes-prune`, `hikes-roadworks`, `hikes-ukv` and `hikes-transport`, plus optional `hikes-sepa` off) with the Go entry point in `projects/scotland-connector/cmd/hikes-writer`. While Garage has no generation, the bootstrap publishes the last public one again. It reads the unchanged copy at `https://jomcgi.dev/data/hikes/latest.json` over HTTPS, with no credential. Thus a lost bucket comes back without WalkHighlands. The monthly catalogue job follows WalkHighlands area, sub-area and route links, then merges metadata by [route URL](#route-identity). The refresh fetches locationforecast/2.0/complete on a shared rate limiter, which pauses when met.no asks for a pause. Each response with a usable hour replaces one walk's daylight hours. The other walks keep their last forecast and its date. The hourly prune filters elapsed hours.

The refresh stops its requests after 8 minutes and publishes what arrived, because a Stars refresh can start ten minutes after it and shares the met.no limit. It asks a second time for the walks that failed. If no walk has a new forecast, the job fails and the last snapshot stays. If fewer than half have one, the job publishes and then fails. One retry covers a lost pod or a short outage of Garage. The Job ends after 10 minutes, also with a retry.

The last complete Garage snapshot supplies the next job's state. Jobs hash and spool schema-v2 JSON one walk at a time, upload the immutable object, then replace the manifest. Each job takes an exclusive Linux flock on the same local-path volume before it reads the generation, and holds it through publication. The bootstrap first checks for `latest.json` without the lock and stops if it exists. The claim pins concurrent pods to the same node, and process exit releases the lock. A source mirror in the `factory-public` release copies payloads, then the manifest, to prefix `hikes/` of R2 bucket `factory-public`. This namespace holds no R2 credential (HOME-492). Readers validate the referenced digest.

```mermaid
flowchart LR
  Copy[jomcgi.dev copy of the last generation] -- bootstrap only --> Writer
  WalkHighlands --> Writer
  MET --> Writer
  Writer --> Garage
  Garage -- read-only key --> Mirror[factory-public source mirror] --> R2[R2 factory-public/hikes/]
  R2 --> Site
  R2 --> Connector
```

| Component | Untrusted input | Credentials held |
| --- | --- | --- |
| Writer | Route HTML and meteorological forecasts | Read and write access to the `hikes` and `hikes-state` Garage buckets |
| Bootstrap hook | The jomcgi.dev copy of the last generation, and the DoBIH archive | The writer's Garage key |
| Transport job | The BODS timetable archive | The writer's key for the hikes bucket |
| Roadworks job | The SRWR export | Read and write key for the `roadworks` bucket |
| UKV job | Met Office NetCDF files | Read key for the hikes bucket. Read and write key for `ukv-summits` |
| Source mirror, in namespace `factory-public` | Public Garage objects | Garage read key and the `factory-public` R2 token |

## Route identity

A route's canonical WalkHighlands URL identifies it. Its walk ID is a UUID of its start coordinates, as on the hub. The catalogue applies these rules:

| Case | Result |
| --- | --- |
| The site moved a route's start point | The route gets the ID of the new point. Its old position goes away. |
| Two routes start at one point | One route has the ID of the point. The ID of each other route also contains its URL. |
| A page failed | The route keeps its ID and metadata. |
| The site no longer lists a URL, and a crawled route has its start point | The route goes away, because its page probably has a new address. The ID of the point is free for the crawled route. |
| The site no longer lists a URL, and no crawled route has its start point | The route stays. The Job log gives the count. |

A forecast belongs to a start point. Thus a route that arrives at a known point has a forecast at once.

## Direction

Both `jomcgi-site` and `scotland-connector` read `factory-public/hikes/latest.json`, and the hub is retired (HOME-262).

## Same-corpus replay

A single offline replay used all 1,619 positive-duration routes in the hub SQL seed and 48 identical hourly MET records per coordinate starting at 2026-06-20 00:00 UTC. Both processes decoded each response, applied the production forecast conversion and encoded schema-v2 JSON. Route metadata and all 55,098 daylight tuples matched after decoding. Timestamps used the same fixed instant. The Python replay used the hub's parse_hourly and compute_hours with compact json.dumps. The Go replay used forecast and encode.

| Implementation | User + system CPU seconds | Maximum RSS (KiB) |
| --- | ---: | ---: |
| Python 3.12 | 1.23 | 45,456 |
| Go 1.27 | 0.48 | 41,352 |

These process measurements exclude provider latency, database reads, object storage and cluster scheduling.

## Camping membership

With `campingMembership.enabled`, the writer classifies each point using
WGS84 polygons embedded in its image. Snapshots carry `camping_zone` and
`national_park` as names or null. Disabling the flag omits both on the next
publication. Previously published immutable snapshots retain their fields.
A boundary update requires running the producer's `internal/camping/prepare.py`
and shipping the refreshed image. A failed source download retains the packaged data.

- LLTNP Camping Management Byelaws zones. Data source LLTNPA. Contains OS data © Crown copyright and database right 2014. [Spatial record](https://spatialdata.gov.scot/geonetwork/srv/api/records/8902e7ef-4a95-4ef0-bf2a-dc6870960e15/formatters/xml).
- Scottish national park boundaries from maps.gov.scot. Copyright Scottish Government, contains Ordnance Survey data © Crown copyright and database right 2013. [Loch Lomond and The Trossachs](https://maps.gov.scot/ATOM/shapefiles/SG_LochLomondTrossachsNationalPark_2002.zip) and [Cairngorms](https://maps.gov.scot/ATOM/shapefiles/SG_CairngormsNationalPark_2010.zip).

Both datasets use the [Open Government Licence v3](https://www.nationalarchives.gov.uk/doc/open-government-licence/version/3/).

## SEPA river stage

The opt-in `sepa` writer requests the preceding UTC calendar day from
`https://timeseries.sepa.org.uk/KiWIS/KiWIS` using `getTimeseriesValues`.
It collects stage in metres at 15-minute intervals with the SEPA quality code.

| River | Station | Station number | SG 15m.Cmd series |
| --- | --- | --- | --- |
| Cree | Newton Stewart | 133171 | 54076010 |
| Tweed | Norham | 9514 | 61557010 |

Contains SEPA data, licensed under the [Open Government Licence v3.0](https://www.nationalarchives.gov.uk/doc/open-government-licence/version/3/).
The default schedule when enabled is 03:17 UTC daily. Each run makes one
serial request per missing station partition, with one retry on a server
error without Retry-After (four requests per scheduled run at most).
To replay one completed UTC day, create a one-off Job from the hikes-sepa
CronJob template with writer arguments `sepa YYYY-MM-DD`. It takes the same
writer lock, skips existing partitions and attempts both stations.

Garage must provision the private sepa bucket and its scoped credential, and
the shared writer lock claim must bind before collection. Under that lock the
writer skips existing station/day keys and publishes each nonempty partition
once. Missing readings remain gaps in that immutable snapshot. Disabling the
job leaves the bucket and its historical Parquet objects in Garage.

## Public transport

The optional `transport.enabled` CronJob reads the current Garage walk
snapshot and the anonymous [BODS Scotland GTFS timetable](https://data.bus-data.dft.gov.uk/timetable/download/gtfs-file/scotland/).
It writes `public-transport.json` in the hikes bucket with credit **BODS Scotland (OGL)**.
Each walk ID maps to its nearest served bus stop within 1 km. Schema version 2 keys each stop’s timetable by ISO service date. It covers
the seven dates beginning on the run date and includes calendar exceptions. It takes the calls from 04:00 to 03:59 the next morning, which GTFS
writes as 27:59. A feed without a bus at any walk fails the job. Such a failure, or disabling the job, retains its last object.
