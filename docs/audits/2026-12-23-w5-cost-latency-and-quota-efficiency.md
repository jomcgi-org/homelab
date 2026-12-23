# Two scheduled jobs fill and wear the disks without a new result

Reviewed `main` at `cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1` and the live cluster on 2026-12-23, from 06:05Z to 10:05Z. The BuildBuddy API and the factory database were not available, so the CI stage split and the stored spend rows were not checked. A figure marked (inferred) covers more time or more nodes than the measurement. An independent review after the merge corrected this page.

## Findings

The finding with the best return for its effort comes first.

| ID | Severity | Finding | Measured size | Ticket |
| --- | --- | --- | --- | --- |
| D-01 | High | The warm-runner refresh filled the disk that agents start from | 366 GiB written and 137 GiB downloaded in 297 minutes | [HOME-2537](https://factory-plan.jomcgi.dev/factory/issue/HOME-2537) |
| D-02 | Medium | The storyboard job rewrites 2,481 unchanged objects every five minutes | 464 GiB of disk writes a day on one node | [HOME-2563](https://factory-plan.jomcgi.dev/factory/issue/HOME-2563) |
| D-03 | Medium | Renovate rebases red auto-merge PRs every hour | 16 of 86 review starts | [HOME-2564](https://factory-plan.jomcgi.dev/factory/issue/HOME-2564) |
| D-04 | Low | The embedding server reserves memory without a caller | 12 GiB, 7% of the memory of the cluster | [HOME-1852](https://factory-plan.jomcgi.dev/factory/issue/HOME-1852) |
| D-05 | Medium | The chart bot restarts merge groups | 34 restarts, 112 minutes a week | [HOME-2565](https://factory-plan.jomcgi.dev/factory/issue/HOME-2565) |

On `main` at `f85a8896ad` (11:53Z), D-03 and D-05 were still open. D-01, D-02 and D-04 had their main fix.

### D-01 The warm-runner refresh repeated its work until the disk was full

**What happened.** A CronJob started every five minutes and prepared a warm snapshot for the shadow CI runners ([values.yaml:132](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/substrate/scaleset-bridge/deploy/values.yaml#L132-L134)). Without a usable snapshot, a run started from the base template. It downloaded and extracted every external repository onto the disk that all agents share ([values.yaml:121](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/substrate/scaleset-bridge/deploy/values.yaml#L121-L126)). The same drive holds etcd and the databases.

```mermaid
flowchart LR
  Job["Refresh job"] -->|"looks for"| Tag{"Usable snapshot?"}
  Tag -->|"yes: adds a layer to"| Warm["Warm snapshot"]
  Tag -->|"no: starts from"| Base["Base template"]
  Base -->|"extracts all repositories to"| Disk[("Shared agent disk")]
  Disk -->|"runs out of space and stops"| Fail["Failed run"]
  Fail -->|"leaves no snapshot for"| Job
  Review["Review start"] -->|"needs space on"| Disk
  K3s["k3s with etcd"] -->|"waits for the drive of"| Disk
```

**Evidence.** From 22 December 23:00Z to 23 December 09:17Z, 56 of 59 finished runs failed (`kube_job_status_failed`). The table covers the first 469 minutes.

| Active work | Minutes | Disk writes, GiB a minute | Downloads, GiB a minute |
| --- | --- | --- | --- |
| None | 32 | 0.06 | 0.05 |
| Runner job only | 36 | 0.96 | 0.10 |
| Refresh only | 297 | 1.23 | 0.46 |
| Both | 104 | 1.68 | 0.37 |

- Disk writes are the falls of `ate_filesystem_available_bytes`, a lower bound. Downloads are `container_network_receive_bytes_total` of the sandbox egress proxy. The sources are independent.
- One file system had less than 50 MB free in 28 samples from 05:40Z to 06:11Z, and in five more from 07:52Z to 08:48Z. Seven review starts for four PRs (06:03Z to 06:11Z) and the 06:30Z arbiter pass failed with `no space left on device`.
- Three caps on the snapshot cache (20, 12 and 8 GiB) did not end the failures. The run of 07:40Z started on a server with 20.5 GiB free. Its checkpoint filled the disk at 07:52Z and failed.
- The root disk of the second server came to 10.72% free at 09:04Z. Kubernetes evicts pods below 10%.
- From 08:25Z to 09:15Z, all tasks of the second server waited for the disk at once for 29 to 67% of the time (`container_pressure_io_stalled_seconds_total`).
- k3s stopped on the second server at 08:29Z and 09:24Z. The stop at 09:24Z also ended a coder turn (A-08 in the [factory report](2026-12-23-w5-factory-v2-security-and-replay.md)).
- k3s stopped on the workstation node at 09:17Z, after six disk syncs of etcd took 1.28 to 2.13 seconds. The refresh wrote nothing to that node. The slow syncs came back with the storyboard run of 09:13Z (D-02) and ended with it at 09:36Z. The cause is open.
- No runner used a snapshot in 28 starts from 06:01Z to 07:10Z. The shadow checks gate nothing ([workflow:79](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/.github/workflows/pr-checks-bazel-fork-shadow.yml#L74-L79)).
- The shadow runners and their build cache used 30.0 of 76.1 core-hours in 24 hours to 07:16Z (`container_cpu_usage_seconds_total`).

**State.** [#10587](https://github.com/jomcgi-org/homelab/pull/10587) paused the job at 09:17Z, and [#10591](https://github.com/jomcgi-org/homelab/pull/10591) keeps the runners on the third server. After this move, the runners alone wrote 177 GiB to that server from 09:28Z to 10:20Z, 3.4 GiB a minute. Its root disk came to 12% free at 09:47Z.

[#10596](https://github.com/jomcgi-org/homelab/pull/10596) started the job again at 09:48Z, with a check of the free space. [#10615](https://github.com/jomcgi-org/homelab/pull/10615) halves the restores since 10:31Z. [#10620](https://github.com/jomcgi-org/homelab/pull/10620) permits one runner at a time since 10:40Z and keeps the old snapshot until a new one is ready. It starts the refresh only when no runner works and the disk stall is at most 30%. The agent disk needs 32 GiB free, and the root disk 25%. The runs of 10:00Z and 11:00Z did no work and ended as a success.

**Fix.** Read the free space again before the checkpoint, because the run of 07:40Z failed there. Give k3s its I/O priority on each server (HOME-1801). A run without work looks like a success, so [#10630](https://github.com/jomcgi-org/homelab/pull/10630) added an alert on the age of the newest snapshot at 11:13Z. The metric has data since 11:26Z, after [#10644](https://github.com/jomcgi-org/homelab/pull/10644) set version 0.5.10.

Rollback: set `tagRefresh.enabled` to `false`, and disable the shadow workflow, because the runners fill the disk without the refresh too. Check: for one day no log holds `no space left on device`, and k3s does not stop on the second or third server.

### D-02 The storyboard job writes the same objects every five minutes

**What happens.** The publisher names each object by the hash of its content. Each cycle uploads every object, also when the store has it ([publisher.py:157](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory-storyboard/publisher.py#L157-L158)). Garage syncs the metadata of each upload to disk on two nodes ([garage.toml:8](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/garage/resources/garage.toml#L6-L22)). The R2 mirror compares upload times, so it rewrites each copy too ([_mirror.tpl:66](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/shared/helm/factory-library/chart/templates/_mirror.tpl#L66-L67)).

**Evidence.**

- The manifests of 07:01Z and 07:06Z name the same 2,481 objects.
- `sum(increase(api_s3_request_counter{api_endpoint="PutObject"}[6h]))` gives 721,000 uploads a day.
- On one control-plane node, the kernel counter `io.stat` of the Garage pod rose by 1,671 MiB and 1,632 MiB in two cycles. Between them it rose by at most 17 MiB in 10 seconds. That is 464 GiB a day, 1.9 times the capacity of the drive.
- By Garage's table counters, a second node has the same load and the third 39% of it: about 1.1 TiB a day in total (inferred).
- One unchanged R2 object kept its ETag, and its upload time moved from 07:03Z to 07:09Z. At [list prices](https://developers.cloudflare.com/r2/pricing/), the requests cost about $120 a month (inferred). The basis is 21 million copies and about 90 million metadata reads a month.
- When the drives were slow on 23 December, the run of 08:23Z failed and the next one took 23 minutes. The public data got no update for 72 minutes.

**Fix.** [#10645](https://github.com/jomcgi-org/homelab/pull/10645) did the publisher part at 11:41Z. It writes only the objects that the last manifest or the listing lacks, so the mirror no longer rewrites the copy of an unchanged object. Four more active mirrors share this template. Add `--checksum` to its copy, which the [rclone S3 page](https://rclone.org/s3/) recommends between two S3 stores. Rollback: revert either change. Check: hourly uploads fall from 30,170 to under 1,000.

### D-03 Renovate rebases red auto-merge PRs every hour

**What happens.** [renovate.json:248](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/renovate.json#L247-L252) turns on auto-merge and sets no `rebaseWhen`. Renovate then rebases these PRs in each hourly run after `main` moved. The merge queue tests the merge result, so the rebase has no use. Each new head starts CI and at least one model review.

**Evidence.** On 23 December, the two auto-merge PRs got nine force pushes each from 02:14Z to 10:09Z. All nine Go heads held the same two files on nine parents. All 18 heads failed `pr-checks`. The rebased heads took 16 of the 86 review starts from 01:03Z to 06:12Z. Two such PRs cost 48 CI runs and about 77 review starts a day (inferred).

**Fix.** Add `"rebaseWhen": "conflicted"` (`renovate.json` needs Joe's approval). A PR that is red because of an old `main` then needs a manual rebase. Rollback: remove the key. Check: after a day, no branch with unchanged files got a force push.

### D-04 The embedding server reserves 12 GiB without a caller

**What happens.** The server runs one replica with 12 GiB and two CPUs reserved ([deployment.yaml:85](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/inference/chart/templates/deployment.yaml#L85-L90)). Its only planned client has no endpoint set ([values.yaml:194](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/grimoire/campaign/chart/values.yaml#L194-L198)).

**Evidence.** At 07:20Z this was 24% of memory requests and 16% of CPU requests. It was 7% of the memory of the cluster, and no pod waited for space since 22 December 10:00Z, so the severity is Low. In seven days the server used at most 0.80 GiB (`container_memory_working_set_bytes`) and 0.016 core-hours. Its log holds no request.

**Fix.** [#10610](https://github.com/jomcgi-org/homelab/pull/10610), merged at 11:13Z, cuts the reservation to 2 GiB. `replicas: 0` until HOME-2047 activates the client frees all of it. Rollback: set it to 1. Check: memory requests fall by 10 or 12 GiB.

### D-05 The chart bot restarts merge groups

**What happens.** After a build on `main`, a bot commits chart versions straight to `main` ([write-back-versions.sh:217](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/bazel/helm/write-back-versions.sh#L205-L217)). GitHub then deletes each open merge group, the test run of queued PRs, and builds it again. The bot pushes an empty commit when no chart changed ([write-back-versions.sh:187](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/bazel/helm/write-back-versions.sh#L187-L191)).

**Evidence.** From 16 December 06:00Z to 23 December 06:15Z, 34 of 230 groups restarted only because of a bot push (repository activity API). The median loss was 130 seconds, and the sum was 112 minutes. Eight of these pushes changed no chart. The test shortcut for bot commits refuses an empty commit and a nested project path ([buildbuddy.yaml:84-95](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/buildbuddy.yaml#L84-L95)). So 102 of 145 bot commits ran the full test set, 59 of them empty and 43 with a nested path. That is about 210 runner minutes a week (estimate).

**Fix.** Make no commit when no chart changed. Only the script itself reads that commit, to skip a repeated run ([write-back-versions.sh:121-128](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/bazel/helm/write-back-versions.sh#L121-L128)). Its test requires the commit, so change both. While a merge group is open, wait at most six minutes in total. Then read `main` again. The wait holds a CI runner and delays chart deployments. Accept nested project paths in the shortcut (`buildbuddy.yaml` needs Joe's approval). Rollback: restore the condition and set the wait to zero. Check: bot restarts fall from 34 a week to under 10.

## Known defect that the audit saw again

Factory v2 counts no tokens (HOME-2534). It also stored the cost of a turn 1,000 times too low until [#10580](https://github.com/jomcgi-org/homelab/pull/10580), merged at 10:21Z. In the seven days to 07:42Z the relay served 1,030 Claude calls and 240 Codex calls, and both token counters stayed at zero.

## What one unit of work costs

| Unit | Value | Basis |
| --- | --- | --- |
| Review | 3.3 calls, 100,000 to 230,000 input tokens (estimate) | 254 calls for 77 turns; 7 kept calls |
| Coder turn | 15 to 55 calls, 0.6 to 6.3 million input tokens (estimate) | 7 full turns on 23 December |
| First v2 factory PR | 19 minutes, 2 coder turns, about 12 million input tokens (estimate) | [#10560](https://github.com/jomcgi-org/homelab/pull/10560), opened at 07:49Z |
| Coder turns without a PR | 6 turns, about 10 million input tokens (estimate) | Before 07:00Z; two commits fixed the causes |
| Review turns without a verdict | about 19% | 62 of 326 turns, about 7 days |
| PR check | p50 177 s, p90 282 s from push | 28 heads, 22 to 23 December |
| Queue check | p50 170 s, p90 327 s, all green | 20 groups, 22 to 23 December |

## Controls that held

- **Prompt cache.** Codex read 96% of 12.2 million input tokens from the cache in 168 kept calls. The v1 share was 94% in 51,088 calls from 5 to 15 December.
- **Quota caps.** The caps refused no work. The Codex gauge (`factory_broker_quota_used_percent`) stayed at 0% for a week without coder work. On 23 December it was 1% after about 23 million input tokens (estimate). Claude had three concurrency refusals in 1,036 calls.
- **Review latency.** A review took p50 21 s and p90 32 s from the first step to the verdict (77 reviews). The slot wait was 0 s at p50, so scheduled passes did not delay reviews.
- **Idle pools.** Seven of 13 sandbox pools had no worker at 07:26Z.

## Method and limits

- Sources: Prometheus, pod logs, Honeycomb traces, the GitHub API and the pinned source, all read-only.
- Prometheus lacks samples from 19 to 22 December, so seven-day sums are too low.
- The broker keeps about 1% of its Claude calls and 70% of its Codex calls as traces. The token estimates scale the kept calls to the call counters. No source holds the Claude used percent, cache writes or reasoning tokens.
- No histogram exists for the latency of the edge, t3-ate, Bosun and itsaplan.
