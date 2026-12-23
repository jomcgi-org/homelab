# Node restarts dropped workflow state and silenced the alerts

Reviewed `main` at `cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1` and the live cluster on 2026-12-23, from 06:05Z to 09:55Z. The review did not read bucket contents, Secret values or databases, and it did not run a restore. An independent review after the merge corrected this page.

The three nodes restarted 27 times from 19 to 22 December. No node sent a log or an event from 20 December 14:35Z to 21 December 10:51Z. So the whole cluster was down for about 20 hours (inferred). Most findings are measurements of these outages.

## Findings

| ID | Severity | Finding | Seen | Ticket |
| --- | --- | --- | --- | --- |
| C-01 | High | Two planned reboots dropped committed workflow state | 21 December | [HOME-2556](https://factory-plan.jomcgi.dev/factory/issue/HOME-2556) |
| C-02 | High | One node holds all alerting | 17 hours with two healthy nodes | None, [#10658](https://github.com/jomcgi-org/homelab/pull/10658) has the fix |
| C-03 | High | One process used all memory of a control-plane node | 22 December | [HOME-2557](https://factory-plan.jomcgi.dev/factory/issue/HOME-2557) |
| C-04 | Medium | One node down stalls the archives of the write-ahead log (WAL) | 22 and 23 December | [HOME-2558](https://factory-plan.jomcgi.dev/factory/issue/HOME-2558) |
| C-05 | Medium | Three of four database clusters have no restore drill | At the review | [HOME-2559](https://factory-plan.jomcgi.dev/factory/issue/HOME-2559) |
| C-06 | Medium | Long alerts no longer get a ticket | Since 15 December | [HOME-2560](https://factory-plan.jomcgi.dev/factory/issue/HOME-2560) |
| C-07 | Medium | The OOM alert misses killed containers | Four in seven days | [HOME-2561](https://factory-plan.jomcgi.dev/factory/issue/HOME-2561) |
| C-08 | Medium | A short disk spike closes a node for an hour | 19 December | [HOME-2562](https://factory-plan.jomcgi.dev/factory/issue/HOME-2562) |

On `main` at `f85a8896ad` (11:53Z), C-05 had a part of its fix, and the other seven were open.

### C-01 Two planned reboots dropped committed workflow state

**What happens.** The reboot rule waits until the other two servers are Ready ([README.md:140](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/README.md#L140-L152)). Ready does not mean that a database replica caught up. On 21 December the replica's node became Ready at 14:33:30Z, and the primary's node began to stop within four seconds. The database operator promoted the stale replica, because `temporal-db` replicates asynchronously ([cluster.yaml:18](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/temporal-db/resources/cluster.yaml#L18-L24)). No alert reports a promotion.

**Evidence.**

- The replica stopped with its node at 14:30:39Z. When it came back, it logged `could not connect to the primary server`.
- The new primary logged that at least 14,536,928 bytes of WAL may not be on this replica. The real loss is smaller, because a clean stop pads the last segment.
- The clean-up pass `orphan-sweep` of 14:32:00Z ran an activity until 14:33:31Z. Temporal stores a workflow before it starts an activity, so only the old primary held that record. A later pass repeated the work, and no other lost record is known.
- At the other six promotions since 19 December, the old primary left no final position. So their loss is not known.

The severity is High, because the same rule covers the database of the tracker, and no alert reports a loss.

**Fix.** Before each reboot, wait until `cnpg_pg_wal_senders_streaming` is 1 for each two-instance cluster, then drain the node. The drain obeys the disruption budget of each primary, and a plain reboot skips it. After the reboot, run `kubectl uncordon`. Alert when `cnpg_pg_replication_in_recovery` of a pod changes from 1 to 0. Rollback: revert the text and the rule. Check: after each drain, read the log of the new primary with `kubectl logs`. It must say `This replica has all the data of the previous primary`. A drain on 23 December gave that line for `temporal-db` at 10:43:26Z.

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
- Both other nodes were healthy for 17.4 of those hours: 8.9 hours from 21 December 14:49Z, and 8.5 hours from 22 December 00:39Z. The relay logged 532 failed polls from 00:40Z to 09:32Z on 22 December.
- The other holes include the outage of the whole cluster. Only a watcher outside the cluster can report that (HOME-1202).

**Fix.** [#10658](https://github.com/jomcgi-org/homelab/pull/10658) (open at 11:53Z) lets the relay post when 10 of its last 20 polls failed. It posts again every 12 hours, and at the end. Rollback: revert the change. Check: its test sees one post after 10 failed polls and none after nine.

### C-03 One process used all memory of a control-plane node

**What happens.** The workstation node runs k3s, etcd and the interactive sessions. One process took the memory that k3s needed.

**Evidence.** On 22 December one session process held 54.3 GiB of memory, and the node had no free swap. The kernel killed the process at 23:38:46Z. `up{job="kubelet"}` for the node was 0 from 23:32:15Z to 23:39:15Z. No alert named the node or its memory.

**Fix.** Give the sessions a budget for memory and swap in a systemd drop-in. Then k3s and the pods keep their part. The swap is compressed memory, so both values count. HOME-2557 holds them. Rollback: delete the drop-in and run `systemctl daemon-reload`. Check: the next kill of a session process logs `constraint=CONSTRAINT_MEMCG`, and k3s stays active.

### C-04 One node down stalls the archives of the write-ahead log (WAL)

**What happens.** Garage kept two copies in `dangerous` mode, so that writes continued with one node down. A change on 9 December set `consistent` mode, which needs both copies for a write ([README.md:856](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/README.md#L856-L873)).

**Evidence.** On 22 December one node was down from 00:39Z to 09:09Z. Three of the four archivers retried one segment until the node returned: `factory-db` for 8.4 hours, `temporal-db` for 8.1 hours and `grimoire` for 5.8 hours (PostgreSQL logs). Five of the six nightly backups failed. On 19 December one evicted Garage pod had the same effect for 70 minutes (C-08). On 23 December the third server was down for planned work until 11:08Z. `grimoire` was down with it, and from 10:45Z the other three archivers failed, `factory-db` 57 times.

**Fix.** Joe chooses in HOME-2558: `dangerous` mode, which HOME-1172 chose for this case, or a README line that archives and backups wait. Base backups now have about 10 parts and not 123, so the old multipart error is less likely (inferred). Rollback: revert `garage.toml`. Check: `cnpg_pg_stat_archiver_failed_count` stays flat while one Garage pod is down.

### C-05 Three of four database clusters have no restore drill

**What happens.** The weekly drill restores `factory-db` only ([drill.sh](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/db/drill/drill.sh)). No scheduled drill restores a backup of `temporal-db`, `authentik-pg` or `grimoire`. One manual restore of a `grimoire` backup succeeded on 5 December ([ARCHITECTURE.md:248-249](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/grimoire/ARCHITECTURE.md#L248-L249)). `temporal-db` also runs without data checksums, so a damaged page can enter its backups without an error.

**Evidence.**

- `cnpg_pg_settings_setting{name="data_checksums"}` is 0 for `temporal-db` and 1 for the other three clusters.
- `lastSuccessfulTime` of the `factory-db` drill is 13 December 05:16Z. The run of 20 December failed after 31 seconds, because the database webhook had no endpoint.

**Fix.** Use the same drill for `authentik-pg` and `grimoire`. [#10648](https://github.com/jomcgi-org/homelab/pull/10648) added one for `temporal-db` at 11:44Z. [#10567](https://github.com/jomcgi-org/homelab/pull/10567) repaired the freshness check of the `factory-db` drill at 08:40Z and raised the retries from two to six. No drill ran since then, and the next two are on 27 December. The database operator is still one pod (HOME-2531), so the failure of 20 December can come back. [#10613](https://github.com/jomcgi-org/homelab/pull/10613) lets the drill read every table since 10:16Z.

CloudNativePG sets checksums only when it creates a cluster, so `temporal-db` needs an import into a new cluster. Rollback: remove the new CronJobs, and keep the old cluster until the new one passes a drill. Check: each cluster has a successful drill that is younger than eight days.

### C-06 Long alerts no longer get a ticket

**What happens.** The README promises a HOME issue for an alert that fires for 24 hours in total in seven days ([README.md:2103](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/README.md#L2103-L2111)). Only the v1 connector ran that code, and v1 stopped on 15 December.

**Evidence.** `count_over_time(ALERTS{alertstate="firing"}[7d:1m])/60 > 24` returned nine series at 07:26Z. The last automatic issues are from 11 December and cover five of them. `FactoryDBRestoreDrillStale` has no issue.

**Fix.** Add a small command that calls the [alerts package](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/connector/alerts/alerts.go#L1-L16), and run it as a CronJob. It needs the factory database and a tracker key, as v1 did. Rollback: remove the CronJob. Check: the drill alert gets one issue.

### C-07 The OOM alert misses killed containers

**What happens.** The rule waits for an increase of `container_oom_events_total` ([container-memory.yml:16](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/prometheus/resources/rules/home-cluster/container-memory.yml#L16-L19)). The kill ends the container, and the next container starts a new series at 0.

**Evidence.** `kube_pod_container_status_last_terminated_reason{reason="OOMKilled"}` named four containers in seven days, and `ContainerOOMKilled` had no sample. The counter rose once, for the whole node in C-03, and the rule excludes that series.

**Fix.** [#10657](https://github.com/jomcgi-org/homelab/pull/10657) (open at 11:53Z) alerts while the kill is less than one hour old. For a Job pod it joins `kube_pod_container_status_terminated_reason` with `kube_pod_completion_time`. A second alert reads `container_oom_events_total{id="/"}` for the node. Rollback: revert the rule. Check: a rule test starts a new series for each container.

### C-08 A short disk spike closes a node for an hour

**What happens.** The kubelet refuses new pods when less than 10% of the disk is free ([k3s-config.yaml:71](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/nodes/k3s-config.yaml#L67-L71)). A k3s default keeps the node closed until 20% is free ([agent.go:196](https://github.com/k3s-io/k3s/blob/v1.37.2%2Bk3s1/pkg/daemons/agent/agent.go#L192-L199)). The runbook names the first level only ([README.md:2530](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/README.md#L2530-L2531)).

Two Deployments tolerate the disk taint, the mark that keeps new pods off the node. So the scheduler keeps placing their pods there ([relay.yaml:28](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/t3/resources/relay.yaml#L28-L33), [values.yaml:73](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/t3-ate/chart/values.yaml#L73-L78)). The kubelet refuses each pod ([eviction_manager.go:161](https://github.com/kubernetes/kubernetes/blob/v1.37.2/pkg/kubelet/eviction/eviction_manager.go#L161-L184)), and the controller makes the next one.

**Evidence.**

- On 19 December the free space of the workstation node was below 10% from 11:01Z to 11:07Z (`container_fs_usage_bytes`, root disk). Then 17% was free, but the node opened only at 12:14Z, five minutes after a cleanup raised it above 20%.
- For those 70 minutes one Garage pod and two database instances were down. The two Deployments made 12,693 pods, and none ran.
- On 4 December one of the Deployments made 7,646 pods in 30 minutes.
- On 23 December the second server came to 10.72% free at 09:04Z (D-01 in the [cost report](2026-12-23-w5-cost-latency-and-quota-efficiency.md)).
- kube-state-metrics used up to 252 MiB of its 256 MiB (`container_memory_working_set_bytes`), and the etcd snapshot grew from 132 MB to 244 MB.

**Fix.** Add `eviction-minimum-reclaim=nodefs.available=2%` to `kubelet-arg`, and remove both tolerations. Argo CD does not apply this file ([k3s-config.yaml:7-10](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/nodes/k3s-config.yaml#L7-L10)), so run `bootstrap-nodes.sh` from the workstation node. It restarts k3s on one server at a time, and a restart can end a running turn (A-08 in the [factory report](2026-12-23-w5-factory-v2-security-and-replay.md)). Rollback: revert the change and run the script again. Check: the next disk pressure ends about five minutes after 12% is free, and `kube_pod_status_phase{phase="Failed"}` stays flat.

## Defects of these outages that are fixed

- **Failover waited for one backup pod.** CloudNativePG loads the `barman-cloud` plugin before it chooses a new primary, and the plugin was one pod. On 21 December `factory-db` needed more than 7 minutes for a new primary. `authentik-pg` has no plugin and needed 2. Since 07:55Z on 23 December, two plugin pods run ([#10553](https://github.com/jomcgi-org/homelab/pull/10553), HOME-2524). The operator is still one pod (HOME-2531).
- **The page for a stopped alert relay had no webhook.** Alertmanager failed to send it on 5, 21 and 22 December. [#10568](https://github.com/jomcgi-org/homelab/pull/10568) lets it use the webhook of the relay since 09:15Z (HOME-1611). No test post reached the real channel yet.

## What a loss costs today

All backups stay on the same three nodes. A job for an off-site copy exists, but it is off until it has a bucket (HOME-129, HOME-2103). Its list does not include `grimoire`.

| Store | Copies | Last backup, 23 December | Restore proof | Loss of its node (inferred) |
| --- | --- | --- | --- | --- |
| `factory-db` | 2 | 02:46Z | 13 December | Seconds of writes, 2 minutes |
| `temporal-db` | 2 | 03:17Z | None | Seconds of writes, 2 minutes |
| `authentik-pg` | 2 | 03:01Z | None | Seconds of writes, 2 minutes |
| `grimoire` | 1 | 03:15Z | 5 December | Manual restore |
| Substrate Postgres | 1 | None | None | All actor records (HOME-1321) |
| Home Assistant, Zigbee2MQTT | 1 | 03:30Z, 03:15Z | 30 November | Up to a day of state, manual restore |

The etcd snapshots also have a hole. Each node must make one every six hours, and 16 of the 54 since 19 December are missing. No node has one between 20 December 12:00Z and 21 December 12:00Z.

The movable pods of any node fit on the other two by their requests. These wait for their node:

- **Workstation node:** Mosquitto, all sessions and the push guard, so no factory push.
- **Agent node with Prometheus:** all alerting, Substrate Postgres and Zigbee2MQTT.
- **Other agent node:** `grimoire`, Home Assistant, the NativeLink cache and the hikes refresh.

## Controls that held

- 66 public images still resolve. The nodes pulled the 21 private ones again within hours.
- No certificate needs a person in the next 60 days. The database certificates end from 12 February, and their operator renews them a week before (upstream default).
- Pod replacement does not depend on a webhook, so a dead webhook cannot block it.
- OTLP export had no refused, failed or queued data in 24 hours, and Prometheus had no rule failures.

## Method and limits

- Metrics go back seven days, logs and events 60 days. The kernel line of C-03 comes from the node's journal.
- Five services have no scrape job. A new service needs one.
- The review did not test receipt in Discord or the user-visible effect of C-01.
- k3s also stopped three times on 23 December before 10:00Z. The cost report describes the two stops on the second server (D-01). The cause of the stop on the workstation node is open.
- Known work is absent here: v1 alert rules (HOME-2513), [#10508](https://github.com/jomcgi-org/homelab/pull/10508), [#10517](https://github.com/jomcgi-org/homelab/pull/10517) and the shared sandbox disk (HOME-1076).
