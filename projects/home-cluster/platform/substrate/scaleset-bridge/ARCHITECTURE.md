# Warm Bazel RBE runner architecture

`bazel-scaleset` runs GitHub Actions shadow checks for this repository on
ephemeral gVisor-sandboxed runners backed by in-cluster NativeLink RBE
(HOME-2495, HOME-2496, HOME-2497). Each runner restores a warm Agent Substrate
memory and `DurableDir` snapshot with a live Bazel Skyframe JVM instead of cold
booting a pod.

```mermaid
flowchart LR
  GH["GitHub Actions scaleset"] -- "job demand" --> C["bazel-scaleset (ate-ci-runner)"]
  C -- "CreateActor, ResumeActor" --> API["ate API (ate-system)"]
  C -- "POST /dispatch (mTLS)" --> R["atenet-router"]
  API --> WP["WorkerPool/bazel-rbe (1 per labeled node)"]
  R -- "mTLS CONNECT" --> PR["PR runner actor (untrusted)"]
  PR -- "gRPC :50051 (read-only AC)" --> NL["nativelink-0 (CAS + AC + scheduler)"]
  TR["tag-refresh CronJob"] -- "PromQL pre-flight" --> PROM["prometheus-0 :9090"]
  TR -- "POST /warm + Suspend + CreateTag" --> MA["Maint actor (trusted)"]
  MA -- "gRPC :50052 (writable AC)" --> NL
  NL -- "gRPC :50061" --> W["nativelink-worker (4 replicas)"]
```

## Components and trust boundaries

| Component | Namespace | Source | Role | Untrusted input | Credentials held |
| --- | --- | --- | --- | --- | --- |
| `bazel-scaleset` | `ate-system` | `deploy/application.yaml`, `deploy/values.yaml` | Consumes `oci://ghcr.io/jomcgi-org/charts/ate-ci-runner`. Spawns one single-use PR runner per job from the newest ready `bazel-rbe-t-*` tag. | GitHub Actions scaleset job messages | GitHub App private key (`bazel-runners-github-app`), ate API token (`bazel-rbe` editor), router mTLS cert |
| `WorkerPool/bazel-rbe` | `substrate-bazel-rbe` | `../gvisor-fork/bazel-rbe-pool.yaml` | Hosts Bazel actors on dedicated worker nodes labeled `factory.jomcgi.dev/bazel-rbe=true` (128 GiB `/var/lib/ate`). Keeps 2 warm pods and bursts up to 6 (`HPA` `2..6`, `runners.max: 6`, max 3 per 11-CPU worker via `requests.cpu: "3"`). | PR code inside gVisor sandboxes | None on worker pods (`automountServiceAccountToken: false`); router routes traffic |
| `bazel-scaleset-ate-ci-runner-refresh` | `ate-system` | `deploy/values.yaml` (`seedRefresh`) | Reconciles `bazel-seed:main` into `bazel-rbe-gs-*` templates. Keeps the prior template until the new template has a completed tag (HOME-2537). | Registry image manifest digest | `ghcr-imagepull-secret`, `ate-client` API token |
| `bazel-scaleset-ate-ci-runner-tag-refresh` | `ate-system` | `deploy/values.yaml` (`tagRefresh`) | Tracks `main` on a rolling `bazel-rbe-t-*` tag chain. Runs `../gvisor-fork/bazel-seed-refresh/bazel-warm.sh` against writable NativeLink `:50052`, suspends asynchronously, verifies `/healthz`, and prunes old tags. | None (reads trusted `main` branch only) | `ate-client` API token, router mTLS cert |
| `nativelink-0` | `nativelink` | `../../nativelink/resources/` | Exposes read-only Action Cache on `:50051` for PR runners, writable Action Cache on `:50052` for trusted `tagRefresh` actors and workers, and worker scheduler API on `:50061`. | Remote execution and CAS/AC gRPC requests | None (`automountServiceAccountToken: false`) |
| `nativelink-worker` | `nativelink` | `../../nativelink/resources/worker.yaml` | Runs 4 digest-pinned `rbe-ubuntu22-04` workers spread evenly across agent nodes (`maxSkew: 1`, `maxSurge: 0`, `maxUnavailable: 1`). Uses an in-container Python PID 1 reaper. | Hermetic Bazel action inputs from `nativelink-0` | None (`automountServiceAccountToken: false`, hermetic egress to `nativelink-0` only) |

Untrusted PR runner actors never reach `:50052`. Per-actor `EgressPolicy` rules
restrict PR runners to `:50051` (read-only Action Cache) and public package
mirrors. Only trusted `tagRefresh` maintenance actors reach `:50052` to populate
the Action Cache.

## Disk, I/O, and staleness guards

Each Bazel `DurableDir` snapshot unpacks about 14 GiB onto `/var/lib/ate`. Two
concurrent restores on one node contend for host NVMe I/O and push the node root
filesystem toward kubelet eviction (HOME-2537).

- **Bounded burst per dedicated worker.** Dedicated Bazel worker nodes mount a
  128 GiB `/var/lib/ate` loopback (`ATE_IMAGE_GIB=128`), keeping host root disk
  below 70% even at full `/var/lib/ate`. `WorkerPool/bazel-rbe` requests 3 CPU
  per pod so each 11-CPU worker hosts at most 3 pods, while `HPA` (`2..6`) and
  `runners.max: 6` (`warmWorkers: 2`) burst on queue depth and drain back to 2.
- **Eager tag pruning.** `tagRefresh.keepTags: 1` deletes superseded tags from
  Substrate and S3 immediately after the new tag passes `/healthz` (skipping
  any tag still referenced by an active actor).
- **Single restore per PR.** `.github/workflows/pr-checks-bazel-fork-shadow.yml`
  checks the warm seed and executes tests inside one `homelab-bazel-fork` job,
  then reports the check status from a lightweight `ubuntu-24.04` job.
- **Fail-closed pre-flight checks.** Before `tagRefresh` creates a maintenance
  actor, it queries `prometheus.prometheus.svc:9090` and skips in under 1 second
  unless every node hosting `substrate-bazel-rbe` meets all three floors:
  - `/var/lib/ate` free space at least 32 GiB (`ate-free-bytes`).
  - Root filesystem free ratio at least 0.25 (`node-root-free-ratio`, below the
    78% `NodeDiskCritical` threshold, matching both LVM and raw NVMe root disks).
  - Root I/O headroom at least 0.70 (`node-io-headroom`, stalling 30% or less).
- **Non-starving maintenance scheduling.** When `tagRefresh` creates a
  maintenance actor, `bazel-scaleset` (`ate-ci-runner` `0.5.13`) yields one
  runner slot while the maintenance actor is active so `tagRefresh` is never
  starved behind a PR queue while remaining workers keep serving PRs.
- **Staleness alert.** `ate-ci-runner` exports
  `ate_ci_runner_warm_tag_timestamp_seconds`, and `RunnerWarmTagStale` alerts if
  the active warm tag is missing or older than 24 hours for 1 hour.

## Horizontal scaling

To add runner concurrency without adding disk or I/O pressure to an existing
node:

1. Grow `/var/lib/ate` on the dedicated agent node (`ATE_IMAGE_GIB=128 K3S_SERVICE=k3s-agent bash cap-ate.sh`) and label it `factory.jomcgi.dev/bazel-rbe=true`.
2. Increase `HPA/bazel-rbe` `maxReplicas` in `../gvisor-fork/bazel-rbe-pool.yaml`
   by up to 3 per added 11-CPU worker node.
3. Increase `runners.max` in `deploy/values.yaml` by the same amount.
4. Keep `runners.perWorker: 1` and `requests.cpu: "3"` so each actor has its own
   worker pod and each node caps at 3 pods.

## Direction

| Decision | State | Ticket |
| --- | --- | --- |
| Run in-cluster NativeLink RBE with separate read-only (`:50051`) and writable (`:50052`) Action Cache endpoints | Live | [HOME-2495](https://factory-plan.jomcgi.dev/factory/issue/HOME-2495) |
| Maintain incremental warm Bazel snapshots as Substrate `Tag` chains on an immutable base template | Live | [HOME-2496](https://factory-plan.jomcgi.dev/factory/issue/HOME-2496) |
| Run shadow PR checks on gVisor-forked warm Bazel runners with one snapshot restore per PR | Live | [HOME-2497](https://factory-plan.jomcgi.dev/factory/issue/HOME-2497) |
| Isolate `bazel-rbe` to dedicated labeled nodes at 1 actor per node, guard `tagRefresh` with Prometheus disk/I/O/idle checks, and keep old templates until a new tag completes | Live | [HOME-2537](https://factory-plan.jomcgi.dev/factory/issue/HOME-2537) |
