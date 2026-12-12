# WorkerPool autoscaling under bursts

Source snapshot on 12 December 2026. Counts below are configured workers. Delay estimates are conditional models. Live queue age, pod start latency, effective feature gates and available node slots are unverified.

## Where a queued send becomes a replica request

The connector records an attempt before issuing it. Prometheus scrapes its pending count and the reaper's census independently. A second path through the capacity table decides whether the connector can release the send. A successful scale request alone cannot release it. [Pending collector][pending] · [wake sequence][wake] · [release decision][wait]

```mermaid
flowchart TD
    C[Connector] -->|exposes pending attempts| P[Prometheus]
    R[Reaper] -->|exposes actors and spare| P
    P -->|answers pool query| A[Prometheus Adapter]
    A -->|serves external metric| H[HorizontalPodAutoscaler]
    H -->|writes scale| W[WorkerPool]
    W -->|supplies pod readiness| R
    R -->|writes ready and busy| D[worker_pool_capacity]
    D -->|gates send| C
```

**Producer boundary.** The connector reads on scrape, emits explicit idle zeroes for configured pools and omits a failed read. The reaper decodes actor assignments, counts distinct occupied pods and invalidates an uncertain census. Reading all actors makes census duration and the age of the last successful observation worth measuring as occupancy grows. An unbound pool gets synthetic pending zero from the reaper, so a caller waiting outside the connector is invisible until placement. [Pending collector][pending] · [actor scan][scan] · [freshness][fresh] · [unbound pools][unbound]

**Metrics and API boundary.** For each namespace and pool, the adapter takes the maximum per source, requires both actors and pending, and adds spare only for positive total demand. Actors 3, pending 2 and spare 1 yield 6. Complete idle inputs yield 0. Any absent input yields no sample, which can strand a cold pool or retain an expensive warm one. Duplicate scrapes cannot double the count, but a higher overlapping sample wins. The labels select a pool across namespaces. Keep both selectors and restrict metric publishers. [Query][query] · [fixtures][fixtures] · [HPA selector][hpa] · [missing metric recovery][failure]

**Transport and ownership.** One critical-priority adapter serves live queries to Prometheus. Its one-minute relist discovers names. It does not refresh demand values. Policy admits aggregation and probe traffic on 6443 and permits API delegation and Prometheus reads. Loss of the endpoint, delegated authorization or the Prometheus route can interrupt scaling across pools. The HPA metric reader is scoped to one metric, while the adapter retains its resource-reader role. Argo ignores replicas on named pools with RespectIgnoreDifferences so a sync can coexist with HPA writes. Check both inventories during renames. [Adapter settings][settings] · [network policy][network] · [Argo ownership][argo] · [same-namespace isolation][isolation]

## Responsiveness and queue pressure

With AverageValue 1, the wanted count translates to a replica recommendation bounded by the floor and cap. Scale-up permits the entire cap in 15 seconds with no stabilization. Zero tolerance matters at larger pool sizes where one missing worker can fall inside the default ten percent band. Inspect the stored behavior because the feature gate can discard tolerance. For a newly recorded attempt, the documented 30-second scrape and 15-second HPA sync can consume roughly 45 seconds before scheduling even begins. Add pod scheduling, image start, readiness, the next 15-second capacity write and dispatch retry. This sum assumes healthy periodic reads and gives no upper bound under resource pressure. [HPA behavior][hpa] · [wake sequence][wake] · [gate failure][failure]

The deployed coder floor/spare/cap is 1/2/32. Non-control arms can name an agent without the base pool's wake signal or capacity row, hence the chart rejects a zero floor for that combination. Reviewer settings are 12/2/14. The reviewer sends directly, so the template requires a floor covering review concurrency, at least one spare and room above the floor. At twelve occupied workers plus two spare, additional reviews or goal checks compete at the cap. Increasing spare cannot create a fifteenth worker. [Coder values][coder] · [review values][review] · [render guards][guards] · [arm check][arms]

A held attempt remains pending. Initial sends subtract busy workers and local releases since the last census. Continuations need one ready worker because the session may retain its actor. Reservations and the first-hold timestamp live in process memory. A restart can forget both, and simultaneous senders can consume the same apparent slot. Missing rows, read errors, rows older than 45 seconds and expiry of the deployed five-minute wait release the send. At saturation these paths can turn a queued attempt into an ambiguous placement outcome. The database computes age on its own clock. [Admission logic][wait] · [expiry][expiry] · [capacity read][row] · [wait setting][deadline]

## Scale-down and the cost of reserve

With default stabilization of 1,800 seconds and a limit of one removal per 300 seconds, a sustained fall from 32 to 1 takes roughly 30 + 30 × 5 = 180 minutes from the last high recommendation to the last desired reduction, assuming the first reduction at window expiry, timely reconciliation and no rebound. Renewed demand can extend the tail. Measure actual pod disappearance separately. Cost-based ordering prefers idle workers, while the optional drain guard requires a matching drained UID and zero cost for ReplicaSet deletion. Placement during retirement and admission denial can decouple desired replicas from safe reclamation. Shortening either timer before testing that race risks an occupied worker. [Defaults][guards] · [policy][down] · [retirement sequence][retire] · [admission][delete]

Opting into guarded retirement grants the controller namespace pod patch access bounded by fail-closed admission checks on identity, pool, UID and allowed mutation. A separate policy controls marker creation and preservation. Verify the controller and reaper prerequisites before enabling the guard. Reverting the flag leaves previously drained workers unavailable until replacement. The chart default is off. [Write boundary][write] · [marker boundary][marker] · [deployment order][order] · [default switch][switch]

Size the floor for arrivals invisible before placement and the spare for additional simultaneous starts during the measured ready-worker replenishment interval. For each pool replay historical arrivals and completions in windows of that length. Compare candidate floors and spares on p95 initial-send wait, timeout count and idle worker-minutes, including the long scale-down tail. Price each extra ready coder at 250m CPU and 768Mi requested memory, each reviewer at 250m and 640Mi. Cap the budget by whole slots on eligible nodes under simultaneous peaks. Idle metric zero discards spare, so only a floor buys first-arrival capacity after full contraction. [Query][query] · [coder resources][coder] · [review resources][review] · [sizing audit][budget]

## Ranked implementation and verification plan

| Rank and phase | Proposed change | Verification and release gate |
| --- | --- | --- |
| 1 · Baseline | Trace attempt commit, scrape, HPA recommendation, pod Ready, capacity write and first send by pool. Record queue age, missing samples and desired versus ready alongside demand. [Wake sequence][wake] · [capacity read][row] | Replay idle, step burst, sustained cap and source loss. An absent input must produce no sample and an explicit measurement gap. Split initial and continuation wait distributions. [Fixtures][fixtures] · [admission logic][wait] |
| 2 · Admission | For opted-in initial sends, retain retryable work on unknown capacity or deadline. Persist a bounded reservation keyed by attempt and pool with transactional acquisition and reconciliation. Preserve continuation semantics. [Release decision][wait] · [expiry][expiry] | Regression against current behavior: seed a stale row, expire the wait and assert zero outbound initial sends. Restore one slot, race two dispatchers across a restart and require exactly one release. Check oldest pending age for starvation. [Capacity read][row] · [sizing backlog][backlog] |
| 3 · Headroom | Shadow reviewer pending demand from durable pre-placement work. Before switching producer, reconcile accepted work and retries, then retire synthetic pending for that pool. Replay floor/spare candidates within node fit. [Unbound contract][unbound] · [review values][review] | Burst from idle and from twelve occupied reviewers. Compare time to first free slot and goal-check placement with current settings. Verify no duplicate counting across handoff and that a missing source still holds scaling. [Fixtures][fixtures] · [backlog][backlog] |
| 4 · Reclamation | Canary a shorter stabilization window on one pool only after validating guarded retirement. Change the removal period independently. [Admission][delete] · [deployment order][order] | Alternate short bursts and idle intervals. Race suspend and placement with deletion. Require no lost actor, reject missing or stale UID, compare pod-minutes saved against cold-start waits. Restore prior timers on regression. [Retirement sequence][retire] · [chart tests][tests] |

Fresh installation of this report requires only the checkout. For a future pool rollout, first verify the external metric with all three inputs, capacity rows, WorkerPool scale support, Argo exclusions and any required scale-to-zero gate. Exercise a first send before lowering the floor. Keep the existing arm and reviewer render guards. Reverting the report removes only this analysis. The proposed runtime experiments each require their own change and verification. [Failure and rollout][failure] · [Argo ownership][argo] · [render guards][guards] · [arm check][arms]

[pending]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/factory/connector/metrics/pooldemand.go#L21-L30
[wake]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/factory/worker-pool-autoscaling.md#L118-L142
[wait]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/factory/connector/dispatch/workers.go#L54-L116
[scan]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/factory/connector/internal/reaper/census.go#L120-L189
[fresh]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/factory/connector/internal/reaper/census.go#L313-L339
[unbound]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/factory/connector/internal/reaper/census.go#L248-L266
[query]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/home-cluster/platform/prometheus-adapter/values.yaml#L58-L81
[fixtures]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/home-cluster/platform/prometheus-adapter/adapter_test.py#L117-L199
[hpa]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/factory/chart/templates/_autoscaling.tpl#L218-L251
[failure]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/factory/worker-pool-autoscaling.md#L194-L213
[settings]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/home-cluster/platform/prometheus-adapter/values.yaml#L24-L56
[network]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/home-cluster/platform/prometheus-adapter/resources/network-policy.yaml#L12-L38
[argo]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/factory/deploy/application.yaml#L122-L157
[isolation]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/home-cluster/platform/prometheus-adapter/adapter_test.py#L202-L227
[coder]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/factory/deploy/values.yaml#L258-L268
[review]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/factory/deploy/values.yaml#L300-L316
[guards]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/factory/chart/templates/_autoscaling.tpl#L11-L41
[arms]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/factory/chart/templates/_autoscaling.tpl#L49-L61
[expiry]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/factory/connector/dispatch/workers.go#L118-L130
[row]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/factory/connector/store/poolcapacity.go#L10-L34
[deadline]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/factory/deploy/values.yaml#L454-L458
[down]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/factory/chart/templates/_autoscaling.tpl#L242-L260
[retire]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/factory/worker-pool-autoscaling.md#L67-L100
[delete]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/factory/chart/templates/_autoscaling.tpl#L164-L199
[write]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/factory/chart/templates/_autoscaling.tpl#L62-L128
[marker]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/factory/chart/templates/_autoscaling.tpl#L130-L162
[order]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/factory/worker-pool-autoscaling.md#L101-L114
[switch]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/factory/chart/values.yaml#L509-L513
[budget]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/docs/audits/2026-12-12-substrate-worker-sizing.md#L5-L15
[backlog]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/docs/audits/2026-12-12-substrate-worker-sizing.md#L18-L40
[tests]: https://github.com/jomcgi-org/homelab/blob/9249a21511150c9af9e44483310a2e80893b7ec2/projects/factory/chart/autoscaling_test.py#L522-L563
