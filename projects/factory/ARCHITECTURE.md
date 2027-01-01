# Factory architecture

The factory runs on the home cluster and delivers reviewed changes for
maintainers who delegate repository work in itsaplan. Temporal workers run each
work item, review and scheduled pass, and each model turn runs in its own Agent
Substrate actor. Two credential brokers hold the model logins and the keys of
the author App and the reviewer App. GitHub enforces the required checks before
a merge. This page describes the services, their trust boundaries and the merge
rules. [v2-architecture.md](v2-architecture.md) describes the workflows and the
turn protocol, and [Retired factory v1](#retired-factory-v1) lists what v1 left
behind.

```mermaid
flowchart LR
  github["GitHub: untrusted diff"]
  subgraph cluster["Factory home cluster"]
    recv["webhook receiver: HMAC secret"]
    plan["itsaplan: untrusted issue text"]
    work["Temporal workers: App tokens, tracker key"]
    actor["actor: untrusted turn, no credential"]
    broker["author broker: model logins, author App key"]
    review["review broker: reviewer App key"]
    guard["push guard: private index"]
  end
  github -->|signed webhook| recv
  recv -->|workflow signal| work
  plan -->|delegated issue| work
  work -->|create, delete| actor
  actor -->|model call with actor JWT| broker
  actor -->|result files through factory-artifacts| work
  broker -->|author App token| work
  review -->|reviewer App token| work
  work -->|verified branch| guard
  guard -->|git push| github
  work -->|PR, check, comment, queue entry| github
  work -->|run receipt| plan
```

## Components

Component paths are relative to `projects/factory/`. The coder is the model
turn of a work item, and the reviewer is the model turn of a review. A pod
certificate is a client certificate of `podidentity.podcert.ate.dev`.

These components run in the cluster:

| Component | Role | Code | Untrusted input | Credentials held |
| --- | --- | --- | --- | --- |
| v2 | Temporal server, six workers, `factory-artifacts`, `factory-ci-attester` and the actor seeds ([list](v2-architecture.md#topology-and-trust-boundaries)) | `v2/` | Issue and PR text, actor output | Named in that list. An actor holds none |
| itsaplan | Owns the issues, delegations and run receipts. Community 1.13.0 | `chart/templates/itsaplan.yaml`, `chart/files/itsaplan/` | Issues and comments | Database, S3 and OIDC Secrets |
| itsaplan-web | Serves the tracker's web app with the factory patch | `itsaplan-web/` | Issue and run responses | None. The browser holds the session cookie |
| broker | `factory-broker` relays model calls and mints author App tokens. `factory-review-broker` mints reviewer App tokens and writes PR comments | `broker/` | Model requests of actors | Codex grant, Claude token, author App key and a ledger login in the first. Reviewer App key in the second |
| push-guard | Scans each new Git object of a factory branch, then forwards the push ([details](push-guard/README.md)) | `push-guard/` | Git objects | Private fingerprint index, and the GitHub token of a push in transit |
| github-receiver | Checks and stores each webhook delivery and wakes the PR's workflow | `github-receiver/` (image), `connector/cmd/github-receiver/` | GitHub webhook bodies | Webhook HMAC secret, `factory-webhook-db` login, pod certificate. The `factory_migrator` login only in an init container ([migrations](v2-architecture.md#databases)) |
| observe | Serves read-only cluster and database tools over MCP | `observe/` | Log lines, events, object text and database rows | ServiceAccount token without Secret access, SELECT-only database logins, BuildBuddy key |
| run | Runs agent scripts in single-use gVisor fork children with the caller's MCP rights (HOME-928) | `run/` | Scripts, tool arguments and tool output | ServiceAccount token for `ateapi`, pod certificate, and the caller's actor JWT in transit |
| discord | Holds the code of the Discord bridge and the Hindsight page, which [Bosun](../bosun/ARCHITECTURE.md) deploys | `discord/` | Discord messages | Bot token, Discord memory key, archive login, Joe's Discord user ID, Kubernetes API token for `TokenReview`, and tokens for `factory-artifacts` and `api.ate-system.svc` |
| alert-relay | Forwards Alertmanager notifications to Discord, in namespace `prometheus` | `alert-relay/` | Alertmanager webhooks | Discord webhook URL |
| db | CNPG Cluster `factory-db`: the tracker, the turn ledger, webhook facts, v1 history, Hindsight, trips and the Discord archive | `db/` | Queries of the factory services | Generated database logins, Garage backup key |
| temporal-db | CNPG Cluster for Temporal | `temporal-db/` | Queries of `temporal-server` | Generated database login, Garage backup key |
| buckets | Declares the Garage bucket keys and the tracker's OIDC Secret, which other namespaces fill | `buckets/` | None | Garage bucket keys, OIDC client secret |
| harness | Builds the `model-verifier` sidecar (`harness/model`) and layers of the seeds: Go, Python and Go modules (`harness/claude`), and the Codex model catalog, TLA+ and explorer commands (`harness/codex`) | `harness/` | Model files of a PR | None |
| Agent Substrate | Isolates actors and adds credentials at egress. [docs/forks.md](../../docs/forks.md) has the fork pins | `../home-cluster/platform/substrate/` | Actor traffic | Actor identity, and the credentials that policy grants |
| GitHub | Owns PRs, checks and the merge queue | External service | Branches and PRs | GitHub App installations |

No deployment runs the components below:

| Component | What it is | What still needs it | Untrusted input | Credentials held |
| --- | --- | --- | --- | --- |
| connector | The v1 dispatcher ([architecture](connector/ARCHITECTURE.md)) | Live programs import its packages `provenance`, `itsaplan`, `kagent` and `notify`. `connector/image` builds the image of `factory-observe`, the Discord bridge and the Hindsight page. Invariants, TLA+ models and CI name the rest (HOME-2506) | None | None |
| reviewer | The v1 reviewer | `pr-checks` runs `reviewer/cmd/check-invariants`. Invariants and CI name the rest (HOME-2506) | `INVARIANTS.yaml` files of a PR, in CI | None |
| acceptance, lessons | The role criteria and lesson lines of v1 | Only the two programs above import them (HOME-2506) | None | None |
| taskpin | A broker route that returned the main commit of a v1 task | The broker still registers the route, and nothing calls it (HOME-2506) | Actor requests | Actor JWT in transit |
| preflight | Scans and capped Workers AI triage for invariant agents (HOME-1438) | No v2 pass runs it (HOME-2509) | Checkout, diffs and model answers | None |
| mandoline | Wrapper of the Semgrep Mandoline CLI | The broker imports `mandoline/telemetry`. CI builds three images with the CLI and publishes none. No v2 seed holds it | Tool output and checkout | None |
| intsec-harness | Finds and verifies security bugs in one git range (HOME-233). A fork of defending-code-reference-harness d3bea6b5793b | An operator starts it by hand in the last published Claude harness image | Checkout and agent output | None |
| arbiter-notices | Posts Arbiter decisions and reverts a vetoed merge | It is not finished, and it reads audit records that only the v1 reviewer wrote (HOME-1467) | Audit records, tracker comments and merged heads | None until it is deployed |
| toolchain, browser-comparison | Install the lint tools and a browser in a sandbox | `pr-checks` tests them when they change. A v2 actor cannot use them ([Checks in a turn](#checks-in-a-turn)) | Tool downloads, fixture HTML | None |
| t3_usage | Adds up a local T3 Codex export ([steps](token-usage.md#local-t3-codex-export)) | A maintainer runs it on a workstation | Local usage records | None |

## Installation

### Umbrella chart

The Argo CD Application `software-factory` installs the factory chart
([Application](deploy/application.yaml), [values](deploy/values.yaml)). The
chart renders these parts:

- the v2 control plane: Temporal, six workers and two artifacts services
- `factory-broker`, `factory-review-broker` and the push guard
- the webhook receiver, `factory-observe` and `factory-run`
- itsaplan

Agent Substrate, the worker pools, Bosun, Authentik, the edge gateway,
PostgreSQL and Garage are separate installations.

**Repository bindings.** One entry of `repositories` binds one repository. It
makes two namespaces that Argo CD never prunes: `factory-r-homelab` and
`factory-r-homelab-review` for this repository. Agent Substrate uses the same
names as atespaces. The coder runs in the first one and the reviewer in the
second one. The push guard of the repository runs in the first namespace.
The brokers mint tokens only for a bound repository, and the chart rejects
two entries with the same namespace.

### Storage

These stores hold the state of the factory. Actors, brokers and workers keep
none of it on their own disks.

| Store | Holds | Kept |
| --- | --- | --- |
| CNPG `factory-db` | The databases in the [component list](#components) | Two instances, a WAL archive and a daily base backup, both for 3 days |
| CNPG `temporal-db` | Workflow histories and visibility records | The same. Temporal deletes a history after 168 hours |
| Garage `factory-bundles`, `factory-intsec-bundles` | Inputs and results of each turn | Garage expires `inputs/` and `turns/` after 14 days in both buckets. In `factory-bundles`, Garage retains `experiments/`, including `experiments/replay-holdout/`. The bucket limit is 80 GiB (HOME-2520) |
| Garage `factory-itsaplan` | Attachments of the tracker | Without a limit |
| 1Password | App keys, the Claude token and the webhook secret | Joe rotates them |
| Secret `factory-broker-grant-codex-primary` | The only copy of the Codex refresh token | Until the next refresh or sign-in |
| Secret `factory-itsaplan` | The session key and the encryption key of the tracker | Neither key may change. If the Secret is lost and the database holds rows, the init Job stops and makes no new key ([recovery](../home-cluster/README.md#itsaplan)) |
| PVC `factory-push-guard` in `factory-r-homelab` | The private index of the push guard | On the disk of one node. An operator copies the index there by hand |

Garage runs centralized on `storage-1` at RF=1. In [consistent
mode](../home-cluster/platform/garage/resources/garage.toml#L13-L20), one node
on `storage-1` holds the single copy of each object. While `storage-1` is down,
S3 reads and writes wait for its return. A copy of the
backups outside the cluster is `staged off` ([backup
mirror](../home-cluster/platform/backup-mirror/README.md)).

### Agent nodes

Each worker pool requires a node with the label
`factory.jomcgi.dev/agents=true`, and so do NativeLink and the snapshot Garage.
Agent workers and their disk traffic therefore stay off the operator
workstation, whose disk also serves etcd. The agent pools write no snapshots,
but `coder-v2` and `code-runner` get their gVisor build from the
snapshot Garage. The Bazel runner pool keeps its golden snapshot and its newest
warm snapshots there. `atelet` runs on every node, so `DeleteActor` can stop an
actor on each node (HOME-1516). The factory chart sets no node rule.

```mermaid
flowchart LR
  subgraph ANY["any node, workstation included"]
    C["Temporal workers, brokers, itsaplan, Substrate API, atelet"]
  end
  subgraph AG["agent nodes"]
    W["agent worker pools"]
    B["Bazel runner pool"]
    SG["snapshot Garage"]
  end
  C -->|places actors| W
  C -->|places CI actors| B
  B -->|golden and warm snapshots| SG
  SG -->|gVisor build of the KVM pools| W
```

Without an agent node, workers stay `Pending`, and each `ResumeActor` call
stops after 90 seconds. Joe asked for this split on 2026-12-03 in a session
(no comment link). [Agent nodes](../home-cluster/README.md#agent-nodes) has
the labels, the rollout and the pool changes.

### Worker pool autoscaling

An HPA starts a Systrap worker when a turn waits, and removes the worker when
the pool is idle. [Worker pool autoscaling](worker-pool-autoscaling.md) has
the pools, the metric and the recovery steps.

### Lost actors

<a id="worker-reaper"></a>

The runner of a turn reads its grant and its actor every 2 seconds until the
commit arrives. One of these errors ends the turn before a commit:

| Error | Cause |
| --- | --- |
| `ActorCrashed` | The actor is in the state `CRASHED` |
| `ActorExitedWithoutCommit` | The process of a fork child ended |
| `ActorDeleting`, `ActorNotFound` | Something deleted the actor |
| `GrantTerminated` | The grant is revoked or expired |

The runner then revokes the grant and deletes the actor with its UID. The
pass `orphan-sweep` runs every 2 minutes and deletes each actor that no open
grant owns. It does not cover the coder, reviewer and INTSEC atespaces yet
(HOME-2516), or the atespaces of Bosun and of the code runner. These two rules
replaced the worker reaper of v1.

## What a turn can use

Each actor reaches `factory-artifacts` for its inputs and results. Each actor
except an offline evaluator also reaches `factory-broker` for model calls. The deploy
values open more hosts for named atespaces: `session-mesh` (`v2.sessionMesh`),
the Bazel session server `factory-bazel-remote` (`v2.remoteExec`), and
`factory-run` and `factory-observe` for the coder and the reviewer
(`v2.factoryRun`). The gateway refuses each other host. The sections below name
the services that a turn does not reach yet.

### Checks in a turn

Bazel builds the [offline checks](v2/seeds/BUILD) from the
[native tool pins](../../bazel/tools/tools.lock.json), [Python lockfile](../../uv.lock)
and [Prettier layer](../../bazel/tools/image/BUILD). A turn downloads no tools
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-2845#comment-42316)).

| Seed | Used by | Tools |
| --- | --- | --- |
| Codex and Claude | All turns with either seed | Go with `GOPROXY=file:///opt/go-proxy`, `gofmt`, CPython, `pytest`, `ci lint`, `gofumpt`, `ruff`, `shfmt`, `buildifier`, `prettier`, `shellcheck` and `helm` |
| Codex ([BUILD](v2/seeds/codex/BUILD)) | Coder, Codex passes and the pool `bosun-operator` | The shared checks, the TLA+ commands `factory-model` and `everystate`, the explorer command `pi` |
| Claude ([BUILD](v2/seeds/claude/BUILD)) | Reviewer, INTSEC passes, the other Bosun pools and `t3-operator` | The shared checks |
| Evaluator ([BUILD](v2/seeds/evaluator/BUILD)) | `evaluator-v2-r7` (`factory-r-homelab-evaluator`), for the experiments that [`PerfOrchestratorWorkflow`](v2-architecture.md#perforchestratorworkflow) or an operator starts | `everystate`, a C linker, Valgrind, and one directory in `/opt` with prebuilt judges for each area with an `experiment.yaml` |
| Replay evaluator ([BUILD](v2/seeds/replay-evaluator/BUILD)) | `replay-evaluator-v2-r3` (`factory-r-homelab-replay-evaluator`). The [live reviewer replay](../../docs/rfc-004-verification-guided-optimization.md#broker-mediated-reviewer-replay) waits until an operator selects this template | Claude CLI, CPython without packages, the prebuilt judge of `v2/worker/review`, and the replay runner with its answers in `/var/lib/review-replay-oracle` |

The Codex and Claude seeds set `CI_BASE_REF=refs/factory/base`. `ci lint`
formats files changed since that commit, including work restored from `patch.bundle`.
`go test` reads the modules in the seed by default. No seed has PostgreSQL.
`pr-checks` still runs the Bazel tests.

Pre-bundle checks are `staged off`. A `coder` assignment opts in with
`env.TURN_AGENT_PRE_BUNDLE_CHECKS` set to a comma-separated list of
[`turn-agent` checks](v2/turn-agent/prebundle.go). The names are `gofmt`,
`gofumpt`, `shfmt`, `ruff-check`, `ruff-format` and `buildifier`. The agent
ignores this setting for reviewers and all other roles
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-2846#comment-42318)).

After a successful CLI run, the tools check regular files changed from
`base_sha` to `HEAD`. An uncommitted edit to a selected file fails the turn.
If a check fails, every selected tool with matching files gets one repair
pass before the recheck. The agent runs `ruff-check` fixes before formatters.
If `ruff check --fix` exits with code 1, the recheck determines whether
findings remain after formatting. A tool that cannot start fails the turn.
The entire step gets at most 60 seconds of the remaining CLI budget.
The agent commits verified fixes before it packs `patch.bundle`. The
`pre_bundle` field in `manifest.json` records the results. A failure or
timeout keeps the bundle for recovery and blocks publication.

### Read tools for agents

`factory-observe` and `factory-run` are live and serve MCP tools. The deploy
values give the turns of the atespaces `factory-r-homelab` (coder) and
`factory-r-homelab-review` (reviewer) a route to `factory-run` and to
`/repository/mcp` of `factory-observe` (`v2.factoryRun`). Thus `find_tools`,
`run` and `call` work with the observe tools. An experiment explorer uses the
atespace of the coder, so it gets the same routes. The other routes of the
factory turns (HOME-2512) and of Bosun (HOME-2501) do not exist yet.

```mermaid
flowchart LR
  cli["Coder or reviewer CLI: placeholder"] -->|"POST /mcp"| gate["atenet-egress"]
  gate -->|"actor JWT, audience factory-run"| run["factory-run"]
  run -->|"one child for each script"| child["code-runner child"]
  child -->|"allowed models"| ai["Workers AI"]
  child -->|"POST /repository/mcp"| gate2["atenet-egress"]
  gate2 -->|"actor JWT of the caller, audience factory-observe-repository"| obs["factory-observe"]
```

- **Runner.** `author-runner` or `reviewer-runner` puts `FACTORY_RUN_URL` in the
  assignment and adds the rules for `factory-run` and `factory-observe` to the
  actor's egress policy (`HOME-2512-1`).
  `turn-agent` then registers the MCP server in Claude Code or Codex. A seed
  with an older `turn-agent` ignores the URL.
- **Reviewer.** A Claude reviewer loads only the MCP config that `turn-agent`
  writes, and keeps the limits in [REVIEW.md](REVIEW.md) ("Reviewer isolation").
  An MCP call never counts as a `Read` for the coverage (`FACT-10`).
- **Observe tools.** A child inherits only the MCP rules of its caller's egress
  policy. It connects to each endpoint in the catalog of its caller before it
  starts a script, so one endpoint without a rule stops each `run`. The chart
  refuses to render such an endpoint for a caller in `v2.factoryRun`.
- **Path limit.** An egress rule names a host and a port, and has no path.
  `factory-observe` accepts the audience `factory-observe-repository` for
  `/repository/mcp`, and refuses it on `/mcp`, which has `factory_sql`.
- **No direct registration.** `turn-agent` does not register `factory-observe`
  in the CLI. The CLI sees the three fixed tools of `factory-run`, so its prompt
  cache stays valid when the catalog changes.

The chart admits these callers by the atespace in their actor JWT:

| Caller | Server | Tools |
| --- | --- | --- |
| Coder, reviewer | `factory-observe`, `/repository/mcp` | `metrics`, `alerts`, `rollout_status`, `k8s_get` and `logs`. The coder also gets `ci_log` |
| Planner | `factory-observe`, `/mcp` | `factory_schema` and `factory_sql`, with the login `factory_reader` |
| Two Discord atespaces | `factory-observe`, `/mcp` | The tools above and `triage`. `factory_sql` uses the login `bosun_reader` or `bosun_gloves_reader` |
| Coder, reviewer, planner, two Discord atespaces and four pass atespaces | `factory-run` | `find_tools`, `run` and `call`. A script gets the MCP rights of its caller, and the last six callers have none |

- **`/eval` of `factory-run`.** Bosun's bridge sends the scripts of `code_run`
  to `POST /eval` with a ServiceAccount token. Each script runs in a
  `code-runner` child without a parent and without egress (`HOME-928-2`,
  [README](run/README.md#post-eval)).
- **`factory_sql` rules.** The login `factory_reader` reads a reviewed list
  of tables under row policies that hide unpublished security work. One rule,
  `factory_reader_work_item_visible`, decides which work items a caller sees.
  The policies of the linked tables use three sets that come from it
  (`TestEveryLinkUsesTheVisibilityPredicate`). `factory-observe` refuses a
  call while a readable table lacks its policy, or while the login can skip
  row security. [Server agents](discord/server-agents.md) has the full rule.
- **Age of the data.** The database `factory_connector` holds the live webhook
  facts, and v1 history that ends on 2026-12-13. The connector wrote the
  withheld flags that the row policies read, so give that table a writer before
  a turn gets `factory_sql` (HOME-2512).
- **Tracker reads (`staged off`, HOME-82).** The tracker route `/mcp/reader`
  serves `get_issue` and `list_issue_activity` as quoted JSON inside an
  untrusted block. The bootstrap creates the read-only agent
  `homelab-codex-reader` for it when a binding names the server `tracker`.
  No binding does now. The public route still answers 404 for MCP.
- **Trace reads (`staged off`).** With `observe.traces.enabled`,
  `factory-observe` adds `traces` and `trace`, which query Honeycomb with a
  fixed environment filter. They need a key with the Run Queries permission and
  the [Query Data
  API](https://github.com/honeycombio/terraform-provider-honeycombio/blob/main/docs/data-sources/query_result.md),
  which Honeycomb sells with its Enterprise plan.

Joe's decisions on these tools:

- Planners, triage and coders get `factory_sql`
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1163#comment-18471)).
  The reviewer gets it too, under the embargo
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1163#comment-18472)).
- The withheld flag of each issue is in `factory-db`, and row security filters
  on it
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1163#comment-18491)).
- The reviewer may read goal-check reasons as untrusted history, and never
  repeats them as its own findings
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1163#comment-18586),
  [PR
  comment](https://github.com/jomcgi-org/homelab/pull/9098#issuecomment-7347592266)).
- The embargo helpers answer only yes or no
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1163#comment-19628),
  [PR
  comment](https://github.com/jomcgi-org/homelab/pull/9098#issuecomment-7353238372)).

### Workers AI

A script in a `code-runner` fork child can call Cloudflare Workers AI for Clef
and Clairic
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-922#comment-12953)).
The child holds a placeholder, and the egress gateway puts the token in.

```mermaid
flowchart LR
  run["factory-run"] -->|starts one child for each script| child["code-runner child: placeholder"]
  child -->|POST to api.cloudflare.com| gate["egress gateway"]
  secret["Secret factory-workers-ai"] -->|api-token| gate
  gate -->|four models only| cf["Workers AI"]
  gate -->|each other path| deny["403"]
```

- **Token.** The Secret `factory-workers-ai` is in the namespace
  `code-runner`. The role `code-runner-secret-reader` lets the credential
  provider of Agent Substrate read only this Secret.
- **Guard.** The gateway admits a `POST` to the run path of the homelab account
  for `@cf/cloudflare/clef`, `clef-flash`, `clef-omni` and `clairic`. The guard
  is in
  [atenet-egress-config.yaml](../home-cluster/platform/substrate/resources/atenet-egress-config.yaml).
  It reads `destination.hostname`, the value that authorizes the request.
- **Scanned for secrets (`HOME-2856`).** Fail-closed Betterleaks `egress-scan`
  inspects request bodies to `api.cloudflare.com:443` (route `workers-ai`,
  512 KiB body limit, 2 s deadline) before the gateway injects the token
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-2856#comment-42385)).
  The scanner checks for credentials, not arbitrary prose, so a script can still
  send non-secret repository text in a prompt.

Joe decided that every factory agent gets this route
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1438#comment-21666),
HOME-1458). Only the turns of the coder and reviewer atespaces have it
([route](#read-tools-for-agents)). HOME-2512 covers the other turns.

### Memory

No factory turn reads or writes Hindsight (HOME-1717). Bosun has a separate
instance ([hindsight-discord](../hindsight-discord/README.md)). Both instances
run Hindsight 1.2.1. They embed text with `mongodb/voyage-4-large` and rank a
recall with `typesafe/jev-1.16`, both through OpenRouter.
[Factory memory](memory.md) has the bank configuration, the
[recovery](memory.md#memory-recovery) steps and the steps to embed the bank
again.

### Invariant agents

Four scheduled passes work on the invariant catalogue
([design](../../docs/agents/invariant-agents.md)). Each trust class has its own
atespace and worker pool, so one agent cannot read the files of another.

| Pass | Atespace | Model | State |
| --- | --- | --- | --- |
| `intsec-audit`, `intsec-triage` | `factory-intsec` | `claude-opus-5-6` | Run without effect (HOME-2507) |
| `fable` | `factory-fable` | `gpt-6.3-astra` | Runs without inputs, and nothing reads its answer (HOME-2509) |
| `arbiter` | `factory-arbiter` | `gpt-6.3-astra` | The same (HOME-2509) |

**Why.** Joe decided on 2026-12-03 to build Fable and the Arbiter
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1438#comment-21666)).
Fable has its own actor and a model that no other actor may use ([gate decision
3](../../docs/agents/invariant-agents.md#gate-decisions)). The Arbiter uses
another model, because it never decides on its own proposal. In v2 both passes
run the same model, so neither rule on models holds. Change one of them before
the Arbiter gets authority (HOME-2509).

## Discord bot

Bosun answers mentions in the configured Discord servers, and its policy now
admits only Joe. [Bosun architecture](../bosun/ARCHITECTURE.md) describes its
bridge, pools, turns and cost limits, and the step that opens it to each member.
This directory holds the code of the bridge. A Bosun turn runs in its own
atespace, without a repository or a credential
([isolation
decision](https://github.com/jomcgi-org/homelab/pull/8188#issuecomment-6960669519)).

- **Memory.** Each server has its own Hindsight bank. Under `HOME-2681-1`, a
  turn in an open channel recalls only open channels and threads. A turn in a
  [private place](https://factory-plan.jomcgi.dev/factory/issue/HOME-2719#comment-39243)
  recalls only its own channel or thread and the server's open channels and
  threads. With no known place, it recalls only its own channel. Without a
  channel ID, it recalls nothing. The bridge checks each result against the
  channel tags it sent. A retain keeps the channel's tag and observation scope.
  [Joe's original rule for open and unknown places](https://factory-plan.jomcgi.dev/factory/issue/HOME-2681#comment-38344)
  replaced [server-wide recall](https://factory-plan.jomcgi.dev/factory/issue/HOME-162#comment-12817)
  for those turns.
- **Backfill.** With `bridge.backfill.enabled` in the Bosun chart, the bridge
  imports the history of each server with `history: true`
  (`discord/backfill.go`, HOME-836). It runs one pass after the gateway is
  ready, and the next one 6 hours after a pass ends. In Hindsight, a UTC day of
  a channel is a document of the live bridge or of a pass, and some days have
  both. A pass writes a finished day again only when it differs from Discord:
  a message that was missed is added, and a deleted message and the old text of
  an edited one go. It also repairs the message archive. A failed server waits
  for the next pass.
- **Why no import Job.** The one-shot Job stopped the factory sync three
  times on 2026-11-26, so Joe replaced it with this loop.
- **Operator sessions.** The bridge runs Joe's operator sessions in `#operator`
  threads with operator and observe tools (HOME-314, HOME-2825). They are on in
  `projects/bosun/deploy/values.yaml`, while the operator channel still stays
  out of Hindsight memory and the message archive (HOME-2526).
- **Server agents.** [Server agents](discord/server-agents.md) has the
  design of the agents for each server (HOME-905).

## itsaplan

itsaplan project HOME holds the work. The workers use the agent
`factory-coordinator` for their writes, and the INTSEC worker has two agents
of its own.

- **Start of work.** A person delegates an issue to `task-agent`. The pass
  `itsaplan-reconcile` reads the Todo issues with that delegate, or with the
  retired `homelab-codex`, and starts their workflows. No v2 program claims
  the tracker's own agent run of that delegation, so it stays `pending`
  (HOME-2521).
- **Data.** The database is in the CNPG Cluster `factory-db`, in a namespace
  of its own ([`db/`](db/)): two instances, with WAL and daily base backups
  in the Garage bucket `factory-db-backups`. The cluster declares its roles
  and databases, so no login is a superuser. A setup Job writes the Secret
  `factory-itsaplan-db` into `factory`. Attachments are in the Garage bucket
  `factory-itsaplan`.
- **Migrations.** The init container of the API pod runs them under
  itsaplan's advisory lock, as upstream's chart does, and the worker waits
  for them. The chart skips the `pg_dump` before a migration
  (`SKIP_PRE_MIGRATION_BACKUP=1`), because WAL archiving restores to each
  point before the migration.
- **Human sign-in.** itsaplan has its own OIDC client in Authentik (blueprint
  `factory-blueprints/factory-itsaplan.yaml`). It admits `authentik Admins` and
  `factory-operators`, with a second factor. Authentik's secret-init writes the
  client secret into `factory/factory-itsaplan-oidc`. Registration is by
  invitation only, so an admin invites each person before the first sign-in.
  The break-glass admin `factory-itsaplan-admin` does the bootstrap and the
  recovery.
- **Joe's sessions.** Claude and Codex sessions on Joe's account use
  `joe-sessions@jomcgi.dev`, with the display name "Joe (sessions)". Its handle
  is `@joesessions`, because itsaplan allows no hyphen in a username. It is a
  normal member of HOME, neither an agent nor an admin. The bootstrap saves its
  password in the Secret `factory/factory-itsaplan-joe-sessions`, which carries
  no sandbox injection label. If that Secret is lost, the bootstrap stops,
  because it never replaces the password. Sessions read it with the session
  kubeconfig and use the API through `factory-itsaplan-session-forward`
  ([Tracker](../../docs/agents/reference.md#tracker)). This account separates
  Joe's recorded decisions from bootstrap activity
  ([HOME-59](https://factory-plan.jomcgi.dev/factory/issue/HOME-59), [Joe's
  decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-57#comment-292)).
- **Bootstrap.** `files/itsaplan/bootstrap.py` runs in wave 1 of each sync. It
  creates the first admin on an empty database, sets registration and the OIDC
  provider, and creates the team, the project and the agents. It writes the
  keys that callers use to `factory-itsaplan-agent-<username>`. Wave 2 runs
  [revoke_keys.sql](chart/files/itsaplan/revoke_keys.sql) after bootstrap.
  It disables keys for the five accounts below, including the key that
  itsaplan issues on creation of the delegate. Bootstrap also creates the
  `Area` labels
  ([HOME-965](https://factory-plan.jomcgi.dev/factory/issue/HOME-965)). It adds
  what is missing, and never renames, moves or deletes a label.
- **Public API surface.** The public route answers 404 for MCP and for the
  runner feeds (`claim`, `heartbeat`, `events` and `result`). An agent key
  still works on the other routes for a person who is signed in at the edge.
  God mode stays, because the web app calls it for the instance admin.

These agents exist in the tracker:

| Agent | Rights | Used by |
| --- | --- | --- |
| `task-agent` | Delegate of coder work, key disabled | People delegate issues to it |
| `factory-coordinator` | Edits issues | `author-apply` |
| `factory-reviewer` | Reads HOME issues only | `review-apply` mounts the key. The reviewer actor has no tracker access |
| `homelab-intsec` | Reads, creates and edits INTSEC issues | `intsec-apply` |
| `homelab-intsec-fix` | Reads HOME and creates neutral fix issues there. It never edits | `intsec-apply` |
| `intsec-sync` | Files findings of a scanner | No program now (HOME-2507) |
| `factory-storyboard` | Reads HOME ([HOME-543](https://factory-plan.jomcgi.dev/factory/issue/HOME-543)) | The storyboard publisher |
| `grimoire-feedback` | Files feedback | Grimoire, in its own namespace |
| `bosun-requests` | Reads, creates and edits HOME issues. The bridge creates only issues with the label `bosun-fr`. It changes or cancels one only for its requester or Joe, and only before triage ([HOME-2838](https://factory-plan.jomcgi.dev/factory/issue/HOME-2838#comment-42273)). Off by chart default; live in deploy values ([HOME-2825](https://factory-plan.jomcgi.dev/factory/issue/HOME-2825#comment-42090)) | The Discord bridge, for the feature request of any person |
| `bosun-operator` | Reads, creates and edits HOME issues. Off by chart default; live in deploy values (HOME-2825) | The Discord bridge, only for Joe's sessions |
| `factory-tla` | Key disabled | TLA+ check history (HOME-2508) |
| `homelab-planner` | Key disabled | Schedule history (HOME-2509) |
| `homelab-codex-reader` | Key disabled while the tracker binding is off | Staged tracker reads (HOME-82) |
| `homelab-codex` | Key disabled | The dispatcher still accepts it as a delegate (HOME-898) |

## Credential broker

**Live in the deployment values.** Two Deployments of one program hold separate
GitHub App keys. Each broker checks its App ID before it mints a token for a
bound repository. Each one has its own ServiceAccount. RBAC and an
[admission rule](chart/templates/broker-admission.yaml) allow only the
[author broker](chart/templates/broker.yaml) to update its grant Secret.
The [review broker](chart/templates/review-broker.yaml) writes no Secret.

| | `factory-broker` | `factory-review-broker` |
| --- | --- | --- |
| Holds | Codex grant, Claude OAuth token, key of App `jomcgi-factory` | Key of App `jomcgi-factory-review` |
| Serves actors | Model calls, each one under a turn grant | Nothing |
| Serves workers | `author-apply` and `review-apply`: Codex and Claude quota. `author-apply`: author App token | `review-apply`: reviewer App token, PR comments |
| Admits | The atespaces of the two bindings and of `broker.allowedAtespaces` | The ServiceAccount `review-apply` |

- **Model calls.** The broker checks the actor JWT and finds the turn grant of
  the actor. The grant names the permitted models, the number of parallel calls
  and the spend limit ([grants](v2-architecture.md#grants-and-keyed-upserts)).
- **Codex grant.** The Secret `factory-broker-grant-codex-primary` holds the
  only copy of a refresh token that changes at each use. Argo CD ignores its
  data, because a sync that empties it revokes the login. An operator signs
  in again at `factory.jomcgi.dev/admin/codex`, behind Authentik.
- **Quota.** The broker records the quota windows of Codex and the quota status
  of Claude in the ConfigMap `factory-broker-quota`. On a Claude warning it
  stops the calls of the reviewer and INTSEC atespaces first, so that chat
  turns keep running. One of their calls passes every 30 minutes as a probe.
  `/claude/quota` says when (`shed_until`). With `v2.review.quotaPauseEnabled`, a
  PR review goes to Codex until then, or waits when Codex cannot take it
  ([choice of the reviewer](v2-architecture.md#prreviewworkflow-and-candidate_review_v1)). The next review sends
  the probe, so reviews can clear the warning without another caller (HOME-2778). A
  worker from before that key cannot replay a run that waited.
- **Dependabot.** External Secrets mints two tokens with the key of a third
  App every 20 minutes (HOME-2507).

[Broker operations](broker/README.md) covers the Git credentials, the comment
credential of the reviewer and the states of the Codex grant.

### Claude Code relay

The relay is live in OAuth mode. An actor authenticates with its actor JWT and
a placeholder, and only the broker mounts the upstream credential. In OAuth
mode, the broker reads the mounted token and sends it as a bearer credential
with the OAuth beta flag. API-key mode is `staged off`: the broker reads the
mounted key for each request and sends it in `x-api-key`, without the
Authorization header and the beta flag.

To change to API-key mode:

1. Confirm that the 1Password item has a field `api-key` with a value.
2. Commit a Helm values file with `broker.claude.apiKeyItemPath` to a private
   Git repository. Keep the key itself in 1Password.
3. Give Argo CD read access to that repository, and allow its URL in the
   project of the Application.
4. In `deploy/application.yaml`, add a Git entry to `spec.sources` with the
   private repository's `repoURL`, its reviewed `targetRevision` and
   `ref: privateValues`.
5. Add `$privateValues/factory/claude.yaml` to `helm.valueFiles` of the chart
   source, after the public values file. Use the path of your file.
6. Sync with both switches off, and verify that Argo CD reads both sources.
7. Set `broker.claude.provisionApiKey=true` and sync. This adds the
   OnePasswordItem of the key beside the OAuth item.
8. Check the field without printing its value:

   ```sh
   kubectl -n factory get secret factory-anthropic-api -o go-template='{{if index .data "api-key"}}ready{{end}}'
   ```

9. When the command prints `ready`, set `broker.claude.apiKeyMode=true` and
   sync. The chart then removes the OAuth OnePasswordItem.
10. Verify that the Application is Synced and Healthy, and that one actor
    completes a Claude request.

To go back, set `broker.claude.apiKeyMode=false` while the OAuth item exists,
and verify a request. To lower the chart pin below API-key support, remove
`apiKeyItemPath`, `provisionApiKey` and `apiKeyMode` in the same change. The
older schema rejects all three keys, also when both switches are false.

## TreasuryWorkflow

[Treasury](https://factory-plan.jomcgi.dev/factory/issue/HOME-2902) sets the
pace of new work and moves free units between pools. One Temporal workflow,
`treasury/{binding}`, runs on `author-runner` while the factory orchestrator
is enabled. It uses the workflow clock and needs no actor or model turn.

```mermaid
flowchart TD
  F[FactoryOrchestratorWorkflow] -->|checks delivery and requests funds| T[TreasuryWorkflow]
  P[PerfOrchestratorWorkflow] -->|checks elastic work and requests funds| T
  T -->|schedules activities| A[author-apply]
  A -->|reads /quota/pressure| B[factory-broker]
  A -->|reads cluster pressure| C[Prometheus]
  A -->|reads balances and moves free units| M[Meter]
  A -->|wakes after a refill| P
  style T stroke-width:3px
```

Every five minutes, `author-apply` reads the meter and the broker's stored
windows. The longest open window sets the cycle for each tool. The reserve
for ad-hoc work falls linearly from 25% to 5% as the reset approaches.
Treasury divides the percentage used by elapsed hours to project use up to
the reset. A projected balance above 10% permits acceleration while the
remaining quota exceeds the reserve. A shorter window at 95% stops elastic
work and acceleration. Exhaustion in any open window stops all three
classes of work for that tool, including reviews.

- `QueryPacing` returns one tool or the most restrictive mode across tools.
  A warning or the reserve floor pauses ordinary delivery and elastic work.
  Reviews and urgent delivery can continue. Without window times, Treasury
  keeps a 25% reserve and projects no surplus. A reading older than 15
  minutes also projects no surplus. A healthy tool without a reading
  lets other tools set the pace.
- `QueryPacing` reports `elastic_concurrency` for future elastic consumers.
  `PerfOrchestratorWorkflow` runs one experiment at a time (`HOME-2822-1`).
- `RequestFunds` serializes decisions and remembers the last 64 keys across
  runs. New starts and feature escalations can reclaim a shortfall from
  free units in `perf-pool`.
  The meter applies each transfer once. On a Codex surplus Treasury fills
  `perf-pool` up to $30 and keeps at least $30 in `factory-pool`.
  The refill wakes perf without a manual steer. The next heartbeat finds
  the funds if the wake fails.
- Treasury reads [cluster pressure](../home-cluster/platform/prometheus/resources/rules/cluster-pressure.md)
  every five minutes and before each funding decision. The `cluster_pressure`
  update or signal sets a minimum level and wakes Treasury. Set it to `normal`
  to clear the manual limit. `shed_elastic` pauses experiments and refills.
  `shed_delivery` also pauses urgent and ordinary delivery. Reviews can still run.
  When elastic work pauses, Treasury can reclaim idle units to restore the
  factory reserve.

## Identities

**Live in the deployment values.** No actor holds a stored credential. Each
service proves who it is with one of these identities:

| Identity | Made by | Accepted by |
| --- | --- | --- |
| Projected ServiceAccount token, one audience for each service | Kubernetes | `factory-artifacts`, `factory-ci-attester`, both brokers and `ate-api-server` |
| Pod certificate with a SPIFFE ID | `podidentity.podcert.ate.dev` | `temporal-server`, the push guard and `atenet-router` |
| Actor JWT with a lifetime of 900 seconds | Agent Substrate. The egress gateway puts it in place of the placeholder `Authorization` header | `factory-artifacts`, `factory-broker`, `factory-observe` and `factory-run` |
| Token of the author App `jomcgi-factory` (5757158) | `factory-broker` | GitHub: branches, PRs and queue entries |
| Token of the reviewer App `jomcgi-factory-review` (5758326) | `factory-review-broker` | GitHub: checks and PR comments |
| Agent key of itsaplan | The tracker bootstrap | itsaplan |
| Webhook signature | GitHub, with a shared secret | `factory-github-receiver` |
| Authentik session | Authentik | The edge gateway, for browser routes |

- The push guard accepts one SPIFFE ID, the one of the ServiceAccount
  `author-apply`.
- `temporal-server` admits each SPIFFE ID to one namespace
  ([list](v2-architecture.md#authority-and-isolation)).
- The Discord bridge accepts fixed-field notifications from the audience
  `bosun-notify`. No program sends one now ([notify](deploy/notify.md)).

### Authentication

**Live in the edge configuration.** Envoy requires an Authentik session on each
browser route ([session
checks](../home-cluster/platform/edge/tests/oidc/session.py)). By default it
also requires the group `authentik Admins` or `factory-operators`. The policy
of a route can admit another group, such as `household` for Home Assistant. The
route of the Codex sign-in page has no group rule, and `factory-broker` itself
requires `authentik Admins` there. The [platform edge
policy](../home-cluster/platform/REVIEW.md) allows a route without Authentik
only when Joe names it, such as the [webhook route](#routing-and-recovery).

### Factory front page

`factory.jomcgi.dev` serves the [factory-landing](../factory-landing/README.md)
page with three sections, Needs you, In flight and Shipped recently, and the
tool links. The page reads its sections from the status service of the v1
connector, which does not exist now. It shows "Factory status is unavailable",
a choice cannot be picked, and only the tool links work (HOME-2510).

The page keeps two contracts for the next data source:

- `GET /status` returns the three sections. Needs you lists the open issues
  that have Joe as assignee and no delegate. An issue with a valid
  `## Choices` section carries its choices in display order, and the first
  one is the recommended choice.
- `POST /decide` takes `{"key":"HOME-42","choice":1}` and the revision of the
  list in `If-Match`. A changed list answers 409. The caller sends a
  ServiceAccount token with the audience `factory-decide`.

itsaplan checks no revision when it writes a comment, so an edit between the
last read and the write can apply a pick to an edited list. Joe accepted this
gap
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-439#comment-7031)).

#### Control centre design

The control centre is `designed` and not built ([Joe's
decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-956#comment-13667),
HOME-956). `factory-landing` opens to Needs you on a phone, and four labelled
links change the page. Cards are in one column and open a full-width detail.

| Page | Data and interaction |
| --- | --- |
| Needs you | Issues assigned to Joe and their choices. Open the issue, or pick a choice from the revision on the page |
| Now | Active work items, their PR checks and current turns. Open the private transcript of one coder or reviewer turn |
| Queue | Delegated issues, admission state and the merge queue. Show what each item waits for |
| Health | Age of the data, worker state and service health. Show the last good read when a source is unavailable |

These rules apply to each action on those pages:

- `factory-landing` compares the signed-in subject with Joe's Authentik
  subject and checks the origin of the request. Tokens stay on the server.
- Each action has its own token audience, and its endpoint rejects the token
  of each other action.
- The request carries the revision that Joe saw. A changed revision answers
  409, and Joe selects again.
- The endpoint checks eligibility at the write. It records the operator, the
  target, the revision and the result.

| Action | Audience | Effect |
| --- | --- | --- |
| Pick | `factory-decide` | Records the choice on the issue |
| Steer | `factory-steer` | Records the text on the issue, then gives it to the coder at its next turn. The text never reaches the reviewer |
| Stop | `factory-stop` | Records the request, then stops the work item |
| Delegate, Change priority | `factory-queue-delegate`, `factory-queue-priority` | Changes an unclaimed issue |
| Defer, Cancel | `factory-queue-defer`, `factory-queue-cancel` | Changes a delegation that did not start |
| Retry failed work | `factory-health-retry` | Starts one retry of the named attempt, also after a double click |
| Pause, Resume | `factory-health-pause`, `factory-health-resume` | Stops or starts new work. Running work finishes |

The build steps of the first design served these actions from the connector
([last
version](https://github.com/jomcgi-org/homelab/blob/2d5803b6828ac7a87d2b44bc8904cd3e4e9589c6/projects/factory/ARCHITECTURE.md#control-centre-design)).
In v2, the updates `work-item-steer` and `work-item-decide` of the
[workflow](v2-architecture.md#workitemworkflow) are the interface for Steer and
Stop. No operator can use them now (HOME-2519).

## Merge authority

The author App writes a factory change, the reviewer App reports a verdict on
the exact head, and GitHub merges it. Renovate writes its PRs with an App of
its own. Its minor, patch and digest updates merge without a person, except for
the cluster, CI, `MODULE.bazel` and named packages
([`renovate.json`](../../renovate.json)). The rules for who may deliver and how
a review judges are in [AGENTS.md](../../AGENTS.md#merge-authority) and
[REVIEW.md](../../REVIEW.md).

```mermaid
flowchart LR
  author["author-apply: author App token"] -->|branch and PR| pr["PR head: untrusted diff"]
  person["maintainer: own GitHub login"] -->|branch and PR| pr
  pr -->|reads| review["review-apply: reviewer App token"]
  pr -->|builds and tests| ci["GitHub Actions"]
  review -->|factory review| checks["required checks of main"]
  ci -->|pr-checks| checks
  checks -->|both pass| queue["merge queue"]
  queue -->|group commit| ci
  queue -->|group commit| review
  queue -->|rebase| main["main"]
```

GitHub ruleset 9180009 protects `main`. It requires `pr-checks` from GitHub
Actions and `factory review` from the App `jomcgi-factory-review`. Changes
must go through the merge queue
([decision](https://github.com/jomcgi-org/homelab/issues/7817#issuecomment-6882698416)).
An organization admin can bypass the ruleset. This covers Joe's emergency
access and the chart version commits of CI.

[`.github/workflows/pr-checks.yml`](../../.github/workflows/pr-checks.yml)
defines `pr-checks` for PRs and merge groups. The human gate covers the
workflow and its local actions ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-2737#comment-39245)).
On pushes to `main`, [BuildBuddy](../../buildbuddy.yaml) tests the release
charts, publishes images and charts, and writes back chart versions.

### Verdict

`review-apply` reviews open PRs from the authors in `reviewAuthors` to the
base branch of the bound repository. It skips drafts and PRs with a label
in `skipLabels`. It checks the scope and size before it starts a turn or
reuses a review, and again before it publishes. A newer head replaces the
review.

The size limit counts added and deleted lines. It excludes files that match
`generatedPaths` at their new path, whole-file deletions and unchanged moves.
The review still covers these files. The turn reads the rules from the base
branch and treats the PR as untrusted input. The code computes the verdict.

| `factory review` | Title | Condition |
| --- | --- | --- |
| Failure | `Split this PR` | The diff exceeds `maxDiffLines` or `maxDiffFiles`, or the file list reaches GitHub's limit of 3,000 files |
| Failure | `N blocking finding(s)` | A critical, high or medium finding is open. On a [verified maintainer PR](#verified-maintainer-prs), only critical and high block. A low, deferred or advisory finding never blocks |
| Failure | `Waiting for human approval on this exact head` | A human gate applies, and nothing clears it |
| Failure | `Waiting for required checks` | `pr-checks` did not pass on this head |
| Failure | `No review report` | Three turns in a row gave no complete report. The check names the reason and the time of the next turn |
| Success | `No blocking findings` | None of the conditions above applies |
| Success | `Human gate cleared by LOGIN` | A gate applies, and this person approved the exact head |
| Success | `Human gate cleared by authorship` | A gate applies, the review found no other blocker, and the authorship waiver clears it |
| Success | `Review skipped: author approves` | `authorApproved: true` and the [authorship pass](#authorship-pass) applies |

Each changed result adds a completed check run to the head. During an outage the
last result stays, and the run tries again every 1 to 10 minutes. A check that
passes does not wait for a turn: it fails at once when a human gate applies. A
PR has one review comment, and each review replaces its text. For a merge group,
the check on the group commit repeats the state of the queued PR: `Reviewed in
the queued PR`, `Queued PR not reviewed` or `Queued PR no longer passes`. The v2
page describes [the reuse of
findings](v2-architecture.md#prreviewworkflow-and-candidate_review_v1).

On each pushed head, v2 checks the Done-when list of the linked HOME issue
(HOME-2511). Only the separate goal prompt gets issue text. The actor has no
tracker access. `review-apply` adds fixed findings after it settles the code
findings. An unmet or unverified line blocks under the [severity
rules](../../REVIEW.md#severity). A medium goal finding advises on a verified
maintainer PR. The [earlier decisions on the goal
check](https://github.com/jomcgi-org/homelab/blob/2d5803b6828ac7a87d2b44bc8904cd3e4e9589c6/projects/factory/ARCHITECTURE.md#merge-authority)
and the [public wording decision](https://github.com/jomcgi-org/homelab/pull/8116#issuecomment-6931275436)
apply.

The review still lacks automatic reruns of changed TLA+ models (HOME-2504)
and deferral of medium findings at the round cap (HOME-2529). Semgrep
evidence is `staged off` (HOME-121).

### Human gate

A human gate applies to a head when one of these is true:

- The commit is also the head of another open PR that is not a draft.
- A changed path is on the gated list. The list is in
  [`roles.go`](v2/worker/roles/roles.go), and
  [`gate_config.json`](chart/gate/gate_config.json) pins the gate, verdict,
  credential and trust-endpoint fields that the chart renders (HOME-1769).
  Operational plumbing of `review-apply` gets normal review, and a new field
  fails the test until [`gate_config_test.py`](chart/gate/gate_config_test.py)
  classifies it.
- The change removes or weakens a rule in an `INVARIANTS.yaml` file.
- The PR has the label `human`, `needs-human` or `hold`.
- The review reports a gate finding.

Two things clear it. The first is an APPROVED review of the exact head by a
login in `humanApprovers`. The second is the authorship waiver of
[REVIEW.md](../../REVIEW.md#joe-decides), which clears neither a shared head
nor a label. A `human-gate` finding of the review clears with the gate; any
other blocking finding still fails the check. Joe's decisions: [human
gate](https://github.com/jomcgi-org/homelab/issues/7817#issuecomment-6878730211),
[gate
scope](https://github.com/jomcgi-org/homelab/issues/7817#issuecomment-6884458635),
[authorship](https://github.com/jomcgi-org/homelab/issues/7817#issuecomment-6891640540),
[waiver scope](https://github.com/jomcgi-org/homelab/issues/8049).

### Verified maintainer PRs

A PR that holds the authorship waiver is a verified maintainer PR
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-3488#comment-40375)).
`review-apply` checks the author, the push history and the holds before the
turn, and again before it publishes. The result has these effects:

- The prompt header carries `Verified maintainer author: <login>`, which selects
  the rules in [REVIEW.md](../../REVIEW.md#verified-maintainer-prs).
- Only critical and high findings block. A check that passes lists the other
  findings under `Advisory findings (non-blocking)`.
- `basis_hash` covers the verified author. If a push by another account or a
  hold ends the authorship, the PR gets a new review under the full rules.

Pending checks, model violations, missing Semgrep evidence and holds block as on
each other PR.

### Authorship pass

With `authorApproved: true`, a PR passes without a model turn when all of
these are true:

- The PR is open and not a draft.
- The author and each account that pushed are in `humanApprovers`.
- The head is in the base repository, and its branch does not start with
  `renovate/`.
- No commit has a Renovate author.
- No label or shared head holds the PR.

The pass does not look at the changed paths. If the commits or the push
history cannot be read, the PR gets a full review. Joe enabled this pass on
2026-11-24 and turned it off (`authorApproved: false`) on 2026-12-28 so
`jomcgi` PRs get a model review again while keeping the authorship waiver for
human gates
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-3476#comment-39259)).

### Delivery

`author-apply` opens a factory PR as `jomcgi-factory[bot]`, on the branch
`factory/<issue key>` in the bound repository. The run then follows the PR until
it merges or closes, or until a person takes it
([rules](v2-architecture.md#workitemworkflow)). It queues a green head
without a separate approval. The required [`factory review` check](#merge-authority)
holds a gated PR until Joe approves that head
([decision](https://github.com/jomcgi-org/homelab/issues/7817#issuecomment-6882698416)).
Other authors queue their own PRs.

## GitHub webhook receiver

```mermaid
flowchart LR
  repo["repository webhook of jomcgi-org/homelab"] -->|POST| edge["Cloudflare and Envoy: GitHub address ranges"]
  edge -->|POST /webhooks/github| hook["factory-github-receiver: HMAC check"]
  hook -->|receipt and facts| db[("factory-db")]
  hook -->|SignalWithStart| temporal["temporal-server: PRReviewWorkflow"]
```

### Authenticate before storing

One plain repository webhook sends all events as JSON with one secret. Joe
chose it over two App webhooks on 2026-12-03
([HOME-1096](https://factory-plan.jomcgi.dev/factory/issue/HOME-1096)). The
1Password Operator delivers the secret from the item `factory-github-webhook`
(`githubReceiver.webhookItem`).

The receiver does these steps for each delivery:

1. It reads at most 25 MiB of the body, also for a chunked request. Each pod
   holds at most 64 MiB of bodies, and a request waits up to 5 seconds for
   room.
2. It computes HMAC-SHA256 over the exact bytes and compares it in constant
   time with `X-Hub-Signature-256`. It parses the JSON only after a match.
3. It checks the repository ID, the delivery GUID and the shape of the event.
4. It stores the receipt and the facts in one transaction, then signals
   Temporal.

| Answer | Cause |
| --- | --- |
| 204 | Stored, already stored, or a signed event that no consumer needs |
| 400 | Malformed input |
| 401 | Wrong signature |
| 413 | Body over the limit |
| 503 | No room, or the database did not answer |

The receiver stores `pull_request`, `pull_request_review`, `check_run`,
`check_suite`, `status`, `merge_group`, `push`, and `issue_comment` on a PR.
It keeps the fields that a consumer needs, and no comment text. Answers have
no body, so no payload, signature or internal error leaves the cluster.

GitHub does not repeat a failed delivery, and each CI run sends a burst of
events. An HPA keeps 2 to 6 replicas, and a PodDisruptionBudget keeps one
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1096#comment-21505)).

### State and wakeups

A webhook is a hint. The workflow reads GitHub again before it acts, so a stale
or repeated delivery costs one read, and at most one more turn of the review
([Merge authority](#merge-authority)).

- **Storage.** The receipt is unique on the delivery GUID, and a known GUID
  changes no fact. Facts have GitHub's own keys: a PR by its number, a check by
  commit and ID, and a status by commit, context and creator. The receiver
  ignores an older version of a fact. A failed transaction removes the
  receipt too, so a manual redelivery works.
- **Wakeup.** After the write, the receiver calls `SignalWithStart` for the
  workflow `pr-review/{owner}/{repo}/{pr}`, also when the write failed. It
  does this for PR, review, PR comment and check events, and for a requested
  merge group. The events of the reviewer App itself wake nothing. A final
  `status` names no PR. The receiver finds the open PRs
  with that head in the stored facts, and wakes only a review that waits for CI.
- **Wakeup of a work item.** A PR with the head branch `factory/<project>-<n>` in
  this repository belongs to a work item. Its PR, review, final check, final
  status and merge group events also signal `wi/homelab/{project}/{issue_key}`.
  The receiver uses `SignalWorkflow` only, so an event never starts a work item.
  A work item without an open run is no error. The receiver repeats a refused
  signal for 5 minutes, because the work item also reads its PR on a timer.
- **Repair.** The answer to GitHub does not wait for Temporal. The receiver
  repeats a refused signal for up to one hour, and a stopping pod does so for up
  to 4 minutes. A late signal costs one read of the PR. A late signal of a push
  that the run does not know also stops the turn that runs. The receiver logs each
  signal that it gives up. The pass `github-reconcile` reads the open PRs and the
  merge queue every 10 minutes. It repairs each lost change of an open PR, which
  it finds by the `updated_at` of the PR, a wait for `pr-checks`, a failed review
  run and a merge group without its check.
- **Readers of the facts.** The receiver reads the PR facts to find the PRs of a
  `status`. No other running program reads the stored facts. The view
  `factory_private.step_in` (HOME-1789) uses them, and only v1 read that view.

### Routing and recovery

The [platform edge policy](../home-cluster/platform/REVIEW.md) requires
Authentik except on routes that Joe names. On 2026-12-03 Joe approved
`https://github-hooks.jomcgi.dev/webhooks/github` as one
([HOME-1096](https://factory-plan.jomcgi.dev/factory/issue/HOME-1096)). The
edge admits only a POST to that exact path from GitHub's `hooks` ranges
(`https://api.github.com/meta`), and the receiver still requires a valid
signature. Another method or path answers 404, and another source address
answers 403 ([route and
policy](../home-cluster/platform/edge/chart/templates/github-hooks-route.yaml)).

To take the receiver out of service, disable the repository webhook first and
then remove the route. `github-reconcile` still reviews each new head, and
finds each merge group without a check, at most 10 minutes later. The receipts
and facts stay in `factory-db`.

## Direction

| Direction | Tracks | State |
| --- | --- | --- |
| Give the front page a data source on v2 | [HOME-2510](https://factory-plan.jomcgi.dev/factory/issue/HOME-2510) | `designed` |
| Build the control centre on `factory-landing` | [HOME-956](https://factory-plan.jomcgi.dev/factory/issue/HOME-956) | `designed` |
| Move CI and the registry into the cluster, and limit the write-back identity to version commits | [HOME-84](https://factory-plan.jomcgi.dev/factory/issue/HOME-84) | Shadow PR checks use the pool `bazel-rbe`, and CI skips them while no warm snapshot is ready. The rest is `designed` |
| Show each weakened TLA+ model check to Fable, the review and the Arbiter, without a block of the PR | [HOME-1459](https://factory-plan.jomcgi.dev/factory/issue/HOME-1459) | `designed`: only the v1 reviewer and `preflight/` have code for it, and nothing runs them |
| Give Joe a notice of each Arbiter decision and a veto after the merge | [HOME-1467](https://factory-plan.jomcgi.dev/factory/issue/HOME-1467) | `designed`: `arbiter-notices/` is on `main` and not deployed |
| Delete the dead code of v1, or build its missing rules in v2 | [HOME-2506](https://factory-plan.jomcgi.dev/factory/issue/HOME-2506) | Joe decides |
| Package pinned offline lint and check tools in v2 coder seeds | [HOME-2845](https://factory-plan.jomcgi.dev/factory/issue/HOME-2845) | `designed`: queued in `Todo` |
| Evolve RFC 4 with trial history traces, Pareto archive, and holdout skill evals | [HOME-2847](https://factory-plan.jomcgi.dev/factory/issue/HOME-2847), [HOME-2848](https://factory-plan.jomcgi.dev/factory/issue/HOME-2848), [HOME-2849](https://factory-plan.jomcgi.dev/factory/issue/HOME-2849) | `designed`: queued in `Todo` |

[Known gaps](v2-architecture.md#known-gaps) lists the open work on the
workflows and passes.

## Inputs from Joe

- **Codex.** The ChatGPT account of the grant, the model, and the acceptance of
  OpenAI's guidance for public repositories ([finding
  3](#findings-that-shape-the-design)).
- **Author App.** `jomcgi-factory` (App ID 5757158) is installed on
  `jomcgi-org/homelab`. Its permissions are Contents, Pull requests and Merge
  queues read and write, and Checks, Commit statuses and Metadata read. The
  1Password item `k8s-homelab/factory-gh-app` is an SSH Key item. Its field
  `private key` reaches the Secret as `private-key`, beside the text fields
  `app-id` and `installation-id`.
- **Reviewer App.** `jomcgi-factory-review` (App ID 5758326) posts the check
  `factory review`. Its item is `k8s-homelab/factory-review-gh-app`. Joe
  granted Issues and Pull requests write for PR comments (HOME-73) and
  Contents write on 2026-11-29 (HOME-952).
- **Models.** `claude-opus-5-6` reviews code and work items, and
  `v2.review.model` (`claude-sonnet-5-6`) reviews Renovate PRs. Both are from
  another family than the coder's Codex model. Codex reviews only while Claude
  has no quota (HOME-2786).
  `v2.review.modelVerifierImage` pins the TLA+ sidecar (HOME-1384).
- **Later in 1Password.** `BETTER_AUTH_SECRET` and `APP_ENCRYPTION_KEY` of
  itsaplan, and the password of its break-glass admin. The cluster generates
  all three now.
- **Tracker invitations.** The address with which each person signs in.
- **Hostnames.** `factory.jomcgi.dev` is the private entry point. It links to
  `factory-plan.jomcgi.dev` for itsaplan and to the other tools.

## Findings that shape the design

Each finding was verified in upstream source, documents or live state. Findings
7, 11 and 13 were verified at itsaplan 1.10.0, and the factory runs 1.13.0.
Findings 1, 2, 5, 6, 8 to 10, 12, 14 and 15 describe kagent, which left with
v1. The [last
version](https://github.com/jomcgi-org/homelab/blob/2d5803b6828ac7a87d2b44bc8904cd3e4e9589c6/projects/factory/ARCHITECTURE.md#findings-that-shape-the-design)
with all of them stays available for documents that cite their numbers.

<a id="connector"></a>

- **Finding 3: OpenAI advises against ChatGPT-account sign-in for public
  repositories**, and against one `auth.json` for several streams. The use of
  the subscription for `jomcgi-org/homelab` is Joe's decision.
- **Finding 4: the chart of itsaplan renders its secrets from values.** That
  conflicts with delivery from 1Password. The factory chart therefore has its
  own itsaplan templates for the upstream images.
- **Finding 7: a tracker run has a lease.** The lease of an external run is
  300 seconds, and the run fails after 3 handouts without a result. A run
  that left `pending` answers 404 to a heartbeat. Factory v2 does not claim
  runs, so these limits apply only to a program that does.
- **Finding 11: an agent key cannot read one run.** The runner queue
  (`GET /agent-runs/queue?runId=`) needs `work_items read` and
  `ai_agents read` in the project of the run. It hides a run whose issue
  moved to another project.
- **Finding 13: a comment of an agent starts no tracker run.** A delegation run
  starts when the delegate of an issue changes. The target agent accepts
  another agent only with `runnerScope: team`, which the bootstrap gives to
  each agent (HOME-118). Sources:
  [delegation](https://github.com/croffasia/itsaplan/blob/v1.10.0/apps/api/src/modules/issues/service.ts#L1395),
  [trigger
  scope](https://github.com/croffasia/itsaplan/blob/v1.10.0/apps/api/src/modules/agents/core/service.ts#L399).

## Retired factory v1

Commit [`03a9ee777b`](https://github.com/jomcgi-org/homelab/commit/03a9ee777b)
removed the runtime of v1 on 2026-12-15: kagent, `factory-connector`,
`factory-reviewer`, `factory-reaper` and the kagent worker pools. The [last
version of this
page](https://github.com/jomcgi-org/homelab/blob/2d5803b6828ac7a87d2b44bc8904cd3e4e9589c6/projects/factory/ARCHITECTURE.md)
describes them. HOME-2505 deleted the code that nothing named.

| What remains | Why it is still here | Work |
| --- | --- | --- |
| The connector and the reviewer: about 158,000 lines of Go with their tests. No live program imports about 145,000 of them | Invariants, TLA+ models, the state machine registry and CI name them | HOME-2506 |
| The tables of v1 in the database `factory_connector` | The storyboard and `factory_sql` read them | HOME-2498 |

Comments in the code cite sections of that version, such as "Arbiter first on
coder holds", and a few cite sections of an older one.

### Check the upgrade from v1 (HOME-2515)

Argo CD keeps Secrets with `Prune=false`. An operator removes the old copies
once their writers have stopped. Check names and metadata without printing
Secret data.

1. Check that `factory_connector` still owns its database. It and the roles
   `factory_reviewer`, `factory_reaper`, `factory_leaderboard` and
   `factory_connector_archive` must all have `rolcanlogin = false`.
   Remove `factory-db/factory-db-connector-login` if it remains. Check that
   `factory-db-setup` updated `factory/factory-connector-db` and that the
   receiver migration succeeds. Keep that Secret and `factory-storyboard-db`.
2. After a full sync, check the log of `factory-itsaplan-revoke-keys` in
   `factory`. On upgrade, expect zero active keys for each of `task-agent`,
   `homelab-codex`, `homelab-codex-reader`, `homelab-planner` and `factory-tla`.
   Remove their old `factory-itsaplan-agent-<username>` Secrets. Keep the
   accounts. After Hindsight rolls out, remove `factory/hindsight-connector`.
3. After both brokers roll out, remove any expired `github-git` Secret with
   label `app.kubernetes.io/managed-by=factory-broker` in `factory-r-homelab`,
   `factory-r-homelab-review` and `factory-memory-audit`.
4. If the Kubernetes namespace `factory-r-homelab-planner` remains, check
   that it is empty before deleting it. Keep the Substrate atespace of that
   name. Check that `software-factory` is Synced and Healthy.

On a fresh install, let `factory-db-setup` write the migration URL before
the receiver starts. Only `task-agent` needs to exist among the five accounts.
On rollback, the old bootstrap can issue new keys. A chart rollback alone
leaves the migration URL usable. If the database changes also roll back,
verify the receiver with the restored owner login. Then disable
`factory_migrator` through the managed roles and remove its retained login
Secret. Removing a role from the list leaves it in PostgreSQL.
