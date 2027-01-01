# Factory v2 architecture: Temporal and direct Agent Substrate

Factory v2 runs the agent work of the factory: pull request reviews, tracker work items and scheduled passes.
Temporal keeps each workflow durable, and a runner starts each Agent Substrate (`ate.dev`) actor directly.
It replaced `kagent`, `factory-connector`, `factory-reviewer` and `factory-reaper` on 2026-12-15 ([commit](https://github.com/jomcgi-org/homelab/commit/03a9ee777b)).
This page describes what is on `main` and deployed, and [Known gaps](#known-gaps) lists what does not work yet.
[ARCHITECTURE.md](ARCHITECTURE.md) describes the services around it, such as the tracker, the credential broker and merge authority.

## Topology and trust boundaries

```mermaid
flowchart LR
  GH["GitHub (untrusted)"] -- "HMAC webhook" --> RCV[factory-github-receiver]
  RCV -- "SignalWithStart, mTLS" --> TS[temporal-server]
  TS -- "workflow tasks" --> RUN["runners<br/>(author, reviewer, intsec)"]
  TS -- "apply tasks" --> APP["apply workers<br/>(author, review, intsec)"]
  RUN -- "CreateActor, ResumeActor" --> ATE[ate-api-server]
  RUN -- "reserve, activate, revoke grant" --> ART["factory-artifacts<br/>(and -intsec)"]
  ATE -- "forks or starts" --> ACT["actor: turn-agent<br/>(untrusted, no credential)"]
  ACT -- "actor JWT: inputs, blobs, commit" --> ART
  ACT -- "actor JWT: model calls" --> BRK[factory-broker]
  APP -- "verified bundle, mTLS" --> PG[factory-push-guard]
  PG -- "git push" --> GH
  APP -- "PRs, checks, comments" --> GH
  APP -- "keyed upserts" --> ITSA[itsaplan]
  APP -- "requests author App tokens" --> BRK
  APP -- "requests reviewer tokens, sends comments" --> RBRK[factory-review-broker]
  APP -- "patch of a coder, before its review" --> ATT[factory-ci-attester]
  ATT -- "CI record after a pass" --> ART
  ATT -- "fixed pr-checks run, no token" --> CIS["bazel-rbe sandbox<br/>(untrusted, no credential)"]
```

Code paths are relative to `projects/factory/`.
"Pod certificate" is a client certificate of `podidentity.podcert.ate.dev`, and "token" is a projected ServiceAccount token for the named audience.

| Component | Role | Code | Untrusted input | Credentials held |
| --- | --- | --- | --- | --- |
| `temporal-server` | Runs Temporal and admits each caller to one namespace | `v2/temporal-server/` | Workflow payloads of 16 KiB or less | `temporal-db` login, server certificate |
| `factory-github-receiver` | Checks and stores each webhook delivery, then signals `PRReviewWorkflow` and an open `WorkItemWorkflow` | `connector/cmd/github-receiver/` | GitHub webhook bodies | Webhook HMAC secret, `factory-webhook-db` login and pod certificate. Only the migration init container gets the `factory_migrator` login |
| `factory-artifacts` | Stores grants, turn files, review admission and trusted CI records, and relays actor traces | `v2/artifacts/` | Uploads of each actor outside `factory-intsec` | Keys of bucket `factory-bundles`, login `factory_v2_artifacts`, Kubernetes API token for `TokenReview`; the owner login only in the migration init container |
| `factory-artifacts-intsec` | The same program for `factory-intsec`, without migrations or a trace relay | `v2/artifacts/` | Uploads of `factory-intsec` actors | Keys of bucket `factory-intsec-bundles`, login `factory_v2_intsec`, Kubernetes API token for `TokenReview` |
| `factory-ci-attester` | Runs the full `pr-checks` profile for a commit before its push, and records a pass as `candidate_ci_v1` | `v2/ci-attester/` | Git bundles, output and exit code of the sandbox | Tokens for `factory-artifacts` and for `TokenReview` |
| `author-runner` | Runs work items, scheduled passes and the orphan sweep | `v2/worker/` | Turn status | Pod certificate, tokens for `api.ate-system.svc` and `factory-artifacts` |
| `reviewer-runner` | Runs `PRReviewWorkflow` | `v2/worker/` | Turn status | The same as `author-runner` |
| `intsec-runner` | Runs the INTSEC passes | `v2/worker/` | Turn status | Pod certificate, tokens for `api.ate-system.svc` and `factory-artifacts-intsec` |
| `author-apply` | Checks and pushes patches, opens and queues PRs, writes the tracker | `v2/worker/` | Committed bundles, issue and PR text | Pod certificate, tokens for `factory-artifacts`, `factory-broker`, `factory-ci-attester` and `bosun-notify` (no code uses the last one), tracker key of `factory-coordinator` |
| `review-apply` | Checks review bundles and publishes `factory review`. Its `model-verifier` sidecar re-runs the TLA+ models that a report names | `v2/worker/` | Committed bundles, PR text, comments and the HOME issue | Pod certificate, tokens for `factory-artifacts`, `factory-broker` and `factory-review-broker`, read-only tracker key of `factory-reviewer` |
| `intsec-apply` | Writes INTSEC results to the tracker | `v2/worker/` | Committed bundles of `factory-intsec` | Pod certificate, token for `factory-artifacts-intsec`, tracker keys of `homelab-intsec` and `homelab-intsec-fix` |
| `turn-agent` | Runs one turn in an actor: reads inputs, runs the CLI, commits the result | `v2/turn-agent/`, `v2/seeds/` | Repository content, tool output, model output | None (`FACT-1`, `FACT-2`) |

ARCHITECTURE.md has the rows of `factory-broker`, `factory-review-broker`, `factory-push-guard` and `itsaplan`.

### Authority and isolation

One Go binary serves the six worker roles, and the role name is also the Temporal task queue.

- **Runner and apply split:** a runner starts and deletes actors, and it holds no GitHub, tracker or push credential. An apply worker holds those credentials and cannot start an actor. It checks a committed result before each external write.
- **The actor is the sandbox:** `turn-agent` starts Claude Code and Codex without their own sandbox and permission prompts. The actor, its egress policy and its grant are the limits of a turn.
- **Temporal access:** the stock Temporal image loads no custom claim mapper, so `v2/temporal-server/` wraps `temporal.NewServer`. The claim mapper reads the SPIFFE ID of the client certificate, and the authorizer rejects each ID that the namespace does not list.
- **INTSEC isolation:** INTSEC turns read private security findings. They have their own Temporal namespace, runner, apply worker, atespace, artifacts instance, bucket and database login. An INTSEC worker does not start with a broker or push guard URL in its configuration. Its artifacts instance relays no traces, so finding text stays out of the shared trace store.
- **Row-level security:** `factory_v2_artifacts` reads only rows outside `factory-intsec`, and `factory_v2_intsec` reads only rows inside it. The broker has no table rights: it calls three `SECURITY DEFINER` functions. `NOTIFY` has no row-level security, and each login can listen on each channel. So a notification about an INTSEC turn goes to its own channel and names nothing.
- **Substrate access:** the provisioner `ate-system/ate-client` is the only bootstrap owner. An `AccessPolicy` gives the `editor` role in an atespace to the program that starts its turns: a runner, `factory-discord-bridge` for Bosun, or `t3-ate-bridge` for `t3-operator`. `author-runner` is also an editor of `t3-operator`, where `orphan-sweep` deletes lost actors. It can only read the Bosun atespaces, `live-apps` and `bosun-apps`. The editor of the last two is `ate-bridge` of `session-mesh`.

| Temporal namespace | Admitted identities |
| --- | --- |
| `factory` | `factory-github-receiver`, `author-runner`, `reviewer-runner`, `author-apply`, `review-apply`, `t3-ate-bridge`, `factory-discord-bridge` |
| `factory-intsec` | `intsec-runner`, `intsec-apply` |

### Databases

| Database | CNPG cluster | Holds |
| --- | --- | --- |
| `factory_v2` | `factory-db` | Grants, turn blobs and commits, review admission and candidates, stop generations, write intents |
| `factory_connector` | `factory-db` | GitHub facts of the webhook receiver, and the history of v1 |
| Temporal stores | `temporal-db` | Workflow histories, kept for 168 hours, and visibility records |

The init container of `factory-artifacts` migrates `factory_v2` with its owner login.
The init container of `factory-github-receiver` reads `factory-connector-db` and signs in as `factory_migrator`.
On each connection it assumes the owner role `factory_connector`, which cannot log in (HOME-2515).
New tables and default privileges stay with the owner.
The receiver also grants read access to the `factory_sql` logins at each start.
If a migration fails, the new pods do not start, and the old pods continue.

`temporal-db` is a cluster of its own, because Temporal supports older PostgreSQL versions than `factory-db` runs.
The split also keeps the write volume of Temporal away from the tracker.

## Worker pool split: KVM forks vs scale-to-zero Systrap

Each agent role has its own atespace and worker pool, in one of two classes.
The evaluator pool is a Systrap pool with its own placement. Both classes use the same turn protocol.

| Pool class | Pools | Workers | Used for |
| --- | --- | --- | --- |
| KVM seed and fork | `coder-v2` (atespace `factory-r-homelab`) | Five, always on, each with two warm seeds (Codex and Claude Code) and one active child | Frequent turns: a child forks from the seed |
| Systrap | `planner-v2`, `fable-v2`, `arbiter-v2`, `memory-audit-v2`, `storyboard-agent-v2`, `intsec-v2`, `pilot-systrap`, `t3-operator` and five Bosun pools | 0 to 3, set by an HPA | Scheduled and chat turns |
| Systrap | `coder-v2-systrap` | 0 to 6, set by an HPA | Experiment explorers |
| Systrap | `orchestrator-v2` | 0 to 4, set by an HPA | Factory, feature and perf orchestrators |
| Warm Systrap | `reviewer-v2-systrap` (atespace `factory-r-homelab-review`) | 1 to 6, set by an HPA | [Resident reviewers](#resident-reviewers), pre-push reviews and Codex fallback |
| Evaluator | `evaluator-v2` (atespace `factory-r-homelab-evaluator`) | 0 or 1, set by an HPA | The gates of [RFC 4](../../docs/rfc-004-verification-guided-optimization.md): one benchmark at a time, on an agent node without Bazel. Its actors get a token for `factory-artifacts` only. The commands of a gate run in their own namespaces without a network (`HOME-2806-7`) |
| Replay evaluator | `replay-evaluator-v2` (atespace `factory-r-homelab-replay-evaluator`) | 0 or 1, set by an HPA | The [live reviewer replay](../../docs/rfc-004-verification-guided-optimization.md#broker-mediated-reviewer-replay). Its actors also get a token for `factory-broker` (`HOME-2829-1`) |

- A KVM worker keeps one atespace for its life and must run to hold its seed ([docs/forks.md](../../docs/forks.md)).
- Fork siblings share the address layout, stack canaries, `AT_RANDOM`, and the user and cgroup namespaces. Each trust class therefore has its own atespace, pool and seeds.
- An always-on worker for each of the 13 Systrap roles would hold idle memory. An HPA removes a Systrap worker after 10 minutes without demand, or after 15 minutes for `explorer` and `unsafe`.
- A coder child has 2 CPU, 4 GiB and at most 30 minutes. A Systrap reviewer has 2 CPU and 3 GiB.
- The pools and templates of the factory are in `projects/home-cluster/platform/substrate/gvisor-fork/`.

### Demand metrics

`prometheus-adapter` computes `factory_worker_pool_workers_wanted` from two sources.
If one source disappears, the query is empty and the HPA stops at `ScalingActive=False`.

| Series | Exporter | Read from |
| --- | --- | --- |
| `factory_worker_pool_demand{source="pending"}` | `factory-artifacts`, `factory-artifacts-intsec` | Grants without a first progress report; no series after a database error |
| `factory_worker_pool_demand{source="actors"}`, `factory_worker_pool_spare` | `author-runner`, `intsec-runner` | `ListActors` every 15 seconds; no series after 45 seconds without a full read |

A start from zero needs a metric scrape, an HPA pass and a new pod.
`ResumeActor` therefore tries for 90 seconds. [Worker pool autoscaling](worker-pool-autoscaling.md) has the formula, the failures and the recovery steps.

## Outbound turn protocol

`turn-agent` pulls its assignment and sends its result through `atenet-egress`.
No factory service opens a connection to an actor.

```mermaid
sequenceDiagram
  participant R as runner
  participant P as apply worker
  participant A as factory-artifacts
  participant S as ate-api-server
  participant C as actor (turn-agent)

  R->>A: reserve grant (turn ID, actor name)
  P->>A: stage prompt and bundles
  R->>S: CreateActor
  S-->>R: actor UID
  R->>A: activate grant (UID, name)
  R->>S: CreateActorEgressPolicy
  R->>S: ResumeActor
  C->>A: GET /v1/assignment, /v1/inputs/*
  C->>A: POST /v1/progress, PUT /v1/blobs/*
  C->>A: POST /v1/commit
  R->>A: wait for the commit
  A-->>R: commit
  R->>A: revoke grant
  R->>S: DeleteActor (UID)
```

1. **Name before create:** the runner derives `actor_name` from the turn ID and the generation, and reserves it before `CreateActor`. After a crash, the retry finds the actor by its name.
2. **Egress policy over gRPC:** `CreateActorEgressPolicy` opens two hosts, `factory-artifacts` on port 8080 and `factory-broker` on ports 80 and 8080. For the atespaces in `v2.sessionMesh` and `v2.remoteExec` it also opens `session-mesh` on port 4000 and the Bazel session server `factory-bazel-remote` on port 8080 ([sessions](../home-cluster/platform/substrate/scaleset-bridge/ARCHITECTURE.md#sessions-of-factory-actors)). For the atespaces in `v2.factoryRun` it opens `factory-run` and, for a caller with repository reads, `factory-observe`, both on port 8080. The gateway adds an actor JWT with a lifetime of 900 seconds for each audience. The runner needs no Kubernetes API access.
3. **Actor UID required (`FACT-5`):** `factory-artifacts` and the broker reject an actor JWT without an actor UID. `factory-artifacts` compares the atespace, UID and name with the active grant.
4. **Seed boot rules (KVM pools):** a seed boots offline and holds no credential. Before the checkpoint it checks its open files: descriptors 0 to 3 and those of the Go runtime, and no TCP or UDP socket. It then waits on `/proc/gvisor/checkpoint`. The child serves `/healthz` on port 80 after the restore.
5. **Live streams:** in an interactive turn, `turn-agent` sends text, thought, tool and usage events to `POST /v1/events`. `t3-ate-bridge` and `discord-bridge` read them from `GET /v1/turns/{turn_id}/stream`.
   With `t3_mcp` in its assignment, an actor can also call the MCP tools of T3 Code: `POST /v1/mcp/call` sends an `mcp_request` event on this stream and waits for the response ([flow](../home-cluster/platform/t3-ate/README.md#t3-code-tools-in-an-actor)).
6. **One actor and one commit for each turn:** a grant binds one actor UID, and the first `POST /v1/commit` wins. The same commit again returns the first receipt, and another content gets HTTP 409. An orchestrator is different: its actor takes many requests on one grant ([Resident orchestrators](#resident-orchestrators)).
7. **Orphan sweep:** the `orphan-sweep` pass deletes each actor that no open grant owns. It skips seeds and actors younger than 90 seconds, and reads the grants a second time before it deletes. The state of an actor does not count, so a parked orchestrator stays while its grant is open. The pass covers the Systrap atespaces that `author-runner` can edit, with the two orchestrator atespaces. The lifetime limit ends a lost KVM coder child. Reviewer Systrap templates have no lifetime limit, so `HOME-2516` covers adding `factory-r-homelab-review` to the orphan sweep. An INTSEC pass deletes the lost actors of its own atespace before it starts.
8. **Outage of `factory-artifacts`:** `turn-agent` tries each input, upload and commit again until `factory-artifacts` takes or refuses it. It stops five minutes after its start if the model did not run yet, or ten minutes after the time of the turn. The workflow waits 30 minutes for the commit of an author turn, and 15 minutes for the commit of a review. A pass waits 10 minutes longer than the time of its turn. A run loses a turn whose commit comes later.
9. **Waits:** a runner learns of a commit, a wake or a free review slot from a held request ([Event-driven waits](#event-driven-waits)).

### Event-driven waits

`AwaitTurnCommit` and `AcquireReviewSlot` hold a request on `factory-artifacts` until the event comes.

| Endpoint | Ends at once when | Wait |
| --- | --- | --- |
| `GET /internal/v1/grants/{turn_id}/wait` | The turn commits, or its grant ends. With `request=N`: the wake of that request commits | `timeout`, 15 seconds by default, 25 at most |
| `POST /internal/v1/review/admission/wait` | The admission gives the slot | The same |
| `GET /v1/requests/wait?after=N` (actor JWT) | The grant of the actor has the prompt of a request after N | The same |

- **Between replicas:** the transaction that changes a row also sends a PostgreSQL `NOTIFY`, and each replica holds one connection with `LISTEN`. A replica wakes its own waits without PostgreSQL, so they need no `LISTEN` connection. After a new connection, a replica checks all its waits.
- **Lost notification:** each wait reads the state before it starts and when it ends. So a lost notification costs 15 seconds at most.
- **Between two waits:** `AwaitTurnCommit` reads the state of the actor, so it finds a crash in about 15 seconds. The lease of a dead review also ends without a notification, and the next request finds that.
- **Older server:** after HTTP 404 or 405, the activity polls every 2 seconds until it ends.

## Resident orchestrators

`FeatureWorkflow`, `FactoryOrchestratorWorkflow` and `PerfOrchestratorWorkflow` keep one actor between their turns.
`ExperimentWorkflow` keeps one for its orchestrator and one for each explorer.
The actor parks in session-mesh, and Agent Substrate suspends it.
`ContinueAsNew` carries its name, UID, grant and request number.

```mermaid
stateDiagram-v2
  [*] --> Turn: first turn, new grant and actor
  Turn --> Parked: wake committed, actor suspended
  Parked --> Turn: request of the workflow
  Parked --> Turn: session-mesh message
  Parked --> [*]: Done or Stopped, revoke and delete
  Parked --> Replaced: actor or grant is lost
  Replaced --> Turn: new grant and actor, same turn
```

- **Request:** the workflow stages `requests/NNNN/base.bundle` and then `requests/NNNN/prompt.md` on the open grant. The files of the first turn are request 1.
- **Wake:** `AwaitTurnCommit` reads the state of the actor before each wait, and calls `ResumeActor` while it is suspended. A call before the suspend has no effect, so one call is not enough.
- **Answer:** each wake commits `wakes/NNNN/manifest.json`. The wake that carries a request also has the marker `wakes/NNNN/request-MMMM`, and the workflow takes only that wake. A wake for a mesh message changes no feature or portfolio state, and it charges the same grant.
- **Grant:** `factory-artifacts` gives the roles `orchestrator`, `factory_orchestrator` and `perf_orchestrator` a grant of up to 7 days, the parked time of their mesh zones. Other roles get at most 24 hours. A new request makes the grant pending demand again, so a pool at zero gets a worker.
- **New actor:** a turn gets a new grant and actor when the actor is gone or crashed, when the grant ends before the turn can, after 50 requests, or after two failed turns in a row.
- **Without a mesh:** an actor that cannot park, or a seed without the marker, ends after its turn. The next turn starts another one.
- **Lost workflow:** Temporal can terminate a run without its cleanup. The actor then stays until its grant expires, and `orphan-sweep` deletes it.

## Resident reviewers

With `v2.review.residentEnabled`, `PRReviewWorkflow` keeps one Claude reviewer for the heads of its PR ([RFC 5](../../docs/rfc-005-fast-event-driven-pr-review.md)).
The chart defaults to `false`. The deployment enables it with `reviewer-v2-systrap-claude-r4`.
The protocol is the one of the resident orchestrators, with these differences:

- **Grace window:** after a review, the actor stays in memory for 120 seconds (`TURN_AGENT_PARK_GRACE_MS`; other resident actors have 30 seconds). During that time `turn-agent` waits for a mesh message and for a request, and either one starts a turn at once. Then Agent Substrate suspends the actor.
- **Slots:** Resident reviews, pre-push reviews and Codex fallback share four slots on `reviewer-v2-systrap`. A reviewer in its grace window holds a worker and no slot, so the pool has up to six workers.
- **End of the actor:** the workflow deletes it when the PR closes or has no signal for 24 hours. It also does so when the merge base, the base rules, the invariants, the model or the CLI change, after two failed turns in a row, or after 50 requests. A push during a turn ends the actor too, because its model is still at work. The next actor resumes the archived session of the last verified turn.
- **Codex:** a fallback review has an actor of its own for one turn.

### Reads of a later head

A verified review stores a coverage record on `factory-artifacts`: its head, merge base, digests, session and the files that the session read.
`PRReviewWorkflow` keeps the name and the SHA-256 of that record.
A later head needs fewer reads only when each condition holds. Otherwise the reviewer reads every file of the PR again (`FACT-10`).

```mermaid
flowchart TD
  H[new head H2] --> R{"record of H1, the last reviewed head?"}
  R -- yes --> D{"same rules, invariants and model?"}
  D -- yes --> M{"same merge base?"}
  M -- yes --> S{"session of H1 there, and GitHub shows H2 ahead of H1?"}
  S -- yes --> P["read the files changed since H1,<br/>the new files of the PR,<br/>and the files of open findings"]
  R -- no --> F[read every file of the PR]
  D -- no --> F
  M -- no --> F
  S -- no --> F
```

- **Who decides:** `PrepareReview`, `StageReviewInputs` and `VerifyAndPublishReview` each compute the plan from GitHub and the record (`v2/worker/review/delta.go`). The last one rejects a turn of another session, or one that skipped a required file.
- **Whole coverage:** the files that H1 covered and that did not change, with the reads of this turn, must include each file of the PR that is not removed.
- **Checkout:** this needs `v2.review.fullCheckout`. A shadow review writes no comment, so its next head always gets a full review.

## Bundles and native session resume

`factory-artifacts` keeps the files of a turn in its bucket under two prefixes: `inputs/{turn_id}/` and `turns/{turn_id}/`.
Garage expires these files after 14 days in both `factory-bundles` and `factory-intsec-bundles`.
Garage retains `experiments/`, including the immutable packages under `experiments/replay-holdout/` (HOME-2849).
These files count toward the 80 GiB limit on `factory-bundles` (HOME-2520).
A file is written once: the same content returns the first receipt, and other content gets HTTP 409.

| Direction | Files |
| --- | --- |
| Inputs | `prompt.md`, `base.bundle`, `patch.bundle`, `wip.patch`, `untracked.tar.gz`, `cli_state.jsonl.gz` |
| Outputs | `patch.bundle`, `wip.patch`, `untracked.tar.gz` (8 MiB or less), `transcript.jsonl.gz`, `usage.json`, `coverage.json`, `result.json`, `session/cli_state.jsonl.gz` or `handoff_brief.md`, and last `manifest.json` |

The commit stores `manifest.json` in one database transaction.
No raw prompt, diff or transcript goes into a Temporal history.

### Coverage and verification

A review or scan turn writes `coverage.json`: a status, the target, inspected and skipped files, the tools that ran, and each reason for a degraded result.
`review-apply` and `intsec-apply` check the turn before they use a finding or publish a pass (`FACT-10`):

- The manifest digest, the turn ID, the exit code, and the SHA-256 and size of each file match.
- The coverage is `complete`, with no skipped file and no degraded reason over every target file.
- A claim of the child itself, such as `closure_eligible: true`, has no effect.

`author-apply` runs the same `FACT-10` bundle check (including the committed manifest digest and commit/tree match) before it stores pre-push findings in `candidate_review_v1`. `review-apply` can reuse those findings when `basis_hash` and the reread GitHub facts match, and still computes the verdict, gates and model checks itself.

### Session resume

The next turn of a work item resumes the native CLI session in a new actor.
The prompt prefix stays the same, so the provider cache serves most of it.

| CLI | Seed pin | Archived file | Left out | Cache hit of turn 2 (2026-12-12) |
| --- | --- | --- | --- | --- |
| Claude Code | 2.1.329 | `projects/-workspace/<session-id>.jsonl` | `.credentials.json`, `plugins/`, `debug/`, `cache/` | 91.0% with version 2.1.346 |
| Codex | 0.169.1 | `sessions/YYYY/MM/DD/rollout-...-<id>.jsonl` | `state_5.sqlite` (holds an absolute path), `auth.json`, `logs_*.sqlite` | 97.5% to 99.1% with version 0.177.3 |

`turn-agent` archives a session only when it passes five checks:

1. Each line is valid JSON.
2. No tool call is open at the end. A CLI that dies inside a tool call leaves one, and Anthropic answers its resume with HTTP 400.
3. The file has 16 MiB or less, and 2 MiB or less after gzip.
4. The session has 20 turns or fewer.
5. The context is less than 80% full.

If a check fails, `turn-agent` writes `handoff_brief.md` (32 KiB or less) instead and keeps `patch.bundle` and `wip.patch`.
No code reads the brief yet. The next turn resumes the last archived session, which can be older than the last turn.
The seeds hold static `settings.json` and `config.toml` files. They turn off plugin and skill sync, which changed the cached prefix between turns.

## Workflows

| Workflow | Workflow ID | Started by | Result |
| --- | --- | --- | --- |
| `PRReviewWorkflow` | `pr-review/{owner}/{repo}/{pr}` | The webhook receiver, and `github-reconcile` | The `factory review` check on each head of a PR |
| `WorkItemWorkflow` | `wi/{binding}/{project}/{issue_key}` | `itsaplan-reconcile` | A reviewed PR for a delegated `HOME` issue |
| `FeatureWorkflow` | `feature/{binding}/{project}/{issue_key}` | `FactoryOrchestratorWorkflow` | A feature that its sub-issues deliver ([RFC 3](../../docs/rfc-003-value-delivery-orchestration.md)) |
| `ExperimentWorkflow` | `exp/{binding}` | `PerfOrchestratorWorkflow`, or an operator | An optimization loop with a measurable goal ([RFC 4](../../docs/rfc-004-verification-guided-optimization.md)) |
| `TreasuryWorkflow` | `treasury/{binding}` | `author-runner`, when `factoryOrchestratorEnabled` is on | [Quota pacing and transfers between pools](ARCHITECTURE.md#treasuryworkflow) |
| `FactoryOrchestratorWorkflow` | `factory-orchestrator/{binding}` | `author-runner`, when `factoryOrchestratorEnabled` is on | The next feature or work item of the portfolio |
| `PerfOrchestratorWorkflow` | `perf-orchestrator/{binding}/{project}` | An operator, with `worker perf start` | The next experiment |
| `ScheduledPassWorkflow` | `pass/{name}-{start time}` | One Temporal schedule for each pass | One control-plane or agent pass |
| `PilotTurnWorkflow` | `pilot-turn/{atespace}/{turn_id}` | A manual test | One turn |

- A payload guard rejects a payload above 16 KiB, and each payload with a prompt, diff or transcript field.
- A run continues as new after 2,000 events or 15 MiB. It first finishes its update handlers and reads its signals.
- An HTTP 409 answer is never retried.
- Worker versioning is off, so a rollout replays each open run on the new code. Version gates in the workflow code and replay tests over recorded histories (`v2/worker/testdata/`) protect them.
- Alert `FactoryV2StepFailing` reports a step that keeps failing, `FactoryV2StepRetrying` a step that a run repeats through a long outage, and `FactoryV2SchedulesStopped` reports that no pass succeeds ([rules](../home-cluster/platform/prometheus/resources/rules/factory-v2-runs.md)). `SandboxActorsNotStarting` reports an atespace whose actors do not start ([rule](../home-cluster/platform/prometheus/resources/rules/actor-starts.md)).

### `PRReviewWorkflow` and `candidate_review_v1`

```mermaid
stateDiagram-v2
  [*] --> Prepare: webhook or reconcile signal
  Prepare --> Publish: authorship pass or 3 turns without a report
  Prepare --> Idle: a required check or quota holds a turn
  Prepare --> Admission: no matching code review
  Admission --> Code: one of four slots
  Prepare --> Goal: stored code review
  Code --> Goal: committed code bundle
  Goal --> Publish: no list, fixed finding or matching goal turn
  Goal --> GoalTurn: new head or goal input
  GoalTurn --> Publish: committed goal bundle
  Code --> Prepare: cancelled or no report
  GoalTurn --> Prepare: cancelled or no report
  Publish --> Prepare: PR or goal input changed
  Publish --> Idle
  Idle --> Prepare: a change of the PR, a check, a merge group or the next try
  Idle --> [*]: PR closed, or 24 hours without a signal
```

- **Signals are only wakeups:** `review-apply` reads the PR from GitHub again before it reviews and before it publishes. If Temporal refuses a signal, the receiver sends it again for up to one hour, and `github-reconcile` finds a PR that changed by its `updated_at` ([repair of a lost signal](ARCHITECTURE.md#state-and-wakeups)).
- **Checks first:** no turn starts while a required check of the head fails or runs. The run publishes nothing then, so the comment of the last review stays. The end of the check wakes the run, and so does each reconcile pass. With `v2.review.candidateCIEnabled`, a trusted record of `pr-checks` (below) starts the turn before GitHub has the result.
- **Evaluation Integrity** checks experiment contracts, evaluators and rubrics. Blocking `evaluation-integrity` findings stop the first push and count in the PR verdict by default. Joe chose to enforce this lens and the capacity check on [2027-01-01](../../docs/agents/evolution.md#learn-without-growing-the-instructions).
- **Large additions** trigger a question about which path the change replaces. The prompt needs at least 400 additions and 300 net new lines after exclusions for generated files, locks, vendor code, Markdown, tests and test data. Redundant paths get advisory findings.
- **Goal check (HOME-2511).** For a PR by `jomcgi-factory[bot]`, `review-apply` takes the HOME key from `factory/home-N`. For an author in `humanApprovers`, it takes the first `Refs HOME-N` in the description, then looks in commits if necessary. It skips the check if there is no reference or the issue has no Done-when list. A missing issue or unreadable list gets a fixed medium finding without a turn. An empty itsaplan URL disables the check and the worker logs this at startup.
- **Private goal turn.** Only this review prompt gets issue text. `reviewer-runner` uses a separate grant and actor in the reviewer atespace with the same role, slot, checks, quota and cancellation rules. The actor has no tracker access. The run keeps the turn reference for the head and input digest. `review-apply` reads the issue at preparation, staging and publication. A changed digest starts the round again without publishing. An issue edit sends no signal. Comment on the PR or edit its description to start a new read.
- **Goal verdict.** After it checks the bundle and coverage, `review-apply` requires one verdict per line. An unmet or unverified line blocks, subject to the [advisory rules](../../REVIEW.md#severity). A tracker outage retries the round. Three invalid answers give `No review report`. The authorship pass and a publish with `GateOnly` or `NoReport` skip the goal check. Only fixed wording goes into the check and review comment. The code prompt, its `basis_hash`, prior findings, line comments and `candidate_review_v1` contain no goal data.
- **Later heads ([rules](../../REVIEW.md)):** the review comment keeps the blocking findings in a hidden block, and only a comment of the reviewer App counts. The next head gets them in its prompt and its `basis_hash`. A finding stays open at its severity until the report says that it is fixed or justified. A new medium finding in lines that the head did not change becomes low and deferred (`v2/worker/review/rounds.go`). When GitHub cannot compare the two heads, it stays medium.
- **Line comments:** `review-apply` posts at most 25 findings on lines of the diff as review threads, the worst ones first. `factory-review-broker` holds the write token. The review comment links these threads. It has each other finding in full: one outside the diff, one that GitHub refuses, or all of them when the broker fails. It also counts the open findings and those fixed since the last reviewed head. A second publish on one head adds no thread. If the head moved, the run publishes nothing for the old one (`v2/worker/review/inline.go`).
- **Shared admission:** reviews before and after the push take the four slots of `reviewer-v2-systrap` from one table, so coders cannot starve other PRs. A waiting PR goes first after 600 seconds. A review that does not ask for five minutes loses its place, so a dead one blocks nobody.
- **Fresh at each publish:** the rules and the invariants on the base branch, required checks, human gates, approval of the exact head (`FACT-11`), merge-group checks and the model runs that the review names. When the PR, its rules or its invariants changed after the review read them, there is no check, and the run reads the PR again.
- **Capacity.** ClusterOperator checks PRs that change resources, replicas, storage or workloads. The factory deployment enforces [`cluster capacity`](../home-cluster/ARCHITECTURE.md#capacity-and-priority) and fails closed. The verdict uses the result from ClusterOperator directly. The GitHub check reports that result.
- **Hold:** the merge queue does not wait for a turn. So a check that passes fails before the next turn, or during it, when the PR needs a person.
- **Failures:** after an outage the same round starts again in 1 to 10 minutes, or at the next signal. After 3 turns in a row without a complete report, the check says "No review report", and the next turn comes after a longer wait.
- **Reuse:** `candidate_review_v1` stores the findings of a review. It reuses findings only, and never a verdict or an approval. One prompt builder serves both reviews, and it leaves out the PR number, the URL and the pull ref. The review after the push uses the findings of the review before it when both have the same `basis_hash`. In a later round, `author-apply` reads the trusted comments and the open findings of the last head from the PR. It uses the code and the lists of `review-apply`, so the hash fits in each round. A trusted comment after that read, or a change of the rules on `main`, starts a new review.
- **Rules (`FACT-9`):** the root `AGENTS.md` and `REVIEW.md`, and the `REVIEW.md` of each directory above a changed path, also above the old path of a rename. An `Includes:` line adds more files, 10 for each file and five levels deep. All are from the base branch. A failed read stops the review, and so does a changed path with `..` or a control character.
- **Files of the reviewer:** `/workspace` has the changed files, and `.factory-review/pr.patch` has the diff. With `v2.review.fullCheckout`, `/workspace` is a checkout of the whole repository at the head. Then `review-apply` fetches the commits from `github.com` and stages them as `base.bundle` (the merge base) and `patch.bundle`. When the PR contains a merge, or its merge base is too far away, `base.bundle` is the head itself, and there is no `patch.bundle`. A PR that has its own `.factory-review` gets no `pr.patch`.
- **Rollout of the checkout:** The chart sets `v2.review.fullCheckout` to `false` by default. `deploy/values.yaml` enables it with `reviewer-v2-systrap-claude-r4`, which pins the isolated `seeds/claude` image. The review before the push always has the checkout.
- **Limits of the reviewer:** a checkout can have hooks, MCP servers and skills. So Claude Code loads only the settings of the image (`--setting-sources user`, with hooks off) and the MCP servers of the turn (`--strict-mcp-config`), and it has no Bash, Edit, Write or NotebookEdit (`v2/turn-agent/runner.go`). The Codex reviewer has none of these limits, so its workspace has nothing that can control it: only the changed files, also with `v2.review.fullCheckout`, and none of `AGENTS.md`, `CLAUDE.md`, `.mcp.json`, `.codex`, `.agents` and `.claude`.
- **Choice of the reviewer (HOME-2786):** `PrepareReview` picks it (`v2/worker/review/reviewers.go`), and each choice has its own `basis_hash`. So no review counts for another model.

  | PR | Claude has quota | Claude has none |
  | --- | --- | --- |
  | Code | `claude-opus-5-6` | Codex: `gpt-6.3-astra` on `reviewer-v2-systrap-r4` |
  | Renovate | `v2.review.model` (`claude-sonnet-5-6`) | The same Codex reviewer |
  | Changes a file that can control Codex | As above | Waits for Claude |

  The fallback needs `v2.review.quotaPauseEnabled`. When the Codex window is 90% used, the review also waits for Claude. A finished turn keeps its reviewer, and a head with a Codex review gets no second one when Claude has quota again. The coder also uses Codex, so a fallback review is not from another model family.
- **Coverage of a Codex reviewer:** `turn-agent` counts the `Read` calls of Claude Code, and Codex has no such tool. So `review-apply` reads the commands in the transcript, whose hash is in the manifest. It counts `cat`, `nl` and `sed -n '1,Np'` with absolute paths, joined by `&&` alone, when the exit code is 0. Any other command opens no file, and an unopened file fails the review (`FACT-10`).
- **`basis_hash`:** covers each input that can change a review: repository, role, model, CLI, effort, image, prompts, title, body, verified maintainer, trusted comments, base rules, invariants at the merge base, prior findings and scope (`v2/worker/review/basis.go`). No caller fills in the effort or the image yet. The commit, tree, branch, merge base and author App must match too, and the coverage must be complete. Any difference starts a new review.

#### `candidate_ci_v1`

This record says that the trusted CI runner passed the full `pr-checks` profile for one commit ([RFC 5](../../docs/rfc-005-fast-event-driven-pr-review.md) section 4).

```mermaid
flowchart LR
  session["ci attest, node session"] -->|commit and bundle| attester["factory-ci-attester"]
  coder["author-apply, patch of a coder"] -->|commit and bundle| attester
  attester -->|fixed command| sandbox["New bazel-rbe sandbox"]
  sandbox -->|exit code| attester
  attester -->|POST after exit code 0| store["factory-artifacts"]
  store -->|GET| prepare["PrepareReview"] --> turn["Review turn starts"]
  store -->|GET| pr["pr-checks of a PR head"] --> done["Accepts the pass after the content scan"]
  github["pr-checks on GitHub"] --> verdict["factory review"]
```

- **Key:** repository, merge base, head, tree and profile digest. A record lives for 24 hours at most. A second image for the same key gets HTTP 409.
- **Writer (`REV-1`):** only a ServiceAccount in `v2.artifacts.ciAttesterSubjects`. The live list has `factory-ci-attester` only. An actor token always gets HTTP 403 on this route, for reads too. `factory-artifacts-intsec` does not have these routes, and its database role cannot read the table.
- **Attester:** `POST /internal/v1/attest` takes the names of a commit and a Git bundle, and never a command. The attester keeps its own copy of `main`. It checks that the bundle gives exactly this head and tree on this merge base, and runs none of the candidate's code itself. It reads the command from `pr-checks.yml` of the merge base. A commit that changes a file of the profile gets HTTP 422, so it always runs the full checks on GitHub.
- **Sandbox of an attested run:** a new session of the release `attest-bazel-remote` for each run, which only the attester can reach. It holds no token of the attester. The candidate's own tests run there, as they do in a PR runner, so a record is as true as a check of the PR. The merge group runs each check again.
- **Callers:** a ServiceAccount in `v2.ciAttester.callerRoles` with a token for `factory-ci-attester`, or [`ci attest`](../../docs/agents/reference.md#commands) from the node session. Its loopback listener has no token check, because the RBAC of the port forward is the authentication. An actor token gets HTTP 403. The live list has `author-apply` only.
- **One run:** the attester runs one commit at a time, and another caller gets HTTP 429. An upload that takes longer than two minutes gets HTTP 408, so a stalled caller does not keep the place.
- **Reader for `pr-checks`:** `GET /v1/ci-attestations` takes actor tokens of `v2.artifacts.ciReaderAtespaces` (`bazel-rbe`), for reads only. The runner sends a placeholder, and the egress gateway puts the actor JWT in its place.
- **Profile digest:** the hash of the files in [`ci_profile_files.txt`](../../bazel/tools/ci/ci_profile_files.txt). `pr-checks` reads them from the PR head, and `PrepareReview` from the merge base.
- **No verdict (`REV-2`):** a record never makes `factory review` green, because `VerifyAndPublishReview` reads the required checks from GitHub. A failed lookup is a miss, and the turn then waits.
- **Merge queue:** `pr-checks` accepts a record for a PR head only. A merge group always runs each check.

### `WorkItemWorkflow`

```mermaid
stateDiagram-v2
  [*] --> Blocked: open blocker
  [*] --> Author: no blocker
  Blocked --> Author: checked every 60 seconds
  Author --> CI: committed patch
  CI --> Author: failed, 3 rounds at most
  CI --> PrePush: passed, or no result
  CI --> Publish: failed, no round left
  PrePush --> Author: blocking finding, 3 rounds at most
  PrePush --> Publish: passed, no answer, or no round left
  Publish --> Delivery: open PR
  Delivery --> Author: conflict, failed check or request, 2 rounds at most
  Delivery --> Queue: green, no hold
  Queue --> Delivery: removed
  Queue --> [*]: merged
  Delivery --> [*]: closed, or a person takes the PR
```

- **Start:** `itsaplan-reconcile` starts at most one item in each pass, highest priority first, and at most two run at the same time. An item is a Todo issue that has a coding agent as delegate, no human assignee and no open blocker. The labels `human`, `needs-human`, `hold`, `security` and `deferred` hold an item back.
- **Failed runs:** The pass counts failed, timed out, canceled and terminated runs for the exact workflow ID in Temporal's seven days of history. At three, it posts one keyed comment on the Todo issue, assigns it to Joe and clears the delegate. The issue stays with Joe after the history expires.
- **Author turn:** 30 minutes at most. The prompt includes the issue title and description. It quotes up to ten nonempty comments from the issue feed as untrusted data, newest first, with an 8 KiB limit. The coder commits its work in `/workspace`, because `patch.bundle` holds only commits. If the run has no patch yet, a turn that runs out of time, makes no commit or has a failed manifest leaves a receipt on the issue and ends the run.
- **CI before the push (`v2.author.prePushCIEnabled`):** `author-apply` sends each verified patch to [`factory-ci-attester`](#candidate_ci_v1). The next step depends on the answer:

  | Answer | Next step |
  | --- | --- |
  | Pass | The review starts, and `pr-checks` accepts the record after the push |
  | Failed checks | The coder gets the lines that name a failure and the end of the test logs, 6 KiB at most. No review starts |
  | Refused commit, for example a change of the profile | The review starts, and `pr-checks` on GitHub runs all the checks |
  | Another commit in a run | The request starts again after one minute |
  | Outage | Four tries in about two minutes, and then the review starts |

  After 75 minutes without an answer the review starts. The result is no gate, so the run also pushes a patch that failed in the last round.
- **Review before the push:** the reviewer reads the committed candidate, and its blocking findings go back into the author's session. The review after the push is the gate. So the run pushes the patch that it has when this review fails or gives no report, and when the coder does not fix a finding.
- **Publication:** `author-apply` verifies `patch.bundle` in an empty bare repository without hooks and checks its ancestry, commit and tree. It then pushes through `factory-push-guard` with its pod certificate and a GitHub App token. No other identity may push there. A push to an open PR names the head that the run read last, so it cannot remove a later commit.
- **Delivery (`HOME-1513-1`):** the run reads the PR at each `work-item-delivery-event`, and otherwise every 5 minutes. It reads the PR every 30 seconds while a required check runs or GitHub has no merge state yet. The receiver sends the signal for each event of the PR, and `PRReviewWorkflow` sends it for each verdict that it publishes. The first fact that fits decides the next step ([table](v2/worker/specs/work_item_delivery/README.md#what-is-modelled)). A green head enters the merge queue without a separate approval. A draft, a human gate, a missing review report or a request for changes on an older head holds it. After a fault of the queue it goes back, twice at most for one head.
- **Later rounds:** a conflict, a failed required check, a request for changes or a removal by hand starts another round, two at most in a run. A round includes the CI and the review before the push, so it has up to three author turns. A `factory review` that waits for a person or for `pr-checks` starts none. After a conflict or a failed check of the merge group, the coder makes the change again on the current `main`. The prompt quotes the reviewer App or the person who asked, 8 KiB at most. It has the name of another failed check, but no name for a check of the merge group.
- **Handover to a person:** the run files a human gate and ends when the PR needs a third round or when a later round leaves no usable patch. A third removal of a green head from the queue and a refusal by the push guard have the same effect. The run also hands over before its push would replace the commit of a person.
- **Outages:** the run tries each step after a turn again for up to 24 hours. A conflict (HTTP 409) ends it at once, and the receipt of a turn without a patch gets only three attempts. If a turn of a later round fails, the run reads the PR again after 5 minutes.
- **Operator updates:** `work-item-steer` and `work-item-decide` check the operator, the head SHA, the revision and an idempotency key before they write history.
- **Stop:** a stop first raises the stop generation in PostgreSQL. The push, the write of the PR and the queue entry each reserve an intent under the current generation. The run then takes the PR out of the queue and closes it with a comment (`HOME-138-1`). It tries this for 24 hours, and an accepted stop comes before each other end of the run.

### `FactoryOrchestratorWorkflow`

The chart value `v2.factoryOrchestrator.enabled` sets `factoryOrchestratorEnabled` on `author-runner` and `author-apply`. The homelab turns it on, and then `itsaplan-reconcile` starts nothing.

```mermaid
stateDiagram-v2
  [*] --> Wait
  Wait --> Snapshot: 60 minutes, a signal or an operator update
  Snapshot --> Wait: nothing to decide, or nothing changed
  Snapshot --> Turn: a candidate, a feature request, an escalation or an instruction
  Turn --> Apply: committed intents
  Turn --> Wait: failed turn, next try after 5 minutes or later
  Apply --> Wait
  Wait --> [*]: operator stop
```

- **Concurrency:** `max_active` defaults to six open top-level runs, and it can be 8 at most. Treasury keeps the configured limit in normal mode. A projected surplus can raise `effective_max_active` to eight unless an operator pinned the limit. Reserve and exhaustion set normal delivery slots to zero. Open runs go on. The prompt and `factory-orchestrator-status` show both numbers. Each `FeatureWorkflow` can run three sub-issues at once if their areas do not overlap.
- **Settings:** the state keeps `max_active` through each ContinueAsNew. So `author-runner` sends a new default to the open run with the update `factory-orchestrator-config` after its worker starts. An operator can send the same update to set `max_active` or `heartbeat_interval`. A `max_active` from an operator is a pin, and a rollout does not change it until the operator sends `unpin_max_active`. After each accepted update the run continues as new, because an older worker cannot replay that update.
- **Candidates (`VAL-1`):** top-level `Todo` issues without a person, an open blocker or one of the labels `human`, `needs-human`, `hold`, `security` and `deferred`. `Backlog` issues and sub-issues never start here.
- **Feature requests ([HOME-2825](https://factory-plan.jomcgi.dev/factory/issue/HOME-2825#comment-42090)):** a turn also reads up to 10 top-level `Backlog` issues with the label `bosun-fr` and no hold, and stores each request's text hash in the staged snapshot (`HOME-2838`). `triage_feature_request` refuses if the issue changed after staging, admits a request to `Todo`, asks Joe a question or declines it. `author-apply` admits at most two in a UTC day, and it refuses a sensitive area. Each result is a comment on the issue that starts with `<!-- bosun-fr-status: accepted -->`, `needs_review` or `declined`, and the Discord bridge reads it.
- **Gates (`VAL-4`):** `author-apply` checks Treasury pacing at each snapshot and start. Urgent work can use the reserve unless the cluster sheds delivery. Treasury must approve the envelope, and no open run or mesh peer can work on an overlapping area. No answer from `factory-broker` or the meter starts nothing.
- **Waiting features:** a snapshot queries `feature-status` of each open feature, also of a held issue. A feature that waits for a person while no sub-issue runs holds no area and no run slot. An area of a sub-issue in progress or of a mesh peer stays busy. `FeatureWorkflow` sends `factory-orchestrator-feature-waiting` when it asks, and a start reads the feature again. A feature that waits for budget keeps its areas.
- **Unchanged portfolio:** each snapshot has a digest of what a turn decides on, without the time, the units and the quota percentage. When the last turn applied nothing and the digest is the same, the wake starts no turn. A signal, an operator update, a note, an open escalation or a feature request always starts one if there is something to decide.
- **Intents (`VAL-2`):** the actor has no credentials. `author-apply` checks each intent again and applies it: `start_feature`, `start_work_item` for one PR, `transfer_budget`, `cancel_work_item`, `request_human_choice`, `set_group` and `triage_feature_request`.
- **Names of the work:** a start or `set_group` gives an issue the key and the title of a group. Issues with one key are one group with one title. The workflow keeps at most 32 names, drops the name of finished work and reports the names in `factory-orchestrator-status`, where `t3-ate-bridge` reads them for the folders in T3 Code. Missing names alone do not wake a turn.
- **Rollout**. If the Treasury singleton has not started, both orchestrators use the same pacing rules with local broker and meter reads. Other errors stop new starts. Only Treasury transfers units between pools.
- **Escalations (`VAL-3`):** Treasury can reclaim idle units from `perf-pool` before the factory funds a feature. When the pool cannot pay, or after two wakes without an answer, Joe gets the question.
- **Failures:** after three runs without a delivery, Joe gets the issue. The factory does not restart an issue that an operator stopped until a `factory-orchestrator-human-steer` names it.
- **Outcomes:** each metered run exports `factory_v2_outcomes_total`, its settled microdollars and its review rounds. The snapshot has the last 14 days. A run ID counts once in a worker, so a restart between an attempt and its retry can count it twice.

### `PerfOrchestratorWorkflow`

One singleton picks the next experiment from each `experiment.yaml` on `main` ([RFC 4](../../docs/rfc-004-verification-guided-optimization.md) section 9; end-to-end overview in [perf-experimentation-loop.md](perf-experimentation-loop.md)).
It uses the wait, snapshot, turn and apply loop of `FactoryOrchestratorWorkflow`, with the actor template of a feature orchestrator.

```mermaid
flowchart LR
  T[TreasuryWorkflow] -->|refills on surplus| PP[(perf-pool)]
  PO[PerfOrchestratorWorkflow] -->|requests funds| T
  PO -->|start_experiment| EX[ExperimentWorkflow]
  PP -->|envelope| EX
  EX -->|end and outcome| PO
```

- **Gates (`HOME-2822-1`):** `author-apply` checks each gate in the snapshot and again at the start. A contract is a standing goal, so its issue can be `Done`. The issue must have no hold, no assigned person, no delivery run, and must not be canceled or archived. No open run or known mesh peer can work in the target area. Treasury must permit elastic work for Codex, and for the orchestrator CLI when it uses a different provider. The perf pool must hold the full budget of the contract.
- **One experiment:** `PerfOrchestratorWorkflow` runs one experiment at a time (`HOME-2822-1`). `QueryPacing` reports `elastic_concurrency` for future elastic consumers. All experiments have the workflow ID `exp/{binding}`, also those of `worker experiment start`. Temporal keeps one open run of an ID, so two starts at the same time give one experiment.
- **Explorers:** [Joe chose Codex](https://factory-plan.jomcgi.dev/factory/issue/HOME-2873#comment-42491) with `gpt-6.3-astra` on `coder-v2-systrap-r5`. The experiment orchestrator stays on `claude-opus-5-6`.
  In the contract, `execution.explorer_cli: claude` selects `claude-opus-5-6` on `coder-v2-systrap-claude-r5`. Use `execution.explorer_model` to select another model for that CLI.
  Both r5 seeds expose prior trials under `/work/history/` ([HOME-2847](https://factory-plan.jomcgi.dev/factory/issue/HOME-2847)).
  The `worker experiment start` flags `--explorer-cli`, `--explorer-model` and `--explorer-template` set the `ExperimentInput` overrides. These take precedence over the contract, then the defaults.
  Either built-in template selects its CLI. A custom template keeps the selected CLI. Changing the CLI drops the contract model.
- **Busy areas:** Temporal lists the open delivery runs. Their areas come from the tracker and from the status of `FactoryOrchestratorWorkflow`. A feature waiting for a person with no active child releases its areas. A failed feature query keeps them busy. If the list fails, exceeds the limit or omits the area of active work, nothing starts on that wake.
- **State limit:** the state always keeps the stop, the plateaus and the cooldown of each contract on `main`. When it has no room for one more, nothing starts, and the status says so.
- **Saturated target:** after a plateau or a met target, the contract waits until its target area changes on `main`. Each new run of a contract also waits 24 hours after the last one, and twice as long for each more plateau in sequence, 7 days at most.
- **Intents:** `start_experiment`, `stop_experiment`, `request_budget` and `idle`. The same contracts give no second turn for 24 hours.
- **Budget:** `tenant=homelab/factory-pool/perf` starts empty. Treasury refills it on surplus and wakes perf. A `request_budget` intent sends `RequestFunds` to Treasury. Approval triggers another snapshot at once. An experiment returns its free units to the perf pool.
- **Stale evaluator:** a Gate 1 check that exits with 70 says that the evaluator image does not belong to the tree. On the baseline, the experiment ends with `evaluator_stale`, and its contract waits without a retry until the evaluator template changes. On a candidate, it is a fault of the evaluator and no decision. Each inspection records the deployed evaluator. The singleton adopts newer numbered revisions for future experiments. `--evaluator-template` on `start` or `update` pins the template across wakes and ContinueAsNew.
- **Live replay:** a contract with `evaluator.mode: broker_replay` waits until `--replay-evaluator-template` names a template. An account below the experiment, `replay=eval`, pays for the model.
- **Operator:** `worker perf status`, `update`, `steer` and `stop`. `update` changes the templates and the heartbeat while the workflow runs. A steer that names an issue lets its contract run again. After an operator stop of an experiment, only such a steer starts it again.
- **Restart:** `worker perf start` takes the holds and the open experiment from the last closed run. The templates and the heartbeat come from its flags. When it cannot read that run, it starts nothing, and `--fresh` starts without that state. The first snapshot reads the end of an experiment that closed in the meantime.

### `ScheduledPassWorkflow`

`v2/worker/schedules/catalog.go` holds the 19 passes. Schedules are in UTC.

| Pass | Schedule | Effect now |
| --- | --- | --- |
| `github-reconcile` | Every 10 minutes | Starts or signals `PRReviewWorkflow` for each open PR, and names its merge group when that has no check |
| `itsaplan-reconcile` | Every 10 minutes | Starts work items only when the factory orchestrator is off. Otherwise Temporal pauses it |
| `session-merge-closes` | Every 10 minutes | Moves the open issues in the `Closes` lines of a merged session PR to Done. It does not keep every rule of `HOME-1572-1` (HOME-2523) |
| `orphan-sweep` | Every 2 minutes | Protocol rule 7 |
| `cluster-operator-incident` | Every 5 minutes | Files a repair for an OOM kill or a stuck claim, and choices for Joe for DiskPressure, repeated shedding or a stalled pipeline. `ClusterOperatorBlind` fires when the pass stops ([triggers](../home-cluster/ARCHITECTURE.md#capacity-and-priority)) |
| `escaped-defect-scan` | Hourly | Saves merges and Joe’s approval reviews. Reports seven-day step-ins per merged item and the 14-day escape rate for complete merge weeks |
| `fix-verdicts` | Every 10 minutes | Compares delivery metrics before filing and after a verified deployment. Writes one verdict and one keyed HOME comment |
| `delivery-metrics`, `trust-drift`, `state-machines`, `fable` | Twice daily to weekly | Read bounded evidence. The apply worker checks the result and files eligible proposals. Delivery metrics includes the former delivery health checks |
| `documentation-drift` | Daily 09:35 | The Doc Editor uses recent Markdown changes to find contradictions and compress repeated prose into tables, lists or diagrams. It keeps durable facts |
| `simplifier` | Sunday 05:35 | The Subtractor scans 14 days on `main` (up to 2,000 commits). It skips automated chart and dependency bumps. It checks up to 20 large additions and ranks up to 15 by net growth without generated files. The evidence reports scan and sample counts and truncation. Each of its two possible proposals needs unprotected regular files on `main`, a negative net line estimate and commitments to keep tests and invariants |
| `delivery-retrospective` | Paused | Needs a delivery channel for the public summary of the prior 24 hours |
| `tla-checks`, `semgrep-sync` | Paused | CI runs TLC. The worker has no finding import configuration |
| `arbiter`, `factory-memory-audit` | Paused | The arbiter needs a distinct model and queue. The audit needs Hindsight access |
| `intsec-triage` | Every 30 minutes | Finds no new finding, because no pass imports them (HOME-2507) |
| `intsec-audit` | Sunday 02:00 | Runs its turns and records no finding (HOME-2507) |

The standard artifacts service stores agent inputs, skips, results and proposal keys.
Only internal callers can use the Outcome Auditor API. Standard artifacts can
read only the `software-factory` Application in `argocd`. The worker requires
Synced and Healthy status. It checks chart receipts and Git ancestry against
deployment history. The first deployment in the latest uninterrupted sequence
that contains the fix starts the observation window (`HOME-1522-1`).

The auditor estimates revision rounds from commits where `factory review` or
`pr-checks` failed. Only `pr-checks` failures count as CI fixes. Incomplete
check history and unavailable rebase counts do not contribute to samples.

To activate `delivery-retrospective` at 00:35 UTC, map the `homelab` channel
in Bosun, configure `BOSUN_NOTIFY_URL` and the notify token for `author-apply`,
and verify delivery. Then remove the default pause in the catalog. A storyboard
reader can replace Bosun once the worker checks for that reader at preparation.

A pass of the `factory` namespace starts no turn while its provider is above the quota limit in `deploy/values.yaml`.

- **Outages and full pools:** a pass with a model turn waits up to 24 hours for its preparation and again for its apply. It waits up to one hour for its grant, its inputs, its actor and a free worker. Its schedule starts no second run in that time.
- **Limits:** Temporal ends such a run after 72 hours, and a run of a control-plane pass after one hour.
- **Pause:** a person can pause a schedule in Temporal. A worker that starts keeps that pause, and the setting `v2.schedules.paused` does not end it.

## Grants and keyed upserts

Each turn has one row in `factory_v2.turn_grant` with its atespace, actor name, actor UID, model allowlist and limits.
The broker finds the row by atespace, UID and name (`FACT-12`).
It reserves the estimated cost before it calls the provider and settles the real cost after the call.
A call that the provider refuses frees both. A call without a usage report frees its slot, and its estimate stays reserved.
A cost above the estimate is work that the provider already did. `broker_reserve_incurred` records it without a slot, and also for a grant that has ended.

| Broker answer | Cause |
| --- | --- |
| 403 `v2_grant_denied` | No actor UID, or an unknown or revoked grant |
| 429 with `Retry-After: 5` | The concurrency limit of the grant, or its spend limit, which no caller sets yet |
| 503 `v2_grant_unavailable` | A database error, or no answer within 5 seconds |

An apply worker writes to `itsaplan` with a logical key, so a retry never writes twice.
Each route takes an advisory lock and compares the digest and revision of the request. The same request returns the first result, and another request with the same key gets HTTP 409.
`chart/files/itsaplan/factory.ts` holds the routes:

- `PUT /projects/:projectKey/factory-human-gates/:gateKey`
- `PUT /issues/:issueId/factory-run-receipts/:receiptKey`
- `PUT /projects/:projectKey/factory-proposals/:proposalKey`, and `POST .../decide`
- `PUT /issues/:issueId/factory-comments/:idempotencyKey`

## Known gaps

Delete a row when its work is live.

| Gap | Effect now | Work |
| --- | --- | --- |
| Blockers | The tracker client expects blocker details that the API omits. "Start on merge" (`HOME-1741-1`) never releases a run. A run with an archived blocker waits for ever and keeps one of the two slots | HOME-2530 |
| Stop and steer | The T3 commands send another operator name than the dispatcher allows, so nobody can stop or steer a run. To take work back, remove the delegate and close the PR | HOME-2519 |
| Work that waits for Joe | A PR with a human gate gets no issue. A handover during PR delivery files an unassigned issue in Backlog, outside the Needs Joe view. A completed run without a merge can start again after 7 days | HOME-1374, HOME-2522 |
| Model re-run | The prompt does not ask a reviewer to name TLA+ models, so `model-verifier` never runs. Its list of models ([`factory-model`](harness/codex/factory-model)) names no model of v2. `pr-checks` still checks each accepted config | HOME-2504 |
| Deferred starts | Nothing starts an issue with the label `deferred` on its start date | HOME-2518 |
| Factory and perf orchestrator | No client lists the areas of mesh peers, so only the open runs show busy areas | HOME-2797 |
| Resident orchestrators | The code keeps an orchestrator parked between turns and `orchestrator-v2-r5` runs the seed with request markers, but no live park, suspend and wake cycle was verified yet | HOME-2784 |
| Perf orchestrator | Nothing started it yet. `broker-meter` must have the perf pool first | HOME-2822 |
| Experiment evaluator | Explorer seeds have no Rust compiler, so an explorer cannot build or measure its patch | [RFC 4](../../docs/rfc-004-verification-guided-optimization.md) section 7, Slice 4c |
| Agent passes | The [scheduled passes](#scheduledpassworkflow) table lists paused agents. Active proposal passes stage evidence and save applied outcomes | HOME-2910, HOME-2911 |
| Old seeds | No seed in use has the retries of protocol rule 8. The templates of all Systrap pools except `pilot-systrap` pin the seed of 2026-12-14. Its CLIs keep their own sandbox and permission prompts, so a turn there cannot write files | HOME-2509 |
| Control-plane passes | `tla-checks` and `semgrep-sync` stay paused until their runners/secret imports exist; `escaped-defect-scan` and `fix-verdicts` are wired to `factory-artifacts`, GitHub, Argo CD and itsaplan | HOME-2910 |
| INTSEC passes | No pass imports security findings, so new ones get no triage. An audit records nothing | HOME-2507 |
| Tools in a turn | No turn can read the tracker or GitHub. Coder and reviewer turns reach the code runner and the cluster reads of `factory-observe`, and only the coder gets the CI reads | HOME-2512 |
| Shared memory | No turn reads or writes Hindsight | HOME-1717 |
| Semgrep evidence | `staged off`: `semgrepAppId` is 0 | HOME-121 |
| Status pages | `factory.jomcgi.dev` has no data source, and the storyboard shows data of v1 only | HOME-2510, HOME-2498 |
| Tracker runs | Each delegation leaves a `pending` agent run, and the page Agent runs has no phase data | HOME-2521 |
| Lost CI start | Nothing starts `pr-checks` for a PR head that has no run | HOME-2514 |
| Orphan sweep | The sweep skips the coder, reviewer and INTSEC atespaces. A lost KVM coder actor keeps its worker until its lifetime limit, and a lost INTSEC actor until the next INTSEC pass. Reviewer Systrap templates have no lifetime limit, so nothing outside the actor deletes a one-shot pre-push, Codex fallback, or suspended resident reviewer whose run was terminated | HOME-2516 |
| Remains of v1 | [Check the upgrade](ARCHITECTURE.md#check-the-upgrade-from-v1-home-2515) for retained Secrets and the planner namespace. Invariants and TLA+ models still name v1 code | HOME-2515, HOME-2506 |

## Slices

Comments in code and charts cite these slices.
The [original plan](https://github.com/jomcgi-org/homelab/blob/03a9ee777b/projects/factory/v2-architecture.md) holds their exit gates and what happened to each v1 invariant.

| Slice | Scope |
| --- | --- |
| 1 | Temporal, grants, artifacts, `turn-agent`, the pools and the fork test |
| 2 | `PRReviewWorkflow` |
| 3 | `WorkItemWorkflow`, the review before the push, and the push guard identity |
| 4 | `ScheduledPassWorkflow` and INTSEC isolation |
| 5 | Bosun, `t3-ate` and the storyboard without `kagent`. Step 3, the `factory_v2` projections of the storyboard, is open (HOME-2498) |
