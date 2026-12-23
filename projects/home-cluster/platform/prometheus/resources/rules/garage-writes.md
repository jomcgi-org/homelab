# `garage-writes` alerts

| Alert | Fires when |
| --- | --- |
| `GarageWritesRefused` | Garage refused a write with a 403 in the last hour (warning) |

| Reason | Repair |
| --- | --- |
| The bucket is at its limit: `LIMITS` and `DEFAULT_LIMIT` in `garage_init.py` | Delete objects, or raise the limit. The next `garage-bootstrap` run sets it |
| Garage does not know the key, or the key has no write access | Read the last `garage-bootstrap` run. It makes each key, its access and its Secret |

A full bucket keeps its objects, and reads and deletes work. The limit does not
count the parts of an unfinished upload. Each `garage-bootstrap` run deletes
those that are older than 6 hours.

The metric does not name the bucket, but Garage's log does. The log goes back
only about 20 minutes:

```bash
for i in 0 1 2; do kubectl -n garage logs garage-$i | grep "error 403"; done
```

Later, look for a bucket at its limit. Each `garage-bootstrap` run prints the
size of every bucket:

```bash
kubectl -n garage get jobs --sort-by=.metadata.creationTimestamp
kubectl -n garage logs job/<newest garage-bootstrap Job> | grep objects
```
