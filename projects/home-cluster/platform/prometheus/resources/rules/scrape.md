# Scrape alerts

| Alert | Fires when |
| --- | --- |
| `ScrapeTargetDown` | At least one discovered target in the job has a failing scrape for 15 minutes. |
| `ScrapeJobMissing` | A required job has no `up` series for 15 minutes. |

For a down target, open the job on the Prometheus Targets page. Read the last
scrape error and check the named pod's readiness, metrics port and network
policy. For targets without a pod label, use the job to find the failing target.

For a missing job, compare Service Discovery with the job definition in
[`prometheus.yml`](../prometheus.yml). Check the namespace, selectors and
relabel filters against the running workloads. After recovery, verify that
the expected targets appear and each has `up == 1`.
