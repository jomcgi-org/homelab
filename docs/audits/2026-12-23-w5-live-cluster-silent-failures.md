# Node restarts dropped workflow state and silenced the alerts

Reviewed `main` at `cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1` and the live cluster on 2026-12-23, from 06:05Z to 09:55Z. The review did not read bucket contents, Secret values or databases, and it did not run a restore. Two of the three nodes restarted 21 times from 19 to 22 December. Most findings are measurements of those outages.

## Findings

| ID | Severity | Finding | Seen | Ticket |
| --- | --- | --- | --- | --- |
| C-01 | High | Two planned reboots dropped committed workflow state | 21 December | [HOME-2556](https://factory-plan.jomcgi.dev/factory/issue/HOME-2556) |
| C-02 | High | One node holds all alerting | 56 of 127 hours | None, a branch has the fix |
| C-03 | High | One agent session can stop a control-plane node | 22 December | [HOME-2557](https://factory-plan.jomcgi.dev/factory/issue/HOME-2557) |
| C-04 | Medium | One node down stalls the WAL archives | 22 December | [HOME-2558](https://factory-plan.jomcgi.dev/factory/issue/HOME-2558) |
| C-05 | Medium | Three of four database clusters have no restore drill | Now | [HOME-2559](https://factory-plan.jomcgi.dev/factory/issue/HOME-2559) |
| C-06 | Medium | Long alerts no longer get a ticket | Since 15 December | [HOME-2560](https://factory-plan.jomcgi.dev/factory/issue/HOME-2560) |
| C-07 | Medium | The OOM alert misses killed containers | Four in seven days | [HOME-2561](https://factory-plan.jomcgi.dev/factory/issue/HOME-2561) |
| C-08 | Medium | A short disk spike closes a node for an hour | 19 December | [HOME-2562](https://factory-plan.jomcgi.dev/factory/issue/HOME-2562) |

All eight were open on `main` at `23f40e3a11` (09:58Z).

### C-01 Two planned reboots dropped committed workflow state

**What happens.** The reboot rule waits until the other two servers are Ready ([README.md:140](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/README.md#L140-L152)). Ready does not mean that a database replica caught up. On 21 December the replica's node became Ready at 14:33:30Z, and the primary's node began to stop within four seconds. The operator promoted the stale replica, because `temporal-db` replicates asynchronously ([cluster.yaml:18](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/temporal-db/resources/cluster.yaml#L18-L24)). No alert reports a promotion.

**Evidence.**

- The replica stopped with its node at 14:30:39Z. When it came back, it logged `could not connect to the primary server`.
- The operator logged that 14,536,928 bytes of WAL "may not be on this replica". The real loss is smaller, because a clean stop pads the last segment.
- A workflow scheduled for 14:32:00Z ran an activity until 14:33:31Z. Temporal stores a workflow before it starts an activity, so only the old primary held that record.

**Fix.** Before each reboot, wait until `cnpg_pg_wal_senders_streaming` is 1 for each two-instance cluster, then drain the node. The drain obeys the disruption budget of each primary, and a plain reboot skips it. Alert when `cnpg_pg_replication_in_recovery` of a pod changes from 1 to 0. Rollback: revert the text and the rule. Check: the next rolling reboot logs 0 missing bytes.

### C-02 One node holds all alerting

**What happens.** Prometheus has one replica on a node-local volume ([prometheus.yaml:189](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/prometheus/resources/prometheus.yaml#L189-L200)). If that node stops, Prometheus cannot start on another one. The relay sees this each minute and only writes it to its own log ([main.go:410](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/alert-relay/main.go#L410-L419)).

```mermaid
flowchart LR
  Prom["Prometheus, one node"] -->|"sends alerts to"| AM["Alertmanager"]
  AM -->|"posts each alert to"| Relay["Alert relay"]
  Relay -->|"posts with its webhook to"| Discord["Discord"]
  Relay -->|"C-02: polls each minute, only logs a failure of"| Prom
```

**Evidence.**

- `up{job="prometheus"}` has no samples for 56.3 of 127.2 hours, from 18 December 00:00Z to 23 December 07:15Z.
- Both other nodes were healthy in two of those holes: 8.9 hours from 21 December 14:49Z and 8.5 hours from 22 December 00:39Z. In the second hole, the relay logged 532 failed polls.

**Fix.** Let the relay post to Discord after five failed polls and once on recovery. The branch `t3/alert-relay-prometheus-outage` does this. Rollback: revert the change. Check: a unit test with a closed port sees one post. HOME-1202 tracks a watcher outside the cluster.

### C-03 One agent session can stop a control-plane node

**What happens.** The workstation node runs k3s, etcd and the interactive agent sessions. The slice of the session user has no limit for memory or swap. T3 Code limits its agents to 58.5 GiB, on a node with 62.5 GiB.

**Evidence.** On 22 December one session process held 54.3 GiB of memory, and the node had no free swap. The kernel killed the process at 23:38:46Z. `up{job="kubelet"}` for the node was 0 from 23:32:15Z to 23:39:15Z. No alert named the node or its memory.

**Fix.** Set `MemoryMax=40G` and `MemorySwapMax=16G` on the user slice with a systemd drop-in. Rollback: delete the drop-in. Check: `systemctl show` prints both limits.

### C-04 One node down stalls the WAL archives

**What happens.** Garage kept two copies in `dangerous` mode, so that writes continued with one node down. A change on 9 December set `consistent` mode, which needs both copies for a write ([README.md:856](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/README.md#L856-L873)).

**Evidence.** On 22 December one node was down from 00:39Z to 09:09Z. Each archiver retried one segment until the node returned: `factory-db` for 8.4 hours, `temporal-db` for 8.1 hours and `grimoire` for 5.8 hours (PostgreSQL logs). Five of the six nightly backups failed. On 19 December one evicted Garage pod had the same effect for 70 minutes (C-08).

**Fix.** Joe chooses in HOME-2558: return to `dangerous` mode, which HOME-1172 chose for this case, or record the effect in the README. Base backups now have about 10 parts and not 123, so the old multipart error is less likely (inferred). Rollback: revert `garage.toml`. Check: `cnpg_pg_stat_archiver_failed_count` stays flat while one Garage pod is down.

### C-05 Three of four database clusters have no restore drill

**What happens.** The weekly drill restores `factory-db` only ([drill.sh](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/db/drill/drill.sh)). No drill restores a backup of `temporal-db`, `authentik-pg` or `grimoire`. `temporal-db` also runs without data checksums, so a damaged page can enter its backups without an error.

**Evidence.**

- `cnpg_pg_settings_setting{name="data_checksums"}` is 0 for `temporal-db` and 1 for the other three clusters.
- `lastSuccessfulTime` of the `factory-db` drill is 13 December 05:16Z. The run of 20 December failed after 31 seconds, because the database webhook had no endpoint.

**Fix.** Use the same drill for the other three clusters, one at a time. [#10567](https://github.com/jomcgi-org/homelab/pull/10567) repaired it at 08:40Z, and its next run is on 27 December. [#10613](https://github.com/jomcgi-org/homelab/pull/10613) (open) lets it read every table. Turn on checksums for `temporal-db`. Rollback: remove the new CronJobs. Check: each cluster has a successful drill that is younger than eight days.

### C-06 Long alerts no longer get a ticket

**What happens.** The README promises a HOME issue for an alert that fires for 24 hours ([README.md:2103](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/README.md#L2103-L2111)). Only the v1 connector ran that code, and v1 stopped on 15 December.

**Evidence.** `count_over_time(ALERTS{alertstate="firing"}[7d:1m])/60 > 24` returned nine series at 07:26Z. The last automatic issues are from 11 December and cover five of them. `FactoryDBRestoreDrillStale` has no issue.

**Fix.** Run the [alerts package](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/connector/alerts/alerts.go#L1-L16) as a CronJob. Rollback: remove the CronJob. Check: the drill alert gets one issue.

### C-07 The OOM alert misses killed containers

**What happens.** The rule waits for an increase of `container_oom_events_total` ([container-memory.yml:16](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/prometheus/resources/rules/home-cluster/container-memory.yml#L16-L19)). The kill ends the container, and the next container starts a new series at 0.

**Evidence.** `kube_pod_container_status_last_terminated_reason{reason="OOMKilled"}` named four containers in seven days, and `ContainerOOMKilled` had no sample. The counter rose once, for the whole node in C-03, and the rule excludes that series.

**Fix.** Alert on that reason while its termination time is less than one hour old. Add `increase(container_oom_events_total{id="/"}[15m]) > 0` for the node. Both expressions return past kills. Rollback: revert the rule. Check: a rule test starts a new series for each container.

### C-08 A short disk spike closes a node for an hour

**What happens.** The kubelet refuses new pods when less than 10% of the disk is free ([k3s-config.yaml:71](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/nodes/k3s-config.yaml#L67-L71)). A k3s default keeps the node closed until 20% is free ([agent.go:196](https://github.com/k3s-io/k3s/blob/v1.37.2%2Bk3s1/pkg/daemons/agent/agent.go#L192-L199)). The runbook names the first level only ([README.md:2530](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/README.md#L2530-L2531)).

Two Deployments tolerate the disk taint, so the scheduler keeps placing their pods there ([relay.yaml:28](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/t3/resources/relay.yaml#L28-L33), [values.yaml:73](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/t3-ate/chart/values.yaml#L73-L78)). The kubelet refuses each pod ([eviction_manager.go:161](https://github.com/kubernetes/kubernetes/blob/v1.37.2/pkg/kubelet/eviction/eviction_manager.go#L161-L184)), and the controller makes the next one.

**Evidence.**

- On 19 December the free space of the workstation node was below 10% from 11:01Z to 11:07Z (`container_fs_usage_bytes`, root disk). Then 17% was free, but the node opened only at 12:14Z, five minutes after a cleanup to 29%.
- For those 70 minutes one Garage pod and two database instances were down. The two Deployments made 12,693 pods, and none ran.
- On 4 December one of the Deployments made 7,646 pods in 30 minutes.
- On 23 December the second server came to 10.72% free at 09:04Z (D-01 in the [cost report](2026-12-23-w5-cost-latency-and-quota-efficiency.md)).
- kube-state-metrics used 238 MiB of its 256 MiB (`container_memory_working_set_bytes`), and the etcd snapshot grew from 132 MB to 244 MB.

**Fix.** Add `eviction-minimum-reclaim=nodefs.available=2%` to `kubelet-arg` and remove both tolerations. Rollback: revert the change. Check: the next disk pressure ends about five minutes after 12% is free, and `kube_pod_status_phase{phase="Failed"}` stays flat.

## Defects of these outages that are fixed

- **Failover waited for one backup pod.** CloudNativePG loads the `barman-cloud` plugin before it chooses a new primary, and the plugin was one pod. On 21 December `factory-db` needed more than 7 minutes for a new primary. `authentik-pg` has no plugin and needed 2. [#10553](https://github.com/jomcgi-org/homelab/pull/10553) runs two plugin pods since 07:55Z (HOME-2524). The operator is still one pod (HOME-2531).
- **The page for a stopped alert relay had no webhook.** Alertmanager failed to send it on 5, 21 and 22 December. [#10568](https://github.com/jomcgi-org/homelab/pull/10568) gave it a working key at 09:15Z (HOME-1611).

## What a loss costs today

All backups stay on the same three nodes. HOME-129 and HOME-2103 track an off-site copy.

| Store | Copies | Last backup, 23 December | Restore proof | Loss of its node (inferred) |
| --- | --- | --- | --- | --- |
| `factory-db`, `temporal-db` | 2 | 02:46Z, 03:17Z | 13 December, none | Seconds of writes, 2 minutes |
| `authentik-pg` | 2 | 03:01Z | None | Seconds of writes, 2 minutes |
| `grimoire` | 1 | 03:15Z | None | Manual restore |
| Substrate Postgres | 1 | None | None | All actor records (HOME-1321) |
| Home Assistant, Zigbee2MQTT | 1 | 03:30Z, 03:15Z | 30 November | Up to a day of state, manual restore |

The movable pods of any node fit on the other two by their requests. These wait for their node:

- **Workstation node:** Mosquitto, all sessions and the push guard, so no factory push.
- **Agent node with Prometheus:** all alerting, Substrate Postgres and Zigbee2MQTT.
- **Other agent node:** `grimoire`, Home Assistant and the NativeLink cache.

## Controls that held

- 66 public images still resolve. The nodes pulled the 21 private ones again within hours.
- No certificate needs a person in the next 60 days. The database certificates end from 12 February, and their operator renews them a week before (upstream default).
- Pod replacement does not depend on a webhook, so a dead webhook cannot block it.
- OTLP export had no refused, failed or queued data in 24 hours, and Prometheus had no rule failures.
- At the other six promotions since 19 December, the replica held all WAL up to the last published position.
- etcd snapshots ran every six hours on each node, the last one at 06:00Z.

## Method and limits

- Metrics go back seven days, logs and events 60 days. The kernel line of C-03 comes from the node's journal.
- Prometheus does not scrape the snapshot store, NativeLink, Substrate Postgres, the alert relay or etcd. A new service needs a scrape job.
- The review did not test `kubectl drain`, receipt in Discord or the user-visible effect of C-01.
- k3s also stopped three times on 23 December. The cost report describes the cause (D-01).
- Known work is absent here: v1 alert rules (HOME-2513), [#10508](https://github.com/jomcgi-org/homelab/pull/10508), [#10517](https://github.com/jomcgi-org/homelab/pull/10517) and the shared sandbox disk (HOME-1076).
