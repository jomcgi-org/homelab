# RFC 2: Wakeable Self-Parking Agents on Vanilla Agent Substrate and ate-mesh

Status: Draft v1.1 (decisions locked in [HOME-2781](https://factory-plan.jomcgi.dev/factory/issue/HOME-2781#comment-39264))
Builds on: [RFC 1: Live Session Mesh](rfc-001-live-session-mesh.md), [RFC 1.1: Elixir/OTP and Envoy Implementation](rfc-001.1-elixir-envoy-implementation.md)

## 1. Problem and goals

Today, Factory v2 starts one ephemeral actor per turn, revokes its `turn_grant`, and calls `DeleteActor` when the turn commits.
Because actors disappear between turns, live coordination over `ate-mesh` misses offline peers:

- A `reviewer` cannot ask the `coder` that wrote a patch, because the coder actor was deleted before review began.
- An `intsec` pass cannot flag a real vulnerability early to the active or parked `coder` touching that subsystem.
- Two parallel `coder` actors have no shared policy edge or durable topic presence to coordinate on a feature.

`session-mesh` already supports wake-on-message for `:parked` actors, and vanilla Agent Substrate (`ate.dev`) already supports `SuspendActor`, `ResumeActor`, and automatic S3 snapshot offload.
This RFC defines a portable, vanilla-ATE lifecycle for long-lived, self-parking agents that stay discoverable on `ate-mesh`, wake on inbound messages, and preserve `MESH-1` through `MESH-12` and `FACT-1` through `FACT-12`.

### Goals

- Run wakeable agents on vanilla Agent Substrate Systrap pools with zero custom Substrate fork RPCs.
- Keep suspended agents small in memory and S3 storage through cooperative shrink-before-suspend.
- Keep parked agents discoverable on shared topics (`task`, `pr`, `feature`, `area`) across hours, actor JWT expiries, and control-plane restarts.
- Support work-item-scoped budgets alongside authorized manager roles (such as a Feature Orchestrator) that can override or top up child budgets with an audit record.
- Keep the core protocol generic for standalone `jomcgi-org/ate-mesh` extraction, with homelab Factory v2 wiring isolated to section 4.

### Non-goals

- Sub-second FaaS startup for single-use tool sandboxes (such as `code-runner`), which stays on KVM `ForkSeed` pools.
- Replacing Temporal for multi-day delivery state, PR merge queues, or scheduled passes.
- Changing GitHub merge authority or bypassing human approval gates.

## 2. Invariants

Every implementation and deployment must uphold `MESH-1` through `MESH-12`, `FACT-1` through `FACT-12`, and the six rules below.

| ID | Rule |
| --- | --- |
| `WAKE-1` | **Vanilla ATE lifecycle:** Wakeable actors use only upstream `CreateActor`, `SuspendActor`, `ResumeActor`, and `DeleteActor` on standard Systrap pools. No custom runtime fork RPC is required. |
| `WAKE-2` | **Shrink before suspend:** Before calling `park`, the agent harness exits its model CLI subprocess, flushes durable workspace and CLI session state to object storage, and removes scratch caches so the suspended checkpoint holds only the minimal resident harness. |
| `WAKE-3` | **Race-free park and wake:** `Mesh.Session` refuses `park` whenever `mesh_inbox` contains unacknowledged messages. `ProvisionerService.Suspend` fences against concurrent `Wake` calls using `(actor_uid, activation_id, version)` preconditions. |
| `WAKE-4` | **Auth-independent parked retention:** A parked session stays discoverable and wakeable until `parked_until` even after the actor JWT expires. Any inbound MCP call from the actor after wake still requires a fresh verified actor JWT (`MESH-2`). |
| `WAKE-5` | **Bounded wake spend and depth:** Every wakeable actor runs under a finite spend budget, a per-hour wake cap, and a message hop cap. Only authorized manager zones may top up a child budget, and every top-up writes an audit record (`MESH-10`, `MESH-12`). |
| `WAKE-6` | **Private advisory boundary:** One-way `intsec` (`security-audit`) messages enter only the recipient's private inbox and turn context. Neither the coder nor the orchestrator may copy embargoed text into PR bodies, commit messages, or public tracker fields. |

## 3. Generic ATE and ate-mesh contract

This section defines portable primitives for any Agent Substrate cluster running `ate-mesh`.
No component in `control/`, `proto/`, `adapters/`, or `chart/` of [`jomcgi-org/ate-mesh`](https://github.com/jomcgi-org/ate-mesh) may embed cluster-specific names.

### 3.1 Actor lifecycle

A wakeable actor keeps one durable `actor_uid` for the life of its assignment (one work item, one PR, or one feature) while rotating `actor_activation_uid` on each wake.

```mermaid
stateDiagram-v2
  [*] --> Booting: CreateActor + ResumeActor
  Booting --> Active: attach + hydrate + drain inbox
  Active --> Shrinking: turn done, inbox empty
  Shrinking --> Parking: flush S3 + drop caches + MCP park
  Parking --> Active: park returns inbox_pending
  Parking --> Suspended: grace expires + SuspendActor
  Suspended --> Waking: notify/ask + Wake (ResumeActor)
  Waking --> Active: new activation_id + re-attach
  Active --> [*]: task done + detach + DeleteActor
  Suspended --> [*]: parked_ttl or owner deletes actor
```

### 3.2 Self-park MCP tool and grace-window suspend

Add a `park` tool to `Mesh.MCP` alongside `attach` and `detach`:

```json
{
  "name": "park",
  "arguments": {
    "grace_ms": 30000,
    "parked_ttl_s": 86400
  }
}
```

- **Bounds:** The control plane clamps `grace_ms` and `parked_ttl_s` to per-zone policy limits (`grace_ms` in `[0, 120000]`; default `parked_ttl_s` is `86400` (24h) for `coder` and `reviewer`, and `604800` (7d) for `orchestrator` and `factory_orchestrator`).
- **Empty-inbox guard (`WAKE-3`):** If `data.inbox` or `data.backlog` is non-empty, `Mesh.Session` leaves the session `:attached` and replies `{state: "inbox_pending", pending_count: N}`. The harness stays awake and processes the pending messages.
- **Grace window:** If the inbox is empty, `Mesh.Session` transitions to `:parked`, persists its snapshot to `Mesh.Store.Mailbox` with `parked_until = now + parked_ttl_s`, and starts a `suspend` timer for `grace_ms`.
- **Suspend call:** When the `suspend` timer fires and the session is still `:parked` with an empty inbox, `Mesh.Session` calls `Provisioner.suspend(tenant_id, actor_uid, activation_id)`.
- **Arrival during grace:** If an authorized `notify`, `ask`, or `reply` arrives before the `suspend` timer fires, `Mesh.Session` cancels the `suspend` timer and triggers `maybe_wake` if `Provisioner.suspend` already started.
- **No-op when already suspended:** `ate-bridge.Suspend` already returns `OK` when the actor is `ACTOR_STATE_SUSPENDED` and cancels stale in-flight wakes ([`adapters/substrate/ate_backend.go`](https://github.com/jomcgi-org/ate-mesh/blob/main/adapters/substrate/ate_backend.go) of `ate-mesh`).

### 3.3 Durable parked presence across restarts and JWT expiry

Today, `Mesh.Session` stops on `idle_ttl_ms` (60 seconds default) and on `principal.expires_at` (900-second actor JWT lifetime), and homelab runs `mailbox_store` in memory.

Change three behaviors in [`control/`](https://github.com/jomcgi-org/ate-mesh/tree/main/control) of `ate-mesh`:

1. **Enable durable `mailbox_store` (`postgres`):** Persist `:parked` session snapshots (principal metadata, `actor_uid`, last `activation_id`, `runtime_ref`, claimed topics, routes, inbox, pending asks, `parked_until`, and `wake_failures`) in `mesh_mailboxes`.
2. **Split credential expiry from parked retention (`WAKE-4`):**
   - While `:attached`, enforce `principal.expires_at` on every inbound MCP call from the actor.
   - While `:parked`, replace the JWT expiry stop timer with `parked_until`. An inbound `notify` or `ask` from an authorized peer still discovers the parked session and calls `Runtime.Wakes`.
   - When the actor wakes and calls `attach`, `VerifyCaller` validates a fresh actor JWT minted by the egress gateway and updates `principal.expires_at` and `activation_id`.
3. **Hydrate parked sessions on startup and failover:**
   - When a control-plane replica boots (or takes over after a peer leaves), a bounded boot loader reads non-expired `:parked` rows from `mesh_mailboxes` and starts `:parked` `Mesh.Session` processes so they rejoin `:pg` actor and topic groups.
   - Because `SessionSup` already runs cluster-wide `:pg` election by `{session_epoch, state_rank, node, pid}`, duplicate loads across replicas converge cleanly to one owner.
   - `detach`, `parked_until` expiry, or a `NotFound` wake response deletes the `mesh_mailboxes` row.

### 3.4 Wake-aware resident harness contract

A wakeable agent runs a small resident harness (around 15 MiB RSS) instead of a one-shot CLI wrapper:

```mermaid
sequenceDiagram
  participant M as session-mesh
  participant B as ate-bridge
  participant H as resident harness
  participant C as model CLI (codex/claude)
  participant S as object store (S3)

  M->>B: Wake(actor_uid, activation_id)
  B->>H: ATE ResumeActor (new activation_id)
  H->>M: attach + set_topics + mesh_inbox
  H->>S: hydrate workspace and CLI session (if stripped)
  H->>C: run bounded turn (--resume + inbox messages)
  C->>M: peers / ask / reply / ack (mid-turn checks)
  C-->>H: exit (RAM released)
  H->>S: commit patch bundle + CLI session archive
  H->>H: drop scratch caches (optional workspace strip)
  H->>M: park(grace_ms, parked_ttl_s)
  M->>B: Suspend(actor_uid, activation_id)
```

Key harness rules:

- **Activation change detection:** On boot and after each resume, the harness detects the new activation (via its wake health probe or periodic `attach` heartbeat after pause) and polls `mesh_inbox` immediately.
- **Mid-turn inbox visibility:** Long model turns must not stay blind to urgent advisories such as `security-audit`. The harness injects a lightweight hook (or periodic prompt check between tool calls) that polls `mesh_inbox` and surfaces unacknowledged messages to the CLI.
- **Shrink before park (`WAKE-2`):** The CLI exits before `park`, releasing model client and Node/Python memory. The harness archives compact state (git patch bundle plus compressed CLI session file) to object storage and deletes temporary caches. It keeps `/workspace` on Systrap disk across short suspends for fast 1 to 2 second wakes, and strips `/workspace` to S3 after 1 hour of continuous idle.
- **S3 offload:** Vanilla `atelet` uploads the small suspended checkpoint to the configured snapshot bucket (`ate-snapshots`) after `--snapshot-upload-delay` (1 minute) and evicts the local copy after `--snapshot-detach-delay` (5 minutes).

### 3.5 Standard topic taxonomy

Agents coordinate by discovering peers on shared `{kind, key}` topics via `peers(topic: ...)`, then messaging the returned `actor_id` with `notify` or `ask`.

| Kind | Source | Example key | Joined by | Purpose |
| --- | --- | --- | --- | --- |
| `role` | `attested` | `coder`, `reviewer`, `orchestrator` | All actors | Verified trust role |
| `atespace` | `attested` | `factory-r-homelab` | All actors | Verified isolation boundary |
| `task` | `claimed` | `HOME-1234` | Coder, pre-push reviewer, orchestrator | Tie all turns on one work item |
| `pr` | `claimed` | `jomcgi-org/homelab#11200` | Coder, PR reviewer, orchestrator | Tie post-push review and live fixes |
| `feature` | `claimed` | `wakeable-agents` | Feature orchestrator and child coders | Coordinate multi-PR work |
| `area` | `claimed` | `projects/session-mesh` | Coders, reviewers, `intsec` | Early subsystem overlap and security advisories |
| `commit` | `claimed` | `<short-sha>` | Reviewers | Tie review turns to a specific head |

A parked actor retains its claimed topics in `mesh_mailboxes` so `peers(topic: ...)` finds both `:attached` and `:parked` actors.

### 3.6 Anti-ping-pong and wake controls

To prevent two wakeable agents from waking each other in an unbounded loop (`WAKE-5`):

- **Per-actor wake rate limit:** Cap wakes per actor (default 6 wakes per hour, configurable per zone) in `Mesh.Session` and `Runtime.Wakes`. Excess wakes return `429 overloaded` without calling `ResumeActor`.
- **Empty-wake backoff:** Track consecutive wakes where the actor re-parks without committing work or sending a substantive reply; trip `wake_failure_budget` after a small cap (default 3) and alert an operator or parent orchestrator.
- **Message hop limit:** Carry a mesh-enforced `hop_count` header on messages generated in response to a mesh message (default max 4 hops per conversation chain).
- **Finite spend cap:** Every LLM call still reserves against a finite spend budget (`MESH-10`). When the budget reaches zero, `factory-broker` refuses calls (`402` or `429`) and the actor parks and notifies its parent orchestrator or human owner.

## 4. Homelab Factory v2 instantiation

This section covers homelab-specific configuration under `projects/factory/`, `projects/session-mesh/deploy/`, and `projects/home-cluster/platform/substrate/`.

### 4.1 Move wakeable factory pools to standard Systrap

| Pool | Current runtime | Target runtime | Reason |
| --- | --- | --- | --- |
| `coder-v2` | KVM `ForkSeed` (`singleUse: true`) | Standard Systrap, HPA 0..3 | Needs vanilla `SuspendActor` / `ResumeActor`; 1-2s wake is negligible for multi-minute turns |
| `reviewer-v2` | KVM `ForkSeed` (`singleUse: true`) | Standard Systrap, HPA 0..2 | Same; removes always-on KVM worker memory |
| `orchestrator-v2` (new) | None | Standard Systrap, HPA 0..2 | Feature orchestrators stay parked between milestones |
| `planner-v2`, `intsec-v2`, Bosun, `t3-operator` | Standard Systrap, HPA 0..N | Standard Systrap (bump seeds to current) | Already vanilla Systrap; keep scale-to-zero |
| `code-runner` | KVM `ForkSeed` | Keep KVM `ForkSeed` | Sub-second FaaS tool execution needs 25ms CoW fork |

This change shrinks the homelab dependency on the temporary gVisor and Substrate forks ([docs/forks.md](forks.md)).

### 4.2 Work-item budgets, Feature Orchestrator, and Factory Orchestrator

Work-item actors need model access across multiple wakes without losing `FACT-12` spend bounds.
Multi-PR features also need managers that can reallocate budget across priorities when critical work needs extra spend.

```mermaid
flowchart LR
  FO["Factory Orchestrator<br/>(zone: factory_orchestrator)<br/>global factory budget"] -->|allocates and reallocates<br/>across features| O["Feature Orchestrator<br/>(zone: orchestrator)<br/>parent budget: feature/X"]
  O -->|spawns + assigns| C1["Task Executor 1<br/>(zone: coder)<br/>child budget: wi/HOME-1"]
  O -->|spawns + assigns| C2["Task Executor 2<br/>(zone: coder)<br/>child budget: wi/HOME-2"]
  FO -->|audited feature top-up| BM["broker-meter<br/>(FACT-12 / MESH-10)"]
  O -->|audited child top-up| BM
  C1 -->|model calls| BRK["factory-broker"]
  BRK -->|Reserve / Settle| BM
  I["intsec<br/>(zone: intsec)"] -->|security-audit notify| C1
  I -->|security-audit notify| O
  R["Reviewer<br/>(zone: reviewer)"] <-->|ask / reply on pr:N| C1
```

Three-tier budget escalation:

1. **Task Executor (`coder`):** `WorkItemWorkflow` reserves one `factory_v2.turn_grant` (finite spend limit, wake limit, and expiry) for the life of the work item instead of revoking it after every turn. The workflow revokes the grant and calls `DeleteActor` when the PR merges, closes, or receives an operator stop.
2. **Feature Orchestrator (`orchestrator` zone):** Runs in its own atespace (`factory-r-homelab-orchestrator`) on `orchestrator-v2`. It holds a feature-scoped parent budget in `factory_v2.mesh_meter_accounts`, coordinates child coders on `feature:<id>`, and can move budget from its feature allocation into a child work-item grant up to 2x the child's initial cap (`WAKE-5`).
3. **Factory Orchestrator (`factory_orchestrator` zone):** Runs in its own atespace (`factory-r-homelab-factory-orchestrator`) under the global factory budget ceiling. When a Feature Orchestrator hits its feature cap or needs more than a 2x child top-up (for example, to finish a critical fix), it escalates via `ask` on `ate-mesh` to the Factory Orchestrator. The Factory Orchestrator holds a view across upcoming features and can reallocate budget from lower-priority upcoming features into the critical feature with an audit record (`MESH-12`).
4. **Human escalation (`human_operator`):** Only when the Factory Orchestrator itself cannot satisfy the request inside the global factory ceiling does it escalate to Joe. Neither orchestrator can mint budget above its own parent cap.

### 4.3 Early `intsec` flagging flow

When `intsec-triage` or `intsec-audit` confirms a real finding affecting a path prefix such as `projects/session-mesh`:

1. `intsec` calls `peers(topic: {kind: "area", key: "projects/session-mesh"})`.
2. For each matching `coder` or `orchestrator` (whether `:attached` or `:parked`), `intsec` sends a neutral `notify` under alias `security-audit` naming the affected file, hazard class, and neutral remediation guidance (`WAKE-6`).
3. If the target is `:attached`, its mid-turn inbox check surfaces the advisory immediately before push.
4. If the target is `:parked`, `session-mesh` calls `ate-bridge.Wake`, resumes the actor, and delivers the advisory on wake.
5. If no active or parked workflow matches that area, `intsec-apply` files a neutral fix ticket in `HOME` via `homelab-intsec-fix` (the existing fallback path once HOME-2507 ships).

### 4.4 Policy, `ate-bridge`, and database changes

- **Zone policy (`projects/session-mesh/deploy/application.yaml`):**
  - Add a `coder` to `coder` rule (`[discover, ask, notify]`) for parallel task coordination.
  - Add the `orchestrator` and `factory_orchestrator` zones with bidirectional `[discover, ask, notify]` between `factory_orchestrator` and `orchestrator`, and between `orchestrator` and `coder`/`reviewer`, plus `human_operator` to both and one-way `intsec` to both (`security-audit`).
- **Database isolation (`projects/factory/db/`):**
  - Provision a dedicated `session_mesh_mailboxes` database and role in CNPG `factory-db` (mirroring `session_mesh_routes`, with `pg_hba` rejecting all other databases), and pass its DSN Secret to `session-mesh` via `adapters.mailboxStore`.
- **`ate-bridge` permissions and `poolMap`:**
  - Grant `ate-bridge` `editor` access on the wakeable factory atespaces so it can call `ResumeActor` and `SuspendActor`.
  - Keep `egressPolicyFor` strictly scoped so `ate-bridge` never widens an actor's egress rules beyond the runner-provisioned policy.
  - Add the wakeable factory pools to `ate-bridge`'s `poolMap` so wake requests drive `factory_worker_pool_demand{source="pending"}` and scale Systrap pools from zero (matching `live-apps`).

## 5. Phased rollout

Each slice ships behind reversible configuration and passes its exit gate before the next begins.

| Slice | Tracking | Scope | Exit gate |
| --- | --- | --- | --- |
| **1. Mesh and seed baseline** | [HOME-2782](https://factory-plan.jomcgi.dev/factory/issue/HOME-2782) | Provision `session_mesh_mailboxes` DB and enable Postgres `mailboxStore`; add the `coder` to `coder` policy rule; align `task:`, `pr:`, and `area:` topics in prompts; bump stale `2026.12.14` and `2026.12.23` seeds. | 3-replica `session-mesh` restarts without losing mailboxes; Bosun and factory turns attach with matching topics; `ci` and chart tests green. |
| **2. Self-park and durable wake in `session-mesh`** | [HOME-2783](https://factory-plan.jomcgi.dev/factory/issue/HOME-2783) | Add `park` MCP tool with `inbox_pending` guard (`WAKE-3`), grace-window `Provisioner.suspend`, `parked_until` decoupled from JWT expiry (`WAKE-4`), startup Postgres hydration, and wake/hop rate limits (`WAKE-5`). | ExUnit + 3-node failover tests prove a parked session survives JWT expiry and pod restart, wakes once on `ask`/`notify`, rejects `park` on non-empty inbox, and enforces wake/hop caps. |
| **3. Resident `turn-agent` and Systrap pilot** | [HOME-2784](https://factory-plan.jomcgi.dev/factory/issue/HOME-2784) | Add resident wake loop, mid-turn inbox check, and shrink-before-suspend (`WAKE-2`, 1h workspace strip) to `turn-agent`; pilot one Systrap coder and reviewer pool with work-item-scoped `FACT-12` grants and `ate-bridge` `poolMap`. | Live pilot completes a multi-turn PR where reviewer wakes a suspended coder on `pr:<num>`, coder resumes CLI session and pushes a fix, and suspended checkpoint detaches to S3. |
| **4. Orchestrator hierarchy and early `intsec` flags** | [HOME-2785](https://factory-plan.jomcgi.dev/factory/issue/HOME-2785) | Add `orchestrator` and `factory_orchestrator` zones, three-tier budget escalation with audited reallocation, and wire HOME-2507 (`intsec` findings) to query `area:` peers and send `security-audit` advisories (`WAKE-6`). | End-to-end test proves `orchestrator` spawns two coders, escalates a critical overrun to `factory_orchestrator` for cross-feature reallocation, fails closed above the global cap, and `intsec` wakes a parked coder with a neutral advisory that never leaks to PR text. |

## 6. Decisions

Recorded on [HOME-2781](https://factory-plan.jomcgi.dev/factory/issue/HOME-2781#comment-39264) on 2026-12-28:

1. **Standard Systrap runtime:** Move wakeable factory agents (`coder`, `reviewer`, `orchestrator`, `factory_orchestrator`) to vanilla ATE Systrap pools with `SuspendActor` and `ResumeActor`; keep KVM `ForkSeed` for `code-runner`.
2. **Self-park idle suspend:** Agents call `park` after shrinking state, and `session-mesh` invokes `Provisioner.suspend` after a grace window.
3. **Two-stage workspace shrink:** Keep `/workspace` on Systrap disk across short suspends and strip `/workspace` to S3 after 1 hour of idle.
4. **Durable parked retention:** Enable Postgres `mailbox_store` with default `parked_ttl` of 24h for `coder` and `reviewer` and 7d for `orchestrator` and `factory_orchestrator`.
5. **Three-tier budget escalation:** Task executors escalate to their Feature Orchestrator (up to 2x child cap within the feature budget); Feature Orchestrators escalate to the Factory Orchestrator to reallocate across upcoming features (such as funding critical work); the Factory Orchestrator escalates to Joe only at the global factory ceiling.
