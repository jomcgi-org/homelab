# Garage alerts

| Alert | Fires when |
| --- | --- |
| `GarageNodeDown` | Fewer than three pods scrape successfully or a node sees fewer than three connected nodes for 10 minutes (warning). |
| `GarageClusterUnhealthy` | Any node reports an unhealthy cluster for 10 minutes (critical). |
| `GarageResyncErrors` | A pod reports errored blocks for 2 hours: the bootstrap CronJob did not heal them (warning). |
| `GaragePodRestarting` | A Garage container in `garage` or `garage-snapshots` restarts two or more times in 24 hours for 10 minutes (warning). |

## Check membership and layout

List the pods, then run Garage's status command on a running pod. Substitute
that pod's name if `garage-0` is down.

```bash
kubectl -n garage get pods -o wide
kubectl -n garage exec garage-0 -- /garage -c /etc/garage/garage.toml status
```

Compare the connected node IDs with the assigned roles. For a temporary
outage, restore the missing pod and check that its original ID reconnects.

## Pod restarts

A Garage pod that crashes periodically (for example, a SIGSEGV every 12 hours
during a metadata snapshot on a corrupted LMDB database) recovers before
`GarageNodeDown` or `PodCrashLooping` fires. `GaragePodRestarting` catches two
or more restarts in 24 hours.

Inspect the previous container logs and last termination state:

```bash
kubectl -n garage describe pod garage-1
kubectl -n garage logs --previous garage-1
```

If the pod exits with SIGSEGV (exit code 139) or LMDB errors (`MDB_BAD_DBI`,
`MDB_CORRUPTED`, or crashes in the metadata snapshot worker), check the node's
metadata volume and restore from a clean metadata snapshot or rebuild the node
per the layout replacement procedure below.

## Resync errors

The `garage-bootstrap` CronJob heals one case by itself (`heal_orphan_block_refs`
in `garage_init.py`). A block with 3 or more failed resyncs whose references
all point at deleted object versions, such as an aborted multipart upload,
gets `repair block-refs` on its node, at most once an hour. A block with no
reference left gets an immediate resync retry. The alert waits 2 hours, so
it fires only when healing failed.

When it fires, read the CronJob's last log. A line `block … is missing for a
live object version` means a live object lost a block; only a person can
restore it from a backup or delete the object. Otherwise inspect the
reporting pod's logs for block or I/O errors and verify that its
errored-block count returns to zero after recovery:

```bash
kubectl -n garage logs job/$(kubectl -n garage get jobs -o name | grep bootstrap- | tail -1 | cut -d/ -f2)
kubectl -n garage exec garage-0 -- /garage -c /etc/garage/garage.toml block list-errors
```

If a node permanently lost its metadata volume and returned with a new ID,
inspect `garage layout show`. From a live Garage pod, use `garage layout assign`
to give the new ID the old node's zone and capacity, then `garage layout remove`
the old ID. Review the staged layout before running `garage layout apply --version`
with the next version. Check `garage status` again to verify membership and roles.

See the [object storage README](../../../../README.md#object-storage).
