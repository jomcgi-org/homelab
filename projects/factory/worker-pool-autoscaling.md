# Worker pool autoscaling

A Systrap agent pool has no worker while no turn needs one. Only
`reviewer-v2-systrap` always keeps one. A
HorizontalPodAutoscaler (HPA) adds a worker when a turn waits, and removes it
when the pool is idle. A KVM pool has a fixed number of workers and no HPA
([pool
classes](v2-architecture.md#worker-pool-split-kvm-forks-vs-scale-to-zero-systrap)).
`code-runner` has two workers and `coder-v2` has three. These
workers must run to keep their warm seeds. The test pools `gvisor-fork` and
`microvm-spike` also have one worker, without a seed.

```mermaid
flowchart LR
  art["factory-artifacts: waiting grants"] -->|demand pending| prom["Prometheus"]
  run["runner workers: live actors"] -->|demand actors, spare| prom
  prom -->|query| adapter["prometheus-adapter"]
  adapter -->|workers wanted| hpa["HPA"]
  hpa -->|replicas| pool["WorkerPool"]
```

Kubernetes 1.37 lets an HPA with `minReplicas: 0` scale a pool to and from zero
(`HPAScaleToZero`, beta and on by default,
[post](https://kubernetes.io/blog/2026/09/02/kubernetes-v1-37-hpa-scale-to-zero-beta/)).

## Demand

The HPA sets the number of workers to `factory_worker_pool_workers_wanted`. The
[adapter rule](../home-cluster/platform/prometheus-adapter/values.yaml)
computes it for each pool: `actors + pending`, and also `spare` while that sum
is above zero. [Demand metrics](v2-architecture.md#demand-metrics) names the
exporters.

| Series | Counts |
| --- | --- |
| `pending` | Grants that wait for the first progress report of their turn. The grant exists before its actor, so a turn also raises the demand of a pool with no worker |
| `actors` | Actors that hold a worker: `RUNNING`, `RESUMING`, `SUSPENDING` and `REVERTING` |
| `spare` | Extra workers for a pool with demand. It is 0 for each pool now |

- **A lost series.** The rule has a result only when all three series exist
  for the pool. Without a result, the HPA keeps the number of workers
  (`ScalingActive=False`). A sum of the other series would remove workers
  below live actors.
- **A turn that starts counts twice.** It is in `actors` and in `pending`
  until its first progress report. A pool with a maximum above 1 can
  therefore start one worker that it does not need. On 2026-12-23,
  `planner-v2` had two workers for one actor.
- **Tolerance.** An HPA ignores a difference of 10% by default. These HPAs
  set `tolerance: 0`, so each worker counts.

## Start and stop of a worker

- **Start.** The runner writes the grant, creates the actor and calls
  `ResumeActor` again and again for 90 seconds. A turn without a worker after
  that time ends with an error. On 2026-12-23, a worker of `planner-v2` was
  usually ready less than 30 seconds after the grant, but three turns needed 69
  to 82 seconds. One turn of `arbiter-v2` failed, because the disk for the seed
  images of its node was full.
- **Stop.** The HPA follows the highest demand of the last 10 minutes, and of
  the last 15 minutes for `explorer`, `unsafe` and `bazel-rbe`. It then removes
  one worker each 5 minutes, or each 2 minutes for `bazel-rbe`. The demand
  counts each live actor, so the pool never gets smaller than its number of
  actors.
- **Which worker stops.** The ReplicaSet selects it, and no program sets
  `pod-deletion-cost` in the agent pools. With one busy and one idle worker, it
  can remove the busy one, and the turn ends with `ActorNotFound` or
  `ActorCrashed` ([lost actors](ARCHITECTURE.md#lost-actors)). The extra worker
  of a starting turn makes this case possible.

## Pools

| Pools | Manifests | Application |
| --- | --- | --- |
| `planner-v2`, `fable-v2`, `arbiter-v2`, `memory-audit-v2`, `storyboard-agent-v2`, `intsec-v2`, `pilot-systrap` | [`gvisor-fork/`](../home-cluster/platform/substrate/gvisor-fork/) | `substrate` |
| `evaluator-v2` | [`gvisor-fork/`](../home-cluster/platform/substrate/gvisor-fork/evaluator-v2-pool.yaml) | `substrate`. At most 1 worker, so that one benchmark runs at a time. The WorkerPool CRD has no `podAntiAffinity`, so other workers can share its node |
| `replay-evaluator-v2` | [`gvisor-fork/`](../home-cluster/platform/substrate/gvisor-fork/replay-evaluator-v2-pool.yaml) | `substrate`. It scales from 0 to 1 worker for broker-mediated reviewer replay |
| `reviewer-v2-systrap` | [`gvisor-fork/`](../home-cluster/platform/substrate/gvisor-fork/reviewer-v2-systrap-pool.yaml) | `substrate`. It keeps 1 to 4 workers. A reviewer that waits for the next head holds its worker for up to 2 minutes |
| `bosun`, `bosun-operator`, `homelab`, `explorer`, `unsafe` | [Bosun chart](../bosun/chart/templates/pools.yaml) | `bosun` |
| `t3-operator` | [t3-ate chart](../home-cluster/platform/t3-ate/chart/templates/operator-pool.yaml) | `t3-ate` |
| `live-apps`, `bosun-apps` | [live-app chart](../live-app/chart/templates/pool.yaml) | `live-app` and `bosun-apps`. Each scales from 0 to 2 workers. `ate-bridge` exports the `pending` demand on wake or launch and retries `ResumeActor` for up to 90 seconds; `author-runner` exports the `actors` and `spare` series ([architecture](../live-app/ARCHITECTURE.md#sandbox)) |
| `bazel-rbe` | [`gvisor-fork/`](../home-cluster/platform/substrate/gvisor-fork/bazel-rbe-pool.yaml) | `substrate`. It runs CI jobs and keeps 2 to 5 workers. `bazel-scaleset` exports its demand and marks its busy workers |

To add an agent pool in `gvisor-fork/`, change these files in one PR, as commit
[`ca4ea71ca9`](https://github.com/jomcgi-org/homelab/commit/ca4ea71ca9) did:

1. The manifest: a WorkerPool with `replicas: 1`, and an HPA with `minReplicas:
   0`. An HPA treats a pool that starts at 0 as paused. Add the file to
   [`kustomization.yaml`](../home-cluster/platform/substrate/gvisor-fork/kustomization.yaml).
2. [`factory-v2-provision/`](../home-cluster/platform/substrate/gvisor-fork/factory-v2-provision/):
   the actor template as `<pool>.yaml` and `<pool>.json`, and both names in its
   `kustomization.yaml`. Add the atespace, its editor and the template to
   `provision.py`. Give the Job in `job.yaml` the next number, because
   Kubernetes cannot change a Job.
3. [`deploy/values.yaml`](deploy/values.yaml): the pool in
   `v2.artifacts.ownedPools` and in `v2.workers.authorRunner.censusPools`, and
   the atespace in `broker.allowedAtespaces`. An INTSEC pool goes into
   `artifactsIntsec` and `intsecRunner`. Without both pool entries the rule has
   no result.
4. The [Argo CD
   Application](../home-cluster/platform/substrate/egress-scan/deploy/application.yaml)
   of the manifest: an `ignoreDifferences` entry for `/spec/replicas` of the
   WorkerPool. Without it, Argo CD resets the value of the HPA.

## Failures

| Failure | Effect | Recovery |
| --- | --- | --- |
| An exporter, Prometheus or the adapter does not answer | The HPA keeps the number of workers. A pool at zero stays at zero, and each turn fails after 90 seconds | Restore the exporter. `FactoryV2ArtifactsDown`, `FactoryV2ArtifactsIntsecDown` and `FactoryV2WorkerDown` name it |
| The worker pod is `Pending` | The turn fails after 90 seconds | Find the cause in the events of the pod. Workers run only on [agent nodes](ARCHITECTURE.md#agent-nodes) |
| The pool is at zero without `ScaledToZero=True` | The HPA does not wake it | [Revive a paused pool](#revive-a-paused-pool) |

No alert reads the conditions of an HPA. The three alerts above read only
whether the exporter answers, so a missing series raises no alert.

## Revive a paused pool

An HPA that scales a pool to zero writes `ScaledToZero=True` in its own status.
A pool at zero without that condition is paused, and the HPA does not wake it.
This happens when a person sets the pool to zero, or when the HPA is deleted or
replaced while the pool is at zero. An operator with the right to scale the
pool sets one worker, and the HPA then takes control again:

```bash
kubectl scale workerpool <name> -n <namespace> --replicas=1
```

The identity of local agent sessions can read pools and HPAs. It cannot scale a
pool or read the External Metrics API. A PR can also revive a pool. Remove its
`ignoreDifferences` entry, and Argo CD restores `replicas: 1` from Git. Then put
the entry back, because Argo CD resets the value of the HPA without it.

## Check a pool

```bash
export KUBECONFIG=~/.kube/factory-sessions.yaml
kubectl get hpa -A
kubectl -n substrate-planner-v2 describe hpa planner-v2
kubectl -n substrate-planner-v2 get workerpool,pods
```

An idle pool shows `ScalingActive=True` and `ScaledToZero=True`. Its `TARGETS`
value is then a very large negative number, because the HPA divides by zero
workers.

The worker pools of v1, their reaper and their drain procedure left with kagent
([last version of this
page](https://github.com/jomcgi-org/homelab/blob/2d5803b6828ac7a87d2b44bc8904cd3e4e9589c6/projects/factory/worker-pool-autoscaling.md)).
