# Substrate worker sizing, 12 December 2026

This audit uses main at `e9241b4dd23b78086727b710edad26fb042f83a2`. The numbers below describe configuration. Current node headroom, snapshot growth and start latency remain unverified.

## Worker budget

The binding template passes `worker.resources` into the WorkerPool. For one coder pool and its review pool, the configured requests are:

| Pool | CPU per worker | Memory per worker | HPA floor / cap | CPU at cap | Memory at cap |
| --- | --- | --- | --- | --- | --- |
| Coder | 250m | 768Mi | 1 / 32 | 8 cores | 24Gi |
| Reviewer | 250m | 640Mi | 12 / 14 | 3.5 cores | 8.75Gi |

Together those workers request 3.25 cores and 8.25Gi at the floors. At the caps they request 11.5 cores and 32.75Gi before node services and other pools. Each eligible node must have room for a whole pod. The atelet overlay also requests 544Mi for `objectstore-plugin` and 80Mi for `atelet`. [WorkerPool template](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/chart/templates/_binding.tpl#L174-L204), [coder settings](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/deploy/values.yaml#L233-L268), [reviewer settings](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/deploy/values.yaml#L291-L316), [DaemonSet requests](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/substrate/resources/kustomization.yaml#L259-L279).

## Ranked remediation backlog

### High. Keep a new send queued when capacity is unknown

On first install the reaper may have written no capacity row. A census failure can also leave a row older than 45 seconds. `Engine.awaitWorker` releases the send in either case. With a fresh row and no free worker it holds the send, then releases it after `intervals.workerWait` (five minutes). A full pool can therefore receive a placement it cannot satisfy. This can happen above zero when every ready worker is busy. [Capacity checks](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/connector/dispatch/workers.go#L76-L105), [deadline](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/connector/dispatch/workers.go#L118-L132), [deployment](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/deploy/values.yaml#L450-L458), [failure paths](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/worker-pool-autoscaling.md#L134-L155).

For opted-in pools, defer initial placement on unknown capacity and return a retryable capacity error at the deadline. Keep continuation handling separate. Test missing, stale and fresh-but-full rows with a fake clock. Assert zero outbound sends at expiry and one send after a retry sees a fresh free worker.

### High. Budget for checkpoint accumulation during an upload stall

The atelet waits one minute before upload and can detach after five minutes once a durable copy exists. If uploads stall during a burst of suspends, local checkpoints can keep growing beyond five minutes. The target Garage stores one copy. Its one-day lifecycle applies only to two actor prefixes and deletion runs daily. Remote expiry cannot free local checkpoints awaiting upload. Losing the only remote copy after detach can cost a session. [Delay flags](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/substrate/resources/kustomization.yaml#L181-L195), [atelet destination](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/substrate/values/atelet.yaml#L1-L7), [SNAPSHOT_BINDINGS and lifecycle](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/garage/resources/garage_init.py#L212-L247).

Alert on local checkpoint space remaining against bytes produced during an upload outage. Size the threshold from a suspend burst on a test node. Pause uploads there, suspend several test actors and verify the alert fires before space runs out. Restore uploads and verify remote restore succeeds before counting detached bytes as reclaimed.

### Medium. Account for review work before placement

`factory.autoscaledPools` marks the reviewer unbound. Its pending series stays at zero even when reviews wait. A burst beyond the ready floor therefore waits for actor placement to raise demand. The adapter requires both demand sources and the spare series. The HPA can request more workers immediately after it sees demand, but the documented path includes a 15-second census, a 30-second scrape, an HPA sync and scheduling. These intervals give no upper bound on readiness. [Pool classification](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/chart/templates/_autoscaling.tpl#L264-L285), [adapter expression](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/prometheus-adapter/values.yaml#L60-L81), [HPA target and behavior](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/chart/templates/_autoscaling.tpl#L220-L260), [timing](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/worker-pool-autoscaling.md#L116-L138), [review sends](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/worker-pool-autoscaling.md#L157-L165).

Publish pending review placements before sending and retire the synthetic zero for that pool. With 12 busy workers and two queued reviews, verify the metric requests at least 14 before either placement succeeds. Remove one input series and verify the adapter returns no value so the HPA cannot scale down on partial demand.

### Low. Check node fit before raising the cap

A change that raises requests and replicas together can leave old and new workers competing for CPU on eligible nodes. The deployment records a zero-surge rollout and explains why it split the previous resize. A higher cap alone cannot make an unschedulable pod ready. [Rollout constraint](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/deploy/values.yaml#L233-L249), [worker placement](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/substrate/resources/kustomization.yaml#L340-L344).

Add a sizing check to the resize procedure. Render the new requests, subtract existing requests on each eligible node and count whole workers that fit both CPU and memory. Exercise the check with a node that has enough memory but only 249m CPU free. It must contribute zero slots for either worker. Complete the request rollout before increasing the cap.

This audit changes documentation only. Installing or reverting it requires no cluster action.
