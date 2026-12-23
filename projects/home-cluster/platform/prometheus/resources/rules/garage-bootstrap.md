# `garage-bootstrap` alerts

| Alert | Fires when |
| --- | --- |
| `GarageBootstrapStale` | No `garage-bootstrap` run in `garage` or `garage-snapshots` has succeeded for 60 minutes, for 30 minutes (warning). |

The CronJob runs every ten minutes (`garage_init.py`). It makes the buckets
and their keys, revokes the key of a withdrawn grant or claim, and expires old
objects. One failed run is not a fault: the next run does the same work again.

Read the log of the newest Job. The last line names each part that failed, and
an `ERROR` line above it gives the reason.

```bash
kubectl -n garage get jobs --sort-by=.metadata.creationTimestamp
kubectl -n garage logs job/<newest garage-bootstrap Job>
```

A `5xx` from every call points at Garage itself: see
[Garage alerts](garage.md).
