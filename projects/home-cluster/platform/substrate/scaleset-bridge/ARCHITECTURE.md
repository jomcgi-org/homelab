# Warm Bazel RBE runner architecture

`bazel-scaleset` runs GitHub Actions required `pr-checks` for this repository on
ephemeral gVisor-sandboxed runners backed by in-cluster NativeLink RBE
(HOME-2495, HOME-2496, HOME-2497). Each runner restores a warm Agent Substrate
memory and `DurableDir` snapshot with a live Bazel Skyframe JVM instead of cold
booting a pod.

```mermaid
flowchart LR
  GH["GitHub Actions scaleset"] -- "job demand" --> C["bazel-scaleset (ate-ci-runner)"]
  C -- "CreateActor, ResumeActor, retry DeleteActor" --> API["ate API (ate-system)"]
  C -- "POST /dispatch (mTLS)" --> R["atenet-router"]
  API --> WP["WorkerPool/bazel-rbe (4..7, 4 on 46 GiB / 3 on 30 GiB worker)"]
  R -- "mTLS CONNECT" --> PR["PR runner actor (untrusted)"]
  SH["Session host"] -- "kubectl port-forward" --> RC["bazel-scaleset-ate-ci-runner-remote-0 (127.0.0.1:8080)"]
  RC -- "CreateActor, SuspendActor" --> API
  RC -- "POST /exec (mTLS)" --> R
  FA["Factory v2 actor"] -- "mTLS CONNECT" --> EG["atenet-egress (injects the actor JWT)"]
  EG -- "HTTP :8080" --> FRC["factory-bazel-remote (ate-ci-runner)"]
  FRC -- "CreateActor, SuspendActor" --> API
  FRC -- "POST /exec (mTLS)" --> R
  AT["factory-ci-attester"] -- "HTTP :8080" --> ARC["attest-bazel-remote (ate-ci-runner)"]
  ARC -- "CreateActor, DeleteActor" --> API
  ARC -- "POST /exec (mTLS)" --> R
  PR -- "GET /v1/ci-attestations (actor JWT)" --> ART["factory-artifacts"]
  R -- "mTLS CONNECT" --> RS["Session actor (untrusted)"]
  RS -- "gRPC :50051 (read-only AC, MAIN_SCHEDULER)" --> NL
  PR -- "gRPC :50051 (read-only AC, MAIN_SCHEDULER)" --> NL["nativelink (verified CAS + AC)<br/>5.5 GiB RAM over local PVC"]
  TR["tag-refresh CronJob"] -- "PromQL pre-flight" --> PROM["prometheus-0 :9090"]
  TR -- "POST /warm + Suspend + CreateTag" --> MA["Maint actor (trusted)"]
  MA -- "gRPC :50051 (read-only AC, MAIN_SCHEDULER)" --> NL
  NL -- "actions (WorkerApi :50062)" --> W["nativelink-worker (2 to 6 replicas, up to 48 actions)<br/>14 GiB RAM emptyDir per pod on non-bazel-rbe nodes"]
  W -- "action results (writable AC :50052)" --> NL
```

## Components and trust boundaries

| Component | Namespace | Source | Role | Untrusted input | Credentials held |
| --- | --- | --- | --- | --- | --- |
| `bazel-scaleset` | `ate-system` | `deploy/application.yaml`, `deploy/values.yaml` | Consumes `oci://ghcr.io/jomcgi-org/charts/ate-ci-runner`. Spawns one single-use PR runner per job from the newest ready `bazel-rbe-t-*` tag. Every 15 seconds it retries the delete of each actor in `DELETING`, even after its own restart (HOME-2594). | GitHub Actions scaleset job messages | GitHub App private key (`bazel-runners-github-app`), ate API token (`bazel-rbe` editor), router mTLS cert |
| `WorkerPool/bazel-rbe` | `substrate-bazel-rbe` | `../gvisor-fork/bazel-rbe-pool.yaml` | Hosts Bazel actors on dedicated worker nodes labeled `factory.jomcgi.dev/bazel-rbe=true` (176 GiB `/var/lib/ate`). Keeps 4 warm pods and bursts up to 7 (`HPA` `4..7`, `runners.warmWorkers: 4`, `runners.min: 2`, `runners.max: 7`, `requests.memory: "7Gi"` and `requests.cpu: "2200m"` capping the 46 GiB worker at 4 pods and the 30 GiB worker at 3 pods by memory). | PR code inside gVisor sandboxes | None on worker pods (`automountServiceAccountToken: false`); router routes traffic |
| `bazel-scaleset-ate-ci-runner-refresh` | `ate-system` | `deploy/values.yaml` (`seedRefresh`) | Reconciles `bazel-seed:main` and `bazel-deps:main` into `bazel-rbe-gs-*` templates. Keeps the prior template until the new template has a completed tag (HOME-2537). | Registry image manifest digests | `ghcr-imagepull-secret`, `ate-client` API token |
| `bazel-deps:main` image | GHCR | [`bazel-deps-image.yml`](../../../../../.github/workflows/bazel-deps-image.yml), `../gvisor-fork/bazel-seed-refresh/vendor-deps.sh` | Holds about 9 GiB of large external repositories, mounted read-only at `/bazel-deps` via `seedRefresh.imageVolumes` so they stay out of `DurableDir` snapshots. | None (built from trusted `main` only) | GitHub Actions token (`packages: write`) |
| `bazel-scaleset-ate-ci-runner-tag-refresh` | `ate-system` | `deploy/values.yaml` (`tagRefresh`) | Tracks `main` on a rolling `bazel-rbe-t-*` tag chain. The immutable `bazel-seed` bootstrap shim syncs `/ws` to `TARGET_REVISION` and execs `../gvisor-fork/bazel-seed-refresh/bazel-warm.sh` from the repository against NativeLink `:50051`, suspends asynchronously, verifies `/healthz`, and prunes old tags. The first run after Sunday 03:00 UTC starts a new chain (`rebaseSchedule`). | None (reads trusted `main` branch only) | `ate-client` API token, router mTLS cert |
| `bazel-scaleset-ate-ci-runner-trigger` | `ate-system` | `deploy/values.yaml` (`trigger`) | Loopback-only (`127.0.0.1:8080`, zero ingress) on-demand trigger for `seedRefresh` and `tagRefresh` CronJobs via `kubectl port-forward` from `factory-node1-sessions`. Enforces single-flight and accepts zero user inputs. | None (fixed CronJob allowlist only) | `bazel-scaleset-ate-ci-runner-trigger` SA (`get` on the two CronJobs, `get`/`list`/`create` on `batch/jobs` in `ate-system`), egress to the Kubernetes API only |
| `bazel-scaleset-ate-ci-runner-remote` | `ate-system` | `deploy/remote-values.yaml` | Runs commands of `ate-ci-runner exec` in warm session actors (`sess-bazel-*`) forked from the newest ready `bazel-rbe-t-*` tag. Holds at most 3 workers, suspends a session after 3 minutes idle and deletes it after 30. Accepts requests without credentials, so it listens on `127.0.0.1:8080` only: `kubectl port-forward` from `factory-node1-sessions` is the one way in. | Commands, commits and changed files from the session host | ate API token (`bazel-rbe` editor), router mTLS cert, pod token (`get`, `list`, `patch` on pods in `substrate-bazel-rbe`); no GitHub credential |
| `factory-bazel-remote` | `ate-system` | `deploy/factory-remote-application.yaml`, `deploy/factory-remote-values.yaml` | The session server for factory turns, with its own actors (`factory-bazel-*`) and the same limits as `bazel-scaleset-ate-ci-runner-remote`. It verifies the actor JWT of each request, so each actor owns its sessions alone, with at most one active and one suspended. Its network policy admits only `atenet-egress` to `:8080`. | Commands, commits and changed files from factory actors | The same as `bazel-scaleset-ate-ci-runner-remote` |
| `attest-bazel-remote` | `ate-system` | `deploy/attest-remote-application.yaml`, `deploy/attest-remote-values.yaml` | The session server for attested `pr-checks` runs, with its own actors (`attest-bazel-*`). Runs one session at a time, and keeps none suspended. It accepts requests without credentials, and its network policy admits only `factory-ci-attester` to `:8080`. | Commits from the attester, and the fixed `pr-checks` command | The same as `bazel-scaleset-ate-ci-runner-remote` |
| `nativelink` | `nativelink` | `../../nativelink/resources/` | Stays on `factory.jomcgi.dev/bazel-rbe=true` with its `local-path` PVC (`nativelink-cache-v2`). Caches 5 GiB of CAS objects under 4 MiB and 512 MiB of build AC entries in RAM above 17.25 GiB of PVC caches. Serves SHA-256 hash-verified CAS (`verify_size`, `verify_hash`), read-only AC + `MAIN_SCHEDULER` on `:50051`, writable AC on `:50052`, and the WorkerApi on `:50062`. | Remote execution and CAS/AC gRPC requests | None (`automountServiceAccountToken: false`) |
| `nativelink-worker` | `nativelink` | `../../nativelink/resources/worker.yaml` | Runs 2 to 6 replicas on non-bazel-rbe agent nodes for up to 48 concurrent actions (`max_inflight_tasks: 8`). Each uses a 14 GiB memory-backed work `emptyDir` (4 GiB worker CAS). Runs the actions of every client (PR, `merge_group`, `tagRefresh`, sessions) and uploads the result of each successful action to `AC_MAIN_STORE`. | Bazel actions and inputs from `nativelink`, PR code included | None (`automountServiceAccountToken: false`, egress `:50051` + `:50052` + `:50062` only) |
| `nativelink-session-forward` | `nativelink` | `../../nativelink/resources/session-forward.yaml` | Loopback-only (`127.0.0.1:50051`, zero ingress) TCP relay to `nativelink:50051` for `ci test` on the session host, via `kubectl port-forward` from `factory-node1-sessions`. | Bazel requests from operator sessions | None (`automountServiceAccountToken: false`, egress `:50051` + DNS only) |

All clients share one Action Cache, so a result from a local `ci test`, a PR
check, a `merge_group` run or `tagRefresh` serves the others. Clients use
`:50051`, which rejects `UpdateActionResult`. Per-actor `EgressPolicy` and the
Cilium policy of `atenet-egress` keep every sandbox actor on that port. The
Cilium policy of `nativelink` admits only `nativelink-worker` pods to `:50052`
and `:50062`. `CAS_MAIN_STORE` verifies size and SHA-256 digest on every upload.
`pr-checks.yml` runs no job for a pull request from a fork. BuildBuddy builds
the production images from `main` and does not read this cache.

## Remote sessions

Run a command with the commits and changed files of a local worktree:

```bash
kubectl -n ate-system port-forward pod/bazel-scaleset-ate-ci-runner-remote-0 8080:8080
ATE_REMOTE_SERVER=http://127.0.0.1:8080 ate-ci-runner exec -- <command>
```

The session server is a second pod of the `bazel-scaleset` release. It,
`factory-bazel-remote` and `attest-bazel-remote` share the service account of that release, and so its
`bazel-rbe` editor role and router SPIFFE ID. `remote.actorPrefix` and
`substrate.actorPrefix` must stay unique in the
atespace, because each controller deletes the actors with its prefix that it
does not know. A session never becomes a snapshot. `exec` needs a
warm tag from a `bazel-seed` image whose agent has `POST /exec`
(`ate-ci-runner` 0.8.0 or later).

### Sessions of factory actors

The runner opens `factory-bazel-remote` in the egress policy of an actor when
`v2.remoteExec` lists its atespace (`projects/factory/deploy/values.yaml`). The
gateway adds an actor JWT for the audience `factory-bazel-remote`, and the server
reads two claims:

| Claim | Use |
| --- | --- |
| `sub` (`actor/<atespace>/<actorName>`) | Owner of the session. Another actor cannot use it. |
| `/actor.ate.dev/atespace` | Permission. A `worker-for-actor.ate.dev` token has no such claim, so the server refuses it. |

| Atespace | Permission |
| --- | --- |
| `factory-r-homelab`, `factory-r-homelab-review`, `factory-r-homelab-orchestrator` | Create, use, list and delete its own sessions |
| `factory-r-homelab-factory-orchestrator` | Also list all sessions, and delete a stuck one with `?owner=`. `POST /exec` stays with the owner. |
| All others, `factory-intsec` and `factory-r-homelab-evaluator` included | None |

### CI records

`pr-checks` of a PR head looks for a [`candidate_ci_v1`](../../../../factory/v2-architecture.md#candidate_ci_v1)
record at `FACTORY_ARTIFACTS_URL`. The egress of the `bazel-scaleset` release
adds the actor JWT, and `factory-artifacts` gives atespace `bazel-rbe` this read
only. The sessions of the session host and `tagRefresh` have the same egress.
Without a record, or when the lookup fails, the job runs each check.

## Read-only external repositories

Most of `/bazel-out` is external repositories that rarely change. When an actor
has the `bazel-deps` image at `/bazel-deps`, `bazel-warm.sh`, `pr-checks.yml` and
`ate-remote-test.sh` pass `--vendor_dir`, and each node stores those files once:

```mermaid
flowchart LR
  E["output_base/external/&lt;repo&gt;"] --> V["/bazel-out/.vendor/&lt;repo&gt;<br/>links in the DurableDir"]
  V --> D["/bazel-deps/&lt;repo&gt;<br/>read-only image"]
  D -- "link inside a repository" --> X["/bazel-deps/bazel-external"]
  X --> W["/bazel-out/.vendor/bazel-external<br/>Bazel writes this link"]
  W --> E
```

Without the mount the three scripts pass no flag. Bazel fetches a repository
into the `DurableDir` when it is not in the image or its marker does not match.
Each build, test, query and `mod` command of one server must pass the same
`--vendor_dir`, or Bazel discards the warm graph. The Go module cache stays out of the image, because
each `go_repository` fetch writes to it.

A new image digest rolls the golden template and causes a cold rebase, so the
workflow pushes only when the marker of a repository changes.

## Disk, I/O, and staleness guards

Each Bazel `DurableDir` snapshot unpacks about 6 GiB onto `/var/lib/ate` (after
moving ~8.8 GiB of external repositories into the read-only `bazel-deps` image).
Multiple concurrent restores on one node can still contend for host NVMe I/O and
push the node root filesystem toward kubelet eviction (HOME-2537).

- **Bounded burst per dedicated worker.** Dedicated Bazel worker nodes mount a
  176 GiB `/var/lib/ate` loopback (`ATE_IMAGE_GIB=176`), trimmed online with
  `loop,discard` so unused blocks stay free on the host root disk.
  `WorkerPool/bazel-rbe` requests `7Gi` memory and `2200m` CPU per pod so a
  46 GiB 11-CPU dedicated worker caps at 4 pods (`4 * 2200m = 8800m` plus base
  pods fits; `5 * 2200m` exceeds allocatable CPU) and a 30 GiB worker stays
  capped at 3 pods by memory (`4 * 7Gi` plus base exceeds allocatable RAM).
  NativeLink workers require agent nodes without the `bazel-rbe` label. The
  `bazel-rbe` HPA scales from 4 to 7 pods on queue depth.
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
  `tagRefresh.rebaseSchedule` starts a new chain on Sunday at 03:00 UTC, with the
  gates of an ordinary refresh. `maxChainDepth: 500` and `maxBaseAge: 192h` are
  the safety nets.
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
  at most 5 active actors (leaving at least 2 of 7 slots free). Sessions use the
  same 7 workers: each active session lowers the cap of `bazel-scaleset` by one.
  The three session servers can hold all 7 workers: `bazel-scaleset` 3,
  `factory-bazel-remote` 3 and `attest-bazel-remote` 1.
  A tag older than 15 minutes or whose snapshot sandbox runtime has drifted from active workers bypasses this busy
  gate. Busy worker pods are protected with per-atespace TTL lease annotations
  merged into `pod-deletion-cost`. The refresh trigger stays a separate
  loopback pod (`trigger.standalone`) so the main scaleset controller holds no `batch/jobs: create`
  permission in `ate-system`.
- **Non-starving maintenance scheduling.** When `tagRefresh` creates a
  maintenance or verify actor, `bazel-scaleset` lowers its effective runner cap
  and actively evicts an idle standby runner
  when over cap so `tagRefresh` is never starved behind idle standbys while
  remaining workers keep serving PRs.
- **Unfinished deletes.** A failed start can leave its worker reserved after
  the controller stops waiting for a delete. Each sweep of the controller uses
  the actor list in Substrate, so it needs no local record of the start.
  [RunnerDeletionStuck](../../prometheus/resources/rules/runner-deletion.md)
  fires when one delete takes more than ten minutes.
- **Staleness alert.** `ate-ci-runner` exports
  `ate_ci_runner_warm_tag_timestamp_seconds`, and `RunnerWarmTagStale` alerts if
  the active warm tag is missing or older than 24 hours for 1 hour.

## Horizontal scaling

The [NativeLink HPA](https://factory-plan.jomcgi.dev/factory/issue/HOME-2700#comment-38353)
targets 150% of each worker's 1 CPU request, so one single-threaded action does
not add a pod. Workers request 6 GiB of memory with an 18 GiB limit. At 6
replicas, each of the two eligible agent nodes runs 3 workers. A worker has five
minutes to finish its active actions on shutdown.

NativeLink keeps a second, uncounted copy of executable inputs in
`content.exec`, so a worker CAS can use twice its `max_bytes`. Size the work
`emptyDir` and the memory limit from that doubled figure.

To add runner concurrency without adding disk or I/O pressure to an existing
node:

1. Grow `/var/lib/ate` on the dedicated agent node (`ATE_IMAGE_GIB=176 K3S_SERVICE=k3s-agent bash cap-ate.sh`) and label it `factory.jomcgi.dev/bazel-rbe=true`.
2. Increase `HPA/bazel-rbe` `maxReplicas` in `../gvisor-fork/bazel-rbe-pool.yaml`
   by `min(floor((allocatable_ram - 6 GiB) / 7 GiB), 4)` per added worker node.
3. Increase `runners.max` in `deploy/values.yaml` by the same amount.
4. Keep `runners.perWorker: 1`, `requests.cpu: "2200m"`, and `requests.memory: "7Gi"` so each actor has
   its own worker pod and each node stays within CPU, RAM, and NVMe I/O bounds.

## Direction

| Decision | State | Ticket |
| --- | --- | --- |
| Run in-cluster NativeLink RBE with one worker pool and one Action Cache for all same-repo CI and sessions: clients read it on `:50051`, workers write it on `:50052` | Live | [HOME-2495](https://factory-plan.jomcgi.dev/factory/issue/HOME-2495) |
| Maintain incremental warm Bazel snapshots as Substrate `Tag` chains on an immutable base template | Live | [HOME-2496](https://factory-plan.jomcgi.dev/factory/issue/HOME-2496) |
| Run shadow PR checks on gVisor-forked warm Bazel runners with one snapshot restore per PR | Live | [HOME-2497](https://factory-plan.jomcgi.dev/factory/issue/HOME-2497) |
| Isolate `bazel-rbe` to dedicated labeled nodes at 1 actor per node, guard `tagRefresh` with Prometheus disk/I/O/queue checks, and keep old templates until a new tag completes | Live | [HOME-2537](https://factory-plan.jomcgi.dev/factory/issue/HOME-2537) |
