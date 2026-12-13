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
| itsaplan | Owns requests and run history | `chart/templates/itsaplan.yaml` | Community 1.13.0 | Issues and comments | Database, S3 and OIDC secrets |
| itsaplan-web | Renders the native issue and Agent runs UI | `itsaplan-web/` | Community 1.13.0 with the factory patch | Authorized issue and run responses | Browser session cookie |
| connector | Claims runs and reconciles delivery | `connector/` | Built from this repo | Issue text, agent output and PR state | itsaplan agent keys, projected tokens and short-lived author App token |
| taskpin | Returns the assigned main commit for an active coder or review task | `taskpin/` | Built from this repo | Actor requests | Short-lived actor JWT in transit |
| kagent | Owns agents and sessions | `chart/Chart.yaml`, `deploy/values.yaml` | Charts 1.0.1, controller fork 004cfdd39039 | Tasks and session messages | Controller ServiceAccount |
| Agent Substrate | Isolates actors and injects credentials at egress | `../home-cluster/platform/substrate/` | Fork charts 1.0.1, source `7ce6f439`; `ateapi`, `atecontroller`, `atelet` and the WorkerPool CRD from the fork at `8aafbf768247` | Workspace traffic | Actor identity and credentials scoped by policy |
| browser-comparison | Compares CLI and MCP evidence on a loopback fixture | `browser-comparison/` | See package-lock.json | Fixture HTML | None |
| toolchain | Installs local checks for the coding binding | `toolchain/` | Built from this repo | Tool downloads | None |
| t3_usage | Aggregates a supplied local T3 Codex export | `t3_usage/` | Built from this repo | Local usage deltas | None |
| push-guard | Inspects blobs before forwarding factory work branches | `push-guard/` | Live receiver hook (enabled on homelab coder pushes) | Private fingerprint index and Git objects | Upstream Git write credential |
| Codex CLI | Edits and checks the bound repository | `deploy/values.yaml`, `toolchain/` | 0.169.1 | Task and checkout | Gateway placeholders |
| codex-code-mode | Runs the Codex tool-mode trial | `codex-code-mode/` | Built from this repo | Task and checkout | Gateway placeholders |
| Claude Code | Claude harness on the live Claude relay (`broker.claude.enabled: true`) | Upstream kagent harness | 2.1.329 | Session messages | Gateway placeholder |
| acceptance | Reads the role criteria mounted with factory service configuration | `acceptance/` | Built from this repo | Reviewed role file | None |
| broker | Relays model calls and mints repository credentials | `broker/` | Built from this repo | Actor requests | Codex OAuth grant, author App private key and optional Claude OAuth token |
| reviewer | Publishes the independent required check | `reviewer/` | Built from this repo | PR content and review replies | Projected ServiceAccount token and scoped reviewer installation token |
| github-receiver | Validates signed GitHub webhooks, stores PR and check facts and wakes connector and reviewer (HOME-1096) | `github-receiver/`, `connector/cmd/github-receiver/` | Built from this repo | GitHub webhook deliveries | Webhook HMAC secret and scoped `factory-db` write login |
| GitHub | Owns PRs, checks and the merge queue | External service | Hosted | Branches and PRs | GitHub App installations |
| Hindsight | Stores reusable coding lessons | `../hindsight/` | Image 1.2.1, embeddings `mongodb/voyage-4-large`, decision model `typesafe/jev-1.14` | Recalled and retained text | Database and model credentials |
| db | The factory's CNPG Cluster (itsaplan, later the connector) and its Secrets | `db/` | CNPG operator | Database clients in the factory namespaces | Generated database logins |
| temporal-db | Dedicated PostgreSQL 16 CNPG Cluster for Temporal (Factory v2) and its credentials Secret in `factory` | `temporal-db/` | CNPG operator | `temporal-server` queries | Generated database login and Garage backup key |
| kagent-postgres | kagent's CNPG Cluster and the Secrets the factory chart reads | `kagent-postgres/` | CNPG operator | kagent controller queries | Generated database logins |
| buckets | The factory namespace's Garage bucket keys | `buckets/` | Garage | None | Garage bucket keys |
| discord | Routes mentions to Bosun | `discord/` | Built from this repo | Discord messages | Bot token and Discord memory access |
| observe | Serves read-only cluster tools (metrics, alerts, logs, rollout status, allowlisted objects, triage state, read-only SQL on factory-db) to Discord server agents (HOME-504), live cluster reads at `/repository/mcp` (`metrics`, `alerts`, `rollout_status`, `k8s_get`, `logs`, plus `ci_log` for coder) to homelab coder and reviewer (`observe.repositoryReads.homelab: true`), and read-only SQL (`factory_schema`, `factory_sql`) to planner and non-`repositoryReads` repos (HOME-1163) | `observe/` | Built from this repo | Log lines, events, object text and database rows | Projected ServiceAccount token with get and list only, no Secrets or ConfigMaps; the SELECT-only `factory_observe` login; the `bosun_reader`, `bosun_gloves_reader` and `factory_reader` logins, with SELECT on factory_connector only |
| run | Serves the static three-tool MCP server (`find_tools`, `run`, `call`) that runs agent scripts in single-use `code-runner` gVisor fork children with the caller's verified MCP rights (HOME-928) | `run/` | Built from this repo | Agent scripts, tool arguments and upstream MCP output | Projected ServiceAccount token for `ateapi`, P-384 podCertificate for `atenet-router`, and per-request caller actor JWT passed to `CreateActor` |
| alert-relay | Forwards Alertmanager notifications to Discord | `alert-relay/` | Built from this repo | Alertmanager webhooks | Discord webhook URL |
| arbiter-notices | Delivers arbiter decisions and reconciles post-merge vetoes | `arbiter-notices/` | Scheduled Python worker | Reviewer audit records, tracker comments and merged PR heads | Audit bucket, tracker coordinator, Discord alerts webhook and GitHub revert token |
| harness | Private Codex and Claude harness images with Semgrep Mandoline; a slim Hermes Agent image with the kagent fork's runner, for the homelab Discord agent (HOME-907) | `harness/` | Built from this repo on the pinned Codex and Claude harness images, Hermes Agent 0.23.4 and the fork's hermes-runner | Task and checkout; Hermes gets A2A turn text | Gateway placeholders |
| lessons | Parses and checks the optional lesson line at the end of an agent result: up to 5 `code` or `tool-usage` lessons. Builds the Hindsight retain body; the connector retains code lessons after the merge and tool lessons when the run ends ([memory.md](memory.md)) | `lessons/` | None | Agent final results | None |
| mandoline | `factory-mandoline` runs bounded, attested analysis on a pinned, clean checkout. The `mandoline` wrapper runs the free-form CLI with Git and cache hygiene, refuses edits and checkout configuration for read-only roles, appends one line of enum-only telemetry for each call to `/tmp/mandoline-telemetry.jsonl` in the actor pod, and posts the same enums to factory-broker, which exports `factory_mandoline_*` counters (HOME-1461); `mandoline/digest/digest.py` summarizes the log (HOME-1460) | `mandoline/` | Static commands in the private Codex and Claude harnesses only | Tool output and checkout | None; sends no OTLP (HOME-544-1) |
| preflight | Gives invariant agents deterministic scans and capped Workers AI triage before they read code (HOME-1438) | `preflight/` | Built from this repo; live in the weekly Fable reliability agent (`fable.workersAI: true`) | Checkout, diffs, Mandoline output and model answers | None; the egress gateway adds the Workers AI token |
| intsec-harness | Finds and verifies security bugs in one git range of one subsystem (HOME-233) | `intsec-harness/` | Fork of defending-code-reference-harness d3bea6b5793b; trailofbits/skills pinned at run time | Checkout and agent output | None; runs in the private Claude harness |
| v2 | Factory v2 components (`turn-agent`, static-config seed images, and planned Temporal/direct-ATE services; [v2-architecture.md](v2-architecture.md)) | `v2/` | Built from this repo on the pinned Codex 0.169.1 and Claude 2.1.329 harnesses | Untrusted repo, tool, and model execution inside actors | None in actors (`turn-agent` relies on gateway-injected Actor JWTs) |

## Current state

Component paths are relative to `projects/factory/`. [Deployment values](deploy/values.yaml) configure this installation.

### Umbrella chart

Argo CD installs the factory chart with the homelab binding in `deploy/values.yaml`. The chart renders itsaplan, the broker, connector and reviewer, plus kagent resources for each repository binding. Substrate, Authentik, the edge gateway, Postgres and Garage run as separate installations.

Before removing the Git values source in #7909, render both the published cutover chart and its rollback target with each archive’s own `values-homelab.yaml`. A release without the bundled file cannot render after the switch.

A binding can hold new coder claims until the issue description contains a
countable Done when list. After Joe approves the hold and the supporting chart and connector are deployed, set
`connector.bindings.<name>.criteriaHoldFrom` to the UTC activation timestamp.
Keep the timestamp fixed across restarts. The connector checks claims at or after that timestamp using the reviewer's
parser and verifies the description editor against itsaplan history. Recorded
activation follow-ups and planner filings bypass this check. Removing the
setting releases criteria holds at the next admission poll subject to the
other admission checks. Existing tracker comments and run journals persist.

After rollout, verify the binding with a new ordinary coder claim created at
or after the cutoff. Use an otherwise eligible issue with a brief and no
countable criteria, and leave a coder slot free. Check that the run waits,
posts the criteria reason once across polls, and consumes no slot. Have a
trusted editor add a countable list. On the next admission poll, check that
the same run clears its hold and starts. Record the run and poll evidence in
the activation issue.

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

A pool can scale to zero when idle. See [Worker pool autoscaling](worker-pool-autoscaling.md).

### Agent nodes

Every WorkerPool that the chart renders, and the Bosun browser, has a
required node affinity for `workers.agentNodeLabel`
(`factory.jomcgi.dev/agents=true`). The exception is the reviewer pool
(`agents.reviewer.worker.agentNodes: preferred`): it prefers agent nodes and
falls back to the workstation node when they are full (Joe, 2026-12-04,
[HOME-1659](https://factory-plan.jomcgi.dev/factory/issue/HOME-1659#comment-25241)).
A reviewer worker there brings its session snapshots and restores to that
node's disk. The snapshot Garage requires the same agent label, while `atelet`
runs on every node so `DeleteActor` can terminate actors on any node (HOME-1516).
Workers, sandbox I/O and snapshot storage stay off the operator workstation
node, whose disk also serves etcd. The broker, connector, reviewer service,
reaper and kagent controller run on any node.

```mermaid
flowchart LR
  subgraph AG[agent nodes]
    W[WorkerPool workers] --> SG[snapshot Garage]
    B[Bosun browser]
  end
  subgraph ANY[any node, workstation included]
    C[connector, reviewer, broker, reaper, kagent, Substrate API, atelet]
  end
  C -->|places actors| W
```

With no agent node, workers stay Pending and the connector's `workerWait`
holds sends. Joe asked for this on 2026-12-03 in a session (no comment
link). Labels, rollout and pool changes:
[Agent nodes](../home-cluster/README.md#agent-nodes).

### Sandbox checks

The homelab coding binding supplies the local check tools and their download policy. Its prompt directs the coder to run `toolchain/bootstrap.sh` after cloning and source the generated environment in each shell. Remote tests run in PR CI.

Chromium and the Playwright CLI support loopback screenshot capture with
`projects/factory/browser-comparison/capture.py`. Bootstrap installs the signed,
version-pinned Alpine browser and integrity-locked npm CLI in its private cache.
One 640×480 fixture capture peaked at 2.11 GiB of sampled process-tree RSS
against the coder worker's 9 GiB limit. Run
`bash projects/factory/toolchain/browser_test.sh` after bootstrap to repeat the
measurement. The sum includes shared pages in each process that maps them.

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
`Authorization: Bearer`.

Joe decided that every factory agent gets the route
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1438#comment-21666),
HOME-1458). Each agent opts in through values, and the chart defaults keep
every agent off:

| Agent | Value | Namespace |
| --- | --- | --- |
| Coder, reviewer, planner | `workers-ai` in `agents.<agent>.egress` | The binding's namespace |
| INTSEC audit and triage | `intsecAudit.workersAI: true` | `factory-intsec` |

For an agent that opts in, the chart renders the item and the policy in that
namespace and adds `workers-ai` to the Agent's `egressPolicyRefs`. An Agent
without the ref has no route. The item and the policy in `factory-r-homelab`
render without an opt-in. In `factory-intsec`, Role
`factory-intsec-secret-reader` lets Substrate's credential provider read only
Secret `factory-workers-ai`. Each namespace also needs its entry in Substrate's
`credentialProvider.namespacePolicies`.

The gateway refuses each request to `api.cloudflare.com` with 403, with one
exception: a `POST` to the homelab account's run path for
`@cf/cloudflare/clef`, `clef-flash`, `clef-omni` or `clairic`. The guard is on
the catch-all HTTPS route in
`projects/home-cluster/platform/substrate/resources/atenet-egress-config.yaml`. It
reads `destination.hostname`, the value that authorizes the request and selects
the token. A route matched by hostname misses `API.cloudflare.com`, which that
value still admits. The egress scan does not read these request bodies: its
HTTPS policy names `api.abliteration.ai` only. An INTSEC session with the
route can therefore send unpublished findings to Workers AI in a prompt.

### Memory

Coders can only recall from Hindsight. When the submitted head merges, the
connector retains its lesson. [Factory memory](memory.md) covers the coding
binding, bank configuration and recovery procedure.

### Invariant agents

**Live in homelab (`deploy/values.yaml`; off in chart defaults).** Three Claude
Code agents (`intsec`, `fable` and `arbiter`) work on the invariant catalogue
([design](../../docs/agents/invariant-agents.md)). Each has its own namespace,
atespace and broker actor, and reads the public repository from `github.com`
with no credential.

| Agent | Values key | Namespace | Model | Started by |
| --- | --- | --- | --- | --- |
| INTSEC audit and triage (Mythos) | `intsecAudit`, `intsecTriage` | `factory-intsec` | `claude-mythos-5-2` | Their CronJobs |
| Fable, reliability | `fable` | `factory-fable` | `claude-fable-5-2` | A connector planner schedule (HOME-1442) |
| Arbiter | `arbiter` | `factory-arbiter` | `claude-opus-5-5` at effort `xhigh` | The reviewer service (observe, HOME-1445) and `connector.holdArbiter` (enforce) |

The render fails unless the actor's `broker.claude.modelAllowlist` entry lists
only the agent's model. It also fails when another actor lists the Mythos or
the Fable model, or when `arbiter.model` equals `fable.model`. The broker
admits an atespace only while its agent is enabled. The Arbiter holds no
GitHub or itsaplan token, so the chart gives it no merge, approval or write
authority. `fable.workersAI` and `arbiter.workersAI` add the
[Workers AI](#workers-ai) route to that Agent. Each worker runs one
session. Fable's WorkerPool has one worker. The Arbiter's pool has three
(`arbiter.worker.replicas`): one for the reviewer's session and two for the
connector's rulings in flight. On 2026-12-05, one stuck reviewer session
held the Arbiter's only worker for 11.5 hours. No hold ruling got a task,
and the Agent's golden snapshot build waited for a free worker.
[Fable](chart/templates/fable.yaml),
[Arbiter](chart/templates/arbiter.yaml) and their
[shared template](chart/templates/_invariant-agent.tpl).

**Why.** Joe decided on 2026-12-03 to build Fable and the Arbiter now
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1438#comment-21666)).
Fable gets its own actor so that the Fable model stays with that actor
([gate decision 3](../../docs/agents/invariant-agents.md#gate-decisions)).
The Arbiter uses a different model because it never decides on its own
proposal.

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

`discord.serverAgents.homelab` is live on Hermes `0.23.4` (`claude-opus-5-5`) with per-server tools and server-locked memory ([design](discord/server-agents.md), HOME-905).

### factory_sql for factory agents

With `observe.repositoryReads.homelab: true`, the homelab coder and reviewer
get live cluster read tools at `/repository/mcp` (`metrics`, `alerts`,
`rollout_status`, `k8s_get`, `logs`, plus `ci_log` for coder), while
`factory_schema` and `factory_sql` bind to the planner and non-`repositoryReads`
repos as the `factory_reader` login (HOME-1163). The login reads a reviewed allowlist of
16 tables under row policies that hide unpublished security work. Every view,
the transcripts, the outbox and the other relations whose links no row rule
checks are withheld. One owner-run rule, `factory_reader_work_item_visible`,
decides the delivery chain, and three sets built from it once per statement
(`factory_reader_visible_work_items`, `_runs` and `_attempts`) are the only
predicates the policies use. Every policy that follows a work item, run or
attempt column tests it against the matching set
(`TestEveryLinkUsesTheVisibilityPredicate`). factory-observe refuses calls
while a readable table lacks its effective restrictive SELECT policy
(`factory_reader_policy_effective`), or while the login can skip row
security. The policy check guards against drift, not against the owner.
[Server agents](discord/server-agents.md) has the full rule.

Joe's decisions:

- Planners, triage and coders get the tools
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1163#comment-18471)).
  The reviewer gets them too, under the embargo
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1163#comment-18472)).
- Goal-check tasks may call the tools; the goal check does not change
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1163#comment-18490)).
- The storyboard's per-issue withheld flag moves into factory-db, and row
  security filters on it, in the follow-up #9106
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1163#comment-18491)).
- The reviewer may read goal-check reasons in factory-db as untrusted
  history and never restates them as its own findings
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1163#comment-18586),
  [PR comment](https://github.com/jomcgi-org/homelab/pull/9098#issuecomment-7347592266)).
- The embargo helpers answer only yes or no, by design
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1163#comment-19628),
  [PR comment](https://github.com/jomcgi-org/homelab/pull/9098#issuecomment-7353238372)).
- The scored reviewer replay runs after rollout
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1163#comment-19627),
  [PR comment](https://github.com/jomcgi-org/homelab/pull/9098#issuecomment-7351567702)).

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
   `GetTask`, `ListTasks` and `CancelTask`, and `SubscribeToTask` as
   Server-Sent Events that end with the settled task. It requires the `A2A-Version: 1.0`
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

**Live in the deployment values.** Two Deployments hold separate GitHub App
keys. Each broker checks its mounted App ID before minting a token for a
bound repository. The chart uses separate ServiceAccounts and admission rules
to limit which namespaces each broker can write. [Author broker](chart/templates/broker.yaml),
[review broker](chart/templates/review-broker.yaml) and [Secret admission](chart/templates/broker-admission.yaml).

- **Author.** `factory-broker` writes the coder's `github-git` Secret and
  serves `/github/connector-token` to the connector. It relays model calls
  using the verified actor identity and holds the provider credentials.
  `GET /v1/task-analysis-pin` uses that identity's namespace to select the
  coder or reviewer dispatcher. The dispatcher verifies the actor and returns
  the main commit pinned for its active task. [Route registration](broker/cmd/broker/main.go)
  and [pin handler](taskpin/http.go).
- **Review.** `factory-review-broker` serves reviewer token and comment
  requests from the reviewer dispatcher using the `factory-review-broker`
  token audience. The chart helper `factory.reviewBrokerBindings` adds a
  reviewer namespace per repository when review is enabled. With the planner
  enabled it also adds the planner namespace for its selected repository.
  The review broker writes read-only git tokens to `github-git` in those
  namespaces. The planner consumes the Secret without calling a reviewer
  endpoint. [Binding construction](chart/templates/_helpers.tpl) and
  [planner deployment](chart/templates/planner.yaml).

[Broker operations](broker/README.md) covers token rotation, Secret writes
and the reviewer's broker-held comment credential.

### Claude Code relay

Actors authenticate to the broker with their existing placeholders and actor
JWTs. The broker checks the JWT and model allowlist in both modes. With the
relay enabled, OAuth mode reads the mounted token and sends it as a bearer
credential with the OAuth beta flag. API-key mode reads the mounted key for
each permitted request, sends it in `x-api-key`, and omits Authorization and
the OAuth beta flag. Only the broker mounts the upstream credential.

The relay, API-key mode and advance provisioning default to off. The
software-factory Application in `deploy/application.yaml` currently loads
only public deployment values. Before provisioning, the delivery owner must
install the 1Password Operator, confirm the item has a nonempty `api-key`
field, and deploy a chart and broker image that support API-key mode.

Commit a Helm values file containing `broker.claude.apiKeyItemPath` to a
private Git repository. Keep the API key itself in 1Password. Give Argo CD
read access to that repository and allow its URL in the Application's project.
In `deploy/application.yaml`, add a Git entry to `spec.sources` with the
private repository's `repoURL`, its reviewed `targetRevision`, and
`ref: privateValues`. Append `$privateValues/factory/claude.yaml` to the
chart source's `helm.valueFiles` after the public values file, using the path
of the committed file relative to the private repository root. Sync with both
new switches off and verify Argo CD resolves both sources.

With the relay enabled in OAuth mode, set `broker.claude.provisionApiKey=true`
and sync. This adds the API-key OnePasswordItem alongside the OAuth item.
Check for a nonempty field without printing its value:

```sh
kubectl -n factory get secret factory-anthropic-api -o go-template='{{if index .data "api-key"}}ready{{end}}'
```

After this prints `ready` and the deployed broker supports API-key mode, set
`broker.claude.apiKeyMode=true` with the relay enabled. The desired manifests switch the broker
configuration and credential mount and remove the OAuth OnePasswordItem. Verify
the Application is Synced and Healthy, the broker runs the expected image,
and an allowlisted actor completes a Claude request. To revert, set API-key mode to false
with the OAuth item available. This removes the API key mount. Keeping
`provisionApiKey` enabled retains the API key's OnePasswordItem. Verify an allowlisted request succeeds with OAuth.

To downgrade to a chart that predates API-key support, remove
`broker.claude.apiKeyItemPath`, `broker.claude.provisionApiKey`, and
`broker.claude.apiKeyMode` from the effective values in the same GitOps
change that lowers the chart pin. For a pinned private values source, update
its revision and the chart pin together in the Application. The older schema
rejects all three keys, even when both switches are false.

## Identities

The connector sends fixed-field notifications to the in-cluster Discord bridge. See [activation and caller credentials](deploy/notify.md).

**Live in the deployment configuration.** The connector and reviewer
dispatchers authenticate to their respective brokers with projected
ServiceAccount tokens. Coder, reviewer and planner actors use their
namespace's git credential. Their model calls go through the author broker
with a Substrate actor JWT. The scheduled planner gets its prompt from
the connector and its repository access from the review broker.
[Deployment values](deploy/values.yaml) and [planner inputs](connector/planner.md).

### Factory front page

`factory.jomcgi.dev` shows Needs you, In flight, Shipped recently, then the
tool links (#7959). The connector serves `GET /status` on port 8082, separate
from metrics. Needs you lists Joe's tasks: active (unstarted or started,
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

The itsaplan contract is pinned to v1.13.0 commit `52f87275`: the
[project route](https://github.com/croffasia/itsaplan/blob/52f87275434853618e8852085d22461d92c33a83/apps/api/src/modules/projects/index.ts#L151)
returns assignees with `userId`, nullable `username` and `kind`, and the
[issue listing](https://github.com/croffasia/itsaplan/blob/52f87275434853618e8852085d22461d92c33a83/apps/api/src/modules/issues/index.ts#L498)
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
`If-Match` header. An edited or reordered list returns 409. The pick route is live in the deployment configuration. Landing submits picks
through its [server](../factory-landing/server.mjs) with the token projected by
its [Deployment](../factory-landing/chart/templates/workloads.yaml). Callers require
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
upstream reads; the landing status handler proxies this snapshot,
with a two-second timeout.

**Why.** The connector already has the store and coordinator read access. The
factory chart owns the connector Service and its ingress policy. The edge's
sign-in and route stay unchanged.

#### Control centre design

Factory-landing opens to Needs you on mobile. Four labelled links switch pages.
Cards stack in one column and open full-width detail. Wider screens can show
the list beside the selected item. [Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-956#comment-13667)

| Page | Data and interaction |
| --- | --- |
| Needs you | HOME assignments and ordered choices from the connector status snapshot. Open the issue or pick a choice from its displayed revision. |
| Now | Active connector work items, PR checks and current sessions. Open private transcript detail for a single coder or reviewer session. |
| Queue | Pending HOME delegations, connector admission state and GitHub merge queue state. Show what each item is waiting for. |
| Health | Connector snapshot age, writer availability and factory service health from monitoring. Show the last successful refresh when a source is unavailable. |

For Now, the proposed connector feed reads redacted kagent session events.
Landing streams them in sequence to the authenticated detail view, resumes
after the last displayed event on reconnect and closes on session completion.
Keep transcript content out of the shared status snapshot.

For every action below, landing must match the edge-authenticated subject to
Joe's configured Authentik subject and check the origin. The connector must
verify the projected token's audience and exact landing subject
`system:serviceaccount:factory-landing:factory-landing`. Tokens stay on the
server. Project a separate single-audience token file for each action. Each
landing handler uses its fixed token file. Each connector endpoint accepts
only its listed audience and rejects tokens for every other action.
Send the revision Joe saw in a quoted `If-Match`. On conflict, refresh
and require a new selection. The [pick proxy](../factory-landing/server.mjs)
is live. The remaining actions below describe the control centre design.

| Action | Connector endpoint | Token audience | Revision and effect |
| --- | --- | --- | --- |
| Pick | `POST /decide` | `factory-decide` | Compare the shown choiceRevision with the current choice list before recording the pick. |
| Steer | `POST /steer` | `factory-steer` | Match the shown work-item revision and active coder session ID. Record the direction on HOME before delivering text only to that coder. |
| Stop | `POST /stop` | `factory-stop` | Match the shown revision and active session ID before recording the request on HOME and stopping that session. A replacement session requires a fresh request. |
| Delegate | `POST /queue/delegate` | `factory-queue-delegate` | Match the HOME issue revision and confirm it is eligible and unclaimed before recording the delegation. |
| Change priority | `POST /queue/priority` | `factory-queue-priority` | Match the pending item's revision before setting its HOME priority. |
| Defer | `POST /queue/defer` | `factory-queue-defer` | Match the pending revision and record the selected earliest admission time. |
| Cancel | `POST /queue/cancel` | `factory-queue-cancel` | Atomically withdraw the identified delegation only if its current revision equals the displayed `If-Match` revision and it is still pending and unclaimed. A changed revision rejects cancellation even while the item remains pending. |
| Retry failed work | `POST /health/retry` | `factory-health-retry` | Match the failed attempt ID and revision, then enqueue one retry. Replaying the request returns the recorded result. |
| Pause admission | `POST /health/pause` | `factory-health-pause` | Match the admission-state revision before pausing new admissions. Let running work finish. |
| Resume admission | `POST /health/resume` | `factory-health-resume` | Match the paused admission-state revision before admitting eligible work again. |

On Queue, show the available actions on each pending item. On Health, link a
failed attempt to its diagnostics and present Retry only when the connector
reports it as retryable. Show the admission control beside its current state.
Confirm cancellation and admission changes with the affected scope visible.
The connector must enforce eligibility at write time and audit the operator,
target, revision and result for every accepted mutation.

Each step fits one PR:

1. Build the four read-only pages against the status snapshot, marking unavailable fields.
2. Supply queue and health detail in the connector read model.
3. Add authenticated live transcript detail with cursor recovery.
4. Connect the revision-bound pick flow to Needs you.
5. Add queued steering using the [pinned session-control spike and admission test](https://github.com/jomcgi-org/homelab/blob/9e031385175b4e5b38cf3913f0876a8cf31273a6/projects/factory/connector/session-control.md). A busy coder refuses a second send. Show the direction as queued, bind it to the HOME issue and coder attempt, and deliver it at the next turn boundary with a stable message ID. Expire it on handoff and keep the text out of the review prompt.
6. Add revision-bound stop. Persist stop intent before cancelling the bound task, poll until terminal, then delete the owned session. Keep showing stopping during reconciliation and verify worker capacity after cleanup before claiming the worker is free.
7. Implement Delegate and Change priority end to end. Test each route with its own token, every other action token, the wrong landing subject and a concurrent claim before enabling both controls.
8. Add Defer and Cancel to pending items. Race each against admission. Change priority after displaying Cancel and verify that the stale revision leaves the delegation pending.
9. Add Retry to Health and verify that duplicate clicks create one retry. Reject a queue token on the health route.
10. Add Pause and Resume with a revision check. Verify that stale tabs cannot reverse a newer decision and that resuming admits eligible work.

### Authentication

**Live in the edge configuration.** Envoy checks operator group membership
on protected browser routes. The kagent route also forwards the access token.
The connector authenticates to kagent separately using its projected
`kagent-invocation` token. [Edge session checks](../home-cluster/platform/edge/tests/oidc/session.py)
and [connector chart](chart/templates/connector.yaml).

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
computes the verdict and publishes it as the `factory review` check run
from GitHub App `jomcgi-factory-review` (App ID 5758326), which ruleset
9180009 requires alongside `pr-checks`.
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
  that digest as `basis`. An unexplained difference, an unreadable input or a missing basis
  (a State from before this change) gives the head a full review. A new agent
  prompt or reviewer image therefore gets a full review. So does an earlier
  blocking finding that needs evidence or a hold, a commit message that
  answers a finding or names an Activation, and a retry attempt. The
  reviewer still checks again the goal check, the human gate and approval,
  labels, the issue and Semgrep evidence, CI and Joe's decisions for the
  head. For a medium or high finding whose failure depends only on live rollout state,
  the prior review of this tree must explicitly classify it under REVIEW.md,
  “Clearing a finding without a fix”. For such a finding,
  a configured human approver can post the following single-line decision,
  using the exact run and result and the follow-up check specified by the prior review. Supply the RFC3339 time of the run. Other rollout evidence requires a full review.

      Decision: `ID` depends only on live rollout state. I accept RUN_AND_RESULT at TIMESTAMP. After rollout, check CHECK.

  For a medium finding about a behaviour choice, the reviewer can instead
  record the implemented option. An approver selects that exact option with
  the following comment.

      Decision: for `ID`, I choose: OPTION

  The service compares the earlier basis with the current inputs after
  excluding the new decision and revalidates the linked comment during
  assessment. Other new trusted comments trigger full review. The check summary and
  `factory_reviewer_review_sessions_total{path="reused"}` identify reuse.
  The homelab reviewer runs Claude Code 2.1.329 (`claude-opus-5-5`) on
  `projects/factory/harness/claude` for cross-family review against Codex
  coders, with independent TLA+ verification in `projects/factory/harness/model`
  (`reviewer.modelVerifierImage`). Scoped forward interdiffs (up to three files
  and 100 changed lines with patches) route to the interdiff Agent at high effort
  ([HOME-800](https://factory-plan.jomcgi.dev/factory/issue/HOME-800#comment-10837)).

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

Criterion findings advise on docs, test and spike heads
([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1127#comment-17235)).
`goalClass` in `reviewer/review/goal.go` classes each head from GitHub's
file list and the trusted issue title. The saved State keeps the class
(`GoalCheck.Class`), so a replay renders the same findings. On those heads
`goalFindings` renders a `not_met` or `unclear` criterion low, and `Assess`
keeps it low when the same criterion blocked an earlier head. The overall
finding keeps its severity. The goal check span carries `review.goal.class`.

The reviewer stores private goal replies and goal task indexes for 14 days
from first receipt. `reviewer.goalAudit.storage` selects the store
([HOME-1164](https://factory-plan.jomcgi.dev/factory/issue/HOME-1164)):

- `local`: the `factory-reviewer-goal-audit` RWO volume. It pins the
  reviewer to the volume's node.
- `mirror` (for the migration): the volume stays the source, and the
  reviewer also writes each record to the `factory-reviewer-goal-audit`
  Garage bucket. In the background it copies what the bucket lacks, at
  start and then every hour, and logs `goal audit copy: volume records=N
  ...; bucket records=N ...`. The copy retries every minute while the key
  is missing and never blocks startup or a goal check.
- `bucket` (the chart default,
  [HOME-1165](https://factory-plan.jomcgi.dev/factory/issue/HOME-1165)):
  the bucket alone, through a Garage claim. The reviewer has no volume and
  runs on any node. It prunes the bucket every hour. The chart renders no
  volume or cleanup CronJob.

The bucket name is fixed, because garage-init's expiry names it. Object
keys and retention are in `reviewer/review/audit_bucket.go`. The reviewer
prunes the bucket hourly by each object's first receipt time. garage-init
(`home-cluster/platform/garage/resources/garage_init.py`, `LIFECYCLE`) also
deletes objects at 14 days from first receipt every 10 minutes and sets a
lifecycle rule as a backstop, so retention holds after a chart rollback
removes the reviewer's prune. A missing bucket key fails goal checks as
unavailable and never stops the reviewer. The old volume, its hourly
cleanup CronJob and its NetworkPolicy carry `Prune=false`, so they stay on
the cluster after the switch. An operator deletes them after the last
mirror copy log shows equal counts:
`kubectl -n factory delete cronjob/factory-reviewer-goal-audit
networkpolicy/factory-reviewer-goal-audit pvc/factory-reviewer-goal-audit`.

Only the reviewer reads the bucket. A maintainer session reads the reasons
for a head through the connector's private reply on the HOME issue
([recipe](../../docs/agents/reference.md#private-goal-reasons),
[HOME-1365](https://factory-plan.jomcgi.dev/factory/issue/HOME-1365),
[Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1365#comment-20264)).
That path already checks the requesting account, the current head and the
completed check. Web sign-in to itsaplan admits only `factory-operators`
and authentik admins, with a second factor. The storyboard publishes no issue
comments. The goal finding text names the recipe. The reply text also stays
in the connector's `outbox` table, which the `factory_sql` readers can read
([HOME-1366](https://factory-plan.jomcgi.dev/factory/issue/HOME-1366)).

| Option | Why not chosen |
| --- | --- |
| A read tool on factory-observe or factory-mcp | Factory agents call these services, so the tool needs a new caller identity and its own head checks. |
| A session key for the bucket | A second bucket credential with no head or check proof, and a raw record holds more than the reasons. |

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

The reviewer records spec fidelity in observe mode
([HOME-1459](https://factory-plan.jomcgi.dev/factory/issue/HOME-1459)). A head
is in scope when it changes a TLA+ module, a TLC config, a `BUILD` file
beside a module, a `tla-manifest` file or a file that a
`tla-manifest.lock.json` anchors. The service compares the merge base with
the head (`reviewer/review/fidelity.go`) and reports each weakened model
check as a delta.

```mermaid
flowchart LR
  gather["gather: read merge base and head"] -->|bounded file reads| audit["FidelityAudit"]
  audit -->|kinds and paths| state["review state"]
  audit -->|kinds and paths| comment["PR comment, collapsed block"]
  audit -->|log line and counter| metric["factory_reviewer_observed_blocks_total"]
  gather -->|unchanged| verdict["human gate, findings, check conclusion"]
```

The delta kinds are `invariant_removed`, `property_removed`,
`invariant_changed`, `tlc_test_removed`, `tlc_test_changed`,
`expect_fail_dropped`, `config_removed`, `spec_removed`, `bounds_shrunk`,
`constraint_added` and `anchored_file_touched`. All but the last are a
shared contract with the deterministic tier of the Python tool that agents
run in sandboxes. That tool (`preflight/fidelity_audit.py`), the
`tla_spec_tests` macro and the lock file arrive with #9342, #9343 and #9351.
Until they land, the fixtures in `reviewer/review/fidelity_test.go` are the
contract, and a repository with no lock file anchors nothing.

The record changes no verdict
(`TestFidelityObservationLeavesTheVerdictUnchanged`). It is `unavailable`,
never clean, in these cases:

- a failed read, more than 80 file reads, more than 2 MiB read or more than
  20 locks;
- an input over a budget (`over_budget`).

Any PR author controls the parsed text, and the reviewer cannot recover from
an out-of-memory kill. So one allowance of 1,000,000 units covers a whole
audit. The audit charges each byte it parses and each byte or element it
keeps before it takes the memory. These caps apply too:

| Input | Cap |
| --- | --- |
| `.tla` module | 128 KiB |
| `.cfg` config, lock file | 64 KiB |
| `BUILD` file | 8 KiB, lines of 2 KiB, 64 bracket levels, 500 targets, 200 bytes of each attribute |
| Locks in one audit | 40, with 2,000 anchors in total |
| Deltas in one audit | 1,000 |

The audits of concurrent reviews run one at a time (`fidelityGate`), so one
audit's worst case is the service's. The `BUILD` parser's time is quadratic
in the length of an operator chain, so a file with a long line is never
parsed (`TestFidelityNeverParsesAHostileBuildShape`). Review of the audit
measured a peak RSS of 20 MiB for one audit and 50 MiB for eight concurrent
reviews. One audit can allocate about 40 MiB in total, for seven modules of
128 KiB; that is garbage, and the live heap stays under 2.3 MiB. The tests
assert the Go heap (`TestFidelityRetainedInputIsBounded`,
`TestFidelityLargestAcceptedInputsAreBounded`,
`TestFidelityBuildEvaluatorIsBounded`). The reviewer's memory limit is
256Mi. When the locks cannot be read and the head changes no model file, the
service cannot decide the scope: it logs the failure and keeps no record.

The record does not cover these, so enforcement must close them first:

| Gap | Why it is open |
| --- | --- |
| A head that passes as "Review skipped: author approves", exceeds the diff budget, or spends its attempts with no report | `outcome` does not run, so the head gets no record and the count of observed PRs misses it. |
| A changed `Next` or other operator that no invariant reaches | The audit compares only the operators that an invariant or property reaches. |
| An invariant operator in a module whose configs sit in another directory | The audit takes invariant names from the module's own directory. |
| A deleted lock, or anchors removed from a lock | A changed lock is in scope and gives no delta. |
| A `tla_spec_tests` list that the evaluator cannot read | The audit compares counts of `tlc_test(` and `expect = "fail"` only. |
| A symlinked model file | The Contents API follows the link. Enforcement must read the head tree's file modes. |

**Why.** A new gate starts in [observe mode](../../docs/agents/evolution.md#learn-without-growing-the-instructions):
it records what it would block and blocks nothing until it saw 10 PRs. The
reviewer service runs no Python, so it has a Go port of the deterministic
tier. Enforcement is a later change to the verdict logic, which the human
gate holds, and it must fail closed on `unavailable`
([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1438#comment-21666)).

With `arbiter.enabled` in the reviewer config, the service also asks the
arbiter about a head that weakens an invariant
([HOME-1445](https://factory-plan.jomcgi.dev/factory/issue/HOME-1445),
[contract](reviewer/review/arbiter.md)). The chart default is off, and the
deploy values turn it on (`reviewer.arbiter`).

```mermaid
flowchart TD
  posted["finish: check and comment posted"] -->|"own goroutine, one at a time"| proposal{"weakening deltas or changed rows?"}
  proposal -->|none| none["no session, no record"]
  proposal -->|"no delta, no protocol row"| left["record left_to_joe"]
  proposal -->|yes| own{"the arbiter's own proposal?"}
  own -->|yes| skip["record self_proposal"]
  own -->|no| session["one arbiter session for the head"]
  session -->|valid JSON answer| decided["record uphold or allow_weakening"]
  session -->|"another shape, or allow with no evidence"| invalid["record invalid"]
  session -->|"timeout, refused or failed send"| unavailable["unavailable, retry after 30 min"]
  session -->|newer head| cancel["cancel the task, delete the session, no record"]
  decided --> audit["private audit store: reply, reason, evidence_ref"]
  decided --> comment["PR comment on the next poll: decision and evidence_kind"]
```

- **After the verdict.** `review` starts the arbiter after `finish` posts
  the check and the comment. It runs in its own goroutine, one session at a
  time, and holds no review slot. No arbiter outcome is written to the check
  run or the review state: `mirror` adds the block to the PR comment alone,
  from this process or from the audit store.
- **Proposal.** The fidelity deltas except `anchored_file_touched`, and the
  `INVARIANTS.yaml` rows that the head removes or changes and that pass the
  row test. Each field is fixed text or text of the merge base: a fixed
  sentence for the kind, and the path, the declared name and the old text
  from the base. No text of the head and no PR title, description or comment
  is sent, so the prompt is the same bytes whenever it is built for a head.
- **Row test.** A row goes to the arbiter only when each of its `mechanism`
  paths is a directory that holds a TLA+ module, or a file in such a
  directory, at the merge base, `docs/THREAT-MODEL.md` at the merge base
  does not cite its ID, and none of its `mechanism` paths is under
  `humanGatePaths`. Every other changed row stays with Joe, and so does a
  row when the service cannot read the tree, the document or the rows. On
  2026-12-03 no row of the three large catalogues passes
  (`TestArbiterLeavesTheRealSecurityRowsToJoe`).
- **Who is asked about.** A branch of the bound repository by an author in
  `reviewAuthors`, `trustedCommenters` or `humanApprovers`. The service
  skips a PR whose author, head branch prefix or resolved issue creator is
  in the `arbiter.proposer*` lists, and the config needs one of those lists
  when `enabled` is true. A PR gets at most 3 sessions in one process.
- **Failures.** A refused send is `unavailable` at once. kagent's client
  reports a transport error and a 4xx or 5xx answer alike, so those get 3
  sends. An unavailable head is not asked about again for 30 minutes.
- **Sessions.** When the service gives up on a task (timeout, newer head,
  failed task lookup), it cancels the task and deletes its session. When
  kagent refuses that delete because the turn still runs, it deletes with
  force. At the first poll and every 10 minutes, a sweep deletes with force
  each of the service's Arbiter sessions older than twice the timeout plus
  15 minutes, except the session it waits on. The sweep retries a failed
  delete, and it also removes a session that a restart left (a restart that
  asks again finds the same task within one more timeout). kagent lists
  only the caller's sessions, so the sweep never sees the connector's.
- **Known limits.** The retry time, the session count and the unavailable
  outcome are in memory: a restart resets them, and the service forgets a PR
  that is no longer listed. After the 30 minutes, only a new review of the
  head asks again. A session for a PR that closes runs to its end. The
  fidelity deltas have no class test: any weakened model check is sent.
- **Record.** The audit store keeps one record for each head for 14 days.
  The PR comment shows the fixed `decision` and `evidence_kind` names. The
  arbiter's `reason` and `evidence_ref` are model text and stay private.
  `factory_reviewer_arbiter_decisions_total{binding, decision}` counts each
  record.

**Why.** [Gate decision 2](../../docs/agents/invariant-agents.md#gate-decisions)
gives an arbiter the first say on a weakened reliability or protocol
invariant, and leaves a row to Joe when its class is not clear. Observe mode
shows what the arbiter would decide before it gets any authority: the check
is posted before the service asks it (`TestArbiterLeavesTheVerdictUnchanged`,
`TestArbiterDoesNotDelayTheCheckOrHoldAReviewSlot`), and the human gate
still holds every weakened row. The prompt holds merge-base text only:
"What the agent sees" in `REVIEW.md` admits that text and no head text
(`TestArbiterPromptHoldsNoHeadText`). The notice, the veto window
and the overturn threshold are proposals in the contract for Joe to set on
HOME-1445
([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1438#comment-21666)).

### Arbiter first on coder holds

A coder turn that ends with `Factory-blocked: CLASS` holds its work item.
Before this change, only Joe's edit of the issue released a hold. On
2026-12-05, 39 of 64 open PRs were held. With `connector.holdArbiter`
on, a hold whose round pushed nothing goes to the Arbiter before Joe
([contract](connector/holdruling/contract.md),
[caller](connector/dispatch/hold_arbiter.go)). The chart default is off. The
deploy values turn it on in enforce mode.

```mermaid
flowchart TD
  hold["coder hold, round pushed nothing"] --> joe0{"Joe released it?"}
  joe0 -->|yes| resume["resume round, as before"]
  joe0 -->|no| limits{"hard limit?"}
  limits -->|yes| esc["escalate: row and issue comment, hold waits for Joe"]
  limits -->|no| task["one Arbiter task for the hold"]
  task -->|"invalid, refused, 3 failed sends or 15 min"| esc
  task -->|escalate| esc
  task -->|narrow| narrow["row, comment, resume round with the instruction"]
  task -->|relax| relax["row, marked comment, resume round"]
  relax --> review["goal check: named criteria become low deferred findings"]
  review --> follow["merge, then one follow-up issue per moved criterion"]
```

- **Rulings.** `relax` moves named open goal criteria to a `follow_up` or an
  `activation` step. `narrow` gives the coder one scope instruction.
  `escalate` leaves the hold for Joe. Joe's edit or PR comment still
  releases any hold first.
- **Hard limits, in code.** These escalate with no session: a
  `ci-unreadable` hold, a `human` or `needs-human`
  issue label, a changed `REVIEW.md`, `.github/CODEOWNERS`, `AGENTS.md`,
  `INVARIANTS.yaml` or `docs/THREAT-MODEL.md`, a human gate, a blocking or
  review-cap-deferred security, exposure, boundary, invariant or Semgrep
  finding, a completed review with no readable state or an incomplete one,
  and a follow-up that an earlier ruling filed. A PR hold label already
  stops the hold poll. A review still running is no limit: the hold gets no
  row until the review completes. The connector checks the limits again
  before it records a relax or narrow.
- **Holds with no PR.** A coder can hold before it opens a PR. On
  2026-12-05, 22 of 52 rulings were such holds, and each went to Joe
  unread. The connector now keeps the coder's explanation in
  `work_item.blocked_reason` and quotes it to the Arbiter. With no PR there
  is no open criterion, so a relax fails the answer check and escalates.
  Only `narrow` (an instruction that settles the question inside the
  issue's goal) or `escalate` applies. A narrow carries no authority to the
  reviewer: the PR it leads to gets the full review.
- **Scope of a relax.** The connector reads the open set from the
  reviewer's persisted state of the held head (`factory-review:state`), never
  from the summary's prose: only blocking findings whose ID is exactly
  `KEY:goal:criterion-N`. A relax may name only those. It never moves the
  stated problem, a code finding or a security finding, and the contract
  forbids moving a criterion that restates the stated problem.
- **Issue text.** The row keeps the digest of the issue description read
  before the first send. The relax marker carries that digest. A changed
  description before the send or before the ruling escalates
  (`issue_changed`).
- **Once per hold.** One `hold_ruling` row per work item and hold time is
  the audit record: class, head, open criteria, issue digest, task, sends,
  decision, cause, moves and reason. Each ruling posts one issue comment.
  `factory_connector_hold_rulings_total{decision, cause}` counts them.
- **A few at a time.** At most `maxInFlight` (2) rulings run at once. A
  hold over the bound makes no row, so it keeps its one ruling for a later
  poll. When Joe or a pushed head releases a hold while its ruling runs,
  the row records `abandoned` and the connector cancels the task.
- **Sessions.** A decided or abandoned ruling deletes its session without
  force, which kagent refuses while a cancelled turn still runs. The
  connector's session sweep (every 10 minutes) deletes with force each of
  its Arbiter sessions that is older than `timeout` and that no pending
  ruling records. This also retries a failed delete and removes the session
  of an ambiguous send whose ruling timed out
  ([sweepArbiterSessions](connector/dispatch/sessions.go)).
- **Fail closed.** An answer in another shape, a refused send, 3 ambiguous
  sends, a task that ends without an answer and no answer within
  `timeout` (15 min) each escalate.
- **How the reviewer trusts a relax.** With `holdRulings` (the chart sets it
  with `connector.holdArbiter`), the goal check reads the issue's comments.
  It trusts a comment only when its first line is the
  `factory-arbiter-ruling` marker for this issue, the `factory-coordinator`
  agent account posted it, nobody edited it, and its digest matches the
  current issue description. The connector breaks the marker in every other
  comment it posts. A head that touches a human-gate path, `INVARIANTS.yaml`
  or the threat model reads no ruling. A named criterion that the goal check
  finds `not_met` or `unclear` becomes a low deferred finding, so the merge
  files a follow-up issue for it. The goal check's answer cannot set this.

**Why.** Joe decided "Arbiter first" in session on 2026-12-05: most holds
that pushed nothing are goal-check findings the coder cannot meet, such as
a live rollout check or an out-of-scope criterion. The reviewer's finding
already asks for a move "in the issue text or a linked trusted decision",
and the coder cannot edit the issue. The Arbiter's relax is that decision,
scoped to the criteria it names. The hard limits keep the gate, security
and invariants with Joe (REVIEW.md "Joe decides"), and the policy files are
human-gate paths: `connector/holdruling/**`,
`connector/dispatch/hold_arbiter.go` and `reviewer/review/hold_ruling.go`.

The connector checks for holds before enqueue. Other authors can request
auto-merge on their own PRs. The reviewer checks the queued head again
when reporting on the merge group. If the head loses its passing verdict,
the reviewer fails the group on its next poll and the queue drops it.
A poll that cannot read the queued PR's review state, for example at the
GitHub rate limit, posts no group conclusion and the next poll tries again
(HOME-751). A group with no posted check waits; if no poll can read the
state, the queue's own check timeout drops the PR. A group that already
passed keeps its pass while reads fail, and the next readable poll fails it
if the head stopped passing.
The organization-admin bypass covers Joe's emergency access and the chart
version write-back.

## GitHub webhook receiver

```mermaid
flowchart LR
    repo[jomcgi-org/homelab repository webhook] --> edge[Cloudflare]
    edge --> hook["POST /webhooks/github · signature required"]
    hook --> db[(factory-db)]
    db --> reviewer[Independent reviewer]
    db --> connector[Connector]
```

### Authenticate before storing

One plain repository webhook on `jomcgi-org/homelab` sends all events with
one secret. Joe chose it over two App webhooks on 2026-12-03
([HOME-1096](https://factory-plan.jomcgi.dev/factory/issue/HOME-1096)).
The 1Password Operator delivers the secret from the `factory-github-webhook`
item (`githubReceiver.webhookItem`) to the receiver. The webhook sends all
events as JSON. The receiver stores `pull_request` (with labels and draft
state), `pull_request_review`, `check_run`, `check_suite`, `status`,
`merge_group` (with the PR number from its queue ref), `push` and
`issue_comment` on PRs, and answers 204 to other signed events without
storing them. Each fact records `received_at`, so consumers can measure the
time from an event's commit to their action. Bound the request body to 25 MiB while reading,
including chunked requests. Before parsing JSON, compute HMAC-SHA256 over
the exact request body bytes and compare the digest in constant time with
the hex digest in `X-Hub-Signature-256` (required prefix `sha256=`).
Validate the allowed repository and the event shape. Repository webhooks
send no installation, so the receiver does not check one. Require a valid delivery GUID in `X-GitHub-Delivery`.
Return empty responses with fixed status codes (413 for oversize, 401 for
signature failure, 400 for malformed input, 503 for storage failure).
GitHub does not retry a failed delivery, and each CI run sends a burst of
check and status events. Each pod bounds the request bytes it holds (64 MiB),
not the request count, and a request waits up to 5 s for room before 503.
The receiver is stateless and receipts are idempotent, so it scales out: an
HPA keeps 2 to 6 replicas on CPU, and a PodDisruptionBudget keeps one up
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1096#comment-21505)).
Keep payloads, private issue text, signatures and internal errors out of
public responses and PR comments. Store only the fields consumers need.

### State and wakeups

In one PostgreSQL transaction insert a receipt unique on the delivery GUID
(the `app` column holds the constant 0), update the affected state and signal its consumers. A receipt conflict
is a successful no-op. Acknowledge with 204 after commit. Failure rolls back
the receipt with the state so a redelivery can succeed. A redelivery or a
second event about the same change can arrive with a new GUID, so upserts
also use GitHub object keys.

- Key a PR by (repository ID, PR number). `pull_request` records lifecycle,
  base and current head SHA. Key head facts by (repository ID, full SHA).
  `pull_request_review` records review ID, state and reviewed commit under
  the PR. Apply a review to the head it covered.
- Under the head key, upsert `check_run` and `check_suite` by their respective
  IDs and `status` by (context, creator login, read from the webhook `sender`), retaining the latest status ID
  per pair so consumers can select the trusted creator. `merge_group`
  tracks the queue's synthetic head and its lifecycle separately from PR heads.
  For `push` to `refs/heads/main`, advance the stored ref only when its
  current SHA matches the delivery's before SHA. Reconcile gaps from GitHub.
- Serialize updates per object. Compare source versions or update times before
  replacing facts. Ignore older versions and identical repeats. On ambiguous
  ordering, mark the object for a GitHub refresh before acting. A delayed
  check on a superseded SHA updates only that SHA's facts.
- Advance a durable change version only for a state transition. Use transactional
  PostgreSQL NOTIFY so wakeups become visible after commit. Each consumer reads
  changed rows against its own checkpoint, rechecks the current head and existing
  gates, and advances its checkpoint after idempotent processing. On restart
  or a missed signal, replay from the checkpoint. The receiver has no review
  or enqueue authority. See [Merge authority](#merge-authority).

### Reviewer wakeups

With `reviewer.githubStateWakeups`, the reviewer LISTENs on `github_state`
and reads facts above its row in `github_consumer_checkpoint`. Joe chose
webhook-native GitHub interactions on 2026-12-03
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1096#comment-21500)).

```mermaid
flowchart LR
    n[NOTIFY github_state] --> d[wait 250 ms for the burst]
    d --> f[read facts above checkpoint]
    f --> m{map to PRs}
    m -->|PR numbers, head SHAs| t[focused tick: reread only those PRs]
    m -->|merge group with no PR| r[full reconcile]
    t --> c[save checkpoint]
    t -->|a PR unread| u[retry it from memory every 30 s]
    r --> c
    p[poll interval] --> r
    s[review slot frees] --> t
```

A fact is a hint, not state: the focused tick rereads each named PR from
GitHub and applies the existing gates, so a stale or repeated fact costs one
read and acts on nothing old. The reviewer's own check runs and comments do
not wake it. A focused tick lists the open PRs, for shared heads, but reads
no other PR's review state, and other PRs' merge groups get no conclusion
until their own fact or the next reconcile. When a review ends, a focused
tick on that head and on heads that waited for a slot enqueues the pass or
starts the next review. The checkpoint moves after each batch; a PR that a
pass could not read waits in memory for a retry every 30 s, so one
unreadable PR never hides newer facts. The reconcile runs at start and
every `reviewer.intervals.poll`; it repairs missed deliveries and covers
unread PRs after a restart. A full pass over 100+ open PRs takes minutes,
and the engine runs one pass at a time, so the reconcile rereads the open
PRs in chunks of 10, newest first, and handles new facts between chunks. Every sixth
reconcile is one full pass, which also refreshes the queue snapshot. GitHub's merge queue read can lag
a `merge_group` event, so the group's PR gets two more focused ticks 15 s
and 45 s later. One reviewer replica consumes facts; its engine state is
in memory ([HOME-1435](https://factory-plan.jomcgi.dev/factory/issue/HOME-1435)
tracks sharing work across replicas).

### Connector wakeups

With `connector.githubStateWakeups`, a NOTIFY on `github_state` starts a
connector tick at once (after 250 ms for the rest of a burst). The tick's
first GitHub phase reads facts above the `connector` row in
`github_consumer_checkpoint`. In one transaction it makes each open owned
PR that a fact names due for its delivery and human-gate polls, and moves
the checkpoint. PR, review, comment and merge group facts name a PR by
number; check and status facts name its head or merge group SHA. The polls
then read GitHub and apply the existing gates in the same tick, so a fact
schedules work and never acts by itself. `connector.intervals.reviewPoll`
stays as the reconcile for missed deliveries. The connector stays a
single writer; [HOME-1435](https://factory-plan.jomcgi.dev/factory/issue/HOME-1435)
tracks consumers that share work across replicas.

### Routing and recovery

Stage through GitOps under the [repository boundaries](../../AGENTS.md#boundaries).
Provision the database schema, scoped roles and the signing secret first.
Deploy the receiver with network policy allowing ingress from the edge proxy
and database access from the receiver. Verify signed, duplicate and invalid
deliveries internally. The [platform edge policy](../home-cluster/platform/REVIEW.md)
requires Authentik except on routes Joe names. On 2026-12-03 Joe approved
this route as one
([HOME-1096](https://factory-plan.jomcgi.dev/factory/issue/HOME-1096)):
`https://github-hooks.jomcgi.dev/webhooks/github` has no Authentik. The edge
admits only POST to that exact path from GitHub's `hooks` ranges
(`https://api.github.com/meta`), and the receiver still requires a valid HMAC
signature. Other methods and paths answer 404; callers outside GitHub's ranges
get 403 ([route and policy](../home-cluster/platform/edge/chart/templates/github-hooks-route.yaml)).
Compare stored facts with GitHub,
then enable consumer wakeups. Both consumers reconcile active PRs, heads,
queue groups and main against GitHub roughly every 10 minutes to repair
missed deliveries. To roll back, restore polling, disable the repository
webhook and remove the route before withdrawing the receiver. Receipts and projected
state remain in factory-db for inspection.

## Direction

| Direction | Tracks | State |
| --- | --- | --- |
| Build the factory-landing control centre in single-PR steps. | [HOME-957](https://factory-plan.jomcgi.dev/factory/issue/HOME-957) | designed |
| Let Joe triage from Discord or start urgent work on reserved capacity. | [HOME-314](https://factory-plan.jomcgi.dev/factory/issue/HOME-314) | step 1 enabled in [homelab values](https://github.com/jomcgi-org/homelab/blob/8588f9335437bac194ee2db3b744600017c59f0a/projects/factory/deploy/values.yaml#L479-L480) (`discord.operator.enabled: true`) |
| Deliver private goal-assessment reasons to the delivery owner. | [HOME-251](https://factory-plan.jomcgi.dev/factory/issue/HOME-251) | private reasons enabled in [homelab values](https://github.com/jomcgi-org/homelab/blob/8588f9335437bac194ee2db3b744600017c59f0a/projects/factory/deploy/values.yaml#L403-L404) (`reviewer.goalReasons.enabled: true`) |
| Verify the factory App author when adopting a PR. | [#7920](https://github.com/jomcgi-org/homelab/issues/7920) | live |
| Remove third-party Apps from the merge trust path. | [#7921](https://github.com/jomcgi-org/homelab/issues/7921) | designed |
| Move CI and the registry into the cluster and scope the chart write-back identity. | [#7922](https://github.com/jomcgi-org/homelab/issues/7922) | designed |
| Isolate fork PRs. Agents preview pages locally (HOME-877), so no public preview host is planned. | [#7923](https://github.com/jomcgi-org/homelab/issues/7923) | designed |
| Enforce the spec fidelity gate after it observed 10 PRs. | [HOME-1459](https://factory-plan.jomcgi.dev/factory/issue/HOME-1459) | observe mode |
| Give `reviewer.arbiter` an effect after Joe sets the notice, veto window and overturn threshold (`connector.holdArbiter` is live in enforce mode). | [HOME-1445](https://factory-plan.jomcgi.dev/factory/issue/HOME-1445) | `reviewer.arbiter` observe; `connector.holdArbiter` live enforce |
| Replace `kagent` and custom reconcilers with Temporal, direct Agent Substrate actors, native CLI session resume, and keyed `itsaplan` upserts. | [v2-architecture.md](v2-architecture.md) | designed |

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
3. Garage and the factory CNPG cluster. Garage keeps two copies of each object across three nodes.
   In [consistent mode](../home-cluster/platform/garage/resources/garage.toml#L13-L23),
   reads need one replica and writes need both. With one node down, reads can
   continue, but writes to partitions on that node must wait for its return.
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
- **Mandoline and TLA+ in review.** Homelab sets `reviewer.harnessImage` to
  `ghcr.io/jomcgi/homelab/projects/factory/harness/claude` (Claude Code 2.1.329,
  `claude-opus-5-5`, read-only `mandoline`) for cross-family review against
  Codex coders, and `reviewer.modelVerifierImage` to
  `ghcr.io/jomcgi/homelab/projects/factory/harness/model` for independent TLA+
  verification (HOME-1384). Setting `reviewer.harnessImage` empty restores the
  default harness for new reviews while keeping existing findings.
- **Reviewer.** The reviewer App `jomcgi-factory-review` posts the required
  `factory review` check (`k8s-homelab/factory-review-gh-app`). Joe granted
  Issues and Pull requests write for PR comments and inline findings (HOME-73)
  and granted Contents write on 2026-11-29 so `reviewer.commentContentsWrite: true`
  is live and resolves cleared review threads (HOME-952). Joe requests auto-merge
  for his own PRs; the connector enqueues factory PRs ([Merge authority](#merge-authority)).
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

## Factory trace reads

With `observe.traces.enabled`, factory-observe exposes `traces` for span summaries and `trace` for a parent-linked span tree. Both query the Honeycomb environment across service datasets with a fixed factory environment filter. Activation requires a key with Run Queries permission and access to the Honeycomb Query Data API. Honeycomb documents the Enterprise plan requirement in its [query result provider documentation](https://github.com/honeycombio/terraform-provider-honeycombio/blob/main/docs/data-sources/query_result.md).

## Homelab coder tracker access

Both homelab values files ship the tracker entry disabled. After Joe records
the scoped exception under `REVIEW.md`, a compatible chart is deployed and the
HOME API is ready, uncomment the entry in both files and sync. Remove the entry
before reverting to a chart pin that does not support it.

PostSync bootstrap provisions the HOME-only `homelab-codex-reader` with
`work_items` read access and no triggers. The coder binds only `get_issue`
and `list_issue_activity` through the API's private `/mcp/reader` route.
That route calls the upstream MCP endpoint with the injected bearer and returns
only quoted JSON inside an untrusted block, escaping delimiters and line breaks.
The reviewer uses its own binding.

Bootstrap writes the bearer header into a named Secret in the coder namespace.
The staged gateway policy permits the private API service on port 3000. The public gateway continues to deny
`/backend/mcp`. Disabling the entry and pruning removes the coder binding and
gateway access. Bootstrap retains the tracker account and its original key
Secret. Revoke the key in the tracker when retiring the identity.

After sync, confirm PostSync populated the injectable reader Secret without
printing its contents. Start a fresh coder dispatch and verify prompt validation
passes. From that dispatch, list tools on the tracker server and confirm the
list contains exactly `get_issue` and `list_issue_activity`. Call each with a
HOME issue and verify both replies contain quoted data in the untrusted block.

### Role acceptance criteria

The three `chart/<role>.acceptance.txt` files sit beside the prompts in
`chart/values.yaml`. Keep one stable ID and one verifiable check on each
line, separated by a space, with at most ten lines per role. Edit these files
through the usual chart review. The service reads the mounted ConfigMap on
each new check. A missing file produces a warning and the run continues.
An absent or unreadable file keeps existing role failures open. To retire a
criterion, remove its ID from the reviewed file and keep the file mounted.
The next live review withdraws that finding. Policy changes preserve issue history.

The PR goal reviewer checks coder criteria alongside the numbered issue list.
Each failed role check has its own finding and private reason. The issue keeps its own overall verdict. Scheduled planner
and triage runs receive their criteria before returning results. The connector
checks proposal format and triage actions as it processes those results and
records the failed ID in the run and reports its reason to the tracker. Add a matching result check
in `connector/dispatch/planner.go` when adding a scheduled-role criterion.

### Regression comparison publisher

Before publisher installation, BuildBuddy runs the comparison and logs its
unattested result. The reviewer accepts evidence only from the configured
publisher. The Regression comparison workflow runs the base branch's driver for pull
requests into main. Its pr-checks job mounts each revision read-only in a
network-disabled container. Python runs the changed node directly, including
when its Bazel registration exists only on the head. Go checks the active test file list on each revision. Vitest runs one named case from the changed file with dependencies installed from the base manifest. All three runners
produce process-reported outcomes. The reviewer can publish an advisory
for two reported passes; independent execution proof is unavailable. A separate GitHub-hosted
job publishes the result to the head. It checks out no repository content.

The factory App cannot write GitHub workflows. Once this revision is on main,
a workflow-authorized maintainer creates `regression-comparison.yml` in
`.github/workflows` through reviewed delivery. Copy it from
`projects/factory/reviewer/regression-comparison.workflow.yml`.
Verify the two files with `cmp` before enabling the binding.

Before enabling the publisher, the delivery owner installs a dedicated GitHub
App with Checks write access to this repository. Restrict the
`regression-publisher` GitHub environment to the main branch. Store the App
ID in its `REGRESSION_APP_ID` variable and the private key in its
`REGRESSION_APP_PRIVATE_KEY` secret. Keep the key exclusive to this publisher.
After the first completed comparison, set the homelab reviewer binding's
`regressionAppId` to the numeric publisher ID through GitOps. Missing or
unusable receipts leave review and enqueue available under their existing gates.
If a pass/pass receipt arrives after completion, the reviewer adds a notice
to the selected test line on the completed check.
Verify a pass/pass finding and a review without a receipt. To revert, remove
the binding field, disable the workflow and revoke the key. Existing checks
remain on their commits.
