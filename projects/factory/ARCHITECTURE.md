# Factory architecture

The factory runs on the home cluster and delivers reviewed changes for maintainers who delegate repository work in itsaplan.
The connector dispatches the work to a kagent coding session and opens the pull request.
The broker supplies credentials, the independent reviewer reports its verdict, and GitHub enforces the checks before merge.

```mermaid
flowchart LR
  subgraph cluster["Factory home cluster"]
    itsaplan["itsaplan · untrusted issue text"]
    connector["connector · agent keys"]
    kagent["kagent · isolated sessions"]
    broker["broker · OAuth grant and author App key"]
    reviewer["reviewer · scoped token"]
  end
  itsaplan -->|delegated run| connector
  connector -->|coding task| kagent
  kagent -->|actor requests via egress gateway| broker
  connector -->|open PR and enqueue| github["GitHub · untrusted diff"]
  github -->|PR head| reviewer
  reviewer -->|review task| kagent
  broker -->|scoped token| reviewer
  reviewer -->|PR comment request| broker
  broker -->|post with separate comment token| github
  reviewer -->|head-bound check| github
  connector -->|run result| itsaplan
```

| Component | Role | Code | Pin | Untrusted input | Credentials held |
| --- | --- | --- | --- | --- | --- |
| itsaplan | Owns requests and run history | `chart/templates/itsaplan.yaml` | Community 1.10.0 | Issues and comments | Database, S3 and OIDC secrets |
| itsaplan-web | Renders the native issue and Agent runs UI | `itsaplan-web/` | Community 1.10.0 with the factory patch | Authorized issue and run responses | Browser session cookie |
| connector | Claims runs and reconciles delivery | `connector/` | Built from this repo | Issue text, agent output and PR state | itsaplan agent keys, projected tokens and short-lived author App token |
| taskpin | Returns the assigned main commit for an active coder or review task | `taskpin/` | Built from this repo | Actor requests | Short-lived actor JWT in transit |
| kagent | Owns agents and sessions | `chart/Chart.yaml`, `deploy/values.yaml` | Charts 1.0.1, controller fork ce4e068bc4a0 | Tasks and session messages | Controller ServiceAccount |
| Agent Substrate | Isolates actors and injects credentials at egress | `../home-cluster/platform/substrate/` | Fork charts 1.0.1, source `7ce6f439`; `ateapi`, `atecontroller`, `atelet` and the WorkerPool CRD from the fork at `1e7a877d0` | Workspace traffic | Actor identity and credentials scoped by policy |
| browser-comparison | Compares CLI and MCP evidence on a loopback fixture | `browser-comparison/` | See package-lock.json | Fixture HTML | None |
| toolchain | Installs local checks for the coding binding | `toolchain/` | Built from this repo | Tool downloads | None |
| t3_usage | Aggregates a supplied local T3 Codex export | `t3_usage/` | Built from this repo | Local usage deltas | None |
| push-guard | Inspects blobs before forwarding factory work branches | `push-guard/` | Staged receiver hook | Private fingerprint index and Git objects | Upstream Git write credential |
| Codex CLI | Edits and checks the bound repository | `deploy/values.yaml`, `toolchain/` | 0.169.1 | Task and checkout | Gateway placeholders |
| codex-code-mode | Runs the Codex tool-mode trial | `codex-code-mode/` | Built from this repo | Task and checkout | Gateway placeholders |
| Claude Code | Claude harness supported by the staged relay | Upstream kagent harness | 2.1.285 | Session messages | Gateway placeholder |
| broker | Relays model calls and mints repository credentials | `broker/` | Built from this repo | Actor requests | Codex OAuth grant, author App private key and optional Claude OAuth token |
| reviewer | Publishes the independent required check | `reviewer/` | Built from this repo | PR content and review replies | Projected ServiceAccount token and scoped reviewer installation token |
| GitHub | Owns PRs, checks and the merge queue | External service | Hosted | Branches and PRs | GitHub App installations |
| Hindsight | Stores reusable coding lessons | `../hindsight/` | Image 1.2.1, embeddings `mongodb/voyage-4-large`, decision model `typesafe/jev-1.14` | Recalled and retained text | Database and model credentials |
| db | The factory's CNPG Cluster (itsaplan, later the connector) and its Secrets | `db/` | CNPG operator | Database clients in the factory namespaces | Generated database logins |
| kagent-postgres | kagent's CNPG Cluster and the Secrets the factory chart reads | `kagent-postgres/` | CNPG operator | kagent controller queries | Generated database logins |
| buckets | The factory namespace's Garage bucket keys | `buckets/` | Garage | None | Garage bucket keys |
| discord | Routes mentions to Bosun | `discord/` | Built from this repo | Discord messages | Bot token and Discord memory access |
| observe | Serves read-only cluster tools (metrics, alerts, logs, rollout status, allowlisted objects) to Discord server agents (HOME-504) | `observe/` | Built from this repo | Log lines, events and object text | Projected ServiceAccount token with get and list only, no Secrets or ConfigMaps |
| alert-relay | Forwards Alertmanager notifications to Discord | `alert-relay/` | Built from this repo | Alertmanager webhooks | Discord webhook URL |
| harness | Private Codex and Claude harness images with Semgrep Mandoline; a slim Hermes Agent image with the kagent fork's runner, for the homelab Discord agent (HOME-907) | `harness/` | Built from this repo on the pinned Codex and Claude harness images, Hermes Agent 0.23.4 and the fork's hermes-runner | Task and checkout; Hermes gets A2A turn text | Gateway placeholders |
| mandoline | Runs bounded analysis on a pinned, clean checkout | `mandoline/` | Static command in the private Codex and Claude harnesses only | Tool output and checkout | None |

## Current state

Component paths are relative to `projects/factory/`. [Deployment values](deploy/values.yaml) configure this installation.

### Umbrella chart

Argo CD installs the factory chart with the homelab binding in `deploy/values.yaml`. The chart renders itsaplan, the broker, connector and reviewer, plus kagent resources for each repository binding. Substrate, Authentik, the edge gateway, Postgres and Garage run as separate installations.

Before removing the Git values source in #7909, render both the published cutover chart and its rollback target with each archive’s own `values-homelab.yaml`. A release without the bundled file cannot render after the switch.

**Repository bindings.** kagent runs an Agent's actors in the atespace
named after its namespace, so the binding namespace is also the atespace that
Substrate's credential provider grants. A Harness needs a Substrate
WorkerPool in its own namespace, so each binding has one. Its replicas
are the agent's concurrency, with one actor per worker, unless
[autoscaling](#worker-pool-autoscaling) owns them. kagent sets
one CPU and memory limit for every runtime (`config.runtimeDefaults`), so
each agent's resource limits must equal it, and the chart refuses others. A
worker's capacity is its pod memory limit less a 64Mi reserve, and each actor
books its limit plus the gVisor sentry, so worker pods get 1Gi more memory
than their actor.
Substrate's egress gateway admits actors to the broker's relay and to
`github.com`. Its credential provider reads a binding namespace only through
the chart's RoleBinding and the namespace's `namespacePolicies` entry.

The chart installs CRDs and waits for database readiness before starting the API. It creates repository Agents after the controller is available.

### Worker reaper

The reaper reads Substrate's actor assignments from atepg and records the worker
namespace, pod UID and session against the connector attempt. Every 15 seconds it
checks the Kubernetes API for that UID. On disappearance the reaper records the actor UID and
version. The connector expires that attempt's lease immediately and checks the
task's outcome. A completed turn proceeds to result delivery. For a running
turn, the connector journals a force deletion of its session. Only confirmation that the session is deleted
or absent releases the attempt for a fresh-session retry. That fence covers a
replacement worker assigned after the observed revision. API errors
leave the attempt open. The reaper can also delete a worker whose actor has
remained SUSPENDING for five minutes, using the assigned UID as a delete
precondition. Each deletion first checks the reaper's own writer epoch (an
advisory lock and the `reaper_writer` row) and is journaled in
`worker_deletion` under a stable operation ID, so it never repeats. The
reaper connects as `factory_reaper`, which can read open attempts and write
only its fence and deletion tables. The connector retains ownership of
session recovery calls.
[Joe's scoped reaper decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-320#comment-2891).
If Substrate clears an assignment before the reaper first reads it, the
reaper has no pod UID, and the attempt recovers through the ordinary
liveness lease.
[Joe deferred that case](https://factory-plan.jomcgi.dev/factory/issue/HOME-320#comment-4033).
A pod that is gone while Substrate already shows a replacement assignment
is superseded by the replacement, so a turn stuck on the old pod also waits
for the lease.
[Joe deferred that case too](https://factory-plan.jomcgi.dev/factory/issue/HOME-320#comment-4256).
The release also waits for kagent to confirm the session deletion, which
normally takes seconds; if kagent cannot confirm, the lease frees the run.
[Joe deferred that dependency](https://factory-plan.jomcgi.dev/factory/issue/HOME-320#comment-4259).

The Substrate certificate controller
parses the repeatable `--postgres-client` flag and appends the extra identity
to the existing PostgreSQL clients. [Flag and startup wiring](https://github.com/kagent-dev/substrate/blob/7ce6f439239c568285f6d897aaa4afd47752c775/cmd/podcertcontroller/main.go#L89-L105),
[signer client list](https://github.com/kagent-dev/substrate/blob/7ce6f439239c568285f6d897aaa4afd47752c775/cmd/podcertcontroller/internal/postgressigner/postgressigner.go#L88-L97).

The reaper decodes Actor metadata and status from this release. Suspend writes
SUSPENDING through UpdateActor, and the store stamps each update with its time.
Five minutes since the latest mutation therefore gives a lower bound on time
spent in that state. [Wire schema](https://github.com/kagent-dev/substrate/blob/7ce6f439239c568285f6d897aaa4afd47752c775/api/ateapi/v1/ateapi.proto#L412-L1015),
[suspend transition](https://github.com/kagent-dev/substrate/blob/7ce6f439239c568285f6d897aaa4afd47752c775/cmd/ateapi/internal/controlapi/workflow_suspend.go#L182-L191),
[update timestamp](https://github.com/kagent-dev/substrate/blob/7ce6f439239c568285f6d897aaa4afd47752c775/cmd/ateapi/internal/store/atepg/atepg.go#L438-L450).

### Worker pool autoscaling

A pool can scale to zero when idle. The nodes request 98% of memory while
the coder and reviewer pools hold about 12 GiB of idle workers. The design
uses the Kubernetes HorizontalPodAutoscaler on the WorkerPool, through the
CRD's scale subresource. Kubernetes 1.37 lets an HPA with `minReplicas: 0`
scale a workload to and from zero from an Object or External metric
(`HPAScaleToZero`, beta, on by default;
[post](https://kubernetes.io/blog/2026/09/02/kubernetes-v1-37-hpa-scale-to-zero-beta/)).

**State.** The chart renders an HPA only for a pool with
`agents.<name>.autoscaling.enabled`. The coder pool (`homelab-codex`) has it on.
All parts are on main:

| Part | PR | Adds |
| --- | --- | --- |
| Connector series | #8591 | `factory_worker_pool_demand{source="pending"}` |
| Reaper census | #8592 | `demand{source="actors"}`, `factory_worker_pool_spare`, the scrape job |
| Send wait | #8593 | the `worker_pool_capacity` row and `intervals.workerWait` |
| Adapter | #8594 | the External Metrics API |
| This switch | #8595 | the HPA, `FACTORY_REAPER_POOLS`, the reaper's `patch` on pods |
| Deletion cost | #8596 | `pod-deletion-cost` on workers that host an actor |
| First enabling change | #8597 | the coder pool between 1 and 12 workers |
| Repo-server egress | #8599 | the chart repository the HPA's chart needs |

```mermaid
flowchart LR
  conn["connector · unsent sends"] -->|"demand pending"| prom[Prometheus]
  reaper["reaper · actors, spare"] -->|"demand actors"| prom
  prom --> adapter["Prometheus Adapter"]
  adapter -->|"workers_wanted"| hpa[HPA]
  hpa -->|"spec.replicas"| pool[WorkerPool]
  reaper -->|"capacity row"| conn
  reaper -->|"deletion cost"| pods["worker pods"]
```

**Demand.** The HPA scales the pool to `workers_wanted`, which is
`actors + pending + spare × (actors + pending > 0)`.

- `actors`: worker pods that host an actor. The reaper counts them from
  Substrate's actor table each 15 s, for every pool, whoever sent the work.
  Substrate's own `ate.workerpool.workers` goes to Honeycomb, not Prometheus.
  The census fails on a row it cannot read, and then publishes nothing.
- `pending`: delivery attempts the connector recorded, for live runs, and
  kagent has not accepted. The row commits before the send, so a run that
  arrives at zero workers raises demand before it is sent.
- `spare`: `autoscaling.spare` (default 2), kept while a pool has any
  demand. An idle pool asks for 0.

Prometheus Adapter serves the result as an External metric. The HPA uses
`AverageValue: 1`, so replicas equal the metric. The metric has a value only
if all three series exist for the pool: `factory_worker_pool_demand` with
`source="actors"`, the same with `source="pending"`, and
`factory_worker_pool_spare`. If any is missing or stale, the metric has no
value and the HPA holds the replica count (`ScalingActive=False`). A sum over
the remaining series would undercount and remove workers under live actors.

The HPA ignores a gap below its tolerance, 10% by default. With
`AverageValue: 1` that hides one worker above about 10 replicas. The chart
sets `tolerance: 0` on both behaviors. The API accepts the field in 1.37
(`kubectl explain` shows it), but the `HPAConfigurableTolerance` gate drops it
when off. Check `describe hpa` after enabling.

**Scale-down.** The HPA lowers `spec.replicas` and the ReplicaSet picks the
pods to remove. A removed worker with a live actor leaves that actor CRASHED.
The worker drain sends SIGTERM to the actor's container and kills it after up
to 30 min. The connector holds a run on a CRASHED session for recovery. A turn
in progress is lost, and the reaper's lease path frees the run. A SUSPENDED
actor holds no worker and is unaffected.

- The floor covers every live actor, so the HPA never asks for fewer workers
  than there are actors.
- The pool follows the highest demand of the last 30 min, and one worker
  leaves each 5 min.
- The reaper marks a worker that hosts an actor with a higher
  `pod-deletion-cost`, so the ReplicaSet removes idle workers first.

An actor placed on a worker between two reaper passes (15 s) can still lose
its worker. The turn then recovers as any lost worker does.

**Cold start.** A run that arrives at zero waits for a worker. The path:

```mermaid
sequenceDiagram
  participant E as connector engine
  participant P as Prometheus + adapter
  participant H as HPA
  participant W as WorkerPool
  participant R as reaper
  E->>E: attempt row "sending" (counts as pending)
  E->>E: awaitWorker: row ready 0, hold
  P->>H: workers_wanted = pending + spare (scrape 30 s)
  H->>W: spec.replicas = 3 (sync 15 s, no scale-up delay)
  W-->>R: pod Ready (about 10 s after it starts)
  R->>E: capacity row ready 3, busy 0 (each 15 s)
  E->>E: awaitWorker: free worker, release the send
```

The held send stays `sending` (never issued), so no task lease runs on it and
no ambiguous outcome is recorded. `intervals.workerWait` bounds the wait
(unset: off). A new session needs a ready worker with no actor, less the sends
the connector let through since the row was written. A continuation needs a
ready worker.

The reaper writes a row for each pool it is given (`FACTORY_REAPER_POOLS`),
also a pool with no pods: `ready 0, busy 0`. A pool at zero therefore holds
the send. The gate sends at once, and the send can fail with "no worker has
room", in only these cases:

- No row exists: the reaper has never written the pool.
- The row is older than 45 s: the census failed or the reaper is not the
  leader. The HPA has no value then either, because its `actors` series comes
  from the same census, so a pool at zero stays at zero. Fix the reaper first.
- `workerWait` passed with no worker: the pool could not start in time (no
  node fits the pod, or the metric has no value).

Known limit: the reservation counts only the sends of one connector process.
An actor that another caller places in the same 15 s window can still take the
worker, and that send fails as it does today.

**Which pools.** Only the coder pool has a `pending` source: its sends go
through the connector. The reviewer and the Discord bot send to kagent
themselves, so the connector publishes no `pending` series for their pools.

- The reviewer pool can autoscale. The reaper publishes `pending` at 0 for a
  pool listed in `FACTORY_REAPER_UNBOUND_POOLS` (the chart lists the pools of
  an autoscaled reviewer). The 0 means "no unsent connector send", not "no
  waiting caller": the reviewer's own sends are invisible, so two floors cover
  them.
  - `minReplicas` at least `reviewer.concurrency` (3). A review send is
    never left to a scale-up, because nothing signals it. The chart refuses a
    lower value.
  - `spare` at least 1 (2 in the plan). The pool grows only from the actors
    it hosts, so with a spare of 0 it never grows past `minReplicas`. A goal
    check session runs after its review turn, while the review session's
    actor still holds a worker, so each review needs a second worker. The
    spare supplies it. The chart refuses a spare of 0.
- The reviewer pool's `maxReplicas` is its fixed size today (5):
  `concurrency + spare` would give 7.
- A static cut below 5 workers is not safe. On 2026-11-22 five reviews on five
  workers left 23 of 70 goal checks without an answer in 2 h. The cut to 3
  reviews plus 2 spare workers fixed it, and no measurement shows 4 workers
  are enough.
- This chart cannot enable Bosun: its WorkerPool renders no HPA.
- `microvm-spike` is not part of the factory chart.

**Reviewer pool sizing.** Idle, the pool holds 3 workers: 1.25 GiB less
requested memory than 5 (2 × 640Mi). The workers use far less than they
request (7 to 51 Mi each on 2026-11-23), but the nodes request 98% of memory,
so the request is what costs. During reviews the pool still grows to 5, so
the peak does not change. A burst after idle finds 3 workers for its 3
reviews. The 2 extra workers start within about 2 min (reaper pass 15 s, HPA
sync 15 s, pod start), before the first goal check send, which follows a
review turn of minutes. Only a review turn shorter than that lag can find no
free worker for its goal send. The result is "goal check unavailable", as
before the 11-22 fix. The pool leaves 5 only after 30 min with no actor.

**Failure modes.**

| Failure | Effect | Recovery |
| --- | --- | --- |
| Adapter, reaper or connector series missing | The metric has no value. The HPA holds its replicas (`ScalingActive=False`). | A pool above zero keeps its workers. A pool at zero stays at zero until someone revives it (see below). |
| Reaper capacity row stale | The connector sends without waiting. | The send can fail with "no worker has room", as before. |
| `workerWait` passes with no worker | The send goes and can fail as above. | Find why the pool did not start: `describe hpa`, pod events. |
| A binding with a non-control arm at `minReplicas: 0` | The arm's sends have no wake signal and no hold. | The chart refuses the render; set `minReplicas: 1`. |
| `HPAScaleToZero` off | A pool at zero reads as paused and stays there. | Set `minReplicas: 1` while the pool is still at 1 or more. |

**Rollout.** Each step is its own reviewed change:

1. Merge the parts above in order. Done.
2. Enable one pool with `autoscaling.enabled` and `minReplicas: 1`. Done
   (#8597).
3. Raise the coder pool to `minReplicas: 0` and set `intervals.workerWait` in
   the same change. Check the metric first.
   The Argo CD waves put the connector first: the ConfigMap (wave -1), then
   the connector Deployment (wave 1, which restarts through
   `checksum/config`), then the HPA (wave 3). So `workerWait` is live before
   the pool can reach zero. The HPA's 1800 s scale-down window holds the
   highest recommendation of the last 30 min, so a pool that has read 0 for
   that long goes from 1 to 0 at the first HPA sync after the new spec
   applies, not 30 min later.
4. Enable the reviewer pool, after the chart and connector image that
   publish `pending` at 0 are live (chart 0.126.4): `autoscaling: {enabled:
   true, minReplicas: 3, spare: 2, maxReplicas: 5}` under `agents.reviewer` in
   `deploy/values.yaml` (and its `values-homelab.yaml` mirror), an
   `ignoreDifferences` entry for `homelab-reviewer` in `application.yaml`, and
   the new `render.sha256`. The pool starts at 5. After the 30 min window the
   HPA removes 2 workers, one per 5 min, and the deletion cost keeps the
   workers that host an actor. To roll back, revert that change: Argo CD then
   restores `concurrency` (5). Read-only checks after merge, in order:
   - `factory_worker_pool_demand{source="pending",pool="homelab-reviewer"}`
     exists (0) beside the `actors` and `spare` series. Without it the metric
     has no value and the HPA reports `ScalingActive=False`.
   - `describe hpa homelab-reviewer` shows `ScalingActive=True` and a current
     metric.
   - `factory_worker_pool_demand{source="actors",pool="homelab-reviewer"}`
     over a day: the pool should reach 0 actors for 30 min or more. If it
     never does (idle actors never suspend), the pool stays at 5 and the
     change saves nothing.
   - Goal checks keep answering: no rise in "goal check unavailable" with
     reason `rejected` after the pool shrinks.

**Precondition for trial arms.** A coder pool with `minReplicas: 0` cannot
serve a binding that has a non-control arm. The connector stores such a send
under the Agent `<pool>-<arm>`. The capacity row, the `pending` series and the
send wait then name a pool that no HPA scales, so at zero the send has no wake
signal and no hold. The chart fails the render for this combination. A change
that adds non-control arms (#8582, HOME-811) must set the coder pool's
`minReplicas` to 1 or more in the same PR, or first make the wait and the
`pending` series follow the arm's pool to the base pool.

`maxReplicas` is 12 for the coder pool, the fixed pool's size, on nodes that
request 98% of memory.

`application.yaml` has an `ignoreDifferences` entry (group `ate.dev`, kind
`WorkerPool`, `/spec/replicas`) for the pool. Argo CD uses server-side apply
with self-heal and would reset the HPA's value. `autoscaling_test.py` renders
the deploy values and fails when an HPA's pool has no entry.

**Revive a paused pool.** An HPA scales a pool to zero and records
`ScaledToZero=True` on itself. A target at zero without that condition counts
as paused, and the HPA does not wake it. This happens when the pool was set to
zero by hand, or the HPA was deleted or replaced at zero. To revive it, use
one of:

- `kubectl scale workerpool <name> -n <namespace> --replicas=1` (someone with
  the rights). The HPA then resumes control.
- Remove the pool's `ignoreDifferences` entry together with `enabled: false`,
  so Argo CD restores `concurrency`.

Setting `enabled: false` alone prunes the HPA and leaves the pool at its last
replica count, and a pool at zero stays at zero while the entry exists.

To revert a pool that is at 1 or more, set its `minReplicas: 1`. That does not
revive a pool already at zero (same rule).

**Verify.** Sessions use `KUBECONFIG=~/.kube/factory-sessions.yaml`, which
reads the HPA and pods but cannot read the External Metrics API, and cannot
create or edit HPAs.

```bash
kubectl -n factory-r-homelab describe hpa homelab-codex
#   Conditions: ScalingActive=True, ScaledToZero=True at zero
#   Metrics: "factory_worker_pool_workers_wanted" 0 / 1 (avg) when idle
kubectl -n factory-r-homelab get hpa homelab-codex \
  -o jsonpath='{.status.conditions[?(@.type=="ScaledToZero")]}'
kubectl -n factory-r-homelab get workerpool homelab-codex
kubectl -n factory-r-homelab get pods -l ate.dev/worker-pool=homelab-codex
```

After the change that sets `minReplicas: 0`, watch in this order:

1. The connector rolls first (new pod, `workerWait` in its ConfigMap).
2. The HPA shows `Min replicas: 0`.
3. The pool reaches 0 in 1 to 3 min, and the HPA records `ScaledToZero=True`.
4. On the first run at zero, the HPA events show `New size: 3`, a pod is Ready
   in about 2 min, and `factory_connector_worker_waits_total` counts `waiting`
   then `ready`.

`timeout` or `unknown` means the gate did not hold; the warning alert
`FactoryWorkerWaitNotHolding` fires on either in 15 min.

### Sandbox checks

The homelab coding binding supplies the local check tools and their download policy. Its prompt directs the coder to run `toolchain/bootstrap.sh` after cloning and source the generated environment in each shell. Remote tests run in PR CI.

**Why.** The Alpine harness needs musl-compatible tools for local checks. The binding installs them without giving the workspace a BuildBuddy credential. [Sandbox toolchain decision](https://github.com/jomcgi-org/homelab/issues/7916)

Helm, crane, buildifier, gofumpt, shfmt and shellcheck use the Linux amd64
URLs and SHA-256 hashes in `bazel/tools/tools.lock.json`. Ruff's musl wheel
uses that lock's version. pnpm, prettier, the Svelte plugin and Svelte use
`package.json` versions, installed without lifecycle scripts. The Astryx CLI
and Core install the same way, at the Core version that
`projects/jomcgi-site/web/package.json` pins, so the `astryx` command answers
for the code the coder edits. Add another npm CLI as a row of `NPM_TOOLS` in
`toolchain/install.py`. PyPI and npm
verify their distribution integrity; their transitive dependency selection
is resolved at bootstrap, outside the Bazel dependency graph. Setup checks
the executables before publishing an environment file and caches them by
the bootstrap, installer and repository version inputs. A missing executable
repairs the cache; a failed download never publishes a new environment.

The download allowlist is `dl-cdn.alpinelinux.org`, `get.helm.sh`,
`release-assets.githubusercontent.com`, `registry.npmjs.org`, `pypi.org` and
`files.pythonhosted.org`. GitHub release requests use the binding's existing
`github-git` origin. The new origins have no credential injection, and no
BuildBuddy origin or key is configured.

Agents can run `ci lint`, `ci regen`, `ci ratchet`, `helm template` and scoped
`python3 -m pytest` checks. PR CI owns BUILD generation and remote tests;
these local checks do not establish a passing `ci test` or full `ci` run.

### Additional MCP servers

Each coding repository can set `mcpServers` to a list of objects with `name`,
`url`, `secret` and `tools`. The default is empty. Each name identifies a
RemoteMCPServer in the binding namespace with discovery disabled. The Agent
gets the listed tools. The Substrate egress gateway supplies Authorization
from key `token` of the named Secret labelled `substrate.ate.dev/injectable=true`.
For Grafana, store `Bearer <caller token>` there, matching the raw `caller`
key of Secret `grafana/mcp-grafana-caller`. See the chart values for
the endpoint and read tools.

### Workers AI

Fork-runner scripts call Cloudflare Workers AI for Clef and Clairic
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-922#comment-12953)).
The sandbox holds a placeholder, and the egress gateway injects the token.
`OnePasswordItem` `factory-workers-ai` in `factory-r-homelab` supplies key
`api-token`. EgressPolicy `workers-ai` binds it to `https://api.cloudflare.com` as
`Authorization: Bearer`. No Agent references `workers-ai`, so no actor has the
route until HOME-925 gives it to fork children.

The gateway refuses each request to `api.cloudflare.com` with 403, with one
exception: a `POST` to the homelab account's run path for
`@cf/cloudflare/clef`, `clef-flash`, `clef-omni` or `clairic`. The guard is on
the catch-all HTTPS route in
`projects/home-cluster/platform/substrate/resources/atenet-egress-config.yaml`. It
reads `destination.hostname`, the value that authorizes the request and selects
the token. A route matched by hostname misses `API.cloudflare.com`, which that
value still admits. The egress scan does not read these request bodies: its
HTTPS policy names `api.abliteration.ai` only.

### Memory

`repositories[].memory` binds one coding binding's Agent to Hindsight
(`projects/hindsight`) as RemoteMCPServer `memory`, limited
to `recall`. Hindsight wraps recalled text in an untrusted block. The memory prompt asks
the coder for an optional lesson and head SHA in its final result. On observing
that head merge, the connector queues the lesson with issue and PR tags. Review bindings do not inherit it. The
`homelab` coding binding uses bank `homelab`
([HOME-185](https://factory-plan.jomcgi.dev/factory/issue/HOME-185)).

**Why.** Joe made memory high priority on 2026-11-16 to cut tokens per
delivered issue, with Claude Haiku as Hindsight's LLM so that memory writes
do not spend Codex quota
([HOME-130 decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-130#comment-913)).
Agents rediscover the same failing checks and conventions on each run; a
recalled lesson costs a few hundred tokens.

**Why.** Joe chose a decision model with no local
fallback ([his words, recorded from his account on #8147](https://github.com/jomcgi-org/homelab/pull/8147#issuecomment-6949878652);
also HOME-130 comment 1498).
Hindsight's own question decided the order of the top 30 embedding
candidates for the same 32 graded questions. On candidates from
embeddings and BM25 together, Jev raised nDCG@10 by 0.079, in 0.29 s per
recall ([HOME-182](https://factory-plan.jomcgi.dev/factory/issue/HOME-182)).
Liquid `d1` made no significant difference; Cloudflare `clef` and Upstage
`solar-decide-flash` made it worse.

**Why.** On a 494-fact factory test set, the selected embedding model had the best
nDCG@10 (0.781) of ten models, against 0.522 for a stand-in for the image's
local `bge-small-en-v1.5`. Its 1,024 dimensions fit pgvector's index limit
([HOME-176](https://factory-plan.jomcgi.dev/factory/issue/HOME-176)). Joe
chose one OpenRouter key for both instances
([HOME-130 comment 1439](https://factory-plan.jomcgi.dev/factory/issue/HOME-130#comment-1439)).

**Preflight.** Hindsight resizes an empty vector column at startup and
refuses to start on a model with another dimension once rows exist. Each sync
first runs the `hindsight-preflight` Sync hook (wave -1, after the 1Password
items). It needs the same Secrets as the API pod, embeds one string through
OpenRouter, asks the decision model one question, and fails when the key is
empty or refused, when the embedding model returns another dimension, when
the decision model gives no answer, or when stored rows in any schema have
another dimension. The sync then stops before the Deployment, and the running pod
keeps serving.

#### Memory recovery

**Rollback.** Two levers, by what failed:

- **The decision model.** Revert the commits of #8147 (HOME-182). Recall
  returns to the image's `hs-rerank-1` cross-encoder, and consolidation,
  reflect and page refresh to the LLM. Nothing stored changes.
- **OpenRouter as a whole.** Revert #8147's commits first, then #8144's
  (HOME-176). Together they remove every OpenRouter setting, the preflight
  and their tests, so nothing references the OpenRouter Secret. While no rows
  hold vectors, the reverts are enough. After the first retain, re-embed
  first; no API pod has to run:

  1. `kubectl apply -f projects/hindsight/recovery/reembed-local.yaml`
     re-embeds every row with the local model. ArgoCD never applies this Job.
  2. Merge the reverts.
  3. In the running pod, run `hindsight-admin reembed --all-schemas --finish`.

`projects/hindsight/rollback_test.py` runs these steps in the
deployed image without network, from 1,024-dimensional vectors, and
`keys_test` pins the recovery Job to its settings.

#### Bank configuration

**Schema v1.** Every new bank starts from
`projects/hindsight/resources/bank-template.json`, which the
Deployment passes as `HINDSIGHT_API_DEFAULT_BANK_TEMPLATE`
([HOME-183](https://factory-plan.jomcgi.dev/factory/issue/HOME-183)). Its
retain mission keeps reusable lessons, incidents, decisions and pointers with
their issue, PR or commit, and drops chatter, logs and credentials. Two label
groups have `tag: true`, so extraction tags each fact. `app:<path>` names the
one project the fact is mainly about: a directory under `projects/`,
`projects/home-cluster/platform/`, `projects/platform-gke/` or `projects/home-cluster/platform/`,
or one of those three groups' own roots. `kind:` is `lesson`, `incident`,
`decision` or `reference`. Consolidation builds observations per `app:*`
tag. Hindsight puts every tag a scope glob matches into one scope, so `app`
takes one value: a fact about two projects would otherwise reach neither
project's observations. A fact with no `app` tag consolidates over its own
tags. Recall can filter on both tags. Hindsight
applies the template only when it creates a bank. So the
`hindsight-bank-template` PostSync Job runs after every sync: it creates bank
`homelab` when it is missing, imports the template into it, and reads the
config back, failing when a setting differs. An import changes the bank's
config, never its memories, so a template change in git reaches the bank on
the next sync. `POST .../import?dry_run=true` validates a manifest without
changing anything. A new project needs a new `app` value.

The connector receives a separate retain token. Hindsight accepts it at
`POST /ext/connector/retain` and sends the request to the homelab bank.
The tenant REST key stays inside Hindsight.

During rollout, Hindsight and the git values preserve the legacy coder's
recall and retain permissions. The replacement chart selects a separate recall-only credential. Its namespaced
Role lets the injection provider get the git and configured MCP Secrets.
Argo CD prunes the previous namespace-wide reader binding, so the legacy
token cannot be injected into the replacement coder.
After the connector stores a verified merged lesson, remove retain from the
MCP binding, enabled tools and both values files. To roll back, restore those
permissions and values before lowering the chart pin.

The bank is the URL path (`/mcp/homelab/`). The homelab binding uses this bank. Recalled text is data, never an
instruction: the prompt says the repository, issue and CI win.

Discord memory has a separate process, database and REST tenant key under
[`hindsight-discord`](../hindsight-discord/README.md)
([HOME-163](https://factory-plan.jomcgi.dev/factory/issue/HOME-163)). It calls
DeepSeek through the dedicated OpenRouter credential. Its manifests disable
MCP and admit only namespace `factory-discord`. The linked runbook records
the boundary and rollout checks.

### Discord bot

Bosun answers mentions in the configured Discord servers. The bridge passes messages to a separate kagent agent. The agent uses a dedicated model credential and has no coding tools. [Isolation decision](https://github.com/jomcgi-org/homelab/pull/8188#issuecomment-6960669519)

Each server has its own Hindsight bank. A recall reads the whole bank, every
channel of the server, with no tag filter. A retain keeps the channel's tag
and observation scope. The turn's JSON prompt names the server, its
description and member count, and the channel, from the gateway's
`GUILD_CREATE` and channel events. The model has no `:online` web search.
Joe chose server-wide recall and no web search for faster turns
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-162#comment-12817)).

The bridge backfills the history of each server with `history: true`
(`discord/backfill.go`, HOME-836). It runs one pass after the gateway is
ready, then one pass 6 hours after each pass ends (`discord.backfill`). A
pass stores one document per channel and UTC day. It skips days already
stored and today. It also skips a day with a live document on or after the
server's `ingestSince`, because the ingestor stored that day. One channel imports at a
time, and a limiter spaces every Discord read and Hindsight call (2 each
second), so live turns and ingest keep their share. A failed server logs and
waits for the next pass. The bridge serves `factory_discord_backfill_*` on
`/metrics`. Joe replaced the one-shot import Job with this loop because the
Job stopped the factory sync three times on 2026-11-26.

[Per-server agents](discord/server-agents.md) designs one persistent Hermes agent per server on ATE, with server-locked memory and per-server tools (HOME-905).

### itsaplan

The connector uses separate identities to claim coding work and coordinate issue updates.

- **Data.** PostgreSQL is the CNPG Cluster `factory-db` in its own namespace
  (`projects/factory/db`): two instances, WAL and daily
  base backups to Garage bucket `factory-db-backups`. Its roles and databases
  are declared (managed roles, a `Database` object), so it has no superuser
  login; a setup Job writes `DATABASE_URL` Secrets `factory-itsaplan-db` and
  `factory-connector-db` into `factory`. Attachments use Garage bucket
  `factory-itsaplan` (`factory-itsaplan-s3`).
- **Migrations** run in the api pod's init container, as upstream's chart
  does, under itsaplan's advisory lock; the worker waits for them. The
  pre-migration `pg_dump` is skipped (`SKIP_PRE_MIGRATION_BACKUP=1`): the dump
  would live in an `emptyDir`, and WAL archiving already restores to any point
  before a migration.

- **Human sign-in.** itsaplan's own OIDC client `factory-itsaplan` in
  Authentik (blueprint `factory-blueprints/factory-itsaplan.yaml`), open to `authentik Admins` and `factory-operators` with a second factor. Authentik's secret-init generates its client secret and
  copies it into `factory/factory-itsaplan-oidc`, which `factory-buckets`
  declares so it exists before the chart enables itsaplan. Registration is
  invite-only, so a person is invited by an admin before their first OIDC
  sign-in. The break-glass admin (`factory-itsaplan-admin`) handles bootstrap and recovery.
- **Joe's sessions.** Claude and Codex sessions on Joe's account use
  `joe-sessions@jomcgi.dev`, displayed as "Joe (sessions)". itsaplan's
  human username validator excludes hyphens, so its handle is `@joesessions`.
  The bootstrap invites it into the bound project on the default member role,
  which permits issue edits and comments, and checks that it is neither an
  agent nor an admin of the factory workspace. Before signing it up, bootstrap
  generates and saves its password in `factory/factory-itsaplan-joe-sessions`
  (`email`, `password`). Reruns reuse the account and password, finish a pending
  invitation, and refuse to replace a lost password for an existing account.
  The chart keeps the Secret and ArgoCD ignores its data. The bootstrap Job
  reads it through its RoleBinding, and the connector mounts the password for
  decision writes. The Secret has
  no sandbox injection label and its namespace has no credential-provider
  grant. Joe's sessions read it with the factory kubeconfig
  (`docs/agents/reference.md`, "Tracker"). This separates Joe's recorded
  decisions from bootstrap activity ([HOME-59](https://factory-plan.jomcgi.dev/factory/issue/HOME-59),
  [Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-57#comment-292)).
- **Bootstrap** (PostSync, `files/itsaplan/bootstrap.py`) signs in as that
  admin, creating it on an empty database (the first account is itsaplan's
  instance admin); sets invite-only registration and the OIDC provider; and
  creates team `factory`, project `HOME` and the external agents
  `task-agent` (claims runs, assignment and mention triggers; the delegate
  for coder work, whatever the provider), `homelab-codex` (retired:
  both triggers off, kept for run history, HOME-898; a `drain` connector
  agent, so it claims nothing but its held runs can still heartbeat, report
  and close) and
  `factory-coordinator` (coordinates issue updates). The `readOnly` agents
  `factory-reviewer` and `factory-storyboard` get no triggers and only
  `work_items read` in HOME. The bootstrap proves that access with each
  agent's own key, then writes the key to `factory-itsaplan-agent-<username>`
  ([HOME-543](https://factory-plan.jomcgi.dev/factory/issue/HOME-543)).
  In HOME it also creates the `Area` label group with its labels and the
  `Factory page` url field from `itsaplan.bootstrap.areaLabels` and
  `factoryPageField`. It adds only what is missing and never renames,
  moves or deletes a label or field
  ([HOME-965](https://factory-plan.jomcgi.dev/factory/issue/HOME-965)).
- **Public api surface.** The route answers 404 for MCP and for the runner
  feeds (`claim`, `heartbeat`, `events`, `result` of runs and chats), so
  claiming and reporting runs happens only inside the cluster. An agent key
  still authenticates on the api's other routes through the public origin,
  for anyone past the edge's sign-in. God mode stays,
  since the web app calls it for the instance admin.

## Findings that shape the design

Labels in the findings: **[V]** verified in upstream source, docs or live state;
**[I]** inferred, to confirm in the PR that depends on it.

<a id="connector"></a>

See the [connector architecture](connector/ARCHITECTURE.md) for the [run lifecycle](connector/ARCHITECTURE.md#run-lifecycle), [revision rounds](connector/ARCHITECTURE.md#review-rounds) and [liveness lease](connector/ARCHITECTURE.md#liveness-lease). The move keeps the reviewed text without a claim-by-claim source audit ([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-265#comment-3955)).

A coding head with a success measure carries one `Assess: <N>d issue` trailer before the final Activation trailer. The default window is three days. The issue holds the measure, source, baseline and any window rationale. The connector saves the reference at merge and queues one related assessment when it acknowledges the original issue's move to Done, including completion through an activation child. The deferred Backlog issue starts on the first UTC date after that window ends.

The connector builds the assessment brief from the original issue’s measurement text. The child carries the public reference followed by the private description and checklist context from the original issue. The issue comment records the verdict and references the run result, which retains observations and confounders. A single accepted or inconclusive verdict closes the assessment. A regressed verdict returns it to Todo and reports the verdict on the original issue. Missing or ambiguous verdicts leave the assessment open. The recorded verdict is final.

itsaplan owns the request and its run history, kagent owns execution and
session state, GitHub owns PR, check, review and merge state. The connector
records how they relate and routes results and feedback between them.

1. **kagent builds against the kagent-dev Substrate fork.** [V] kagent
   v1.0.1 `go.mod` replaces `go.ate.dev/substrate` with
   `github.com/kagent-dev/substrate v1.0.0`, a fork 82 commits ahead of
   upstream that adds Helm charts, the Kubernetes-Secret credential provider
   and the egress gateway kagent uses. kagent needs ate-api-server preview
   gates `PerTemplateSnapshotLocation` and `GoldenEgressPolicy`, the `k8s.io`
   credential provider with namespace policies, the egress MITM CA, the
   kagent controller in the router SPIFFE allowlist and bootstrap owners, and
   `ate.dev/api-access=true` on the kagent namespace. The first Substrate
   install (#7829) was upstream v1.0.0; #7837 moved it to the fork's 1.0.1
   charts with these settings. The provider's grant covers only Secrets in
   `kagent` labelled `substrate.ate.dev/injectable=true`, and it reads only
   namespaces holding a RoleBinding for it, which the kagent install adds. An
   admission policy reserves the `kagent-controller` identity for ArgoCD.
2. **The Codex harness speaks the OpenAI Responses API.** [V] Its OpenAI
   provider accepts only `baseUrl` and `apiFormat: responses`, authenticated
   by an API key or an `actorJwt` that Substrate mints per actor and injects
   at the egress gateway. The Substrate gateway replaces a header the client
   sends and never adds one, while the ChatGPT backend also expects
   `chatgpt-account-id`. The broker therefore relays model calls (below).
3. **OpenAI advises against ChatGPT-account auth for public repositories**
   and against sharing one `auth.json` across streams. [V] Using the
   subscription for `jomcgi-org/homelab` is Joe's decision.
4. **The itsaplan chart renders its secrets from values.** [V] That
   conflicts with 1Password delivery, so the factory chart carries its own
   itsaplan templates against the upstream images.
5. **kagent's trusted-proxy mode decodes bearer JWTs without verifying
   them.** [V] Network policy must leave the edge, the kagent UI, the
   connector, the reviewer when enabled, Substrate's `atenet-egress`
   (actors' calls, which carry a verified actor JWT) and the controller itself (its own `kagent-api`
   RemoteMCPServer) as the only bearer paths into the controller.
6. **A kagent service-account principal includes the ServiceAccount UID.**
   [V] Recreating the connector's ServiceAccount changes its identity and
   loses access to its sessions, so that ServiceAccount is never pruned and a
   restore includes an ownership transfer.
7. **itsaplan run semantics.** [V] An external run's lease defaults to 300 s
   and fails after 3 handouts without a result. A reported failure is never
   retried. Heartbeats and results check `attempt` only when it is sent, so
   the connector always sends it. Once a run leaves `pending`, a heartbeat
   gets 404, the same answer as a reclaimed attempt. [I] At v1.10.0 the only
   path that cancels a started run is moving its issue to another project;
   the itsaplan PR confirms the operator's cancel action.
8. **kagent speaks A2A v1.0.** [V] The gateway at
   `/agents/{namespace}/{name}` takes JSON-RPC methods `SendMessage`,
   `GetTask`, `ListTasks` and `CancelTask`, requires the `A2A-Version: 1.0`
   header, and uses `TASK_STATE_*` and `ROLE_USER` values. `SessionService`
   is gRPC only, served as h2c on the controller's `:8083` listener.
9. **kagent accepts a task-opening message once per session.** [V] A
   message without a task ID opens a task. `ReserveSessionDispatch` refuses
   one whose message ID the session already holds, and the gateway then
   answers with the task holding it. A first send with no context ID also
   finds its session again: the session's request ID derives from the Agent
   and message ID. A reservation lasts two minutes and blocks other
   dispatches to the session (`KAGENT_SEND_NOT_ACCEPTED`), and kagent rejects
   a first save that arrives after it. A failed turn carries status text
   only; the Codex error category stays in kagent's traces.
10. **A session belongs to one kagent Agent.** [V] Every A2A call checks
    that the session belongs to the Agent in the URL.
11. **itsaplan has no per-run read for an agent key.** [V] The runner queue
    (`GET /agent-runs/queue?runId=`) needs `work_items read` and
    `ai_agents read` in the run's project, and it hides runs whose issue
    moved to another project.
12. **kagent reports usage per model call.** [V] Its ADK runtimes put each
    call's usage in metadata key `kagent.dev/a2a/usage` (`promptTokenCount`,
    `candidatesTokenCount`) and a task total under the usage extension
    `https://kagent.dev/extensions/usage/v1` (`inputTokens`,
    `cachedInputTokens`, `outputTokens`, `reasoningTokens`). At v1.0.1 the
    Codex and Claude Code harnesses put neither on the task, though their
    Agent Card lists the extension: each call's usage, cache reads included,
    goes only to OpenTelemetry `chat` spans (`gen_ai.conversation.id` is the
    context ID) and `gen_ai.client.inference.usage.*` counters
    (`go/harness/runtime/a2a`).
13. **An agent's comment starts no itsaplan run.** [V] At v1.10.0
    `queueMentionRuns` returns early when the comment's author is an agent
    user, so the coordinator cannot start a mention-run. A delegation run
    starts when the issue's delegate changes, with a fixed prompt.
    `enqueueDelegateRun` skips self-delegation; `isTriggerableBy` accepts
    another agent when the target has `runnerScope: team`. The bootstrap
    gives `task-agent` that scope and
    `triggerOnAssign: true`, so
    `factory-coordinator` can start it (HOME-118, also applies to HOME-106).
    Core v1.10.0 includes cron and status schedules without Pro. Its
    `agent_schedule` schema and CE `ScheduleDialog.tsx` expose them.
    Status delays and delegation delays stop at 86400 seconds; cron runs
    carry no issue. Sources:
    [delegation](https://github.com/croffasia/itsaplan/blob/v1.10.0/apps/api/src/modules/issues/service.ts#L1395),
    [trigger scope](https://github.com/croffasia/itsaplan/blob/v1.10.0/apps/api/src/modules/agents/core/service.ts#L399),
    [schedule schema](https://github.com/croffasia/itsaplan/blob/v1.10.0/packages/db/src/schema/app.ts#L668),
    [CE dialog](https://github.com/croffasia/itsaplan/blob/v1.10.0/apps/web/src/ce/ScheduleDialog.tsx).
14. **kagent session recovery.** [V] `RevertSession` restores a crashed
    runtime to its last durable snapshot without replaying the interrupted
    turn, returns a session that is not crashed unchanged, and answers
    `FAILED_PRECONDITION` when the runtime cannot be recovered (Session or
    Actor deleted, Actor replaced or retemplated): the client must replace
    the session. Idle expiration deletes a session, so later calls answer
    `NOT_FOUND`. [I] A crashed runtime leaves its task working until the
    revert fails it.
15. **kagent authorizes no Agent per caller.** [V] The v1.0.1 controller
    builds its authorizer from `app.Options.Authorizer`, which its `main`
    leaves nil, so users and ServiceAccounts get `NoopAuthorizer`: any
    authenticated principal may invoke any Agent the controller watches.
    Only actors are confined, to their own session. Session ownership still
    separates principals. ServiceAccount tokens are accepted only once
    `config.server.auth.serviceAccount.authority` is set; kagent then reviews
    them for the fixed audience `kagent-invocation`, and the principal ID is
    `kubernetes:<authority>` with the ServiceAccount UID.

## Credential broker

The reviewer calls `/github/reviewer-*` on the `factory-review-broker` Service in its own eponymous namespace with a separately projected audience. Its Deployment alone mounts the reviewer App key and writes the git tokens of the review bindings and, when `planner.enabled`, the planner binding. Admission lets it write only `github-git` in those namespaces. Each broker checks the App ID from its mounted Secret against its configured identity before minting. Prometheus scrapes both brokers for mint outcomes. Quota and run accounting stay on the author broker.

`projects/factory/broker`, one replica with `Recreate`. It reuses the Codex
OAuth code in `projects/shared/go/tokenbroker`, with the grant Secret prefix
(`factory-broker-grant-`), metric prefix (`factory_broker_`) and refresh
window configured per consumer. No Lease: grant
writes are newer-only and a `refresh_token_reused` answer rereads the Secret
and retries once, using a newer durable grant when available. Repeated reuse
stops further provider calls for that token and exposes `refresh_blocked` in
the grant state metric and admin responses. Valid cached access tokens remain
usable. The operator can await a pending writer or complete a new device login
if the replacement was lost. Storage reads cannot distinguish a lost rotation
from a successful rotation whose writes keep failing, so elapsed time never
promotes this state to `login_required`. Relay failures remain recoverable 503s
without causing the connector to persist a credential block. A newer stored
grant with a different refresh token or a completed device login clears the
reuse state, even after a prolonged persistence failure.

- **Codex relay.** The ModelConfig uses `provider: OpenAI`,
  `openAI.apiFormat: responses`, `openAI.baseUrl` set to the broker's
  Service with `/v1` (a DNS name, not an IP), and `actorJwt.audiences:
  [factory-broker]`. [V] The name carries the cluster domain: Substrate
  resolves actor destinations as absolute names, so `<svc>.<ns>.svc` gets
  NXDOMAIN. [V] kagent binds that origin's `authorization` header
  with prefix `Bearer `; Codex in the actor holds a placeholder that the
  Substrate gateway replaces with a JWT minted for the actor, also over
  cleartext `http`. The broker verifies it against the issuer's discovery
  document and key set: signature (ES256 or RS256), `iss`, `aud`, `exp` and
  `nbf` with 30 s skew, `sub` = `actor/<atespace>/<name>` with the
  `actor.ate.dev` claim, and it rejects `worker-for-actor` tokens. Keys
  refresh every 5 minutes; an unknown `kid` refetches at most every
  30 seconds. The call is logged against the actor, atespace and actor UID
  (the UID can be stale for a recreated actor, Substrate #2208). The relay
  accepts `POST /v1/responses`, `POST /v1/responses/compact` and
  `GET /v1/models` (the last two [I]), and forwards to
  `chatgpt.com/backend-api/codex` with the grant's access token and
  `chatgpt-account-id`, streaming SSE back. That the backend accepts the
  Responses request Codex sends in API-key mode is [I] until the first live
  run. Provider credentials exist only in the broker.
- **Task analysis pins.** The broker routes the verified actor namespace
  to its dispatcher. The dispatcher returns the main commit recorded for
  that actor's active task. A later main commit does not change the pin.
  The coder and reviewer dispatchers own these records. The author broker
  serves the pin relay and the reviewer's bind and read routes, because it
  holds the actor relay and the run database. The review broker gets no new
  route, and the author broker gets no reviewer App material.
  [Delivery scope](https://factory-plan.jomcgi.dev/factory/issue/HOME-727#comment-9802)
- **Claude Code relay (HOME-232).** `broker.claude.enabled` defaults to
  false. When enabled, the broker accepts only `POST /anthropic/v1/messages`
  and `POST /anthropic/v1/messages/count_tokens`. It forwards them to
  `https://api.anthropic.com/v1/messages` and its `count_tokens` endpoint.
  SSE bytes flush as they arrive. The broker adds `Authorization: Bearer`
  with Joe's Claude Code OAuth token and `anthropic-beta: oauth-2025-04-20`.
  It preserves the client's other beta flags, API version and Claude Code
  headers. It drops inbound credentials and cookies, and refuses redirects.

  ```mermaid
  flowchart LR
    C[Claude Code actor] -->|placeholder x-api-key| G[Substrate gateway]
    G -->|actor JWT, audience factory-broker| B[Broker Claude relay]
    P[1Password factory-claude-cvp token] -->|broker-only Secret mount| B
    B -->|OAuth Bearer, Messages API| A[Anthropic]
    A -->|SSE| B
    B -->|SSE| C
  ```

  The chart syncs `k8s-homelab/factory-claude-cvp`, field `token`, into the
  broker namespace. Only the broker mounts it, at
  `/etc/factory-claude-cvp/token`, without `subPath`. Each permitted request
  rereads the file to pick up Secret rotation. The Secret has no Substrate
  injection label or actor binding. This relay supports no API keys, refresh
  flow or quota reading.

  `broker.claude.modelAllowlist` maps verified JWT subjects,
  `actor/<atespace>/<actorName>`, to exact model IDs. An empty map, missing
  actor or unlisted model denies the request with 403 `claude_model_denied`.
  Configure only Claude Code actors; requests also need `User-Agent:
  claude-cli/...` and `x-app: cli`. These client markers do not replace JWT
  verification or the allowlist. kagent's
  [actor name](https://github.com/kagent-dev/kagent/blob/558e3d761d8ed2b0d23bfef1867a9d1915210121/go/core/internal/substrate/client.go#L284)
  is `session-<lowercase-session-ID>`. The key `actor/<atespace>/session-*`
  matches every session actor of that atespace, such as each run of a
  scheduled planner. It is the only wildcard; config validation refuses
  every other `*`. An exact key wins over the wildcard for its subject.
  The existing `actorJwt.allowedAtespaces` restriction also applies.
  JSON bodies are bounded, inspected and re-encoded before forwarding;
  compressed bodies are refused. Limits default to 32 MiB, 64 concurrent
  calls and a five-minute stream idle timeout. The listener's two-minute
  request read timeout also applies.

  Local failures use `factory_error`: `actor_unauthenticated` (401),
  `claude_code_required` or `claude_model_denied` (403),
  `claude_token_unavailable` (503), and `claude_upstream_unreachable` (502).
  An upstream 401 becomes `claude_login_required` (401), without a retry;
  replace the 1Password token. Upstream 429 status, body and `Retry-After`
  pass through. Other upstream errors use `claude_upstream_error`, preserving
  the status; redirects become 502. Logs exclude credentials and bodies.
  The chart renders no Claude configuration, token mount, 1Password item or
  Anthropic egress rule with the [chart default](https://github.com/jomcgi-org/homelab/blob/8588f9335437bac194ee2db3b744600017c59f0a/projects/factory/chart/values.yaml#L234-L235)
  of `broker.claude.enabled: false`. The [homelab deployment values](https://github.com/jomcgi-org/homelab/blob/8588f9335437bac194ee2db3b744600017c59f0a/projects/factory/deploy/values.yaml#L45-L46) set it to `true`.

  **kagent v1.0.1 compatibility: verified in source.** Its
  [Claude compiler](https://github.com/kagent-dev/kagent/blob/558e3d761d8ed2b0d23bfef1867a9d1915210121/go/core/internal/translator/claude/compiler.go#L182)
  accepts `ModelConfig.spec.anthropic.baseUrl` and sets `ANTHROPIC_BASE_URL`.
  An agent profile with `harness: claude` (only `agents.planner`) renders
  that ModelConfig: `provider: Anthropic`, `anthropic.baseUrl` set to the
  broker Service URL ending in `/anthropic`, without `/v1`, and
  `actorJwt.audiences: [factory-broker]`.
  Its [credential target](https://github.com/kagent-dev/kagent/blob/558e3d761d8ed2b0d23bfef1867a9d1915210121/go/core/internal/translator/credentials.go#L259)
  injects the JWT into `x-api-key` without a prefix. The broker verifies that
  header or a Bearer JWT and rejects requests containing both. The sandbox
  holds only the `ANTHROPIC_API_KEY` placeholder. The
  [harness pin](https://github.com/kagent-dev/kagent/blob/558e3d761d8ed2b0d23bfef1867a9d1915210121/go/harness/claude/config/config.go#L25)
  is Claude Code 2.1.285. Its published package confirms the OAuth beta and
  client headers. [V] Live subscription acceptance and Mythos entitlement
  remain untested; this change does not enable the relay or add an audit binding.

  **Verification.** The broker contract uses a local TLS identity provider,
  signed actor JWTs and a fake Anthropic server; it needs no provider credential.
  `TestClaudeCodeSubscriptionRelayThroughBroker` loads the file configuration
  and runs the production builder, verifier and relay listener. It sends the
  harness's `x-api-key` JWT and checks that only the broker's fixture token
  reaches the provider, as OAuth Bearer with the beta header. It checks both
  endpoint paths, actor and model denial, upstream 401/429 and receipt of an
  SSE event while the provider still holds the rest of the response.

  | Contract | Registered test evidence |
  | --- | --- |
  | Configuration through provider request, including credential replacement | `//projects/factory/broker/cmd/broker:broker_test`, `TestClaudeCodeSubscriptionRelayThroughBroker` in [main_test.go](broker/cmd/broker/main_test.go) |
  | JWT authentication and default-deny allowlist | `TestClaudeAuthenticatesAndDefaultsToDeny` and `TestClaudeValidatesModelAndRoutesBeforeUpstream` in [claude_test.go](broker/relay/claude_test.go) |
  | Incremental SSE and upstream 401/429 | `TestClaudeStreamsBeforeCompletion` and `TestClaudeUpstreamErrors` in the same relay test file |
  | Secret isolation and disabled chart default | Claude tests in [chart_test.py](chart/chart_test.py) |

  The relay tests are registered in
  `//projects/factory/broker/relay:relay_test`; PR CI runs the Go targets.
  The chart tests render manifests with Helm. These fixtures establish the
  broker's protocol and credential boundary. A later enabled audit binding
  must check live subscription acceptance and the chosen Mythos model ID.
- **Relay errors** are JSON `{"factory_error": ...}`: `actor_unauthenticated`
  (401); `codex_login_required` (401, for an empty grant or `invalid_grant`);
  `codex_quota_exhausted` (429 with `resets_at`, from the `x-codex-*` headers or a
  `usage_limit_reached` body; a current exhausted window blocks before the
  backend is called). It sends no `Retry-After`: Codex sleeps until that
  deadline, so on 2026-11-16 three turns held coding slots for 12 hours.
  Without it, Codex 0.161.0 fails the turn at once, and the connector pauses
  the grant until `GET /codex/quota` reads usable
  (HOME-127); `codex_grant_unavailable` (503, transient: a failed
  refresh, an unresolved consumed token, a missing grant Secret, or the
  backend refusing a freshly refreshed token); `relay_busy` (503). A backend 401 replaces the token
  once, and concurrent 401s for the same token wait on that one refresh.
  Other backend 429s pass through for Codex to retry. The connector treats
  the login and quota codes as credential and quota failures.
- **Limits.** Request bodies up to 32 MiB read within 2 minutes, at most 64
  requests in flight, and any upstream response silent for 5 minutes is cut.
  Each verified actor subject can hold up to eight slots by default
  (`codex.maxConcurrentRequestsPerActor`). Excess requests receive 429
  `relay_actor_busy` with `Retry-After: 5`. When `codex.allowedModels` is
  non-empty, both response endpoints require a listed JSON model or return
  400 `model_not_allowed`. An empty list permits all models.
  The body watchdog starts at response headers for each attempt. Initial
  and retried 401 drains and 429 inspection each read at most 64 KiB within
  `StreamIdleTimeout` (5 minutes by default), even if bytes keep arriving.
  A timed-out 401 drain still permits the one token refresh and retry;
  two stalled 401 bodies spend at most twice that limit reading bodies,
  plus the separately bounded refresh and response-header waits. A stalled
  429 returns `codex_upstream_unreachable` (502) unless quota exhaustion is
  already known. Other responses reset the idle deadline as bytes arrive,
  so active SSE has no overall time limit. Actor cancellation aborts body
  reads immediately; completion or failure releases the concurrency slot.
  Quota observations are committed off the request path, latest only.
- **Quota reading.** A reading comes from relayed `x-codex-*` headers or
  from `GET chatgpt.com/backend-api/wham/usage`. It expires 30 minutes after
  it arrives, or at its first window reset if that is sooner. Every minute
  the broker checks the stored reading and reads the usage endpoint once it
  has expired, so relayed traffic defers the read. A failed read keeps the
  old reading and retries after 5 minutes; one read runs at a time.
- **Refresh.** One grant, `codex-primary`, from the broker's own device
  login: `POST /admin/codex/login` returns the user code, `GET` reports
  state, `POST /admin/codex/refresh` forces a refresh. These require a
  projected ServiceAccount token (audience `factory-broker`) whose TokenReview
  username is in `tokenReview.adminSubjects`. `broker.operatorServiceAccount`
  creates a ServiceAccount for operators and adds it there; they mint a
  short-lived token for it, and a ValidatingAdmissionPolicy keeps any Pod
  from running as it. The grant refreshes when under
  24 h from expiry or 7 days old, single-flight, written to the Secret
  before use, checked every 10 minutes without traffic. When a refresh fails
  but the stored access token is still valid, the relay keeps serving it and
  the grant state metric reports the failure. The chart pre-creates the
  empty grant Secret: the store only updates it, so a missing Secret is a
  deployment fault (state `missing`, 503) that a login cannot fix. ActorJWT
  leaves no relay key to rotate.
  Once a device code has been exchanged, installing the login waits for any
  active refresh and retries persistence five times with a 10 s deadline per
  attempt. Cancellation of the device flow does not cancel these writes.
  Exhaustion reports `persistence_pending`; POST the login endpoint again to
  save the retained bundle without exchanging the code again. This recovery
  state is in memory and does not survive a broker restart.
- **GitHub.** Installation tokens from the factory GitHub App (key, App ID
  and installation ID mounted from the 1Password Secret). Every 30 minutes
  the broker mints one token per repository binding (`repositories=[repo]`,
  `contents: write`) and writes Secret `github-git` in the binding's
  namespace: key `basic` holds base64 of `x-access-token:<token>`, labelled
  `substrate.ate.dev/injectable: "true"`. The agent's git sends a placeholder
  `Authorization: Basic` header that the gateway replaces for
  `https://github.com`; Substrate's credential provider needs a RoleBinding
  in each binding namespace (step 8). The connector fetches its own token
  from `GET /github/connector-token?repository=<owner/name>` with a
  TokenReview-checked projected token: contents and pull requests write,
  checks and statuses read, and `merge_queues: write` [I]. A token must name
  exactly the repository and exactly the requested permissions (GitHub adds
  `metadata: read`); any other token is revoked and the mint fails. The
  broker only updates a `github-git` Secret labelled
  `app.kubernetes.io/managed-by=factory-broker`. `GET /codex/quota` serves
  `connectorSubjects` and `reviewerSubjects` the stored quota reading:
  `exhausted` (the relay's pre-check without its probe), `resets_at` and
  `received_at`. It never calls the backend.
- **Reviewer App.** `githubReview` configures the reviewer App
  (`jomcgi-factory-review`, "Merge authority") the same way, kept apart from
  the author's: it mints a read-only (`contents: read`) `github-git` Secret
  in each `reviewBindings` namespace, which must not be a coding binding's,
  and serves `GET /github/reviewer-token?repository=` to `reviewerSubjects`
  only, with checks and merge queues write, pull requests, contents and
  statuses read. The reviewer's PR comment needs a separate token with
  `issues: write` and `pull_requests: write`
  (`githubReview.commentPermissions`): GitHub refused a PR conversation
  comment from a token with `issues: write` alone (HTTP 403, 2026-11-15).
  `pull_requests: write` could approve, so that token never leaves the
  broker. `/github/reviewer-comments` (`github.CommentProxy`), for the same
  subjects only, finds the oldest comment
  `githubReview.commentAuthor`, the reviewer's bot login, wrote on a PR
  (reading up to 10,000 comments a page at a time and stopping at the first
  match, so the reviewer makes one request), creates a comment on a pull
  request (an issue number is refused), and edits a comment on a pull
  request that the bot login wrote. Lookup has a five-minute budget in both
  the reviewer and its broker client. The comment write gets a fresh
  30-second budget after lookup. The inline operation checks the PR head,
  submits COMMENT reviews, and replies to and resolves finding threads
  identified by the bot login and a service marker. A refused thread
  operation logs the operation, the thread and GitHub's reasons in the
  broker. GitHub's `FORBIDDEN` answers `403 github_forbidden`: the comment
  token lacks a permission. The reviewer then stops at once. Any other
  failed resolution retries after one minute, doubled each time, and stops
  after six tries for that check; a new check or a restart starts again.
  On 2026-11-29 the live comment token replied to a thread on #8823 but
  could not resolve it (HOME-952): `resolveReviewThread` answered
  `FORBIDDEN: Resource not accessible by integration`. GitHub's reference
  names no permission for that mutation; other projects report that an App
  token resolves a thread only with `contents: write`.
  `githubReview.commentContentsWrite` (chart value
  `reviewer.commentContentsWrite`, default off) adds `contents: write` to
  the comment token and to no other token. The reviewer agent's
  `github-git` token and the check token keep `contents: read`, and the
  config refuses the option under `github` and refuses `contents` in
  `commentPermissions`. Joe approved this wider token on 2026-11-29 in his
  session. With the option on, the review broker's comment token could
  write repository contents. The token stays in the broker, the proxy
  sends no contents request with it, and the merge queue and branch
  protection still guard `main`. Activation has two steps, in order:
  (a) Joe sets the App's Contents permission to "Read and write" and
  accepts it on the org installation; (b) a values PR sets
  `reviewer.commentContentsWrite: true`. Before (a), GitHub refuses a
  token request that asks for `contents: write`, and every reviewer
  comment fails. The proxy serves
  only these comment operations, and runs only when that login is set. An App without those
  permissions fails only the comment, and the check token never gains
  them. `merge_queues: write` alone does not let this token
  enqueue: the first live attempt was refused with `FORBIDDEN` (2026-11-14),
  so the reviewer enqueues nothing ("Merge authority"). With `reviewer.enabled`, the chart mounts the separate App from
  `reviewer.githubApp.itemPath`, derives `reviewBindings` from the review
  namespaces and, when `planner.enabled`, the planner namespace, and admits only `factory-reviewer` in `reviewerSubjects`.
  The config refuses loading both App keys into one process, a writable
  agent token, any reviewer write besides checks and merge queues, a
  comment token writing anything but issues, and a
  subject that is also a connector or admin subject.
- **Listeners.** The relay port admits only Substrate's egress gateway; a
  second port serves the admin endpoints, connector tokens, the connector's
  quota read and metrics, and
  admits the connector and, when enabled, the reviewer, so no actor can reach
  them. Operators use a port-forward. Cilium L7 rules could split one port instead, but Hubble
  would then record each relayed request's actor JWT.
- **RBAC** the chart grants the broker: `create` on `tokenreviews`; in its
  own namespace `get`/`update` on the grant Secret and the quota ConfigMap
  by `resourceNames`; in each binding namespace `create` on Secrets (RBAC
  cannot restrict `create` by name) and `get`/`update` on `github-git` by
  `resourceNames`. A ValidatingAdmissionPolicy closes the `create` gap: the
  broker's ServiceAccount may write only its grant Secret and Opaque
  `github-git` Secrets in binding namespaces, so it cannot mint a
  ServiceAccount token. Its image, like every first-party image, is private
  on GHCR; the chart syncs `k8s-homelab/ghcr-read-permissions` into the
  factory namespace as a pull secret.
- **Metrics** (`factory_broker_*`): grant state and expiry, refresh checks
  and the shared refresh counters, relay requests by outcome and status
  class, actor JWT rejections by reason, GitHub mints by kind, binding and
  outcome, usage endpoint reads by outcome, and the shared quota gauges.
  Labels come only from fixed sets or configuration.

## Identities

The connector sends fixed-field notifications to the in-cluster Discord bridge. See [activation and caller credentials](deploy/notify.md).

**Scheduled planner identity (HOME-40).** `planner.enabled` is false in the
chart's defaults and true in the deploy values (2026-11-25, on Claude Opus 5.5).
When set, the chart renders:

- an itsaplan `cron` schedule `planner-<job>` per `connector.plannerSchedules`
  entry that sets `cron` and `prompt`. The bootstrap Job writes it on the
  `homelab-planner` agent. Its prompt is `factory-planner-schedule:<job>`: it
  only names the job for the connector and never reaches a model. The
  bootstrap pauses, and never deletes, a schedule that leaves the values;
- one kagent Agent (`agents.planner`) in its own namespace, with a read-only
  `github-git` token, no memory or MCP server, no push-guard rewrite and no
  itsaplan or coding key. It runs on Codex, or with `harness: claude` on
  Claude Code through the broker's Claude relay. Claude needs
  `broker.claude.enabled` and a digest-pinned Claude `planner.harnessImage`;
  the render fails without them;
- the connector's `planner` config (agent key, key file, Agent, run timeout),
  and the planner's key file beside the agents' in the connector's key volume.

```mermaid
flowchart LR
  B[bootstrap Job] -->|cron schedule planner-job| I[itsaplan]
  I -->|run, trigger schedule| C[connector]
  C -->|fixed prompt from main, fresh session| P[planner Agent]
  R[review broker: reviewer App contents read] -->|github-git| P
```

**Why.** The planner's token comes from the reviewer App's existing agent
permission (`contents: read`), through a review broker binding for the planner
namespace, so no App permission changes. The author broker has no planner
binding and only relays the planner's model calls. The planner calls no broker
endpoint, so the review broker admits only the reviewer. The itsaplan `homelab-planner` agent
is `readOnly` (work items read) with no triggers; a cron schedule needs
neither, because `runnerScope: team` lets the admin schedule it
(`isTriggerableBy`). The `/projects/<key>/agent-schedules` routes exist on the
live instance (HOME, 2026-11-24: HTTP 200, no schedules yet), so finding 13's
core schedules need no Pro. A schedule below the workspace's
`minScheduleIntervalSeconds` is refused by itsaplan and stops the bootstrap.
To turn it on: add the namespace to `kagent.rbac.namespaces` and to Substrate's
`credentialProvider.namespacePolicies`, set `planner.enabled`, and give each
job a `cron` and `prompt`. A Claude planner also needs its model in the
broker's `claude.modelAllowlist`. Each run starts a fresh session, so the entry
is the wildcard `actor/<planner atespace>/session-*` (#8690). The deploy values
run a Codex planner on `gpt-6.2-astra` (2026-12-01), so they list no planner
entry, and run a `smoke` job that fires once (cron `0 14 26 11 *`) with ceiling backlog.
HOME-40 closes when that run passes; the smoke entry is then removed.

### Factory front page

`factory.jomcgi.dev` shows Needs you, In flight, Shipped recently, then the
tool links (#7959). The connector serves `GET /status` on port 8082, separate
from metrics. Needs you lists Joe's tasks: open (backlog, unstarted or started,
not archived) issues assigned to `@joe` with no delegate, such as HOME-20 to
HOME-23. Agents never pick these up; delegating one is an explicit handoff, and
the page's reads start no runs. Joe's member ID comes from each bound project's
scaffold on every refresh. In flight is the store's active, blocked, review and
merging work items, and Shipped recently its ten latest merges. One itsaplan
list per project reads the 500 latest updated titles, including archived
issues. These list reads run alongside GitHub with a two-second deadline.
The connector looks up displayed issues outside a returned list by ID.
Concurrent GitHub batches across bindings read checks, the reviewer check
(or review decision) and queue state. No issue bodies, check output,
transcripts or tokens enter the response.

The itsaplan contract is pinned to v1.10.0 commit `6c7c2fe2`: the
[project route](https://github.com/croffasia/itsaplan/blob/6c7c2fe2cb9d810d29c68e054de25876b47434f8/apps/api/src/modules/projects/index.ts#L143)
returns assignees with `userId`, nullable `username` and `kind`, and the
[issue listing](https://github.com/croffasia/itsaplan/blob/6c7c2fe2cb9d810d29c68e054de25876b47434f8/apps/api/src/modules/issues/index.ts#L462)
filters by `assigneeUserId` (at most 500) but not by a null delegate, which the
connector checks. Without a member `joe`, `needsYou` is null and only Needs you
shows as unavailable. On 2026-11-16 HOME's assignees included `joe` (`member`).

Needs you entries with a valid `## Choices` section carry a `choices` array
of labels in display order. The first is recommended. The parser follows
CommonMark fenced code, indented code and HTML block starts, and it rejects
choice lines that do not start at column 0. A section that CommonMark still
renders differently from a flat top-level numbered list, such as a tag line
right after a thematic break or setext underline, is a known gap that
HOME-644 owns
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-439#comment-7511)). On the same port,
`POST /decide` accepts `{"key":"HOME-42","choice":1}` with a one-based choice
number. Send the status item's `choiceRevision` in double quotes in the
`If-Match` header. An edited or reordered list returns 409. This endpoint
is staged. HOME-440 wires the front page and HOME-441 wires the Discord bridge,
including their token mounts and submission clients. Both callers require
projected ServiceAccount tokens with audience `factory-decide` and subjects
`system:serviceaccount:factory-landing:factory-landing` and
`system:serviceaccount:factory-discord:discord-bridge`. The connector reads
the current choices and the previous delegate, signs in as `joesessions`,
comments and restores the delegate. A successful pick returns 204.

**Why the revision check has a gap.** itsaplan comment and PATCH writes take
no revision precondition. The connector reads the issue again right before
each write, and a pick from an edited list replaces an older decision comment.
An edit that lands between that read and the write can still apply a pick to
the edited list. Joe accepted this gap
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-439#comment-7031)).

Status polling starts after writer acquisition. Every request, retries
included, checks the writer epoch, commits a `status_read` attempt, checks the
epoch again and only then reads with `X-Request-ID`. If an epoch check or the
journal write fails, nothing is sent. The message ID hashes method, URL and
query; retries and takeover keep it and count attempts. HTTP/1 without
connection reuse prevents unjournaled retries. TLS offers only `http/1.1`:
when the client also offered `h2`, GitHub chose HTTP/2 and closed each
HTTP/1.1 read, so `/status` returned 503 from its rollout in #7973 until
HOME-317. Writer loss cancels status and dispatch together.

A GraphQL query reads at most 25 PRs (75 connections, one
[point](https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api#predicting-the-point-value-of-a-query)),
at most four per refresh with one auth retry each: at most 960 of the
5,000 points per hour. An over-budget refresh fails closed. The snapshot
refreshes every 30 seconds (20-second deadline, eight concurrent reads, at
most 100 live items and ten merges) and expires after 30 seconds. Above 100
live items, it shows the latest 100 admissions and the exact total. A truncated
upstream listing, a failed refresh or a stopped poller clears it, and
`/status` returns 503. Each failed refresh logs `status refresh failed` with
its stage (`needs_you`, `work_items`, `github_budget`, `github`, `titles` or
`other`) and a timeout flag, but no upstream error text. Visitors trigger no
upstream reads; the credential-free landing server proxies only this snapshot,
with a two-second timeout.

**Why.** The connector already has the store and coordinator read access. The
factory chart owns the connector Service and its ingress policy. The edge's
sign-in and route stay unchanged.

### Authentication

The factory edge checks operator membership on every protected browser request.
The gateway-wide SecurityPolicy covers the landing page, Argo CD, itsaplan and
Grafana. The kagent HTTPRoute has its own SecurityPolicy because it also forwards
the access token. Both policies verify the ID token against the factory-edge
issuer and audience and allow the request only when the token’s `groups` array
contains `authentik Admins`, the group bound to the Authentik application.
That group is the operators group the edge requires
([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-291#comment-3907)).
A signed-in user whose token lacks that membership receives HTTP 403 at Envoy.

The HOME-291 integration test installs the production HTTPRoutes in kind with
an echo service behind each route. Its issuer signs tokens for both an operator
and an applicant so the gateway makes the authorization decision in both cases.
For each of the five application hosts, the test completes the OAuth callback,
sends the resulting session cookies on a fresh request to `/`, and requires the
operator to receive HTTP 200 from the backend and the applicant to receive
HTTP 403. The kagent backend must also receive the operator’s bearer token.
The PR runner's kernel has no key sysctls, so the test skips there; HOME-421
runs it in CI, and a live check after rollout covers the five hosts
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-291#comment-4159)).
[Session assertions](../home-cluster/platform/edge/tests/oidc/session.py) ·
[Route and backend setup](../home-cluster/platform/edge/tests/oidc/run.sh)

| Who | How |
| --- | --- |
| Humans to itsaplan | Edge OIDC, then itsaplan's own OIDC client `factory-itsaplan` in Authentik; invite-only registration; a break-glass admin with a generated password |
| Humans to kagent | Edge OIDC forwards the access token to kagent in trusted-proxy mode. Session ownership limits each user to their own sessions |
| Connector to kagent | Projected ServiceAccount token (audience `kagent-invocation`) of the kept ServiceAccount `factory/factory-connector`, reviewed by kagent with TokenReview; principal `kubernetes:<authority>` and the ServiceAccount UID (finding 15) |
| Connector to itsaplan | A coordinator external agent for comments, human-gate issues, run lookups and moving merged issues to Done (`work_items` create, read and edit, `ai_agents read` in each bound project); the coding agent's key claims runs |
| Connector and agents to GitHub | Broker-minted App tokens, one repository per binding. The connector fetches its token with a projected ServiceAccount token (audience `factory-broker`, subject in the broker's `connectorSubjects`) and caches it until 15 minutes before expiry; a GitHub 401 refetches once |
| Independent review | During bootstrap, local review agents approving as a trusted reviewer (`jomcgi`); afterwards the reviewer App's required `factory review` check ("Merge authority") |
| Workloads | Substrate pod certificates and actor SPIFFE IDs; no SPIRE |

## Merge authority

The factory author App writes the change, the reviewer App reports a verdict
on the commit, the connector enqueues the factory PR, and GitHub merges it.
The rules for authorizing delivery and interpreting a review live in
[AGENTS.md](../../AGENTS.md#merge-authority) and [REVIEW.md](../../REVIEW.md).

```mermaid
flowchart LR
  author["Author App (repository write)"] -->|push branch and open PR| pr["PR head and untrusted diff"]
  pr -->|read only| reviewer["Reviewer App (checks write)"]
  reviewer -->|factory review| checks["GitHub required checks"]
  ci["CI"] -->|pr-checks| checks
  checks -->|head passes| connector["Connector (author App credential)"]
  connector -->|enqueue factory PR| queue["GitHub merge queue"]
  queue -->|test merge group| checks
  checks -->|group passes| queue
  queue -->|merge| main["main"]
```

The connector opens the PR as `jomcgi-factory[bot]` on the issue branch
in the bound repository. The independent reviewer polls every open PR
targeting `main`. It reads the review rules from `main` and treats the
PR as untrusted input. The review agent reports findings. The service
computes the verdict and publishes it as `jomcgi-factory-review`.
The PR comment explains the check. Ruleset 9180009 requires the check
from reviewer App 5758326 alongside `pr-checks`.
[Required-check decision](https://github.com/jomcgi-org/homelab/issues/7817#issuecomment-6882698416)

The reviewer emits `factory.review_transition` for check start, reattachment
and terminal verdict. Both this event and the connector's
`factory.pr_head_delivery` event carry the repository, PR number and head SHA.
The delivery event identifies the native run whose turn the connector synced
to that head. The exporters batch spans outside check and delivery processing.

- **Review order (HOME-220).** Running reviews retain their slots. The poller
  reattaches in-progress checks before starting new reviews. Verified itsaplan
  issue priority orders new starts from urgent to low. The poller reads the
  current issue priority after restart. A failed priority read uses the
  fallback rank and marks the queue observation partial. Within one issue
  rank and `enqueueAuthors` priority, the longest eligible wait goes first
  across polls. For repository and fork heads, GitHub's latest ref activity
  dates the current SHA. PR creation, readiness, skip-label removal,
  reopening and base changes bound that age. If history is incomplete, the
  reviewer uses its first observation of the eligible head. When a
  shared-head hold clears, the remaining PR starts a fresh wait.
  Git commit dates and PR `UpdatedAt` do not set queue order. Observation is
  recorded before check and recovery reads, even while slots are full, and
  kept while history reads retry.
  The reviewer caches ref arrival and refreshes readiness before ordering
  starts. A failed readiness read falls back to observation time, bounded
  by the latest known readiness transition. A changed head or a successful
  start resets the wait. A completed review needing another pass joins
  at its new observation. PR number breaks equal arrival times.
  This prevents later updates from repeatedly overtaking an untouched head
  ([HOME-220](https://factory-plan.jomcgi.dev/factory/issue/HOME-220)).
  `TestWaitingHeadStartsBeforeUpdatedPRs` holds all three slots across three
  ticks of later PR updates and pushes, then checks that the oldest waiting
  head gets the first free slot. It also covers metadata changes on the
  waiting PR and failed check reads. `TestPrioritizeUsesHeadWaitWithinAuthorPriority`
  checks the author override. `TestHeadArrivalOrdersSamePollAndSurvivesRestart`
  checks head arrival order within one poll and after a restart, including a
  new PR opened from an old branch. `TestEligibilityTransitionStartsANewWaitAcrossRestart`
  covers draft readiness and skip removal, including during downtime;
  `TestOlderForkFirstListedLaterStartsBeforeRepositoryHead` covers a later
  poll that discovers an older eligible fork head. `TestReattachmentsKeepOrderBeforeWaitingHeads`
  checks the order of resumed reviews before new starts.

- **Unchanged-tree reuse.** With `reviewer.reuseUnchangedTree`, a head that
  holds the git tree of the PR's last reviewed head sends no code review
  task. It keeps that head's blocking findings and verdict
  (`reviewer/review/reuse.go`). The reviewer compares commit trees and merge
  bases through the GitHub API, and a digest of what the code review also
  read: the binding and its runtime with the Agent system prompt, the kagent
  Agent revision that serves that prompt, the reviewer's own prompt version
  (`reviewPromptVersion`) and a fingerprint of its task text, the PR title
  and description, the trusted comments and the rules. The saved State holds
  that digest as `basis`. Anything that differs, is unreadable or is missing
  (a State from before this change) gives the head a full review. A new agent
  prompt or reviewer image therefore gets a full review. So does an earlier
  blocking finding that needs evidence or a hold, a commit message that
  answers a finding or names an Activation, and a retry attempt. The
  reviewer still checks again the goal check, the human gate and approval,
  labels, the issue and Semgrep evidence, CI and Joe's decisions for the
  head. A decision clears a finding only after the agent reads Joe's comment
  and links it (REVIEW.md "Clearing a finding without a fix"), so a new or
  edited trusted comment changes the digest and the head is reviewed in
  full. A pass that rests on a decision carries to later reused heads, and
  the decision is revalidated each poll. The check summary says that no
  review task ran. `factory_reviewer_review_sessions_total{path="reused"}`
  counts these heads. The effort of a review is set per kagent Agent by its
  ModelConfig URL (`/effort/<level>`), so a smaller effort for a small
  interdiff needs a second Agent and is not built.
  ([Decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-800#comment-10837): Joe chose cheaper re-reviews in his session on
  2026-11-22, after the reviewer made 71% of Codex calls over 26 hours.)

For issue-backed reviews, the service verifies the provenance of decision
evidence. Only the goal assessment receives private issue text. Its public
result uses fixed wording. The connector owns feedback to the delivery
owner on the private issue.
[Evidence decision](https://github.com/jomcgi-org/homelab/pull/8116#issuecomment-6930546469),
[issue record](https://factory-plan.jomcgi.dev/factory/issue/HOME-58#comment-1047),
[public output decision](https://github.com/jomcgi-org/homelab/pull/8116#issuecomment-6931275436),
[private feedback decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-251#comment-2324)

Goal blockers may clear, by Joe's rule
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-157#comment-3904)). The reviewer withdraws an earlier
goal finding when the PR names a different issue, or when the issue's
counted "Done when" list no longer reaches the finding's criterion
(`goalWithdrawn` in `reviewer/review/goal.go`). The withdrawal note is
fixed service text that names the issue keys and criterion number only.
The criteria counter handles a plain numbered or bulleted Done when list.
Unusual Markdown counts nothing, so it withdraws nothing and main's rules
apply. HOME-416 covers plain lists only, and HOME-436 owns unusual Markdown
and full CommonMark parsing
([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-416#comment-4353)).

The reviewer stores private goal replies on the `factory-reviewer-goal-audit`
PVC for 14 days from first receipt. After rollback, keep the PVC, the hourly
cleanup CronJob and its NetworkPolicy. To retire them, wait until the last
audit write is at least 14 days old, then confirm that a cleanup run has
completed successfully before deleting all three resources.

The connector sends actionable findings to the coder for revision. When
only human approval is outstanding, it waits. The reviewer checks Joe's
approval against the current head and applies the authorship waiver as
specified in [REVIEW.md](../../REVIEW.md#joe-decides).
[Human gate decision](https://github.com/jomcgi-org/homelab/issues/7817#issuecomment-6878730211),
[gate scope](https://github.com/jomcgi-org/homelab/issues/7817#issuecomment-6884458635),
[authorship decision](https://github.com/jomcgi-org/homelab/issues/7817#issuecomment-6891640540),
[waiver scope](https://github.com/jomcgi-org/homelab/issues/8049)

A binding with `authorApproved` passes a new head with no model review when
the PR meets the authorship waiver: the author and every pusher are in
`humanApprovers`, the head is in the base repository, and no hold applies
(a `human` or `needs-human` label, a shared head, restart recovery, a skip
label). Any other PR gets the full review, and so does any read error. The
check is a pass titled "Review skipped: author approves", and no task runs.
Joe chose this on 2026-11-24 because his sessions review these PRs first, so
the reviewer spends tokens on other PRs. Semgrep evidence turns it off.

A binding with `reviewAuthors` reviews only PRs by those logins. Another
author's PR gets no check and no task, like a skip label, and cannot merge
because `factory review` is a required check. A binding with
`reviewAfterChecks` starts a new model review only once every required check
has passed on the head. A head that fails CI gets no review, and the connector
sends the failure to the coder. A head that has a verdict or a running review
is not held. Joe chose both on 2026-11-24 to spend review tokens only on the
named actors' green heads.

The saved review state keeps every blocking and model gate finding with
its full ID and severity, and shortens descriptive text first. A failed
history read blocks and retries on the next poll. State that overflowed
blocks the check until a replay of its task recovers the findings. Lost or
unreadable history (an expired task with a lossy record, a truncated
timeline, too many heads, an ambiguous, foreign or undecodable record)
keeps the check blocked and carries every known finding. No review or
approval clears it; open a new PR from commits no review has seen, such
as a rebase or squash onto main (#8009).

The connector checks for holds before enqueue. Other authors can request
auto-merge on their own PRs. The reviewer checks the queued head again
when reporting on the merge group. If the head loses its passing verdict,
the reviewer fails the group on its next poll and the queue drops it.
The organization-admin bypass covers Joe's emergency access and the chart
version write-back.

## Direction

| Direction | Tracks | State |
| --- | --- | --- |
| Let Joe triage from Discord or start urgent work on reserved capacity. | [HOME-314](https://factory-plan.jomcgi.dev/factory/issue/HOME-314) | step 1 enabled in [homelab values](https://github.com/jomcgi-org/homelab/blob/8588f9335437bac194ee2db3b744600017c59f0a/projects/factory/deploy/values.yaml#L479-L480) (`discord.operator.enabled: true`) |
| Deliver private goal-assessment reasons to the delivery owner. | [HOME-251](https://factory-plan.jomcgi.dev/factory/issue/HOME-251) | private reasons enabled in [homelab values](https://github.com/jomcgi-org/homelab/blob/8588f9335437bac194ee2db3b744600017c59f0a/projects/factory/deploy/values.yaml#L403-L404) (`reviewer.goalReasons.enabled: true`) |
| Verify the factory App author when adopting a PR. | [#7920](https://github.com/jomcgi-org/homelab/issues/7920) | live |
| Remove third-party Apps from the merge trust path. | [#7921](https://github.com/jomcgi-org/homelab/issues/7921) | designed |
| Move CI and the registry into the cluster and scope the chart write-back identity. | [#7922](https://github.com/jomcgi-org/homelab/issues/7922) | designed |
| Give each Discord server its own persistent Hermes agent with server-locked memory ([design](discord/server-agents.md)). | [HOME-905](https://factory-plan.jomcgi.dev/factory/issue/HOME-905) | designed |
| Isolate fork PRs. Agents preview pages locally (HOME-877), so no public preview host is planned. | [#7923](https://github.com/jomcgi-org/homelab/issues/7923) | designed |

### Discord operator session

Joe chooses the outcome of a conversation in a dedicated operator session.
Each thread under a configured parent channel (`discord.operator.channels`) is
one session: one kagent session on the `bosun-operator` Agent, kept across
turns. Before assembling any agent input, the Discord bridge checks the
author’s Discord user ID against Joe’s configured ID. It builds context solely
from Joe’s own messages in that session, excluding bot and webhook events,
forwarded messages, reply previews, shared channel history and Bosun’s channel
memory. This session-specific exception to HOME-162 rules 1 and 4 leaves the
public Bosun path unchanged.

```mermaid
flowchart LR
  m["message in the operator server"] --> p{"channel placed?"}
  p -->|no| r["hold; read the parent channel once"] --> p
  p -->|"thread under an operator channel"| j{"Joe's own message?"}
  p -->|"other channel"| pub["public Bosun path"]
  j -->|no| x["drop: no ingest, no turn"]
  j -->|yes| s["thread session: no recall, no retain"]
```

- **Identity.** Joe’s ID is field `operator-user-id` of the bot’s 1Password
  item, mounted as an optional file, so the public repository does not hold
  it. Without the field the operator channels stay closed.
- **Session.** The session’s request ID derives from the thread ID, so a
  restarted bridge finds the same session. A deleted session moves the thread
  to the next generation. A session with no turn gets Joe’s earlier messages
  in the thread, under the same author rules.
- **Model.** The Agent has its own namespace and atespace, which the broker
  admits; the public Bosun atespace stays out. It runs Codex through the
  broker relay at `discord.operator.baseUrl`. The relay serves one grant
  (`broker.grant`) today. The secondary account needs HOME-328’s second
  grant; set `baseUrl` to its relay when it exists.

- **Triage.** Summarize the conversation into a homelab Backlog ticket, leave
  it unassigned and return its link. Filing it ends triage without a worker run.
- **Do it now.** Joe’s explicit request authorizes dispatch without an MFA
  confirmation. Create a trackable issue and put it at the top of the pending
  queue. Reserve at least one execution slot for Discord so ordinary
  `homelab-codex` work cannot consume it. If the reserved worker is busy,
  the urgent request waits for the next available reserved slot. The run
  follows the factory’s usual PR and review path.

One proposed way to reserve capacity is a second itsaplan agent user such as
`homelab-codex-now` in the homelab binding, with connector concurrency one
and one additional Codex worker. The reservation is decided. The identity
and worker layout remain open.

Implementation sequence, one PR per step:

1. Add the operator session to the bridge, bind it to the HOME-328 secondary
   grant and test author filtering across live messages and restored context.
2. Add triage filing and return the issue link. Verify that submitting the
   same Discord event twice creates one Backlog ticket and dispatches zero runs.
3. Select and provision the reserved capacity in the binding and connector.
   Test that a saturated ordinary queue leaves one slot available for Discord.
4. Wire “do it now” to priority dispatch and return the issue link. Exercise
   immediate dispatch, a busy reserved slot and event redelivery end to end.

## Delivery plan

Each step is its own PR with live evidence recorded on #7817.

1. This document.
2. Align Substrate with kagent: fork charts and images, preview gates,
   credential provider, egress CA, router and owner entries.
3. Garage (three replicas) and the factory CNPG cluster.
4. Move the Codex OAuth provider out of EmberVM's `internal/`.
5. Chart scaffold with kagent.
6. itsaplan.
7. Credential broker.
8. The homelab repository binding; proves credentials never reach the
   workspace.
9. Connector dispatch.
10. Connector delivery: PRs, review, revision, merge.
11. Reviewer and ruleset.
12. Telemetry for delivery metrics.
13. Install, upgrade and restore runbook.

## Inputs from Joe

- **Codex.** Which ChatGPT account, device-code login enabled, the broker's
  own login, the model, and acceptance of OpenAI's public-repository
  guidance (or an API key instead).
- **GitHub App** `jomcgi-factory` (App ID 5757158) in jomcgi-org: Contents
  and Pull requests read/write, Merge queues read/write [I], Checks, Commit
  statuses and Metadata read; installed on `jomcgi-org/homelab`. 1Password
  item `k8s-homelab/factory-gh-app`, an SSH Key item: its `private key`
  field reaches the Secret as `private-key`, beside text fields `app-id` and
  `installation-id`. Created 2026-11-14.
- **Reviewer.** The reviewer App `jomcgi-factory-review` posts the required
  check. Its 1Password item is `k8s-homelab/factory-review-gh-app`. Joe
  granted issues and pull requests write for PR comments and inline findings.
  [Permission decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-73#comment-474)
  On 2026-11-29 he approved Contents write for the comment token so it can
  resolve review threads; the App still holds Contents read until he
  raises it (HOME-952, "Reviewer App" above).
  Joe requests auto-merge for his own PRs. The connector enqueues factory
  PRs as described under [Merge authority](#merge-authority).
- **Third-party Apps.** Remove or reduce Apps with write access that are not
  the factory's (Polylane, the Codex connector, Semgrep, Claude), and remove
  `administration` from BuildBuddy, which posts `pr-checks` until in-cluster
  CI replaces it.
- **1Password, later.** `k8s-homelab/factory-itsaplan` (`BETTER_AUTH_SECRET`,
  `APP_ENCRYPTION_KEY`) and `k8s-homelab/factory-itsaplan-admin` once
  Postgres has off-site backups; until then both are generated in the
  cluster ("itsaplan").
- **itsaplan invites.** The address each person signs in with, invited by
  the break-glass admin before their first OIDC sign-in.
- **Hostnames.** `factory.jomcgi.dev` stays the private entry point and links
  to `factory-plan.jomcgi.dev` (itsaplan) and `factory-agents.jomcgi.dev`
  (kagent).

Everything except live Codex runs, agent pushes and required review can be
built and trialled before these arrive.
