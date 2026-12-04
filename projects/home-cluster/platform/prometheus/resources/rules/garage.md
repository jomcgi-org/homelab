# Garage alerts

| Alert | Fires when |
| --- | --- |
| `GarageNodeDown` | Fewer than three pods scrape successfully or a node sees fewer than three connected nodes for 10 minutes (warning). |
| `GarageClusterUnhealthy` | Any node reports an unhealthy cluster for 10 minutes (critical). |
| `GarageResyncErrors` | A pod reports errored blocks for an hour (warning). |

## Check membership and layout

List the pods, then run Garage's status command on a running pod. Substitute
that pod's name if `garage-0` is down.

```bash
kubectl -n garage get pods -o wide
kubectl -n garage exec garage-0 -- /garage -c /etc/garage/garage.toml status
```

Compare the connected node IDs with the assigned roles. For a temporary
outage, restore the missing pod and check that its original ID reconnects.
For resync errors, inspect the reporting pod's logs for block or I/O errors
and verify that its errored-block count returns to zero after recovery.

If a node permanently lost its metadata volume and returned with a new ID,
inspect `garage layout show`. From a live Garage pod, use `garage layout assign`
to give the new ID the old node's zone and capacity, then `garage layout remove`
the old ID. Review the staged layout before running `garage layout apply --version`
with the next version. Check `garage status` again to verify membership and roles.

See the [object storage README](../../../../README.md#object-storage).
