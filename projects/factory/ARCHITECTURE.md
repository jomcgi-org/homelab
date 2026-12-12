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

## Current state

Component paths are relative to `projects/factory/`. [Deployment values](deploy/values.yaml) configure this installation.

### Umbrella chart

Argo CD installs the factory chart with the homelab binding. See [Umbrella chart](chart/umbrella.md).

### Worker reaper

The reaper records worker assignments against connector attempts. See [Worker reaper](connector/worker-reaper.md).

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

The connector uses separate identities to claim coding work and coordinate issue updates. See [itsaplan](itsaplan-web/connector-identities.md).

## Findings that shape the design

<a id="connector"></a>

The findings distinguish verified observations from inferences. See [Findings that shape the design](design-findings.md). See also the [connector architecture](connector/ARCHITECTURE.md).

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

The front page shows Needs you, In flight, Shipped recently and tool links. See [Factory front page](../factory-landing/front-page.md).

#### Control centre design

See [Control centre design](../factory-landing/front-page.md#control-centre-design).

### Authentication

**Live in the edge configuration.** Envoy checks operator group membership
on protected browser routes. The kagent route also forwards the access token.
The connector authenticates to kagent separately using its projected
`kagent-invocation` token. [Edge session checks](../home-cluster/platform/edge/tests/oidc/session.py)
and [connector chart](chart/templates/connector.yaml).

## Merge authority

The reviewer reports a verdict, the connector enqueues the PR and GitHub merges it. See [Merge authority](reviewer/merge-authority.md).

### Arbiter first on coder holds

See the [arbiter contract](reviewer/merge-authority.md#arbiter-first-on-coder-holds).

## GitHub webhook receiver

The receiver authenticates deliveries before storing them and waking consumers. See [GitHub webhook receiver](github-receiver/webhook-delivery.md).

### Authenticate before storing

See [Authenticate before storing](github-receiver/webhook-delivery.md#authenticate-before-storing).

### State and wakeups

See [State and wakeups](github-receiver/webhook-delivery.md#state-and-wakeups).

### Reviewer wakeups

See [Reviewer wakeups](github-receiver/webhook-delivery.md#reviewer-wakeups).

### Connector wakeups

See [Connector wakeups](github-receiver/webhook-delivery.md#connector-wakeups).

### Routing and recovery

See [Routing and recovery](github-receiver/webhook-delivery.md#routing-and-recovery).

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

### Discord operator session

Each thread under a configured parent channel has its own operator session. See [Discord operator session](discord/operator-session.md).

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
