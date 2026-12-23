# Scrape alerts

| Alert | Fires when |
| --- | --- |
| `ScrapeTargetDown` | At least one discovered target in the job has a failing scrape for 15 minutes (warning). While `NodeNotReady` fires, it sends no message. |
| `ScrapeJobMissing` | A job that discovers its targets has no `up` series for 15 minutes (warning). |

A target that Prometheus cannot read also blinds each rule that reads it. A
job with an alert of its own for that, such as `GarageNodeDown`, is in neither
alert.

For a down target, open the job on the Prometheus Targets page. Read the last
scrape error and check the named pod's readiness, metrics port and network
policy. For targets without a pod label, use the job to find the failing target.
For a pod on the host network, also check the
[node firewall](../../../../nodes/factory-firewall.nft).

For a missing job, compare Service Discovery with the job definition in
[`prometheus.yml`](../prometheus.yml). Check the namespace, selectors and
relabel filters against the running workloads. After recovery, verify that
the expected targets appear and each has `up == 1`.
