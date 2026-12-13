# Factory v2 architecture: Temporal and direct Agent Substrate

This document specifies a designed replacement for the `kagent` execution layer and custom reconcilers in `projects/factory/`.
The design uses self-hosted Temporal, direct Agent Substrate (`ate.dev`) actors, native CLI session resume, and keyed `itsaplan` upserts.
Hot coding and review workloads run on KVM seed-and-fork pools; rare, scheduled, and chat workloads run on scale-to-zero Systrap pools using the same outbound turn protocol.
All new v2 components and controls below are `designed`; existing controls keep their recorded states in [INVARIANTS.yaml](INVARIANTS.yaml) until promoted by tests.

## Topology and trust boundaries

```mermaid
flowchart LR
  GH["GitHub (untrusted)"] -- "HMAC webhook" --> RCV["github-receiver"]
  RCV -- "mTLS SignalWithStart" --> TS["Temporal<br/>(mTLS + Authorizer)"]
  ITSA["itsaplan (trusted)"] -- "keyed upserts" --> APP["Apply workers<br/>(author | review | intsec)"]
  TS -- "workflow & run tasks" --> RUN["Runner workers<br/>(author | review | intsec)"]
  TS -- "apply tasks" --> APP
  RUN -- "gRPC CreateActor / Egress / Resume" --> ATE["ate-api-server"]
  RUN -- "grant lifecycle" --> ART["factory-artifacts<br/>(+ artifacts-intsec)"]
  ATE -- "KVM fork or Systrap" --> POOL["ATE worker pools<br/>(untrusted, 0 creds)"]
  POOL -- "outbound Actor JWT" --> ART
  POOL -- "outbound Actor JWT" --> BRK["factory-broker"]
  APP -- "mTLS + Basic (.svc)" --> PG["factory-push-guard"]
  PG -- "force-with-lease" --> GH
```

| Component | Role | Code | Pin | Untrusted input | Credentials held |
| --- | --- | --- | --- | --- | --- |
| `temporal-server` | Compiled Bazel Go wrapper around `temporal.NewServer` with SPIFFE mTLS `ClaimMapper` and namespace `Authorizer` (`factory` and `factory-intsec`, `designed`) | `v2/temporal-server/` (planned under `projects/factory/`) | Built from repo | Compact workflow IDs and receipts (`<= 16 KiB`) | Dedicated `temporal-db` CNPG logins |
| `factory-github-receiver` | Validates GitHub webhooks, stores receipts, wakes Temporal (`live` receiver, `designed` Temporal bridge) | `projects/factory/connector/cmd/github-receiver/` | Built from repo | GitHub webhook bodies | Webhook HMAC secret, `factory_v2` DB login, Temporal mTLS cert |
| `itsaplan` | Initiatives, boards, human decisions, and keyed upserts (`live` base, `designed` new routes) | `projects/factory/chart/files/itsaplan/factory.ts` | `1.13.0` | Issue and comment text | DB, S3, and OIDC secrets |
| `factory-artifacts` | Durable grants (RLS non-INTSEC), task pins, Garage `factory-bundles` proxy, live SSE event fan-out, HPA pending-demand exporter, and allowlisted OTLP relay (`designed`) | `v2/artifacts/` (planned under `projects/factory/`) | Built from repo | Non-INTSEC sandbox uploads | Garage `factory-bundles` key, `factory_v2_artifacts` RLS DB login |
| `factory-artifacts-intsec` | Dedicated INTSEC instance of `factory-artifacts` (RLS `factory-intsec` only), HPA pending-demand exporter, zero OTLP relay, zero `HOME` bucket access (`designed`) | `v2/artifacts/` (planned under `projects/factory/`) | Built from repo | `factory-intsec` sandbox uploads only | Garage `factory-intsec-bundles` key, `factory_v2_intsec` RLS DB login |
| `author-runner` | Polls `factory` workflows, exports HPA actor/spare census, and drives `coder`, `planner`, `fable`, `arbiter`, `memory-audit`, `tool-guidance`, and `storyboard-agent` (`designed`) | `v2/worker/` (planned under `projects/factory/`) | Built from repo | Compact turn status rows | Projected SA JWT (`api.ate-system.svc`), Temporal mTLS cert, `factory-artifacts` mTLS/SA auth |
| `reviewer-runner` | Polls review workflows, exports review HPA actor/spare census, and drives `factory-r-homelab-review` only (`designed`) | `v2/worker/` (planned under `projects/factory/`) | Built from repo | Compact turn status rows | Projected SA JWT (`api.ate-system.svc`), Temporal mTLS cert, `factory-artifacts` auth |
| `intsec-runner` | Runs in Temporal namespace `factory-intsec`, exports INTSEC HPA actor/spare census, and drives `factory-intsec` only (`designed`) | `v2/worker/` (planned under `projects/factory/`) | Built from repo | Compact turn status rows | Projected SA JWT (`api.ate-system.svc`), INTSEC Temporal mTLS cert, `factory-artifacts-intsec` auth |
| `author-apply` | Verifies and pushes `patch.bundle` via `factory-push-guard`, manages PRs, enqueues heads, writes `itsaplan` (`designed`) | `v2/worker/` (planned under `projects/factory/`) | Built from repo | Frozen bundles in `factory-bundles` | Projected SA JWT (`factory-broker`), `podidentity.podcert.ate.dev` cert for `push-guard`, `itsaplan` keys, Argo CD read token, Bosun `/notify` secret |
| `review-apply` | Verifies reviewer bundles, runs `model-verifier` sidecar and Semgrep checks, publishes checks (`designed`) | `v2/worker/` (planned under `projects/factory/`) | Built from repo | Frozen bundles and GitHub PR metadata | Projected SA JWT (`factory-review-broker`), Semgrep API key (`HOME-121-1`), `itsaplan` read-only key |
| `intsec-apply` | Publishes INTSEC findings and neutral `security`-labeled `HOME` issues (`designed`) | `v2/worker/` (planned under `projects/factory/`) | Built from repo | Frozen bundles in `factory-intsec-bundles` | `itsaplan` INTSEC keys, Semgrep and Dependabot triage tokens |
| `factory-broker` | Relays Codex and Claude calls, mints Author App tokens, enforces `FACT-12` limits (`live`, `designed` UID grants) | `projects/factory/broker/` | Built from repo | Actor model requests | Codex grant, Claude credential, Author GitHub App key |
| `factory-review-broker` | Mints Reviewer App tokens and hosts `CommentProxy` in namespace `factory-review-broker` (`live`, `HOME-294-1`) | `projects/factory/broker/` | Built from repo | Calls from `review-apply` | Reviewer GitHub App key |
| `factory-push-guard` | Scans newly reachable blobs against the private Mandoline index before forwarding pushes (`live`, `FACT-15`) | `projects/factory/push-guard/` | Built from repo | Git packfiles from `author-apply` | Private Mandoline index PVC, mTLS CA |
| ATE `WorkerPool`s | Hot KVM fork pools (`coder`, `reviewer`) plus scale-to-zero Systrap pools for all other roles (`designed`) | `projects/home-cluster/platform/substrate/gvisor-fork/` | Pinned digest | Untrusted repo, tool, and model execution | None (`FACT-1`, `FACT-2`) |

### Authority, Temporal auth, and `INTSEC` isolation

One compiled Go worker binary serves all six worker roles through role-scoped configuration (`designed`).
Workflow polling and actor-control activities stay co-located inside each trust domain; privileged `Apply` workers run as separate Deployments with distinct ServiceAccounts.

- **Compiled Temporal server with SPIFFE mTLS `ClaimMapper` and `Authorizer` (`designed`, Slice 1):** Stock `temporalio/server` images do not load custom Go `ClaimMapper` or `Authorizer` plugins from config and ship with a no-op authorizer. Build a small Bazel Go entrypoint (~80 lines under `v2/temporal-server/` in `projects/factory/`) wrapping `go.temporal.io/server/temporal.NewServer` with a SPIFFE-URI `ClaimMapper` and namespace `Authorizer` over `podidentity.podcert.ate.dev` client certificates. Bind exact SPIFFE IDs to each namespace: `factory` admits only `factory-github-receiver`, `author-runner`, `reviewer-runner`, `author-apply`, `review-apply`, and `t3-ate-bridge`; `factory-intsec` admits only `intsec-runner` and `intsec-apply`. Reject unauthenticated or cross-namespace RPCs before execution.
- **Dedicated `factory-artifacts-intsec` and Postgres RLS (`designed`):** Deploy a second instance of `factory-artifacts` with its own Deployment, ServiceAccount, CiliumNetworkPolicy, and `factory-intsec-bundles` Garage key only. Disable OTLP trace/span relay on `factory-artifacts-intsec` (emit aggregate Prometheus counters only) so `INTSEC` sandboxes cannot leak finding text into shared Tempo or Grafana. Enforce Postgres Row-Level Security (RLS) on `factory_v2.turn_grant` (mirroring `bosun_reader` in `projects/factory/db/resources/cluster.yaml`) so `factory_v2_artifacts` sees only `atespace != 'factory-intsec'` rows and `factory_v2_intsec` sees only `atespace = 'factory-intsec'` rows.
- **Internal auth (`PLAT-9`):** Runners and `factory-broker` authenticate to `factory-artifacts` and `factory-artifacts-intsec` using projected Kubernetes ServiceAccount JWTs verified via `TokenReview` (or `podidentity.podcert.ate.dev` mTLS), with explicit CiliumNetworkPolicy source selectors.
- **Network and broker plumbing:**
  - Add Cilium egress from `atenet-egress` to `factory-artifacts` and `factory-artifacts-intsec` (plain HTTP on port `8080`, matching `factory-broker`, or HTTPS with an explicit `servicedns.podcert.ate.dev` trust route in `atenet-egress-config.yaml`).
  - Update `FACT-6` (`broker-network-policy.yaml`) and `factory-broker` `TokenReview` allowlists to admit `author-apply` and `review-apply`. Give `factory-broker` zero direct `UPDATE` rights on `factory_v2.turn_grant`; expose `FACT-12` lookup, atomic reservation, and settlement exclusively via narrow `SECURITY DEFINER` Postgres functions (mirroring `factory_broker_accounting`) covering both non-INTSEC and `factory-intsec` actors without exposing `input_keys` or `output_prefix` to mutation.
  - Keep `factory-run` (`code-runner` MCP) in `atenetRouter.ingressAllowedSPIFFEIDs` as the sole non-owner router ingress caller; v2 actors call `factory-run` over `atenet-egress` with `aud: factory-run` unchanged.
- **Retiring `PLAT-5`:** No runtime factory pod holds Substrate global owner rights (`designed`). Only the Argo CD PostSync provisioner (`ate-system/ate-client`) remains in `bootstrapOwners`. When `kagent` exits in Slice 5, remove `kagent/kagent-controller` from `bootstrapOwners` and `ingressAllowedSPIFFEIDs`, delete `kagent-identity-guard.yaml`, and retire `PLAT-5`.

### Dedicated Temporal CNPG database

`projects/factory/db/resources/cluster.yaml` runs PostgreSQL `18.4` with `enableSuperuserAccess: false`, `5 GiB` `local-path` storage, `1 GiB`/`2 GiB` RAM, and Barman WAL archiving for `itsaplan`, Hindsight, and Bosun (`live`).
Deploy a separate small CNPG cluster (`temporal-db`, pinned to a Temporal-supported PostgreSQL major version, `designed`) rather than sharing `factory-db`.
This prevents Temporal schema-migration incompatibilities on PG 18.4, isolates Temporal history and visibility WAL churn from `itsaplan`, and lets Slice 1 budget `temporal-server`, `temporal-db`, and optional `temporal-ui` explicitly against the 3-node cluster.

## Worker pool split: KVM forks vs scale-to-zero Systrap

Each KVM fork worker pins one atespace for life and stays at `replicas >= 1` to hold its seed ([docs/forks.md](../../docs/forks.md)).
Keeping 13 or more always-on KVM pools would erase the ~12 GiB idle memory reclaimed by Systrap `HPAScaleToZero`.
Because the outbound `turn-agent` pull protocol is identical with or without CoW fork, v2 splits the 14 cluster agent namespaces into two pool classes (`designed`):

| Pool class | Agent namespaces | Scaling | Why |
| --- | --- | --- | --- |
| **KVM seed-and-fork** (`replicas >= 1`, ~25 to 50 ms fork) | `factory-r-homelab` (`coder`), `factory-r-homelab-review` (`reviewer`), optional `t3-operator` (Slice 5), plus existing `code-runner` | Fixed `>= 1` warm seed per trust class | High-frequency turns and hot pre-push implementer and reviewer loops benefit from sub-50 ms startup. Each pool keeps its own namespace and seed because fork siblings share ASLR, stack canaries, `AT_RANDOM`, and user/cgroup namespaces. |
| **Direct-ATE Systrap** (`HPAScaleToZero`, ~2 s warm start; 30 to 60 s from zero) | Factory rare/scheduled (7): `factory-r-homelab-planner`, `factory-fable`, `factory-arbiter`, `factory-intsec`, `factory-memory-audit`, `tool-guidance` (or retire if folded into static skills), `storyboard-agent`. Standalone Bosun (5, Slice 5): `factory-discord-agent`, `factory-discord-operator`, `discord-1501965852042330302`, `discord-explorer`, `discord-unsafe`. | Scale to zero when idle; set `behavior.scaleDown.stabilizationWindowSeconds: 600` to `900` on interactive Bosun pools | Scheduled, weekly, and chat workloads save ~12 GiB idle RAM and avoid `CAP_SYS_ADMIN` / `/dev/kvm` on rare pools. Stabilization keeps back-to-back Discord replies warm without 30 to 60 s scale-up delays. |

Keep the existing atespace names (`factory-r-homelab` and `factory-r-homelab-review`) in place during Slices 2 and 3 by provisioning distinct v2 `ActorTemplate` versions (`coder-v2`, `reviewer-v2`) inside those namespaces.
Pin distinct `workerSelector` labels (`workload: coder-v2`, `workload: reviewer-v2`) on those v2 `ActorTemplate`s matching the new KVM `WorkerPool`s so Substrate never schedules v2 seeds or children onto coexisting v1 Systrap pools.
This keeps `credentialProvider.namespacePolicies`, `factory-broker` allowlists, and `actorjwt.Verifier` aligned without namespace drift.

### HPA scale-to-zero demand and census metrics

In `projects/home-cluster/platform/prometheus-adapter/values.yaml`, `factory_worker_pool_workers_wanted` requires both `factory_worker_pool_demand{source="pending"}` (emitted by `factory-connector` in v1) and `factory_worker_pool_demand{source="actors"}` plus `factory_worker_pool_spare` (emitted by `factory-reaper` in v1).
If either source disappears, the query returns empty and the HPA freezes at `ScalingActive=False`.

In v2 (`designed`), pending demand and live-actor census stay split by existing credentials so `factory-artifacts` never needs Substrate API access:
- `factory-artifacts` and `factory-artifacts-intsec` export `factory_worker_pool_demand{source="pending"}` per pool from reserved and pending `factory_v2.turn_grant` rows.
- `author-runner`, `reviewer-runner`, and `intsec-runner` (which already hold per-atespace `api.ate-system.svc` JWTs) run a 15-second `ateapi.ListActors` census loop (zero Substrate Postgres access) exporting `factory_worker_pool_demand{source="actors"}` and `factory_worker_pool_spare` for their owned pools.
- Update `projects/home-cluster/platform/prometheus-adapter/values.yaml` in Slice 1 and Slice 4 so v2 pools scale from zero immediately and deleting `factory-connector` and `factory-reaper` never wedges any Systrap `WorkerPool`.
- Give Systrap runner Activities a bounded 90-second placement wait/retry window around `ResumeActor` to absorb the 30 to 60 second Prometheus scrape, HPA loop, and worker pod startup delay.

## Direct-ATE outbound turn protocol

In homelab's Substrate setup, `atenet-router` checks `ingressAllowedSPIFFEIDs` cluster-wide and sets a 60-second HTTP timeout.
All v2 actors (KVM fork children and Systrap actors) run `turn-agent`, which pulls its assignment and uploads artifacts outbound through `atenet-egress` (`designed`).

```mermaid
sequenceDiagram
  participant R as Runner Activity
  participant A as factory-artifacts (PG + S3)
  participant S as ate-api-server
  participant C as ATE Actor (turn-agent)

  R->>A: Reserve grant with deterministic actor_name
  R->>S: CreateActor (ate-preview-allowed: true)
  S-->>R: actor_uid
  R->>S: CreateEgressPolicy (gRPC, no kubectl-ate exec)
  R->>A: Activate grant for (atespace, actor_uid, actor_name)
  R->>S: ResumeActor (or start Systrap actor)
  C->>A: GET /v1/assignment (Actor JWT via atenet-egress)
  C->>C: Hydrate /workspace + native .jsonl, run CLI
  C->>A: POST /v1/progress + PUT /v1/blobs/* (SHA-256)
  C->>A: POST /v1/commit (single-winner manifest.json)
  R->>A: Observe commit, revoke grant
  R->>S: DeleteActor (DeleteOptions.uid = actor_uid)
```

### Protocol rules

1. **Deterministic `actor_name` before `CreateActor`:** `GetActorRequest` takes `ObjectRef{atespace, name}`, not `actor_uid`. Persist a deterministic `actor_name` (derived from `turn_id` and `generation`) in `factory_v2.turn_grant` before calling `CreateActor`. If the runner crashes before recording `actor_uid`, reconciliation looks up `(atespace, actor_name)` via `GetActor`, reads its UID, and deletes it with `DeleteOptions.uid`.
2. **gRPC `CreateEgressPolicy` (zero Kubernetes API access on runners):** Add `CreateEgressPolicy` to `ateapi.proto` over the existing gRPC channel instead of exec'ing `/cli/ko-app/kubectl-ate` (which requires mounting an OCI image volume and reading `ClusterTrustBundle`s from the Kubernetes API). Do not reuse `factory-run`'s nested `parent_actor_jwt` inheritance for top-level turns.
3. **Strict non-empty `ActorUID` (`FACT-5`):** Update `projects/factory/broker/actorjwt/verifier.go` in Slice 1 to reject `ActorUID == ""` for v2 callers, and verify Substrate populates `actorUID` on `FORK_MODE_SEED_AND_FORK` children. `factory-artifacts` verifies `(atespace, actor_uid, actor_name)` against the active Postgres grant row. No second run JWT is minted.
4. **Seed boot rules (KVM pools):** Seeds boot offline with zero credentials, stage static CLI configs, warm binaries, verify `/proc/self/fd` holds only FDs `0..3` and zero TCP/UDP sockets (`AF_UNIX`-only per [docs/forks.md](../../docs/forks.md)), and block on `/proc/gvisor/checkpoint`. Port 80 serves `/healthz` for `wakeupProbe`.
5. **Interactive streaming (`t3-ate` and Bosun):** `turn-agent` posts incremental stream events (`text`, `thought`, `tool_call`, `tool_result`, `usage`, `done`) to `POST /v1/events` on `factory-artifacts` during interactive turns; `factory-artifacts` fans them out over `GET /v1/turns/{turn_id}/stream` (SSE) to authenticated `t3-ate-bridge` and `bosun-bridge` callers while still committing the full `transcript.jsonl.gz` on exit.
6. **No concurrent actors per logical turn:** Reconcile the persisted grant row and `GetActor(atespace, actor_name)` before retrying after a runner crash or Activity timeout.
7. **Orphan sweep (`HOME-1457-1`):** `ScheduledPassWorkflow` runs every 2 minutes, checks active grant ownership, lease generation, and a 90-second grace window against stale `ListActors` pagination, excludes `FORK_ROLE_SEED` actors, and deletes unowned children via `ateapi.DeleteActor`. It never reads Substrate Postgres.

### Slice 1 release-blocking fork spike

Before Slice 2 starts, Slice 1 must prove three runtime facts on the cluster:

1. **Writable `/workspace` isolation:** Prove disk-backed, quota-controlled writable `/workspace` and `/work` inside a `FORK_MODE_SEED_AND_FORK` child covering git checkout, executable files, rename and unlink, Go, Python, Bazel, and Playwright workloads, cgroup kills, and zero disk or RAM leaks on exit.
2. **Bounded child lifetime vs workflow duration:** `gvisor_fork_test.py` mirrors `maxLifetimeSeconds` in `1..3600`, `pidsLimit` in `32..4096`, and `logBytesLimit` in `1 KiB..1 GiB`. Separate workflow duration (such as 8-hour `INTSEC` audits and 2-hour triage) from single-child lifetime (`<= 3600 s`). Long jobs run as multiple bounded turns handing off `.jsonl` and `patch.bundle`.
3. **Measured 3-node capacity:** Start with 1 worker replica and 1 active child per pilot KVM role (`coder` and `reviewer`). Measure seed and child RSS, CPU, and disk alongside v1 and during a node drain before raising admission caps.

## Frozen bundles and native CLI session resume

Two isolated private Garage buckets store artifacts (`designed`): `factory-bundles` (accessed only by `factory-artifacts`) and `factory-intsec-bundles` (accessed only by `factory-artifacts-intsec`).
Writes are write-once per `turn_id` (`409 Conflict` on mismatch; identical retries return the original receipt) and `manifest.json` commits last in one database transaction.

```text
v2/base/{binding}/{base_sha}.bundle
v2/runs/{workflow_hash}/{turn_seq:04d}-{turn_id}/
  prompt.md | manifest.json | result.json | findings.jsonl
  patch.bundle | wip.patch | untracked.tar.gz (<= 8 MiB, path-validated)
  usage.json | coverage.json | transcript.jsonl.gz
  session/cli_state.jsonl.gz
v2/verdicts/{owner}/{repo}/pr-{n}/{head_sha}/{verdict_id}/verdict.json
```

### Coverage-aware closure

Every review and scanner turn writes `coverage.json` with `status` (`complete`, `partial`, or `blind`), `target_files`, `inspected_files`, `skipped_files`, `tools_executed`, `degraded_reasons`, and Semgrep and model-check evidence (`designed`).
A child-reported `closure_eligible: true` carries no authority.
Only `review-apply` or `intsec-apply` verifies manifest integrity, scope completeness, and tool evidence before registering reusable findings, posting a passing check, or closing an item (`FACT-10`).

### Native CLI `.jsonl` archive rules

Archive each CLI's native session file for resume, and keep a separate read-only `transcript.jsonl.gz` (from `--output-format stream-json` or `--json`) for UI, storyboard, `t3-ate`, and evals.

| CLI | Archived state (`session/`) | Excluded | Local verification (2026-12-12) |
| --- | --- | --- | --- |
| Claude Code | `projects/-workspace/<session-id>.jsonl` as `cli_state.jsonl.gz` | `.credentials.json`, `plugins/`, `debug/`, `cache/` | `2.1.346`: 83 KB gz archive gave **91.0%** Turn 2 cache hit (99.995% of Turn 1 prefix) in a fresh `CLAUDE_CONFIG_DIR` |
| Codex | `sessions/YYYY/MM/DD/rollout-...-<id>.jsonl` as `cli_state.jsonl.gz` | `state_5.sqlite` (hardcodes absolute `rollout_path`), `auth.json`, `logs_*.sqlite` | `0.177.3`: 41 KB gz archive gave **97.5% to 99.1%** Turn 2 cache hit (98.9% of Turn 1 prefix) in a fresh `CODEX_HOME` |
| Pi *(optional)* | Single session `.jsonl` under `sessions/` | Auth and cache files | Same single-file contract |
| Hermes *(Bosun only)* | `VACUUM INTO` snapshot of `state.db` plus `MEMORY.md` and `USER.md` | WAL/SHM files, credentials | Qualified separately in Slice 5 |

- **Static seed config:** Bake static `settings.json` (disabling cloud plugin and remote skill sync) and `config.toml` into seeds to eliminate the 4.4k-token Turn 2 `cache_create` drift seen on fresh Claude Code runs.
- **Pinned image qualification:** Homelab pins Codex `0.169.1` and Claude `2.1.329` in `deploy/values.yaml`. Every bumped CLI image must pass a fresh-actor native resume test (zero credentials, zero SQLite) before rollout.
- **Mid-tool-call checkpoint safety:** Killing Claude Code or Codex mid-tool-call can leave an unmatched `tool_use` without a `tool_result`, causing HTTP `400` on Anthropic resume. Use a graceful turn/step limit before `maxLifetimeSeconds - 90 s` and run a pre-archive `.jsonl` tail validator. If the tail ends on an open `tool_use`, corrupt JSON, size cap (`> 16 MiB` raw / `> 2 MiB` gz), turn cap (`> 20`), context cap (`>= 80%`), or CLI version mismatch, drop `cli_state.jsonl.gz` and fall back once to a deterministic Handoff Brief (`<= 32 KiB`) while keeping `patch.bundle` and `wip.patch`.

## Temporal workflows

Three workflow types replace the custom connector, reviewer daemon, reaper, and CronJobs (`designed`).
Every Temporal client and worker installs a payload interceptor rejecting payloads above 16 KiB or raw prompt, diff, and transcript fields.
Every workflow calls `ContinueAsNew` at 2,000 history events or 15 MiB after draining Update handlers and signals; clients never bind decisions to a transient Run ID.
Bazel CI runs `WorkflowReplayer` against scrubbed golden histories from Slice 1 onward.

| Workflow | Workflow ID | Purpose |
| --- | --- | --- |
| `PRReviewWorkflow` | `pr-review/{owner}/{repo}/{pr_number}` | Head tracking, shared review admission, review, reconciliation, and check publication |
| `WorkItemWorkflow` | `wi/{binding}/{project}/{issue_key}` | Implementation turns, bounded hot pre-push review, guarded publication, delivery, and stop compensation |
| `ScheduledPassWorkflow` | `pass/{name}/{bucket}` | 10-minute GitHub reconcile, `itsaplan` reconcile, 2-minute orphan sweep, 9 planners, Fable, Arbiter, 14-day escaped-defect scan, fix verdicts, storyboard narrative, and isolated `INTSEC` passes |

### `PRReviewWorkflow`, shared admission, and `candidate_review_v1`

`factory-github-receiver` keeps durable delivery receipts, object-version ordering, transactional wakeups, and consumer checkpoints (`live`).
Signals wake `PRReviewWorkflow`; `review-apply` rereads authoritative GitHub state.
**Both post-push reviews and pre-push reviews** reserve slots through the same transactional Postgres admission table (`designed`) so active coders cannot starve human or external PRs. Pre-push reviews may take an explicit priority tier, and `HOME-1728-1` aging always preempts them once a waiting PR exceeds `StarveAfter`.
A newer `head_sha` immediately cancels any active review Activity.

`candidate_review_v1` (`designed`) **reuses code-review findings, never verdicts or approvals**:

1. Author freezes a committed candidate (`base..head`, zero WIP or untracked files), the proposed PR title, and the exact rendered PR body verbatim (including any markers and normalized line endings) before pre-push review.
2. Forbid rebasing between pre-push review and `author-apply` push.
3. Both pre-push and post-push code review use one PR-independent prompt builder omitting PR number, URL, and pull ref.
4. Canonical `basis_hash` hashes binding, repository, reviewer role, model, effort, image digest, system prompt, prompt revision and fingerprint, model-check config, exact title, exact body, ordered trusted comments `(ID, author, body)` (empty for a new PR; fetched for an existing PR), base-branch rules and context digest (`FACT-9`), merge-base invariant policy digest (`FACT-9`), prior findings, review scope, and applicable regression evidence.
5. `review-apply` reuses `candidate_review_v1` findings on the pushed head only if independent GitHub reread confirms matching repository, Author App, branch, commit SHA, tree SHA, merge base, effective rules, complete `coverage.json`, and valid `basis_hash`. Any mismatch or unresolved non-defect hold runs a full review.
6. `review-apply` always evaluates fresh on the pushed `head_sha`: required CI checks, `GoalCheck` (may run its own fresh session), human gates, Joe's exact-head approval (`FACT-11`), Semgrep evidence (`HOME-121-1`), sidecar `model-verifier`, and merge-group checks.

### `WorkItemWorkflow`, `push-guard`, and stop compensation

- **Tracker intake:** Keep `itsaplan` agent `x-api-key` claim, attempt-bound heartbeat, and result reporting plus bounded reconciliation for delegation, stops, and decisions.
- **Hot pre-push loop (max 3 rounds):** Author freezes a candidate and acquires a review slot through the shared admission table on `reviewer-runner`. If blocking findings exist, Author resumes its `.jsonl` session with those findings while both 5-minute provider caches stay hot.
- **Verified `patch.bundle` publication (`author-apply`):**
  1. Unbundle `patch.bundle` inside a fresh bare repo with hooks disabled (`git bundle verify`), confirm ancestry from pinned `base_sha`, confirm commit and tree SHAs match `manifest.json`, and reject non-fast-forward or unexpected refs.
  2. Push strictly to `https://factory-push-guard.factory-r-homelab.svc/jomcgi-org/homelab.git` (using the short `.svc` DNS name, not the full cluster-domain suffix, to match the `servicedns.podcert.ate.dev` cert SAN per `HOME-804`).
  3. Authenticate with **both** TLS 1.3 client mTLS (`podidentity.podcert.ate.dev` volume on `author-apply`, updating `projects/factory/push-guard/receiver/main.go` from a single `gatewayID` constant to an allowed-identities list admitting `atenet-egress` and `author-apply` during coexistence, and adding `author-apply` ingress on port `8443` in `projects/factory/chart/templates/push-guard.yaml`) **and** HTTP Basic (`x-access-token:<installation token>`). Once v1 coders drain in Slice 3, remove `ate-system/atenet-egress` from both `push-guard`'s Cilium ingress policy and its SPIFFE allowlist.
  4. Use separate scoped credentials for PR creation, comments, and merge-queue enqueue (`expectedHeadOid` + current-base check).
- **Guarded-push rollout verification:** Migrate `push-guard` canary probes (`FactoryGuardedPushProbeFailed`, `guard_probe_cleanup`) and `projects/factory/chart/files/discovery_candidate.py` off staged `kagent` coder sessions onto a synthetic `author-apply` probe in Slice 3 before retiring `kagent`.
- **Operator `UpdateWorkflow` (`/decide`, `/steer`):** Validates authenticated operator identity (`joe`, `joesessions`, caller rules), `expected_head_sha`, `expected_revision`, and `idempotency_key` before writing history.
- **Monotonic Stop and compensation:** Stop increments `stop_generation` in Postgres first. Each external write reserves an intent under the current generation and revalidates before dispatch. Late external outcomes reconcile explicitly: dequeue late enqueues, comment on and close late-created PRs (`HOME-138-1`), and record already-merged PRs without moving stopped issues to Done.

### `ScheduledPassWorkflow`

Runs periodic reconciliation, `SweepOrphanActors`, all 9 `plannerSchedules`, Fable, Arbiter, `tla-checks`, `semgrep-sync`, `storyboard-narrative`, the 14-day escaped-defect scan (`HOME-1520-1..4`), session-merged `Closes` issue reconciliation (`HOME-1572-1`), and `fix_verdicts` ([connector/fix-verdicts.md](connector/fix-verdicts.md): 10-minute Argo CD rollout checks, 72-hour baseline, 24-hour extensions up to 168 hours, 1-hour settlement, revert and peer-fix checks, `HOME-1522-1..4`).
`INTSEC` passes run inside Temporal namespace `factory-intsec` on `intsec-runner` and `intsec-apply` (`HOME-392-1`, `security` label withholding).

## Durable grants, `FACT-12`, and `itsaplan` upserts

`factory-artifacts` (and `factory-artifacts-intsec`) persist every turn grant in Postgres (`factory_v2.turn_grant`) keyed by `(atespace, actor_uid, actor_name)` with non-empty `actor_uid` (`designed`).
`factory-broker` resolves task pins, Claude model allowlists, and `factory_broker_accounting` from durable grants (keeping legacy `session-*` lookup during migration) and atomically reserves concurrency and estimated spend on the grant row before dialing an upstream provider (`FACT-12`).
Uncertain calls stay conservatively reserved until reconciled; missing or revoked grants fail closed with HTTP `429` or `403`.

Extend `projects/factory/chart/files/itsaplan/factory.ts` with one shared `factoryTransaction` + `pg_advisory_xact_lock` idempotency helper keyed by `(project_id, resource_kind, logical_key)` storing `(authenticated_actor, normalized_request_digest, result_id, revision)` (`designed`):

- `PUT /projects/:projectKey/factory-human-gates/:gateKey` (supports `adoptIssueId` once during Slice 3 coexistence).
- `PUT /issues/:issueId/factory-run-receipts/:receiptKey`.
- `PUT /projects/:projectKey/factory-proposals/:proposalKey` and `POST .../decide`.
- `PUT /issues/:issueId/factory-comments/:idempotencyKey`.

Identical retries with matching `(logical_key, normalized_request_digest)` return `200`/`201` with the original `result_id`.
Configure Temporal Activities to treat HTTP `409 Conflict` (revision or payload digest mismatch) as **non-retryable**.

## Lab-wide migration off `kagent`

- **Standalone Bosun (planned `bosun/` project):** Extract `projects/factory/chart/templates/discord*.yaml` and `projects/factory/discord/` into a standalone chart and Argo CD Application using scale-to-zero Systrap direct-ATE actors (`factory-discord-agent`, `factory-discord-operator`, `discord-1501965852042330302`, `discord-explorer`, `discord-unsafe`) with `behavior.scaleDown.stabilizationWindowSeconds: 600` to `900` on interactive pools and live SSE consumption from `factory-artifacts`. Qualify Hermes `state.db` checkpoint recovery in Slice 5.
- **`t3-ate` (`projects/home-cluster/platform/t3-ate/`):** Keep the host `AF_UNIX` socket proxy and admission VAPs. Replace `kagent` discovery and `TokenRequest` delegation with an authorized agent registry, direct-ATE turns (`t3-operator`) streaming live SSE from `factory-artifacts`, and Temporal attach, `/steer`, and `/decide`. Mount a `podidentity.podcert.ate.dev` projected volume on `t3-ate-bridge` and add Cilium egress rules to `temporal-server:7233` and `factory-artifacts:8080`.
- **`factory-storyboard` (`projects/factory-storyboard/`):** Keep the five SQL views in `connector_source.py` backed by ownership-aware `factory_v2` projections, drop its `kagent` session-history reader, and move `storyboard-agent` onto `ScheduledPassWorkflow` + Systrap direct ATE.
- **Auxiliary consumers to migrate before Slice 5 deletion:**
  - `factory-observe` (`projects/factory/observe/kube.go`), `factory_sql`, `bosun-requests`, and triage index: migrate reads off `api.kagent.dev` CRs and `factory_connector` tables onto `factory_v2` views and Temporal/ATE status.
  - `PLAT-19` (`projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml`): remove `kagent-pg` backup age alert and add `temporal-db`.
  - `projects/home-cluster/platform/kube-access/resources/sessions.yaml`: remove `api.kagent.dev` from read-only RBAC once CRDs are deleted.

## Complete invariant disposition (all 85 entries in `INVARIANTS.yaml`)

| Disposition | Count | Invariant IDs | Rationale |
| --- | ---: | --- | --- |
| **Carry over: Security & broker** | 19 | `FACT-1`, `FACT-2`, `FACT-3`, `FACT-4`, `FACT-5`, `FACT-6`, `FACT-7`, `FACT-8`, `FACT-13`, `FACT-15`, `HOME-294-1`, `HOME-952-1`, `HOME-424-1`, `HOME-649-1`, `HOME-405-1`, `HOME-121-1`, `HOME-392-1`, `HOME-82-1`, `HOME-82-2` | Core credential, isolation, and push-guard boundaries. Update `FACT-6` for `author-apply`/`review-apply` and tighten `FACT-7` once sandboxes drop `github-git`. |
| **Carry over: Review & human gates** | 12 | `FACT-9`, `FACT-406`, `HOME-1728-1`, `HOME-72-1`, `HOME-193-1`, `HOME-175-1`, `HOME-237-1`, `FACT-302`, `FACT-633`, `HOME-278-1`, `HOME-650-1`, `HOME-171-1` | Authoritative review policy, starvation fairness, goal reasons API, and trace continuity. |
| **Carry over: Delivery & admission** | 13 | `FACT-16`, `FACT-19`, `FACT-21`, `FACT-BROWSER-1`, `HOME-109-1`, `HOME-138-1`, `HOME-404-1`, `HOME-489-1`, `HOME-571-1`, `HOME-640-1`, `HOME-1513-1`, `HOME-1572-1`, `HOME-1741-1` | Merge-queue recovery (max 2 re-queues), blocker admission/Activate, session-merged `Closes` scan, Hindsight lessons, stall alerting, and late-PR stop reconciliation. |
| **Carry over: Metrics & verdicts** | 15 | `FACT-713`, `HOME-119-1`, `HOME-1519-1..5`, `HOME-1520-1..4`, `HOME-1522-1..4` | Round classification, CI flake detection, 14-day escaped-defect scan, and 72 h to 168 h Argo CD fix verdicts. |
| **Promote to `live` in v2** | 3 | `FACT-10` (`unproven`), `FACT-11` (`unproven`), `FACT-12` (`designed`) | Promote only after fault-matrix, head-race, and restart-survival integration tests pass. |
| **Move to standalone `bosun/`** | 4 | `HOME-585-1`, `HOME-585-2`, `FACT-228`, `HOME-228-1` | Move with Bosun in Slice 5; keep `FACT-228` and `HOME-228-1` at the factory `/notify` boundary. |
| **Decide or simplify before Slice 3** | 6 | `HOME-756-1`, `HOME-756-2`, `HOME-756-3` (all `unproven`), `HOME-644-1`, `HOME-538-1`, `HOME-1524-1` | Recommend replacing PR-body cap-marker parsing (`HOME-756-1..3`) with structured workflow state, retiring Markdown choice/changelog scraping (`HOME-644-1`, `HOME-538-1`) once decisions use keyed `POST .../decide`, and evaluating whether `HOME-1524-1` idle retry stays needed. |
| **Retire in v2** | 13 | `FACT-14` *(after Slice 3 legacy drain)*, `FACT-17`, `FACT-18`, `FACT-20`, `FACT-575`, `HOME-40-1`, `HOME-132-1`, `HOME-296-1`, `HOME-423-1`, `HOME-430-1`, `HOME-574-1`, `HOME-1392-1`, `HOME-1457-2` *(plus platform `PLAT-5`)* | Workarounds specific to `kagent` sessions, `ReserveSessionDispatch`, `factory-reaper` advisory locks/protobufs, in-memory reviewer restarts, GitHub check-body state storage, and unkeyed human-gate creates. |

## External execution plan (5 reversible slices)

Execute each slice from an external session on its own PR stack. Do not start the next slice until every exit gate passes.

### Slice 1: Foundations and fork spike (zero v1 deletions)

- **Build:**
  1. Deploy dedicated `temporal-db` CNPG cluster (Temporal-supported PG version) and the compiled Bazel Go `temporal-server` wrapper (`v2/temporal-server/` under `projects/factory/`) with SPIFFE mTLS `ClaimMapper` and `Authorizer` isolating `factory` and `factory-intsec`. Budget CPU and RAM explicitly against the 3-node cluster.
  2. Claim Garage buckets `factory-bundles` and `factory-intsec-bundles` (`PLAT-8`, `bucket-owners.json`).
  3. Add gRPC `CreateEgressPolicy` to `ateapi.proto`, enforce non-empty `ActorUID` in `actorjwt.Verifier`, and add `atenet-egress` Cilium rules for `factory-artifacts` and `factory-artifacts-intsec`.
  4. Implement `factory-artifacts` and `factory-artifacts-intsec` with Postgres RLS on `factory_v2.turn_grant`, `TokenReview`/mTLS internal auth, deterministic `actor_name` grants, live SSE event fan-out, and HPA `source="pending"` demand metrics. Add 15-second `ateapi.ListActors` HPA `source="actors"` and `spare` census metrics to the runners, update `projects/home-cluster/platform/prometheus-adapter/values.yaml` for v2 pools, and add `SECURITY DEFINER` Postgres functions for `factory-broker` `FACT-12` reservations (updating `FACT-6` policies).
  5. Implement `turn-agent` (with mid-tool-call `.jsonl` tail validator), static-config seeds, `factory-fork-provisioner` (with distinct `workerSelector` labels `workload: coder-v2` and `workload: reviewer-v2` on shared-atespace templates), and 1-replica/1-child pilot KVM pools (`coder`, `reviewer`) plus one pilot Systrap direct-ATE pool.
  6. Add the shared keyed upsert helper and 4 routes to `projects/factory/chart/files/itsaplan/factory.ts` (marking `409 Conflict` non-retryable in Temporal Activities).
  7. Scaffold `v2/worker/` (under `projects/factory/`) with 16 KiB payload interceptor, Worker Versioning BuildIDs, and `WorkflowReplayer` CI test.
- **Exit gates:**
  - Writable disk-backed `/workspace`, Bazel/Playwright RSS/CPU/disk, OOM `137`, timeout cleanup, mid-tool-call interruption fallback, restart recovery, and `>= 90%` Turn 2 cache hit pass on pinned Claude and Codex images with zero SQLite files.
  - Temporal authorizer test proves `factory` SPIFFE IDs receive `PermissionDenied` on `factory-intsec`, and RLS tests prove `factory_v2_artifacts` cannot read or mutate `factory-intsec` grant rows and `factory-broker` cannot update `input_keys` or `output_prefix`.
  - Pilot Systrap pool scales from `0` to `1` via `factory_worker_pool_workers_wanted` and completes a turn within the 90-second placement window.
  - `bazel test //projects/factory/tests/itsaplan:integration_test` and `FACT-12` restart-survival tests pass.
- **Rollback:** Disable v2 values flag; v1 remains untouched.

### Slice 2: `PRReviewWorkflow` shadow and cutover

- **Build:**
  1. Implement `PRReviewWorkflow`, shared transactional review admission (`FACT-406`, `HOME-1728-1`), `reviewer-runner`, and `review-apply` (+ `model-verifier` sidecar).
  2. Add matched zero-defect control PRs to `projects/factory/reviewer/eval/score.py`.
  3. Run v2 in shadow mode on live webhooks (zero GitHub or tracker writes) and diff verdicts, findings, gates, round classes (`HOME-1519-1..3`), starvation order, shared heads, and merge groups against v1.
  4. Cut over exclusive review publisher to `review-apply`.
- **Exit gates:** Shadow parity across all review paths, zero-defect false-block rate verified, `FACT-10` and `FACT-11` review suites green.
- **Delete in Slice 2:** `factory-reviewer`, `factory-reviewer-runbook`, and reviewer `kagent` CRs. Keep `factory-reaper`, `runbook-kagent-revert`, and `runbook-deadline` for v1 delivery.
- **Rollback:** Flip publisher flag back to v1 `factory-reviewer`.

### Slice 3: `WorkItemWorkflow` and pre-push loop

- **Build:**
  1. Update `projects/factory/push-guard/receiver/main.go` to accept an allowed-identities list (`atenet-egress` + `author-apply`), add `author-apply` ingress on port `8443` in `projects/factory/chart/templates/push-guard.yaml`, mount `podidentity.podcert.ate.dev` on `author-apply`, and dial `https://factory-push-guard.factory-r-homelab.svc/jomcgi-org/homelab.git` with mTLS + Basic auth.
  2. Implement `WorkItemWorkflow`, `author-runner`, `author-apply` (bare-repo `git bundle verify` + ancestry/SHA checks), monotonic `stop_generation` + compensation (`HOME-138-1`), `HOME-1513-1` merge-queue recovery, `HOME-1741-1` blocker admission, keyed `itsaplan` writes, and the hot pre-push loop (`candidate_review_v1` routed through the shared admission table).
  3. Migrate `push-guard` canary probes and `discovery_candidate.py` onto an `author-apply` probe.
  4. Canary opt-in `HOME` issues (1 issue, then 20%, then 100%) with single-system ownership per work item.
- **Exit gates:** Stop races, lost-response reconciliation, exact-head proofs, non-reuse controls (moved merge base, edited rules, new comments, PR body mutation), guarded push DLP, and merge-queue recovery pass. Promote `FACT-10`, `FACT-11`, and `FACT-12` to `live`.
- **Delete in Slice 3:** Coder `kagent` CRs, v1 coder Systrap pool, and `ate-system/atenet-egress` from `push-guard`'s Cilium ingress policy and SPIFFE allowlist once active v1 work items drain.
- **Rollback:** Route new delegations back to v1 `factory-connector`; drain active v2 items.

### Slice 4: `ScheduledPassWorkflow` and `INTSEC` isolation

- **Build:**
  1. Implement `ScheduledPassWorkflow` on scale-to-zero Systrap direct-ATE pools for reconciliation, `SweepOrphanActors`, 9 planners, Fable, Arbiter, `factory-memory-audit`, `tla-checks`, `semgrep-sync`, `HOME-1572-1` merged-PR `Closes` scan, `HOME-1520-1..4` 14-day escaped-defect scan, and full `fix_verdicts` (`HOME-1522-1..4`).
  2. Deploy `intsec-runner` and `intsec-apply` in Temporal namespace `factory-intsec` bound to `factory-artifacts-intsec` and `factory-intsec-bundles`.
- **Exit gates:** Weekly schedule soak, one verified `fix_verdict` rollout cycle, all Systrap pools scaling from zero via v2 pending-demand (`factory-artifacts` / `factory-artifacts-intsec`) and runner census metrics, and `INTSEC` bucket, OTLP, Temporal-auth, and storyboard embargo tests pass.
- **Delete in Slice 4:** `factory-connector`, `factory-reaper`, `runbook-kagent-revert`, `runbook-deadline` (plus cert-manager webhook CA), legacy `factory-connector`/`factory-reaper` entries in `prometheus-adapter`, legacy CronJobs, and planner, Fable, Arbiter, `memory-audit`, `tool-guidance`, and `INTSEC` `kagent` CRs.

### Slice 5: Lab-wide `kagent` exit

- **Build:**
  1. Ship the standalone `bosun` chart and Argo CD Application on scale-to-zero Systrap direct-ATE pools; qualify Hermes `state.db` checkpoint recovery and `/notify` dedupe.
  2. Ship `t3-ate` v2 (authorized agent registry, `podidentity.podcert.ate.dev` volume, Cilium egress to `temporal-server:7233` and `factory-artifacts:8080`, direct-ATE SSE streaming, and Temporal attach, `/steer`, `/decide`).
  3. Switch `factory-storyboard` to ownership-aware `factory_v2` projections, drop its `kagent` session-history reader, and migrate `storyboard-agent` onto `ScheduledPassWorkflow` + Systrap direct ATE.
  4. Migrate `factory-observe`, `factory_sql`, `bosun-requests`, and triage index off `api.kagent.dev` and `factory_connector`; update `PLAT-19` (`cnpg-backups.yml`) and `kube-access/resources/sessions.yaml`.
  5. Take CNPG and snapshot rollback checkpoints before cleanup.
- **Exit gates:** Zero `kagent` pods, CRs, routes, or grants; live Bosun, `t3-ate`, `factory-observe`, and `factory-storyboard` smoke tests pass; full `bazel test //...` green.
- **Delete in Slice 5:** `Namespace/kagent`, `kagent-controller`, `kagent-ui`, `kagent-pg`, `api.kagent.dev` CRDs, `kagent-identity-guard.yaml` (`PLAT-5`), `HOME-296-1`, `factory-kagent-acp` Authentik blueprint, `projects/factory/chart/templates/discord*.yaml`, and legacy suspended session snapshots.
