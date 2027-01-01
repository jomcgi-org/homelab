# Cluster pressure

| Alert | Fires when |
| --- | --- |
| `ClusterDeliveryDeferred` | The cluster has requested a pause in new delivery for 10 minutes. |
| `ClusterPressureIncomplete` | A node or Garage quota reading has been missing for 20 minutes. |
| `ClusterOperatorBlind` | For 10 minutes, one of these is true: the last good pass of the incident responder is older than 20 minutes, its metrics are gone, or tasks wait in `author_runner` or `author_apply` and none ends. |

Read `cluster_pressure_state == 1` for the current level. The first matching
row sets `cluster_pressure_level`. RAM is the five-minute average working set
divided by node capacity. Admission checks the level at each orchestrator wake
and again before a start. Treasury reads the level every five minutes and
before a funding decision. It uses the stricter of the live level and the
manual setting. Set the manual level to `normal` to clear the override.

| Level | Trigger | New work deferred |
| --- | --- | --- |
| 2 `shed_delivery` | DiskPressure, a node above 92% RAM, two nodes above 85% RAM, or a bucket above 90% quota | Delivery and experiments |
| 1 `shed_elastic` | A node above 85% RAM or a bucket above 80% quota | Experiments and their budget requests |
| 0 `normal` | No known trigger | None |

Check `cluster_pressure_node_ram_ratio`, `cluster_pressure_node_disk` and
`cluster_pressure_bucket_quota_ratio` to find the source. See [node alerts](nodes.md)
for disk and memory checks. Garage reports the higher fraction of the byte
and object limits. Unlimited buckets contribute no ratio.

The [Garage bootstrap Job](garage-bootstrap.md) updates the Pushgateway every
ten minutes. The incomplete data alert allows two intervals for a push after
a Pushgateway restart. After 30 minutes without an update, Prometheus ignores those
ratios and sets `cluster_pressure_degraded` to 1. Known triggers still apply.
If the query fails, author-apply logs the error. Manual limits still apply. The factory
status query reports `cluster_pressure.degraded`. Open runs continue.

The [capacity review and the incident responder](../../../../ARCHITECTURE.md#capacity-and-priority) read the same level. Prometheus
evaluates `ClusterOperatorBlind`, so the alert works while the factory is down. The metric starts at zero with each worker.
A cluster that had no responder in the last six days does not fire.
