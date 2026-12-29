# Warm Bazel RBE runner architecture

`bazel-scaleset` runs GitHub Actions required `pr-checks` for this repository on
ephemeral gVisor-sandboxed runners backed by in-cluster NativeLink RBE
(HOME-2495, HOME-2496, HOME-2497). Each runner restores a warm Agent Substrate
memory and `DurableDir` snapshot with a live Bazel Skyframe JVM instead of cold
booting a pod.

```mermaid
flowchart LR
  GH["GitHub Actions scaleset"] -- "job demand" --> C["bazel-scaleset (ate-ci-runner)"]
  C -- "CreateActor, ResumeActor" --> API["ate API (ate-system)"]
  C -- "POST /dispatch (mTLS)" --> R["atenet-router"]
  API --> WP["WorkerPool/bazel-rbe (4..6, max 3 per dedicated worker)"]
  R -- "mTLS CONNECT" --> PR["PR runner actor (untrusted)"]
  SH["Session host"] -- "kubectl port-forward" --> RF["bazel-remote-session-forward-0 (127.0.0.1:8080)"]
  RF -- "HTTP :8080" --> RC["bazel-remote (ate-ci-runner)"]
  RC -- "CreateActor, SuspendActor" --> API
  RC -- "POST /exec (mTLS)" --> R
  R -- "mTLS CONNECT" --> RS["Session actor (untrusted)"]
  RS -- "gRPC :50051 (read-only AC, PR_SCHEDULER)" --> NL
  PR -- "gRPC :50051 (read-only AC, PR_SCHEDULER)" --> NL["nativelink (verified CAS + AC)<br/>5.5 GiB RAM over local PVC"]
  TR["tag-refresh CronJob"] -- "PromQL pre-flight" --> PROM["prometheus-0 :9090"]
  TR -- "POST /warm + Suspend + CreateTag" --> MA["Maint actor (trusted)"]
  MA -- "gRPC :50052 (writable AC, TRUSTED_SCHEDULER)" --> NL
  NL -- "gRPC :50062 (PR)" --> WPR["nativelink-worker (2 to 4 PR replicas, up to 32 actions)<br/>14 GiB RAM emptyDir per pod on non-bazel-rbe nodes"]
  NL -- "gRPC :50061 (trusted)" --> WTR["nativelink-worker-trusted (1 to 2 trusted replicas, up to 16 actions)<br/>12 GiB RAM emptyDir per pod on non-bazel-rbe nodes"]
```

## Components and trust boundaries

| Component | Namespace | Source | Role | Untrusted input | Credentials held |
| --- | --- | --- | --- | --- | --- |
| `bazel-scaleset` | `ate-system` | `deploy/application.yaml`, `deploy/values.yaml` | Consumes `oci://ghcr.io/jomcgi-org/charts/ate-ci-runner`. Spawns one single-use PR runner per job from the newest ready `bazel-rbe-t-*` tag. | GitHub Actions scaleset job messages | GitHub App private key (`bazel-runners-github-app`), ate API token (`bazel-rbe` editor), router mTLS cert |
| `WorkerPool/bazel-rbe` | `substrate-bazel-rbe` | `../gvisor-fork/bazel-rbe-pool.yaml` | Hosts Bazel actors on dedicated worker nodes labeled `factory.jomcgi.dev/bazel-rbe=true` (176 GiB `/var/lib/ate`). Keeps 4 warm pods and bursts up to 6 (`HPA` `4..6`, `runners.warmWorkers: 4`, `runners.max: 6`, `requests.memory: "7Gi"` and `requests.cpu: "2600m"` strictly capping each 11-CPU dedicated worker at 3 pods to avoid NVMe write saturation). | PR code inside gVisor sandboxes | None on worker pods (`automountServiceAccountToken: false`); router routes traffic |
| `bazel-scaleset-ate-ci-runner-refresh` | `ate-system` | `deploy/values.yaml` (`seedRefresh`) | Reconciles `bazel-seed:main` into `bazel-rbe-gs-*` templates. Keeps the prior template until the new template has a completed tag (HOME-2537). | Registry image manifest digest | `ghcr-imagepull-secret`, `ate-client` API token |
| `bazel-scaleset-ate-ci-runner-tag-refresh` | `ate-system` | `deploy/values.yaml` (`tagRefresh`) | Tracks `main` on a rolling `bazel-rbe-t-*` tag chain. The immutable `bazel-seed` bootstrap shim syncs `/ws` to `TARGET_REVISION` and execs `../gvisor-fork/bazel-seed-refresh/bazel-warm.sh` from the repository against writable NativeLink `:50052`, suspends asynchronously, verifies `/healthz`, and prunes old tags. | None (reads trusted `main` branch only) | `ate-client` API token, router mTLS cert |
| `bazel-refresh-trigger` | `ate-system` | `deploy/trigger/` | Loopback-only (`127.0.0.1:8080`, zero ingress) on-demand trigger for `seedRefresh` and `tagRefresh` CronJobs via `kubectl port-forward` from `factory-node1-sessions`. Enforces single-flight and accepts zero user inputs. | None (fixed CronJob allowlist only) | `bazel-refresh-trigger` SA (`get` on the two CronJobs, `list`/`create` on `batch/jobs` in `ate-system`) |
| `bazel-weekly-rebase` | `ate-system` | `deploy/trigger/` | CronJob, Sundays 03:00 UTC. Creates one Job from the `tagRefresh` template with `--force-rebase` added. It waits for a running refresh, and the Job takes the name of a `tagRefresh` slot, so `concurrencyPolicy: Forbid` starts no other refresh while the rebase runs. | None (zero ingress, fixed arguments) | `bazel-refresh-trigger` SA, egress to the Kubernetes API only |
| `bazel-remote` | `ate-system` | `deploy/remote-application.yaml`, `deploy/remote-values.yaml` | Runs commands of `ate-ci-runner exec` in warm session actors (`dev-bazel-*`) forked from the newest ready `bazel-rbe-t-*` tag. Holds at most 2 workers, suspends a session after 3 minutes idle and deletes it after 30. Accepts requests without credentials, so its network policy admits only `bazel-remote-session-forward` to `:8080`. | Commands, commits and changed files from the session host | ate API token (`bazel-rbe` editor), router mTLS cert, pod token (`get`, `list`, `patch` on pods in `substrate-bazel-rbe`); no GitHub credential |
| `bazel-remote-session-forward` | `ate-system` | `deploy/remote-forward/` | Loopback-only (`127.0.0.1:8080`, zero ingress) TCP relay to `bazel-remote-ate-ci-runner:8080`, via `kubectl port-forward` from `factory-node1-sessions`. | HTTP requests from operator sessions | None (`automountServiceAccountToken: false`, egress `bazel-remote` `:8080` + DNS only) |
| `nativelink` | `nativelink` | `../../nativelink/resources/` | Stays on `factory.jomcgi.dev/bazel-rbe=true` with its `local-path` PVC (`nativelink-cache-v2`). Caches 5 GiB of CAS objects under 4 MiB and 512 MiB of build AC entries in RAM above 17.25 GiB of PVC caches. Serves SHA-256 hash-verified CAS (`verify_size`, `verify_hash`), read-only AC + `PR_SCHEDULER` on `:50051`, writable AC + `TRUSTED_SCHEDULER` on `:50052`, trusted WorkerApi on `:50061`, and PR WorkerApi on `:50062`. | Remote execution and CAS/AC gRPC requests | None (`automountServiceAccountToken: false`) |
| `nativelink-worker` | `nativelink` | `../../nativelink/resources/worker.yaml` | Runs 2 to 4 PR replicas on non-bazel-rbe agent nodes for up to 32 concurrent actions (`max_inflight_tasks: 8`). Each uses a 14 GiB memory-backed work `emptyDir` (4 GiB worker CAS). PR workers use `PR_SCHEDULER` only and never upload AC results. | Hermetic PR Bazel action inputs from `nativelink` | None (`automountServiceAccountToken: false`, egress `:50051` + `:50062` only) |
| `nativelink-worker-trusted` | `nativelink` | `../../nativelink/resources/worker-trusted.yaml` | Runs 1 to 2 trusted replicas on non-bazel-rbe agent nodes for up to 16 concurrent `tagRefresh` actions (`max_inflight_tasks: 8`). Each uses a 12 GiB memory-backed work `emptyDir` (3 GiB worker CAS). Only these workers use `TRUSTED_SCHEDULER` and write build AC results. | Trusted `main` Bazel action inputs only | None (`automountServiceAccountToken: false`, egress `:50052` + `:50061` only) |
| `nativelink-session-forward` | `nativelink` | `../../nativelink/resources/session-forward.yaml` | Loopback-only (`127.0.0.1:50051`, zero ingress) TCP relay to `nativelink:50051` for `ci test` on the session host, via `kubectl port-forward` from `factory-node1-sessions`. | Bazel requests from operator sessions | None (`automountServiceAccountToken: false`, egress `:50051` + DNS only) |

Untrusted PR runner actors, session actors and `nativelink-worker` pods never
reach `:50052` or `:50061`. Per-actor `EgressPolicy` restricts PR runners and
sessions to `:50051` (read-only AC, `PR_SCHEDULER`), Cilium restricts
`nativelink-worker` to `:50051` + `:50062` (omitting ActionResult upload), and
`CAS_MAIN_STORE` verifies size and SHA-256 digest on every upload. Only trusted `tagRefresh` actors reach `:50052` and
execute on `nativelink-worker-trusted` to populate `AC_MAIN_STORE`.

## Remote sessions

Run a command with the commits and changed files of a local worktree:

```bash
kubectl -n ate-system port-forward pod/bazel-remote-session-forward-0 8080:8080
ATE_REMOTE_SERVER=http://127.0.0.1:8080 ate-ci-runner exec -- <command>
```

`bazel-remote` shares the service account of `bazel-scaleset`, and so its
`bazel-rbe` editor role and router SPIFFE ID. `substrate.actorPrefix` must stay
unique in the atespace, because each controller deletes the actors with its
prefix that it does not know. A session never becomes a snapshot. `exec` needs a
warm tag from a `bazel-seed` image whose agent has `POST /exec`
(`ate-ci-runner` 0.8.0 or later).

## Disk, I/O, and staleness guards

Each Bazel `DurableDir` snapshot unpacks about 14 GiB onto `/var/lib/ate`. Two
concurrent restores on one node contend for host NVMe I/O and push the node root
filesystem toward kubelet eviction (HOME-2537).

- **Bounded burst per dedicated worker.** Dedicated Bazel worker nodes mount a
  176 GiB `/var/lib/ate` loopback (`ATE_IMAGE_GIB=176`), trimmed online with
  `loop,discard` so unused blocks stay free on the host root disk.
  `WorkerPool/bazel-rbe` requests `7Gi` memory and `2600m` CPU per pod so each
  11-CPU dedicated worker strictly caps at 3 pods (`3 * 2600m = 7800m` plus
  base pods fits; `4 * 2600m = 10400m` exceeds allocatable CPU), preventing a
  45 GiB worker from taking 4 concurrent 10 GiB sandboxes on one NVMe drive.
  NativeLink workers require agent nodes without the `bazel-rbe` label. The
  `bazel-rbe` HPA scales from 4 to 6 pods on queue depth.
- **Eager tag pruning.** `tagRefresh.keepTags: 1` deletes superseded tags from
  Substrate and S3 immediately after the new tag passes `/healthz` (skipping
  any tag still referenced by an active actor).
- **Prune in place, rebase weekly.** A cold generation-1 rebase takes 15 to 35
  minutes and empties `external/`, so it does not run at a chain depth reached
  in a working day. Each refresh deletes the `external/` repos that
  `bazel mod show_repo --all_repos` no longer lists, removes test logs, runs
  `git gc --auto`, and restarts a Bazel server above 3.5 GiB of RSS. The repo
  prune deletes nothing when that list fails or looks wrong, because a warm
  server does not notice a deleted repo that it still needs.
  `bazel-weekly-rebase` starts a new chain, and `maxChainDepth: 500` is the
  safety net.
- **Single restore per PR.** `.github/workflows/pr-checks.yml` verifies the
  warm seed (failing closed on a cold runner) and executes all PR and
  `merge_group` tests and parity gates inside one `homelab-bazel-fork` job.
- **Fail-closed pre-flight checks.** Before `tagRefresh` creates a maintenance
  actor, it queries `prometheus.prometheus.svc:9090` and skips in under 1 second
  unless every node hosting `substrate-bazel-rbe` meets all three floors:
  - `/var/lib/ate` free space at least 32 GiB (`ate-free-bytes`).
  - Root filesystem free ratio at least 0.25 (`node-root-free-ratio`, below the
    78% `NodeDiskCritical` threshold, matching both LVM and raw NVMe root disks).
  - Sustained 5m root I/O headroom at least 0.15 (`node-io-headroom`, stalling
    85% or less on dedicated non-etcd CI workers).
- **Runner capacity.** Native `tagRefresh.coldQueue` sums the active runner and
  session actors of the `bazel-rbe` atespace (`countAllActors: true`) with
  releases of other atespaces on the pool via Prometheus, and allows a refresh
  at most 4 active actors (leaving at least 2 of 6 slots free). Sessions use the
  same 6 workers: each active session lowers the cap of `bazel-scaleset` by one.
  A tag older than 15 minutes or whose snapshot sandbox runtime has drifted from active workers bypasses this busy
  gate. Busy worker pods are protected with per-atespace TTL lease annotations
  merged into `pod-deletion-cost`. `bazel-refresh-trigger` stays a separate
  loopback pod so the main scaleset controller holds no `batch/jobs: create`
  permission in `ate-system`.
- **Non-starving maintenance scheduling.** When `tagRefresh` creates a
  maintenance or verify actor, `bazel-scaleset` lowers its effective runner cap
  and actively evicts an idle standby runner
  when over cap so `tagRefresh` is never starved behind idle standbys while
  remaining workers keep serving PRs.
- **Staleness alert.** `ate-ci-runner` exports
  `ate_ci_runner_warm_tag_timestamp_seconds`, and `RunnerWarmTagStale` alerts if
  the active warm tag is missing or older than 24 hours for 1 hour.

## Horizontal scaling

The [NativeLink HPAs](https://factory-plan.jomcgi.dev/factory/issue/HOME-2700#comment-38353)
target 150% of each worker's 1 CPU request, so one single-threaded action does
not add a pod. PR workers request 6 GiB of memory with an 18 GiB limit, and
trusted workers request 5 GiB with a 16 GiB limit. Both pools allow five
minutes for active actions to finish on shutdown.

NativeLink keeps a second, uncounted copy of executable inputs in
`content.exec`, so a worker CAS can use twice its `max_bytes`. Size the work
`emptyDir` and the memory limit from that doubled figure.

To add runner concurrency without adding disk or I/O pressure to an existing
node:

1. Grow `/var/lib/ate` on the dedicated agent node (`ATE_IMAGE_GIB=176 K3S_SERVICE=k3s-agent bash cap-ate.sh`) and label it `factory.jomcgi.dev/bazel-rbe=true`.
2. Increase `HPA/bazel-rbe` `maxReplicas` in `../gvisor-fork/bazel-rbe-pool.yaml`
   by `min(floor((allocatable_ram - 6 GiB) / 7 GiB), 3)` per added worker node.
3. Increase `runners.max` in `deploy/values.yaml` by the same amount.
4. Keep `runners.perWorker: 1`, `requests.cpu: "2600m"`, and `requests.memory: "7Gi"` so each actor has
   its own worker pod and each node stays within CPU, RAM, and NVMe I/O bounds.

## Direction

| Decision | State | Ticket |
| --- | --- | --- |
| Run in-cluster NativeLink RBE with separate read-only (`:50051`) and writable (`:50052`) Action Cache endpoints | Live | [HOME-2495](https://factory-plan.jomcgi.dev/factory/issue/HOME-2495) |
| Maintain incremental warm Bazel snapshots as Substrate `Tag` chains on an immutable base template | Live | [HOME-2496](https://factory-plan.jomcgi.dev/factory/issue/HOME-2496) |
| Run shadow PR checks on gVisor-forked warm Bazel runners with one snapshot restore per PR | Live | [HOME-2497](https://factory-plan.jomcgi.dev/factory/issue/HOME-2497) |
| Isolate `bazel-rbe` to dedicated labeled nodes at 1 actor per node, guard `tagRefresh` with Prometheus disk/I/O/queue checks, and keep old templates until a new tag completes | Live | [HOME-2537](https://factory-plan.jomcgi.dev/factory/issue/HOME-2537) |
