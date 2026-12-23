# Four of 22 findings are closed, and the changes of one night caused four short outages

Reviewed `main` at `25d91b7806ecc1a2f80c6c187a6415268d5f71bd` and the live cluster on 2026-12-23, from 12:35Z to 16:15Z. The review was read-only.

231 pull requests merged from 22 December 22:00Z to 23 December 14:00Z. Their rollouts ended, except for some node files and one hook Job. The changes of this time and of the two hours after it caused four short outages. All four have ended.

Of the 22 findings of the first Wave-5 audit, four are closed, eight are partly closed and 10 are open. "Closed" here means that the live cluster shows the fix. The new defects are on [their own page](2026-12-23-w5b-six-node-cluster.md). The worst one is the wear of the server drives.

This page holds no security finding. [security.md](../security.md#findings-and-threat-model) sends each security finding to the private record.

## Outages of these changes

| Time on 23 December | What stopped | Cause | State |
| --- | --- | --- | --- |
| 06:03Z to 06:30Z | Seven review starts and one scheduled pass failed | The refresh of the warm runner ([#10457](https://github.com/jomcgi-org/homelab/pull/10457)) filled the agent disk | The runners have their own nodes since 12:59Z, see D-01 |
| 08:28Z to 10:33Z | k3s stopped four times, for about one minute each | A slow disk. Three times the CI runners kept it busy | The load moved to the new nodes, see [the other page](2026-12-23-w5b-six-node-cluster.md) |
| 14:07Z to 14:17Z | T3 had no agent sandboxes | The bridge started on the new storage node, which lacks its folder | [#10669](https://github.com/jomcgi-org/homelab/pull/10669) keeps it on the servers (E-02) |
| 14:38Z to 14:49Z | Remote builds of pull requests | [#10751](https://github.com/jomcgi-org/homelab/pull/10751) left out a setting that the new workers need | [#10771](https://github.com/jomcgi-org/homelab/pull/10771) added it |

The review found the last one at 14:39Z. The three old workers stayed Ready but could not reach the scheduler, and the new one did not start. One shadow check waited for seven minutes and then failed. The required check `pr-checks` does not use these workers. No alert fired, because `PodCrashLooping` and `WorkloadUnavailable` wait for 15 minutes. So after a change, look for the log line `Worker registered with scheduler`.

## Closed

| ID | Finding | What the cluster shows | Ticket |
| --- | --- | --- | --- |
| C-01 | Two planned reboots dropped workflow state | `CNPGStaleReplicaPromoted` is loaded. The reboot steps wait for a replica that streams, and then drain the node ([#10711](https://github.com/jomcgi-org/homelab/pull/10711)) | [HOME-2556](https://factory-plan.jomcgi.dev/factory/issue/HOME-2556) |
| C-02 | One node holds all alerting | The alert relay of [#10658](https://github.com/jomcgi-org/homelab/pull/10658) runs since 13:43Z. Alerts still stop with that node, but Discord now gets a notice | [HOME-2127](https://factory-plan.jomcgi.dev/factory/issue/HOME-2127) |
| C-07 | The OOM alert misses killed containers | `ContainerOOMKilled` and `NodeOutOfMemory` are loaded ([#10657](https://github.com/jomcgi-org/homelab/pull/10657)) | [HOME-2561](https://factory-plan.jomcgi.dev/factory/issue/HOME-2561) |
| D-04 | The embedding server reserves memory without a caller | The live pod reserves 2 GiB, 12 GiB before ([#10610](https://github.com/jomcgi-org/homelab/pull/10610)). It keeps its two CPUs | [HOME-1852](https://factory-plan.jomcgi.dev/factory/issue/HOME-1852) |

## Partly closed

| ID | Finding | Live now | Still open | Ticket |
| --- | --- | --- | --- | --- |
| A-01 | A run without a patch blocks its item for 168 hours | A run goes on with its open pull request ([#10485](https://github.com/jomcgi-org/homelab/pull/10485)). A run with a finished patch publishes it ([#10690](https://github.com/jomcgi-org/homelab/pull/10690)) | A failed run starts again without a limit. A first run without a patch still blocks the item ([live_wiring.go:776](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/factory/v2/worker/live_wiring.go#L773-L778)) | [HOME-2548](https://factory-plan.jomcgi.dev/factory/issue/HOME-2548) |
| A-03 | A failed tracker read starts an item that must wait | A coder no longer starts without a task ([#10693](https://github.com/jomcgi-org/homelab/pull/10693)) | The blocker check ([activities.go:78](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/factory/v2/worker/author/activities.go#L74-L82)) and the dispatcher ([live_wiring.go:826](https://github.com/jomcgi-org/homelab/blob/25d91b7806ecc1a2f80c6c187a6415268d5f71bd/projects/factory/v2/worker/live_wiring.go#L818-L828)) read an error as "no blocker" | [HOME-2550](https://factory-plan.jomcgi.dev/factory/issue/HOME-2550) |
| B-01 | No alert tests the sign-in | `EdgeSignInRefused` and `EdgeKeyReadsFailing` read both proxies since 13:49Z ([#10702](https://github.com/jomcgi-org/homelab/pull/10702)) | A wrong secret stays wrong until a person acts. The draft [#10707](https://github.com/jomcgi-org/homelab/pull/10707) corrects it in ten minutes | [HOME-2555](https://factory-plan.jomcgi.dev/factory/issue/HOME-2555) |
| C-03 | One process used all memory of a control-plane node | `NodeOutOfMemory` reports a kill | The sessions can use 58.5 of the 62.5 GiB, and their swap has no limit. So the limit does not protect k3s | [HOME-2557](https://factory-plan.jomcgi.dev/factory/issue/HOME-2557) |
| C-04 | One node down stalls the archives of the write-ahead log | Both object stores run on the storage node since 15:47Z ([#10774](https://github.com/jomcgi-org/homelab/pull/10774)). So a server that is down no longer stops the archives | The storage node alone can stop them. A comment in the cluster file still names three nodes | [HOME-2558](https://factory-plan.jomcgi.dev/factory/issue/HOME-2558) |
| C-05 | Three of four database clusters have no restore drill | `temporal-db` has a weekly drill. Its first run is on 27 December | `authentik-pg` and `grimoire` have none. `temporal-db` has no data checksums | [HOME-2559](https://factory-plan.jomcgi.dev/factory/issue/HOME-2559) |
| D-01 | The warm-runner refresh filled the disk that agents start from | The runners left the servers at 12:59Z, and each refresh first checks the free space. Three refreshes did not start for lack of space, and the one of 14:00Z worked. Two did not start, because the runners kept the disks busy. The one of 15:40Z failed after 26 minutes | The tests that HOME-2537 asks for, the old template after a failed run, and a second check of the space before the checkpoint | [HOME-2537](https://factory-plan.jomcgi.dev/factory/issue/HOME-2537) |
| D-02 | The storyboard job rewrites unchanged objects | Uploads fell from 30,296 to 252 an hour ([#10645](https://github.com/jomcgi-org/homelab/pull/10645)) | The mirrors still make 177,000 `HeadObject` calls an hour. The draft [#10734](https://github.com/jomcgi-org/homelab/pull/10734) removes most of them | [HOME-2563](https://factory-plan.jomcgi.dev/factory/issue/HOME-2563) |

## Open

No ticket in this table has a delegate, so the factory does not start one by itself.

| ID | Finding | Next step | Ticket |
| --- | --- | --- | --- |
| A-02 | A seed update deletes the templates in use first | Enlarge the reviewer pool, and then change the order | [HOME-2549](https://factory-plan.jomcgi.dev/factory/issue/HOME-2549) |
| A-04 | The coder never gets the checklist of its ticket | Render the checklist in the prompt | [HOME-2551](https://factory-plan.jomcgi.dev/factory/issue/HOME-2551) |
| A-05 | A factory merge closes an issue before its activation step | Read an `Activation:` line at the merge | [HOME-2552](https://factory-plan.jomcgi.dev/factory/issue/HOME-2552) |
| A-06 | A nested worktree or a stray file loses a finished turn | Store the patch before the other files | [HOME-2553](https://factory-plan.jomcgi.dev/factory/issue/HOME-2553) |
| A-07 | The pre-push review is never used again | Make the review hash the same before and after the push | [HOME-2554](https://factory-plan.jomcgi.dev/factory/issue/HOME-2554) |
| A-08 | A worker that is not Ready for 16 seconds can lose its turns | Change the Substrate fork. The live image is still `fork-78f4530f5f4b` | [HOME-2567](https://factory-plan.jomcgi.dev/factory/issue/HOME-2567) |
| C-06 | Long alerts no longer get a ticket | Run the alerts package as a CronJob | [HOME-2560](https://factory-plan.jomcgi.dev/factory/issue/HOME-2560) |
| C-08 | A short disk spike closes a node for an hour | Change `k3s-config.yaml`, remove two tolerations, and correct E-01. Then run the bootstrap script once | [HOME-2562](https://factory-plan.jomcgi.dev/factory/issue/HOME-2562) |
| D-03 | Renovate rebases red auto-merge PRs every hour | Joe approves one line in `renovate.json` | [HOME-2564](https://factory-plan.jomcgi.dev/factory/issue/HOME-2564) |
| D-05 | The chart bot restarts merge groups | Make no empty commit, as [#10791](https://github.com/jomcgi-org/homelab/pull/10791) does, and wait for open merge groups. Of the 160 commits of the bot until 16:00Z, 52 were empty | [HOME-2565](https://factory-plan.jomcgi.dev/factory/issue/HOME-2565) |

## Live sweep

| Area | Result | Known exceptions |
| --- | --- | --- |
| Argo CD | 62 applications. All are Synced and Healthy between two rollouts, with three exceptions | `cilium`, `factory-db-drill` and `bazel-scaleset`, see below |
| Workloads | 122 of 123 had all their pods at 16:09Z | The CI runner pool, see below. A set-up container of Grafana failed at 13:34Z and then passed. The kubelet evicted one NativeLink worker at 14:59Z, see the lower points of the other page |
| Hook Jobs | Each hook Job of a new release ran and succeeded | One changed limit waits for the next sync, see below |
| Alerts | Nine alerts fired at 13:41Z, and nine at 16:12Z. Each one has a known cause. No rule and no notification failed | See the list below |
| Databases | Four clusters healthy, replica lag 0, no log file waits for its archive | The last good drill of `factory-db` was on 13 December |
| Object storage | In the two hours to 15:40Z, 95% of the reads ended in 25 ms and 95% of the writes in 0.5 s. After the move it is 1 ms and 0.07 s | Both stores moved at 15:46Z, E-05 on the other page |
| Factory v2 | 45 to 90 reviews and 53 to 63 scheduled passes finished in each hour since 10:00Z | Two pull requests, see below |
| Bosun | Connected, and no failed turn in six hours | None |

These exceptions need an action or time:

- **The CI runner pool is short of workers since 15:41Z.** Unfinished deletes keep workers reserved (E-08 on the other page), and the pool update of [#10810](https://github.com/jomcgi-org/homelab/pull/10810) waits for free CPU. `bazel-scaleset` is Degraded, because its refresh failed at 16:06Z. The required check `pr-checks` does not use these runners.
- **`cilium` stays OutOfSync.** [#10663](https://github.com/jomcgi-org/homelab/pull/10663) stops the cause. An operator must still delete one old certificate Job once.
- **`factory-db-drill` stays Degraded** and gives three of the alerts. Its last run failed on 20 December, and the repaired drill runs next on 27 December.
- **Two Renovate pull requests waited for hours.** From 10:12Z to 12:20Z, 13 paid review turns of [#10494](https://github.com/jomcgi-org/homelab/pull/10494) and [#10496](https://github.com/jomcgi-org/homelab/pull/10496) ended without a report, 12 of them with exit code 1. The log does not say why, because the error text stays in the stored turn. [#10494](https://github.com/jomcgi-org/homelab/pull/10494) got its review at 14:07Z, and [#10496](https://github.com/jomcgi-org/homelab/pull/10496) has none yet. The draft [#10522](https://github.com/jomcgi-org/homelab/pull/10522) stops after three failed runs. It changes gate files, so Joe decides.
- **`FactoryV2StepFailing` fires for three steps, but only one step failed after 12:30Z, and only once.** The alert counts eight hours. The other causes were the object store, which did not answer at 09:12Z and from 10:50Z to 11:07Z, and a second review without room. [#10690](https://github.com/jomcgi-org/homelab/pull/10690) corrects the second one since 13:36Z.
- **The merge queue is slow.** From 14:00Z to 15:18Z `main` changed 48 times. The chart bot made 24 of these changes, and 12 were merges outside the queue. Each change restarts the open merge groups (D-05). A pull request waited 37 minutes in the median, against 10 minutes from midnight to 12:00Z.
- **The root disk of the first server is 74% full**, and `NodeDiskFilling` fires for it since 07:30Z.
- **One log filter has no effect.** [#9210](https://github.com/jomcgi-org/homelab/pull/9210) should drop a repeated Cilium warning. The filter looks for `pod=ate-system/`, but each line has `k8sPodName=ate-system/`. This warning is 31% of all stored log lines ([HOME-1545](https://factory-plan.jomcgi.dev/factory/issue/HOME-1545)).

## Two kinds of change do not become live by a merge

```mermaid
flowchart LR
  merge["Merge on main"] -- "starts" --> bot["Chart bot"]
  bot -- "raises the version for" --> argo["Argo CD"]
  merge -- "is read directly by 41 of 62 applications of" --> argo
  argo -- "applies to" --> live["Live cluster"]
  argo -- "runs only with another change" --> hook["Hook Job"]
  hook -- "changes" --> live
  merge -- "waits for" --> operator["Operator with host access"]
  operator -- "installs" --> node["Node files"]
  node -- "change" --> live
```

- **Node files** wait for an operator, and nothing reports the wait. Some files of the servers are older than `main` (E-03 on the other page).
- **A release that changes only a hook Job** starts no sync, because Argo CD does not compare hooks. The Job runs with the next change of the same application. At 16:12Z one change waited, the 30-minute limit of the `temporal-db-setup` Job. The next sync uses the new Job, so this one needs no action.

## Corrections to the first audit

- The [cost report](2026-12-23-w5-cost-latency-and-quota-efficiency.md) left the cause of the k3s stop at 09:17Z open. The drive of that server needed up to nine times longer for each request, and the node did not write more. Why the drive became slow is still open.
- The fix of D-01 names an I/O priority for k3s. It cannot work on these disks. The [other page](2026-12-23-w5b-six-node-cluster.md) has the evidence for both.

## Method and limits

A finding is closed only if its fix is on `main` and visible in the cluster. For an alert, that means that Prometheus loaded the rule and has data for it. No alert was made to fire. The sweep ran several times from 13:41Z to 16:09Z. Cluster facts are from the read-only session account, metrics from Prometheus and worker errors from Honeycomb. The review did not read stored turns, database rows or Secret values.
