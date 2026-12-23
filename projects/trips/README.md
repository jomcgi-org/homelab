# Factory Trips

[Architecture](ARCHITECTURE.md)

**Status: not deployed** (Joe, 2026-11-26). The factory cluster does not
sync this app: the hub it migrated from is retired. The data is kept: the
`factory_trips` database (retain policy), its Garage buckets, and the hub's
final backups in `gs://h0melab-cnpg-backups`. To deploy it again, add
`../../trips/deploy` back to `projects/home-cluster/platform/kustomization.yaml`.

Bazel builds both Go commands in `//projects/trips/image:image`. The published
chart pins the image digest. Set `workloadsEnabled` to start the ingest service
and create the suspended daily export after preparing private storage.

The public trip JSON holds only the fields that the site reads. From `days` it
takes the label of each numbered day, from `highlights` the id, title, day and
image, and from `stats` the coldest temperature. Notes, comments and other keys
stay in the database. A wrong type in one of these fields stops the export.

The 03:00 UTC exporter reads approved trip metadata (including highlights and
default photos) and individually approved points in one PostgreSQL statement.
New uploads create no approvals. Only stripped WebP variants and public JSON
enter the Garage claim. The exporter writes latest.json after the payloads. It
retains payloads referenced by cached manifests.

The exporter handles 100 photos at a time. It reads their public derivatives
back, checks them again, renders the missing or refused ones and uploads them.
Thus an interrupted export continues where it stopped, and scratch holds the
derivatives of 100 photos at most. The log names each derivative that the
exporter replaces. Purge its URL from the Cloudflare cache, which can keep the
old bytes for a year.

## Validation

The ingest tests use the hub's fixtures and a real PostgreSQL. They replay
invalid uploads (missing fields, too small, not an image, truncated raster, no
GPS, unknown trip) and duplicate uploads. The service decodes the full raster
of each photo, up to 100 MP and 65,500 pixels a side, so a truncated scan fails
even with an end marker. ImageMagick decodes WebP files, and Go decodes the
others. An EXIF location counts only with its two hemisphere letters. An
identical replay keeps one row, its elevation and its approval. A replay that
changes a published field, such as tags, revokes the approval in the same
transaction. An unreadable camera time falls back to the upload time, and a
replay of the same bytes keeps the stored time.

The export tests run the exporter against a real PostgreSQL with approved and
unapproved trips and points. They check that the bucket holds only WebP
variants of approved images and JSON with approved points and published
fields. A derivative with EXIF, XMP, an ICC profile or an unknown chunk stops
the export, and one that is public already is replaced. A failure at any rclone
call leaves a manifest whose payloads are all complete.

## Originals

An original keeps every byte of its upload. Its name holds the first 48 bits of
the SHA-256 digest, so two photos can have the same name. The service keeps the
first photo and answers 409 to the second. A replay repairs an original that is
unreadable or whose bytes no longer match its name. After a 201, the original
survives a power loss, but the volume is one copy on one node and has no backup.

## Cutover

[HOME-554](https://factory-plan.jomcgi.dev/factory/issue/HOME-554) owns any
future deployment. The hub retired on 2026-11-25 and Trips is not deployed on
the factory cluster, so no live hub routing or uploads remain to quiesce. The
steps below record the restore and enablement procedure from retained backups:

1. Size and mount the private `trips-originals` PVC for the source bucket,
   including upload headroom. Run `migrate.sh` against the restored hub backup
   and factory database using PostgreSQL service names in `HUB_PGSERVICE` and
   `FACTORY_PGSERVICE`, the rclone bucket path in `HUB_ORIGINALS_REMOTE`, and
   the private mount path in `TRIPS_ORIGINALS`. Run as UID 65532 or give that
   user access after copying.
   The script restores to an empty schema, compares ordered row digests, and
   verifies the private files by downloading source bytes. Keep the source
   backups available for rollback.
   Load the approved slugs and (trip_slug,id) pairs into public_trips and
   public_points. Review highlight/default image references with each slug.
2. Set `workloadsEnabled`. Run a one-off export. If it stops at
   `exportDeadlineSeconds`, run it again: it continues where it stopped. Verify
   the manifest's JSON hashes, point counts, image references and all five WebP
   variants against the hub snapshot. Provision the scoped R2
   mirror credential in
   `vaults/k8s-homelab/items/trips-public-mirror`. The chart references this
   `itemPath` while the mirror is suspended. Verify the
   OnePasswordItem is Ready, then enable the mirror. Check root latest.json
   and payload cache headers at the public endpoint.
3. With the published chart enabled, sign in through the factory gateway at
   `https://factory-trips.jomcgi.dev/`. After sign-in, verify the browser shows
   “Trips upload session ready.” Send the upload POST with the authenticated
   session cookie. Replay the same upload corpus against both authenticated routes at
   equal concurrency, including invalid and duplicate uploads. Compare rows,
   HTTP responses, cgroup CPU usage per accepted image and peak memory on fresh
   pods. Check that a missing credential is rejected.
4. After parity, direct only `POST /api/trips/ingest` on private.jomcgi.dev
   through the factory tunnel. Switch the export reader from
   stars/trips/export.json to trips-public/latest.json, enable the factory
   export schedule (`exportSuspended: false`) and retire the hub handler and
   schedule.

## Withdraw an approval

1. Delete the row from `public_points` for a photo, or from `public_trips` for a
   trip. An approved trip also publishes its `default_image` and the images of
   its `highlights`, so clear a withdrawn photo there too.
2. The next export removes it from the manifest. The export after that deletes
   its payloads from the Garage claim, and the mirror then deletes them from R2.
   The exports must be at least 30 minutes apart, because readers and the mirror
   can still hold the outgoing manifest. To finish on the same day, start both
   exports by hand.
3. The log of the second export names each deleted payload. Purge these URLs
   from the Cloudflare cache, which can keep them for a year.

## Local upload replay

Measured on 2026-11-20 with the full JPEG raster decode in the Go handler.
Four clients replayed 64 identical uploads to each handler. Each value is the
median of three runs on a fresh server process. CPU is user plus system time
from /proc per accepted image. Peak RSS was sampled every 5 ms after four
warmup uploads.

| Upload | Go CPU | Go peak RSS | Hub CPU | Hub peak RSS |
| --- | --- | --- | --- | --- |
| 16x16 repository JPEG padded to 4 MiB | 13.0 ms | 15.1 MiB | 29.2 ms | 105.0 MiB |
| 4000x3000 JPEG with the same EXIF, 3.3 MiB | 183.4 ms | 152.6 MiB | 21.3 ms | 108.7 MiB |

The Go handler decodes the full raster to reject a truncated scan. The hub
runs only Pillow `verify()`. Thus Go uses more CPU and memory for a
full-size photo. Both handlers used local PostgreSQL 17 and the same
filesystem. The Python S3 write was replaced with a local write and fsync.
These figures exclude the gateway, the database process and object-store
latency. The authenticated replay in step 3 measures the deployed pods.

The four clients decoded in parallel. The handler now decodes one photo at a
time, because a progressive photo can need 24 bytes for each pixel.
