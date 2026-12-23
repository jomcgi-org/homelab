# Stars forecast writer

The grid loader imports the hub's light-pollution grid from R2 every six hours. On every Argo CD sync, the `inputs` hook imports the grid and the monthly CERRA climatology before the refresh CronJob syncs. The loader and the hook alone receive read-only R2 source credentials. The weather writer reads both inputs from private Garage storage and starts up to 15 met.no requests per second, with at most 15 in flight. It replaces successful forecasts in 64 site-ID shards. Failed sites retain their hours and fetch time. Refresh removes elapsed hours from each shard before writing it. Only the refresh job writes forecast shards, and its concurrency policy forbids overlapping scheduled runs.

A response without a usable step is a failed fetch. After a 429, or a 503 with `Retry-After`, the writer starts no request until that pause ends. It stops fetching after 45 minutes, because `hikes-refresh` can start 50 minutes after it and shares the provider limit. Each run takes the shards in a random order, so a run that stops early does not leave out the same sites. The `fetched_at` of a dataset is the newest time that at least half of the sites reach. When fewer than half of the sites have a new forecast, the writer publishes and then fails its Job. When fewer than half have any forecast, it publishes nothing.

The writer filters elapsed hours and counts clear windows by solar elevation. It ranks sites before capping their visible windows at 25. It encodes each public dataset one site at a time to temporary disk, hashes those exact bytes and uploads them with immutable caching. A final root manifest references the uploads. One of them is for the Scotland connector alone and holds [every clear hour](../scotland-connector/ARCHITECTURE.md#full-clear-hour-snapshot) of each site. A source mirror in the `factory-public` release transfers those objects in the same order to prefix `stars-forecast/` of R2 bucket `factory-public`. This namespace holds no R2 write credential (HOME-492). The site snapshot verifies each digest before updating its section index.

```mermaid
flowchart LR
  R2[Stars input bucket] --> Loader --> State[Private Garage bucket]
  MET[met.no] --> Writer
  State --> Writer --> Sink[Public Garage bucket]
  Sink -- read-only key --> Mirror[factory-public source mirror] --> Public[R2 factory-public/stars-forecast/]
  Public --> Snapshot[Site snapshot]
```

The site publishes the sites dataset as one static asset, and Cloudflare refuses an asset above 25 MiB. If a long clear spell would make the file too large, the writer lowers the cap of 25 windows for every site.

| Component | Untrusted input | Credentials held |
| --- | --- | --- |
| Grid and climatology loader | R2 objects | Read-only R2 source and private Garage key |
| Forecast writer | Weather responses and private inputs | Scoped Garage state and publication keys |
| Source mirror, in namespace `factory-public` | Public Garage objects | Garage read key and the `factory-public` R2 token |

## Direction

`jomcgi-site` resolves each generation from `factory-public/stars-forecast/latest.json`.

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

## Elapsed forecast archive

Setting `STARS_ARCHIVE_ELAPSED=true` on the refresh enables archiving. The
default is off. It uses the existing private Garage bucket `stars-state` and
the refresh writer's read/write access. Each UTF-8 JSON object has the key
`archive/YYYY-MM-DD/<site-id-base64url>/HHMMSS.json`, with unpadded base64url
and the valid hour's UTC date and time. The object contains `site_id`,
`valid_hour`, `cloud_area_fraction` (percent), `sun_elevation_deg`,
`forecast_fetched_at` (when refresh fetched the forecast), and `archived_at`
(UTC write time). The serialized refresh writer skips existing objects on
retry, preserving the first archived forecast for each site and hour.
Disabling the flag or reverting the writer leaves existing objects in place.
