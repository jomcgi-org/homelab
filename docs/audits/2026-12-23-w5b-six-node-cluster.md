# Six nodes work, but the drives of the three servers are almost worn out

Reviewed `main` at `25d91b7806ecc1a2f80c6c187a6415268d5f71bd` and the live cluster on 2026-12-23, from 12:35Z to 16:15Z. The review was read-only.

Two workers and one storage node joined the three servers between 12:20Z and 12:37Z, and all six nodes work. The audit found nine defects, and three of them are already fixed in the cluster.

The most serious defect is on the old nodes. The drive of the first server has used 99% of its rated life, and it warns that its reliability is degraded. The other two servers are at 86% and 88%. All live databases are on these three drives. Joe decides about new drives in [HOME-2589](https://factory-plan.jomcgi.dev/factory/issue/HOME-2589).

A busy disk also stopped k3s four times this morning. Since 15:48Z the CI runners, NativeLink and the object stores are on the new nodes, so most of that load is gone. Correct E-01 before the next bootstrap run.

This page holds no security finding. [security.md](../security.md#findings-and-threat-model) sends each security finding to the private record. The state of the 22 findings of the first Wave-5 audit is on [its own page](2026-12-23-w5b-overnight-closure.md).

## Findings

| ID | Severity | Finding | State at 16:15Z | Ticket |
| --- | --- | --- | --- | --- |
| E-06 | High | The drives of all three servers are near the end of their rated life | Open, Joe decides | [HOME-2589](https://factory-plan.jomcgi.dev/factory/issue/HOME-2589), [HOME-2590](https://factory-plan.jomcgi.dev/factory/issue/HOME-2590) |
| E-01 | Medium | A bootstrap run that skips a node cuts it off | Open | [HOME-2586](https://factory-plan.jomcgi.dev/factory/issue/HOME-2586) |
| E-02 | Medium | The T3 bridge can start on a node without its host folder | Fixed at 14:19Z, [#10669](https://github.com/jomcgi-org/homelab/pull/10669) | [HOME-2585](https://factory-plan.jomcgi.dev/factory/issue/HOME-2585) |
| E-03 | Medium | Some node files of the servers are older than `main` | Open | [HOME-2587](https://factory-plan.jomcgi.dev/factory/issue/HOME-2587) |
| E-04 | Medium | Unfinished uploads filled the disks of two servers | Fixed at 14:16Z, [#10719](https://github.com/jomcgi-org/homelab/pull/10719) | [HOME-2064](https://factory-plan.jomcgi.dev/factory/issue/HOME-2064) |
| E-05 | Medium | CI still wrote to the disks of two etcd servers | Fixed at 15:48Z, [#10774](https://github.com/jomcgi-org/homelab/pull/10774) and [#10788](https://github.com/jomcgi-org/homelab/pull/10788) | [HOME-2588](https://factory-plan.jomcgi.dev/factory/issue/HOME-2588), [HOME-2593](https://factory-plan.jomcgi.dev/factory/issue/HOME-2593) |
| E-07 | Medium | Each start of a CI runner writes 16 GB to a worker drive | Open | [HOME-2591](https://factory-plan.jomcgi.dev/factory/issue/HOME-2591) |
| E-08 | Medium | A CI runner start that stops early keeps its worker | Open, [#10820](https://github.com/jomcgi-org/homelab/pull/10820) brings most of the fix | [HOME-2594](https://factory-plan.jomcgi.dev/factory/issue/HOME-2594) |
| E-09 | Medium | A large container image slows etcd on the server that downloads it | Open | [HOME-2595](https://factory-plan.jomcgi.dev/factory/issue/HOME-2595) |

## E-06 The drives of all three servers are near the end of their rated life

**What happens.** Each server has one drive ([README.md:262-267](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/home-cluster/README.md#L262-L267)), and each drive has 256 GB. The three drives hold etcd and all databases. Until 15:46Z they also held the main object store with the backups. A drive counts how much of its rated life is used. At 100% the estimate of the vendor ends, but the drive can still work ([Intel](https://www.intel.com/content/www/us/en/support/articles/000056596/memory-and-storage/client-ssds.html)).

**Evidence.** The health log of each drive at 15:36Z. A second reader, `udisks2`, gave the same values for the servers at 14:06Z.

| Node | Rated life used | Written in total | Written per day, 15 to 19 December | Written on 23 December until 15:40Z |
| --- | --- | --- | --- | --- |
| First server | 99%, and the drive reports "degraded" | 126 TB | 0.7 TB | 1.5 TB |
| Second server | 86% | 118 TB | 0.5 TB | 1.8 TB |
| Third server | 88% | 144 TB | 0.7 TB | 2.0 TB |
| Storage node | 7% | 147 TB | New node | 0.1 TB |
| Workers | 0% and 3% | 1 TB and 4 TB | New nodes | 0.7 TB and 0.9 TB |

- One percent of the first drive was 1.3 TB until now. So at the December rate it reaches 100% in two days or less. At the rate of 23 December it needs 13 hours or less.
- At the December rate, the third server reaches 100% in about four weeks and the second in about six. So two drives can fail close together.
- No drive has a media error, and all spare blocks are free.
- The mirror to R2 waits for a private bucket and has never run ([values.yaml:1-3](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/home-cluster/platform/backup-mirror/chart/values.yaml#L1-L3)). So all backups are in this cluster. The etcd snapshots stay on the drive of each server ([k3s-config.yaml:46-47](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/home-cluster/nodes/k3s-config.yaml#L46-L47)).
- Some volumes on these drives have only one copy. One of them is the database of Substrate, and it has no backup ([README.md:248-250](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/home-cluster/README.md#L248-L250)).
- Prometheus has no metric from a health log, so no alert can fire.
- Since the start of the first server on 22 December, the interactive sessions made 44% of its writes.

**Fix.** Start the mirror first. [#10748](https://github.com/jomcgi-org/homelab/pull/10748) encrypts its copies, and Joe makes the bucket. Copy each volume that has only one copy. Then replace one drive at a time, the first server first. Before the next drive, wait until etcd and the databases are complete again. [HOME-2589](https://factory-plan.jomcgi.dev/factory/issue/HOME-2589) has the options for Joe. `ate-exporter` can publish the health log, and an alert at 80% then gives weeks of notice ([HOME-2590](https://factory-plan.jomcgi.dev/factory/issue/HOME-2590)).

Rollback: put the old drive back, but only before the server joins again with the new one. After that, etcd refuses the old member. Check: each server drive is below 50%, and one run of the mirror copied its four buckets.

## A busy disk stopped k3s four times

Each server has one disk, and etcd shares it with all other work of that node. k3s on a server uses only the etcd of the same server. When k3s cannot renew its lease in time, it logs `leaderelection lost` and stops. systemd starts it again, and the kubelet is away for 48 to 71 seconds.

```mermaid
flowchart LR
  ci["CI runners, NativeLink and the snapshot store"] -- "wrote to" --> disk[("Disk of a server")]
  disk -- "delays each write of" --> etcd["etcd on that server"]
  etcd -- "answers too late for" --> lease["Lease of k3s"]
  lease -- "expires and stops" --> k3s["k3s with the kubelet"]
  k3s -- "leaves without a kubelet" --> pods["Pods and agent turns"]
```

A slow sync is an etcd write to disk that takes more than one second. A full I/O stall is the share of time in which all work on a node waits for its disk. Before each stop, the disk of the server that stopped was slow:

| Stop | Server that stopped | Slow syncs there in the three minutes before | Longest of them | Highest full I/O stall there |
| --- | --- | --- | --- | --- |
| 08:28Z | Second | 12 | 4.0 s | 65% |
| 09:17Z | First | 17 | 2.1 s | 2% |
| 09:23Z | Second | 4 | 2.1 s | 40% |
| 10:32Z | Third | 1 | 1.2 s | 62% |

The CI runners caused the load on the second and third server. No runner worked on the first server at 09:17Z. The drive there needed 11 ms for a request from 09:00Z to 09:10Z, and 94 ms from 09:20Z to 09:30Z. The node did not write more in that time. This drive is the most worn one (E-06), but the cause of the delay is open. The full I/O stall stayed low because other work on that node did not wait. So measure the slow syncs too.

The runner pool left the second server at about 09:28Z. The slow requests of its etcd fell from 200 to 29 a minute. On the third server, where the pool went, they rose from 66 to 111. The pool left the servers at 12:59Z ([#10698](https://github.com/jomcgi-org/homelab/pull/10698)), and NativeLink left them at 15:11Z (E-05). The table has the slow requests of etcd, with the slow syncs in brackets.

| Hour | First server | Second server | Third server |
| --- | --- | --- | --- |
| 08Z | 5,659 (17) | 11,071 (204) | 3,945 (1) |
| 09Z | 6,983 (133) | 6,120 (209) | 5,678 (2) |
| 10Z | 4,389 (14) | 2,762 (0) | 8,125 (5) |
| 11Z | 979 (23) | 999 (0) | 3,894 (32) |
| 12Z | 262 (0) | 340 (0) | 3,293 (26) |
| 13Z | 50 (0) | 49 (0) | 601 (11) |
| 14Z | 61 (0) | 424 (0) | 2,687 (19) |
| 15Z | 8 (0) | 63 (0) | 406 (4) |

Two more facts change the next steps:

- **The planned I/O weight cannot help** ([HOME-1801](https://factory-plan.jomcgi.dev/factory/issue/HOME-1801)). The [runbook](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/home-cluster/platform/prometheus/resources/rules/nodes.md#L25-L29) asks for a disk scheduler that uses weights. All three servers use `none`, and `io.cost` is off. The weight also ranks k3s only against other system services. The pods are in another branch of the control groups, so their share stays the same.
- **No alert names a k3s stop.** `up{job="kubelet"}` was 0 at each of the four, for less than one minute. `NodeNotReady` waits five minutes. Prometheus drops the start time of the kubelet ([prometheus.yml:94](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/home-cluster/platform/prometheus/resources/prometheus.yml#L81-L95)). Keep `process_start_time_seconds` in that job, and alert when it changes without a restart of the node ([HOME-1695](https://factory-plan.jomcgi.dev/factory/issue/HOME-1695)).

## E-01 A bootstrap run that skips a node cuts it off

**What happens.** `bootstrap-nodes.sh` has one list of workers and one of storage nodes ([lines 21-22](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/home-cluster/nodes/bootstrap-nodes.sh#L21-L22)). The lists choose the nodes to install. They also become the firewall peers of every node ([lines 71-81](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/home-cluster/nodes/bootstrap-nodes.sh#L71-L81)). The header tells the operator to set an empty list to skip the workers ([lines 11-14](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/home-cluster/nodes/bootstrap-nodes.sh#L11-L14)). That run removes the workers from the firewall of each server, and it restarts k3s. A skipped node then cannot open a new connection to an API server. After some minutes, Kubernetes starts its pods on other nodes.

**Evidence.** `firewall-peers.sh` ran in a scratch folder with documentation addresses. The full lists gave three peers. The lists without one worker gave two. An empty list removed the file ([lines 28-31](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/home-cluster/nodes/firewall-peers.sh#L28-L31)). Each run ended with exit code 0. No operator ran the script this way yet.

**Fix.** Make the peer list from every known node, and use the two lists only to choose what to install. Stop before the first change when a Ready node is not in the peer list. Rollback: run the script again with the full lists. Check: a run for one node leaves the peer file of each server unchanged.

## E-02 The T3 bridge can start on a node without its host folder

**What happened.** The T3 bridge connects the workbench on the first server with the agent sandboxes. It needs a socket folder that only the first server has. Its rule selected a node without the agent label ([values.yaml:63-71](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/home-cluster/platform/t3-ate/chart/values.yaml#L63-L71)). That was one node until the storage node came. A release stops the old pod before it starts the new one. So a release could leave T3 without its agent sandboxes, and one did.

**Evidence.** From 14:07Z to 14:17Z the bridge had no running pod. A release had put the new pod on the storage node, and it stayed Pending there. The folder does not exist on that node, and the volume requires it ([deployment.yaml:214-219](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/home-cluster/platform/t3-ate/chart/templates/deployment.yaml#L214-L219)).

**Fixed.** [#10669](https://github.com/jomcgi-org/homelab/pull/10669) also requires the control-plane label. Its release is live since 14:19Z, and the new pod took a sandbox request at 14:20Z.

## E-03 Some node files of the servers are older than `main`

**What happens.** Argo CD does not apply the files in `projects/home-cluster/nodes`. An operator installs them with the bootstrap script ([README.md:111-112](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/home-cluster/README.md#L111-L112)). Nothing compares the files of a node with Git, so a merged change can wait for weeks.

**Evidence.** At 15:40Z only the storage node had each file of `main`.

- The step that lets the API server read its sign-in keys inside the cluster has not run ([README.md:696-716](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/home-cluster/README.md#L696-L716)). So the API server still reads them through Cloudflare.
- The file that labels an agent node is missing on the second and third server. If such a node registers again, it has no agent label.
- Both workers lack the script that loads the hardware watchdog. It came to `main` at 12:35Z, after their installation. Their watchdog is active without it.

**Fix.** First correct E-01, and let the script check the etcd quorum before it stops a server. Then run it once with its default lists. The same run installs the new disk limit of [HOME-2562](https://factory-plan.jomcgi.dev/factory/issue/HOME-2562). Then export the hash of each installed file from each node, and alert on a difference. Rollback: run the previous version of the script. Check: each node reports the hashes of the files that the script rendered for it.

## E-04 Unfinished uploads filled the disks of two servers

**What happened.** A client that stops in the middle of a large upload leaves its parts in Garage. The expiry rule covers finished objects only ([garage_init.py:323-327](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/home-cluster/platform/garage/resources/garage_init.py#L323-L327)). The ten-minute job printed the unfinished parts but did not delete them ([line 810](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/home-cluster/platform/garage/resources/garage_init.py#L808-L811)).

**Evidence.** The snapshot store in GiB, on the second and third server together:

| Part | At 13:32Z | At 14:48Z |
| --- | --- | --- |
| Block files on the disks | 94.2 | 30.9 |
| Finished objects | 32.5 | 26.5 |
| Parts of unfinished uploads | 39.1 | 4.4 |
| Blocks that these two counts do not explain | 22.6 | 0 |

At 13:32Z, 62 GiB held no finished object. That was 13% of each disk.

**Fixed.** [#10719](https://github.com/jomcgi-org/homelab/pull/10719) deletes uploads that are older than six hours in each run. Its first run at 14:16Z ended the uploads of 172 objects, and Garage then freed their 57 GiB. The other 6 GiB were finished objects that expired.

## E-05 CI still wrote to the disks of two etcd servers

**What happened.** The runners moved to the workers at 12:59Z, but two other parts of CI stayed on the second and third server:

- **The snapshot store** had one pod on each of them ([garage-snapshots.yaml:12-15](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/home-cluster/platform/garage/resources/garage-snapshots.yaml#L12-L15)). So each snapshot of a runner crossed the network to the disk of an etcd server.
- **Remote execution** had one NativeLink worker on each agent node ([worker.yaml:35-43](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/home-cluster/platform/nativelink/resources/worker.yaml#L35-L43)). Its cache was a volume of the third server ([nativelink.yaml:81-82](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/home-cluster/platform/nativelink/resources/nativelink.yaml#L81-L82)).

**Evidence.**

- During a build at 14:33Z, NativeLink made 58% of the writes on the second server and 87% on the third.
- At 14:48Z a release emptied that cache, so the next builds ran again in full. The third server then had up to 49% full I/O stall. etcd logged 16 slow syncs there from 14:50Z to 15:02Z.
- A new runner snapshot of 13 GiB arrived from 13:23Z to 13:26Z. The third server then had up to 26% full I/O stall until 13:33Z. etcd logged 10 slow syncs there from 13:20Z to 13:45Z, and none on the other two.

**Fixed.** All of these writes now go to the new nodes:

- [#10779](https://github.com/jomcgi-org/homelab/pull/10779) and [#10788](https://github.com/jomcgi-org/homelab/pull/10788) moved the NativeLink workers and the cache to the CI workers, from 15:02Z to 15:17Z.
- [#10774](https://github.com/jomcgi-org/homelab/pull/10774) moved both object stores to the storage node. The clients had no store for about 90 seconds from 15:46Z. The next set-up run found no bucket with fewer objects than before. The databases archived their log files again from 15:48Z.

In the ten minutes to 15:00Z, the second and third server wrote 35 and 55 MB/s. From 15:20Z to 16:00Z they wrote 6 MB/s or less, and no server logged a slow sync.

**Two rules remain** for the change after the move:

- The new store must write each block to the disk before it answers (`data_fsync = true`, which is [off by default](https://garagehq.deuxfleurs.fr/documentation/reference-manual/configuration/)). Until the move, a second copy repaired a block that a power cut lost. The new store keeps one copy.
- The old volumes must stay until the mirror to R2 has one good run (E-06). They hold the objects of 15:46Z. The mirror covers only four of the 29 buckets.

Rollback of the stores: copy the new objects back, and then move the clients back. Rollback of NativeLink: remove its new node label. Its old cache volume is still on the third server. Check: for one day, no server logs `slow fdatasync` while a new runner snapshot arrives.

## E-07 Each start of a CI runner writes 16 GB to a worker drive

**What happens.** A CI runner starts from a warm snapshot. Each start unpacks its own copy of the `bazel-out` volume, which is 15.8 GB, on the drive of the worker. [#10735](https://github.com/jomcgi-org/homelab/pull/10735) raised the limit from one to three runners on each worker at 14:08Z. [#10810](https://github.com/jomcgi-org/homelab/pull/10810) raised it for the first worker to five at 16:03Z.

**Evidence.** From 13:00Z to 14:10Z, 33 starts and 23 finished jobs wrote 612 GB. That is 27 GB for each job, with its build and the refresh. With three runners, the disk of the first worker became the limit:

| Measure, first and second worker | 13:10Z to 14:00Z, one runner each | 14:10Z to 16:00Z, up to three runners each |
| --- | --- | --- |
| Writes | 79 and 76 MB/s | 78 and 106 MB/s |
| Time with more than 30% full I/O stall | 43% and 0% | 88% and 34% |

- The vendor rates the drive of the second worker for [150 TB of writes](https://americas.kioxia.com/en-us/business/ssd/client-ssd/bg6.html). That is about 5,600 jobs. At the rate of 13:00Z to 16:00Z, 95 MB/s, it is 18 days.
- The same drive was at 78 °C at 15:36Z, and its limit is 83 °C. It has slowed itself down 109 times because of heat, for 130 seconds in total. The drive of the first worker was at 61 °C and has never done this.
- Over 30% full I/O stall, the refresh of the warm runner did not start ([values.yaml:208-209](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/home-cluster/platform/substrate/scaleset-bridge/deploy/values.yaml#L208-L209)). The runs of 14:30Z and 15:25Z stopped for this reason. [#10799](https://github.com/jomcgi-org/homelab/pull/10799) raised the limit to 70% at 15:30Z.

**Fix.** Unpack the volume once on each worker as a read-only base, and give each runner its own layer on it. Or make the volume smaller ([HOME-2591](https://factory-plan.jomcgi.dev/factory/issue/HOME-2591)). Until then, more runners on the first worker do not help, because its disk is already the limit. Give the second worker more cooling. Rollback: go back to one copy for each start. Check: a start writes less than 2 GB before the first build step.

## E-08 A CI runner start that stops early keeps its worker

**What happens.** A runner start can stop early, for example after 180 seconds or at a release of the runner controller. The controller then has 15 seconds to delete the runner ([client.go:416-425](https://github.com/jomcgi-org/ate-ci-runner/blob/d7585d66e432ed6b2b5dcdf675351064bc5764f7/pkg/substrate/client.go#L416-L425)). That is too short while the node still unpacks the snapshot. The clean-up later skips each runner that is in deletion ([lines 586-592](https://github.com/jomcgi-org/ate-ci-runner/blob/d7585d66e432ed6b2b5dcdf675351064bc5764f7/pkg/substrate/client.go#L586-L592)). So nothing repeats the delete, and Substrate keeps the worker reserved ([workflow_delete.go:80-90](https://github.com/jomcgi-org/substrate/blob/78f4530f5f4bbfd27ec0fe747c2490d10a2e7b69/cmd/ateapi/internal/controlapi/workflow_delete.go#L80-L90)).

**Evidence.** Four workers were lost from 15:40Z to 16:06Z: one by the time limit, two by a release, and one by a failed refresh. At 16:12Z only three of the eight wanted runners worked. Two more workers were missing for another reason: the update of [#10810](https://github.com/jomcgi-org/homelab/pull/10810) waited for free CPU, because each old worker reserves almost twice as much. No alert reads the counters of this controller. These runners do not make a required check yet.

**Fix.** Version 0.5.14 of the controller repeats each unfinished delete of a runner, and [#10820](https://github.com/jomcgi-org/homelab/pull/10820) brings it to the cluster. The refresh needs the same rule, because it also tries its own delete only once ([tagrefresh.go:580-586](https://github.com/jomcgi-org/ate-ci-runner/blob/v0.5.14/pkg/tagrefresh/tagrefresh.go#L580-L586)). Then add an alert for a delete that takes more than ten minutes. Rollback: the previous version of the controller. Check: stop the controller during a start. After its next clean-up, the worker takes a new runner.

## E-09 A large container image slows etcd on the server that downloads it

**What happens.** Renovate starts each hour on any node, and its image has 2.6 GB. The kubelet deletes unused images when a disk is more than 70% full ([k3s-config.yaml:75-76](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/home-cluster/nodes/k3s-config.yaml#L75-L76)). So the servers downloaded the same image 13 times from 18 to 23 December.

**Evidence.** The third server downloaded it from 16:00:01Z to 16:02:41Z. Its etcd logged 33 slow syncs until 16:02:46Z, and the longest took 2.9 seconds. No server had logged one since 15:17Z.

**Fix.** Run both Renovate jobs on the storage node. It has no etcd, and it has the memory for them ([HOME-2595](https://factory-plan.jomcgi.dev/factory/issue/HOME-2595)). Rollback: remove the node selector. Check: for one day, no server logs a slow sync in the first five minutes of an hour.

## The other agent pools can stay for now

The runners were the heavy writers. All other agent pools run on the second server, and they reserve less than 1 CPU and 4 GiB there. From 13:00Z to 16:10Z the full I/O stall of that server was 17% at most. So the disk gives no reason to move them. [HOME-275](https://factory-plan.jomcgi.dev/factory/issue/HOME-275) holds the decision about their place.

If they move, keep them away from the runners. A turn on the first worker would wait for the same busy disk (E-07).

## Lower points

- The storage node has no taint, so it collects ordinary pods. At 13:56Z it ran the model broker, Bosun, Alertmanager and the alert relay, each with one replica. A `PreferNoSchedule` taint sends new pods to the other nodes first. Set it in `k3s-storage-pool.yaml` and once with `kubectl taint`, because k3s reads the file only when a node registers.
- `NodeIOStalled` fires for the two workers when their runners use the whole disk (E-07). No etcd runs there. Give the runner nodes another limit, so that the alert keeps its meaning for the servers.
- A NativeLink worker lost its work volume at 14:59Z. The kubelet evicted it, because the volume passed 10 GiB. The limit of its store does not count the folder for executables ([worker.json5:36-42](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/home-cluster/platform/nativelink/resources/worker.json5#L36-L42)). [#10788](https://github.com/jomcgi-org/homelab/pull/10788) gives the volume 16 GiB since 15:11Z.
- Prometheus reads only the main store ([prometheus.yml:578-582](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/home-cluster/platform/prometheus/resources/prometheus.yml#L578-L582)). So no metric shows the size or the health of the snapshot store.
- The main store still has a bucket with the backups of the kagent database, about 4 GiB. The platform removed kagent on 15 December, and no manifest on `main` names this bucket. So it has no limit and no expiry, and the move of E-05 copied it too. Joe decides about its deletion.
- No metric reports the hardware watchdog. It was active on all six nodes at 13:22Z.

## Controls that held

- **Join token.** An early version of [#10654](https://github.com/jomcgi-org/homelab/pull/10654) used the token of the servers. The merged version makes a token for one agent that ends after one hour. No new node holds a server token.
- **Firewall.** The installed file is equal to Git on all six nodes, and each peer list is complete. On the LAN, the etcd ports accept only servers.
- **Host settings.** The kernel and its panic settings are equal on all six nodes. The clocks differ by 15 ms at most, but the new nodes show the time of London and the servers show UTC. The other five nodes send their kernel logs to the first server.
- **Metrics and logs.** Prometheus reads all six nodes, and logs of all six arrive. The disk alerts cover them since 13:25Z ([#10691](https://github.com/jomcgi-org/homelab/pull/10691)), and the Grafana dashboards since 13:49Z ([#10699](https://github.com/jomcgi-org/homelab/pull/10699)).
- **Placement.** No disruption budget and no spread rule needs exactly three nodes. No database volume is on a new node. The default pod security level and the network policies apply to new nodes without a change.

## Method and limits

Host facts are from read-only commands over SSH. Cluster facts are from the read-only session account, and metrics are from Prometheus. etcd logs a request as slow after 100 ms. The slow syncs are lines of the k3s log, so a sync that never ended is not in the count. The full I/O stall is a two-minute rate. The writes of a node are from `sysstat`, and the writes of a pod are from its control group. The used life is the value that each drive reports.

The review did not restart a node, fill a disk or start the bridge on another node. E-01 is a test of the script outside the cluster, and E-02 is read from the live rules.
